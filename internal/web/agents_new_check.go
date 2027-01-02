package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func herdrPaneMatchesKind(p herdr.Pane, kind string) bool {
	want := strings.ToLower(strings.TrimSpace(kind))
	if want == "" {
		return false
	}
	got := strings.ToLower(strings.TrimSpace(p.Agent))
	if want == "terminal" {
		return got == "" || got == "terminal"
	}
	return got == want
}

// normalizeLaunchDir cleans d and expands a leading "~" using home when home
// is an absolute path on the remote host.
func normalizeLaunchDir(d, home string) string {
	d = strings.TrimSpace(d)
	if d == "" {
		return ""
	}
	home = strings.TrimSpace(home)
	if home != "" && strings.HasPrefix(home, "/") {
		home = path.Clean(home)
	} else {
		home = ""
	}
	switch {
	case d == "~":
		if home != "" {
			return home
		}
		return "~"
	case strings.HasPrefix(d, "~/"):
		clean := path.Clean("/" + d[2:])
		if clean == "/" {
			if home != "" {
				return home
			}
			return "~"
		}
		if home != "" {
			return path.Clean(home + clean)
		}
		return "~" + clean
	case strings.HasPrefix(d, "/"):
		return path.Clean(d)
	default:
		return path.Clean(d)
	}
}

// uncertainDirAliases returns all normalized directory keys that represent d
// given home: the canonical path plus its "~" equivalent when under home, so
// an uncertain launch recorded before home was resolved still matches one after.
func uncertainDirAliases(d, home string) []string {
	norm := normalizeLaunchDir(d, home)
	if norm == "" {
		return nil
	}
	out := []string{norm}
	home = strings.TrimSpace(home)
	if home != "" && strings.HasPrefix(home, "/") {
		cleanHome := path.Clean(home)
		if norm == cleanHome {
			out = append(out, "~")
		} else if strings.HasPrefix(norm, cleanHome+"/") {
			out = append(out, "~"+strings.TrimPrefix(norm, cleanHome))
		}
	}
	return out
}

// herdrPaneMatchesTerminal checks whether p's terminal_id matches wantTermID.
// When wantTermID is empty (older herdr without terminal_id on create), it
// returns (true, true). When wantTermID is non-empty and p.TerminalID is empty,
// it returns (false, false) so callers treat the identity as unverifiable.
func herdrPaneMatchesTerminal(p herdr.Pane, wantTermID string) (matched, known bool) {
	want := strings.TrimSpace(wantTermID)
	if want == "" {
		return true, true
	}
	got := strings.TrimSpace(p.TerminalID)
	if got == "" {
		return false, false
	}
	return got == want, true
}

// findExactHerdrPaneInSnap looks up the exact paneID in snap (preferring the
// richer entry in snap.Agents while filling in terminal/workspace metadata from
// snap.Panes if needed). It never guesses another pane.
func findExactHerdrPaneInSnap(snap *herdr.Snapshot, paneID string) (herdr.Pane, bool) {
	if snap == nil || paneID == "" {
		return herdr.Pane{}, false
	}
	var found herdr.Pane
	ok := false
	for _, p := range snap.Agents {
		if p.ID == paneID {
			found = p
			ok = true
			break
		}
	}
	for _, p := range snap.Panes {
		if p.ID == paneID {
			if !ok {
				return p, true
			}
			if found.TerminalID == "" && p.TerminalID != "" {
				found.TerminalID = p.TerminalID
			}
			if found.WorkspaceID == "" && p.WorkspaceID != "" {
				found.WorkspaceID = p.WorkspaceID
			}
			return found, true
		}
	}
	return found, ok
}

func (s *Server) resolveSessionHome(ctx context.Context, sess *term.Session) string {
	if sess == nil || sess.Client() == nil {
		return ""
	}
	if cached, skip := s.newAgents.homeLookup(sess.ID); skip {
		return cached
	}
	var home string
	err := s.withSFTP(ctx, sess, 5*time.Second, func(c *sftplite.Client) error {
		rp, rerr := c.RealPath(".")
		if rerr != nil {
			return rerr
		}
		if strings.HasPrefix(rp, "/") {
			home = path.Clean(rp)
		}
		return nil
	})
	if err == nil && home != "" {
		s.newAgents.rememberHome(sess.ID, home)
		return home
	}
	s.newAgents.rememberHomeFailure(sess.ID)
	return ""
}

// liveSnapshotForNewAgentCheck fetches a fresh session.snapshot directly from
// herdr. It never falls back to the watcher's cached snapshot, because a stale
// snapshot could falsely mark a live pane gone (clearing the duplicate guard)
// or falsely report a closed pane found.
func (s *Server) liveSnapshotForNewAgentCheck(ctx context.Context, sess *term.Session, socket string) *herdr.Snapshot {
	if socket == "" || sess == nil || sess.Client() == nil {
		return nil
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := herdr.DialWait(dctx, sess.Client(), socket, 2*time.Second)
	if err != nil {
		return nil
	}
	snap, serr := c.Snapshot(dctx)
	c.Close()
	if serr != nil || snap == nil {
		return nil
	}
	return snap
}

// checkTmuxSessionLive verifies over SSH whether a previously created tmux
// session (and, when paneID is non-empty for in_session launches, that exact
// pane) still exists on the host. Returns "found", "gone", or "uncertain".
func (s *Server) checkTmuxSessionLive(ctx context.Context, sess *term.Session, tmuxName, tmuxSID, tmuxSock, paneID string, wantPanePID ...int64) string {
	if sess == nil || sess.Client() == nil {
		return "uncertain"
	}
	var wantPID int64
	if len(wantPanePID) > 0 && wantPanePID[0] > 0 {
		wantPID = wantPanePID[0]
	}
	var cmd string
	switch {
	case paneID != "" && tmuxPaneLiveIDRE.MatchString(paneID):
		cmd = tmuxResolvePaneInSessionWithPIDCommandWithSocket(paneID, tmuxSID, tmuxName, tmuxSock, wantPID)
	case tmuxSID != "" && tmuxSessionIDRE.MatchString(tmuxSID):
		cmd = tmuxResolveSessionByIDCommandWithSocket(tmuxSID, tmuxSock)
	case tmuxName != "" && validTmuxSessionName(tmuxName):
		cmd = tmuxResolveSessionIDCommandWithSocket(tmuxName, tmuxSock)
	default:
		return "uncertain"
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sshx.Exec(cctx, sess.Client(), cmd, 512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err == nil {
		resolvedID, _, _, _ := parseTmuxSessionIdentityWithName(string(res.Out))
		if resolvedID != "" && (tmuxSID == "" || resolvedID == tmuxSID) {
			return "found"
		}
		return "uncertain"
	}
	var xe *sshx.ExitError
	trimmed := strings.TrimSpace(string(res.Out))
	if (errors.As(err, &xe) && xe.Status == 11) || trimmed == "missing" {
		return "gone"
	}
	return "uncertain"
}

// confirmHerdrPaneStarted verifies with herdr whether the exact pane (and
// terminal_id) created for this launch is still present and running kind. Runs
// on a fresh bounded context and live snapshots only so an expired start ctx
// or stale watcher cache cannot misclassify the pane.
func (s *Server) confirmHerdrPaneStarted(sess *term.Session, socket, pane, wantTermID, kind string) (ws, termID string, ok bool) {
	if pane == "" || kind == "" {
		return "", "", false
	}
	tries := newAgentConfirmTries
	if tries < 1 {
		tries = 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i := 0; i < tries; i++ {
		if i > 0 && !sleepWithCtx(ctx, newAgentConfirmStep) {
			break
		}
		snap := s.liveSnapshotForNewAgentCheck(ctx, sess, socket)
		if p, exists := findExactHerdrPaneInSnap(snap, pane); exists && p.AgentStatus != herdr.StatusGone && herdrPaneMatchesKind(p, kind) {
			if termOK, termKnown := herdrPaneMatchesTerminal(p, wantTermID); termKnown && termOK {
				return p.WorkspaceID, p.TerminalID, true
			}
		}
	}
	return "", "", false
}

// verifyCompletedNewAgentRun live-verifies a completed 200 OK launch record
// against herdr (pane ID, terminal_id, foreground agent kind) or tmux.
// Returns ("found", payload), ("gone", gonePayload), ("uncertain", nil), or
// ("not_found", nil) if the recorded response body is unusable.
func (s *Server) verifyCompletedNewAgentRun(ctx context.Context, sess *term.Session, who string, run *newAgentRun) (string, map[string]any) {
	var out map[string]any
	if json.Unmarshal(run.body, &out) != nil || out == nil {
		return "not_found", nil
	}
	if run.isTmux {
		tmuxName, _ := out["tmux"].(string)
		tmuxSID, _ := out["tmux_session_id"].(string)
		tmuxSock, _ := out["tmux_socket"].(string)
		paneID, _ := out["pane"].(string)
		if paneID == "" {
			paneID = run.pane
		}
		var wantPanePID int64
		runPanePID, runExitTok, runUnconfirmed := s.newAgents.runTmuxIdentity(run)
		if s.exitedAgentsEnabled() && runUnconfirmed && paneID != "" {
			wantPanePID = runPanePID
			if wantPanePID <= 0 && runExitTok != "" {
				if pl, ok := s.tmuxWatch.snapshotPendingLaunch(runExitTok); ok && pl.state == store.PendingStateBound && pl.panePID > 0 {
					wantPanePID = pl.panePID
				}
			}
		}
		switch s.checkTmuxSessionLive(ctx, sess, tmuxName, tmuxSID, tmuxSock, paneID, wantPanePID) {
		case "gone":
			if s.exitedAgentsEnabled() && runUnconfirmed && runExitTok != "" {
				if pl, ok := s.tmuxWatch.snapshotPendingLaunch(runExitTok); ok && pl.invalidated && pl.childPID > 0 {
					// Original pane was replaced/vanished, but watcher confirmed the bound
					// child agent is still alive detached: do not claim "found" on a
					// respawned pane and do not clear uncertain guard prematurely.
					return "uncertain", nil
				}
			}
			s.newAgents.clearUncertainForRun(who, run)
			res := map[string]any{"tmux": tmuxName}
			if tmuxSID != "" {
				res["tmux_session_id"] = tmuxSID
			}
			if paneID != "" {
				res["pane"] = paneID
			}
			return "gone", res
		case "found":
			s.newAgents.clearUncertainForRun(who, run)
			delete(out, "unconfirmed")
			pu, _ := out["prompt_unknown"].(bool)
			if ps, ok := out["prompt_sent"].(bool); ok && !ps && !pu && run.prompt != "" {
				out["prompt"] = run.prompt
			}
			if run.rewindBack > 0 {
				if rw, ok := out["rewound"].(bool); !ok || !rw {
					out["rewound"] = false
				}
			}
			return "found", out
		default:
			return "uncertain", nil
		}
	}
	paneID, _ := out["pane"].(string)
	if paneID == "" {
		paneID = run.pane
	}
	if paneID == "" {
		return "not_found", nil
	}
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		return "uncertain", nil
	}
	snap := s.liveSnapshotForNewAgentCheck(ctx, sess, socket)
	if snap == nil {
		return "uncertain", nil
	}
	ws, _ := out["workspace"].(string)
	if ws == "" {
		ws = run.workspace
	}
	p, exists := findExactHerdrPaneInSnap(snap, paneID)
	if !exists || p.AgentStatus == herdr.StatusGone {
		s.newAgents.clearUncertainForRun(who, run)
		return "gone", map[string]any{
			"workspace": ws,
			"pane":      paneID,
		}
	}
	termOK, termKnown := herdrPaneMatchesTerminal(p, run.termID)
	if !termKnown {
		return "uncertain", nil
	}
	if !termOK || !herdrPaneMatchesKind(p, run.kind) {
		s.newAgents.clearUncertainForRun(who, run)
		return "gone", map[string]any{
			"workspace": ws,
			"pane":      paneID,
		}
	}
	s.newAgents.clearUncertainForRun(who, run)
	s.herdrSocks.poke(sess.ID)
	pu, _ := out["prompt_unknown"].(bool)
	if ps, ok := out["prompt_sent"].(bool); ok && !ps && !pu && run.prompt != "" {
		out["prompt"] = run.prompt
	}
	if run.rewindBack > 0 {
		if rw, ok := out["rewound"].(bool); !ok || !rw {
			out["rewound"] = false
		}
	}
	return "found", out
}

// replayNewAgentRun handles a repeated POST /api/sessions/{id}/agents with the
// same idempotency key. For completed 200 OK records, it runs the same live
// verification as /agents/check before replaying 200, returning 410 gone (and
// clearing the stale record) if the agent is gone or 502 uncertain if a live
// snapshot/probe cannot be read.
func (s *Server) replayNewAgentRun(w http.ResponseWriter, r *http.Request, sess *term.Session, who, runKey string, existing *newAgentRun) {
	select {
	case <-existing.done:
	default:
		writeError(w, http.StatusConflict, "in_progress", "this agent is still being started")
		return
	}
	if existing.status == http.StatusOK {
		st, payload := s.verifyCompletedNewAgentRun(r.Context(), sess, who, existing)
		switch st {
		case "found":
			writeJSON(w, http.StatusOK, payload)
		case "gone", "not_found":
			s.newAgents.deleteRun(runKey, existing)
			extra := payload
			if extra == nil {
				extra = map[string]any{}
			}
			writeErrorExtra(w, http.StatusGone, "gone", "the previously started agent is no longer running", extra)
		default:
			extra := map[string]any{}
			if existing.workspace != "" {
				extra["workspace"] = existing.workspace
			}
			if existing.pane != "" {
				extra["pane"] = existing.pane
			}
			writeErrorExtra(w, http.StatusBadGateway, "uncertain", "cannot verify whether the previously started agent is still running", extra)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(existing.status)
	_, _ = w.Write(existing.body)
}

// reconcileCodexForkAfter runs at most one catch-up Codex rename/rewind for a
// herdr Codex fork that originally returned 502 unknown before codexForkAfter
// ran, using the exact same herdrRewindPaneOf + codexForkOf + codexForkAfter
// verification path as a normal fork.
func (s *Server) reconcileCodexForkAfter(ctx context.Context, sess *term.Session, socket, pane, agentStatus string, run *newAgentRun) (state string, rewound, cleared, named bool) {
	s.newAgents.mu.Lock()
	switch run.codexAfterState {
	case 2:
		rw, cl, nm := run.rewound, run.rewoundCleared, run.named
		s.newAgents.mu.Unlock()
		return "done", rw, cl, nm
	case 1:
		ch := run.codexAfterCh
		s.newAgents.mu.Unlock()
		waitCtx, cancel := context.WithTimeout(ctx, newAgentCheckWait)
		defer cancel()
		select {
		case <-ch:
			s.newAgents.mu.Lock()
			rw, cl, nm := run.rewound, run.rewoundCleared, run.named
			s.newAgents.mu.Unlock()
			return "done", rw, cl, nm
		case <-waitCtx.Done():
			return "in_progress", false, false, false
		}
	}
	run.codexAfterState = 1
	ch := make(chan struct{})
	run.codexAfterCh = ch
	s.newAgents.mu.Unlock()

	var rwDone, clDone, nmDone bool
	defer func() {
		s.newAgents.mu.Lock()
		run.rewound = rwDone
		run.rewoundCleared = clDone
		run.named = nmDone
		run.codexAfterState = 2
		close(ch)
		s.newAgents.mu.Unlock()
	}()

	// Only attempt catch-up when Codex is idle and we have the source session
	// UUID so herdrRewindPaneOf/codexForkOf can verify `codex fork <src>`.
	if run.resume == "" || (agentStatus != "" && agentStatus != herdr.StatusIdle) {
		return "done", false, false, false
	}
	how := agentStart{
		resume:      run.resume,
		fork:        true,
		back:        run.rewindBack,
		atText:      run.rewindAtText,
		atImages:    run.rewindAtImages,
		hasAtImages: run.rewindHasAtImages,
		clear:       run.rewindClear,
	}
	label := run.label
	if label == "" {
		label = agentLabel("", run.dir)
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), newAgentCodexAfterTimeout)
	defer cancel()
	hp, found := s.herdrRewindPaneOf(cctx, sess, socket, pane, run.resume)
	out := map[string]any{}
	s.codexForkAfter(cctx, out, hp, found, how, label, run.dir)
	nmDone, _ = out["named"].(bool)
	if run.rewindBack > 0 {
		rwDone, _ = out["rewound"].(bool)
		clDone, _ = out["rewound_cleared"].(bool)
	}
	return "done", rwDone, clDone, nmDone
}

// POST /api/sessions/{id}/agents/check
// Reconciles an uncertain new-agent start strictly by its server-recorded
// idempotency key. Never accepts an arbitrary client-supplied pane or guesses
// another pane by directory/kind/time.
func (s *Server) apiCheckNewAgent(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Key string `json:"key"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	if b.Key == "" || !newAgentKey.MatchString(b.Key) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		return
	}
	u := currentUser(r)
	sess, err := s.resolveWorkSession(u.ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	if sess.State() != term.StateRunning {
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		return
	}

	who := sess.ID + "\x00" + strconv.FormatInt(u.ID, 10)
	runKey := who + "\x00" + b.Key
	run := s.newAgents.lookup(runKey)
	if run == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		return
	}
	select {
	case <-run.done:
	default:
		// Still running: wait briefly in case it finishes right now.
		waitCtx, cancel := context.WithTimeout(r.Context(), newAgentCheckWait)
		select {
		case <-run.done:
			cancel()
		case <-waitCtx.Done():
			cancel()
			writeJSON(w, http.StatusOK, map[string]any{"status": "in_progress"})
			return
		}
	}

	// Definite failure recorded for this launch (including pre-pane 5xx errors
	// like herdr_unavailable or sftp_timeout).
	if run.definiteFail || (run.status >= 400 && run.status < 500 && run.status != http.StatusConflict) {
		s.newAgents.clearUncertainForRun(who, run)
		var errBody struct {
			Error   string         `json:"error"`
			Message string         `json:"message"`
			Extra   map[string]any `json:"extra"`
		}
		_ = json.Unmarshal(run.body, &errBody)
		if errBody.Error != "" {
			res := map[string]any{
				"status":  "failed",
				"error":   errBody.Error,
				"message": errBody.Message,
			}
			if errBody.Extra != nil {
				res["extra"] = errBody.Extra
			}
			writeJSON(w, http.StatusOK, res)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		return
	}

	// Completed 200 OK: verify live existence before returning found.
	if run.status == http.StatusOK {
		st, payload := s.verifyCompletedNewAgentRun(r.Context(), sess, who, run)
		switch st {
		case "found":
			payload["status"] = "found"
			writeJSON(w, http.StatusOK, payload)
		case "gone":
			payload["status"] = "gone"
			writeJSON(w, http.StatusOK, payload)
		case "uncertain":
			writeJSON(w, http.StatusOK, map[string]any{"status": "uncertain"})
		default:
			writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		}
		return
	}

	// Uncertain outcome (e.g. 502 unknown): only check the exact pane (and
	// terminal_id) created by the server for this launch using a live snapshot.
	// If pane creation itself was uncertain (run.pane == ""), do not guess.
	if run.pane == "" || run.isTmux {
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		return
	}
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "uncertain"})
		return
	}
	snap := s.liveSnapshotForNewAgentCheck(r.Context(), sess, socket)
	if snap == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "uncertain"})
		return
	}
	p, exists := findExactHerdrPaneInSnap(snap, run.pane)
	if !exists || p.AgentStatus == herdr.StatusGone {
		s.newAgents.clearUncertainForRun(who, run)
		writeJSON(w, http.StatusOK, map[string]any{
			"status":    "gone",
			"workspace": run.workspace,
			"pane":      run.pane,
		})
		return
	}
	termOK, termKnown := herdrPaneMatchesTerminal(p, run.termID)
	if !termKnown {
		writeJSON(w, http.StatusOK, map[string]any{"status": "uncertain"})
		return
	}
	if !termOK {
		s.newAgents.clearUncertainForRun(who, run)
		writeJSON(w, http.StatusOK, map[string]any{
			"status":    "gone",
			"workspace": run.workspace,
			"pane":      run.pane,
		})
		return
	}
	if !herdrPaneMatchesKind(p, run.kind) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		return
	}
	ws := p.WorkspaceID
	if ws == "" {
		ws = run.workspace
	}
	res := map[string]any{
		"status":    "found",
		"workspace": ws,
		"pane":      p.ID,
	}
	if run.codexFork && !run.isTmux {
		st, rewound, cleared, named := s.reconcileCodexForkAfter(r.Context(), sess, socket, p.ID, p.AgentStatus, run)
		if st == "in_progress" {
			writeJSON(w, http.StatusOK, map[string]any{"status": "in_progress"})
			return
		}
		res["named"] = named
		if run.rewindBack > 0 {
			res["rewound"] = rewound
			res["rewound_cleared"] = cleared
		}
	}
	s.newAgents.clearUncertainForRun(who, run)
	s.herdrSocks.poke(sess.ID)
	if run.wtPath != "" {
		res["worktree_path"] = run.wtPath
	}
	if run.wtBranch != "" {
		res["worktree_branch"] = run.wtBranch
	}
	if run.prompt != "" {
		// Snapshot-confirmed Devin launch never ran devinSendInitialPrompt, so
		// return the original prompt alongside prompt_sent=false for the draft.
		res["prompt_sent"] = false
		res["prompt"] = run.prompt
	}
	writeJSON(w, http.StatusOK, res)
}
