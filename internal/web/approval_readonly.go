package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

const (
	errCodeApprovalTerminalOnly = "approval_terminal_only"
	msgApprovalTerminalOnlyEn   = "This agent requires approving prompts in the terminal."
	msgApprovalTerminalOnlyZh   = "请在终端处理"
	exitApprovalTerminalOnly    = 28

	agyReadonlyTailBytes = 512 << 10
	dvPendingReadMax     = 256 << 10
)

type readonlyApprovalCandidate struct {
	ToolName      string `json:"tool_name"`
	Command       string `json:"command,omitempty"`
	CWD           string `json:"cwd,omitempty"`
	Description   string `json:"description,omitempty"`
	BypassSandbox bool   `json:"bypass_sandbox,omitempty"`
}

type readonlyApprovalSummary struct {
	Complete           bool                        `json:"complete"`
	ToolName           string                      `json:"tool_name,omitempty"`
	Command            string                      `json:"command,omitempty"`
	CWD                string                      `json:"cwd,omitempty"`
	Description        string                      `json:"description,omitempty"`
	BypassSandbox      bool                        `json:"bypass_sandbox,omitempty"`
	ToolInput          json.RawMessage             `json:"tool_input,omitempty"`
	ToolInputTruncated bool                        `json:"tool_input_truncated,omitempty"`
	Candidates         []readonlyApprovalCandidate `json:"candidates,omitempty"`
	Asks               []convo.Ask                 `json:"asks,omitempty"`
	Source             string                      `json:"source"`
}

// readonlyApprovalIdentity carries live pane/process/session identity used to
// validate cached conversation state and prevent cross-session or cross-pane
// reuse of version evidence or approval summaries.
type readonlyApprovalIdentity struct {
	SID        string
	PID        int64
	Start      int64
	TerminalID string
	// ForScreen is true on screen-only endpoints (such as /herdr/.../screen
	// and /conversation/screen) that cannot render structured OpenCode Bridge
	// RPC cards; an active Bridge request therefore renders A+ read-only so
	// users never see clickable buttons that /reply would reject with 409.
	ForScreen bool
}

func writeApprovalTerminalOnly(w http.ResponseWriter) {
	writeErrorExtra(w, http.StatusConflict, errCodeApprovalTerminalOnly, msgApprovalTerminalOnlyEn, map[string]any{
		"detail":     errCodeApprovalTerminalOnly,
		"message_zh": msgApprovalTerminalOnlyZh,
	})
}

func isDisabledApprovalGate(gate string) bool {
	return strings.HasPrefix(gate, "areply:") || strings.HasPrefix(gate, "dreply:")
}

func normalizeRealSID(sid string) string {
	sid = strings.TrimSpace(sid)
	if sid == "" || sid == convoNoSession {
		return ""
	}
	return sid
}

// peekConvoStateForPane looks up the cached conversation state for (sess, pane).
// For tmux sessions opened without an explicit ?pane=, falls back to the legacy
// sess.ID+"\x00" key ONLY when its binding explicitly matches pane.
func (s *Server) peekConvoStateForPane(sess *term.Session, pane string) *convoState {
	if s == nil || sess == nil {
		return nil
	}
	if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
		return st
	}
	if sess.CurrentPersistence() == "tmux" && pane != "" {
		if legacy := s.convos.peek(sess.ID + "\x00"); legacy != nil {
			legacy.mu.Lock()
			ok := legacy.bind != nil && legacy.bind.Pane == pane
			legacy.mu.Unlock()
			if ok {
				return legacy
			}
		}
	}
	return nil
}

// hasActiveOpenCodeBridgeRequestForState checks whether (sess, pane, st) has an
// answerable structured OpenCode Bridge permission request, matching
// attachConversationPermission's live-state requirements (st.reason == "",
// ocService == true, openCodePermissionAllowed, valid session/process context).
func (s *Server) hasActiveOpenCodeBridgeRequestForState(sess *term.Session, pane string, st *convoState, bind *convoBind, stReason string, ocService bool, ocSID string) bool {
	if s == nil || sess == nil || st == nil || bind == nil || stReason != "" || !ocService {
		return false
	}
	ocSID = normalizeRealSID(ocSID)
	if ocSID == "" {
		return false
	}
	if !s.openCodePermissionAllowed(sess.OwnerID, sess.HostID) {
		return false
	}
	pctx := s.permSessionCtx(sess, pane)
	if bind.PID > 0 && bind.Start > 0 {
		pctx.ProcPID = bind.PID
		pctx.ProcStart = bind.Start
	}
	pctx.OCService = true
	pctx.OCSessionID = ocSID
	reqs, _ := s.permHooks.matchAllForConversation(pctx, proto.PermissionAgentOpenCode, "")
	return len(reqs) > 0
}

func (s *Server) shouldRefuseOpenCodeHerdrReply(sess *term.Session, pane, sid string) bool {
	return s.shouldRefuseOpenCodeHerdrReplyWithIdentity(sess, pane, readonlyApprovalIdentity{SID: sid})
}

func (s *Server) shouldRefuseOpenCodeHerdrReplyWithIdentity(sess *term.Session, pane string, id readonlyApprovalIdentity) bool {
	// For /herdr/.../reply, raw terminal keys are refused both whenever A+
	// read-only policy applies AND whenever an active Bridge request exists
	// (Bridge requests must be answered via structured RPC, never raw keys).
	id.ForScreen = true
	ro, _ := s.readonlyApprovalPolicyWithIdentity(sess, pane, "opencode", id)
	return ro
}

// readonlyApprovalPolicy determines whether approval cards for (sess, pane, agent)
// must be rendered as read-only A+ cards and refused for server-side key
// submission.
func (s *Server) readonlyApprovalPolicy(sess *term.Session, pane, agent, sid string) (readonly bool, reason string) {
	return s.readonlyApprovalPolicyWithIdentity(sess, pane, agent, readonlyApprovalIdentity{SID: sid})
}

// readonlyApprovalPolicyWithIdentity enforces screenmatch-no-id-agents-decision-v4 §2:
//   - Antigravity (agy): always A+.
//   - Devin (devin): always A+ in Phase A.
//   - OpenCode:
//   - cached version evidence MUST be bound to the current pane, process
//     identity (PID/Start/TerminalID), and session ID (st.bind != nil);
//   - with an active answerable Bridge structured request -> structured RPC
//     in conversation view (ForScreen=false), or A+ read-only on screen-only
//     endpoints (ForScreen=true) that cannot render Bridge RPC cards;
//   - 2.0-2.4 standalone (or lacking answerable Bridge) -> A+;
//   - 2.5+ or 1.x standalone (verified bound schema "v25" or "v1") -> unchanged;
//   - unverified version or evidence conflict -> A+.
//   - Claude Code / Codex: unchanged unless explicit conflict.
//   - Unknown / unverified agent: A+.
func (s *Server) readonlyApprovalPolicyWithIdentity(sess *term.Session, pane, agent string, id readonlyApprovalIdentity) (readonly bool, reason string) {
	kind := canonicalAgentKind(agent)
	// When a herdr snapshot has not labeled hp.Agent yet on a screen-only
	// endpoint (ForScreen=true), recover the bound agent kind (agy, devin,
	// opencode) from cached conversation state when its TerminalID matches.
	if kind == "" && id.ForScreen && s != nil && sess != nil {
		if st := s.peekConvoStateForPane(sess, pane); st != nil {
			st.mu.Lock()
			stAgent := canonicalAgentKind(st.agent)
			var bindTerm string
			hasBind := st.bind != nil
			if hasBind {
				if stAgent == "" {
					stAgent = canonicalAgentKind(st.bind.Agent)
				}
				bindTerm = sanitizeTermID(st.bind.TerminalID)
			}
			st.mu.Unlock()
			if hasBind && (stAgent == "agy" || stAgent == "devin" || stAgent == "opencode") {
				wantTerm := sanitizeTermID(id.TerminalID)
				if wantTerm == "" && sess.CurrentPersistence() == "herdr" && pane != "" {
					if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok {
						wantTerm = sanitizeTermID(hp.TerminalID)
					}
				}
				if wantTerm == "" || bindTerm == "" || wantTerm == bindTerm {
					kind = stAgent
				}
			}
		}
	}
	switch kind {
	case "agy":
		if s == nil || !s.screenMatchV2On() {
			return true, "agy"
		}
		if sess != nil {
			wantSID := normalizeRealSID(id.SID)
			wantTerm := sanitizeTermID(id.TerminalID)
			var hp herdr.Pane
			hasHP := false
			if sess.CurrentPersistence() == "herdr" && pane != "" {
				hp, hasHP = s.herdrSocks.paneOf(sess.ID, pane)
				if hasHP {
					if hpAgent := canonicalAgentKind(hp.Agent); hpAgent != "" && hpAgent != "agy" {
						return true, "evidence_conflict"
					}
					if hpTerm := sanitizeTermID(hp.TerminalID); hpTerm != "" {
						if wantTerm != "" && wantTerm != hpTerm {
							return true, "evidence_conflict"
						}
						wantTerm = hpTerm
					}
					if hpSID := normalizeRealSID(agentSession(hp)); hpSID != "" {
						if wantSID != "" && wantSID != hpSID {
							return true, "evidence_conflict"
						}
						wantSID = hpSID
					}
				}
			}
			if st := s.peekConvoStateForPane(sess, pane); st != nil {
				st.mu.Lock()
				stAgent := canonicalAgentKind(st.agent)
				stSID := normalizeRealSID(st.sid)
				var bindCopy convoBind
				hasBind := st.bind != nil
				if hasBind {
					bindCopy = *st.bind
					if stSID == "" {
						stSID = normalizeRealSID(bindCopy.Session)
					}
				}
				st.mu.Unlock()
				if (stAgent != "" && stAgent != "agy") || (hasBind && bindCopy.Agent != "" && canonicalAgentKind(bindCopy.Agent) != "agy") {
					return true, "evidence_conflict"
				}
				if pane != "" && hasBind && bindCopy.Pane != "" && bindCopy.Pane != pane {
					return true, "evidence_conflict"
				}
				if wantSID != "" && stSID != "" && stSID != wantSID {
					return true, "evidence_conflict"
				}
				if id.PID > 0 && hasBind && bindCopy.PID > 0 && (bindCopy.PID != id.PID || (id.Start > 0 && bindCopy.Start > 0 && bindCopy.Start != id.Start)) {
					return true, "evidence_conflict"
				}
				if wantTerm != "" && hasBind && bindCopy.TerminalID != "" && sanitizeTermID(bindCopy.TerminalID) != wantTerm {
					return true, "evidence_conflict"
				}
				if sess.CurrentPersistence() == "herdr" && pane != "" {
					if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
						locSID := normalizeRealSID(loc.sid)
						if (loc.agent != "" && canonicalAgentKind(loc.agent) != "agy") ||
							(locSID != "" && ((wantSID != "" && locSID != wantSID) || (stSID != "" && locSID != stSID))) ||
							(hasBind && loc.pid > 0 && bindCopy.PID > 0 && (loc.pid != bindCopy.PID || (loc.start > 0 && bindCopy.Start > 0 && loc.start != bindCopy.Start))) ||
							(hasBind && loc.termID != "" && bindCopy.TerminalID != "" && sanitizeTermID(loc.termID) != sanitizeTermID(bindCopy.TerminalID)) {
							return true, "evidence_conflict"
						}
					}
				}
			} else if sess.CurrentPersistence() == "herdr" && pane != "" {
				if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
					locSID := normalizeRealSID(loc.sid)
					if (loc.agent != "" && canonicalAgentKind(loc.agent) != "agy") ||
						(locSID != "" && wantSID != "" && locSID != wantSID) ||
						(wantTerm != "" && loc.termID != "" && sanitizeTermID(loc.termID) != wantTerm) {
						return true, "evidence_conflict"
					}
				}
			}
		}
		return false, ""
	case "devin":
		if sess != nil && pane != "" {
			if st := s.peekConvoStateForPane(sess, pane); st != nil {
				st.mu.Lock()
				stReason := st.reason
				st.mu.Unlock()
				if stReason == convoNotTold {
					return true, "evidence_conflict"
				}
			}
		}
		return true, "devin"
	case "opencode":
		if s == nil || sess == nil {
			return true, "unverified_version"
		}
		st := s.peekConvoStateForPane(sess, pane)
		if st == nil {
			return true, "unverified_version"
		}
		st.mu.Lock()
		stAgent := st.agent
		stReason := st.reason
		stService := st.ocService
		stSID := normalizeRealSID(st.sid)
		var bindCopy convoBind
		hasBind := st.bind != nil
		if hasBind {
			bindCopy = *st.bind
			if stSID == "" {
				stSID = normalizeRealSID(bindCopy.Session)
			}
		}
		var ocSchema string
		if oc, ok := st.parser.(*convo.OpenCode); ok && oc != nil {
			ocSchema = oc.Schema()
		}
		st.mu.Unlock()
		if !hasBind {
			return true, "unverified_version"
		}
		if (stAgent != "" && stAgent != "opencode") || (bindCopy.Agent != "" && bindCopy.Agent != "opencode") {
			return true, "evidence_conflict"
		}
		if stReason != "" && stReason != convoNoLog {
			return true, "evidence_conflict"
		}
		// Pane binding check.
		if pane != "" {
			if bindCopy.Pane != "" && bindCopy.Pane != pane {
				return true, "evidence_conflict"
			}
			if sess.CurrentPersistence() == "tmux" && bindCopy.Pane != pane {
				return true, "evidence_conflict"
			}
		}
		// Caller SID check.
		wantSID := normalizeRealSID(id.SID)
		if wantSID != "" {
			if stSID == "" || stSID != wantSID {
				return true, "evidence_conflict"
			}
		}
		// Caller PID/Start/TerminalID check.
		if id.PID > 0 {
			if bindCopy.PID <= 0 {
				return true, "unverified_version"
			}
			if bindCopy.PID != id.PID || (id.Start > 0 && bindCopy.Start > 0 && bindCopy.Start != id.Start) {
				return true, "evidence_conflict"
			}
		}
		if wantTerm := sanitizeTermID(id.TerminalID); wantTerm != "" && bindCopy.TerminalID != "" && sanitizeTermID(bindCopy.TerminalID) != wantTerm {
			return true, "evidence_conflict"
		}
		// Cross-check against live herdr pane metadata & located process tracking.
		if sess.CurrentPersistence() == "herdr" && pane != "" {
			if hp, hasHP := s.herdrSocks.paneOf(sess.ID, pane); hasHP {
				if hpAgent := canonicalAgentKind(hp.Agent); hpAgent != "" && hpAgent != "opencode" {
					return true, "evidence_conflict"
				}
				if hpTerm := sanitizeTermID(hp.TerminalID); hpTerm != "" && bindCopy.TerminalID != "" && sanitizeTermID(bindCopy.TerminalID) != hpTerm {
					return true, "evidence_conflict"
				}
				if hpSID := normalizeRealSID(agentSession(hp)); hpSID != "" {
					if stSID == "" || stSID != hpSID {
						return true, "evidence_conflict"
					}
				}
			}
			if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
				if loc.agent != "" && loc.agent != "opencode" {
					return true, "evidence_conflict"
				}
				if loc.pid > 0 && bindCopy.PID > 0 && (loc.pid != bindCopy.PID || (loc.start > 0 && bindCopy.Start > 0 && loc.start != bindCopy.Start)) {
					return true, "evidence_conflict"
				}
				if loc.termID != "" && bindCopy.TerminalID != "" && sanitizeTermID(loc.termID) != sanitizeTermID(bindCopy.TerminalID) {
					return true, "evidence_conflict"
				}
			}
		}
		if stService && s.hasActiveOpenCodeBridgeRequestForState(sess, pane, st, &bindCopy, stReason, stService, stSID) {
			if id.ForScreen {
				return true, "opencode_bridge_in_convo"
			}
			return false, ""
		}
		switch ocSchema {
		case "v20_24":
			return true, "opencode_standalone_v20_24"
		case "v25", "v1":
			return false, ""
		default:
			return true, "unverified_version"
		}
	case "claude", "codex":
		return false, ""
	default:
		if kind == "" {
			return false, ""
		}
		return true, "unverified_version"
	}
}

// agyReadonlyTailCommand reads the last tailBytes of an Antigravity CLI
// transcript_full.jsonl file (refusing symlinks on the file and parent dir).
func agyReadonlyTailCommand(logPath string, tailBytes int) string {
	if tailBytes <= 0 {
		tailBytes = agyReadonlyTailBytes
	}
	return "sh -c " + sshx.QuoteShell(`[ -f "$1" ] && [ ! -L "$1" ] && [ ! -L "${1%/*}" ] && tail -c `+strconv.Itoa(tailBytes)+` "$1" 2>/dev/null; exit 0`) + " corral " + sshx.QuoteShell(logPath)
}

var (
	agyTranscriptHookMu    sync.RWMutex
	agyTranscriptTailHook  func(ctx context.Context, sess *term.Session, logPath string) ([]byte, bool)
	agyLogFlushRetryDelays = []time.Duration{150 * time.Millisecond, 300 * time.Millisecond, 550 * time.Millisecond}
)

func agyLogFlushRetryDelaysSnapshot() []time.Duration {
	agyTranscriptHookMu.RLock()
	delays := append([]time.Duration(nil), agyLogFlushRetryDelays...)
	agyTranscriptHookMu.RUnlock()
	return delays
}

// refreshAgyPaneBinding forces an immediate on-demand locateConvo for an agy
// pane so Turn-1 dialogs that appear before the next conversation poll can
// pick up the newly created transcript_full.jsonl without waiting for cached
// scan TTLs.
func (s *Server) refreshAgyPaneBinding(ctx context.Context, sess *term.Session, pane string) {
	if s == nil || sess == nil || sess.Client() == nil || pane == "" || ctx.Err() != nil {
		return
	}
	held := s.convos.get(convoStateKey(sess, pane))
	defer held.done()
	held.mu.Lock()
	held.scanAfter = s.locateNow()
	err := s.locateConvo(ctx, sess, held, pane)
	if err == nil {
		s.recordConvoHintBinding(sess, pane, held)
	}
	held.mu.Unlock()
}

// readAgyTranscriptTailBytes reads the last agyReadonlyTailBytes of an
// Antigravity CLI transcript_full.jsonl file using the single reviewed
// sshx.Exec call site (or agyTranscriptTailHook in tests).
func (s *Server) readAgyTranscriptTailBytes(ctx context.Context, sess *term.Session, logPath string) ([]byte, bool) {
	agyTranscriptHookMu.RLock()
	hook := agyTranscriptTailHook
	agyTranscriptHookMu.RUnlock()
	if hook != nil {
		return hook(ctx, sess, logPath)
	}
	logPath = strings.TrimSpace(logPath)
	if logPath == "" || sess == nil || sess.Client() == nil {
		return nil, false
	}
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sshx.Exec(tctx, sess.Client(), agyReadonlyTailCommand(logPath, agyReadonlyTailBytes), agyReadonlyTailBytes+64, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil || len(bytes.TrimSpace(res.Out)) == 0 {
		return nil, false
	}
	return res.Out, true
}

func agyReadonlySummaryFromBytes(raw []byte, cwd string) readonlyApprovalSummary {
	empty := readonlyApprovalSummary{Complete: false, Source: "none"}
	if len(bytes.TrimSpace(raw)) == 0 {
		return empty
	}
	got := convo.ExtractAgyPendingApproval(raw)
	if !got.Complete {
		if len(got.Candidates) == 0 {
			return empty
		}
		cands := make([]readonlyApprovalCandidate, 0, len(got.Candidates))
		for _, c := range got.Candidates {
			candCWD := c.CWD
			if candCWD == "" {
				candCWD = strings.TrimSpace(cwd)
			}
			cands = append(cands, readonlyApprovalCandidate{
				ToolName:      c.ToolName,
				Command:       c.Command,
				CWD:           candCWD,
				Description:   c.Description,
				BypassSandbox: c.BypassSandbox,
			})
		}
		return readonlyApprovalSummary{
			Complete:   false,
			Candidates: cands,
			Source:     "agy_log",
		}
	}
	if got.CWD == "" {
		got.CWD = strings.TrimSpace(cwd)
	}
	return readonlyApprovalSummary{
		Complete:           true,
		ToolName:           got.ToolName,
		Command:            got.Command,
		CWD:                got.CWD,
		Description:        got.Description,
		BypassSandbox:      got.BypassSandbox,
		ToolInput:          got.ToolInput,
		ToolInputTruncated: got.ToolInputTruncated,
		Asks:               got.Asks,
		Source:             "agy_log",
	}
}

func (s *Server) agySummaryFromBytesOrRead(ctx context.Context, sess *term.Session, pane, logPath, sid, cwd, termID string, raw []byte) readonlyApprovalSummary {
	if len(bytes.TrimSpace(raw)) > 0 {
		if sum := agyReadonlySummaryFromBytes(raw, cwd); sum.Complete || len(sum.Candidates) > 0 {
			return sum
		}
	}
	return s.readAgyReadonlySummary(ctx, sess, pane, logPath, sid, cwd, termID)
}

// resolveAgyHerdrBinding extracts verified Antigravity CLI session ID,
// transcript_full.jsonl path, cwd, and bound process identity for (sess, pane)
// from cached conversation/locate state, failing closed on conflicts.
func (s *Server) resolveAgyHerdrBinding(sess *term.Session, pane string, hp herdr.Pane) (sid, logPath, cwd string, pid, start int64, ok bool) {
	if s == nil || sess == nil || pane == "" {
		return "", "", "", 0, 0, false
	}
	hpSID := normalizeRealSID(agentSession(hp))
	hpTerm := sanitizeTermID(hp.TerminalID)
	hpCWD := strings.TrimSpace(hp.WorkCwd())

	var stSID, stLog, stCWD string
	var stPID, stStart int64
	if st := s.peekConvoStateForPane(sess, pane); st != nil {
		st.mu.Lock()
		stAgent := canonicalAgentKind(st.agent)
		stLog = strings.TrimSpace(st.log)
		stSID = normalizeRealSID(st.sid)
		var bindCopy convoBind
		hasBind := st.bind != nil
		if hasBind {
			bindCopy = *st.bind
			if stSID == "" {
				stSID = normalizeRealSID(bindCopy.Session)
			}
		}
		st.mu.Unlock()
		if (stAgent != "" && stAgent != "agy") || (hasBind && bindCopy.Agent != "" && canonicalAgentKind(bindCopy.Agent) != "agy") {
			return "", "", "", 0, 0, false
		}
		if hasBind && hpTerm != "" && bindCopy.TerminalID != "" && sanitizeTermID(bindCopy.TerminalID) != hpTerm {
			return "", "", "", 0, 0, false
		}
		if hasBind {
			stCWD = strings.TrimSpace(bindCopy.cwd)
			stPID = bindCopy.PID
			stStart = bindCopy.Start
		}
	}
	var locSID, locLog string
	var locPID, locStart int64
	if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
		if loc.agent != "" && canonicalAgentKind(loc.agent) != "agy" {
			return "", "", "", 0, 0, false
		}
		if hpTerm != "" && loc.termID != "" && sanitizeTermID(loc.termID) != hpTerm {
			return "", "", "", 0, 0, false
		}
		if stPID > 0 && loc.pid > 0 && (loc.pid != stPID || (stStart > 0 && loc.start > 0 && loc.start != stStart)) {
			return "", "", "", 0, 0, false
		}
		locSID = normalizeRealSID(loc.sid)
		locLog = strings.TrimSpace(loc.log)
		locPID = loc.pid
		locStart = loc.start
	}
	// Multi-source SID agreement check.
	for _, cand := range []string{hpSID, stSID, locSID} {
		if cand == "" {
			continue
		}
		if sid == "" {
			sid = cand
		} else if sid != cand {
			return "", "", "", 0, 0, false
		}
	}
	logPath = stLog
	if logPath == "" {
		logPath = locLog
	}
	cwd = stCWD
	if cwd == "" {
		cwd = hpCWD
	}
	pid, start = stPID, stStart
	if pid <= 0 {
		pid, start = locPID, locStart
	}
	if sid == "" || logPath == "" {
		return "", "", cwd, pid, start, false
	}
	return sid, logPath, cwd, pid, start, true
}

func (s *Server) readAgyReadonlySummary(ctx context.Context, sess *term.Session, pane, logPath, sid, cwd, termID string) readonlyApprovalSummary {
	empty := readonlyApprovalSummary{Complete: false, Source: "none"}
	if s == nil || sess == nil {
		return empty
	}
	wantSID := normalizeRealSID(sid)
	wantTerm := sanitizeTermID(termID)
	hpCWD := ""
	if sess.CurrentPersistence() == "herdr" && pane != "" {
		if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok {
			hpCWD = strings.TrimSpace(hp.WorkCwd())
			if hpTerm := sanitizeTermID(hp.TerminalID); hpTerm != "" {
				if wantTerm != "" && wantTerm != hpTerm {
					return empty
				}
				wantTerm = hpTerm
			}
			if hpSID := normalizeRealSID(agentSession(hp)); hpSID != "" {
				if wantSID != "" && wantSID != hpSID {
					return empty
				}
				wantSID = hpSID
			}
		}
	}
	if st := s.peekConvoStateForPane(sess, pane); st != nil {
		st.mu.Lock()
		stAgent := st.agent
		stLog := st.log
		stSID := normalizeRealSID(st.sid)
		var bindCopy convoBind
		hasBind := st.bind != nil
		if hasBind {
			bindCopy = *st.bind
			if stSID == "" {
				stSID = normalizeRealSID(bindCopy.Session)
			}
		}
		st.mu.Unlock()
		if stAgent == "agy" {
			mismatch := false
			if wantSID != "" && stSID != wantSID {
				mismatch = true
			}
			if !mismatch && hasBind {
				if wantTerm != "" && bindCopy.TerminalID != "" && sanitizeTermID(bindCopy.TerminalID) != wantTerm {
					mismatch = true
				}
			}
			if !mismatch && sess.CurrentPersistence() == "herdr" && pane != "" {
				if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
					locSID := normalizeRealSID(loc.sid)
					if (loc.agent != "" && loc.agent != "agy") ||
						(locSID != "" && ((wantSID != "" && locSID != wantSID) || (stSID != "" && locSID != stSID))) ||
						(hasBind && loc.pid > 0 && bindCopy.PID > 0 && (loc.pid != bindCopy.PID || (loc.start > 0 && bindCopy.Start > 0 && loc.start != bindCopy.Start))) ||
						(hasBind && loc.termID != "" && bindCopy.TerminalID != "" && sanitizeTermID(loc.termID) != sanitizeTermID(bindCopy.TerminalID)) {
						mismatch = true
					}
				}
			}
			if mismatch {
				return empty
			}
			if strings.TrimSpace(logPath) == "" {
				logPath = stLog
			}
			if strings.TrimSpace(cwd) == "" && hasBind {
				cwd = bindCopy.cwd
			}
		}
	} else if sess.CurrentPersistence() == "herdr" && pane != "" {
		if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
			locSID := normalizeRealSID(loc.sid)
			if (loc.agent != "" && loc.agent != "agy") ||
				(locSID != "" && wantSID != "" && locSID != wantSID) ||
				(wantTerm != "" && loc.termID != "" && sanitizeTermID(loc.termID) != wantTerm) {
				return empty
			}
			if strings.TrimSpace(logPath) == "" {
				logPath = strings.TrimSpace(loc.log)
			}
		}
	}
	if strings.TrimSpace(cwd) == "" {
		cwd = hpCWD
	}
	raw, ok := s.readAgyTranscriptTailBytes(ctx, sess, logPath)
	if !ok {
		return empty
	}
	return agyReadonlySummaryFromBytes(raw, cwd)
}

// dvPendingToolQueryScript opens Devin CLI's sessions.db strictly read-only
// (mode=ro) and inspects ONLY the latest assistant message's pending tool_calls
// on sessions.main_chain_id. Returns {"complete":true,...} ONLY when:
//   - every tool result node along the tail carries a non-empty tool_call_id,
//   - exactly one unfinished tool_call exists, and
//   - its command/target is non-empty and <= 65536 characters (never truncated).
const dvPendingToolQueryScript = `import sys
try:
    import sqlite3
except ImportError:
    sys.stdout.write('{"complete":false}\n'); sys.exit(0)
import json, os
from urllib.parse import quote
db, sid = sys.argv[1], sys.argv[2]
if not db:
    base = os.environ.get('XDG_DATA_HOME') or os.path.expanduser('~/.local/share')
    db = os.path.join(base, 'devin', 'cli', 'sessions.db')
def out(o):
    sys.stdout.write(json.dumps(o, ensure_ascii=False, separators=(',', ':')) + '\n')
def num(x):
    return x if isinstance(x, int) and not isinstance(x, bool) else None
if not os.path.isfile(db) or os.path.islink(db):
    out({'complete': False}); sys.exit(0)
TOOL_MAP = {
    'exec': 'Bash',
    'read': 'Read',
    'edit': 'Edit',
    'write': 'Write',
    'grep': 'Grep',
    'find_file_by_name': 'Glob',
    'web_search': 'WebSearch',
    'todo_write': 'TodoWrite',
    'get_output': 'BashOutput',
    'kill_shell': 'KillShell',
}
try:
    c = sqlite3.connect('file:' + quote(db) + '?mode=ro', uri=True, timeout=5, isolation_level=None)
    c.execute('PRAGMA busy_timeout = 5000')
    c.execute('begin')
    cols = [r[1] for r in c.execute('PRAGMA table_info(sessions)').fetchall()]
    want_cols = ['main_chain_id']
    cwd_cols = [col for col in ('working_directory', 'cwd', 'workspace_path', 'directory') if col in cols]
    has_meta = 'metadata' in cols
    sel = want_cols + cwd_cols + (['metadata'] if has_meta else [])
    r = c.execute('select ' + ','.join(sel) + ' from sessions where id = ?', (sid,)).fetchone()
    if not r:
        out({'complete': False}); sys.exit(0)
    tip = num(r[0])
    if tip is None:
        out({'complete': False}); sys.exit(0)
    sess_cwd = ''
    idx = 1
    for _ in cwd_cols:
        if not sess_cwd and isinstance(r[idx], str) and r[idx].strip():
            sess_cwd = r[idx].strip()
        idx += 1
    if not sess_cwd and has_meta and isinstance(r[idx], str) and r[idx]:
        try:
            smd = json.loads(r[idx])
            if isinstance(smd, dict):
                for k in ('working_directory', 'cwd', 'workspace_path', 'directory'):
                    v = smd.get(k)
                    if isinstance(v, str) and v.strip():
                        sess_cwd = v.strip()
                        break
        except ValueError:
            pass
    nodes = {}
    for n, p in c.execute('select node_id, parent_node_id from message_nodes where session_id = ?', (sid,)):
        nodes[n] = num(p)
    done_ids = set()
    seen = set()
    n = tip
    asst_msg = None
    while n is not None and len(seen) < 256:
        if n not in nodes or n in seen:
            out({'complete': False}); sys.exit(0)
        seen.add(n)
        row = c.execute('select length(chat_message), chat_message from message_nodes where session_id = ? and node_id = ?', (sid, n)).fetchone()
        if not row or not isinstance(row[1], str) or (isinstance(row[0], int) and row[0] > (2 << 20)):
            out({'complete': False}); sys.exit(0)
        try:
            m = json.loads(row[1])
        except ValueError:
            out({'complete': False}); sys.exit(0)
        if not isinstance(m, dict):
            out({'complete': False}); sys.exit(0)
        role = m.get('role')
        if role == 'tool':
            cid = m.get('tool_call_id')
            if not isinstance(cid, str) or not cid.strip():
                out({'complete': False}); sys.exit(0)
            done_ids.add(cid)
            n = nodes[n]
            continue
        if role == 'assistant':
            asst_msg = m
            break
        out({'complete': False}); sys.exit(0)
    if not asst_msg:
        out({'complete': False}); sys.exit(0)
    tcs = asst_msg.get('tool_calls')
    if not isinstance(tcs, list) or not tcs:
        out({'complete': False}); sys.exit(0)
    pending = []
    for tc in tcs:
        if not isinstance(tc, dict):
            continue
        cid = tc.get('id')
        if isinstance(cid, str) and cid and cid in done_ids:
            continue
        pending.append(tc)
    if len(pending) != 1:
        out({'complete': False}); sys.exit(0)
    tc = pending[0]
    raw_name = tc.get('name') if isinstance(tc.get('name'), str) else ''
    name = TOOL_MAP.get(raw_name, raw_name).strip()
    args = tc.get('arguments')
    if isinstance(args, str):
        try:
            args = json.loads(args)
        except ValueError:
            args = None
    if not name or not isinstance(args, dict):
        out({'complete': False}); sys.exit(0)
    def pick(*keys):
        for k in keys:
            v = args.get(k)
            if isinstance(v, str) and v.strip():
                return v
        return ''
    cwd = pick('workdir', 'cwd', 'working_directory', 'directory').strip() or sess_cwd
    if name == 'Bash':
        cmd = pick('command')
    elif name in ('Read', 'Write', 'Edit'):
        cmd = pick('path', 'file_path', 'target_file')
    elif name == 'Grep':
        cmd = pick('pattern', 'query')
    elif name == 'Glob':
        cmd = pick('pattern')
    else:
        cmd = pick('command', 'path', 'file_path', 'query', 'pattern', 'url')
    if not cmd.strip() or len(cmd) > 65536:
        out({'complete': False}); sys.exit(0)
    out({'complete': True, 'tool_name': name[:128], 'command': cmd, 'cwd': cwd[:4096]})
except sqlite3.Error:
    out({'complete': False})
`

func dvPendingToolCommand(db, sid string) string {
	sh := `command -v python3 >/dev/null 2>&1 || { printf '{"complete":false}\n'; exit 0; }
exec python3 -I -c ` + sshx.QuoteShell(dvPendingToolQueryScript) + ` "$@"`
	return "sh -c " + sshx.QuoteShell(sh) + " corral " + sshx.QuoteShell(db) + " " + sshx.QuoteShell(sid)
}

func (s *Server) readDevinReadonlySummary(ctx context.Context, sess *term.Session, pane, dbPath, callerSID, cwd, termID string) readonlyApprovalSummary {
	empty := readonlyApprovalSummary{Complete: false, Source: "none"}
	if s == nil || sess == nil {
		return empty
	}
	normCaller := normalizeRealSID(callerSID)
	wantTerm := sanitizeTermID(termID)
	var normStSID, normHerdrSID, normLocSID string
	var stDB, stCWD, hpCWD string

	if sess.CurrentPersistence() == "herdr" && pane != "" {
		if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok {
			hpCWD = strings.TrimSpace(hp.WorkCwd())
			if hpTerm := sanitizeTermID(hp.TerminalID); hpTerm != "" {
				if wantTerm != "" && wantTerm != hpTerm {
					return empty
				}
				wantTerm = hpTerm
			}
			if hsid := normalizeRealSID(agentSession(hp)); devinSessionID.MatchString(hsid) {
				normHerdrSID = hsid
			}
		}
	}
	if st := s.peekConvoStateForPane(sess, pane); st != nil {
		st.mu.Lock()
		stAgent := st.agent
		stReason := st.reason
		stLog := st.log
		stSIDRaw := normalizeRealSID(st.sid)
		var bindCopy convoBind
		hasBind := st.bind != nil
		if hasBind {
			bindCopy = *st.bind
			if stSIDRaw == "" {
				stSIDRaw = normalizeRealSID(bindCopy.Session)
			}
		}
		st.mu.Unlock()
		if stAgent == "devin" {
			if stReason == convoNotTold {
				return empty
			}
			if hasBind && wantTerm != "" && bindCopy.TerminalID != "" && sanitizeTermID(bindCopy.TerminalID) != wantTerm {
				return empty
			}
			if sess.CurrentPersistence() == "herdr" && pane != "" {
				if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
					if (loc.agent != "" && loc.agent != "devin") ||
						(wantTerm != "" && loc.termID != "" && sanitizeTermID(loc.termID) != wantTerm) ||
						(hasBind && loc.pid > 0 && bindCopy.PID > 0 && (loc.pid != bindCopy.PID || (loc.start > 0 && bindCopy.Start > 0 && loc.start != bindCopy.Start))) ||
						(hasBind && loc.termID != "" && bindCopy.TerminalID != "" && sanitizeTermID(loc.termID) != sanitizeTermID(bindCopy.TerminalID)) {
						return empty
					}
					normLocSID = normalizeRealSID(loc.sid)
				}
			}
			normStSID = stSIDRaw
			stDB = stLog
			if hasBind {
				stCWD = bindCopy.cwd
			}
		}
	} else if sess.CurrentPersistence() == "herdr" && pane != "" {
		if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
			if (loc.agent != "" && loc.agent != "devin") ||
				(wantTerm != "" && loc.termID != "" && sanitizeTermID(loc.termID) != wantTerm) {
				return empty
			}
			normLocSID = normalizeRealSID(loc.sid)
		}
	}

	// Multi-way SID consistency check: callerSID, lock-cached stSID, herdrSID, and locatedProc SID.
	// Any disagreement between two non-empty sources fails closed to incomplete.
	resolvedSID := ""
	for _, cand := range []string{normCaller, normStSID, normHerdrSID, normLocSID} {
		if cand == "" {
			continue
		}
		if resolvedSID == "" {
			resolvedSID = cand
		} else if resolvedSID != cand {
			return empty
		}
	}
	if dbPath == "" {
		dbPath = stDB
	}
	if strings.TrimSpace(cwd) == "" {
		cwd = stCWD
	}
	if strings.TrimSpace(cwd) == "" {
		cwd = hpCWD
	}
	if !devinSessionID.MatchString(resolvedSID) || sess.Client() == nil {
		return empty
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sshx.Exec(qctx, sess.Client(), dvPendingToolCommand(dbPath, resolvedSID), dvPendingReadMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil || len(bytes.TrimSpace(res.Out)) == 0 {
		return empty
	}
	var parsed struct {
		Complete bool   `json:"complete"`
		ToolName string `json:"tool_name"`
		Command  string `json:"command"`
		CWD      string `json:"cwd"`
	}
	if json.Unmarshal(bytes.TrimSpace(res.Out), &parsed) != nil || !parsed.Complete || strings.TrimSpace(parsed.ToolName) == "" || strings.TrimSpace(parsed.Command) == "" {
		return empty
	}
	resCWD := strings.TrimSpace(parsed.CWD)
	if resCWD == "" {
		resCWD = strings.TrimSpace(cwd)
	}
	return readonlyApprovalSummary{
		Complete: true,
		ToolName: parsed.ToolName,
		Command:  parsed.Command,
		CWD:      resCWD,
		Source:   "devin_db",
	}
}

func (s *Server) attachReadonlyApprovalFieldsWithIdentity(ctx context.Context, sess *term.Session, pane, agent, logPath, cwd string, id readonlyApprovalIdentity, resp map[string]any) bool {
	id.ForScreen = true
	readonly, reason := s.readonlyApprovalPolicyWithIdentity(sess, pane, agent, id)
	if !readonly {
		return false
	}
	var summary readonlyApprovalSummary
	switch reason {
	case "agy":
		summary = s.readAgyReadonlySummary(ctx, sess, pane, logPath, id.SID, cwd, id.TerminalID)
	case "devin":
		summary = s.readDevinReadonlySummary(ctx, sess, pane, logPath, id.SID, cwd, id.TerminalID)
	default:
		summary = readonlyApprovalSummary{Complete: false, Source: "none"}
	}
	resp["approval_readonly"] = true
	resp["approval_readonly_reason"] = reason
	resp["approval_summary"] = summary
	return true
}
