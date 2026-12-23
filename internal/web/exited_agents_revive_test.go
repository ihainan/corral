package web

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
)

func TestExitedAgentDismiss_HerdrTmuxPersistenceWatcherAndGuards(t *testing.T) {
	t.Run("dismiss_herdr_tmux_sqlite_and_dead_pane_no_resurrect", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		alice := h.admin()
		bob := h.member(alice, "bob")
		aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))
		hostID := mustCreateTestHost(t, alice, "revive-box", "10.0.15.1")

		times := &agentTimes{at: map[string]agentTime{}}
		h.srv.herdrSocks.setExitScope("herdr-sess-1", aliceID, hostID, "srv-revive", "default")

		const claudeSessionUUID = "11111111-1111-4111-8111-111111111111"

		// 1. Herdr live pane -> exits with dead pane snapshot.
		snapLive := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{{
				ID:           "w1:p1",
				WorkspaceID:  "w1",
				TerminalID:   "t-revive-1",
				Agent:        "claude",
				AgentStatus:  herdr.StatusWorking,
				AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: claudeSessionUUID},
				Cwd:          "/repo/app",
			}},
		}
		sum1 := summarize("default", snapLive, times, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-sess-1", &sum1)

		exitCode := 1
		h.srv.herdrSocks.recordExitEvent(h.srv, "herdr-sess-1", "w1:p1", "t-revive-1", &exitCode, "", "")

		snapDead := &herdr.Snapshot{
			HasEventSeq: true,
			EventSeq:    h.srv.herdrSocks.currentEventSeq("herdr-sess-1"),
			Workspaces:  []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{{
				ID:           "w1:p1",
				WorkspaceID:  "w1",
				TerminalID:   "t-revive-1",
				Agent:        "claude",
				AgentStatus:  herdr.StatusIdle,
				AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: claudeSessionUUID},
				Cwd:          "/repo/app",
				Exited:       true,
				ExitCode:     &exitCode,
			}},
		}
		sumDead := summarize("default", snapDead, times, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-sess-1", &sumDead)
		if len(sumDead.Workspaces) != 1 || len(sumDead.Workspaces[0].Agents) != 1 || !sumDead.Workspaces[0].Agents[0].Exited {
			t.Fatalf("expected 1 exited herdr agent before dismiss, got %+v", sumDead.Workspaces)
		}
		herdrInstID := sumDead.Workspaces[0].Agents[0].InstanceID
		if herdrInstID == "" {
			t.Fatalf("expected non-empty herdr instance_id")
		}

		// 2. Also record a standalone tmux exited agent in SQLite + manager.
		tmuxCode := 0
		tmuxInstID := "tmux:revive:%0#1"
		_, _, persisted := h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
			OwnerID:        aliceID,
			HostID:         hostID,
			InstanceID:     tmuxInstID,
			Backend:        store.PersistTmux,
			ServerKey:      "srv-tmux-1",
			MuxSession:     "work-tmux",
			PaneID:         "%0",
			StablePaneID:   "tmux:srv-tmux-1:%0",
			WorkspaceLabel: "work-tmux",
			Agent:          "codex",
			AgentSession:   "sess-codex-222",
			Title:          "Finished refactor",
			Cwd:            "/repo/codex",
			ExitCode:       &tmuxCode,
			Confidence:     exitConfExplicit,
			Source:         "wrapper:exit_file",
			Seq:            1,
			Round:          1,
			Seen:           true,
			ExitedAt:       time.Now().UnixMilli(),
		})
		if !persisted {
			t.Fatalf("expected standalone tmux record to persist")
		}

		// Verify GET /api/exited-agents lists both records.
		listBefore := alice.do("GET", "/api/exited-agents", nil)
		if listBefore.Status != http.StatusOK {
			t.Fatalf("GET /api/exited-agents = %d %s", listBefore.Status, listBefore.Body)
		}
		if got := len(listBefore.json()["agents"].([]any)); got != 2 {
			t.Fatalf("expected 2 exited agents before dismiss, got %d: %s", got, listBefore.Body)
		}

		// Validation guard: invalid instance_id -> 400 bad_request.
		badReq := alice.do("POST", "/api/exited-agents/dismiss", map[string]any{
			"instance_id": "bad id with spaces",
			"host_id":     hostID,
		})
		if badReq.Status != http.StatusBadRequest {
			t.Fatalf("invalid instance_id status = %d %s, want 400", badReq.Status, badReq.Body)
		}
		emptyReq := alice.do("POST", "/api/exited-agents/dismiss", map[string]any{
			"instance_id": "",
			"host_id":     hostID,
		})
		if emptyReq.Status != http.StatusBadRequest {
			t.Fatalf("empty instance_id status = %d %s, want 400", emptyReq.Status, emptyReq.Body)
		}

		// Cross-user isolation: bob cannot dismiss alice's record.
		bobResp := bob.do("POST", "/api/exited-agents/dismiss", map[string]any{
			"instance_id": herdrInstID,
			"host_id":     hostID,
		})
		if bobResp.Status != http.StatusOK || bobResp.json()["dismissed"].(bool) {
			t.Fatalf("bob dismiss must return dismissed=false, got %d %s", bobResp.Status, bobResp.Body)
		}

		// Session mismatch guard: wrong session must NOT dismiss.
		mismatchResp := alice.do("POST", "/api/exited-agents/dismiss", map[string]any{
			"instance_id": herdrInstID,
			"host_id":     hostID,
			"session":     "sess-wrong-999",
		})
		if mismatchResp.Status != http.StatusOK || mismatchResp.json()["dismissed"].(bool) {
			t.Fatalf("session mismatch dismiss must return dismissed=false, got %d %s", mismatchResp.Status, mismatchResp.Body)
		}

		// Dismiss herdr record with matching session -> dismissed=true.
		okHerdr := alice.do("POST", "/api/exited-agents/dismiss", map[string]any{
			"instance_id": herdrInstID,
			"host_id":     hostID,
			"session":     claudeSessionUUID,
		})
		if okHerdr.Status != http.StatusOK || !okHerdr.json()["dismissed"].(bool) {
			t.Fatalf("herdr dismiss failed: %d %s", okHerdr.Status, okHerdr.Body)
		}

		// Re-decorating with the SAME dead-pane herdr snapshot MUST NOT resurrect the dismissed row!
		sumAfterDismiss := summarize("default", snapDead, times, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-sess-1", &sumAfterDismiss)
		for _, ws := range sumAfterDismiss.Workspaces {
			for _, ag := range ws.Agents {
				if ag.InstanceID == herdrInstID || ag.Exited {
					t.Fatalf("dismissed dead-pane herdr record resurrected in decorateExitsWithServer: %+v", ag)
				}
			}
		}

		// Dismiss standalone tmux record WITHOUT host_id (host_id=0 lookup path).
		okTmux := alice.do("POST", "/api/exited-agents/dismiss", map[string]any{
			"instance_id": tmuxInstID,
			"session":     "sess-codex-222",
		})
		if okTmux.Status != http.StatusOK || !okTmux.json()["dismissed"].(bool) {
			t.Fatalf("standalone tmux dismiss (host_id=0) failed: %d %s", okTmux.Status, okTmux.Body)
		}

		// Idempotent repeat dismiss returns dismissed=false.
		again := alice.do("POST", "/api/exited-agents/dismiss", map[string]any{
			"instance_id": tmuxInstID,
			"host_id":     hostID,
		})
		if again.Status != http.StatusOK || again.json()["dismissed"].(bool) {
			t.Fatalf("repeat dismiss should return dismissed=false, got %d %s", again.Status, again.Body)
		}

		// GET /api/exited-agents now returns 0 records.
		listAfter := alice.do("GET", "/api/exited-agents", nil)
		if got := len(listAfter.json()["agents"].([]any)); got != 0 {
			t.Fatalf("expected 0 exited agents after dismiss, got %d: %s", got, listAfter.Body)
		}

		// Restart gateway on the same SQLite store -> dismissed records MUST stay deleted!
		h.restart()
		listRestart := alice.do("GET", "/api/exited-agents", nil)
		if listRestart.Status != http.StatusOK {
			t.Fatalf("GET /api/exited-agents after restart = %d %s", listRestart.Status, listRestart.Body)
		}
		if got := len(listRestart.json()["agents"].([]any)); got != 0 {
			t.Fatalf("dismissed records resurrected after restart: %d %s", got, listRestart.Body)
		}
	})

	t.Run("flag_off_returns_404", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = false })
		me := h.admin()
		resp := me.do("POST", "/api/exited-agents/dismiss", map[string]any{
			"instance_id": "tmux:1:%0#1",
		})
		if resp.Status != http.StatusNotFound {
			t.Fatalf("Flag-OFF POST /api/exited-agents/dismiss = %d %s, want 404", resp.Status, resp.Body)
		}
	})
}
