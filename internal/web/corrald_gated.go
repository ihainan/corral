package web

import (
	"context"
	"errors"
	"fmt"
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

// gatedStageError preserves corrald's PaneSendResult.Stage (for example
// "after_enter" on exit 27) alongside the *sshx.ExitError so gateway handlers
// never drop post-Enter uncertainty even when they do not pass RefusalOut.
type gatedStageError struct {
	err   *sshx.ExitError
	stage string
}

func (e *gatedStageError) Error() string { return e.err.Error() }
func (e *gatedStageError) Unwrap() error { return e.err }

func gatedErrorStage(err error, meta *gatedRefusalMeta) string {
	if meta != nil && meta.Stage != "" {
		return meta.Stage
	}
	var se *gatedStageError
	if errors.As(err, &se) {
		return se.stage
	}
	return ""
}

func writeTypedCheckFailed(w http.ResponseWriter, stage, preSubmitMsg string) {
	if stage == "after_enter" {
		writeErrorExtra(w, http.StatusConflict, "typed_check_failed", "the message may have been submitted before the agent check failed; check the terminal before sending again", map[string]any{"stage": "after_enter"})
		return
	}
	if stage != "" {
		writeErrorExtra(w, http.StatusConflict, "typed_check_failed", preSubmitMsg, map[string]any{"stage": stage})
		return
	}
	writeError(w, http.StatusConflict, "typed_check_failed", preSubmitMsg)
}

// gatedHandoffRetryBase is the initial backoff when corrald returns
// handoff_in_progress during a hot-update drain (overridable in tests).
var gatedHandoffRetryBase = 100 * time.Millisecond

// gatedInProgressPollInterval is the poll interval when corrald reports the
// same op_id is still executing within the current epoch.
var gatedInProgressPollInterval = 150 * time.Millisecond

// gatedReq describes a single gated pane send / keypress / card-answer
// operation previously executed directly via convoGated*Command over SSH.
type gatedReq struct {
	Gate                        string
	Mode                        string
	Session                     string
	TmuxSessionID               string // optional override; empty resolves from sess.CurrentTmuxSessionID()
	TmuxServerPID               string // optional override; empty resolves from sess.CurrentTmuxServerIdentity()
	TmuxSocket                  string // optional override; empty resolves from sess.CurrentTmuxServerIdentity()
	Pane                        string
	Socket                      string
	PID                         int64
	Start                       int64
	SID                         string
	LenSpec                     string   // optional explicit length spec (e.g. "12+", "12~", "12!", "12-", "12@"); empty derives from Keys/Text
	Keys                        []string // nil = text paste mode; non-nil (including empty slice) = keys/read mode
	Read                        int
	Text                        string
	MaxOut                      int
	Release                     func() // invoked once when host execution completes
	AwaitSlot                   time.Duration
	What                        string                                                                                      // perf label ("send", "reply", "card", "mode", "model", "effort", "sent_enter", "model_line", ...)
	Agent                       string                                                                                      // optional agent hint ("claude", "codex", "agy", "devin") for unified menu Enter/digit verification
	MenuWant                    string                                                                                      // canonical menu option target (label + scope) verified via convo.PressMenuEnterFor / PressMenuDigitFor
	InitialScreen               string                                                                                      // initial live screen captured before sending keys, used to verify the same prompt on re-read
	InstanceID                  string                                                                                      // optional bound Claude Code tool_use ID for atomic host-side SSH fallback verification
	LogPath                     string                                                                                      // optional Claude Code JSONL path for host-side sem: / SSH fallback tool_use instance verification
	PromptKind                  string                                                                                      // optional parsed PromptKind for sem: verification
	PromptTool                  string                                                                                      // optional parsed ToolName for sem: verification
	RefusalOut                  **gatedRefusalMeta                                                                          // optional out-parameter receiving structured corrald refusal evidence
	LogCursorOut                **proto.PaneSendLogCursor                                                                   // optional out-parameter receiving host-snapshotted pre-send log cursor from corrald
	ForceSSH                    bool                                                                                        // force SSH fallback path (e.g. when host corrald lacks clipped semantic support)
	VerifyFinalScreen           func(ctx context.Context, raw []byte) *sshFinalRefusal                                      // optional final-screen instance verifier before pressing Enter on SSH fallback
	VerifyFinalScreenWithReader func(ctx context.Context, readScreen func(context.Context) ([]byte, error)) ([]byte, error) // optional atomic Log1 -> Screen -> Log2 verifier that re-reads screen on retry
}

type sshFinalRefusal struct {
	Status int
	Reason string
	Screen []byte
}

func (e *sshFinalRefusal) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

func (s *Server) corraldSupportsSemanticGate(sess *term.Session) bool {
	return s.corraldSupportsSemanticGateFor(sess, false)
}

func (s *Server) corraldSupportsSemanticGateFor(sess *term.Session, clipped bool) bool {
	if s == nil || sess == nil || sess.HostID <= 0 {
		return false
	}
	cl, ok := s.CorraldClient(sess.OwnerID, sess.HostID, "pane.answer")
	if !ok || cl == nil || cl.Closed() {
		return false
	}
	hello := cl.LastHello()
	if hello == nil || !hello.HasFeature(proto.FeatureReplySemanticGate) {
		return false
	}
	if clipped && !hello.HasFeature(proto.FeatureReplySemanticGateClipped) {
		return false
	}
	if sess.CurrentPersistence() == "tmux" {
		if !hello.HasFeature(proto.FeatureTmuxPaneOwnership) {
			return false
		}
		bound := tmuxTargetOf(sess)
		customSock := (bound.SocketPath != "" && !isDefaultTmuxSocketPath(bound.SocketPath)) || sess.CurrentTmuxSocket() != ""
		if customSock && !hello.HasFeature(proto.FeatureTmuxCustomSocket) {
			return false
		}
	}
	return true
}

func (s *Server) corraldSupportsCallGate(sess *term.Session) bool {
	if s == nil || sess == nil || sess.HostID <= 0 {
		return false
	}
	cl, ok := s.CorraldClient(sess.OwnerID, sess.HostID, "pane.answer")
	if !ok || cl == nil || cl.Closed() {
		return false
	}
	hello := cl.LastHello()
	if hello == nil || !hello.HasFeature(proto.FeatureCallIDSendGate) || !hello.HasFeature(proto.FeatureCallIDStrictGate) {
		return false
	}
	if sess.CurrentPersistence() == "tmux" {
		if !hello.HasFeature(proto.FeatureTmuxPaneOwnership) {
			return false
		}
		bound := tmuxTargetOf(sess)
		customSock := (bound.SocketPath != "" && !isDefaultTmuxSocketPath(bound.SocketPath)) || sess.CurrentTmuxSocket() != ""
		if customSock && !hello.HasFeature(proto.FeatureTmuxCustomSocket) {
			return false
		}
	}
	return true
}

// corraldNeedsOwnDraftUpdate reports whether this session is backed by a
// connected corrald daemon that lacks FeatureReplyOwnDraft (so own-draft clear
// sequences must be refused rather than sent to an older daemon without
// cursor-on-own-row checks).
func (s *Server) corraldNeedsOwnDraftUpdate(sess *term.Session) bool {
	if s == nil || sess == nil || sess.HostID <= 0 {
		return false
	}
	cl, ok := s.CorraldClient(sess.OwnerID, sess.HostID, "pane.answer")
	if !ok || cl == nil || cl.Closed() {
		return false
	}
	hello := cl.LastHello()
	return hello == nil || !hello.HasFeature(proto.FeatureReplyOwnDraft)
}

// corraldSemanticNeedsOwnDraftUpdate reports whether this session is backed by
// a corrald daemon that supports semantic prompt verification
// (FeatureReplySemanticGate) but lacks FeatureReplyOwnDraft. On such daemons,
// an AskUserQuestion screen that already has a terminal draft fails host-side
// semantic log-vs-screen verification with prompt_content_mismatch even for
// ordinary option/multi-select actions, so the card disables answer controls
// and asks the user to answer in the terminal or update corrald.
func (s *Server) corraldSemanticNeedsOwnDraftUpdate(sess *term.Session) bool {
	return s.corraldSupportsSemanticGate(sess) && s.corraldNeedsOwnDraftUpdate(sess)
}

func gatedCapName(gate string) string {
	switch {
	case strings.HasPrefix(gate, "reply:"),
		strings.HasPrefix(gate, "replycd:"),
		strings.HasPrefix(gate, "sem:"),
		strings.HasPrefix(gate, "call:"),
		strings.HasPrefix(gate, "creply:"),
		strings.HasPrefix(gate, "preply:"),
		strings.HasPrefix(gate, "oreply:"),
		strings.HasPrefix(gate, "areplyv2:"),
		strings.HasPrefix(gate, "areply:"),
		strings.HasPrefix(gate, "dreply:"),
		strings.HasPrefix(gate, "card:"):
		return "pane.answer"
	default:
		return "pane.send"
	}
}

func writeCorraldUnknownResult(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, "corrald_unknown_result", "write operation result unknown; do not retry blindly")
}

var gatedSleep = func(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// runGated is the single unified gateway entrypoint for all convoGated pane
// operations (typing messages, pressing keys, answering prompts/cards, and
// gated screen checks).
//
// Routing & safety contract (spec §5, §6, §9 & consent-design):
//   - When corrald is available and the required capability ("pane.send" or
//     "pane.answer") is healthy & within consented scope, sends a `pane.send`
//     RPC with a fresh protocol `op_id`.
//   - If corrald returns `handoff_in_progress` (draining during hot update),
//     waits and retries with the SAME `op_id` within ctx's remaining deadline.
//   - If the request has ALREADY been sent to corrald and the connection drops,
//     times out, changes epoch, or returns op_unknown/op_expired, returns
//     gw.ErrUnknownResult (which callers map to HTTP 409 corrald_unknown_result)
//     and NEVER falls back to SSH.
//   - Only pre-send unavailability (no client, degraded cap, closed before
//     write, or method_not_found/not_supported) falls back to the original SSH
//     convoGated script.
func (s *Server) runGated(ctx context.Context, sess *term.Session, req gatedReq) ([]byte, error) {
	if isDisabledApprovalGate(req.Gate) {
		if req.RefusalOut != nil {
			*req.RefusalOut = &gatedRefusalMeta{
				Stage:    "pre_submit",
				KeyIndex: 1,
				Reason:   errCodeApprovalTerminalOnly,
				KeysSent: 0,
			}
		}
		if req.Release != nil {
			req.Release()
		}
		return nil, &sshx.ExitError{Status: exitApprovalTerminalOnly}
	}
	t0 := time.Now()
	lenSpec := req.LenSpec
	if lenSpec == "" {
		if req.Keys != nil {
			lenSpec = "keys"
		} else {
			lenSpec = strconv.Itoa(len(req.Text))
		}
	}
	maxOut := req.MaxOut
	if maxOut <= 0 {
		maxOut = sendOut
	}
	readLines := max(0, min(req.Read, 60))

	tmuxTarget := sanitizeTmuxTarget(tmuxTargetID{
		SessionID:  req.TmuxSessionID,
		ServerPID:  req.TmuxServerPID,
		SocketPath: req.TmuxSocket,
	})
	if req.Mode == "tmux" {
		if sess != nil {
			var bound tmuxTargetID
			if tmuxTarget.SessionID == "" {
				bound = s.ensureTmuxTarget(ctx, sess)
			} else {
				bound = tmuxTargetOf(sess)
			}
			if tmuxTarget.SessionID == "" {
				tmuxTarget.SessionID = bound.SessionID
			}
			if tmuxTarget.ServerPID == "" && (bound.SessionID == "" || bound.SessionID == tmuxTarget.SessionID) {
				tmuxTarget.ServerPID = bound.ServerPID
			}
			if tmuxTarget.SocketPath == "" && (bound.SessionID == "" || bound.SessionID == tmuxTarget.SessionID) {
				tmuxTarget.SocketPath = bound.SocketPath
			}
		}
		if tmuxTarget.SessionID == "" && tmuxSessionIDRE.MatchString(req.Session) {
			tmuxTarget.SessionID = req.Session
		}
	}

	var relOnce sync.Once
	release := func() {
		if req.Release != nil {
			relOnce.Do(req.Release)
		}
	}

	execGatedSSH := func(pctx context.Context, cmd, text string, rel func()) ([]byte, error) {
		res, err := sshx.Exec(pctx, sess.Client(), cmd, maxOut, sshx.ExecOptions{
			Stdin:       strings.NewReader(text),
			Release:     rel,
			Interactive: true,
			AwaitSlot:   req.AwaitSlot,
		})
		return res.Out, err
	}

	sshFallback := func() ([]byte, error) {
		hasVerifyFinal := req.VerifyFinalScreen != nil || req.VerifyFinalScreenWithReader != nil
		var hostInst claudeHostInstance
		if hasVerifyFinal && !strings.EqualFold(req.Agent, "opencode") && !strings.EqualFold(req.Agent, "agy") && (s.screenMatchV2On() || !strings.EqualFold(req.Agent, "codex")) {
			if _, isSub := convo.ParseReleasedSubagentInstanceID(req.InstanceID); !isSub {
				hostInst = claudeHostInstance{ID: req.InstanceID, LogPath: req.LogPath, V2: s.screenMatchV2On()}
				if !hostInst.valid() {
					// Cannot atomically verify the bound tool_use / call_id
					// instance on the host (e.g. missing log path or invalid ID):
					// fail closed instead of dropping instid to empty.
					failReason := "cannot_verify"
					if s.screenMatchV2On() {
						failReason = "missing_call_id"
					}
					if req.RefusalOut != nil {
						*req.RefusalOut = &gatedRefusalMeta{
							Stage:    "pre_submit",
							KeyIndex: 1,
							Reason:   failReason,
							KeysSent: 0,
						}
					}
					release()
					err := &sshx.ExitError{Status: 11}
					if req.What != "" {
						s.perfGatedVia(req.What, "ssh", t0, err, sess.HostID)
					}
					return nil, err
				}
			}
		}
		isEnterReply := lenSpec == "keys" && isReplyGate(req.Gate) && keysHasEnter(req.Keys)
		isDigitReply := lenSpec == "keys" && isReplyGate(req.Gate) && convo.IsMenuDigitKeys(req.Keys)
		if isEnterReply || isDigitReply {
			// Hold the pane lock until EVERY remote SSH channel started in
			// this multi-step reply (nav keys, live screen re-read, Enter/digit)
			// has actually closed or failed to start (matching single-step SSH
			// and herdr paths so a canceled request never releases the lock early).
			var steps sync.WaitGroup
			steps.Add(1)
			defer func() {
				steps.Done()
				go func() {
					steps.Wait()
					release()
				}()
			}()
			if strings.TrimSpace(req.MenuWant) == "" {
				enterErr := &sshx.ExitError{Status: 21}
				if req.What != "" {
					s.perfGatedVia(req.What, "ssh", t0, enterErr, sess.HostID)
				}
				return nil, enterErr
			}
			moved := false
			keysSent := 0
			var finalKeys []string
			if isEnterReply {
				enterKey := req.Keys[len(req.Keys)-1]
				navKeys := req.Keys[:len(req.Keys)-1]
				moved = len(navKeys) > 0
				finalKeys = []string{enterKey}
				if moved {
					navCmd := convoGatedWithTmuxAndInstance(stripReplyGateTarget(req.Gate), req.Mode, req.Session, req.Pane, req.Socket, req.PID, req.Start, req.SID, "keys", navKeys, 0, tmuxTarget, hostInst)
					steps.Add(1)
					navOut, navErr := execGatedSSH(ctx, navCmd, "", steps.Done)
					if navErr != nil {
						var hostExitErr *sshx.ExitError
						if errors.As(navErr, &hostExitErr) && (hostExitErr.Status == 25 || hostExitErr.Status == 26) {
							reason := "already_answered"
							if hostExitErr.Status == 26 {
								reason = "instance_changed"
							}
							if req.RefusalOut != nil {
								*req.RefusalOut = &gatedRefusalMeta{
									Stage:    "pre_submit",
									KeyIndex: 1,
									Reason:   reason,
									KeysSent: 0,
								}
							}
						}
						if req.What != "" {
							s.perfGatedVia(req.What, "ssh", t0, navErr, sess.HostID)
						}
						return navOut, navErr
					}
					for _, k := range navKeys {
						if k != "pause" {
							keysSent++
						}
					}
				}
			} else {
				finalKeys = req.Keys
			}
			var freshDigest string
			var freshScreen []byte
			var finalOut []byte
			agentKind := req.Agent
			if agentKind == "" {
				if strings.HasPrefix(req.Gate, "creply:") || strings.HasPrefix(req.Gate, "preply:") {
					agentKind = "codex"
				} else if strings.HasPrefix(req.Gate, "oreply:") {
					agentKind = "opencode"
				} else if strings.HasPrefix(req.Gate, "areplyv2:") {
					agentKind = "agy"
				}
			}
			readLiveScreen := func(pctx context.Context) (string, error) {
				readOne := func(rctx context.Context) ([]byte, error) {
					steps.Add(1)
					scrCmd := convoScreenCommandWithTmux(req.Mode, req.Pane, req.Socket, tmuxTarget)
					if agentKind == "opencode" {
						scrCmd = convoColorScreenCommandWithTmux(req.Mode, req.Pane, req.Socket, tmuxTarget)
					} else if agentKind == "agy" && req.Mode == "herdr" {
						scrCmd = agyScreenCommandWithTmux(req.Mode, req.Pane, req.Socket, tmuxTarget)
					}
					scrRes, serr := sshx.Exec(pctx, sess.Client(), scrCmd, 512<<10, sshx.ExecOptions{Release: steps.Done, Interactive: true, AwaitSlot: req.AwaitSlot})
					if serr != nil {
						if isPaneMovedExit(serr) {
							return nil, errPaneForbidden
						}
						return nil, convo.ErrMenuUnreadable
					}
					if agentKind == "agy" && req.Mode == "herdr" {
						scr, _ := s.unwrapAndNoteAgyScreen(sess, req.Pane, scrRes.Out)
						return scr, nil
					}
					return scrRes.Out, nil
				}
				var raw []byte
				var err error
				if req.VerifyFinalScreenWithReader != nil {
					raw, err = req.VerifyFinalScreenWithReader(pctx, readOne)
					if err != nil {
						return "", err
					}
				} else {
					raw, err = readOne(pctx)
					if err != nil {
						return "", err
					}
					if req.VerifyFinalScreen != nil {
						if ref := req.VerifyFinalScreen(pctx, raw); ref != nil {
							return "", ref
						}
					}
				}
				if agentKind == "opencode" {
					freshDigest = ocPlainSteadyDigest(raw)
				} else {
					_, dig, _ := screenOf(raw)
					freshDigest = dig
				}
				freshScreen = raw
				return string(raw), nil
			}
			sendFinalKeys := func(pctx context.Context) error {
				var finalGate string
				if strings.HasPrefix(req.Gate, "replycd:") && !moved {
					// Without cursor movement the screen must still match
					// the original prompt (modulo countdown ticking down),
					// so keep the original replycd gate instead of
					// rebuilding from freshScreen. Any other gate is
					// rebuilt from freshScreen, which VerifyFinalScreen
					// (when set) has just tied to the verified instance.
					finalGate = stripReplyGateTarget(req.Gate)
				} else {
					finalGate = replyGateWithDigest(req.Gate, freshDigest)
					if (strings.HasPrefix(req.Gate, "replycd:") || agentKind == "claude") && len(freshScreen) > 0 {
						if cdGate, ok := countdownGateFromRaw(freshScreen); ok {
							finalGate = cdGate
						}
					}
				}
				cmd := convoGatedWithTmuxAndInstance(finalGate, req.Mode, req.Session, req.Pane, req.Socket, req.PID, req.Start, req.SID, "keys", finalKeys, readLines, tmuxTarget, hostInst)
				steps.Add(1)
				out, err := execGatedSSH(pctx, cmd, "", steps.Done)
				finalOut = out
				return err
			}
			var enterErr error
			if isEnterReply {
				enterErr = convo.PressMenuEnterFor(
					ctx,
					agentKind,
					req.InitialScreen,
					req.MenuWant,
					moved,
					readLiveScreen,
					sendFinalKeys,
				)
			} else {
				enterErr = convo.PressMenuDigitFor(
					ctx,
					agentKind,
					req.InitialScreen,
					req.Keys,
					req.MenuWant,
					readLiveScreen,
					sendFinalKeys,
				)
			}
			stageName := "before_enter"
			if isDigitReply {
				stageName = "before_key"
			}
			if enterErr != nil {
				var finalRef *sshFinalRefusal
				var exitErr *sshx.ExitError
				status := 0
				detail := ""
				var refScreen []byte
				knownPreEnterRefusal := false
				switch {
				case errors.As(enterErr, &finalRef):
					status = finalRef.Status
					detail = finalRef.Reason
					refScreen = finalRef.Screen
					knownPreEnterRefusal = true
				case errors.Is(enterErr, errPaneForbidden):
					status = exitTmuxPaneMoved
					detail = "pane_moved"
					knownPreEnterRefusal = true
				case errors.Is(enterErr, convo.ErrMenuUnreadable):
					status = 21
					detail = "menu_unreadable"
					refScreen = freshScreen
					knownPreEnterRefusal = true
				case errors.Is(enterErr, convo.ErrMenuChanged):
					status = 20
					detail = "menu_changed"
					refScreen = freshScreen
					knownPreEnterRefusal = true
				case errors.As(enterErr, &exitErr):
					status = exitErr.Status
					refScreen = freshScreen
					switch exitErr.Status {
					case 10:
						detail = "screen_changed"
						knownPreEnterRefusal = true
					case 9:
						detail = "not_waiting"
						knownPreEnterRefusal = true
					case 3:
						detail = "agent_changed"
						knownPreEnterRefusal = true
					case exitTmuxPaneMoved:
						detail = "pane_moved"
						knownPreEnterRefusal = true
					case exitCheckFailed:
						detail = "check_failed"
						knownPreEnterRefusal = true
					case 20:
						detail = "menu_changed"
						knownPreEnterRefusal = true
					case 21:
						detail = "menu_unreadable"
						knownPreEnterRefusal = true
					case 25:
						status = 10
						detail = "instance_changed"
						knownPreEnterRefusal = true
					case 26:
						status = 11
						detail = "instance_not_found"
						knownPreEnterRefusal = true
					case 4, 7, 11:
						detail = "send_failed"
						knownPreEnterRefusal = true
					}
				}
				if keysSent > 0 && knownPreEnterRefusal {
					if req.RefusalOut != nil {
						region, _ := promptRegionOnlyFromScreen(refScreen)
						*req.RefusalOut = &gatedRefusalMeta{
							Stage:        stageName,
							KeyIndex:     keysSent + 1,
							Reason:       detail,
							KeysSent:     keysSent,
							PromptRegion: region,
							ScreenText:   string(refScreen),
						}
					}
					enterErr = &sshx.ExitError{Status: exitPartialSent}
				} else if s.screenMatchV2On() && keysSent > 0 {
					d := detail
					if d == "" {
						if errors.Is(enterErr, sshx.ErrBusy) {
							d = "ssh_channels_busy"
						} else {
							d = "send_failed"
						}
					}
					if req.RefusalOut != nil {
						region, _ := promptRegionOnlyFromScreen(refScreen)
						*req.RefusalOut = &gatedRefusalMeta{
							Stage:        stageName,
							KeyIndex:     keysSent + 1,
							Reason:       d,
							KeysSent:     keysSent,
							PromptRegion: region,
							ScreenText:   string(refScreen),
						}
					}
					enterErr = &sshx.ExitError{Status: exitPartialSent}
				} else if finalRef != nil {
					if req.RefusalOut != nil {
						region, _ := promptRegionOnlyFromScreen(refScreen)
						*req.RefusalOut = &gatedRefusalMeta{
							Stage:        stageName,
							KeyIndex:     1,
							Reason:       detail,
							KeysSent:     0,
							PromptRegion: region,
							ScreenText:   string(refScreen),
						}
					}
					enterErr = &sshx.ExitError{Status: status}
				} else if status > 0 {
					if detail != "" && req.RefusalOut != nil {
						region, _ := promptRegionOnlyFromScreen(refScreen)
						*req.RefusalOut = &gatedRefusalMeta{
							Stage:        stageName,
							KeyIndex:     1,
							Reason:       detail,
							KeysSent:     0,
							PromptRegion: region,
							ScreenText:   string(refScreen),
						}
					}
					enterErr = &sshx.ExitError{Status: status}
				}
			}
			if req.What != "" {
				s.perfGatedVia(req.What, "ssh", t0, enterErr, sess.HostID)
			}
			return finalOut, enterErr
		}
		isCtrlUReply := lenSpec == "keys" && isReplyGate(req.Gate) && convo.KeysHaveOwnDraftClear(req.Keys)
		if isCtrlUReply {
			var steps sync.WaitGroup
			steps.Add(1)
			defer func() {
				steps.Done()
				go func() {
					steps.Wait()
					release()
				}()
			}()
			readCtrlUScreen := func(rctx context.Context) ([]byte, error) {
				steps.Add(1)
				scrRes, serr := sshx.Exec(ctx, sess.Client(), convoScreenCommandWithTmux(req.Mode, req.Pane, req.Socket, tmuxTarget), 512<<10, sshx.ExecOptions{Release: steps.Done, Interactive: true, AwaitSlot: req.AwaitSlot})
				if serr != nil {
					return nil, serr
				}
				return scrRes.Out, nil
			}
			ctrlUGate := req.Gate
			if req.VerifyFinalScreenWithReader != nil {
				freshScreen, verr := req.VerifyFinalScreenWithReader(ctx, readCtrlUScreen)
				if verr != nil {
					var ref *sshFinalRefusal
					if errors.As(verr, &ref) {
						if req.RefusalOut != nil {
							region, _ := promptRegionOnlyFromScreen(ref.Screen)
							*req.RefusalOut = &gatedRefusalMeta{
								Stage:        "before_key",
								KeyIndex:     1,
								Reason:       ref.Reason,
								KeysSent:     0,
								PromptRegion: region,
								ScreenText:   string(ref.Screen),
							}
						}
						err := &sshx.ExitError{Status: ref.Status}
						if req.What != "" {
							s.perfGatedVia(req.What, "ssh", t0, err, sess.HostID)
						}
						return nil, err
					}
					err := &sshx.ExitError{Status: 21}
					if isPaneMovedExit(verr) {
						err = &sshx.ExitError{Status: exitTmuxPaneMoved}
					}
					if req.What != "" {
						s.perfGatedVia(req.What, "ssh", t0, err, sess.HostID)
					}
					return nil, err
				}
				_, freshDigest, _ := screenOf(freshScreen)
				ctrlUGate = replyGateWithDigest(req.Gate, freshDigest)
			} else {
				freshScreen, serr := readCtrlUScreen(ctx)
				if serr != nil {
					err := serr
					if isPaneMovedExit(serr) {
						err = &sshx.ExitError{Status: exitTmuxPaneMoved}
					} else {
						err = &sshx.ExitError{Status: 21}
					}
					if req.What != "" {
						s.perfGatedVia(req.What, "ssh", t0, err, sess.HostID)
					}
					return nil, err
				}
				if req.VerifyFinalScreen != nil {
					if ref := req.VerifyFinalScreen(ctx, freshScreen); ref != nil {
						if req.RefusalOut != nil {
							region, _ := promptRegionOnlyFromScreen(ref.Screen)
							*req.RefusalOut = &gatedRefusalMeta{
								Stage:        "before_key",
								KeyIndex:     1,
								Reason:       ref.Reason,
								KeysSent:     0,
								PromptRegion: region,
								ScreenText:   string(ref.Screen),
							}
						}
						err := &sshx.ExitError{Status: ref.Status}
						if req.What != "" {
							s.perfGatedVia(req.What, "ssh", t0, err, sess.HostID)
						}
						return nil, err
					}
				} else {
					finalSem, parsed := convo.ParseClaudePromptSemantic(string(freshScreen))
					if !parsed || !convo.IsSemanticCursorOnOwnRow(finalSem) {
						if req.RefusalOut != nil {
							region, _ := promptRegionOnlyFromScreen(freshScreen)
							*req.RefusalOut = &gatedRefusalMeta{
								Stage:        "before_key",
								KeyIndex:     1,
								Reason:       "state_changed",
								KeysSent:     0,
								PromptRegion: region,
								ScreenText:   string(freshScreen),
							}
						}
						err := &sshx.ExitError{Status: 10}
						if req.What != "" {
							s.perfGatedVia(req.What, "ssh", t0, err, sess.HostID)
						}
						return nil, err
					}
				}
			}
			cmd := convoGatedWithTmuxAndInstance(ctrlUGate, req.Mode, req.Session, req.Pane, req.Socket, req.PID, req.Start, req.SID, lenSpec, req.Keys, readLines, tmuxTarget, hostInst)
			steps.Add(1)
			out, err := execGatedSSH(ctx, cmd, req.Text, steps.Done)
			var hostExitErr *sshx.ExitError
			if err != nil && errors.As(err, &hostExitErr) {
				if hostExitErr.Status == 25 || hostExitErr.Status == 26 {
					mapped := 10
					reason := "instance_changed"
					if hostExitErr.Status == 26 {
						mapped = 11
						reason = "instance_not_found"
					}
					if req.RefusalOut != nil {
						*req.RefusalOut = &gatedRefusalMeta{
							Stage:    "before_key",
							KeyIndex: 1,
							Reason:   reason,
							KeysSent: 0,
						}
					}
					err = &sshx.ExitError{Status: mapped}
				}
			}
			if req.What != "" {
				s.perfGatedVia(req.What, "ssh", t0, err, sess.HostID)
			}
			return out, err
		}
		isSpaceReply := s.screenMatchV2On() && lenSpec == "keys" && isReplyGate(req.Gate) && keysHasSpace(req.Keys) && hasVerifyFinal
		if isSpaceReply {
			var steps sync.WaitGroup
			steps.Add(1)
			defer func() {
				steps.Done()
				go func() {
					steps.Wait()
					release()
				}()
			}()
			spaceIdx := -1
			for i, k := range req.Keys {
				if k == "Space" || k == "space" || k == " " {
					spaceIdx = i
					break
				}
			}
			keysSent := 0
			if spaceIdx > 0 {
				navKeys := req.Keys[:spaceIdx]
				navCmd := convoGatedWithTmuxAndInstance(stripReplyGateTarget(req.Gate), req.Mode, req.Session, req.Pane, req.Socket, req.PID, req.Start, req.SID, "keys", navKeys, 0, tmuxTarget, hostInst)
				steps.Add(1)
				navOut, navErr := execGatedSSH(ctx, navCmd, "", steps.Done)
				if navErr != nil {
					var hostExitErr *sshx.ExitError
					if errors.As(navErr, &hostExitErr) && (hostExitErr.Status == 25 || hostExitErr.Status == 26) {
						reason := "already_answered"
						if hostExitErr.Status == 26 {
							reason = "instance_changed"
						}
						if req.RefusalOut != nil {
							*req.RefusalOut = &gatedRefusalMeta{
								Stage:    "pre_submit",
								KeyIndex: 1,
								Reason:   reason,
								KeysSent: 0,
							}
						}
					}
					if req.What != "" {
						s.perfGatedVia(req.What, "ssh", t0, navErr, sess.HostID)
					}
					return navOut, navErr
				}
				for _, k := range navKeys {
					if k != "pause" {
						keysSent++
					}
				}
				if !gatedSleep(ctx, 50*time.Millisecond) {
					if req.RefusalOut != nil {
						*req.RefusalOut = &gatedRefusalMeta{Stage: "before_key", KeyIndex: keysSent + 1, Reason: "canceled", KeysSent: keysSent}
					}
					return nil, &sshx.ExitError{Status: exitPartialSent}
				}
			}
			readSpaceScreen := func(rctx context.Context) ([]byte, error) {
				steps.Add(1)
				scrRes, serr := sshx.Exec(ctx, sess.Client(), convoScreenCommandWithTmux(req.Mode, req.Pane, req.Socket, tmuxTarget), 512<<10, sshx.ExecOptions{Release: steps.Done, Interactive: true, AwaitSlot: req.AwaitSlot})
				if serr != nil {
					return nil, serr
				}
				return scrRes.Out, nil
			}
			var freshScreen []byte
			if req.VerifyFinalScreenWithReader != nil {
				var verr error
				freshScreen, verr = req.VerifyFinalScreenWithReader(ctx, readSpaceScreen)
				if verr != nil {
					var ref *sshFinalRefusal
					if errors.As(verr, &ref) {
						status := ref.Status
						if keysSent > 0 {
							status = exitPartialSent
						}
						if req.RefusalOut != nil {
							region, _ := promptRegionOnlyFromScreen(ref.Screen)
							*req.RefusalOut = &gatedRefusalMeta{
								Stage:        "before_key",
								KeyIndex:     keysSent + 1,
								Reason:       ref.Reason,
								KeysSent:     keysSent,
								PromptRegion: region,
								ScreenText:   string(ref.Screen),
							}
						}
						return nil, &sshx.ExitError{Status: status}
					}
					status := 21
					reason := "menu_unreadable"
					if isPaneMovedExit(verr) {
						status = exitTmuxPaneMoved
						reason = "pane_moved"
					} else if errors.Is(verr, sshx.ErrBusy) {
						reason = "ssh_channels_busy"
					}
					if keysSent > 0 {
						if req.RefusalOut != nil {
							*req.RefusalOut = &gatedRefusalMeta{Stage: "before_key", KeyIndex: keysSent + 1, Reason: reason, KeysSent: keysSent}
						}
						return nil, &sshx.ExitError{Status: exitPartialSent}
					}
					return nil, &sshx.ExitError{Status: status}
				}
			} else {
				var serr error
				freshScreen, serr = readSpaceScreen(ctx)
				if serr != nil {
					status := 21
					reason := "menu_unreadable"
					if isPaneMovedExit(serr) {
						status = exitTmuxPaneMoved
						reason = "pane_moved"
					} else if errors.Is(serr, sshx.ErrBusy) {
						reason = "ssh_channels_busy"
					}
					if keysSent > 0 {
						if req.RefusalOut != nil {
							*req.RefusalOut = &gatedRefusalMeta{Stage: "before_key", KeyIndex: keysSent + 1, Reason: reason, KeysSent: keysSent}
						}
						return nil, &sshx.ExitError{Status: exitPartialSent}
					}
					return nil, &sshx.ExitError{Status: status}
				}
				if ref := req.VerifyFinalScreen(ctx, freshScreen); ref != nil {
					status := ref.Status
					if keysSent > 0 {
						status = exitPartialSent
					}
					if req.RefusalOut != nil {
						region, _ := promptRegionOnlyFromScreen(ref.Screen)
						*req.RefusalOut = &gatedRefusalMeta{
							Stage:        "before_key",
							KeyIndex:     keysSent + 1,
							Reason:       ref.Reason,
							KeysSent:     keysSent,
							PromptRegion: region,
							ScreenText:   string(ref.Screen),
						}
					}
					return nil, &sshx.ExitError{Status: status}
				}
			}
			_, freshDigest, _ := screenOf(freshScreen)
			finalGate := replyGateWithDigest(req.Gate, freshDigest)
			cmd := convoGatedWithTmuxAndInstance(finalGate, req.Mode, req.Session, req.Pane, req.Socket, req.PID, req.Start, req.SID, "keys", req.Keys[spaceIdx:], readLines, tmuxTarget, hostInst)
			steps.Add(1)
			out, err := execGatedSSH(ctx, cmd, "", steps.Done)
			if err != nil && keysSent > 0 {
				detail := "send_failed"
				var hostExitErr *sshx.ExitError
				switch {
				case errors.Is(err, sshx.ErrBusy):
					detail = "ssh_channels_busy"
				case errors.As(err, &hostExitErr) && hostExitErr.Status != 0:
					detail = "screen_changed"
					switch hostExitErr.Status {
					case exitTmuxPaneMoved:
						detail = "pane_moved"
					case 25:
						detail = "instance_changed"
					case 26:
						detail = "instance_not_found"
					case 3:
						detail = "agent_changed"
					case 20:
						detail = "menu_changed"
					case 21:
						detail = "menu_unreadable"
					}
				}
				if req.RefusalOut != nil {
					*req.RefusalOut = &gatedRefusalMeta{Stage: "before_key", KeyIndex: keysSent + 1, Reason: detail, KeysSent: keysSent}
				}
				err = &sshx.ExitError{Status: exitPartialSent}
			} else if err != nil {
				var hostExitErr *sshx.ExitError
				if errors.As(err, &hostExitErr) && (hostExitErr.Status == 25 || hostExitErr.Status == 26) {
					mapped := 10
					reason := "instance_changed"
					if hostExitErr.Status == 26 {
						mapped = 11
						reason = "instance_not_found"
					}
					if req.RefusalOut != nil {
						*req.RefusalOut = &gatedRefusalMeta{Stage: "before_key", KeyIndex: 1, Reason: reason, KeysSent: 0}
					}
					err = &sshx.ExitError{Status: mapped}
				}
			}
			if req.What != "" {
				s.perfGatedVia(req.What, "ssh", t0, err, sess.HostID)
			}
			return out, err
		}
		isV2FreeTextQuestion := s.screenMatchV2On() && hasVerifyFinal && lenSpec != "keys" && !strings.HasSuffix(lenSpec, "-") && req.Text != "" && isReplyGate(req.Gate)
		if isV2FreeTextQuestion {
			var steps sync.WaitGroup
			steps.Add(1)
			defer func() {
				steps.Done()
				go func() {
					steps.Wait()
					release()
				}()
			}()
			pasteCmd := convoGatedWithTmuxAndInstance(stripReplyGateTarget(req.Gate), req.Mode, req.Session, req.Pane, req.Socket, req.PID, req.Start, req.SID, lenSpec+"-", nil, 0, tmuxTarget, hostInst)
			steps.Add(1)
			pasteOut, pasteErr := execGatedSSH(ctx, pasteCmd, req.Text, steps.Done)
			if pasteErr != nil {
				var hostExitErr *sshx.ExitError
				if errors.As(pasteErr, &hostExitErr) && (hostExitErr.Status == 25 || hostExitErr.Status == 26) {
					mapped := 10
					reason := "instance_changed"
					if hostExitErr.Status == 26 {
						mapped = 11
						reason = "instance_not_found"
					}
					if req.RefusalOut != nil {
						*req.RefusalOut = &gatedRefusalMeta{Stage: "pre_submit", KeyIndex: 1, Reason: reason, KeysSent: 0}
					}
					pasteErr = &sshx.ExitError{Status: mapped}
				}
				if req.What != "" {
					s.perfGatedVia(req.What, "ssh", t0, pasteErr, sess.HostID)
				}
				return pasteOut, pasteErr
			}
			if !gatedSleep(ctx, 50*time.Millisecond) {
				if req.RefusalOut != nil {
					*req.RefusalOut = &gatedRefusalMeta{Stage: "before_enter", KeyIndex: 2, Reason: "canceled", KeysSent: 1}
				}
				return nil, &sshx.ExitError{Status: exitPartialSent}
			}
			readTextScreen := func(rctx context.Context) ([]byte, error) {
				steps.Add(1)
				scrCmd := convoScreenCommandWithTmux(req.Mode, req.Pane, req.Socket, tmuxTarget)
				isAgyHerdr := (strings.EqualFold(req.Agent, "agy") || (req.Agent == "" && strings.HasPrefix(req.Gate, "areplyv2:"))) && req.Mode == "herdr"
				if isAgyHerdr {
					scrCmd = agyScreenCommandWithTmux(req.Mode, req.Pane, req.Socket, tmuxTarget)
				}
				scrRes, serr := sshx.Exec(rctx, sess.Client(), scrCmd, 512<<10, sshx.ExecOptions{Release: steps.Done, Interactive: true, AwaitSlot: req.AwaitSlot})
				if serr != nil {
					return nil, serr
				}
				if isAgyHerdr {
					scr, _ := s.unwrapAndNoteAgyScreen(sess, req.Pane, scrRes.Out)
					return scr, nil
				}
				return scrRes.Out, nil
			}
			var freshScreen []byte
			if req.VerifyFinalScreenWithReader != nil {
				var verr error
				freshScreen, verr = req.VerifyFinalScreenWithReader(ctx, readTextScreen)
				if verr != nil {
					var ref *sshFinalRefusal
					if errors.As(verr, &ref) {
						if req.RefusalOut != nil {
							region, _ := promptRegionOnlyFromScreen(ref.Screen)
							*req.RefusalOut = &gatedRefusalMeta{
								Stage:        "before_enter",
								KeyIndex:     2,
								Reason:       ref.Reason,
								KeysSent:     1,
								PromptRegion: region,
								ScreenText:   string(ref.Screen),
							}
						}
						return nil, &sshx.ExitError{Status: exitPartialSent}
					}
					reason := "menu_unreadable"
					if isPaneMovedExit(verr) {
						reason = "pane_moved"
					} else if errors.Is(verr, sshx.ErrBusy) {
						reason = "ssh_channels_busy"
					}
					if req.RefusalOut != nil {
						*req.RefusalOut = &gatedRefusalMeta{Stage: "before_enter", KeyIndex: 2, Reason: reason, KeysSent: 1}
					}
					return nil, &sshx.ExitError{Status: exitPartialSent}
				}
			} else {
				var serr error
				freshScreen, serr = readTextScreen(ctx)
				if serr != nil {
					reason := "menu_unreadable"
					if isPaneMovedExit(serr) {
						reason = "pane_moved"
					} else if errors.Is(serr, sshx.ErrBusy) {
						reason = "ssh_channels_busy"
					}
					if req.RefusalOut != nil {
						*req.RefusalOut = &gatedRefusalMeta{Stage: "before_enter", KeyIndex: 2, Reason: reason, KeysSent: 1}
					}
					return nil, &sshx.ExitError{Status: exitPartialSent}
				}
				if ref := req.VerifyFinalScreen(ctx, freshScreen); ref != nil {
					if req.RefusalOut != nil {
						region, _ := promptRegionOnlyFromScreen(ref.Screen)
						*req.RefusalOut = &gatedRefusalMeta{
							Stage:        "before_enter",
							KeyIndex:     2,
							Reason:       ref.Reason,
							KeysSent:     1,
							PromptRegion: region,
							ScreenText:   string(ref.Screen),
						}
					}
					return nil, &sshx.ExitError{Status: exitPartialSent}
				}
			}
			_, freshDigest, _ := screenOf(freshScreen)
			finalGate := replyGateWithDigest(req.Gate, freshDigest)
			enterCmd := convoGatedWithTmuxAndInstance(finalGate, req.Mode, req.Session, req.Pane, req.Socket, req.PID, req.Start, req.SID, "keys", []string{"Enter"}, readLines, tmuxTarget, hostInst)
			steps.Add(1)
			out, err := execGatedSSH(ctx, enterCmd, "", steps.Done)
			if err != nil {
				detail := "send_failed"
				var hostExitErr *sshx.ExitError
				switch {
				case errors.Is(err, sshx.ErrBusy):
					detail = "ssh_channels_busy"
				case errors.As(err, &hostExitErr) && hostExitErr.Status != 0:
					detail = "screen_changed"
					switch hostExitErr.Status {
					case exitTmuxPaneMoved:
						detail = "pane_moved"
					case 25:
						detail = "instance_changed"
					case 26:
						detail = "instance_not_found"
					case 3:
						detail = "agent_changed"
					case 20:
						detail = "menu_changed"
					case 21:
						detail = "menu_unreadable"
					}
				}
				if req.RefusalOut != nil {
					*req.RefusalOut = &gatedRefusalMeta{Stage: "before_enter", KeyIndex: 2, Reason: detail, KeysSent: 1}
				}
				err = &sshx.ExitError{Status: exitPartialSent}
			}
			if req.What != "" {
				s.perfGatedVia(req.What, "ssh", t0, err, sess.HostID)
			}
			return out, err
		}
		cmd := convoGatedWithTmuxAndInstance(req.Gate, req.Mode, req.Session, req.Pane, req.Socket, req.PID, req.Start, req.SID, lenSpec, req.Keys, readLines, tmuxTarget, hostInst)
		out, err := execGatedSSH(ctx, cmd, req.Text, release)
		var hostExitErr *sshx.ExitError
		if err != nil && errors.As(err, &hostExitErr) {
			if hostExitErr.Status == 25 || hostExitErr.Status == 26 {
				mapped := 10
				reason := "instance_changed"
				if hostExitErr.Status == 26 {
					mapped = 11
					reason = "instance_not_found"
				}
				if req.RefusalOut != nil {
					*req.RefusalOut = &gatedRefusalMeta{
						Stage:    "pre_submit",
						KeyIndex: 1,
						Reason:   reason,
						KeysSent: 0,
					}
				}
				err = &sshx.ExitError{Status: mapped}
			}
		}
		if req.What != "" {
			s.perfGatedVia(req.What, "ssh", t0, err, sess.HostID)
		}
		return out, err
	}

	corraldDone := func(out []byte, err error) ([]byte, error) {
		release()
		if req.What != "" {
			s.perfGatedVia(req.What, "corrald", t0, err, sess.HostID)
		}
		return out, err
	}

	if lenSpec == "keys" && isReplyGate(req.Gate) && convo.KeysHaveOwnDraftClear(req.Keys) && s.corraldNeedsOwnDraftUpdate(sess) {
		if req.RefusalOut != nil {
			*req.RefusalOut = &gatedRefusalMeta{
				Stage:    "pre_submit",
				KeyIndex: 1,
				Reason:   "own_draft_corrald_outdated",
				KeysSent: 0,
			}
		}
		return corraldDone(nil, &sshx.ExitError{Status: 11})
	}

	// Whenever the caller requires SSH fallback (ForceSSH) or prepared a
	// gateway-side final-screen instance verifier (VerifyFinalScreen) on a
	// non-sem: gate (e.g. Claude fallback reply when sem: was unavailable or
	// custom-socket corrald lacks sem:), NEVER drop VerifyFinalScreen by
	// handing the reply: gate to corrald; run sshFallback() instead.
	isCallGate := strings.HasPrefix(req.Gate, "call:")
	if !strings.HasPrefix(req.Gate, "sem:") && !isCallGate && (req.ForceSSH || req.VerifyFinalScreen != nil || req.VerifyFinalScreenWithReader != nil) {
		return sshFallback()
	}

	if s == nil || sess == nil || sess.HostID <= 0 {
		if strings.HasPrefix(req.Gate, "sem:") || isCallGate {
			return corraldDone(nil, &sshx.ExitError{Status: 11})
		}
		return sshFallback()
	}

	capName := gatedCapName(req.Gate)
	cl, ok := s.CorraldClient(sess.OwnerID, sess.HostID, capName)
	if !ok || cl == nil || cl.Closed() {
		if mgr := s.CorraldManager(); mgr != nil {
			mgr.MaybeRetryPendingCleanup(sess.OwnerID, sess.HostID, "", sess.Client())
		}
		if strings.HasPrefix(req.Gate, "sem:") || isCallGate {
			return corraldDone(nil, &sshx.ExitError{Status: 11})
		}
		return sshFallback()
	}

	customSock := false
	tmuxSockParam := ""
	if req.Mode == "tmux" {
		customSock = (tmuxTarget.SocketPath != "" && !isDefaultTmuxSocketPath(tmuxTarget.SocketPath)) || sess.CurrentTmuxSocket() != ""
	}
	if supported, canFB := corraldSupportsGate(cl, req, lenSpec, isCallGate, customSock); !supported {
		if canFB {
			return sshFallback()
		}
		return corraldDone(nil, &sshx.ExitError{Status: 11})
	}
	if req.Mode == "tmux" {
		if customSock {
			tmuxSockParam = tmuxTarget.SocketPath
			if tmuxSockParam == "" {
				tmuxSockParam = sess.CurrentTmuxSocket()
			}
		}
		if tmuxTarget.SessionID == "" {
			return corraldDone(nil, &sshx.ExitError{Status: exitTmuxPaneMoved})
		}
	}

	params := proto.PaneSendParams{
		OpID:           gw.NewWriteOpID(),
		Mode:           req.Mode,
		Session:        req.Session,
		SessionID:      tmuxTarget.SessionID,
		ServerPID:      tmuxTarget.ServerPID,
		TmuxSocket:     tmuxSockParam,
		Pane:           req.Pane,
		Socket:         req.Socket,
		PID:            req.PID,
		Start:          req.Start,
		SID:            req.SID,
		LenSpec:        lenSpec,
		Keys:           req.Keys,
		Read:           readLines,
		Gate:           req.Gate,
		LogPath:        req.LogPath,
		PromptKind:     req.PromptKind,
		PromptTool:     req.PromptTool,
		VerbatimCallID: s.verbatimCallIDs(),
	}
	if lenSpec != "keys" {
		params.Text = []byte(req.Text)
	}

	retryDelay := gatedHandoffRetryBase
	if retryDelay <= 0 {
		retryDelay = 100 * time.Millisecond
	}
	maxDelay := 5 * retryDelay
	inProgressEpoch := ""

	for {
		ep, _ := cl.Cursor()
		if inProgressEpoch != "" && ep != inProgressEpoch {
			if mgr := s.CorraldManager(); mgr != nil {
				mgr.ReportCapFailure(sess.HostID, cl, capName, gw.ErrUnknownResult)
			}
			return corraldDone(nil, gw.ErrUnknownResult)
		}

		res, err := cl.PaneSend(ctx, params)
		if err == nil {
			if mgr := s.CorraldManager(); mgr != nil {
				mgr.ReportCapSuccess(sess.HostID, cl, capName)
			}
			if req.RefusalOut != nil {
				*req.RefusalOut = refusalMetaFromPaneSend(res)
			}
			if req.LogCursorOut != nil && res.LogCursor != nil {
				*req.LogCursorOut = res.LogCursor
			}
			out := res.Out
			if len(out) > maxOut {
				out = out[:maxOut]
			}
			if res.Exit != 0 {
				exitCode := res.Exit
				if res.KeysSent > 0 && exitCode != exitPartialSent {
					exitCode = exitPartialSent
				}
				var errOut error = &sshx.ExitError{Status: exitCode}
				if res.Stage != "" {
					errOut = &gatedStageError{err: &sshx.ExitError{Status: exitCode}, stage: res.Stage}
				}
				return corraldDone(out, errOut)
			}
			return corraldDone(out, nil)
		}

		var rpcErr *proto.RPCError
		if errors.As(err, &rpcErr) {
			switch rpcErr.Code {
			case proto.ErrHandoffInProgress:
				// Rejected cleanly before admitting op_id during drain; retry
				// with the SAME op_id within the caller's original deadline
				// (never fall back to SSH).
				if inProgressEpoch != "" {
					if mgr := s.CorraldManager(); mgr != nil {
						mgr.ReportCapFailure(sess.HostID, cl, capName, gw.ErrUnknownResult)
					}
					return corraldDone(nil, gw.ErrUnknownResult)
				}
				if !gatedSleep(ctx, retryDelay) {
					return corraldDone(nil, ctx.Err())
				}
				if retryDelay < maxDelay {
					retryDelay += gatedHandoffRetryBase
				}
				for {
					nextCl, nextOK := s.CorraldClient(sess.OwnerID, sess.HostID, capName)
					if nextOK && nextCl != nil && !nextCl.Closed() {
						cl = nextCl
						break
					}
					if !gatedSleep(ctx, gatedHandoffRetryBase) {
						return corraldDone(nil, ctx.Err())
					}
				}
				// Re-verify full gate capabilities (including FeatureAgyClassfixV3
				// for all V3 agy gates) on the replacement client before retrying
				// PaneSend. Because inProgressEpoch == "", nothing was written yet,
				// so SSH fallback is safe when the replacement daemon lacks V3.
				if supported, canFB := corraldSupportsGate(cl, req, lenSpec, isCallGate, customSock); !supported {
					if canFB {
						return sshFallback()
					}
					return corraldDone(nil, &sshx.ExitError{Status: 11})
				}
				continue

			case proto.ErrInProgress:
				if inProgressEpoch == "" {
					inProgressEpoch = ep
				}
				if !gatedSleep(ctx, gatedInProgressPollInterval) {
					return corraldDone(nil, fmt.Errorf("%w: %v", gw.ErrUnknownResult, ctx.Err()))
				}
				nextCl, nextOK := s.CorraldClient(sess.OwnerID, sess.HostID, capName)
				if !nextOK || nextCl == nil || nextCl.Closed() {
					return corraldDone(nil, gw.ErrUnknownResult)
				}
				cl = nextCl
				continue

			default:
				if inProgressEpoch == "" && proto.IsPreExecutionRejectionCode(rpcErr.Code) {
					if mgr := s.CorraldManager(); mgr != nil {
						mgr.ReportCapFailure(sess.HostID, cl, capName, err)
					}
					if strings.HasPrefix(req.Gate, "sem:") || isCallGate {
						return corraldDone(nil, &sshx.ExitError{Status: 11})
					}
					return sshFallback()
				}
				// Every non-whitelisted RPC error (internal_error, panic,
				// unknown code, etc.) may have occurred after partial or full
				// execution -> ErrUnknownResult (409), NEVER fall back to SSH.
				if mgr := s.CorraldManager(); mgr != nil {
					mgr.ReportCapFailure(sess.HostID, cl, capName, err)
				}
				return corraldDone(nil, fmt.Errorf("%w: %w", gw.ErrUnknownResult, err))
			}
		}

		// Whitelist-only SSH fallback: ONLY errors proven to have failed BEFORE
		// the request frame began writing on the wire (gw.ErrNotSent) may fall
		// back to SSH (and never if the caller's ctx already expired or an
		// earlier attempt was already in_progress).
		if inProgressEpoch == "" && errors.Is(err, gw.ErrNotSent) {
			if ctx.Err() != nil {
				return corraldDone(nil, ctx.Err())
			}
			if mgr := s.CorraldManager(); mgr != nil {
				mgr.ReportCapFailure(sess.HostID, cl, capName, err)
			}
			if strings.HasPrefix(req.Gate, "sem:") || isCallGate {
				return corraldDone(nil, &sshx.ExitError{Status: 11})
			}
			return sshFallback()
		}

		// Everything else (decode errors, write errors, disconnects, timeouts,
		// op_expired, op_unknown, unknown errors) -> ErrUnknownResult (409),
		// NEVER fall back to SSH and NEVER retry with a new op_id.
		if mgr := s.CorraldManager(); mgr != nil {
			mgr.ReportCapFailure(sess.HostID, cl, capName, err)
		}
		return corraldDone(nil, fmt.Errorf("%w: %w", gw.ErrUnknownResult, err))
	}
}

func isAgyV3Gate(gate string) bool {
	return strings.HasPrefix(gate, "afree:") ||
		strings.HasPrefix(gate, "abox:") ||
		gate == "amode" ||
		strings.HasPrefix(gate, "amode:") ||
		strings.HasPrefix(gate, "asurvey:") ||
		strings.HasPrefix(gate, "atrust:") ||
		gate == "astop" ||
		gate == "aescp" ||
		strings.HasPrefix(gate, "aescp:") ||
		strings.HasPrefix(gate, "asendnow:")
}

// corraldSupportsGate verifies that cl advertises every protocol feature
// required to execute req safely on corrald. Returns (supported, canFallbackSSH).
// Called BOTH before the first PaneSend AND after any ErrHandoffInProgress
// client replacement (when inProgressEpoch == "", before any write starts).
func corraldSupportsGate(cl *gw.Client, req gatedReq, lenSpec string, isCallGate, customSock bool) (supported, canFallbackSSH bool) {
	hello := cl.LastHello()
	if isCallGate {
		if hello == nil || !hello.HasFeature(proto.FeatureCallIDSendGate) || !hello.HasFeature(proto.FeatureCallIDStrictGate) {
			return false, false
		}
	}
	if strings.HasPrefix(req.Gate, "sem:") {
		if hello == nil || !hello.HasFeature(proto.FeatureReplySemanticGate) {
			return false, false
		}
		if convo.IsMenuDigitKeys(req.Keys) && !hello.HasFeature(proto.FeatureReplyMenuVerify) {
			return false, false
		}
	}
	if !isCallGate && lenSpec == "keys" && isReplyGate(req.Gate) && (convo.IsMenuDigitKeys(req.Keys) || keysHasEnter(req.Keys)) {
		if hello == nil || !hello.HasFeature(proto.FeatureReplyMenuVerify) {
			return false, true
		}
		if (strings.HasPrefix(req.Gate, "preply:") || strings.HasPrefix(req.Gate, "creply:") || strings.EqualFold(req.Agent, "codex")) &&
			(!hello.HasFeature(proto.FeatureReplyMenuVerifyPlan) || !hello.HasFeature(proto.FeatureReplyMenuVerifyCodexPartial)) {
			return false, true
		}
	}
	if strings.HasPrefix(req.Gate, "replycd:") {
		if hello == nil || !hello.HasFeature(proto.FeatureReplyCountdownGate) {
			return false, true
		}
	}
	if strings.HasPrefix(req.Gate, "lookcd:") {
		if hello == nil || !hello.HasFeature(proto.FeatureLookCountdownGate) {
			return false, true
		}
	}
	if isAgyV3Gate(req.Gate) {
		if hello == nil || !hello.HasFeature(proto.FeatureAgyPhase1) || !hello.HasFeature(proto.FeatureAgyClassfixV3) || !hello.HasFeature(proto.FeatureAgyPanelGuardV1) {
			return false, true
		}
		if strings.HasPrefix(req.Gate, "afree:") || strings.HasPrefix(req.Gate, "abox:") {
			if !hello.HasFeature(proto.FeatureAgyClassfixV4) || !hello.HasFeature(proto.FeatureAgySurveyGateV1) || !hello.HasFeature(proto.FeatureAgyAutocompleteCursorV1) {
				return false, true
			}
		}
		if strings.HasPrefix(req.Gate, "asendnow:") && (!hello.HasFeature(proto.FeatureAgySurveyGateV1) || !hello.HasFeature(proto.FeatureAgyAutocompleteCursorV1)) {
			return false, true
		}
		if strings.HasPrefix(req.Gate, "asurvey:") {
			if !hello.HasFeature(proto.FeatureAgySurveyGateV1) || !hello.HasFeature(proto.FeatureAgySurveySteadyV1) {
				return false, true
			}
			if (len(req.Keys) != 1 || req.Keys[0] != "0") && !hello.HasFeature(proto.FeatureAgySurveyChoiceV2) {
				return false, true
			}
		}
		if strings.HasPrefix(req.Gate, "aescp:") && len(strings.TrimPrefix(req.Gate, "aescp:")) == 16 && !hello.HasFeature(proto.FeatureAgySurveySteadyV1) {
			return false, true
		}
		if strings.HasPrefix(req.Gate, "atrust:") && !hello.HasFeature(proto.FeatureAgyTrustGateV1) {
			return false, true
		}
		if (req.Gate == "amode" || strings.HasPrefix(req.Gate, "amode:")) && (!hello.HasFeature(proto.FeatureAgyModeDigestV1) || !hello.HasFeature(proto.FeatureAgyAutocompleteCursorV1)) {
			return false, true
		}
		if req.Gate == "astop" && !hello.HasFeature(proto.FeatureAgyStopStrictV1) {
			return false, true
		}
	}
	if (req.Gate == "look" || strings.HasPrefix(req.Gate, "look:")) && strings.EqualFold(req.Agent, "agy") {
		if hello == nil || !hello.HasFeature(proto.FeatureAgyPanelGuardV1) {
			return false, true
		}
	}
	if strings.HasPrefix(req.Gate, "areplyv2:") {
		if hello == nil || !hello.HasFeature(proto.FeatureAgyPhase2) {
			return false, true
		}
	}
	if strings.HasPrefix(req.Gate, "rawbox:") {
		if hello == nil || !hello.HasFeature(proto.FeatureRawBoxGate) {
			return false, true
		}
	}
	if req.Mode == "tmux" {
		canFB := !strings.HasPrefix(req.Gate, "sem:") && !isCallGate
		if customSock && (hello == nil || !hello.HasFeature(proto.FeatureTmuxCustomSocket)) {
			return false, canFB
		}
		if hello == nil || !hello.HasFeature(proto.FeatureTmuxPaneOwnership) {
			return false, canFB
		}
	}
	return true, false
}
