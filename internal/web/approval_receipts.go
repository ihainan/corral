package web

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const approvalReceiptMaxAge = 14 * 24 * time.Hour

// Package-level timing & read hook for server-side post-reply screen
// confirmation (overrideable in unit tests).
var (
	receiptConfirmMu          sync.RWMutex
	receiptConfirmDelays      = []time.Duration{200 * time.Millisecond, 350 * time.Millisecond, 500 * time.Millisecond, 700 * time.Millisecond, 900 * time.Millisecond, 1100 * time.Millisecond, 1250 * time.Millisecond}
	receiptConfirmStableDelay = 250 * time.Millisecond
	receiptConfirmReadHook    func(ctx context.Context, req screenReceiptConfirmReq) (screenConfirmSample, bool)
)

type screenConfirmSample struct {
	screenText      string
	liveInstanceID  string
	logStillPending bool
	logAnswered     bool
}

type screenReceiptConfirmReq struct {
	verifyID      string
	sess          *term.Session
	socket        string // herdr socket when herdr persistence, else tmux socket
	pane          string
	agentKind     string
	agentSession  string
	logPath       string
	origScreen    string
	origInstID    string
	toolName      string
	command       string
	choiceKey     string
	choiceLabel   string
	actorID       int64
	actorUsername string
	readAsAgy     bool
	readAsOCAnsi  bool
	isHerdr       bool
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

// recordApprovalReceipt persists a server-verified approval receipt atomically.
// Audit logging, alert retraction, and WS broadcast occur ONLY when this call
// actually inserted the row (inserted == true), preventing duplicate audit
// attribution on concurrent retries.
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
	receipt.SessionID = sess.ID
	receipt.OwnerID = sess.OwnerID
	receipt.HostID = sess.HostID
	receipt.UserID = actorID
	receipt.Username = strings.TrimSpace(actorUsername)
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
			"session":   sess.ID,
			"pane":      saved.Pane,
			"choice":    saved.ChoiceLabel,
			"confirmed": true,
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

	// Retract ONLY the alert matching this session + pane + instance (never
	// blindly clearing a newer prompt's alert on the same pane).
	if saved.Pane != "" {
		s.retractPaneWaitAlertForInstance(sess, saved.Pane, saved.InstanceID)
	}

	// Broadcast strictly to authorized viewers of THIS Corral session.
	if s.events != nil {
		viewers := s.approvalReceiptViewers(sess)
		s.events.BroadcastApprovalReceipt(viewers, saved)
	}

	return saved, true, nil
}

// retractPaneWaitAlertForInstance sends a quiet "handled" replacement ONLY if
// the currently active waitAlert on (sess, pane) belongs to this session and
// BOTH sides carry a matching non-empty instance ID.
func (s *Server) retractPaneWaitAlertForInstance(sess *term.Session, pane, instanceID string) {
	if s == nil || sess == nil || pane == "" {
		return
	}
	tag := s.paneAlertTag(sess, pane)
	al := s.waitAlerts.endIfMatch(tag, sess.ID, strings.TrimSpace(instanceID))
	if al == nil {
		return
	}
	s.sendHandledReplacement(al, agentAddress(sess.ID, pane))
}

func (s *Server) sendHandledReplacement(al *waitAlert, addr string) {
	if s == nil || al == nil {
		return
	}
	if addr == "" {
		addr = "/agents"
		if al.session != "" {
			addr = agentAddress(al.session, al.pane)
		}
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

// verifiedChoiceLabelFromScreen extracts the server-verified option label from
// the parsed on-screen menu for choiceKey, ensuring client-supplied text cannot
// forge arbitrary receipt labels or sneak free-text content into receipts.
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

// startScreenApprovalConfirm launches server-side post-reply screen
// verification after Corral itself typed keys into the remote pane.
// Returns the opaque verifyID returned in the reply JSON so the client can
// correlate timeout/unconfirmed status events.
func (s *Server) startScreenApprovalConfirm(req screenReceiptConfirmReq) string {
	if s == nil || req.sess == nil || req.choiceLabel == "" || s.closed.Load() {
		return ""
	}
	if req.verifyID == "" {
		req.verifyID = randomToken()
	}
	s.receiptVerifyWg.Add(1)
	go func() {
		defer s.receiptVerifyWg.Done()
		s.runScreenApprovalConfirm(req)
	}()
	return req.verifyID
}

type screenConfirmVerdict int

const (
	confirmWait        screenConfirmVerdict = iota // still pending / ambiguous redraw; keep polling
	confirmConfirmed                               // original prompt confirmed gone
	confirmUnconfirmed                             // new prompt appeared or ambiguous change; do NOT claim allowed
	confirmSameStill                               // original prompt still visibly on screen
)

var (
	receiptAnsiRe          = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	receiptChoiceLineRe    = regexp.MustCompile(`^[❯›>▶•*\[\(\s]*\d+[\.\)]\s+\S`)
	receiptDigitsRe        = regexp.MustCompile(`\d+`)
	receiptClockTimerRe    = regexp.MustCompile(`\b\d{1,2}:\d{2}(?::\d{2})?\b`)
	receiptDurationRe      = regexp.MustCompile(`\b\d+(?:\.\d+)?\s*(?:ms|s|sec|secs|m|min|mins|h|hr|hrs)\b`)
	receiptTokenCountRe    = regexp.MustCompile(`\b\d+(?:\.\d+)?\s*[kKmM]?\s*(?:tokens?|tok|ctx)\b`)
	receiptPercentCtxRe    = regexp.MustCompile(`\b\d{1,3}%\s*(?:ctx|context|used|left|remaining)?\b`)
	receiptCostRe          = regexp.MustCompile(`\$\d+(?:\.\d+)?`)
	receiptSpinnerPrefixRe = regexp.MustCompile(`^[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏◐◓◑◒✳✶✻✽✢·●○•|/\-\\]+\s*`)
)

// normalizeScreenContentLine strips ANSI escape sequences and collapses
// whitespace so screen comparisons check substantive text.
func normalizeScreenContentLine(line string) string {
	line = receiptAnsiRe.ReplaceAllString(line, "")
	line = strings.TrimSpace(line)
	if line == "" {
		return ""
	}
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(strings.Join(fields, " "))
}

// stripLeadingPromptDecor strips cursor/border glyphs from a normalized line
// so "❯ 1. yes" and "1. yes" normalize to the same anchor form.
func stripLeadingPromptDecor(norm string) string {
	return strings.TrimSpace(strings.TrimLeft(norm, "❯›>▶•*│┃|+-[]( "))
}

// lineDigitSkeleton replaces runs of digits with '#' and strips leading spinner
// glyphs so lines that differ only by a ticking timer, spinner frame, or token
// counter collapse to the same skeleton.
func lineDigitSkeleton(norm string) string {
	s := receiptSpinnerPrefixRe.ReplaceAllString(norm, "")
	s = receiptDigitsRe.ReplaceAllString(s, "#")
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

// isVolatileStatusLine reports whether a normalized line looks like a frame-by-
// frame volatile status bar, timer, spinner, token/context/cost meter, or
// keyboard shortcut footer that changes even while the original prompt is still
// waiting on screen.
func isVolatileStatusLine(norm string) bool {
	if norm == "" {
		return true
	}
	// Strip known footer/shortcut phrases.
	for _, frag := range []string{
		"? for shortcuts",
		"esc to interrupt",
		"esc to cancel",
		"esc to skip",
		"esc to dismiss",
		"enter to select",
		"enter to confirm",
		"enter to continue",
		"tab to amend",
		"shift+tab",
		"ctrl+c",
		"↑/↓",
		"↑↓",
		"auto-deny",
		"auto-reject",
	} {
		if strings.Contains(norm, frag) {
			return true
		}
	}
	// Token/context/cost status bars (e.g. "1.2k tokens", "ctx 42%", "$0.04").
	if receiptTokenCountRe.MatchString(norm) || receiptCostRe.MatchString(norm) {
		return true
	}
	// Clock/timer/duration/spinner-only lines: strip spinner, timers, durations,
	// percentages, and generic status keywords; if nothing substantive remains,
	// treat the line as volatile chrome.
	rem := receiptSpinnerPrefixRe.ReplaceAllString(norm, "")
	rem = receiptClockTimerRe.ReplaceAllString(rem, " ")
	rem = receiptDurationRe.ReplaceAllString(rem, " ")
	rem = receiptPercentCtxRe.ReplaceAllString(rem, " ")
	rem = receiptDigitsRe.ReplaceAllString(rem, " ")
	volatileWords := map[string]struct{}{
		"waiting": {}, "elapsed": {}, "time": {}, "timer": {}, "remaining": {},
		"left": {}, "used": {}, "in": {}, "for": {}, "auto": {}, "timeout": {},
		"tokens": {}, "token": {}, "tok": {}, "ctx": {}, "context": {}, "cost": {},
		"thinking": {}, "working": {}, "loading": {}, "streaming": {}, "pending": {},
		"connecting": {}, "reconnecting": {}, "pondering": {}, "brewing": {},
		"clauding": {}, "churning": {}, "mulling": {}, "processing": {}, "running": {},
		"mode": {}, "plan": {}, "normal": {}, "auto-accept": {}, "accept": {},
		"edits": {}, "bypass": {}, "permissions": {}, "permission": {}, "status": {},
		"you": {}, "user": {}, "input": {}, "approval": {}, "confirm": {},
		"claude": {}, "codex": {}, "devin": {}, "opencode": {}, "agy": {},
		"sonnet": {}, "opus": {}, "haiku": {}, "gpt": {}, "model": {},
	}
	substantiveWords := 0
	for _, tok := range strings.FieldsFunc(rem, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-'
	}) {
		w := strings.Trim(tok, "-")
		if w == "" {
			continue
		}
		if _, ok := volatileWords[w]; ok {
			continue
		}
		if len([]rune(w)) >= 2 {
			substantiveWords++
		}
	}
	return substantiveWords == 0
}

// isSubstantiveScreenLine reports whether a normalized line carries actual
// non-volatile content rather than empty prompt chrome, box borders, timers,
// spinners, token meters, or footer hints.
func isSubstantiveScreenLine(norm string) bool {
	if len([]rune(norm)) < 3 {
		return false
	}
	hasAlphaNum := false
	for _, r := range norm {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasAlphaNum = true
			break
		}
	}
	if !hasAlphaNum {
		return false
	}
	return !isVolatileStatusLine(norm)
}

// extractOrigPromptAnchors extracts normalized anchor strings (prompt
// question/title lines and option lines) from origScreen. Every extracted
// anchor must be absent from nextScreen before screen evidence can confirm
// that the prompt was dismissed.
func extractOrigPromptAnchors(agentKind, origScreen string) []string {
	seen := make(map[string]struct{})
	var anchors []string
	add := func(s string) {
		norm := stripLeadingPromptDecor(normalizeScreenContentLine(s))
		if len([]rune(norm)) < 3 {
			return
		}
		if _, ok := seen[norm]; ok {
			return
		}
		seen[norm] = struct{}{}
		anchors = append(anchors, norm)
	}

	rawLines := strings.Split(origScreen, "\n")
	if menu, ok := convo.ParseChoiceMenuFor(agentKind, origScreen); ok && menu != nil {
		for _, opt := range menu.Options {
			lbl := normalizeScreenContentLine(opt.Label)
			if opt.Number > 0 && lbl != "" {
				add(fmt.Sprintf("%d. %s", opt.Number, lbl))
				add(fmt.Sprintf("%d) %s", opt.Number, lbl))
			}
			if len([]rune(lbl)) >= 4 {
				add(lbl)
			}
		}
		// Nearest non-empty line above the menu block is the prompt question/heading.
		if menu.MenuTop > 0 && menu.MenuTop <= len(rawLines) {
			for i := menu.MenuTop - 1; i >= 0; i-- {
				norm := normalizeScreenContentLine(rawLines[i])
				if len([]rune(norm)) >= 3 {
					add(norm)
					break
				}
			}
		}
	}
	if agentKind == "claude" {
		if sem, ok := convo.ParseClaudePromptSemantic(origScreen); ok && sem != nil {
			add(sem.RawQuestion)
			for _, ql := range sem.QuestionLines {
				add(ql)
			}
		}
	}
	for _, raw := range rawLines {
		norm := normalizeScreenContentLine(raw)
		if norm == "" {
			continue
		}
		if receiptChoiceLineRe.MatchString(norm) {
			add(norm)
			continue
		}
		if strings.HasSuffix(norm, "?") || strings.HasSuffix(norm, "？") {
			add(norm)
			continue
		}
		switch norm {
		case "bash command", "edit file", "write file", "permission required", "run command", "allow command":
			add(norm)
		}
	}
	return anchors
}

// origPromptAnchorsStillVisible reports whether any anchor from origScreen
// (prompt question/title line or option line) is still visible on nextScreen.
// For example, a narrow pane where only the question and the first option
// remain visible (so full menu parsing fails) still matches its anchors and
// MUST NOT confirm the approval receipt.
func origPromptAnchorsStillVisible(agentKind, origScreen, nextScreen string) (anchorsFound bool, stillVisible bool) {
	anchors := extractOrigPromptAnchors(agentKind, origScreen)
	if len(anchors) == 0 {
		return false, false
	}
	for _, raw := range strings.Split(nextScreen, "\n") {
		norm := normalizeScreenContentLine(raw)
		if norm == "" {
			continue
		}
		stripped := stripLeadingPromptDecor(norm)
		for _, anc := range anchors {
			if norm == anc || stripped == anc || strings.Contains(stripped, anc) {
				return true, true
			}
		}
	}
	return true, false
}

// screenShowsNewUnrelatedContent reports whether nextScreen provides positive
// evidence that ALL original prompt anchors disappeared AND substantive,
// non-volatile new content unrelated to origScreen appeared on screen.
// Blank screens, partial redraws, narrow panes still showing the prompt or
// first option, subsets/truncations of origScreen lines, timers, spinners,
// token counters, and status-bar chrome all return false.
func screenShowsNewUnrelatedContent(agentKind, origScreen, nextScreen string) bool {
	if strings.TrimSpace(nextScreen) == "" {
		return false
	}
	anchorsFound, stillVisible := origPromptAnchorsStillVisible(agentKind, origScreen, nextScreen)
	if !anchorsFound || stillVisible {
		return false
	}
	var origLines []string
	origSet := make(map[string]struct{})
	origSkeletons := make(map[string]struct{})
	for _, raw := range strings.Split(origScreen, "\n") {
		if norm := normalizeScreenContentLine(raw); norm != "" {
			origLines = append(origLines, norm)
			origSet[norm] = struct{}{}
			if sk := lineDigitSkeleton(norm); sk != "" {
				origSkeletons[sk] = struct{}{}
			}
		}
	}
	for _, raw := range strings.Split(nextScreen, "\n") {
		norm := normalizeScreenContentLine(raw)
		if !isSubstantiveScreenLine(norm) {
			continue
		}
		if _, seen := origSet[norm]; seen {
			continue
		}
		// Reject lines that differ from origScreen only in ticking numbers/spinners.
		if sk := lineDigitSkeleton(norm); sk != "" {
			if _, seen := origSkeletons[sk]; seen {
				continue
			}
		}
		// Reject truncated/wrapped slices of lines that were already part of origScreen.
		partOfOrig := false
		for _, orig := range origLines {
			if strings.Contains(orig, norm) {
				partOfOrig = true
				break
			}
		}
		if !partOfOrig {
			return true
		}
	}
	return false
}

// evaluateScreenConfirmSample applies strict positive-evidence criteria:
//   - With stable origInstID:
//   - same instance still pending in log or on screen -> confirmSameStill
//   - a DIFFERENT non-empty instance ID appeared -> confirmUnconfirmed (never claim our choice took effect)
//   - a menu is present on screen: same prompt -> confirmSameStill; different prompt -> confirmUnconfirmed
//   - original prompt anchors (question/title or any option line) still visible -> confirmSameStill
//   - no menu & no original prompt anchors on screen AND !logStillPending:
//   - logAnswered (tool_result recorded for origInstID) -> confirmConfirmed immediately
//   - substantive non-volatile new unrelated content on screen stably across 2 reads -> confirmConfirmed
//   - blank/redraw/timer-only/unchanged screen -> confirmWait (never confirms; better no receipt than false receipt)
//   - Without stable origInstID:
//   - menu present on screen: same prompt -> confirmSameStill; different prompt -> confirmUnconfirmed
//   - original prompt anchors still visible -> confirmSameStill
//   - no menu & all original prompt anchors gone -> confirmConfirmed ONLY when substantive non-volatile new unrelated content appears stably across 2 reads
func evaluateScreenConfirmSample(
	agentKind, origScreen, origInstID string,
	sample screenConfirmSample,
	consecutiveClear int,
) (verdict screenConfirmVerdict, nextClear int) {
	// Parse any menu currently visible on screen.
	_, hasMenu := convo.ParseChoiceMenuFor(agentKind, sample.screenText)
	if !hasMenu && agentKind == "claude" {
		if _, ok := convo.ParseClaudePromptSemantic(sample.screenText); ok {
			hasMenu = true
		}
	}

	if origInstID != "" {
		if sample.liveInstanceID != "" && sample.liveInstanceID != origInstID {
			return confirmUnconfirmed, 0
		}
		if sample.liveInstanceID == origInstID || sample.logStillPending {
			return confirmSameStill, 0
		}
		if hasMenu {
			if convo.MenuPromptSameFor(agentKind, origScreen, sample.screenText) {
				return confirmSameStill, 0
			}
			// A different menu appeared without proving our choice applied.
			return confirmUnconfirmed, 0
		}
		if _, stillVisible := origPromptAnchorsStillVisible(agentKind, origScreen, sample.screenText); stillVisible {
			return confirmSameStill, 0
		}
		if sample.logAnswered {
			return confirmConfirmed, consecutiveClear + 1
		}
		if screenShowsNewUnrelatedContent(agentKind, origScreen, sample.screenText) {
			nextClear = consecutiveClear + 1
			if nextClear >= 2 {
				return confirmConfirmed, nextClear
			}
			return confirmWait, nextClear
		}
		return confirmWait, 0
	}

	// No stable instance ID: require menu gone, ALL original prompt anchors
	// gone, AND substantive non-volatile new unrelated screen content stably
	// across 2 reads.
	if hasMenu {
		if convo.MenuPromptSameFor(agentKind, origScreen, sample.screenText) {
			return confirmSameStill, 0
		}
		return confirmUnconfirmed, 0
	}
	if _, stillVisible := origPromptAnchorsStillVisible(agentKind, origScreen, sample.screenText); stillVisible {
		return confirmSameStill, 0
	}
	if screenShowsNewUnrelatedContent(agentKind, origScreen, sample.screenText) {
		nextClear = consecutiveClear + 1
		if nextClear >= 2 {
			return confirmConfirmed, nextClear
		}
		return confirmWait, nextClear
	}
	return confirmWait, 0
}

func (s *Server) runScreenApprovalConfirm(req screenReceiptConfirmReq) {
	receiptConfirmMu.RLock()
	delays := append([]time.Duration(nil), receiptConfirmDelays...)
	stableDelay := receiptConfirmStableDelay
	readHook := receiptConfirmReadHook
	receiptConfirmMu.RUnlock()

	if len(delays) == 0 {
		return
	}

	consecutiveClear := 0
	lastVerdict := confirmWait

	sleepWait := func(d time.Duration) bool {
		if d <= 0 {
			return true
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

	for i := 0; i < len(delays); i++ {
		waitDur := delays[i]
		if consecutiveClear > 0 && stableDelay > 0 && stableDelay < waitDur {
			waitDur = stableDelay
		}
		if !sleepWait(waitDur) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		var sample screenConfirmSample
		var ok bool
		if readHook != nil {
			sample, ok = readHook(ctx, req)
		} else {
			sample, ok = s.readScreenForReceiptConfirm(ctx, req)
		}
		cancel()
		if !ok {
			consecutiveClear = 0
			lastVerdict = confirmWait
			continue
		}
		verdict, nextClear := evaluateScreenConfirmSample(req.agentKind, req.origScreen, req.origInstID, sample, consecutiveClear)
		consecutiveClear = nextClear
		lastVerdict = verdict
		switch verdict {
		case confirmConfirmed:
			rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _, _ = s.recordApprovalReceipt(rctx, req.actorID, req.actorUsername, nil, req.sess, store.ApprovalReceipt{
				Pane:         req.pane,
				AgentSession: req.agentSession,
				InstanceID:   req.origInstID,
				ToolName:     req.toolName,
				Command:      req.command,
				ChoiceKey:    req.choiceKey,
				ChoiceLabel:  req.choiceLabel,
			}, "approval.confirmed")
			rcancel()
			return
		case confirmUnconfirmed:
			if s.events != nil {
				s.events.BroadcastApprovalReceiptStatus([]int64{req.actorID}, ApprovalReceiptStatusEvent{
					SessionID:  req.sess.ID,
					Pane:       req.pane,
					InstanceID: req.origInstID,
					VerifyID:   req.verifyID,
					Status:     "unconfirmed",
				})
			}
			return
		}
	}

	// Timed out without confirming dismissal: emit timeout if the same prompt
	// was still visibly waiting, otherwise neutral "unconfirmed".
	status := "unconfirmed"
	if lastVerdict == confirmSameStill {
		status = "timeout"
	}
	if s.events != nil {
		s.events.BroadcastApprovalReceiptStatus([]int64{req.actorID}, ApprovalReceiptStatusEvent{
			SessionID:  req.sess.ID,
			Pane:       req.pane,
			InstanceID: req.origInstID,
			VerifyID:   req.verifyID,
			Status:     status,
		})
	}
}

func (s *Server) readScreenForReceiptConfirm(ctx context.Context, req screenReceiptConfirmReq) (screenConfirmSample, bool) {
	var sample screenConfirmSample
	if req.sess == nil || req.sess.State() != term.StateRunning || req.sess.Client() == nil {
		return sample, false
	}
	if req.isHerdr {
		c, err := herdrDialWaitFn(ctx, req.sess.Client(), req.socket, 2*time.Second)
		if err != nil {
			return sample, false
		}
		defer c.Close()
		var full string
		if req.readAsOCAnsi {
			if ansiRaw, aerr := c.ReadPaneANSI(ctx, req.pane, "visible", 0); aerr == nil {
				menu := strings.TrimRight(strings.ReplaceAll(ansiRaw, "\r\n", "\n"), " \t\n")
				full = strings.TrimRight(panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(menu), ""), " \t\n")
			}
		}
		if full == "" {
			var rerr error
			full, _, _, _, rerr = paneScreenFullFor(ctx, c, req.pane, req.readAsAgy)
			if rerr != nil {
				return sample, false
			}
		}
		sample.screenText = full
	} else {
		shown, _, err := s.execConvoScreenJoined(ctx, req.sess, req.pane, req.socket, nil)
		if err != nil {
			return sample, false
		}
		sample.screenText = string(shown)
	}

	// Enrich with authoritative log-side instance check when available.
	if req.origInstID != "" {
		switch req.agentKind {
		case "claude":
			if sem, semOK := convo.ParseClaudePromptSemantic(sample.screenText); semOK {
				if req.logPath != "" {
					m, _ := s.verifyClaudePromptAgainstLogWithWant(ctx, req.sess, req.logPath, sem, req.origInstID)
					if m.Status == convo.InstanceOK && m.ID != "" {
						sample.liveInstanceID = m.ID
						if m.ID == req.origInstID {
							sample.logStillPending = true
						}
					} else if m.Status == convo.InstanceAnswered {
						sample.logAnswered = true
					}
				} else if req.isHerdr {
					hp, _ := s.herdrSocks.paneOf(req.sess.ID, req.pane)
					if info := s.resolveHerdrScreenClaudeInfo(ctx, req.sess, req.socket, req.pane, hp, sem); info.instID != "" {
						sample.liveInstanceID = info.instID
						if info.instID == req.origInstID {
							sample.logStillPending = true
						}
					}
				}
			} else if req.logPath != "" {
				if s.claudeInstanceAlreadyAnsweredInLog(ctx, req.sess, req.logPath, req.origInstID) {
					sample.logAnswered = true
				}
			}
		case "codex":
			cx := s.resolveCodexPendingCall(ctx, req.sess, req.pane, req.logPath)
			if cx.Status == convo.InstanceOK && cx.CallID != "" {
				sample.liveInstanceID = cx.CallID
				if cx.CallID == req.origInstID {
					sample.logStillPending = true
				}
			}
		}
	}
	return sample, true
}

// GET /api/sessions/{id}/approval-receipts?pane=...&agent_session=...
// Returns recent server-verified approval receipts strictly for this Corral
// session. Accessible only to the session owner or a user explicitly granted
// read-only share access to this session.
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
	list, err := s.store.ListApprovalReceipts(r.Context(), sess.ID, pane, agentSession, 30)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to load approval receipts")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"receipts": list})
}
