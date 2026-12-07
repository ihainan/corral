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
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	ocPermIDPrefix = "oc:perm:"
	ocFormIDPrefix = "oc:form:"

	ocFormToolName        = "opencode_form"
	ocDefaultPermToolName = "opencode_permission"

	ocMaxServiceJSONBytes   = 16 << 10
	ocMaxResponseBytes      = 1 << 20
	ocMaxSSELineBytes       = 512 << 10
	ocProbeTimeout          = 2 * time.Second
	ocRequestTimeout        = 8 * time.Second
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
	HTTPClient      *http.Client
	StreamClient    *http.Client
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

// OpenCodeBridge watches the user's shared OpenCode 2.x HTTP service (only
// while at least one service-backed OpenCode agent known to Corral is running
// on the host), mirrors pending permissions and forms into PermissionRegistry
// keyed by OpenCode session ID, and routes gateway answers back to OpenCode.
type OpenCodeBridge struct {
	perms          *PermissionRegistry
	rd             *capReader
	home           string
	uid            uint32
	hasUID         bool
	procRoot       string
	stateDir       string
	skipPIDCheck   bool
	skipUIDCheck   bool
	httpClient     *http.Client
	streamClient   *http.Client
	retryBase      time.Duration
	retryMax       time.Duration
	pidCheckPeriod time.Duration
	log            *slog.Logger
	nowFn          func() time.Time

	mu            sync.Mutex
	stopped       bool
	running       bool
	cancel        context.CancelFunc
	done          chan struct{}
	trackedPIDs   map[int]struct{}
	knownSessions map[string]struct{}
	activeEP      *ocActiveEndpoint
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
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: ocRequestTimeout,
			Transport: &http.Transport{
				DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
			},
			CheckRedirect: noRedirect,
		}
	}
	streamClient := opts.StreamClient
	if streamClient == nil {
		streamClient = &http.Client{
			Transport: &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				ResponseHeaderTimeout: 10 * time.Second,
			},
			CheckRedirect: noRedirect,
		}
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
		httpClient:     httpClient,
		streamClient:   streamClient,
		retryBase:      retryBase,
		retryMax:       retryMax,
		pidCheckPeriod: pidCheck,
		log:            opts.Logger,
		nowFn:          nowFn,
		trackedPIDs:    make(map[int]struct{}),
		knownSessions:  make(map[string]struct{}),
	}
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
	b.knownSessions = make(map[string]struct{})
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if b.perms != nil {
		b.perms.ResolveAllExternal(proto.PermissionAgentOpenCode, proto.PermissionReasonClosed)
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
		b.perms.ResolveAllExternal(proto.PermissionAgentOpenCode, proto.PermissionReasonShutdown)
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
	defer func() {
		b.mu.Lock()
		b.activeEP = nil
		b.mu.Unlock()
	}()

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
							b.knownSessions = make(map[string]struct{})
							if b.cancel != nil {
								b.cancel()
								b.cancel = nil
							}
						}
						b.mu.Unlock()
						if b.perms != nil {
							b.perms.ResolveAllExternal(proto.PermissionAgentOpenCode, proto.PermissionReasonClosed)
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

		b.mu.Lock()
		b.activeEP = ep
		b.mu.Unlock()

		connected, err := b.streamEvents(ctx, ep)
		b.mu.Lock()
		if b.activeEP == ep {
			b.activeEP = nil
		}
		b.mu.Unlock()

		if ctx.Err() != nil {
			return
		}
		if connected {
			// Stream was live and then dropped: mark currently pending requests
			// disconnected so screen cards can take over while we reconnect.
			if b.perms != nil {
				b.perms.ResolveAllExternal(proto.PermissionAgentOpenCode, proto.PermissionReasonDisconnected)
			}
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

func (b *OpenCodeBridge) serviceRegistrationFiles() []string {
	dir := b.serviceStateDir()
	if dir == "" {
		return nil
	}
	var out []string
	primary := filepath.Join(dir, "service.json")
	if b.rd.isRegularFile(proto.ReadOpenCodeService, primary) {
		out = append(out, primary)
	}
	names, err := b.rd.readDirNames(proto.ReadOpenCodeService, dir)
	if err != nil {
		return out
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
		p := filepath.Join(dir, name)
		fi, err := b.rd.stat(proto.ReadOpenCodeService, p)
		if err != nil || !fi.Mode().IsRegular() {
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
	return out
}

func parseLoopbackHTTPURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return "", false
	}
	if u.Scheme != "http" || u.Host == "" || u.User != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return "", false
	}
	base := &url.URL{
		Scheme: "http",
		Host:   u.Host,
	}
	return base.String(), true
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
	// Require a numeric minor component after "2.".
	minorEnd := 0
	for minorEnd < len(rest) && rest[minorEnd] >= '0' && rest[minorEnd] <= '9' {
		minorEnd++
	}
	return minorEnd > 0
}

func (b *OpenCodeBridge) discoverService(ctx context.Context) (*ocActiveEndpoint, bool) {
	files := b.serviceRegistrationFiles()
	for _, f := range files {
		if b.hasUID && !b.skipUIDCheck && !b.rd.ownedByUID(proto.ReadOpenCodeService, f, b.uid) {
			continue
		}
		raw, err := b.rd.readFileLimit(proto.ReadOpenCodeService, f, ocMaxServiceJSONBytes)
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

func (b *OpenCodeBridge) newRequest(ctx context.Context, ep *ocActiveEndpoint, method, path string, body io.Reader) (*http.Request, error) {
	assertDeclaredEgress(proto.EgressOpenCodeLocal)
	req, err := http.NewRequestWithContext(ctx, method, ep.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	if ep.password != "" {
		req.SetBasicAuth("opencode", ep.password)
	}
	return req, nil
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
	req, err := b.newRequest(probeCtx, ep, http.MethodGet, "/api/info", nil)
	if err != nil {
		return nil, false
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, false
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, ocMaxResponseBytes))
	_ = resp.Body.Close()
	if readErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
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
	req, err := b.newRequest(ctx, ep, http.MethodGet, "/api/session/active", nil)
	if err != nil {
		return false
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true
	}
	// Fallback check: /api/permission/request also exists in 2.x.
	req2, err := b.newRequest(ctx, ep, http.MethodGet, "/api/permission/request", nil)
	if err != nil {
		return false
	}
	resp2, err := b.httpClient.Do(req2)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp2.Body, 4096))
	_ = resp2.Body.Close()
	return resp2.StatusCode >= 200 && resp2.StatusCode < 300
}

func (b *OpenCodeBridge) streamEvents(ctx context.Context, ep *ocActiveEndpoint) (bool, error) {
	req, err := b.newRequest(ctx, ep, http.MethodGet, "/api/event", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := b.streamClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Errorf("opencode /api/event status %d", resp.StatusCode)
	}

	if b.log != nil {
		b.log.Info("opencode bridge connected", "version", ep.version, "pid", ep.pid)
	}

	// Re-list immediately after opening the stream so any pending prompts are
	// picked up even if the server delays or omits server.connected.
	resyncDone := make(chan struct{})
	go func() {
		defer close(resyncDone)
		b.resyncPending(ctx, ep)
	}()

	reader := bufio.NewReaderSize(resp.Body, 16<<10)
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
		if b.handleSSEPayload(ctx, ep, payload) && !resyncedOnConnected {
			resyncedOnConnected = true
			// Wait for initial resync (if still running) then do a quick resync
			// on server.connected only if needed.
			select {
			case <-resyncDone:
				go b.resyncPending(ctx, ep)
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
func (b *OpenCodeBridge) handleSSEPayload(ctx context.Context, ep *ocActiveEndpoint, payload []byte) bool {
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
			b.registerPermission(ep, req)
		}
	case "permission.replied":
		var ev struct {
			SessionID string `json:"sessionID"`
			RequestID string `json:"requestID"`
			Reply     string `json:"reply"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && ev.RequestID != "" {
			if b.perms != nil {
				b.perms.ResolveExternal(ocPermIDPrefix+ev.RequestID, proto.PermissionReasonTerminal, strings.TrimSpace(ev.Reply))
			}
		}
	case "form.created":
		var wrapper struct {
			Form *ocFormInfo `json:"form"`
		}
		if json.Unmarshal(env.Data, &wrapper) == nil && wrapper.Form != nil {
			b.registerForm(ep, *wrapper.Form)
		} else {
			var direct ocFormInfo
			if json.Unmarshal(env.Data, &direct) == nil && direct.ID != "" {
				b.registerForm(ep, direct)
			}
		}
	case "form.replied":
		var ev struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && ev.ID != "" {
			if b.perms != nil {
				b.perms.ResolveExternal(ocFormIDPrefix+ev.ID, proto.PermissionReasonTerminal, "")
			}
		}
	case "form.cancelled":
		var ev struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && ev.ID != "" {
			if b.perms != nil {
				b.perms.ResolveExternal(ocFormIDPrefix+ev.ID, proto.PermissionReasonClosed, "")
			}
		}
	case "session.deleted":
		var ev struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(env.Data, &ev) == nil && ev.SessionID != "" {
			b.forgetSession(ev.SessionID)
			if b.perms != nil {
				b.perms.ResolveExternalBySession(proto.PermissionAgentOpenCode, ev.SessionID, proto.PermissionReasonClosed)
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
	b.knownSessions[sid] = struct{}{}
	b.mu.Unlock()
}

func (b *OpenCodeBridge) forgetSession(sid string) {
	b.mu.Lock()
	delete(b.knownSessions, sid)
	b.mu.Unlock()
}

func (b *OpenCodeBridge) resyncPending(ctx context.Context, ep *ocActiveEndpoint) {
	if b.perms == nil || ctx.Err() != nil {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, ocRequestTimeout)
	defer cancel()

	beforeSeq := b.perms.ExternalSeq()
	liveIDs := make(map[string]struct{})
	sessions := make(map[string]struct{})

	b.mu.Lock()
	for sid := range b.knownSessions {
		sessions[sid] = struct{}{}
	}
	b.mu.Unlock()

	for _, sid := range b.fetchActiveSessionIDs(syncCtx, ep) {
		sessions[sid] = struct{}{}
		b.rememberSession(sid)
	}

	// Best-effort global/location lists first (discovers any session IDs not in active).
	for _, perm := range b.fetchPermissionList(syncCtx, ep, "/api/permission/request") {
		if id := b.registerPermission(ep, perm); id != "" {
			liveIDs[id] = struct{}{}
			sessions[perm.SessionID] = struct{}{}
		}
	}
	for _, form := range b.fetchFormList(syncCtx, ep, "/api/form") {
		if id := b.registerForm(ep, form); id != "" {
			liveIDs[id] = struct{}{}
			sessions[form.SessionID] = struct{}{}
		}
	}

	// Per-session lists as documented in OpenCode 2.x API.
	for sid := range sessions {
		if syncCtx.Err() != nil {
			return
		}
		escaped := url.PathEscape(sid)
		for _, perm := range b.fetchPermissionList(syncCtx, ep, "/api/session/"+escaped+"/permission") {
			if id := b.registerPermission(ep, perm); id != "" {
				liveIDs[id] = struct{}{}
			}
		}
		for _, form := range b.fetchFormList(syncCtx, ep, "/api/session/"+escaped+"/form") {
			if id := b.registerForm(ep, form); id != "" {
				liveIDs[id] = struct{}{}
			}
		}
	}

	b.perms.ReconcileExternal(proto.PermissionAgentOpenCode, liveIDs, beforeSeq, proto.PermissionReasonClosed)
}

func (b *OpenCodeBridge) fetchActiveSessionIDs(ctx context.Context, ep *ocActiveEndpoint) []string {
	req, err := b.newRequest(ctx, ep, http.MethodGet, "/api/session/active", nil)
	if err != nil {
		return nil
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ocMaxResponseBytes))
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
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
	req, err := b.newRequest(ctx, ep, http.MethodGet, path, nil)
	if err != nil {
		return nil
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ocMaxResponseBytes))
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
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
	req, err := b.newRequest(ctx, ep, http.MethodGet, path, nil)
	if err != nil {
		return nil
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ocMaxResponseBytes))
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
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

func (b *OpenCodeBridge) registerPermission(ep *ocActiveEndpoint, req ocPermissionRequest) string {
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

	regID := ocPermIDPrefix + req.ID
	info := proto.PermissionRequestInfo{
		ID:          regID,
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   req.SessionID,
		ToolName:    sanitizeOpenCodeAction(req.Action),
		ToolInput:   json.RawMessage(payloadBytes),
		CreatedAtMs: b.nowFn().UnixMilli(),
	}
	b.perms.UpsertExternal(info, func(ctx context.Context, item proto.PermissionRequestInfo, params proto.PermissionDecideParams) *proto.RPCError {
		return b.replyPermission(ctx, ep, req.SessionID, req.ID, params)
	})
	return regID
}

func (b *OpenCodeBridge) registerForm(ep *ocActiveEndpoint, form ocFormInfo) string {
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

	regID := ocFormIDPrefix + form.ID
	info := proto.PermissionRequestInfo{
		ID:          regID,
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindForm,
		SessionID:   form.SessionID,
		ToolName:    ocFormToolName,
		ToolInput:   json.RawMessage(payloadBytes),
		CreatedAtMs: b.nowFn().UnixMilli(),
	}
	b.perms.UpsertExternal(info, func(ctx context.Context, item proto.PermissionRequestInfo, params proto.PermissionDecideParams) *proto.RPCError {
		return b.replyForm(ctx, ep, form.SessionID, form.ID, params)
	})
	return regID
}

func (b *OpenCodeBridge) replyPermission(ctx context.Context, ep *ocActiveEndpoint, sessionID, requestID string, params proto.PermissionDecideParams) *proto.RPCError {
	decision := strings.TrimSpace(params.Behavior)
	switch decision {
	case proto.PermissionBehaviorOnce, proto.PermissionBehaviorAlways, proto.PermissionBehaviorReject:
	default:
		return &proto.RPCError{Code: proto.ErrInvalidParams, Message: "invalid opencode permission decision"}
	}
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
		return &proto.RPCError{Code: proto.ErrInternal, Message: "encode reply failed"}
	}
	reqCtx, cancel := context.WithTimeout(ctx, ocRequestTimeout)
	defer cancel()

	path := "/api/session/" + url.PathEscape(sessionID) + "/permission/" + url.PathEscape(requestID) + "/reply"
	req, err := b.newRequest(reqCtx, ep, http.MethodPost, path, bytes.NewReader(bodyBytes))
	if err != nil {
		return &proto.RPCError{Code: proto.ErrInternal, Message: "build request failed"}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return &proto.RPCError{Code: proto.ErrInternal, Message: "opencode service unreachable", Retryable: true}
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return classifyOpenCodeReplyStatus(resp.StatusCode, respBody)
}

func (b *OpenCodeBridge) replyForm(ctx context.Context, ep *ocActiveEndpoint, sessionID, formID string, params proto.PermissionDecideParams) *proto.RPCError {
	behavior := strings.TrimSpace(params.Behavior)
	var (
		path      string
		bodyBytes []byte
		err       error
	)
	switch behavior {
	case proto.PermissionBehaviorAnswer:
		trimmed := bytes.TrimSpace(params.Answer)
		if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
			return &proto.RPCError{Code: proto.ErrInvalidParams, Message: "form answer must be a JSON object"}
		}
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
		return &proto.RPCError{Code: proto.ErrInvalidParams, Message: "invalid opencode form behavior"}
	}
	if err != nil {
		return &proto.RPCError{Code: proto.ErrInternal, Message: "encode form reply failed"}
	}

	reqCtx, cancel := context.WithTimeout(ctx, ocRequestTimeout)
	defer cancel()
	req, err := b.newRequest(reqCtx, ep, http.MethodPost, path, bytes.NewReader(bodyBytes))
	if err != nil {
		return &proto.RPCError{Code: proto.ErrInternal, Message: "build request failed"}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return &proto.RPCError{Code: proto.ErrInternal, Message: "opencode service unreachable", Retryable: true}
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return classifyOpenCodeReplyStatus(resp.StatusCode, respBody)
}

func classifyOpenCodeReplyStatus(status int, body []byte) *proto.RPCError {
	if status >= 200 && status < 300 {
		return nil
	}
	var errObj struct {
		Tag     string `json:"_tag"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &errObj)
	switch {
	case status == http.StatusNotFound,
		status == http.StatusConflict,
		errObj.Tag == "PermissionNotFoundError",
		errObj.Tag == "FormNotFoundError",
		errObj.Tag == "FormAlreadySettledError":
		return &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: "already answered in the terminal"}
	case status == http.StatusBadRequest,
		errObj.Tag == "InvalidAnswerError":
		msg := strings.TrimSpace(errObj.Message)
		if msg == "" || len(msg) > 200 {
			msg = "invalid answer"
		}
		return &proto.RPCError{Code: proto.ErrInvalidParams, Message: msg}
	default:
		return &proto.RPCError{Code: proto.ErrInternal, Message: fmt.Sprintf("opencode service returned status %d", status)}
	}
}
