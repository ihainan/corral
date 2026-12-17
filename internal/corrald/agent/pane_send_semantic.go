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

	// Maximum bytes tailed from the Claude Code JSONL log for host-side
	// pending tool_use instance verification.
	semLogTailBytes = 512 << 10

	// Pause before the single allowed 0-key automatic retry when the initial
	// screen read fails or mismatches transiently.
	defaultSemRetryPause = 150 * time.Millisecond
)

// semRetryPause is overridable in tests.
var semRetryPause = defaultSemRetryPause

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

// extractPromptEvidence parses rawScreen with the shared semantic parser and
// returns prompt-only region text + summary JSON (never the full screen).
func extractPromptEvidence(raw []byte) (region, summary string) {
	if len(raw) == 0 {
		return "", ""
	}
	sem, ok := convo.ParseClaudePromptSemantic(string(raw))
	if !ok {
		return "", ""
	}
	return clipPromptRegion(sem.RegionText), sem.SummaryJSON()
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
		Retried:       r.semRetried,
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

func (r *gatedRun) readSemLogTail() ([]byte, bool) {
	logPath := strings.TrimSpace(r.p.LogPath)
	if logPath == "" {
		return nil, false
	}
	// Safety check: log filename must match the bound Claude session ID when SID is set.
	if r.p.SID != "" && filepath.Base(logPath) != r.p.SID+".jsonl" {
		return nil, false
	}
	if r.ps.val != nil {
		f, capCat, ok := r.ps.val.OpenChecked(logPath)
		if !ok || capCat != proto.ReadAgentLogsClaude {
			if f != nil {
				_ = f.Close()
			}
			return nil, false
		}
		defer f.Close()
		tail, err := readTailFromFile(f, semLogTailBytes)
		if err != nil {
			return nil, false
		}
		return tail, true
	}
	if r.ps.locator != nil && r.ps.locator.rd != nil {
		tail, err := r.ps.locator.rd.readTail(proto.ReadAgentLogsClaude, logPath, semLogTailBytes)
		if err != nil {
			return nil, false
		}
		return tail, true
	}
	return nil, false
}

func (r *gatedRun) verifyReleasedSubagentInstance(reqID string, sem *convo.PromptSemantic) (convo.ClaudeInstanceCheck, int, string) {
	status := convo.InstanceNotFound
	if r.ps != nil && r.ps.perms != nil {
		status = r.ps.perms.VerifyReleasedSubagent(reqID, r.p.SID, sem)
	}
	chk := convo.ClaudeInstanceCheck{
		Status: status,
		WantID: r.pg.semInstanceID,
	}
	switch status {
	case convo.InstanceOK:
		chk.CurrentID = r.pg.semInstanceID
		return chk, 0, ""
	case convo.InstanceSuperseded:
		return chk, 10, "instance_changed"
	case convo.InstanceAmbiguous:
		return chk, 11, "multiple_candidates"
	default:
		return chk, 11, "instance_not_found"
	}
}

func (r *gatedRun) verifySemInstance() (convo.ClaudeInstanceCheck, int, string) {
	return r.verifySemInstanceFor(r.curSem)
}

func (r *gatedRun) verifySemInstanceFor(sem *convo.PromptSemantic) (convo.ClaudeInstanceCheck, int, string) {
	if reqID, isSub := convo.ParseReleasedSubagentInstanceID(r.pg.semInstanceID); isSub {
		return r.verifyReleasedSubagentInstance(reqID, sem)
	}
	tail, ok := r.readSemLogTail()
	if !ok {
		return convo.ClaudeInstanceCheck{Status: convo.InstanceLogUnreadable, WantID: r.pg.semInstanceID}, 11, "log_unreadable"
	}
	kind := convo.PromptKind(r.p.PromptKind)
	tool := r.p.PromptTool
	if kind == "" && sem != nil {
		kind = sem.Kind
		if tool == "" {
			tool = sem.ToolName
		}
	}
	var chk convo.ClaudeInstanceCheck
	if r.p.VerbatimCallID {
		chk = convo.VerifyClaudeToolUsePendingVerbatim(tail, r.pg.semInstanceID, kind, tool)
	} else {
		chk = convo.VerifyClaudeToolUsePending(tail, r.pg.semInstanceID, kind, tool)
	}
	r.recordLogExpected(chk)
	switch chk.Status {
	case convo.InstanceOK:
		if sem != nil && !convo.ClaudeToolInputMatchesPromptVersion(chk.ToolName, chk.ToolInput, chk.CWD, chk.Version, sem) {
			return chk, 10, "prompt_content_mismatch"
		}
		return chk, 0, ""
	case convo.InstanceAnswered:
		return chk, 10, "already_answered"
	case convo.InstanceSuperseded:
		return chk, 10, "instance_changed"
	case convo.InstanceAmbiguous:
		return chk, 11, "multiple_candidates"
	default:
		return chk, 11, "instance_not_found"
	}
}

func (r *gatedRun) checkSemInitialGate() int {
	r.refusalStage = "pre_submit"
	if r.st != "waiting" {
		r.refusalReason = "not_waiting"
		return 9
	}
	switch r.wf {
	case "permission prompt", "input needed", "sandbox request", "worker request", "plan":
	default:
		r.refusalReason = "not_waiting"
		return 9
	}
	if r.pg.semBad {
		r.refusalReason = "bad_gate"
		return 4
	}

	// 1. Instance check (fail immediately if answered/superseded/ambiguous/unreadable).
	chk, exitCode, reason := r.verifySemInstance()
	if exitCode != 0 {
		r.refusalReason = reason
		return exitCode
	}

	// 2. Semantic screen check with at most ONE 0-key retry if the first frame
	// fails to parse or transiently mismatches while instance + semantics
	// settle on the live screen.
	checkScreen := func(instChk convo.ClaudeInstanceCheck) (*convo.PromptSemantic, int, string) {
		raw, ok := r.readPlainScreen(false)
		if !ok {
			if r.paneMoved {
				return nil, exitTmuxPaneMoved, "pane_moved"
			}
			if r.checkFailed {
				return nil, exitCheckFailed, "check_failed"
			}
			return nil, 10, "no_screen"
		}
		r.recordScreenEvidence(raw)
		sem, parsed := convo.ParseClaudePromptSemanticWithJoined(string(raw), r.readJoinedPlainScreen(raw))
		if !parsed {
			return nil, 21, "menu_unreadable"
		}
		r.recordPromptSem(sem)
		if sem.ContentHash != r.pg.semContent {
			return sem, 10, "prompt_changed"
		}
		if sem.StateHash != r.pg.semState {
			return sem, 10, "state_changed"
		}
		if reqID, isSub := convo.ParseReleasedSubagentInstanceID(r.pg.semInstanceID); isSub {
			if _, instExit, instReason := r.verifyReleasedSubagentInstance(reqID, sem); instExit != 0 {
				return sem, instExit, instReason
			}
		} else if !convo.ClaudeToolInputMatchesPromptVersion(instChk.ToolName, instChk.ToolInput, instChk.CWD, instChk.Version, sem) {
			return sem, 10, "prompt_content_mismatch"
		}
		return sem, 0, ""
	}

	sem, exitCode, reason := checkScreen(chk)
	if exitCode == 0 {
		r.curSem = sem
		return 0
	}
	if exitCode == exitTmuxPaneMoved || exitCode == exitCheckFailed || exitCode == 11 || reason == "prompt_content_mismatch" {
		r.refusalReason = reason
		return exitCode
	}

	// Zero keys have been sent: allow exactly ONE retry after a brief pause
	// only if the prompt instance is still pending and the fresh screen matches
	// BOTH expected content and state.
	r.semRetried = true
	if !r.sleep(semRetryPause) {
		r.refusalReason = reason
		return exitCode
	}
	if fc := r.checkFront(); fc.outcome != frontSame {
		if fc.paneMoved {
			r.refusalReason = "pane_moved"
			return exitTmuxPaneMoved
		}
		if fc.outcome == frontUnknown {
			r.refusalReason = "check_failed"
			return exitCheckFailed
		}
		r.refusalReason = "agent_changed"
		return 3
	}
	r.waiting()
	if r.paneMoved {
		r.refusalReason = "pane_moved"
		return exitTmuxPaneMoved
	}
	if r.checkFailed {
		r.refusalReason = "check_failed"
		return exitCheckFailed
	}
	if r.st != "waiting" {
		r.refusalReason = "not_waiting"
		return 9
	}
	chk2, instExit, instReason := r.verifySemInstance()
	if instExit != 0 {
		r.refusalReason = instReason
		return instExit
	}
	sem2, exitCode2, reason2 := checkScreen(chk2)
	if exitCode2 == 0 {
		r.curSem = sem2
		return 0
	}
	r.refusalReason = reason2
	return exitCode2
}

// runSemKeys executes a sem:-gated key sequence in closed loop:
//   - Before every key: verify tmux ownership (if tmux), foreground process, and
//     pending tool_use instance.
//   - For navigation/tab/checkbox keys: send one key via convo.StepSemanticKey
//     and verify the screen transitioned to the expected semantic state while
//     the instance stayed pending.
//   - For Enter: verify instance + full semantic content/state + target label
//     via convo.PressMenuEnterSemantic before pressing Enter.
//   - Any refusal after >=1 key was sent returns Exit=exitPartialSent (23) with
//     exact KeysSent, Stage, KeyIndex, Reason, and PromptRegion — never retries.
func (r *gatedRun) runSemKeys(sendOneKey func(ctx context.Context, k string) error) proto.PaneSendResult {
	keysSent := 0
	defer func() {
		if keysSent > 0 {
			if reqID, isSub := convo.ParseReleasedSubagentInstanceID(r.pg.semInstanceID); isSub && r.ps != nil && r.ps.perms != nil {
				r.ps.perms.ConsumeReleasedSubagent(reqID)
			}
		}
	}()
	curSem := r.curSem
	if curSem == nil {
		return r.refusalResult(21, "pre_submit", 0, 0, "menu_unreadable", nil)
	}
	if convo.KeysHaveOwnDraftClear(r.p.Keys) && !convo.IsValidOwnDraftClearKeys(r.p.Keys) {
		return r.refusalResult(21, "pre_submit", 0, 0, "bad_request", curSem)
	}

	errToExitReason := func(err error, sent int) (int, string) {
		reason := "screen_changed"
		exitCode := 10
		switch {
		case errors.Is(err, errMenuPaneMoved):
			exitCode, reason = exitTmuxPaneMoved, "pane_moved"
		case errors.Is(err, errMenuCheckFailed):
			exitCode, reason = exitCheckFailed, "check_failed"
		case errors.Is(err, errMenuNotInFront):
			exitCode, reason = 3, "agent_changed"
		case errors.Is(err, convo.ErrInstanceChanged):
			exitCode, reason = 10, "instance_changed"
			if r.lastInstReason != "" {
				reason = r.lastInstReason
			}
		case errors.Is(err, convo.ErrInstanceUnverified):
			exitCode, reason = 11, "cannot_verify"
			if r.lastInstReason != "" {
				reason = r.lastInstReason
			}
		case errors.Is(err, convo.ErrPromptChanged):
			exitCode, reason = 10, "prompt_changed"
		case errors.Is(err, convo.ErrPromptStateChanged):
			exitCode, reason = 10, "state_changed"
		case errors.Is(err, convo.ErrMenuChanged):
			exitCode, reason = 20, "menu_changed"
		case errors.Is(err, convo.ErrMenuUnreadable):
			exitCode, reason = 21, "menu_unreadable"
		case errors.Is(err, convo.ErrStepNotApplied):
			exitCode, reason = 20, "step_not_applied"
		default:
			exitCode, reason = 6, "type_failed"
		}
		if sent > 0 {
			return exitPartialSent, reason
		}
		return exitCode, reason
	}

	verifyInstFn := func(_ context.Context) error {
		chk, exitCode, reason := r.verifySemInstance()
		if exitCode == 0 {
			r.lastInstReason = ""
			return nil
		}
		r.lastInstReason = reason
		if chk.Status == convo.InstanceAnswered || chk.Status == convo.InstanceSuperseded {
			return convo.ErrInstanceChanged
		}
		return convo.ErrInstanceUnverified
	}

	readScreenFn := func(_ context.Context) (string, error) {
		if fc := r.checkFront(); fc.outcome != frontSame {
			if fc.paneMoved {
				return "", errMenuPaneMoved
			}
			if fc.outcome == frontUnknown {
				return "", errMenuCheckFailed
			}
			return "", errMenuNotInFront
		}
		raw, ok := r.readPlainScreen(false)
		if !ok {
			if r.paneMoved {
				return "", errMenuPaneMoved
			}
			if r.checkFailed {
				return "", errMenuCheckFailed
			}
			return "", convo.ErrMenuUnreadable
		}
		r.recordScreenEvidence(raw)
		return string(raw), nil
	}

	for idx, k := range r.p.Keys {
		keyNum := idx + 1
		if k == "pause" {
			if !r.sleep(gatedKeyPause) {
				ec := 6
				if keysSent > 0 {
					ec = exitPartialSent
				}
				return r.refusalResult(ec, "before_key", keyNum, keysSent, "canceled", curSem)
			}
			continue
		}

		isEnter := k == "Enter" || k == "enter"
		preStage := "before_key"
		if isEnter {
			preStage = "before_enter"
		}

		if r.p.Mode == "tmux" {
			if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
				ec, reason := exitTmuxPaneMoved, "pane_moved"
				if fc.outcome == frontUnknown {
					ec, reason = exitCheckFailed, "check_failed"
				}
				if keysSent > 0 {
					ec = exitPartialSent
				}
				return r.refusalResult(ec, preStage, keyNum, keysSent, reason, curSem)
			}
		}
		if fc := r.checkFront(); fc.outcome != frontSame {
			ec := 3
			reason := "agent_changed"
			if fc.paneMoved {
				ec, reason = exitTmuxPaneMoved, "pane_moved"
			} else if fc.outcome == frontUnknown {
				ec, reason = exitCheckFailed, "check_failed"
			}
			if keysSent > 0 {
				ec = exitPartialSent
			}
			return r.refusalResult(ec, preStage, keyNum, keysSent, reason, curSem)
		}

		if isEnter {
			sentThis := false
			liveSem, err := convo.PressMenuEnterSemantic(
				r.ctx,
				curSem.ContentHash,
				curSem.StateHash,
				r.pg.menuWant,
				keysSent > 0,
				verifyInstFn,
				readScreenFn,
				func(ctx context.Context) error {
					if r.p.Mode == "tmux" {
						if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
							if fc.paneMoved {
								return errMenuPaneMoved
							}
							return errMenuCheckFailed
						}
					}
					if err := sendOneKey(ctx, k); err != nil {
						return err
					}
					sentThis = true
					keysSent++
					return nil
				},
			)
			if liveSem != nil {
				r.recordPromptSem(liveSem)
				curSem = liveSem
				r.curSem = liveSem
			}
			if err != nil {
				stage := "before_enter"
				if sentThis {
					stage = "after_key"
				}
				ec, reason := errToExitReason(err, keysSent)
				return r.refusalResult(ec, stage, keyNum, keysSent, reason, curSem)
			}
			continue
		}

		// Non-Enter key: verify instance before sending, then step in closed loop.
		if err := verifyInstFn(r.ctx); err != nil {
			ec, reason := errToExitReason(err, keysSent)
			return r.refusalResult(ec, "before_key", keyNum, keysSent, reason, curSem)
		}

		sentThis := false
		nextSem, err := convo.StepSemanticKey(
			r.ctx,
			curSem,
			k,
			verifyInstFn,
			readScreenFn,
			func(ctx context.Context) error {
				if r.p.Mode == "tmux" {
					if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
						if fc.paneMoved {
							return errMenuPaneMoved
						}
						return errMenuCheckFailed
					}
				}
				if err := sendOneKey(ctx, k); err != nil {
					return err
				}
				sentThis = true
				keysSent++
				return nil
			},
		)
		if nextSem != nil {
			r.recordPromptSem(nextSem)
			if r.curSem == nil || nextSem.ContentHash != r.curSem.ContentHash {
				r.curSem = nextSem
			}
			curSem = nextSem
			r.curSem = nextSem
		}
		if err != nil {
			stage := "before_key"
			if sentThis {
				stage = "after_key"
			}
			ec, reason := errToExitReason(err, keysSent)
			return r.refusalResult(ec, stage, keyNum, keysSent, reason, curSem)
		}
	}

	out, rc := r.readFinalScreen()
	stage := ""
	if (rc == 8 || rc == exitTmuxPaneMoved) && keysSent > 0 {
		for _, k := range r.p.Keys {
			if strings.EqualFold(k, "enter") {
				rc, stage = afterEnterRead(rc)
				break
			}
		}
	}
	return proto.PaneSendResult{
		Exit:          rc,
		Stage:         stage,
		Out:           out,
		KeysSent:      keysSent,
		ParserVersion: convo.PromptSemanticVersion,
		Retried:       r.semRetried,
	}
}

// parseSemGate parses "sem:<contentHash64>:<stateHash64>:<hexInstanceID>[:<hexTarget>]".
func parseSemGate(raw string, g *parsedGate) {
	parts := strings.Split(strings.TrimPrefix(raw, "sem:"), ":")
	if len(parts) != 3 && len(parts) != 4 {
		g.semBad = true
		return
	}
	if len(parts[0]) != 64 || !isLowerHex(parts[0]) || len(parts[1]) != 64 || !isLowerHex(parts[1]) {
		g.semBad = true
		return
	}
	instBytes, err := hex.DecodeString(parts[2])
	if err != nil || len(instBytes) == 0 {
		g.semBad = true
		return
	}
	g.sem = true
	g.semContent = parts[0]
	g.semState = parts[1]
	g.semInstanceID = string(instBytes)
	g.gate = "sem:" + parts[0] + ":" + parts[1] + ":" + parts[2]
	if len(parts) == 4 {
		b, err := hex.DecodeString(parts[3])
		if err != nil || len(b) == 0 {
			g.menuWantBad = true
		} else {
			g.menuWant = string(b)
		}
	}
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
