package web

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// devinScreenCommand prints the live bottom of a Devin CLI pane (plain text).
// In herdr, --source recent --lines 60 reads the live tail even when scrolled up,
// falling back to --source visible.
func devinScreenCommand(mode, pane, socket string) string {
	return devinScreenCommandWithTmux(mode, pane, socket, tmuxTargetID{})
}

func devinScreenForSession(sess *term.Session, pane, socket string) string {
	return devinScreenCommandWithTmux(sess.CurrentPersistence(), pane, socket, tmuxTargetOf(sess))
}

func devinScreenCommandWithTmux(mode, pane, socket string, id tmuxTargetID) string {
	id = sanitizeTmuxTarget(id)
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
mode=$1 pane=$2 sock=$3 sidwant=$4 pidwant=$5 tsock=$6
if [ "$mode" = tmux ]; then
` + tmuxCheckPaneSh + `f=$(mktemp) || exit 4
trap 'rm -f "$f"' EXIT
trap 'exit 4' HUP INT TERM
check_tmux_pane || exit 22
tcmd capture-pane -p -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1
check_tmux_pane || exit 22
cat "$f"
else
  HERDR_SOCKET_PATH=$sock herdr pane read "$pane" --source recent --lines 60 2>/dev/null 9>&- || HERDR_SOCKET_PATH=$sock herdr pane read "$pane" --source visible 2>/dev/null 9>&-
fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(socket) + " " + sshx.QuoteShell(id.SessionID) + " " + sshx.QuoteShell(id.ServerPID) + " " + sshx.QuoteShell(id.SocketPath)
}

// devinColorScreenCommand is devinScreenCommand with ANSI SGR colours preserved,
// used to distinguish grey placeholders from user drafts before sending.
func devinColorScreenCommand(mode, pane, socket string) string {
	return devinColorScreenCommandWithTmux(mode, pane, socket, tmuxTargetID{})
}

func devinColorScreenForSession(sess *term.Session, pane, socket string) string {
	return devinColorScreenCommandWithTmux(sess.CurrentPersistence(), pane, socket, tmuxTargetOf(sess))
}

func devinColorScreenCommandWithTmux(mode, pane, socket string, id tmuxTargetID) string {
	id = sanitizeTmuxTarget(id)
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
mode=$1 pane=$2 sock=$3 sidwant=$4 pidwant=$5 tsock=$6
if [ "$mode" = tmux ]; then
` + tmuxCheckPaneSh + `f=$(mktemp) || exit 4
trap 'rm -f "$f"' EXIT
trap 'exit 4' HUP INT TERM
check_tmux_pane || exit 22
tcmd capture-pane -p -e -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1
check_tmux_pane || exit 22
cat "$f"
else
  HERDR_SOCKET_PATH=$sock herdr pane read "$pane" --source recent --lines 60 --format ansi 2>/dev/null 9>&- || HERDR_SOCKET_PATH=$sock herdr pane read "$pane" --source visible --format ansi 2>/dev/null 9>&-
fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(socket) + " " + sshx.QuoteShell(id.SessionID) + " " + sshx.QuoteShell(id.ServerPID) + " " + sshx.QuoteShell(id.SocketPath)
}

var (
	errDevinAsks   = errors.New("it asks for approval: answer it first")
	errDevinPicker = errors.New("a picker is open in its terminal: close it first")
)

// devinIdleInput checks that Devin's input box is visible, idle (not working),
// and holds no user draft. Accepts either plain text or ANSI-coloured screens.
func devinIdleInput(screen string) error {
	s := convo.ParseDevinScreen(screen)
	switch s.State {
	case convo.DevinStateIdle:
		return nil
	case convo.DevinStateDraft:
		return errDraft
	case convo.DevinStateWorking:
		return errBusyAgent
	case convo.DevinStateApproval:
		return errDevinAsks
	case convo.DevinStatePicker:
		return errDevinPicker
	default:
		return errScreen
	}
}

// devinDraftMatchesText reports whether the input box's lines (each trimmed
// at both ends by the screen parser) spell text exactly. Within a line every
// character, whitespace included, must match; only where one box line ends
// and the next begins may text have any run of whitespace (a soft wrap at a
// space, a hard newline, indentation the box does not show) or none (a wrap
// in the middle of a word or a CJK sentence). Whitespace at either end of
// text is ignored.
func devinDraftMatchesText(lines []string, text string) bool {
	rem := strings.TrimSpace(text)
	if rem == "" || len(lines) == 0 {
		return false
	}
	matched := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if matched > 0 {
			rem = strings.TrimLeftFunc(rem, unicode.IsSpace) // (the same set the screen parser trims)
		}
		if !strings.HasPrefix(rem, line) {
			return false
		}
		rem = rem[len(line):]
		matched++
	}
	return matched > 0 && strings.TrimSpace(rem) == ""
}

// devinInInput reports whether a sent message is still sitting in Devin's input box.
func devinInInput(screen, text string) (waiting, known bool) {
	s := convo.ParseDevinScreen(screen)
	switch s.State {
	case convo.DevinStateIdle:
		return false, true
	case convo.DevinStateWorking:
		if len(s.DraftLines) == 0 && s.Draft == "" {
			return false, true
		}
	case convo.DevinStateDraft:
	default:
		return false, false
	}
	if strings.TrimSpace(text) == "" {
		return false, true
	}
	return devinDraftMatchesText(s.DraftLines, text), true
}

// devinTypedWhole reports whether Devin's input box currently holds the exact
// message that was sent (preserving intra-line whitespace and tolerating
// whitespace differences only at input-box soft-wrap boundaries).
func devinTypedWhole(screen, text string) bool {
	s := convo.ParseDevinScreen(screen)
	if s.State != convo.DevinStateDraft {
		return false
	}
	return devinDraftMatchesText(s.DraftLines, text)
}

// devinBoxPipe mirrors convo.DevinBox on the host, printing the exact same
// lines whose SHA-256 equals convo.DevinBoxDigest.
// The bottom border must be the full-width horizontal rule directly above the
// status bar (model line, optionally followed by slash-completion rows), and
// the top border must have the exact same display width with '❭' at column 0
// of top+1. Never falls back to rules inside a multi-line draft.
// UTF-8 bytes: "─" (U+2500) = \342\224\200 (12 repeats = 36 bytes);
// "❭" (U+276D) = \342\235\255; "○" (U+25CB) = \342\227\213;
// "↓" (U+2193) = \342\206\223.
const devinBoxPipe = `tr -d '\000\r' | LC_ALL=C sed "s/$(printf '\033')\[[0-9;:]*m//g" | LC_ALL=C sed 's/[ 	]*$//' | LC_ALL=C awk '
BEGIN { for (i = 1; i < 256; i++) ord[sprintf("%c", i)] = i }
function disp_width(s,  i, n, b0, b1, b2, cp, w) {
  w = 0; n = length(s); i = 1
  while (i <= n) {
    b0 = ord[substr(s, i, 1)]
    if (b0 < 128) {
      w += 1; i += 1
    } else if (b0 >= 192 && b0 < 224 && i + 1 <= n) {
      w += 1; i += 2
    } else if (b0 >= 224 && b0 < 240 && i + 2 <= n) {
      b1 = ord[substr(s, i+1, 1)]; b2 = ord[substr(s, i+2, 1)]
      cp = (b0 - 224) * 4096 + (b1 - 128) * 64 + (b2 - 128)
      if ((cp >= 4352 && cp <= 4447) || (cp >= 9001 && cp <= 9002) ||
          (cp >= 11904 && cp <= 42191 && cp != 12351) ||
          (cp >= 44032 && cp <= 55203) ||
          (cp >= 63744 && cp <= 64255) ||
          (cp >= 65040 && cp <= 65049) ||
          (cp >= 65072 && cp <= 65131) ||
          (cp >= 65281 && cp <= 65376) ||
          (cp >= 65504 && cp <= 65510)) w += 2
      else w += 1
      i += 3
    } else if (b0 >= 240 && i + 3 <= n) {
      w += 2; i += 4
    } else {
      w += 1; i += 1
    }
  }
  return w
}
function is_bottom_rule(s,  t) {
  if (length(s) < 36) return 0
  t = s
  gsub(/\342\224\200/, "", t)
  return t == ""
}
function is_top_rule(s, want_w,  t, n) {
  if (is_bottom_rule(s)) return (length(s) / 3) == want_w
  if (substr(s, 1, 12) != "\342\224\200\342\224\200\342\224\200\342\224\200") return 0
  if (length(s) < 15 || substr(s, length(s) - 2, 3) != "\342\224\200") return 0
  t = s
  n = gsub(/\342\224\200/, "", t)
  if (n < 8) return 0
  return disp_width(s) == want_w
}
function is_status_line(s) {
  return s ~ /^[A-Za-z0-9]/
}
function is_slash_line(s) {
  return substr(s, 1, 5) == "\342\227\213 /" ||
         substr(s, 1, 3) == "  /" ||
         substr(s, 1, 5) == "\342\235\255 /" ||
         substr(s, 1, 6) == "  \342\206\223 " ||
         substr(s, 1, 4) == "\342\206\223 "
}
{ a[NR] = $0 }
END {
  last = 0
  for (i = NR; i >= 1; i--) {
    t = a[i]; gsub(/^[ 	]+/, "", t)
    if (t != "") { last = i; break }
  }
  if (last < 4) exit
  st = last
  if (is_slash_line(a[st])) {
    steps = 0
    while (st >= 1 && steps < 16) {
      t = a[st]; gsub(/^[ 	]+/, "", t)
      if (t == "") { st--; continue }
      if (!is_slash_line(a[st])) break
      st--; steps++
    }
  }
  if (st < 4 || !is_status_line(a[st])) exit
  bot = st - 1
  if (!is_bottom_rule(a[bot])) exit
  bot_w = length(a[bot]) / 3
  for (i = bot - 2; i >= 1 && bot - i <= 40; i--) {
    if (!is_top_rule(a[i], bot_w)) continue
    if (substr(a[i + 1], 1, 3) == "\342\235\255") {
      for (k = i; k <= bot; k++) print a[k]
      exit
    }
  }
}'`

// devinApprovalSelectedPipe verifies on the host right before pressing Enter
// that Devin's live screen shows an approval menu whose highlighted option
// target (label alone when no scope is shown, or "<label>\t<normalized scope>"
// when a scope is present, NOT by position) equals hex-decoded want_hex.
// Exits 0 only on an exact match so a scope change (e.g. Once -> Always)
// between navigation and Enter is refused.
const devinApprovalSelectedPipe = `tr -d '\000\r' | LC_ALL=C sed "s/$(printf '\033')\[[0-9;:]*m//g" | LC_ALL=C sed 's/[ 	]*$//' | LC_ALL=C awk -v want_hex="$dvwant" '
function hex2str(h,  i, hi, lo, out) {
  if (length(h) == 0 || length(h) % 2 != 0) return ""
  out = ""
  for (i = 1; i <= length(h); i += 2) {
    hi = index("0123456789abcdef", substr(h, i, 1)) - 1
    lo = index("0123456789abcdef", substr(h, i + 1, 1)) - 1
    if (hi < 0 || lo < 0) return ""
    out = out sprintf("%c", hi * 16 + lo)
  }
  return out
}
function is_footer(s,  l) {
  l = tolower(s)
  if (index(l, "\342\206\221\342\206\223 select") == 0) return 0
  if (index(l, "\342\206\265 confirm") == 0) return 0
  if (index(l, "esc cancel") == 0) return 0
  if (index(l, "fast mode") > 0 || index(l, "reasoning effort") > 0 || index(l, "pin") > 0) return 0
  return 1
}
function is_chrome(s) {
  return substr(s, 1, 3) == "\342\227\217" ||
         substr(s, 1, 3) == "\342\224\202" ||
         substr(s, 1, 3) == "\342\224\224" ||
         substr(s, 1, 3) == "\342\234\223" ||
         substr(s, 1, 3) == "\342\234\227" ||
         substr(s, 1, 3) == "\342\224\200" ||
         substr(s, 1, 3) == "\342\234\261" ||
         substr(s, 1, 3) == "\342\206\223"
}
{ a[NR] = $0 }
END {
  want = hex2str(want_hex)
  if (want == "") exit 1
  footer = 0; seen = 0
  for (i = NR; i >= 1 && seen < 8; i--) {
    t = a[i]; gsub(/^[ 	]+/, "", t)
    if (t == "") continue
    seen++
    if (is_footer(t)) { footer = i; break }
    if (i > 1) {
      prev = a[i - 1]; gsub(/^[ 	]+/, "", prev)
      if (prev != "" && is_footer(prev " " t)) { footer = i - 1; break }
    }
  }
  if (!footer) exit 1
  opt_end = footer - 1
  while (opt_end >= 1) {
    t = a[opt_end]; gsub(/^[ 	]+/, "", t)
    if (t != "") break
    opt_end--
  }
  if (opt_end < 1) exit 1
  opt_n = 0; sel_n = 0; sel_target = ""; has_ad = 0; cont_n = 0; cont = ""
  for (i = opt_end; i >= 1 && opt_n < 8; i--) {
    row = a[i]
    if (row == "") break
    selected = 0; text = ""
    if (substr(row, 1, 3) == "\342\235\255" && substr(row, 4, 1) ~ /^[ 	]$/) {
      text = substr(row, 4)
      sub(/^[ 	]+/, "", text)
      if (text == "") break
      selected = 1
      sel_n++
    } else if (substr(row, 1, 1) ~ /^[ 	]$/ && substr(row, 2, 3) == "\342\235\255" && substr(row, 5, 1) ~ /^[ 	]$/) {
      text = substr(row, 5)
      sub(/^[ 	]+/, "", text)
      if (text == "") break
      selected = 1
      sel_n++
    } else if (substr(row, 1, 2) == "  " && substr(row, 3, 1) != " " && substr(row, 3, 1) != "\t" && substr(row, 3, 1) != "") {
      text = substr(row, 3)
      if (is_chrome(text)) break
    } else if (substr(row, 1, 4) == "    " && cont_n < 2) {
      ct = row; sub(/^    +/, "", ct)
      if (ct == "" || is_chrome(ct)) break
      cont = (cont == "" ? ct : ct " " cont)
      cont_n++
      continue
    } else {
      break
    }
    if (cont != "") {
      text = text "  " cont
      cont = ""
      cont_n = 0
    }
    label = text; scope = ""
    p = index(text, "  ")
    sstart = p > 0 ? p + 2 : 0
    pa = index(text, " \342\206\220")
    pt = index(text, "\t\342\206\220")
    if (pa > 0 && (p == 0 || pa < p)) { p = pa; sstart = pa + 1 }
    if (pt > 0 && (p == 0 || pt < p)) { p = pt; sstart = pt + 1 }
    if (p > 0) {
      label = substr(text, 1, p - 1)
      sub(/[ 	]+$/, "", label)
      scope = substr(text, sstart)
      gsub(/[ 	]+/, " ", scope)
      sub(/^ /, "", scope); sub(/ $/, "", scope)
    }
    low = tolower(label)
    if (low == "allow" || low == "deny" || substr(low, 1, 6) == "allow ") has_ad = 1
    if (selected) sel_target = (scope != "" ? label "\t" scope : label)
    opt_n++
  }
  if (opt_n < 2 || sel_n != 1 || !has_ad || sel_target == "") exit 1
  if (sel_target == want) exit 0
  if (index(want, "\t") == 0) {
    tp = index(sel_target, "\t")
    if (tp > 0 && substr(sel_target, 1, tp - 1) == want) {
      sc = substr(sel_target, tp + 1)
      lsc = tolower(sc)
      if (index(sc, "\342\206\220") == 0 && lsc !~ /(^|[^a-z])(always|session|workspace|project|directory|permanent|forever)([^a-z]|$)/) exit 0
    }
  }
  exit 1
}'`

// devinSessionVerify ensures Devin's pane-to-session mapping is backed by an
// active session lock held by this pane's devin acp child and does not conflict
// with herdr's reported session for the pane.
func (s *Server) devinSessionVerify(sess *term.Session, front *convoProc, pane string) (code, msg string, ok bool) {
	if front == nil || front.agent != "devin" {
		return "", "", true
	}
	if !devinSessionID.MatchString(front.sid) {
		return "cannot_verify", "cannot verify Devin's session (no session lock held by this pane's process, e.g. daemon mode): reply in its terminal", false
	}
	if sess != nil && sess.CurrentPersistence() == "herdr" && pane != "" && s != nil {
		if herdrSID := s.herdrSocks.sid(sess.ID, pane); herdrSID != "" && herdrSID != front.sid {
			return "cannot_verify", "Devin's session lock conflicts with herdr's session for this pane: reply in its terminal", false
		}
	}
	return "", "", true
}

// devinReplyMatchesScreen verifies right before pressing approval keys that the
// live screen still shows an approval menu, matches wantDigest (same menu,
// cursor, and command/diff), and that keys either cancel with Esc or match a
// valid option sequence from the current cursor position. On success, wantLabel
// is the exact option label text being confirmed (empty for Esc).
func devinReplyMatchesScreen(rawScreen []byte, wantDigest string, keys []string) (wantLabel, code, msg string, ok bool) {
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(string(rawScreen)), "")
	parsed := convo.ParseDevinScreen(plain)
	if parsed.State != convo.DevinStateApproval || parsed.Approval == nil {
		return "", "not_waiting", "Devin no longer waits for approval", false
	}
	_, curDigest, _ := screenOf(rawScreen)
	if curDigest != wantDigest {
		return "", "screen_changed", "the approval menu or command changed; look again before answering", false
	}
	if len(keys) == 1 && keys[0] == "esc" {
		return "", "", "", true
	}
	for i := range parsed.Approval.Options {
		wantKeys, valid := convo.DevinApprovalKeys(parsed.Approval, i)
		if valid && len(wantKeys) == len(keys) {
			same := true
			for j := range wantKeys {
				if wantKeys[j] != keys[j] {
					same = false
					break
				}
			}
			if same {
				return convo.DevinApprovalOptionTarget(parsed.Approval.Options[i]), "", "", true
			}
		}
	}
	return "", "screen_changed", "the approval menu selection changed; look again before answering", false
}

// isDevinHerdrPane reports whether a herdr pane is known to run Devin CLI.
func (s *Server) isDevinHerdrPane(sessID, pane string) bool {
	if hp, ok := s.herdrSocks.paneOf(sessID, pane); ok && hp.Agent == "devin" {
		return true
	}
	return false
}

// devinWaits checks whether a Devin CLI pane is currently showing an approval
// menu on screen. Cached on st for convoTitleTTL (2s) and invalidated
// immediately on any send/interrupt/reply/panel press.
// When Devin transitions into or out of waiting (in tmux, or in herdr when
// herdr did not report blocked), returns a notify callback that MUST be called
// AFTER st.mu is released (because onHerdrTransition reads st via s.convos).
func (s *Server) devinWaits(ctx context.Context, sess *term.Session, st *convoState) (bool, func()) {
	b := st.bind
	who := strings.Join([]string{b.Pane, strconv.FormatInt(b.PID, 10), strconv.FormatInt(b.Start, 10), b.Session}, "\x00")
	pressed, _ := s.dvPressedMap.Load(s.convoReplyKey(sess, b.Pane))
	at, _ := pressed.(time.Time)
	if waits, ok := st.devinWaitKept(who, at, time.Now()); ok {
		return waits, nil
	}
	prevWho, prevWait := st.dvWaitFor, st.dvWait
	began := time.Now()
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var screen string
	var err error
	if sess.CurrentPersistence() == "herdr" {
		socket := s.herdrSocks.get(sess.ID)
		if socket != "" {
			var c *herdr.Client
			c, err = herdr.DialWait(rctx, sess.Client(), socket, 2*time.Second)
			if err == nil {
				screen, err = c.ReadPaneSource(rctx, b.Pane, "recent", 60)
				c.Close()
				if err != nil {
					if c2, derr := herdr.DialWait(rctx, sess.Client(), socket, 2*time.Second); derr == nil {
						screen, err = c2.ReadPane(rctx, b.Pane, 0)
						c2.Close()
					}
				}
			}
		} else {
			err = errors.New("no herdr socket")
		}
	} else {
		var res sshx.ExecResult
		res, err = sshx.Exec(rctx, sess.Client(), devinScreenForSession(sess, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err == nil {
			screen = string(res.Out)
		}
	}
	parsed := convo.DevinScreen{}
	if err == nil {
		parsed = convo.ParseDevinScreen(screen)
	}
	waits := err == nil && parsed.State == convo.DevinStateApproval
	idle := err == nil && (parsed.State == convo.DevinStateIdle || parsed.State == convo.DevinStateDraft)
	st.dvWaitAt, st.dvWaitFor, st.dvWait, st.dvIdle, st.dvWaitFail, st.dvWaitFailAt = began, who, waits, idle, err != nil, time.Now()
	var notifyFn func()
	if err == nil {
		if sess.CurrentPersistence() == "herdr" && b.Pane != "" {
			if waits {
				s.setPaneBlockedOverride(sess.ID, b.Pane, waitKindApprove)
			} else {
				s.clearPaneBlockedOverride(sess.ID, b.Pane)
			}
		}
		wasWaiting := prevWho == who && prevWait
		if waits != wasWaiting {
			notifyFn = s.prepareDevinWaitNotify(sess, st, parsed.Approval, wasWaiting, waits)
		}
	}
	return waits, notifyFn
}

// probeDevinScreen reads a Devin herdr pane's recent screen and returns its
// parsed DevinScreen along with the raw screen text.
func (s *Server) probeDevinScreen(ctx context.Context, sess *term.Session, pane string) (convo.DevinScreen, string, bool) {
	if s == nil || sess == nil || sess.Client() == nil || pane == "" || sess.CurrentPersistence() != "herdr" {
		return convo.DevinScreen{}, "", false
	}
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		return convo.DevinScreen{}, "", false
	}
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c, err := herdr.DialWait(rctx, sess.Client(), socket, 2*time.Second)
	if err != nil {
		return convo.DevinScreen{}, "", false
	}
	screen, err := c.ReadPaneSource(rctx, pane, "recent", 60)
	c.Close()
	if err != nil {
		c2, derr := herdr.DialWait(rctx, sess.Client(), socket, 2*time.Second)
		if derr != nil {
			return convo.DevinScreen{}, "", false
		}
		screen, err = c2.ReadPane(rctx, pane, 0)
		c2.Close()
		if err != nil {
			return convo.DevinScreen{}, "", false
		}
	}
	return convo.ParseDevinScreen(screen), screen, true
}

// probeDevinApprovalScreen reads a Devin herdr pane's recent screen and returns
// its parsed approval menu when Devin is currently showing an approval prompt.
// Used when herdr reports working/done/idle for a Devin pane whose new approval
// layout herdr did not recognize as blocked.
func (s *Server) probeDevinApprovalScreen(ctx context.Context, sess *term.Session, pane string) (*convo.DevinApproval, bool) {
	parsed, _, ok := s.probeDevinScreen(ctx, sess, pane)
	if !ok || parsed.State != convo.DevinStateApproval || parsed.Approval == nil {
		return nil, false
	}
	return parsed.Approval, true
}

// devinConvoLastCanceled reports whether the cached Devin conversation parser
// for (sessID, paneID) currently ends on a user-canceled/interrupted turn
// strictly bound to wantUserID (the current turn's user message ID). Returns
// false whenever wantUserID is empty or differs from the cached turn's user ID
// so a prior turn's cancel never taints a newer turn.
func (s *Server) devinConvoLastCanceled(sessID, paneID, wantUserID string) bool {
	if s == nil || sessID == "" || paneID == "" || wantUserID == "" {
		return false
	}
	st := s.convos.peek(sessID + "\x00" + paneID)
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.agent != "devin" || st.parser == nil {
		return false
	}
	d, ok := st.parser.(*convo.Devin)
	return ok && d.LastCanceled() && d.LastUserID() == wantUserID && d.CanceledUserID() == wantUserID
}

// prepareDevinWaitNotify captures Devin transition metadata from st (which may
// be locked by the caller) and returns a callback that invokes onHerdrTransition
// without holding st.mu, preventing self-deadlocks when onHerdrTransition calls
// pendingLogAsk / existingConvoTitle on the same pane's convoState.
func (s *Server) prepareDevinWaitNotify(sess *term.Session, st *convoState, app *convo.DevinApproval, wasWaiting, waits bool) func() {
	if (s.notifier == nil && getSendAlertHook() == nil) || sess == nil || st == nil || st.bind == nil {
		return nil
	}
	paneID := st.bind.Pane
	wsLabel := ""
	paneLabel := ""
	title := ""
	if app != nil {
		title = convo.DevinApprovalSummary(app)
	}
	if title == "" && st.parser != nil {
		title = st.parser.Title()
	}
	if sess.CurrentPersistence() == "herdr" {
		if hp, ok := s.herdrSocks.paneOf(sess.ID, paneID); ok {
			// If herdr itself already reports blocked, herdr's watcher already
			// dispatched onHerdrTransition for this wait.
			if waits && hp.AgentStatus == herdr.StatusBlocked {
				return nil
			}
			paneLabel = hp.Label
			if snap, sok := s.herdrSocks.snapshotOf(sess.ID); sok && snap != nil {
				for _, ws := range snap.Workspaces {
					if ws.ID == hp.WorkspaceID {
						wsLabel = ws.Label
						break
					}
				}
			}
		}
	} else {
		// Unify tmux Devin screen-detected wait notifications with the watcher's
		// %pane path so alert tag, viewing suppression, and deduplication match.
		if paneID != "" {
			if stWatcher, winLabel, ok := s.tmuxWatch.paneInfo(sess.ID, paneID); ok {
				if waits && stWatcher == herdr.StatusBlocked {
					return nil
				}
				wsLabel = winLabel
			}
		}
		if st.parser != nil {
			paneLabel = st.parser.Title()
		}
		if paneLabel == "" {
			paneLabel = sess.CurrentTmuxSession()
		}
	}
	from, to := herdr.StatusWorking, herdr.StatusBlocked
	if !waits {
		from, to = herdr.StatusBlocked, herdr.StatusWorking
	}
	tr := herdr.Transition{
		Pane: herdr.Pane{
			ID:          paneID,
			Agent:       "devin",
			Label:       paneLabel,
			Title:       title,
			AgentStatus: to,
		},
		Workspace: wsLabel,
		From:      from,
		To:        to,
	}
	host := &store.Host{Name: sess.HostName}
	return func() {
		s.onHerdrTransition(sess, host, tr)
	}
}

// notifyDevinWait routes Devin screen-detected approval transitions through
// the existing onHerdrTransition notification machinery so title, localization,
// watched suppression, and alert replacement stay identical across agents.
// Must NOT be called while holding st.mu.
func (s *Server) notifyDevinWait(sess *term.Session, st *convoState, app *convo.DevinApproval, wasWaiting, waits bool) {
	if fn := s.prepareDevinWaitNotify(sess, st, app, wasWaiting, waits); fn != nil {
		fn()
	}
}

// devinPressed marks keys/text/replies sent to a Devin pane so the next poll
// re-checks its screen immediately instead of serving a cached wait result, and
// clears any stale blocked override immediately.
func (s *Server) devinPressed(sess *term.Session, pane string) {
	s.dvPressedMap.Store(s.convoReplyKey(sess, pane), time.Now())
	if sess != nil && sess.CurrentPersistence() == "herdr" && pane != "" {
		s.clearPaneBlockedOverride(sess.ID, pane)
	}
}

func (st *convoState) devinWaitKept(who string, pressed, now time.Time) (waits, ok bool) {
	fresh := now.Sub(st.dvWaitAt) < convoTitleTTL
	if st.dvWaitFail {
		fresh = now.Sub(st.dvWaitFailAt) < convoTitleBackoff
	}
	if st.dvWaitFor != who || !fresh || !st.dvWaitAt.After(pressed) {
		return false, false
	}
	return st.dvWait, true
}
