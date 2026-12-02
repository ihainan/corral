package web

import (
	"context"
	"maps"
	"regexp"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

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
const agentExtraPathSh = `shbase=$(basename "${SHELL:-/bin/sh}" 2>/dev/null)
lpath=
case "$shbase" in
  bash|zsh|sh|dash|ksh|ash|fish)
    lpath=$("${SHELL:-/bin/sh}" -lc "env" </dev/null 2>/dev/null | sed -n "s/^PATH=//p" | tail -n 1)
    ;;
esac
[ -n "$lpath" ] && PATH="$lpath:$PATH"
` + agentSupplementPathBody

// hostCapsScript inspects remote OS, architecture, tmux, herdr, and installed
// agent CLIs in a single POSIX sh command with a per-run hex nonce ($1) prefix
// so login banners or profile output cannot confuse parsing. Contains no single
// quotes or backslashes so it runs identically under sh, bash, zsh, dash, and
// fish.
const hostCapsScript = `N=$1
` + agentExtraPathSh + `
say() { echo; echo "$N $1=$2"; }
os=$(uname -s 2>/dev/null)
[ -n "$os" ] && say os "$os"
mach=$(uname -m 2>/dev/null)
[ -n "$mach" ] && say machine "$mach"
if command -v tmux >/dev/null 2>&1; then
  say tmux installed
  tv=$(tmux -V 2>/dev/null | head -n 1)
  [ -n "$tv" ] && say tmux_ver "$tv"
else
  say tmux missing
fi
if command -v herdr >/dev/null 2>&1; then
  say herdr installed
  hv=$(herdr --version 2>/dev/null | head -n 1)
  [ -n "$hv" ] || hv=$(herdr version 2>/dev/null | head -n 1)
  [ -n "$hv" ] && say herdr_ver "$hv"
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
exit 0
`

// hostCapsCommand returns the exact remote command executed during a host
// capability check.
func hostCapsCommand(nonce string) string {
	return "sh -c " + sshx.QuoteShell(hostCapsScript) + " corral " + sshx.QuoteShell(nonce)
}

// probeHostCapabilities checks tmux/herdr presence & versions and OS/arch over
// an existing authenticated SSH client, without opening any extra long-lived
// connection. On timeout or error, unreadable items stay CapUnknown / "".
func probeHostCapabilities(ctx context.Context, c *ssh.Client, checkedAt int64) *store.HostCapabilities {
	if checkedAt == 0 {
		checkedAt = time.Now().Unix()
	}
	nonce := installNonce()
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := sshx.Exec(pctx, c, hostCapsCommand(nonce), 16<<10, sshx.ExecOptions{
		Interactive: true,
		AwaitSlot:   2 * time.Second,
	})
	if err != nil && len(out.Out) == 0 {
		return &store.HostCapabilities{
			Tmux:      store.CapUnknown,
			Herdr:     store.CapUnknown,
			CheckedAt: checkedAt,
		}
	}
	return parseHostCapabilities(string(out.Out), nonce, checkedAt)
}

var (
	tmuxVerRE  = regexp.MustCompile(`(?i)\btmux\s+([^\s]+)`)
	herdrVerRE = regexp.MustCompile(`(?i)\bv?(\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z.-]+)?)\b`)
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

func parseCapState(raw string) string {
	switch strings.TrimSpace(raw) {
	case store.CapInstalled:
		return store.CapInstalled
	case store.CapMissing:
		return store.CapMissing
	default:
		return store.CapUnknown
	}
}

// parseHostCapabilities parses nonce-tagged key=value lines emitted by
// hostCapsScript. Any missing or unrecognized item stays CapUnknown / "".
func parseHostCapabilities(out, nonce string, checkedAt int64) *store.HostCapabilities {
	kv := map[string]string{}
	prefix := nonce + " "
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		k, v, hasEq := strings.Cut(rest, "=")
		if !hasEq {
			continue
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
	}
	if caps.Herdr == store.CapInstalled {
		caps.HerdrVersion = parseHerdrVersion(kv["herdr_ver"])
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
	return caps
}

// HostExperienceLevel computes the highest experience tier a host can reach
// given its auth mode, credential readability, cached/live capabilities, and
// whether the helper daemon (corrald) is currently running.
//
// Rules:
//   - Ask-password (or unreadable saved credential) -> LevelBasic (even with herdr + corrald).
//   - Saved credential + herdr installed + corrald running -> LevelFull.
//   - Saved credential + (tmux installed OR herdr installed) -> LevelStandard.
//   - Saved credential + both tmux and herdr confirmed missing -> LevelBasic.
//   - Saved credential + capabilities unknown/unchecked -> LevelUnknown ("").
func HostExperienceLevel(auth string, credUnreadable bool, caps *store.HostCapabilities, corraldRunning bool) string {
	if auth == store.AuthAsk || credUnreadable {
		return LevelBasic
	}
	if caps == nil {
		return LevelUnknown
	}
	if caps.Herdr == store.CapInstalled && corraldRunning {
		return LevelFull
	}
	if caps.Herdr == store.CapInstalled || caps.Tmux == store.CapInstalled {
		return LevelStandard
	}
	if caps.Tmux == store.CapMissing && caps.Herdr == store.CapMissing {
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
	}
	if hc.Herdr {
		next.Herdr = store.CapInstalled
	} else {
		next.Herdr = store.CapMissing
		next.HerdrVersion = ""
	}
	return &next
}
