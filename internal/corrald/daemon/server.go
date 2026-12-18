//go:build linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	// DefaultIdleTimeout is the inactivity duration with zero connected clients
	// after which corrald exits cleanly (spec §5: 10 minutes).
	DefaultIdleTimeout = 10 * time.Minute

	// DefaultDrainTimeout is the maximum time handoff waits for in-flight
	// mutating RPCs before spawning the replacement process (spec §6: 5 s).
	DefaultDrainTimeout = 5 * time.Second

	// DefaultReadyTimeout is the maximum time v1 waits for v2 to signal READY
	// during hot-update handoff (spec §6: 5 s).
	DefaultReadyTimeout = 5 * time.Second

	// DefaultPostHandoffExit is the hard cap after READY before v1 exits when
	// no mutating RPC is still in flight (spec §6: 3 s).
	DefaultPostHandoffExit = 3 * time.Second

	// DefaultPostHandoffWriteExit is the hard cap after READY when an
	// in-flight mutating RPC exceeded the 5 s drain window (spec §6: 15 s).
	DefaultPostHandoffWriteExit = 15 * time.Second

	// DefaultOldVersionGCDelay is the healthy runtime period after which older
	// versions beyond current+previous are deleted (spec §6: 5 minutes).
	DefaultOldVersionGCDelay = 5 * time.Minute

	// DefaultSocketWatchInterval is the interval for verifying that corrald.sock
	// still exists at the expected inode.
	DefaultSocketWatchInterval = 60 * time.Second

	// DefaultLifecycleLockTimeout is the maximum time a lifecycle operation
	// waits on SharedLock / OpLock before returning "busy".
	DefaultLifecycleLockTimeout = 60 * time.Second

	connOutboundQueueSize = 2048
)

// MethodOptions configures dispatch behavior for a registered RPC method.
type MethodOptions struct {
	// Mutating marks write operations (such as pane.send and pane.answer).
	// During handoff draining, new mutating calls are immediately rejected with
	// retryable handoff_in_progress, and in-flight calls are tracked for drain.
	Mutating bool

	// Idempotent marks mutating RPCs whose JSON params carry an "op_id" field.
	// Admission and OpTable registration happen atomically under stateMu before
	// the handler executes, guaranteeing that any admitted write is captured in
	// a handoff snapshot even if it stalls before reaching handler logic.
	Idempotent bool

	// Admit, if non-nil, runs synchronously on the connection reader loop BEFORE
	// starting a handler goroutine. When handled is true, result/rpcErr is
	// enqueued immediately without spawning a goroutine. When handled is false,
	// nextCtx (if non-nil) is passed to the handler goroutine.
	Admit func(ctx context.Context, conn *Conn, params json.RawMessage) (nextCtx context.Context, result any, rpcErr *proto.RPCError, handled bool)
}

// HandlerFunc handles an RPC request. Returning nil result and nil error sends
// an empty JSON object result.
type HandlerFunc func(ctx context.Context, conn *Conn, params json.RawMessage) (any, *proto.RPCError)

// StateProvider allows stage 1 agent modules (T3) to serialize and restore
// cursors or watch state across a hot-update handoff.
type StateProvider interface {
	Snapshot() (json.RawMessage, error)
	Restore(data json.RawMessage) error
}

// HealthCheckFunc returns "ok" when a daemon capability is healthy, or a short
// diagnostic error string otherwise.
type HealthCheckFunc func(ctx context.Context) string

// ReconcilerFunc runs level-triggered state reconciliation during handoff
// warmup before the replacement daemon signals READY.
type ReconcilerFunc func(ctx context.Context) error

// ServerConfig configures a Server instance.
type ServerConfig struct {
	Layout              *Layout
	Build               proto.BuildInfo
	Gateway             string
	TmuxPath            string
	ExpectedUID         *uint32
	Logger              *slog.Logger
	IdleTimeout         time.Duration
	DrainTimeout        time.Duration
	ReadyTimeout        time.Duration
	PostHandoffExit     time.Duration
	PostHandoffWriteCap time.Duration
	OldVersionGCDelay   time.Duration
	SocketWatchInterval time.Duration
	LockTimeout         time.Duration
	Lock                *FileLock
	Listener            *net.UnixListener
	InitialSnapshot     *HandoffSnapshot
	// PreReady runs BEFORE Accept starts and BEFORE OnReady signals READY.
	// Returning an error aborts startup without accepting any request or
	// signaling READY.
	PreReady func(meta *MetaRecord) error
	OnReady  func()
	// OnHardExit is triggered by time.AfterFunc started immediately upon
	// receiving READY during handoff. Defaults to os.Exit(0).
	OnHardExit func()
}

type registeredMethod struct {
	opts MethodOptions
	fn   HandlerFunc
}

var (
	modulesMu sync.Mutex
	modules   []func(*Server)
)

// RegisterModule registers a host module attachment callback invoked for each
// daemon Server started via CLI serve.
func RegisterModule(fn func(*Server)) {
	if fn == nil {
		return
	}
	modulesMu.Lock()
	defer modulesMu.Unlock()
	modules = append(modules, fn)
}

func attachRegisteredModules(s *Server) {
	modulesMu.Lock()
	list := append(([]func(*Server))(nil), modules...)
	modulesMu.Unlock()
	for _, fn := range list {
		fn(s)
	}
}

var errAlreadyReplied = errors.New("response already enqueued")

// Server is the corrald Unix domain socket RPC and event server.
type Server struct {
	cfg              ServerConfig
	layout           *Layout
	build            proto.BuildInfo
	expectedUID      uint32
	log              *slog.Logger
	startedAt        time.Time
	procStart        string
	instanceToken    string
	runtimeTokenPath string
	bootID           string
	hostname         string

	bus     *EventBus
	ops     *OpTable
	clients *ClientRegistry

	mu             sync.RWMutex
	methods        map[string]registeredMethod
	stateProviders map[string]StateProvider
	healthChecks   map[string]HealthCheckFunc
	reconcilers    []ReconcilerFunc
	closers        []func()

	// listenerOpMu strictly serializes socket rebind and handoff listener
	// pause/dup/spawn/rollback so they can never interleave or unpause each other.
	listenerOpMu sync.Mutex

	stateMu          sync.Mutex
	state            string // proto.StateRunning or proto.StateDraining
	inflightWrites   int
	writeDoneCh      chan struct{}
	handoffActive    bool
	handedOff        bool
	rollbackDegraded string

	acceptMu      sync.Mutex
	acceptCond    *sync.Cond
	acceptPaused  bool
	acceptInCall  bool
	acceptStopped bool

	// clientGateMu serializes daemon.hello registration against conditional
	// daemon.shutdown (OnlyIfSoleGateway) so a newly arriving gateway can never
	// race past an exclusivity check into a shutting-down daemon.
	// Lock order: clientGateMu -> connMu -> c.mu / clients.mu.
	clientGateMu sync.Mutex
	shuttingDown bool

	connMu              sync.Mutex
	conns               map[*Conn]struct{}
	nextConnID          uint64
	onGatewayDisconnect []func(*Conn)
	idleTimer           *time.Timer
	idleStopped         bool

	sockMu  sync.Mutex
	sockDev uint64
	sockIno uint64
	sockOK  atomic.Bool

	ln       *net.UnixListener
	lock     *FileLock
	cancelFn context.CancelFunc
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// NewServer constructs a corrald RPC server with built-in daemon.* methods
// registered. Call Serve(ctx) to begin accepting connections.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Layout == nil {
		return nil, errors.New("server layout is required")
	}
	if cfg.Logger == nil {
		cfg.Logger = NewLogger(io.Discard)
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = DefaultIdleTimeout
	}
	if cfg.DrainTimeout <= 0 {
		cfg.DrainTimeout = DefaultDrainTimeout
	}
	if cfg.ReadyTimeout <= 0 {
		cfg.ReadyTimeout = DefaultReadyTimeout
	}
	if cfg.PostHandoffExit <= 0 {
		cfg.PostHandoffExit = DefaultPostHandoffExit
	}
	if cfg.PostHandoffWriteCap <= 0 {
		cfg.PostHandoffWriteCap = DefaultPostHandoffWriteExit
	}
	if cfg.OldVersionGCDelay <= 0 {
		cfg.OldVersionGCDelay = DefaultOldVersionGCDelay
	}
	if cfg.SocketWatchInterval <= 0 {
		cfg.SocketWatchInterval = DefaultSocketWatchInterval
	}
	if cfg.LockTimeout <= 0 {
		cfg.LockTimeout = defaultLifecycleLockTimeout()
	}
	expectedUID := cfg.Layout.UID
	if cfg.ExpectedUID != nil {
		expectedUID = *cfg.ExpectedUID
	}

	clients, err := OpenClientRegistry(cfg.Layout.ClientsJSON)
	if err != nil {
		return nil, fmt.Errorf("open client registry: %w", err)
	}
	procStart, _, _ := ProcStartTime(os.Getpid())

	s := &Server{
		cfg:            cfg,
		layout:         cfg.Layout,
		build:          cfg.Build,
		expectedUID:    expectedUID,
		log:            cfg.Logger,
		startedAt:      time.Now().UTC(),
		procStart:      procStart,
		bus:            NewEventBus(DefaultEventRingSize),
		ops:            NewOpTable(defaultOpTableCapacity, defaultOpTableTTL),
		clients:        clients,
		methods:        make(map[string]registeredMethod),
		stateProviders: make(map[string]StateProvider),
		healthChecks:   make(map[string]HealthCheckFunc),
		state:          proto.StateRunning,
		writeDoneCh:    make(chan struct{}, 1),
		conns:          make(map[*Conn]struct{}),
		ln:             cfg.Listener,
		lock:           cfg.Lock,
	}
	s.acceptCond = sync.NewCond(&s.acceptMu)
	s.sockOK.Store(true)

	s.registerBuiltinMethods()
	registerTestMethods(s)
	return s, nil
}

// Register adds an RPC method to the server's dispatch table.
func (s *Server) Register(method string, opts MethodOptions, fn HandlerFunc) {
	if opts.Idempotent {
		opts.Mutating = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.methods[method] = registeredMethod{opts: opts, fn: fn}
}

// RegisterStateProvider attaches a T3 module state snapshot/restore hook.
func (s *Server) RegisterStateProvider(name string, p StateProvider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stateProviders[name] = p
}

// RegisterHealthCheck attaches a capability health check included in daemon.health.
func (s *Server) RegisterHealthCheck(name string, fn HealthCheckFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.healthChecks[name] = fn
}

// RegisterReconciler attaches a level-triggered reconciliation hook invoked
// during handoff warmup before signaling READY.
func (s *Server) RegisterReconciler(fn ReconcilerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reconcilers = append(s.reconcilers, fn)
}

// RegisterCloser attaches a cleanup callback invoked when Serve shuts down.
func (s *Server) RegisterCloser(fn func()) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closers = append(s.closers, fn)
}

// Layout returns the server's resolved host path layout.
func (s *Server) Layout() *Layout { return s.layout }

// TmuxPath returns the validated optional tmux binary path passed via --tmux.
func (s *Server) TmuxPath() string { return s.cfg.TmuxPath }

// Bus returns the server's EventBus for emitting events.
func (s *Server) Bus() *EventBus { return s.bus }

// Logger returns the server's structured logger.
func (s *Server) Logger() *slog.Logger { return s.log }

// EmitToGateways emits an event on the EventBus (assigning epoch/seq and
// storing it in the replay ring) and also delivers it to any connected
// non-hook gateway connection that is not currently subscribed to the bus
// (for example after agent.unwatch), delivering at most once per connection.
func (s *Server) EmitToGateways(eventName string, data any) (proto.Event, error) {
	ev, delivered, err := s.bus.EmitWithDelivered(eventName, data)
	if err != nil {
		return proto.Event{}, err
	}
	s.connMu.Lock()
	extras := make([]*Conn, 0, len(s.conns))
	for c := range s.conns {
		if _, already := delivered[c]; already {
			continue
		}
		if c.HasHello() && !c.IsHook() {
			extras = append(extras, c)
		}
	}
	s.connMu.Unlock()
	for _, c := range extras {
		c.DeliverEvent(ev)
	}
	return ev, nil
}

// Ops returns the server's OpTable for idempotent write execution.
func (s *Server) Ops() *OpTable { return s.ops }

// Clients returns the server's persisted ClientRegistry.
func (s *Server) Clients() *ClientRegistry { return s.clients }

// HandedOff reports whether the server exited because control was handed off
// cleanly to a replacement process.
func (s *Server) HandedOff() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.handedOff
}

func (s *Server) currentMetaRecord() *MetaRecord {
	meta := &MetaRecord{
		PID:        os.Getpid(),
		StartTime:  s.procStart,
		Version:    s.build.Version,
		Release:    s.build.Release,
		Commit:     s.build.Commit,
		Epoch:      s.bus.Epoch(),
		StartedAt:  s.startedAt.Format(time.RFC3339),
		SocketPath: s.layout.SocketPath,
		Gateway:    s.cfg.Gateway,
		TmuxPath:   s.cfg.TmuxPath,
	}
	if snap := s.cfg.InitialSnapshot; snap != nil {
		meta.PrevPID = snap.OldPID
		meta.PrevStartTime = snap.OldStartTime
	}
	return meta
}

// Serve binds (or adopts) the Unix listener, completes PreReady cutover BEFORE
// starting Accept, invokes OnReady, and serves RPC connections until shutdown,
// idle timeout, context cancel, or hot-update handoff.
func (s *Server) Serve(parentCtx context.Context) error {
	ctx, cancel := context.WithCancel(parentCtx)
	s.cancelFn = cancel
	defer cancel()

	// Restore handoff snapshot if starting as a replacement daemon.
	// Rule 2: Hot updates ALWAYS start a fresh epoch (clients perform a full
	// resync on reconnect); Clients, OpTable (defense-in-depth), and Modules
	// are restored from the snapshot.
	if snap := s.cfg.InitialSnapshot; snap != nil {
		if snap.Schema != HandoffSnapshotSchema {
			return fmt.Errorf("unsupported handoff snapshot schema %d (want %d)", snap.Schema, HandoffSnapshotSchema)
		}
		if err := s.clients.Restore(snap.Clients); err != nil {
			s.log.Warn("restore clients failed", "err", err)
		}
		s.ops.Restore(snap.Ops)
		s.restoreModuleStates(snap.Modules)
	}

	if err := s.layout.EnsureRunDir(); err != nil {
		s.log.Warn("shared pane lock run dir unavailable; will skip state run dir", "dir", s.layout.RunDir, "err", err)
	}

	if s.ln == nil {
		ln, err := s.listenUnixPath(s.layout.SocketPath)
		if err != nil {
			return err
		}
		s.ln = ln
	}
	s.ln.SetUnlinkOnClose(false)

	if dev, ino, err := FileInode(s.layout.SocketPath); err == nil {
		s.sockMu.Lock()
		s.sockDev, s.sockIno = dev, ino
		s.sockMu.Unlock()
	}

	if s.cfg.InitialSnapshot != nil {
		if err := s.reconcileAll(ctx); err != nil {
			s.log.Warn("handoff reconciliation returned error", "err", err)
		}
	}

	meta := s.currentMetaRecord()

	// Perform persistent cutover BEFORE accepting any connections or requests.
	if s.cfg.PreReady != nil {
		if err := s.cfg.PreReady(meta); err != nil {
			s.closeListenerForExit()
			return err
		}
	} else {
		if err := WriteMetaRecord(s.layout.MetaJSON, meta); err != nil {
			s.closeListenerForExit()
			return fmt.Errorf("write meta.json: %w", err)
		}
	}
	// Generate a fresh runtime instance token on every serve startup and write
	// it atomically (0600) before accepting connections or signaling READY.
	instanceToken, err := GenerateInstanceToken()
	if err != nil {
		s.closeListenerForExit()
		return err
	}
	if err := WriteInstanceToken(s.layout.InstanceTokenPath, instanceToken); err != nil {
		s.closeListenerForExit()
		return fmt.Errorf("write instance-token: %w", err)
	}
	s.instanceToken = instanceToken
	s.bootID = readHostBootID()
	s.hostname = readHostHostname()
	if s.layout.RuntimeTokenPath != "" {
		dirOK := true
		if s.layout.RuntimeTokenDir != "" {
			if err := os.Mkdir(s.layout.RuntimeTokenDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				dirOK = false
			}
			if dirOK {
				if err := EnsureSecureDir(s.layout.RuntimeTokenDir, s.layout.UID); err != nil {
					dirOK = false
				}
			}
		}
		if dirOK {
			if err := WriteInstanceToken(s.layout.RuntimeTokenPath, instanceToken); err == nil {
				s.runtimeTokenPath = s.layout.RuntimeTokenPath
			} else {
				s.log.Warn("write runtime instance-token failed", "err", err)
			}
		}
	}

	s.log.Info("corrald serving",
		"pid", meta.PID,
		"version", meta.Version,
		"release", meta.Release,
		"epoch", meta.Epoch,
		"socket", meta.SocketPath,
		"handoff", s.cfg.InitialSnapshot != nil,
	)

	s.armIdleTimer()

	s.wg.Add(1)
	go s.acceptLoop(ctx)

	s.wg.Add(1)
	go s.socketWatchLoop(ctx)

	s.wg.Add(1)
	go s.oldVersionGCLoop(ctx)

	if s.cfg.OnReady != nil {
		s.cfg.OnReady()
	}

	<-ctx.Done()

	s.runClosers()
	s.stopIdleTimer()
	s.closeListenerForExit()
	s.closeAllConns()
	s.wg.Wait()

	if !s.HandedOff() {
		// Fix13 Item #5: Remove socket ONLY at layout.SocketPath and ONLY if
		// Lstat confirms it is a Unix socket.
		_ = removeOwnedSocket(s.layout.SocketPath)
		if s.layout.SocketUsesTmpDir {
			_ = os.Remove(s.layout.SocketDir)
		}
		_ = os.Remove(s.layout.MetaJSON)
		_ = os.Remove(s.layout.InstanceTokenPath)
		if s.runtimeTokenPath != "" {
			_ = os.Remove(s.runtimeTokenPath)
			if s.layout.RuntimeTokenDir != "" {
				_ = os.Remove(s.layout.RuntimeTokenDir)
			}
		}
		s.log.Info("corrald stopped", "pid", os.Getpid())
	} else {
		// Round-4 #4: Never cancel the post-READY hard-exit timer; it stays
		// armed through log writes and caller defers (e.g. rotLog.Close) until
		// the process actually terminates.
		s.log.Info("corrald exited after handoff", "pid", os.Getpid())
	}
	return nil
}

func (s *Server) listenUnixPath(sockPath string) (*net.UnixListener, error) {
	if err := s.layout.EnsureSocketDir(); err != nil {
		return nil, fmt.Errorf("prepare socket dir: %w", err)
	}
	_ = os.Remove(sockPath)
	addr := &net.UnixAddr{Name: sockPath, Net: "unix"}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, fmt.Errorf("listen unix %s: %w", sockPath, err)
	}
	ln.SetUnlinkOnClose(false)
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, fmt.Errorf("chmod socket %s: %w", sockPath, err)
	}
	return ln, nil
}

// rebindSocket atomically rebinds corrald.sock when the socket file has been
// removed or replaced. It holds listenerOpMu across the entire operation so it
// is strictly mutually exclusive with handoff and can never unpause a
// handoff-paused accept loop.
func (s *Server) rebindSocket() error {
	s.listenerOpMu.Lock()
	defer s.listenerOpMu.Unlock()

	s.stateMu.Lock()
	busy := s.handoffActive || s.handedOff
	s.stateMu.Unlock()
	if busy {
		return nil
	}

	s.sockMu.Lock()
	wantDev, wantIno := s.sockDev, s.sockIno
	s.sockMu.Unlock()
	if wantIno != 0 {
		if dev, ino, err := FileInode(s.layout.SocketPath); err == nil && dev == wantDev && ino == wantIno {
			s.sockOK.Store(true)
			return nil
		}
	}

	if err := s.pauseAccept(); err != nil {
		return err
	}
	defer s.resumeAccept()

	if err := s.layout.EnsureSocketDir(); err != nil {
		return err
	}

	tmpSock := filepath.Join(s.layout.SocketDir, fmt.Sprintf(".rebind-%d-%s.sock", os.Getpid(), RandomHex(3)))
	var newLn *net.UnixListener
	var err error
	if len(tmpSock) <= MaxSocketPath {
		_ = os.Remove(tmpSock)
		newLn, err = net.ListenUnix("unix", &net.UnixAddr{Name: tmpSock, Net: "unix"})
		if err != nil {
			return fmt.Errorf("rebind listen %s: %w", tmpSock, err)
		}
		newLn.SetUnlinkOnClose(false)
		if chmodErr := os.Chmod(tmpSock, 0o600); chmodErr != nil {
			_ = newLn.Close()
			_ = os.Remove(tmpSock)
			return fmt.Errorf("rebind chmod %s: %w", tmpSock, chmodErr)
		}
		if renErr := os.Rename(tmpSock, s.layout.SocketPath); renErr != nil {
			_ = newLn.Close()
			_ = os.Remove(tmpSock)
			return fmt.Errorf("rebind rename %s -> %s: %w", tmpSock, s.layout.SocketPath, renErr)
		}
	} else {
		newLn, err = s.listenUnixPath(s.layout.SocketPath)
		if err != nil {
			return err
		}
	}

	s.acceptMu.Lock()
	oldLn := s.ln
	s.ln = newLn
	s.acceptMu.Unlock()

	if oldLn != nil {
		oldLn.SetUnlinkOnClose(false)
		_ = oldLn.Close()
	}

	if dev, ino, statErr := FileInode(s.layout.SocketPath); statErr == nil {
		s.sockMu.Lock()
		s.sockDev, s.sockIno = dev, ino
		s.sockMu.Unlock()
	}
	s.sockOK.Store(true)
	s.log.Info("rebound missing unix socket", "socket", s.layout.SocketPath)
	return nil
}

// RequestShutdown cancels the server's main loop cleanly.
func (s *Server) RequestShutdown() {
	s.stopOnce.Do(func() {
		if s.cancelFn != nil {
			s.cancelFn()
		}
	})
}

func (s *Server) closeListenerForExit() {
	s.acceptMu.Lock()
	s.acceptStopped = true
	s.acceptPaused = false
	if s.ln != nil {
		s.ln.SetUnlinkOnClose(false)
		_ = s.ln.Close()
	}
	s.acceptCond.Broadcast()
	s.acceptMu.Unlock()
}

func (s *Server) acceptLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		s.acceptMu.Lock()
		for s.acceptPaused && !s.acceptStopped {
			s.acceptCond.Wait()
		}
		if s.acceptStopped || ctx.Err() != nil {
			s.acceptStopped = true
			s.acceptCond.Broadcast()
			s.acceptMu.Unlock()
			return
		}
		s.acceptInCall = true
		ln := s.ln
		s.acceptMu.Unlock()

		rawConn, err := ln.AcceptUnix()

		s.acceptMu.Lock()
		s.acceptInCall = false
		paused := s.acceptPaused
		stopped := s.acceptStopped
		s.acceptCond.Broadcast()
		s.acceptMu.Unlock()

		if err != nil {
			if paused {
				continue
			}
			if stopped || ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			s.log.Error("accept failed", "err", err)
			time.Sleep(20 * time.Millisecond)
			continue
		}

		peerUID, peerPID, credErr := CheckPeerCred(rawConn, s.expectedUID)
		if credErr != nil {
			s.log.Warn("rejected peer with mismatched uid",
				"peer_uid", peerUID,
				"peer_pid", peerPID,
				"expected_uid", s.expectedUID,
			)
			_ = rawConn.Close()
			continue
		}

		c := s.newConn(rawConn, peerPID)
		s.addConn(c)
		s.wg.Add(1)
		go s.serveConn(ctx, c)
	}
}

func (s *Server) socketWatchLoop(ctx context.Context) {
	defer s.wg.Done()
	t := time.NewTicker(s.cfg.SocketWatchInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sockMu.Lock()
			wantDev, wantIno := s.sockDev, s.sockIno
			s.sockMu.Unlock()
			if wantIno == 0 {
				continue
			}
			dev, ino, err := FileInode(s.layout.SocketPath)
			if err != nil || dev != wantDev || ino != wantIno {
				s.sockOK.Store(false)
				s.log.Warn("socket path missing or inode changed; attempting rebind", "socket", s.layout.SocketPath, "err", err)
				if rebindErr := s.rebindSocket(); rebindErr != nil {
					s.log.Error("socket rebind failed", "socket", s.layout.SocketPath, "err", rebindErr)
				}
			} else {
				s.sockOK.Store(true)
			}
		}
	}
}

func (s *Server) oldVersionGCLoop(ctx context.Context) {
	defer s.wg.Done()
	timer := time.NewTimer(s.cfg.OldVersionGCDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
		if s.HandedOff() {
			return
		}
		removed, err := PruneOldVersions(s.layout, s.build.Version, s.build.Release)
		if err != nil {
			s.log.Warn("old version gc error", "err", err)
		} else if len(removed) > 0 {
			s.log.Info("pruned old corrald versions", "removed", removed)
		}
	}
}

func (s *Server) armIdleTimer() {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.idleStopped || len(s.conns) > 0 {
		return
	}
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	s.idleTimer = time.AfterFunc(s.cfg.IdleTimeout, func() {
		s.connMu.Lock()
		empty := len(s.conns) == 0 && !s.idleStopped
		s.connMu.Unlock()
		if !empty {
			return
		}
		s.stateMu.Lock()
		handingOff := s.handoffActive || s.handedOff
		s.stateMu.Unlock()
		if handingOff {
			return
		}
		s.log.Info("idle timeout reached with no connected gateways; exiting", "timeout", s.cfg.IdleTimeout)
		s.RequestShutdown()
	})
}

func (s *Server) stopIdleTimer() {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	s.idleStopped = true
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
}

func (s *Server) addConn(c *Conn) {
	s.connMu.Lock()
	s.conns[c] = struct{}{}
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.connMu.Unlock()
}

func (s *Server) notifyGatewayDisconnect(c *Conn) {
	if s == nil || c == nil {
		return
	}
	c.disconnectOnce.Do(func() {
		if c.IsHook() || !c.HasHello() {
			return
		}
		s.connMu.Lock()
		var cbs []func(*Conn)
		if len(s.onGatewayDisconnect) > 0 {
			cbs = make([]func(*Conn), len(s.onGatewayDisconnect))
			copy(cbs, s.onGatewayDisconnect)
		}
		s.connMu.Unlock()
		for _, fn := range cbs {
			fn(c)
		}
	})
}

func (s *Server) removeConn(c *Conn) {
	s.bus.Unsubscribe(c)
	s.connMu.Lock()
	delete(s.conns, c)
	needIdle := len(s.conns) == 0 && !s.idleStopped
	s.connMu.Unlock()
	s.notifyGatewayDisconnect(c)
	if needIdle {
		s.armIdleTimer()
	}
}

// OnGatewayDisconnect registers a callback invoked immediately when a gateway
// connection that completed daemon.hello closes or encounters read EOF (P1-06, Round 3 §4).
func (s *Server) OnGatewayDisconnect(fn func(*Conn)) {
	if s == nil || fn == nil {
		return
	}
	s.connMu.Lock()
	s.onGatewayDisconnect = append(s.onGatewayDisconnect, fn)
	s.connMu.Unlock()
}

// ConnectedGateways returns the number of currently active gateway clients
// that have completed daemon.hello and whose read stream is still open (P1-06, Round 3 §4).
func (s *Server) ConnectedGateways() int {
	if s == nil {
		return 0
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	n := 0
	for c := range s.conns {
		if !c.IsHook() && c.HasHello() && !c.IsReadClosed() {
			n++
		}
	}
	return n
}

func (s *Server) connectedCount() int {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	n := 0
	for c := range s.conns {
		if !c.IsHook() {
			n++
		}
	}
	return n
}

func (s *Server) closeAllConns() {
	s.closeAllConnsExcept(nil)
}

func (s *Server) closeAllConnsExcept(except *Conn) {
	s.connMu.Lock()
	list := make([]*Conn, 0, len(s.conns))
	for c := range s.conns {
		if c != except {
			list = append(list, c)
		}
	}
	s.connMu.Unlock()
	for _, c := range list {
		c.Close()
	}
}

func (s *Server) broadcastControlEvent(ev proto.Event) {
	s.connMu.Lock()
	list := make([]*Conn, 0, len(s.conns))
	for c := range s.conns {
		list = append(list, c)
	}
	s.connMu.Unlock()
	for _, c := range list {
		c.DeliverEvent(ev)
	}
}

// Conn represents one authenticated Unix socket client connection.
type Conn struct {
	server  *Server
	id      uint64
	raw     *net.UnixConn
	peerPID int

	mu             sync.Mutex
	closed         bool
	readClosed     bool
	outCh          chan []byte
	doneCh         chan struct{}
	readClosedCh   chan struct{}
	disconnectOnce sync.Once
	gateway        string
	user           string
	hasHello       bool
	isHook         bool
}

// ID returns the daemon-unique monotonic identifier for this connection.
func (c *Conn) ID() uint64 {
	if c == nil {
		return 0
	}
	return c.id
}

// PeerPID returns the kernel-verified SO_PEERCRED PID of the connected local peer.
func (c *Conn) PeerPID() int {
	if c == nil {
		return 0
	}
	return c.peerPID
}

// MarkHook marks this connection as a local hook invocation rather than a
// gateway client so conditional shutdown and gateway counts ignore it.
func (c *Conn) MarkHook() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.isHook = true
	c.mu.Unlock()
}

// IsHook reports whether this connection is a local hook process.
func (c *Conn) IsHook() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	v := c.isHook
	c.mu.Unlock()
	return v
}

// HasHello reports whether this connection has completed daemon.hello.
func (c *Conn) HasHello() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	v := c.hasHello
	c.mu.Unlock()
	return v
}

// IsReadClosed reports whether this connection's read loop has hit EOF/error or closed.
func (c *Conn) IsReadClosed() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	v := c.readClosed || c.closed
	c.mu.Unlock()
	return v
}

func (c *Conn) markReadClosed() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.readClosed = true
	c.mu.Unlock()
}

func (s *Server) newConn(raw *net.UnixConn, peerPID int) *Conn {
	s.connMu.Lock()
	s.nextConnID++
	id := s.nextConnID
	s.connMu.Unlock()
	return &Conn{
		server:       s,
		id:           id,
		raw:          raw,
		peerPID:      peerPID,
		outCh:        make(chan []byte, connOutboundQueueSize),
		doneCh:       make(chan struct{}),
		readClosedCh: make(chan struct{}),
	}
}

// DeliverEvent enqueues ev onto the connection's ordered outbound channel.
// It never blocks; a saturated slow connection is closed and detached.
func (c *Conn) DeliverEvent(ev proto.Event) bool {
	b, err := json.Marshal(ev)
	if err != nil {
		return true
	}
	return c.enqueueRaw(b)
}

func (c *Conn) enqueueRaw(payload []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	select {
	case c.outCh <- payload:
		return true
	default:
		go c.Close()
		return false
	}
}

func (c *Conn) enqueueResponse(id uint64, result any, rpcErr *proto.RPCError) bool {
	b := marshalResponseBytes(id, result, rpcErr)
	return c.enqueueRaw(b)
}

// Done returns a channel that is closed when the connection terminates.
func (c *Conn) Done() <-chan struct{} {
	return c.doneCh
}

// ReadClosed returns a channel that is closed as soon as the peer closes its
// write side (EOF or read error) before waiting for in-flight RPC handlers.
func (c *Conn) ReadClosed() <-chan struct{} {
	return c.readClosedCh
}

// Close terminates the connection and stops its writer goroutine.
func (c *Conn) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	close(c.doneCh)
	c.mu.Unlock()
	_ = c.raw.Close()
}

func (s *Server) serveConn(ctx context.Context, c *Conn) {
	defer s.wg.Done()
	defer s.removeConn(c)
	defer c.Close()

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for {
			select {
			case payload := <-c.outCh:
				if err := proto.WriteFrame(c.raw, payload); err != nil {
					c.Close()
					return
				}
			case <-c.doneCh:
				for {
					select {
					case payload := <-c.outCh:
						if err := proto.WriteFrame(c.raw, payload); err != nil {
							return
						}
					default:
						return
					}
				}
			}
		}
	}()

	var reqWG sync.WaitGroup
	for {
		var req proto.Request
		if err := proto.ReadJSON(c.raw, &req); err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
				s.log.Warn("connection read error", "peer_pid", c.peerPID, "err", err)
			}
			break
		}
		if req.Method == "" {
			c.enqueueResponse(req.ID, nil, &proto.RPCError{
				Code:    proto.ErrInvalidParams,
				Message: "missing method",
			})
			continue
		}
		if req.Method == proto.MethodDaemonResume || req.Method == proto.MethodDaemonHello {
			s.dispatchRequest(ctx, c, req)
			continue
		}
		reqCtx := ctx
		s.mu.RLock()
		reg, hasReg := s.methods[req.Method]
		s.mu.RUnlock()
		if hasReg && reg.opts.Admit != nil {
			nextCtx, admitRes, admitErr, handled := reg.opts.Admit(ctx, c, req.Params)
			if handled {
				c.enqueueResponse(req.ID, admitRes, admitErr)
				continue
			}
			if nextCtx != nil {
				reqCtx = nextCtx
			}
		}
		reqWG.Add(1)
		go func(rctx context.Context, r proto.Request) {
			defer reqWG.Done()
			s.dispatchRequest(rctx, c, r)
		}(reqCtx, req)
	}

	c.markReadClosed()
	close(c.readClosedCh)
	// Round 3 §4: Immediately invalidate gateway online eligibility and revoke
	// pending Devin requests on EOF without waiting for slow in-flight RPCs.
	s.notifyGatewayDisconnect(c)
	reqWG.Wait()
	c.Close()
	<-writerDone
}

func (s *Server) dispatchRequest(ctx context.Context, c *Conn, req proto.Request) {
	switch req.Method {
	case proto.MethodDaemonResume:
		s.dispatchResume(c, req)
		return
	case proto.MethodDaemonHandoff:
		s.dispatchHandoff(ctx, c, req)
		return
	}

	s.mu.RLock()
	reg, ok := s.methods[req.Method]
	s.mu.RUnlock()
	if !ok {
		c.enqueueResponse(req.ID, nil, &proto.RPCError{
			Code:    proto.ErrMethodNotFound,
			Message: fmt.Sprintf("unknown method %q", req.Method),
		})
		return
	}

	if reg.opts.Idempotent {
		var hdr struct {
			OpID string `json:"op_id"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &hdr); err != nil {
				c.enqueueResponse(req.ID, nil, &proto.RPCError{
					Code:    proto.ErrInvalidParams,
					Message: err.Error(),
				})
				return
			}
		}
		admitted, cachedRes, cachedErr := s.enterIdempotentMutating(hdr.OpID)
		if !admitted {
			c.enqueueResponse(req.ID, cachedRes, cachedErr)
			return
		}
		defer s.leaveMutating()

		var (
			rawRes json.RawMessage
			rpcErr *proto.RPCError
		)
		func() {
			defer func() {
				if r := recover(); r != nil {
					rpcErr = &proto.RPCError{
						Code:    proto.ErrInternal,
						Message: fmt.Sprintf("operation panic: %v", r),
					}
				}
			}()
			res, err := reg.fn(ctx, c, req.Params)
			if err != nil {
				rpcErr = err
				return
			}
			if res == nil {
				rawRes = json.RawMessage(`{}`)
			} else if r, ok := res.(json.RawMessage); ok {
				rawRes = r
			} else {
				encoded, merr := json.Marshal(res)
				if merr != nil {
					rpcErr = &proto.RPCError{Code: proto.ErrInternal, Message: merr.Error()}
					return
				}
				rawRes = encoded
			}
		}()

		s.ops.Finish(hdr.OpID, rawRes, rpcErr)
		c.enqueueResponse(req.ID, rawRes, rpcErr)
		return
	}

	if reg.opts.Mutating {
		if !s.enterMutating() {
			c.enqueueResponse(req.ID, nil, &proto.RPCError{
				Code:      proto.ErrHandoffInProgress,
				Message:   "daemon handoff in progress; retry after reconnect",
				Retryable: true,
			})
			return
		}
		defer s.leaveMutating()
	}

	res, rpcErr := reg.fn(ctx, c, req.Params)
	if errors.Is(asErr(res), errAlreadyReplied) {
		return
	}
	c.enqueueResponse(req.ID, res, rpcErr)
}

func asErr(v any) error {
	e, _ := v.(error)
	return e
}

func (s *Server) enterIdempotentMutating(opID string) (admitted bool, cachedRes json.RawMessage, cachedErr *proto.RPCError) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.state == proto.StateDraining || s.handedOff {
		return false, nil, &proto.RPCError{
			Code:      proto.ErrHandoffInProgress,
			Message:   "daemon handoff in progress; retry after reconnect",
			Retryable: true,
		}
	}
	admitted, cachedRes, cachedErr = s.ops.Begin(opID)
	if !admitted {
		return false, cachedRes, cachedErr
	}
	s.inflightWrites++
	return true, nil, nil
}

func (s *Server) enterMutating() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.state == proto.StateDraining || s.handedOff {
		return false
	}
	s.inflightWrites++
	return true
}

func (s *Server) leaveMutating() {
	s.stateMu.Lock()
	s.inflightWrites--
	zero := s.inflightWrites == 0
	s.stateMu.Unlock()
	if zero {
		select {
		case s.writeDoneCh <- struct{}{}:
		default:
		}
	}
}

func (s *Server) currentState() string {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.state
}

func (s *Server) registerBuiltinMethods() {
	s.Register(proto.MethodDaemonHello, MethodOptions{}, s.handleHello)
	s.Register(proto.MethodDaemonResume, MethodOptions{}, s.handleResume)
	s.Register(proto.MethodDaemonHealth, MethodOptions{}, s.handleHealth)
	s.Register(proto.MethodDaemonHandoff, MethodOptions{}, s.handleHandoff)
	s.Register(proto.MethodDaemonShutdown, MethodOptions{}, s.handleShutdown)
	s.Register(proto.MethodDaemonForget, MethodOptions{}, s.handleForget)
}

func (s *Server) handleHello(_ context.Context, c *Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.HelloParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
	}
	if err := ValidateClientFields(p.Gateway, p.GatewayVersion, p.Client.CorralUser, p.Client.HostID); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	if p.ProtoMin != 0 || p.ProtoMax != 0 {
		if !proto.ProtocolInRange(proto.Protocol, p.ProtoMin, p.ProtoMax) {
			return nil, &proto.RPCError{
				Code:    proto.ErrProtoMismatch,
				Message: fmt.Sprintf("daemon protocol %d outside gateway range [%d,%d]", proto.Protocol, p.ProtoMin, p.ProtoMax),
			}
		}
	}

	s.clientGateMu.Lock()
	if s.shuttingDown {
		s.clientGateMu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrShuttingDown, Message: "daemon is shutting down"}
	}
	c.mu.Lock()
	c.gateway = p.Gateway
	c.user = p.Client.CorralUser
	c.hasHello = true
	c.mu.Unlock()

	clients, err := s.clients.Touch(p.Gateway, p.Client.CorralUser, p.Client.HostID)
	s.clientGateMu.Unlock()
	if err != nil {
		s.log.Warn("persist client registry failed", "err", err)
	}
	s.log.Info("client hello", "gateway", p.Gateway, "user", p.Client.CorralUser, "host_id", p.Client.HostID)

	liveHostname := readHostHostname()
	if liveHostname == "" {
		liveHostname = s.hostname
	}

	return proto.HelloResult{
		Version:          s.build.Version,
		Release:          s.build.Release,
		Commit:           s.build.Commit,
		Protocol:         proto.Protocol,
		Epoch:            s.bus.Epoch(),
		Seq:              s.bus.CurrentSeq(),
		PID:              os.Getpid(),
		StartTime:        s.procStart,
		Manifest:         daemonManifest(s.cfg.Build),
		Clients:          clients,
		State:            s.currentState(),
		Features:         proto.DefaultFeatures(),
		MachineID:        s.layout.VerifiedMachineID,
		InstanceToken:    s.instanceToken,
		BootID:           s.bootID,
		Hostname:         liveHostname,
		RuntimeTokenPath: s.runtimeTokenPath,
	}, nil
}

func readHostBootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(b))
	if len(s) == 0 || len(s) > 128 || strings.ContainsAny(s, "\x00\r\n") {
		return ""
	}
	return s
}

func readHostHostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	h = strings.TrimSpace(h)
	if len(h) == 0 || len(h) > 255 || strings.ContainsAny(h, "\x00\r\n") {
		return ""
	}
	return h
}

func (s *Server) handleResume(_ context.Context, _ *Conn, _ json.RawMessage) (any, *proto.RPCError) {
	return nil, &proto.RPCError{Code: proto.ErrInternal, Message: "resume called outside request context"}
}

func (s *Server) dispatchResume(c *Conn, req proto.Request) {
	var p proto.ResumeParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			c.enqueueResponse(req.ID, nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()})
			return
		}
	}
	_, _, rpcErr := s.bus.Resume(p.Epoch, p.LastSeq, c, func(replayed []proto.Event, curSeq uint64) {
		res := proto.ResumeResult{
			Epoch:      p.Epoch,
			Replayed:   len(replayed),
			CurrentSeq: curSeq,
		}
		c.enqueueResponse(req.ID, res, nil)
		for _, ev := range replayed {
			c.DeliverEvent(ev)
		}
	})
	if rpcErr != nil {
		c.enqueueResponse(req.ID, nil, rpcErr)
	}
}

func (s *Server) handleHealth(ctx context.Context, _ *Conn, _ json.RawMessage) (any, *proto.RPCError) {
	caps := map[string]string{
		"daemon": "ok",
		"socket": "ok",
	}
	if !s.sockOK.Load() {
		caps["socket"] = "socket_missing"
	}
	s.stateMu.Lock()
	degraded := s.rollbackDegraded
	s.stateMu.Unlock()
	if degraded != "" {
		caps["state"] = "rollback_failed: " + degraded
	}
	s.mu.RLock()
	checks := make(map[string]HealthCheckFunc, len(s.healthChecks))
	for k, fn := range s.healthChecks {
		checks[k] = fn
	}
	s.mu.RUnlock()
	for name, fn := range checks {
		caps[name] = fn(ctx)
	}
	return proto.HealthResult{
		Caps:              caps,
		RSSKB:             ProcRSSKB(0),
		UptimeS:           int64(time.Since(s.startedAt).Seconds()),
		Version:           s.build.Version,
		Release:           s.build.Release,
		PID:               os.Getpid(),
		State:             s.currentState(),
		Socket:            s.layout.SocketPath,
		ConnectedGateways: s.connectedCount(),
	}, nil
}

func (s *Server) handleShutdown(_ context.Context, caller *Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.ShutdownParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
	}

	s.clientGateMu.Lock()
	if soleGW := p.OnlyIfSoleGateway; soleGW != "" {
		// Under clientGateMu, atomically verify that no other connection is
		// currently active (including a freshly re-established connection from
		// the same gateway after admin re-allowed!) AND no other gateway is
		// registered in clients.json.
		s.connMu.Lock()
		for other := range s.conns {
			// Skip connections without daemon.hello (e.g. daemon.health probes).
			// Bare hello-less event subscriptions intentionally do not block
			// conditional shutdown because all in-repo gateways send daemon.hello first.
			if other == caller || other.IsHook() || !other.HasHello() {
				continue
			}
			other.mu.Lock()
			ogw := other.gateway
			other.mu.Unlock()
			s.connMu.Unlock()
			s.clientGateMu.Unlock()
			s.log.Info("conditional shutdown refused: another connection active", "requested_gateway", soleGW, "other_gateway", ogw)
			return proto.ShutdownResult{OK: false, OtherGateways: true}, nil
		}
		s.connMu.Unlock()

		for _, rc := range s.clients.List() {
			if rc.Gateway != soleGW {
				s.clientGateMu.Unlock()
				s.log.Info("conditional shutdown refused: other gateway registered", "requested_gateway", soleGW, "other_gateway", rc.Gateway)
				return proto.ShutdownResult{OK: false, OtherGateways: true}, nil
			}
		}
	}
	s.shuttingDown = true
	s.clientGateMu.Unlock()

	s.log.Info("shutdown requested via rpc", "reason", p.Reason, "only_if_sole_gateway", p.OnlyIfSoleGateway)
	go func() {
		time.Sleep(15 * time.Millisecond)
		s.RequestShutdown()
	}()
	return proto.ShutdownResult{OK: true}, nil
}

func (s *Server) handleForget(_ context.Context, _ *Conn, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.ForgetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}
	if p.Gateway == "" && p.CorralUser == "" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "gateway or corral_user is required"}
	}
	s.clientGateMu.Lock()
	remaining, err := s.clients.Forget(p.Gateway, p.CorralUser, p.HostID)
	s.clientGateMu.Unlock()
	if err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	s.log.Info("client forgotten", "gateway", p.Gateway, "user", p.CorralUser, "remaining", remaining)
	return proto.ForgetResult{RemainingClients: remaining}, nil
}

func (s *Server) snapshotModuleStates() map[string]json.RawMessage {
	s.mu.RLock()
	providers := make(map[string]StateProvider, len(s.stateProviders))
	for k, p := range s.stateProviders {
		providers[k] = p
	}
	s.mu.RUnlock()
	if len(providers) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(providers))
	for name, p := range providers {
		raw, err := p.Snapshot()
		if err != nil {
			s.log.Warn("module snapshot failed", "module", name, "err", err)
			continue
		}
		out[name] = raw
	}
	return out
}

func (s *Server) restoreModuleStates(mods map[string]json.RawMessage) {
	if len(mods) == 0 {
		return
	}
	s.mu.RLock()
	providers := make(map[string]StateProvider, len(s.stateProviders))
	for k, p := range s.stateProviders {
		providers[k] = p
	}
	s.mu.RUnlock()
	for name, raw := range mods {
		if p, ok := providers[name]; ok {
			if err := p.Restore(raw); err != nil {
				s.log.Warn("module restore failed", "module", name, "err", err)
			}
		}
	}
}

func (s *Server) runClosers() {
	s.mu.RLock()
	fns := append(([]func())(nil), s.closers...)
	s.mu.RUnlock()
	for _, fn := range fns {
		fn()
	}
}

func (s *Server) reconcileAll(ctx context.Context) error {
	s.mu.RLock()
	recs := append([]ReconcilerFunc(nil), s.reconcilers...)
	s.mu.RUnlock()
	for _, fn := range recs {
		if err := fn(ctx); err != nil {
			return err
		}
	}
	return nil
}

func marshalResponseBytes(id uint64, result any, rpcErr *proto.RPCError) []byte {
	resp := proto.Response{ID: id, Error: rpcErr}
	if rpcErr == nil {
		if result == nil {
			resp.Result = json.RawMessage(`{}`)
		} else if raw, ok := result.(json.RawMessage); ok {
			resp.Result = raw
		} else {
			encoded, err := json.Marshal(result)
			if err != nil {
				resp.Error = &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
			} else {
				resp.Result = encoded
			}
		}
	}
	b, _ := json.Marshal(resp)
	return b
}
