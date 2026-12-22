package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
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
		tokRe := regexp.MustCompile(`c[0-9a-f]{16}`)
		srv.HandleExec(func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "new-session -d -P") {
				if tok := tokRe.FindString(cmd); tok != "" {
					return sshExecReply(
						"---CORRAL-PROTO-BEGIN-"+tok+"---\n"+
							"outcome started\n"+
							"created v9\tcreated\t"+tok+"\t%11\t4321\t20000\tboot1\t999\t1700000000\t19990\t1700000000\t/home/dev/.cache/corral/exits\n"+
							"session $7\n"+
							"pane %11 4321\n"+
							"---CORRAL-PROTO-END-"+tok+"---\n"+
							"started\n",
						0,
					)
				}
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

func TestAPICheckNewAgentReview3Fixes(t *testing.T) {
	origStep := newAgentConfirmStep
	origRewindStep := codexRewindStep
	origPaneStep := herdrRewindPaneStep
	origDirStat := newAgentDirStatLimit
	newAgentConfirmStep = 15 * time.Millisecond
	codexRewindStep = 10 * time.Millisecond
	herdrRewindPaneStep = 15 * time.Millisecond
	t.Cleanup(func() {
		newAgentConfirmStep = origStep
		codexRewindStep = origRewindStep
		herdrRewindPaneStep = origPaneStep
		newAgentDirStatLimit = origDirStat
	})

	t.Run("pre-pane herdr_unavailable 502 is definite failure: no guard and immediate retry with new key succeeds", func(t *testing.T) {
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

		// Simulate herdr unreachable before workspace.create (502 herdr_unavailable).
		h.srv.herdrSocks.set(sessID, filepath.Join(t.TempDir(), "missing.sock"))
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "prepane-fail-0001",
		})
		mustStatus(t, r1, http.StatusBadGateway, "unreachable herdr returns 502")
		if r1.json()["error"] != "herdr_unavailable" {
			t.Fatalf("got error=%v, want herdr_unavailable", r1.json()["error"])
		}

		// /agents/check on that key reports definite failed (not not_found/uncertain).
		chk := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "prepane-fail-0001",
		})
		mustStatus(t, chk, http.StatusOK, "check pre-pane fail")
		if chk.json()["status"] != "failed" || chk.json()["error"] != "herdr_unavailable" {
			t.Fatalf("got %+v, want status=failed error=herdr_unavailable", chk.json())
		}

		// Restore herdr and retry with a fresh key (no confirm_duplicate): must succeed without 409 recent_uncertain.
		h.srv.herdrSocks.set(sessID, hd.path)
		r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "prepane-retry-0002",
		})
		mustStatus(t, r2, http.StatusOK, "retry with new key succeeds immediately")
		if r2.json()["pane"] != "w9:p1" {
			t.Fatalf("got %+v, want pane=w9:p1", r2.json())
		}
	})

	t.Run("replaying cached 200 verifies live herdr pane: alive replays 200, snapshot error returns uncertain, closed returns gone and clears record", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		var startCalls atomic.Int32
		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				startCalls.Add(1)
				hd.setSnapshot(nil, []any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "codex", "agent_status": "idle", "cwd": projDir},
				})
				return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
			}
			return nil
		})

		// Initial launch succeeds (200 OK).
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "replay-live-0001",
		})
		mustStatus(t, r1, http.StatusOK, "initial launch 200")
		if startCalls.Load() != 1 {
			t.Fatalf("startCalls=%d, want 1", startCalls.Load())
		}

		// 1. Replay same key while pane/terminal/agent still live -> replays 200 without starting a second agent.
		rAlive := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "replay-live-0001",
		})
		mustStatus(t, rAlive, http.StatusOK, "replay while live returns 200")
		if rAlive.json()["pane"] != "w9:p1" || startCalls.Load() != 1 {
			t.Fatalf("got %+v startCalls=%d, want pane=w9:p1 startCalls=1", rAlive.json(), startCalls.Load())
		}

		// 2. Replay same key when live snapshot fails -> 502 uncertain (record kept, no second start).
		hd.mu.Lock()
		hd.failSnapshot = true
		hd.mu.Unlock()
		rUnc := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "replay-live-0001",
		})
		mustStatus(t, rUnc, http.StatusBadGateway, "replay with failed live snapshot returns 502")
		if rUnc.json()["error"] != "uncertain" || startCalls.Load() != 1 {
			t.Fatalf("got %+v startCalls=%d, want error=uncertain startCalls=1", rUnc.json(), startCalls.Load())
		}

		// 3. Pane replaced by different terminal_id -> replay returns 410 gone and deletes cached record.
		hd.mu.Lock()
		hd.failSnapshot = false
		hd.mu.Unlock()
		hd.setSnapshot(nil, []any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t99", "agent": "codex", "agent_status": "idle", "cwd": projDir},
		})
		rGone := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "replay-live-0001",
		})
		mustStatus(t, rGone, http.StatusGone, "replay after terminal_id changed returns 410 gone")
		if rGone.json()["error"] != "gone" {
			t.Fatalf("got %+v, want error=gone", rGone.json())
		}
		if startCalls.Load() != 1 {
			t.Fatalf("must not launch a second agent when returning gone, startCalls=%d", startCalls.Load())
		}

		// Cached record must have been deleted: /agents/check now returns not_found.
		chkAfterGone := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "replay-live-0001",
		})
		mustStatus(t, chkAfterGone, http.StatusOK, "check after gone cleared record")
		if chkAfterGone.json()["status"] != "not_found" {
			t.Fatalf("expected cached record cleared after replay gone, got %+v", chkAfterGone.json())
		}
	})

	t.Run("replaying cached 200 tmux verifies live session: alive 200, error uncertain, missing 410 gone", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		projDir := t.TempDir()

		tmuxState := "alive"
		var startCalls atomic.Int32
		srv := h.sshServer(projDir)
		resolveCmd := tmuxResolveSessionByIDCommandWithSocket("$8", "")
		tokRe := regexp.MustCompile(`c[0-9a-f]{16}`)
		srv.HandleExec(func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "new-session -d -P") {
				startCalls.Add(1)
				if tok := tokRe.FindString(cmd); tok != "" {
					return sshExecReply(
						"---CORRAL-PROTO-BEGIN-"+tok+"---\n"+
							"outcome started\n"+
							"created v9\tcreated\t"+tok+"\t%12\t4322\t20000\tboot1\t999\t1700000000\t19990\t1700000000\t/home/dev/.cache/corral/exits\n"+
							"session $8\n"+
							"pane %12 4322\n"+
							"---CORRAL-PROTO-END-"+tok+"---\n"+
							"started\n",
						0,
					)
				}
				return sshExecReply("session $8\npane %12 4322\nstarted\n", 0)
			}
			if cmd == resolveCmd {
				switch tmuxState {
				case "alive":
					return sshExecReply("$8 999 /tmp/tmux-1000/default\nproj-abcde\n", 0)
				case "gone":
					return sshExecReply("missing\n", 11)
				case "error":
					return sshExecReply("no_tmux\n", 13)
				}
			}
			return nil
		})
		hostResp := adm.do("POST", "/api/hosts", map[string]any{
			"name": "tmux-replay-box", "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "tmux",
		})
		mustStatus(t, hostResp, 201, "create tmux host")
		sessResp := adm.do("POST", "/api/sessions", map[string]any{"host_id": int64(hostResp.json()["id"].(float64))})
		mustStatus(t, sessResp, 201, "open tmux session")
		sessID := sessResp.json()["id"].(string)

		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "tmux-replay-key-0001",
		})
		mustStatus(t, r1, http.StatusOK, "tmux launch ok")

		// Alive -> replays 200 without re-running new-session.
		r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "tmux-replay-key-0001",
		})
		mustStatus(t, r2, http.StatusOK, "tmux replay alive")
		if startCalls.Load() != 1 {
			t.Fatalf("startCalls=%d, want 1", startCalls.Load())
		}

		// Probe error -> 502 uncertain.
		tmuxState = "error"
		r3 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "tmux-replay-key-0001",
		})
		mustStatus(t, r3, http.StatusBadGateway, "tmux replay uncertain")
		if r3.json()["error"] != "uncertain" {
			t.Fatalf("got %+v, want error=uncertain", r3.json())
		}

		// Missing -> 410 gone and record cleared.
		tmuxState = "gone"
		r4 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "tmux-replay-key-0001",
		})
		mustStatus(t, r4, http.StatusGone, "tmux replay gone")
		if r4.json()["error"] != "gone" {
			t.Fatalf("got %+v, want error=gone", r4.json())
		}
		chk := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "tmux-replay-key-0001",
		})
		if chk.json()["status"] != "not_found" {
			t.Fatalf("expected cleared record after tmux replay gone, got %+v", chk.json())
		}
	})

	t.Run("codex fork-at-turn reconciled via /agents/check reports rewound=false when unsafe and safely catches up when verifiable", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		rootDir := t.TempDir()
		projDir := filepath.Join(rootDir, "work")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sid := "11111111-2222-4333-8444-555555555577"
		logDir := filepath.Join(rootDir, ".codex", "sessions", "2026", "12", "13")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(logDir, "rollout-2026-12-13T00-00-00-"+sid+".jsonl")
		metaLine := `{"type":"session_meta","payload":{"id":"` + sid + `","cwd":"` + projDir + `"}}` + "\n"
		if err := os.WriteFile(logPath, []byte(metaLine), 0o600); err != nil {
			t.Fatal(err)
		}

		ansi := regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
		emptyBytes, err := os.ReadFile("testdata/codex-shapes/default.empty.ansi")
		if err != nil {
			t.Fatal(err)
		}
		draftBytes, err := os.ReadFile("testdata/codex-shapes/default.draft.ansi")
		if err != nil {
			t.Fatal(err)
		}
		emptyScreen := ansi.ReplaceAllString(string(emptyBytes), "")
		draftBase := ansi.ReplaceAllString(string(draftBytes), "")

		var (
			codexForkCmdOK atomic.Bool
			sendCount      atomic.Int32
			stageMu        sync.Mutex
			screenText     = emptyScreen
			paneTitle      = "work"
			renameTarget   string
			escCount       int
		)

		sessID := herdrExecEnv(t, h, adm, hd, rootDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, sid) && strings.Contains(cmd, "find ") {
				return sshExecReply(logPath+"\n", 0)
			}
			if strings.Contains(cmd, "herdr agent start") {
				// Return timeout before codexForkAfter runs; pane still shell initially.
				hd.setSnapshot([]any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "", "cwd": projDir},
				}, nil)
				return sshExecReply(`{"error":{"code":"timeout","message":"timed out waiting for codex"}}`+"\n", 1)
			}
			if strings.Contains(cmd, "exec python3 -I -c") && strings.Contains(cmd, "HERDR_SOCKET_PATH") {
				// codexPanesCommand response (17 \x1f-separated fields).
				rec := strings.Join([]string{
					"w9:p1", "4321", "98765", "1700000000", projDir, "", "", "", "", "", "1", "1", "", "0", "", "0", "\x02",
				}, "\x1f")
				return sshExecReply(rec+"\x00", 0)
			}
			if strings.Contains(cmd, "awk -v want=fork") {
				if codexForkCmdOK.Load() {
					return sshExecReply(sid+"\n", 0)
				}
				return sshExecReply("\n", 0)
			}
			if strings.Contains(cmd, "herdr pane send-text") || strings.Contains(cmd, "herdr pane send-keys") {
				sendCount.Add(1)
				stageMu.Lock()
				switch {
				case strings.Contains(cmd, "herdr pane send-text"):
					// Extract the "/rename <name>" argument from the single-quoted command.
					if idx := strings.Index(cmd, "/rename "); idx >= 0 {
						rest := cmd[idx:]
						if end := strings.IndexByte(rest, '\''); end > 0 {
							typed := rest[:end]
							renameTarget = strings.TrimPrefix(typed, "/rename ")
							screenText = strings.Replace(draftBase, "half typed draft", typed, 1)
						}
					}
				case strings.Contains(cmd, "herdr pane send-keys") && strings.Contains(cmd, "'enter'"):
					if renameTarget != "" && paneTitle == "work" {
						paneTitle = renameTarget + " | work"
						screenText = emptyScreen
					} else {
						screenText = strings.Replace(draftBase, "half typed draft", "fix the broken check", 1)
					}
				case strings.Contains(cmd, "herdr pane send-keys") && strings.Contains(cmd, "'esc'"):
					escCount++
					if escCount == 1 {
						screenText = emptyScreen + "\nesc again to edit previous message\n"
					} else {
						screenText = "Browsing transcript\n" + emptyScreen
					}
				case strings.Contains(cmd, "herdr pane send-keys") && strings.Contains(cmd, "'left'"):
					screenText = "Browsing transcript\n" + emptyScreen
				case strings.Contains(cmd, "herdr pane send-keys") && strings.Contains(cmd, "'ctrl+c'"):
					screenText = emptyScreen
				}
				curScreen := screenText
				curTitle := paneTitle
				stageMu.Unlock()
				hd.setScreen(curScreen)
				hd.setSnapshot(
					[]any{map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "terminal_title_stripped": curTitle, "agent": "codex", "agent_status": "idle", "cwd": projDir}},
					[]any{map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "terminal_title_stripped": curTitle, "agent": "codex", "agent_status": "idle", "cwd": projDir}},
				)
				return sshExecReply("ok\n", 0)
			}
			return nil
		})

		// Subcase A: Codex fork-at-turn times out -> later pane appears as working (not safe to send keys) -> rewound: false.
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":     projDir,
			"kind":    "codex",
			"label":   "branch-a",
			"resume":  sid,
			"fork":    true,
			"back":    2,
			"at_text": "fix the broken check",
			"clear":   true,
			"key":     "codex-fork-unsafe-01",
		})
		mustStatus(t, r1, http.StatusBadGateway, "codex fork timeout returns 502 unknown")

		hd.setSnapshot(nil, []any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "codex", "agent_status": herdr.StatusWorking, "cwd": projDir},
		})
		chkA := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "codex-fork-unsafe-01",
		})
		mustStatus(t, chkA, http.StatusOK, "check unsafe working codex")
		bodyA := chkA.json()
		if bodyA["status"] != "found" || bodyA["rewound"] != false {
			t.Fatalf("working codex must report status=found rewound=false, got %+v", bodyA)
		}
		if sendCount.Load() != 0 {
			t.Fatalf("must not send keys to working codex, sendCount=%d", sendCount.Load())
		}

		// Subcase B: Codex fork-at-turn times out -> later pane appears idle with matching `codex fork <sid>` -> catch-up succeeds!
		codexForkCmdOK.Store(true)
		hd.setScreen(emptyScreen)
		r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":     projDir,
			"kind":    "codex",
			"label":   "branch-b",
			"resume":  sid,
			"fork":    true,
			"back":    2,
			"at_text": "fix the broken check",
			"clear":   true,
			"key":     "codex-fork-catchup-02",
		})
		mustStatus(t, r2, http.StatusBadGateway, "second codex fork timeout returns 502 unknown")

		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "terminal_title_stripped": "work", "agent": "codex", "agent_status": herdr.StatusIdle, "cwd": projDir}},
			[]any{map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "terminal_title_stripped": "work", "agent": "codex", "agent_status": herdr.StatusIdle, "cwd": projDir}},
		)
		chkB1 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "codex-fork-catchup-02",
		})
		mustStatus(t, chkB1, http.StatusOK, "catch-up check succeeds")
		bodyB1 := chkB1.json()
		if bodyB1["status"] != "found" || bodyB1["rewound"] != true || bodyB1["named"] != true {
			t.Fatalf("safe catch-up must return status=found rewound=true named=true, got %+v", bodyB1)
		}
		afterFirst := sendCount.Load()
		if afterFirst == 0 {
			t.Fatal("expected catch-up rewind/rename to send gated keys")
		}

		// Repeating /agents/check must not send keys again and must still report rewound=true.
		chkB2 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "codex-fork-catchup-02",
		})
		mustStatus(t, chkB2, http.StatusOK, "second check after catch-up")
		if chkB2.json()["rewound"] != true || sendCount.Load() != afterFirst {
			t.Fatalf("second check must reuse result without re-sending keys: body=%+v sends=%d vs %d", chkB2.json(), sendCount.Load(), afterFirst)
		}
	})

	t.Run("confirm_duplicate SFTP timeout 5xx and pane-less 502 do not overwrite existing guard record", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		var hangSFTP atomic.Bool
		srv := h.sshServer(projDir)
		srv.HandleChannel(func(nc ssh.NewChannel) bool {
			if nc.ChannelType() != "session" || !hangSFTP.Load() {
				return false
			}
			ch, reqs, err := nc.Accept()
			if err != nil {
				return true
			}
			go func() {
				defer ch.Close()
				for r := range reqs {
					if r.Type == "subsystem" && strings.Contains(string(r.Payload), "sftp") {
						if r.WantReply {
							_ = r.Reply(true, nil)
						}
						// Answer SSH_FXP_INIT with SSH_FXP_VERSION (v3) so sftplite.New
						// succeeds immediately, then hold open without answering Stat
						// so withSFTP hits errFileTimeout (504 sftp_timeout).
						buf := make([]byte, 256)
						if _, err := ch.Read(buf); err == nil {
							_, _ = ch.Write([]byte{0, 0, 0, 5, 2, 0, 0, 0, 3})
						}
						for {
							if _, err := ch.Read(buf); err != nil {
								return
							}
						}
					}
					if r.WantReply {
						_ = r.Reply(false, nil)
					}
				}
			}()
			return true
		})
		srv.HandleExec(func(cmd string) func(ssh.Channel) {
			if cmd == herdr.KeysCommand {
				return noHerdrConfig
			}
			if cmd == herdr.DiscoverCommand {
				return func(ch ssh.Channel) {
					b := `{"sessions":[{"name":"default","default":true,"running":true,"socket_path":"` + hd.path + `"}]}`
					_, _ = ch.Write([]byte(b))
					_ = ch.CloseWrite()
					time.Sleep(30 * time.Millisecond)
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
				}
			}
			if strings.Contains(cmd, "herdr agent start") {
				return sshExecReply(`{"error":{"code":"timeout","message":"timed out"}}`+"\n", 1)
			}
			return nil
		})
		hostResp := adm.do("POST", "/api/hosts", map[string]any{
			"name": "sftp-guard-box", "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "herdr",
		})
		mustStatus(t, hostResp, 201, "create host")
		sessResp := adm.do("POST", "/api/sessions", map[string]any{"host_id": int64(hostResp.json()["id"].(float64))})
		mustStatus(t, sessResp, 201, "open herdr session")
		sessID := sessResp.json()["id"].(string)
		eventually(t, "herdr discovered", func() bool { return h.srv.herdrSocks.get(sessID) == hd.path })

		// 1. Launch A creates w9:p1/t9 and ends 502 unknown -> guard = {key: A, pane: w9:p1}.
		hd.mu.Lock()
		hd.createWSID, hd.createPaneID, hd.createTermID = "w9", "w9:p1", "t9"
		hd.mu.Unlock()
		hd.setSnapshot([]any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "", "cwd": projDir},
		}, nil)
		rA := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "sftp-guard-aaaa-0001",
		})
		mustStatus(t, rA, http.StatusBadGateway, "launch A uncertain")

		// 2. Launch B with confirm_duplicate hits SFTP timeout (504 sftp_timeout) during dir check.
		h.srv.files.shutdown()
		newAgentDirStatLimit = 120 * time.Millisecond
		hangSFTP.Store(true)
		rB := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":               projDir,
			"kind":              "codex",
			"key":               "sftp-guard-sftp-0002",
			"confirm_duplicate": true,
		})
		hangSFTP.Store(false)
		h.srv.files.shutdown()
		newAgentDirStatLimit = origDirStat
		mustStatus(t, rB, http.StatusGatewayTimeout, "SFTP timeout returns 504")
		if rB.json()["error"] != "sftp_timeout" {
			t.Fatalf("got %+v, want sftp_timeout", rB.json())
		}

		// Guard MUST STILL be launch A with pane w9:p1 (not overwritten by pane-less B!).
		rProbe1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "sftp-guard-probe-0003",
		})
		mustStatus(t, rProbe1, http.StatusConflict, "guard A preserved after SFTP timeout 504")
		extra1, _ := rProbe1.json()["extra"].(map[string]any)
		if extra1["key"] != "sftp-guard-aaaa-0001" || extra1["pane"] != "w9:p1" {
			t.Fatalf("guard A overwritten after SFTP timeout! got extra=%+v", extra1)
		}

		// 3. Launch C with confirm_duplicate drops workspace.create (502 unknown, no pane).
		hd.mu.Lock()
		hd.dropCreate = true
		hd.mu.Unlock()
		rC := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":               projDir,
			"kind":              "codex",
			"key":               "sftp-guard-drop-0004",
			"confirm_duplicate": true,
		})
		hd.mu.Lock()
		hd.dropCreate = false
		hd.mu.Unlock()
		mustStatus(t, rC, http.StatusBadGateway, "dropped workspace.create returns 502 unknown")

		// Guard MUST STILL be launch A with pane w9:p1!
		rProbe2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "sftp-guard-probe-0005",
		})
		mustStatus(t, rProbe2, http.StatusConflict, "guard A preserved after pane-less 502")
		extra2, _ := rProbe2.json()["extra"].(map[string]any)
		if extra2["key"] != "sftp-guard-aaaa-0001" || extra2["pane"] != "w9:p1" {
			t.Fatalf("guard A overwritten after pane-less 502! got extra=%+v", extra2)
		}

		// 4. Launch D with confirm_duplicate DOES create w10:p1/t10 and ends 502 unknown -> NOW replaces guard with D.
		hd.mu.Lock()
		hd.createWSID, hd.createPaneID, hd.createTermID = "w10", "w10:p1", "t10"
		hd.mu.Unlock()
		hd.setSnapshot([]any{
			map[string]any{"pane_id": "w10:p1", "workspace_id": "w10", "terminal_id": "t10", "agent": "", "cwd": projDir},
		}, nil)
		rD := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":               projDir,
			"kind":              "codex",
			"key":               "sftp-guard-dddd-0006",
			"confirm_duplicate": true,
		})
		mustStatus(t, rD, http.StatusBadGateway, "launch D with pane returns 502 unknown")

		rProbe3 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "sftp-guard-probe-0007",
		})
		mustStatus(t, rProbe3, http.StatusConflict, "guard updated once new launch has a pane")
		extra3, _ := rProbe3.json()["extra"].(map[string]any)
		if extra3["key"] != "sftp-guard-dddd-0006" || extra3["pane"] != "w10:p1" {
			t.Fatalf("expected guard D with pane w10:p1, got extra=%+v", extra3)
		}
	})
}

func TestAgentsNewAgyFlagsAndTmuxWorktree(t *testing.T) {
	// 1. Validate agy startup flags: --mode, --sandbox, --effort.
	for _, m := range []string{"", "accept-edits", "auto", "plan"} {
		if !agentModeOK("agy", m) {
			t.Errorf("agentModeOK(agy, %q) = false, want true", m)
		}
	}
	for _, bad := range []string{"bypass", "auto;id", "default"} {
		if agentModeOK("agy", bad) {
			t.Errorf("agentModeOK(agy, %q) = true, want false", bad)
		}
	}
	if agentModeOK("claude", "auto") {
		t.Errorf("agentModeOK(claude, auto) = true, want false")
	}
	for _, e := range []string{"", "none", "low", "medium", "high", "xhigh", "max"} {
		if !agentEffortOK("agy", e) {
			t.Errorf("agentEffortOK(agy, %q) = false, want true", e)
		}
	}
	for _, bad := range []string{"ultra", "HIGH", "high;id"} {
		if agentEffortOK("agy", bad) {
			t.Errorf("agentEffortOK(agy, %q) = true, want false", bad)
		}
	}

	args := agentArgs("agy", agentStart{
		model:   "gemini-api:gemini-2.5-pro",
		effort:  "none",
		mode:    "plan",
		sandbox: true,
	})
	wantArgs := []string{"--model", "gemini-api:gemini-2.5-pro", "--effort", "none", "--mode", "plan", "--sandbox"}
	if strings.Join(args, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Fatalf("agentArgs(agy) = %v, want %v", args, wantArgs)
	}

	// Resuming a session must NOT attach --mode / --sandbox / --effort / --model.
	resumeArgs := agentArgs("agy", agentStart{
		resume:  "11111111-2222-4333-8444-555555555555",
		model:   "gemini-4-neon",
		effort:  "high",
		mode:    "auto",
		sandbox: true,
	})
	if strings.Join(resumeArgs, " ") != "--conversation 11111111-2222-4333-8444-555555555555" {
		t.Fatalf("resume agentArgs(agy) = %v", resumeArgs)
	}

	// 2. tmux worktree launch for agy emits git worktree add + cleanup + worktree_path output.
	cmd := agentTmuxCmdWithSocket("agy-wt", "/home/alice/repo", "agy", "", agentStart{
		worktree:       true,
		worktreeBranch: "feat/agy-tui",
		mode:           "accept-edits",
		effort:         "xhigh",
		sandbox:        true,
		noExitRecord:   true,
	}, "")
	for _, want := range []string{
		"git -C",
		"worktree add",
		"worktree remove --force",
		"worktree_path",
		"feat/agy-tui",
		"--mode",
		"accept-edits",
		"--effort",
		"xhigh",
		"--sandbox",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("agentTmuxCmdWithSocket(agy, worktree) missing %q", want)
		}
	}

	wp, wb := tmuxMadeWorktree("worktree_path /home/alice/.cache/corral/worktrees/repo-feat\nworktree_branch feat/agy-tui\nstarted\n")
	if wp != "/home/alice/.cache/corral/worktrees/repo-feat" || wb != "feat/agy-tui" {
		t.Fatalf("tmuxMadeWorktree = (%q, %q)", wp, wb)
	}

	// 3. P2-7: Both dead() (noExitRecord) and launchfail (wrapper) paths clean up
	//    the created git worktree and newly created branch on startup failure.
	if strings.Count(cmd, "worktree remove --force") < 2 {
		t.Errorf("noExitRecord new-session script must run worktree cleanup in both new-session failure and dead(); got:\n%s", cmd)
	}
	cmdInSess := agentTmuxCmdWithSocket("agy-wt", "/home/alice/repo", "agy", "", agentStart{
		worktree:          true,
		worktreeBranch:    "feat/agy-in-sess",
		inSession:         true,
		targetTmuxSession: "$1",
		noExitRecord:      true,
	}, "")
	if strings.Count(cmdInSess, "worktree remove --force") < 2 {
		t.Errorf("noExitRecord new-window script must run worktree cleanup in both new-window failure and dead()")
	}
	cmdWrapper := agentTmuxCmdWithSocket("agy-wt", "/home/alice/repo", "agy", "", agentStart{
		worktree:       true,
		worktreeBranch: "feat/agy-wrap",
		exitTok:        "tok12345",
	}, "")
	if !strings.Contains(cmdWrapper, `if [ "$_outcome" = "launchfail" ]; then`) {
		t.Fatalf("wrapper script missing launchfail branch")
	}
	lfIdx := strings.Index(cmdWrapper, `if [ "$_outcome" = "launchfail" ]; then`)
	if !strings.Contains(cmdWrapper[lfIdx:], "worktree remove --force") {
		t.Errorf("P2-7: wrapper launchfail path must clean up created git worktree")
	}
	if !strings.Contains(cmdWrapper[lfIdx:], "branch -D") {
		t.Errorf("P2-7: wrapper launchfail path must delete newly created branch")
	}
}

type lockedLogBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestNewAgentPrePaneTimeoutNoReplayDeadlockAndObservability(t *testing.T) {
	origStep := newAgentConfirmStep
	origTTL := newAgentUncertainTTL
	newAgentConfirmStep = 15 * time.Millisecond
	t.Cleanup(func() {
		newAgentConfirmStep = origStep
		newAgentUncertainTTL = origTTL
	})

	t.Run("workspace.create 502 reports stage+empty pane, logs warn+audit, never replays 502, and allows retry", func(t *testing.T) {
		h := newHarness(t)
		var logBuf lockedLogBuf
		h.srv.log = slog.New(slog.NewJSONHandler(&logBuf, nil))
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		hd.mu.Lock()
		hd.dropCreate = true
		hd.mu.Unlock()

		var startCalls atomic.Int32
		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				startCalls.Add(1)
				hd.setSnapshot(nil, []any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "codex", "agent_status": "idle", "cwd": projDir},
				})
				return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
			}
			return nil
		})

		// 1. First launch fails during workspace.create -> 502 unknown with stage="create_workspace" & pane="".
		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "prepane-timeout-0001",
		})
		mustStatus(t, r1, http.StatusBadGateway, "dropped workspace.create returns 502 unknown")
		b1 := r1.json()
		if b1["error"] != "unknown" {
			t.Fatalf("got error=%v, want unknown", b1["error"])
		}
		ex1, _ := b1["extra"].(map[string]any)
		if ex1["stage"] != "create_workspace" || ex1["pane"] != "" {
			t.Fatalf("got extra=%+v, want stage=create_workspace and pane=\"\"", ex1)
		}
		if _, hasWS := ex1["workspace"]; !hasWS {
			t.Fatalf("expected extra.workspace for backwards compatibility, got %+v", ex1)
		}

		// Structured warn log recorded with session, mux, kind, stage, elapsed_ms, err_class (never raw err).
		logText := logBuf.String()
		for _, want := range []string{`"msg":"new agent launch failed"`, `"mux":"herdr"`, `"kind":"codex"`, `"stage":"create_workspace"`, `"elapsed_ms":`, `"err_class":`} {
			if !strings.Contains(logText, want) {
				t.Fatalf("warn log missing %s; got:\n%s", want, logText)
			}
		}
		if strings.Contains(logText, `"err":`) {
			t.Fatalf("warn log must not emit raw err field; got:\n%s", logText)
		}

		// Audit log recorded outcome="failed" and stage="create_workspace".
		audits, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 20})
		if err != nil {
			t.Fatalf("ListAudit: %v", err)
		}
		var foundAudit bool
		for _, entry := range audits {
			if entry.Action != "agents.new" {
				continue
			}
			var detail map[string]any
			if json.Unmarshal(entry.Detail, &detail) == nil && detail["outcome"] == "failed" && detail["stage"] == "create_workspace" {
				foundAudit = true
				break
			}
		}
		if !foundAudit {
			t.Fatalf("expected agents.new audit entry with outcome=failed and stage=create_workspace, got %+v", audits)
		}

		// 2. Retrying with the SAME key while uncertain TTL is active and confirm_duplicate=false
		//    must NOT replay cached 502; it falls through to 409 recent_uncertain with stage="create_workspace".
		r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "prepane-timeout-0001",
		})
		mustStatus(t, r2, http.StatusConflict, "same-key retry within TTL must return 409 recent_uncertain instead of cached 502")
		b2 := r2.json()
		if b2["error"] != "recent_uncertain" {
			t.Fatalf("got %+v, want recent_uncertain", b2)
		}
		ex2, _ := b2["extra"].(map[string]any)
		if ex2["stage"] != "create_workspace" {
			t.Fatalf("expected recent_uncertain extra.stage=create_workspace, got %+v", ex2)
		}
		if _, hasPane := ex2["pane"]; hasPane {
			t.Fatalf("expected recent_uncertain extra.pane omitted when empty, got %+v", ex2)
		}

		// 3. Restoring herdr and retrying with confirm_duplicate=true (even with the SAME key!)
		//    executes a fresh launch and succeeds.
		hd.mu.Lock()
		hd.dropCreate = false
		hd.mu.Unlock()
		r3 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":               projDir,
			"kind":              "codex",
			"key":               "prepane-timeout-0001",
			"confirm_duplicate": true,
		})
		mustStatus(t, r3, http.StatusOK, "confirm_duplicate=true with same key executes fresh launch")
		if r3.json()["pane"] != "w9:p1" || startCalls.Load() != 1 {
			t.Fatalf("got body=%+v startCalls=%d, want pane=w9:p1 startCalls=1", r3.json(), startCalls.Load())
		}
	})

	t.Run("same-key retry after uncertain TTL expires executes fresh launch without 10m 502 replay", func(t *testing.T) {
		newAgentUncertainTTL = 40 * time.Millisecond
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		hd.mu.Lock()
		hd.dropCreate = true
		hd.mu.Unlock()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				hd.setSnapshot(nil, []any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "codex", "agent_status": "idle", "cwd": projDir},
				})
				return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
			}
			return nil
		})

		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "prepane-ttl-0001",
		})
		mustStatus(t, r1, http.StatusBadGateway, "initial create timeout returns 502")

		hd.mu.Lock()
		hd.dropCreate = false
		hd.mu.Unlock()
		time.Sleep(60 * time.Millisecond)

		r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "prepane-ttl-0001",
		})
		mustStatus(t, r2, http.StatusOK, "same-key retry after TTL expires executes fresh launch")
		if r2.json()["pane"] != "w9:p1" {
			t.Fatalf("got %+v, want pane=w9:p1", r2.json())
		}
	})

	t.Run("start_agent 502 includes pane and stage=start_agent and preserves /agents/check reconciliation", func(t *testing.T) {
		newAgentUncertainTTL = origTTL
		h := newHarness(t)
		var logBuf lockedLogBuf
		h.srv.log = slog.New(slog.NewJSONHandler(&logBuf, nil))
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				hd.setSnapshot([]any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "", "cwd": projDir},
				}, nil)
				return sshExecReply(`{"error":{"code":"timeout","message":"timed out waiting for agent"}}`+"\n", 1)
			}
			return nil
		})

		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "start-agent-stage-0001",
		})
		mustStatus(t, r1, http.StatusBadGateway, "start_agent timeout returns 502 unknown")
		ex1, _ := r1.json()["extra"].(map[string]any)
		if ex1["pane"] != "w9:p1" || ex1["stage"] != "start_agent" || ex1["workspace"] != "w9" {
			t.Fatalf("got extra=%+v, want workspace=w9 pane=w9:p1 stage=start_agent", ex1)
		}
		if !strings.Contains(logBuf.String(), `"stage":"start_agent"`) {
			t.Fatalf("expected warn log with stage=start_agent, got:\n%s", logBuf.String())
		}

		// Once agent appears in w9:p1, /agents/check still finds it.
		hd.setSnapshot(nil, []any{
			map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "codex", "agent_status": "idle", "cwd": projDir},
		})
		chk := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{
			"key": "start-agent-stage-0001",
		})
		mustStatus(t, chk, http.StatusOK, "check finds w9:p1")
		if chk.json()["status"] != "found" || chk.json()["pane"] != "w9:p1" {
			t.Fatalf("got %+v, want status=found pane=w9:p1", chk.json())
		}
	})

	t.Run("warn logs classify errors without leaking API messages or terminal secrets", func(t *testing.T) {
		const secretDB = "DB_PASSWORD=supersecret"
		const secretCodex = "CODEX_HOME=/secret/path"

		// Unit check for every classifyNewAgentLaunchErr branch.
		if got := classifyNewAgentLaunchErr(nil); got != "launch_protocol_failed" {
			t.Fatalf("nil => %q, want launch_protocol_failed", got)
		}
		if got := classifyNewAgentLaunchErr(context.DeadlineExceeded); got != "timeout" {
			t.Fatalf("DeadlineExceeded => %q, want timeout", got)
		}
		if got := classifyNewAgentLaunchErr(fmt.Errorf("wrapped: %w", context.Canceled)); got != "canceled" {
			t.Fatalf("Canceled => %q, want canceled", got)
		}
		if got := classifyNewAgentLaunchErr(sshx.ErrBusy); got != "ssh_busy" {
			t.Fatalf("ErrBusy => %q, want ssh_busy", got)
		}
		if got := classifyNewAgentLaunchErr(&herdr.APIError{Code: "bad_cwd", Message: secretDB + " " + secretCodex}); got != "herdr_api:bad_cwd" {
			t.Fatalf("APIError => %q, want herdr_api:bad_cwd", got)
		}
		if got := classifyNewAgentLaunchErr(&herdr.APIError{Code: "bad=code!@# " + strings.Repeat("a", 50), Message: secretDB}); got != "herdr_api:badcode"+strings.Repeat("a", 33) {
			t.Fatalf("APIError sanitized => %q", got)
		}
		if got := classifyNewAgentLaunchErr(&herdr.APIError{Code: "!!!", Message: secretDB}); got != "herdr_api" {
			t.Fatalf("APIError empty sanitized code => %q, want herdr_api", got)
		}
		if got := classifyNewAgentLaunchErr(&sshx.ExitError{Status: 1}); got != "ssh_exit:1" {
			t.Fatalf("ExitError => %q, want ssh_exit:1", got)
		}
		if got := classifyNewAgentLaunchErr(errors.New(secretDB + " " + secretCodex)); got != "rpc_or_exec_error" {
			t.Fatalf("generic error => %q, want rpc_or_exec_error", got)
		}

		assertNoSecrets := func(t *testing.T, logText string) {
			t.Helper()
			for _, forbidden := range []string{secretDB, "supersecret", secretCodex, "/secret/path", `"err":`} {
				if strings.Contains(logText, forbidden) {
					t.Fatalf("warn log leaked forbidden substring %q:\n%s", forbidden, logText)
				}
			}
		}

		// 1. herdr.APIError carrying secret env vars in Message + start_agent failure carrying secrets.
		h := newHarness(t)
		var herdrLog lockedLogBuf
		h.srv.log = slog.New(slog.NewJSONHandler(&herdrLog, nil))
		adm := h.admin()
		hd := newFakeHerdr(t)
		projDir := t.TempDir()

		hd.mu.Lock()
		hd.createErr = &herdr.APIError{
			Code:    "create_failed",
			Message: "spawn failed: " + secretDB + " " + secretCodex,
		}
		hd.mu.Unlock()

		sessID := herdrExecEnv(t, h, adm, hd, projDir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				hd.setSnapshot([]any{
					map[string]any{"pane_id": "w9:p1", "workspace_id": "w9", "terminal_id": "t9", "agent": "", "cwd": projDir},
				}, nil)
				return sshExecReply(`{"error":{"code":"timeout","message":"`+secretDB+` `+secretCodex+`"}}`+"\n", 1)
			}
			return nil
		})

		rAPI := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "secret-herdr-api-0001",
		})
		mustStatus(t, rAPI, http.StatusUnprocessableEntity, "herdr APIError returns 422")
		apiLogText := herdrLog.String()
		if !strings.Contains(apiLogText, `"err_class":"herdr_api:create_failed"`) {
			t.Fatalf("expected err_class=herdr_api:create_failed in log, got:\n%s", apiLogText)
		}
		assertNoSecrets(t, apiLogText)

		// Now allow workspace.create so start_agent hits the failure path with secrets in output.
		hd.mu.Lock()
		hd.createErr = nil
		hd.mu.Unlock()
		rStart := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  projDir,
			"kind": "codex",
			"key":  "secret-herdr-start-0002",
		})
		mustStatus(t, rStart, http.StatusBadGateway, "herdr start_agent unknown returns 502")
		startLogText := herdrLog.String()
		if !strings.Contains(startLogText, `"err_class":"launch_protocol_failed"`) {
			t.Fatalf("expected err_class=launch_protocol_failed in log, got:\n%s", startLogText)
		}
		assertNoSecrets(t, startLogText)

		// 2. tmux launch failure carrying secret env vars in captured terminal output.
		hTmux := newHarness(t)
		var tmuxLog lockedLogBuf
		hTmux.srv.log = slog.New(slog.NewJSONHandler(&tmuxLog, nil))
		admTmux := hTmux.admin()
		tmuxDir := t.TempDir()
		srv := hTmux.sshServer(tmuxDir)
		srv.HandleExec(func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "new-session -d -P") {
				return sshExecReply("exited\n"+secretDB+"\n"+secretCodex+"\n", 1)
			}
			return nil
		})
		hostResp := admTmux.do("POST", "/api/hosts", map[string]any{
			"name": "tmux-secret-box", "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "tmux",
		})
		mustStatus(t, hostResp, 201, "create tmux host")
		sessResp := admTmux.do("POST", "/api/sessions", map[string]any{"host_id": int64(hostResp.json()["id"].(float64))})
		mustStatus(t, sessResp, 201, "open tmux session")
		tmuxSessID := sessResp.json()["id"].(string)

		rTmux := admTmux.do("POST", "/api/sessions/"+tmuxSessID+"/agents", map[string]any{
			"dir":  tmuxDir,
			"kind": "codex",
			"key":  "secret-tmux-fail-0001",
		})
		mustStatus(t, rTmux, http.StatusUnprocessableEntity, "tmux create failure returns 422")
		tmuxLogText := tmuxLog.String()
		if !strings.Contains(tmuxLogText, `"err_class":"ssh_exit:1"`) {
			t.Fatalf("expected err_class=ssh_exit:1 in tmux warn log, got:\n%s", tmuxLogText)
		}
		assertNoSecrets(t, tmuxLogText)
	})

	t.Run("delayed clearUncertainForRun on old run never clears new run guard sharing same key", func(t *testing.T) {
		a := &newAgents{}
		const who = "sess-1\x001"
		const reqKey = "same-key-0001"
		const runKey = who + "\x00" + reqKey
		opts := newAgentTakeOpts{
			sessionID: "sess-1",
			userID:    1,
			reqKey:    reqKey,
			kind:      "codex",
			dir:       "/home/alice/repo",
		}

		// 1. Old run fails with a pre-pane definite 504 (no pane attempted).
		oldRun, first, busy, dup := a.takeWithOpts(runKey, who, opts)
		if !first || busy || dup != nil || oldRun == nil {
			t.Fatalf("old take failed: first=%v busy=%v dup=%+v", first, busy, dup)
		}
		a.finish(runKey, who, oldRun, http.StatusGatewayTimeout, nil)
		staleCheckRef := a.lookup(runKey)
		if staleCheckRef != oldRun || !oldRun.definiteFail {
			t.Fatalf("expected staleCheckRef==oldRun with definiteFail=true")
		}

		// 2. Same-key retry replaces oldRun, creates a pane, and finishes 502 uncertain.
		newRun, first, busy, dup := a.takeWithOpts(runKey, who, opts)
		if !first || busy || dup != nil || newRun == nil || newRun == oldRun {
			t.Fatalf("new take failed: first=%v busy=%v dup=%+v same=%v", first, busy, dup, newRun == oldRun)
		}
		a.markPaneAttempted(newRun)
		a.setRunTarget(newRun, "w9", "w9:p1", "t9", "", "", "")
		a.finish(runKey, who, newRun, http.StatusBadGateway, nil)

		// 3. Delayed /agents/check holding oldRun calls clearUncertainForRun(who, oldRun).
		//    Because u.run == newRun != oldRun, newRun's uncertain guard MUST survive!
		a.clearUncertainForRun(who, staleCheckRef)

		probeOpts := opts
		probeOpts.reqKey = "other-key-0002"
		probeRun, first, busy, dup := a.takeWithOpts(who+"\x00"+probeOpts.reqKey, who, probeOpts)
		if probeRun != nil || first || busy || dup == nil || dup.key != reqKey || dup.pane != "w9:p1" {
			t.Fatalf("delayed clearUncertainForRun(oldRun) cleared newRun's guard: run=%v first=%v busy=%v dup=%+v", probeRun, first, busy, dup)
		}

		// 4. Clearing with newRun's own pointer DOES clear the guard.
		a.clearUncertainForRun(who, newRun)
		probeRun, first, busy, dup = a.takeWithOpts(who+"\x00"+probeOpts.reqKey, who, probeOpts)
		if !first || busy || dup != nil || probeRun == nil {
			t.Fatalf("clearUncertainForRun(newRun) should release guard: run=%v first=%v busy=%v dup=%+v", probeRun, first, busy, dup)
		}
		a.finish(who+"\x00"+probeOpts.reqKey, who, probeRun, http.StatusOK, nil)
	})
}
