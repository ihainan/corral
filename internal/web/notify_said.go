package web

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// What an agent said last, and whether its turn ended in an explicit error,
// for "Done" vs "Stopped with an error" notifications.
//
// Claude Code: the end of its log is read once at its turn's end already
// (bgProber); what it said last and any isApiErrorMessage error kind come
// with that read.
//
// Codex: its thread rollout JSONL (~/.codex/sessions/.../rollout-*.jsonl) is
// read once at the tail when the alert is about to go (no one looking at the
// pane). Explicit error signals (never scanning assistant prose):
//   - Codex 0.146+: event_msg with payload.type == "task_complete" and
//     non-null payload.error ({message, codex_error_info}), matching
//     internal/convo/codex.go (codexTrouble).
//   - Older Codex (seen to 0.128): event_msg with payload.type == "error" and
//     non-empty payload.message / codex_error_info in the current turn with no
//     subsequent assistant reply or normal task_complete.
//
// Antigravity CLI (agy): its transcript_full.jsonl tail and per-conversation
// SQLite database (~/.gemini/antigravity-cli/conversations/<sid>.db) are read
// once at turn end. Explicit error signals (never scanning assistant prose):
//   - conversations/<sid>.db steps row with step_type = 17 (ERROR_MESSAGE,
//     decoded by convo.DecodeAgyErrorStep: f24.f3.{f1,f2,f7,f10}) occurring
//     after the latest transcript step_index (or within agyWrittenWithin when
//     transcript_full.jsonl was not written recently), because agy omits
//     ERROR_MESSAGE steps from transcript_full.jsonl.
//   - transcript_full.jsonl row with type == "ERROR_MESSAGE", or
//     type == "PLANNER_RESPONSE" with status == "ERROR" or non-empty error
//     field, after the last USER_INPUT and not followed by a normal reply.
//     Tool result rows (type == "GENERIC", status == "ERROR") are ignored.

const (
	saidCodexWait = 2 * time.Second // (all of it: finding the log, reading its end)
	saidCodexTail = 64 << 10
	saidAgyTail   = 256 << 10 // (its log carries tool results whole: a turn's end further back)
)

// tmuxTailReadWait is the per-attempt SSH timeout when claudeTmuxTurnOutcomeForPane
// reads the 64 KiB tail and (if needed) widens to 512 KiB (overridable in tests).
var tmuxTailReadWait = bgWait

// turnOutcome summarizes the end of an agent's turn for notifications:
// failKind is non-empty only when an explicit structured error ended the turn
// ("rate_limit", "authentication_failed", "billing_error", "server_error",
// "invalid_request", or "unknown").
type turnOutcome struct {
	said          string
	failKind      string
	interrupted   bool
	compactOnly   bool
	hasUserTurn   bool
	checkedNoUser bool
	round         int64
	userID        string
	interruptEv   doneDecisionEvidence
	compactEv     doneDecisionEvidence
	noUserEv      doneDecisionEvidence
}

// turnOutcomeFor returns what tr's agent said last or the explicit error kind
// its turn ended on (Claude Code via bgProber, Codex via rollout JSONL,
// Antigravity via transcript_full.jsonl + conversations/<sid>.db). After bgAwait.
func (s *Server) turnOutcomeFor(sess *term.Session, tr herdr.Transition, round int64) turnOutcome {
	if hook := getTurnOutcomeHook(); hook != nil {
		if out, ok := hook(sess, tr, round); ok {
			if out.round == 0 {
				out.round = round
			}
			if out.interrupted && out.interruptEv == (doneDecisionEvidence{}) {
				out.interruptEv = doneDecisionEvidence{
					LiveRead: true,
					Complete: true,
					Positive: true,
					Round:    out.round,
					Source:   "turn_outcome_hook",
				}
			}
			if out.compactOnly && out.compactEv == (doneDecisionEvidence{}) {
				out.compactEv = doneDecisionEvidence{
					LiveRead: true,
					Complete: true,
					Positive: true,
					Round:    out.round,
					Source:   "turn_outcome_hook",
				}
			}
			if out.checkedNoUser && out.noUserEv == (doneDecisionEvidence{}) {
				out.noUserEv = doneDecisionEvidence{
					LiveRead: true,
					Complete: true,
					Positive: true,
					Round:    out.round,
					Source:   "turn_outcome_hook",
				}
			}
			return out
		}
	}
	if p := s.herdrSocks.bgOf(sess.ID); p != nil {
		if ev := p.interruptedEvidence(tr.Pane.ID, round); ev.Positive {
			return turnOutcome{
				interrupted: true,
				round:       round,
				interruptEv: ev,
			}
		}
		if fk := p.failed(tr.Pane.ID, round); fk != "" {
			return turnOutcome{failKind: fk, round: round}
		}
		if ev := p.compactOnlyEvidence(tr.Pane.ID, round); ev.Positive {
			return turnOutcome{
				compactOnly: true,
				round:       round,
				compactEv:   ev,
			}
		}
		if t := p.said(tr.Pane.ID, round); t != "" {
			return turnOutcome{said: t, round: round}
		}
	}
	if sess == nil || sess.Client() == nil {
		return turnOutcome{round: round}
	}
	var out turnOutcome
	if isAgyAgent(tr.Pane.Agent) {
		out = s.agyTurnOutcomeForPane(sess, tr.Pane)
	} else if isCodexAgent(tr.Pane.Agent) {
		out = s.codexTurnOutcomeForPane(sess, tr.Pane, round)
	} else if isDevinAgent(tr.Pane.Agent) {
		out = s.devinTurnOutcomeForPane(sess, tr.Pane, round)
	} else if isClaudeAgent(tr.Pane.Agent) && sess.CurrentPersistence() == store.PersistTmux {
		out = s.claudeTmuxTurnOutcomeForPane(sess, tr.Pane, round, true)
	}
	out.round = round
	return out
}

// claudeTmuxTurnOutcomeForPane performs a live host read of a tmux Claude Code
// pane's JSONL log tail to update the per-(session, pane) turn_duration
// baseline, detect compaction-only turns (only when the anchor turn_duration
// was already recorded by an earlier round), and detect compaction failures.
// Baseline updates, round/status verification, and dedup claims happen
// atomically via s.tmuxWatch.evalClaudeCompactForRound.
func (s *Server) claudeTmuxTurnOutcomeForPane(sess *term.Session, pane herdr.Pane, round int64, checkFail bool) turnOutcome {
	sid := strings.ToLower(strings.TrimSpace(agentSession(pane)))
	if !convoUUID.MatchString(sid) || round <= 0 {
		return turnOutcome{round: round}
	}
	readTail := func(tail int) ([]byte, error) {
		// Give each read attempt (bgTail, then widened bgFar) its own fresh
		// timeout budget, matching herdr bgProber's per-probe read timeout.
		ctx, cancel := context.WithTimeout(context.Background(), tmuxTailReadWait)
		defer cancel()
		out, err := sshx.Output(ctx, sess.Client(), bgTailCommand([]string{sid}, tail), tail+256)
		return out, err
	}
	var r bgRecord
	var ok bool
	for _, tail := range []int{bgTail, bgFar} {
		out, err := readTail(tail)
		if err != nil {
			return turnOutcome{round: round}
		}
		got := parseBgTails(out)
		r, ok = got[sid]
		if !ok || r.readErr {
			return turnOutcome{round: round}
		}
		if r.uuid != "" {
			break
		}
	}
	if !ok || r.readErr || r.uuid == "" {
		return turnOutcome{round: round}
	}
	compactOnly, failKind := s.tmuxWatch.evalClaudeCompactForRound(sess.ID, pane.ID, round, sess.OwnerID, sess.HostID, sid, r, checkFail)
	if failKind != "" {
		return turnOutcome{failKind: failKind, round: round}
	}
	if compactOnly {
		return turnOutcome{
			compactOnly: true,
			round:       round,
			compactEv: doneDecisionEvidence{
				LiveRead: true,
				Complete: true,
				Positive: true,
				Round:    round,
				Source:   "claude_tmux_live_tail",
			},
		}
	}
	return turnOutcome{round: round}
}

func (s *Server) devinDBAndSIDOfPane(sess *term.Session, pane herdr.Pane) (db, sid string) {
	if st := s.convos.peek(sess.ID + "\x00" + pane.ID); st != nil {
		st.mu.Lock()
		log, id, agent, reason, sub := st.log, st.sid, st.agent, st.reason, st.sub
		st.mu.Unlock()
		if agent == "devin" && reason == "" && !sub && devinSessionID.MatchString(id) && log != "" {
			if paneSID := agentSession(pane); paneSID == "" || paneSID == id {
				return log, id
			}
		}
	}
	if lt := s.herdrSocks.lineageOf(sess.ID); lt != nil {
		if agent, id, log, ok := lt.paneLogOf(pane.ID); ok && agent == "devin" && devinSessionID.MatchString(id) && log != "" {
			if paneSID := agentSession(pane); paneSID == "" || paneSID == id {
				return log, id
			}
		}
	}
	if id := agentSession(pane); devinSessionID.MatchString(id) {
		return "", id
	}
	return "", ""
}

func (s *Server) devinTurnInfoForPane(ctx context.Context, sess *term.Session, pane herdr.Pane) (devinTurnInfo, bool) {
	if sess == nil || sess.Client() == nil {
		return devinTurnInfo{}, false
	}
	db, sid := s.devinDBAndSIDOfPane(sess, pane)
	if !devinSessionID.MatchString(sid) {
		return devinTurnInfo{}, false
	}
	qctx, cancel := context.WithTimeout(ctx, saidCodexWait)
	defer cancel()
	out, err := sshx.Output(qctx, sess.Client(), dvTurnCommand(db, sid), 64<<10)
	if err != nil {
		return devinTurnInfo{}, false
	}
	var info devinTurnInfo
	if json.Unmarshal(bytes.TrimSpace(out), &info) != nil || !info.OK {
		return devinTurnInfo{}, false
	}
	return info, true
}

func (s *Server) devinTurnOutcomeForPane(sess *term.Session, pane herdr.Pane, round int64) turnOutcome {
	if info, ok := s.devinTurnInfoForPane(context.Background(), sess, pane); ok {
		if !info.HasUser {
			// Only produce positive no-user evidence when the LIVE SQLite walk
			// cleanly reached root; any broken parent/summarized_from link or
			// unreadable row is incomplete and MUST NOT suppress notifications.
			if info.Complete {
				return turnOutcome{
					checkedNoUser: true,
					round:         round,
					noUserEv: doneDecisionEvidence{
						LiveRead: true,
						Complete: true,
						Positive: true,
						Round:    round,
						Source:   "devin_live_empty",
					},
				}
			}
			return turnOutcome{said: oneLineSaid(info.Said), round: round}
		}
		if info.Interrupted {
			return turnOutcome{
				interrupted: true,
				hasUserTurn: true,
				round:       round,
				userID:      info.UserID,
				interruptEv: doneDecisionEvidence{
					LiveRead: true,
					Complete: info.Complete,
					Positive: true,
					Round:    round,
					Source:   "devin_live_db",
				},
			}
		}
		if _, raw, sok := s.probeDevinScreen(context.Background(), sess, pane.ID); sok && convo.DevinScreenCanceled(raw) {
			return turnOutcome{
				interrupted: true,
				hasUserTurn: true,
				round:       round,
				userID:      info.UserID,
				interruptEv: doneDecisionEvidence{
					LiveRead: true,
					Complete: true,
					Positive: true,
					Round:    round,
					Source:   "devin_live_screen",
				},
			}
		}
		return turnOutcome{said: oneLineSaid(info.Said), hasUserTurn: true, round: round, userID: info.UserID}
	}
	if _, raw, ok := s.probeDevinScreen(context.Background(), sess, pane.ID); ok && convo.DevinScreenCanceled(raw) {
		return turnOutcome{
			interrupted: true,
			round:       round,
			interruptEv: doneDecisionEvidence{
				LiveRead: true,
				Complete: true,
				Positive: true,
				Round:    round,
				Source:   "devin_live_screen",
			},
		}
	}
	return turnOutcome{round: round}
}

func (s *Server) codexTurnOutcomeForPane(sess *term.Session, pane herdr.Pane, round int64) turnOutcome {
	ctx, cancel := context.WithTimeout(context.Background(), saidCodexWait)
	defer cancel()
	log, confirmedFresh, liveBinding := s.codexLogOfPaneLive(ctx, sess, pane)
	if log == "" {
		if confirmedFresh && liveBinding {
			return turnOutcome{
				checkedNoUser: true,
				round:         round,
				noUserEv: doneDecisionEvidence{
					LiveRead: true,
					Complete: true,
					Positive: true,
					Round:    round,
					Source:   "codex_live_fresh",
				},
			}
		}
		return turnOutcome{round: round}
	}
	out, err := sshx.Output(ctx, sess.Client(), codexTailCommand(log, saidCodexTail), saidCodexTail+1024)
	if err != nil {
		return turnOutcome{round: round}
	}
	res := codexTurnOutcome(out)
	res.round = round
	fullRead := len(out) < saidCodexTail
	if !fullRead {
		// Truncated tail: absence of a user message in the last 64 KiB does not
		// prove there has never been a user turn.
		res.checkedNoUser = false
	}
	if res.interrupted && liveBinding {
		res.interruptEv = doneDecisionEvidence{
			LiveRead: true,
			Complete: fullRead,
			Positive: true,
			Round:    round,
			Source:   "codex_live_tail",
		}
	}
	if res.checkedNoUser && fullRead && liveBinding {
		res.noUserEv = doneDecisionEvidence{
			LiveRead: true,
			Complete: true,
			Positive: true,
			Round:    round,
			Source:   "codex_live_log_empty",
		}
	} else {
		res.checkedNoUser = false
	}
	return res
}

// codexLogOfPaneLive ALWAYS performs a fresh live host scan via codexPanes.run
// (never consulting the 3-second codexPanes.of cache) so stale Fresh=true scans
// can never swallow a user's first completion. It returns:
//   - log: verified rollout log path (from live scan, or fallback to cached convo
//     log ONLY with liveBinding=false so it can supply summary text but never
//     whitelist-suppress a notification).
//   - confirmedFresh: true ONLY when this live scan explicitly confirms a single
//     fresh Codex process with no thread/log/unexplained folder chats.
//   - liveBinding: true ONLY when the binding came directly from this live scan.
func (s *Server) codexLogOfPaneLive(ctx context.Context, sess *term.Session, pane herdr.Pane) (log string, confirmedFresh, liveBinding bool) {
	if socket := s.herdrSocks.get(sess.ID); socket != "" {
		if panes, err := s.codexPanes.run(ctx, sess, socket, ""); err == nil {
			if c, ok := codexPaneSure(panes, pane.ID, pane); ok && codexLogName.MatchString(c.Path) {
				return c.Path, false, true
			}
			if c, ok := panes[pane.ID]; ok && c.Fresh && !c.Several && c.Thread == "" && c.Path == "" && c.Unexplained == 0 {
				return "", true, true
			}
			// Live scan succeeded but binding is uncertain (e.g. daemon unnamed
			// thread with Fresh=false): fall through ONLY to peek cached log for
			// summary/error text, with liveBinding=false so suppression is refused.
		}
	}
	if st := s.convos.peek(sess.ID + "\x00" + pane.ID); st != nil {
		st.mu.Lock()
		l, agent, reason, sub := st.log, st.agent, st.reason, st.sub
		st.mu.Unlock()
		if agent == "codex" && reason == "" && !sub && codexLogName.MatchString(l) {
			return l, false, false
		}
	}
	return "", false, false
}

// codexTailCommand prints the end of a Codex log: its last n bytes. Fixed
// command; the size a constant, the log one the host's look or the
// conversation's located (an absolute rollout path, codexLogName), quoted.
func codexTailCommand(log string, n int) string {
	return "tail -c " + strconv.Itoa(n) + " -- " + sshx.QuoteShell(log)
}

// codexLastSaid: what Codex said last, read back from its log's end: the
// last turn's end (task_complete) with words; before that, its last
// message; none of either since the person's last message, "".
func codexLastSaid(tail []byte) string {
	return codexTurnOutcome(tail).said
}

var errHTTPStatusRe = regexp.MustCompile(`(?i)\b(?:status|code|http)\s*[:=]?\s*(\d{3})\b`)

func httpStatusFailKind(status int) string {
	switch {
	case status == 429:
		return "rate_limit"
	case status == 401 || status == 403:
		return "authentication_failed"
	case status == 402:
		return "billing_error"
	case status >= 500 && status <= 599:
		return "server_error"
	case status == 400 || status == 422:
		return "invalid_request"
	default:
		return ""
	}
}

func extractErrHTTPStatus(s string) int {
	if m := errHTTPStatusRe.FindStringSubmatch(s); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 100 && n <= 599 {
			return n
		}
	}
	return 0
}

// codexErrorInfoFailKind maps an explicit Codex error object's structured
// codex_error_info / HTTP status (NEVER assistant prose) to a canonical
// failKind consumed by failedReason().
func codexErrorInfoFailKind(msg string, info json.RawMessage) string {
	var word string
	status := 0
	if len(info) > 0 {
		if json.Unmarshal(info, &word) != nil {
			var tagged map[string]struct {
				Status int `json:"http_status_code"`
			}
			if json.Unmarshal(info, &tagged) == nil && len(tagged) == 1 {
				for k, v := range tagged {
					word, status = k, v.Status
				}
			}
		}
	}
	msg = strings.TrimSpace(msg)
	word = strings.TrimSpace(word)
	if msg == "" && word == "" && status == 0 {
		return ""
	}
	switch strings.ToLower(word) {
	case "usage_limit_exceeded":
		return "billing_error"
	case "server_overloaded":
		return "server_error"
	case "unauthorized":
		return "authentication_failed"
	case "cyber_policy", "context_window_exceeded", "bad_request":
		return "invalid_request"
	}
	if fk := httpStatusFailKind(status); fk != "" {
		return fk
	}
	if fk := httpStatusFailKind(extractErrHTTPStatus(msg)); fk != "" {
		return fk
	}
	return "unknown"
}

// codexFailKind extracts a canonical failKind from a task_complete.error JSON
// value (Codex 0.146+: {"message": "...", "codex_error_info": ...}).
func codexFailKind(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var e struct {
		Message string          `json:"message"`
		Info    json.RawMessage `json:"codex_error_info"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return ""
	}
	return codexErrorInfoFailKind(e.Message, e.Info)
}

// codexTurnOutcome inspects the tail of a Codex rollout JSONL file for the
// latest turn's outcome (either an explicit error stop or the last assistant
// words). Only structured error records (task_complete.error or event_msg
// type="error") trigger failKind; assistant message text is never scanned.
func codexTurnOutcome(tail []byte) turnOutcome {
	lines := bytes.Split(tail, []byte("\n"))
	var (
		said         string
		seenComplete bool
		userAborted  bool
	)
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if len(l) == 0 || !bytes.Contains(l, []byte(`"payload"`)) {
			continue
		}
		var r struct {
			Type    string `json:"type"`
			Payload struct {
				Type      string          `json:"type"`
				Role      string          `json:"role"`
				Last      string          `json:"last_agent_message"`
				Reason    string          `json:"reason"`
				Message   string          `json:"message"`
				Error     json.RawMessage `json:"error"`
				ErrorInfo json.RawMessage `json:"codex_error_info"`
				Item      *struct {
					Type string `json:"type"`
				} `json:"item"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"payload"`
		}
		if json.Unmarshal(l, &r) != nil { // (the first, cut by the tail's start)
			continue
		}
		p := r.Payload
		switch {
		case r.Type == "event_msg" && p.Type == "task_complete":
			if seenComplete {
				// Reached an earlier turn's completion.
				return turnOutcome{said: said, hasUserTurn: true}
			}
			seenComplete = true
			if fk := codexFailKind(p.Error); fk != "" {
				return turnOutcome{failKind: fk, hasUserTurn: true}
			}
			if strings.TrimSpace(p.Last) != "" {
				return turnOutcome{said: oneLineSaid(p.Last), hasUserTurn: true}
			}
		case r.Type == "event_msg" && p.Type == "turn_aborted":
			if seenComplete {
				return turnOutcome{said: said, hasUserTurn: true}
			}
			if p.Reason == "interrupted" {
				userAborted = true
			}
		case r.Type == "event_msg" && p.Type == "error":
			// Only treat an event_msg error as an error stop when the turn did
			// NOT finish with a clean task_complete (a mid-turn error followed
			// by task_complete(error=null) was retried and succeeded).
			if !seenComplete && !userAborted && said == "" {
				if fk := codexErrorInfoFailKind(p.Message, p.ErrorInfo); fk != "" {
					return turnOutcome{failKind: fk, hasUserTurn: true}
				}
			}
		case r.Type == "event_msg" && (p.Type == "task_started" || p.Type == "user_message"):
			return turnOutcome{said: said, interrupted: userAborted && !seenComplete, hasUserTurn: true}
		case r.Type == "event_msg" && p.Type == "item_completed" && p.Item != nil && p.Item.Type == "UserMessage":
			return turnOutcome{said: said, interrupted: userAborted && !seenComplete, hasUserTurn: true}
		case r.Type == "response_item" && p.Type == "message" && p.Role == "user":
			return turnOutcome{said: said, interrupted: userAborted && !seenComplete, hasUserTurn: true}
		case r.Type == "response_item" && p.Type == "message" && p.Role == "assistant" && said == "":
			var parts []string
			for _, c := range p.Content {
				if c.Type == "output_text" && strings.TrimSpace(c.Text) != "" {
					parts = append(parts, c.Text)
				}
			}
			if len(parts) > 0 {
				said = oneLineSaid(strings.Join(parts, "\n"))
			}
		}
	}
	hasUser := seenComplete || userAborted || said != ""
	return turnOutcome{said: said, interrupted: userAborted && !seenComplete, hasUserTurn: hasUser, checkedNoUser: !hasUser}
}

// oneLineSaid strips Markdown, masks secrets on the full text BEFORE any
// truncation, normalizes whitespace, and clips to at most maxSaid runes so a
// secret straddling the maxSaid boundary can never be split into an unmasked
// fragment.
func oneLineSaid(t string) string {
	t = maskSecrets(t)
	t = stripMarkdown(t)
	t = maskSecrets(normalizeSpace(t))
	if r := []rune(t); len(r) > maxSaid {
		t = string(r[:maxSaid])
	}
	return t
}

// agyLogOfPane returns the verified transcript_full.jsonl path and session UUID
// for an Antigravity CLI pane from in-memory conversation state or the
// periodic locate scan recorded on lineageTracker (zero extra SSH).
func (s *Server) agyLogOfPane(sess *term.Session, pane herdr.Pane) (logPath, sid string) {
	info := s.paneClaudeSession(sess, pane)
	check := func(l, id string) (string, string, bool) {
		cl, ok := cleanRemotePath(l)
		if !ok || !convoLogOf("agy", cl, id) {
			return "", "", false
		}
		if info.HasLocated {
			if !strings.EqualFold(info.Current, id) {
				return "", "", false
			}
			return cl, id, true
		}
		if as := pane.AgentSession; as != nil && as.Value != "" && !strings.Contains(as.Value, id) {
			return "", "", false
		}
		return cl, id, true
	}
	if st := s.convos.peek(sess.ID + "\x00" + pane.ID); st != nil {
		st.mu.Lock()
		log, id, agent, reason, sub := st.log, st.sid, st.agent, st.reason, st.sub
		st.mu.Unlock()
		if agent == "agy" && reason == "" && !sub {
			if cl, cid, ok := check(log, id); ok {
				return cl, cid
			}
		}
	}
	if lt := s.herdrSocks.lineageOf(sess.ID); lt != nil {
		if agent, id, log, ok := lt.paneLogOf(pane.ID); ok && agent == "agy" {
			if cl, cid, ok := check(log, id); ok {
				return cl, cid
			}
		}
	}
	return "", ""
}

var agyTurnOutcomeLogHook func(sess *term.Session, logPath, sid string) (turnOutcome, bool)

// agyTurnOutcomeForLog reads the tail of a verified Antigravity
// transcript_full.jsonl and any step_type=17 ERROR_MESSAGE rows from
// conversations/<sid>.db that occurred after the latest transcript step.
func (s *Server) agyTurnOutcomeForLog(sess *term.Session, logPath, sid string) turnOutcome {
	cl, ok := cleanRemotePath(logPath)
	if !ok || !convoLogOf("agy", cl, sid) {
		return turnOutcome{}
	}
	if agyTurnOutcomeLogHook != nil {
		if res, handled := agyTurnOutcomeLogHook(sess, cl, sid); handled {
			return res
		}
	}
	if sess == nil || sess.Client() == nil {
		return turnOutcome{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), saidCodexWait)
	defer cancel()
	out, err := sshx.Output(ctx, sess.Client(), agyTailCommand(cl, saidAgyTail), saidAgyTail+1024)
	if err != nil {
		out = nil
	}
	maxStep, hasTranscript := agyTranscriptMaxStep(out)
	var dbErrs []convo.AgyErrorStep
	if dbPath := agyDBPathFromLog(cl, sid); dbPath != "" {
		minIdx := 0
		if hasTranscript {
			minIdx = maxStep + 1
		}
		dbErrs, _ = s.readAgyDBErrors(ctx, sess, dbPath, minIdx)
	}
	res := agyTurnOutcome(out, dbErrs, notifyNow())
	if len(out) >= saidAgyTail {
		res.checkedNoUser = false
	}
	return res
}

// agyTurnOutcomeForPaneWithLog probes an Antigravity CLI pane's turn outcome,
// preferring a caller-supplied verified (hintLog, hintSID) from tmux process
// scanning before falling back to open chat state or herdr lineage.
func (s *Server) agyTurnOutcomeForPaneWithLog(sess *term.Session, pane herdr.Pane, hintLog, hintSID string) turnOutcome {
	if cl, ok := cleanRemotePath(hintLog); ok {
		useSID := strings.TrimSpace(hintSID)
		if useSID == "" && pane.AgentSession != nil {
			useSID = strings.TrimSpace(pane.AgentSession.Value)
		}
		if convoLogOf("agy", cl, useSID) {
			return s.agyTurnOutcomeForLog(sess, cl, useSID)
		}
	}
	l, sid := s.agyLogOfPane(sess, pane)
	if l == "" {
		return turnOutcome{}
	}
	return s.agyTurnOutcomeForLog(sess, l, sid)
}

// agyTurnOutcomeForPane reads the tail of an Antigravity pane's
// transcript_full.jsonl and any step_type=17 ERROR_MESSAGE rows from
// conversations/<sid>.db that occurred after the latest transcript step.
func (s *Server) agyTurnOutcomeForPane(sess *term.Session, pane herdr.Pane) turnOutcome {
	return s.agyTurnOutcomeForPaneWithLog(sess, pane, "", "")
}

// agyTailCommand prints the end of an Antigravity transcript — its last n
// bytes — only where it was written in the last few minutes: one its
// conversation read a while ago, the pane's since gone on to another, says
// nothing of the turn just ended (review b5-2). Fixed command; the size a
// constant, the transcript the one its conversation located (absolute,
// convoLogOf), quoted.
func agyTailCommand(log string, n int) string {
	q := sshx.QuoteShell(log)
	return "[ -n \"$(find " + q + " -maxdepth 0 -mmin -" + strconv.Itoa(agyWrittenWithin) + " 2>/dev/null)\" ] && tail -c " + strconv.Itoa(n) + " -- " + q
}

// (A turn's end is written to the transcript as it ends, the alert sent as
// soon as herdr says so: two minutes are room enough, and too short for the
// pane to have gone on to another conversation the cache has not caught up
// with — the one case where its words are not this turn's. Review b6-1.)
const agyWrittenWithin = 2 // minutes

// agyLastSaid: of a transcript's end, the agent's last words since the
// person's last message ("" none). The first line, cut by the tail's
// start, is skipped by the parser.
func agyLastSaid(tail []byte) string {
	return agyTurnOutcome(tail, nil, time.Time{}).said
}

func agyTranscriptMaxStep(tail []byte) (int, bool) {
	maxStep := -1
	found := false
	for _, raw := range bytes.Split(tail, []byte("\n")) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		var r struct {
			StepIndex *int   `json:"step_index"`
			Type      string `json:"type"`
		}
		if json.Unmarshal(raw, &r) == nil && r.Type != "" && r.StepIndex != nil {
			if !found || *r.StepIndex > maxStep {
				maxStep = *r.StepIndex
				found = true
			}
		}
	}
	return maxStep, found
}

// normalizeAgyTurnFailKind maps an Antigravity turn error classification onto
// the canonical badge taxonomy (or "" when empty).
func normalizeAgyTurnFailKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "":
		return ""
	case "rate_limit":
		return "rate_limit"
	case "authentication_failed":
		return "authentication_failed"
	case "billing_error":
		return "billing_error"
	case "server_error":
		return "server_error"
	case "invalid_request":
		return "invalid_request"
	default:
		return "unknown"
	}
}

// agyErrorStepFailKind classifies an explicit Antigravity ERROR_MESSAGE step
// (step_type = 17 from conversations/<sid>.db, or ERROR_MESSAGE / status=ERROR
// PLANNER_RESPONSE in transcript_full.jsonl) into a canonical failKind.
func agyErrorStepFailKind(reason, msg, detail string, httpStatus int) string {
	reasonUp := strings.ToUpper(strings.TrimSpace(reason))
	switch reasonUp {
	case "QUOTA_EXHAUSTED":
		return "billing_error"
	case "RATE_LIMIT_EXCEEDED", "MODEL_CAPACITY_EXHAUSTED", "RESOURCE_EXHAUSTED":
		return "rate_limit"
	case "UNAUTHENTICATED", "PERMISSION_DENIED", "API_KEY_INVALID", "AUTH_ERROR":
		return "authentication_failed"
	case "UNAVAILABLE", "INTERNAL", "DEADLINE_EXCEEDED", "DATA_LOSS", "ABORTED":
		return "server_error"
	case "INVALID_ARGUMENT", "FAILED_PRECONDITION", "OUT_OF_RANGE", "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT":
		return "invalid_request"
	}
	if httpStatus < 100 || httpStatus > 599 {
		httpStatus = extractErrHTTPStatus(detail)
		if httpStatus == 0 {
			httpStatus = extractErrHTTPStatus(msg)
		}
	}
	combined := strings.ToLower(msg + " " + detail)
	if httpStatus == 429 {
		if strings.Contains(combined, "quota reached") || strings.Contains(combined, "quota exceeded") || strings.Contains(combined, "usage limit") {
			return "billing_error"
		}
		return "rate_limit"
	}
	if fk := httpStatusFailKind(httpStatus); fk != "" {
		return fk
	}
	switch {
	case strings.Contains(combined, "quota reached") || strings.Contains(combined, "quota exceeded") || strings.Contains(combined, "usage limit"):
		return "billing_error"
	case strings.Contains(combined, "rate limit") || strings.Contains(combined, "resource_exhausted"):
		return "rate_limit"
	}
	return "unknown"
}

// agyTurnOutcome determines whether an Antigravity turn ended in an explicit
// error or a normal assistant answer. It checks:
//  1. Explicit step_type=17 (ERROR_MESSAGE) rows from conversations/<sid>.db
//     whose step_index is strictly greater than the latest transcript_full.jsonl
//     step_index (or created within agyWrittenWithin when no transcript tail
//     was read).
//  2. Explicit transcript_full.jsonl error rows (type=="ERROR_MESSAGE", or
//     type=="PLANNER_RESPONSE" with status=="ERROR" or non-empty error field)
//     after the latest USER_INPUT and not superseded by a later normal
//     PLANNER_RESPONSE.
//
// Tool errors (type=="GENERIC", status=="ERROR") and assistant prose in
// PLANNER_RESPONSE.content are never treated as turn-ending API failures.
func agyTurnOutcome(transcriptTail []byte, dbErrors []convo.AgyErrorStep, now time.Time) turnOutcome {
	var (
		maxStep         = -1
		hasTranscript   bool
		sawUser         bool
		lastTurnSaid    string
		lastTurnErrKind string
	)
	for _, raw := range bytes.Split(transcriptTail, []byte("\n")) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		var r struct {
			StepIndex *int   `json:"step_index"`
			Type      string `json:"type"`
			Status    string `json:"status"`
			Content   string `json:"content"`
			Error     string `json:"error"`
		}
		if json.Unmarshal(raw, &r) != nil || r.Type == "" {
			continue
		}
		if r.StepIndex != nil && (!hasTranscript || *r.StepIndex > maxStep) {
			maxStep = *r.StepIndex
			hasTranscript = true
		}
		switch r.Type {
		case "USER_INPUT":
			sawUser = true
			lastTurnSaid = ""
			lastTurnErrKind = ""
		case "ERROR_MESSAGE":
			msg := strings.TrimSpace(r.Error)
			if msg == "" {
				msg = strings.TrimSpace(r.Content)
			}
			lastTurnErrKind = agyErrorStepFailKind("", msg, "", 0)
			lastTurnSaid = ""
		case "PLANNER_RESPONSE":
			sawUser = true
			if r.Status == "ERROR" || strings.TrimSpace(r.Error) != "" {
				lastTurnErrKind = agyErrorStepFailKind("", strings.TrimSpace(r.Error), "", 0)
				lastTurnSaid = ""
			} else {
				lastTurnErrKind = ""
				if txt := strings.TrimSpace(r.Content); txt != "" {
					lastTurnSaid = oneLineSaid(txt)
				}
			}
		}
	}

	// Check DB step_type=17 ERROR_MESSAGE rows (which agy omits from
	// transcript_full.jsonl).
	var latestDB *convo.AgyErrorStep
	for i := range dbErrors {
		e := &dbErrors[i]
		if e.Idx < 0 {
			continue
		}
		if latestDB == nil || e.Idx > latestDB.Idx {
			latestDB = e
		}
	}
	if latestDB != nil {
		isAfterTranscript := hasTranscript && latestDB.Idx > maxStep
		isRecentWithoutTranscript := !hasTranscript && latestDB.CreatedAt > 0 && !now.IsZero() &&
			now.Unix()-latestDB.CreatedAt <= int64(agyWrittenWithin*60) &&
			latestDB.CreatedAt <= now.Unix()+60
		if isAfterTranscript || isRecentWithoutTranscript {
			return turnOutcome{
				failKind:    agyErrorStepFailKind(latestDB.Reason, latestDB.Message, latestDB.Detail, latestDB.HTTPStatus),
				hasUserTurn: true,
			}
		}
	}
	if lastTurnErrKind != "" {
		return turnOutcome{failKind: lastTurnErrKind, hasUserTurn: true}
	}
	hasUser := sawUser || lastTurnSaid != ""
	return turnOutcome{said: lastTurnSaid, hasUserTurn: hasUser, checkedNoUser: hasTranscript && !hasUser}
}
