//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr/wire"
)

const (
	defaultHerdrDialTimeout = 5 * time.Second
	defaultHerdrCallTimeout = 5 * time.Second
)

// HerdrExecutor talks directly to a discovered herdr Unix socket on the host
// using the shared newline-delimited JSON protocol (internal/herdr/wire)
// without executing any external `herdr` binary.
//
// Before connecting, it verifies:
//   - sockPath is a clean absolute path previously observed in locate results
//   - Lstat(sockPath) is NOT a symlink, IS a Unix socket, and is owned by uid
//   - After connecting, SO_PEERCRED confirms the listening server's uid == uid
type HerdrExecutor struct {
	uid         uint32
	rd          *capReader
	val         *PathValidator
	dialTimeout time.Duration
	callTimeout time.Duration
}

// NewHerdrExecutor creates a HerdrExecutor bound to uid and val.
func NewHerdrExecutor(uid uint32, rd *capReader, val *PathValidator) *HerdrExecutor {
	return &HerdrExecutor{
		uid:         uid,
		rd:          rd,
		val:         val,
		dialTimeout: defaultHerdrDialTimeout,
		callTimeout: defaultHerdrCallTimeout,
	}
}

// NewHerdrExecutorForTest creates a HerdrExecutor with a fresh capReader rooted
// at procRoot, for cross-package tests.
func NewHerdrExecutorForTest(uid uint32, procRoot string, val *PathValidator) *HerdrExecutor {
	return NewHerdrExecutor(uid, newCapReader(procRoot), val)
}

func (e *HerdrExecutor) dial(ctx context.Context, sockPath string) (*wire.Conn, error) {
	if !isCleanAbsPath(sockPath) {
		return nil, fmt.Errorf("invalid herdr socket path %q", sockPath)
	}
	if e.val == nil || !e.val.HasHerdrSocket(sockPath) {
		return nil, fmt.Errorf("herdr socket %q not in located sockets", sockPath)
	}
	info, err := e.rd.lstat(proto.ReadPaneScreenHerdr, sockPath)
	if err != nil {
		return nil, fmt.Errorf("lstat herdr socket %q: %w", sockPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("herdr socket %q is a symlink", sockPath)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return nil, fmt.Errorf("herdr socket %q is not a unix socket", sockPath)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != e.uid {
		return nil, fmt.Errorf("herdr socket %q owner mismatch", sockPath)
	}

	timeout := e.dialTimeout
	if timeout <= 0 {
		timeout = defaultHerdrDialTimeout
	}
	d := net.Dialer{Timeout: timeout}
	rawConn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, err
	}
	uconn, ok := rawConn.(*net.UnixConn)
	if !ok {
		_ = rawConn.Close()
		return nil, errors.New("herdr dial did not yield unix connection")
	}
	if _, _, err := daemon.CheckPeerCred(uconn, e.uid); err != nil {
		_ = uconn.Close()
		return nil, fmt.Errorf("herdr socket peer uid mismatch: %w", err)
	}
	return wire.NewConn(uconn), nil
}

func (e *HerdrExecutor) callTimeoutDur() time.Duration {
	if e.callTimeout > 0 {
		return e.callTimeout
	}
	return defaultHerdrCallTimeout
}

// Dial opens a validated Unix socket connection to a located herdr server.
func (e *HerdrExecutor) Dial(ctx context.Context, sockPath string) (*wire.Conn, error) {
	assertDeclaredRead(proto.ReadPaneScreenHerdr)
	return e.dial(ctx, sockPath)
}

// ReadPane reads pane text via herdr pane.read.
func (e *HerdrExecutor) ReadPane(ctx context.Context, sockPath, paneID, source string, lines int, ansi bool) (string, error) {
	assertDeclaredRead(proto.ReadPaneScreenHerdr)
	c, err := e.dial(ctx, sockPath)
	if err != nil {
		return "", err
	}
	defer c.Close()

	var res struct {
		Read struct {
			Text string `json:"text"`
		} `json:"read"`
	}
	params := map[string]any{"pane_id": paneID, "source": source}
	if ansi {
		params["format"] = "ansi"
	} else {
		params["strip_ansi"] = true
	}
	if lines > 0 {
		params["lines"] = lines
	}
	if err := c.CallWithin(ctx, e.callTimeoutDur(), "pane.read", params, &res); err != nil {
		return "", err
	}
	if wire.RecentBlank(source, res.Read.Text) {
		// (A full-screen program's alternate screen has no scrollback:
		// its screen is only in "visible". Asked on a new connection.)
		return e.ReadPane(ctx, sockPath, paneID, "visible", 0, ansi)
	}
	return res.Read.Text, nil
}

// GetPaneTitle queries herdr pane.get and returns terminal_title and whether
// the field was present as a JSON string.
func (e *HerdrExecutor) GetPaneTitle(ctx context.Context, sockPath, paneID string) (string, bool, error) {
	assertDeclaredRead(proto.ReadPaneScreenHerdr)
	c, err := e.dial(ctx, sockPath)
	if err != nil {
		return "", false, err
	}
	defer c.Close()

	var res struct {
		Pane *struct {
			TerminalTitle *string `json:"terminal_title"`
		} `json:"pane"`
		TerminalTitle *string `json:"terminal_title"`
	}
	if err := c.CallWithin(ctx, e.callTimeoutDur(), "pane.get", map[string]any{"pane_id": paneID}, &res); err != nil {
		return "", false, err
	}
	if res.Pane != nil && res.Pane.TerminalTitle != nil {
		return *res.Pane.TerminalTitle, true, nil
	}
	if res.TerminalTitle != nil {
		return *res.TerminalTitle, true, nil
	}
	return "", false, nil
}

type ttyWinsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

func isTTYDevicePath(target string) bool {
	return strings.HasPrefix(target, "/dev/pts/") || strings.HasPrefix(target, "/dev/tty")
}

// ptyColsForPIDFn is a package-level hook so unit tests can stub or observe
// PTY TIOCGWINSZ lookup without weakening capReader boundaries.
var ptyColsForPIDFn = ptyColsForPID

// ptyColsForPID reads the real kernel PTY column width (TIOCGWINSZ) from
// /proc/<pid>/fd/{0,1,2} for a process owned by uid. It verifies ownership and
// symlink targets (/dev/pts/* or /dev/tty*) before opening non-blocking with
// O_NOCTTY so FIFOs or regular files are never opened.
func ptyColsForPID(rd *capReader, uid uint32, pid int) int {
	if rd == nil || pid <= 0 {
		return 0
	}
	assertDeclaredRead(proto.ReadProc)
	procRoot := rd.procRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	pidDir := filepath.Join(procRoot, strconv.Itoa(pid))
	if !rd.ownedByUID(proto.ReadProc, pidDir, uid) {
		return 0
	}
	for _, fdName := range []string{"0", "1", "2"} {
		fdPath := filepath.Join(pidDir, "fd", fdName)
		target, err := rd.readLink(proto.ReadProc, fdPath)
		if err != nil || !isTTYDevicePath(target) {
			continue
		}
		fd, err := syscall.Open(fdPath, syscall.O_RDONLY|syscall.O_NOCTTY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if err != nil {
			continue
		}
		var st syscall.Stat_t
		fstatErr := syscall.Fstat(fd, &st)
		var ws ttyWinsize
		var errno syscall.Errno
		if fstatErr == nil && st.Mode&syscall.S_IFMT == syscall.S_IFCHR {
			_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
		} else {
			errno = syscall.ENOTTY
		}
		_ = syscall.Close(fd)
		if errno == 0 && ws.Col >= 12 {
			return int(ws.Col)
		}
	}
	return 0
}

// GetPaneCols resolves a herdr pane's real PTY column width (>= 12, or 0).
// Priority 1: query herdr pane.process_info for shell_pid and
// foreground_processes[].pid and read kernel PTY TIOCGWINSZ on
// /proc/<pid>/fd/{0,1,2} (never using pane.layout rect.width, which is the UI
// outer box width and differs from the PTY column width).
// Priority 2: fall back to a fresh pane.get connection only if an explicit
// cols / size.cols >= 12 is returned; otherwise return 0.
func (e *HerdrExecutor) GetPaneCols(ctx context.Context, sockPath, paneID string) int {
	assertDeclaredRead(proto.ReadPaneScreenHerdr)
	if c1, err := e.dial(ctx, sockPath); err == nil {
		var piRes struct {
			ProcessInfo *struct {
				ShellPID            int `json:"shell_pid"`
				ForegroundProcesses []struct {
					PID int `json:"pid"`
				} `json:"foreground_processes"`
			} `json:"process_info"`
			ShellPID            int `json:"shell_pid"`
			ForegroundProcesses []struct {
				PID int `json:"pid"`
			} `json:"foreground_processes"`
		}
		perr := c1.CallWithin(ctx, e.callTimeoutDur(), "pane.process_info", map[string]any{"pane_id": paneID}, &piRes)
		_ = c1.Close()
		if perr == nil && e.rd != nil {
			var candPIDs []int
			seen := make(map[int]struct{}, 4)
			addPID := func(pid int) {
				if pid <= 0 {
					return
				}
				if _, ok := seen[pid]; ok {
					return
				}
				seen[pid] = struct{}{}
				candPIDs = append(candPIDs, pid)
			}
			if piRes.ProcessInfo != nil {
				addPID(piRes.ProcessInfo.ShellPID)
				for _, fp := range piRes.ProcessInfo.ForegroundProcesses {
					addPID(fp.PID)
				}
			}
			addPID(piRes.ShellPID)
			for _, fp := range piRes.ForegroundProcesses {
				addPID(fp.PID)
			}
			for _, pid := range candPIDs {
				if w := ptyColsForPIDFn(e.rd, e.uid, pid); w >= 12 {
					return w
				}
			}
		}
	}

	c2, err := e.dial(ctx, sockPath)
	if err != nil {
		return 0
	}
	defer c2.Close()

	var res struct {
		Pane *struct {
			Cols int `json:"cols"`
			Size *struct {
				Cols int `json:"cols"`
			} `json:"size"`
		} `json:"pane"`
		Cols int `json:"cols"`
		Size *struct {
			Cols int `json:"cols"`
		} `json:"size"`
	}
	if err := c2.CallWithin(ctx, e.callTimeoutDur(), "pane.get", map[string]any{"pane_id": paneID}, &res); err != nil {
		return 0
	}
	if res.Pane != nil {
		if res.Pane.Cols >= 12 {
			return res.Pane.Cols
		}
		if res.Pane.Size != nil && res.Pane.Size.Cols >= 12 {
			return res.Pane.Size.Cols
		}
	}
	if res.Cols >= 12 {
		return res.Cols
	}
	if res.Size != nil && res.Size.Cols >= 12 {
		return res.Size.Cols
	}
	return 0
}

// SendKeys presses one or more named keys via herdr pane.send_keys.
func (e *HerdrExecutor) SendKeys(ctx context.Context, actionCap, sockPath, paneID string, keys []string) error {
	assertDeclaredAction(actionCap)
	c, err := e.dial(ctx, sockPath)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.CallWithin(ctx, e.callTimeoutDur(), "pane.send_keys", map[string]any{
		"pane_id": paneID,
		"keys":    keys,
	}, nil)
}

// SendText types literal text via herdr pane.send_text.
func (e *HerdrExecutor) SendText(ctx context.Context, actionCap, sockPath, paneID, text string) error {
	assertDeclaredAction(actionCap)
	c, err := e.dial(ctx, sockPath)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.CallWithin(ctx, e.callTimeoutDur(), "pane.send_text", map[string]any{
		"pane_id": paneID,
		"text":    text,
	}, nil)
}
