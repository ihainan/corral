package web

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
)

func TestNewAgentConfirmOnUncertainHerdrStart(t *testing.T) {
	origStep := newAgentConfirmStep
	newAgentConfirmStep = 20 * time.Millisecond
	t.Cleanup(func() { newAgentConfirmStep = origStep })

	t.Run("transport error recovers when created pane is already running codex", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		// Simulate 7 existing panes in the same herdr session.
		hd.mu.Lock()
		for i := 1; i <= 7; i++ {
			id := "w" + string(rune('0'+i)) + ":p1"
			ws := "w" + string(rune('0'+i))
			hd.agents = append(hd.agents, map[string]any{
				"pane_id": id, "workspace_id": ws, "agent": "codex", "agent_status": "idle", "cwd": projDir,
			})
		}
		hd.mu.Unlock()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				// Agent actually started in w9:p1 before herdr returned a transport error.
				hd.mu.Lock()
				hd.agents = append(hd.agents, map[string]any{
					"pane_id": "w9:p1", "workspace_id": "w9", "agent": "codex", "agent_status": "idle", "cwd": projDir,
				})
				hd.mu.Unlock()
				return sshExecReply(`{"error":{"code":"transport_timeout","message":"socket closed while waiting"}}`+"\n", 1)
			}
			return nil
		})

		resp := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "confirm-codex-0001",
		})
		mustStatus(t, resp, http.StatusOK, "confirm started pane on transport timeout")
		body := resp.json()
		if body["pane"] != "w9:p1" || body["workspace"] != "w9" {
			t.Fatalf("got body=%+v, want workspace=w9 pane=w9:p1", body)
		}
	})

	t.Run("timeout with no running pane still returns 502 unknown with pane info", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				return sshExecReply(`{"error":{"code":"timeout","message":"timed out waiting for agent readiness"}}`+"\n", 1)
			}
			return nil
		})

		resp := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "timeout-codex-0002",
		})
		mustStatus(t, resp, http.StatusBadGateway, "unconfirmed timeout returns 502 unknown")
		body := resp.json()
		if body["error"] != "unknown" {
			t.Fatalf("got error=%v, want unknown", body["error"])
		}
		extra, _ := body["extra"].(map[string]any)
		if extra["pane"] != "w9:p1" || extra["workspace"] != "w9" {
			t.Fatalf("got extra=%+v, want workspace=w9 pane=w9:p1", extra)
		}
	})
}

func TestAPICheckNewAgentSlowAndRecentLookup(t *testing.T) {
	origCheckWait := newAgentCheckWait
	origStep := newAgentConfirmStep
	newAgentCheckWait = 80 * time.Millisecond
	newAgentConfirmStep = 15 * time.Millisecond
	t.Cleanup(func() {
		newAgentCheckWait = origCheckWait
		newAgentConfirmStep = origStep
	})

	t.Run("slow start reports in_progress then found via idempotency key", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		release := make(chan struct{})
		started := make(chan struct{})
		var once sync.Once
		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				return func(ch ssh.Channel) {
					defer ch.Close()
					once.Do(func() { close(started) })
					<-release
					_, _ = ch.Write([]byte(`{"result":{"ok":true}}` + "\n"))
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				}
			}
			return nil
		})

		launchDone := make(chan resp, 1)
		go func() {
			launchDone <- adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
				"dir":  projDir,
				"kind": "codex",
				"key":  "slow-codex-0003",
			})
		}()

		<-started
		// While slow start is still running, /agents/check reports in_progress.
		chk1 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key":   "slow-codex-0003",
			"dir":   projDir,
			"kind":  "codex",
			"since": time.Now().UnixMilli(),
		})
		mustStatus(t, chk1, http.StatusOK, "check while in progress")
		if chk1.json()["status"] != "in_progress" {
			t.Fatalf("got status=%v, want in_progress", chk1.json()["status"])
		}

		close(release)
		mustStatus(t, <-launchDone, http.StatusOK, "slow launch completes")

		// Now /agents/check recovers the confirmed pane via the key.
		chk2 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key":   "slow-codex-0003",
			"dir":   projDir,
			"kind":  "codex",
			"since": time.Now().UnixMilli(),
		})
		mustStatus(t, chk2, http.StatusOK, "check after completion")
		body := chk2.json()
		if body["status"] != "found" || body["pane"] != "w9:p1" || body["workspace"] != "w9" {
			t.Fatalf("got body=%+v, want status=found pane=w9:p1 workspace=w9", body)
		}
	})

	t.Run("lookup by dir kind and start time excludes existing panes and finds newly started one", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		known := make([]string, 0, 7)
		hd.mu.Lock()
		for i := 1; i <= 7; i++ {
			id := "w" + string(rune('0'+i)) + ":p1"
			ws := "w" + string(rune('0'+i))
			known = append(known, id)
			hd.agents = append(hd.agents, map[string]any{
				"pane_id": id, "workspace_id": ws, "agent": "codex", "agent_status": "idle", "cwd": projDir,
			})
		}
		hd.mu.Unlock()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, nil)
		since := time.Now().UnixMilli()

		// Before any new pane exists, check must NOT match any of the 7 pre-existing panes.
		chkBefore := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"dir":         projDir,
			"kind":        "codex",
			"since":       since,
			"known_panes": known,
		})
		mustStatus(t, chkBefore, http.StatusOK, "check before new pane")
		if chkBefore.json()["status"] != "not_found" {
			t.Fatalf("expected not_found before new pane, got %+v", chkBefore.json())
		}

		// A new codex pane appears in the target directory.
		hd.mu.Lock()
		hd.agents = append(hd.agents, map[string]any{
			"pane_id": "w8:p1", "workspace_id": "w8", "agent": "codex", "agent_status": "idle", "cwd": projDir,
		})
		hd.mu.Unlock()

		chkAfter := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"dir":         projDir,
			"kind":        "codex",
			"since":       since,
			"known_panes": known,
		})
		mustStatus(t, chkAfter, http.StatusOK, "check after new pane appears")
		body := chkAfter.json()
		if body["status"] != "found" || body["pane"] != "w8:p1" || body["workspace"] != "w8" {
			t.Fatalf("got %+v, want status=found pane=w8:p1 workspace=w8", body)
		}
	})
}

func TestFindMatchingHerdrPaneInSnap(t *testing.T) {
	now := time.Now()
	snap := &herdr.Snapshot{
		Agents: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", Cwd: "/home/alice/repo", AgentStatus: herdr.StatusIdle},
			{ID: "w2:p1", WorkspaceID: "w2", Agent: "claude", Cwd: "/home/alice/repo", AgentStatus: herdr.StatusIdle},
			{ID: "w8:p1", WorkspaceID: "w8", Agent: "codex", Cwd: "/home/alice/repo", AgentStatus: herdr.StatusIdle},
		},
	}
	born := map[string]int64{
		"w1:p1": now.Add(-10 * time.Minute).UnixMilli(),
		"w2:p1": now.Add(-1 * time.Second).UnixMilli(),
		"w8:p1": now.Add(500 * time.Millisecond).UnixMilli(),
	}

	// Matches ~/repo against /home/alice/repo and respects birth time > since.
	p, ok := findMatchingHerdrPaneInSnap(snap, born, "", "~/repo", "codex", "", now, nil)
	if !ok || p.ID != "w8:p1" {
		t.Fatalf("got (%+v, %v), want w8:p1", p, ok)
	}

	// Wrong kind does not match.
	if p2, ok2 := findMatchingHerdrPaneInSnap(snap, born, "", "~/repo", "opencode", "", now, nil); ok2 {
		t.Fatalf("unexpected match for opencode: %+v", p2)
	}
}
