package web

// The conversation view: Claude Code's own log of the session running in the
// terminal's focused pane (herdr) or active pane (tmux), read over the
// session's SSH connection and shown as turns. Nothing is installed on the
// host: the pane is matched to its Claude Code process by the environment
// herdr and tmux give the processes they start, the process to its session
// by the file Claude Code keeps for each running process
// (~/.claude/sessions/<pid>.json), and the session to its log by name.
//
// Only the session's owner reads it. Someone watching a shared session sees
// the screen; the log holds the whole history, which is more than that.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	convoLocateTTL = 10 * time.Second // a pane's binding to a log is checked again after this
	// convoWeakTTL: a weak one's (see convoState.weak), by a scan held while
	// it runs — reads wait on it: less often (keys go by the scan anyway).
	convoWeakTTL    = 30 * time.Second
	convoTitleSlack = 64 << 10         // the name is looked for this far into what is read too: a row of it the read's start cuts is whole there
	convoIdle       = 10 * time.Minute // a log nobody reads is forgotten after this
	convoTail       = 4 << 20          // bytes read from the end of a log when it is first opened
	convoStep       = 2 << 20          // bytes read at most by one request after that
	convoOlderStep  = 4 << 20          // bytes read from before what was read, when asked for (?older=1)
	convoLocateMax  = 256 << 10        // output of the locating script
	convoStatesMax  = 64               // conversation states kept at once
	convoReadLimit  = 15 * time.Second // a read the host has not answered by then is given up
	convoLongMax    = 1 << 20          // a line longer than a read, once its images' data is left out, kept up to this
	convoLongScan   = 32 << 20         // a line longer than an older part is read whole up to this (Codex's messages with images run to 11 MB)
)

// b64Strip leaves out of a line, written to it in parts, the base64 an
// image carries: a "data" string longer than b64Run that is base64 alone
// (Claude Code's image blocks and tool results), or the base64 of an
// "image_url" data address ("data:image/png;base64,…": Codex's), emptied of
// it. Any other string is kept as it was, so what is left stays the JSON it
// was: only base64 characters, which need no escaping, are ever left out.
type b64Strip struct {
	inData   bool   // in such a string, while it may be base64
	url      bool   // (an image_url: its "data:…;base64," first)
	held     []byte // what of it is held, until it is known whether it is
	dropping bool   // it is: left out, to its closing quote
}

const b64Run = 4096

var (
	dataKey = []byte(`"data":"`)
	urlKey  = []byte(`"image_url":"`)
)

func isB64(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '='
}

func (b *b64Strip) write(dst, src []byte) []byte {
	for len(src) > 0 {
		if b.inData && b.url {
			// (Its address's head, kept, to ";base64,"; not that, a string kept as it is.)
			c := src[0]
			if c == '"' || c == '\\' || len(b.held) > 100 {
				dst = append(dst, b.held...)
				b.inData, b.url, b.held = false, false, b.held[:0]
				continue
			}
			b.held = append(b.held, c)
			src = src[1:]
			if bytes.HasSuffix(b.held, []byte(";base64,")) && bytes.HasPrefix(b.held, []byte("data:")) {
				dst = append(dst, b.held...)
				b.url, b.held = false, b.held[:0]
			}
			continue
		}
		if b.inData {
			n := 0
			for n < len(src) && isB64(src[n]) {
				n++
			}
			if !b.dropping {
				b.held = append(b.held, src[:n]...)
				if len(b.held) > b64Run {
					b.held, b.dropping = b.held[:0], true
				}
			}
			src = src[n:]
			if len(src) == 0 {
				return dst
			}
			// (Another character: the string's end, or not base64 after all.)
			if !b.dropping {
				dst = append(dst, b.held...)
			}
			b.inData, b.dropping, b.held = false, false, b.held[:0]
			continue
		}
		i := bytes.IndexByte(src, '"')
		if i < 0 {
			return append(dst, src...)
		}
		dst = append(dst, src[:i+1]...)
		src = src[i+1:]
		for _, k := range [][]byte{dataKey, urlKey} {
			if bytes.HasSuffix(dst, k) && (len(dst) == len(k) || dst[len(dst)-len(k)-1] != '\\') {
				b.inData, b.url = true, bytes.Equal(k, urlKey)
			}
		}
	}
	return dst
}

// end: the line has ended.
func (b *b64Strip) end(dst []byte) []byte {
	if b.inData && !b.dropping {
		dst = append(dst, b.held...)
	}
	b.inData, b.url, b.dropping, b.held = false, false, false, b.held[:0]
	return dst
}

// convoLocateCommand prints, for each Claude Code process of the user that
// is still running, a NUL-terminated record of key=value lines: its pid, its
// start time (/proc/<pid>/stat field 22), whether it is in front on its
// terminal (its process group is the terminal's foreground one), the start
// time its session file
// records (a file left by a process that ended, whose pid was then reused,
// does not match), the session id, the log found for it and when that log
// was last written, and the herdr or
// tmux pane it runs in, the terminal its input is (/proc/<pid>/fd/0) and
// its ancestors (pid and name, nearest first). With mode "tmux" a first
// record gives the active pane of the named tmux session, its server's pid,
// the pane's terminal and its title (in one query: they go together); given
// a pane (tmuxPane, validated), a second that pane's terminal. Linux only (/proc):
// elsewhere it prints the record "noproc". Fixed script; the mode and the
// validated tmux session name are its only arguments.
// codexArgsAwk reads a Codex's command line (its words split by \001, its
// program first): want=sub, its subcommand — its first word after options
// and their values, none after "--"; a first word that is no subcommand
// (one known, or a word like one), a sentence say, is the prompt it was
// started with: none, interactive. want=fork, want=resume: of "codex fork
// <id>", "codex resume <id>", the id.
// (No ' in it: put between ' in the scripts.)
const codexArgsAwk = `BEGIN { RS = "\001" } NR == 1 { next } skip { skip = 0; next }
  /^--$/ { exit } /^-/ { if ($0 ~ /^(-[cmpsaCi]|--(config|model|profile|sandbox|ask-for-approval|cd|image|add-dir|local-provider|remote|remote-auth-token-env|enable|disable))$/) skip = 1; next }
  { n++; a[n] = $0; if (n == 2) exit }
  END {
    s = a[1]
    if (s != "" && s !~ /^[a-z][a-z0-9-]*$/) s = ""
    if ((want "") == "sub") print s
    else if ((s "") == (want "") && length(a[2]) == 36 && a[2] ~ /^[0-9a-fA-F-]+$/) print tolower(a[2])
  }`

var (
	errPaneForbidden  = errors.New("pane does not belong to this tmux session")
	errPaneMissing    = errors.New("pane does not exist in this tmux session")
	errPaneUnverified = errors.New("pane ownership could not be verified")
)

const (
	exitTmuxPaneMoved    = 22
	exitCheckFailed      = 24
	exitCheckFailedTyped = 27
)

func isPaneMovedExit(err error) bool {
	var exitErr *sshx.ExitError
	return errors.As(err, &exitErr) && exitErr.Status == exitTmuxPaneMoved
}

// tmuxTargetID carries the immutable tmux identity bound to a Corral session
// (server PID + session_id + optional socket path). Used by read/send/rewind
// scripts to atomically verify pane ownership inside the same remote shell.
type tmuxTargetID struct {
	SessionID  string
	ServerPID  string
	SocketPath string
}

var defaultTmuxSocketRE = regexp.MustCompile(`^/(?:private/)?tmp/tmux-[0-9]+/default$`)

// isDefaultTmuxSocketPath reports whether p is empty or the standard default
// tmux socket path (e.g. /tmp/tmux-1000/default). corrald's TmuxExecutor talks
// to the host's default tmux socket and verifies #{pid} against ServerPID;
// custom/non-default sockets fall back to SSH where -S <socket> is passed.
func isDefaultTmuxSocketPath(p string) bool {
	return p == "" || defaultTmuxSocketRE.MatchString(p)
}

func sanitizeTmuxTarget(id tmuxTargetID) tmuxTargetID {
	if !tmuxSessionIDRE.MatchString(id.SessionID) {
		id.SessionID = ""
	}
	if !isDigits(id.ServerPID) {
		id.ServerPID = ""
	}
	if !isValidTmuxSocket(id.SocketPath) {
		id.SocketPath = ""
	}
	return id
}

func tmuxTargetOf(sess *term.Session) tmuxTargetID {
	if sess == nil || sess.CurrentPersistence() != "tmux" {
		return tmuxTargetID{}
	}
	srv, sock := sess.CurrentTmuxServerIdentity()
	if sock == "" || !isValidTmuxSocket(sock) {
		sock = sess.CurrentTmuxSocket()
	}
	return sanitizeTmuxTarget(tmuxTargetID{
		SessionID:  sess.CurrentTmuxSessionID(),
		ServerPID:  srv,
		SocketPath: sock,
	})
}

func (s *Server) ensureTmuxTarget(ctx context.Context, sess *term.Session) tmuxTargetID {
	id := tmuxTargetOf(sess)
	if sess == nil || sess.CurrentPersistence() != "tmux" || id.SessionID != "" || sess.Client() == nil || s == nil {
		return id
	}
	bctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	s.bindTmuxSessionIDOnAttach(bctx, sess)
	return tmuxTargetOf(sess)
}

// tmuxCheckPaneSh defines tcmd and check_tmux_pane for fixed remote scripts.
// Expects: pane, sidwant, pidwant, tsock in scope.
// Verifies #{pid} (when pidwant is non-empty), #{session_id} == sidwant, and
// #{pane_id} == pane on the bound tmux socket without mutating tmux state.
const tmuxCheckPaneSh = `unset TMUX TMUX_PANE
` + tmuxCmdHelperSh + `
check_tmux_pane() {
  [ -n "$sidwant" ] || return 1
  _ti=$(tcmd display-message -p -t "$pane" '#{pid} #{session_id} #{pane_id}' 2>/dev/null 9>&- | head -c 160 | tr -d '\n')
  [ -n "$_ti" ] || return 1
  _gpid=${_ti%% *}; _tr=${_ti#* }
  [ "$_tr" != "$_ti" ] || return 1
  _gsid=${_tr%% *}; _gp=${_tr#* }
  [ "$_gp" != "$_tr" ] || return 1
  [ -z "$pidwant" ] || [ "$_gpid" = "$pidwant" ] || return 1
  [ "$_gsid" = "$sidwant" ] && [ "$_gp" = "$pane" ] || return 1
}
`

func validSessionPane(persistence, pane string) bool {
	switch persistence {
	case "herdr":
		return herdrPane.MatchString(pane)
	case "tmux":
		return tmuxPane.MatchString(pane)
	case persistACP:
		return pane == "" || pane == persistACP
	default:
		return herdrPane.MatchString(pane)
	}
}

func convoStateKey(sess *term.Session, pane string) string {
	p := sess.CurrentPersistence()
	if p == persistACP {
		return sess.ID + "\x00" + persistACP
	}
	if p == "herdr" || (p == "tmux" && pane != "") {
		return sess.ID + "\x00" + pane
	}
	return sess.ID + "\x00"
}

func convoLocateCommand(mode, tmuxName, tmuxPane string) string {
	return convoLocateWith(mode, tmuxName, tmuxPane, "", "")
}

func convoLocateTmuxWithIdentity(tmuxName, tmuxSessionID, tmuxServerPID, tmuxSocketPath, tmuxPane string) string {
	if !tmuxSessionIDRE.MatchString(tmuxSessionID) {
		tmuxSessionID = ""
	}
	if !isDigits(tmuxServerPID) {
		tmuxServerPID = ""
	}
	if !isValidTmuxSocket(tmuxSocketPath) {
		tmuxSocketPath = ""
	}
	return convoLocateWithSession("tmux", tmuxName, tmuxPane, "", "", tmuxSessionID, tmuxServerPID, tmuxSocketPath)
}

func convoLocateTmuxAllCommand() string {
	return convoLocateTmuxAllWithSocket("")
}

func convoLocateTmuxAllWithSocket(tmuxSocketPath string) string {
	return convoLocateTmuxAllWithSocketAndExits(tmuxSocketPath, false)
}

func convoLocateTmuxAllWithSocketAndExits(tmuxSocketPath string, withExits bool) string {
	return convoLocateTmuxAllWithSocketAndExitsTokens(tmuxSocketPath, withExits, nil, nil)
}

func convoLocateTmuxAllWithSocketAndExitsTokens(tmuxSocketPath string, withExits bool, readTokens, deleteTokens []string) string {
	if !isValidTmuxSocket(tmuxSocketPath) {
		tmuxSocketPath = ""
	}
	return convoLocateWithSessionExitsTokens("tmux_all", "", "", "watch", "", "", "", tmuxSocketPath, withExits, readTokens, deleteTokens)
}

func convoLocateTmuxAllWithSocketAndExitsTokenSpecsCleanup(tmuxSocketPath string, withExits bool, readSpecs, deleteSpecs []wrapperTokenSpec, keepTokens []string, allowOrphanCleanup bool) string {
	if !isValidTmuxSocket(tmuxSocketPath) {
		tmuxSocketPath = ""
	}
	return convoLocateWithSessionExitsTokenSpecsCleanup("tmux_all", "", "", "watch", "", "", "", tmuxSocketPath, withExits, readSpecs, deleteSpecs, keepTokens, allowOrphanCleanup)
}

// hostObserveProbeCommand builds the single merged read-only host observation
// probe used by HostObserver when corrald is absent:
//  1. Enumerates `herdr session list --json` (if installed).
//  2. Discovers live tmux sockets from default socket, configuredTmuxSocket,
//     and /proc/[0-9]*/environ TMUX=<socket_path>,<pid>,<idx> of active coding
//     agent processes (never blind full-filesystem scanning), then lists panes
//     on each unique socket.
//  3. Runs the shared /proc coding-agent locate scan.
func hostObserveProbeCommand(configuredTmuxSocket string) string {
	if !isValidTmuxSocket(configuredTmuxSocket) {
		configuredTmuxSocket = ""
	}
	return convoLocateWithSessionExitsTokenSpecsCleanup("host_observe", "", "", "watch", "", "", "", configuredTmuxSocket, true, nil, nil, nil, false)
}

// tmuxCheckPaneCommand performs a lightweight read-only check of one tmux
// pane's server PID, session ID, TTY, and title without scanning /proc.
func tmuxCheckPaneCommand(socketPath, tmuxName, boundID, boundServerPID, pane string) string {
	if !isValidTmuxSocket(socketPath) {
		socketPath = ""
	}
	if !tmuxSessionIDRE.MatchString(boundID) {
		boundID = ""
	}
	if !isDigits(boundServerPID) {
		boundServerPID = ""
	}
	if !tmuxPane.MatchString(pane) {
		pane = ""
	}
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
unset TMUX TMUX_PANE
tsock=$1 name=$2 sidwant=$3 pidwant=$4 pane=$5
[ -n "$pane" ] || { printf 'panemissing=1\0'; exit 0; }
` + tmuxCmdHelperSh + `
want=$sidwant
if [ -z "$want" ] && [ -n "$name" ]; then
  us=$(printf '\037')
  esc=$(printf '%s' "$name" | sed 's/\\/\\\\/g')
  while IFS= read -r line; do
    case "$line" in
      *"$us"*) id=${line%%"$us"*}; nm=${line#*"$us"}; [ "$nm" = "$name" ] && { want="$id"; break; } ;;
      *'\037'*) id=${line%%'\037'*}; nm=${line#*'\037'}; [ "$nm" = "$esc" ] && { want="$id"; break; } ;;
    esac
  done <<EOF
$(tcmd list-sessions -F "#{session_id}${us}#{session_name}" 2>/dev/null)
EOF
fi
info=$(tcmd display-message -p -t "$pane" '#{pid} #{session_id} #{pane_id} #{pane_tty} #{pane_title}' 2>/dev/null | head -c 800 | tr -d '\n')
[ -n "$info" ] || { printf 'panemissing=1\0'; exit 0; }
gpid=${info%% *}; rest=${info#* }
gsid=${rest%% *}; rest=${rest#* }
gpane=${rest%% *}; rest=${rest#* }
if [ "$gpane" != "$pane" ]; then
  printf 'paneother=1\0'; exit 0
fi
if [ -n "$pidwant" ] && [ "$gpid" != "$pidwant" ]; then
  printf 'paneother=1\0'; exit 0
fi
if [ -n "$want" ] && [ "$gsid" = "$want" ]; then
  gtty=${rest%% *}
  gtitle=
  case $rest in *' '*) gtitle=${rest#* };; esac
  printf 'tmux=%s %s %s %s\0' "$pane" "$gpid" "$gtty" "$gtitle"
  printf 'panetty=%s\0' "$gtty"
  printf 'panetitle=%s\0' "$gtitle"
elif [ -n "$gsid" ]; then
  printf 'paneother=1\0'
else
  printf 'panemissing=1\0'
fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(socketPath) + " " + sshx.QuoteShell(tmuxName) + " " + sshx.QuoteShell(boundID) + " " + sshx.QuoteShell(boundServerPID) + " " + sshx.QuoteShell(pane)
}

// ocPaneOwn: what a scan of OpenCode's processes only found is enough for
// pane: an OpenCode there, and each one there run from the pane's shell —
// none by another program there (a Claude Code or Codex of the pane, say,
// whose record that scan has not: the whole one would pick that before it).
func ocPaneOwn(procs []convoProc, pane, socket string) bool {
	any := false
	for _, p := range procs {
		if p.agent != "opencode" || p.herdrPane != pane || p.herdrSocket != socket {
			continue
		}
		any = true
		for _, a := range p.anc {
			if a.comm == "herdr" {
				break
			}
			if !ocShells[a.comm] {
				return false
			}
		}
	}
	return any
}

// (Shells a pane runs its program from: none of them an agent.)
var ocShells = map[string]bool{"sh": true, "bash": true, "zsh": true, "fish": true, "dash": true, "ksh": true, "mksh": true, "tcsh": true, "csh": true, "nu": true, "xonsh": true, "elvish": true, "ash": true}

// convoLocateOpenCodeCommand is convoLocateCommand of the user's OpenCode
// processes only: no Claude Code's session files read, no Codex's open
// files — most of a scan's time on a host of many Codexes, and nothing an
// OpenCode's pane is told by. (What tells which of its database's sessions
// it is at, and whether another OpenCode runs where it does, is all among
// OpenCode's.)
func convoLocateOpenCodeCommand(mode, tmuxName string) string {
	return convoLocateWith(mode, tmuxName, "", "", "opencode")
}

// convoLocateTimesCommand is convoLocateCommand that also says when each
// JSON log was last written by its records (logts): reading their ends,
// which the list's times ask for now and then, and nothing else does.
func convoLocateTimesCommand(mode, tmuxName string) string {
	return convoLocateWith(mode, tmuxName, "", "times", "")
}

const convoLocateJSONHelpersSh = `# (A JSON field of the session file's text c, as grep would find its first:
# "key" *: *, then the value up to its closing quote (str) or its digits
# after any quotes (num): v.)
json_after() {
  v=; r=${c#*\"$1\"}
  [ "$r" != "$c" ] || return 0
  while :; do case $r in ' '*) r=${r# };; *) break;; esac; done
  case $r in :*) r=${r#:};; *) return 0;; esac
  while :; do case $r in ' '*) r=${r# };; *) break;; esac; done
}
json_str() {
  json_after "$1"; [ -n "$r" ] || return 0
  case $r in '"'*) r=${r#\"}; case $r in *'"'*) v=${r%%\"*};; esac;; esac
}
json_str_esc() {
  json_after "$1"; [ -n "$r" ] || return 0
  case $r in '"'*) r=${r#\"};; *) return 0;; esac
  v=
  while :; do
    case $r in
    *'"'*)
      _jsh=${r%%\"*}
      _jst=${r#*\"}
      _jsb=$_jsh _jso=0
      while :; do
        case $_jsb in *\\) _jsb=${_jsb%\\}; _jso=$((1 - _jso));; *) break;; esac
      done
      if [ "$_jso" = 1 ]; then
        v=$v$_jsh\"
        r=$_jst
      else
        v=$v$_jsh
        break
      fi ;;
    *) v=; break ;;
    esac
  done
}
# Clip JSON-escaped session name v to at most 200 bytes on a UTF-8 character
# boundary without leaving a dangling trailing backslash, partial \uXXXX, or
# unpaired high surrogate (\uD800-\uDBFF).
clip_sname() {
  [ "${#v}" -le 50 ] && return 0
  v=$(printf '%s\n' "$v" | LC_ALL=C awk 'BEGIN{for(i=128;i<256;i++)ord[sprintf("%c",i)]=i}{
    s=$0
    if(length(s)>200){
      s=substr(s,1,200)
      n=length(s); c=0
      while(n>0){b=ord[substr(s,n,1)]; if(b>=128&&b<192){c++;n--}else break}
      if(n>0){b=ord[substr(s,n,1)]; need=(b>=240?4:(b>=224?3:(b>=192?2:1))); if(c+1<need) s=substr(s,1,n-1)}else if(c>0){s=""}
      n=length(s); bs=0
      while(n>0&&substr(s,n,1)=="\\"){bs++;n--}
      if(bs%2==1) s=substr(s,1,length(s)-1)
      if(match(s,/\\u([0-9a-fA-F]([0-9a-fA-F][0-9a-fA-F]?)?)?$/)){
        u=RSTART-1; bs=0
        while(u>0&&substr(s,u,1)=="\\"){bs++;u--}
        if(bs%2==0) s=substr(s,1,RSTART-1)
      }
      if(match(s,/\\u[dD][89aAbB][0-9a-fA-F][0-9a-fA-F]$/)){
        u=RSTART-1; bs=0
        while(u>0&&substr(s,u,1)=="\\"){bs++;u--}
        if(bs%2==0) s=substr(s,1,RSTART-1)
      }
    }
    printf "%s", s
  }')
}
`

func convoLocateWith(mode, tmuxName, tmuxPane, times, only string) string {
	return convoLocateWithSession(mode, tmuxName, tmuxPane, times, only, "", "", "")
}

func convoLocateWithSession(mode, tmuxName, tmuxPane, times, only, tmuxSessionID, tmuxServerPID, tmuxSocketPath string) string {
	return convoLocateWithSessionExitsTokens(mode, tmuxName, tmuxPane, times, only, tmuxSessionID, tmuxServerPID, tmuxSocketPath, false, nil, nil)
}

func convoLocateWithSessionExitsTokens(mode, tmuxName, tmuxPane, times, only, tmuxSessionID, tmuxServerPID, tmuxSocketPath string, withExits bool, readTokens, deleteTokens []string) string {
	var rSpecs, dSpecs []wrapperTokenSpec
	for _, t := range readTokens {
		rSpecs = append(rSpecs, wrapperTokenSpec{Token: t})
	}
	for _, t := range deleteTokens {
		dSpecs = append(dSpecs, wrapperTokenSpec{Token: t})
	}
	return convoLocateWithSessionExitsTokenSpecs(mode, tmuxName, tmuxPane, times, only, tmuxSessionID, tmuxServerPID, tmuxSocketPath, withExits, rSpecs, dSpecs, readTokens)
}

func convoLocateWithSessionExitsTokenSpecs(mode, tmuxName, tmuxPane, times, only, tmuxSessionID, tmuxServerPID, tmuxSocketPath string, withExits bool, readSpecs, deleteSpecs []wrapperTokenSpec, keepTokens []string) string {
	return convoLocateWithSessionExitsTokenSpecsCleanup(mode, tmuxName, tmuxPane, times, only, tmuxSessionID, tmuxServerPID, tmuxSocketPath, withExits, readSpecs, deleteSpecs, keepTokens, true)
}

func convoLocateWithSessionExitsTokenSpecsCleanup(mode, tmuxName, tmuxPane, times, only, tmuxSessionID, tmuxServerPID, tmuxSocketPath string, withExits bool, readSpecs, deleteSpecs []wrapperTokenSpec, keepTokens []string, allowOrphanCleanup bool) string {
	deadFmt := `#{pane_dead}`
	startTimeFmt := ""
	exitsCollect := ""
	panesKey := "tmuxpanes"
	if withExits {
		deadFmt = `#{?pane_dead,1:#{pane_dead_status}:#{pane_dead_signal},0}`
		startTimeFmt = `${us}#{start_time}`
		panesKey = "tmuxpanes_v2"
		if sn := wrapperReadAndProbeTokenSpecsSnippetWithCleanup(readSpecs, deleteSpecs, keepTokens, allowOrphanCleanup); sn != "" {
			exitsCollect = "\n" + sn
		}
	}
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
mode=$1 times=$4 only=$5 sidwant=$6 pidwant=$7 tsock=$8
` + tmuxCmdHelperSh + `
if [ "$mode" = host_observe ]; then
  unset TMUX TMUX_PANE
  us=$(printf '\037')
  if command -v herdr >/dev/null 2>&1; then
    hj=$(herdr session list --json 2>/dev/null | head -c 65536)
    [ -n "$hj" ] && printf 'obsherdr=%s\0' "$hj"
  else
    printf 'obsherdr_missing=1\0'
  fi
  if command -v tmux >/dev/null 2>&1; then
    _obs_seen_socks=""
    _obs_all_tp=""
    _obs_trunc=0
    _obs_add_sock() {
      _s="$1"
      _rs=""
      case "$_s" in
        '') _rs=$(tmux -u display-message -p '#{socket_path}' 2>/dev/null | head -n 1) ;;
        /*) _rs=$(tmux -u -S "$_s" display-message -p '#{socket_path}' 2>/dev/null | head -n 1) ;;
        *)  _rs=$(tmux -u -L "$_s" display-message -p '#{socket_path}' 2>/dev/null | head -n 1) ;;
      esac
      [ -n "$_rs" ] || return 0
      case "
$_obs_seen_socks
" in
        *"
$_rs
"*) return 0 ;;
      esac
      _obs_seen_socks="$_obs_seen_socks
$_rs"
      case "$_s" in
        '') _one=$(tmux -u list-panes -a -F "#{socket_path}${us}#{pid}${us}#{session_id}${us}#{session_name}${us}#{session_attached}${us}#{window_id}${us}#{window_index}${us}#{window_name}${us}#{window_active}${us}#{window_zoomed_flag}${us}#{?automatic-rename,1,0}${us}#{pane_id}${us}#{pane_index}${us}#{pane_pid}${us}#{pane_tty}${us}#{pane_current_command}${us}#{pane_current_path}${us}#{pane_active}${us}` + deadFmt + `${us}#{?@corral_ephemeral,1,0}${us}#{host_short}` + startTimeFmt + `${us}#{pane_title}" 2>/dev/null) ;;
        /*) _one=$(tmux -u -S "$_s" list-panes -a -F "#{socket_path}${us}#{pid}${us}#{session_id}${us}#{session_name}${us}#{session_attached}${us}#{window_id}${us}#{window_index}${us}#{window_name}${us}#{window_active}${us}#{window_zoomed_flag}${us}#{?automatic-rename,1,0}${us}#{pane_id}${us}#{pane_index}${us}#{pane_pid}${us}#{pane_tty}${us}#{pane_current_command}${us}#{pane_current_path}${us}#{pane_active}${us}` + deadFmt + `${us}#{?@corral_ephemeral,1,0}${us}#{host_short}` + startTimeFmt + `${us}#{pane_title}" 2>/dev/null) ;;
        *)  _one=$(tmux -u -L "$_s" list-panes -a -F "#{socket_path}${us}#{pid}${us}#{session_id}${us}#{session_name}${us}#{session_attached}${us}#{window_id}${us}#{window_index}${us}#{window_name}${us}#{window_active}${us}#{window_zoomed_flag}${us}#{?automatic-rename,1,0}${us}#{pane_id}${us}#{pane_index}${us}#{pane_pid}${us}#{pane_tty}${us}#{pane_current_command}${us}#{pane_current_path}${us}#{pane_active}${us}` + deadFmt + `${us}#{?@corral_ephemeral,1,0}${us}#{host_short}` + startTimeFmt + `${us}#{pane_title}" 2>/dev/null) ;;
      esac
      [ -n "$_one" ] || return 0
      if [ -n "$_obs_all_tp" ]; then
        _obs_all_tp="$_obs_all_tp
$_one"
      else
        _obs_all_tp="$_one"
      fi
      if [ "$(printf '%s' "$_obs_all_tp" | wc -c)" -gt 262144 ]; then
        _obs_trunc=1
      fi
    }
    _obs_add_sock ""
    [ -n "$tsock" ] && _obs_add_sock "$tsock"
    if [ -r /proc/self/stat ]; then
      for _pd in /proc/[0-9]*; do
        [ -O "$_pd" ] || continue
        [ -r "$_pd/comm" ] && [ -r "$_pd/environ" ] || continue
        IFS= read -r _pc <"$_pd/comm" 2>/dev/null || continue
        _is_ag=0
        case "$_pc" in
          claude|codex|agy|antigravity|opencode|devin|pi) _is_ag=1 ;;
          node|bun) grep -q 'claude' "$_pd/cmdline" 2>/dev/null && _is_ag=1 ;;
          [0-9]*.[0-9]*) case $(readlink "$_pd/exe" 2>/dev/null) in */claude/*) _is_ag=1 ;; esac ;;
        esac
        [ "$_is_ag" = 1 ] || continue
        _tm=$(tr '\0\n' '\n\001' <"$_pd/environ" 2>/dev/null | sed -n 's/^TMUX=//p' | head -n 1)
        _sp=${_tm%%,*}
        case "$_sp" in
          /*) [ -S "$_sp" ] && _obs_add_sock "$_sp" ;;
        esac
        [ "$_obs_trunc" = 1 ] && break
      done
    fi
    if [ "$_obs_trunc" = 1 ]; then
      printf 'tmuxpanes_err=truncated\0'
    elif [ -n "$_obs_all_tp" ]; then
      printf '` + panesKey + `=%s\0' "$_obs_all_tp"
    else
      printf '` + panesKey + `=\0'
    fi
  fi
elif [ "$mode" = tmux_all ]; then
  unset TMUX TMUX_PANE
  us=$(printf '\037')
  if tp=$(tcmd list-panes -a -F "#{socket_path}${us}#{pid}${us}#{session_id}${us}#{session_name}${us}#{session_attached}${us}#{window_id}${us}#{window_index}${us}#{window_name}${us}#{window_active}${us}#{window_zoomed_flag}${us}#{?automatic-rename,1,0}${us}#{pane_id}${us}#{pane_index}${us}#{pane_pid}${us}#{pane_tty}${us}#{pane_current_command}${us}#{pane_current_path}${us}#{pane_active}${us}` + deadFmt + `${us}#{?@corral_ephemeral,1,0}${us}#{host_short}` + startTimeFmt + `${us}#{pane_title}" 2>/dev/null); then
    if [ "$(printf '%s' "$tp" | wc -c)" -gt 262144 ]; then
      printf 'tmuxpanes_err=truncated\0'
    else
      printf '` + panesKey + `=%s\0' "$tp"
    fi
  else
    printf 'tmuxpanes_err=failed\0'
  fi` + exitsCollect + `
elif [ "$mode" = tmux ]; then
  unset TMUX TMUX_PANE
  want=$sidwant
  if [ -z "$want" ] && [ -n "$2" ]; then
    us=$(printf '\037')
    esc=$(printf '%s' "$2" | sed 's/\\/\\\\/g')
    while IFS= read -r line; do
      case "$line" in
        *"$us"*) id=${line%%"$us"*}; nm=${line#*"$us"}; [ "$nm" = "$2" ] && { want="$id"; break; } ;;
        *'\037'*) id=${line%%'\037'*}; nm=${line#*'\037'}; [ "$nm" = "$esc" ] && { want="$id"; break; } ;;
      esac
    done <<EOF
$(tcmd list-sessions -F "#{session_id}${us}#{session_name}" 2>/dev/null)
EOF
  fi
  t=
  if [ -n "$want" ]; then
    t=$(tcmd display-message -p -t "$want:" '#{pane_id} #{pid} #{pane_tty} #{pane_title}' 2>/dev/null | head -c 800 | tr -d '\n')
  fi
  printf 'tmux=%s\0' "$t"
  if [ -n "$3" ]; then
    got_info=$(tcmd display-message -p -t "$3" '#{pid} #{session_id}' 2>/dev/null | head -c 96 | tr -d '\n')
    got_pid=${got_info%% *}
    got=${got_info#* }
    [ "$got_info" != "$got" ] || { got_pid=""; got="$got_info"; }
    if [ -n "$pidwant" ] && [ -n "$got_pid" ] && [ "$got_pid" != "$pidwant" ]; then
      printf 'paneother=1\0'
    elif [ -n "$want" ] && [ "$got" = "$want" ]; then
      pt=$(tcmd display-message -p -t "$3" '#{pane_tty}' 2>/dev/null | head -c 200 | tr -d '\n')
      printf 'panetty=%s\0' "$pt"
      ptt=$(tcmd display-message -p -t "$3" '#{pane_title}' 2>/dev/null | head -c 400 | tr -d '\n')
      printf 'panetitle=%s\0' "$ptt"
    elif [ -n "$got" ]; then
      printf 'paneother=1\0'
    else
      printf 'panemissing=1\0'
    fi
  fi
fi
[ -r /proc/self/stat ] || { printf 'noproc\0'; exit 0; }
# (The host's clock now: when its processes were seen, by the clock they
# started by.)
printf 'hostnow=%s\0' "$(date +%s 2>/dev/null)"
_bid=
{ IFS= read -r _bid </proc/sys/kernel/random/boot_id; } 2>/dev/null || _bid=
[ -n "$_bid" ] && printf 'bootid=%s\0' "$_bid"
nl=$(printf '\nx'); nl=${nl%x}
btime=$(sed -n 's/^btime \([0-9]*\)$/\1/p' /proc/stat 2>/dev/null); hz=$(getconf CLK_TCK 2>/dev/null)
case $hz in ''|*[!0-9]*|0) hz=;; esac
` + codexFdsSh + agyFdsSh + devinFdsSh + piFdsSh + `
# Codex's subcommand ($1 its pid): its first word after options and their
# values ("codex -p exec" is no exec; "codex -c x=1 exec" is), none after
# "--". Those that do not converse (exec, review, …) are no agent to type to.
# (A sentence there is the prompt it was started with: none — codexArgsAwk.)
codex_sub() {
  tr '\0' '\001' <"/proc/$1/cmdline" 2>/dev/null | awk -v want=sub '` + codexArgsAwk + `'
}
# ("codex resume <id>": the conversation it was started at.)
codex_resume_of() {
  tr '\0' '\001' <"/proc/$1/cmdline" 2>/dev/null | awk -v want=resume '` + codexArgsAwk + `'
}
` + convoEndpointSh + claudeConfigDirSh + `
# A process's record: what it is, where its log is, and where it runs.
rec() { # pid start fg procstart sid log agent [via]
  if [ "$mode" = host_observe ]; then
    env=$(tr '\0\n' '\n\001' <"/proc/$1/environ" 2>/dev/null | grep -E '^(HERDR_PANE_ID|HERDR_SOCKET_PATH|TMUX|TMUX_PANE|CORRAL_PARENT_PANE|CORRAL_PARENT_TERM|CORRAL_PARENT_SESSION)=' | head -c 4096)
  else
    env=$(tr '\0\n' '\n\001' <"/proc/$1/environ" 2>/dev/null | grep -E '^(HERDR_PANE_ID|HERDR_SOCKET_PATH|TMUX|TMUX_PANE)=' | head -c 4096)
  fi
  link_of "/proc/$1/fd/0" 200; tty=$l
  # (Read with the shell's own read: a process started for each step of
  # each of them, as many as there are, is most of what this takes.)
  anc= a=$1 i=0
  while [ "$i" -lt 40 ]; do
    ppid_of "$a"; a=$pp
    case $a in ''|0|1) break;; esac
    read_all "/proc/$a/comm" ''; c=$x
    case $c in *[!A-Za-z0-9._+-]*) c=$(printf '%s' "$c" | head -c 32 | tr -c 'A-Za-z0-9._+-' _);; esac
    anc="$anc$a:$c,"
    i=$((i + 1))
  done
  link_of "/proc/$1/cwd" 1024; cwd=$l
  # (When it was last written, asked for ("times": the list's, now and
  # then): a JSON log by its records' own times, as Claude Code touches its
  # log every hour it runs, nothing written. The latest of them near its
  # end that is not ahead of now: a record's own comes after the older ones
  # of what it holds, and is never ahead. Their fractions made nine digits
  # long, to be compared as text.)
  lw= lt=; [ -n "$6" ] && lw=$(stat -c %Y "$6" 2>/dev/null)
  if { [ "$times" = times ] || [ "$times" = watch ]; } && [ -n "$6" ] && [ "${6%.jsonl}" != "$6" ]; then
    lt=$(tail -c 262144 "$6" 2>/dev/null | grep -aEo '"(timestamp|created_at)" *: *"20[0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9:.]*Z"' | cut -d'"' -f4 |
      awk -v now="$(date -u +%Y-%m-%dT%H:%M:%S).999999999" '{ t = $0; sub(/Z$/, "", t); if (t !~ /\./) t = t "."; i = index(t, "."); t = substr(t, 1, i) substr(substr(t, i + 1) "000000000", 1, 9) }
        (t "") <= (now "") && (t "") > (k "") { k = t; m = $0 } END { print m }')
  fi
  # Where its requests go and how it signs in (see claude_ep, codex_ep):
  # read where a conversation is shown, not in the rounds the list makes,
  # which are over every agent of the host.
  ep= auth= ac=
  if [ "$times" != times ] && [ "$times" != watch ]; then
    case $7 in
    claude) claude_ep "$1" "$cwd";;
    codex) codex_ep "$1";;
    esac
  fi
  _sn_line=
  [ -n "$_rec_sname" ] && _sn_line="sname=$_rec_sname$nl"
  if [ "$mode" = tmux_all ] || [ "$mode" = host_observe ]; then
    printf 'pid=%s\nstart=%s\nbtime=%s\nhz=%s\nfg=%s\nprocstart=%s\nsid=%s\nlog=%s\nlogmtime=%s\nlogts=%s\ntty=%s\ncwd=%s\nanc=%s\nagent=%s\nvia=%s\nep=%s\nauth=%s\nac=%s\nprocstatus=%s\nwaitingfor=%s\nlogstate=%s\n%s%s\0' "$1" "$2" "$btime" "$hz" "$3" "$4" "$5" "$6" "$lw" "$lt" "$tty" "$cwd" "$anc" "$7" "${8-}" "$ep" "$auth" "$ac" "$_rec_pst" "$_rec_pwf" "$_rec_lst" "$_sn_line" "$env"
    _rec_sname= _rec_pst= _rec_pwf= _rec_lst=
  else
    printf 'pid=%s\nstart=%s\nbtime=%s\nhz=%s\nfg=%s\nprocstart=%s\nsid=%s\nlog=%s\nlogmtime=%s\nlogts=%s\ntty=%s\ncwd=%s\nanc=%s\nagent=%s\nvia=%s\nep=%s\nauth=%s\nac=%s\n%s%s\0' "$1" "$2" "$btime" "$hz" "$3" "$4" "$5" "$6" "$lw" "$lt" "$tty" "$cwd" "$anc" "$7" "${8-}" "$ep" "$auth" "$ac" "$_sn_line" "$env"
    _rec_sname=
  fi
}
# (A file's lines joined by $2, as tr would put it in place of each
# newline, the last one's left out: x. The shell's own: a name of a
# process may have a newline in it.)
read_all() {
  x= y=
  { while IFS= read -r y; do x=$x$y$2; done; x=$x$y; } <"$1" 2>/dev/null
}
# (Its start time and whether it is in front on its terminal: st, fg. The
# fields after its name, which may have spaces and parentheses in it, read
# from after the last ") ".)
stat_of() {
  read_all "/proc/$1/stat" ' '; stat=$x
  set -f; set -- ${stat##*) }; set +f
  st=${20-}; pgrp=${3-}; tpgid=${6-}
  [ "${stat##*) }" != "$stat" ] || st=
  fg=0; [ -n "$pgrp" ] && [ "$pgrp" = "$tpgid" ] && fg=1
  case $st in ''|*[!0-9]*) return 1;; esac
}
# (A process's parent, from the same file: pp.)
ppid_of() {
  pp=; read_all "/proc/$1/stat" ' '; s=$x
  case $s in *') '*) ;; *) return 0;; esac
  set -f; set -- ${s##*) }; set +f
  pp=${2-}
}
# (Where a link points, as one line of at most $2 bytes: l. The shell's
# own where it is one line and short enough to be within that however its
# characters are counted; else cut and joined as head and tr would.)
link_of() {
  l=$(readlink "$1" 2>/dev/null)
  case $l in
  *"$nl"*) l=$(printf '%s' "$l" | head -c "$2" | tr -d '\n');;
  *) [ "${#l}" -le $(($2 / 4)) ] || l=$(printf '%s' "$l" | head -c "$2");;
  esac
}
` + convoLocateJSONHelpersSh + `json_num() {
  json_after "$1"; [ -n "$r" ] || return 0
  while :; do case $r in '"'*) r=${r#\"};; *) break;; esac; done
  v=${r%%[!0-9]*}
}
# Claude Code: each process's session file names its session (under its own
# CLAUDE_CONFIG_DIR when set, else $HOME/.claude).
# (only=opencode: of OpenCode's processes only; only=pids:<list>: only the
# foreground PIDs reported by herdr pane.process_info.)
_seen_claude=
emit_claude() { # pid sessionfile cfgdir
  _ecpid=$1 _ecf=$2 _eccfg=$3
  case " $_seen_claude " in *" $_ecpid "*) return 0;; esac
  [ -f "$_ecf" ] && [ -r "/proc/$_ecpid/environ" ] || return 1
  stat_of "$_ecpid" || return 1
  c=$(head -c 65536 "$_ecf" 2>/dev/null | tr -d '\n')
  json_str sessionId; sid=$v
  json_num procStart; ps=$v
  case $ps in ''|*[!0-9]*) return 1;; esac
  [ "$ps" = "$st" ] || return 1
  case $sid in *[!0-9a-fA-F-]*) return 1;; ????????-????-????-????-????????????) ;; *) return 1;; esac
  # (Not a side question's copy of a conversation — a "claude -p" the
  # gateway runs, marked so in its environment (read by its NULs: no value
  # can pass for the mark) — which writes a file here
  # while it runs, under a session of its own: no agent to show or type to.
  # A "claude -p" of the person's own is found as before. side_question.go)
  json_str entrypoint
  if [ "$v" = sdk-cli ] && tr '\0\n' '\n\001' <"/proc/$_ecpid/environ" 2>/dev/null | grep -qx 'CORRAL_SIDE_COPY=1'; then _seen_claude="$_seen_claude $_ecpid"; return 0; fi
  log= _ln=0
  if [ ! -L "$_eccfg/projects" ]; then
    for l in "$_eccfg"/projects/*/"$sid".jsonl; do
      case $l in *"$nl"*) continue;; esac
      [ -f "$l" ] && [ ! -L "$l" ] && [ ! -L "${l%/*}" ] || continue
      _ln=$((_ln + 1))
      if [ "$_ln" -eq 1 ]; then log=$l; else log=; fi
    done
  fi
  if [ "$_ln" -gt 1 ]; then
    _ecreal=$(cd -- "$_eccfg" 2>/dev/null && pwd -P)
    _fdm=0
    for _fd in "/proc/$_ecpid"/fd/*; do
      _fdt=$(readlink "$_fd" 2>/dev/null) || continue
      case $_fdt in
      *"$nl"*) continue;;
      "$_eccfg"/projects/*/"$sid".jsonl) ;;
      *)
        if [ -n "$_ecreal" ]; then
          case $_fdt in
          "$_ecreal"/projects/*/"$sid".jsonl) ;;
          *) continue;;
          esac
        else
          continue
        fi ;;
      esac
      [ -f "$_fdt" ] && [ ! -L "$_fdt" ] && [ ! -L "${_fdt%/*}" ] || continue
      if [ "$_fdm" -eq 0 ]; then
        log=$_fdt _fdm=1
      elif [ "$log" != "$_fdt" ]; then
        log= _fdm=2
        break
      fi
    done
  fi
  _seen_claude="$_seen_claude $_ecpid"
  _rec_sname= _rec_pst= _rec_pwf=
  # Known limitation: json_str_esc uses json_after, which matches the first
  # "name" key anywhere in the JSON; Claude Code's sessions/<pid>.json currently
  # has no nested object containing a "name" field.
  json_str_esc name; clip_sname; _rec_sname=$v
  if [ "$mode" = tmux_all ] || [ "$mode" = host_observe ]; then
    json_str status; _rec_pst=$v
    json_str waitingFor; _rec_pwf=$v
  fi
  rec "$_ecpid" "$st" "$fg" "$ps" "$sid" "$log" claude
  return 0
}
codexes= opencodes= agys= devins= pis=
case $only in
tree:*)
  _t=${only#tree:}
  _shell=${_t%%:*}
  _fg=${_t#*:}
  _fast_inc=0 _cand_n=0 _one_kind= _one_pid= _one_f= _one_cfg=
  case $_shell in ''|*[!0-9]*) _fast_inc=1;; esac
  if [ "$_fast_inc" = 0 ] && [ -O "/proc/$_shell" ]; then
    ppid_of "$_shell"
    case $pp in ''|0|1|*[!0-9]*) _fast_inc=1;; *)
      read_all "/proc/$pp/comm" ''
      [ "$x" = herdr ] || _fast_inc=1 ;;
    esac
  else
    _fast_inc=1
  fi
  _tree=
  if [ "$_fast_inc" = 0 ]; then
    _ps=$(ps -e -o pid=,ppid= 2>/dev/null || ps -o pid,ppid 2>/dev/null)
    _tree=$(printf '%s\n' "$_ps" | awk -v root="$_shell" '
      $1 ~ /^[0-9]+$/ && $2 ~ /^[0-9]+$/ {
        if (($1 "") == (root "")) seen_root = 1
        kids[$2] = kids[$2] " " $1
      }
      END {
        if (!seen_root) { print "OVERFLOW"; exit }
        q[1] = root; seen[root] = 1; head = 1; tail = 1
        while (head <= tail) {
          cur = q[head++]
          n = split(kids[cur], a, " ")
          for (i = 1; i <= n; i++) {
            c = a[i]
            if (c != "" && !(c in seen)) {
              seen[c] = 1
              q[++tail] = c
              if (tail > 64) { print "OVERFLOW"; exit }
            }
          }
        }
        for (i = 1; i <= tail; i++) print q[i]
      }')
    case $_tree in ''|*OVERFLOW*) _fast_inc=1;; esac
  fi
  if [ "$_fast_inc" = 0 ]; then
    _tlist=" $(printf '%s' "$_tree" | tr '\n' ' ') "
    _oifs=$IFS; IFS=,; set -f; set -- $_fg; set +f; IFS=$_oifs
    for _fp in "$@"; do
      case $_fp in ''|*[!0-9]*) _fast_inc=1; break;; esac
      case $_tlist in *" $_fp "*) ;; *) _fast_inc=1; break;; esac
    done
  fi
  if [ "$_fast_inc" = 0 ]; then
    for pid in $_tree; do
      case $pid in ''|*[!0-9]*) continue;; esac
      d="/proc/$pid"
      [ -O "$d" ] || { _fast_inc=1; break; }
      claude_cfg_dir "$d"
      _cf="$clcfg/sessions/$pid.json"
      if [ -f "$_cf" ] && [ -r "$d/environ" ] && stat_of "$pid"; then
        c=$(head -c 65536 "$_cf" 2>/dev/null | tr -d '\n')
        json_str sessionId; sid=$v
        json_num procStart; ps=$v
        _cl_ok=0
        case $ps in ''|*[!0-9]*) ;; *)
          if [ "$ps" = "$st" ]; then
            case $sid in *[!0-9a-fA-F-]*) ;; ????????-????-????-????-????????????)
              json_str entrypoint
              if [ "$v" = sdk-cli ] && tr '\0\n' '\n\001' <"$d/environ" 2>/dev/null | grep -qx 'CORRAL_SIDE_COPY=1'; then
                _cl_ok=2
              else
                _cl_ok=1
              fi ;;
            esac
          fi ;;
        esac
        if [ "$_cl_ok" = 1 ]; then
          _cand_n=$((_cand_n + 1))
          if [ "$_cand_n" -eq 1 ]; then
            _one_kind=claude _one_pid=$pid _one_f=$_cf _one_cfg=$clcfg
          else
            _fast_inc=1; break
          fi
          continue
        elif [ "$_cl_ok" = 2 ]; then
          continue
        fi
      fi
      read_all "$d/comm" "$nl"
      while :; do case $x in *"$nl") x=${x%"$nl"};; *) break;; esac; done
      case $x in
      agy)
        if [ -z "$(agy_noninter "$pid")" ]; then
          _cand_n=$((_cand_n + 1))
          if [ "$_cand_n" -eq 1 ]; then
            _one_kind=agy _one_pid=$pid
          else
            _fast_inc=1; break
          fi
        fi ;;
      codex|opencode|devin|pi) _fast_inc=1; break;;
      esac
    done
  fi
  if [ "$_fast_inc" = 0 ] && [ "$_cand_n" = 1 ]; then
    if [ "$_one_kind" = claude ]; then
      emit_claude "$_one_pid" "$_one_f" "$_one_cfg" || printf 'fast_incomplete=1\0'
    else
      agys="/proc/$_one_pid"
    fi
  else
    printf 'fast_incomplete=1\0'
  fi
  ;;
*)
  if [ "$only" != opencode ]; then
    for f in "$HOME"/.claude/sessions/*.json; do
      [ -f "$f" ] || continue
      pid=${f##*/}; pid=${pid%.json}
      case $pid in ''|*[!0-9]*) continue;; esac
      [ -r "/proc/$pid/environ" ] || continue
      claude_cfg_dir "/proc/$pid"
      if [ -f "$clcfg/sessions/$pid.json" ]; then
        emit_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg" || true
      else
        emit_claude "$pid" "$f" "$HOME/.claude" || true
      fi
    done
    if [ -n "${CLAUDE_CONFIG_DIR:-}" ] && [ -d "$CLAUDE_CONFIG_DIR/sessions" ]; then
      for f in "$CLAUDE_CONFIG_DIR"/sessions/*.json; do
        [ -f "$f" ] || continue
        pid=${f##*/}; pid=${pid%.json}
        case $pid in ''|*[!0-9]*) continue;; esac
        [ -r "/proc/$pid/environ" ] || continue
        claude_cfg_dir "/proc/$pid"
        [ -f "$clcfg/sessions/$pid.json" ] && emit_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg" || true
      done
    fi
  fi
  # The user's codex, opencode, agy, devin, and custom-config-dir claude
  # processes, in one pass over /proc (by their names, read with the shell's
  # own read; each kind then as before).
  claudes=
  for d in /proc/[0-9]*; do
    [ -O "$d" ] || continue
    read_all "$d/comm" "$nl"
    while :; do case $x in *"$nl") x=${x%"$nl"};; *) break;; esac; done # (as $(…) would leave it)
    case $x in
    codex) codexes="$codexes $d";;
    opencode) opencodes="$opencodes $d";;
    agy) agys="$agys $d";;
    devin) devins="$devins $d";;
    pi) [ "$only" = opencode ] || { pi_exe_ok "$d" && pis="$pis $d"; };;
    claude) [ "$only" = opencode ] || claudes="$claudes $d";;
    node|bun) [ "$only" = opencode ] || { grep -q 'claude' "$d/cmdline" 2>/dev/null && claudes="$claudes $d"; };;
    [0-9]*.[0-9]*) [ "$only" = opencode ] || { case $(readlink "$d/exe" 2>/dev/null) in */claude/*) claudes="$claudes $d";; esac; };;
    esac
  done
  for d in $claudes; do
    pid=${d#/proc/}
    case " $_seen_claude " in *" $pid "*) continue;; esac
    [ -r "$d/environ" ] || continue
    claude_cfg_dir "$d"
    [ -f "$clcfg/sessions/$pid.json" ] && emit_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg" || true
  done
  [ "$only" = opencode ] && codexes= agys= devins= pis=
  ;;
esac
# What a log says of itself, from its head: where it was begun and when.
# (What it says of itself is in its first line's payload: the line's own
# timestamp is of when it was written, which a rewrite moves on.)
meta_of() { head -n 1 "$1" 2>/dev/null | head -c 8192 | awk 'match($0, /"payload"[ ]*:[ ]*\{/) { print substr($0, RSTART + RLENGTH) }' | grep -o "\"$2\" *: *\"[^\"]*\"" | head -n 1 | sed 's/.*"\([^"]*\)"$/\1/'; }
# Latest explicit Codex turn lifecycle event from the tail of a rollout log
# (only read in tmux_all watcher mode so completion does not rely on an 8s
# write silence window).
codex_turn_state() {
  _cts=
  { [ "$mode" = tmux_all ] || [ "$mode" = host_observe ]; } && [ -f "$1" ] || return 0
  _cts=$(tail -c 65536 "$1" 2>/dev/null | awk '
    /"type"[ ]*:[ ]*"event_msg"/ {
      ts = ""
      if (match($0, /"timestamp"[ ]*:[ ]*"[^"]+"/)) {
        ts = substr($0, RSTART, RLENGTH)
        sub(/^"timestamp"[ ]*:[ ]*"/, "", ts)
        sub(/"$/, "", ts)
      }
      tid = ""
      if (match($0, /"turn_id"[ ]*:[ ]*"[^"]+"/)) {
        tid = substr($0, RSTART, RLENGTH)
        sub(/^"turn_id"[ ]*:[ ]*"/, "", tid)
        sub(/"$/, "", tid)
      }
      mk = tid != "" ? tid : ts
      if (/"type"[ ]*:[ ]*"task_complete"/) { st = "complete:" mk }
      else if (/"type"[ ]*:[ ]*"turn_aborted"/) {
        if (/"reason"[ ]*:[ ]*"interrupted"/) st = "aborted_interrupted:" mk
        else st = "aborted:" mk
      }
      else if (/"type"[ ]*:[ ]*"task_started"/ || /"type"[ ]*:[ ]*"user_message"/) { st = "working:" mk }
    }
    END { print st }
  ')
}
# Codex's app-server daemon keeps the logs of the conversations it runs (a
# Codex begun by the npm package talks to it and keeps none open of its
# own): each log it holds, with where that conversation was begun and when,
# so that the Codex in a pane can be told which of them is its own.
case $only in tree:*) ;; *)
for d in $codexes; do
  case $(codex_sub "${d#/proc/}") in app-server) ;; *) continue;; esac
  codex_home "$d"
  links=$(fd_links "$d")
  while IFS= read -r l; do
    case $l in ''|*"$nl"*) continue;; "$cxhome"/sessions/*/rollout-*.jsonl) ;; *) continue;; esac
    codex_subagent "$l" && continue
    codex_turn_state "$l"
    if [ "$mode" = tmux_all ] || [ "$mode" = host_observe ]; then
      printf 'cand=%s\ncandcwd=%s\ncandts=%s\ncandmtime=%s\ncandfork=%s\ncandstate=%s\0' "$l" "$(meta_of "$l" cwd)" "$(meta_of "$l" timestamp)" "$(stat -c %Y "$l" 2>/dev/null)" "$(meta_of "$l" forked_from_id)" "$_cts"
    else
      printf 'cand=%s\ncandcwd=%s\ncandts=%s\ncandmtime=%s\ncandfork=%s\0' "$l" "$(meta_of "$l" cwd)" "$(meta_of "$l" timestamp)" "$(stat -c %Y "$l" 2>/dev/null)" "$(meta_of "$l" forked_from_id)"
    fi
  done <<CORRAL_FD_LINKS
$links
CORRAL_FD_LINKS
done
;; esac
# Codex: a process of the user's named codex, its log the session file it
# has open (rollout-<time>-<session id>.jsonl).
# (Not one run with exec, as its arguments or its log's head say: no
# conversation to type into. Of several logs open, the one written last.)
for d in $codexes; do
  pid=${d#/proc/}
  sub=$(codex_sub "$pid")
  case $sub in exec|e|exec-server|review|apply|a|login|logout|mcp|mcp-server|app-server|completion|sandbox|debug|cloud|features) continue;; esac
  [ "$sub" = resume ] && printf 'resumeof=%s %s\0' "$pid" "$(codex_resume_of "$pid")"
  codex_fds "$d"
  log=$cxlog any=$cxany
  if [ -n "$cxpend" ]; then
    # (A conversation its log not begun yet — just started, or begun anew
    # with /new, the one before still open: its session the one its writer
    # lock names, which its log will have.)
    case $sub in ''|resume|fork) ;; *) continue;; esac
    log= sid=$cxpend
  elif [ -n "$log" ]; then
    # (No subcommand to go by: its log's head says how it was begun.)
    [ -z "$sub" ] && head -c 4096 "$log" 2>/dev/null | grep -q '"originator": *"codex_exec"' && continue
    codex_log_sid "$log"; sid=$cxid
    [ -n "$sid" ] || continue
  else
    # (None open, nor any lock (a Codex before such locks): a new
    # conversation, Codex beginning its log with the first message. Its
    # session is not known till then: the zero id stands for it. Only the
    # conversing one, run with no subcommand; not one with a log
    # elsewhere, CODEX_HOME say.)
    case $sub in ''|resume|fork) ;; *) continue;; esac
    [ -z "$any" ] || continue
    sid=00000000-0000-0000-0000-000000000000
  fi
  stat_of "$pid" || continue
  _rec_lst=
  if { [ "$mode" = tmux_all ] || [ "$mode" = host_observe ]; } && [ -n "$log" ]; then
    codex_turn_state "$log"
    _rec_lst=$_cts
  fi
  rec "$pid" "$st" "$fg" "$st" "$sid" "$log" codex
done
# OpenCode: a process of the user's named opencode, its log the database it
# has open (…/opencode/opencode.db: all its sessions; which is this one's is
# told by herdr, or by where it runs). Not one that does not converse
# (opencode run, serve, …): its first word that is no option.
oc_sub() {
  sub=$(tr '\0' '\001' <"$1/cmdline" 2>/dev/null | awk 'BEGIN { RS = "\001" } NR == 1 { next } skip { skip = 0; next } /^--$/ { exit }
      /^(-[msp]|--(model|session|prompt|agent|port|hostname|log-level|mdns-domain|cors|server|completions))$/ { skip = 1; next }
      /^(run|serve|web|acp|mcp|auth|agent|upgrade|update|uninstall|models|stats|export|import|github|pr|debug|session|completion|generate|attach|api|plugin|service|reload|pair)$/ { print; exit }')
}
oc_db() {
  db=
  for fd in "$1"/fd/*; do
    l=$(readlink "$fd" 2>/dev/null) || continue
    case $l in *"$nl"*) continue;; */opencode/opencode.db) db=$l; break;; esac
  done
}
# (OpenCode 2's: its conversing process keeps no database open; a server
# of its does — the user's background service (opencode serve --service),
# begun by the first of them and talked to by the others on a port of this
# host, or one of its own (--standalone: serve --stdio, its child). Each
# server's database: svdb, "pid<TAB>parent<TAB>database" a line; and the
# ports of the user's OpenCodes, ocports: "pid L port" one listening, "pid
# C port" one connected to on this host.)
svdb= ocsocks=
for d in $opencodes; do
  oc_sub "$d"
  if [ "$sub" = serve ]; then
    oc_db "$d"
    case $db in ''|*'	'*) ;; *)
      ppid_of "${d#/proc/}"
      case $pp in ''|*[!0-9]*) ;; *) svdb="$svdb${d#/proc/}	$pp	$db$nl";; esac ;;
    esac
  fi
  for fd in "$d"/fd/*; do
    l=$(readlink "$fd" 2>/dev/null) || continue
    case $l in 'socket:['*']') i=${l#socket:[}; ocsocks="$ocsocks${d#/proc/} ${i%]}$nl";; esac
  done
done
ocports=
if [ -n "$svdb" ]; then
  ocports=$(OCS="$ocsocks" awk 'function hex(s,  n, i) { n = 0; for (i = 1; i <= length(s); i++) n = n * 16 + index("0123456789ABCDEF", toupper(substr(s, i, 1))) - 1; return n }
    function here(r) { return (length(r) == 8 && substr(r, 7, 2) == "7F") || r == "00000000000000000000000001000000" || (length(r) == 32 && substr(r, 1, 24) == "0000000000000000FFFF0000" && substr(r, 31, 2) == "7F") }
    BEGIN { n = split(ENVIRON["OCS"], ls, "\n"); for (k = 1; k <= n; k++) if (split(ls[k], f, " ") == 2) own[f[2]] = f[1] }
    FNR > 1 && ($10 in own) {
      split($2, a, ":"); split($3, b, ":")
      if ($4 == "0A") print own[$10], "L", hex(a[2])
      else if ($4 == "01" && here(b[1])) print own[$10], "C", hex(b[2])
    }' /proc/net/tcp /proc/net/tcp6 2>/dev/null)
fi
for d in $opencodes; do
  pid=${d#/proc/}
  oc_sub "$d"
  case $sub in run|serve|web|acp|mcp|auth|agent|upgrade|update|uninstall|models|stats|export|import|github|pr|debug|session|completion|generate|attach|api|plugin|service|reload|pair) continue;; esac
  oc_db "$d"
  log=$db via=
  if [ -z "$log" ] && [ -n "$svdb" ]; then
    # (The server it talks to on a port of this host — a port two listen on,
    # one on each of IPv4's and IPv6's loopback, says nothing —, else the one
    # it began: not found, its record without a database — another OpenCode
    # where it runs, which no session is told for.)
    via=service
    log=$(printf '%s\n' "$ocports" | awk -v p="$pid" -v S="$svdb" 'BEGIN { n = split(S, ls, "\n"); for (k = 1; k <= n; k++) if (split(ls[k], f, "\t") == 3) db[f[1]] = f[3] }
      ($1 "") == (p "") && ($2 "") == "C" { want[$3] = 1; next } ($2 "") == "L" { if (($3 in at) && (at[$3] "") != ($1 "")) two[$3] = 1; at[$3] = $1 }
      END { for (q in want) if ((q in at) && !(q in two) && (at[q] in db)) { d = db[at[q]]; if ((got "") != "" && (got "") != (d "")) { print ""; exit } got = d } print got }')
    [ -n "$log" ] || log=$(printf '%s' "$svdb" | awk -F '\t' -v p="$pid" '($2 "") == (p "") { print $3; exit }')
  fi
  [ -n "$log" ] || [ -n "$svdb" ] || continue
  stat_of "$pid" || continue
  rec "$pid" "$st" "$fg" "$st" 00000000-0000-0000-0000-000000000000 "$log" opencode "$via"
done
# Antigravity CLI (agy): interactive processes hold presence/<uuid>.lock for
# their active conversation (none yet before the first message: zero id).
for d in $agys; do
  pid=${d#/proc/}
  [ -n "$(agy_noninter "$pid")" ] && continue
  agy_fds "$d"
  sid=$agysid log=$agylog
  [ -n "$sid" ] || sid=00000000-0000-0000-0000-000000000000
  stat_of "$pid" || continue
  rec "$pid" "$st" "$fg" "$st" "$sid" "$log" agy
done
# Devin CLI: see devinLocateSh.` + devinLocateSh + `
# pi coding agent: see piLocateSh.` + piLocateSh + `exit 0`
	cmd := "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(tmuxName) + " " + sshx.QuoteShell(tmuxPane) + " " + sshx.QuoteShell(times) + " " + sshx.QuoteShell(only)
	if tmuxSessionID != "" || tmuxServerPID != "" || tmuxSocketPath != "" {
		cmd += " " + sshx.QuoteShell(tmuxSessionID) + " " + sshx.QuoteShell(tmuxServerPID) + " " + sshx.QuoteShell(tmuxSocketPath)
	}
	return cmd
}

// convoScreenCommand prints the pane's screen as it is now. Fixed script;
// the mode, the validated pane, the herdr socket, and (for tmux) the bound
// immutable server/session identity are its arguments.
func convoScreenCommand(mode, pane, socket string) string {
	return convoScreenCommandWithTmux(mode, pane, socket, tmuxTargetID{})
}

func convoScreenForSession(sess *term.Session, pane, socket string) string {
	return convoScreenCommandWithTmux(sess.CurrentPersistence(), pane, socket, tmuxTargetOf(sess))
}

func convoScreenCommandWithTmux(mode, pane, socket string, id tmuxTargetID) string {
	id = sanitizeTmuxTarget(id)
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
mode=$1 pane=$2 sock=$3 sidwant=$4 pidwant=$5 tsock=$6
if [ "$mode" = tmux ]; then
` + tmuxCheckPaneSh + `f=
trap 'rm -f "$f"' EXIT
trap 'exit 4' HUP INT TERM
f=$(mktemp) || exit 4
check_tmux_pane || exit 22
tcmd capture-pane -p -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1
check_tmux_pane || exit 22
cat "$f"
else
  HERDR_SOCKET_PATH=$sock herdr pane read "$pane" --source visible 2>/dev/null 9>&-
fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(socket) + " " + sshx.QuoteShell(id.SessionID) + " " + sshx.QuoteShell(id.ServerPID) + " " + sshx.QuoteShell(id.SocketPath)
}

// convoScreenJoinedCommand is convoScreenCommand, framed: the length of
// the screen as shown, in bytes, on a line of its own; the screen as shown
// (the same bytes: its digest is what the host checks before an answer's
// keys); then, where the terminal tells them, its lines with those it
// wrapped joined (see unwrapScreen; its last unwrapMax bytes): tmux's
// capture-pane -J (the screen only), herdr's recent-unwrapped (back further
// than the screen). A screen that cannot be read fails, as it did.
func convoScreenJoinedCommand(mode, pane, socket string) string {
	return convoScreenJoinedCommandWithTmux(mode, pane, socket, tmuxTargetID{})
}

func convoScreenJoinedForSession(sess *term.Session, pane, socket string) string {
	return convoScreenJoinedCommandWithTmux(sess.CurrentPersistence(), pane, socket, tmuxTargetOf(sess))
}

func convoScreenJoinedCommandWithTmux(mode, pane, socket string, id tmuxTargetID) string {
	id = sanitizeTmuxTarget(id)
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
mode=$1 pane=$2 sock=$3 sidwant=$4 pidwant=$5 tsock=$6
f= g=
trap 'rm -f "$f" "$g"' EXIT
trap 'exit 4' HUP INT TERM
f=$(mktemp) || exit 4
g=$(mktemp) || exit 4
if [ "$mode" = tmux ]; then
` + tmuxCheckPaneSh + `check_tmux_pane || exit 22
  tcmd capture-pane -p -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1
  check_tmux_pane || exit 22
  tcmd capture-pane -p -J -t "$pane" 2>/dev/null 9>&- | tail -c MAX >"$g"
  check_tmux_pane || exit 22
else
  HERDR_SOCKET_PATH=$sock herdr pane read "$pane" --source visible >"$f" 2>/dev/null 9>&- || exit 1
  HERDR_SOCKET_PATH=$sock herdr pane read "$pane" --source recent-unwrapped 2>/dev/null 9>&- | tail -c MAX >"$g"
fi
wc -c <"$f" | tr -d ' '
cat "$f" "$g"`
	script = strings.Replace(script, "MAX", strconv.Itoa(unwrapMax), 2)
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(socket) + " " + sshx.QuoteShell(id.SessionID) + " " + sshx.QuoteShell(id.ServerPID) + " " + sshx.QuoteShell(id.SocketPath)
}

// screenJoined splits convoScreenJoinedCommand's output: the screen as
// shown (as read: its digest is of these bytes), and as shown with the
// lines the terminal wrapped joined (the screen as shown where that could
// not be told). ok false where the output is not so framed.
func screenJoined(raw []byte) (shown []byte, joined string, ok bool) {
	nl := strings.IndexByte(string(raw), '\n')
	if nl < 0 {
		return nil, "", false
	}
	n, err := strconv.Atoi(string(raw[:nl]))
	if err != nil || n < 0 || n > len(raw)-(nl+1) { // (not as nl+1+n: a length too great to add, review499)
		return nil, "", false
	}
	shown = raw[nl+1 : nl+1+n]
	if j, ok := unwrapScreen(string(shown), string(raw[nl+1+n:])); ok {
		return shown, j, true
	}
	return shown, string(shown), true
}

// convoTailsCommand prints the end of each log, as "<path>\n<bytes>\n<the
// end of it>" NUL-terminated records. Fixed script; the paths, already
// matched against what a daemon keeps, are its arguments.
func convoTailsCommand(logs []string) string {
	script := `for l in "$@"; do
  [ -f "$l" ] || continue
  printf '%s\n' "$l"
  tail -c 16384 "$l" 2>/dev/null || printf '\001'
  printf '\0'
done
exit 0`
	cmd := "sh -c " + sshx.QuoteShell(script) + " corral"
	for _, l := range logs {
		cmd += " " + sshx.QuoteShell(l)
	}
	return cmd
}

// A busy CLI may write megabytes of tool output after its last visible
// message. Search a bounded local window, sending only short message and
// turn-boundary records over SSH. Keep the last 64 KiB per log; splitTails
// drops a partial first record just as it does for the ordinary tail.
func convoMessageTailsCommand(logs []string) string {
	script := `for l in "$@"; do
  [ -f "$l" ] || continue
  printf '%s\n' "$l"
  { tail -c 4194304 "$l" 2>/dev/null || printf '\001\n'; } |
    awk 'index($0, "\001") { bad = 1; next }
      length($0) <= 65536 && /"type"[ ]*:[ ]*"(message|user_message|agent_message|item_completed|custom_tool_call|function_call|task_started|task_complete|thread_rolled_back)"/ { print }
      END { if (bad) printf "\001" }' |
    tail -c 65536
  printf '\0'
done
exit 0`
	cmd := "sh -c " + sshx.QuoteShell(script) + " corral"
	for _, l := range logs {
		cmd += " " + sshx.QuoteShell(l)
	}
	return cmd
}

type convoProc struct {
	pid, start  int64
	fg          bool  // in front on its terminal: what is typed there reaches it
	fgKnown     bool  // true when /proc scan explicitly reported fg=0 or fg=1 (P1-12)
	started     int64 // when it started, unix milliseconds (0 when not known; within the second the host's boot time is known to)
	wrote       int64 // when its log was last written, unix milliseconds (0: not known)
	rawMtime    int64 // raw file mtime from logmtime, unix milliseconds (0: not known)
	wroteTold   bool  // wrote is its last record's time (not the file's)
	sid, log    string
	sessionName string // (Claude Code) sessions/<pid>.json "name" (SendMessage peer name)
	agent       string // "claude" (Claude Code), "codex", "opencode", "agy", "devin" or "pi"
	// ocService: an OpenCode 2's, whose database its background service
	// holds (opencode serve --service, found by the port it talks to):
	// what herdr says of its session may be another pane's (the service
	// tells herdr, as the pane that began it), not taken.
	ocService           bool
	piAmbiguous         bool  // (pi) multiple pi processes share the same session directory
	piMtime             int64 // (pi) latest session file mtime in unix ms (for comparison with started)
	herdrPane           string
	herdrSocket         string
	corralParentPane    string
	corralParentTerm    string
	corralParentSession string
	tmuxSocket          string // (TMUX is "<socket>,<server pid>,<session index>")
	tmuxServerPID       string
	tmuxPane            string
	tty                 string     // what its input is ("/dev/pts/3"; a pipe, or "", when it has no terminal)
	cwd                 string     // where it runs
	anc                 []convoAnc // its parent, the parent's parent… (to 40, not init)
	// ep: the host its requests go to, where that is not the model's own
	// maker (so "" for api.anthropic.com, and for a Codex at OpenAI's own);
	// auth: how it signs in, one of convoAuths. Read on the host, which
	// sends the host of the address and nothing else of it: see claude_ep.
	ep   string
	auth string
	ac   string
	// Claude Code session file status/waitingFor (populated in tmux_all watcher scans).
	procStatus string
	waitingFor string
	// Codex rollout log explicit turn lifecycle state (populated in tmux_all watcher scans).
	codexTurnState string
	codexTurnMark  string
}

// convoAuths: how an agent signs in, as its process and settings say —
// signed in to an account (login), an API key of the model's maker (key), a
// token for somewhere else (token), or Amazon's and Google's own ways.
var convoAuths = map[string]bool{"login": true, "key": true, "token": true, "bedrock": true, "vertex": true}

// convoEPHost: an address at the maker's own front door is no endpoint to
// name — it is where Claude Code goes with nothing set.
const convoEPHost = "api.anthropic.com"

// convoEPOf keeps of a host read on a host what may be shown: its name, as
// a name of a host is written, and no longer than one.
func convoEPOf(v string) string {
	if len(v) > 120 || v == "" || strings.EqualFold(v, convoEPHost) {
		return ""
	}
	for _, r := range v {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' || r == ':') {
			return ""
		}
	}
	return v
}

type convoAnc struct {
	pid  int64
	comm string
}

// convoCand is a log Codex's app-server daemon holds: a conversation it
// runs for some Codex of the user's, which keeps none open itself.
type convoCand struct {
	log, cwd   string
	forkedFrom string // (a copy's: the conversation it is a copy of, its head's forked_from_id)
	began      int64  // (unix milliseconds; 0 when its head did not say)
	wrote      int64  // when it was last written to (unix milliseconds; 0 when not known)
	turnState  string // latest explicit Codex event_msg turn state (tmux_all scans)
	turnMark   string // turn_id or timestamp identifying that event
}

// procWrote is when the process last wrote to its log, as the list of
// agents is told when each was last at work (see agentTimes.wrote).
//
// A Codex begun by the npm package keeps no log open: its app-server
// daemon holds the logs of the conversations it runs, so the process
// itself has none to go by. It is told instead by the last written of the
// conversations that daemon holds which were begun where this Codex runs
// and after it started — as its own conversation is picked out (see
// daemonLog). A daemon holds the logs of conversations long over as well,
// and one of those says nothing of what this Codex has been at. Where
// several Codex run in one place this is one time for all of them: enough
// to say what day they were last at, which is all the list asks of it.
func procWrote(p convoProc, cands []convoCand) int64 {
	if p.wrote > 0 || p.agent != "codex" || p.cwd == "" || p.started <= 0 {
		return p.wrote
	}
	var wrote int64
	for _, c := range cands {
		if c.cwd != p.cwd || c.began <= 0 || c.began+convoBeganSlack < p.started {
			continue
		}
		if c.wrote > wrote {
			wrote = c.wrote
		}
	}
	return wrote
}

// resumedWrote gives a Codex pane procWrote left without a time (at: by
// pane) the time its conversation's log was last written, where the look
// of its Codex (codexPane) tells that conversation by the log it holds or
// the one it was resumed with ("codex resume <id>"): a conversation begun
// before that Codex started, which procWrote does not take, its log held
// by the app-server daemon. Not by a guess of its folder's ("db").
func resumedWrote(at map[string]int64, panes map[string]codexPane, cands []convoCand) {
	wrote := map[string]int64{}
	for _, c := range cands {
		if c.wrote > wrote[c.log] {
			wrote[c.log] = c.wrote
		}
	}
	for pane, c := range panes {
		if at[pane] > 0 || c.Several || c.Path == "" || (c.Src != "fd" && c.Src != "argv") {
			continue
		}
		if w := wrote[c.Path]; w > 0 {
			at[pane] = w
		}
	}
}

// unescapeJSON reads a string as JSON wrote it (a path with a quote, a
// backslash or a newline in it); what is no JSON string is kept as it is.
func unescapeJSON(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var out string
	if json.Unmarshal([]byte(`"`+s+`"`), &out) == nil {
		return out
	}
	return s
}

// convoLocated is what convoLocateCommand found.
type convoLocated struct {
	procs                          []convoProc
	cands                          []convoCand
	tmuxActive, tmuxPID, tmuxTitle string
	tmuxTTY                        string                         // (the active pane's terminal)
	paneTTY                        string                         // (the terminal of the pane asked of)
	paneTitle                      string                         // (the title of the tmux pane asked of)
	paneOther                      bool                           // (the asked tmux pane belongs to another tmux session)
	paneMissing                    bool                           // (the asked tmux pane does not exist)
	tmuxPanesRaw                   string                         // (tmux_all list-panes output)
	tmuxPanesErr                   string                         // (tmux_all list-panes error: "failed" / "truncated")
	hasTmuxPanes                   bool                           // (true when tmuxpanes= or tmuxpanes_v2= record was present)
	tmuxPanesV2                    bool                           // (true when explicit 23-col tmuxpanes_v2= format with #{start_time} was emitted)
	tmuxExits                      []tmuxExitFileRecord           // (legacy v2 tmux exit files)
	tmuxWraps                      map[string]*wrapperTokenBundle // (v9 wrapper-shell files & live /proc child probes)
	noProc                         bool                           // the host has no /proc
	fastIncomplete                 bool                           // pane-tree fast locate could not confirm a single candidate
	hostNow                        int64                          // the host's clock when it was looked at, unix milliseconds (0: not known)
	bootID                         string                         // Linux /proc/sys/kernel/random/boot_id when available
	resumeOf                       map[int64]string               // ("codex resume <id>": by pid, the conversation each was started at)
	obsHerdrRaw                    string                         // (host_observe `herdr session list --json` output)
	obsHerdrMissing                bool                           // (host_observe herdr not installed)
}

// now: the host's clock when it was looked at (to the end of its second),
// else the gateway's.
func (l convoLocated) now() int64 {
	if l.hostNow > 0 {
		return l.hostNow
	}
	return time.Now().UnixMilli()
}

var (
	convoUUID        = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	codexRolloutName = regexp.MustCompile(`^rollout-[^/_\r\n]+-([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:_([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}))?\.jsonl$`)
	herdrPane        = regexp.MustCompile(`^[A-Za-z0-9:_.-]{1,64}$`)
	tmuxPane         = regexp.MustCompile(`^%[0-9]{1,9}$`)
)

// parseConvoLocate reads convoLocateCommand's output: the processes whose
// start time matches their session file, the tmux pane and server pid if
// asked, and whether the host has /proc at all.
func parseConvoLocate(out string) (l convoLocated) {
	for _, rec := range strings.Split(out, "\x00") {
		if rec == "noproc" {
			l.noProc = true
			continue
		}
		if rec == "fast_incomplete=1" {
			l.fastIncomplete = true
			continue
		}
		if strings.HasPrefix(rec, "cand=") {
			var c convoCand
			var ts string
			for _, line := range strings.Split(rec, "\n") {
				k, v, ok := strings.Cut(line, "=")
				if !ok {
					continue
				}
				switch k {
				case "cand":
					c.log = v
				case "candcwd":
					c.cwd = v
				case "candts":
					ts = v
				case "candmtime":
					if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
						c.wrote = n * 1000
					}
				case "candfork":
					if convoUUID.MatchString(v) {
						c.forkedFrom = strings.ToLower(v)
					}
				case "candstate":
					c.turnState, c.turnMark = parseCodexTurnStateField(v)
				}
			}
			if t, err := time.Parse(time.RFC3339, ts); err == nil {
				c.began = t.UnixMilli()
			}
			c.cwd = unescapeJSON(c.cwd)
			if _, ok := cleanRemotePath(c.log); ok && c.cwd != "" {
				l.cands = append(l.cands, c)
			}
			continue
		}
		if v, ok := strings.CutPrefix(rec, "resumeof="); ok {
			pid, id, _ := strings.Cut(v, " ")
			if n, err := strconv.ParseInt(pid, 10, 64); err == nil && n > 0 && convoUUID.MatchString(id) {
				if l.resumeOf == nil {
					l.resumeOf = map[int64]string{}
				}
				l.resumeOf[n] = strings.ToLower(id)
			}
			continue
		}
		if v, ok := strings.CutPrefix(rec, "hostnow="); ok {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 && n < 1e11 {
				l.hostNow = n*1000 + 999
			}
			continue
		}
		if v, ok := strings.CutPrefix(rec, "bootid="); ok {
			v = strings.TrimSpace(v)
			if convoUUID.MatchString(v) {
				l.bootID = strings.ToLower(v)
			}
			continue
		}
		if v, ok := strings.CutPrefix(rec, "panetty="); ok {
			if strings.HasPrefix(v, "/dev/") && !strings.ContainsAny(v, " \n") {
				l.paneTTY = v
			}
			continue
		}
		if v, ok := strings.CutPrefix(rec, "panetitle="); ok {
			l.paneTitle = sanitizeTmuxText(v, 120)
			continue
		}
		if rec == "paneother=1" {
			l.paneOther = true
			continue
		}
		if rec == "panemissing=1" {
			l.paneMissing = true
			continue
		}
		if rec == "obsherdr_missing=1" {
			l.obsHerdrMissing = true
			continue
		}
		if v, ok := strings.CutPrefix(rec, "obsherdr="); ok {
			l.obsHerdrRaw = v
			continue
		}
		if v, ok := strings.CutPrefix(rec, "tmuxpanes_err="); ok {
			l.tmuxPanesErr = v
			continue
		}
		if v, ok := strings.CutPrefix(rec, "tmuxpanes_v2="); ok {
			l.hasTmuxPanes = true
			l.tmuxPanesV2 = true
			l.tmuxPanesRaw = v
			continue
		}
		if v, ok := strings.CutPrefix(rec, "tmuxpanes="); ok {
			l.hasTmuxPanes = true
			l.tmuxPanesV2 = false
			l.tmuxPanesRaw = v
			continue
		}
		if v, ok := strings.CutPrefix(rec, "tmuxexits="); ok {
			l.tmuxExits = append(l.tmuxExits, parseTmuxExitFiles(v)...)
			continue
		}
		if v, ok := strings.CutPrefix(rec, "tmuxwrap="); ok {
			if bundles := parseWrapperBundles(v); len(bundles) > 0 {
				if l.tmuxWraps == nil {
					l.tmuxWraps = bundles
				} else {
					for tok, b := range bundles {
						dst := l.tmuxWraps[tok]
						if dst == nil {
							l.tmuxWraps[tok] = b
							continue
						}
						if b.Created != nil {
							dst.Created = b.Created
						}
						if b.Claimed != nil {
							dst.Claimed = b.Claimed
						}
						if b.ChildMeta != nil {
							dst.ChildMeta = b.ChildMeta
						}
						if b.ChildPID > 0 {
							dst.ChildPID = b.ChildPID
						}
						if b.ChildProbe != nil {
							dst.ChildProbe = b.ChildProbe
						}
						if b.LaunchFail != nil {
							dst.LaunchFail = b.LaunchFail
						}
						if b.Exit != nil {
							dst.Exit = b.Exit
						}
					}
				}
			}
			continue
		}
		if v, ok := strings.CutPrefix(rec, "tmux="); ok {
			// One query, so the pane, its server, its terminal and its title go together.
			f := strings.SplitN(v, " ", 4)
			if len(f) >= 3 && tmuxPane.MatchString(f[0]) && isDigits(f[1]) {
				l.tmuxActive, l.tmuxPID = f[0], f[1]
				if strings.HasPrefix(f[2], "/dev/") {
					l.tmuxTTY = f[2]
				}
				if len(f) == 4 {
					l.tmuxTitle = truncate(strings.Map(func(r rune) rune {
						if r < 0x20 || r == 0x7f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
							return -1
						}
						return r
					}, strings.ToValidUTF8(f[3], "")), 120)
				}
			}
			continue
		}
		var p convoProc
		var procStart int64 = -1
		var btime, hz int64 // (when the host booted, unix seconds; its clock's ticks a second)
		seen := map[string]bool{}
		for _, line := range strings.Split(rec, "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok || seen[k] {
				continue // (the first value of a key counts: a later line cannot replace it)
			}
			seen[k] = true
			switch k {
			case "pid":
				p.pid, _ = strconv.ParseInt(v, 10, 64)
			case "start":
				p.start, _ = strconv.ParseInt(v, 10, 64)
			case "fg":
				p.fg = v == "1"
				p.fgKnown = true
			case "btime":
				btime, _ = strconv.ParseInt(v, 10, 64)
			case "hz":
				hz, _ = strconv.ParseInt(v, 10, 64)
			case "procstart":
				if n, err := strconv.ParseInt(v, 10, 64); err == nil {
					procStart = n
				}
			case "sid":
				p.sid = v
			case "sname":
				if v != "" {
					p.sessionName = sanitizeClaudeSessionName(unescapeJSON(v))
				}
			case "log":
				p.log = v
			case "logmtime":
				// When its log was last written: what the agent last said
				// or was told, for a pane the gateway never saw change.
				// (Its last record's time, where it has one: see logts.)
				if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
					p.rawMtime = n * 1000
					if !p.wroteTold {
						p.wrote = n * 1000
					}
				}
			case "logts":
				// The time its last record says (a JSON log's): the file's
				// own is moved on with nothing written (Claude Code touches
				// its log every hour it runs).
				if t, err := time.Parse(time.RFC3339Nano, v); err == nil && t.UnixMilli() > 0 {
					p.wrote, p.wroteTold = t.UnixMilli(), true
				}
			case "agent":
				p.agent = v
			case "via":
				p.ocService = v == "service"
				if v == "ambiguous" {
					p.piAmbiguous = true
				} else if ms, ok := strings.CutPrefix(v, "mtime:"); ok {
					if n, err := strconv.ParseInt(ms, 10, 64); err == nil && n > 0 {
						p.piMtime = n
					}
				}
			case "ep":
				p.ep = convoEPOf(v)
			case "auth":
				if convoAuths[v] {
					p.auth = v
				}
			case "ac":
				if len(v) <= 512 {
					p.ac = v
				}
			case "procstatus":
				if len(v) <= 32 {
					p.procStatus = v
				}
			case "waitingfor":
				if len(v) <= 64 {
					p.waitingFor = v
				}
			case "logstate":
				p.codexTurnState, p.codexTurnMark = parseCodexTurnStateField(v)
			case "HERDR_PANE_ID":
				p.herdrPane = v
			case "HERDR_SOCKET_PATH":
				p.herdrSocket = v
			case "CORRAL_PARENT_PANE":
				if len(v) <= 64 {
					p.corralParentPane = v
				}
			case "CORRAL_PARENT_TERM":
				if len(v) <= 128 {
					p.corralParentTerm = v
				}
			case "CORRAL_PARENT_SESSION":
				if len(v) <= 128 {
					p.corralParentSession = v
				}
			case "TMUX":
				parts := strings.Split(v, ",")
				if len(parts) == 3 {
					p.tmuxSocket, p.tmuxServerPID = parts[0], parts[1]
				}
			case "TMUX_PANE":
				p.tmuxPane = v
			case "tty":
				p.tty = v
			case "cwd":
				p.cwd = v
			case "anc":
				for _, a := range strings.Split(v, ",") {
					pid, comm, ok := strings.Cut(a, ":")
					if n, err := strconv.ParseInt(pid, 10, 64); ok && err == nil && n > 1 {
						p.anc = append(p.anc, convoAnc{n, comm})
					}
				}
			}
		}
		// (A Devin's session is named in words: "cuddly-dime".)
		if p.pid <= 0 || p.start <= 0 || procStart != p.start || !(convoUUID.MatchString(p.sid) || p.agent == "devin" && devinSessionID.MatchString(p.sid)) {
			continue
		}
		// (Here, not in the host's shell, whose numbers may be 32 bits.)
		if btime > 0 && hz > 0 && hz <= 100000 && p.start < math.MaxInt64/1000 {
			p.started = btime*1000 + p.start*1000/hz
		}
		switch p.agent {
		case "codex", "agy", "devin":
		case "pi":
			if p.piAmbiguous {
				p.log, p.sid = "", convoNoSession
			} else if p.log != "" && p.started > 0 && p.piMtime > 0 && p.piMtime < p.started {
				// Latest session file predates this pi process: no messages written yet.
				p.log, p.sid = "", convoNoSession
			} else if p.log != "" && p.piMtime > 0 && !p.wroteTold {
				p.wrote = p.piMtime
			}
		case "opencode":
			// (Its session is told after: by herdr, or by where it runs.)
			if p.sid != convoNoSession {
				continue
			}
		default:
			p.agent = "claude"
			if p.sid == convoNoSession {
				continue // (only a Codex or Agy goes without its session known)
			}
		}
		if !convoLogOf(p.agent, p.log, p.sid) {
			p.log = ""
		}
		l.procs = append(l.procs, p)
	}
	return l
}

// convoLogOf: log is where that agent keeps session sid's (Claude Code:
// …/.claude/projects/<dir>/<sid>.jsonl; Codex: …/.codex/sessions/…/rollout-…-<sid>.jsonl;
// Agy: …/brain/<sid>/.system_generated/logs/transcript_full.jsonl).
func convoLogOf(agent, log, sid string) bool {
	l, ok := cleanRemotePath(log)
	if !ok {
		return false
	}
	if agent == "opencode" {
		return strings.HasSuffix(l, "/opencode/opencode.db")
	}
	if agent == "devin" {
		return strings.HasSuffix(l, "/devin/cli/sessions.db")
	}
	if agent == "codex" {
		return sid != "" && strings.Contains(l, "/.codex/sessions/") && convoSessionOf(l) == sid
	}
	if agent == "agy" {
		return sid != "" && sid != convoNoSession && strings.HasSuffix(l, "/brain/"+sid+"/.system_generated/logs/transcript_full.jsonl")
	}
	if agent == "pi" {
		return sid != "" && sid != convoNoSession && piLogFileOK(l, sid)
	}
	return strings.HasSuffix(l, "/"+sid+".jsonl")
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// convoBoundWait is the maximum time convoBound waits for an in-flight
// conversation read to release st.mu before reporting "busy".
var convoBoundWait = 5 * time.Second

func parseCodexTurnStateField(v string) (state, mark string) {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 128 {
		return "", ""
	}
	st, mk, _ := strings.Cut(v, ":")
	switch st {
	case "working", "complete", "aborted", "aborted_interrupted":
		return st, strings.TrimSpace(mk)
	default:
		return "", ""
	}
}

func matchPaneInListPanes(panes []tmuxPaneRecord, tmuxName, boundID, boundServerPID, boundSocket, paneID string) (rec tmuxPaneRecord, forbidden, found bool) {
	if len(panes) == 0 || paneID == "" {
		return tmuxPaneRecord{}, false, false
	}
	wantID := boundID
	if wantID == "" && tmuxName != "" {
		for _, p := range panes {
			if boundServerPID != "" && p.ServerPID != boundServerPID {
				continue
			}
			if boundSocket != "" && p.SocketPath != boundSocket {
				continue
			}
			if p.SessionName == tmuxName {
				wantID = p.SessionID
				break
			}
		}
	}
	for _, p := range panes {
		if boundServerPID != "" && p.ServerPID != boundServerPID {
			continue
		}
		if boundSocket != "" && p.SocketPath != boundSocket {
			continue
		}
		if p.PaneID != paneID {
			continue
		}
		if wantID == "" || p.SessionID != wantID {
			return tmuxPaneRecord{}, true, true
		}
		return p, false, true
	}
	// If boundServerPID was specified and panes exist only on another server,
	// do not match across servers.
	return tmuxPaneRecord{}, false, false
}

// convoBound: the log and session this gateway found for that process when
// it last read the pane's conversation, if it is still the one it reads.
// why: "busy", a read still holds it past convoBoundWait; "weak", what it has
// is no proof (see convoState.weak); "" otherwise.
func (s *Server) convoBound(ctx context.Context, sess *term.Session, pane string, pid, start int64) (log, sid, why string) {
	key := convoStateKey(sess, pane)
	if l, id, w := s.convoBoundFromState(ctx, s.convos.get(key), true, "", pid, start); id != "" || w != "" {
		return l, id, w
	}
	// Legacy compatibility: a client that read a tmux session without ?pane=
	// established its binding under sess.ID + "\x00". Fall back to that key
	// only when its bound pane, PID, and start all match.
	if sess != nil && sess.CurrentPersistence() == "tmux" && pane != "" {
		if legacy := s.convos.peek(sess.ID + "\x00"); legacy != nil {
			return s.convoBoundFromState(ctx, legacy, false, pane, pid, start)
		}
	}
	return "", "", ""
}

func (s *Server) convoBoundFromState(ctx context.Context, st *convoState, owned bool, wantPane string, pid, start int64) (log, sid, why string) {
	if st == nil {
		return "", "", ""
	}
	if owned {
		defer st.done()
	}
	// Wait up to convoBoundWait for a concurrent background conversation read
	// to finish holding st.mu rather than failing interactive switches/sends
	// immediately with HTTP 429 busy.
	deadline := time.Now().Add(convoBoundWait)
	for !st.mu.TryLock() {
		if time.Now().After(deadline) {
			return "", "", "busy"
		}
		select {
		case <-ctx.Done():
			return "", "", "busy"
		case <-time.After(25 * time.Millisecond):
		}
	}
	defer st.mu.Unlock()
	if st.bind == nil || st.bind.PID != pid || st.bind.Start != start {
		return "", "", ""
	}
	if wantPane != "" && st.bind.Pane != wantPane {
		return "", "", ""
	}
	if st.log == "" && st.reason == convoNoLog {
		return "", "", "fresh" // (bound, with no log yet: its first message is to come)
	}
	if st.log == "" || st.sid == "" {
		return "", "", ""
	}
	if st.weak {
		return "", "", "weak" // (a weak binding vouches for nothing)
	}
	if st.named {
		return "", "", "named" // (by its title then: read anew for a press — review fork4a-1)
	}
	return st.log, st.sid, ""
}

// convoScreenTTL: how long what the pane shows is taken to still hold.
const convoScreenTTL = 20 * time.Second

// screenSays: which of the conversations a daemon keeps the Codex in the
// pane is at, by what its screen shows of them, and how many letters long
// the longest piece of what it said found there is (its evidence). "" when its screen shows
// nothing that is one conversation's alone (it may have scrolled, or be
// showing only what is being typed).
//
// Only what one conversation said and no other did counts: the same words
// in two are no sign of either. Of conversations whose words are on it,
// the one lowest on the screen is the one it is at now (a Codex that has
// begun another, /new, shows that one's words below the last one's); two
// there alike are told apart by nothing, and none is said.
//
// first: the logs held against the screen before the others (the one it
// is taken to be at, the one its screen showed last). read: false when the
// screen or the logs could not be read (nothing was learnt).
func (s *Server) screenSays(ctx context.Context, sess *term.Session, pane string, p *convoProc, l convoLocated, first ...string) (log, sid string, evidence int, read bool) {
	// (Those it is taken to be at first, then the ones written last: what a
	// screen shows is of one being written, or lately was.)
	var cands []*convoCand
	for i := range l.cands {
		if l.cands[i].cwd == p.cwd && !slices.ContainsFunc(cands, func(c *convoCand) bool { return c.log == l.cands[i].log }) {
			cands = append(cands, &l.cands[i])
		}
	}
	rank := func(c *convoCand) int {
		if i := slices.Index(first, c.log); i >= 0 && c.log != "" {
			return i
		}
		return len(first)
	}
	slices.SortStableFunc(cands, func(a, b *convoCand) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		if a.wrote != b.wrote {
			return int(min(max(b.wrote-a.wrote, -1), 1))
		}
		return strings.Compare(a.log, b.log)
	})
	if len(cands) > maxScreenLogs {
		return "", "", 0, false // cannot establish uniqueness against an incomplete set
	}
	if len(cands) == 0 {
		return "", "", 0, true
	}
	logs := make([]string, 0, len(cands))
	for _, c := range cands {
		logs = append(logs, c.log)
	}
	target := pane
	if sess.CurrentPersistence() == "tmux" {
		target = p.tmuxPane
	}
	out, err := sshx.Output(ctx, sess.Client(), convoScreenForSession(sess, target, s.herdrSocks.get(sess.ID)), 256<<10)
	if err != nil {
		s.recordCorraldHintSessionError(sess, HintOpLog, err)
		return "", "", 0, false // (no screen to go by)
	}
	screen := letters(string(out))
	toolLines := screenToolLines(string(out))
	if screen == "" {
		return "", "", 0, true
	}
	var rawTails []byte
	if ctails, ok := s.tryCorraldMessageTails(ctx, sess, logs); ok {
		rawTails = ctails
	} else {
		tails, err := sshx.Output(ctx, sess.Client(), convoMessageTailsCommand(logs), maxScreenLogs*(72<<10))
		if err != nil {
			s.recordCorraldHintSessionError(sess, HintOpLog, err)
			return "", "", 0, false
		}
		rawTails = tails
	}
	// (One not read: what is any one's own cannot be told without it.)
	ends := splitTails(string(rawTails), logs)
	if len(ends) != len(logs) {
		return "", "", 0, false
	}
	log, sid, evidence = screenPick(screen, ends, toolLines...)
	return log, sid, evidence, true
}

// splitTails reads convoTailsCommand's output: the end of each log asked
// for, from its first line read whole. One that could not be read (\x01
// after what was read of it: no log line holds that byte) is left out.
func splitTails(out string, logs []string) map[string]string {
	tails := map[string]string{}
	for _, rec := range strings.Split(out, "\x00") {
		path, tail, ok := strings.Cut(rec, "\n")
		if !ok || !slices.Contains(logs, path) || strings.HasSuffix(tail, "\x01") {
			continue
		}
		// (What came before the first line read whole is a line's middle,
		// no JSON of its own, and is left out.)
		if len(tail) >= convoTailBytes {
			if i := strings.IndexByte(tail, '\n'); i >= 0 {
				tail = tail[i+1:]
			}
		}
		tails[path] = tail
	}
	return tails
}

// screenPick: of the conversations (their logs' ends), the one the screen
// (as letters) shows, and its evidence; see screenSays.
func screenPick(screen string, tails map[string]string, toolLines ...screenToolLine) (log, sid string, evidence int) {
	type seen struct {
		said  []string // the pieces looked for
		tools []string // command prefixes, looked for only in CLI tool headers
		whole string   // all it said, as letters
	}
	all := map[string]seen{}
	for path, tail := range tails {
		c := convo.NewCodex()
		c.Feed([]byte(tail))
		entries := c.Since(0)
		var whole strings.Builder
		for _, e := range entries {
			if e.Gone {
				continue
			}
			for _, part := range e.Parts {
				if part.Kind == convo.KindText && part.Tool == nil {
					whole.WriteString(saidLetters(part.Text))
				} else if part.Kind == convo.KindTool && part.Tool != nil {
					whole.WriteString(letters(part.Tool.Detail))
				}
			}
		}
		all[path] = seen{said: lastSaid(entries, 8), tools: screenToolSaid(entries), whole: whole.String()}
	}
	best, bestAt, tie := "", -1, false
	for path, c := range all {
		at, n := -1, 0
		pieces := append(slices.Clone(c.said), c.tools...)
		for i, piece := range pieces {
			if slices.Contains(pieces[:i], piece) {
				continue // (the same words again: one thing on the screen)
			}
			mine := true
			for other, o := range all {
				if other != path && strings.Contains(o.whole, piece) {
					mine = false
					break
				}
			}
			j := strings.LastIndex(screen, piece)
			if i >= len(c.said) {
				j = -1
				for _, line := range toolLines {
					if k := strings.LastIndex(line.text, piece); k >= 0 {
						j = max(j, line.at+k)
					}
				}
			}
			if mine && j >= 0 {
				n = max(n, utf8.RuneCountInString(piece))
				at = max(at, j+len(piece))
			}
		}
		switch {
		case n == 0:
		case at > bestAt:
			best, bestAt, evidence, tie = path, at, n, false
		case at == bestAt:
			tie = true
		}
	}
	if best == "" || tie {
		return "", "", 0
	}
	return best, convoSessionOf(best), evidence
}

// maxScreenLogs: how many of a daemon's conversations are held against one
// screen; convoTailBytes: how much of the end of each is read (as the
// script reads it).
const (
	maxScreenLogs  = 64
	convoTailBytes = 16384
)

// Evidence a screen must give of a conversation for a Codex to be taken to
// be at it: one begun as only it could have begun it (after it started,
// no other Codex there then), a few words of it; any other (one that
// could be another's, or begun before it started), more.
const (
	screenEnough  = 10
	screenEnough2 = 20
)

// candAt: the conversation of that log a daemon holds, begun there.
func candAt(l convoLocated, log, cwd string) *convoCand {
	if i := slices.IndexFunc(l.cands, func(c convoCand) bool { return c.log == log && c.cwd == cwd }); i >= 0 && log != "" {
		return &l.cands[i]
	}
	return nil
}

// screenEnoughFor: the evidence the screen must give of the conversation
// (see screenEnough): a few words where it was begun as only this Codex
// could have begun it, or was found to be its own, and was never one that
// could be either of two; more for any other.
func (s *Server) screenEnoughFor(p *convoProc, c *convoCand, sid string, l convoLocated) int {
	return s.screenEnoughForHost("", p, c, sid, l)
}

func (s *Server) screenEnoughForHost(hostKey string, p *convoProc, c *convoCand, sid string, l convoLocated) int {
	if !s.convoClaimed.contestedOn(hostKey, sid) && (s.convoClaimed.ownsOn(hostKey, sid, p.id()) || onlyItsByTime(p, c, l)) {
		return screenEnough
	}
	return screenEnough2
}

// lastSaid: up to n pieces of what was said lately in the conversation, as
// letters (see letters): of each of its last messages, the end of its last
// text long enough to tell one from another (the end: the start of a long
// one may have scrolled off the screen). Not what was taken back.
func lastSaid(entries []convo.Entry, n int) []string {
	var out []string
	for i := len(entries) - 1; i >= 0 && len(out) < n; i-- {
		e := entries[i]
		if e.Gone || (e.Role != convo.RoleUser && e.Role != convo.RoleAssistant) {
			continue
		}
		for j := len(e.Parts) - 1; j >= 0; j-- {
			p := e.Parts[j]
			if p.Kind != convo.KindText || p.Tool != nil {
				continue
			}
			if t := []rune(saidLetters(p.Text)); len(t) >= 10 {
				out = append(out, string(t[max(0, len(t)-30):]))
				break
			}
		}
	}
	return out
}

// While working, Codex can show only compact tool-call summaries. The
// start of an actual tool argument is evidence too, when no other
// candidate has it. Tool results are deliberately not used: they can
// contain quoted conversations. Never use a rolled-back call.
func screenToolSaid(entries []convo.Entry) []string {
	var out []string
	for i, n := len(entries)-1, 0; i >= 0 && n < 24; i-- {
		e := entries[i]
		if e.Gone || e.Role != convo.RoleAssistant {
			continue
		}
		for _, p := range e.Parts {
			if p.Kind != convo.KindTool || p.Tool == nil {
				continue
			}
			n++
			for _, line := range strings.Split(p.Tool.Detail, "\n") {
				if t := []rune(letters(line)); len(t) >= screenEnough2 {
					out = append(out, string(t[:min(len(t), 30)]))
				}
			}
		}
	}
	return out
}

type screenToolLine struct {
	text string
	at   int // byte offset in letters(screen), for ordering against messages
}

func screenToolLines(screen string) []screenToolLine {
	var out []screenToolLine
	at := 0
	for _, line := range strings.Split(ansi.ReplaceAllString(screen, ""), "\n") {
		text := letters(line)
		// No leading indentation: quoted output and message bodies are
		// indented by the CLI. Only its own top-level call header counts.
		if strings.HasPrefix(line, "• Ran ") || strings.HasPrefix(line, "• Running ") {
			out = append(out, screenToolLine{text: text, at: at})
		}
		at += len(text)
	}
	return out
}

// letters: the letters and digits of a text, as a screen holds them and
// as a log does alike: none of the colours, breaks and spaces of wrapping,
// punctuation, or what Markdown is drawn with (a Codex draws `code`,
// **bold** and [links](…) without their marks, lists with bullets).
func letters(s string) string {
	s = ansi.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return r
		}
		return -1
	}, s)
}

// saidLetters: letters of a text as written, less its code fences' lines
// (```python: the screen shows the code, not the fence or its language).
func saidLetters(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return letters(b.String())
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;:?]*[A-Za-z]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)?|\x1b[()][B0]`)

// procID: a process, as one: its pid and when it started (a pid is used
// again after its process ends).
type procID struct{ pid, start int64 }

func (p *convoProc) id() procID { return procID{p.pid, p.start} }

// onlyItsByTime: the conversation was begun where the Codex runs, after it
// started, and no other Codex there could have begun it (none started
// before it began).
func onlyItsByTime(p *convoProc, c *convoCand, l convoLocated) bool {
	if p.started <= 0 || c.cwd != p.cwd || c.began <= 0 || c.began+convoBeganSlack < p.started {
		return false
	}
	for j := range l.procs {
		q := &l.procs[j]
		if q.id() != p.id() && q.agent == "codex" && q.cwd == c.cwd && q.started > 0 && c.began+convoBeganSlack >= q.started {
			return false
		}
	}
	return true
}

// daemonLog gives a Codex that keeps no log of its own the one its
// app-server daemon keeps for it (the npm package's Codex talks to such a
// daemon, and keeps nothing open itself).
//
// A daemon keeps the logs of conversations long over as well, so which is
// whose is told by where and when: a conversation is of the Codex that
// started last before it began, where it began. Of several so told (a
// Codex beginning another conversation, /new), the one written last. One
// whose Codex is no longer there is of none; nor is one begun before every
// Codex there started. Then nothing is shown rather than another's. One
// already found to be this Codex's (its screen showed it) is of it still.
func (s *Server) daemonLog(p *convoProc, l convoLocated) (took, refused bool) {
	return s.daemonLogFor("", p, l)
}

func (s *Server) daemonLogFor(hostKey string, p *convoProc, l convoLocated) (took, refused bool) {
	if p == nil || p.agent != "codex" || p.log != "" || p.cwd == "" || p.started <= 0 {
		return false, false
	}
	alive := aliveCodex(l)
	s.convoClaimed.seeAliveOn(hostKey, l, alive, l.now())
	var best *convoCand
	var bestSID string
	resumed := false // (best is the one it was started at: not claimed by this — review fork3-6)
	for i := range l.cands {
		c := &l.cands[i]
		sid := convoSessionOf(c.log)
		if c.cwd != p.cwd || sid == "" {
			continue
		}
		// (The one it was started at, "codex resume <id>", begun whenever: a
		// guess as any here, its screen to show it — not left out for having
		// begun before it started, as one of another's is.)
		if r := l.resumeOf[p.pid]; r != "" && strings.EqualFold(sid, r) {
			if best == nil || c.wrote > best.wrote || (c.wrote == best.wrote && c.began > best.began) {
				best, bestSID, resumed = c, sid, true
			}
			continue
		}
		if !s.convoClaimed.ownsOn(hostKey, sid, p.id()) {
			// Begun where this Codex runs, and after it started: one begun
			// before it is another's.
			if c.began <= 0 || c.began+convoBeganSlack < p.started {
				continue
			}
			// Another Codex there it could be of as well (one started
			// before it began too): which is whose cannot be told by this.
			// Neither takes it by this, then or later: once that other has
			// ended, the one left is no more its owner than it was.
			if !onlyItsByTime(p, c, l) {
				s.convoClaimed.contestOn(hostKey, sid)
				refused = true
				continue
			}
		}
		if best == nil || c.wrote > best.wrote || (c.wrote == best.wrote && c.began > best.began) {
			best, bestSID, resumed = c, sid, false
		}
	}
	if best == nil {
		return false, refused
	}
	// (The one it was started at, its argument's: a guess for its screen to
	// confirm, which claims it then — not claimed by the argument, which it
	// may have gone on from since, so that another Codex at it is not kept
	// from it.)
	if resumed {
		if s.convoClaimed.ownedByAnotherOn(hostKey, bestSID, p.id(), alive) {
			return false, true
		}
		p.log, p.sid = best.log, bestSID
		return true, refused
	}
	if !s.convoClaimed.takeOn(hostKey, bestSID, p.id(), p.started, alive, l.now(), false) {
		return false, true // (there is one, but it is another Codex's)
	}
	p.log, p.sid = best.log, bestSID
	return true, refused
}

// convoClaims remembers which Codex each conversation was found to be of,
// so that one left behind by a Codex that has ended is not taken for
// another's, and that one which could be either of two is of neither —
// till the screen of one shows it. Bounded: when it is full, the
// conversations of Codexes long gone are forgotten first, and what is left
// is forgotten rather than any of it being opened up again — nothing more
// is taken then.
type convoClaims struct {
	mu    sync.Mutex
	by    map[string]convoClaim
	in    []string // (in the order they were claimed)
	full  bool     // it has been full: nothing is taken any more
	hosts map[string]*convoHostAlive
}

// convoHostAlive tracks Codex claim liveness refresh state per remote host
// and SSH identity so activity on host B never suppresses refreshes on host A.
type convoHostAlive struct {
	lastAlive  time.Time
	refreshing bool
}

// convoClaimHostKey identifies the remote host and SSH account/identity of sess.
func convoClaimHostKey(sess *term.Session) string {
	if sess == nil {
		return ""
	}
	user, addr := "", ""
	if c := sess.Client(); c != nil {
		user = c.User()
		if ra := c.RemoteAddr(); ra != nil {
			addr = ra.String()
		}
	}
	if sess.OwnerID == 0 && sess.HostID == 0 && sess.HostConfig == "" && user == "" && addr == "" {
		return "sess:" + sess.ID
	}
	return strconv.FormatInt(sess.OwnerID, 10) + "\x00" + strconv.FormatInt(sess.HostID, 10) + "\x00" + sess.HostConfig + "\x00" + user + "@" + addr
}

// convoClaim: the Codex a conversation was found to be of (pid 0: of none
// yet, it could be either of two), and when that Codex was last seen
// running (by the host's clock).
type convoClaim struct {
	pid, start int64
	seen       int64  // unix milliseconds
	disputed   bool   // it was of none once, either of two: its screen showed whose
	host       string // convoClaimHostKey of the host that claimed it
}

func (c convoClaim) of() procID { return procID{c.pid, c.start} }

const (
	maxConvoClaims     = 4096
	maxConvoClaimHosts = 1024
)

// aliveCodex: the Codexes running now.
func aliveCodex(l convoLocated) map[procID]bool {
	alive := map[procID]bool{}
	for i := range l.procs {
		if l.procs[i].agent == "codex" {
			alive[l.procs[i].id()] = true
		}
	}
	return alive
}

func convoClaimKey(hostKey, sid string) string {
	if hostKey == "" {
		return sid
	}
	return hostKey + "\x1f" + sid
}

// owns: the conversation was found to be that process's.
func (c *convoClaims) owns(sid string, p procID) bool {
	return c.ownsOn("", sid, p)
}

func (c *convoClaims) ownsOn(hostKey, sid string, p procID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	was, ok := c.by[convoClaimKey(hostKey, sid)]
	return ok && was.pid != 0 && was.of() == p
}

// ownedByAnotherOn: the conversation was found to be another Codex's, one
// running now.
func (c *convoClaims) ownedByAnotherOn(hostKey, sid string, p procID, alive map[procID]bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	was, ok := c.by[convoClaimKey(hostKey, sid)]
	return ok && was.pid != 0 && was.of() != p && alive[was.of()]
}

// take: the conversation is taken as that process's own, if it may be — it
// is of no other Codex, or of one that was already gone when this one
// started (as a conversation resumed in a new Codex is). shown: its screen
// shows it, which tells one that could be either of two (and of none yet)
// as this one's. alive: the Codexes running now, of which the one it is
// of, if there, is seen again (now: the host's clock). Looking and taking
// are one, so that two readings cannot take the same one.
func (c *convoClaims) take(sid string, p procID, started int64, alive map[procID]bool, now int64, shown bool) bool {
	return c.takeOn("", sid, p, started, alive, now, shown)
}

func (c *convoClaims) takeOn(hostKey, sid string, p procID, started int64, alive map[procID]bool, now int64, shown bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := convoClaimKey(hostKey, sid)
	was, ok := c.by[k]
	if ok && was.pid != 0 && alive[was.of()] {
		was.seen = max(was.seen, now) // (a scan read before another may come in after it)
		c.by[k] = was
	}
	switch {
	case c.full:
		return false
	case ok && was.pid != 0 && was.of() == p:
		was.seen = max(was.seen, now)
		c.by[k] = was
		return true
	case ok && was.pid == 0 && !shown:
		return false // (it could be either of two: of neither, till one's screen shows it)
	case ok && was.pid != 0 && alive[was.of()]:
		return false // (the Codex it is of is still at it)
	case ok && was.pid != 0 && started <= was.seen:
		return false // (it was there beside the one it is of)
	}
	return c.set(k, convoClaim{pid: p.pid, start: p.start, seen: now, disputed: ok && (was.pid == 0 || was.disputed), host: hostKey})
}

// contestedOn: it could be either of two (and is of none yet, or was once).
func (c *convoClaims) contestedOn(hostKey, sid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	was, ok := c.by[convoClaimKey(hostKey, sid)]
	return ok && (was.pid == 0 || was.disputed)
}

func (c *convoClaims) hostStateLocked(hostKey string) *convoHostAlive {
	if c.hosts == nil {
		c.hosts = map[string]*convoHostAlive{}
	}
	st, ok := c.hosts[hostKey]
	if !ok {
		if len(c.hosts) >= maxConvoClaimHosts {
			var oldestKey string
			var oldestAt time.Time
			for k, v := range c.hosts {
				if v.refreshing {
					continue
				}
				if oldestKey == "" || v.lastAlive.Before(oldestAt) {
					oldestKey, oldestAt = k, v.lastAlive
				}
			}
			if oldestKey != "" {
				delete(c.hosts, oldestKey)
			}
		}
		st = &convoHostAlive{}
		c.hosts[hostKey] = st
	}
	return st
}

// seeAliveOn updates liveness for claims belonging to hostKey and records
// hostKey's lastAlive timestamp. Must only be called for full scans covering
// hostKey's Codex processes (never OpenCode-only or single-pane fast scans).
func (c *convoClaims) seeAliveOn(hostKey string, l convoLocated, alive map[procID]bool, now int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hostStateLocked(hostKey).lastAlive = time.Now()
	for i := range l.cands {
		sid := convoSessionOf(l.cands[i].log)
		if sid == "" {
			continue
		}
		k := convoClaimKey(hostKey, sid)
		if was, ok := c.by[k]; ok && was.pid != 0 && alive[was.of()] && was.seen < now {
			was.seen = now
			c.by[k] = was
		}
	}
}

func (c *convoClaims) needsAliveRefreshLocked(hostKey string, now time.Time, ttl time.Duration) bool {
	has := false
	for _, cl := range c.by {
		if cl.pid != 0 && cl.host == hostKey {
			has = true
			break
		}
	}
	if !has {
		return false
	}
	st := c.hosts[hostKey]
	return st == nil || st.lastAlive.IsZero() || now.Sub(st.lastAlive) >= ttl
}

// needsAliveRefresh reports whether convoClaims holds at least one active
// Codex claim for hostKey whose liveness has not been refreshed within ttl.
func (c *convoClaims) needsAliveRefresh(hostKey string, now time.Time, ttl time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.needsAliveRefreshLocked(hostKey, now, ttl)
}

func (c *convoClaims) beginAliveRefresh(hostKey string, now time.Time, ttl time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.needsAliveRefreshLocked(hostKey, now, ttl) {
		return false
	}
	st := c.hostStateLocked(hostKey)
	if st.refreshing {
		return false
	}
	st.refreshing = true
	return true
}

func (c *convoClaims) endAliveRefresh(hostKey string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st := c.hosts[hostKey]; st != nil {
		st.refreshing = false
	}
}

// refreshCodexClaims runs a per-host deduplicated background full scan via
// convoScans so fast-path hits on Claude/Agy panes (or OpenCode-only scans) do
// not starve convoClaimed.seeAliveOn for Codexes running on the same host.
func (s *Server) refreshCodexClaims(sess *term.Session) {
	hostKey := convoClaimHostKey(sess)
	if !s.convoClaimed.beginAliveRefresh(hostKey, time.Now(), convoLocateTTL) {
		return
	}
	go func() {
		defer s.convoClaimed.endAliveRefresh(hostKey)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		tScan := time.Now()
		tmuxName := sess.CurrentTmuxSession()
		boundID := sess.CurrentTmuxSessionID()
		boundSrv, boundSock := sess.CurrentTmuxServerIdentity()
		if boundSock == "" || !isValidTmuxSocket(boundSock) {
			boundSock = tmuxSocketOf(sess)
		}
		locParams := proto.AgentLocateParams{Mode: sess.CurrentPersistence(), TmuxName: tmuxName, TmuxSessionID: boundID, TmuxServerPID: boundSrv, TmuxSocket: boundSock}
		locCmd := convoLocateCommand(sess.CurrentPersistence(), tmuxName, "")
		if sess.CurrentPersistence() == "tmux" && (boundID != "" || boundSrv != "" || boundSock != "") {
			locCmd = convoLocateTmuxWithIdentity(tmuxName, boundID, boundSrv, boundSock, "")
		}
		out, _, looked, shared, err := s.runConvoScan(ctx, sess, locParams, locCmd, time.Time{})
		if err != nil {
			s.perfLocate(locateOp("locate.full", shared), tScan, err, 0, sess.HostID)
			return
		}
		l := parseConvoLocate(string(out))
		s.perfLocate(locateOp("locate.full", shared), tScan, nil, len(l.procs), sess.HostID)
		if l.noProc {
			return
		}
		s.recordLocatedProcs(sess, l, true, "", looked)
		s.convoClaimed.seeAliveOn(hostKey, l, aliveCodex(l), l.now())
	}()
}

// contest: it could be either of two Codexes, so it is of neither (one of
// them ending makes the other no more its owner) — unless it was found to
// be one's already: that stands.
func (c *convoClaims) contest(sid string) {
	c.contestOn("", sid)
}

func (c *convoClaims) contestOn(hostKey, sid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := convoClaimKey(hostKey, sid)
	if _, ok := c.by[k]; !ok {
		c.set(k, convoClaim{host: hostKey})
	}
}

// set keeps it, within what it holds; false when there is no room for
// another and it was not kept. (Held: c.mu.)
func (c *convoClaims) set(sid string, cl convoClaim) bool {
	if c.by == nil {
		c.by = map[string]convoClaim{}
	}
	if _, ok := c.by[sid]; !ok {
		if len(c.in) >= maxConvoClaims {
			c.full = true // (what was said of which is whose is no longer whole)
			return false
		}
		c.in = append(c.in, sid)
	}
	c.by[sid] = cl
	return true
}

// convoBeganSlack: how much before a Codex started its conversation may
// seem to have begun. Both times come from the host's own clock, but when
// a process started is known only to the second (the host's boot time is).
const convoBeganSlack = 1_500

// convoSessionOf: the resumable session a Codex log is of. After rewind,
// Codex appends _<writer segment> while session_meta keeps the original ID.
func convoSessionOf(log string) string {
	if m := codexRolloutName.FindStringSubmatch(log[strings.LastIndexByte(log, '/')+1:]); m != nil {
		return m[1]
	}
	return ""
}

// pickConvoProc chooses the process running in the pane: for herdr, the
// pane (pane) of the herdr server the session is attached to; for tmux,
// the pane (pane: the active one, or the one asked of) of the session's
// tmux server. A Claude Code started from inside the pane (by the agent, as
// a command or in a terminal of its own) has the pane's variables too, so
// only one that is the pane's own counts: under herdr (a herdr process
// among its ancestors), or (tmux) with the pane's terminal (paneTTY) as its
// input, where that is known. Of several, by this order:
//   - the one whose session is want (what herdr says the pane runs; "" when
//     it says none);
//   - one not started under another of them (the agent, not what it ran);
//   - the one started last.
func pickConvoProc(procs []convoProc, persistence, pane, herdrSocket, tmuxPID, paneTTY, want string) *convoProc {
	own := func(p *convoProc) bool {
		if persistence == "tmux" {
			return paneTTY == "" || p.tty == paneTTY
		}
		for _, a := range p.anc {
			if a.comm == "herdr" {
				return true
			}
		}
		return false
	}
	var in []*convoProc
	for i := range procs {
		p := &procs[i]
		switch persistence {
		case "herdr":
			if pane == "" || herdrSocket == "" || p.herdrPane != pane || p.herdrSocket != herdrSocket {
				continue
			}
		case "tmux":
			if pane == "" || p.tmuxPane != pane || p.tmuxServerPID != tmuxPID {
				continue
			}
		default:
			continue
		}
		if own(p) {
			in = append(in, p)
		}
	}
	under := func(p *convoProc) bool {
		for _, q := range in {
			for _, a := range p.anc {
				if q != p && a.pid == q.pid {
					return true
				}
			}
		}
		return false
	}
	// (Higher first, in that order:
	//   1. not started under another agent in this pane (descendant cannot beat parent);
	//   2. foreground process in the pane (suspended old agent cannot beat foreground agent);
	//   3. session ID hint only as a tiebreaker among equal (!under, fg) peers.)
	rank := func(p *convoProc) [3]bool {
		return [3]bool{!under(p), p.fg, want != "" && p.sid == want}
	}
	ahead := func(a, b [3]bool) bool {
		for k := range a {
			if a[k] != b[k] {
				return a[k]
			}
		}
		return false
	}
	var best *convoProc
	var bestRank [3]bool
	for _, p := range in {
		if r := rank(p); best == nil || ahead(r, bestRank) || r == bestRank && p.start > best.start {
			best, bestRank = p, r
		}
	}
	if best == nil {
		return nil
	}
	// Return a per-request copy so request-level inference (OpenCode sid, Codex
	// daemon log, Devin session) never mutates shared watcher/scan snapshots.
	cp := *best
	return &cp
}

// convoGens numbers generations across all states, so a state made anew
// (the old one forgotten while a browser still held its numbers) never
// repeats one. Nor across restarts: counted from a random start (as
// instance tells runs apart), not from zero. From zero, a browser that had
// followed a log before a restart met the same generation again for another
// reading, and asked it only for what changed since a revision the new
// reading had not reached: nothing more of the conversation showed, nor
// its own message sent just before. (Random rather than the clock's time:
// a clock put back would repeat that.)
var convoGens = func() *atomic.Int64 {
	var g atomic.Int64
	g.Store(genStart())
	return &g
}()

// genStart: where a run's generations begin, at random in [2^50, 2^52):
// two runs meet only by a chance of their counts over 2^51, and the numbers
// stay well within those a browser holds exactly (2^53).
func genStart() int64 {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return 1<<50 + int64(binary.BigEndian.Uint64(b)%(3<<50))
}

// convoState is what the gateway knows of one session's conversation.
// earlyTitle: the name the person gave a session further back in its log
// than was read, looked for beside reading (see lookEarlierTitle).
type earlyTitle struct {
	mu   sync.Mutex
	gen  int64  // the reading it was looked for in
	line []byte // its row, once found; taken in once
	done bool
}

type convoState struct {
	used        atomic.Int64 // unix nanoseconds of the last request
	inUse       atomic.Int32 // requests holding it now: it is not let go meanwhile
	relocating  atomic.Bool  // a check of what the pane runs is under way beside (see relocateLater)
	relocFailed atomic.Bool  // the last such check failed: the next is made before answering
	relocAfter  atomic.Int64 // a press found another process in the pane, then (unix ns): checked again before the next answer, by a scan begun after, till one succeeds
	noLog       atomic.Bool  // true while the pane has no bound log file yet (reason == convoNoLog || log == "")
	scanAfter   time.Time    // (under mu) the next look takes a scan begun after this, not one shared from before
	mu          sync.Mutex
	located     time.Time
	// weak: bound by the short look on what does not prove it (a Codex's
	// thread told by its resume argument or its folder, not a log of its
	// own): shown so, but no word on where keys go (convoBound), and the
	// checks beside are the scan's (see locateConvo).
	weak bool
	// guessed: whose conversation this is was told by where and when it
	// began (a Codex whose log its daemon keeps), and by what the pane's
	// screen showed of it: screenSID, of the process screenPID/screenStart,
	// as it was at screenAt.
	guessed           bool
	screenAt          time.Time
	screenPID         int64
	screenStart       int64
	screenSID         string
	screenLog         string
	screenFrom        string    // (the conversation it was taken for when the screen was asked)
	screenNo          bool      // (what its screen showed when last asked is another's: nothing is shown)
	screenWeak        bool      // (it showed one, too little of it to take it by)
	pane              string    // (herdr) the pane it was located for
	reason            string    // why there is nothing to read, when there is not
	locatingSince     time.Time // when this pane continuously entered convoLocating (zero when not locating)
	locatingMissBegan time.Time // began time of the last scan that missed this active Claude pane
	sid, log          string
	piRealLog         string     // (pi) pinned canonical realpath verified on every read
	gen               int64      // changes when another log is read: what was shown does not apply
	bind              *convoBind // the process the log is of, while there is one
	parser            convo.Parser
	lineage           *lineageExtractor // raw JSONL herdr child-creation extractor (reset on adopt/truncation)
	lineageAgent      string
	lineageSocket     string
	early             earlyTitle // (see lookEarlierTitle)
	agent             string     // whose log: "claude", "codex" or "opencode"
	// (A Codex in tmux: whether its title said it waits, for whom, when.)
	cxTitleAt     time.Time
	cxTitleFor    string
	cxTitleWait   bool
	cxTitleFail   bool // (the read failed: not read again for convoTitleBackoff, from cxTitleFailAt)
	cxTitleFailAt time.Time
	// (An Antigravity CLI pane: whether its live screen showed a permission/question dialog or queued prompts.)
	agyWaitAt          time.Time
	agyWaitFor         string
	agyWait            bool
	agyQueued          []convo.Queued
	agyQueuedAt        time.Time
	agyQueuedFor       string
	agyWaitFail        bool
	agyWaitFailAt      time.Time
	agyMode            string
	agyModeAt          time.Time
	agyModeFor         string
	agyIdleBox         bool
	agyInterruptNotice bool
	agyIdleBoxStreak   int
	agyIdleBoxFor      string
	agyIdleBoxStep     int
	// (A Devin CLI pane: whether its live screen showed an approval menu or idle input.)
	dvWaitAt     time.Time
	dvWaitFor    string
	dvWait       bool
	dvIdle       bool
	dvWaitFail   bool
	dvWaitFailAt time.Time
	// (An OpenCode 2.5+ tmux pane: whether its live screen showed a permission/question prompt in place of its input box.)
	ocWaitAt     time.Time
	ocWaitFor    string
	ocWait       bool
	ocWaitFail   bool
	ocWaitFailAt time.Time
	// (An Antigravity CLI conversation: last stat / successful query of step_type=17 ERROR_MESSAGE rows from conversations/<sid>.db.)
	agyDBStatAt    time.Time
	agyDBQueriedAt time.Time
	agyDBMinIdx    int
	agyDBChecked   bool
	agyDBSize      int64
	agyDBMtime     time.Time
	agyDBWalExist  bool
	agyDBWalSize   int64
	agyDBWalMtime  time.Time
	agyDBWasBusy   bool
	agyDBWasGrew   bool
	// (An Antigravity CLI parent conversation: cached waiting subagents from conversation_summaries.db.)
	agyWaitSubStatAt    time.Time
	agyWaitSubQueriedAt time.Time
	agyWaitSubChecked   bool
	agyWaitSubSize      int64
	agyWaitSubMtime     time.Time
	agyWaitSubWalExist  bool
	agyWaitSubWalSize   int64
	agyWaitSubWalMtime  time.Time
	agyWaitingSubs      []convoWaitingSubagent
	// (An Antigravity CLI transcript: 64-byte content anchors detecting
	// in-place TranscriptAppender.Rewrite when SFTP Stat().Sys() is nil and
	// ModTime() has only second-level resolution.)
	agyHeadAnchor  [32]byte
	agyHeadLen     int
	agyTailAnchor  [32]byte
	agyTailOff     int64
	agyTailLen     int
	agyTailBuf     []byte
	agyFromAnchor  [32]byte
	agyFromLen     int
	agyStatSeenAt  time.Time
	agyStatSettled bool
	offset         int64 // read up to here
	size           int64 // the log's size when last looked at
	mtime          time.Time
	grewAt         time.Time // when the log last grew, as this gateway saw it (at first, its own time of writing)
	older          bool      // the log has more before what was read
	from           int64     // where in the log the first line read begins (-1 until a first line is whole)
	// olderLog: the log what came before is read from, where it is not log
	// (a Codex conversation rewound: the log before, from where the one
	// after goes on: convo_codex_chain.go); olderBase: that log's base (to
	// check what is read first of it ends where it should), olderChecked
	// whether it was; hops: logs gone back through.
	olderLog     string
	olderBase    codexBase
	olderChecked bool
	hops         int
	olderSeen    map[string]bool // (the logs gone back through: none twice — review r2b-6)
	// chainStart: gone back through at least one log to one that goes on
	// from none — the conversation's own start read, whatever the last log
	// is (a copy, a segment after a rewind): not said to be elsewhere.
	chainStart bool
	// named: bound by its conversation's name, its pane's title showing it
	// (tmux, codexTmuxNamed): vouching for a press only with its title read
	// anew then — it may have gone to another since (/new, /resume).
	named                 bool
	more                  bool   // the last read stopped before the end
	status                string // (tmux) the process's own word: "busy", "idle", or "" when not known
	skipping              bool   // in a line too long to keep, until its end
	long                  []byte // a line longer than a read, so far, its images' data left out (nil when not in one)
	strip                 b64Strip
	ocCursor              int64 // (OpenCode) rows written since this are read next (unix ms)
	ocCursorK             int   // (OpenCode) and, stopped within its millisecond, the last row read in it
	ocCursorID            string
	ocService             bool      // (OpenCode 2.x) connected to shared background service (false for --standalone / 1.x)
	noReaderAt            time.Time // (OpenCode, Devin) when reading found no python3
	dvTip                 int64     // (Devin) the node its line was at when last read: what is after it is read next
	dvLastLiveCanceled    bool      // (Devin) true ONLY when the latest live SQLite query fetched rows ending in canceled/interrupted
	sub                   bool      // a subagent's own log (see apiConversationSubagent)
	sidechain             bool      // true for Claude Code's subagents/agent-*.jsonl (sidechain rows); false for standalone CLI sessions
	rewindTarget          string    // active pending rewind target message ID overlaid for this state's gen
	runningSig            string    // last Running() id signature observed (nudges cmdProber on change)
	freshMetaAt           time.Time // cached fresh (no_log) model/effort
	freshMetaFor          string    // agent:pid:start:session cache key
	freshMeta             *convo.Meta
	freshMetaInvalidAfter atomic.Int64 // unix ns; invalidated immediately on Corral model/effort switch
	freshMetaPID          atomic.Int64
	freshMetaStart        atomic.Int64
	freshKnownMu          sync.Mutex
	freshKnownFor         string
	freshKnownModel       string
	freshKnownEffort      string
	freshKnownMode        string
	freshKnownSwitched    bool
}

// newParser: a parser for the log read, a subagent's own as such (its
// side-chain rows its own); every reader made anew is made by it.
func (st *convoState) newParser() convo.Parser {
	if st.sub && st.sidechain && st.agent == "claude" { // (a Codex subagent's log or standalone claude -p log is a normal log)
		return convo.NewClaudeSub()
	}
	return convo.New(st.agent)
}

func (st *convoState) meta() convo.Meta {
	m := st.parser.Meta()
	if st.agent == "codex" {
		name := st.log[strings.LastIndexByte(st.log, '/')+1:]
		m.HistoryPartial = codexRolloutName.MatchString(name) && strings.Contains(name, "_")
		if st.chainStart {
			// (What came before it read too, from the logs it goes on from, to its start.)
			m.HistoryPartial, m.Forked = false, false
		}
	}
	if st.bind != nil && st.bind.ac != "" && m.Window > 0 {
		if at := resolveAutoCompact(st.bind.ac, m.Model, m.Window); at > 0 {
			m.AutoCompact = at
			m.AutoCompactBy = "setting"
		}
	}
	return m
}

// resolveAutoCompact parses the sanitized key=int list emitted by claude_ep
// (e.g. "claude-opus-5-5=400000,global=500000,pct=40") and resolves the active
// auto-compact token threshold for the session's model and window.
func resolveAutoCompact(acRaw, model string, window int64) int64 {
	if acRaw == "" || window <= 0 {
		return 0
	}
	var globalWin int64
	var pctOverride int64
	models := map[string]int64{}
	for _, part := range strings.Split(acRaw, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok || k == "" || v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			continue
		}
		switch k {
		case "global":
			if globalWin == 0 {
				globalWin = n
			}
		case "pct":
			if pctOverride == 0 && n <= 100 {
				pctOverride = n
			}
		default:
			lk := strings.ToLower(k)
			if _, exists := models[lk]; !exists {
				models[lk] = n
			}
		}
	}
	normModel := strings.ToLower(strings.TrimSpace(model))
	baseModel := normModel
	if i := strings.IndexByte(baseModel, '['); i > 0 {
		baseModel = baseModel[:i]
	}
	var chosen int64
	if normModel != "" {
		if n, ok := models[normModel]; ok {
			chosen = n
		} else if n, ok := models[baseModel]; ok {
			chosen = n
		} else {
			bestLen := 0
			for k, n := range models {
				if len(k) > bestLen && strings.HasPrefix(baseModel, k+"-") {
					bestLen = len(k)
					chosen = n
				}
			}
		}
	}
	if chosen == 0 && globalWin > 0 {
		chosen = globalWin
	}
	if chosen == 0 && pctOverride > 0 {
		chosen = (window * pctOverride) / 100
	}
	if chosen <= 0 || chosen > window {
		return 0
	}
	return chosen
}

type convoStates struct {
	mu       sync.Mutex
	m        map[string]*convoState
	agyNames map[string]string
}

const maxAgySessionNames = 2048

func agySessionNameSIDKey(sess *term.Session, sid string) string {
	if sess == nil || sid == "" || sid == convoNoSession {
		return ""
	}
	return "sid:" + strconv.FormatInt(sess.OwnerID, 10) + "\x00" + strconv.FormatInt(sess.HostID, 10) + "\x00" + sid
}

func agySessionNamePaneKey(sess *term.Session, pane string) string {
	if sess == nil || sess.ID == "" {
		return ""
	}
	return "pane:" + sess.ID + "\x00" + pane
}

func (c *convoStates) setAgySessionName(sess *term.Session, pane, sid, name string) {
	if c == nil || sess == nil {
		return
	}
	name = sanitizeClaudeSessionName(name)
	if name == "" {
		return
	}
	sk := agySessionNameSIDKey(sess, sid)
	pk := agySessionNamePaneKey(sess, pane)
	if sk == "" && pk == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.agyNames == nil {
		c.agyNames = map[string]string{}
	}
	if len(c.agyNames) >= maxAgySessionNames {
		for k := range c.agyNames {
			delete(c.agyNames, k)
			if len(c.agyNames) < maxAgySessionNames/2 {
				break
			}
		}
	}
	if sk != "" {
		c.agyNames[sk] = name
		if pk != "" {
			delete(c.agyNames, pk)
		}
	} else if pk != "" {
		c.agyNames[pk] = name
	}
}

func (c *convoStates) getAgySessionName(sess *term.Session, pane, sid string) string {
	if c == nil || sess == nil {
		return ""
	}
	sk := agySessionNameSIDKey(sess, sid)
	pk := agySessionNamePaneKey(sess, pane)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.agyNames) == 0 {
		return ""
	}
	if sk != "" {
		if v, ok := c.agyNames[sk]; ok && v != "" {
			return v
		}
		if pk != "" {
			if v, ok := c.agyNames[pk]; ok && v != "" {
				c.agyNames[sk] = v
				delete(c.agyNames, pk)
				return v
			}
		}
		return ""
	}
	if pk != "" {
		return c.agyNames[pk]
	}
	return ""
}

func (c *convoStates) clearAgyPaneSessionName(sess *term.Session, pane string) {
	if c == nil || sess == nil {
		return
	}
	pk := agySessionNamePaneKey(sess, pane)
	if pk == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.agyNames, pk)
}

func (c *convoStates) get(id string) *convoState {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*convoState{}
	}
	for k, st := range c.m {
		if k != id && st.idle() && st.inUse.Load() == 0 {
			delete(c.m, k)
		}
	}
	st, ok := c.m[id]
	// At most convoStatesMax, across sessions and users: the one used
	// longest ago gives way (its reader starts over if it asks again). One a
	// request holds stays (dropping it would make a second state read the
	// same log beside it); past the limit while all were in use, every later
	// request brings the count back down.
	room := convoStatesMax
	if ok {
		room++ // (this one stays)
	}
	for len(c.m) >= room {
		old, at := "", int64(0)
		for k, s := range c.m {
			if u := s.used.Load(); k != id && s.inUse.Load() == 0 && (old == "" || u < at) {
				old, at = k, u
			}
		}
		if old == "" {
			break // (all in use: as many as requests under way, for a moment)
		}
		delete(c.m, old)
	}
	if !ok {
		st = &convoState{gen: convoGens.Add(1)}
		c.m[id] = st
	}
	st.used.Store(time.Now().UnixNano())
	st.inUse.Add(1) // (the caller lets go with done)
	return st
}

func (st *convoState) done() { st.inUse.Add(-1) }

// peek: the state of id, if there is one; nil else. Nothing is made, nor
// let go to make room (see get).
func (c *convoStates) peek(id string) *convoState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[id]
}

// forgetPrefix removes all cached states whose key starts with prefix.
func (c *convoStates) forgetPrefix(prefix string) {
	if c == nil || prefix == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.m {
		if strings.HasPrefix(k, prefix) {
			delete(c.m, k)
		}
	}
}

// revokeConvoStateLocked clears all bound process, log, parser, cursor, and
// screen caches on st and returns the previously bound log path (if any).
// Caller must hold st.mu.
func revokeConvoStateLocked(st *convoState) string {
	if st == nil {
		return ""
	}
	oldLog := st.log
	st.bind = nil
	st.adopt("", "", "", convoNoAgent)
	st.located = time.Time{}
	st.pane = ""
	st.screenPID, st.screenStart, st.screenSID, st.screenLog = 0, 0, "", ""
	st.screenNo, st.screenWeak, st.screenAt, st.screenFrom = false, false, time.Time{}, ""
	st.cxTitleAt, st.cxTitleFor, st.cxTitleWait, st.cxTitleFail = time.Time{}, "", false, false
	st.ocWaitAt, st.ocWaitFor, st.ocWait, st.ocWaitFail = time.Time{}, "", false, false
	st.relocAfter.Store(time.Now().UnixNano())
	return oldLog
}

// revokeDerivedPaneCaches drops all derived reading caches (turns, images,
// subagent scans/readers, and push hint bindings) for (sess, key, pane, oldLog).
func (s *Server) revokeDerivedPaneCaches(sess *term.Session, key, pane, oldLog string) {
	if s == nil || sess == nil {
		return
	}
	s.turns.forget(key)
	s.subConvos.forgetPrefix(key + "\x00")
	s.codexPerms.forgetPaneKey(s, sess.OwnerID, sess.HostID, key)
	if oldLog != "" {
		images.forget(sess.ID, oldLog)
		s.subScans.forget(sess.ID, oldLog)
	}
	if s.events != nil {
		keyPane := ""
		if sess.CurrentPersistence() == "herdr" || (sess.CurrentPersistence() == "tmux" && pane != "") {
			keyPane = pane
		}
		s.events.RecordBindingWithActivity(sess.OwnerID, sess.HostID, sess.ID, keyPane, pane, 0, "", time.Time{})
	}
}

// revokeTmuxPaneState clears cached conversation state and all derived reading
// caches (turns, images, subagent readers/scans, push hints) for (sess, pane)
// when pane ownership changes or the pane leaves the session. Must not be
// called while holding st.mu.
func (s *Server) revokeTmuxPaneState(sess *term.Session, pane string) {
	if s == nil || sess == nil {
		return
	}
	key := convoStateKey(sess, pane)
	var oldLog string
	if st := s.convos.peek(key); st != nil {
		st.mu.Lock()
		oldLog = revokeConvoStateLocked(st)
		// Forget leaf-locked log caches under st.mu so a concurrent caller
		// racing on revokeTmuxPaneState cannot return before revocation finishes.
		if oldLog != "" {
			images.forget(sess.ID, oldLog)
			s.subScans.forget(sess.ID, oldLog)
		}
		st.mu.Unlock()
	}
	s.revokeDerivedPaneCaches(sess, key, pane, oldLog)
	s.looks.forget(sess.ID, pane)
	if sess.CurrentPersistence() == "tmux" && pane != "" {
		legacyKey := sess.ID + "\x00"
		if legacy := s.convos.peek(legacyKey); legacy != nil {
			var legacyLog string
			legacy.mu.Lock()
			if legacy.bind != nil && legacy.bind.Pane == pane {
				legacyLog = revokeConvoStateLocked(legacy)
			}
			legacy.mu.Unlock()
			if legacyLog != "" {
				s.revokeDerivedPaneCaches(sess, legacyKey, "", legacyLog)
			}
		}
	}
}

// invalidateTmuxHost bumps host scan generations once per missing/moved pane. Safe under st.mu.
func (s *Server) invalidateTmuxHost(sess *term.Session, pane string) {
	if s == nil || sess == nil || sess.CurrentPersistence() != store.PersistTmux {
		return
	}
	if s.convoScans.invalidate(sess, pane) {
		s.tmuxWatch.invalidate(sess.ID)
		return
	}
	s.tmuxWatch.nudge(sess.ID)
}

// revokeTmuxPaneMoved revokes pane state, invalidates host scans once, and nudges the watcher.
func (s *Server) revokeTmuxPaneMoved(sess *term.Session, pane string) {
	if s == nil || sess == nil {
		return
	}
	s.revokeTmuxPaneState(sess, pane)
	s.invalidateTmuxHost(sess, pane)
}

// verifyTmuxPaneAccess confirms pane currently belongs to sess's bound tmux
// server and immutable session_id before serving cached conversation/turns/
// image/subagent state. It uses a fresh watcher snapshot when available, else
// runs one lightweight display-message check. On ownership mismatch or missing
// pane, it revokes all derived reading state for that pane.
func (s *Server) verifyTmuxPaneAccess(ctx context.Context, sess *term.Session, pane string) error {
	return s.verifyTmuxPaneAccessMode(ctx, sess, pane, true)
}

// verifyTmuxPaneAccessLive performs a non-cached live tmux pane ownership check
// against the bound tmux server and session_id, failing closed if ownership
// cannot be verified.
func (s *Server) verifyTmuxPaneAccessLive(ctx context.Context, sess *term.Session, pane string) error {
	return s.verifyTmuxPaneAccessMode(ctx, sess, pane, false)
}

func (s *Server) verifyTmuxPaneAccessMode(ctx context.Context, sess *term.Session, pane string, useCache bool) error {
	if s == nil || sess == nil || sess.CurrentPersistence() != "tmux" {
		return nil
	}
	if pane == "" {
		if !useCache {
			return errPaneMissing
		}
		return nil
	}
	if useCache {
		if _, _, _, state := s.tmuxWatch.recentPane(sess, pane, tmuxRecentSnapTTL); state == tmuxCacheHit {
			return nil
		} else if state == tmuxCacheForbidden {
			s.revokeTmuxPaneState(sess, pane)
			return errPaneForbidden
		}
	}
	if sess.Client() == nil {
		if !useCache {
			return errPaneUnverified
		}
		return nil
	}
	_, err := s.checkTmuxPaneLive(ctx, sess, pane, useCache)
	return err
}

func (s *Server) checkTmuxPaneLive(ctx context.Context, sess *term.Session, pane string, allowUnverified bool) (convoLocated, error) {
	if s == nil || sess == nil || sess.Client() == nil {
		return convoLocated{}, errPaneUnverified
	}
	id := s.ensureTmuxTarget(ctx, sess)
	liveGen := s.convoScans.currentGen(sess)
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	chkRes, chkErr := sshx.Exec(cctx, sess.Client(), tmuxCheckPaneCommand(id.SocketPath, sess.CurrentTmuxSession(), id.SessionID, id.ServerPID, pane), 8<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if chkErr != nil {
		return convoLocated{}, chkErr
	}
	chk := parseConvoLocate(string(chkRes.Out))
	if chk.paneOther {
		s.revokeTmuxPaneMoved(sess, pane)
		return chk, errPaneForbidden
	}
	if chk.paneMissing {
		s.revokeTmuxPaneMoved(sess, pane)
		return chk, errPaneMissing
	}
	if !allowUnverified && chk.tmuxActive != pane && chk.paneTTY == "" {
		return chk, errPaneUnverified
	}
	if pane != "" && (chk.tmuxActive == pane || chk.paneTTY != "") {
		s.convoScans.clearInvalidPane(sess, liveGen, pane)
	}
	return chk, nil
}

// claudeVersions returns the Claude Code versions observed in active
// conversation states whose session id is in sessIDs.
func (c *convoStates) claudeVersions(sessIDs map[string]bool) []string {
	if len(sessIDs) == 0 {
		return nil
	}
	c.mu.Lock()
	var states []*convoState
	for k, st := range c.m {
		sid, _, _ := strings.Cut(k, "\x00")
		if sessIDs[sid] && !st.idle() {
			states = append(states, st)
		}
	}
	c.mu.Unlock()
	var versions []string
	for _, st := range states {
		st.mu.Lock()
		if st.agent == "claude" && st.parser != nil {
			if v := strings.TrimSpace(st.parser.Meta().Version); v != "" {
				versions = append(versions, v)
			}
		}
		st.mu.Unlock()
	}
	return versions
}

// hasAgy reports whether any active conversation state on termID is bound to agy.
func (c *convoStates) hasAgy(termID string) bool {
	if termID == "" {
		return false
	}
	prefix := termID + "\x00"
	c.mu.Lock()
	var states []*convoState
	for k, st := range c.m {
		if strings.HasPrefix(k, prefix) && !st.idle() {
			states = append(states, st)
		}
	}
	c.mu.Unlock()
	for _, st := range states {
		st.mu.Lock()
		isAgy := st.agent == "agy"
		st.mu.Unlock()
		if isAgy {
			return true
		}
	}
	return false
}

// claudePID returns the foreground Claude Code process PID currently bound to
// terminal session termID (preferring the conversation matching convoSID when
// given), or 0 if none is known. Used to honor the session's
// CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC environment variable.
func (c *convoStates) claudePID(termID, convoSID string) int64 {
	if termID == "" {
		return 0
	}
	prefix := termID + "\x00"
	c.mu.Lock()
	var states []*convoState
	for k, st := range c.m {
		if strings.HasPrefix(k, prefix) && !st.idle() {
			states = append(states, st)
		}
	}
	c.mu.Unlock()
	var fallback int64
	for _, st := range states {
		st.mu.Lock()
		if st.agent == "claude" && st.bind != nil && st.bind.PID > 0 {
			if convoSID != "" && (st.bind.Session == convoSID || st.sid == convoSID) {
				pid := st.bind.PID
				st.mu.Unlock()
				return pid
			}
			if fallback == 0 {
				fallback = st.bind.PID
			}
		}
		st.mu.Unlock()
	}
	return fallback
}

func (st *convoState) idle() bool {
	return time.Since(time.Unix(0, st.used.Load())) > convoIdle
}

// convoNoSession stands for the session of a Codex that has none open yet
// (it begins its log with the first message).
const convoNoSession = "00000000-0000-0000-0000-000000000000"

// Reasons there is nothing to show.
const (
	convoNoAgent  = "no_agent"  // no Claude Code in the pane
	convoLocating = "locating"  // herdr says an active Claude Code runs here, but the scan has not found its process yet
	convoNotFound = "not_found" // herdr still reports active Claude Code, but locate has missed it for >60s
	convoNoLog    = "no_log"    // it has not written its log yet (a new conversation)
	// convoNotTold: which conversation the Codex in the pane is at cannot
	// be told (its log is its daemon's, and what was taken for it is not
	// what the pane shows).
	convoNotTold     = "not_told"
	convoUnsupported = "unsupported" // the host has no /proc, or the session is a plain shell
	// (and convoNoReader: see convo_opencode.go)
)

// convoBind says what the entries are of: the pane, the Claude Code process
// in it (its pid and start time) and its session, so the browser can tell
// whether what it shows, and what it would act on, is still that.
type convoBind struct {
	Pane        string `json:"pane"`
	TerminalID  string `json:"terminal_id,omitempty"` // (herdr: terminal instance id of the pane)
	PID         int64  `json:"pid"`
	Start       int64  `json:"start"`
	Session     string `json:"session"`
	SessionName string `json:"session_name,omitempty"` // (Claude Code) sessions/<pid>.json "name" (SendMessage name)
	Agent       string `json:"agent"`                  // "claude" or "codex"
	Title       string `json:"title,omitempty"`        // (tmux: the pane's title)
	// Via: the host the process's requests go to, where it is not the
	// model maker's own ("sub2api.example.com"); absent where it is, and
	// for an agent whose endpoint is not read (OpenCode's). Auth: how it
	// signs in (convoAuths). The host of the address only: a token, and a
	// key an address may carry, stay on the host.
	Via              string `json:"via,omitempty"`
	Auth             string `json:"auth,omitempty"`
	Transport        string `json:"transport,omitempty"`          // "acp" for Antigravity native ACP sessions
	WorkerInstanceID string `json:"worker_instance_id,omitempty"` // ACP worker instance ID
	Sandbox          string `json:"sandbox,omitempty"`            // "enabled" | "disabled" | "unknown"
	ac               string
	// started is when the process started (unix milliseconds; 0 when not
	// known): what was queued before was another process's.
	started int64
	cwd     string
}

type convoAnswer struct {
	// QuietMs: how long since the log last grew (what was read of it; for
	// OpenCode, its rows), in milliseconds.
	QuietMs int64 `json:"quiet_ms,omitempty"`
	// WaitingFor: with AgentStatus "waiting", what Claude Code waits for
	// (see convoProcStatus).
	WaitingFor string `json:"waiting_for,omitempty"`
	Available  bool   `json:"available"`
	Reason     string `json:"reason,omitempty"`
	Gen        int64  `json:"gen"`
	Rev        int    `json:"rev"`
	Reset      bool   `json:"reset,omitempty"` // drop what was shown: these are all the entries
	Older      bool   `json:"older,omitempty"` // the conversation began before the first entry
	// OlderCut: what is before cannot be read in as well (as many entries
	// are kept as there may be); older=1 brings nothing more.
	OlderCut bool       `json:"older_cut,omitempty"`
	More     bool       `json:"more,omitempty"` // more of the log is to be read: ask again soon
	Bind     *convoBind `json:"bind,omitempty"`
	// AgentStatus (tmux, where herdr does not say): "busy" or "idle" as
	// Claude Code's file for the process says; absent when not known.
	// "waiting" in herdr too (herdr does not say that of a dialog open).
	AgentStatus string `json:"agent_status,omitempty"`
	// BgCmds (tmux, where herdr's summary does not say): for a Claude Code
	// at rest, how many commands it left running in the background, and the
	// first of them (see convo_tmux_cmds.go).
	BgCmds      int       `json:"bg_cmds,omitempty"`
	BgCmdList   []bgCmd   `json:"bg_cmd_list,omitempty"`
	BgCmdTasks  []string  `json:"bg_cmd_tasks,omitempty"`
	BgAgentList []bgAgent `json:"bg_agent_list,omitempty"`
	// Title is the session's own (Claude Code's, or the person's);
	// Tasks the agent's task list as the log has it.
	Title string       `json:"title,omitempty"`
	Tasks []convo.Task `json:"tasks,omitempty"`
	Meta  *convo.Meta  `json:"meta,omitempty"` // what it runs with, as the log says
	// Queued is what the person sent that the agent has not taken in yet.
	Queued []convo.Queued `json:"queued,omitempty"`
	// Running is what the agent set going and left to itself: a command in
	// the background, a subagent on its own.
	Running []convo.Running `json:"running,omitempty"`
	// EndedCmds are background commands from the conversation log that have
	// finished (via <task-notification>, TaskStop, or task_status).
	EndedCmds []convo.EndedCmd `json:"ended_cmds,omitempty"`
	// DefaultChanged: a model switch here left the default model of new
	// sessions changed (not put back), lately.
	DefaultChanged bool `json:"default_changed,omitempty"`
	// Peers maps "<pid>:<proc_start>" of verified cross-session peer messages in
	// this conversation to currently-online Corral agent sessions/panes matched
	// from the latest locate scan.
	Peers              map[string]convo.PeerInfo `json:"peers,omitempty"`
	WaitingSubagents   []convoWaitingSubagent    `json:"waiting_subagents,omitempty"`
	PermissionRequest  *convoPermissionRequest   `json:"permission_request,omitempty"`
	PermissionRequests []convoPermissionRequest  `json:"permission_requests,omitempty"`
	PermissionOutcome  *convoPermissionOutcome   `json:"permission_outcome,omitempty"`
	AcpLive            *proto.AgyACPLiveTurn     `json:"acp_live,omitempty"`
	AcpAuthRequired    bool                      `json:"acp_auth_required,omitempty"`
	AcpSandbox         string                    `json:"acp_sandbox,omitempty"`
	AcpLastError       string                    `json:"acp_last_error,omitempty"`
	Entries            []convo.Entry             `json:"entries"`
}

// GET /api/sessions/{id}/conversation?pane=<herdr pane>&gen=<n>&rev=<n>[&older=1]
//
// The entries changed since revision rev of generation gen; all of them when
// gen is not the current one (then reset is set). older=1 reads in the part
// of the log before what was read (convoOlderStep of it): its entries come
// as changed ones, before the others (lower seqs).
// POST /api/sessions/{id}/conversation/unlook {"pane", "look"} → 204: an
// agents page no longer shows that agent, the time it showed it named by
// look (another picked, the page hidden or left): it is alerted about again
// at once, not lookTTL after its last reading.
func (s *Server) apiConversationUnlook(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var b struct {
		Pane string `json:"pane"`
		Look string `json:"look"`
	}
	if err := readJSON(r, &b); err != nil || !validSessionPane(sess.CurrentPersistence(), b.Pane) || !lookID.MatchString(b.Look) {
		writeError(w, http.StatusBadRequest, "bad_request", "bad pane or look")
		return
	}
	s.looks.end(sess.ID, b.Pane, b.Look)
	w.WriteHeader(http.StatusNoContent)
}

// lookID: what a page names a time it shows an agent by.
var lookID = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

func (s *Server) apiConversation(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	pane := q.Get("pane")
	gen, _ := strconv.ParseInt(q.Get("gen"), 10, 64)
	rev, _ := strconv.Atoi(q.Get("rev"))
	older := q.Get("older") == "1"
	look := q.Get("look")
	ans, ok := s.readConversation(w, r, sess, pane, gen, rev, older, look)
	if !ok {
		return
	}
	if !ans.Available {
		writeJSON(w, http.StatusOK, ans)
		return
	}
	writeJSONCompressed(w, r, http.StatusOK, ans)
}

func (s *Server) readConversation(w http.ResponseWriter, r *http.Request, sess *term.Session, pane string, gen int64, rev int, older bool, look string) (*convoAnswer, bool) {
	perfStart := time.Now()
	perfOutcome := "ok"
	q := r.URL.Query()
	var lookSnap tmuxPaneLookSnap
	if s.exitedAgentsEnabled() && sess.CurrentPersistence() == store.PersistTmux && pane != "" && lookID.MatchString(look) {
		lookSnap = s.tmuxWatch.snapshotPaneForLook(sess, pane)
	}
	perfTrigger := convoReadTrigger(q.Get("src"))
	defer func() {
		s.perfObserve("convo.read", perfStart, perfOutcome, sess.HostID, perfTrigger)
		if s.perf != nil {
			s.perf.Count("convo.read.trigger", perfTrigger, sess.HostID)
		}
	}()
	if pane != "" && !validSessionPane(sess.CurrentPersistence(), pane) {
		perfOutcome = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "bad pane")
		return nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	if sess.CurrentPersistence() == persistACP {
		return s.readConversationAgyACP(w, r, sess, pane, gen, rev, older, look)
	}
	if sess.CurrentPersistence() != "herdr" && sess.CurrentPersistence() != "tmux" {
		perfOutcome = convoUnsupported
		return &convoAnswer{Reason: convoUnsupported, Entries: []convo.Entry{}}, true
	}
	// For explicit tmux pane reads, reject immediately if a fresh watcher
	// snapshot already knows the pane moved out; if we hold cached binding/log
	// state and the watcher snapshot is stale, verify pane ownership before
	// serving cached data. When a pending Codex or OpenCode card exists for this
	// pane, always run a live (non-cached) ownership check before serving it.
	key := convoStateKey(sess, pane)
	liveStrictPaneOK := false
	liveStrictPaneFailed := false
	if sess.CurrentPersistence() == "tmux" && pane != "" {
		_, _, _, cacheState := s.tmuxWatch.recentPane(sess, pane, tmuxRecentSnapTTL)
		hasCached := false
		if prev := s.convos.peek(key); prev != nil {
			prev.mu.Lock()
			hasCached = prev.bind != nil || prev.log != ""
			prev.mu.Unlock()
		}
		needCachedCheck := cacheState == tmuxCacheForbidden || (cacheState == tmuxCacheMiss && hasCached)
		hasPendingStrict := s.permHooks.hasPendingCodexForPane(s.permSessionCtx(sess, pane)) ||
			s.hasPendingOpenCodeForPane(sess, pane)
		if hasPendingStrict {
			if err := s.verifyTmuxPaneAccessLive(r.Context(), sess, pane); err != nil {
				if errors.Is(err, errPaneForbidden) {
					perfOutcome = "forbidden"
					writeError(w, http.StatusForbidden, "pane_not_in_session", "pane does not belong to this tmux session")
					return nil, false
				}
				if errors.Is(err, errPaneMissing) {
					perfOutcome = convoNoAgent
					writeJSON(w, http.StatusOK, convoAnswer{Reason: convoNoAgent, Entries: []convo.Entry{}})
					return nil, false
				}
				if needCachedCheck {
					s.recordCorraldHintSessionError(sess, HintOpStatus, err)
					s.logConvoReadWarn(sess, pane, "", "verify_pane", perfStart, err)
					if errors.Is(err, sshx.ErrBusy) {
						perfOutcome = "busy"
						writeSSHChannelsBusy(w)
					} else {
						perfOutcome = "host_error"
						writeError(w, http.StatusBadGateway, "host_error", "the host did not answer")
					}
					return nil, false
				}
				// Live check could not be confirmed: fail closed by hiding Codex/OpenCode
				// cards without returning 500 for the conversation read.
				liveStrictPaneFailed = true
			} else {
				liveStrictPaneOK = true
			}
		} else if needCachedCheck {
			if err := s.verifyTmuxPaneAccess(r.Context(), sess, pane); err != nil {
				if errors.Is(err, errPaneForbidden) {
					perfOutcome = "forbidden"
					writeError(w, http.StatusForbidden, "pane_not_in_session", "pane does not belong to this tmux session")
					return nil, false
				}
				if errors.Is(err, errPaneMissing) {
					perfOutcome = convoNoAgent
					return &convoAnswer{Reason: convoNoAgent, Entries: []convo.Entry{}}, true
				}
				s.recordCorraldHintSessionError(sess, HintOpStatus, err)
				s.logConvoReadWarn(sess, pane, "", "verify_pane", perfStart, err)
				if errors.Is(err, sshx.ErrBusy) {
					perfOutcome = "busy"
					writeSSHChannelsBusy(w)
				} else {
					perfOutcome = "host_error"
					writeError(w, http.StatusBadGateway, "host_error", "the host did not answer")
				}
				return nil, false
			}
		}
	}
	// (Read by an agents page in front, showing this agent: it is looked
	// at, not alerted about meanwhile. Only the owner reads it here. For tmux
	// panes, note look after ownership/locate succeeds so forbidden panes never
	// register a look.)
	if lookID.MatchString(look) && sess.CurrentPersistence() == "herdr" && pane != "" {
		s.looks.note(sess.ID, pane, look)
	}
	// One state per pane read (herdr's pane asked for; tmux's pane_id when
	// requested, or its active pane when omitted for backward compatibility):
	// a tab and another page reading other panes do not take turns rebuilding
	// a single one.
	// Legacy tmux reads (pane == "") may hold a cached bind for a pane that was
	// subsequently moved to another session; check before using cached state.
	if sess.CurrentPersistence() == "tmux" && pane == "" {
		var boundPane string
		if prev := s.convos.peek(key); prev != nil {
			prev.mu.Lock()
			if prev.bind != nil {
				boundPane = prev.bind.Pane
			}
			prev.mu.Unlock()
		}
		if boundPane != "" {
			if err := s.verifyTmuxPaneAccess(r.Context(), sess, boundPane); errors.Is(err, errPaneForbidden) || errors.Is(err, errPaneMissing) {
				s.revokeTmuxPaneState(sess, boundPane)
			}
		}
	}
	st := s.convos.get(key)
	defer st.done()
	var postUnlock []func()
	defer func() {
		for _, fn := range postUnlock {
			fn()
		}
	}()
	reqStart := time.Now()
	st.mu.Lock()
	stLocked := true
	defer func() {
		if stLocked {
			st.mu.Unlock()
		}
	}()
	if err := r.Context().Err(); err != nil {
		s.logConvoReadWarn(sess, pane, st.agent, "lock", reqStart, err)
		return nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	// (Any agent session not yet begun on its log is looked for again each
	// time: its first message begins the log, and what is sent next goes to
	// that session. High-frequency polling is coalesced by locateScan's 1s
	// shared-scan window unless relocAfter forces a newer scan.)
	fresh := st.bind != nil && (st.bind.Session == convoNoSession || st.reason == convoNoLog)
	// What the pane runs, checked again now and then: where a log is read
	// already, beside this request rather than before it (the scan of the
	// host's processes takes a while; what is read meanwhile is of the
	// process it was, and a change shows on the next request). Sending and
	// keys check it themselves, on the host, before they type.
	// (Not once one beside has failed: checks that keep failing would leave
	// what was found shown on and on, as if current. Before answering, a
	// failure is said.)
	due := st.located.IsZero() || s.locateNow().Sub(st.located) > st.locateTTL()
	// (A press found another process in the pane than this shows: checked
	// now, before answering, not in its own time beside.)
	// (Kept till a look succeeds: one that fails leaves it for the next
	// answer, not the old process's conversation shown again meanwhile.)
	reloc := st.relocAfter.Load()
	now := reloc != 0
	if now {
		st.scanAfter = time.Unix(0, reloc) // (a scan begun before the press saw what was there then)
	}
	paneChanged := (sess.CurrentPersistence() == "herdr" || (sess.CurrentPersistence() == "tmux" && pane != "")) && pane != st.pane
	if due && !now && !st.relocFailed.Load() && !fresh && st.bind != nil && st.reason == "" && !paneChanged {
		s.relocateLater(sess, key, st, pane)
		due = false
	}
	if fresh || due || now || paneChanged {
		err := s.locateConvo(ctx, sess, st, pane)
		st.relocFailed.Store(err != nil && !errors.Is(err, errPaneForbidden)) // (made before answering till one succeeds)
		if err == nil && now {
			st.relocAfter.CompareAndSwap(reloc, 0) // (not one marked since)
		}
		if err != nil {
			if errors.Is(err, errPaneForbidden) {
				perfOutcome = "forbidden"
				writeError(w, http.StatusForbidden, "pane_not_in_session", "pane does not belong to this tmux session")
				return nil, false
			}
			s.recordCorraldHintSessionError(sess, HintOpStatus, err)
			s.logConvoReadWarn(sess, pane, st.agent, "locate", reqStart, err)
			if errors.Is(err, sshx.ErrBusy) {
				perfOutcome = "busy"
				writeSSHChannelsBusy(w)
			} else {
				perfOutcome = "host_error"
				writeError(w, http.StatusBadGateway, "host_error", "the host did not answer")
			}
			return nil, false
		}
	}
	s.recordConvoHintBinding(sess, pane, st)
	if st.bind != nil && st.bind.Agent == "agy" {
		if sn := s.convos.getAgySessionName(sess, st.bind.Pane, st.bind.Session); sn != "" && st.bind.SessionName != sn {
			cp := *st.bind
			cp.SessionName = sn
			st.bind = &cp
		}
	}
	ans := convoAnswer{Gen: st.gen, Bind: cloneConvoBind(st.bind), Entries: []convo.Entry{}, DefaultChanged: defaultChangedOf(sess.ID)}
	if lookID.MatchString(look) && sess.CurrentPersistence() == "tmux" && pane != "" {
		s.looks.note(sess.ID, pane, look)
	}
	if st.reason != "" {
		perfOutcome = st.reason
		ans.Reason = st.reason
		// (A Claude Code with no log yet, a new conversation: what its file
		// says it does still, a dialog of its own open above all — a
		// message to it is refused then. herdr says busy or idle itself.)
		if st.reason == convoNoLog && st.bind != nil && st.agent == "claude" && !st.sub {
			now, sname, matched := s.convoFreshSessionInfo(ctx, sess, st.bind, false)
			if matched && (st.bind.Agent == "" || st.bind.Agent == "claude") && st.bind.SessionName != sname {
				cp := *st.bind
				cp.SessionName = sname
				st.bind = &cp
			}
			if sess.CurrentPersistence() != "tmux" {
				now = herdrProcStatus(now)
			}
			ans.AgentStatus = shellWord(now)
			if w, ok := strings.CutPrefix(now, "waiting:"); ok {
				ans.AgentStatus, ans.WaitingFor = "waiting", w
			}
		}
		if st.reason == convoNoLog && st.bind != nil && st.agent == "agy" && !st.sub {
			if s.agyWaits(ctx, sess, st) {
				ans.AgentStatus, ans.WaitingFor = "waiting", "permission prompt"
			} else if len(st.agyQueued) > 0 {
				ans.Queued = st.agyQueued
			}
		}
		if st.reason == convoNoLog && st.bind != nil && st.agent == "devin" && !st.sub {
			waits, notifyFn := s.devinWaits(ctx, sess, st)
			if notifyFn != nil {
				postUnlock = append(postUnlock, notifyFn)
			}
			if waits {
				ans.AgentStatus, ans.WaitingFor = "waiting", "permission prompt"
			}
		}
		if st.reason == convoNoLog && sess.CurrentPersistence() == "tmux" && st.bind != nil && st.agent == "codex" && !st.sub {
			if s.codexNoLogWaits(ctx, sess, st) {
				ans.AgentStatus, ans.WaitingFor = "waiting", "permission prompt"
			}
		}
		if st.reason == convoNoLog && st.bind != nil && !st.sub {
			if fm := s.convoFreshDefaultMeta(ctx, sess, st); fm != nil {
				ans.Meta = fm
				if ans.AgentStatus == "" && sess.CurrentPersistence() == "tmux" && fm.ModelSource == "screen" {
					ans.AgentStatus = "idle"
				}
			}
			if st.agent == "agy" && (ans.Meta == nil || ans.Meta.Mode == "") {
				if mode := s.agyScreenMode(ctx, sess, st); mode != "" {
					if ans.Meta == nil {
						ans.Meta = &convo.Meta{Mode: mode}
					} else {
						cp := *ans.Meta
						cp.Mode = mode
						ans.Meta = &cp
					}
				}
			}
		}
		s.attachConversationPermission(sess, pane, st, &ans)
		ans.Bind = cloneConvoBind(st.bind)
		return &ans, true
	}
	prevRev := 0
	if st.parser != nil {
		prevRev = st.parser.Rev()
	}
	var roundBeforeRead int64
	if sess.CurrentPersistence() == "herdr" && pane != "" {
		roundBeforeRead = s.paneRound(sess.ID, pane)
	}
	st.dvLastLiveCanceled = false
	readStage := "read"
	more, err := s.readConvoWithCtx(ctx, sess, st, older)
	if err == nil && older && gen == st.gen {
		readStage = "older"
		err = s.readOlderCtx(ctx, sess, st)
	}
	if err != nil {
		s.recordCorraldHintSessionError(sess, HintOpLog, err)
		perfOutcome = convoReadErrOutcome(err)
		s.logConvoReadWarn(sess, pane, st.agent, readStage, reqStart, err)
		writeFileError(w, err)
		return nil, false
	}
	if st.reason != "" { // (found reading: OpenCode's, with no python3)
		perfOutcome = st.reason
		ans.Reason = st.reason
		ans.Bind = cloneConvoBind(st.bind)
		return &ans, true
	}
	grew := st.parser != nil && st.parser.Rev() != prevRev
	if grew {
		s.recordConvoHintBinding(sess, pane, st)
	}
	s.agyMergeDBErrors(ctx, sess, st, grew)
	if sess.CurrentPersistence() == "tmux" && st.agent == "codex" && st.bind != nil && (st.status == "busy" || st.status == "") {
		if s.codexWaits(ctx, sess, st) {
			st.status = "waiting:permission prompt"
		} else if st.cxTitleFail {
			st.status = "" // (whether it waits not known: not said to work either)
		}
	}
	// Antigravity CLI: herdr may miss or drop "waiting" to "idle" while a tool
	// confirmation sits on screen, and agy keeps queued follow-up prompts (both
	// active while working and paused while idle/done) on screen rather than in
	// transcript_full.jsonl. Refresh in herdr mode always (~1ms, cached 2s),
	// and in tmux mode during working/unknown, recent sends (within 10s of
	// agyPressed), or while cached queued/waiting items need refreshing.
	if st.agent == "agy" && st.bind != nil && !st.sub {
		who := strings.Join([]string{st.bind.Pane, strconv.FormatInt(st.bind.PID, 10), strconv.FormatInt(st.bind.Start, 10), st.bind.Session}, "\x00")
		firstIdleInit := st.agyWaitAt.IsZero() || st.agyWaitFor != who
		var pressAt time.Time
		recentPress := false
		if pv, ok := s.agyPressedMap.Load(s.convoReplyKey(sess, st.bind.Pane)); ok {
			if pt, ok2 := pv.(time.Time); ok2 {
				pressAt = pt
				if time.Since(pt) < 10*time.Second {
					recentPress = true
				}
			}
		}
		curAgyStep := 0
		if ag, ok := st.parser.(*convo.Agy); ok {
			curAgyStep = ag.MaxStep()
		}
		incGrew := grew && prevRev > 0
		if st.agyIdleBoxFor != who || st.agyIdleBoxStep != curAgyStep || incGrew || (!pressAt.IsZero() && time.Since(pressAt) < 500*time.Millisecond) {
			st.agyIdleBox = false
			st.agyInterruptNotice = false
			st.agyIdleBoxStreak = 0
			st.agyIdleBoxFor = who
			st.agyIdleBoxStep = curAgyStep
		} else if recentPress {
			st.agyIdleBoxStreak = 0
		}
		needRefresh := sess.CurrentPersistence() == "herdr" ||
			firstIdleInit ||
			((st.status == "busy" || st.status == "") && (st.agyWait || len(st.agyQueued) > 0 || recentPress || st.grewAt.IsZero() || time.Since(st.grewAt) >= 1500*time.Millisecond)) ||
			(st.agyWait || len(st.agyQueued) > 0 || recentPress)
		if needRefresh {
			if s.agyWaits(ctx, sess, st) {
				st.status = "waiting:permission prompt"
			}
		}
		if grew && !st.grewAt.IsZero() && time.Since(st.grewAt) < 1500*time.Millisecond {
			st.agyIdleBox = false
			st.agyInterruptNotice = false
			st.agyIdleBoxStreak = 0
		} else if recentPress {
			st.agyIdleBoxStreak = 0
		}
		if st.status == "busy" && !strings.HasPrefix(st.status, "waiting:") && st.agyIdleBox && st.agyIdleBoxFor == who && !incGrew {
			if ag, ok := st.parser.(*convo.Agy); ok {
				if st.agyInterruptNotice {
					if (!recentPress || pressAt.IsZero() || time.Since(pressAt) >= 500*time.Millisecond) &&
						(prevRev > 0 || st.grewAt.IsZero() || time.Since(st.grewAt) >= 1500*time.Millisecond) {
						if ag.ReconcileScreenStopped(true, time.Now()) {
							st.status = ag.Status()
							st.agyDBWasBusy = false
							if sess.CurrentPersistence() == "herdr" && st.bind.Pane != "" {
								paneID := st.bind.Pane
								roundAt := roundBeforeRead
								ev := doneDecisionEvidence{
									LiveRead: true,
									Complete: true,
									Positive: true,
									Round:    roundAt,
									Source:   "agy_convo_read",
								}
								postUnlock = append(postUnlock, func() {
									s.mayMarkRoundInterrupted(sess.ID, paneID, roundAt, ev)
								})
							}
						}
					}
				} else if !recentPress && !st.grewAt.IsZero() && time.Since(st.grewAt) >= 4*time.Second && st.agyIdleBoxStreak >= 2 {
					if ag.ReconcileScreenStopped(false, time.Now()) {
						st.status = ag.Status()
						st.agyDBWasBusy = false
					}
				}
			}
		}
	}
	if st.agent == "devin" && st.bind != nil && !st.sub && (sess.CurrentPersistence() == "herdr" || ((st.status == "busy" || st.status == "" || st.dvWait) && (st.dvWait || st.grewAt.IsZero() || time.Since(st.grewAt) >= 1500*time.Millisecond))) {
		waits, notifyFn := s.devinWaits(ctx, sess, st)
		if notifyFn != nil {
			postUnlock = append(postUnlock, notifyFn)
		}
		if waits {
			st.status = "waiting:permission prompt"
		} else if st.dvIdle && st.status == "busy" {
			if d, ok := st.parser.(*convo.Devin); ok && (d.LastKind() == "r" || d.LastRejected() || d.LastCanceled()) {
				st.status = "idle"
			}
		}
		if st.dvLastLiveCanceled && sess.CurrentPersistence() == "herdr" && st.bind.Pane != "" {
			paneID := st.bind.Pane
			roundAt := roundBeforeRead
			ev := doneDecisionEvidence{
				LiveRead: true,
				Complete: true,
				Positive: true,
				Round:    roundAt,
				Source:   "devin_convo_read",
			}
			postUnlock = append(postUnlock, func() {
				s.mayMarkRoundInterrupted(sess.ID, paneID, roundAt, ev)
			})
		}
	}
	// OpenCode 2.5+ on plain tmux hosts writes running tool calls to session_part
	// as soon as they start (including permission-gated shell commands and question
	// prompts), with no herdr "blocked" state. Check the live pane screen via
	// ocIdleInput when an unfinished tool is open in a busy 2.x turn; 1.x (non-V2)
	// and 2.2.x (no open tool rows while waiting) stay unchanged.
	if sess.CurrentPersistence() == "tmux" && st.agent == "opencode" && st.bind != nil && !st.sub {
		if oc, ok := st.parser.(*convo.OpenCode); ok {
			if w := ocWaitStatus(oc, st.status, func() bool { return s.ocWaits(ctx, sess, st) }); w != "" {
				st.status = w
			}
		}
	}
	ans.Available, ans.Gen, ans.Rev, ans.Older, ans.More, ans.AgentStatus = true, st.gen, st.parser.Rev(), st.older, more, st.status
	if w, ok := strings.CutPrefix(st.status, "waiting:"); ok {
		ans.AgentStatus, ans.WaitingFor = "waiting", w
	}
	cmds, cliAgents := s.tmuxCmdsTell(sess, st)
	if len(cmds) > 0 {
		ans.BgCmds, ans.BgCmdList = len(cmds), cmds[:min(len(cmds), maxCmdsShown)]
		if len(cmds) > maxCmdsShown {
			ans.BgCmdTasks = bgCmdTaskIDs(cmds)
		}
	}
	if sess.CurrentPersistence() == "herdr" && pane != "" && !st.sub && st.bind != nil {
		if p := s.herdrSocks.cmdsOf(sess.ID); p != nil {
			cliAgents = p.cliAgentsOf(pane, st.bind.Session)
		}
	}
	s.codexRunningOnHost(sess, st) // (before its entries are taken: steps it ends are among them)
	s.agyRunningOnHost(sess, st)
	if !st.sub && st.bind != nil {
		fk := modelFrontKey(sess.ID, st.bind.Pane, st.bind.PID, st.bind.Start, st.bind.Session)
		switch st.agent {
		case "agy":
			noteAgyModelFront(fk, time.Now())
		case "codex":
			noteCodexModelFront(fk, codexModelFront{hostID: sess.HostID, via: st.bind.Via, auth: st.bind.Auth, at: time.Now()})
		}
	}
	ans.AgentStatus = shellWord(ans.AgentStatus)
	ans.OlderCut = st.older && (st.parser.Trimmed() || st.from < 0)
	if st.agent == "pi" && st.parser.Trimmed() {
		ans.Older, ans.OlderCut = true, true
	}
	activeRewind := s.syncClaudeRewind(sess, st)
	ans.Gen = st.gen
	if gen != st.gen {
		ans.Reset = true
		rev = 0
	}
	ans.Entries = overlayRewindEntries(st, activeRewind, st.parser.Since(rev))
	st.takeEarlierTitle()
	ans.Title, ans.Tasks = st.parser.Title(), st.parser.Tasks()
	if m := st.meta(); m != (convo.Meta{}) {
		ans.Meta = &m
		if st.agent == "codex" && m.Quota != nil {
			s.recordCodexQuotaSnapshot(sess, m.Quota)
		}
	}
	if len(ans.Entries) == 0 && !st.older && st.bind != nil && !st.sub && (ans.Meta == nil || ans.Meta.Model == "") {
		if fm := s.convoFreshDefaultMeta(ctx, sess, st); fm != nil {
			if ans.Meta == nil {
				cp := *fm
				ans.Meta = &cp
			} else {
				cp := *ans.Meta
				if cp.Model == "" {
					cp.Model = fm.Model
					cp.ModelSource = fm.ModelSource
				}
				if cp.Effort == "" {
					cp.Effort = fm.Effort
				}
				if cp.Mode == "" {
					cp.Mode = fm.Mode
				}
				ans.Meta = &cp
			}
		}
	}
	if st.agent == "opencode" && ans.Meta != nil && ans.Meta.Model != "" && ans.Meta.ModelName == "" {
		if dn := s.ocModelDisplayName(ctx, sess.HostID, ans.Meta.Model); dn != "" {
			cp := *ans.Meta
			cp.ModelName = dn
			ans.Meta = &cp
		}
	}
	if st.agent == "agy" && st.bind != nil && !st.sub && (ans.Meta == nil || ans.Meta.Mode == "") {
		if mode := s.agyScreenMode(ctx, sess, st); mode != "" {
			if ans.Meta == nil {
				ans.Meta = &convo.Meta{Mode: mode}
			} else {
				cp := *ans.Meta
				cp.Mode = mode
				ans.Meta = &cp
			}
		}
	}
	ans.Queued = st.parser.Queued()
	if st.agent == "agy" && len(ans.Queued) == 0 && len(st.agyQueued) > 0 && !strings.HasPrefix(st.status, "waiting:") {
		ans.Queued = st.agyQueued
	}
	var keptCLIs []bgAgent
	ans.Running, keptCLIs = reconcileRunningWithCLIs(st.parser.Running(), cliAgents)
	var nativeSubs []bgAgent
	if sess.CurrentPersistence() == "tmux" && !st.sub && st.bind != nil && (st.agent == "agy" || st.agent == "claude") {
		if p := s.tmuxCmdsOf(sess); p != nil {
			skipNative := make(map[string]bool, len(ans.Running)+len(keptCLIs))
			for _, r := range ans.Running {
				if r.Kind == "agent" && r.ID != "" {
					skipNative[strings.ToLower(r.ID)] = true
				}
			}
			for _, a := range keptCLIs {
				if a.ID != "" {
					skipNative[strings.ToLower(a.ID)] = true
				}
			}
			if ag, ok := st.parser.(*convo.Agy); ok {
				for _, as := range ag.Subagents() {
					if !as.Alive && as.ID != "" {
						skipNative[strings.ToLower(as.ID)] = true
					}
				}
			}
			for _, ns := range p.nativeSubsOf(st.bind.Pane, st.bind.Session) {
				lowID := strings.ToLower(strings.TrimSpace(ns.ID))
				if lowID == "" || skipNative[lowID] {
					continue
				}
				skipNative[lowID] = true
				nativeSubs = append(nativeSubs, ns)
			}
		}
	}
	if merged := mergeTmuxBgAgentList(nativeSubs, keptCLIs); len(merged) > 0 {
		ans.BgAgentList = merged
	}
	if st.agent == "agy" && !st.sub {
		hasActiveSubagents := false
		if ag, ok := st.parser.(*convo.Agy); ok && len(ag.Subagents()) > 0 {
			hasActiveSubagents = true
		}
		if !hasActiveSubagents {
			for _, r := range ans.Running {
				if r.Kind == "agent" {
					hasActiveSubagents = true
					break
				}
			}
		}
		if !hasActiveSubagents && len(ans.BgAgentList) > 0 {
			hasActiveSubagents = true
		}
		ans.WaitingSubagents = s.agyWaitingSubagents(ctx, sess, st, hasActiveSubagents)
	}
	if ended := convo.EndedCmds(st.parser); len(ended) > 0 {
		liveIDs := make(map[string]bool, len(ans.Running)+len(keptCLIs))
		for _, r := range ans.Running {
			liveIDs[r.ID] = true
			if r.Task != "" {
				liveIDs[r.Task] = true
			}
		}
		for _, cli := range keptCLIs {
			if cli.Task != "" {
				liveIDs[cli.Task] = true
			}
		}
		for _, ec := range ended {
			if !liveIDs[ec.ID] {
				ans.EndedCmds = append(ans.EndedCmds, ec)
			}
		}
	}
	if sess.CurrentPersistence() == "herdr" && pane != "" && !st.sub {
		sig := runningSigOf(ans.Running)
		if sig != st.runningSig {
			st.runningSig = sig
			if cmds := s.herdrSocks.cmdsOf(sess.ID); cmds != nil {
				cmds.nudge()
			}
		}
	}
	if !st.grewAt.IsZero() {
		ans.QuietMs = max(0, time.Since(st.grewAt).Milliseconds())
	}
	if sess.CurrentPersistence() == "tmux" && pane != "" && !st.sub {
		if st.bind != nil && ans.AgentStatus != "" {
			pid, start, aStatus, aWait := st.bind.PID, st.bind.Start, ans.AgentStatus, ans.WaitingFor
			postUnlock = append(postUnlock, func() {
				s.tmuxWatch.noteConvoStatus(sess, pane, pid, start, aStatus, aWait)
			})
		}
		if lookID.MatchString(look) && st.reason == "" {
			if s.exitedAgentsEnabled() {
				snap := lookSnap
				postUnlock = append(postUnlock, func() {
					s.tmuxWatch.markSeenForConvoLook(sess, pane, snap)
				})
			} else {
				postUnlock = append(postUnlock, func() {
					s.tmuxWatch.markSeen(sess, pane)
				})
			}
		}
	}
	ans.Peers = s.resolveConvoPeers(sess, st)
	s.attachConversationPermission(sess, pane, st, &ans)
	ocBoundSID := strings.TrimSpace(st.sid)
	if ocBoundSID == "" && st.bind != nil {
		ocBoundSID = strings.TrimSpace(st.bind.Session)
	}
	ans.Bind = cloneConvoBind(st.bind)
	if ans.Available && !ans.More && !st.sub && st.reason == "" && st.bind != nil && st.parser != nil && ans.AgentStatus != "busy" {
		bindPane := firstNonEmptyStr(st.bind.Pane, pane)
		bindSess := firstNonEmptyStr(st.bind.Session, ocBoundSID)
		bindCwd := st.bind.cwd
		bindTitle := firstNonEmptyStr(st.bind.SessionName)
		if bindTitle == "" {
			bindTitle = strings.TrimSpace(ans.Title)
		} else if cleaned, bare := convo.CleanTerminalAgentTitle(st.agent, bindTitle); bare || cleaned == "" {
			bindTitle = strings.TrimSpace(ans.Title)
		}
		var snapAtMs int64
		if s.store != nil {
			snapAtMs = s.store.Now().UnixMilli()
		} else {
			snapAtMs = time.Now().UnixMilli()
		}
		var latestText, latestReplyTime string
		if ans.AgentStatus == "idle" && len(ans.Running) == 0 && !hasTrailingUserEntry(ans.Entries) {
			if rep, ok := convo.LastAssistantReply(st.parser); ok {
				latestText = rep.Text
				latestReplyTime = rep.Time
			}
		}
		if bindPane != "" && (bindTitle != "" || latestText != "" || bindSess != "") {
			postUnlock = append(postUnlock, func() {
				s.enrichInboxDeliveryFromConvo(sess, bindPane, bindSess, bindCwd, bindTitle, latestText, snapAtMs, latestReplyTime)
			})
		}
	}
	st.mu.Unlock()
	stLocked = false
	if hasOpenCodePermissionRequests(ans.PermissionRequests) {
		if liveStrictPaneFailed {
			stripOpenCodePermissionRequests(&ans)
		} else if err := s.verifyOpenCodeSessionLive(r.Context(), sess, pane, ocBoundSID); err != nil {
			if errors.Is(err, errPaneForbidden) {
				perfOutcome = "forbidden"
				writeError(w, http.StatusForbidden, "pane_not_in_session", "pane does not belong to this tmux session")
				return nil, false
			}
			if errors.Is(err, errPaneMissing) {
				perfOutcome = convoNoAgent
				return &convoAnswer{Reason: convoNoAgent, Entries: []convo.Entry{}}, true
			}
			stripOpenCodePermissionRequests(&ans)
		} else if sess.CurrentPersistence() == "tmux" {
			liveStrictPaneOK = true
		}
	}
	if sess.CurrentPersistence() == "tmux" && pane != "" && hasStrictPanePermissionRequests(ans.PermissionRequests) {
		if liveStrictPaneFailed {
			stripStrictPanePermissionRequests(&ans)
		} else if !liveStrictPaneOK {
			if err := s.verifyTmuxPaneAccessLive(r.Context(), sess, pane); err != nil {
				if errors.Is(err, errPaneForbidden) {
					perfOutcome = "forbidden"
					writeError(w, http.StatusForbidden, "pane_not_in_session", "pane does not belong to this tmux session")
					return nil, false
				}
				if errors.Is(err, errPaneMissing) {
					perfOutcome = convoNoAgent
					return &convoAnswer{Reason: convoNoAgent, Entries: []convo.Entry{}}, true
				}
				stripStrictPanePermissionRequests(&ans)
			}
		}
	}
	return &ans, true
}

// mergeTmuxBgAgentList merges native subagents ahead of CLI subagents while
// capping native subagents to maxSubsShown (8) and CLI subagents to
// maxCmdsShown (8) independently so 8 CLI subagents never starve native
// subagents (matching herdr_bgagents.go / herdr_bgcmd.go parity).
func mergeTmuxBgAgentList(nativeSubs, keptCLIs []bgAgent) []bgAgent {
	if len(nativeSubs) == 0 && len(keptCLIs) == 0 {
		return nil
	}
	nativeShown := nativeSubs
	if len(nativeShown) > maxSubsShown {
		nativeShown = nativeShown[:maxSubsShown]
	}
	cliShown := keptCLIs
	if len(cliShown) > maxCmdsShown {
		cliShown = cliShown[:maxCmdsShown]
	}
	merged := make([]bgAgent, 0, len(nativeShown)+len(cliShown))
	merged = append(merged, nativeShown...)
	merged = append(merged, cliShown...)
	return merged
}

// safeConvoErrKind maps a conversation read/locate failure to a stable,
// content-free diagnostic category suitable for WARN logs (never echoing
// arbitrary error messages or session content).
func safeConvoErrKind(err error) string {
	if err == nil {
		return ""
	}
	var dbErr *devinDBError
	var exitErr *sshx.ExitError
	switch {
	case errors.Is(err, sshx.ErrBusy):
		return "ssh_channels_busy"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, errFileTimeout):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, errSFTPUnavailable):
		return "sftp_unavailable"
	case errors.Is(err, fs.ErrNotExist):
		return "not_found"
	case errors.Is(err, fs.ErrPermission):
		return "permission_denied"
	case errors.As(err, &dbErr):
		return "devin_db:" + dbErr.code
	case errors.As(err, &exitErr):
		return fmt.Sprintf("exit_status:%d", exitErr.Status)
	default:
		return fmt.Sprintf("%T", err)
	}
}

func (s *Server) logConvoReadWarn(sess *term.Session, pane, agent, stage string, started time.Time, err error) {
	if s == nil || s.log == nil || err == nil {
		return
	}
	var sessID string
	var hostID int64
	if sess != nil {
		sessID = sess.ID
		hostID = sess.HostID
	}
	s.log.Warn("conversation read failed",
		"session_id", sessID,
		"host_id", hostID,
		"pane", pane,
		"agent", agent,
		"stage", stage,
		"elapsed_ms", max(0, time.Since(started).Milliseconds()),
		"err_kind", safeConvoErrKind(err),
	)
}

// convoScans: the scans of a host's processes (the locate script) that
// reading conversations asks for, shared by the panes of one connection for
// a few seconds (each the same scan of the whole host), and one under way
// shared by all who ask meanwhile. By connection and the command whole (its
// mode and tmux session in it). Keys are not pressed by one: sending
// scans again, on its own.
type convoScanGenKey struct {
	ownerID int64
	hostID  int64
	hostCfg string
	sessID  string
}

func convoScanHostGenKey(sess *term.Session) convoScanGenKey {
	if sess == nil {
		return convoScanGenKey{}
	}
	if sess.OwnerID != 0 && sess.HostID != 0 {
		return convoScanGenKey{ownerID: sess.OwnerID, hostID: sess.HostID}
	}
	if sess.OwnerID != 0 || sess.HostID != 0 || sess.HostConfig != "" {
		return convoScanGenKey{ownerID: sess.OwnerID, hostID: sess.HostID, hostCfg: sess.HostConfig}
	}
	return convoScanGenKey{sessID: sess.ID}
}

type convoScans struct {
	mu           sync.Mutex
	m            map[string]*convoScan
	last         map[string]*convoScan // latest successful scan per key, kept convoScanKept (read during a rescan cooldown)
	gen          map[convoScanGenKey]uint64
	invalidPanes map[string]map[string]bool // sessID -> panes already invalidated until seen live again
	now          func() time.Time           // optional clock override for tests
}

func (c *convoScans) currentGen(sess *term.Session) uint64 {
	if c == nil || sess == nil {
		return 0
	}
	gk := convoScanHostGenKey(sess)
	c.mu.Lock()
	g := c.gen[gk]
	c.mu.Unlock()
	return g
}

// invalidate advances the host generation once per missing/moved (session, pane).
func (c *convoScans) invalidate(sess *term.Session, pane string) bool {
	if c == nil || sess == nil {
		return false
	}
	gk := convoScanHostGenKey(sess)
	c.mu.Lock()
	defer c.mu.Unlock()
	if pane != "" {
		if c.invalidPanes[sess.ID][pane] {
			return false
		}
		if c.invalidPanes == nil || (len(c.invalidPanes) >= 256 && c.invalidPanes[sess.ID] == nil) {
			c.invalidPanes = map[string]map[string]bool{}
		}
		if len(c.invalidPanes[sess.ID]) == 0 || len(c.invalidPanes[sess.ID]) >= 64 {
			c.invalidPanes[sess.ID] = map[string]bool{}
		}
		c.invalidPanes[sess.ID][pane] = true
	}
	if c.gen == nil {
		c.gen = map[convoScanGenKey]uint64{}
	}
	c.gen[gk]++
	curGen := c.gen[gk]
	for k, e := range c.m {
		if e.genKey != gk || e.gen == curGen {
			continue
		}
		select {
		case <-e.done:
			delete(c.m, k)
		default:
		}
	}
	for k, e := range c.last {
		if e.genKey == gk && e.gen != curGen {
			delete(c.last, k)
		}
	}
	return true
}

func (c *convoScans) clearInvalidPane(sess *term.Session, scanGen uint64, pane string) {
	if c != nil && sess != nil {
		c.mu.Lock()
		if pane == "" {
			delete(c.invalidPanes, sess.ID)
		} else if c.gen[convoScanHostGenKey(sess)] == scanGen {
			delete(c.invalidPanes[sess.ID], pane)
		}
		c.mu.Unlock()
	}
}

type convoScan struct {
	done   chan struct{} // closed once made
	out    []byte
	err    error
	at     time.Time // when it was made
	began  time.Time // when it began: what it found is of then or after
	genKey convoScanGenKey
	gen    uint64
}

// convoScanShared: how long a scan stands for the other panes.
const convoScanShared = 5 * time.Second

// convoScanKept: how long the latest successful scan of a key stays readable
// by lastSince. Longer than the forced-rescan cooldown, so a pane waiting out
// the cooldown can still read the scan that started it.
const convoScanKept = 30 * time.Second

// convoScanKey: the cache key of cmd on sess (herdr full scans and tmux_all
// host scans are shared per host).
func convoScanKey(sess *term.Session, cmd string) (key, sessKey string) {
	sessKey = sess.ID + "\x00" + cmd
	key = sessKey
	shareHost := (sess.CurrentPersistence() == "herdr" && cmd == convoLocateCommand("herdr", "", "")) ||
		(sess.CurrentPersistence() == "tmux" && strings.Contains(cmd, " corral 'tmux_all' "))
	if shareHost {
		if hk := convoClaimHostKey(sess); hk != "" {
			key = "host:" + hk + "\x00" + cmd
		}
	}
	return key, sessKey
}

// seed inserts a completed scan output (e.g. from tmuxHostWatcher) into the
// shared host scan cache so concurrent/subsequent locateConvo calls reuse the
// same /proc snapshot without re-scanning the host.
func (c *convoScans) seed(sess *term.Session, cmd string, out []byte, at, began time.Time, scanGen uint64) {
	if c == nil || sess == nil || len(out) == 0 {
		return
	}
	key, _ := convoScanKey(sess, cmd)
	gk := convoScanHostGenKey(sess)
	cp := append([]byte(nil), out...)
	done := make(chan struct{})
	close(done)
	e := &convoScan{done: done, out: cp, at: at, began: began, genKey: gk, gen: scanGen}
	c.mu.Lock()
	if c.gen[gk] != scanGen {
		c.mu.Unlock()
		return
	}
	if c.m == nil {
		c.m = map[string]*convoScan{}
	}
	if c.last == nil {
		c.last = map[string]*convoScan{}
	}
	if prev := c.m[key]; prev == nil {
		c.m[key] = e
	} else {
		select {
		case <-prev.done:
			if prev.gen != scanGen || !prev.began.After(began) {
				c.m[key] = e
			}
		default:
		}
	}
	if prev := c.last[key]; prev == nil || prev.gen != scanGen || !prev.began.After(began) {
		c.last[key] = e
	}
	c.mu.Unlock()
}

// lastSince gives the latest successful scan of cmd on sess's host begun
// after after, if one finished within convoScanKept. It never starts a scan.
func (c *convoScans) lastSince(sess *term.Session, cmd string, after time.Time) ([]byte, time.Time, time.Time, bool) {
	key, _ := convoScanKey(sess, cmd)
	gk := convoScanHostGenKey(sess)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.now != nil {
		now = c.now()
	}
	e := c.last[key]
	if e == nil || e.gen != c.gen[gk] || now.Sub(e.at) > convoScanKept || !e.began.After(after) {
		return nil, time.Time{}, time.Time{}, false
	}
	return e.out, e.at, e.began, true
}

// errScanRateLimited is returned by convoScans.runWithGate when no reusable
// scan is available and the caller's rate-limit gate declines starting one.
var errScanRateLimited = errors.New("conversation scan rate-limited")

// errScanInvalidated is returned if an in-flight scan is invalidated again on
// the single redo attempt.
var errScanInvalidated = errors.New("conversation scan invalidated")

// runWithGate gives the output of the scan cmd on sess's host, when it was made
// and when it began: one made within convoScanShared, or the one under
// way, else a new one (not bound to the asking request: others may be
// waiting on it).
func (c *convoScans) runWithGate(ctx context.Context, sess *term.Session, cmd string, after time.Time, tryAlt func(context.Context) ([]byte, bool), canStart func() bool) ([]byte, time.Time, time.Time, bool, bool, error) {
	key, sessKey := convoScanKey(sess, cmd)
	gk := convoScanHostGenKey(sess)
	for attempt := 0; attempt < 2; attempt++ {
		c.mu.Lock()
		nowFn := c.now
		now := time.Now()
		if nowFn != nil {
			now = nowFn()
		}
		if c.m == nil {
			c.m = map[string]*convoScan{}
		}
		if c.last == nil {
			c.last = map[string]*convoScan{}
		}
		for k, e := range c.last {
			if now.Sub(e.at) > convoScanKept {
				delete(c.last, k)
			}
		}
		for k, e := range c.m {
			select {
			case <-e.done:
				if now.Sub(e.at) > convoScanShared {
					delete(c.m, k)
				}
			default:
			}
		}
		curGen := c.gen[gk]
		e, ok := c.m[key]
		if !ok && key != sessKey {
			e, ok = c.m[sessKey]
		}
		wasInFlight := false
		if ok {
			if e.gen != curGen {
				ok = false
			} else {
				select {
				case <-e.done:
					if e.err != nil {
						ok = false // (failed: made again)
					}
				default:
					wasInFlight = true
				}
				if !e.began.After(after) {
					ok = false // (begun before what it must tell of: made again)
				}
			}
		}
		shared := ok
		if !ok {
			if canStart != nil && !canStart() {
				c.mu.Unlock()
				return nil, time.Time{}, time.Time{}, false, false, errScanRateLimited
			}
			// (Made beside: the one who asked first, gone, does not wait on it
			// either; it is there for the next.)
			began := now
			if !after.IsZero() && !began.After(after) {
				began = after.Add(time.Nanosecond)
			}
			e = &convoScan{done: make(chan struct{}), began: began, genKey: gk, gen: curGen}
			c.m[key] = e
			if key != sessKey {
				delete(c.m, sessKey)
			}
			go func(e *convoScan) {
				sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
				defer cancel()
				if tryAlt != nil {
					if out, ok := tryAlt(sctx); ok {
						e.out, e.err = out, nil
					} else {
						e.out, e.err = sshx.Output(sctx, sess.Client(), cmd, convoLocateMax)
					}
				} else {
					e.out, e.err = sshx.Output(sctx, sess.Client(), cmd, convoLocateMax)
				}
				if nowFn != nil {
					e.at = nowFn()
				} else {
					e.at = time.Now()
				}
				c.mu.Lock()
				if e.err == nil && c.gen[gk] == e.gen {
					if prev := c.last[key]; prev == nil || prev.gen != e.gen || e.began.After(prev.began) {
						c.last[key] = e
					}
				} else if c.m[key] == e {
					delete(c.m, key)
				}
				c.mu.Unlock()
				close(e.done)
			}(e)
		}
		c.mu.Unlock()
		select {
		case <-e.done:
			if e.err == nil {
				c.mu.Lock()
				stale := c.gen[gk] != e.gen
				c.mu.Unlock()
				if stale {
					if attempt == 0 {
						continue
					}
					return nil, time.Time{}, time.Time{}, shared, wasInFlight, errScanInvalidated
				}
			}
			return e.out, e.at, e.began, shared, wasInFlight, e.err
		case <-ctx.Done():
			return nil, time.Time{}, time.Time{}, shared, wasInFlight, ctx.Err()
		}
	}
	return nil, time.Time{}, time.Time{}, false, false, errScanInvalidated
}

// relocateLater checks again what the pane runs (locateConvo), beside the
// request that found it due: one at a time, with the state held (taken
// again by key: one let go meanwhile is not checked).
func (s *Server) relocateLater(sess *term.Session, key string, st *convoState, pane string) {
	if !st.relocating.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer st.relocating.Store(false)
		held := s.convos.get(key)
		defer held.done()
		if held != st {
			return
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		paneChanged := (sess.CurrentPersistence() == "herdr" || (sess.CurrentPersistence() == "tmux" && pane != "")) && pane != st.pane
		if (!st.located.IsZero() && s.locateNow().Sub(st.located) <= st.locateTTL()) || paneChanged {
			return // (checked meanwhile)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		// (Failed: what was found stands, and the next check is made before answering.)
		// (A weak binding is checked by the scan: what the screen shows.)
		err := s.locateConvoBy(ctx, sess, st, pane, st.weak)
		st.relocFailed.Store(err != nil)
		if err != nil {
			s.recordCorraldHintSessionError(sess, HintOpStatus, err)
		} else {
			s.recordConvoHintBinding(sess, pane, st)
		}
	}()
}

// locateConvo finds the log of the Claude Code session in the pane; a
// different one from before starts a new generation.
func (s *Server) locateConvo(ctx context.Context, sess *term.Session, st *convoState, pane string) error {
	return s.locateConvoBy(ctx, sess, st, pane, false)
}

// locateConvoBy: locateConvo; scan, by the scan alone (a weak binding
// checked: where the scan finds the same process at no conversation it can
// tell, what was shown stays shown, weak as before).
func (s *Server) locateConvoBy(ctx context.Context, sess *term.Session, st *convoState, pane string, scan bool) error {
	if scan {
		var keep *convoBind
		if st.weak && st.reason == "" {
			keep = st.bind
		}
		return s.locateScan(ctx, sess, st, pane, false, keep)
	}
	return s.locateScan(ctx, sess, st, pane, true, nil)
}

// locateScan: locateConvo's own; fast, the short look first, where it may
// tell. keep: a weak binding checked (see locateConvoBy), or nil.
func (s *Server) locateScan(ctx context.Context, sess *term.Session, st *convoState, pane string, fast bool, keep *convoBind) error {
	// (looked: when the scan read began, shared or not: what it found is of
	// then or after, and a look begun later says more.)
	// (A Codex with no log yet, looked for again each time: a scan begun
	// within the last second, not one shared from further back — its first
	// message begins its log, and what is sent next must be of that
	// session. Looks at once, of other windows too, share the one.)
	// (A herdr pane's Codex, told by the host in a short look: no scan. Not
	// where a press found another process since: that is told by a scan
	// begun after it.)
	tFast := time.Now()
	if fast && sess.CurrentPersistence() == "herdr" && pane != "" && st.scanAfter.IsZero() && s.locateCodexFast(ctx, sess, st, pane) {
		st.locatingSince, st.locatingMissBegan = time.Time{}, time.Time{}
		s.perfObserve("locate.fast", tFast, "codex_fast", sess.HostID, "")
		return nil
	}
	now := s.locateNow()
	if (sess.CurrentPersistence() == "herdr" || (sess.CurrentPersistence() == "tmux" && pane != "")) && pane != st.pane {
		st.locatingSince, st.locatingMissBegan = time.Time{}, time.Time{}
	}
	var after time.Time
	if st.bind != nil && (st.bind.Session == convoNoSession || st.reason == convoNoLog) {
		after = now.Add(-time.Second)
	}
	hasScanAfter := !st.scanAfter.IsZero()
	if st.scanAfter.After(after) {
		after = st.scanAfter // (review494: begun after the press that found another process, however recent one before is)
	}
	st.scanAfter = time.Time{}
	// (A herdr pane: query pane.process_info first so we only inspect this
	// pane's foreground PIDs under /proc instead of scanning every agent on
	// the host. OpenCode needs its serve process and sibling OpenCodes so it
	// uses the OpenCode-only scan; any error, miss, or ambiguous result falls
	// back to the full scan with identical behavior.)
	socket := s.herdrSocks.get(sess.ID)
	hp, hasHP := s.herdrSocks.paneOf(sess.ID, pane)
	claudeStartupConfirm := hasHP && hp.AgentStatus == herdr.StatusBlocked && s.herdrSocks.waitKindsOf(sess.ID).isStartupConfirm(pane)
	hostKey := convoClaimHostKey(sess)
	locatingRetry := !hasScanAfter && sess.CurrentPersistence() == "herdr" && pane != "" && pane == st.pane && st.reason == convoLocating && herdrClaudeActive(hp, hasHP) && !claudeStartupConfirm
	var out []byte
	var at, looked time.Time
	var err error
	var l convoLocated
	var pi *herdr.PaneProcessInfoResult
	piFetched := false
	scanMode := "full"
	fullInFlight := false
	fastHit := false
	ocOnly := false
	cooldownShared := false
	// While this pane is already in locating and the host is within its 10s
	// forced-rescan cooldown, do not start a new scan. Still check the host's
	// shared full-scan cache read-only (or wait on an in-flight scan) so a
	// newer scan triggered by another pane can bind this pane immediately.
	if locatingRetry && s.forceRescans.limited(hostKey) {
		minAfter := after
		if st.locatingMissBegan.After(minAfter) {
			minAfter = st.locatingMissBegan
		}
		tScan := time.Now()
		fullCmd := convoLocateCommand(sess.CurrentPersistence(), sess.CurrentTmuxSession(), "")
		out, at, looked, _, fullInFlight, err = s.convoScans.runWithGate(ctx, sess, fullCmd, minAfter, nil, func() bool { return false })
		if errors.Is(err, errScanRateLimited) {
			// (The shared entry may be pruned after convoScanShared while the
			// cooldown lasts longer: read the host's latest successful scan.)
			if lo, la, lb, ok := s.convoScans.lastSince(sess, fullCmd, minAfter); ok {
				out, at, looked, err = lo, la, lb, nil
			}
		}
		if fullInFlight {
			now = s.locateNow()
		}
		if err != nil {
			if ctx.Err() != nil {
				s.perfLocate(locateOp("locate.full", true), tScan, err, 0, sess.HostID)
				return err
			}
			if !errors.Is(err, errScanRateLimited) {
				s.perfLocate(locateOp("locate.full", true), tScan, err, 0, sess.HostID)
			}
			st.located = now
			if !st.locatingSince.IsZero() && now.Sub(st.locatingSince) >= convoLocatingMaxDuration {
				st.adopt("", "", "", convoNotFound)
			}
			return nil
		}
		l = parseConvoLocate(string(out))
		s.perfLocate(locateOp("locate.full", true), tScan, nil, len(l.procs), sess.HostID)
		scanMode = "shared"
		if !l.noProc {
			s.convoClaimed.seeAliveOn(hostKey, l, aliveCodex(l), l.now())
		}
		cooldownShared = true
	}
	if !cooldownShared && fast && sess.CurrentPersistence() == "herdr" && pane != "" && socket != "" {
		pi = s.herdrPaneProcessInfo(ctx, sess, socket, pane)
		piFetched = true
		plan := planHerdrFastLocate(pi, pane, hp, hasHP)
		switch plan.mode {
		case herdrFastPIDs:
			// On any execution error (e.g. ErrBusy while a cached full scan is
			// available) or rejected result, fall through to the original path.
			tPid := time.Now()
			if fout, fat, flooked, fshared, ferr := s.runConvoScan(ctx, sess, proto.AgentLocateParams{Mode: "herdr", ShellPID: plan.shellPID, PIDs: plan.pids}, convoLocatePidsCommand(plan.shellPID, plan.pids), after); ferr == nil {
				fl := parseConvoLocate(string(fout))
				outcome := "pids_miss"
				if _, ok := fastLocateAccept(fl, pane, socket, s.herdrWantSID(sess, pane)); ok {
					out, at, looked, l, fastHit = fout, fat, flooked, fl, true
					scanMode = "fast"
					if fshared {
						scanMode = "shared"
					}
					outcome = "pids_hit"
				}
				s.perfLocateOutcome(locateOp("locate.fast", fshared), tPid, outcome, len(fl.procs), true, sess.HostID)
			} else {
				s.perfLocate(locateOp("locate.fast", fshared), tPid, ferr, 0, sess.HostID)
			}
			if !fastHit && hasHP && isOpenCodeAgent(hp.Agent) {
				ocOnly = true
			}
		case herdrFastOpenCode:
			ocOnly = true
		}
	} else if !cooldownShared && hasHP && sess.CurrentPersistence() == "herdr" && pane != "" && socket != "" && isOpenCodeAgent(hp.Agent) {
		ocOnly = true
	}
	locateGen := s.convoScans.currentGen(sess)
	if !cooldownShared && !fastHit && sess.CurrentPersistence() == "tmux" && pane != "" && !hasScanAfter && after.IsZero() {
		if rp, rl, rat, state := s.tmuxWatch.recentPane(sess, pane, tmuxRecentSnapTTL); state == tmuxCacheForbidden {
			oldLog := revokeConvoStateLocked(st)
			s.revokeDerivedPaneCaches(sess, convoStateKey(sess, pane), pane, oldLog)
			return errPaneForbidden
		} else if state == tmuxCacheHit {
			l = rl
			l.tmuxPID = rp.ServerPID
			l.paneTTY = rp.PaneTTY
			l.paneTitle = rp.PaneTitle
			l.tmuxActive = rp.PaneID
			l.tmuxTTY = rp.PaneTTY
			l.tmuxTitle = rp.PaneTitle
			at, looked = rat, rat
			fastHit = true
			scanMode = "tmux_watch"
		}
	}
	if cooldownShared {
		// Already parsed shared full scan above.
	} else if fastHit {
		if !l.noProc && s.convoClaimed.needsAliveRefresh(hostKey, time.Now(), convoLocateTTL) {
			s.refreshCodexClaims(sess)
		}
	} else {
		var shared bool
		tmuxName := sess.CurrentTmuxSession()
		tmuxPaneArg := ""
		boundID := sess.CurrentTmuxSessionID()
		boundSrv, boundSock := sess.CurrentTmuxServerIdentity()
		if boundSock == "" || !isValidTmuxSocket(boundSock) {
			boundSock = tmuxSocketOf(sess)
		}
		if sess.CurrentPersistence() == "tmux" && pane != "" {
			tmuxPaneArg = pane
		}
		fullParams := proto.AgentLocateParams{Mode: sess.CurrentPersistence(), TmuxName: tmuxName, TmuxPane: tmuxPaneArg, TmuxSessionID: boundID, TmuxServerPID: boundSrv, TmuxSocket: boundSock}
		params := fullParams
		fullCmd := convoLocateCommand(sess.CurrentPersistence(), tmuxName, "")
		if sess.CurrentPersistence() == "tmux" && (boundID != "" || boundSrv != "" || boundSock != "") {
			fullCmd = convoLocateTmuxWithIdentity(tmuxName, boundID, boundSrv, boundSock, "")
		}
		cmd := fullCmd
		useTmuxShared := sess.CurrentPersistence() == "tmux" && tmuxPaneArg != ""
		if useTmuxShared {
			cmd = convoLocateTmuxAllWithSocketAndExits(boundSock, s.exitedAgentsEnabled())
		}
		base := "locate.full"
		var fullGate func() bool
		if ocOnly {
			params.Only = "opencode"
			if sess.CurrentPersistence() == "tmux" && (boundID != "" || boundSrv != "" || boundSock != "") {
				cmd = convoLocateWithSession("tmux", tmuxName, "", "", "opencode", boundID, boundSrv, boundSock)
			} else {
				cmd = convoLocateOpenCodeCommand(sess.CurrentPersistence(), tmuxName)
			}
			base = "locate.fast"
		} else if locatingRetry {
			fullGate = func() bool { return s.forceRescans.allow(hostKey) }
		}
		tScan := time.Now()
		if useTmuxShared {
			// Share one host-level /proc + list-panes scan across all tmux panes
			// and the watcher; bypass corrald Locate until Step 4 adds session_id checks.
			out, at, looked, shared, fullInFlight, err = s.convoScans.runWithGate(ctx, sess, cmd, after, nil, fullGate)
		} else {
			out, at, looked, shared, fullInFlight, err = s.runConvoScanGated(ctx, sess, params, cmd, after, fullGate)
		}
		// (If OpenCode-only failed, fall back to full scan, which may reuse a
		// cached full scan.)
		if err != nil && ocOnly && ctx.Err() == nil {
			s.perfLocate(locateOp(base, shared), tScan, err, 0, sess.HostID)
			ocOnly, base = false, "locate.full"
			tScan = time.Now()
			out, at, looked, shared, fullInFlight, err = s.runConvoScanGated(ctx, sess, fullParams, fullCmd, after, nil)
		}
		if errors.Is(err, errScanRateLimited) {
			st.located = now
			if !st.locatingSince.IsZero() && now.Sub(st.locatingSince) >= convoLocatingMaxDuration {
				st.adopt("", "", "", convoNotFound)
			}
			return nil
		}
		// (The script ends with exit 0: an error is a scan cut short, by its size
		// or a failure, which may leave out the agent started last. What was
		// found before stays, rather than a part of it.)
		if err != nil {
			s.perfLocate(locateOp(base, shared), tScan, err, 0, sess.HostID)
			return err
		}
		l = parseConvoLocate(string(out))
		if useTmuxShared && !l.noProc {
			boundID := sess.CurrentTmuxSessionID()
			var paneMatched bool
			if l.hasTmuxPanes && l.tmuxPanesErr == "" {
				if rp, forbidden, found := matchPaneInListPanes(parseTmuxListPanesOpts(l.tmuxPanesRaw, false, l.tmuxPanesV2), tmuxName, boundID, boundSrv, boundSock, tmuxPaneArg); found {
					paneMatched = true
					if forbidden {
						l.paneOther = true
					} else {
						l.tmuxPID = rp.ServerPID
						l.paneTTY = rp.PaneTTY
						l.paneTitle = rp.PaneTitle
						l.tmuxActive = rp.PaneID
						l.tmuxTTY = rp.PaneTTY
						l.tmuxTitle = rp.PaneTitle
					}
				}
			}
			if !paneMatched && sess.Client() != nil {
				// Pane was not in the cached list-panes snapshot (e.g. just created
				// or list-panes unavailable): verify ownership with one lightweight
				// display-message query without re-scanning /proc.
				chkRes, chkErr := sshx.Exec(ctx, sess.Client(), tmuxCheckPaneCommand(boundSock, tmuxName, boundID, boundSrv, tmuxPaneArg), 8<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
				if chkErr == nil {
					chk := parseConvoLocate(string(chkRes.Out))
					l.tmuxPID = chk.tmuxPID
					l.paneTTY = chk.paneTTY
					l.paneTitle = chk.paneTitle
					l.paneOther = chk.paneOther
					l.paneMissing = chk.paneMissing
				}
			}
		}
		if ocOnly && !l.noProc && !ocPaneOwn(l.procs, pane, socket) {
			ocOnly = false
			tFull := time.Now()
			if out, at, looked, shared, fullInFlight, err = s.runConvoScanGated(ctx, sess, fullParams, fullCmd, after, nil); err != nil {
				s.perfLocate(locateOp("locate.full", shared), tFull, err, 0, sess.HostID)
				return err
			}
			l = parseConvoLocate(string(out))
			s.perfLocate(locateOp("locate.full", shared), tFull, nil, len(l.procs), sess.HostID)
		} else if ocOnly {
			s.perfLocateOutcome(locateOp("locate.fast", shared), tScan, "opencode_fast", len(l.procs), true, sess.HostID)
		} else {
			s.perfLocate(locateOp(base, shared), tScan, nil, len(l.procs), sess.HostID)
		}
		if shared {
			scanMode = "shared"
		} else {
			scanMode = "full"
		}
		// (Only a full scan covering this host's Codexes may refresh its
		// Codex claim liveness; OpenCode-only scans skip Codexes.)
		if ocOnly {
			if !l.noProc && s.convoClaimed.needsAliveRefresh(hostKey, time.Now(), convoLocateTTL) {
				s.refreshCodexClaims(sess)
			}
		} else if !l.noProc {
			s.convoClaimed.seeAliveOn(hostKey, l, aliveCodex(l), l.now())
		}
	}
	prevLocated, prevPane := st.located, st.pane
	if !l.noProc {
		full := !fastHit && !ocOnly
		coveredPane := ""
		if !full {
			coveredPane = pane
		}
		s.recordLocatedProcs(sess, l, full, coveredPane, looked)
	}
	st.located, st.pane = at, pane // (when the scan was made: one shared may be a little older)
	sid, log, reason, agent := "", "", "", ""
	guessed := false
	switch {
	case l.noProc:
		reason = convoUnsupported
	default:
		if sess.CurrentPersistence() == "tmux" && pane != "" && l.paneOther {
			oldLog := revokeConvoStateLocked(st)
			if oldLog != "" {
				images.forget(sess.ID, oldLog)
				s.subScans.forget(sess.ID, oldLog)
			}
			s.revokeDerivedPaneCaches(sess, convoStateKey(sess, pane), pane, oldLog)
			s.looks.forget(sess.ID, pane)
			s.invalidateTmuxHost(sess, pane)
			return errPaneForbidden
		}
		in := pane // (herdr: the pane asked of; tmux: pane asked of, or active pane when omitted)
		tty := l.tmuxTTY
		if sess.CurrentPersistence() == "tmux" {
			if pane != "" {
				in = pane
				tty = l.paneTTY
			} else {
				in = l.tmuxActive
			}
		}
		var p *convoProc
		if sess.CurrentPersistence() == "tmux" && pane != "" && l.paneMissing {
			s.invalidateTmuxHost(sess, pane)
		} else {
			if sess.CurrentPersistence() == "tmux" && pane != "" && (l.paneTTY != "" || l.tmuxActive == pane) {
				s.convoScans.clearInvalidPane(sess, locateGen, pane)
			}
			p = pickConvoProc(l.procs, sess.CurrentPersistence(), in, s.herdrSocks.get(sess.ID), l.tmuxPID, tty, s.herdrWantSID(sess, pane))
		}
		claudeActiveMiss := false
		missReason := convoNoAgent
		if p == nil && sess.CurrentPersistence() == "herdr" && pane != "" && hasHP && isClaudeAgent(hp.Agent) {
			missMode, missAt, missBegan, missProcs := scanMode, at, looked, len(l.procs)
			claudeActiveMiss = herdrClaudeActive(hp, hasHP) && !claudeStartupConfirm
			rescanOutcome := "skipped"
			if claudeActiveMiss {
				alreadyUncachedFull := !fastHit && !ocOnly && (scanMode == "full" || (fullInFlight && now.Sub(missBegan) < time.Second))
				if cooldownShared {
					rescanOutcome = "rate_limited"
					st.located = now
				} else if alreadyUncachedFull {
					s.forceRescans.record(hostKey)
					rescanOutcome = "fresh_full"
				} else {
					rescanOutcome = "miss"
					tmuxName := sess.CurrentTmuxSession()
					fullParams := proto.AgentLocateParams{Mode: sess.CurrentPersistence(), TmuxName: tmuxName}
					tRetry := time.Now()
					// Require a scan begun strictly after the scan that missed
					// (missBegan) so concurrent panes/sessions on this host
					// coalesce onto a single in-flight or just-started scan
					// rather than each launching its own.
					rout, rat, rlooked, rshared, _, rerr := s.runConvoScanGated(
						ctx, sess, fullParams, convoLocateCommand(sess.CurrentPersistence(), tmuxName, ""), missBegan,
						func() bool { return s.forceRescans.allow(hostKey) },
					)
					if errors.Is(rerr, errScanRateLimited) {
						rescanOutcome = "rate_limited"
						st.located = now
					} else if rerr != nil {
						s.perfLocate(locateOp("locate.full", rshared), tRetry, rerr, 0, sess.HostID)
						if ctx.Err() != nil {
							st.located, st.pane = prevLocated, prevPane
							return rerr
						}
						rescanOutcome = "error"
					} else {
						rl := parseConvoLocate(string(rout))
						s.perfLocate(locateOp("locate.full", rshared), tRetry, nil, len(rl.procs), sess.HostID)
						l, at, looked = rl, rat, rlooked
						st.located = at
						if l.noProc {
							rescanOutcome = "noproc"
						} else {
							s.convoClaimed.seeAliveOn(hostKey, l, aliveCodex(l), l.now())
							s.recordLocatedProcs(sess, l, true, "", looked)
							p = pickConvoProc(l.procs, sess.CurrentPersistence(), in, s.herdrSocks.get(sess.ID), l.tmuxPID, l.tmuxTTY, s.herdrWantSID(sess, pane))
							if p != nil {
								rescanOutcome = "recovered"
							}
						}
					}
				}
			}
			if !l.noProc {
				if p == nil && claudeActiveMiss {
					if st.locatingSince.IsZero() {
						st.locatingSince = now
					}
					if looked.After(st.locatingMissBegan) {
						st.locatingMissBegan = looked
					}
					if now.Sub(st.locatingSince) >= convoLocatingMaxDuration {
						missReason = convoNotFound
					} else {
						missReason = convoLocating
					}
				}
				finalReason := missReason
				if p != nil {
					finalReason = ""
				}
				if s.locateMissLogs.allow(sess.ID, pane) {
					if !piFetched && socket != "" {
						pi = s.herdrPaneProcessInfo(ctx, sess, socket, pane)
					}
					s.logClaudeLocateMiss(sess.ID, pane, hp.AgentStatus, missMode, missAt, missProcs, len(l.procs), rescanOutcome, finalReason, pi)
				}
			}
		}
		if p != nil || !claudeActiveMiss {
			st.locatingSince, st.locatingMissBegan = time.Time{}, time.Time{}
		}
		if l.noProc {
			st.bind = nil
			reason = convoUnsupported
			break
		}
		// (OpenCode: which of its database's sessions it is at.)
		ocWhy := ""
		if p != nil && p.agent == "opencode" {
			var ocErr error
			p.sid, ocWhy, ocErr = s.ocSessionOf(ctx, sess, p, pane, l)
			if errors.Is(ocErr, sshx.ErrBusy) {
				st.located, st.pane = prevLocated, prevPane
				return ocErr
			}
			if p.sid == convoNoSession {
				p.log = ""
			}
		}
		// (Devin: the session its agent holds, else herdr's word on it.)
		if p != nil && p.agent == "devin" {
			s.devinSessionOf(sess, p, pane)
		}
		var refused bool
		held := p != nil && p.agent == "codex" && p.log == "" // (its log, if any, its daemon's)
		guessed, refused = s.daemonLogFor(hostKey, p, l)
		if p != nil && p.agent == "pi" && p.piAmbiguous {
			refused = true
		}
		// What the pane shows has the last word on which conversation it
		// is at: a Codex that has begun another (/new), or resumed one,
		// shows that one's words, as does one of two Codexes there that
		// either could be of. Asked of the host only now and then (what a
		// screen shows changes slowly), and what it said stands until then
		// — else what was told by where and when they began would take it
		// back — and after, while it shows none of them.
		if held && p.cwd != "" && slices.ContainsFunc(l.cands, func(c convoCand) bool { return c.cwd == p.cwd }) {
			// (Another process: what its screen showed is not this one's. It
			// was taken for another conversation since, by where and when they
			// began: the screen is asked again.)
			if st.screenPID != p.pid || st.screenStart != p.start {
				st.screenPID, st.screenStart, st.screenSID, st.screenLog, st.screenNo, st.screenWeak, st.screenAt = p.pid, p.start, "", "", false, false, time.Time{}
			}
			if st.screenFrom != p.sid {
				st.screenAt = time.Time{}
			}
			if time.Since(st.screenAt) > convoScreenTTL {
				st.screenAt, st.screenFrom = time.Now(), p.sid
				// (Taken only on evidence enough, and only if it may be this
				// one's: else what it showed before stands — or, it showing
				// another Codex's, none is shown; one too little shown of, that
				// is not told. Not read: what was learnt before stands.)
				if log, sid, on, read := s.screenSays(ctx, sess, pane, p, l, p.log, st.screenLog); read {
					st.screenNo, st.screenWeak = false, false
					if sid != "" && sid != st.screenSID {
						if c := candAt(l, log, p.cwd); c == nil || on < s.screenEnoughForHost(hostKey, p, c, sid, l) {
							st.screenWeak = true
						} else if s.convoClaimed.takeOn(hostKey, sid, p.id(), p.started, aliveCodex(l), l.now(), true) {
							st.screenLog, st.screenSID = log, sid
						} else {
							st.screenNo = true
						}
					}
				}
			}
			// (One its daemon no longer keeps: no longer one it can be at.)
			if st.screenSID != "" && candAt(l, st.screenLog, p.cwd) == nil {
				st.screenSID, st.screenLog = "", ""
			}
			if st.screenSID != "" && st.screenSID != p.sid && !st.screenNo && !s.convoClaimed.takeOn(hostKey, st.screenSID, p.id(), p.started, aliveCodex(l), l.now(), true) {
				st.screenNo = true
			}
			switch {
			case st.screenNo:
				// (Its screen shows one that is not its own to show: not the
				// one told by where and when either.)
				p.log, p.sid, guessed, refused = "", convoNoSession, false, true
			case st.screenSID != "" && st.screenSID != p.sid:
				p.log, p.sid, guessed = st.screenLog, st.screenSID, true
			case st.screenWeak && p.log == "":
				refused = true // (it is at one, shown too little of to tell which)
			}
		}
		// (tmux: a Codex its daemon keeps the log of, not told by where and
		// when nor by its screen — a copy's, the original's Codex there too —
		// told by its conversation's name, its pane's title showing it now,
		// no other live conversation of its folder of that name, as a herdr
		// pane's is: codexTmuxNamed.)
		named := false
		if sess.CurrentPersistence() == "tmux" && held && p != nil && (p.log == "" || guessed) {
			if c, ok := s.codexTmuxNamed(ctx, sess, p, l); ok {
				p.log, p.sid, guessed, refused, named = c.Path, c.Thread, false, false, true
			}
		}
		st.named = named
		st.ocService = p != nil && p.agent == "opencode" && p.ocService
		st.bind = nil
		if p != nil {
			b := &convoBind{PID: p.pid, Start: p.start, Session: p.sid, Agent: p.agent, Pane: p.herdrPane, Via: p.ep, Auth: p.auth, ac: p.ac}
			if p.agent == "claude" && p.sessionName != "" {
				b.SessionName = p.sessionName
			} else if p.agent == "agy" {
				paneKey := p.herdrPane
				if sess.CurrentPersistence() == "tmux" {
					paneKey = p.tmuxPane
				}
				if sn := s.convos.getAgySessionName(sess, paneKey, p.sid); sn != "" {
					b.SessionName = sn
				} else if p.sessionName != "" {
					b.SessionName = p.sessionName
				}
			}
			if sess.CurrentPersistence() == "herdr" && p.herdrPane != "" {
				if hp, ok := s.herdrSocks.paneDetail(sess.ID, p.herdrPane); ok {
					b.TerminalID = hp.TerminalID
				}
			}
			if sess.CurrentPersistence() == "tmux" {
				title := l.tmuxTitle
				if pane != "" {
					title = l.paneTitle
				}
				b.Pane, b.Title = p.tmuxPane, title
			}
			// (Another process of the same session, resumed: what the one
			// before had queued is not this one's.)
			b.started = p.started
			b.cwd = p.cwd
			st.bind = b
		}
		switch {
		case p == nil:
			if claudeActiveMiss {
				reason = missReason
			} else {
				reason = convoNoAgent
			}
		case ocWhy != "":
			reason, sid, agent = ocWhy, p.sid, p.agent
		case p.log == "" && refused:
			// (It has one: which of the ones its daemon keeps cannot be told.)
			reason, sid, agent = convoNotTold, p.sid, p.agent
		case p.log == "":
			reason, sid, agent = convoNoLog, p.sid, p.agent
		default:
			sid, log, agent = p.sid, p.log, p.agent
		}
	}
	st.guessed = guessed && log != ""
	// (A herdr pane's Claude Code or Antigravity CLI session, as found: what
	// herdr does not say of it, in some versions, for what its turns left
	// running, see bgSession.)
	if sess.CurrentPersistence() == "herdr" && pane != "" {
		found := ""
		if agent == "claude" || agent == "agy" {
			found = sid // (else none there now, or another: not that one's)
		}
		if found != "" && st.bind != nil {
			s.locatedProcEverywhere(sess, pane, st.bind.PID, st.bind.Start, agent, found, log, st.bind.TerminalID, looked)
		} else {
			s.locatedEverywhere(sess, pane, found, looked)
		}
		s.noteAgyPane(sess.ID, pane, agent == "agy")
	}
	// (No python3 or sqlite3 module to read OpenCode/Devin's DB with, found reading:
	// said a minute, then tried again.)
	if reason == "" && (agent == "opencode" || agent == "devin") && (st.reason == convoNoReader || st.reason == convoNoSQLite) && sid == st.sid && log == st.log && time.Since(st.noReaderAt) < time.Minute {
		reason = st.reason
	}
	// (A weak binding checked: where the scan finds the same process at no
	// conversation it can tell, nothing changes — what was shown stays,
	// weak, its reading where it was.)
	// (Not where it found otherwise: a conversation begun since, its log not
	// yet written (no_log), or a screen showing another (screenNo).)
	if keep != nil && st.bind != nil && st.bind.PID == keep.PID && st.bind.Start == keep.Start && reason == convoNotTold && !st.screenNo {
		st.bind = keep
		st.locatingSince, st.locatingMissBegan = time.Time{}, time.Time{}
		return nil
	}
	// (What the scan found: told for sure by a log of the process's own, or
	// by what its screen shows; told by where and when a daemon's log began
	// alone, it is shown, weak — no word on where keys go.)
	st.weak = st.guessed && !(st.screenSID != "" && st.screenSID == sid)
	st.adopt(sid, log, agent, reason)
	if agent == "pi" && log != "" && st.piRealLog == "" {
		st.piRealLog = log
	}
	if sess.CurrentPersistence() == "herdr" && pane != "" && log != "" && !st.sub {
		if lt := s.herdrSocks.lineageOf(sess.ID); lt != nil {
			lt.notePaneLog(pane, agent, sid, log)
		}
	}
	return nil
}

// locateTTL: how long a binding stands before it is checked again (with mu
// held).
func (st *convoState) locateTTL() time.Duration {
	if st.reason == convoLocating {
		return convoLocatingTTL
	}
	if st.weak {
		return convoWeakTTL
	}
	return convoLocateTTL
}

// adopt takes what a look found the pane at: its conversation (sid, its
// log, of agent), or why none is read (reason). Another than before is read
// anew, from its end.
func (st *convoState) adopt(sid, log, agent, reason string) {
	if sid != st.sid || log != st.log || agent != st.agent {
		st.gen = convoGens.Add(1)
		st.sid, st.log, st.agent = sid, log, agent
		st.piRealLog = ""
		st.parser = convo.New(agent)
		st.lineage, st.lineageAgent, st.lineageSocket = nil, "", ""
		st.offset, st.size, st.mtime, st.older, st.skipping, st.from = 0, -1, time.Time{}, false, false, 0
		st.olderLog, st.olderChecked, st.hops, st.olderSeen, st.chainStart = "", false, 0, nil, false
		st.grewAt = time.Time{} // (another log's: its own, from its first look)
		st.agyDBStatAt, st.agyDBQueriedAt, st.agyDBMinIdx = time.Time{}, time.Time{}, 0
		st.agyDBChecked, st.agyDBSize, st.agyDBMtime = false, 0, time.Time{}
		st.agyDBWalExist, st.agyDBWalSize, st.agyDBWalMtime = false, 0, time.Time{}
		st.agyDBWasBusy, st.agyDBWasGrew = false, false
		st.agyWaitSubStatAt, st.agyWaitSubQueriedAt, st.agyWaitSubChecked = time.Time{}, time.Time{}, false
		st.agyWaitSubSize, st.agyWaitSubMtime = 0, time.Time{}
		st.agyWaitSubWalExist, st.agyWaitSubWalSize, st.agyWaitSubWalMtime = false, 0, time.Time{}
		st.agyWaitingSubs = nil
		st.agyIdleBox, st.agyInterruptNotice, st.agyIdleBoxStreak, st.agyIdleBoxFor, st.agyIdleBoxStep = false, false, 0, "", 0
		st.clearAgyAnchors()
		st.long, st.strip, st.ocCursor, st.ocCursorK, st.ocCursorID = nil, b64Strip{}, 0, 0, ""
		st.dvTip = 0
		st.dvLastLiveCanceled = false
		st.rewindTarget = ""
	}
	st.reason = reason
	st.noLog.Store(reason == convoNoLog || log == "")
	if reason != convoLocating && reason != convoNotFound {
		st.locatingSince, st.locatingMissBegan = time.Time{}, time.Time{}
	}
	// (What was queued to a process of the same session before this one: not this one's.)
	if st.parser != nil && st.bind != nil {
		st.parser.QueueSince(st.bind.started)
	}
}

const agyAnchorBytes = 64

func (st *convoState) clearAgyAnchors() {
	st.agyHeadAnchor = [32]byte{}
	st.agyHeadLen = 0
	st.agyTailAnchor = [32]byte{}
	st.agyTailOff = 0
	st.agyTailLen = 0
	st.agyTailBuf = nil
	st.agyFromAnchor = [32]byte{}
	st.agyFromLen = 0
	st.agyStatSeenAt = time.Time{}
	st.agyStatSettled = false
}

func (st *convoState) resetForLogRewrite() {
	st.gen = convoGens.Add(1)
	st.parser = st.newParser()
	if st.lineage != nil {
		st.lineage.Reset()
	}
	st.offset, st.older, st.skipping, st.from = 0, codexChains(st), false, 0
	st.olderLog, st.olderChecked, st.hops, st.olderSeen, st.chainStart = "", false, 0, nil, false
	st.long, st.strip = nil, b64Strip{}
	st.agyDBStatAt, st.agyDBQueriedAt, st.agyDBChecked = time.Time{}, time.Time{}, false
	st.agyWaitSubStatAt, st.agyWaitSubQueriedAt, st.agyWaitSubChecked = time.Time{}, time.Time{}, false
	st.agyIdleBox, st.agyInterruptNotice, st.agyIdleBoxStreak, st.agyIdleBoxFor, st.agyIdleBoxStep = false, false, 0, "", 0
	st.clearAgyAnchors()
	if st.bind != nil {
		st.parser.QueueSince(st.bind.started) // (as locateConvo says it)
	}
}

// seekTailForLargeLog positions a freshly opened or rewritten large log
// (> convoTail) at size-convoTail so reads only transfer the latest tail
// window instead of replaying tens of megabytes from byte 0.
func (st *convoState) seekTailForLargeLog(s *Server, c *sftplite.Client, sess *term.Session, size int64) {
	if size <= convoTail {
		return
	}
	st.offset, st.older, st.skipping, st.from = size-convoTail, true, true, -1
	// The name the person gave it may be further back than what
	// is read: its latest there, looked for beside (a long log
	// takes the host a while to go through, and what is read is
	// shown meanwhile), taken in by a later request.
	if st.agent == "claude" && !st.sub {
		st.lookEarlierTitle(sess, st.offset+convoTitleSlack)
	} else if ag, ok := st.parser.(*convo.Agy); ok && !st.sub {
		seeded := ""
		if s != nil && sess != nil {
			if st.pane != "" {
				if t := strings.TrimSpace(s.herdrSocks.agyTitleOf(sess.ID, st.pane)); t != "" && !convo.IsGenericGeneratedTitle(t) {
					seeded = t
				}
			}
			if seeded == "" && st.sid != "" && sess.OwnerID > 0 && s.store != nil {
				sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
				if cached, cerr := s.store.CachedThoughtTranslations(sctx, sess.OwnerID, "_", []string{"agy-sid:" + strings.ToLower(st.sid)}); cerr == nil {
					if t := strings.TrimSpace(cached["agy-sid:"+strings.ToLower(st.sid)]); t != "" && !convo.IsGenericGeneratedTitle(t) {
						seeded = t
					}
				}
				scancel()
			}
		}
		if head, herr := c.ReadRange(st.log, 0, 256<<10); herr == nil {
			st.updateAgyHead(head)
			if seeded != "" {
				ag.SetTitle(seeded)
			} else {
				tmp := convo.NewAgy()
				tmp.Feed(head)
				ag.SetTitle(tmp.Title())
			}
		} else if seeded != "" {
			ag.SetTitle(seeded)
		}
	} else if cx, ok := st.parser.(*convo.Codex); ok && !st.sub {
		if head, herr := c.ReadRange(st.log, 0, 256<<10); herr == nil {
			tmp := convo.NewCodex()
			tmp.Feed(head)
			cx.SetTitle(tmp.Title())
		}
	} else if pi, ok := st.parser.(*convo.Pi); ok && !st.sub {
		if head, herr := c.ReadRange(st.log, 0, 256<<10); herr == nil {
			tmp := convo.NewPi()
			tmp.Feed(head)
			pi.SetTitle(tmp.Title())
		}
	}
}

func (st *convoState) updateAgyHead(buf []byte) {
	if len(buf) == 0 {
		return
	}
	n := min(len(buf), agyAnchorBytes)
	if n > st.agyHeadLen {
		st.agyHeadAnchor = sha256.Sum256(buf[:n])
		st.agyHeadLen = n
	}
}

func (st *convoState) updateAgyFrom(buf []byte) {
	if len(buf) == 0 {
		st.agyFromAnchor = [32]byte{}
		st.agyFromLen = 0
		return
	}
	n := min(len(buf), agyAnchorBytes)
	st.agyFromAnchor = sha256.Sum256(buf[:n])
	st.agyFromLen = n
}

func (st *convoState) updateAgyTail(prevOffset int64, consumed []byte, newOffset int64) {
	if newOffset <= 0 {
		st.agyTailAnchor = [32]byte{}
		st.agyTailOff = 0
		st.agyTailLen = 0
		st.agyTailBuf = nil
		return
	}
	if len(consumed) >= agyAnchorBytes {
		st.agyTailBuf = append(st.agyTailBuf[:0], consumed[len(consumed)-agyAnchorBytes:]...)
	} else if prevOffset == st.agyTailOff+int64(st.agyTailLen) {
		combined := make([]byte, 0, len(st.agyTailBuf)+len(consumed))
		combined = append(combined, st.agyTailBuf...)
		combined = append(combined, consumed...)
		if len(combined) > agyAnchorBytes {
			combined = combined[len(combined)-agyAnchorBytes:]
		}
		st.agyTailBuf = append(st.agyTailBuf[:0], combined...)
	} else if len(consumed) > 0 {
		st.agyTailBuf = append(st.agyTailBuf[:0], consumed...)
	} else {
		return
	}
	st.agyTailLen = len(st.agyTailBuf)
	st.agyTailOff = newOffset - int64(st.agyTailLen)
	st.agyTailAnchor = sha256.Sum256(st.agyTailBuf)
}

// readConvo reads what the log gained since the last read: from the end at
// first, then forward. A log that got shorter was replaced and is read
// again. more says one request did not take all there is.
func (s *Server) readConvo(sess *term.Session, st *convoState) (more bool, err error) {
	return s.readConvoWithCtx(context.Background(), sess, st, false)
}

func (s *Server) readConvoWith(sess *term.Session, st *convoState, interactive bool) (more bool, err error) {
	return s.readConvoWithCtx(context.Background(), sess, st, interactive)
}

func (s *Server) readConvoWithCtx(parentCtx context.Context, sess *term.Session, st *convoState, interactive bool) (more bool, err error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if st.agent == "opencode" {
		return false, s.readOpenCodeWithCtx(parentCtx, sess, st, interactive)
	}
	if st.agent == "devin" {
		return false, s.readDevinWithCtx(parentCtx, sess, st, interactive)
	}
	err = s.withSFTPPriority(parentCtx, sess, interactive, convoReadLimit, func(c *sftplite.Client) error {
		if sess.CurrentPersistence() == "tmux" && st.agent == "claude" && !st.sub {
			st.status = convoProcStatus(c, st)
		}
		if sess.CurrentPersistence() != "tmux" {
			// (herdr says busy or idle itself, but may lag or miss a turn start
			// or a dialog Claude Code has open (/usage, a picker): pass through
			// waiting:*, busy, and idle from its session file, leaving out "shell"
			// so background commands left after a turn do not appear as active turns.)
			st.status = ""
			if st.agent == "claude" && !st.sub {
				st.status = herdrProcStatus(convoProcStatus(c, st))
			}
		}
		// (Codex's, Agy's and Pi's logs say whether they work.)
		defer func() {
			if cx, ok := st.parser.(*convo.Codex); ok {
				st.status = cx.Status()
			} else if ag, ok := st.parser.(*convo.Agy); ok {
				st.status = ag.Status()
			} else if pi, ok := st.parser.(*convo.Pi); ok {
				st.status = pi.Status()
			}
		}()
		var fi fs.FileInfo
		var err error
		if st.agent == "pi" {
			fi, err = piVerifyRealPath(c, st, st.log)
		} else {
			fi, err = c.Stat(st.log)
		}
		if err != nil {
			return err
		}
		size := fi.Size()
		sameStat := size == st.size && fi.ModTime().Equal(st.mtime) && !st.more
		if sameStat && !(st.agent == "agy" && st.agyTailLen > 0 && !st.agyStatSettled) {
			return nil
		}
		wasIncremental := st.size >= 0 && !st.more
		rewrote := false
		if size < st.offset || size < st.size {
			st.resetForLogRewrite()
			rewrote = true
		}
		limit := int64(convoStep)
		if st.size < 0 || rewrote { // first read or truncated rewrite: the end of a long log
			limit = convoTail
			// (A Codex's read from its start: what it goes on from, if
			// anything — told by readOlder, asked for as anything before.)
			st.older = codexChains(st)
			st.seekTailForLargeLog(s, c, sess, size)
		}
		n := min(size-st.offset, limit)
		var data []byte
		if st.agent == "agy" && st.size >= 0 && st.offset > 0 && st.agyTailLen > 0 && size >= st.offset {
			// Combine the 64-byte tail anchor verification with the incremental
			// read in one SFTP ReadRange call (zero extra round-trips).
			anchorOff := st.agyTailOff
			anchorLen := int(st.offset - anchorOff)
			raw, rerr := c.ReadRange(st.log, anchorOff, anchorLen+int(n))
			if rerr != nil {
				return rerr
			}
			mismatch := len(raw) < anchorLen || sha256.Sum256(raw[:anchorLen]) != st.agyTailAnchor
			if !mismatch && st.agyHeadLen > 0 {
				if anchorOff == 0 {
					if len(raw) < st.agyHeadLen || sha256.Sum256(raw[:st.agyHeadLen]) != st.agyHeadAnchor {
						mismatch = true
					}
				} else if size == st.size {
					// Same-size file (possible in-place TranscriptAppender.Rewrite
					// whose tail happened to match): verify the first <=64 bytes too.
					head, herr := c.ReadRange(st.log, 0, st.agyHeadLen)
					if herr != nil {
						return herr
					}
					if len(head) < st.agyHeadLen || sha256.Sum256(head) != st.agyHeadAnchor {
						mismatch = true
					}
				}
			}
			if mismatch {
				st.resetForLogRewrite()
				limit = convoTail
				st.seekTailForLargeLog(s, c, sess, size)
				n = min(size-st.offset, limit)
				data, err = c.ReadRange(st.log, st.offset, int(n))
				if err != nil {
					return err
				}
				if st.offset == 0 {
					st.updateAgyHead(data)
				}
			} else {
				if anchorOff == 0 {
					st.updateAgyHead(raw)
				}
				if sameStat {
					if !st.agyStatSeenAt.IsZero() && time.Since(st.agyStatSeenAt) >= 3*time.Second {
						st.agyStatSettled = true
					}
					return nil
				}
				data = raw[anchorLen:]
			}
		} else {
			data, err = c.ReadRange(st.log, st.offset, int(n))
			if err != nil {
				return err
			}
			if st.agent == "agy" && st.offset == 0 {
				st.updateAgyHead(data)
			}
		}
		if st.size < 0 || st.grewAt.IsZero() {
			// (The first look: when it was last written, by the host's clock,
			// taken for this one's: a host whose clock is behind seems quiet
			// longer. One ahead, not later than now.)
			st.grewAt = fi.ModTime()
			if st.grewAt.After(time.Now()) {
				st.grewAt = time.Now()
			}
		} else if size > st.size {
			st.grewAt = time.Now()
		}
		if size != st.size || !fi.ModTime().Equal(st.mtime) || st.agyStatSeenAt.IsZero() {
			st.agyStatSeenAt = time.Now()
			st.agyStatSettled = false
		}
		st.size, st.mtime = size, fi.ModTime()
		st.more = st.offset+int64(len(data)) < size
		prevOffset := st.offset
		pos := 0
		if st.skipping { // (the rest of a line begun before what was read)
			i := bytes.IndexByte(data, '\n')
			if i < 0 {
				st.offset += int64(len(data))
				if st.agent == "agy" {
					st.updateAgyTail(prevOffset, data, st.offset)
				}
				return nil
			}
			pos, st.skipping = i+1, false
			if st.from < 0 {
				st.from = st.offset + int64(pos) // (the first whole line read)
				if st.agent == "agy" {
					st.updateAgyFrom(data[pos:])
				}
			}
		} else if st.agent == "agy" && st.from == 0 && st.agyFromLen == 0 && prevOffset == 0 && len(data) > 0 {
			st.updateAgyFrom(data)
		}
		// A line longer than a whole read (a message with images, whose data
		// is in it): read on with the images' data left out, and taken in
		// whole if what is left is not too long (else left out).
		if st.long != nil {
			i := bytes.IndexByte(data[pos:], '\n')
			if i < 0 {
				st.long = st.strip.write(st.long, data[pos:])
				st.offset += int64(len(data))
				if st.agent == "agy" {
					st.updateAgyTail(prevOffset, data, st.offset)
				}
				if len(st.long) > convoLongMax {
					st.long, st.strip, st.skipping = nil, b64Strip{}, true
				}
				return nil
			}
			line := append(st.strip.end(st.strip.write(st.long, data[pos:pos+i])), '\n')
			st.long, st.strip = nil, b64Strip{}
			if len(line) <= convoLongMax {
				st.parser.Feed(line)
				s.feedConvoLineage(sess, st, line)
			}
			pos += i + 1
		}
		end := bytes.LastIndexByte(data[pos:], '\n')
		switch {
		case end >= 0:
			chunk := data[pos : pos+end+1]
			st.parser.Feed(chunk)
			s.feedConvoLineage(sess, st, chunk)
			st.offset += int64(pos + end + 1)
			if st.agent == "agy" {
				st.updateAgyTail(prevOffset, data[:pos+end+1], st.offset)
			}
		case int64(len(data)-pos) >= limit:
			st.long = st.strip.write(make([]byte, 0, 64<<10), data[pos:])
			st.offset += int64(len(data))
			if st.agent == "agy" {
				st.updateAgyTail(prevOffset, data, st.offset)
			}
		default:
			st.offset += int64(pos) // (the last line is still being written)
			if st.agent == "agy" && pos > 0 {
				st.updateAgyTail(prevOffset, data[:pos], st.offset)
			}
		}
		if pi, ok := st.parser.(*convo.Pi); ok && pi.BranchSwitched() {
			if !wasIncremental && st.from == 0 {
				// Mid-reload multi-chunk feed switched branches: st.parser has
				// already rebuilt its active branch from all nodes since byte 0.
				// Bump st.gen so clients drop entries from earlier chunks and
				// replace with the rebuilt active branch.
				st.gen = convoGens.Add(1)
				pi.ClearBranchSwitched()
			} else {
				// Pi switched branches (new entry's parentId != previous leaf, or
				// context_edit): verify the path is still non-symlink, then reset
				// and re-read from the beginning, honoring the per-read cap.
				if _, lerr := piVerifyRealPath(c, st, st.log); lerr != nil {
					return lerr
				}
				st.gen = convoGens.Add(1)
				st.parser = st.newParser()
				st.offset, st.older, st.skipping, st.from = 0, false, false, 0
				st.long, st.strip = nil, b64Strip{}
				rn := min(size, int64(convoTail))
				if rdata, rerr := c.ReadRange(st.log, 0, int(rn)); rerr == nil {
					if rend := bytes.LastIndexByte(rdata, '\n'); rend >= 0 {
						st.parser.Feed(rdata[:rend+1])
						st.offset = int64(rend + 1)
					} else if int64(len(rdata)) >= int64(convoTail) {
						st.long = st.strip.write(make([]byte, 0, 64<<10), rdata)
						st.offset = int64(len(rdata))
					}
					if np, ok := st.parser.(*convo.Pi); ok {
						np.ClearBranchSwitched()
					}
					st.more = st.offset < size
				} else {
					return rerr
				}
			}
		}
		return nil
	})
	return st.more, err
}

// lookEarlierTitle looks for the name the person gave the session in the
// log's first upto bytes (the part before what is read), beside the
// reading: its answer is not waited for. takeEarlierTitle gives it to the
// parser in a later request (st.mu held), if the reading is still that one.
func (st *convoState) lookEarlierTitle(sess *term.Session, upto int64) {
	gen, log, sid := st.gen, st.log, st.sid
	st.early.mu.Lock()
	st.early.gen, st.early.line, st.early.done = gen, nil, false
	st.early.mu.Unlock()
	go func() {
		line := convoCustomTitle(sess, log, sid, upto)
		st.early.mu.Lock()
		defer st.early.mu.Unlock()
		if st.early.gen == gen {
			st.early.line, st.early.done = line, true
		}
	}()
}

func (st *convoState) takeEarlierTitle() {
	st.early.mu.Lock()
	line := st.early.line
	ok := st.early.done && st.early.gen == st.gen && line != nil
	if ok {
		st.early.line = nil
	}
	st.early.mu.Unlock()
	if c, isClaude := st.parser.(*convo.Claude); ok && isClaude {
		c.EarlierTitle(line)
	}
}

// convoCustomTitle finds the last "custom-title" row of a log (the name
// given with /rename) of session sid, as a line to feed the parser; nil
// when there is none or it cannot be told. grep goes through a log of
// hundreds of MB in well under a second.
func convoCustomTitle(sess *term.Session, log, sid string, upto int64) []byte {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if !convoUUID.MatchString(sid) {
		return nil
	}
	out, err := sshx.Output(ctx, sess.Client(), convoTitleCommand(log, sid, upto), 65536)
	if err != nil {
		return nil
	}
	return customTitleLine(out, sid)
}

// customTitleLine: picks the winning title row for session sid from grep/awk
// output — the last "custom-title" row wins, else the last "ai-title" row.
func customTitleLine(out []byte, sid string) []byte {
	var lastCustom, lastAI []byte
	for _, rawLine := range bytes.Split(out, []byte{'\n'}) {
		rawLine = bytes.TrimSpace(rawLine)
		if len(rawLine) == 0 {
			continue
		}
		var r struct {
			Type        string `json:"type"`
			CustomTitle string `json:"customTitle"`
			AITitle     string `json:"aiTitle"`
			SessionID   string `json:"sessionId"`
		}
		if json.Unmarshal(rawLine, &r) != nil || (r.SessionID != "" && r.SessionID != sid) {
			continue
		}
		switch r.Type {
		case "custom-title":
			if line, err := json.Marshal(map[string]string{"type": r.Type, "customTitle": r.CustomTitle}); err == nil {
				lastCustom = append(line, '\n')
			}
		case "ai-title":
			if strings.TrimSpace(r.AITitle) != "" {
				if line, err := json.Marshal(map[string]string{"type": r.Type, "aiTitle": r.AITitle}); err == nil {
					lastAI = append(line, '\n')
				}
			}
		}
	}
	if len(lastCustom) > 0 {
		return lastCustom
	}
	return lastAI
}

// convoTitleCommand: fixed, its first upto bytes only, the log's path (one locateConvo found, under
// .claude/projects/) and the session id (validated) its arguments. Rows
// Claude Code writes for a name begin so; a tool's input that holds the
// words does not. Of this session's only (a log may hold another's).
// Matches both "custom-title" and "ai-title" so >4 MiB Claude logs don't lose
// their ai-title, preferring the last custom-title over the last ai-title.
func convoTitleCommand(log, sid string, upto int64) string {
	return "head -c " + strconv.FormatInt(max(upto, 0), 10) + " " + sshx.QuoteShell(log) +
		` 2>/dev/null | LC_ALL=C grep -a -E '^\{"type":"(custom-title|ai-title)"' | grep -F ` +
		sshx.QuoteShell(`"sessionId":"`+sid+`"`) +
		` | awk '/^\{"type":"custom-title"/{c=$0} /^\{"type":"ai-title"/{a=$0} END{if(c!="") print c; else if(a!="") print a}' | head -c 65536`
}

// readOlder reads in the part of the log before what was read: up to
// convoOlderStep of it, from its first whole line (all of it, at the log's
// start), parsed on its own and put before (convo.Claude.Prepend). A part
// that is all one line (a message with images, their data in it) is read
// whole from where it begins, its images' data left out; one longer than
// convoLongScan, or still too long without it, is passed over, and the
// next request goes on before it. Nothing once entries were dropped as too
// many.
func (s *Server) readOlder(sess *term.Session, st *convoState) error {
	return s.readOlderCtx(context.Background(), sess, st)
}

func (s *Server) readOlderCtx(parentCtx context.Context, sess *term.Session, st *convoState) error {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if st.agent == "opencode" {
		return s.readOlderOpenCodeCtx(parentCtx, sess, st)
	}
	if st.agent == "devin" {
		return s.readOlderDevinCtx(parentCtx, sess, st)
	}
	if !st.older || st.parser.Trimmed() || (st.from <= 0 && !codexChains(st)) {
		return nil
	}
	return s.withSFTP(parentCtx, sess, convoReadLimit, func(c *sftplite.Client) error {
		if st.from <= 0 {
			switch went, err := s.codexHop(c, st); {
			case err != nil:
				return err // (the host not read: tried again, the next time asked — review r2b-5)
			case !went:
				st.older = false
				return nil
			}
		}
		log := st.log
		if st.olderLog != "" {
			log = st.olderLog
		}
		if st.agent == "pi" {
			if _, err := piVerifyRealPath(c, st, log); err != nil {
				return err
			}
		}
		start := max(0, st.from-convoOlderStep)
		wantLen := int(st.from - start)
		var data []byte
		var err error
		if st.agent == "agy" && st.agyFromLen > 0 {
			raw, rerr := c.ReadRange(log, start, wantLen+st.agyFromLen)
			if rerr != nil {
				return rerr
			}
			mismatch := len(raw) < wantLen+st.agyFromLen || sha256.Sum256(raw[wantLen:wantLen+st.agyFromLen]) != st.agyFromAnchor
			if !mismatch && start == 0 && st.agyHeadLen > 0 {
				if len(raw) < st.agyHeadLen || sha256.Sum256(raw[:st.agyHeadLen]) != st.agyHeadAnchor {
					mismatch = true
				}
			}
			if mismatch {
				// TranscriptAppender.Rewrite invalidated the pagination cursor:
				// reset state and replay cleanly from the tail window (or offset 0
				// for logs <= convoTail) so callers get a fresh generation without
				// torn JSON lines or a full-file replay storm.
				st.resetForLogRewrite()
				fi, serr := c.Stat(log)
				if serr != nil {
					st.size = -1
					return errLogChanged
				}
				fsize := fi.Size()
				st.seekTailForLargeLog(s, c, sess, fsize)
				rn := min(fsize-st.offset, int64(convoTail))
				rdata, rerr2 := c.ReadRange(log, st.offset, int(rn))
				if rerr2 != nil {
					st.size = -1
					return rerr2
				}
				st.size, st.mtime = fsize, fi.ModTime()
				prevOff := st.offset
				if prevOff == 0 {
					st.updateAgyHead(rdata)
				}
				pos := 0
				if st.skipping {
					i := bytes.IndexByte(rdata, '\n')
					if i < 0 {
						st.offset += int64(len(rdata))
						st.updateAgyTail(prevOff, rdata, st.offset)
						st.more = st.offset < fsize
						return nil
					}
					pos, st.skipping = i+1, false
					st.from = prevOff + int64(pos)
					st.updateAgyFrom(rdata[pos:])
				} else {
					st.updateAgyFrom(rdata)
				}
				body := rdata[pos:]
				if rend := bytes.LastIndexByte(body, '\n'); rend >= 0 {
					st.parser.Feed(body[:rend+1])
					s.feedConvoLineage(sess, st, body[:rend+1])
					st.offset = prevOff + int64(pos+rend+1)
					st.updateAgyTail(prevOff, rdata[:pos+rend+1], st.offset)
				} else if int64(len(rdata)) >= int64(convoTail) {
					st.long = st.strip.write(make([]byte, 0, 64<<10), body)
					st.offset = prevOff + int64(len(rdata))
					st.updateAgyTail(prevOff, rdata, st.offset)
				}
				st.more = st.offset < fsize
				return nil
			}
			data = raw[:wantLen]
		} else {
			data, err = c.ReadRange(log, start, wantLen)
			if err != nil {
				return err
			}
			if int64(len(data)) != st.from-start {
				return errors.New("the log changed under the read") // (shortened: read again from the end next)
			}
		}
		if st.olderLog != "" && !st.olderChecked {
			// (The log before, where the one after goes on from it: a whole
			// line there, of the ordinal just before — else not that log, or
			// not as it was: nothing of it is read. A line longer than what
			// was read: read whole first, from where it begins — review r2b-7.)
			last := data
			if start > 0 && bytes.IndexByte(data[:len(data)-1], '\n') < 0 {
				line, _, err := longLineBefore(c, log, start, data)
				if err != nil {
					return err // (not read: tried again the next time — review r2c-3)
				}
				last = line
			}
			if !codexBaseEndsRight(last, st.olderBase) {
				st.older = false
				return nil
			}
			st.olderChecked = true
		}
		pos := 0
		if start > 0 {
			i := bytes.IndexByte(data, '\n')
			if i < 0 || i+1 == len(data) {
				// (All one line, longer than the part. Its end, where what was
				// read begins: read whole. Not that, the rest of one passed
				// over as too long before: on before it.)
				line, from := []byte(nil), start
				if data[len(data)-1] == '\n' {
					line, from, err = longLineBefore(c, log, start, data)
					switch {
					case errors.Is(err, errLogChanged):
						return err
					case err != nil:
						// (Not read in time, say over a slow link: passed over as
						// before, rather than the conversation failing with it.)
						line, from = nil, start
					default:
						// (Shortened while it was read: what was read is not it.)
						if fi, err := c.Stat(log); err != nil || fi.Size() < st.from {
							return errLogChanged
						}
					}
				}
				if line != nil {
					o := st.newParser()
					o.Feed(line)
					st.parser.Prepend(o)
				}
				st.from = from
				if st.agent == "agy" && line != nil {
					st.updateAgyFrom(line)
				}
				st.older = st.from > 0 || codexChains(st)
				return nil
			}
			pos = i + 1
		}
		o := st.newParser()
		o.Feed(data[pos:])
		st.parser.Prepend(o)
		st.from = start + int64(pos)
		if st.agent == "agy" {
			st.updateAgyFrom(data[pos:])
		}
		st.older = st.from > 0 || codexChains(st)
		return nil
	})
}

// codexChains: st's conversation may go on from a log before the one read
// (a Codex's, not a subagent's, rewound: convo_codex_chain.go), as many as
// codexHopsMax.
func codexChains(st *convoState) bool {
	return st.agent == "codex" && !st.sub && st.hops < codexHopsMax
}

// codexHop: what came before the start of the log read now (st.olderLog,
// else st.log) is in the log it goes on from, if its first line says so and
// that log is found: read from there next (st.olderLog, st.from). went
// false: it goes on from none (its start is the conversation's), that is
// not found, or was gone through already. err: the host not read (tried
// again the next time).
func (s *Server) codexHop(c *sftplite.Client, st *convoState) (went bool, err error) {
	log := st.log
	if st.olderLog != "" {
		log = st.olderLog
	}
	head, err := c.ReadRange(log, 0, 128<<10)
	if err == nil && bytes.IndexByte(head, '\n') < 0 && len(head) == 128<<10 {
		head, err = c.ReadRange(log, 0, maxForkLine) // (its instructions longer than most)
	}
	if err != nil {
		return false, err
	}
	b, ok := codexHistoryBase(head)
	if !ok {
		// (Its own start, reached from a log after it — only where its first
		// line was read whole and goes on from none: one not read whole may
		// — review fork4a-2.)
		st.chainStart = st.hops > 0 && codexHeadStarts(head)
		return false, nil
	}
	m := codexSegmentName.FindStringSubmatch(path.Base(log))
	if m == nil {
		return false, nil
	}
	base, err := codexBaseLog(c, log, m[1], b.writer)
	if err != nil {
		return false, err
	}
	if st.olderSeen == nil {
		st.olderSeen = map[string]bool{st.log: true}
	}
	if base == "" || st.olderSeen[base] {
		return false, nil // (none, or one gone through already: not gone round)
	}
	st.olderSeen[base] = true
	st.hops++
	st.olderLog, st.olderBase, st.olderChecked, st.from = base, b, false, b.end
	return true, nil
}

var errLogChanged = errors.New("the log changed under the read")

// rangeReader reads part of a file (sftplite.Client's).
type rangeReader interface {
	ReadRange(p string, off int64, n int) ([]byte, error)
}

// longLineBefore reads in whole a line longer than an older part: tail is
// its end, read from start, to its newline. Where it begins is looked for
// before start (up to convoLongScan of the line), and it is put through
// b64Strip from there. line nil where it is too long either way: from is
// then where the look gave up, inside it (what is before that is read as
// any older part is, the rest of this line not taken for one).
func longLineBefore(c rangeReader, log string, start int64, tail []byte) (line []byte, from int64, err error) {
	var parts [][]byte // (from where it begins, backwards: read once)
	pos, size := start, int64(len(tail))
	for pos > 0 {
		if size >= convoLongScan {
			return nil, pos, nil
		}
		n := min(pos, convoOlderStep, convoLongScan-size)
		b, err := c.ReadRange(log, pos-n, int(n))
		if err != nil {
			return nil, 0, err
		}
		if int64(len(b)) != n {
			return nil, 0, errLogChanged
		}
		pos -= n
		size += n
		if j := bytes.LastIndexByte(b, '\n'); j >= 0 {
			parts = append(parts, b[j+1:])
			pos += int64(j + 1)
			break
		}
		parts = append(parts, b)
	}
	var strip b64Strip
	out := make([]byte, 0, 64<<10)
	for k := len(parts) - 1; k >= 0; k-- {
		out = strip.write(out, parts[k])
		parts[k] = nil
		if len(out) > convoLongMax {
			return nil, pos, nil
		}
	}
	out = strip.end(strip.write(out, tail[:len(tail)-1]))
	if len(out) > convoLongMax {
		return nil, pos, nil
	}
	return append(out, '\n'), pos, nil
}

// convoProcStatus reads what Claude Code's file for the bound process says it
// is doing ("busy", "idle"); "" when it cannot tell (no file, another
// process's file under a reused pid, another word). It never fails a read.
func convoProcStatus(c *sftplite.Client, st *convoState) string {
	if st.bind == nil {
		return ""
	}
	cfgDir, ok := claudeConfigDirFromLog(st.log)
	if !ok {
		return ""
	}
	sessFile, ok := claudeSessionFilePath(cfgDir, st.bind.PID)
	if !ok {
		return ""
	}
	b, err := c.ReadRange(sessFile, 0, 64<<10)
	if err != nil {
		return ""
	}
	status, sname, matched := procSessionInfoOf(b, st.bind)
	if matched && (st.bind.Agent == "" || st.bind.Agent == "claude") && st.bind.SessionName != sname {
		cp := *st.bind
		cp.SessionName = sname
		st.bind = &cp
	}
	return status
}

func cloneConvoBind(b *convoBind) *convoBind {
	if b == nil {
		return nil
	}
	cp := *b
	return &cp
}

// convoFreshDefaultMeta resolves the active/default model for a newly started
// session with no conversation log yet:
//   - OpenCode: keeps main's host-side readOpenCodeDefaultModel.
//   - Claude Code, Codex, Antigravity (never reads config files or environ):
//     1. Live terminal screen (Antigravity status bar, Claude Code startup
//     banner, Codex ANSI grey-placeholder status line).
//     2. Process /proc/<pid>/cmdline (--model / -m / Codex -c model=...).
//     3. None found — returns nil so the UI shows "Default model" with explanation.
func (s *Server) convoFreshDefaultMeta(ctx context.Context, sess *term.Session, st *convoState) *convo.Meta {
	if st == nil || st.bind == nil || sess == nil || sess.Client() == nil {
		return nil
	}
	b := st.bind
	switch b.Agent {
	case "claude", "codex", "agy", "opencode", "devin":
	default:
		return nil
	}
	began := time.Now()
	if cached, ok := st.cachedFreshMeta(b, began); ok {
		return cached
	}
	fctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var out *convo.Meta
	out = s.resolveFreshScreenMeta(fctx, sess, b)
	// If the screen transiently failed to yield a model (e.g., user typed a
	// draft or opened a picker), prefer a previously confirmed/switched model
	// for this exact process over immutable startup argv (--model) or config
	// defaults so an explicit switch is never overwritten by the old --model.
	if out == nil || out.Model == "" {
		if fb := st.fallbackFreshKnown(b); fb != nil && fb.Model != "" && (st.hasSwitchedFreshModel(b) || fb.ModelSource == "screen") {
			if out == nil {
				out = fb
			} else {
				out.Model, out.ModelSource = fb.Model, fb.ModelSource
				if out.Effort == "" {
					out.Effort = fb.Effort
				}
				if out.Mode == "" {
					out.Mode = fb.Mode
				}
			}
		}
	}
	if out == nil || out.Model == "" {
		if pm := s.readFreshProcModel(fctx, sess, b); pm != nil {
			if out == nil {
				out = pm
			} else {
				out.Model, out.ModelSource = pm.Model, pm.ModelSource
				if out.Effort == "" {
					out.Effort = pm.Effort
				}
			}
		}
	}
	if b.Agent == "opencode" && (out == nil || out.Model == "") {
		if model := strings.TrimSpace(s.readOpenCodeDefaultModel(fctx, sess, b.cwd)); model != "" {
			if out == nil {
				out = &convo.Meta{Model: model}
			} else {
				out.Model = model
			}
		}
	}
	if out == nil {
		out = st.fallbackFreshKnown(b)
	} else if out.Model == "" {
		if fb := st.fallbackFreshKnown(b); fb != nil && fb.Model != "" {
			out.Model, out.ModelSource = fb.Model, fb.ModelSource
			if out.Effort == "" {
				out.Effort = fb.Effort
			}
		}
	}
	if b.Agent == "opencode" && out != nil && out.Model != "" && out.ModelName == "" {
		if dn := s.ocModelDisplayName(fctx, sess.HostID, out.Model); dn != "" {
			cp := *out
			cp.ModelName = dn
			out = &cp
		}
	}
	st.setFreshMeta(b, began, out)
	return out
}

func (s *Server) convoFreshStatusInteractive(ctx context.Context, sess *term.Session, b *convoBind, interactive bool) string {
	status, _, _ := s.convoFreshSessionInfo(ctx, sess, b, interactive)
	return status
}

func (s *Server) convoFreshSessionInfo(ctx context.Context, sess *term.Session, b *convoBind, interactive bool) (status, sessionName string, matched bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var await time.Duration
	if interactive {
		await = 2 * time.Second
	}
	res, err := sshx.Exec(ctx, sess.Client(), freshStatusCommand(b.PID), 64<<10, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})
	if err != nil {
		s.recordCorraldHintSessionError(sess, HintOpStatus, err)
		return "", "", false
	}
	return procSessionInfoOf(res.Out, b)
}

func freshStatusCommand(pid int64) string {
	script := claudeConfigDirSh + `claude_cfg_dir "/proc/$1"
head -c 65536 "$clcfg/sessions/$1.json"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + strconv.FormatInt(pid, 10)
}

// shellWord: the word told the page for a status: "shell" (a shell of
// Claude Code's own running, its turn over) is "busy", as before: one typed
// with "!" may run beside what it left in the background, and what is
// pressed or sent goes by the host's own word (the gates: "idle" only), so
// none is said idle that the host would refuse as at work. What it left in
// the background is told beside (bg_cmds), for the page to say.
func shellWord(status string) string {
	if status == "shell" {
		return "busy"
	}
	return status
}

// herdrProcStatus filters Claude Code's session-file status for a herdr pane:
// "waiting:*" (prompts/dialogs), "busy" (when herdr lags), and "idle" pass
// through; "shell" (turn over, background command running) does not.
func herdrProcStatus(status string) string {
	if status == "busy" || status == "idle" || strings.HasPrefix(status, "waiting:") {
		return status
	}
	return ""
}

// runningSigOf builds a compact signature of currently running background items
// so apiConversation can nudge cmdProber when background work starts or ends.
func runningSigOf(items []convo.Running) string {
	if len(items) == 0 {
		return ""
	}
	ids := make([]string, len(items))
	for i, r := range items {
		ids[i] = r.Kind + ":" + r.ID
	}
	slices.Sort(ids)
	return strings.Join(ids, ",")
}

// clipUTF8Bytes truncates s to at most maxBytes bytes on a UTF-8 character
// boundary so no multi-byte rune is split.
func clipUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := 0
	for i, r := range s {
		w := utf8.RuneLen(r)
		if w < 0 {
			w = 1
		}
		if i+w > maxBytes {
			break
		}
		end = i + w
	}
	return s[:end]
}

// sanitizeClaudeSessionName trims and strips control characters from Claude
// Code's sessions/<pid>.json "name" field, clipping to at most 200 UTF-8 bytes.
func sanitizeClaudeSessionName(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s))
	if s == "" {
		return ""
	}
	return clipUTF8Bytes(s, 200)
}

// procStatusOf: what the session file b says, if it is of the process and
// session bound (another's under a reused pid says nothing).
func procStatusOf(b []byte, bind *convoBind) string {
	status, _, _ := procSessionInfoOf(b, bind)
	return status
}

// procSessionInfoOf parses status and Claude Code's optional session message
// name from sessions/<pid>.json when it matches bind.Session and bind.Start.
// A non-string "name" value is ignored without invalidating status parsing.
func procSessionInfoOf(b []byte, bind *convoBind) (status, sessionName string, matched bool) {
	if bind == nil {
		return "", "", false
	}
	var f struct {
		Status     string          `json:"status"`
		WaitingFor string          `json:"waitingFor"`
		SessionID  string          `json:"sessionId"`
		ProcStart  json.RawMessage `json:"procStart"`
		Name       json.RawMessage `json:"name"`
	}
	if json.Unmarshal(b, &f) != nil || f.SessionID != bind.Session || strings.Trim(string(f.ProcStart), `"`) != strconv.FormatInt(bind.Start, 10) {
		return "", "", false
	}
	if len(f.Name) > 0 {
		var rawName string
		if json.Unmarshal(f.Name, &rawName) == nil {
			sessionName = sanitizeClaudeSessionName(rawName)
		}
	}
	switch f.Status {
	case "busy", "idle":
		return f.Status, sessionName, true
	case "shell":
		// (Its turn over, a shell of its own running: one typed with "!",
		// or what it left in the background (a command run there). Said as
		// it is: busy where it is not told apart (see shellWord).)
		return "shell", sessionName, true
	case "waiting":
		// What for, as Claude Code 2.1.312 says it: "permission prompt",
		// "input needed" (a question), "sandbox request", "worker request",
		// "dialog open" (a picker, a dialog of its own); another, "other".
		switch f.WaitingFor {
		case "permission prompt", "input needed", "sandbox request", "worker request", "dialog open":
			return "waiting:" + f.WaitingFor, sessionName, true
		}
		return "waiting:other", sessionName, true
	}
	return "", sessionName, true
}

// convoSendCommand types a message into a pane, or presses keys there
// (keys: herdr's names or tmux's, by mode; then no text is read), checking
// right before that the process asked for (pid, its start in clock ticks) is
// still the one in front on its terminal, in that pane (its HERDR_PANE_ID or
// TMUX_PANE; in tmux also on that pane's terminal: an environment inherited
// by a program on another terminal is not enough), and still in the Claude
// Code session asked for (its session file: /clear or /resume start another
// in the same process). The gateway's own check came a moment before, and
// text and Enter reaching a shell would run as a command. The text is read
// whole first (its length in bytes must be as said: a cut short input types
// nothing) and goes in as one bracketed paste, so its newlines and tabs are
// text, not keys: herdr types it as given (the markers included, for the
// program in front, which asked for them), tmux wraps it when the program
// asked (paste-buffer -p, its newlines kept with -r).
//
// Enter goes a moment after the paste: one right on it was let go by Claude
// Code at times (a pasted path to a picture, being looked at), the words left
// in its input and the next message typed on after them, the two sent as one.
//
// One at a time to a pane on the host too (messages and keys alike), where
// flock and the user's own XDG_RUNTIME_DIR are there (a lock the kernel lets
// go of with the script: the gateway may give up on a send whose script goes
// on; not in a folder others can write to, as /tmp), tried for 10 seconds
// (-n: BusyBox's has no -w). Without them, the gateway's turn is what there is.
//
// Exits 3: not that agent in front in that pane now (or, tmux, the pane is
// not in this session); 4: nothing typed; 5: the text typed, not Enter; 6:
// typing failed part way, or may have (so does a signal once typing began);
// 7: the pane's lock was not had in time (nothing typed); 8: the screen
// asked for could not be read. With read (lines, to 60), the last lines of
// the pane's screen are printed a moment after the keys or the text (what
// they changed); keys none (not nil): the screen only. Fixed script; the
// mode, the validated tmux session name, pane id, pid, start, Claude session
// id, length, the herdr socket (from discovery) and keys of a fixed set
// (convoKeys) are its arguments, the text its input.
func convoSendCommand(mode, session, pane, socket string, pid, start int64, sid string, length int, keys []string, read int) string {
	return convoGatedCommand("", mode, session, pane, socket, pid, start, sid, length, keys, read)
}

// convoGatedCommand is convoSendCommand with a gate (see the script): ""
// none; "free", not while Claude Code waits; "idle", only while it is idle
// (exit 12 where it is not); "dialog", only while it has a dialog of its own
// open, not a question (exit 9 where it has not); "reply:<sha256 of the
// screen answered>", only while it waits for an answer, on that screen.
func convoGatedCommand(gate, mode, session, pane, socket string, pid, start int64, sid string, length int, keys []string, read int) string {
	n := strconv.Itoa(length)
	if keys != nil {
		n = "keys"
	}
	return convoGated(gate, mode, session, pane, socket, pid, start, sid, n, keys, read)
}

// convoGatedPasteCommand: convoGatedCommand for a message pasted in parts,
// each on its own, in turn (parts: their lengths in bytes, all of it).
func convoGatedPasteCommand(gate, mode, session, pane, socket string, pid, start int64, sid string, parts []int, read int) string {
	ns := make([]string, len(parts))
	for i, n := range parts {
		ns[i] = strconv.Itoa(n)
	}
	return convoGated(gate, mode, session, pane, socket, pid, start, sid, strings.Join(ns, "+"), nil, read)
}

// convoGatedQueueCommand: convoGatedCommand (or its paste in parts) for a
// message to Codex queued after its turn: Tab in Enter's place.
func convoGatedQueueCommand(gate, mode, session, pane, socket string, pid, start int64, sid string, length int, parts []int, read int) string {
	n := strconv.Itoa(length)
	if parts != nil {
		ns := make([]string, len(parts))
		for i, x := range parts {
			ns[i] = strconv.Itoa(x)
		}
		n = strings.Join(ns, "+")
	}
	return convoGated(gate, mode, session, pane, socket, pid, start, sid, n+"~", nil, read)
}

// convoGatedImmediateCommand: convoGatedCommand for a message to Antigravity
// CLI (agy) submitted with Alt+M ("opposite of Queued Messages setting", i.e.
// Send Immediately while in default Queue mode) instead of Enter.
func convoGatedImmediateCommand(gate, mode, session, pane, socket string, pid, start int64, sid string, length int, read int) string {
	return convoGated(gate, mode, session, pane, socket, pid, start, sid, strconv.Itoa(length)+"!", nil, read)
}

// convoGatedFillCommand: convoGatedCommand for a text only pasted, no Enter
// after it (a prompt's row to write in: see Fill).
func convoGatedFillCommand(gate, mode, session, pane, socket string, pid, start int64, sid string, length int, read int) string {
	return convoGated(gate, mode, session, pane, socket, pid, start, sid, strconv.Itoa(length)+"-", nil, read)
}

// convoGatedPicCommand: convoGatedCommand for a Claude Code message that
// contains a standalone picture path (hasPicturePath). Claude Code reads the
// image file before replacing the path with "[Image #N]", so boxbefore() must
// not pre-seed b1 from a matching greyed-out suggestion and taken() must not
// treat "[Image #N]..." as already sent.
func convoGatedPicCommand(gate, mode, session, pane, socket string, pid, start int64, sid string, length int, read int) string {
	return convoGated(gate, mode, session, pane, socket, pid, start, sid, strconv.Itoa(length)+"@", nil, read)
}

// convoSystemRunBase is the parent of per-uid runtime directories ("/run/user"
// in production; overridable in tests so tests never depend on or write to the
// host's /run/user/<uid>).
var convoSystemRunBase = "/run/user"

func convoGated(gate, mode, session, pane, socket string, pid, start int64, sid, n string, keys []string, read int) string {
	var id tmuxTargetID
	if mode == "tmux" && tmuxSessionIDRE.MatchString(session) {
		id.SessionID = session
	}
	return convoGatedWithTmux(gate, mode, session, pane, socket, pid, start, sid, n, keys, read, id)
}

// tmuxPaneLockSocketTag returns "-<12hex>" for a custom tmux socket (so panes
// sharing "%N" across different tmux servers do not share a send lock) and ""
// for non-tmux modes or the default tmux socket. Mirrors
// internal/corrald/agent/pane_lock.go tmuxPaneLockSocketTag byte-for-byte.
func tmuxPaneLockSocketTag(mode, sock string) string {
	if mode != "tmux" || isDefaultTmuxSocketPath(sock) {
		return ""
	}
	sum := sha256.Sum256([]byte(sock))
	return "-" + hex.EncodeToString(sum[:6])
}

var claudeHostInstIDRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// claudeHostInstance carries the bound Claude Code main-session tool_use ID
// and non-symlink JSONL log path for atomic host-side verification inside the
// remote convoGated shell script right before sending keys or text.
type claudeHostInstance struct {
	ID      string
	LogPath string
	V2      bool
}

func (c claudeHostInstance) valid() bool {
	if !claudeHostInstIDRe.MatchString(c.ID) {
		return false
	}
	if _, isSub := convo.ParseReleasedSubagentInstanceID(c.ID); isSub {
		return false
	}
	if strings.TrimSpace(c.LogPath) == "" || strings.ContainsAny(c.LogPath, "\r\n\x00") {
		return false
	}
	return true
}

func convoGatedWithTmux(gate, mode, session, pane, socket string, pid, start int64, sid, n string, keys []string, read int, id tmuxTargetID) string {
	return convoGatedWithTmuxAndInstance(gate, mode, session, pane, socket, pid, start, sid, n, keys, read, id, claudeHostInstance{})
}

func convoGatedWithTmuxAndInstance(gate, mode, session, pane, socket string, pid, start int64, sid, n string, keys []string, read int, id tmuxTargetID, inst claudeHostInstance) string {
	id = sanitizeTmuxTarget(id)
	if !inst.valid() {
		inst = claudeHostInstance{}
	}
	if mode == "tmux" && id.SessionID == "" && tmuxSessionIDRE.MatchString(session) {
		id.SessionID = session
	}
	lockSockTag := tmuxPaneLockSocketTag(mode, id.SocketPath)
	v2Flag := ""
	if inst.V2 {
		v2Flag = "1"
	}
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
tsessid=` + sshx.QuoteShell(id.SessionID) + ` tsrvpid=` + sshx.QuoteShell(id.ServerPID) + ` tsock=` + sshx.QuoteShell(id.SocketPath) + ` v2=` + v2Flag + `
mode=$1 sess=$2 p=$3 pid=$4 start=$5 len=$6 sock=$7 sid=$8 rd=$9
shift 9
gate=$1 instid=$2 instlog=$3
shift 3
if [ "$mode" = tmux ]; then unset TMUX TMUX_PANE; fi
` + tmuxCmdHelperSh + `
_tmux_live_pid=
check_tmux_pane() {
  [ "$mode" = tmux ] || return 0
  [ -n "$tsessid" ] || return 1
  _ti=$(tcmd display-message -p -t "$p" '#{pid} #{session_id} #{pane_id}' 2>/dev/null 9>&- | head -c 160 | tr -d '\n')
  [ -n "$_ti" ] || return 1
  _gpid=${_ti%% *}; _tr=${_ti#* }
  [ "$_tr" != "$_ti" ] || return 1
  _gsid=${_tr%% *}; _gp=${_tr#* }
  [ "$_gp" != "$_tr" ] || return 1
  [ -z "$tsrvpid" ] || [ "$_gpid" = "$tsrvpid" ] || return 1
  [ "$_gsid" = "$tsessid" ] && [ "$_gp" = "$p" ] || return 1
  _tmux_live_pid=$_gpid
}
front_or_exit() {
  front
  _frc=$?
  [ "$_frc" -eq 0 ] && return 0
  [ "$_frc" -eq 22 ] && exit 22
  exit "$1"
}
# (Codex's gates, "cfree" and "creply:…": whether it waits is said by its
# terminal's title, not by a session file of Claude Code's.)
cx=
# ("cscreen:…": a command of Codex's, not while it waits, on the screen
# read, its input seen empty there.)
case $gate in cfree|creply:*|cscreen:*) cx=1 gate=${gate#c} ;; esac
# ("preply:…": Codex's "Implement this plan?", which its title does not
# say it waits on: the screen read just before by the gateway and found
# that question, its digest the one answered — checked here as any reply's.)
cxplan=
case $gate in preply:*) cx=1 cxplan=1 gate=${gate#p} ;; esac
# ("ofree:<sha256>": a message to OpenCode 2, as "free" — not while it asks
# for an answer, which takes its input's place; nor onto words in its input:
# its input as the gateway saw it empty, its digest, the same here.)
oc=
ocreply=
case $gate in
  ofree:*) oc=${gate#ofree:} gate=free ;;
  oreply:*) ocreply=1 gate=${gate#o} ;;
esac
# ("afree:<sha256>": a message or command to agy — input box present and
# unchanged; "abox:<sha256>": send/clear an unsent draft in agy's input box —
# box present, non-empty, and unchanged; "amode:<sha256>": input box present
# and unchanged for Shift+Tab; "asurvey:<16-hex>": explicit '0' dismiss of
# ProactiveFeedbackModel; "atrust:<16-hex>:<trust|exit>": startup trust;
# "astop": strict positive-evidence interrupt; "aescp[:<digest>]": close
# non-input panel via Esc only while still non-input, non-working, non-approval;
# "areply:*" is disabled.)
agy= agy_q= agyreply= agy_tact=
case $gate in
  afree:*) agy=${gate#afree:} gate=free ;;
  abox:*) agy=${gate#abox:} gate=abox ;;
  amode) exit 4 ;;
  amode:*) agy=${gate#amode:} gate=amode ;;
  asurvey:*) agy=${gate#asurvey:} gate=asurvey ;;
  atrust:*) _tr=${gate#atrust:}; agy=${_tr%%:*}; agy_tact=${_tr#*:}; [ "$agy_tact" != "$_tr" ] || exit 4; case $agy_tact in trust|exit) ;; *) exit 4 ;; esac; gate=atrust ;;
  astop) agy=stop gate=astop ;;
  aescp) agy=escp gate=aescp ;;
  aescp:*) agy=${gate#aescp:} gate=aescp ;;
  asendnow:*) _ar=${gate#asendnow:}; agy=${_ar%%:*}; agy_q=${_ar#*:}; [ "$agy_q" = "$_ar" ] && agy_q=; gate=asendnow ;;
  areplyv2:*) agyreply=1 gate=reply:${gate#areplyv2:} ;;
  areply:*) exit 28 ;;
esac
# ("dfree:<sha256>": a message to Devin — input box present and unchanged;
# "dreply:*" is disabled — approvals must be handled in the terminal.)
dv= dvwant=
case $gate in
  dfree:*) dv=${gate#dfree:} gate=free ;;
  dreply:*) exit 28 ;;
esac
case $rd in ''|*[!0-9]*) rd=0;; esac
# (A message to Codex queued after its turn, its length ending "~": Tab in
# Enter's place — Codex's own "tab to queue message", sent once its turn
# is over, not into it.)
tabsend=
case $len in *~)
  tabsend=1 len=${len%"~"} # (quoted: a bare ~ there is the home folder)
  case $len in ''|*[!0-9+]*) exit 4;; esac ;;
esac
# (A message to Antigravity CLI submitted immediately, its length ending "!":
# Alt+M in Enter's place — agy 1.4.0's "opposite of Queued Messages setting".)
altmsend=
case $len in *!)
  altmsend=1 len=${len%!}
  case $len in ''|*[!0-9]*) exit 4;; esac ;;
esac
# (A message in parts, its length "12+5+30": each part pasted on its own,
# in turn — a picture's path alone, so that Codex takes it for a picture.
# The whole, as one, checked as ever.)
parts=
case $len in *+*)
  case $len in *[!0-9+]*|+*|*+|*++*) exit 4;; esac
  parts=$len n=0
  IFS=+; for x in $parts; do
    case $x in 0*|????????*) unset IFS; exit 4;; esac # (none empty, none over 9999999: no sum run over — review505)
    n=$((n + x))
  done; unset IFS
  len=$n ;;
esac
# (A text only pasted, its length "12-": no Enter after it, the screen read —
# a row of a prompt's to write in, the page pressing Enter once it has
# looked. plans/5-claude-own-words.md)
noenter=
case $len in *-)
  noenter=1 len=${len%-}
  case $len in ''|*[!0-9]*) exit 4;; esac ;;
esac
# (A Claude Code message containing a standalone picture path, its length "12@":
# Claude Code loads the image into "[Image #N]" asynchronously before accepting
# Enter, so boxbefore() must not short-circuit pasted() and taken() must keep
# treating "[Image #N]" in the box as unsent.)
haspic=
case $len in *@)
  haspic=1 len=${len%@}
  case $len in ''|*[!0-9]*) exit 4;; esac ;;
esac
# (What the pane shows after, its last rd lines but blank ones at the end.)
# (Not read, it exits 8: no screen is not an empty one.)
screen() {
  [ "$rd" -gt 0 ] || return 0
  if [ "$kind" = agy ] || [ -n "$agy" ]; then sleep 0.12 2>/dev/null || sleep 1; else sleep 0.7; fi
  if [ "$mode" = tmux ]; then
    check_tmux_pane || exit 22
    s=$(tcmd capture-pane -p -t "$p" 2>/dev/null 9>&-) || exit 8
    check_tmux_pane || exit 22
  elif [ "$kind" = agy ]; then s=$(` + herdrTailSh(`"$p"`, false) + `) || exit 8
  else s=$(HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible 2>/dev/null 9>&-) || exit 8; fi
  printf '%s\n' "$s" | awk -v n="$rd" '{ a[NR] = $0 } NF { last = NR } END { for (i = last - n + 1; i <= last; i++) if (i > 0) print a[i] }'
}
# Who has Claude Code's input box (convo_view.go): $1 after (1: the box
# holds a text of ours, its line not read). Not read: or=0, o=none — nothing typed.
owner() {
  os= or=0
  # (A read that failed is no screen, whatever it printed: os empty — review561.)
  if [ "$mode" = tmux ]; then
    check_tmux_pane || exit 22
    os=$(tcmd capture-pane -p -t "$p" 2>/dev/null 9>&-) || { os=; o=none; return 0; }
    check_tmux_pane || exit 22
  else os=$(HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible 2>/dev/null 9>&-) || { os=; o=none; return 0; }; fi
  or=1
  _oa=$1 _oh=0
  if [ "$1" = 1 ] && [ "${cmd1:-}" = '!' ] && [ -n "${f:-}" ] && [ -f "$f" ]; then
    _oh=1
    set -- "$f" -
  else
    set --
  fi
  o=$(printf '%s\n' "$os" | awk -v after="$_oa" -v haswant="$_oh" 'OWNERAWK' "$@" 2>/dev/null) || o=none
}
# (Claude Code's own: a text typed only where its input box is plainly the
# conversation's — not a subagent's shown in front, nor a list holding the
# keys. $1: what the box holds is ours (1: not read — keys, as an Enter
# again, go after a text of ours; or the text just pasted). $2: typed
# already. Not typed: 13 a subagent's, 14 a list's, 15 no box seen, 19
# screen unreadable; typed (Enter held back): 16, as is the agent no longer
# the one in front.)
owned() {
  [ "$kind" = claude ] && [ -z "$cx" ] || return 0
  case $gate in free|enter|idle|stop|box:*|rawbox:*) ;; *) return 0;; esac
  if [ "$2" = 1 ]; then front_or_exit 16; fi
  owner "$1"
  [ "$o" = main ] && return 0
  # (Stop: where no box is seen — a dialog of its own — Escape as ever; not
  # where the screen was not read, nor where a list of agents shows a
  # subagent's conversation in front — review559.)
  if [ "$gate" = stop ] && [ "$o" = none ]; then
    [ "$or" = 1 ] || exit 19
    [ -n "$os" ] || exit 15
    printf '%s\n' "$os" | awk '/^[ \t]*(❯[ \t]+)?◯ main[ \t]*$/ { f = 1 } END { exit !f }' && exit 13
    return 0
  fi
  [ "$2" = 1 ] && exit 16
  [ "$or" = 1 ] || exit 19
  case $o in subagent) exit 13;; list|sessions) exit 14;; *) exit 15;; esac
}
b=corral-send-$$ typing=0 partdir= f=
trap 'rm -f "$f"; [ -n "${lk:-}" ] && rm -f "$lk"; [ -n "${lk2:-}" ] && rm -f "$lk2"; [ -n "$partdir" ] && rm -rf "$partdir"; [ "$mode" = tmux ] && tcmd delete-buffer -b "$b" 2>/dev/null 9>&-' EXIT
trap '[ "$typing" = 1 ] && exit 6; exit 4' HUP INT TERM
f=$(mktemp) || exit 4
if [ "$len" != keys ]; then cat >"$f" || exit 4; fi
_lname="corral-send-$(printf '%s' "$mode-$p" | tr -c 'A-Za-z0-9-' _)` + lockSockTag + `"
_u=$(id -u 2>/dev/null)
_d1= _d2=
if [ -n "$_u" ]; then _d1=` + sshx.QuoteShell(convoSystemRunBase) + `"/$_u"; fi
if [ -n "${HOME:-}" ]; then _d2="$HOME/.local/state/corral/run"; fi
_locked=0 _n=0
_lock_one() {
  _dir=$1 _fd=$2
  while [ -n "$_dir" ] && [ -d "$_dir" ] && [ ! -L "$_dir" ] && [ -O "$_dir" ]; do
    [ "$_n" -ge 100 ] && exit 7
    _lf="$_dir/$_lname"
    [ ! -L "$_lf" ] || return 0
    if [ -e "$_lf" ]; then
      [ -f "$_lf" ] && [ -O "$_lf" ] || return 0
    fi
    exec 7>&2 2>/dev/null
    if [ "$_fd" = 9 ]; then command exec 9<>"$_lf"; else command exec 8<>"$_lf"; fi
    _rc=$?
    exec 2>&7 7>&-
    if [ "$_rc" -ne 0 ]; then
      return 0
    fi
    if [ ! -f "/proc/self/fd/$_fd" ] || [ ! -O "/proc/self/fd/$_fd" ]; then
      if [ "$_fd" = 9 ]; then exec 9<&- 2>/dev/null || true; else exec 8<&- 2>/dev/null || true; fi
      return 0
    fi
    while ! flock -n "$_fd"; do
      [ "$_n" -ge 100 ] && exit 7
      if sleep 0.1 2>/dev/null; then _n=$((_n + 1)); else sleep 1; _n=$((_n + 10)); fi
    done
    if [ ! -L "$_lf" ] && [ -f "$_lf" ] && [ -O "$_lf" ] && [ "$_lf" -ef "/proc/self/fd/$_fd" ]; then
      _locked=$((_locked + 1))
      return 0
    fi
    if [ "$_fd" = 9 ]; then exec 9<&- 2>/dev/null || true; else exec 8<&- 2>/dev/null || true; fi
    _n=$((_n + 1))
  done
  return 0
}
if command -v flock >/dev/null 2>&1; then
  if [ -n "$_d1" ] && [ -d "$_d1" ] && [ ! -L "$_d1" ] && [ -O "$_d1" ]; then
    _lock_one "$_d1" 9
  fi
  if [ -n "$_d2" ] && [ -d "$_d2" ] && [ ! -L "$_d2" ] && [ -O "$_d2" ]; then
    if [ -z "$_d1" ] || [ ! "$_d1" -ef "$_d2" ]; then
      _lock_one "$_d2" 8
    fi
  fi
  if [ "$_locked" -eq 0 ] && [ -n "$_d1" ] && [ -d "$_d1" ] && [ ! -L "$_d1" ] && [ -O "$_d1" ]; then
    _lock_one "$_d1" 9
  fi
  if [ "$_locked" -eq 0 ] && [ -n "${XDG_RUNTIME_DIR:-}" ] && [ -d "$XDG_RUNTIME_DIR" ] && [ ! -L "$XDG_RUNTIME_DIR" ] && [ -O "$XDG_RUNTIME_DIR" ]; then
    _lock_one "$XDG_RUNTIME_DIR" 9
  fi
fi
[ "$len" = keys ] || [ "$(wc -c <"$f" | tr -d ' ')" = "$len" ] || exit 4
# (The first letter of what is to be typed: a command of Claude Code's own
# begins with it, and its list of commands then takes the screen.)
cmd1=
[ "$len" = keys ] || cmd1=$(head -c 1 "$f" 2>/dev/null)
# (In parts: each cut out before anything is typed — into a folder of its
# own, as private as mktemp's file — and its length checked: one not read
# whole types nothing, rather than half a message and Enter — review505.)
if [ -n "$parts" ]; then
  partdir=$(mktemp -d) || exit 4 # (not "fd": front() goes through /proc/…/fd with that name — review506)
  at=0 np=0
  IFS=+; set -- $parts; unset IFS
  for x in "$@"; do
    np=$((np + 1))
    tail -c +$((at + 1)) "$f" | head -c "$x" >"$partdir/$np" || exit 4
    [ "$(wc -c <"$partdir/$np" | tr -d ' ')" = "$x" ] || exit 4
    at=$((at + x))
  done
fi
` + codexFdsSh + agyFdsSh + devinFdsSh + claudeConfigDirSh + `
front() {
  if [ "$mode" = tmux ]; then check_tmux_pane || return 22; fi
  stat=$(tr '\n' ' ' <"/proc/$pid/stat" 2>/dev/null) || return 1
  rest=${stat##*) }
  [ "$(printf '%s' "$rest" | cut -d' ' -f20)" = "$start" ] || return 1
  pgrp=$(printf '%s' "$rest" | cut -d' ' -f3); tpgid=$(printf '%s' "$rest" | cut -d' ' -f6)
  [ -n "$pgrp" ] && [ "$pgrp" = "$tpgid" ] || return 1
  if [ "$mode" = tmux ]; then k=TMUX_PANE; else k=HERDR_PANE_ID; fi
  _evnl='
'
  _ev=$(tr '\0\n' '\n\001' <"/proc/$pid/environ" 2>/dev/null | grep -E "^($k|TMUX|CLAUDE_CONFIG_DIR)=")
  case "$_evnl$_ev$_evnl" in *"$_evnl$k=$p$_evnl"*) ;; *) return 1;; esac
  if [ "$mode" = tmux ]; then
    case "$_evnl$_ev$_evnl" in
    *"${_evnl}TMUX="*)
      _tval="$_evnl$_ev$_evnl"
      _tval=${_tval#*"${_evnl}TMUX="}
      _tval=${_tval%%"$_evnl"*}
      _trest=${_tval#*,}
      if [ "$_trest" != "$_tval" ]; then
        _tsrv=${_trest%%,*}
        [ -z "$_tsrv" ] || [ "$_tsrv" = "$_tmux_live_pid" ] || return 1
      fi ;;
    esac
  fi
  if [ -z "${clcfg:-}" ]; then
    clcfg="$HOME/.claude"
    case "$_evnl$_ev$_evnl" in
    *"${_evnl}CLAUDE_CONFIG_DIR="*)
      _clraw="$_evnl$_ev$_evnl"
      _clraw=${_clraw#*"${_evnl}CLAUDE_CONFIG_DIR="}
      _clraw=${_clraw%%"$_evnl"*}
      if [ -n "$_clraw" ]; then
        [ -n "${_clsoh:-}" ] || _clsoh=$(printf '\001')
        case $_clraw in
        *"$_clsoh"*) ;;
        /*) clcfg=$_clraw ;;
        *)
          _clcwd=$(readlink "/proc/$pid/cwd" 2>/dev/null)
          case $_clcwd in /*) clcfg="$_clcwd/$_clraw" ;; esac ;;
        esac
        if [ "$clcfg" != "$HOME/.claude" ] && [ -d "$clcfg" ]; then
          _clabs=$(cd -- "$clcfg" 2>/dev/null && pwd -P) && [ -n "$_clabs" ] && clcfg=$_clabs
        fi
      fi ;;
    esac
    while [ "$clcfg" != / ] && [ "${clcfg%/}" != "$clcfg" ]; do clcfg=${clcfg%/}; done
  fi
  kind=claude
  if [ "$(head -c 16 "/proc/$pid/comm" 2>/dev/null)" = codex ]; then
    kind=codex
    # (Codex, not run with exec (its arguments, its log's head): the
    # session's log is the one it has open and wrote last, as locating chose it.)
    cs=$(tr '\0' '\001' <"/proc/$pid/cmdline" 2>/dev/null | awk -v want=sub '` + codexArgsAwk + `')
    case $cs in exec|e|exec-server|review|apply|a|login|logout|mcp|mcp-server|app-server|completion|sandbox|debug|cloud|features) return 1;; esac
    codex_fds "/proc/$pid"
    lg=$cxlog any=$cxany
    # (Its log not begun yet (codex_fds: just started, or begun anew): the
    # session asked for is the one its writer lock names, none other. The
    # zero id: one with no log open, nor lock, anywhere, run with no
    # subcommand, as it was located.)
    # (A lock just taken, its log not open — a subagent's a moment, or a
    # conversation begun anew: not told which yet, nothing typed.)
    [ -z "$cxnew" ] || return 1
    if [ -n "$cxpend" ]; then
      case $cs in ''|resume|fork) ;; *) return 1;; esac
      # (Or the zero id, as one just started was located before its lock
      # was two seconds old: with no log open at all, the one conversation.)
      [ "$sid" = "$cxpend" ] || { [ "$sid" = 00000000-0000-0000-0000-000000000000 ] && [ -z "$any" ]; } || return 1
    elif [ "$sid" = 00000000-0000-0000-0000-000000000000 ]; then
      [ -z "$cs" ] && [ -z "$any" ] || return 1
    elif [ -z "$lg" ]; then
      # (None of its own: its app-server daemon keeps it. That log is of
      # this session and was begun where this process runs, as locating
      # found it.)
      # (Whose conversation it is was told when it was read, by where and
      # when it began; here only that it is still one a Codex of ours runs.)
      case $cs in ''|resume|fork) ;; *) return 1;; esac
      held=
      codex_home "/proc/$pid"; ownh=$cxhome
      # (The logs held open under it, by a process of the user's, found in
      # one pass — not a process started for every process and every file
      # it holds, seconds a check on a busy host; then whether the one that
      # holds it is a Codex.)
      # (A find without -lname — BusyBox's, say — each process as before.)
      if find /proc/self/fd -maxdepth 1 -lname / >/dev/null 2>&1; then
        # (Its folder as find's pattern: what a pattern takes for its own — [ ] * ? \ — as itself.)
        ownp=$(printf '%s' "$ownh" | sed 's/[][*?\\]/\\&/g')
        for hf in $(find /proc/[0-9]*/fd -maxdepth 1 -user "$(id -u)" -lname "$ownp/sessions/*/rollout-*.jsonl" 2>/dev/null); do
          l=$(readlink "$hf" 2>/dev/null) || continue
          codex_log_sid "$l"; [ "$cxid" = "$sid" ] || continue
          hp=${hf#/proc/}; hp=${hp%%/*}
          { IFS= read -r hc <"/proc/$hp/comm"; } 2>/dev/null && [ "$hc" = codex ] && { held=1; break; }
        done
      else
        for dd in /proc/[0-9]*; do
          [ -O "$dd" ] && [ "$(head -c 16 "$dd/comm" 2>/dev/null)" = codex ] || continue
          for fd in "$dd"/fd/*; do
            l=$(readlink "$fd" 2>/dev/null) || continue
            case $l in "$ownh"/sessions/*/rollout-*.jsonl)
              codex_log_sid "$l"; [ "$cxid" = "$sid" ] && { held=1; break; };; esac
          done
          [ -n "$held" ] && break
        done
      fi
      [ -n "$held" ] || return 1
    else
      codex_log_sid "$lg"; [ "$cxid" = "$sid" ] || return 1
      [ -z "$cs" ] && head -c 4096 "$lg" 2>/dev/null | grep -q '"originator": *"codex_exec"' && return 1
    fi
  elif [ "$(head -c 16 "/proc/$pid/comm" 2>/dev/null)" = opencode ]; then
    kind=opencode
    # (OpenCode, not one that does not converse. Which of its sessions it
    # is at was told when it was read: it keeps no file to ask here.)
    cs=$(tr '\0' '\001' <"/proc/$pid/cmdline" 2>/dev/null | awk 'BEGIN { RS = "\001" } NR == 1 { next } skip { skip = 0; next } /^--$/ { exit }
      /^(-[msp]|--(model|session|prompt|agent|port|hostname|log-level|mdns-domain|cors|server|completions))$/ { skip = 1; next }
      /^(run|serve|web|acp|mcp|auth|agent|upgrade|update|uninstall|models|stats|export|import|github|pr|debug|session|completion|generate|attach|api|plugin|service|reload|pair)$/ { print; exit }')
    case $cs in run|serve|web|acp|mcp|auth|agent|upgrade|update|uninstall|models|stats|export|import|github|pr|debug|session|completion|generate|attach|api|plugin|service|reload|pair) return 1;; esac
  elif [ "$(head -c 16 "/proc/$pid/comm" 2>/dev/null)" = agy ]; then
    kind=agy
    [ -n "$(agy_noninter "$pid")" ] && return 1
    if [ "$sid" = 00000000-0000-0000-0000-000000000000 ]; then
      agy_fds "/proc/$pid"
      [ -z "$agysid" ] || return 1
    else
      agy_fds "/proc/$pid" "$sid"
      [ "$agysid" = "$(printf '%s' "$sid" | tr 'A-F' 'a-f')" ] || return 1
    fi
  elif [ "$(head -c 16 "/proc/$pid/comm" 2>/dev/null)" = devin ]; then
    kind=devin
    [ -n "$(dv_inter "$pid")" ] || return 1
    if [ "$sid" != 00000000-0000-0000-0000-000000000000 ]; then
      case $sid in ''|*[!a-z0-9-]*) return 1;; esac
    fi
    _dvs= _dvn=0 _dvnl='
'
    for _kd in /proc/[0-9]*; do
      [ "$_kd" = "/proc/$pid" ] && continue
      [ -O "$_kd" ] && [ "$(head -c 16 "$_kd/comm" 2>/dev/null)" = devin ] || continue
      _ks=$(tr '\n' ' ' <"$_kd/stat" 2>/dev/null) || continue
      _kr=${_ks##*) }
      [ "$(printf '%s' "$_kr" | cut -d' ' -f2)" = "$pid" ] || continue
      nl=$_dvnl dv_fds "$_kd"
      [ -n "$dvsid" ] || continue
      if [ "$_dvs" != "$dvsid" ]; then _dvs=$dvsid _dvn=$((_dvn + 1)); fi
    done
    if [ "$sid" = 00000000-0000-0000-0000-000000000000 ]; then
      [ "$_dvn" = 0 ] || return 1
    else
      [ "$_dvn" = 1 ] && [ "$_dvs" = "$sid" ] || return 1
    fi
  else
    [ -n "${clcfg:-}" ] || claude_cfg_dir "/proc/$pid"
    c=$(head -c 65536 "$clcfg/sessions/$pid.json" 2>/dev/null | tr -d '\n')
    [ "$(printf '%s' "$c" | grep -o '"sessionId" *: *"[0-9a-fA-F-]*"' | head -n 1 | sed 's/.*"\([0-9a-fA-F-]*\)"$/\1/')" = "$sid" ] || return 1
  fi
  if [ "$mode" = tmux ]; then
    tty=$(tcmd display-message -p -t "$p" '#{pane_tty}' 2>/dev/null 9>&-)
    [ -n "$tty" ] && [ "$(readlink "/proc/$pid/fd/0" 2>/dev/null)" = "$tty" ] || return 1
  fi
}
front_or_exit 3
# The gate, by what Claude Code's session file says: a message not while it
# waits (for an answer, or with a dialog open: the message's Enter would go
# there), exit 9; an answer only while it waits for one (exit 9) and the
# pane's screen is still the one answered (its SHA-256 as the gateway read
# it; 10 where it is not, 11 where it cannot be told).
_ocbox_pipe() { OCBOXPIPE; }
_agybox_pipe() { AGYBOXPIPE; }
_agybox_hastext() { AGYBOXHASTEXTPIPE; }
_agybox_meta() { AGYBOXMETAPIPE; }
_agy_guard_pipe() { AGYSCREENGUARDPIPE; }
_agy_dig16_pipe() { AGYSCREENDIG16; }
_agy_trust_pipe() { AGYTRUSTPIPE; }
_agy_qdig_pipe() { AGYQDIGPIPE; }
_agy_read_ansi() {
  _agy_cap_ok=0
  ags= agy_raw=
  if [ "$mode" = tmux ]; then
    check_tmux_pane || exit 22
    ags=$(tcmd capture-pane -p -e -t "$p" 2>/dev/null 9>&-) || return 1
    check_tmux_pane || exit 22
    _agy_cap_ok=1
    [ -n "$ags" ] || return 1
  else
    ags=$(` + herdrTailSh(`"$p"`, true) + `) || return 1
    _agy_cap_ok=1
    [ -n "$ags" ] || return 1
  fi
  agy_raw=$ags
  return 0
}
_agy_read_box() {
  _agy_cap_ok=0
  ags= box= agy_chev= agy_lines=2 agy_raw= pcols=0
  if [ "$mode" = tmux ]; then
    check_tmux_pane || exit 22
    ags=$(tcmd capture-pane -p -e -t "$p" 2>/dev/null 9>&-) || return 1
    check_tmux_pane || exit 22
    _agy_cap_ok=1
    [ -n "$ags" ] || return 1
    pcols=$(tcmd display-message -p -t "$p" '#{pane_width}' 2>/dev/null 9>&-)
    case $pcols in ''|*[!0-9]*) pcols=0 ;; esac
  else
    ags=$(` + herdrTailSh(`"$p"`, true) + `) || return 1
    _agy_cap_ok=1
    [ -n "$ags" ] || return 1
    ` + herdrPaneColsSh(`"$p"`, "pcols") + `
  fi
  agy_raw=$ags
  box=$(printf '%s\n' "$ags" | _agybox_pipe 2>/dev/null)
  [ -n "$box" ] || return 0
  _am=$(printf '%s\n' "$box" | _agybox_meta 2>/dev/null)
  if [ -n "$_am" ]; then
    agy_chev=${_am%% *}
    agy_lines=${_am#* }
  fi
  return 0
}
# (waiting: what the file says now, its status and what for.)
waiting() {
  if [ -n "$ocreply" ] || [ -n "$agyreply" ]; then
    st=waiting wf="permission prompt"
    return 0
  fi
  if [ -n "$oc" ]; then
    # (Not read: "title-unread", which no text goes by, as Codex's.)
    st=title-unread wf=
    if [ "$mode" = tmux ]; then
      check_tmux_pane || exit 22
      ocs=$(tcmd capture-pane -p -t "$p" 2>/dev/null 9>&-) || return 0
      check_tmux_pane || exit 22
    else ocs=$(HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible 2>/dev/null 9>&-) || return 0; fi
    [ -n "$ocs" ] || return 0
    # (Its input there and as the gateway saw it: idle; there and changed:
    # draft — before the paste, words not ours (exit 17); after it, ours.
    # Not there: it asks something.)
    st=waiting
    [ -n "$(printf '%s\n' "$ocs" | _ocbox_pipe 2>/dev/null)" ] || return 0
    command -v sha256sum >/dev/null 2>&1 || { st=title-unread; return 0; }
    d=$(printf '%s\n' "$ocs" | _ocbox_pipe 2>/dev/null | sha256sum)
    if [ "${d%% *}" = "$oc" ]; then st=idle; else st=draft; fi
    return 0
  fi
  if [ -n "$agy" ]; then
    st=title-unread wf=
    _agy_read_box || return 0
    if [ "$gate" = astop ]; then
      if [ -n "$box" ]; then
        if [ "$agy_chev" = ':' ]; then st=dialog; return 0; fi
        _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe -v boxed=1 2>/dev/null)
        case $_ag in
          waiting) st=waiting ;;
          running) st=idle ;;
          *) st=dialog ;;
        esac
        return 0
      fi
      _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe 2>/dev/null)
      case $_ag in
        waiting) st=waiting ;;
        running) st=idle ;;
        *) st=dialog ;;
      esac
      return 0
    fi
    if [ "$gate" = aescp ]; then
      if [ -n "$box" ]; then st=draft; return 0; fi
      _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe 2>/dev/null)
      if [ "$_ag" = waiting ]; then st=waiting; return 0; fi
      if [ "$agy" != escp ]; then
        command -v sha256sum >/dev/null 2>&1 || { st=title-unread; return 0; }
        if [ "${#agy}" -eq 16 ]; then
          d=$(printf '%s\n' "$ags" | _agy_dig16_pipe)
          [ "$d" = "$agy" ] || { st=draft; return 0; }
        else
          d=$(printf '%s\n' "$ags" | LOOKDIGEST)
          [ "${d%% *}" = "$agy" ] || { st=draft; return 0; }
        fi
      fi
      if [ "$_ag" = dialog ]; then st=idle; else st=draft; fi
      return 0
    fi
    st=waiting
    [ -n "$box" ] || return 0
    _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe -v boxed=1 2>/dev/null)
    [ "$_ag" = waiting ] && return 0
    if [ "$gate" = asendnow ]; then
      if [ "$agy_chev" != '>' ] || printf '%s\n' "$box" | _agybox_hastext 2>/dev/null; then
        st=draft
        return 0
      fi
      command -v sha256sum >/dev/null 2>&1 || { st=title-unread; return 0; }
      d=$(printf '%s\n' "$box" | sha256sum)
      [ "${d%% *}" = "$agy" ] || { st=draft; return 0; }
      _qtxt=$(printf '%s\n' "$ags" | _agy_qdig_pipe 2>/dev/null) || { st=draft; return 0; }
      [ -n "$_qtxt" ] || { st=draft; return 0; }
      if [ -n "$agy_q" ]; then
        _qd=$(printf '%s\n' "$_qtxt" | sha256sum)
        [ "${_qd%% *}" = "$agy_q" ] || { st=draft; return 0; }
      fi
      st=idle
      return 0
    fi
    if [ "$gate" = abox ] && ! printf '%s\n' "$box" | _agybox_hastext 2>/dev/null; then
      st=draft
      return 0
    fi
    command -v sha256sum >/dev/null 2>&1 || { st=title-unread; return 0; }
    d=$(printf '%s\n' "$box" | sha256sum)
    if [ "${d%% *}" = "$agy" ]; then st=idle; else st=draft; fi
    return 0
  fi
  if [ -n "$dv" ]; then
    st=title-unread wf=
    if [ "$mode" = tmux ]; then
      check_tmux_pane || exit 22
      dvs=$(tcmd capture-pane -p -t "$p" 2>/dev/null 9>&-) || return 0
      check_tmux_pane || exit 22
    else dvs=$(` + herdrTailSh(`"$p"`, false) + `) || return 0; fi
    [ -n "$dvs" ] || return 0
    box=$(printf '%s\n' "$dvs" | DVBOXPIPE 2>/dev/null)
    st=waiting
    [ -n "$box" ] || return 0
    _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe -v boxed=1 2>/dev/null)
    [ "$_ag" = waiting ] && return 0
    command -v sha256sum >/dev/null 2>&1 || { st=title-unread; return 0; }
    d=$(printf '%s\n' "$box" | sha256sum)
    if [ "${d%% *}" = "$dv" ]; then st=idle; else st=draft; fi
    return 0
  fi
  if [ -n "$cxplan" ]; then
    st=waiting wf=plan
    return 0
  fi
  if [ -n "$cx" ]; then
    # (Codex 0.164 titles its terminal "[ ! ] Action Required | …", blinking
    # with "[ . ] …", while it waits for an answer, and only then. Not read
    # (tmux failing, herdr's answer without the title): "title-unread",
    # which neither a message nor an answer goes by — a status no session
    # file of Claude Code's can say, its letters only being read.)
    st=title-unread wf=
    if [ "$mode" = tmux ]; then
      check_tmux_pane || exit 22
      t=$(tcmd display-message -p -t "$p" '#{pane_title}' 2>/dev/null 9>&-) || return 0
    else
      j=$(HERDR_SOCKET_PATH=$sock herdr pane get "$p" 2>/dev/null 9>&-) || return 0
      printf '%s' "$j" | grep -q '"terminal_title" *: *"' || return 0
      t=$(printf '%s' "$j" | grep -o '"terminal_title" *: *"[^"]*"' | head -n 1 | sed 's/^"terminal_title" *: *"//; s/"$//')
    fi
    case $t in '[ ! ] Action Required'*|'[ . ] Action Required'*) st=waiting wf='permission prompt' ;; *) st=busy ;; esac
    return 0
  fi
  [ -n "${clcfg:-}" ] || claude_cfg_dir "/proc/$pid"
  c=$(head -c 65536 "$clcfg/sessions/$pid.json" 2>/dev/null | tr -d '\n')
  st=$(printf '%s' "$c" | grep -o '"status" *: *"[a-z]*"' | head -n 1 | sed 's/.*"\([a-z]*\)"$/\1/')
  wf=$(printf '%s' "$c" | grep -o '"waitingFor" *: *"[a-z ]*"' | head -n 1 | sed 's/.*"\([a-z ]*\)"$/\1/')
}
# (Right before the Enter that sends a text: it may have come to wait
# meanwhile, the text typed. Exit 5: typed, not sent.)
gate_enter() {
  _gtaken=0
  # A command typed into Claude Code opens its list of commands, which
  # takes the place of the input box on the screen; the Enter after it
  # would go to that list, not to the box. Escape closes the list and
  # leaves the words typed where they are. Pressed only where the box is
  # not to be seen and the screen holds a list of commands — nothing else
  # of Claude Code's is ever answered this way.
  if [ "$kind" = claude ] && [ -z "$cx" ] && { [ "$gate" = free ] || [ "$gate" = idle ]; } && [ "$cmd1" = / ] && [ "${_pesc:-0}" = 0 ]; then
    # (Re-read up to 6 frames, 50 ms apart, when o=none and not a palette:
    # the first capture after paste may catch Claude Code mid-redraw.)
    _pre=0 _pst= _ispal=0
    while [ "$_pre" -lt 6 ]; do
      if [ "$_pre" -gt 0 ]; then
        if sleep 0.05 2>/dev/null; then :; else sleep 1; _pre=5; fi
      fi
      _pre=$((_pre + 1))
      front_or_exit 16
      waiting
      if [ "$gate" = idle ]; then
        case $st:$wf in
          idle:*|'waiting:dialog open') ;;
          *) exit 5 ;;
        esac
      else
        case $st:$wf in
          title-unread:*|waiting:*)
            # Its own palette may be a dialog; a question must stay unanswered.
            [ "$st:$wf" = 'waiting:dialog open' ] || exit 5 ;;
        esac
      fi
      if [ -n "$st" ]; then
        _pst=$st
      elif [ -n "$_pst" ]; then
        continue
      fi
      owner 1
      if [ "$o" != none ]; then
        break
      fi
      if [ -n "$os" ] && printf '%s\n' "$os" | _pal_awk; then
        _ispal=1
        break
      fi
    done
    if [ "$_ispal" = 1 ]; then
      if [ "$mode" = tmux ]; then
        check_tmux_pane || exit 22
        case "$tsock" in '') tmux send-keys -t "$p" Escape 9>&- ;; /*) tmux -S "$tsock" send-keys -t "$p" Escape 9>&- ;; *) tmux -L "$tsock" send-keys -t "$p" Escape 9>&- ;; esac || exit 6
      else HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" esc >/dev/null 2>&1 9>&- || exit 6; fi
      _pesc=1
      [ -n "$_pst" ] && _phadst=1
      # (About 2 s at most; by the clock too, a look at a slow host being slow.
      # 300 ms of frames not known are let by: one may be half drawn.)
      _pn=0 _po=0 _pt=$(date +%s)
      while [ "$_pn" -lt 40 ] && [ $(($(date +%s) - _pt)) -le 3 ]; do
        if sleep 0.05 2>/dev/null; then _pn=$((_pn + 1)); else sleep 1; _pn=$((_pn + 20)); fi
        # (Its session file may be read half written: owned, below, looks
        # once more before anything is pressed.)
        front
        case $? in
          0) ;;
          22) exit 22 ;;
          *) _po=$((_po + 1)); [ "$_po" -lt 6 ] || exit 16; continue ;;
        esac
        waiting
        if [ -n "$st" ]; then
          _phadst=1
        elif [ "${_phadst:-0}" = 1 ]; then
          _po=$((_po + 1))
          [ "$_po" -lt 6 ] || exit 16
          continue
        fi
        if [ "$gate" = idle ]; then
          case $st:$wf in
            idle:*|'waiting:dialog open') ;;
            *) exit 5 ;;
          esac
        else
          case $st:$wf in
            title-unread:*|waiting:*)
              [ "$st:$wf" = 'waiting:dialog open' ] || exit 5 ;;
          esac
        fi
        owner 1
        if [ "$o" = main ]; then
          if ! palette_box_ok; then
            _po=$((_po + 1))
            [ "$_po" -lt 6 ] || exit 16
            continue
          fi
          _po=0
          if [ "$gate" = idle ]; then
            [ "$st" = idle ] && break
          else
            [ "$st" = waiting ] || break
          fi
          continue
        fi
        [ "$o" = none ] || exit 16
        if [ -n "$os" ] && printf '%s\n' "$os" | _pal_awk; then
          _po=0
          continue
        fi
        _po=$((_po + 1))
        [ "$_po" -lt 6 ] || break
      done
    fi
  fi
  [ -n "$gate" ] || return 0
  _agy_pp=0
  if [ -n "$agy" ] && [ "$agy" != present ] && [ "$len" != keys ]; then
    _agy_pp=1
    front_or_exit 27
  fi
  waiting
  case $gate in
  free|enter|screen:*)
    case $st in
    waiting)
      if [ "$_agy_pp" = 1 ]; then
        if [ -n "$box" ]; then exit 5; fi
        _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe 2>/dev/null)
        case $_ag in
        waiting) exit 5 ;;
        dialog|dialog_working|survey|autocomplete) exit 27 ;;
        esac
      else
        exit 5
      fi ;;
    title-unread)
      if [ "$_agy_pp" != 1 ] || [ "${_agy_cap_ok:-0}" != 1 ] || [ -n "$ags" ]; then
        exit 5
      fi ;;
    esac ;;
  idle) [ "$st" = idle ] || exit 5 ;;
  reply:*|replycd:*) [ "$st" = waiting ] || exit 5 ;;
  esac
  # (Antigravity CLI post-paste safety invariants: verify foreground process,
  # live PromptModel box on col-0 ">", and non-empty draft/fold/attachment
  # before pressing Enter or Alt+M; retry briefly while the ">" box is still
  # empty waiting for paste render or the screen is transiently blank /
  # mid-redraw, failing closed immediately on approvals, pickers, surveys, or
  # non-">" mode flips.)
  if [ "$_agy_pp" = 1 ]; then
    _app_ok=0
    if _agy_box_has_draft; then
      _app_ok=1
    elif [ -n "$box" ] && [ "$agy_chev" != '>' ]; then
      exit 27
    fi
    _app_t=0 _app_odd=0
    while [ "$_app_ok" = 0 ] && [ "$_app_t" -lt 20 ]; do
      if { [ "$st" = title-unread ] && [ "${_agy_cap_ok:-0}" = 1 ] && [ -z "$ags" ]; } || [ "$st" = waiting ]; then
        [ "$_app_odd" -lt 6 ] || break
        _app_odd=$((_app_odd + 1))
      elif [ -n "$box" ] && [ "$agy_chev" = '>' ]; then
        _app_odd=0
      else
        break
      fi
      _app_t=$((_app_t + 1))
      sleep 0.05 2>/dev/null || sleep 1
      front_or_exit 27
      waiting
      case $st in
      waiting)
        if [ -n "$box" ]; then exit 5; fi
        _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe 2>/dev/null)
        case $_ag in
        waiting) exit 5 ;;
        dialog|dialog_working|survey|autocomplete) exit 27 ;;
        esac ;;
      title-unread)
        if [ "${_agy_cap_ok:-0}" != 1 ] || [ -n "$ags" ]; then exit 5; fi ;;
      esac
      if _agy_box_has_draft; then
        _app_ok=1
      elif [ -n "$box" ] && [ "$agy_chev" != '>' ]; then
        exit 27
      fi
    done
    [ "$st" = title-unread ] && exit 5
    [ "$_app_ok" = 1 ] || exit 27
  fi
  if [ "${_pesc:-0}" = 1 ] && [ "${_phadst:-0}" = 1 ] && [ -z "$st" ]; then
    exit 16
  fi
  owned 1 1
  if [ "${_pesc:-0}" = 1 ]; then
    if ! palette_box_ok; then
      if [ "${1:-}" = retry ]; then
        if _pbo=$(printf '%s\n' "$os" | _box_awk && printf x) && [ "$_pbo" != x ]; then
          _pbx=$(printf '%s' "${_pbo%x}")
          if [ "$_pbx" != "$b1" ]; then
            _gtaken=1
            return 0
          fi
        fi
      fi
      exit 16
    fi
  fi
  return 0
}
_pesc=0 _phadst=0 _gtaken=0
_pal_awk() { awk 'PALETTEAWK'; }
palette_box_ok() {
  [ -n "${f:-}" ] && [ -f "$f" ] || return 1
  _pbx=$(printf '%s\n' "$os" | awk 'BOXAWK') || return 1
  [ -n "$_pbx" ] || return 1
  _pbs=$(printf '%s' "$_pbx" | awk 'SQUEEZEAWK')
  _pbw=$(awk 'SQUEEZEAWK' "$f")
  [ -n "$_pbs" ] && [ -n "$_pbw" ] || return 1
  { printf '%s\n' "$_pbw"; printf '%s\n' "$_pbs"; } | LC_ALL=C awk '
    NR == 1 { want = $0; next }
    NR == 2 { box = $0 }
    END {
      if ((want "") == "" || (box "") == "") exit 1
      if ((box "") == (want "")) exit 0
      if (index(box, want) == 1) {
        c = substr(box, length(want) + 1, 1)
        if (c == "[" || c == "<") exit 0
      }
      u = box
      gsub(/[\200-\277]/, "", u)
      if (length(u) >= 200 && index(want, box) > 0) exit 0
      exit 1
    }
  '
}
# A message to Claude Code, sent for sure (11-15). A path to a picture in
# what is pasted, it reads that file before it puts anything in its box
# ("[Image #N]" and the words after); an Enter come meanwhile it holds for
# after, then drops (2.1.323, 2.1.325): the words stay in its box, never
# sent, and no one is told. So Enter goes once its box shows what was pasted
# (up to 5 seconds); after it, the box read again: our words still there a
# second on, Enter once more (as gate_enter lets it: not into a question);
# still there, exit 18. Its box read as the box: gate reads it.
cc= b0= b1=
_box_awk() { awk "$@" 'BOXAWK'; }
_raw_box_awk() { awk "$@" 'RAWBOXAWK'; }
boxread() {
  if [ "$mode" = tmux ]; then
    check_tmux_pane || exit 22
    bs=$(tcmd capture-pane -p -t "$p" 2>/dev/null 9>&-) || return 1
    check_tmux_pane || exit 22
  else bs=$(HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible 2>/dev/null 9>&-) || return 1; fi
  if [ "${cmd1:-}" = '!' ]; then
    bx=$(printf '%s\n' "$bs" | _box_awk -v bang=1)
  else
    bx=$(printf '%s\n' "$bs" | _box_awk)
  fi
}
# (Antigravity CLI: auto-recover an empty "!" Bash-mode or ":" search-mode
# back to empty ">" before bracketed-pasting a chat message. ProactiveFeedback
# survey ('?') is NEVER implicitly dismissed here.)
agy_recover_mode() {
  [ -n "$agy" ] && [ "$gate" = free ] && [ "$len" != keys ] || return 0
  case ${agy_chev:-} in '!'|':') ;; *) return 0 ;; esac
  front_or_exit 3
  typing=1
  if [ "$mode" = tmux ]; then
    check_tmux_pane || exit 22
    if [ "$agy_chev" = '!' ]; then
      tcmd send-keys -t "$p" BSpace 9>&- || exit 6
    else
      tcmd send-keys -t "$p" Escape 9>&- || exit 6
    fi
  else
    if [ "$agy_chev" = '!' ]; then
      HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" backspace >/dev/null 2>&1 9>&- || HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "$(printf '\177')" >/dev/null 2>&1 9>&- || exit 6
    else
      HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" esc >/dev/null 2>&1 9>&- || exit 6
    fi
  fi
  sleep 0.15
  front_or_exit 27
  _agy_read_box || exit 27
  [ -n "$box" ] && [ "$agy_chev" = '>' ] || exit 27
  if printf '%s\n' "$box" | _agybox_hastext 2>/dev/null; then exit 27; fi
}
AGYBOXHELPERS_BLOCK
AGYCLEARDRAFT_BLOCK
# (Before the paste: its box as it was, empty or a greyed suggestion — only
# where the screen shows Claude Code's own conversation box. When the greyed
# suggestion already holds the exact words being pasted, plain-text boxread()
# cannot see a diff after pasting, so b1 is seeded here to avoid spinning 47x.)
boxbefore() {
  [ "$kind" = claude ] && [ -z "$cx" ] && [ -z "$oc" ] && [ -z "$noenter" ] || return 0
  case $gate in ''|free|enter|idle) ;; *) return 0;; esac
  owner 0
  [ "$o" = main ] || return 0
  b0=$(printf '%s\n' "$os" | _box_awk) && cc=1
  if [ -n "$b0" ] && [ -z "$haspic" ] && [ "${cmd1:-}" != '!' ]; then
    bs0=$(printf '%s' "$b0" | awk 'SQUEEZEAWK')
    bsw=$(awk 'SQUEEZEAWK' "$f")
    [ -n "$bs0" ] && [ "$bs0" = "$bsw" ] && b1=$b0
  fi
}
# (After it: till its box shows something else, up to 5 seconds. Not seen
# so long — a picture read slowly — Enter as ever, and after it the box
# looked at for a while yet: what it shows then, the words to look for.)
pasted() {
  [ -n "$cc" ] && [ -z "$b1" ] || return 0
  n=0
  while [ "$n" -lt 47 ]; do
    boxread || return 0
    if [ "$bx" != "$b0" ]; then b1=$bx; return 0; fi
    sleep 0.1; n=$((n + 1))
  done
}
taken() {
  if [ -n "$cc" ] && [ -z "$b1" ]; then
    n=0
    while [ "$n" -lt 30 ]; do
      sleep 0.1; n=$((n + 1))
      boxread || return 0
      if [ "$bx" != "$b0" ]; then b1=$bx; break; fi
    done
  fi
  [ -n "$b1" ] || return 0
  for k in 1 2; do
    n=0
    while [ "$n" -lt 10 ]; do
      sleep 0.1; n=$((n + 1))
      boxread || return 0
      if [ "$bx" != "$b1" ]; then
        if [ -n "$haspic" ]; then
          case $bx in *'[Image #'[0-9]*']'*) b1=$bx; continue ;; esac
        fi
        return 0
      fi
    done
    [ "$k" = 2 ] && exit 18
    gate_enter retry
    [ "${_gtaken:-0}" = 1 ] && return 0
    if [ "$mode" = tmux ]; then
      check_tmux_pane || exit 22
      tcmd send-keys -t "$p" Enter 9>&- || exit 18
    else HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" enter >/dev/null 2>&1 9>&- || exit 18; fi
  done
}
steady_pipe() { STEADYSCREEN; }
countdown_pipe() { COUNTDOWNSCREEN; }
panel_digest() { tr -d '\000' | LC_ALL=C sed "s/$(printf '\033')\[[0-9;:]*m//g" | steady_pipe | sha256sum; }
card_digest() { tr -d '\000' | awk 'CARDAWK' | sha256sum; }
tmux_cap() {
  lk=$(mktemp) || exit 10
  check_tmux_pane || { rm -f "$lk"; lk=; exit 22; }
  tcmd capture-pane -p "$@" -t "$p" >"$lk" 2>/dev/null 9>&- || { rm -f "$lk"; lk=; check_tmux_pane || exit 22; exit 10; }
  check_tmux_pane || { rm -f "$lk"; lk=; exit 22; }
}
CHECKCLAUDEINST_BLOCK
AGYSURVEYTRUST_BLOCK
if [ -n "$gate" ]; then
  waiting
  case $gate in
  free|enter) [ "$st" = waiting ] && exit 9; [ "$st" = title-unread ] && exit 11; [ "$st" = draft ] && exit 17 ;;
  abox|amode) [ "$st" = waiting ] && exit 9; [ "$st" = title-unread ] && exit 11; [ "$st" = idle ] || exit 10 ;;
  astop) [ "$st" = waiting ] && exit 9; [ "$st" = title-unread ] && exit 11; [ "$st" = idle ] || exit 10 ;;
  aescp) [ "$st" = waiting ] && exit 9; [ "$st" = title-unread ] && exit 11; [ "$st" = idle ] || exit 10 ;;
  asendnow) [ "$st" = waiting ] && exit 9; [ "$st" = title-unread ] && exit 11; [ "$st" = idle ] || exit 10 ;;
  # (Stop, Claude Code's: whatever its session file says — only who has
  # its box, owned below: a subagent's shown, Escape would stop that one.)
  stop) ;;
  # (Enter for words already in Claude Code's box, the same as the
  # message's: only while its box still holds those words, as read —
  # their digest, blanks out, as boxDigest; changed meanwhile, 10.)
  box:*)
    [ "$st" = waiting ] && exit 9
    command -v sha256sum >/dev/null 2>&1 || exit 11
    # (Read first, on its own: a read that failed is no screen — review572.)
    if [ "$mode" = tmux ]; then
      check_tmux_pane || exit 22
      bs=$(tcmd capture-pane -p -t "$p" 2>/dev/null 9>&-) || { check_tmux_pane || exit 22; exit 10; }
      check_tmux_pane || exit 22
    else bs=$(HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible 2>/dev/null 9>&-) || exit 10; fi
    d=$(printf '%s\n' "$bs" | _box_awk | sha256sum)
    [ "${d%% *}" = "${gate#box:}" ] || exit 10 ;;
  rawbox:*)
    [ "$st" = waiting ] && exit 9
    command -v sha256sum >/dev/null 2>&1 || exit 11
    if [ "$mode" = tmux ]; then
      check_tmux_pane || exit 22
      bs=$(tcmd capture-pane -p -t "$p" 2>/dev/null 9>&-) || { check_tmux_pane || exit 22; exit 10; }
      check_tmux_pane || exit 22
    else bs=$(HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible 2>/dev/null 9>&-) || exit 10; fi
    d=$(printf '%s\n' "$bs" | _raw_box_awk | sha256sum)
    [ "${d%% *}" = "${gate#rawbox:}" ] || exit 10 ;;
  screen:*)
    [ "$st" = waiting ] && exit 9; [ "$st" = title-unread ] && exit 11
    command -v sha256sum >/dev/null 2>&1 || exit 11
    if [ "$mode" = tmux ]; then
      tmux_cap
      d=$(cat "$lk" | steady_pipe | sha256sum); rm -f "$lk"; lk=
    else d=$(HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible 2>/dev/null 9>&- | steady_pipe | sha256sum); fi
    [ "${d%% *}" = "${gate#screen:}" ] || exit 10 ;;
  idle) [ "$st" = idle ] || exit 12 ;;
  dialog|panel|panel:*)
    # (A key in a dialog or panel of its own: its session file says one is open,
    # and the screen, read, shows no input box: the file says so a moment after,
    # an Escape past the panel stops what it does then. One that settles
    # something: on the screen shown, read as the page's was:
    # convoColorScreenCommand.)
    [ "$st" = waiting ] || exit 9
    case $wf in "permission prompt"|"input needed"|"sandbox request"|"worker request") exit 9;; esac
    owner 0
    [ -n "$os" ] && [ "$o" = none ] || exit 9
    case $gate in panel:*)
      command -v sha256sum >/dev/null 2>&1 || exit 11
      if [ "$mode" = tmux ]; then
        tmux_cap -e
        d=$(cat "$lk" | panel_digest); rm -f "$lk"; lk=
      else d=$(HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible --format ansi 2>/dev/null | panel_digest); fi
      [ "${d%% *}" = "${gate#panel:}" ] || exit 10 ;;
    esac ;;
  look)
    if [ "$kind" = agy ]; then
      _agy_read_box || exit 11
      if [ -z "$box" ]; then
        _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe 2>/dev/null)
      else
        _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe -v boxed=1 2>/dev/null)
      fi
      [ "$_ag" = waiting ] && exit 9
    fi ;;
  # (The terminal shown as it is: any state, as a key in the terminal is. A key
  # that settles something, only on the screen the person was shown, what
  # moves by itself aside: lookDigest. Not read, not the same: nothing pressed.)
  look:*)
    command -v sha256sum >/dev/null 2>&1 || exit 11
    # (Read first, on its own: a read that failed names no screen, whatever came of it.)
    if [ "$mode" = tmux ]; then
      tmux_cap -e
    else
      lk=$(mktemp) || exit 10
      if [ "$kind" = agy ]; then { ` + herdrTailSh(`"$p"`, true) + `; } >"$lk" || { rm -f "$lk"; lk=; exit 10; }
      else HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible --format ansi >"$lk" 2>/dev/null || { rm -f "$lk"; lk=; exit 10; }; fi
    fi
    [ -s "$lk" ] || { rm -f "$lk"; lk=; exit 10; }
    if [ "$kind" = agy ]; then
      ags=$(cat "$lk")
      pcols=0
      if [ "$mode" = tmux ]; then
        pcols=$(tcmd display-message -p -t "$p" '#{pane_width}' 2>/dev/null 9>&-)
        case $pcols in ''|*[!0-9]*) pcols=0 ;; esac
      else
        ` + herdrPaneColsSh(`"$p"`, "pcols") + `
      fi
      box=$(printf '%s\n' "$ags" | _agybox_pipe 2>/dev/null)
      if [ -z "$box" ]; then
        _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe 2>/dev/null)
      else
        _ag=$(printf '%s\n' "$ags" | _agy_guard_pipe -v boxed=1 2>/dev/null)
      fi
      [ "$_ag" = waiting ] && { rm -f "$lk"; lk=; exit 9; }
    fi
    d=$(cat "$lk" | LOOKDIGEST); rm -f "$lk"; lk=
    [ "${d%% *}" = "${gate#look:}" ] || exit 10 ;;
  lookcd:*)
    command -v sha256sum >/dev/null 2>&1 || exit 11
    _cd=${gate#lookcd:}
    _cdhash=${_cd%%:*}; _cdr=${_cd#*:}
    [ "$_cdr" != "$_cd" ] || exit 4
    _cdmin=${_cdr%%:*}; _cdmax=${_cdr#*:}
    [ "$_cdmax" != "$_cdr" ] || exit 4
    case $_cdhash in ''|*[!0-9a-f]*) exit 4;; esac
    case $_cdmin in ''|*[!0-9]*) exit 4;; esac
    case $_cdmax in ''|*[!0-9]*) exit 4;; esac
    [ "${#_cdhash}" -eq 64 ] && [ "$_cdmin" -le "$_cdmax" ] || exit 4
    if [ "$mode" = tmux ]; then
      tmux_cap -e
    else
      lk=$(mktemp) || exit 10
      HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible --format ansi >"$lk" 2>/dev/null || { rm -f "$lk"; lk=; exit 10; }
    fi
    [ -s "$lk" ] || { rm -f "$lk"; lk=; exit 10; }
    lk2=$(mktemp) || { rm -f "$lk"; lk=; exit 10; }
    cat "$lk" | LOOKNORM | countdown_pipe >"$lk2"
    rm -f "$lk"; lk=
    _cs=$(LC_ALL=C sed -n '1p' "$lk2")
    d=$(LC_ALL=C sed '1d' "$lk2" | sha256sum)
    rm -f "$lk2"; lk2=
    case $_cs in ''|*[!0-9]*) exit 10;; esac
    [ "$_cs" -ge "$_cdmin" ] && [ "$_cs" -le "$_cdmax" ] && [ "${d%% *}" = "$_cdhash" ] || exit 10 ;;
  rawlook:*)
    command -v sha256sum >/dev/null 2>&1 || exit 11
    if [ "$mode" = tmux ]; then
      tmux_cap -e
    else
      lk=$(mktemp) || exit 10
      HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible --format ansi >"$lk" 2>/dev/null || { rm -f "$lk"; lk=; exit 10; }
    fi
    [ -s "$lk" ] || { rm -f "$lk"; lk=; exit 10; }
    d=$(cat "$lk" | RAWLOOKDIGEST); rm -f "$lk"; lk=
    [ "${d%% *}" = "${gate#rawlook:}" ] || exit 10 ;;
  reply:*)
    [ "$st" = waiting ] || exit 9
    case $wf in "permission prompt"|"input needed"|"sandbox request"|"worker request"|plan) ;; *) exit 9;; esac
    command -v sha256sum >/dev/null 2>&1 || exit 11
    if [ "$mode" = tmux ]; then
      tmux_cap
      d=$(cat "$lk" | steady_pipe | sha256sum); rm -f "$lk"; lk=
    elif [ -n "$agyreply" ] || [ "$kind" = agy ]; then
      d=$(` + herdrTailSh(`"$p"`, false) + ` | steady_pipe | sha256sum)
    else d=$(HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible 2>/dev/null 9>&- | steady_pipe | sha256sum); fi
    [ "${d%% *}" = "${gate#reply:}" ] || exit 10
    check_claude_inst ;;
  replycd:*)
    [ "$st" = waiting ] || exit 9
    case $wf in "permission prompt"|"input needed"|"sandbox request"|"worker request"|plan) ;; *) exit 9;; esac
    command -v sha256sum >/dev/null 2>&1 || exit 11
    _cd=${gate#replycd:}
    _cdhash=${_cd%%:*}; _cdr=${_cd#*:}
    [ "$_cdr" != "$_cd" ] || exit 4
    _cdmin=${_cdr%%:*}; _cdmax=${_cdr#*:}
    [ "$_cdmax" != "$_cdr" ] || exit 4
    case $_cdhash in ''|*[!0-9a-f]*) exit 4;; esac
    case $_cdmin in ''|*[!0-9]*) exit 4;; esac
    case $_cdmax in ''|*[!0-9]*) exit 4;; esac
    [ "${#_cdhash}" -eq 64 ] && [ "$_cdmin" -le "$_cdmax" ] || exit 4
    if [ "$mode" = tmux ]; then
      tmux_cap
    else
      lk=$(mktemp) || exit 10
      HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible >"$lk" 2>/dev/null 9>&- || { rm -f "$lk"; lk=; exit 10; }
    fi
    lk2=$(mktemp) || { rm -f "$lk"; lk=; exit 10; }
    cat "$lk" | steady_pipe | countdown_pipe >"$lk2"
    rm -f "$lk"; lk=
    _cs=$(LC_ALL=C sed -n '1p' "$lk2")
    d=$(LC_ALL=C sed '1d' "$lk2" | sha256sum)
    rm -f "$lk2"; lk2=
    case $_cs in ''|*[!0-9]*) exit 10;; esac
    [ "$_cs" -ge "$_cdmin" ] && [ "$_cs" -le "$_cdmax" ] && [ "${d%% *}" = "$_cdhash" ] || exit 10
    check_claude_inst ;;
  card:*)
    # (A card's key: not while it waits; its region of the screen, read with
    # its colours as the gateway read it, still the same: cardRegionAwk. NULs
    # taken out first, as the gateway does: some awks end a line at one. A
    # read that failed says so to the awk, which then takes no region.)
    [ "$st" = waiting ] && exit 9
    command -v sha256sum >/dev/null 2>&1 || exit 11
    if [ "$mode" = tmux ]; then
      lk=$(mktemp) || exit 10
      check_tmux_pane || { rm -f "$lk"; lk=; exit 22; }
      if ! tcmd capture-pane -p -e -t "$p" >"$lk" 2>/dev/null 9>&-; then
        check_tmux_pane || { rm -f "$lk"; lk=; exit 22; }
        printf '\n\001corral: unread\n' >"$lk"
      fi
      check_tmux_pane || { rm -f "$lk"; lk=; exit 22; }
      d=$(cat "$lk" | card_digest); rm -f "$lk"; lk=
    else d=$({ HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible --format ansi 2>/dev/null 9>&- || printf '\n\001corral: unread\n'; } | card_digest); fi
    [ "${d%% *}" = "${gate#card:}" ] || exit 10 ;;
  *) exit 4 ;;
  esac
  # (Keys after a text of ours — Enter again, gate "enter" — read not what
  # the box holds; any other, its line read too: a subagent's placeholder
  # alone, its list out of sight, is a subagent's — review560.)
  case $len:$gate in keys:enter|keys:box:*|keys:rawbox:*) owned 1 0 ;; *) owned 0 0 ;; esac
fi
REPLYCHECK_BLOCK
if [ "$mode" = tmux ]; then
  check_tmux_pane || exit 22
  if [ "$len" = keys ]; then
    front_or_exit 3
    if [ "$#" -eq 1 ] && [ "$1" = agy_clear_draft ]; then agy_clear_draft; fi
    if [ "$gate" = amode ] || [ "$gate" = abox ]; then
      for _ak in "$@"; do
        case $_ak in Enter|enter) [ "$agy_chev" = '>' ] || exit 11 ;; esac
      done
    fi
    case $gate in
    reply:*|replycd:*)
      _has_digit=0
      for _dk in "$@"; do
        case $_dk in [0-9]) _has_digit=1; break ;; esac
      done
      if [ "$_has_digit" = 1 ]; then
        [ $# -eq 1 ] || exit 21
        case $1 in [1-9]) ;; *) exit 21 ;; esac
      fi
      _has_clear=0
      for _ck in "$@"; do
        case $_ck in C-e|ctrl+e|C-u|ctrl+u) _has_clear=1; break ;; esac
      done
      if [ "$_has_clear" = 1 ]; then
        if [ $# -eq 1 ]; then
          case $1 in C-u|ctrl+u) ;; *) exit 21 ;; esac
        elif [ $# -eq 2 ]; then
          case $1 in C-e|ctrl+e) ;; *) exit 21 ;; esac
          case $2 in C-u|ctrl+u) ;; *) exit 21 ;; esac
        else
          exit 21
        fi
      fi ;;
    esac
    [ $# -gt 0 ] && typing=1
    dv_moved=0
    for k in "$@"; do
      if [ "$k" = pause ]; then
        sleep 0.3
      else
        if [ "$dv" = reply ] && { [ "$k" = Enter ] || [ "$k" = enter ]; }; then dv_check_enter; fi
        case $gate:$k in reply:*:[1-9]|replycd:*:[1-9]) reply_check_digit "$k" ;; esac
        if [ "$dv_moved" = 1 ]; then
          case $gate:$k in reply:*:C-u|reply:*:ctrl+u|replycd:*:C-u|replycd:*:ctrl+u) reply_check_same ;; esac
        fi
        check_claude_inst
        check_tmux_pane || exit 22
        tcmd send-keys -t "$p" "$k" 9>&- || exit 6
        dv_moved=1
      fi
    done
    screen
    exit 0
  fi
  if [ -n "$parts" ]; then
    front_or_exit 3
    agy_recover_mode
    typing=1 k=0
    while [ "$k" -lt "$np" ]; do
      k=$((k + 1))
      check_tmux_pane || exit 22
      tcmd load-buffer -b "$b" "$partdir/$k" 9>&- || exit 6
      check_tmux_pane || exit 22
      tcmd paste-buffer -p -r -d -b "$b" -t "$p" 9>&- || exit 6
      sleep 0.3
    done
  else
  check_tmux_pane || exit 22
  tcmd load-buffer -b "$b" "$f" 9>&- || exit 4
  front_or_exit 3
  check_claude_inst
  agy_recover_mode
  boxbefore
  check_tmux_pane || exit 22
  typing=1
  tcmd paste-buffer -p -r -d -b "$b" -t "$p" 9>&- || exit 6
  sleep 0.3
  fi
  if [ -n "$noenter" ]; then screen; exit 0; fi
  pasted
  gate_enter
  check_tmux_pane || exit 22
  if [ -n "$tabsend" ]; then
    tcmd send-keys -t "$p" Tab 9>&- || exit 5
  elif [ -n "$altmsend" ]; then
    tcmd send-keys -t "$p" M-m 9>&- || exit 5
  else
    tcmd send-keys -t "$p" Enter 9>&- || exit 5
  fi
  taken
  screen
else
  e=$(printf '\033')
  cr=$(printf '\r')
  if [ "$len" = keys ]; then
    front || exit 3
    if [ "$#" -eq 1 ] && [ "$1" = agy_clear_draft ]; then agy_clear_draft; fi
    if [ "$gate" = amode ] || [ "$gate" = abox ]; then
      for _ak in "$@"; do
        case $_ak in Enter|enter) [ "$agy_chev" = '>' ] || exit 11 ;; esac
      done
    fi
    case $gate in
    reply:*|replycd:*)
      _has_digit=0
      for _dk in "$@"; do
        case $_dk in [0-9]) _has_digit=1; break ;; esac
      done
      if [ "$_has_digit" = 1 ]; then
        [ $# -eq 1 ] || exit 21
        case $1 in [1-9]) ;; *) exit 21 ;; esac
      fi
      _has_clear=0
      for _ck in "$@"; do
        case $_ck in C-e|ctrl+e|C-u|ctrl+u) _has_clear=1; break ;; esac
      done
      if [ "$_has_clear" = 1 ]; then
        if [ $# -eq 1 ]; then
          case $1 in C-u|ctrl+u) ;; *) exit 21 ;; esac
        elif [ $# -eq 2 ]; then
          case $1 in C-e|ctrl+e) ;; *) exit 21 ;; esac
          case $2 in C-u|ctrl+u) ;; *) exit 21 ;; esac
        else
          exit 21
        fi
      fi ;;
    esac
    [ $# -gt 0 ] && typing=1
    dv_moved=0
    for k in "$@"; do
      # Shift+Tab as the bytes themselves: herdr before 0.9.5 sends a
      # plain Tab for that name, which Claude Code does nothing with, so
      # the permission mode never changed.
      if [ "$k" = pause ]; then
        sleep 0.3
      elif [ "$k" = shift+tab ]; then
        HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "$e[Z" >/dev/null 2>&1 9>&- || exit 6
        dv_moved=1
      elif [ "$k" = alt+enter ]; then
        _kerr=$(HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" alt+enter 2>&1 9>&-)
        _krc=$?
        if [ "$_krc" -ne 0 ]; then
          case $(printf '%s' "$_kerr" | tr 'A-Z' 'a-z') in
            *invalid_key*|*unsupported_key*|*unknown_key*|*"invalid key"*|*"unsupported key"*|*"unknown key"*)
              front || exit 3
              HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "${e}${cr}" >/dev/null 2>&1 9>&- || exit 6 ;;
            *)
              exit 6 ;;
          esac
        fi
        dv_moved=1
      elif [ "$k" = alt+m ]; then
        _kerr=$(HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" alt+m 2>&1 9>&-)
        _krc=$?
        if [ "$_krc" -ne 0 ]; then
          case $(printf '%s' "$_kerr" | tr 'A-Z' 'a-z') in
            *invalid_key*|*unsupported_key*|*unknown_key*|*"invalid key"*|*"unsupported key"*|*"unknown key"*)
              front || exit 3
              if [ -n "$agy" ]; then
                waiting
                if [ "$gate" = asendnow ]; then
                  [ "$st" = waiting ] && exit 9
                  [ "$st" = title-unread ] && exit 11
                  [ "$st" = idle ] || exit 10
                else
                  case $st in waiting|title-unread) exit 9 ;; esac
                fi
              fi
              HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "${e}m" >/dev/null 2>&1 9>&- || exit 6 ;;
            *)
              exit 6 ;;
          esac
        fi
        dv_moved=1
      else
        if [ "$dv" = reply ] && { [ "$k" = enter ] || [ "$k" = Enter ]; }; then dv_check_enter; fi
        case $gate:$k in reply:*:[1-9]|replycd:*:[1-9]) reply_check_digit "$k" ;; esac
        if [ "$dv_moved" = 1 ]; then
          case $gate:$k in reply:*:C-u|reply:*:ctrl+u|replycd:*:C-u|replycd:*:ctrl+u) reply_check_same ;; esac
        fi
        check_claude_inst
        HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" "$k" >/dev/null 2>&1 9>&- || exit 6
        dv_moved=1
      fi
    done
    screen
    exit 0
  fi
  if [ -n "$parts" ]; then
    front || exit 3
    agy_recover_mode
    typing=1 k=0
    while [ "$k" -lt "$np" ]; do
      k=$((k + 1))
      t=$(cat "$partdir/$k" && printf x) || exit 6
      t=${t%x}
      HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "$e[200~$t$e[201~" >/dev/null 2>&1 9>&- || exit 6
      sleep 0.3
    done
  else
  t=$(cat "$f" && printf x) || exit 4
  [ "${t%x}" != "$t" ] || exit 4
  t=${t%x}
  front || exit 3
  check_claude_inst
  agy_recover_mode
  boxbefore
  typing=1
  HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "$e[200~$t$e[201~" >/dev/null 2>&1 9>&- || exit 6
  sleep 0.3
  fi
  if [ -n "$noenter" ]; then screen; exit 0; fi
  pasted
  gate_enter
  if [ -n "$altmsend" ]; then
    _merr=$(HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" alt+m 2>&1 9>&-)
    _mrc=$?
    if [ "$_mrc" -ne 0 ]; then
      case $(printf '%s' "$_merr" | tr 'A-Z' 'a-z') in
        *invalid_key*|*unsupported_key*|*unknown_key*|*"invalid key"*|*"unsupported key"*|*"unknown key"*)
          front || exit 5
          gate_enter
          HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "${e}m" >/dev/null 2>&1 9>&- || exit 5 ;;
        *)
          exit 5 ;;
      esac
    fi
  else
    k=enter
    [ -n "$tabsend" ] && k=tab
    HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" "$k" >/dev/null 2>&1 9>&- || exit 5
  fi
  taken
  screen
fi`

	isAgySendNowGate := strings.HasPrefix(gate, "asendnow:")
	isAgySurveyGate := strings.HasPrefix(gate, "asurvey:")
	isAgyTrustGate := strings.HasPrefix(gate, "atrust:")
	isAgyBoxGate := strings.HasPrefix(gate, "afree:") || strings.HasPrefix(gate, "abox:") || strings.HasPrefix(gate, "amode:") || isAgySendNowGate
	isAgyGuardGate := gate == "astop" || gate == "aescp" || strings.HasPrefix(gate, "aescp:") || isAgySurveyGate || isAgyTrustGate
	isLookGate := gate == "look" || strings.HasPrefix(gate, "look:")
	isReplyGate := strings.Contains(gate, "reply")
	isAgyGate := isAgyBoxGate || isAgyGuardGate || strings.HasPrefix(gate, "areply:") || strings.HasPrefix(gate, "areplyv2:")

	subAgyBoxHelpers := `_agy_box_has_attach() { return 1; }
_agy_box_has_folded() { return 1; }
_agy_box_has_draft() { return 1; }`
	if isAgyBoxGate {
		subAgyBoxHelpers = `_agy_box_has_attach() {
  _att=$(printf '\360\237\223\216')
  case $1 in *"$_att"*) return 0 ;; esac
  return 1
}
_agy_box_has_folded() {
  printf '%s\n' "$1" | LC_ALL=C awk '{a[NR]=$0} END {pi=0; for(i=2;i<NR;i++) if(a[i]~/^[>!:]([ 	]|$)/){pi=i;break}; if(!pi)exit 1; for(i=2;i<pi;i++) if(a[i]~/^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/)exit 0; if(pi+1<NR&&a[pi]~/^[>!:][ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?\t$/)exit 0; for(i=pi+1;i<NR;i++) if(a[i]~/^[ 	]*\342\206\223[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/)exit 0; exit 1}'
}
_agy_box_has_draft() {
  [ -n "$box" ] && [ "$agy_chev" = '>' ] || return 1
  if printf '%s\n' "$box" | _agybox_hastext 2>/dev/null; then return 0; fi
  if _agy_box_has_folded "$box"; then return 0; fi
  if _agy_box_has_attach "$box"; then return 0; fi
  return 1
}`
	}

	subAgyClearDraft := "agy_clear_draft() { exit 4; }"
	if strings.HasPrefix(gate, "abox:") {
		subAgyClearDraft = `_agy_clear_pass() {
  _cn=$1 _cc=$2
  case $_cn in ''|*[!0-9]*) _cn=2 ;; esac
  [ "$_cn" -lt 2 ] && _cn=2
  [ "$_cn" -gt 256 ] && _cn=256
  if [ "$mode" = tmux ]; then
    check_tmux_pane || exit 22
    tcmd send-keys -t "$p" 'M->' 9>&- || exit 6
    _rem=$_cn
    while [ "$_rem" -gt 0 ]; do
      _b=$_rem
      [ "$_b" -gt 16 ] && _b=16
      _rem=$((_rem - _b))
      set --
      _j=0
      while [ "$_j" -lt "$_b" ]; do
        _j=$((_j + 1))
        set -- "$@" C-u BSpace
      done
      check_tmux_pane || exit 22
      tcmd send-keys -t "$p" "$@" 9>&- || exit 6
    done
    if [ "$_cc" = '!' ]; then
      check_tmux_pane || exit 22
      tcmd send-keys -t "$p" BSpace 9>&- || exit 6
    fi
  else
    HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "${_esc}>" >/dev/null 2>&1 9>&- || exit 6
    _rem=$_cn
    while [ "$_rem" -gt 0 ]; do
      _b=$_rem
      [ "$_b" -gt 16 ] && _b=16
      _rem=$((_rem - _b))
      _chunk=
      _j=0
      while [ "$_j" -lt "$_b" ]; do
        _j=$((_j + 1))
        _chunk="${_chunk}${_cu}${_bs}"
      done
      HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "$_chunk" >/dev/null 2>&1 9>&- || exit 6
    done
    if [ "$_cc" = '!' ]; then
      HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "${_bs}" >/dev/null 2>&1 9>&- || exit 6
    fi
  fi
}
_agy_footer_has_vim() {
  printf '%s\n' "$1" | tr -d '\000\r' | LC_ALL=C awk '
  function strip_sgr(s,  p) { p = s; gsub(/\033\[[0-9;:]*m/, "", p); sub(/[ 	]+$/, "", p); return p }
  function is_div(s) { return (s ~ /^(\342\224\200)(\342\224\200)+.*(\342\224\200)(\342\224\200)+$/ && length(s) >= 12) }
  { pl[NR] = strip_sgr($0) }
  END {
    bot = 0
    for (i = NR; i >= 2; i--) {
      if (pl[i] ~ /^[>!:]([ 	]|$)/) {
        for (j = i + 1; j <= NR && j - i <= 88; j++) { if (is_div(pl[j])) { bot = j; break } }
        break
      }
    }
    if (!bot) exit 1
    for (i = bot + 1; i <= NR; i++) {
      if (pl[i] ~ /-- (NORMAL|VISUAL|V-LINE|V-BLOCK) --|\[(NORMAL|VISUAL|V-LINE|V-BLOCK)\]/) exit 0
    }
    exit 1
  }'
}
agy_clear_draft() {
  [ "$gate" = abox ] || exit 4
  front_or_exit 3
  _init_box=$box
  _init_chev=${agy_chev:-'>'}
  if _agy_box_has_attach "$_init_box"; then exit 10; fi
  _init_folded=0
  if _agy_box_has_folded "$_init_box"; then _init_folded=1; fi
  _esc=$(printf '\033')
  _cu=$(printf '\025')
  _bs=$(printf '\177')
  typing=1
  _agy_clear_pass "${agy_lines:-2}" "$_init_chev"
  sleep 0.12
  front_or_exit 27
  _agy_read_box || exit 11
  [ -n "$box" ] || exit 11
  if _agy_box_has_attach "$box"; then exit 10; fi
  _ht=0
  if printf '%s\n' "$box" | _agybox_hastext 2>/dev/null; then _ht=1; fi
  if [ "$_ht" = 1 ] || [ "$agy_chev" != '>' ]; then
    front_or_exit 27
    _has_vim=0
    if _agy_footer_has_vim "$ags" 2>/dev/null; then _has_vim=1; fi
    _same_box=0
    [ "$box" = "$_init_box" ] && _same_box=1
    if [ "$_ht" = 1 ]; then
      _cur_folded=0
      if _agy_box_has_folded "$box"; then _cur_folded=1; fi
      if [ "$_has_vim" = 1 ] && [ "$_same_box" = 1 ] && [ "$agy_chev" = "$_init_chev" ] && [ "$_init_folded" = 0 ] && [ "$_cur_folded" = 0 ]; then
        if [ "$mode" = tmux ]; then
          check_tmux_pane || exit 22
          tcmd send-keys -t "$p" Escape 9>&- || exit 6
          tcmd send-keys -t "$p" g g d G 9>&- || exit 6
        else
          HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" esc >/dev/null 2>&1 9>&- || exit 6
          HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "ggdG" >/dev/null 2>&1 9>&- || exit 6
        fi
      else
        exit 11
      fi
    elif [ "$agy_chev" = '!' ] && [ "$_init_chev" = '!' ]; then
      if [ "$mode" = tmux ]; then
        check_tmux_pane || exit 22
        tcmd send-keys -t "$p" BSpace 9>&- || exit 6
      else
        HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "${_bs}" >/dev/null 2>&1 9>&- || exit 6
      fi
    elif [ "$agy_chev" = ':' ] && [ "$_init_chev" = ':' ]; then
      if [ "$mode" = tmux ]; then
        check_tmux_pane || exit 22
        tcmd send-keys -t "$p" Escape 9>&- || exit 6
      else
        HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" esc >/dev/null 2>&1 9>&- || exit 6
      fi
    else
      exit 11
    fi
    sleep 0.12
    front_or_exit 27
    _agy_read_box || exit 11
    _ht=0
    if [ -n "$box" ] && printf '%s\n' "$box" | _agybox_hastext 2>/dev/null; then _ht=1; fi
  fi
  [ -n "$box" ] && [ "$agy_chev" = '>' ] && [ "$_ht" = 0 ] || exit 11
  screen
  exit 0
}`
	}

	subCheckClaudeInst := `check_claude_inst() { [ -z "$instid" ] || exit 26; }`
	if isReplyGate && inst.ID != "" {
		subCheckClaudeInst = `check_claude_inst() {
  [ -n "$instid" ] || return 0
  [ -n "$instlog" ] || exit 26
  [ -f "$instlog" ] && [ ! -L "$instlog" ] && [ ! -L "${instlog%/*}" ] || exit 26
  _itail=524288
  [ "$v2" = "1" ] && _itail=4194304
  tail -c "$_itail" "$instlog" 2>/dev/null | LC_ALL=C awk -v id="$instid" -v cx="$cx" -v v2="$v2" '
function rmap(m, k) { for (k in m) delete m[k] }
function rcx() { rmap(pend); rmap(c2c); rmap(w2c); rmap(eord); en=0 }
function jstr(l, k, r, i, c, e, o) {
 if (!match(l, "\"" k "\"[ \t]*:[ \t]*\"")) return ""
 r=substr(l, RSTART+RLENGTH); e=0; o=""
 for (i=1; i<=length(r); i++) {
  c=substr(r, i, 1)
  if (e) { o=o c; e=0 } else if (c=="\\") e=1; else if (c=="\"") return o; else o=o c
 }
 return ""
}
function estr(l, k, p, r, i, c, o) {
 p=index(l, "\\\"" k "\\\":\\\""); if (p<=0) return ""
 r=substr(l, p+length(k)+7); o=""
 for (i=1; i<=length(r); i++) {
  c=substr(r, i, 1); if (c=="\\" && substr(r, i+1, 1)=="\"") return o; o=o c
 }
 return ""
}
function cidof(l, p, r, i, c, o) {
 p=index(l, "Script running with cell ID "); if (p<=0) return ""
 r=substr(l, p+28); o=""
 for (i=1; i<=length(r); i++) {
  c=substr(r, i, 1)
  if (c==" " || c=="\t" || c=="\r" || c=="\n" || c=="\"" || c=="\\") break
  o=o c
 }
 return o
}
function scb(l, u, s, n, i, c, d, ad, q, e, b, ck, ev, bt, bi, bu, ht) {
 if (!match(l, /"content"[ \t]*:[ \t]*\[/)) return 0
 s=substr(l, RSTART+RLENGTH); n=length(s)
 d=0; ad=1; q=0; e=0; ck=""; ev=0; bt=""; bi=""; bu=""; ht=0
 for (i=1; i<=n; i++) {
  c=substr(s, i, 1)
  if (q) {
   if (e) { if (d==1 && ad==1) b=b c; e=0 }
   else if (c=="\\") e=1
   else if (c=="\"") {
    q=0
    if (d==1 && ad==1) {
     if (ev) { if (ck=="type") bt=b; else if (ck=="id") bi=b; else if (ck=="tool_use_id") bu=b; ev=0; ck="" }
     else ck=b
    }
   } else if (d==1 && ad==1) b=b c
  } else {
   if (c=="\"") { q=1; e=0; b="" }
   else if (c==":" && d==1 && ad==1 && ck!="") ev=1
   else if (c=="," && d==1 && ad==1) { ev=0; ck="" }
   else if (c=="{") {
    if (d==0 && ad==1) { bt=""; bi=""; bu=""; ck=""; ev=0 }
    else if (d==1 && ad==1) { ev=0; ck="" }
    d++
   } else if (c=="}") {
    d--
    if (d==0 && ad==1) {
     if (u) {
      if ((bt=="tool_result" || (length(bt)>12 && substr(bt, length(bt)-11)=="_tool_result")) && bu!="") {
       ht=1; done[bu]=1; if (bu==id) answered=1
      }
     } else {
      if ((bt=="tool_use" || (v2=="1" && bt=="server_tool_use")) && bi!="") {
       pend[bi]=1; if (bi==id) { seen=1; interrupted=0 }
      } else if (length(bt)>12 && substr(bt, length(bt)-11)=="_tool_result" && bu!="") {
       done[bu]=1; if (bu==id) answered=1
      }
     }
     bt=""; bi=""; bu=""
    }
   } else if (c=="[") { if (d==1 && ad==1) { ev=0; ck="" }; ad++ }
   else if (c=="]") { ad--; if (ad==0) break }
   else if (d==1 && ad==1 && ev && c!=" " && c!="\t") { ev=0; ck="" }
  }
 }
 return ht
}
function cxex(nm) {
 return (nm=="exec_command" || nm=="shell" || nm=="shell_command" || nm=="container.exec" || nm=="local_shell" || nm=="exec")
}
function ptop(l, n, i, c, nc, d, q, e, b, ck, ev, vb) {
 tt=""; ts=""; tm=""; tc=""; n=length(l); d=0; q=0; e=0; ck=""; ev=0
 for (i=1; i<=n; i++) {
  c=substr(l, i, 1)
  if (q) {
   if (e) { if (d==1) b=b c; e=0 }
   else if (c=="\\") e=1
   else if (c=="\"") {
    q=0
    if (d==1) {
     if (ev) { if (ck=="type") tt=b; ev=0; ck="" } else ck=b
    }
   } else if (d==1) b=b c
  } else {
   if (d==0) { if (c==" " || c=="\t" || c=="\r") continue; if (c=="{") { d=1; continue }; return }
   if (c=="\"") { q=1; e=0; b="" }
   else if (c==":" && d==1 && ck!="") ev=1
   else if (c=="," && d==1) { ev=0; ck="" }
   else if (c=="{" || c=="[") { if (d==1) { ev=0; ck="" }; d++ }
   else if (c=="}" || c=="]") { d--; if (d==0) break }
   else if (d==1 && ev && c!=" " && c!="\t" && c!="\r") {
    vb=c
    while (i+1<=n) { nc=substr(l, i+1, 1); if (nc=="," || nc=="}" || nc==" " || nc=="\t" || nc=="\r") break; i++; vb=vb nc }
    if (ck=="isSidechain") ts=vb; else if (ck=="isMeta") tm=vb; else if (ck=="isCompactSummary") tc=vb
    ev=0; ck=""
   }
  }
 }
}
{
 ptop($0); norm=$0; gsub(/[ \t]*:[ \t]*/, ":", norm)
 if (cx=="1") {
  if (tt=="event_msg") {
   if (index(norm, "\"type\":\"task_started\"")>0 || index(norm, "\"type\":\"user_message\"")>0) rcx()
   else if (index(norm, "\"type\":\"turn_aborted\"")>0 || index(norm, "\"type\":\"task_complete\"")>0 || index(norm, "\"type\":\"thread_rolled_back\"")>0) {
    if (v2=="1" && seen) interrupted=1; rcx()
   } else if (index(norm, "\"type\":\"item_completed\"")>0) {
    if (index(norm, "\"item\":{\"type\":\"UserMessage\"")>0) rcx()
    else if (index(norm, "\"type\":\"CommandExecution\"")>0 && index(norm, "\"status\":\"in_progress\"")==0) {
     for (ei=1; ei<=en; ei++) {
      ec=eord[ei]; if ((ec in pend) && !(ec in done)) { done[ec]=1; if (ec==id) answered=1; break }
     }
    }
   }
  } else if (tt=="response_item") {
   if (index(norm, "\"type\":\"function_call\"")>0 || index(norm, "\"type\":\"custom_tool_call\"")>0) {
    cid=jstr($0, "call_id")
    if (cid!="") {
     cn=jstr($0, "name")
     if (index(norm, "\"type\":\"function_call\"")>0 && cn=="wait") {
      wc=estr(norm, "cell_id")
      if (wc!="") { w2c[cid]=wc; if ((wc in c2c) && !(c2c[wc] in done)) next }
     }
     if (!(cid in pend) && cxex(cn)) eord[++en]=cid
     pend[cid]=1; if (cid==id) { seen=1; interrupted=0 }
    }
   } else if (index(norm, "\"type\":\"function_call_output\"")>0) {
    cid=jstr($0, "call_id")
    if (cid!="") {
     done[cid]=1; if (cid==id) answered=1
     if (cid in w2c) {
      wc=w2c[cid]
      if (wc in c2c) {
       ec=c2c[wc]
       if (index($0, "Script running with cell ID ")>0) { nc=cidof($0); if (nc!="") c2c[nc]=ec }
       else { done[ec]=1; if (ec==id) answered=1 }
      }
     }
    }
   } else if (index(norm, "\"type\":\"custom_tool_call_output\"")>0) {
    cid=jstr($0, "call_id")
    if (cid!="") {
     if (index($0, "Script running with cell ID ")>0) { nc=cidof($0); if (nc!="") c2c[nc]=cid }
     else { done[cid]=1; if (cid==id) answered=1 }
    }
   }
  }
 } else {
  if (ts=="true" || tt=="progress") next
  if (tt=="user") {
   if (seen && index(norm, "Request interrupted by user")>0) interrupted=1
   ht=0; if (index(norm, "tool_result")>0) ht=scb($0, 1)
   if (!ht && tm!="true" && tc!="true") rmap(pend)
  } else if (tt=="assistant") {
   if (index(norm, "\"type\":\"tool_use\"")>0 || (v2=="1" && index(norm, "\"type\":\"server_tool_use\"")>0) || index(norm, "_tool_result\"")>0) scb($0, 0)
  }
 }
}
END {
 for (k in done) delete pend[k]
 if (answered || interrupted) exit 25
 if (!seen || !(id in pend)) exit 26
 for (k in pend) if (k!=id) exit 26
 exit 0
}'
  _irc=$?
  [ "$_irc" -eq 0 ] || exit "$_irc"
}`
	}

	subAgySurveyTrust := ""
	if isAgySurveyGate {
		subAgySurveyTrust = `if [ "$gate" = asurvey ]; then
  [ "$kind" = agy ] || exit 3
  [ "$len" = keys ] && [ "$#" -eq 1 ] || exit 4
  case "$1" in 0|1|2|3) ;; *) exit 4 ;; esac
  case $agy in ''|*[!0-9a-f]*) exit 4 ;; esac
  [ "${#agy}" -eq 16 ] || exit 4
  command -v sha256sum >/dev/null 2>&1 || exit 11
  _agy_verify_survey() {
    _agy_read_box || return 11
    [ -z "$box" ] || return 10
    _asurvey_ag=$(printf '%s\n' "$ags" | _agy_guard_pipe 2>/dev/null)
    [ "$_asurvey_ag" = waiting ] && return 9
    [ "$_asurvey_ag" = survey ] || return 10
    _asurvey_sd=$(printf '%s\n' "$ags" | _agy_dig16_pipe)
    [ "$_asurvey_sd" = "$agy" ] || return 10
    return 0
  }
  _agy_verify_survey || exit $?
  sleep 0.08
  front_or_exit 3
  _agy_verify_survey || exit $?
  typing=1
  if [ "$mode" = tmux ]; then
    check_tmux_pane || exit 22
    tcmd send-keys -t "$p" -l "$1" 9>&- || exit 6
  else
    HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "$1" >/dev/null 2>&1 9>&- || exit 6
  fi
  _asurvey_i=0
  while [ "$_asurvey_i" -lt 6 ]; do
    _asurvey_i=$((_asurvey_i + 1))
    sleep 0.1
    _agy_read_ansi || continue
    _asurvey_ag=$(printf '%s\n' "$ags" | _agy_guard_pipe 2>/dev/null)
    [ "$_asurvey_ag" != survey ] && exit 0
  done
  exit 5
fi`
	} else if isAgyTrustGate {
		subAgySurveyTrust = `if [ "$gate" = atrust ]; then
  [ "$kind" = agy ] || exit 3
  [ "$len" = keys ] && [ "$#" -eq 0 ] || exit 4
  case $agy in ''|*[!0-9a-f]*) exit 4 ;; esac
  [ "${#agy}" -eq 16 ] || exit 4
  command -v sha256sum >/dev/null 2>&1 || exit 11
  _agy_read_trust() {
    _agy_read_ansi || return 11
    if ! _atrust_out=$(printf '%s\n' "$ags" | _agy_trust_pipe 2>/dev/null); then
      _atrust_ag=$(printf '%s\n' "$ags" | _agy_guard_pipe 2>/dev/null)
      [ "$_atrust_ag" = waiting ] && return 9
      return 10
    fi
    _atrust_sel=$(printf '%s\n' "$_atrust_out" | LC_ALL=C sed -n '1p')
    _atrust_dig=$(printf '%s\n' "$_atrust_out" | LC_ALL=C sed '1d' | sha256sum | cut -c1-16)
    [ "$_atrust_dig" = "$agy" ] || return 10
    return 0
  }
  _agy_send_tk() {
    if [ "$mode" = tmux ]; then
      check_tmux_pane || exit 22
      tcmd send-keys -t "$p" "$1" 9>&- || exit 6
    else
      HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" "$2" >/dev/null 2>&1 9>&- || exit 6
    fi
  }
  _agy_read_trust || exit $?
  typing=1
  if [ "$agy_tact" = exit ]; then
    _agy_send_tk Escape esc
  else
    if [ "$_atrust_sel" = 1 ]; then
      _agy_send_tk Up up
      _atrust_m=0 _atrust_i=0
      while [ "$_atrust_i" -lt 4 ]; do
        _atrust_i=$((_atrust_i + 1))
        sleep 0.1
        front_or_exit 23
        if _agy_read_trust && [ "$_atrust_sel" = 0 ]; then _atrust_m=1; break; fi
      done
      [ "$_atrust_m" = 1 ] || exit 23
    fi
    front_or_exit 3
    _agy_send_tk Enter enter
  fi
  _atrust_i=0
  while [ "$_atrust_i" -lt 8 ]; do
    _atrust_i=$((_atrust_i + 1))
    sleep 0.1
    if [ "$agy_tact" = exit ]; then
      front
      _atrust_frc=$?
      [ "$_atrust_frc" -eq 22 ] && exit 22
      [ "$_atrust_frc" -ne 0 ] && exit 0
    fi
    if ! _agy_read_ansi; then
      continue
    fi
    if ! printf '%s\n' "$ags" | _agy_trust_pipe >/dev/null 2>&1; then exit 0; fi
  done
  exit 5
fi`
	}

	subReplyCheck := `dv_check_enter() { exit 20; }
reply_check_digit() { exit 21; }
reply_check_same() { exit 10; }`
	if isReplyGate {
		subReplyCheck = `dv_check_enter() {
  _dv_saved_k=$k
  case $dvwant in ''|*[!0-9a-f]*) exit 20;; esac
  if [ "$dv_moved" = 1 ]; then sleep 0.15; fi
  front_or_exit 3
  k=$_dv_saved_k
  if [ "$mode" = tmux ]; then
    check_tmux_pane || exit 22
    dvs=$(tcmd capture-pane -p -t "$p" 2>/dev/null 9>&-) || exit 20
    check_tmux_pane || exit 22
  else dvs=$(HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible 2>/dev/null 9>&-) || exit 20; fi
  [ -n "$dvs" ] || exit 20
  printf '%s\n' "$dvs" | DVSELPIPE 2>/dev/null || exit 20
}
_repdig_pipe() { REPLYDIGITPIPE; }
reply_check_digit() {
  _rd_saved_k=$k
  _rd_digit=$1
  [ "$dv" != reply ] || exit 21
  front_or_exit 3
  k=$_rd_saved_k
  if [ "$mode" = tmux ]; then
    lk=$(mktemp) || exit 21
    check_tmux_pane || { rm -f "$lk"; lk=; exit 22; }
    tcmd capture-pane -p -t "$p" >"$lk" 2>/dev/null 9>&- || { rm -f "$lk"; lk=; check_tmux_pane || exit 22; exit 21; }
    check_tmux_pane || { rm -f "$lk"; lk=; exit 22; }
  else
    lk=$(mktemp) || exit 21
    if [ -n "$agyreply" ] || [ "$kind" = agy ]; then
      { ` + herdrTailSh(`"$p"`, false) + `; } >"$lk" || { rm -f "$lk"; lk=; exit 21; }
    else
      HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible >"$lk" 2>/dev/null 9>&- || { rm -f "$lk"; lk=; exit 21; }
    fi
  fi
  [ -s "$lk" ] || { rm -f "$lk"; lk=; exit 21; }
  case $gate in
  replycd:*)
    lk2=$(mktemp) || { rm -f "$lk"; lk=; exit 21; }
    cat "$lk" | steady_pipe | countdown_pipe >"$lk2"
    _cs=$(LC_ALL=C sed -n '1p' "$lk2")
    d=$(LC_ALL=C sed '1d' "$lk2" | sha256sum)
    rm -f "$lk2"; lk2=
    case $_cs in ''|*[!0-9]*) rm -f "$lk"; lk=; exit 10;; esac
    [ "$_cs" -ge "$_cdmin" ] && [ "$_cs" -le "$_cdmax" ] && [ "${d%% *}" = "$_cdhash" ] || { rm -f "$lk"; lk=; exit 10; }
    cat "$lk" | _repdig_pipe 2>/dev/null || { rm -f "$lk"; lk=; exit 21; } ;;
  reply:*)
    cat "$lk" | _repdig_pipe 2>/dev/null || { rm -f "$lk"; lk=; exit 21; }
    d=$(cat "$lk" | steady_pipe | sha256sum)
    [ "${d%% *}" = "${gate#reply:}" ] || { rm -f "$lk"; lk=; exit 20; } ;;
  esac
  rm -f "$lk"; lk=
}
reply_check_same() {
  if [ "$mode" = tmux ]; then
    tmux_cap
  else
    lk=$(mktemp) || exit 10
    if [ -n "$agyreply" ] || [ "$kind" = agy ]; then
      { ` + herdrTailSh(`"$p"`, false) + `; } >"$lk" || { rm -f "$lk"; lk=; exit 10; }
    else
      HERDR_SOCKET_PATH=$sock herdr pane read "$p" --source visible >"$lk" 2>/dev/null 9>&- || { rm -f "$lk"; lk=; exit 10; }
    fi
  fi
  [ -s "$lk" ] || { rm -f "$lk"; lk=; exit 10; }
  case $gate in
  replycd:*)
    lk2=$(mktemp) || { rm -f "$lk"; lk=; exit 10; }
    cat "$lk" | steady_pipe | countdown_pipe >"$lk2"
    _cs=$(LC_ALL=C sed -n '1p' "$lk2")
    d=$(LC_ALL=C sed '1d' "$lk2" | sha256sum)
    rm -f "$lk2" "$lk"; lk2=; lk=
    case $_cs in ''|*[!0-9]*) exit 10;; esac
    [ "$_cs" -ge "$_cdmin" ] && [ "$_cs" -le "$_cdmax" ] && [ "${d%% *}" = "$_cdhash" ] || exit 10 ;;
  *)
    d=$(cat "$lk" | steady_pipe | sha256sum); rm -f "$lk"; lk=
    [ "${d%% *}" = "${gate#reply:}" ] || exit 10 ;;
  esac
}`
	}

	script = strings.ReplaceAll(script, "AGYBOXHELPERS_BLOCK", subAgyBoxHelpers)
	script = strings.ReplaceAll(script, "AGYCLEARDRAFT_BLOCK", subAgyClearDraft)
	script = strings.ReplaceAll(script, "AGYSURVEYTRUST_BLOCK", subAgySurveyTrust)
	script = strings.ReplaceAll(script, "REPLYCHECK_BLOCK", subReplyCheck)
	subAgyBox, subAgyHasText, subAgyMeta, subAgyGuard := compactAwkPipe(agyBoxPipe), compactAwkPipe(agyBoxHasTextPipe), compactAwkPipe(agyBoxMetaPipe), compactAwkPipe(agyScreenGuardPipe)
	subAgyQDig := "return 1"
	if isAgySendNowGate {
		subAgyQDig = compactAwkPipe(agyQueueDigestPipe)
	}
	subAgyDig16 := "return 1"
	if isAgySurveyGate || (strings.HasPrefix(gate, "aescp:") && len(strings.TrimPrefix(gate, "aescp:")) == 16) {
		subAgyDig16 = compactAwkPipe(agyScreenDigest16Pipe)
	}
	subAgyTrust := "return 1"
	if isAgyTrustGate {
		subAgyTrust = compactAwkPipe(agyTrustPipe)
	}
	subOCBox, subDVBox, subDVSel, subCountdown := compactAwkPipe(ocBoxPipe), compactAwkPipe(devinBoxPipe), compactAwkPipe(devinApprovalSelectedPipe), compactAwkPipe(countdownPipe)
	if !isAgyGate {
		if isLookGate {
			subAgyHasText, subAgyMeta = "return 1", "return 1"
		} else {
			subAgyBox, subAgyHasText, subAgyMeta, subAgyGuard = "return 1", "return 1", "return 1", "return 1"
		}
	} else {
		needAgyGuard := isAgyGuardGate || isAgyBoxGate
		if !needAgyGuard {
			subAgyGuard = "return 1"
		}
		if strings.HasPrefix(gate, "areplyv2:") || strings.HasPrefix(gate, "areply:") || isAgyTrustGate {
			subAgyBox, subAgyHasText, subAgyMeta = "return 1", "return 1", "return 1"
		} else if isAgyGuardGate {
			subAgyHasText = "return 1"
			if isAgySurveyGate {
				subAgyMeta = "return 1"
			}
		}
	}
	if gate == "" || isAgyGate || isLookGate {
		subOCBox, subDVBox, subDVSel, subCountdown = "return 1", "return 1", "return 1", "return 1"
	} else {
		if !strings.HasPrefix(gate, "ofree:") {
			subOCBox = "return 1"
		}
		if !strings.HasPrefix(gate, "dfree:") && !strings.HasPrefix(gate, "dreply:") {
			subDVBox, subDVSel = "return 1", "return 1"
		}
		if !strings.HasPrefix(gate, "replycd:") && !strings.HasPrefix(gate, "creplycd:") && !strings.HasPrefix(gate, "oreplycd:") && !strings.HasPrefix(gate, "lookcd:") {
			subCountdown = "return 1"
		}
	}

	subCardAwk := "exit 1"
	if strings.HasPrefix(gate, "card:") {
		subCardAwk = compactAwkPipe(cardRegionAwk)
	}
	subOwnerAwk := compactAwkPipe(claudeOwnerAwk)
	subPaletteAwk := compactAwkPipe(claudePaletteAwk)
	subBoxAwk := compactAwkPipe(claudeBoxAwk)
	subRawBoxAwk := "exit 1"
	if strings.HasPrefix(gate, "rawbox:") {
		subRawBoxAwk = compactAwkPipe(claudeBoxRawAwk)
	}
	subSqueezeAwk := compactAwkPipe(claudeBoxSqueezeAwk)
	subReplyDigit := compactAwkPipe(replyDigitCheckPipe)
	subSteady := compactAwkPipe(steadyPipe)
	subLookDigest := compactAwkPipe(lookDigestPipe)
	subLookNorm := compactAwkPipe(lookNormPipe)
	subRawLook := "return 1"
	if strings.HasPrefix(gate, "rawlook:") {
		subRawLook = compactAwkPipe(rawLookDigestPipe)
	}
	if isAgyBoxGate || isAgyGuardGate || isLookGate {
		subCardAwk, subOwnerAwk, subPaletteAwk, subBoxAwk, subSqueezeAwk, subReplyDigit, subSteady, subLookNorm, subRawLook = "exit 1", "exit 1", "exit 1", "exit 1", "exit 1", "return 1", "return 1", "return 1", "return 1"
		if !isLookGate && (!strings.HasPrefix(gate, "aescp:") || len(strings.TrimPrefix(gate, "aescp:")) == 16) {
			subLookDigest = "return 1"
		}
	}
	if gate == "look" {
		subLookDigest = "return 1"
	}

	script = strings.ReplaceAll(script, "CARDAWK", subCardAwk) // (see convo_card.go)
	script = strings.ReplaceAll(script, "RAWLOOKDIGEST", subRawLook)
	script = strings.ReplaceAll(script, "LOOKDIGEST", subLookDigest)
	script = strings.ReplaceAll(script, "LOOKNORM", subLookNorm)
	script = strings.ReplaceAll(script, "9>&-", "8>&- 9>&-")
	script = strings.ReplaceAll(script, "STEADYSCREEN", subSteady)
	script = strings.ReplaceAll(script, "COUNTDOWNSCREEN", subCountdown)
	script = strings.ReplaceAll(script, "OCBOXPIPE", subOCBox)              // (see convo_opencode_input.go)
	script = strings.ReplaceAll(script, "AGYBOXPIPE", subAgyBox)            // (see convo_agy_input.go)
	script = strings.ReplaceAll(script, "AGYBOXHASTEXTPIPE", subAgyHasText) // (see convo_agy_input.go)
	script = strings.ReplaceAll(script, "AGYBOXMETAPIPE", subAgyMeta)       // (see convo_agy_input.go)
	script = strings.ReplaceAll(script, "AGYSCREENGUARDPIPE", subAgyGuard)  // (see convo_agy_input.go)
	script = strings.ReplaceAll(script, "AGYSCREENDIG16", subAgyDig16)      // (see convo_agy_input.go)
	script = strings.ReplaceAll(script, "AGYTRUSTPIPE", subAgyTrust)        // (see convo_agy_input.go)
	script = strings.ReplaceAll(script, "AGYQDIGPIPE", subAgyQDig)          // (see convo_agy_input.go)
	script = strings.ReplaceAll(script, "DVBOXPIPE", subDVBox)              // (see convo_devin_input.go)
	script = strings.ReplaceAll(script, "DVSELPIPE", subDVSel)              // (see convo_devin_input.go)
	script = strings.ReplaceAll(script, "REPLYDIGITPIPE", subReplyDigit)    // (see convo_reply.go)
	script = strings.ReplaceAll(script, "OWNERAWK", subOwnerAwk)            // (see convo_view.go)
	script = strings.ReplaceAll(script, "PALETTEAWK", subPaletteAwk)
	script = strings.ReplaceAll(script, "RAWBOXAWK", subRawBoxAwk)
	script = strings.ReplaceAll(script, "BOXAWK", subBoxAwk)
	script = strings.ReplaceAll(script, "SQUEEZEAWK", subSqueezeAwk)
	script = compactConvoShellScript(script)
	script = strings.ReplaceAll(script, "CHECKCLAUDEINST_BLOCK", subCheckClaudeInst)
	cmd := "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(session) + " " + sshx.QuoteShell(pane) + " " +
		strconv.FormatInt(pid, 10) + " " + strconv.FormatInt(start, 10) + " " + n + " " + sshx.QuoteShell(socket) + " " + sshx.QuoteShell(sid) + " " + strconv.Itoa(max(0, min(read, 60))) + " " + sshx.QuoteShell(gate) + " " + sshx.QuoteShell(inst.ID) + " " + sshx.QuoteShell(inst.LogPath)
	for _, k := range keys {
		cmd += " " + sshx.QuoteShell(k)
	}
	return cmd
}

// convoSending lets one message at a time go to a pane: two typed at once
// would interleave (one's text, the other's, then both Enters: one message).
// A turn is given back once the host's command has really ended, not when
// the request gives up; a pane no one is sending to is forgotten.
var convoSending = paneTurns{m: map[string]*paneTurn{}}

// convoTurnKey names a pane's turn: its session's, and the pane.
func convoTurnKey(session, pane string) string { return session + "\x00" + pane }

type paneTurns struct {
	mu sync.Mutex
	m  map[string]*paneTurn
}

type paneTurn struct {
	ch chan struct{} // (of one: whose turn it is)
	n  int           // having it or waiting for it
}

func (p *paneTurns) take(ctx context.Context, key string) (release func(), ok bool) {
	p.mu.Lock()
	t := p.m[key]
	if t == nil {
		t = &paneTurn{ch: make(chan struct{}, 1)}
		p.m[key] = t
	}
	t.n++
	p.mu.Unlock()
	leave := func() {
		p.mu.Lock()
		if t.n--; t.n == 0 {
			delete(p.m, key)
		}
		p.mu.Unlock()
	}
	select {
	case t.ch <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-t.ch; leave() }) }, true
	case <-ctx.Done():
		leave()
		return nil, false
	}
}

// What the conversation presses in the agent's pane, in herdr's names and
// tmux's: stop (Escape), send a queued message now (Claude Code's Ctrl+X
// Ctrl+S, which stops what it was doing to take the message in), the next
// permission mode (Shift+Tab), and send a message (its text, then Enter:
// see sendText).
var convoKeys = map[string]struct {
	audit string
	herdr []string
	tmux  []string
}{
	"interrupt": {"convo.interrupt", []string{"esc"}, []string{"Escape"}},
	// Escape for a dialog of Claude Code's own (/usage, a picker), only
	// while one is open: closed meanwhile, it would stop a turn begun since.
	"close_dialog": {"convo.close_dialog", []string{"esc"}, []string{"Escape"}},
	// A panel of its own, shown here and worked from here (see convo_panel.go).
	"panel_screen": {"convo.panel_screen", nil, nil},
	"panel":        {"convo.panel", nil, nil},
	"send_now":     {"convo.send_now", []string{"ctrl+x", "ctrl+s"}, []string{"C-x", "C-s"}},
	"mode":         {"convo.mode", []string{"shift+tab"}, []string{"BTab"}}, // (Claude Code's next permission mode)
	"models":       {"convo.models", nil, nil},                              // (its picker read: see convo_model.go)
	"model":        {"convo.model", nil, nil},
	"effort":       {"convo.effort", nil, nil}, // (its slider: see convo_effort.go)
	// Looking for a message that was typed and has not turned up in the
	// log: nothing is pressed, the screen is read (see convo_sent.go).
	"sent_missing": {"convo.sent_missing", nil, nil},
	// Enter for such a message, seen still in the input (see convo_sent.go).
	"sent_enter": {"convo.sent_enter", nil, nil},
	// A key of Claude Code's card above its box (see convo_card.go).
	"card": {"convo.card", nil, nil},
	// Send or clear unsent text in the agent's terminal input box (see convo_box_draft.go).
	"box_draft": {"convo.box_draft", nil, nil},
	// Claude Code's suggestion of the next message: nothing is pressed, the
	// screen is read with its colours (see convo_suggest.go).
	"suggest": {"convo.suggest", nil, nil},
	"send":    {"convo.send", nil, nil}, // (typed by convoSendCommand)
	// An answer to what Claude Code asks: its screen read, then keys or a
	// line (see convo_reply.go).
	"screen": {"convo.screen", nil, nil},
	"reply":  {"convo.reply", nil, nil},
	// One of Claude Code's own commands on the session (see commandText),
	// only while it is idle.
	"command": {"convo.command", nil, nil},
}

// commandTextCheck normalizes and validates a one-line session command:
// /compact (with what to keep, if said), /rename with the name, /clear, /new,
// or a Codex read-only command. Returns "" as the error code when accepted.
func commandTextCheck(s string) (string, string) {
	t, code := sendTextCheck(s)
	if code != "" {
		return "", code
	}
	if len(t) > 2000 {
		return "", "text_too_long"
	}
	if strings.ContainsAny(t, "\n\t") {
		return "", "text_invalid"
	}
	switch {
	case t == "/compact" || t == "/clear" || t == "/new" || strings.HasPrefix(t, "/compact "):
	case strings.HasPrefix(t, "/rename ") && strings.TrimSpace(t[len("/rename "):]) != "":
	case codexLooks[t]: // (a Codex's only: see codexCommand)
	default:
		return "", "bad_request"
	}
	return t, ""
}

// commandText: a command on the session the page may send, one line:
// /compact (with what to keep, if said), /rename with the name, /clear.
func commandText(s string) (string, bool) {
	t, code := commandTextCheck(s)
	return t, code == ""
}

// screenMode reads the permission mode off the bottom of Claude Code's
// screen ("⏵⏵ accept edits on (shift+tab to cycle)", "⏸ plan mode on"…),
// in the log's names; "" when it does not say.
func screenMode(screen string) string {
	lines := strings.Split(screen, "\n")
	// (Under the input's box, below its last rule: not the thread above.)
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "────") {
			lines = lines[i+1:]
			break
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		// (Its own line begins with its mark.)
		t := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(t, "⏵") && !strings.HasPrefix(t, "⏸") {
			continue
		}
		l := strings.ToLower(t)
		for _, m := range screenModes {
			if strings.Contains(l, m.on) {
				return m.mode
			}
		}
	}
	return ""
}

var screenModes = []struct{ on, mode string }{
	{"accept edits on", "acceptEdits"},
	{"plan mode on", "plan"},
	{"auto mode on", "auto"},
	{"bypass permissions on", "bypassPermissions"},
	{"don't ask on", "dontAsk"},
	{"manual mode on", "default"},
}

// maxSendText is the most a message sent from the agents page may hold (in
// bytes): herdr takes far more in one request (120 KB tried).
const maxSendText = 100 << 10

// normalizeSendText cleans user text before it is typed into a terminal pane
// (kept identical to web/src/terminal/sendText.ts:normalizeSendText):
//   - U+2028, U+2029, \v (0x0B), \f (0x0C), U+0085 (NEL), \r\n, \r -> \n
//   - remaining C0 control characters (other than \t and \n) and 0x7F–0x9F are
//     deleted so no control key or escape sequence (including ESC 0x1B) reaches
//     the terminal.
func normalizeSendText(s string) string {
	dirty := false
	for _, r := range s {
		if r == '\r' || r == '\v' || r == '\f' || r == '\u0085' || r == '\u2028' || r == '\u2029' ||
			(r < 0x20 && r != '\n' && r != '\t') || (r >= 0x7f && r <= 0x9f) {
			dirty = true
			break
		}
	}
	if !dirty {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
		switch r {
		case '\r':
			b.WriteByte('\n')
			if i < len(s) && s[i] == '\n' {
				i++
			}
		case '\n', '\t':
			b.WriteRune(r)
		case '\v', '\f', '\u0085', '\u2028', '\u2029':
			b.WriteByte('\n')
		default:
			if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
				continue
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sendTextCheck normalizes a message and checks that it is valid UTF-8,
// non-blank after normalization, and within maxSendText bytes. Returns "" as
// the error code when accepted, or "text_invalid" / "text_too_long".
func sendTextCheck(s string) (string, string) {
	if !utf8.ValidString(s) {
		return "", "text_invalid"
	}
	s = normalizeSendText(s)
	if strings.TrimSpace(s) == "" {
		return "", "text_invalid"
	}
	if len(s) > maxSendText {
		return "", "text_too_long"
	}
	return s, ""
}

// sendText is a message as it may be typed into a pane: valid UTF-8,
// normalized via normalizeSendText, non-blank, and within maxSendText bytes.
func sendText(s string) (string, bool) {
	t, code := sendTextCheck(s)
	return t, code == ""
}

// POST /api/sessions/{id}/conversation/interrupt {"pane","pid","start","session"}
// POST /api/sessions/{id}/conversation/send-now (the same)
// POST /api/sessions/{id}/conversation/send (the same, and "text")
//
// Presses Escape in the pane (what Claude Code takes as "stop"), or Ctrl+X
// Ctrl+S (send the messages queued now), for the Claude Code process the
// conversation shows. The process is looked for again first: if that pane
// no longer runs it (another program, a restart), nothing is pressed and
// the answer is 409. Not with the terminal's own input: that goes to
// whatever pane is in front by the time it arrives.
func (s *Server) apiConversationInterrupt(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "interrupt")
}

// POST /api/sessions/{id}/conversation/close-dialog (the same as interrupt):
// Escape, only while Claude Code says a dialog of its own is open (409
// no_dialog where it no longer is: nothing pressed).
func (s *Server) apiConversationCloseDialog(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "close_dialog")
}

func (s *Server) apiConversationSendNow(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "send_now")
}

// POST /api/sessions/{id}/conversation/mode (the same as interrupt, and "mode")
//
// Presses Shift+Tab: Claude Code goes on to its next permission mode. It
// writes the mode to its log only with the next message, so the answer
// says it as the screen shows it ({"ok":true,"mode":"plan"}; "" when the
// screen does not say). With "mode", Shift+Tab until the screen shows that
// one (see convoModeTo).
func (s *Server) apiConversationMode(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "mode")
}

// POST /api/sessions/{id}/conversation/models (the same as interrupt)
// POST /api/sessions/{id}/conversation/model (the same, and "model")
//
// The models Claude Code's picker offers ({"models":[{"label","desc",
// "current"}]}), or the session switched to one of them for this session
// only ({"ok":true,"model":…}): see modelFlow. Its log then says so.
func (s *Server) apiConversationModels(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "models")
}

func (s *Server) apiConversationModel(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "model")
}

// modeLines: the screen read after a key, for what (the mode's line).
// For "send", res.Out is unused (taken() verifies the box inside the script),
// so reading the screen again after Enter would only add latency and risk
// turning a completed send into exit 8 ("unknown").
func modeLines(what string) int {
	if what == "mode" {
		return 8
	}
	return 0
}

// sendLines: of the screen after a send, how much is read to see whether the
// words are still in Claude Code's input box (its end: the box and what
// follows it, a long message wrapped over many lines in it).
const sendLines = 60

// sendOut: what a send's command may print (its screen, wide lines and
// all): more than that fails the command, and a message typed was then
// said not known to have gone.
const sendOut = 256 << 10

// Send types a message into the agent's pane and presses Enter (Claude Code
// queues it while it works), as the terminal's composer would, but into that
// pane only: what herdr has in front, or the terminal shows, is not changed.
// POST /api/sessions/{id}/conversation/command (as a send, the text one of
// commandText's) → {"ok": true}; 409 agent_busy where it is not idle.
func (s *Server) apiConversationCommand(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "command")
}

func (s *Server) apiConversationSend(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "send")
}

type convoPressBody struct {
	Pane    string `json:"pane"`
	PID     int64  `json:"pid"`
	Start   int64  `json:"start"`
	Session string `json:"session"`
	Text    string `json:"text"`   // (send)
	Model   string `json:"model"`  // (model: as the picker names it)
	Effort  string `json:"effort"` // (effort: a level of effortLevels)
	Mode    string `json:"mode"`   // (mode: the one to go to, of convoModes; none: the next)
	// (reply: the screen answered, as screen gave it, and the keys
	// pressed (of replyKeys, up to 4) or the text typed and Enter.)
	Digest       string   `json:"digest"`
	ScreenDigest string   `json:"screen_digest"`
	Keys         []string `json:"keys"`
	Choice       string   `json:"choice"`
	InstanceID   string   `json:"instance_id"`
	// (reply, Claude Code's: the text pasted into the row its prompt
	// lets the person write in — a question's "Type something.", a
	// permission's amend, a plan's "Tell Claude what to change" — and
	// no Enter: the page looks, then presses it. plans/5-claude-own-words.md)
	Fill bool `json:"fill"`
	// Queue: (a message to Codex) queued after its turn, not into it.
	Queue bool `json:"queue"`
	// QueueIfBusy: (a message to Codex) decide at send time from Codex's live
	// screen whether it is currently working; if busy, queue via Tab instead of
	// steering with Enter. Ignored for other agents.
	QueueIfBusy bool `json:"queue_if_busy"`
	// Immediate: (a message to Antigravity CLI) submitted with Alt+M to
	// bypass queuing and join the current turn right away.
	Immediate bool `json:"immediate"`
	// RequireInitialSession: (send auto-continue after initial_session_created)
	// re-verifies on the server that the bound session is still an empty 0-turn
	// initial session before typing anything.
	RequireInitialSession bool `json:"require_initial_session,omitempty"`
	Live                  bool `json:"live"` // (panel: the terminal shown as it is, not a panel of its own)
	// (card: its key, and the card as the page shows it.)
	Key  string     `json:"key"`
	Card *convoCard `json:"card"`
	// (box_draft: "send" or "clear", with the digest of the box/screen shown;
	// on "clear", optional expected_text verifies exact draft ownership before
	// clearing so edited terminal drafts are never wiped.)
	Action       string `json:"action"`
	ExpectedText string `json:"expected_text,omitempty"`
	// (sent_missing: how long ago it was sent (ms, by the page's clock),
	// and "log" to look only in the subagents' logs for where it went,
	// not at the screen.)
	Ago  int64  `json:"ago"`
	Only string `json:"only"`
}

func (s *Server) convoPress(w http.ResponseWriter, r *http.Request, what string) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var b convoPressBody
	err := readJSON(r, &b)
	s.convoPressWithBody(w, r, what, sess, b, err)
}

var (
	sendCheckFailedMaxRetries  = 2
	sendCheckFailedRetryDelay  = 300 * time.Millisecond
	sendCheckFailedRetryWindow = 2 * time.Second
	sendCheckFailedNow         = time.Now
	sendCheckFailedSleep       = gatedSleep

	sendScreenChangedMaxRetries = 2
	sendScreenChangedRetryDelay = 180 * time.Millisecond
	sendCombinedMaxRetries      = 2

	// Transient no_input pre-type retry schedules on what=="send" (before any
	// bytes/keys are sent). Overridable in tests.
	sendNoInputRetryDelays = []time.Duration{
		180 * time.Millisecond,
		320 * time.Millisecond,
		500 * time.Millisecond,
	}
	sendInitialNoInputRetryDelays = []time.Duration{
		200 * time.Millisecond,
		350 * time.Millisecond,
		550 * time.Millisecond,
		800 * time.Millisecond,
		1200 * time.Millisecond,
	}

	initialSessionLogMaxBytes   = 256 << 10
	initialSessionLogReaderMu   sync.RWMutex
	initialSessionLogReaderHook func(ctx context.Context, sess *term.Session, agent, logPath string) ([]byte, bool)
)

const (
	pressRetryNone          = 0
	pressRetryCheckFailed   = 1
	pressRetryScreenChanged = 2
	pressRetryNoInput       = 3

	agyNoLogSentinelPrefix = "agy-nolog:"
)

// convoPressWithBody: a plain message that the host could not check (exit 24,
// nothing written) or refused before typing due to a transient screen refresh
// (exit 10 in pre_type/pre_submit with 0 keys sent) is tried again from the
// start, every check made anew, at most sendCombinedMaxRetries times total
// within sendCheckFailedRetryWindow. Turn-1 sends on NO_SESSION that hit a
// transient startup no_input before any keys are sent retry up to
// len(sendInitialNoInputRetryDelays) times so locate and screen blockers are
// freshly re-evaluated.
func (s *Server) convoPressWithBody(w http.ResponseWriter, r *http.Request, what string, sess *term.Session, b convoPressBody, err error) {
	if sess != nil && sess.CurrentPersistence() == persistACP {
		s.convoPressAgyACP(w, r, what, sess, b, err)
		return
	}
	deadline := sendCheckFailedNow().Add(sendCheckFailedRetryWindow)
	tries := sendCheckFailedMaxRetries
	screenTries := sendScreenChangedMaxRetries
	totalCap := sendCombinedMaxRetries
	noInputTries := 0
	if what != "send" || b.Queue || b.Fill || err != nil {
		tries = 0
		screenTries = 0
		totalCap = 0
	}
	if what == "send" && !b.Fill && err == nil && (isInitialNoSession(b.Session) || b.RequireInitialSession) {
		noInputTries = len(sendInitialNoInputRetryDelays)
	}
	checkN, screenN, noInputN := 0, 0, 0
	for {
		total := checkN + screenN
		kind := s.convoPressAttempt(w, r, what, sess, b, err, sendAttempt{
			repeat:      total > 0,
			last:        checkN >= tries || total >= totalCap,
			lastScreen:  screenN >= screenTries || total >= totalCap,
			noInputN:    noInputN,
			lastNoInput: noInputN >= noInputTries,
			deadline:    deadline,
		})
		switch kind {
		case pressRetryCheckFailed:
			checkN++
		case pressRetryScreenChanged:
			screenN++
		case pressRetryNoInput:
			noInputN++
			deadline = sendCheckFailedNow().Add(sendCheckFailedRetryWindow)
		default:
			return
		}
	}
}

// sendAttempt: which try of a message this is (convoPressWithBody).
type sendAttempt struct {
	repeat      bool // (one was refused before this: what could not be read is no longer let pass)
	last        bool
	lastScreen  bool
	noInputN    int
	lastNoInput bool
	deadline    time.Time
}

func isInitialNoSession(sid string) bool {
	return sid == "" || sid == convoNoSession || sid == "NO_SESSION"
}

func initialSessionLogCommand(pid int64, logPath string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = initialSessionLogMaxBytes
	}
	pidArg := ""
	if pid > 0 {
		pidArg = strconv.FormatInt(pid, 10)
	}
	if strings.HasPrefix(logPath, agyNoLogSentinelPrefix) {
		sid := strings.ToLower(strings.TrimPrefix(logPath, agyNoLogSentinelPrefix))
		if !sessionUUID.MatchString(sid) || pid <= 0 {
			return "sh -c 'exit 3'"
		}
		// Antigravity CLI opens */presence/<uuid>.lock before Turn 1 while
		// brain/<uuid>/.system_generated/logs/transcript_full.jsonl does not
		// exist on disk yet. Verify via /proc/$pid/fd/* that this exact PID
		// holds that lock, reject symlinks or predated files/dirs, and return
		// any existing transcript bytes (or empty stdout when absent -> 0 turns).
		script := `[ -n "$2" ] && [ -d "/proc/$2" ] || exit 3; ` +
			`pm=$(stat -c %Y "/proc/$2" 2>/dev/null) || exit 3; ` +
			`case "$pm" in ''|*[!0-9]*) exit 3 ;; esac; ` +
			`nl=$(printf '\nx'); nl=${nl%x}; base=; lock=; ` +
			`for fd in "/proc/$2"/fd/*; do ` +
			`l=$(readlink "$fd" 2>/dev/null) || continue; ` +
			`case $l in *"$nl"*) continue;; ` +
			`*/presence/*.lock) id=${l##*/}; id=${id%.lock}; id=$(printf '%s' "$id" | tr 'A-F' 'a-f'); ` +
			`if [ "$id" = "$1" ]; then base=${l%/presence/*}; lock=$l; break; fi ;; esac; ` +
			`done; ` +
			`[ -n "$base" ] || exit 3; ` +
			`[ ! -L "$lock" ] || exit 1; ` +
			`if [ -e "$lock" ]; then lm=$(stat -c %Y "$lock" 2>/dev/null) || exit 3; case "$lm" in ''|*[!0-9]*) exit 3 ;; esac; [ $((lm + 5)) -ge "$pm" ] || exit 3; fi; ` +
			`[ ! -L "$base/brain" ] && [ ! -L "$base/brain/$1" ] && [ ! -L "$base/brain/$1/.system_generated" ] && [ ! -L "$base/brain/$1/.system_generated/logs" ] || exit 1; ` +
			`if [ -d "$base/brain/$1" ]; then dm=$(stat -c %Y "$base/brain/$1" 2>/dev/null) || exit 3; case "$dm" in ''|*[!0-9]*) exit 3 ;; esac; [ $((dm + 5)) -ge "$pm" ] || exit 3; fi; ` +
			`for f in "$base/brain/$1/.system_generated/logs/transcript_full.jsonl" "$base/brain/$1/.system_generated/logs/transcript.jsonl"; do ` +
			`[ ! -L "$f" ] || exit 1; ` +
			`if [ -e "$f" ]; then [ -f "$f" ] || exit 1; ` +
			`fm=$(stat -c %Y "$f" 2>/dev/null) || exit 3; case "$fm" in ''|*[!0-9]*) exit 3 ;; esac; [ $((fm + 5)) -ge "$pm" ] || exit 3; ` +
			`sz=$(wc -c < "$f" 2>/dev/null) || exit 1; [ "$sz" -le ` + strconv.Itoa(maxBytes) + ` ] || exit 2; cat -- "$f"; fi; ` +
			`done`
		return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(sid) + " " + sshx.QuoteShell(pidArg)
	}
	script := `[ ! -L "$1" ] && [ -f "$1" ] && [ ! -L "${1%/*}" ] || exit 1; ` +
		`[ -n "$2" ] && [ -d "/proc/$2" ] || exit 3; ` +
		`pm=$(stat -c %Y "/proc/$2" 2>/dev/null) || exit 3; ` +
		`fm=$(stat -c %Y "$1" 2>/dev/null) || exit 3; ` +
		`now=$(date +%s 2>/dev/null) || exit 3; ` +
		`case "$pm:$fm:$now" in *[!0-9:]*|:*|*:*:|*::*) exit 3 ;; esac; ` +
		`[ $((fm + 5)) -ge "$pm" ] || exit 3; ` +
		`[ $((now - fm)) -le 30 ] || exit 4; ` +
		`sz=$(wc -c < "$1" 2>/dev/null) || exit 1; [ "$sz" -le ` + strconv.Itoa(maxBytes) + ` ] || exit 2; cat -- "$1"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(logPath) + " " + sshx.QuoteShell(pidArg)
}

func (s *Server) readInitialSessionLog(ctx context.Context, sess *term.Session, agent string, pid int64, logPath string) ([]byte, bool) {
	initialSessionLogReaderMu.RLock()
	hook := initialSessionLogReaderHook
	initialSessionLogReaderMu.RUnlock()
	if hook != nil {
		return hook(ctx, sess, agent, logPath)
	}
	logPath = strings.TrimSpace(logPath)
	if pid <= 0 || logPath == "" || sess == nil || sess.Client() == nil {
		return nil, false
	}
	tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, err := sshx.Exec(tctx, sess.Client(), initialSessionLogCommand(pid, logPath, initialSessionLogMaxBytes), initialSessionLogMaxBytes+64, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
	if err != nil {
		return nil, false
	}
	return res.Out, true
}

func jsonFieldNonEmpty(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte(`""`)) && !bytes.Equal(trimmed, []byte("{}")) && !bytes.Equal(trimmed, []byte("[]"))
}

func initialSessionLineAllowed(agent string, line []byte) bool {
	if !json.Valid(line) {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(line, &obj); err != nil || obj == nil {
		return false
	}
	readStr := func(m map[string]json.RawMessage, k string) string {
		var s string
		if raw, ok := m[k]; ok {
			_ = json.Unmarshal(raw, &s)
		}
		return s
	}
	switch agent {
	case "codex":
		switch readStr(obj, "type") {
		case "session_meta":
			// Reject paginated/rewound/forked sessions that inherit history from a parent log.
			if !codexHeadStarts(append(append([]byte(nil), line...), '\n')) {
				return false
			}
			var payload map[string]json.RawMessage
			if raw, ok := obj["payload"]; ok && len(bytes.TrimSpace(raw)) > 0 {
				if err := json.Unmarshal(raw, &payload); err != nil {
					return false
				}
				for _, k := range []string{"history_base", "forked_from_id", "parent_thread_id", "parent_session_id", "parent_id"} {
					if jsonFieldNonEmpty(payload[k]) {
						return false
					}
				}
			}
			return true
		case "turn_context":
			var payload map[string]json.RawMessage
			if raw, ok := obj["payload"]; ok && len(bytes.TrimSpace(raw)) > 0 {
				if err := json.Unmarshal(raw, &payload); err != nil {
					return false
				}
				for _, k := range []string{"message", "user_message", "prompt", "input"} {
					if jsonFieldNonEmpty(payload[k]) {
						return false
					}
				}
			}
			return true
		default:
			// Reject response_item, event_msg, compacted, or any unknown record type.
			return false
		}
	case "claude":
		switch readStr(obj, "type") {
		case "system":
			sub := readStr(obj, "subtype")
			if sub != "" && sub != "init" {
				return false
			}
			if jsonFieldNonEmpty(obj["message"]) || jsonFieldNonEmpty(obj["content"]) || jsonFieldNonEmpty(obj["summary"]) {
				return false
			}
			return true
		case "file-history-snapshot", "permission-mode", "custom-title", "agent-name":
			return !jsonFieldNonEmpty(obj["message"]) && !jsonFieldNonEmpty(obj["summary"])
		default:
			return false
		}
	case "agy":
		// Antigravity 0-turn initial transcript_full.jsonl must be completely
		// empty (handled before line iteration); reject any non-empty JSON line
		// so unknown/untyped records can never pass as 0-turn.
		return false
	default:
		return false
	}
}

// initialSessionLogHasZeroUserTurns reports whether raw log bytes represent a
// brand-new initial session with strictly allowed initialization metadata only,
// 0 incomplete JSON lines, 0 parent/history chains, 0 user/assistant/summary
// turns, and 0 queued messages. Any ambiguity fails closed.
func initialSessionLogHasZeroUserTurns(agent string, raw []byte) bool {
	switch agent {
	case "claude", "codex", "agy":
	case "opencode":
		return parseOpenCodeZeroCheck(raw, 0)
	default:
		return false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	for _, rawLine := range bytes.Split(raw, []byte("\n")) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		if !initialSessionLineAllowed(agent, line) {
			return false
		}
	}
	data := raw
	if data[len(data)-1] != '\n' {
		data = append(append([]byte(nil), data...), '\n')
	}
	p := convo.New(agent)
	p.Feed(data)
	if p.Trimmed() || len(p.Queued()) > 0 || len(p.Since(0)) > 0 {
		return false
	}
	return true
}

// isInitialSessionCreated proves that a 409 agent_changed during what=="send"
// occurred solely because the exact same running process (pid, start) bound on
// NO_SESSION just initialized its first empty session (0 completed user turns),
// never because of a process restart or /new / /resume onto a non-empty session.
func (s *Server) isInitialSessionCreated(ctx context.Context, sess *term.Session, b convoPressBody, front *convoProc) bool {
	if !isInitialNoSession(b.Session) {
		return false
	}
	return s.verifyZeroTurnInitialSession(ctx, sess, b, front)
}

// verifyZeroTurnInitialSession checks that front is the exact same foreground
// process (pid, start) with a real newly created 0-turn session (file log for
// claude/codex/agy, presence-lock check for agy before transcript creation, or
// read-only SQLite zero_check for opencode) whose timestamp does not predate
// process start. Used both when emitting initial_session_created and when
// re-verifying require_initial_session=true.
func (s *Server) verifyZeroTurnInitialSession(ctx context.Context, sess *term.Session, b convoPressBody, front *convoProc) bool {
	if front == nil || !front.fg || front.agent == "pi" {
		return false
	}
	if b.PID <= 0 || b.Start <= 0 || front.pid != b.PID || front.start != b.Start {
		return false
	}
	if front.sid == "" || isInitialNoSession(front.sid) {
		return false
	}
	// Reject sessions whose recorded last write predates this process start
	// (e.g. /resume of an older empty session file).
	if front.started > 0 && front.wrote > 0 && front.wrote+5000 < front.started {
		return false
	}
	if front.agent == "opencode" {
		return s.verifyOpenCodeZeroTurnInitialSession(ctx, sess, front)
	}
	logPath := strings.TrimSpace(front.log)
	if logPath == "" {
		if front.agent == "agy" && sessionUUID.MatchString(strings.ToLower(front.sid)) {
			logPath = agyNoLogSentinelPrefix + strings.ToLower(front.sid)
		} else {
			return false
		}
	}
	raw, ok := s.readInitialSessionLog(ctx, sess, front.agent, front.pid, logPath)
	if !ok {
		return false
	}
	return initialSessionLogHasZeroUserTurns(front.agent, raw)
}

func isPreTypeScreenChanged(what string, b convoPressBody, gate string, press []string, inBox, codexQueued bool, err error, meta *gatedRefusalMeta) bool {
	if what != "send" || b.Fill || b.Queue || codexQueued || inBox || gate == "" || press != nil {
		return false
	}
	if meta != nil && meta.KeysSent > 0 {
		return false
	}
	stage := gatedErrorStage(err, meta)
	return stage == "pre_type" || stage == "pre_submit"
}

func (s *Server) convoPressAttempt(w http.ResponseWriter, r *http.Request, what string, sess *term.Session, b convoPressBody, err error, try sendAttempt) (retryKind int) {
	keys := convoKeys[what]
	var text string
	var textCode string
	textOK := true
	switch what {
	case "send", "sent_missing", "sent_enter":
		text, textCode = sendTextCheck(b.Text)
		textOK = textCode == ""
	case "command":
		text, textCode = commandTextCheck(b.Text)
		textOK = textCode == ""
	case "reply":
		if b.Fill {
			if len(b.Keys) == 0 {
				text, textCode = fillTextCheck(b.Digest, b.Text)
				textOK = textCode == ""
			} else {
				textOK = false
			}
		} else {
			text, textCode = replyTextCheck(b.Digest, b.Keys, b.Text) // (keys, or a line: its own rules)
			textOK = textCode == ""
		}
	default:
		textOK = b.Text == ""
	}
	otherBad := false
	if what == "panel" {
		if b.Text != "" || !panelOK(b.Keys, b.Digest) {
			otherBad = true
		}
	}
	expectedText := ""
	if what == "box_draft" {
		if b.Text != "" || (b.Action != "send" && b.Action != "clear") {
			otherBad = true
		} else if b.Action == "clear" && b.ExpectedText != "" {
			if b.Digest != "" && !hexDigest.MatchString(b.Digest) {
				otherBad = true
			} else {
				expectedText, textCode = sendTextCheck(b.ExpectedText)
				textOK = textCode == ""
			}
		} else if !hexDigest.MatchString(b.Digest) {
			otherBad = true
		}
	}
	if b.ExpectedText != "" && (what != "box_draft" || b.Action != "clear") {
		otherBad = true
	}
	if b.RequireInitialSession && what != "send" {
		otherBad = true
	}
	if b.Action != "" && what != "box_draft" {
		otherBad = true
	}
	if b.Fill && what != "reply" {
		otherBad = true
	}
	if b.Live && what != "panel" {
		otherBad = true
	}
	if what != "reply" && what != "panel" && what != "box_draft" && (b.Digest != "" || len(b.Keys) > 0) {
		otherBad = true
	}
	if b.ScreenDigest != "" && what != "close_dialog" {
		otherBad = true
	}
	if what == "model" && (b.Model == "" || len(b.Model) > 128 || strings.ContainsFunc(b.Model, func(r rune) bool { return r < 0x20 || r == 0x7f })) {
		otherBad = true
	}
	if what == "effort" && effortLevel(b.Effort) < 0 && b.Effort != "default" && b.Effort != "none" && b.Effort != "minimal" {
		otherBad = true
	}
	// (A Codex's effort, with its model: a label its picker shows, compared, never typed.)
	if what == "model" && (len(b.Effort) > 32 || strings.ContainsFunc(b.Effort, func(r rune) bool { return r < 0x20 || r == 0x7f })) {
		otherBad = true
	}
	if b.Mode != "" && (what != "mode" || !convoModes[b.Mode]) {
		otherBad = true
	}
	if err != nil || otherBad {
		writeError(w, http.StatusBadRequest, "bad_request", "the pane, the process (and, to send, a message) are required")
		return
	}
	if !textOK {
		switch textCode {
		case "text_too_long":
			writeError(w, http.StatusBadRequest, "text_too_long", "the message exceeds the length limit")
		case "text_invalid":
			writeError(w, http.StatusBadRequest, "text_invalid", "the message is empty or cannot be sent")
		default:
			writeError(w, http.StatusBadRequest, "bad_request", "the pane, the process (and, to send, a message) are required")
		}
		return
	}
	if what == "close_dialog" && b.Session == "" && b.PID > 0 && b.Start > 0 && hex16Digest.MatchString(b.ScreenDigest) {
		b.Session = convoNoSession
	}
	if b.PID <= 0 || b.Start <= 0 || !(convoUUID.MatchString(b.Session) || ocSessionID.MatchString(b.Session) || devinSessionID.MatchString(b.Session)) ||
		(sess.CurrentPersistence() == "herdr" && !herdrPane.MatchString(b.Pane)) || (sess.CurrentPersistence() == "tmux" && !tmuxPane.MatchString(b.Pane)) {
		writeError(w, http.StatusBadRequest, "bad_request", "the pane and the process are required")
		return
	}
	if sess.CurrentPersistence() != "herdr" && sess.CurrentPersistence() != "tmux" {
		writeError(w, http.StatusConflict, "unsupported", "only in tmux and herdr sessions")
		return
	}
	// Every attempt is audited, with what it was for and what became of it
	// ("typed", "refused" or "unknown"; why, when nothing was pressed).
	var replyRW *replyRefusalResponseWriter
	if what == "reply" {
		replyRW = newReplyRefusalWriter(w)
		w = replyRW
	}
	perfStart := time.Now()
	modelsFastKept := false
	outcome, reason := "refused", ""
	replyGateForLog := ""
	replyStage := "pre_submit"
	replyKeyIndex := 0
	replyKeysSent := 0
	replyPromptRegion := ""
	var replyPromptStruct *convo.PromptSemantic
	replyScreenText := ""
	replyScreenFromCache := false
	replyAgentName := ""
	replyAgentVersion := ""
	var replyLogExpected *ReplyRefusalLogExpected
	defer func() {
		if retryKind != pressRetryNone {
			return
		}
		s.perfRecordPress(what, perfStart, outcome, reason, modelsFastKept, sess.HostID)
		// (Another process found in the pane, by whichever check — this
		// one's, or a mode's, model's or effort's own on the host: the
		// conversation looked for again before its next answer. Made before
		// the answer goes out: written, it is sent once this returns.)
		if reason == "agent_changed" {
			s.convoRelocNow(sess, b.Pane)
		}
		if outcome == "typed" {
			switch what {
			case "send", "sent_enter", "box_draft", "reply":
				s.convoRelocIfNoLog(sess, b.Pane)
			}
		}
		if reason == "pane_moved" || reason == "pane_not_in_session" {
			s.revokeTmuxPaneMoved(sess, b.Pane)
		}
		if outcome == "typed" && sess.CurrentPersistence() == "tmux" {
			switch what {
			case "send", "reply", "interrupt", "command", "mode", "panel", "card", "sent_enter", "box_draft":
				s.nudgeTmuxWatch(sess)
			}
		}
		// Run audit before enqueuing the async refusal record so the background
		// refusal worker never contends with this request's SQLite audit write.
		if !(what == "suggest" && reason != "no_screen") && !(what == "panel_screen" && reason != "no_screen") {
			actx, acancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer acancel()
			detail := map[string]any{"session": sess.ID, "pane": b.Pane, "pid": b.PID, "start": b.Start, "claude_session": b.Session, "outcome": outcome}
			if what == "send" {
				detail["length"] = len(text) // (what was said is not kept)
			}
			if what == "command" {
				detail["command"] = strings.Fields(text)[0] // (its words, a name say, are not kept)
			}
			if reason != "" {
				detail["reason"] = reason
			}
			s.audit(r.WithContext(actx), keys.audit, sess.HostName, detail)
		}
		if replyRW != nil {
			if what == "reply" && outcome != "typed" && reason != "" && reason != "signed_out" && reason != "bad_request" {
				status, errCode, errMsg, _ := replyRW.parsedError()
				if status != http.StatusUnauthorized && status != http.StatusBadRequest {
					var uid int64
					if u := currentUser(r); u != nil {
						uid = u.ID
					}
					screenSource := ""
					if replyScreenFromCache && replyScreenText != "" {
						screenSource = replyRefusalScreenSourceCache
					}
					rec := ReplyRefusalRecord{
						UserID:        uid,
						HostID:        sess.HostID,
						HostName:      sess.HostName,
						Pane:          b.Pane,
						Agent:         replyAgentName,
						AgentVersion:  replyAgentVersion,
						GateType:      gateTypeOf(replyGateForLog),
						Stage:         replyStage,
						KeyIndex:      replyKeyIndex,
						Reason:        reason,
						ErrorCode:     errCode,
						ErrorMessage:  errMsg,
						ParserVersion: convo.PromptSemanticVersion,
						KeysSent:      replyKeysSent,
						PromptStruct:  replyPromptStruct,
						PromptRegion:  replyPromptRegion,
						ScreenText:    replyScreenText,
						ScreenSource:  screenSource,
						LogExpected:   replyLogExpected,
					}
					s.enrichReplyRefusalFromSession(sess, b.Pane, &rec)
					if s.enqueueReplyRefusal(rec) {
						replyRW.markRefusalRecorded()
					}
				}
			}
			replyRW.writeResponse()
		}
	}()
	expiry, err := s.requestAuthDeadline(r)
	if err != nil {
		reason = "signed_out"
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	// (A message once on its way is not cut short by the page going away — a
	// phone's browser put aside just after Send — between its words and the
	// Enter that sends them, or the look after that Enter. A sign-out, the
	// login's end and the step's time still end it.)
	parent := r.Context()
	if what == "send" {
		parent = context.WithoutCancel(parent)
	}
	ctx, cancel := context.WithDeadline(parent, expiry)
	defer cancel()
	step := 15 * time.Second
	if what == "send" {
		step = 30 * time.Second // (locate + draft check + gated paste/Enter/taken on busy hosts; under frontend SEND_MS=45s)
	} else if what == "models" || what == "model" || what == "effort" || (what == "mode" && b.Mode != "") {
		step = 45 * time.Second // (several steps on the host: see modelFlow, convoModeTo)
	}
	ctx, cancelStep := context.WithTimeout(ctx, step)
	defer cancelStep()
	untrack := s.trackPending(currentUser(r).ID, &liveSocket{loginHash: loginHash(r), hostID: sess.HostID, cancel: cancel})
	defer untrack()
	// A login ended meanwhile cancels the request: say that, not "the host".
	signedOut := func() bool {
		if !s.requestAuthValid(context.WithoutCancel(r.Context()), r) {
			reason = "signed_out"
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return true
		}
		return false
	}
	// (One thing at a time to a pane, a message or keys (and an answer, see
	// replyToPaneWithInstance), from the check to its last key; once its command is on
	// its way, given back when that has ended.)
	// (An answer's lock first, then the pane's turn: as herdr's own answer takes them, see replyToPaneWithInstance.)
	// (A list asked for of a process found here before, and kept: answered
	// with nothing asked of the host — neither its pane's turn nor the scan
	// of its processes. Nothing is typed for it.)
	if what == "models" && (s.keptModelsOf(w, ctx, sess, b.Pane, b.PID, b.Start, b.Session, &outcome, &reason) ||
		s.keptAgyModels(w, ctx, sess, b.Pane, b.PID, b.Start, b.Session, &outcome, &reason) ||
		s.keptCodexModels(w, ctx, sess, b.Pane, b.PID, b.Start, b.Session, &outcome, &reason)) {
		modelsFastKept = true
		return
	}
	var answer *paneReply
	// (Given back once the host's command has ended, not when this request
	// gives up on it: an operation still on its way there holds the pane.)
	unlockAnswer, answerHeld := func() {}, false
	defer func() {
		if !answerHeld {
			unlockAnswer()
		}
	}()
	// Physical-pane lock (cross-connection) for all mutating/key operations so
	// sends, replies, mode/model switches and rewinds never interleave across
	// separate Corral connections to the same pane.
	if what != "suggest" && what != "screen" && what != "panel_screen" && what != "sent_missing" {
		lock, err := s.replies.lock(ctx, s.convoReplyKey(sess, b.Pane))
		if err != nil {
			reason = "busy"
			writeError(w, http.StatusTooManyRequests, "busy", "an earlier answer to this pane is still under way")
			return
		}
		var once sync.Once
		unlockAnswer = func() { once.Do(func() { s.replies.unlock(lock) }) }
		if what == "reply" {
			// Dedup by prompt instance ID when known so consecutive
			// identical-text prompts with distinct tool_use IDs never collide,
			// while double-clicking the same prompt is still blocked.
			// One prompt is answered in several replies (a cursor move, then
			// Enter; one per tab of a multi-question prompt; the review's
			// Submit), all with the same instance: a repeat is the same
			// instance answered again from the same state, not merely the
			// same instance.
			wantInst := s.normalizeInstanceID(b.InstanceID)
			wantState := ""
			if se, ok := s.semScreens.get(semScreenKey(sess.ID, b.Pane, b.Digest)); ok {
				if se.screenText != "" && replyScreenText == "" {
					replyScreenText = se.screenText
					replyScreenFromCache = true
				}
				if replyLogExpected == nil {
					replyLogExpected = logExpectedFromSemEntry(se)
				}
				if se.toolVersion != "" && replyAgentVersion == "" {
					replyAgentVersion = se.toolVersion
				}
				if wantInst == "" {
					wantInst = se.instanceID
				}
				if se.sem != nil {
					wantState = se.sem.FullHash
				}
			}
			dupAnswered := time.Since(lock.at) < answeredFor && lock.repeats(b.Digest, s.dedupAgentSession(b.Session), wantInst, wantState)
			if dupAnswered {
				reason = "already_answered"
				writeError(w, http.StatusConflict, "already_answered", "this screen was just answered; look again before answering")
				return
			}
			answer = lock
		}
	}
	turn, ok := convoSending.take(ctx, convoTurnKey(sess.ID, b.Pane))
	if !ok {
		reason = "busy"
		writeError(w, http.StatusTooManyRequests, "busy", "another message to this agent is still being sent")
		return
	}
	rawTurn := turn
	turn = func() {
		rawTurn()
		unlockAnswer()
	}
	answerHeld = true
	defer func() { turn() }()

	socket := s.herdrSocks.get(sess.ID)
	// Fast path for herdr inline PanelWindow (panel_screen and live panel keys):
	// talk directly over herdr's Unix socket (~1ms) instead of spawning a full-host
	// /proc scan + serial SSH shells (~1500ms) on every poll and keypress.
	if sess.CurrentPersistence() == "herdr" && socket != "" && (what == "panel_screen" || (what == "panel" && b.Live)) {
		hp, hasPane := s.herdrSocks.paneOf(sess.ID, b.Pane)
		agyPane := s.isAgyHerdrPane(sess.ID, b.Pane)
		codexPane := hasPane && isCodexAgent(hp.Agent)
		if what == "panel_screen" {
			release := turn
			turn = func() {}
			agentKind := herdrAgentKind(hp.Agent, agyPane)
			waiting := hasPane && hp.AgentStatus == "blocked"
			if s.convoHerdrPanelScreen(w, ctx, sess, b.Pane, socket, agentKind, waiting, &outcome, &reason, release) {
				return
			}
			turn = release
		} else if !(hasPane && isDevinAgent(hp.Agent)) {
			// (Devin live panel keys go through the full convoPress path below
			// so PID, start time, session lock, and herdr conflict checks run.)
			if codexPane && panelLetter.MatchString(b.Keys[0]) && !hexDigest.MatchString(b.Digest) {
				reason = "bad_request"
				writeError(w, http.StatusBadRequest, "bad_request", "a key to Codex's terminal goes with the screen it was pressed on")
				return
			}
			if agyPane {
				s.agyPressed(sess, b.Pane)
				defer s.agyPressed(sess, b.Pane)
			}
			release := turn
			turn = func() {}
			claudePane := hasPane && herdrAgentKind(hp.Agent, agyPane) == "claude"
			if s.convoHerdrPanelKey(w, ctx, sess, b.Pane, socket, claudePane, agyPane, codexPane, b.Keys[0], b.Digest, b.PID, b.Start, &outcome, &reason, release) {
				return
			}
			turn = release
		}
	}
	// (A press to a herdr pane's Codex — send, interrupt, model/models, mode,
	// effort, command: its process and thread told by the same short look
	// (codexFront), not a full scan of every process on the host. Using the
	// same identity path for model switching as for sending avoids spurious
	// 409 agent_changed when a Codex thread is bound by pane title. Where that
	// look does not tell it for sure: the scan, as before.)
	var front *convoProc
	var l convoLocated
	if codexFrontAction(what) && sess.CurrentPersistence() == "herdr" {
		tFast := time.Now()
		front = s.codexFront(ctx, sess, socket, b.Pane)
		if front != nil {
			s.perfObserve("locate.fast", tFast, "codex_front", sess.HostID, "")
		}
	}
	if front == nil {
		tmuxTarget := "" // (the pane's own terminal, for whether a process is the pane's)
		if sess.CurrentPersistence() == "tmux" {
			tmuxTarget = b.Pane
		}
		var plan herdrFastPlan
		if sess.CurrentPersistence() == "herdr" && b.Pane != "" && socket != "" {
			hp, hasPane := s.herdrSocks.paneOf(sess.ID, b.Pane)
			pi := s.herdrPaneProcessInfo(ctx, sess, socket, b.Pane)
			plan = planHerdrFastLocate(pi, b.Pane, hp, hasPane)
		}
		wantSID := s.herdrWantSID(sess, b.Pane)
		if sess.CurrentPersistence() == "tmux" {
			s.ensureTmuxTarget(ctx, sess)
		}
		for attempt := 0; attempt < 2; attempt++ {
			tmuxName := sess.CurrentTmuxSession()
			boundID := sess.CurrentTmuxSessionID()
			boundSrv, boundSock := sess.CurrentTmuxServerIdentity()
			if boundSock == "" || !isValidTmuxSocket(boundSock) {
				boundSock = tmuxSocketOf(sess)
			}
			params := proto.AgentLocateParams{
				Mode:          sess.CurrentPersistence(),
				TmuxName:      tmuxName,
				TmuxPane:      tmuxTarget,
				TmuxSessionID: boundID,
				TmuxServerPID: boundSrv,
				TmuxSocket:    boundSock,
			}
			cmd := convoLocateCommand(sess.CurrentPersistence(), tmuxName, tmuxTarget)
			if sess.CurrentPersistence() == "tmux" && (tmuxTarget != "" || boundID != "" || boundSrv != "" || boundSock != "") {
				cmd = convoLocateTmuxWithIdentity(tmuxName, boundID, boundSrv, boundSock, tmuxTarget)
			}
			fastTry := attempt == 0 && plan.mode != herdrFastFull
			if fastTry {
				if plan.mode == herdrFastPIDs {
					params = proto.AgentLocateParams{Mode: "herdr", ShellPID: plan.shellPID, PIDs: plan.pids}
					cmd = convoLocatePidsCommand(plan.shellPID, plan.pids)
				} else {
					params = proto.AgentLocateParams{Mode: sess.CurrentPersistence(), TmuxName: tmuxName, TmuxSessionID: boundID, TmuxServerPID: boundSrv, TmuxSocket: boundSock, Only: "opencode"}
					if sess.CurrentPersistence() == "tmux" && (boundID != "" || boundSrv != "" || boundSock != "") {
						cmd = convoLocateWithSession("tmux", tmuxName, "", "", "opencode", boundID, boundSrv, boundSock)
					} else {
						cmd = convoLocateOpenCodeCommand(sess.CurrentPersistence(), tmuxName)
					}
				}
			}
			op := "locate.full"
			if fastTry {
				op = "locate.fast"
			}
			tLoc := time.Now()
			var out []byte
			var err error
			var usedCorrald bool
			if cout, ok := s.tryCorraldLocate(ctx, sess, params); ok {
				out = cout
				usedCorrald = true
			}
			if !usedCorrald {
				lr, err := sshx.Exec(ctx, sess.Client(), cmd, convoLocateMax, sshx.ExecOptions{Interactive: pressInteractive(what), AwaitSlot: pressSlotWait(what)})
				out, _ = lr.Out, err
				if err != nil {
					s.perfLocate(op, tLoc, err, 0, sess.HostID)
				}
				if errors.Is(err, sshx.ErrBusy) {
					reason = "ssh_channels_busy"
					writeSSHChannelsBusy(w)
					return
				}
				if err != nil && fastTry {
					if signedOut() {
						return
					}
					continue
				}
				// (A scan cut short, by its size or a failure, may leave out the agent
				// started last: what it found does not decide where keys go.)
				if err != nil {
					if signedOut() {
						return
					}
					reason = "host_error"
					writeError(w, http.StatusBadGateway, "host_error", "the host did not answer")
					return
				}
			}
			_ = err
			l = parseConvoLocate(string(out))
			if !l.noProc {
				if fastTry {
					s.recordLocatedProcs(sess, l, false, b.Pane, tLoc)
				} else {
					s.recordLocatedProcs(sess, l, true, "", tLoc)
				}
			}
			s.perfLocate(op, tLoc, nil, len(l.procs), sess.HostID)
			if fastTry {
				if plan.mode == herdrFastPIDs {
					if p, ok := fastLocateAccept(l, b.Pane, socket, wantSID); ok && !l.noProc && p != nil && p.pid == b.PID && p.start == b.Start && p.sid == b.Session {
						front = p
						break
					}
					continue
				}
				if !l.noProc && ocPaneOwn(l.procs, b.Pane, socket) {
					break
				}
				continue
			}
			break
		}
		if front == nil {
			if sess.CurrentPersistence() == "tmux" && b.Pane != "" && l.paneOther {
				reason = "pane_not_in_session"
				writeError(w, http.StatusForbidden, "pane_not_in_session", "pane does not belong to this tmux session")
				return
			}
			// The process must be the one the pane's conversation shows now (chosen
			// as reading chooses it): a Claude Code started inside it since, or a
			// restart, is not the one the press was asked for.
			tty := l.paneTTY // (tmux: the pane's terminal, active or not)
			if sess.CurrentPersistence() == "tmux" && b.Pane != "" && l.paneMissing {
				s.revokeTmuxPaneMoved(sess, b.Pane)
			} else {
				front = pickConvoProc(l.procs, sess.CurrentPersistence(), b.Pane, socket, l.tmuxPID, tty, wantSID)
			}
			// A Codex whose log its daemon keeps: the session this gateway gave
			// that very process when it read its conversation (not the one asked
			// of it, which is no word on what the pane runs).
			if front != nil && front.agent == "codex" && front.log == "" {
				// (Not where and when it began instead, which is no proof: where
				// what was read is weak, or a read holds it, nothing is typed.)
				log, sid, why := s.convoBound(ctx, sess, b.Pane, front.pid, front.start)
				switch {
				case sid != "":
					front.log, front.sid = log, sid
				case why == "busy":
					reason = "busy"
					writeError(w, http.StatusTooManyRequests, "busy", "its conversation is being read: try again in a moment")
					return
				case why == "fresh" && b.Session == convoNoSession:
					freshOK, freshErr := s.codexStillFresh(ctx, sess, socket, b.Pane, front.pid, front.start, pressInteractive(what))
					if errors.Is(freshErr, sshx.ErrBusy) {
						reason = "ssh_channels_busy"
						writeSSHChannelsBusy(w)
						return
					}
					if freshOK {
						// (Read with no log, as the page shows it, and none begun since
						// — its first message, from the page: 11-15, a Codex begun in
						// the terminal could not be written to from the page at all.)
						front.sid = convoNoSession
					} else if sess.CurrentPersistence() == "tmux" {
						namedOK, namedErr := s.codexTmuxNamedNow(ctx, sess, front, l, pressInteractive(what))
						if errors.Is(namedErr, sshx.ErrBusy) {
							reason = "ssh_channels_busy"
							writeSSHChannelsBusy(w)
							return
						}
						if !namedOK {
							front.sid = ""
						}
					} else {
						front.sid = ""
					}
				case sess.CurrentPersistence() == "tmux" && why != "busy":
					// (Named, its pane's title showing that name now, looked at
					// now: as a herdr pane's codexFront — codexTmuxNamed.)
					namedOK, namedErr := s.codexTmuxNamedNow(ctx, sess, front, l, pressInteractive(what))
					if errors.Is(namedErr, sshx.ErrBusy) {
						reason = "ssh_channels_busy"
						writeSSHChannelsBusy(w)
						return
					}
					if !namedOK {
						front.sid = ""
					}
				default:
					// (Weak, none, or another's: agent_changed below — what is shown
					// is checked anew, by the scan; nothing is typed by a log's age.)
					front.sid = ""
				}
			}
			// An OpenCode: the session it is at now, asked anew (it may have gone to
			// another since it was read; one that cannot be told is not typed to).
			if front != nil && front.agent == "opencode" {
				var why string
				var ocErr error
				front.sid, why, ocErr = s.ocSessionOfInteractive(ctx, sess, front, b.Pane, l, pressInteractive(what))
				if errors.Is(ocErr, sshx.ErrBusy) {
					reason = "ssh_channels_busy"
					writeSSHChannelsBusy(w)
					return
				}
				if why != "" {
					front.sid = ""
				}
			}
		}
	}
	// Devin: require a verified session lock held by this pane's devin acp child
	// and refuse whenever herdr's reported session disagrees with the lock.
	// Before the first message (sid == convoNoSession), model listing/switching
	// is allowed when herdr does not report a conflicting session ID (every
	// keypress is still verified against PID/start/no-lock + screen digest).
	if front != nil && front.agent == "devin" && what != "panel_screen" && what != "reply" {
		if (what == "models" || what == "model" || what == "effort") && front.sid == convoNoSession {
			if sess != nil && sess.CurrentPersistence() == "herdr" && b.Pane != "" {
				if herdrSID := s.herdrSocks.sid(sess.ID, b.Pane); herdrSID != "" {
					reason = "cannot_verify"
					writeError(w, http.StatusConflict, "cannot_verify", "Devin's session lock conflicts with herdr's session for this pane: reply in its terminal")
					return
				}
			}
		} else if code, msg, ok := s.devinSessionVerify(sess, front, b.Pane); !ok {
			reason = code
			writeError(w, http.StatusConflict, code, msg)
			return
		}
	}
	// (A Codex's screen only looked at — what it does now, for the page to
	// say: nothing typed — needs it to be the same process, its thread not
	// told for sure (a daemon's Codex is often bound weakly, 11-15); one told
	// to be another is not this conversation's.)
	lookOnly := (what == "suggest" || (what == "screen" && b.Session == convoNoSession)) && front != nil && front.agent == "codex"
	if what == "reply" && front != nil && front.pid == b.PID && front.start == b.Start &&
		((front.agent == "agy" && (!s.screenMatchV2On() || b.InstanceID == "" || front.sid != b.Session)) || front.agent == "devin" || (front.agent == "opencode" && (!s.screenMatchV2On() || s.shouldRefuseOpenCodeHerdrReplyWithIdentity(sess, b.Pane, readonlyApprovalIdentity{
			SID:   front.sid,
			PID:   front.pid,
			Start: front.start,
		})))) {
		reason = errCodeApprovalTerminalOnly
		writeApprovalTerminalOnly(w)
		return
	}
	agyCloseInitialSID := what == "close_dialog" && front != nil && front.agent == "agy" && b.Session == convoNoSession && hex16Digest.MatchString(b.ScreenDigest)
	if front == nil || front.pid != b.PID || front.start != b.Start || (front.sid != b.Session && !(lookOnly && front.sid == "") && !(agyCloseInitialSID && front.sid != "")) {
		reason = "agent_changed"
		if what == "send" && !b.RequireInitialSession && s.isInitialSessionCreated(ctx, sess, b, front) {
			writeErrorExtra(w, http.StatusConflict, "agent_changed", "that pane no longer runs this agent", map[string]any{
				"reason":           "initial_session_created",
				"verified_session": front.sid,
			})
			return
		}
		writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this agent")
		return
	}
	if agyCloseInitialSID && front.sid != "" {
		b.Session = front.sid
	}
	// P0-1: When the frontend auto-continues with require_initial_session=true,
	// re-verify right before typing that the target session is STILL a 0-turn
	// initial session (never switched via /resume or already written to).
	if what == "send" && b.RequireInitialSession {
		if !s.verifyZeroTurnInitialSession(ctx, sess, b, front) {
			reason = "agent_changed"
			writeError(w, http.StatusConflict, "agent_changed", "that session is no longer empty; review before sending")
			return
		}
	}
	replyAgentName = front.agent
	// (Claude Code's own keys and picker: not for Codex or OpenCode. A
	// Codex in tmux is answered here, its screen read: in herdr, by herdr.)
	codexAnswer := front.agent == "codex" && sess.CurrentPersistence() == "tmux" && (what == "screen" || what == "reply")
	// (A Codex's own commands from the menu: /compact, /new, /rename (its
	// thread's name, as commandText takes it); it refuses them
	// itself while it works. Not Claude Code's /clear and /rename.)
	codexCommand := front.agent == "codex" && what == "command" && (text == "/compact" || text == "/new" || strings.HasPrefix(text, "/rename ") || codexLooks[text])
	if what == "command" && codexLooks[text] && front.agent != "codex" {
		reason = "unsupported"
		writeError(w, http.StatusConflict, "unsupported", "not for this agent")
		return
	}
	// (Its picker, for its model and effort, as Claude Code's: convo_codex_model.go.)
	codexModel := front.agent == "codex" && (what == "models" || what == "model" || (what == "mode" && codexModes[b.Mode])) // (its collaboration mode: plan or default)
	if what == "command" && front.agent == "claude" && text == "/new" {
		reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "not a command of Claude Code's")
		return
	}
	codexLook := front.agent == "codex" && (what == "sent_missing" || what == "sent_enter" || what == "suggest" || what == "box_draft") // (its input told apart: codexInputArea; its screen's word of what it does: convo_codex_note.go)
	// (OpenCode's terminal, shown here as it is where a message to it was
	// refused: its screen, and keys pressed there only on the screen shown —
	// the "look" gate, whoever's the screen is.)
	agyScreen := front.agent == "agy" && what == "screen" && (sess.CurrentPersistence() == "tmux" || s.screenMatchV2On())
	agyReply := front.agent == "agy" && what == "reply" && s.screenMatchV2On()
	agyCommand := front.agent == "agy" && what == "command" && (text == "/compact" || text == "/clear" || text == "/new" || strings.HasPrefix(text, "/rename "))
	agyMode := front.agent == "agy" && what == "mode" && agyModes[b.Mode]
	agyModel := front.agent == "agy" && (what == "models" || what == "model" || what == "effort")
	agyLook := front.agent == "agy" && (what == "sent_missing" || what == "sent_enter" || what == "send_now" || what == "box_draft" || what == "close_dialog")
	ocMode := front.agent == "opencode" && what == "mode" && ocModes[b.Mode]
	ocModel := front.agent == "opencode" && (what == "models" || what == "model" || what == "effort")
	ocScreen := front.agent == "opencode" && what == "screen" && (sess.CurrentPersistence() == "tmux" || s.screenMatchV2On())
	ocReply := front.agent == "opencode" && what == "reply" && s.screenMatchV2On()
	devinScreen := front.agent == "devin" && what == "screen"
	devinModel := front.agent == "devin" && (what == "models" || what == "model" || what == "effort")
	devinLook := front.agent == "devin" && (what == "sent_missing" || what == "sent_enter")
	ocLive := (front.agent == "opencode" || front.agent == "codex" || front.agent == "agy" || front.agent == "devin") && (what == "panel_screen" || (what == "panel" && b.Live)) // (and Codex's / Agy's / Devin's: terminal as it is, a key only on the screen shown)
	if front.agent == "pi" {
		reason = "unsupported"
		writeError(w, http.StatusConflict, "unsupported", "pi is read-only")
		return
	}
	if what == "reply" && (front.agent == "devin" || (front.agent == "agy" && !agyReply) || (front.agent == "opencode" && !ocReply)) {
		reason = errCodeApprovalTerminalOnly
		writeApprovalTerminalOnly(w)
		return
	}
	if (front.agent == "codex" || front.agent == "opencode" || front.agent == "agy" || front.agent == "devin") && what != "send" && what != "interrupt" && !codexAnswer && !codexCommand && !codexModel && !codexLook && !ocLive && !ocMode && !ocModel && !ocScreen && !ocReply && !agyScreen && !agyReply && !agyCommand && !agyMode && !agyModel && !agyLook && !devinScreen && !devinModel && !devinLook {
		reason = "unsupported"
		writeError(w, http.StatusConflict, "unsupported", "not for this agent")
		return
	}
	if what == "effort" && b.Effort == "default" && front.agent != "opencode" {
		reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid effort level")
		return
	}
	if what == "effort" && ((b.Effort == "minimal" && front.agent != "opencode" && front.agent != "devin") || (b.Effort == "none" && front.agent != "opencode" && front.agent != "devin" && front.agent != "agy")) {
		reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid effort level")
		return
	}
	if what == "mode" && b.Mode == "build" && front.agent != "opencode" {
		reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid mode")
		return
	}
	if b.Fill && front.agent != "claude" { // (Claude Code's prompts' rows only, as tried: plans/5-claude-own-words.md; herdr too, bracketed paste, 11-15)
		reason = "unsupported"
		writeError(w, http.StatusConflict, "unsupported", "not for this agent")
		return
	}
	// (Stopped with Ctrl+Z, or another program in front of it: keys typed
	// there would go to that.)
	if !front.fg {
		reason = "not_in_front"
		writeError(w, http.StatusConflict, "not_in_front", "the agent is not in front in its pane")
		return
	}
	if signedOut() {
		return
	}
	if what == "models" || what == "model" {
		if what == "model" {
			defer s.invalidateFreshMeta(sess, b.Pane, b.PID, b.Start)
		}
		release := turn
		turn = func() {} // (convoModel gives it back, once its steps have ended on the host)
		if front.agent == "opencode" {
			if what == "models" {
				s.convoOpenCodeModels(w, ctx, sess, b.Pane, b.Session, front.cwd, &outcome, &reason, release)
			} else {
				s.convoOpenCodeModel(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, b.Model, b.Effort, &outcome, &reason, release)
			}
			return
		}
		if front.agent == "agy" {
			if what == "models" {
				s.convoAgyModels(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, &outcome, &reason, release)
			} else {
				s.convoAgyModel(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, b.Model, b.Effort, &outcome, &reason, release)
			}
			return
		}
		if front.agent == "devin" {
			if what == "models" {
				s.convoDevinModels(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, front.log, &outcome, &reason, release)
			} else {
				s.convoDevinModel(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, front.log, b.Model, b.Effort, &outcome, &reason, release)
			}
			return
		}
		if front.agent == "codex" {
			noteCodexModelFront(modelFrontKey(sess.ID, b.Pane, b.PID, b.Start, b.Session), codexModelFront{hostID: sess.HostID, via: front.ep, auth: front.auth, at: time.Now()})
		} else {
			noteModelFront(modelFrontKey(sess.ID, b.Pane, b.PID, b.Start, b.Session), modelFront{via: front.ep, auth: front.auth, at: time.Now()})
		}
		s.convoModel(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, b.Model, &outcome, &reason, release, front.agent == "codex", b.Effort, front.log, front.ep, front.auth, false)
		return
	}
	if what == "effort" {
		defer s.invalidateFreshMeta(sess, b.Pane, b.PID, b.Start)
		release := turn
		turn = func() {} // (convoEffort gives it back, once its steps have ended on the host)
		if front.agent == "opencode" {
			s.convoOpenCodeEffort(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, b.Effort, &outcome, &reason, release)
			return
		}
		if front.agent == "agy" {
			s.convoAgyEffort(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, b.Effort, &outcome, &reason, release)
			return
		}
		if front.agent == "devin" {
			s.convoDevinEffort(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, front.log, b.Effort, &outcome, &reason, release)
			return
		}
		s.convoEffort(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, b.Effort, &outcome, &reason, release)
		return
	}
	if what == "suggest" {
		release := turn
		turn = func() {} // (the screen read gives it back, once it has ended on the host)
		s.suggestion(w, ctx, sess, b.Pane, socket, front.agent, &outcome, &reason, release)
		return
	}
	if what == "card" {
		if front.agent != "claude" || b.Card == nil || len(b.Key) != 1 || b.Key[0] < '0' || b.Key[0] > '9' {
			outcome, reason = "refused", "bad_card"
			writeError(w, http.StatusBadRequest, "bad_request", "a card's key and the card are required")
			return
		}
		release := turn
		turn = func() {} // (given back once its commands have ended on the host)
		s.cardPress(w, ctx, sess, b.Pane, socket, b.PID, b.Start, b.Session, b.Key, b.Card, &outcome, &reason, release)
		return
	}
	if what == "box_draft" {
		if front.agent != "claude" && front.agent != "codex" && front.agent != "agy" {
			outcome, reason = "refused", "unsupported"
			writeError(w, http.StatusConflict, "unsupported", "not for this agent")
			return
		}
		release := turn
		turn = func() {}
		s.boxDraftAction(w, ctx, sess, b.Pane, socket, front.agent, b.PID, b.Start, b.Session, b.Action, b.Digest, expectedText, &outcome, &reason, release)
		return
	}
	if what == "sent_missing" {
		release := turn
		turn = func() {}                   // (the screen read gives it back, once it has ended on the host)
		key := convoStateKey(sess, b.Pane) // (the conversation read for it: see apiConversationSubagent)
		s.sentMissing(w, ctx, sess, b.Pane, socket, front.agent, text, key, b.Session, b.Ago, b.Only == "log", &outcome, &reason, release)
		return
	}
	if what == "sent_enter" {
		if front.agent != "claude" && front.agent != "codex" && front.agent != "agy" && front.agent != "devin" {
			outcome, reason = "refused", "not_claude"
			writeError(w, http.StatusConflict, "not_claude", "only Claude Code's, Codex's, Antigravity's and Devin's input can be told apart")
			return
		}
		release := turn
		turn = func() {} // (given back once its commands have ended on the host)
		s.sentEnter(w, ctx, sess, b.Pane, socket, front.agent, b.PID, b.Start, b.Session, text, &outcome, &reason, release)
		return
	}
	if what == "screen" {
		release := turn
		turn = func() {} // (the screen read gives it back, once it has ended on the host)
		s.convoScreenWithLocate(w, ctx, sess, b.Pane, socket, front.agent, front.log, front.sid, front.cwd, front.pid, front.start, l, &outcome, &reason, release)
		return
	}
	if what == "panel_screen" {
		if front.agent != "claude" && !ocLive {
			outcome, reason = "refused", "unsupported"
			writeError(w, http.StatusConflict, "unsupported", "not for this agent")
			return
		}
		release := turn
		turn = func() {} // (the screen read gives it back, once it has ended on the host)
		s.convoPanelScreen(w, ctx, sess, front.agent, b.Pane, socket, &outcome, &reason, release)
		return
	}
	// (An answer goes one at a time to the pane, whichever connection of
	// the person's it comes from; the same screen answered moments ago is
	// not answered again: a double tap.)
	// The check again and the typing or pressing, on the host in one go (see convoSendCommand).
	var press []string
	if (what == "reply" || what == "panel") && len(b.Keys) > 0 {
		press = replyPress(sess.CurrentPersistence(), b.Keys)
	} else if what != "send" && what != "reply" && what != "command" {
		press = keys.tmux
		if sess.CurrentPersistence() == "herdr" {
			press = keys.herdr
		}
		// (OpenCode and Devin stop at a second Esc, "esc again to interrupt":
		// not one right on the other, which reaches it as one key.)
		if what == "interrupt" && (front.agent == "opencode" || front.agent == "devin") {
			press = append(append(append([]string(nil), press...), "pause"), press...)
		}
		// (Antigravity CLI sends queued messages immediately with Alt+M.)
		if what == "send_now" && front.agent == "agy" {
			if sess.CurrentPersistence() == "herdr" {
				press = []string{"alt+m"}
			} else {
				press = []string{"M-m"}
			}
		}
	}
	if what == "mode" && b.Mode != "" {
		release := turn
		turn = func() {} // (convoModeTo gives it back, once its last command has ended on the host)
		if front.agent == "opencode" {
			s.convoOpenCodeMode(w, ctx, sess, b.Session, b.Mode, &outcome, &reason, release)
			return
		}
		s.convoModeTo(w, ctx, sess, front.agent, b.Pane, socket, b.PID, b.Start, b.Session, press, b.Mode, &outcome, &reason, release)
		return
	}
	release := turn
	turn = func() {} // (given back once its commands have ended on the host)
	var ended sync.WaitGroup
	answerHeld = true
	defer func() {
		if retryKind != pressRetryNone {
			ended.Wait()
			release()
			unlockAnswer()
			return
		}
		go func() {
			ended.Wait()
			release()
			unlockAnswer()
		}()
	}()
	ended.Add(1)
	gate := ""
	inBox := false
	codexQueueNow := false
	menuWant := ""
	initialReplyScreen := ""
	liveReplyDigest := b.Digest
	codexDedupState := ""
	semLogPath := ""
	semInstanceID := ""
	liveCodexCellID := ""
	semChoiceLabel := ""
	semToolName := ""
	semCommand := ""
	var semExpected *convo.PromptSemantic
	var sshForceFallback bool
	var sshVerifyFinalWithReader func(context.Context, func(context.Context) ([]byte, error)) ([]byte, error)
	var v2SubmitRD convo.DialogReadiness
	var ocBeforeTimeUpdated int64
	switch {
	case what == "reply":
		if convo.KeysHaveOwnDraftClear(b.Keys) && s.corraldNeedsOwnDraftUpdate(sess) {
			ended.Done()
			reason = "own_draft_corrald_outdated"
			writeErrorExtra(w, http.StatusConflict, "cannot_verify", "the corrald agent on this host is outdated; update it to edit drafts here, or edit in the terminal", map[string]any{
				"detail":     "own_draft_corrald_outdated",
				"message_zh": "这台主机上的组件版本较旧，更新后才能在这里修改草稿；现在可以在终端里修改",
			})
			return
		}
		if !s.screenMatchV2On() {
			ended.Done()
			reason = errCodeApprovalTerminalOnly
			writeApprovalTerminalOnly(w)
			return
		}
		if front.agent == "claude" || front.agent == "codex" || front.agent == "opencode" || front.agent == "agy" {
			sid := normalizeRealSID(front.sid)
			logPath := strings.TrimSpace(front.log)
			cachedSem, hasSemCache := s.semScreens.get(semScreenKey(sess.ID, b.Pane, b.Digest))
			cachedCx, hasCxCache := s.codexScreens.getAt(semScreenKey(sess.ID, b.Pane, b.Digest), time.Now())
			if logPath == "" && front.agent == "claude" && hasSemCache {
				logPath = strings.TrimSpace(cachedSem.logPath)
			}
			wantCallID := b.InstanceID // verbatim, never trimmed or truncated
			if sid == "" || logPath == "" || wantCallID == "" {
				ended.Done()
				reason = errCodeApprovalTerminalOnly
				writeApprovalTerminalOnly(w)
				return
			}
			if front.agent == "opencode" && !b.Fill && text != "" {
				// P1-06: Refuse free-text submissions on OpenCode choice menus fail-closed.
				ended.Done()
				reason = "menu_changed"
				writeError(w, http.StatusConflict, "menu_changed", "free-text input is not supported while an OpenCode choice menu is focused; select an option or answer in the terminal")
				return
			}
			if convo.KeysHaveDigit(b.Keys) && !convo.IsMenuDigitKeys(b.Keys) {
				ended.Done()
				reason = "bad_request"
				writeError(w, http.StatusBadRequest, "bad_request", "digit keys must be sent alone")
				return
			}
			if answer != nil && front.agent != "agy" && time.Since(answer.at) < answeredFor {
				candState := ""
				if front.agent == "codex" && hasCxCache {
					candState = codexDedupStateHash(cachedCx.screen, b.Keys, text)
				}
				if answer.repeats(b.Digest, s.dedupAgentSession(sid), wantCallID, candState) {
					ended.Done()
					reason = "already_answered"
					writeError(w, http.StatusConflict, "already_answered", "this screen was just answered; look again before answering")
					return
				}
			}
			readLiveConvoScreen := func() ([]byte, bool) {
				sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
				var out []byte
				var err error
				if front.agent == "opencode" {
					out, err = s.execConvoColorScreen(sctx, sess, b.Pane, socket)
				} else if front.agent == "agy" && sess.CurrentPersistence() == "herdr" {
					out, err = s.execAgyPlainScreen(sctx, sess, b.Pane, socket)
				} else {
					var res sshx.ExecResult
					res, err = sshx.Exec(sctx, sess.Client(), convoScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
					out = res.Out
				}
				scancel()
				if isPaneMovedExit(err) {
					ended.Done()
					reason = "pane_moved"
					writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
					return nil, false
				}
				if errors.Is(err, sshx.ErrBusy) {
					ended.Done()
					reason = "busy"
					writeSSHChannelsBusy(w)
					return nil, false
				}
				if err != nil {
					ended.Done()
					reason = "no_screen"
					writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
					return nil, false
				}
				return out, true
			}
			cachedScreen := ""
			if front.agent == "claude" && hasSemCache {
				cachedScreen = cachedSem.screenText
			} else if front.agent == "codex" && hasCxCache {
				cachedScreen = cachedCx.screen
			}
			if cachedScreen == "" {
				if rawScr, ok := s.countdowns.screenForDigest(b.Digest); ok {
					cachedScreen = rawScr
				}
			}
			if front.agent != "opencode" && front.agent != "agy" && s.corraldSupportsCallGate(sess) {
				if front.agent == "claude" && hasSemCache {
					if cachedSem.sem != nil {
						semExpected = cachedSem.sem
						replyPromptStruct = cachedSem.sem
						replyPromptRegion = cachedSem.sem.RegionText
					}
					if cachedSem.toolName != "" {
						semToolName = cachedSem.toolName
					}
					if len(cachedSem.toolInput) > 0 && !isQuestionToolName(cachedSem.toolName) {
						if kind, primary, _ := convo.ClaudeToolInputDisplay(cachedSem.toolName, cachedSem.toolInput); kind == "run" && primary != "" {
							semCommand = primary
						}
					}
					if cachedSem.toolVersion != "" {
						replyAgentVersion = cachedSem.toolVersion
					}
				}
				clickedScreen := cachedScreen
				if clickedScreen != "" {
					initialReplyScreen = clickedScreen
					replyScreenText = clickedScreen
					replyScreenFromCache = true
				} else if sess.Client() != nil {
					liveOut, ok := readLiveConvoScreen()
					if !ok {
						return
					}
					_, liveDig, _ := screenOf(liveOut)
					if liveDig != b.Digest {
						ended.Done()
						reason = "screen_changed"
						writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering")
						return
					}
					clickedScreen = string(liveOut)
					initialReplyScreen = clickedScreen
					replyScreenText = clickedScreen
					replyScreenFromCache = false
				}
				stepWant := ""
				var clickedRD convo.DialogReadiness
				if clickedScreen != "" {
					clickedRD = convo.CheckDialogReady(front.agent, clickedScreen)
					if !clickedRD.Ready {
						ended.Done()
						reason = "screen_not_ready"
						writeError(w, http.StatusConflict, "screen_not_ready", "the dialog on screen is not ready; look again before answering")
						return
					}
					v2SubmitRD = clickedRD
					stepWant = convo.DialogStepKey(front.agent, clickedRD)
				}
				if keysHasEnter(b.Keys) || convo.IsMenuDigitKeys(b.Keys) || convo.KeysHaveSpace(b.Keys) {
					resolveTargetFromRD := func(rd convo.DialogReadiness) (string, error) {
						if keysHasEnter(b.Keys) {
							return convo.ResolveDialogEnterTargetV2(front.agent, rd, b.Keys, b.Choice)
						}
						if convo.IsMenuDigitKeys(b.Keys) {
							return convo.ResolveDialogDigitTargetV2(front.agent, rd, b.Keys, b.Choice)
						}
						return convo.ResolveDialogSpaceTarget(front.agent, rd, b.Keys, b.Choice)
					}
					if clickedScreen != "" {
						tgt, rerr := resolveTargetFromRD(clickedRD)
						if rerr != nil || strings.TrimSpace(tgt) == "" {
							ended.Done()
							if errors.Is(rerr, convo.ErrMenuChanged) {
								reason = "menu_changed"
								writeError(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error())
							} else {
								reason = "menu_unreadable"
								writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
							}
							return
						}
						menuWant = tgt
					}
					if menuWant == "" {
						if ch := strings.TrimSpace(b.Choice); ch != "" {
							menuWant = ch
						} else {
							ended.Done()
							reason = "menu_unreadable"
							writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
							return
						}
					}
					semChoiceLabel = menuWant
				} else if !b.Fill && text != "" && front.agent == "codex" && clickedRD.Ready {
					tgt, rerr := convo.ResolveCodexTextFocusTargetV2(clickedRD)
					if rerr != nil || strings.TrimSpace(tgt) == "" {
						ended.Done()
						reason = "menu_unreadable"
						writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
						return
					}
					menuWant = tgt
				}
				semInstanceID = wantCallID
				semLogPath = logPath
				gate = "call:" + front.agent + ":" + hex.EncodeToString([]byte(sid)) + ":" + hex.EncodeToString([]byte(wantCallID))
				if stepWant != "" {
					gate += ":" + hex.EncodeToString([]byte(menuWant)) + ":" + hex.EncodeToString([]byte(stepWant))
				} else if menuWant != "" {
					gate += ":" + hex.EncodeToString([]byte(menuWant))
				}
				replyGateForLog = "call"
			} else {
				// SSH fallback under gateway's convoReplyKey pane mutex:
				// atomic Log1 -> Screen -> Log2 check, expanded 4 MiB tail on
				// incomplete turn window, verbatim call_id + CheckDialogReady +
				// step/target binding, and host-side compact instid check.
				var cachedRD convo.DialogReadiness
				if cachedScreen != "" {
					cachedRD = convo.CheckDialogReady(front.agent, cachedScreen)
					if !cachedRD.Ready {
						ended.Done()
						reason = "screen_not_ready"
						writeError(w, http.StatusConflict, "screen_not_ready", "the dialog on screen is not ready; look again before answering")
						return
					}
				}
				var liveOut []byte
				var baseCursor logReceiptCursor
				var ocInitSnap convo.OpenCodeCallCheckSnapshot
				var ocLiveLoc convoLocated
				var ocLiveProc *convoProc
				atomicOK := false
				for attempt := 0; attempt < 2; attempt++ {
					if front.agent == "opencode" {
						snap1, err1 := s.ocCallCheck(ctx, sess, logPath, sid, wantCallID)
						if err1 != nil {
							ended.Done()
							reason = "missing_call_id"
							writeApprovalTerminalOnly(w)
							return
						}
						var ok bool
						liveOut, ok = readLiveConvoScreen()
						if !ok {
							return
						}
						if sess.CurrentPersistence() != "herdr" {
							freshLoc, lerr := s.execConvoLocateLive(ctx, sess, b.Pane)
							if lerr != nil {
								ended.Done()
								reason = "missing_call_id"
								writeApprovalTerminalOnly(w)
								return
							}
							if freshLoc.paneOther || freshLoc.paneMissing {
								ended.Done()
								reason = "agent_changed"
								writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this OpenCode session")
								return
							}
							var liveProc *convoProc
							for i := range freshLoc.procs {
								p := freshLoc.procs[i]
								if p.pid == front.pid && p.start == front.start && p.fg && p.agent == "opencode" {
									liveProc = &p
									break
								}
							}
							if !freshLoc.noProc && liveProc == nil {
								ended.Done()
								reason = "agent_changed"
								writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this OpenCode session")
								return
							}
							ocLiveLoc = freshLoc
							ocLiveProc = liveProc
						}
						snap2, err2 := s.ocCallCheck(ctx, sess, logPath, sid, wantCallID)
						if err2 != nil {
							ended.Done()
							reason = "missing_call_id"
							writeApprovalTerminalOnly(w)
							return
						}
						c1, _ := convo.VerifyOpenCodeCallPendingV2(snap1, wantCallID, string(liveOut))
						c2, _ := convo.VerifyOpenCodeCallPendingV2(snap2, wantCallID, string(liveOut))
						if c1.Status == convo.InstanceOK && c2.Status == convo.InstanceOK && (c1.CallID != c2.CallID || c1.TimeUpdated != c2.TimeUpdated) {
							continue
						}
						ocInitSnap = snap2
						atomicOK = true
						break
					}
					cur1 := s.snapshotLogFileCursor(ctx, sess, logPath, 0)
					var ok bool
					liveOut, ok = readLiveConvoScreen()
					if !ok {
						return
					}
					cur2 := s.snapshotLogFileCursor(ctx, sess, logPath, 0)
					if sess.Client() != nil {
						if !cur1.captured || !cur2.captured {
							continue
						}
						if !cur1.mockMode && !cur2.mockMode {
							if cur2.dev != cur1.dev || cur2.inode != cur1.inode || cur2.offset != cur1.offset {
								continue
							}
						} else if cur2.offset != cur1.offset {
							continue
						}
					}
					baseCursor = cur2
					atomicOK = true
					break
				}
				if !atomicOK {
					ended.Done()
					reason = "screen_changed"
					writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering")
					return
				}
				liveStr := string(liveOut)
				plainLiveStr := liveStr
				_, liveDigest, _ := screenOf(liveOut)
				plainLiveDigest := liveDigest
				if front.agent == "opencode" {
					plainLiveDigest = ocPlainSteadyDigest(liveOut)
					liveStr = strings.TrimRight(strings.ReplaceAll(liveStr, "\r\n", "\n"), " \t\n")
					plainLiveStr = strings.TrimRight(panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(liveStr), ""), " \t\n")
					liveDigest = ocV2ScreenDigest(plainLiveStr, liveStr)
				}
				if cachedScreen == "" && liveDigest != b.Digest {
					ended.Done()
					reason = "screen_changed"
					writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering")
					return
				}
				if front.agent == "opencode" && cachedScreen != "" && liveDigest != b.Digest {
					if !convo.MenuPromptSameFor("opencode", cachedScreen, liveStr) {
						ended.Done()
						reason = "screen_changed"
						writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering")
						return
					}
				}
				replyScreenText = liveStr
				replyScreenFromCache = false
				initialReplyScreen = liveStr
				rd := convo.CheckDialogReady(front.agent, liveStr)
				if !rd.Ready {
					replyPromptRegion, replyPromptStruct = promptRegionOnlyFromScreen(liveOut)
					ended.Done()
					reason = "screen_not_ready"
					writeError(w, http.StatusConflict, "screen_not_ready", "the dialog on screen is not ready; look again before answering")
					return
				}
				v2SubmitRD = rd
				if front.agent == "opencode" {
					if !ocInitSnap.Found || (ocInitSnap.Schema != "v25" && ocInitSnap.Schema != "v1") {
						ended.Done()
						reason = "missing_call_id"
						writeApprovalTerminalOnly(w)
						return
					}
					liveSessOK := false
					if sess.CurrentPersistence() == "herdr" {
						liveSessOK = s.verifyOpenCodeHerdrSessionLive(ctx, sess, socket, b.Pane, sid, &ocInitSnap)
					} else {
						liveSessOK = s.verifyOpenCodeTmuxSessionLive(ctx, sess, b.Pane, sid, ocLiveProc, ocLiveLoc, &ocInitSnap)
					}
					if !liveSessOK {
						ended.Done()
						reason = "agent_changed"
						writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this OpenCode session")
						return
					}
					ocChk, _ := convo.VerifyOpenCodeCallPendingV2(ocInitSnap, wantCallID, liveStr)
					switch ocChk.Status {
					case convo.InstanceOK:
						semInstanceID = wantCallID
						semLogPath = logPath
						semToolName = ocChk.ToolName
						if ocChk.Command != "" && !isQuestionToolName(ocChk.ToolName) {
							semCommand = ocChk.Command
						}
						ocBeforeTimeUpdated = ocChk.TimeUpdated
					case convo.InstanceAnswered:
						ended.Done()
						reason = "already_answered"
						writeError(w, http.StatusConflict, "already_answered", "this prompt was already answered")
						return
					case convo.InstanceSuperseded:
						ended.Done()
						reason = "instance_changed"
						writeError(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering")
						return
					case convo.InstanceAmbiguous:
						ended.Done()
						reason = "ambiguous_call_id"
						writeApprovalTerminalOnly(w)
						return
					default:
						ended.Done()
						reason = "missing_call_id"
						writeApprovalTerminalOnly(w)
						return
					}
				} else if front.agent == "agy" {
					rawAgy, okAgy := s.readAgyTranscriptTailBytes(ctx, sess, logPath)
					if !okAgy {
						ended.Done()
						reason = "missing_call_id"
						writeApprovalTerminalOnly(w)
						return
					}
					agyChk, _ := s.verifyAgyCallPendingV2(ctx, sess, sid, logPath, wantCallID, liveStr, rawAgy)
					switch agyChk.Status {
					case convo.InstanceOK:
						semInstanceID = wantCallID
						semLogPath = logPath
						semToolName = agyChk.ToolName
						if agyChk.Command != "" && !isQuestionToolName(agyChk.ToolName) {
							semCommand = agyChk.Command
						}
					case convo.InstanceAnswered:
						ended.Done()
						reason = "already_answered"
						writeError(w, http.StatusConflict, "already_answered", "this prompt was already answered")
						return
					case convo.InstanceSuperseded:
						ended.Done()
						reason = "instance_changed"
						writeError(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering")
						return
					case convo.InstanceAmbiguous:
						ended.Done()
						reason = "ambiguous_call_id"
						writeApprovalTerminalOnly(w)
						return
					default:
						ended.Done()
						reason = "missing_call_id"
						writeApprovalTerminalOnly(w)
						return
					}
				} else if front.agent == "claude" {
					if rd.Semantic == nil || rd.Semantic.TopClipped || strings.TrimSpace(rd.Semantic.AgentType) != "" {
						ended.Done()
						reason = "missing_call_id"
						writeApprovalTerminalOnly(w)
						return
					}
					chk, _, _, logOK := s.verifyClaudeCallV2Expanded(ctx, sess, logPath, wantCallID, liveStr, "")
					if !logOK {
						ended.Done()
						reason = "missing_call_id"
						writeApprovalTerminalOnly(w)
						return
					}
					if exp := logExpectedFromClaudeCheck(chk); exp != nil {
						replyLogExpected = exp
					}
					if chk.Version != "" {
						replyAgentVersion = chk.Version
					}
					switch chk.Status {
					case convo.InstanceOK:
						semInstanceID = wantCallID
						semLogPath = logPath
						semToolName = chk.ToolName
						if len(chk.ToolInput) > 0 && !isQuestionToolName(chk.ToolName) {
							if kind, primary, _ := convo.ClaudeToolInputDisplay(chk.ToolName, chk.ToolInput); kind == "run" && primary != "" {
								semCommand = primary
							}
						}
					case convo.InstanceAnswered:
						ended.Done()
						reason = "already_answered"
						writeError(w, http.StatusConflict, "already_answered", "this prompt was already answered")
						return
					case convo.InstanceSuperseded:
						ended.Done()
						reason = "instance_changed"
						writeError(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering")
						return
					case convo.InstanceAmbiguous:
						ended.Done()
						reason = "ambiguous_call_id"
						writeApprovalTerminalOnly(w)
						return
					default:
						ended.Done()
						reason = "missing_call_id"
						writeApprovalTerminalOnly(w)
						return
					}
				} else {
					cxChk, _, rawLog, logOK := s.verifyCodexCallV2Expanded(ctx, sess, b.Pane, logPath, wantCallID, liveStr)
					if !logOK {
						s.codexScreens.invalidateCall(codexPaneKey(sess.ID, b.Pane), wantCallID)
						ended.Done()
						reason = "missing_call_id"
						writeApprovalTerminalOnly(w)
						return
					}
					switch cxChk.Status {
					case convo.InstanceOK:
						semInstanceID = wantCallID
						semLogPath = logPath
						semToolName = cxChk.Name
						if cxChk.Cmd != "" && !isQuestionToolName(cxChk.Name) {
							semCommand = cxChk.Cmd
						}
						if s.approvalReceiptsOn() {
							liveCodexCellID, _ = convo.FindActiveCodexCellID(rawLog, wantCallID)
						}
					case convo.InstanceAnswered:
						s.codexScreens.invalidateCall(codexPaneKey(sess.ID, b.Pane), wantCallID)
						ended.Done()
						reason = "already_answered"
						writeError(w, http.StatusConflict, "already_answered", "this prompt was already answered")
						return
					case convo.InstanceSuperseded:
						s.codexScreens.invalidateCall(codexPaneKey(sess.ID, b.Pane), wantCallID)
						ended.Done()
						reason = "instance_changed"
						writeError(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering")
						return
					case convo.InstanceAmbiguous:
						s.codexScreens.invalidateCall(codexPaneKey(sess.ID, b.Pane), wantCallID)
						ended.Done()
						reason = "ambiguous_call_id"
						writeApprovalTerminalOnly(w)
						return
					default:
						s.codexScreens.invalidateCall(codexPaneKey(sess.ID, b.Pane), wantCallID)
						ended.Done()
						reason = "missing_call_id"
						writeApprovalTerminalOnly(w)
						return
					}
				}
				if !b.Fill && text != "" {
					if convo.ClassifyDialogKind(front.agent, rd) != convo.V2DialogQuestion {
						ended.Done()
						reason = "menu_unreadable"
						writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
						return
					}
					if front.agent == "claude" && (rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic)) {
						ended.Done()
						reason = "menu_changed"
						writeError(w, http.StatusConflict, "menu_changed", "cursor is not on the custom input row; look again before answering")
						return
					}
					if front.agent == "agy" {
						if !(rd.AgyWriteInActive || (rd.Menu != nil && rd.Menu.Kind == "agy_ask_writein")) {
							ended.Done()
							reason = "menu_changed"
							writeError(w, http.StatusConflict, "menu_changed", "free-text input is only supported while Write-in (Your answer:) is open; select an option or answer in the terminal")
							return
						}
						if rd.Menu == nil || strings.TrimSpace(rd.Menu.OwnDraft) != "" {
							ended.Done()
							reason = "state_changed"
							writeError(w, http.StatusConflict, "state_changed", "Your answer: already contains a draft in the terminal; clear or submit it in the terminal")
							return
						}
					}
				}
				if !b.Fill && convo.KeysHaveOwnDraftClear(b.Keys) && (rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic)) {
					ended.Done()
					reason = "state_changed"
					writeError(w, http.StatusConflict, "state_changed", "cursor is not on the custom input row; look again before answering")
					return
				}
				anchorScreen := liveStr
				anchorRD := rd
				if cachedScreen != "" {
					anchorScreen = cachedScreen
					anchorRD = cachedRD
				}
				initialReplyScreen = anchorScreen
				stepWant := convo.DialogStepKey(front.agent, anchorRD)
				if stepWant != "" && convo.DialogStepKey(front.agent, rd) != stepWant {
					ended.Done()
					reason = "menu_changed"
					writeError(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error())
					return
				}
				if keysHasEnter(b.Keys) {
					tgt, rerr := convo.ResolveDialogEnterTargetV2(front.agent, anchorRD, b.Keys, b.Choice)
					if rerr != nil || strings.TrimSpace(tgt) == "" {
						ended.Done()
						if errors.Is(rerr, convo.ErrMenuChanged) {
							reason = "menu_changed"
							writeError(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error())
						} else {
							reason = "menu_unreadable"
							writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
						}
						return
					}
					menuWant = tgt
					semChoiceLabel = tgt
				} else if convo.IsMenuDigitKeys(b.Keys) {
					tgt, rerr := convo.ResolveDialogDigitTargetV2(front.agent, anchorRD, b.Keys, b.Choice)
					if rerr != nil || strings.TrimSpace(tgt) == "" {
						ended.Done()
						if errors.Is(rerr, convo.ErrMenuChanged) {
							reason = "menu_changed"
							writeError(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error())
						} else {
							reason = "menu_unreadable"
							writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
						}
						return
					}
					menuWant = tgt
					semChoiceLabel = tgt
				} else if convo.KeysHaveSpace(b.Keys) {
					tgt, rerr := convo.ResolveDialogSpaceTarget(front.agent, anchorRD, b.Keys, b.Choice)
					if rerr != nil || strings.TrimSpace(tgt) == "" {
						ended.Done()
						if errors.Is(rerr, convo.ErrMenuChanged) {
							reason = "menu_changed"
							writeError(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error())
						} else {
							reason = "menu_unreadable"
							writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
						}
						return
					}
					menuWant = tgt
					semChoiceLabel = tgt
				} else if !b.Fill && text != "" && front.agent == "codex" {
					tgt, rerr := convo.ResolveCodexTextFocusTargetV2(anchorRD)
					if rerr != nil || strings.TrimSpace(tgt) == "" {
						ended.Done()
						reason = "menu_unreadable"
						writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
						return
					}
					if verr := convo.VerifyDialogEnterTarget("codex", rd, tgt); verr != nil {
						ended.Done()
						reason = "menu_changed"
						writeError(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error())
						return
					}
					menuWant = tgt
				}
				liveReplyDigest = liveDigest
				if front.agent == "opencode" {
					if len(b.Keys) > 1 && !sameMenuInitialFocus("opencode", anchorRD, rd) {
						ended.Done()
						reason = "menu_changed"
						writeError(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error())
						return
					}
					codexDedupState = codexDedupStateHash(liveStr, b.Keys, text)
					if answer != nil && time.Since(answer.at) < answeredFor &&
						(answer.repeats(b.Digest, s.dedupAgentSession(sid), wantCallID, codexDedupState) || answer.repeats(liveReplyDigest, s.dedupAgentSession(sid), wantCallID, codexDedupState)) {
						ended.Done()
						reason = "already_answered"
						writeError(w, http.StatusConflict, "already_answered", "this screen was just answered; look again before answering")
						return
					}
					gate = "oreply:" + plainLiveDigest
				} else if front.agent == "agy" {
					codexDedupState = convo.DialogStepKey("agy", rd) + "\x00" + codexDedupStateHash(liveStr, b.Keys, text)
					if answer != nil && time.Since(answer.at) < answeredFor &&
						(answer.repeats(b.Digest, s.dedupAgentSession(sid), wantCallID, codexDedupState) || answer.repeats(liveReplyDigest, s.dedupAgentSession(sid), wantCallID, codexDedupState)) {
						ended.Done()
						reason = "already_answered"
						writeError(w, http.StatusConflict, "already_answered", "this screen was just answered; look again before answering")
						return
					}
					gate = "areplyv2:" + liveDigest
				} else if front.agent == "codex" {
					codexDedupState = codexDedupStateHash(liveStr, b.Keys, text)
					if answer != nil && time.Since(answer.at) < answeredFor &&
						(answer.repeats(b.Digest, s.dedupAgentSession(sid), wantCallID, codexDedupState) || answer.repeats(liveReplyDigest, s.dedupAgentSession(sid), wantCallID, codexDedupState)) {
						ended.Done()
						reason = "already_answered"
						writeError(w, http.StatusConflict, "already_answered", "this screen was just answered; look again before answering")
						return
					}
					gate = "creply:" + liveDigest
					if s.codexPlanAsked(ctx, sess, b.Pane, socket, liveDigest) {
						gate = "preply:" + liveDigest
					}
				} else {
					gate = "reply:" + liveDigest
					if cdGate, ok := countdownGateFromRaw(liveOut); ok {
						gate = cdGate
					}
				}
				if menuWant != "" {
					gate += ":" + hex.EncodeToString([]byte(menuWant))
				}
				sshForceFallback = true
				expectedAgent := front.agent
				expectedSID := sid
				expectedLogPath := logPath
				expectedID := wantCallID
				expectedStep := stepWant
				expectedTarget := menuWant
				expectedIsText := !b.Fill && text != ""
				expectedText := text
				expectedIsSpace := convo.KeysHaveSpace(b.Keys)
				expectedBaseCursor := baseCursor
				sshVerifyFinalWithReader = func(vctx context.Context, readScreen func(context.Context) ([]byte, error)) ([]byte, error) {
					var lastScreen []byte
					for attempt := 0; attempt < 2; attempt++ {
						if expectedAgent == "opencode" {
							snap1, err1 := s.ocCallCheck(vctx, sess, expectedLogPath, sid, expectedID)
							if err1 != nil {
								return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: lastScreen}
							}
							finalRaw, serr := readScreen(vctx)
							if serr != nil {
								return nil, serr
							}
							lastScreen = finalRaw
							finalAnsi := strings.TrimRight(strings.ReplaceAll(string(finalRaw), "\r\n", "\n"), " \t\n")
							replyScreenText = finalAnsi
							replyScreenFromCache = false
							snap2, err2 := s.ocCallCheck(vctx, sess, expectedLogPath, sid, expectedID)
							if err2 != nil {
								return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: finalRaw}
							}
							finalRD := convo.CheckDialogReady("opencode", finalAnsi)
							if !finalRD.Ready {
								return nil, &sshFinalRefusal{Status: 21, Reason: "screen_not_ready", Screen: finalRaw}
							}
							if expectedStep != "" && convo.DialogStepKey("opencode", finalRD) != expectedStep {
								return nil, &sshFinalRefusal{Status: 20, Reason: "menu_changed", Screen: finalRaw}
							}
							if sess.CurrentPersistence() == "herdr" {
								if !s.verifyOpenCodeHerdrSessionLive(vctx, sess, socket, b.Pane, sid, &snap2) {
									return nil, &sshFinalRefusal{Status: 10, Reason: "instance_changed", Screen: finalRaw}
								}
							} else {
								freshLoc, lerr := s.execConvoLocateLive(vctx, sess, b.Pane)
								if lerr != nil {
									return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: finalRaw}
								}
								if freshLoc.paneOther || freshLoc.paneMissing {
									return nil, &sshFinalRefusal{Status: 10, Reason: "instance_changed", Screen: finalRaw}
								}
								var liveProc *convoProc
								for i := range freshLoc.procs {
									p := freshLoc.procs[i]
									if p.pid == front.pid && p.start == front.start && p.fg && p.agent == "opencode" {
										liveProc = &p
										break
									}
								}
								if (!freshLoc.noProc && liveProc == nil) || !s.verifyOpenCodeTmuxSessionLive(vctx, sess, b.Pane, sid, liveProc, freshLoc, &snap2) {
									return nil, &sshFinalRefusal{Status: 10, Reason: "instance_changed", Screen: finalRaw}
								}
							}
							chk1, _ := convo.VerifyOpenCodeCallPendingV2(snap1, expectedID, finalAnsi)
							chk2, _ := convo.VerifyOpenCodeCallPendingV2(snap2, expectedID, finalAnsi)
							if chk2.Status == convo.InstanceAnswered || chk1.Status == convo.InstanceAnswered {
								return nil, &sshFinalRefusal{Status: 10, Reason: "already_answered", Screen: finalRaw}
							}
							if chk2.Status == convo.InstanceSuperseded || chk1.Status == convo.InstanceSuperseded {
								return nil, &sshFinalRefusal{Status: 10, Reason: "instance_changed", Screen: finalRaw}
							}
							if chk2.Status == convo.InstanceAmbiguous || chk1.Status == convo.InstanceAmbiguous {
								return nil, &sshFinalRefusal{Status: 11, Reason: "ambiguous_call_id", Screen: finalRaw}
							}
							if chk1.Status != convo.InstanceOK || chk2.Status != convo.InstanceOK {
								return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: finalRaw}
							}
							if chk1.CallID != chk2.CallID || chk1.TimeUpdated != chk2.TimeUpdated {
								if attempt == 0 {
									continue
								}
								return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: finalRaw}
							}
							ocBeforeTimeUpdated = chk2.TimeUpdated
							return finalRaw, nil
						}
						curBefore := s.snapshotLogFileCursor(vctx, sess, expectedLogPath, 0)
						if expectedBaseCursor.captured && !expectedBaseCursor.mockMode && curBefore.captured && !curBefore.mockMode {
							if curBefore.dev != expectedBaseCursor.dev || curBefore.inode != expectedBaseCursor.inode || curBefore.offset < expectedBaseCursor.offset {
								return nil, &sshFinalRefusal{Status: 10, Reason: "log_rotated", Screen: lastScreen}
							}
						}
						finalRaw, serr := readScreen(vctx)
						if serr != nil {
							return nil, serr
						}
						lastScreen = finalRaw
						replyScreenText = string(finalRaw)
						replyScreenFromCache = false
						finalRD := convo.CheckDialogReady(expectedAgent, string(finalRaw))
						if !finalRD.Ready {
							return nil, &sshFinalRefusal{Status: 21, Reason: "screen_not_ready", Screen: finalRaw}
						}
						if expectedStep != "" {
							gotStep := convo.DialogStepKey(expectedAgent, finalRD)
							if expectedAgent == "agy" && expectedIsText {
								if stripAgyDraftFromStepKey(gotStep) != stripAgyDraftFromStepKey(expectedStep) {
									return nil, &sshFinalRefusal{Status: 20, Reason: "menu_changed", Screen: finalRaw}
								}
							} else if gotStep != expectedStep {
								return nil, &sshFinalRefusal{Status: 20, Reason: "menu_changed", Screen: finalRaw}
							}
						}
						if expectedIsText {
							if convo.ClassifyDialogKind(expectedAgent, finalRD) != convo.V2DialogQuestion {
								return nil, &sshFinalRefusal{Status: 20, Reason: "menu_changed", Screen: finalRaw}
							}
							if expectedAgent == "claude" && (finalRD.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(finalRD.Semantic)) {
								return nil, &sshFinalRefusal{Status: 20, Reason: "menu_changed", Screen: finalRaw}
							}
							if expectedAgent == "agy" {
								if !(finalRD.AgyWriteInActive || (finalRD.Menu != nil && finalRD.Menu.Kind == "agy_ask_writein")) {
									return nil, &sshFinalRefusal{Status: 20, Reason: "menu_changed", Screen: finalRaw}
								}
								if finalRD.Menu == nil || agyCompactDraftText(finalRD.Menu.OwnDraft) != agyCompactDraftText(expectedText) {
									return nil, &sshFinalRefusal{Status: 20, Reason: "state_changed", Screen: finalRaw}
								}
							}
							if expectedAgent == "codex" && expectedTarget != "" {
								if verr := convo.VerifyDialogEnterTarget("codex", finalRD, expectedTarget); verr != nil {
									return nil, &sshFinalRefusal{Status: 20, Reason: "menu_changed", Screen: finalRaw}
								}
							}
						}
						if expectedIsSpace {
							if verr := convo.VerifyDialogSpaceTarget(expectedAgent, finalRD, expectedTarget); verr != nil {
								if errors.Is(verr, convo.ErrMenuChanged) {
									return nil, &sshFinalRefusal{Status: 20, Reason: "menu_changed", Screen: finalRaw}
								}
								return nil, &sshFinalRefusal{Status: 21, Reason: "menu_unreadable", Screen: finalRaw}
							}
						}
						if expectedAgent == "agy" {
							rawAgy, okAgy := s.readAgyTranscriptTailBytes(vctx, sess, expectedLogPath)
							if !okAgy {
								return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: finalRaw}
							}
							fAgy, _ := s.verifyAgyCallPendingV2(vctx, sess, expectedSID, expectedLogPath, expectedID, string(finalRaw), rawAgy)
							curAfter := s.snapshotLogFileCursor(vctx, sess, expectedLogPath, 0)
							if sess.Client() != nil {
								if !curBefore.captured || !curAfter.captured {
									if attempt == 0 {
										continue
									}
									return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: finalRaw}
								}
								if !curBefore.mockMode && !curAfter.mockMode {
									if curAfter.dev != curBefore.dev || curAfter.inode != curBefore.inode || curAfter.offset != curBefore.offset {
										if attempt == 0 {
											continue
										}
										return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: finalRaw}
									}
								} else if curAfter.offset != curBefore.offset {
									if attempt == 0 {
										continue
									}
									return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: finalRaw}
								}
							}
							switch fAgy.Status {
							case convo.InstanceOK:
								return finalRaw, nil
							case convo.InstanceAnswered:
								return nil, &sshFinalRefusal{Status: 10, Reason: "already_answered", Screen: finalRaw}
							case convo.InstanceSuperseded:
								return nil, &sshFinalRefusal{Status: 10, Reason: "instance_changed", Screen: finalRaw}
							case convo.InstanceAmbiguous:
								return nil, &sshFinalRefusal{Status: 11, Reason: "ambiguous_call_id", Screen: finalRaw}
							default:
								return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: finalRaw}
							}
						}
						if expectedAgent == "claude" {
							if finalRD.Semantic == nil || finalRD.Semantic.TopClipped || strings.TrimSpace(finalRD.Semantic.AgentType) != "" {
								return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: finalRaw}
							}
							fChk, _, _, ok := s.verifyClaudeCallV2Expanded(vctx, sess, expectedLogPath, expectedID, string(finalRaw), "")
							if !ok {
								return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: finalRaw}
							}
							curAfter := s.snapshotLogFileCursor(vctx, sess, expectedLogPath, 0)
							if sess.Client() != nil {
								if !curBefore.captured || !curAfter.captured {
									if attempt == 0 {
										continue
									}
									return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: finalRaw}
								}
								if !curBefore.mockMode && !curAfter.mockMode {
									if curAfter.dev != curBefore.dev || curAfter.inode != curBefore.inode || curAfter.offset != curBefore.offset {
										if attempt == 0 {
											continue
										}
										return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: finalRaw}
									}
								} else if curAfter.offset != curBefore.offset {
									if attempt == 0 {
										continue
									}
									return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: finalRaw}
								}
							}
							switch fChk.Status {
							case convo.InstanceOK:
								if !b.Fill && convo.KeysHaveOwnDraftClear(b.Keys) && (finalRD.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(finalRD.Semantic)) {
									return nil, &sshFinalRefusal{Status: 10, Reason: "state_changed", Screen: finalRaw}
								}
								return finalRaw, nil
							case convo.InstanceAnswered:
								return nil, &sshFinalRefusal{Status: 10, Reason: "already_answered", Screen: finalRaw}
							case convo.InstanceSuperseded:
								return nil, &sshFinalRefusal{Status: 10, Reason: "instance_changed", Screen: finalRaw}
							case convo.InstanceAmbiguous:
								return nil, &sshFinalRefusal{Status: 11, Reason: "ambiguous_call_id", Screen: finalRaw}
							default:
								return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: finalRaw}
							}
						}
						fCx, _, _, ok := s.verifyCodexCallV2Expanded(vctx, sess, b.Pane, expectedLogPath, expectedID, string(finalRaw))
						if !ok {
							return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: finalRaw}
						}
						curAfter := s.snapshotLogFileCursor(vctx, sess, expectedLogPath, 0)
						if sess.Client() != nil {
							if !curBefore.captured || !curAfter.captured {
								if attempt == 0 {
									continue
								}
								return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: finalRaw}
							}
							if !curBefore.mockMode && !curAfter.mockMode {
								if curAfter.dev != curBefore.dev || curAfter.inode != curBefore.inode || curAfter.offset != curBefore.offset {
									if attempt == 0 {
										continue
									}
									return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: finalRaw}
								}
							} else if curAfter.offset != curBefore.offset {
								if attempt == 0 {
									continue
								}
								return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: finalRaw}
							}
						}
						switch fCx.Status {
						case convo.InstanceOK:
							return finalRaw, nil
						case convo.InstanceAnswered:
							s.codexScreens.invalidateCall(codexPaneKey(sess.ID, b.Pane), expectedID)
							return nil, &sshFinalRefusal{Status: 10, Reason: "already_answered", Screen: finalRaw}
						case convo.InstanceSuperseded:
							s.codexScreens.invalidateCall(codexPaneKey(sess.ID, b.Pane), expectedID)
							return nil, &sshFinalRefusal{Status: 10, Reason: "instance_changed", Screen: finalRaw}
						case convo.InstanceAmbiguous:
							s.codexScreens.invalidateCall(codexPaneKey(sess.ID, b.Pane), expectedID)
							return nil, &sshFinalRefusal{Status: 11, Reason: "ambiguous_call_id", Screen: finalRaw}
						default:
							s.codexScreens.invalidateCall(codexPaneKey(sess.ID, b.Pane), expectedID)
							return nil, &sshFinalRefusal{Status: 11, Reason: "missing_call_id", Screen: finalRaw}
						}
					}
					return nil, &sshFinalRefusal{Status: 10, Reason: "screen_changed", Screen: lastScreen}
				}
				replyGateForLog = gate
			}
		} else {
			ended.Done()
			reason = errCodeApprovalTerminalOnly
			writeApprovalTerminalOnly(w)
			return
		}
	case front.agent == "devin" && what == "send":
		// (Devin CLI: verify its input box is present, idle (not working), and
		// empty before typing so messages never land on a draft, working spinner,
		// approval menu, or model picker; ANSI colour distinguishes grey
		// placeholders from user drafts.)
		refuse := func(status int, code, msg string) {
			ended.Done()
			reason = code
			writeError(w, status, code, msg)
		}
		sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := sshx.Exec(sctx, sess.Client(), devinColorScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		scancel()
		if isPaneMovedExit(err) {
			refuse(http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if errors.Is(err, sshx.ErrBusy) {
			ended.Done()
			reason = "busy"
			writeSSHChannelsBusy(w)
			return
		}
		if err != nil {
			refuse(http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
			return
		}
		plain := panelSGR.ReplaceAllString(string(res.Out), "")
		box, boxed := convo.DevinBoxDigest([]byte(plain))
		switch err := devinIdleInput(string(res.Out)); {
		case errors.Is(err, errDevinAsks):
			refuse(http.StatusConflict, "agent_waiting", err.Error())
			return
		case errors.Is(err, errDraft):
			refuse(http.StatusConflict, "draft", err.Error())
			return
		case errors.Is(err, errBusyAgent):
			refuse(http.StatusConflict, "working", err.Error())
			return
		case errors.Is(err, errDevinPicker):
			refuse(http.StatusConflict, "dialog_open", err.Error())
			return
		case err != nil || !boxed:
			refuse(http.StatusConflict, "cannot_verify", "its input is not seen on its screen: send it in the terminal")
			return
		}
		gate = "dfree:" + box
	case front.agent == "agy" && (what == "send" || what == "command" || what == "send_now"):
		// (Antigravity CLI: verify its input box is present and empty before
		// typing or Alt+M send_now so messages/commands never land on a prompt
		// or draft; ANSI colour distinguishes grey placeholders/suggestions
		// from user drafts, folded lines, and attachments.)
		refuse := func(status int, code, msg string) {
			ended.Done()
			reason = code
			writeError(w, status, code, msg)
		}
		var cleanOut []byte
		var paneCols int
		var info agyBoxInfo
		var box string
		autoSkipTried := false
		for sample := 0; ; sample++ {
			sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
			var err error
			cleanOut, paneCols, _, err = s.readAgyColorScreenWithCols(sctx, sess, b.Pane, socket)
			scancel()
			if isPaneMovedExit(err) {
				refuse(http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
				return
			}
			if errors.Is(err, sshx.ErrBusy) {
				ended.Done()
				reason = "busy"
				writeSSHChannelsBusy(w)
				return
			}
			if err != nil {
				refuse(http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
				return
			}
			if _, _, _, okSurvey := agyDetectFeedbackSurveyFromRaw(cleanOut, paneCols); okSurvey {
				if !autoSkipTried && (what == "send" || what == "command" || what == "mode") {
					autoSkipTried = true
					if newRaw, newCols, skipped := s.autoSkipAgySurveyIfPresent(ctx, sess, b.Pane, socket, front.pid, front.start, front.sid, front.log, cleanOut, paneCols, &ended); skipped {
						cleanOut, paneCols = newRaw, newCols
					}
				}
				if sd2, _, _, stillSurvey := agyDetectFeedbackSurveyFromRaw(cleanOut, paneCols); stillSurvey {
					ended.Done()
					reason = "proactive_feedback"
					writeErrorExtra(w, http.StatusConflict, "proactive_feedback", "Antigravity CLI is showing an experience survey; skip it to continue.", map[string]any{
						"survey_digest": sd2,
					})
					return
				}
			}
			var boxed bool
			info, boxed = agyBoxInspectWithCols(cleanOut, paneCols)
			box = info.digest
			retryNoInput := false
			switch err := agyIdleInputColorWithCols(string(cleanOut), paneCols); {
			case errors.Is(err, errAgyAsks):
				refuse(http.StatusConflict, "agent_waiting", "it asks for an answer: answer it in the terminal first")
				return
			case errors.Is(err, errAgySubagentView):
				refuse(http.StatusConflict, "subagent_view", "a subagent view is open in the terminal")
				return
			case errors.Is(err, errAgyPicker):
				refuse(http.StatusConflict, "picker", "an interactive panel is open in the terminal")
				return
			case errors.Is(err, errDraft):
				// Support in_box submit for agy send ONLY when the box is on col-0
				// ">", complete (no folded lines or attachments), and holds the
				// exact full message verbatim (respecting blank lines, indent & cols).
				if what == "send" && boxed && !info.isSurvey && info.chevron == '>' && info.complete && info.hasVisibleDraft && box != "" && agyDraftMatchesExactWithCols(info.rawDraftLines, text, info.paneCols) {
					inBox = true
					gate = "abox:" + box
					press = []string{"enter"}
					if sess.CurrentPersistence() == "tmux" {
						press = []string{"Enter"}
					}
					break
				}
				ended.Done()
				reason = "draft"
				if boxed && !info.isSurvey && info.hasVisibleDraft && info.visibleDraft != "" && box != "" {
					clipped := clip(info.visibleDraft, 200)
					truncated := clipped != info.visibleDraft || !info.complete
					complete := info.exactComplete() && !truncated
					writeErrorExtra(w, http.StatusConflict, "draft", err.Error(), map[string]any{
						"draft":     clipped,
						"digest":    box,
						"complete":  complete,
						"truncated": truncated,
						"chevron":   string(info.chevron),
					})
				} else if boxed && !info.isSurvey && box != "" {
					writeErrorExtra(w, http.StatusConflict, "draft", err.Error(), map[string]any{
						"digest":    box,
						"complete":  false,
						"truncated": true,
						"chevron":   string(info.chevron),
					})
				} else {
					writeError(w, http.StatusConflict, "draft", err.Error())
				}
				return
			case errors.Is(err, errAgyModePrompt):
				if what == "send_now" {
					refuse(http.StatusConflict, "screen_changed", "the input box is not ready for send now")
					return
				}
				if !boxed || box == "" {
					retryNoInput = true
				}
			case err != nil || !boxed || box == "":
				plain := sgr.ReplaceAllString(strings.ReplaceAll(strings.ReplaceAll(string(cleanOut), "\x00", ""), "\r", ""), "")
				if top := agyTopLevelBlocker(plain); top != "" {
					switch top {
					case "workspace_trust":
						refuse(http.StatusConflict, "agent_waiting", "it asks for an answer: answer it in the terminal first")
					case "subagent_view", "subagent_detail", "transcript_view":
						refuse(http.StatusConflict, "subagent_view", "a subagent view is open in the terminal")
					default:
						refuse(http.StatusConflict, "cannot_verify", "its input is not seen on its screen: send it in the terminal")
					}
					return
				}
				retryNoInput = true
			}
			if !retryNoInput {
				break
			}
			if what == "send" && !b.Fill {
				if isInitialNoSession(b.Session) || b.RequireInitialSession {
					if !try.lastNoInput && try.noInputN < len(sendInitialNoInputRetryDelays) &&
						sendCheckFailedSleep(ctx, sendInitialNoInputRetryDelays[try.noInputN]) {
						ended.Done()
						retryKind = pressRetryNoInput
						return
					}
				} else if sample < len(sendNoInputRetryDelays) {
					if sendCheckFailedSleep(ctx, sendNoInputRetryDelays[sample]) {
						continue
					}
				}
			}
			refuse(http.StatusConflict, "cannot_verify", "its input is not seen on its screen: send it in the terminal")
			return
		}
		if what == "send_now" {
			if info.isSurvey || info.chevron != '>' || info.hasVisibleDraft || info.hasFoldedDraft || info.hasAttachments {
				refuse(http.StatusConflict, "draft", "its input box must be empty before sending queued messages")
				return
			}
			qDig, okQ := agyActiveQueuedDigestWithCols(string(cleanOut), paneCols)
			if !okQ || qDig == "" {
				refuse(http.StatusConflict, "screen_changed", "no active queued messages remain on screen")
				return
			}
			gate = "asendnow:" + box + ":" + qDig
			break
		}
		if !inBox {
			gate = "afree:" + box
		}
	case front.agent == "agy" && what == "interrupt":
		// Pre-check live screen so ProactiveFeedbackModel returns explicit 409
		// proactive_feedback + survey_digest (0 keys); if screen read fails,
		// fall through to host-side astop which still enforces strict running
		// positive evidence and survey exclusion.
		sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
		cleanOut, paneCols, _, serr := s.readAgyColorScreenWithCols(sctx, sess, b.Pane, socket)
		scancel()
		if serr == nil {
			if sd, _, _, okSurvey := agyDetectFeedbackSurveyFromRaw(cleanOut, paneCols); okSurvey {
				ended.Done()
				reason = "proactive_feedback"
				writeErrorExtra(w, http.StatusConflict, "proactive_feedback", "Antigravity CLI is showing an experience survey; skip it to continue.", map[string]any{
					"survey_digest": sd,
				})
				return
			}
		}
		gate = "astop"
	case front.agent == "claude" && (what == "send" || what == "send_now" || what == "mode"):
		gate = "free" // (not while it waits: what is typed would go to its question)
	case front.agent == "claude" && what == "interrupt":
		gate = "stop" // (a subagent's conversation shown: Escape would stop that one — agent-view.md)
	case front.agent == "codex" && (what == "send" || what == "send_now"):
		// (Nor onto words in its input — a draft typed in the terminal: one
		// message of both, 11-15 review. Where its screen cannot be read or
		// told, as before: the host's gate still keeps it out of an approval.)
		sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := sshx.Exec(sctx, sess.Client(), convoColorScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: pressSlotWait(what)})
		scancel()
		if isPaneMovedExit(err) {
			ended.Done()
			reason = "pane_moved"
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if err != nil && try.repeat {
			ended.Done()
			reason = "check_failed"
			writeError(w, http.StatusConflict, "check_failed", "could not verify the agent in this pane; nothing was sent")
			return
		}
		if err == nil {
			norm := strings.ReplaceAll(string(res.Out), "\r", "")
			plain := sgr.ReplaceAllString(norm, "")
			if _, ok := convo.ParseWorkspaceTrust("codex", norm); ok {
				ended.Done()
				reason = "agent_waiting"
				writeError(w, http.StatusConflict, "agent_waiting", "it asks for confirmation before continuing: answer it first")
				return
			}
			if _, ok := convo.ParseStartupUpdatePrompt("codex", norm); ok {
				ended.Done()
				reason = "agent_waiting"
				writeError(w, http.StatusConflict, "agent_waiting", "it asks for confirmation before continuing: answer it first")
				return
			}
			if codexAnyDialogOpen(plain) {
				ended.Done()
				reason = "dialog_open"
				writeError(w, http.StatusConflict, "dialog_open", "a picker or dialog is open in the terminal: close it first")
				return
			}
			if codexHasDraft(norm) {
				ended.Done()
				reason = "draft"
				if d, ok := codexDraftText(norm); ok {
					if _, dig, _ := screenOf([]byte(plain)); dig != "" {
						writeErrorExtra(w, http.StatusConflict, "draft", "its input holds words typed in the terminal", map[string]any{"draft": clip(d, 200), "digest": dig})
						return
					}
				}
				writeError(w, http.StatusConflict, "draft", "its input holds words typed in the terminal")
				return
			}
			if what == "send" && !b.Fill && (isInitialNoSession(b.Session) || b.RequireInitialSession) {
				if inspectScreenBlocker("codex", norm, false).Code == "no_input" {
					if !try.lastNoInput && try.noInputN < len(sendInitialNoInputRetryDelays) &&
						sendCheckFailedSleep(ctx, sendInitialNoInputRetryDelays[try.noInputN]) {
						ended.Done()
						retryKind = pressRetryNoInput
						return
					}
					ended.Done()
					reason = "cannot_verify"
					writeError(w, http.StatusConflict, "cannot_verify", "its input is not seen on its screen: send it in the terminal")
					return
				}
			}
			if what == "send" && b.QueueIfBusy && !b.Queue {
				codexQueueNow = codexScreenWorking(plain)
			}
		} else if what == "send" && b.QueueIfBusy && !b.Queue {
			if errors.Is(err, sshx.ErrBusy) {
				ended.Done()
				reason = "busy"
				writeSSHChannelsBusy(w)
				return
			}
			if st := s.convos.peek(convoStateKey(sess, b.Pane)); st != nil {
				st.mu.Lock()
				codexQueueNow = st.status == "busy"
				st.mu.Unlock()
			}
		}
		gate = "cfree" // (likewise: typed into its approval, the Enter would answer it)
	case front.agent == "opencode" && front.ocService && what == "send":
		// (OpenCode 2: likewise — its question or permission prompt takes
		// its input's place, an Enter would answer it. Nor onto words in
		// its input (what /undo put back there, say): one message of both.
		// Its screen read now, its input seen there and empty; the host
		// sees it there again before typing, and before the Enter.)
		refuse := func(status int, code, msg string) {
			ended.Done()
			reason = code
			writeError(w, status, code, msg)
		}
		var box string
		for sample := 0; ; sample++ {
			sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
			res, err := sshx.Exec(sctx, sess.Client(), convoColorScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			scancel()
			if isPaneMovedExit(err) {
				refuse(http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
				return
			}
			if errors.Is(err, sshx.ErrBusy) {
				ended.Done()
				reason = "busy"
				writeSSHChannelsBusy(w)
				return
			}
			if err != nil {
				refuse(http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
				return
			}
			rawScreen := strings.ReplaceAll(string(res.Out), "\r", "")
			if ocAnyDialogOpen(rawScreen) {
				refuse(http.StatusConflict, "dialog_open", errOCDialogOpen.Error())
				return
			}
			plainOut := []byte(sgr.ReplaceAllString(string(res.Out), ""))
			shown, _, _ := screenOf(plainOut)
			var boxed bool
			box, boxed = ocBoxDigest(plainOut)
			retryNoInput := false
			switch err := ocIdleInput(shown); {
			case errors.Is(err, errOcAsks):
				refuse(http.StatusConflict, "agent_waiting", "it asks for an answer: answer it in the terminal first")
				return
			case errors.Is(err, errDraft):
				refuse(http.StatusConflict, "draft", err.Error())
				return
			case err != nil || !boxed:
				retryNoInput = true
			}
			if !retryNoInput {
				break
			}
			if !b.Fill {
				if isInitialNoSession(b.Session) || b.RequireInitialSession {
					if !try.lastNoInput && try.noInputN < len(sendInitialNoInputRetryDelays) &&
						sendCheckFailedSleep(ctx, sendInitialNoInputRetryDelays[try.noInputN]) {
						ended.Done()
						retryKind = pressRetryNoInput
						return
					}
				} else if sample < len(sendNoInputRetryDelays) {
					if sendCheckFailedSleep(ctx, sendNoInputRetryDelays[sample]) {
						continue
					}
				}
			}
			refuse(http.StatusConflict, "cannot_verify", "its input is not seen on its screen: send it in the terminal")
			return
		}
		gate = "ofree:" + box
	case what == "command" && front.agent == "codex":
		// (Not while it waits for an answer: typed into it; nor onto a draft
		// in its input: one message of both. Its screen read now, its input
		// seen empty, and typed only on that screen; while it works, Codex
		// refuses the command itself.)
		// (Refused before any keys: the pane's turn given back now — no
		// command of its is to end on the host.)
		refuse := func(status int, code, msg string) {
			ended.Done()
			reason = code
			writeError(w, status, code, msg)
		}
		sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := sshx.Exec(sctx, sess.Client(), convoScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		scancel()
		if isPaneMovedExit(err) {
			refuse(http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if errors.Is(err, sshx.ErrBusy) {
			ended.Done()
			reason = "busy"
			writeSSHChannelsBusy(w)
			return
		}
		if err != nil {
			refuse(http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
			return
		}
		shown, digest, _ := screenOf(res.Out)
		if _, ok := convo.ParseWorkspaceTrust("codex", shown); ok {
			refuse(http.StatusConflict, "agent_waiting", "it asks for confirmation before continuing: answer it first")
			return
		}
		if _, ok := convo.ParseStartupUpdatePrompt("codex", shown); ok {
			refuse(http.StatusConflict, "agent_waiting", "it asks for confirmation before continuing: answer it first")
			return
		}
		if codexAnyDialogOpen(shown) {
			refuse(http.StatusConflict, "dialog_open", "a picker or dialog is open in the terminal: close it first")
			return
		}
		switch err := codexIdleInput(shown); {
		case errors.Is(err, errDraft):
			ended.Done()
			reason = "draft"
			if d, ok := codexDraftText(shown); ok && digest != "" {
				writeErrorExtra(w, http.StatusConflict, "draft", err.Error(), map[string]any{"draft": clip(d, 200), "digest": digest})
				return
			}
			writeError(w, http.StatusConflict, "draft", err.Error())
			return
		case errors.Is(err, errBusyAgent):
			refuse(http.StatusConflict, "working", err.Error())
			return
		case err != nil:
			refuse(http.StatusConflict, "picker", err.Error())
			return
		}
		gate = "cscreen:" + digest
	case what == "command":
		gate = "idle" // (not while it works either: it would wait in its queue, and run when no one looks)
	case what == "close_dialog":
		if front.agent == "agy" {
			if !hex16Digest.MatchString(b.ScreenDigest) {
				ended.Done()
				reason = "screen_changed"
				writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before closing")
				return
			}
			gate = "aescp:" + b.ScreenDigest
			break
		}
		gate = "dialog" // (closed meanwhile, the Escape would stop what it does now)
	case what == "panel":
		// (Not Claude Code's: refused above. Whichever key, only while one is open.)
		gate = "panel"
		if b.Live {
			gate = "look" // (the terminal shown as it is, whatever is up there: see convo_panel.go)
		}
		if front.agent == "agy" && len(b.Keys) == 1 && b.Keys[0] == "esc" {
			// Race-free Esc guard for agy panels (P1-2): ALWAYS require a
			// client-supplied frame digest matching the panel view the user
			// saw; never synthesize a fresh digest on the server.
			if !hexDigest.MatchString(b.Digest) {
				ended.Done()
				reason = "screen_changed"
				writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering")
				return
			}
			gate = "aescp:" + b.Digest
			break
		}
		// (Codex's terminal: a letter too — its approvals answer to "y", "p":
		// only on the screen shown — review p4b.)
		codexLetter := front.agent == "codex" && b.Live && panelLetter.MatchString(b.Keys[0])
		if codexLetter && !hexDigest.MatchString(b.Digest) {
			ended.Done()
			reason = "bad_request"
			writeError(w, http.StatusBadRequest, "bad_request", "a key to Codex's terminal goes with the screen it was pressed on")
			return
		}
		if panelSettles(b.Keys[0]) || codexLetter {
			if b.Live && front.agent == "claude" {
				if cdGate, ok := s.lookCountdowns.gateWithPrefix("lookcd", b.Digest, time.Now()); ok {
					gate = cdGate
				} else {
					gate += ":" + b.Digest
				}
			} else {
				gate += ":" + b.Digest
			}
		}
	}
	// Claude Code's box holding words already — a message a stop
	// interrupted, which it puts back there, or words typed in the
	// terminal: pasted after them, the two went as one message, and the
	// page, waiting for its own, never saw it arrive. Its screen read with
	// its colours first (the conversation's own box in front): the same
	// words, Enter only; others, refused, said what they are; greyed ones (a
	// suggestion) are none. Not read: as before.
	if front.agent == "claude" && (what == "send" || what == "command") {
		look := func() (string, bool, bool) {
			sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
			defer scancel()
			res, err := sshx.Exec(sctx, sess.Client(), convoColorScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			return string(res.Out), err == nil, isPaneMovedExit(err)
		}
		scr, ok, moved := look()
		if moved {
			ended.Done()
			reason = "pane_moved"
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if ok && what == "send" && !b.Fill && (isInitialNoSession(b.Session) || b.RequireInitialSession) {
			if inspectScreenBlocker("claude", scr, false).Code == "no_input" {
				if !try.lastNoInput && try.noInputN < len(sendInitialNoInputRetryDelays) &&
					sendCheckFailedSleep(ctx, sendInitialNoInputRetryDelays[try.noInputN]) {
					ended.Done()
					retryKind = pressRetryNoInput
					return
				}
			}
		}
		plain := sgr.ReplaceAllString(scr, "")
		ls, read := boxDraftLines(scr)
		main := ok && claudeOwner(plain, false) == "main"
		// (Another thing in its place, an approval say: the host's gate tells which.)
		if try.repeat && (!ok || (main && !read)) {
			ended.Done()
			reason = "check_failed"
			writeError(w, http.StatusConflict, "check_failed", "could not verify the agent in this pane; nothing was sent")
			return
		}
		if main {
			if read && len(ls) > 0 {
				d := strings.Join(ls, " ")
				if what == "send" && boxSame(ls, text) && boxDigest(plain) != "" {
					inBox, gate, press = true, "box:"+boxDigest(plain), []string{"enter"}
					if sess.CurrentPersistence() == "tmux" {
						press = []string{"Enter"}
					}
				} else {
					ended.Done()
					outcome, reason = "refused", "box_draft"
					extra := map[string]any{"draft": clip(d, 200)}
					if dig := boxDigest(plain); dig != "" {
						extra["digest"] = dig
					}
					writeErrorExtra(w, http.StatusConflict, "box_draft", "its input holds other words: sent after them, the two would go as one", extra)
					return
				}
			}
		}
	}
	done := ended.Done
	if front.agent == "codex" {
		// (Its title read before this, of before it: read again after, whatever
		// came of it — after the command ended on the host, not only after this
		// request gave up on it.)
		s.codexPressed(sess, b.Pane)
		defer s.codexPressed(sess, b.Pane)
		done = func() {
			s.codexPressed(sess, b.Pane)
			ended.Done()
		}
	}
	if front.agent == "agy" {
		s.agyPressed(sess, b.Pane)
		defer s.agyPressed(sess, b.Pane)
		prevDone := done
		done = func() {
			s.agyPressed(sess, b.Pane)
			prevDone()
		}
	}
	if front.agent == "devin" {
		s.devinPressed(sess, b.Pane)
		defer s.devinPressed(sess, b.Pane)
		prevDone := done
		done = func() {
			s.devinPressed(sess, b.Pane)
			prevDone()
		}
	}
	if front.agent == "opencode" {
		s.ocPressed(sess, b.Pane)
		defer s.ocPressed(sess, b.Pane)
		prevDone := done
		done = func() {
			s.ocPressed(sess, b.Pane)
			prevDone()
		}
	}
	lenSpec := strconv.Itoa(len(text))
	if press != nil {
		lenSpec = "keys"
	}
	if what == "send" && front.agent == "claude" && !inBox && hasPicturePath(text) {
		lenSpec = strconv.Itoa(len(text)) + "@"
		press = nil
	}
	if what == "reply" && b.Fill {
		lenSpec = strconv.Itoa(len(text)) + "-"
		press = nil
	}
	if what == "send" && front.agent == "agy" && b.Immediate && !inBox {
		// (Antigravity CLI 1.4.0+: Alt+M submits using the opposite of Queued
		// Messages — Send Immediately while in default Queue mode. When inBox
		// is true, keep Enter-only submission on the already-typed draft.)
		lenSpec = strconv.Itoa(len(text)) + "!"
		press = nil
	}
	codexQueued := false
	if what == "send" && front.agent == "codex" {
		// (Its pictures' paths each pasted on its own: Codex takes them for pictures — plans/4-codex-images.md.)
		parts := codexPasteParts(text)
		if parts != nil {
			ns := make([]string, len(parts))
			for i, x := range parts {
				ns[i] = strconv.Itoa(x)
			}
			lenSpec = strings.Join(ns, "+")
			press = nil
		}
		codexQueued = b.Queue || codexQueueNow
		if codexQueued {
			// (Queued after its turn: Tab, not Enter — Enter while it works goes into it.)
			base := strconv.Itoa(len(text))
			if parts != nil {
				base = lenSpec
			}
			lenSpec = base + "~"
			press = nil
		}
	}
	in := text
	if inBox {
		in = "" // (Enter only: nothing pasted)
	}
	roundBeforePress := s.paneRound(sess.ID, b.Pane)
	var sendStartedAtMs int64
	if (what == "send" || what == "send_now") && s.store != nil {
		sendStartedAtMs = s.store.Now().UnixMilli()
	}
	var refusalMeta *gatedRefusalMeta
	var corraldLogCursor *proto.PaneSendLogCursor
	var outBytes []byte
	runOnce := func(rel func()) ([]byte, error) {
		refusalMeta = nil
		corraldLogCursor = nil
		if try.repeat && (r.Context().Err() != nil || sendCheckFailedNow().After(try.deadline)) {
			// (Given up on, or too late by now: not sent behind the person's back.)
			if rel != nil {
				rel()
			}
			return nil, &sshx.ExitError{Status: exitCheckFailed}
		}
		return s.runGated(ctx, sess, gatedReq{
			Gate:                        gate,
			Mode:                        sess.CurrentPersistence(),
			Session:                     sess.CurrentTmuxSession(),
			Pane:                        b.Pane,
			Socket:                      socket,
			PID:                         b.PID,
			Start:                       b.Start,
			SID:                         b.Session,
			LenSpec:                     lenSpec,
			Keys:                        press,
			Read:                        modeLines(what),
			Text:                        in,
			MaxOut:                      sendOut,
			Release:                     rel,
			AwaitSlot:                   pressSlotWait(what),
			What:                        what,
			Agent:                       front.agent,
			MenuWant:                    menuWant,
			InitialScreen:               initialReplyScreen,
			InstanceID:                  semInstanceID,
			LogPath:                     semLogPath,
			RefusalOut:                  &refusalMeta,
			LogCursorOut:                &corraldLogCursor,
			ForceSSH:                    sshForceFallback,
			VerifyFinalScreenWithReader: sshVerifyFinalWithReader,
		})
	}
	var preSubmitCursor logReceiptCursor
	if s.approvalReceiptsOn() && what == "reply" && !b.Fill && semInstanceID != "" && !strings.HasPrefix(gate, "call:") {
		if _, _, ok := isApprovalReceiptEligibleReply(front.agent, semToolName, b.Keys, text); ok {
			receiptLogPath := front.log
			if receiptLogPath == "" {
				receiptLogPath = semLogPath
			}
			if front.agent == "opencode" {
				preSubmitCursor = logReceiptCursor{
					captured:         true,
					isOpenCodeSQLite: true,
					ocTimeUpdated:    ocBeforeTimeUpdated,
					ocDBPath:         receiptLogPath,
				}
			} else {
				preSubmitCursor = s.captureLogReceiptCursor(ctx, sess, socket, b.Pane, front.agent, receiptLogPath, sess.CurrentPersistence() == store.PersistHerdr)
			}
		}
	}
	preAgyGen := int64(0)
	preAgyStep := -1
	hasPreAgy := false
	if what == "interrupt" && gate == "astop" {
		stPre := s.convos.peek(convoStateKey(sess, b.Pane))
		if stPre == nil && sess.CurrentPersistence() == "tmux" {
			stPre = s.convos.peek(convoStateKey(sess, ""))
		}
		if stPre != nil {
			stPre.mu.Lock()
			if ag, ok := stPre.parser.(*convo.Agy); ok && stPre.bind != nil &&
				stPre.bind.PID == b.PID && stPre.bind.Start == b.Start &&
				(b.Session == "" || stPre.bind.Session == "" || strings.EqualFold(stPre.bind.Session, b.Session)) {
				preAgyGen = stPre.gen
				preAgyStep = ag.MaxStep()
				hasPreAgy = true
			}
			stPre.mu.Unlock()
		}
	}
	outBytes, err = runOnce(done)
	if refusalMeta != nil {
		if refusalMeta.Stage != "" {
			replyStage = refusalMeta.Stage
		}
		replyKeyIndex = refusalMeta.KeyIndex
		replyKeysSent = refusalMeta.KeysSent
		if refusalMeta.PromptRegion != "" {
			replyPromptRegion = refusalMeta.PromptRegion
		}
		if refusalMeta.ScreenText != "" {
			replyScreenText = refusalMeta.ScreenText
			replyScreenFromCache = false
		} else if refusalMeta.PromptRegion != "" && replyScreenFromCache {
			// corrald returned its refusal-time prompt region without a full
			// screen (e.g. older daemon): drop the stale gateway-cached screen
			// so only refusal-time evidence is recorded.
			replyScreenText = ""
			replyScreenFromCache = false
		}
		if ps := parsePromptStructFromSummary(refusalMeta.PromptSummary); ps != nil {
			replyPromptStruct = ps
		}
		if refusalMeta.LogExpected != nil {
			replyLogExpected = refusalMeta.LogExpected
			if refusalMeta.LogExpected.Version != "" {
				replyAgentVersion = refusalMeta.LogExpected.Version
			}
		}
	}
	var exitErr *sshx.ExitError
	switch {
	case err == nil:
		outcome = "typed"
		if b.Pane != "" {
			s.notePaneInput(sess.ID, b.Pane)
			switch what {
			case "interrupt":
				s.mayMarkRoundInterrupted(sess.ID, b.Pane, roundBeforePress, doneDecisionEvidence{
					LiveRead: true,
					Complete: true,
					Positive: true,
					Round:    roundBeforePress,
					ArmNext:  true,
					Source:   "user_stop",
				})
			case "send", "command", "send_now":
				s.clearPaneDoneSuppress(sess.ID, b.Pane)
			case "reply":
				if front != nil && front.agent == "devin" && len(b.Keys) == 1 && b.Keys[0] == "esc" {
					s.mayMarkRoundInterrupted(sess.ID, b.Pane, roundBeforePress, doneDecisionEvidence{
						LiveRead: true,
						Complete: true,
						Positive: true,
						Round:    roundBeforePress,
						ArmNext:  true,
						Source:   "user_stop",
					})
				}
			}
		}
	case errors.Is(err, gw.ErrUnknownResult):
		outcome = "unknown"
		reason = "corrald_unknown_result"
	case errors.Is(err, sshx.ErrBusy):
		reason = "ssh_channels_busy" // (not started: nothing was typed)
	case errors.As(err, &exitErr) && exitErr.Status == exitPartialSent:
		reason = "partial_sent"
		detail := ""
		if refusalMeta != nil && refusalMeta.Reason != "" {
			detail = refusalMeta.Reason
		}
		msg := "some keys were already sent before the prompt changed; check the terminal"
		switch detail {
		case "check_failed":
			msg = "some keys were already sent before the agent check failed; check the terminal"
		case "agent_changed":
			msg = "some keys were already sent before the agent changed; check the terminal"
		case "pane_moved":
			msg = "some keys were already sent before the pane moved; check the terminal"
		}
		writeErrorExtra(w, http.StatusConflict, "partial_sent", msg, map[string]any{
			"keys_sent": replyKeysSent,
			"stage":     replyStage,
			"key_index": replyKeyIndex,
			"detail":    detail,
		})
		return
	case errors.As(err, &exitErr) && exitErr.Status == exitApprovalTerminalOnly:
		reason = errCodeApprovalTerminalOnly
		writeApprovalTerminalOnly(w)
		return
	case errors.As(err, &exitErr) && exitErr.Status == exitTmuxPaneMoved:
		reason = "pane_moved"
		writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
		return
	case errors.As(err, &exitErr) && exitErr.Status == exitCheckFailed:
		// (Not OpenCode: which conversation it shows is told by a title that may
		// be some moments old, and it may be changing right now.)
		if !try.last && gate != "" && press == nil && !codexQueued && front.agent != "opencode" &&
			!sendCheckFailedNow().Add(sendCheckFailedRetryDelay).After(try.deadline) &&
			sendCheckFailedSleep(r.Context(), sendCheckFailedRetryDelay) {
			retryKind = pressRetryCheckFailed
			return
		}
		reason = "check_failed"
		writeError(w, http.StatusConflict, "check_failed", "could not verify the agent in this pane; nothing was sent")
		return
	case errors.As(err, &exitErr) && (exitErr.Status == exitCheckFailedTyped || (exitErr.Status == 8 && gatedErrorStage(err, refusalMeta) == "after_enter")):
		outcome = "unknown"
		reason = "typed_check_failed"
		writeTypedCheckFailed(w, gatedErrorStage(err, refusalMeta), "text was typed into the pane, but the agent could not be verified before submitting; check the terminal")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 3:
		reason = "agent_changed"
		writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this agent")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 7:
		reason = "busy" // (another to the pane on the host still: nothing typed)
	case errors.As(err, &exitErr) && exitErr.Status == 4:
		reason = "send_failed" // (nothing typed)
	case errors.As(err, &exitErr) && exitErr.Status == 9 && (what == "close_dialog" || what == "panel"):
		reason = "no_dialog"
		writeError(w, http.StatusConflict, "no_dialog", "no dialog of its own is open any more: nothing pressed")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 9 && what == "reply":
		reason = "not_waiting"
		writeError(w, http.StatusConflict, "not_waiting", "it no longer waits for an answer")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 9:
		reason = "agent_waiting"
		writeError(w, http.StatusConflict, "agent_waiting", "it waits for an answer, or has a dialog open: answer it first")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 5 && gate != "":
		reason = "typed_not_sent"
		writeError(w, http.StatusConflict, "typed_not_sent", "the text is in its input, not sent: it came to wait for an answer first")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 18:
		// (Claude Code's box holding our words still after Enter, twice: see
		// taken() in the script.)
		reason = "enter_not_taken"
		writeError(w, http.StatusConflict, "enter_not_taken", "the text is in its input, but Enter did not send it: press Enter in the terminal")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 17:
		reason = "draft" // (OpenCode's input holding words, seen on the host: nothing typed)
		writeError(w, http.StatusConflict, "draft", "its input changed since it was seen empty (words typed there?): nothing typed")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 10:
		if !try.lastScreen && isPreTypeScreenChanged(what, b, gate, press, inBox, codexQueued, err, refusalMeta) &&
			!sendCheckFailedNow().Add(sendScreenChangedRetryDelay).After(try.deadline) &&
			sendCheckFailedSleep(r.Context(), sendScreenChangedRetryDelay) {
			retryKind = pressRetryScreenChanged
			return
		}
		if what == "interrupt" && gate == "astop" {
			scr := replyScreenText
			paneCols := s.agyPaneCols(sess, b.Pane)
			if scr == "" {
				if cleanOut, pCols, _, serr := s.readAgyColorScreenWithCols(ctx, sess, b.Pane, socket); serr == nil {
					scr = string(cleanOut)
					paneCols = pCols
				}
			}
			if scr != "" {
				if isIdleBox, hasIntNotice := agyScreenIdleBoxState(scr, paneCols); isIdleBox {
					st := s.convos.peek(convoStateKey(sess, b.Pane))
					if st == nil && sess.CurrentPersistence() == "tmux" {
						st = s.convos.peek(convoStateKey(sess, ""))
					}
					concurrentNewTurn := false
					if st != nil {
						st.mu.Lock()
						bindMatch := st.bind != nil &&
							st.bind.PID == b.PID &&
							st.bind.Start == b.Start &&
							(b.Session == "" || st.bind.Session == "" || strings.EqualFold(st.bind.Session, b.Session))
						if hasPreAgy && bindMatch && st.gen == preAgyGen {
							// Sync transcript_full.jsonl first so any GENERIC / PLANNER_RESPONSE /
							// USER_INPUT rows already flushed to disk are ingested before reconciling.
							_, _ = s.readConvoWithCtx(ctx, sess, st, false)
							if ag, ok := st.parser.(*convo.Agy); ok && st.gen == preAgyGen {
								if ag.Status() == "busy" {
									if ag.MaxStep() <= preAgyStep {
										if ag.ReconcileScreenStopped(hasIntNotice, time.Now()) {
											st.status = ag.Status()
											st.agyDBWasBusy = false
										}
									} else {
										concurrentNewTurn = true
									}
								}
							} else {
								concurrentNewTurn = true
							}
						} else {
							// No verified pre-stop snapshot (e.g. st was evicted or initialized
							// concurrently while runOnce ran), binding changed, or parser gen
							// advanced: never mutate st.parser or mark a concurrent turn stopped.
							concurrentNewTurn = true
						}
						st.mu.Unlock()
					}
					if hasIntNotice && !concurrentNewTurn && b.Pane != "" {
						s.mayMarkRoundInterrupted(sess.ID, b.Pane, roundBeforePress, doneDecisionEvidence{
							LiveRead: true,
							Complete: true,
							Positive: true,
							Round:    roundBeforePress,
							Source:   "user_stop",
						})
					}
					outcome = "already_stopped"
					writeJSON(w, http.StatusOK, map[string]any{"ok": true, "already_stopped": true})
					return
				}
			}
			reason = "dialog_open"
			writeError(w, http.StatusConflict, "dialog_open", "a dialog or panel is open in the terminal: close it first")
			return
		}
		if refusalMeta != nil && what == "reply" {
			switch refusalMeta.Reason {
			case "already_answered":
				reason = "already_answered"
				writeError(w, http.StatusConflict, "already_answered", "this prompt was already answered")
				return
			case "instance_changed":
				reason = "instance_changed"
				writeError(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering")
				return
			case "prompt_content_mismatch":
				reason = "prompt_content_mismatch"
				writeErrorExtra(w, http.StatusConflict, "prompt_content_mismatch", "Card content does not match the command the agent is actually about to run. Check the terminal instead.", map[string]any{
					"detail":     "prompt_content_mismatch",
					"message_zh": "卡片内容与智能体实际要执行的命令不一致，请到终端查看",
				})
				return
			case "prompt_changed":
				reason = "prompt_changed"
				writeError(w, http.StatusConflict, "prompt_changed", "the prompt changed; look again before answering")
				return
			case "state_changed":
				reason = "state_changed"
				writeError(w, http.StatusConflict, "state_changed", "the selection state changed; choose again")
				return
			}
		}
		reason = "screen_changed"
		writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 20:
		reason = "menu_changed"
		writeError(w, http.StatusConflict, "menu_changed", "the approval menu changed; choose again")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 21:
		if refusalMeta != nil && refusalMeta.Reason == "screen_not_ready" {
			reason = "screen_not_ready"
			writeError(w, http.StatusConflict, "screen_not_ready", "the dialog on screen is not ready; look again before answering")
			return
		}
		reason = "menu_unreadable"
		writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
		return
	case errors.As(err, &exitErr) && exitErr.Status == exitOwnerUnread:
		reason = "no_screen"
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
	case errors.As(err, &exitErr) && exitErr.Status >= exitOwnerSubagent && exitErr.Status <= exitOwnerLast:
		if exitErr.Status == exitOwnerNone && what == "send" && !b.Fill && (isInitialNoSession(b.Session) || b.RequireInitialSession) &&
			(refusalMeta == nil || refusalMeta.KeysSent == 0) &&
			!try.lastNoInput && try.noInputN < len(sendInitialNoInputRetryDelays) &&
			sendCheckFailedSleep(ctx, sendInitialNoInputRetryDelays[try.noInputN]) {
			retryKind = pressRetryNoInput
			return
		}
		// (Claude Code's input box not the conversation's: nothing typed, or typed and no Enter.)
		reason, _, _ = writeOwnerRefusal(w, err)
		return
	case errors.As(err, &exitErr) && exitErr.Status == 12:
		reason = "agent_busy"
		writeError(w, http.StatusConflict, "agent_busy", "it is not idle: a command waits until it is")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 11:
		detail := ""
		if refusalMeta != nil && refusalMeta.Reason != "" {
			detail = refusalMeta.Reason
		}
		if detail != "" {
			reason = detail
		} else {
			reason = "cannot_verify"
		}
		if s.screenMatchV2On() && what == "reply" && (detail == "ambiguous_call_id" || detail == "missing_call_id" || detail == "instance_not_found") {
			writeApprovalTerminalOnly(w)
			return
		}
		if gate == "cfree" {
			writeError(w, http.StatusConflict, "cannot_verify", "whether Codex waits for an answer cannot be told (its title not read): send it in the terminal")
			return
		}
		if detail != "" {
			writeErrorExtra(w, http.StatusConflict, "cannot_verify", "cannot confirm this is still the same prompt; answer in the terminal", map[string]any{"detail": detail})
			return
		}
		writeError(w, http.StatusConflict, "cannot_verify", "the host cannot check the screen (no sha256sum): answer in the terminal")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 25:
		reason = "already_answered"
		writeError(w, http.StatusConflict, "already_answered", "this prompt was already answered")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 26:
		reason = "instance_changed"
		writeError(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering")
		return
	default:
		outcome = "unknown" // (typed in part, or all of it but Enter, or it is not known)
	}
	if answer != nil && outcome != "refused" {
		dedupState := ""
		if semExpected != nil && semInstanceID != "" {
			dedupState = semExpected.FullHash
		} else if front.agent == "codex" {
			if codexDedupState == "" {
				codexDedupState = codexDedupStateHash(initialReplyScreen, b.Keys, text)
			}
			dedupState = codexDedupState
		}
		answer.record(b.Digest, liveReplyDigest, s.dedupAgentSession(front.sid), semInstanceID, dedupState, time.Now())
		if front.agent == "codex" {
			if semInstanceID != "" {
				s.codexScreens.invalidateCall(codexPaneKey(sess.ID, b.Pane), semInstanceID)
			}
			s.codexScreens.invalidateKey(semScreenKey(sess.ID, b.Pane, b.Digest))
		}
	}
	switch {
	case outcome == "typed" && what == "mode":
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": screenMode(string(outBytes))})
	case outcome == "typed" && what == "panel":
		// (The screen the key left, in the same answer: a far-off host's round trip
		// again for it would be most of what a key takes, and the panel's turn is
		// held till this one ends anyway.)
		out := map[string]any{"ok": true}
		sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
		pcmd := convoColorScreenForSession(sess, b.Pane, socket)
		if front.agent == "agy" {
			pcmd = agyColorScreenForSession(sess, b.Pane, socket)
		}
		if r2, err := sshx.Exec(sctx, sess.Client(), pcmd, 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); err == nil {
			pOut := r2.Out
			if front.agent == "agy" {
				pOut, _ = s.unwrapAndNoteAgyScreen(sess, b.Pane, r2.Out)
			}
			text, _, _ := screenOf(pOut)
			look := lookDigest(pOut)
			if front.agent == "claude" {
				s.lookCountdowns.rememberNormalized(look, lookNormalized(pOut))
			}
			out["text"], out["digest"], out["look"] = text, panelDigest(pOut), look
		}
		scancel()
		writeJSON(w, http.StatusOK, out)
	case outcome == "typed":
		resp := map[string]any{"ok": true, "in_box": inBox}
		if codexQueued {
			resp["queued"] = true
		}
		if what == "command" && front != nil && front.agent == "agy" {
			if rawName, ok := strings.CutPrefix(text, "/rename "); ok {
				if sname := sanitizeClaudeSessionName(rawName); sname != "" {
					s.convos.setAgySessionName(sess, b.Pane, b.Session, sname)
					resp["session_name"] = sname
					if st := s.convos.peek(convoStateKey(sess, b.Pane)); st != nil {
						st.mu.Lock()
						if st.bind != nil && st.bind.Agent == "agy" {
							cp := *st.bind
							cp.SessionName = sname
							st.bind = &cp
						}
						st.mu.Unlock()
					}
				}
			} else if text == "/clear" || text == "/new" {
				s.convos.clearAgyPaneSessionName(sess, b.Pane)
				s.convoRelocNow(sess, b.Pane)
			}
		}
		if what == "send" && b.Pane != "" {
			tag := s.paneAlertTag(sess, b.Pane)
			s.waitAlerts.resetApprovalCount(tag)
			s.waitAlerts.resetDoneCount(tag)
		}
		if (what == "send" || what == "send_now") && b.Pane != "" {
			agSess := strings.TrimSpace(b.Session)
			if front != nil && strings.TrimSpace(front.sid) != "" {
				agSess = strings.TrimSpace(front.sid)
			}
			s.autoCompleteDeliveriesOnUserContinue(r.Context(), sess, b.Pane, agSess, false, sendStartedAtMs)
		}
		if what == "reply" && !b.Fill && semInstanceID != "" {
			if corraldLogCursor != nil {
				if semToolName == "" && corraldLogCursor.ToolName != "" {
					semToolName = corraldLogCursor.ToolName
				}
				if corraldLogCursor.InitialCell != "" {
					liveCodexCellID = corraldLogCursor.InitialCell
				}
				preSubmitCursor = logReceiptCursor{
					captured:    true,
					dev:         corraldLogCursor.Dev,
					inode:       corraldLogCursor.Inode,
					offset:      corraldLogCursor.Offset,
					atLineStart: corraldLogCursor.AtLineStart,
					prefixSeed:  corraldLogCursor.PrefixSeed,
					mockMode:    corraldLogCursor.Dev == "" && corraldLogCursor.Inode == "",
				}
			}
			if front.agent == "opencode" && preSubmitCursor.captured && preSubmitCursor.isOpenCodeSQLite && ocBeforeTimeUpdated > 0 {
				preSubmitCursor.ocTimeUpdated = ocBeforeTimeUpdated
			}
			allowConfirm := true
			if s.screenMatchV2On() {
				if v2SubmitRD.Ready {
					allowConfirm = convo.IsDialogFinalSubmitAction(front.agent, v2SubmitRD, b.Keys, text)
				} else if keysHasSpace(b.Keys) || (!keysHasEnter(b.Keys) && !convo.IsMenuDigitKeys(b.Keys) && text == "") {
					allowConfirm = false
				}
			}
			if allowConfirm {
				if choiceKey, isFreeTextAnswer, ok := isApprovalReceiptEligibleReply(front.agent, semToolName, b.Keys, text); ok {
					choiceLabel := ""
					intendedVerdict := ""
					receiptCmd := semCommand
					if isFreeTextAnswer {
						receiptCmd = ""
						intendedVerdict = store.ReceiptVerdictAnswered
					} else {
						preTarget := semChoiceLabel
						if preTarget == "" {
							preTarget = menuWant
						}
						screenForLabel := initialReplyScreen
						if screenForLabel == "" {
							screenForLabel = replyScreenText
						}
						choiceLabel = resolveWebChoiceLabelForReceipt(front.agent, screenForLabel, b.Keys, choiceKey, preTarget, b.Choice)
						intendedVerdict = inferIntendedReceiptVerdict(front.agent, semToolName, choiceKey, choiceLabel)
					}
					u := currentUser(r)
					var actorID int64
					actorUser := ""
					if u != nil {
						actorID = u.ID
						actorUser = u.Username
					}
					receiptLogPath := front.log
					if receiptLogPath == "" {
						receiptLogPath = semLogPath
					}
					s.startLogApprovalConfirm(logReceiptConfirmReq{
						sess:            sess,
						socket:          socket,
						pane:            b.Pane,
						agentKind:       front.agent,
						agentSession:    strings.TrimSpace(front.sid),
						logPath:         receiptLogPath,
						origInstID:      semInstanceID,
						toolName:        semToolName,
						command:         receiptCmd,
						choiceKey:       choiceKey,
						choiceLabel:     choiceLabel,
						intendedVerdict: intendedVerdict,
						initialCellID:   liveCodexCellID,
						cursor:          preSubmitCursor,
						expectedPID:     front.pid,
						expectedStart:   front.start,
						actorID:         actorID,
						actorUsername:   actorUser,
						isHerdr:         sess.CurrentPersistence() == store.PersistHerdr,
					})
				}
			}
		}
		writeJSON(w, http.StatusOK, resp)
	case reason == "corrald_unknown_result":
		writeCorraldUnknownResult(w)
	case reason == "ssh_channels_busy":
		writeSSHChannelsBusy(w)
	case reason == "busy":
		writeError(w, http.StatusTooManyRequests, "busy", "the host is still answering earlier requests")
	case outcome == "refused":
		writeError(w, http.StatusConflict, "refused", "the pane did not take the key")
	default:
		if signedOut() {
			return
		}
		writeError(w, http.StatusBadGateway, "unknown", "it is not known whether the key arrived")
	}
	return pressRetryNone
}

// GET /api/sessions/{id}/conversation/subagent?pane=&agent=<id>&gen=&rev=&older=
// → as /conversation (its entries, gen, rev, more, older), of a subagent
// the conversation's agent (Claude Code) sent off: its own log, beside the
// session's (<session>/subagents/agent-<id>.jsonl), read as the session's
// is, a part at a time. Only of the log the conversation reads now, by the
// id its calls gave: no other file, and not through a link.
func (s *Server) apiConversationSubagent(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	if q.Has("cli_parent") || q.Has("cli_chain") {
		writeError(w, http.StatusBadRequest, "bad_request", "nested cli subagents are not supported")
		return
	}
	pane, agent, cli := q.Get("pane"), q.Get("agent"), q.Get("cli")
	if (pane != "" && !validSessionPane(sess.CurrentPersistence(), pane)) || (!convo.SubagentID(agent) && !convo.CodexAgentID(agent)) {
		writeError(w, http.StatusBadRequest, "bad_request", "bad pane or subagent")
		return
	}
	gen, _ := strconv.ParseInt(q.Get("gen"), 10, 64)
	rev, _ := strconv.Atoi(q.Get("rev"))
	older := q.Get("older") == "1"
	w.Header().Set("Cache-Control", "no-store")
	key := convoStateKey(sess, pane)
	if sess.CurrentPersistence() == "tmux" {
		checkPane := pane
		if checkPane == "" {
			if st := s.convos.peek(key); st != nil {
				st.mu.Lock()
				if st.bind != nil {
					checkPane = st.bind.Pane
				}
				st.mu.Unlock()
			}
		}
		if checkPane != "" {
			if err := s.verifyTmuxPaneAccess(r.Context(), sess, checkPane); err != nil {
				if errors.Is(err, errPaneForbidden) {
					writeError(w, http.StatusForbidden, "pane_not_in_session", "pane does not belong to this tmux session")
					return
				}
				if errors.Is(err, errPaneMissing) {
					writeError(w, http.StatusConflict, "not_located", "the conversation is not read yet")
					return
				}
				if errors.Is(err, sshx.ErrBusy) {
					writeSSHChannelsBusy(w)
					return
				}
				writeError(w, http.StatusBadGateway, "host_error", "the host did not answer")
				return
			}
		}
	}
	// A recognized agent CLI running inside a background command (agy, claude,
	// codex): its log path comes strictly from the host process scan (cmdProber),
	// never from client input, and is read in read-only mode with its own parser.
	// Only the first-level background CLI session itself is served; nested
	// subagents spawned inside it are not opened through this endpoint.
	if cli != "" {
		if (cli != "agy" && cli != "claude" && cli != "codex") || !convoUUID.MatchString(agent) {
			writeError(w, http.StatusBadRequest, "bad_request", "bad cli subagent")
			return
		}
		sid := strings.ToLower(agent)
		stKey := sess.ID + "\x00cli\x00" + cli + "\x00" + sid
		var file string
		var p *cmdProber
		switch sess.CurrentPersistence() {
		case "herdr":
			p = s.herdrSocks.cmdsOf(sess.ID)
		case "tmux":
			p = s.tmuxCmdsOf(sess)
		}
		if p != nil {
			file, _ = p.cliLog(cli, sid)
		}
		if file == "" {
			if st := s.subConvos.peek(stKey); st != nil {
				st.mu.Lock()
				cand := st.log
				st.mu.Unlock()
				if bgCLILogValid(cli, cand, sid) {
					file = cand
				}
			}
		}
		if file == "" || !bgCLILogValid(cli, file, sid) {
			writeError(w, http.StatusNotFound, "not_found", "not a background agent's log")
			return
		}
		err := s.withSFTP(r.Context(), sess, convoReadLimit, func(c *sftplite.Client) error {
			return checkBgCLILog(c, cli, file, sid)
		})
		if errors.Is(err, errSubagentFile) {
			writeError(w, http.StatusForbidden, "not_allowed", "not a subagent's log")
			return
		}
		if err != nil {
			writeFileError(w, err)
			return
		}
		s.subagentAnswer(w, r, sess, stKey, cli, file, sid, gen, rev, older, false)
		return
	}
	// (The conversation's own reading, as it stands: whose log it is.)
	main := s.convos.peek(key)
	if main == nil || main.relocAfter.Load() != 0 {
		writeError(w, http.StatusConflict, "not_located", "the conversation is not read yet")
		return
	}
	main.mu.Lock()
	root, agentKind, reason, mainSID := main.log, main.agent, main.reason, main.sid
	main.mu.Unlock()
	if root == "" || reason != "" || (agentKind != "claude" && agentKind != "codex" && agentKind != "agy") || main.sub || !strings.HasSuffix(root, ".jsonl") {
		writeError(w, http.StatusConflict, "not_located", "the conversation is not read yet")
		return
	}
	s.serveSubagentFromRoot(w, r, sess, key, agentKind, root, mainSID, agent, gen, rev, older)
}

// serveSubagentFromRoot resolves and serves a native subagent's log relative to
// its verified parent session log root (used for both normal pane sessions and
// nested subagents spawned inside a background CLI session).
func (s *Server) serveSubagentFromRoot(w http.ResponseWriter, r *http.Request, sess *term.Session, key, agentKind, root, mainSID, agent string, gen int64, rev int, older bool) {
	// An Antigravity CLI subagent: <base>/brain/<sub-uuid>/.system_generated/logs/transcript_full.jsonl.
	if agentKind == "agy" {
		if !sessionUUID.MatchString(agent) {
			writeError(w, http.StatusBadRequest, "bad_request", "bad pane or subagent")
			return
		}
		bi := strings.LastIndex(root, "/brain/")
		if bi < 0 {
			writeError(w, http.StatusForbidden, "not_allowed", "not a subagent's log")
			return
		}
		brain := root[:bi] + "/brain"
		subDir := brain + "/" + agent
		sysDir := subDir + "/.system_generated"
		logsDir := sysDir + "/logs"
		file := logsDir + "/transcript_full.jsonl"
		err := s.withSFTPPriority(r.Context(), sess, older, convoReadLimit, func(c *sftplite.Client) error {
			for _, p := range []string{brain, subDir, sysDir, logsDir, file} {
				fi, err := c.Lstat(p)
				if err != nil {
					return err
				}
				if fi.Mode()&fs.ModeSymlink != 0 || (p == file && !fi.Mode().IsRegular()) || (p != file && !fi.IsDir()) {
					return errSubagentFile
				}
			}
			return nil
		})
		if errors.Is(err, errSubagentFile) {
			writeError(w, http.StatusForbidden, "not_allowed", "not a subagent's log")
			return
		}
		if err != nil {
			writeFileError(w, err)
			return
		}
		s.subagentAnswer(w, r, sess, key+"\x00"+root+"\x00"+agent, "agy", file, agent, gen, rev, older, false)
		return
	}
	// A Codex's subagent: its own log, beside the session's (codexSubagentLog).
	if agentKind == "codex" {
		if !convo.CodexAgentID(agent) {
			writeError(w, http.StatusBadRequest, "bad_request", "bad pane or subagent")
			return
		}
		// (Found once, it is read on from there: not looked for at each read.)
		stKey := key + "\x00" + root + "\x00" + agent
		var file string
		if st := s.subConvos.peek(stKey); st != nil {
			st.mu.Lock()
			file = st.log
			st.mu.Unlock()
		}
		var err error
		if file != "" {
			// (Found before: still a plain file, in plain folders — not one
			// put in its place as a link since, review500.)
			err = s.withSFTPPriority(r.Context(), sess, older, convoReadLimit, func(c *sftplite.Client) error {
				return codexSubagentStill(c, root, file)
			})
		}
		if file == "" {
			err = s.withSFTPPriority(r.Context(), sess, older, convoReadLimit, func(c *sftplite.Client) error {
				var err error
				file, err = codexSubagentLog(c, root, mainSID, agent, time.Now())
				return err
			})
		}
		if errors.Is(err, errSubagentFile) {
			writeError(w, http.StatusForbidden, "not_allowed", "not a subagent's log")
			return
		}
		if errors.Is(err, errSubagentUnsure) {
			writeError(w, http.StatusServiceUnavailable, "too_many_logs", err.Error())
			return
		}
		if err != nil {
			writeFileError(w, err)
			return
		}
		s.subagentAnswer(w, r, sess, stKey, "codex", file, agent, gen, rev, older, false)
		return
	}
	if !convo.SubagentID(agent) {
		writeError(w, http.StatusBadRequest, "bad_request", "bad pane or subagent")
		return
	}
	home := strings.TrimSuffix(root, ".jsonl") // (the session's own folder, beside its log)
	dir := home + "/subagents"
	file := dir + "/agent-" + agent + ".jsonl"
	// Build candidate session folders: the current session first, then any
	// earlier same-process session aliases (from /branch or /clear) in the
	// same project directory so subagents started before a branch/clear stay
	// readable.
	homes := []string{home}
	if _, paneID, hasPane := strings.Cut(key, "\x00"); hasPane && paneID != "" && !strings.ContainsRune(paneID, '\x00') && sess != nil && sess.CurrentPersistence() == "herdr" {
		hp, _ := s.herdrSocks.paneOf(sess.ID, paneID)
		if hp.ID == "" {
			hp = herdr.Pane{ID: paneID, Agent: "claude"}
		}
		info := s.paneClaudeSession(sess, hp)
		if info.TermMismatch || (info.HasLocated && !info.has(mainSID)) || (!info.HasLocated && info.Current != "" && !info.has(mainSID)) {
			writeError(w, http.StatusConflict, "session_changed", "the Claude Code session in this pane changed")
			return
		}
		if info.HasLocated && info.has(mainSID) {
			projDir := path.Dir(root)
			for _, alias := range info.all() {
				if !isValidLocatedSID(alias) || strings.EqualFold(alias, mainSID) {
					continue
				}
				cand := projDir + "/" + strings.ToLower(alias)
				if !slices.Contains(homes, cand) {
					homes = append(homes, cand)
				}
			}
		}
	}
	// (The session's folder, its subagents' and the log: none a link (to
	// another session's, or out of them), the log a plain file (not a pipe
	// a read would wait on). Looked at, then opened: between the two, only
	// the account itself could change them, which can read all it reaches
	// in its terminal anyway; this keeps a log from being taken for
	// another, not a boundary.)
	chosenFile := file
	chosenRoot := root
	err := s.withSFTPPriority(r.Context(), sess, older, convoReadLimit, func(c *sftplite.Client) error {
		var firstErr error
		for i, h := range homes {
			d := h + "/subagents"
			f := d + "/agent-" + agent + ".jsonl"
			var checkErr error
			for _, p := range []string{h, d, f} {
				fi, err := c.Lstat(p)
				if err != nil {
					checkErr = err
					break
				}
				if fi.Mode()&fs.ModeSymlink != 0 || (p == f && !fi.Mode().IsRegular()) || (p != f && !fi.IsDir()) {
					checkErr = errSubagentFile
					break
				}
			}
			if checkErr == nil {
				chosenFile = f
				chosenRoot = h + ".jsonl"
				return nil
			}
			if i == 0 {
				firstErr = checkErr
			}
			if !errors.Is(checkErr, fs.ErrNotExist) {
				return checkErr
			}
		}
		return firstErr
	})
	if errors.Is(err, errSubagentFile) {
		writeError(w, http.StatusForbidden, "not_allowed", "not a subagent's log")
		return
	}
	if err != nil {
		writeFileError(w, err)
		return
	}
	s.subagentAnswer(w, r, sess, key+"\x00"+chosenRoot+"\x00"+agent, "claude", chosenFile, agent, gen, rev, older, true)
}

// checkBgCLILog verifies that a background CLI subagent's session log and its
// immediate expected directories are non-symlink directories / regular file.
func checkBgCLILog(c *sftplite.Client, cli, file, sid string) error {
	if !bgCLILogValid(cli, file, sid) {
		return errSubagentFile
	}
	var checks []string
	switch cli {
	case "agy":
		bi := strings.LastIndex(file, "/brain/")
		if bi < 0 {
			return errSubagentFile
		}
		brain := file[:bi] + "/brain"
		subDir := brain + "/" + sid
		sysDir := subDir + "/.system_generated"
		logsDir := sysDir + "/logs"
		checks = []string{brain, subDir, sysDir, logsDir, file}
	case "claude":
		projDir := path.Dir(file)
		projectsDir := path.Dir(projDir)
		checks = []string{projectsDir, projDir, file}
	case "codex":
		dayDir := path.Dir(file)
		monthDir := path.Dir(dayDir)
		yearDir := path.Dir(monthDir)
		checks = []string{yearDir, monthDir, dayDir, file}
	default:
		return errSubagentFile
	}
	for _, p := range checks {
		fi, err := c.Lstat(p)
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 || (p == file && !fi.Mode().IsRegular()) || (p != file && !fi.IsDir()) {
			return errSubagentFile
		}
	}
	return nil
}

// subagentAnswer reads a subagent's log (file, of kind's: claude, codex, agy)
// as the conversation's is read, a part at a time, and answers with it.
func (s *Server) subagentAnswer(w http.ResponseWriter, r *http.Request, sess *term.Session, stKey, kind, file, agent string, gen int64, rev int, older, sidechain bool) {
	st := s.subConvos.get(stKey)
	defer st.done()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.log != file || st.sidechain != sidechain {
		st.sub, st.sidechain, st.agent, st.log, st.sid = true, sidechain, kind, file, agent
		st.gen = convoGens.Add(1)
		st.parser = st.newParser()
		st.offset, st.size, st.mtime, st.older, st.skipping, st.from = 0, -1, time.Time{}, false, false, 0
		st.olderLog, st.olderChecked, st.hops, st.olderSeen, st.chainStart = "", false, 0, nil, false
		st.long, st.strip = nil, b64Strip{}
	}
	more, err := s.readConvoWith(sess, st, older)
	if err == nil && older && gen == st.gen {
		err = s.readOlder(sess, st)
	}
	if err != nil {
		writeFileError(w, err)
		return
	}
	ans := convoAnswer{Available: true, Gen: st.gen, Rev: st.parser.Rev(), Older: st.older, More: more}
	ans.OlderCut = st.older && (st.parser.Trimmed() || st.from < 0)
	if st.agent == "pi" && st.parser.Trimmed() {
		ans.Older, ans.OlderCut = true, true
	}
	if gen != st.gen {
		ans.Reset = true
		rev = 0
	}
	ans.Entries = st.parser.Since(rev)
	ans.Tasks = st.parser.Tasks()
	ans.Running = st.parser.Running() // (what it set going in turn)
	if m := st.meta(); m != (convo.Meta{}) {
		ans.Meta = &m
		if st.agent == "codex" && m.Quota != nil {
			s.recordCodexQuotaSnapshot(sess, m.Quota)
		}
	}
	ans.Peers = s.resolveConvoPeers(sess, st)
	s.attachConversationPermission(sess, strings.TrimSpace(r.URL.Query().Get("pane")), st, &ans)
	writeJSONCompressed(w, r, http.StatusOK, ans)
}

// codexSubagentLog finds a Codex subagent's log: rollout-<time>-<id>.jsonl
// in a day's folder of its session's (root's) sessions folder — that of
// the day it was sent off, which may be any from root's (a session run on,
// or resumed, for days) to today's: looked for from the newest back, at
// most maxSubagentDays (and the day after now: the host's day may run
// ahead of ours). Only one that says it is a subagent of that session (its
// first line: "thread_source": "subagent", "parent_thread_id": sid); no
// folder on the way down from the sessions folder a link, the log a plain
// file. A folder with more in it than is listed, it not found: errSubagentUnsure.
func codexSubagentLog(c *sftplite.Client, root, sid, agent string, now time.Time) (string, error) {
	parts := strings.Split(path.Dir(root), "/")
	if len(parts) < 4 {
		return "", errSubagentFile
	}
	sessions := strings.Join(parts[:len(parts)-3], "/")
	first, err := time.Parse("2006/01/02", strings.Join(parts[len(parts)-3:], "/"))
	if err != nil {
		return "", errSubagentFile
	}
	// (Each folder on the way down, a plain one: what is not there, not.)
	seen := map[string]bool{}
	folder := func(p string) (bool, error) {
		if ok, done := seen[p]; done {
			return ok, nil
		}
		fi, err := c.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			seen[p] = false
			return false, nil
		case err != nil:
			return false, err
		case fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir():
			return false, errSubagentFile
		}
		seen[p] = true
		return true, nil
	}
	suffix := "-" + agent + ".jsonl"
	unsure := false
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	for d, n := today.AddDate(0, 0, 1), 0; !d.Before(first) && n < maxSubagentDays; d, n = d.AddDate(0, 0, -1), n+1 {
		dir, there := sessions, true
		for _, part := range []string{d.Format("2006"), d.Format("01"), d.Format("02")} {
			dir += "/" + part
			ok, err := folder(dir)
			if err != nil {
				return "", err
			}
			if !ok {
				there = false
				break
			}
		}
		if !there {
			continue
		}
		list, cut, err := c.ReadDirLimit(dir, 4096)
		if err != nil {
			return "", err
		}
		for _, e := range list {
			if !strings.HasPrefix(e.Name(), "rollout-") || !strings.HasSuffix(e.Name(), suffix) {
				continue
			}
			file := dir + "/" + e.Name()
			if lf, err := c.Lstat(file); err != nil || lf.Mode()&fs.ModeSymlink != 0 || !lf.Mode().IsRegular() {
				return "", errSubagentFile
			}
			head, err := c.ReadRange(file, 0, maxSubagentHead)
			if err != nil {
				return "", err
			}
			if !codexSubagentOf(head, sid) {
				return "", errSubagentFile
			}
			return file, nil
		}
		unsure = unsure || cut
	}
	if unsure {
		return "", errSubagentUnsure
	}
	return "", errSubagentFile
}

// codexSubagentStill: a subagent's log found before is still a plain file,
// and the day's, month's and year's folders it is in (under root's
// sessions folder) still plain folders: none of them a link put there since.
func codexSubagentStill(c *sftplite.Client, root, file string) error {
	parts := strings.Split(path.Dir(root), "/")
	if len(parts) < 4 {
		return errSubagentFile
	}
	sessions := strings.Join(parts[:len(parts)-3], "/")
	rest, ok := strings.CutPrefix(file, sessions+"/")
	if !ok || strings.Count(rest, "/") != 3 {
		return errSubagentFile
	}
	at := sessions
	for i, part := range strings.Split(rest, "/") {
		at += "/" + part
		fi, err := c.Lstat(at)
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 || (i < 3 && !fi.IsDir()) || (i == 3 && !fi.Mode().IsRegular()) {
			return errSubagentFile
		}
	}
	return nil
}

// maxSubagentDays: how many days' folders a subagent's log is looked for
// in; maxSubagentHead: how much of its head is read for its first line (its
// instructions in it: tens of kilobytes).
const (
	maxSubagentDays = 31
	maxSubagentHead = 512 << 10
)

// codexSubagentOf: a Codex log's first line, whole in head, says it is a
// subagent of the session sid (read as JSON is: keys in any order; of one
// given twice, its last, null or {} too — review500; each a string; a
// line cut off, or not JSON, says nothing).
func codexSubagentOf(head []byte, sid string) bool {
	line, _, whole := bytes.Cut(head, []byte("\n"))
	if !whole || sid == "" {
		return false
	}
	str := func(raw json.RawMessage) string {
		var v string
		if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &v) != nil {
			return ""
		}
		return v
	}
	var row, payload map[string]json.RawMessage
	if json.Unmarshal(line, &row) != nil || str(row["type"]) != "session_meta" {
		return false
	}
	if p := row["payload"]; len(p) == 0 || p[0] != '{' || json.Unmarshal(p, &payload) != nil {
		return false
	}
	return str(payload["thread_source"]) == "subagent" && str(payload["parent_thread_id"]) == sid
}

var errSubagentUnsure = errors.New("too many logs in its folder to find it")

var errSubagentFile = errors.New("not a subagent's log")

// convoEndpointSh defines claude_ep and codex_ep (of locating's script):
// where an agent's requests go and how it signs in, read on the host so
// that only the host of the address is sent — what signs in, and a key an
// address may carry in its path or query, stay there.
const convoEndpointSh = `# The host of a URL ($1): bl. Its scheme, any credentials, its path and its
# query dropped — a key an address carries in them must not leave the host.
host_of() {
  bl=$(printf '%s' "$1" | sed -n 's#^[A-Za-z][A-Za-z0-9+.-]*://##p' | sed -e 's#[/?#].*##' -e 's#^[^@]*@##' | head -c 120)
  case $bl in *[!A-Za-z0-9.:_-]*) bl=;; esac
}
# The value of name $2 in the "env" object of the settings file $1: pv.
# (A settings file's env entry is a string, so the object's first "}" ends
# it. Read as text: no JSON reader is to be had in a host's shell.)
setting_env() {
  pv=$(tr '\n' ' ' <"$1" 2>/dev/null | head -c 65536 | sed -n 's/.*"env"[ ]*:[ ]*{\([^}]*\)}.*/\1/p' |
    sed -n "s/.*\"$2\"[ ]*:[ ]*\"\([^\"]*\)\".*/\1/p" | head -c 400)
}
# (A process's environment, here and in codex_ep, is read a variable a line:
# its NULs made line breaks, its own line breaks made \001 — a value with a
# line break in it cannot pass for another variable.)
# Where a Claude Code's requests go and how it signs in: ep (the host, none
# where it is Anthropic's own), auth (login, key, token, bedrock, vertex).
#
# Both the environment it started with and the settings it reads can say;
# the settings win (both set, the settings' address got the request: seen on
# 2.1.318), and the environment is only what it was given at exec, so the
# settings are read too. Their order is Claude Code's own, most particular
# first; the project's are taken as those where it runs ($2), which is where
# it was started in all but the odd case.
claude_ep() { # pid cwd
  aev=$(tr '\0\n' '\n\001' <"/proc/$1/environ" 2>/dev/null |
    grep -E '^(ANTHROPIC_BASE_URL|ANTHROPIC_AUTH_TOKEN|ANTHROPIC_API_KEY|CLAUDE_CODE_USE_BEDROCK|CLAUDE_CODE_USE_VERTEX|CLAUDE_CONFIG_DIR|CLAUDE_AUTOCOMPACT_PCT_OVERRIDE)=' | head -c 4096)
  bu= au= ac=
  cfgd=$(printf '%s\n' "$aev" | sed -n 's/^CLAUDE_CONFIG_DIR=//p' | head -1)
  _clsoh=$(printf '\001')
  case $cfgd in ''|*"$_clsoh"*) cfgd=;; /*) ;; *) case $2 in /*) cfgd="$2/$cfgd";; *) cfgd=;; esac;; esac
  [ -n "$cfgd" ] || cfgd=$HOME/.claude
  for sf in /etc/claude-code/managed-settings.json "$2/.claude/settings.local.json" "$2/.claude/settings.json" "$cfgd/settings.local.json" "$cfgd/settings.json"; do
    [ -r "$sf" ] || continue
    if [ -z "$bu" ]; then setting_env "$sf" ANTHROPIC_BASE_URL; bu=$pv; fi
    if [ -z "$au" ]; then
      setting_env "$sf" ANTHROPIC_AUTH_TOKEN; [ -n "$pv" ] && au=token
      if [ -z "$au" ]; then setting_env "$sf" ANTHROPIC_API_KEY; [ -n "$pv" ] && au=key; fi
    fi
  done
  [ -n "$bu" ] || bu=$(printf '%s\n' "$aev" | sed -n 's/^ANTHROPIC_BASE_URL=//p' | head -1)
  if [ -z "$au" ]; then
    if [ -n "$(printf '%s\n' "$aev" | sed -n 's/^ANTHROPIC_AUTH_TOKEN=//p' | head -1)" ]; then au=token
    elif [ -n "$(printf '%s\n' "$aev" | sed -n 's/^ANTHROPIC_API_KEY=//p' | head -1)" ]; then au=key
    fi
  fi
  # (Amazon's or Google's, which have no address of their own to show.)
  case $(printf '%s\n' "$aev" | sed -n 's/^CLAUDE_CODE_USE_BEDROCK=//p' | head -1) in ''|0|false) ;; *) au=bedrock; bu=;; esac
  case $(printf '%s\n' "$aev" | sed -n 's/^CLAUDE_CODE_USE_VERTEX=//p' | head -1) in ''|0|false) ;; *) au=vertex; bu=;; esac
  [ -n "$au" ] || au=login
  ep=; auth=$au
  [ -n "$bu" ] && { host_of "$bu"; ep=$bl; }
  acp=$(printf '%s\n' "$aev" | sed -n 's/^CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=//p' | head -1)
  if command -v python3 >/dev/null 2>&1; then
    ac=$(python3 -I -c '
import json, re, sys
env_pct = sys.argv[1]
out = {}
g = 0
pct = 0
for p in sys.argv[2:]:
    try:
        with open(p, "r", encoding="utf-8") as f:
            d = json.load(f)
    except Exception:
        continue
    if not isinstance(d, dict):
        continue
    ms = d.get("modelSettings")
    if isinstance(ms, dict):
        for k, v in ms.items():
            if not isinstance(k, str) or not isinstance(v, dict):
                continue
            w = v.get("autoCompactWindow")
            if isinstance(w, (int, float)) and int(w) > 0:
                lk = re.sub(r"[^A-Za-z0-9._:-]", "", k.lower())[:64]
                if lk and lk not in out:
                    out[lk] = int(w)
    gw = d.get("autoCompactWindow")
    if g == 0 and isinstance(gw, (int, float)) and int(gw) > 0:
        g = int(gw)
    ev = d.get("env")
    if pct == 0 and isinstance(ev, dict):
        ep = ev.get("CLAUDE_AUTOCOMPACT_PCT_OVERRIDE")
        try:
            n = int(str(ep).strip())
            if 1 <= n <= 100:
                pct = n
        except Exception:
            pass
if pct == 0 and env_pct:
    try:
        n = int(env_pct.strip())
        if 1 <= n <= 100:
            pct = n
    except Exception:
        pass
parts = [f"{k}={v}" for k, v in out.items()]
if g > 0:
    parts.append(f"global={g}")
if pct > 0:
    parts.append(f"pct={pct}")
print(",".join(parts)[:512], end="")
' "$acp" /etc/claude-code/managed-settings.json "$2/.claude/settings.local.json" "$2/.claude/settings.json" "$cfgd/settings.local.json" "$cfgd/settings.json" 2>/dev/null)
  elif [ -n "$acp" ]; then
    case $acp in *[!0-9]*) ;; *) ac="pct=$acp";; esac
  fi
}
# The value of key $3 in section $2 (top-level: "") of the TOML file $1: pv.
toml_of() {
  pv=$(awk -v s="$2" -v k="$3" '
    /^[ \t]*\[/ { sec = $0; sub(/^[ \t]*\[/, "", sec); sub(/\][ \t]*$/, "", sec); next }
    { line = $0; sub(/^[ \t]+/, "", line); sub(/[ \t]+$/, "", line)
      if ((sec "") != (s "")) next
      if (line !~ "^" k "[ \t]*=") next
      sub(/^[^=]*=[ \t]*/, "", line); gsub(/^"|"$/, "", line); print line; exit }' "$1" 2>/dev/null | head -c 200)
}
# Where a Codex's requests go: ep. Its provider is the one its command line
# gives (-c model_provider=…, or the profile named there), else the one its
# config names (its profile's, else its own); that provider's base_url is
# the address. None of them: OpenAI's own, which nothing is shown of.
codex_ep() { # pid
  aev=$(tr '\0\n' '\n\001' <"/proc/$1/environ" 2>/dev/null | grep -E '^(CODEX_HOME|OPENAI_BASE_URL)=' | head -c 2048)
  cfgd=$(printf '%s\n' "$aev" | sed -n 's/^CODEX_HOME=//p' | head -1)
  [ -n "$cfgd" ] || cfgd=$HOME/.codex
  sf=$cfgd/config.toml
  # (Its command line: the last of either wins, as Codex takes them.)
  bu=$(tr '\0' '\001' <"/proc/$1/cmdline" 2>/dev/null | awk 'BEGIN { RS = "\001" }
    want == "c" { if ($0 ~ /^model_provider[ \t]*=/) { sub(/^[^=]*=[ \t]*/, "", $0); gsub(/^"|"$/, "", $0); p = "p=" $0 } want = ""; next }
    want == "p" { p = "f=" $0; want = ""; next }
    /^(-c|--config)$/ { want = "c"; next }
    /^(--profile|-p)$/ { want = "p"; next }
    /^--config=/ { if ($0 ~ /^--config=model_provider[ \t]*=/) { sub(/^[^=]*=[^=]*=[ \t]*/, "", $0); gsub(/^"|"$/, "", $0); p = "p=" $0 }; next }
    /^--profile=/ { sub(/^--profile=/, "", $0); p = "f=" $0; next }
    END { print p }')
  au=; case $bu in p=*) au=${bu#p=};; f=*) toml_of "$sf" "profiles.${bu#f=}" model_provider; au=$pv;; esac
  if [ -z "$au" ]; then
    toml_of "$sf" '' profile
    [ -n "$pv" ] && { toml_of "$sf" "profiles.$pv" model_provider; au=$pv; }
  fi
  [ -n "$au" ] || { toml_of "$sf" '' model_provider; au=$pv; }
  ep=; auth=
  case $au in ''|openai|oss) bu=$(printf '%s\n' "$aev" | sed -n 's/^OPENAI_BASE_URL=//p' | head -1);;
  *) toml_of "$sf" "model_providers.$au" base_url; bu=$pv;; esac
  [ -n "$bu" ] && { host_of "$bu"; ep=$bl; }
}`

// codexFdsSh defines codex_fds (of locating's script and the gated
// command's, the same words): $1 a Codex process's /proc dir. It sets
// cxlog, its own conversation's log written last (a subagent's not: its
// head says "thread_source": "subagent"); cxany, a rollout open anywhere;
// cxpend, the session of a conversation whose writer lock it holds
// (~/.codex/thread-writer-locks/<id>.lock), held over two seconds, with no
// log of it open — one just started, or begun anew (/new), its log begun
// with its first message, the lock's id the log's (of several, the one
// taken last; one taken no later than the lock of the conversation whose
// log it writes is a conversation left, not counted); cxnew, such a lock
// held less long (a subagent's a moment, its log opened with it; or one
// begun anew: not told yet), or two taken in the same second.
// (Codex 0.164, as a real one was seen to: plans/5d3b-codex-new-compact.md.)
const codexFdsSh = `# Where a Codex keeps its sessions, logs and locks: its own CODEX_HOME
# (of the process under /proc, $1), else ~/.codex. (cxhome)
codex_home() {
  # (Its environment by its own separators: a value with a newline in it is
  # not taken for another variable, nor cut.)
  # (By NUL where grep and head take it — GNU's; else by \001, which no
  # environment of this sort holds.)
  if cxhome=$(grep -az '^CODEX_HOME=' "$1/environ" 2>/dev/null | head -z -n 1 2>/dev/null | tr -d '\0') && [ -n "$cxhome" ]; then
    cxhome=${cxhome#CODEX_HOME=}
  else
    cxhome=$(tr '\0' '\001' <"$1/environ" 2>/dev/null | awk 'BEGIN { RS = "\001" } /^CODEX_HOME=/ { sub(/^CODEX_HOME=/, ""); printf "%s", $0; exit }')
  fi
  [ -n "$cxhome" ] || cxhome=$HOME/.codex
  cxhome=${cxhome%/}
}
# The durable session ID, not the writer segment appended after rewind.
codex_subagent() {
  head -c 4096 "$1" 2>/dev/null | grep -Eq '"thread_source": *"(subagent|guardian_review)"|"source": *\{ *"subagent"[ ]*:'
}
codex_log_sid() {
  cxid=
  _cxname=${1##*/}
  case $_cxname in rollout-*.jsonl) ;; *) return;; esac
  _cxname=${_cxname%.jsonl}
  _cxuuid='[0-9a-fA-F]\{8\}-[0-9a-fA-F]\{4\}-[0-9a-fA-F]\{4\}-[0-9a-fA-F]\{4\}-[0-9a-fA-F]\{12\}'
  _cxids=$(printf '%s' "$_cxname" | grep -o "$_cxuuid\(_$_cxuuid\)\{0,1\}$") || return
  _cxprefix=${_cxname%"$_cxids"}
  case $_cxprefix in *[_/]*) return;; rollout-?*-) ;; *) return;; esac
  cxid=${_cxids%%_*}
}
# fd_links: of a process ($1 its /proc folder), where those of its open
# files go that may be a Codex's log or lock, one a line (none with a line
# break in it: such a name is no log of Codex's, and would read as two). In
# one pass of find — not a process started for each file it holds, a second
# or more a scan on a host of many Codexes; a find without -lname or
# -printf (BusyBox's, say), each file as before.
fd_links() {
  [ -n "$_fdnl" ] || { _fdnl=$(printf '\nx'); _fdnl=${_fdnl%x}; }
  if [ -z "$_fdfind" ]; then
    if find /proc/self/fd/ -mindepth 1 -maxdepth 1 -lname '/*' -printf '' >/dev/null 2>&1; then _fdfind=1; else _fdfind=0; fi
  fi
  if [ "$_fdfind" = 1 ]; then
    find "$1/fd/" -mindepth 1 -maxdepth 1 \( -lname '*/rollout-*.jsonl' -o -lname '*/thread-writer-locks/*.lock' \) ! -lname "*$_fdnl*" -printf '%l\n' 2>/dev/null
    return 0
  fi
  for _ff in "$1"/fd/*; do
    _ll=$(readlink "$_ff" 2>/dev/null) || continue
    case $_ll in *"$_fdnl"*) ;; */rollout-*.jsonl|*/thread-writer-locks/*.lock) printf '%s\n' "$_ll";; esac
  done
}
codex_fds() {
  cxlog= cxany= cxpend= cxnew= _locks= _logs=
  codex_home "$1"; _cxh=$cxhome
  _nl=$(printf '\nx'); _nl=${_nl%x}
  _now=$(date +%s)
  _links=$(fd_links "$1")
  while IFS= read -r _l; do
    [ -n "$_l" ] || continue
    case $_l in *"$_nl"*) continue;; */rollout-*.jsonl) cxany=1;; esac
    case $_l in
    "$_cxh"/sessions/*/rollout-*.jsonl)
      _logs="$_logs ${_l%.jsonl} "
      codex_subagent "$_l" && continue
      { [ -z "$cxlog" ] || [ "$_l" -nt "$cxlog" ]; } && cxlog=$_l ;;
    "$_cxh"/thread-writer-locks/*.lock)
      _i=${_l##*/}; _i=${_i%.lock}
      case $_i in *[!0-9a-fA-F-]*) ;; ????????-????-????-????-????????????)
        _t=$(stat -c %Y "$_l" 2>/dev/null) && _locks="$_locks $_i:$_t" ;; esac ;;
    esac
  done <<CORRAL_FD_LINKS
$_links
CORRAL_FD_LINKS
  # (Locks are told apart by when each was taken, never by when a log was
  # last written: its log is written on and on. The lock of the conversation
  # whose log it writes is the mark (the id its log's name ends in, as
  # locating reads it; a fork's, <id>_<part>, its part): one without a log
  # taken before that is a
  # conversation left (begun anew from it before its first message); of the
  # others, the one taken last. Held over two seconds — three, counted in
  # whole seconds: a subagent's, begun with its log, has that open by then;
  # one younger is cxnew. Where which it is at cannot be told — two taken in
  # the same second, one taken in the mark's second, or no mark found for
  # the log it writes — cxnew too: sending waits rather than guess.)
  _ref=
  for _p in $_locks; do
    case "${cxlog%.jsonl}" in *[-_]"${_p%%:*}") _ref=${_p##*:} ;; esac
  done
  _pend= _pt= _tie=
  for _p in $_locks; do
    _i=${_p%%:*}; _t=${_p##*:}
    case "$_logs" in *[-_]"$_i "*) continue ;; esac
    if [ -n "$cxlog" ]; then
      [ -n "$_ref" ] || { _tie=1; continue; }
      [ "$_t" -lt "$_ref" ] && continue
      [ "$_t" -eq "$_ref" ] && { _tie=1; continue; }
    fi
    if [ $((_now - _t)) -lt 3 ]; then cxnew=1; continue; fi
    if [ -z "$_pt" ] || [ "$_t" -gt "$_pt" ]; then _pend=$_i _pt=$_t _tie=
    elif [ "$_t" -eq "$_pt" ]; then _tie=1; fi
  done
  if [ -n "$_tie" ]; then cxnew=1; else cxpend=$_pend; fi
}`

// convoRelocNow: a press found the pane running another process than its
// conversation shows (agent_changed): what it runs is looked for again
// before that conversation's next answer, not in its own time (up to
// convoLocateTTL) — the page shows the agent there now at once. (Its state
// only marked, if there is one: its lock is not waited for here.)
func markConvoRelocAt(st *convoState, now int64) {
	if st == nil {
		return
	}
	// (Only ever later: two refusals at once, the earlier stored last,
	// would let a scan begun before the later one pass for it — review500.)
	for {
		was := st.relocAfter.Load()
		if was >= now || st.relocAfter.CompareAndSwap(was, now) {
			break
		}
	}
}

func (st *convoState) isNoLogNonBlocking() bool {
	if st == nil {
		return false
	}
	if st.noLog.Load() {
		return true
	}
	if st.mu.TryLock() {
		noLog := st.reason == convoNoLog || st.log == ""
		st.mu.Unlock()
		return noLog
	}
	return false
}

// convoRelocIfNoLog marks a pane's convoState for immediate relocation on the
// next conversation read when the pane has not yet bound a log file (e.g.
// right after sending the first message to a fresh Claude Code session), so
// the subsequent GET /conversation does not reuse a pre-send scan.
func (s *Server) convoRelocIfNoLog(sess *term.Session, pane string) {
	if s == nil || sess == nil {
		return
	}
	now := s.locateNow().UnixNano()
	key := convoStateKey(sess, pane)
	if st := s.convos.peek(key); st.isNoLogNonBlocking() {
		markConvoRelocAt(st, now)
	}
	if sess.CurrentPersistence() == "tmux" && pane != "" {
		if st := s.convos.peek(sess.ID + "\x00"); st.isNoLogNonBlocking() {
			markConvoRelocAt(st, now)
		}
	}
}

func (s *Server) convoRelocNow(sess *term.Session, pane string) {
	now := time.Now().UnixNano()
	key := convoStateKey(sess, pane)
	markConvoRelocAt(s.convos.peek(key), now)
	if sess != nil {
		s.codexPerms.forgetPaneKey(s, sess.OwnerID, sess.HostID, key)
	}
	// Also invalidate the legacy empty-pane tmux state when relocating a pane.
	if sess != nil && sess.CurrentPersistence() == "tmux" && pane != "" {
		markConvoRelocAt(s.convos.peek(sess.ID+"\x00"), now)
	}
}

// pressInteractive reports whether a convoPress action was directly triggered
// by a user click/action (eligible for InteractiveReserve) versus an automated
// background look (suggest, panel_screen, sent_missing).
func pressInteractive(what string) bool {
	return what != "suggest" && what != "panel_screen" && what != "sent_missing"
}

// pressSlotWait: how long what a person pressed waits for one of the SSH
// connection's side operations to end where all are taken — the gateway's
// own looks (a command scan, a screen read: more of them at a turn's end,
// when a next message is likeliest, 11-15) — rather than be refused at
// once. Its own looks (a suggestion, a screen) do not wait: they come again.
func pressSlotWait(what string) time.Duration {
	// Keep baseline pressSlotWait behavior: background looks and "screen"
	// refuse immediately (0s), while baseline interactive actions wait 2s.
	if !pressInteractive(what) || what == "screen" {
		return 0
	}
	return 2 * time.Second
}

// codexFrontAction reports whether a convoPress action on a herdr Codex pane
// should use the fast codexFront identity check (matching send) rather than
// falling through to convoBound's full-host scan.
func codexFrontAction(what string) bool {
	switch what {
	case "send", "send_now", "interrupt", "model", "models", "mode", "effort", "command":
		return true
	}
	return false
}

func codexPaneStillFresh(panes map[string]codexPane, pane string, pid, start int64) bool {
	c, ok := panes[pane]
	return ok && c.Fresh && c.Unexplained == 0 && !c.Several && c.PID == pid && c.Start == start
}

// codexStillFresh: pane's Codex (pid, start) has begun no conversation yet,
// as a look begun now finds it (Codex's own word, Fresh: of a herdr
// server's panes, or the user's tmux server's).
func (s *Server) codexStillFresh(ctx context.Context, sess *term.Session, socket, pane string, pid, start int64, interactive bool) (bool, error) {
	switch {
	case sess.CurrentPersistence() == "tmux":
		socket = codexTmuxSocketArg(tmuxSocketOf(sess)) // (codexPanesCommand: the session's tmux server)
	case sess.CurrentPersistence() != "herdr" || socket == "":
		return false, nil
	}
	panes, err := s.codexPanes.runInteractive(ctx, sess, socket, pane, interactive)
	if err != nil {
		return false, err
	}
	return codexPaneStillFresh(panes, pane, pid, start), nil
}
