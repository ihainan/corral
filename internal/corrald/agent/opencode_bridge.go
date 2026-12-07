//go:build linux

package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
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

type ocStreamTracker struct {
	mu      sync.Mutex
	idToKey map[string]string // "perm:<id>" or "form:<id>" -> externalKey
}

func newOCStreamTracker() *ocStreamTracker {
	return &ocStreamTracker{
		idToKey: make(map[string]string),
	}
}

func (t *ocStreamTracker) record(kind, itemID, extKey string) {
	k := kind + ":" + itemID
	t.mu.Lock()
	if _, exists := t.idToKey[k]; !exists && len(t.idToKey) >= ocMaxTrackedStreamKeys {
		for old := range t.idToKey {
			delete(t.idToKey, old)
			break
		}
	}
	t.idToKey[k] = extKey
	t.mu.Unlock()
}

func (t *ocStreamTracker) lookup(kind, itemID string) string {
	t.mu.Lock()
	key := t.idToKey[kind+":"+itemID]
	t.mu.Unlock()
	return key
}

func (t *ocStreamTracker) forget(kind, itemID string) {
	t.mu.Lock()
	delete(t.idToKey, kind+":"+itemID)
	t.mu.Unlock()
}

func (t *ocStreamTracker) forgetSession(prefix string) {
	t.mu.Lock()
	for k, extKey := range t.idToKey {
		if strings.HasPrefix(extKey, prefix) {
			delete(t.idToKey, k)
		}
	}
	t.mu.Unlock()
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

	mu            sync.Mutex
	stopped       bool
	running       bool
	cancel        context.CancelFunc
	done          chan struct{}
	trackedPIDs   map[int]struct{}
	knownSessions map[string]struct{}
	connGen       uint64
	activeEP      *ocActiveEndpoint
	activeGen     uint64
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
	return &OpenCodeBridge{
		perms:          opts.Perms,
		rd:             rd,
		home:           opts.Home,
		uid:            uid,
		hasUID:         hasUID,
		procRoot:       procRoot,
		stateDir:       opts.ServiceStateDir,
		skipPIDCheck:   opts.SkipPIDCheck,
		skipUIDCheck:   opts.SkipUIDCheck,
		requestTimeout: reqTimeout,
		httpClient:     newOpenCodeLoopbackClient(reqTimeout, ocDialTimeout, 0),
		streamClient:   newOpenCodeLoopbackClient(0, ocStreamDialTimeout, ocStreamHeaderTimeout),
		retryBase:      retryBase,
		retryMax:       retryMax,
		pidCheckPeriod: pidCheck,
		log:            opts.Logger,
		nowFn:          nowFn,
		trackedPIDs:    make(map[int]struct{}),
		knownSessions:  make(map[string]struct{}),
	}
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

func (b *OpenCodeBridge) doJSON(ctx context.Context, ep *ocActiveEndpoint, method, path string, reqBody []byte, maxRespBytes int64) (int, []byte, error) {
	assertDeclaredEgress(proto.EgressOpenCodeLocal)
	return b.httpClient.doJSON(ctx, ep.baseURL, ep.password, method, path, reqBody, maxRespBytes)
}

func (b *OpenCodeBridge) probeService(ctx context.Context, baseURL string, reg ocServiceRegistration) (*ocActiveEndpoint, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, ocProbeTimeout)
	defer cancel()

	ep := &ocActiveEndpoint{
		baseURL:  baseURL,
		password: reg.Password,
		version:  reg.Version,
		pid:      reg.PID,
	}
	status, body, err := b.doJSON(probeCtx, ep, "GET", "/api/info", nil, ocMaxResponseBytes)
	if err != nil || status < 200 || status >= 300 {
		return nil, false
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
	_, body, err := b.streamClient.openStream(streamCtx, ep.baseURL, ep.password, "/api/event")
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
	var resyncWg sync.WaitGroup

	defer func() {
		// Clear active connection BEFORE cancelling/waiting so any in-flight
		// respond or register checks fail closed immediately.
		b.mu.Lock()
		if b.activeEP == ep && b.activeGen == gen {
			b.activeEP = nil
			b.activeGen = 0
		}
		b.mu.Unlock()
		streamCancel()
		_ = body.Close()
		// Wait for all resync goroutines to exit completely before resolving
		// pending entries so no stale resync can register an orphan card.
		resyncWg.Wait()
		if b.perms != nil && ctx.Err() == nil {
			b.perms.ResolveExternalByPrefix(ocConnPrefix(gen), proto.PermissionReasonDisconnected)
		}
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
		b.resyncPending(streamCtx, ep, gen, tracker)
	}()

	reader := bufio.NewReaderSize(body, 16<<10)
	var dataBuf bytes.Buffer
	resyncedOnConnected := false

	dispatch := func() {
		if dataBuf.Len() == 0 {
			return
		}
		payload := bytes.TrimSpace(dataBuf.Bytes())
		dataBuf.Reset()
		if len(payload) == 0 {
			return
		}
		if b.handleSSEPayload(ep, gen, tracker, payload) && !resyncedOnConnected {
			resyncedOnConnected = true
			select {
			case <-resyncDone:
				resyncWg.Add(1)
				go func() {
					defer resyncWg.Done()
					b.resyncPending(streamCtx, ep, gen, tracker)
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
				rest = strings.TrimPrefix(rest, " ")
				if dataBuf.Len() > 0 {
					dataBuf.WriteByte('\n')
				}
				if dataBuf.Len()+len(rest) <= ocMaxSSELineBytes {
					dataBuf.WriteString(rest)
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
func (b *OpenCodeBridge) handleSSEPayload(ep *ocActiveEndpoint, gen uint64, tracker *ocStreamTracker, payload []byte) bool {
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
			b.registerPermission(ep, gen, tracker, req)
		}
	case "permission.replied":
		var ev struct {
			SessionID string `json:"sessionID"`
			RequestID string `json:"requestID"`
			Reply     string `json:"reply"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && ev.RequestID != "" {
			extKey := ""
			if sid := strings.TrimSpace(ev.SessionID); sid != "" {
				extKey = ocExternalKey(gen, sid, "perm", ev.RequestID)
			} else {
				extKey = tracker.lookup("perm", ev.RequestID)
			}
			tracker.forget("perm", ev.RequestID)
			if b.perms != nil && extKey != "" {
				b.perms.ResolveExternal(extKey, proto.PermissionReasonTerminal, strings.TrimSpace(ev.Reply))
			}
		}
	case "form.created":
		var wrapper struct {
			Form *ocFormInfo `json:"form"`
		}
		if json.Unmarshal(env.Data, &wrapper) == nil && wrapper.Form != nil {
			b.registerForm(ep, gen, tracker, *wrapper.Form)
		} else {
			var direct ocFormInfo
			if json.Unmarshal(env.Data, &direct) == nil && direct.ID != "" {
				b.registerForm(ep, gen, tracker, direct)
			}
		}
	case "form.replied":
		var ev struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && ev.ID != "" {
			extKey := ""
			if sid := strings.TrimSpace(ev.SessionID); sid != "" {
				extKey = ocExternalKey(gen, sid, "form", ev.ID)
			} else {
				extKey = tracker.lookup("form", ev.ID)
			}
			tracker.forget("form", ev.ID)
			if b.perms != nil && extKey != "" {
				b.perms.ResolveExternal(extKey, proto.PermissionReasonTerminal, "")
			}
		}
	case "form.cancelled":
		var ev struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && ev.ID != "" {
			extKey := ""
			if sid := strings.TrimSpace(ev.SessionID); sid != "" {
				extKey = ocExternalKey(gen, sid, "form", ev.ID)
			} else {
				extKey = tracker.lookup("form", ev.ID)
			}
			tracker.forget("form", ev.ID)
			if b.perms != nil && extKey != "" {
				b.perms.ResolveExternal(extKey, proto.PermissionReasonClosed, "")
			}
		}
	case "session.deleted":
		var ev struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && strings.TrimSpace(ev.SessionID) != "" {
			sid := strings.TrimSpace(ev.SessionID)
			b.forgetSession(sid)
			prefix := ocSessionPrefix(gen, sid)
			tracker.forgetSession(prefix)
			if b.perms != nil {
				b.perms.ResolveExternalByPrefix(prefix, proto.PermissionReasonClosed)
			}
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

func (b *OpenCodeBridge) resyncPending(ctx context.Context, ep *ocActiveEndpoint, gen uint64, tracker *ocStreamTracker) {
	if b.perms == nil || ctx.Err() != nil || !b.isConnActive(ep, gen) {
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

	for _, sid := range b.fetchActiveSessionIDs(syncCtx, ep) {
		if len(sessions) < ocMaxKnownSessions {
			sessions[sid] = struct{}{}
		}
		b.rememberSession(sid)
	}

	// Best-effort global/location lists first (discovers any session IDs not in active).
	for _, perm := range b.fetchPermissionList(syncCtx, ep, "/api/permission/request") {
		if b.registerPermission(ep, gen, tracker, perm) != "" && len(sessions) < ocMaxKnownSessions {
			sessions[perm.SessionID] = struct{}{}
		}
	}
	for _, form := range b.fetchFormList(syncCtx, ep, "/api/form") {
		if b.registerForm(ep, gen, tracker, form) != "" && len(sessions) < ocMaxKnownSessions {
			sessions[form.SessionID] = struct{}{}
		}
	}

	// Per-session lists as documented in OpenCode 2.x API.
	for sid := range sessions {
		if syncCtx.Err() != nil || !b.isConnActive(ep, gen) {
			return
		}
		escaped := url.PathEscape(sid)
		for _, perm := range b.fetchPermissionList(syncCtx, ep, "/api/session/"+escaped+"/permission") {
			b.registerPermission(ep, gen, tracker, perm)
		}
		for _, form := range b.fetchFormList(syncCtx, ep, "/api/session/"+escaped+"/form") {
			b.registerForm(ep, gen, tracker, form)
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

func (b *OpenCodeBridge) registerPermission(ep *ocActiveEndpoint, gen uint64, tracker *ocStreamTracker, req ocPermissionRequest) string {
	if b.perms == nil {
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
	if !b.isConnActive(ep, gen) {
		return ""
	}

	extKey := ocExternalKey(gen, req.SessionID, "perm", req.ID)
	validate := func(params proto.PermissionDecideParams) error {
		return validateOpenCodePermissionParams(params)
	}
	respond := func(params proto.PermissionDecideParams) error {
		return b.replyPermission(ep, gen, req.SessionID, req.ID, params)
	}
	info := proto.PermissionRequestInfo{
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindPermission,
		SessionID: req.SessionID,
		ToolName:  sanitizeOpenCodeAction(req.Action),
		ToolInput: json.RawMessage(payloadBytes),
	}
	regID, ok := b.perms.RegisterExternal(info, extKey, validate, respond)
	if !ok {
		return ""
	}
	tracker.record("perm", req.ID, extKey)
	return regID
}

func (b *OpenCodeBridge) registerForm(ep *ocActiveEndpoint, gen uint64, tracker *ocStreamTracker, form ocFormInfo) string {
	if b.perms == nil {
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
	if !b.isConnActive(ep, gen) {
		return ""
	}

	extKey := ocExternalKey(gen, form.SessionID, "form", form.ID)
	fieldsCopy := append([]ocHostFormField(nil), parsedFields...)
	validate := func(params proto.PermissionDecideParams) error {
		return validateOpenCodeFormParams(fieldsCopy, params)
	}
	respond := func(params proto.PermissionDecideParams) error {
		return b.replyForm(ep, gen, form.SessionID, form.ID, params)
	}
	info := proto.PermissionRequestInfo{
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindForm,
		SessionID: form.SessionID,
		ToolName:  ocFormToolName,
		ToolInput: json.RawMessage(payloadBytes),
	}
	regID, ok := b.perms.RegisterExternal(info, extKey, validate, respond)
	if !ok {
		return ""
	}
	tracker.record("form", form.ID, extKey)
	return regID
}

func validateOpenCodePermissionParams(params proto.PermissionDecideParams) error {
	if len(bytes.TrimSpace(params.Answer)) > 0 || len(bytes.TrimSpace(params.UpdatedInput)) > 0 || len(bytes.TrimSpace(params.UpdatedPermissions)) > 0 {
		return errors.New("unexpected payload fields for opencode permission decision")
	}
	decision := strings.TrimSpace(params.Behavior)
	switch decision {
	case proto.PermissionBehaviorOnce, proto.PermissionBehaviorAlways:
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

func (b *OpenCodeBridge) replyPermission(ep *ocActiveEndpoint, gen uint64, sessionID, requestID string, params proto.PermissionDecideParams) error {
	if !b.isConnActive(ep, gen) {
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
	reqCtx, cancel := context.WithTimeout(context.Background(), b.requestTimeout)
	defer cancel()

	path := "/api/session/" + url.PathEscape(sessionID) + "/permission/" + url.PathEscape(requestID) + "/reply"
	status, respBody, err := b.doJSON(reqCtx, ep, "POST", path, bodyBytes, 4096)
	if err != nil {
		return fmt.Errorf("opencode service unreachable: %w", err)
	}
	return classifyOpenCodeReplyErr(status, respBody)
}

func (b *OpenCodeBridge) replyForm(ep *ocActiveEndpoint, gen uint64, sessionID, formID string, params proto.PermissionDecideParams) error {
	if !b.isConnActive(ep, gen) {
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

	reqCtx, cancel := context.WithTimeout(context.Background(), b.requestTimeout)
	defer cancel()
	status, respBody, err := b.doJSON(reqCtx, ep, "POST", path, bodyBytes, 4096)
	if err != nil {
		return fmt.Errorf("opencode service unreachable: %w", err)
	}
	return classifyOpenCodeReplyErr(status, respBody)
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

func validateHostOpenCodeFormAnswer(fields []ocHostFormField, rawAnswer json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(rawAnswer)
	if len(trimmed) == 0 || trimmed[0] != '{' || len(trimmed) > ocMaxFormAnswerBytes {
		return nil, errors.New("answer must be a valid JSON object")
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawMap); err != nil {
		return nil, errors.New("answer must be a valid JSON object")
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
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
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
		if minR, hasMin := parseExactJSONRat(f.Minimum); hasMin && r.Cmp(minR) < 0 {
			return nil, nil, fmt.Errorf("field %q is too small", f.Key)
		}
		if maxR, hasMax := parseExactJSONRat(f.Maximum); hasMax && r.Cmp(maxR) > 0 {
			return nil, nil, fmt.Errorf("field %q is too large", f.Key)
		}
		iv := r.Num().Int64()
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
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, nil, fmt.Errorf("field %q must be a boolean", f.Key)
		}
		return v, v, nil

	case "multiselect":
		var arr []string
		if err := json.Unmarshal(raw, &arr); err != nil {
			return nil, nil, fmt.Errorf("field %q must be a string array", f.Key)
		}
		if arr == nil {
			arr = []string{}
		}
		if len(arr) > ocMaxMultiselectItems {
			return nil, nil, fmt.Errorf("too many selections for field %q", f.Key)
		}
		for _, item := range arr {
			if !utf8.ValidString(item) || utf8.RuneCountInString(item) > ocMaxAnswerTextRunes {
				return nil, nil, fmt.Errorf("invalid selection in field %q", f.Key)
			}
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
