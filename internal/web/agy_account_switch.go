package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	agySwitchFlowMaxLifetime = 5 * time.Minute
	agySwitchFlowRetainTTL   = 5 * time.Minute
	agySwitchStartWait       = 8 * time.Second
	agySwitchSubmitCodeWait  = 20 * time.Second
	agySwitchSubmitPlanWait  = 15 * time.Second
	agySwitchDriverOutMax    = 64 << 10
	agySwitchMaxCodeLen      = 4096
	agySwitchMaxURLLen       = 4096
	agySwitchBatchMaxTargets = 32
	agySwitchFlowMapCap      = 128
)

// Frozen JSON API contract types (shared with frontend Track 3B).

type agySwitchCandidateSession struct {
	WorkSessionID   string `json:"work_session_id"`
	Pane            string `json:"pane"`
	Transport       string `json:"transport"` // "herdr" | "tmux" | "acp"
	AgySID          string `json:"agy_sid"`
	Title           string `json:"title"`
	CWD             string `json:"cwd,omitempty"`
	BoundAccount    string `json:"bound_account,omitempty"`
	AccountState    string `json:"account_state"` // "confirmed" | "unknown"
	Idle            bool   `json:"idle"`          // true ONLY when !TurnActive && ActiveSubagents==0 && BgCmds==0 && AccountState=="confirmed" && (!SharedServer || sharedServerActiveTurns==0)
	TurnActive      bool   `json:"turn_active,omitempty"`
	ActiveSubagents int    `json:"active_subagents,omitempty"`
	BgCmds          int    `json:"bg_cmds,omitempty"`
	SharedServer    bool   `json:"shared_server"`
}

type agySwitchPreviewResponse struct {
	HostID                  int64                       `json:"host_id"`
	HostName                string                      `json:"host_name"`
	CurrentAccount          string                      `json:"current_account,omitempty"`
	SignedOut               bool                        `json:"signed_out,omitempty"`
	SharedServerRunning     bool                        `json:"shared_server_running,omitempty"`
	SharedServerActiveTurns int                         `json:"shared_server_active_turns,omitempty"`
	Sessions                []agySwitchCandidateSession `json:"sessions"`
	OtherAccounts           []agyOtherAccountQuota      `json:"other_accounts,omitempty"`
}

type agySwitchPlanOption struct {
	Index int    `json:"index"`
	Label string `json:"label"`
}

type agySwitchFlowState struct {
	FlowID          string                       `json:"flow_id"`
	Phase           string                       `json:"phase"` // "starting" | "awaiting_code" | "awaiting_plan" | "verifying" | "completed" | "failed" | "cancelled"
	AuthURL         string                       `json:"auth_url,omitempty"`
	Plans           []agySwitchPlanOption        `json:"plans,omitempty"`
	PreviousAccount string                       `json:"previous_account,omitempty"`
	NewAccount      string                       `json:"new_account,omitempty"`
	Quota           *quotaInfo                   `json:"quota,omitempty"`
	Sessions        *[]agySwitchCandidateSession `json:"sessions,omitempty"`
	ErrorCode       string                       `json:"error_code,omitempty"`
	ErrorMessage    string                       `json:"error_message,omitempty"`
}

type agySwitchSubmitRequest struct {
	FlowID    string `json:"flow_id"`
	Code      string `json:"code"`
	PlanIndex *int   `json:"plan_index"`
}

type agySwitchCancelRequest struct {
	FlowID string `json:"flow_id"`
}

type agyBatchRestartTarget struct {
	WorkSessionID string `json:"work_session_id"`
	Pane          string `json:"pane"`
	AgySID        string `json:"agy_sid"`
}

type agyBatchRestartRequest struct {
	Targets             []agyBatchRestartTarget `json:"targets"`
	RestartSharedServer bool                    `json:"restart_shared_server"`
	ExpectedHostAccount string                  `json:"expected_host_account,omitempty"`
}

type agyBatchRestartResult struct {
	WorkSessionID string `json:"work_session_id"`
	Pane          string `json:"pane"`
	AgySID        string `json:"agy_sid"`
	OK            bool   `json:"ok"`
	SkippedBusy   bool   `json:"skipped_busy,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	ErrorMessage  string `json:"error_message,omitempty"`
}

type agyBatchRestartResponse struct {
	Results []agyBatchRestartResult `json:"results"`
}

// agySwitchDriverEvent is a single JSON line emitted by the constrained remote
// Python PTY driver on stdout.
type agySwitchDriverEvent struct {
	Type    string                `json:"type"` // "logged_out" | "auth_url" | "awaiting_plan" | "done" | "error" | "exit"
	URL     string                `json:"url,omitempty"`
	Plans   []agySwitchPlanOption `json:"plans,omitempty"`
	RC      int                   `json:"rc,omitempty"`
	Code    string                `json:"code,omitempty"`
	Message string                `json:"message,omitempty"`
}

// agySwitchDriverHandle writes structured commands to the constrained driver's
// stdin and tears down the remote process group on Close.
type agySwitchDriverHandle interface {
	SendCode(code string) error
	SendPlan(index int) error
	Close() error
}

// agySwitchTestOps provides optional test-only seams for agy account switching.
// Nil in production.
type agySwitchTestOps struct {
	probeHostAuth func(ctx context.Context, sess *term.Session, sid string, hintPID int64, force bool) (*agyHostProbeResult, *store.AgyHostAuthState)
	fetchQuota    func(ctx context.Context, sess *term.Session, accountKey string) (quotaInfo, error)
	launchDriver  func(ctx context.Context, sess *term.Session, onEvent func(agySwitchDriverEvent)) (agySwitchDriverHandle, error)
	startWait     time.Duration
	submitWait    time.Duration
	planWait      time.Duration
}

// agySwitchDriverPy is a fixed, zero-user-arg isolated python3 -I driver that
// runs ONLY `AGY_CLI_DISABLE_AUTO_UPDATE=true agy logout` and
// `AGY_CLI_DISABLE_AUTO_UPDATE=true agy login --no-browser` inside its own
// pty.openpty() + os.setsid() process group. It NEVER reads or copies any
// antigravity-oauth-token* file, NEVER exposes a generic shell, and runs a
// sys.stdin EOF watchdog thread that sends SIGTERM -> SIGKILL to -child_pid
// immediately whenever stdin closes, times out, or receives {"cmd":"cancel"}.
const agySwitchDriverPy = `import fcntl, json, os, pty, queue, re, select, signal, stat, struct, subprocess, sys, termios, threading, time
from urllib.parse import parse_qs, urlparse

ANSI_RE = re.compile(r'\x1b(?:\][^\x07\x1b]*(?:\x07|\x1b\\)|\[[0-?]*[ -/]*[@-~]|[@-Z\\-_])')
URL_RE = re.compile(r'https://[^\s"\'<>]+')
NUM_OPT_RE = re.compile(r'^\s*(?:[>❯›*]\s*)?(\d+)[.):\]]\s+(.+)$')
BULLET_OPT_RE = re.compile(r'^\s*([>❯›•-])\s+(.+)$')

out_lock = threading.Lock()
state_lock = threading.Lock()
state = {'child_pid': 0, 'emitted_terminal': False}
cancelled = threading.Event()
cmd_q = queue.Queue()
secrets = []
secrets_lock = threading.Lock()

def emit(obj):
    with out_lock:
        if obj.get('type') in ('done', 'error'):
            if state['emitted_terminal']:
                return
            state['emitted_terminal'] = True
        sys.stdout.write(json.dumps(obj, separators=(',', ':')) + '\n')
        sys.stdout.flush()

def remember_secret(val):
    if not val:
        return
    items = [val]
    try:
        parsed = urlparse(val)
        if parsed.query:
            items.append(parsed.query)
            for vs in parse_qs(parsed.query).values():
                for v in vs:
                    if len(v) >= 4:
                        items.append(v)
    except Exception:
        pass
    with secrets_lock:
        for it in items:
            if it and it not in secrets:
                secrets.append(it)

def strip_ansi(s):
    s = ANSI_RE.sub('', s)
    return s.replace('\r\n', '\n').replace('\r', '\n')

def sanitize_err(text):
    clean = strip_ansi(text or '')
    with secrets_lock:
        sec_copy = list(secrets)
    for s in sec_copy:
        if s:
            clean = clean.replace(s, '[redacted]')
    clean = URL_RE.sub('[url]', clean)
    clean = ' '.join(clean.split())
    if len(clean) > 220:
        clean = clean[:220]
    return clean

def set_child_pid(pid):
    with state_lock:
        state['child_pid'] = int(pid or 0)

def kill_child_group():
    with state_lock:
        pid = state['child_pid']
        if not pid or pid <= 1:
            return
        state['child_pid'] = 0
    try:
        os.killpg(pid, signal.SIGTERM)
    except Exception:
        pass
    deadline = time.monotonic() + 0.5
    while time.monotonic() < deadline:
        try:
            wpid, _ = os.waitpid(pid, os.WNOHANG)
            if wpid == pid:
                return
        except ChildProcessError:
            return
        except Exception:
            break
        time.sleep(0.05)
    try:
        os.killpg(pid, signal.SIGKILL)
    except Exception:
        pass
    try:
        os.waitpid(pid, os.WNOHANG)
    except Exception:
        pass

def stdin_watchdog():
    try:
        for raw in sys.stdin:
            line = raw.strip()
            if not line:
                continue
            try:
                obj = json.loads(line)
            except Exception:
                continue
            if not isinstance(obj, dict):
                continue
            cmd = obj.get('cmd')
            if cmd == 'code':
                val = obj.get('value')
                if isinstance(val, str) and val:
                    remember_secret(val)
                    cmd_q.put(('code', val))
            elif cmd == 'plan':
                idx = obj.get('index')
                if isinstance(idx, int) and idx >= 0:
                    cmd_q.put(('plan', idx))
            elif cmd == 'cancel':
                cancelled.set()
                kill_child_group()
                cmd_q.put(('cancel', None))
                return
    except Exception:
        pass
    cancelled.set()
    kill_child_group()
    cmd_q.put(('eof', None))

def parse_plans(text):
    lines = text.splitlines()
    start = -1
    for i, ln in enumerate(lines):
        if 'select a plan' in ln.lower():
            start = i + 1
            break
    if start < 0:
        return [], False
    tail_lines = lines[start:]
    opts = []
    saw_num = False
    saw_arrow = False
    low_tail = '\n'.join(tail_lines).lower()
    if any(tok in text for tok in ('❯', '›', '↑', '↓')) or 'arrow' in low_tail:
        saw_arrow = True
    if 'enter number' in low_tail or 'enter choice' in low_tail or 'enter a number' in low_tail:
        saw_arrow = False
    for ln in tail_lines:
        s = ln.strip()
        if not s:
            continue
        m = NUM_OPT_RE.match(ln)
        if m:
            saw_num = True
            lbl = m.group(2).strip()
            if lbl:
                opts.append({'index': len(opts), 'label': lbl[:120]})
            continue
        m2 = BULLET_OPT_RE.match(ln)
        if m2 and not saw_num:
            lbl = m2.group(2).strip()
            if lbl:
                opts.append({'index': len(opts), 'label': lbl[:120]})
            continue
        if saw_arrow and not saw_num and opts and ln.startswith(('  ', '\t')) and len(s) <= 120:
            if not any(h in s.lower() for h in ('press enter', 'use arrow', 'ctrl+c', 'cancel')):
                opts.append({'index': len(opts), 'label': s})
    use_arrows = saw_arrow and not saw_num
    return opts, use_arrows

def main():
    t = threading.Thread(target=stdin_watchdog, daemon=True)
    t.start()

    env = dict(os.environ)
    env['AGY_CLI_DISABLE_AUTO_UPDATE'] = 'true'
    env['TERM'] = 'xterm-256color'
    env['NO_COLOR'] = '1'
    hard_deadline = time.monotonic() + 305.0

    # Step 1: agy logout
    try:
        lp = subprocess.Popen(
            ['agy', 'logout'],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            env=env,
            preexec_fn=os.setsid,
            close_fds=True,
        )
        set_child_pid(lp.pid)
        ldeadline = time.monotonic() + 15.0
        timed_out = False
        while lp.poll() is None:
            if cancelled.is_set():
                kill_child_group()
                break
            if time.monotonic() > ldeadline:
                timed_out = True
                kill_child_group()
                break
            time.sleep(0.05)
        lrc = lp.poll()
        set_child_pid(0)
        try:
            if lp.stdout:
                lp.stdout.close()
            if lp.stderr:
                lp.stderr.close()
        except Exception:
            pass
        if not cancelled.is_set() and (timed_out or lrc != 0):
            base = os.path.join(os.path.expanduser('~'), '.gemini', 'antigravity-cli')
            still_has_tok = False
            for tn in (
                'antigravity-oauth-token',
                'antigravity-oauth-token-unified',
                'antigravity-oauth-token-unified-session',
            ):
                try:
                    st = os.lstat(os.path.join(base, tn))
                    if stat.S_ISREG(st.st_mode) and st.st_size > 0:
                        still_has_tok = True
                        break
                except Exception:
                    pass
            if still_has_tok:
                emit({'type': 'error', 'code': 'logout_failed', 'message': 'agy logout failed'})
                return
    except FileNotFoundError:
        emit({'type': 'error', 'code': 'no_agy', 'message': 'Antigravity CLI (agy) is not installed on this host'})
        return
    except Exception as e:
        emit({'type': 'error', 'code': 'logout_failed', 'message': sanitize_err(str(e)) or 'agy logout failed'})
        return

    if cancelled.is_set():
        emit({'type': 'error', 'code': 'cancelled', 'message': 'sign-in flow was cancelled'})
        return

    emit({'type': 'logged_out'})

    # Step 2: agy login --no-browser inside isolated PTY + setsid process group
    master_fd, slave_fd = pty.openpty()
    try:
        fcntl.ioctl(slave_fd, termios.TIOCSWINSZ, struct.pack('HHHH', 40, 2048, 0, 0))
    except Exception:
        pass

    proc = None
    try:
        proc = subprocess.Popen(
            ['agy', 'login', '--no-browser'],
            stdin=slave_fd,
            stdout=slave_fd,
            stderr=slave_fd,
            env=env,
            preexec_fn=os.setsid,
            close_fds=True,
        )
        set_child_pid(proc.pid)
    except Exception as e:
        try:
            os.close(slave_fd)
        except Exception:
            pass
        try:
            os.close(master_fd)
        except Exception:
            pass
        emit({'type': 'error', 'code': 'login_failed', 'message': sanitize_err(str(e)) or 'failed to start agy login'})
        return
    finally:
        try:
            os.close(slave_fd)
        except Exception:
            pass

    pre_buf = ''
    post_buf = ''
    sent_url = False
    url_first_seen = 0.0
    code_submitted = False
    sent_plan = False
    plan_submitted = False
    plan_uses_arrows = False
    last_read_at = time.monotonic()

    try:
        while True:
            if cancelled.is_set():
                kill_child_group()
                emit({'type': 'error', 'code': 'cancelled', 'message': 'sign-in flow was cancelled'})
                return
            if time.monotonic() > hard_deadline:
                kill_child_group()
                emit({'type': 'error', 'code': 'timeout', 'message': 'sign-in flow timed out'})
                return

            try:
                rlist, _, _ = select.select([master_fd], [], [], 0.08)
            except Exception:
                rlist = []
            if rlist:
                try:
                    chunk = os.read(master_fd, 4096)
                except OSError:
                    chunk = b''
                if chunk:
                    last_read_at = time.monotonic()
                    txt = strip_ansi(chunk.decode('utf-8', 'replace'))
                    if not code_submitted:
                        pre_buf = (pre_buf + txt)[-65536:]
                    else:
                        post_buf = (post_buf + txt)[-65536:]

            # Extract OAuth URL once complete
            if not sent_url and pre_buf:
                m = URL_RE.search(pre_buf)
                if m:
                    if url_first_seen == 0.0:
                        url_first_seen = time.monotonic()
                    after = pre_buf[m.end():]
                    low_pre = pre_buf.lower()
                    prompt_ready = (
                        '\n' in after
                        or 'authorization code' in low_pre
                        or 'callback url' in low_pre
                        or 'press enter' in low_pre
                        or 'enter the code' in low_pre
                        or (time.monotonic() - last_read_at >= 0.15 and time.monotonic() - url_first_seen >= 0.15)
                    )
                    if prompt_ready:
                        found = m.group(0).rstrip('.,;)')
                        emit({'type': 'auth_url', 'url': found})
                        sent_url = True

            # Handle incoming commands from gateway stdin
            while True:
                try:
                    ctype, cval = cmd_q.get_nowait()
                except queue.Empty:
                    break
                if ctype == 'code':
                    code_submitted = True
                    post_buf = ''
                    sent_plan = False
                    plan_submitted = False
                    last_read_at = time.monotonic()
                    try:
                        os.write(master_fd, (cval + '\r').encode('utf-8'))
                    except OSError:
                        pass
                elif ctype == 'plan':
                    plan_submitted = True
                    post_buf = ''
                    last_read_at = time.monotonic()
                    try:
                        if plan_uses_arrows:
                            payload = ('\x1b[B' * int(cval)) + '\r'
                        else:
                            payload = f'{int(cval) + 1}\r'
                        os.write(master_fd, payload.encode('utf-8'))
                    except OSError:
                        pass
                elif ctype in ('cancel', 'eof'):
                    kill_child_group()
                    emit({'type': 'error', 'code': 'cancelled', 'message': 'sign-in flow was cancelled'})
                    return

            # Detect multi-plan selection prompt after code submission
            if code_submitted and not sent_plan and not plan_submitted and post_buf:
                if 'select a plan' in post_buf.lower() and (time.monotonic() - last_read_at >= 0.2):
                    plans, use_arrows = parse_plans(post_buf)
                    if plans:
                        plan_uses_arrows = use_arrows
                        emit({'type': 'awaiting_plan', 'plans': plans})
                        sent_plan = True

            rc = proc.poll()
            if rc is not None:
                # Drain any remaining output from PTY before exiting
                for _ in range(8):
                    try:
                        r2, _, _ = select.select([master_fd], [], [], 0.02)
                        if not r2:
                            break
                        ch2 = os.read(master_fd, 4096)
                        if not ch2:
                            break
                        txt2 = strip_ansi(ch2.decode('utf-8', 'replace'))
                        if not code_submitted:
                            pre_buf = (pre_buf + txt2)[-65536:]
                        else:
                            post_buf = (post_buf + txt2)[-65536:]
                    except OSError:
                        break
                set_child_pid(0)
                if cancelled.is_set():
                    emit({'type': 'error', 'code': 'cancelled', 'message': 'sign-in flow was cancelled'})
                elif rc == 0:
                    emit({'type': 'done', 'rc': 0})
                else:
                    msg = sanitize_err(post_buf if code_submitted else pre_buf)
                    emit({'type': 'error', 'code': 'login_failed', 'message': msg or f'agy login exited with status {rc}'})
                return
    finally:
        kill_child_group()
        try:
            os.close(master_fd)
        except Exception:
            pass

try:
    main()
except BaseException as exc:
    kill_child_group()
    emit({'type': 'error', 'code': 'driver_error', 'message': sanitize_err(str(exc)) or 'unexpected driver error'})
`

// agySwitchDriverCommand returns the fixed, zero-user-arg shell wrapper that
// runs agySwitchDriverPy via isolated `python3 -I`.
func agySwitchDriverCommand() string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
` + agentSupplementPathBody + `
command -v python3 >/dev/null 2>&1 || { printf '{"type":"error","code":"no_python3","message":"python3 is not installed on this host"}\n'; exit 0; }
command -v agy >/dev/null 2>&1 || { printf '{"type":"error","code":"no_agy","message":"Antigravity CLI (agy) is not installed on this host"}\n'; exit 0; }
python3 -I -c ` + sshx.QuoteShell(agySwitchDriverPy) + `
_rc=$?
printf '{"type":"exit","rc":%d}\n' "$_rc"`
	return "sh -c " + sshx.QuoteShell(script)
}

// validateAgySwitchAuthURL strictly validates an OAuth URL surfaced by
// `agy login --no-browser` before ever exposing it to the browser.
func validateAgySwitchAuthURL(raw string) (string, error) {
	if len(raw) == 0 || len(raw) > agySwitchMaxURLLen {
		return "", errors.New("invalid auth_url length")
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' {
			return "", errors.New("auth_url contains disallowed whitespace or control characters")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("malformed auth_url")
	}
	if u.Scheme != "https" {
		return "", errors.New("auth_url must use https")
	}
	if u.User != nil {
		return "", errors.New("auth_url must not contain userinfo")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return "", errors.New("auth_url missing hostname")
	}
	if host != "accounts.google.com" && !(strings.HasSuffix(host, ".google.com") && len(host) > len(".google.com")) {
		return "", errors.New("auth_url host is not a trusted google.com domain")
	}
	return raw, nil
}

// validateAgySwitchCode validates a user-submitted OAuth authorization code or
// callback URL: trimmed single-line, length 1..4096, no CR/LF/NUL/control chars.
func validateAgySwitchCode(raw string) (string, bool) {
	code := strings.TrimSpace(raw)
	if len(code) < 1 || len(code) > agySwitchMaxCodeLen {
		return "", false
	}
	for _, r := range code {
		if r == '\r' || r == '\n' || r == 0 || r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return code, true
}

func scrubAgySwitchMessage(msg, secretCode string) string {
	out := strings.TrimSpace(msg)
	if out == "" {
		return ""
	}
	if secretCode != "" {
		out = strings.ReplaceAll(out, secretCode, "[redacted]")
		if u, err := url.Parse(secretCode); err == nil && u.RawQuery != "" {
			out = strings.ReplaceAll(out, u.RawQuery, "[redacted]")
			for _, vs := range u.Query() {
				for _, v := range vs {
					if len(v) >= 4 {
						out = strings.ReplaceAll(out, v, "[redacted]")
					}
				}
			}
		}
	}
	out = maskSecrets(out)
	if len(out) > 300 {
		out = out[:300]
	}
	return out
}

func randomAgySwitchFlowID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// sshAgySwitchDriver manages one live sshx.Exec channel running agySwitchDriverCommand.
type sshAgySwitchDriver struct {
	mu        sync.Mutex
	pr        *io.PipeReader
	pw        *io.PipeWriter
	cancel    context.CancelFunc
	closePipe func()
	closed    bool
}

func (d *sshAgySwitchDriver) writeJSONLine(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	d.mu.Lock()
	closed := d.closed
	pw := d.pw
	d.mu.Unlock()
	if closed || pw == nil {
		return errors.New("driver closed")
	}
	_, err = pw.Write(raw)
	return err
}

func (d *sshAgySwitchDriver) SendCode(code string) error {
	return d.writeJSONLine(struct {
		Cmd   string `json:"cmd"`
		Value string `json:"value"`
	}{Cmd: "code", Value: code})
}

func (d *sshAgySwitchDriver) SendPlan(index int) error {
	return d.writeJSONLine(struct {
		Cmd   string `json:"cmd"`
		Index int    `json:"index"`
	}{Cmd: "plan", Index: index})
}

func (d *sshAgySwitchDriver) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	pr := d.pr
	cancel := d.cancel
	closePipe := d.closePipe
	d.mu.Unlock()
	if closePipe != nil {
		closePipe()
	}
	if pr != nil {
		_ = pr.Close()
	}
	if cancel != nil {
		cancel()
	}
	return nil
}

func launchSSHAgySwitchDriver(ctx context.Context, client *ssh.Client, onEvent func(agySwitchDriverEvent)) (agySwitchDriverHandle, error) {
	if client == nil {
		return nil, errors.New("ssh client unavailable")
	}
	runCtx, runCancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	closePipe := sync.OnceFunc(func() { _ = pw.Close() })
	stopAfter := context.AfterFunc(runCtx, func() {
		closePipe()
		_ = pr.Close()
	})

	drv := &sshAgySwitchDriver{
		pr:        pr,
		pw:        pw,
		cancel:    runCancel,
		closePipe: closePipe,
	}

	go func() {
		defer stopAfter()
		defer closePipe()
		defer func() { _ = pr.Close() }()
		defer runCancel()
		var terminalSeen atomic.Bool
		_, err := sshx.Exec(runCtx, client, agySwitchDriverCommand(), agySwitchDriverOutMax, sshx.ExecOptions{
			Stdin:       pr,
			Interactive: true,
			AwaitSlot:   2 * time.Second,
			OnLine: func(line string) {
				line = strings.TrimSpace(line)
				if line == "" {
					return
				}
				var ev agySwitchDriverEvent
				if json.Unmarshal([]byte(line), &ev) != nil || ev.Type == "" {
					return
				}
				if ev.Type == "done" || ev.Type == "error" || ev.Type == "exit" {
					closePipe()
				}
				if ev.Type == "done" || ev.Type == "error" {
					terminalSeen.Store(true)
				}
				onEvent(ev)
			},
		})
		if !terminalSeen.Load() {
			if runCtx.Err() != nil {
				onEvent(agySwitchDriverEvent{Type: "error", Code: "cancelled", Message: "sign-in flow was cancelled"})
			} else if err != nil {
				onEvent(agySwitchDriverEvent{Type: "error", Code: "host_error", Message: maskSecrets(err.Error())})
			} else {
				onEvent(agySwitchDriverEvent{Type: "error", Code: "driver_ended", Message: "sign-in driver exited unexpectedly"})
			}
		}
	}()

	return drv, nil
}

// agySwitchFlow holds the state of one active or recently completed guided
// Antigravity account switch flow for (ownerID, hostID).
type agySwitchFlow struct {
	mu         sync.Mutex
	ownerID    int64
	hostID     int64
	hostName   string
	sess       *term.Session
	state      agySwitchFlowState
	driver     agySwitchDriverHandle
	ctx        context.Context
	cancelCtx  context.CancelFunc
	createdAt  time.Time
	expiresAt  time.Time
	endedAt    time.Time
	notifyCh   chan struct{}
	secretCode string // in-memory ONLY for scrubbing error output; never serialized or logged
	finalizing bool
	auditOnce  sync.Once
	auditReq   *http.Request
	server     *Server
}

func (f *agySwitchFlow) broadcastLocked() {
	if f.notifyCh != nil {
		close(f.notifyCh)
	}
	f.notifyCh = make(chan struct{})
}

func (f *agySwitchFlow) snapshot() agySwitchFlowState {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := f.state
	if len(f.state.Plans) > 0 {
		cp.Plans = append([]agySwitchPlanOption(nil), f.state.Plans...)
	}
	if f.state.Sessions != nil {
		sCopy := make([]agySwitchCandidateSession, len(*f.state.Sessions))
		copy(sCopy, *f.state.Sessions)
		cp.Sessions = &sCopy
	}
	if f.state.Quota != nil {
		qcp := *f.state.Quota
		cp.Quota = &qcp
	}
	return cp
}

func (f *agySwitchFlow) waitFor(ctx context.Context, timeout time.Duration, pred func(st agySwitchFlowState) bool) agySwitchFlowState {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		f.mu.Lock()
		st := f.state
		ch := f.notifyCh
		if pred(st) {
			f.mu.Unlock()
			return f.snapshot()
		}
		f.mu.Unlock()

		select {
		case <-ch:
		case <-timer.C:
			return f.snapshot()
		case <-ctx.Done():
			return f.snapshot()
		}
	}
}

func (f *agySwitchFlow) isTerminalPhase(phase string) bool {
	return phase == "completed" || phase == "failed" || phase == "cancelled"
}

func (f *agySwitchFlow) fail(code, msg string) {
	f.mu.Lock()
	if f.isTerminalPhase(f.state.Phase) {
		f.mu.Unlock()
		return
	}
	cleanMsg := scrubAgySwitchMessage(msg, f.secretCode)
	f.secretCode = ""
	f.state.Phase = "failed"
	f.state.AuthURL = ""
	f.state.Plans = nil
	f.state.ErrorCode = code
	f.state.ErrorMessage = cleanMsg
	f.endedAt = time.Now()
	drv := f.driver
	f.driver = nil
	cancel := f.cancelCtx
	f.broadcastLocked()
	f.mu.Unlock()

	if drv != nil {
		_ = drv.Close()
	}
	if cancel != nil {
		cancel()
	}
}

func (f *agySwitchFlow) terminate(markCancelled bool) {
	f.mu.Lock()
	if markCancelled && !f.isTerminalPhase(f.state.Phase) {
		f.state.Phase = "cancelled"
		f.state.AuthURL = ""
		f.state.Plans = nil
		f.state.ErrorCode = ""
		f.state.ErrorMessage = ""
		f.endedAt = time.Now()
	}
	f.secretCode = ""
	drv := f.driver
	f.driver = nil
	cancel := f.cancelCtx
	f.broadcastLocked()
	f.mu.Unlock()

	if drv != nil {
		_ = drv.Close()
	}
	if cancel != nil {
		cancel()
	}
}

func (f *agySwitchFlow) onDriverEvent(ev agySwitchDriverEvent) {
	switch ev.Type {
	case "logged_out":
		if f.server != nil && f.server.store != nil {
			bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = f.server.store.UpsertAgyHostAuthState(bgCtx, f.ownerID, f.hostID, "", true, "signed_out")
			_, _ = f.server.store.PruneAgyHostPlaceholder(bgCtx, f.ownerID, f.hostID)
			cancel()
		}
		if f.server != nil {
			f.server.agyAuthProbe.invalidateHost(f.ownerID, f.hostID)
			f.server.agyQuota.evict(fmt.Sprintf("%d\x00%d", f.ownerID, f.hostID))
		}

	case "auth_url":
		validURL, err := validateAgySwitchAuthURL(strings.TrimSpace(ev.URL))
		if err != nil {
			f.fail("invalid_auth_url", "Antigravity CLI returned an untrusted or invalid sign-in URL")
			return
		}
		f.mu.Lock()
		if !f.isTerminalPhase(f.state.Phase) {
			f.state.AuthURL = validURL
			f.state.Phase = "awaiting_code"
			f.state.ErrorCode = ""
			f.state.ErrorMessage = ""
			f.broadcastLocked()
		}
		f.mu.Unlock()

	case "awaiting_plan":
		cleanPlans := make([]agySwitchPlanOption, 0, len(ev.Plans))
		for i, p := range ev.Plans {
			lbl := cleanPlanName(p.Label)
			if lbl == "" {
				lbl = strings.TrimSpace(p.Label)
			}
			if lbl == "" {
				continue
			}
			idx := p.Index
			if idx < 0 {
				idx = i
			}
			cleanPlans = append(cleanPlans, agySwitchPlanOption{Index: idx, Label: lbl})
		}
		if len(cleanPlans) == 0 {
			return
		}
		f.mu.Lock()
		if !f.isTerminalPhase(f.state.Phase) {
			f.state.Plans = cleanPlans
			f.state.Phase = "awaiting_plan"
			f.state.ErrorCode = ""
			f.state.ErrorMessage = ""
			f.broadcastLocked()
		}
		f.mu.Unlock()

	case "done":
		if ev.RC != 0 {
			f.fail("login_failed", fmt.Sprintf("Antigravity CLI exited with status %d", ev.RC))
			return
		}
		f.mu.Lock()
		if f.isTerminalPhase(f.state.Phase) || f.finalizing {
			f.mu.Unlock()
			return
		}
		f.finalizing = true
		f.state.Phase = "verifying"
		f.broadcastLocked()
		f.mu.Unlock()

		go f.finalizeSuccess()

	case "error":
		if ev.Code == "cancelled" {
			f.terminate(true)
			return
		}
		code := strings.TrimSpace(ev.Code)
		if code == "" {
			code = "login_failed"
		}
		f.fail(code, ev.Message)

	case "exit":
		f.mu.Lock()
		doneOrBusy := f.isTerminalPhase(f.state.Phase) || f.finalizing
		f.mu.Unlock()
		if !doneOrBusy {
			if ev.RC == 0 {
				f.onDriverEvent(agySwitchDriverEvent{Type: "done", RC: 0})
			} else {
				f.fail("login_failed", fmt.Sprintf("sign-in driver exited with status %d", ev.RC))
			}
		}
	}
}

func (f *agySwitchFlow) finalizeSuccess() {
	s := f.server
	finCtx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	// 1. Force-probe `agy login --status` to verify new_account and persist agy_host_auth_state.
	s.agyAuthProbe.invalidateHost(f.ownerID, f.hostID)
	probe, hostAuth := s.probeAgyHostAuthForSwitch(finCtx, f.sess, "", 0, true)
	newAccount := ""
	if hostAuth != nil && !hostAuth.SignedOut {
		newAccount = cleanAgyEmail(hostAuth.ActiveEmail)
	}
	if newAccount == "" {
		f.fail("verify_failed", "sign-in completed but active Antigravity account could not be verified on this host")
		return
	}

	// 2. Fetch fresh quota for new_account (unlocked immediately by Batch 2 per-account cooldown).
	acctKey := agyAccountKey(newAccount)
	var fetchedQuota *quotaInfo
	if s.agySwitchOps != nil && s.agySwitchOps.fetchQuota != nil {
		if q, err := s.agySwitchOps.fetchQuota(finCtx, f.sess, acctKey); err == nil && q.Known {
			q.Account = newAccount
			fetchedQuota = &q
		}
	} else {
		q, _, _, err := s.readAgyQuotaOnDemandForAccount(finCtx, f.sess, acctKey, nil)
		if err == nil && q.Known {
			q.Account = newAccount
			fetchedQuota = &q
		} else if cached := s.cachedAgyQuotaForAccount(finCtx, f.ownerID, f.hostID, acctKey); cached.Known {
			cached.Account = newAccount
			fetchedQuota = &cached
		}
	}

	// 3. List open agy sessions on hostID annotated with bound_account, filtering
	//    out sessions already confirmed on new_account so the UI can highlight
	//    old-account sessions ready for safe batch restart.
	allSessions := s.listAgySwitchCandidateSessions(finCtx, f.ownerID, f.hostID, probe, hostAuth)
	sessions := make([]agySwitchCandidateSession, 0, len(allSessions))
	for _, cs := range allSessions {
		if cs.AccountState == "confirmed" && strings.EqualFold(cs.BoundAccount, newAccount) {
			continue
		}
		sessions = append(sessions, cs)
	}

	// 4. Audit agy.account_switch (ONLY host and new_account — NEVER code!) and mark completed.
	f.mu.Lock()
	if f.state.Phase == "cancelled" {
		f.mu.Unlock()
		return
	}
	auditReq := f.auditReq
	f.secretCode = ""
	f.state.Phase = "completed"
	f.state.AuthURL = ""
	f.state.Plans = nil
	f.state.NewAccount = newAccount
	f.state.Quota = fetchedQuota
	sessionsCopy := sessions
	f.state.Sessions = &sessionsCopy
	f.state.ErrorCode = ""
	f.state.ErrorMessage = ""
	f.endedAt = time.Now()
	drv := f.driver
	f.driver = nil
	cancelFlow := f.cancelCtx
	f.mu.Unlock()

	if auditReq != nil {
		f.auditOnce.Do(func() {
			s.audit(auditReq, "agy.account_switch", f.hostName, map[string]any{
				"host":        f.hostName,
				"new_account": newAccount,
			})
		})
	}

	f.mu.Lock()
	f.broadcastLocked()
	f.mu.Unlock()

	if drv != nil {
		_ = drv.Close()
	}
	if cancelFlow != nil {
		cancelFlow()
	}
}

// agySwitchManager tracks in-flight and recently ended guided account switch
// flows per (ownerID, hostID).
type agySwitchManager struct {
	mu       sync.Mutex
	byID     map[string]*agySwitchFlow
	byTarget map[[2]int64]*agySwitchFlow
}

func (m *agySwitchManager) pruneLocked(now time.Time) {
	if len(m.byID) == 0 {
		return
	}
	for id, fl := range m.byID {
		fl.mu.Lock()
		expired := (!fl.endedAt.IsZero() && now.Sub(fl.endedAt) > agySwitchFlowRetainTTL) ||
			(fl.endedAt.IsZero() && now.After(fl.expiresAt.Add(time.Minute)))
		fl.mu.Unlock()
		if expired {
			delete(m.byID, id)
			key := [2]int64{fl.ownerID, fl.hostID}
			if m.byTarget[key] == fl {
				delete(m.byTarget, key)
			}
		}
	}
}

func (m *agySwitchManager) register(fl *agySwitchFlow) *agySwitchFlow {
	key := [2]int64{fl.ownerID, fl.hostID}
	now := time.Now()
	m.mu.Lock()
	m.pruneLocked(now)
	if m.byID == nil {
		m.byID = map[string]*agySwitchFlow{}
	}
	if m.byTarget == nil {
		m.byTarget = map[[2]int64]*agySwitchFlow{}
	}
	prev := m.byTarget[key]
	if len(m.byID) >= agySwitchFlowMapCap {
		// Evict oldest ended flows first.
		for id, f := range m.byID {
			f.mu.Lock()
			ended := !f.endedAt.IsZero()
			f.mu.Unlock()
			if ended {
				delete(m.byID, id)
			}
		}
	}
	m.byID[fl.state.FlowID] = fl
	m.byTarget[key] = fl
	m.mu.Unlock()
	return prev
}

func (m *agySwitchManager) lookup(ownerID, hostID int64, flowID string) *agySwitchFlow {
	if flowID == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	fl := m.byID[flowID]
	if fl == nil || fl.ownerID != ownerID || fl.hostID != hostID {
		return nil
	}
	return fl
}

func (m *agySwitchManager) cancelUser(ownerID int64) {
	m.mu.Lock()
	var list []*agySwitchFlow
	for id, fl := range m.byID {
		if fl.ownerID == ownerID {
			list = append(list, fl)
			delete(m.byID, id)
			key := [2]int64{fl.ownerID, fl.hostID}
			if m.byTarget[key] == fl {
				delete(m.byTarget, key)
			}
		}
	}
	m.mu.Unlock()
	for _, fl := range list {
		fl.terminate(true)
	}
}

func (m *agySwitchManager) shutdown() {
	m.mu.Lock()
	var list []*agySwitchFlow
	for _, fl := range m.byID {
		list = append(list, fl)
	}
	m.byID = nil
	m.byTarget = nil
	m.mu.Unlock()
	for _, fl := range list {
		fl.terminate(true)
	}
}

// Host session lookup, auth probing, and candidate session enumeration --------

func (s *Server) findOnlineSessionForHost(ctx context.Context, ownerID, hostID int64) *term.Session {
	if s.terms != nil {
		for _, sess := range s.terms.Running(ownerID, hostID) {
			if sess != nil && sess.State() == term.StateRunning && (s.agySwitchOps != nil || s.sshClientForAgySession(ctx, sess) != nil) {
				return sess
			}
		}
	}
	if s.observer != nil {
		for _, info := range s.observer.ListObservedInfos(ownerID) {
			if info.HostID != hostID || info.State != term.StateRunning {
				continue
			}
			if sess, err := s.resolveWorkSession(ownerID, info.ID); err == nil && sess != nil && sess.State() == term.StateRunning {
				if s.agySwitchOps != nil || s.sshClientForAgySession(ctx, sess) != nil {
					return sess
				}
			}
		}
	}
	return nil
}

func (s *Server) probeAgyHostAuthForSwitch(ctx context.Context, sess *term.Session, sid string, hintPID int64, force bool) (*agyHostProbeResult, *store.AgyHostAuthState) {
	if s.agySwitchOps != nil && s.agySwitchOps.probeHostAuth != nil {
		return s.agySwitchOps.probeHostAuth(ctx, sess, sid, hintPID, force)
	}
	return s.probeAgyHostAuth(ctx, sess, sid, hintPID, force)
}

func agySwitchTransportFor(sess *term.Session, pane, agyTransport string) string {
	if agyTransport == persistACP || (sess != nil && sess.CurrentPersistence() == persistACP) || pane == persistACP {
		return persistACP
	}
	if sess != nil {
		switch sess.CurrentPersistence() {
		case store.PersistTmux:
			return "tmux"
		case store.PersistHerdr:
			return "herdr"
		}
	}
	if restartTmuxPaneRE.MatchString(pane) {
		return "tmux"
	}
	return "herdr"
}

// listAgySwitchCandidateSessions enumerates all currently open Antigravity
// sessions on (ownerID, hostID) across herdr, tmux, and ACP, annotated with
// each session's confirmed/unknown account identity and idle/busy state.
func (s *Server) listAgySwitchCandidateSessions(
	ctx context.Context,
	ownerID, hostID int64,
	hostProbe *agyHostProbeResult,
	hostAuth *store.AgyHostAuthState,
) []agySwitchCandidateSession {
	out := make([]agySwitchCandidateSession, 0)
	merged := s.listMergedSessions(ownerID)

	sharedActiveTurns := 0
	if hostProbe != nil && hostProbe.SharedActiveTurns > 0 {
		sharedActiveTurns = hostProbe.SharedActiveTurns
	}

	type seenKey struct {
		workSessID string
		pane       string
		sid        string
	}
	seen := map[seenKey]bool{}

	addCandidate := func(sess *term.Session, pane, transport, sid, title, cwd string, metaTurnActive bool, metaSubagents, metaBgCmds int) {
		pane = strings.TrimSpace(pane)
		sid = strings.TrimSpace(sid)
		if transport == persistACP && pane == "" {
			pane = persistACP
		}
		k := seenKey{workSessID: sess.ID, pane: pane, sid: strings.ToLower(sid)}
		if seen[k] {
			return
		}
		seen[k] = true

		turnActive, activeSubagents, bgCmds := s.inspectAgySessionBusyState(ctx, sess, pane, sid)
		if metaTurnActive {
			turnActive = true
		}
		if metaSubagents > activeSubagents {
			activeSubagents = metaSubagents
		}
		if metaBgCmds > bgCmds {
			bgCmds = metaBgCmds
		}

		accountState := "unknown"
		boundAccount := ""
		sharedServer := false
		sessSharedTurns := sharedActiveTurns

		if sid != "" && convoUUID.MatchString(sid) {
			hintPID, _, _, resolvedPane := s.resolveAgySessionPIDHint(sess, sid, pane)
			var sessProbe *agyHostProbeResult
			if s.agySwitchOps != nil && s.agySwitchOps.probeHostAuth != nil {
				sessProbe, _ = s.agySwitchOps.probeHostAuth(ctx, sess, sid, hintPID, false)
			} else if sess.State() == term.StateRunning && s.sshClientForAgySession(ctx, sess) != nil {
				sessProbe, _ = s.probeAgyHostAuth(ctx, sess, sid, hintPID, false)
			}
			accountState, boundAccount, sharedServer, _ = s.resolveAgySessionAccount(ctx, sess, sid, resolvedPane, sessProbe, hostAuth)
			if sessProbe != nil && sessProbe.SharedActiveTurns > sessSharedTurns {
				sessSharedTurns = sessProbe.SharedActiveTurns
			}
		}
		if s.restartOps != nil && s.restartOps.agySharedServerInfo != nil {
			sh, shTurns := s.restartOps.agySharedServerInfo(ctx, sess, sid)
			if sh {
				sharedServer = true
			}
			if shTurns > sessSharedTurns {
				sessSharedTurns = shTurns
			}
		}

		idle := !turnActive && activeSubagents == 0 && bgCmds == 0 && accountState == "confirmed" && (!sharedServer || sessSharedTurns == 0)

		out = append(out, agySwitchCandidateSession{
			WorkSessionID:   sess.ID,
			Pane:            pane,
			Transport:       transport,
			AgySID:          sid,
			Title:           title,
			CWD:             cwd,
			BoundAccount:    boundAccount,
			AccountState:    accountState,
			Idle:            idle,
			TurnActive:      turnActive,
			ActiveSubagents: activeSubagents,
			BgCmds:          bgCmds,
			SharedServer:    sharedServer,
		})
	}

	for _, info := range merged {
		if info.HostID != hostID || info.State != term.StateRunning {
			continue
		}
		sess, err := s.resolveWorkSession(ownerID, info.ID)
		if err != nil || sess == nil {
			continue
		}

		hadMetaWorkspaces := false
		if len(info.Meta) > 0 {
			var sum herdrSummary
			if json.Unmarshal(info.Meta, &sum) == nil && len(sum.Workspaces) > 0 {
				hadMetaWorkspaces = true
				for _, ws := range sum.Workspaces {
					for _, ag := range ws.Agents {
						if ag.Exited || strings.EqualFold(ag.Status, "exited") {
							continue
						}
						if !isAgyAgent(ag.Agent) && ag.AgyTransport != persistACP {
							continue
						}
						pane := strings.TrimSpace(ag.PaneID)
						tr := agySwitchTransportFor(sess, pane, ag.AgyTransport)
						if tr == persistACP && pane == "" {
							pane = persistACP
						}
						sid := strings.TrimSpace(ag.Session)
						if sid == "" && tr == persistACP && sess.IdentityTuple != nil {
							sid = strings.TrimSpace(sess.IdentityTuple.SessionID)
						}
						if sid == "" {
							if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
								st.mu.Lock()
								if (st.agent == "" || st.agent == "agy") && convoUUID.MatchString(st.sid) {
									sid = st.sid
								}
								st.mu.Unlock()
							}
						}
						title := strings.TrimSpace(ag.Title)
						if title == "" {
							title = strings.TrimSpace(ag.Name)
						}
						if title == "" {
							title = strings.TrimSpace(info.DisplayName)
						}
						if title == "" {
							title = strings.TrimSpace(info.Title)
						}
						metaBusy := ag.Status == herdr.StatusWorking || ag.Status == "busy" ||
							ag.Status == herdr.StatusBlocked || strings.HasPrefix(ag.Status, "waiting:")
						metaSub := 0
						if ag.Bg == "running" {
							metaSub = ag.BgN
							if metaSub <= 0 {
								metaSub = 1
							}
						}
						addCandidate(sess, pane, tr, sid, title, strings.TrimSpace(ag.Cwd), metaBusy, metaSub, ag.BgCmds)
					}
				}
			}
		}

		// ACP session without published Meta yet: inspect IdentityTuple + observer snapshot.
		if !hadMetaWorkspaces && sess.CurrentPersistence() == persistACP && sess.IdentityTuple != nil {
			acpSID := strings.TrimSpace(sess.IdentityTuple.SessionID)
			if acpSID != "" {
				title := strings.TrimSpace(info.DisplayName)
				cwd := ""
				metaBusy := false
				if s.observer != nil {
					if snap, ok := s.observer.GetACPSnap(ownerID, hostID, acpSID); ok {
						if strings.TrimSpace(snap.Label) != "" {
							title = strings.TrimSpace(snap.Label)
						}
						cwd = strings.TrimSpace(snap.CWD)
						if snap.Phase == "streaming" || snap.Phase == "draining" || len(snap.PendingPermissions) > 0 {
							metaBusy = true
						}
					}
				}
				addCandidate(sess, persistACP, persistACP, acpSID, title, cwd, metaBusy, 0, 0)
			}
		}

		// Fallback when Meta had no workspaces (e.g. direct convo state in tests):
		if !hadMetaWorkspaces {
			s.convos.mu.Lock()
			var convList []*convoState
			prefix := sess.ID + "\x00"
			for k, st := range s.convos.m {
				if k == sess.ID || strings.HasPrefix(k, prefix) {
					convList = append(convList, st)
				}
			}
			s.convos.mu.Unlock()
			for _, st := range convList {
				st.mu.Lock()
				ag, sid, pane := st.agent, st.sid, st.pane
				st.mu.Unlock()
				if ag != "agy" || !convoUUID.MatchString(sid) {
					continue
				}
				tr := agySwitchTransportFor(sess, pane, "")
				addCandidate(sess, pane, tr, sid, strings.TrimSpace(info.Title), "", false, 0, 0)
			}
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].WorkSessionID != out[j].WorkSessionID {
			return out[i].WorkSessionID < out[j].WorkSessionID
		}
		if out[i].Pane != out[j].Pane {
			return out[i].Pane < out[j].Pane
		}
		return out[i].AgySID < out[j].AgySID
	})
	return out
}

// HTTP Handlers --------------------------------------------------------------

// GET /api/hosts/{id}/agy-switch/preview
func (s *Server) apiAgySwitchPreview(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	sess := s.findOnlineSessionForHost(r.Context(), u.ID, h.ID)
	if sess == nil {
		writeError(w, http.StatusConflict, "host_offline", "host has no online terminal session")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	probe, hostAuth := s.probeAgyHostAuthForSwitch(ctx, sess, "", 0, false)
	currentAccount := ""
	signedOut := false
	if hostAuth != nil {
		currentAccount = cleanAgyEmail(hostAuth.ActiveEmail)
		signedOut = hostAuth.SignedOut
	}
	if probe != nil && probe.TokenSig == "signed_out" {
		signedOut = true
		currentAccount = ""
	}
	sharedRunning := probe != nil && probe.SharedServer
	sharedActiveTurns := 0
	if probe != nil && probe.SharedActiveTurns > 0 {
		sharedActiveTurns = probe.SharedActiveTurns
	}

	sessions := s.listAgySwitchCandidateSessions(ctx, u.ID, h.ID, probe, hostAuth)
	for _, cs := range sessions {
		if cs.SharedServer {
			sharedRunning = true
		}
	}
	if s.restartOps != nil && s.restartOps.agySharedServerInfo != nil {
		sh, shTurns := s.restartOps.agySharedServerInfo(ctx, sess, "")
		if sh {
			sharedRunning = true
		}
		if shTurns > sharedActiveTurns {
			sharedActiveTurns = shTurns
		}
	}

	var tmpQ quotaInfo
	tmpQ.Account = currentAccount
	s.populateAgyOtherAccounts(ctx, u.ID, &tmpQ)

	writeJSON(w, http.StatusOK, agySwitchPreviewResponse{
		HostID:                  h.ID,
		HostName:                h.Name,
		CurrentAccount:          currentAccount,
		SignedOut:               signedOut,
		SharedServerRunning:     sharedRunning,
		SharedServerActiveTurns: sharedActiveTurns,
		Sessions:                sessions,
		OtherAccounts:           tmpQ.OtherAccounts,
	})
}

// POST /api/hosts/{id}/agy-switch/start
func (s *Server) apiAgySwitchStart(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	sess := s.findOnlineSessionForHost(r.Context(), u.ID, h.ID)
	if sess == nil {
		writeError(w, http.StatusConflict, "host_offline", "host has no online terminal session")
		return
	}

	previousAccount := ""
	if s.store != nil {
		if st, err := s.store.GetAgyHostAuthState(r.Context(), u.ID, h.ID); err == nil && st != nil && !st.SignedOut {
			previousAccount = cleanAgyEmail(st.ActiveEmail)
		}
	}

	now := time.Now()
	flowCtx, flowCancel := context.WithTimeout(context.Background(), agySwitchFlowMaxLifetime)
	fl := &agySwitchFlow{
		ownerID:  u.ID,
		hostID:   h.ID,
		hostName: h.Name,
		sess:     sess,
		state: agySwitchFlowState{
			FlowID:          randomAgySwitchFlowID(),
			Phase:           "starting",
			PreviousAccount: previousAccount,
		},
		ctx:       flowCtx,
		cancelCtx: flowCancel,
		createdAt: now,
		expiresAt: now.Add(agySwitchFlowMaxLifetime),
		notifyCh:  make(chan struct{}),
		server:    s,
	}

	if prev := s.agySwitches.register(fl); prev != nil {
		prev.terminate(true)
	}

	var drv agySwitchDriverHandle
	var err error
	if s.agySwitchOps != nil && s.agySwitchOps.launchDriver != nil {
		drv, err = s.agySwitchOps.launchDriver(flowCtx, sess, fl.onDriverEvent)
	} else {
		client := s.sshClientForAgySession(r.Context(), sess)
		drv, err = launchSSHAgySwitchDriver(flowCtx, client, fl.onDriverEvent)
	}
	if err != nil {
		fl.fail("host_error", err.Error())
		writeJSON(w, http.StatusOK, fl.snapshot())
		return
	}

	fl.mu.Lock()
	if fl.isTerminalPhase(fl.state.Phase) {
		fl.mu.Unlock()
		_ = drv.Close()
		writeJSON(w, http.StatusOK, fl.snapshot())
		return
	}
	fl.driver = drv
	fl.mu.Unlock()

	// Enforce hard lifetime cleanup even if client never calls /cancel.
	go func() {
		<-flowCtx.Done()
		fl.mu.Lock()
		isTerm := fl.isTerminalPhase(fl.state.Phase) || fl.finalizing
		fl.mu.Unlock()
		if !isTerm {
			fl.fail("timeout", "sign-in flow timed out")
		}
	}()

	waitDur := agySwitchStartWait
	if s.agySwitchOps != nil && s.agySwitchOps.startWait > 0 {
		waitDur = s.agySwitchOps.startWait
	}
	snap := fl.waitFor(r.Context(), waitDur, func(st agySwitchFlowState) bool {
		return st.Phase != "starting"
	})
	writeJSON(w, http.StatusOK, snap)
}

// GET /api/hosts/{id}/agy-switch/status?flow_id=<flow_id>
func (s *Server) apiAgySwitchStatus(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	flowID := strings.TrimSpace(r.URL.Query().Get("flow_id"))
	fl := s.agySwitches.lookup(u.ID, h.ID, flowID)
	if fl == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such sign-in flow")
		return
	}
	writeJSON(w, http.StatusOK, fl.snapshot())
}

// POST /api/hosts/{id}/agy-switch/submit
func (s *Server) apiAgySwitchSubmit(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	var b agySwitchSubmitRequest
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON request body")
		return
	}
	fl := s.agySwitches.lookup(u.ID, h.ID, strings.TrimSpace(b.FlowID))
	if fl == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such sign-in flow")
		return
	}

	// Capture a detached request clone solely for s.audit metadata (user/IP) so
	// audit succeeds cleanly when finalizeSuccess completes. NEVER store b.Code!
	auditReq := r.Clone(context.WithoutCancel(r.Context()))

	fl.mu.Lock()
	phase := fl.state.Phase
	drv := fl.driver
	planCount := len(fl.state.Plans)
	if drv == nil {
		fl.mu.Unlock()
		writeError(w, http.StatusConflict, "invalid_state", "sign-in flow is no longer active")
		return
	}

	switch phase {
	case "awaiting_code":
		code, valid := validateAgySwitchCode(b.Code)
		if !valid {
			fl.mu.Unlock()
			writeError(w, http.StatusBadRequest, "bad_request", "a valid single-line authorization code or callback URL is required")
			return
		}
		fl.secretCode = code
		fl.auditReq = auditReq
		fl.state.Phase = "verifying"
		fl.state.ErrorCode = ""
		fl.state.ErrorMessage = ""
		fl.broadcastLocked()
		fl.mu.Unlock()

		if err := drv.SendCode(code); err != nil {
			fl.fail("host_error", "could not send authorization code to host")
			writeJSON(w, http.StatusOK, fl.snapshot())
			return
		}
		waitDur := agySwitchSubmitCodeWait
		if s.agySwitchOps != nil && s.agySwitchOps.submitWait > 0 {
			waitDur = s.agySwitchOps.submitWait
		}
		snap := fl.waitFor(r.Context(), waitDur, func(st agySwitchFlowState) bool {
			return st.Phase == "awaiting_plan" || st.Phase == "completed" || st.Phase == "failed" || st.Phase == "cancelled"
		})
		writeJSON(w, http.StatusOK, snap)
		return

	case "awaiting_plan":
		if b.PlanIndex == nil || *b.PlanIndex < 0 || (planCount > 0 && *b.PlanIndex >= planCount) {
			fl.mu.Unlock()
			writeError(w, http.StatusBadRequest, "bad_request", "a valid plan_index is required")
			return
		}
		idx := *b.PlanIndex
		fl.auditReq = auditReq
		fl.state.Phase = "verifying"
		fl.state.ErrorCode = ""
		fl.state.ErrorMessage = ""
		fl.broadcastLocked()
		fl.mu.Unlock()

		if err := drv.SendPlan(idx); err != nil {
			fl.fail("host_error", "could not send plan selection to host")
			writeJSON(w, http.StatusOK, fl.snapshot())
			return
		}
		waitDur := agySwitchSubmitPlanWait
		if s.agySwitchOps != nil && s.agySwitchOps.planWait > 0 {
			waitDur = s.agySwitchOps.planWait
		}
		snap := fl.waitFor(r.Context(), waitDur, func(st agySwitchFlowState) bool {
			return st.Phase == "completed" || st.Phase == "failed" || st.Phase == "cancelled"
		})
		writeJSON(w, http.StatusOK, snap)
		return

	default:
		fl.mu.Unlock()
		writeError(w, http.StatusConflict, "invalid_state", "sign-in flow is not awaiting input")
		return
	}
}

// POST /api/hosts/{id}/agy-switch/cancel
func (s *Server) apiAgySwitchCancel(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	var b agySwitchCancelRequest
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON request body")
		return
	}
	fl := s.agySwitches.lookup(u.ID, h.ID, strings.TrimSpace(b.FlowID))
	if fl == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such sign-in flow")
		return
	}

	fl.terminate(true)

	// Re-probe live `agy login --status` so agy_host_auth_state reflects true
	// host state (e.g. signed_out: true after agy logout ran).
	if sess := s.findOnlineSessionForHost(r.Context(), u.ID, h.ID); sess != nil {
		pctx, pcancel := context.WithTimeout(r.Context(), 10*time.Second)
		s.agyAuthProbe.invalidateHost(u.ID, h.ID)
		_, _ = s.probeAgyHostAuthForSwitch(pctx, sess, "", 0, true)
		pcancel()
	}

	writeJSON(w, http.StatusOK, fl.snapshot())
}

// agyMemResponseWriter is a lightweight httptest-free ResponseWriter used by
// apiAgySwitchBatchRestart to invoke restartAgentForSession per target.
type agyMemResponseWriter struct {
	hdr    http.Header
	status int
	buf    bytes.Buffer
}

func (m *agyMemResponseWriter) Header() http.Header {
	if m.hdr == nil {
		m.hdr = http.Header{}
	}
	return m.hdr
}

func (m *agyMemResponseWriter) WriteHeader(code int) {
	if m.status == 0 {
		m.status = code
	}
}

func (m *agyMemResponseWriter) Write(p []byte) (int, error) {
	if m.status == 0 {
		m.status = http.StatusOK
	}
	return m.buf.Write(p)
}

// POST /api/hosts/{id}/agy-switch/batch-restart
func (s *Server) apiAgySwitchBatchRestart(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)

	var b agyBatchRestartRequest
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON request body")
		return
	}
	if len(b.Targets) < 1 || len(b.Targets) > agySwitchBatchMaxTargets {
		writeError(w, http.StatusBadRequest, "bad_request", "targets must contain between 1 and 32 sessions")
		return
	}

	hostSess := s.findOnlineSessionForHost(r.Context(), u.ID, h.ID)
	if hostSess == nil {
		writeError(w, http.StatusConflict, "host_offline", "host has no online terminal session")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*restartActionTimeout)
	defer cancel()

	// Verify the host is signed in to an identifiable account (and matches
	// expected_host_account if provided) before touching any session.
	s.agyAuthProbe.invalidateHost(u.ID, h.ID)
	hostProbe, hostAuth := s.probeAgyHostAuthForSwitch(ctx, hostSess, "", 0, true)
	if (hostAuth != nil && hostAuth.SignedOut) || (hostProbe != nil && hostProbe.TokenSig == "signed_out") {
		writeError(w, http.StatusConflict, "signed_out", "Antigravity CLI is currently signed out on this host")
		return
	}
	hostActiveEmail := ""
	if hostAuth != nil {
		hostActiveEmail = cleanAgyEmail(hostAuth.ActiveEmail)
	}
	if hostAuth == nil || hostActiveEmail == "" {
		writeError(w, http.StatusConflict, "account_unknown", "could not determine the signed-in Antigravity account on this host")
		return
	}
	if expected := cleanAgyEmail(b.ExpectedHostAccount); expected != "" && !strings.EqualFold(hostActiveEmail, expected) {
		writeError(w, http.StatusConflict, "host_account_changed", "host Antigravity account has changed since confirmation")
		return
	}

	sharedServerAttempted := false
	sharedServerRestarted := false
	sharedServerRestartFailed := false
	useRealBudget := s.restartOps == nil || s.restartOps.graceTimeout == 0

	results := make([]agyBatchRestartResult, 0, len(b.Targets))
	for i, t := range b.Targets {
		workSessID := strings.TrimSpace(t.WorkSessionID)
		pane := strings.TrimSpace(t.Pane)
		agySID := strings.TrimSpace(t.AgySID)
		res := agyBatchRestartResult{
			WorkSessionID: workSessID,
			Pane:          pane,
			AgySID:        agySID,
		}
		if workSessID == "" || !convoUUID.MatchString(agySID) {
			res.ErrorCode = "bad_request"
			res.ErrorMessage = "invalid work_session_id or agy_sid"
			results = append(results, res)
			continue
		}

		// Budget and host-auth drift checks before starting subsequent targets.
		if i > 0 {
			if dl, ok := ctx.Deadline(); useRealBudget && ok && time.Until(dl) < 20*time.Second {
				res.ErrorCode = "batch_timeout"
				res.ErrorMessage = "batch time budget exhausted before restarting this session"
				results = append(results, res)
				continue
			}
			if s.store != nil {
				if curAuth, aerr := s.store.GetAgyHostAuthState(ctx, u.ID, h.ID); aerr == nil && curAuth != nil {
					if curAuth.SignedOut || !strings.EqualFold(cleanAgyEmail(curAuth.ActiveEmail), hostActiveEmail) {
						res.ErrorCode = "host_account_changed"
						res.ErrorMessage = "host Antigravity account changed during batch restart"
						results = append(results, res)
						continue
					}
				}
			}
		}

		sess, err := s.resolveWorkSession(u.ID, workSessID)
		if err != nil || sess == nil || sess.OwnerID != u.ID || sess.HostID != h.ID {
			res.ErrorCode = "not_found"
			res.ErrorMessage = "session not found on this host"
			results = append(results, res)
			continue
		}

		// Extra strict check 1: require confirmed session account identity
		// (never batch-restart an "unknown" identity session automatically).
		hintPID, _, _, resolvedPane := s.resolveAgySessionPIDHint(sess, agySID, pane)
		var sessProbe *agyHostProbeResult
		var latestHostAuth *store.AgyHostAuthState
		if s.agySwitchOps != nil && s.agySwitchOps.probeHostAuth != nil {
			sessProbe, latestHostAuth = s.agySwitchOps.probeHostAuth(ctx, sess, agySID, hintPID, false)
		} else {
			sessProbe, latestHostAuth = s.probeAgyHostAuth(ctx, sess, agySID, hintPID, false)
		}
		if (latestHostAuth != nil && (latestHostAuth.SignedOut || !strings.EqualFold(cleanAgyEmail(latestHostAuth.ActiveEmail), hostActiveEmail))) ||
			(sessProbe != nil && sessProbe.TokenSig != "" && latestHostAuth != nil && latestHostAuth.TokenSig != "" && sessProbe.TokenSig != latestHostAuth.TokenSig) {
			res.ErrorCode = "host_account_changed"
			res.ErrorMessage = "host Antigravity account changed during batch restart"
			results = append(results, res)
			continue
		}
		effHostAuth := hostAuth
		if latestHostAuth != nil {
			effHostAuth = latestHostAuth
		}
		acctState, boundEmail, sharedServer, _ := s.resolveAgySessionAccount(ctx, sess, agySID, resolvedPane, sessProbe, effHostAuth)
		if acctState != "confirmed" {
			res.ErrorCode = "unknown_account"
			res.ErrorMessage = "session account identity is unknown; automatic restart skipped"
			results = append(results, res)
			continue
		}
		// If the session is already confirmed on the host's active account, skip
		// restarting it and report OK.
		if strings.EqualFold(boundEmail, hostActiveEmail) {
			res.OK = true
			results = append(results, res)
			continue
		}

		// Extra strict check 2: lazily handle shared server only when an eligible
		// target actually attaches to the shared server.
		if s.restartOps != nil && s.restartOps.agySharedServerInfo != nil {
			if sh, _ := s.restartOps.agySharedServerInfo(ctx, sess, agySID); sh {
				sharedServer = true
			}
		}
		if sharedServer {
			if !b.RestartSharedServer {
				res.ErrorCode = "shared_server"
				res.ErrorMessage = "session uses a shared agy server that was not restarted"
				results = append(results, res)
				continue
			}
			if !sharedServerAttempted {
				if busy, _ := s.checkAgyRestartIdleGuard(ctx, sess, pane, agySID, true); busy {
					res.SkippedBusy = true
					res.ErrorCode = "agent_busy_confirm"
					res.ErrorMessage = "Antigravity session has active work; automatic restart skipped"
					results = append(results, res)
					continue
				}
				freshProbe := hostProbe
				if i > 0 && s.agySwitchOps == nil {
					if fp, _ := s.probeAgyHostAuthForSwitch(ctx, hostSess, "", 0, true); fp != nil {
						freshProbe = fp
					}
				}
				haveSharedProbe := freshProbe != nil || sessProbe != nil || (s.restartOps != nil && s.restartOps.agySharedServerInfo != nil)
				sharedActiveTurns := 0
				if freshProbe != nil && freshProbe.SharedActiveTurns > 0 {
					sharedActiveTurns = freshProbe.SharedActiveTurns
				}
				if sessProbe != nil && sessProbe.SharedActiveTurns > sharedActiveTurns {
					sharedActiveTurns = sessProbe.SharedActiveTurns
				}
				if s.restartOps != nil && s.restartOps.agySharedServerInfo != nil {
					_, shTurns := s.restartOps.agySharedServerInfo(ctx, hostSess, "")
					if shTurns > sharedActiveTurns {
						sharedActiveTurns = shTurns
					}
				}
				if !haveSharedProbe || sharedActiveTurns > 0 {
					res.SkippedBusy = true
					res.ErrorCode = "agent_busy_confirm"
					res.ErrorMessage = "shared Antigravity server has active turns; automatic restart skipped"
					results = append(results, res)
					continue
				}
				sharedServerAttempted = true
				if err := s.restartAgySharedServer(ctx, hostSess); err == nil {
					sharedServerRestarted = true
				} else {
					sharedServerRestartFailed = true
				}
			}
			if sharedServerRestartFailed || !sharedServerRestarted {
				res.ErrorCode = "shared_server_restart_failed"
				res.ErrorMessage = "failed to restart shared Antigravity server"
				results = append(results, res)
				continue
			}
		}

		// Invoke the internal restart path with RequireIdle=true and RestartSharedServer=false.
		rec := &agyMemResponseWriter{}
		subReq := r.Clone(ctx)
		subReq.SetPathValue("id", sess.ID)
		s.restartAgentForSession(ctx, rec, subReq, sess, restartAgentRequest{
			Pane:                   pane,
			Kind:                   "agy",
			Session:                agySID,
			RequireIdle:            true,
			RestartSharedServer:    false,
			sharedServerPreRestart: sharedServerRestarted,
		})

		if rec.status == http.StatusOK {
			res.OK = true
		} else {
			var errBody struct {
				Error   string         `json:"error"`
				Message string         `json:"message"`
				Extra   map[string]any `json:"extra"`
			}
			_ = json.Unmarshal(rec.buf.Bytes(), &errBody)
			if errBody.Error == "agent_busy_confirm" {
				turnBusy, _ := errBody.Extra["turn_active"].(bool)
				subCnt, _ := errBody.Extra["active_subagents"].(float64)
				bgCnt, _ := errBody.Extra["bg_cmds"].(float64)
				shSrv, _ := errBody.Extra["shared_server"].(bool)
				if shSrv && !turnBusy && subCnt == 0 && bgCnt == 0 {
					res.ErrorCode = "shared_server"
					res.ErrorMessage = errBody.Message
				} else {
					res.SkippedBusy = true
					res.ErrorCode = "agent_busy_confirm"
					res.ErrorMessage = errBody.Message
				}
			} else {
				if errBody.Error != "" {
					res.ErrorCode = errBody.Error
				} else {
					res.ErrorCode = "restart_failed"
				}
				res.ErrorMessage = errBody.Message
			}
		}
		results = append(results, res)
	}

	writeJSON(w, http.StatusOK, agyBatchRestartResponse{Results: results})
}
