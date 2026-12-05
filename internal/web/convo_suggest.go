package web

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// Claude Code's suggestion of the next message, for the conversation view.
//
// Once a turn ends Claude Code suggests what to send next: greyed text in its
// input box (dim), taken with Tab. The terminal's composer reads it off the
// screen it draws (see web/src/terminal/suggestion.ts); a conversation has no
// screen of its own, so this reads the pane's, with its colours, and takes the
// same text: what follows the prompt's mark in the box in front, all of it
// dim. What the person typed there (in the default colour) is no
// suggestion, nor is the box's own example ('Try "…"'). Its log says only
// that a message was one taken ("suggestion_accepted"), not what is offered.

// POST /api/sessions/{id}/conversation/suggestion (the same body as a send,
// with no text) → {"suggestion": "…"}, "" where there is none.
func (s *Server) apiConversationSuggestion(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "suggest")
}

func (s *Server) suggestion(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket, agent string, outcome, reason *string, release func()) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := sshx.Exec(ctx, sess.Client(), convoColorScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Release: release})
	if err != nil {
		if isPaneMovedExit(err) {
			*outcome, *reason = "refused", "pane_moved"
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if errors.Is(err, sshx.ErrBusy) {
			*outcome, *reason = "refused", "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		*outcome, *reason = "unknown", "no_screen"
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
	}
	*outcome = "looked"
	// (Only of the conversation's own box: with a subagent's conversation
	// shown, or the background sessions' view, its greyed text is that
	// one's placeholder ("Message @…"), and a card above it that one's —
	// agent-view.md.)
	out := map[string]any{"suggestion": ""}
	if agent == "codex" {
		// (A Codex: no suggestion of its own here; what it does that its log
		// does not say — compacting, a request tried again.)
		norm := strings.ReplaceAll(string(res.Out), "\r", "")
		plain := sgr.ReplaceAllString(norm, "")
		compacting, retry, review := codexWorkNoteAll(plain)
		if compacting {
			out["compacting"] = true
		}
		if retry != nil {
			out["retrying"] = retry
		}
		if review != "" {
			out["reviewing"] = review
		}
		if g := codexGoalOnScreen(plain); g != "" {
			out["goal"] = g // (its goal, as its footer says: its log says nothing of how it goes, 0.167)
		}
		if codexPlanPrompt(plain) {
			out["plan_asked"] = true // (it asks whether to carry its plan out: answered from the page as any question)
		}
		if d, ok := codexDraftText(norm); ok {
			if _, dig, _ := screenOf([]byte(plain)); dig != "" {
				clipped := clip(d, 200)
				bd := map[string]any{"text": clipped, "digest": dig}
				if clipped != d {
					bd["truncated"] = true
				}
				out["box_draft"] = bd
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	plain := sgr.ReplaceAllString(string(res.Out), "")
	if claudeOwner(plain, false) == "main" {
		out["suggestion"] = suggestionOf(string(res.Out))
		// (Claude Code's card above its box, if one is there: read off the same screen.)
		if c := cardOf(string(res.Out)); c != nil {
			out["card"] = c
		}
		if ls, ok := boxDraftLines(string(res.Out)); ok && len(ls) > 0 {
			if dig := boxDigest(plain); dig != "" {
				full := strings.Join(ls, " ")
				clipped := clip(full, 200)
				bd := map[string]any{"text": clipped, "digest": dig}
				if clipped != full {
					bd["truncated"] = true
				}
				out["box_draft"] = bd
			}
		}
		// (Compacting: its log says nothing till it is done, a minute or two
		// on; the screen says so all along.)
		if compactingOn(plain) {
			out["compacting"] = true
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// convoColorScreenCommand prints a pane's screen as convoScreenCommand does,
// with its colours (SGR sequences) kept. Fixed script; the mode, the
// validated pane id, the socket from discovery, and (for tmux) the bound
// immutable server/session identity are its arguments.
func convoColorScreenCommand(mode, pane, socket string) string {
	return convoColorScreenCommandWithTmux(mode, pane, socket, tmuxTargetID{})
}

func convoColorScreenForSession(sess *term.Session, pane, socket string) string {
	return convoColorScreenCommandWithTmux(sess.CurrentPersistence(), pane, socket, tmuxTargetOf(sess))
}

func convoColorScreenCommandWithTmux(mode, pane, socket string, id tmuxTargetID) string {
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
  HERDR_SOCKET_PATH=$sock herdr pane read "$pane" --source visible --format ansi 2>/dev/null 9>&-
fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(socket) + " " + sshx.QuoteShell(id.SessionID) + " " + sshx.QuoteShell(id.ServerPID) + " " + sshx.QuoteShell(id.SocketPath)
}

// greyedSuggestion: the suggestion Claude Code greys into its input box now,
// read off the screen with its colours ("" where there is none, any of the
// box is not greyed, or it could not be read): for a switch's check that
// the box holds no words typed — the plain screen it reads shows a
// suggestion as words. Read only when that screen shows words in the box.
func (s *Server) greyedSuggestion(ctx context.Context, sess *term.Session, pane, socket string, running *sync.WaitGroup) string {
	running.Add(1)
	res, err := sshx.Exec(ctx, sess.Client(), convoColorScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Release: running.Done, Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil || claudeOwner(sgr.ReplaceAllString(string(res.Out), ""), false) != "main" {
		return ""
	}
	return greyedIn(string(res.Out))
}

// suggestionOf: the greyed text in Claude Code's input box in front, as the
// screen (with its colours) shows it; "" where there is none. The box: a line
// beginning with the prompt's mark between two rules, at the screen's foot,
// nothing chosen among under it (as stillTyped). Its text, the lines in the
// box after the mark, counts only where every character of it is dim.
func suggestionOf(screen string) string {
	s := greyedIn(screen)
	if strings.HasPrefix(s, `Try "`) {
		return ""
	}
	if r := []rune(s); len(r) > maxSuggestion {
		return ""
	}
	return s
}

// greyedIn: the text in the box when all of it is greyed, its placeholder
// too ("Try \"…\"", which idleInput tells from words typed so by it).
func greyedIn(screen string) string {
	lines := strings.Split(strings.TrimRight(screen, "\r\n"), "\n")
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = strings.TrimRight(sgr.ReplaceAllString(l, ""), "\r")
	}
	for i := len(plain) - 1; i >= 1; i-- {
		if !strings.HasPrefix(strings.TrimSpace(plain[i]), "❯") || !boxTop(plain[i-1]) {
			continue
		}
		end := -1
		for j := i + 1; j < len(plain); j++ {
			if pickerRule.MatchString(plain[j]) {
				end = j
				break
			}
		}
		if end < 0 || !boxFootClear(plain[end+1:], typedFoot) {
			return ""
		}
		// (What the lines are drawn in carries on from line to line, and from
		// before the mark: a line break does not reset it.)
		var out []string
		var st sgrState
		for j := 0; j < i; j++ {
			st = st.through(lines[j])
		}
		for j := i; j < end; j++ {
			l := strings.TrimRight(lines[j], "\r")
			if j == i {
				// (After the mark: what comes before it only sets how it is drawn.)
				k := strings.Index(l, "\u276f")
				st = st.through(l[:k])
				l = l[k+len("\u276f"):]
			}
			text, ok, next := st.greyed(l)
			if !ok {
				return ""
			}
			st = next
			if text != "" {
				out = append(out, text)
			}
		}
		return strings.Join(out, " ")
	}
	return ""
}

// sgrState is what text is drawn in, as far as a suggestion goes: dim.
// (Only dim: Claude Code draws its suggestion so; a grey of a theme may be
// what the person typed.)
type sgrState struct{ dim bool }

// through: the state after a stretch of the screen, its text aside.
// boxDraft: the words left in Claude Code's input box in front, as the
// screen (with its colours) shows them — typed in the terminal, or a message
// a stop interrupted, which Claude Code puts back there — their text where
// any of it is drawn as typed (not greyed), its lines as one; "" where the
// box is empty or holds greyed words only (a suggestion, its example, a
// placeholder). known false where no box in front is seen.
func boxDraft(screen string) (draft string, known bool) {
	ls, known := boxDraftLines(screen)
	return strings.Join(ls, " "), known
}

// boxDraftLines: boxDraft's words, a line of the box each (none where it
// holds none, or greyed ones only).
func boxDraftLines(screen string) (words []string, known bool) {
	lines := strings.Split(strings.TrimRight(screen, "\r\n"), "\n")
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = strings.TrimRight(sgr.ReplaceAllString(l, ""), "\r")
	}
	for i := len(plain) - 1; i >= 1; i-- {
		if !strings.HasPrefix(strings.TrimSpace(plain[i]), "❯") || !boxTop(plain[i-1]) {
			continue
		}
		end := -1
		for j := i + 1; j < len(plain); j++ {
			if pickerRule.MatchString(plain[j]) {
				end = j
				break
			}
		}
		if end < 0 || !boxFootClear(plain[end+1:], typedFoot) {
			return nil, false
		}
		var st sgrState
		for j := 0; j < i; j++ {
			st = st.through(lines[j])
		}
		greyed := true
		for j := i; j < end; j++ {
			l, p := strings.TrimRight(lines[j], "\r"), plain[j]
			if j == i {
				k := strings.Index(l, "❯")
				st = st.through(l[:k])
				l = l[k+len("❯"):]
				p = p[strings.Index(p, "❯")+len("❯"):]
			}
			if _, ok, next := st.greyed(l); ok {
				st = next
			} else {
				greyed = false
				st = st.through(l)
			}
			if t := strings.Trim(p, " \t\u00a0"); t != "" {
				words = append(words, t)
			}
		}
		if greyed || len(words) == 0 {
			return nil, true
		}
		return words, true
	}
	return nil, false
}

func (st sgrState) through(s string) sgrState {
	for _, m := range sgr.FindAllString(s, -1) {
		st = st.apply(m[2 : len(m)-1])
	}
	return st
}

// greyed: a line's text where every character of it (spaces aside) is dim,
// and the state after it; ok false where any is not.
func (st sgrState) greyed(l string) (string, bool, sgrState) {
	var b strings.Builder
	for len(l) > 0 {
		m := sgr.FindStringIndex(l)
		if m != nil && m[0] == 0 {
			st = st.apply(l[2 : m[1]-1])
			l = l[m[1]:]
			continue
		}
		next := len(l)
		if m != nil {
			next = m[0]
		}
		for _, r := range l[:next] {
			if r == ' ' || r == '\u00a0' {
				b.WriteRune(' ')
				continue
			}
			if r < 0x20 {
				continue // (a stray control, a carriage return)
			}
			if !st.dim {
				return "", false, st
			}
			b.WriteRune(r)
		}
		l = l[next:]
	}
	return strings.TrimSpace(b.String()), true, st
}

// apply: the state as an SGR sequence's parameters leave it (the extended
// colours' own parameters skipped, not taken for attributes).
func (st sgrState) apply(params string) sgrState {
	ps := strings.Split(params, ";")
	if params == "" {
		ps = []string{"0"}
	}
	for i := 0; i < len(ps); i++ {
		n, _ := strconv.Atoi(ps[i])
		switch {
		case n == 0:
			st.dim = false
		case n == 2:
			st.dim = true
		case n == 22:
			st.dim = false
		case (n == 38 || n == 48 || n == 58) && i+1 < len(ps) && ps[i+1] == "5":
			i += 2
		case (n == 38 || n == 48 || n == 58) && i+1 < len(ps) && ps[i+1] == "2":
			i += 4
		}
	}
	return st
}

// (An SGR sequence; how long a suggestion may be: Claude Code's are a line.)
var sgr = regexp.MustCompile(`\x1b\[[0-9;]*m`)

const maxSuggestion = 500

// compactingNow: Claude Code's spinner line while it compacts the
// conversation, "✶ Compacting conversation… (12s)" (by /compact or on its
// own), the mark blinking through the spinner's; gone once it is done
// ("⎿  Compacted …"). Only the screen's last spinner line counts: the one at
// work now, right over the input box (the same words higher up are some
// text of the conversation's).
var (
	compactingNow = regexp.MustCompile(`^(?:\*|·|✢|✳|✶|✻|✽) Compacting conversation…`)
	spinnerNow    = regexp.MustCompile(`^(?:\*|·|✢|✳|✶|✻|✽) \S[^…]*…`)
)

// compactingOn: whether a screen (without its colours) shows Claude Code
// compacting the conversation.
func compactingOn(screen string) bool {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if spinnerNow.MatchString(lines[i]) {
			return compactingNow.MatchString(lines[i])
		}
	}
	return false
}
