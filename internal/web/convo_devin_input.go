package web

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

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
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
if [ "$1" = tmux ]; then tmux -u capture-pane -p -t "$2" 2>/dev/null 9>&-
else HERDR_SOCKET_PATH=$3 herdr pane read "$2" --source recent --lines 60 2>/dev/null 9>&- || HERDR_SOCKET_PATH=$3 herdr pane read "$2" --source visible 2>/dev/null 9>&-; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(socket)
}

// devinColorScreenCommand is devinScreenCommand with ANSI SGR colours preserved,
// used to distinguish grey placeholders from user drafts before sending.
func devinColorScreenCommand(mode, pane, socket string) string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
if [ "$1" = tmux ]; then tmux -u capture-pane -p -e -t "$2" 2>/dev/null 9>&-
else HERDR_SOCKET_PATH=$3 herdr pane read "$2" --source recent --lines 60 --format ansi 2>/dev/null 9>&- || HERDR_SOCKET_PATH=$3 herdr pane read "$2" --source visible --format ansi 2>/dev/null 9>&-; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(socket)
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

// devinInputText returns the trimmed text inside Devin's input box (without its
// leading '❭'), or ok=false when the input box is not visible.
func devinInputText(screen string) (string, bool) {
	box, ok := convo.DevinBox([]byte(screen))
	if !ok || len(box) < 3 {
		return "", false
	}
	var parts []string
	for i := 1; i < len(box)-1; i++ {
		t := strings.TrimSpace(box[i])
		if i == 1 {
			t = strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(box[i], " \t"), "❭"))
		}
		if t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " "), true
}

// devinInInput reports whether a sent message is still sitting in Devin's input box.
func devinInInput(screen, text string) (waiting, known bool) {
	s := convo.ParseDevinScreen(screen)
	if s.State == convo.DevinStateIdle {
		return false, true
	}
	in, ok := devinInputText(screen)
	if !ok {
		return false, false
	}
	want := strings.Join(strings.Fields(text), " ")
	if want == "" {
		return false, true
	}
	if s.State == convo.DevinStateWorking && s.Draft == "" {
		return false, true
	}
	got := strings.Join(strings.Fields(in), " ")
	head := want
	if len(head) > 24 {
		head = head[:24]
	}
	return strings.Contains(got, head), true
}

// devinTypedWhole reports whether Devin's input box currently begins with the
// message that was sent (safe to re-press Enter).
func devinTypedWhole(screen, text string) bool {
	s := convo.ParseDevinScreen(screen)
	if s.State != convo.DevinStateDraft {
		return false
	}
	want := strings.Join(strings.Fields(text), " ")
	got := strings.Join(strings.Fields(s.Draft), " ")
	if want == "" || got == "" {
		return false
	}
	head := want
	if len(head) > 32 {
		head = head[:32]
	}
	return strings.HasPrefix(got, head)
}

// devinBoxPipe mirrors convo.DevinBox on the host, printing the exact same
// lines whose SHA-256 equals convo.DevinBoxDigest.
// UTF-8 bytes: "─" (U+2500) = \342\224\200 (12 repeats = 36 bytes);
// "❭" (U+276D) = \342\235\255.
const devinBoxPipe = `tr -d '\000\r' | LC_ALL=C sed "s/$(printf '\033')\[[0-9;:]*m//g" | LC_ALL=C sed 's/[ 	]*$//' | LC_ALL=C awk '
function is_bottom_rule(s,  t) {
  t = s
  gsub(/^[ 	]+|[ 	]+$/, "", t)
  if (length(t) < 36) return 0
  gsub(/\342\224\200/, "", t)
  return t == ""
}
function is_top_rule(s,  t, n) {
  if (is_bottom_rule(s)) return 1
  t = s
  gsub(/^[ 	]+|[ 	]+$/, "", t)
  if (substr(t, 1, 12) != "\342\224\200\342\224\200\342\224\200\342\224\200") return 0
  if (length(t) < 15 || substr(t, length(t) - 2, 3) != "\342\224\200") return 0
  n = gsub(/\342\224\200/, "", t)
  return n >= 8
}
{ a[NR] = $0 }
END {
  s = 0; nb = 0
  for (i = NR; i >= 1 && s < 24; i--) {
    t = a[i]; gsub(/^[ 	]+/, "", t)
    if (t == "") continue
    s++
    if (is_bottom_rule(a[i])) {
      nb++; b[nb] = i
      if (nb >= 6) break
    }
  }
  for (k = 1; k <= nb; k++) {
    bot = b[k]; top = 0
    for (i = bot - 2; i >= 1 && bot - i <= 40; i--) {
      if (is_top_rule(a[i])) { top = i; break }
    }
    if (!top || bot - top < 2 || bot - top > 40) continue
    t = a[top + 1]; sub(/^[ 	]+/, "", t)
    if (substr(t, 1, 3) == "\342\235\255") {
      for (i = top; i <= bot; i++) print a[i]
      exit
    }
  }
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
	if sess != nil && sess.Persistence == "herdr" && pane != "" && s != nil {
		if herdrSID := s.herdrSocks.sid(sess.ID, pane); herdrSID != "" && herdrSID != front.sid {
			return "cannot_verify", "Devin's session lock conflicts with herdr's session for this pane: reply in its terminal", false
		}
	}
	return "", "", true
}

// devinReplyMatchesScreen verifies right before pressing approval keys that the
// live screen still shows an approval menu, matches wantDigest (same menu,
// cursor, and command/diff), and that keys either cancel with Esc or match a
// valid option sequence from the current cursor position.
func devinReplyMatchesScreen(rawScreen []byte, wantDigest string, keys []string) (code, msg string, ok bool) {
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(string(rawScreen)), "")
	parsed := convo.ParseDevinScreen(plain)
	if parsed.State != convo.DevinStateApproval || parsed.Approval == nil {
		return "not_waiting", "Devin no longer waits for approval", false
	}
	_, curDigest, _ := screenOf(rawScreen)
	if curDigest != wantDigest {
		return "screen_changed", "the approval menu or command changed; look again before answering", false
	}
	if len(keys) == 1 && keys[0] == "esc" {
		return "", "", true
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
				return "", "", true
			}
		}
	}
	return "screen_changed", "the approval menu selection changed; look again before answering", false
}

// devinWaits checks whether a Devin CLI pane is currently showing an approval
// menu on screen. Cached on st for convoTitleTTL (2s) and invalidated
// immediately on any send/interrupt/reply/panel press.
// When Devin transitions into or out of waiting (in tmux, or in herdr when
// herdr did not report blocked), dispatches notifications through the existing
// onHerdrTransition path.
func (s *Server) devinWaits(ctx context.Context, sess *term.Session, st *convoState) bool {
	b := st.bind
	who := strings.Join([]string{b.Pane, strconv.FormatInt(b.PID, 10), strconv.FormatInt(b.Start, 10), b.Session}, "\x00")
	pressed, _ := s.dvPressedMap.Load(s.convoReplyKey(sess, b.Pane))
	at, _ := pressed.(time.Time)
	if waits, ok := st.devinWaitKept(who, at, time.Now()); ok {
		return waits
	}
	prevWho, prevWait := st.dvWaitFor, st.dvWait
	began := time.Now()
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var screen string
	var err error
	if sess.Persistence == "herdr" {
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
		res, err = sshx.Exec(rctx, sess.Client(), devinScreenCommand(sess.Persistence, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err == nil {
			screen = string(res.Out)
		}
	}
	parsed := convo.DevinScreen{}
	if err == nil {
		parsed = convo.ParseDevinScreen(screen)
	}
	waits := err == nil && parsed.State == convo.DevinStateApproval
	st.dvWaitAt, st.dvWaitFor, st.dvWait, st.dvWaitFail, st.dvWaitFailAt = began, who, waits, err != nil, time.Now()
	if err == nil {
		wasWaiting := prevWho == who && prevWait
		if waits != wasWaiting {
			s.notifyDevinWait(sess, st, parsed.Approval, wasWaiting, waits)
		}
	}
	return waits
}

// notifyDevinWait routes Devin screen-detected approval transitions through
// the existing onHerdrTransition notification machinery so title, localization,
// watched suppression, and alert replacement stay identical across agents.
func (s *Server) notifyDevinWait(sess *term.Session, st *convoState, app *convo.DevinApproval, wasWaiting, waits bool) {
	if s.notifier == nil || sess == nil || st == nil || st.bind == nil {
		return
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
	if sess.Persistence == "herdr" {
		if hp, ok := s.herdrSocks.paneOf(sess.ID, paneID); ok {
			// If herdr itself already reports blocked, herdr's watcher already
			// dispatched onHerdrTransition for this wait.
			if waits && hp.AgentStatus == herdr.StatusBlocked {
				return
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
		// In tmux mode, convo looks are recorded with empty pane ("") and
		// agentAddress opens /agents?s=<id>&pane=.
		paneID = ""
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
	s.onHerdrTransition(sess, &store.Host{Name: sess.HostName}, tr)
}

// devinPressed marks keys/text/replies sent to a Devin pane so the next poll
// re-checks its screen immediately instead of serving a cached wait result.
func (s *Server) devinPressed(sess *term.Session, pane string) {
	s.dvPressedMap.Store(s.convoReplyKey(sess, pane), time.Now())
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
