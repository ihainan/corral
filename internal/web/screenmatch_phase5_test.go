package web

import (
	"context"
	"encoding/json"
	"os"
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
	ocDir := filepath.Join(t.TempDir(), "opencode")
	if err := os.MkdirAll(ocDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(ocDir, "opencode.db")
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
	ocDir := filepath.Join(t.TempDir(), "opencode")
	if err := os.MkdirAll(ocDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(ocDir, "opencode.db")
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
	ocDir := filepath.Join(t.TempDir(), "opencode")
	if err := os.MkdirAll(ocDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(ocDir, "opencode.db")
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
	hDef := newHarness(t)
	if !hDef.srv.approvalReceiptsOn() {
		t.Fatal("Server.approvalReceiptsOn() must default to true in Phase 6")
	}
	hOff := newHarness(t, func(c *config.Config) {
		c.ApprovalReceipts = false
	})
	if hOff.srv.approvalReceiptsOn() {
		t.Fatal("Server.approvalReceiptsOn() must be false when Config.ApprovalReceipts is false")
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
	mustStatus(t, scr, 200, "kill-switch screen")
	body := scr.json()
	if _, hasInst := body["instance_id"]; hasInst {
		t.Fatalf("CORRAL_SCREEN_MATCH_V2=off must not populate OpenCode v2 instance_id: %+v", body)
	}
	if ro, _ := body["approval_readonly"].(bool); !ro || body["approval_readonly_reason"] != "screen_match_v2_disabled" {
		t.Fatalf("CORRAL_SCREEN_MATCH_V2=off must fail closed to approval_readonly=true screen_match_v2_disabled: %+v", body)
	}
	// Kill-switch reply fails closed with 409 approval_terminal_only and sends 0 keys.
	dig, _ := body["digest"].(string)
	rep := env.admin.do("POST", env.base+"reply", map[string]any{
		"digest": dig,
		"keys":   []string{"enter"},
		"choice": "Allow once",
	})
	mustStatus(t, rep, 409, "kill-switch reply")
	if rep.code() != errCodeApprovalTerminalOnly {
		t.Fatalf("kill-switch reply code = %q, want %q", rep.code(), errCodeApprovalTerminalOnly)
	}
	if len(env.hd.typed()) != 0 {
		t.Fatalf("kill-switch must send 0 keys, got %v", env.hd.typed())
	}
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

func TestScreenMatchPhase5Round2Regressions(t *testing.T) {
	// P1-04 & Section-II #3: /screen returns ansi_text alongside clean text,
	// and shifting ANSI highlight changes the V2 digest so s.countdowns never collides.
	t.Run("P1-04_ansi_text_and_focus_aware_digest", func(t *testing.T) {
		sid := "ses_p5r2ansi01"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": "call_ansi_1", "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, p5OCPermAnsi("Allow once"), 560, 660)
		scr1 := env.admin.do("GET", env.base+"screen", nil).json()
		txt1, _ := scr1["text"].(string)
		ansi1, _ := scr1["ansi_text"].(string)
		dig1, _ := scr1["digest"].(string)
		if strings.Contains(txt1, "\x1b[") {
			t.Fatalf("plain text must not contain ANSI escapes: %q", txt1)
		}
		if !strings.Contains(ansi1, "\x1b[7mAllow once\x1b[0m") {
			t.Fatalf("ansi_text missing ANSI highlight: %q", ansi1)
		}
		env.hd.setScreen(p5OCPermAnsi("Reject"))
		scr2 := env.admin.do("GET", env.base+"screen", nil).json()
		dig2, _ := scr2["digest"].(string)
		if dig1 == "" || dig2 == "" || dig1 == dig2 {
			t.Fatalf("focus-aware V2 digests must differ across ANSI highlight changes: dig1=%q dig2=%q", dig1, dig2)
		}
	})

	// P1-02: Same OpenCode process (PID/Start unchanged) switches session ses_A -> ses_B.
	t.Run("P1-02_same_pid_session_switch_refused", func(t *testing.T) {
		sidA := "ses_p5switch0A"
		sidB := "ses_p5switch0B"
		db := p5MakeOCV25DB(t, sidA, []map[string]any{
			{
				"type": "tool", "id": "call_sw_1", "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		env := setupP5OCHerdr(t, true, true, "v25", sidA, db, p5OCPermAnsi("Allow once"), 561, 661)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		dig, _ := scr["digest"].(string)
		instID, _ := scr["instance_id"].(string)
		if instID != "call_sw_1" {
			t.Fatalf("initial instance_id = %q, want call_sw_1", instID)
		}
		// Simulate same process switching to ses_B in live Herdr snapshot (PID/Start unchanged).
		env.hd.setSnapshot(
			[]any{map[string]any{
				"pane_id":       "w1:p1",
				"agent":         "opencode",
				"agent_status":  "blocked",
				"terminal_id":   "term-oc-p5",
				"agent_session": map[string]any{"agent": "opencode", "value": sidB},
			}},
			[]any{map[string]any{
				"pane_id":       "w1:p1",
				"agent":         "opencode",
				"agent_status":  "blocked",
				"terminal_id":   "term-oc-p5",
				"agent_session": map[string]any{"agent": "opencode", "value": sidB},
			}},
		)
		// /screen must degrade fail-closed.
		scrAfter := env.admin.do("GET", env.base+"screen", nil).json()
		if ro, _ := scrAfter["approval_readonly"].(bool); !ro {
			t.Fatalf("after same-PID session switch, /screen must degrade approval_readonly=true: %+v", scrAfter)
		}
		// /reply with old digest+instance_id must refuse with 0 keys.
		rep := env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": instID, "keys": []string{"enter"}, "choice": "Allow once",
		})
		mustStatus(t, rep, 409, "session switched must refuse reply")
		if len(env.hd.typed()) != 0 {
			t.Fatalf("session switch must send 0 keys, got %v", env.hd.typed())
		}
	})

	// P1-06: Free-text {text:...} submission on OpenCode choice menu refused fail-closed with 0 keys.
	t.Run("P1-06_refuse_freetext_on_opencode_choice_menu", func(t *testing.T) {
		sid := "ses_p5freetxt1"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": "call_ft_1", "name": "question",
				"state": map[string]any{
					"status": "pending",
					"input":  map[string]any{"questions": []any{map[string]any{"question": "Which color should we pick?"}}},
				},
				"_time_updated": 200,
			},
		}, "")
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, p5OCAskScreen, 562, 662)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		dig, _ := scr["digest"].(string)
		instID, _ := scr["instance_id"].(string)
		if instID != "call_ft_1" {
			t.Fatalf("instance_id = %q, want call_ft_1", instID)
		}
		rep := env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": instID, "text": "Green",
		})
		mustStatus(t, rep, 409, "free-text on OpenCode choice menu must refuse")
		if rep.code() != "menu_changed" || len(env.hd.typed()) != 0 {
			t.Fatalf("free-text refusal = (%q, typed=%v), want menu_changed and 0 keys", rep.code(), env.hd.typed())
		}
	})

	// P1-08: Multi-question Q1 ("Question 1 of 2" / "enter next") must NOT start premature receipt polling.
	t.Run("P1-08_intermediate_question_no_premature_receipt", func(t *testing.T) {
		sid := "ses_p5multiq01"
		callID := "call_mq_1"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": callID, "name": "question",
				"state": map[string]any{
					"status": "pending",
					"input":  map[string]any{"questions": []any{map[string]any{"question": "Pick environment?"}}},
				},
				"_time_updated": 200,
			},
		}, "")
		q1Screen := "  ┃  Question 1 of 2\n  ┃  Pick environment?\n  ┃  ❯ 1. Staging\n  ┃    2. Prod\n  ┃\n  ┃  ↑↓ select  enter next  esc dismiss\n  ┃                                   ~/proj\n"
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, q1Screen, 563, 663)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		dig, _ := scr["digest"].(string)
		instID, _ := scr["instance_id"].(string)
		if instID != callID {
			t.Fatalf("Q1 instance_id = %q, want %q (scr=%+v)", instID, callID, scr)
		}
		// Even if SQLite completes shortly after (e.g. another user answered Q2 in terminal),
		// answering Q1 must NOT have spawned receipt polling attributing it to User A!
		updatedCh := make(chan struct{})
		env.hd.mu.Lock()
		env.hd.onKeys = func(ks []any) {
			go func() {
				defer close(updatedCh)
				time.Sleep(15 * time.Millisecond)
				p5ExecSQL(t, db, `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
d = {'type':'tool','id':sys.argv[2],'name':'question','state':{'status':'completed','input':{'questions':[{'question':'Pick environment?'}]},'output':'Staging, Yes'}}
c.execute('update session_part set data = ?, time_updated = 330 where session_id = ? and ordinal = 0', (json.dumps(d), sys.argv[3]))
c.commit()`, callID, sid)
			}()
		}
		env.hd.mu.Unlock()
		mustStatus(t, env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": instID, "keys": []string{"enter"}, "choice": "1. Staging",
		}), 200, "Q1 enter next")
		<-updatedCh
		time.Sleep(40 * time.Millisecond)
		env.h.srv.receiptVerifyWg.Wait()
		recs, err := env.h.store.ListApprovalReceipts(context.Background(), env.id, "w1:p1", sid, 10)
		if err != nil || len(recs) != 0 {
			t.Fatalf("Q1 intermediate step must NOT record a receipt: (%+v, %v)", recs, err)
		}
	})

	// Section-II #2: Unlabeled pane (hp.Agent == "") discovered as OpenCode dials a fresh Herdr conn for ReadPaneANSI.
	t.Run("SecII-2_unlabeled_pane_fresh_herdr_conn", func(t *testing.T) {
		sid := "ses_p5unlbl001"
		callID := "call_unlbl_1"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": callID, "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, p5OCPermAnsi("Allow once"), 564, 664)
		// Clear hp.Agent in both fakeHerdr and herdrSocks so pane starts unlabeled.
		unlabeled := herdr.Pane{
			ID:           "w1:p1",
			Agent:        "",
			AgentStatus:  herdr.StatusBlocked,
			TerminalID:   "term-oc-p5",
			AgentSession: &herdr.AgentSessionInfo{Agent: "opencode", Value: sid},
		}
		env.hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "agent": "", "agent_status": "blocked", "terminal_id": "term-oc-p5", "agent_session": map[string]any{"agent": "opencode", "value": sid}}},
			[]any{map[string]any{"pane_id": "w1:p1", "agent": "", "agent_status": "blocked", "terminal_id": "term-oc-p5", "agent_session": map[string]any{"agent": "opencode", "value": sid}}},
		)
		env.h.srv.herdrSocks.setServer(env.id, "p5-oc-unlbl", 2, func() (*herdr.Snapshot, time.Time) {
			return &herdr.Snapshot{Panes: []herdr.Pane{unlabeled}}, time.Now()
		}, nil)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		dig, _ := scr["digest"].(string)
		instID, _ := scr["instance_id"].(string)
		if instID != callID {
			t.Fatalf("unlabeled screen instance_id = %q, want %q (scr=%+v)", instID, callID, scr)
		}
		rep := env.admin.do("POST", env.base+"reply", map[string]any{
			"digest": dig, "instance_id": instID, "keys": []string{"enter"}, "choice": "Allow once",
		})
		mustStatus(t, rep, 200, "unlabeled pane reply via fresh herdr ANSI conn")
	})

	// Section-II #4 & #5: v25-only DB missing session returns found:false cleanly (no SQLite error),
	// and part-level revert (prt_... matching data.id without session_part.id col) excludes reverted part.
	t.Run("SecII-4_and_5_v25_missing_session_and_part_revert", func(t *testing.T) {
		sid := "ses_p5partrv01"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": "prt_keep_00", "callID": "call_keep_0", "name": "read",
				"state":         map[string]any{"status": "completed", "input": map[string]any{"path": "README.md"}},
				"_time_updated": 150, "_col_call_id": "call_keep_0",
			},
			{
				"type": "tool", "id": "prt_rev_01", "callID": "call_rev_1", "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200, "_col_call_id": "call_rev_1",
			},
		}, `{"messageID":"msg_p500000002","partID":"prt_rev_01"}`)
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, p5OCPermAnsi("Allow once"), 565, 665)

		// 1. Missing session on v25-only DB (no v1 "session" table) -> found:false, no error!
		snapMissing, err := env.h.srv.ocCallCheck(context.Background(), env.sess, db, "ses_doesnotexist", "")
		if err != nil || snapMissing.Found {
			t.Fatalf("missing session on v25-only DB = (%+v, %v), want (Found=false, nil)", snapMissing, err)
		}

		// 2. Part-level revert prt_rev_01 excludes call_rev_1 -> /screen degrades missing_call_id!
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		if ro, _ := scr["approval_readonly"].(bool); !ro || scr["approval_readonly_reason"] != "missing_call_id" {
			t.Fatalf("part-level reverted screen = %+v, want approval_readonly=true missing_call_id", scr)
		}
	})
}

func TestScreenMatchPhase5Round3Regressions(t *testing.T) {
	// R3-01: End-to-end POST /conversation/screen + POST /conversation/reply
	// executing the REAL convoGatedCommand shell script via sh over fake SSH
	// for OpenCode v25 horizontal permission (Right+Enter AND single-key
	// Escape) and numbered question (Down+Enter).
	t.Run("R3-01_conversation_screen_and_reply_real_oreply_gate", func(t *testing.T) {
		sid := "ses_p5r3oreply"
		callPerm := "call_r3_perm_1"
		callEsc := "call_r3_esc_1"
		callAsk := "call_r3_ask_1"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": callPerm, "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		h := newHarness(t, func(c *config.Config) {
			c.ScreenMatchV2 = true
			c.ApprovalReceipts = true
		})
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.panes = []any{map[string]any{
			"pane_id":       "w1:p1",
			"agent":         "opencode",
			"agent_status":  "blocked",
			"terminal_id":   "term-oc-r3",
			"agent_session": map[string]any{"agent": "opencode", "value": sid},
		}}
		hd.agents = hd.panes

		stateDir := t.TempDir()
		ansiFile := filepath.Join(stateDir, "ansi.txt")
		plainFile := filepath.Join(stateDir, "plain.txt")
		keysLog := filepath.Join(stateDir, "keys.log")
		writeScreens := func(ansi, plain string) {
			if err := os.WriteFile(ansiFile, []byte(ansi), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(plainFile, []byte(plain), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Round 4 P1-01: include trailing blank lines (as fixed-height tmux
		// panes emit) so real convoGatedCommand's `steady_pipe | sha256sum`
		// verifies bit-for-bit equality with ocPlainSteadyDigest.
		writeScreens(p5OCPermAnsi("Allow once")+"\n\n\n", p5OCPermPlain+"\n\n\n")

		// Fake `herdr` CLI invoked by real convoGatedCommand + convoColorScreenForSession.
		// Place under stateDir/.local/bin and set HOME=stateDir because host
		// scripts prepend "$HOME/.local/bin" ahead of $PATH.
		binDir := filepath.Join(stateDir, ".local", "bin")
		if err := os.MkdirAll(binDir, 0o700); err != nil {
			t.Fatal(err)
		}
		fakeHerdrBin := filepath.Join(binDir, "herdr")
		herdrScript := `#!/bin/sh
if [ "$1" = "pane" ] && [ "$2" = "read" ]; then
  case "$*" in
    *"--format ansi"*) cat ` + filepath.Join(stateDir, "ansi.txt") + ` ;;
    *) cat ` + filepath.Join(stateDir, "plain.txt") + ` ;;
  esac
  exit 0
fi
if [ "$1" = "pane" ] && [ "$2" = "send-keys" ]; then
  shift 3
  printf '%s\n' "$*" >> ` + keysLog + `
  case "$*" in
    *right*)
      python3 -c 'import sys; p=open(sys.argv[1]).read(); open(sys.argv[1],"w").write(p.replace("\x1b[7mAllow once\x1b[0m","Allow once").replace("Always allow","\x1b[7mAlways allow\x1b[0m",1))' ` + ansiFile + `
      ;;
    *down*)
      python3 -c 'import sys; p=open(sys.argv[1]).read(); p2=p.replace("❯ 1. Red","  1. Red").replace("  2. Blue","❯ 2. Blue"); open(sys.argv[1],"w").write(p2); open(sys.argv[2],"w").write(p2)' ` + ansiFile + ` ` + plainFile + `
      ;;
  esac
  exit 0
fi
exit 0
`
		if err := os.WriteFile(fakeHerdrBin, []byte(herdrScript), 0o700); err != nil {
			t.Fatal(err)
		}

		locateOut := func() string {
			return "panetty=/dev/pts/1\x00" +
				"pid=701\nstart=801\nprocstart=801\nfg=1\nsid=" + convoNoSession + "\nlog=" + db + "\ncwd=/proj\nagent=opencode\nanc=50:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=" + hd.path + "\ntty=/dev/pts/1\x00"
		}

		sshSrv := h.sshServer(t.TempDir())
		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			if cmd == herdr.KeysCommand {
				return noHerdrConfig
			}
			if cmd == herdr.DiscoverCommand {
				return func(ch ssh.Channel) {
					b, _ := json.Marshal(map[string]any{"sessions": []any{map[string]any{"name": "default", "default": true, "running": true, "socket_path": hd.path}}})
					_, _ = ch.Write(b)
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
			if strings.Contains(cmd, "corral-send-") || strings.Contains(cmd, "herdr pane read") {
				// Run real convoGatedCommand and real screen-capture shell commands with fake herdr on PATH.
				return func(ch ssh.Channel) {
					runCmd := strings.Replace(cmd, "front() {", "front() { return 0;", 1)
					c := exec.Command("sh", "-c", runCmd)
					c.Env = append(os.Environ(), "HOME="+stateDir, "PATH="+binDir+":"+os.Getenv("PATH"))
					out, err := c.CombinedOutput()
					if len(out) > 0 {
						_, _ = ch.Write(out)
					}
					ch.CloseWrite()
					code := uint32(0)
					if err != nil {
						if ee, ok := err.(*exec.ExitError); ok {
							code = uint32(ee.ExitCode())
						} else {
							code = 1
						}
					}
					ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{code}))
				}
			}
			if strings.Contains(cmd, "/proc/self/stat") {
				// Locate command.
				return func(ch ssh.Channel) {
					_, _ = ch.Write([]byte(locateOut()))
					ch.CloseWrite()
					ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
				}
			}
			return nil
		})

		r := admin.do("POST", "/api/hosts", map[string]any{
			"name": "oc-convo-box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "herdr",
		})
		mustStatus(t, r, 201, "create host")
		r = admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(r.json()["id"].(float64))})
		mustStatus(t, r, 201, "open session")
		sessID := r.json()["id"].(string)
		eventually(t, "herdr discovered", func() bool { return h.srv.herdrSocks.get(sessID) == hd.path })

		pane := herdr.Pane{
			ID:           "w1:p1",
			Agent:        "opencode",
			AgentStatus:  herdr.StatusBlocked,
			TerminalID:   "term-oc-r3",
			AgentSession: &herdr.AgentSessionInfo{Agent: "opencode", Value: sid},
		}
		h.srv.herdrSocks.setServer(sessID, "p5-r3-convo", 1, func() (*herdr.Snapshot, time.Time) {
			return &herdr.Snapshot{Panes: []herdr.Pane{pane}}, time.Now()
		}, nil)
		h.srv.herdrSocks.setSids(sessID, &herdr.Snapshot{Panes: []herdr.Pane{pane}})
		me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		sess, err := h.srv.terms.Get(me, sessID)
		if err != nil {
			t.Fatal(err)
		}
		st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
		st.mu.Lock()
		st.agent = "opencode"
		st.sid = sid
		st.log = db
		st.bind = &convoBind{Pane: "w1:p1", TerminalID: "term-oc-r3", PID: 701, Start: 801, Session: sid, Agent: "opencode"}
		ocParser := convo.NewOpenCode()
		ocParser.Feed([]byte(`{"k":"s","title":"Phase5","busy":true,"sc":"v25"}` + "\n"))
		st.parser = ocParser
		st.mu.Unlock()

		notifyTimingMu.Lock()
		prevProbe := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
			return herdrClaudeProbeResult{probed: true, scanAt: time.Now(), otherFGAgent: "opencode", otherFGPID: 701, otherFGStart: 801}, true
		}
		notifyTimingMu.Unlock()
		t.Cleanup(func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = prevProbe
			notifyTimingMu.Unlock()
		})

		// 1. Horizontal permission: POST /conversation/screen -> POST /conversation/reply (Right + Enter).
		scrRes := admin.do("POST", "/api/sessions/"+sessID+"/conversation/screen", map[string]any{
			"pane": "w1:p1", "pid": 701, "start": 801, "session": sid,
		})
		mustStatus(t, scrRes, 200, "conversation/screen perm")
		scrJ := scrRes.json()
		if scrJ["instance_id"] != callPerm {
			t.Fatalf("conversation/screen instance_id = %v, want %q (resp=%+v)", scrJ["instance_id"], callPerm, scrJ)
		}
		digPerm, _ := scrJ["digest"].(string)
		repPerm := admin.do("POST", "/api/sessions/"+sessID+"/conversation/reply", map[string]any{
			"pane": "w1:p1", "pid": 701, "start": 801, "session": sid,
			"digest": digPerm, "instance_id": callPerm, "keys": []string{"right", "enter"}, "choice": "Always allow",
		})
		mustStatus(t, repPerm, 200, "conversation/reply Right+Enter via real oreply gate")
		rawKeys, _ := os.ReadFile(keysLog)
		if !strings.Contains(string(rawKeys), "right") || !strings.Contains(string(rawKeys), "enter") {
			t.Fatalf("expected right + enter sent through oreply gate, got %q", string(rawKeys))
		}

		// 2. Single-key Escape on horizontal permission: must pass real oreply gate (no 409 not_waiting / screen_changed).
		p5ExecSQL(t, db, `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
d = {'type':'tool','id':sys.argv[2],'name':'shell','state':{'status':'running','input':{'command':'touch perm-probe'}}}
c.execute('update session_part set call_id = ?, data = ?, time_updated = 300 where session_id = ? and ordinal = 0', (sys.argv[2], json.dumps(d), sys.argv[3]))
c.commit()`, callEsc, sid)
		writeScreens(p5OCPermAnsi("Allow once")+"\n\n\n", p5OCPermPlain+"\n\n\n")
		_ = os.WriteFile(keysLog, nil, 0o600)
		scrEsc := admin.do("POST", "/api/sessions/"+sessID+"/conversation/screen", map[string]any{
			"pane": "w1:p1", "pid": 701, "start": 801, "session": sid,
		})
		mustStatus(t, scrEsc, 200, "conversation/screen esc")
		digEsc, _ := scrEsc.json()["digest"].(string)
		repEsc := admin.do("POST", "/api/sessions/"+sessID+"/conversation/reply", map[string]any{
			"pane": "w1:p1", "pid": 701, "start": 801, "session": sid,
			"digest": digEsc, "instance_id": callEsc, "keys": []string{"esc"},
		})
		mustStatus(t, repEsc, 200, "conversation/reply single-key Escape via real oreply gate")
		rawKeys, _ = os.ReadFile(keysLog)
		if !strings.Contains(string(rawKeys), "esc") {
			t.Fatalf("expected esc sent through oreply gate, got %q", string(rawKeys))
		}

		// 2b. Round 4 P1-03: Single-key Escape on a fresh unanswered call when
		// cachedScreen != "" and pane switched to a different permission prompt B
		// -> must refuse 409 screen_changed with 0 keys!
		callEsc2 := "call_r3_esc_2"
		p5ExecSQL(t, db, `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
d = {'type':'tool','id':sys.argv[2],'name':'shell','state':{'status':'running','input':{'command':'touch perm-probe'}}}
c.execute('update session_part set call_id = ?, data = ?, time_updated = 350 where session_id = ? and ordinal = 0', (sys.argv[2], json.dumps(d), sys.argv[3]))
c.commit()`, callEsc2, sid)
		writeScreens(p5OCPermAnsi("Allow once")+"\n\n\n", p5OCPermPlain+"\n\n\n")
		scrEsc2 := admin.do("POST", "/api/sessions/"+sessID+"/conversation/screen", map[string]any{
			"pane": "w1:p1", "pid": 701, "start": 801, "session": sid,
		})
		mustStatus(t, scrEsc2, 200, "conversation/screen esc2")
		digEsc2, _ := scrEsc2.json()["digest"].(string)
		_ = os.WriteFile(keysLog, nil, 0o600)
		promptBAnsi := strings.Replace(p5OCPermAnsi("Allow once"), "touch perm-probe", "rm -rf dangerous", 1) + "\n\n\n"
		promptBPlain := strings.Replace(p5OCPermPlain, "touch perm-probe", "rm -rf dangerous", 1) + "\n\n\n"
		writeScreens(promptBAnsi, promptBPlain)
		repEscSwitched := admin.do("POST", "/api/sessions/"+sessID+"/conversation/reply", map[string]any{
			"pane": "w1:p1", "pid": 701, "start": 801, "session": sid,
			"digest": digEsc2, "instance_id": callEsc2, "keys": []string{"esc"},
		})
		mustStatus(t, repEscSwitched, 409, "single-key Escape on switched prompt must refuse")
		if repEscSwitched.code() != "screen_changed" {
			t.Fatalf("switched prompt Escape refusal code = %q, want screen_changed", repEscSwitched.code())
		}
		rawKeys, _ = os.ReadFile(keysLog)
		if len(strings.TrimSpace(string(rawKeys))) != 0 {
			t.Fatalf("switched prompt Escape must send 0 keys, got %q", string(rawKeys))
		}

		// 3. Numbered question: Down + Enter via real oreply gate -> "2. Blue".
		p5ExecSQL(t, db, `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
d = {'type':'tool','id':sys.argv[2],'name':'question','state':{'status':'pending','input':{'questions':[{'question':'Which color should we pick?'}]}}}
c.execute('update session_part set call_id = ?, data = ?, time_updated = 400 where session_id = ? and ordinal = 0', (sys.argv[2], json.dumps(d), sys.argv[3]))
c.commit()`, callAsk, sid)
		writeScreens(p5OCAskScreen+"\n\n\n", p5OCAskScreen+"\n\n\n")
		_ = os.WriteFile(keysLog, nil, 0o600)
		scrAsk := admin.do("POST", "/api/sessions/"+sessID+"/conversation/screen", map[string]any{
			"pane": "w1:p1", "pid": 701, "start": 801, "session": sid,
		})
		mustStatus(t, scrAsk, 200, "conversation/screen question")
		digAsk, _ := scrAsk.json()["digest"].(string)
		repAsk := admin.do("POST", "/api/sessions/"+sessID+"/conversation/reply", map[string]any{
			"pane": "w1:p1", "pid": 701, "start": 801, "session": sid,
			"digest": digAsk, "instance_id": callAsk, "keys": []string{"down", "enter"}, "choice": "2. Blue",
		})
		mustStatus(t, repAsk, 200, "conversation/reply Down+Enter question via real oreply gate")
		rawKeys, _ = os.ReadFile(keysLog)
		if !strings.Contains(string(rawKeys), "down") || !strings.Contains(string(rawKeys), "enter") {
			t.Fatalf("expected down + enter sent through oreply gate, got %q", string(rawKeys))
		}
	})

	// R3-03: Torn-read guard — unlabeled Herdr pane fallback must rebuild resp["text"]
	// from the same verified ANSI snapshot as resp["ansi_text"] / digest / instance_id.
	t.Run("R3-03_torn_read_text_matches_ansi_snapshot", func(t *testing.T) {
		sid := "ses_p5r3torn01"
		callID := "call_r3_torn_1"
		db := p5MakeOCV25DB(t, sid, []map[string]any{
			{
				"type": "tool", "id": callID, "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		oldDialogPlain := strings.Replace(p5OCPermPlain, "touch perm-probe", "echo stale-dialog-A", 1)
		newDialogAnsi := p5OCPermAnsi("Allow once")
		env := setupP5OCHerdr(t, true, true, "v25", sid, db, oldDialogPlain, 570, 670)
		// Configure fakeHerdr so the initial plain ReadPane (unlabeled pane)
		// returns oldDialogPlain while the subsequent ReadPaneANSI reads return
		// newDialogAnsi (simulating dialog flip between reads).
		readCount := 0
		env.hd.mu.Lock()
		env.hd.onRead = func(source string) string {
			readCount++
			if readCount == 1 {
				return oldDialogPlain
			}
			return newDialogAnsi
		}
		env.hd.mu.Unlock()
		unlabeled := herdr.Pane{
			ID:           "w1:p1",
			Agent:        "",
			AgentStatus:  herdr.StatusBlocked,
			TerminalID:   "term-oc-p5",
			AgentSession: &herdr.AgentSessionInfo{Agent: "opencode", Value: sid},
		}
		env.hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "agent": "", "agent_status": "blocked", "terminal_id": "term-oc-p5", "agent_session": map[string]any{"agent": "opencode", "value": sid}}},
			[]any{map[string]any{"pane_id": "w1:p1", "agent": "", "agent_status": "blocked", "terminal_id": "term-oc-p5", "agent_session": map[string]any{"agent": "opencode", "value": sid}}},
		)
		env.h.srv.herdrSocks.setServer(env.id, "p5-r3-torn", 2, func() (*herdr.Snapshot, time.Time) {
			return &herdr.Snapshot{Panes: []herdr.Pane{unlabeled}}, time.Now()
		}, nil)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		if scr["instance_id"] != callID {
			t.Fatalf("torn-read screen instance_id = %v, want %q (scr=%+v)", scr["instance_id"], callID, scr)
		}
		txt, _ := scr["text"].(string)
		if !strings.Contains(txt, "touch perm-probe") || strings.Contains(txt, "stale-dialog-A") {
			t.Fatalf("resp[text] suffered torn read: got %q, want touch perm-probe without stale-dialog-A", txt)
		}
	})

	// R3-05: Positive foreground OpenCode session proof against switching to an
	// older existing session (newer_sid == ""), plus DB error fail-closed in
	// verifyReceiptLiveProc.
	t.Run("R3-05_positive_foreground_session_proof", func(t *testing.T) {
		sidA := "ses_p5r3proofA"
		sidB := "ses_p5r3proofB"
		callID := "call_r3_proof_1"
		db := p5MakeOCV25DB(t, sidA, []map[string]any{
			{
				"type": "tool", "id": callID, "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		// Insert an OLDER session ses_B (time_updated=100 < 900) in the same directory
		// '/proj' so newer_sid is EMPTY while dir_session_count == 2!
		p5ExecSQL(t, db, `import sqlite3, sys
c = sqlite3.connect(sys.argv[1])
c.execute("update session_v2 set title = 'AuthFix' where id = ?", (sys.argv[2],))
c.execute("insert into session_v2 (id, parent_id, directory, title, revert, time_created, time_updated, time_idle, time_busy) values (?, null, '/proj', 'OlderTask', '', 50, 100, 100, 0)", (sys.argv[3],))
c.commit()`, sidA, sidB)

		env := setupP5OCHerdr(t, true, true, "v25", sidA, db, p5OCPermAnsi("Allow once"), 571, 671)
		// Strip agent_session and pane title from live Herdr snapshot (simulating
		// service mode / missing agent_session where TUI could have switched to older ses_B).
		noProofPane := herdr.Pane{
			ID:          "w1:p1",
			Agent:       "opencode",
			AgentStatus: herdr.StatusBlocked,
			TerminalID:  "term-oc-p5",
			Title:       "OC | OpenCode", // generic placeholder — not a positive proof!
		}
		env.hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "agent": "opencode", "agent_status": "blocked", "terminal_id": "term-oc-p5", "terminal_title_stripped": "OC | OpenCode"}},
			[]any{map[string]any{"pane_id": "w1:p1", "agent": "opencode", "agent_status": "blocked", "terminal_id": "term-oc-p5", "terminal_title_stripped": "OC | OpenCode"}},
		)
		env.h.srv.herdrSocks.setServer(env.id, "p5-r3-proof", 2, func() (*herdr.Snapshot, time.Time) {
			return &herdr.Snapshot{Panes: []herdr.Pane{noProofPane}}, time.Now()
		}, nil)

		// 1. Multi-session dir without agent_session or unique title -> fail closed!
		scrNoProof := env.admin.do("GET", env.base+"screen", nil).json()
		if ro, _ := scrNoProof["approval_readonly"].(bool); !ro || scrNoProof["approval_readonly_reason"] != "missing_call_id" {
			t.Fatalf("multi-session without positive proof must fail closed: %+v", scrNoProof)
		}
		// verifyReceiptLiveProc must also return false!
		if env.h.srv.verifyReceiptLiveProc(context.Background(), logReceiptConfirmReq{
			sess: env.sess, isHerdr: true, socket: env.hd.path, pane: "w1:p1",
			agentKind: "opencode", agentSession: sidA, logPath: db,
			expectedPID: 571, expectedStart: 671,
		}) {
			t.Fatal("verifyReceiptLiveProc must return false without positive foreground session proof")
		}

		// 2. With unique live terminal title "OC | AuthFix" (title_match_count == 1) -> binds cleanly!
		titledPane := noProofPane
		titledPane.Title = "OC | AuthFix"
		env.hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "agent": "opencode", "agent_status": "blocked", "terminal_id": "term-oc-p5", "terminal_title_stripped": "OC | AuthFix"}},
			[]any{map[string]any{"pane_id": "w1:p1", "agent": "opencode", "agent_status": "blocked", "terminal_id": "term-oc-p5", "terminal_title_stripped": "OC | AuthFix"}},
		)
		env.h.srv.herdrSocks.setServer(env.id, "p5-r3-proof", 3, func() (*herdr.Snapshot, time.Time) {
			return &herdr.Snapshot{Panes: []herdr.Pane{titledPane}}, time.Now()
		}, nil)
		scrTitled := env.admin.do("GET", env.base+"screen", nil).json()
		if scrTitled["instance_id"] != callID {
			t.Fatalf("unique OC | AuthFix title proof must bind instance_id=%q, got %+v", callID, scrTitled)
		}
		if !env.h.srv.verifyReceiptLiveProc(context.Background(), logReceiptConfirmReq{
			sess: env.sess, isHerdr: true, socket: env.hd.path, pane: "w1:p1",
			agentKind: "opencode", agentSession: sidA, logPath: db,
			expectedPID: 571, expectedStart: 671,
		}) {
			t.Fatal("verifyReceiptLiveProc must succeed with unique OC | AuthFix title proof")
		}

		// 3. DB error in verifyReceiptLiveProc must fail closed (never fall back to cache)!
		if env.h.srv.verifyReceiptLiveProc(context.Background(), logReceiptConfirmReq{
			sess: env.sess, isHerdr: true, socket: env.hd.path, pane: "w1:p1",
			agentKind: "opencode", agentSession: sidA, logPath: filepath.Join(t.TempDir(), "nonexistent.db"),
			expectedPID: 571, expectedStart: 671,
		}) {
			t.Fatal("verifyReceiptLiveProc must return false on DB query error")
		}
	})

	// R4-02: 20 stale historical aborted sessions with "running" rows + 1
	// genuinely active 21st session in another directory must NOT be missed by
	// premature LIMIT 16, and must invalidate sole-session proof.
	t.Run("R4-02_other_open_tool_sids_beyond_16_stale_aborted", func(t *testing.T) {
		sidA := "ses_p5r4soleA"
		sidActive21 := "ses_p5r4act21"
		callID := "call_r4_sole_1"
		db := p5MakeOCV25DB(t, sidA, []map[string]any{
			{
				"type": "tool", "id": callID, "name": "shell",
				"state":         map[string]any{"status": "running", "input": map[string]any{"command": "touch perm-probe"}},
				"_time_updated": 200,
			},
		}, "")
		// Add 20 historical aborted sessions with newer time_updated (9000..9019)
		// carrying stale "running" rows, plus a genuinely active 21st session
		// (time_updated=500) in a different directory '/other' so dir_session_count
		// for '/proj' stays 1 while other_open_tool_sids MUST detect ses_p5r4act21!
		p5ExecSQL(t, db, `import sqlite3, sys, json
c = sqlite3.connect(sys.argv[1])
for i in range(20):
    osid = f"ses_p5r4ab{i:02d}"
    mid = f"msg_p5r4ab{i:02d}"
    tu = 9000 + i
    c.execute("insert into session_v2 values (?, null, '/other', 'Aborted', '', 10, ?, 0, 0)", (osid, tu))
    c.execute("insert into session_message values (?, ?, 'assistant', 1, 10, ?, ?)", (mid, osid, tu, json.dumps({'error': {'type': 'aborted'}})))
    c.execute("insert into session_part values (?, ?, 0, 'tool', ?, 10, ?, ?)", (mid, osid, f"call_ab_{i}", tu, json.dumps({'type': 'tool', 'id': f"call_ab_{i}", 'name': 'shell', 'state': {'status': 'running'}})))
asid = sys.argv[2]
c.execute("insert into session_v2 values (?, null, '/other', 'Active21', '', 10, 500, 0, 500)", (asid,))
c.execute("insert into session_message values ('msg_p5r4act21', ?, 'assistant', 1, 10, 500, '{}')", (asid,))
c.execute("insert into session_part values ('msg_p5r4act21', ?, 0, 'tool', 'call_act_21', 10, 500, ?)", (asid, json.dumps({'type': 'tool', 'id': 'call_act_21', 'name': 'shell', 'state': {'status': 'running'}})))
c.commit()`, sidActive21)

		env := setupP5OCHerdr(t, true, true, "v25", sidA, db, p5OCPermAnsi("Allow once"), 572, 672)
		snap, err := env.h.srv.ocCallCheck(context.Background(), env.sess, db, sidA, "")
		if err != nil || !snap.Found {
			t.Fatalf("ocCallCheck failed: (%+v, %v)", snap, err)
		}
		if snap.DirSessionCount != 1 {
			t.Fatalf("DirSessionCount = %d, want 1", snap.DirSessionCount)
		}
		if len(snap.OtherOpenToolSIDs) == 0 || snap.OtherOpenToolSIDs[0] != sidActive21 {
			t.Fatalf("OtherOpenToolSIDs = %v, want [%q] (must not be hidden by 20 stale aborted sessions)", snap.OtherOpenToolSIDs, sidActive21)
		}
		// Strip agent_session and pane title so only sole-session proof could apply;
		// because OtherOpenToolSIDs is non-empty, /screen MUST fail closed!
		noProofPane := herdr.Pane{
			ID: "w1:p1", Agent: "opencode", AgentStatus: herdr.StatusBlocked,
			TerminalID: "term-oc-p5", Title: "OC | OpenCode",
		}
		env.hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "agent": "opencode", "agent_status": "blocked", "terminal_id": "term-oc-p5", "terminal_title_stripped": "OC | OpenCode"}},
			[]any{map[string]any{"pane_id": "w1:p1", "agent": "opencode", "agent_status": "blocked", "terminal_id": "term-oc-p5", "terminal_title_stripped": "OC | OpenCode"}},
		)
		env.h.srv.herdrSocks.setServer(env.id, "p5-r4-sole", 2, func() (*herdr.Snapshot, time.Time) {
			return &herdr.Snapshot{Panes: []herdr.Pane{noProofPane}}, time.Now()
		}, nil)
		scr := env.admin.do("GET", env.base+"screen", nil).json()
		if ro, _ := scr["approval_readonly"].(bool); !ro || scr["approval_readonly_reason"] != "missing_call_id" {
			t.Fatalf("sole-session proof must fail closed when 21st session has open tool: %+v", scr)
		}
	})
}
