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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	codexMinMajor          = 0
	codexMinMinor          = 164
	codexRPCReadLimit      = 4 << 20
	codexRPCTimeout        = 8 * time.Second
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
	Perms            *PermissionRegistry
	Logger           *slog.Logger
	SocketPathFn     func(codexHome string) string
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
	perms            *PermissionRegistry
	log              *slog.Logger
	socketPathFn     func(codexHome string) string
	reconnectInitial time.Duration
	reconnectMax     time.Duration
	failedRetryAfter time.Duration

	mu          sync.Mutex
	closed      bool
	connThreads map[any][]proto.CodexWatchThread
	clients     map[string]*codexSocketClient // keyed by normalized codexHome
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
	sockFn := opts.SocketPathFn
	if sockFn == nil {
		sockFn = defaultCodexControlSocket
	}
	return &CodexBridge{
		home:             strings.TrimRight(opts.Home, "/"),
		uid:              opts.UID,
		checkUID:         opts.CheckUID,
		rd:               rd,
		perms:            opts.Perms,
		log:              opts.Logger,
		socketPathFn:     sockFn,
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
	return strings.TrimRight(filepath.Clean(raw), "/")
}

// UpdateConn replaces the watched Codex thread set for conn and reconciles
// per-CODEX_HOME daemon connections. Returns the total count of unique watched
// threads across all active connections.
func (b *CodexBridge) UpdateConn(conn any, threads []proto.CodexWatchThread) int {
	if b == nil {
		return 0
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
		return 0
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
			cl.start()
		}
	}
	total := 0
	for _, m := range byHome {
		total += len(m)
	}
	b.mu.Unlock()

	for _, cl := range toStop {
		cl.stop()
	}
	return total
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
		supportsStructured: true,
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
	if maj < codexMinMajor || (maj == codexMinMajor && minV < codexMinMinor) {
		caps.supportsStructured = false
	}
	return caps
}

func codexSocketPrefix(codexHome string) string {
	return "codex:" + codexHome + ":"
}

func codexThreadPrefix(codexHome, threadID string) string {
	return "codex:" + codexHome + ":" + strings.ToLower(strings.TrimSpace(threadID)) + ":"
}

func codexExternalKey(codexHome, threadID, reqIDKey string) string {
	return codexThreadPrefix(codexHome, threadID) + reqIDKey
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
	writeMu  sync.Mutex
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
	return &codexSocketClient{
		bridge:     bridge,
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

func (c *codexSocketClient) run() {
	defer close(c.done)
	defer c.bridge.perms.ResolveExternalByPrefix(codexSocketPrefix(c.codexHome), proto.PermissionReasonClosed)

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
		c.bridge.perms.ResolveExternalByPrefix(codexSocketPrefix(c.codexHome), proto.PermissionReasonDisconnected)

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

func (c *codexSocketClient) dialControlSocket(ctx context.Context) (*websocket.Conn, error) {
	info, err := c.bridge.rd.stat(proto.ReadCodexAppServer, c.sockPath)
	if err != nil {
		return nil, fmt.Errorf("codex control socket unavailable: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return nil, errors.New("codex control path is not a unix socket")
	}
	if c.bridge.checkUID && !c.bridge.rd.ownedByUID(proto.ReadCodexAppServer, c.sockPath, c.bridge.uid) {
		return nil, errors.New("codex control socket not owned by user")
	}
	assertDeclaredEgress(proto.EgressCodexAppServer)

	dialCtx, cancel := context.WithTimeout(ctx, codexDialTimeout)
	defer cancel()
	nd := &net.Dialer{Timeout: codexDialTimeout}
	httpClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
				return nd.DialContext(dctx, "unix", c.sockPath)
			},
		},
	}
	ws, _, err := websocket.Dial(dialCtx, "ws://localhost/", &websocket.DialOptions{
		HTTPClient: httpClient,
	})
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
	c.ws = ws
	c.connMu.Unlock()

	readCtx, readCancel := context.WithCancel(context.Background())
	connAlive := true
	defer func() {
		if connAlive {
			c.unsubscribeAllBestEffort(ws)
		}
		c.connMu.Lock()
		c.ws = nil
		c.connMu.Unlock()
		_ = ws.Close(websocket.StatusNormalClosure, "corrald disconnect")
		readCancel()
		c.failAllWaiters(errors.New("codex app-server connection closed"))
		c.mu.Lock()
		c.subscribed = make(map[string]bool)
		c.failedAt = make(map[string]time.Time)
		c.fileCache = make(map[string][]codexFileChangeSummary)
		c.mu.Unlock()
	}()

	readErrCh := make(chan error, 1)
	go func() {
		readErrCh <- c.readLoop(readCtx, ws)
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
			// Only retry with narrower capabilities when initialize rejected params.
			if strings.Contains(strings.ToLower(rpcErr.Message), "already initialized") {
				return probeCodexVersion("", att.experimental), nil
			}
			continue
		}
		var initResp struct {
			UserAgent string `json:"userAgent"`
		}
		_ = json.Unmarshal(res, &initResp)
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
		_, _, err := c.call(ctx, "thread/unsubscribe", map[string]any{"threadId": tid})
		c.mu.Lock()
		delete(c.subscribed, tid)
		delete(c.failedAt, tid)
		c.deleteFileCacheForThreadLocked(tid)
		c.mu.Unlock()
		c.bridge.perms.ResolveExternalByPrefix(codexThreadPrefix(c.codexHome, tid), proto.PermissionReasonClosed)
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
			c.failedAt[tid] = time.Now()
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
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return ws.Write(ctx, websocket.MessageText, b)
}

func (c *codexSocketClient) sendServerResponse(rawID json.RawMessage, result any) error {
	c.connMu.Lock()
	ws := c.ws
	c.connMu.Unlock()
	if ws == nil {
		return errors.New("codex app-server disconnected")
	}
	ctx, cancel := context.WithTimeout(c.ctx, codexRPCTimeout)
	defer cancel()
	return c.writeJSON(ctx, ws, struct {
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

func (c *codexSocketClient) readLoop(ctx context.Context, ws *websocket.Conn) error {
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
			c.handleServerRequest(frame.ID, frame.Method, frame.Params)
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
		c.bridge.perms.ResolveExternal(codexExternalKey(c.codexHome, p.ThreadID, reqKey), proto.PermissionReasonTerminal, "")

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
			c.deleteFileCacheForThreadLocked(tid)
			c.mu.Unlock()
			c.bridge.perms.ResolveExternalByPrefix(codexThreadPrefix(c.codexHome, tid), proto.PermissionReasonClosed)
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
		if json.Unmarshal(item, &entry) != nil || strings.TrimSpace(entry.Path) == "" {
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

func (c *codexSocketClient) handleServerRequest(rawID json.RawMessage, method string, params json.RawMessage) {
	idCopy := append(json.RawMessage(nil), bytes.TrimSpace(rawID)...)
	reqKey := canonicalCodexReqID(idCopy)
	if reqKey == "" {
		return
	}

	switch method {
	case "item/commandExecution/requestApproval":
		c.handleCommandApproval(idCopy, reqKey, params)
	case "item/fileChange/requestApproval":
		c.handleFileChangeApproval(idCopy, reqKey, params)
	case "item/tool/requestUserInput":
		c.handleToolUserInput(idCopy, reqKey, params)
	case "item/permissions/requestApproval":
		c.handlePermissionsApproval(idCopy, reqKey, params)
	case "mcpServer/elicitation/request":
		c.handleMcpElicitation(idCopy, reqKey, params)
	}
}

func (c *codexSocketClient) handleCommandApproval(rawID json.RawMessage, reqKey string, params json.RawMessage) {
	var p struct {
		Kind                   string            `json:"kind"`
		ThreadID               string            `json:"threadId"`
		TurnID                 string            `json:"turnId"`
		ItemID                 string            `json:"itemId"`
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
		return c.sendServerResponse(rawID, map[string]any{"decision": dec})
	}

	c.bridge.perms.RegisterExternal(proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: launchTok,
		SessionID:   strings.ToLower(strings.TrimSpace(p.ThreadID)),
		CWD:         p.CWD,
		ToolName:    proto.CodexToolCommand,
		ToolInput:   toolInput,
	}, codexExternalKey(c.codexHome, p.ThreadID, reqKey), validate, respond)
}

func (c *codexSocketClient) handleFileChangeApproval(rawID json.RawMessage, reqKey string, params json.RawMessage) {
	var p struct {
		ThreadID  string            `json:"threadId"`
		TurnID    string            `json:"turnId"`
		ItemID    string            `json:"itemId"`
		Reason    string            `json:"reason"`
		GrantRoot string            `json:"grantRoot"`
		Changes   []json.RawMessage `json:"changes"`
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
		return c.sendServerResponse(rawID, map[string]any{"decision": dec})
	}

	c.bridge.perms.RegisterExternal(proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: launchTok,
		SessionID:   strings.ToLower(strings.TrimSpace(p.ThreadID)),
		ToolName:    proto.CodexToolFileChange,
		ToolInput:   toolInput,
	}, codexExternalKey(c.codexHome, p.ThreadID, reqKey), validate, respond)
}

func marshalFileChangeToolInput(files []codexFileChangeSummary, reason, grantRoot, itemID string) json.RawMessage {
	build := func(fs []codexFileChangeSummary) json.RawMessage {
		obj := map[string]any{
			"files":      fs,
			"reason":     reason,
			"grant_root": grantRoot,
			"item_id":    itemID,
		}
		b, err := json.Marshal(obj)
		if err != nil {
			return nil
		}
		return b
	}
	b := build(files)
	if len(b) <= proto.MaxPermissionToolInputBytes {
		return b
	}
	// Strip diffs if diffs alone blew the wire cap, preserving every file path and kind.
	stripped := make([]codexFileChangeSummary, len(files))
	for i, f := range files {
		stripped[i] = codexFileChangeSummary{
			Path:     f.Path,
			Kind:     f.Kind,
			MovePath: f.MovePath,
		}
	}
	b = build(stripped)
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

func (c *codexSocketClient) handleToolUserInput(rawID json.RawMessage, reqKey string, params json.RawMessage) {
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

	validate := func(dp proto.PermissionDecideParams) error {
		_, err := buildResult(dp)
		return err
	}
	respond := func(dp proto.PermissionDecideParams) error {
		res, err := buildResult(dp)
		if err != nil {
			return err
		}
		return c.sendServerResponse(rawID, res)
	}

	c.bridge.perms.RegisterExternal(proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: launchTok,
		SessionID:   strings.ToLower(strings.TrimSpace(p.ThreadID)),
		ToolName:    proto.CodexToolQuestion,
		ToolInput:   toolInput,
	}, codexExternalKey(c.codexHome, p.ThreadID, reqKey), validate, respond)
}

func (c *codexSocketClient) handlePermissionsApproval(rawID json.RawMessage, reqKey string, params json.RawMessage) {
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
		return c.sendServerResponse(rawID, res)
	}

	c.bridge.perms.RegisterExternal(proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: launchTok,
		SessionID:   strings.ToLower(strings.TrimSpace(p.ThreadID)),
		CWD:         p.CWD,
		ToolName:    proto.CodexToolPermissions,
		ToolInput:   toolInput,
	}, codexExternalKey(c.codexHome, p.ThreadID, reqKey), validate, respond)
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
	if len(fields) == 0 {
		return map[string]any{}, nil
	}
	var wrapper struct {
		Content map[string]any `json:"content"`
	}
	var values map[string]any
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &wrapper); err == nil && wrapper.Content != nil {
			values = wrapper.Content
		} else if err := json.Unmarshal(trimmed, &values); err != nil {
			return nil, errors.New("invalid elicitation form values")
		}
	}
	if values == nil {
		values = map[string]any{}
	}
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		val, exists := values[f.Name]
		if !exists || val == nil {
			if f.Required {
				return nil, fmt.Errorf("missing required field %q", f.Name)
			}
			continue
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
			nv, ok := val.(float64)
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
			nv, ok := val.(float64)
			if !ok || math.IsNaN(nv) || math.IsInf(nv, 0) || math.Trunc(nv) != nv {
				return nil, fmt.Errorf("field %q must be an integer", f.Name)
			}
			if f.Minimum != nil && nv < *f.Minimum {
				return nil, fmt.Errorf("field %q below minimum", f.Name)
			}
			if f.Maximum != nil && nv > *f.Maximum {
				return nil, fmt.Errorf("field %q above maximum", f.Name)
			}
			out[f.Name] = int64(nv)
		}
	}
	return out, nil
}

func (c *codexSocketClient) handleMcpElicitation(rawID json.RawMessage, reqKey string, params json.RawMessage) {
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
		return c.sendServerResponse(rawID, res)
	}

	c.bridge.perms.RegisterExternal(proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: launchTok,
		SessionID:   strings.ToLower(strings.TrimSpace(p.ThreadID)),
		ToolName:    proto.CodexToolElicitation,
		ToolInput:   toolInput,
	}, codexExternalKey(c.codexHome, p.ThreadID, reqKey), validate, respond)
}

func extractSimpleCodexDecisions(raw []json.RawMessage) []string {
	defaults := []string{"accept", "acceptForSession", "decline", "cancel"}
	if len(raw) == 0 {
		return defaults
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
	if len(out) == 0 {
		return defaults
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
	if len(allowed) > 0 && !allowed[dec] {
		return "", fmt.Errorf("decision %q is not available for this request", dec)
	}
	return dec, nil
}
