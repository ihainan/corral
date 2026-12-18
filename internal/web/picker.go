package web

// Choosing what to open on a host. A host has no fixed choice: opening it
// connects, looks for tmux and herdr there and lists their sessions, and the
// user picks one (or a new tmux session, or a plain shell). The connection
// is kept a short while for the pick, so the host is connected to (and its
// password asked for) once.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
)

// What can be opened.
const (
	openShell   = "shell"    // a plain login shell
	openTmux    = "tmux"     // an existing tmux session (Name)
	openTmuxNew = "tmux_new" // a new tmux session, named by the gateway
	openHerdr   = "herdr"    // a herdr session (Name; "" is herdr's default)
	// A new herdr session, named by the gateway. herdr has no way to start
	// only a new one: a session of that name made meanwhile is attached.
	openHerdrNew = "herdr_new"
	// Probe host and create a new session using whatever multiplexer is
	// available (herdr preferred, then tmux, else plain shell).
	openAutoNew = "auto_new"
)

type openChoice struct {
	Kind         string  `json:"kind"`
	Name         string  `json:"name"`
	SessionID    string  `json:"session_id,omitempty"`
	TmuxSocket   *string `json:"tmux_socket,omitempty"`
	ListedSocket *string `json:"listed_socket,omitempty"`
}

func (c *openChoice) valid() bool {
	switch c.Kind {
	case openShell, openAutoNew:
		return c.Name == "" && c.SessionID == "" && c.TmuxSocket == nil && c.ListedSocket == nil
	case openTmuxNew:
		if c.ListedSocket != nil && !isValidTmuxSocket(*c.ListedSocket) {
			return false
		}
		return c.SessionID == "" && c.TmuxSocket == nil && (c.Name == "" || validTmuxCreateName(c.Name))
	case openHerdrNew:
		return c.SessionID == "" && c.TmuxSocket == nil && c.ListedSocket == nil && (c.Name == "" || herdrNameRE.MatchString(c.Name))
	case openTmux:
		if c.TmuxSocket != nil && !isValidTmuxSocket(*c.TmuxSocket) {
			return false
		}
		if c.ListedSocket != nil && !isValidTmuxSocket(*c.ListedSocket) {
			return false
		}
		if c.SessionID != "" && !tmuxSessionIDRE.MatchString(c.SessionID) {
			return false
		}
		if c.Name != "" {
			return validTmuxSessionName(c.Name)
		}
		return c.SessionID != ""
	case openHerdr:
		return c.SessionID == "" && c.TmuxSocket == nil && c.ListedSocket == nil && (c.Name == "" || herdrNameRE.MatchString(c.Name))
	}
	return false
}

// validSessionDisplayName reports whether s is an acceptable Corral display
// name for a session whose remote multiplexer cannot be renamed (e.g. herdr)
// or a plain shell: 1..64 visible runes, no control characters.
func validSessionDisplayName(s string) bool {
	if s == "" || !utf8.ValidString(s) {
		return false
	}
	n := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return false
		}
		n++
		if n > 64 {
			return false
		}
	}
	return n > 0
}

// herdrDisplayKey normalizes a herdr session name for session_names lookups:
// herdr's default session is stored under "default".
func herdrDisplayKey(name string) string {
	if name == "" {
		return "default"
	}
	return name
}

var tmuxSessionIDRE = regexp.MustCompile(`^\$[0-9]+$`)

// tmuxCmdHelperSh defines tcmd() dispatching to the default socket, -S for
// absolute paths, or -L for validated socket names, reading $tsock.
const tmuxCmdHelperSh = `tcmd() { case "$tsock" in '') tmux -u "$@" ;; /*) tmux -u -S "$tsock" "$@" ;; *) tmux -u -L "$tsock" "$@" ;; esac; }`

// tmuxFindSessionByNameSh resolves $1 (an exact session name, or optional
// '.'/':' -> '_' fallback in $fb_id) to $cur_id using list-sessions instead
// of constructing a "=$1:" target. Requires tcmd() in scope.
const tmuxFindSessionByNameSh = `us=$(printf '\037'); ` +
	`esc="$1"; case "$esc" in *\\*) r="$1"; esc=""; while :; do case "$r" in *\\*) esc="${esc}${r%%\\*}\\\\"; r="${r#*\\}" ;; *) esc="${esc}${r}"; break ;; esac; done ;; esac; ` +
	`alt="$1"; case "$alt" in *[.:]*) r="$alt"; alt=""; while :; do case "$r" in *[.:]*) p="${r%%[.:]*}"; alt="${alt}${p}_"; r="${r#"$p"}"; r="${r#?}" ;; *) alt="${alt}${r}"; break ;; esac; done ;; esac; ` +
	`alt_esc="$alt"; case "$alt_esc" in *\\*) r="$alt"; alt_esc=""; while :; do case "$r" in *\\*) alt_esc="${alt_esc}${r%%\\*}\\\\"; r="${r#*\\}" ;; *) alt_esc="${alt_esc}${r}"; break ;; esac; done ;; esac; ` +
	`cur_id=""; fb_id=""; ` +
	`while IFS= read -r line; do ` +
	`case "$line" in ` +
	`*"$us"*) id=${line%%"$us"*}; nm=${line#*"$us"}; ` +
	`if [ "$nm" = "$1" ]; then cur_id="$id"; break; fi; ` +
	`if [ -z "$fb_id" ] && [ "$nm" = "$alt" ]; then fb_id="$id"; fi ;; ` +
	`*'\037'*) id=${line%%'\037'*}; nm=${line#*'\037'}; ` +
	`if [ "$nm" = "$esc" ]; then cur_id="$id"; break; fi; ` +
	`if [ -z "$fb_id" ] && [ "$nm" = "$alt_esc" ]; then fb_id="$id"; fi ;; ` +
	`esac; ` +
	`done <<EOF
$(tcmd list-sessions -F "#{session_id}${us}#{session_name}" 2>/dev/null)
EOF
`

func sanitizeTmuxSocketArg(sock string) string {
	if !isValidTmuxSocket(sock) {
		return ""
	}
	return sock
}

// tmuxResolveSessionIDCommand resolves name to its immutable tmux #{session_id}
// along with server #{pid}, #{socket_path}, and actual #{session_name} on the
// default tmux socket without mutating anything.
func tmuxResolveSessionIDCommand(name string) string {
	return tmuxResolveSessionIDCommandWithSocket(name, "")
}

// tmuxResolveSessionIDCommandWithSocket is tmuxResolveSessionIDCommand targeting
// an optional tmux socket (-L name or -S /abs/path).
// Exit code 13 ("no_tmux") indicates tmux is not installed; exit code 11
// ("missing") indicates the session was not found.
func tmuxResolveSessionIDCommandWithSocket(name, sock string) string {
	sock = sanitizeTmuxSocketArg(sock)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$2"; ` +
		tmuxCmdHelperSh + `; ` +
		`command -v tmux >/dev/null 2>&1 || { echo no_tmux; exit 13; }; ` +
		tmuxFindSessionByNameSh +
		`[ -n "$cur_id" ] || cur_id="$fb_id"; ` +
		`case "$cur_id" in '$'[0-9]*) case "${cur_id#\$}" in ''|*[!0-9]*) cur_id="" ;; esac;; *) cur_id="" ;; esac; ` +
		`[ -n "$cur_id" ] || { echo missing; exit 11; }; ` +
		`srv=$(tcmd display-message -p -t "$cur_id" '#{pid} #{socket_path}' 2>/dev/null || true); ` +
		`actual=$(tcmd display-message -p -t "$cur_id" '#{session_name}' 2>/dev/null || true); ` +
		`if [ -n "$srv" ]; then printf '%s %s\n' "$cur_id" "$srv"; else printf '%s\n' "$cur_id"; fi; ` +
		`[ -n "$actual" ] && printf '%s\n' "$actual"; exit 0`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(sock)
}

// tmuxResolveSessionByIDCommandWithSocket verifies an already-known immutable
// #{session_id} ($N) on sock and returns its server identity and current name.
func tmuxResolveSessionByIDCommandWithSocket(sessionID, sock string) string {
	if !tmuxSessionIDRE.MatchString(sessionID) {
		sessionID = ""
	}
	sock = sanitizeTmuxSocketArg(sock)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$2"; ` +
		tmuxCmdHelperSh + `; ` +
		`command -v tmux >/dev/null 2>&1 || { echo no_tmux; exit 13; }; ` +
		`[ -n "$1" ] || { echo missing; exit 11; }; ` +
		`cur_id=$(tcmd display-message -p -t "$1" '#{session_id}' 2>/dev/null); ` +
		`[ "$cur_id" = "$1" ] || { echo missing; exit 11; }; ` +
		`srv=$(tcmd display-message -p -t "$cur_id" '#{pid} #{socket_path}' 2>/dev/null || true); ` +
		`actual=$(tcmd display-message -p -t "$cur_id" '#{session_name}' 2>/dev/null || true); ` +
		`if [ -n "$srv" ]; then printf '%s %s\n' "$cur_id" "$srv"; else printf '%s\n' "$cur_id"; fi; ` +
		`[ -n "$actual" ] && printf '%s\n' "$actual"; exit 0`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(sessionID) + " " + sshx.QuoteShell(sock)
}

var tmuxPaneLiveIDRE = regexp.MustCompile(`^%[0-9]+$`)

// tmuxResolvePaneInSessionCommandWithSocket verifies that an exact tmux pane_id
// (%N) still exists (and is not dead) inside the expected tmux session on sock,
// returning the session identity line on match or "missing" (exit 11) otherwise.
func tmuxResolvePaneInSessionCommandWithSocket(paneID, sessionID, sessionName, sock string) string {
	return tmuxResolvePaneInSessionWithPIDCommandWithSocket(paneID, sessionID, sessionName, sock, 0)
}

// tmuxResolvePaneInSessionWithPIDCommandWithSocket extends
// tmuxResolvePaneInSessionCommandWithSocket with an optional wantPanePID check:
// when wantPanePID > 0, the target pane's current #{pane_pid} must equal
// wantPanePID or the command reports "missing" (exit 11), preventing an
// unconfirmed launch check from misidentifying a respawned pane.
func tmuxResolvePaneInSessionWithPIDCommandWithSocket(paneID, sessionID, sessionName, sock string, wantPanePID int64) string {
	if !tmuxPaneLiveIDRE.MatchString(paneID) {
		paneID = ""
	}
	if !tmuxSessionIDRE.MatchString(sessionID) {
		sessionID = ""
	}
	if !validTmuxSessionName(sessionName) {
		sessionName = ""
	}
	sock = sanitizeTmuxSocketArg(sock)
	wantPPIDStr := ""
	if wantPanePID > 0 {
		wantPPIDStr = strconv.FormatInt(wantPanePID, 10)
	}
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`pane="$1"; want_sid="$2"; want_name="$3"; tsock="$4"; want_ppid="$5"; ` +
		tmuxCmdHelperSh + `; ` +
		`command -v tmux >/dev/null 2>&1 || { echo no_tmux; exit 13; }; ` +
		`[ -n "$pane" ] || { echo missing; exit 11; }; ` +
		`found_sid=""; ` +
		`while IFS=$(printf '\t') read -r pid sid pdead sname ppid; do ` +
		`  if [ "$pid" = "$pane" ]; then ` +
		`    [ "$pdead" = "1" ] && { echo missing; exit 11; }; ` +
		`    if [ -n "$want_sid" ] && [ "$sid" != "$want_sid" ]; then echo missing; exit 11; fi; ` +
		`    if [ -z "$want_sid" ] && [ -n "$want_name" ] && [ "$sname" != "$want_name" ]; then echo missing; exit 11; fi; ` +
		`    if [ -n "$want_ppid" ] && [ "$ppid" != "$want_ppid" ]; then echo missing; exit 11; fi; ` +
		`    found_sid="$sid"; break; ` +
		`  fi; ` +
		`done <<EOF_PANES
$(tcmd list-panes -a -F '#{pane_id}	#{session_id}	#{pane_dead}	#{session_name}	#{pane_pid}' 2>/dev/null)
EOF_PANES
` +
		`[ -n "$found_sid" ] || { echo missing; exit 11; }; ` +
		`srv=$(tcmd display-message -p -t "$found_sid" '#{pid} #{socket_path}' 2>/dev/null || true); ` +
		`actual=$(tcmd display-message -p -t "$found_sid" '#{session_name}' 2>/dev/null || true); ` +
		`if [ -n "$srv" ]; then printf '%s %s\n' "$found_sid" "$srv"; else printf '%s\n' "$found_sid"; fi; ` +
		`[ -n "$actual" ] && printf '%s\n' "$actual"; exit 0`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(paneID) + " " + sshx.QuoteShell(sessionID) + " " + sshx.QuoteShell(sessionName) + " " + sshx.QuoteShell(sock) + " " + sshx.QuoteShell(wantPPIDStr)
}

// parseTmuxSessionIdentity parses the output of tmuxResolveSessionIDCommand:
// either "<session_id> <server_pid> <socket_path>" or legacy "<session_id>".
func parseTmuxSessionIdentity(raw string) (sessionID, serverPID, socketPath string) {
	sessionID, serverPID, socketPath, _ = parseTmuxSessionIdentityWithName(raw)
	return sessionID, serverPID, socketPath
}

// parseTmuxSessionIdentityWithName parses the identity line plus optional
// second line containing the session's current #{session_name}.
func parseTmuxSessionIdentityWithName(raw string) (sessionID, serverPID, socketPath, actualName string) {
	trimmed := strings.TrimRight(raw, "\r\n")
	line := trimmed
	rest := ""
	if idx := strings.IndexByte(trimmed, '\n'); idx >= 0 {
		line = trimmed[:idx]
		rest = trimmed[idx+1:]
		if idx2 := strings.IndexByte(rest, '\n'); idx2 >= 0 {
			rest = rest[:idx2]
		}
		rest = strings.TrimSuffix(rest, "\r")
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return "", "", "", ""
	}
	parts := strings.SplitN(line, " ", 3)
	if !tmuxSessionIDRE.MatchString(parts[0]) {
		return "", "", "", ""
	}
	sessionID = parts[0]
	if len(parts) >= 2 && isDigits(parts[1]) {
		if n, err := strconv.ParseInt(parts[1], 10, 64); err == nil && n > 0 {
			serverPID = parts[1]
		}
	}
	if len(parts) == 3 {
		if isValidReportedTmuxSocketPath(parts[2]) {
			socketPath = parts[2]
		}
	}
	if rest != "" {
		nm := unescapeTmuxField(rest)
		if validTmuxSessionName(nm) {
			actualName = nm
		}
	}
	return sessionID, serverPID, socketPath, actualName
}

// tmuxPrefixCommand reads the effective tmux prefix key for session name on
// the default socket (always resolving name via list-sessions, never treating
// a name like "$0" as a session ID).
func tmuxPrefixCommand(name string) string {
	return tmuxPrefixCommandWithSession(name, "", "")
}

// tmuxPrefixCommandWithTarget reads the effective tmux prefix key for target
// (immutable #{session_id} "$N" if it matches tmuxSessionIDRE, otherwise
// session name) on sock. Prefer tmuxPrefixCommandWithSession when the caller
// knows whether it holds a bound session ID or only a session name.
func tmuxPrefixCommandWithTarget(target, sock string) string {
	if tmuxSessionIDRE.MatchString(target) {
		return tmuxPrefixCommandWithSession("", target, sock)
	}
	return tmuxPrefixCommandWithSession(target, "", sock)
}

// tmuxPrefixCommandWithSession reads the effective tmux prefix key for a tmux
// session on sock. When sessionID is a bound immutable #{session_id} ("$N"),
// it is targeted directly; otherwise name is resolved to its #{session_id} via
// list-sessions so a literal session name such as "$0" is never mistaken for
// session ID "$0". Checks the session option first and falls back to the global
// prefix. Output is a single line containing the raw tmux key name (e.g. "C-b",
// "C-a", "M-a"), or empty if unavailable. Exit code 13 indicates tmux is not found.
func tmuxPrefixCommandWithSession(name, sessionID, sock string) string {
	if !tmuxSessionIDRE.MatchString(sessionID) {
		sessionID = ""
	}
	sock = sanitizeTmuxSocketArg(sock)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$2"; tid="$3"; ` +
		tmuxCmdHelperSh + `; ` +
		`command -v tmux >/dev/null 2>&1 || exit 13; ` +
		`p=""; ` +
		`if [ -z "$tid" ] && [ -n "$1" ]; then ` +
		tmuxFindSessionByNameSh +
		`tid="$cur_id"; [ -n "$tid" ] || tid="$fb_id"; ` +
		`fi; ` +
		`if [ -n "$tid" ]; then p=$(tcmd show-options -v -t "$tid" prefix 2>/dev/null || true); fi; ` +
		`if [ -z "$p" ]; then p=$(tcmd show-options -gv prefix 2>/dev/null || true); fi; ` +
		`printf '%s\n' "$p"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(sock) + " " + sshx.QuoteShell(sessionID)
}

// isTmuxCtrlChar reports whether b is a single ASCII punctuation/digit symbol
// accepted with Ctrl (matching web/src/terminal/keys.ts ctrlChar, excluding
// backslash which conflicts with macro token escaping).
func isTmuxCtrlChar(b byte) bool {
	switch b {
	case '@', '[', ']', '^', '_', '-', '?', '2', '3', '4', '5', '6', '7', '8':
		return true
	}
	return false
}

// isTmuxMetaSafeChar reports whether b is a single printable ASCII character
// accepted with Meta/Alt (excluding quotes, backslash, comma, whitespace).
func isTmuxMetaSafeChar(b byte) bool {
	if b < 0x21 || b > 0x7e {
		return false
	}
	switch b {
	case '"', '\'', '\\', ',':
		return false
	}
	return true
}

// parseTmuxPrefix strictly validates a tmux prefix key name returned by
// `tmux show-options` (only accepting C-x, M-x, or C-M-x / M-C-x forms that
// map unambiguously to terminal key bytes) and returns its normalized form.
func parseTmuxPrefix(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 16 || strings.ContainsAny(s, " \t\r\n") {
		return "", false
	}
	var ctrl, meta bool
	rest := s
	for {
		if strings.HasPrefix(rest, "C-") && !ctrl {
			ctrl = true
			rest = rest[2:]
		} else if strings.HasPrefix(rest, "M-") && !meta {
			meta = true
			rest = rest[2:]
		} else {
			break
		}
	}
	if !ctrl && !meta {
		return "", false
	}
	prefix := ""
	if ctrl {
		prefix += "C-"
	}
	if meta {
		prefix += "M-"
	}
	if strings.EqualFold(rest, "Space") {
		return prefix + "Space", true
	}
	if len(rest) != 1 {
		return "", false
	}
	b := rest[0]
	if ctrl {
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if (b >= 'a' && b <= 'z') || isTmuxCtrlChar(b) {
			return prefix + string(b), true
		}
		return "", false
	}
	if isTmuxMetaSafeChar(b) {
		return prefix + string(b), true
	}
	return "", false
}

// tmuxRenameCommand renames an existing tmux session on the default socket.
func tmuxRenameCommand(oldName, newName, boundID string) string {
	return tmuxRenameCommandWithSocket(oldName, newName, boundID, "")
}

// tmuxRenameCommandWithSocket renames an existing tmux session identified by
// boundID (must match tmuxSessionIDRE) from oldName to newName on sock after
// verifying boundID still carries oldName and newName does not already exist.
// Never constructs a name-based -t target and never falls back to renaming by
// name when boundID is empty or missing.
// Exit codes: 10 ("duplicate"), 11 ("missing"), 12 ("mismatch").
func tmuxRenameCommandWithSocket(oldName, newName, boundID, sock string) string {
	if !tmuxSessionIDRE.MatchString(boundID) {
		boundID = ""
	}
	sock = sanitizeTmuxSocketArg(sock)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$4"; ` +
		tmuxCmdHelperSh + `; ` +
		`command -v tmux >/dev/null 2>&1 || { echo missing; exit 11; }; ` +
		`[ -n "$3" ] || { echo missing; exit 11; }; ` +
		`us=$(printf '\037'); ` +
		`old_esc=$(printf '%s' "$1" | sed 's/\\/\\\\/g'); ` +
		`new_esc=$(printf '%s' "$2" | sed 's/\\/\\\\/g'); ` +
		`new_alt=$(printf '%s' "$2" | tr '.:' '__'); ` +
		`new_alt_esc=$(printf '%s' "$new_alt" | sed 's/\\/\\\\/g'); ` +
		`found_bound=""; bound_name=""; other_old=0; dup=0; ` +
		`while IFS= read -r line; do ` +
		`case "$line" in ` +
		`*"$us"*) id=${line%%"$us"*}; nm=${line#*"$us"}; ` +
		`if [ "$id" = "$3" ]; then found_bound=1; bound_name="$nm"; ` +
		`else ` +
		`[ "$nm" = "$1" ] && other_old=1; ` +
		`if [ "$nm" = "$2" ] || [ "$nm" = "$new_alt" ]; then dup=1; fi; ` +
		`fi ;; ` +
		`*'\037'*) id=${line%%'\037'*}; nm=${line#*'\037'}; ` +
		`if [ "$id" = "$3" ]; then found_bound=1; bound_name="$nm"; ` +
		`else ` +
		`[ "$nm" = "$old_esc" ] && other_old=1; ` +
		`if [ "$nm" = "$new_esc" ] || [ "$nm" = "$new_alt_esc" ]; then dup=1; fi; ` +
		`fi ;; ` +
		`esac; ` +
		`done <<EOF
$(tcmd list-sessions -F "#{session_id}${us}#{session_name}" 2>/dev/null)
EOF
` +
		`if [ -z "$found_bound" ]; then ` +
		`if [ "$other_old" = 1 ]; then echo mismatch; exit 12; fi; ` +
		`echo missing; exit 11; ` +
		`fi; ` +
		`if [ "$bound_name" != "$1" ] && [ "$bound_name" != "$old_esc" ]; then echo mismatch; exit 12; fi; ` +
		`if [ "$dup" = 1 ]; then echo duplicate; exit 10; fi; ` +
		`out=$(tcmd rename-session -t "$3" -- "$2" 2>&1) && { ` +
		`actual=$(tcmd display-message -p -t "$3" '#{session_name}' 2>/dev/null || true); ` +
		`printf '%s\n' "$3"; [ -n "$actual" ] && printf '%s\n' "$actual"; exit 0; }; ` +
		`case "$out" in *"duplicate session"*) echo duplicate; exit 10;; *"can't find session"*|*"no server running"*) echo missing; exit 11;; esac; ` +
		`printf "%s\n" "$out" >&2; exit 1`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(oldName) + " " + sshx.QuoteShell(newName) + " " + sshx.QuoteShell(boundID) + " " + sshx.QuoteShell(sock)
}

// What a host has to choose from.
type tmuxSession struct {
	ID         string `json:"id,omitempty"`
	Name       string `json:"name"`
	Windows    int    `json:"windows"`
	Attached   bool   `json:"attached"` // a client is attached (elsewhere, or a Corral terminal)
	ServerPID  string `json:"-"`        // tmux server #{pid}, when available
	SocketPath string `json:"-"`        // tmux server #{socket_path}, when available
}

type herdrChoice struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Default     bool   `json:"default"`
	Running     bool   `json:"running"` // a stopped one starts again when opened
}

type hostChoices struct {
	Tmux       bool          `json:"tmux"` // installed
	TmuxSocket string        `json:"tmux_socket"`
	TmuxList   []tmuxSession `json:"tmux_sessions"`
	Herdr      bool          `json:"herdr"`
	HerdrList  []herdrChoice `json:"herdr_sessions"`
	// The host could not be asked (it took too long, or failed): a new tmux
	// session and a plain shell are offered.
	Unknown bool `json:"unknown,omitempty"`
	// Experience level summary computed from this probe, host auth, and corrald state.
	CorraldRunning  bool   `json:"corrald_running,omitempty"`
	ExperienceLevel string `json:"experience_level,omitempty"`
}

const probeTimeout = 6 * time.Second

// tmuxListCommandForSocket lists the tmux sessions on sock
// ("session_id\x1fwindows\x1fattached\x1fpid\x1fsocket_path\x1fsession_name"),
// after a line "tmux" if tmux is installed. No tmux server running is no
// sessions; any other failure fails the command. Fixed script; sock is
// validated and shell-quoted.
func tmuxListCommandForSocket(sock string) string {
	sock = sanitizeTmuxSocketArg(sock)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$1"; ` +
		tmuxCmdHelperSh + `; ` +
		`command -v tmux >/dev/null 2>&1 || exit 0; echo tmux; ` +
		`us=$(printf '\037'); ` +
		`out=$(tcmd list-sessions -F "#{session_id}${us}#{session_windows}${us}#{session_attached}${us}#{pid}${us}#{socket_path}${us}#{session_name}" 2>&1) && { printf "%s\n" "$out"; exit 0; }; ` +
		`case "$out" in *"no server running"*|*"(No such file or directory)"*) exit 0;; esac; ` +
		`printf "%s\n" "$out" >&2; exit 1`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(sock)
}

type tmuxProbeState int

const (
	tmuxProbeUnknown tmuxProbeState = iota
	tmuxProbeMissing
	tmuxProbeInstalled
)

// splitUnescapeTmuxN decodes a tmux list-sessions line delimited by raw 0x1F
// or tmux 3.5a+ `\037` into at most cols fields, unescaping `\\` and `\ooo`
// byte-for-byte.
func splitUnescapeTmuxN(line string, cols int) []string {
	fields := make([]string, 0, cols)
	buf := make([]byte, 0, 64)
	for i := 0; i < len(line); {
		inLast := len(fields) == cols-1
		if line[i] == 0x1f && !inLast {
			fields = append(fields, string(buf))
			buf = buf[:0]
			i++
			continue
		}
		if line[i] == '\\' {
			if i+1 < len(line) && line[i+1] == '\\' {
				buf = append(buf, '\\')
				i += 2
				continue
			}
			if i+3 < len(line) && isOctalDigit(line[i+1]) && isOctalDigit(line[i+2]) && isOctalDigit(line[i+3]) {
				v := int(line[i+1]-'0')*64 + int(line[i+2]-'0')*8 + int(line[i+3]-'0')
				if v <= 255 {
					if v == 0x1f && !inLast {
						fields = append(fields, string(buf))
						buf = buf[:0]
					} else {
						buf = append(buf, byte(v))
					}
					i += 4
					continue
				}
			}
		}
		buf = append(buf, line[i])
		i++
	}
	fields = append(fields, string(buf))
	return fields
}

func parseTmuxListOutput(raw string) (state tmuxProbeState, list []tmuxSession) {
	if strings.TrimSpace(raw) == "" {
		return tmuxProbeMissing, nil
	}
	lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r") != "tmux" {
		return tmuxProbeUnknown, nil
	}
	for _, rawLine := range lines[1:] {
		l := strings.TrimSuffix(rawLine, "\r")
		if l == "" {
			continue
		}
		if f := splitUnescapeTmuxN(l, 6); len(f) == 6 && tmuxSessionIDRE.MatchString(f[0]) && validTmuxSessionName(f[5]) {
			n, _ := strconv.Atoi(f[1])
			a, _ := strconv.Atoi(f[2])
			ts := tmuxSession{ID: f[0], Name: f[5], Windows: n, Attached: a > 0}
			if isDigits(f[3]) {
				if pid, perr := strconv.ParseInt(f[3], 10, 64); perr == nil && pid > 0 {
					ts.ServerPID = f[3]
				}
			}
			if isValidReportedTmuxSocketPath(f[4]) {
				ts.SocketPath = f[4]
			}
			list = append(list, ts)
			continue
		}
		if f := splitUnescapeTmuxN(l, 4); len(f) == 4 && tmuxSessionIDRE.MatchString(f[0]) && validTmuxSessionName(f[3]) {
			n, _ := strconv.Atoi(f[1])
			a, _ := strconv.Atoi(f[2])
			list = append(list, tmuxSession{ID: f[0], Name: f[3], Windows: n, Attached: a > 0})
			continue
		}
		// Legacy 3-column "name|windows|attached" format (used by minimal stand-in mocks).
		if f := strings.Split(l, "|"); len(f) == 3 && validTmuxSessionName(f[0]) {
			n, _ := strconv.Atoi(f[1])
			a, _ := strconv.Atoi(f[2])
			list = append(list, tmuxSession{Name: f[0], Windows: n, Attached: a > 0})
		}
	}
	return tmuxProbeInstalled, list
}

func probeTmux(ctx context.Context, c *ssh.Client, sock string) (state tmuxProbeState, list []tmuxSession, err error) {
	out, err := sshx.Output(ctx, c, tmuxListCommandForSocket(sock), 512<<10)
	if err != nil {
		return tmuxProbeUnknown, nil, err
	}
	st, parsed := parseTmuxListOutput(string(out))
	return st, parsed, nil
}

func tmuxSessions(ctx context.Context, c *ssh.Client, sock string) (installed bool, list []tmuxSession, err error) {
	state, list, err := probeTmux(ctx, c, sock)
	return state == tmuxProbeInstalled, list, err
}

// maxListed bounds the herdr sessions offered in the picker. tmux sessions are
// returned in full and paginated client-side with search + "Show more".
const maxListed = 100

// probeHost asks the host what it has. tmux and herdr are probed independently
// so a tmux error (e.g. a stale socket returning Connection refused) never hides
// a working herdr installation or its sessions.
func probeHost(ctx context.Context, c *ssh.Client, tmuxSocket string) hostChoices {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out := hostChoices{TmuxSocket: tmuxSocket, TmuxList: []tmuxSession{}, HerdrList: []herdrChoice{}}
	tmuxInstalled, tmuxList, tmuxErr := tmuxSessions(ctx, c, tmuxSocket)
	if tmuxErr != nil {
		out.Unknown = true
	} else {
		out.Tmux = tmuxInstalled
		if tmuxList != nil {
			out.TmuxList = tmuxList
		}
	}
	if ctx.Err() != nil {
		out.Unknown = true
		return out
	}
	list, err := herdr.Discover(ctx, c)
	switch {
	case err == nil:
		out.Herdr = true
		// Running ones first (herdr's own order within each).
		for _, running := range []bool{true, false} {
			for _, si := range list {
				if si.Running == running && herdrNameRE.MatchString(si.Name) && len(out.HerdrList) < maxListed {
					out.HerdrList = append(out.HerdrList, herdrChoice{Name: si.Name, Default: si.Default, Running: si.Running})
				}
			}
		}
	case errors.Is(err, herdr.ErrNotInstalled):
	default:
		out.Unknown = true
	}
	return out
}

func (c hostChoices) any() bool { return c.Tmux || c.Herdr || c.Unknown }

// newTmuxName is a session name for a new tmux session: "corral-<user>",
// then with -2, -3… after it, the first not taken.
func newTmuxName(username string, taken []tmuxSession) string {
	used := map[string]bool{}
	for _, t := range taken {
		used[t.Name] = true
	}
	return newMuxName(username, used)
}

// newHerdrName is the same for herdr, after all its sessions, stopped ones
// included (a stopped one of the name would be started instead).
func newHerdrName(username string, taken []herdr.SessionInfo) string {
	used := map[string]bool{}
	for _, t := range taken {
		used[t.Name] = true
	}
	return newMuxName(username, used)
}

func newMuxName(username string, used map[string]bool) string {
	base := defaultTmuxSession(username)
	if !used[base] {
		return base
	}
	for i := 2; ; i++ {
		suffix := "-" + strconv.Itoa(i)
		name := base
		if len(name)+len(suffix) > 64 {
			name = name[:64-len(suffix)]
		}
		if !used[name+suffix] {
			return name + suffix
		}
	}
}

// Connections kept for a pick ---------------------------------------------

const (
	pendingTTL      = time.Minute
	maxPendingConns = 3 // per user; the oldest goes
)

type pendingConn struct {
	owner, host int64
	cfg         string // the host configuration it was made with
	login       string // the login it was made for
	client      *ssh.Client
	at          time.Time
	timer       *time.Timer
}

type pendingConns struct {
	mu     sync.Mutex
	m      map[string]*pendingConn
	closed bool // the server is shutting down: nothing is kept
}

// put keeps a connection for the owner's pick and returns its token.
func (p *pendingConns) put(owner, host int64, cfg, login string, c *ssh.Client) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	token := hex.EncodeToString(b)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		go c.Close()
		return token // (never found)
	}
	if p.m == nil {
		p.m = map[string]*pendingConn{}
	}
	var mine []*pendingConn
	for _, pc := range p.m {
		if pc.owner == owner {
			mine = append(mine, pc)
		}
	}
	for len(mine) >= maxPendingConns {
		oldest := 0
		for i, pc := range mine {
			if pc.at.Before(mine[oldest].at) {
				oldest = i
			}
		}
		p.dropLocked(mine[oldest])
		mine = append(mine[:oldest], mine[oldest+1:]...)
	}
	pc := &pendingConn{owner: owner, host: host, cfg: cfg, login: login, client: c, at: time.Now()}
	pc.timer = time.AfterFunc(pendingTTL, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.m[token] == pc {
			p.dropLocked(pc)
		}
	})
	p.m[token] = pc
	return token
}

// dropLocked closes a kept connection; p.mu is held.
func (p *pendingConns) dropLocked(pc *pendingConn) {
	for t, x := range p.m {
		if x == pc {
			delete(p.m, t)
		}
	}
	pc.timer.Stop()
	go pc.client.Close()
}

// take returns the connection kept under token, if it is the owner's, for
// that host, made for the same login with the host's current configuration;
// nil otherwise. A connection that does not match is closed.
func (p *pendingConns) take(token string, owner, host int64, cfg, login string) *ssh.Client {
	if token == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pc := p.m[token]
	if pc == nil || pc.owner != owner {
		return nil
	}
	if pc.host != host || pc.cfg != cfg || pc.login != login {
		p.dropLocked(pc)
		return nil
	}
	delete(p.m, token)
	pc.timer.Stop()
	return pc.client
}

// dropHost closes the connections kept for a host (edited, deleted).
func (p *pendingConns) dropHost(owner, host int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pc := range p.m {
		if pc.owner == owner && pc.host == host {
			p.dropLocked(pc)
		}
	}
}

// dropLogins closes the connections kept for a user's logins that match
// (signed out, disabled, password changed).
func (p *pendingConns) dropLogins(owner int64, match func(login string) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pc := range p.m {
		if pc.owner == owner && match(pc.login) {
			p.dropLocked(pc)
		}
	}
}

// shutdown closes every kept connection and keeps no more.
func (p *pendingConns) shutdown() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, pc := range p.m {
		p.dropLocked(pc)
	}
}

// Opens being connected or asked at once, per user: each holds an SSH
// handshake and a probe (a terminal slot is only taken to start one).
const maxConnectingOpens = 4

type openSlots struct {
	mu sync.Mutex
	n  map[int64]int
}

func (o *openSlots) acquire(user int64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n == nil {
		o.n = map[int64]int{}
	}
	if o.n[user] >= maxConnectingOpens {
		return false
	}
	o.n[user]++
	return true
}

func (o *openSlots) release(user int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n[user]--; o.n[user] <= 0 {
		delete(o.n, user)
	}
}

// runningChoice is a Corral terminal of the host that is running now.
type runningChoice struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"` // what it runs in: shell, tmux or herdr
	Name        string  `json:"name"`
	SessionID   string  `json:"session_id,omitempty"`
	TmuxSocket  *string `json:"tmux_socket,omitempty"`
	DisplayName string  `json:"display_name,omitempty"`
	Title       string  `json:"title"`
	CreatedAt   int64   `json:"created_at"`
}

// sameMux is true for two names of one tmux or herdr session: for herdr, ""
// is its default session, which is named "default".
func sameMux(kind, a, b string) bool {
	if kind == openHerdr {
		if a == "" {
			a = "default"
		}
		if b == "" {
			b = "default"
		}
	}
	return a == b
}

// sessionChoice is what a running session was opened as.
func sessionKind(persistence string) string {
	switch persistence {
	case store.PersistTmux:
		return openTmux
	case store.PersistHerdr:
		return openHerdr
	}
	return openShell
}
