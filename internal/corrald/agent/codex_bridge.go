//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	codexMinMajor          = 0
	codexMinMinor          = 164
	codexRPCReadLimit      = 4 << 20
	codexRPCTimeout        = 8 * time.Second
	codexWriteTimeout      = 5 * time.Second
	codexUnsubscribeWait   = 2 * time.Second
	codexDialTimeout       = 5 * time.Second
	codexReconnectInitial  = 2 * time.Second
	codexReconnectMax      = 30 * time.Second
	codexFailedRetryAfter  = 15 * time.Second
	codexMaxWatchedThreads = 64
	codexMaxFileItems      = 128
	codexMaxSimpleFields   = 8
)

var codexSemverRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// CodexBridgeOptions configures CodexBridge (mainly for tests).
type CodexBridgeOptions struct {
	Home             string
	UID              uint32
	CheckUID         bool
	Reader           *capReader
	Validator        *PathValidator
	Perms            *PermissionRegistry
	Logger           *slog.Logger
	SocketPathFn     func(codexHome string) string
	WriteTimeout     time.Duration
	ReconnectInitial time.Duration
	ReconnectMax     time.Duration
	FailedRetryAfter time.Duration
}

// CodexBridge manages on-demand connections to local Codex app-server daemon
// control sockets ONLY while at least one Corral-known Codex thread is running.
// Each connected gateway updates its watched Codex threads via
// codex.watch_threads; when no watched threads remain for a CODEX_HOME (or all
// gateways disconnect), corrald calls thread/unsubscribe and closes the socket.
type CodexBridge struct {
	home             string
	uid              uint32
	checkUID         bool
	rd               *capReader
	val              *PathValidator
	perms            *PermissionRegistry
	log              *slog.Logger
	socketPathFn     func(codexHome string) string
	customSocketPath bool
	dialFn           func(ctx context.Context, sockPath string, timeout time.Duration, checkUID bool, uid uint32) (*websocket.Conn, error)
	writeTimeout     time.Duration
	reconnectInitial time.Duration
	reconnectMax     time.Duration
	failedRetryAfter time.Duration
	beforeRegisterFn func() // test-only hook invoked just before RegisterExternal

	mu           sync.Mutex
	closed       bool
	connThreads  map[any][]proto.CodexWatchThread
	clients      map[string]*codexSocketClient // keyed by normalized codexHome
	nextClientID atomic.Uint64
	wg           sync.WaitGroup
}

// NewCodexBridge creates an idle CodexBridge with zero background goroutines
// until a gateway registers at least one Corral-known Codex thread.
func NewCodexBridge(opts CodexBridgeOptions) *CodexBridge {
	rd := opts.Reader
	if rd == nil {
		rd = newCapReader("/proc")
	}
	reconnInit := opts.ReconnectInitial
	if reconnInit <= 0 {
		reconnInit = codexReconnectInitial
	}
	reconnMax := opts.ReconnectMax
	if reconnMax <= 0 {
		reconnMax = codexReconnectMax
	}
	failRetry := opts.FailedRetryAfter
	if failRetry <= 0 {
		failRetry = codexFailedRetryAfter
	}
	writeTO := opts.WriteTimeout
	if writeTO <= 0 {
		writeTO = codexWriteTimeout
	}
	customSock := opts.SocketPathFn != nil
	sockFn := opts.SocketPathFn
	if sockFn == nil {
		sockFn = defaultCodexControlSocket
	}
	return &CodexBridge{
		home:             strings.TrimRight(opts.Home, "/"),
		uid:              opts.UID,
		checkUID:         opts.CheckUID,
		rd:               rd,
		val:              opts.Validator,
		perms:            opts.Perms,
		log:              opts.Logger,
		socketPathFn:     sockFn,
		customSocketPath: customSock,
		dialFn:           dialCodexUnixWebSocket,
		writeTimeout:     writeTO,
		reconnectInitial: reconnInit,
		reconnectMax:     reconnMax,
		failedRetryAfter: failRetry,
		connThreads:      make(map[any][]proto.CodexWatchThread),
		clients:          make(map[string]*codexSocketClient),
	}
}

func defaultCodexControlSocket(codexHome string) string {
	return filepath.Join(codexHome, "app-server-control", "app-server-control.sock")
}

func (b *CodexBridge) defaultCodexHome() string {
	if b.home == "" {
		return ""
	}
	return filepath.Join(b.home, ".codex")
}

func (b *CodexBridge) normalizeCodexHome(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return b.defaultCodexHome()
	}
	if !isCleanAbsPath(raw) || strings.ContainsAny(raw, "\x00\r\n") {
		return ""
	}
	clean := strings.TrimRight(filepath.Clean(raw), "/")
	if clean == "" {
		return ""
	}
	if def := b.defaultCodexHome(); def != "" && clean == def {
		return clean
	}
	if b.val != nil && b.val.HasCodexHome(clean) {
		return clean
	}
	return ""
}

// UpdateConn replaces the watched Codex thread set for conn and reconciles
// per-CODEX_HOME daemon connections. Returns the total count of unique watched
// threads across all active connections.
func (b *CodexBridge) UpdateConn(conn any, threads []proto.CodexWatchThread) int {
	total, toStop := b.updateConnDetached(conn, threads)
	stopCodexSocketClients(toStop)
	return total
}

// updateConnDetached replaces the watched Codex thread set for conn and
// detaches any socket clients that no longer have watched threads, returning
// them so callers holding their own locks can stop them after unlocking.
func (b *CodexBridge) updateConnDetached(conn any, threads []proto.CodexWatchThread) (int, []*codexSocketClient) {
	if b == nil {
		return 0, nil
	}
	clean := make([]proto.CodexWatchThread, 0, min(len(threads), codexMaxWatchedThreads))
	seen := make(map[string]struct{}, len(threads))
	for _, t := range threads {
		if len(clean) >= codexMaxWatchedThreads {
			break
		}
		tid := strings.ToLower(strings.TrimSpace(t.ThreadID))
		tok := strings.TrimSpace(t.LaunchToken)
		if !isUUID(tid) || !proto.ValidPermissionLaunchToken(tok) {
			continue
		}
		home := b.normalizeCodexHome(t.CodexHome)
		if home == "" {
			continue
		}
		key := home + "\x00" + tid
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		clean = append(clean, proto.CodexWatchThread{
			ThreadID:    tid,
			LaunchToken: tok,
			CodexHome:   home,
		})
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0, nil
	}
	if len(clean) == 0 {
		delete(b.connThreads, conn)
	} else {
		b.connThreads[conn] = clean
	}

	// Aggregate desired threads per codexHome across all active connections.
	byHome := make(map[string]map[string]string) // codexHome -> threadID -> launchToken
	for _, list := range b.connThreads {
		for _, t := range list {
			m := byHome[t.CodexHome]
			if m == nil {
				m = make(map[string]string)
				byHome[t.CodexHome] = m
			}
			m[t.ThreadID] = t.LaunchToken
		}
	}

	var toStop []*codexSocketClient
	for home, cl := range b.clients {
		desired := byHome[home]
		if len(desired) == 0 {
			delete(b.clients, home)
			toStop = append(toStop, cl)
		} else {
			cl.setDesired(desired)
		}
	}
	for home, desired := range byHome {
		if _, exists := b.clients[home]; !exists {
			cl := newCodexSocketClient(b, home, desired)
			b.clients[home] = cl
			b.wg.Add(1)
			cl.start()
		}
	}
	total := 0
	for _, m := range byHome {
		total += len(m)
	}
	b.mu.Unlock()
	return total, toStop
}

func stopCodexSocketClients(clients []*codexSocketClient) {
	for _, cl := range clients {
		cl.stop()
	}
}

// WatchedCount returns the current number of unique watched threads across all
// active connections.
func (b *CodexBridge) WatchedCount() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	seen := make(map[string]struct{})
	for _, list := range b.connThreads {
		for _, t := range list {
			seen[t.CodexHome+"\x00"+t.ThreadID] = struct{}{}
		}
	}
	return len(seen)
}

// onThreadClosed handles a thread/closed notification from cl without blocking
// cl's readLoop: removes the closed thread from desired subscriptions and
// cancels cl asynchronously if no watched threads remain for codexHome.
func (b *CodexBridge) onThreadClosed(cl *codexSocketClient, codexHome, tid string) {
	if b == nil || cl == nil || tid == "" {
		return
	}
	b.mu.Lock()
	if b.closed || b.clients[codexHome] != cl {
		b.mu.Unlock()
		return
	}
	for conn, list := range b.connThreads {
		filtered := list[:0]
		for _, item := range list {
			if item.CodexHome == codexHome && item.ThreadID == tid {
				continue
			}
			filtered = append(filtered, item)
		}
		if len(filtered) == 0 {
			delete(b.connThreads, conn)
		} else {
			b.connThreads[conn] = filtered
		}
	}
	desired := make(map[string]string)
	for _, list := range b.connThreads {
		for _, item := range list {
			if item.CodexHome == codexHome {
				desired[item.ThreadID] = item.LaunchToken
			}
		}
	}
	if len(desired) == 0 {
		delete(b.clients, codexHome)
		cl.setDesired(nil)
		cl.cancel()
	} else {
		cl.setDesired(desired)
	}
	b.mu.Unlock()
}

// DetachConn removes all watched Codex threads associated with conn.
func (b *CodexBridge) DetachConn(conn any) {
	if b == nil {
		return
	}
	b.UpdateConn(conn, nil)
}

// Close unsubscribes all watched threads and closes every active Codex daemon
// connection.
func (b *CodexBridge) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.connThreads = make(map[any][]proto.CodexWatchThread)
	clients := make([]*codexSocketClient, 0, len(b.clients))
	for home, cl := range b.clients {
		delete(b.clients, home)
		clients = append(clients, cl)
	}
	b.mu.Unlock()

	for _, cl := range clients {
		cl.stop()
	}
	b.wg.Wait()
}

// codexVersionCaps records capabilities probed from InitializeResponse.
type codexVersionCaps struct {
	userAgent          string
	major              int
	minor              int
	patch              int
	hasVersion         bool
	experimentalAPI    bool
	supportsStructured bool
}

func probeCodexVersion(userAgent string, experimentalAPI bool) codexVersionCaps {
	caps := codexVersionCaps{
		userAgent:          strings.TrimSpace(userAgent),
		experimentalAPI:    experimentalAPI,
		supportsStructured: false,
	}
	m := codexSemverRe.FindStringSubmatch(caps.userAgent)
	if m == nil {
		return caps
	}
	maj, err1 := strconv.Atoi(m[1])
	minV, err2 := strconv.Atoi(m[2])
	pat, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return caps
	}
	caps.major = maj
	caps.minor = minV
	caps.patch = pat
	caps.hasVersion = true
	if maj > codexMinMajor || (maj == codexMinMajor && minV >= codexMinMinor) {
		caps.supportsStructured = true
	}
	return caps
}

func (c *codexSocketClient) socketPrefix() string {
	return fmt.Sprintf("codex:%d:%s:", c.clientID, c.codexHome)
}

func (c *codexSocketClient) threadPrefix(threadID string) string {
	return c.socketPrefix() + strings.ToLower(strings.TrimSpace(threadID)) + ":"
}

func (c *codexSocketClient) externalKey(threadID, reqIDKey string) string {
	return c.threadPrefix(threadID) + reqIDKey
}

func canonicalCodexReqID(raw json.RawMessage) string {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 {
		return ""
	}
	var s string
	if b[0] == '"' && json.Unmarshal(b, &s) == nil {
		return "s:" + s
	}
	var n int64
	if json.Unmarshal(b, &n) == nil {
		return "n:" + strconv.FormatInt(n, 10)
	}
	return "r:" + string(b)
}

type codexFileChangeSummary struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	MovePath string `json:"move_path,omitempty"`
	Diff     string `json:"diff,omitempty"`
}

type codexRPCWaiter struct {
	ch       chan codexRPCOutcome
	onResult func(json.RawMessage)
}

type codexRPCOutcome struct {
	result json.RawMessage
	rpcErr *codexJSONRPCErrorObj
	err    error
}

type codexJSONRPCErrorObj struct {
	Code    int64           `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *codexJSONRPCErrorObj) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("codex rpc error %d: %s", e.Code, e.Message)
}

type codexSocketClient struct {
	bridge    *CodexBridge
	clientID  uint64
	codexHome string
	sockPath  string

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	wakeCh chan struct{}

	mu         sync.Mutex
	desired    map[string]string // threadID -> launchToken
	subscribed map[string]bool   // threads currently resumed on active WS
	failedAt   map[string]time.Time
	fileCache  map[string][]codexFileChangeSummary // threadID + ":" + itemID -> files

	connMu   sync.Mutex
	ws       *websocket.Conn
	connGen  uint64
	writeSem chan struct{}
	nextID   atomic.Int64
	waiters  map[string]*codexRPCWaiter
	waiterMu sync.Mutex
}

func newCodexSocketClient(bridge *CodexBridge, codexHome string, initial map[string]string) *codexSocketClient {
	ctx, cancel := context.WithCancel(context.Background())
	cp := make(map[string]string, len(initial))
	for k, v := range initial {
		cp[k] = v
	}
	wsem := make(chan struct{}, 1)
	wsem <- struct{}{}
	return &codexSocketClient{
		bridge:     bridge,
		clientID:   bridge.nextClientID.Add(1),
		codexHome:  codexHome,
		sockPath:   bridge.socketPathFn(codexHome),
		ctx:        ctx,
		cancel:     cancel,
		done:       make(chan struct{}),
		wakeCh:     make(chan struct{}, 1),
		desired:    cp,
		subscribed: make(map[string]bool),
		failedAt:   make(map[string]time.Time),
		fileCache:  make(map[string][]codexFileChangeSummary),
		writeSem:   wsem,
		waiters:    make(map[string]*codexRPCWaiter),
	}
}

func (c *codexSocketClient) start() {
	go c.run()
}

func (c *codexSocketClient) setDesired(desired map[string]string) {
	cp := make(map[string]string, len(desired))
	for k, v := range desired {
		cp[k] = v
	}
	c.mu.Lock()
	c.desired = cp
	for tid := range c.failedAt {
		if _, wanted := cp[tid]; !wanted {
			delete(c.failedAt, tid)
		}
	}
	c.mu.Unlock()
	c.wake()
}

func (c *codexSocketClient) wake() {
	select {
	case c.wakeCh <- struct{}{}:
	default:
	}
}

func (c *codexSocketClient) stop() {
	c.cancel()
	<-c.done
}

func (c *codexSocketClient) desiredSnapshot() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := make(map[string]string, len(c.desired))
	for k, v := range c.desired {
		cp[k] = v
	}
	return cp
}

func (c *codexSocketClient) launchTokenForThread(threadID string) (string, bool) {
	tid := strings.ToLower(strings.TrimSpace(threadID))
	c.mu.Lock()
	tok, ok := c.desired[tid]
	c.mu.Unlock()
	return tok, ok
}

func (c *codexSocketClient) isConnActive(ws *websocket.Conn, gen uint64) bool {
	if ws == nil {
		return false
	}
	c.connMu.Lock()
	ok := c.ws != nil && c.ws == ws && c.connGen == gen
	c.connMu.Unlock()
	return ok
}

func (c *codexSocketClient) run() {
	defer c.bridge.wg.Done()
	defer close(c.done)
	defer c.bridge.perms.ResolveExternalByPrefix(c.socketPrefix(), proto.PermissionReasonClosed)

	backoff := c.bridge.reconnectInitial
	for {
		if c.ctx.Err() != nil {
			return
		}
		err := c.runSession()
		if c.ctx.Err() != nil {
			return
		}
		if c.bridge.log != nil && err != nil {
			c.bridge.log.Info("codex app-server bridge disconnected; falling back to screen path", "error", err.Error())
		}
		c.bridge.perms.ResolveExternalByPrefix(c.socketPrefix(), proto.PermissionReasonDisconnected)

		timer := time.NewTimer(backoff)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > c.bridge.reconnectMax {
			backoff = c.bridge.reconnectMax
		}
	}
}

func pathStrictlyWithinDir(target, dir string) bool {
	if target == "" || dir == "" || !filepath.IsAbs(target) || !filepath.IsAbs(dir) {
		return false
	}
	cleanDir := filepath.Clean(dir)
	cleanTarget := filepath.Clean(target)
	if cleanDir == string(filepath.Separator) {
		return false
	}
	rel, err := filepath.Rel(cleanDir, cleanTarget)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func (c *codexSocketClient) dialControlSocket(ctx context.Context) (*websocket.Conn, error) {
	resolved, err := c.bridge.rd.evalSymlinks(proto.ReadCodexAppServer, c.sockPath)
	if err != nil {
		return nil, fmt.Errorf("codex control socket unavailable: %w", err)
	}
	resolved = filepath.Clean(resolved)
	if !c.bridge.customSocketPath {
		resolvedHome, err := c.bridge.rd.evalSymlinks(proto.ReadCodexAppServer, c.codexHome)
		if err != nil {
			if c.bridge.log != nil {
				c.bridge.log.Warn("codex control socket rejected: codex home unavailable", "error", err.Error())
			}
			return nil, fmt.Errorf("codex home unavailable: %w", err)
		}
		if !pathStrictlyWithinDir(resolved, resolvedHome) {
			if c.bridge.log != nil {
				c.bridge.log.Warn("codex control socket rejected: resolved path outside allowed codex directory")
			}
			return nil, errors.New("codex control socket resolves outside allowed codex directory")
		}
	}
	info, err := c.bridge.rd.lstat(proto.ReadCodexAppServer, resolved)
	if err != nil {
		return nil, fmt.Errorf("codex control socket unavailable: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return nil, errors.New("codex control path is not a unix socket")
	}
	if c.bridge.checkUID {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != c.bridge.uid {
			return nil, errors.New("codex control socket not owned by user")
		}
	}
	assertDeclaredEgress(proto.EgressCodexAppServer)

	ws, err := c.bridge.dialFn(ctx, resolved, codexDialTimeout, c.bridge.checkUID, c.bridge.uid)
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(codexRPCReadLimit)
	return ws, nil
}

func (c *codexSocketClient) runSession() error {
	ws, err := c.dialControlSocket(c.ctx)
	if err != nil {
		return err
	}
	c.connMu.Lock()
	c.connGen++
	gen := c.connGen
	c.ws = ws
	c.connMu.Unlock()

	readCtx, readCancel := context.WithCancel(context.Background())
	readDone := make(chan struct{})
	readErrCh := make(chan error, 1)
	go func() {
		defer close(readDone)
		readErrCh <- c.readLoop(readCtx, ws, gen)
	}()

	connAlive := true
	defer func() {
		if connAlive {
			c.unsubscribeAllBestEffort(ws)
		}
		c.connMu.Lock()
		if c.ws == ws {
			c.ws = nil
		}
		c.connMu.Unlock()
		readCancel()
		_ = ws.Close(websocket.StatusNormalClosure, "corrald disconnect")
		_ = ws.CloseNow()
		c.failAllWaiters(errors.New("codex app-server connection closed"))
		// Wait for readLoop to finish completely before clearing state and
		// letting run() resolve pending requests, so an old readLoop can never
		// register a stale card after cleanup.
		<-readDone
		c.mu.Lock()
		c.subscribed = make(map[string]bool)
		c.failedAt = make(map[string]time.Time)
		c.fileCache = make(map[string][]codexFileChangeSummary)
		c.mu.Unlock()
	}()

	caps, err := c.handshake(c.ctx)
	if err != nil {
		return fmt.Errorf("initialize failed: %w", err)
	}
	if !caps.supportsStructured {
		return fmt.Errorf("codex app-server version unsupported (%s)", caps.userAgent)
	}
	if c.bridge.log != nil {
		c.bridge.log.Info("codex app-server bridge connected", "user_agent", caps.userAgent, "experimental_api", caps.experimentalAPI)
	}

	if err := c.reconcileThreads(c.ctx); err != nil {
		return err
	}

	retryTick := time.NewTicker(5 * time.Second)
	defer retryTick.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case rerr := <-readErrCh:
			connAlive = false
			return rerr
		case <-c.wakeCh:
			if err := c.reconcileThreads(c.ctx); err != nil {
				return err
			}
		case <-retryTick.C:
			if err := c.reconcileThreads(c.ctx); err != nil {
				return err
			}
		}
	}
}

var codexOptOutNotifications = []string{
	"item/agentMessage/delta",
	"item/reasoning/summaryTextDelta",
	"item/reasoning/textDelta",
	"item/commandExecution/outputDelta",
	"item/plan/delta",
}

func (c *codexSocketClient) handshake(ctx context.Context) (codexVersionCaps, error) {
	version := strings.TrimSpace(proto.Version)
	if version == "" {
		version = "dev"
	}
	clientInfo := map[string]any{
		"name":    "corrald",
		"title":   "Corral Host Helper",
		"version": version,
	}

	attempts := []struct {
		experimental bool
		params       map[string]any
	}{
		{
			experimental: true,
			params: map[string]any{
				"clientInfo": clientInfo,
				"capabilities": map[string]any{
					"experimentalApi":           true,
					"optOutNotificationMethods": codexOptOutNotifications,
				},
			},
		},
		{
			experimental: true,
			params: map[string]any{
				"clientInfo": clientInfo,
				"capabilities": map[string]any{
					"experimentalApi": true,
				},
			},
		},
		{
			experimental: false,
			params: map[string]any{
				"clientInfo": clientInfo,
			},
		},
	}

	var lastErr error
	for _, att := range attempts {
		res, rpcErr, err := c.call(ctx, "initialize", att.params)
		if err != nil {
			return codexVersionCaps{}, err
		}
		if rpcErr != nil {
			lastErr = rpcErr
			continue
		}
		trimmedRes := bytes.TrimSpace(res)
		if len(trimmedRes) == 0 || trimmedRes[0] != '{' {
			return codexVersionCaps{}, errors.New("invalid initialize response: expected JSON object")
		}
		var initResp struct {
			UserAgent string `json:"userAgent"`
		}
		if err := json.Unmarshal(trimmedRes, &initResp); err != nil {
			return codexVersionCaps{}, fmt.Errorf("invalid initialize response: %w", err)
		}
		return probeCodexVersion(initResp.UserAgent, att.experimental), nil
	}
	if lastErr == nil {
		lastErr = errors.New("initialize failed")
	}
	return codexVersionCaps{}, lastErr
}

func (c *codexSocketClient) reconcileThreads(ctx context.Context) error {
	desired := c.desiredSnapshot()

	c.mu.Lock()
	var toUnsub []string
	for tid := range c.subscribed {
		if _, wanted := desired[tid]; !wanted {
			toUnsub = append(toUnsub, tid)
		}
	}
	for tid := range c.failedAt {
		if _, wanted := desired[tid]; !wanted {
			delete(c.failedAt, tid)
		}
	}
	now := time.Now()
	var toSub []string
	for tid := range desired {
		if c.subscribed[tid] {
			continue
		}
		if failedAt, failed := c.failedAt[tid]; failed && now.Sub(failedAt) < c.bridge.failedRetryAfter {
			continue
		}
		toSub = append(toSub, tid)
	}
	c.mu.Unlock()

	sort.Strings(toUnsub)
	sort.Strings(toSub)

	for _, tid := range toUnsub {
		// Clear local state and resolve pending permissions BEFORE calling
		// thread/unsubscribe so an answer cannot succeed while unsubscribe is in flight.
		c.mu.Lock()
		delete(c.subscribed, tid)
		delete(c.failedAt, tid)
		c.deleteFileCacheForThreadLocked(tid)
		c.mu.Unlock()
		c.bridge.perms.ResolveExternalByPrefix(c.threadPrefix(tid), proto.PermissionReasonClosed)
		_, _, err := c.call(ctx, "thread/unsubscribe", map[string]any{"threadId": tid})
		if err != nil && ctx.Err() != nil {
			return err
		}
	}

	for _, tid := range toSub {
		_, rpcErr, err := c.callWithHook(ctx, "thread/resume", map[string]any{"threadId": tid}, func(res json.RawMessage) {
			c.seedFileChangesFromResume(tid, res)
		})
		if err != nil {
			return err
		}
		if rpcErr != nil {
			// Thread may be running in embedded mode or not loaded yet; keep screen path.
			c.mu.Lock()
			if _, stillWanted := c.desired[tid]; stillWanted {
				c.failedAt[tid] = time.Now()
			}
			c.mu.Unlock()
			if c.bridge.log != nil {
				c.bridge.log.Debug("codex thread/resume unavailable; keeping screen path", "thread_id", tid, "code", rpcErr.Code)
			}
			continue
		}
		c.mu.Lock()
		c.subscribed[tid] = true
		delete(c.failedAt, tid)
		c.mu.Unlock()
	}
	return nil
}

func (c *codexSocketClient) unsubscribeAllBestEffort(ws *websocket.Conn) {
	if ws == nil {
		return
	}
	c.bridge.perms.ResolveExternalByPrefix(c.socketPrefix(), proto.PermissionReasonClosed)
	c.mu.Lock()
	tids := make([]string, 0, len(c.subscribed))
	for tid := range c.subscribed {
		tids = append(tids, tid)
	}
	c.mu.Unlock()
	if len(tids) == 0 {
		return
	}
	sort.Strings(tids)
	unsubCtx, cancel := context.WithTimeout(context.Background(), codexUnsubscribeWait)
	defer cancel()
	for _, tid := range tids {
		_, _, _ = c.call(unsubCtx, "thread/unsubscribe", map[string]any{"threadId": tid})
	}
}

func (c *codexSocketClient) writeJSON(ctx context.Context, ws *websocket.Conn, payload any) error {
	if ws == nil {
		return errors.New("codex app-server not connected")
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	writeTO := c.bridge.writeTimeout
	if writeTO <= 0 {
		writeTO = codexWriteTimeout
	}
	writeCtx := ctx
	var cancel context.CancelFunc
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > writeTO {
		writeCtx, cancel = context.WithTimeout(ctx, writeTO)
		defer cancel()
	}
	select {
	case <-c.writeSem:
	case <-writeCtx.Done():
		return writeCtx.Err()
	}
	defer func() {
		c.writeSem <- struct{}{}
	}()
	if err := ws.Write(writeCtx, websocket.MessageText, b); err != nil {
		if writeCtx.Err() != nil {
			_ = ws.CloseNow()
		}
		return err
	}
	return nil
}

func (c *codexSocketClient) sendServerResponse(expectedWS *websocket.Conn, expectedGen uint64, rawID json.RawMessage, result any) error {
	c.connMu.Lock()
	ws := c.ws
	gen := c.connGen
	c.connMu.Unlock()
	if ws == nil || ws != expectedWS || gen != expectedGen {
		return errors.New("codex app-server connection replaced or disconnected")
	}
	ctx, cancel := context.WithTimeout(c.ctx, codexRPCTimeout)
	defer cancel()
	return c.writeJSON(ctx, expectedWS, struct {
		ID     json.RawMessage `json:"id"`
		Result any             `json:"result"`
	}{
		ID:     rawID,
		Result: result,
	})
}

func (c *codexSocketClient) call(ctx context.Context, method string, params any) (json.RawMessage, *codexJSONRPCErrorObj, error) {
	return c.callWithHook(ctx, method, params, nil)
}

func (c *codexSocketClient) callWithHook(ctx context.Context, method string, params any, onResult func(json.RawMessage)) (json.RawMessage, *codexJSONRPCErrorObj, error) {
	c.connMu.Lock()
	ws := c.ws
	c.connMu.Unlock()
	if ws == nil {
		return nil, nil, errors.New("codex app-server not connected")
	}
	id := c.nextID.Add(1)
	idKey := "n:" + strconv.FormatInt(id, 10)
	w := &codexRPCWaiter{ch: make(chan codexRPCOutcome, 1), onResult: onResult}

	c.waiterMu.Lock()
	c.waiters[idKey] = w
	c.waiterMu.Unlock()
	defer func() {
		c.waiterMu.Lock()
		delete(c.waiters, idKey)
		c.waiterMu.Unlock()
	}()

	callCtx, cancel := context.WithTimeout(ctx, codexRPCTimeout)
	defer cancel()

	req := map[string]any{
		"id":     id,
		"method": method,
	}
	if params != nil {
		req["params"] = params
	}
	if err := c.writeJSON(callCtx, ws, req); err != nil {
		return nil, nil, err
	}

	select {
	case out := <-w.ch:
		return out.result, out.rpcErr, out.err
	case <-callCtx.Done():
		return nil, nil, callCtx.Err()
	}
}

func (c *codexSocketClient) failAllWaiters(err error) {
	c.waiterMu.Lock()
	waiters := c.waiters
	c.waiters = make(map[string]*codexRPCWaiter)
	c.waiterMu.Unlock()
	for _, w := range waiters {
		select {
		case w.ch <- codexRPCOutcome{err: err}:
		default:
		}
	}
}

type codexWireFrame struct {
	ID     json.RawMessage       `json:"id,omitempty"`
	Method string                `json:"method,omitempty"`
	Params json.RawMessage       `json:"params,omitempty"`
	Result json.RawMessage       `json:"result,omitempty"`
	Error  *codexJSONRPCErrorObj `json:"error,omitempty"`
}

func (c *codexSocketClient) readLoop(ctx context.Context, ws *websocket.Conn, connGen uint64) error {
	for {
		msgType, data, err := ws.Read(ctx)
		if err != nil {
			return err
		}
		if msgType != websocket.MessageText && msgType != websocket.MessageBinary {
			continue
		}
		var frame codexWireFrame
		if err := json.Unmarshal(data, &frame); err != nil {
			return fmt.Errorf("invalid codex json-rpc frame: %w", err)
		}
		hasID := len(bytes.TrimSpace(frame.ID)) > 0 && string(bytes.TrimSpace(frame.ID)) != "null"
		switch {
		case hasID && frame.Method == "":
			// Response to a client request.
			idKey := canonicalCodexReqID(frame.ID)
			c.waiterMu.Lock()
			w := c.waiters[idKey]
			c.waiterMu.Unlock()
			if w != nil {
				hasResult := len(bytes.TrimSpace(frame.Result)) > 0
				if frame.Error == nil && !hasResult {
					select {
					case w.ch <- codexRPCOutcome{err: errors.New("codex rpc response missing result and error")}:
					default:
					}
					continue
				}
				if frame.Error == nil && w.onResult != nil {
					w.onResult(frame.Result)
				}
				select {
				case w.ch <- codexRPCOutcome{result: frame.Result, rpcErr: frame.Error}:
				default:
				}
			}
		case !hasID && frame.Method != "":
			c.handleNotification(frame.Method, frame.Params)
		case hasID && frame.Method != "":
			c.handleServerRequest(ws, connGen, frame.ID, frame.Method, frame.Params)
		}
	}
}

func (c *codexSocketClient) handleNotification(method string, params json.RawMessage) {
	switch method {
	case "serverRequest/resolved":
		var p struct {
			ThreadID  string          `json:"threadId"`
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(params, &p) != nil || strings.TrimSpace(p.ThreadID) == "" {
			return
		}
		reqKey := canonicalCodexReqID(p.RequestID)
		if reqKey == "" {
			return
		}
		c.bridge.perms.ResolveExternal(c.externalKey(p.ThreadID, reqKey), proto.PermissionReasonTerminal, "")

	case "item/started":
		var p struct {
			ThreadID string `json:"threadId"`
			Item     struct {
				Type    string            `json:"type"`
				ID      string            `json:"id"`
				Changes []json.RawMessage `json:"changes"`
			} `json:"item"`
		}
		if json.Unmarshal(params, &p) == nil && p.Item.Type == "fileChange" && p.Item.ID != "" && p.ThreadID != "" {
			c.putFileChanges(p.ThreadID, p.Item.ID, parseCodexFileChanges(p.Item.Changes))
		}

	case "item/fileChange/patchUpdated":
		var p struct {
			ThreadID string            `json:"threadId"`
			ItemID   string            `json:"itemId"`
			Changes  []json.RawMessage `json:"changes"`
		}
		if json.Unmarshal(params, &p) == nil && p.ItemID != "" && p.ThreadID != "" {
			c.putFileChanges(p.ThreadID, p.ItemID, parseCodexFileChanges(p.Changes))
		}

	case "item/completed":
		var p struct {
			ThreadID string `json:"threadId"`
			Item     struct {
				ID string `json:"id"`
			} `json:"item"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" && p.Item.ID != "" {
			c.mu.Lock()
			delete(c.fileCache, strings.ToLower(p.ThreadID)+":"+p.Item.ID)
			c.mu.Unlock()
		}

	case "turn/completed":
		var p struct {
			ThreadID string `json:"threadId"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" {
			c.mu.Lock()
			c.deleteFileCacheForThreadLocked(p.ThreadID)
			c.mu.Unlock()
		}

	case "thread/closed":
		var p struct {
			ThreadID string `json:"threadId"`
		}
		if json.Unmarshal(params, &p) == nil && p.ThreadID != "" {
			tid := strings.ToLower(strings.TrimSpace(p.ThreadID))
			c.mu.Lock()
			delete(c.subscribed, tid)
			delete(c.failedAt, tid)
			c.deleteFileCacheForThreadLocked(tid)
			c.mu.Unlock()
			c.bridge.perms.ResolveExternalByPrefix(c.threadPrefix(tid), proto.PermissionReasonClosed)
			c.bridge.onThreadClosed(c, c.codexHome, tid)
		}
	}
}

func (c *codexSocketClient) seedFileChangesFromResume(threadID string, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var resp struct {
		Thread struct {
			Turns []struct {
				Items []struct {
					Type    string            `json:"type"`
					ID      string            `json:"id"`
					Changes []json.RawMessage `json:"changes"`
				} `json:"items"`
			} `json:"turns"`
		} `json:"thread"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return
	}
	for _, turn := range resp.Thread.Turns {
		for _, item := range turn.Items {
			if item.Type == "fileChange" && item.ID != "" && len(item.Changes) > 0 {
				c.putFileChanges(threadID, item.ID, parseCodexFileChanges(item.Changes))
			}
		}
	}
}

func (c *codexSocketClient) putFileChanges(threadID, itemID string, files []codexFileChangeSummary) {
	if len(files) == 0 {
		return
	}
	key := strings.ToLower(strings.TrimSpace(threadID)) + ":" + strings.TrimSpace(itemID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.fileCache) >= codexMaxFileItems {
		// Evict one arbitrary entry to stay bounded.
		for k := range c.fileCache {
			delete(c.fileCache, k)
			break
		}
	}
	c.fileCache[key] = files
}

func (c *codexSocketClient) getFileChanges(threadID, itemID string) []codexFileChangeSummary {
	key := strings.ToLower(strings.TrimSpace(threadID)) + ":" + strings.TrimSpace(itemID)
	c.mu.Lock()
	files := c.fileCache[key]
	c.mu.Unlock()
	return files
}

func (c *codexSocketClient) deleteFileCacheForThreadLocked(threadID string) {
	prefix := strings.ToLower(strings.TrimSpace(threadID)) + ":"
	for k := range c.fileCache {
		if strings.HasPrefix(k, prefix) {
			delete(c.fileCache, k)
		}
	}
}

func parseCodexFileChanges(raw []json.RawMessage) []codexFileChangeSummary {
	if len(raw) == 0 {
		return nil
	}
	out := make([]codexFileChangeSummary, 0, len(raw))
	for _, item := range raw {
		var entry struct {
			Path string          `json:"path"`
			Kind json.RawMessage `json:"kind"`
			Diff string          `json:"diff"`
		}
		if json.Unmarshal(item, &entry) != nil || entry.Path == "" {
			continue
		}
		kindStr, movePath := parseCodexPatchKind(entry.Kind)
		out = append(out, codexFileChangeSummary{
			Path:     entry.Path,
			Kind:     kindStr,
			MovePath: movePath,
			Diff:     entry.Diff,
		})
	}
	return out
}

func parseCodexPatchKind(raw json.RawMessage) (kind, movePath string) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 {
		return "update", ""
	}
	var s string
	if b[0] == '"' && json.Unmarshal(b, &s) == nil {
		return s, ""
	}
	var obj struct {
		Type     string `json:"type"`
		MovePath string `json:"move_path"`
		MoveAlt  string `json:"movePath"`
	}
	if json.Unmarshal(b, &obj) == nil {
		mp := obj.MovePath
		if mp == "" {
			mp = obj.MoveAlt
		}
		if obj.Type != "" {
			return obj.Type, mp
		}
	}
	return "update", ""
}

func (c *codexSocketClient) handleServerRequest(ws *websocket.Conn, connGen uint64, rawID json.RawMessage, method string, params json.RawMessage) {
	idCopy := append(json.RawMessage(nil), bytes.TrimSpace(rawID)...)
	reqKey := canonicalCodexReqID(idCopy)
	if reqKey == "" {
		return
	}

	switch method {
	case "item/commandExecution/requestApproval":
		c.handleCommandApproval(ws, connGen, idCopy, reqKey, params)
	case "item/fileChange/requestApproval":
		c.handleFileChangeApproval(ws, connGen, idCopy, reqKey, params)
	case "item/tool/requestUserInput":
		c.handleToolUserInput(ws, connGen, idCopy, reqKey, params)
	case "item/permissions/requestApproval":
		c.handlePermissionsApproval(ws, connGen, idCopy, reqKey, params)
	case "mcpServer/elicitation/request":
		c.handleMcpElicitation(ws, connGen, idCopy, reqKey, params)
	}
}

func (c *codexSocketClient) registerExternalRequest(
	ws *websocket.Conn,
	connGen uint64,
	info proto.PermissionRequestInfo,
	externalKey string,
	ttl time.Duration,
	validate func(proto.PermissionDecideParams) error,
	respond func(proto.PermissionDecideParams) error,
) {
	if c.bridge.beforeRegisterFn != nil {
		c.bridge.beforeRegisterFn()
	}
	if !c.isConnActive(ws, connGen) {
		return
	}
	c.bridge.perms.RegisterExternalWithTTL(info, externalKey, ttl, validate, respond)
}

func (c *codexSocketClient) handleCommandApproval(ws *websocket.Conn, connGen uint64, rawID json.RawMessage, reqKey string, params json.RawMessage) {
	var p struct {
		Kind                   string            `json:"kind"`
		ThreadID               string            `json:"threadId"`
		TurnID                 string            `json:"turnId"`
		ItemID                 string            `json:"itemId"`
		CallID                 string            `json:"callId"`
		ApprovalID             string            `json:"approvalId"`
		Command                string            `json:"command"`
		CWD                    string            `json:"cwd"`
		Reason                 string            `json:"reason"`
		NetworkApprovalContext json.RawMessage   `json:"networkApprovalContext"`
		AvailableDecisions     []json.RawMessage `json:"availableDecisions"`
	}
	if json.Unmarshal(params, &p) != nil || strings.TrimSpace(p.ThreadID) == "" {
		return
	}
	// Never hold or answer human-only HumanCommand approvals.
	if strings.EqualFold(strings.TrimSpace(p.Kind), "humanCommand") {
		return
	}
	launchTok, ok := c.launchTokenForThread(p.ThreadID)
	if !ok {
		return
	}

	allowedDecisions := extractSimpleCodexDecisions(p.AvailableDecisions)
	allowedSet := make(map[string]bool, len(allowedDecisions))
	for _, d := range allowedDecisions {
		allowedSet[d] = true
	}

	inputObj := map[string]any{
		"kind":                p.Kind,
		"command":             p.Command,
		"cwd":                 p.CWD,
		"reason":              p.Reason,
		"available_decisions": allowedDecisions,
	}
	if len(bytes.TrimSpace(p.NetworkApprovalContext)) > 0 && string(bytes.TrimSpace(p.NetworkApprovalContext)) != "null" {
		inputObj["network_approval_context"] = p.NetworkApprovalContext
	}
	toolInput, err := json.Marshal(inputObj)
	if err != nil {
		return
	}

	validate := func(dp proto.PermissionDecideParams) error {
		dec, err := mapCodexApprovalBehavior(dp.Behavior, allowedSet)
		if err != nil {
			return err
		}
		if dec == "" {
			return errors.New("unsupported decision")
		}
		return nil
	}
	respond := func(dp proto.PermissionDecideParams) error {
		dec, err := mapCodexApprovalBehavior(dp.Behavior, allowedSet)
		if err != nil {
			return err
		}
		return c.sendServerResponse(ws, connGen, rawID, map[string]any{"decision": dec})
	}

	callID := p.ApprovalID
	if callID == "" {
		callID = p.CallID
	}
	if callID == "" {
		callID = p.ItemID
	}
	c.registerExternalRequest(ws, connGen, proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: launchTok,
		SessionID:   strings.ToLower(strings.TrimSpace(p.ThreadID)),
		CWD:         p.CWD,
		ToolUseID:   callID,
		ToolName:    proto.CodexToolCommand,
		ToolInput:   toolInput,
	}, c.externalKey(p.ThreadID, reqKey), 0, validate, respond)
}

func (c *codexSocketClient) handleFileChangeApproval(ws *websocket.Conn, connGen uint64, rawID json.RawMessage, reqKey string, params json.RawMessage) {
	var p struct {
		ThreadID   string            `json:"threadId"`
		TurnID     string            `json:"turnId"`
		ItemID     string            `json:"itemId"`
		CallID     string            `json:"callId"`
		ApprovalID string            `json:"approvalId"`
		Reason     string            `json:"reason"`
		GrantRoot  string            `json:"grantRoot"`
		Changes    []json.RawMessage `json:"changes"`
	}
	if json.Unmarshal(params, &p) != nil || strings.TrimSpace(p.ThreadID) == "" {
		return
	}
	launchTok, ok := c.launchTokenForThread(p.ThreadID)
	if !ok {
		return
	}

	files := parseCodexFileChanges(p.Changes)
	if len(files) == 0 && p.ItemID != "" {
		files = c.getFileChanges(p.ThreadID, p.ItemID)
	}
	// Cap diff payloads if total tool_input would exceed MaxPermissionToolInputBytes.
	toolInput := marshalFileChangeToolInput(files, p.Reason, p.GrantRoot, p.ItemID)
	if len(toolInput) == 0 {
		return
	}

	allowedSet := map[string]bool{
		"accept":           true,
		"acceptForSession": true,
		"decline":          true,
		"cancel":           true,
	}
	validate := func(dp proto.PermissionDecideParams) error {
		_, err := mapCodexApprovalBehavior(dp.Behavior, allowedSet)
		return err
	}
	respond := func(dp proto.PermissionDecideParams) error {
		dec, err := mapCodexApprovalBehavior(dp.Behavior, allowedSet)
		if err != nil {
			return err
		}
		return c.sendServerResponse(ws, connGen, rawID, map[string]any{"decision": dec})
	}

	fileCallID := p.ApprovalID
	if fileCallID == "" {
		fileCallID = p.CallID
	}
	if fileCallID == "" {
		fileCallID = p.ItemID
	}
	c.registerExternalRequest(ws, connGen, proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: launchTok,
		SessionID:   strings.ToLower(strings.TrimSpace(p.ThreadID)),
		ToolUseID:   fileCallID,
		ToolName:    proto.CodexToolFileChange,
		ToolInput:   toolInput,
	}, c.externalKey(p.ThreadID, reqKey), 0, validate, respond)
}

func marshalFileChangeToolInput(files []codexFileChangeSummary, reason, grantRoot, itemID string) json.RawMessage {
	build := func(fs []codexFileChangeSummary, diffOmitted bool, originalBytes int) json.RawMessage {
		obj := map[string]any{
			"files":      fs,
			"reason":     reason,
			"grant_root": grantRoot,
			"item_id":    itemID,
		}
		if diffOmitted {
			obj["diff_omitted"] = true
			if originalBytes > 0 {
				obj["original_bytes"] = originalBytes
			}
		}
		b, err := json.Marshal(obj)
		if err != nil {
			return nil
		}
		return b
	}
	b := build(files, false, 0)
	if len(b) <= proto.MaxPermissionToolInputBytes {
		return b
	}
	origBytes := len(b)
	// Strip diffs if diffs alone blew the wire cap, preserving every file path
	// and kind while explicitly flagging that diffs were omitted.
	stripped := make([]codexFileChangeSummary, len(files))
	for i, f := range files {
		stripped[i] = codexFileChangeSummary{
			Path:     f.Path,
			Kind:     f.Kind,
			MovePath: f.MovePath,
		}
	}
	b = build(stripped, true, origBytes)
	if len(b) <= proto.MaxPermissionToolInputBytes {
		return b
	}
	return nil
}

type codexUserInputOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type codexUserInputQuestion struct {
	ID       string                 `json:"id"`
	Header   string                 `json:"header,omitempty"`
	Question string                 `json:"question"`
	IsOther  bool                   `json:"is_other,omitempty"`
	IsSecret bool                   `json:"is_secret,omitempty"`
	Options  []codexUserInputOption `json:"options,omitempty"`
}

func (c *codexSocketClient) handleToolUserInput(ws *websocket.Conn, connGen uint64, rawID json.RawMessage, reqKey string, params json.RawMessage) {
	var p struct {
		ThreadID         string `json:"threadId"`
		TurnID           string `json:"turnId"`
		ItemID           string `json:"itemId"`
		IsBlocking       *bool  `json:"isBlocking"`
		AutoResolutionMs *int64 `json:"autoResolutionMs"`
		Questions        []struct {
			ID       string `json:"id"`
			Header   string `json:"header"`
			Question string `json:"question"`
			IsOther  bool   `json:"isOther"`
			IsSecret bool   `json:"isSecret"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(params, &p) != nil || strings.TrimSpace(p.ThreadID) == "" || len(p.Questions) == 0 {
		return
	}
	launchTok, ok := c.launchTokenForThread(p.ThreadID)
	if !ok {
		return
	}

	questions := make([]codexUserInputQuestion, 0, len(p.Questions))
	validIDs := make(map[string]bool, len(p.Questions))
	for i, q := range p.Questions {
		qid := strings.TrimSpace(q.ID)
		if qid == "" {
			qid = fmt.Sprintf("q%d", i+1)
		}
		validIDs[qid] = true
		opts := make([]codexUserInputOption, 0, len(q.Options))
		for _, o := range q.Options {
			if strings.TrimSpace(o.Label) == "" {
				continue
			}
			opts = append(opts, codexUserInputOption{
				Label:       o.Label,
				Description: o.Description,
			})
		}
		questions = append(questions, codexUserInputQuestion{
			ID:       qid,
			Header:   q.Header,
			Question: q.Question,
			IsOther:  q.IsOther,
			IsSecret: q.IsSecret,
			Options:  opts,
		})
	}

	isBlocking := true
	if p.IsBlocking != nil {
		isBlocking = *p.IsBlocking
	}
	inputObj := map[string]any{
		"questions":   questions,
		"is_blocking": isBlocking,
	}
	if p.AutoResolutionMs != nil {
		inputObj["auto_resolution_ms"] = *p.AutoResolutionMs
	}
	toolInput, err := json.Marshal(inputObj)
	if err != nil {
		return
	}

	buildResult := func(dp proto.PermissionDecideParams) (map[string]any, error) {
		switch strings.TrimSpace(dp.Behavior) {
		case proto.PermissionBehaviorDeny, proto.PermissionBehaviorCancel:
			return map[string]any{"answers": map[string]any{}}, nil
		case proto.PermissionBehaviorAllow:
			var payload struct {
				Answers map[string]struct {
					Answers []string `json:"answers"`
				} `json:"answers"`
			}
			if err := json.Unmarshal(dp.UpdatedInput, &payload); err != nil || len(payload.Answers) == 0 {
				return nil, errors.New("codex question allow requires answers payload")
			}
			out := make(map[string]map[string][]string, len(payload.Answers))
			for qid, ans := range payload.Answers {
				if !validIDs[qid] || len(ans.Answers) == 0 {
					return nil, fmt.Errorf("invalid answer for question %q", qid)
				}
				out[qid] = map[string][]string{"answers": ans.Answers}
			}
			for qid := range validIDs {
				if _, present := out[qid]; !present {
					return nil, fmt.Errorf("missing answer for question %q", qid)
				}
			}
			return map[string]any{"answers": out}, nil
		default:
			return nil, fmt.Errorf("invalid behavior %q for codex question", dp.Behavior)
		}
	}

	var ttl time.Duration
	if p.AutoResolutionMs != nil && *p.AutoResolutionMs > 0 {
		const maxTTLMs = int64(math.MaxInt64) / int64(time.Millisecond)
		ms := *p.AutoResolutionMs
		if ms > maxTTLMs {
			ms = maxTTLMs
		}
		ttl = time.Duration(ms) * time.Millisecond
	}

	validate := func(dp proto.PermissionDecideParams) error {
		_, err := buildResult(dp)
		return err
	}
	respond := func(dp proto.PermissionDecideParams) error {
		res, err := buildResult(dp)
		if err != nil {
			return err
		}
		return c.sendServerResponse(ws, connGen, rawID, res)
	}

	c.registerExternalRequest(ws, connGen, proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: launchTok,
		SessionID:   strings.ToLower(strings.TrimSpace(p.ThreadID)),
		ToolUseID:   p.ItemID,
		ToolName:    proto.CodexToolQuestion,
		ToolInput:   toolInput,
	}, c.externalKey(p.ThreadID, reqKey), ttl, validate, respond)
}

func (c *codexSocketClient) handlePermissionsApproval(ws *websocket.Conn, connGen uint64, rawID json.RawMessage, reqKey string, params json.RawMessage) {
	var p struct {
		ThreadID    string          `json:"threadId"`
		TurnID      string          `json:"turnId"`
		ItemID      string          `json:"itemId"`
		CWD         string          `json:"cwd"`
		Reason      string          `json:"reason"`
		Permissions json.RawMessage `json:"permissions"`
	}
	if json.Unmarshal(params, &p) != nil || strings.TrimSpace(p.ThreadID) == "" {
		return
	}
	launchTok, ok := c.launchTokenForThread(p.ThreadID)
	if !ok {
		return
	}

	reqPerms := grantedPermissionsFromRequest(p.Permissions)
	inputObj := map[string]any{
		"cwd":         p.CWD,
		"reason":      p.Reason,
		"permissions": reqPerms,
	}
	toolInput, err := json.Marshal(inputObj)
	if err != nil {
		return
	}

	buildResult := func(dp proto.PermissionDecideParams) (map[string]any, error) {
		switch strings.TrimSpace(dp.Behavior) {
		case proto.PermissionBehaviorAllow:
			return map[string]any{
				"permissions": reqPerms,
				"scope":       "turn",
			}, nil
		case proto.PermissionBehaviorAllowSession:
			return map[string]any{
				"permissions": reqPerms,
				"scope":       "session",
			}, nil
		case proto.PermissionBehaviorDeny, proto.PermissionBehaviorCancel:
			return map[string]any{
				"permissions": map[string]any{},
				"scope":       "turn",
			}, nil
		default:
			return nil, fmt.Errorf("invalid behavior %q for codex permissions", dp.Behavior)
		}
	}

	validate := func(dp proto.PermissionDecideParams) error {
		_, err := buildResult(dp)
		return err
	}
	respond := func(dp proto.PermissionDecideParams) error {
		res, err := buildResult(dp)
		if err != nil {
			return err
		}
		return c.sendServerResponse(ws, connGen, rawID, res)
	}

	c.registerExternalRequest(ws, connGen, proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: launchTok,
		SessionID:   strings.ToLower(strings.TrimSpace(p.ThreadID)),
		CWD:         p.CWD,
		ToolUseID:   p.ItemID,
		ToolName:    proto.CodexToolPermissions,
		ToolInput:   toolInput,
	}, c.externalKey(p.ThreadID, reqKey), 0, validate, respond)
}

func grantedPermissionsFromRequest(raw json.RawMessage) map[string]any {
	out := map[string]any{}
	var req map[string]json.RawMessage
	if json.Unmarshal(raw, &req) != nil {
		return out
	}
	if netRaw, ok := req["network"]; ok && len(bytes.TrimSpace(netRaw)) > 0 && string(bytes.TrimSpace(netRaw)) != "null" {
		var v any
		if json.Unmarshal(netRaw, &v) == nil && v != nil {
			out["network"] = v
		}
	}
	if fsRaw, ok := req["fileSystem"]; ok && len(bytes.TrimSpace(fsRaw)) > 0 && string(bytes.TrimSpace(fsRaw)) != "null" {
		var v any
		if json.Unmarshal(fsRaw, &v) == nil && v != nil {
			out["fileSystem"] = v
		}
	}
	return out
}

type codexSimpleElicitationOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type codexSimpleElicitationField struct {
	Name        string                         `json:"name"`
	Title       string                         `json:"title,omitempty"`
	Description string                         `json:"description,omitempty"`
	Type        string                         `json:"type"` // "string", "number", "integer", "boolean", "enum"
	Format      string                         `json:"format,omitempty"`
	Required    bool                           `json:"required,omitempty"`
	Default     any                            `json:"default,omitempty"`
	Minimum     *float64                       `json:"minimum,omitempty"`
	Maximum     *float64                       `json:"maximum,omitempty"`
	Options     []codexSimpleElicitationOption `json:"options,omitempty"`
}

func classifyCodexElicitation(mode string, requestedSchema json.RawMessage) (fields []codexSimpleElicitationField, simple bool) {
	if mode != "form" {
		return nil, false
	}
	trimmed := bytes.TrimSpace(requestedSchema)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return []codexSimpleElicitationField{}, true
	}
	var schema struct {
		Type       string          `json:"type"`
		Properties json.RawMessage `json:"properties"`
		Required   []string        `json:"required"`
	}
	if json.Unmarshal(trimmed, &schema) != nil || schema.Type != "object" {
		return nil, false
	}
	reqSet := make(map[string]bool, len(schema.Required))
	for _, r := range schema.Required {
		reqSet[r] = true
	}
	propTrim := bytes.TrimSpace(schema.Properties)
	if len(propTrim) == 0 || string(propTrim) == "null" || string(propTrim) == "{}" {
		return []codexSimpleElicitationField{}, true
	}
	ordered := parseOrderedJSONObject(propTrim)
	if len(ordered) == 0 || len(ordered) > codexMaxSimpleFields {
		return nil, false
	}

	out := make([]codexSimpleElicitationField, 0, len(ordered))
	for _, kv := range ordered {
		f, ok := parseSimpleElicitationField(kv.key, kv.val, reqSet[kv.key])
		if !ok {
			return nil, false
		}
		out = append(out, f)
	}
	return out, true
}

func parseSimpleElicitationField(name string, raw json.RawMessage, required bool) (codexSimpleElicitationField, bool) {
	var prop struct {
		Type        string   `json:"type"`
		Title       string   `json:"title"`
		Description string   `json:"description"`
		Format      string   `json:"format"`
		Default     any      `json:"default"`
		Minimum     *float64 `json:"minimum"`
		Maximum     *float64 `json:"maximum"`
		Enum        []string `json:"enum"`
		EnumNames   []string `json:"enumNames"`
		OneOf       []struct {
			Const string `json:"const"`
			Title string `json:"title"`
		} `json:"oneOf"`
		Items      json.RawMessage `json:"items"`
		Properties json.RawMessage `json:"properties"`
		AnyOf      json.RawMessage `json:"anyOf"`
		AllOf      json.RawMessage `json:"allOf"`
	}
	if json.Unmarshal(raw, &prop) != nil {
		return codexSimpleElicitationField{}, false
	}
	// Reject nested/compound/array schemas.
	if len(bytes.TrimSpace(prop.Items)) > 0 || len(bytes.TrimSpace(prop.Properties)) > 0 ||
		len(bytes.TrimSpace(prop.AnyOf)) > 0 || len(bytes.TrimSpace(prop.AllOf)) > 0 {
		return codexSimpleElicitationField{}, false
	}
	base := codexSimpleElicitationField{
		Name:        name,
		Title:       prop.Title,
		Description: prop.Description,
		Required:    required,
		Default:     prop.Default,
	}
	switch prop.Type {
	case "string":
		if len(prop.OneOf) > 0 {
			opts := make([]codexSimpleElicitationOption, 0, len(prop.OneOf))
			for _, o := range prop.OneOf {
				label := o.Title
				if label == "" {
					label = o.Const
				}
				opts = append(opts, codexSimpleElicitationOption{Value: o.Const, Label: label})
			}
			base.Type = "enum"
			base.Options = opts
			return base, true
		}
		if len(prop.Enum) > 0 {
			opts := make([]codexSimpleElicitationOption, 0, len(prop.Enum))
			for i, val := range prop.Enum {
				label := val
				if i < len(prop.EnumNames) && prop.EnumNames[i] != "" {
					label = prop.EnumNames[i]
				}
				opts = append(opts, codexSimpleElicitationOption{Value: val, Label: label})
			}
			base.Type = "enum"
			base.Options = opts
			return base, true
		}
		switch prop.Format {
		case "", "email", "uri", "date", "date-time":
		default:
			return codexSimpleElicitationField{}, false
		}
		base.Type = "string"
		base.Format = prop.Format
		return base, true
	case "number", "integer":
		base.Type = prop.Type
		base.Minimum = prop.Minimum
		base.Maximum = prop.Maximum
		return base, true
	case "boolean":
		base.Type = "boolean"
		return base, true
	default:
		return codexSimpleElicitationField{}, false
	}
}

func validateSimpleElicitationContent(fields []codexSimpleElicitationField, raw json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	var values map[string]any
	if len(trimmed) > 0 {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			return nil, errors.New("invalid elicitation form values")
		}
		if inner, ok := obj["content"].(map[string]any); ok && len(obj) == 1 {
			values = inner
		} else {
			values = obj
		}
	}
	if values == nil {
		values = map[string]any{}
	}
	byName := make(map[string]codexSimpleElicitationField, len(fields))
	for _, f := range fields {
		byName[f.Name] = f
	}
	for k := range values {
		if _, known := byName[k]; !known {
			return nil, fmt.Errorf("unknown field %q", k)
		}
	}
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		val, exists := values[f.Name]
		if !exists {
			if f.Required {
				return nil, fmt.Errorf("missing required field %q", f.Name)
			}
			continue
		}
		if val == nil {
			return nil, fmt.Errorf("field %q cannot be null", f.Name)
		}
		switch f.Type {
		case "string":
			s, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("field %q must be a string", f.Name)
			}
			if f.Required && strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("field %q is required", f.Name)
			}
			out[f.Name] = s
		case "enum":
			s, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("field %q must be a string", f.Name)
			}
			matched := false
			for _, opt := range f.Options {
				if opt.Value == s {
					matched = true
					break
				}
			}
			if !matched {
				return nil, fmt.Errorf("field %q has invalid option", f.Name)
			}
			out[f.Name] = s
		case "boolean":
			bv, ok := val.(bool)
			if !ok {
				return nil, fmt.Errorf("field %q must be a boolean", f.Name)
			}
			out[f.Name] = bv
		case "number":
			nv, ok := parseCodexJSONFloat(val)
			if !ok || math.IsNaN(nv) || math.IsInf(nv, 0) {
				return nil, fmt.Errorf("field %q must be a number", f.Name)
			}
			if f.Minimum != nil && nv < *f.Minimum {
				return nil, fmt.Errorf("field %q below minimum", f.Name)
			}
			if f.Maximum != nil && nv > *f.Maximum {
				return nil, fmt.Errorf("field %q above maximum", f.Name)
			}
			out[f.Name] = nv
		case "integer":
			iv, rat, ok := parseCodexJSONInt64(val)
			if !ok {
				return nil, fmt.Errorf("field %q must be an integer", f.Name)
			}
			if f.Minimum != nil {
				if minR := new(big.Rat).SetFloat64(*f.Minimum); minR != nil && rat.Cmp(minR) < 0 {
					return nil, fmt.Errorf("field %q below minimum", f.Name)
				}
			}
			if f.Maximum != nil {
				if maxR := new(big.Rat).SetFloat64(*f.Maximum); maxR != nil && rat.Cmp(maxR) > 0 {
					return nil, fmt.Errorf("field %q above maximum", f.Name)
				}
			}
			out[f.Name] = iv
		}
	}
	return out, nil
}

func parseCodexJSONFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	default:
		return 0, false
	}
}

func parseCodexJSONInt64(v any) (int64, *big.Rat, bool) {
	switch n := v.(type) {
	case json.Number:
		r, ok := new(big.Rat).SetString(strings.TrimSpace(n.String()))
		if !ok || !r.IsInt() || !r.Num().IsInt64() {
			return 0, nil, false
		}
		return r.Num().Int64(), r, true
	case int64:
		return n, new(big.Rat).SetInt64(n), true
	case int:
		return int64(n), new(big.Rat).SetInt64(int64(n)), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || math.Abs(n) > (1<<53) {
			return 0, nil, false
		}
		iv := int64(n)
		return iv, new(big.Rat).SetInt64(iv), true
	default:
		return 0, nil, false
	}
}

func (c *codexSocketClient) handleMcpElicitation(ws *websocket.Conn, connGen uint64, rawID json.RawMessage, reqKey string, params json.RawMessage) {
	var p struct {
		ThreadID        string          `json:"threadId"`
		TurnID          string          `json:"turnId"`
		ServerName      string          `json:"serverName"`
		Mode            string          `json:"mode"`
		Message         string          `json:"message"`
		Title           string          `json:"title"`
		Description     string          `json:"description"`
		URL             string          `json:"url"`
		RequestedSchema json.RawMessage `json:"requestedSchema"`
	}
	if json.Unmarshal(params, &p) != nil || strings.TrimSpace(p.ThreadID) == "" {
		return
	}
	launchTok, ok := c.launchTokenForThread(p.ThreadID)
	if !ok {
		return
	}

	fields, simple := classifyCodexElicitation(p.Mode, p.RequestedSchema)
	msg := p.Message
	if msg == "" {
		msg = p.Description
	}
	if msg == "" {
		msg = p.Title
	}
	inputObj := map[string]any{
		"server_name": p.ServerName,
		"mode":        p.Mode,
		"message":     msg,
		"simple":      simple,
		"complex":     !simple,
	}
	if p.URL != "" {
		inputObj["url"] = p.URL
	}
	if simple {
		inputObj["fields"] = fields
	}
	toolInput, err := json.Marshal(inputObj)
	if err != nil {
		return
	}

	buildResult := func(dp proto.PermissionDecideParams) (map[string]any, error) {
		switch strings.TrimSpace(dp.Behavior) {
		case proto.PermissionBehaviorAllow:
			if !simple {
				return nil, errors.New("complex elicitation must be handled in terminal")
			}
			content, err := validateSimpleElicitationContent(fields, dp.UpdatedInput)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"action":  "accept",
				"content": content,
				"_meta":   nil,
			}, nil
		case proto.PermissionBehaviorDeny:
			return map[string]any{
				"action":  "decline",
				"content": nil,
				"_meta":   nil,
			}, nil
		case proto.PermissionBehaviorCancel:
			return map[string]any{
				"action":  "cancel",
				"content": nil,
				"_meta":   nil,
			}, nil
		default:
			return nil, fmt.Errorf("invalid behavior %q for codex elicitation", dp.Behavior)
		}
	}

	validate := func(dp proto.PermissionDecideParams) error {
		_, err := buildResult(dp)
		return err
	}
	respond := func(dp proto.PermissionDecideParams) error {
		res, err := buildResult(dp)
		if err != nil {
			return err
		}
		return c.sendServerResponse(ws, connGen, rawID, res)
	}

	c.registerExternalRequest(ws, connGen, proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: launchTok,
		SessionID:   strings.ToLower(strings.TrimSpace(p.ThreadID)),
		ToolName:    proto.CodexToolElicitation,
		ToolInput:   toolInput,
	}, c.externalKey(p.ThreadID, reqKey), 0, validate, respond)
}

func extractSimpleCodexDecisions(raw []json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, item := range raw {
		var s string
		if json.Unmarshal(item, &s) != nil {
			continue
		}
		switch s {
		case "accept", "acceptForSession", "decline", "cancel":
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func mapCodexApprovalBehavior(behavior string, allowed map[string]bool) (string, error) {
	var dec string
	switch strings.TrimSpace(behavior) {
	case proto.PermissionBehaviorAllow:
		dec = "accept"
	case proto.PermissionBehaviorAllowSession:
		dec = "acceptForSession"
	case proto.PermissionBehaviorDeny:
		dec = "decline"
	case proto.PermissionBehaviorCancel:
		dec = "cancel"
	default:
		return "", fmt.Errorf("invalid codex approval behavior %q", behavior)
	}
	if len(allowed) == 0 {
		if dec != "cancel" {
			return "", fmt.Errorf("decision %q is not available for this request", dec)
		}
		return dec, nil
	}
	if !allowed[dec] {
		return "", fmt.Errorf("decision %q is not available for this request", dec)
	}
	return dec, nil
}
