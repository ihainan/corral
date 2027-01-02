package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// inboxSummaryBackfillDelay is the brief delay before reading a finished
// agent's log/conversation cache for summary backfill so the log flushes and
// the newly created inbox_deliveries row is committed. Overridable in tests.
var inboxSummaryBackfillDelay = 250 * time.Millisecond

// herdrFocusedDoneTracker remembers panes that transitioned directly from
// working/blocked -> idle (which herdr emits for its internal FocusedPane
// instead of working -> done), so watchHerdr still records a real Inbox v2
// delivery without fabricating deliveries for initial static idle panes.
type herdrFocusedDoneTracker struct {
	mu    sync.Mutex
	marks map[string]string // paneID -> opaqueTurnMark or "__wm__"
}

func newHerdrFocusedDoneTracker() *herdrFocusedDoneTracker {
	return &herdrFocusedDoneTracker{marks: make(map[string]string)}
}

func (t *herdrFocusedDoneTracker) recordTransition(tr herdr.Transition) {
	if t == nil {
		return
	}
	paneID := strings.TrimSpace(tr.Pane.ID)
	if paneID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr.Pane.Exited || tr.To == herdr.StatusWorking || tr.To == herdr.StatusBlocked || tr.To == herdr.StatusGone {
		delete(t.marks, paneID)
		return
	}
	if (tr.From == herdr.StatusWorking || tr.From == herdr.StatusBlocked) && tr.To == herdr.StatusIdle {
		mk := opaqueTurnMark(statusMark(tr.Pane))
		if mk == "" {
			mk = "__wm__"
		}
		if t.marks == nil {
			t.marks = make(map[string]string)
		}
		t.marks[paneID] = mk
	}
}

func (t *herdrFocusedDoneTracker) consume(paneID string) (string, bool) {
	if t == nil || paneID == "" {
		return "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	mk, ok := t.marks[paneID]
	if ok {
		delete(t.marks, paneID)
	}
	return mk, ok
}

// deferredBgCompletion remembers a live pane's completed turn that was
// deferred because non-daemon background commands, timers, or subagents were
// still running when the turn ended, so when BgCmds/Bg drops 1 -> 0 while the
// pane stays idle (without waking into a new working turn), the deferred
// completion is delivered once cleanly.
type deferredBgCompletion struct {
	session     string
	termID      string
	mark        string
	fromFocused bool
	hadBgCmd    bool
}

// hasActiveInboxBgWork reports whether an agent still has active non-daemon
// background commands, timers, or subagents running or being probed.
func hasActiveInboxBgWork(ag herdrAgent) bool {
	return ag.Bg == bgRunning || ag.Bg == bgChecking ||
		ag.BgN > 0 || ag.BgCmds > 0 ||
		len(ag.BgCmdList) > 0 || len(ag.BgAgentList) > 0
}

func hasInboxBgCmdWork(ag herdrAgent) bool {
	return ag.BgCmds > 0 || len(ag.BgCmdList) > 0 || len(ag.BgAgentList) > 0
}

func normalizeDeferredBgMark(vals ...string) string {
	for _, v := range vals {
		s := strings.TrimSpace(v)
		if s == "" || s == "__wm__" {
			continue
		}
		return opaqueTurnMark(s)
	}
	return ""
}

// applyHerdrFocusedAndDeferredBgCompletions reconciles focused working->idle
// completions and bg-deferred completions on told.Workspaces before Inbox v2
// delivery recording. Returns focusedCompletedPanes (paneID -> session) only
// for panes that actually promote to a deliverable completion on this frame.
func applyHerdrFocusedAndDeferredBgCompletions(
	workspaces []herdrWorkspace,
	rawStatusByPane map[string]string,
	rawMarkByPane map[string]string,
	skipDeliveryByPane map[string]bool,
	rounds *seenRounds,
	focusedDone *herdrFocusedDoneTracker,
	deferredBgDone map[string]deferredBgCompletion,
	cmdsFresh bool,
) map[string]string {
	var focusedCompletedPanes map[string]string
	livePanes := make(map[string]bool)

	for wi := range workspaces {
		for ai := range workspaces[wi].Agents {
			ag := &workspaces[wi].Agents[ai]
			if ag.PaneID == "" || ag.Exited {
				continue
			}
			livePanes[ag.PaneID] = true

			if ag.Interrupted || strings.TrimSpace(ag.Failed) != "" {
				delete(deferredBgDone, ag.PaneID)
				continue
			}

			effStatus := strings.TrimSpace(rawStatusByPane[ag.PaneID])
			if effStatus == "" {
				effStatus = strings.TrimSpace(ag.Status)
			}
			if isActiveInboxStatus(effStatus) || isActiveInboxStatus(ag.Status) {
				delete(deferredBgDone, ag.PaneID)
				continue
			}

			priorSuppressed := func(mark string) bool {
				if skipDeliveryByPane != nil && skipDeliveryByPane[ag.PaneID] {
					return true
				}
				if rounds != nil && rounds.isPriorSeenOrSuppressed(ag.PaneID, ag.Round, ag.Session, mark) {
					return true
				}
				return false
			}

			if hasActiveInboxBgWork(*ag) {
				if mk, ok := focusedDone.consume(ag.PaneID); ok {
					if !priorSuppressed(ag.Mark) {
						deferredBgDone[ag.PaneID] = deferredBgCompletion{
							session:     ag.Session,
							termID:      sanitizeTermID(ag.TerminalID),
							mark:        normalizeDeferredBgMark(mk, rawMarkByPane[ag.PaneID], ag.TurnMark, ag.Mark),
							fromFocused: true,
							hadBgCmd:    hasInboxBgCmdWork(*ag),
						}
					}
					continue
				}
				if (effStatus == herdr.StatusDone || ag.Status == herdr.StatusDone) && !priorSuppressed(ag.Mark) {
					prev := deferredBgDone[ag.PaneID]
					deferredBgDone[ag.PaneID] = deferredBgCompletion{
						session:     firstNonEmptyStr(ag.Session, prev.session),
						termID:      firstNonEmptyStr(sanitizeTermID(ag.TerminalID), prev.termID),
						mark:        firstNonEmptyStr(normalizeDeferredBgMark(rawMarkByPane[ag.PaneID], ag.TurnMark, ag.Mark), prev.mark),
						fromFocused: prev.fromFocused,
						hadBgCmd:    prev.hadBgCmd || hasInboxBgCmdWork(*ag),
					}
				} else if prev, exists := deferredBgDone[ag.PaneID]; exists {
					if hasInboxBgCmdWork(*ag) && !prev.hadBgCmd {
						prev.hadBgCmd = true
						deferredBgDone[ag.PaneID] = prev
					}
				}
				continue
			}

			if ag.Status == herdr.StatusIdle {
				if mk, ok := focusedDone.consume(ag.PaneID); ok {
					delete(deferredBgDone, ag.PaneID)
					if !priorSuppressed(ag.Mark) {
						rawStatusByPane[ag.PaneID] = herdr.StatusDone
						if mk != "" && mk != "__wm__" && rawMarkByPane[ag.PaneID] == "" {
							rawMarkByPane[ag.PaneID] = mk
						}
						if focusedCompletedPanes == nil {
							focusedCompletedPanes = make(map[string]string)
						}
						focusedCompletedPanes[ag.PaneID] = ag.Session
					}
					continue
				}
			}

			if def, ok := deferredBgDone[ag.PaneID]; ok {
				if def.hadBgCmd && !cmdsFresh {
					// Transient cmdProber probe error: keep deferred (hold raw
					// StatusDone panes as working AND annotate ag.Bg = bgChecking
					// on published Meta so frontend suppresses provisional done
					// cards) until a fresh scan confirms background tasks ended.
					rawStatusByPane[ag.PaneID] = herdr.StatusWorking
					if ag.Bg != bgRunning {
						ag.Bg = bgChecking
					}
					continue
				}
				delete(deferredBgDone, ag.PaneID)
				termOK := def.termID == "" || sanitizeTermID(ag.TerminalID) == "" || def.termID == sanitizeTermID(ag.TerminalID)
				sessOK := def.session == "" || ag.Session == "" || normalizeSessionID(def.session) == normalizeSessionID(ag.Session)
				if !termOK || !sessOK {
					continue
				}
				checkMark := firstNonEmptyStr(def.mark, ag.Mark)
				if priorSuppressed(checkMark) {
					continue
				}
				if ag.Status == herdr.StatusIdle {
					rawStatusByPane[ag.PaneID] = herdr.StatusDone
					if def.mark != "" && def.mark != "__wm__" {
						rawMarkByPane[ag.PaneID] = def.mark
					}
					if def.fromFocused {
						if focusedCompletedPanes == nil {
							focusedCompletedPanes = make(map[string]string)
						}
						focusedCompletedPanes[ag.PaneID] = ag.Session
					}
				} else if ag.Status == herdr.StatusDone || effStatus == herdr.StatusDone {
					if def.mark != "" && def.mark != "__wm__" && rawMarkByPane[ag.PaneID] == "" {
						rawMarkByPane[ag.PaneID] = def.mark
					}
					if def.fromFocused {
						if focusedCompletedPanes == nil {
							focusedCompletedPanes = make(map[string]string)
						}
						focusedCompletedPanes[ag.PaneID] = ag.Session
					}
				}
			}
		}
	}

	for paneID := range deferredBgDone {
		if !livePanes[paneID] {
			delete(deferredBgDone, paneID)
		}
	}
	return focusedCompletedPanes
}

// opaqueTurnMark converts a raw internal turn identifier (e.g. herdr's
// "term_6600...#200" or tmux's "4242:987654#turn-abc") into a deterministic,
// opaque public token ("tm1:<24 hex>") so raw internal terminal IDs are never
// leaked over JSON. Already-normalized prefixes ("seq:", "exit:", "tm1:") pass
// through unchanged.
func opaqueTurnMark(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "seq:") || strings.HasPrefix(s, "exit:") || strings.HasPrefix(s, "tm1:") {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return "tm1:" + hex.EncodeToString(sum[:12])
}

func isActiveInboxStatus(status string) bool {
	s := strings.TrimSpace(status)
	return s == herdr.StatusWorking || s == herdr.StatusBlocked || s == "waiting"
}

// canonicalServerForExitedAgent normalizes ExitedAgent.ServerKey (which may use
// internal exit-scope formats such as "tmux\x00<cfg>\x00<socket>\x00<pid>" or
// "<hostID>\x00<user@addr:port>\x00<jump>\x00<socket>") into the same
// term.CanonicalMuxServerKey format used by live watchers and inbox watermarks.
func canonicalServerForExitedAgent(rec store.ExitedAgent) string {
	raw := strings.TrimSpace(rec.ServerKey)
	if strings.HasPrefix(raw, "herdr:") || strings.HasPrefix(raw, "tmux:") || strings.HasPrefix(raw, "acp:") {
		return raw
	}
	var sock string
	if strings.Contains(raw, "\x00") {
		parts := strings.Split(raw, "\x00")
		if (rec.Backend == store.PersistTmux || (len(parts) > 0 && parts[0] == "tmux")) && len(parts) >= 3 {
			sock = strings.TrimSpace(parts[2])
		} else if len(parts) >= 4 {
			sock = strings.TrimSpace(parts[3])
		}
	} else if strings.HasPrefix(raw, "/") {
		sock = raw
	}
	if canon := term.CanonicalMuxServerKey(rec.Backend, sock, rec.MuxSession, rec.SessionID, ""); canon != "" {
		return canon
	}
	return raw
}

const inboxSummaryMaxRunes = 220

var (
	inboxANSICSIRe  = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	inboxANSIOSCRe  = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	inboxCodeFence  = regexp.MustCompile("```[a-zA-Z0-9_+.-]*")
	inboxCtrlCharRe = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]`)
)

// sanitizeInboxSummary produces a sanitized, single-paragraph plain-text preview
// (<= 220 runes) suitable for herdrAgent.WaitSummary / LastSummary and
// inbox_deliveries.summary.
func sanitizeInboxSummary(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = inboxANSIOSCRe.ReplaceAllString(s, " ")
	s = inboxANSICSIRe.ReplaceAllString(s, " ")
	s = inboxCtrlCharRe.ReplaceAllString(s, " ")
	s = inboxCodeFence.ReplaceAllString(s, " ")
	s = maskSecrets(s)
	s = stripMarkdown(s)
	s = maskSecrets(normalizeSpace(s))
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) > inboxSummaryMaxRunes {
		s = clipWords(s, inboxSummaryMaxRunes)
	}
	return strings.TrimSpace(s)
}

// waitAskSummaryText extracts a concise sanitized preview from a parsed waitAsk.
func waitAskSummaryText(w waitAsk, agent string) string {
	if w.kind == waitKindApprove && strings.TrimSpace(w.command) != "" {
		return sanitizeInboxSummary(w.command)
	}
	for _, cand := range []string{w.questionTitle, w.questionZh, w.question} {
		if t := sanitizeInboxSummary(cand); t != "" {
			return t
		}
	}
	return ""
}

func isRateLimitFailure(failed string) bool {
	f := strings.ToLower(strings.TrimSpace(failed))
	if f == "" {
		return false
	}
	return f == "rate_limit" ||
		strings.Contains(f, "rate_limit") ||
		strings.Contains(f, "rate limit") ||
		strings.Contains(f, "quota") ||
		strings.Contains(f, "usage_limit") ||
		strings.Contains(f, "usage limit") ||
		strings.Contains(f, "429")
}

func hasLivingInboxParent(ag herdrAgent, agentsByPane map[string]herdrAgent) bool {
	if p := strings.TrimSpace(ag.ParentPane); p != "" && p != ag.PaneID {
		if parent, ok := agentsByPane[p]; ok && !parent.Exited {
			return true
		}
	}
	if ps := strings.TrimSpace(ag.ParentSession); ps != "" {
		for _, cand := range agentsByPane {
			if cand.PaneID != ag.PaneID && !cand.Exited && cand.Session != "" && cand.Session == ps {
				return true
			}
		}
	}
	return false
}

func cwdBaseName(cwd string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(cwd), "/")
	if trimmed == "" || trimmed == "." || trimmed == ".." || trimmed == "~" {
		return ""
	}
	base := path.Base(trimmed)
	if base == "" || base == "/" || base == "." || base == ".." || base == "~" {
		return ""
	}
	return base
}

func cleanInboxTitleCandidates(agent, cwd string, candidates ...string) string {
	for _, cand := range candidates {
		if strings.TrimSpace(cand) == "" {
			continue
		}
		if cleaned, isBare := convo.CleanTerminalAgentTitle(agent, cand); !isBare && cleaned != "" {
			if convo.IsAutoWorkspaceSlugTitle(cleaned, cwd) {
				continue
			}
			return truncate(cleaned, 120)
		}
	}
	if dir := convo.FallbackTitleFromCwd(cwd); dir != "" {
		return truncate(dir, 120)
	}
	return ""
}

func inboxTitleForAgent(ag herdrAgent, wsLabel string) string {
	return cleanInboxTitleCandidates(ag.Agent, ag.Cwd, ag.ThreadTitle, ag.Title, ag.Label, ag.Name, wsLabel)
}

func inboxBranchForAgent(ag herdrAgent, gitLandedByCwd map[string]*GitLandedInfo) string {
	if ag.GitLanded != nil && strings.TrimSpace(ag.GitLanded.Branch) != "" {
		return strings.TrimSpace(ag.GitLanded.Branch)
	}
	if ag.Worktree != nil && strings.TrimSpace(ag.Worktree.Branch) != "" {
		return strings.TrimSpace(ag.Worktree.Branch)
	}
	if len(gitLandedByCwd) > 0 && strings.TrimSpace(ag.Cwd) != "" {
		if gl := gitLandedByCwd[ag.Cwd]; gl != nil && strings.TrimSpace(gl.Branch) != "" {
			return strings.TrimSpace(gl.Branch)
		}
		if norm, ok := normalizeAgentWorktreeDir(ag.Cwd); ok {
			if gl := gitLandedByCwd[norm]; gl != nil && strings.TrimSpace(gl.Branch) != "" {
				return strings.TrimSpace(gl.Branch)
			}
		}
	}
	return ""
}

func inboxSummaryForAgent(ag herdrAgent, outcomeKind string) string {
	if s := sanitizeInboxSummary(ag.LastSummary); s != "" {
		return s
	}
	failed := strings.TrimSpace(ag.Failed)
	if ag.Exited {
		var parts []string
		if ag.ExitCode != nil {
			parts = append(parts, fmt.Sprintf("exit code %d", *ag.ExitCode))
		}
		if sig := strings.TrimSpace(ag.ExitSignal); sig != "" {
			parts = append(parts, "signal "+sig)
		}
		if reason := strings.TrimSpace(ag.ExitReason); reason != "" {
			parts = append(parts, reason)
		}
		if unk := strings.TrimSpace(ag.ExitUnknownReason); unk != "" {
			parts = append(parts, unk)
		}
		if failed != "" && failed != "exit_unknown" {
			parts = append(parts, failed)
		}
		if len(parts) > 0 {
			return sanitizeInboxSummary(strings.Join(parts, " · "))
		}
	}
	if failed != "" {
		return sanitizeInboxSummary(failed)
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// applyResolvedTurnMarksToWorkspaces populates the public herdrAgent.TurnMark
// field on every agent in workspaces so frontend clients and live-watcher sync
// always observe the exact same turn_mark stored in inbox_deliveries.
// Returns true if any agent's TurnMark changed.
func applyResolvedTurnMarksToWorkspaces(workspaces []herdrWorkspace, resolved map[string]string) bool {
	changed := false
	for wi := range workspaces {
		for ai := range workspaces[wi].Agents {
			ag := &workspaces[wi].Agents[ai]
			var want string
			if ag.Exited && ag.InstanceID != "" {
				want = "exit:" + ag.InstanceID
			} else {
				if resolved != nil {
					want = strings.TrimSpace(resolved[ag.PaneID])
				}
				if want == "" {
					want = opaqueTurnMark(firstNonEmptyStr(ag.TurnMark, ag.Mark))
				}
			}
			if want != "" && ag.TurnMark != want {
				ag.TurnMark = want
				changed = true
			}
		}
	}
	return changed
}

// injectTurnMarksIntoTmuxMeta updates TurnMark fields in a serialized
// tmuxSummary JSON blob only when needed, preserving all fields intact.
func injectTurnMarksIntoTmuxMeta(raw []byte, resolved map[string]string) []byte {
	if len(raw) == 0 {
		return raw
	}
	var sum tmuxSummary
	if err := json.Unmarshal(raw, &sum); err != nil || len(sum.Workspaces) == 0 {
		return raw
	}
	if !applyResolvedTurnMarksToWorkspaces(sum.Workspaces, resolved) {
		return raw
	}
	if updated, err := json.Marshal(sum); err == nil {
		return updated
	}
	return raw
}

type inboxDeliveryWorkspaceInput struct {
	OwnerID                 int64
	HostID                  int64
	Server                  string
	SourceLabel             string
	SourceKind              string // "herdr" | "tmux"
	AllowBaseline           bool
	Workspaces              []herdrWorkspace
	RawStatusByPane         map[string]string
	RawMarkByPane           map[string]string
	SkipDeliveryByPane      map[string]bool
	GitLandedByCwd          map[string]*GitLandedInfo
	CachedSummaryByPane     map[string]string
	OnCreatedWithoutSummary func(ag herdrAgent, resolvedTurnMark string)
	NowMs                   int64
}

// classifyAgentDelivery classifies one agent snapshot for the unified Inbox v2
// delivery pipeline. It returns:
//   - outcomeKind: non-empty only when this snapshot represents a deliverable outcome
//   - isDelivery: true when a delivery record should be upserted
//   - wmStatus: status string to persist in inbox_delivery_watermarks
func classifyAgentDelivery(ag herdrAgent, rawStatus string) (outcomeKind string, isDelivery bool, wmStatus string) {
	status := strings.TrimSpace(rawStatus)
	if status == "" {
		status = strings.TrimSpace(ag.Status)
	}
	failed := strings.TrimSpace(ag.Failed)

	if ag.Exited {
		if !ag.ExitAbnormal && failed == "" {
			return "", false, "exited"
		}
		if isRateLimitFailure(failed) {
			return store.InboxOutcomeRateLimit, true, "failed"
		}
		if ag.ExitAbnormal {
			return store.InboxOutcomeAbnormalExit, true, "exited"
		}
		return store.InboxOutcomeFailed, true, "failed"
	}

	if ag.Interrupted {
		return "", false, "interrupted"
	}

	if status == herdr.StatusWorking || status == herdr.StatusBlocked || status == "waiting" {
		return "", false, status
	}

	if failed != "" {
		if isRateLimitFailure(failed) {
			return store.InboxOutcomeRateLimit, true, "failed"
		}
		return store.InboxOutcomeFailed, true, "failed"
	}

	if status == herdr.StatusDone {
		// While native subagents or non-daemon background commands/timers are
		// still running or being probed, the parent turn is not finished yet.
		if hasActiveInboxBgWork(ag) {
			return "", false, herdr.StatusWorking
		}
		return store.InboxOutcomeDone, true, herdr.StatusDone
	}

	if status == "" {
		status = herdr.StatusIdle
	}
	return "", false, status
}

// recordInboxDeliveriesFromWorkspaces is the single unified server-side
// normalization entry point used by herdr, tmux, and HostObserver.
// It returns a map of paneID -> canonical TurnMark matching inbox_deliveries.turn_mark
// so callers can attach the exact same TurnMark onto outgoing herdrAgent summaries.
func (s *Server) recordInboxDeliveriesFromWorkspaces(in inboxDeliveryWorkspaceInput) map[string]string {
	if s == nil || s.store == nil || in.OwnerID <= 0 || in.HostID <= 0 || len(in.Workspaces) == 0 {
		return nil
	}
	server := strings.TrimSpace(in.Server)
	if server == "" {
		return nil
	}
	nowMs := in.NowMs
	if nowMs <= 0 {
		nowMs = s.store.Now().UnixMilli()
	}

	agentsByPane := make(map[string]herdrAgent)
	for _, ws := range in.Workspaces {
		for _, ag := range ws.Agents {
			if ag.PaneID == "" {
				continue
			}
			// Prefer live non-exited entry for parent-liveness checks if a pane has both live and exited rows.
			if prev, exists := agentsByPane[ag.PaneID]; !exists || (prev.Exited && !ag.Exited) {
				agentsByPane[ag.PaneID] = ag
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	resolvedMarks := make(map[string]string)
	var broadcastPane string
	anyBroadcast := false

	for _, ws := range in.Workspaces {
		for _, ag := range ws.Agents {
			if ag.PaneID == "" && !(ag.Exited && ag.InstanceID != "") {
				continue
			}

			rawStatus := ag.Status
			if !ag.Exited && in.RawStatusByPane != nil {
				if rs := strings.TrimSpace(in.RawStatusByPane[ag.PaneID]); rs != "" {
					rawStatus = rs
				}
			}

			outcomeKind, isDelivery, wmStatus := classifyAgentDelivery(ag, rawStatus)

			// Filter out normal completion of non-orphaned child workers.
			if isDelivery && outcomeKind == store.InboxOutcomeDone && hasLivingInboxParent(ag, agentsByPane) {
				isDelivery = false
			}

			// Skip suppressed/prior-seen live panes (still maintain watermark).
			if isDelivery && !ag.Exited && in.SkipDeliveryByPane != nil && in.SkipDeliveryByPane[ag.PaneID] {
				isDelivery = false
			}

			var scopeKey string
			if ag.Exited && ag.InstanceID != "" {
				scopeKey = "exit\x00" + ag.InstanceID
			} else {
				scopeKey = server + "\x00" + ag.PaneID
			}

			turnMark := firstNonEmptyStr(ag.TurnMark, ag.Mark)
			if !ag.Exited && in.RawMarkByPane != nil {
				if rm := strings.TrimSpace(in.RawMarkByPane[ag.PaneID]); rm != "" {
					turnMark = rm
				}
			}
			if ag.Exited && ag.InstanceID != "" {
				turnMark = "exit:" + ag.InstanceID
			} else if strings.HasPrefix(turnMark, "seq:") {
				// Never feed a previously watermark-assigned seq back in as a native turn_mark.
				turnMark = ""
			} else {
				turnMark = opaqueTurnMark(turnMark)
			}

			tryUpgradeThreadTitle := func() {
				if ag.Exited || ag.PaneID == "" || strings.TrimSpace(ag.ThreadTitle) == "" {
					return
				}
				cleaned, isBare := convo.CleanTerminalAgentTitle(ag.Agent, ag.ThreadTitle)
				if isBare || cleaned == "" || convo.IsAutoWorkspaceSlugTitle(cleaned, ag.Cwd) {
					return
				}
				if base := cwdBaseName(ag.Cwd); base != "" && cleaned == base {
					return
				}
				if n, uerr := s.store.UpgradePendingDeliveryTitle(
					ctx, in.OwnerID, in.HostID, server, ag.PaneID, strings.TrimSpace(ag.Session), truncate(cleaned, 120),
				); uerr == nil && n > 0 {
					anyBroadcast = true
					broadcastPane = ag.PaneID
				}
			}

			if !isDelivery {
				wm, hadWM, enteredWorking, _ := s.store.ObserveInboxScopeStatus(ctx, in.OwnerID, in.HostID, scopeKey, wmStatus, nowMs)
				if !ag.Exited && ag.PaneID != "" {
					if turnMark != "" {
						resolvedMarks[ag.PaneID] = turnMark
					} else if hadWM && wm.Seq > 0 && !isActiveInboxStatus(wmStatus) {
						resolvedMarks[ag.PaneID] = "seq:" + strconv.FormatInt(wm.Seq, 10)
					}
					isRawWorking := strings.TrimSpace(ag.Status) == herdr.StatusWorking
					if isRawWorking && in.RawStatusByPane != nil {
						if rawSt := strings.TrimSpace(in.RawStatusByPane[ag.PaneID]); rawSt != "" && rawSt != herdr.StatusWorking {
							isRawWorking = false
						}
					}
					if enteredWorking && isRawWorking {
						if n, aerr := s.store.AutoCompletePendingDeliveriesOnContinue(
							ctx, in.OwnerID, in.HostID, server, ag.PaneID, strings.TrimSpace(ag.Session), true, nowMs, nowMs,
						); aerr == nil && n > 0 {
							anyBroadcast = true
							broadcastPane = ag.PaneID
						}
					}
					tryUpgradeThreadTitle()
				}
				continue
			}

			var eventKey, eventKeyPrefix string
			mergeExit := false
			requireTransition := false
			allowBaseline := in.AllowBaseline

			if ag.Exited && ag.InstanceID != "" {
				eventKey = "exit:" + ag.InstanceID
				turnMark = eventKey
				mergeExit = outcomeKind == store.InboxOutcomeAbnormalExit
				allowBaseline = true
			} else {
				srcKind := strings.TrimSpace(in.SourceKind)
				if srcKind == "" {
					srcKind = "herdr"
				}
				if turnMark != "" {
					eventKey = srcKind + ":" + server + ":" + ag.PaneID + ":" + turnMark
				} else {
					// Keep prefix watcher-independent (no per-watcher token suffix)
					// so HostObserver and tmux_watch produce identical event_keys
					// ("<srcKind>:<server>:<paneID>:seq<N>") for unmarked panes.
					eventKeyPrefix = srcKind + ":" + server + ":" + ag.PaneID
					if outcomeKind == store.InboxOutcomeDone {
						requireTransition = !allowBaseline
					}
				}
			}

			createdAt := ag.Since
			if createdAt <= 0 {
				createdAt = nowMs
			}
			summary := inboxSummaryForAgent(ag, outcomeKind)
			if summary == "" && in.CachedSummaryByPane != nil {
				summary = sanitizeInboxSummary(in.CachedSummaryByPane[ag.PaneID])
			}

			res, err := s.store.RecordInboxDelivery(ctx, in.OwnerID, store.InboxDeliveryRecordInput{
				HostID:                      in.HostID,
				ScopeKey:                    scopeKey,
				EventKey:                    eventKey,
				EventKeyPrefix:              eventKeyPrefix,
				Status:                      wmStatus,
				AllowBaselineCreate:         allowBaseline,
				RequireTransitionFromActive: requireTransition,
				MergeInstanceExit:           mergeExit,
				NowMs:                       nowMs,
				Delivery: store.InboxDelivery{
					HostID:       in.HostID,
					Server:       server,
					Pane:         ag.PaneID,
					TurnMark:     turnMark,
					AgentSession: strings.TrimSpace(ag.Session),
					InstanceID:   strings.TrimSpace(ag.InstanceID),
					AgentKind:    canonicalAgentKind(ag.Agent),
					SourceLabel:  strings.TrimSpace(in.SourceLabel),
					Title:        inboxTitleForAgent(ag, ws.Label),
					Cwd:          strings.TrimSpace(ag.Cwd),
					Branch:       inboxBranchForAgent(ag, in.GitLandedByCwd),
					Summary:      summary,
					OutcomeKind:  outcomeKind,
					CreatedAt:    createdAt,
				},
			})
			resolvedMark := res.TurnMark
			if resolvedMark == "" {
				resolvedMark = turnMark
			}
			if !ag.Exited && ag.PaneID != "" && resolvedMark != "" {
				resolvedMarks[ag.PaneID] = resolvedMark
			}
			if err == nil && (res.Created || res.WokeSnoozed || res.Enriched) {
				anyBroadcast = true
				broadcastPane = ag.PaneID
			}
			tryUpgradeThreadTitle()
			if err == nil && res.Created && summary == "" && !ag.Exited && in.OnCreatedWithoutSummary != nil {
				in.OnCreatedWithoutSummary(ag, resolvedMark)
			}
		}
	}

	if anyBroadcast && s.events != nil {
		s.events.BroadcastInboxStateChanged(in.OwnerID, "delivery_recorded", in.HostID, broadcastPane)
	}
	return resolvedMarks
}

// recordInboxDeliveriesFromRawMetaForSession parses a published tmux/herdr
// JSON meta blob and forwards it to the unified delivery pipeline, returning
// resolved turn_marks. When sess is non-nil, it also extracts zero-SSH cached
// conversation summaries and schedules post-INSERT async summary backfill for
// any newly created empty-summary deliveries.
func (s *Server) recordInboxDeliveriesFromRawMetaForSession(
	sess *term.Session,
	ownerID, hostID int64,
	serverKey, sourceLabel, sourceKind string,
	raw []byte,
	rawStatusByPane map[string]string,
	rawMarkByPane map[string]string,
	allowBaseline bool,
) map[string]string {
	if s == nil || s.store == nil || len(raw) == 0 || ownerID <= 0 || hostID <= 0 {
		return nil
	}
	var env inboxMetaEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Lost || len(env.Workspaces) == 0 {
		return nil
	}
	server := strings.TrimSpace(serverKey)
	if server == "" {
		server = term.CanonicalMuxServerKey(env.T, env.SocketPath, env.Session, env.SessionID, "")
	}
	if server == "" {
		return nil
	}
	if sourceKind == "" {
		sourceKind = env.T
	}
	if sourceLabel == "" && env.Session != "" {
		sourceLabel = env.T + ":" + env.Session
	}
	var cachedSummaries map[string]string
	var onCreatedNoSummary func(ag herdrAgent, resolvedTurnMark string)
	if sess != nil {
		cachedSummaries = s.collectCachedConvoSummaries(sess, env.Workspaces)
		onCreatedNoSummary = func(ag herdrAgent, resolvedTurnMark string) {
			s.scheduleInboxDeliverySummaryBackfill(sess, ag, resolvedTurnMark)
		}
	}
	return s.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID:                 ownerID,
		HostID:                  hostID,
		Server:                  server,
		SourceLabel:             sourceLabel,
		SourceKind:              sourceKind,
		AllowBaseline:           allowBaseline,
		Workspaces:              env.Workspaces,
		RawStatusByPane:         rawStatusByPane,
		RawMarkByPane:           rawMarkByPane,
		GitLandedByCwd:          env.GitLandedByCwd,
		CachedSummaryByPane:     cachedSummaries,
		OnCreatedWithoutSummary: onCreatedNoSummary,
	})
}

func parseConvoReplyTimeMs(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixMilli()
	}
	return 0
}

// latestCachedConvoSummaryForAgent peeks the in-memory parsed conversation
// state for (sess, ag) with zero SSH cost and returns the latest sanitized
// assistant reply preview (and cached git branch if available).
// When strictPreInsert is true (pre-INSERT collection and async cache backfill),
// it fails closed unless st.bind is present, session ownership strictly matches
// ag.Session (including rejecting a named cached session when ag.Session is empty),
// and the cached state/reply timestamp proves freshness at or after ag.Since;
// otherwise it returns "" so round-guarded lookup or log backfill handles summary enrichment.
func (s *Server) latestCachedConvoSummaryForAgent(sess *term.Session, ag herdrAgent, strictPreInsert bool) (summary string, branch string) {
	if s == nil || sess == nil || ag.PaneID == "" {
		return "", ""
	}
	keys := []string{convoStateKey(sess, ag.PaneID)}
	alt := sess.ID + "\x00" + ag.PaneID
	if alt != keys[0] {
		keys = append(keys, alt)
	}
	var st *convoState
	for _, k := range keys {
		if cand := s.convos.peek(k); cand != nil {
			st = cand
			break
		}
	}
	if st == nil {
		return "", ""
	}
	agSess := strings.TrimSpace(ag.Session)
	var cwd string
	st.mu.Lock()
	if st.bind != nil {
		cwd = strings.TrimSpace(st.bind.cwd)
	}
	allowSummary := st.parser != nil && st.reason == "" && !st.sub && !st.more
	if allowSummary {
		boundSess := strings.TrimSpace(st.sid)
		if st.bind != nil && strings.TrimSpace(st.bind.Session) != "" {
			boundSess = strings.TrimSpace(st.bind.Session)
		}
		if strictPreInsert && st.bind == nil {
			allowSummary = false
		} else if agSess != "" {
			if boundSess != "" && !isInitialNoSession(boundSess) {
				if boundSess != agSess {
					allowSummary = false
				}
			} else if strictPreInsert {
				allowSummary = false
			}
		} else if strictPreInsert && boundSess != "" && !isInitialNoSession(boundSess) {
			st.mu.Unlock()
			return "", ""
		}
	}
	if allowSummary {
		if reply, ok := convo.LastAssistantReply(st.parser); ok && strings.TrimSpace(reply.Text) != "" {
			freshOK := true
			if strictPreInsert {
				var freshAtMs int64
				if !st.grewAt.IsZero() {
					if ms := st.grewAt.UnixMilli(); ms > freshAtMs {
						freshAtMs = ms
					}
				}
				if !st.mtime.IsZero() {
					if ms := st.mtime.UnixMilli(); ms > freshAtMs {
						freshAtMs = ms
					}
				}
				if ms := parseConvoReplyTimeMs(reply.Time); ms > freshAtMs {
					freshAtMs = ms
				}
				if ag.Since <= 0 || freshAtMs <= 0 || freshAtMs < ag.Since {
					freshOK = false
				}
			}
			if freshOK {
				summary = sanitizeInboxSummary(reply.Text)
			}
		}
	}
	st.mu.Unlock()
	if cwd != "" {
		if wt := s.agentWorktrees.lookup(sess.OwnerID, sess.HostID, cwd); wt != nil && strings.TrimSpace(wt.Branch) != "" {
			branch = strings.TrimSpace(wt.Branch)
		}
	}
	return summary, branch
}

func (s *Server) collectCachedConvoSummaries(sess *term.Session, workspaces []herdrWorkspace) map[string]string {
	if s == nil || sess == nil || len(workspaces) == 0 {
		return nil
	}
	var out map[string]string
	for _, ws := range workspaces {
		for _, ag := range ws.Agents {
			if ag.Exited || ag.PaneID == "" || strings.TrimSpace(ag.LastSummary) != "" {
				continue
			}
			if sum, _ := s.latestCachedConvoSummaryForAgent(sess, ag, true); sum != "" {
				if out == nil {
					out = make(map[string]string)
				}
				out[ag.PaneID] = sum
			}
		}
	}
	return out
}

// livePaneTurnAdvanced reports whether sess's latest published Meta snapshot
// shows that ag.PaneID has moved on to an active turn or a different
// round/mark/session than when the delivery was recorded.
func livePaneTurnAdvanced(sess *term.Session, ag herdrAgent, resolvedTurnMark string) bool {
	if sess == nil || ag.PaneID == "" {
		return false
	}
	raw := sess.Meta()
	if len(raw) == 0 {
		return false
	}
	var env inboxMetaEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Lost {
		return false
	}
	origMark := opaqueTurnMark(firstNonEmptyStr(ag.Mark, ag.TurnMark, resolvedTurnMark))
	for _, ws := range env.Workspaces {
		for _, liveAg := range ws.Agents {
			if liveAg.PaneID != ag.PaneID || liveAg.Exited {
				continue
			}
			st := strings.TrimSpace(liveAg.Status)
			if st == herdr.StatusWorking || st == herdr.StatusBlocked || st == "waiting" {
				return true
			}
			if ag.Round > 0 && liveAg.Round > 0 && liveAg.Round != ag.Round {
				return true
			}
			liveMark := opaqueTurnMark(firstNonEmptyStr(liveAg.Mark, liveAg.TurnMark))
			if origMark != "" && liveMark != "" && liveMark != origMark {
				return true
			}
			if ag.Session != "" && liveAg.Session != "" && strings.TrimSpace(liveAg.Session) != strings.TrimSpace(ag.Session) {
				return true
			}
			return false
		}
	}
	return false
}

// scheduleInboxDeliverySummaryBackfill runs a lightweight post-INSERT async
// backfill when a new delivery row was created with an empty summary (independent
// of push notification preferences and paneWatched). Bounded by sess.Finished().
func (s *Server) scheduleInboxDeliverySummaryBackfill(sess *term.Session, ag herdrAgent, resolvedTurnMark string) {
	if s == nil || sess == nil || ag.PaneID == "" || ag.Exited {
		return
	}
	delay := inboxSummaryBackfillDelay
	finishedCh := sess.Finished()
	go func() {
		if delay > 0 {
			tm := time.NewTimer(delay)
			defer tm.Stop()
			select {
			case <-tm.C:
			case <-finishedCh:
				return
			}
		}
		if !sessRunning(sess) {
			return
		}
		turnAdvanced := livePaneTurnAdvanced(sess, ag, resolvedTurnMark)
		var said string
		usedRoundIndexed := false
		if !turnAdvanced {
			said, _ = s.latestCachedConvoSummaryForAgent(sess, ag, true)
		}
		if said == "" {
			hp := herdr.Pane{
				ID:          ag.PaneID,
				Agent:       ag.Agent,
				AgentStatus: ag.Status,
				Title:       ag.Title,
				Cwd:         ag.Cwd,
				TerminalID:  ag.TerminalID,
			}
			if ag.Session != "" {
				hp.AgentSession = &herdr.AgentSessionInfo{Value: ag.Session}
			}
			if !turnAdvanced || ag.Round > 0 {
				if p := s.herdrSocks.bgOf(sess.ID); p != nil {
					if t := p.said(ag.PaneID, ag.Round); strings.TrimSpace(t) != "" {
						said = t
						if ag.Round > 0 {
							usedRoundIndexed = true
						}
					}
				}
			}
			if said == "" && !turnAdvanced && sess.Client() != nil {
				switch {
				case isAgyAgent(ag.Agent):
					said = s.agyTurnOutcomeForPane(sess, hp).said
				case isCodexAgent(ag.Agent):
					said = s.codexTurnOutcomeForPane(sess, hp, ag.Round).said
				case isDevinAgent(ag.Agent):
					said = s.devinTurnOutcomeForPane(sess, hp, ag.Round).said
				case isClaudeAgent(ag.Agent) && sess.CurrentPersistence() == store.PersistTmux:
					said = s.claudeTmuxTurnOutcomeForPane(sess, hp, ag.Round, false).said
				}
			}
		}
		if strings.TrimSpace(said) != "" {
			if !usedRoundIndexed && livePaneTurnAdvanced(sess, ag, resolvedTurnMark) {
				return
			}
			s.enrichInboxDeliverySummaryFromTurn(sess, ag.PaneID, resolvedTurnMark, ag.Session, said)
		}
	}()
}

// recordExitedAgentInboxDelivery forwards a persisted abnormal/failed exit
// record from exitedAgentManager into the unified inbox_deliveries pipeline.
func (s *Server) recordExitedAgentInboxDelivery(rec store.ExitedAgent) {
	if s == nil || s.store == nil || rec.OwnerID <= 0 || rec.HostID <= 0 || rec.InstanceID == "" {
		return
	}
	failed := strings.TrimSpace(rec.FailKind)
	if !rec.ExitAbnormal && failed == "" {
		return
	}

	outcomeKind := store.InboxOutcomeAbnormalExit
	if isRateLimitFailure(failed) {
		outcomeKind = store.InboxOutcomeRateLimit
	} else if !rec.ExitAbnormal && failed != "" {
		outcomeKind = store.InboxOutcomeFailed
	}

	server := canonicalServerForExitedAgent(rec)
	sourceLabel := ""
	if rec.Backend != "" && rec.MuxSession != "" {
		sourceLabel = rec.Backend + ":" + rec.MuxSession
	}

	var summaryParts []string
	if rec.ExitCode != nil {
		summaryParts = append(summaryParts, fmt.Sprintf("exit code %d", *rec.ExitCode))
	}
	if sig := strings.TrimSpace(rec.ExitSignal); sig != "" {
		summaryParts = append(summaryParts, "signal "+sig)
	}
	if reason := strings.TrimSpace(rec.ExitReason); reason != "" {
		summaryParts = append(summaryParts, reason)
	}
	if failed != "" && failed != "exit_unknown" {
		summaryParts = append(summaryParts, failed)
	}
	summary := sanitizeInboxSummary(strings.Join(summaryParts, " · "))

	title := cleanInboxTitleCandidates(rec.Agent, rec.Cwd, rec.ThreadTitle, rec.Title, rec.WorkspaceLabel)
	createdAt := rec.ExitedAt
	if createdAt <= 0 {
		createdAt = s.store.Now().UnixMilli()
	}

	exitKey := "exit:" + rec.InstanceID
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res, err := s.store.RecordInboxDelivery(ctx, rec.OwnerID, store.InboxDeliveryRecordInput{
		HostID:              rec.HostID,
		ScopeKey:            "exit\x00" + rec.InstanceID,
		EventKey:            exitKey,
		Status:              "exited",
		AllowBaselineCreate: true,
		MergeInstanceExit:   outcomeKind == store.InboxOutcomeAbnormalExit,
		NowMs:               s.store.Now().UnixMilli(),
		Delivery: store.InboxDelivery{
			HostID:       rec.HostID,
			Server:       server,
			Pane:         strings.TrimSpace(rec.PaneID),
			TurnMark:     exitKey,
			AgentSession: strings.TrimSpace(rec.AgentSession),
			InstanceID:   rec.InstanceID,
			AgentKind:    canonicalAgentKind(rec.Agent),
			SourceLabel:  sourceLabel,
			Title:        title,
			Cwd:          strings.TrimSpace(rec.Cwd),
			Summary:      summary,
			OutcomeKind:  outcomeKind,
			CreatedAt:    createdAt,
		},
	})
	if err == nil && (res.Created || res.WokeSnoozed || res.Enriched) && s.events != nil {
		s.events.BroadcastInboxStateChanged(rec.OwnerID, "delivery_recorded", rec.HostID, rec.PaneID)
	}
}

// syncInboxDeliveryReadFromSeen synchronizes Chat Workbench /seen with
// inbox_deliveries: exact-turn matches on normal 'done' pending deliveries
// auto-archive to Recent (state = 'done'), while failure outcomes, snoozed
// rows, and empty-turnMark fallbacks only set read_at without archiving.
func (s *Server) syncInboxDeliveryReadFromSeen(ctx context.Context, sess *term.Session, pane, turnMark, agentSession, instanceID string, isExited, allowAutoArchive bool) {
	if s == nil || s.store == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return
	}
	info := sess.Info()
	server := strings.TrimSpace(info.InboxServerKey)
	if server == "" {
		server = canonicalInboxServerForInfo(info, inboxMetaEnvelope{})
	}
	normMark := opaqueTurnMark(turnMark)
	effectiveAllow := allowAutoArchive && (isExited || normMark != "")
	if !isExited && normMark == "" && server != "" && pane != "" {
		if wm, hadWM, werr := s.store.GetInboxScopeWatermark(ctx, sess.OwnerID, sess.HostID, server+"\x00"+pane); werr == nil && hadWM && wm.Seq > 0 && !isActiveInboxStatus(wm.LastStatus) {
			normMark = "seq:" + strconv.FormatInt(wm.Seq, 10)
		}
	}
	nowMs := s.store.Now().UnixMilli()
	n, err := s.store.MarkInboxDeliveryReadByTurn(
		ctx, sess.OwnerID, sess.HostID, server, pane,
		normMark, strings.TrimSpace(agentSession), strings.TrimSpace(instanceID),
		isExited, effectiveAllow, nowMs,
	)
	if err == nil && n > 0 && s.events != nil {
		s.events.BroadcastInboxStateChanged(sess.OwnerID, "mark_read", sess.HostID, pane)
	}
}

// syncInboxDeliveryReadFromExitedSeen records read_at when POST /api/exited-agents/seen
// succeeds without changing delivery state to done. Strictly scoped to event_key = "exit:<instanceID>".
func (s *Server) syncInboxDeliveryReadFromExitedSeen(ctx context.Context, ownerID int64, rec store.ExitedAgent) {
	if s == nil || s.store == nil || ownerID <= 0 || rec.HostID <= 0 || rec.InstanceID == "" {
		return
	}
	nowMs := s.store.Now().UnixMilli()
	n, err := s.store.MarkInboxDeliveryReadByTurn(
		ctx, ownerID, rec.HostID, rec.ServerKey, rec.PaneID,
		"", rec.AgentSession, rec.InstanceID, true, true, nowMs,
	)
	if err == nil && n > 0 && s.events != nil {
		s.events.BroadcastInboxStateChanged(ownerID, "mark_read", rec.HostID, rec.PaneID)
	}
}

// syncInboxDeliveryUnreadFromExited resets read_at = 0 on the exact matching
// exited delivery (event_key = "exit:<instanceID>") when POST /api/exited-agents/unread succeeds.
func (s *Server) syncInboxDeliveryUnreadFromExited(ctx context.Context, ownerID int64, rec store.ExitedAgent) {
	if s == nil || s.store == nil || ownerID <= 0 || rec.HostID <= 0 || rec.InstanceID == "" {
		return
	}
	n, err := s.store.MarkInboxDeliveryUnreadByEventKey(ctx, ownerID, rec.HostID, "exit:"+rec.InstanceID)
	if err == nil && n > 0 && s.events != nil {
		s.events.BroadcastInboxStateChanged(ownerID, "mark_unread", rec.HostID, rec.PaneID)
	}
}

// autoCompleteDeliveriesOnUserContinue marks pending non-crash deliveries on
// (sess, pane, agentSession) as done when the user continues the conversation.
// When requireRead is false (direct Corral send), all pending non-crash
// deliveries for the exact session created at or before maxCreatedAtMs are
// auto-completed; when requireRead is true, only previously read deliveries
// (read_at > 0) are auto-completed.
func (s *Server) autoCompleteDeliveriesOnUserContinue(ctx context.Context, sess *term.Session, pane, agentSession string, requireRead bool, maxCreatedAtMs int64) int64 {
	if s == nil || s.store == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return 0
	}
	pane = strings.TrimSpace(pane)
	if pane == "" {
		return 0
	}
	info := sess.Info()
	server := strings.TrimSpace(info.InboxServerKey)
	if server == "" {
		server = canonicalInboxServerForInfo(info, inboxMetaEnvelope{})
	}
	if server == "" {
		return 0
	}
	sid := strings.TrimSpace(agentSession)
	if isInitialNoSession(sid) {
		sid = ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	nowMs := s.store.Now().UnixMilli()
	if maxCreatedAtMs <= 0 {
		maxCreatedAtMs = nowMs
	}
	n, err := s.store.AutoCompletePendingDeliveriesOnContinue(tctx, sess.OwnerID, sess.HostID, server, pane, sid, requireRead, maxCreatedAtMs, nowMs)
	if err == nil && n > 0 && s.events != nil {
		s.events.BroadcastInboxStateChanged(sess.OwnerID, "auto_done_on_continue", sess.HostID, pane)
	}
	if err != nil {
		return 0
	}
	return n
}

// enrichInboxDeliverySummaryFromTurn opportunistically enriches an existing
// delivery's summary when an async log read finishes (e.g. done notification).
func (s *Server) enrichInboxDeliverySummaryFromTurn(sess *term.Session, pane, turnMark, agentSession, rawSaid string) {
	if s == nil || s.store == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 || pane == "" {
		return
	}
	summary := sanitizeInboxSummary(rawSaid)
	if summary == "" {
		return
	}
	info := sess.Info()
	server := strings.TrimSpace(info.InboxServerKey)
	if server == "" {
		server = canonicalInboxServerForInfo(info, inboxMetaEnvelope{})
	}
	if server == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	updated, err := s.store.EnrichInboxDeliverySummary(ctx, sess.OwnerID, sess.HostID, server, pane, opaqueTurnMark(turnMark), strings.TrimSpace(agentSession), summary)
	if err == nil && updated && s.events != nil {
		s.events.BroadcastInboxStateChanged(sess.OwnerID, "delivery_enriched", sess.HostID, pane)
	}
}

func hasTrailingUserEntry(entries []convo.Entry) bool {
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.Gone {
			continue
		}
		if e.Role == convo.RoleUser {
			return true
		}
		if e.Role == convo.RoleAssistant {
			return false
		}
	}
	return false
}

// enrichInboxDeliveryFromConvo opportunistically enriches the active non-crash
// delivery on (sess, pane) with a clean title, summary, and agent_session from
// an already-parsed conversation snapshot (zero SSH cost).
func (s *Server) enrichInboxDeliveryFromConvo(sess *term.Session, pane, agentSession, cwd, rawTitle, rawReply string, snapAtMs int64, latestReplyTime string) {
	if s == nil || s.store == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return
	}
	pane = strings.TrimSpace(pane)
	if pane == "" {
		return
	}
	info := sess.Info()
	server := strings.TrimSpace(info.InboxServerKey)
	if server == "" {
		server = canonicalInboxServerForInfo(info, inboxMetaEnvelope{})
	}
	if server == "" {
		return
	}
	cwd = strings.TrimSpace(cwd)
	var title string
	if rt := strings.TrimSpace(rawTitle); rt != "" {
		if cleaned, isBare := convo.CleanTerminalAgentTitle("", rt); !isBare && cleaned != "" && !convo.IsAutoWorkspaceSlugTitle(cleaned, cwd) {
			title = truncate(cleaned, 120)
		}
	}
	summary := sanitizeInboxSummary(rawReply)
	sid := strings.TrimSpace(agentSession)
	if isInitialNoSession(sid) {
		sid = ""
	}
	var curTurnMark string
	if len(info.Meta) > 0 {
		var env inboxMetaEnvelope
		if json.Unmarshal(info.Meta, &env) == nil && !env.Lost {
			for _, ws := range env.Workspaces {
				for _, ag := range ws.Agents {
					if ag.Exited || ag.PaneID != pane {
						continue
					}
					agSess := strings.TrimSpace(ag.Session)
					if isInitialNoSession(agSess) {
						agSess = ""
					}
					if agSess != "" && sid != "" && agSess != sid {
						return
					}
					if isActiveInboxStatus(ag.Status) {
						summary = ""
					}
					curTurnMark = opaqueTurnMark(firstNonEmptyStr(ag.TurnMark, ag.Mark))
					break
				}
			}
		}
	}
	if title == "" && summary == "" && sid == "" {
		return
	}
	replyAtMs := parseConvoReplyTimeMs(latestReplyTime)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	updated, err := s.store.EnrichActiveInboxDeliveryFromConvo(ctx, sess.OwnerID, sess.HostID, server, pane, sid, curTurnMark, cwd, title, summary, snapAtMs, replyAtMs)
	if err == nil && updated && s.events != nil {
		s.events.BroadcastInboxStateChanged(sess.OwnerID, "delivery_enriched", sess.HostID, pane)
	}
}
