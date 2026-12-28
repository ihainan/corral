package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

type herdrV2FinalRefusal struct {
	code   int
	reason string
	screen string
}

func (e *herdrV2FinalRefusal) Error() string {
	if e == nil || e.reason == "" {
		return "screen_changed"
	}
	return e.reason
}

// reconcileHerdrReplyProbe reconciles a live herdr Claude /proc probe against
// the gateway's per-pane locate cache and session alias history (Proof A mtime
// and Proof B persisted DB observation when herdr's agent_session lags behind
// /clear or /branch). Returns false when the pane's foreground Claude process
// is absent, ambiguous, or conflicts with an unproven herdr session ID.
func (s *Server) reconcileHerdrReplyProbe(ctx context.Context, sess *term.Session, socket, pane string, hp herdr.Pane, herdrSID string, probe herdrClaudeProbeResult) bool {
	if probe.noProc {
		return false
	}
	if probe.fgClaude == nil || probe.fgClaude.pid <= 0 || probe.fgClaude.start <= 0 {
		s.clearLocatedProcEverywhere(sess, pane, probe.scanAt)
		return false
	}
	fg := probe.fgClaude
	termID := sanitizeTermID(hp.TerminalID)
	s.locatedProcEverywhereWithBoot(sess, pane, fg.pid, fg.start, "claude", fg.sid, fg.log, termID, probe.bootID, probe.scanAt)
	if probe.fgClaudeCount > 1 {
		return false
	}
	if herdrSID != "" && fg.sid != "" && herdrSID != fg.sid {
		info := s.paneClaudeSession(sess, hp)
		if !info.has(herdrSID) {
			proven, _ := s.proveLaggingHerdrSID(ctx, sess, socket, pane, termID, herdrSID, probe)
			if !proven {
				return false
			}
			s.noteProvenAliasEverywhere(sess, pane, fg.pid, fg.start, herdrSID, termID, probe.bootID, probe.scanAt)
		}
	}
	return true
}

// probeHerdrV2AgentKind identifies an unlabeled herdr pane (hp.Agent == "")
// under CORRAL_SCREEN_MATCH_V2=on before any V1 path can run: first by live
// foreground Claude/Codex process identity (allowing untagged Codex panes),
// then by ready screen dialog shape.
func (s *Server) probeHerdrV2AgentKind(ctx context.Context, sess *term.Session, socket, pane string, hp herdr.Pane, full string) string {
	herdrSID := normalizeSessionID(agentSession(hp))
	if probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, herdrSID, claudeInstanceTailBytes); probed && !probe.noProc {
		if probe.fgClaude != nil && probe.fgClaude.pid > 0 && probe.fgClaude.start > 0 {
			return "claude"
		}
		if probe.fgClaudeNoSess != nil && probe.fgClaudeNoSess.pid > 0 && probe.fgClaudeNoSess.start > 0 {
			return "claude"
		}
		if canonicalAgentKind(probe.otherFGAgent) == "codex" && probe.otherFGPID > 0 && probe.otherFGStart > 0 {
			return "codex"
		}
		if canonicalAgentKind(probe.otherFGAgent) == "opencode" && probe.otherFGPID > 0 && probe.otherFGStart > 0 {
			return "opencode"
		}
		if canonicalAgentKind(probe.otherFGAgent) == "agy" && probe.otherFGPID > 0 && probe.otherFGStart > 0 {
			return "agy"
		}
	}
	if cxProc := s.codexFrontForHerdrPaneAllowUntagged(ctx, sess, socket, pane); cxProc != nil && cxProc.fg && cxProc.pid > 0 && cxProc.start > 0 {
		return "codex"
	}
	if convo.CheckDialogReady("claude", full).Ready {
		return "claude"
	}
	if convo.CheckDialogReady("codex", full).Ready {
		return "codex"
	}
	if convo.CheckDialogReady("opencode", full).Ready {
		return "opencode"
	}
	if convo.CheckDialogReady("agy", full).Ready {
		return "agy"
	}
	return ""
}

// ocPlainSteadyDigest strips NUL, CR, and ANSI SGR escapes WITHOUT trimming
// trailing blank lines, then computes the steadyScreen SHA-256 digest so it
// matches convoGatedCommand's `steady_pipe | sha256sum` bit-for-bit even on
// fixed-height tmux panes with trailing empty rows.
func ocPlainSteadyDigest(ansiOrRaw []byte) string {
	cleaned := strings.NewReplacer("\x00", "", "\r", "").Replace(string(ansiOrRaw))
	plain := panelSGR.ReplaceAllString(cleaned, "")
	_, dig, _ := screenOf([]byte(plain))
	return dig
}

// ocV2ScreenDigest computes the V2 digest for OpenCode screens by hashing the
// steady plain text together with the verified ANSI horizontal focus target
// (when present) so two frames with identical plain text but different ANSI
// button highlights never share a digest or collide in s.countdowns.
func ocV2ScreenDigest(plainFull, ansiScreen string) string {
	h := sha256.New()
	h.Write(steadyScreen([]byte(plainFull)))
	if ansiScreen != "" {
		if m, ok := convo.ParseChoiceMenuFor("opencode", ansiScreen); ok && m.Kind == "opencode_horizontal" && m.Selected >= 0 && m.Selected < len(m.Options) {
			h.Write([]byte("\x00ocfocus:"))
			h.Write([]byte(m.Options[m.Selected].Target))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func clipANSIScreen(ansiScreen string) string {
	if len(ansiScreen) <= maxScreenBytes {
		return ansiScreen
	}
	at := len(ansiScreen) - maxScreenBytes
	for at < len(ansiScreen) && !utf8.RuneStart(ansiScreen[at]) {
		at++
	}
	s := ansiScreen[at:]
	if nl := strings.IndexByte(s, '\n'); nl >= 0 && nl < 256 {
		// Drop any partial leading line/CSI escape fragment cleanly.
		s = s[nl+1:]
	}
	return s
}

// readHerdrOpenCodeANSI reads the OpenCode herdr pane preserving ANSI SGR
// escapes (required for opencode_horizontal focus detection) and computes the
// plain-text screen and steadyScreen digest matching apiHerdrScreen.
func readHerdrOpenCodeANSI(ctx context.Context, c *herdr.Client, pane string) (ansiScreen, plainFull, digest string, err error) {
	ansiRaw, aerr := c.ReadPaneANSI(ctx, pane, "visible", 0)
	if aerr == nil {
		ansiScreen = strings.TrimRight(strings.ReplaceAll(ansiRaw, "\r\n", "\n"), " \t\n")
		plainFull = strings.TrimRight(panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(ansiScreen), ""), " \t\n")
		sum := sha256.Sum256(steadyScreen([]byte(plainFull)))
		digest = hex.EncodeToString(sum[:])
		return ansiScreen, plainFull, digest, nil
	}
	full, _, dig, _, ferr := paneScreenFullFor(ctx, c, pane, false)
	if ferr != nil {
		return "", "", "", aerr
	}
	return full, full, dig, nil
}

// confirmHerdrOpenCodeScreenUnchanged performs the Screen1 -> SQLite -> Screen2
// sandwich check for OpenCode herdr panes, confirming both the focus-aware V2
// digest and (for opencode_horizontal) that ANSI button highlight did not shift.
func (s *Server) confirmHerdrOpenCodeScreenUnchanged(ctx context.Context, sess *term.Session, socket, pane, wantDigest string, wantRD convo.DialogReadiness) bool {
	vc, derr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
	if derr != nil {
		return false
	}
	afterAnsi, afterPlain, _, verr := readHerdrOpenCodeANSI(ctx, vc, pane)
	_ = vc.Close()
	if verr != nil || ocV2ScreenDigest(afterPlain, afterAnsi) != wantDigest {
		return false
	}
	if wantRD.Menu != nil && wantRD.Menu.Kind == "opencode_horizontal" {
		afterRD := convo.CheckDialogReady("opencode", afterAnsi)
		if !sameMenuInitialFocus("opencode", wantRD, afterRD) {
			return false
		}
	}
	return true
}

// verifyOpenCodeHerdrSessionLive requires positive foreground session proof
// that the live OpenCode pane on herdr is still showing wantSID (and has NOT
// switched in-place inside the same running process to an older or newer
// session). Fails closed when snap is nil/not-found, when a fresh herdr
// Snapshot cannot be read, on any conflicting metadata, or when NONE of the
// three positive proofs holds:
//  1. Fresh non-service herdr pane reports agent_session == wantSID; OR
//  2. Fresh pane terminal title "OC | <title>" uniquely matches wantSID in dir
//     (snap.Title == liveTitle && snap.TitleMatchCount == 1, no duplicate pane
//     title in liveSnap); OR
//  3. Sole-session-in-directory proof: no conflicting agent_session/title,
//     !contested (no second OpenCode pane in dir), snap.Dir != "",
//     snap.DirSessionCount == 1, len(snap.OtherOpenToolSIDs) == 0, and
//     snap.NewerSessionID == "".
func (s *Server) verifyOpenCodeHerdrSessionLive(ctx context.Context, sess *term.Session, socket, pane, wantSID string, snap *convo.OpenCodeCallCheckSnapshot) bool {
	wantSID = normalizeRealSID(wantSID)
	if s == nil || sess == nil || pane == "" || !ocSessionID.MatchString(wantSID) {
		return false
	}
	if snap == nil || !snap.Found || (snap.Schema != "v25" && snap.Schema != "v1") || snap.SessionID != wantSID {
		return false
	}
	if socket == "" || sess.Client() == nil {
		return false
	}
	hc, derr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
	if derr != nil {
		return false
	}
	liveSnap, serr := hc.Snapshot(ctx)
	_ = hc.Close()
	if serr != nil || liveSnap == nil {
		return false
	}
	liveHP, hasLiveHP := herdrPaneSnapshot(liveSnap, pane)
	if !hasLiveHP {
		return false
	}
	if curHP, ok := s.herdrSocks.paneOf(sess.ID, pane); ok {
		if curSID := normalizeRealSID(agentSession(curHP)); curSID != "" && curSID != wantSID {
			return false
		}
	}
	if ag := canonicalAgentKind(liveHP.Agent); ag != "" && ag != "opencode" {
		return false
	}
	hpSID := normalizeRealSID(agentSession(liveHP))
	if hpSID != "" && hpSID != wantSID {
		return false
	}
	liveTitle, hasLiveTitle := ocTitleFromPane(liveHP.Title)
	if hasLiveTitle && snap.Title != "" && liveTitle != snap.Title {
		return false
	}
	isService := false
	if st := s.peekConvoStateForPane(sess, pane); st != nil {
		st.mu.Lock()
		stSID := normalizeRealSID(st.sid)
		if stSID == "" && st.bind != nil {
			stSID = normalizeRealSID(st.bind.Session)
		}
		if st.ocService {
			isService = true
		}
		st.mu.Unlock()
		if stSID != "" && stSID != wantSID {
			return false
		}
	}
	if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
		if loc.agent != "" && loc.agent != "opencode" {
			return false
		}
		if locSID := normalizeRealSID(loc.sid); locSID != "" && locSID != wantSID {
			return false
		}
	}

	// Proof 1: Fresh non-service herdr pane explicitly pins agent_session == wantSID.
	if !isService && hpSID == wantSID {
		return true
	}

	// Proof 2: Fresh unique "OC | <title>" in the pane matches snap.Title uniquely in dir.
	if uniqueTitle, ok := ocPaneTitleFromHerdrSnap(liveSnap, pane, snap.Dir); ok &&
		snap.Title != "" && uniqueTitle == snap.Title && snap.TitleMatchCount == 1 {
		return true
	}

	// Proof 3: Sole non-archived top-level session in snap.Dir, uncontested, with
	// no other session holding an open tool part.
	if snap.Dir != "" && snap.DirSessionCount == 1 && len(snap.OtherOpenToolSIDs) == 0 && snap.NewerSessionID == "" {
		contested := s.ocContested.isOpen(strconv.FormatInt(sess.HostID, 10) + "\x00" + snap.Dir)
		if !contested {
			seenPanes := map[string]bool{pane: true}
			for _, list := range [][]herdr.Pane{liveSnap.Agents, liveSnap.Panes} {
				for _, p := range list {
					if p.ID == "" || seenPanes[p.ID] {
						continue
					}
					seenPanes[p.ID] = true
					if merged, ok := herdrPaneSnapshot(liveSnap, p.ID); ok {
						p = merged
					}
					if canonicalAgentKind(p.Agent) != "opencode" {
						continue
					}
					if pCwd := p.WorkCwd(); pCwd == snap.Dir || pCwd == "" {
						contested = true
						break
					}
				}
				if contested {
					break
				}
			}
		}
		if !contested {
			return true
		}
	}
	return false
}

// verifyOpenCodeTmuxSessionLive requires positive foreground session proof for
// a tmux OpenCode pane: either a live unique "OC | <title>" matching wantSID in
// dir, or the sole-session-in-directory proof (uncontested, DirSessionCount==1,
// no other open tool sessions). Fails closed whenever snap is nil/not-found.
func (s *Server) verifyOpenCodeTmuxSessionLive(ctx context.Context, sess *term.Session, pane, wantSID string, front *convoProc, l convoLocated, snap *convo.OpenCodeCallCheckSnapshot) bool {
	wantSID = normalizeRealSID(wantSID)
	if s == nil || sess == nil || !ocSessionID.MatchString(wantSID) {
		return false
	}
	if snap == nil || !snap.Found || (snap.Schema != "v25" && snap.Schema != "v1") || snap.SessionID != wantSID {
		return false
	}
	liveTitle, hasLiveTitle := s.ocPaneTitleWithHerdrSnap(sess, pane, snap.Dir, l, nil)
	if hasLiveTitle && snap.Title != "" && liveTitle != snap.Title {
		return false
	}
	// Proof 2: Unique "OC | <title>" matches wantSID in snap.Dir.
	if hasLiveTitle && snap.Title != "" && liveTitle == snap.Title && snap.TitleMatchCount == 1 {
		return true
	}
	// Proof 3: Sole session in snap.Dir, uncontested, no other open tool sessions.
	if snap.Dir != "" && snap.DirSessionCount == 1 && len(snap.OtherOpenToolSIDs) == 0 && snap.NewerSessionID == "" {
		contested := s.ocContested.isOpen(strconv.FormatInt(sess.HostID, 10) + "\x00" + snap.Dir)
		if !contested && front != nil {
			for _, q := range l.procs {
				if q.agent == "opencode" && q.pid != front.pid && q.cwd == snap.Dir && (q.log == "" || front.log == "" || q.log == front.log) {
					contested = true
					break
				}
			}
		}
		if !contested {
			return true
		}
	}
	return false
}

// resolveOpenCodeHerdrBinding extracts the verified OpenCode session ID,
// opencode.db path, and bound process identity for (sess, pane) from cached
// conversation/locate state, failing closed on missing or conflicting evidence.
func (s *Server) resolveOpenCodeHerdrBinding(sess *term.Session, pane string, hp herdr.Pane) (sid, dbPath string, pid, start int64, ok bool) {
	if s == nil || sess == nil || pane == "" {
		return "", "", 0, 0, false
	}
	st := s.peekConvoStateForPane(sess, pane)
	if st == nil {
		return "", "", 0, 0, false
	}
	st.mu.Lock()
	stAgent := st.agent
	stReason := st.reason
	stSID := normalizeRealSID(st.sid)
	stLog := strings.TrimSpace(st.log)
	var bindCopy convoBind
	hasBind := st.bind != nil
	if hasBind {
		bindCopy = *st.bind
		if stSID == "" {
			stSID = normalizeRealSID(bindCopy.Session)
		}
	}
	var ocSchema string
	if oc, isOC := st.parser.(*convo.OpenCode); isOC && oc != nil {
		ocSchema = oc.Schema()
	}
	st.mu.Unlock()

	if !hasBind || (ocSchema != "v25" && ocSchema != "v1") {
		return "", "", 0, 0, false
	}
	if (stAgent != "" && stAgent != "opencode") || (bindCopy.Agent != "" && bindCopy.Agent != "opencode") {
		return "", "", 0, 0, false
	}
	if stReason != "" && stReason != convoNoLog {
		return "", "", 0, 0, false
	}
	hpSID := normalizeRealSID(agentSession(hp))
	if stSID != "" && hpSID != "" && stSID != hpSID {
		return "", "", 0, 0, false
	}
	sid = stSID
	if sid == "" {
		sid = hpSID
	}
	if !ocSessionID.MatchString(sid) {
		return "", "", 0, 0, false
	}
	dbPath = stLog
	if dbPath == "" {
		if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc && loc.agent == "opencode" {
			dbPath = strings.TrimSpace(loc.log)
		}
	}
	if dbPath == "" {
		return "", "", 0, 0, false
	}
	return sid, dbPath, bindCopy.PID, bindCopy.Start, true
}

// confirmHerdrScreenDigestUnchanged performs the Screen1 -> Log -> Screen2
// digest sandwich check on herdr panes so a stale screen is never paired with
// a newer tool call written after the first screen capture.
func (s *Server) confirmHerdrScreenDigestUnchanged(ctx context.Context, sess *term.Session, socket, pane, wantDigest string) bool {
	return s.confirmHerdrScreenDigestUnchangedFor(ctx, sess, socket, pane, wantDigest, false)
}

func (s *Server) confirmHerdrScreenDigestUnchangedFor(ctx context.Context, sess *term.Session, socket, pane, wantDigest string, agy bool) bool {
	if vc, derr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second); derr == nil {
		_, _, afterDigest, _, verr := paneScreenFullFor(ctx, vc, pane, agy)
		_ = vc.Close()
		return verr == nil && afterDigest == wantDigest
	}
	return false
}

// herdrScreenDigestChangedFor re-reads the herdr pane screen and reports true
// ONLY when the re-read succeeds and observes a different digest than
// wantDigest (e.g. a torn read where the dialog cleared while reading logs).
// Dial or read errors return false so callers fail closed.
func (s *Server) herdrScreenDigestChangedFor(ctx context.Context, sess *term.Session, socket, pane, wantDigest string, agy bool) bool {
	if sess == nil {
		return false
	}
	if vc, derr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second); derr == nil {
		_, _, afterDigest, _, verr := paneScreenFullFor(ctx, vc, pane, agy)
		_ = vc.Close()
		return verr == nil && afterDigest != wantDigest
	}
	return false
}

// populateHerdrScreenV2 handles CORRAL_SCREEN_MATCH_V2=on call-ID binding and
// fail-closed readonly degradation for Claude Code and Codex in apiHerdrScreen.
func (s *Server) populateHerdrScreenV2(
	ctx context.Context,
	sess *term.Session,
	socket, pane, agentKind string,
	hp herdr.Pane,
	full, text, digest string,
	resp map[string]any,
) {
	if agentKind == "claude" {
		if s.corraldNeedsOwnDraftUpdate(sess) {
			resp["own_draft_corrald_outdated"] = true
		}
		if s.corraldSemanticNeedsOwnDraftUpdate(sess) {
			resp["own_draft_corrald_sem_outdated"] = true
		}
	}
	if agentKind == "agy" {
		agySID, _, _, agyPID, agyStart, _ := s.resolveAgyHerdrBinding(sess, pane, hp)
		if agySID == "" && sess != nil && sess.Client() != nil {
			s.refreshAgyPaneBinding(ctx, sess, pane)
			agySID, _, _, agyPID, agyStart, _ = s.resolveAgyHerdrBinding(sess, pane, hp)
		}
		if (agySID == "" || agyPID <= 0 || agyStart <= 0) && sess != nil {
			if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc && loc.agent == "agy" {
				if agySID == "" {
					agySID = normalizeRealSID(loc.sid)
				}
				if agyPID <= 0 && loc.pid > 0 {
					agyPID = loc.pid
				}
				if agyStart <= 0 && loc.start > 0 {
					agyStart = loc.start
				}
			}
		}
		if (agyPID <= 0 || agyStart <= 0) && sess != nil && sess.Client() != nil && socket != "" {
			if probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, "", 64); probed && !probe.noProc && canonicalAgentKind(probe.otherFGAgent) == "agy" {
				if probe.otherFGPID > 0 {
					agyPID = probe.otherFGPID
				}
				if probe.otherFGStart > 0 {
					agyStart = probe.otherFGStart
				}
			}
		}
		if agyPID <= 0 && sess != nil && socket != "" {
			if pi := s.herdrPaneProcessInfo(ctx, sess, socket, pane); pi != nil {
				for _, pe := range pi.ForegroundProcesses {
					if isAgyProcessEntry(pe) && pe.PID > 0 {
						agyPID = int64(pe.PID)
						break
					}
				}
			}
		}
		if agySID != "" {
			resp["session"] = agySID
		} else {
			resp["session"] = convoNoSession
		}
		if agyPID > 0 {
			resp["pid"] = agyPID
		}
		if agyStart > 0 {
			resp["start"] = agyStart
		}
	}
	rd := convo.CheckDialogReady(agentKind, full)
	if !rd.Ready {
		if agentKind == "agy" {
			paneCols := s.agyPaneCols(sess, pane)
			plainFull := sgr.ReplaceAllString(full, "")
			topView := ""
			if rd.Reason == "agy_subagent_view" {
				topView = agySubagentBlockerCode(plainFull)
			} else if tv := agyTopLevelBlocker(plainFull); tv == "subagent_detail" || tv == "transcript_view" {
				topView = tv
			}
			if topView != "" {
				resp["approval_readonly"] = true
				resp["approval_readonly_reason"] = topView
				resp["approval_summary"] = readonlyApprovalSummary{Complete: false, Source: "none"}
				if (topView == "subagent_detail" || topView == "transcript_view") && agyEscPanelSafe([]byte(full), paneCols) {
					resp["screen_digest"] = agyScreenDigest16([]byte(full))
				}
				return
			}
		}
		if agentKind == "agy" && (rd.Reason == "agy_amend_active" || rd.Reason == "agy_expanded_view") {
			roReason := strings.TrimPrefix(rd.Reason, "agy_")
			resp["approval_readonly"] = true
			resp["approval_readonly_reason"] = roReason
			emptySummary := readonlyApprovalSummary{Complete: false, Source: "none"}
			agySID, agyLog, agyCWD, bindPID, bindStart, ok := s.resolveAgyHerdrBinding(sess, pane, hp)
			if !ok {
				resp["approval_summary"] = emptySummary
				s.recordV2ScreenFallback(sess.OwnerID, sess.HostID, sess.HostName, agentKind, roReason, full)
				return
			}
			agyTranscriptHookMu.RLock()
			hasAgyLogHook := agyTranscriptTailHook != nil
			agyTranscriptHookMu.RUnlock()
			notifyTimingMu.RLock()
			hasProbeHook := herdrReplyProbeHook != nil
			notifyTimingMu.RUnlock()
			if hasProbeHook || !hasAgyLogHook {
				probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, agySID, 64)
				if !probed {
					s.convoRelocNow(sess, pane)
					resp["approval_summary"] = emptySummary
					s.recordV2ScreenFallback(sess.OwnerID, sess.HostID, sess.HostName, agentKind, roReason, full)
					return
				}
				if !probe.noProc {
					mismatch := probe.fgClaude != nil ||
						probe.fgClaudeNoSess != nil ||
						canonicalAgentKind(probe.otherFGAgent) != "agy" ||
						probe.otherFGPID <= 0 ||
						bindPID <= 0 ||
						probe.otherFGPID != bindPID ||
						(bindStart > 0 && probe.otherFGStart > 0 && probe.otherFGStart != bindStart)
					if mismatch {
						s.clearLocatedProcEverywhere(sess, pane, probe.scanAt)
						s.convoRelocNow(sess, pane)
						resp["approval_summary"] = emptySummary
						s.recordV2ScreenFallback(sess.OwnerID, sess.HostID, sess.HostName, agentKind, roReason, full)
						return
					}
				}
			}
			resp["approval_summary"] = s.readAgyReadonlySummary(ctx, sess, pane, agyLog, agySID, agyCWD, hp.TerminalID)
			s.recordV2ScreenFallback(sess.OwnerID, sess.HostID, sess.HostName, agentKind, roReason, full)
			return
		}
		if agentKind == "agy" {
			if sd, _, _, okSurvey := agyDetectFeedbackSurveyFromRaw([]byte(full), s.agyPaneCols(sess, pane)); okSurvey {
				resp["waiting"] = false
				resp["proactive_feedback"] = true
				resp["survey_digest"] = sd
				return
			}
		}
		resp["screen_not_ready"] = true
		if rd.Reason != "" {
			resp["screen_not_ready_reason"] = rd.Reason
		}
		if agentKind == "codex" {
			s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
		}
		return
	}
	s.countdowns.remember(digest, []byte(full))
	degradeReadonly := func(roReason string) {
		resp["approval_readonly"] = true
		resp["approval_readonly_reason"] = roReason
		resp["approval_summary"] = readonlyApprovalSummary{Complete: false, Source: "none"}
		s.recordV2ScreenFallback(sess.OwnerID, sess.HostID, sess.HostName, agentKind, roReason, full)
	}

	if agentKind == "agy" {
		if convo.IsAgyWorkspaceTrustDialog(rd) {
			if trustInfo, ok := convo.ParseAgyWorkspaceTrust(full); ok {
				resp["waiting"] = true
				resp["prompt_kind"] = "agy_workspace_trust"
				resp["workspace_path"] = trustInfo.WorkspacePath
				resp["trust_digest"] = trustInfo.Digest
				resp["approval_readonly"] = false
				return
			}
			resp["approval_readonly"] = true
			resp["approval_readonly_reason"] = "workspace_trust"
			resp["approval_summary"] = readonlyApprovalSummary{Complete: false, Source: "none"}
			return
		}
		agySID, agyLog, agyCWD, bindPID, bindStart, ok := s.resolveAgyHerdrBinding(sess, pane, hp)
		if !ok && sess != nil && sess.Client() != nil {
			s.refreshAgyPaneBinding(ctx, sess, pane)
			agySID, agyLog, agyCWD, bindPID, bindStart, ok = s.resolveAgyHerdrBinding(sess, pane, hp)
			if !ok {
			retryBind:
				for _, d := range agyLogFlushRetryDelaysSnapshot() {
					if d > 0 {
						tm := time.NewTimer(d)
						select {
						case <-ctx.Done():
							tm.Stop()
							break retryBind
						case <-tm.C:
						}
					}
					if ctx.Err() != nil {
						break
					}
					s.refreshAgyPaneBinding(ctx, sess, pane)
					agySID, agyLog, agyCWD, bindPID, bindStart, ok = s.resolveAgyHerdrBinding(sess, pane, hp)
					if ok {
						break
					}
				}
			}
		}
		degradeAgyReadonly := func(roReason string, rawLog []byte) {
			resp["approval_readonly"] = true
			resp["approval_readonly_reason"] = roReason
			resp["approval_summary"] = s.agySummaryFromBytesOrRead(ctx, sess, pane, agyLog, agySID, agyCWD, hp.TerminalID, rawLog)
			s.recordV2ScreenFallback(sess.OwnerID, sess.HostID, sess.HostName, agentKind, roReason, full)
		}
		if !ok {
			degradeAgyReadonly("missing_call_id", nil)
			return
		}
		agyTranscriptHookMu.RLock()
		hasAgyLogHook := agyTranscriptTailHook != nil
		agyTranscriptHookMu.RUnlock()
		notifyTimingMu.RLock()
		hasProbeHook := herdrReplyProbeHook != nil
		notifyTimingMu.RUnlock()
		if hasProbeHook || !hasAgyLogHook {
			probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, agySID, 64)
			if !probed {
				s.convoRelocNow(sess, pane)
				degradeReadonly("missing_call_id")
				return
			}
			if !probe.noProc {
				mismatch := probe.fgClaude != nil ||
					probe.fgClaudeNoSess != nil ||
					canonicalAgentKind(probe.otherFGAgent) != "agy" ||
					probe.otherFGPID <= 0 ||
					bindPID <= 0 ||
					probe.otherFGPID != bindPID ||
					(bindStart > 0 && probe.otherFGStart > 0 && probe.otherFGStart != bindStart)
				if mismatch {
					s.clearLocatedProcEverywhere(sess, pane, probe.scanAt)
					s.convoRelocNow(sess, pane)
					degradeReadonly("missing_call_id")
					return
				}
			}
		}
		agyMatch, rawLog := s.resolveAgyCallV2WithFlushRetry(ctx, sess, agySID, agyLog, full)
		switch agyMatch.Status {
		case convo.InstanceOK:
			if agyMatch.CallID == "" {
				degradeAgyReadonly("missing_call_id", rawLog)
				return
			}
			if !s.confirmHerdrScreenDigestUnchangedFor(ctx, sess, socket, pane, digest, true) {
				resp["screen_not_ready"] = true
				resp["screen_not_ready_reason"] = "screen_changed"
				return
			}
			resp["instance_id"] = agyMatch.CallID
			resp["instance_status"] = convo.InstanceOK
			setAgyLogCommandFields(resp, agyMatch)
			if warn := convo.ExtractAgySecurityWarning(full); warn != "" {
				resp["security_warning"] = warn
			}
		case convo.InstanceAmbiguous:
			degradeAgyReadonly("ambiguous_call_id", rawLog)
		default:
			if s.herdrScreenDigestChangedFor(ctx, sess, socket, pane, digest, true) {
				resp["screen_not_ready"] = true
				resp["screen_not_ready_reason"] = "screen_changed"
				return
			}
			degradeAgyReadonly("missing_call_id", rawLog)
		}
		return
	}

	if agentKind == "opencode" {
		if s.shouldRefuseOpenCodeHerdrReplyWithIdentity(sess, pane, readonlyApprovalIdentity{
			SID:        agentSession(hp),
			TerminalID: hp.TerminalID,
		}) {
			degradeReadonly("missing_call_id")
			return
		}
		ocSID, ocDB, _, _, ok := s.resolveOpenCodeHerdrBinding(sess, pane, hp)
		if !ok {
			degradeReadonly("missing_call_id")
			return
		}
		snap, qerr := s.ocCallCheck(ctx, sess, ocDB, ocSID, "")
		if qerr != nil || !snap.Found || (snap.Schema != "v25" && snap.Schema != "v1") {
			degradeReadonly("missing_call_id")
			return
		}
		if !s.verifyOpenCodeHerdrSessionLive(ctx, sess, socket, pane, ocSID, &snap) {
			degradeReadonly("missing_call_id")
			return
		}
		ocMatch, _ := convo.ResolveOpenCodeCallV2(snap, full)
		switch ocMatch.Status {
		case convo.InstanceOK:
			if ocMatch.CallID == "" {
				degradeReadonly("missing_call_id")
				return
			}
			if !s.confirmHerdrOpenCodeScreenUnchanged(ctx, sess, socket, pane, digest, rd) {
				resp["screen_not_ready"] = true
				resp["screen_not_ready_reason"] = "screen_changed"
				return
			}
			resp["instance_id"] = ocMatch.CallID
			resp["instance_status"] = convo.InstanceOK
			if ocMatch.Command != "" {
				resp["log_command"] = ocMatch.Command
			}
		case convo.InstanceAmbiguous:
			degradeReadonly("ambiguous_call_id")
		default:
			degradeReadonly("missing_call_id")
		}
		return
	}

	if agentKind == "codex" {
		codexInstanceLogMu.RLock()
		hasHook := codexInstanceLogHook != nil
		hasFrontHook := codexFrontHook != nil
		codexInstanceLogMu.RUnlock()

		var cxProc *convoProc
		if strings.TrimSpace(hp.Agent) == "" {
			cxProc = s.codexFrontForHerdrPaneAllowUntagged(ctx, sess, socket, pane)
		} else {
			cxProc = s.codexFrontForHerdrPane(ctx, sess, socket, pane)
		}
		trustInfo, isTrust := convo.ParseWorkspaceTrust("codex", full)
		updInfo, isUpd := convo.ParseStartupUpdatePrompt("codex", full)
		codexHasActiveLog := cxProc != nil && normalizeRealSID(cxProc.sid) != "" && strings.TrimSpace(cxProc.log) != ""
		if (isTrust || isUpd) && !codexHasActiveLog {
			var fgPID, fgStart int64
			var fgSID string
			if cxProc != nil && cxProc.fg && cxProc.pid > 0 && cxProc.start > 0 {
				fgPID, fgStart, fgSID = cxProc.pid, cxProc.start, normalizeRealSID(cxProc.sid)
			} else if sess != nil && socket != "" {
				if probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, "", 64); probed && !probe.noProc &&
					probe.fgClaude == nil && probe.fgClaudeNoSess == nil &&
					canonicalAgentKind(probe.otherFGAgent) == "codex" && probe.otherFGPID > 0 && probe.otherFGStart > 0 {
					fgPID, fgStart = probe.otherFGPID, probe.otherFGStart
				}
			}
			s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
			if fgPID > 0 && fgStart > 0 {
				resp["waiting"] = true
				resp["pid"] = fgPID
				resp["start"] = fgStart
				if fgSID != "" {
					resp["session"] = fgSID
				} else {
					resp["session"] = convoNoSession
				}
				resp["approval_readonly"] = false
				if isTrust {
					resp["prompt_kind"] = "agy_workspace_trust"
					resp["workspace_path"] = trustInfo.WorkspacePath
					resp["trust_digest"] = trustInfo.Digest
				} else {
					resp["prompt_kind"] = "startup_update"
					resp["update_title"] = updInfo.Title
					resp["update_digest"] = updInfo.Digest
				}
				return
			}
			degradeReadonly("missing_call_id")
			return
		}
		cxLog := ""
		cxSID := ""
		if !hasHook || hasFrontHook {
			if cxProc == nil || !cxProc.fg || cxProc.pid <= 0 || cxProc.start <= 0 {
				s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
				degradeReadonly("missing_call_id")
				return
			}
			cxLog = strings.TrimSpace(cxProc.log)
			cxSID = normalizeRealSID(cxProc.sid)
		} else {
			if cxProc != nil {
				cxLog = strings.TrimSpace(cxProc.log)
				cxSID = normalizeRealSID(cxProc.sid)
			}
			if cxSID == "" {
				cxSID = normalizeRealSID(agentSession(hp))
			}
		}
		if cxSID == "" || (cxLog == "" && !hasHook) {
			s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
			degradeReadonly("missing_call_id")
			return
		}
		cxMatch, _, ok := s.resolveCodexCallV2Expanded(ctx, sess, pane, cxLog, full)
		if !ok {
			s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
			degradeReadonly("missing_call_id")
			return
		}
		switch cxMatch.Status {
		case convo.InstanceOK:
			if cxMatch.CallID == "" {
				s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
				degradeReadonly("missing_call_id")
				return
			}
			if !s.confirmHerdrScreenDigestUnchanged(ctx, sess, socket, pane, digest) {
				s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
				resp["screen_not_ready"] = true
				resp["screen_not_ready_reason"] = "screen_changed"
				return
			}
			s.codexScreens.remember(semScreenKey(sess.ID, pane, digest), codexPaneKey(sess.ID, pane), full, cxMatch.CallID)
			resp["instance_id"] = cxMatch.CallID
			resp["instance_status"] = cxMatch.Status
			if cxMatch.Cmd != "" {
				resp["log_command"] = cxMatch.Cmd
			}
		case convo.InstanceAmbiguous:
			s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
			degradeReadonly("ambiguous_call_id")
		default:
			s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
			degradeReadonly("missing_call_id")
		}
		return
	}

	// Claude Code on herdr.
	// Startup workspace trust / startup update prompts only exist BEFORE an
	// active conversation log has turns; once a bound session has a non-empty
	// log file, any trust/update-looking screen text must fail closed through
	// normal v2 call_id resolution (degrading to missing_call_id).
	if trustInfo, isTrust := convo.ParseWorkspaceTrust("claude", full); isTrust {
		herdrSID := normalizeSessionID(agentSession(hp))
		if probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, herdrSID, 64); probed && !probe.noProc && probe.fgClaudeCount <= 1 && probe.otherFGAgent == "" {
			fgProc := probe.fgClaude
			if fgProc == nil {
				fgProc = probe.fgClaudeNoSess
			}
			hasActiveLog := fgProc != nil && normalizeRealSID(fgProc.sid) != "" && strings.TrimSpace(fgProc.log) != "" && (probe.logOK || probe.logSize > 0)
			if fgProc != nil && fgProc.fg && fgProc.pid > 0 && fgProc.start > 0 && !hasActiveLog {
				resp["waiting"] = true
				resp["prompt_kind"] = "agy_workspace_trust"
				resp["workspace_path"] = trustInfo.WorkspacePath
				resp["trust_digest"] = trustInfo.Digest
				resp["pid"] = fgProc.pid
				resp["start"] = fgProc.start
				if realSID := normalizeRealSID(fgProc.sid); realSID != "" {
					resp["session"] = realSID
				} else {
					resp["session"] = convoNoSession
				}
				resp["approval_readonly"] = false
				return
			}
		}
		degradeReadonly("missing_call_id")
		return
	}
	if updInfo, isUpd := convo.ParseStartupUpdatePrompt("claude", full); isUpd {
		herdrSID := normalizeSessionID(agentSession(hp))
		if probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, herdrSID, 64); probed && !probe.noProc && probe.fgClaudeCount <= 1 && probe.otherFGAgent == "" {
			fgProc := probe.fgClaude
			if fgProc == nil {
				fgProc = probe.fgClaudeNoSess
			}
			hasActiveLog := fgProc != nil && normalizeRealSID(fgProc.sid) != "" && strings.TrimSpace(fgProc.log) != "" && (probe.logOK || probe.logSize > 0)
			if fgProc != nil && fgProc.fg && fgProc.pid > 0 && fgProc.start > 0 && !hasActiveLog {
				resp["waiting"] = true
				resp["prompt_kind"] = "startup_update"
				resp["update_title"] = updInfo.Title
				resp["update_digest"] = updInfo.Digest
				resp["pid"] = fgProc.pid
				resp["start"] = fgProc.start
				if realSID := normalizeRealSID(fgProc.sid); realSID != "" {
					resp["session"] = realSID
				} else {
					resp["session"] = convoNoSession
				}
				resp["approval_readonly"] = false
				return
			}
		}
		degradeReadonly("missing_call_id")
		return
	}
	if rd.Semantic == nil || rd.Semantic.TopClipped || strings.TrimSpace(rd.Semantic.AgentType) != "" {
		// Released subagent dialog ("· from the <type> agent") or top-clipped
		// prompt: never bind to a main-session tool_use call; fail closed.
		degradeReadonly("missing_call_id")
		return
	}
	if hp.ID == "" {
		hp.ID = pane
	}
	herdrSID := normalizeSessionID(agentSession(hp))
	notifyTimingMu.RLock()
	hasLogHook := alertInstanceLogHook != nil
	hasProbeHook := herdrReplyProbeHook != nil
	notifyTimingMu.RUnlock()

	var probe herdrClaudeProbeResult
	probed := false
	if hasProbeHook || !hasLogHook {
		probe, probed = s.runHerdrClaudeProbe(ctx, sess, socket, pane, herdrSID, claudeInstanceTailBytes)
	}
	var sid, logPath string
	var raw []byte
	var rawOK bool
	var logSize int64
	if hasProbeHook || !hasLogHook {
		if !probed || !s.reconcileHerdrReplyProbe(ctx, sess, socket, pane, hp, herdrSID, probe) {
			degradeReadonly("missing_call_id")
			return
		}
		sid = normalizeRealSID(probe.fgClaude.sid)
		logPath = strings.TrimSpace(probe.fgClaude.log)
		if probe.logOK && logPath != "" {
			raw, rawOK, logSize = probe.logBytes, true, probe.logSize
		}
	} else {
		sid = normalizeRealSID(herdrSID)
		hpForResolve := hp
		hpForResolve.Agent = "claude"
		var conflict string
		logPath, conflict = s.resolveClaudeLogForPane(sess, sess.ID, hpForResolve)
		if conflict != "" {
			degradeReadonly("missing_call_id")
			return
		}
	}
	if sid == "" || logPath == "" {
		degradeReadonly("missing_call_id")
		return
	}
	if !rawOK {
		raw, rawOK = s.readClaudeLogTailForAlert(ctx, sess, logPath)
	}
	if !rawOK {
		degradeReadonly("missing_call_id")
		return
	}
	fullFromStart := len(raw) < claudeInstanceTailBytes && (logSize == 0 || logSize < int64(claudeInstanceTailBytes))
	match, rdEnriched, turnComplete := convo.ResolveClaudeCallV2WithMeta(raw, full, text, fullFromStart)
	if (!turnComplete && !fullFromStart) || (match.Status == convo.InstanceNotFound && (logSize > int64(claudeInstanceTailBytes) || len(raw) >= claudeInstanceTailBytes)) {
		usedTail := v2ExpandedLogTailBytes
		if logSize > int64(usedTail) {
			usedTail = s.expandedClaudeTailSize(sess, pane, logPath, logSize)
		}
		if expRaw, expOK := s.readClaudeLogTailBytesForAlert(ctx, sess, logPath, usedTail); expOK {
			expFull := len(expRaw) < usedTail && (logSize == 0 || logSize < int64(usedTail))
			match, rdEnriched, _ = convo.ResolveClaudeCallV2WithMeta(expRaw, full, text, expFull)
		}
	}
	switch match.Status {
	case convo.InstanceOK:
		if match.ID == "" {
			degradeReadonly("missing_call_id")
			return
		}
		if !s.confirmHerdrScreenDigestUnchanged(ctx, sess, socket, pane, digest) {
			resp["screen_not_ready"] = true
			resp["screen_not_ready_reason"] = "screen_changed"
			return
		}
		if rdEnriched.Semantic != nil {
			s.semScreens.remember(semScreenKey(sess.ID, pane, digest), semScreenEntry{
				sem:            rdEnriched.Semantic,
				screenText:     full,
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
	case convo.InstanceAmbiguous:
		degradeReadonly("ambiguous_call_id")
	default:
		degradeReadonly("missing_call_id")
	}
}

// replyToPaneV2 executes POST /api/sessions/{id}/herdr/panes/{pane}/reply when
// CORRAL_SCREEN_MATCH_V2=on for Claude Code and Codex under the gateway's
// convoReplyKey mutex (lock) and convoTurnKey turn.
func (s *Server) replyToPaneV2(
	w http.ResponseWriter,
	r *http.Request,
	ctx context.Context,
	sess *term.Session,
	socket, pane, agentKind string,
	hp herdr.Pane,
	digest, fullShown, shown, shownDigest string,
	shownCut bool,
	keys []string,
	text, wantChoice, reqInstID string,
	typer *herdr.Client,
	lock *paneReply,
	release func(),
	turnPtr *func(),
	refStage *string,
	refKeysSent *int,
	refReason *string,
	refScreenText *string,
) {
	screen := map[string]any{"text": shown, "digest": shownDigest, "cut": shownCut}
	if reqInstID == "" {
		*refReason = "missing_call_id"
		writeApprovalTerminalOnly(w)
		return
	}
	if text == "" && convo.KeysHaveDigit(keys) && !convo.IsMenuDigitKeys(keys) {
		writeErrorExtra(w, http.StatusBadRequest, "bad_request", "digit keys must be sent alone", screen)
		return
	}
	if text == "" && convo.KeysHaveOwnDraftClear(keys) && !convo.IsValidOwnDraftClearKeys(keys) {
		writeErrorExtra(w, http.StatusBadRequest, "bad_request", "invalid draft clear key sequence", screen)
		return
	}
	if text == "" && convo.KeysHaveOwnDraftClear(keys) && s.corraldNeedsOwnDraftUpdate(sess) {
		writeHerdrReplyRefusal(w, &herdrReplyRefusal{
			status: http.StatusConflict,
			code:   "cannot_verify",
			detail: "own_draft_corrald_outdated",
			msgEn:  "The corrald agent on this host is outdated; update it to edit drafts here, or edit in the terminal.",
			msgZh:  "这台主机上的组件版本较旧，更新后才能在这里修改草稿；现在可以在终端里修改",
		})
		return
	}

	// Clicked-screen anchor: check per-agent cache first, then s.countdowns.
	// If neither holds the clicked screen AND the live screen digest differs
	// from the client's digest, refuse unconditionally (even when choice != "")
	// so stepWant and menuWant are never synthesized from a mutated screen.
	clickedScreen := ""
	if agentKind == "claude" {
		if semEntry, ok := s.semScreens.get(semScreenKey(sess.ID, pane, digest)); ok && semEntry.screenText != "" {
			clickedScreen = semEntry.screenText
		}
	} else if agentKind == "codex" {
		if cxEntry, ok := s.codexScreens.getAt(semScreenKey(sess.ID, pane, digest), time.Now()); ok && cxEntry.screen != "" {
			clickedScreen = cxEntry.screen
		}
	}
	if clickedScreen == "" {
		if rawScr, ok := s.countdowns.screenForDigest(digest); ok {
			clickedScreen = rawScr
		}
	}
	if clickedScreen == "" && shownDigest != digest {
		*refReason = "screen_changed"
		writeErrorExtra(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering", screen)
		return
	}
	if clickedScreen != "" {
		if crd := convo.CheckDialogReady(agentKind, clickedScreen); !crd.Ready {
			*refReason = "screen_not_ready"
			writeErrorExtra(w, http.StatusConflict, "screen_not_ready", "the dialog on screen is not ready; look again before answering", screen)
			return
		}
	}

	rd := convo.CheckDialogReady(agentKind, fullShown)
	if !rd.Ready {
		*refReason = "screen_not_ready"
		writeErrorExtra(w, http.StatusConflict, "screen_not_ready", "the dialog on screen is not ready; look again before answering", screen)
		return
	}
	if text != "" {
		if agentKind == "opencode" {
			// P1-06: Never paste free text and press Enter while an OpenCode
			// choice menu is focused (the menu ignores pasted text and Enter
			// would submit the currently highlighted option).
			*refReason = "menu_changed"
			writeErrorExtra(w, http.StatusConflict, "menu_changed", "free-text input is not supported while an OpenCode choice menu is focused; select an option or answer in the terminal", screen)
			return
		}
		if convo.ClassifyDialogKind(agentKind, rd) != convo.V2DialogQuestion {
			*refReason = "menu_unreadable"
			writeErrorExtra(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error(), screen)
			return
		}
		if agentKind == "claude" && (rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic)) {
			*refReason = "menu_changed"
			writeErrorExtra(w, http.StatusConflict, "menu_changed", "cursor is not on the custom input row; look again before answering", screen)
			return
		}
		if agentKind == "agy" {
			if !(rd.AgyWriteInActive || (rd.Menu != nil && rd.Menu.Kind == "agy_ask_writein")) {
				*refReason = "menu_changed"
				writeErrorExtra(w, http.StatusConflict, "menu_changed", "free-text input is only supported while Write-in (Your answer:) is open; select an option or answer in the terminal", screen)
				return
			}
			if rd.Menu == nil || strings.TrimSpace(rd.Menu.OwnDraft) != "" {
				*refReason = "state_changed"
				writeErrorExtra(w, http.StatusConflict, "state_changed", "Your answer: already contains a draft in the terminal; clear or submit it in the terminal", screen)
				return
			}
		}
	}
	if text == "" && convo.KeysHaveOwnDraftClear(keys) && (rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic)) {
		*refReason = "state_changed"
		writeErrorExtra(w, http.StatusConflict, "state_changed", "cursor is not on the custom input row; look again before answering", screen)
		return
	}

	var (
		agentSID            string
		logPath             string
		procPID             int64
		procStart           int64
		toolName            string
		receiptCmd          string
		codexCellID         string
		ocBeforeTimeUpdated int64
		claudeTailSize      = claudeInstanceTailBytes
		allowUntagged       = strings.TrimSpace(hp.Agent) == ""
	)

	if agentKind == "opencode" {
		ocSID, ocDB, bindPID, bindStart, ok := s.resolveOpenCodeHerdrBinding(sess, pane, hp)
		if !ok {
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, ocSID, 64)
		if !probed {
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		if !probe.noProc {
			if probe.fgClaude != nil || probe.fgClaudeNoSess != nil || canonicalAgentKind(probe.otherFGAgent) != "opencode" || probe.otherFGPID <= 0 {
				*refReason = "missing_call_id"
				writeApprovalTerminalOnly(w)
				return
			}
			procPID = probe.otherFGPID
			procStart = probe.otherFGStart
		} else {
			procPID = bindPID
			procStart = bindStart
		}
		if s.shouldRefuseOpenCodeHerdrReplyWithIdentity(sess, pane, readonlyApprovalIdentity{
			SID:        ocSID,
			PID:        procPID,
			Start:      procStart,
			TerminalID: hp.TerminalID,
		}) {
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		agentSID = ocSID
		logPath = ocDB
		snap, qerr := s.ocCallCheck(ctx, sess, logPath, agentSID, reqInstID)
		if qerr != nil || !snap.Found || (snap.Schema != "v25" && snap.Schema != "v1") {
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		if !s.verifyOpenCodeHerdrSessionLive(ctx, sess, socket, pane, agentSID, &snap) {
			*refReason = "agent_changed"
			writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this OpenCode session")
			return
		}
		ocChk, _ := convo.VerifyOpenCodeCallPendingV2(snap, reqInstID, fullShown)
		switch ocChk.Status {
		case convo.InstanceOK:
			toolName = ocChk.ToolName
			if ocChk.Command != "" && !isQuestionToolName(ocChk.ToolName) {
				receiptCmd = ocChk.Command
			}
			ocBeforeTimeUpdated = ocChk.TimeUpdated
		case convo.InstanceAnswered:
			writeErrorExtra(w, http.StatusConflict, "already_answered", "this prompt was already answered", screen)
			return
		case convo.InstanceSuperseded:
			writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
			return
		case convo.InstanceAmbiguous:
			*refReason = "ambiguous_call_id"
			writeApprovalTerminalOnly(w)
			return
		default:
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
	} else if agentKind == "agy" {
		agySID, agyLog, _, bindPID, bindStart, ok := s.resolveAgyHerdrBinding(sess, pane, hp)
		if !ok && sess != nil && sess.Client() != nil {
			s.refreshAgyPaneBinding(ctx, sess, pane)
			agySID, agyLog, _, bindPID, bindStart, ok = s.resolveAgyHerdrBinding(sess, pane, hp)
		}
		if !ok {
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		agyTranscriptHookMu.RLock()
		hasAgyLogHook := agyTranscriptTailHook != nil
		agyTranscriptHookMu.RUnlock()
		notifyTimingMu.RLock()
		hasProbeHook := herdrReplyProbeHook != nil
		notifyTimingMu.RUnlock()
		if hasProbeHook || !hasAgyLogHook {
			probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, agySID, 64)
			if !probed {
				*refReason = "missing_call_id"
				writeApprovalTerminalOnly(w)
				return
			}
			if !probe.noProc {
				if probe.fgClaude != nil || probe.fgClaudeNoSess != nil || canonicalAgentKind(probe.otherFGAgent) != "agy" || probe.otherFGPID <= 0 {
					s.clearLocatedProcEverywhere(sess, pane, probe.scanAt)
					s.convoRelocNow(sess, pane)
					*refReason = "missing_call_id"
					writeApprovalTerminalOnly(w)
					return
				}
				if bindPID <= 0 {
					s.clearLocatedProcEverywhere(sess, pane, probe.scanAt)
					s.convoRelocNow(sess, pane)
					*refReason = "missing_call_id"
					writeApprovalTerminalOnly(w)
					return
				}
				if probe.otherFGPID != bindPID || (bindStart > 0 && probe.otherFGStart > 0 && probe.otherFGStart != bindStart) {
					s.clearLocatedProcEverywhere(sess, pane, probe.scanAt)
					s.convoRelocNow(sess, pane)
					*refReason = "instance_changed"
					writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
					return
				}
				procPID = probe.otherFGPID
				procStart = probe.otherFGStart
			} else {
				procPID = bindPID
				procStart = bindStart
			}
		} else {
			procPID = bindPID
			procStart = bindStart
		}
		agentSID = agySID
		logPath = agyLog
		rawAgy, okAgy := s.readAgyTranscriptTailBytes(ctx, sess, logPath)
		if !okAgy {
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		agyChk, _ := convo.VerifyAgyCallPendingV2Scoped(rawAgy, convo.AgyCallScope(agentSID, logPath), reqInstID, fullShown)
		switch agyChk.Status {
		case convo.InstanceOK:
			toolName = agyChk.ToolName
			if agyChk.Command != "" && !isQuestionToolName(agyChk.ToolName) {
				receiptCmd = agyChk.Command
			}
		case convo.InstanceAnswered:
			writeErrorExtra(w, http.StatusConflict, "already_answered", "this prompt was already answered", screen)
			return
		case convo.InstanceSuperseded:
			writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
			return
		case convo.InstanceAmbiguous:
			*refReason = "ambiguous_call_id"
			writeApprovalTerminalOnly(w)
			return
		default:
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
	} else if agentKind == "claude" {
		if rd.Semantic == nil || rd.Semantic.TopClipped || strings.TrimSpace(rd.Semantic.AgentType) != "" {
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		if hp.ID == "" {
			hp.ID = pane
		}
		herdrSID := normalizeSessionID(agentSession(hp))
		notifyTimingMu.RLock()
		hasLogHook := alertInstanceLogHook != nil
		hasProbeHook := herdrReplyProbeHook != nil
		notifyTimingMu.RUnlock()

		var probe herdrClaudeProbeResult
		probed := false
		if hasProbeHook || !hasLogHook {
			probe, probed = s.runHerdrClaudeProbe(ctx, sess, socket, pane, herdrSID, claudeInstanceTailBytes)
		}
		var raw []byte
		var rawOK bool
		var logSize int64
		if hasProbeHook || !hasLogHook {
			if !probed || !s.reconcileHerdrReplyProbe(ctx, sess, socket, pane, hp, herdrSID, probe) {
				*refReason = "missing_call_id"
				writeApprovalTerminalOnly(w)
				return
			}
			procPID = probe.fgClaude.pid
			procStart = probe.fgClaude.start
			agentSID = normalizeRealSID(probe.fgClaude.sid)
			logPath = strings.TrimSpace(probe.fgClaude.log)
			if probe.logOK && logPath != "" {
				raw, rawOK, logSize = probe.logBytes, true, probe.logSize
			}
		} else {
			agentSID = normalizeRealSID(herdrSID)
			hpForResolve := hp
			hpForResolve.Agent = "claude"
			var conflict string
			logPath, conflict = s.resolveClaudeLogForPane(sess, sess.ID, hpForResolve)
			if conflict != "" {
				*refReason = "missing_call_id"
				writeApprovalTerminalOnly(w)
				return
			}
		}
		if agentSID == "" || logPath == "" {
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		if !rawOK {
			raw, rawOK = s.readClaudeLogTailForAlert(ctx, sess, logPath)
		}
		if !rawOK {
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		fullFromStart := len(raw) < claudeInstanceTailBytes && (logSize == 0 || logSize < int64(claudeInstanceTailBytes))
		chk, _, turnComplete := convo.VerifyClaudeCallPendingV2WithMeta(raw, reqInstID, fullShown, "", fullFromStart)
		if (!turnComplete && !fullFromStart) || (chk.Status == convo.InstanceNotFound && (logSize > int64(claudeInstanceTailBytes) || len(raw) >= claudeInstanceTailBytes)) {
			claudeTailSize = v2ExpandedLogTailBytes
			if logSize > int64(claudeTailSize) {
				claudeTailSize = s.expandedClaudeTailSize(sess, pane, logPath, logSize)
			}
			if expRaw, expOK := s.readClaudeLogTailBytesForAlert(ctx, sess, logPath, claudeTailSize); expOK {
				expFull := len(expRaw) < claudeTailSize && (logSize == 0 || logSize < int64(claudeTailSize))
				chk, _, _ = convo.VerifyClaudeCallPendingV2WithMeta(expRaw, reqInstID, fullShown, "", expFull)
			}
		}
		if chk.Status == convo.InstanceNotFound {
			notifyTimingMu.RLock()
			delay := claudeNotFoundRetryDelay
			notifyTimingMu.RUnlock()
			if delay > 0 {
				t := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					t.Stop()
				case <-t.C:
				}
			}
			if ctx.Err() == nil {
				if retryRaw, retryOK := s.readClaudeLogTailBytesForAlert(ctx, sess, logPath, claudeTailSize); retryOK {
					retryFull := len(retryRaw) < claudeTailSize && (logSize == 0 || logSize < int64(claudeTailSize))
					chk, _, _ = convo.VerifyClaudeCallPendingV2WithMeta(retryRaw, reqInstID, fullShown, "", retryFull)
				}
			}
		}
		switch chk.Status {
		case convo.InstanceOK:
			toolName = chk.ToolName
			if len(chk.ToolInput) > 0 && !isQuestionToolName(chk.ToolName) {
				if kind, primary, _ := convo.ClaudeToolInputDisplay(chk.ToolName, chk.ToolInput); kind == "run" && primary != "" {
					receiptCmd = primary
				}
			}
		case convo.InstanceAnswered:
			writeErrorExtra(w, http.StatusConflict, "already_answered", "this prompt was already answered", screen)
			return
		case convo.InstanceSuperseded:
			writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
			return
		case convo.InstanceAmbiguous:
			*refReason = "ambiguous_call_id"
			writeApprovalTerminalOnly(w)
			return
		default:
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
	} else {
		// Codex on herdr.
		codexInstanceLogMu.RLock()
		hasHook := codexInstanceLogHook != nil
		hasFrontHook := codexFrontHook != nil
		codexInstanceLogMu.RUnlock()

		var liveCodexProc *convoProc
		if allowUntagged {
			liveCodexProc = s.codexFrontForHerdrPaneAllowUntagged(ctx, sess, socket, pane)
		} else {
			liveCodexProc = s.codexFrontForHerdrPane(ctx, sess, socket, pane)
		}
		if !hasHook || hasFrontHook {
			if liveCodexProc == nil || !liveCodexProc.fg || liveCodexProc.pid <= 0 || liveCodexProc.start <= 0 {
				s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
				*refReason = "missing_call_id"
				writeApprovalTerminalOnly(w)
				return
			}
			procPID = liveCodexProc.pid
			procStart = liveCodexProc.start
			logPath = strings.TrimSpace(liveCodexProc.log)
			agentSID = normalizeRealSID(liveCodexProc.sid)
		} else {
			if liveCodexProc != nil {
				procPID = liveCodexProc.pid
				procStart = liveCodexProc.start
				logPath = strings.TrimSpace(liveCodexProc.log)
				agentSID = normalizeRealSID(liveCodexProc.sid)
			}
			if agentSID == "" {
				agentSID = normalizeRealSID(agentSession(hp))
			}
		}
		if agentSID == "" || (logPath == "" && !hasHook) {
			s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		cxChk, _, raw, ok := s.verifyCodexCallV2Expanded(ctx, sess, pane, logPath, reqInstID, fullShown)
		if !ok {
			s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
		switch cxChk.Status {
		case convo.InstanceOK:
			toolName = cxChk.Name
			if cxChk.Cmd != "" && !isQuestionToolName(cxChk.Name) {
				receiptCmd = cxChk.Cmd
			}
			if s.approvalReceiptsOn() {
				codexCellID, _ = convo.FindActiveCodexCellID(raw, reqInstID)
			}
		case convo.InstanceAnswered:
			s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
			writeErrorExtra(w, http.StatusConflict, "already_answered", "this prompt was already answered", screen)
			return
		case convo.InstanceSuperseded:
			s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
			writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
			return
		case convo.InstanceAmbiguous:
			s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
			*refReason = "ambiguous_call_id"
			writeApprovalTerminalOnly(w)
			return
		default:
			s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
			*refReason = "missing_call_id"
			writeApprovalTerminalOnly(w)
			return
		}
	}

	dedupState := ""
	if agentKind == "agy" {
		dedupState = convo.DialogStepKey("agy", rd) + "\x00" + codexDedupStateHash(fullShown, keys, text)
	} else if agentKind == "codex" || agentKind == "opencode" {
		dedupState = codexDedupStateHash(fullShown, keys, text)
	} else if rd.Semantic != nil {
		dedupState = rd.Semantic.FullHash
	}
	dedupKeySID := s.dedupAgentSession(agentSID)
	if time.Since(lock.at) < answeredFor &&
		(lock.repeats(digest, dedupKeySID, reqInstID, dedupState) || lock.repeats(shownDigest, dedupKeySID, reqInstID, dedupState)) {
		writeErrorExtra(w, http.StatusConflict, "already_answered", "this screen was just answered; look again before answering", screen)
		return
	}
	if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}

	anchorScreen := fullShown
	anchorRD := rd
	if clickedScreen != "" {
		crd := convo.CheckDialogReady(agentKind, clickedScreen)
		if !crd.Ready {
			*refReason = "screen_not_ready"
			writeErrorExtra(w, http.StatusConflict, "screen_not_ready", "the dialog on screen is not ready; look again before answering", screen)
			return
		}
		anchorScreen = clickedScreen
		anchorRD = crd
	}
	stepWant := convo.DialogStepKey(agentKind, anchorRD)
	if stepWant != "" && convo.DialogStepKey(agentKind, rd) != stepWant {
		*refReason = "menu_changed"
		writeErrorExtra(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error(), screen)
		return
	}

	var menuWant string
	if text == "" && keysHasEnter(keys) {
		tgt, rerr := convo.ResolveDialogEnterTargetV2(agentKind, anchorRD, keys, wantChoice)
		if rerr != nil || strings.TrimSpace(tgt) == "" {
			if errors.Is(rerr, convo.ErrMenuChanged) {
				*refReason = "menu_changed"
				writeErrorExtra(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error(), screen)
			} else {
				*refReason = "menu_unreadable"
				writeErrorExtra(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error(), screen)
			}
			return
		}
		menuWant = tgt
	} else if text == "" && convo.IsMenuDigitKeys(keys) {
		tgt, rerr := convo.ResolveDialogDigitTargetV2(agentKind, anchorRD, keys, wantChoice)
		if rerr != nil || strings.TrimSpace(tgt) == "" {
			if errors.Is(rerr, convo.ErrMenuChanged) {
				*refReason = "menu_changed"
				writeErrorExtra(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error(), screen)
			} else {
				*refReason = "menu_unreadable"
				writeErrorExtra(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error(), screen)
			}
			return
		}
		menuWant = tgt
	} else if text == "" && convo.KeysHaveSpace(keys) {
		tgt, rerr := convo.ResolveDialogSpaceTarget(agentKind, anchorRD, keys, wantChoice)
		if rerr != nil || strings.TrimSpace(tgt) == "" {
			if errors.Is(rerr, convo.ErrMenuChanged) {
				*refReason = "menu_changed"
				writeErrorExtra(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error(), screen)
			} else {
				*refReason = "menu_unreadable"
				writeErrorExtra(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error(), screen)
			}
			return
		}
		menuWant = tgt
	} else if text != "" && agentKind == "codex" {
		tgt, rerr := convo.ResolveCodexTextFocusTargetV2(anchorRD)
		if rerr != nil || strings.TrimSpace(tgt) == "" {
			*refReason = "menu_unreadable"
			writeErrorExtra(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error(), screen)
			return
		}
		if verr := convo.VerifyDialogEnterTarget("codex", rd, tgt); verr != nil {
			*refReason = "menu_changed"
			writeErrorExtra(w, http.StatusConflict, "menu_changed", convo.ErrMenuChanged.Error(), screen)
			return
		}
		menuWant = tgt
	}

	var preSubmitCursor logReceiptCursor
	var sendErr error

	// Path 1: When corrald is connected and advertises FeatureCallIDSendGate
	// (and we have host proc PID/Start + logPath), delegate via corrald call:
	// gate so host-side pane lock, CheckDialogReady, verbatim call_id check,
	// step binding, and pre-send LogCursor snapshotting execute atomically.
	useCorraldCallGate := agentKind != "opencode" && agentKind != "agy" && s.corraldSupportsCallGate(sess) && procPID > 0 && procStart > 0 && logPath != ""
	if useCorraldCallGate {
		typer.Close()
		gate := "call:" + agentKind + ":" + hex.EncodeToString([]byte(agentSID)) + ":" + hex.EncodeToString([]byte(reqInstID))
		if stepWant != "" {
			gate += ":" + hex.EncodeToString([]byte(menuWant)) + ":" + hex.EncodeToString([]byte(stepWant))
		} else if menuWant != "" {
			gate += ":" + hex.EncodeToString([]byte(menuWant))
		}
		var refusalMeta *gatedRefusalMeta
		var corraldCursor *proto.PaneSendLogCursor
		var pressKeys []string
		lenSpec := strconv.Itoa(len(text))
		if text == "" {
			pressKeys = keys
			lenSpec = "keys"
		}
		_, sendErr = s.runGated(ctx, sess, gatedReq{
			Gate:          gate,
			Mode:          "herdr",
			Pane:          pane,
			Socket:        socket,
			PID:           procPID,
			Start:         procStart,
			SID:           agentSID,
			LenSpec:       lenSpec,
			Keys:          pressKeys,
			Text:          text,
			What:          "reply",
			Agent:         agentKind,
			MenuWant:      menuWant,
			InitialScreen: anchorScreen,
			InstanceID:    reqInstID,
			LogPath:       logPath,
			RefusalOut:    &refusalMeta,
			LogCursorOut:  &corraldCursor,
		})
		if refusalMeta != nil {
			if refusalMeta.Stage != "" {
				*refStage = refusalMeta.Stage
			}
			*refKeysSent = refusalMeta.KeysSent
			if refusalMeta.ScreenText != "" {
				*refScreenText = refusalMeta.ScreenText
			}
		}
		if sendErr != nil {
			var exitErr *sshx.ExitError
			switch {
			case errors.Is(sendErr, gw.ErrUnknownResult):
				*refReason = "corrald_unknown_result"
				writeCorraldUnknownResult(w)
				return
			case errors.As(sendErr, &exitErr) && exitErr.Status == exitPartialSent:
				detail := ""
				if refusalMeta != nil {
					detail = refusalMeta.Reason
				}
				*refReason = "partial_sent"
				writeErrorExtra(w, http.StatusConflict, "partial_sent", "some keys were already sent before the prompt changed; check the terminal", map[string]any{
					"keys_sent": *refKeysSent,
					"stage":     *refStage,
					"detail":    detail,
				})
				return
			case errors.As(sendErr, &exitErr) && exitErr.Status == 10:
				rReason := "screen_changed"
				if refusalMeta != nil && refusalMeta.Reason != "" {
					rReason = refusalMeta.Reason
				}
				*refReason = rReason
				switch rReason {
				case "already_answered":
					writeErrorExtra(w, http.StatusConflict, "already_answered", "this prompt was already answered", screen)
				case "instance_changed":
					writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
				default:
					writeErrorExtra(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering", screen)
				}
				return
			case errors.As(sendErr, &exitErr) && exitErr.Status == 20:
				*refReason = "menu_changed"
				writeError(w, http.StatusConflict, "menu_changed", "the approval menu changed; choose again")
				return
			case errors.As(sendErr, &exitErr) && exitErr.Status == 21:
				if refusalMeta != nil && refusalMeta.Reason == "screen_not_ready" {
					*refReason = "screen_not_ready"
					writeErrorExtra(w, http.StatusConflict, "screen_not_ready", "the dialog on screen is not ready; look again before answering", screen)
					return
				}
				*refReason = "menu_unreadable"
				writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
				return
			case errors.As(sendErr, &exitErr) && exitErr.Status == 11:
				detail := "cannot_verify"
				if refusalMeta != nil && refusalMeta.Reason != "" {
					detail = refusalMeta.Reason
				}
				*refReason = detail
				if detail == "ambiguous_call_id" || detail == "missing_call_id" || detail == "instance_not_found" {
					writeApprovalTerminalOnly(w)
					return
				}
				writeErrorExtra(w, http.StatusConflict, "cannot_verify", "cannot confirm this is still the same prompt; answer in the terminal", map[string]any{"detail": detail})
				return
			case errors.As(sendErr, &exitErr) && exitErr.Status == 3:
				*refReason = "agent_changed"
				writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this agent")
				return
			default:
				*refReason = "send_failed"
				writeError(w, http.StatusBadGateway, "unknown", "it is not known whether the key arrived")
				return
			}
		}
		if corraldCursor != nil {
			if toolName == "" && corraldCursor.ToolName != "" {
				toolName = corraldCursor.ToolName
			}
			if corraldCursor.InitialCell != "" {
				codexCellID = corraldCursor.InitialCell
			}
			preSubmitCursor = logReceiptCursor{
				captured:    true,
				dev:         corraldCursor.Dev,
				inode:       corraldCursor.Inode,
				offset:      corraldCursor.Offset,
				atLineStart: corraldCursor.AtLineStart,
				prefixSeed:  corraldCursor.PrefixSeed,
				mockMode:    corraldCursor.Dev == "" && corraldCursor.Inode == "",
			}
		}
	} else {
		// Path 2: Herdr direct fallback (no corrald FeatureCallIDSendGate).
		isFinalSubmit := convo.IsDialogFinalSubmitAction(agentKind, anchorRD, keys, text)
		if s.approvalReceiptsOn() && isFinalSubmit {
			if _, _, ok := isApprovalReceiptEligibleReply(agentKind, toolName, keys, text); ok {
				if agentKind == "opencode" {
					preSubmitCursor = logReceiptCursor{
						captured:         true,
						isOpenCodeSQLite: true,
						ocTimeUpdated:    ocBeforeTimeUpdated,
						ocDBPath:         logPath,
					}
				} else {
					preSubmitCursor = s.captureLogReceiptCursor(ctx, sess, socket, pane, agentKind, logPath, true)
				}
			}
		}

		// readAndVerifyFinalV2 reads a fresh screen with atomic Log1 -> Screen -> Log2
		// consistency, mid-send rotation guard, live foreground process identity
		// check, CheckDialogReady, verbatim call_id pending check (expanding to
		// 4 MiB on clipped tails), and question step match.
		var baseLogCursor logReceiptCursor
		readAndVerifyFinalV2 := func(pctx context.Context) (string, convo.DialogReadiness, int, string) {
			notifyTimingMu.RLock()
			hasClaudeHook := alertInstanceLogHook != nil || herdrReplyProbeHook != nil
			notifyTimingMu.RUnlock()
			codexInstanceLogMu.RLock()
			hasCodexHook := codexInstanceLogHook != nil || codexFrontHook != nil
			codexInstanceLogMu.RUnlock()
			agyTranscriptHookMu.RLock()
			hasAgyHook := agyTranscriptTailHook != nil
			agyTranscriptHookMu.RUnlock()
			requireRealSnap := sess.Client() != nil && logPath != "" &&
				((agentKind == "claude" && !hasClaudeHook) || (agentKind == "codex" && !hasCodexHook) || (agentKind == "agy" && !hasAgyHook))

			for attempt := 0; attempt < 2; attempt++ {
				if agentKind == "opencode" {
					snap1, err1 := s.ocCallCheck(pctx, sess, logPath, agentSID, reqInstID)
					if err1 != nil {
						return "", convo.DialogReadiness{}, 11, "missing_call_id"
					}
					reReader, rerr := herdrDialWaitFn(pctx, sess.Client(), socket, 2*time.Second)
					if rerr != nil {
						return "", convo.DialogReadiness{}, 21, "menu_unreadable"
					}
					afterAnsi, afterPlain, _, rerr := readHerdrOpenCodeANSI(pctx, reReader, pane)
					reReader.Close()
					if rerr != nil {
						return "", convo.DialogReadiness{}, 21, "menu_unreadable"
					}
					*refScreenText = afterPlain
					snap2, err2 := s.ocCallCheck(pctx, sess, logPath, agentSID, reqInstID)
					if err2 != nil {
						return afterAnsi, convo.DialogReadiness{}, 11, "missing_call_id"
					}
					finalRD := convo.CheckDialogReady("opencode", afterAnsi)
					if !finalRD.Ready {
						return afterAnsi, finalRD, 21, "screen_not_ready"
					}
					if stepWant != "" && convo.DialogStepKey("opencode", finalRD) != stepWant {
						return afterAnsi, finalRD, 20, "menu_changed"
					}
					probe, pOK := s.runHerdrClaudeProbe(pctx, sess, socket, pane, agentSID, 64)
					if !pOK {
						return afterAnsi, finalRD, 11, "missing_call_id"
					}
					livePID, liveStart := procPID, procStart
					if !probe.noProc {
						if probe.fgClaude != nil || probe.fgClaudeNoSess != nil || canonicalAgentKind(probe.otherFGAgent) != "opencode" || probe.otherFGPID != procPID || probe.otherFGStart != procStart {
							return afterAnsi, finalRD, 10, "instance_changed"
						}
						livePID, liveStart = probe.otherFGPID, probe.otherFGStart
					}
					liveHP := hp
					if curHP, okHP := s.herdrSocks.paneOf(sess.ID, pane); okHP {
						liveHP = curHP
					}
					if s.shouldRefuseOpenCodeHerdrReplyWithIdentity(sess, pane, readonlyApprovalIdentity{
						SID:        agentSID,
						PID:        livePID,
						Start:      liveStart,
						TerminalID: liveHP.TerminalID,
					}) {
						return afterAnsi, finalRD, 11, "missing_call_id"
					}
					if !s.verifyOpenCodeHerdrSessionLive(pctx, sess, socket, pane, agentSID, &snap2) {
						return afterAnsi, finalRD, 10, "instance_changed"
					}
					chk1, _ := convo.VerifyOpenCodeCallPendingV2(snap1, reqInstID, afterAnsi)
					chk2, _ := convo.VerifyOpenCodeCallPendingV2(snap2, reqInstID, afterAnsi)
					if chk2.Status == convo.InstanceAnswered || chk1.Status == convo.InstanceAnswered {
						return afterAnsi, finalRD, 10, "already_answered"
					}
					if chk2.Status == convo.InstanceSuperseded || chk1.Status == convo.InstanceSuperseded {
						return afterAnsi, finalRD, 10, "instance_changed"
					}
					if chk2.Status == convo.InstanceAmbiguous || chk1.Status == convo.InstanceAmbiguous {
						return afterAnsi, finalRD, 11, "ambiguous_call_id"
					}
					if chk1.Status != convo.InstanceOK || chk2.Status != convo.InstanceOK {
						return afterAnsi, finalRD, 11, "missing_call_id"
					}
					if chk1.CallID != chk2.CallID || chk1.TimeUpdated != chk2.TimeUpdated {
						continue
					}
					ocBeforeTimeUpdated = chk2.TimeUpdated
					if preSubmitCursor.captured && preSubmitCursor.isOpenCodeSQLite {
						preSubmitCursor.ocTimeUpdated = chk2.TimeUpdated
					}
					return afterAnsi, finalRD, 0, ""
				}
				cur1 := s.snapshotLogFileCursor(pctx, sess, logPath, 0)
				reReader, rerr := herdrDialWaitFn(pctx, sess.Client(), socket, 2*time.Second)
				if rerr != nil {
					return "", convo.DialogReadiness{}, 21, "menu_unreadable"
				}
				afterFull, _, _, _, rerr := paneScreenFullFor(pctx, reReader, pane, agentKind == "agy")
				reReader.Close()
				if rerr != nil {
					return "", convo.DialogReadiness{}, 21, "menu_unreadable"
				}
				*refScreenText = afterFull
				cur2 := s.snapshotLogFileCursor(pctx, sess, logPath, 0)
				if requireRealSnap {
					if !cur1.captured || !cur2.captured {
						continue
					}
					if !cur1.mockMode && !cur2.mockMode {
						if cur2.dev != cur1.dev || cur2.inode != cur1.inode || cur2.offset != cur1.offset {
							continue
						}
					} else if cur2.offset != cur1.offset {
						continue
					}
				} else if cur1.captured && cur2.captured && !cur1.mockMode && !cur2.mockMode {
					if cur2.dev != cur1.dev || cur2.inode != cur1.inode || cur2.offset != cur1.offset {
						continue
					}
				}
				if *refKeysSent > 0 && cur2.captured && !cur2.mockMode {
					refBase := preSubmitCursor
					if !refBase.captured || refBase.mockMode {
						refBase = baseLogCursor
					}
					if refBase.captured && !refBase.mockMode {
						if cur2.dev != refBase.dev || cur2.inode != refBase.inode || cur2.offset < refBase.offset {
							return afterFull, convo.DialogReadiness{}, 10, "log_rotated"
						}
					}
				} else if !baseLogCursor.captured && cur2.captured && !cur2.mockMode {
					baseLogCursor = cur2
				}
				finalRD := convo.CheckDialogReady(agentKind, afterFull)
				if !finalRD.Ready {
					return afterFull, finalRD, 21, "screen_not_ready"
				}
				if stepWant != "" {
					gotStep := convo.DialogStepKey(agentKind, finalRD)
					if agentKind == "agy" && text != "" && *refStage == "before_enter" {
						if stripAgyDraftFromStepKey(gotStep) != stripAgyDraftFromStepKey(stepWant) {
							return afterFull, finalRD, 20, "menu_changed"
						}
					} else if gotStep != stepWant {
						return afterFull, finalRD, 20, "menu_changed"
					}
				}
				if agentKind == "agy" {
					notifyTimingMu.RLock()
					hasProbeHook := herdrReplyProbeHook != nil
					notifyTimingMu.RUnlock()
					if hasProbeHook || !hasAgyHook {
						probe, pOK := s.runHerdrClaudeProbe(pctx, sess, socket, pane, agentSID, 64)
						if !pOK {
							return afterFull, finalRD, 11, "missing_call_id"
						}
						if !probe.noProc {
							if probe.fgClaude != nil || probe.fgClaudeNoSess != nil || canonicalAgentKind(probe.otherFGAgent) != "agy" ||
								probe.otherFGPID <= 0 || procPID <= 0 ||
								probe.otherFGPID != procPID || (procStart > 0 && probe.otherFGStart > 0 && probe.otherFGStart != procStart) {
								s.clearLocatedProcEverywhere(sess, pane, probe.scanAt)
								s.convoRelocNow(sess, pane)
								return afterFull, finalRD, 10, "instance_changed"
							}
						}
					}
					rawAgy, okAgy := s.readAgyTranscriptTailBytes(pctx, sess, logPath)
					if !okAgy {
						return afterFull, finalRD, 11, "missing_call_id"
					}
					fAgy, _ := convo.VerifyAgyCallPendingV2Scoped(rawAgy, convo.AgyCallScope(agentSID, logPath), reqInstID, afterFull)
					switch fAgy.Status {
					case convo.InstanceOK:
						return afterFull, finalRD, 0, ""
					case convo.InstanceAnswered:
						return afterFull, finalRD, 10, "already_answered"
					case convo.InstanceSuperseded:
						return afterFull, finalRD, 10, "instance_changed"
					case convo.InstanceAmbiguous:
						return afterFull, finalRD, 11, "ambiguous_call_id"
					default:
						return afterFull, finalRD, 11, "missing_call_id"
					}
				}
				if agentKind == "claude" {
					if finalRD.Semantic == nil || finalRD.Semantic.TopClipped || strings.TrimSpace(finalRD.Semantic.AgentType) != "" {
						return afterFull, finalRD, 11, "missing_call_id"
					}
					var raw []byte
					var ok bool
					var logSize int64
					notifyTimingMu.RLock()
					hasLogHook := alertInstanceLogHook != nil
					hasProbeHook := herdrReplyProbeHook != nil
					notifyTimingMu.RUnlock()
					if hasProbeHook || !hasLogHook {
						if procPID <= 0 || procStart <= 0 {
							return afterFull, finalRD, 11, "missing_call_id"
						}
						probe, pOK := s.runHerdrClaudeProbe(pctx, sess, socket, pane, "", claudeTailSize)
						if !pOK || probe.noProc || probe.fgClaude == nil || probe.fgClaude.pid != procPID || probe.fgClaude.start != procStart || !strings.EqualFold(probe.fgClaude.sid, agentSID) {
							return afterFull, finalRD, 10, "instance_changed"
						}
						if probe.logOK {
							raw, ok, logSize = probe.logBytes, true, probe.logSize
						}
					}
					if !ok {
						raw, ok = s.readClaudeLogTailBytesForAlert(pctx, sess, logPath, claudeTailSize)
					}
					if !ok {
						return afterFull, finalRD, 11, "missing_call_id"
					}
					fullStart := len(raw) < claudeTailSize && (logSize == 0 || logSize < int64(claudeTailSize))
					fChk, _, turnComplete := convo.VerifyClaudeCallPendingV2WithMeta(raw, reqInstID, afterFull, "", fullStart)
					if !turnComplete && !fullStart && claudeTailSize < v2ExpandedLogTailBytes {
						claudeTailSize = v2ExpandedLogTailBytes
						if expRaw, expOK := s.readClaudeLogTailBytesForAlert(pctx, sess, logPath, claudeTailSize); expOK {
							expFull := len(expRaw) < claudeTailSize && (logSize == 0 || logSize < int64(claudeTailSize))
							fChk, _, _ = convo.VerifyClaudeCallPendingV2WithMeta(expRaw, reqInstID, afterFull, "", expFull)
						}
					}
					switch fChk.Status {
					case convo.InstanceOK:
						return afterFull, finalRD, 0, ""
					case convo.InstanceAnswered:
						return afterFull, finalRD, 10, "already_answered"
					case convo.InstanceSuperseded:
						return afterFull, finalRD, 10, "instance_changed"
					case convo.InstanceAmbiguous:
						return afterFull, finalRD, 11, "ambiguous_call_id"
					default:
						return afterFull, finalRD, 11, "missing_call_id"
					}
				}
				// Codex live process re-probe before key send.
				codexInstanceLogMu.RLock()
				hasHook := codexInstanceLogHook != nil
				hasFrontHook := codexFrontHook != nil
				codexInstanceLogMu.RUnlock()
				if !hasHook || hasFrontHook || procPID > 0 {
					var finalProc *convoProc
					if allowUntagged {
						finalProc = s.codexFrontForHerdrPaneAllowUntagged(pctx, sess, socket, pane)
					} else {
						finalProc = s.codexFrontForHerdrPane(pctx, sess, socket, pane)
					}
					if finalProc == nil || !finalProc.fg || finalProc.pid != procPID || finalProc.start != procStart || !strings.EqualFold(normalizeRealSID(finalProc.sid), agentSID) {
						s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
						return afterFull, finalRD, 10, "instance_changed"
					}
				}
				fCx, _, _, ok := s.verifyCodexCallV2Expanded(pctx, sess, pane, logPath, reqInstID, afterFull)
				if !ok {
					return afterFull, finalRD, 11, "missing_call_id"
				}
				switch fCx.Status {
				case convo.InstanceOK:
					return afterFull, finalRD, 0, ""
				case convo.InstanceAnswered:
					s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
					return afterFull, finalRD, 10, "already_answered"
				case convo.InstanceSuperseded:
					s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
					return afterFull, finalRD, 10, "instance_changed"
				case convo.InstanceAmbiguous:
					s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
					return afterFull, finalRD, 11, "ambiguous_call_id"
				default:
					s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
					return afterFull, finalRD, 11, "missing_call_id"
				}
			}
			return "", convo.DialogReadiness{}, 10, "screen_changed"
		}

		writeFinalRefusal := func(code int, reason string) {
			if *refKeysSent > 0 {
				*refReason = "partial_sent"
				writeErrorExtra(w, http.StatusConflict, "partial_sent", "some keys were already sent before the prompt changed; check the terminal", map[string]any{
					"keys_sent": *refKeysSent,
					"stage":     *refStage,
					"detail":    reason,
				})
				return
			}
			*refReason = reason
			switch {
			case reason == "ambiguous_call_id" || reason == "missing_call_id":
				writeApprovalTerminalOnly(w)
			case reason == "screen_not_ready":
				writeErrorExtra(w, http.StatusConflict, "screen_not_ready", "the dialog on screen is not ready; look again before answering", screen)
			case reason == "already_answered":
				writeErrorExtra(w, http.StatusConflict, "already_answered", "this prompt was already answered", screen)
			case reason == "instance_changed":
				writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
			case reason == "state_changed":
				writeErrorExtra(w, http.StatusConflict, "state_changed", "the prompt state changed; look again before answering", screen)
			case code == 20 || reason == "menu_changed":
				writeError(w, http.StatusConflict, "menu_changed", "the approval menu changed; choose again")
			case code == 21 || reason == "menu_unreadable":
				writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
			default:
				writeErrorExtra(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering", screen)
			}
		}

		if text != "" {
			*refStage = "before_text"
			_, finalRD, code, reason := readAndVerifyFinalV2(ctx)
			if code != 0 {
				writeFinalRefusal(code, reason)
				return
			}
			if convo.ClassifyDialogKind(agentKind, finalRD) != convo.V2DialogQuestion {
				writeFinalRefusal(20, "menu_changed")
				return
			}
			if agentKind == "claude" && (finalRD.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(finalRD.Semantic)) {
				writeFinalRefusal(20, "menu_changed")
				return
			}
			if agentKind == "agy" {
				if !(finalRD.AgyWriteInActive || (finalRD.Menu != nil && finalRD.Menu.Kind == "agy_ask_writein")) {
					writeFinalRefusal(20, "menu_changed")
					return
				}
				if finalRD.Menu == nil || strings.TrimSpace(finalRD.Menu.OwnDraft) != "" {
					writeFinalRefusal(10, "state_changed")
					return
				}
			}
			if agentKind == "codex" && menuWant != "" {
				if verr := convo.VerifyDialogEnterTarget("codex", finalRD, menuWant); verr != nil {
					writeFinalRefusal(20, "menu_changed")
					return
				}
			}
			// Two-step paste -> close single-request client -> re-verify ->
			// fresh herdr dial -> Enter so post-paste dialog changes fail
			// closed with 409 partial_sent without pressing Enter.
			sendErr = typer.SendInput(ctx, pane, text, nil)
			typer.Close()
			if sendErr == nil {
				*refKeysSent = 1
				*refStage = "before_enter"
				tm := time.NewTimer(50 * time.Millisecond)
				select {
				case <-ctx.Done():
					tm.Stop()
					writeFinalRefusal(21, "canceled")
					return
				case <-tm.C:
				}
				_, postRD, pCode, pReason := readAndVerifyFinalV2(ctx)
				if pCode != 0 {
					writeFinalRefusal(pCode, pReason)
					return
				}
				if convo.ClassifyDialogKind(agentKind, postRD) != convo.V2DialogQuestion {
					writeFinalRefusal(20, "menu_changed")
					return
				}
				if agentKind == "claude" && (postRD.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(postRD.Semantic)) {
					writeFinalRefusal(20, "menu_changed")
					return
				}
				if agentKind == "agy" {
					if !(postRD.AgyWriteInActive || (postRD.Menu != nil && postRD.Menu.Kind == "agy_ask_writein")) {
						writeFinalRefusal(20, "menu_changed")
						return
					}
					if postRD.Menu == nil || agyCompactDraftText(postRD.Menu.OwnDraft) != agyCompactDraftText(text) {
						writeFinalRefusal(20, "state_changed")
						return
					}
				}
				if agentKind == "codex" && menuWant != "" {
					if verr := convo.VerifyDialogEnterTarget("codex", postRD, menuWant); verr != nil {
						writeFinalRefusal(20, "menu_changed")
						return
					}
				}
				if agentKind == "agy" {
					latestReader, lerr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
					if lerr != nil {
						writeFinalRefusal(21, "dial_failed")
						return
					}
					latestFull, _, _, _, rerr := paneScreenFullFor(ctx, latestReader, pane, true)
					_ = latestReader.Close()
					if rerr != nil {
						writeFinalRefusal(21, "menu_unreadable")
						return
					}
					*refScreenText = latestFull
					latestRD := convo.CheckDialogReady("agy", latestFull)
					if !latestRD.Ready ||
						!(latestRD.AgyWriteInActive || (latestRD.Menu != nil && latestRD.Menu.Kind == "agy_ask_writein")) ||
						latestRD.Menu == nil ||
						agyCompactDraftText(latestRD.Menu.OwnDraft) != agyCompactDraftText(text) {
						writeFinalRefusal(20, "state_changed")
						return
					}
				}
				enterTyper, derr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
				if derr != nil {
					writeFinalRefusal(21, "dial_failed")
					return
				}
				sendErr = enterTyper.SendKeys(ctx, pane, []string{"enter"})
				enterTyper.Close()
			}
		} else if keysHasEnter(keys) {
			*refStage = "before_enter"
			moved := len(keys) > 1
			if moved {
				// P0-G: Verify live foreground ownership, atomic log/screen, step
				// binding, and initial cursor focus BEFORE sending any nav keys.
				*refStage = "before_key"
				_, preNavRD, preCode, preReason := readAndVerifyFinalV2(ctx)
				if preCode != 0 {
					writeFinalRefusal(preCode, preReason)
					return
				}
				if !sameMenuInitialFocus(agentKind, anchorRD, preNavRD) {
					writeFinalRefusal(20, "menu_changed")
					return
				}
				*refStage = "before_enter"
				sendErr = typer.SendKeys(ctx, pane, keys[:len(keys)-1])
				typer.Close()
				if sendErr == nil {
					*refKeysSent = len(keys) - 1
				}
			}
			if sendErr == nil {
				var enterTyper *herdr.Client
				if moved {
					enterTyper, sendErr = herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
					if sendErr != nil {
						writeFinalRefusal(21, "dial_failed")
						return
					}
				} else {
					enterTyper = typer
				}
				defer func() {
					if moved && enterTyper != nil {
						enterTyper.Close()
					}
				}()
				enterErr := convo.PressMenuEnterFor(
					ctx,
					agentKind,
					anchorScreen,
					menuWant,
					moved,
					func(pctx context.Context) (string, error) {
						afterFull, finalRD, code, reason := readAndVerifyFinalV2(pctx)
						if code != 0 {
							if moved && reason == "screen_not_ready" {
								return "", convo.ErrMenuUnreadable
							}
							return "", &herdrV2FinalRefusal{code: code, reason: reason, screen: afterFull}
						}
						if verr := convo.VerifyDialogEnterTarget(agentKind, finalRD, menuWant); verr != nil {
							return "", verr
						}
						return afterFull, nil
					},
					func(pctx context.Context) error {
						return enterTyper.SendKeys(pctx, pane, []string{"enter"})
					},
				)
				if enterErr != nil {
					var v2Ref *herdrV2FinalRefusal
					switch {
					case errors.As(enterErr, &v2Ref):
						writeFinalRefusal(v2Ref.code, v2Ref.reason)
						return
					case errors.Is(enterErr, convo.ErrMenuChanged):
						writeFinalRefusal(20, "menu_changed")
						return
					case errors.Is(enterErr, convo.ErrMenuUnreadable):
						writeFinalRefusal(21, "menu_unreadable")
						return
					default:
						sendErr = enterErr
					}
				}
			}
		} else if convo.IsMenuDigitKeys(keys) {
			*refStage = "before_key"
			digitErr := convo.PressMenuDigitFor(
				ctx,
				agentKind,
				anchorScreen,
				keys,
				menuWant,
				func(pctx context.Context) (string, error) {
					afterFull, finalRD, code, reason := readAndVerifyFinalV2(pctx)
					if code != 0 {
						return "", &herdrV2FinalRefusal{code: code, reason: reason, screen: afterFull}
					}
					if verr := convo.VerifyDialogDigitTarget(agentKind, finalRD, keys, menuWant); verr != nil {
						return "", verr
					}
					return afterFull, nil
				},
				func(pctx context.Context) error {
					return typer.SendKeys(pctx, pane, keys)
				},
			)
			if digitErr != nil {
				var v2Ref *herdrV2FinalRefusal
				switch {
				case errors.As(digitErr, &v2Ref):
					writeFinalRefusal(v2Ref.code, v2Ref.reason)
					return
				case errors.Is(digitErr, convo.ErrMenuChanged):
					writeFinalRefusal(20, "menu_changed")
					return
				case errors.Is(digitErr, convo.ErrMenuUnreadable):
					writeFinalRefusal(21, "menu_unreadable")
					return
				default:
					sendErr = digitErr
				}
			}
		} else if convo.KeysHaveSpace(keys) {
			*refStage = "before_key"
			spaceIdx := -1
			for i, k := range keys {
				if k == "Space" || k == "space" || k == " " {
					spaceIdx = i
					break
				}
			}
			moved := spaceIdx > 0
			if moved {
				// P0-G: Verify live foreground ownership, atomic log/screen, step
				// binding, and initial cursor focus BEFORE sending any nav keys.
				_, preNavRD, preCode, preReason := readAndVerifyFinalV2(ctx)
				if preCode != 0 {
					writeFinalRefusal(preCode, preReason)
					return
				}
				if !sameMenuInitialFocus(agentKind, anchorRD, preNavRD) {
					writeFinalRefusal(20, "menu_changed")
					return
				}
				sendErr = typer.SendKeys(ctx, pane, keys[:spaceIdx])
				typer.Close()
				if sendErr == nil {
					*refKeysSent = spaceIdx
				}
			}
			if sendErr == nil {
				attempts := 1
				if moved {
					attempts = 6
				}
				lastCode, lastReason := 20, "menu_changed"
				matched := false
				for try := 0; try < attempts; try++ {
					if try > 0 {
						tm := time.NewTimer(50 * time.Millisecond)
						select {
						case <-ctx.Done():
							tm.Stop()
							writeFinalRefusal(21, "canceled")
							return
						case <-tm.C:
						}
					}
					_, finalRD, code, reason := readAndVerifyFinalV2(ctx)
					if code != 0 {
						lastCode, lastReason = code, reason
						if reason == "already_answered" || reason == "instance_changed" || reason == "ambiguous_call_id" || reason == "missing_call_id" || reason == "log_rotated" {
							writeFinalRefusal(code, reason)
							return
						}
						continue
					}
					if verr := convo.VerifyDialogSpaceTarget(agentKind, finalRD, menuWant); verr != nil {
						if errors.Is(verr, convo.ErrMenuChanged) {
							lastCode, lastReason = 20, "menu_changed"
						} else {
							lastCode, lastReason = 21, "menu_unreadable"
						}
						continue
					}
					matched = true
					break
				}
				if !matched {
					writeFinalRefusal(lastCode, lastReason)
					return
				}
				var spaceTyper *herdr.Client
				if moved {
					var derr error
					spaceTyper, derr = herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
					if derr != nil {
						writeFinalRefusal(21, "dial_failed")
						return
					}
					defer spaceTyper.Close()
				} else {
					spaceTyper = typer
				}
				sendErr = spaceTyper.SendKeys(ctx, pane, keys[spaceIdx:])
			}
		} else {
			*refStage = "before_key"
			_, finalRD, code, reason := readAndVerifyFinalV2(ctx)
			if code != 0 {
				writeFinalRefusal(code, reason)
				return
			}
			if convo.KeysHaveOwnDraftClear(keys) && (finalRD.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(finalRD.Semantic)) {
				writeFinalRefusal(10, "state_changed")
				return
			}
			sendErr = typer.SendKeys(ctx, pane, keys)
		}
		typer.Close()
	}

	var apiErr *herdr.APIError
	outcome := "typed"
	switch {
	case errors.As(sendErr, &apiErr):
		outcome = "refused"
	case sendErr != nil:
		outcome = "unknown"
	}
	if outcome != "refused" {
		lock.record(digest, shownDigest, s.dedupAgentSession(agentSID), reqInstID, dedupState, time.Now())
		if agentKind == "codex" {
			s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
			s.codexScreens.invalidateKey(semScreenKey(sess.ID, pane, digest))
		}
		s.notePaneInput(sess.ID, pane)
	}
	if sendErr == nil {
		(*turnPtr)()
		release()
	} else {
		hold := *turnPtr
		*turnPtr = func() {}
		time.AfterFunc(answerSettle, hold)
		release()
	}
	detail := map[string]any{"session": sess.ID, "pane": pane, "outcome": outcome}
	if text != "" {
		detail["text_length"] = utf8.RuneCountInString(text)
	} else {
		detail["keys"] = strings.Join(keys, " ")
	}
	actx, acancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer acancel()
	s.audit(r.WithContext(actx), "herdr.reply", sess.HostName, detail)
	if sendErr != nil {
		if *refKeysSent > 0 {
			*refReason = "partial_sent"
			writeErrorExtra(w, http.StatusConflict, "partial_sent", "some keys were already sent before the final send failed; check the terminal", map[string]any{
				"keys_sent": *refKeysSent,
				"stage":     *refStage,
				"detail":    "send_failed",
			})
			return
		}
		writeHerdrError(w, sendErr)
		return
	}
	if convo.IsDialogFinalSubmitAction(agentKind, anchorRD, keys, text) {
		if choiceKey, isFreeTextAnswer, ok := isApprovalReceiptEligibleReply(agentKind, toolName, keys, text); ok {
			choiceLabel := ""
			intendedVerdict := ""
			cmd := receiptCmd
			if isFreeTextAnswer {
				cmd = ""
				intendedVerdict = store.ReceiptVerdictAnswered
			} else {
				choiceLabel = resolveWebChoiceLabelForReceipt(agentKind, anchorScreen, keys, choiceKey, menuWant, wantChoice)
				intendedVerdict = inferIntendedReceiptVerdict(agentKind, toolName, choiceKey, choiceLabel)
			}
			u := currentUser(r)
			var actorID int64
			actorUser := ""
			if u != nil {
				actorID = u.ID
				actorUser = u.Username
			}
			s.startLogApprovalConfirm(logReceiptConfirmReq{
				sess:            sess,
				socket:          socket,
				pane:            pane,
				agentKind:       agentKind,
				agentSession:    agentSID,
				logPath:         logPath,
				origInstID:      reqInstID,
				toolName:        toolName,
				command:         cmd,
				choiceKey:       choiceKey,
				choiceLabel:     choiceLabel,
				intendedVerdict: intendedVerdict,
				initialCellID:   codexCellID,
				cursor:          preSubmitCursor,
				expectedPID:     procPID,
				expectedStart:   procStart,
				actorID:         actorID,
				actorUsername:   actorUser,
				isHerdr:         true,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func sameMenuInitialFocus(agent string, anchorRD, liveRD convo.DialogReadiness) bool {
	if !anchorRD.Ready || !liveRD.Ready || anchorRD.Menu == nil || liveRD.Menu == nil {
		return false
	}
	if anchorRD.Menu.Selected < 0 || anchorRD.Menu.Selected >= len(anchorRD.Menu.Options) {
		return false
	}
	if liveRD.Menu.Selected != anchorRD.Menu.Selected || liveRD.Menu.Selected >= len(liveRD.Menu.Options) {
		return false
	}
	want := anchorRD.Menu.Options[anchorRD.Menu.Selected].Target
	if strings.TrimSpace(want) == "" {
		return false
	}
	return convo.VerifyDialogEnterTarget(agent, liveRD, want) == nil
}
