package web

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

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
