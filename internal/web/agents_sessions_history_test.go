package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func runPyList(t *testing.T, home string, params agentSessionsListParams, stdin []byte) []byte {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", agentSessionsListCommand(params))
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("list command failed: %v (out=%q)", err, out)
	}
	return out
}

func runPyBody(t *testing.T, home string, params agentSessionsBodyParams) agentBodySearchResponse {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", agentSessionsBodyCommand(params))
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("body command failed: %v (out=%q)", err, out)
	}
	resp, code, perr := parseAgentBodySearchResult(out)
	if perr != nil || code != "" {
		t.Fatalf("parse body failed: code=%q err=%v out=%q", code, perr, out)
	}
	return resp
}

func runPyPreview(t *testing.T, home string, params agentSessionsPreviewParams) agentPreviewResponse {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", agentSessionsPreviewCommand(params))
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("preview command failed: %v (out=%q)", err, out)
	}
	resp, code, perr := parseAgentPreviewResult(out)
	if perr != nil || code != "" {
		t.Fatalf("parse preview failed: code=%q err=%v out=%q", code, perr, out)
	}
	return resp
}

// TestAgentHistory1200MixedPaginationSearchAndLiveInsert verifies:
//   - 1200 mixed conversations across Claude + Codex (human + auto)
//   - Items at ranks 81, 120, 121, 300, 301, 400, 401, 1000 are ALL reachable via
//     pagination, title search, and body search
//   - Same-timestamp ties never duplicate or skip across pages
//   - A new conversation created mid-pagination causes zero duplicates and zero skips
func TestAgentHistory1200MixedPaginationSearchAndLiveInsert(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	home := t.TempDir()
	projMain := filepath.Join(home, "work", "alpha")
	projWT := filepath.Join(home, "work", "alpha-wt")
	if err := os.MkdirAll(filepath.Join(projMain, ".git", "worktrees", "alpha-wt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projWT, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projMain, ".git", "worktrees", "alpha-wt", "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projWT, ".git"), []byte("gitdir: "+filepath.Join(projMain, ".git", "worktrees", "alpha-wt")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Generate 1200 mixed human conversations (600 Claude + 600 Codex) plus 200 auto records
	// (100 Claude sdk-cli + 100 Codex exec/guardian_review), including 12 items sharing an
	// identical timestamp around the page 1/2 boundary (ranks 35..46).
	setup := exec.Command(py, "-c", `
import json, os, sqlite3, sys

home, proj_main, proj_wt = sys.argv[1], sys.argv[2], sys.argv[3]
cl_dir = os.path.join(home, '.claude', 'projects', '-work-alpha')
cx_dir = os.path.join(home, '.codex')
os.makedirs(cl_dir, exist_ok=True)
os.makedirs(cx_dir, exist_ok=True)
con = sqlite3.connect(os.path.join(cx_dir, 'state_5.sqlite'))
con.execute("""CREATE TABLE threads (
    id TEXT, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT,
    preview TEXT, source TEXT, thread_source TEXT, archived INTEGER,
    updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT
)""")

base_sec = 1790000000
tie_sec = base_sec - 40  # shared timestamp across ranks 35..46

for rank in range(1, 1201):
    # rank 1 is newest, rank 1200 is oldest
    if 35 <= rank <= 46:
        ts_sec = tie_sec
    else:
        ts_sec = base_sec - rank
    sid = f"{rank:08x}-0000-4000-8000-{rank:012x}"
    cwd = proj_wt if (rank % 3 == 0) else proj_main
    title = f"TaskRank-{rank:04d} summary"
    body_kw = f"BodyNeedleRank-{rank:04d}"
    if rank % 2 == 1:
        # Claude human session with ai-title and last-prompt
        fpath = os.path.join(cl_dir, sid + '.jsonl')
        lines = [
            json.dumps({"type": "user", "cwd": cwd, "entrypoint": "cli", "message": {"role": "user", "content": f"First prompt {rank}"}}),
            json.dumps({"type": "assistant", "message": {"role": "assistant", "content": [{"type": "text", "text": f"Working on {body_kw} now"}]}}),
            json.dumps({"type": "ai-title", "aiTitle": title}),
            json.dumps({"type": "last-prompt", "lastPrompt": f"Last follow-up {rank}"}),
        ]
        with open(fpath, 'w', encoding='utf-8') as f:
            f.write('\n'.join(lines) + '\n')
        os.utime(fpath, (ts_sec, ts_sec))
    else:
        # Codex human session + rollout file
        rdir = os.path.join(cx_dir, 'sessions', '2026', '12', '15')
        os.makedirs(rdir, exist_ok=True)
        rpath = os.path.join(rdir, f"rollout-2026-12-15-{sid}.jsonl")
        rlines = [
            json.dumps({"type": "session_meta", "payload": {"id": sid, "cwd": cwd}}),
            json.dumps({"type": "event_msg", "payload": {"type": "item_completed", "item": {"type": "UserMessage", "content": [{"type": "input_text", "text": f"Codex first {rank}"}]}}}),
            json.dumps({"type": "response_item", "payload": {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": f"Codex body {body_kw}"}]}}),
        ]
        with open(rpath, 'w', encoding='utf-8') as f:
            f.write('\n'.join(rlines) + '\n')
        con.execute(
            "INSERT INTO threads VALUES (?, ?, ?, ?, ?, ?, 'cli', 'user', 0, ?, ?, ?)",
            (sid, cwd, title if rank % 4 == 0 else '', title, f"Codex first {rank}", f"Codex tail {rank}", ts_sec, ts_sec * 1000, rpath),
        )

# Add 100 Claude sdk-cli auto sessions and 100 Codex exec/guardian_review auto sessions
for i in range(1, 101):
    sid = f"aa000000-{i:04x}-4000-8000-{i:012x}"
    fpath = os.path.join(cl_dir, sid + '.jsonl')
    ts_sec = base_sec + 500 - i
    with open(fpath, 'w', encoding='utf-8') as f:
        f.write(json.dumps({"type": "user", "cwd": proj_main, "entrypoint": "sdk-cli", "message": {"role": "user", "content": f"Auto script {i}"}}) + '\n')
    os.utime(fpath, (ts_sec, ts_sec))

    csid = f"bb000000-{i:04x}-4000-8000-{i:012x}"
    src = 'exec' if i <= 50 else 'cli'
    tsrc = '' if i <= 50 else 'guardian_review'
    con.execute(
        "INSERT INTO threads VALUES (?, ?, '', ?, ?, '', ?, ?, 0, ?, ?, '')",
        (csid, proj_main, f"Codex auto {i}", f"Auto run {i}", src, tsrc, ts_sec, ts_sec * 1000),
    )

con.commit()
con.close()
`, home, projMain, projWT)
	if out, err := setup.CombinedOutput(); err != nil {
		t.Skipf("setup failed (sqlite3 may be unavailable): %v (%s)", err, out)
	}

	// 1. Paginate all 1200 human records using gateway cache + mergeAgentSessionsListResponse.
	// Insert a brand-new conversation after page 1 to verify zero duplicates & zero skips.
	srv := &Server{}
	const userID int64 = 101
	const hostID int64 = 202
	seen := make(map[string]int, 1200)
	var ordered []agentOldSession
	var cur *agentHistoryCursor
	pageNum := 0
	var firstResp agentSessionsListResponse

	for {
		pageNum++
		if pageNum > 60 {
			t.Fatalf("pagination did not terminate after 60 pages (collected %d)", len(ordered))
		}
		cached := srv.agentHistCache.snapshot(userID, hostID, time.Now())
		var stdinBuf bytes.Buffer
		for i, item := range cached {
			fmt.Fprintf(&stdinBuf, "%d\t%d\t%d\t%s\n", i, item.Size, item.MTimeNS, item.Path)
		}
		params := agentSessionsListParams{
			Limit:       40,
			Cursor:      cur,
			UseCache:    true,
			SoftSec:     4.6,
			MaxOutBytes: 340 << 10,
		}
		out := runPyList(t, home, params, stdinBuf.Bytes())
		resp, code, perr := srv.mergeAgentSessionsListResponse(userID, hostID, cached, params, out, time.Now())
		if perr != nil || code != "" {
			t.Fatalf("page %d merge failed: code=%q err=%v", pageNum, code, perr)
		}
		if pageNum == 1 {
			firstResp = resp
			// Simulate a brand-new conversation arriving mid-pagination (newer than page 1)!
			liveSID := "ffffffff-0000-4000-8000-000000000001"
			livePath := filepath.Join(home, ".claude", "projects", "-work-alpha", liveSID+".jsonl")
			liveLine := `{"type":"user","cwd":` + jsonQuote(projMain) + `,"entrypoint":"cli","message":{"role":"user","content":"Brand new mid-page convo"}}` + "\n"
			if err := os.WriteFile(livePath, []byte(liveLine), 0o644); err != nil {
				t.Fatal(err)
			}
			newT := time.Unix(1790009999, 0)
			_ = os.Chtimes(livePath, newT, newT)
		}
		for _, s := range resp.Sessions {
			key := s.Kind + ":" + s.ID
			if prevPage, dup := seen[key]; dup {
				t.Fatalf("duplicate session %s on page %d (first seen page %d)", key, pageNum, prevPage)
			}
			if s.Auto {
				t.Fatalf("auto session leaked into default list: %+v", s)
			}
			seen[key] = pageNum
			ordered = append(ordered, s)
		}
		if !resp.More {
			break
		}
		if resp.Next == "" {
			t.Fatalf("page %d has more=true but empty next cursor", pageNum)
		}
		c, ok := decodeAgentHistoryCursor(resp.Next)
		if !ok {
			t.Fatalf("page %d invalid next cursor: %q", pageNum, resp.Next)
		}
		cur = &c
	}

	if len(ordered) != 1200 {
		t.Fatalf("collected %d human sessions across %d pages, want 1200", len(ordered), pageNum)
	}
	if firstResp.AutoCount != 200 {
		t.Fatalf("auto_count = %d, want 200", firstResp.AutoCount)
	}
	// Worktree and main repo must be grouped into a single project!
	if len(firstResp.Projects) != 1 || firstResp.Projects[0].Path != projMain {
		t.Fatalf("projects = %+v, want single grouped project %q", firstResp.Projects, projMain)
	}

	// Verify specific target ranks (81, 120, 121, 300, 301, 400, 401, 1000) via:
	// (a) pagination membership, (b) title keyword search, (c) body keyword search.
	targetRanks := []int{81, 120, 121, 300, 301, 400, 401, 1000}
	for _, rank := range targetRanks {
		wantID := fmt.Sprintf("%08x-0000-4000-8000-%012x", rank, rank)
		wantKind := "claude"
		if rank%2 == 0 {
			wantKind = "codex"
		}
		if _, ok := seen[wantKind+":"+wantID]; !ok {
			t.Fatalf("rank %d (%s:%s) missing from paginated 1200 list", rank, wantKind, wantID)
		}

		// Title keyword search using warm gateway cache
		titleQ := fmt.Sprintf("TaskRank-%04d", rank)
		cached := srv.agentHistCache.snapshot(userID, hostID, time.Now())
		var stdinBuf bytes.Buffer
		for i, item := range cached {
			fmt.Fprintf(&stdinBuf, "%d\t%d\t%d\t%s\n", i, item.Size, item.MTimeNS, item.Path)
		}
		tParams := agentSessionsListParams{Query: titleQ, Limit: 40, UseCache: true, SoftSec: 4.6, MaxOutBytes: 340 << 10}
		tOut := runPyList(t, home, tParams, stdinBuf.Bytes())
		tResp, _, terr := srv.mergeAgentSessionsListResponse(userID, hostID, cached, tParams, tOut, time.Now())
		if terr != nil || len(tResp.Sessions) != 1 || tResp.Sessions[0].ID != wantID {
			t.Fatalf("title search %q -> %+v (err=%v), want %s", titleQ, tResp.Sessions, terr, wantID)
		}

		// Body keyword search
		bodyQ := fmt.Sprintf("BodyNeedleRank-%04d", rank)
		bResp := runPyBody(t, home, agentSessionsBodyParams{Query: bodyQ, MaxHits: 40, MaxBytes: 32 << 20, SoftSec: 5.5})
		if len(bResp.Hits) != 1 || bResp.Hits[0].ID != wantID {
			t.Fatalf("body search %q -> %+v, want %s", bodyQ, bResp.Hits, wantID)
		}
	}

	// Verify auto=1 paginates all 200 auto sessions cleanly
	autoSeen := make(map[string]bool)
	var aCur *agentHistoryCursor
	for p := 0; p < 10; p++ {
		cached := srv.agentHistCache.snapshot(userID, hostID, time.Now())
		var stdinBuf bytes.Buffer
		for i, item := range cached {
			fmt.Fprintf(&stdinBuf, "%d\t%d\t%d\t%s\n", i, item.Size, item.MTimeNS, item.Path)
		}
		aParams := agentSessionsListParams{Auto: true, Limit: 40, Cursor: aCur, UseCache: true, SoftSec: 4.6, MaxOutBytes: 340 << 10}
		aOut := runPyList(t, home, aParams, stdinBuf.Bytes())
		aResp, _, aerr := srv.mergeAgentSessionsListResponse(userID, hostID, cached, aParams, aOut, time.Now())
		if aerr != nil {
			t.Fatalf("auto page %d failed: %v", p, aerr)
		}
		for _, s := range aResp.Sessions {
			if !s.Auto {
				t.Fatalf("non-auto leaked into auto=1: %+v", s)
			}
			autoSeen[s.Kind+":"+s.ID] = true
		}
		if !aResp.More {
			break
		}
		c, ok := decodeAgentHistoryCursor(aResp.Next)
		if !ok {
			t.Fatalf("bad auto cursor: %q", aResp.Next)
		}
		aCur = &c
	}
	if len(autoSeen) != 200 {
		t.Fatalf("auto=1 collected %d sessions, want 200", len(autoSeen))
	}

	// Verify cache hit on warm call: claude_new must be empty (except possibly the 1 live file we added).
	cachedWarm := srv.agentHistCache.snapshot(userID, hostID, time.Now())
	var warmStdin bytes.Buffer
	for i, item := range cachedWarm {
		fmt.Fprintf(&warmStdin, "%d\t%d\t%d\t%s\n", i, item.Size, item.MTimeNS, item.Path)
	}
	warmOut := runPyList(t, home, agentSessionsListParams{Limit: 40, UseCache: true}, warmStdin.Bytes())
	var warmEnv rawListEnvelope
	if err := json.Unmarshal(warmOut, &warmEnv); err != nil {
		t.Fatal(err)
	}
	if len(warmEnv.ClaudeNew) > 1 {
		t.Fatalf("warm cache re-parsed %d Claude files, want <= 1 (only newly added live file)", len(warmEnv.ClaudeNew))
	}
	// Verify user isolation: user 999 sees an empty cache snapshot.
	if other := srv.agentHistCache.snapshot(999, hostID, time.Now()); len(other) != 0 {
		t.Fatalf("cache leaked across users: got %d entries for user 999", len(other))
	}
}

// TestAgentHistoryAllFiveAgentsListBodyPreviewResume tests all 5 agents
// (claude, codex, devin, opencode, agy) for:
// - list (title, first, last, repo/worktree)
// - body search (visible text hit, \uXXXX Chinese, case-insensitive, NO tool/system/thinking hit)
// - preview (first, tail, turns, dir_exists true & false, hit_context)
// - resume command args
func TestAgentHistoryAllFiveAgentsListBodyPreviewResume(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	home := t.TempDir()
	liveDir := filepath.Join(home, "proj-live")
	goneDir := filepath.Join(home, "proj-gone")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Create goneDir NOT on disk so dir_exists=false is verified!

	claudeID := "11111111-1111-4111-8111-111111111111"
	claudeGoneID := "11111111-1111-4111-8111-111111111112"
	codexID := "22222222-2222-4222-8222-222222222222"
	devinID := "brave-otter"
	opencodeID := "ses_1234567890abcdef12345678"
	agyID := "33333333-3333-4333-8333-333333333333"

	setup := exec.Command(py, "-c", `
import json, os, sqlite3, sys

home, live_dir, gone_dir = sys.argv[1], sys.argv[2], sys.argv[3]
cl_id, cl_gone_id, cx_id, dv_id, oc_id, agy_id = sys.argv[4:10]
now_s = 1795000000

# 1. Claude (with JSON-escaped Chinese \u91cd\u65b0\u8ba2\u9605, plus tool/thinking/system decoy)
cl_dir = os.path.join(home, '.claude', 'projects', '-proj')
os.makedirs(cl_dir, exist_ok=True)
cl_file = os.path.join(cl_dir, cl_id + '.jsonl')
with open(cl_file, 'w', encoding='utf-8') as f:
    f.write(json.dumps({"type":"user","cwd":live_dir,"entrypoint":"cli","message":{"role":"user","content":"<system-reminder>SECRET_DECOY</system-reminder>"}}) + "\n")
    f.write(json.dumps({"type":"user","cwd":live_dir,"entrypoint":"cli","message":{"role":"user","content":"First Claude turn"}}) + "\n")
    f.write(json.dumps({"type":"assistant","message":{"role":"assistant","content":[
        {"type":"thinking","thinking":"SECRET_DECOY internal thought"},
        {"type":"tool_use","name":"Bash","input":{"command":"echo SECRET_DECOY"}},
        {"type":"text","text":"Claude visible answer"}
    ]}}) + "\n")
    f.write(json.dumps({"type":"user","cwd":live_dir,"entrypoint":"cli","message":{"role":"user","content":[{"type":"tool_result","content":"SECRET_DECOY tool output"}]}}) + "\n")
    # Write ASCII-escaped Chinese (\u91cd\u65b0\u8ba2\u9605 = 重新订阅)
    f.write(json.dumps({"type":"user","cwd":live_dir,"entrypoint":"cli","message":{"role":"user","content":"Please check 重新订阅 after reconnect"}}, ensure_ascii=True) + "\n")
    f.write(json.dumps({"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Fixed reconnect subscribe"}]}}) + "\n")
    f.write(json.dumps({"type":"custom-title","customTitle":"Claude Custom Title"}) + "\n")
    f.write(json.dumps({"type":"ai-title","aiTitle":"Claude AI Title"}) + "\n")
    f.write(json.dumps({"type":"last-prompt","lastPrompt":"Please check 重新订阅 after reconnect"}) + "\n")
os.utime(cl_file, (now_s, now_s))

# Claude with deleted directory (dir_exists=False)
cl_gone = os.path.join(cl_dir, cl_gone_id + '.jsonl')
with open(cl_gone, 'w', encoding='utf-8') as f:
    f.write(json.dumps({"type":"user","cwd":gone_dir,"entrypoint":"cli","message":{"role":"user","content":"Deleted dir convo"}}) + "\n")
os.utime(cl_gone, (now_s - 10, now_s - 10))

# 2. Codex (with state_5.sqlite + rollout file)
cx_dir = os.path.join(home, '.codex')
cx_rdir = os.path.join(cx_dir, 'sessions', '2026', '12', '15')
os.makedirs(cx_rdir, exist_ok=True)
cx_rpath = os.path.join(cx_rdir, f"rollout-2026-12-15-{cx_id}.jsonl")
with open(cx_rpath, 'w', encoding='utf-8') as f:
    f.write(json.dumps({"type":"session_meta","payload":{"id":cx_id,"cwd":live_dir}}) + "\n")
    f.write(json.dumps({"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"SECRET_DECOY system injection"}]}}) + "\n")
    f.write(json.dumps({"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"SECRET_DECOY reasoning"}]}}) + "\n")
    f.write(json.dumps({"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"input_text","text":"Codex turn one"}]}}}) + "\n")
    f.write(json.dumps({"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Codex matched 重新订阅 here"}]}}) + "\n")
    f.write(json.dumps({"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"input_text","text":"Codex turn two"}]}}}) + "\n")
con = sqlite3.connect(os.path.join(cx_dir, 'state_5.sqlite'))
con.execute("CREATE TABLE threads (id TEXT, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT)")
con.execute("INSERT INTO threads VALUES (?, ?, 'Codex Named', 'Codex Title', 'Codex turn one', 'Codex turn two', 'vscode', 'user', 0, ?, ?, ?)", (cx_id, live_dir, now_s - 1, (now_s - 1) * 1000, cx_rpath))
con.commit()
con.close()

# 3. Devin (sessions.db with message_nodes + prompt_history)
dv_dir = os.path.join(home, '.local', 'share', 'devin', 'cli')
os.makedirs(dv_dir, exist_ok=True)
con = sqlite3.connect(os.path.join(dv_dir, 'sessions.db'))
con.execute("CREATE TABLE sessions (id TEXT, working_directory TEXT, title TEXT, last_activity_at INTEGER, hidden INTEGER, main_chain_id INTEGER)")
con.execute("CREATE TABLE prompt_history (id INTEGER PRIMARY KEY, session_id TEXT, content TEXT, is_shell INTEGER)")
con.execute("CREATE TABLE message_nodes (session_id TEXT, node_id INTEGER, parent_node_id INTEGER, metadata TEXT, chat_message TEXT)")
con.execute("INSERT INTO sessions VALUES (?, ?, 'Devin Retry Task', ?, 0, 4)", (dv_id, live_dir, now_s - 2))
con.execute("INSERT INTO prompt_history VALUES (1, ?, 'Devin first ask', 0)", (dv_id,))
con.execute("INSERT INTO prompt_history VALUES (2, ?, 'Devin last ask', 0)", (dv_id,))
con.execute("INSERT INTO message_nodes VALUES (?, 1, NULL, '{}', ?)", (dv_id, json.dumps({"role":"user","content":"Devin first ask","metadata":{"is_user_input":True}})))
con.execute("INSERT INTO message_nodes VALUES (?, 2, 1, '{}', ?)", (dv_id, json.dumps({"role":"assistant","content":"Devin mentions 重新订阅 cleanly","thinking":{"thinking":"SECRET_DECOY devin thought"}})))
con.execute("INSERT INTO message_nodes VALUES (?, 3, 2, '{}', ?)", (dv_id, json.dumps({"role":"tool","content":"SECRET_DECOY tool result"})))
con.execute("INSERT INTO message_nodes VALUES (?, 4, 3, '{}', ?)", (dv_id, json.dumps({"role":"user","content":"Devin last ask","metadata":{"is_user_input":True}})))
con.commit()
con.close()

# 4. OpenCode (opencode.db v2 with session_v2 + session_message + session_part)
oc_dir = os.path.join(home, '.local', 'share', 'opencode')
os.makedirs(oc_dir, exist_ok=True)
con = sqlite3.connect(os.path.join(oc_dir, 'opencode.db'))
con.execute("CREATE TABLE session_v2 (id TEXT, directory TEXT, title TEXT, time_updated INTEGER, parent_id TEXT, time_archived INTEGER)")
con.execute("CREATE TABLE session_message (id TEXT, session_id TEXT, type TEXT, seq INTEGER, time_created INTEGER, data TEXT)")
con.execute("CREATE TABLE session_part (session_id TEXT, message_id TEXT, ordinal INTEGER, data TEXT)")
con.execute("INSERT INTO session_v2 VALUES (?, ?, 'OpenCode Gateway Task', ?, NULL, NULL)", (oc_id, live_dir, (now_s - 3) * 1000))
con.execute("INSERT INTO session_message VALUES ('msg_1', ?, 'user', 1, 1000, ?)", (oc_id, json.dumps({"text":"OpenCode first msg"})))
con.execute("INSERT INTO session_message VALUES ('msg_2', ?, 'assistant', 2, 2000, ?)", (oc_id, json.dumps({"content":[]})))
con.execute("INSERT INTO session_part VALUES (?, 'msg_2', 0, ?)", (oc_id, json.dumps({"type":"reasoning","text":"SECRET_DECOY oc reasoning"})))
con.execute("INSERT INTO session_part VALUES (?, 'msg_2', 1, ?)", (oc_id, json.dumps({"type":"text","text":"OpenCode answer about 重新订阅"})))
con.execute("INSERT INTO session_message VALUES ('msg_3', ?, 'user', 3, 3000, ?)", (oc_id, json.dumps({"text":"OpenCode last msg"})))
con.commit()
con.close()

# 5. Antigravity (conversation_summaries.db + transcript_full.jsonl)
agy_dir = os.path.join(home, '.gemini', 'antigravity-cli')
agy_log_dir = os.path.join(agy_dir, 'brain', agy_id, '.system_generated', 'logs')
os.makedirs(agy_log_dir, exist_ok=True)
con = sqlite3.connect(os.path.join(agy_dir, 'conversation_summaries.db'))
con.execute("CREATE TABLE conversation_summaries (conversation_id TEXT, title TEXT, preview TEXT, last_modified_time TEXT, workspace_uris TEXT, parent_conversation_id TEXT, nesting_depth INTEGER, killed INTEGER, app_data_dir TEXT)")
con.execute("INSERT INTO conversation_summaries VALUES (?, 'Agy Session Title', 'Agy first prompt', '2026-12-15T10:00:00Z', ?, '', 0, 0, 'antigravity-cli')", (agy_id, json.dumps(["file://" + live_dir])))
con.commit()
con.close()
with open(os.path.join(agy_log_dir, 'transcript_full.jsonl'), 'w', encoding='utf-8') as f:
    f.write(json.dumps({"step_index":1,"type":"USER_INPUT","content":"<USER_REQUEST>Agy first prompt</USER_REQUEST><ADDITIONAL_METADATA>SECRET_DECOY</ADDITIONAL_METADATA>"}) + "\n")
    f.write(json.dumps({"step_index":2,"type":"PLANNER_RESPONSE","thinking":"SECRET_DECOY agy thought","content":"Agy reply covers 重新订阅 thoroughly"}) + "\n")
    f.write(json.dumps({"step_index":3,"type":"GENERIC","content":"SECRET_DECOY tool generic output"}) + "\n")
    f.write(json.dumps({"step_index":4,"type":"USER_INPUT","content":"<USER_REQUEST>Agy second prompt</USER_REQUEST>"}) + "\n")
`, home, liveDir, goneDir, claudeID, claudeGoneID, codexID, devinID, opencodeID, agyID)
	if out, err := setup.CombinedOutput(); err != nil {
		t.Skipf("setup failed: %v (%s)", err, out)
	}

	// 1. List check across all 5 agents
	listOut := runPyList(t, home, agentSessionsListParams{Limit: 40, UseCache: false}, nil)
	sessions, code, warns, perr := parseAgentSessionsResult(listOut)
	if perr != nil || code != "" || len(warns) != 0 {
		t.Fatalf("list failed: code=%q warns=%+v err=%v", code, warns, perr)
	}
	byKind := map[string]agentOldSession{}
	for _, s := range sessions {
		if s.ID == claudeGoneID {
			continue
		}
		byKind[s.Kind] = s
	}
	for _, k := range []string{"claude", "codex", "devin", "opencode", "agy"} {
		s, ok := byKind[k]
		if !ok {
			t.Fatalf("missing agent kind %q in list: %+v", k, sessions)
		}
		if s.Title == "" {
			t.Fatalf("%s has empty title: %+v", k, s)
		}
	}
	// Verify Claude title priority: custom-title beats ai-title
	if byKind["claude"].Title != "Claude Custom Title" {
		t.Fatalf("claude title = %q, want custom-title over ai-title", byKind["claude"].Title)
	}
	if byKind["claude"].Last != "Please check 重新订阅 after reconnect" {
		t.Fatalf("claude last = %q", byKind["claude"].Last)
	}
	// Verify Codex title priority: name beats title
	if byKind["codex"].Title != "Codex Named" {
		t.Fatalf("codex title = %q, want Codex Named", byKind["codex"].Title)
	}
	// Verify Devin last prompt
	if byKind["devin"].Last != "Devin last ask" {
		t.Fatalf("devin last = %q, want Devin last ask", byKind["devin"].Last)
	}
	// Verify OpenCode first/last enriched
	if byKind["opencode"].First != "OpenCode first msg" || byKind["opencode"].Last != "OpenCode last msg" {
		t.Fatalf("opencode first/last = %q / %q", byKind["opencode"].First, byKind["opencode"].Last)
	}

	// 2. Body search: SECRET_DECOY (only in thinking/tool/system/metadata) MUST return 0 hits!
	decoyResp := runPyBody(t, home, agentSessionsBodyParams{Query: "SECRET_DECOY", MaxHits: 40, MaxBytes: 32 << 20, SoftSec: 5.5})
	if len(decoyResp.Hits) != 0 {
		t.Fatalf("body search matched hidden tool/thinking/system content: %+v", decoyResp.Hits)
	}

	// 3. Body search: 重新订阅 MUST hit all 5 agents (including JSON \uXXXX in Claude)!
	hitResp := runPyBody(t, home, agentSessionsBodyParams{Query: "重新订阅", MaxHits: 40, MaxBytes: 32 << 20, SoftSec: 5.5})
	hitByKind := map[string]agentBodySearchHit{}
	for _, h := range hitResp.Hits {
		hitByKind[h.Kind] = h
		if len([]rune(h.Snippet)) > 200 {
			t.Fatalf("%s snippet exceeds 200 runes: %d", h.Kind, len([]rune(h.Snippet)))
		}
		if h.HitLoc == "" {
			t.Fatalf("%s missing hit_loc: %+v", h.Kind, h)
		}
	}
	for _, k := range []string{"claude", "codex", "devin", "opencode", "agy"} {
		if _, ok := hitByKind[k]; !ok {
			t.Fatalf("body search missed %q (got %+v)", k, hitResp.Hits)
		}
	}

	// 4. Preview for all 5 agents (including hit_context and dir_exists=true)
	for _, k := range []string{"claude", "codex", "devin", "opencode", "agy"} {
		h := hitByKind[k]
		pv := runPyPreview(t, home, agentSessionsPreviewParams{Kind: k, ID: h.ID, Dir: h.Dir, HitLoc: h.HitLoc})
		if !pv.Found {
			t.Fatalf("preview %s not found: %+v", k, pv)
		}
		if !pv.DirExists {
			t.Fatalf("preview %s dir_exists = false for existing dir %q", k, pv.Dir)
		}
		if len(pv.Tail) == 0 {
			t.Fatalf("preview %s empty tail: %+v", k, pv)
		}
		if len(pv.HitContext) == 0 {
			t.Fatalf("preview %s empty hit_context for hit_loc=%q", k, h.HitLoc)
		}
		hasHitMark := false
		for _, m := range pv.HitContext {
			if m.IsHit {
				hasHitMark = true
			}
			if strings.Contains(m.Text, "SECRET_DECOY") {
				t.Fatalf("preview %s leaked hidden content: %+v", k, m)
			}
		}
		if !hasHitMark {
			t.Fatalf("preview %s hit_context missing is_hit=true: %+v", k, pv.HitContext)
		}
	}

	// Preview on deleted directory -> dir_exists=false
	pvGone := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "claude", ID: claudeGoneID, Dir: goneDir})
	if !pvGone.Found || pvGone.DirExists {
		t.Fatalf("preview for deleted dir: found=%v dir_exists=%v, want found=true dir_exists=false", pvGone.Found, pvGone.DirExists)
	}

	// 5. Resume args for all 5 kinds
	resumeChecks := []struct {
		kind string
		id   string
		want string
	}{
		{"claude", claudeID, "--resume " + claudeID},
		{"codex", codexID, "resume " + codexID},
		{"devin", devinID, "-r " + devinID},
		{"opencode", opencodeID, "--session " + opencodeID},
		{"agy", agyID, "--conversation " + agyID},
	}
	for _, rc := range resumeChecks {
		got := strings.Join(agentArgs(rc.kind, agentStart{resume: rc.id}), " ")
		if !strings.Contains(got, rc.want) {
			t.Fatalf("agentArgs(%s) = %q, want substring %q", rc.kind, got, rc.want)
		}
	}
}

// TestAgentBodySearchLargeFileCursorAndCrossChunk verifies:
// - Cross-chunk match (line spanning 256 KiB chunk boundary) is found
// - Mid-file cursor resumes a large file (> max_bytes) cleanly without missing a late hit
// - Proxy performance test: first screen < 2s and body search batch < 7s
func TestAgentBodySearchLargeFileCursorAndCrossChunk(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	clDir := filepath.Join(home, ".claude", "projects", "-proj")
	if err := os.MkdirAll(clDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}

	// Build 120 files (~25 MiB total) where the largest file (~3 MiB) puts a target
	// near the end beyond a 1 MiB per-batch max_bytes cap to exercise mid-file resume.
	bigSID := "44444444-4444-4444-8444-444444444444"
	bigPath := filepath.Join(clDir, bigSID+".jsonl")
	var bigBuf bytes.Buffer
	bigBuf.WriteString(`{"type":"user","cwd":` + jsonQuote(proj) + `,"entrypoint":"cli","message":{"role":"user","content":"Big file start"}}` + "\n")
	pad := strings.Repeat("filler words without target ", 400) // ~11 KiB per line
	for i := 0; i < 240; i++ {
		bigBuf.WriteString(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + pad + `"}]}}` + "\n")
	}
	// Late hit at ~2.7 MiB (guaranteed across multiple 256 KiB chunks and past 1 MiB max_bytes)
	bigBuf.WriteString(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Late needle CrossChunkToken_98765 found at end"}]}}` + "\n")
	bigBuf.WriteString(`{"type":"last-prompt","lastPrompt":"Big file tail"}` + "\n")
	if err := os.WriteFile(bigPath, bigBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	// Add 119 smaller files (~150 KiB each)
	smallPad := strings.Repeat("x", 1024)
	for i := 1; i < 120; i++ {
		sid := fmt.Sprintf("55555555-0000-4000-8000-%012x", i)
		p := filepath.Join(clDir, sid+".jsonl")
		var sb bytes.Buffer
		sb.WriteString(`{"type":"user","cwd":` + jsonQuote(proj) + `,"entrypoint":"cli","message":{"role":"user","content":"File ` + fmt.Sprint(i) + `"}}` + "\n")
		for j := 0; j < 20; j++ {
			sb.WriteString(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + smallPad + `"}]}}` + "\n")
		}
		if err := os.WriteFile(p, sb.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := time.Unix(1794000000-int64(i), 0)
		_ = os.Chtimes(p, ts, ts)
	}
	bigT := time.Unix(1795000000, 0)
	_ = os.Chtimes(bigPath, bigT, bigT)

	// Measure first-screen list latency
	t0 := time.Now()
	listOut := runPyList(t, home, agentSessionsListParams{Limit: 40, UseCache: false}, nil)
	listElapsed := time.Since(t0)
	if listElapsed >= 2*time.Second {
		t.Fatalf("first screen list took %v, want < 2s", listElapsed)
	}
	listSessions := parseAgentSessions(listOut)
	if len(listSessions) != 40 {
		t.Fatalf("first page len = %d, want 40", len(listSessions))
	}

	// Search with small max_bytes (1 MiB) so the 2.7 MiB file pauses mid-file and resumes via cursor!
	var bCur *agentBodySearchCursor
	found := false
	batches := 0
	for batches < 10 {
		batches++
		bt0 := time.Now()
		resp := runPyBody(t, home, agentSessionsBodyParams{
			Query:    "crosschunktoken_98765", // case-insensitive check too
			MaxHits:  40,
			MaxBytes: 1 << 20,
			SoftSec:  5.5,
			Cursor:   bCur,
		})
		if dt := time.Since(bt0); dt >= 7*time.Second {
			t.Fatalf("body search batch %d took %v, want < 7s", batches, dt)
		}
		for _, h := range resp.Hits {
			if h.ID == bigSID {
				found = true
				break
			}
		}
		if found {
			break
		}
		if !resp.More || resp.Next == "" {
			t.Fatalf("stopped after %d batches without finding late hit", batches)
		}
		c, ok := decodeAgentBodyCursor(resp.Next)
		if !ok {
			t.Fatalf("invalid body cursor: %q", resp.Next)
		}
		if batches == 1 && c.Off <= 0 {
			t.Fatalf("expected mid-file offset > 0 on batch 1, got %+v", c)
		}
		bCur = &c
	}
	if !found || batches < 2 {
		t.Fatalf("found=%v batches=%d, want found=true across >= 2 batches", found, batches)
	}
}

// Codex keeps threads whose files are gone. Looking for each of them in every day's
// folder used up the time of every search, so that nothing was ever found.
func TestAgentBodySearchManyCodexThreadsWithoutFiles(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	sessions := filepath.Join(home, ".codex", "sessions")
	day := ""
	for d := 0; d < 360; d++ {
		day = filepath.Join(sessions, "2026", fmt.Sprintf("%02d", d/30+1), fmt.Sprintf("%02d", d%30+1))
		if err := os.MkdirAll(day, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	// Its file is not where the database says: it must be found by its ID.
	sid := "66666666-0000-4000-8000-000000000001"
	line := `{"type":"session_meta","payload":{"id":` + jsonQuote(sid) + `,"cwd":` + jsonQuote(proj) + `}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"user_message","message":"MOVED_FILE_NEEDLE"}}` + "\n"
	if err := os.WriteFile(filepath.Join(day, "rollout-2026-12-30T10-00-00-"+sid+".jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	// A newer one is searched first: a search always gets through that much, however late it is.
	newer := "66666666-0000-4000-8000-000000000000"
	newerPath := filepath.Join(day, "rollout-2026-12-30T11-00-00-"+newer+".jsonl")
	if err := os.WriteFile(newerPath, []byte(strings.NewReplacer(sid, newer, "MOVED_FILE_NEEDLE", "something else").Replace(line)), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(home, ".codex", "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, title TEXT, first_user_message TEXT, source TEXT, archived INTEGER, updated_at INTEGER, rollout_path TEXT)`, nil},
		{`WITH RECURSIVE n(i) AS (SELECT 2 UNION ALL SELECT i + 1 FROM n WHERE i < 3000)
			INSERT INTO threads SELECT printf('66666666-0000-4000-8000-%012d', i), ?, 'Gone', '', 'cli', 0, 1795000000 + i, '/gone/' || i || '.jsonl' FROM n`, []any{proj}},
		{`INSERT INTO threads VALUES (?, ?, 'Moved', '', 'cli', 0, 1795000000, '/gone/1.jsonl')`, []any{sid, proj}},
		{`INSERT INTO threads VALUES (?, ?, 'Newer', '', 'cli', 0, 1796000000, ?)`, []any{newer, proj, newerPath}},
	} {
		if _, err := db.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	resp := runPyBody(t, home, agentSessionsBodyParams{Query: "MOVED_FILE_NEEDLE", Kinds: []string{"codex"}, MaxHits: 40, MaxBytes: agentBodySearchMaxBytes, SoftSec: agentBodySearchSoftSec, HardAlarm: 14})
	if len(resp.Hits) != 1 || resp.Hits[0].ID != sid || resp.More {
		t.Fatalf("hits=%+v more=%v checked=%d, want only %s and no more", resp.Hits, resp.More, resp.Checked, sid)
	}
}

// TestAgentBodySearchProcessStopsOnCancel verifies that closing stdin (what the
// gateway does when HTTP is aborted or a new search supersedes the old one)
// terminates the host python3 process immediately with zero residual processes.
func TestAgentBodySearchProcessStopsOnCancel(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	clDir := filepath.Join(home, ".claude", "projects", "-proj")
	if err := os.MkdirAll(clDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	// Create a big file (~24 MiB) so the scan takes measurable time unless canceled.
	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + strings.Repeat("abcdef ", 200) + `"}]}}` + "\n"
	big := filepath.Join(clDir, "66666666-6666-4666-8666-666666666666.jsonl")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"user","cwd":` + jsonQuote(proj) + `,"entrypoint":"cli","message":{"role":"user","content":"start"}}` + "\n")
	for i := 0; i < 16000; i++ {
		_, _ = f.WriteString(line)
	}
	_ = f.Close()

	params := agentSessionsBodyParams{
		Query:      "never-matching-needle-xyz",
		MaxHits:    40,
		MaxBytes:   32 << 20,
		SoftSec:    5.5,
		WatchStdin: true,
		HardAlarm:  14,
	}
	cmd := exec.Command("/bin/sh", "-c", agentSessionsBodyCommand(params))
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid

	// Let python start, then close stdin to trigger immediate watchdog exit.
	time.Sleep(60 * time.Millisecond)
	_ = stdinPipe.Close()

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("body search process did not exit within 2s after stdin close")
	}
	// Confirm PID no longer exists.
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("residual process %d still alive after cancel", pid)
	}
}

func TestAgentBodySearchHubSinglePerHost(t *testing.T) {
	var hub agentBodySearchHub
	ctx := context.Background()
	canceled1 := make(chan struct{})
	rel1, busy1 := hub.acquire(ctx, 1, 10, func() { close(canceled1) })
	if busy1 || rel1 == nil {
		t.Fatalf("first acquire failed: busy=%v", busy1)
	}
	// Same user starting a 2nd search on host 1 must immediately cancel the 1st.
	go func() {
		<-canceled1
		rel1()
	}()
	canceled2 := make(chan struct{})
	rel2, busy2 := hub.acquire(ctx, 1, 10, func() { close(canceled2) })
	if busy2 || rel2 == nil {
		t.Fatalf("second acquire failed: busy=%v", busy2)
	}
	select {
	case <-canceled1:
	default:
		t.Fatal("first search was not canceled when superseded by same user")
	}
	// cancelForUser cancels slot 2.
	if !hub.cancelForUser(1, 10) {
		t.Fatal("cancelForUser returned false for active search")
	}
	select {
	case <-canceled2:
	default:
		t.Fatal("cancelForUser did not invoke cancel func")
	}
	rel2()
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestAgentPreviewTruncatedFlag(t *testing.T) {
	// 1. Go-side parseAgentPreviewResult sets Truncated only when clipping actually occurred,
	//    never merely because a short message ends with an ellipsis.
	raw := []byte(fmt.Sprintf(
		`{"found":true,"id":"11111111-1111-1111-1111-111111111111","kind":"claude","dir":"/tmp","dir_exists":true,"tail":[{"role":"assistant","text":"short ending with ellipsis…"},{"role":"assistant","text":%s}]}`,
		jsonQuote(strings.Repeat("x", 850)),
	))
	parsed, code, err := parseAgentPreviewResult(raw)
	if err != nil || code != "" {
		t.Fatalf("parseAgentPreviewResult failed: code=%q err=%v", code, err)
	}
	if len(parsed.Tail) != 2 {
		t.Fatalf("tail len = %d, want 2", len(parsed.Tail))
	}
	if parsed.Tail[0].Truncated {
		t.Fatalf("short message ending with ellipsis must NOT be marked truncated")
	}
	if !parsed.Tail[1].Truncated {
		t.Fatalf("850-rune message clipped by Go must be marked truncated")
	}

	// 2. End-to-end Python preview script sets truncated=true on >800-rune messages and omits it otherwise.
	home := t.TempDir()
	projDir := filepath.Join(home, "work")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	clDir := filepath.Join(home, ".claude", "projects", "-work")
	if err := os.MkdirAll(clDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sid := "22222222-2222-2222-2222-222222222222"
	longReply := "First block:\n```bash\necho ok\n```\n\nSecond block:\n```bash\n" + strings.Repeat("echo line\n", 100) + "```"
	lines := []string{
		fmt.Sprintf(`{"type":"user","cwd":%s,"message":{"role":"user","content":"Question one"}}`, jsonQuote(projDir)),
		`{"type":"assistant","message":{"role":"assistant","content":"Short reply ending with ellipsis…"}}`,
		fmt.Sprintf(`{"type":"user","cwd":%s,"message":{"role":"user","content":"Question two"}}`, jsonQuote(projDir)),
		fmt.Sprintf(`{"type":"assistant","message":{"role":"assistant","content":%s}}`, jsonQuote(longReply)),
	}
	if err := os.WriteFile(filepath.Join(clDir, sid+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pv := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "claude", ID: sid, Dir: projDir})
	if !pv.Found || len(pv.Tail) < 4 {
		t.Fatalf("unexpected preview: found=%v tail=%d", pv.Found, len(pv.Tail))
	}
	if pv.Tail[1].Truncated {
		t.Fatalf("short assistant message ending with ellipsis must NOT be truncated: %+v", pv.Tail[1])
	}
	if !pv.Tail[3].Truncated {
		t.Fatalf("long assistant message (>800 runes) must have truncated=true: %+v", pv.Tail[3])
	}
	if strings.HasSuffix(pv.Tail[3].Text, "……") {
		t.Fatalf("truncated message must not get double ellipsis: %q", pv.Tail[3].Text)
	}
}

func TestAgentListSnippetPast200Chars(t *testing.T) {
	home := t.TempDir()
	projDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("background context padding text ", 10) // > 300 chars
	nowSec := time.Now().Unix()
	nowMS := nowSec * 1000
	nowISO := time.Now().UTC().Format(time.RFC3339)

	// 1. Codex SQLite: one thread hits in first_user_message past 200 chars, one hits in preview past 200 chars,
	//    and one hits within first 200 chars (should NOT emit snippet).
	cxDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(cxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cxDB, err := sql.Open("sqlite", filepath.Join(cxDir, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = cxDB.Exec(`CREATE TABLE threads (
		id TEXT PRIMARY KEY,
		cwd TEXT,
		name TEXT,
		title TEXT,
		first_user_message TEXT,
		preview TEXT,
		source TEXT,
		updated_at INTEGER,
		archived INTEGER DEFAULT 0
	)`)
	if err != nil {
		t.Fatal(err)
	}
	cxFirstID := "11111111-1111-1111-1111-111111111101"
	cxLastID := "11111111-1111-1111-1111-111111111102"
	cxShortID := "11111111-1111-1111-1111-111111111103"
	_, err = cxDB.Exec(
		`INSERT INTO threads(id, cwd, name, title, first_user_message, preview, source, updated_at, archived) VALUES
		(?, ?, 'Codex First Long', '', ?, 'short preview', 'cli', ?, 0),
		(?, ?, 'Codex Last Long', '', 'short opening', ?, 'cli', ?, 0),
		(?, ?, 'Codex Short Hit', '', 'early cxneedle_short in first 200', 'short preview', 'cli', ?, 0)`,
		cxFirstID, projDir, pad+"cxneedle_first_tail after 300 chars", nowSec,
		cxLastID, projDir, pad+"cxneedle_last_tail after 300 chars", nowSec-1,
		cxShortID, projDir, nowSec-2,
	)
	if err != nil {
		t.Fatal(err)
	}
	cxDB.Close()

	// 2. Antigravity SQLite: preview has keyword past 200 chars.
	agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agyDB, err := sql.Open("sqlite", filepath.Join(agyDir, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = agyDB.Exec(`CREATE TABLE conversation_summaries (
		conversation_id TEXT PRIMARY KEY,
		title TEXT,
		preview TEXT,
		last_modified_time TEXT,
		workspace_uris TEXT,
		parent_conversation_id TEXT DEFAULT '',
		nesting_depth INTEGER DEFAULT 0,
		killed INTEGER DEFAULT 0,
		app_data_dir TEXT DEFAULT 'antigravity-cli'
	)`)
	if err != nil {
		t.Fatal(err)
	}
	agyID := "22222222-2222-2222-2222-222222222201"
	_, err = agyDB.Exec(
		`INSERT INTO conversation_summaries(conversation_id, title, preview, last_modified_time, workspace_uris) VALUES (?, ?, ?, ?, ?)`,
		agyID, "Agy Long Preview", pad+"agyneedle_tail after 300 chars", nowISO, fmt.Sprintf(`[%s]`, jsonQuote(projDir)),
	)
	if err != nil {
		t.Fatal(err)
	}
	agyDB.Close()

	// 3. Devin SQLite: prompt_history last prompt has keyword past 200 chars.
	dvDir := filepath.Join(home, ".local", "share", "devin", "cli")
	if err := os.MkdirAll(dvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dvDB, err := sql.Open("sqlite", filepath.Join(dvDir, "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = dvDB.Exec(`CREATE TABLE sessions (id TEXT PRIMARY KEY, working_directory TEXT, title TEXT, last_activity_at INTEGER, hidden INTEGER DEFAULT 0);
		CREATE TABLE prompt_history (id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT, content TEXT, is_shell INTEGER DEFAULT 0);`)
	if err != nil {
		t.Fatal(err)
	}
	dvID := "devin-long-001"
	_, err = dvDB.Exec(`INSERT INTO sessions(id, working_directory, title, last_activity_at) VALUES (?, ?, ?, ?)`, dvID, projDir, "Devin Long Prompt", nowMS)
	if err != nil {
		t.Fatal(err)
	}
	_, err = dvDB.Exec(`INSERT INTO prompt_history(session_id, content, is_shell) VALUES (?, ?, 0), (?, ?, 0)`,
		dvID, "first short prompt",
		dvID, pad+"dvneedle_last_tail after 300 chars",
	)
	if err != nil {
		t.Fatal(err)
	}
	dvDB.Close()

	// 4. OpenCode SQLite: user message has keyword past 200 chars.
	ocDir := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(ocDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ocDB, err := sql.Open("sqlite", filepath.Join(ocDir, "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = ocDB.Exec(`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, directory TEXT, title TEXT, time_updated INTEGER, parent_id TEXT, time_archived INTEGER);
		CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, type TEXT, seq INTEGER, time_created INTEGER, data TEXT);`)
	if err != nil {
		t.Fatal(err)
	}
	ocID := "ses_longmsg0001"
	_, err = ocDB.Exec(`INSERT INTO session_v2(id, directory, title, time_updated) VALUES (?, ?, ?, ?)`, ocID, projDir, "OpenCode Long Msg", nowMS)
	if err != nil {
		t.Fatal(err)
	}
	ocData, _ := json.Marshal(map[string]string{"text": pad + "ocneedle_tail after 300 chars"})
	_, err = ocDB.Exec(`INSERT INTO session_message(id, session_id, type, seq, time_created, data) VALUES ('m1', ?, 'user', 1, ?, ?)`, ocID, nowMS, string(ocData))
	if err != nil {
		t.Fatal(err)
	}
	ocDB.Close()

	// 5. Claude JSONL: opening user message has keyword past 200 chars.
	clDir := filepath.Join(home, ".claude", "projects", "-repo")
	if err := os.MkdirAll(clDir, 0o755); err != nil {
		t.Fatal(err)
	}
	clID := "33333333-3333-3333-3333-333333333301"
	clLine := fmt.Sprintf(`{"type":"user","cwd":%s,"message":{"role":"user","content":%s}}`, jsonQuote(projDir), jsonQuote(pad+"clneedle_tail after 300 chars"))
	if err := os.WriteFile(filepath.Join(clDir, clID+".jsonl"), []byte(clLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	checkHit := func(kind, q, wantID string) agentOldSession {
		t.Helper()
		out := runPyList(t, home, agentSessionsListParams{Query: q, Kinds: []string{kind}, Limit: 20, UseCache: false}, nil)
		sessions, code, _, perr := parseAgentSessionsResult(out)
		if perr != nil || code != "" {
			t.Fatalf("%s query %q failed: code=%q err=%v", kind, q, code, perr)
		}
		if len(sessions) != 1 || sessions[0].ID != wantID {
			t.Fatalf("%s query %q sessions = %+v, want id %s", kind, q, sessions, wantID)
		}
		return sessions[0]
	}

	s1 := checkHit("codex", "cxneedle_first_tail", cxFirstID)
	if !strings.Contains(s1.Snippet, "cxneedle_first_tail") {
		t.Fatalf("codex first >200 hit missing snippet: %+v", s1)
	}
	if len([]rune(s1.Snippet)) > 200 {
		t.Fatalf("codex first snippet > 200 runes: %d", len([]rune(s1.Snippet)))
	}

	s2 := checkHit("codex", "cxneedle_last_tail", cxLastID)
	if !strings.Contains(s2.Snippet, "cxneedle_last_tail") {
		t.Fatalf("codex last >200 hit missing snippet: %+v", s2)
	}

	s3 := checkHit("codex", "cxneedle_short", cxShortID)
	if s3.Snippet != "" {
		t.Fatalf("codex hit already visible in first 200 chars should not emit snippet: %+v", s3)
	}

	s4 := checkHit("agy", "agyneedle_tail", agyID)
	if !strings.Contains(s4.Snippet, "agyneedle_tail") {
		t.Fatalf("agy >200 hit missing snippet: %+v", s4)
	}

	s5 := checkHit("devin", "dvneedle_last_tail", dvID)
	if !strings.Contains(s5.Snippet, "dvneedle_last_tail") {
		t.Fatalf("devin >200 hit missing snippet: %+v", s5)
	}

	s6 := checkHit("opencode", "ocneedle_tail", ocID)
	if !strings.Contains(s6.Snippet, "ocneedle_tail") {
		t.Fatalf("opencode >200 hit missing snippet: %+v", s6)
	}

	// Claude conversations are matched on the clipped fields the gateway caches,
	// so one is never found on the first search and gone on the next: a word past
	// them is for the text search, whether or not the file was read this time.
	for q, want := range map[string]int{"clneedle_tail": 0, "background": 1} {
		check := func(how string, got []agentOldSession) {
			t.Helper()
			if len(got) != want || (want == 1 && got[0].ID != clID) {
				t.Fatalf("claude query %q (%s) = %+v, want %d", q, how, got, want)
			}
		}
		out := runPyList(t, home, agentSessionsListParams{Query: q, Kinds: []string{"claude"}, Limit: 20}, nil)
		sessions, code, _, err := parseAgentSessionsResult(out)
		if err != nil || code != "" {
			t.Fatalf("parse %q: code=%q err=%v", q, code, err)
		}
		check("no cache", sessions)

		srv := &Server{}
		params := agentSessionsListParams{Query: q, Kinds: []string{"claude"}, Limit: 20, UseCache: true, SoftSec: 5, MaxOutBytes: 340 << 10}
		for _, how := range []string{"read now", "from the cache"} {
			now := time.Now()
			cached := srv.agentHistCache.snapshot(1, 1, now)
			if how == "from the cache" && len(cached) != 1 {
				t.Fatalf("cached = %+v, want the one conversation", cached)
			}
			var manifest bytes.Buffer
			for idx, c := range cached {
				fmt.Fprintf(&manifest, "%d\t%d\t%d\t%s\n", idx, c.Size, c.MTimeNS, c.Path)
			}
			resp, code, err := srv.mergeAgentSessionsListResponse(1, 1, cached, params, runPyList(t, home, params, manifest.Bytes()), now)
			if err != nil || code != "" {
				t.Fatalf("merge %q (%s): code=%q err=%v", q, how, code, err)
			}
			check(how, resp.Sessions)
		}
	}
}
