//go:build linux

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	acpMaxLineBytes          = 16 << 20 // 16 MiB max JSON-RPC line from agy acp
	acpMaxImageFileBytes     = 20 << 20 // 20 MiB max per image attachment read on host
	acpMaxPromptMediaBytes   = 30 << 20 // 30 MiB total decoded media per prompt
	acpStderrRingBytes       = 8 << 10  // last 8 KiB of stderr for diagnostics
	acpLiveTextCapBytes      = 128 << 10
	acpLiveThoughtCapBytes   = 128 << 10
	acpMaxLiveTools          = 64
	acpMaxToolInputBytes     = 200 << 10 // well under MaxPermissionToolInputBytes (256 KiB)
	acpDetachTimeout         = 25 * time.Second
	acpInitTimeout           = 20 * time.Second
	acpRPCTimeout            = 20 * time.Second
	acpPromptOpTTL           = 10 * time.Minute
	acpPromptOpMaxEntries    = 256
	acpCloseGrace            = 1500 * time.Millisecond
	acpTermGrace             = 1000 * time.Millisecond
	acpSubscriberQueueSize   = 16
	acpMaxResolvedHistory    = 256
	acpWorkerSockNameMaxPath = MaxSocketPath
)

type agyACPWorkerConfig struct {
	agyBin   string
	home     string
	cwd      string
	stateDir string
	sockDir  string
	resume   string
	model    string
	mode     string
	effort   string
	sandbox  bool
	label    string
	detach   bool
	statusFD int
}

// startAgyACPProcess is the single reviewed os.StartProcess call site for
// Antigravity ACP worker spawning (both --detach self-exec and `agy acp` child
// process creation). Env is always nil so the environment is inherited without
// calling os.Environ().
func startAgyACPProcess(exe string, argv []string, attr *os.ProcAttr) (*os.Process, error) {
	if !filepath.IsAbs(exe) || strings.ContainsAny(exe, "\x00\n") {
		return nil, fmt.Errorf("invalid executable path %q", exe)
	}
	if len(argv) < 2 || (argv[1] != "acp" && argv[1] != "agy-acp-worker") {
		return nil, errors.New("disallowed acp worker argv")
	}
	if attr == nil {
		return nil, errors.New("missing process attributes")
	}
	// Always inherit environment without calling os.Environ().
	attrCopy := *attr
	attrCopy.Env = nil
	return os.StartProcess(exe, argv, &attrCopy)
}

func cmdAgyACPWorker(args []string, build proto.BuildInfo, stdout io.Writer) int {
	fs := flag.NewFlagSet("agy-acp-worker", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var cfg agyACPWorkerConfig
	fs.StringVar(&cfg.agyBin, "agy-bin", "", "absolute path to agy binary")
	fs.StringVar(&cfg.home, "home", "", "user home directory")
	fs.StringVar(&cfg.cwd, "cwd", "", "working directory for agy acp")
	fs.StringVar(&cfg.stateDir, "state-dir", "", "corrald state directory")
	fs.StringVar(&cfg.sockDir, "sock-dir", "", "directory for worker Unix socket")
	fs.StringVar(&cfg.resume, "resume", "", "existing ACP session UUID to resume")
	fs.StringVar(&cfg.model, "model", "", "initial model ID")
	fs.StringVar(&cfg.mode, "mode", "", "initial mode ID")
	fs.StringVar(&cfg.effort, "effort", "", "initial thought_level effort")
	fs.BoolVar(&cfg.sandbox, "sandbox", false, "pass --sandbox to agy acp")
	fs.StringVar(&cfg.label, "label", "", "optional session label")
	fs.BoolVar(&cfg.detach, "detach", false, "detach worker into background session")
	fs.IntVar(&cfg.statusFD, "status-fd", -1, "internal: startup status pipe fd")
	if err := fs.Parse(args); err != nil {
		writeErr(stdout, "invalid_args", err.Error())
		return 2
	}

	cfg.agyBin = strings.TrimSpace(cfg.agyBin)
	cfg.home = strings.TrimSpace(cfg.home)
	cfg.cwd = strings.TrimSpace(cfg.cwd)
	cfg.stateDir = strings.TrimSpace(cfg.stateDir)
	cfg.sockDir = strings.TrimSpace(cfg.sockDir)
	cfg.resume = strings.TrimSpace(cfg.resume)
	cfg.model = strings.TrimSpace(cfg.model)
	cfg.mode = strings.TrimSpace(cfg.mode)
	cfg.effort = strings.TrimSpace(cfg.effort)
	cfg.label = strings.TrimSpace(cfg.label)

	if cfg.agyBin == "" || !filepath.IsAbs(cfg.agyBin) || strings.ContainsAny(cfg.agyBin, "\x00\n") {
		writeErr(stdout, "invalid_args", "--agy-bin must be an absolute path")
		return 2
	}
	if cfg.cwd == "" || !filepath.IsAbs(cfg.cwd) || strings.ContainsAny(cfg.cwd, "\x00\n") {
		writeErr(stdout, "invalid_args", "--cwd must be an absolute path")
		return 2
	}
	if cfg.resume != "" && !isSafeACPSessionID(cfg.resume) {
		writeErr(stdout, "invalid_args", "invalid --resume session id")
		return 2
	}
	if cfg.home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			writeErr(stdout, "invalid_args", fmt.Sprintf("resolve home: %v", err))
			return 1
		}
		cfg.home = h
	}
	if !filepath.IsAbs(cfg.home) || strings.ContainsAny(cfg.home, "\x00\n") {
		writeErr(stdout, "invalid_args", "--home must be an absolute path")
		return 2
	}
	cfg.home = filepath.Clean(cfg.home)
	cfg.agyBin = filepath.Clean(cfg.agyBin)
	cfg.cwd = filepath.Clean(cfg.cwd)

	if cfg.stateDir == "" || cfg.sockDir == "" {
		layout, err := ResolveLayout(PathOptions{Home: cfg.home})
		if err != nil {
			writeErr(stdout, "layout_failed", err.Error())
			return 1
		}
		if cfg.stateDir == "" {
			cfg.stateDir = layout.StateDir
		}
		if cfg.sockDir == "" {
			cfg.sockDir = layout.SocketDir
		}
	}
	if !filepath.IsAbs(cfg.stateDir) || strings.ContainsAny(cfg.stateDir, "\x00\n") {
		writeErr(stdout, "invalid_args", "--state-dir must be an absolute path")
		return 2
	}
	if !filepath.IsAbs(cfg.sockDir) || strings.ContainsAny(cfg.sockDir, "\x00\n") {
		writeErr(stdout, "invalid_args", "--sock-dir must be an absolute path")
		return 2
	}
	cfg.stateDir = filepath.Clean(cfg.stateDir)
	cfg.sockDir = filepath.Clean(cfg.sockDir)

	if cfg.detach {
		return detachAgyACPWorker(cfg, stdout)
	}
	return runAgyACPWorker(cfg, build, stdout)
}

func isSafeACPSessionID(sid string) bool {
	if len(sid) == 0 || len(sid) > 128 {
		return false
	}
	for i := 0; i < len(sid); i++ {
		c := sid[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

func detachAgyACPWorker(cfg agyACPWorkerConfig, stdout io.Writer) int {
	exe, err := os.Executable()
	if err != nil {
		exe = "/proc/self/exe"
	}

	statusR, statusW, err := os.Pipe()
	if err != nil {
		writeErr(stdout, "pipe_failed", err.Error())
		return 1
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		_ = statusR.Close()
		_ = statusW.Close()
		writeErr(stdout, "devnull_failed", err.Error())
		return 1
	}

	argv := []string{
		exe, "agy-acp-worker",
		"--agy-bin", cfg.agyBin,
		"--home", cfg.home,
		"--cwd", cfg.cwd,
		"--state-dir", cfg.stateDir,
		"--sock-dir", cfg.sockDir,
		"--status-fd=3",
	}
	if cfg.resume != "" {
		argv = append(argv, "--resume", cfg.resume)
	}
	if cfg.model != "" {
		argv = append(argv, "--model", cfg.model)
	}
	if cfg.mode != "" {
		argv = append(argv, "--mode", cfg.mode)
	}
	if cfg.effort != "" {
		argv = append(argv, "--effort", cfg.effort)
	}
	if cfg.sandbox {
		argv = append(argv, "--sandbox")
	}
	if cfg.label != "" {
		argv = append(argv, "--label", cfg.label)
	}

	proc, err := startAgyACPProcess(exe, argv, &os.ProcAttr{
		Dir:   cfg.cwd,
		Files: []*os.File{devNull, devNull, devNull, statusW},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	_ = devNull.Close()
	_ = statusW.Close()
	if err != nil {
		_ = statusR.Close()
		writeErr(stdout, "spawn_failed", err.Error())
		return 1
	}

	type pipeResult struct {
		data []byte
		err  error
	}
	ch := make(chan pipeResult, 1)
	go func() {
		b, rerr := io.ReadAll(io.LimitReader(statusR, 64<<10))
		ch <- pipeResult{data: b, err: rerr}
	}()

	timer := time.NewTimer(acpDetachTimeout)
	defer timer.Stop()

	select {
	case res := <-ch:
		_ = statusR.Close()
		if res.err != nil {
			writeErr(stdout, "start_failed", fmt.Sprintf("read worker status: %v", res.err))
			return 1
		}
		text := strings.TrimSpace(string(res.data))
		if text == "" {
			_, _ = proc.Wait()
			writeErr(stdout, "start_failed", "worker exited before reporting status")
			return 1
		}
		_, _ = io.WriteString(stdout, text+"\n")
		if strings.Contains(text, "result=ok") {
			// Detach cleanly; child continues running in its own session.
			_ = proc.Release()
			return 0
		}
		_, _ = proc.Wait()
		return 1
	case <-timer.C:
		_ = statusR.Close()
		_ = syscall.Kill(-proc.Pid, syscall.SIGKILL)
		_, _ = proc.Wait()
		writeErr(stdout, "start_timeout", "agy acp worker did not become ready within 25s")
		return 1
	}
}

func runAgyACPWorker(cfg agyACPWorkerConfig, build proto.BuildInfo, stdout io.Writer) int {
	SetProcessName("corrald-acp")
	var statusFile *os.File
	if cfg.statusFD >= 0 {
		syscall.CloseOnExec(cfg.statusFD)
		statusFile = os.NewFile(uintptr(cfg.statusFD), "status-pipe")
	}

	reportErr := func(code, detail string) int {
		if statusFile != nil {
			writeErr(statusFile, code, detail)
			_ = statusFile.Close()
			statusFile = nil
		} else {
			writeErr(stdout, code, detail)
		}
		return 1
	}

	reportOK := func(sid, instanceID, sockPath string) {
		w := stdout
		if statusFile != nil {
			w = statusFile
		}
		fmt.Fprintf(w, "result=ok\n")
		fmt.Fprintf(w, "sid=%s\n", sid)
		fmt.Fprintf(w, "instance=%s\n", instanceID)
		fmt.Fprintf(w, "sock=%s\n", sockPath)
		if statusFile != nil {
			_ = statusFile.Close()
			statusFile = nil
		}
	}

	// Verify agy binary and cwd exist.
	binInfo, err := os.Stat(cfg.agyBin)
	if err != nil {
		return reportErr("agy_not_found", fmt.Sprintf("stat %s: %v", cfg.agyBin, err))
	}
	if binInfo.IsDir() || binInfo.Mode()&0o111 == 0 {
		return reportErr("agy_not_executable", fmt.Sprintf("%s is not executable", cfg.agyBin))
	}
	cwdInfo, err := os.Stat(cfg.cwd)
	if err != nil || !cwdInfo.IsDir() {
		return reportErr("invalid_cwd", fmt.Sprintf("cwd %s is not a readable directory", cfg.cwd))
	}

	uid := uint32(os.Geteuid())
	acpRoot := filepath.Join(cfg.stateDir, "acp")
	locksDir := filepath.Join(acpRoot, "locks")
	sessionsDir := filepath.Join(acpRoot, "sessions")
	for _, dir := range []string{cfg.stateDir, acpRoot, locksDir, sessionsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return reportErr("state_dir_failed", err.Error())
		}
		if err := EnsureSecureDir(dir, uid); err != nil {
			return reportErr("state_dir_failed", err.Error())
		}
	}

	sockDir := cfg.sockDir
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		return reportErr("sock_dir_failed", err.Error())
	}
	if err := EnsureSecureDir(sockDir, uid); err != nil {
		return reportErr("sock_dir_failed", err.Error())
	}

	instanceID := RandomHex(8) // 16 hex chars
	sockPath := filepath.Join(sockDir, "acp-"+instanceID+".sock")
	if len(sockPath) > acpWorkerSockNameMaxPath {
		// Fall back to a private per-user /tmp directory so SUN_LEN is always safe.
		sum := sha256.Sum256([]byte(cfg.stateDir + "\x00" + cfg.home))
		fallbackDir := filepath.Join("/tmp", fmt.Sprintf("corrald-%d-%s", uid, hex.EncodeToString(sum[:4])))
		if err := os.Mkdir(fallbackDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return reportErr("sock_dir_failed", err.Error())
		}
		if err := EnsureSecureDir(fallbackDir, uid); err != nil {
			return reportErr("sock_dir_failed", err.Error())
		}
		sockPath = filepath.Join(fallbackDir, "acp-"+instanceID+".sock")
	}

	// Lock checks BEFORE spawning agy acp when --resume is set.
	var sessionLock *os.File
	releaseSessionLock := func() {
		if sessionLock != nil {
			_ = sessionLock.Close()
			sessionLock = nil
		}
	}
	defer releaseSessionLock()

	if cfg.resume != "" {
		lockPath := filepath.Join(locksDir, cfg.resume+".lock")
		lk, lerr := acquirePersistentACPLock(lockPath, uid)
		if lerr != nil {
			if errors.Is(lerr, ErrLocked) {
				return reportErr("already_active", fmt.Sprintf("session %s is already active in another ACP worker", cfg.resume))
			}
			return reportErr("lock_failed", lerr.Error())
		}
		sessionLock = lk

		presenceLock := filepath.Join(cfg.home, ".gemini", "antigravity-cli", "presence", cfg.resume+".lock")
		free, perr := probeACPPresenceLockFree(presenceLock)
		if perr != nil {
			return reportErr("presence_check_failed", perr.Error())
		}
		if !free {
			return reportErr("presence_locked", fmt.Sprintf("session %s is currently locked by another agy process", cfg.resume))
		}
	}

	w, err := newAgyACPWorker(cfg, build, uid, instanceID, sockPath, sessionsDir, locksDir, sessionLock)
	if err != nil {
		return reportErr("spawn_failed", err.Error())
	}

	// Startup ACP handshake: initialize -> session/new or session/resume -> model/mode/effort.
	startCtx, startCancel := context.WithTimeout(context.Background(), acpInitTimeout)
	errCode, errDetail := w.startupHandshake(startCtx)
	startCancel()
	if errCode != "" {
		w.shutdownChild(false)
		return reportErr(errCode, errDetail)
	}

	// Acquire <state-dir>/acp/locks/<sid>.lock after session/new returns <sid>.
	if sessionLock == nil {
		lockPath := filepath.Join(locksDir, w.sid+".lock")
		lk, lerr := acquirePersistentACPLock(lockPath, uid)
		if lerr != nil {
			w.shutdownChild(false)
			if errors.Is(lerr, ErrLocked) {
				return reportErr("already_active", fmt.Sprintf("session %s lock already held", w.sid))
			}
			return reportErr("lock_failed", lerr.Error())
		}
		sessionLock = lk
		w.setSessionLock(lk)
	}

	if err := w.startSocketServer(); err != nil {
		w.shutdownChild(false)
		return reportErr("socket_listen_failed", err.Error())
	}

	if err := w.writeSessionRecord(); err != nil {
		w.closeSocketServer()
		w.shutdownChild(false)
		return reportErr("session_record_failed", err.Error())
	}

	reportOK(w.sid, w.instanceID, w.sockPath)

	// Serve until close RPC, child process exit, or termination signal.
	sigCtx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSig()

	w.serve(sigCtx)
	// Ensure sessionLock is released before returning.
	sessionLock = nil
	return 0
}

// acquirePersistentACPLock opens path (O_CREATE|O_RDWR|O_CLOEXEC|O_NOFOLLOW,
// mode 0600) and acquires LOCK_EX|LOCK_NB. The lock file is NEVER unlinked!
func acquirePersistentACPLock(path string, expectedUID uint32) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("lock path %s is not a regular file", path)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != expectedUID {
		_ = f.Close()
		return nil, fmt.Errorf("lock path %s is not owned by uid %d", path, expectedUID)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		break
	}
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("flock %s: %w", path, err)
	}
	return f, nil
}

// probeACPPresenceLockFree performs a non-holding lock probe on
// <home>/.gemini/antigravity-cli/presence/<sid>.lock: open -> flock(LOCK_EX|LOCK_NB)
// -> immediate flock(LOCK_UN) -> close. Returns (true, nil) if absent or unlocked,
// (false, nil) if currently held by another process.
func probeACPPresenceLockFree(path string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, err
	}
	defer f.Close()
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		break
	}
	if err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return false, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return true, nil
}

// boundedRing retains the last cap bytes written to it.
type boundedRing struct {
	mu  sync.Mutex
	cap int
	buf []byte
}

func newBoundedRing(capacity int) *boundedRing {
	return &boundedRing{cap: capacity}
}

func (r *boundedRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) >= r.cap {
		r.buf = append(r.buf[:0], p[len(p)-r.cap:]...)
		return len(p), nil
	}
	if len(r.buf)+len(p) > r.cap {
		excess := len(r.buf) + len(p) - r.cap
		r.buf = append(r.buf[excess:], p...)
	} else {
		r.buf = append(r.buf, p...)
	}
	return len(p), nil
}

func (r *boundedRing) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.buf)
}

type acpJSONRPCError struct {
	Code    int64           `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *acpJSONRPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, e.Message)
}

type acpJSONRPCEnvelope struct {
	JSONRPC string           `json:"jsonrpc,omitempty"`
	ID      json.RawMessage  `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *acpJSONRPCError `json:"error,omitempty"`
}

type acpCallOutcome struct {
	result json.RawMessage
	rpcErr *acpJSONRPCError
	err    error
}

type acpPendingReq struct {
	rawID   json.RawMessage
	kind    string // "permission" | "form"
	state   string // "pending" | "submitting" | "responded" | "cancelled"
	options map[string]struct{}
	info    proto.AgyACPPendingPermission
}

type acpPromptOpRecord struct {
	res       proto.AgyACPPromptResult
	createdAt time.Time
}

type acpSocketSubscriber struct {
	conn *net.UnixConn
	mu   sync.Mutex // serializes writes on this conn
	ch   chan proto.Event
	done chan struct{}
}

type agyACPWorker struct {
	cfg         agyACPWorkerConfig
	build       proto.BuildInfo
	uid         uint32
	instanceID  string
	sockPath    string
	sessionsDir string
	locksDir    string
	createdAtMs int64
	startTicks  string

	proc      *os.Process
	stdinW    *os.File
	stdoutR   *os.File
	stderrBuf *boundedRing

	stdinMu   sync.Mutex
	stdinDead bool

	waiterMu sync.Mutex
	nextID   atomic.Int64
	waiters  map[string]chan acpCallOutcome

	childDone    chan struct{}
	childExitErr error

	mu                sync.Mutex
	sid               string
	sessionLock       *os.File
	sessionRecordPath string
	title             string
	phase             string
	revision          uint64
	currentModelID    string
	availableModels   []proto.AgyACPModelOption
	currentModeID     string
	availableModes    []proto.AgyACPModeOption
	thoughtLevel      string
	thoughtLevels     []proto.AgyACPThoughtLevelOption
	authRequired      bool
	lastStopReason    string
	lastError         string
	lastTurnStartedMs int64
	lastTurnEndedMs   int64
	updatedAtMs       int64
	live              *proto.AgyACPLiveTurn
	activePrompts     int
	pendingReqs       map[string]*acpPendingReq
	resolvedReqs      map[string]string
	resolvedOrder     []string
	promptOps         map[string]acpPromptOpRecord
	promptOpOrder     []string
	closing           bool
	childShutdownOnce sync.Once
	recordCleanedOnce sync.Once
	stopServeCh       chan struct{}
	stopServeOnce     sync.Once

	ln *net.UnixListener

	subMu sync.Mutex
	subs  map[*acpSocketSubscriber]struct{}
	wg    sync.WaitGroup
}

func newAgyACPWorker(
	cfg agyACPWorkerConfig,
	build proto.BuildInfo,
	uid uint32,
	instanceID, sockPath, sessionsDir, locksDir string,
	sessionLock *os.File,
) (*agyACPWorker, error) {
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, err
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, err
	}

	argv := []string{cfg.agyBin, "acp"}
	if cfg.sandbox {
		argv = append(argv, "--sandbox")
	}

	proc, err := startAgyACPProcess(cfg.agyBin, argv, &os.ProcAttr{
		Dir:   cfg.cwd,
		Files: []*os.File{stdinR, stdoutW, stderrW},
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()
	if err != nil {
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stderrR.Close()
		return nil, err
	}

	nowMs := time.Now().UnixMilli()
	startTicks, _, _ := ProcStartTime(os.Getpid())

	w := &agyACPWorker{
		cfg:          cfg,
		build:        build,
		uid:          uid,
		instanceID:   instanceID,
		sockPath:     sockPath,
		sessionsDir:  sessionsDir,
		locksDir:     locksDir,
		createdAtMs:  nowMs,
		updatedAtMs:  nowMs,
		startTicks:   startTicks,
		proc:         proc,
		stdinW:       stdinW,
		stdoutR:      stdoutR,
		stderrBuf:    newBoundedRing(acpStderrRingBytes),
		waiters:      make(map[string]chan acpCallOutcome),
		childDone:    make(chan struct{}),
		phase:        proto.AgyACPPhaseIdle,
		sessionLock:  sessionLock,
		pendingReqs:  make(map[string]*acpPendingReq),
		resolvedReqs: make(map[string]string),
		promptOps:    make(map[string]acpPromptOpRecord),
		stopServeCh:  make(chan struct{}),
		subs:         make(map[*acpSocketSubscriber]struct{}),
	}

	go func() {
		_, _ = io.Copy(w.stderrBuf, stderrR)
		_ = stderrR.Close()
	}()
	go func() {
		_, waitErr := w.proc.Wait()
		w.childExitErr = waitErr
		close(w.childDone)
		w.failAllWaiters(errors.New("agy acp process exited"))
	}()
	go w.readACPLoop()

	return w, nil
}

func (w *agyACPWorker) setSessionLock(f *os.File) {
	w.mu.Lock()
	w.sessionLock = f
	w.mu.Unlock()
}

func (w *agyACPWorker) releaseSessionLock() {
	w.mu.Lock()
	f := w.sessionLock
	w.sessionLock = nil
	w.mu.Unlock()
	if f != nil {
		_ = f.Close()
	}
}

func (w *agyACPWorker) requestStopServe() {
	w.stopServeOnce.Do(func() {
		close(w.stopServeCh)
	})
}

func (w *agyACPWorker) writeACPMessage(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	w.stdinMu.Lock()
	defer w.stdinMu.Unlock()
	if w.stdinDead || w.stdinW == nil {
		return errors.New("agy acp stdin closed")
	}
	return writeAllBytes(w.stdinW, b)
}

func writeAllBytes(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func (w *agyACPWorker) closeStdin() {
	w.stdinMu.Lock()
	if !w.stdinDead && w.stdinW != nil {
		w.stdinDead = true
		_ = w.stdinW.Close()
	}
	w.stdinMu.Unlock()
}

func canonicalACPReqID(raw json.RawMessage) string {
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

func (w *agyACPWorker) callACP(ctx context.Context, method string, params any) (json.RawMessage, *acpJSONRPCError, error) {
	id := w.nextID.Add(1)
	idKey := "n:" + strconv.FormatInt(id, 10)
	ch := make(chan acpCallOutcome, 1)

	w.waiterMu.Lock()
	w.waiters[idKey] = ch
	w.waiterMu.Unlock()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	if err := w.writeACPMessage(req); err != nil {
		w.waiterMu.Lock()
		delete(w.waiters, idKey)
		w.waiterMu.Unlock()
		return nil, nil, err
	}

	select {
	case out := <-ch:
		return out.result, out.rpcErr, out.err
	case <-ctx.Done():
		w.waiterMu.Lock()
		delete(w.waiters, idKey)
		w.waiterMu.Unlock()
		return nil, nil, ctx.Err()
	case <-w.childDone:
		w.waiterMu.Lock()
		delete(w.waiters, idKey)
		w.waiterMu.Unlock()
		return nil, nil, errors.New("agy acp process exited")
	}
}

func (w *agyACPWorker) notifyACP(method string, params any) error {
	msg := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		msg["params"] = params
	}
	return w.writeACPMessage(msg)
}

func (w *agyACPWorker) failAllWaiters(err error) {
	w.waiterMu.Lock()
	waiters := w.waiters
	w.waiters = make(map[string]chan acpCallOutcome)
	w.waiterMu.Unlock()
	for _, ch := range waiters {
		select {
		case ch <- acpCallOutcome{err: err}:
		default:
		}
	}
}

// readBoundedLine reads one '\n'-delimited line up to maxBytes (not pre-allocating maxBytes).
func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 {
			if len(buf)+len(frag) > maxBytes {
				return nil, fmt.Errorf("acp line exceeds %d bytes", maxBytes)
			}
			buf = append(buf, frag...)
		}
		if err == nil {
			return bytes.TrimRight(buf, "\r\n"), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) && len(buf) > 0 {
			return bytes.TrimRight(buf, "\r\n"), nil
		}
		return nil, err
	}
}

func (w *agyACPWorker) readACPLoop() {
	defer func() {
		_ = w.stdoutR.Close()
		w.failAllWaiters(errors.New("agy acp stdout closed"))
	}()
	br := bufio.NewReaderSize(w.stdoutR, 64<<10)
	for {
		line, err := readBoundedLine(br, acpMaxLineBytes)
		if err != nil {
			return
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var env acpJSONRPCEnvelope
		if jerr := json.Unmarshal(line, &env); jerr != nil {
			continue
		}
		hasID := len(bytes.TrimSpace(env.ID)) > 0 && !bytes.Equal(bytes.TrimSpace(env.ID), []byte("null"))
		if hasID && env.Method == "" {
			// Response to our outgoing JSON-RPC request.
			key := canonicalACPReqID(env.ID)
			w.waiterMu.Lock()
			ch, ok := w.waiters[key]
			if ok {
				delete(w.waiters, key)
			}
			w.waiterMu.Unlock()
			if ok {
				ch <- acpCallOutcome{result: env.Result, rpcErr: env.Error}
			}
			continue
		}
		if hasID && env.Method != "" {
			w.handleACPServerRequest(env.ID, env.Method, env.Params)
			continue
		}
		if env.Method != "" {
			w.handleACPNotification(env.Method, env.Params)
		}
	}
}

func (w *agyACPWorker) startupHandshake(ctx context.Context) (errCode, errDetail string) {
	ver := w.build.Version
	if ver == "" {
		ver = "dev"
	}
	_, rpcErr, err := w.callACP(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientInfo": map[string]any{
			"name":    "corral",
			"version": ver,
		},
		"clientCapabilities": map[string]any{
			"auth":        map[string]any{"terminal": true},
			"elicitation": map[string]any{"form": map[string]any{}},
		},
	})
	if err != nil {
		return "initialize_failed", w.appendStderrDiag(err.Error())
	}
	if rpcErr != nil {
		if rpcErr.Code == -32000 {
			return "auth_required", rpcErr.Message
		}
		return "initialize_failed", rpcErr.Error()
	}

	var sessRes json.RawMessage
	if w.cfg.resume != "" {
		sessRes, rpcErr, err = w.callACP(ctx, "session/resume", map[string]any{
			"sessionId":  w.cfg.resume,
			"cwd":        w.cfg.cwd,
			"mcpServers": []any{},
		})
	} else {
		sessRes, rpcErr, err = w.callACP(ctx, "session/new", map[string]any{
			"cwd":        w.cfg.cwd,
			"mcpServers": []any{},
		})
	}
	if err != nil {
		return "session_start_failed", w.appendStderrDiag(err.Error())
	}
	if rpcErr != nil {
		switch rpcErr.Code {
		case -32000:
			return "auth_required", rpcErr.Message
		case -32002:
			return "session_not_found", rpcErr.Message
		default:
			return "session_start_failed", rpcErr.Error()
		}
	}

	sid := w.applySessionInitResult(sessRes)
	if sid == "" {
		sid = w.cfg.resume
	}
	if sid == "" || !isSafeACPSessionID(sid) {
		return "invalid_session_id", fmt.Sprintf("agy acp returned invalid sessionId %q", sid)
	}
	w.mu.Lock()
	w.sid = sid
	w.mu.Unlock()

	if w.cfg.model != "" {
		if res, rerr, cerr := w.callACP(ctx, "session/set_model", map[string]any{
			"sessionId": sid,
			"modelId":   w.cfg.model,
		}); cerr == nil && rerr == nil {
			w.applySetModelResult(w.cfg.model, res)
		}
	}
	if w.cfg.mode != "" {
		normMode := normalizeACPModeID(w.cfg.mode)
		if res, rerr, cerr := w.callACP(ctx, "session/set_mode", map[string]any{
			"sessionId": sid,
			"modeId":    normMode,
		}); cerr == nil && rerr == nil {
			w.applySetModeResult(normMode, res)
		}
	}
	if w.cfg.effort != "" {
		matched := w.matchThoughtLevelValue(w.cfg.effort)
		if res, rerr, cerr := w.callACP(ctx, "session/set_config_option", map[string]any{
			"sessionId": sid,
			"configId":  "thought_level",
			"value":     matched,
		}); cerr == nil && rerr == nil {
			w.applyConfigOptionResult(matched, res)
		}
	}
	return "", ""
}

func (w *agyACPWorker) appendStderrDiag(msg string) string {
	tail := strings.TrimSpace(w.stderrBuf.String())
	if tail == "" {
		return msg
	}
	if len(tail) > 512 {
		tail = tail[len(tail)-512:]
	}
	return msg + " (stderr: " + strings.ReplaceAll(tail, "\n", " | ") + ")"
}

func normalizeACPModeID(mode string) string {
	m := strings.TrimSpace(mode)
	switch strings.ToLower(m) {
	case "acceptedits", "accept-edits", "accept_edits":
		return "accept-edits"
	default:
		return m
	}
}

func (w *agyACPWorker) matchThoughtLevelValue(requested string) string {
	req := strings.TrimSpace(requested)
	if req == "" {
		return ""
	}
	w.mu.Lock()
	opts := append([]proto.AgyACPThoughtLevelOption(nil), w.thoughtLevels...)
	w.mu.Unlock()

	aliases := thoughtLevelAliases(req)
	for _, opt := range opts {
		for _, cand := range aliases {
			if strings.EqualFold(opt.Value, cand) || strings.EqualFold(opt.Name, cand) {
				return opt.Value
			}
		}
	}
	// Fallback when no options were advertised yet.
	return req
}

func thoughtLevelAliases(s string) []string {
	low := strings.ToLower(strings.TrimSpace(s))
	switch low {
	case "none", "off":
		return []string{s, "none", "None", "off"}
	case "low":
		return []string{s, "low", "Low"}
	case "medium", "med":
		return []string{s, "medium", "Medium"}
	case "high":
		return []string{s, "high", "High"}
	case "xhigh", "extra", "extra_high", "extra-high":
		return []string{s, "xhigh", "Extra", "extra", "extra_high"}
	case "max":
		return []string{s, "max", "Max"}
	default:
		return []string{s, low}
	}
}

func (w *agyACPWorker) applySessionInitResult(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj struct {
		SessionID string `json:"sessionId"`
		Models    *struct {
			CurrentModelID  string `json:"currentModelId"`
			AvailableModels []struct {
				ModelID     string `json:"modelId"`
				ID          string `json:"id"`
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"availableModels"`
		} `json:"models"`
		Modes *struct {
			CurrentModeID  string `json:"currentModeId"`
			AvailableModes []struct {
				ID          string `json:"id"`
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"availableModes"`
		} `json:"modes"`
		ConfigOptions []json.RawMessage `json:"configOptions"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if obj.Models != nil {
		if obj.Models.CurrentModelID != "" {
			w.currentModelID = obj.Models.CurrentModelID
		}
		if len(obj.Models.AvailableModels) > 0 {
			models := make([]proto.AgyACPModelOption, 0, len(obj.Models.AvailableModels))
			for _, m := range obj.Models.AvailableModels {
				id := m.ModelID
				if id == "" {
					id = m.ID
				}
				if id == "" {
					continue
				}
				models = append(models, proto.AgyACPModelOption{
					ModelID:     id,
					Name:        m.Name,
					Description: m.Description,
				})
			}
			w.availableModels = models
		}
	}
	if obj.Modes != nil {
		if obj.Modes.CurrentModeID != "" {
			w.currentModeID = obj.Modes.CurrentModeID
		}
		if len(obj.Modes.AvailableModes) > 0 {
			modes := make([]proto.AgyACPModeOption, 0, len(obj.Modes.AvailableModes))
			for _, m := range obj.Modes.AvailableModes {
				if m.ID == "" {
					continue
				}
				modes = append(modes, proto.AgyACPModeOption{
					ID:          m.ID,
					Name:        m.Name,
					Description: m.Description,
				})
			}
			w.availableModes = modes
		}
	}
	if len(obj.ConfigOptions) > 0 {
		w.parseConfigOptionsLocked(obj.ConfigOptions)
	}
	w.updatedAtMs = time.Now().UnixMilli()
	return strings.TrimSpace(obj.SessionID)
}

func (w *agyACPWorker) parseConfigOptionsLocked(items []json.RawMessage) {
	for _, item := range items {
		var opt struct {
			ID           string            `json:"id"`
			ConfigID     string            `json:"configId"`
			CurrentValue string            `json:"currentValue"`
			Value        string            `json:"value"`
			Options      []json.RawMessage `json:"options"`
		}
		if err := json.Unmarshal(item, &opt); err != nil {
			continue
		}
		cid := opt.ID
		if cid == "" {
			cid = opt.ConfigID
		}
		if cid != "thought_level" {
			continue
		}
		cur := opt.CurrentValue
		if cur == "" {
			cur = opt.Value
		}
		if cur != "" {
			w.thoughtLevel = cur
		}
		if len(opt.Options) > 0 {
			levels := make([]proto.AgyACPThoughtLevelOption, 0, len(opt.Options))
			for _, rawOpt := range opt.Options {
				var strVal string
				if err := json.Unmarshal(rawOpt, &strVal); err == nil && strVal != "" {
					levels = append(levels, proto.AgyACPThoughtLevelOption{Value: strVal, Name: strVal})
					continue
				}
				var objOpt struct {
					Value       string `json:"value"`
					ID          string `json:"id"`
					Name        string `json:"name"`
					Description string `json:"description"`
				}
				if err := json.Unmarshal(rawOpt, &objOpt); err == nil {
					v := objOpt.Value
					if v == "" {
						v = objOpt.ID
					}
					if v != "" {
						levels = append(levels, proto.AgyACPThoughtLevelOption{
							Value:       v,
							Name:        objOpt.Name,
							Description: objOpt.Description,
						})
					}
				}
			}
			if len(levels) > 0 {
				w.thoughtLevels = levels
			}
		}
	}
}

func (w *agyACPWorker) applySetModelResult(requested string, raw json.RawMessage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	cur := requested
	if len(raw) > 0 {
		var res struct {
			CurrentModelID string `json:"currentModelId"`
			ModelID        string `json:"modelId"`
		}
		if json.Unmarshal(raw, &res) == nil {
			if res.CurrentModelID != "" {
				cur = res.CurrentModelID
			} else if res.ModelID != "" {
				cur = res.ModelID
			}
		}
	}
	w.currentModelID = cur
	w.revision++
	w.updatedAtMs = time.Now().UnixMilli()
}

func (w *agyACPWorker) applySetModeResult(requested string, raw json.RawMessage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	cur := requested
	if len(raw) > 0 {
		var res struct {
			CurrentModeID string `json:"currentModeId"`
			ModeID        string `json:"modeId"`
		}
		if json.Unmarshal(raw, &res) == nil {
			if res.CurrentModeID != "" {
				cur = res.CurrentModeID
			} else if res.ModeID != "" {
				cur = res.ModeID
			}
		}
	}
	w.currentModeID = cur
	w.revision++
	w.updatedAtMs = time.Now().UnixMilli()
}

func (w *agyACPWorker) applyConfigOptionResult(requested string, raw json.RawMessage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(raw) > 0 {
		var res struct {
			ConfigOptions []json.RawMessage `json:"configOptions"`
			Value         string            `json:"value"`
			CurrentValue  string            `json:"currentValue"`
		}
		if json.Unmarshal(raw, &res) == nil {
			if len(res.ConfigOptions) > 0 {
				w.parseConfigOptionsLocked(res.ConfigOptions)
			} else if res.CurrentValue != "" {
				w.thoughtLevel = res.CurrentValue
			} else if res.Value != "" {
				w.thoughtLevel = res.Value
			} else {
				w.thoughtLevel = requested
			}
		} else {
			w.thoughtLevel = requested
		}
	} else {
		w.thoughtLevel = requested
	}
	w.revision++
	w.updatedAtMs = time.Now().UnixMilli()
}

func (w *agyACPWorker) handleACPNotification(method string, params json.RawMessage) {
	if method != "session/update" || len(params) == 0 {
		return
	}
	var outer struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if err := json.Unmarshal(params, &outer); err != nil {
		return
	}
	updRaw := outer.Update
	if len(bytes.TrimSpace(updRaw)) == 0 {
		updRaw = params
	}
	var hdr struct {
		SessionUpdate string `json:"sessionUpdate"`
		Type          string `json:"type"`
	}
	if err := json.Unmarshal(updRaw, &hdr); err != nil {
		return
	}
	kind := hdr.SessionUpdate
	if kind == "" {
		kind = hdr.Type
	}

	w.mu.Lock()
	changed := false
	switch kind {
	case "agent_message_chunk":
		txt := extractACPChunkText(updRaw)
		if txt != "" {
			w.ensureLiveLocked()
			w.live.Text = appendCappedUTF8(w.live.Text, txt, acpLiveTextCapBytes)
			changed = true
		}
	case "agent_thought_chunk":
		txt := extractACPChunkText(updRaw)
		if txt != "" {
			w.ensureLiveLocked()
			w.live.Thought = appendCappedUTF8(w.live.Thought, txt, acpLiveThoughtCapBytes)
			changed = true
		}
	case "tool_call", "tool_call_update":
		var tc struct {
			ToolCallID string            `json:"toolCallId"`
			Name       string            `json:"name"`
			Title      string            `json:"title"`
			Kind       string            `json:"kind"`
			Status     string            `json:"status"`
			Locations  []json.RawMessage `json:"locations"`
		}
		if json.Unmarshal(updRaw, &tc) == nil && tc.ToolCallID != "" {
			w.ensureLiveLocked()
			locs := parseACPLocations(tc.Locations)
			w.upsertLiveToolLocked(proto.AgyACPLiveTool{
				ToolCallID: tc.ToolCallID,
				Name:       truncateUTF8(tc.Name, 128),
				Title:      truncateUTF8(tc.Title, 512),
				Kind:       truncateUTF8(tc.Kind, 64),
				Status:     truncateUTF8(tc.Status, 64),
				Locations:  locs,
			}, kind == "tool_call")
			changed = true
		}
	case "session_info_update":
		var info struct {
			Title string `json:"title"`
		}
		if json.Unmarshal(updRaw, &info) == nil && strings.TrimSpace(info.Title) != "" {
			w.title = truncateUTF8(strings.TrimSpace(info.Title), 256)
			changed = true
		}
	case "current_mode_update":
		var mu struct {
			CurrentModeID string `json:"currentModeId"`
			ModeID        string `json:"modeId"`
		}
		if json.Unmarshal(updRaw, &mu) == nil {
			m := mu.CurrentModeID
			if m == "" {
				m = mu.ModeID
			}
			if m != "" {
				w.currentModeID = m
				changed = true
			}
		}
	case "config_option_update":
		var cu struct {
			ConfigOptions []json.RawMessage `json:"configOptions"`
			ConfigID      string            `json:"configId"`
			ID            string            `json:"id"`
			Value         string            `json:"value"`
			CurrentValue  string            `json:"currentValue"`
		}
		if json.Unmarshal(updRaw, &cu) == nil {
			if len(cu.ConfigOptions) > 0 {
				w.parseConfigOptionsLocked(cu.ConfigOptions)
				changed = true
			} else {
				cid := cu.ConfigID
				if cid == "" {
					cid = cu.ID
				}
				val := cu.CurrentValue
				if val == "" {
					val = cu.Value
				}
				if cid == "thought_level" && val != "" {
					w.thoughtLevel = val
					changed = true
				}
			}
		}
	case "usage_update":
		changed = true
	}

	var snap proto.AgyACPSessionSnap
	if changed {
		w.revision++
		w.updatedAtMs = time.Now().UnixMilli()
		if w.live != nil {
			w.live.Revision = w.revision
		}
		snap = w.snapshotLocked()
	}
	w.mu.Unlock()

	if changed {
		w.broadcastSnapshot(snap, false)
	}
}

func (w *agyACPWorker) ensureLiveLocked() {
	if w.live == nil {
		phase := w.phase
		if phase != proto.AgyACPPhaseDraining {
			phase = proto.AgyACPPhaseStreaming
		}
		w.live = &proto.AgyACPLiveTurn{
			WorkerInstanceID: w.instanceID,
			TurnID:           RandomHex(8),
			Revision:         w.revision,
			Phase:            phase,
		}
	}
}

func (w *agyACPWorker) upsertLiveToolLocked(tool proto.AgyACPLiveTool, isNew bool) {
	if w.live == nil {
		return
	}
	for i := range w.live.Tools {
		if w.live.Tools[i].ToolCallID == tool.ToolCallID {
			if tool.Name != "" {
				w.live.Tools[i].Name = tool.Name
			}
			if tool.Title != "" {
				w.live.Tools[i].Title = tool.Title
			}
			if tool.Kind != "" {
				w.live.Tools[i].Kind = tool.Kind
			}
			if tool.Status != "" {
				w.live.Tools[i].Status = tool.Status
			}
			if len(tool.Locations) > 0 {
				w.live.Tools[i].Locations = tool.Locations
			}
			return
		}
	}
	if tool.Name == "" {
		if tool.Title != "" {
			tool.Name = truncateUTF8(tool.Title, 128)
		} else if tool.Kind != "" {
			tool.Name = tool.Kind
		} else {
			tool.Name = "tool"
		}
	}
	if tool.Status == "" {
		if isNew {
			tool.Status = "in_progress"
		} else {
			tool.Status = "pending"
		}
	}
	if len(w.live.Tools) >= acpMaxLiveTools {
		w.live.Tools = append(w.live.Tools[1:], tool)
	} else {
		w.live.Tools = append(w.live.Tools, tool)
	}
}

func extractACPChunkText(raw json.RawMessage) string {
	var chunk struct {
		Content *struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Text  string `json:"text"`
		Delta string `json:"delta"`
	}
	if err := json.Unmarshal(raw, &chunk); err != nil {
		return ""
	}
	if chunk.Content != nil && chunk.Content.Text != "" {
		return chunk.Content.Text
	}
	if chunk.Text != "" {
		return chunk.Text
	}
	return chunk.Delta
}

func parseACPLocations(raws []json.RawMessage) []string {
	if len(raws) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(raws), 16))
	for _, r := range raws {
		if len(out) >= 16 {
			break
		}
		var s string
		if json.Unmarshal(r, &s) == nil && strings.TrimSpace(s) != "" {
			out = append(out, truncateUTF8(strings.TrimSpace(s), 512))
			continue
		}
		var obj struct {
			Path string `json:"path"`
			Line int    `json:"line"`
		}
		if json.Unmarshal(r, &obj) == nil && strings.TrimSpace(obj.Path) != "" {
			loc := strings.TrimSpace(obj.Path)
			if obj.Line > 0 {
				loc = fmt.Sprintf("%s:%d", loc, obj.Line)
			}
			out = append(out, truncateUTF8(loc, 512))
		}
	}
	return out
}

func appendCappedUTF8(base, add string, maxBytes int) string {
	if add == "" {
		return base
	}
	combined := base + add
	if len(combined) <= maxBytes {
		return combined
	}
	// Keep the most recent maxBytes, trimmed to a valid UTF-8 boundary.
	tail := combined[len(combined)-maxBytes:]
	for len(tail) > 0 && !utf8.ValidString(tail[:min(len(tail), 4)]) {
		_, size := utf8.DecodeRuneInString(tail)
		if size <= 0 {
			tail = tail[1:]
		} else {
			tail = tail[size:]
		}
	}
	return tail
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func (w *agyACPWorker) handleACPServerRequest(rawID json.RawMessage, method string, params json.RawMessage) {
	switch method {
	case "session/request_permission":
		w.handlePermissionRequest(rawID, params)
	case "elicitation/create":
		w.handleElicitationRequest(rawID, params)
	default:
		_ = w.writeACPMessage(map[string]any{
			"jsonrpc": "2.0",
			"id":      rawID,
			"error": map[string]any{
				"code":    -32601,
				"message": fmt.Sprintf("unsupported client method %q", method),
			},
		})
	}
}

func (w *agyACPWorker) handlePermissionRequest(rawID json.RawMessage, params json.RawMessage) {
	var p struct {
		SessionID string `json:"sessionId"`
		ToolCall  struct {
			ToolCallID string            `json:"toolCallId"`
			Name       string            `json:"name"`
			Title      string            `json:"title"`
			Kind       string            `json:"kind"`
			Args       json.RawMessage   `json:"args"`
			RawInput   json.RawMessage   `json:"rawInput"`
			Locations  []json.RawMessage `json:"locations"`
			Content    []json.RawMessage `json:"content"`
			Meta       json.RawMessage   `json:"_meta"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			Name     string `json:"name"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		_ = w.writeACPMessage(map[string]any{
			"jsonrpc": "2.0",
			"id":      rawID,
			"error":   map[string]any{"code": -32602, "message": "invalid permission params"},
		})
		return
	}

	canonID := canonicalACPReqID(rawID)
	sum := sha256.Sum256([]byte(w.instanceID + ":" + canonID + ":" + p.ToolCall.ToolCallID))
	reqID := "acpperm-" + hex.EncodeToString(sum[:12])

	optList := make([]proto.AgyACPPermissionOption, 0, len(p.Options))
	optSet := make(map[string]struct{}, len(p.Options))
	for _, o := range p.Options {
		oid := strings.TrimSpace(o.OptionID)
		if oid == "" {
			continue
		}
		if _, dup := optSet[oid]; dup {
			continue
		}
		optSet[oid] = struct{}{}
		optList = append(optList, proto.AgyACPPermissionOption{
			OptionID: oid,
			Name:     o.Name,
			Kind:     o.Kind,
		})
	}

	rawInput := bytes.TrimSpace(p.ToolCall.RawInput)
	if len(rawInput) == 0 || bytes.Equal(rawInput, []byte("null")) {
		rawInput = bytes.TrimSpace(p.ToolCall.Args)
	}
	locs := parseACPLocations(p.ToolCall.Locations)
	toolInput := buildACPPermissionToolInput(
		p.ToolCall.ToolCallID,
		p.ToolCall.Name,
		p.ToolCall.Title,
		p.ToolCall.Kind,
		w.cfg.cwd,
		rawInput,
		locs,
		p.ToolCall.Content,
		p.ToolCall.Meta,
	)

	toolName := sanitizeACPToolName(p.ToolCall.Name, p.ToolCall.Kind, "acp.permission")
	nowMs := time.Now().UnixMilli()
	rawIDCopy := append(json.RawMessage(nil), rawID...)

	entry := &acpPendingReq{
		rawID:   rawIDCopy,
		kind:    proto.PermissionKindPermission,
		state:   "pending",
		options: optSet,
		info: proto.AgyACPPendingPermission{
			RequestID:             reqID,
			Kind:                  proto.PermissionKindPermission,
			ToolCallID:            p.ToolCall.ToolCallID,
			ToolName:              toolName,
			ToolInput:             toolInput,
			PermissionSuggestions: optList,
			CreatedAtMs:           nowMs,
		},
	}

	w.mu.Lock()
	w.pendingReqs[reqID] = entry
	w.revision++
	w.updatedAtMs = nowMs
	snap := w.snapshotLocked()
	w.mu.Unlock()

	w.broadcastSnapshot(snap, false)
}

func (w *agyACPWorker) handleElicitationRequest(rawID json.RawMessage, params json.RawMessage) {
	var p struct {
		ElicitationID   string          `json:"elicitationId"`
		Message         string          `json:"message"`
		ToolCallID      string          `json:"toolCallId"`
		Mode            string          `json:"mode"`
		RequestedSchema json.RawMessage `json:"requestedSchema"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		_ = w.writeACPMessage(map[string]any{
			"jsonrpc": "2.0",
			"id":      rawID,
			"error":   map[string]any{"code": -32602, "message": "invalid elicitation params"},
		})
		return
	}

	canonID := canonicalACPReqID(rawID)
	sum := sha256.Sum256([]byte(w.instanceID + ":" + canonID))
	reqID := "acpelicit-" + hex.EncodeToString(sum[:12])

	schemaRaw := bytes.TrimSpace(p.RequestedSchema)
	if len(schemaRaw) == 0 || !json.Valid(schemaRaw) {
		schemaRaw = json.RawMessage(`{}`)
	}

	payload := map[string]any{
		"requested_schema": json.RawMessage(schemaRaw),
	}
	if p.ElicitationID != "" {
		payload["elicitation_id"] = p.ElicitationID
	}
	if p.ToolCallID != "" {
		payload["tool_call_id"] = p.ToolCallID
	}
	if p.Message != "" {
		payload["message"] = p.Message
	}
	if p.Mode != "" {
		payload["mode"] = p.Mode
	}
	toolInput, err := json.Marshal(payload)
	if err != nil || len(toolInput) > acpMaxToolInputBytes {
		toolInput, _ = json.Marshal(map[string]any{
			"elicitation_id": p.ElicitationID,
			"tool_call_id":   p.ToolCallID,
			"message":        truncateUTF8(p.Message, 2048),
			"truncated":      true,
		})
	}

	nowMs := time.Now().UnixMilli()
	rawIDCopy := append(json.RawMessage(nil), rawID...)
	entry := &acpPendingReq{
		rawID: rawIDCopy,
		kind:  proto.PermissionKindForm,
		state: "pending",
		info: proto.AgyACPPendingPermission{
			RequestID:   reqID,
			Kind:        proto.PermissionKindForm,
			ToolCallID:  p.ToolCallID,
			ToolName:    "acp.form",
			ToolInput:   toolInput,
			CreatedAtMs: nowMs,
		},
	}

	w.mu.Lock()
	w.pendingReqs[reqID] = entry
	w.revision++
	w.updatedAtMs = nowMs
	snap := w.snapshotLocked()
	w.mu.Unlock()

	w.broadcastSnapshot(snap, false)
}

func sanitizeACPToolName(name, kind, fallback string) string {
	for _, cand := range []string{strings.TrimSpace(name), strings.TrimSpace(kind)} {
		if proto.ValidPermissionToolName(cand) {
			return cand
		}
	}
	return fallback
}

func buildACPPermissionToolInput(
	toolCallID, name, title, kind, defaultCWD string,
	rawInput json.RawMessage,
	locations []string,
	content []json.RawMessage,
	meta json.RawMessage,
) json.RawMessage {
	obj := make(map[string]any)
	if toolCallID != "" {
		obj["tool_call_id"] = toolCallID
	}
	if name != "" {
		obj["name"] = name
	}
	if title != "" {
		obj["title"] = truncateUTF8(title, 1024)
	}
	if kind != "" {
		obj["kind"] = kind
	}
	if len(locations) > 0 {
		obj["locations"] = locations
	}

	// Extract common fields losslessly using json.Decoder.UseNumber() so >53-bit ints are preserved.
	var parsedMap map[string]any
	if len(rawInput) > 0 && rawInput[0] == '{' {
		dec := json.NewDecoder(bytes.NewReader(rawInput))
		dec.UseNumber()
		if err := dec.Decode(&parsedMap); err == nil && parsedMap != nil {
			if cmd := firstStringField(parsedMap, "command", "CommandLine", "cmd"); cmd != "" {
				obj["command"] = truncateUTF8(cmd, 8192)
			}
			if fp := firstStringField(parsedMap, "file_path", "path", "TargetFile", "AbsolutePath"); fp != "" {
				obj["file_path"] = truncateUTF8(fp, 2048)
			}
			if cwd := firstStringField(parsedMap, "cwd", "Cwd", "workdir"); cwd != "" {
				obj["cwd"] = truncateUTF8(cwd, 2048)
			}
			if sb, ok := parsedMap["BypassSandbox"].(bool); ok && sb {
				obj["sandbox_bypass"] = true
			} else if sb, ok := parsedMap["sandbox_bypass"].(bool); ok && sb {
				obj["sandbox_bypass"] = true
			}
		}
	}
	if _, hasFP := obj["file_path"]; !hasFP && len(locations) > 0 {
		obj["file_path"] = locations[0]
	}
	if _, hasCWD := obj["cwd"]; !hasCWD && defaultCWD != "" {
		obj["cwd"] = defaultCWD
	}

	if diff := extractACPDiff(content); diff != "" {
		if len(diff) > 32<<10 {
			obj["diff"] = truncateUTF8(diff, 32<<10)
			obj["truncated"] = true
		} else {
			obj["diff"] = diff
		}
	}

	if len(meta) > 0 && json.Valid(meta) {
		var metaMap map[string]any
		dec := json.NewDecoder(bytes.NewReader(meta))
		dec.UseNumber()
		if dec.Decode(&metaMap) == nil && metaMap != nil {
			if ar, ok := metaMap["auto_review"]; ok {
				obj["auto_review"] = ar
			} else if ar, ok := metaMap["autoReview"]; ok {
				obj["auto_review"] = ar
			}
			if sb, ok := metaMap["sandbox_bypass"].(bool); ok && sb {
				obj["sandbox_bypass"] = true
			} else if sb, ok := metaMap["sandboxBypass"].(bool); ok && sb {
				obj["sandbox_bypass"] = true
			}
		}
	}

	if len(rawInput) > 0 && json.Valid(rawInput) {
		if len(rawInput) <= 128<<10 {
			obj["raw_input"] = json.RawMessage(rawInput)
		} else {
			obj["truncated"] = true
		}
	}

	b, err := json.Marshal(obj)
	if err == nil && len(b) <= acpMaxToolInputBytes {
		return b
	}
	// Trim raw_input / diff if total exceeded cap.
	delete(obj, "raw_input")
	delete(obj, "diff")
	obj["truncated"] = true
	b, err = json.Marshal(obj)
	if err != nil {
		return json.RawMessage(`{"truncated":true}`)
	}
	return b
}

func firstStringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

func extractACPDiff(content []json.RawMessage) string {
	var parts []string
	for _, item := range content {
		var c struct {
			Type    string `json:"type"`
			Diff    string `json:"diff"`
			Path    string `json:"path"`
			OldText string `json:"oldText"`
			NewText string `json:"newText"`
		}
		if json.Unmarshal(item, &c) != nil {
			continue
		}
		if c.Diff != "" {
			parts = append(parts, c.Diff)
		} else if c.Type == "diff" && (c.OldText != "" || c.NewText != "") {
			hdr := c.Path
			if hdr != "" {
				parts = append(parts, fmt.Sprintf("--- %s\n+++ %s\n-%s\n+%s", hdr, hdr, c.OldText, c.NewText))
			} else {
				parts = append(parts, fmt.Sprintf("-%s\n+%s", c.OldText, c.NewText))
			}
		}
	}
	return strings.Join(parts, "\n")
}

func (w *agyACPWorker) snapshotLocked() proto.AgyACPSessionSnap {
	sb := proto.AgyACPSandboxDisabled
	if w.cfg.sandbox {
		sb = proto.AgyACPSandboxEnabled
	}
	snap := proto.AgyACPSessionSnap{
		SID:               w.sid,
		WorkerInstanceID:  w.instanceID,
		PID:               os.Getpid(),
		StartTicks:        w.startTicks,
		CWD:               w.cfg.cwd,
		Label:             w.cfg.label,
		Title:             w.title,
		Sandbox:           sb,
		Phase:             w.phase,
		Revision:          w.revision,
		CurrentModelID:    w.currentModelID,
		AvailableModels:   append([]proto.AgyACPModelOption(nil), w.availableModels...),
		CurrentModeID:     w.currentModeID,
		AvailableModes:    append([]proto.AgyACPModeOption(nil), w.availableModes...),
		ThoughtLevel:      w.thoughtLevel,
		ThoughtLevels:     append([]proto.AgyACPThoughtLevelOption(nil), w.thoughtLevels...),
		AuthRequired:      w.authRequired,
		LastStopReason:    w.lastStopReason,
		LastError:         w.lastError,
		LastTurnStartedMs: w.lastTurnStartedMs,
		LastTurnEndedMs:   w.lastTurnEndedMs,
		CreatedAtMs:       w.createdAtMs,
		UpdatedAtMs:       w.updatedAtMs,
	}
	if w.live != nil && (w.phase == proto.AgyACPPhaseStreaming || w.phase == proto.AgyACPPhaseDraining) {
		liveCopy := *w.live
		if len(w.live.Tools) > 0 {
			liveCopy.Tools = make([]proto.AgyACPLiveTool, len(w.live.Tools))
			for i, t := range w.live.Tools {
				tc := t
				if len(t.Locations) > 0 {
					tc.Locations = append([]string(nil), t.Locations...)
				}
				liveCopy.Tools[i] = tc
			}
		}
		snap.Live = &liveCopy
	}
	if len(w.pendingReqs) > 0 {
		list := make([]proto.AgyACPPendingPermission, 0, len(w.pendingReqs))
		for _, req := range w.pendingReqs {
			if req.state == "pending" || req.state == "submitting" {
				cp := req.info
				if len(req.info.ToolInput) > 0 {
					cp.ToolInput = append(json.RawMessage(nil), req.info.ToolInput...)
				}
				if len(req.info.PermissionSuggestions) > 0 {
					cp.PermissionSuggestions = append([]proto.AgyACPPermissionOption(nil), req.info.PermissionSuggestions...)
				}
				list = append(list, cp)
			}
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].CreatedAtMs != list[j].CreatedAtMs {
				return list[i].CreatedAtMs < list[j].CreatedAtMs
			}
			return list[i].RequestID < list[j].RequestID
		})
		snap.PendingPermissions = list
	}
	return snap
}

func (w *agyACPWorker) snapshot() proto.AgyACPSessionSnap {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.snapshotLocked()
}

func (w *agyACPWorker) broadcastSnapshot(snap proto.AgyACPSessionSnap, removed bool) {
	evPayload := proto.AgyACPUpdatedEvent{
		SID:              snap.SID,
		WorkerInstanceID: snap.WorkerInstanceID,
		Removed:          removed,
	}
	if !removed {
		cp := snap
		evPayload.Session = &cp
	}
	data, err := json.Marshal(evPayload)
	if err != nil {
		return
	}
	ev := proto.Event{
		Event: proto.EventAgyACPUpdated,
		Seq:   snap.Revision,
		Data:  data,
	}

	w.subMu.Lock()
	subs := make([]*acpSocketSubscriber, 0, len(w.subs))
	for sub := range w.subs {
		subs = append(subs, sub)
	}
	w.subMu.Unlock()

	for _, sub := range subs {
		select {
		case sub.ch <- ev:
		default:
			// Drop oldest event and enqueue latest snapshot so slow readers always see latest state.
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- ev:
			default:
			}
		}
	}
}

func (w *agyACPWorker) writeSessionRecord() error {
	rec := proto.AgyACPWorkerRecord{
		SID:              w.sid,
		WorkerInstanceID: w.instanceID,
		PID:              os.Getpid(),
		StartTicks:       w.startTicks,
		CWD:              w.cfg.cwd,
		SockPath:         w.sockPath,
		Sandbox:          w.cfg.sandbox,
		Label:            w.cfg.label,
		CreatedAtMs:      w.createdAtMs,
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	recPath := filepath.Join(w.sessionsDir, w.sid+".json")
	if err := WriteFileAtomic(recPath, b, 0o600); err != nil {
		return err
	}
	w.mu.Lock()
	w.sessionRecordPath = recPath
	w.mu.Unlock()
	return nil
}

func (w *agyACPWorker) removeSessionRecordIfOwned() {
	w.recordCleanedOnce.Do(func() {
		w.mu.Lock()
		recPath := w.sessionRecordPath
		w.mu.Unlock()
		if recPath == "" {
			return
		}
		// Only remove if it still points to our worker_instance_id.
		if raw, err := os.ReadFile(recPath); err == nil {
			var rec proto.AgyACPWorkerRecord
			if json.Unmarshal(raw, &rec) == nil && rec.WorkerInstanceID != "" && rec.WorkerInstanceID != w.instanceID {
				return
			}
		}
		_ = os.Remove(recPath)
	})
}

func (w *agyACPWorker) startSocketServer() error {
	_ = os.Remove(w.sockPath)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: w.sockPath, Net: "unix"})
	if err != nil {
		return err
	}
	ln.SetUnlinkOnClose(false)
	if err := os.Chmod(w.sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(w.sockPath)
		return err
	}
	w.ln = ln
	return nil
}

func (w *agyACPWorker) closeSocketServer() {
	if w.ln != nil {
		_ = w.ln.Close()
	}
	_ = removeOwnedSocket(w.sockPath)
}

func (w *agyACPWorker) serve(ctx context.Context) {
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		for {
			rawConn, err := w.ln.AcceptUnix()
			if err != nil {
				return
			}
			if _, _, credErr := CheckPeerCred(rawConn, w.uid); credErr != nil {
				_ = rawConn.Close()
				continue
			}
			w.wg.Add(1)
			go w.handleWorkerConn(rawConn)
		}
	}()

	select {
	case <-ctx.Done():
		w.shutdownChild(false)
		w.removeSessionRecordIfOwned()
		w.releaseSessionLock()
	case <-w.stopServeCh:
		// Close RPC already shut down child and wrote/flushed its {"ok": true}
		// response frame; remove session record & release lock AFTER the response
		// is sent so AgyACPBridge's 1s reconcile cannot prune the worker conn mid-RPC.
		w.removeSessionRecordIfOwned()
		w.releaseSessionLock()
	case <-w.childDone:
		w.mu.Lock()
		closedByRPC := w.closing
		if !closedByRPC {
			w.phase = proto.AgyACPPhaseClosed
			for id, req := range w.pendingReqs {
				req.state = "cancelled"
				w.recordResolvedLocked(id, "closed")
			}
			w.pendingReqs = make(map[string]*acpPendingReq)
			w.revision++
		}
		snap := w.snapshotLocked()
		w.mu.Unlock()
		if closedByRPC {
			// Child exited as part of handleCloseRPC: wait until handleWorkerConn
			// has written & flushed the {"ok": true} RPC response before tearing down
			// the Unix listener, subscriber connections, and session record (P1-2 / R2-#2).
			flushTimer := time.NewTimer(2 * time.Second)
			select {
			case <-w.stopServeCh:
				flushTimer.Stop()
			case <-flushTimer.C:
			}
			w.removeSessionRecordIfOwned()
			w.releaseSessionLock()
		} else {
			// Child exited unexpectedly: broadcast removal and clean up state.
			w.broadcastSnapshot(snap, true)
			w.removeSessionRecordIfOwned()
			w.releaseSessionLock()
		}
	}

	w.closeSocketServer()
	w.closeAllSubscribers()
	w.wg.Wait()
}

func (w *agyACPWorker) closeAllSubscribers() {
	w.subMu.Lock()
	subs := make([]*acpSocketSubscriber, 0, len(w.subs))
	for s := range w.subs {
		subs = append(subs, s)
	}
	w.subMu.Unlock()
	for _, s := range subs {
		_ = s.conn.Close()
	}
}

func (w *agyACPWorker) handleWorkerConn(conn *net.UnixConn) {
	defer w.wg.Done()
	defer conn.Close()

	sub := &acpSocketSubscriber{
		conn: conn,
		ch:   make(chan proto.Event, acpSubscriberQueueSize),
		done: make(chan struct{}),
	}
	defer func() {
		close(sub.done)
		w.subMu.Lock()
		delete(w.subs, sub)
		w.subMu.Unlock()
	}()

	var writerStarted atomic.Bool
	startWriter := func() {
		if !writerStarted.CompareAndSwap(false, true) {
			return
		}
		w.subMu.Lock()
		w.subs[sub] = struct{}{}
		w.subMu.Unlock()
		w.wg.Add(1)
		go func() {
			defer w.wg.Done()
			for {
				select {
				case <-sub.done:
					return
				case ev := <-sub.ch:
					sub.mu.Lock()
					err := proto.WriteJSON(conn, ev)
					sub.mu.Unlock()
					if err != nil {
						_ = conn.Close()
						return
					}
				}
			}
		}()
	}

	for {
		var req proto.Request
		if err := proto.ReadJSON(conn, &req); err != nil {
			return
		}
		if req.Method == proto.AgyACPWorkerMethodSubscribe {
			w.mu.Lock()
			isClosed := w.closing || w.phase == proto.AgyACPPhaseClosed
			snap := w.snapshotLocked()
			w.mu.Unlock()
			if isClosed {
				sub.mu.Lock()
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Error: &proto.RPCError{Code: proto.ErrShuttingDown, Message: "worker is closing"}})
				sub.mu.Unlock()
				return
			}
			startWriter()
			raw, _ := json.Marshal(snap)
			sub.mu.Lock()
			werr := proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: raw})
			sub.mu.Unlock()
			if werr != nil {
				return
			}
			continue
		}
		r := req
		w.wg.Add(1)
		go func() {
			defer w.wg.Done()
			res, rpcErr := w.dispatchWorkerRPC(r.Method, r.Params)
			resp := proto.Response{ID: r.ID, Error: rpcErr}
			if rpcErr == nil {
				if res == nil {
					resp.Result = json.RawMessage(`{}`)
				} else if raw, err := json.Marshal(res); err == nil {
					resp.Result = raw
				} else {
					resp.Error = &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
				}
			}
			sub.mu.Lock()
			werr := proto.WriteJSON(conn, resp)
			sub.mu.Unlock()
			if werr != nil {
				_ = conn.Close()
				return
			}
			if r.Method == proto.AgyACPWorkerMethodClose && rpcErr == nil {
				_ = conn.CloseWrite()
				w.requestStopServe()
			}
		}()
	}
}

func (w *agyACPWorker) dispatchWorkerRPC(method string, params json.RawMessage) (any, *proto.RPCError) {
	switch method {
	case proto.AgyACPWorkerMethodSubscribe, proto.AgyACPWorkerMethodGet:
		return w.snapshot(), nil
	case proto.AgyACPWorkerMethodPrompt:
		var p proto.AgyACPPromptParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
		return w.handlePromptRPC(p)
	case proto.AgyACPWorkerMethodCancel:
		var p proto.AgyACPCancelParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
			}
		}
		return w.handleCancelRPC(p)
	case proto.AgyACPWorkerMethodSetModel:
		var p proto.AgyACPSetModelParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
		return w.handleSetModelRPC(p)
	case proto.AgyACPWorkerMethodSetMode:
		var p proto.AgyACPSetModeParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
		return w.handleSetModeRPC(p)
	case proto.AgyACPWorkerMethodSetEffort:
		var p proto.AgyACPSetEffortParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
		return w.handleSetEffortRPC(p)
	case proto.AgyACPWorkerMethodRetryAuth:
		return w.handleRetryAuthRPC()
	case proto.AgyACPWorkerMethodDecidePermission:
		var p proto.AgyACPWorkerDecideParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
		return w.handleDecidePermissionRPC(p)
	case proto.AgyACPWorkerMethodClose:
		var p proto.AgyACPCloseParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
			}
		}
		return w.handleCloseRPC(p)
	default:
		return nil, &proto.RPCError{Code: proto.ErrMethodNotFound, Message: fmt.Sprintf("unknown worker method %q", method)}
	}
}

func (w *agyACPWorker) checkExpectedInstance(expected string) *proto.RPCError {
	if expected != "" && expected != w.instanceID {
		return &proto.RPCError{Code: proto.ErrNotFound, Message: "worker instance mismatch"}
	}
	return nil
}

func readACPImageFile(imgPath string) (string, int64, *proto.RPCError) {
	if imgPath == "" || !filepath.IsAbs(imgPath) || strings.ContainsAny(imgPath, "\x00\r\n") {
		return "", 0, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "invalid image_path"}
	}
	clean := filepath.Clean(imgPath)
	f, err := os.OpenFile(clean, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", 0, &proto.RPCError{Code: proto.ErrInvalidParams, Message: fmt.Sprintf("cannot open image_path: %v", err)}
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", 0, &proto.RPCError{Code: proto.ErrInvalidParams, Message: fmt.Sprintf("cannot stat image_path: %v", err)}
	}
	if !fi.Mode().IsRegular() {
		return "", 0, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "image_path is not a regular file"}
	}
	if fi.Size() <= 0 {
		return "", 0, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "image file is empty"}
	}
	if fi.Size() > acpMaxImageFileBytes {
		return "", 0, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "image_too_large: image exceeds 20 MiB limit"}
	}
	data, err := io.ReadAll(io.LimitReader(f, acpMaxImageFileBytes+1))
	if err != nil {
		return "", 0, &proto.RPCError{Code: proto.ErrInvalidParams, Message: fmt.Sprintf("cannot read image_path: %v", err)}
	}
	if int64(len(data)) > acpMaxImageFileBytes {
		return "", 0, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "image_too_large: image exceeds 20 MiB limit"}
	}
	return base64.StdEncoding.EncodeToString(data), int64(len(data)), nil
}

func (w *agyACPWorker) handlePromptRPC(p proto.AgyACPPromptParams) (*proto.AgyACPPromptResult, *proto.RPCError) {
	if rpcErr := w.checkExpectedInstance(p.ExpectedInstance); rpcErr != nil {
		return nil, rpcErr
	}
	if len(p.PromptBlocks) == 0 {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "prompt_blocks must not be empty"}
	}
	acpBlocks := make([]map[string]any, 0, len(p.PromptBlocks))
	var totalMediaBytes int64
	for _, blk := range p.PromptBlocks {
		switch blk.Type {
		case "text":
			acpBlocks = append(acpBlocks, map[string]any{
				"type": "text",
				"text": blk.Text,
			})
		case "image":
			if blk.MimeType == "" {
				return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "image block requires mime_type"}
			}
			b64 := blk.Data
			var decodedLen int64
			if blk.ImagePath != "" {
				var rerr *proto.RPCError
				b64, decodedLen, rerr = readACPImageFile(blk.ImagePath)
				if rerr != nil {
					return nil, rerr
				}
			} else if b64 != "" {
				decodedLen = int64(base64.StdEncoding.DecodedLen(len(b64)))
				if decodedLen > acpMaxImageFileBytes {
					return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "image_too_large: inline image exceeds 20 MiB limit"}
				}
			} else {
				return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "image block requires image_path or data"}
			}
			totalMediaBytes += decodedLen
			if totalMediaBytes > acpMaxPromptMediaBytes {
				return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "image_too_large: total prompt media exceeds 30 MiB limit"}
			}
			acpBlocks = append(acpBlocks, map[string]any{
				"type":     "image",
				"data":     b64,
				"mimeType": blk.MimeType,
			})
		default:
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: fmt.Sprintf("unsupported prompt block type %q", blk.Type)}
		}
	}

	now := time.Now()
	nowMs := now.UnixMilli()
	opID := strings.TrimSpace(p.OperationID)

	w.mu.Lock()
	if w.closing || w.phase == proto.AgyACPPhaseClosed {
		w.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrShuttingDown, Message: "worker is closing"}
	}
	w.prunePromptOpsLocked(now)
	if opID != "" {
		if prev, ok := w.promptOps[opID]; ok {
			res := prev.res
			w.mu.Unlock()
			return &res, nil
		}
	}

	steered := w.activePrompts > 0 || w.phase == proto.AgyACPPhaseStreaming
	var turnID string
	if steered && w.live != nil && w.live.TurnID != "" {
		turnID = w.live.TurnID
	} else {
		turnID = RandomHex(8)
		w.lastTurnStartedMs = nowMs
		w.lastError = ""
		w.lastStopReason = ""
		w.live = &proto.AgyACPLiveTurn{
			WorkerInstanceID: w.instanceID,
			TurnID:           turnID,
			Revision:         w.revision + 1,
			Phase:            proto.AgyACPPhaseStreaming,
		}
	}
	w.phase = proto.AgyACPPhaseStreaming
	w.authRequired = false
	w.lastError = ""
	w.activePrompts++
	w.revision++
	w.updatedAtMs = nowMs
	if w.live != nil {
		w.live.Revision = w.revision
		w.live.Phase = proto.AgyACPPhaseStreaming
	}
	res := proto.AgyACPPromptResult{
		OK:      true,
		TurnID:  turnID,
		Steered: steered,
	}
	if opID != "" {
		w.recordPromptOpLocked(opID, res, now)
	}
	snap := w.snapshotLocked()
	sid := w.sid
	w.mu.Unlock()

	w.broadcastSnapshot(snap, false)

	// Launch session/prompt asynchronously so prompt RPC returns immediately
	// and subsequent streaming updates/permissions flow over subscription events.
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		rawRes, rpcErr, err := w.callACP(context.Background(), "session/prompt", map[string]any{
			"sessionId": sid,
			"prompt":    acpBlocks,
		})
		endMs := time.Now().UnixMilli()
		w.mu.Lock()
		if w.activePrompts > 0 {
			w.activePrompts--
		}
		if rpcErr != nil {
			if rpcErr.Code == -32000 {
				w.authRequired = true
			}
			w.lastError = rpcErr.Message
		} else if err != nil {
			w.lastError = err.Error()
		} else if len(rawRes) > 0 {
			var pr struct {
				StopReason string `json:"stopReason"`
			}
			if json.Unmarshal(rawRes, &pr) == nil && pr.StopReason != "" {
				w.lastStopReason = pr.StopReason
			}
		}
		if w.activePrompts == 0 && !w.closing && w.phase != proto.AgyACPPhaseClosed {
			w.phase = proto.AgyACPPhaseIdle
			w.lastTurnEndedMs = endMs
			w.live = nil
		}
		w.revision++
		w.updatedAtMs = endMs
		doneSnap := w.snapshotLocked()
		w.mu.Unlock()

		w.broadcastSnapshot(doneSnap, false)
	}()

	return &res, nil
}

func (w *agyACPWorker) prunePromptOpsLocked(now time.Time) {
	cutoff := now.Add(-acpPromptOpTTL)
	keep := w.promptOpOrder[:0]
	for _, id := range w.promptOpOrder {
		rec, ok := w.promptOps[id]
		if !ok || rec.createdAt.Before(cutoff) {
			delete(w.promptOps, id)
			continue
		}
		keep = append(keep, id)
	}
	w.promptOpOrder = keep
}

func (w *agyACPWorker) recordPromptOpLocked(opID string, res proto.AgyACPPromptResult, now time.Time) {
	if _, exists := w.promptOps[opID]; !exists {
		w.promptOpOrder = append(w.promptOpOrder, opID)
		for len(w.promptOpOrder) > acpPromptOpMaxEntries {
			oldest := w.promptOpOrder[0]
			w.promptOpOrder = w.promptOpOrder[1:]
			delete(w.promptOps, oldest)
		}
	}
	w.promptOps[opID] = acpPromptOpRecord{res: res, createdAt: now}
}

func (w *agyACPWorker) handleCancelRPC(p proto.AgyACPCancelParams) (*proto.AgyACPCancelResult, *proto.RPCError) {
	if rpcErr := w.checkExpectedInstance(p.ExpectedInstance); rpcErr != nil {
		return nil, rpcErr
	}
	w.mu.Lock()
	sid := w.sid
	wasStreaming := w.phase == proto.AgyACPPhaseStreaming
	w.mu.Unlock()

	if err := w.notifyACP("session/cancel", map[string]any{"sessionId": sid}); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	if wasStreaming {
		w.mu.Lock()
		if w.phase == proto.AgyACPPhaseStreaming {
			w.phase = proto.AgyACPPhaseDraining
			if w.live != nil {
				w.live.Phase = proto.AgyACPPhaseDraining
			}
			w.revision++
			w.updatedAtMs = time.Now().UnixMilli()
			if w.live != nil {
				w.live.Revision = w.revision
			}
			snap := w.snapshotLocked()
			w.mu.Unlock()
			w.broadcastSnapshot(snap, false)
			return &proto.AgyACPCancelResult{OK: true}, nil
		}
		w.mu.Unlock()
	}
	return &proto.AgyACPCancelResult{OK: true}, nil
}

func (w *agyACPWorker) handleSetModelRPC(p proto.AgyACPSetModelParams) (*proto.AgyACPSetModelResult, *proto.RPCError) {
	modelID := strings.TrimSpace(p.ModelID)
	if modelID == "" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing model_id"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), acpRPCTimeout)
	defer cancel()
	res, rpcErr, err := w.callACP(ctx, "session/set_model", map[string]any{
		"sessionId": w.sid,
		"modelId":   modelID,
	})
	if err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	if rpcErr != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: rpcErr.Message}
	}
	w.applySetModelResult(modelID, res)
	snap := w.snapshot()
	w.broadcastSnapshot(snap, false)
	return &proto.AgyACPSetModelResult{OK: true, CurrentModelID: snap.CurrentModelID}, nil
}

func (w *agyACPWorker) handleSetModeRPC(p proto.AgyACPSetModeParams) (*proto.AgyACPSetModeResult, *proto.RPCError) {
	modeID := normalizeACPModeID(p.ModeID)
	if modeID == "" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing mode_id"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), acpRPCTimeout)
	defer cancel()
	res, rpcErr, err := w.callACP(ctx, "session/set_mode", map[string]any{
		"sessionId": w.sid,
		"modeId":    modeID,
	})
	if err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	if rpcErr != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: rpcErr.Message}
	}
	w.applySetModeResult(modeID, res)
	snap := w.snapshot()
	w.broadcastSnapshot(snap, false)
	return &proto.AgyACPSetModeResult{OK: true, CurrentModeID: snap.CurrentModeID}, nil
}

func (w *agyACPWorker) handleSetEffortRPC(p proto.AgyACPSetEffortParams) (*proto.AgyACPSetEffortResult, *proto.RPCError) {
	effort := strings.TrimSpace(p.Effort)
	if effort == "" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing effort"}
	}
	matched := w.matchThoughtLevelValue(effort)
	ctx, cancel := context.WithTimeout(context.Background(), acpRPCTimeout)
	defer cancel()
	res, rpcErr, err := w.callACP(ctx, "session/set_config_option", map[string]any{
		"sessionId": w.sid,
		"configId":  "thought_level",
		"value":     matched,
	})
	if err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	if rpcErr != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: rpcErr.Message}
	}
	w.applyConfigOptionResult(matched, res)
	snap := w.snapshot()
	w.broadcastSnapshot(snap, false)
	return &proto.AgyACPSetEffortResult{OK: true, ThoughtLevel: snap.ThoughtLevel}, nil
}

func (w *agyACPWorker) handleRetryAuthRPC() (*proto.AgyACPRetryAuthResult, *proto.RPCError) {
	ctx, cancel := context.WithTimeout(context.Background(), acpRPCTimeout)
	defer cancel()
	res, rpcErr, err := w.callACP(ctx, "session/resume", map[string]any{
		"sessionId":  w.sid,
		"cwd":        w.cfg.cwd,
		"mcpServers": []any{},
	})
	if err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	if rpcErr != nil {
		if rpcErr.Code == -32000 {
			w.mu.Lock()
			w.authRequired = true
			w.lastError = rpcErr.Message
			w.revision++
			w.updatedAtMs = time.Now().UnixMilli()
			snap := w.snapshotLocked()
			w.mu.Unlock()
			w.broadcastSnapshot(snap, false)
			return &proto.AgyACPRetryAuthResult{OK: true, AuthRequired: true}, nil
		}
		// If agy acp returns method_not_found or already-loaded error, clear authRequired.
		w.mu.Lock()
		w.authRequired = false
		w.lastError = ""
		w.revision++
		w.updatedAtMs = time.Now().UnixMilli()
		snap := w.snapshotLocked()
		w.mu.Unlock()
		w.broadcastSnapshot(snap, false)
		return &proto.AgyACPRetryAuthResult{OK: true, AuthRequired: false}, nil
	}

	w.applySessionInitResult(res)
	w.mu.Lock()
	w.authRequired = false
	w.lastError = ""
	w.revision++
	w.updatedAtMs = time.Now().UnixMilli()
	snap := w.snapshotLocked()
	w.mu.Unlock()
	w.broadcastSnapshot(snap, false)
	return &proto.AgyACPRetryAuthResult{OK: true, AuthRequired: false}, nil
}

func (w *agyACPWorker) handleDecidePermissionRPC(p proto.AgyACPWorkerDecideParams) (*proto.AgyACPWorkerDecideResult, *proto.RPCError) {
	reqID := strings.TrimSpace(p.RequestID)
	behavior := strings.TrimSpace(p.Behavior)
	if reqID == "" || behavior == "" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing request_id or behavior"}
	}

	w.mu.Lock()
	req, ok := w.pendingReqs[reqID]
	if !ok {
		if reason, was := w.resolvedReqs[reqID]; was {
			w.mu.Unlock()
			return nil, &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: reason}
		}
		w.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "pending request not found"}
	}
	if req.state != "pending" {
		w.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: "already " + req.state}
	}

	var resultPayload any
	switch req.kind {
	case proto.PermissionKindPermission:
		switch behavior {
		case proto.PermissionBehaviorSelectOption:
			oid := strings.TrimSpace(p.OptionID)
			if oid == "" {
				w.mu.Unlock()
				return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing option_id"}
			}
			if _, valid := req.options[oid]; !valid {
				w.mu.Unlock()
				return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: fmt.Sprintf("unknown option_id %q", oid)}
			}
			resultPayload = map[string]any{
				"outcome": map[string]any{
					"outcome":  "selected",
					"optionId": oid,
				},
			}
		case proto.PermissionBehaviorCancel:
			resultPayload = map[string]any{
				"outcome": map[string]any{
					"outcome": "cancelled",
				},
			}
		default:
			w.mu.Unlock()
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: fmt.Sprintf("invalid permission behavior %q", behavior)}
		}
	case proto.PermissionKindForm:
		switch behavior {
		case proto.PermissionBehaviorAnswer:
			ans := bytes.TrimSpace(p.Answer)
			if len(ans) == 0 || ans[0] != '{' || !json.Valid(ans) {
				w.mu.Unlock()
				return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "answer must be a valid JSON object"}
			}
			resultPayload = map[string]any{
				"action":  "accept",
				"content": json.RawMessage(ans),
			}
		case proto.PermissionBehaviorDecline:
			resultPayload = map[string]any{"action": "decline"}
		case proto.PermissionBehaviorCancel:
			resultPayload = map[string]any{"action": "cancel"}
		default:
			w.mu.Unlock()
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: fmt.Sprintf("invalid form behavior %q", behavior)}
		}
	default:
		w.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: "unknown request kind"}
	}

	// Single-winner transition: PENDING -> SUBMITTING.
	req.state = "submitting"
	rawID := req.rawID
	w.mu.Unlock()

	writeErr := w.writeACPMessage(map[string]any{
		"jsonrpc": "2.0",
		"id":      rawID,
		"result":  resultPayload,
	})

	w.mu.Lock()
	if writeErr != nil {
		// Revert to pending if the worker is still alive so caller knows it was NOT written to agy acp.
		if cur, exists := w.pendingReqs[reqID]; exists && cur == req && cur.state == "submitting" {
			cur.state = "pending"
		}
		w.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: fmt.Sprintf("write to agy acp failed: %v", writeErr)}
	}
	req.state = "responded"
	delete(w.pendingReqs, reqID)
	w.recordResolvedLocked(reqID, proto.PermissionReasonCorral)
	w.revision++
	w.updatedAtMs = time.Now().UnixMilli()
	snap := w.snapshotLocked()
	w.mu.Unlock()

	w.broadcastSnapshot(snap, false)
	return &proto.AgyACPWorkerDecideResult{OK: true}, nil
}

func (w *agyACPWorker) recordResolvedLocked(reqID, reason string) {
	if _, exists := w.resolvedReqs[reqID]; !exists {
		w.resolvedOrder = append(w.resolvedOrder, reqID)
		for len(w.resolvedOrder) > acpMaxResolvedHistory {
			oldest := w.resolvedOrder[0]
			w.resolvedOrder = w.resolvedOrder[1:]
			delete(w.resolvedReqs, oldest)
		}
	}
	w.resolvedReqs[reqID] = reason
}

func (w *agyACPWorker) handleCloseRPC(p proto.AgyACPCloseParams) (*proto.AgyACPCloseResult, *proto.RPCError) {
	if rpcErr := w.checkExpectedInstance(p.ExpectedInstance); rpcErr != nil {
		return nil, rpcErr
	}
	w.mu.Lock()
	if p.RequireIdle && (w.activePrompts > 0 || w.phase == proto.AgyACPPhaseStreaming || w.phase == proto.AgyACPPhaseDraining || len(w.pendingReqs) > 0) {
		w.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrBusy, Message: "agent_busy"}
	}
	w.closing = true
	w.phase = proto.AgyACPPhaseClosed
	for id, req := range w.pendingReqs {
		req.state = "cancelled"
		w.recordResolvedLocked(id, "closed")
	}
	w.pendingReqs = make(map[string]*acpPendingReq)
	w.revision++
	snap := w.snapshotLocked()
	w.mu.Unlock()

	w.shutdownChild(p.ForceCancel)
	w.releaseSessionLock()
	w.broadcastSnapshot(snap, true)
	// Session record removal happens in serve() right after handleWorkerConn
	// writes {"ok": true} and signals stopServeCh so reconcile cannot observe a
	// missing file mid-RPC while the lock is already released for immediate resume (R2-#2).
	return &proto.AgyACPCloseResult{OK: true}, nil
}

func (w *agyACPWorker) shutdownChild(forceCancel bool) {
	w.childShutdownOnce.Do(func() {
		w.mu.Lock()
		sid := w.sid
		w.mu.Unlock()

		select {
		case <-w.childDone:
			w.closeStdin()
			return
		default:
		}

		if forceCancel && sid != "" {
			_ = w.notifyACP("session/cancel", map[string]any{"sessionId": sid})
		}
		if sid != "" {
			ctx, cancel := context.WithTimeout(context.Background(), acpCloseGrace)
			_, _, _ = w.callACP(ctx, "session/close", map[string]any{"sessionId": sid})
			cancel()
		}
		w.closeStdin()

		timer := time.NewTimer(acpCloseGrace)
		select {
		case <-w.childDone:
			timer.Stop()
			return
		case <-timer.C:
		}

		if w.proc != nil && w.proc.Pid > 0 {
			_ = syscall.Kill(-w.proc.Pid, syscall.SIGTERM)
		}
		termTimer := time.NewTimer(acpTermGrace)
		select {
		case <-w.childDone:
			termTimer.Stop()
			return
		case <-termTimer.C:
		}

		if w.proc != nil && w.proc.Pid > 0 {
			_ = syscall.Kill(-w.proc.Pid, syscall.SIGKILL)
		}
		<-w.childDone
	})
}

func isOwnedTmpFallbackSockDir(dir string, uid uint32) bool {
	prefix := fmt.Sprintf("/tmp/corrald-%d-", uid)
	if !strings.HasPrefix(dir, prefix) {
		return false
	}
	rest := strings.TrimPrefix(dir, prefix)
	return isHexLen(rest, 8)
}

func closeACPWorkerViaSocket(sockPath string, uid uint32, sid, instanceID string) bool {
	if sockPath == "" || !filepath.IsAbs(sockPath) || !isOwnedACPWorkerSock(filepath.Base(sockPath)) {
		return false
	}
	info, err := os.Lstat(sockPath)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return false
	}
	rawConn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		return false
	}
	uconn, ok := rawConn.(*net.UnixConn)
	if !ok {
		_ = rawConn.Close()
		return false
	}
	defer uconn.Close()
	if _, _, credErr := CheckPeerCred(uconn, uid); credErr != nil {
		return false
	}
	_ = uconn.SetDeadline(time.Now().Add(2 * time.Second))
	paramsRaw, err := json.Marshal(proto.AgyACPCloseParams{
		SID:              sid,
		ExpectedInstance: instanceID,
		ForceCancel:      true,
	})
	if err != nil {
		return false
	}
	if err := proto.WriteJSON(uconn, proto.Request{
		ID:     1,
		Method: proto.AgyACPWorkerMethodClose,
		Params: paramsRaw,
	}); err != nil {
		return false
	}
	var resp proto.Response
	if err := proto.ReadJSON(uconn, &resp); err != nil {
		return false
	}
	return resp.Error == nil
}

func isPIDOwnedAgyACPWorker(pid int) bool {
	if pid <= 1 {
		return false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || len(raw) == 0 {
		return false
	}
	for _, arg := range bytes.Split(raw, []byte{0}) {
		if string(arg) == "agy-acp-worker" {
			return true
		}
	}
	return false
}

func isACPLockHeld(lockPath string) bool {
	f, err := os.OpenFile(lockPath, os.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// stopOwnedACPWorkersForUninstall gracefully shuts down any detached
// agy-acp-worker processes recorded under <layout.StateDir>/acp/sessions/*.json
// and cleans any owned fallback /tmp/corrald-<uid>-<8hex>/acp-*.sock sockets
// before RemoveOwned removes owned ACP state entries. Never follows symlinks.
func stopOwnedACPWorkersForUninstall(layout *Layout) {
	if layout == nil || layout.StateDir == "" {
		return
	}
	acpDir := filepath.Join(layout.StateDir, "acp")
	if info, err := os.Lstat(acpDir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	sessDir := filepath.Join(acpDir, "sessions")
	if info, err := os.Lstat(sessDir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	locksDir := filepath.Join(acpDir, "locks")
	entries, err := os.ReadDir(sessDir)
	if err != nil {
		return
	}
	fallbackDirs := make(map[string]struct{})
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || !isOwnedACPSessionFileName(name) {
			continue
		}
		recPath := filepath.Join(sessDir, name)
		fi, lerr := os.Lstat(recPath)
		if lerr != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		raw, rerr := os.ReadFile(recPath)
		if rerr != nil {
			continue
		}
		var rec proto.AgyACPWorkerRecord
		if json.Unmarshal(raw, &rec) != nil || !isOwnedLowerUUID(rec.SID) {
			continue
		}
		closed := closeACPWorkerViaSocket(rec.SockPath, layout.UID, rec.SID, rec.WorkerInstanceID)
		lockPath := filepath.Join(locksDir, rec.SID+".lock")
		if !closed && rec.PID > 1 && isPIDOwnedAgyACPWorker(rec.PID) {
			// Only send SIGTERM if start ticks match (when recorded) AND our StateDir's session lock is actively held.
			gotStart, _, _ := ProcStartTime(rec.PID)
			startOK := rec.StartTicks == "" || gotStart == rec.StartTicks
			if startOK && isACPLockHeld(lockPath) {
				_ = syscall.Kill(rec.PID, syscall.SIGTERM)
				deadline := time.Now().Add(1500 * time.Millisecond)
				for time.Now().Before(deadline) {
					if !isACPLockHeld(lockPath) {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
			}
		} else if closed {
			// Wait briefly for serve() to remove its socket after flushing the close reply.
			deadline := time.Now().Add(500 * time.Millisecond)
			for time.Now().Before(deadline) {
				if _, serr := os.Lstat(rec.SockPath); errors.Is(serr, os.ErrNotExist) {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		if rec.SockPath != "" && filepath.IsAbs(rec.SockPath) && isOwnedACPWorkerSock(filepath.Base(rec.SockPath)) {
			sockDir := filepath.Dir(filepath.Clean(rec.SockPath))
			if isOwnedTmpFallbackSockDir(sockDir, layout.UID) {
				_ = removeOwnedSocket(rec.SockPath)
				fallbackDirs[sockDir] = struct{}{}
			}
		}
	}
	for dir := range fallbackDirs {
		_ = os.Remove(dir)
	}
}
