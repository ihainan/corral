package web

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
)

func TestHerdrPaneCwdPrefersForegroundCwd(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setSnapshot(
		[]any{
			map[string]any{
				"pane_id":        "w1:p1",
				"workspace_id":   "w1",
				"tab_id":         "t1",
				"agent":          "claude",
				"agent_status":   "working",
				"cwd":            "/home/alice/wtprobe",
				"foreground_cwd": "/home/alice/wtprobe/.claude/worktrees/probe",
			},
			map[string]any{
				"pane_id":      "w1:p2",
				"workspace_id": "w1",
				"tab_id":       "t1",
				"agent":        "claude",
				"agent_status": "idle",
				"cwd":          "/home/alice/legacy",
			},
		},
		nil,
	)
	_, id := herdrReplyEnv(t, h, admin, hd)

	// Pane with foreground_cwd must report the foreground program's directory
	// (e.g. git worktree created by `claude -w`), not the shell's cwd.
	r := admin.do("GET", "/api/sessions/"+id+"/files/cwd?pane=w1:p1", nil)
	mustStatus(t, r, 200, "files/cwd with foreground_cwd")
	if got := r.json()["path"]; got != "/home/alice/wtprobe/.claude/worktrees/probe" {
		t.Fatalf("files/cwd(w1:p1) = %q, want /home/alice/wtprobe/.claude/worktrees/probe", got)
	}

	// Older herdr / pane without foreground_cwd must fall back to cwd.
	r = admin.do("GET", "/api/sessions/"+id+"/files/cwd?pane=w1:p2", nil)
	mustStatus(t, r, 200, "files/cwd without foreground_cwd")
	if got := r.json()["path"]; got != "/home/alice/legacy" {
		t.Fatalf("files/cwd(w1:p2) = %q, want /home/alice/legacy", got)
	}
}

func TestHerdrPaneInspectUsesForegroundCwd(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	dir, err := os.MkdirTemp("", "hdi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	const shellCwd = "/home/alice/wtprobe"
	const fgCwd = "/home/alice/wtprobe/.claude/worktrees/probe"

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
					var req struct {
						ID     string         `json:"id"`
						Method string         `json:"method"`
						Params map[string]any `json:"params"`
					}
					if json.Unmarshal(sc.Bytes(), &req) != nil {
						return
					}
					var result any = map[string]any{}
					switch req.Method {
					case "session.snapshot":
						// Simulate foreground_cwd present on Panes while Agents only carries Cwd.
						result = map[string]any{
							"snapshot": map[string]any{
								"version":              "0.9.5",
								"focused_workspace_id": "w1",
								"workspaces":           []any{map[string]any{"workspace_id": "w1", "label": "wtprobe", "number": 1}},
								"panes": []any{map[string]any{
									"pane_id":        "w1:p1",
									"workspace_id":   "w1",
									"tab_id":         "t1",
									"agent":          "claude",
									"agent_status":   "working",
									"cwd":            shellCwd,
									"foreground_cwd": fgCwd,
								}},
								"agents": []any{map[string]any{
									"pane_id":      "w1:p1",
									"workspace_id": "w1",
									"tab_id":       "t1",
									"agent":        "claude",
									"agent_status": "working",
									"cwd":          shellCwd,
								}},
							},
						}
					case "worktree.list":
						result = map[string]any{
							"source": map[string]any{"repo_name": "wtprobe", "repo_root": shellCwd},
							"worktrees": []any{
								map[string]any{"path": shellCwd, "branch": "main", "is_linked_worktree": false},
								map[string]any{"path": fgCwd, "branch": "worktree-probe", "is_linked_worktree": true},
							},
						}
					}
					b, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
					_, _ = conn.Write(append(b, '\n'))
					if req.Method != "events.subscribe" {
						return
					}
				}
			}(c)
		}
	}()

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if cmd == herdr.KeysCommand {
			return noHerdrConfig
		}
		if cmd != herdr.DiscoverCommand {
			return nil
		}
		return func(ch ssh.Channel) {
			b, _ := json.Marshal(map[string]any{"sessions": []any{map[string]any{"name": "default", "default": true, "running": true, "socket_path": sockPath}}})
			_, _ = ch.Write(b)
			_ = ch.CloseWrite()
			time.Sleep(50 * time.Millisecond)
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "herdr",
	})
	mustStatus(t, r, 201, "create host")
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(r.json()["id"].(float64))})
	mustStatus(t, r, 201, "open herdr session")
	id := r.json()["id"].(string)
	eventually(t, "herdr snapshot ready", func() bool {
		if h.srv.herdrSocks.get(id) != sockPath {
			return false
		}
		_, ok := h.srv.herdrSocks.paneDetail(id, "w1:p1")
		return ok
	})

	r = admin.do("GET", "/api/sessions/"+id+"/pane-inspect?pane=w1:p1", nil)
	mustStatus(t, r, 200, "pane-inspect")
	var resp paneInspectResponse
	if err := json.Unmarshal([]byte(r.Body), &resp); err != nil {
		t.Fatalf("decode pane-inspect: %v", err)
	}
	if resp.Worktree == nil || resp.Worktree.Path != fgCwd || resp.Worktree.Branch != "worktree-probe" || !resp.Worktree.Linked {
		t.Fatalf("pane-inspect worktree = %+v, want linked worktree at %q", resp.Worktree, fgCwd)
	}
}

func TestHerdrForegroundCwdAcrossCallers(t *testing.T) {
	const shellCwd = "/home/alice/wtprobe"
	const fgCwd = "/home/alice/wtprobe/.claude/worktrees/probe"

	// 1. summarize() uses WorkCwd() (including when ForegroundCwd is only on Panes).
	snap := &herdr.Snapshot{
		Version:    "0.9.5",
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "ws", Number: 1}},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", Title: "Fix bug | probe", Cwd: shellCwd, ForegroundCwd: fgCwd},
			{ID: "w1:p2", WorkspaceID: "w1", Agent: "agy", Title: "probe", Cwd: shellCwd, ForegroundCwd: fgCwd},
			{ID: "w1:p3", WorkspaceID: "w1", Agent: "claude", Cwd: shellCwd},
		},
		Agents: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusIdle, Title: "Fix bug | probe", Cwd: shellCwd},
			{ID: "w1:p2", WorkspaceID: "w1", Agent: "agy", AgentStatus: herdr.StatusIdle, Title: "probe", Cwd: shellCwd},
			{ID: "w1:p3", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusIdle, Cwd: shellCwd},
		},
	}
	sum := summarize("default", snap, &agentTimes{at: map[string]agentTime{}}, false)
	if len(sum.Workspaces) != 1 || len(sum.Workspaces[0].Agents) != 3 {
		t.Fatalf("unexpected summary agents: %+v", sum.Workspaces)
	}
	a1, a2, a3 := sum.Workspaces[0].Agents[0], sum.Workspaces[0].Agents[1], sum.Workspaces[0].Agents[2]
	if a1.Cwd != fgCwd || a1.ThreadTitle != "Fix bug" || a1.BareTitle {
		t.Fatalf("codex summary agent = %+v, want Cwd=%q ThreadTitle=%q BareTitle=false", a1, fgCwd, "Fix bug")
	}
	if a2.Cwd != fgCwd || !a2.BareTitle {
		t.Fatalf("agy summary agent = %+v, want Cwd=%q BareTitle=true", a2, fgCwd)
	}
	if a3.Cwd != shellCwd {
		t.Fatalf("legacy claude summary agent Cwd = %q, want %q", a3.Cwd, shellCwd)
	}

	// 2. ocPaneTitleFromHerdrSnap() compares peer folders by WorkCwd().
	ocSameWorktree := &herdr.Snapshot{
		Panes: []herdr.Pane{
			{ID: "w1:p1", Agent: "opencode", Title: "OC | Refactor", Cwd: shellCwd, ForegroundCwd: fgCwd},
			{ID: "w1:p2", Agent: "opencode", Title: "OC | Refactor", Cwd: shellCwd, ForegroundCwd: fgCwd},
		},
		Agents: []herdr.Pane{
			{ID: "w1:p1", Agent: "opencode", Title: "OC | Refactor", Cwd: shellCwd},
			{ID: "w1:p2", Agent: "opencode", Title: "OC | Refactor", Cwd: shellCwd},
		},
	}
	if title, ok := ocPaneTitleFromHerdrSnap(ocSameWorktree, "w1:p1", fgCwd); ok {
		t.Fatalf("ocPaneTitleFromHerdrSnap accepted ambiguous title %q when peer shares foreground_cwd", title)
	}

	ocDifferentWorktree := &herdr.Snapshot{
		Panes: []herdr.Pane{
			{ID: "w1:p1", Agent: "opencode", Title: "OC | Refactor", Cwd: shellCwd, ForegroundCwd: fgCwd},
			{ID: "w1:p2", Agent: "opencode", Title: "OC | Refactor", Cwd: shellCwd, ForegroundCwd: "/home/alice/wtprobe/.claude/worktrees/other"},
		},
	}
	if title, ok := ocPaneTitleFromHerdrSnap(ocDifferentWorktree, "w1:p1", fgCwd); !ok || title != "Refactor" {
		t.Fatalf("ocPaneTitleFromHerdrSnap = (%q, %v), want (%q, true) when peer is in different foreground_cwd", title, ok, "Refactor")
	}

	// 3. paneTaskName() and existingConvoTitle() use WorkCwd().
	var nilSrv *Server
	en, zh := nilSrv.paneTaskName("s1", herdr.Pane{ID: "w1:p1", Agent: "claude", Cwd: shellCwd, ForegroundCwd: fgCwd}, "~")
	if en != "Claude Code · probe" || zh != "Claude Code · probe" {
		t.Fatalf("paneTaskName = (%q, %q), want Claude Code · probe", en, zh)
	}
	if title := nilSrv.existingConvoTitle("s1", herdr.Pane{ID: "w1:p1", Agent: "codex", Title: "Ship feature | probe", Cwd: shellCwd, ForegroundCwd: fgCwd}); title != "Ship feature" {
		t.Fatalf("existingConvoTitle = %q, want Ship feature", title)
	}

	// 4. herdrPaneSnapshot() and mergeHerdrPane() preserve/overlay ForegroundCwd.
	mergedSnap, ok := herdrPaneSnapshot(snap, "w1:p1")
	if !ok || mergedSnap.ForegroundCwd != fgCwd || mergedSnap.WorkCwd() != fgCwd {
		t.Fatalf("herdrPaneSnapshot = (%+v, %v), want ForegroundCwd=%q", mergedSnap, ok, fgCwd)
	}
	mergedPeer := mergeHerdrPane(
		herdr.Pane{ID: "w1:p1", Cwd: shellCwd},
		herdr.Pane{ID: "w1:p1", ForegroundCwd: fgCwd},
	)
	if mergedPeer.ForegroundCwd != fgCwd || mergedPeer.WorkCwd() != fgCwd {
		t.Fatalf("mergeHerdrPane = %+v, want ForegroundCwd=%q", mergedPeer, fgCwd)
	}
}
