package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// startupActionPollInterval controls the polling cadence for gateway-driven
// startup workspace-trust and update-skip actions (overridable in tests).
var startupActionPollInterval = 100 * time.Millisecond

// flexInt64 unmarshals either a JSON integer (12345), a decimal string
// ("12345"), empty string (""), or null into an int64 so new endpoints accept
// both string and numeric process start times.
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" || s == `""` {
		*f = 0
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		unq, err := strconv.Unquote(s)
		if err != nil {
			return err
		}
		unq = strings.TrimSpace(unq)
		if unq == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(unq, 10, 64)
		if err != nil {
			return err
		}
		*f = flexInt64(v)
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	*f = flexInt64(v)
	return nil
}

type agyDismissSurveyReq struct {
	Pane          string    `json:"pane"`
	PID           int64     `json:"pid"`
	Start         flexInt64 `json:"start"`
	ClaudeSession string    `json:"claude_session"`
	Session       string    `json:"session"`
	SurveyDigest  string    `json:"survey_digest"`
	Choice        string    `json:"choice,omitempty"`
}

type agyTrustReq struct {
	Pane          string    `json:"pane"`
	PID           int64     `json:"pid"`
	Start         flexInt64 `json:"start"`
	ClaudeSession string    `json:"claude_session"`
	Session       string    `json:"session"`
	WorkspacePath string    `json:"workspace_path"`
	TrustDigest   string    `json:"trust_digest"`
	Action        string    `json:"action"`
}

type startupSkipUpdateReq struct {
	Pane          string    `json:"pane"`
	PID           int64     `json:"pid"`
	Start         flexInt64 `json:"start"`
	ClaudeSession string    `json:"claude_session"`
	Session       string    `json:"session"`
	UpdateDigest  string    `json:"update_digest"`
}

func (s *Server) herdrActionSocket(sess *term.Session) string {
	if s == nil || sess == nil {
		return ""
	}
	if sock := s.herdrSocks.get(sess.ID); sock != "" {
		return sock
	}
	return sess.BoundHerdrSock()
}

func agyReqSID(claudeSess, sess string) string {
	if s := strings.TrimSpace(claudeSess); s != "" {
		return s
	}
	return strings.TrimSpace(sess)
}

func (s *Server) locateAgyActionFront(ctx context.Context, sess *term.Session, pane, socket string, wantPID, wantStart int64, wantSID string) (*convoProc, int, string, string) {
	return s.locateStartupActionFront(ctx, sess, pane, socket, wantPID, wantStart, wantSID, map[string]bool{"agy": true})
}

func (s *Server) locateStartupActionFront(ctx context.Context, sess *term.Session, pane, socket string, wantPID, wantStart int64, wantSID string, allowedAgents map[string]bool) (*convoProc, int, string, string) {
	if wantPID <= 0 || wantStart <= 0 {
		return nil, http.StatusBadRequest, "bad_request", "pid and start are required"
	}
	tmuxTarget := ""
	if sess.CurrentPersistence() == "tmux" {
		tmuxTarget = pane
		s.ensureTmuxTarget(ctx, sess)
	}
	tmuxName := sess.CurrentTmuxSession()
	boundID := sess.CurrentTmuxSessionID()
	boundSrv, boundSock := sess.CurrentTmuxServerIdentity()
	if boundSock == "" || !isValidTmuxSocket(boundSock) {
		boundSock = tmuxSocketOf(sess)
	}

	probeHerdrFront := func() (*convoProc, bool) {
		if sess.CurrentPersistence() != "herdr" || socket == "" {
			return nil, false
		}
		probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, wantSID, 64)
		if !probed || probe.noProc {
			return nil, false
		}
		if allowedAgents["claude"] && probe.fgClaudeCount <= 1 && probe.otherFGAgent == "" {
			for _, c := range []*convoProc{probe.fgClaude, probe.fgClaudeNoSess} {
				if c != nil && c.fg && c.pid == wantPID && c.start == wantStart {
					cp := *c
					return &cp, true
				}
			}
		}
		if ag := canonicalAgentKind(probe.otherFGAgent); allowedAgents[ag] && probe.fgClaude == nil && probe.fgClaudeNoSess == nil && probe.otherFGPID == wantPID && probe.otherFGStart == wantStart {
			return &convoProc{
				pid:         probe.otherFGPID,
				start:       probe.otherFGStart,
				fg:          true,
				agent:       ag,
				herdrPane:   pane,
				herdrSocket: socket,
			}, true
		}
		return nil, true
	}

	var out []byte
	var err error
	usedCorrald := false
	if cl, ok := s.CorraldClient(sess.OwnerID, sess.HostID, "agent.locate"); ok && cl != nil && !cl.Closed() {
		lp := proto.AgentLocateParams{
			Mode:     sess.CurrentPersistence(),
			TmuxName: tmuxName,
			TmuxPane: tmuxTarget,
		}
		if sess.CurrentPersistence() == "tmux" {
			lp.TmuxSessionID = boundID
			lp.TmuxServerPID = boundSrv
			if boundSock != "" && !isDefaultTmuxSocketPath(boundSock) {
				lp.TmuxSocket = boundSock
			}
		}
		if locOut, lerr := cl.Locate(ctx, lp); lerr == nil && len(locOut) > 0 {
			out = locOut
			usedCorrald = true
		}
	}
	var front *convoProc
	if !usedCorrald {
		notifyTimingMu.RLock()
		hasProbeHook := herdrReplyProbeHook != nil
		notifyTimingMu.RUnlock()
		if hasProbeHook && sess.CurrentPersistence() == "herdr" && socket != "" {
			if pf, probed := probeHerdrFront(); probed {
				front = pf
			}
		}
		if front == nil {
			locCmd := convoLocateCommand(sess.CurrentPersistence(), tmuxName, tmuxTarget)
			if sess.CurrentPersistence() == "tmux" {
				locCmd = convoLocateTmuxWithIdentity(tmuxName, boundID, boundSrv, boundSock, tmuxTarget)
			}
			lr, lerr := sshx.Exec(ctx, sess.Client(), locCmd, convoLocateMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			out, err = lr.Out, lerr
			if errors.Is(err, sshx.ErrBusy) {
				return nil, http.StatusTooManyRequests, "ssh_channels_busy", "host is busy"
			}
			if err != nil {
				if hasProbeHook && sess.CurrentPersistence() == "herdr" && socket != "" {
					return nil, http.StatusConflict, "agent_changed", "that pane no longer runs the requested agent process"
				}
				return nil, http.StatusBadGateway, "host_error", "the host did not answer"
			}
		}
	}
	if front == nil {
		l := parseConvoLocate(string(out))
		if !l.noProc {
			s.recordLocatedProcs(sess, l, true, "", time.Now())
		}
		if sess.CurrentPersistence() == "tmux" && pane != "" && l.paneOther {
			return nil, http.StatusForbidden, "pane_not_in_session", "pane does not belong to this tmux session"
		}
		if sess.CurrentPersistence() == "tmux" && pane != "" && l.paneMissing {
			s.revokeTmuxPaneMoved(sess, pane)
			return nil, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session"
		}
		front = pickConvoProc(l.procs, sess.CurrentPersistence(), pane, socket, l.tmuxPID, l.paneTTY, s.herdrWantSID(sess, pane))
		// On herdr, startup Claude (before ~/.claude/sessions/<pid>.json exists)
		// is not emitted by convoLocateCommand; fall back to runHerdrClaudeProbe
		// which strictly verifies foreground Claude/Codex/Agy /proc identity.
		if (front == nil || !allowedAgents[front.agent] || !front.fg || front.pid != wantPID || front.start != wantStart) &&
			sess.CurrentPersistence() == "herdr" && socket != "" {
			if pf, probed := probeHerdrFront(); probed && pf != nil {
				front = pf
			}
		}
	}
	if front == nil || !allowedAgents[front.agent] {
		return nil, http.StatusConflict, "agent_changed", "that pane no longer runs the requested agent"
	}
	if !front.fg {
		return nil, http.StatusConflict, "agent_changed", "the agent is not in front in its pane"
	}
	if front.pid != wantPID || front.start <= 0 || front.start != wantStart {
		return nil, http.StatusConflict, "agent_changed", "that pane no longer runs the requested agent process"
	}
	if realWant := normalizeRealSID(wantSID); realWant != "" {
		if realFront := normalizeRealSID(front.sid); realFront != "" && realFront != realWant {
			return nil, http.StatusConflict, "agent_changed", "that pane is running a different agent conversation"
		}
	}
	return front, 0, "", ""
}

func (s *Server) readStartupPromptScreen(ctx context.Context, sess *term.Session, pane, socket string) (string, error) {
	if sess.CurrentPersistence() == "herdr" {
		c, err := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
		if err != nil {
			return "", err
		}
		full, _, _, _, rerr := paneScreenFullFor(ctx, c, pane, false)
		_ = c.Close()
		return full, rerr
	}
	raw, err := s.execConvoColorScreen(ctx, sess, pane, socket)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func tmuxStartupKeyCommand(sess *term.Session, pane, tmuxKey string) string {
	id := tmuxTargetOf(sess)
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
pane=$1 sidwant=$2 pidwant=$3 tsock=$4 key=$5
` + tmuxCheckPaneSh + `
check_tmux_pane || exit 22
tcmd send-keys -t "$pane" "$key" 9>&- || exit 6`
	return "sh -c " + sshx.QuoteShell(script) + " corral " +
		sshx.QuoteShell(pane) + " " +
		sshx.QuoteShell(id.SessionID) + " " +
		sshx.QuoteShell(id.ServerPID) + " " +
		sshx.QuoteShell(id.SocketPath) + " " +
		sshx.QuoteShell(tmuxKey)
}

func (s *Server) sendStartupPromptKey(ctx context.Context, sess *term.Session, pane, socket, herdrKey, tmuxKey string) error {
	switch herdrKey {
	case "esc":
		if tmuxKey != "Escape" {
			return errors.New("invalid startup key")
		}
	case "up":
		if tmuxKey != "Up" {
			return errors.New("invalid startup key")
		}
	case "down":
		if tmuxKey != "Down" {
			return errors.New("invalid startup key")
		}
	case "enter":
		if tmuxKey != "Enter" {
			return errors.New("invalid startup key")
		}
	default:
		return errors.New("invalid startup key")
	}
	if sess.CurrentPersistence() == "herdr" {
		c, err := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
		if err != nil {
			return err
		}
		serr := c.SendKeys(ctx, pane, []string{herdrKey})
		_ = c.Close()
		return serr
	}
	s.ensureTmuxTarget(ctx, sess)
	_, err := sshx.Exec(ctx, sess.Client(), tmuxStartupKeyCommand(sess, pane, tmuxKey), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	return err
}

func sleepStartupPoll(ctx context.Context) bool {
	if startupActionPollInterval <= 0 {
		return ctx.Err() == nil
	}
	tm := time.NewTimer(startupActionPollInterval)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-tm.C:
		return true
	}
}

// agyUnescapeRawJSONFragment lightly unescapes common JSON string escapes in a
// truncated JSONL fragment so a giant (>64 KiB / >512 KiB) PLANNER_RESPONSE
// line truncated at the start of the tail window still cannot evade survey
// anti-echo detection.
var agyRawJSONUnescaper = strings.NewReplacer(
	`\\`, `\`,
	`\"`, `"`,
	`\n`, "\n",
	`\r`, "\r",
	`\t`, "\t",
	`\u0027`, "'",
	`\u0027`, "'",
	`\u003e`, ">",
	`\u003c`, "<",
	`\/`, "/",
)

// agyTranscriptContainsSurveyEcho reports whether recent assistant output in
// agy's transcript_full.jsonl verbatim echoes the ProactiveFeedbackModel survey
// lines, so Corral fails closed rather than treating assistant-quoted survey
// text as a real interactive survey prompt.
func agyTranscriptContainsSurveyEcho(tail []byte) bool {
	if len(tail) == 0 {
		return false
	}
	const maxInspect = 512 << 10
	if len(tail) > maxInspect {
		tail = tail[len(tail)-maxInspect:]
	}
	var assistantText strings.Builder
	for _, rawLine := range bytes.Split(tail, []byte{'\n'}) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(line, &obj); err != nil {
			// Truncated JSONL fragment (e.g. tail cut inside a huge
			// PLANNER_RESPONSE line): fail-closed by unescaping raw text and
			// scanning it directly rather than silently skipping it.
			assistantText.WriteString(agyRawJSONUnescaper.Replace(string(line)))
			assistantText.WriteByte('\n')
			continue
		}
		if isAgyAssistantTranscriptRow(obj) {
			collectAgyRowStrings(obj, &assistantText)
		}
	}
	sq := agySurveySqueeze(assistantText.String())
	if sq == "" {
		return false
	}
	return strings.Contains(sq, "how'sthecliexperiencesofar?") && strings.Contains(sq, "[1]good[2]fine[3]bad[0]skip")
}

func isAgyAssistantTranscriptRow(obj map[string]any) bool {
	if t, ok := obj["type"].(string); ok {
		tl := strings.ToLower(t)
		if strings.Contains(tl, "planner") || strings.Contains(tl, "assistant") || strings.Contains(tl, "model") || strings.Contains(tl, "response") {
			return true
		}
	}
	if r, ok := obj["role"].(string); ok {
		rl := strings.ToLower(r)
		if rl == "assistant" || rl == "model" {
			return true
		}
	}
	if _, ok := obj["plannerResponse"]; ok {
		return true
	}
	if _, ok := obj["planner_response"]; ok {
		return true
	}
	return false
}

func collectAgyRowStrings(v any, out *strings.Builder) {
	switch x := v.(type) {
	case string:
		out.WriteString(x)
		out.WriteByte('\n')
	case []any:
		for _, elem := range x {
			collectAgyRowStrings(elem, out)
		}
	case map[string]any:
		for _, val := range x {
			collectAgyRowStrings(val, out)
		}
	}
}

// autoSkipAgySurveyPollInterval controls the polling delay after auto-skipping
// ProactiveFeedbackModel before a send, model/effort switch, or mode switch
// (overridable in tests).
var autoSkipAgySurveyPollInterval = 120 * time.Millisecond

// autoSkipAgySurveyIfPresent checks whether rawAnsi currently displays
// Antigravity CLI's ProactiveFeedbackModel survey. When safe (passing the exact
// same transcript_full.jsonl anti-echo verification as
// apiConversationAgyDismissSurvey), it submits "0" via the host-side
// asurvey:<16-hex> gate and polls until the survey disappears and PromptModel
// returns, so user actions proceed without bouncing to 409 proactive_feedback.
func (s *Server) autoSkipAgySurveyIfPresent(
	ctx context.Context,
	sess *term.Session,
	pane, socket string,
	pid, start int64,
	sid, logPath string,
	rawAnsi []byte,
	paneCols int,
	ended *sync.WaitGroup,
) (newRaw []byte, newCols int, skipped bool) {
	sd, _, hasAssistantAbove, okSurvey := agyDetectFeedbackSurveyFromRaw(rawAnsi, paneCols)
	if !okSurvey {
		return rawAnsi, paneCols, false
	}
	sidOrZero := strings.TrimSpace(sid)
	resolvedLog := strings.TrimSpace(logPath)
	hasHistory := normalizeRealSID(sidOrZero) != ""
	if hasAssistantAbove || hasHistory || resolvedLog != "" {
		if resolvedLog == "" {
			front, st, _, _ := s.locateAgyActionFront(ctx, sess, pane, socket, pid, start, sidOrZero)
			if st != 0 || front == nil || strings.TrimSpace(front.log) == "" {
				return rawAnsi, paneCols, false
			}
			resolvedLog = strings.TrimSpace(front.log)
			if normalizeRealSID(sidOrZero) == "" && strings.TrimSpace(front.sid) != "" {
				sidOrZero = strings.TrimSpace(front.sid)
			}
		}
		tail, okTail := s.readAgyTranscriptTailBytes(ctx, sess, resolvedLog)
		if !okTail || agyTranscriptContainsSurveyEcho(tail) {
			return rawAnsi, paneCols, false
		}
	}
	if sidOrZero == "" {
		sidOrZero = convoNoSession
	}
	var releaseFn func()
	if ended != nil {
		ended.Add(1)
		releaseFn = ended.Done
	}
	s.agyPressed(sess, pane)
	defer s.agyPressed(sess, pane)
	_, gerr := s.runGated(ctx, sess, gatedReq{
		Gate:      "asurvey:" + sd,
		Mode:      sess.CurrentPersistence(),
		Session:   sess.CurrentTmuxSession(),
		Pane:      pane,
		Socket:    socket,
		PID:       pid,
		Start:     start,
		SID:       sidOrZero,
		LenSpec:   "keys",
		Keys:      []string{"0"},
		Read:      0,
		MaxOut:    16 << 10,
		Release:   releaseFn,
		AwaitSlot: pressSlotWait("send"),
		What:      "agy_auto_skip_survey",
		Agent:     "agy",
	})
	if gerr != nil {
		return rawAnsi, paneCols, false
	}
	s.notePaneInput(sess.ID, pane)

	var lastNonSurvey []byte
	lastNonSurveyCols := paneCols
	for i := 0; i < 5; i++ {
		if i > 0 && autoSkipAgySurveyPollInterval > 0 {
			tm := time.NewTimer(autoSkipAgySurveyPollInterval)
			select {
			case <-ctx.Done():
				tm.Stop()
				return rawAnsi, paneCols, false
			case <-tm.C:
			}
		}
		sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
		clean, cols, _, rerr := s.readAgyColorScreenWithCols(sctx, sess, pane, socket)
		scancel()
		if rerr != nil {
			continue
		}
		if _, _, _, stillSurvey := agyDetectFeedbackSurveyFromRaw(clean, cols); stillSurvey {
			continue
		}
		lastNonSurvey = clean
		lastNonSurveyCols = cols
		if _, boxed := agyBoxInspectWithCols(clean, cols); boxed {
			return clean, cols, true
		}
	}
	if len(lastNonSurvey) > 0 {
		return lastNonSurvey, lastNonSurveyCols, true
	}
	return rawAnsi, paneCols, false
}

// POST /api/sessions/{id}/conversation/agy-dismiss-survey
// Explicitly submits a choice ("1" Good / "2" Fine / "3" Bad / "0" Skip;
// empty defaults to "0") on Antigravity CLI's ProactiveFeedbackModel survey
// via the asurvey:<16-hex> gate (after foreground, double-read, upward
// anti-quote, transcript anti-echo, and non-approval checks).
func (s *Server) apiConversationAgyDismissSurvey(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var req agyDismissSurveyReq
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	if sess.CurrentPersistence() != "herdr" && sess.CurrentPersistence() != "tmux" {
		writeError(w, http.StatusConflict, "unsupported", "only in tmux and herdr sessions")
		return
	}
	if (sess.CurrentPersistence() == "herdr" && !herdrPane.MatchString(req.Pane)) || (sess.CurrentPersistence() == "tmux" && !tmuxPane.MatchString(req.Pane)) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid pane")
		return
	}
	if !hex16Digest.MatchString(req.SurveyDigest) {
		writeError(w, http.StatusBadRequest, "bad_request", "survey_digest must be 16 lowercase hex characters")
		return
	}
	if req.PID <= 0 || int64(req.Start) <= 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "pid and start are required")
		return
	}
	choice := strings.TrimSpace(req.Choice)
	if choice == "" {
		choice = "0"
	}
	if choice != "0" && choice != "1" && choice != "2" && choice != "3" {
		writeError(w, http.StatusBadRequest, "bad_request", "choice must be 0, 1, 2, or 3")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	lock, err := s.replies.lock(ctx, s.convoReplyKey(sess, req.Pane))
	if err != nil {
		writeError(w, http.StatusTooManyRequests, "busy", "an earlier answer to this pane is still under way")
		return
	}
	var unlockOnce sync.Once
	unlockAnswer := func() { unlockOnce.Do(func() { s.replies.unlock(lock) }) }
	turn, tok := convoSending.take(ctx, convoTurnKey(sess.ID, req.Pane))
	if !tok {
		unlockAnswer()
		writeError(w, http.StatusTooManyRequests, "busy", "another message to this agent is still being sent")
		return
	}
	var ended sync.WaitGroup
	defer func() {
		go func() {
			ended.Wait()
			turn()
			unlockAnswer()
		}()
	}()

	socket := s.herdrActionSocket(sess)
	wantSID := agyReqSID(req.ClaudeSession, req.Session)
	front, status, code, msg := s.locateAgyActionFront(ctx, sess, req.Pane, socket, req.PID, int64(req.Start), wantSID)
	if status != 0 {
		if code == "ssh_channels_busy" {
			writeSSHChannelsBusy(w)
		} else {
			writeError(w, status, code, msg)
		}
		return
	}

	cleanOut, paneCols, _, serr := s.readAgyColorScreenWithCols(ctx, sess, req.Pane, socket)
	if serr != nil {
		if isPaneMovedExit(serr) {
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if errors.Is(serr, sshx.ErrBusy) {
			writeSSHChannelsBusy(w)
			return
		}
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
	}
	sd, _, hasAssistantAbove, okSurvey := agyDetectFeedbackSurveyFromRaw(cleanOut, paneCols)
	if !okSurvey {
		writeError(w, http.StatusConflict, "screen_changed", "the experience survey is no longer displayed or changed; refresh before retrying")
		return
	}

	// Gateway-side transcript_full.jsonl anti-echo check:
	// If the session already has conversation history or any "● " assistant
	// output appears above the survey, require readable transcript_full.jsonl
	// and verify recent assistant output does not verbatim echo the survey.
	// Newly started sessions with no log and no "● " lines above have no echo risk.
	hasHistory := normalizeRealSID(front.sid) != ""
	if hasAssistantAbove || hasHistory || strings.TrimSpace(front.log) != "" {
		logPath := strings.TrimSpace(front.log)
		if logPath == "" {
			writeError(w, http.StatusConflict, "cannot_verify", "cannot verify transcript for survey anti-echo; skip in the terminal")
			return
		}
		tail, okTail := s.readAgyTranscriptTailBytes(ctx, sess, logPath)
		if !okTail {
			writeError(w, http.StatusConflict, "cannot_verify", "cannot read transcript for survey anti-echo; skip in the terminal")
			return
		}
		if agyTranscriptContainsSurveyEcho(tail) {
			writeError(w, http.StatusConflict, "cannot_verify", "assistant output echoes the survey text; skip in the terminal")
			return
		}
	}

	sid := front.sid
	if sid == "" {
		sid = convoNoSession
	}
	ended.Add(1)
	s.agyPressed(sess, req.Pane)
	defer s.agyPressed(sess, req.Pane)
	_, gerr := s.runGated(ctx, sess, gatedReq{
		Gate:      "asurvey:" + sd,
		Mode:      sess.CurrentPersistence(),
		Session:   sess.CurrentTmuxSession(),
		Pane:      req.Pane,
		Socket:    socket,
		PID:       front.pid,
		Start:     front.start,
		SID:       sid,
		LenSpec:   "keys",
		Keys:      []string{choice},
		Read:      0,
		MaxOut:    16 << 10,
		Release:   ended.Done,
		AwaitSlot: 0,
		What:      "agy_dismiss_survey",
		Agent:     "agy",
	})
	var exitErr *sshx.ExitError
	switch {
	case gerr == nil:
		s.notePaneInput(sess.ID, req.Pane)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "choice": choice})
	case errors.Is(gerr, gw.ErrUnknownResult):
		writeCorraldUnknownResult(w)
	case errors.Is(gerr, sshx.ErrBusy):
		writeSSHChannelsBusy(w)
	case errors.As(gerr, &exitErr) && exitErr.Status == exitTmuxPaneMoved:
		writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
	case errors.As(gerr, &exitErr) && exitErr.Status == 3:
		writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs Antigravity CLI")
	case errors.As(gerr, &exitErr) && (exitErr.Status == 9 || exitErr.Status == 10):
		writeError(w, http.StatusConflict, "screen_changed", "the screen changed before skipping the survey; nothing was sent")
	case errors.As(gerr, &exitErr) && exitErr.Status == 7:
		writeError(w, http.StatusTooManyRequests, "busy", "the host is still answering earlier requests")
	default:
		writeError(w, http.StatusConflict, "cannot_verify", "could not verify survey dismissal; check the terminal")
	}
}

// POST /api/sessions/{id}/conversation/agy-trust
// Explicitly confirms ("trust") or declines ("exit") Antigravity CLI's
// WorkspaceTrustModel startup prompt via the atrust:<16-hex>:<action> gate.
// Strictly uses Esc (exit) or Up/Enter (trust) — never sends digits '1'/'2'.
func (s *Server) apiConversationAgyTrust(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var req agyTrustReq
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	if sess.CurrentPersistence() != "herdr" && sess.CurrentPersistence() != "tmux" {
		writeError(w, http.StatusConflict, "unsupported", "only in tmux and herdr sessions")
		return
	}
	if (sess.CurrentPersistence() == "herdr" && !herdrPane.MatchString(req.Pane)) || (sess.CurrentPersistence() == "tmux" && !tmuxPane.MatchString(req.Pane)) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid pane")
		return
	}
	if req.Action != "trust" && req.Action != "exit" {
		writeError(w, http.StatusBadRequest, "bad_request", "action must be trust or exit")
		return
	}
	if !hex16Digest.MatchString(req.TrustDigest) || strings.TrimSpace(req.WorkspacePath) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "workspace_path and 16-hex trust_digest are required")
		return
	}
	if req.PID <= 0 || int64(req.Start) <= 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "pid and start are required")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	lock, err := s.replies.lock(ctx, s.convoReplyKey(sess, req.Pane))
	if err != nil {
		writeError(w, http.StatusTooManyRequests, "busy", "an earlier answer to this pane is still under way")
		return
	}
	var unlockOnce sync.Once
	unlockAnswer := func() { unlockOnce.Do(func() { s.replies.unlock(lock) }) }
	turn, tok := convoSending.take(ctx, convoTurnKey(sess.ID, req.Pane))
	if !tok {
		unlockAnswer()
		writeError(w, http.StatusTooManyRequests, "busy", "another message to this agent is still being sent")
		return
	}
	var ended sync.WaitGroup
	defer func() {
		go func() {
			ended.Wait()
			turn()
			unlockAnswer()
		}()
	}()

	socket := s.herdrActionSocket(sess)
	wantSID := agyReqSID(req.ClaudeSession, req.Session)
	allowedTrustAgents := map[string]bool{"agy": true, "claude": true, "codex": true}
	front, status, code, msg := s.locateStartupActionFront(ctx, sess, req.Pane, socket, req.PID, int64(req.Start), wantSID, allowedTrustAgents)
	if status != 0 {
		if code == "ssh_channels_busy" {
			writeSSHChannelsBusy(w)
		} else {
			writeError(w, status, code, msg)
		}
		return
	}

	if front.agent == "agy" {
		cleanOut, _, _, serr := s.readAgyColorScreenWithCols(ctx, sess, req.Pane, socket)
		if serr != nil {
			if isPaneMovedExit(serr) {
				writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
				return
			}
			if errors.Is(serr, sshx.ErrBusy) {
				writeSSHChannelsBusy(w)
				return
			}
			writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
			return
		}
		trustInfo, okTrust := convo.ParseAgyWorkspaceTrust(string(cleanOut))
		if !okTrust || trustInfo.WorkspacePath != req.WorkspacePath || trustInfo.Digest != req.TrustDigest {
			writeError(w, http.StatusConflict, "screen_changed", "the workspace trust prompt changed or no longer matches; refresh before confirming")
			return
		}

		sid := front.sid
		if sid == "" {
			sid = convoNoSession
		}
		ended.Add(1)
		s.agyPressed(sess, req.Pane)
		defer s.agyPressed(sess, req.Pane)
		_, gerr := s.runGated(ctx, sess, gatedReq{
			Gate:      "atrust:" + req.TrustDigest + ":" + req.Action,
			Mode:      sess.CurrentPersistence(),
			Session:   sess.CurrentTmuxSession(),
			Pane:      req.Pane,
			Socket:    socket,
			PID:       front.pid,
			Start:     front.start,
			SID:       sid,
			LenSpec:   "keys",
			Keys:      []string{},
			Read:      0,
			MaxOut:    16 << 10,
			Release:   ended.Done,
			AwaitSlot: 0,
			What:      "agy_trust",
			Agent:     "agy",
		})
		var exitErr *sshx.ExitError
		switch {
		case gerr == nil:
			s.notePaneInput(sess.ID, req.Pane)
			s.convoRelocNow(sess, req.Pane)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": req.Action})
		case errors.Is(gerr, gw.ErrUnknownResult):
			writeCorraldUnknownResult(w)
		case errors.Is(gerr, sshx.ErrBusy):
			writeSSHChannelsBusy(w)
		case errors.As(gerr, &exitErr) && exitErr.Status == exitTmuxPaneMoved:
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
		case errors.As(gerr, &exitErr) && exitErr.Status == 3:
			writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs Antigravity CLI")
		case errors.As(gerr, &exitErr) && (exitErr.Status == 9 || exitErr.Status == 10):
			writeError(w, http.StatusConflict, "screen_changed", "the workspace trust prompt changed before confirming; nothing was sent")
		case errors.As(gerr, &exitErr) && exitErr.Status == exitPartialSent:
			writeError(w, http.StatusConflict, "partial_sent", "selection moved before confirmation completed; check the terminal")
		case errors.As(gerr, &exitErr) && exitErr.Status == 7:
			writeError(w, http.StatusTooManyRequests, "busy", "the host is still answering earlier requests")
		default:
			writeError(w, http.StatusConflict, "cannot_verify", "could not verify workspace trust confirmation; check the terminal")
		}
		return
	}

	// Claude Code / Codex startup workspace trust confirmation (gateway-verified).
	// Startup workspace trust only occurs before an active conversation log exists.
	if normalizeRealSID(front.sid) != "" && strings.TrimSpace(front.log) != "" {
		writeError(w, http.StatusConflict, "screen_changed", "workspace trust can only be confirmed at startup before an active conversation log exists")
		return
	}
	scr, serr := s.readStartupPromptScreen(ctx, sess, req.Pane, socket)
	if serr != nil {
		if isPaneMovedExit(serr) {
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if errors.Is(serr, sshx.ErrBusy) {
			writeSSHChannelsBusy(w)
			return
		}
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
	}
	trustInfo, okTrust := convo.ParseWorkspaceTrust(front.agent, scr)
	if !okTrust || trustInfo.WorkspacePath != req.WorkspacePath || trustInfo.Digest != req.TrustDigest {
		writeError(w, http.StatusConflict, "screen_changed", "the workspace trust prompt changed or no longer matches; refresh before confirming")
		return
	}

	agentOnly := map[string]bool{front.agent: true}
	if req.Action == "exit" {
		if _, st, cd, ms := s.locateStartupActionFront(ctx, sess, req.Pane, socket, req.PID, int64(req.Start), wantSID, agentOnly); st != 0 {
			if cd == "ssh_channels_busy" {
				writeSSHChannelsBusy(w)
			} else {
				writeError(w, st, cd, ms)
			}
			return
		}
		if kerr := s.sendStartupPromptKey(ctx, sess, req.Pane, socket, "esc", "Escape"); kerr != nil {
			if isPaneMovedExit(kerr) {
				writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
				return
			}
			if errors.Is(kerr, sshx.ErrBusy) {
				writeSSHChannelsBusy(w)
				return
			}
			writeError(w, http.StatusBadGateway, "send_failed", "could not send key to pane")
			return
		}
		cleared := false
		for i := 0; i < 8; i++ {
			if !sleepStartupPoll(ctx) {
				break
			}
			nextScr, rerr := s.readStartupPromptScreen(ctx, sess, req.Pane, socket)
			if rerr != nil {
				continue
			}
			nextInfo, stillTrust := convo.ParseWorkspaceTrust(front.agent, nextScr)
			if !stillTrust || nextInfo.Digest != req.TrustDigest {
				cleared = true
				break
			}
		}
		s.notePaneInput(sess.ID, req.Pane)
		if front.agent == "codex" {
			s.codexPressed(sess, req.Pane)
		}
		s.convoRelocNow(sess, req.Pane)
		if !cleared {
			writeError(w, http.StatusConflict, "cannot_verify", "could not verify workspace trust exit; check the terminal")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": req.Action})
		return
	}

	// req.Action == "trust": navigate cursor to TrustRow if needed, re-verify
	// foreground process + trust digest, then send Enter and poll for clear.
	movedAny := false
	for step := 0; step < 2 && trustInfo.SelectedRow != trustInfo.TrustRow; step++ {
		dirHerdr, dirTmux := "down", "Down"
		if trustInfo.TrustRow < trustInfo.SelectedRow {
			dirHerdr, dirTmux = "up", "Up"
		}
		if kerr := s.sendStartupPromptKey(ctx, sess, req.Pane, socket, dirHerdr, dirTmux); kerr != nil {
			if isPaneMovedExit(kerr) {
				writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
				return
			}
			if errors.Is(kerr, sshx.ErrBusy) {
				writeSSHChannelsBusy(w)
				return
			}
			if movedAny {
				writeError(w, http.StatusConflict, "partial_sent", "selection moved before confirmation completed; check the terminal")
				return
			}
			writeError(w, http.StatusBadGateway, "send_failed", "could not send key to pane")
			return
		}
		movedAny = true
		landed := false
		for i := 0; i < 5; i++ {
			if !sleepStartupPoll(ctx) {
				break
			}
			nextScr, rerr := s.readStartupPromptScreen(ctx, sess, req.Pane, socket)
			if rerr != nil {
				continue
			}
			nextInfo, stillTrust := convo.ParseWorkspaceTrust(front.agent, nextScr)
			if !stillTrust || nextInfo.Digest != req.TrustDigest || nextInfo.WorkspacePath != req.WorkspacePath {
				writeError(w, http.StatusConflict, "partial_sent", "the workspace trust prompt changed before confirming; check the terminal")
				return
			}
			if nextInfo.SelectedRow != trustInfo.SelectedRow {
				trustInfo = nextInfo
				if trustInfo.SelectedRow == trustInfo.TrustRow {
					landed = true
				}
				break
			}
		}
		if landed {
			break
		}
	}
	if trustInfo.SelectedRow != trustInfo.TrustRow {
		writeError(w, http.StatusConflict, "partial_sent", "selection did not reach the trust option; check the terminal")
		return
	}
	if _, st, cd, ms := s.locateStartupActionFront(ctx, sess, req.Pane, socket, req.PID, int64(req.Start), wantSID, agentOnly); st != 0 {
		if movedAny {
			writeError(w, http.StatusConflict, "partial_sent", "agent state changed before confirmation completed; check the terminal")
			return
		}
		if cd == "ssh_channels_busy" {
			writeSSHChannelsBusy(w)
		} else {
			writeError(w, st, cd, ms)
		}
		return
	}
	finalScr, ferr := s.readStartupPromptScreen(ctx, sess, req.Pane, socket)
	if ferr != nil {
		if movedAny {
			writeError(w, http.StatusConflict, "partial_sent", "could not re-read screen before confirming; check the terminal")
			return
		}
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
	}
	finalInfo, okFinal := convo.ParseWorkspaceTrust(front.agent, finalScr)
	if !okFinal || finalInfo.WorkspacePath != req.WorkspacePath || finalInfo.Digest != req.TrustDigest || finalInfo.SelectedRow != finalInfo.TrustRow {
		if movedAny {
			writeError(w, http.StatusConflict, "partial_sent", "selection moved before confirmation completed; check the terminal")
			return
		}
		writeError(w, http.StatusConflict, "screen_changed", "the workspace trust prompt changed before confirming; nothing was sent")
		return
	}
	if kerr := s.sendStartupPromptKey(ctx, sess, req.Pane, socket, "enter", "Enter"); kerr != nil {
		if isPaneMovedExit(kerr) {
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if errors.Is(kerr, sshx.ErrBusy) {
			writeSSHChannelsBusy(w)
			return
		}
		writeError(w, http.StatusConflict, "partial_sent", "could not send confirmation key; check the terminal")
		return
	}
	cleared := false
	for i := 0; i < 8; i++ {
		if !sleepStartupPoll(ctx) {
			break
		}
		nextScr, rerr := s.readStartupPromptScreen(ctx, sess, req.Pane, socket)
		if rerr != nil {
			continue
		}
		nextInfo, stillTrust := convo.ParseWorkspaceTrust(front.agent, nextScr)
		if !stillTrust || nextInfo.Digest != req.TrustDigest {
			cleared = true
			break
		}
	}
	s.notePaneInput(sess.ID, req.Pane)
	if front.agent == "codex" {
		s.codexPressed(sess, req.Pane)
	}
	s.convoRelocNow(sess, req.Pane)
	if !cleared {
		writeError(w, http.StatusConflict, "cannot_verify", "could not verify workspace trust confirmation; check the terminal")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": req.Action})
}

// POST /api/sessions/{id}/conversation/skip-update
// Explicitly skips a standalone startup "Update available" prompt for Codex or
// Claude Code after verifying foreground (pid, start) and 16-hex update_digest.
// Strictly uses Up/Down + Enter (never sends digits).
func (s *Server) apiConversationSkipUpdate(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var req startupSkipUpdateReq
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	if sess.CurrentPersistence() != "herdr" && sess.CurrentPersistence() != "tmux" {
		writeError(w, http.StatusConflict, "unsupported", "only in tmux and herdr sessions")
		return
	}
	if (sess.CurrentPersistence() == "herdr" && !herdrPane.MatchString(req.Pane)) || (sess.CurrentPersistence() == "tmux" && !tmuxPane.MatchString(req.Pane)) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid pane")
		return
	}
	if !hex16Digest.MatchString(req.UpdateDigest) {
		writeError(w, http.StatusBadRequest, "bad_request", "update_digest must be 16 lowercase hex characters")
		return
	}
	if req.PID <= 0 || int64(req.Start) <= 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "pid and start are required")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	lock, err := s.replies.lock(ctx, s.convoReplyKey(sess, req.Pane))
	if err != nil {
		writeError(w, http.StatusTooManyRequests, "busy", "an earlier answer to this pane is still under way")
		return
	}
	var unlockOnce sync.Once
	unlockAnswer := func() { unlockOnce.Do(func() { s.replies.unlock(lock) }) }
	turn, tok := convoSending.take(ctx, convoTurnKey(sess.ID, req.Pane))
	if !tok {
		unlockAnswer()
		writeError(w, http.StatusTooManyRequests, "busy", "another message to this agent is still being sent")
		return
	}
	defer func() {
		turn()
		unlockAnswer()
	}()

	socket := s.herdrActionSocket(sess)
	wantSID := agyReqSID(req.ClaudeSession, req.Session)
	allowedUpdateAgents := map[string]bool{"codex": true, "claude": true}
	front, status, code, msg := s.locateStartupActionFront(ctx, sess, req.Pane, socket, req.PID, int64(req.Start), wantSID, allowedUpdateAgents)
	if status != 0 {
		if code == "ssh_channels_busy" {
			writeSSHChannelsBusy(w)
		} else {
			writeError(w, status, code, msg)
		}
		return
	}

	// Startup update prompts only occur before an active conversation log exists.
	if normalizeRealSID(front.sid) != "" && strings.TrimSpace(front.log) != "" {
		writeError(w, http.StatusConflict, "screen_changed", "startup update prompt can only be dismissed at startup before an active conversation log exists")
		return
	}
	scr, serr := s.readStartupPromptScreen(ctx, sess, req.Pane, socket)
	if serr != nil {
		if isPaneMovedExit(serr) {
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if errors.Is(serr, sshx.ErrBusy) {
			writeSSHChannelsBusy(w)
			return
		}
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
	}
	updInfo, okUpd := convo.ParseStartupUpdatePrompt(front.agent, scr)
	if !okUpd || updInfo.Digest != req.UpdateDigest {
		writeError(w, http.StatusConflict, "screen_changed", "the startup update prompt changed or is no longer displayed; refresh before retrying")
		return
	}

	movedAny := false
	for step := 0; step < 4 && updInfo.SelectedRow != updInfo.SkipRow; step++ {
		dirHerdr, dirTmux := "down", "Down"
		if updInfo.SkipRow < updInfo.SelectedRow {
			dirHerdr, dirTmux = "up", "Up"
		}
		if kerr := s.sendStartupPromptKey(ctx, sess, req.Pane, socket, dirHerdr, dirTmux); kerr != nil {
			if isPaneMovedExit(kerr) {
				writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
				return
			}
			if errors.Is(kerr, sshx.ErrBusy) {
				writeSSHChannelsBusy(w)
				return
			}
			if movedAny {
				writeError(w, http.StatusConflict, "partial_sent", "selection moved before skipping update completed; check the terminal")
				return
			}
			writeError(w, http.StatusBadGateway, "send_failed", "could not send key to pane")
			return
		}
		movedAny = true
		progressed := false
		for i := 0; i < 5; i++ {
			if !sleepStartupPoll(ctx) {
				break
			}
			nextScr, rerr := s.readStartupPromptScreen(ctx, sess, req.Pane, socket)
			if rerr != nil {
				continue
			}
			nextInfo, stillUpd := convo.ParseStartupUpdatePrompt(front.agent, nextScr)
			if !stillUpd || nextInfo.Digest != req.UpdateDigest {
				writeError(w, http.StatusConflict, "partial_sent", "the startup update prompt changed before skipping; check the terminal")
				return
			}
			if nextInfo.SelectedRow != updInfo.SelectedRow {
				updInfo = nextInfo
				progressed = true
				break
			}
		}
		if !progressed {
			break
		}
	}
	if updInfo.SelectedRow != updInfo.SkipRow {
		writeError(w, http.StatusConflict, "partial_sent", "selection did not reach the skip option; check the terminal")
		return
	}
	agentOnly := map[string]bool{front.agent: true}
	if _, st, cd, ms := s.locateStartupActionFront(ctx, sess, req.Pane, socket, req.PID, int64(req.Start), wantSID, agentOnly); st != 0 {
		if movedAny {
			writeError(w, http.StatusConflict, "partial_sent", "agent state changed before skipping update completed; check the terminal")
			return
		}
		if cd == "ssh_channels_busy" {
			writeSSHChannelsBusy(w)
		} else {
			writeError(w, st, cd, ms)
		}
		return
	}
	finalScr, ferr := s.readStartupPromptScreen(ctx, sess, req.Pane, socket)
	if ferr != nil {
		if movedAny {
			writeError(w, http.StatusConflict, "partial_sent", "could not re-read screen before skipping update; check the terminal")
			return
		}
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
	}
	finalInfo, okFinal := convo.ParseStartupUpdatePrompt(front.agent, finalScr)
	if !okFinal || finalInfo.Digest != req.UpdateDigest || finalInfo.SelectedRow != finalInfo.SkipRow {
		if movedAny {
			writeError(w, http.StatusConflict, "partial_sent", "selection moved before skipping update completed; check the terminal")
			return
		}
		writeError(w, http.StatusConflict, "screen_changed", "the startup update prompt changed before skipping; nothing was sent")
		return
	}
	if kerr := s.sendStartupPromptKey(ctx, sess, req.Pane, socket, "enter", "Enter"); kerr != nil {
		if isPaneMovedExit(kerr) {
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if errors.Is(kerr, sshx.ErrBusy) {
			writeSSHChannelsBusy(w)
			return
		}
		writeError(w, http.StatusConflict, "partial_sent", "could not send confirmation key; check the terminal")
		return
	}
	cleared := false
	for i := 0; i < 8; i++ {
		if !sleepStartupPoll(ctx) {
			break
		}
		nextScr, rerr := s.readStartupPromptScreen(ctx, sess, req.Pane, socket)
		if rerr != nil {
			continue
		}
		nextInfo, stillUpd := convo.ParseStartupUpdatePrompt(front.agent, nextScr)
		if !stillUpd || nextInfo.Digest != req.UpdateDigest {
			cleared = true
			break
		}
	}
	s.notePaneInput(sess.ID, req.Pane)
	if front.agent == "codex" {
		s.codexPressed(sess, req.Pane)
	}
	s.convoRelocNow(sess, req.Pane)
	if !cleared {
		writeError(w, http.StatusConflict, "cannot_verify", "could not verify startup update dismissal; check the terminal")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
