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
					"pane_id": "w9:p1", "workspace_id": "w9", "agent": "", "cwd": projDir,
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
						"pane_id": "w9:p1", "workspace_id": "w9", "agent": "codex", "agent_status": "idle", "cwd": projDir,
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
					"pane_id": "w9:p1", "workspace_id": "w9", "agent": "", "cwd": projDir,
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

		// Later, herdr recognizes devin in w9:p1.
		hd.setSnapshot(nil, []any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "agent": "devin", "agent_status": "idle", "cwd": projDir},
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
