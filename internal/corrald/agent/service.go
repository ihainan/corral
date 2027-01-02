//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

type connWatchState struct {
	mu     sync.Mutex
	active bool
	stopCh chan struct{}
}

type codexConnState struct {
	mu       sync.Mutex
	detached bool
	watching bool
	lastSeq  uint64
	stopCh   chan struct{}
}

// Service wires Locator, PathValidator, Tails, MessageTails, Watcher,
// PaneSender, and PermissionRegistry into a corrald daemon.Server.
type Service struct {
	srv         *daemon.Server
	locator     *Locator
	val         *PathValidator
	watcher     *Watcher
	sender      *PaneSender
	perms       *PermissionRegistry
	devin       *DevinAdapter
	ocBridge    *OpenCodeBridge
	codexBridge *CodexBridge
	acpBridge   *AgyACPBridge

	watchMu    sync.Mutex
	watchConns map[*daemon.Conn]*connWatchState
	codexConns map[*daemon.Conn]*codexConnState
}

// ServiceOptions overrides default host paths or watcher parameters (mainly for
// tests).
type ServiceOptions struct {
	LocatorOpts                   LocatorOptions
	MaxWatches                    int
	PollInterval                  time.Duration
	HerdrKickSettle               time.Duration
	HerdrRetryBase                time.Duration
	PermissionMaxPending          int
	PermissionHoldTimeout         time.Duration
	PermissionSubagentHoldTimeout time.Duration
	PermissionPollInterval        time.Duration
	OpenCodeBridgeOpts            OpenCodeBridgeOptions
	DevinAdapterOpts              DevinAdapterOptions
	CodexSocketPathFn             func(codexHome string) string
	AgyACPBridgeOpts              AgyACPBridgeOptions
}

// Attach constructs a default agent Service for srv and registers its RPC
// methods, health checks, state provider, and shutdown hook.
func Attach(srv *daemon.Server) {
	_, _ = Register(srv, ServiceOptions{})
}

// Register constructs an agent Service with custom options and attaches it to
// srv.
func Register(srv *daemon.Server, opts ServiceOptions) (*Service, error) {
	layout := srv.Layout()
	locOpts := opts.LocatorOpts
	if locOpts.Home == "" && layout != nil {
		locOpts.Home = layout.Home
	}
	if locOpts.UID == nil && layout != nil {
		u := layout.UID
		locOpts.UID = &u
	}

	valUID := uint32(0)
	if locOpts.UID != nil {
		valUID = *locOpts.UID
	}
	if locOpts.Tmux == nil {
		locOpts.Tmux = NewTmuxExecutorWithPath(locOpts.Home, srv.TmuxPath(), valUID)
	}
	val := NewPathValidator(locOpts.Home, valUID, locOpts.ProcRoot)

	var svc *Service
	userOnDiscovered := locOpts.OnDiscovered
	locOpts.OnDiscovered = func(scope string, logs, claudeDirs, codexHomes []string) {
		val.UpdateDiscovered(scope, logs, claudeDirs, codexHomes)
		if svc != nil && svc.watcher != nil {
			svc.watcher.NotifyDiscovered()
		}
		if userOnDiscovered != nil {
			userOnDiscovered(scope, logs, claudeDirs, codexHomes)
		}
	}

	userOnHerdrSockets := locOpts.OnHerdrSockets
	locOpts.OnHerdrSockets = func(scope string, sockets []string) {
		val.UpdateHerdrSockets(scope, sockets)
		if svc != nil && svc.watcher != nil {
			svc.watcher.NotifyDiscovered()
		}
		if userOnHerdrSockets != nil {
			userOnHerdrSockets(scope, sockets)
		}
	}

	userOnOCPIDs := locOpts.OnOpenCodeServicePIDs
	userOnOCServers := locOpts.OnOpenCodeServiceServers
	locOpts.OnOpenCodeServiceServers = func(clientPIDs, serverPIDs []int) {
		if svc != nil && svc.ocBridge != nil {
			svc.ocBridge.UpdateServicePIDs(clientPIDs, serverPIDs)
		}
		if userOnOCServers != nil {
			userOnOCServers(clientPIDs, serverPIDs)
		}
	}
	locOpts.OnOpenCodeServicePIDs = func(pids []int) {
		if userOnOCPIDs != nil {
			userOnOCPIDs(pids)
		}
	}

	loc, err := NewLocator(locOpts)
	if err != nil {
		return nil, err
	}
	val.SetEnvDirs(loc.selfClaudeConfigDir(), loc.xdgDataHome())

	herdrExec := NewHerdrExecutor(valUID, loc.rd, val)
	sender := NewPaneSender(loc, val, loc.tmux, herdrExec)
	if layout != nil && layout.RunDir != "" {
		sender.SetStateRunDir(layout.RunDir)
	}

	watcher := NewWatcher(WatchWatcherOptions{
		Locator:         loc,
		Validator:       val,
		Herdr:           herdrExec,
		Emit:            srv.Bus().Emit,
		MaxWatches:      opts.MaxWatches,
		PollInterval:    opts.PollInterval,
		HerdrKickSettle: opts.HerdrKickSettle,
		HerdrRetryBase:  opts.HerdrRetryBase,
	})

	perms := NewPermissionRegistry(PermissionRegistryOptions{
		Validator:           val,
		Reader:              loc.rd,
		Emit:                srv.EmitToGateways,
		Logger:              srv.Logger(),
		MaxPending:          opts.PermissionMaxPending,
		HoldTimeout:         opts.PermissionHoldTimeout,
		SubagentHoldTimeout: opts.PermissionSubagentHoldTimeout,
		PollInterval:        opts.PermissionPollInterval,
	})

	dvOpts := opts.DevinAdapterOpts
	if dvOpts.Locator == nil {
		dvOpts.Locator = loc
	}
	if dvOpts.Perms == nil {
		dvOpts.Perms = perms
	}
	if dvOpts.Emit == nil {
		dvOpts.Emit = srv.EmitToGateways
	}
	if dvOpts.ConnectedGateways == nil {
		dvOpts.ConnectedGateways = srv.ConnectedGateways
	}
	if dvOpts.Logger == nil {
		dvOpts.Logger = srv.Logger()
	}
	devinAdapter := NewDevinAdapter(dvOpts)

	ocOpts := opts.OpenCodeBridgeOpts
	if ocOpts.Perms == nil {
		ocOpts.Perms = perms
	}
	if ocOpts.Reader == nil {
		ocOpts.Reader = loc.rd
	}
	if ocOpts.Home == "" {
		ocOpts.Home = loc.home
	}
	if ocOpts.UID == nil {
		u := loc.uid
		ocOpts.UID = &u
	}
	if ocOpts.ProcRoot == "" {
		ocOpts.ProcRoot = loc.procRoot
	}
	if ocOpts.Logger == nil {
		ocOpts.Logger = srv.Logger()
	}
	ocBridge := NewOpenCodeBridge(ocOpts)

	codexBridge := NewCodexBridge(CodexBridgeOptions{
		Home:         locOpts.Home,
		UID:          valUID,
		CheckUID:     opts.CodexSocketPathFn == nil,
		Reader:       loc.rd,
		Validator:    val,
		Perms:        perms,
		Logger:       srv.Logger(),
		SocketPathFn: opts.CodexSocketPathFn,
	})

	acpOpts := opts.AgyACPBridgeOpts
	if acpOpts.StateDir == "" && layout != nil {
		acpOpts.StateDir = layout.StateDir
	}
	if acpOpts.UID == 0 {
		acpOpts.UID = valUID
		if !acpOpts.CheckUID && opts.AgyACPBridgeOpts.StateDir == "" {
			acpOpts.CheckUID = true
		}
	}
	if acpOpts.Reader == nil {
		acpOpts.Reader = loc.rd
	}
	if acpOpts.Perms == nil {
		acpOpts.Perms = perms
	}
	if acpOpts.Emit == nil {
		acpOpts.Emit = srv.EmitToGateways
	}
	if acpOpts.Logger == nil {
		acpOpts.Logger = srv.Logger()
	}
	acpBridge := NewAgyACPBridge(acpOpts)

	svc = &Service{
		srv:         srv,
		locator:     loc,
		val:         val,
		watcher:     watcher,
		sender:      sender,
		perms:       perms,
		devin:       devinAdapter,
		ocBridge:    ocBridge,
		codexBridge: codexBridge,
		acpBridge:   acpBridge,
		watchConns:  make(map[*daemon.Conn]*connWatchState),
		codexConns:  make(map[*daemon.Conn]*codexConnState),
	}

	srv.Register(proto.MethodAgentLocate, daemon.MethodOptions{}, svc.handleLocate)
	srv.Register(proto.MethodConvoTails, daemon.MethodOptions{}, svc.handleTails)
	srv.Register(proto.MethodConvoMessageTails, daemon.MethodOptions{}, svc.handleMessageTails)
	srv.Register(proto.MethodAgentWatch, daemon.MethodOptions{}, svc.handleWatch)
	srv.Register(proto.MethodAgentUnwatch, daemon.MethodOptions{}, svc.handleUnwatch)
	srv.Register(proto.MethodPaneSend, daemon.MethodOptions{Mutating: true, Idempotent: true}, svc.handlePaneSend)
	srv.Register(proto.MethodPermissionRegister, daemon.MethodOptions{Admit: perms.Admit}, svc.handlePermissionRegister)
	srv.Register(proto.MethodPermissionList, daemon.MethodOptions{}, svc.handlePermissionList)
	srv.Register(proto.MethodPermissionDecide, daemon.MethodOptions{}, svc.handlePermissionDecide)
	srv.Register(proto.MethodPermissionRelease, daemon.MethodOptions{}, svc.handlePermissionRelease)
	srv.Register(proto.MethodDevinPrecheck, daemon.MethodOptions{}, svc.handleDevinPrecheck)
	srv.Register(proto.MethodDevinRegister, daemon.MethodOptions{}, svc.handleDevinRegister)
	srv.Register(proto.MethodDevinDelivered, daemon.MethodOptions{}, svc.handleDevinDelivered)
	srv.Register(proto.MethodDevinPostToolUse, daemon.MethodOptions{}, svc.handleDevinPostToolUse)
	srv.Register(proto.MethodDevinBind, daemon.MethodOptions{}, svc.handleDevinBind)
	srv.Register(proto.MethodDevinPolicy, daemon.MethodOptions{}, svc.handleDevinPolicy)
	srv.Register(proto.MethodCodexWatchThreads, daemon.MethodOptions{}, svc.handleCodexWatchThreads)
	srv.Register(proto.MethodAgyACPList, daemon.MethodOptions{}, svc.handleAgyACPList)
	srv.Register(proto.MethodAgyACPGet, daemon.MethodOptions{}, svc.handleAgyACPGet)
	srv.Register(proto.MethodAgyACPPrompt, daemon.MethodOptions{Mutating: true}, svc.handleAgyACPPrompt)
	srv.Register(proto.MethodAgyACPCancel, daemon.MethodOptions{}, svc.handleAgyACPCancel)
	srv.Register(proto.MethodAgyACPSetModel, daemon.MethodOptions{}, svc.handleAgyACPSetModel)
	srv.Register(proto.MethodAgyACPSetMode, daemon.MethodOptions{}, svc.handleAgyACPSetMode)
	srv.Register(proto.MethodAgyACPSetEffort, daemon.MethodOptions{}, svc.handleAgyACPSetEffort)
	srv.Register(proto.MethodAgyACPRetryAuth, daemon.MethodOptions{}, svc.handleAgyACPRetryAuth)
	srv.Register(proto.MethodAgyACPClose, daemon.MethodOptions{Mutating: true}, svc.handleAgyACPClose)

	srv.RegisterHealthCheck("locate", svc.healthLocate)
	srv.RegisterHealthCheck("tails", svc.healthTails)
	srv.RegisterHealthCheck("watch", svc.healthWatch)
	srv.RegisterHealthCheck("pane.send", svc.healthPaneSend)
	srv.RegisterHealthCheck("pane.answer", svc.healthPaneSend)
	srv.RegisterHealthCheck("agy_acp", svc.healthAgyACP)
	srv.RegisterReconciler(acpBridge.Reconcile)
	srv.RegisterStateProvider("agent", svc)
	srv.RegisterCloser(svc.close)
	srv.OnGatewayDisconnect(devinAdapter.OnGatewayDisconnect)

	return svc, nil
}

func (s *Service) close() {
	s.watchMu.Lock()
	conns := make([]*daemon.Conn, 0, len(s.watchConns))
	for c := range s.watchConns {
		conns = append(conns, c)
	}
	codexStates := make([]*codexConnState, 0, len(s.codexConns))
	for c, st := range s.codexConns {
		codexStates = append(codexStates, st)
		delete(s.codexConns, c)
	}
	s.watchMu.Unlock()
	for _, st := range codexStates {
		st.mu.Lock()
		st.detached = true
		if st.watching && st.stopCh != nil {
			close(st.stopCh)
			st.watching = false
			st.stopCh = nil
		}
		st.mu.Unlock()
	}
	for _, c := range conns {
		s.detachWatchConn(c)
	}
	s.watcher.Stop()
	if s.ocBridge != nil {
		s.ocBridge.Stop()
	}
	if s.codexBridge != nil {
		s.codexBridge.Close()
	}
	if s.acpBridge != nil {
		s.acpBridge.Stop()
	}
	if s.devin != nil {
		s.devin.Close()
	}
	if s.perms != nil {
		s.perms.Close()
	}
}

// Locator returns the service's underlying Locator.
func (s *Service) Locator() *Locator { return s.locator }

// Validator returns the service's underlying PathValidator.
func (s *Service) Validator() *PathValidator { return s.val }

// Watcher returns the service's underlying Watcher.
func (s *Service) Watcher() *Watcher { return s.watcher }

// Sender returns the service's underlying PaneSender.
func (s *Service) Sender() *PaneSender { return s.sender }

// Permissions returns the service's underlying PermissionRegistry.
func (s *Service) Permissions() *PermissionRegistry { return s.perms }

// Devin returns the service's independent DevinAdapter.
func (s *Service) Devin() *DevinAdapter { return s.devin }

// OpenCodeBridge returns the service's OpenCode 2.x permission/form bridge.
func (s *Service) OpenCodeBridge() *OpenCodeBridge { return s.ocBridge }

// CodexBridge returns the service's underlying CodexBridge.
func (s *Service) CodexBridge() *CodexBridge { return s.codexBridge }

// AgyACPBridge returns the service's underlying AgyACPBridge.
func (s *Service) AgyACPBridge() *AgyACPBridge { return s.acpBridge }

func (s *Service) healthAgyACP(_ context.Context) string {
	return "ok"
}

func (s *Service) handleAgyACPList(ctx context.Context, _ *daemon.Conn, _ json.RawMessage) (any, *proto.RPCError) {
	if s.acpBridge == nil {
		return proto.AgyACPListResult{Sessions: []proto.AgyACPSessionSnap{}}, nil
	}
	return proto.AgyACPListResult{Sessions: s.acpBridge.List(ctx)}, nil
}

func (s *Service) handleAgyACPGet(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.acpBridge == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "agy_acp bridge unavailable"}
	}
	var p proto.AgyACPGetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.acpBridge.Get(ctx, p.SID)
}

func (s *Service) handleAgyACPPrompt(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.acpBridge == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "agy_acp bridge unavailable"}
	}
	var p proto.AgyACPPromptParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.acpBridge.Prompt(ctx, p)
}

func (s *Service) handleAgyACPCancel(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.acpBridge == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "agy_acp bridge unavailable"}
	}
	var p proto.AgyACPCancelParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.acpBridge.Cancel(ctx, p)
}

func (s *Service) handleAgyACPSetModel(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.acpBridge == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "agy_acp bridge unavailable"}
	}
	var p proto.AgyACPSetModelParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.acpBridge.SetModel(ctx, p)
}

func (s *Service) handleAgyACPSetMode(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.acpBridge == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "agy_acp bridge unavailable"}
	}
	var p proto.AgyACPSetModeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.acpBridge.SetMode(ctx, p)
}

func (s *Service) handleAgyACPSetEffort(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.acpBridge == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "agy_acp bridge unavailable"}
	}
	var p proto.AgyACPSetEffortParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.acpBridge.SetEffort(ctx, p)
}

func (s *Service) handleAgyACPRetryAuth(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.acpBridge == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "agy_acp bridge unavailable"}
	}
	var p proto.AgyACPRetryAuthParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.acpBridge.RetryAuth(ctx, p)
}

func (s *Service) handleAgyACPClose(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.acpBridge == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "agy_acp bridge unavailable"}
	}
	var p proto.AgyACPCloseParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.acpBridge.CloseSession(ctx, p)
}

func (s *Service) handleDevinPrecheck(_ context.Context, c *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.devin == nil {
		return proto.DevinPrecheckResult{TakeOver: false, Reason: "not_supported"}, nil
	}
	var p proto.DevinPrecheckParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.devin.HandlePrecheck(c, p)
}

func (s *Service) handleDevinRegister(ctx context.Context, c *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.devin == nil {
		return proto.DevinRegisterResult{Action: proto.PermissionActionRelease, Reason: "not_supported"}, nil
	}
	var p proto.DevinRegisterParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.devin.HandleRegister(ctx, c, p)
}

func (s *Service) handleDevinDelivered(_ context.Context, c *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.devin == nil {
		return proto.DevinDeliveredResult{OK: false}, nil
	}
	var p proto.DevinDeliveredParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.devin.HandleDelivered(c, p)
}

func (s *Service) handleDevinPostToolUse(_ context.Context, c *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.devin == nil {
		return proto.DevinPostToolUseResult{OK: false}, nil
	}
	var p proto.DevinPostToolUseParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.devin.HandlePostToolUse(c, p)
}

func (s *Service) handleDevinBind(_ context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.devin == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "devin adapter unavailable"}
	}
	var p proto.DevinBindParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.devin.HandleBind(p)
}

func (s *Service) handleDevinPolicy(_ context.Context, c *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if s.devin == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "devin adapter unavailable"}
	}
	var p proto.DevinPolicyParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.devin.HandlePolicy(c, p)
}

func (s *Service) handleCodexWatchThreads(_ context.Context, c *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.CodexWatchThreadsParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
	}
	if s.codexBridge == nil {
		return proto.CodexWatchThreadsResult{}, nil
	}
	if c == nil {
		n := s.codexBridge.UpdateConn(nil, p.Threads)
		return proto.CodexWatchThreadsResult{WatchedThreads: n}, nil
	}

	s.watchMu.Lock()
	st, ok := s.codexConns[c]
	if !ok {
		st = &codexConnState{}
		s.codexConns[c] = st
	}
	s.watchMu.Unlock()

	st.mu.Lock()
	if st.detached || connIsDead(c) {
		st.detached = true
		if st.watching && st.stopCh != nil {
			close(st.stopCh)
			st.watching = false
			st.stopCh = nil
		}
		_, toStop := s.codexBridge.updateConnDetached(c, nil)
		watched := s.codexBridge.WatchedCount()
		st.mu.Unlock()
		s.watchMu.Lock()
		if s.codexConns[c] == st {
			delete(s.codexConns, c)
		}
		s.watchMu.Unlock()
		stopCodexSocketClients(toStop)
		return proto.CodexWatchThreadsResult{WatchedThreads: watched}, nil
	}

	if p.Seq > 0 {
		if p.Seq < st.lastSeq {
			watched := s.codexBridge.WatchedCount()
			st.mu.Unlock()
			return proto.CodexWatchThreadsResult{WatchedThreads: watched}, nil
		}
		st.lastSeq = p.Seq
	}

	if !st.watching {
		stopCh := make(chan struct{})
		st.watching = true
		st.stopCh = stopCh
		go func(conn *daemon.Conn, state *codexConnState, stop <-chan struct{}) {
			select {
			case <-conn.Done():
			case <-conn.ReadClosed():
			case <-stop:
				return
			}
			state.mu.Lock()
			state.detached = true
			if state.stopCh == stop {
				state.watching = false
				state.stopCh = nil
			}
			_, toStop := s.codexBridge.updateConnDetached(conn, nil)
			state.mu.Unlock()
			s.watchMu.Lock()
			if s.codexConns[conn] == state {
				delete(s.codexConns, conn)
			}
			s.watchMu.Unlock()
			stopCodexSocketClients(toStop)
		}(c, st, stopCh)
	}

	n, toStop := s.codexBridge.updateConnDetached(c, p.Threads)
	st.mu.Unlock()
	stopCodexSocketClients(toStop)
	return proto.CodexWatchThreadsResult{WatchedThreads: n}, nil
}

func (s *Service) handlePermissionRegister(ctx context.Context, c *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	if adm, ok := ctx.Value(permAdmittedKey{}).(*permAdmission); ok && adm != nil {
		return s.perms.Register(ctx, c, adm.params)
	}
	var p proto.PermissionRegisterParams
	if len(raw) == 0 {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing params"}
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.perms.Register(ctx, c, p)
}

func (s *Service) handlePermissionList(_ context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.PermissionListParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
	}
	return s.perms.ListPage(p.Cursor, p.MaxBytes), nil
}

func (s *Service) handlePermissionDecide(_ context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.PermissionDecideParams
	if len(raw) == 0 {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing params"}
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.perms.Decide(p)
}

func (s *Service) handlePermissionRelease(_ context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.PermissionReleaseParams
	if len(raw) == 0 {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing params"}
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	return s.perms.Release(p)
}

func (s *Service) handlePaneSend(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.PaneSendParams
	if len(raw) == 0 {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing params"}
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	if p.Mode != "tmux" && p.Mode != "herdr" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "invalid mode"}
	}
	if p.Mode == "tmux" && !ValidTmuxSocket(p.TmuxSocket) {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "invalid tmux socket"}
	}
	if p.Pane == "" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing pane"}
	}
	if p.Mode == "herdr" && p.Socket != "" && s.val != nil && !s.val.HasHerdrSocket(p.Socket) {
		_ = s.locator.LocateWith(ctx, "", "", "", "", "")
		if !s.val.HasHerdrSocket(p.Socket) {
			return nil, &proto.RPCError{Code: proto.ErrPaneNotLocated, Message: "herdr socket not in located sockets"}
		}
	}
	return s.sender.Send(ctx, p), nil
}

func (s *Service) handleLocate(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.AgentLocateParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
	}
	if p.Mode == "tmux" && !ValidTmuxSocket(p.TmuxSocket) {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "invalid tmux socket"}
	}
	out := s.locator.Locate(ctx, p)
	return proto.AgentLocateResult{Out: out}, nil
}

func (s *Service) handleTails(_ context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.ConvoTailsParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
	}
	out := Tails(s.val, p.Logs)
	return proto.ConvoTailsResult{Out: out}, nil
}

func (s *Service) handleMessageTails(_ context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.ConvoTailsParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
	}
	out := MessageTails(s.val, p.Logs)
	return proto.ConvoTailsResult{Out: out}, nil
}

// lockConnState acquires the per-connection watch mutex for c while preserving
// strict lock order (cs.mu before s.watchMu). When create is true, a state
// record is created if absent; when false, returns nil if c is not registered.
func (s *Service) lockConnState(c *daemon.Conn, create bool) *connWatchState {
	for {
		s.watchMu.Lock()
		cs := s.watchConns[c]
		if cs == nil {
			if !create {
				s.watchMu.Unlock()
				return nil
			}
			cs = &connWatchState{}
			s.watchConns[c] = cs
		}
		s.watchMu.Unlock()

		cs.mu.Lock()
		s.watchMu.Lock()
		still := s.watchConns[c] == cs
		s.watchMu.Unlock()
		if still {
			return cs
		}
		cs.mu.Unlock()
	}
}

func (s *Service) detachWatchConnLocked(c *daemon.Conn, cs *connWatchState) WatchStatus {
	if cs.active && cs.stopCh != nil {
		close(cs.stopCh)
		cs.stopCh = nil
		cs.active = false
	}
	s.srv.Bus().Unsubscribe(c)
	st := s.watcher.Unsubscribe(c)
	s.watchMu.Lock()
	if s.watchConns[c] == cs {
		delete(s.watchConns, c)
	}
	s.watchMu.Unlock()
	return st
}

func (s *Service) detachWatchConn(c *daemon.Conn) WatchStatus {
	if c == nil {
		return s.watcher.Unsubscribe(nil)
	}
	cs := s.lockConnState(c, false)
	if cs == nil {
		return s.watcher.Status()
	}
	defer cs.mu.Unlock()
	return s.detachWatchConnLocked(c, cs)
}

func (s *Service) handleWatch(ctx context.Context, c *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.AgentWatchParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
	}
	if p.Stop {
		st := s.detachWatchConn(c)
		return proto.AgentWatchResult{
			Watching:     st.Watching,
			Mode:         st.Mode,
			WatchedFiles: st.WatchedFiles,
			MaxFiles:     st.MaxFiles,
			Epoch:        s.srv.Bus().Epoch(),
			Seq:          s.srv.Bus().CurrentSeq(),
		}, nil
	}

	if c == nil {
		seq := s.srv.Bus().Subscribe(nil)
		st := s.watcher.Subscribe(nil, p.Logs)
		return proto.AgentWatchResult{
			Watching:     st.Watching,
			Mode:         st.Mode,
			WatchedFiles: st.WatchedFiles,
			MaxFiles:     st.MaxFiles,
			Epoch:        s.srv.Bus().Epoch(),
			Seq:          seq,
		}, nil
	}

	// Serialize all watch/unwatch/disconnect transitions on this connection in
	// one critical section so EventBus and Watcher can never diverge.
	cs := s.lockConnState(c, true)
	defer cs.mu.Unlock()

	select {
	case <-c.Done():
		st := s.detachWatchConnLocked(c, cs)
		return proto.AgentWatchResult{
			Watching:     st.Watching,
			Mode:         st.Mode,
			WatchedFiles: st.WatchedFiles,
			MaxFiles:     st.MaxFiles,
			Epoch:        s.srv.Bus().Epoch(),
			Seq:          s.srv.Bus().CurrentSeq(),
		}, nil
	default:
	}

	seq := s.srv.Bus().Subscribe(c)
	st := s.watcher.Subscribe(c, p.Logs)

	// Maintain at most one disconnect-watcher goroutine per connection; it
	// exits immediately when unwatch/stop is called or when the connection closes.
	if !cs.active {
		stopCh := make(chan struct{})
		cs.active = true
		cs.stopCh = stopCh
		go func(conn *daemon.Conn, stop <-chan struct{}) {
			select {
			case <-conn.Done():
				s.detachWatchConn(conn)
			case <-stop:
			}
		}(c, stopCh)
	}

	return proto.AgentWatchResult{
		Watching:     st.Watching,
		Mode:         st.Mode,
		WatchedFiles: st.WatchedFiles,
		MaxFiles:     st.MaxFiles,
		Epoch:        s.srv.Bus().Epoch(),
		Seq:          seq,
	}, nil
}

func (s *Service) handleUnwatch(_ context.Context, c *daemon.Conn, _ json.RawMessage) (any, *proto.RPCError) {
	st := s.detachWatchConn(c)
	return proto.AgentWatchResult{
		Watching:     st.Watching,
		Mode:         st.Mode,
		WatchedFiles: st.WatchedFiles,
		MaxFiles:     st.MaxFiles,
		Epoch:        s.srv.Bus().Epoch(),
		Seq:          s.srv.Bus().CurrentSeq(),
	}, nil
}

func (s *Service) healthLocate(_ context.Context) string {
	if !s.locator.rd.isReadableFile(proto.ReadProc, filepath.Join(s.locator.procRoot, "self", "stat")) {
		return "noproc"
	}
	return "ok"
}

func (s *Service) healthTails(_ context.Context) string {
	return "ok"
}

func (s *Service) healthWatch(_ context.Context) string {
	return s.watcher.Health()
}

func (s *Service) healthPaneSend(_ context.Context) string {
	if !s.locator.rd.isReadableFile(proto.ReadProc, filepath.Join(s.locator.procRoot, "self", "stat")) {
		return "noproc"
	}
	return "ok"
}

type agentSnapshot struct {
	KnownLogs         []string `json:"known_logs,omitempty"`
	KnownHerdrSockets []string `json:"known_herdr_sockets,omitempty"`
}

// Snapshot implements daemon.StateProvider so known located log paths and herdr
// sockets survive hot-update handoff cleanly.
func (s *Service) Snapshot() (json.RawMessage, error) {
	return json.Marshal(agentSnapshot{
		KnownLogs:         s.val.KnownLogs(),
		KnownHerdrSockets: s.val.KnownHerdrSockets(),
	})
}

// Restore implements daemon.StateProvider.
func (s *Service) Restore(data json.RawMessage) error {
	if len(data) == 0 {
		return nil
	}
	var snap agentSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	var clean []string
	for _, p := range snap.KnownLogs {
		if isCleanAbsPath(p) && !strings.ContainsAny(p, "\x00\n") {
			clean = append(clean, p)
		}
	}
	s.val.UpdateDiscovered(LocateScopeFull, clean, nil, nil)
	var cleanSocks []string
	for _, sock := range snap.KnownHerdrSockets {
		if isCleanAbsPath(sock) && !strings.ContainsAny(sock, "\x00\n") {
			cleanSocks = append(cleanSocks, sock)
		}
	}
	if len(cleanSocks) > 0 {
		s.val.UpdateHerdrSockets("restored", cleanSocks)
	}
	return nil
}
