package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	agyAuthProbeDebounce   = 15 * time.Second
	agyAuthProbeOutMax     = 4 << 10
	agyLoginStatusOutMax   = 4 << 10
	agyPendingLaunchTTL    = 90 * time.Second
	agyOtherAccountsMaxCap = 5
)

var (
	agyEmailStrictRE    = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)
	agyLoginEmailRE     = regexp.MustCompile(`(?i)Signed in as:?\s+([A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,})`)
	agyLoginSignedOutRE = regexp.MustCompile(`(?i)\bnot signed in\b`)
	agyHexHash16RE      = regexp.MustCompile(`^[0-9a-f]{1,32}$`)
)

func cleanAgyEmail(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 254 {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	if !agyEmailStrictRE.MatchString(s) {
		return ""
	}
	return s
}

func agyAccountKey(email string) string {
	e := cleanAgyEmail(email)
	if e == "" {
		return ""
	}
	return "acct:" + strings.ToLower(e)
}

func agyEmailFromAccountKey(accountKey string) string {
	if !strings.HasPrefix(accountKey, "acct:") {
		return ""
	}
	return cleanAgyEmail(strings.TrimPrefix(accountKey, "acct:"))
}

func agyMarkerHash(email string) string {
	e := strings.ToLower(cleanAgyEmail(email))
	if e == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(e))
	return hex.EncodeToString(sum[:8])
}

// parseAgyLoginStatus parses stdout/stderr of `agy login --status`.
// Returns ok=false when output has neither a recognizable email nor an explicit
// "not signed in" marker (e.g., WIF/ADC sessions without an email address or
// legacy test mocks).
func parseAgyLoginStatus(raw []byte) (email string, signedOut bool, ok bool) {
	if m := agyLoginEmailRE.FindSubmatch(raw); len(m) >= 2 {
		if e := cleanAgyEmail(string(m[1])); e != "" {
			return e, false, true
		}
	}
	if agyLoginSignedOutRE.Match(raw) {
		return "", true, true
	}
	return "", false, false
}

// agyHostProbeResult is the non-secret metadata snapshot returned by
// agyHostAuthProbeCommand. It never reads or transmits any credential file
// contents — only stat(2) regular-file metadata (size + mtime) and /proc
// process metadata for the user's own Antigravity processes.
type agyHostProbeResult struct {
	DirExists         bool   `json:"dir_exists"`
	Initialized       bool   `json:"initialized"`
	TokenSig          string `json:"token_sig"`
	MaxTokenMtime     int64  `json:"max_token_mtime"`
	LoginFlagMtime    int64  `json:"login_flag_mtime"`
	AuthPID           int64  `json:"auth_pid"`
	StartTicks        int64  `json:"start_ticks"`
	ProcStartUnix     int64  `json:"proc_start_unix"`
	SharedServer      bool   `json:"shared_server"`
	SharedActiveTurns int    `json:"shared_active_turns"`
}

const agyHostAuthProbePy = `import json, os, stat, sys

sid = sys.argv[1].lower()
try:
    hint_pid = int(sys.argv[2]) if len(sys.argv) > 2 and sys.argv[2] else 0
except Exception:
    hint_pid = 0

home = os.path.expanduser('~')
base = os.path.join(home, '.gemini', 'antigravity-cli')
res = {
    'dir_exists': False,
    'initialized': False,
    'token_sig': '',
    'max_token_mtime': 0,
    'login_flag_mtime': 0,
    'auth_pid': 0,
    'start_ticks': 0,
    'proc_start_unix': 0,
    'shared_server': False,
    'shared_active_turns': 0,
}

if not os.path.isdir(base):
    sys.stdout.write(json.dumps(res))
    sys.exit(0)

res['dir_exists'] = True
init = (
    os.path.isdir(os.path.join(base, 'conversations'))
    or os.path.isfile(os.path.join(base, 'installation_id'))
    or os.path.isdir(os.path.join(base, 'brain'))
)
res['initialized'] = bool(init)

tok_names = (
    'antigravity-oauth-token',
    'antigravity-oauth-token-unified',
)
sig_parts = []
max_mt = 0
for name in tok_names:
    p = os.path.join(base, name)
    try:
        st = os.lstat(p)
        if stat.S_ISREG(st.st_mode) and st.st_size > 0:
            mt = int(st.st_mtime)
            sig_parts.append(f'{name}:{st.st_size}:{mt}')
            if mt > max_mt:
                max_mt = mt
    except Exception:
        pass

if sig_parts:
    flag_name = 'antigravity-oauth-token-unified-session'
    fp = os.path.join(base, flag_name)
    try:
        fst = os.lstat(fp)
        if stat.S_ISREG(fst.st_mode):
            fmt = int(fst.st_mtime)
            sig_parts.append(f'{flag_name}:{fst.st_size}:{fmt}')
            res['login_flag_mtime'] = fmt
    except Exception:
        pass
    res['token_sig'] = ','.join(sig_parts)
    res['max_token_mtime'] = max_mt
elif init:
    res['token_sig'] = 'signed_out'

uid = os.geteuid()
clk_tck = 100
try:
    v = os.sysconf('SC_CLK_TCK')
    if v > 0:
        clk_tck = v
except Exception:
    pass

btime = 0
try:
    with open('/proc/stat', 'r', encoding='utf-8', errors='replace') as f:
        for line in f:
            if line.startswith('btime '):
                btime = int(line.split()[1])
                break
except Exception:
    pass

def read_proc_meta(pid):
    pdir = f'/proc/{pid}'
    try:
        if os.stat(pdir).st_uid != uid:
            return None
        st_s = open(pdir + '/stat', 'rb').read().decode('utf-8', 'replace')
        rp = st_s.rfind(')')
        if rp < 0:
            return None
        parts = st_s[rp + 2:].split()
        if len(parts) < 20:
            return None
        ticks = int(parts[19])
        start_u = int(btime + ticks // clk_tck) if btime > 0 else 0
        raw_cmd = open(pdir + '/cmdline', 'rb').read()
        argv = [x.decode('utf-8', 'replace') for x in raw_cmd.split(b'\x00') if x]
        return ticks, start_u, argv
    except Exception:
        return None

def is_agy_argv(argv):
    if not argv:
        return False
    for tok in argv[:3]:
        b = os.path.basename(tok).lstrip('-').lower()
        if b in ('agy', 'antigravity', 'antigravity-cli'):
            return True
    return False

def is_agy_server_argv(argv):
    if not is_agy_argv(argv):
        return False
    for a in argv[1:]:
        if a == 'server' or a == '--server-daemon':
            return True
        if a == '--':
            break
    return False

def has_server_flag(argv):
    for a in argv[1:]:
        if a == '--server' or a.startswith('--server=') or a == '--attach':
            return True
        if a == '--':
            break
    return False

cli_server_lock = os.path.join(base, 'cli-server.lock')
pres_dir = os.path.join(base, 'presence')
sid_pres_lock = os.path.join(pres_dir, f'{sid}.lock') if sid else ''

server_pid = 0
server_ticks = 0
server_start_u = 0
server_pres_locks = set()
sid_holder_pid = 0
sid_holder_ticks = 0
sid_holder_start_u = 0
sid_holder_shared = False

if os.path.isdir('/proc'):
    for name in os.listdir('/proc'):
        if not name.isdigit():
            continue
        pid = int(name)
        meta = read_proc_meta(pid)
        if not meta:
            continue
        ticks, start_u, argv = meta
        if not is_agy_argv(argv):
            continue
        is_srv = is_agy_server_argv(argv)
        fd_dir = f'/proc/{pid}/fd'
        held_pres = set()
        holds_cli_lock = False
        holds_sid_lock = False
        try:
            for fn in os.listdir(fd_dir):
                try:
                    tgt = os.readlink(os.path.join(fd_dir, fn))
                except Exception:
                    continue
                if tgt == cli_server_lock or tgt.endswith('/antigravity-cli/cli-server.lock'):
                    holds_cli_lock = True
                if tgt.startswith(pres_dir + '/') and tgt.endswith('.lock'):
                    held_pres.add(os.path.basename(tgt))
                    if sid_pres_lock and tgt == sid_pres_lock:
                        holds_sid_lock = True
        except Exception:
            pass
        if is_srv or holds_cli_lock:
            if server_pid == 0 or pid < server_pid:
                server_pid = pid
                server_ticks = ticks
                server_start_u = start_u
            server_pres_locks.update(held_pres)
        if sid and (holds_sid_lock or any(sid in a.lower() for a in argv[1:])):
            if is_srv or holds_cli_lock or has_server_flag(argv):
                sid_holder_shared = True
            if sid_holder_pid == 0 or (holds_sid_lock and not (is_srv or holds_cli_lock)):
                sid_holder_pid = pid
                sid_holder_ticks = ticks
                sid_holder_start_u = start_u

res['shared_active_turns'] = len(server_pres_locks)

if sid:
    hint_meta = read_proc_meta(hint_pid) if hint_pid > 0 else None
    hint_shared = bool(hint_meta and has_server_flag(hint_meta[2]))
    if (sid_holder_shared or hint_shared) and server_pid > 0:
        res['shared_server'] = True
        res['auth_pid'] = server_pid
        res['start_ticks'] = server_ticks
        res['proc_start_unix'] = server_start_u
    elif sid_holder_pid > 0:
        res['auth_pid'] = sid_holder_pid
        res['start_ticks'] = sid_holder_ticks
        res['proc_start_unix'] = sid_holder_start_u
        if sid_holder_shared:
            res['shared_server'] = True
    elif hint_meta:
        res['auth_pid'] = hint_pid
        res['start_ticks'] = hint_meta[0]
        res['proc_start_unix'] = hint_meta[1]
        if hint_shared:
            res['shared_server'] = True
elif server_pid > 0:
    res['shared_server'] = True
    res['auth_pid'] = server_pid
    res['start_ticks'] = server_ticks
    res['proc_start_unix'] = server_start_u

sys.stdout.write(json.dumps(res))
`

// agyHostAuthProbeCommand returns a fast, read-only command that inspects ONLY
// stat(2) metadata (never file contents) of ~/.gemini/antigravity-cli OAuth
// token files and /proc metadata for the user's Antigravity processes.
// Validated sid (UUID or empty) and numeric hintPID are shell-quoted.
func agyHostAuthProbeCommand(sid string, hintPID int64) string {
	sid = strings.TrimSpace(sid)
	if sid != "" && !convoUUID.MatchString(sid) {
		sid = ""
	}
	if hintPID < 0 {
		hintPID = 0
	}
	q := sshx.QuoteShell
	fallbackSh := `base="$HOME/.gemini/antigravity-cli"
if [ ! -d "$base" ]; then
  printf '{"dir_exists":false,"initialized":false,"token_sig":"","max_token_mtime":0,"login_flag_mtime":0,"auth_pid":0,"start_ticks":0,"proc_start_unix":0,"shared_server":false,"shared_active_turns":0}\n'
  exit 0
fi
init=false
if [ -d "$base/conversations" ] || [ -f "$base/installation_id" ] || [ -d "$base/brain" ]; then init=true; fi
sig=
max_mt=0
flag_mt=0
for n in antigravity-oauth-token antigravity-oauth-token-unified; do
  p="$base/$n"
  if [ ! -L "$p" ] && [ -f "$p" ] && [ -s "$p" ]; then
    sz=$(stat -c %s "$p" 2>/dev/null || stat -f %z "$p" 2>/dev/null || echo 1)
    mt=$(stat -c %Y "$p" 2>/dev/null || stat -f %m "$p" 2>/dev/null || echo 0)
    case "$mt" in ''|*[!0-9]*) mt=0;; esac
    [ "$mt" -gt "$max_mt" ] && max_mt=$mt
    [ -n "$sig" ] && sig="$sig,$n:$sz:$mt" || sig="$n:$sz:$mt"
  fi
done
if [ -n "$sig" ]; then
  fn=antigravity-oauth-token-unified-session
  fp="$base/$fn"
  if [ ! -L "$fp" ] && [ -f "$fp" ]; then
    fsz=$(stat -c %s "$fp" 2>/dev/null || stat -f %z "$fp" 2>/dev/null || echo 0)
    fmt=$(stat -c %Y "$fp" 2>/dev/null || stat -f %m "$fp" 2>/dev/null || echo 0)
    case "$fmt" in ''|*[!0-9]*) fmt=0;; esac
    flag_mt=$fmt
    sig="$sig,$fn:$fsz:$fmt"
  fi
elif [ "$init" = true ]; then
  sig=signed_out
fi
printf '{"dir_exists":true,"initialized":%s,"token_sig":"%s","max_token_mtime":%s,"login_flag_mtime":%s,"auth_pid":0,"start_ticks":0,"proc_start_unix":0,"shared_server":false,"shared_active_turns":0}\n' "$init" "$sig" "$max_mt" "$flag_mt"`
	script := `if command -v python3 >/dev/null 2>&1; then
  exec python3 -I -c ` + q(agyHostAuthProbePy) + ` "$1" "$2"
fi
` + fallbackSh
	return "sh -c " + q(script) + " corral " + q(sid) + " " + strconv.FormatInt(hintPID, 10)
}

// agyLoginStatusCommand invokes Antigravity CLI's own public `agy login --status`
// command without reading any credential file directly. Fixed script.
func agyLoginStatusCommand() string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
` + agentSupplementPathBody + `
command -v agy >/dev/null 2>&1 || exit 127
[ -d "$HOME/.gemini/antigravity-cli" ] || exit 0
AGY_CLI_DISABLE_AUTO_UPDATE=true exec agy login --status </dev/null 2>&1`
	return "sh -c " + sshx.QuoteShell(script)
}

// agyServerRestartCommand runs the fixed, allowlisted shared CLI server restart
// command when the user explicitly confirms `restart_shared_server: true`.
func agyServerRestartCommand() string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
` + agentSupplementPathBody + `
command -v agy >/dev/null 2>&1 || exit 127
AGY_CLI_DISABLE_AUTO_UPDATE=true exec agy server restart --force </dev/null >/dev/null 2>&1`
	return "sh -c " + sshx.QuoteShell(script)
}

// agyAuthProbeTracker debounces lightweight host auth probes and `agy login --status`
// checks per (owner, host) so repeated quota/subscription polls stay fast.
type agyAuthProbeTracker struct {
	mu              sync.Mutex
	probeByKey      map[string]agyCachedProbe
	lastLoginByHost map[string]time.Time
	inconclusiveSig map[string]string
	asyncInFlight   map[string]bool
}

type agyCachedProbe struct {
	res agyHostProbeResult
	at  time.Time
}

func (t *agyAuthProbeTracker) invalidateHost(ownerID, hostID int64) {
	prefix := fmt.Sprintf("%d\x00%d", ownerID, hostID)
	t.mu.Lock()
	defer t.mu.Unlock()
	for k := range t.probeByKey {
		if k == prefix || strings.HasPrefix(k, prefix+"\x00") {
			delete(t.probeByKey, k)
		}
	}
	delete(t.lastLoginByHost, prefix)
	delete(t.inconclusiveSig, prefix)
}

func (t *agyAuthProbeTracker) getCachedProbe(key string, now time.Time) (agyHostProbeResult, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ent, ok := t.probeByKey[key]; ok && now.Sub(ent.at) < agyAuthProbeDebounce {
		return ent.res, true
	}
	return agyHostProbeResult{}, false
}

func (t *agyAuthProbeTracker) setCachedProbe(key string, res agyHostProbeResult, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.probeByKey == nil {
		t.probeByKey = map[string]agyCachedProbe{}
	}
	if len(t.probeByKey) > 256 {
		for k, v := range t.probeByKey {
			if now.Sub(v.at) >= agyAuthProbeDebounce {
				delete(t.probeByKey, k)
			}
		}
	}
	t.probeByKey[key] = agyCachedProbe{res: res, at: now}
}

func (t *agyAuthProbeTracker) allowLoginCheck(hostKey, tokenSig string, now time.Time, force bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !force {
		if sig, ok := t.inconclusiveSig[hostKey]; ok && sig == tokenSig {
			return false
		}
		if last, ok := t.lastLoginByHost[hostKey]; ok && now.Sub(last) < agyAuthProbeDebounce {
			return false
		}
	}
	if t.lastLoginByHost == nil {
		t.lastLoginByHost = map[string]time.Time{}
	}
	t.lastLoginByHost[hostKey] = now
	return true
}

func (t *agyAuthProbeTracker) markInconclusive(hostKey, tokenSig string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.inconclusiveSig == nil {
		t.inconclusiveSig = map[string]string{}
	}
	t.inconclusiveSig[hostKey] = tokenSig
}

func (t *agyAuthProbeTracker) clearInconclusive(hostKey string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.inconclusiveSig, hostKey)
}

func (t *agyAuthProbeTracker) tryStartAsync(hostKey string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.asyncInFlight == nil {
		t.asyncInFlight = map[string]bool{}
	}
	if t.asyncInFlight[hostKey] {
		return false
	}
	t.asyncInFlight[hostKey] = true
	return true
}

func (t *agyAuthProbeTracker) finishAsync(hostKey string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.asyncInFlight, hostKey)
}

// agyPendingLaunchStore keeps short-lived (90s) launch/restart bindings so a
// session launched or restarted by Corral immediately binds to the host's
// verified active email with zero false mismatch lag.
type agyPendingLaunchStore struct {
	mu      sync.Mutex
	entries map[string]agyPendingLaunch
}

type agyPendingLaunch struct {
	email     string
	tokenSig  string
	expiresAt time.Time
}

func agyPendingSIDKey(ownerID, hostID int64, sid string) string {
	return fmt.Sprintf("sid:%d\x00%d\x00%s", ownerID, hostID, strings.ToLower(strings.TrimSpace(sid)))
}

func agyPendingPaneKey(ownerID, hostID int64, pane string) string {
	return fmt.Sprintf("pane:%d\x00%d\x00%s", ownerID, hostID, strings.TrimSpace(pane))
}

func (p *agyPendingLaunchStore) set(ownerID, hostID int64, sid, pane, email, tokenSig string, now time.Time) {
	email = cleanAgyEmail(email)
	if ownerID <= 0 || hostID <= 0 || email == "" {
		return
	}
	exp := now.Add(agyPendingLaunchTTL)
	entry := agyPendingLaunch{email: email, tokenSig: strings.TrimSpace(tokenSig), expiresAt: exp}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.entries == nil {
		p.entries = map[string]agyPendingLaunch{}
	}
	for k, e := range p.entries {
		if now.After(e.expiresAt) {
			delete(p.entries, k)
		}
	}
	sidTrim := strings.TrimSpace(sid)
	paneTrim := strings.TrimSpace(pane)
	if sidTrim != "" {
		p.entries[agyPendingSIDKey(ownerID, hostID, sidTrim)] = entry
	} else if paneTrim != "" && paneTrim != persistACP {
		p.entries[agyPendingPaneKey(ownerID, hostID, paneTrim)] = entry
	}
}

func (p *agyPendingLaunchStore) lookup(ownerID, hostID int64, sid, pane string, now time.Time, consume bool) (string, string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.entries) == 0 {
		return "", "", false
	}
	tryKey := func(k string) (string, string, bool) {
		e, ok := p.entries[k]
		if !ok {
			return "", "", false
		}
		if now.After(e.expiresAt) {
			delete(p.entries, k)
			return "", "", false
		}
		if consume {
			delete(p.entries, k)
		}
		return e.email, e.tokenSig, true
	}
	sidTrim := strings.TrimSpace(sid)
	paneTrim := strings.TrimSpace(pane)
	if sidTrim != "" {
		if email, sig, ok := tryKey(agyPendingSIDKey(ownerID, hostID, sidTrim)); ok {
			if consume && paneTrim != "" && paneTrim != persistACP {
				delete(p.entries, agyPendingPaneKey(ownerID, hostID, paneTrim))
			}
			return email, sig, true
		}
	}
	if paneTrim != "" && paneTrim != persistACP {
		if email, sig, ok := tryKey(agyPendingPaneKey(ownerID, hostID, paneTrim)); ok {
			return email, sig, true
		}
	}
	return "", "", false
}

// recordAgyLaunchBinding clears any stale old-PID binding for (ownerID, hostID, sid)
// and records a 90-second pending launch binding to the host's currently confirmed
// active email (when signed in).
func (s *Server) recordAgyLaunchBinding(ctx context.Context, ownerID, hostID int64, sid, pane string) {
	if s == nil || s.store == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	s.agyAuthProbe.invalidateHost(ownerID, hostID)
	if strings.TrimSpace(sid) != "" {
		dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.store.DeleteAgySessionAccount(dctx, ownerID, hostID, sid)
		dcancel()
	}
	rctx, rcancel := context.WithTimeout(ctx, 2*time.Second)
	st, err := s.store.GetAgyHostAuthState(rctx, ownerID, hostID)
	rcancel()
	if err != nil || st == nil || st.SignedOut || st.ActiveEmail == "" {
		return
	}
	s.agyPendingLaunch.set(ownerID, hostID, sid, pane, st.ActiveEmail, st.TokenSig, s.agyQuota.now())
}

func (s *Server) sshClientForAgySession(ctx context.Context, sess *term.Session) *ssh.Client {
	if sess == nil {
		return nil
	}
	if c := sess.Client(); c != nil {
		return c
	}
	if sess.CurrentPersistence() == persistACP {
		return s.ensureACPSessionClient(ctx, sess)
	}
	return nil
}

// probeAgyHostAuth runs the fast stat+/proc probe (debounced 15s unless force=true)
// and ONLY runs `agy login --status` when token_sig changed (or force=true) to
// keep agy_host_auth_state accurate with minimal host overhead.
func (s *Server) probeAgyHostAuth(ctx context.Context, sess *term.Session, sid string, hintPID int64, force bool) (*agyHostProbeResult, *store.AgyHostAuthState) {
	if s == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return nil, nil
	}
	ownerID, hostID := sess.OwnerID, sess.HostID
	var hostAuth *store.AgyHostAuthState
	if s.store != nil {
		if st, err := s.store.GetAgyHostAuthState(ctx, ownerID, hostID); err == nil {
			hostAuth = st
		}
	}
	if sess.State() != term.StateRunning {
		return nil, hostAuth
	}
	client := s.sshClientForAgySession(ctx, sess)
	if client == nil {
		return nil, hostAuth
	}

	now := s.agyQuota.now()
	hostKey := fmt.Sprintf("%d\x00%d", ownerID, hostID)
	probeKey := hostKey
	if sid != "" {
		probeKey = hostKey + "\x00" + strings.ToLower(sid)
	}

	var probe *agyHostProbeResult
	if !force {
		if cached, ok := s.agyAuthProbe.getCachedProbe(probeKey, now); ok {
			cp := cached
			probe = &cp
		}
	}
	if probe == nil {
		pctx, pcancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := sshx.Exec(pctx, client, agyHostAuthProbeCommand(sid, hintPID), agyAuthProbeOutMax, sshx.ExecOptions{})
		pcancel()
		if err != nil || len(bytes.TrimSpace(res.Out)) == 0 {
			return nil, hostAuth
		}
		var parsed agyHostProbeResult
		if json.Unmarshal(bytes.TrimSpace(res.Out), &parsed) != nil {
			return nil, hostAuth
		}
		probe = &parsed
		s.agyAuthProbe.setCachedProbe(probeKey, parsed, now)
	}

	// Handle explicit token-absence sign-out without invoking agy CLI.
	if probe.TokenSig == "signed_out" {
		if s.store != nil {
			if st, err := s.store.UpsertAgyHostAuthState(ctx, ownerID, hostID, "", true, "signed_out"); err == nil {
				hostAuth = st
			}
			_, _ = s.store.PruneAgyHostPlaceholder(ctx, ownerID, hostID)
		}
		s.agyQuota.evict(hostKey)
		s.agyAuthProbe.clearInconclusive(hostKey)
		return probe, hostAuth
	}

	// Uninitialized host (or legacy fakeAgy test dir with no oauth token files):
	// do not invoke `agy login --status` unless explicitly forced.
	if probe.TokenSig == "" && !force {
		return probe, hostAuth
	}

	cachedSig := ""
	if hostAuth != nil {
		cachedSig = hostAuth.TokenSig
	}
	needLogin := force || (probe.TokenSig != "" && probe.TokenSig != cachedSig)
	if needLogin && s.agyAuthProbe.allowLoginCheck(hostKey, probe.TokenSig, now, force) {
		lctx, lcancel := context.WithTimeout(ctx, 8*time.Second)
		lres, lerr := sshx.Exec(lctx, client, agyLoginStatusCommand(), agyLoginStatusOutMax, sshx.ExecOptions{})
		lcancel()
		if lerr != nil {
			var exitErr *sshx.ExitError
			if !errors.As(lerr, &exitErr) {
				return probe, hostAuth
			}
		}
		email, signedOut, ok := parseAgyLoginStatus(lres.Out)
		if ok {
			s.agyAuthProbe.clearInconclusive(hostKey)
			if s.store != nil {
				if st, err := s.store.UpsertAgyHostAuthState(ctx, ownerID, hostID, email, signedOut, probe.TokenSig); err == nil {
					hostAuth = st
				}
				if signedOut {
					_, _ = s.store.PruneAgyHostPlaceholder(ctx, ownerID, hostID)
					s.agyQuota.evict(hostKey)
				}
			}
		} else if probe.TokenSig != "" {
			s.agyAuthProbe.markInconclusive(hostKey, probe.TokenSig)
		}
	}
	return probe, hostAuth
}

// resolveAgySessionPIDHint collects any cached (pid, startTicks, procStartUnix, pane)
// for sid from ACP snapshots or in-memory conversation state.
func (s *Server) resolveAgySessionPIDHint(sess *term.Session, sid, pane string) (pid, startTicks, procStartUnix int64, resolvedPane string) {
	resolvedPane = strings.TrimSpace(pane)
	if s == nil || sess == nil {
		return 0, 0, 0, resolvedPane
	}
	if sess.CurrentPersistence() == persistACP && s.observer != nil {
		if snap, ok := s.observer.GetACPSnap(sess.OwnerID, sess.HostID, sid); ok {
			if snap.PID > 0 {
				pid = int64(snap.PID)
			}
			if snap.StartTicks != "" {
				startTicks, _ = strconv.ParseInt(snap.StartTicks, 10, 64)
			}
			if snap.CreatedAtMs > 0 {
				procStartUnix = snap.CreatedAtMs / 1000
			}
			if resolvedPane == "" {
				resolvedPane = persistACP
			}
			return pid, startTicks, procStartUnix, resolvedPane
		}
	}
	tryState := func(st *convoState) bool {
		if st == nil {
			return false
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		if st.bind != nil && (sid == "" || strings.EqualFold(st.bind.Session, sid)) {
			if st.bind.PID > 0 {
				pid = st.bind.PID
			}
			if st.bind.Start > 0 {
				startTicks = st.bind.Start
			}
			if st.bind.started > 0 {
				procStartUnix = st.bind.started / 1000
			}
			if resolvedPane == "" && st.pane != "" {
				resolvedPane = st.pane
			}
			return pid > 0
		}
		return false
	}
	if resolvedPane != "" {
		if tryState(s.convos.peek(convoStateKey(sess, resolvedPane))) {
			return pid, startTicks, procStartUnix, resolvedPane
		}
	}
	if tryState(s.convos.peek(sess.ID)) {
		return pid, startTicks, procStartUnix, resolvedPane
	}
	// Scan conversation states belonging to sess to find matching sid when pane was not passed.
	s.convos.mu.Lock()
	var matches []*convoState
	prefix := sess.ID + "\x00"
	for k, st := range s.convos.m {
		if k == sess.ID || strings.HasPrefix(k, prefix) {
			matches = append(matches, st)
		}
	}
	s.convos.mu.Unlock()
	for _, st := range matches {
		if tryState(st) {
			return pid, startTicks, procStartUnix, resolvedPane
		}
	}
	return pid, startTicks, procStartUnix, resolvedPane
}

// resolveAgySessionAccount determines the bound account state ("confirmed" or "unknown")
// and bound email for (ownerID, hostID, sid) using:
//  1. Corral pending launch/restart binding (90s TTL),
//  2. persisted agy_session_accounts row matching live (authPID, startTicks),
//  3. process start timestamp vs host verified_since (or single-account max_token_mtime),
//  4. fail-safe "unknown" on ambiguous cold start (never guessing or triggering false alarms).
func (s *Server) resolveAgySessionAccount(
	ctx context.Context,
	sess *term.Session,
	sid, pane string,
	probe *agyHostProbeResult,
	hostAuth *store.AgyHostAuthState,
) (state, boundEmail string, sharedServer, preLogin bool) {
	if s == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return "unknown", "", false, false
	}
	ownerID, hostID := sess.OwnerID, sess.HostID
	now := s.agyQuota.now()

	hintPID, hintTicks, hintStartUnix, resolvedPane := s.resolveAgySessionPIDHint(sess, sid, pane)
	var authPID, startTicks, procStartUnix int64
	if probe != nil {
		authPID = probe.AuthPID
		startTicks = probe.StartTicks
		procStartUnix = probe.ProcStartUnix
		sharedServer = probe.SharedServer
	}
	if authPID == 0 && hintPID > 0 {
		authPID = hintPID
		startTicks = hintTicks
	}
	if procStartUnix == 0 && hintStartUnix > 0 {
		procStartUnix = hintStartUnix
	}

	preLogin = probe != nil && probe.LoginFlagMtime > 0 && procStartUnix > 0 && procStartUnix < probe.LoginFlagMtime-2

	// 1. Check pending Corral launch/restart binding.
	if pendingEmail, pendingSig, ok := s.agyPendingLaunch.lookup(ownerID, hostID, sid, resolvedPane, now, false); ok {
		pendingUnverified := probe != nil && probe.TokenSig != "" && pendingSig != "" && probe.TokenSig != pendingSig &&
			(hostAuth == nil || probe.TokenSig != hostAuth.TokenSig)
		if !pendingUnverified {
			if probe != nil && authPID > 0 {
				_, _, _ = s.agyPendingLaunch.lookup(ownerID, hostID, sid, resolvedPane, now, true)
				if s.store != nil {
					_ = s.store.UpsertAgySessionAccount(ctx, store.AgySessionAccount{
						OwnerID:      ownerID,
						HostID:       hostID,
						SID:          sid,
						AuthPID:      authPID,
						StartTicks:   startTicks,
						AccountEmail: pendingEmail,
						State:        "confirmed",
						SharedServer: sharedServer,
						Source:       "launch",
						UpdatedAt:    now.Unix(),
					})
				}
			}
			return "confirmed", pendingEmail, sharedServer, false
		}
	}

	// 2. Check persisted agy_session_accounts row (ONLY sticky-return confirmed
	//    rows with a valid email; never sticky-return "unknown" rows, and evict
	//    false pre-0067 / probe bindings when the process predates login_flag_mtime).
	if s.store != nil {
		if existing, err := s.store.GetAgySessionAccount(ctx, ownerID, hostID, sid); err == nil && existing != nil {
			existingEmail := cleanAgyEmail(existing.AccountEmail)
			if existing.State == "confirmed" && existingEmail != "" {
				if probe != nil && preLogin && (existing.Source == "" || existing.Source == "probe") &&
					hostAuth != nil && !hostAuth.SignedOut && strings.EqualFold(existingEmail, cleanAgyEmail(hostAuth.ActiveEmail)) {
					_ = s.store.DeleteAgySessionAccount(ctx, ownerID, hostID, sid)
				} else if probe == nil && existing.Source == "" {
					// Legacy pre-0067 row without verified source: wait for a live probe
					// so login_flag_mtime can be checked before trusting it.
				} else if authPID > 0 {
					if existing.AuthPID == authPID && (startTicks == 0 || existing.StartTicks == 0 || existing.StartTicks == startTicks) {
						if sharedServer && !existing.SharedServer {
							existing.SharedServer = true
							existing.UpdatedAt = now.Unix()
							_ = s.store.UpsertAgySessionAccount(ctx, *existing)
						}
						return "confirmed", existingEmail, sharedServer || existing.SharedServer, preLogin
					}
					if existing.AuthPID == 0 {
						if probe != nil {
							existing.AuthPID = authPID
							existing.StartTicks = startTicks
							existing.SharedServer = sharedServer
							existing.UpdatedAt = now.Unix()
							_ = s.store.UpsertAgySessionAccount(ctx, *existing)
						}
						return "confirmed", existingEmail, sharedServer || existing.SharedServer, preLogin
					}
					// PID or start_ticks changed (user restarted agy externally): fall through to rule 3.
				} else {
					return "confirmed", existingEmail, sharedServer || existing.SharedServer, preLogin
				}
			}
		}
	}

	// 3. New or changed (authPID, startTicks) or cold start.
	// On cold ?cached=1 (probe == nil), do not guess from single-account baseline;
	// let the frontend trigger one live probe to check login_flag_mtime & /usage screen.
	if probe == nil {
		return "unknown", "", sharedServer, false
	}
	if hostAuth == nil {
		return "unknown", "", sharedServer, preLogin
	}
	if preLogin {
		// Process started strictly before the host's current login_flag_mtime:
		// never auto-confirm onto the post-login host account!
		return "unknown", "", sharedServer, true
	}
	activeEmail := cleanAgyEmail(hostAuth.ActiveEmail)
	// If the token file changed on disk and `agy login --status` failed to verify
	// the new token_sig, never auto-confirm a brand-new PID onto the stale email.
	tokenSigUnverified := probe.TokenSig != "" && hostAuth.TokenSig != "" && probe.TokenSig != hostAuth.TokenSig
	if !hostAuth.SignedOut && activeEmail != "" && !tokenSigUnverified {
		persistConfirmed := func() {
			if s.store != nil && authPID > 0 && (procStartUnix > 0 || probe.LoginFlagMtime == 0) {
				_ = s.store.UpsertAgySessionAccount(ctx, store.AgySessionAccount{
					OwnerID:      ownerID,
					HostID:       hostID,
					SID:          sid,
					AuthPID:      authPID,
					StartTicks:   startTicks,
					AccountEmail: activeEmail,
					State:        "confirmed",
					SharedServer: sharedServer,
					Source:       "probe",
					UpdatedAt:    now.Unix(),
				})
			}
		}
		// Single-account or initial baseline host (verified_since == 1), post-login:
		if !s.hasOtherRecordedAgyAccountForHost(ctx, ownerID, hostID, activeEmail) || hostAuth.VerifiedSince == 1 {
			persistConfirmed()
			return "confirmed", activeEmail, sharedServer, false
		}
		// Multi-account host after a real switch (verified_since > 1): confirm
		// only processes that started after the verified switch timestamp.
		if hostAuth.VerifiedSince > 1 && procStartUnix > 0 && procStartUnix >= hostAuth.VerifiedSince-2 {
			persistConfirmed()
			return "confirmed", activeEmail, sharedServer, false
		}
	}

	// Cold start on a multi-account host before a real switch, signed out, or
	// unverified token_sig: return unknown without persisting sticky unknown rows.
	return "unknown", "", sharedServer, preLogin
}

func (s *Server) hasOtherRecordedAgyAccountForHost(ctx context.Context, ownerID, hostID int64, activeEmail string) bool {
	if s == nil || s.store == nil || ownerID <= 0 {
		return false
	}
	if hasSessOther, err := s.store.HasOtherConfirmedAgySessionEmail(ctx, ownerID, hostID, activeEmail); err == nil && hasSessOther {
		return true
	}
	snaps, err := s.store.ListSubscriptionSnapshots(ctx, ownerID)
	if err != nil {
		return false
	}
	activeLower := strings.ToLower(cleanAgyEmail(activeEmail))
	for _, sn := range snaps {
		if sn.Provider != "agy" || !strings.HasPrefix(sn.AccountKey, "acct:") {
			continue
		}
		matchesHost := sn.HostID == hostID
		if !matchesHost {
			for _, h := range sn.Hosts {
				if h.HostID == hostID {
					matchesHost = true
					break
				}
			}
		}
		if !matchesHost {
			continue
		}
		snapEmail := strings.ToLower(agyEmailFromAccountKey(sn.AccountKey))
		if snapEmail != "" && snapEmail != activeLower {
			return true
		}
	}
	return false
}

// agySnapshotActiveState computes whether an email-keyed agy snapshot is active
// on at least one of its associated hosts, and whether EVERY associated host
// with a recorded agy_host_auth_state is signed out or signed into another email.
func agySnapshotActiveState(sn *store.SubscriptionSnapshot, hostAuths map[int64]*store.AgyHostAuthState) (activeOnHost, knownInactive bool) {
	if sn == nil || sn.Provider != "agy" || !strings.HasPrefix(sn.AccountKey, "acct:") {
		return false, false
	}
	email := agyEmailFromAccountKey(sn.AccountKey)
	if email == "" {
		return false, false
	}
	seenHost := map[int64]bool{}
	var hostIDs []int64
	addHost := func(hid int64) {
		if hid > 0 && !seenHost[hid] {
			seenHost[hid] = true
			hostIDs = append(hostIDs, hid)
		}
	}
	addHost(sn.HostID)
	for _, h := range sn.Hosts {
		addHost(h.HostID)
	}
	recorded := 0
	inactive := 0
	for _, hid := range hostIDs {
		st := hostAuths[hid]
		if st == nil {
			continue
		}
		recorded++
		if !st.SignedOut && strings.EqualFold(st.ActiveEmail, email) {
			return true, false
		}
		if st.SignedOut || (st.ActiveEmail != "" && !strings.EqualFold(st.ActiveEmail, email)) {
			inactive++
		}
	}
	if recorded > 0 && inactive == recorded {
		return false, true
	}
	return false, false
}

// populateAgyOtherAccounts populates AccountCount and up to 5 OtherAccounts on
// q from the user's visible (non-hidden) Antigravity subscription snapshots.
func (s *Server) populateAgyOtherAccounts(ctx context.Context, ownerID int64, q *quotaInfo) {
	if s == nil || s.store == nil || ownerID <= 0 || q == nil {
		return
	}
	snaps, err := s.store.ListSubscriptionSnapshots(ctx, ownerID)
	if err != nil {
		return
	}
	hostAuths, _ := s.store.ListAgyHostAuthStates(ctx, ownerID)

	primaryLower := strings.ToLower(strings.TrimSpace(q.Account))
	visibleCount := 0
	var others []agyOtherAccountQuota
	for _, sn := range snaps {
		if sn.Provider != "agy" || sn.HiddenAt > 0 {
			continue
		}
		visibleCount++
		acct := strings.TrimSpace(sn.AccountLabel)
		if acct == "" && strings.HasPrefix(sn.AccountKey, "acct:") {
			acct = agyEmailFromAccountKey(sn.AccountKey)
		}
		if acct == "" {
			continue
		}
		if primaryLower != "" && strings.EqualFold(acct, primaryLower) {
			continue
		}
		var sq quotaInfo
		_ = json.Unmarshal(sn.QuotaJSON, &sq)
		plan := cleanPlanName(sq.Plan)
		if plan == "" {
			plan = cleanPlanName(sn.Plan)
		}
		updatedAt := sq.UpdatedAt
		if updatedAt == 0 {
			updatedAt = sn.UpdatedAt
		}
		active, _ := agySnapshotActiveState(sn, hostAuths)
		others = append(others, agyOtherAccountQuota{
			Account:      acct,
			Plan:         plan,
			ActiveOnHost: active,
			UpdatedAt:    updatedAt,
			Groups:       sq.Groups,
		})
	}
	sort.SliceStable(others, func(i, j int) bool {
		if others[i].ActiveOnHost != others[j].ActiveOnHost {
			return others[i].ActiveOnHost
		}
		if others[i].UpdatedAt != others[j].UpdatedAt {
			return others[i].UpdatedAt > others[j].UpdatedAt
		}
		return strings.ToLower(others[i].Account) < strings.ToLower(others[j].Account)
	})
	if len(others) > agyOtherAccountsMaxCap {
		others = others[:agyOtherAccountsMaxCap]
	}
	q.AccountCount = visibleCount
	if len(others) > 0 {
		q.OtherAccounts = others
	}
}

func computeAgyAccountMismatch(q *quotaInfo) bool {
	if q == nil || q.AccountState != "confirmed" || q.Account == "" {
		return false
	}
	if q.HostSignedOut {
		return true
	}
	return q.HostAccount != "" && !strings.EqualFold(q.Account, q.HostAccount)
}

// agySharedServerInfo reports whether sess/sid is currently attached to a shared
// `agy server` process and how many active sessions/turns that shared server holds.
func (s *Server) agySharedServerInfo(ctx context.Context, sess *term.Session, sid string) (shared bool, activeTurns int) {
	if s == nil || sess == nil {
		return false, 0
	}
	if s.restartOps != nil && s.restartOps.agySharedServerInfo != nil {
		return s.restartOps.agySharedServerInfo(ctx, sess, sid)
	}
	hintPID, _, _, _ := s.resolveAgySessionPIDHint(sess, sid, "")
	probe, _ := s.probeAgyHostAuth(ctx, sess, sid, hintPID, false)
	if probe != nil {
		return probe.SharedServer, probe.SharedActiveTurns
	}
	if s.store != nil && sid != "" {
		if rec, err := s.store.GetAgySessionAccount(ctx, sess.OwnerID, sess.HostID, sid); err == nil && rec != nil {
			return rec.SharedServer, 0
		}
	}
	return false, 0
}

// restartAgySharedServer executes the allowlisted `agy server restart --force`
// command on sess's host when the user explicitly confirmed restarting the shared
// Antigravity CLI server.
func (s *Server) restartAgySharedServer(ctx context.Context, sess *term.Session) error {
	if s == nil || sess == nil {
		return errors.New("session unavailable")
	}
	if s.restartOps != nil && s.restartOps.restartSharedServer != nil {
		return s.restartOps.restartSharedServer(ctx, sess)
	}
	client := s.sshClientForAgySession(ctx, sess)
	if client == nil {
		return errors.New("ssh client unavailable")
	}
	rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
	defer rcancel()
	_, err := sshx.Exec(rctx, client, agyServerRestartCommand(), 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	return err
}

// POST /api/sessions/{id}/conversation/agy-account-ack
// Re-verifies the host's live `agy login --status` and binds the session's
// current (authPID, startTicks) in agy_session_accounts to that email (e.g.
// after an in-pane `/logout` + `/login` that kept the same PID).
func (s *Server) apiConversationAgyAccountAck(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var b struct {
		Session string `json:"session"`
		Pane    string `json:"pane"`
		Action  string `json:"action"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON request body")
		return
	}
	b.Session = strings.TrimSpace(b.Session)
	b.Pane = strings.TrimSpace(b.Pane)
	b.Action = strings.TrimSpace(b.Action)
	if !convoUUID.MatchString(b.Session) {
		writeError(w, http.StatusBadRequest, "bad_request", "a valid session id is required")
		return
	}
	if b.Action != "sync_to_host" {
		writeError(w, http.StatusBadRequest, "bad_request", "action must be sync_to_host")
		return
	}
	if b.Pane != "" && b.Pane != persistACP && !validSessionPane(sess.CurrentPersistence(), b.Pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid pane id")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	hintPID, hintTicks, _, _ := s.resolveAgySessionPIDHint(sess, b.Session, b.Pane)
	s.agyAuthProbe.invalidateHost(sess.OwnerID, sess.HostID)
	probe, hostAuth := s.probeAgyHostAuth(ctx, sess, b.Session, hintPID, true)
	if hostAuth == nil || hostAuth.SignedOut || cleanAgyEmail(hostAuth.ActiveEmail) == "" {
		if hostAuth != nil && hostAuth.SignedOut {
			writeError(w, http.StatusConflict, "signed_out", "Antigravity CLI is currently signed out on this host")
			return
		}
		writeError(w, http.StatusConflict, "account_unknown", "could not determine the signed-in Antigravity account on this host")
		return
	}

	email := cleanAgyEmail(hostAuth.ActiveEmail)
	authPID := hintPID
	startTicks := hintTicks
	sharedServer := false
	if probe != nil {
		if probe.AuthPID > 0 {
			authPID = probe.AuthPID
			startTicks = probe.StartTicks
		}
		sharedServer = probe.SharedServer
	}
	if s.store != nil {
		if err := s.store.UpsertAgySessionAccount(ctx, store.AgySessionAccount{
			OwnerID:      sess.OwnerID,
			HostID:       sess.HostID,
			SID:          b.Session,
			AuthPID:      authPID,
			StartTicks:   startTicks,
			AccountEmail: email,
			State:        "confirmed",
			SharedServer: sharedServer,
			Source:       "ack",
			UpdatedAt:    s.agyQuota.now().Unix(),
		}); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	s.audit(r, "convo.agy_account_ack", sess.HostName, map[string]any{
		"session": sess.ID,
		"sid":     b.Session,
		"action":  b.Action,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"account": email,
	})
}

var (
	agyScreenANSIRE        = regexp.MustCompile(`\x1b(?:\][^\x07\x1b]*(?:\x07|\x1b\\)|\[[0-?]*[ -/]*[@-~]|[@-Z\\-_])`)
	agyScreenAccountRE     = regexp.MustCompile(`(?i)\bAccount:\s*([A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,})`)
	agyScreenGroupHeaderRE = regexp.MustCompile(`^[A-Z0-9][A-Z0-9 /&-]+\s+MODELS$`)
	agyScreenPctRE         = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*%`)
	agyScreenRefreshPartRE = regexp.MustCompile(`(\d+)\s*([dhms])`)
)

func stripAgyScreenBoxLine(line string) string {
	s := agyScreenANSIRE.ReplaceAllString(line, "")
	return strings.Trim(s, " \t\r\n│┃╎╵╷▏▎▍▌▋▊▉─━┌┐└┘├┤┬┴┼╭╮╰╯")
}

func formatAgyScreenGroupName(raw string) string {
	up := strings.Join(strings.Fields(strings.ToUpper(strings.TrimSpace(raw))), " ")
	switch up {
	case "GEMINI MODELS":
		return "Gemini Models"
	case "CLAUDE AND GPT MODELS":
		return "Claude and GPT models"
	}
	words := strings.Fields(up)
	for i, w := range words {
		switch w {
		case "GPT", "AI":
			words[i] = w
		case "AND", "OF", "OR":
			if i > 0 {
				words[i] = strings.ToLower(w)
				continue
			}
			words[i] = "And"
		default:
			if len(w) > 1 {
				words[i] = w[:1] + strings.ToLower(w[1:])
			}
		}
	}
	return strings.Join(words, " ")
}

// parseAgyModelsQuotaScreen parses Antigravity CLI's TUI `/usage` ("Models & Quota")
// overlay from plain or ANSI terminal output without touching any credential files.
func parseAgyModelsQuotaScreen(plain string, now time.Time) (email string, q quotaInfo, matched bool) {
	if !strings.Contains(plain, "Models & Quota") {
		return "", quotaInfo{}, false
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(plain, "\r\n", "\n"), "\r", "\n")
	rawLines := strings.Split(norm, "\n")

	startIdx := -1
	for i, ln := range rawLines {
		clean := stripAgyScreenBoxLine(ln)
		if strings.Contains(clean, "Models & Quota") {
			startIdx = i + 1
			matched = true
			break
		}
	}
	if !matched {
		return "", quotaInfo{}, false
	}

	var groups []*quotaGroup
	groupByName := map[string]*quotaGroup{}
	var curGroup *quotaGroup
	curBucket := "" // "weekly" | "5h"
	var lastWin *quotaWindow

	for i := startIdx; i < len(rawLines); i++ {
		clean := stripAgyScreenBoxLine(rawLines[i])
		if clean == "" {
			continue
		}
		if m := agyScreenAccountRE.FindStringSubmatch(clean); len(m) >= 2 {
			if e := cleanAgyEmail(m[1]); e != "" {
				email = e
			}
			continue
		}
		if agyScreenGroupHeaderRE.MatchString(clean) {
			name := formatAgyScreenGroupName(clean)
			if existing, ok := groupByName[strings.ToLower(name)]; ok {
				curGroup = existing
			} else {
				g := &quotaGroup{Name: name}
				groups = append(groups, g)
				groupByName[strings.ToLower(name)] = g
				curGroup = g
			}
			curBucket = ""
			lastWin = nil
			continue
		}
		if curGroup == nil {
			continue
		}
		low := strings.ToLower(clean)
		if strings.Contains(low, "weekly limit remaining") {
			curBucket = "weekly"
			lastWin = nil
			continue
		}
		if strings.Contains(low, "five hour limit remaining") || strings.Contains(low, "5 hour limit remaining") {
			curBucket = "5h"
			lastWin = nil
			continue
		}
		if strings.Contains(low, "disabled") && curBucket != "" {
			curBucket = ""
			lastWin = nil
			continue
		}
		if curBucket != "" {
			if m := agyScreenPctRE.FindStringSubmatch(clean); len(m) >= 2 {
				if rem, err := strconv.ParseFloat(m[1], 64); err == nil && !math.IsNaN(rem) && !math.IsInf(rem, 0) {
					if rem < 0 {
						rem = 0
					} else if rem > 100 {
						rem = 100
					}
					used := math.Round((100-rem)*10) / 10
					if used < 0 {
						used = 0
					} else if used > 100 {
						used = 100
					}
					w := &quotaWindow{Used: used}
					switch curBucket {
					case "weekly":
						curGroup.Weekly = w
					case "5h":
						curGroup.FiveHour = w
					}
					lastWin = w
					curBucket = ""
				}
				continue
			}
		}
		if lastWin != nil && strings.Contains(low, "refreshes in") {
			parts := agyScreenRefreshPartRE.FindAllStringSubmatch(low, -1)
			var deltaSec int64
			for _, p := range parts {
				if len(p) < 3 {
					continue
				}
				v, err := strconv.ParseInt(p[1], 10, 64)
				if err != nil || v < 0 {
					continue
				}
				switch p[2] {
				case "d":
					deltaSec += v * 86400
				case "h":
					deltaSec += v * 3600
				case "m":
					deltaSec += v * 60
				case "s":
					deltaSec += v
				}
			}
			if deltaSec > 0 {
				lastWin.ResetsAt = ((now.Unix() + deltaSec) / 60) * 60
			}
			lastWin = nil
		}
	}

	for _, g := range groups {
		if g.FiveHour != nil || g.Weekly != nil {
			q.Groups = append(q.Groups, *g)
		}
	}
	if len(q.Groups) > 0 {
		q.Known = true
		q.UpdatedAt = now.Unix()
	}
	if email != "" {
		q.Account = email
	}
	return email, q, true
}

func mergeAgyScreenQuota(existing, parsed quotaInfo, email string, now time.Time) quotaInfo {
	merged := existing
	merged.Groups = append([]quotaGroup(nil), existing.Groups...)
	for i := range merged.Groups {
		if merged.Groups[i].FiveHour != nil {
			cp := *merged.Groups[i].FiveHour
			merged.Groups[i].FiveHour = &cp
		}
		if merged.Groups[i].Weekly != nil {
			cp := *merged.Groups[i].Weekly
			merged.Groups[i].Weekly = &cp
		}
	}
	for _, pg := range parsed.Groups {
		foundIdx := -1
		for i := range merged.Groups {
			if strings.EqualFold(merged.Groups[i].Name, pg.Name) {
				foundIdx = i
				break
			}
		}
		if foundIdx < 0 {
			merged.Groups = append(merged.Groups, pg)
			continue
		}
		eg := &merged.Groups[foundIdx]
		if pg.FiveHour != nil {
			w := *pg.FiveHour
			if w.ResetsAt == 0 && eg.FiveHour != nil && eg.FiveHour.ResetsAt > now.Unix() {
				w.ResetsAt = eg.FiveHour.ResetsAt
			}
			eg.FiveHour = &w
		}
		if pg.Weekly != nil {
			w := *pg.Weekly
			if w.ResetsAt == 0 && eg.Weekly != nil && eg.Weekly.ResetsAt > now.Unix() {
				w.ResetsAt = eg.Weekly.ResetsAt
			}
			eg.Weekly = &w
		}
	}
	merged.Known = len(merged.Groups) > 0 || existing.Known
	merged.Account = email
	merged.UpdatedAt = now.Unix()
	return merged
}

// observeAgyModelsQuotaScreen passively extracts account identity and quota
// from Antigravity CLI's open `/usage` ("Models & Quota") TUI overlay,
// authoritatively binding the session (`source = "screen"`) and merging any
// visible quota groups into the account's snapshot without clobbering scrolled
// lines or existing plan/credits metadata.
func (s *Server) observeAgyModelsQuotaScreen(
	ctx context.Context,
	sess *term.Session,
	sid, pane string,
	authPID, startTicks int64,
	plain string,
) (boundEmail string, mergedQuota *quotaInfo, ok bool) {
	if s == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 || !convoUUID.MatchString(sid) {
		return "", nil, false
	}
	now := s.agyQuota.now()
	parsedEmail, parsedQ, matched := parseAgyModelsQuotaScreen(plain, now)
	if !matched {
		return "", nil, false
	}

	email := cleanAgyEmail(parsedEmail)
	var existingRec *store.AgySessionAccount
	if s.store != nil {
		if rec, err := s.store.GetAgySessionAccount(ctx, sess.OwnerID, sess.HostID, sid); err == nil && rec != nil {
			existingRec = rec
		}
	}
	if email == "" && existingRec != nil && existingRec.State == "confirmed" {
		email = cleanAgyEmail(existingRec.AccountEmail)
	}
	if email == "" {
		return "", nil, false
	}

	sharedServer := false
	if existingRec != nil {
		sharedServer = existingRec.SharedServer
		if authPID == 0 && existingRec.AuthPID > 0 {
			authPID = existingRec.AuthPID
			startTicks = existingRec.StartTicks
		}
	}
	if s.store != nil {
		_ = s.store.UpsertAgySessionAccount(ctx, store.AgySessionAccount{
			OwnerID:      sess.OwnerID,
			HostID:       sess.HostID,
			SID:          sid,
			AuthPID:      authPID,
			StartTicks:   startTicks,
			AccountEmail: email,
			State:        "confirmed",
			SharedServer: sharedServer,
			Source:       "screen",
			UpdatedAt:    now.Unix(),
		})
	}

	if len(parsedQ.Groups) > 0 {
		acctKey := agyAccountKey(email)
		existingQ := s.cachedAgyQuotaForAccount(ctx, sess.OwnerID, sess.HostID, acctKey)
		merged := mergeAgyScreenQuota(existingQ, parsedQ, email, now)
		_ = s.recordSubscriptionSnapshot(sess.OwnerID, "agy", acctKey, email, sess.HostID, sess.HostName, merged)
		s.agyQuota.recordResult(agyQuotaCacheKey(sess.OwnerID, sess.HostID, acctKey), merged, now)
		mergedQuota = &merged
	}
	return email, mergedQuota, true
}

func (s *Server) readAgyPlainScreenForQuota(ctx context.Context, sess *term.Session, pane string) string {
	if s == nil || sess == nil || pane == "" || sess.CurrentPersistence() == persistACP || sess.Client() == nil {
		return ""
	}
	pctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	if sess.CurrentPersistence() == store.PersistHerdr {
		socket := s.herdrSocks.get(sess.ID)
		if socket == "" {
			return ""
		}
		if c, err := herdr.DialWait(pctx, sess.Client(), socket, 1500*time.Millisecond); err == nil {
			scr, rerr := c.ReadPaneSource(pctx, pane, "recent", 90)
			_ = c.Close()
			if rerr == nil && scr != "" {
				return scr
			}
			if c2, derr := herdr.DialWait(pctx, sess.Client(), socket, 1500*time.Millisecond); derr == nil {
				scr2, rerr2 := c2.ReadPane(pctx, pane, 0)
				_ = c2.Close()
				if rerr2 == nil && scr2 != "" {
					return scr2
				}
			}
		}
		if raw, err := s.execAgyPlainScreen(pctx, sess, pane, socket); err == nil && len(raw) > 0 {
			return string(raw)
		}
		return ""
	}
	if sess.CurrentPersistence() == store.PersistTmux {
		if raw, err := s.execAgyPlainScreen(pctx, sess, pane, ""); err == nil && len(raw) > 0 {
			return string(raw)
		}
	}
	return ""
}

func (s *Server) apiConversationQuotaAgy(w http.ResponseWriter, r *http.Request, sess *term.Session, sid string) {
	pane := strings.TrimSpace(r.URL.Query().Get("pane"))
	if r.URL.Query().Get("cached") == "1" {
		ctx := r.Context()
		var hostAuth *store.AgyHostAuthState
		if s.store != nil {
			if st, err := s.store.GetAgyHostAuthState(ctx, sess.OwnerID, sess.HostID); err == nil {
				hostAuth = st
			}
		}
		var cachedProbe *agyHostProbeResult
		now := s.agyQuota.now()
		hostKey := fmt.Sprintf("%d\x00%d", sess.OwnerID, sess.HostID)
		if cp, ok := s.agyAuthProbe.getCachedProbe(hostKey+"\x00"+strings.ToLower(sid), now); ok {
			cachedProbe = &cp
		} else if cp, ok := s.agyAuthProbe.getCachedProbe(hostKey, now); ok {
			cachedProbe = &cp
		}
		state, boundEmail, sharedServer, preLogin := s.resolveAgySessionAccount(ctx, sess, sid, pane, cachedProbe, hostAuth)
		var hostEmail string
		var hostSignedOut bool
		if hostAuth != nil {
			hostEmail = cleanAgyEmail(hostAuth.ActiveEmail)
			hostSignedOut = hostAuth.SignedOut
		}
		if boundEmail == "" && hostEmail == "" && !hostSignedOut {
			writeJSON(w, http.StatusOK, s.cachedAgyQuotaForAccount(ctx, sess.OwnerID, sess.HostID, fmt.Sprintf("host:%d", sess.HostID)))
			return
		}
		var q quotaInfo
		if state == "confirmed" && boundEmail != "" {
			q = s.cachedAgyQuotaForAccount(ctx, sess.OwnerID, sess.HostID, agyAccountKey(boundEmail))
			q.Account = boundEmail
			q.AccountState = "confirmed"
		} else {
			q.AccountState = "unknown"
		}
		q.HostAccount = hostEmail
		q.HostSignedOut = hostSignedOut
		q.SharedServer = sharedServer
		q.PreLogin = preLogin
		q.AccountMismatch = computeAgyAccountMismatch(&q)
		s.populateAgyOtherAccounts(ctx, sess.OwnerID, &q)
		writeJSON(w, http.StatusOK, q)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.agyQuota.limit()+5*time.Second)
	defer cancel()

	hintPID, hintTicks, _, resolvedPane := s.resolveAgySessionPIDHint(sess, sid, pane)
	probe, hostAuth := s.probeAgyHostAuth(ctx, sess, sid, hintPID, false)
	state, boundEmail, sharedServer, preLogin := s.resolveAgySessionAccount(ctx, sess, sid, resolvedPane, probe, hostAuth)

	var hostEmail string
	var hostSignedOut bool
	if hostAuth != nil {
		hostEmail = cleanAgyEmail(hostAuth.ActiveEmail)
		hostSignedOut = hostAuth.SignedOut
	}

	// Passively inspect the live pane screen if `/usage` ("Models & Quota") is
	// currently open, so pre-login / unknown / mismatched sessions bind immediately.
	var screenQuota *quotaInfo
	if sess.CurrentPersistence() != persistACP && resolvedPane != "" &&
		(state == "unknown" || preLogin || (hostEmail != "" && !strings.EqualFold(boundEmail, hostEmail))) {
		if scr := s.readAgyPlainScreenForQuota(ctx, sess, resolvedPane); scr != "" && strings.Contains(scr, "Models & Quota") {
			authPID, startTicks := hintPID, hintTicks
			if probe != nil && probe.AuthPID > 0 {
				authPID = probe.AuthPID
				startTicks = probe.StartTicks
			}
			if obsEmail, obsQ, obsOK := s.observeAgyModelsQuotaScreen(ctx, sess, sid, resolvedPane, authPID, startTicks, scr); obsOK && obsEmail != "" {
				state = "confirmed"
				boundEmail = obsEmail
				preLogin = false
				screenQuota = obsQ
			}
		}
	}

	// Legacy mode (no email parsed from login --status and not signed out, e.g.
	// WIF/ADC without email or legacy test mocks): preserve exact existing behavior.
	if boundEmail == "" && hostEmail == "" && !hostSignedOut {
		q, _, _, err := s.readAgyQuotaOnDemand(ctx, sess, r)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			if errors.Is(err, errSubscriptionSignedOut) {
				writeJSON(w, http.StatusOK, quotaInfo{})
				return
			}
			if q.Known {
				q.ReadFailed = true
				writeJSON(w, http.StatusOK, q)
				return
			}
			writeError(w, http.StatusBadGateway, "no_quota", "Antigravity's quota could not be read")
			return
		}
		if q.Account != "" {
			s.populateAgyOtherAccounts(ctx, sess.OwnerID, &q)
		}
		writeJSON(w, http.StatusOK, q)
		return
	}

	if state == "confirmed" && boundEmail != "" {
		boundKey := agyAccountKey(boundEmail)
		var q quotaInfo
		if !hostSignedOut && (hostEmail == "" || strings.EqualFold(boundEmail, hostEmail)) {
			fetchedQ, _, _, err := s.readAgyQuotaOnDemandForAccount(ctx, sess, boundKey, r)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return
				}
				if errors.Is(err, errSubscriptionSignedOut) {
					hostSignedOut = true
					hostEmail = ""
					q = s.cachedAgyQuotaForAccount(ctx, sess.OwnerID, sess.HostID, boundKey)
				} else if errors.Is(err, errSubscriptionAccountChanged) {
					if s.store != nil {
						if fresh, ferr := s.store.GetAgyHostAuthState(ctx, sess.OwnerID, sess.HostID); ferr == nil && fresh != nil {
							hostEmail = cleanAgyEmail(fresh.ActiveEmail)
							hostSignedOut = fresh.SignedOut
						}
					}
					q = s.cachedAgyQuotaForAccount(ctx, sess.OwnerID, sess.HostID, boundKey)
				} else if fetchedQ.Known {
					q = fetchedQ
					q.ReadFailed = true
				} else if screenQuota != nil && screenQuota.Known {
					q = *screenQuota
				} else {
					writeError(w, http.StatusBadGateway, "no_quota", "Antigravity's quota could not be read")
					return
				}
			} else {
				q = fetchedQ
			}
		} else {
			// Bound account differs from host's current account (or host is signed out):
			// serve ONLY boundEmail's own stored snapshot (or freshly observed screen quota).
			if screenQuota != nil && screenQuota.Known {
				q = *screenQuota
			} else {
				q = s.cachedAgyQuotaForAccount(ctx, sess.OwnerID, sess.HostID, boundKey)
			}
			if !hostSignedOut && hostEmail != "" {
				s.startAgyQuotaAsyncForAccount(ctx, sess, agyAccountKey(hostEmail))
			}
		}
		q.Account = boundEmail
		q.AccountState = "confirmed"
		q.HostAccount = hostEmail
		q.HostSignedOut = hostSignedOut
		q.SharedServer = sharedServer
		q.PreLogin = preLogin
		q.AccountMismatch = computeAgyAccountMismatch(&q)
		s.populateAgyOtherAccounts(ctx, sess.OwnerID, &q)
		writeJSON(w, http.StatusOK, q)
		return
	}

	// Unknown session account (pre-login or multi-account cold start): never guess or alarm.
	if !hostSignedOut && hostEmail != "" {
		s.startAgyQuotaAsyncForAccount(ctx, sess, agyAccountKey(hostEmail))
	}
	q := quotaInfo{
		Known:           false,
		AccountState:    "unknown",
		HostAccount:     hostEmail,
		HostSignedOut:   hostSignedOut,
		AccountMismatch: false,
		PreLogin:        preLogin,
		SharedServer:    sharedServer,
	}
	s.populateAgyOtherAccounts(ctx, sess.OwnerID, &q)
	writeJSON(w, http.StatusOK, q)
}
