//go:build linux

package agent

import (
	"context"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	exitPartialSent = 23

	// Maximum bytes tailed from the agent JSONL log on the initial host-side
	// pending call verification pass (expands up to 4 MiB when needed).
	semLogTailBytes = 512 << 10

	callGateCodexPrefixSeedCap   = 64 << 10
	callGateExpandedLogTailBytes = 4 << 20
	callGateMovedRepaintChecks   = 6
	callGateMovedRepaintStep     = 50 * time.Millisecond
)

// clipPromptRegion bounds refusal evidence prompt text so RPC responses stay
// well below frame limits while preserving the prompt region verbatim.
func clipPromptRegion(s string) string {
	const maxLen = 4096
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

// clipScreenEvidence keeps wire frames well below MaxFrameSize while leaving
// full visible screens intact so the gateway can redact before 64 KiB capping.
func clipScreenEvidence(raw []byte) string {
	const maxLen = 256 << 10
	if len(raw) == 0 {
		return ""
	}
	if len(raw) <= maxLen {
		return string(raw)
	}
	n := maxLen
	for n > 0 && !utf8.RuneStart(raw[n]) {
		n--
	}
	return string(raw[:n])
}

func (r *gatedRun) recordScreenEvidence(raw []byte) {
	if len(raw) == 0 {
		return
	}
	r.lastScreenText = clipScreenEvidence(raw)
}

func (r *gatedRun) recordLogExpected(chk convo.ClaudeInstanceCheck) {
	id := strings.TrimSpace(chk.CurrentID)
	if id == "" {
		id = strings.TrimSpace(chk.WantID)
	}
	if chk.ToolName == "" && len(chk.ToolInput) == 0 && id == "" {
		return
	}
	r.lastLogExpected = &proto.PaneSendLogExpected{
		InstanceID: id,
		Tool:       strings.TrimSpace(chk.ToolName),
		Input:      append([]byte(nil), chk.ToolInput...),
		Cwd:        strings.TrimSpace(chk.CWD),
		Version:    strings.TrimSpace(chk.Version),
	}
}

func (r *gatedRun) refusalResult(exit int, stage string, keyIndex, keysSent int, reason string, sem *convo.PromptSemantic) proto.PaneSendResult {
	res := proto.PaneSendResult{
		Exit:          exit,
		Stage:         stage,
		KeyIndex:      keyIndex,
		Reason:        reason,
		KeysSent:      keysSent,
		ParserVersion: convo.PromptSemanticVersion,
		ScreenText:    r.lastScreenText,
		LogExpected:   r.lastLogExpected,
	}
	if reason == "check_failed" || reason == "typed_check_failed" {
		res.CheckLookup = r.checkFailedLookup
	}
	if sem != nil {
		res.PromptRegion = clipPromptRegion(sem.RegionText)
		res.PromptSummary = sem.SummaryJSON()
	} else if r.lastPromptRegion != "" || r.lastPromptSummary != "" {
		res.PromptRegion = r.lastPromptRegion
		res.PromptSummary = r.lastPromptSummary
	}
	return res
}

func (r *gatedRun) recordPromptSem(sem *convo.PromptSemantic) {
	if sem == nil {
		return
	}
	r.lastPromptRegion = clipPromptRegion(sem.RegionText)
	r.lastPromptSummary = sem.SummaryJSON()
}

func exitCodeToRefusalReason(code int) string {
	switch code {
	case 3:
		return "agent_changed"
	case 4:
		return "send_failed"
	case 5:
		return "typed_not_sent"
	case 6:
		return "type_failed"
	case 7:
		return "busy"
	case 8:
		return "no_screen"
	case 9:
		return "not_waiting"
	case 10:
		return "screen_changed"
	case 11:
		return "cannot_verify"
	case 12:
		return "agent_busy"
	case 17:
		return "draft"
	case 18:
		return "enter_not_taken"
	case 20:
		return "menu_changed"
	case 21:
		return "menu_unreadable"
	case exitTmuxPaneMoved:
		return "pane_moved"
	case exitPartialSent:
		return "partial_sent"
	case exitCheckFailed:
		return "check_failed"
	case exitCheckFailedTyped:
		return "typed_check_failed"
	default:
		return "refused"
	}
}

// parseCallGate parses "call:<agent>:<hexAgentSession>:<hexCallID>[:<hexTarget>[:<hexStep>]]".
// <agent> must be "claude" or "codex"; <hexAgentSession> and <hexCallID> must
// decode to non-empty strings (preserving <callID> verbatim without trimming).
// When 5 segments are provided, <hexTarget> may be empty (e.g. free-text
// question answers that bind only <hexStep>).
func parseCallGate(raw string, g *parsedGate) {
	parts := strings.Split(strings.TrimPrefix(raw, "call:"), ":")
	if len(parts) < 3 || len(parts) > 5 {
		g.callBad = true
		return
	}
	ag := strings.ToLower(strings.TrimSpace(parts[0]))
	if ag != "claude" && ag != "codex" {
		g.callBad = true
		return
	}
	sidBytes, err1 := hex.DecodeString(parts[1])
	idBytes, err2 := hex.DecodeString(parts[2])
	if err1 != nil || err2 != nil || strings.TrimSpace(string(sidBytes)) == "" || len(idBytes) == 0 {
		g.callBad = true
		return
	}
	g.callGate = true
	g.callAgent = ag
	g.callSID = strings.TrimSpace(string(sidBytes))
	g.callID = string(idBytes)
	g.gate = "call:" + ag + ":" + parts[1] + ":" + parts[2]
	if len(parts) >= 4 {
		if parts[3] == "" {
			if len(parts) == 4 {
				g.menuWantBad = true
			}
		} else {
			b, err := hex.DecodeString(parts[3])
			if err != nil || len(b) == 0 {
				g.menuWantBad = true
			} else {
				g.menuWant = string(b)
			}
		}
	}
	if len(parts) == 5 {
		b, err := hex.DecodeString(parts[4])
		if err != nil || len(b) == 0 {
			g.callBad = true
			return
		}
		g.stepWant = string(b)
	}
}

func (r *gatedRun) callLogCapabilityAndPath() (wantCap, logPath string, ok bool) {
	logPath = strings.TrimSpace(r.p.LogPath)
	if logPath == "" {
		return "", "", false
	}
	switch r.pg.callAgent {
	case "claude":
		wantCap = proto.ReadAgentLogsClaude
		if !strings.EqualFold(filepath.Base(logPath), r.pg.callSID+".jsonl") {
			return "", "", false
		}
	case "codex":
		wantCap = proto.ReadAgentLogsCodex
		if gotSID := codexLogSID(logPath); gotSID == "" || !strings.EqualFold(gotSID, r.pg.callSID) {
			return "", "", false
		}
	default:
		return "", "", false
	}
	return wantCap, logPath, true
}

func (r *gatedRun) readCallLogTailWithCursorMax(maxBytes int64) ([]byte, *proto.PaneSendLogCursor, bool) {
	wantCap, logPath, ok := r.callLogCapabilityAndPath()
	if !ok {
		return nil, nil, false
	}
	if r.ps.val != nil {
		f, capCat, ok := r.ps.val.OpenChecked(logPath)
		if !ok || capCat != wantCap {
			if f != nil {
				_ = f.Close()
			}
			return nil, nil, false
		}
		defer f.Close()
		tail, cur, err := readTailWithCursorFromFile(f, maxBytes)
		if err != nil {
			return nil, nil, false
		}
		return tail, cur, true
	}
	if r.ps.locator != nil && r.ps.locator.rd != nil {
		tail, cur, err := r.ps.locator.rd.readTailWithCursor(wantCap, logPath, maxBytes)
		if err != nil {
			return nil, nil, false
		}
		return tail, cur, true
	}
	return nil, nil, false
}

func (r *gatedRun) statCallLogCursor() (*proto.PaneSendLogCursor, bool) {
	wantCap, logPath, ok := r.callLogCapabilityAndPath()
	if !ok {
		return nil, false
	}
	if r.ps.val != nil {
		f, capCat, ok := r.ps.val.OpenChecked(logPath)
		if !ok || capCat != wantCap {
			if f != nil {
				_ = f.Close()
			}
			return nil, false
		}
		defer f.Close()
		cur, err := statCursorFromFile(f)
		if err != nil {
			return nil, false
		}
		return cur, true
	}
	if r.ps.locator != nil && r.ps.locator.rd != nil {
		cur, err := r.ps.locator.rd.statCursor(wantCap, logPath)
		if err != nil {
			return nil, false
		}
		return cur, true
	}
	return nil, false
}

func sameLogCursorSnapshot(a, b *proto.PaneSendLogCursor) bool {
	if a == nil || b == nil {
		return false
	}
	return a.Dev == b.Dev && a.Inode == b.Inode && a.Offset == b.Offset
}

func (r *gatedRun) verifyCallStep(rd convo.DialogReadiness) bool {
	if r.pg.stepWant == "" {
		return true
	}
	return convo.DialogStepKey(r.pg.callAgent, rd) == r.pg.stepWant
}

// checkAndAdvanceCallCursor guards against mid-sequence log rotation or
// truncation once keys have started flowing, and optionally advances
// r.callLogCursor right before the final submitting Enter so intermediate
// navigation log lines are excluded from post-submit receipt polling.
func (r *gatedRun) checkAndAdvanceCallCursor(cur *proto.PaneSendLogCursor, keysSent int, advance bool) bool {
	if cur == nil {
		return true
	}
	if r.callLogCursor == nil {
		if keysSent == 0 || advance {
			r.callLogCursor = cur
		}
		return true
	}
	if keysSent > 0 {
		if cur.Dev != r.callLogCursor.Dev || cur.Inode != r.callLogCursor.Inode || cur.Offset < r.callLogCursor.Offset {
			return false
		}
	}
	if keysSent == 0 || advance {
		r.callLogCursor = cur
	}
	return true
}

func (r *gatedRun) readAtomicCallLogAndScreen(maxBytes int64, needJoined bool) (tail []byte, cur *proto.PaneSendLogCursor, raw []byte, joined string, exitCode int, reason string) {
	for attempt := 0; attempt < 2; attempt++ {
		var ok bool
		tail, cur, ok = r.readCallLogTailWithCursorMax(maxBytes)
		if !ok || cur == nil {
			return nil, nil, nil, "", 11, "log_unreadable"
		}
		var screenOK bool
		raw, screenOK = r.readPlainScreen(false)
		if !screenOK {
			if r.paneMoved {
				return nil, nil, nil, "", exitTmuxPaneMoved, "pane_moved"
			}
			if r.checkFailed {
				return nil, nil, nil, "", exitCheckFailed, "check_failed"
			}
			return nil, nil, nil, "", 10, "no_screen"
		}
		joined = ""
		if needJoined && r.pg.callAgent == "claude" {
			joined = r.readJoinedPlainScreen(raw)
			if r.paneMoved {
				return nil, nil, nil, "", exitTmuxPaneMoved, "pane_moved"
			}
			if r.checkFailed {
				return nil, nil, nil, "", exitCheckFailed, "check_failed"
			}
		}
		cur2, ok2 := r.statCallLogCursor()
		if !ok2 || cur2 == nil {
			return nil, nil, nil, "", 11, "log_unreadable"
		}
		if sameLogCursorSnapshot(cur, cur2) {
			return tail, cur, raw, joined, 0, ""
		}
	}
	return nil, nil, nil, "", 10, "screen_changed"
}

func (r *gatedRun) verifyCallState(needJoined bool) (convo.DialogReadiness, *proto.PaneSendLogCursor, int, string) {
	if r.pg.callBad || r.pg.callID == "" || r.pg.callSID == "" {
		return convo.DialogReadiness{}, nil, 4, "bad_gate"
	}
	if r.kind != r.pg.callAgent {
		return convo.DialogReadiness{}, nil, 3, "agent_changed"
	}
	if strings.TrimSpace(r.p.SID) == "" || r.p.SID == zeroSessionID || !strings.EqualFold(strings.TrimSpace(r.p.SID), r.pg.callSID) {
		return convo.DialogReadiness{}, nil, 3, "agent_changed"
	}

	readBytes := int64(semLogTailBytes)
	for pass := 0; pass < 2; pass++ {
		tail, cur, raw, joined, ec, reason := r.readAtomicCallLogAndScreen(readBytes, needJoined)
		if ec != 0 {
			return convo.DialogReadiness{}, nil, ec, reason
		}
		r.recordScreenEvidence(raw)
		rawStr := string(raw)
		fullFromStart := cur.Offset <= int64(len(tail))

		switch r.pg.callAgent {
		case "claude":
			chk, rd, turnComplete := convo.VerifyClaudeCallPendingV2WithMeta(tail, r.pg.callID, rawStr, joined, fullFromStart)
			if !turnComplete && pass == 0 && cur.Offset > int64(len(tail)) && readBytes < callGateExpandedLogTailBytes {
				readBytes = callGateExpandedLogTailBytes
				continue
			}
			r.recordLogExpected(chk)
			if rd.Semantic != nil {
				r.recordPromptSem(rd.Semantic)
			}
			if chk.Status == convo.InstanceAnswered {
				return rd, nil, 10, "already_answered"
			}
			if !rd.Ready {
				return rd, nil, 21, "screen_not_ready"
			}
			switch chk.Status {
			case convo.InstanceOK:
				cur.ToolName = chk.ToolName
				return rd, cur, 0, ""
			case convo.InstanceSuperseded:
				return rd, nil, 10, "instance_changed"
			case convo.InstanceAmbiguous:
				return rd, nil, 11, "ambiguous_call_id"
			default:
				return rd, nil, 11, "instance_not_found"
			}

		case "codex":
			cxChk, rd, turnComplete := convo.VerifyCodexCallPendingV2WithMeta(tail, r.pg.callID, rawStr, fullFromStart)
			if !turnComplete && pass == 0 && cur.Offset > int64(len(tail)) && readBytes < callGateExpandedLogTailBytes {
				readBytes = callGateExpandedLogTailBytes
				continue
			}
			if cxChk.CallID != "" || cxChk.Name != "" {
				r.lastLogExpected = &proto.PaneSendLogExpected{
					InstanceID: cxChk.CallID,
					Tool:       cxChk.Name,
				}
			}
			if cxChk.Status == convo.InstanceAnswered {
				return rd, nil, 10, "already_answered"
			}
			if !rd.Ready {
				return rd, nil, 21, "screen_not_ready"
			}
			switch cxChk.Status {
			case convo.InstanceOK:
				cur.ToolName = cxChk.Name
				if cellID, _ := convo.FindActiveCodexCellID(tail, r.pg.callID); cellID != "" {
					cur.InitialCell = cellID
					seed := tail
					if len(seed) > callGateCodexPrefixSeedCap {
						seed = seed[len(seed)-callGateCodexPrefixSeedCap:]
					}
					cur.PrefixSeed = append([]byte(nil), seed...)
				}
				return rd, cur, 0, ""
			case convo.InstanceSuperseded:
				return rd, nil, 10, "instance_changed"
			case convo.InstanceAmbiguous:
				return rd, nil, 11, "ambiguous_call_id"
			default:
				return rd, nil, 11, "instance_not_found"
			}
		default:
			return convo.DialogReadiness{}, nil, 4, "bad_gate"
		}
	}
	return convo.DialogReadiness{}, nil, 11, "ambiguous_call_id"
}

func (r *gatedRun) checkCallInitialGate() int {
	r.refusalStage = "pre_submit"
	if r.pg.callBad {
		r.refusalReason = "bad_gate"
		return 4
	}
	rd, cur, exitCode, reason := r.verifyCallState(true)
	if exitCode != 0 {
		r.refusalReason = reason
		return exitCode
	}
	if !r.verifyCallStep(rd) {
		r.refusalReason = "menu_changed"
		return 20
	}
	if !r.ls.isKeys && !r.ls.noenter {
		if convo.ClassifyDialogKind(r.pg.callAgent, rd) != convo.V2DialogQuestion {
			r.refusalReason = "menu_unreadable"
			return 21
		}
		if r.pg.callAgent == "claude" && (rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic)) {
			r.refusalReason = "menu_changed"
			return 20
		}
		if r.pg.callAgent == "codex" && r.pg.menuWant != "" {
			if verr := convo.VerifyDialogEnterTarget("codex", rd, r.pg.menuWant); verr != nil {
				r.refusalReason = "menu_changed"
				return 20
			}
		}
	}
	r.callReady = rd
	r.callLogCursor = cur
	if rd.Semantic != nil {
		r.curSem = rd.Semantic
	}
	return 0
}

// runCallKeys executes a call:-gated key sequence across tmux or herdr:
//   - Before every key: verifies tmux ownership (when tmux), foreground process
//     & session identity, atomic Log1->Screen->Log2 verbatim pending call_id,
//     strict CheckDialogReady, and question step binding.
//   - Snapshots LogCursor under the host pane lock before pressing the first
//     key, guards against mid-sequence log rotation/truncation, and advances
//     LogCursor right before the final submitting Enter.
//   - Before Enter, Space toggle, or digit keys: verifies target option / focus
//     matches r.pg.menuWant (with bounded repaint polling when arrow navigation
//     moved focus within the same request).
//   - Fails closed with 0 keys sent on pre-key refusal, or exitPartialSent (23)
//     if >=1 key was already written.
func (r *gatedRun) runCallKeys(sendOneKey func(ctx context.Context, k string) error) proto.PaneSendResult {
	if convo.KeysHaveOwnDraftClear(r.p.Keys) && !convo.IsValidOwnDraftClearKeys(r.p.Keys) {
		return r.refusalResult(21, "pre_submit", 0, 0, "bad_request", r.curSem)
	}
	if convo.KeysHaveDigit(r.p.Keys) && !convo.IsMenuDigitKeys(r.p.Keys) {
		return r.refusalResult(21, "pre_submit", 0, 0, "bad_request", r.curSem)
	}

	keysSent := 0
	moved := false
	enterSent := false

	fail := func(code int, stage string, keyNum int, reason string) proto.PaneSendResult {
		if reason == "" {
			reason = exitCodeToRefusalReason(code)
		}
		if keysSent > 0 {
			return r.refusalResult(exitPartialSent, stage, keyNum, keysSent, reason, r.curSem)
		}
		return r.refusalResult(code, stage, keyNum, 0, reason, r.curSem)
	}

	for idx, k := range r.p.Keys {
		keyNum := idx + 1
		if k == "pause" {
			if !r.sleep(gatedKeyPause) {
				return fail(6, "before_key", keyNum, "canceled")
			}
			continue
		}

		isEnter := k == "Enter" || k == "enter"
		isSpace := k == "Space" || k == "space" || k == " "
		stage := "before_key"
		if isEnter {
			stage = "before_enter"
		}

		if r.p.Mode == "tmux" {
			if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
				return r.frontRefusalResult(fc, stage, keyNum, keysSent, r.curSem)
			}
		}
		if fc := r.checkFront(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, stage, keyNum, keysSent, r.curSem)
		}

		if isEnter || isSpace {
			attempts := 1
			if moved {
				attempts = callGateMovedRepaintChecks
			}
			var lastCode int
			var lastReason string
			var verifiedCur *proto.PaneSendLogCursor
			matched := false
			for try := 0; try < attempts; try++ {
				if try > 0 {
					if !r.sleep(callGateMovedRepaintStep) {
						return fail(6, stage, keyNum, "canceled")
					}
					if fc := r.checkFront(); fc.outcome != frontSame {
						return r.frontRefusalResult(fc, stage, keyNum, keysSent, r.curSem)
					}
				}
				rd, cur, ec, reason := r.verifyCallState(false)
				if ec != 0 {
					lastCode, lastReason = ec, reason
					if ec == exitTmuxPaneMoved || ec == exitCheckFailed || ec == 3 || reason == "already_answered" || reason == "instance_changed" || reason == "ambiguous_call_id" {
						return fail(ec, stage, keyNum, reason)
					}
					continue
				}
				if rd.Semantic != nil {
					r.curSem = rd.Semantic
				}
				if !r.verifyCallStep(rd) {
					return fail(20, stage, keyNum, "menu_changed")
				}
				var verr error
				if isEnter {
					verr = convo.VerifyDialogEnterTarget(r.pg.callAgent, rd, r.pg.menuWant)
				} else {
					verr = convo.VerifyDialogSpaceTarget(r.pg.callAgent, rd, r.pg.menuWant)
				}
				if verr != nil {
					if errors.Is(verr, convo.ErrMenuChanged) {
						lastCode, lastReason = 20, "menu_changed"
					} else {
						lastCode, lastReason = 21, "menu_unreadable"
					}
					continue
				}
				verifiedCur = cur
				matched = true
				break
			}
			if !matched {
				if lastCode == 0 {
					lastCode, lastReason = 20, "menu_changed"
				}
				return fail(lastCode, stage, keyNum, lastReason)
			}
			if !r.checkAndAdvanceCallCursor(verifiedCur, keysSent, isEnter) {
				return fail(exitPartialSent, stage, keyNum, "log_rotated")
			}
			if r.p.Mode == "tmux" {
				if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
					return r.frontRefusalResult(fc, stage, keyNum, keysSent, r.curSem)
				}
			}
			if err := sendOneKey(r.ctx, k); err != nil {
				return fail(6, stage, keyNum, "type_failed")
			}
			keysSent++
			if isEnter {
				enterSent = true
			}
			moved = true
			continue
		}

		// Non-Enter, non-Space key: verify call pending + CheckDialogReady + step right before sending.
		rd, cur, ec, reason := r.verifyCallState(false)
		if ec != 0 {
			return fail(ec, stage, keyNum, reason)
		}
		if rd.Semantic != nil {
			r.curSem = rd.Semantic
		}
		if !r.verifyCallStep(rd) {
			return fail(20, stage, keyNum, "menu_changed")
		}
		isDigit := convo.IsMenuDigitKeys(r.p.Keys)
		if isDigit {
			if verr := convo.VerifyDialogDigitTarget(r.pg.callAgent, rd, r.p.Keys, r.pg.menuWant); verr != nil {
				if errors.Is(verr, convo.ErrMenuChanged) {
					return fail(20, stage, keyNum, "menu_changed")
				}
				return fail(21, stage, keyNum, "menu_unreadable")
			}
		} else if convo.KeysHaveOwnDraftClear(r.p.Keys) {
			if rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic) {
				return fail(20, stage, keyNum, "state_changed")
			}
		}
		if !r.checkAndAdvanceCallCursor(cur, keysSent, isDigit) {
			return fail(exitPartialSent, stage, keyNum, "log_rotated")
		}
		if r.p.Mode == "tmux" {
			if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
				return r.frontRefusalResult(fc, stage, keyNum, keysSent, r.curSem)
			}
		}
		if err := sendOneKey(r.ctx, k); err != nil {
			return fail(6, stage, keyNum, "type_failed")
		}
		keysSent++
		moved = true
	}

	out, rc := r.readFinalScreen()
	stage := ""
	if enterSent {
		rc, stage = afterEnterRead(rc)
	}
	return proto.PaneSendResult{
		Exit:          rc,
		Stage:         stage,
		Out:           out,
		KeysSent:      keysSent,
		ParserVersion: convo.PromptSemanticVersion,
		LogCursor:     r.callLogCursor,
	}
}
