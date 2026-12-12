package web

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestNewAgentConfirmOnUncertainHerdrStart(t *testing.T) {
	origStep := newAgentConfirmStep
	newAgentConfirmStep = 20 * time.Millisecond
	t.Cleanup(func() { newAgentConfirmStep = origStep })

	t.Run("transport error recovers when the exact created pane is running codex", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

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
				// Agent actually started in the server-created pane w9:p1 before transport timeout.
				hd.mu.Lock()
				hd.agents = append(hd.agents, map[string]any{
					"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "codex", "agent_status": "idle", "cwd": projDir,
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

	t.Run("transport error does not hijack another pane in the same dir when created pane is still shell", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				// Created pane w9:p1 stays a shell, while another user/connection starts codex in w10:p1 in the same dir.
				hd.mu.Lock()
				hd.panes = append(hd.panes, map[string]any{
					"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "", "cwd": projDir,
				})
				hd.agents = append(hd.agents, map[string]any{
					"pane_id": "w10:p1", "workspace_id": "w10", "agent": "codex", "agent_status": "idle", "cwd": projDir,
				})
				hd.mu.Unlock()
				return sshExecReply(`{"error":{"code":"transport_timeout","message":"socket closed while waiting"}}`+"\n", 1)
			}
			return nil
		})

		resp := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "no-hijack-codex-0001",
		})
		mustStatus(t, resp, http.StatusBadGateway, "must not hijack w10:p1")
		if resp.json()["error"] != "unknown" {
			t.Fatalf("got error=%v, want unknown", resp.json()["error"])
		}

		// /agents/check for this key must also NOT match w10:p1.
		chk := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "no-hijack-codex-0001",
		})
		mustStatus(t, chk, http.StatusOK, "check returns 200")
		if chk.json()["status"] != "not_found" {
			t.Fatalf("check must not hijack other pane, got %+v", chk.json())
		}
	})

	t.Run("workspace creation uncertain does not guess any pane", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		hd.mu.Lock()
		hd.dropCreate = true
		hd.agents = append(hd.agents, map[string]any{
			"pane_id": "w10:p1", "workspace_id": "w10", "agent": "codex", "agent_status": "idle", "cwd": projDir,
		})
		hd.mu.Unlock()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, nil)
		resp := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "create-lost-0001",
		})
		mustStatus(t, resp, http.StatusBadGateway, "dropped workspace.create returns 502 unknown")
		chk := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "create-lost-0001",
		})
		mustStatus(t, chk, http.StatusOK, "check after dropped create")
		if chk.json()["status"] != "not_found" {
			t.Fatalf("must not guess pane when creation was uncertain, got %+v", chk.json())
		}
	})
}

func TestAPICheckNewAgentStrictKeyAndGone(t *testing.T) {
	origCheckWait := newAgentCheckWait
	origStep := newAgentConfirmStep
	newAgentCheckWait = 80 * time.Millisecond
	newAgentConfirmStep = 15 * time.Millisecond
	t.Cleanup(func() {
		newAgentCheckWait = origCheckWait
		newAgentConfirmStep = origStep
	})

	t.Run("rejects client-supplied pane and returns not_found for unknown key", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		hd.mu.Lock()
		hd.agents = append(hd.agents, map[string]any{
			"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "agent_status": "idle", "cwd": projDir,
		})
		hd.mu.Unlock()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, nil)

		// Sending arbitrary pane/kind must be rejected (400 bad_request).
		bad := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"pane": "w1:p1",
			"kind": "codex",
		})
		mustStatus(t, bad, http.StatusBadRequest, "arbitrary pane rejected")

		// Unknown launch key returns not_found even though w1:p1 is running codex.
		unk := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "never-started-key-0001",
		})
		mustStatus(t, unk, http.StatusOK, "unknown key returns 200")
		if unk.json()["status"] != "not_found" {
			t.Fatalf("got %+v, want status=not_found", unk.json())
		}
	})

	t.Run("slow start reports in_progress then found while pane exists then gone once closed", func(t *testing.T) {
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
					hd.mu.Lock()
					hd.agents = append(hd.agents, map[string]any{
						"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "codex", "agent_status": "idle", "cwd": projDir,
					})
					hd.mu.Unlock()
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
		chk1 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "slow-codex-0003",
		})
		mustStatus(t, chk1, http.StatusOK, "check while in progress")
		if chk1.json()["status"] != "in_progress" {
			t.Fatalf("got status=%v, want in_progress", chk1.json()["status"])
		}

		close(release)
		mustStatus(t, <-launchDone, http.StatusOK, "slow launch completes")

		// While w9:p1 is present in snapshot, check returns found.
		chk2 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "slow-codex-0003",
		})
		mustStatus(t, chk2, http.StatusOK, "check after completion")
		body := chk2.json()
		if body["status"] != "found" || body["pane"] != "w9:p1" || body["workspace"] != "w9" {
			t.Fatalf("got body=%+v, want status=found pane=w9:p1 workspace=w9", body)
		}

		// Close w9:p1 in herdr; subsequent check must report gone, not found.
		hd.setSnapshot(nil, nil)
		chk3 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "slow-codex-0003",
		})
		mustStatus(t, chk3, http.StatusOK, "check after pane closed")
		if chk3.json()["status"] != "gone" {
			t.Fatalf("got body=%+v, want status=gone", chk3.json())
		}
	})

	t.Run("snapshot-confirmed Devin launch returns prompt_sent=false", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				// Pane w9:p1 is still a shell when herdr times out.
				hd.mu.Lock()
				hd.panes = append(hd.panes, map[string]any{
					"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "", "cwd": projDir,
				})
				hd.mu.Unlock()
				return sshExecReply(`{"error":{"code":"timeout","message":"timed out waiting for agent readiness"}}`+"\n", 1)
			}
			return nil
		})

		resp := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":    projDir,
			"kind":   "devin",
			"prompt": "please check the failing test",
			"key":    "devin-uncertain-0001",
		})
		mustStatus(t, resp, http.StatusBadGateway, "devin timeout returns 502 unknown")

		// Later, herdr recognizes devin in w9:p1 with the same terminal_id.
		hd.setSnapshot(nil, []any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "devin", "agent_status": "idle", "cwd": projDir},
		})

		chk := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "devin-uncertain-0001",
		})
		mustStatus(t, chk, http.StatusOK, "devin snapshot check succeeds")
		body := chk.json()
		if body["status"] != "found" || body["pane"] != "w9:p1" {
			t.Fatalf("got body=%+v, want status=found pane=w9:p1", body)
		}
		if body["prompt_sent"] != false {
			t.Fatalf("snapshot-confirmed devin launch must return prompt_sent=false, got %+v", body)
		}
		if body["prompt"] != "please check the failing test" {
			t.Fatalf("snapshot-confirmed devin launch must return original prompt, got %+v", body)
		}
	})
}

func TestNewAgentServerDuplicateGuard(t *testing.T) {
	origStep := newAgentConfirmStep
	origTTL := newAgentUncertainTTL
	newAgentConfirmStep = 15 * time.Millisecond
	t.Cleanup(func() {
		newAgentConfirmStep = origStep
		newAgentUncertainTTL = origTTL
	})

	t.Run("blocks repeat start across ~/repo and absolute path until confirmed or cleared", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		homeDir := t.TempDir()
		repoDir := filepath.Join(homeDir, "repo")
		if err := os.MkdirAll(repoDir, 0o755); err != nil {
			t.Fatal(err)
		}

		failMode := "timeout"
		sessID := herdrExecEnv(t, h, adm, hd, homeDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				switch failMode {
				case "timeout":
					hd.setSnapshot([]any{
						map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "agent": "", "cwd": repoDir},
					}, nil)
					return sshExecReply(`{"error":{"code":"timeout","message":"timed out"}}`+"\n", 1)
				case "ok":
					hd.setSnapshot(nil, []any{
						map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "agent": "codex", "agent_status": "idle", "cwd": repoDir},
					})
					return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
				}
			}
			return nil
		})

		// First launch using "~/repo" ends with 502 unknown.
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  "~/repo",
			"kind": "codex",
			"key":  "dup-guard-key-0001",
		})
		mustStatus(t, r1, http.StatusBadGateway, "first launch uncertain")

		// Second launch using equivalent absolute path and a new key gets 409 recent_uncertain.
		r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  repoDir + "/",
			"kind": "codex",
			"key":  "dup-guard-key-0002",
		})
		mustStatus(t, r2, http.StatusConflict, "equivalent absolute path blocked by recent_uncertain")
		b2 := r2.json()
		if b2["error"] != "recent_uncertain" {
			t.Fatalf("got error=%v, want recent_uncertain", b2["error"])
		}
		extra, _ := b2["extra"].(map[string]any)
		if extra["key"] != "dup-guard-key-0001" || extra["pane"] != "w9:p1" {
			t.Fatalf("got extra=%+v, want key=dup-guard-key-0001 pane=w9:p1", extra)
		}

		// Different agent kind in the same folder is NOT blocked.
		failMode = "ok"
		rOtherKind := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  repoDir,
			"kind": "claude",
			"key":  "dup-guard-claude-0001",
		})
		mustStatus(t, rOtherKind, http.StatusOK, "different kind is not blocked")

		// Confirming duplicate with confirm_duplicate=true succeeds and clears the guard.
		r3 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":               repoDir,
			"kind":              "codex",
			"key":               "dup-guard-key-0003",
			"confirm_duplicate": true,
		})
		mustStatus(t, r3, http.StatusOK, "confirm_duplicate=true proceeds")

		// After confirmed success, another start without confirm_duplicate is allowed.
		r4 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  "~/repo",
			"kind": "codex",
			"key":  "dup-guard-key-0004",
		})
		mustStatus(t, r4, http.StatusOK, "guard cleared after confirmed success")
	})

	t.Run("guard clears on check confirmation and expires after TTL", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		homeDir := t.TempDir()
		repoDir := filepath.Join(homeDir, "proj")
		if err := os.MkdirAll(repoDir, 0o755); err != nil {
			t.Fatal(err)
		}

		mode := "timeout"
		sessID := herdrExecEnv(t, h, adm, hd, homeDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				if mode == "timeout" {
					hd.setSnapshot([]any{
						map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "agent": "", "cwd": repoDir},
					}, nil)
					return sshExecReply(`{"error":{"code":"timeout","message":"timed out"}}`+"\n", 1)
				}
				hd.setSnapshot(nil, []any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "agent": "codex", "agent_status": "idle", "cwd": repoDir},
				})
				return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
			}
			return nil
		})

		// Launch with absolute path -> uncertain; retry with ~/proj -> 409.
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  repoDir,
			"kind": "codex",
			"key":  "dup-clear-key-0001",
		})
		mustStatus(t, r1, http.StatusBadGateway, "uncertain launch")

		rBlocked := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  "~/proj",
			"kind": "codex",
			"key":  "dup-clear-key-0002",
		})
		mustStatus(t, rBlocked, http.StatusConflict, "blocked by reverse ~/proj match")

		// Pane closes -> /agents/check returns gone and clears the guard.
		hd.setSnapshot(nil, nil)
		chk := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "dup-clear-key-0001",
		})
		mustStatus(t, chk, http.StatusOK, "check gone")
		if chk.json()["status"] != "gone" {
			t.Fatalf("got %+v, want status=gone", chk.json())
		}

		mode = "ok"
		rAfterGone := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  "~/proj",
			"kind": "codex",
			"key":  "dup-clear-key-0003",
		})
		mustStatus(t, rAfterGone, http.StatusOK, "guard cleared after gone")

		// Test TTL expiration.
		newAgentUncertainTTL = 40 * time.Millisecond
		mode = "timeout"
		rExp1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  repoDir,
			"kind": "codex",
			"key":  "dup-ttl-key-0001",
		})
		mustStatus(t, rExp1, http.StatusBadGateway, "uncertain with short TTL")
		time.Sleep(60 * time.Millisecond)

		mode = "ok"
		rExp2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  repoDir,
			"kind": "codex",
			"key":  "dup-ttl-key-0002",
		})
		mustStatus(t, rExp2, http.StatusOK, "expired guard allows launch")
	})
}

func TestNormalizeLaunchDir(t *testing.T) {
	cases := []struct {
		dir, home, want string
	}{
		{"~", "/home/alice", "/home/alice"},
		{"~/", "/home/alice", "/home/alice"},
		{"~/repo/", "/home/alice", "/home/alice/repo"},
		{"~/a/../repo", "/home/alice", "/home/alice/repo"},
		{"/home/alice/repo/", "/home/alice", "/home/alice/repo"},
		{"~/repo/", "", "~/repo"},
		{"~/", "", "~"},
	}
	for _, tc := range cases {
		if got := normalizeLaunchDir(tc.dir, tc.home); got != tc.want {
			t.Errorf("normalizeLaunchDir(%q, %q) = %q, want %q", tc.dir, tc.home, got, tc.want)
		}
	}

	aliases := uncertainDirAliases("/home/alice2/repo", "/home/alice")
	if len(aliases) != 1 || aliases[0] != "/home/alice2/repo" {
		t.Fatalf("prefix mismatch must not alias: got %+v", aliases)
	}
}

func TestAPICheckNewAgentReview2Fixes(t *testing.T) {
	origStep := newAgentConfirmStep
	origHomeFailTTL := newAgentHomeFailTTL
	newAgentConfirmStep = 15 * time.Millisecond
	t.Cleanup(func() {
		newAgentConfirmStep = origStep
		newAgentHomeFailTTL = origHomeFailTTL
	})

	t.Run("stale watcher snapshot never declares gone or found when live snapshot fails", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		startMode := "timeout"
		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				if startMode == "timeout" {
					hd.setSnapshot([]any{
						map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "", "cwd": projDir},
					}, nil)
					return sshExecReply(`{"error":{"code":"timeout","message":"timed out"}}`+"\n", 1)
				}
				hd.setSnapshot(nil, []any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "codex", "agent_status": "idle", "cwd": projDir},
				})
				return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
			}
			return nil
		})

		// First launch becomes uncertain while watcher still has an older snapshot without w9:p1.
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "stale-snap-key-0001",
		})
		mustStatus(t, r1, http.StatusBadGateway, "first launch uncertain")

		// Live snapshot now fails (simulating timeout / busy SSH channel).
		hd.mu.Lock()
		hd.failSnapshot = true
		hd.mu.Unlock()

		chk := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "stale-snap-key-0001",
		})
		mustStatus(t, chk, http.StatusOK, "check returns 200")
		if chk.json()["status"] != "uncertain" {
			t.Fatalf("live snapshot failure must return uncertain (not stale gone/found), got %+v", chk.json())
		}

		// Duplicate guard must STILL be active (not cleared on live snapshot failure).
		r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "stale-snap-key-0002",
		})
		mustStatus(t, r2, http.StatusConflict, "duplicate guard preserved after uncertain check")
		if r2.json()["error"] != "recent_uncertain" {
			t.Fatalf("got %+v, want recent_uncertain", r2.json())
		}

		// Reverse case: watcher snapshot contains w9:p1/t9, then pane closes, then live snapshot fails -> still uncertain, never found.
		startMode = "ok"
		hd.mu.Lock()
		hd.failSnapshot = false
		hd.mu.Unlock()
		hd.setSnapshot(nil, []any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "codex", "agent_status": "idle", "cwd": projDir},
		})
		r3 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":               projDir,
			"kind":              "codex",
			"key":               "stale-snap-key-0003",
			"confirm_duplicate": true,
		})
		mustStatus(t, r3, http.StatusOK, "confirmed launch returns 200")
		h.srv.herdrSocks.poke(sessID)
		eventually(t, "watcher caches w9:p1", func() bool {
			snap, ok := h.srv.herdrSocks.snapshotOf(sessID)
			if !ok || snap == nil {
				return false
			}
			_, exists := findExactHerdrPaneInSnap(snap, "w9:p1")
			return exists
		})
		hd.mu.Lock()
		hd.agents = nil
		hd.panes = nil
		hd.failSnapshot = true
		hd.mu.Unlock()

		chk2 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "stale-snap-key-0003",
		})
		mustStatus(t, chk2, http.StatusOK, "check returns 200")
		if chk2.json()["status"] != "uncertain" {
			t.Fatalf("closed pane with failed live snapshot must return uncertain (not stale found), got %+v", chk2.json())
		}
	})

	t.Run("reused pane ID with different terminal_id or non-matching foreground agent returns gone", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		mode := "timeout"
		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				if mode == "timeout" {
					hd.setSnapshot([]any{
						map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "", "cwd": projDir},
					}, nil)
					return sshExecReply(`{"error":{"code":"timeout","message":"timed out"}}`+"\n", 1)
				}
				hd.setSnapshot(nil, []any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t10", "agent": "codex", "agent_status": "idle", "cwd": projDir},
				})
				return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
			}
			return nil
		})

		// 1. 502 uncertain with terminal_id=t9; later w9:p1 is reused by terminal_id=t99 running codex -> gone.
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "term-reuse-502-0001",
		})
		mustStatus(t, r1, http.StatusBadGateway, "uncertain launch")

		hd.setSnapshot(nil, []any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t99", "agent": "codex", "agent_status": "idle", "cwd": projDir},
		})
		chk1 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "term-reuse-502-0001",
		})
		mustStatus(t, chk1, http.StatusOK, "check reused pane on 502")
		if chk1.json()["status"] != "gone" {
			t.Fatalf("reused pane with different terminal_id must return gone, got %+v", chk1.json())
		}

		// 2. 200 OK with terminal_id=t10 running codex.
		mode = "ok"
		hd.mu.Lock()
		hd.createTermID = "t10"
		hd.mu.Unlock()
		r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "term-reuse-200-0001",
		})
		mustStatus(t, r2, http.StatusOK, "launch 200 OK")

		// Same terminal_id but foreground is now plain shell -> gone (must not report found just because ID exists).
		hd.setSnapshot([]any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t10", "agent": "", "cwd": projDir},
		}, nil)
		chk2 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "term-reuse-200-0001",
		})
		mustStatus(t, chk2, http.StatusOK, "check 200 when shell only")
		if chk2.json()["status"] != "gone" {
			t.Fatalf("200 branch with plain shell foreground must return gone, got %+v", chk2.json())
		}

		// Reused pane ID with different terminal_id running codex -> gone.
		hd.setSnapshot(nil, []any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t11", "agent": "codex", "agent_status": "idle", "cwd": projDir},
		})
		chk3 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "term-reuse-200-0001",
		})
		mustStatus(t, chk3, http.StatusOK, "check 200 when terminal_id replaced")
		if chk3.json()["status"] != "gone" {
			t.Fatalf("200 branch with replaced terminal_id must return gone, got %+v", chk3.json())
		}
	})

	t.Run("old launch check never clears newer launch guard and pre-pane confirm failure preserves old guard", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				return sshExecReply(`{"error":{"code":"timeout","message":"timed out"}}`+"\n", 1)
			}
			return nil
		})

		// Launch A (w9:p1, t9) -> 502 unknown -> guard = A.
		hd.mu.Lock()
		hd.createWSID, hd.createPaneID, hd.createTermID = "w9", "w9:p1", "t9"
		hd.mu.Unlock()
		hd.setSnapshot([]any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "", "cwd": projDir},
		}, nil)
		rA := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "guard-key-aaaa-0001",
		})
		mustStatus(t, rA, http.StatusBadGateway, "launch A uncertain")

		// Launch B with confirm_duplicate fails BEFORE creating a pane (missing parent_pane -> 404).
		rPreFail := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":               projDir,
			"kind":              "codex",
			"key":               "guard-key-fail-0001",
			"confirm_duplicate": true,
			"placement":         "split",
			"parent_pane":       "w99:p9",
		})
		mustStatus(t, rPreFail, http.StatusNotFound, "pre-pane failure returns 404")

		// Guard A must still be intact!
		rCheckA := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "guard-key-probe-0001",
		})
		mustStatus(t, rCheckA, http.StatusConflict, "guard A preserved after pre-pane confirm failure")
		extraA, _ := rCheckA.json()["extra"].(map[string]any)
		if extraA["key"] != "guard-key-aaaa-0001" {
			t.Fatalf("got extra=%+v, want key=guard-key-aaaa-0001", extraA)
		}

		// Launch B with confirm_duplicate creates w10:p1/t10 and ALSO ends 502 unknown -> guard = B.
		hd.mu.Lock()
		hd.createWSID, hd.createPaneID, hd.createTermID = "w10", "w10:p1", "t10"
		hd.mu.Unlock()
		hd.setSnapshot([]any{
			map[string]any{"pane_id": "w10:p1", "workspace_id": "w10", "terminal_id": "t10", "agent": "", "cwd": projDir},
		}, nil)
		rB := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":               projDir,
			"kind":              "codex",
			"key":               "guard-key-bbbb-0002",
			"confirm_duplicate": true,
		})
		mustStatus(t, rB, http.StatusBadGateway, "launch B uncertain")

		// Now A's pane w9:p1 is gone, while B's w10:p1 is still in snapshot.
		// Checking A returns gone, and MUST NOT delete B's guard!
		chkA := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "guard-key-aaaa-0001",
		})
		mustStatus(t, chkA, http.StatusOK, "check A returns gone")
		if chkA.json()["status"] != "gone" {
			t.Fatalf("got %+v, want status=gone", chkA.json())
		}

		// Launch C without confirm_duplicate must still be blocked by B's guard!
		rC := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "guard-key-cccc-0003",
		})
		mustStatus(t, rC, http.StatusConflict, "B's guard must survive checking A")
		extraB, _ := rC.json()["extra"].(map[string]any)
		if extraB["key"] != "guard-key-bbbb-0002" {
			t.Fatalf("got extra=%+v, want key=guard-key-bbbb-0002", extraB)
		}
	})

	t.Run("fork omitting or mismatching dir resolves actual dir before duplicate guard", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		rootDir := t.TempDir()
		projDir := filepath.Join(rootDir, "work")
		otherDir := filepath.Join(rootDir, "other")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(otherDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sid := "11111111-2222-4333-8444-555555555566"
		logDir := filepath.Join(rootDir, ".claude", "projects", "-work")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(logDir, sid+".jsonl")
		logLine := `{"type":"user","uuid":"22222222-2222-4333-8444-555555555566","cwd":"` + projDir + `","message":{"role":"user","content":"hello"}}` + "\n"
		if err := os.WriteFile(logPath, []byte(logLine), 0o600); err != nil {
			t.Fatal(err)
		}

		mode := "timeout"
		sessID := herdrExecEnv(t, h, adm, hd, rootDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, sid+".jsonl") && strings.Contains(cmd, "find ") {
				return sshExecReply(logPath+"\n", 0)
			}
			if strings.Contains(cmd, "herdr agent start") {
				if mode == "timeout" {
					hd.setSnapshot([]any{
						map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "", "cwd": projDir},
					}, nil)
					return sshExecReply(`{"error":{"code":"timeout","message":"timed out"}}`+"\n", 1)
				}
				hd.setSnapshot(nil, []any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "claude", "agent_status": "idle", "cwd": projDir},
				})
				return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
			}
			if strings.Contains(cmd, logPath) {
				if strings.Contains(cmd, "dd ") || strings.Contains(cmd, "head -c") {
					return sshExecReply("ok\n", 0)
				}
				return sshExecReply("128\n", 0)
			}
			return nil
		})

		// First fork omits dir -> resolves projDir via forkSource -> ends 502 unknown -> records guard under projDir.
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"kind":   "claude",
			"resume": sid,
			"fork":   true,
			"key":    "fork-dup-key-0001",
		})
		mustStatus(t, r1, http.StatusBadGateway, "first fork uncertain")

		// Retry omitting dir with a new key MUST be blocked with 409 recent_uncertain.
		r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"kind":   "claude",
			"resume": sid,
			"fork":   true,
			"key":    "fork-dup-key-0002",
		})
		mustStatus(t, r2, http.StatusConflict, "fork retry omitting dir blocked")
		if r2.json()["error"] != "recent_uncertain" {
			t.Fatalf("got %+v, want recent_uncertain", r2.json())
		}

		// Retry supplying a DIFFERENT dir MUST ALSO be blocked because forkSource resolves to projDir.
		r3 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":    otherDir,
			"kind":   "claude",
			"resume": sid,
			"fork":   true,
			"key":    "fork-dup-key-0003",
		})
		mustStatus(t, r3, http.StatusConflict, "fork retry with mismatched dir blocked")
		if r3.json()["error"] != "recent_uncertain" {
			t.Fatalf("got %+v, want recent_uncertain", r3.json())
		}

		// Confirming duplicate succeeds.
		mode = "ok"
		r4 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"kind":              "claude",
			"resume":            sid,
			"fork":              true,
			"key":               "fork-dup-key-0004",
			"confirm_duplicate": true,
		})
		mustStatus(t, r4, http.StatusOK, "confirmed fork succeeds")
	})

	t.Run("absolute path hot path does not resolve home; failure cached; session close clears caches", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				hd.setSnapshot(nil, []any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "codex", "agent_status": "idle", "cwd": projDir},
				})
				return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
			}
			return nil
		})

		// Normal launch with absolute path must NOT populate home cache (no extra SFTP RealPath call).
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "hotpath-abs-0001",
		})
		mustStatus(t, r1, http.StatusOK, "abs path launch ok")
		if got := h.srv.newAgents.homeOf(sessID); got != "" {
			t.Fatalf("hot path absolute launch should not resolve/cache home, got %q", got)
		}

		// Failure caching for home resolution:
		newAgentHomeFailTTL = 50 * time.Millisecond
		h.srv.newAgents.rememberHomeFailure("sess-fail-test")
		if _, skip := h.srv.newAgents.homeLookup("sess-fail-test"); !skip {
			t.Fatalf("home failure backoff must skip retries within TTL")
		}
		time.Sleep(70 * time.Millisecond)
		if _, skip := h.srv.newAgents.homeLookup("sess-fail-test"); skip {
			t.Fatalf("home failure backoff must expire after TTL")
		}

		// Populate home cache + uncertain record for sessID, then close session -> both must be cleared.
		h.srv.newAgents.rememberHome(sessID, projDir)
		who := sessID + "\x001"
		h.srv.newAgents.markUncertain(who, &newAgentRun{
			sessionID: sessID,
			reqKey:    "close-cleanup-0001",
			dir:       projDir,
			kind:      "codex",
			pane:      "w9:p1",
		})
		if h.srv.newAgents.homeOf(sessID) == "" {
			t.Fatal("expected home cached before close")
		}

		delResp := adm.do("DELETE", "/api/sessions/"+sessID, nil)
		mustStatus(t, delResp, http.StatusOK, "close session")
		if got := h.srv.newAgents.homeOf(sessID); got != "" {
			t.Fatalf("home cache must be cleared on session close, got %q", got)
		}
		h.srv.newAgents.mu.Lock()
		remainingUncertain := 0
		for k := range h.srv.newAgents.uncertain {
			if strings.HasPrefix(k, sessID+"\x00") {
				remainingUncertain++
			}
		}
		h.srv.newAgents.mu.Unlock()
		if remainingUncertain != 0 {
			t.Fatalf("expected 0 uncertain records after session close, got %d", remainingUncertain)
		}
	})

	t.Run("tmux 200 OK check verifies live tmux session existence", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		projDir := t.TempDir()

		tmuxState := "alive"
		srv := h.sshServer(projDir)
		resolveCmd := tmuxResolveSessionByIDCommandWithSocket("$7", "")
		srv.HandleExec(func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "new-session -d -P") {
				return sshExecReply("session $7\npane %11 4321\nstarted\n", 0)
			}
			if cmd == resolveCmd {
				switch tmuxState {
				case "alive":
					return sshExecReply("$7 999 /tmp/tmux-1000/default\nproj-abcde\n", 0)
				case "gone":
					return sshExecReply("missing\n", 11)
				case "error":
					return sshExecReply("no_tmux\n", 13)
				}
			}
			return nil
		})
		hostResp := adm.do("POST", "/api/hosts", map[string]any{
			"name": "tmux-box", "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "tmux",
		})
		mustStatus(t, hostResp, 201, "create tmux host")
		sessResp := adm.do("POST", "/api/sessions", map[string]any{"host_id": int64(hostResp.json()["id"].(float64))})
		mustStatus(t, sessResp, 201, "open tmux session")
		sessID := sessResp.json()["id"].(string)

		// Launch succeeds with 200 OK.
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "tmux-live-check-0001",
		})
		mustStatus(t, r1, http.StatusOK, "tmux agent start ok")

		// 1. Alive tmux session -> found.
		chk1 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "tmux-live-check-0001",
		})
		mustStatus(t, chk1, http.StatusOK, "tmux check alive")
		if chk1.json()["status"] != "found" || chk1.json()["tmux_session_id"] != "$7" {
			t.Fatalf("got %+v, want status=found tmux_session_id=$7", chk1.json())
		}

		// 2. Transient probe failure (no_tmux / SSH failure) -> uncertain.
		tmuxState = "error"
		chk2 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "tmux-live-check-0001",
		})
		mustStatus(t, chk2, http.StatusOK, "tmux check transient error")
		if chk2.json()["status"] != "uncertain" {
			t.Fatalf("got %+v, want status=uncertain", chk2.json())
		}

		// 3. Killed tmux session (missing, exit 11) -> gone.
		tmuxState = "gone"
		chk3 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "tmux-live-check-0001",
		})
		mustStatus(t, chk3, http.StatusOK, "tmux check missing")
		if chk3.json()["status"] != "gone" {
			t.Fatalf("got %+v, want status=gone", chk3.json())
		}
	})
}

func TestNewAgentsConcurrentRace(t *testing.T) {
	a := &newAgents{}
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sessID := "sess-race"
			who := sessID + "\x001"
			for i := 0; i < 60; i++ {
				reqKey := "race-key-" + string(rune('a'+id)) + "-" + string(rune('0'+i%10)) + "0000"
				fullKey := who + "\x00" + reqKey
				_, _ = a.checkReplayOrBusy(fullKey, who)
				_ = a.needsHomeForUncertain(who, sessID, "~/repo")
				if i%5 == 0 {
					a.rememberHome(sessID, "/home/dev")
				} else if i%5 == 1 {
					a.rememberHomeFailure(sessID)
				}
				run, first, _, _ := a.takeWithOpts(fullKey, who, newAgentTakeOpts{
					sessionID:        sessID,
					userID:           1,
					reqKey:           reqKey,
					kind:             "codex",
					dir:              "/home/dev/repo",
					prompt:           "check status",
					confirmDuplicate: i%3 == 0,
				})
				if first && run != nil {
					a.setRunTarget(run, "w1", "w1:p1", "t1", "codex-abcde", "", "")
					status := http.StatusOK
					if i%2 == 0 {
						status = http.StatusBadGateway
					}
					a.finishRun(fullKey, who, run, status, []byte(`{"pane":"w1:p1"}`), false)
					a.clearUncertainForRun(who, run)
				}
				if i%15 == 0 {
					a.forgetSession(sessID)
				}
			}
		}(g)
	}
	wg.Wait()
}
