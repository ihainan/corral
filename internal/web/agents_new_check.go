package web

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/term"
)

func herdrPaneMatchesKind(p herdr.Pane, kind string) bool {
	want := strings.ToLower(strings.TrimSpace(kind))
	if want == "" {
		return false
	}
	got := strings.ToLower(strings.TrimSpace(p.Agent))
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

// findExactHerdrPaneInSnap looks up the exact paneID in snap (preferring the
// richer entry in snap.Agents over snap.Panes). It never guesses another pane.
func findExactHerdrPaneInSnap(snap *herdr.Snapshot, paneID string) (herdr.Pane, bool) {
	if snap == nil || paneID == "" {
		return herdr.Pane{}, false
	}
	for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
		for _, p := range list {
			if p.ID == paneID {
				return p, true
			}
		}
	}
	return herdr.Pane{}, false
}

func (s *Server) resolveSessionHome(ctx context.Context, sess *term.Session) string {
	if sess == nil || sess.Client() == nil {
		return ""
	}
	if cached := s.newAgents.homeOf(sess.ID); cached != "" {
		return cached
	}
	var home string
	_ = s.withSFTP(ctx, sess, 5*time.Second, func(c *sftplite.Client) error {
		rp, err := c.RealPath(".")
		if err != nil {
			return err
		}
		if strings.HasPrefix(rp, "/") {
			home = path.Clean(rp)
		}
		return nil
	})
	if home != "" {
		s.newAgents.rememberHome(sess.ID, home)
	}
	return home
}

func (s *Server) snapshotForNewAgentCheck(ctx context.Context, sess *term.Session, socket string) *herdr.Snapshot {
	if socket != "" && sess != nil && sess.Client() != nil {
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		c, err := herdr.DialWait(dctx, sess.Client(), socket, 2*time.Second)
		if err == nil {
			snap, serr := c.Snapshot(dctx)
			c.Close()
			cancel()
			if serr == nil && snap != nil {
				return snap
			}
		} else {
			cancel()
		}
	}
	if sess != nil {
		if snap, ok := s.herdrSocks.snapshotOf(sess.ID); ok && snap != nil {
			return snap
		}
	}
	return nil
}

// confirmHerdrPaneStarted verifies with herdr whether the exact pane created
// for this launch is still present and running kind. Runs on a fresh bounded
// context so an expired start ctx cannot skip verification. Never matches a
// different pane.
func (s *Server) confirmHerdrPaneStarted(sess *term.Session, socket, pane, kind string) (ws, termID string, ok bool) {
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
		snap := s.snapshotForNewAgentCheck(ctx, sess, socket)
		if p, exists := findExactHerdrPaneInSnap(snap, pane); exists && p.AgentStatus != herdr.StatusGone && herdrPaneMatchesKind(p, kind) {
			return p.WorkspaceID, p.TerminalID, true
		}
	}
	return "", "", false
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
	sess, err := s.terms.Get(u.ID, r.PathValue("id"))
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

	// Definite failure recorded for this launch.
	if run.status >= 400 && run.status < 500 && run.status != http.StatusConflict {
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

	// Completed 200 OK: for herdr launches, verify the created pane is still
	// present in the current herdr snapshot before returning found.
	if run.status == http.StatusOK {
		var out map[string]any
		if json.Unmarshal(run.body, &out) != nil || out == nil {
			writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
			return
		}
		if run.isTmux {
			s.newAgents.clearUncertainForRun(who, run)
			out["status"] = "found"
			writeJSON(w, http.StatusOK, out)
			return
		}
		paneID, _ := out["pane"].(string)
		if paneID == "" {
			paneID = run.pane
		}
		socket := s.herdrSocks.get(sess.ID)
		if paneID == "" || socket == "" {
			writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
			return
		}
		snap := s.snapshotForNewAgentCheck(r.Context(), sess, socket)
		if snap == nil {
			writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
			return
		}
		p, exists := findExactHerdrPaneInSnap(snap, paneID)
		if !exists || p.AgentStatus == herdr.StatusGone {
			s.newAgents.clearUncertainForRun(who, run)
			ws, _ := out["workspace"].(string)
			if ws == "" {
				ws = run.workspace
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":    "gone",
				"workspace": ws,
				"pane":      paneID,
			})
			return
		}
		s.newAgents.clearUncertainForRun(who, run)
		s.herdrSocks.poke(sess.ID)
		out["status"] = "found"
		writeJSON(w, http.StatusOK, out)
		return
	}

	// Uncertain outcome (e.g. 502 unknown): only check the exact pane created
	// by the server for this launch. If pane creation itself was uncertain
	// (run.pane == ""), do not guess — return not_found.
	if run.pane == "" || run.isTmux {
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		return
	}
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		return
	}
	snap := s.snapshotForNewAgentCheck(r.Context(), sess, socket)
	if snap == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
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
	if !herdrPaneMatchesKind(p, run.kind) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		return
	}
	s.newAgents.clearUncertainForRun(who, run)
	s.herdrSocks.poke(sess.ID)
	ws := p.WorkspaceID
	if ws == "" {
		ws = run.workspace
	}
	res := map[string]any{
		"status":    "found",
		"workspace": ws,
		"pane":      p.ID,
	}
	if run.wtPath != "" {
		res["worktree_path"] = run.wtPath
	}
	if run.wtBranch != "" {
		res["worktree_branch"] = run.wtBranch
	}
	if run.hasPrompt {
		// Snapshot-confirmed Devin launch never ran devinSendInitialPrompt, so
		// explicitly inform the frontend to keep the prompt in the draft.
		res["prompt_sent"] = false
	}
	writeJSON(w, http.StatusOK, res)
}
