package web

import (
	"context"
	"errors"
	"io"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
)

// Experience levels (shared semantics with web/src/terminal/accessHint.ts).
const (
	LevelFull     = "full"     // herdr + saved credential + helper daemon running
	LevelStandard = "standard" // tmux (or herdr without helper daemon) + saved credential
	LevelBasic    = "basic"    // plain shell or ask-password authentication
	LevelUnknown  = ""         // saved credential, capabilities not yet checked
)

// hostCapAgents is the canonical ordered list of agent CLIs probed by
// hostCapsScript. Each entry is checked on the SSH account's PATH (including
// common login-shell install directories matching agent launch PATH).
var hostCapAgents = []string{"claude", "codex", "opencode", "agy", "devin", "pi"}

// agentSearchPathPrefix lists common user/system bin directories where agent
// CLIs, tmux, and herdr are typically installed. Shared between host
// capability probing and agent launch commands so detection and launch agree.
const agentSearchPathPrefix = "$HOME/.local/bin:$HOME/bin:$HOME/.opencode/bin:$HOME/.bun/bin:$HOME/.npm-global/bin:$HOME/.volta/bin:$HOME/.asdf/shims:$HOME/.local/share/pnpm:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin"

// agentSupplementPathBody updates PATH with agentSearchPathPrefix and nvm/fnm
// node bin directories: places the selected Node directory (nvm default alias
// first, else highest semantic version across nvm/fnm) at the front of PATH
// matching interactive nvm/fnm initialization so an older system node in PATH
// cannot shadow it, while keeping all other PATH entries in original order and
// appending remaining nvm/fnm directories so CLIs in older Node versions stay
// discoverable. Must execute under POSIX /bin/sh; contains no single quotes or
// backslashes.
const agentSupplementPathBody = `PATH="$PATH:` + agentSearchPathPrefix + `"
pick_node_ver() {
  best_dir=
  best_maj=-1
  best_min=-1
  best_pat=-1
  for nd in "$@"; do
    [ -d "$nd" ] || continue
    ver=${nd%/bin}
    ver=${ver%/installation}
    ver=${ver##*/}
    ver=${ver#v}
    maj=${ver%%.*}
    rest=${ver#*.}
    min=${rest%%.*}
    pat=${rest#*.}
    pat=${pat%%[-+]*}
    case "$maj:$min:$pat" in
      *[!0-9:]*|*"::"*|:*|*:) continue ;;
    esac
    if [ "$maj" -gt "$best_maj" ] || { [ "$maj" -eq "$best_maj" ] && [ "$min" -gt "$best_min" ]; } || { [ "$maj" -eq "$best_maj" ] && [ "$min" -eq "$best_min" ] && [ "$pat" -gt "$best_pat" ]; }; then
      best_maj=$maj; best_min=$min; best_pat=$pat; best_dir=$nd
    fi
  done
}
sel_node=
nvm_use_sys=0
if [ -r "$HOME/.nvm/alias/default" ]; then
  nvm_def=
  IFS= read -r nvm_def < "$HOME/.nvm/alias/default" 2>/dev/null || true
  nvm_def=${nvm_def%% *}
  nvm_i=0
  while [ -n "$nvm_def" ] && [ "$nvm_i" -lt 4 ]; do
    nvm_i=$((nvm_i + 1))
    case "$nvm_def" in
      *".."*) nvm_def=; break ;;
    esac
    if [ -r "$HOME/.nvm/alias/$nvm_def" ]; then
      IFS= read -r nvm_def < "$HOME/.nvm/alias/$nvm_def" 2>/dev/null || true
      nvm_def=${nvm_def%% *}
    else
      break
    fi
  done
  case "$nvm_def" in
    system) nvm_use_sys=1 ;;
    ""|node|stable|*"/"*|*".."*) ;;
    v*) pick_node_ver "$HOME"/.nvm/versions/node/"$nvm_def"/bin "$HOME"/.nvm/versions/node/"$nvm_def".*/bin; sel_node=$best_dir ;;
    [0-9]*) pick_node_ver "$HOME"/.nvm/versions/node/v"$nvm_def"/bin "$HOME"/.nvm/versions/node/v"$nvm_def".*/bin; sel_node=$best_dir ;;
  esac
fi
if [ -z "$sel_node" ] && [ "$nvm_use_sys" = 0 ]; then
  pick_node_ver "$HOME"/.nvm/versions/node/*/bin "$HOME"/.fnm/node-versions/*/installation/bin "$HOME"/.local/share/fnm/node-versions/*/installation/bin
  sel_node=$best_dir
fi
[ -n "$sel_node" ] && PATH="$sel_node:$PATH"
for nd in "$HOME"/.nvm/versions/node/*/bin "$HOME"/.fnm/node-versions/*/installation/bin "$HOME"/.local/share/fnm/node-versions/*/installation/bin; do
  [ -d "$nd" ] && PATH="$PATH:$nd"
done`

// agentExtraPathSh first collects the account's login-shell PATH (so
// /etc/profile and user profile files run first), then appends
// agentSupplementPathBody so /etc/profile cannot wipe out nvm/fnm or common
// install directories. Must execute under POSIX /bin/sh; contains no single
// quotes or backslashes.
const agentExtraPathSh = sshx.LoginShellPathSh + agentSupplementPathBody

// MinTmuxVersion is the recommended minimum tmux version for reliable
// per-pane format variables and agent detection.
const MinTmuxVersion = "3.0"

// hostCapsScript inspects remote OS, architecture, /proc readability,
// python3/sqlite3, container/WSL hints, tmux, herdr, and installed agent CLIs
// in a single POSIX sh command with a per-run hex nonce ($1) prefix so login
// banners or profile output cannot confuse parsing. Contains no single quotes
// or backslashes so it runs identically under sh, bash, zsh, dash, and fish.
const hostCapsScript = `N=$1
tsock=$2
` + agentExtraPathSh + `
say() { echo; echo "$N $1=$2"; }
os=$(uname -s 2>/dev/null)
[ -n "$os" ] && say os "$os"
mach=$(uname -m 2>/dev/null)
[ -n "$mach" ] && say machine "$mach"
if [ -r /proc/self/stat ]; then
  say proc_stat readable
  pe=unknown
  pe_tried=0
  pe_ok=0
  for p in /proc/[0-9]*; do
    pid=${p#/proc/}
    [ "$pid" = "$$" ] && continue
    [ -r "$p/environ" ] || continue
    pe_tried=$((pe_tried + 1))
    if ( : < "$p/environ" ) 2>/dev/null; then
      pe_ok=1
      break
    fi
    [ "$pe_tried" -ge 5 ] && break
  done
  if [ "$pe_ok" = 1 ]; then
    pe=readable
  elif [ "$pe_tried" -gt 0 ]; then
    pe=unreadable
  elif command -v sleep >/dev/null 2>&1; then
    sleep 2 >/dev/null 2>&1 &
    cpid=$!
    if ( : < "/proc/$cpid/environ" ) 2>/dev/null; then
      pe=readable
    else
      pe=unreadable
    fi
    kill "$cpid" 2>/dev/null || true
    wait "$cpid" 2>/dev/null || true
  elif ( : < /proc/self/environ ) 2>/dev/null; then
    pe=readable
  else
    pe=unreadable
  fi
  say proc_environ "$pe"
elif [ -d /proc ]; then
  say proc_stat unreadable
  say proc_environ unreadable
else
  say proc_stat missing
  say proc_environ missing
fi
in_cont=no
if [ -f /.dockerenv ] || [ -f /run/.containerenv ]; then
  in_cont=yes
elif [ -r /proc/1/cgroup ]; then
  while IFS= read -r cg; do
    case "$cg" in
      *docker*|*kubepods*|*containerd*|*lxc*|*podman*) in_cont=yes; break ;;
    esac
  done < /proc/1/cgroup
fi
say in_container "$in_cont"
is_wsl=no
if [ -r /proc/version ]; then
  pvline=
  IFS= read -r pvline < /proc/version 2>/dev/null || true
  case "$pvline" in
    *[Mm]icrosoft*|*WSL*|*wsl*) is_wsl=yes ;;
  esac
fi
say is_wsl "$is_wsl"
if command -v python3 >/dev/null 2>&1; then
  say python3 installed
  pyv=$(python3 --version 2>&1 | head -n 1)
  [ -n "$pyv" ] && say python3_ver "$pyv"
  if python3 -I -c "import sqlite3" >/dev/null 2>&1; then
    say python3_sqlite3 installed
  else
    say python3_sqlite3 missing
  fi
else
  say python3 missing
  say python3_sqlite3 missing
fi
if command -v tmux >/dev/null 2>&1; then
  say tmux installed
  tv=$(tmux -V 2>/dev/null | head -n 1)
  [ -n "$tv" ] && say tmux_ver "$tv"
  tls_ok=0
  case "$tsock" in
    "") tmux -u ls >/dev/null 2>&1 && tls_ok=1 ;;
    /*) tmux -u -S "$tsock" ls >/dev/null 2>&1 && tls_ok=1 ;;
    *) tmux -u -L "$tsock" ls >/dev/null 2>&1 && tls_ok=1 ;;
  esac
  if [ "$tls_ok" = 1 ]; then
    say tmux_sessions yes
  else
    say tmux_sessions no
  fi
else
  say tmux missing
fi
if command -v herdr >/dev/null 2>&1; then
  hv=$(herdr --version 2>/dev/null | head -n 1)
  [ -n "$hv" ] || hv=$(herdr version 2>/dev/null | head -n 1)
  if [ -n "$hv" ]; then
    say herdr installed
    say herdr_ver "$hv"
  else
    say herdr broken
  fi
else
  say herdr missing
fi
for a in claude codex opencode agy devin pi; do
  p=$(command -v "$a" 2>/dev/null)
  if [ -n "$p" ] && [ -f "$p" ] && [ -x "$p" ]; then
    say "agent_$a" installed
  else
    say "agent_$a" missing
  fi
done
if [ -r /etc/os-release ]; then
  did=
  dlike=
  while IFS= read -r l; do
    case "$l" in
      ID=*) [ -z "$did" ] && did=${l#ID=} ;;
      ID_LIKE=*) [ -z "$dlike" ] && dlike=${l#ID_LIKE=} ;;
    esac
  done < /etc/os-release
  [ -n "$did" ] && say distro "$did"
  [ -n "$dlike" ] && say distro_like "$dlike"
fi
say probe_done 1
exit 0
`

// hostCapsCommand returns the exact remote command executed during a host
// capability check on the default tmux socket.
func hostCapsCommand(nonce string) string {
	return hostCapsCommandWithSocket(nonce, "")
}

// hostCapsCommandWithSocket returns the remote capability check command
// probing tmux_sessions on the optional tmux socket (-L name or -S /abs/path).
func hostCapsCommandWithSocket(nonce, tmuxSocket string) string {
	tmuxSocket = sanitizeTmuxSocketArg(tmuxSocket)
	return "sh -c " + sshx.QuoteShell(hostCapsScript) + " corral " + sshx.QuoteShell(nonce) + " " + sshx.QuoteShell(tmuxSocket)
}

// hostCapsProbeTimeout bounds the full capability probe script (longer than
// the picker's 6s timeout so slow login shells finish cleanly).
const hostCapsProbeTimeout = 10 * time.Second

// hostCapsProbeResult reports both the parsed capabilities and whether the
// remote environment probe completed cleanly ("ok"), partially ("partial"), or
// failed altogether ("failed").
type hostCapsProbeResult struct {
	Caps   *store.HostCapabilities
	Status string // "ok", "partial", "failed"
	Reason string // "", "timeout", "busy", "incomplete", "exec_failed"
}

// probeHostCapabilities checks tmux/herdr presence & versions and OS/arch over
// an existing authenticated SSH client, without opening any extra long-lived
// connection. On timeout or error, unreadable items stay CapUnknown / "".
func probeHostCapabilities(ctx context.Context, c *ssh.Client, checkedAt int64, tmuxSocket ...string) *store.HostCapabilities {
	return probeHostCapabilitiesWithStatus(ctx, c, checkedAt, tmuxSocket...).Caps
}

func probeHostCapabilitiesWithStatus(ctx context.Context, c *ssh.Client, checkedAt int64, tmuxSocket ...string) hostCapsProbeResult {
	if checkedAt == 0 {
		checkedAt = time.Now().Unix()
	}
	sock := ""
	if len(tmuxSocket) > 0 {
		sock = tmuxSocket[0]
	}
	nonce := installNonce()
	pctx, cancel := context.WithTimeout(ctx, hostCapsProbeTimeout)
	defer cancel()
	out, err := sshx.Exec(pctx, c, hostCapsCommandWithSocket(nonce, sock), 16<<10, sshx.ExecOptions{
		Interactive: true,
		AwaitSlot:   2 * time.Second,
	})
	if err != nil && len(out.Out) == 0 {
		reason := "exec_failed"
		switch {
		case errors.Is(err, sshx.ErrBusy):
			reason = "busy"
		case errors.Is(err, context.DeadlineExceeded) || pctx.Err() == context.DeadlineExceeded:
			reason = "timeout"
		}
		return hostCapsProbeResult{
			Caps: &store.HostCapabilities{
				Tmux:      store.CapUnknown,
				Herdr:     store.CapUnknown,
				CheckedAt: checkedAt,
			},
			Status: "failed",
			Reason: reason,
		}
	}
	caps, completed := parseHostCapabilitiesWithDone(string(out.Out), nonce, checkedAt)
	if isUncheckedCaps(caps) {
		reason := "exec_failed"
		if errors.Is(err, context.DeadlineExceeded) || pctx.Err() == context.DeadlineExceeded {
			reason = "timeout"
		}
		return hostCapsProbeResult{Caps: caps, Status: "failed", Reason: reason}
	}
	// Probe SFTP subsystem and direct-streamlocal forwarding availability over
	// the same authenticated SSH client (read-only, bounded timeout).
	if pctx.Err() == nil {
		caps.SFTP = probeSFTPSubsystem(pctx, c)
	}
	if pctx.Err() == nil {
		caps.StreamLocal = probeStreamLocalForwarding(pctx, c)
	}
	if !completed {
		reason := "incomplete"
		if errors.Is(err, context.DeadlineExceeded) || pctx.Err() == context.DeadlineExceeded {
			reason = "timeout"
		}
		return hostCapsProbeResult{Caps: caps, Status: "partial", Reason: reason}
	}
	return hostCapsProbeResult{Caps: caps, Status: "ok"}
}

// probeSFTPSubsystem tests whether the SSH server accepts the "sftp" subsystem
// request without transferring any files. Returns ProtoAvailable, ProtoUnavailable
// (when the server explicitly rejects the subsystem), or ProtoUnknown.
func probeSFTPSubsystem(ctx context.Context, c *ssh.Client) string {
	if c == nil {
		return store.ProtoUnknown
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	release, err := sshx.AcquireSession(pctx, c, sshx.SessionSFTP, true, time.Second)
	if err != nil {
		return store.ProtoUnknown
	}
	type openRes struct {
		ch   ssh.Channel
		reqs <-chan *ssh.Request
		err  error
	}
	openCh := make(chan openRes, 1)
	go func() {
		ch, reqs, oerr := c.OpenChannel("session", nil)
		openCh <- openRes{ch: ch, reqs: reqs, err: oerr}
	}()
	var ch ssh.Channel
	var reqs <-chan *ssh.Request
	select {
	case r := <-openCh:
		if r.err != nil {
			release()
			return store.ProtoUnknown
		}
		ch, reqs = r.ch, r.reqs
	case <-pctx.Done():
		go func() {
			r := <-openCh
			if r.err == nil && r.ch != nil {
				_ = r.ch.Close()
				ssh.DiscardRequests(r.reqs)
			}
			release()
		}()
		return store.ProtoUnknown
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ssh.DiscardRequests(reqs)
	}()
	go func() { _, _ = io.Copy(io.Discard, ch.Stderr()) }()
	stop := context.AfterFunc(pctx, func() { _ = ch.Close() })
	ok, serr := ch.SendRequest("subsystem", true, ssh.Marshal(&struct{ Name string }{"sftp"}))
	stop()
	_ = ch.Close()
	go func() {
		<-done
		release()
	}()
	if pctx.Err() != nil {
		return store.ProtoUnknown
	}
	if serr == nil && ok {
		return store.ProtoAvailable
	}
	if serr == nil && !ok {
		return store.ProtoUnavailable
	}
	return store.ProtoUnknown
}

// probeStreamLocalForwarding tests whether the SSH server permits
// direct-streamlocal@openssh.com Unix socket forwarding (AllowStreamLocalForwarding)
// by attempting to open a channel to a non-existent path. OpenSSH rejects with
// ssh.Prohibited before touching the filesystem when disabled, and with
// ssh.ConnectionFailed when forwarding is enabled.
func probeStreamLocalForwarding(ctx context.Context, c *ssh.Client) string {
	if c == nil {
		return store.ProtoUnknown
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	type res struct {
		ch   ssh.Channel
		reqs <-chan *ssh.Request
		err  error
	}
	out := make(chan res, 1)
	go func() {
		ch, reqs, err := c.OpenChannel("direct-streamlocal@openssh.com", ssh.Marshal(&struct {
			SocketPath string
			Reserved0  string
			Reserved1  uint32
		}{"/corral-streamlocal-probe-nonexistent", "", 0}))
		out <- res{ch: ch, reqs: reqs, err: err}
	}()
	select {
	case r := <-out:
		if r.err == nil {
			_ = r.ch.Close()
			go ssh.DiscardRequests(r.reqs)
			return store.ProtoAvailable
		}
		var oce *ssh.OpenChannelError
		if errors.As(r.err, &oce) {
			switch oce.Reason {
			case ssh.Prohibited:
				return store.ProtoUnavailable
			case ssh.ConnectionFailed:
				return store.ProtoAvailable
			case ssh.UnknownChannelType:
				return store.ProtoUnavailable
			}
		}
		if strings.Contains(strings.ToLower(r.err.Error()), "administratively prohibited") {
			return store.ProtoUnavailable
		}
		return store.ProtoUnknown
	case <-pctx.Done():
		go func() {
			r := <-out
			if r.err == nil && r.ch != nil {
				_ = r.ch.Close()
				ssh.DiscardRequests(r.reqs)
			}
		}()
		return store.ProtoUnknown
	}
}

var (
	tmuxVerRE      = regexp.MustCompile(`(?i)\btmux\s+([^\s]+)`)
	tmuxVerTupleRE = regexp.MustCompile(`(\d+)\.(\d+)`)
	herdrVerRE     = regexp.MustCompile(`(?i)\bv?(\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z.-]+)?)\b`)
	pythonVerRE    = regexp.MustCompile(`\b(\d+\.\d+(?:\.\d+)?)\b`)
)

func cleanField(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= maxLen {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// parseTmuxVersion extracts the version token from `tmux -V` output
// (e.g. "tmux 3.4", "tmux 3.3a", "tmux next-3.5"). Returns "" if unreadable.
func parseTmuxVersion(raw string) string {
	s := cleanField(raw, 64)
	if s == "" {
		return ""
	}
	if m := tmuxVerRE.FindStringSubmatch(s); len(m) == 2 {
		v := m[1]
		// Must contain at least one digit so error text like "tmux usage:" is rejected.
		if strings.ContainsAny(v, "0123456789") {
			return v
		}
		return ""
	}
	if m := herdrVerRE.FindStringSubmatch(s); len(m) == 2 {
		return m[1]
	}
	return ""
}

// parseHerdrVersion extracts a semver-like version token from `herdr --version`
// or `herdr version` output (e.g. "herdr 0.9.5", "herdr v0.10.2 (abc)").
// Returns "" if unreadable.
func parseHerdrVersion(raw string) string {
	s := cleanField(raw, 64)
	if s == "" {
		return ""
	}
	if m := herdrVerRE.FindStringSubmatch(s); len(m) == 2 {
		return m[1]
	}
	return ""
}

// normalizeArch maps `uname -m` machine strings to canonical architecture names.
// Unknown but valid non-empty strings are lowercased and preserved; empty stays "".
func normalizeArch(machine string) string {
	m := strings.ToLower(cleanField(machine, 32))
	switch m {
	case "":
		return ""
	case "x86_64", "amd64", "x64":
		return "amd64"
	case "aarch64", "arm64", "arm64e":
		return "arm64"
	case "i386", "i486", "i586", "i686", "x86":
		return "386"
	case "armv7l", "armv7", "armv6l", "armhf", "arm":
		return "arm"
	case "riscv64":
		return "riscv64"
	case "ppc64le":
		return "ppc64le"
	case "s390x":
		return "s390x"
	default:
		return m
	}
}

// parsePythonVersion extracts a numeric Python version token from
// `python3 --version` output (e.g. "Python 3.12.3" -> "3.12.3").
func parsePythonVersion(raw string) string {
	s := cleanField(raw, 64)
	if s == "" {
		return ""
	}
	if m := pythonVerRE.FindStringSubmatch(s); len(m) == 2 {
		return m[1]
	}
	return ""
}

// parseTmuxVersionTuple parses major.minor from a parsed tmux version string
// (e.g. "3.4", "3.3a", "next-3.5", "2.9a").
func parseTmuxVersionTuple(ver string) (maj, min int, ok bool) {
	s := cleanField(ver, 32)
	if s == "" {
		return 0, 0, false
	}
	m := tmuxVerTupleRE.FindStringSubmatch(s)
	if len(m) != 3 {
		return 0, 0, false
	}
	a, err1 := strconv.Atoi(m[1])
	b, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return a, b, true
}

// tmuxVersionAtLeast reports whether ver parses as a tmux version >= minMaj.minMin.
func tmuxVersionAtLeast(ver string, minMaj, minMin int) (atLeast bool, parsed bool) {
	maj, min, ok := parseTmuxVersionTuple(ver)
	if !ok {
		return false, false
	}
	if maj != minMaj {
		return maj > minMaj, true
	}
	return min >= minMin, true
}

func parseProcState(raw string) string {
	switch cleanField(raw, 16) {
	case store.ProcReadable:
		return store.ProcReadable
	case store.ProcUnreadable:
		return store.ProcUnreadable
	case store.ProcMissing:
		return store.ProcMissing
	default:
		return store.ProcUnknown
	}
}

func parseTriState(raw string) string {
	switch cleanField(raw, 16) {
	case store.TriYes:
		return store.TriYes
	case store.TriNo:
		return store.TriNo
	default:
		return store.TriUnknown
	}
}

func parseCapState(raw string) string {
	switch cleanField(raw, 16) {
	case store.CapInstalled:
		return store.CapInstalled
	case store.CapMissing:
		return store.CapMissing
	case store.CapBroken:
		return store.CapBroken
	default:
		return store.CapUnknown
	}
}

// allowedHostCapKeys is the strict field whitelist accepted by
// parseHostCapabilities. Any other key emitted by a remote host is discarded.
var allowedHostCapKeys = map[string]bool{
	"os":              true,
	"machine":         true,
	"distro":          true,
	"distro_like":     true,
	"proc_stat":       true,
	"proc_environ":    true,
	"python3":         true,
	"python3_ver":     true,
	"python3_sqlite3": true,
	"in_container":    true,
	"is_wsl":          true,
	"tmux":            true,
	"tmux_ver":        true,
	"tmux_sessions":   true,
	"herdr":           true,
	"herdr_ver":       true,
	"probe_done":      true,
}

func isAllowedHostCapKey(k string) bool {
	if allowedHostCapKeys[k] {
		return true
	}
	for _, a := range hostCapAgents {
		if k == "agent_"+a || k == "agent_"+a+"_ver" {
			return true
		}
	}
	return false
}

// parseHostCapabilities parses nonce-tagged key=value lines emitted by
// hostCapsScript. Any missing or unrecognized item stays CapUnknown / "".
func parseHostCapabilities(out, nonce string, checkedAt int64) *store.HostCapabilities {
	caps, _ := parseHostCapabilitiesWithDone(out, nonce, checkedAt)
	return caps
}

func parseHostCapabilitiesWithDone(out, nonce string, checkedAt int64) (*store.HostCapabilities, bool) {
	kv := map[string]string{}
	prefix := nonce + " "
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		k, v, hasEq := strings.Cut(rest, "=")
		if !hasEq || !isAllowedHostCapKey(k) {
			continue
		}
		if len(v) > 256 {
			v = v[:256]
		}
		kv[k] = v
	}
	distro := strings.Trim(cleanField(kv["distro"], 32), "\"'")
	if distro == "" {
		distro = strings.Trim(cleanField(kv["distro_like"], 32), "\"'")
	}
	caps := &store.HostCapabilities{
		Tmux:      parseCapState(kv["tmux"]),
		Herdr:     parseCapState(kv["herdr"]),
		OS:        cleanField(kv["os"], 32),
		Machine:   cleanField(kv["machine"], 32),
		Distro:    distro,
		CheckedAt: checkedAt,
	}
	caps.Arch = normalizeArch(caps.Machine)
	if caps.Tmux == store.CapInstalled {
		caps.TmuxVersion = parseTmuxVersion(kv["tmux_ver"])
		if raw, ok := kv["tmux_sessions"]; ok {
			caps.TmuxSessions = parseTriState(raw)
		}
	}
	if caps.Herdr == store.CapInstalled {
		caps.HerdrVersion = parseHerdrVersion(kv["herdr_ver"])
		if rawVer, hasVer := kv["herdr_ver"]; hasVer && strings.TrimSpace(rawVer) != "" && caps.HerdrVersion == "" {
			// Binary ran or printed non-version output (e.g. error message).
			caps.Herdr = store.CapBroken
		}
	}
	if raw, ok := kv["proc_stat"]; ok {
		caps.ProcStat = parseProcState(raw)
	}
	if raw, ok := kv["proc_environ"]; ok {
		caps.ProcEnviron = parseProcState(raw)
	}
	if raw, ok := kv["python3"]; ok {
		caps.Python3 = parseCapState(raw)
		if caps.Python3 == store.CapInstalled {
			caps.Python3Version = parsePythonVersion(kv["python3_ver"])
			if sraw, sok := kv["python3_sqlite3"]; sok {
				caps.Python3SQLite3 = parseCapState(sraw)
			} else {
				caps.Python3SQLite3 = store.CapUnknown
			}
		} else if caps.Python3 == store.CapMissing {
			caps.Python3SQLite3 = store.CapMissing
		} else if sraw, sok := kv["python3_sqlite3"]; sok {
			caps.Python3SQLite3 = parseCapState(sraw)
		}
	} else if sraw, sok := kv["python3_sqlite3"]; sok {
		caps.Python3SQLite3 = parseCapState(sraw)
	}
	if raw, ok := kv["in_container"]; ok {
		caps.InContainer = parseTriState(raw)
	}
	if raw, ok := kv["is_wsl"]; ok {
		caps.IsWSL = parseTriState(raw)
	}
	var agents map[string]string
	var agentVers map[string]string
	for _, a := range hostCapAgents {
		raw, ok := kv["agent_"+a]
		if !ok {
			continue
		}
		if agents == nil {
			agents = make(map[string]string, len(hostCapAgents))
		}
		st := parseCapState(raw)
		agents[a] = st
		if st == store.CapInstalled {
			if v := parseHerdrVersion(kv["agent_"+a+"_ver"]); v != "" {
				if agentVers == nil {
					agentVers = map[string]string{}
				}
				agentVers[a] = v
			}
		}
	}
	if len(agents) > 0 {
		for _, a := range hostCapAgents {
			if _, ok := agents[a]; !ok {
				agents[a] = store.CapUnknown
			}
		}
		caps.Agents = agents
		caps.AgentVersions = agentVers
	}
	return caps, cleanField(kv["probe_done"], 8) == "1"
}

// hostCapsSupportsAgents reports whether the probed OS and /proc environment
// support Corral's coding agent workbench (Linux with readable /proc/self/stat).
func hostCapsSupportsAgents(caps *store.HostCapabilities) bool {
	if caps == nil {
		return true
	}
	if osNorm := herdr.NormalizeOS(caps.OS); osNorm != "" && osNorm != "linux" {
		return false
	}
	if caps.ProcStat == store.ProcMissing || caps.ProcStat == store.ProcUnreadable {
		return false
	}
	return true
}

// hostCapsHerdrUsable reports whether herdr is installed and runnable (not broken).
func hostCapsHerdrUsable(caps *store.HostCapabilities) bool {
	if caps == nil {
		return false
	}
	if caps.Herdr == store.CapBroken {
		return false
	}
	return caps.Herdr == store.CapInstalled && caps.HerdrVersion != ""
}

// hostCapsTmuxUsable reports whether tmux is installed and meets the minimum
// version (3.0+) when its version is known.
func hostCapsTmuxUsable(caps *store.HostCapabilities) bool {
	if caps == nil || caps.Tmux != store.CapInstalled {
		return false
	}
	if caps.TmuxVersion != "" {
		if ok30, parsed := tmuxVersionAtLeast(caps.TmuxVersion, 3, 0); parsed && !ok30 {
			return false
		}
	}
	return true
}

// HostExperienceLevel computes the highest experience tier a host can reach
// given its auth mode, credential readability, cached/live capabilities, and
// whether the helper daemon (corrald) is currently running.
//
// Rules:
//   - Ask-password (or unreadable saved credential) -> LevelBasic (even with herdr + corrald).
//   - Non-Linux host or unreadable /proc -> LevelBasic (terminal and files only; no agent detection).
//   - Saved credential + runnable herdr + corrald running -> LevelFull.
//   - Saved credential + (runnable herdr OR tmux >= 3.0) -> LevelStandard.
//   - Saved credential + neither runnable herdr nor tmux >= 3.0 (and checked) -> LevelBasic.
//   - Saved credential + capabilities unknown/unchecked -> LevelUnknown ("").
func HostExperienceLevel(auth string, credUnreadable bool, caps *store.HostCapabilities, corraldRunning bool) string {
	if auth == store.AuthAsk || credUnreadable {
		return LevelBasic
	}
	if caps == nil {
		return LevelUnknown
	}
	if !hostCapsSupportsAgents(caps) {
		return LevelBasic
	}
	herdrOK := hostCapsHerdrUsable(caps)
	// Legacy picker/capability caches without a version string still count as
	// usable when herdr == installed and the host has no extended diag probe
	// (no OS/proc_stat fields), so live picker merges don't regress.
	herdrLegacyOK := caps.Herdr == store.CapInstalled && caps.HerdrVersion == "" && caps.OS == "" && caps.ProcStat == ""
	if (herdrOK || herdrLegacyOK) && corraldRunning {
		return LevelFull
	}
	tmuxOK := hostCapsTmuxUsable(caps)
	if herdrOK || herdrLegacyOK || tmuxOK {
		return LevelStandard
	}
	herdrNo := caps.Herdr == store.CapMissing || caps.Herdr == store.CapBroken || (caps.Herdr == store.CapInstalled && !herdrOK && !herdrLegacyOK)
	tmuxNo := caps.Tmux == store.CapMissing || (caps.Tmux == store.CapInstalled && !tmuxOK)
	if herdrNo && tmuxNo {
		return LevelBasic
	}
	return LevelUnknown
}

// SessionExperienceLevel computes the active experience tier of an opened
// terminal session from how it was actually opened plus the host's credential
// and helper daemon state.
func SessionExperienceLevel(persistence, auth string, credUnreadable, corraldRunning bool) string {
	if auth == store.AuthAsk || credUnreadable || persistence == store.PersistNone || persistence == "" {
		return LevelBasic
	}
	if persistence == store.PersistHerdr && corraldRunning {
		return LevelFull
	}
	if persistence == store.PersistTmux || persistence == store.PersistHerdr {
		return LevelStandard
	}
	return LevelBasic
}

// mergeChoicesIntoCapabilities updates a host's cached capabilities with live
// tmux/herdr probe results from OpenPicker (`probeHost`), preserving OS, arch,
// and previously read versions when the tool is still installed.
func mergeChoicesIntoCapabilities(existing *store.HostCapabilities, hc hostChoices, checkedAt int64) *store.HostCapabilities {
	next := store.HostCapabilities{
		Tmux:      store.CapUnknown,
		Herdr:     store.CapUnknown,
		CheckedAt: checkedAt,
	}
	if existing != nil {
		next = *existing
		next.Agents = maps.Clone(existing.Agents)
		next.AgentVersions = maps.Clone(existing.AgentVersions)
		next.CheckedAt = checkedAt
	}
	if hc.Unknown {
		// Partial probe failure: update anything affirmatively detected, keep rest as-is/unknown.
		if hc.Tmux {
			next.Tmux = store.CapInstalled
		}
		if hc.Herdr {
			next.Herdr = store.CapInstalled
		}
		return &next
	}
	if hc.Tmux {
		next.Tmux = store.CapInstalled
	} else {
		next.Tmux = store.CapMissing
		next.TmuxVersion = ""
		next.TmuxSessions = ""
	}
	if hc.Herdr {
		next.Herdr = store.CapInstalled
	} else {
		next.Herdr = store.CapMissing
		next.HerdrVersion = ""
	}
	return &next
}
