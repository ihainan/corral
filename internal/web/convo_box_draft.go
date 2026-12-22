package web

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// screenBlocker describes a terminal condition currently blocking normal chat
// messages from the web composer, as read off a pane's ANSI screen.
// Code == "" means the main input box is visible and empty (clear to send).
type screenBlocker struct {
	Code      string `json:"code"`
	Draft     string `json:"draft,omitempty"`
	Digest    string `json:"digest,omitempty"`
	Complete  bool   `json:"complete,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Chevron   string `json:"chevron,omitempty"`
}

// POST /api/sessions/{id}/conversation/box-draft
// {"pane","pid","start","session","action":"send"|"clear","digest":"<64-hex>"}
//
// Acts on unsent text detected in Claude Code's or Codex's terminal input box:
// "send" presses Enter, "clear" presses Ctrl+C. Both verify the screen twice
// (gateway pre-check against digest, then atomic host-side box:<digest> or
// cscreen:<digest> gate) so if the screen changes meanwhile, nothing is pressed.
func (s *Server) apiConversationBoxDraft(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "box_draft")
}

// herdrAgentKind maps a herdr pane's agent label to the canonical agent kind
// used by screen inspection ("claude", "codex", "opencode", "agy").
func herdrAgentKind(agent string, agyPane bool) string {
	switch {
	case agyPane || isAgyAgent(agent):
		return "agy"
	case isCodexAgent(agent):
		return "codex"
	case isOpenCodeAgent(agent):
		return "opencode"
	case isDevinAgent(agent):
		return "devin"
	default:
		return "claude"
	}
}

// codexDraftText extracts recognizable unsent draft text from Codex's colored
// input box. Returns ok=false when the box is empty, holds only a dim
// placeholder, holds a folded paste ("[Pasted Content N chars]"), or cannot be
// cleanly distinguished from a menu.
func codexDraftText(ansiScreen string) (string, bool) {
	norm := strings.ReplaceAll(strings.ReplaceAll(ansiScreen, "\x00", ""), "\r", "")
	if !codexHasDraft(norm) {
		return "", false
	}
	plain := panelSGR.ReplaceAllString(norm, "")
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	at, foot, _, ok := codexInputSpan(lines)
	if !ok {
		return "", false
	}
	parts := make([]string, 0, foot-at)
	for i := at; i < foot; i++ {
		l := lines[i]
		if i == at {
			l = strings.TrimPrefix(strings.TrimPrefix(l, "›"), " ")
		}
		if t := strings.TrimSpace(l); t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	joined := strings.Join(parts, " ")
	if codexEmptyInput(joined) || codexPasted.MatchString(squeeze(joined)) {
		return "", false
	}
	return joined, true
}

var (
	askOptLine      = regexp.MustCompile(`^[ \t]*(❯)?[ \t]*([0-9]{1,2})\.[ \t]+(.*)$`)
	claudeAskHintRe = regexp.MustCompile(`(?i)\b(?:Esc to cancel|Enter to (?:select|confirm|continue|submit)|Do you want to proceed\?|Review your answers)\b`)
)

func claudeScreenAsks(plain string) bool {
	if lineAsks(plain, "") {
		return true
	}
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	start := max(0, len(lines)-25)
	for _, l := range lines[start:] {
		if askOptLine.MatchString(l) || claudeAskHintRe.MatchString(l) {
			return true
		}
	}
	return false
}

var (
	agyBlockerTrustRe    = regexp.MustCompile(`(?i)(?:do you trust the (?:contents of this project|files in this folder)\?|\btrust folder\b)`)
	agyBlockerSubagentRe = regexp.MustCompile(`(?i)(?:\b(?:viewing subagent|read-only trajectory view|use /bots to return|esc to return|ctrl\+o\s+to\s+return)\b|trajectory\s+—\s+|\btranscript\s*·\s*\(\d+[–-]\d+\s+of\s+\d+\s+lines\))`)
	agyBlockerAuthRe     = regexp.MustCompile(`(?i)\b(?:Sign in with Google|authentication required|run agy login)\b`)
)

func agyPlainHasTrustPrompt(lines []string) bool {
	if agyBlockerTrustRe.MatchString(strings.Join(lines, "\n")) {
		return true
	}
	for i := 0; i+1 < len(lines); i++ {
		a := trimAgyASCIISpace(lines[i])
		b := trimAgyASCIISpace(lines[i+1])
		if a == "" || b == "" {
			continue
		}
		if agyBlockerTrustRe.MatchString(a+" "+b) || agyBlockerTrustRe.MatchString(a+b) {
			return true
		}
	}
	return false
}

func agyTopLevelBlocker(plain string) string {
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	tail, _ := agyAnchoredTailLines(lines)
	if len(tail) == 0 {
		// Fall back to the bottom 30 lines if active footer skipping consumed all lines.
		tail = lines[max(0, len(lines)-30):]
	}
	if agyPlainHasTrustPrompt(tail) {
		return "workspace_trust"
	}
	joined := strings.Join(tail, "\n")
	if agyBlockerSubagentRe.MatchString(joined) {
		return "subagent_view"
	}
	if agyBlockerAuthRe.MatchString(joined) {
		return "auth_required"
	}
	return ""
}

// terminal blocker (unsent draft, subagent/other view, picker, waiting dialog,
// or missing input box) or is clear for chat sending (Code == "").
func inspectScreenBlocker(agent, ansiScreen string, waiting bool) screenBlocker {
	return inspectScreenBlockerWithCols(agent, ansiScreen, waiting, 0)
}

func inspectScreenBlockerWithCols(agent, ansiScreen string, waiting bool, paneCols int) screenBlocker {
	if agent == "" {
		agent = "claude"
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(ansiScreen, "\x00", ""), "\r", "")
	plain := panelSGR.ReplaceAllString(norm, "")

	switch agent {
	case "claude":
		switch claudeOwner(plain, false) {
		case "subagent":
			return screenBlocker{Code: "subagent_view"}
		case "list", "sessions":
			return screenBlocker{Code: "other_view"}
		case "main":
			if ls, ok := boxDraftLines(norm); ok && len(ls) > 0 {
				return screenBlocker{
					Code:   "box_draft",
					Draft:  clip(strings.Join(ls, " "), 200),
					Digest: boxDigest(plain),
				}
			}
			if waiting {
				return screenBlocker{Code: "agent_waiting"}
			}
			return screenBlocker{}
		default: // "none"
			if pickerShows(plain) {
				return screenBlocker{Code: "picker"}
			}
			if waiting || claudeScreenAsks(plain) {
				return screenBlocker{Code: "agent_waiting"}
			}
			return screenBlocker{Code: "no_input"}
		}

	case "codex":
		if codexHasDraft(norm) {
			if d, ok := codexDraftText(norm); ok {
				_, dig, _ := screenOf([]byte(plain))
				return screenBlocker{Code: "draft", Draft: clip(d, 200), Digest: dig}
			}
			return screenBlocker{Code: "draft"}
		}
		lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
		if _, _, _, ok := codexInputSpan(lines); ok {
			if waiting {
				return screenBlocker{Code: "agent_waiting"}
			}
			return screenBlocker{}
		}
		if parseCodexPicker(plain).ok {
			return screenBlocker{Code: "picker"}
		}
		if waiting || codexPlanPrompt(plain) {
			return screenBlocker{Code: "agent_waiting"}
		}
		return screenBlocker{Code: "no_input"}

	case "agy":
		switch err := agyIdleInputColorWithCols(norm, paneCols); {
		case err == nil, errors.Is(err, errAgyModePrompt):
			if waiting {
				return screenBlocker{Code: "agent_waiting"}
			}
			return screenBlocker{}
		case errors.Is(err, errDraft):
			if info, ok := agyBoxInspectWithCols([]byte(norm), paneCols); ok && !info.isSurvey {
				chev := string(info.chevron)
				if info.hasVisibleDraft && info.visibleDraft != "" && info.digest != "" {
					clipped := clip(info.visibleDraft, 200)
					truncated := clipped != info.visibleDraft || !info.complete
					complete := info.exactComplete() && !truncated
					return screenBlocker{
						Code:      "draft",
						Draft:     clipped,
						Digest:    info.digest,
						Complete:  complete,
						Truncated: truncated,
						Chevron:   chev,
					}
				}
				return screenBlocker{
					Code:      "draft",
					Digest:    info.digest,
					Complete:  false,
					Truncated: true,
					Chevron:   chev,
				}
			}
			return screenBlocker{Code: "draft"}
		case errors.Is(err, errAgySubagentView):
			return screenBlocker{Code: "subagent_view"}
		case errors.Is(err, errAgyPicker):
			if top := agyTopLevelBlocker(plain); top != "" {
				return screenBlocker{Code: top}
			}
			return screenBlocker{Code: "picker"}
		case errors.Is(err, errAgyAsks):
			if top := agyTopLevelBlocker(plain); top != "" {
				return screenBlocker{Code: top}
			}
			return screenBlocker{Code: "agent_waiting"}
		default:
			if top := agyTopLevelBlocker(plain); top != "" {
				return screenBlocker{Code: top}
			}
			return screenBlocker{Code: "no_input"}
		}

	case "opencode":
		switch err := ocIdleInput(plain); {
		case err == nil:
			if waiting {
				return screenBlocker{Code: "agent_waiting"}
			}
			return screenBlocker{}
		case errors.Is(err, errDraft):
			return screenBlocker{Code: "draft"}
		case errors.Is(err, errOcAsks):
			return screenBlocker{Code: "agent_waiting"}
		default:
			return screenBlocker{Code: "no_input"}
		}

	case "devin":
		switch err := devinIdleInput(norm); {
		case err == nil:
			if waiting {
				return screenBlocker{Code: "agent_waiting"}
			}
			return screenBlocker{}
		case errors.Is(err, errDraft):
			return screenBlocker{Code: "draft"}
		case errors.Is(err, errDevinAsks):
			return screenBlocker{Code: "agent_waiting"}
		case errors.Is(err, errDevinPicker):
			return screenBlocker{Code: "picker"}
		case errors.Is(err, errBusyAgent):
			return screenBlocker{}
		default:
			return screenBlocker{Code: "no_input"}
		}

	default:
		return screenBlocker{}
	}
}

// boxDraftAction safely sends (Enter) or clears (Ctrl+C) an unsent terminal
// draft after verifying the pane screen matches wantDigest (or exact
// expectedText on clear) both on the gateway and atomically on the host before
// pressing any key.
func (s *Server) boxDraftAction(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket, agent string, pid, start int64, sid, action, wantDigest, expectedText string, outcome, reason *string, release func()) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var held sync.WaitGroup
	held.Add(1)
	defer func() {
		go func() {
			held.Wait()
			release()
		}()
	}()
	screenCmd := convoColorScreenForSession(sess, pane, socket)
	if agent == "agy" {
		screenCmd = agyColorScreenForSession(sess, pane, socket)
	}
	res, err := sshx.Exec(ctx, sess.Client(), screenCmd, 512<<10, sshx.ExecOptions{Release: held.Done, Interactive: true, AwaitSlot: 2 * time.Second})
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
	rawOut := res.Out
	paneCols := 0
	if agent == "agy" {
		rawOut, paneCols = s.unwrapAndNoteAgyScreen(sess, pane, res.Out)
	}
	scr := strings.ReplaceAll(strings.ReplaceAll(string(rawOut), "\x00", ""), "\r", "")
	plain := panelSGR.ReplaceAllString(scr, "")

	var gate string
	switch agent {
	case "claude":
		if claudeOwner(plain, false) != "main" {
			*outcome, *reason = "refused", "screen_changed"
			writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before acting")
			return
		}
		ls, ok := boxDraftLines(scr)
		if !ok {
			*outcome, *reason = "refused", "screen_changed"
			writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before acting")
			return
		}
		if len(ls) == 0 {
			*outcome, *reason = "refused", "draft_gone"
			writeError(w, http.StatusConflict, "draft_gone", "the terminal input box is already empty")
			return
		}
		curDigest := boxDigest(plain)
		if action == "clear" && expectedText != "" {
			if !claudeDraftMatchesExpected(plain, ls, expectedText) {
				*outcome, *reason = "refused", "draft_modified"
				extra := map[string]any{"draft": clip(strings.Join(ls, " "), 200)}
				if curDigest != "" {
					extra["digest"] = curDigest
				}
				writeErrorExtra(w, http.StatusConflict, "draft_modified", "the terminal input was modified; not cleared", extra)
				return
			}
		}
		if curDigest == "" || (wantDigest != "" && curDigest != wantDigest) {
			*outcome, *reason = "refused", "screen_changed"
			extra := map[string]any{"draft": clip(strings.Join(ls, " "), 200)}
			if curDigest != "" {
				extra["digest"] = curDigest
			}
			writeErrorExtra(w, http.StatusConflict, "screen_changed", "the terminal input changed; review it before acting", extra)
			return
		}
		gate = "box:" + curDigest

	case "codex":
		d, ok := codexDraftText(scr)
		if !ok {
			if codexIdleInput(plain) == nil {
				*outcome, *reason = "refused", "draft_gone"
				writeError(w, http.StatusConflict, "draft_gone", "the terminal input box is already empty")
				return
			}
			if action == "clear" && expectedText != "" && codexHasDraft(scr) {
				*outcome, *reason = "refused", "draft_modified"
				writeError(w, http.StatusConflict, "draft_modified", "the terminal input was modified or folded; not cleared")
				return
			}
			*outcome, *reason = "refused", "screen_changed"
			writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before acting")
			return
		}
		_, curDigest, _ := screenOf([]byte(plain))
		if action == "clear" && expectedText != "" {
			if !codexDraftMatchesExpected(plain, d, expectedText) {
				*outcome, *reason = "refused", "draft_modified"
				extra := map[string]any{"draft": clip(d, 200)}
				if curDigest != "" {
					extra["digest"] = curDigest
				}
				writeErrorExtra(w, http.StatusConflict, "draft_modified", "the terminal input was modified; not cleared", extra)
				return
			}
		}
		if curDigest == "" || (wantDigest != "" && curDigest != wantDigest) {
			*outcome, *reason = "refused", "screen_changed"
			extra := map[string]any{"draft": clip(d, 200)}
			if curDigest != "" {
				extra["digest"] = curDigest
			}
			writeErrorExtra(w, http.StatusConflict, "screen_changed", "the terminal input changed; review it before acting", extra)
			return
		}
		gate = "cscreen:" + curDigest

	case "agy":
		if paneCols < 12 {
			paneCols = s.agyPaneCols(sess, pane)
		}
		info, ok := agyBoxInspectWithCols([]byte(scr), paneCols)
		if !ok || info.isSurvey {
			if err := agyIdleInputColorWithCols(scr, paneCols); err == nil || errors.Is(err, errAgyModePrompt) {
				*outcome, *reason = "refused", "draft_gone"
				writeError(w, http.StatusConflict, "draft_gone", "the terminal input box is already empty")
				return
			}
			*outcome, *reason = "refused", "screen_changed"
			writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before acting")
			return
		}
		if !info.hasVisibleDraft && !info.hasFoldedDraft && !info.hasAttachments {
			*outcome, *reason = "refused", "draft_gone"
			writeError(w, http.StatusConflict, "draft_gone", "the terminal input box is already empty")
			return
		}
		if action == "send" && (info.chevron != '>' || !info.complete || !info.hasVisibleDraft) {
			*outcome, *reason = "refused", "screen_changed"
			writeError(w, http.StatusConflict, "screen_changed", "the terminal input box cannot be submitted from here; review it in the terminal")
			return
		}
		curDigest := info.digest
		if action == "clear" && expectedText != "" {
			if !info.exactComplete() || info.hasAttachments || !agyDraftMatchesExactWithCols(info.rawDraftLines, expectedText, info.paneCols) {
				*outcome, *reason = "refused", "draft_modified"
				extra := map[string]any{}
				if info.visibleDraft != "" {
					clipped := clip(info.visibleDraft, 200)
					extra["draft"] = clipped
					extra["truncated"] = clipped != info.visibleDraft || !info.complete
					extra["complete"] = info.exactComplete() && clipped == info.visibleDraft
				}
				if curDigest != "" {
					extra["digest"] = curDigest
				}
				writeErrorExtra(w, http.StatusConflict, "draft_modified", "the terminal input was modified; not cleared", extra)
				return
			}
		}
		if action == "clear" && !info.complete {
			*outcome, *reason = "refused", "screen_changed"
			writeError(w, http.StatusConflict, "screen_changed", "the terminal input box has folded lines or attachments; clear it in the terminal")
			return
		}
		if curDigest == "" || (wantDigest != "" && curDigest != wantDigest) {
			*outcome, *reason = "refused", "screen_changed"
			extra := map[string]any{}
			if info.visibleDraft != "" {
				clipped := clip(info.visibleDraft, 200)
				extra["draft"] = clipped
				extra["truncated"] = clipped != info.visibleDraft || !info.complete
				extra["complete"] = info.exactComplete() && clipped == info.visibleDraft
			}
			if curDigest != "" {
				extra["digest"] = curDigest
			}
			writeErrorExtra(w, http.StatusConflict, "screen_changed", "the terminal input changed; review it before acting", extra)
			return
		}
		gate = "abox:" + curDigest

	default:
		*outcome, *reason = "refused", "unsupported"
		writeError(w, http.StatusConflict, "unsupported", "not for this agent")
		return
	}

	keys := []string{"enter"}
	if action == "clear" {
		if agent == "agy" {
			// agy 1.6.1 does NOT clear drafts on Ctrl+C (Ctrl+C twice exits the
			// process) and bare Esc interrupts running turns; use the atomic
			// host-side two-stage non-interrupting clear protocol instead.
			keys = []string{"agy_clear_draft"}
		} else if sess.CurrentPersistence() == "tmux" {
			keys = []string{"C-c"}
		} else {
			keys = []string{"ctrl+c"}
		}
	} else if sess.CurrentPersistence() == "tmux" {
		keys = []string{"Enter"}
	}

	held.Add(1)
	done := held.Done
	if agent == "codex" {
		s.codexPressed(sess, pane)
		defer s.codexPressed(sess, pane)
		done = func() {
			s.codexPressed(sess, pane)
			held.Done()
		}
	} else if agent == "agy" {
		s.agyPressed(sess, pane)
		defer s.agyPressed(sess, pane)
		done = func() {
			s.agyPressed(sess, pane)
			held.Done()
		}
	}
	// AwaitSlot: 0 so a busy connection refuses immediately rather than pressing
	// Enter or Ctrl+C after the user may have edited the input box.
	_, err = s.runGated(ctx, sess, gatedReq{
		Gate:      gate,
		Mode:      sess.CurrentPersistence(),
		Session:   sess.CurrentTmuxSession(),
		Pane:      pane,
		Socket:    socket,
		PID:       pid,
		Start:     start,
		SID:       sid,
		LenSpec:   "keys",
		Keys:      keys,
		Read:      sendLines,
		MaxOut:    sendOut,
		Release:   done,
		AwaitSlot: 0,
		What:      "box_draft",
	})
	var exitErr *sshx.ExitError
	switch {
	case err == nil:
	case errors.Is(err, gw.ErrUnknownResult):
		*outcome, *reason = "unknown", "corrald_unknown_result"
		writeCorraldUnknownResult(w)
		return
	case errors.Is(err, sshx.ErrBusy):
		*outcome, *reason = "refused", "ssh_channels_busy"
		writeSSHChannelsBusy(w)
		return
	case errors.As(err, &exitErr) && exitErr.Status == 10:
		*outcome, *reason = "refused", "screen_changed"
		writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before acting")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 9:
		*outcome, *reason = "refused", "agent_waiting"
		writeError(w, http.StatusConflict, "agent_waiting", "it waits for an answer, or has a dialog open: answer it first")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 11:
		*outcome, *reason = "refused", "cannot_verify"
		writeError(w, http.StatusConflict, "cannot_verify", "the host cannot verify the screen: handle it in the terminal")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 7:
		*outcome, *reason = "refused", "busy"
		writeError(w, http.StatusConflict, "busy", "the pane is busy with another request: try again")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 4:
		*outcome, *reason = "refused", "send_failed"
		writeError(w, http.StatusBadGateway, "send_failed", "nothing could be sent to the pane")
		return
	case errors.As(err, &exitErr) && exitErr.Status == exitCheckFailed:
		*outcome, *reason = "refused", "check_failed"
		writeError(w, http.StatusConflict, "check_failed", "could not verify the agent in this pane; nothing was sent")
		return
	case errors.As(err, &exitErr) && (exitErr.Status == exitCheckFailedTyped || exitErr.Status == exitPartialSent):
		*outcome, *reason = "unknown", "typed_check_failed"
		writeTypedCheckFailed(w, gatedErrorStage(err, nil), "keys were already sent before the agent check failed; check the terminal")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 3:
		*outcome, *reason = "refused", "agent_changed"
		writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this agent")
		return
	case errors.As(err, &exitErr) && exitErr.Status == exitOwnerUnread:
		*outcome, *reason = "refused", "no_screen"
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
	case errors.As(err, &exitErr) && exitErr.Status >= exitOwnerSubagent && exitErr.Status <= exitOwnerLast:
		*outcome = "refused"
		*reason, _, _ = writeOwnerRefusal(w, err)
		return
	default:
		*outcome, *reason = "unknown", "no_answer"
		writeError(w, http.StatusBadGateway, "no_answer", "the host did not answer")
		return
	}
	*outcome = "typed"
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": action})
}

func normDraftCompare(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\u00a0' }), " ")
}

// claudeDraftMatchesExpected verifies that Claude Code's visible input box
// lines strictly match expectedText without folded pastes or extra attachments,
// matching sentEnter's ownership standard (boxSame for plain text, plus
// typedWhole when expectedText itself contains picture paths rendered as
// "[Image #N]").
func claudeDraftMatchesExpected(plain string, ls []string, expectedText string) bool {
	if len(ls) == 0 || strings.TrimSpace(expectedText) == "" {
		return false
	}
	joined := strings.Join(ls, " ")
	if strings.Contains(joined, "[Pasted text #") {
		return false
	}
	if boxSame(ls, expectedText) {
		return true
	}
	return hasPicturePath(expectedText) && typedWhole(plain, expectedText)
}

// codexDraftMatchesExpected verifies that Codex's visible input box text
// strictly matches expectedText without folded pastes or extra attachments,
// matching sentEnter's codexTypedIn(whole=true) ownership standard while also
// supporting short (< sentMark) plain messages.
func codexDraftMatchesExpected(plain, draftText, expectedText string) bool {
	if strings.TrimSpace(draftText) == "" || strings.TrimSpace(expectedText) == "" {
		return false
	}
	if codexPasted.MatchString(squeeze(draftText)) {
		return false
	}
	want := normDraftCompare(expectedText)
	got := normDraftCompare(draftText)
	if want == "" || got == "" {
		return false
	}
	if got == want {
		return true
	}
	return hasPicturePath(expectedText) && codexTypedIn(plain, expectedText, true)
}
