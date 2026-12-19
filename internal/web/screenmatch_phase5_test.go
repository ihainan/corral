package web

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	p5OCPermPlain = "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ touch perm-probe\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	p5OCAskScreen = "  ┃  Which color should we pick?\n  ┃  ❯ 1. Red\n  ┃    2. Blue\n  ┃    3. Type your own answer\n  ┃\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃                                   ~/proj\n"
)

func p5OCPermAnsi(selected string) string {
	return strings.Replace(p5OCPermPlain, selected, "\x1b[7m"+selected+"\x1b[0m", 1)
}

func p5ExecSQL(t *testing.T, db, py string, args ...string) {
	t.Helper()
	cmdArgs := append([]string{"-c", py, db}, args...)
	if out, err := exec.Command("python3", cmdArgs...).CombinedOutput(); err != nil {
		t.Fatalf("python3 sqlite helper failed: %v\n%s", err, string(out))
	}
}

func p5MakeOCV25DB(t *testing.T, sid string, parts []map[string]any, revertJSON string) string {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	db := filepath.Join(t.TempDir(), "opencode.db")
	partsJSON, err := json.Marshal(parts)
	if err != nil {
		t.Fatal(err)
	}
	py := `import sqlite3, sys, json
db, sid, parts_s, rev = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
c = sqlite3.connect(db)
c.execute('create table session_v2 (id text, parent_id text, directory text, title text, revert text, time_created int, time_updated int, time_idle int, time_busy int)')
c.execute('create table session_message (id text, session_id text, type text, seq int, time_created int, time_updated int, data text)')
c.execute('create table session_part (message_id text, session_id text, ordinal int, type text, call_id text, time_created int, time_updated int, data text)')
c.execute('create table session_inbox (id text, session_id text, type text, payload text, delivery text, enqueued_seq int, time_created int)')
c.execute('insert into session_v2 values (?,?,?,?,?,?,?,?,?)', (sid, None, '/proj', 'Phase5', rev or None, 100, 900, 50, 700))
c.execute('insert into session_message values (?,?,?,?,?,?,?)', ('msg_p500000001', sid, 'user', 1, 110, 111, json.dumps({'time': {'created': 110}, 'text': 'run it'})))
c.execute('insert into session_message values (?,?,?,?,?,?,?)', ('msg_p500000002', sid, 'assistant', 2, 120, 125, json.dumps({'time': {'created': 120}, 'model': {'id': 'm1'}, 'agent': 'build', 'content': []})))
for idx, p in enumerate(json.loads(parts_s)):
    tu = p.pop('_time_updated', 200 + idx)
    col_cid = p.pop('_col_call_id', p.get('id'))
    c.execute('insert into session_part values (?,?,?,?,?,?,?,?)', ('msg_p500000002', sid, idx, p.get('type', 'tool'), col_cid, 121 + idx, tu, json.dumps(p)))
c.commit()
`
	p5ExecSQL(t, db, py, sid, string(partsJSON), revertJSON)
	return db
}

func p5MakeOCV1DB(t *testing.T, sid string, parts []map[string]any, revertJSON string) string {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	db := filepath.Join(t.TempDir(), "opencode.db")
	partsJSON, err := json.Marshal(parts)
	if err != nil {
		t.Fatal(err)
	}
	py := `import sqlite3, sys, json
db, sid, parts_s, rev = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
c = sqlite3.connect(db)
c.execute('create table session (id text, directory text, parent_id text, title text, revert text, time_updated int)')
c.execute('create table message (id text, session_id text, time_created int, time_updated int, data text)')
c.execute('create table part (id text, message_id text, session_id text, time_created int, time_updated int, data text)')
c.execute('insert into session values (?,?,?,?,?,?)', (sid, '/proj', None, 'Phase5 V1', rev or None, 300))
c.execute('insert into message values (?,?,?,?,?)', ('msg_v100000001', sid, 110, 111, json.dumps({'role': 'user', 'time': {'created': 110}})))
c.execute('insert into message values (?,?,?,?,?)', ('msg_v100000002', sid, 120, 125, json.dumps({'role': 'assistant', 'time': {'created': 120}})))
for idx, p in enumerate(json.loads(parts_s)):
    tu = p.pop('_time_updated', 200 + idx)
    pid = 'prt_v1000000%02d' % idx
    c.execute('insert into part values (?,?,?,?,?,?)', (pid, 'msg_v100000002', sid, 121 + idx, tu, json.dumps(p)))
c.commit()
`
	p5ExecSQL(t, db, py, sid, string(partsJSON), revertJSON)
	return db
}

func p5MakeOCV2024DB(t *testing.T, sid string) string {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	db := filepath.Join(t.TempDir(), "opencode.db")
	py := `import sqlite3, sys, json
db, sid = sys.argv[1], sys.argv[2]
c = sqlite3.connect(db)
c.execute('create table session_v2 (id text, parent_id text, directory text, title text, revert text, time_created int, time_updated int, time_idle int, time_busy int)')
c.execute('create table session_message (id text, session_id text, type text, seq int, time_created int, time_updated int, data text)')
c.execute('create table session_inbox (id text, session_id text, type text, payload text, delivery text, enqueued_seq int, time_created int)')
c.execute('insert into session_v2 values (?,?,?,?,?,?,?,?,?)', (sid, None, '/proj', 'Phase5 V22', None, 100, 900, 50, 700))
c.execute('insert into session_message values (?,?,?,?,?,?,?)', ('msg_v220000001', sid, 'assistant', 1, 120, 125, json.dumps({'time': {'created': 120}, 'content': []})))
c.commit()
`
	p5ExecSQL(t, db, py, sid)
	return db
}

type p5OCEnv struct {
	h     *harness
	admin *client
	hd    *fakeHerdr
	base  string
	id    string
	sess  *term.Session
}

func setupP5OCHerdr(
	t *testing.T,
	screenMatchV2, approvalReceipts bool,
	schema, sid, dbPath, initScreen string,
	pid, start int64,
) *p5OCEnv {
	t.Helper()
	h := newHarness(t, func(c *config.Config) {
		c.ScreenMatchV2 = screenMatchV2
		c.ApprovalReceipts = approvalReceipts
	})
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setScreen(initScreen)
	hd.setRecent(initScreen)
	hd.panes = []any{map[string]any{
		"pane_id":       "w1:p1",
		"agent":         "opencode",
		"agent_status":  "blocked",
		"terminal_id":   "term-oc-p5",
		"agent_session": map[string]any{"agent": "opencode", "value": sid},
	}}
	hd.agents = hd.panes

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if cmd == herdr.KeysCommand {
			return noHerdrConfig
		}
		if cmd == herdr.DiscoverCommand {
			return func(ch ssh.Channel) {
				b, _ := json.Marshal(map[string]any{"sessions": []any{map[string]any{"name": "default", "default": true, "running": true, "socket_path": hd.path}}})
				ch.Write(b)
				ch.CloseWrite()
				time.Sleep(20 * time.Millisecond)
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		if strings.Contains(cmd, "python3") && strings.Contains(cmd, "sqlite3") {
			return func(ch ssh.Channel) {
				out, err := exec.Command("sh", "-c", cmd).Output()
				if len(out) > 0 {
					_, _ = ch.Write(out)
				}
				ch.CloseWrite()
				if err != nil {
					ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
				} else {
					ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
				}
			}
		}
		return nil
	})
	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "oc-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "herdr",
	})
	mustStatus(t, r, 201, "create host")
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(r.json()["id"].(float64))})
	mustStatus(t, r, 201, "open herdr session")
	id := r.json()["id"].(string)
	eventually(t, "herdr session discovered", func() bool { return h.srv.herdrSocks.get(id) == hd.path })

	pane := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "opencode",
		AgentStatus:  herdr.StatusBlocked,
		TerminalID:   "term-oc-p5",
		AgentSession: &herdr.AgentSessionInfo{Agent: "opencode", Value: sid},
	}
	h.srv.herdrSocks.setServer(id, "p5-oc-"+t.Name(), 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{pane}}, time.Now()
	}, nil)

	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatal(err)
	}
	st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
	st.mu.Lock()
	st.agent = "opencode"
	st.sid = sid
	st.log = dbPath
	st.bind = &convoBind{Pane: "w1:p1", TerminalID: "term-oc-p5", PID: pid, Start: start, Session: sid, Agent: "opencode"}
	ocParser := convo.NewOpenCode()
	ocParser.Feed([]byte(`{"k":"s","title":"Phase5","busy":true,"sc":"` + schema + `"}` + "\n"))
	st.parser = ocParser
	st.mu.Unlock()

	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			probed:       true,
			scanAt:       time.Now(),
			otherFGAgent: "opencode",
			otherFGPID:   pid,
			otherFGStart: start,
		}, true
	}
	notifyTimingMu.Unlock()

	receiptConfirmMu.Lock()
	prevDelays := receiptConfirmDelays
	receiptConfirmDelays = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond}
	receiptConfirmMu.Unlock()

	t.Cleanup(func() {
		h.srv.receiptVerifyWg.Wait()
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
		receiptConfirmMu.Lock()
		receiptConfirmDelays = prevDelays
		receiptConfirmMu.Unlock()
	})

	return &p5OCEnv{
		h:     h,
		admin: admin,
		hd:    hd,
		base:  "/api/sessions/" + id + "/herdr/panes/w1:p1/",
		id:    id,
		sess:  sess,
	}
}

func TestApprovalReceiptsConfigWiredToServer(t *testing.T) {
	hOff := newHarness(t)
	if hOff.srv.approvalReceiptsOn() {
		t.Fatal("Server.approvalReceiptsOn() must default to false when CORRAL_APPROVAL_RECEIPTS is off")
	}
	hOn := newHarness(t, func(c *config.Config) {
		c.ApprovalReceipts = true
	})
	if !hOn.srv.approvalReceiptsOn() {
		t.Fatal("Server.approvalReceiptsOn() must be true when Config.ApprovalReceipts is true")
	}
}

func TestScreenMatchPhase5OpenCodeBaselineOffUnchanged(t *testing.T) {
	sid := "ses_p5off00001"
	db := p5MakeOCV25DB(t, sid, []map[string]any{
		{
			"type": "tool", "id": "call_off_1", "name": "shell",
			"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
			"_time_updated": 200,
		},
	}, "")
	env := setupP5OCHerdr(t, false, false, "v25", sid, db, p5OCPermAnsi("Allow once"), 500, 600)

	scr := env.admin.do("GET", env.base+"screen", nil)
	mustStatus(t, scr, 200, "baseline screen")
	body := scr.json()
	if _, hasInst := body["instance_id"]; hasInst {
		t.Fatalf("CORRAL_SCREEN_MATCH_V2=off must not populate OpenCode v2 instance_id: %+v", body)
	}
	if fc, _ := body["focused_choice"].(string); fc != "Allow once" {
		t.Fatalf("baseline focused_choice = %q, want Allow once", fc)
	}
	// Baseline reply works without instance_id and records no receipts.
	dig, _ := body["digest"].(string)
	rep := env.admin.do("POST", env.base+"reply", map[string]any{
		"digest": dig,
		"keys":   []string{"enter"},
		"choice": "Allow once",
	})
	mustStatus(t, rep, 200, "baseline reply")
	env.h.srv.receiptVerifyWg.Wait()
	recs, err := env.h.store.ListApprovalReceipts(context.Background(), env.id, "w1:p1", sid, 10)
	if err != nil || len(recs) != 0 {
		t.Fatalf("receipts when off = (%+v, %v), want empty", recs, err)
	}
}

func TestScreenMatchPhase5OpenCodeV25HorizontalNavigateRejectAndReceipt(t *testing.T) {
	sid := "ses_p5v2500001"
	verbatimCallID := "  call_v25_verbatim:123  "
	db := p5MakeOCV25DB(t, sid, []map[string]any{
		{
			"type": "tool", "id": verbatimCallID, "name": "shell",
			"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
			"_time_updated": 200,
		},
	}, "")
	env := setupP5OCHerdr(t, true, true, "v25", sid, db, p5OCPermAnsi("Allow once"), 510, 610)

	// 1. /screen binds verbatim call_id from SQLite and returns focused_choice.
	scr := env.admin.do("GET", env.base+"screen", nil)
	mustStatus(t, scr, 200, "v25 screen")
	sbody := scr.json()
	dig, _ := sbody["digest"].(string)
	instID, _ := sbody["instance_id"].(string)
	if instID != verbatimCallID {
		t.Fatalf("v25 screen instance_id = %q, want verbatim %q (body=%+v)", instID, verbatimCallID, sbody)
	}
	if fc, _ := sbody["focused_choice"].(string); fc != "Allow once" {
		t.Fatalf("v25 screen focused_choice = %q, want Allow once", fc)
	}

	// 2. If terminal ANSI focus shifts BEFORE nav keys are sent (Allow once -> Always allow),
	//    POST /reply with Right+Right+Enter (Reject) refuses 409 menu_changed with 0 keys!
	env.hd.setScreen(p5OCPermAnsi("Always allow"))
	rShift := env.admin.do("POST", env.base+"reply", map[string]any{
		"digest":      dig,
		"instance_id": instID,
		"keys":        []string{"right", "right", "enter"},
		"choice":      "Reject",
	})
	mustStatus(t, rShift, 409, "focus shifted before nav")
	if rShift.code() != "menu_changed" || len(env.hd.typed()) != 0 {
		t.Fatalf("shifted before nav = (%q, typed=%v), want menu_changed and 0 keys", rShift.code(), env.hd.typed())
	}

	// 3. Restore Allow once highlight, simulate OpenCode navigating on "right" and updating SQLite on "enter".
	env.hd.setScreen(p5OCPermAnsi("Allow once"))
	var mu sync.Mutex
	curIdx := 0
	labels := []string{"Allow once", "Always allow", "Reject"}
	env.hd.mu.Lock()
	env.hd.onKeys = func(ks []any) {
		mu.Lock()
		defer mu.Unlock()
		for _, k := range ks {
			ksStr, _ := k.(string)
			switch ksStr {
			case "right", "Right":
				if curIdx < len(labels)-1 {
					curIdx++
				}
				env.hd.screen = p5OCPermAnsi(labels[curIdx])
			case "left", "Left":
				if curIdx > 0 {
					curIdx--
				}
				env.hd.screen = p5OCPermAnsi(labels[curIdx])
			case "enter", "Enter":
				// Simulate OpenCode writing terminal error row with time_updated > 200.
				go func() {
					time.Sleep(15 * time.Millisecond)
					p5ExecSQL(t, db, `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
d = {'type':'tool','id':sys.argv[2],'name':'shell','state':{'status':'error','input':{'command':'touch perm-probe'},'error':'The user rejected permission to use this specific tool call.'}}
c.execute('update session_part set data = ?, time_updated = 350 where session_id = ? and ordinal = 0', (json.dumps(d), sys.argv[3]))
c.commit()`, verbatimCallID, sid)
				}()
			}
		}
	}
	env.hd.mu.Unlock()

	rOK := env.admin.do("POST", env.base+"reply", map[string]any{
		"digest":      dig,
		"instance_id": instID,
		"keys":        []string{"right", "right", "enter"},
		"choice":      "Reject",
	})
	mustStatus(t, rOK, 200, "v25 right+right+enter reject")
	env.h.srv.receiptVerifyWg.Wait()

	recs, err := env.h.store.ListApprovalReceipts(context.Background(), env.id, "w1:p1", sid, 10)
	if err != nil || len(recs) != 1 {
		t.Fatalf("v25 receipts = (%+v, %v), want 1 receipt", recs, err)
	}
	rec := recs[0]
	if rec.InstanceID != verbatimCallID || rec.EvidenceSource != store.ReceiptEvidenceLogResult ||
		rec.Verdict != store.ReceiptVerdictDenied || rec.ActorSource != store.ReceiptActorWebKey ||
		rec.UserID <= 0 || rec.Username == "" {
		t.Fatalf("unexpected v25 receipt: %+v", rec)
	}

	// Verify /approval-receipts API exposes the recorded receipt.
	listResp := env.admin.do("GET", "/api/sessions/"+env.id+"/approval-receipts?pane=w1:p1&agent_session="+sid, nil)
	mustStatus(t, listResp, 200, "list approval receipts")
	rawRecs, _ := listResp.json()["receipts"].([]any)
	if len(rawRecs) != 1 {
		t.Fatalf("API receipts len = %d, want 1 (%s)", len(rawRecs), listResp.Body)
	}
}

func TestScreenMatchPhase5OpenCodeActorAttributionRaceExternal(t *testing.T) {
	sid := "ses_p5race0001"
	callID := "call_race_1"
	db := p5MakeOCV25DB(t, sid, []map[string]any{
		{
			"type": "tool", "id": callID, "name": "shell",
			"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
			"_time_updated": 200,
		},
	}, "")
	env := setupP5OCHerdr(t, true, true, "v25", sid, db, p5OCPermAnsi("Allow once"), 520, 620)

	scr := env.admin.do("GET", env.base+"screen", nil).json()
	dig, _ := scr["digest"].(string)
	instID, _ := scr["instance_id"].(string)
	if instID != callID {
		t.Fatalf("instance_id = %q, want %q", instID, callID)
	}

	// Web clicks Allow once (intendedVerdict = "allowed"), but terminal user rejects in SQLite!
	env.hd.mu.Lock()
	env.hd.onKeys = func(ks []any) {
		go func() {
			time.Sleep(15 * time.Millisecond)
			p5ExecSQL(t, db, `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
d = {'type':'tool','id':sys.argv[2],'name':'shell','state':{'status':'error','input':{'command':'touch perm-probe'},'error':'User rejected permission'}}
c.execute('update session_part set data = ?, time_updated = 300 where session_id = ? and ordinal = 0', (json.dumps(d), sys.argv[3]))
c.commit()`, callID, sid)
		}()
	}
	env.hd.mu.Unlock()

	rep := env.admin.do("POST", env.base+"reply", map[string]any{
		"digest":      dig,
		"instance_id": instID,
		"keys":        []string{"enter"},
		"choice":      "Allow once",
	})
	mustStatus(t, rep, 200, "race reply")
	env.h.srv.receiptVerifyWg.Wait()

	recs, err := env.h.store.ListApprovalReceipts(context.Background(), env.id, "w1:p1", sid, 10)
	if err != nil || len(recs) != 1 {
		t.Fatalf("race receipts = (%+v, %v), want 1", recs, err)
	}
	rec := recs[0]
	if rec.Verdict != store.ReceiptVerdictDenied || rec.ActorSource != store.ReceiptActorExternal ||
		rec.UserID != 0 || rec.Username != "" || rec.EvidenceSource != store.ReceiptEvidenceLogResult {
		t.Fatalf("actor race receipt = %+v, want verdict=denied actor_source=external user_id=0 username=''", rec)
	}
}

func TestScreenMatchPhase5OpenCodeV1AllowAndQuestionReceipts(t *testing.T) {
	// 1. V1 bash Allow once -> verdict = "allowed".
	t.Run("v1_bash_allowed", func(t *testing.T) {
		sid := "ses_p5v1bash01"
		callID := "call_v1_bash_1"
		db := p5MakeOCV1DB(t, sid, []map[string]any{
			{
				"type": "tool", "callID": callID, "tool": "bash",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		env := setupP5OCHerdr(t, true, true, "v1", sid, db, p5OCPermAnsi("Allow once"), 530, 630)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		dig, _ := scr["digest"].(string)
		instID, _ := scr["instance_id"].(string)
		if instID != callID {
			t.Fatalf("v1 bash instance_id = %q, want %q", instID, callID)
		}
		env.hd.mu.Lock()
		env.hd.onKeys = func(ks []any) {
			go func() {
				time.Sleep(15 * time.Millisecond)
				p5ExecSQL(t, db, `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
d = {'type':'tool','callID':sys.argv[2],'tool':'bash','state':{'status':'completed','input':{'command':'touch perm-probe'},'output':'ok'}}
c.execute('update part set data = ?, time_updated = 310 where session_id = ? and id = ?', (json.dumps(d), sys.argv[3], 'prt_v100000000'))
c.commit()`, callID, sid)
			}()
		}
		env.hd.mu.Unlock()
		mustStatus(t, env.admin.do("POST", env.base+"reply", map[string]any{
			"digest":      dig,
			"instance_id": instID,
			"keys":        []string{"enter"},
			"choice":      "Allow once",
		}), 200, "v1 bash allow")
		env.h.srv.receiptVerifyWg.Wait()
		recs, err := env.h.store.ListApprovalReceipts(context.Background(), env.id, "w1:p1", sid, 10)
		if err != nil || len(recs) != 1 || recs[0].Verdict != store.ReceiptVerdictAllowed || recs[0].ActorSource != store.ReceiptActorWebKey {
			t.Fatalf("v1 bash receipts = (%+v, %v), want allowed/web_key", recs, err)
		}
	})

	// 2. V1 question numbered menu -> verdict = "answered".
	t.Run("v1_question_answered", func(t *testing.T) {
		sid := "ses_p5v1ask001"
		callID := "call_v1_q_1"
		db := p5MakeOCV1DB(t, sid, []map[string]any{
			{
				"type": "tool", "callID": callID, "tool": "question",
				"state": map[string]any{
					"status": "pending",
					"input": map[string]any{
						"questions": []any{map[string]any{"question": "Which color should we pick?"}},
					},
				},
				"_time_updated": 200,
			},
		}, "")
		env := setupP5OCHerdr(t, true, true, "v1", sid, db, p5OCAskScreen, 540, 640)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		dig, _ := scr["digest"].(string)
		instID, _ := scr["instance_id"].(string)
		if instID != callID {
			t.Fatalf("v1 question instance_id = %q, want %q (body=%+v)", instID, callID, scr)
		}
		env.hd.mu.Lock()
		env.hd.onKeys = func(ks []any) {
			go func() {
				time.Sleep(15 * time.Millisecond)
				p5ExecSQL(t, db, `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
d = {'type':'tool','callID':sys.argv[2],'tool':'question','state':{'status':'completed','input':{'questions':[{'question':'Which color should we pick?'}]},'output':'Red'}}
c.execute('update part set data = ?, time_updated = 320 where session_id = ? and id = ?', (json.dumps(d), sys.argv[3], 'prt_v100000000'))
c.commit()`, callID, sid)
			}()
		}
		env.hd.mu.Unlock()
		mustStatus(t, env.admin.do("POST", env.base+"reply", map[string]any{
			"digest":      dig,
			"instance_id": instID,
			"keys":        []string{"enter"},
			"choice":      "1. Red",
		}), 200, "v1 question answer")
		env.h.srv.receiptVerifyWg.Wait()
		recs, err := env.h.store.ListApprovalReceipts(context.Background(), env.id, "w1:p1", sid, 10)
		if err != nil || len(recs) != 1 || recs[0].Verdict != store.ReceiptVerdictAnswered || recs[0].ActorSource != store.ReceiptActorWebKey {
			t.Fatalf("v1 question receipts = (%+v, %v), want answered/web_key", recs, err)
		}
	})
}

func TestScreenMatchPhase5OpenCodeFailClosedCases(t *testing.T) {
	t.Run("v20_24_standalone_readonly", func(t *testing.T) {
		sid := "ses_p5v2200001"
		db := p5MakeOCV2024DB(t, sid)
		env := setupP5OCHerdr(t, true, true, "v20_24", sid, db, p5OCPermAnsi("Allow once"), 550, 650)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		if ro, _ := scr["approval_readonly"].(bool); !ro {
			t.Fatalf("v20_24 screen must be approval_readonly=true: %+v", scr)
		}
		dig, _ := scr["digest"].(string)
		rep := env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": "call_fake", "keys": []string{"enter"}, "choice": "Allow once",
		})
		mustStatus(t, rep, 409, "v20_24 reply refused")
		if rep.code() != errCodeApprovalTerminalOnly || len(env.hd.typed()) != 0 {
			t.Fatalf("v20_24 reply = (%q, typed=%v), want approval_terminal_only & 0 keys", rep.code(), env.hd.typed())
		}
	})

	t.Run("zero_pending_calls", func(t *testing.T) {
		sid := "ses_p5zero0001"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": "call_done_1", "name": "shell",
				"state":         map[string]any{"status": "completed", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, p5OCPermAnsi("Allow once"), 551, 651)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		if ro, _ := scr["approval_readonly"].(bool); !ro || scr["approval_readonly_reason"] != "missing_call_id" {
			t.Fatalf("0 pending screen = %+v, want approval_readonly=true reason=missing_call_id", scr)
		}
		dig, _ := scr["digest"].(string)
		rep := env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": "call_done_1", "keys": []string{"enter"}, "choice": "Allow once",
		})
		mustStatus(t, rep, 409, "0 pending reply")
		if len(env.hd.typed()) != 0 {
			t.Fatalf("0 pending sent keys: %v", env.hd.typed())
		}
	})

	t.Run("ambiguous_parallel_pending_calls", func(t *testing.T) {
		sid := "ses_p5ambig001"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": "call_ambig_1", "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
			{
				"type": "tool", "id": "call_ambig_2", "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 201,
			},
		}, "")
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, p5OCPermAnsi("Allow once"), 552, 652)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		if ro, _ := scr["approval_readonly"].(bool); !ro || scr["approval_readonly_reason"] != "ambiguous_call_id" {
			t.Fatalf("ambiguous screen = %+v, want approval_readonly=true reason=ambiguous_call_id", scr)
		}
		dig, _ := scr["digest"].(string)
		rep := env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": "call_ambig_1", "keys": []string{"enter"}, "choice": "Allow once",
		})
		mustStatus(t, rep, 409, "ambiguous reply refused")
		if rep.code() != errCodeApprovalTerminalOnly || len(env.hd.typed()) != 0 {
			t.Fatalf("ambiguous reply = (%q, typed=%v), want approval_terminal_only & 0 keys", rep.code(), env.hd.typed())
		}
	})

	t.Run("undo_reverted_part", func(t *testing.T) {
		sid := "ses_p5undo0001"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": "call_undo_1", "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, `{"messageID":"msg_p500000002"}`)
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, p5OCPermAnsi("Allow once"), 553, 653)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		if ro, _ := scr["approval_readonly"].(bool); !ro || scr["approval_readonly_reason"] != "missing_call_id" {
			t.Fatalf("reverted screen = %+v, want approval_readonly=true reason=missing_call_id", scr)
		}
		dig, _ := scr["digest"].(string)
		rep := env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": "call_undo_1", "keys": []string{"enter"}, "choice": "Allow once",
		})
		mustStatus(t, rep, 409, "reverted reply refused")
		if rep.code() != errCodeApprovalTerminalOnly || len(env.hd.typed()) != 0 {
			t.Fatalf("reverted reply = (%q, typed=%v), want approval_terminal_only & 0 keys", rep.code(), env.hd.typed())
		}
	})

	t.Run("unready_screen_plain_no_ansi_highlight", func(t *testing.T) {
		sid := "ses_p5unrdy001"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": "call_unrdy_1", "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		// Plain "[Reject]" without ANSI SGR highlight must fail CheckDialogReady.
		plainBracket := strings.Replace(p5OCPermPlain, "Reject", "[Reject]", 1)
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, plainBracket, 554, 654)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		if nr, _ := scr["screen_not_ready"].(bool); !nr {
			t.Fatalf("plain bracket screen must be screen_not_ready=true: %+v", scr)
		}
		dig, _ := scr["digest"].(string)
		rep := env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": "call_unrdy_1", "keys": []string{"enter"}, "choice": "Reject",
		})
		mustStatus(t, rep, 409, "unready reply refused")
		if rep.code() != "screen_not_ready" || len(env.hd.typed()) != 0 {
			t.Fatalf("unready reply = (%q, typed=%v), want screen_not_ready & 0 keys", rep.code(), env.hd.typed())
		}
	})

	t.Run("unready_screen_missing_footer", func(t *testing.T) {
		sid := "ses_p5noftr001"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": "call_noftr_1", "name": "question",
				"state": map[string]any{
					"status": "pending",
					"input":  map[string]any{"questions": []any{map[string]any{"question": "Which color should we pick?"}}},
				},
				"_time_updated": 200,
			},
		}, "")
		// Question menu missing key-hint footer -> CheckDialogReady("opencode", ...) must be false.
		noFooterAsk := "  ┃  Which color should we pick?\n  ┃  ❯ 1. Red\n  ┃    2. Blue\n"
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, noFooterAsk, 555, 655)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		if nr, _ := scr["screen_not_ready"].(bool); !nr {
			t.Fatalf("missing footer screen must be screen_not_ready=true: %+v", scr)
		}
		dig, _ := scr["digest"].(string)
		rep := env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": "call_noftr_1", "keys": []string{"enter"}, "choice": "1. Red",
		})
		mustStatus(t, rep, 409, "missing footer reply refused")
		if rep.code() != "screen_not_ready" || len(env.hd.typed()) != 0 {
			t.Fatalf("missing footer reply = (%q, typed=%v), want screen_not_ready & 0 keys", rep.code(), env.hd.typed())
		}
	})

	t.Run("partial_sent_when_answered_mid_navigation", func(t *testing.T) {
		sid := "ses_p5part0001"
		callID := "call_part_1"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": callID, "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, p5OCPermAnsi("Allow once"), 556, 656)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		dig, _ := scr["digest"].(string)
		instID, _ := scr["instance_id"].(string)
		if instID != callID {
			t.Fatalf("instance_id = %q, want %q", instID, callID)
		}
		// When nav keys ("right", "right") arrive, simulate terminal user answering the call in SQLite before Enter.
		env.hd.mu.Lock()
		env.hd.onKeys = func(ks []any) {
			env.hd.screen = p5OCPermAnsi("Reject")
			p5ExecSQL(t, db, `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
d = {'type':'tool','id':sys.argv[2],'name':'shell','state':{'status':'completed','input':{'command':'touch perm-probe'},'output':'done'}}
c.execute('update session_part set data = ?, time_updated = 300 where session_id = ? and ordinal = 0', (json.dumps(d), sys.argv[3]))
c.commit()`, callID, sid)
		}
		env.hd.mu.Unlock()
		rep := env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": instID, "keys": []string{"right", "right", "enter"}, "choice": "Reject",
		})
		mustStatus(t, rep, 409, "mid-navigation answered must return partial_sent")
		if rep.code() != "partial_sent" {
			t.Fatalf("mid-navigation reply = %q (%s), want partial_sent", rep.code(), rep.Body)
		}
		// Must have sent ONLY the nav keys ("right", "right"), NEVER "enter".
		for _, sent := range env.hd.typed() {
			if ks, ok := sent["keys"].([]any); ok {
				for _, k := range ks {
					if k == "enter" || k == "Enter" {
						t.Fatalf("Enter must NOT be sent after mid-navigation completion: %v", env.hd.typed())
					}
				}
			}
		}
	})
}
