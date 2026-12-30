package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// Answering Claude Code from the conversation, in a tmux pane (or a herdr
// one) as in herdr's own answer (see apiHerdrReply): its screen read, then
// keys pressed or a line typed, only while it waits for an answer and its
// screen is still the one answered. Both go as the conversation's other
// presses do (convoPress): to the process it shows, in front in its pane.
// The waiting and the screen are checked on the host right before the keys
// (convoGatedCommand's gate): Claude Code's session file says it waits
// for an answer, and the screen's SHA-256 is the one read here.

// POST /api/sessions/{id}/conversation/screen (the same body as a send,
// with no text) → {"text": …, "digest": …, "cut": …}
func (s *Server) apiConversationScreen(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "screen")
}

// POST /api/sessions/{id}/conversation/reply (as a send, with the digest
// screen gave, and keys or text) → {"ok": true}; 409 not_waiting,
// screen_changed, already_answered, cannot_verify.
func (s *Server) apiConversationReply(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "reply")
}

// execConvoScreenJoined reads a tmux pane's visible and wrapped-joined screen
// through the single reviewed convoScreenJoinedForSession call site.
func (s *Server) execConvoScreenJoined(ctx context.Context, sess *term.Session, pane, socket string, release func()) ([]byte, string, error) {
	if sess.CurrentPersistence() == "tmux" {
		s.ensureTmuxTarget(ctx, sess)
	}
	res, err := sshx.Exec(ctx, sess.Client(), convoScreenJoinedForSession(sess, pane, socket), 512<<10+unwrapMax+64, sshx.ExecOptions{Release: release, Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return nil, "", err
	}
	shown, joined, ok := screenJoined(res.Out)
	if !ok {
		return nil, "", errors.New("the screen's read is not framed")
	}
	return shown, joined, nil
}

// execConvoColorScreen reads a pane's ANSI-preserved visible screen via
// convoColorScreenForSession (used by OpenCode v2 horizontal focus parsing).
func (s *Server) execConvoColorScreen(ctx context.Context, sess *term.Session, pane, socket string) ([]byte, error) {
	if sess.CurrentPersistence() == "tmux" {
		s.ensureTmuxTarget(ctx, sess)
	}
	res, err := sshx.Exec(ctx, sess.Client(), convoColorScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return nil, err
	}
	return res.Out, nil
}

func (s *Server) convoScreen(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket, agent, logPath, sid, cwd string, pid, start int64, outcome, reason *string, release func()) {
	s.convoScreenWithLocate(w, ctx, sess, pane, socket, agent, logPath, sid, cwd, pid, start, convoLocated{}, outcome, reason, release)
}

func (s *Server) convoScreenWithLocate(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket, agent, logPath, sid, cwd string, pid, start int64, loc convoLocated, outcome, reason *string, release func()) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tRead := time.Now()
	var shown []byte
	var joined string
	var err error
	via := "ssh_exec"
	if agent == "agy" && sess.CurrentPersistence() == "herdr" {
		via = "herdr"
		shown, err = s.execAgyPlainScreen(ctx, sess, pane, socket)
		joined = string(shown)
		if release != nil {
			release()
		}
	} else {
		shown, joined, err = s.execConvoScreenJoined(ctx, sess, pane, socket, release)
	}
	if err != nil {
		if isPaneMovedExit(err) {
			*outcome, *reason = "refused", "pane_moved"
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if errors.Is(err, sshx.ErrBusy) {
			*outcome, *reason = "refused", "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		logNoScreenWarn(sess, pane, agent, via, tRead, err)
		*outcome, *reason = "unknown", "no_screen"
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
	}
	*outcome = "looked"
	// (Shown with the lines the terminal wrapped joined; its digest that of
	// the screen as the host reads it before an answer's keys.)
	_, digest, _ := screenOf(shown)
	if agent != "claude" && agent != "codex" && agent != "opencode" && agent != "agy" {
		s.countdowns.remember(digest, shown)
	}
	text, _, cut := screenOf([]byte(joined))
	resp := map[string]any{"text": text, "digest": digest, "cut": cut}
	if s.attachReadonlyApprovalFieldsWithIdentity(ctx, sess, pane, agent, logPath, cwd, readonlyApprovalIdentity{
		SID:       sid,
		PID:       pid,
		Start:     start,
		ForScreen: true,
	}, resp) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if agent == "claude" || agent == "codex" || agent == "opencode" || agent == "agy" {
		if !s.screenMatchV2On() {
			resp["approval_readonly"] = true
			resp["approval_readonly_reason"] = "screen_match_v2_disabled"
			if agent == "agy" {
				resp["approval_summary"] = s.readAgyReadonlySummary(ctx, sess, pane, logPath, sid, cwd, "")
			} else {
				resp["approval_summary"] = readonlyApprovalSummary{Complete: false, Source: "none"}
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, resp)
			return
		}
		if agent == "agy" {
			if pid > 0 {
				resp["pid"] = pid
			}
			if start > 0 {
				resp["start"] = start
			}
			evalScreen := string(shown)
			paneCols := s.agyPaneCols(sess, pane)
			plainScreen := sgr.ReplaceAllString(evalScreen, "")
			rd := convo.CheckDialogReady("agy", evalScreen)
			degradeAgyReadonly := func(roReason string, rawLog []byte) {
				resp["approval_readonly"] = true
				resp["approval_readonly_reason"] = roReason
				resp["approval_summary"] = s.agySummaryFromBytesOrRead(ctx, sess, pane, logPath, sid, cwd, "", rawLog)
				s.recordV2ScreenFallback(sess.OwnerID, sess.HostID, sess.HostName, agent, roReason, evalScreen)
			}
			if !rd.Ready {
				topView := ""
				if rd.Reason == "agy_subagent_view" {
					topView = agySubagentBlockerCode(plainScreen)
				} else if tv := agyTopLevelBlocker(plainScreen); tv == "subagent_detail" || tv == "transcript_view" {
					topView = tv
				}
				if topView != "" {
					resp["approval_readonly"] = true
					resp["approval_readonly_reason"] = topView
					resp["approval_summary"] = readonlyApprovalSummary{Complete: false, Source: "none"}
					if (topView == "subagent_detail" || topView == "transcript_view") && agyEscPanelSafe(shown, paneCols) {
						resp["screen_digest"] = agyScreenDigest16(shown)
					}
				} else if rd.Reason == "agy_amend_active" || rd.Reason == "agy_expanded_view" {
					degradeAgyReadonly(strings.TrimPrefix(rd.Reason, "agy_"), nil)
				} else if sd, _, _, okSurvey := agyDetectFeedbackSurveyFromRaw(shown, paneCols); okSurvey {
					resp["waiting"] = false
					resp["proactive_feedback"] = true
					resp["survey_digest"] = sd
				} else {
					resp["screen_not_ready"] = true
					if rd.Reason != "" {
						resp["screen_not_ready_reason"] = rd.Reason
					}
				}
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusOK, resp)
				return
			}
			if convo.IsAgyWorkspaceTrustDialog(rd) {
				if trustInfo, ok := convo.ParseAgyWorkspaceTrust(evalScreen); ok {
					resp["waiting"] = true
					resp["prompt_kind"] = "agy_workspace_trust"
					resp["workspace_path"] = trustInfo.WorkspacePath
					resp["trust_digest"] = trustInfo.Digest
					resp["approval_readonly"] = false
					w.Header().Set("Cache-Control", "no-store")
					writeJSON(w, http.StatusOK, resp)
					return
				}
				resp["approval_readonly"] = true
				resp["approval_readonly_reason"] = "workspace_trust"
				resp["approval_summary"] = readonlyApprovalSummary{Complete: false, Source: "none"}
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusOK, resp)
				return
			}
			s.countdowns.remember(digest, shown)
			agySID := normalizeRealSID(sid)
			if agySID != "" && strings.TrimSpace(logPath) == "" && sess != nil && sess.Client() != nil && pane != "" {
				if newLog := s.waitAgyTurn1LogForSID(ctx, sess, pane, agySID, pid, start); newLog != "" {
					logPath = newLog
					s.convoRelocNow(sess, pane)
				}
			}
			if agySID == "" || strings.TrimSpace(logPath) == "" {
				if sid == convoNoSession && sess != nil && sess.Client() != nil && pane != "" && s.waitAgyTurn1Rebind(ctx, sess, pane, pid, start) {
					s.convoRelocNow(sess, pane)
					resp["screen_not_ready"] = true
					resp["screen_not_ready_reason"] = "agy_session_rebinding"
					w.Header().Set("Cache-Control", "no-store")
					writeJSON(w, http.StatusOK, resp)
					return
				}
				degradeAgyReadonly("missing_call_id", nil)
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusOK, resp)
				return
			}
			agyMatch, rawLog := s.resolveAgyCallV2WithFlushRetry(ctx, sess, agySID, logPath, evalScreen)
			switch agyMatch.Status {
			case convo.InstanceOK:
				if agyMatch.CallID == "" {
					degradeAgyReadonly("missing_call_id", rawLog)
					break
				}
				if !s.confirmConvoScreenDigestUnchangedFor(ctx, sess, pane, socket, digest, "agy") {
					resp["screen_not_ready"] = true
					resp["screen_not_ready_reason"] = "screen_changed"
					break
				}
				resp["instance_id"] = agyMatch.CallID
				resp["instance_status"] = convo.InstanceOK
				setAgyLogCommandFields(resp, agyMatch)
				if warn := convo.ExtractAgySecurityWarning(evalScreen); warn != "" {
					resp["security_warning"] = warn
				}
			case convo.InstanceAmbiguous:
				degradeAgyReadonly("ambiguous_call_id", rawLog)
			default:
				if s.convoScreenDigestChangedFor(ctx, sess, pane, socket, digest, "agy") {
					resp["screen_not_ready"] = true
					resp["screen_not_ready_reason"] = "screen_changed"
					break
				}
				degradeAgyReadonly("missing_call_id", rawLog)
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, resp)
			return
		}
		if agent == "opencode" {
			evalScreen := string(shown)
			plainForDig := string(shown)
			if ansiOut, aerr := s.execConvoColorScreen(ctx, sess, pane, socket); aerr == nil && len(ansiOut) > 0 {
				evalScreen = strings.TrimRight(strings.ReplaceAll(string(ansiOut), "\r\n", "\n"), " \t\n")
				plainForDig = strings.TrimRight(panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(evalScreen), ""), " \t\n")
			}
			// Recompute text, cut, and digest from the exact same verified snapshot
			// so resp["text"], resp["ansi_text"], resp["digest"], and instance_id
			// can never suffer a torn read across two separate screen captures.
			ocText, _, ocCut := screenOf([]byte(plainForDig))
			digest = ocV2ScreenDigest(plainForDig, evalScreen)
			resp["text"] = ocText
			resp["cut"] = ocCut
			resp["digest"] = digest
			rd := convo.CheckDialogReady("opencode", evalScreen)
			if !rd.Ready {
				resp["screen_not_ready"] = true
				if rd.Reason != "" {
					resp["screen_not_ready_reason"] = rd.Reason
				}
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusOK, resp)
				return
			}
			s.countdowns.remember(digest, []byte(evalScreen))
			degradeReadonly := func(roReason string) {
				resp["approval_readonly"] = true
				resp["approval_readonly_reason"] = roReason
				resp["approval_summary"] = readonlyApprovalSummary{Complete: false, Source: "none"}
				s.recordV2ScreenFallback(sess.OwnerID, sess.HostID, sess.HostName, agent, roReason, evalScreen)
			}
			ocSID := normalizeRealSID(sid)
			if !ocSessionID.MatchString(ocSID) || strings.TrimSpace(logPath) == "" {
				degradeReadonly("missing_call_id")
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusOK, resp)
				return
			}
			snap, qerr := s.ocCallCheck(ctx, sess, logPath, ocSID, "")
			if qerr != nil || !snap.Found || (snap.Schema != "v25" && snap.Schema != "v1") {
				degradeReadonly("missing_call_id")
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusOK, resp)
				return
			}
			liveOK := false
			if sess.CurrentPersistence() == "herdr" {
				liveOK = s.verifyOpenCodeHerdrSessionLive(ctx, sess, socket, pane, ocSID, &snap)
			} else {
				liveOK = s.verifyOpenCodeTmuxSessionLive(ctx, sess, pane, ocSID, &convoProc{pid: pid, start: start, log: logPath, cwd: cwd, agent: "opencode"}, loc, &snap)
			}
			if !liveOK {
				degradeReadonly("missing_call_id")
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusOK, resp)
				return
			}
			ocMatch, _ := convo.ResolveOpenCodeCallV2(snap, evalScreen)
			switch ocMatch.Status {
			case convo.InstanceOK:
				if ocMatch.CallID == "" {
					degradeReadonly("missing_call_id")
					break
				}
				// Screen1 -> SQLite -> Screen2 focus-aware digest sandwich.
				afterOut, aerr2 := s.execConvoColorScreen(ctx, sess, pane, socket)
				if aerr2 != nil {
					resp["screen_not_ready"] = true
					resp["screen_not_ready_reason"] = "screen_changed"
					break
				}
				afterAnsi := strings.TrimRight(strings.ReplaceAll(string(afterOut), "\r\n", "\n"), " \t\n")
				afterPlain := strings.TrimRight(panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(afterAnsi), ""), " \t\n")
				if ocV2ScreenDigest(afterPlain, afterAnsi) != digest {
					resp["screen_not_ready"] = true
					resp["screen_not_ready_reason"] = "screen_changed"
					break
				}
				if rd.Menu != nil && rd.Menu.Kind == "opencode_horizontal" {
					afterRD := convo.CheckDialogReady("opencode", afterAnsi)
					if !sameMenuInitialFocus("opencode", rd, afterRD) {
						resp["screen_not_ready"] = true
						resp["screen_not_ready_reason"] = "screen_changed"
						break
					}
				}
				resp["instance_id"] = ocMatch.CallID
				resp["instance_status"] = convo.InstanceOK
				if ocMatch.Command != "" {
					resp["log_command"] = ocMatch.Command
				}
				if m, ok := convo.ParseChoiceMenuFor("opencode", evalScreen); ok && m.Kind == "opencode_horizontal" && m.Selected >= 0 && m.Selected < len(m.Options) {
					resp["focused_choice"] = m.Options[m.Selected].Target
				}
				if strings.Contains(evalScreen, "\x1b[") {
					resp["ansi_text"] = clipANSIScreen(evalScreen)
				}
			case convo.InstanceAmbiguous:
				degradeReadonly("ambiguous_call_id")
			default:
				degradeReadonly("missing_call_id")
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, resp)
			return
		}
		if agent == "claude" {
			if s.corraldNeedsOwnDraftUpdate(sess) {
				resp["own_draft_corrald_outdated"] = true
			}
			if s.corraldSemanticNeedsOwnDraftUpdate(sess) {
				resp["own_draft_corrald_sem_outdated"] = true
			}
		}
		rd := convo.CheckDialogReady(agent, string(shown))
		if !rd.Ready {
			resp["screen_not_ready"] = true
			if rd.Reason != "" {
				resp["screen_not_ready_reason"] = rd.Reason
			}
			if agent == "codex" {
				s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, resp)
			return
		}
		s.countdowns.remember(digest, shown)
		degradeReadonly := func(roReason string) {
			resp["approval_readonly"] = true
			resp["approval_readonly_reason"] = roReason
			resp["approval_summary"] = readonlyApprovalSummary{Complete: false, Source: "none"}
			s.recordV2ScreenFallback(sess.OwnerID, sess.HostID, sess.HostName, agent, roReason, string(shown))
		}
		if normalizeRealSID(sid) == "" || strings.TrimSpace(logPath) == "" {
			if pid > 0 && start > 0 {
				if trustInfo, ok := convo.ParseWorkspaceTrust(agent, string(shown)); ok {
					if agent == "codex" {
						s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
					}
					resp["waiting"] = true
					resp["prompt_kind"] = "agy_workspace_trust"
					resp["workspace_path"] = trustInfo.WorkspacePath
					resp["trust_digest"] = trustInfo.Digest
					resp["pid"] = pid
					resp["start"] = start
					resp["approval_readonly"] = false
					w.Header().Set("Cache-Control", "no-store")
					writeJSON(w, http.StatusOK, resp)
					return
				}
				if updInfo, ok := convo.ParseStartupUpdatePrompt(agent, string(shown)); ok {
					if agent == "codex" {
						s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
					}
					resp["waiting"] = true
					resp["prompt_kind"] = "startup_update"
					resp["update_title"] = updInfo.Title
					resp["update_digest"] = updInfo.Digest
					resp["pid"] = pid
					resp["start"] = start
					resp["approval_readonly"] = false
					w.Header().Set("Cache-Control", "no-store")
					writeJSON(w, http.StatusOK, resp)
					return
				}
			}
			if agent == "codex" {
				s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
			}
			degradeReadonly("missing_call_id")
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, resp)
			return
		}
		if agent == "codex" {
			cxMatch, _, ok := s.resolveCodexCallV2Expanded(ctx, sess, pane, logPath, string(shown))
			if !ok {
				s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
				degradeReadonly("missing_call_id")
			} else {
				switch cxMatch.Status {
				case convo.InstanceOK:
					if cxMatch.CallID != "" {
						if !s.confirmConvoScreenDigestUnchanged(ctx, sess, pane, socket, digest) {
							s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
							resp["screen_not_ready"] = true
							resp["screen_not_ready_reason"] = "screen_changed"
							break
						}
						s.codexScreens.remember(semScreenKey(sess.ID, pane, digest), codexPaneKey(sess.ID, pane), string(shown), cxMatch.CallID)
						resp["instance_id"] = cxMatch.CallID
						resp["instance_status"] = cxMatch.Status
						if cxMatch.Cmd != "" {
							resp["log_command"] = cxMatch.Cmd
						}
					} else {
						s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
						degradeReadonly("missing_call_id")
					}
				case convo.InstanceAmbiguous:
					s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
					degradeReadonly("ambiguous_call_id")
				default:
					s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
					degradeReadonly("missing_call_id")
				}
			}
		} else {
			if rd.Semantic == nil || rd.Semantic.TopClipped || strings.TrimSpace(rd.Semantic.AgentType) != "" {
				// Released subagent dialog ("· from the <type> agent") or
				// top-clipped prompt: never bind to a main-session tool_use
				// call; fail closed to terminal-only.
				degradeReadonly("missing_call_id")
			} else {
				match, rdEnriched, ok := s.resolveClaudeCallV2Expanded(ctx, sess, logPath, string(shown), joined)
				if !ok {
					degradeReadonly("missing_call_id")
				} else {
					switch match.Status {
					case convo.InstanceOK:
						if match.ID != "" {
							if !s.confirmConvoScreenDigestUnchanged(ctx, sess, pane, socket, digest) {
								resp["screen_not_ready"] = true
								resp["screen_not_ready_reason"] = "screen_changed"
								break
							}
							if rdEnriched.Semantic != nil {
								s.semScreens.remember(semScreenKey(sess.ID, pane, digest), semScreenEntry{
									sem:            rdEnriched.Semantic,
									screenText:     string(shown),
									instanceID:     match.ID,
									instanceStatus: convo.InstanceOK,
									toolName:       match.ToolName,
									toolInput:      match.ToolInput,
									toolCWD:        match.CWD,
									toolVersion:    match.Version,
									logPath:        logPath,
								})
								resp["prompt_kind"] = rdEnriched.Semantic.Kind
								resp["prompt_content_hash"] = rdEnriched.Semantic.ContentHash
								resp["prompt_state_hash"] = rdEnriched.Semantic.StateHash
							}
							resp["instance_id"] = match.ID
							resp["instance_status"] = convo.InstanceOK
							if kind, primary, desc := convo.ClaudeToolInputDisplay(match.ToolName, match.ToolInput); primary != "" {
								resp["log_tool_name"] = match.ToolName
								resp["log_command_kind"] = kind
								resp["log_command"] = primary
								if desc != "" {
									resp["log_description"] = desc
								}
							}
						} else {
							degradeReadonly("missing_call_id")
						}
					case convo.InstanceAmbiguous:
						degradeReadonly("ambiguous_call_id")
					default:
						degradeReadonly("missing_call_id")
					}
				}
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, resp)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) readClaudeInstanceLogTail(ctx context.Context, sess *term.Session, logPath string) ([]byte, bool) {
	return s.readClaudeInstanceLogTailBytes(ctx, sess, logPath, claudeInstanceTailBytes)
}

func (s *Server) readClaudeInstanceLogTailBytes(ctx context.Context, sess *term.Session, logPath string, tailBytes int) ([]byte, bool) {
	if strings.TrimSpace(logPath) == "" || sess == nil || sess.Client() == nil {
		return nil, false
	}
	if tailBytes <= 0 {
		tailBytes = claudeInstanceTailBytes
	}
	if tailBytes > claudeInstanceMaxTailBytes {
		tailBytes = claudeInstanceMaxTailBytes
	}
	tctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	// (The same window corrald checks the instance in before each key: a
	// question with previews can be one log line far longer than the 16 KiB
	// the conversation's tails read.)
	res, err := sshx.Exec(tctx, sess.Client(), claudeInstanceTailBytesCommand(logPath, tailBytes), tailBytes+64, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil || len(bytes.TrimSpace(res.Out)) == 0 {
		return nil, false
	}
	return res.Out, true
}

// screenOf: a screen as read (convoScreenCommand's output) as it is shown
// (without blank space at its end, its last maxScreenBytes), and the digest
// that names it: the SHA-256 of all of it as read, what blinks aside
// (steadyScreen), which the host computes again right before an answer's keys.
func screenOf(raw []byte) (text, digest string, cut bool) {
	sum := sha256.Sum256(steadyScreen(raw))
	text = strings.TrimRight(strings.ReplaceAll(string(raw), "\r\n", "\n"), " \t\n")
	if len(text) > maxScreenBytes {
		at := len(text) - maxScreenBytes
		for at < len(text) && !utf8.RuneStart(text[at]) {
			at++
		}
		text, cut = text[at:], true
	}
	return text, hex.EncodeToString(sum[:]), cut
}

var hexDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// gateRefused: what the gate of convoGatedCommand stopped (exit 9), or a
// text typed and its Enter held back (5): it waits for an answer; or Claude
// Code's input box not the conversation's (13–16, convo_view.go), or an
// indeterminate agent check before/after typing (24, 27): nothing opened there
// (or the agent cannot be verified), and a blind Escape would go to whatever
// currently has focus.
func gateRefused(err error) bool {
	var e *sshx.ExitError
	return errors.As(err, &e) && (e.Status == 9 || e.Status == 5 || e.Status == exitOwnerUnread || e.Status == exitCheckFailed || e.Status == exitCheckFailedTyped || (e.Status >= exitOwnerSubagent && e.Status <= exitOwnerLast))
}

// replyTextCheck validates a reply (a digest plus either 1–4 replyKeys or a
// single-line text normalized via normalizeSendText). Returns "" as the error
// code when accepted, or "text_invalid" / "text_too_long" / "bad_request".
func replyTextCheck(digest string, keys []string, text string) (string, string) {
	if !hexDigest.MatchString(digest) {
		return "", "bad_request"
	}
	switch {
	case text != "" && len(keys) == 0:
		if !utf8.ValidString(text) {
			return "", "text_invalid"
		}
		norm := normalizeSendText(text)
		if strings.TrimSpace(norm) == "" || strings.ContainsAny(norm, "\n\t") {
			return "", "text_invalid"
		}
		if utf8.RuneCountInString(norm) > maxReplyText {
			return "", "text_too_long"
		}
		return norm, ""
	case text == "" && validReplyKeys(keys):
		return "", ""
	}
	return "", "bad_request"
}

// replyOK: an answer is a digest and keys (of replyKeys, one to four) or a
// line of text (not both).
func replyOK(digest string, keys []string, text string) bool {
	_, code := replyTextCheck(digest, keys, text)
	return code == ""
}

// fillTextCheck normalizes and validates a text to paste into a prompt's row
// to write in (Fill): the screen answered a digest; one line, of 1 to
// maxFillText runes, not blank, no line break or tab after normalizeSendText
// (each would end the row, or be a key) — review508.
func fillTextCheck(digest, text string) (string, string) {
	if !hexDigest.MatchString(digest) {
		return "", "bad_request"
	}
	if !utf8.ValidString(text) {
		return "", "text_invalid"
	}
	norm := normalizeSendText(text)
	n := utf8.RuneCountInString(norm)
	if n < 1 || strings.TrimSpace(norm) == "" || strings.ContainsAny(norm, "\n\t") {
		return "", "text_invalid"
	}
	if n > maxFillText {
		return "", "text_too_long"
	}
	return norm, ""
}

// fillOK reports whether digest and text are accepted by fillTextCheck.
func fillOK(digest, text string) bool {
	_, code := fillTextCheck(digest, text)
	return code == ""
}

const maxFillText = 1000

// replyPress: an answer's keys (herdr's names) as the pane's kind takes them.
func replyPress(mode string, keys []string) []string {
	if mode == "herdr" {
		return keys
	}
	tmux := map[string]string{"shift+tab": "BTab", "backspace": "BSpace", "enter": "Enter", "esc": "Escape", "tab": "Tab", "space": "Space", "up": "Up", "down": "Down", "left": "Left", "right": "Right", "ctrl+e": "C-e", "ctrl+u": "C-u"}
	out := make([]string, len(keys))
	for i, k := range keys {
		if t, ok := tmux[k]; ok {
			out[i] = t
		} else {
			out[i] = k // (a digit)
		}
	}
	return out
}

// convoReplyKey: what answers to a pane take turns by — the pane itself,
// whichever of the person's connections to it they come by: a tmux pane's
// id is its server's (scoped by socket tag via tmuxPaneLockSocketTag), of that
// user on that host; a herdr pane's, its server's (its socket on that host).
func (s *Server) convoReplyKey(sess *term.Session, pane string) string {
	if sess.CurrentPersistence() == "tmux" {
		sockTag := tmuxPaneLockSocketTag("tmux", tmuxTargetOf(sess).SocketPath)
		return fmt.Sprintf("tmux\x00%d\x00%d\x00%s%s", sess.OwnerID, sess.HostID, pane, sockTag)
	}
	return fmt.Sprintf("herdr\x00%d\x00%d\x00%s\x00%s", sess.OwnerID, sess.HostID, s.herdrSocks.get(sess.ID), pane)
}

func validReplyKeys(keys []string) bool {
	if len(keys) == 0 || len(keys) > 9 {
		return false
	}
	hasDigit := false
	for _, k := range keys {
		if !replyKeys[k] {
			return false
		}
		if len(k) == 1 && k[0] >= '0' && k[0] <= '9' {
			hasDigit = true
		}
	}
	// Own-answer draft clear sequences (optional leading ctrl+e followed by 1+
	// ctrl+u, up to 9 keys) may not mix with other keys; standalone ctrl+e is
	// rejected because it has a different meaning in permission popups.
	if convo.KeysHaveOwnDraftClear(keys) {
		return convo.IsValidOwnDraftClearKeys(keys)
	}
	// Digit keys must be sent alone so they cannot be combined with navigation
	// or Enter in one request.
	if hasDigit {
		return len(keys) == 1
	}
	if len(keys) <= 4 {
		return true
	}
	// Sequences longer than 4 keys are permitted ONLY for single-direction
	// arrow navigation followed by enter (for menus with 5–9 choices).
	if keys[len(keys)-1] != "enter" {
		return false
	}
	dir := keys[0]
	if dir != "up" && dir != "down" {
		return false
	}
	for _, k := range keys[:len(keys)-1] {
		if k != dir {
			return false
		}
	}
	return true
}

func keysHasEnter(keys []string) bool {
	for _, k := range keys {
		if k == "enter" || k == "Enter" {
			return true
		}
	}
	return false
}

func keysHasSpace(keys []string) bool {
	for _, k := range keys {
		if k == "space" || k == "Space" {
			return true
		}
	}
	return false
}

func isReplyGate(gate string) bool {
	return strings.HasPrefix(gate, "reply:") ||
		strings.HasPrefix(gate, "replycd:") ||
		strings.HasPrefix(gate, "sem:") ||
		strings.HasPrefix(gate, "call:") ||
		strings.HasPrefix(gate, "creply:") ||
		strings.HasPrefix(gate, "preply:") ||
		strings.HasPrefix(gate, "oreply:") ||
		strings.HasPrefix(gate, "areplyv2:") ||
		strings.HasPrefix(gate, "areply:") ||
		strings.HasPrefix(gate, "dreply:")
}

// replyGateWithDigest replaces the digest (and drops any trailing :<hex> target)
// on a reply gate prefix (reply:, replycd:, creply:, preply:, areply:, dreply:).
func replyGateWithDigest(gate, digest string) string {
	if strings.HasPrefix(gate, "replycd:") {
		return "reply:" + digest
	}
	prefix, _, ok := strings.Cut(gate, ":")
	if !ok {
		return gate
	}
	return prefix + ":" + digest
}

// stripReplyGateTarget removes any trailing :<hex> menu target from a reply
// gate, returning "<prefix>:<digest>" (or "replycd:<masked>:<min>:<max>").
func stripReplyGateTarget(gate string) string {
	if masked, mn, mx, _, ok := parseReplyCDGate(gate); ok {
		return fmt.Sprintf("replycd:%s:%d:%d", masked, mn, mx)
	}
	prefix, rest, ok := strings.Cut(gate, ":")
	if !ok {
		return gate
	}
	dig, _, _ := strings.Cut(rest, ":")
	return prefix + ":" + dig
}

// replyMenuTargetForScreen validates that rawScreen still matches wantDigest
// and resolves the exact menu target (label + scope when present) that keys
// will confirm. Fail-closed for every Enter reply and single-digit reply
// ("1"-"9") across all agents: if the cursor option or target option cannot be
// read, or if wantChoice from the frontend disagrees with the backend target,
// refuses with 409 menu_unreadable without sending any keys.
func (s *Server) replyMenuTargetForScreen(agent string, rawScreen []byte, wantDigest string, keys []string, wantChoice string) (wantTarget, code, msg string, ok bool) {
	var cd *screenCountdowns
	if s != nil {
		cd = &s.countdowns
	}
	return replyMenuTargetForScreenWith(agent, rawScreen, wantDigest, keys, wantChoice, cd, nil)
}

func (s *Server) replyMenuTargetForPane(sessID, pane, agent string, rawScreen []byte, wantDigest string, keys []string, wantChoice, wantCallID, liveCallID string) (wantTarget, curDigest, code, msg string, ok bool) {
	var cd *screenCountdowns
	var codexResizeOK func(livePlain string) bool
	if s != nil {
		cd = &s.countdowns
		if agent == "codex" && sessID != "" && pane != "" && wantDigest != "" && wantCallID != "" && liveCallID != "" {
			key := semScreenKey(sessID, pane, wantDigest)
			codexResizeOK = func(livePlain string) bool {
				return s.codexScreens.matchesResize(key, livePlain, wantCallID, liveCallID)
			}
		}
	}
	_, curDigest, _ = screenOf(rawScreen)
	wantTarget, code, msg, ok = replyMenuTargetForScreenWith(agent, rawScreen, wantDigest, keys, wantChoice, cd, codexResizeOK)
	return wantTarget, curDigest, code, msg, ok
}

func replyMenuTargetForScreen(agent string, rawScreen []byte, wantDigest string, keys []string, wantChoice string) (wantTarget, code, msg string, ok bool) {
	return replyMenuTargetForScreenWith(agent, rawScreen, wantDigest, keys, wantChoice, nil, nil)
}

func replyMenuTargetForScreenWith(agent string, rawScreen []byte, wantDigest string, keys []string, wantChoice string, cd *screenCountdowns, codexResizeOK func(livePlain string) bool) (wantTarget, code, msg string, ok bool) {
	if agent == "devin" {
		target, c, m, matched := devinReplyMatchesScreen(rawScreen, wantDigest, keys)
		if !matched {
			return "", c, m, false
		}
		if keysHasEnter(keys) {
			if target == "" {
				return "", "menu_unreadable", convo.ErrMenuUnreadable.Error(), false
			}
			if strings.TrimSpace(wantChoice) != "" && !convo.MenuChoiceMatchesTarget(wantChoice, target) {
				return "", "menu_unreadable", convo.ErrMenuUnreadable.Error(), false
			}
		}
		return target, "", "", true
	}
	rawClean := strings.NewReplacer("\x00", "", "\r", "").Replace(string(rawScreen))
	plain := panelSGR.ReplaceAllString(rawClean, "")
	_, curDigest, _ := screenOf(rawScreen)
	if curDigest != wantDigest {
		matchedPlain := false
		if agent == "opencode" && strings.Contains(rawClean, "\x1b[") {
			plainTrimmed := strings.TrimRight(plain, " \t\n")
			_, plainDigest, _ := screenOf([]byte(plainTrimmed))
			matchedPlain = plainDigest == wantDigest
		}
		matchedCodexResize := agent == "codex" && codexResizeOK != nil && codexResizeOK(plain)
		if !matchedPlain && !matchedCodexResize && (agent != "claude" || cd == nil || !cd.matches(wantDigest, rawScreen, time.Now())) {
			return "", "screen_changed", "the screen changed; look again before answering", false
		}
	}
	if len(keys) == 0 {
		return "", "", "", true
	}
	if convo.KeysHaveDigit(keys) && !convo.IsMenuDigitKeys(keys) {
		return "", "bad_request", "digit keys must be sent alone", false
	}
	if convo.IsMenuDigitKeys(keys) {
		target, err := convo.ResolveMenuDigitTarget(agent, plain, keys, wantChoice)
		if err != nil || target == "" {
			return "", "menu_unreadable", convo.ErrMenuUnreadable.Error(), false
		}
		return target, "", "", true
	}
	if !keysHasEnter(keys) {
		return "", "", "", true
	}
	enterScreen := plain
	if agent == "opencode" || agent == "" {
		enterScreen = rawClean
	}
	target, err := convo.ResolveMenuEnterTarget(agent, enterScreen, keys, wantChoice)
	if err != nil || target == "" {
		if errors.Is(err, convo.ErrMenuChanged) {
			return "", "menu_changed", convo.ErrMenuChanged.Error(), false
		}
		return "", "menu_unreadable", convo.ErrMenuUnreadable.Error(), false
	}
	return target, "", "", true
}

// claudeInstanceTailBytes matches corrald's window for the same check
// (semLogTailBytes): a pending call found here is one it can verify.
const (
	claudeInstanceTailBytes = 512 << 10
	v2ExpandedLogTailBytes  = 4 << 20
)

var (
	convoScreenReReadMu   sync.RWMutex
	convoScreenReReadHook func(ctx context.Context, sess *term.Session, pane, socket string) ([]byte, error)
)

// confirmConvoScreenDigestUnchanged performs the Screen1 -> Log -> Screen2
// digest sandwich check so a stale screen capture is never paired with a
// newer tool call written after the first capture.
func (s *Server) confirmConvoScreenDigestUnchanged(ctx context.Context, sess *term.Session, pane, socket, wantDigest string) bool {
	return s.confirmConvoScreenDigestUnchangedFor(ctx, sess, pane, socket, wantDigest, "")
}

func (s *Server) confirmConvoScreenDigestUnchangedFor(ctx context.Context, sess *term.Session, pane, socket, wantDigest, agent string) bool {
	convoScreenReReadMu.RLock()
	hook := convoScreenReReadHook
	convoScreenReReadMu.RUnlock()
	if hook != nil {
		afterShown, err := hook(ctx, sess, pane, socket)
		if err != nil {
			return false
		}
		_, afterDigest, _ := screenOf(afterShown)
		return afterDigest == wantDigest
	}
	if sess == nil || sess.Client() == nil {
		return true
	}
	var afterShown []byte
	var err error
	if agent == "agy" && sess.CurrentPersistence() == "herdr" {
		afterShown, err = s.execAgyPlainScreen(ctx, sess, pane, socket)
	} else {
		afterShown, _, err = s.execConvoScreenJoined(ctx, sess, pane, socket, nil)
	}
	if err != nil {
		return false
	}
	_, afterDigest, _ := screenOf(afterShown)
	return afterDigest == wantDigest
}

// convoScreenDigestChangedFor re-reads the pane screen and reports true ONLY
// when the re-read succeeds and observes a different digest than wantDigest
// (e.g. a torn read where the dialog cleared while the transcript was read).
// Read errors or missing SSH clients return false so callers fail closed.
func (s *Server) convoScreenDigestChangedFor(ctx context.Context, sess *term.Session, pane, socket, wantDigest, agent string) bool {
	convoScreenReReadMu.RLock()
	hook := convoScreenReReadHook
	convoScreenReReadMu.RUnlock()
	if hook != nil {
		afterShown, err := hook(ctx, sess, pane, socket)
		if err != nil {
			return false
		}
		_, afterDigest, _ := screenOf(afterShown)
		return afterDigest != wantDigest
	}
	if sess == nil || sess.Client() == nil {
		return false
	}
	var afterShown []byte
	var err error
	if agent == "agy" && sess.CurrentPersistence() == "herdr" {
		afterShown, err = s.execAgyPlainScreen(ctx, sess, pane, socket)
	} else {
		afterShown, _, err = s.execConvoScreenJoined(ctx, sess, pane, socket, nil)
	}
	if err != nil {
		return false
	}
	_, afterDigest, _ := screenOf(afterShown)
	return afterDigest != wantDigest
}

// agySameProcHasRealBinding reports whether cached conversation or locate
// state for (sess, pane) now binds the same agy process (pid, start) to a real
// session ID and transcript log path.
func (s *Server) agySameProcHasRealBinding(sess *term.Session, pane string, pid, start int64) bool {
	if s == nil || sess == nil || pane == "" || pid <= 0 {
		return false
	}
	if st := s.peekConvoStateForPane(sess, pane); st != nil {
		st.mu.Lock()
		stAgent := canonicalAgentKind(st.agent)
		stLog := strings.TrimSpace(st.log)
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
			return false
		}
		if hasBind && bindCopy.PID > 0 {
			if bindCopy.PID != pid || (start > 0 && bindCopy.Start > 0 && bindCopy.Start != start) {
				return false
			}
			if stSID != "" && stLog != "" {
				return true
			}
		}
	}
	if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
		if (loc.agent == "" || canonicalAgentKind(loc.agent) == "agy") &&
			loc.pid == pid && (start <= 0 || loc.start <= 0 || loc.start == start) &&
			normalizeRealSID(loc.sid) != "" && strings.TrimSpace(loc.log) != "" {
			return true
		}
	}
	return false
}

// agySameProcLogForSID returns the transcript log path bound to (sess, pane)
// when cached conversation or locate state matches the same agy process
// (pid, start) and session ID wantSID.
func (s *Server) agySameProcLogForSID(sess *term.Session, pane, wantSID string, pid, start int64) string {
	wantSID = normalizeRealSID(wantSID)
	if s == nil || sess == nil || pane == "" || wantSID == "" || pid <= 0 {
		return ""
	}
	if st := s.peekConvoStateForPane(sess, pane); st != nil {
		st.mu.Lock()
		stAgent := canonicalAgentKind(st.agent)
		stLog := strings.TrimSpace(st.log)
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
			return ""
		}
		if hasBind && bindCopy.PID > 0 {
			if bindCopy.PID != pid || (start > 0 && bindCopy.Start > 0 && bindCopy.Start != start) {
				return ""
			}
			if stSID == wantSID && stLog != "" {
				return stLog
			}
		}
	}
	if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
		if (loc.agent == "" || canonicalAgentKind(loc.agent) == "agy") &&
			loc.pid == pid && (start <= 0 || loc.start <= 0 || loc.start == start) &&
			normalizeRealSID(loc.sid) == wantSID && strings.TrimSpace(loc.log) != "" {
			return strings.TrimSpace(loc.log)
		}
	}
	return ""
}

// waitAgyTurn1LogForSID refreshes pane binding on demand across
// agyLogFlushRetryDelays when Turn-1 agy already holds a real session ID (from
// presence/<uuid>.lock) but transcript_full.jsonl has not yet been created on
// disk when the first approval dialog renders.
func (s *Server) waitAgyTurn1LogForSID(ctx context.Context, sess *term.Session, pane, agySID string, pid, start int64) string {
	agySID = normalizeRealSID(agySID)
	if s == nil || sess == nil || sess.Client() == nil || pane == "" || agySID == "" || pid <= 0 {
		return ""
	}
	s.refreshAgyPaneBinding(ctx, sess, pane)
	if lp := s.agySameProcLogForSID(sess, pane, agySID, pid, start); lp != "" {
		return lp
	}
	for _, d := range agyLogFlushRetryDelaysSnapshot() {
		if d > 0 {
			tm := time.NewTimer(d)
			select {
			case <-ctx.Done():
				tm.Stop()
				return ""
			case <-tm.C:
			}
		}
		if ctx.Err() != nil {
			return ""
		}
		s.refreshAgyPaneBinding(ctx, sess, pane)
		if lp := s.agySameProcLogForSID(sess, pane, agySID, pid, start); lp != "" {
			return lp
		}
	}
	return ""
}

// waitAgyTurn1Rebind refreshes pane binding on demand across
// agyLogFlushRetryDelays when a brand-new Turn-1 agy dialog appears while
// the client still holds convoNoSession.
func (s *Server) waitAgyTurn1Rebind(ctx context.Context, sess *term.Session, pane string, pid, start int64) bool {
	if s == nil || sess == nil || sess.Client() == nil || pane == "" || pid <= 0 {
		return false
	}
	s.refreshAgyPaneBinding(ctx, sess, pane)
	if s.agySameProcHasRealBinding(sess, pane, pid, start) {
		return true
	}
	for _, d := range agyLogFlushRetryDelaysSnapshot() {
		if d > 0 {
			tm := time.NewTimer(d)
			select {
			case <-ctx.Done():
				tm.Stop()
				return false
			case <-tm.C:
			}
		}
		if ctx.Err() != nil {
			return false
		}
		s.refreshAgyPaneBinding(ctx, sess, pane)
		if s.agySameProcHasRealBinding(sess, pane, pid, start) {
			return true
		}
	}
	return false
}

// resolveAgyCallV2WithFlushRetry reads transcript_full.jsonl tail and binds to
// a ready agy dialog, retrying briefly (150ms + 300ms + 550ms) ONLY when the
// screen is already ready but PLANNER_RESPONSE has not yet flushed to disk.
// On multi-call turns where transcript-only resolution is ambiguous/not-found
// (or could suffer blind FIFO mis-ordering), consults read-only SQLite step
// statuses from conversations/<sid>.db.
func (s *Server) resolveAgyCallV2WithFlushRetry(ctx context.Context, sess *term.Session, sid, logPath, rawScreen string) (convo.AgyInstanceMatch, []byte) {
	scope := convo.AgyCallScope(sid, logPath)
	lastDBPlannerIdx := 0
	var cachedDBSteps *convo.AgyDBTurnSteps
	resolveWithOptionalDB := func(raw []byte) convo.AgyInstanceMatch {
		if plannerIdx, callCount := convo.LatestAgyPlannerStepIndex(raw); plannerIdx > 0 && callCount > 1 {
			if plannerIdx != lastDBPlannerIdx {
				cachedDBSteps = s.readAgyDBTurnSteps(ctx, sess, logPath, sid, plannerIdx)
				lastDBPlannerIdx = plannerIdx
			}
			match, _ := convo.ResolveAgyCallV2WithDB(raw, scope, rawScreen, cachedDBSteps)
			return match
		}
		match, _ := convo.ResolveAgyCallV2Scoped(raw, scope, rawScreen)
		return match
	}

	raw, ok := s.readAgyTranscriptTailBytes(ctx, sess, logPath)
	var match convo.AgyInstanceMatch
	if ok {
		match = resolveWithOptionalDB(raw)
		if match.Status != convo.InstanceNotFound {
			return match, raw
		}
	}
	for _, d := range agyLogFlushRetryDelaysSnapshot() {
		if d > 0 {
			tm := time.NewTimer(d)
			select {
			case <-ctx.Done():
				tm.Stop()
				return match, raw
			case <-tm.C:
			}
		}
		raw2, ok2 := s.readAgyTranscriptTailBytes(ctx, sess, logPath)
		if !ok2 {
			continue
		}
		raw = raw2
		match = resolveWithOptionalDB(raw)
		if match.Status != convo.InstanceNotFound {
			return match, raw
		}
	}
	return match, raw
}

func (s *Server) verifyAgyCallPendingV2(ctx context.Context, sess *term.Session, sid, logPath, wantCallID, rawScreen string, rawAgy []byte) (convo.AgyInstanceMatch, convo.DialogReadiness) {
	scope := convo.AgyCallScope(sid, logPath)
	if plannerIdx, callCount := convo.LatestAgyPlannerStepIndex(rawAgy); plannerIdx > 0 && callCount > 1 {
		if dbSteps := s.readAgyDBTurnSteps(ctx, sess, logPath, sid, plannerIdx); dbSteps != nil {
			return convo.VerifyAgyCallPendingV2WithDB(rawAgy, scope, wantCallID, rawScreen, dbSteps)
		}
	}
	return convo.VerifyAgyCallPendingV2Scoped(rawAgy, scope, wantCallID, rawScreen)
}

func agyLogCommandKind(toolName string) string {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "bash", "run_command":
		return "command"
	case "edit", "write", "multiedit", "edit_file", "write_file", "replace_file_content", "multi_replace_file_content", "read", "read_file":
		return "file"
	default:
		return ""
	}
}

func setAgyLogCommandFields(resp map[string]any, match convo.AgyInstanceMatch) {
	if match.ToolName != "" {
		resp["log_tool_name"] = match.ToolName
	}
	if match.CWD != "" {
		resp["log_cwd"] = match.CWD
	}
	if match.Description != "" {
		resp["log_description"] = match.Description
	}
	if match.BypassSandbox {
		resp["log_bypass_sandbox"] = true
	}
	if len(match.ToolInput) > 0 {
		resp["log_tool_input"] = match.ToolInput
	}
	if match.ToolInputTruncated {
		resp["log_tool_input_truncated"] = true
	}
	if len(match.Asks) > 0 {
		resp["log_asks"] = match.Asks
	}
	if match.QuestionCur > 0 {
		resp["log_question_cur"] = match.QuestionCur
	}
	if match.QuestionTotal > 0 {
		resp["log_question_total"] = match.QuestionTotal
	}
	if isQuestionToolName(match.ToolName) {
		return
	}
	if match.Command != "" {
		if kind := agyLogCommandKind(match.ToolName); kind != "" {
			resp["log_command"] = match.Command
			resp["log_command_kind"] = kind
		} else {
			resp["log_command"] = match.Command
		}
	}
}

func stripAgyDraftFromStepKey(step string) string {
	if idx := strings.Index(step, "|draft="); idx >= 0 {
		return step[:idx]
	}
	return step
}

func agyCompactDraftText(s string) string {
	return strings.Join(strings.Fields(s), "")
}

func (s *Server) resolveClaudeCallV2Expanded(ctx context.Context, sess *term.Session, logPath, rawScreen, joinedScreen string) (convo.ClaudeInstanceMatch, convo.DialogReadiness, bool) {
	raw, ok := s.readClaudeInstanceLogTailBytes(ctx, sess, logPath, claudeInstanceTailBytes)
	if !ok {
		return convo.ClaudeInstanceMatch{Status: convo.InstanceLogUnreadable}, convo.DialogReadiness{}, false
	}
	fullFromStart := len(raw) < claudeInstanceTailBytes
	match, rd, turnComplete := convo.ResolveClaudeCallV2WithMeta(raw, rawScreen, joinedScreen, fullFromStart)
	if !turnComplete && !fullFromStart {
		if expRaw, expOK := s.readClaudeInstanceLogTailBytes(ctx, sess, logPath, v2ExpandedLogTailBytes); expOK {
			expFull := len(expRaw) < v2ExpandedLogTailBytes
			match, rd, _ = convo.ResolveClaudeCallV2WithMeta(expRaw, rawScreen, joinedScreen, expFull)
		}
	}
	return match, rd, true
}

func (s *Server) resolveCodexCallV2Expanded(ctx context.Context, sess *term.Session, pane, logPath, rawScreen string) (convo.CodexInstanceMatch, convo.DialogReadiness, bool) {
	raw, ok := s.readCodexInstanceLogTailBytes(ctx, sess, pane, logPath, claudeInstanceTailBytes)
	if !ok {
		return convo.CodexInstanceMatch{Status: convo.InstanceLogUnreadable}, convo.DialogReadiness{}, false
	}
	fullFromStart := len(raw) < claudeInstanceTailBytes
	match, rd, turnComplete := convo.ResolveCodexCallV2WithMeta(raw, rawScreen, fullFromStart)
	if !turnComplete && !fullFromStart {
		if expRaw, expOK := s.readCodexInstanceLogTailBytes(ctx, sess, pane, logPath, v2ExpandedLogTailBytes); expOK {
			expFull := len(expRaw) < v2ExpandedLogTailBytes
			match, rd, _ = convo.ResolveCodexCallV2WithMeta(expRaw, rawScreen, expFull)
		}
	}
	return match, rd, true
}

func (s *Server) verifyClaudeCallV2Expanded(ctx context.Context, sess *term.Session, logPath, wantCallID, rawScreen, joinedScreen string) (convo.ClaudeInstanceCheck, convo.DialogReadiness, []byte, bool) {
	raw, ok := s.readClaudeInstanceLogTailBytes(ctx, sess, logPath, claudeInstanceTailBytes)
	if !ok {
		return convo.ClaudeInstanceCheck{Status: convo.InstanceLogUnreadable}, convo.DialogReadiness{}, nil, false
	}
	fullFromStart := len(raw) < claudeInstanceTailBytes
	chk, rd, turnComplete := convo.VerifyClaudeCallPendingV2WithMeta(raw, wantCallID, rawScreen, joinedScreen, fullFromStart)
	if !turnComplete && !fullFromStart {
		if expRaw, expOK := s.readClaudeInstanceLogTailBytes(ctx, sess, logPath, v2ExpandedLogTailBytes); expOK {
			expFull := len(expRaw) < v2ExpandedLogTailBytes
			chk, rd, _ = convo.VerifyClaudeCallPendingV2WithMeta(expRaw, wantCallID, rawScreen, joinedScreen, expFull)
			raw = expRaw
		}
	}
	return chk, rd, raw, true
}

func (s *Server) verifyCodexCallV2Expanded(ctx context.Context, sess *term.Session, pane, logPath, wantCallID, rawScreen string) (convo.CodexInstanceMatch, convo.DialogReadiness, []byte, bool) {
	raw, ok := s.readCodexInstanceLogTailBytes(ctx, sess, pane, logPath, claudeInstanceTailBytes)
	if !ok {
		return convo.CodexInstanceMatch{Status: convo.InstanceLogUnreadable}, convo.DialogReadiness{}, nil, false
	}
	fullFromStart := len(raw) < claudeInstanceTailBytes
	chk, rd, turnComplete := convo.VerifyCodexCallPendingV2WithMeta(raw, wantCallID, rawScreen, fullFromStart)
	if !turnComplete && !fullFromStart {
		if expRaw, expOK := s.readCodexInstanceLogTailBytes(ctx, sess, pane, logPath, v2ExpandedLogTailBytes); expOK {
			expFull := len(expRaw) < v2ExpandedLogTailBytes
			chk, rd, _ = convo.VerifyCodexCallPendingV2WithMeta(expRaw, wantCallID, rawScreen, expFull)
			raw = expRaw
		}
	}
	return chk, rd, raw, true
}

// claudeInstanceTailBytesCommand reads the last tailBytes of one Claude Code
// session log, given as an argument (never in the script), refusing symlinks.
func claudeInstanceTailBytesCommand(logPath string, tailBytes int) string {
	if tailBytes <= 0 {
		tailBytes = claudeInstanceTailBytes
	}
	return "sh -c " + sshx.QuoteShell(`[ -f "$1" ] && [ ! -L "$1" ] && [ ! -L "${1%/*}" ] && tail -c `+strconv.Itoa(tailBytes)+` "$1" 2>/dev/null; exit 0`) + " corral " + sshx.QuoteShell(logPath)
}

// logFileSnapshotCommand captures file identity (dev + inode), exact byte size
// (absolute offset), whether the byte immediately preceding size is '\n', and
// an optional prefix seed tail from ONE open file descriptor (FD 3) so stat
// and bytes always refer to the exact same inode even under concurrent rotation.
func logFileSnapshotCommand(logPath string, seedTailBytes int) string {
	if seedTailBytes < 0 {
		seedTailBytes = 0
	}
	script := `f=$1; seed=$2
[ -f "$f" ] && [ ! -L "$f" ] && [ ! -L "${f%/*}" ] || exit 0
exec 3< "$f" 2>/dev/null || exit 0
fdp=/dev/fd/3
[ -e "$fdp" ] || fdp=/proc/self/fd/3
meta=$(stat -L -c '%d %i %s' "$fdp" 2>/dev/null || stat -L -f '%d %i %z' "$fdp" 2>/dev/null) || exit 0
set -- $meta
[ $# -eq 3 ] || exit 0
dev=$1; ino=$2; sz=$3
prevnl=1
if [ "$sz" -gt 0 ]; then
  b=$(tail -c 1 "$fdp" 2>/dev/null | od -An -tu1 2>/dev/null | tr -d ' \t\r\n')
  [ "$b" = "10" ] && prevnl=1 || prevnl=0
fi
printf 'CORRAL_LOGSNAP\t%s\t%s\t%s\t%s\n' "$dev" "$ino" "$sz" "$prevnl"
if [ "$seed" -gt 0 ] && [ "$sz" -gt 0 ]; then
  tail -c "$seed" "$fdp" 2>/dev/null
fi
exit 0`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(logPath) + " " + strconv.Itoa(seedTailBytes)
}

// logFileReadSinceCommand opens the log ONCE on FD 3, verifies file identity
// (dev + inode), size >= offset, and (when offset > 0) that byte[offset-1] is
// '\n', then reads ONLY bytes strictly at or after offset up to maxBytes from
// that same open descriptor. Any mismatch prints CORRAL_LOGDELTA_FAIL.
func logFileReadSinceCommand(logPath, wantDev, wantInode string, offset int64, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = claudeInstanceTailBytes
	}
	script := `f=$1; wdev=$2; wino=$3; off=$4; lim=$5
[ -f "$f" ] && [ ! -L "$f" ] && [ ! -L "${f%/*}" ] || { printf 'CORRAL_LOGDELTA_FAIL\n'; exit 0; }
exec 3< "$f" 2>/dev/null || { printf 'CORRAL_LOGDELTA_FAIL\n'; exit 0; }
fdp=/dev/fd/3
[ -e "$fdp" ] || fdp=/proc/self/fd/3
meta=$(stat -L -c '%d %i %s' "$fdp" 2>/dev/null || stat -L -f '%d %i %z' "$fdp" 2>/dev/null) || { printf 'CORRAL_LOGDELTA_FAIL\n'; exit 0; }
set -- $meta
if [ $# -ne 3 ] || [ "$1" != "$wdev" ] || [ "$2" != "$wino" ] || [ "$3" -lt "$off" ]; then
  printf 'CORRAL_LOGDELTA_FAIL\n'
  exit 0
fi
sz=$3
if [ "$off" -gt 0 ]; then
  b=$(tail -c +"$off" "$fdp" 2>/dev/null | head -c 1 2>/dev/null | od -An -tu1 2>/dev/null | tr -d ' \t\r\n')
  if [ "$b" != "10" ]; then
    printf 'CORRAL_LOGDELTA_FAIL\n'
    exit 0
  fi
fi
printf 'CORRAL_LOGDELTA\t%s\n' "$sz"
if [ "$sz" -gt "$off" ]; then
  start=$((off + 1))
  tail -c +"$start" "$fdp" 2>/dev/null | head -c "$lim" 2>/dev/null
fi
exit 0`
	return "sh -c " + sshx.QuoteShell(script) + " corral " +
		sshx.QuoteShell(logPath) + " " +
		sshx.QuoteShell(wantDev) + " " +
		sshx.QuoteShell(wantInode) + " " +
		strconv.FormatInt(offset, 10) + " " +
		strconv.Itoa(maxBytes)
}

// semScreenKey: what a screen read is cached under. Two panes can show the
// same bytes for different prompts; only the pane that showed it may use it.
func semScreenKey(sessionID, pane, digest string) string {
	return sessionID + "\x00" + pane + "\x00" + digest
}

// replyDigitCheckPipe verifies on the remote host right before pressing a
// single digit key (1-9) on reply:/replycd: that the freshly re-read screen
// still renders a readable numbered choice menu with exactly one cursor row
// (not on Submit/Next or a free-text input row) and a unique printed option
// matching $_rd_digit. Mirrors corrald's pre-digit fail-closed check.
const replyDigitCheckPipe = `tr -d '\000\r' | LC_ALL=C awk -v want="$_rd_digit" '
function strip_ansi(s) {
  gsub(/\033\[[0-9;:]*m/, "", s)
  return s
}
function trim(s) {
  sub(/^[ \t]+/, "", s)
  sub(/[ \t]+$/, "", s)
  return s
}
function strip_edge(s) {
  sub(/^[ \t]*(\||│)[ \t]*/, "", s)
  sub(/[ \t]*(\||│)[ \t]*$/, "", s)
  return s
}
function has_cursor(s) {
  return (s ~ /^[ \t]*(\||│)*[ \t]*((↑|↓)[ \t]*)?(❯|›|>|▶|→|●|◉)/)
}
function is_submit_row(s,   t) {
  t = s
  sub(/^[ \t]*(\||│)*[ \t]*((↑|↓)[ \t]*)?(❯|›|>|▶|→|●|◉)?([ \t]*(↑|↓))?[ \t]*/, "", t)
  sub(/[ \t]*(\||│)?[ \t]*$/, "", t)
  t = tolower(t)
  return (t == "submit" || t == "submit all" || t == "next")
}
function is_agy_writein_or_amend(s,   t) {
  t = s
  sub(/^[ \t]*(\||│)*[ \t]*/, "", t)
  sub(/[ \t]*(\||│)?[ \t]*$/, "", t)
  if (tolower(t) == "your answer:") return 1
  if (t ~ /^(>|❯|›)([ \t].*)?$/ && get_num_row(s) == 0 && !is_submit_row(s)) return 1
  return 0
}
function get_num_row(s,   t) {
  t = s
  sub(/^[ \t]*(\||│)*[ \t]*((↑|↓)[ \t]*)?(❯|›|>|▶|→|●|◉)?([ \t]*(↑|↓))?[ \t]*/, "", t)
  if (t ~ /^[1-9][.)][ \t]+[^ \t]/) {
    return substr(t, 1, 1) + 0
  }
  return 0
}
function row_label(s,   t) {
  t = s
  sub(/^[ \t]*(\||│)*[ \t]*((↑|↓)[ \t]*)?(❯|›|>|▶|→|●|◉)?([ \t]*(↑|↓))?[ \t]*[1-9][.)][ \t]+/, "", t)
  sub(/[ \t]*(\||│)?[ \t]*$/, "", t)
  sub(/^\[[ xX✔✓]\][ \t]+/, "", t)
  return tolower(trim(t))
}
function is_chat_row(s) {
  return (row_label(s) == "chat about this")
}
function is_own_input(s,   t) {
  t = row_label(s)
  return (t ~ /^(type something|type your own|enter your own|tell (claude|codex|agy|devin|it) what to do differently|something else)/)
}
function is_footer_or_decor(s,   t, tl) {
  t = trim(s)
  if (t == "") return 1
  if (t ~ /^(\||│|╭|╮|╰|╯|─|━|┌|┐|└|┘|├|┤|═|-)+$/) return 1
  if (t ~ /^(─)+[ \t]+[0-9]+%.*(─)+$/) return 1
  tl = tolower(t)
  if (t ~ /^(●|◐|◑|◒|◓|○|◌|▸|►|▶)[ \t]+(\[[0-9:]+\]|.*(running|working|queued|in progress))/) return 1
  if (tolower(s) ~ /^([ \t]+●|[ \t]*(◐|◑|◒|◓|○|◌|▸|►|▶))[ \t]+agent\(([^)]+\)|[^)]*(\.\.\.|…)[ \t]*$)/) return 1
  if (tl ~ /^(·[ \t]*)?[0-9]+[ \t]+(background[ \t]+tasks?|task\(s\))/) return 1
  if (tl ~ /(^|[ \t]{2,})(auto|plan|default|accept-edits)[ \t]+·/) return 1
  if (tl ~ /(press up to edit queued messages|alt\+m to send immediately)/) return 1
  if (tl ~ /(esc|cancel|confirm|continue|navigate|select|skip|back|submit|amend|enter|tab|space to toggle|space toggle|arrow|notes|ctrl\+|shift\+tab|more line|more option|shortcuts|bypass permissions|accept-edits|accept edits|auto mode|plan mode)/) return 1
  if (t ~ /^(↑|↓|⏵|⏸)/) return 1
  return 0
}
{
  lines[NR] = strip_ansi($0)
}
END {
  n = NR
  while (n > 0 && trim(lines[n]) == "") n--
  if (n <= 0) exit 1

  end = n
  skipped = 0
  while (end > 0 && skipped < 36) {
    l = lines[end]
    if (is_agy_writein_or_amend(l)) exit 1
    if (get_num_row(l) > 0 || is_submit_row(l)) break
    if (is_footer_or_decor(l)) {
      end--
      skipped++
      continue
    }
    # Allow up to 3 wrapped continuation lines directly below the last numbered option
    found_prev_num = 0
    for (j = end - 1; j >= 1 && end - j <= 3; j--) {
      if (get_num_row(lines[j]) >= 2) {
        found_prev_num = 1
        break
      }
      if (trim(lines[j]) == "" || is_footer_or_decor(lines[j])) break
    }
    if (found_prev_num && skipped > 0) {
      end--
      skipped++
      continue
    }
    if (found_prev_num && l !~ /^[ \t]/ && lines[end - 1] ~ /[\/-][^ \t]*$/) {
      end--
      skipped++
      continue
    }
    break
  }
  if (end <= 0) exit 1
  if (get_num_row(lines[end]) <= 0 && !is_submit_row(lines[end])) exit 1

  rc = 0
  marked = 0
  cont = 0
  first_num = 0
  have_chat_last = 0
  for (i = end; i >= 1; i--) {
    l = lines[i]
    if (is_submit_row(l)) {
      if (rc == 0 || (rc == 1 && have_chat_last)) {
        rc++
        r_num[rc] = 0
        r_sub[rc] = 1
        r_sel[rc] = has_cursor(l)
        r_own[rc] = 0
        if (r_sel[rc]) marked++
        cont = 0
        continue
      }
      break
    }
    num = get_num_row(l)
    if (num > 0) {
      if (first_num > 0 && num != first_num - 1) {
        if (!(rc == 1 && have_chat_last && num < first_num)) break
      }
      first_num = num
      rc++
      r_num[rc] = num
      r_sub[rc] = 0
      r_sel[rc] = has_cursor(l)
      r_own[rc] = is_own_input(l)
      if (rc == 1 && is_chat_row(l)) have_chat_last = 1
      if (r_sel[rc]) marked++
      cont = 0
      continue
    }
    if (trim(l) == "" || trim(l) ~ /^(─|━|-|═)+$/) {
      cont++
      if (cont > 3) break
      continue
    }
    if (l ~ /\?[ \t]*$/ || l ~ /？[ \t]*$/) break
    cont++
    if (cont > 12) break
  }
  if (rc < 2 || marked != 1) exit 1

  want_ok = 0
  for (k = 1; k <= rc; k++) {
    if (r_sel[k] && (r_sub[k] || r_own[k])) exit 1
    if (!r_sub[k]) {
      num = r_num[k]
      if (seen[num]) exit 1
      seen[num] = 1
      if (num == want + 0) want_ok = 1
    }
  }
  if (!want_ok) exit 1
  exit 0
}'`
