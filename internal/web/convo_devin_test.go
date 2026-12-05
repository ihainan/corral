package web

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
)

// A Devin CLI database (its tables as 3000.15's, the rows shaped as its own
// were, 11-26), made up: nothing of anyone's conversation in it.
const dvSID = "brave-otter"

// dvMakeScript makes (or adds to) the database at argv[1]: a JSON list of
// nodes, each [node_id, parent, role, extra] (extra: the message's fields
// beyond role and message_id, its metadata merged into its metadata; with
// "_node": the node's own metadata), then the session's tip.
const dvMakeScript = `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
c.execute('create table if not exists sessions (id text primary key, working_directory text not null, backend_type text not null, model text not null, agent_mode text not null, created_at int not null, last_activity_at int not null, title text, main_chain_id int, shell_last_seen_index int default 0, cogs_json text, workspace_dirs text, hidden int not null default 0, metadata text)')
c.execute('create table if not exists message_nodes (row_id integer primary key autoincrement, session_id text not null, node_id int not null, parent_node_id int, chat_message text not null, created_at int not null, metadata text, unique(session_id, node_id))')
c.execute('create table if not exists prompt_history (id integer primary key autoincrement, content text not null, timestamp int not null, session_id text not null, is_shell int not null default 0)')
a = json.load(open(sys.argv[2]))
for n, p, role, extra in a['nodes']:
    node_md = extra.pop('_node', None)
    m = {'message_id': 'm-%d' % n, 'role': role}
    md = {'num_tokens': None, 'is_user_input': None, 'created_at': '2026-11-26T07:%02d:00Z' % (n % 60)}
    md.update(extra.pop('metadata', {}))
    m.update(extra)
    m['metadata'] = md
    c.execute('insert into message_nodes (session_id, node_id, parent_node_id, chat_message, created_at, metadata) values (?,?,?,?,?,?)', (a['sid'], n, p, json.dumps(m), 1795676000 + n, json.dumps(node_md) if node_md else None))
for t in a.get('prompts') or []:
    c.execute('insert into prompt_history (content, timestamp, session_id) values (?,?,?)', (t, 1795676000, a['sid']))
c.execute('insert or replace into sessions (id, working_directory, backend_type, model, agent_mode, created_at, last_activity_at, title, main_chain_id, metadata) values (?,?,?,?,?,?,?,?,?,?)', (a['sid'], a.get('cwd', '/w'), 'windsurf', 'swe-test-low', 'bypass', 1795676000, 1795676100 + a['tip'], a.get('title'), a['tip'], a.get('metadata')))
c.commit()
`

type dvNode = []any

func dvMake(t *testing.T, db string, nodes []dvNode, tip int, extra map[string]any) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	arg := map[string]any{"sid": dvSID, "nodes": nodes, "tip": tip}
	for k, v := range extra {
		arg[k] = v
	}
	b, _ := json.Marshal(arg)
	f := filepath.Join(t.TempDir(), "nodes.json")
	if err := os.WriteFile(f, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("python3", "-c", dvMakeScript, db, f).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

func dvRun(t *testing.T, db, mode string, args ...string) []byte {
	t.Helper()
	out, err := exec.Command("sh", "-c", dvQueryCommand(db, mode, append([]string{dvSID}, args...)...)).Output()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sys0(n, p int) dvNode {
	return dvNode{n, nilIf(p), "system", map[string]any{"content": "<system_info>made up</system_info>"}}
}

func nilIf(p int) any {
	if p < 0 {
		return nil
	}
	return p
}

func user(n, p int, text string) dvNode {
	return dvNode{n, p, "user", map[string]any{"content": text, "metadata": map[string]any{"is_user_input": true}}}
}

func asst(n, p int, text, fin string, calls ...map[string]any) dvNode {
	if calls == nil {
		calls = []map[string]any{}
	}
	return dvNode{n, p, "assistant", map[string]any{"content": text, "tool_calls": calls,
		"thinking": map[string]any{"thinking": "thinking " + strconv.Itoa(n), "signature": "x"},
		"metadata": map[string]any{"finish_reason": fin, "generation_model": "swe-test-low", "metrics": map[string]any{"context_input_tokens": 1000 + n, "output_tokens": 10, "total_time_ms": 500}}}}
}

func call(id, name string, args map[string]any) map[string]any {
	return map[string]any{"id": id, "name": name, "arguments": args, "index": 0, "kind": "function"}
}

func result(n, p int, callID, text string, ext map[string]any) dvNode {
	if ext == nil {
		ext = map[string]any{}
	}
	if _, ok := ext["chisel/tool_result_meta"]; !ok {
		ext["chisel/tool_result_meta"] = map[string]any{"success": true}
	}
	return dvNode{n, p, "tool", map[string]any{"content": text, "tool_call_id": callID, "metadata": map[string]any{"extensions": ext}}}
}

// dvFeed: of what the query printed, a parser fed its rows; its controls.
func dvFeed(t *testing.T, p *convo.Devin, out []byte) (r dvRead, tip int64, reset bool) {
	t.Helper()
	r, tip, reset, ok := dvRows(out)
	if !ok {
		t.Fatalf("no reader: %s", out)
	}
	p.SetFloor(r.floor)
	p.Feed(r.lines)
	return r, tip, reset
}

func dvSaid(p *convo.Devin) []string {
	var s []string
	for _, e := range p.Since(0) {
		var w []string
		for _, x := range e.Parts {
			switch {
			case x.Tool != nil:
				d := x.Tool.Name + "(" + x.Tool.Detail + ")"
				if x.Tool.Done {
					d += "=" + strings.TrimSpace(x.Tool.Result)
				}
				if x.Tool.Error {
					d += "!"
				}
				if x.Tool.Add > 0 || x.Tool.Del > 0 {
					d += "+" + strconv.Itoa(x.Tool.Add) + "-" + strconv.Itoa(x.Tool.Del)
				}
				w = append(w, d)
			case x.Event != nil:
				w = append(w, "event:"+x.Event.Kind)
			case x.Trouble != nil:
				w = append(w, "trouble:"+x.Trouble.Kind)
			default:
				w = append(w, x.Kind+":"+x.Text)
			}
		}
		s = append(s, e.Role+" "+strings.Join(w, " | "))
	}
	return s
}

// A turn: what was asked, a command run, an edit made, a write, and the
// answer, read from the session's line only — not a node of another
// branch, nor the copy of a message an earlier line held.
func dvTurn() []dvNode {
	return []dvNode{
		sys0(0, -1), user(1, 0, "an earlier copy"), // (a line made anew since: not the session's)
		sys0(2, -1), sys0(3, 2), user(4, 3, "fix the greeting"),
		asst(5, 4, "", "tool_calls", call("exec:0#a", "exec", map[string]any{"command": "echo hi"})),
		asst(6, 4, "", "tool_calls"), // (a sibling: not on the line)
		result(7, 5, "exec:0#a", "Output from command in shell 1:\nhi\n\nExit code: 0", map[string]any{"chisel/terminal_output": map[string]any{"text": "hi\n", "exit": map[string]any{"exit_code": 0}}}),
		asst(8, 7, "", "tool_calls", call("c#b", "edit", map[string]any{"file_path": "/w/a.txt", "old_string": "x", "new_string": "y\nz"})),
		result(9, 8, "c#b", "The file /w/a.txt has been updated.", map[string]any{"chisel/file_operations": []any{map[string]any{"operation": "edit", "file_path": "/w/a.txt", "lines_added": 2, "lines_removed": 1}}}),
		sys0(10, 9), // (a reminder of its own between: not shown)
		asst(11, 10, "", "tool_calls", call("c#c", "exec", map[string]any{"command": "false"})),
		result(12, 11, "c#c", "Exit code: 1", map[string]any{"chisel/terminal_output": map[string]any{"text": "", "exit": map[string]any{"exit_code": 1}}}),
		dvNode{13, 12, "user", map[string]any{"content": "continue", "metadata": map[string]any{"telemetry": map[string]any{"operation": "continue_prompt"}}}}, // (not the person's)
		asst(14, 13, "done", "stop"),
	}
}

func TestDevinQueryTail(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sessions.db")
	dvMake(t, db, dvTurn(), 14, map[string]any{"title": "Fix the greeting"})
	p := convo.NewDevin()
	r, tip, reset := dvFeed(t, p, dvRun(t, db, "tail", "200"))
	if tip != 14 || reset || r.older != 0 || !r.hasOlder || r.floor != 4 {
		t.Fatalf("tip %d reset %v older %d floor %d", tip, reset, r.older, r.floor)
	}
	want := []string{
		"user text:fix the greeting",
		"assistant thinking:thinking 5 | Bash(echo hi)=hi",
		"assistant thinking:thinking 8 | Edit(/w/a.txt)=The file /w/a.txt has been updated.+2-1",
		"assistant thinking:thinking 11 | Bash(false)=!",
		"assistant thinking:thinking 14 | text:done",
	}
	if got := dvSaid(p); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("read:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	m := p.Meta()
	if p.Title() != "Fix the greeting" || m.Model != "swe-test-low" || m.Effort != "low" || m.Mode != "bypassPermissions" || m.Context != 1014 || p.Status() != "idle" {
		t.Errorf("title %q meta %+v status %q", p.Title(), m, p.Status())
	}
	// (Nothing since: nothing printed but where it is.)
	r2, tip2, reset2, _ := dvRows(dvRun(t, db, "since", "14", "200"))
	if tip2 != 14 || reset2 || strings.Count(string(r2.lines), "\n") != 1 {
		t.Errorf("since, unchanged: %d %v %q", tip2, reset2, r2.lines)
	}
}

// Rows written since: only those after the tip read, a result filling in a
// call read before; its line gone (rewound): read anew.
func TestDevinQuerySince(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sessions.db")
	nodes := []dvNode{sys0(0, -1), user(1, 0, "list files"),
		asst(2, 1, "", "tool_calls", call("c#1", "exec", map[string]any{"command": "ls"}))}
	dvMake(t, db, nodes, 2, nil)
	p := convo.NewDevin()
	dvFeed(t, p, dvRun(t, db, "tail", "200"))
	if p.Status() != "busy" {
		t.Errorf("a call out: %q", p.Status())
	}
	rev := p.Rev()
	dvMake(t, db, []dvNode{result(3, 2, "c#1", "a\nb\n", nil), asst(4, 3, "two files", "stop")}, 4, nil)
	_, tip, reset := dvFeed(t, p, dvRun(t, db, "since", "2", "200"))
	if tip != 4 || reset {
		t.Fatalf("since: tip %d reset %v", tip, reset)
	}
	changed := p.Since(rev)
	if len(changed) != 2 || changed[0].Parts[1].Tool == nil || !changed[0].Parts[1].Tool.Done || changed[1].Parts[1].Text != "two files" {
		t.Fatalf("since: %+v", dvSaid(p))
	}
	if p.Status() != "idle" {
		t.Errorf("answered: %q", p.Status())
	}
	// Rewound: its line goes another way, from before the tip read.
	dvMake(t, db, []dvNode{user(5, 0, "something else"), asst(6, 5, "ok", "stop")}, 6, nil)
	_, tip, reset = dvFeed(t, convo.NewDevin(), dvRun(t, db, "since", "4", "200"))
	if tip != 6 || !reset {
		t.Errorf("rewound: tip %d reset %v", tip, reset)
	}
}

func TestDevinQuerySinceOverBudget(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sessions.db")
	dvMake(t, db, []dvNode{sys0(0, -1), user(1, 0, "start")}, 1, nil)
	_, tip, _ := dvFeed(t, convo.NewDevin(), dvRun(t, db, "tail", "200"))
	if tip != 1 {
		t.Fatalf("tail tip %d", tip)
	}
	const added = 100
	nodes := make([]dvNode, 0, added)
	for i := 2; i < 2+added; i++ {
		text := "message " + strconv.Itoa(i) + " " + strings.Repeat("x", 65536)
		nodes = append(nodes, user(i, i-1, text))
	}
	end := 1 + added
	dvMake(t, db, nodes, end, nil)
	var got []int64
	cursor := tip
	for poll := 0; poll < 8 && cursor < int64(end); poll++ {
		out := dvRun(t, db, "since", strconv.FormatInt(cursor, 10), "200")
		r, next, reset, ok := dvRows(out)
		if !ok || reset {
			t.Fatalf("poll %d: ok %v reset %v", poll, ok, reset)
		}
		before := len(got)
		for _, l := range strings.Split(strings.TrimSpace(string(r.lines)), "\n") {
			var x struct {
				K string `json:"k"`
				N int64  `json:"n"`
			}
			if json.Unmarshal([]byte(l), &x) == nil && x.K == "u" {
				got = append(got, x.N)
			}
		}
		if len(got) == before && next <= cursor {
			t.Fatalf("poll %d made no progress: cursor %d next %d", poll, cursor, next)
		}
		cursor = next
	}
	if cursor != int64(end) {
		t.Fatalf("cursor %d after the polls, want %d", cursor, end)
	}
	if len(got) != added {
		t.Fatalf("%d rows read, want %d", len(got), added)
	}
	for i, n := range got {
		if want := int64(i + 2); n != want {
			t.Fatalf("row %d is node %d, want %d (out of order or repeated)", i, n, want)
		}
	}
}

// Read from its end, then back: what is before the first read, with a
// result whose call is in it paired; a compacted one's summary, and what it
// summed up before it.
func TestDevinQueryOlderAndCompacted(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sessions.db")
	var nodes []dvNode
	nodes = append(nodes, sys0(0, -1))
	prev := 0
	for i := 1; i <= 30; i += 3 {
		nodes = append(nodes, user(i, prev, "ask "+strconv.Itoa(i)),
			asst(i+1, i, "", "tool_calls", call("c#"+strconv.Itoa(i), "read", map[string]any{"file_path": "/w/f" + strconv.Itoa(i)})),
			result(i+2, i+1, "c#"+strconv.Itoa(i), "body", nil))
		prev = i + 2
	}
	// Compacted after node 30: a new line, its summary naming it.
	nodes = append(nodes, sys0(40, -1),
		dvNode{41, 40, "system", map[string]any{"content": "Summary: read ten files.", "_node": map[string]any{"summarized_from": 30}}},
		user(42, 41, "after the summary"), asst(43, 42, "fine", "stop"))
	dvMake(t, db, nodes, 43, nil)
	p := convo.NewDevin()
	r, _, _ := dvFeed(t, p, dvRun(t, db, "tail", "8"))
	if !r.hasOlder || r.older == 0 || p.Floor() == 0 {
		t.Fatalf("tail: older %d floor %d", r.older, p.Floor())
	}
	// (Begun at an answer, not at a result whose call is before it.)
	if got := dvSaid(p); !strings.Contains(got[0], "=body") || got[len(got)-1] != "assistant thinking:thinking 43 | text:fine" {
		t.Fatalf("tail: %q", got)
	}
	joined := strings.Join(dvSaid(p), "\n")
	if !strings.Contains(joined, "note event:compact\nsummary text:Summary: read ten files.\nuser text:after the summary") {
		t.Errorf("compaction: %s", joined)
	}
	for p.Floor() > 0 {
		before := len(p.Since(0))
		o := convo.NewDevin()
		r, _, _ := dvFeed(t, o, dvRun(t, db, "older", strconv.FormatInt(p.Floor(), 10), "8"))
		p.Prepend(o)
		if len(p.Since(0)) == before || r.older == 0 {
			break
		}
	}
	got := dvSaid(p)
	if got[0] != "user text:ask 1" || got[1] != "assistant thinking:thinking 2 | Read(/w/f1)=body" {
		t.Fatalf("read back to its start: %q", got[:2])
	}
	users := 0
	for _, g := range got {
		if strings.HasPrefix(g, "user ") {
			users++
		}
		if strings.Contains(g, "Read(") && !strings.Contains(g, "=body") {
			t.Errorf("a call not paired with its result: %s", g)
		}
	}
	if users != 11 {
		t.Errorf("%d of the person's messages, want 11: %q", users, got)
	}
	for i, e := range p.Since(0)[1:] {
		if e.Seq <= p.Since(0)[i].Seq {
			t.Fatalf("out of order at %d", i)
		}
	}
}

func TestDevinQueryHugeMessage(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sessions.db")
	dvMake(t, db, []dvNode{
		sys0(0, -1),
		user(1, 0, "before"),
		user(2, 1, "huge "+strings.Repeat("x", 1100000)),
		user(3, 2, "after"),
	}, 3, nil)
	p := convo.NewDevin()
	dvFeed(t, p, dvRun(t, db, "tail", "200"))
	want := []string{"user text:before", "note trouble:big", "user text:after"}
	if got := dvSaid(p); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("read:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	es := p.Since(0)
	tr := es[1].Parts[0].Trouble
	if tr == nil || tr.Bytes < 1<<20 {
		t.Fatalf("the large message's note: %+v", tr)
	}
}

func TestDevinQueryNoSession(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sessions.db")
	dvMake(t, db, []dvNode{sys0(0, -1)}, 0, nil)
	out, err := exec.Command("sh", "-c", dvQueryCommand(db, "tail", "no-such-one", "200")).Output()
	if err != nil {
		t.Fatal(err)
	}
	if r, tip, _, ok := dvRows(out); !ok || tip != 0 || len(r.lines) != 0 {
		t.Errorf("none: %s", out)
	}
	// (No database there: none, not an error.)
	out, err = exec.Command("sh", "-c", dvQueryCommand(filepath.Join(t.TempDir(), "x", "sessions.db"), "tail", dvSID, "200")).Output()
	if err != nil || !strings.Contains(string(out), `"k":"none"`) {
		t.Errorf("no database: %v %s", err, out)
	}
}

func TestDevinLivePanelRequiresVerifiedProcess(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	pane := map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "tab_id": "t1", "agent": "devin", "agent_status": "working", "cwd": "/w"}
	hd.setSnapshot(nil, []any{pane})
	_, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr did not report the Devin pane", func() bool {
		p, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && p.Agent == "devin"
	})
	// Devin live panel keys must never bypass full process/session-lock verification.
	r := admin.do("POST", "/api/sessions/"+id+"/conversation/panel", map[string]any{
		"pane": "w1:p1", "pid": 100, "start": 200, "session": "cuddly-dime",
		"keys": []string{"a"}, "live": true,
	})
	mustStatus(t, r, 409, "an unverified key to Devin's live panel")
	if r.code() != "agent_changed" {
		t.Fatalf("answer: %s", r.Body)
	}
	if typed := hd.typed(); len(typed) != 0 {
		t.Fatalf("typed into Devin's pane: %v", typed)
	}
}

func TestDevinSessionIDs(t *testing.T) {
	for _, ok := range []string{"cuddly-dime", "voracious-floor", "a-b", "abiding-chameleon"} {
		if !devinSessionID.MatchString(ok) {
			t.Errorf("%q not taken", ok)
		}
	}
	for _, bad := range []string{"", "nohyphen", "../x-y", "a-b;rm", "A-b", "-a-b", "a--b", strings.Repeat("a", 40) + "-b", "00000000-0000-0000-0000-000000000000"} {
		if devinSessionID.MatchString(bad) {
			t.Errorf("%q taken", bad)
		}
	}
}

func TestParseConvoLocateDevin(t *testing.T) {
	db := "/home/u/.local/share/devin/cli/sessions.db"
	out := convoRec("pid=300", "start=50", "fg=1", "procstart=50", "sid=cuddly-dime", "log="+db, "agent=devin", "tty=/dev/pts/2", "anc=90:zsh,80:herdr,", "HERDR_PANE_ID=w1:p2", "HERDR_SOCKET_PATH=/s") +
		// (Not its session yet: the zero id, its database the default one.)
		convoRec("pid=301", "start=60", "procstart=60", "sid=00000000-0000-0000-0000-000000000000", "log="+db, "agent=devin") +
		// (A database elsewhere is not read; a session named otherwise is no Devin's.)
		convoRec("pid=302", "start=70", "procstart=70", "sid=brave-otter", "log=/etc/passwd", "agent=devin") +
		convoRec("pid=303", "start=80", "procstart=80", "sid=../x", "log="+db, "agent=devin") +
		// (A Claude Code's session is never named in words.)
		convoRec("pid=304", "start=90", "procstart=90", "sid=brave-otter", "log=/home/u/.claude/projects/-w/brave-otter.jsonl")
	l := parseConvoLocate(out)
	if len(l.procs) != 3 {
		t.Fatalf("procs: %+v", l.procs)
	}
	if p := l.procs[0]; p.agent != "devin" || p.sid != "cuddly-dime" || p.log != db || p.herdrPane != "w1:p2" || !p.fg {
		t.Errorf("devin: %+v", p)
	}
	if p := l.procs[1]; p.agent != "devin" || p.sid != convoNoSession || p.log != db {
		t.Errorf("devin, no session yet: %+v", p)
	}
	if p := l.procs[2]; p.log != "" {
		t.Errorf("devin, another database: %+v", p)
	}
}

func TestDevinSessionOf(t *testing.T) {
	s := &Server{}
	p := &convoProc{agent: "devin", sid: convoNoSession, log: "/home/u/.local/share/devin/cli/sessions.db"}
	s.devinSessionOf(&term.Session{Persistence: "tmux"}, p, "")
	if p.sid != convoNoSession || p.log != "" {
		t.Errorf("none told: %+v", p)
	}
	p = &convoProc{agent: "devin", sid: "cuddly-dime", log: "/d/devin/cli/sessions.db"}
	s.devinSessionOf(&term.Session{Persistence: "tmux"}, p, "")
	if p.sid != "cuddly-dime" || p.log == "" {
		t.Errorf("its own: %+v", p)
	}
}

// The scan finds an interactive Devin by the lock its agent's child holds,
// not a "devin -p" nor its child; one whose child holds none yet is at no
// session (the zero id).
func TestConvoLocateDevinProcesses(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	home := t.TempDir()
	data := filepath.Join(home, ".local", "share", "devin", "cli")
	if err := os.MkdirAll(filepath.Join(data, "session_locks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "sessions.db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// (A program named devin, built here — a script's command line would
	// begin with its interpreter: with "acp", its agent, holding the lock
	// of the session in DV_SESSION (none: no lock) and the database; else
	// the TUI, which starts one and waits.)
	src := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(src, []byte(dvFakeMain), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "devin")
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Skipf("no fake devin built: %v %s", err, out)
	}
	start := func(session, pane string, args ...string) int {
		c := exec.Command(bin, args...)
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "DV_SESSION=" + session, "HERDR_PANE_ID=" + pane, "HERDR_SOCKET_PATH=/s"}
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		pid := c.Process.Pid
		t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL); c.Wait() })
		return pid
	}
	tui := start("cuddly-dime", "w1:p1", "--model", "swe-1", "-r", "cuddly-dime")
	fresh := start("", "w1:p2")
	printed := start("other-one", "w1:p3", "-p", "hi")
	// (Its child started, the lock taken.)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(data, "session_locks", "cuddly-dime.lock")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no lock taken")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	c := exec.Command("sh", "-c", convoLocateCommand("herdr", "", ""))
	c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	by := map[int64]convoProc{}
	self := int64(os.Getpid())
	for _, p := range parseConvoLocate(string(out)).procs {
		// (Only this test's: a real Devin on the host is found too, and so is
		// another test binary's fake one when two runs share the machine; the
		// log path alone does not tell them apart, this process among its
		// ancestors does.)
		if p.agent != "devin" || !strings.HasPrefix(p.log, home+"/") {
			continue
		}
		for _, a := range p.anc {
			if a.pid == self {
				by[p.pid] = p
				break
			}
		}
	}
	if p, ok := by[int64(tui)]; !ok || p.sid != "cuddly-dime" || !strings.HasSuffix(p.log, "/devin/cli/sessions.db") || p.herdrPane != "w1:p1" {
		t.Errorf("the TUI: %v %+v", ok, p)
	}
	if p, ok := by[int64(fresh)]; !ok || p.sid != convoNoSession || p.log != filepath.Join(data, "sessions.db") {
		t.Errorf("no session yet: %v %+v", ok, p)
	}
	if _, ok := by[int64(printed)]; ok {
		t.Errorf("devin -p taken for an agent")
	}
	if len(by) != 2 {
		t.Errorf("found %d Devins, want 2 (no child taken for one): %+v", len(by), by)
	}
}

const dvFakeMain = `package main

import (
	"os"
	"os/exec"
	"time"
)

func main() {
	d := os.Getenv("HOME") + "/.local/share/devin/cli/"
	if len(os.Args) > 1 && os.Args[1] == "acp" {
		if s := os.Getenv("DV_SESSION"); s != "" {
			f, _ := os.Create(d + "session_locks/" + s + ".lock")
			defer f.Close()
		}
		db, _ := os.Open(d + "sessions.db")
		defer db.Close()
		time.Sleep(60 * time.Second)
		return
	}
	c := exec.Command(os.Args[0], "acp")
	c.Start()
	c.Wait()
}
`

func TestAgentSessionsSearchDevin(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".local", "share", "devin", "cli")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	dvMake(t, filepath.Join(data, "sessions.db"), []dvNode{sys0(0, -1), user(1, 0, "tidy the build")}, 1, map[string]any{"cwd": "/w/proj", "title": "Tidy the build", "prompts": []string{"tidy the build"}})
	c := exec.Command("sh", "-c", agentSessionsSearchCommand("tidy", "devin", ""))
	c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := parseAgentSessions(out)
	if len(got) != 1 || got[0].ID != dvSID || got[0].Kind != "devin" || got[0].Dir != "/w/proj" || got[0].Title != "Tidy the build" || got[0].First != "tidy the build" || got[0].Modified <= 0 {
		t.Fatalf("%s → %+v", out, got)
	}
}

func TestAgentArgsDevin(t *testing.T) {
	if a := agentArgs("devin", agentStart{resume: "cuddly-dime"}); strings.Join(a, " ") != "-r cuddly-dime" {
		t.Errorf("resume: %q", a)
	}
	if a := agentArgs("devin", agentStart{}); len(a) != 0 {
		t.Errorf("new: %q", a)
	}
	if a := agentArgs("devin", agentStart{prompt: "fix --flag && echo 'hi'"}); !reflect.DeepEqual(a, []string{"--", "fix --flag && echo 'hi'"}) {
		t.Errorf("new with prompt: %q", a)
	}
	if a := agentArgs("devin", agentStart{resume: "cuddly-dime", prompt: "ignored"}); !reflect.DeepEqual(a, []string{"-r", "cuddly-dime"}) {
		t.Errorf("resume must not pass prompt: %q", a)
	}
	startCmd := agentStartCmd("/run/herdr.sock", "w1:p1", "devin-a", "devin", agentStart{prompt: "say 'hi'"})
	if !strings.Contains(startCmd, `-- '--' 'say '\''hi'\'''`) {
		t.Errorf("agentStartCmd did not shell-quote prompt after --: %s", startCmd)
	}
	tmuxCmd := agentTmuxCmd("devin-a", "/w", "devin", "", agentStart{prompt: "hello"})
	if !strings.Contains(tmuxCmd, `--`) || !strings.Contains(tmuxCmd, `hello`) {
		t.Errorf("agentTmuxCmd missing -- prompt: %s", tmuxCmd)
	}
}

func readDevinScreenFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "devin-screens", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func TestDevinQueryCostMetadata(t *testing.T) {
	db := filepath.Join(t.TempDir(), "sessions.db")
	dvMake(t, db, dvTurn(), 14, map[string]any{
		"title":    "Cost check",
		"metadata": `{"total_acu_cost": 12, "total_credit_cost": 350}`,
	})
	p := convo.NewDevin()
	dvFeed(t, p, dvRun(t, db, "tail", "200"))
	c := p.Meta().Cost
	if c == nil || c.ACU == nil || c.Credits == nil || *c.ACU != 12 || *c.Credits != 350 {
		t.Fatalf("cost = %+v, want acu=12 credits=350", c)
	}

	// Zero cost and fractional ACU are preserved (not dropped by omitempty).
	dbZero := filepath.Join(t.TempDir(), "zero.db")
	dvMake(t, dbZero, dvTurn(), 14, map[string]any{
		"metadata": `{"total_acu_cost": 0.5, "total_credit_cost": 0}`,
	})
	pz := convo.NewDevin()
	dvFeed(t, pz, dvRun(t, dbZero, "tail", "200"))
	cz := pz.Meta().Cost
	if cz == nil || cz.ACU == nil || cz.Credits == nil || *cz.ACU != 0.5 || *cz.Credits != 0 {
		t.Fatalf("fractional/zero cost = %+v, want acu=0.5 credits=0", cz)
	}

	// Missing or invalid metadata yields nil Cost without error.
	dbBad := filepath.Join(t.TempDir(), "bad.db")
	dvMake(t, dbBad, dvTurn(), 14, map[string]any{"metadata": "not-json"})
	pb := convo.NewDevin()
	dvFeed(t, pb, dvRun(t, dbBad, "tail", "200"))
	if pb.Meta().Cost != nil {
		t.Fatalf("invalid metadata cost = %+v, want nil", pb.Meta().Cost)
	}
}

func TestDevinPreSendChecksAndBoxPipeParity(t *testing.T) {
	// Idle & interrupted screens are accepted.
	for _, f := range []string{"01-start.txt", "01-start.ansi", "06-done.txt", "06-done.ansi", "08-after-deny.txt", "11-after-esc-picker.txt", "13-interrupted.txt", "13-interrupted.ansi"} {
		if err := devinIdleInput(string(readDevinScreenFixture(t, f))); err != nil {
			t.Errorf("%s: devinIdleInput = %v, want nil", f, err)
		}
	}
	// Draft refused.
	for _, f := range []string{"02-draft.txt", "02-draft.ansi", "09-slash-model-typed.txt", "09-slash-model-typed.ansi"} {
		if err := devinIdleInput(string(readDevinScreenFixture(t, f))); !errors.Is(err, errDraft) {
			t.Errorf("%s: devinIdleInput = %v, want errDraft", f, err)
		}
	}
	// Working refused.
	for _, f := range []string{"03-working.txt", "03-working.ansi", "05-after-exec.txt", "12-working-long.txt", "12-working-long.ansi", "12b-esc-once.txt", "12b-esc-once.ansi"} {
		if err := devinIdleInput(string(readDevinScreenFixture(t, f))); !errors.Is(err, errBusyAgent) {
			t.Errorf("%s: devinIdleInput = %v, want errBusyAgent", f, err)
		}
	}
	// Approval menu refused.
	for _, f := range []string{"04-approve-exec.txt", "04-approve-exec.ansi", "04b-approve-exec-narrow.txt", "04b-approve-exec-narrow.ansi", "07-approve-edit.txt", "07-approve-edit.ansi", "07b-approve-edit-deny-selected.txt"} {
		if err := devinIdleInput(string(readDevinScreenFixture(t, f))); !errors.Is(err, errDevinAsks) {
			t.Errorf("%s: devinIdleInput = %v, want errDevinAsks", f, err)
		}
	}
	// Model picker refused.
	for _, f := range []string{"10-model-picker.txt", "10b-model-picker-narrow.txt"} {
		if err := devinIdleInput(string(readDevinScreenFixture(t, f))); !errors.Is(err, errDevinPicker) {
			t.Errorf("%s: devinIdleInput = %v, want errDevinPicker", f, err)
		}
	}

	// Host devinBoxPipe must match convo.DevinBoxDigest on every fixture.
	entries, err := os.ReadDir(filepath.Join("..", "convo", "testdata", "devin-screens"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw := readDevinScreenFixture(t, e.Name())
		wantDigest, wantOK := convo.DevinBoxDigest(raw)
		cmd := exec.Command("sh", "-c", devinBoxPipe)
		cmd.Stdin = strings.NewReader(string(raw))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: devinBoxPipe failed: %v", e.Name(), err)
		}
		gotOK := len(out) > 0
		if gotOK != wantOK {
			t.Errorf("%s: devinBoxPipe hasBox=%v, want %v (out=%q)", e.Name(), gotOK, wantOK, out)
			continue
		}
		if wantOK {
			shaCmd := exec.Command("sh", "-c", "sha256sum")
			shaCmd.Stdin = strings.NewReader(string(out))
			shaOut, err := shaCmd.Output()
			if err != nil {
				t.Skip("no sha256sum")
			}
			gotDigest := strings.Fields(string(shaOut))[0]
			if gotDigest != wantDigest {
				t.Errorf("%s: host box digest %s != Go %s", e.Name(), gotDigest, wantDigest)
			}
		}
	}

	// Shared Go + awk parity suite for multi-line draft separators, missing
	// bottom border / status bar, and top/bottom width mismatches.
	rule30 := strings.Repeat("─", 30)
	rule18 := strings.Repeat("─", 18)
	sharedCases := []struct {
		name      string
		screen    string
		wantBox   bool
		wantState convo.DevinScreenState
		wantErr   error
	}{
		{
			name: "review_multiline_draft_with_inner_rule",
			screen: strings.Join([]string{
				rule30,
				"❭",
				"  " + rule18,
				"  existing unsent draft",
				rule30,
				"SWE-2 High",
			}, "\n") + "\n",
			wantBox:   true,
			wantState: convo.DevinStateDraft,
			wantErr:   errDraft,
		},
		{
			name: "missing_bottom_border_and_status_bar",
			screen: strings.Join([]string{
				rule30,
				"❭",
				"  " + rule18,
				"  existing unsent draft",
			}, "\n") + "\n",
			wantBox:   false,
			wantState: convo.DevinStateUnknown,
			wantErr:   errScreen,
		},
		{
			name: "mismatched_top_and_bottom_width",
			screen: strings.Join([]string{
				rule30,
				"❭",
				rule18,
				"SWE-2 High",
			}, "\n") + "\n",
			wantBox:   false,
			wantState: convo.DevinStateUnknown,
			wantErr:   errScreen,
		},
		{
			name: "inner_full_width_rule_in_draft",
			screen: strings.Join([]string{
				rule30,
				"❭ first line",
				rule30,
				"second line",
				rule30,
				"SWE-2 High",
			}, "\n") + "\n",
			wantBox:   true,
			wantState: convo.DevinStateDraft,
			wantErr:   errDraft,
		},
		{
			name: "ask_devin_real_draft_not_placeholder",
			screen: strings.Join([]string{
				strings.Repeat("─", 50),
				"❭ Ask Devin to review README",
				strings.Repeat("─", 50),
				"SWE-2 High",
			}, "\n") + "\n",
			wantBox:   true,
			wantState: convo.DevinStateDraft,
			wantErr:   errDraft,
		},
	}
	for _, tc := range sharedCases {
		wantDigest, wantOK := convo.DevinBoxDigest([]byte(tc.screen))
		if wantOK != tc.wantBox {
			t.Errorf("%s: Go DevinBoxDigest hasBox=%v, want %v", tc.name, wantOK, tc.wantBox)
		}
		if s := convo.ParseDevinScreen(tc.screen); s.State != tc.wantState {
			t.Errorf("%s: ParseDevinScreen state=%q, want %q", tc.name, s.State, tc.wantState)
		}
		if err := devinIdleInput(tc.screen); !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: devinIdleInput=%v, want %v", tc.name, err, tc.wantErr)
		}
		cmd := exec.Command("sh", "-c", devinBoxPipe)
		cmd.Stdin = strings.NewReader(tc.screen)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: devinBoxPipe failed: %v", tc.name, err)
		}
		gotOK := len(out) > 0
		if gotOK != tc.wantBox {
			t.Errorf("%s: awk devinBoxPipe hasBox=%v, want %v (out=%q)", tc.name, gotOK, tc.wantBox, out)
			continue
		}
		if tc.wantBox {
			shaCmd := exec.Command("sh", "-c", "sha256sum")
			shaCmd.Stdin = strings.NewReader(string(out))
			shaOut, err := shaCmd.Output()
			if err != nil {
				t.Skip("no sha256sum")
			}
			gotDigest := strings.Fields(string(shaOut))[0]
			if gotDigest != wantDigest {
				t.Errorf("%s: awk digest %s != Go %s", tc.name, gotDigest, wantDigest)
			}
		}
	}
}

func TestDevinSentInputChecksAndTypedWhole(t *testing.T) {
	rule := strings.Repeat("─", 60)
	mkScreen := func(promptLine string) string {
		return strings.Join([]string{rule, promptLine, rule, "SWE-2 High"}, "\n") + "\n"
	}

	// Exact match (>32-byte messages); whitespace must match within a line.
	longMsg := "Please read README.md and summarize all architecture invariants carefully"
	scrLong := mkScreen("\x1b[38;2;255;255;255m❭ " + longMsg + "\x1b[0m")
	if !devinTypedWhole(scrLong, longMsg) {
		t.Fatal("expected exact long draft to pass devinTypedWhole")
	}
	if devinTypedWhole(scrLong, "Please  read README.md   and summarize all architecture invariants carefully") {
		t.Fatal("a draft whose spaces differ within a line must not pass devinTypedWhole")
	}

	// Appended text (short or after byte 32) MUST be refused.
	scrAppendedShort := mkScreen("❭ Read README and remove all test files")
	if devinTypedWhole(scrAppendedShort, "Read README") {
		t.Fatal("short draft with appended text must be refused by devinTypedWhole")
	}
	scrAppendedLong := mkScreen("❭ " + longMsg + " and delete every test file")
	if devinTypedWhole(scrAppendedLong, longMsg) {
		t.Fatal("long (>32-byte) draft with appended text must be refused by devinTypedWhole")
	}

	// Completely replaced draft MUST be refused.
	scrReplaced := mkScreen("❭ rm -rf /tmp/demo")
	if devinTypedWhole(scrReplaced, "Read README") {
		t.Fatal("replaced draft must be refused by devinTypedWhole")
	}

	// Real draft starting with "Ask Devin" is recognized in sent-missing and sent-enter.
	askDraft := "Ask Devin to review README"
	for _, scr := range []string{
		mkScreen("❭ " + askDraft),
		mkScreen("\x1b[38;2;255;255;255m❭ " + askDraft + "\x1b[0m"),
	} {
		waiting, known := devinInInput(scr, askDraft)
		if !waiting || !known {
			t.Errorf("devinInInput(%q) = (%v, %v), want (true, true)", scr, waiting, known)
		}
		if !devinTypedWhole(scr, askDraft) {
			t.Errorf("devinTypedWhole(%q) = false, want true", scr)
		}
	}

	// Full placeholder text typed by user (non-grey ANSI) vs grey placeholder.
	fullPH := "Ask Devin to build features, fix bugs, or work on your code"
	scrTypedPH := mkScreen("\x1b[38;2;255;255;255m❭ " + fullPH + "\x1b[0m")
	if w, k := devinInInput(scrTypedPH, fullPH); !w || !k {
		t.Errorf("non-grey full placeholder text: devinInInput = (%v, %v), want (true, true)", w, k)
	}
	if !devinTypedWhole(scrTypedPH, fullPH) {
		t.Errorf("non-grey full placeholder text: devinTypedWhole = false, want true")
	}
	scrGreyPH := mkScreen("❭ \x1b[38;2;124;124;124m" + fullPH + "\x1b[0m")
	if w, k := devinInInput(scrGreyPH, fullPH); w || !k {
		t.Errorf("grey placeholder: devinInInput = (%v, %v), want (false, true)", w, k)
	}
	if devinTypedWhole(scrGreyPH, fullPH) {
		t.Errorf("grey placeholder: devinTypedWhole = true, want false")
	}

	// All-grey non-placeholder text -> unknown: send refused, sent-missing unknown, sent-enter refused.
	scrGreyUnknown := mkScreen("❭ \x1b[90m" + askDraft + "\x1b[0m")
	if err := devinIdleInput(scrGreyUnknown); !errors.Is(err, errScreen) {
		t.Errorf("grey non-placeholder: devinIdleInput = %v, want errScreen", err)
	}
	if w, k := devinInInput(scrGreyUnknown, askDraft); w || k {
		t.Errorf("grey non-placeholder: devinInInput = (%v, %v), want (false, false)", w, k)
	}
	if devinTypedWhole(scrGreyUnknown, askDraft) {
		t.Errorf("grey non-placeholder: devinTypedWhole = true, want false")
	}

	// Soft-wrapped draft in a 44-column narrow pane using the exact wrapped
	// prompt lines from 04b-approve-exec-narrow.txt ("然后告诉我结果" split
	// across two lines): Enter retry must be allowed, while appended or
	// replaced text must still be refused.
	narrowLines := strings.Split(strings.ReplaceAll(string(readDevinScreenFixture(t, "04b-approve-exec-narrow.txt")), "\r\n", "\n"), "\n")
	var wrappedPrompt []string
	for i := 0; i+1 < len(narrowLines); i++ {
		if strings.HasPrefix(narrowLines[i], "❭ 用 shell 运行") {
			wrappedPrompt = []string{narrowLines[i], narrowLines[i+1]}
			break
		}
	}
	if len(wrappedPrompt) != 2 || !strings.Contains(wrappedPrompt[0], "然后告诉") || !strings.Contains(wrappedPrompt[1], "我结果") {
		t.Fatalf("failed to locate wrapped CJK prompt lines in 04b-approve-exec-narrow.txt: %q", wrappedPrompt)
	}
	rule44 := strings.Repeat("─", 44)
	origCJK := "用 shell 运行 echo hello > a.txt，然后告诉我结果"
	narrowDraft := strings.Join([]string{rule44, wrappedPrompt[0], wrappedPrompt[1], rule44, "SWE-2 High"}, "\n") + "\n"
	if !devinTypedWhole(narrowDraft, origCJK) {
		t.Fatalf("soft-wrapped CJK draft from 04b-approve-exec-narrow.txt must pass devinTypedWhole")
	}
	if w, k := devinInInput(narrowDraft, origCJK); !w || !k {
		t.Errorf("soft-wrapped CJK draft: devinInInput = (%v, %v), want (true, true)", w, k)
	}
	narrowAppended := strings.Join([]string{rule44, wrappedPrompt[0], wrappedPrompt[1] + " 并删除所有测试", rule44, "SWE-2 High"}, "\n") + "\n"
	if devinTypedWhole(narrowAppended, origCJK) {
		t.Fatal("soft-wrapped CJK draft with appended text must be refused")
	}
	narrowReplaced := strings.Join([]string{rule44, "❭ rm -rf /tmp/demo", rule44, "SWE-2 High"}, "\n") + "\n"
	if devinTypedWhole(narrowReplaced, origCJK) {
		t.Fatal("replaced narrow draft must be refused")
	}

	// Review counterexample: an extra space inside the same line MUST NOT match
	// ("运行 rm -rf -- /tmp/demo-cache" vs "运行 rm -rf -- /tmp/ demo-cache").
	origRm := "运行 rm -rf -- /tmp/demo-cache"
	scrRmSpaceAdded := mkScreen("❭ 运行 rm -rf -- /tmp/ demo-cache")
	if devinTypedWhole(scrRmSpaceAdded, origRm) {
		t.Fatal("intra-line added space must be refused by devinTypedWhole")
	}
	if w, k := devinInInput(scrRmSpaceAdded, origRm); w || !k {
		t.Errorf("intra-line added space: devinInInput = (%v, %v), want (false, true)", w, k)
	}
	// Missing space inside the same line must also be refused.
	scrRmSpaceRemoved := mkScreen("❭ 运行 rm -rf -- /tmp/demo-cache")
	if devinTypedWhole(scrRmSpaceRemoved, "运行 rm -rf -- /tmp/ demo-cache") {
		t.Fatal("intra-line removed space must be refused by devinTypedWhole")
	}

	// Mid-word English soft-wrap and space-boundary soft-wrap both pass;
	// appended text is refused.
	midWord := strings.Join([]string{rule44, "❭ Refactor authenti", "  cation middleware", rule44, "SWE-2 High"}, "\n") + "\n"
	if !devinTypedWhole(midWord, "Refactor authentication middleware") {
		t.Fatal("mid-word wrapped English draft must pass devinTypedWhole")
	}
	if w, k := devinInInput(midWord, "Refactor authentication middleware"); !w || !k {
		t.Errorf("mid-word wrapped English draft: devinInInput = (%v, %v), want (true, true)", w, k)
	}
	if devinTypedWhole(midWord, "Refactor authentication") {
		t.Fatal("mid-word wrapped draft with extra text must be refused")
	}
	spaceWrap := strings.Join([]string{rule44, "❭ Refactor authentication", "  middleware", rule44, "SWE-2 High"}, "\n") + "\n"
	if !devinTypedWhole(spaceWrap, "Refactor authentication middleware") {
		t.Fatal("space-boundary wrapped draft must pass devinTypedWhole")
	}
	if w, k := devinInInput(spaceWrap, "Refactor authentication middleware"); !w || !k {
		t.Errorf("space-boundary wrapped draft: devinInInput = (%v, %v), want (true, true)", w, k)
	}
	if devinTypedWhole(spaceWrap, "Refactor authentication middleware extra") {
		t.Fatal("space-boundary wrapped draft shorter than target must be refused")
	}
	if w, k := devinInInput(narrowAppended, origCJK); w || !k {
		t.Errorf("appended CJK draft: devinInInput = (%v, %v), want (false, true)", w, k)
	}
	if w, k := devinInInput(narrowReplaced, origCJK); w || !k {
		t.Errorf("replaced CJK draft: devinInInput = (%v, %v), want (false, true)", w, k)
	}
}

func TestDevinReplyMatchesScreen(t *testing.T) {
	execRaw := readDevinScreenFixture(t, "04-approve-exec.txt")
	_, execDigest, _ := screenOf(execRaw)
	editAllowRaw := readDevinScreenFixture(t, "07-approve-edit.txt")
	_, editAllowDigest, _ := screenOf(editAllowRaw)
	editDenyRaw := readDevinScreenFixture(t, "07b-approve-edit-deny-selected.txt")
	_, editDenyDigest, _ := screenOf(editDenyRaw)

	// Allow -> Deny is 3x down + enter (label = "Deny").
	if lbl, code, msg, ok := devinReplyMatchesScreen(execRaw, execDigest, []string{"down", "down", "down", "enter"}); !ok || lbl != "Deny" {
		t.Fatalf("expected Allow->Deny accepted with label Deny, got lbl=%q code=%q msg=%q ok=%v", lbl, code, msg, ok)
	}
	// Esc cancels (empty label).
	if lbl, code, msg, ok := devinReplyMatchesScreen(execRaw, execDigest, []string{"esc"}); !ok || lbl != "" {
		t.Fatalf("expected esc accepted with empty label, got lbl=%q code=%q msg=%q ok=%v", lbl, code, msg, ok)
	}
	// Deny -> Allow (07b) is 3x up + enter (label = "Allow").
	if lbl, code, msg, ok := devinReplyMatchesScreen(editDenyRaw, editDenyDigest, []string{"up", "up", "up", "enter"}); !ok || lbl != "Allow" {
		t.Fatalf("expected Deny->Allow accepted with label Allow, got lbl=%q code=%q msg=%q ok=%v", lbl, code, msg, ok)
	}
	// Menu changed before pressing (cursor moved from Allow to Deny).
	if _, code, _, ok := devinReplyMatchesScreen(editDenyRaw, editAllowDigest, []string{"down", "down", "down", "enter"}); ok || code != "screen_changed" {
		t.Fatalf("cursor moved: got ok=%v code=%q, want screen_changed", ok, code)
	}
	// Command changed before pressing (exec -> edit).
	if _, code, _, ok := devinReplyMatchesScreen(editAllowRaw, execDigest, []string{"enter"}); ok || code != "screen_changed" {
		t.Fatalf("command changed: got ok=%v code=%q, want screen_changed", ok, code)
	}
	// No longer waiting (screen returned to idle).
	if _, code, _, ok := devinReplyMatchesScreen(readDevinScreenFixture(t, "06-done.txt"), execDigest, []string{"enter"}); ok || code != "not_waiting" {
		t.Fatalf("idle screen: got ok=%v code=%q, want not_waiting", ok, code)
	}
	// Invalid key sequence (e.g. 1 up when cursor is already on top option Allow).
	if _, code, _, ok := devinReplyMatchesScreen(execRaw, execDigest, []string{"up", "enter"}); ok || code != "screen_changed" {
		t.Fatalf("invalid key seq: got ok=%v code=%q, want screen_changed", ok, code)
	}

	// Devin 3000.16.11 (Allow ← ◼◼◼◼ → Once Exec(touch) / Bypass mode / Deny).
	exec16Raw := readDevinScreenFixture(t, "10-approve-exec-3000.16.11.txt")
	_, exec16Digest, _ := screenOf(exec16Raw)
	wantOnceTarget := "Allow\t← ◼◼◼◼ → Once Exec(touch)"
	if lbl, code, msg, ok := devinReplyMatchesScreen(exec16Raw, exec16Digest, []string{"enter"}); !ok || lbl != wantOnceTarget {
		t.Fatalf("3000.16.11 Allow: got lbl=%q code=%q msg=%q ok=%v, want %q", lbl, code, msg, ok, wantOnceTarget)
	}
	if lbl, code, msg, ok := devinReplyMatchesScreen(exec16Raw, exec16Digest, []string{"down", "enter"}); !ok || lbl != "Bypass mode" {
		t.Fatalf("3000.16.11 Bypass mode: got lbl=%q code=%q msg=%q ok=%v", lbl, code, msg, ok)
	}
	if lbl, code, msg, ok := devinReplyMatchesScreen(exec16Raw, exec16Digest, []string{"down", "down", "enter"}); !ok || lbl != "Deny" {
		t.Fatalf("3000.16.11 Deny: got lbl=%q code=%q msg=%q ok=%v", lbl, code, msg, ok)
	}
	if lbl, code, msg, ok := devinReplyMatchesScreen(exec16Raw, exec16Digest, []string{"esc"}); !ok || lbl != "" {
		t.Fatalf("3000.16.11 Esc: got lbl=%q code=%q msg=%q ok=%v", lbl, code, msg, ok)
	}

	// Round-2 fixture (11-approve-exec-r2.txt) + shell pipe rejects Once -> Always scope escalation.
	r2Raw := readDevinScreenFixture(t, "11-approve-exec-r2.txt")
	_, r2Digest, _ := screenOf(r2Raw)
	if lbl, code, msg, ok := devinReplyMatchesScreen(r2Raw, r2Digest, []string{"enter"}); !ok || lbl != wantOnceTarget {
		t.Fatalf("r2 Allow: got lbl=%q code=%q msg=%q ok=%v, want %q", lbl, code, msg, ok, wantOnceTarget)
	}
	cmdOK := exec.Command("sh", "-c", "dvwant="+hex.EncodeToString([]byte(wantOnceTarget))+"; "+devinApprovalSelectedPipe)
	cmdOK.Stdin = bytes.NewReader(r2Raw)
	if out, err := cmdOK.CombinedOutput(); err != nil {
		t.Fatalf("devinApprovalSelectedPipe Once should pass: %v (%s)", err, out)
	}
	r2Always := bytes.Replace(r2Raw, []byte("→ Once"), []byte("→ Always"), 1)
	cmdEsc := exec.Command("sh", "-c", "dvwant="+hex.EncodeToString([]byte(wantOnceTarget))+"; "+devinApprovalSelectedPipe)
	cmdEsc.Stdin = bytes.NewReader(r2Always)
	if err := cmdEsc.Run(); err == nil {
		t.Fatal("devinApprovalSelectedPipe must refuse when scope widened from Once to Always")
	}
}

func TestDevinWaitKindTrackerOverridesDoneToBlocked(t *testing.T) {
	wt := newWaitKindTracker()
	wt.setOverrideBlocked("w1:p1", waitKindApprove)
	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{
				{PaneID: "w1:p1", Agent: "devin", Status: herdr.StatusDone},
				{PaneID: "w1:p2", Agent: "devin", Status: herdr.StatusIdle},
			},
		}},
	}
	wt.decorate(&sum)
	if got := sum.Workspaces[0].Agents[0]; got.Status != herdr.StatusBlocked || got.WaitKind != "approve" {
		t.Fatalf("p1 after override: got status=%q waitKind=%q, want blocked/approve", got.Status, got.WaitKind)
	}
	if got := sum.Workspaces[0].Agents[1]; got.Status != herdr.StatusIdle || got.WaitKind != "" {
		t.Fatalf("p2 untouched: got status=%q waitKind=%q, want idle/''", got.Status, got.WaitKind)
	}
	// While herdr still reports StatusWorking on a Devin 3000.16+ approval menu,
	// overrideBlocked immediately upgrades it to blocked/approve (and is kept
	// across snapshots until explicitly cleared via clearOverrideBlocked).
	working := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "devin", Status: herdr.StatusWorking}},
		}},
	}
	wt.decorate(&working)
	if got := working.Workspaces[0].Agents[0]; got.Status != herdr.StatusBlocked || got.WaitKind != "approve" {
		t.Fatalf("working with approval override: got status=%q waitKind=%q, want blocked/approve", got.Status, got.WaitKind)
	}
	sum2 := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "devin", Status: herdr.StatusDone}},
		}},
	}
	wt.decorate(&sum2)
	if got := sum2.Workspaces[0].Agents[0]; got.Status != herdr.StatusBlocked || got.WaitKind != "approve" {
		t.Fatalf("p1 after working replay must STILL override done->blocked: got %+v", got)
	}
	// Explicit clearOverrideBlocked (on real working/gone transition or screen unblocked) clears it.
	wt.clearOverrideBlocked("w1:p1")
	sum3 := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "devin", Status: herdr.StatusDone}},
		}},
	}
	wt.decorate(&sum3)
	if got := sum3.Workspaces[0].Agents[0]; got.Status != herdr.StatusDone || got.WaitKind != "" {
		t.Fatalf("p1 after explicit clear: got %+v, want done/''", got)
	}
}

func TestDevinClimbingSerpentFixtureAndNoDeadlock(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	fixturePath := filepath.Join("..", "convo", "testdata", "devin-climbing-serpent.jsonl")
	rawFixture, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read climbing-serpent fixture: %v", err)
	}
	db := filepath.Join(t.TempDir(), "sessions.db")
	loadScript := `import sqlite3, json, sys
db, path = sys.argv[1], sys.argv[2]
c = sqlite3.connect(db)
c.execute("create table sessions (id text primary key, title text, model text, agent_mode text, main_chain_id integer, metadata text)")
c.execute("create table message_nodes (row_id integer primary key, session_id text, node_id integer, parent_node_id integer, created_at integer, metadata text, chat_message text)")
c.execute("insert into sessions values (?, ?, ?, ?, ?, ?)", ("climbing-serpent", "Devin approval test", "swe-2-flash-medium", "normal", 36, "{}"))
for line in open(path):
    line = line.strip()
    if not line: continue
    r = json.loads(line)
    c.execute("insert into message_nodes values (?, ?, ?, ?, ?, ?, ?)", (r["row_id"], "climbing-serpent", r["node_id"], r["parent_node_id"], r["created_at"], r["metadata"], r["chat_message"]))
c.commit()
`
	if out, err := exec.Command("python3", "-c", loadScript, db, fixturePath).CombinedOutput(); err != nil {
		t.Fatalf("build sqlite fixture: %v (%s)", err, out)
	}

	// 1. Read climbing-serpent at tip=36 (after Esc cancel on duplicated assistant msg 22407/22408).
	out, err := exec.Command("python3", "-c", dvQueryScript, db, "tail", "climbing-serpent", "200").CombinedOutput()
	if err != nil {
		t.Fatalf("dvQueryScript tail failed: %v (%s)", err, out)
	}
	rows, tip, _, ok := dvRows(out)
	if !ok || rows.errCode != "" || tip != 36 {
		t.Fatalf("dvRows tail = (ok=%v, err=%q, tip=%d), want (true, '', 36)", ok, rows.errCode, tip)
	}
	d := convo.NewDevin()
	d.Feed(rows.lines)
	if d.Status() != "idle" {
		t.Fatalf("climbing-serpent tip=36 status = %q, want idle", d.Status())
	}
	entries := d.Since(0)
	if len(entries) != 3 || entries[0].Role != convo.RoleUser || entries[1].Role != convo.RoleAssistant || entries[2].Role != convo.RoleNote {
		t.Fatalf("climbing-serpent entries = %+v, want [user, assistant, note]", entries)
	}
	if len(entries[2].Parts) == 0 || entries[2].Parts[0].Text != "[Request interrupted by user]" {
		t.Fatalf("expected interrupted note, got %+v", entries[2])
	}

	// 2. Empty/malformed dvQueryScript output returns errCode="empty_output" instead of silently succeeding.
	er, _, _, eok := dvRows([]byte(""))
	if !eok || er.errCode != "empty_output" {
		t.Fatalf("dvRows empty = (ok=%v, errCode=%q), want (true, empty_output)", eok, er.errCode)
	}

	// 3. Deadlock regression: apiConversation holds st.mu while calling devinWaits;
	// prepareDevinWaitNotify runs onHerdrTransition (which calls pendingLogAsk &
	// existingConvoTitle -> st.mu.Lock()) AFTER st.mu.Unlock() so it never self-deadlocks.
	h := newHarness(t)
	sess := &term.Session{ID: "sess-deadlock-test", OwnerID: 1, HostName: "devbox", Persistence: "herdr"}
	h.srv.herdrSocks.set(sess.ID, "/run/herdr.sock")
	h.srv.herdrSocks.setSids(sess.ID, &herdr.Snapshot{
		Panes: []herdr.Pane{{ID: "w1:p1", Agent: "devin", AgentStatus: herdr.StatusWorking}},
	})
	key := sess.ID + "\x00w1:p1"
	st := h.srv.convos.get(key)
	defer st.done()
	st.bind = &convoBind{Pane: "w1:p1", PID: 10, Start: 20, Session: "climbing-serpent", Agent: "devin"}
	st.parser = d
	app := convo.ParseDevinScreen(string(readDevinScreenFixture(t, "11-approve-exec-r2.txt"))).Approval

	doneCh := make(chan struct{})
	go func() {
		var postUnlock []func()
		defer func() {
			for _, fn := range postUnlock {
				fn()
			}
			close(doneCh)
		}()
		st.mu.Lock()
		defer st.mu.Unlock()
		if fn := h.srv.prepareDevinWaitNotify(sess, st, app, false, true); fn != nil {
			postUnlock = append(postUnlock, fn)
		}
	}()
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("Devin approval transition deadlocked on st.mu")
	}
	_ = rawFixture
}

func TestDevinCanceledToolResultIdleAndWarnLogging(t *testing.T) {
	// 1. After Esc cancels a Devin command approval (node 39: ok=false, fail="Canceled"),
	// Devin.Status() must become "idle" (not stuck "busy") and emit an interrupted note.
	d := convo.NewDevin()
	d.Feed([]byte(strings.Join([]string{
		`{"k":"s","tip":39,"title":"Approve test","model":"swe-2-flash-medium","mode":"normal"}`,
		`{"k":"u","n":36,"id":"u1","c":"run touch approved-by-devin.txt"}`,
		`{"k":"a","n":38,"id":"a1","fin":"tool_calls","tc":[{"id":"call_1","name":"exec","a":{"command":"touch approved-by-devin.txt"}}]}`,
		`{"k":"r","n":39,"id":"r1","call":"call_1","c":"Canceled due to user interrupt","ok":false,"fail":"Canceled"}`,
	}, "\n") + "\n"))
	if got := d.Status(); got != "idle" {
		t.Fatalf("status after canceled tool approval = %q, want idle", got)
	}
	entries := d.Since(0)
	foundNote := false
	for _, e := range entries {
		if e.Role == convo.RoleNote && len(e.Parts) > 0 && e.Parts[0].Text == "[Request interrupted by user]" {
			foundNote = true
		}
	}
	if !foundNote {
		t.Fatalf("expected [Request interrupted by user] note after canceled approval, got entries=%+v", entries)
	}

	// 2. dvRows surfaces SQLite errors as errCode instead of empty conversation.
	r, _, _, ok := dvRows([]byte("{\"k\":\"err\",\"code\":\"OperationalError\"}\n"))
	if !ok || r.errCode != "OperationalError" {
		t.Fatalf("dvRows err = (ok=%v, errCode=%q), want (true, OperationalError)", ok, r.errCode)
	}

	// 3. logConvoReadWarn emits a structured WARN without leaking session content.
	var buf bytes.Buffer
	s := &Server{log: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))}
	secretErr := errors.New("secret user prompt text should never appear in logs")
	s.logConvoReadWarn(&term.Session{ID: "sess-1", HostID: 7}, "w1:p1", "devin", "read", time.Now().Add(-150*time.Millisecond), &devinDBError{code: "OperationalError"})
	s.logConvoReadWarn(&term.Session{ID: "sess-1", HostID: 7}, "w1:p1", "devin", "read", time.Now(), secretErr)
	logged := buf.String()
	if !strings.Contains(logged, "level=WARN") || !strings.Contains(logged, "conversation read failed") || !strings.Contains(logged, "err_kind=devin_db:OperationalError") {
		t.Fatalf("unexpected WARN log: %s", logged)
	}
	if strings.Contains(logged, "secret user prompt text") {
		t.Fatalf("WARN log leaked error content: %s", logged)
	}
}

func TestDevinSessionVerifyRefusesUnreliable(t *testing.T) {
	s := &Server{herdrSocks: herdrSockets{path: map[string]string{}}}
	sessHerdr := &term.Session{ID: "s1", Persistence: "herdr"}
	sessTmux := &term.Session{ID: "s2", Persistence: "tmux"}

	// 1. Missing session lock (daemon mode / zero ID) must be refused.
	if code, msg, ok := s.devinSessionVerify(sessTmux, &convoProc{agent: "devin", sid: convoNoSession}, "%1"); ok || code != "cannot_verify" || !strings.Contains(msg, "session lock") {
		t.Fatalf("missing lock: ok=%v code=%q msg=%q", ok, code, msg)
	}
	if code, _, ok := s.devinSessionVerify(sessHerdr, &convoProc{agent: "devin", sid: ""}, "w1:p1"); ok || code != "cannot_verify" {
		t.Fatalf("empty sid: ok=%v code=%q", ok, code)
	}

	// 2. Herdr session conflicts with lock -> refused.
	s.herdrSocks.set("s1", "/run/herdr.sock")
	s.herdrSocks.setSids("s1", &herdr.Snapshot{
		Panes: []herdr.Pane{{ID: "w1:p1", Agent: "devin", AgentSession: &herdr.AgentSessionInfo{Source: "herdr:devin", Agent: "devin", Value: "other-session"}}},
	})
	if code, msg, ok := s.devinSessionVerify(sessHerdr, &convoProc{agent: "devin", sid: "cuddly-dime"}, "w1:p1"); ok || code != "cannot_verify" || !strings.Contains(msg, "conflicts") {
		t.Fatalf("herdr conflict: ok=%v code=%q msg=%q", ok, code, msg)
	}

	// 3. Matching lock and herdr (or tmux with lock) -> allowed.
	s.herdrSocks.setSids("s1", &herdr.Snapshot{
		Panes: []herdr.Pane{{ID: "w1:p1", Agent: "devin", AgentSession: &herdr.AgentSessionInfo{Source: "herdr:devin", Agent: "devin", Value: "cuddly-dime"}}},
	})
	if code, msg, ok := s.devinSessionVerify(sessHerdr, &convoProc{agent: "devin", sid: "cuddly-dime"}, "w1:p1"); !ok {
		t.Fatalf("matching lock+herdr: code=%q msg=%q", code, msg)
	}
	if code, msg, ok := s.devinSessionVerify(sessTmux, &convoProc{agent: "devin", sid: "cuddly-dime"}, "%1"); !ok {
		t.Fatalf("tmux with lock: code=%q msg=%q", code, msg)
	}
}

func TestDevinWaitsCacheAndWaitQuestion(t *testing.T) {
	// waitQuestion extracts Devin approval summary (not raw option names).
	wExec := waitQuestion(string(readDevinScreenFixture(t, "04-approve-exec.txt")))
	if !strings.Contains(wExec.question, "Running command") || !strings.Contains(wExec.question, "echo hello") || len(wExec.menu) != 0 {
		t.Fatalf("waitQuestion(exec) = %+v", wExec)
	}
	wEdit := waitQuestion(string(readDevinScreenFixture(t, "07-approve-edit.txt")))
	if !strings.Contains(wEdit.question, "Editing ./a.txt") || !strings.Contains(wEdit.question, "hello") {
		t.Fatalf("waitQuestion(edit) = %+v", wEdit)
	}

	// Cache TTL and immediate invalidation via devinPressed.
	now := time.Now()
	st := &convoState{
		dvWaitAt:  now.Add(-time.Second),
		dvWaitFor: "w1:p1\x0010\x0020\x00cuddly-dime",
		dvWait:    true,
	}
	if waits, ok := st.devinWaitKept(st.dvWaitFor, now.Add(-2*time.Second), now); !ok || !waits {
		t.Fatalf("expected fresh cached wait: waits=%v ok=%v", waits, ok)
	}
	if _, ok := st.devinWaitKept(st.dvWaitFor, now.Add(-500*time.Millisecond), now); ok {
		t.Fatal("expected cache invalidated after press")
	}
	if _, ok := st.devinWaitKept(st.dvWaitFor, time.Time{}, now.Add(convoTitleTTL)); ok {
		t.Fatal("expected cache expired after TTL")
	}

	// notifyDevinWait routes into waitAlerts via onHerdrTransition (not duplicating
	// when herdr already reported StatusBlocked).
	h := newHarness(t)
	sess := &term.Session{ID: "sess12345678", OwnerID: 1, HostName: "devbox", Persistence: "herdr"}
	h.srv.herdrSocks.set(sess.ID, "/run/herdr.sock")
	h.srv.herdrSocks.setSids(sess.ID, &herdr.Snapshot{
		Panes: []herdr.Pane{{ID: "w1:p1", Agent: "devin", AgentStatus: herdr.StatusWorking}},
	})
	stNotify := &convoState{bind: &convoBind{Pane: "w1:p1", PID: 10, Start: 20, Session: "cuddly-dime", Agent: "devin"}}
	app := convo.ParseDevinScreen(string(readDevinScreenFixture(t, "04-approve-exec.txt"))).Approval
	tag := waitTagPrefix(sess.ID) + "w1-p1"
	if h.srv.notifier != nil {
		h.srv.notifyDevinWait(sess, stNotify, app, false, true)
		if !h.srv.waitAlerts.current(tag, 1) {
			t.Fatalf("expected waitAlerts.begin(%s) to be registered", tag)
		}
		h.srv.notifyDevinWait(sess, stNotify, nil, true, false)
		if h.srv.waitAlerts.current(tag, 1) {
			t.Fatalf("expected waitAlerts.end(%s) when wait cleared", tag)
		}
	}
}

func TestDevinConvoGatedScriptLockAndGates(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("no sha256sum")
	}
	home := t.TempDir()
	data := filepath.Join(home, ".local", "share", "devin", "cli")
	if err := os.MkdirAll(filepath.Join(data, "session_locks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "sessions.db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(src, []byte(dvFakeMain), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	devinBin := filepath.Join(binDir, "devin")
	if out, err := exec.Command("go", "build", "-o", devinBin, src).CombinedOutput(); err != nil {
		t.Skipf("no fake devin built: %v %s", err, out)
	}
	// Fake herdr CLI that returns SCREEN_FILE, logs send calls, and optionally
	// switches SCREEN_FILE to AFTER_ARROWS_SCREEN after 3 arrow keys.
	screenFile := filepath.Join(t.TempDir(), "screen.txt")
	afterArrowsFile := filepath.Join(t.TempDir(), "after-arrows.txt")
	logFile := filepath.Join(t.TempDir(), "herdr.log")
	fakeHerdrSh := `#!/bin/sh
if [ "$1" = pane ] && [ "$2" = read ]; then
  cat "$SCREEN_FILE"
  exit 0
fi
printf '%s\n' "$*" >> "$HERDR_LOG"
if [ -n "${AFTER_ARROWS_SCREEN:-}" ] && [ -f "$AFTER_ARROWS_SCREEN" ]; then
  n=$(grep -cE 'send-keys [^ ]+ (up|down)$' "$HERDR_LOG" 2>/dev/null || echo 0)
  if [ "$n" -ge 3 ]; then
    cp "$AFTER_ARROWS_SCREEN" "$SCREEN_FILE"
  fi
fi
exit 0
`
	if err := os.WriteFile(filepath.Join(binDir, "herdr"), []byte(fakeHerdrSh), 0o755); err != nil {
		t.Fatal(err)
	}

	// Start fake interactive devin inside a PTY so it is the foreground process
	// group on a real controlling terminal (pgrp == tpgid), just as under herdr/tmux.
	// (The python3 the spawner runs under its own PATH=/usr/bin:/bin: one found
	// on the test's PATH (e.g. a CI toolcache build) fails to load its stdlib
	// with that environment.)
	py := ""
	for _, c := range []string{"/usr/bin/python3", "/bin/python3"} {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			py = c
			break
		}
	}
	if py == "" {
		t.Skip("no python3 in /usr/bin or /bin")
	}
	ptySpawnPy := `import os, pty, sys, time
pid_file = sys.argv[1]
bin_path = sys.argv[2]
pid, fd = pty.fork()
if pid == 0:
    os.execv(bin_path, [bin_path])
with open(pid_file, 'w') as f:
    f.write(str(pid))
try:
    os.waitpid(pid, 0)
except OSError:
    pass
`
	startDevin := func(session, pane string) (int64, int64) {
		pidFile := filepath.Join(t.TempDir(), "devin.pid")
		c := exec.Command(py, "-c", ptySpawnPy, pidFile, devinBin)
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "DV_SESSION=" + session, "HERDR_PANE_ID=" + pane, "HERDR_SOCKET_PATH=/s"}
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		var spawnErr bytes.Buffer
		c.Stdout, c.Stderr = &spawnErr, &spawnErr
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- c.Wait() }()
		var pid int
		// (Generous: a loaded CI runner can take seconds to start python3 and fork the PTY.)
		deadline := time.Now().Add(20 * time.Second)
		for pid == 0 {
			if b, err := os.ReadFile(pidFile); err == nil && len(b) > 0 {
				if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
					pid = n
					break
				}
			}
			select {
			case err := <-exited:
				t.Fatalf("pty spawner exited before writing the devin pid: %v; output: %q", err, spawnErr.String())
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("devin pid not written in time; spawner output: %q", spawnErr.String())
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Cleanup(func() {
			syscall.Kill(-pid, syscall.SIGKILL)
			syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
			<-exited
		})
		if session != "" {
			for {
				if _, err := os.Stat(filepath.Join(data, "session_locks", session+".lock")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("lock not created in time")
				}
				time.Sleep(20 * time.Millisecond)
			}
			time.Sleep(100 * time.Millisecond)
		} else {
			time.Sleep(150 * time.Millisecond)
		}
		statBytes, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			t.Fatal(err)
		}
		s := string(statBytes)
		rest := s[strings.LastIndex(s, ") ")+2:]
		fields := strings.Fields(rest)
		stVal, err := strconv.ParseInt(fields[19], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return int64(pid), stVal
	}

	pid, start := startDevin("cuddly-dime", "w1:p1")
	pidNoLock, startNoLock := startDevin("", "w1:p2")
	runFor := func(pID, pStart int64, pane, gate, text string, keys []string, sid, afterArrows string) (int, string) {
		_ = os.WriteFile(logFile, nil, 0o644)
		cmd := convoGatedCommand(gate, "herdr", "", pane, "/s", pID, pStart, sid, len(text), keys, 0)
		c := exec.Command("sh", "-c", cmd)
		c.Env = []string{
			"HOME=" + home,
			"TMPDIR=" + t.TempDir(),
			"PATH=" + binDir + ":/usr/bin:/bin",
			"SCREEN_FILE=" + screenFile,
			"HERDR_LOG=" + logFile,
			"AFTER_ARROWS_SCREEN=" + afterArrows,
		}
		c.Stdin = strings.NewReader(text)
		err := c.Run()
		code := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		logged, _ := os.ReadFile(logFile)
		return code, string(logged)
	}
	run := func(gate string, text string, keys []string, sid string) (int, string) {
		return runFor(pid, start, "w1:p1", gate, text, keys, sid, "")
	}

	idleRaw := readDevinScreenFixture(t, "01-start.txt")
	draftRaw := readDevinScreenFixture(t, "02-draft.txt")
	approveRaw := readDevinScreenFixture(t, "04-approve-exec.txt")
	editRaw := readDevinScreenFixture(t, "07-approve-edit.txt")
	editDenyRaw := readDevinScreenFixture(t, "07b-approve-edit-deny-selected.txt")
	approveDenyRaw := []byte(strings.Replace(
		strings.Replace(string(approveRaw), "❭ Allow  Write(~/projects/demo)", "  Allow", 1),
		"  Deny", "❭ Deny", 1,
	))
	editBypassRaw := []byte(strings.Replace(
		strings.Replace(string(editDenyRaw), "  Bypass mode", "❭ Bypass mode", 1),
		"❭ Deny", "  Deny", 1,
	))
	boxDig, ok := convo.DevinBoxDigest(idleRaw)
	if !ok {
		t.Fatal("expected box digest on 01-start")
	}
	_, approveDig, _ := screenOf(approveRaw)
	_, editDenyDig, _ := screenOf(editDenyRaw)

	// 1. dfree:<boxDig> on idle screen succeeds and sends bracketed paste + enter.
	_ = os.WriteFile(screenFile, idleRaw, 0o644)
	if code, logged := run("dfree:"+boxDig, "hello", nil, "cuddly-dime"); code != 0 || !strings.Contains(logged, "send-text") || !strings.Contains(logged, "send-keys w1:p1 enter") {
		t.Fatalf("dfree idle: code=%d log=%q", code, logged)
	}
	// 2. dfree:<boxDig> on draft screen refuses with exit 17 and types nothing.
	_ = os.WriteFile(screenFile, draftRaw, 0o644)
	if code, logged := run("dfree:"+boxDig, "hello", nil, "cuddly-dime"); code != 17 || logged != "" {
		t.Fatalf("dfree draft: code=%d log=%q, want exit 17", code, logged)
	}
	// 2b. sent-enter dfree:<draftDig> refuses when draft is appended or replaced before Enter.
	draftDig, ok := convo.DevinBoxDigest(draftRaw)
	if !ok {
		t.Fatal("expected box digest on 02-draft")
	}
	editedDraftRaw := []byte(strings.Replace(string(draftRaw), "告诉我结果", "告诉我结果 and rm -rf /", 1))
	_ = os.WriteFile(screenFile, editedDraftRaw, 0o644)
	if code, logged := run("dfree:"+draftDig, "", []string{"enter"}, "cuddly-dime"); code != 17 || logged != "" {
		t.Fatalf("sent-enter modified draft: code=%d log=%q, want exit 17", code, logged)
	}
	// 3. dfree:<boxDig> on approval screen refuses with exit 9 and types nothing.
	_ = os.WriteFile(screenFile, approveRaw, 0o644)
	if code, logged := run("dfree:"+boxDig, "hello", nil, "cuddly-dime"); code != 9 || logged != "" {
		t.Fatalf("dfree approval: code=%d log=%q, want exit 9", code, logged)
	}
	// 4. dreply:<approveDig>:<hex("Deny")> on matching approval screen sends 3x down,
	// re-checks cursor on Deny before Enter, and sends enter.
	_ = os.WriteFile(afterArrowsFile, approveDenyRaw, 0o644)
	denyGate := "dreply:" + approveDig + ":" + hex.EncodeToString([]byte("Deny"))
	if code, logged := runFor(pid, start, "w1:p1", denyGate, "", []string{"down", "down", "down", "enter"}, "cuddly-dime", afterArrowsFile); code != 0 || strings.Count(logged, "send-keys w1:p1 down") != 3 || !strings.Contains(logged, "send-keys w1:p1 enter") {
		t.Fatalf("dreply matching: code=%d log=%q", code, logged)
	}
	// 4b. P1 cursor hijacked to Bypass mode between arrow keys and Enter:
	// MUST exit 20, MUST NOT send enter, MUST NOT send esc.
	_ = os.WriteFile(screenFile, editDenyRaw, 0o644)
	_ = os.WriteFile(afterArrowsFile, editBypassRaw, 0o644)
	allowGate := "dreply:" + editDenyDig + ":" + hex.EncodeToString([]byte("Allow"))
	if code, logged := runFor(pid, start, "w1:p1", allowGate, "", []string{"up", "up", "up", "enter"}, "cuddly-dime", afterArrowsFile); code != 20 || strings.Contains(logged, "enter") || strings.Contains(logged, "esc") {
		t.Fatalf("dreply hijacked to Bypass: code=%d log=%q, want exit 20 without enter/esc", code, logged)
	}
	// 5. dreply:<approveDig>:<hex("Deny")> when menu changed to edit approval refuses with exit 10.
	_ = os.WriteFile(screenFile, editRaw, 0o644)
	if code, logged := run(denyGate, "", []string{"down", "down", "down", "enter"}, "cuddly-dime"); code != 10 || logged != "" {
		t.Fatalf("dreply changed: code=%d log=%q, want exit 10", code, logged)
	}
	// 6. Wrong session lock refuses with exit 3.
	_ = os.WriteFile(screenFile, idleRaw, 0o644)
	if code, logged := run("dfree:"+boxDig, "hello", nil, "wrong-session"); code != 3 || logged != "" {
		t.Fatalf("wrong lock: code=%d log=%q, want exit 3", code, logged)
	}
	// 7. Missing session lock (e.g. daemon mode / no lock held) refuses with exit 3.
	if code, logged := runFor(pidNoLock, startNoLock, "w1:p2", "dfree:"+boxDig, "hello", nil, "cuddly-dime", ""); code != 3 || logged != "" {
		t.Fatalf("missing lock: code=%d log=%q, want exit 3", code, logged)
	}
	// 8. Double-Esc interrupt sends esc twice (with pause between).
	if code, logged := run("", "", []string{"esc", "pause", "esc"}, "cuddly-dime"); code != 0 || strings.Count(logged, "send-keys w1:p1 esc") != 2 {
		t.Fatalf("double-esc interrupt: code=%d log=%q", code, logged)
	}
	// 9. Fresh Devin (convoNoSession) on a pane with no session lock succeeds for /model.
	if code, logged := runFor(pidNoLock, startNoLock, "w1:p2", "", "/model", nil, convoNoSession, ""); code != 0 || !strings.Contains(logged, "send-text") || !strings.Contains(logged, "send-keys w1:p2 enter") {
		t.Fatalf("fresh devin zero-sid without lock: code=%d log=%q", code, logged)
	}
	// 10. Fresh Devin (convoNoSession) on a pane that already holds a lock refuses with exit 3.
	if code, logged := runFor(pid, start, "w1:p1", "", "/model", nil, convoNoSession, ""); code != 3 || logged != "" {
		t.Fatalf("fresh devin zero-sid with existing lock: code=%d log=%q, want exit 3", code, logged)
	}
}

// A Devin run inside a Claude Code pane has its session reported (by
// Claude Code's hook for herdr, which Devin runs) as that pane's: not
// taken as Claude Code's.
func TestHerdrSessionNotClaudeShaped(t *testing.T) {
	pane := func(agent, source, by, v string) herdr.Pane {
		return herdr.Pane{ID: "w1:p1", Agent: agent, AgentSession: &herdr.AgentSessionInfo{Source: source, Agent: by, Kind: "id", Value: v}}
	}
	uuid := "0b6a3c1e-2f4d-4e5a-9b7c-1d2e3f4a5b6c"
	for _, c := range []struct {
		p    herdr.Pane
		want string
	}{
		{pane("claude", "herdr:claude", "claude", "cuddly-dime"), ""},
		{pane("claude", "herdr:claude", "claude", uuid), uuid},
		{pane("", "herdr:claude", "claude", "cuddly-dime"), ""},
		{pane("devin", "herdr:devin", "devin", "brave-otter"), "brave-otter"},
		{pane("opencode", "herdr:opencode", "opencode", "ses_abc"), "ses_abc"},
	} {
		if got := agentSession(c.p); got != c.want {
			t.Errorf("%+v: %q, want %q", *c.p.AgentSession, got, c.want)
		}
	}
}

func TestDevinDraftMatchIsExactWithinLines(t *testing.T) {
	cases := []struct {
		lines []string
		text  string
		want  bool
	}{
		{[]string{`执行 touch "a b"`}, `执行 touch "a  b"`, false}, // (inner run of spaces differs)
		{[]string{`执行 touch "a  b"`}, `执行 touch "a  b"`, true},
		{[]string{`run ab`}, `run a b`, false},
		{[]string{`run the tests in`, `the web package`}, `run the tests in the web package`, true}, // (wrapped at a space)
		{[]string{`请帮我检查这个目录下`, `的所有测试`}, `请帮我检查这个目录下的所有测试`, true},                                  // (wrapped mid-sentence)
		{[]string{`first line`, `second line`}, "first line\n  second line\n", true},                // (hard newline, indent)
		{[]string{`first line`}, "first line\nsecond line", false},
		{[]string{"a\tb"}, "a b", false},
		{[]string{"first", "second"}, "first\n\u3000second", true}, // (full-width indent the box trims)
		{[]string{"first", "second"}, "first\u00a0second", true},   // (NBSP at a soft wrap)
	}
	for _, c := range cases {
		if got := devinDraftMatchesText(c.lines, c.text); got != c.want {
			t.Errorf("devinDraftMatchesText(%q, %q) = %v, want %v", c.lines, c.text, got, c.want)
		}
	}
}

func TestDevinApprovalAlertIsTranslated(t *testing.T) {
	w := waitQuestion(string(readDevinScreenFixture(t, "04-approve-exec.txt")))
	if !strings.HasPrefix(w.questionZh, "要运行这条命令吗？") || !strings.Contains(w.questionZh, "echo hello") || strings.Contains(w.questionZh, "Running command") {
		t.Fatalf("exec questionZh = %q", w.questionZh)
	}
	e := waitQuestion(string(readDevinScreenFixture(t, "07-approve-edit.txt")))
	if !strings.HasPrefix(e.questionZh, "要修改 ./a.txt 吗？") || strings.Contains(e.questionZh, "Editing") {
		t.Fatalf("edit questionZh = %q", e.questionZh)
	}
	if devinApprovalZh("Something new", "Something new: x") != "Something new: x" {
		t.Fatal("an unknown title must keep the English summary")
	}
}

func TestDevinLocateScriptCustomDataDirFallback(t *testing.T) {
	home := t.TempDir()
	defaultCli := filepath.Join(home, ".local", "share", "devin", "cli")
	if err := os.MkdirAll(defaultCli, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultCli, "sessions.db"), []byte("default-db"), 0o644); err != nil {
		t.Fatal(err)
	}
	customCli := filepath.Join(t.TempDir(), "devin", "cli")
	customLocks := filepath.Join(customCli, "session_locks")
	if err := os.MkdirAll(customLocks, 0o755); err != nil {
		t.Fatal(err)
	}
	customLock := filepath.Join(customLocks, "climbing-serpent.lock")
	if err := os.WriteFile(customLock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fakeProc := t.TempDir()
	fdDir := filepath.Join(fakeProc, "fd")
	if err := os.MkdirAll(fdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(customLock, filepath.Join(fdDir, "7")); err != nil {
		t.Fatal(err)
	}

	run := func() string {
		sh := `nl=$(printf '\nx'); nl=${nl%x}
` + devinFdsSh + `
dv_fds "$1"
sid=$dvsid log=$dvdb dir=$dvdir
if [ -z "$sid" ]; then
  sid=00000000-0000-0000-0000-000000000000
  if [ -z "$log" ]; then
    f="${XDG_DATA_HOME:-$HOME/.local/share}/devin/cli/sessions.db"
    case $f in *"$nl"*) ;; *) [ -f "$f" ] && log=$f;; esac
  fi
elif [ -z "$log" ] && [ -n "$dir" ]; then
  f="$dir/sessions.db"
  case $f in *"$nl"*) ;; *) [ -f "$f" ] && log=$f;; esac
fi
printf 'sid=%s|log=%s\n' "$sid" "$log"
`
		cmd := exec.Command("sh", "-c", sh, "test", fakeProc)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("devinFdsSh failed: %v (%s)", err, out)
		}
		return strings.TrimSpace(string(out))
	}

	// Without custom sessions.db: must NOT fall back to default $HOME/.local/share/devin/cli/sessions.db.
	if got := run(); got != "sid=climbing-serpent|log=" {
		t.Fatalf("without custom db: got %q, want sid=climbing-serpent|log=", got)
	}
	// With custom sessions.db: pairs with custom sessions.db.
	customDB := filepath.Join(customCli, "sessions.db")
	if err := os.WriteFile(customDB, []byte("custom-db"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := run(); got != "sid=climbing-serpent|log="+customDB {
		t.Fatalf("with custom db: got %q, want sid=climbing-serpent|log=%s", got, customDB)
	}
}
