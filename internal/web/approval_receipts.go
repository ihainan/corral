package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const approvalReceiptMaxAge = 14 * 24 * time.Hour

const codexCursorSeedBytes = claudeInstanceTailBytes

// Package-level timing & read hooks for server-side post-reply session-log
// confirmation (overrideable in unit tests). Only hard post-cursor log evidence
// (verbatim tool_result matching tool_use_id for Claude, or terminal
// function_call_output / custom_tool_call_output / latest-cell wait output
// matching call_id for Codex) may confirm a receipt; screen scraping is never
// used.
var (
	receiptConfirmMu         sync.RWMutex
	receiptConfirmDelays     = []time.Duration{250 * time.Millisecond, 400 * time.Millisecond, 600 * time.Millisecond, 900 * time.Millisecond, 1200 * time.Millisecond, 1650 * time.Millisecond, 2500 * time.Millisecond, 4000 * time.Millisecond}
	receiptLogConfirmHook    func(ctx context.Context, req logReceiptConfirmReq) convo.LogCallOutcome
	receiptLiveProcCheckHook func(ctx context.Context, req logReceiptConfirmReq) bool
)

// logReceiptCursor captures the pre-submit log file identity (device + inode)
// and absolute byte offset (file size) so post-submit verification reads ONLY
// bytes appended strictly after the submit cursor, failing closed on rotation,
// truncation, rewrite, or mid-line offset.
type logReceiptCursor struct {
	captured         bool
	dev              string
	inode            string
	offset           int64
	atLineStart      bool   // true when offset == 0 or byte[offset-1] == '\n'
	prefixSeed       []byte // pre-cursor tail used ONLY for Codex cell metadata (or mockMode exact-prefix baseline)
	mockMode         bool   // true only for in-memory test hooks / mock SSH servers without shell stat
	isOpenCodeSQLite bool   // true for OpenCode 2.5+/1.x standalone SQLite time_updated receipts
	ocTimeUpdated    int64  // pre-submit time_updated baseline of the target OpenCode tool part row
	ocDBPath         string // OpenCode SQLite database path (opencode.db)
}

type logReceiptConfirmReq struct {
	sess            *term.Session
	socket          string // herdr socket when herdr persistence, else tmux socket
	pane            string
	agentKind       string
	agentSession    string
	logPath         string
	origInstID      string // verbatim call_id / tool_use_id (never trimmed or truncated)
	toolName        string
	command         string
	choiceKey       string
	choiceLabel     string // pre-send resolved target label used ONLY to infer intendedVerdict
	intendedVerdict string // "allowed" | "denied" | "answered" | ""
	initialCellID   string // pre-submit active Codex code-mode cell ID (if any)
	cursor          logReceiptCursor
	expectedPID     int64
	expectedStart   int64
	actorID         int64
	actorUsername   string
	isHerdr         bool
}

// approvalReceiptViewers returns ONLY the users authorized to read this
// specific Corral session: its owner and users explicitly granted read-only
// share access to this session. It never correlates across different users'
// sessions by shared host address, port, or tmux/herdr socket.
func (s *Server) approvalReceiptViewers(sess *term.Session) []int64 {
	if s == nil || sess == nil {
		return nil
	}
	seen := map[int64]struct{}{}
	var out []int64
	add := func(uid int64) {
		if uid <= 0 {
			return
		}
		if _, ok := seen[uid]; ok {
			return
		}
		seen[uid] = struct{}{}
		out = append(out, uid)
	}
	add(sess.OwnerID)
	for uid := range sess.Watchers() {
		if sess.Granted(uid) {
			add(uid)
		}
	}
	return out
}

// approvalReceiptsOn reports whether server-side approval receipt generation,
// broadcast, and listing are enabled. Defaults to false.
func (s *Server) approvalReceiptsOn() bool {
	return s != nil && s.approvalReceiptsEnabled
}

// screenMatchV2On reports whether v2 call-ID binding and strict screen
// readiness gating are enabled. Defaults to false.
func (s *Server) screenMatchV2On() bool {
	return s != nil && s.screenMatchV2Enabled
}

// verbatimCallIDs reports whether call/request IDs must be preserved verbatim
// (no TrimSpace, no truncation). False when both switches are off so default
// behavior stays identical to b2267e81.
func (s *Server) verbatimCallIDs() bool {
	return s.approvalReceiptsOn() || s.screenMatchV2On()
}

// normalizeInstanceID returns id verbatim when either v2 switch is enabled,
// and trims surrounding whitespace when both switches are off (b2267e81).
func (s *Server) normalizeInstanceID(id string) string {
	if s.verbatimCallIDs() {
		return id
	}
	return strings.TrimSpace(id)
}

// dedupAgentSession returns the agent_session key for 10-second reply dedup:
// empty when both switches are off (preserving b2267e81 pane-wide dedup), and
// the trimmed session ID when either v2 switch is enabled.
func (s *Server) dedupAgentSession(sid string) string {
	if !s.verbatimCallIDs() {
		return ""
	}
	return strings.TrimSpace(sid)
}

// receiptLabelForVerdict maps a canonical log/RPC verdict to its standard
// receipt display label.
func receiptLabelForVerdict(verdict string) string {
	switch verdict {
	case store.ReceiptVerdictAllowed:
		return "Allowed"
	case store.ReceiptVerdictDenied:
		return "Denied"
	case store.ReceiptVerdictAnswered:
		return "Answered"
	default:
		return ""
	}
}

func isQuestionToolName(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "askuserquestion", "request_user_input", "question":
		return true
	default:
		return false
	}
}

var numberedOptionPrefixRe = regexp.MustCompile(`^\d+[.)]\s+`)

// inferIntendedReceiptVerdict derives the intended canonical verdict from the
// pre-send resolved web choice so post-submit log confirmation can verify
// whether the web submission was actually the one that took effect before
// attributing an actor.
func inferIntendedReceiptVerdict(agentKind, toolName, choiceKey, choiceLabel string) string {
	if choiceKey == "esc" {
		return store.ReceiptVerdictDenied
	}
	// Question tools submitted with any non-Esc option (including an option
	// literally titled "No") or free-text answer always intend "answered".
	if isQuestionToolName(toolName) {
		return store.ReceiptVerdictAnswered
	}
	low := strings.ToLower(strings.TrimSpace(choiceLabel))
	low = strings.TrimSpace(numberedOptionPrefixRe.ReplaceAllString(low, ""))
	if low != "" {
		if low == "cancel" || low == "no" || strings.HasPrefix(low, "no,") || strings.HasPrefix(low, "no ") ||
			low == "deny" || strings.HasPrefix(low, "deny ") ||
			low == "reject" || strings.HasPrefix(low, "reject ") ||
			low == "decline" || strings.HasPrefix(low, "don't allow") || strings.HasPrefix(low, "do not allow") {
			return store.ReceiptVerdictDenied
		}
		if low == "yes" || strings.HasPrefix(low, "yes,") || strings.HasPrefix(low, "yes ") ||
			low == "allow" || strings.HasPrefix(low, "allow ") ||
			low == "always allow" || strings.HasPrefix(low, "always allow") ||
			low == "approve" || strings.HasPrefix(low, "approve ") ||
			low == "proceed" || strings.HasPrefix(low, "proceed ") ||
			low == "accept" || strings.HasPrefix(low, "accept ") ||
			low == "allowed" {
			return store.ReceiptVerdictAllowed
		}
		if low == "answered" || low == "submit" {
			return store.ReceiptVerdictAnswered
		}
	}
	return ""
}

// resolveWebChoiceLabelForReceipt determines the label of the actual option
// that keys target (e.g. "down"+"enter" lands on option 2, NOT the initially
// selected option 1), preferring pre-send resolved targets over screen fallback.
func resolveWebChoiceLabelForReceipt(agentKind, screenText string, keys []string, choiceKey, preResolvedTarget, clientChoice string) string {
	if choiceKey == "esc" {
		return "Cancel"
	}
	if lbl := strings.TrimSpace(preResolvedTarget); lbl != "" {
		return lbl
	}
	if keysHasEnter(keys) {
		if tgt, err := convo.ResolveMenuEnterTarget(agentKind, screenText, keys, clientChoice); err == nil && strings.TrimSpace(tgt) != "" {
			return strings.TrimSpace(tgt)
		}
		// Never fall back to initial selected option when navigation keys moved focus.
		for _, k := range keys {
			if k != "enter" && k != "Enter" && k != "return" && k != "Return" {
				return ""
			}
		}
	}
	return verifiedChoiceLabelFromScreen(agentKind, screenText, choiceKey, clientChoice)
}

func parseLogFileSnapshotOutput(out []byte) (cur logReceiptCursor, isRealSnap bool) {
	const prefix = "CORRAL_LOGSNAP\t"
	if !bytes.HasPrefix(out, []byte(prefix)) {
		return logReceiptCursor{}, false
	}
	nl := bytes.IndexByte(out, '\n')
	if nl < 0 {
		return logReceiptCursor{}, false
	}
	parts := strings.Split(strings.TrimSuffix(string(out[:nl]), "\r"), "\t")
	if len(parts) != 5 {
		return logReceiptCursor{}, false
	}
	off, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || off < 0 || parts[1] == "" || parts[2] == "" {
		return logReceiptCursor{}, false
	}
	seed := append([]byte(nil), out[nl+1:]...)
	return logReceiptCursor{
		captured:    true,
		dev:         parts[1],
		inode:       parts[2],
		offset:      off,
		atLineStart: parts[4] == "1",
		prefixSeed:  seed,
		mockMode:    false,
	}, true
}

func parseLogFileDeltaOutput(out []byte) (delta []byte, ok bool, fatal bool) {
	if bytes.HasPrefix(out, []byte("CORRAL_LOGDELTA_FAIL")) {
		return nil, false, true
	}
	const prefix = "CORRAL_LOGDELTA\t"
	if !bytes.HasPrefix(out, []byte(prefix)) {
		return nil, false, false
	}
	nl := bytes.IndexByte(out, '\n')
	if nl < 0 {
		return nil, false, false
	}
	return out[nl+1:], true, false
}

// captureLogReceiptCursor snapshots file identity (dev + inode) and absolute
// byte offset right before reply keys are sent. It is ONLY called when
// approvalReceiptsOn() is true, keeping default-off behavior identical to main
// with zero extra remote reads.
func (s *Server) captureLogReceiptCursor(ctx context.Context, sess *term.Session, socket, pane, agentKind, logPath string, isHerdr bool) logReceiptCursor {
	if !s.approvalReceiptsOn() || sess == nil || sess.State() != term.StateRunning {
		return logReceiptCursor{}
	}
	kind := strings.ToLower(strings.TrimSpace(agentKind))
	seedBytes := 0
	switch kind {
	case "claude":
		if strings.TrimSpace(logPath) == "" || sess.Client() == nil {
			return logReceiptCursor{}
		}
	case "codex":
		seedBytes = codexCursorSeedBytes
		codexInstanceLogMu.RLock()
		hasHook := codexInstanceLogHook != nil
		codexInstanceLogMu.RUnlock()
		if hasHook {
			raw, ok := s.readCodexInstanceLogTail(ctx, sess, pane, logPath)
			if !ok {
				return logReceiptCursor{}
			}
			return logReceiptCursor{
				captured:    true,
				offset:      int64(len(raw)),
				atLineStart: len(raw) == 0 || raw[len(raw)-1] == '\n',
				prefixSeed:  append([]byte(nil), raw...),
				mockMode:    true,
			}
		}
		lp := strings.TrimSpace(logPath)
		if lp == "" && isHerdr {
			lp = s.codexLogPathForHerdrPane(ctx, sess, socket, pane)
		}
		logPath = lp
		if logPath == "" || sess.Client() == nil {
			return logReceiptCursor{}
		}
	default:
		return logReceiptCursor{}
	}

	return s.snapshotLogFileCursor(ctx, sess, logPath, seedBytes)
}

func (s *Server) snapshotLogFileCursor(ctx context.Context, sess *term.Session, logPath string, seedBytes int) logReceiptCursor {
	if sess == nil || sess.Client() == nil || strings.TrimSpace(logPath) == "" {
		return logReceiptCursor{}
	}
	tctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	res, err := sshx.Exec(tctx, sess.Client(), logFileSnapshotCommand(logPath, seedBytes), seedBytes+512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return logReceiptCursor{}
	}
	if cur, isSnap := parseLogFileSnapshotOutput(res.Out); isSnap {
		return cur
	}
	// Fallback for mock SSH unit-test servers that intercept logPath commands
	// directly and return raw JSONL without running the shell script.
	if len(bytes.TrimSpace(res.Out)) == 0 {
		return logReceiptCursor{}
	}
	return logReceiptCursor{
		captured:    true,
		offset:      int64(len(res.Out)),
		atLineStart: len(res.Out) == 0 || res.Out[len(res.Out)-1] == '\n',
		prefixSeed:  append([]byte(nil), res.Out...),
		mockMode:    true,
	}
}

// recordApprovalReceipt persists a server-verified v2 approval receipt
// atomically. Requires non-empty pane, agent_session, verbatim instance_id,
// and valid evidence_source ('log_result' or 'rpc'). Audit logging, alert
// retraction, and WS broadcast occur ONLY when this call actually inserted the
// row (inserted == true), preventing duplicate audit attribution on concurrent
// retries. When actor_source is 'external' or 'unknown', web actor attribution
// is cleared so an external/terminal action is never misattributed.
func (s *Server) recordApprovalReceipt(
	ctx context.Context,
	actorID int64,
	actorUsername string,
	r *http.Request,
	sess *term.Session,
	receipt store.ApprovalReceipt,
	auditAction string,
) (store.ApprovalReceipt, bool, error) {
	if s == nil || sess == nil {
		return store.ApprovalReceipt{}, false, fmt.Errorf("missing session")
	}
	if !s.approvalReceiptsOn() {
		return store.ApprovalReceipt{}, false, nil
	}
	receipt.Pane = strings.TrimSpace(receipt.Pane)
	receipt.AgentSession = strings.TrimSpace(receipt.AgentSession)
	if receipt.Pane == "" || receipt.AgentSession == "" || receipt.InstanceID == "" {
		return store.ApprovalReceipt{}, false, nil
	}
	if receipt.EvidenceSource != store.ReceiptEvidenceLogResult && receipt.EvidenceSource != store.ReceiptEvidenceRPC {
		return store.ApprovalReceipt{}, false, nil
	}
	if receipt.EvidenceSource == store.ReceiptEvidenceLogResult && sess.State() != term.StateRunning {
		return store.ApprovalReceipt{}, false, nil
	}
	unattributed := receipt.ActorSource == store.ReceiptActorExternal || receipt.ActorSource == store.ReceiptActorUnknown
	if unattributed {
		actorID = 0
		actorUsername = ""
		auditAction = ""
	} else {
		if actorID <= 0 && r != nil {
			if u := currentUser(r); u != nil {
				actorID = u.ID
				if strings.TrimSpace(actorUsername) == "" {
					actorUsername = u.Username
				}
			}
		}
		if strings.TrimSpace(actorUsername) == "" && actorID > 0 && s.store != nil {
			if u, err := s.store.UserByID(ctx, actorID); err == nil && u != nil {
				actorUsername = u.Username
			}
		}
	}
	receipt.SessionID = sess.ID
	receipt.OwnerID = sess.OwnerID
	receipt.HostID = sess.HostID
	receipt.UserID = actorID
	receipt.Username = strings.TrimSpace(actorUsername)
	if lbl := receiptLabelForVerdict(receipt.Verdict); lbl != "" {
		receipt.ChoiceLabel = lbl
	}
	receipt.ChoiceLabel = clipWords(maskSecrets(normalizeSpace(receipt.ChoiceLabel)), 160)
	if receipt.Command != "" {
		receipt.Command = clipWords(maskSecrets(normalizeSpace(receipt.Command)), 200)
	}
	if receipt.CreatedAt <= 0 {
		receipt.CreatedAt = time.Now().UnixMilli()
	}

	saved := receipt
	inserted := true
	if s.store != nil {
		var err error
		saved, inserted, err = s.store.CreateApprovalReceipt(ctx, receipt)
		if err != nil {
			return store.ApprovalReceipt{}, false, err
		}
	}
	if !inserted {
		return saved, false, nil
	}

	if auditAction != "" && s.store != nil {
		detail := map[string]any{
			"session":         sess.ID,
			"pane":            saved.Pane,
			"agent_session":   saved.AgentSession,
			"choice":          saved.ChoiceLabel,
			"confirmed":       true,
			"evidence_source": saved.EvidenceSource,
		}
		if saved.Verdict != "" {
			detail["verdict"] = saved.Verdict
		}
		if saved.ActorSource != "" {
			detail["actor_source"] = saved.ActorSource
		}
		if saved.ChoiceKey != "" {
			detail["choice_key"] = saved.ChoiceKey
		}
		if saved.ToolName != "" {
			detail["tool_name"] = saved.ToolName
		}
		if saved.InstanceID != "" {
			detail["instance_id"] = saved.InstanceID
		}
		actx, acancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if r != nil {
			s.audit(r.WithContext(actx), auditAction, sess.HostName, detail)
		} else {
			uid := saved.UserID
			_ = s.store.Audit(actx, &uid, saved.Username, auditAction, sess.HostName, "", detail)
		}
		acancel()
	}

	// Retract ONLY the alert matching this session + pane + agent_session + verbatim instance.
	if saved.Pane != "" {
		s.retractPaneWaitAlertForInstance(sess, saved.Pane, saved.AgentSession, saved.InstanceID)
	}

	// Broadcast strictly to authorized viewers of THIS Corral session.
	if s.events != nil {
		viewers := s.approvalReceiptViewers(sess)
		s.events.BroadcastApprovalReceipt(viewers, saved)
	}

	return saved, true, nil
}

// retractPaneWaitAlertForInstance sends a quiet "handled" replacement ONLY if
// the currently active waitAlert on (sess, pane) belongs to this session,
// matches non-empty agentSession on both sides, and carries a matching
// non-empty verbatim instance ID.
func (s *Server) retractPaneWaitAlertForInstance(sess *term.Session, pane, agentSession, instanceID string) {
	if s == nil || sess == nil || pane == "" {
		return
	}
	tag := s.paneAlertTag(sess, pane)
	al := s.waitAlerts.endIfMatch(tag, sess.ID, agentSession, instanceID)
	if al == nil {
		return
	}
	s.sendHandledReplacement(al, agentAddressForSession(sess, pane))
}

func (s *Server) sendHandledReplacement(al *waitAlert, addr string) {
	if s == nil || al == nil {
		return
	}
	if addr == "" {
		addr = agentAddressForAlert(al)
	}
	tEn, tZh, bEn, bZh := alertText(alertHandled, al.subagent, al.taskEn, al.taskZh, "", "", al.ctxEn, al.ctxZh)
	note := notify.Note{
		Title: tEn, TitleZh: tZh, Body: bEn, BodyZh: bZh,
		URL:     addr,
		Tag:     al.tag,
		Replace: true,
		Quiet:   true,
		Kind:    "handled",
	}
	who := alertWhoMeta{
		taskEn:   al.taskEn,
		taskZh:   al.taskZh,
		ctxEn:    al.ctxEn,
		ctxZh:    al.ctxZh,
		host:     al.host,
		agentEn:  al.agentEn,
		agentZh:  al.agentZh,
		parentEn: al.parentEn,
		parentZh: al.parentZh,
	}
	who.applyTo(&note)
	s.replaceAlert(al.user, al, note, false)
}

// isApprovalChoiceReply reports whether keys represent a choice submission
// (digit key, Enter on a menu, or Esc cancel) rather than cursor navigation or
// checkbox toggling, and extracts the canonical choice key.
func isApprovalChoiceReply(keys []string, text string) (choiceKey string, ok bool) {
	if strings.TrimSpace(text) != "" || len(keys) == 0 {
		return "", false
	}
	if convo.IsMenuDigitKeys(keys) {
		return keys[0], true
	}
	if keysHasEnter(keys) {
		return "enter", true
	}
	if len(keys) == 1 && (keys[0] == "esc" || keys[0] == "Escape") {
		return "esc", true
	}
	return "", false
}

// isApprovalReceiptEligibleReply reports whether a reply is eligible for
// post-submit log receipt confirmation: either a choice submission (digit,
// Enter, Esc) OR a free-text answer to a structured question tool
// (AskUserQuestion / request_user_input / question). Non-question free-text
// replies (e.g. Bash amend notes) remain ineligible.
func isApprovalReceiptEligibleReply(agentKind, toolName string, keys []string, text string) (choiceKey string, isFreeTextAnswer bool, ok bool) {
	if ck, ok := isApprovalChoiceReply(keys, text); ok {
		return ck, false, true
	}
	if strings.TrimSpace(text) != "" && isQuestionToolName(toolName) {
		return "text", true, true
	}
	return "", false, false
}

// verifiedChoiceLabelFromScreen extracts the server-verified option label from
// the parsed on-screen menu for choiceKey, used solely to infer intendedVerdict
// for actor attribution (never written as the receipt verdict itself).
func verifiedChoiceLabelFromScreen(agentKind, screenText, choiceKey, verifiedTarget string) string {
	if choiceKey == "esc" {
		return "Cancel"
	}
	menu, ok := convo.ParseChoiceMenuFor(agentKind, screenText)
	if !ok || menu == nil || len(menu.Options) == 0 {
		return ""
	}
	if len(choiceKey) == 1 && choiceKey[0] >= '1' && choiceKey[0] <= '9' {
		wantNum := int(choiceKey[0] - '0')
		for _, o := range menu.Options {
			if o.Number == wantNum && strings.TrimSpace(o.Label) != "" {
				return strings.TrimSpace(o.Label)
			}
		}
		if wantNum >= 1 && wantNum <= len(menu.Options) && strings.TrimSpace(menu.Options[wantNum-1].Label) != "" {
			return strings.TrimSpace(menu.Options[wantNum-1].Label)
		}
		return ""
	}
	wantNorm := strings.ToLower(normalizeSpace(verifiedTarget))
	if wantNorm != "" {
		for _, o := range menu.Options {
			if strings.ToLower(normalizeSpace(o.Target)) == wantNorm || strings.ToLower(normalizeSpace(o.Label)) == wantNorm {
				if lbl := strings.TrimSpace(o.Label); lbl != "" {
					return lbl
				}
			}
		}
	}
	for _, o := range menu.Options {
		if o.Selected && strings.TrimSpace(o.Label) != "" {
			return strings.TrimSpace(o.Label)
		}
	}
	return ""
}

// logPathMatchesAgentSession verifies that when logPath encodes a session/thread
// UUID (Claude `<uuid>.jsonl` or Codex `rollout-...-<uuid>.jsonl`), it matches
// agentSession. Empty logPath returns true so hook-only callers still work.
func logPathMatchesAgentSession(agentKind, logPath, agentSession string) bool {
	sid := strings.TrimSpace(agentSession)
	if sid == "" {
		return false
	}
	lp := strings.TrimSpace(logPath)
	if lp == "" {
		return true
	}
	base := lp[strings.LastIndexByte(lp, '/')+1:]
	switch strings.ToLower(strings.TrimSpace(agentKind)) {
	case "codex":
		if m := codexRolloutName.FindStringSubmatch(base); m != nil {
			return strings.EqualFold(m[1], sid)
		}
	case "claude":
		if strings.HasSuffix(base, ".jsonl") {
			stem := strings.TrimSuffix(base, ".jsonl")
			if convoUUID.MatchString(stem) {
				return strings.EqualFold(stem, sid)
			}
		}
	}
	return true
}

// canConfirmApprovalFromLog reports whether req has the verbatim call/tool ID,
// non-empty pane, and non-empty agent_session (consistent with logPath) required
// to verify a final approval result in the agent's session log.
func canConfirmApprovalFromLog(req logReceiptConfirmReq) bool {
	if req.origInstID == "" || strings.TrimSpace(req.agentSession) == "" || strings.TrimSpace(req.pane) == "" {
		return false
	}
	if !logPathMatchesAgentSession(req.agentKind, req.logPath, req.agentSession) {
		return false
	}
	if strings.HasPrefix(req.origInstID, "herdr-ambiguous:") {
		return false
	}
	if _, isSub := convo.ParseReleasedSubagentInstanceID(req.origInstID); isSub {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(req.agentKind)) {
	case "claude", "codex":
		return true
	case "opencode":
		dbPath := strings.TrimSpace(req.logPath)
		if dbPath == "" {
			dbPath = strings.TrimSpace(req.cursor.ocDBPath)
		}
		return ocSessionID.MatchString(strings.TrimSpace(req.agentSession)) &&
			dbPath != "" &&
			req.cursor.captured &&
			req.cursor.isOpenCodeSQLite
	default:
		return false
	}
}

func (s *Server) execConvoLocateLive(ctx context.Context, sess *term.Session, pane string) (convoLocated, error) {
	if sess == nil || sess.Client() == nil {
		return convoLocated{}, errors.New("no ssh client")
	}
	mode := sess.CurrentPersistence()
	tmuxName := sess.CurrentTmuxSession()
	locCmd := convoLocateCommand(mode, tmuxName, pane)
	if mode == "tmux" {
		boundID := sess.CurrentTmuxSessionID()
		boundSrv, boundSock := sess.CurrentTmuxServerIdentity()
		if boundSock == "" || !isValidTmuxSocket(boundSock) {
			boundSock = tmuxSocketOf(sess)
		}
		if pane != "" || boundID != "" || boundSrv != "" || boundSock != "" {
			locCmd = convoLocateTmuxWithIdentity(tmuxName, boundID, boundSrv, boundSock, pane)
		}
	}
	lctx, lcancel := context.WithTimeout(ctx, 3*time.Second)
	defer lcancel()
	res, err := sshx.Exec(lctx, sess.Client(), locCmd, 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
	if err != nil {
		return convoLocated{}, err
	}
	return parseConvoLocate(string(res.Out)), nil
}

// verifyReceiptLiveProc re-checks AFTER log reading completes that the session
// is still running and (when expectedPID > 0) that the foreground agent process
// PID and start time have not changed.
func (s *Server) verifyReceiptLiveProc(ctx context.Context, req logReceiptConfirmReq) bool {
	if s == nil || s.closed.Load() || req.sess == nil || req.sess.State() != term.StateRunning {
		return false
	}
	select {
	case <-req.sess.Finished():
		return false
	default:
	}
	receiptConfirmMu.RLock()
	procHook := receiptLiveProcCheckHook
	receiptConfirmMu.RUnlock()
	if procHook != nil {
		return procHook(ctx, req)
	}
	if req.expectedPID <= 0 {
		return true
	}
	if req.isHerdr && req.agentKind == "codex" {
		codexInstanceLogMu.RLock()
		hasLogHook := codexInstanceLogHook != nil
		hasFrontHook := codexFrontHook != nil
		codexInstanceLogMu.RUnlock()
		if hasLogHook && !hasFrontHook {
			return true
		}
		front := s.codexFrontForHerdrPane(ctx, req.sess, req.socket, req.pane)
		return front != nil && front.fg && front.pid == req.expectedPID && front.start == req.expectedStart && strings.TrimSpace(front.sid) == req.agentSession
	}
	if req.isHerdr && req.agentKind == "claude" {
		probe, ok := s.runHerdrClaudeProbe(ctx, req.sess, req.socket, req.pane, req.agentSession, 64)
		if !ok {
			return false
		}
		if probe.noProc {
			return true
		}
		return probe.fgClaude != nil && probe.fgClaude.fg && probe.fgClaude.pid == req.expectedPID && probe.fgClaude.start == req.expectedStart
	}
	if req.isHerdr && req.agentKind == "opencode" {
		probe, ok := s.runHerdrClaudeProbe(ctx, req.sess, req.socket, req.pane, req.agentSession, 64)
		if !ok {
			return false
		}
		if !probe.noProc {
			if probe.fgClaude != nil || probe.fgClaudeNoSess != nil ||
				canonicalAgentKind(probe.otherFGAgent) != "opencode" ||
				probe.otherFGPID != req.expectedPID || probe.otherFGStart != req.expectedStart {
				return false
			}
		}
		// P1-02 / Round 3: Require positive foreground OpenCode session proof;
		// never fall back to cached session when SQLite callcheck fails.
		dbPath := strings.TrimSpace(req.logPath)
		if dbPath == "" {
			dbPath = strings.TrimSpace(req.cursor.ocDBPath)
		}
		if dbPath == "" || !ocSessionID.MatchString(req.agentSession) {
			return false
		}
		snap, err := s.ocCallCheck(ctx, req.sess, dbPath, req.agentSession, "")
		if err != nil || !snap.Found {
			return false
		}
		return s.verifyOpenCodeHerdrSessionLive(ctx, req.sess, req.socket, req.pane, req.agentSession, &snap)
	}
	if req.sess.Client() == nil {
		return false
	}
	lctx, lcancel := context.WithTimeout(ctx, 3*time.Second)
	defer lcancel()
	l, err := s.execConvoLocateLive(lctx, req.sess, req.pane)
	if err != nil {
		return false
	}
	if l.noProc {
		return true
	}
	if l.paneOther || l.paneMissing {
		return false
	}
	for i := range l.procs {
		p := l.procs[i]
		if p.pid == req.expectedPID && p.start == req.expectedStart && p.fg {
			if req.agentKind == "opencode" {
				dbPath := strings.TrimSpace(req.logPath)
				if dbPath == "" {
					dbPath = strings.TrimSpace(req.cursor.ocDBPath)
				}
				if dbPath == "" {
					dbPath = strings.TrimSpace(p.log)
				}
				if dbPath == "" || !ocSessionID.MatchString(req.agentSession) {
					return false
				}
				snap, ocErr := s.ocCallCheck(lctx, req.sess, dbPath, req.agentSession, "")
				if ocErr != nil || !snap.Found {
					return false
				}
				return s.verifyOpenCodeTmuxSessionLive(lctx, req.sess, req.pane, req.agentSession, &p, l, &snap)
			}
			return true
		}
	}
	return false
}

// startLogApprovalConfirm launches background post-reply verification against
// the agent's session log ONLY when an exact verbatim call_id / tool_use_id,
// pane, and agent_session are bound. If no hard post-cursor final log result
// appears within the window (or the turn aborts / process exits), it exits
// silently without writing a receipt or emitting any error status.
func (s *Server) startLogApprovalConfirm(req logReceiptConfirmReq) {
	if !s.approvalReceiptsOn() || req.sess == nil || s.closed.Load() {
		return
	}
	if !canConfirmApprovalFromLog(req) {
		return
	}
	req.agentKind = strings.ToLower(strings.TrimSpace(req.agentKind))
	req.agentSession = strings.TrimSpace(req.agentSession)
	req.pane = strings.TrimSpace(req.pane)
	// Preserve req.origInstID verbatim (do NOT TrimSpace or truncate).
	s.receiptVerifyWg.Add(1)
	go func() {
		defer s.receiptVerifyWg.Done()
		s.runLogApprovalConfirm(req)
	}()
}

func (s *Server) runLogApprovalConfirm(req logReceiptConfirmReq) {
	receiptConfirmMu.RLock()
	delays := append([]time.Duration(nil), receiptConfirmDelays...)
	readHook := receiptLogConfirmHook
	receiptConfirmMu.RUnlock()

	if len(delays) == 0 {
		return
	}

	sleepWait := func(d time.Duration) bool {
		if d <= 0 {
			return !s.closed.Load() && req.sess.State() == term.StateRunning
		}
		tm := time.NewTimer(d)
		defer tm.Stop()
		select {
		case <-tm.C:
			return !s.closed.Load() && req.sess.State() == term.StateRunning
		case <-req.sess.Finished():
			return false
		}
	}

	intended := req.intendedVerdict
	if intended == "" {
		intended = inferIntendedReceiptVerdict(req.agentKind, req.toolName, req.choiceKey, req.choiceLabel)
	}

	for _, waitDur := range delays {
		if !sleepWait(waitDur) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		var outcome convo.LogCallOutcome
		if readHook != nil {
			outcome = readHook(ctx, req)
		} else {
			outcome = s.checkLogCallOutcome(ctx, req)
		}
		cancel()
		if outcome.Aborted && !outcome.Resolved {
			// Turn aborted / user canceled without a final tool result: stop
			// polling immediately and never fabricate a receipt.
			return
		}
		if !outcome.Resolved {
			continue
		}
		// Item 10: Re-verify session is still running and foreground agent PID +
		// start time have not changed AFTER log reading returned.
		vctx, vcancel := context.WithTimeout(context.Background(), 3*time.Second)
		alive := s.verifyReceiptLiveProc(vctx, req)
		vcancel()
		if !alive {
			return
		}

		verdict := string(outcome.Verdict)
		label := receiptLabelForVerdict(verdict)
		if label == "" {
			return
		}
		var actorSource string
		var actorID int64
		var actorUsername string
		var auditAction string
		switch {
		case intended != "" && intended == verdict:
			actorSource = store.ReceiptActorWebKey
			actorID = req.actorID
			actorUsername = req.actorUsername
			auditAction = "approval.confirmed"
		case intended != "" && intended != verdict:
			// Log verdict disagrees with the web choice (e.g. terminal user
			// acted differently before web click took effect): record the
			// factual log outcome with NO web actor attribution.
			actorSource = store.ReceiptActorExternal
		default:
			actorSource = store.ReceiptActorUnknown
		}

		rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _, _ = s.recordApprovalReceipt(rctx, actorID, actorUsername, nil, req.sess, store.ApprovalReceipt{
			Pane:           req.pane,
			AgentSession:   req.agentSession,
			InstanceID:     req.origInstID,
			ToolName:       req.toolName,
			Command:        req.command,
			ChoiceKey:      req.choiceKey,
			ChoiceLabel:    label,
			EvidenceSource: store.ReceiptEvidenceLogResult,
			Verdict:        verdict,
			ActorSource:    actorSource,
		}, auditAction)
		rcancel()
		return
	}
}

// checkLogCallOutcome checks strictly for a post-cursor final tool/call result
// matching req.origInstID verbatim in the session log. Fails closed if file
// identity (dev+inode) changed, file shrank below cursor offset, or the byte
// before cursor offset is not '\n'.
func (s *Server) checkLogCallOutcome(ctx context.Context, req logReceiptConfirmReq) convo.LogCallOutcome {
	if req.sess == nil || req.sess.State() != term.StateRunning {
		return convo.LogCallOutcome{Aborted: true}
	}
	if req.agentKind == "opencode" {
		return s.checkOpenCodePartOutcome(ctx, req)
	}
	if !req.cursor.captured || !req.cursor.atLineStart {
		return convo.LogCallOutcome{Aborted: true}
	}
	if req.cursor.mockMode {
		return s.checkLogCallOutcomeMock(ctx, req)
	}
	logPath := strings.TrimSpace(req.logPath)
	if logPath == "" || req.sess.Client() == nil {
		return convo.LogCallOutcome{}
	}
	tctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	cmd := logFileReadSinceCommand(logPath, req.cursor.dev, req.cursor.inode, req.cursor.offset, claudeInstanceTailBytes)
	res, err := sshx.Exec(tctx, req.sess.Client(), cmd, claudeInstanceTailBytes+256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return convo.LogCallOutcome{}
	}
	delta, ok, fatal := parseLogFileDeltaOutput(res.Out)
	if fatal {
		// Truncation, file identity (dev/inode) change, or broken newline
		// boundary: permanently terminate confirmation without further retries.
		return convo.LogCallOutcome{Aborted: true}
	}
	if !ok || len(delta) == 0 {
		return convo.LogCallOutcome{}
	}
	switch req.agentKind {
	case "claude":
		return convo.CheckClaudeToolResultAfter(delta, req.origInstID, 0)
	case "codex":
		prefix := req.cursor.prefixSeed
		if len(prefix) > 0 && prefix[len(prefix)-1] != '\n' {
			prefix = append(append([]byte(nil), prefix...), '\n')
		}
		combined := make([]byte, 0, len(prefix)+len(delta))
		combined = append(combined, prefix...)
		combined = append(combined, delta...)
		return convo.CheckCodexCallOutcomeAfterWithSeed(combined, req.origInstID, len(prefix), req.initialCellID, req.toolName)
	default:
		return convo.LogCallOutcome{}
	}
}

func (s *Server) checkOpenCodePartOutcome(ctx context.Context, req logReceiptConfirmReq) convo.LogCallOutcome {
	if !req.cursor.captured || !req.cursor.isOpenCodeSQLite {
		return convo.LogCallOutcome{Aborted: true}
	}
	dbPath := strings.TrimSpace(req.logPath)
	if dbPath == "" {
		dbPath = strings.TrimSpace(req.cursor.ocDBPath)
	}
	if dbPath == "" || !ocSessionID.MatchString(req.agentSession) || req.origInstID == "" || req.sess.Client() == nil {
		return convo.LogCallOutcome{}
	}
	snap, err := s.ocCallCheck(ctx, req.sess, dbPath, req.agentSession, req.origInstID)
	if err != nil {
		return convo.LogCallOutcome{}
	}
	if !snap.Found || (snap.Schema != "v25" && snap.Schema != "v1") {
		return convo.LogCallOutcome{Aborted: true}
	}
	if snap.Target == nil {
		return convo.LogCallOutcome{}
	}
	if !snap.Target.Found {
		// The previously bound tool part row disappeared (e.g. /undo followed
		// by a new user message deleted undone rows): stop polling without
		// writing any receipt.
		return convo.LogCallOutcome{Aborted: true}
	}
	return convo.CheckOpenCodePartOutcome(*snap.Target, req.agentSession, req.origInstID, req.cursor.ocTimeUpdated)
}

func (s *Server) checkLogCallOutcomeMock(ctx context.Context, req logReceiptConfirmReq) convo.LogCallOutcome {
	var latest []byte
	var ok bool
	switch req.agentKind {
	case "claude":
		if strings.TrimSpace(req.logPath) == "" || req.sess.Client() == nil {
			return convo.LogCallOutcome{}
		}
		latest, ok = s.readClaudeInstanceLogTail(ctx, req.sess, req.logPath)
	case "codex":
		logPath := strings.TrimSpace(req.logPath)
		codexInstanceLogMu.RLock()
		hasHook := codexInstanceLogHook != nil
		codexInstanceLogMu.RUnlock()
		if !hasHook && (logPath == "" || req.sess.Client() == nil) {
			return convo.LogCallOutcome{}
		}
		latest, ok = s.readCodexInstanceLogTail(ctx, req.sess, req.pane, logPath)
	default:
		return convo.LogCallOutcome{}
	}
	if !ok {
		return convo.LogCallOutcome{}
	}
	fromOffset, aligned := convo.ComputePostCursorOffset(req.cursor.prefixSeed, latest)
	if !aligned {
		return convo.LogCallOutcome{Aborted: true}
	}
	if fromOffset > 0 && latest[fromOffset-1] != '\n' {
		return convo.LogCallOutcome{Aborted: true}
	}
	switch req.agentKind {
	case "claude":
		return convo.CheckClaudeToolResultAfter(latest, req.origInstID, fromOffset)
	case "codex":
		return convo.CheckCodexCallOutcomeAfterWithSeed(latest, req.origInstID, fromOffset, req.initialCellID, req.toolName)
	default:
		return convo.LogCallOutcome{}
	}
}

// GET /api/sessions/{id}/approval-receipts?pane=...&agent_session=...
// Returns recent server-verified v2 approval receipts strictly for this Corral
// session + pane + non-empty agent_session. Accessible only to the session
// owner or a user explicitly granted read-only share access to this session.
func (s *Server) apiListApprovalReceipts(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := r.PathValue("id")
	sess, err := s.terms.Get(u.ID, id)
	if err != nil {
		sess, err = s.terms.GetShared(u.ID, id)
		if err != nil {
			writeError(w, http.StatusNotFound, "not_found", "no such session")
			return
		}
	}
	pane := strings.TrimSpace(r.URL.Query().Get("pane"))
	agentSession := strings.TrimSpace(r.URL.Query().Get("agent_session"))
	if len(pane) > 128 || len(agentSession) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid query parameter")
		return
	}
	if pane != "" && !validSessionPane(sess.CurrentPersistence(), pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid pane")
		return
	}
	if agentSession == "" || pane == "" {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"receipts": []store.ApprovalReceipt{}})
		return
	}
	list := make([]store.ApprovalReceipt, 0)
	if s.approvalReceiptsOn() {
		v2List, err := s.store.ListApprovalReceipts(r.Context(), sess.ID, pane, agentSession, 30)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "failed to load approval receipts")
			return
		}
		list = append(list, v2List...)
	}
	if devinList, err := s.store.ListDevinApprovalReceipts(r.Context(), sess.ID, pane, agentSession, 30); err == nil && len(devinList) > 0 {
		list = append(list, devinList...)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"receipts": list})
}
