package convo

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiSampleSession(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "pi", "session.jsonl"))
	if err != nil {
		t.Fatalf("read testdata/pi/session.jsonl: %v", err)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		raw = append(raw, '\n')
	}

	// Verify incremental progression of thinking level (medium -> high) and status.
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) != 20 {
		t.Fatalf("expected 20 lines in sample session.jsonl, got %d", len(lines))
	}

	pInc := NewPi()
	// Feed lines 1..16 (before thinking_level_change to high on line 17).
	pInc.Feed([]byte(strings.Join(lines[:16], "\n") + "\n"))
	if got := pInc.Meta().Effort; got != "medium" {
		t.Fatalf("after line 16: effort = %q, want medium", got)
	}
	if got := pInc.Meta().Model; got != "mock/mock-1" {
		t.Fatalf("after line 16: model = %q, want mock/mock-1", got)
	}
	if got := pInc.Status(); got != "idle" {
		t.Fatalf("after line 16: status = %q, want idle", got)
	}

	// Feed remaining lines 17..20 incrementally.
	pInc.Feed([]byte(strings.Join(lines[16:], "\n") + "\n"))
	if pInc.BranchSwitched() {
		t.Fatalf("linear sample session unexpectedly flagged BranchSwitched")
	}

	// Also parse in one shot via convo.New("pi").
	p, ok := New("pi").(*Pi)
	if !ok {
		t.Fatalf("New(\"pi\") did not return *Pi")
	}
	p.Feed(raw)

	for name, cur := range map[string]*Pi{"whole": p, "incremental": pInc} {
		if cur.Skipped != 0 {
			t.Errorf("%s: Skipped = %d, want 0", name, cur.Skipped)
		}
		if cur.Title() != "list the files here" {
			t.Errorf("%s: Title = %q, want %q", name, cur.Title(), "list the files here")
		}
		if m := cur.Meta(); m.Model != "mock/mock-1" || m.Effort != "high" {
			t.Errorf("%s: Meta = %+v, want model=mock/mock-1 effort=high", name, m)
		}
		if cur.Status() != "idle" {
			t.Errorf("%s: Status = %q, want idle", name, cur.Status())
		}

		entries := cur.Since(0)
		// Expected entries (system, model_change, thinking_level_change hidden; toolResults folded into toolCalls):
		// 1. user: "list the files here"
		// 2. assistant: thinking + Bash("ls -la") [Done=true, Error=false]
		// 3. assistant: text "There are **two** files here..."
		// 4. user: "read notes.md please"
		// 5. assistant: thinking + Read("notes.md") [Done=true, Error=false]
		// 6. assistant: text "The notes say hello."
		// 7. user: "run exit 3"
		// 8. assistant: Bash("exit 3") [Done=true, Error=true, Result starts with "Exit code 3"]
		// 9. assistant: text "That command failed with code 3."
		// 10. user: "hi again"
		// 11. assistant: text "ok"
		// 12. user: "! echo bang-from-user"
		// 13. note: KindShell (Out="bang-from-user", ExitCode=0)
		if len(entries) != 13 {
			t.Fatalf("%s: got %d entries, want 13", name, len(entries))
		}

		// Entry 1: first user message
		if entries[0].Role != RoleUser || entries[0].Parts[0].Text != "list the files here" {
			t.Errorf("%s: entry[0] = %+v", name, entries[0])
		}

		// Entry 2: thinking + paired Bash toolCall
		if entries[1].Role != RoleAssistant || len(entries[1].Parts) != 2 {
			t.Fatalf("%s: entry[1] = %+v", name, entries[1])
		}
		if entries[1].Parts[0].Kind != KindThinking || !strings.Contains(entries[1].Parts[0].Text, "run ls") {
			t.Errorf("%s: entry[1].Parts[0] = %+v", name, entries[1].Parts[0])
		}
		bash1 := entries[1].Parts[1].Tool
		if bash1 == nil || bash1.Name != "Bash" || bash1.Detail != "ls -la" || !bash1.Done || bash1.Error || !strings.Contains(bash1.Result, "notes.md") {
			t.Errorf("%s: bash1 = %+v", name, bash1)
		}

		// Entry 5: thinking + paired Read toolCall
		readTool := entries[4].Parts[1].Tool
		if readTool == nil || readTool.Name != "Read" || readTool.Detail != "notes.md" || !readTool.Done || readTool.Error || !strings.Contains(readTool.Result, "# Notes") {
			t.Errorf("%s: readTool = %+v", name, readTool)
		}

		// Entry 8: failed Bash with exit code 3 parsed from "Command exited with code 3"
		bashFail := entries[7].Parts[0].Tool
		if bashFail == nil || bashFail.Name != "Bash" || bashFail.Detail != "exit 3" || !bashFail.Done || !bashFail.Error {
			t.Fatalf("%s: bashFail = %+v", name, bashFail)
		}
		if !strings.HasPrefix(bashFail.Result, "Exit code 3") {
			t.Errorf("%s: bashFail.Result = %q, want prefix \"Exit code 3\"", name, bashFail.Result)
		}

		// Entries 12 & 13: bashExecution (!echo bang-from-user)
		if entries[11].Role != RoleUser || entries[11].Parts[0].Text != "! echo bang-from-user" {
			t.Errorf("%s: entry[11] = %+v", name, entries[11])
		}
		if entries[12].Role != RoleNote || len(entries[12].Parts) != 1 || entries[12].Parts[0].Kind != KindShell {
			t.Fatalf("%s: entry[12] = %+v", name, entries[12])
		}
		sh := entries[12].Parts[0].Shell
		if sh == nil || sh.Out != "bang-from-user" || sh.ExitCode == nil || *sh.ExitCode != 0 {
			t.Errorf("%s: shell = %+v, want Out=bang-from-user ExitCode=0", name, sh)
		}
	}
}

func TestPiBranchingShowsOnlyCurrentBranch(t *testing.T) {
	// Tree:
	//   u1 -> a1 -> u2_old -> a2_old   (abandoned branch, including a model_change & thinking_level_change)
	//          \-> u2_new -> a2_new    (current branch, leaf = a2_new)
	jsonl := strings.Join([]string{
		`{"type":"session","version":3,"id":"01a2330c-1809-71e1-b539-ce05b62175f9","timestamp":"2026-12-01T19:00:00Z","cwd":"/tmp/proj"}`,
		`{"type":"model_change","id":"m1","parentId":null,"timestamp":"2026-12-01T19:00:01Z","provider":"openai","modelId":"gpt-4o"}`,
		`{"type":"message","id":"u1","parentId":"m1","timestamp":"2026-12-01T19:00:02Z","message":{"role":"user","content":"first question"}}`,
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-12-01T19:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"first answer"}],"provider":"openai","model":"gpt-4o","stopReason":"stop"}}`,
		`{"type":"thinking_level_change","id":"th_old","parentId":"a1","timestamp":"2026-12-01T19:00:04Z","thinkingLevel":"max"}`,
		`{"type":"message","id":"u2_old","parentId":"th_old","timestamp":"2026-12-01T19:00:05Z","message":{"role":"user","content":"abandoned question"}}`,
		`{"type":"message","id":"a2_old","parentId":"u2_old","timestamp":"2026-12-01T19:00:06Z","message":{"role":"assistant","content":[{"type":"text","text":"abandoned answer"}],"provider":"anthropic","model":"claude-old","stopReason":"stop"}}`,
		`{"type":"message","id":"u2_new","parentId":"a1","timestamp":"2026-12-01T19:00:07Z","message":{"role":"user","content":"new branch question"}}`,
		`{"type":"message","id":"a2_new","parentId":"u2_new","timestamp":"2026-12-01T19:00:08Z","message":{"role":"assistant","content":[{"type":"text","text":"new branch answer"}],"provider":"openai","model":"gpt-4o","stopReason":"stop"}}`,
	}, "\n") + "\n"

	p := NewPi()
	p.Feed([]byte(jsonl))
	entries := p.Since(0)
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(entries), entries)
	}
	wantTexts := []string{"first question", "first answer", "new branch question", "new branch answer"}
	for i, w := range wantTexts {
		if entries[i].Parts[0].Text != w {
			t.Errorf("entry[%d] = %q, want %q", i, entries[i].Parts[0].Text, w)
		}
	}
	// Thinking level change on abandoned branch must not leak; default is off.
	if m := p.Meta(); m.Effort != "off" || m.Model != "openai/gpt-4o" {
		t.Errorf("Meta = %+v, want Effort=off Model=openai/gpt-4o", m)
	}

	// Incremental branch switch detection: feed up to a2_old, then append u2_new pointing to a1.
	lines := strings.Split(strings.TrimRight(jsonl, "\n"), "\n")
	p2 := NewPi()
	p2.Feed([]byte(strings.Join(lines[:7], "\n") + "\n"))
	if p2.BranchSwitched() {
		t.Fatalf("initial feed should not flag BranchSwitched")
	}
	p2.Feed([]byte(strings.Join(lines[7:], "\n") + "\n"))
	if !p2.BranchSwitched() {
		t.Fatalf("expected BranchSwitched=true after appending node with parentId=a1 != leaf a2_old")
	}
	if len(p2.Since(0)) != 4 || p2.Since(0)[2].Parts[0].Text != "new branch question" {
		t.Fatalf("incremental rebuild failed: %+v", p2.Since(0))
	}
}

func TestPiContextEditHidesTarget(t *testing.T) {
	jsonl := strings.Join([]string{
		`{"type":"session","version":3,"id":"01a2330c-1809-71e1-b539-ce05b62175f9","timestamp":"2026-12-01T19:00:00Z","cwd":"/tmp/proj"}`,
		`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-12-01T19:00:01Z","message":{"role":"user","content":"hello"}}`,
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-12-01T19:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"bad retry"}],"stopReason":"error","errorMessage":"transient"}}`,
		`{"type":"context_edit","id":"ce1","parentId":"a1","timestamp":"2026-12-01T19:00:03Z","targetId":"a1","replacement":null}`,
		`{"type":"message","id":"a2","parentId":"ce1","timestamp":"2026-12-01T19:00:04Z","message":{"role":"assistant","content":[{"type":"text","text":"good answer"}],"stopReason":"stop"}}`,
	}, "\n") + "\n"

	p := NewPi()
	p.Feed([]byte(jsonl))
	entries := p.Since(0)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2 (a1 hidden by context_edit): %+v", len(entries), entries)
	}
	if entries[0].Parts[0].Text != "hello" || entries[1].Parts[0].Text != "good answer" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

func TestPiCompactionBranchSummaryCustomAndHidden(t *testing.T) {
	jsonl := strings.Join([]string{
		`{"type":"session","version":3,"id":"01a2330c-1809-71e1-b539-ce05b62175f9","timestamp":"2026-12-01T19:00:00Z","cwd":"/tmp/proj"}`,
		`{"type":"message","id":"s1","parentId":null,"timestamp":"2026-12-01T19:00:01Z","message":{"role":"system","content":"sys"}}`,
		`{"type":"custom","id":"c1","parentId":"s1","timestamp":"2026-12-01T19:00:02Z","customType":"ext","data":{"x":1}}`,
		`{"type":"label","id":"l1","parentId":"c1","timestamp":"2026-12-01T19:00:03Z","targetId":"s1","label":"cp"}`,
		`{"type":"usage","id":"us1","parentId":"l1","timestamp":"2026-12-01T19:00:04Z","kind":"cache_warm"}`,
		`{"type":"custom_message","id":"cm0","parentId":"us1","timestamp":"2026-12-01T19:00:05Z","customType":"ext","content":"hidden msg","display":false}`,
		`{"type":"custom_message","id":"cm1","parentId":"cm0","timestamp":"2026-12-01T19:00:06Z","customType":"ext","content":"shown msg","display":true}`,
		`{"type":"compaction","id":"cmp1","parentId":"cm1","timestamp":"2026-12-01T19:00:07Z","summary":"Compacted summary text","firstKeptEntryId":"cmp1","tokensBefore":42000}`,
		`{"type":"branch_summary","id":"bs1","parentId":"cmp1","timestamp":"2026-12-01T19:00:08Z","fromId":"old","summary":"Branch summary text"}`,
		`{"type":"session_info","id":"si1","parentId":"bs1","timestamp":"2026-12-01T19:00:09Z","name":"First Name"}`,
		`{"type":"session_info","id":"si2","parentId":"si1","timestamp":"2026-12-01T19:00:10Z","name":"Final Session Name"}`,
	}, "\n") + "\n"

	p := NewPi()
	p.Feed([]byte(jsonl))
	if p.Skipped != 0 {
		t.Errorf("Skipped = %d, want 0", p.Skipped)
	}
	if p.Title() != "Final Session Name" {
		t.Errorf("Title = %q, want Final Session Name", p.Title())
	}
	entries := p.Since(0)
	// Expected: cm1 (RoleNote), cmp1-ev (EventCompact), cmp1 (RoleSummary), bs1 (RoleSummary)
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(entries), entries)
	}
	if entries[0].Role != RoleNote || entries[0].Parts[0].Text != "shown msg" {
		t.Errorf("entry[0] = %+v", entries[0])
	}
	if entries[1].Role != RoleNote || entries[1].Parts[0].Event == nil || entries[1].Parts[0].Event.Kind != EventCompact || entries[1].Parts[0].Event.Pre != 42000 {
		t.Errorf("entry[1] = %+v", entries[1])
	}
	if entries[2].Role != RoleSummary || entries[2].Parts[0].Text != "Compacted summary text" {
		t.Errorf("entry[2] = %+v", entries[2])
	}
	if entries[3].Role != RoleSummary || entries[3].Parts[0].Text != "Branch summary text" {
		t.Errorf("entry[3] = %+v", entries[3])
	}
}

func TestPiStatusErrorsImagesEditsTruncationAndBadLines(t *testing.T) {
	// Status cases + error/length trouble + image block + edit with diff + truncation + bad lines.
	huge := strings.Repeat("x", maxText+5000)
	jsonl := strings.Join([]string{
		`not valid json at all`,
		`{"no_type":true}`,
		`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-12-01T19:00:01Z","message":{"role":"user","content":[{"type":"text","text":"look"},{"type":"image","data":"AAAA","mimeType":"image/png"}]}}`,
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-12-01T19:00:02Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"e1","name":"edit","arguments":{"path":"a.go","edits":[{"oldText":"foo","newText":"bar\nbaz"}]}},{"type":"toolCall","id":"w1","name":"write","arguments":{"path":"b.go","content":"package b\n"}}],"stopReason":"toolUse"}}`,
		`{"type":"message","id":"r1","parentId":"a1","timestamp":"2026-12-01T19:00:03Z","message":{"role":"toolResult","toolCallId":"e1","toolName":"edit","content":[{"type":"text","text":"ok"}],"details":{"diff":"@@ -1,1 +1,2 @@\n-foo\n+bar\n+baz"},"isError":false}}`,
		`{"type":"message","id":"a2","parentId":"r1","timestamp":"2026-12-01T19:00:04Z","message":{"role":"assistant","content":[{"type":"text","text":"` + huge + `"}],"stopReason":"error","errorMessage":"upstream 500 error"}}`,
	}, "\n") + "\n"

	p := NewPi()
	p.Feed([]byte(jsonl))
	if p.Skipped != 2 {
		t.Errorf("Skipped = %d, want 2", p.Skipped)
	}
	if p.Status() != "idle" {
		t.Errorf("Status after error = %q, want idle", p.Status())
	}
	entries := p.Since(0)
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4 (u1, a1, a2, a2-err)", len(entries))
	}
	// Image block in user message
	if len(entries[0].Parts) != 2 || entries[0].Parts[0].Text != "look" || entries[0].Parts[1].Kind != KindImage {
		t.Errorf("user parts = %+v", entries[0].Parts)
	}
	// Edit tool with parsed diff patch & Write tool
	editTool := entries[1].Parts[0].Tool
	if editTool == nil || editTool.Name != "Edit" || editTool.Detail != "a.go" || len(editTool.Patch) != 1 || editTool.Add != 2 || editTool.Del != 1 {
		t.Errorf("editTool = %+v", editTool)
	}
	writeTool := entries[1].Parts[1].Tool
	if writeTool == nil || writeTool.Name != "Write" || writeTool.Detail != "b.go" || writeTool.Add != 1 {
		t.Errorf("writeTool = %+v", writeTool)
	}
	// Truncation
	if !entries[2].Parts[0].Truncated || len(entries[2].Parts[0].Text) > maxText {
		t.Errorf("expected truncated assistant text <= %d, got len=%d truncated=%v", maxText, len(entries[2].Parts[0].Text), entries[2].Parts[0].Truncated)
	}
	// Error trouble note
	tr := entries[3].Parts[0].Trouble
	if entries[3].Role != RoleNote || tr == nil || tr.Kind != TroubleAPI || tr.Text != "upstream 500 error" {
		t.Errorf("trouble entry = %+v", entries[3])
	}

	// Verify busy/idle transitions individually.
	cases := []struct {
		name string
		line string
		want string
	}{
		{"user", `{"type":"message","id":"1","parentId":null,"message":{"role":"user","content":"hi"}}`, "busy"},
		{"toolUse", `{"type":"message","id":"1","parentId":null,"message":{"role":"assistant","content":[],"stopReason":"toolUse"}}`, "busy"},
		{"toolResult", `{"type":"message","id":"1","parentId":null,"message":{"role":"toolResult","toolCallId":"c1","toolName":"bash","content":[]}}`, "busy"},
		{"stop", `{"type":"message","id":"1","parentId":null,"message":{"role":"assistant","content":[],"stopReason":"stop"}}`, "idle"},
		{"aborted", `{"type":"message","id":"1","parentId":null,"message":{"role":"assistant","content":[],"stopReason":"aborted"}}`, "idle"},
		{"length", `{"type":"message","id":"1","parentId":null,"message":{"role":"assistant","content":[],"stopReason":"length","errorMessage":"max tokens"}}`, "idle"},
	}
	for _, tc := range cases {
		cp := NewPi()
		cp.Feed([]byte(tc.line + "\n"))
		if cp.Status() != tc.want {
			t.Errorf("status(%s) = %q, want %q", tc.name, cp.Status(), tc.want)
		}
	}
}

func TestPiPrependPairsOrphansAndFollowsBranch(t *testing.T) {
	older := strings.Join([]string{
		`{"type":"session","version":3,"id":"01a2330c-1809-71e1-b539-ce05b62175f9","timestamp":"2026-12-01T19:00:00Z","cwd":"/tmp/proj"}`,
		`{"type":"model_change","id":"m1","parentId":null,"provider":"mock","modelId":"m-old"}`,
		`{"type":"message","id":"u1","parentId":"m1","message":{"role":"user","content":"initial prompt"}}`,
		`{"type":"message","id":"a1","parentId":"u1","message":{"role":"assistant","content":[{"type":"toolCall","id":"call_1","name":"bash","arguments":{"command":"echo hi"}}],"stopReason":"toolUse"}}`,
		`{"type":"message","id":"dead_u","parentId":"u1","message":{"role":"user","content":"dead branch in older chunk"}}`,
	}, "\n") + "\n"
	newer := strings.Join([]string{
		`{"type":"message","id":"r1","parentId":"a1","message":{"role":"toolResult","toolCallId":"call_1","toolName":"bash","content":[{"type":"text","text":"hi\n"}],"isError":false}}`,
		`{"type":"message","id":"a2","parentId":"r1","message":{"role":"assistant","content":[{"type":"text","text":"done"}],"stopReason":"stop"}}`,
	}, "\n") + "\n"

	tail := NewPi()
	tail.Feed([]byte(newer))
	head := NewPi()
	head.Feed([]byte(older))
	tail.Prepend(head)

	entries := tail.Since(0)
	// Should contain u1, a1 (paired with r1!), a2 — and NOT dead_u!
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3: %+v", len(entries), entries)
	}
	if entries[0].Parts[0].Text != "initial prompt" {
		t.Errorf("entry[0] = %+v", entries[0])
	}
	tool := entries[1].Parts[0].Tool
	if tool == nil || !tool.Done || strings.TrimSpace(tool.Result) != "hi" {
		t.Errorf("orphan toolResult not paired in Prepend: %+v", tool)
	}
	if entries[2].Parts[0].Text != "done" {
		t.Errorf("entry[2] = %+v", entries[2])
	}
	if tail.Title() != "initial prompt" {
		t.Errorf("Title = %q, want initial prompt", tail.Title())
	}
	if tail.Meta().Model != "mock/m-old" {
		t.Errorf("Model = %q, want mock/m-old", tail.Meta().Model)
	}
}

func TestPiPrependPropagatesTrimmedWhenOlderEvictedAncestor(t *testing.T) {
	// 1. Older chunk evicted root via > maxPiNodes hidden nodes; tail links to the
	// last hidden node -> tracePath in older hits missing parent -> Trimmed()=true.
	var older strings.Builder
	older.WriteString(`{"type":"message","id":"root","parentId":null,"message":{"role":"user","content":"ROOT"}}` + "\n")
	prev := "root"
	for i := 0; i < 25000; i++ {
		id := fmt.Sprintf("h%05d", i)
		fmt.Fprintf(&older, "{\"type\":\"custom\",\"id\":%q,\"parentId\":%q}\n", id, prev)
		prev = id
	}
	newer := fmt.Sprintf(`{"type":"message","id":"tail1","parentId":%q,"message":{"role":"user","content":"TAIL"}}`+"\n", prev)

	tail := NewPi()
	tail.Feed([]byte(newer))
	head := NewPi()
	head.Feed([]byte(older.String()))
	tail.Prepend(head)

	if !tail.Trimmed() {
		t.Fatalf("Prepend after older eviction (unresolved olderRootParent): Trimmed() = false, want true")
	}

	// 2. Older chunk evicted target itself (target not found in head.byID) -> Trimmed()=true.
	tail2 := NewPi()
	tail2.Feed([]byte(`{"type":"message","id":"tail2","parentId":"root","message":{"role":"user","content":"TAIL2"}}` + "\n"))
	tail2.Prepend(head)
	if !tail2.Trimmed() {
		t.Fatalf("Prepend after older eviction (target evicted from head): Trimmed() = false, want true")
	}
}

func TestPiRetainedNodeMemoryAndByteCap(t *testing.T) {
	// 1. 64 user messages each containing a 512 KiB base64 image (32 MiB raw):
	// only image placeholders should be retained, keeping node memory tiny.
	p := NewPi()
	imgData := strings.Repeat("A", 512<<10)
	prev := ""
	for i := 0; i < 64; i++ {
		id := fmt.Sprintf("img%04d", i)
		var parent any
		if prev != "" {
			parent = prev
		}
		row, err := json.Marshal(map[string]any{
			"type":     "message",
			"id":       id,
			"parentId": parent,
			"message": map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "image", "mimeType": "image/png", "data": imgData},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		p.Feed(append(row, '\n'))
		prev = id
	}
	if got := p.RetainedBytes(); got > 128<<10 {
		t.Fatalf("retained node bytes for 64x512KiB images = %d, want < 128 KiB", got)
	}
	if len(p.Since(0)) != 64 {
		t.Fatalf("got %d displayed entries, want 64", len(p.Since(0)))
	}
	if p.Trimmed() {
		t.Fatalf("Trimmed() = true for 64 image placeholder messages, want false")
	}

	// 2. Exceeding maxPiNodeBytes with long texts truncates each text at parse time,
	// enforces the total byte cap via eviction, and marks Trimmed().
	p2 := NewPi()
	bigText := strings.Repeat("z", maxText+10000)
	prev = ""
	for i := 0; i < 180; i++ {
		id := fmt.Sprintf("big%04d", i)
		var parent any
		if prev != "" {
			parent = prev
		}
		row, err := json.Marshal(map[string]any{
			"type":     "message",
			"id":       id,
			"parentId": parent,
			"message":  map[string]any{"role": "user", "content": bigText},
		})
		if err != nil {
			t.Fatal(err)
		}
		p2.Feed(append(row, '\n'))
		prev = id
	}
	if got := p2.RetainedBytes(); got > maxPiNodeBytes {
		t.Fatalf("RetainedBytes = %d, exceeds maxPiNodeBytes=%d", got, maxPiNodeBytes)
	}
	if !p2.Trimmed() {
		t.Fatalf("expected Trimmed()=true after exceeding maxPiNodeBytes")
	}
	for _, nd := range p2.nodes {
		for _, pt := range nd.parts {
			if len(pt.Text) > maxText {
				t.Fatalf("stored node text not truncated: len=%d > maxText=%d", len(pt.Text), maxText)
			}
		}
	}
}

func TestPiEvictionMissingAncestorSetsTrimmed(t *testing.T) {
	makeUser := func(id, parent, text string) string {
		var p any
		if parent != "" {
			p = parent
		}
		b, _ := json.Marshal(map[string]any{
			"type":     "message",
			"id":       id,
			"parentId": p,
			"message":  map[string]any{"role": "user", "content": text},
		})
		return string(b) + "\n"
	}

	// Scenario 1 (review): root + 180 x 60,000-byte abandoned messages (> 8 MiB
	// maxPiNodeBytes) + branch switch back to root. Both single-Feed and
	// multi-batch Feeds must mark Trimmed=true and emit only "NEW" (no abandoned rows).
	bigAbandoned := "ABANDONED-" + strings.Repeat("x", 60000)
	var b1 strings.Builder
	b1.WriteString(makeUser("root", "", "ROOT"))
	prev := "root"
	for i := 0; i < 180; i++ {
		id := fmt.Sprintf("old%04d", i)
		b1.WriteString(makeUser(id, prev, bigAbandoned))
		prev = id
	}
	b1.WriteString(makeUser("newbranch", "root", "NEW"))

	p1 := NewPi()
	p1.Feed([]byte(b1.String()))
	if !p1.Trimmed() {
		t.Fatalf("scenario 1 (single feed): Trimmed() = false, want true")
	}
	e1 := p1.Since(0)
	if len(e1) != 1 || e1[0].Parts[0].Text != "NEW" {
		t.Fatalf("scenario 1 (single feed): got %d entries (%+v), want only [NEW]", len(e1), e1)
	}

	// Same scenario fed in multiple batches (simulating multi-chunk reload).
	p1m := NewPi()
	p1m.Feed([]byte(makeUser("root", "", "ROOT")))
	prev = "root"
	for start := 0; start < 180; start += 30 {
		var chunk strings.Builder
		for i := start; i < start+30; i++ {
			id := fmt.Sprintf("old%04d", i)
			chunk.WriteString(makeUser(id, prev, bigAbandoned))
			prev = id
		}
		p1m.Feed([]byte(chunk.String()))
	}
	p1m.Feed([]byte(makeUser("newbranch", "root", "NEW")))
	if !p1m.Trimmed() {
		t.Fatalf("scenario 1 (multi batch): Trimmed() = false, want true")
	}
	e1m := p1m.Since(0)
	if len(e1m) != 1 || e1m[0].Parts[0].Text != "NEW" {
		t.Fatalf("scenario 1 (multi batch): got %d entries (%+v), want only [NEW]", len(e1m), e1m)
	}

	// Scenario 2 (review): root + 25,000 hidden custom nodes (> maxPiNodes) +
	// branch switch back to an early branch point ("hidden00001").
	var b2 strings.Builder
	b2.WriteString(makeUser("root", "", "ROOT"))
	prev = "root"
	for i := 0; i < 25000; i++ {
		id := fmt.Sprintf("hidden%05d", i)
		fmt.Fprintf(&b2, "{\"type\":\"custom\",\"id\":%q,\"parentId\":%q}\n", id, prev)
		prev = id
	}
	b2.WriteString(makeUser("newbranch", "hidden00001", "NEW"))

	p2 := NewPi()
	p2.Feed([]byte(b2.String()))
	if !p2.Trimmed() {
		t.Fatalf("scenario 2 (single feed): Trimmed() = false, want true")
	}
	e2 := p2.Since(0)
	if len(e2) != 1 || e2[0].Parts[0].Text != "NEW" {
		t.Fatalf("scenario 2 (single feed): got %d entries (%+v), want only [NEW]", len(e2), e2)
	}

	// Same scenario 2 fed incrementally in batches.
	p2m := NewPi()
	p2m.Feed([]byte(makeUser("root", "", "ROOT")))
	prev = "root"
	for start := 0; start < 25000; start += 2500 {
		var chunk strings.Builder
		for i := start; i < start+2500; i++ {
			id := fmt.Sprintf("hidden%05d", i)
			fmt.Fprintf(&chunk, "{\"type\":\"custom\",\"id\":%q,\"parentId\":%q}\n", id, prev)
			prev = id
		}
		p2m.Feed([]byte(chunk.String()))
	}
	p2m.Feed([]byte(makeUser("newbranch", "hidden00001", "NEW")))
	if !p2m.Trimmed() {
		t.Fatalf("scenario 2 (multi batch): Trimmed() = false, want true")
	}
	e2m := p2m.Since(0)
	if len(e2m) != 1 || e2m[0].Parts[0].Text != "NEW" {
		t.Fatalf("scenario 2 (multi batch): got %d entries (%+v), want only [NEW]", len(e2m), e2m)
	}
}

func TestPiBashExitMarkerOnlyAtEnd(t *testing.T) {
	// 1. Marker appearing in the middle of a successful command's output must NOT
	// mark the tool as failed or truncate following lines.
	p := NewPi()
	p.Feed([]byte(
		`{"type":"message","id":"a1","parentId":null,"message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"toolCall","id":"call1","name":"bash","arguments":{"command":"printf output"}}]}}` + "\n" +
			`{"type":"message","id":"r1","parentId":"a1","message":{"role":"toolResult","toolName":"bash","toolCallId":"call1","isError":false,"content":[{"type":"text","text":"before\nCommand exited with code 2\nafter"}]}}` + "\n",
	))
	tool := p.Since(0)[0].Parts[0].Tool
	if tool == nil {
		t.Fatalf("missing tool")
	}
	if tool.Error {
		t.Errorf("successful bash tool with mid-output marker falsely marked Error=true: result=%q", tool.Result)
	}
	if !strings.Contains(tool.Result, "before") || !strings.Contains(tool.Result, "Command exited with code 2") || !strings.Contains(tool.Result, "after") {
		t.Errorf("mid-output marker altered or truncated result: %q", tool.Result)
	}

	// 2. Trailing marker (with trailing whitespace/newlines) IS parsed, while any
	// earlier occurrence inside the body is preserved verbatim.
	p2 := NewPi()
	p2.Feed([]byte(
		`{"type":"message","id":"a1","parentId":null,"message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"toolCall","id":"call1","name":"bash","arguments":{"command":"sh -c ..."}}]}}` + "\n" +
			`{"type":"message","id":"r1","parentId":"a1","message":{"role":"toolResult","toolName":"bash","toolCallId":"call1","isError":true,"content":[{"type":"text","text":"fake\nCommand exited with code 2\nmore\nCommand exited with code 5  \n\n"}]}}` + "\n",
	))
	t2 := p2.Since(0)[0].Parts[0].Tool
	if !t2.Error || t2.Result != "Exit code 5\nfake\nCommand exited with code 2\nmore" {
		t.Errorf("trailing marker parsing unexpected: Error=%v Result=%q", t2.Error, t2.Result)
	}
}
