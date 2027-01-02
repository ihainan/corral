package web

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// screenBlocker describes a terminal condition currently blocking normal chat
// messages from the web composer, as read off a pane's ANSI screen.
// Code == "" means the main input box is visible and empty (clear to send).
type screenBlocker struct {
	Code          string `json:"code"`
	Draft         string `json:"draft,omitempty"`
	Digest        string `json:"digest,omitempty"`
	Complete      bool   `json:"complete,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
	Chevron       string `json:"chevron,omitempty"`
	ScreenDigest  string `json:"screen_digest,omitempty"`
	SurveyDigest  string `json:"survey_digest,omitempty"`
	WorkspacePath string `json:"workspace_path,omitempty"`
	TrustDigest   string `json:"trust_digest,omitempty"`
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
	agyBlockerTrustRe      = regexp.MustCompile(`(?i)(?:do you trust the (?:contents of this project|files in this folder)\?|\btrust folder\b)`)
	agyBlockerBotViewRe    = regexp.MustCompile(`(?i)(?:\b(?:read-only trajectory view|use /bots to return)\b|trajectory\s+—\s+)`)
	agyBlockerTranscriptRe = regexp.MustCompile(`(?i)(?:\btranscript\s*·\s*\(\d+[–-]\d+\s+of\s+\d+\s+lines\)|\bctrl\+o\s+to\s+return\b)`)
	agyBlockerSubDetailRe  = regexp.MustCompile(`(?i)(?:\b(?:viewing subagent|esc to return)\b)`)
	agyBlockerAuthRe       = regexp.MustCompile(`(?i)\b(?:Sign in with Google|authentication required|run agy login)\b`)
)

func agySubagentBlockerCode(plain string) string {
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	tail, _ := agyAnchoredTailLines(lines)
	if len(tail) == 0 {
		tail = lines[max(0, len(lines)-30):]
	}
	joined := strings.Join(tail, "\n")
	// Rejoin wrapped 2-line pairs too so narrow-screen wraps classify accurately.
	var sb strings.Builder
	sb.WriteString(joined)
	for i := 0; i+1 < len(tail); i++ {
		a := trimAgyASCIISpace(tail[i])
		b := trimAgyASCIISpace(tail[i+1])
		if a != "" && b != "" {
			sb.WriteByte('\n')
			sb.WriteString(a)
			sb.WriteByte(' ')
			sb.WriteString(b)
		}
	}
	all := sb.String()
	if agyBlockerTranscriptRe.MatchString(all) {
		return "transcript_view"
	}
	if agyBlockerBotViewRe.MatchString(all) {
		return "subagent_view"
	}
	if agyBlockerSubDetailRe.MatchString(all) {
		return "subagent_detail"
	}
	return "subagent_view"
}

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
	if agyBlockerTranscriptRe.MatchString(joined) {
		return "transcript_view"
	}
	if agyBlockerBotViewRe.MatchString(joined) {
		return "subagent_view"
	}
	if agyBlockerSubDetailRe.MatchString(joined) {
		return "subagent_detail"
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
		if _, ok := convo.ParseWorkspaceTrust("codex", norm); ok {
			return screenBlocker{Code: "agent_waiting"}
		}
		if _, ok := convo.ParseStartupUpdatePrompt("codex", norm); ok {
			return screenBlocker{Code: "agent_waiting"}
		}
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
		scrDig := agyScreenDigest16([]byte(norm))
		if sd, _, _, okSurvey := agyDetectFeedbackSurveyFromRaw([]byte(norm), paneCols); okSurvey {
			return screenBlocker{
				Code:         "proactive_feedback",
				SurveyDigest: sd,
				ScreenDigest: sd,
			}
		}
		makeTop := func(top string) screenBlocker {
			if top == "workspace_trust" {
				if ti, okT := convo.ParseAgyWorkspaceTrust(norm); okT {
					return screenBlocker{
						Code:          "workspace_trust",
						WorkspacePath: ti.WorkspacePath,
						TrustDigest:   ti.Digest,
						ScreenDigest:  ti.Digest,
					}
				}
			}
			return screenBlocker{Code: top, ScreenDigest: scrDig}
		}
		switch err := agyIdleInputColorWithCols(norm, paneCols); {
		case err == nil, errors.Is(err, errAgyModePrompt):
			if waiting {
				return screenBlocker{Code: "agent_waiting", ScreenDigest: scrDig}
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
						Code:         "draft",
						Draft:        clipped,
						Digest:       info.digest,
						Complete:     complete,
						Truncated:    truncated,
						Chevron:      chev,
						ScreenDigest: scrDig,
					}
				}
				return screenBlocker{
					Code:         "draft",
					Digest:       info.digest,
					Complete:     false,
					Truncated:    true,
					Chevron:      chev,
					ScreenDigest: scrDig,
				}
			}
			return screenBlocker{Code: "draft", ScreenDigest: scrDig}
		case errors.Is(err, errAgySubagentView):
			return screenBlocker{Code: agySubagentBlockerCode(plain), ScreenDigest: scrDig}
		case errors.Is(err, errAgyPicker):
			if top := agyTopLevelBlocker(plain); top != "" {
				return makeTop(top)
			}
			return screenBlocker{Code: "picker", ScreenDigest: scrDig}
		case errors.Is(err, errAgyAsks):
			if top := agyTopLevelBlocker(plain); top != "" {
				return makeTop(top)
			}
			return screenBlocker{Code: "agent_waiting", ScreenDigest: scrDig}
		default:
			if top := agyTopLevelBlocker(plain); top != "" {
				return makeTop(top)
			}
			return screenBlocker{Code: "no_input", ScreenDigest: scrDig}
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
	var rawOut []byte
	paneCols := 0
	var err error
	tRead := time.Now()
	if agent == "agy" {
		rawOut, paneCols, _, err = s.readAgyColorScreenWithColsOpts(ctx, sess, pane, socket, agyReadScreenOpts{
			Interactive: true,
			AwaitSlot:   2 * time.Second,
			MaxBytes:    512 << 10,
			Release:     held.Done,
		})
	} else {
		screenCmd := convoColorScreenForSession(sess, pane, socket)
		var res sshx.ExecResult
		res, err = sshx.Exec(ctx, sess.Client(), screenCmd, 512<<10, sshx.ExecOptions{Release: held.Done, Interactive: true, AwaitSlot: 2 * time.Second})
		rawOut = res.Out
	}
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
		if agent != "agy" {
			logNoScreenWarn(sess, pane, agent, "ssh_exec", tRead, err)
		}
		*outcome, *reason = "unknown", "no_screen"
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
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
			if !claudeDraftMatchesExpected(scr, expectedText) {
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
		if action == "clear" && expectedText != "" {
			rawDig := boxRawDigest(plain)
			if rawDig == "" {
				*outcome, *reason = "refused", "screen_changed"
				writeError(w, http.StatusConflict, "screen_changed", "the terminal input changed; review it before acting")
				return
			}
			gate = "rawbox:" + rawDig
		} else {
			gate = "box:" + curDigest
		}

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
			codexCols := 0
			if sess.CurrentPersistence() == "herdr" {
				if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok && hp.Cols >= 12 {
					codexCols = hp.Cols
				}
			}
			if !codexDraftMatchesExpected(plain, expectedText, codexCols) {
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

func containsFoldedOrImageToken(s string) bool {
	return strings.Contains(s, "[Image #") ||
		strings.Contains(s, "[Pasted text #") ||
		strings.Contains(s, "[Pasted Content") ||
		codexPasted.MatchString(squeeze(s))
}

func firstTokenRuneLen(s string) int {
	s = strings.TrimLeft(s, " \t")
	if idx := strings.IndexAny(s, " \t"); idx >= 0 {
		return utf8.RuneCountInString(s[:idx])
	}
	return utf8.RuneCountInString(s)
}

// strictDraftLinesMatch compares raw terminal input lines against expectedText
// without collapsing consecutive spaces or flattening explicit short-line
// newlines. Only unambiguous soft wraps near the terminal column width
// (availWidth >= 20, where the next line's leading token could not fit on the
// previous line) may join across physical screen rows; image paths, folded
// pastes, or any whitespace/newline ambiguity fail closed.
func strictDraftLinesMatch(gotLines []string, expectedText string, availWidth int) bool {
	if len(gotLines) == 0 || hasPicturePath(expectedText) {
		return false
	}
	wantNorm := strings.TrimRight(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(expectedText), "\n")
	if strings.TrimSpace(wantNorm) == "" {
		return false
	}
	for _, l := range gotLines {
		if containsFoldedOrImageToken(l) {
			return false
		}
	}
	wantLines := strings.Split(wantNorm, "\n")
	for i := range wantLines {
		wantLines[i] = strings.TrimRight(wantLines[i], " \t")
	}
	// Exact line-for-line verbatim match (handles all single-line and explicit
	// multi-line drafts while preserving consecutive internal spaces).
	if len(gotLines) == len(wantLines) {
		allSame := true
		for i := range gotLines {
			if gotLines[i] != wantLines[i] {
				allSame = false
				break
			}
		}
		if allSame {
			return true
		}
	}
	// Soft-wrap match: only when there are more physical screen rows than
	// logical lines and we know a valid column width (>= 20).
	if len(gotLines) <= len(wantLines) || availWidth < 20 {
		return false
	}
	gi := 0
	for wi, want := range wantLines {
		if gi >= len(gotLines) {
			return false
		}
		acc := gotLines[gi]
		gi++
		for acc != want && gi < len(gotLines) {
			// Remaining screen rows must still cover remaining logical lines.
			if len(gotLines)-gi < len(wantLines)-wi-1 {
				return false
			}
			next := gotLines[gi]
			if next == "" {
				return false
			}
			// Only allow joining if next's leading token could not fit on the
			// previous physical row (proving a soft wrap, never an explicit \n).
			prevLen := utf8.RuneCountInString(gotLines[gi-1])
			nextTok := firstTokenRuneLen(next)
			if prevLen+1+nextTok <= availWidth {
				return false
			}
			if strings.HasPrefix(want, acc+" "+next) {
				acc += " " + next
				gi++
			} else if strings.HasPrefix(want, acc+next) {
				acc += next
				gi++
			} else {
				return false
			}
		}
		if acc != want {
			return false
		}
	}
	return gi == len(gotLines)
}

// claudeBoxRawDraftLines extracts raw visible draft lines from Claude Code's
// bottom input box, preserving internal consecutive spaces and explicit blank
// lines (stripping only the prompt prefix on row 0 and trailing right padding).
func claudeBoxRawDraftLines(scr string) ([]string, int, bool) {
	lines := strings.Split(strings.TrimRight(scr, "\r\n"), "\n")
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
			return nil, 0, false
		}
		var st sgrState
		for j := 0; j < i; j++ {
			st = st.through(lines[j])
		}
		greyed := true
		out := make([]string, 0, end-i)
		for j := i; j < end; j++ {
			l, p := strings.TrimRight(lines[j], "\r"), plain[j]
			if j == i {
				k := strings.Index(l, "❯")
				st = st.through(l[:k])
				l = l[k+len("❯"):]
				p = p[strings.Index(p, "❯")+len("❯"):]
				if strings.HasPrefix(p, "\u00a0") {
					p = p[len("\u00a0"):]
				} else if strings.HasPrefix(p, " ") {
					p = p[1:]
				}
			}
			if _, ok, next := st.greyed(l); ok {
				st = next
			} else {
				greyed = false
				st = st.through(l)
			}
			out = append(out, strings.TrimRight(p, " \t"))
		}
		for len(out) > 0 && out[len(out)-1] == "" {
			out = out[:len(out)-1]
		}
		if greyed || len(out) == 0 {
			return nil, 0, false
		}
		boxWidth := utf8.RuneCountInString(strings.TrimRight(plain[i-1], " \t"))
		availWidth := boxWidth - 2
		if availWidth < 0 {
			availWidth = 0
		}
		return out, availWidth, true
	}
	return nil, 0, false
}

// claudeDraftMatchesExpected strictly verifies that Claude Code's visible input
// box holds expectedText verbatim (preserving internal spaces and explicit
// newlines, rejecting image paths, [Image #N], folded pastes, or edits).
func claudeDraftMatchesExpected(scr, expectedText string) bool {
	gotLines, availWidth, ok := claudeBoxRawDraftLines(scr)
	if !ok {
		return false
	}
	return strictDraftLinesMatch(gotLines, expectedText, availWidth)
}

// codexDraftMatchesExpected strictly verifies that Codex's entire input box
// (including any non-footer lines after a blank line, e.g. newly appended
// paragraphs or [Image #N] tokens) holds expectedText verbatim. paneCols must
// be the real terminal pane column width when known (or 0 when unknown, which
// forbids soft-wrap guessing and requires exact line-for-line equality).
func codexDraftMatchesExpected(plain, expectedText string, paneCols int) bool {
	if strings.Contains(plain, "esc to interrupt") || strings.Contains(plain, "Browsing transcript") {
		return false
	}
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	at, foot, footed, ok := codexInputSpan(lines)
	if !ok {
		return false
	}
	// Reject ANY image or folded-paste token anywhere in lines[at:end] BEFORE
	// footer classification so codexFooter can never swallow lines like
	// "? for shortcuts  [Image #1]".
	for i := at; i < end; i++ {
		if containsFoldedOrImageToken(lines[i]) {
			return false
		}
	}
	contentEnd := foot
	if footed {
		// Check EVERY non-empty line in the trailing block after the blank line:
		// only confirmed Codex footer lines (codexFooter) may be excluded. Any
		// unrecognized text after a blank line counts as draft content so
		// clearing can NEVER wipe appended paragraphs.
		allKnownFooter := true
		for i := foot; i < end; i++ {
			t := strings.TrimSpace(lines[i])
			if t == "" {
				continue
			}
			if !codexFooter.MatchString(t) {
				allKnownFooter = false
				break
			}
		}
		if !allKnownFooter {
			contentEnd = end
		}
	}
	gotLines := make([]string, 0, contentEnd-at)
	for i := at; i < contentEnd; i++ {
		l := strings.TrimRight(lines[i], " \t")
		if i == at {
			l = strings.TrimPrefix(l, "›")
			l = strings.TrimPrefix(l, " ")
		} else if strings.HasPrefix(l, "  ") {
			l = l[2:]
		}
		gotLines = append(gotLines, l)
	}
	for len(gotLines) > 0 && gotLines[len(gotLines)-1] == "" {
		gotLines = gotLines[:len(gotLines)-1]
	}
	if len(gotLines) == 0 || codexEmptyInput(strings.TrimSpace(strings.Join(gotLines, " "))) {
		return false
	}
	availWidth := 0
	if paneCols > 2 {
		availWidth = paneCols - 2
	}
	return strictDraftLinesMatch(gotLines, expectedText, availWidth)
}
