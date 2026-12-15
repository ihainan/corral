package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func previewContainsText(pv agentPreviewResponse, needle string) bool {
	if pv.First != nil && strings.Contains(pv.First.Text, needle) {
		return true
	}
	for _, m := range pv.Tail {
		if strings.Contains(m.Text, needle) {
			return true
		}
	}
	for _, m := range pv.HitContext {
		if strings.Contains(m.Text, needle) {
			return true
		}
	}
	return false
}

// Round 3 Section I (#16, Review New #2, #3, #6, #7):
//   - Summary list & body search do NO rollback/revert filtering (no full-file re-reads).
//   - Preview only hides explicitly ID-marked messages: Claude retractedMessageUuids
//     (without propagating to descendants or treating tool_result as rewind) and OpenCode revert.
func TestRound3NarrowRetractionNoFalseDropsOrFullReread(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}

	t.Run("claude_parallel_tool_calls_not_dropped_new2", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-par")
		_ = os.MkdirAll(proj, 0o755)
		clDir := filepath.Join(home, ".claude", "projects", "-proj-par")
		_ = os.MkdirAll(clDir, 0o755)
		sid := "10000000-1111-4111-8111-000000000002"
		p := filepath.Join(clDir, sid+".jsonl")
		// Structure from internal/convo/claude_tree_test.go: parallel tool_use A and B,
		// first tool_result hangs off A (earlier row), B + answer + next user turn follow.
		lines := []string{
			fmt.Sprintf(`{"type":"user","uuid":"u1","cwd":%s,"entrypoint":"cli","message":{"role":"user","content":"start parallel tools"}}`, jsonQuote(proj)),
			`{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{}}]}}`,
			`{"type":"assistant","uuid":"a2","parentUuid":"a1","message":{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Read","input":{}}]}}`,
			`{"type":"user","uuid":"tr1","parentUuid":"a1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok1"}]}}`,
			`{"type":"user","uuid":"tr2","parentUuid":"a2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"ok2"}]}}`,
			`{"type":"assistant","uuid":"a3","parentUuid":"tr2","message":{"role":"assistant","content":[{"type":"text","text":"PARALLEL_ANSWER_VISIBLE_99"}]}}`,
			`{"type":"user","uuid":"u2","parentUuid":"a3","message":{"role":"user","content":"NEXT_TURN_VISIBLE_99"}}`,
		}
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		bResp := runPyBody(t, home, agentSessionsBodyParams{Query: "PARALLEL_ANSWER_VISIBLE_99", Kinds: []string{"claude"}, MaxHits: 40, MaxBytes: 4 << 20, SoftSec: 10})
		if len(bResp.Hits) != 1 || bResp.Hits[0].ID != sid {
			t.Fatalf("New #2 failed: parallel tool call answer dropped in body search: %+v", bResp.Hits)
		}
		pv := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "claude", ID: sid, Dir: proj})
		if !previewContainsText(pv, "PARALLEL_ANSWER_VISIBLE_99") || !previewContainsText(pv, "NEXT_TURN_VISIBLE_99") {
			t.Fatalf("New #2 failed: parallel tool call answer or next turn missing in preview: %+v", pv)
		}
	})

	t.Run("claude_retracted_uuid_does_not_hide_replacement_new6", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-ret")
		_ = os.MkdirAll(proj, 0o755)
		clDir := filepath.Join(home, ".claude", "projects", "-proj-ret")
		_ = os.MkdirAll(clDir, 0o755)
		sid := "10000000-1111-4111-8111-000000000006"
		p := filepath.Join(clDir, sid+".jsonl")
		lines := []string{
			fmt.Sprintf(`{"type":"user","uuid":"u1","cwd":%s,"entrypoint":"cli","message":{"role":"user","content":"ask question"}}`, jsonQuote(proj)),
			`{"type":"assistant","uuid":"bad-a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":"RETRACTED_ONLY_TEXT"}]}}`,
			`{"type":"system","subtype":"model_refusal_fallback","uuid":"sys1","parentUuid":"bad-a1","retractedMessageUuids":["bad-a1"]}`,
			`{"type":"assistant","uuid":"good-a2","parentUuid":"sys1","message":{"role":"assistant","content":[{"type":"text","text":"REPLACEMENT_ANSWER_OK"}]}}`,
			`{"type":"user","uuid":"u2","parentUuid":"good-a2","message":{"role":"user","content":"FOLLOWUP_AFTER_REPLACEMENT"}}`,
		}
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		pv := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "claude", ID: sid, Dir: proj})
		if previewContainsText(pv, "RETRACTED_ONLY_TEXT") {
			t.Fatalf("New #6 failed: explicitly retracted UUID should stay hidden in preview: %+v", pv)
		}
		if !previewContainsText(pv, "REPLACEMENT_ANSWER_OK") || !previewContainsText(pv, "FOLLOWUP_AFTER_REPLACEMENT") {
			t.Fatalf("New #6 failed: replacement answer and follow-up were hidden via descendant propagation: %+v", pv)
		}
	})

	t.Run("codex_hit_at_start_does_not_reread_whole_file_new3", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-cx3")
		_ = os.MkdirAll(proj, 0o755)
		cxHome := filepath.Join(home, ".codex")
		dayDir := filepath.Join(cxHome, "sessions", "2026", "12", "15")
		_ = os.MkdirAll(dayDir, 0o755)
		sid := "10000000-1111-4111-8111-000000000003"
		rpath := filepath.Join(dayDir, "rollout-2026-12-15T10-00-00-"+sid+".jsonl")

		var buf bytes.Buffer
		buf.WriteString(fmt.Sprintf(`{"type":"session_meta","payload":{"id":%s,"cwd":%s}}`+"\n", jsonQuote(sid), jsonQuote(proj)))
		buf.WriteString(`{"type":"event_msg","payload":{"type":"user_message","message":"START_HIT_NEEDLE_NEW3"}}` + "\n")
		// Pad ~8 MiB so any full-file rollback re-scan immediately exceeds 2 MiB bytes_read.
		pad := fmt.Sprintf(`{"type":"response_item","payload":{"type":"tool_output","output":%s}}`+"\n", jsonQuote(strings.Repeat("X", 64*1024)))
		for i := 0; i < 128; i++ {
			buf.WriteString(pad)
		}
		buf.WriteString(`{"type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":1}}` + "\n")
		if err := os.WriteFile(rpath, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}

		db, err := sql.Open("sqlite", filepath.Join(cxHome, "state_5.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().Unix()
		_, err = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT);
INSERT INTO threads VALUES (?, ?, '', 'Big Codex', 'START_HIT_NEEDLE_NEW3', '', 'cli', 'user', 0, ?, ?, ?);`, sid, proj, now, now*1000, rpath)
		db.Close()
		if err != nil {
			t.Fatal(err)
		}

		bResp := runPyBody(t, home, agentSessionsBodyParams{Query: "START_HIT_NEEDLE_NEW3", Kinds: []string{"codex"}, MaxHits: 40, MaxBytes: 32 << 20, SoftSec: 10})
		if len(bResp.Hits) != 1 {
			t.Fatalf("New #3 failed: expected hit at file start, got %+v", bResp.Hits)
		}
		if bResp.BytesRead > 1<<20 {
			t.Fatalf("New #3 failed: body search re-read %d bytes (> 1 MiB) for a hit at offset 0", bResp.BytesRead)
		}
	})

	t.Run("codex_rollback_after_nontext_turn_keeps_turn1_new7", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-cx7")
		_ = os.MkdirAll(proj, 0o755)
		cxHome := filepath.Join(home, ".codex")
		dayDir := filepath.Join(cxHome, "sessions", "2026", "12", "15")
		_ = os.MkdirAll(dayDir, 0o755)
		sid := "10000000-1111-4111-8111-000000000007"
		rpath := filepath.Join(dayDir, "rollout-2026-12-15T10-00-00-"+sid+".jsonl")
		lines := []string{
			fmt.Sprintf(`{"type":"session_meta","payload":{"id":%s,"cwd":%s}}`, jsonQuote(sid), jsonQuote(proj)),
			`{"type":"event_msg","payload":{"type":"task_started"}}`,
			`{"type":"event_msg","payload":{"type":"user_message","message":"TURN1_VALID_TEXT"}}`,
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"TURN1_VALID_ANSWER"}]}}`,
			`{"type":"event_msg","payload":{"type":"task_started"}}`,
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AAA"}]}}`,
			`{"type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":1}}`,
		}
		if err := os.WriteFile(rpath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", filepath.Join(cxHome, "state_5.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().Unix()
		_, err = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT);
INSERT INTO threads VALUES (?, ?, '', 'Codex Img Turn', 'TURN1_VALID_TEXT', '', 'cli', 'user', 0, ?, ?, ?);`, sid, proj, now, now*1000, rpath)
		db.Close()
		if err != nil {
			t.Fatal(err)
		}

		bResp := runPyBody(t, home, agentSessionsBodyParams{Query: "TURN1_VALID_ANSWER", Kinds: []string{"codex"}, MaxHits: 40, MaxBytes: 4 << 20, SoftSec: 10})
		if len(bResp.Hits) != 1 {
			t.Fatalf("New #7 failed: turn 1 answer missing in body search: %+v", bResp.Hits)
		}
		pv := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "codex", ID: sid, Dir: proj})
		if !previewContainsText(pv, "TURN1_VALID_ANSWER") {
			t.Fatalf("New #7 failed: turn 1 answer missing in preview: %+v", pv)
		}
	})

	t.Run("opencode_preview_hides_explicitly_reverted_messages", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-ocrev")
		_ = os.MkdirAll(proj, 0o755)
		ocDir := filepath.Join(home, ".local", "share", "opencode")
		_ = os.MkdirAll(ocDir, 0o755)
		db, err := sql.Open("sqlite", filepath.Join(ocDir, "opencode.db"))
		if err != nil {
			t.Fatal(err)
		}
		nowMS := time.Now().UnixMilli()
		_, err = db.Exec(`
CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, directory TEXT, title TEXT, revert TEXT, time_updated INTEGER);
CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, type TEXT, seq INTEGER, time_created INTEGER, time_updated INTEGER, data TEXT);
INSERT INTO session_v2 VALUES ('ses_ocrev0001', NULL, ?, 'Reverted OC', '{"messageID":"msg_02"}', ?);
INSERT INTO session_message VALUES ('msg_01', 'ses_ocrev0001', 'user', 1, ?, ?, '{"text":"OC_KEPT_MSG"}');
INSERT INTO session_message VALUES ('msg_02', 'ses_ocrev0001', 'user', 2, ?, ?, '{"text":"OC_REVERTED_MSG"}');
INSERT INTO session_message VALUES ('msg_03', 'ses_ocrev0001', 'assistant', 3, ?, ?, '{"content":[{"type":"text","text":"OC_REVERTED_REPLY"}]}');
`, proj, nowMS, nowMS-3000, nowMS-3000, nowMS-2000, nowMS-2000, nowMS-1000, nowMS-1000)
		db.Close()
		if err != nil {
			t.Fatal(err)
		}
		pv := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "opencode", ID: "ses_ocrev0001", Dir: proj})
		if !previewContainsText(pv, "OC_KEPT_MSG") || previewContainsText(pv, "OC_REVERTED_MSG") || previewContainsText(pv, "OC_REVERTED_REPLY") {
			t.Fatalf("OpenCode preview revert mismatch: %+v", pv)
		}
	})
}

// Round 3 Section II (#17, #23, Review New #4, #5):
//   - Single strictly-decreasing (ms, kind, id) cursor; no per-source held cursor.
//   - Two Codex homes where one is corrupt/locked: valid home paginates cleanly across all pages.
//   - Random multi-source property test: paged results match full sorted results 1-to-1 with strict cursor progress.
func TestRound3PaginationPropertyAndMultiSourceIsolation(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}

	t.Run("two_codex_homes_one_failing_does_not_block_valid_home_new5", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-cx2")
		_ = os.MkdirAll(proj, 0o755)
		badHome := filepath.Join(home, "codex-bad")
		goodHome := filepath.Join(home, ".codex")
		_ = os.MkdirAll(badHome, 0o755)
		_ = os.MkdirAll(goodHome, 0o755)
		// Corrupt SQLite DB in CODEX_HOME (home 1) triggers db_error warning.
		if err := os.WriteFile(filepath.Join(badHome, "state_5.sqlite"), []byte("not a sqlite database"), 0o644); err != nil {
			t.Fatal(err)
		}
		// Valid SQLite DB in ~/.codex (home 2) has 55 records.
		db, err := sql.Open("sqlite", filepath.Join(goodHome, "state_5.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT);`)
		if err != nil {
			t.Fatal(err)
		}
		base := time.Now().Unix() - 1000
		for i := 1; i <= 55; i++ {
			sid := fmt.Sprintf("20000000-2222-4222-8222-%012d", i)
			ts := base + int64(i)
			_, err = db.Exec(`INSERT INTO threads VALUES (?, ?, '', ?, ?, '', 'cli', 'user', 0, ?, ?, '')`, sid, proj, fmt.Sprintf("Codex #%d", i), fmt.Sprintf("Prompt #%d", i), ts, ts*1000)
			if err != nil {
				t.Fatal(err)
			}
		}
		db.Close()

		seen := make(map[string]bool)
		var cur *agentHistoryCursor
		sawWarn := false
		for page := 0; page < 5; page++ {
			cmd := exec.Command("sh", "-c", agentSessionsListCommand(agentSessionsListParams{
				Kinds:       []string{"codex"},
				Limit:       40,
				Cursor:      cur,
				SoftSec:     10,
				MaxOutBytes: 340 << 10,
			}))
			cmd.Env = []string{"HOME=" + home, "CODEX_HOME=" + badHome, "PATH=" + os.Getenv("PATH")}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("page %d failed: %v\n%s", page, err, out)
			}
			var env struct {
				Sessions []rawAgentOldSession  `json:"sessions"`
				Next     string                `json:"next"`
				More     bool                  `json:"more"`
				Warnings []agentSessionWarning `json:"warnings"`
			}
			if err := json.Unmarshal(out, &env); err != nil {
				t.Fatalf("parse page %d: %v", page, err)
			}
			if len(env.Warnings) > 0 {
				sawWarn = true
			}
			for _, s := range env.Sessions {
				if seen[s.ID] {
					t.Fatalf("New #5 failed: duplicate session %s returned on page %d", s.ID, page)
				}
				seen[s.ID] = true
			}
			if !env.More {
				break
			}
			c, ok := decodeAgentHistoryCursor(env.Next)
			if !ok {
				t.Fatalf("bad cursor on page %d: %q", page, env.Next)
			}
			cur = &c
		}
		if !sawWarn {
			t.Fatal("expected warning for failing Codex home")
		}
		if len(seen) != 55 {
			t.Fatalf("New #5 failed: got %d/55 valid Codex sessions across pages", len(seen))
		}
	})

	t.Run("random_multisource_pagination_property", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-prop")
		_ = os.MkdirAll(proj, 0o755)
		clDir := filepath.Join(home, ".claude", "projects", "-proj-prop")
		cxDir := filepath.Join(home, ".codex")
		ocDir := filepath.Join(home, ".local", "share", "opencode")
		_ = os.MkdirAll(clDir, 0o755)
		_ = os.MkdirAll(cxDir, 0o755)
		_ = os.MkdirAll(ocDir, 0o755)

		rng := rand.New(rand.NewSource(42))
		baseSec := time.Now().Unix() - 50000
		type expectItem struct {
			ms   int64
			kind string
			id   string
		}
		var expected []expectItem

		// Generate 30 Claude + 30 Codex + 20 OpenCode with deliberate timestamp ties.
		cxDB, err := sql.Open("sqlite", filepath.Join(cxDir, "state_5.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = cxDB.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT);`)
		if err != nil {
			t.Fatal(err)
		}
		ocDB, err := sql.Open("sqlite", filepath.Join(ocDir, "opencode.db"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = ocDB.Exec(`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, directory TEXT, title TEXT, time_updated INTEGER);`)
		if err != nil {
			t.Fatal(err)
		}

		for i := 1; i <= 30; i++ {
			ts := baseSec + int64(rng.Intn(12))*10 // heavy timestamp ties
			sid := fmt.Sprintf("30000000-3333-4333-8333-%012d", i)
			p := filepath.Join(clDir, sid+".jsonl")
			_ = os.WriteFile(p, []byte(fmt.Sprintf(`{"type":"user","cwd":%s,"entrypoint":"cli","message":{"content":"cl %d"}}`+"\n", jsonQuote(proj), i)), 0o644)
			mt := time.Unix(ts, 0)
			_ = os.Chtimes(p, mt, mt)
			expected = append(expected, expectItem{ms: ts * 1000, kind: "claude", id: sid})
		}
		for i := 1; i <= 30; i++ {
			ts := baseSec + int64(rng.Intn(12))*10
			sid := fmt.Sprintf("40000000-4444-4444-8444-%012d", i)
			_, _ = cxDB.Exec(`INSERT INTO threads VALUES (?, ?, '', ?, ?, '', 'cli', 'user', 0, ?, ?, '')`, sid, proj, fmt.Sprintf("cx %d", i), fmt.Sprintf("cx %d", i), ts, ts*1000)
			expected = append(expected, expectItem{ms: ts * 1000, kind: "codex", id: sid})
		}
		for i := 1; i <= 20; i++ {
			ts := baseSec + int64(rng.Intn(12))*10
			sid := fmt.Sprintf("ses_prop0000%04d", i)
			_, _ = ocDB.Exec(`INSERT INTO session_v2 VALUES (?, NULL, ?, ?, ?)`, sid, proj, fmt.Sprintf("oc %d", i), ts*1000)
			expected = append(expected, expectItem{ms: ts * 1000, kind: "opencode", id: sid})
		}
		cxDB.Close()
		ocDB.Close()

		sort.Slice(expected, func(i, j int) bool {
			if expected[i].ms != expected[j].ms {
				return expected[i].ms > expected[j].ms
			}
			if expected[i].kind != expected[j].kind {
				return expected[i].kind < expected[j].kind
			}
			return expected[i].id < expected[j].id
		})

		srv := &Server{}
		now := time.Now()
		for _, pageSize := range []int{7, 13, 40} {
			var got []expectItem
			var cur *agentHistoryCursor
			for page := 0; page < 30; page++ {
				params := agentSessionsListParams{Limit: pageSize, Cursor: cur, UseCache: true, SoftSec: 10, MaxOutBytes: 340 << 10}
				cached := srv.agentHistCache.snapshot(1, 99, now)
				var manifest bytes.Buffer
				for idx, c := range cached {
					fmt.Fprintf(&manifest, "%d\t%d\t%d\t%s\n", idx, c.Size, c.MTimeNS, c.Path)
				}
				raw := runPyList(t, home, params, manifest.Bytes())
				resp, errCode, err := srv.mergeAgentSessionsListResponse(1, 99, cached, params, raw, now)
				if err != nil || errCode != "" {
					t.Fatalf("limit=%d page=%d err=%v code=%s", pageSize, page, err, errCode)
				}
				for _, s := range resp.Sessions {
					got = append(got, expectItem{ms: s.Modified, kind: s.Kind, id: s.ID})
				}
				if !resp.More {
					break
				}
				nextC, ok := decodeAgentHistoryCursor(resp.Next)
				if !ok {
					t.Fatalf("limit=%d page=%d invalid cursor %q", pageSize, page, resp.Next)
				}
				if cur != nil && !afterCursor(nextC.MS, nextC.Kind, nextC.ID, cur) {
					t.Fatalf("limit=%d page=%d cursor did not strictly advance: prev=%+v next=%+v", pageSize, page, cur, nextC)
				}
				cur = &nextC
			}
			if len(got) != len(expected) {
				t.Fatalf("limit=%d got %d items, want %d", pageSize, len(got), len(expected))
			}
			for i := range expected {
				if got[i] != expected[i] {
					t.Fatalf("limit=%d mismatch at index %d: got %+v, want %+v", pageSize, i, got[i], expected[i])
				}
			}
		}
	})
}

// Round 3 Section III (Review New #1, #8):
//   - Three consecutive large Codex files + 4th small file: terminates without infinite loop, finds all 4.
//   - Oversized >4 MiB line respects batch byte budget and resumes via skip mode.
//   - Random file-size property test: matches full scan, strictly bounded batches & per-batch bytes_read.
func TestRound3BodySearchHardBudgetAndProperty(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}

	t.Run("oversized_line_respects_hard_byte_budget_new8", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-long")
		_ = os.MkdirAll(proj, 0o755)
		clDir := filepath.Join(home, ".claude", "projects", "-proj-long")
		_ = os.MkdirAll(clDir, 0o755)
		sid := "50000000-5555-4555-8555-000000000008"
		p := filepath.Join(clDir, sid+".jsonl")

		var buf bytes.Buffer
		buf.WriteString(fmt.Sprintf(`{"type":"user","cwd":%s,"entrypoint":"cli","message":{"content":"start"}}`+"\n", jsonQuote(proj)))
		// 10 MiB single line without newline in the middle, followed by a hit line.
		buf.WriteString(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"`)
		buf.Write(bytes.Repeat([]byte("Z"), 10<<20))
		buf.WriteString(`"}]}}` + "\n")
		buf.WriteString(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"AFTER_10MB_LINE_NEEDLE"}]}}` + "\n")
		if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}

		const budget = 2 << 20
		const chunkSlack = 512 << 10
		var cur *agentBodySearchCursor
		found := false
		sawSkipped := false
		batches := 0
		for batches < 20 {
			batches++
			resp := runPyBody(t, home, agentSessionsBodyParams{
				Query:    "AFTER_10MB_LINE_NEEDLE",
				Kinds:    []string{"claude"},
				MaxHits:  40,
				MaxBytes: budget,
				SoftSec:  10,
				Cursor:   cur,
			})
			if resp.BytesRead > budget+chunkSlack {
				t.Fatalf("New #8 failed: batch %d read %d bytes (limit %d + %d)", batches, resp.BytesRead, budget, chunkSlack)
			}
			if resp.SkippedLong {
				sawSkipped = true
			}
			if len(resp.Hits) > 0 {
				found = true
			}
			if !resp.More {
				break
			}
			c, ok := decodeAgentBodyCursor(resp.Next)
			if !ok {
				t.Fatalf("batch %d bad cursor %q", batches, resp.Next)
			}
			cur = &c
		}
		if !found || !sawSkipped {
			t.Fatalf("New #8 failed: found=%v sawSkipped=%v after %d batches", found, sawSkipped, batches)
		}
	})

	t.Run("three_large_files_plus_fourth_no_loop_new1", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-loop")
		_ = os.MkdirAll(proj, 0o755)
		cxHome := filepath.Join(home, ".codex")
		dayDir := filepath.Join(cxHome, "sessions", "2026", "12", "15")
		_ = os.MkdirAll(dayDir, 0o755)
		db, err := sql.Open("sqlite", filepath.Join(cxHome, "state_5.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT);`)
		if err != nil {
			t.Fatal(err)
		}
		base := time.Now().Unix() - 100
		pad := fmt.Sprintf(`{"type":"response_item","payload":{"type":"tool_output","output":%s}}`+"\n", jsonQuote(strings.Repeat("Q", 128*1024)))
		for i := 1; i <= 4; i++ {
			sid := fmt.Sprintf("51000000-5555-4555-8555-%012d", i)
			rpath := filepath.Join(dayDir, "rollout-2026-12-15T10-00-00-"+sid+".jsonl")
			var buf bytes.Buffer
			buf.WriteString(fmt.Sprintf(`{"type":"session_meta","payload":{"id":%s,"cwd":%s}}`+"\n", jsonQuote(sid), jsonQuote(proj)))
			if i <= 3 {
				// >budget (~1.5 MiB) before the hit so each file pauses mid-file, then hits on next batch
				for k := 0; k < 12; k++ {
					buf.WriteString(pad)
				}
			}
			buf.WriteString(`{"type":"event_msg","payload":{"type":"user_message","message":"LOOP_FREE_NEEDLE"}}` + "\n")
			_ = os.WriteFile(rpath, buf.Bytes(), 0o644)
			ts := base - int64(i)*10
			_, _ = db.Exec(`INSERT INTO threads VALUES (?, ?, '', ?, 'hi', '', 'cli', 'user', 0, ?, ?, ?)`, sid, proj, fmt.Sprintf("File %d", i), ts, ts*1000, rpath)
		}
		db.Close()

		const budget = 1 << 20
		var cur *agentBodySearchCursor
		got := make(map[string]bool)
		batches := 0
		for batches < 20 {
			batches++
			resp := runPyBody(t, home, agentSessionsBodyParams{
				Query:    "LOOP_FREE_NEEDLE",
				Kinds:    []string{"codex"},
				MaxHits:  40,
				MaxBytes: budget,
				SoftSec:  10,
				Cursor:   cur,
			})
			for _, h := range resp.Hits {
				if got[h.ID] {
					t.Fatalf("New #1 failed: duplicate hit %s on batch %d (looping)", h.ID, batches)
				}
				got[h.ID] = true
			}
			if !resp.More {
				break
			}
			c, ok := decodeAgentBodyCursor(resp.Next)
			if !ok {
				t.Fatalf("bad cursor %q", resp.Next)
			}
			cur = &c
		}
		if len(got) != 4 {
			t.Fatalf("New #1 failed: got %d/4 hits in %d batches: %+v", len(got), batches, got)
		}
	})

	t.Run("random_files_property_matches_full_scan", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-bprop")
		_ = os.MkdirAll(proj, 0o755)
		cxHome := filepath.Join(home, ".codex")
		dayDir := filepath.Join(cxHome, "sessions", "2026", "12", "15")
		_ = os.MkdirAll(dayDir, 0o755)
		db, err := sql.Open("sqlite", filepath.Join(cxHome, "state_5.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT);`)
		if err != nil {
			t.Fatal(err)
		}

		rng := rand.New(rand.NewSource(2026))
		base := time.Now().Unix() - 500
		wantHits := make(map[string]bool)
		chunkLine := fmt.Sprintf(`{"type":"response_item","payload":{"type":"tool_output","output":%s}}`+"\n", jsonQuote(strings.Repeat("M", 64*1024)))
		for i := 1; i <= 14; i++ {
			sid := fmt.Sprintf("52000000-5555-4555-8555-%012d", i)
			rpath := filepath.Join(dayDir, "rollout-2026-12-15T10-00-00-"+sid+".jsonl")
			var buf bytes.Buffer
			buf.WriteString(fmt.Sprintf(`{"type":"session_meta","payload":{"id":%s,"cwd":%s}}`+"\n", jsonQuote(sid), jsonQuote(proj)))
			nBefore := rng.Intn(14)
			for k := 0; k < nBefore; k++ {
				buf.WriteString(chunkLine)
			}
			if i == 4 || i == 9 {
				// Inject a 1.5 MiB line (larger than batch budget 512 KiB)
				buf.WriteString(`{"type":"response_item","payload":{"type":"tool_output","output":"`)
				buf.Write(bytes.Repeat([]byte("L"), 1536<<10))
				buf.WriteString(`"}}` + "\n")
			}
			if rng.Intn(2) == 0 {
				buf.WriteString(`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"PROP_NEEDLE_XYZ"}]}}` + "\n")
				wantHits[sid] = true
			}
			nAfter := rng.Intn(5)
			for k := 0; k < nAfter; k++ {
				buf.WriteString(chunkLine)
			}
			_ = os.WriteFile(rpath, buf.Bytes(), 0o644)
			ts := base - int64(rng.Intn(6))*10 // include ties
			_, _ = db.Exec(`INSERT INTO threads VALUES (?, ?, '', ?, 'hi', '', 'cli', 'user', 0, ?, ?, ?)`, sid, proj, fmt.Sprintf("P %d", i), ts, ts*1000, rpath)
		}
		db.Close()

		const budget = 512 << 10
		const maxBatchBytes = budget + (512 << 10)
		gotHits := make(map[string]bool)
		var cur *agentBodySearchCursor
		batches := 0
		for batches < 60 {
			batches++
			resp := runPyBody(t, home, agentSessionsBodyParams{
				Query:    "PROP_NEEDLE_XYZ",
				Kinds:    []string{"codex"},
				MaxHits:  40,
				MaxBytes: budget,
				SoftSec:  10,
				Cursor:   cur,
			})
			if resp.BytesRead > maxBatchBytes {
				t.Fatalf("property failed: batch %d read %d bytes > %d", batches, resp.BytesRead, maxBatchBytes)
			}
			for _, h := range resp.Hits {
				if gotHits[h.ID] {
					t.Fatalf("property failed: duplicate hit %s on batch %d", h.ID, batches)
				}
				gotHits[h.ID] = true
			}
			if !resp.More {
				break
			}
			c, ok := decodeAgentBodyCursor(resp.Next)
			if !ok {
				t.Fatalf("batch %d bad cursor %q", batches, resp.Next)
			}
			cur = &c
		}
		if cur != nil && batches >= 60 {
			t.Fatalf("property failed: did not terminate within 60 batches")
		}
		if len(gotHits) != len(wantHits) {
			t.Fatalf("property failed: got %d hits (%v), want %d (%v)", len(gotHits), gotHits, len(wantHits), wantHits)
		}
		for id := range wantHits {
			if !gotHits[id] {
				t.Fatalf("property failed: missing hit %s", id)
			}
		}
	})
}

// Round 3 Section IV (Review New #9):
// Preview reverse scan enforces hard message-count AND byte caps even when recent
// messages contain no visible text, returning tail_only_tools=true while keeping first.
func TestRound3PreviewHardCapsAndTailOnlyTools(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}

	t.Run("devin_300_tool_only_nodes_stops_at_cap", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-dv9")
		_ = os.MkdirAll(proj, 0o755)
		dvDir := filepath.Join(home, ".local", "share", "devin", "cli")
		_ = os.MkdirAll(dvDir, 0o755)
		sid := "devin_tool_cap_001"
		db, err := sql.Open("sqlite", filepath.Join(dvDir, "sessions.db"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`
CREATE TABLE sessions (id TEXT PRIMARY KEY, working_directory TEXT, title TEXT, last_activity_at INTEGER, hidden INTEGER, main_chain_id INTEGER);
CREATE TABLE message_nodes (session_id TEXT, node_id INTEGER, parent_node_id INTEGER, metadata TEXT, chat_message TEXT);
`)
		if err != nil {
			t.Fatal(err)
		}
		// Node 1 is the opening user prompt; nodes 2..301 are 300 tool-only records (20 KB each = 6 MiB total).
		_, _ = db.Exec(`INSERT INTO message_nodes VALUES (?, 1, NULL, '{}', ?)`, sid, `{"role":"user","metadata":{"is_user_input":true},"content":"OPENING_DEVIN_PROMPT"}`)
		toolJSON := fmt.Sprintf(`{"role":"assistant","content":[{"type":"tool_use","name":"bash","input":{"cmd":%s}}]}`, jsonQuote(strings.Repeat("T", 20*1024)))
		for i := 2; i <= 301; i++ {
			_, _ = db.Exec(`INSERT INTO message_nodes VALUES (?, ?, ?, '{}', ?)`, sid, i, i-1, toolJSON)
		}
		_, _ = db.Exec(`INSERT INTO sessions VALUES (?, ?, 'Tool heavy devin', ?, 0, 301)`, sid, proj, time.Now().UnixMilli())
		db.Close()

		pv := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "devin", ID: sid, Dir: proj})
		if !pv.Found {
			t.Fatal("expected devin preview found")
		}
		if pv.First == nil || !strings.Contains(pv.First.Text, "OPENING_DEVIN_PROMPT") {
			t.Fatalf("New #9 failed: opening message lost: %+v", pv.First)
		}
		if len(pv.Tail) != 0 {
			t.Fatalf("New #9 failed: expected empty tail for 300 tool-only trailing nodes (hard cap must stop before node 1), got %+v", pv.Tail)
		}
		if !pv.TailOnlyTools {
			t.Fatalf("New #9 failed: expected tail_only_tools=true, got %+v", pv)
		}
	})

	t.Run("opencode_140_tool_only_msgs_stops_at_cap", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-oc9")
		_ = os.MkdirAll(proj, 0o755)
		ocDir := filepath.Join(home, ".local", "share", "opencode")
		_ = os.MkdirAll(ocDir, 0o755)
		sid := "ses_toolcap00001"
		db, err := sql.Open("sqlite", filepath.Join(ocDir, "opencode.db"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`
CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, directory TEXT, title TEXT, time_updated INTEGER, revert TEXT);
CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, type TEXT, seq INTEGER, time_created INTEGER, time_updated INTEGER, data TEXT);
`)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UnixMilli()
		_, _ = db.Exec(`INSERT INTO session_v2 VALUES (?, NULL, ?, 'Tool heavy OC', ?, NULL)`, sid, proj, now)
		_, _ = db.Exec(`INSERT INTO session_message VALUES ('msg_0001', ?, 'user', 1, ?, ?, ?)`, sid, now, now, `{"text":"OPENING_OC_PROMPT"}`)
		toolData := fmt.Sprintf(`{"content":[{"type":"tool_use","name":"read","input":{"blob":%s}}]}`, jsonQuote(strings.Repeat("R", 32*1024)))
		for i := 2; i <= 141; i++ {
			_, _ = db.Exec(`INSERT INTO session_message VALUES (?, ?, 'assistant', ?, ?, ?, ?)`, fmt.Sprintf("msg_%04d", i), sid, i, now+int64(i), now+int64(i), toolData)
		}
		db.Close()

		pv := runPyPreview(t, home, agentSessionsPreviewParams{Kind: "opencode", ID: sid, Dir: proj})
		if !pv.Found {
			t.Fatal("expected opencode preview found")
		}
		if pv.First == nil || !strings.Contains(pv.First.Text, "OPENING_OC_PROMPT") {
			t.Fatalf("New #9 failed: opening message lost: %+v", pv.First)
		}
		if len(pv.Tail) != 0 {
			t.Fatalf("New #9 failed: expected empty tail for 140 tool-only trailing msgs, got %+v", pv.Tail)
		}
		if !pv.TailOnlyTools {
			t.Fatalf("New #9 failed: expected tail_only_tools=true, got %+v", pv)
		}
	})
}

// Round 3 Section V (#13, #14, #20):
//   - #13: Line 1 metadata + Line 2 42 KB user message -> listed & searchable; >600 KB line 1 with cwd in tail -> never dropped.
//   - #14: sdk-cli start + 380 KB auto + human CLI + 390 KB auto (unseen middle) -> auto=false (shown as human).
//   - #20: Fork cwd parser uses the same head+tail window as list (finds cwd past 600 KiB line 1 via tail).
func TestRound3ClaudeTitleAutoAndForkConsistency(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}

	t.Run("line2_42kb_user_message_not_dropped_13", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-l2")
		_ = os.MkdirAll(proj, 0o755)
		clDir := filepath.Join(home, ".claude", "projects", "-proj-l2")
		_ = os.MkdirAll(clDir, 0o755)
		sid := "60000000-6666-4666-8666-000000000013"
		p := filepath.Join(clDir, sid+".jsonl")
		longPrompt := "LINE2_LONG_USER_PROMPT " + strings.Repeat("A", 42*1024)
		content := `{"type":"file-history-snapshot","snapshot":{"files":[]}}` + "\n" +
			fmt.Sprintf(`{"type":"user","cwd":%s,"entrypoint":"cli","message":{"role":"user","content":%s}}`+"\n", jsonQuote(proj), jsonQuote(longPrompt))
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}

		params := agentSessionsListParams{Kinds: []string{"claude"}, Limit: 40, UseCache: true, SoftSec: 5, MaxOutBytes: 340 << 10}
		raw := runPyList(t, home, params, nil)
		srv := &Server{}
		resp, _, err := srv.mergeAgentSessionsListResponse(1, 1, nil, params, raw, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Sessions) != 1 || resp.Sessions[0].ID != sid || !strings.Contains(resp.Sessions[0].Title, "LINE2_LONG_USER_PROMPT") {
			t.Fatalf("#13 failed: line 2 42 KB user message missing or wrong title: %+v", resp.Sessions)
		}
		bResp := runPyBody(t, home, agentSessionsBodyParams{Query: "LINE2_LONG_USER_PROMPT", Kinds: []string{"claude"}, MaxHits: 40, MaxBytes: 4 << 20, SoftSec: 10})
		if len(bResp.Hits) != 1 || bResp.Hits[0].ID != sid {
			t.Fatalf("#13 failed: line 2 42 KB user message missing in body search: %+v", bResp.Hits)
		}
	})

	t.Run("sdk_cli_with_unseen_middle_shown_as_human_14", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-mid14")
		_ = os.MkdirAll(proj, 0o755)
		clDir := filepath.Join(home, ".claude", "projects", "-proj-mid14")
		_ = os.MkdirAll(clDir, 0o755)
		sid := "60000000-6666-4666-8666-000000000014"
		p := filepath.Join(clDir, sid+".jsonl")
		var buf bytes.Buffer
		buf.WriteString(fmt.Sprintf(`{"type":"user","entrypoint":"sdk-cli","cwd":%s,"message":{"content":"auto start"}}`+"\n", jsonQuote(proj)))
		// ~380 KB auto before human message, ~390 KB auto after -> human sits in unseen middle gap.
		autoLine := fmt.Sprintf(`{"type":"assistant","entrypoint":"sdk-cli","cwd":%s,"message":{"content":[{"type":"text","text":%s}]}}`+"\n", jsonQuote(proj), jsonQuote(strings.Repeat("A", 38*1024)))
		for i := 0; i < 10; i++ {
			buf.WriteString(autoLine)
		}
		buf.WriteString(fmt.Sprintf(`{"type":"user","entrypoint":"cli","cwd":%s,"message":{"content":"HUMAN_IN_MIDDLE_14"}}`+"\n", jsonQuote(proj)))
		for i := 0; i < 11; i++ {
			buf.WriteString(autoLine)
		}
		if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}

		params := agentSessionsListParams{Kinds: []string{"claude"}, Limit: 40, UseCache: true, SoftSec: 5, MaxOutBytes: 340 << 10}
		raw := runPyList(t, home, params, nil)
		srv := &Server{}
		resp, _, err := srv.mergeAgentSessionsListResponse(1, 1, nil, params, raw, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Sessions) != 1 || resp.Sessions[0].Auto {
			t.Fatalf("#14 failed: unseen-middle sdk-cli file must be shown as human (auto=false), got sessions=%+v auto_count=%d", resp.Sessions, resp.AutoCount)
		}
		bResp := runPyBody(t, home, agentSessionsBodyParams{Query: "HUMAN_IN_MIDDLE_14", Kinds: []string{"claude"}, MaxHits: 40, MaxBytes: 4 << 20, SoftSec: 10})
		if len(bResp.Hits) != 1 || bResp.Hits[0].ID != sid {
			t.Fatalf("#14 failed: body search missed human-in-middle session: %+v", bResp.Hits)
		}
	})

	t.Run("600kb_line1_cwd_in_line2_consistent_between_list_and_fork_20", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj-600k")
		_ = os.MkdirAll(proj, 0o755)
		clDir := filepath.Join(home, ".claude", "projects", "-proj-600k")
		_ = os.MkdirAll(clDir, 0o755)
		sid := "60000000-6666-4666-8666-000000000020"
		p := filepath.Join(clDir, sid+".jsonl")
		// Line 1 is ~600 KiB without cwd; line 2 carries cwd (falls inside tail 64 KiB).
		var buf bytes.Buffer
		buf.WriteString(`{"type":"file-history-snapshot","blob":"`)
		buf.Write(bytes.Repeat([]byte("B"), 600<<10))
		buf.WriteString(`"}` + "\n")
		buf.WriteString(fmt.Sprintf(`{"type":"system","cwd":%s,"entrypoint":"cli"}`+"\n", jsonQuote(proj)))
		data := buf.Bytes()
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}

		// List sees it (with placeholder title, never dropped).
		params := agentSessionsListParams{Kinds: []string{"claude"}, Limit: 40, UseCache: true, SoftSec: 5, MaxOutBytes: 340 << 10}
		raw := runPyList(t, home, params, nil)
		srv := &Server{}
		resp, _, err := srv.mergeAgentSessionsListResponse(1, 1, nil, params, raw, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Sessions) != 1 || resp.Sessions[0].Dir != proj {
			t.Fatalf("#20 failed: list did not surface 600 KiB line-1 session: %+v", resp.Sessions)
		}
		// Fork cwd helper reads the exact same head+tail window and finds the exact same cwd.
		head := data[:claudeForkHeadLimit()]
		tailStart := len(data) - claudeForkTailLimit()
		if tailStart < 0 {
			tailStart = 0
		}
		tail := data[tailStart:]
		gotCwd := readClaudeLogCwd(head, tail)
		if gotCwd != proj {
			t.Fatalf("#20 failed: readClaudeLogCwd got %q, want %q", gotCwd, proj)
		}
	})
}

// Round 3 Section VI (#19):
//   - Duplicate Codex session ID across $CODEX_HOME and ~/.codex picks first path (matching list) instead of errForkNotFound.
//   - Both herdr and tmux pass CODEX_HOME derived from the resolved log path.
func TestRound3CodexHomeHerdrTmuxAndDuplicateID(t *testing.T) {
	home := t.TempDir()
	customHome := filepath.Join(home, "custom-codex")
	defaultHome := filepath.Join(home, ".codex")
	sid := "70000000-7777-4777-8777-000000000019"
	for _, h := range []string{customHome, defaultHome} {
		day := filepath.Join(h, "sessions", "2026", "12", "15")
		_ = os.MkdirAll(day, 0o755)
		_ = os.WriteFile(filepath.Join(day, "rollout-2026-12-15T10-00-00-"+sid+".jsonl"), []byte("{}\n"), 0o600)
	}

	cmd := exec.Command("sh", "-c", forkFindCommand("codex", sid))
	cmd.Env = []string{"HOME=" + home, "CODEX_HOME=" + customHome, "PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("forkFindCommand failed: %v", err)
	}
	picked := pickForkSourcePath(out)
	wantLog, _ := filepath.EvalSymlinks(filepath.Join(customHome, "sessions", "2026", "12", "15", "rollout-2026-12-15T10-00-00-"+sid+".jsonl"))
	if picked != wantLog {
		t.Fatalf("#19 failed: pickForkSourcePath=%q, want %q (raw=%q)", picked, wantLog, string(out))
	}

	// Verify both herdr spawnEnv helper and tmux command carry CODEX_HOME=<customHome>.
	gotCodexHome := codexHomeFromLog(wantLog)
	realCustom, _ := filepath.EvalSymlinks(customHome)
	if gotCodexHome != realCustom {
		t.Fatalf("#19 failed: codexHomeFromLog=%q, want %q", gotCodexHome, realCustom)
	}
	env := applyResumeConfigEnv(nil, "", gotCodexHome)
	if env["CODEX_HOME"] != realCustom {
		t.Fatalf("#19 failed: herdr spawnEnv missing CODEX_HOME: %+v", env)
	}
	tmuxCmd := agentTmuxCmdWithSocket("codex", "/work/repo", "codex", gotCodexHome, agentStart{resume: sid}, "")
	if !strings.Contains(tmuxCmd, "CODEX_HOME=") || !strings.Contains(tmuxCmd, realCustom) {
		t.Fatalf("#19 failed: tmux command missing CODEX_HOME: %s", tmuxCmd)
	}
}
