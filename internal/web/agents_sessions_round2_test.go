package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
)

// Finding #4: Total serialized JSON output across 300 Chinese Claude + 41 Chinese Codex
// sessions must stay strictly within agentHistoryListOutMax (384 KiB) and remain valid JSON.
func TestRound2Finding04OutputBudget300Claude41Codex(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	home := t.TempDir()
	projDir := filepath.Join(home, ".claude", "projects", "-work-proj-alpha")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	longZH := strings.Repeat("历史对话输出预算边界中文测试内容", 12)
	for i := 0; i < 300; i++ {
		sid := fmt.Sprintf("11111111-1111-4111-8111-%012d", i)
		p := filepath.Join(projDir, sid+".jsonl")
		lines := fmt.Sprintf(
			"{\"type\":\"user\",\"entrypoint\":\"cli\",\"cwd\":\"/work/proj-alpha-%03d\",\"message\":{\"content\":%s}}\n"+
				"{\"type\":\"ai-title\",\"aiTitle\":%s}\n"+
				"{\"type\":\"last-prompt\",\"lastPrompt\":%s}\n",
			i, jsonQuote(longZH), jsonQuote(fmt.Sprintf("中文标题-%03d-%s", i, longZH)), jsonQuote("最后一句-"+longZH),
		)
		if err := os.WriteFile(p, []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-time.Duration(i) * time.Minute)
		_ = os.Chtimes(p, mt, mt)
	}
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDB := filepath.Join(codexDir, "state_5.sqlite")
	setupPy := fmt.Sprintf(`import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute('CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, title TEXT, preview TEXT, name TEXT, updated_at INTEGER, source TEXT)')
for i in range(41):
    con.execute('INSERT INTO threads VALUES (?,?,?,?,?,?,?)', (
        '22222222-2222-4222-8222-%%012d' %% i,
        '/work/codex-proj-%%02d' %% i,
        'Codex中文标题-%%02d-' %% i + %s,
        'Codex预览-' + %s,
        '',
        %d - i * 60,
        'cli',
    ))
con.commit()
con.close()
`, jsonQuote(longZH), jsonQuote(longZH), now.Unix())
	if out, err := exec.Command("python3", "-c", setupPy, codexDB).CombinedOutput(); err != nil {
		t.Fatalf("create codex db: %v: %s", err, out)
	}

	raw := runPyList(t, home, agentSessionsListParams{
		Kinds:       []string{"claude", "codex"},
		Limit:       40,
		UseCache:    true,
		SoftSec:     5.0,
		MaxOutBytes: 340 << 10,
	}, nil)
	if len(raw) > agentHistoryListOutMax {
		t.Fatalf("total list output = %d bytes, exceeds 384 KiB SSH cap (%d)", len(raw), agentHistoryListOutMax)
	}
	var env rawListEnvelope
	if err := json.Unmarshal(bytes.TrimSpace(raw), &env); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if len(env.ClaudeNew)+len(env.SQLiteSessions) == 0 {
		t.Fatalf("expected non-empty sessions within budget")
	}
}

// Findings #5 & #12: 37-message OpenCode session > 32 MiB must:
//   - #5: be resumable via body search cursor so a keyword in message #37 is found across batches.
//   - #12: preview must return the true tail (messages around #37) and hit_context for #37, NOT messages #1-#2.
func TestRound2Findings05And12OpenCodeLargeSessionBodyAndPreview(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	home := t.TempDir()
	ocDir := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(ocDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ocDB := filepath.Join(ocDir, "opencode.db")
	workDir := filepath.Join(home, "repo-oc")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nowMS := time.Now().UnixMilli()
	// 37 messages, each ~1 MiB => > 32 MiB total. Keyword ONLY in message #37.
	setupPy := `import json, sqlite3, sys
con = sqlite3.connect(sys.argv[1])
work_dir = sys.argv[2]
now_ms = int(sys.argv[3])
con.execute('CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, directory TEXT, title TEXT, revert TEXT, time_created INTEGER, time_updated INTEGER)')
con.execute('CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, type TEXT, seq INTEGER, time_created INTEGER, time_updated INTEGER, data TEXT)')
con.execute('INSERT INTO session_v2 VALUES (?,?,?,?,?,?,?)', ('ses_big370001', None, work_dir, 'Large OpenCode Session', None, now_ms - 50000, now_ms))
pad = 'x' * (1024 * 1024)
for i in range(1, 38):
    role = 'user' if i % 2 == 1 else 'assistant'
    if i == 1:
        text = 'Opening prompt of large session ' + pad
    elif i == 36:
        text = 'Context before final turn #36 ' + pad
    elif i == 37:
        text = 'Final turn #37 contains UNIQUE_OPENCODE_NEEDLE_37 at the end'
    else:
        text = 'Middle message #%d ' % i + pad
    payload = {'text': text} if role == 'user' else {'content': [{'type': 'text', 'text': text}]}
    ts = now_ms - (40 - i) * 1000
    con.execute('INSERT INTO session_message VALUES (?,?,?,?,?,?,?)', (
        'msg_%03d' % i, 'ses_big370001', role, i, ts, ts, json.dumps(payload),
    ))
con.commit()
con.close()
`
	if out, err := exec.Command("python3", "-c", setupPy, ocDB, workDir, fmt.Sprintf("%d", nowMS)).CombinedOutput(); err != nil {
		t.Fatalf("create large opencode db: %v: %s", err, out)
	}

	// #5: Body search with default 32 MiB budget must pause with More=true and find #37 on next batch.
	var foundHit *agentBodySearchHit
	var cur *agentBodySearchCursor
	batches := 0
	for batches < 5 {
		batches++
		resp := runPyBody(t, home, agentSessionsBodyParams{
			Query:    "UNIQUE_OPENCODE_NEEDLE_37",
			Kinds:    []string{"opencode"},
			Cursor:   cur,
			SoftSec:  6.0,
			MaxBytes: 32 << 20,
			MaxHits:  40,
		})
		for i := range resp.Hits {
			if resp.Hits[i].ID == "ses_big370001" {
				h := resp.Hits[i]
				foundHit = &h
			}
		}
		if foundHit != nil || !resp.More || resp.Next == "" {
			break
		}
		c, ok := decodeAgentBodyCursor(resp.Next)
		if !ok {
			t.Fatalf("batch %d returned invalid cursor: %q", batches, resp.Next)
		}
		cur = &c
	}
	if foundHit == nil {
		t.Fatalf("Finding #5 failed: UNIQUE_OPENCODE_NEEDLE_37 in message #37 was skipped across %d batches", batches)
	}

	// #12: Preview must return the true tail containing message #37 and hit_context for #37.
	pv := runPyPreview(t, home, agentSessionsPreviewParams{
		Kind:   "opencode",
		ID:     "ses_big370001",
		Dir:    workDir,
		HitLoc: foundHit.HitLoc,
	})
	if !pv.Found {
		t.Fatalf("preview not found")
	}
	if pv.First == nil || !strings.Contains(pv.First.Text, "Opening prompt") {
		t.Fatalf("preview first = %+v, want Opening prompt", pv.First)
	}
	tailHas37 := false
	for _, m := range pv.Tail {
		if strings.Contains(m.Text, "UNIQUE_OPENCODE_NEEDLE_37") {
			tailHas37 = true
		}
	}
	if !tailHas37 {
		t.Fatalf("Finding #12 failed: preview tail did not contain true end message #37: %+v", pv.Tail)
	}
	hitHas37 := false
	for _, m := range pv.HitContext {
		if m.IsHit && strings.Contains(m.Text, "UNIQUE_OPENCODE_NEEDLE_37") {
			hitHas37 = true
		}
	}
	if !hitHas37 {
		t.Fatalf("Finding #12 failed: preview hit_context missing message #37: %+v", pv.HitContext)
	}
}

// Finding #6: Remaining budget ~11 KB before a Codex file whose first line is ~90 KB
// must NOT skip the file when body_off == 0; subsequent batch must find the keyword.
func TestRound2Finding06JSONLBoundary11KBRemainingAnd90KBFirstLine(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	home := t.TempDir()
	dayDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "15")
	if err := os.MkdirAll(dayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)

	// Newer file consumes ~53 KB of a 64 KB batch budget => ~11 KB remaining.
	f1 := filepath.Join(dayDir, "rollout-2026-12-15T10-00-00-aaaaaaaa-aaaa-4aaa-8aaa-000000000001.jsonl")
	b1 := fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":\"aaaaaaaa-aaaa-4aaa-8aaa-000000000001\",\"cwd\":\"/work/repo\"}}\n"+
		"{\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%s}]}}\n",
		jsonQuote(strings.Repeat("filler ", 7600)))
	if err := os.WriteFile(f1, []byte(b1), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(f1, now, now)

	// Older file has a 90 KB first line followed by the target keyword on line 2.
	f2 := filepath.Join(dayDir, "rollout-2026-12-15T09-00-00-bbbbbbbb-bbbb-4bbb-8bbb-000000000002.jsonl")
	b2 := fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":\"bbbbbbbb-bbbb-4bbb-8bbb-000000000002\",\"cwd\":\"/work/repo\",\"instructions\":%s}}\n"+
		"{\"type\":\"event_msg\",\"payload\":{\"type\":\"user_message\",\"message\":\"Found CODEX_90KB_BOUNDARY_NEEDLE after huge header\"}}\n",
		jsonQuote(strings.Repeat("H", 90*1024)))
	if err := os.WriteFile(f2, []byte(b2), 0o644); err != nil {
		t.Fatal(err)
	}
	t2 := now.Add(-time.Hour)
	_ = os.Chtimes(f2, t2, t2)

	// Register both Codex sessions in state_5.sqlite (as real Codex CLI does).
	codexDB := filepath.Join(home, ".codex", "state_5.sqlite")
	setupCx := fmt.Sprintf(`import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute('CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, title TEXT, updated_at INTEGER, source TEXT, rollout_path TEXT)')
con.execute('INSERT INTO threads VALUES (?,?,?,?,?,?)', ('aaaaaaaa-aaaa-4aaa-8aaa-000000000001', '/work/repo', 'Newer filler', %d, 'cli', sys.argv[2]))
con.execute('INSERT INTO threads VALUES (?,?,?,?,?,?)', ('bbbbbbbb-bbbb-4bbb-8bbb-000000000002', '/work/repo', '90KB header file', %d, 'cli', sys.argv[3]))
con.commit()
con.close()
`, now.Unix(), t2.Unix())
	if out, err := exec.Command("python3", "-c", setupCx, codexDB, f1, f2).CombinedOutput(); err != nil {
		t.Fatalf("create codex db: %v: %s", err, out)
	}

	var found bool
	var cur *agentBodySearchCursor
	for batch := 0; batch < 6; batch++ {
		resp := runPyBody(t, home, agentSessionsBodyParams{
			Query:    "CODEX_90KB_BOUNDARY_NEEDLE",
			Kinds:    []string{"codex"},
			Cursor:   cur,
			SoftSec:  6.0,
			MaxBytes: 64 * 1024,
			MaxHits:  40,
		})
		for _, h := range resp.Hits {
			if h.ID == "bbbbbbbb-bbbb-4bbb-8bbb-000000000002" {
				found = true
			}
		}
		if found || !resp.More || resp.Next == "" {
			break
		}
		c, ok := decodeAgentBodyCursor(resp.Next)
		if !ok {
			t.Fatalf("invalid cursor on batch %d", batch)
		}
		cur = &c
	}
	if !found {
		t.Fatal("Finding #6 failed: CODEX_90KB_BOUNDARY_NEEDLE was skipped across 11KB/90KB batch boundary")
	}
}

// Finding #11: Active large file appended between batches (mtime becomes newer) must resume
// from its saved offset rather than being skipped by timestamp comparison.
func TestRound2Finding11ActiveFileAppendedBetweenBodyBatches(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	home := t.TempDir()
	projDir := filepath.Join(home, ".claude", "projects", "-work-active")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sid := "cccccccc-cccc-4ccc-8ccc-000000000001"
	p := filepath.Join(projDir, sid+".jsonl")
	var buf bytes.Buffer
	buf.WriteString(`{"type":"user","entrypoint":"cli","cwd":"/work/active","message":{"content":"start"}}` + "\n")
	pad := strings.Repeat("middle content ", 90)
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&buf, "{\"type\":\"assistant\",\"entrypoint\":\"cli\",\"cwd\":\"/work/active\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":%s}]}}\n", jsonQuote(pad))
	}
	buf.WriteString(`{"type":"user","entrypoint":"cli","cwd":"/work/active","message":{"content":"target ACTIVE_APPEND_NEEDLE near end"}}` + "\n")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().UTC().Add(-10 * time.Second).Truncate(time.Second)
	_ = os.Chtimes(p, t0, t0)

	// Batch 1 pauses mid-file.
	r1 := runPyBody(t, home, agentSessionsBodyParams{
		Query:    "ACTIVE_APPEND_NEEDLE",
		Kinds:    []string{"claude"},
		SoftSec:  6.0,
		MaxBytes: 256 * 1024,
		MaxHits:  40,
	})
	if !r1.More || r1.Next == "" {
		t.Fatalf("expected batch 1 to pause mid-file, got more=%v next=%q hits=%d", r1.More, r1.Next, len(r1.Hits))
	}
	cur, ok := decodeAgentBodyCursor(r1.Next)
	if !ok {
		t.Fatalf("bad cursor: %q", r1.Next)
	}

	// Simulate running agent appending a new line and bumping mtime forward.
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"assistant","entrypoint":"cli","cwd":"/work/active","message":{"content":[{"type":"text","text":"freshly appended message"}]}}` + "\n")
	_ = f.Close()
	t1 := t0.Add(5 * time.Second)
	_ = os.Chtimes(p, t1, t1)

	// Batch 2 must still resume and find ACTIVE_APPEND_NEEDLE.
	r2 := runPyBody(t, home, agentSessionsBodyParams{
		Query:    "ACTIVE_APPEND_NEEDLE",
		Kinds:    []string{"claude"},
		Cursor:   &cur,
		SoftSec:  6.0,
		MaxBytes: 2 * 1024 * 1024,
		MaxHits:  40,
	})
	if len(r2.Hits) != 1 || r2.Hits[0].ID != sid {
		t.Fatalf("Finding #11 failed: after appending to active file, batch 2 hits=%+v more=%v", r2.Hits, r2.More)
	}
}

// Finding #13: Claude 40 KB first user message (exceeding initial 32 KiB read) must still
// appear in list & body search; >4 MiB line in body search must set SkippedLong=true.
func TestRound2Finding13LongFirstMessageAndOversizedLine(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	home := t.TempDir()
	projDir := filepath.Join(home, ".claude", "projects", "-work-long")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sid := "dddddddd-dddd-4ddd-8ddd-000000000001"
	p := filepath.Join(projDir, sid+".jsonl")
	longPrompt := "LONG_FIRST_PROMPT_MARKER " + strings.Repeat("A", 42*1024)
	line1 := fmt.Sprintf("{\"type\":\"user\",\"entrypoint\":\"cli\",\"cwd\":\"/work/long\",\"message\":{\"content\":%s}}\n", jsonQuote(longPrompt))
	line2 := `{"type":"assistant","entrypoint":"cli","cwd":"/work/long","message":{"content":[{"type":"text","text":"Reply with LONG_BODY_NEEDLE_OK"}]}}` + "\n"
	if err := os.WriteFile(p, []byte(line1+line2), 0o644); err != nil {
		t.Fatal(err)
	}

	raw := runPyList(t, home, agentSessionsListParams{Kinds: []string{"claude"}, Limit: 40}, nil)
	var listResp agentSessionsListResponse
	if err := json.Unmarshal(bytes.TrimSpace(raw), &listResp); err != nil {
		t.Fatalf("parse list: %v", err)
	}
	if len(listResp.Sessions) != 1 || listResp.Sessions[0].ID != sid {
		t.Fatalf("Finding #13 failed: 40 KB first message disappeared from list: %+v", listResp.Sessions)
	}

	bodyResp := runPyBody(t, home, agentSessionsBodyParams{
		Query:    "LONG_BODY_NEEDLE_OK",
		Kinds:    []string{"claude"},
		SoftSec:  6.0,
		MaxBytes: 32 << 20,
		MaxHits:  40,
	})
	if len(bodyResp.Hits) != 1 || bodyResp.Hits[0].ID != sid {
		t.Fatalf("Finding #13 failed: 40 KB first message disappeared from body search: %+v", bodyResp)
	}

	// Test oversized (>4 MiB) single line sets SkippedLong without dropping subsequent lines.
	sidBig := "dddddddd-dddd-4ddd-8ddd-000000000002"
	pBig := filepath.Join(projDir, sidBig+".jsonl")
	hugeLine := fmt.Sprintf("{\"type\":\"assistant\",\"entrypoint\":\"cli\",\"cwd\":\"/work/long\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":%s}]}}\n",
		jsonQuote("UNSEARCHED_HUGE_LINE "+strings.Repeat("Z", 4*1024*1024+16*1024)))
	headLine := `{"type":"user","entrypoint":"cli","cwd":"/work/long","message":{"content":"short head"}}` + "\n"
	tailLine := `{"type":"assistant","entrypoint":"cli","cwd":"/work/long","message":{"content":[{"type":"text","text":"AFTER_HUGE_LINE_OK"}]}}` + "\n"
	if err := os.WriteFile(pBig, []byte(headLine+hugeLine+tailLine), 0o644); err != nil {
		t.Fatal(err)
	}
	respBig := runPyBody(t, home, agentSessionsBodyParams{
		Query:    "AFTER_HUGE_LINE_OK",
		Kinds:    []string{"claude"},
		SoftSec:  6.0,
		MaxBytes: 32 << 20,
		MaxHits:  40,
	})
	if !respBig.SkippedLong {
		t.Fatalf("Finding #13 failed: >4 MiB line was silently dropped without SkippedLong=true: %+v", respBig)
	}
	if len(respBig.Hits) != 1 || respBig.Hits[0].ID != sidBig {
		t.Fatalf("Finding #13 failed: line after >4 MiB line not found: %+v", respBig.Hits)
	}
}

// Finding #14: Auto classification must be identical between list and body search, and
// a conversation started with sdk-cli then continued by a human must be classified as human (auto=false).
func TestRound2Finding14AutoClassificationConsistentBetweenListAndBody(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	home := t.TempDir()
	projDir := filepath.Join(home, ".claude", "projects", "-work-mixed")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sid := "eeeeeeee-eeee-4eee-8eee-000000000001"
	p := filepath.Join(projDir, sid+".jsonl")
	// Starts with 40 KB of sdk-cli, human continues ~41 KB before EOF (so neither head 32 KB nor body's old tail 32 KB saw it).
	var buf bytes.Buffer
	buf.WriteString(`{"type":"user","entrypoint":"sdk-cli","cwd":"/work/mixed","message":{"content":"initial automated prompt"}}` + "\n")
	buf.WriteString(fmt.Sprintf("{\"type\":\"assistant\",\"entrypoint\":\"sdk-cli\",\"cwd\":\"/work/mixed\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":%s}]}}\n", jsonQuote(strings.Repeat("P", 40*1024))))
	buf.WriteString(`{"type":"user","entrypoint":"cli","cwd":"/work/mixed","message":{"content":"human took over with MIXED_HUMAN_NEEDLE"}}` + "\n")
	buf.WriteString(fmt.Sprintf("{\"type\":\"assistant\",\"entrypoint\":\"sdk-cli\",\"cwd\":\"/work/mixed\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":%s}]}}\n", jsonQuote(strings.Repeat("B", 41*1024))))
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	raw := runPyList(t, home, agentSessionsListParams{Kinds: []string{"claude"}, Limit: 40}, nil)
	var listResp agentSessionsListResponse
	if err := json.Unmarshal(bytes.TrimSpace(raw), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Sessions) != 1 || listResp.Sessions[0].Auto {
		t.Fatalf("Finding #14 failed: human-continued session hidden/auto in list: %+v", listResp)
	}

	bodyResp := runPyBody(t, home, agentSessionsBodyParams{
		Query:    "MIXED_HUMAN_NEEDLE",
		Kinds:    []string{"claude"},
		SoftSec:  6.0,
		MaxBytes: 32 << 20,
		MaxHits:  40,
	})
	if len(bodyResp.Hits) != 1 || bodyResp.Hits[0].ID != sid {
		t.Fatalf("Finding #14 failed: human-continued session missed in body search: %+v", bodyResp)
	}
}

// Finding #15: 1,500 automated script records must have metadata reads accounted in bytes_read
// and stop cleanly at the 32 MiB budget (More=true, bytes_read > 0 and <= budget + slack).
func TestRound2Finding15AutoMetadataReadsCountedInBudget1500Files(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	home := t.TempDir()
	projDir := filepath.Join(home, ".claude", "projects", "-work-auto1500")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := `{"type":"user","entrypoint":"sdk-cli","cwd":"/work/auto","message":{"content":"auto run"}}` + "\n" +
		fmt.Sprintf("{\"type\":\"assistant\",\"entrypoint\":\"sdk-cli\",\"cwd\":\"/work/auto\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":%s}]}}\n", jsonQuote(strings.Repeat("A", 70*1024)))
	sample := []byte(payload)
	now := time.Now().UTC().Truncate(time.Second)
	for i := 0; i < 1500; i++ {
		sid := fmt.Sprintf("ffffffff-ffff-4fff-8fff-%012d", i)
		p := filepath.Join(projDir, sid+".jsonl")
		if err := os.WriteFile(p, sample, 0o644); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-time.Duration(i) * time.Second)
		_ = os.Chtimes(p, mt, mt)
	}

	const budget = 32 << 20
	resp := runPyBody(t, home, agentSessionsBodyParams{
		Query:    "NEVER_MATCH_ANYTHING_1500",
		Kinds:    []string{"claude"},
		SoftSec:  6.0,
		MaxBytes: budget,
		MaxHits:  40,
	})
	if resp.BytesRead == 0 {
		t.Fatalf("Finding #15 failed: bytes_read=0 despite reading metadata of 1,500 auto files")
	}
	if !resp.More || resp.Next == "" {
		t.Fatalf("Finding #15 failed: 1,500 70KB auto files (~100 MiB) should pause at 32 MiB budget with More=true, got more=%v bytes_read=%d", resp.More, resp.BytesRead)
	}
	if resp.BytesRead > budget+2*1024*1024 {
		t.Fatalf("Finding #15 failed: bytes_read=%d blew past 32 MiB budget", resp.BytesRead)
	}
}

// Finding #16: Rolled-back Codex turns (thread_rolled_back), reverted OpenCode messages (revert),
// and rewound Claude branches (parentUuid + retractedMessageUuids) must be excluded from both
// body search and preview, cross-checked against internal/convo parsers on the exact same fixtures.
func TestRound2Finding16RollbackAndRevertCrossFixtureWithConvo(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	home := t.TempDir()
	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// --- 1. Codex thread_rolled_back ---
	codexDay := filepath.Join(home, ".codex", "sessions", "2026", "12", "15")
	if err := os.MkdirAll(codexDay, 0o755); err != nil {
		t.Fatal(err)
	}
	codexID := "99999999-1111-4111-8111-000000000001"
	codexFixture := strings.Join([]string{
		fmt.Sprintf(`{"type":"session_meta","payload":{"id":"%s","cwd":%s}}`, codexID, jsonQuote(workDir)),
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"Keep turn one CODEX_KEPT_TOKEN"}]}}}`,
		`{"type":"response_item","payload":{"type":"message","id":"a1","role":"assistant","content":[{"type":"output_text","text":"Answer one kept"}]}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u2","content":[{"type":"text","text":"Reverted turn two CODEX_ROLLED_BACK_SECRET"}]}}}`,
		`{"type":"response_item","payload":{"type":"message","id":"a2","role":"assistant","content":[{"type":"output_text","text":"Answer two CODEX_ROLLED_BACK_ANSWER"}]}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
		`{"type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":1}}`,
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u3","content":[{"type":"text","text":"Replacement turn three CODEX_NEW_TURN"}]}}}`,
		`{"type":"response_item","payload":{"type":"message","id":"a3","role":"assistant","content":[{"type":"output_text","text":"Answer three active"}]}}`,
		`{"type":"event_msg","payload":{"type":"task_complete"}}`,
	}, "\n") + "\n"

	// Cross-check with internal/convo.Codex on the exact same fixture.
	cx := convo.NewCodex()
	cx.Feed([]byte(codexFixture))
	convoVisible := make(map[string]bool)
	for _, e := range cx.Since(0) {
		if !e.Gone {
			for _, p := range e.Parts {
				convoVisible[p.Text] = true
			}
		}
	}
	if convoVisible["Reverted turn two CODEX_ROLLED_BACK_SECRET"] {
		t.Fatal("sanity: convo.Codex should mark rolled-back turn Gone")
	}

	codexPath := filepath.Join(codexDay, "rollout-2026-12-15T10-00-00-"+codexID+".jsonl")
	if err := os.WriteFile(codexPath, []byte(codexFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	codexDB := filepath.Join(home, ".codex", "state_5.sqlite")
	setupCx16 := fmt.Sprintf(`import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute('CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, title TEXT, updated_at INTEGER, source TEXT, rollout_path TEXT)')
con.execute('INSERT INTO threads VALUES (?,?,?,?,?,?)', (%s, sys.argv[2], 'Codex rollback test', %d, 'cli', sys.argv[3]))
con.commit()
con.close()
`, jsonQuote(codexID), time.Now().Unix())
	if out, err := exec.Command("python3", "-c", setupCx16, codexDB, workDir, codexPath).CombinedOutput(); err != nil {
		t.Fatalf("create codex rollback db: %v: %s", err, out)
	}

	// Body search must NOT find rolled-back token, and MUST find active token.
	rRolled := runPyBody(t, home, agentSessionsBodyParams{Query: "CODEX_ROLLED_BACK_SECRET", Kinds: []string{"codex"}, SoftSec: 6, MaxBytes: 32 << 20, MaxHits: 40})
	if len(rRolled.Hits) != 0 {
		t.Fatalf("Finding #16 failed: rolled-back Codex message returned in body search: %+v", rRolled.Hits)
	}
	rActive := runPyBody(t, home, agentSessionsBodyParams{Query: "CODEX_NEW_TURN", Kinds: []string{"codex"}, SoftSec: 6, MaxBytes: 32 << 20, MaxHits: 40})
	if len(rActive.Hits) != 1 {
		t.Fatalf("expected active Codex turn to match, got %+v", rActive.Hits)
	}
	pvCodex := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "codex", ID: codexID, Dir: workDir})
	for _, m := range pvCodex.Tail {
		if strings.Contains(m.Text, "CODEX_ROLLED_BACK") {
			t.Fatalf("Finding #16 failed: rolled-back Codex message appeared in preview tail: %+v", pvCodex.Tail)
		}
	}

	// --- 2. OpenCode revert ---
	ocDir := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(ocDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ocDB := filepath.Join(ocDir, "opencode.db")
	nowMS := time.Now().UnixMilli()
	ocPy := `import json, sqlite3, sys
con = sqlite3.connect(sys.argv[1])
work_dir = sys.argv[2]
now_ms = int(sys.argv[3])
con.execute('CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, directory TEXT, title TEXT, revert TEXT, time_created INTEGER, time_updated INTEGER)')
con.execute('CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, type TEXT, seq INTEGER, time_created INTEGER, time_updated INTEGER, data TEXT)')
con.execute('INSERT INTO session_v2 VALUES (?,?,?,?,?,?,?)', (
    'ses_ocrev0001', None, work_dir, 'Reverted OpenCode',
    json.dumps({'messageID': 'msg_02'}), now_ms - 5000, now_ms,
))
rows = [
    ('msg_01', 'ses_ocrev0001', 'user', 1, now_ms - 4000, now_ms - 4000, json.dumps({'text': 'Kept OC_KEPT_TOKEN'})),
    ('msg_02', 'ses_ocrev0001', 'user', 2, now_ms - 3000, now_ms - 3000, json.dumps({'text': 'Undone OC_REVERTED_SECRET'})),
    ('msg_03', 'ses_ocrev0001', 'assistant', 3, now_ms - 2000, now_ms - 2000, json.dumps({'content': [{'type': 'text', 'text': 'Undone OC_REVERTED_REPLY'}]})),
]
con.executemany('INSERT INTO session_message VALUES (?,?,?,?,?,?,?)', rows)
con.commit()
con.close()
`
	if out, err := exec.Command("python3", "-c", ocPy, ocDB, workDir, fmt.Sprintf("%d", nowMS)).CombinedOutput(); err != nil {
		t.Fatalf("create oc revert db: %v: %s", err, out)
	}
	// Cross-check with internal/convo.OpenCode on the same revert semantics.
	oc := convo.NewOpenCode()
	oc.Feed([]byte(strings.Join([]string{
		`{"k":"s","title":"Reverted OpenCode","rv":"msg_02","rvp":false,"rvo":2}`,
		`{"k":"m","id":"msg_01","c":1000,"u":1000,"d":{"role":"user","order":1}}`,
		`{"k":"p","id":"p1","m":"msg_01","c":1000,"u":1000,"d":{"type":"text","text":"Kept OC_KEPT_TOKEN"}}`,
		`{"k":"m","id":"msg_02","c":2000,"u":2000,"d":{"role":"user","order":2}}`,
		`{"k":"p","id":"p2","m":"msg_02","c":2000,"u":2000,"d":{"type":"text","text":"Undone OC_REVERTED_SECRET"}}`,
	}, "\n") + "\n"))
	for _, e := range oc.Since(0) {
		if e.ID == "msg_02" && !e.Gone {
			t.Fatal("sanity: convo.OpenCode should mark msg_02 Gone")
		}
	}

	ocBodyRev := runPyBody(t, home, agentSessionsBodyParams{Query: "OC_REVERTED_SECRET", Kinds: []string{"opencode"}, SoftSec: 6, MaxBytes: 32 << 20, MaxHits: 40})
	if len(ocBodyRev.Hits) != 0 {
		t.Fatalf("Finding #16 failed: reverted OpenCode message returned in body search: %+v", ocBodyRev.Hits)
	}
	ocPv := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "opencode", ID: "ses_ocrev0001", Dir: workDir})
	for _, m := range ocPv.Tail {
		if strings.Contains(m.Text, "OC_REVERTED") {
			t.Fatalf("Finding #16 failed: reverted OpenCode message appeared in preview: %+v", ocPv.Tail)
		}
	}

	// --- 3. Claude parentUuid rewind + retractedMessageUuids ---
	clDir := filepath.Join(home, ".claude", "projects", "-work")
	if err := os.MkdirAll(clDir, 0o755); err != nil {
		t.Fatal(err)
	}
	clID := "99999999-2222-4222-8222-000000000002"
	clFixture := strings.Join([]string{
		fmt.Sprintf(`{"type":"user","uuid":"u1","parentUuid":null,"entrypoint":"cli","cwd":%s,"message":{"content":"Kept claude u1"}}`, jsonQuote(workDir)),
		fmt.Sprintf(`{"type":"assistant","uuid":"a1","parentUuid":"u1","entrypoint":"cli","cwd":%s,"message":{"content":[{"type":"text","text":"Kept claude a1"}]}}`, jsonQuote(workDir)),
		fmt.Sprintf(`{"type":"user","uuid":"u2","parentUuid":"a1","entrypoint":"cli","cwd":%s,"message":{"content":"Rewound CLAUDE_REWOUND_SECRET"}}`, jsonQuote(workDir)),
		fmt.Sprintf(`{"type":"assistant","uuid":"a2","parentUuid":"u2","entrypoint":"cli","cwd":%s,"message":{"content":[{"type":"text","text":"Rewound claude answer"}]}}`, jsonQuote(workDir)),
		fmt.Sprintf(`{"type":"user","uuid":"u3","parentUuid":"a1","entrypoint":"cli","cwd":%s,"message":{"content":"New branch CLAUDE_KEPT_BRANCH"}}`, jsonQuote(workDir)),
		fmt.Sprintf(`{"type":"assistant","uuid":"a3_bad","parentUuid":"u3","entrypoint":"cli","cwd":%s,"message":{"content":[{"type":"text","text":"Retracted CLAUDE_RETRACTED_SECRET"}]}}`, jsonQuote(workDir)),
		`{"type":"system","subtype":"model_refusal_fallback","uuid":"s1","parentUuid":"a3_bad","retractedMessageUuids":["a3_bad"]}`,
		fmt.Sprintf(`{"type":"assistant","uuid":"a3_ok","parentUuid":"s1","entrypoint":"cli","cwd":%s,"message":{"content":[{"type":"text","text":"Final claude answer kept"}]}}`, jsonQuote(workDir)),
	}, "\n") + "\n"
	clConvo := convo.NewClaude()
	clConvo.Feed([]byte(clFixture))
	for _, e := range clConvo.Since(0) {
		if (e.ID == "u2" || e.ID == "a3_bad") && !e.Gone {
			t.Fatalf("sanity: convo.Claude should mark %s Gone", e.ID)
		}
	}
	if err := os.WriteFile(filepath.Join(clDir, clID+".jsonl"), []byte(clFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	clBodyRew := runPyBody(t, home, agentSessionsBodyParams{Query: "CLAUDE_REWOUND_SECRET", Kinds: []string{"claude"}, SoftSec: 6, MaxBytes: 32 << 20, MaxHits: 40})
	if len(clBodyRew.Hits) != 0 {
		t.Fatalf("Finding #16 failed: rewound Claude message returned in body search: %+v", clBodyRew.Hits)
	}
	clBodyRet := runPyBody(t, home, agentSessionsBodyParams{Query: "CLAUDE_RETRACTED_SECRET", Kinds: []string{"claude"}, SoftSec: 6, MaxBytes: 32 << 20, MaxHits: 40})
	if len(clBodyRet.Hits) != 0 {
		t.Fatalf("Finding #16 failed: retracted Claude message returned in body search: %+v", clBodyRet.Hits)
	}
	clPv := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "claude", ID: clID, Dir: workDir})
	for _, m := range clPv.Tail {
		if strings.Contains(m.Text, "CLAUDE_REWOUND_SECRET") || strings.Contains(m.Text, "CLAUDE_RETRACTED_SECRET") {
			t.Fatalf("Finding #16 failed: rewound/retracted Claude message in preview: %+v", clPv.Tail)
		}
	}
}

// Finding #17 & #23:
//   - #17: When Codex SQLite fails (db_error/locked) on page 1, page 2 cursor must hold Codex
//     unadvanced so once Codex unlocks on page 2, newer Codex sessions are still returned!
//   - #23: Paginating 81 Claude sessions (40 per page) must NOT double-count Checked (40 -> 80 -> 81, NOT 81 -> 122).
func TestRound2Findings17And23PerSourceCursorAndCheckedCount(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	home := t.TempDir()
	projDir := filepath.Join(home, ".claude", "projects", "-work-count")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for i := 0; i < 81; i++ {
		sid := fmt.Sprintf("33333333-3333-4333-8333-%012d", i)
		p := filepath.Join(projDir, sid+".jsonl")
		line := fmt.Sprintf("{\"type\":\"user\",\"entrypoint\":\"cli\",\"cwd\":\"/work/count\",\"message\":{\"content\":\"msg-%03d\"}}\n", i)
		if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-time.Duration(i+1) * time.Minute)
		_ = os.Chtimes(p, mt, mt)
	}
	// Create a corrupt/unreadable Codex DB first (simulating lock/db_error on page 1).
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDB := filepath.Join(codexDir, "state_5.sqlite")
	if err := os.WriteFile(codexDB, []byte("not a sqlite database"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := &Server{}
	// Page 1: Codex fails with db_error, 40 Claude sessions returned.
	p1Params := agentSessionsListParams{Kinds: []string{"claude", "codex"}, Limit: 40, UseCache: true, SoftSec: 5, MaxOutBytes: 340 << 10}
	raw1 := runPyList(t, home, p1Params, nil)
	resp1, errCode, err := srv.mergeAgentSessionsListResponse(1, 1, nil, p1Params, raw1, now)
	if err != nil || errCode != "" {
		t.Fatalf("page 1 merge failed: err=%v code=%s", err, errCode)
	}
	if len(resp1.Sessions) != 40 {
		t.Fatalf("page 1 len = %d, want 40", len(resp1.Sessions))
	}
	// #23: Checked on page 1 must be 40 (NOT 81!).
	if resp1.Checked != 40 {
		t.Fatalf("Finding #23 failed: page 1 checked = %d, want 40 (must not count unconsumed cached rows)", resp1.Checked)
	}
	if len(resp1.Warnings) == 0 || resp1.Warnings[0].Kind != "codex" {
		t.Fatalf("expected codex warning on page 1, got %+v", resp1.Warnings)
	}

	// Now unlock / restore valid Codex DB with a session NEWER than page 1's cutoff!
	_ = os.Remove(codexDB)
	codexNewID := "44444444-4444-4444-8444-000000000001"
	setupCodex := fmt.Sprintf(`import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute('CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, title TEXT, updated_at INTEGER, source TEXT)')
con.execute('INSERT INTO threads VALUES (?,?,?,?,?)', (%s, '/work/count', 'Recovered newer Codex', %d, 'cli'))
con.commit()
con.close()
`, jsonQuote(codexNewID), now.Unix())
	if out, err := exec.Command("python3", "-c", setupCodex, codexDB).CombinedOutput(); err != nil {
		t.Fatalf("create unlocked codex db: %v: %s", err, out)
	}

	cur1, ok := decodeAgentHistoryCursor(resp1.Next)
	if !ok {
		t.Fatalf("invalid page 1 cursor: %q", resp1.Next)
	}
	cached := srv.agentHistCache.snapshot(1, 1, now)
	var manifest bytes.Buffer
	for i, c := range cached {
		fmt.Fprintf(&manifest, "%d\t%d\t%d\t%s\n", i, c.Size, c.MTimeNS, c.Path)
	}
	p2Params := agentSessionsListParams{Kinds: []string{"claude", "codex"}, Limit: 40, Cursor: &cur1, UseCache: true, SoftSec: 5, MaxOutBytes: 340 << 10}
	raw2 := runPyList(t, home, p2Params, manifest.Bytes())
	resp2, errCode, err := srv.mergeAgentSessionsListResponse(1, 1, cached, p2Params, raw2, now)
	if err != nil || errCode != "" {
		t.Fatalf("page 2 merge failed: err=%v code=%s", err, errCode)
	}
	gotCodex := false
	for _, s := range resp2.Sessions {
		if s.Kind == "codex" && s.ID == codexNewID {
			gotCodex = true
		}
	}
	if !gotCodex {
		t.Fatalf("Finding #17 failed: unlocked newer Codex session %s was permanently skipped after page 1 lock", codexNewID)
	}
	// #23: Page 2 checked must be 80 (40 + 40), not 122!
	if resp2.Checked > 82 {
		t.Fatalf("Finding #23 failed: page 2 checked = %d (double-counted)", resp2.Checked)
	}
}

// Finding #19: forkFindCommand("codex", id) must search BOTH $CODEX_HOME and $HOME/.codex
// (matching codex_homes() in agents_sessions_py.go).
func TestRound2Finding19ForkFindCodexChecksBothEnvAndDefaultHome(t *testing.T) {
	home := t.TempDir()
	customHome := filepath.Join(home, "custom-codex")
	defaultDay := filepath.Join(home, ".codex", "sessions", "2026", "12", "15")
	if err := os.MkdirAll(customHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(defaultDay, 0o755); err != nil {
		t.Fatal(err)
	}
	sid := "55555555-5555-4555-8555-000000000001"
	logPath := filepath.Join(defaultDay, "rollout-2026-12-15T10-00-00-"+sid+".jsonl")
	if err := os.WriteFile(logPath, []byte(`{"type":"session_meta","payload":{"id":"`+sid+`","cwd":"/work/repo"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", forkFindCommand("codex", sid))
	cmd.Env = []string{"HOME=" + home, "CODEX_HOME=" + customHome, "PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("forkFindCommand failed: %v: %s", err, out)
	}
	if !strings.Contains(string(out), sid) {
		t.Fatalf("Finding #19 failed: forkFindCommand did not find default ~/.codex session when CODEX_HOME is set; out=%q", string(out))
	}
}

// Finding #20: Claude sessions whose first JSON line containing cwd is 21 KiB (> 16 KiB sessionHead)
// must still have cwd extracted by forkSource's head reader.
func TestRound2Finding20ClaudeForkReadsCwdPast16KiB(t *testing.T) {
	cwd := "/work/proj-21k"
	// Place a 21 KiB first message BEFORE cwd field (or first line > 16 KiB)
	line := fmt.Sprintf("{\"type\":\"user\",\"message\":{\"content\":%s},\"cwd\":%s}\n",
		jsonQuote(strings.Repeat("x", 21*1024)), jsonQuote(cwd))
	if len(line) <= sessionHead {
		t.Fatalf("sanity: line len %d should exceed sessionHead %d", len(line), sessionHead)
	}
	// forkClaudeHeadBytes must be large enough to read and parse cwd from this line.
	if claudeForkHeadLimit() < len(line) {
		t.Fatalf("Finding #20 failed: claude fork head limit %d < 21 KiB line length %d", claudeForkHeadLimit(), len(line))
	}
	_, gotCwd := readSessionHead([]byte(line))
	if gotCwd != cwd {
		t.Fatalf("Finding #20 failed: readSessionHead got cwd=%q, want %q", gotCwd, cwd)
	}
}

// Finding #25: Python 3.6 compatibility:
// 1. All embedded scripts must avoid 3.7+ syntax/APIs (fromisoformat, :=, removeprefix, removesuffix).
// 2. Running parse_iso_ms with datetime.fromisoformat disabled must still parse Antigravity ISO timestamps.
func TestRound2Finding25Python36Compatibility(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	scripts := map[string]string{
		"common":  pyHistoryCommon,
		"list":    agentSessionsListScript,
		"body":    agentSessionsBodyScript,
		"preview": agentSessionsPreviewScript,
	}
	forbidden := []*regexp.Regexp{
		regexp.MustCompile(`\bfromisoformat\b`),
		regexp.MustCompile(`\bremoveprefix\b`),
		regexp.MustCompile(`\bremovesuffix\b`),
		regexp.MustCompile(`:=`),
	}
	for name, src := range scripts {
		for _, rx := range forbidden {
			if rx.MatchString(src) {
				t.Errorf("Finding #25 failed: script %s uses Python 3.7+ construct %s", name, rx.String())
			}
		}
	}

	// Execute parse_iso_ms with fromisoformat completely blocked.
	testPy := pyHistoryCommon + `
class _DT36(datetime.datetime):
    @classmethod
    def fromisoformat(cls, *a, **kw):
        raise AttributeError("fromisoformat not in Python 3.6")

datetime.datetime = _DT36
samples = [
    ("2026-12-15T10:20:30Z", True),
    ("2026-12-15T10:20:30.123456Z", True),
    ("2026-12-15T18:20:30+08:00", True),
    ("2026-12-15 10:20:30", True),
]
for s, ok in samples:
    ms = parse_iso_ms(s)
    if ok and ms <= 0:
        raise AssertionError("parse_iso_ms failed under Python 3.6 shim for %r -> %r" % (s, ms))
print("py36_ok")
`
	out, err := exec.Command("python3", "-c", testPy).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "py36_ok") {
		t.Fatalf("Finding #25 failed: Python 3.6 shim failed: %v: %s", err, out)
	}
}

// Finding E19: make_snippet must keep the matched keyword near the start of the snippet
// (<= 16 leading runes before the first match) so narrow viewports never clip it off the right edge.
func TestRound2FindingE19SnippetCenteredNearKeyword(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	testPy := pyHistoryCommon + `
text = "这是一段非常长的前置背景描述文字用于模拟真实对话里关键词出现在句子靠后位置的情形然后才出现目标词 PRAGMA 以及后面的详细解释和补充内容"
snip = make_snippet(text, ["pragma"], 200)
idx = snip.lower().find("pragma")
if idx < 0:
    raise AssertionError("keyword missing from snippet: %r" % (snip,))
print(json.dumps({"snip": snip, "idx": idx}))
`
	out, err := exec.Command("python3", "-c", testPy).CombinedOutput()
	if err != nil {
		t.Fatalf("make_snippet test failed: %v: %s", err, out)
	}
	var res struct {
		Snip string `json:"snip"`
		Idx  int    `json:"idx"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	leadRunes := utf8.RuneCountInString(res.Snip[:res.Idx])
	if leadRunes > 16 {
		t.Fatalf("Finding E19 failed: %d leading runes before keyword (> 16), snippet=%q", leadRunes, res.Snip)
	}
}
