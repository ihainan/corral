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
	"github.com/ihainan/corral/internal/term"
)

func herdrSnapshotPaneSet(snap *herdr.Snapshot) map[string]bool {
	if snap == nil {
		return nil
	}
	out := make(map[string]bool, len(snap.Panes)+len(snap.Agents))
	for _, p := range snap.Panes {
		if p.ID != "" {
			out[p.ID] = true
		}
	}
	for _, p := range snap.Agents {
		if p.ID != "" {
			out[p.ID] = true
		}
	}
	return out
}

func herdrPaneMatchesKind(p herdr.Pane, kind string) bool {
	want := strings.ToLower(strings.TrimSpace(kind))
	if want == "" {
		return false
	}
	got := strings.ToLower(strings.TrimSpace(p.Agent))
	return got == want
}

func cleanAgentPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" {
		return "~"
	}
	if strings.HasPrefix(p, "~/") {
		return "~" + path.Clean("/"+p[2:])
	}
	if strings.HasPrefix(p, "/") {
		return path.Clean(p)
	}
	return p
}

// herdrPaneMatchesDir compares a pane's working directory against the requested
// dir. Supports exact cleaned-path match and ~/... matching /home/<u|root>/...
// or /Users/<u>/... when the caller passed an unexpanded home-relative path.
func herdrPaneMatchesDir(p herdr.Pane, wantDir string) bool {
	want := cleanAgentPath(wantDir)
	if want == "" {
		return false
	}
	candidates := []string{cleanAgentPath(p.WorkCwd()), cleanAgentPath(p.Cwd)}
	for _, got := range candidates {
		if got == "" {
			continue
		}
		if got == want {
			return true
		}
		if strings.HasPrefix(want, "~/") || want == "~" {
			suffix := strings.TrimPrefix(want, "~")
			// Match /root<suffix>
			if got == path.Clean("/root"+suffix) {
				return true
			}
			// Match /home/<user><suffix> or /Users/<user><suffix>
			for _, prefix := range []string{"/home/", "/Users/"} {
				if rest, ok := strings.CutPrefix(got, prefix); ok {
					if slash := strings.IndexByte(rest, '/'); slash > 0 {
						if suffix != "" && rest[slash:] == suffix {
							return true
						}
					} else if rest != "" && suffix == "" {
						return true
					}
				}
			}
		}
	}
	return false
}

// findMatchingHerdrPaneInSnap checks first for an explicit paneID running kind
// (or matching startName), and otherwise searches for a newly created pane
// matching (dir, kind, startedAt) not present in knownPanes.
func findMatchingHerdrPaneInSnap(snap *herdr.Snapshot, bornAt map[string]int64, paneID, dir, kind, startName string, startedAt time.Time, knownPanes map[string]bool) (herdr.Pane, bool) {
	if snap == nil {
		return herdr.Pane{}, false
	}
	// Deduplicate agents + panes, preferring snap.Agents entries (richer metadata).
	seen := map[string]bool{}
	var all []herdr.Pane
	for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
		for _, p := range list {
			if p.ID == "" || seen[p.ID] {
				continue
			}
			seen[p.ID] = true
			all = append(all, p)
		}
	}

	if paneID != "" {
		for _, p := range all {
			if p.ID != paneID {
				continue
			}
			if herdrPaneMatchesKind(p, kind) || (startName != "" && p.Name == startName && p.AgentStatus != "" && p.AgentStatus != herdr.StatusGone) {
				return p, true
			}
		}
	}

	// Fallback: match by (dir, kind, start time, not in knownPanes).
	sinceMs := int64(0)
	if !startedAt.IsZero() {
		sinceMs = startedAt.UnixMilli() - 5000 // allow small clock/watcher skew
	}
	var matches []herdr.Pane
	for _, p := range all {
		if !herdrPaneMatchesKind(p, kind) {
			continue
		}
		if p.AgentStatus == herdr.StatusGone {
			continue
		}
		if len(knownPanes) > 0 && knownPanes[p.ID] {
			continue
		}
		if !herdrPaneMatchesDir(p, dir) {
			continue
		}
		born := bornAt[p.ID]
		if sinceMs > 0 && born > 0 && born < sinceMs {
			continue
		}
		// Require at least one recency signal: either excluded from knownPanes
		// or born at/after sinceMs.
		if len(knownPanes) == 0 && (sinceMs <= 0 || born <= 0) {
			continue
		}
		matches = append(matches, p)
	}
	if len(matches) == 0 {
		return herdr.Pane{}, false
	}
	if len(matches) == 1 {
		return matches[0], true
	}
	// Multiple new matching panes: pick the newest by bornAt if strictly newest.
	bestIdx := -1
	var bestBorn int64
	tie := false
	for i, p := range matches {
		b := bornAt[p.ID]
		if b > bestBorn {
			bestBorn = b
			bestIdx = i
			tie = false
		} else if b == bestBorn && b > 0 {
			tie = true
		}
	}
	if bestIdx >= 0 && bestBorn > 0 && !tie {
		return matches[bestIdx], true
	}
	return herdr.Pane{}, false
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

// confirmHerdrAgentStarted verifies with herdr whether an agent whose start
// result was uncertain actually started in pane (or in a matching newly born
// pane). Runs on a fresh bounded context so an expired start ctx cannot skip
// verification.
func (s *Server) confirmHerdrAgentStarted(sess *term.Session, socket, pane, dir, kind, startName string, startedAt time.Time, knownPanes map[string]bool) (ws, paneID, termID string, ok bool) {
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
		bornAt := s.herdrSocks.lineageOf(sess.ID).bornTimes()
		if p, found := findMatchingHerdrPaneInSnap(snap, bornAt, pane, dir, kind, startName, startedAt, knownPanes); found {
			return p.WorkspaceID, p.ID, p.TerminalID, true
		}
	}
	return "", "", "", false
}

// POST /api/sessions/{id}/agents/check
// Reconciles an uncertain new-agent start (e.g. after frontend/proxy timeout or
// unknown response) by first checking the server's idempotency record for key
// and, if still unresolved, searching live herdr panes by (dir, kind, since).
func (s *Server) apiCheckNewAgent(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Key        string   `json:"key"`
		Dir        string   `json:"dir"`
		Kind       string   `json:"kind"`
		Since      int64    `json:"since"`
		KnownPanes []string `json:"known_panes"`
		Pane       string   `json:"pane"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	if b.Kind != "" && !agentKinds[b.Kind] {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid agent kind")
		return
	}
	if b.Pane != "" && !herdrPaneID.MatchString(b.Pane) {
		b.Pane = ""
	}
	if b.Key != "" && !newAgentKey.MatchString(b.Key) {
		b.Key = ""
	}
	dir := ""
	if b.Dir != "" {
		if cleaned, ok := agentDir(b.Dir); ok {
			dir = cleaned
		}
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

	// 1. Check the in-memory idempotency record for this launch key.
	if b.Key != "" {
		who := sess.ID + "\x00" + strconv.FormatInt(u.ID, 10)
		key := who + "\x00" + b.Key
		if run := s.newAgents.lookup(key); run != nil {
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
			if run.status == http.StatusOK {
				var out map[string]any
				if json.Unmarshal(run.body, &out) == nil && out != nil {
					out["status"] = "found"
					writeJSON(w, http.StatusOK, out)
					return
				}
			} else if run.status >= 400 && run.status < 500 && run.status != http.StatusConflict {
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
			} else if run.status == http.StatusBadGateway && b.Pane == "" {
				var errBody struct {
					Extra struct {
						Pane string `json:"pane"`
					} `json:"extra"`
				}
				if json.Unmarshal(run.body, &errBody) == nil && herdrPaneID.MatchString(errBody.Extra.Pane) {
					b.Pane = errBody.Extra.Pane
				}
			}
		}
	}

	// 2. For herdr sessions, search live panes by (pane, dir, kind, since).
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" || (b.Pane == "" && (dir == "" || b.Kind == "")) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
		return
	}
	known := make(map[string]bool, len(b.KnownPanes))
	for _, p := range b.KnownPanes {
		if herdrPaneID.MatchString(p) {
			known[p] = true
		}
	}
	var startedAt time.Time
	if b.Since > 0 {
		startedAt = time.UnixMilli(b.Since)
	}
	snap := s.snapshotForNewAgentCheck(r.Context(), sess, socket)
	bornAt := s.herdrSocks.lineageOf(sess.ID).bornTimes()
	if p, found := findMatchingHerdrPaneInSnap(snap, bornAt, b.Pane, dir, b.Kind, "", startedAt, known); found {
		s.herdrSocks.poke(sess.ID)
		writeJSON(w, http.StatusOK, map[string]any{
			"status":    "found",
			"workspace": p.WorkspaceID,
			"pane":      p.ID,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "not_found"})
}
