//go:build linux

package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	ocExternalPrefix = "opencode:"

	ocFormToolName        = "opencode_form"
	ocDefaultPermToolName = "opencode_permission"

	ocMaxServiceJSONBytes  = 16 << 10
	ocMaxResponseBytes     = 1 << 20
	ocMaxSSELineBytes      = 512 << 10
	ocMaxFormAnswerBytes   = 64 << 10
	ocMaxAnswerTextRunes   = 4000
	ocMaxRejectMsgRunes    = 2000
	ocMaxMultiselectItems  = 256
	ocMaxKnownSessions     = 128
	ocMaxTrackedStreamKeys = 512
	ocMaxSettledStreamKeys = 2048
	ocMaxDeletedSessions   = 512
	ocMaxDescendantPIDs    = 512

	ocMinSafeInteger int64 = -(1<<53 - 1)
	ocMaxSafeInteger int64 = 1<<53 - 1

	ocProbeTimeout          = 2 * time.Second
	ocRequestTimeout        = 8 * time.Second
	ocDialTimeout           = 3 * time.Second
	ocStreamDialTimeout     = 5 * time.Second
	ocStreamHeaderTimeout   = 10 * time.Second
	ocDefaultRetryBase      = 500 * time.Millisecond
	ocDefaultRetryMax       = 10 * time.Second
	ocDefaultPIDCheckPeriod = 5 * time.Second
)

// OpenCodeBridgeOptions configures an OpenCodeBridge (mainly for tests).
type OpenCodeBridgeOptions struct {
	Perms           *PermissionRegistry
	Reader          *capReader
	Home            string
	UID             *uint32
	ProcRoot        string
	ServiceStateDir string // optional override for ~/.local/state/opencode
	SkipPIDCheck    bool   // test-only: skip /proc/<pid>/stat liveness polling
	SkipUIDCheck    bool   // test-only: skip file UID ownership verification
	RequestTimeout  time.Duration
	RetryBase       time.Duration
	RetryMax        time.Duration
	PIDCheckPeriod  time.Duration
	Logger          *slog.Logger
	NowFn           func() time.Time
}

type ocServiceRegistration struct {
	URL      string `json:"url"`
	PID      int    `json:"pid"`
	Version  string `json:"version"`
	Password string `json:"password"`
}

type ocAPIInfo struct {
	Version string `json:"version"`
	PID     int    `json:"pid"`
}

type ocPermissionSource struct {
	Type      string `json:"type,omitempty"`
	MessageID string `json:"messageID,omitempty"`
	ID        string `json:"id,omitempty"`
}

type ocPermissionRequest struct {
	ID        string              `json:"id"`
	SessionID string              `json:"sessionID"`
	Action    string              `json:"action"`
	Resources []string            `json:"resources"`
	Save      []string            `json:"save,omitempty"`
	Metadata  json.RawMessage     `json:"metadata,omitempty"`
	Source    *ocPermissionSource `json:"source,omitempty"`
	Message   string              `json:"message,omitempty"`
}

type ocPermissionWirePayload struct {
	RequestID string              `json:"request_id"`
	Action    string              `json:"action"`
	Resources []string            `json:"resources"`
	Save      []string            `json:"save,omitempty"`
	Message   string              `json:"message,omitempty"`
	Metadata  json.RawMessage     `json:"metadata,omitempty"`
	Source    *ocPermissionSource `json:"source,omitempty"`
}

type ocFormInfo struct {
	ID        string          `json:"id"`
	SessionID string          `json:"sessionID"`
	Title     string          `json:"title"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
	Fields    json.RawMessage `json:"fields"`
}

type ocFormWirePayload struct {
	FormID   string          `json:"form_id"`
	Title    string          `json:"title"`
	Fields   json.RawMessage `json:"fields"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

type ocActiveEndpoint struct {
	baseURL  string
	password string
	version  string
	pid      int
}

type ocConnHandle struct {
	ep      *ocActiveEndpoint
	gen     uint64
	ctx     context.Context
	cancel  context.CancelFunc
	tracker *ocStreamTracker

	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func newOCConnHandle(ep *ocActiveEndpoint, gen uint64, ctx context.Context, cancel context.CancelFunc, tracker *ocStreamTracker) *ocConnHandle {
	return &ocConnHandle{
		ep:      ep,
		gen:     gen,
		ctx:     ctx,
		cancel:  cancel,
		tracker: tracker,
	}
}

func (h *ocConnHandle) acquireReply() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	if h.closed || h.ctx.Err() != nil {
		h.mu.Unlock()
		return false
	}
	h.wg.Add(1)
	h.mu.Unlock()
	return true
}

func (h *ocConnHandle) releaseReply() {
	if h != nil {
		h.wg.Done()
	}
}

func (h *ocConnHandle) closeAndDrain() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	if h.cancel != nil {
		h.cancel()
	}
	h.wg.Wait()
}

type ocStreamTracker struct {
	mu              sync.Mutex
	closed          bool
	idToKey         map[string]string   // "perm:<id>" or "form:<id>" -> externalKey
	settled         map[string]struct{} // "perm:<id>" or "form:<id>" already terminal on this stream
	settledOrder    []string
	deletedSessions map[string]struct{} // sessionIDs deleted on this stream
	deletedOrder    []string
}

func newOCStreamTracker() *ocStreamTracker {
	return &ocStreamTracker{
		idToKey:         make(map[string]string),
		settled:         make(map[string]struct{}),
		deletedSessions: make(map[string]struct{}),
	}
}

func (t *ocStreamTracker) markSettledLocked(kind, itemID string) {
	k := kind + ":" + itemID
	delete(t.idToKey, k)
	if _, exists := t.settled[k]; exists {
		return
	}
	if len(t.settledOrder) >= ocMaxSettledStreamKeys {
		oldest := t.settledOrder[0]
		t.settledOrder = t.settledOrder[1:]
		delete(t.settled, oldest)
	}
	t.settled[k] = struct{}{}
	t.settledOrder = append(t.settledOrder, k)
}

func (t *ocStreamTracker) markSettled(kind, itemID string) {
	if t == nil || itemID == "" {
		return
	}
	t.mu.Lock()
	t.markSettledLocked(kind, itemID)
	t.mu.Unlock()
}

func (t *ocStreamTracker) isSettledLocked(kind, itemID, sessionID string) bool {
	if _, ok := t.settled[kind+":"+itemID]; ok {
		return true
	}
	if sessionID != "" {
		if _, ok := t.deletedSessions[sessionID]; ok {
			return true
		}
	}
	return false
}

func (t *ocStreamTracker) register(
	kind, itemID, sessionID, extKey string,
	checkActive func() bool,
	registerFn func() (string, bool),
) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || !checkActive() {
		return ""
	}
	if t.isSettledLocked(kind, itemID, sessionID) {
		return ""
	}
	regID, ok := registerFn()
	if !ok {
		return ""
	}
	k := kind + ":" + itemID
	if _, exists := t.idToKey[k]; !exists && len(t.idToKey) >= ocMaxTrackedStreamKeys {
		for old := range t.idToKey {
			delete(t.idToKey, old)
			break
		}
	}
	t.idToKey[k] = extKey
	return regID
}

func (t *ocStreamTracker) resolveItem(perms *PermissionRegistry, gen uint64, kind, sessionID, itemID, reason, behavior string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := kind + ":" + itemID
	extKey := ""
	if sid := strings.TrimSpace(sessionID); sid != "" {
		extKey = ocExternalKey(gen, sid, kind, itemID)
	} else {
		extKey = t.idToKey[k]
	}
	t.markSettledLocked(kind, itemID)
	if perms != nil && extKey != "" {
		perms.ResolveExternal(extKey, reason, behavior)
	}
}

func (t *ocStreamTracker) resolveSessionDeleted(perms *PermissionRegistry, gen uint64, sid string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, exists := t.deletedSessions[sid]; !exists {
		if len(t.deletedOrder) >= ocMaxDeletedSessions {
			oldest := t.deletedOrder[0]
			t.deletedOrder = t.deletedOrder[1:]
			delete(t.deletedSessions, oldest)
		}
		t.deletedSessions[sid] = struct{}{}
		t.deletedOrder = append(t.deletedOrder, sid)
	}
	prefix := ocSessionPrefix(gen, sid)
	for k, extKey := range t.idToKey {
		if strings.HasPrefix(extKey, prefix) {
			delete(t.idToKey, k)
		}
	}
	if perms != nil {
		perms.ResolveExternalByPrefix(prefix, proto.PermissionReasonClosed)
	}
}

func (t *ocStreamTracker) closeAndResolve(perms *PermissionRegistry, prefix, reason string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	clear(t.idToKey)
	if perms != nil {
		perms.ResolveExternalByPrefix(prefix, reason)
	}
}

// OpenCodeBridge watches the user's shared OpenCode 2.x HTTP service (only
// while at least one service-backed OpenCode agent known to Corral is running
// on the host), mirrors pending permissions and forms into PermissionRegistry
// keyed by OpenCode session ID, and routes gateway answers back to OpenCode.
type OpenCodeBridge struct {
	perms            *PermissionRegistry
	rd               *capReader
	home             string
	uid              uint32
	hasUID           bool
	procRoot         string
	stateDir         string
	skipPIDCheck     bool
	skipUIDCheck     bool
	requestTimeout   time.Duration
	httpClient       *ocLoopbackClient
	streamClient     *ocLoopbackClient
	retryBase        time.Duration
	retryMax         time.Duration
	pidCheckPeriod   time.Duration
	log              *slog.Logger
	nowFn            func() time.Time
	beforeRegisterFn func() // test-only hook invoked just before RegisterExternal
	beforeReplyFn    func() // test-only hook invoked after acquireReply, before HTTP POST

	mu                sync.Mutex
	stopped           bool
	running           bool
	cancel            context.CancelFunc
	done              chan struct{}
	trackedPIDs       map[int]struct{}
	trackedServerPIDs map[int]struct{}
	hasTrackedServers bool
	knownSessions     map[string]struct{}
	connGen           uint64
	activeEP          *ocActiveEndpoint
	activeGen         uint64
}

// NewOpenCodeBridge creates a bridge initially idle until UpdatePIDs reports a
// running service-backed OpenCode process.
func NewOpenCodeBridge(opts OpenCodeBridgeOptions) *OpenCodeBridge {
	procRoot := opts.ProcRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	rd := opts.Reader
	if rd == nil {
		rd = newCapReader(procRoot)
	}
	reqTimeout := opts.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = ocRequestTimeout
	}
	retryBase := opts.RetryBase
	if retryBase <= 0 {
		retryBase = ocDefaultRetryBase
	}
	retryMax := opts.RetryMax
	if retryMax <= 0 {
		retryMax = ocDefaultRetryMax
	}
	pidCheck := opts.PIDCheckPeriod
	if pidCheck <= 0 {
		pidCheck = ocDefaultPIDCheckPeriod
	}
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	var uid uint32
	var hasUID bool
	if opts.UID != nil {
		uid = *opts.UID
		hasUID = true
	}
	b := &OpenCodeBridge{
		perms:             opts.Perms,
		rd:                rd,
		home:              opts.Home,
		uid:               uid,
		hasUID:            hasUID,
		procRoot:          procRoot,
		stateDir:          opts.ServiceStateDir,
		skipPIDCheck:      opts.SkipPIDCheck,
		skipUIDCheck:      opts.SkipUIDCheck,
		requestTimeout:    reqTimeout,
		retryBase:         retryBase,
		retryMax:          retryMax,
		pidCheckPeriod:    pidCheck,
		log:               opts.Logger,
		nowFn:             nowFn,
		trackedPIDs:       make(map[int]struct{}),
		trackedServerPIDs: make(map[int]struct{}),
		knownSessions:     make(map[string]struct{}),
	}
	b.httpClient = newOpenCodeLoopbackClientWithVerifier(reqTimeout, ocDialTimeout, 0, b.verifyLoopbackListener)
	b.streamClient = newOpenCodeLoopbackClientWithVerifier(0, ocStreamDialTimeout, ocStreamHeaderTimeout, b.verifyLoopbackListener)
	return b
}

func ocConnPrefix(connGen uint64) string {
	return fmt.Sprintf("%s%d:", ocExternalPrefix, connGen)
}

func ocSessionPrefix(connGen uint64, sessionID string) string {
	return fmt.Sprintf("%s%d:%s:", ocExternalPrefix, connGen, sessionID)
}

func ocExternalKey(connGen uint64, sessionID, kind, itemID string) string {
	return fmt.Sprintf("%s%d:%s:%s:%s", ocExternalPrefix, connGen, sessionID, kind, itemID)
}

func (b *OpenCodeBridge) isConnActive(ep *ocActiveEndpoint, gen uint64) bool {
	if b == nil || ep == nil || gen == 0 {
		return false
	}
	b.mu.Lock()
	ok := !b.stopped && b.activeEP == ep && b.activeGen == gen
	b.mu.Unlock()
	return ok
}

// UpdatePIDs updates the set of running service-backed OpenCode client PIDs
// observed by Locator. The bridge runs only while this set is non-empty.
func (b *OpenCodeBridge) UpdatePIDs(pids []int) {
	b.updatePIDsInternal(pids, nil, false)
}

// UpdateServicePIDs updates both the running service-backed OpenCode client
// PIDs and the tracked `opencode serve` process PIDs observed by Locator so
// service*.json target PIDs are strictly bound to tracked OpenCode services.
func (b *OpenCodeBridge) UpdateServicePIDs(clientPIDs, serverPIDs []int) {
	b.updatePIDsInternal(clientPIDs, serverPIDs, true)
}

func (b *OpenCodeBridge) updatePIDsInternal(pids []int, serverPIDs []int, withServers bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return
	}
	next := make(map[int]struct{}, len(pids))
	for _, pid := range pids {
		if pid > 0 {
			next[pid] = struct{}{}
		}
	}
	b.trackedPIDs = next
	if withServers {
		nextSrv := make(map[int]struct{}, len(serverPIDs))
		for _, pid := range serverPIDs {
			if pid > 0 {
				nextSrv[pid] = struct{}{}
			}
		}
		b.trackedServerPIDs = nextSrv
		b.hasTrackedServers = true
	}
	if len(next) > 0 {
		if !b.running {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			b.running = true
			b.cancel = cancel
			b.done = done
			go b.runLoop(ctx, done)
		}
		b.mu.Unlock()
		return
	}
	cancel := b.cancel
	b.cancel = nil
	b.running = false
	b.activeEP = nil
	b.activeGen = 0
	b.knownSessions = make(map[string]struct{})
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if b.perms != nil {
		b.perms.ResolveExternalByPrefix(ocExternalPrefix, proto.PermissionReasonClosed)
	}
}

// Running reports whether the bridge loop is currently active.
func (b *OpenCodeBridge) Running() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running
}

// Stop shuts down the bridge permanently and waits for its goroutine to exit.
func (b *OpenCodeBridge) Stop() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.stopped {
		done := b.done
		b.mu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	b.stopped = true
	b.running = false
	cancel := b.cancel
	done := b.done
	b.cancel = nil
	b.activeEP = nil
	b.activeGen = 0
	b.trackedPIDs = nil
	b.knownSessions = nil
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	if b.perms != nil {
		b.perms.ResolveExternalByPrefix(ocExternalPrefix, proto.PermissionReasonShutdown)
	}
}

func (b *OpenCodeBridge) anyTrackedPIDAlive() bool {
	if b.skipPIDCheck {
		b.mu.Lock()
		n := len(b.trackedPIDs)
		b.mu.Unlock()
		return n > 0
	}
	b.mu.Lock()
	pids := make([]int, 0, len(b.trackedPIDs))
	for pid := range b.trackedPIDs {
		pids = append(pids, pid)
	}
	b.mu.Unlock()
	for _, pid := range pids {
		statPath := filepath.Join(b.procRoot, strconv.Itoa(pid), "stat")
		if b.rd.isRegularFile(proto.ReadProc, statPath) {
			return true
		}
	}
	return false
}

func (b *OpenCodeBridge) runLoop(ctx context.Context, done chan struct{}) {
	defer close(done)

	// Watch tracked PIDs so the bridge exits promptly once OpenCode closes
	// even if no new agent.locate call happens.
	pidCtx, pidCancel := context.WithCancel(ctx)
	defer pidCancel()
	if !b.skipPIDCheck {
		go func() {
			ticker := time.NewTicker(b.pidCheckPeriod)
			defer ticker.Stop()
			for {
				select {
				case <-pidCtx.Done():
					return
				case <-ticker.C:
					if !b.anyTrackedPIDAlive() {
						b.mu.Lock()
						if b.running && b.done == done {
							b.running = false
							b.trackedPIDs = make(map[int]struct{})
							b.activeEP = nil
							b.activeGen = 0
							b.knownSessions = make(map[string]struct{})
							if b.cancel != nil {
								b.cancel()
								b.cancel = nil
							}
						}
						b.mu.Unlock()
						if b.perms != nil {
							b.perms.ResolveExternalByPrefix(ocExternalPrefix, proto.PermissionReasonClosed)
						}
						return
					}
				}
			}
		}()
	}

	backoff := b.retryBase
	for {
		if ctx.Err() != nil {
			return
		}
		ep, ok := b.discoverService(ctx)
		if !ok {
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff, b.retryMax)
			continue
		}

		connected, err := b.streamEvents(ctx, ep)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff = b.retryBase
		}
		if err != nil && b.log != nil {
			b.log.Debug("opencode bridge stream ended", "err", err.Error())
		}
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff, b.retryMax)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func nextBackoff(cur, maxDur time.Duration) time.Duration {
	next := cur * 2
	if next > maxDur {
		return maxDur
	}
	return next
}

func (b *OpenCodeBridge) serviceStateDir() string {
	if b.stateDir != "" {
		return b.stateDir
	}
	if xdg := strings.TrimSpace(b.rd.readSelfEnv(proto.ReadEnvXDGStateHome)); isCleanAbsPath(xdg) {
		return filepath.Join(xdg, "opencode")
	}
	if b.home != "" {
		return filepath.Join(b.home, ".local", "state", "opencode")
	}
	return ""
}

func (b *OpenCodeBridge) serviceRegistrationFiles() (string, []string) {
	dir := b.serviceStateDir()
	if dir == "" {
		return "", nil
	}
	resolvedDir, err := b.rd.evalSymlinks(proto.ReadOpenCodeService, dir)
	if err != nil {
		return "", nil
	}
	resolvedDir = filepath.Clean(resolvedDir)

	var out []string
	primary := filepath.Join(dir, "service.json")
	if _, err := b.rd.lstat(proto.ReadOpenCodeService, primary); err == nil {
		out = append(out, primary)
	}
	names, err := b.rd.readDirNames(proto.ReadOpenCodeService, resolvedDir)
	if err != nil {
		return resolvedDir, out
	}
	type cand struct {
		path string
		mod  time.Time
	}
	var extras []cand
	for _, name := range names {
		if name == "service.json" || !strings.HasPrefix(name, "service") || !strings.HasSuffix(name, ".json") {
			continue
		}
		p := filepath.Join(resolvedDir, name)
		fi, err := b.rd.lstat(proto.ReadOpenCodeService, p)
		if err != nil {
			continue
		}
		extras = append(extras, cand{path: p, mod: fi.ModTime()})
	}
	sort.Slice(extras, func(i, j int) bool {
		if !extras[i].mod.Equal(extras[j].mod) {
			return extras[i].mod.After(extras[j].mod)
		}
		return extras[i].path < extras[j].path
	})
	for _, c := range extras {
		out = append(out, c.path)
	}
	return resolvedDir, out
}

// isOpenCode2xVersion reports whether version represents an OpenCode 2.x release
// (e.g. "2.2.6", "2.0.0", "2.4.5-beta.1").
func isOpenCode2xVersion(version string) bool {
	v := strings.TrimSpace(version)
	v = strings.TrimPrefix(v, "v")
	major, rest, ok := strings.Cut(v, ".")
	if !ok || major != "2" || rest == "" {
		return false
	}
	minorEnd := 0
	for minorEnd < len(rest) && rest[minorEnd] >= '0' && rest[minorEnd] <= '9' {
		minorEnd++
	}
	return minorEnd > 0
}

func (b *OpenCodeBridge) discoverService(ctx context.Context) (*ocActiveEndpoint, bool) {
	resolvedDir, files := b.serviceRegistrationFiles()
	if resolvedDir == "" {
		return nil, false
	}
	for _, f := range files {
		resolvedFile, err := b.rd.evalSymlinks(proto.ReadOpenCodeService, f)
		if err != nil {
			continue
		}
		resolvedFile = filepath.Clean(resolvedFile)
		if !pathStrictlyWithinDir(resolvedFile, resolvedDir) {
			if b.log != nil {
				b.log.Warn("opencode service registration rejected: resolved path outside allowed state directory")
			}
			continue
		}
		fi, err := b.rd.lstat(proto.ReadOpenCodeService, resolvedFile)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if b.hasUID && !b.skipUIDCheck {
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok || st.Uid != b.uid {
				continue
			}
		}
		raw, err := b.rd.readFileLimit(proto.ReadOpenCodeService, resolvedFile, ocMaxServiceJSONBytes)
		if err != nil || len(raw) == 0 {
			continue
		}
		var reg ocServiceRegistration
		if err := json.Unmarshal(raw, &reg); err != nil {
			continue
		}
		baseURL, ok := parseLoopbackHTTPURL(reg.URL)
		if !ok {
			continue
		}
		if reg.PID <= 0 {
			continue
		}
		if reg.Version != "" && !isOpenCode2xVersion(reg.Version) {
			continue
		}
		ep, ok := b.probeService(ctx, baseURL, reg)
		if ok {
			return ep, true
		}
	}
	return nil, false
}

type ocProcListenSocket struct {
	uid   uint32
	inode string
}

func parseProcStatComm(statRaw []byte) (string, bool) {
	s := string(statRaw)
	open := strings.IndexByte(s, '(')
	closeIdx := strings.LastIndexByte(s, ')')
	if open < 0 || closeIdx <= open {
		return "", false
	}
	return s[open+1 : closeIdx], true
}

func isOpenCodeProcComm(comm string) bool {
	c := strings.ToLower(strings.TrimSpace(comm))
	return c == "opencode" || strings.HasPrefix(c, "opencode ") || strings.HasPrefix(c, "opencode-")
}

func isOpenCodeAuthChallenge(status int, body []byte) bool {
	if status != 401 {
		return false
	}
	var payload struct {
		Tag string `json:"_tag"`
	}
	return json.Unmarshal(bytes.TrimSpace(body), &payload) == nil && payload.Tag == "UnauthorizedError"
}

// verifyLoopbackListener confirms via /proc (within declared proto.ReadProc)
// that wantPID is a tracked OpenCode process (when tracked server PIDs or live
// /proc comm inspection are enabled) and that the loopback listening socket for
// (ip, port) belongs to wantPID or one of its same-UID descendant processes
// before any request is sent.
func (b *OpenCodeBridge) verifyLoopbackListener(ip net.IP, port int, wantPID int) error {
	if b == nil || wantPID <= 0 || port < 1 || port > 65535 || ip == nil || !ip.IsLoopback() {
		return errors.New("opencode listener verification failed: invalid target")
	}
	pidStr := strconv.Itoa(wantPID)
	pidDir := filepath.Join(b.procRoot, pidStr)
	statRaw, err := b.rd.readFile(proto.ReadProc, filepath.Join(pidDir, "stat"))
	if err != nil || len(statRaw) == 0 {
		return errors.New("opencode listener verification failed: registered pid not alive")
	}
	checkUID := b.hasUID && !b.skipUIDCheck
	if checkUID && !b.rd.ownedByUID(proto.ReadProc, pidDir, b.uid) {
		return errors.New("opencode listener verification failed: registered pid uid mismatch")
	}
	if !b.skipPIDCheck {
		comm, ok := parseProcStatComm(statRaw)
		if !ok || !isOpenCodeProcComm(comm) {
			return errors.New("opencode listener verification failed: registered pid is not opencode")
		}
	}

	b.mu.Lock()
	hasTrackedServers := b.hasTrackedServers
	_, inTrackedServers := b.trackedServerPIDs[wantPID]
	var trackedSrvCopy map[int]struct{}
	if hasTrackedServers && !inTrackedServers && len(b.trackedServerPIDs) > 0 {
		trackedSrvCopy = make(map[int]struct{}, len(b.trackedServerPIDs))
		for k := range b.trackedServerPIDs {
			trackedSrvCopy[k] = struct{}{}
		}
	}
	b.mu.Unlock()

	var descPIDs []string
	descLoaded := false
	loadDescendants := func() []string {
		if !descLoaded {
			descPIDs = b.procDescendantPIDs(pidStr, checkUID)
			descLoaded = true
		}
		return descPIDs
	}

	if hasTrackedServers && !inTrackedServers {
		matchedDesc := false
		if len(trackedSrvCopy) > 0 {
			for _, d := range loadDescendants() {
				if dp, err := strconv.Atoi(d); err == nil {
					if _, ok := trackedSrvCopy[dp]; ok {
						matchedDesc = true
						break
					}
				}
			}
		}
		if !matchedDesc {
			return errors.New("opencode listener verification failed: registered pid not bound to tracked opencode service")
		}
	}

	specific, wildcard := b.findProcListeningSockets(ip, port)
	candidates := specific
	if len(candidates) == 0 {
		candidates = wildcard
	}
	if len(candidates) == 0 {
		return errors.New("opencode listener verification failed: no matching listening socket")
	}
	if checkUID {
		for _, c := range candidates {
			if c.uid != b.uid {
				return errors.New("opencode listener verification failed: listener uid mismatch")
			}
		}
	}

	owned := b.procSocketInodes(pidStr)
	if allListenInodesOwned(candidates, owned) {
		return nil
	}
	for _, desc := range loadDescendants() {
		for ino := range b.procSocketInodes(desc) {
			owned[ino] = struct{}{}
		}
		if allListenInodesOwned(candidates, owned) {
			return nil
		}
	}
	return errors.New("opencode listener verification failed: port not owned by registered opencode process")
}

func allListenInodesOwned(candidates []ocProcListenSocket, owned map[string]struct{}) bool {
	if len(candidates) == 0 {
		return false
	}
	for _, c := range candidates {
		if c.inode == "" || c.inode == "0" {
			return false
		}
		if _, ok := owned[c.inode]; !ok {
			return false
		}
	}
	return true
}

func (b *OpenCodeBridge) findProcListeningSockets(target net.IP, port int) (specific, wildcard []ocProcListenSocket) {
	tables := []string{"tcp6"}
	if target.To4() != nil {
		tables = []string{"tcp", "tcp6"}
	}
	for _, table := range tables {
		raw, err := b.rd.readFile(proto.ReadOpenCodeService, filepath.Join(b.procRoot, "net", table)) // (whose the port is: part of reading OpenCode's service, told so in its label)
		if err != nil {
			continue
		}
		lines := strings.Split(string(raw), "\n")
		for i := 1; i < len(lines); i++ {
			fields := strings.Fields(lines[i])
			if len(fields) < 10 || fields[3] != "0A" {
				continue
			}
			hexIP, hexPort, ok := strings.Cut(fields[1], ":")
			if !ok {
				continue
			}
			p, err := strconv.ParseUint(hexPort, 16, 64)
			if err != nil || int(p) != port {
				continue
			}
			matched, isSpec := matchProcNetListenAddr(table, hexIP, target)
			if !matched {
				continue
			}
			uidVal, err := strconv.ParseUint(fields[7], 10, 32)
			if err != nil {
				continue
			}
			rec := ocProcListenSocket{
				uid:   uint32(uidVal),
				inode: fields[9],
			}
			if isSpec {
				specific = append(specific, rec)
			} else {
				wildcard = append(wildcard, rec)
			}
		}
	}
	return specific, wildcard
}

func matchProcNetListenAddr(table, hexIP string, target net.IP) (matched bool, specific bool) {
	switch table {
	case "tcp":
		ip4 := target.To4()
		if ip4 == nil || len(hexIP) != 8 {
			return false, false
		}
		v, err := strconv.ParseUint(hexIP, 16, 32)
		if err != nil {
			return false, false
		}
		var b [4]byte
		binary.NativeEndian.PutUint32(b[:], uint32(v))
		lip := net.IP(b[:])
		if lip.Equal(ip4) {
			return true, true
		}
		if lip.Equal(net.IPv4zero) {
			return true, false
		}
		return false, false

	case "tcp6":
		if len(hexIP) != 32 {
			return false, false
		}
		var b [16]byte
		for i := 0; i < 4; i++ {
			v, err := strconv.ParseUint(hexIP[i*8:(i+1)*8], 16, 32)
			if err != nil {
				return false, false
			}
			binary.NativeEndian.PutUint32(b[i*4:(i+1)*4], uint32(v))
		}
		lip := net.IP(b[:])
		if lip.Equal(target) {
			return true, true
		}
		if lip.Equal(net.IPv6zero) {
			return true, false
		}
		return false, false
	default:
		return false, false
	}
}

func (b *OpenCodeBridge) procSocketInodes(pidStr string) map[string]struct{} {
	out := make(map[string]struct{})
	fdDir := filepath.Join(b.procRoot, pidStr, "fd")
	names, err := b.rd.readDirNames(proto.ReadOpenCodeService, fdDir)
	if err != nil {
		return out
	}
	for _, name := range names {
		target, err := b.rd.readLink(proto.ReadOpenCodeService, filepath.Join(fdDir, name))
		if err != nil {
			continue
		}
		if rest, ok := strings.CutPrefix(target, "socket:["); ok && strings.HasSuffix(rest, "]") {
			ino := strings.TrimSuffix(rest, "]")
			if ino != "" && ino != "0" {
				out[ino] = struct{}{}
			}
		}
	}
	return out
}

func (b *OpenCodeBridge) procDescendantPIDs(rootPID string, checkUID bool) []string {
	entries, err := b.rd.readDirNames(proto.ReadProc, b.procRoot)
	if err != nil {
		return nil
	}
	children := make(map[string][]string)
	for _, name := range entries {
		if !isAllDigits(name) || name == rootPID {
			continue
		}
		pidDir := filepath.Join(b.procRoot, name)
		if checkUID && !b.rd.ownedByUID(proto.ReadProc, pidDir, b.uid) {
			continue
		}
		raw, err := b.rd.readFile(proto.ReadProc, filepath.Join(pidDir, "stat"))
		if err != nil {
			continue
		}
		s := strings.ReplaceAll(string(raw), "\n", " ")
		idx := strings.LastIndex(s, ") ")
		if idx < 0 {
			continue
		}
		fields := strings.Fields(s[idx+2:])
		if len(fields) < 2 || !isAllDigits(fields[1]) {
			continue
		}
		ppid := fields[1]
		children[ppid] = append(children[ppid], name)
	}
	var out []string
	queue := []string{rootPID}
	seen := map[string]struct{}{rootPID: {}}
	for len(queue) > 0 && len(out) < ocMaxDescendantPIDs {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if _, dup := seen[ch]; dup {
				continue
			}
			seen[ch] = struct{}{}
			out = append(out, ch)
			queue = append(queue, ch)
			if len(out) >= ocMaxDescendantPIDs {
				break
			}
		}
	}
	return out
}

func (b *OpenCodeBridge) doJSON(ctx context.Context, ep *ocActiveEndpoint, method, path string, reqBody []byte, maxRespBytes int64) (int, []byte, error) {
	assertDeclaredEgress(proto.EgressOpenCodeLocal)
	return b.httpClient.doJSON(withOpenCodeVerifyPID(ctx, ep.pid), ep.baseURL, ep.password, method, path, reqBody, maxRespBytes)
}

func (b *OpenCodeBridge) probeService(ctx context.Context, baseURL string, reg ocServiceRegistration) (*ocActiveEndpoint, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, ocProbeTimeout)
	defer cancel()

	// SecAudit Item #15: NEVER send Basic Auth credentials before identifying
	// the target service as OpenCode. First probe /api/info without credentials:
	// only proceed with Basic Auth if the server either already returned valid
	// OpenCode 2.x info or answered with OpenCode's UnauthorizedError challenge.
	unauthEP := &ocActiveEndpoint{
		baseURL: baseURL,
		version: reg.Version,
		pid:     reg.PID,
	}
	status, body, err := b.doJSON(probeCtx, unauthEP, "GET", "/api/info", nil, ocMaxResponseBytes)
	if err != nil {
		return nil, false
	}

	ep := &ocActiveEndpoint{
		baseURL:  baseURL,
		password: reg.Password,
		version:  reg.Version,
		pid:      reg.PID,
	}
	if status < 200 || status >= 300 {
		if reg.Password == "" || !isOpenCodeAuthChallenge(status, body) {
			return nil, false
		}
		status, body, err = b.doJSON(probeCtx, ep, "GET", "/api/info", nil, ocMaxResponseBytes)
		if err != nil || status < 200 || status >= 300 {
			return nil, false
		}
	}
	var info ocAPIInfo
	if err := json.Unmarshal(body, &info); err != nil || info.PID <= 0 || strings.TrimSpace(info.Version) == "" {
		return nil, false
	}
	if reg.PID > 0 && info.PID != reg.PID {
		return nil, false
	}
	if reg.Version != "" && info.Version != reg.Version {
		return nil, false
	}
	if !isOpenCode2xVersion(info.Version) {
		return nil, false
	}
	ep.version = info.Version
	ep.pid = info.PID

	// Verify 2.x endpoints answer (reject servers missing the 2.x permission/session API).
	if !b.checkV2Endpoints(probeCtx, ep) {
		return nil, false
	}
	return ep, true
}

func (b *OpenCodeBridge) checkV2Endpoints(ctx context.Context, ep *ocActiveEndpoint) bool {
	status, _, err := b.doJSON(ctx, ep, "GET", "/api/session/active", nil, 4096)
	if err == nil && status >= 200 && status < 300 {
		return true
	}
	// Fallback check: /api/permission/request also exists in 2.x.
	status2, _, err2 := b.doJSON(ctx, ep, "GET", "/api/permission/request", nil, 4096)
	return err2 == nil && status2 >= 200 && status2 < 300
}

func (b *OpenCodeBridge) streamEvents(ctx context.Context, ep *ocActiveEndpoint) (bool, error) {
	assertDeclaredEgress(proto.EgressOpenCodeLocal)
	streamCtx, streamCancel := context.WithCancel(ctx)
	_, body, err := b.streamClient.openStream(withOpenCodeVerifyPID(streamCtx, ep.pid), ep.baseURL, ep.password, "/api/event")
	if err != nil {
		streamCancel()
		return false, err
	}

	b.mu.Lock()
	if b.stopped || ctx.Err() != nil {
		b.mu.Unlock()
		streamCancel()
		_ = body.Close()
		return false, ctx.Err()
	}
	b.connGen++
	gen := b.connGen
	b.activeEP = ep
	b.activeGen = gen
	b.mu.Unlock()

	tracker := newOCStreamTracker()
	conn := newOCConnHandle(ep, gen, streamCtx, streamCancel, tracker)
	var resyncWg sync.WaitGroup

	defer func() {
		// Clear active connection BEFORE cancelling/waiting so any in-flight
		// respond or register checks fail closed immediately.
		b.mu.Lock()
		stopped := b.stopped
		if b.activeEP == ep && b.activeGen == gen {
			b.activeEP = nil
			b.activeGen = 0
		}
		b.mu.Unlock()
		// Close handle, cancel streamCtx, and drain any in-flight reply POSTs
		// so no stale answer from this generation can survive across reconnect.
		conn.closeAndDrain()
		_ = body.Close()
		// Wait for all resync goroutines to exit completely before closing the
		// tracker and resolving pending entries so no stale resync or late
		// registration can leave an orphan card even when ctx was cancelled.
		resyncWg.Wait()
		reason := proto.PermissionReasonDisconnected
		if stopped {
			reason = proto.PermissionReasonShutdown
		} else if ctx.Err() != nil {
			reason = proto.PermissionReasonClosed
		}
		tracker.closeAndResolve(b.perms, ocConnPrefix(gen), reason)
	}()

	if b.log != nil {
		b.log.Info("opencode bridge connected", "version", ep.version, "pid", ep.pid)
	}

	// Re-list immediately after opening the stream so any pending prompts are
	// picked up even if the server delays or omits server.connected.
	resyncDone := make(chan struct{})
	resyncWg.Add(1)
	go func() {
		defer resyncWg.Done()
		defer close(resyncDone)
		b.resyncPending(streamCtx, conn)
	}()

	reader := bufio.NewReaderSize(body, 16<<10)
	var dataBuf bytes.Buffer
	frameOverflow := false
	resyncedOnConnected := false

	dispatch := func() {
		if frameOverflow {
			frameOverflow = false
			dataBuf.Reset()
			return
		}
		if dataBuf.Len() == 0 {
			return
		}
		payload := bytes.TrimSpace(dataBuf.Bytes())
		dataBuf.Reset()
		if len(payload) == 0 {
			return
		}
		if b.handleSSEPayload(conn, payload) && !resyncedOnConnected {
			resyncedOnConnected = true
			select {
			case <-resyncDone:
				resyncWg.Add(1)
				go func() {
					defer resyncWg.Done()
					b.resyncPending(streamCtx, conn)
				}()
			default:
			}
		}
	}

	for {
		line, err := readBoundedLine(reader, ocMaxSSELineBytes)
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				dispatch()
			} else if strings.HasPrefix(line, ":") {
				// SSE comment / keepalive.
			} else if rest, ok := strings.CutPrefix(line, "data:"); ok {
				if !frameOverflow {
					rest = strings.TrimPrefix(rest, " ")
					need := len(rest)
					if dataBuf.Len() > 0 {
						need++
					}
					if dataBuf.Len()+need > ocMaxSSELineBytes {
						frameOverflow = true
						dataBuf.Reset()
					} else {
						if dataBuf.Len() > 0 {
							dataBuf.WriteByte('\n')
						}
						dataBuf.WriteString(rest)
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				dispatch()
				return true, io.EOF
			}
			return true, err
		}
	}
}

func readBoundedLine(r *bufio.Reader, maxBytes int) (string, error) {
	var buf bytes.Buffer
	for {
		frag, isPrefix, err := r.ReadLine()
		if len(frag) > 0 && buf.Len() < maxBytes {
			take := len(frag)
			if buf.Len()+take > maxBytes {
				take = maxBytes - buf.Len()
			}
			buf.Write(frag[:take])
		}
		if err != nil {
			return buf.String(), err
		}
		if !isPrefix {
			return buf.String() + "\n", nil
		}
	}
}

// handleSSEPayload processes one SSE data frame and reports true when the event
// was "server.connected".
func (b *OpenCodeBridge) handleSSEPayload(conn *ocConnHandle, payload []byte) bool {
	var env struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		return false
	}
	switch env.Type {
	case "server.connected":
		return true
	case "permission.asked":
		var req ocPermissionRequest
		if json.Unmarshal(env.Data, &req) == nil {
			b.registerPermission(conn, req)
		}
	case "permission.replied":
		var ev struct {
			SessionID string `json:"sessionID"`
			RequestID string `json:"requestID"`
			Reply     string `json:"reply"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && ev.RequestID != "" {
			conn.tracker.resolveItem(b.perms, conn.gen, "perm", ev.SessionID, ev.RequestID, proto.PermissionReasonTerminal, strings.TrimSpace(ev.Reply))
		}
	case "form.created":
		var wrapper struct {
			Form *ocFormInfo `json:"form"`
		}
		if json.Unmarshal(env.Data, &wrapper) == nil && wrapper.Form != nil {
			b.registerForm(conn, *wrapper.Form)
		} else {
			var direct ocFormInfo
			if json.Unmarshal(env.Data, &direct) == nil && direct.ID != "" {
				b.registerForm(conn, direct)
			}
		}
	case "form.replied":
		var ev struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && ev.ID != "" {
			conn.tracker.resolveItem(b.perms, conn.gen, "form", ev.SessionID, ev.ID, proto.PermissionReasonTerminal, "")
		}
	case "form.cancelled":
		var ev struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && ev.ID != "" {
			conn.tracker.resolveItem(b.perms, conn.gen, "form", ev.SessionID, ev.ID, proto.PermissionReasonClosed, "")
		}
	case "session.deleted":
		var ev struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && strings.TrimSpace(ev.SessionID) != "" {
			sid := strings.TrimSpace(ev.SessionID)
			b.forgetSession(sid)
			conn.tracker.resolveSessionDeleted(b.perms, conn.gen, sid)
		}
	}
	return false
}

func (b *OpenCodeBridge) rememberSession(sid string) {
	sid = strings.TrimSpace(sid)
	if sid == "" || sid == "global" {
		return
	}
	b.mu.Lock()
	if b.knownSessions == nil {
		b.knownSessions = make(map[string]struct{})
	}
	if _, exists := b.knownSessions[sid]; !exists && len(b.knownSessions) >= ocMaxKnownSessions {
		for old := range b.knownSessions {
			delete(b.knownSessions, old)
			break
		}
	}
	b.knownSessions[sid] = struct{}{}
	b.mu.Unlock()
}

func (b *OpenCodeBridge) forgetSession(sid string) {
	b.mu.Lock()
	delete(b.knownSessions, sid)
	b.mu.Unlock()
}

func (b *OpenCodeBridge) resyncPending(ctx context.Context, conn *ocConnHandle) {
	if b.perms == nil || ctx.Err() != nil || !b.isConnActive(conn.ep, conn.gen) {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, b.requestTimeout)
	defer cancel()

	sessions := make(map[string]struct{})
	b.mu.Lock()
	for sid := range b.knownSessions {
		sessions[sid] = struct{}{}
	}
	b.mu.Unlock()

	for _, sid := range b.fetchActiveSessionIDs(syncCtx, conn.ep) {
		if len(sessions) < ocMaxKnownSessions {
			sessions[sid] = struct{}{}
		}
		b.rememberSession(sid)
	}

	// Best-effort global/location lists first (discovers any session IDs not in active).
	for _, perm := range b.fetchPermissionList(syncCtx, conn.ep, "/api/permission/request") {
		if b.registerPermission(conn, perm) != "" && len(sessions) < ocMaxKnownSessions {
			sessions[perm.SessionID] = struct{}{}
		}
	}
	for _, form := range b.fetchFormList(syncCtx, conn.ep, "/api/form") {
		if b.registerForm(conn, form) != "" && len(sessions) < ocMaxKnownSessions {
			sessions[form.SessionID] = struct{}{}
		}
	}

	// Per-session lists as documented in OpenCode 2.x API.
	for sid := range sessions {
		if syncCtx.Err() != nil || !b.isConnActive(conn.ep, conn.gen) {
			return
		}
		escaped := url.PathEscape(sid)
		for _, perm := range b.fetchPermissionList(syncCtx, conn.ep, "/api/session/"+escaped+"/permission") {
			b.registerPermission(conn, perm)
		}
		for _, form := range b.fetchFormList(syncCtx, conn.ep, "/api/session/"+escaped+"/form") {
			b.registerForm(conn, form)
		}
	}
}

func (b *OpenCodeBridge) fetchActiveSessionIDs(ctx context.Context, ep *ocActiveEndpoint) []string {
	status, body, err := b.doJSON(ctx, ep, "GET", "/api/session/active", nil, ocMaxResponseBytes)
	if err != nil || status < 200 || status >= 300 {
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil || len(env.Data) == 0 {
		return nil
	}
	var out []string
	var asMap map[string]json.RawMessage
	if json.Unmarshal(env.Data, &asMap) == nil {
		for sid := range asMap {
			sid = strings.TrimSpace(sid)
			if sid != "" && sid != "global" {
				out = append(out, sid)
			}
		}
		return out
	}
	var asStrings []string
	if json.Unmarshal(env.Data, &asStrings) == nil {
		for _, sid := range asStrings {
			sid = strings.TrimSpace(sid)
			if sid != "" && sid != "global" {
				out = append(out, sid)
			}
		}
		return out
	}
	var asObjs []struct {
		ID        string `json:"id"`
		SessionID string `json:"sessionID"`
	}
	if json.Unmarshal(env.Data, &asObjs) == nil {
		for _, item := range asObjs {
			sid := strings.TrimSpace(item.ID)
			if sid == "" {
				sid = strings.TrimSpace(item.SessionID)
			}
			if sid != "" && sid != "global" {
				out = append(out, sid)
			}
		}
	}
	return out
}

func (b *OpenCodeBridge) fetchPermissionList(ctx context.Context, ep *ocActiveEndpoint, path string) []ocPermissionRequest {
	status, body, err := b.doJSON(ctx, ep, "GET", path, nil, ocMaxResponseBytes)
	if err != nil || status < 200 || status >= 300 {
		return nil
	}
	var env struct {
		Data []ocPermissionRequest `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil {
		return nil
	}
	return env.Data
}

func (b *OpenCodeBridge) fetchFormList(ctx context.Context, ep *ocActiveEndpoint, path string) []ocFormInfo {
	status, body, err := b.doJSON(ctx, ep, "GET", path, nil, ocMaxResponseBytes)
	if err != nil || status < 200 || status >= 300 {
		return nil
	}
	var env struct {
		Data []ocFormInfo `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil {
		return nil
	}
	return env.Data
}

func sanitizeOpenCodeAction(action string) string {
	action = strings.TrimSpace(action)
	if proto.ValidPermissionToolName(action) {
		return action
	}
	return ocDefaultPermToolName
}

func hasNonEmptyOpenCodeSave(save []string) bool {
	for _, s := range save {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

func (b *OpenCodeBridge) registerPermission(conn *ocConnHandle, req ocPermissionRequest) string {
	if b.perms == nil || conn == nil {
		return ""
	}
	req.ID = strings.TrimSpace(req.ID)
	req.SessionID = strings.TrimSpace(req.SessionID)
	if req.ID == "" || req.SessionID == "" || req.SessionID == "global" {
		return ""
	}
	b.rememberSession(req.SessionID)

	resources := req.Resources
	if resources == nil {
		resources = []string{}
	}
	payloadBytes, err := json.Marshal(ocPermissionWirePayload{
		RequestID: req.ID,
		Action:    req.Action,
		Resources: resources,
		Save:      req.Save,
		Message:   req.Message,
		Metadata:  req.Metadata,
		Source:    req.Source,
	})
	if err != nil || len(payloadBytes) > proto.MaxPermissionToolInputBytes {
		return ""
	}

	if b.beforeRegisterFn != nil {
		b.beforeRegisterFn()
	}

	extKey := ocExternalKey(conn.gen, req.SessionID, "perm", req.ID)
	allowAlways := hasNonEmptyOpenCodeSave(req.Save)
	validate := func(params proto.PermissionDecideParams) error {
		return validateOpenCodePermissionParams(allowAlways, params)
	}
	respond := func(params proto.PermissionDecideParams) error {
		return b.replyPermission(conn, req.SessionID, req.ID, params)
	}
	info := proto.PermissionRequestInfo{
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindPermission,
		SessionID: req.SessionID,
		ToolName:  sanitizeOpenCodeAction(req.Action),
		ToolInput: json.RawMessage(payloadBytes),
	}
	return conn.tracker.register("perm", req.ID, req.SessionID, extKey,
		func() bool { return b.isConnActive(conn.ep, conn.gen) },
		func() (string, bool) { return b.perms.RegisterExternal(info, extKey, validate, respond) },
	)
}

func (b *OpenCodeBridge) registerForm(conn *ocConnHandle, form ocFormInfo) string {
	if b.perms == nil || conn == nil {
		return ""
	}
	form.ID = strings.TrimSpace(form.ID)
	form.SessionID = strings.TrimSpace(form.SessionID)
	if form.ID == "" || form.SessionID == "" || form.SessionID == "global" {
		return ""
	}
	if len(bytes.TrimSpace(form.Fields)) == 0 || !json.Valid(form.Fields) {
		return ""
	}
	var parsedFields []ocHostFormField
	if err := json.Unmarshal(form.Fields, &parsedFields); err != nil || len(parsedFields) == 0 {
		return ""
	}
	b.rememberSession(form.SessionID)

	payloadBytes, err := json.Marshal(ocFormWirePayload{
		FormID:   form.ID,
		Title:    form.Title,
		Fields:   form.Fields,
		Metadata: form.Metadata,
	})
	if err != nil || len(payloadBytes) > proto.MaxPermissionToolInputBytes {
		return ""
	}

	if b.beforeRegisterFn != nil {
		b.beforeRegisterFn()
	}

	extKey := ocExternalKey(conn.gen, form.SessionID, "form", form.ID)
	fieldsCopy := append([]ocHostFormField(nil), parsedFields...)
	validate := func(params proto.PermissionDecideParams) error {
		return validateOpenCodeFormParams(fieldsCopy, params)
	}
	respond := func(params proto.PermissionDecideParams) error {
		return b.replyForm(conn, form.SessionID, form.ID, params)
	}
	info := proto.PermissionRequestInfo{
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindForm,
		SessionID: form.SessionID,
		ToolName:  ocFormToolName,
		ToolInput: json.RawMessage(payloadBytes),
	}
	return conn.tracker.register("form", form.ID, form.SessionID, extKey,
		func() bool { return b.isConnActive(conn.ep, conn.gen) },
		func() (string, bool) { return b.perms.RegisterExternal(info, extKey, validate, respond) },
	)
}

func validateOpenCodePermissionParams(allowAlways bool, params proto.PermissionDecideParams) error {
	if len(bytes.TrimSpace(params.Answer)) > 0 || len(bytes.TrimSpace(params.UpdatedInput)) > 0 || len(bytes.TrimSpace(params.UpdatedPermissions)) > 0 {
		return errors.New("unexpected payload fields for opencode permission decision")
	}
	decision := strings.TrimSpace(params.Behavior)
	switch decision {
	case proto.PermissionBehaviorOnce:
		if strings.TrimSpace(params.Message) != "" {
			return errors.New("message is only allowed when rejecting")
		}
		return nil
	case proto.PermissionBehaviorAlways:
		if !allowAlways {
			return errors.New("always allow is not available for this permission request")
		}
		if strings.TrimSpace(params.Message) != "" {
			return errors.New("message is only allowed when rejecting")
		}
		return nil
	case proto.PermissionBehaviorReject:
		if !utf8.ValidString(params.Message) {
			return errors.New("invalid message encoding")
		}
		if utf8.RuneCountInString(strings.TrimSpace(params.Message)) > ocMaxRejectMsgRunes {
			return errors.New("reject message too long")
		}
		return nil
	default:
		return errors.New("invalid opencode permission decision")
	}
}

func validateOpenCodeFormParams(fields []ocHostFormField, params proto.PermissionDecideParams) error {
	if len(bytes.TrimSpace(params.UpdatedInput)) > 0 || len(bytes.TrimSpace(params.UpdatedPermissions)) > 0 {
		return errors.New("unexpected payload fields for opencode form decision")
	}
	switch strings.TrimSpace(params.Behavior) {
	case proto.PermissionBehaviorAnswer:
		if strings.TrimSpace(params.Message) != "" {
			return errors.New("message is not allowed for opencode form answer")
		}
		_, err := validateHostOpenCodeFormAnswer(fields, params.Answer)
		return err
	case proto.PermissionBehaviorCancel:
		if len(bytes.TrimSpace(params.Answer)) > 0 {
			return errors.New("answer is not allowed when cancelling a form")
		}
		if !utf8.ValidString(params.Message) {
			return errors.New("invalid message encoding")
		}
		if utf8.RuneCountInString(strings.TrimSpace(params.Message)) > ocMaxRejectMsgRunes {
			return errors.New("cancel message too long")
		}
		return nil
	default:
		return errors.New("invalid opencode form behavior")
	}
}

func (b *OpenCodeBridge) replyPermission(conn *ocConnHandle, sessionID, requestID string, params proto.PermissionDecideParams) error {
	if conn == nil || !b.isConnActive(conn.ep, conn.gen) || !conn.acquireReply() {
		return errors.New("opencode service connection replaced or disconnected")
	}
	defer conn.releaseReply()
	if b.beforeReplyFn != nil {
		b.beforeReplyFn()
	}
	if !b.isConnActive(conn.ep, conn.gen) || conn.ctx.Err() != nil {
		return errors.New("opencode service connection replaced or disconnected")
	}
	decision := strings.TrimSpace(params.Behavior)
	payload := struct {
		Decision string `json:"decision"`
		Message  string `json:"message,omitempty"`
	}{
		Decision: decision,
	}
	if decision == proto.PermissionBehaviorReject {
		payload.Message = strings.TrimSpace(params.Message)
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode reply failed: %w", err)
	}
	reqCtx, cancel := context.WithTimeout(conn.ctx, b.requestTimeout)
	defer cancel()

	path := "/api/session/" + url.PathEscape(sessionID) + "/permission/" + url.PathEscape(requestID) + "/reply"
	status, respBody, err := b.doJSON(reqCtx, conn.ep, "POST", path, bodyBytes, 4096)
	if err != nil {
		return fmt.Errorf("opencode service unreachable: %w", err)
	}
	replyErr := classifyOpenCodeReplyErr(status, respBody)
	if replyErr == nil || errors.Is(replyErr, errExternalAlreadyTerminal) {
		conn.tracker.markSettled("perm", requestID)
	}
	return replyErr
}

func (b *OpenCodeBridge) replyForm(conn *ocConnHandle, sessionID, formID string, params proto.PermissionDecideParams) error {
	if conn == nil || !b.isConnActive(conn.ep, conn.gen) || !conn.acquireReply() {
		return errors.New("opencode service connection replaced or disconnected")
	}
	defer conn.releaseReply()
	if b.beforeReplyFn != nil {
		b.beforeReplyFn()
	}
	if !b.isConnActive(conn.ep, conn.gen) || conn.ctx.Err() != nil {
		return errors.New("opencode service connection replaced or disconnected")
	}
	behavior := strings.TrimSpace(params.Behavior)
	var (
		path      string
		bodyBytes []byte
		err       error
	)
	switch behavior {
	case proto.PermissionBehaviorAnswer:
		trimmed := bytes.TrimSpace(params.Answer)
		path = "/api/session/" + url.PathEscape(sessionID) + "/form/" + url.PathEscape(formID) + "/reply"
		bodyBytes, err = json.Marshal(struct {
			Answer json.RawMessage `json:"answer"`
		}{Answer: trimmed})
	case proto.PermissionBehaviorCancel:
		path = "/api/session/" + url.PathEscape(sessionID) + "/form/" + url.PathEscape(formID) + "/cancel"
		msg := strings.TrimSpace(params.Message)
		if msg != "" {
			bodyBytes, err = json.Marshal(struct {
				Message string `json:"message"`
			}{Message: msg})
		} else {
			bodyBytes = []byte(`{}`)
		}
	default:
		return errors.New("invalid opencode form behavior")
	}
	if err != nil {
		return fmt.Errorf("encode form reply failed: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(conn.ctx, b.requestTimeout)
	defer cancel()
	status, respBody, err := b.doJSON(reqCtx, conn.ep, "POST", path, bodyBytes, 4096)
	if err != nil {
		return fmt.Errorf("opencode service unreachable: %w", err)
	}
	replyErr := classifyOpenCodeReplyErr(status, respBody)
	if replyErr == nil || errors.Is(replyErr, errExternalAlreadyTerminal) {
		conn.tracker.markSettled("form", formID)
	}
	return replyErr
}

func classifyOpenCodeReplyErr(status int, body []byte) error {
	if status >= 200 && status < 300 {
		return nil
	}
	var errObj struct {
		Tag     string `json:"_tag"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &errObj)
	switch {
	case status == 404,
		status == 409,
		errObj.Tag == "PermissionNotFoundError",
		errObj.Tag == "FormNotFoundError",
		errObj.Tag == "FormAlreadySettledError":
		return fmt.Errorf("%w (status %d)", errExternalAlreadyTerminal, status)
	default:
		return fmt.Errorf("opencode service returned status %d", status)
	}
}

// Host-side OpenCode form validation (runs inside externalValidate outside perms.mu).
type ocHostFormWhen struct {
	Key   string          `json:"key"`
	Op    string          `json:"op"`
	Value json.RawMessage `json:"value"`
}

type ocHostFormOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type ocHostFormField struct {
	Key       string             `json:"key"`
	Type      string             `json:"type"`
	Required  bool               `json:"required"`
	Hidden    bool               `json:"hidden"`
	When      []ocHostFormWhen   `json:"when"`
	Format    string             `json:"format"`
	MinLength *int               `json:"minLength"`
	MaxLength *int               `json:"maxLength"`
	Pattern   string             `json:"pattern"`
	Options   []ocHostFormOption `json:"options"`
	Custom    bool               `json:"custom"`
	Minimum   json.RawMessage    `json:"minimum"`
	Maximum   json.RawMessage    `json:"maximum"`
	MinItems  *int               `json:"minItems"`
	MaxItems  *int               `json:"maxItems"`
}

var (
	ocHostEmailRE = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	ocHostDateRE  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

func parseExactJSONRat(raw json.RawMessage) (*big.Rat, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var tok any
	if err := dec.Decode(&tok); err != nil {
		return nil, false
	}
	num, ok := tok.(json.Number)
	if !ok {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(strings.TrimSpace(num.String()))
	if !ok {
		return nil, false
	}
	return r, true
}

func ocHostWhenEqual(actual any, rawExpected json.RawMessage) bool {
	trimmed := bytes.TrimSpace(rawExpected)
	if len(trimmed) == 0 {
		return false
	}
	switch av := actual.(type) {
	case string:
		var exp string
		return json.Unmarshal(trimmed, &exp) == nil && av == exp
	case bool:
		var exp bool
		return json.Unmarshal(trimmed, &exp) == nil && av == exp
	case int64:
		expR, ok := parseExactJSONRat(trimmed)
		return ok && new(big.Rat).SetInt64(av).Cmp(expR) == 0
	case *big.Rat:
		expR, ok := parseExactJSONRat(trimmed)
		return ok && av != nil && av.Cmp(expR) == 0
	case []string:
		var exp string
		if json.Unmarshal(trimmed, &exp) != nil {
			return false
		}
		for _, item := range av {
			if item == exp {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func ocHostFieldActive(f ocHostFormField, answer map[string]any) bool {
	if len(f.When) == 0 {
		return true
	}
	for _, w := range f.When {
		v, ok := answer[w.Key]
		if !ok || v == nil {
			return false
		}
		hit := ocHostWhenEqual(v, w.Value)
		switch w.Op {
		case "eq":
			if !hit {
				return false
			}
		case "neq":
			if hit {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func decodeHostOCRawObject(trimmed []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil, errors.New("answer must be a valid JSON object")
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("answer must be a valid JSON object")
	}
	out := make(map[string]json.RawMessage)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, errors.New("answer must be a valid JSON object")
		}
		key, ok := kt.(string)
		if !ok {
			return nil, errors.New("answer must be a valid JSON object")
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("duplicate form field %q", key)
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, errors.New("answer must be a valid JSON object")
		}
		out[key] = val
	}
	if _, err := dec.Token(); err != nil {
		return nil, errors.New("answer must be a valid JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("answer must be a valid JSON object")
	}
	return out, nil
}

func validateHostOpenCodeFormAnswer(fields []ocHostFormField, rawAnswer json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(rawAnswer)
	if len(trimmed) == 0 || trimmed[0] != '{' || len(trimmed) > ocMaxFormAnswerBytes {
		return nil, errors.New("answer must be a valid JSON object")
	}
	rawMap, err := decodeHostOCRawObject(trimmed)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]ocHostFormField, len(fields))
	for _, f := range fields {
		if f.Type == "external" {
			return nil, errors.New("form contains an external step that must be handled in the terminal")
		}
		byKey[f.Key] = f
	}
	for k := range rawMap {
		if _, ok := byKey[k]; !ok {
			return nil, fmt.Errorf("unknown form field %q", k)
		}
	}

	parsed := make(map[string]any, len(rawMap))
	whenVals := make(map[string]any, len(rawMap))
	for _, f := range fields {
		rawVal, present := rawMap[f.Key]
		active := ocHostFieldActive(f, whenVals)
		if !present {
			if f.Required && active {
				return nil, fmt.Errorf("missing required form field %q", f.Key)
			}
			continue
		}
		if bytes.Equal(bytes.TrimSpace(rawVal), []byte("null")) {
			return nil, fmt.Errorf("form field %q cannot be null", f.Key)
		}
		if !active {
			return nil, fmt.Errorf("form field %q is not active", f.Key)
		}
		val, cmpVal, err := validateHostOpenCodeFormFieldValue(f, rawVal)
		if err != nil {
			return nil, err
		}
		parsed[f.Key] = val
		whenVals[f.Key] = cmpVal
	}
	return parsed, nil
}

func validateHostOpenCodeFormFieldValue(f ocHostFormField, raw json.RawMessage) (any, any, error) {
	switch f.Type {
	case "string":
		tr := bytes.TrimSpace(raw)
		if len(tr) == 0 || tr[0] != '"' {
			return nil, nil, fmt.Errorf("field %q must be a string", f.Key)
		}
		var s string
		if err := json.Unmarshal(tr, &s); err != nil {
			return nil, nil, fmt.Errorf("field %q must be a string", f.Key)
		}
		if !utf8.ValidString(s) {
			return nil, nil, fmt.Errorf("field %q has invalid UTF-8", f.Key)
		}
		n := utf8.RuneCountInString(s)
		if n > ocMaxAnswerTextRunes {
			return nil, nil, fmt.Errorf("field %q is too long", f.Key)
		}
		if f.Required && len(s) == 0 {
			return nil, nil, fmt.Errorf("missing required form field %q", f.Key)
		}
		if f.MinLength != nil && n < *f.MinLength {
			return nil, nil, fmt.Errorf("field %q is too short", f.Key)
		}
		if f.MaxLength != nil && n > *f.MaxLength {
			return nil, nil, fmt.Errorf("field %q is too long", f.Key)
		}
		if len(s) > 0 {
			if f.Pattern != "" {
				if re, err := regexp.Compile(f.Pattern); err == nil && !re.MatchString(s) {
					return nil, nil, fmt.Errorf("field %q does not match pattern", f.Key)
				}
			}
			switch f.Format {
			case "email":
				if !ocHostEmailRE.MatchString(s) {
					return nil, nil, fmt.Errorf("field %q must be a valid email", f.Key)
				}
			case "uri":
				if u, err := url.Parse(s); err != nil || u.Scheme == "" {
					return nil, nil, fmt.Errorf("field %q must be a valid URI", f.Key)
				}
			case "date":
				if !ocHostDateRE.MatchString(s) {
					return nil, nil, fmt.Errorf("field %q must be a valid date", f.Key)
				}
				if _, err := time.Parse("2006-01-02", s); err != nil {
					return nil, nil, fmt.Errorf("field %q must be a valid date", f.Key)
				}
			case "date-time":
				if _, err := time.Parse(time.RFC3339, s); err != nil {
					return nil, nil, fmt.Errorf("field %q must be a valid date-time", f.Key)
				}
			}
		}
		if len(f.Options) > 0 && !f.Custom {
			ok := false
			for _, opt := range f.Options {
				if opt.Value == s {
					ok = true
					break
				}
			}
			if !ok {
				return nil, nil, fmt.Errorf("invalid option for field %q", f.Key)
			}
		}
		return s, s, nil

	case "integer":
		r, ok := parseExactJSONRat(raw)
		if !ok || !r.IsInt() || !r.Num().IsInt64() {
			return nil, nil, fmt.Errorf("field %q must be an integer", f.Key)
		}
		iv := r.Num().Int64()
		if iv < ocMinSafeInteger || iv > ocMaxSafeInteger {
			return nil, nil, fmt.Errorf("field %q is outside safe integer range", f.Key)
		}
		if minR, hasMin := parseExactJSONRat(f.Minimum); hasMin && r.Cmp(minR) < 0 {
			return nil, nil, fmt.Errorf("field %q is too small", f.Key)
		}
		if maxR, hasMax := parseExactJSONRat(f.Maximum); hasMax && r.Cmp(maxR) > 0 {
			return nil, nil, fmt.Errorf("field %q is too large", f.Key)
		}
		return iv, iv, nil

	case "number":
		r, ok := parseExactJSONRat(raw)
		if !ok {
			return nil, nil, fmt.Errorf("field %q must be a number", f.Key)
		}
		fv, _ := r.Float64()
		if math.IsNaN(fv) || math.IsInf(fv, 0) {
			return nil, nil, fmt.Errorf("field %q must be a finite number", f.Key)
		}
		if minR, hasMin := parseExactJSONRat(f.Minimum); hasMin && r.Cmp(minR) < 0 {
			return nil, nil, fmt.Errorf("field %q is too small", f.Key)
		}
		if maxR, hasMax := parseExactJSONRat(f.Maximum); hasMax && r.Cmp(maxR) > 0 {
			return nil, nil, fmt.Errorf("field %q is too large", f.Key)
		}
		return fv, r, nil

	case "boolean":
		tr := bytes.TrimSpace(raw)
		if !bytes.Equal(tr, []byte("true")) && !bytes.Equal(tr, []byte("false")) {
			return nil, nil, fmt.Errorf("field %q must be a boolean", f.Key)
		}
		var v bool
		if err := json.Unmarshal(tr, &v); err != nil {
			return nil, nil, fmt.Errorf("field %q must be a boolean", f.Key)
		}
		return v, v, nil

	case "multiselect":
		tr := bytes.TrimSpace(raw)
		if len(tr) == 0 || tr[0] != '[' {
			return nil, nil, fmt.Errorf("field %q must be a string array", f.Key)
		}
		var rawItems []json.RawMessage
		if err := json.Unmarshal(tr, &rawItems); err != nil {
			return nil, nil, fmt.Errorf("field %q must be a string array", f.Key)
		}
		if len(rawItems) > ocMaxMultiselectItems {
			return nil, nil, fmt.Errorf("too many selections for field %q", f.Key)
		}
		arr := make([]string, 0, len(rawItems))
		for _, rawItem := range rawItems {
			itr := bytes.TrimSpace(rawItem)
			if len(itr) == 0 || itr[0] != '"' {
				return nil, nil, fmt.Errorf("field %q must be a string array", f.Key)
			}
			var item string
			if err := json.Unmarshal(itr, &item); err != nil {
				return nil, nil, fmt.Errorf("field %q must be a string array", f.Key)
			}
			if !utf8.ValidString(item) || utf8.RuneCountInString(item) > ocMaxAnswerTextRunes {
				return nil, nil, fmt.Errorf("invalid selection in field %q", f.Key)
			}
			arr = append(arr, item)
		}
		if f.Required && len(arr) == 0 {
			return nil, nil, fmt.Errorf("missing required form field %q", f.Key)
		}
		if f.MinItems != nil && len(arr) < *f.MinItems {
			return nil, nil, fmt.Errorf("too few selections for field %q", f.Key)
		}
		if f.MaxItems != nil && len(arr) > *f.MaxItems {
			return nil, nil, fmt.Errorf("too many selections for field %q", f.Key)
		}
		if !f.Custom {
			allowed := make(map[string]struct{}, len(f.Options))
			for _, opt := range f.Options {
				allowed[opt.Value] = struct{}{}
			}
			for _, item := range arr {
				if _, ok := allowed[item]; !ok {
					return nil, nil, fmt.Errorf("invalid option for field %q", f.Key)
				}
			}
		}
		return arr, arr, nil

	default:
		return nil, nil, fmt.Errorf("unsupported form field type %q", f.Type)
	}
}
