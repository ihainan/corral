//go:build linux

package agent

import (
	"context"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	callGateCodexPrefixSeedCap = 64 << 10
	callGateMovedRepaintChecks = 6
	callGateMovedRepaintStep   = 50 * time.Millisecond
)

// parseCallGate parses "call:<agent>:<hexAgentSession>:<hexCallID>[:<hexTarget>]".
// <agent> must be "claude" or "codex"; <hexAgentSession> and <hexCallID> must
// decode to non-empty strings (preserving <callID> verbatim without trimming).
func parseCallGate(raw string, g *parsedGate) {
	parts := strings.Split(strings.TrimPrefix(raw, "call:"), ":")
	if len(parts) != 3 && len(parts) != 4 {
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
	if len(parts) == 4 {
		b, err := hex.DecodeString(parts[3])
		if err != nil || len(b) == 0 {
			g.menuWantBad = true
		} else {
			g.menuWant = string(b)
		}
	}
}

func (r *gatedRun) readCallLogTailWithCursor() ([]byte, *proto.PaneSendLogCursor, bool) {
	logPath := strings.TrimSpace(r.p.LogPath)
	if logPath == "" {
		return nil, nil, false
	}
	var wantCap string
	switch r.pg.callAgent {
	case "claude":
		wantCap = proto.ReadAgentLogsClaude
		if !strings.EqualFold(filepath.Base(logPath), r.pg.callSID+".jsonl") {
			return nil, nil, false
		}
	case "codex":
		wantCap = proto.ReadAgentLogsCodex
		if gotSID := codexLogSID(logPath); gotSID == "" || !strings.EqualFold(gotSID, r.pg.callSID) {
			return nil, nil, false
		}
	default:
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
		tail, cur, err := readTailWithCursorFromFile(f, semLogTailBytes)
		if err != nil {
			return nil, nil, false
		}
		return tail, cur, true
	}
	if r.ps.locator != nil && r.ps.locator.rd != nil {
		tail, cur, err := r.ps.locator.rd.readTailWithCursor(wantCap, logPath, semLogTailBytes)
		if err != nil {
			return nil, nil, false
		}
		return tail, cur, true
	}
	return nil, nil, false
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
	tail, cur, ok := r.readCallLogTailWithCursor()
	if !ok || cur == nil {
		return convo.DialogReadiness{}, nil, 11, "log_unreadable"
	}
	raw, screenOK := r.readPlainScreen(false)
	if !screenOK {
		if r.paneMoved {
			return convo.DialogReadiness{}, nil, exitTmuxPaneMoved, "pane_moved"
		}
		if r.checkFailed {
			return convo.DialogReadiness{}, nil, exitCheckFailed, "check_failed"
		}
		return convo.DialogReadiness{}, nil, 10, "no_screen"
	}
	r.recordScreenEvidence(raw)
	rawStr := string(raw)

	switch r.pg.callAgent {
	case "claude":
		joined := ""
		if needJoined {
			joined = r.readJoinedPlainScreen(raw)
		}
		chk, rd := convo.VerifyClaudeCallPendingV2(tail, r.pg.callID, rawStr, joined)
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
		cxChk, rd := convo.VerifyCodexCallPendingV2(tail, r.pg.callID, rawStr)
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
	if !r.ls.isKeys && !r.ls.noenter {
		if convo.ClassifyDialogKind(r.pg.callAgent, rd) != convo.V2DialogQuestion {
			r.refusalReason = "menu_unreadable"
			return 21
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
//     & session identity, verbatim pending call_id in the log, and strict
//     CheckDialogReady on the live screen.
//   - Snapshots LogCursor under the host pane lock right before pressing the
//     first key (returning it in PaneSendResult.LogCursor).
//   - Before Enter or digit keys: verifies target option / focus matches
//     r.pg.menuWant (with bounded repaint polling when arrow navigation moved
//     focus within the same request).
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

		if isEnter {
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
				if verr := convo.VerifyDialogEnterTarget(r.pg.callAgent, rd, r.pg.menuWant); verr != nil {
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
			if keysSent == 0 && verifiedCur != nil {
				r.callLogCursor = verifiedCur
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
			enterSent = true
			moved = true
			continue
		}

		// Non-Enter key: verify call pending + CheckDialogReady right before sending.
		rd, cur, ec, reason := r.verifyCallState(false)
		if ec != 0 {
			return fail(ec, stage, keyNum, reason)
		}
		if rd.Semantic != nil {
			r.curSem = rd.Semantic
		}
		if convo.IsMenuDigitKeys(r.p.Keys) {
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
		if keysSent == 0 && cur != nil {
			r.callLogCursor = cur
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
