package web

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
)

// ocV25DB makes an OpenCode 2.5 database (2.5.1's tables, 12-10): what an
// answer holds is a row each in session_part, its message's content empty.
// Next to the new answer an old one written by 2.2, its content in place.
func ocV25DB(t *testing.T) string {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	db := filepath.Join(t.TempDir(), "opencode.db")
	script := `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
c.execute('create table session_v2 (id text, parent_id text, directory text, title text, revert text, time_created int, time_updated int, time_idle int, time_busy int)')
c.execute('create table session_message (id text, session_id text, type text, seq int, time_created int, time_updated int, data text)')
c.execute('create table session_part (message_id text, session_id text, ordinal int, type text, call_id text, time_created int, time_updated int, data text)')
c.execute('create table session_inbox (id text, session_id text, type text, payload text, delivery text, enqueued_seq int, time_created int)')
c.execute('insert into session_v2 values (?,?,?,?,?,?,?,?,?)', ('ses_bbbbbbbbbb', None, '/w', 'Parts', None, 100, 900, 800, 40))
def msg(id, typ, seq, cr, up, d):
    c.execute('insert into session_message values (?,?,?,?,?,?,?)', (id, 'ses_bbbbbbbbbb', typ, seq, cr, up, json.dumps(d)))
def part(mid, n, cr, up, d):
    c.execute('insert into session_part values (?,?,?,?,?,?,?,?)', (mid, 'ses_bbbbbbbbbb', n, d['type'], d.get('id'), cr, up, json.dumps(d)))
msg('msg_b0000000001', 'user', 1, 110, 111, {'time': {'created': 110}, 'text': 'hello', 'files': [], 'agents': []})
msg('msg_b0000000002', 'assistant', 2, 120, 130, {'time': {'created': 120, 'completed': 129}, 'model': {'id': 'old-model'}, 'finish': 'stop',
    'content': [{'type': 'text', 'text': 'old answer'}]})
msg('msg_b0000000003', 'user', 3, 140, 141, {'time': {'created': 140}, 'text': 'read it', 'files': [], 'agents': []})
msg('msg_b0000000004', 'assistant', 4, 150, 200, {'time': {'created': 150, 'completed': 199}, 'model': {'id': 'gemini-4-neon', 'providerID': 'google-ai-plan', 'variant': 'high'},
    'agent': 'build', 'finish': 'stop', 'content': [], 'tokens': {'input': 100, 'output': 5, 'reasoning': 19}})
part('msg_b0000000004', 0, 151, 152, {'type': 'reasoning', 'text': 'Look first.', 'native': {}})
part('msg_b0000000004', 1, 153, 160, {'type': 'tool', 'id': 'call_1', 'name': 'read', 'executed': False, 'native': {},
    'state': {'status': 'completed', 'input': {'path': 'CLAUDE.md'}, 'content': [{'type': 'text', 'text': '1: # Rules'}]}})
part('msg_b0000000004', 2, 161, 190, {'type': 'text', 'text': 'OK-OPENCODE'})
c.commit()
`
	if out, err := exec.Command("python3", "-c", script, db).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return db
}

// ocV25Exec runs a statement against the database (rows written as
// OpenCode goes on).
func ocV25Exec(t *testing.T, db, stmt string) {
	script := `import sqlite3, sys
c = sqlite3.connect(sys.argv[1]); c.execute(sys.argv[2]); c.commit()
`
	if out, err := exec.Command("python3", "-c", script, db, stmt).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

// ocCursor: where a look left off (its last "cur" line's u).
func ocCursor(t *testing.T, out []byte) int64 {
	var u int64 = -1
	for _, l := range strings.Split(string(out), "\n") {
		var r struct {
			K string
			U int64
		}
		if json.Unmarshal([]byte(l), &r) == nil && r.K == "cur" {
			u = r.U
		}
	}
	if u < 0 {
		t.Fatalf("no cursor in %s", out)
	}
	return u
}

// OpenCode 2.5's answer read from its parts (its message's content empty:
// it was shown blank, 12-10), and an old answer's content still read.
func TestOpenCode25ReadsParts(t *testing.T) {
	db := ocV25DB(t)
	p := convo.NewOpenCode()
	out := ocV2Run(t, db, "tail", "100")
	p.Feed(ocFeedRows(out))
	got := strings.Join(ocSaid(p), "\n")
	want := strings.Join([]string{
		"user: text:hello",
		"assistant: text:old answer",
		"user: text:read it",
		"assistant: thinking:Look first., Read(CLAUDE.md), text:OK-OPENCODE",
	}, "\n")
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if m := p.Meta(); m.Model != "google-ai-plan/gemini-4-neon" && m.Model != "gemini-4-neon" {
		t.Errorf("model %+v", m)
	}
	// (Its message written at 200, its parts before: the cursor at 200.)
	if u := ocCursor(t, out); u != 200 {
		t.Fatalf("cursor %d, want 200", u)
	}
}

// A part written after its message was (streamed text growing, a tool
// finishing) is read on the next look although the message row itself
// was not written again.
func TestOpenCode25PartWrittenAfterMessage(t *testing.T) {
	db := ocV25DB(t)
	p := convo.NewOpenCode()
	out := ocV2Run(t, db, "tail", "100")
	p.Feed(ocFeedRows(out))
	cur := ocCursor(t, out)
	ocV25Exec(t, db, `update session_part set data = '{"type":"text","text":"OK-OPENCODE, and more"}', time_updated = 300 where message_id = 'msg_b0000000004' and ordinal = 2`)
	ocV25Exec(t, db, `insert into session_part values ('msg_b0000000004', 'ses_bbbbbbbbbb', 3, 'text', null, 301, 301, '{"type":"text","text":" Done."}')`)
	out = ocV2Run(t, db, "since", strconv.FormatInt(cur, 10), "0", "")
	p.Feed(ocFeedRows(out))
	last := ocSaid(p)
	if len(last) != 4 || last[3] != "assistant: thinking:Look first., Read(CLAUDE.md), text:OK-OPENCODE, and more, text: Done." {
		t.Fatalf("after the parts were written: %q", last)
	}
	if u := ocCursor(t, out); u != 301 {
		t.Fatalf("cursor %d, want 301", u)
	}
	// (Nothing written since: nothing read again.)
	out = ocV2Run(t, db, "since", "302", "0", "")
	if rows := strings.TrimSpace(string(ocFeedRows(out))); strings.Contains(rows, `"k":"m"`) {
		t.Fatalf("read again with nothing written: %s", rows)
	}
}

// OpenCode 2.5.1 on plain tmux hosts: screen + DB-row combinations determine
// whether a running tool is waiting for user approval/input or actively
// running, while 1.x and 2.2.x stay unchanged.
func TestOpenCode25TmuxWaitCombinations(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	makeV25ToolDB := func(busy bool, part map[string]any) string {
		t.Helper()
		db := filepath.Join(t.TempDir(), "opencode.db")
		script := `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
a = json.loads(sys.argv[2])
c.execute('create table session_v2 (id text, parent_id text, directory text, title text, revert text, time_created int, time_updated int, time_idle int, time_busy int)')
c.execute('create table session_message (id text, session_id text, type text, seq int, time_created int, time_updated int, data text)')
c.execute('create table session_part (message_id text, session_id text, ordinal int, type text, call_id text, time_created int, time_updated int, data text)')
c.execute('create table session_inbox (id text, session_id text, type text, payload text, delivery text, enqueued_seq int, time_created int)')
c.execute('insert into session_v2 values (?,?,?,?,?,?,?,?,?)', ('ses_bbbbbbbbbb', None, '/w', 'Wait test', None, 100, 900, 50 if a['busy'] else 800, 700 if a['busy'] else 40))
c.execute('insert into session_message values (?,?,?,?,?,?,?)', ('msg_b0000000001', 'ses_bbbbbbbbbb', 'user', 1, 110, 111, json.dumps({'time': {'created': 110}, 'text': 'run it', 'files': [], 'agents': []})))
c.execute('insert into session_message values (?,?,?,?,?,?,?)', ('msg_b0000000002', 'ses_bbbbbbbbbb', 'assistant', 2, 120, 125, json.dumps({'time': {'created': 120}, 'model': {'id': 'm1'}, 'agent': 'build', 'content': []})))
if a['part'] is not None:
    p = a['part']
    c.execute('insert into session_part values (?,?,?,?,?,?,?,?)', ('msg_b0000000002', 'ses_bbbbbbbbbb', 0, p['type'], p.get('id'), 121, 125, json.dumps(p)))
c.commit()
`
		arg, _ := json.Marshal(map[string]any{"busy": busy, "part": part})
		if out, err := exec.Command("python3", "-c", script, db, string(arg)).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return db
	}

	permScreen := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ touch perm-probe\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	ansiPermScreen := "  ┃\n  ┃  \x1b[33m△ Permission required\x1b[0m\n  ┃\n  ┃  $ touch perm-probe\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	askScreen := "  ┃  Which one should it be?\n  ┃  1. Red\n  ┃  2. Blue\n  ┃  3. Type your own answer\n  ┃\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃                                   ~/proj\n"
	normalBusyScreen := "  ┃  $ sleep 30\n  ┃\n\n\n  ┃\n  ┃\n  ┃\n  ┃  Build · Mock One Mock\n  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀\n   ⬝⬝■■■■■■ esc interrupt          1.0K (1%)  ctrl+p commands\n"
	draftScreen := "  ┃\n  ┃  half typed\n  ┃\n  ┃  Build · Mock One Mock\n  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀\n  ~/proj\n"

	runningShell := map[string]any{
		"type": "tool", "id": "call_shell_1", "name": "shell",
		"state": map[string]any{
			"status": "running",
			"input":  map[string]any{"command": "touch perm-probe", "description": "Needs permission"},
		},
	}
	completedShell := map[string]any{
		"type": "tool", "id": "call_shell_1", "name": "shell",
		"state": map[string]any{
			"status":   "completed",
			"input":    map[string]any{"command": "touch perm-probe", "description": "Needs permission"},
			"metadata": map[string]any{"output": "", "exit": 0},
		},
	}
	runningQuestion := map[string]any{
		"type": "tool", "id": "call_q_1", "name": "question",
		"state": map[string]any{
			"status": "running",
			"input": map[string]any{
				"questions": []any{
					map[string]any{
						"question": "Which one should it be?",
						"header":   "Pick",
						"options": []any{
							map[string]any{"label": "Red", "description": "the first"},
							map[string]any{"label": "Blue", "description": "the second"},
						},
					},
				},
			},
		},
	}

	// 1. Running shell + asking permission screen => waiting:permission prompt.
	pShell := convo.NewOpenCode()
	pShell.Feed(ocFeedRows(ocV2Run(t, makeV25ToolDB(true, runningShell), "tail", "100")))
	if pShell.Status() != "busy" {
		t.Fatalf("running shell DB status = %q, want busy", pShell.Status())
	}
	if open := pShell.OpenTool(); open == nil || open.Name != "Bash" || open.Detail != "touch perm-probe" || open.Done {
		t.Fatalf("running shell open tool = %+v", open)
	}
	if got := ocWaitStatus(pShell, pShell.Status(), func() bool { return ocScreenAsks(permScreen) }); got != "waiting:permission prompt" {
		t.Fatalf("running shell + asking screen = %q, want waiting:permission prompt", got)
	}
	if got := ocWaitStatus(pShell, pShell.Status(), func() bool { return ocScreenAsks(ansiPermScreen) }); got != "waiting:permission prompt" {
		t.Fatalf("running shell + ANSI asking screen = %q, want waiting:permission prompt", got)
	}

	// 2. Running shell + normal busy screen (input box present) => stays running ("").
	if got := ocWaitStatus(pShell, pShell.Status(), func() bool { return ocScreenAsks(normalBusyScreen) }); got != "" {
		t.Fatalf("running shell + normal screen = %q, want empty (keep busy)", got)
	}
	if got := ocWaitStatus(pShell, pShell.Status(), func() bool { return ocScreenAsks(draftScreen) }); got != "" {
		t.Fatalf("running shell + draft screen = %q, want empty (keep busy)", got)
	}

	// 3. Running question + asking screen => waiting:input needed AND question text + options populated.
	pAsk := convo.NewOpenCode()
	pAsk.Feed(ocFeedRows(ocV2Run(t, makeV25ToolDB(true, runningQuestion), "tail", "100")))
	openAsk := pAsk.OpenTool()
	if openAsk == nil || openAsk.Name != "AskUserQuestion" || openAsk.Done || openAsk.Detail != "Which one should it be?" {
		t.Fatalf("running question open tool = %+v", openAsk)
	}
	if len(openAsk.Asks) != 1 || openAsk.Asks[0].Question != "Which one should it be?" || openAsk.Asks[0].Header != "Pick" || len(openAsk.Asks[0].Options) != 2 || openAsk.Asks[0].Options[0].Label != "Red" || openAsk.Asks[0].Options[1].Label != "Blue" {
		t.Fatalf("running question asks = %+v", openAsk.Asks)
	}
	if got := ocWaitStatus(pAsk, pAsk.Status(), func() bool { return ocScreenAsks(askScreen) }); got != "waiting:input needed" {
		t.Fatalf("running question + asking screen = %q, want waiting:input needed", got)
	}

	// 4. Completed shell + asking screen => no open tool, not waiting.
	pDone := convo.NewOpenCode()
	pDone.Feed(ocFeedRows(ocV2Run(t, makeV25ToolDB(true, completedShell), "tail", "100")))
	if got := ocWaitStatus(pDone, pDone.Status(), func() bool { return ocScreenAsks(permScreen) }); got != "" {
		t.Fatalf("completed shell + asking screen = %q, want empty", got)
	}

	// 5. OpenCode 2.2.x (v20_24: no session_part / no open tool while busy) + asking screen => waiting:permission prompt (mounts A+ read-only card).
	p22 := convo.NewOpenCode()
	p22.Feed(ocFeedRows(ocV2Run(t, ocV2DB(t, ocV2Talk[:1], nil, true, ""), "tail", "100")))
	if got := ocWaitStatus(p22, p22.Status(), func() bool { return ocScreenAsks(permScreen) }); got != "waiting:permission prompt" {
		t.Fatalf("2.2.x busy + asking screen = %q, want waiting:permission prompt", got)
	}
	if got := ocWaitStatus(p22, p22.Status(), func() bool { return ocScreenAsks(normalBusyScreen) }); got != "" {
		t.Fatalf("2.2.x busy + normal screen = %q, want empty", got)
	}

	// 6. OpenCode 1.x (!IsV2(), running bash tool) + asking screen => unchanged ("").
	p1 := convo.NewOpenCode()
	p1.Feed([]byte(
		`{"k":"s","title":"V1"}` + "\n" +
			`{"k":"m","id":"msg_1","c":10,"u":10,"d":"{\"role\":\"assistant\",\"time\":{\"created\":10}}"}` + "\n" +
			`{"k":"p","id":"prt_1","m":"msg_1","c":11,"u":11,"d":"{\"type\":\"tool\",\"tool\":\"bash\",\"callID\":\"x\",\"state\":{\"status\":\"running\",\"input\":{\"command\":\"touch perm-probe\"}}}"}` + "\n",
	))
	if got := ocWaitStatus(p1, p1.Status(), func() bool { return ocScreenAsks(permScreen) }); got != "" {
		t.Fatalf("1.x running bash + asking screen = %q, want empty (unchanged)", got)
	}
}

func TestOpenCodeWaitCacheAndPressed(t *testing.T) {
	now := time.Now()
	who := "%0\x00123\x00456\x00ses_bbbbbbbbbb"
	st := &convoState{
		ocWaitAt:  now.Add(-500 * time.Millisecond),
		ocWaitFor: who,
		ocWait:    true,
	}
	// Fresh within TTL and after last press -> cached true.
	if w, ok := st.ocWaitKept(who, now.Add(-2*time.Second), now); !ok || !w {
		t.Fatalf("fresh cache: waits=%v ok=%v, want true true", w, ok)
	}
	// Key pressed after ocWaitAt -> immediately invalidated.
	if _, ok := st.ocWaitKept(who, now.Add(-100*time.Millisecond), now); ok {
		t.Fatal("expected cache invalidation after key press")
	}
	// Past TTL -> expired.
	if _, ok := st.ocWaitKept(who, time.Time{}, now.Add(convoTitleTTL)); ok {
		t.Fatal("expected cache expiry after convoTitleTTL")
	}
	// Different process identity -> miss.
	if _, ok := st.ocWaitKept("%1\x00123\x00456\x00ses_bbbbbbbbbb", time.Time{}, now); ok {
		t.Fatal("expected cache miss for different who")
	}
	// Failure backoff kept within convoTitleBackoff, expires after.
	stFail := &convoState{
		ocWaitAt:     now.Add(-5 * time.Second),
		ocWaitFor:    who,
		ocWait:       false,
		ocWaitFail:   true,
		ocWaitFailAt: now.Add(-3 * time.Second),
	}
	if w, ok := stFail.ocWaitKept(who, time.Time{}, now); !ok || w {
		t.Fatalf("backoff cache: waits=%v ok=%v, want false true", w, ok)
	}
	if _, ok := stFail.ocWaitKept(who, time.Time{}, now.Add(convoTitleBackoff)); ok {
		t.Fatal("expected failure backoff expiry")
	}
}
