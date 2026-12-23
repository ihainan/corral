package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
)

// fakeHerdr is a herdr server on a Unix socket: it answers snapshots and
// subscriptions (for the gateway's watcher), reads a pane's screen as set
// by the test, and records what is typed into panes. Like herdr, it answers
// one request per connection, a subscription aside.
type fakeHerdr struct {
	path   string
	mu     sync.Mutex
	screen string
	// recent: what "--source recent" answers. Empty (the default) is what the
	// real herdr answers for a full-screen program, whose alternate screen has
	// no scrollback (12-07); code must then read "visible" (screen).
	recent string
	sent   []map[string]any // pane.send_keys / pane.send_input params, with "method"
	// onSend: "" answers, "refuse" answers with an error, "drop" types and
	// closes the connection without answering.
	onSend       string
	dropCreate   bool
	createErr    *herdr.APIError
	failSnapshot bool
	createWSID   string
	createPaneID string
	createTermID string
	onRead       func(source string) string             // optional hook invoked under f.mu on pane.read; non-empty return overrides text
	onKeys       func(keys []any)                       // optional hook invoked under f.mu after pane.send_keys
	onInput      func(text string)                      // optional hook invoked under f.mu after pane.send_input
	tabs         []any                                  // the snapshot's tabs
	panes        []any                                  // the snapshot's panes
	agents       []any                                  // the snapshot's agent panes
	procInfo     map[string]herdr.PaneProcessInfoResult // pane.process_info answers by pane_id
	paneCols     int                                    // optional pane.get cols override (>=12)
}

func newFakeHerdr(t *testing.T) *fakeHerdr {
	t.Helper()
	dir, err := os.MkdirTemp("", "hd") // short: Unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeHerdr{path: filepath.Join(dir, "h.sock")}
	l, err := net.Listen("unix", f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeHerdr) serve(c net.Conn) {
	defer c.Close()
	sc := bufio.NewScanner(c)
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
		f.mu.Lock()
		switch req.Method {
		case "session.snapshot":
			if f.failSnapshot {
				f.mu.Unlock()
				b, _ := json.Marshal(map[string]any{"id": req.ID, "error": map[string]any{"code": "timeout", "message": "snapshot timed out"}})
				c.Write(append(b, '\n'))
				return
			}
			panes := f.panes
			if panes == nil {
				panes = []any{}
			}
			result = map[string]any{"snapshot": map[string]any{"version": "0.9.5", "focused_workspace_id": "w1", "workspaces": []any{}, "panes": panes, "agents": f.agents, "tabs": f.tabs}}
		case "pane.read":
			src, _ := req.Params["source"].(string)
			text := f.screen
			if src == "recent" || src == "recent_unwrapped" {
				text = f.recent
			}
			if f.onRead != nil {
				if override := f.onRead(src); override != "" {
					text = override
				}
			}
			result = map[string]any{"read": map[string]any{"text": text}}
		case "pane.get":
			if f.paneCols >= 12 {
				result = map[string]any{"pane": map[string]any{"cols": f.paneCols}}
			} else {
				result = map[string]any{"pane": map[string]any{}}
			}
		case "pane.process_info":
			pid, _ := req.Params["pane_id"].(string)
			if pi, ok := f.procInfo[pid]; ok {
				result = map[string]any{"process_info": pi}
			} else {
				f.mu.Unlock()
				b, _ := json.Marshal(map[string]any{"id": req.ID, "error": map[string]any{"code": "unknown_method", "message": "unknown method"}})
				c.Write(append(b, '\n'))
				return
			}
		case "workspace.create":
			if f.dropCreate {
				f.mu.Unlock()
				return
			}
			if f.createErr != nil {
				ce := *f.createErr
				f.mu.Unlock()
				b, _ := json.Marshal(map[string]any{"id": req.ID, "error": map[string]any{"code": ce.Code, "message": ce.Message}})
				c.Write(append(b, '\n'))
				return
			}
			req.Params["method"] = req.Method
			f.sent = append(f.sent, req.Params)
			wsID := f.createWSID
			if wsID == "" {
				wsID = "w9"
			}
			paneID := f.createPaneID
			if paneID == "" {
				paneID = "w9:p1"
			}
			termID := f.createTermID
			if termID == "" {
				termID = "t9"
			}
			result = map[string]any{
				"workspace": map[string]any{"workspace_id": wsID},
				"root_pane": map[string]any{"pane_id": paneID, "terminal_id": termID},
			}
		case "pane.zoom", "tab.create", "pane.split", "pane.focus_direction", "tab.focus", "workspace.rename", "tab.rename", "pane.rename", "worktree.remove":
			req.Params["method"] = req.Method
			f.sent = append(f.sent, req.Params)
		case "pane.send_keys", "pane.send_input":
			if req.Method == "pane.send_input" {
				if v, hasKeys := req.Params["keys"]; hasKeys && v == nil {
					f.mu.Unlock()
					b, _ := json.Marshal(map[string]any{
						"id": req.ID,
						"error": map[string]any{
							"code":    "invalid_request",
							"message": "invalid request: invalid type: null, expected a sequence",
						},
					})
					c.Write(append(b, '\n'))
					return
				}
			}
			switch f.onSend {
			case "refuse":
				f.mu.Unlock()
				b, _ := json.Marshal(map[string]any{"id": req.ID, "error": map[string]any{"code": "pane_not_found", "message": "no such pane"}})
				c.Write(append(b, '\n'))
				return
			case "drop":
				req.Params["method"] = req.Method
				f.sent = append(f.sent, req.Params)
				f.mu.Unlock()
				return
			}
			req.Params["method"] = req.Method
			f.sent = append(f.sent, req.Params)
			if req.Method == "pane.send_keys" && f.onKeys != nil {
				if ks, ok := req.Params["keys"].([]any); ok {
					f.onKeys(ks)
				}
			}
			if req.Method == "pane.send_input" && f.onInput != nil {
				if txt, ok := req.Params["text"].(string); ok {
					f.onInput(txt)
				}
			}
		}
		f.mu.Unlock()
		b, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
		c.Write(append(b, '\n'))
		if req.Method != "events.subscribe" {
			return
		}
	}
}

func (f *fakeHerdr) setScreen(s string) {
	f.mu.Lock()
	f.screen = s
	f.mu.Unlock()
}

func (f *fakeHerdr) setRecent(s string) {
	f.mu.Lock()
	f.recent = s
	f.mu.Unlock()
}

func (f *fakeHerdr) setSnapshot(panes, agents []any) {
	f.mu.Lock()
	f.panes, f.agents = panes, agents
	f.mu.Unlock()
}

func (f *fakeHerdr) typed() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.sent...)
}

// noHerdrConfig answers the read of herdr's config.toml on a host that has none.
func noHerdrConfig(ch ssh.Channel) {
	ch.CloseWrite()
	ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
}

// herdrReplyEnv opens a herdr session of admin's on a host whose herdr is
// hd, and returns the base path of pane w1:p1's endpoints and the session.
func herdrReplyEnv(t *testing.T, h *harness, admin *client, hd *fakeHerdr) (base, id string) {
	t.Helper()
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if cmd == herdr.KeysCommand {
			return noHerdrConfig // (none: herdr's default keys)
		}
		if strings.Contains(cmd, "CORRAL_REPLY_PROBE=1") {
			return func(ch ssh.Channel) {
				ch.Write([]byte("CORRAL_REPLY_PROBE=1\x00bootid=11111111-1111-4111-8111-111111111111\x00btime=1700000000\x00hz=100\x00otherfg=codex\x00otherowns=0\x00totalclaude=0\x00"))
				ch.CloseWrite()
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		if cmd != herdr.DiscoverCommand {
			return nil
		}
		return func(ch ssh.Channel) {
			b, _ := json.Marshal(map[string]any{"sessions": []any{map[string]any{"name": "default", "default": true, "running": true, "socket_path": hd.path}}})
			ch.Write(b)
			ch.CloseWrite()
			time.Sleep(50 * time.Millisecond)
			ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})
	r := admin.do("POST", "/api/hosts", map[string]any{"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "herdr"})
	mustStatus(t, r, 201, "create host")
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(r.json()["id"].(float64))})
	mustStatus(t, r, 201, "open herdr session")
	id = r.json()["id"].(string)
	eventually(t, "herdr session was never discovered", func() bool { return h.srv.herdrSocks.get(id) == hd.path })
	return "/api/sessions/" + id + "/herdr/panes/w1:p1/", id
}

func herdrReplyV2ClaudeEnv(t *testing.T, h *harness, admin *client, hd *fakeHerdr, logFn func() []byte) (base, id string) {
	t.Helper()
	const sid = "11111111-1111-4111-8111-111111111111"
	logPath := "/home/dev/.claude/projects/-work/" + sid + ".jsonl"
	hd.agents = []any{map[string]any{
		"pane_id":       "w1:p1",
		"agent":         "claude",
		"agent_status":  "blocked",
		"terminal_id":   "term-1",
		"agent_session": map[string]any{"agent": "claude", "value": sid},
	}}
	hd.panes = hd.agents
	base, id = herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude" && agentSession(hp) == sid
	})
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 100, 200, "claude", sid, logPath, "term-1", time.Now())
	notifyTimingMu.Lock()
	prevHook := alertInstanceLogHook
	alertInstanceLogHook = func(_ *term.Session, lp string) ([]byte, bool) {
		if lp != logPath {
			return nil, false
		}
		return logFn(), true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		alertInstanceLogHook = prevHook
		notifyTimingMu.Unlock()
	})
	return base, id
}

func TestHerdrReply(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	permScreen := "────────────────────────────────────────────────────────────\r\nBash command\r\n\r\n  echo hello\r\n\r\nDo you want to proceed?\r\n❯ 1. Yes\r\n  2. No\r\nEsc to cancel\r\n\r\n   \r\n"
	hd.setScreen(permScreen)
	curLog := []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_reply_1","name":"Bash","input":{"command":"echo hello"}}]}}` + "\n")
	base, id := herdrReplyV2ClaudeEnv(t, h, admin, hd, func() []byte { return curLog })

	// The screen, without trailing blank space, and its digest + bound instance_id.
	r := admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "screen")
	if got := r.json()["text"]; !strings.Contains(got.(string), "Do you want to proceed?\n❯ 1. Yes\n  2. No") {
		t.Fatalf("screen text %q", got)
	}
	digest, _ := r.json()["digest"].(string)
	instID, _ := r.json()["instance_id"].(string)
	if len(digest) != 64 || instID != "toolu_reply_1" {
		t.Fatalf("digest=%q instance_id=%q", digest, instID)
	}

	// Invalid answers are refused before anything is read or typed.
	for name, body := range map[string]map[string]any{
		"key not allowed": {"digest": digest, "keys": []string{"q"}},
		"too many keys":   {"digest": digest, "keys": []string{"1", "1", "1", "1", "1"}},
		"keys and text":   {"digest": digest, "keys": []string{"1"}, "text": "x"},
		"neither":         {"digest": digest},
		"controls only":   {"digest": digest, "text": "\x1b\x00\u009b "},
		"u2028 in text":   {"digest": digest, "text": "a\u2028b"},
		"newline in text": {"digest": digest, "text": "a\nb"},
		"text too long":   {"digest": digest, "text": strings.Repeat("字", maxReplyText+1)},
		"no digest":       {"keys": []string{"1"}},
	} {
		mustStatus(t, admin.do("POST", base+"reply", body), 400, name)
	}
	mustStatus(t, admin.do("GET", "/api/sessions/"+id+"/herdr/panes/w1:p1%2F..%2Fx/screen", nil), 400, "bad pane id")

	// The screen the user saw: the key is pressed in that pane.
	mustStatus(t, admin.do("POST", base+"reply", map[string]any{"digest": digest, "instance_id": instID, "keys": []string{"2"}, "choice": "No"}), 200, "reply with a key")
	if s := hd.typed(); len(s) != 1 || s[0]["method"] != "pane.send_keys" || s[0]["pane_id"] != "w1:p1" || len(s[0]["keys"].([]any)) != 1 || s[0]["keys"].([]any)[0] != "2" {
		t.Fatalf("typed: %v", s)
	}

	// The same screen again at once (a double tap, a program that has not
	// redrawn yet): not typed twice.
	r = admin.do("POST", base+"reply", map[string]any{"digest": digest, "instance_id": instID, "keys": []string{"2"}, "choice": "No"})
	mustStatus(t, r, 409, "same screen answered twice")
	if r.code() != "already_answered" || len(hd.typed()) != 1 {
		t.Fatalf("repeated answer: %s, typed %d", r.Body, len(hd.typed()))
	}

	// A screen larger than what is shown: a change in its hidden start still
	// changes the digest.
	big := strings.Repeat("x", maxScreenBytes)
	hd.setScreen("question A\n" + big)
	bigDigest, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	hd.setScreen("question B\n" + big)
	bigDigest2, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	if bigDigest == bigDigest2 {
		t.Fatal("expected hidden prefix change to alter digest")
	}

	// The screen moved on: nothing is typed, the new screen comes back.
	hd.setScreen("Working…")
	r = admin.do("POST", base+"reply", map[string]any{"digest": digest, "instance_id": instID, "keys": []string{"1"}, "choice": "Yes"})
	mustStatus(t, r, 409, "stale screen")
	extra, _ := r.json()["extra"].(map[string]any)
	if (r.code() != "screen_not_ready" && r.code() != "screen_changed") || extra["text"] != "Working…" || extra["digest"] == digest {
		t.Fatalf("stale answer: %s", r.Body)
	}
	if len(hd.typed()) != 1 {
		t.Fatal("typed into a screen that changed")
	}

	// Text is normalized (ESC/C0/0x7f-0x9f stripped) and Enter pressed on a
	// question prompt with cursor on the custom input row.
	curLog = []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_ask_1","name":"AskUserQuestion","input":{"questions":[{"question":"Which bucket?","header":"Bucket","options":[{"label":"prod"}]}]}}]}}` + "\n")
	hd.setScreen(strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Bucket  ✔ Submit  →",
		"",
		"Which bucket?",
		"  1. prod",
		"❯ 2. Type something.",
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
	}, "\n"))
	askScr := admin.do("GET", base+"screen", nil).json()
	newDigest, _ := askScr["digest"].(string)
	askInst, _ := askScr["instance_id"].(string)
	if askInst != "toolu_ask_1" {
		t.Fatalf("ask screen instance_id = %q, want toolu_ask_1 (%+v)", askInst, askScr)
	}
	mustStatus(t, admin.do("POST", base+"reply", map[string]any{"digest": newDigest, "instance_id": askInst, "text": "use the\x1b staging\x7f bucket"}), 200, "reply with text")
	if s := hd.typed(); len(s) != 3 || s[1]["method"] != "pane.send_input" || s[1]["text"] != "use the staging bucket" || s[2]["method"] != "pane.send_keys" || s[2]["keys"].([]any)[0] != "enter" {
		t.Fatalf("typed: %v", s)
	}

	// Someone else's session does not exist for them.
	bob := h.member(admin, "bob")
	mustStatus(t, bob.do("GET", base+"screen", nil), 404, "other user's screen")
	mustStatus(t, bob.do("POST", base+"reply", map[string]any{"digest": newDigest, "instance_id": askInst, "keys": []string{"1"}}), 404, "other user's reply")
	if len(hd.typed()) != 3 {
		t.Fatal("another user typed into the pane")
	}

	// Audited, without what was typed.
	list, err := h.store.ListAudit(t.Context(), storeAuditQuery())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, a := range list {
		if a.Action != "herdr.reply" {
			continue
		}
		n++
		if strings.Contains(string(a.Detail), "staging") {
			t.Fatalf("typed text in the audit log: %s", a.Detail)
		}
	}
	if n != 2 {
		t.Fatalf("%d replies audited, want 2", n)
	}
}

func TestHerdrReplyAskUserQuestionWithBackgroundTimer(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	askWithTimer := func(sec, question, opt2 string) string {
		return strings.Join([]string{
			"✽ Orchestrating… (" + sec + ")",
			"────────────────────────────────────────────────────────────",
			"←  ☒ 登录范围  ☐ 密码登录  ☐ 生产应用  ☐ 写入授权  ✔ Submit  →",
			"",
			question,
			"❯ 1. 只留给机构与导入账号 (Recommended)",
			"  2. " + opt2,
			"  3. Type something.",
			"Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
			"  ● main",
			"  ◯ general-purpose  Run Codex adversarial review  " + sec,
		}, "\n")
	}
	const q = "接入统一登录后，博客原来的账号密码登录怎么处理?"
	hd.setScreen(askWithTimer("13m 18s", q, "全部关闭"))
	askLog := []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_ask_timer","name":"AskUserQuestion","input":{"questions":[{"question":"接入统一登录后，博客原来的账号密码登录怎么处理?","header":"密码登录","options":[{"label":"只留给机构与导入账号"},{"label":"全部关闭"}]}]}}]}}` + "\n")
	base, _ := herdrReplyV2ClaudeEnv(t, h, admin, hd, func() []byte { return askLog })

	scr := admin.do("GET", base+"screen", nil).json()
	askDigest, _ := scr["digest"].(string)
	askInst, _ := scr["instance_id"].(string)
	if askInst != "toolu_ask_timer" {
		t.Fatalf("ask screen instance_id = %q, want toolu_ask_timer", askInst)
	}
	// Background timer ticks -> reply still succeeds.
	hd.setScreen(askWithTimer("13m 19s", q, "全部关闭"))
	mustStatus(t, admin.do("POST", base+"reply", map[string]any{"digest": askDigest, "instance_id": askInst, "keys": []string{"down"}}), 200, "ask reply after bg timer tick")
	// Duplicate submit on same question (even after another tick) -> already_answered.
	hd.setScreen(askWithTimer("13m 20s", q, "全部关闭"))
	r := admin.do("POST", base+"reply", map[string]any{"digest": askDigest, "instance_id": askInst, "keys": []string{"down"}})
	mustStatus(t, r, 409, "duplicate ask reply")
	if r.code() != "already_answered" {
		t.Fatalf("expected already_answered, got %s", r.Body)
	}
	// Capture a fresh unanswered tool_use + screen for mutation checks so 10s dedup does not mask menu_changed.
	askLog = []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_ask_timer_2","name":"AskUserQuestion","input":{"questions":[{"question":"接入统一登录后，博客原来的账号密码登录怎么处理?","header":"密码登录","options":[{"label":"只留给机构与导入账号"},{"label":"全部关闭"}]}]}}]}}` + "\n")
	hd.setScreen(askWithTimer("13m 20s", q, "全部关闭"))
	scrFresh := admin.do("GET", base+"screen", nil).json()
	freshDigest, _ := scrFresh["digest"].(string)
	freshInst, _ := scrFresh["instance_id"].(string)
	// Question step changed -> menu_changed.
	hd.setScreen(askWithTimer("13m 21s", "生产应用用哪个域名?", "全部关闭"))
	r = admin.do("POST", base+"reply", map[string]any{"digest": freshDigest, "instance_id": freshInst, "keys": []string{"down"}})
	mustStatus(t, r, 409, "question changed")
	if r.code() != "menu_changed" && r.code() != "screen_changed" {
		t.Fatalf("expected menu_changed or screen_changed, got %s", r.Body)
	}
	// Option target changed -> menu_changed.
	hd.setScreen(askWithTimer("13m 21s", q, "仅关闭普通用户"))
	r = admin.do("POST", base+"reply", map[string]any{"digest": freshDigest, "instance_id": freshInst, "keys": []string{"2"}, "choice": "全部关闭"})
	mustStatus(t, r, 409, "option changed")
	if r.code() != "menu_changed" && r.code() != "menu_unreadable" && r.code() != "screen_changed" {
		t.Fatalf("expected menu_changed/menu_unreadable/screen_changed, got %s", r.Body)
	}
	if len(hd.typed()) != 1 {
		t.Fatalf("expected only 1 send, got %d", len(hd.typed()))
	}
}

// Two answers to one screen at once: one is typed. herdr refusing, or its
// acknowledgement getting lost, is audited as such.
func TestHerdrReplyRacesAndOutcomes(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setScreen("────────────────────────────────────────────────────────────\nBash command\n\n  echo race\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel\n")
	curLog := []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_race_1","name":"Bash","input":{"command":"echo race"}}]}}` + "\n")
	base, _ := herdrReplyV2ClaudeEnv(t, h, admin, hd, func() []byte { return curLog })
	scr := admin.do("GET", base+"screen", nil).json()
	digest, _ := scr["digest"].(string)
	instID, _ := scr["instance_id"].(string)

	var wg sync.WaitGroup
	statuses := make(chan int, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses <- admin.do("POST", base+"reply", map[string]any{"digest": digest, "instance_id": instID, "keys": []string{"1"}, "choice": "Yes"}).Status
		}()
	}
	wg.Wait()
	close(statuses)
	ok := 0
	// (Refused as already answered, or as too busy: a connection of the
	// one before may not be given back yet. Either way, typed once.)
	for st := range statuses {
		if st == 200 {
			ok++
		} else if st != 409 && st != 429 {
			t.Fatalf("concurrent answer: status %d", st)
		}
	}
	if ok != 1 || len(hd.typed()) != 1 {
		t.Fatalf("%d answers accepted, %d typed; want 1", ok, len(hd.typed()))
	}

	outcome := func() string {
		list, err := h.store.ListAudit(t.Context(), storeAuditQuery())
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range list { // newest first
			if a.Action == "herdr.reply" {
				var d map[string]any
				json.Unmarshal(a.Detail, &d)
				o, _ := d["outcome"].(string)
				return o
			}
		}
		return ""
	}
	setSend := func(mode string) {
		hd.mu.Lock()
		hd.onSend = mode
		hd.mu.Unlock()
	}
	if o := outcome(); o != "typed" {
		t.Fatalf("outcome %q, want typed", o)
	}
	curLog = []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_race_2","name":"Bash","input":{"command":"echo later"}}]}}` + "\n")
	hd.setScreen("────────────────────────────────────────────────────────────\nBash command\n\n  echo later\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n  3. Later\nEsc to cancel\n")
	scr2 := admin.do("GET", base+"screen", nil).json()
	digest, _ = scr2["digest"].(string)
	instID, _ = scr2["instance_id"].(string)
	setSend("refuse")
	mustStatus(t, admin.do("POST", base+"reply", map[string]any{"digest": digest, "instance_id": instID, "keys": []string{"3"}, "choice": "Later"}), 422, "refused")
	if o := outcome(); o != "refused" {
		t.Fatalf("outcome %q, want refused", o)
	}
	setSend("drop")
	mustStatus(t, admin.do("POST", base+"reply", map[string]any{"digest": digest, "instance_id": instID, "keys": []string{"3"}, "choice": "Later"}), 502, "acknowledgement lost")
	if o := outcome(); o != "unknown" {
		t.Fatalf("outcome %q, want unknown", o)
	}
	// It may have been typed: the same screen is not answered again at once.
	setSend("")
	mustStatus(t, admin.do("POST", base+"reply", map[string]any{"digest": digest, "instance_id": instID, "keys": []string{"3"}, "choice": "Later"}), 409, "after a lost acknowledgement")
}

// An answer waiting for its turn when its login ends is not typed.
func TestHerdrReplyEndsWithTheLogin(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setScreen("❯ 1. Yes\n  2. No")
	base, id := herdrReplyEnv(t, h, admin, hd)
	digest, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)

	sess, err := h.srv.terms.Get(1, id) // (the admin, the first account)
	if err != nil {
		t.Fatal(err)
	}
	key := h.srv.convoReplyKey(sess, "w1:p1")         // (the pane's, whichever connection)
	held, err := h.srv.replies.lock(t.Context(), key) // another answer under way
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan resp, 1)
	go func() {
		done <- admin.do("POST", base+"reply", map[string]any{"digest": digest, "keys": []string{"1"}, "choice": "Yes"})
	}()
	eventually(t, "answer never started waiting", func() bool {
		h.srv.replies.mu.Lock()
		defer h.srv.replies.mu.Unlock()
		e := h.srv.replies.m[key]
		return e != nil && e.users == 2
	})
	mustStatus(t, admin.do("POST", "/api/logout", nil), 200, "sign out")
	select {
	case r := <-done:
		if r.Status == 200 {
			t.Fatal("answer typed after signing out")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting answer not cancelled by signing out")
	}
	h.srv.replies.unlock(held)
	if len(hd.typed()) != 0 {
		t.Fatal("typed after signing out")
	}
}

// zoom_pane has a pane fill its tab; unzoom ends that for the focused pane.
func TestHerdrZoom(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	_, id := herdrReplyEnv(t, h, admin, hd)
	path := "/api/sessions/" + id + "/herdr"
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "zoom_pane", "target": "w1:p2"}), 200, "zoom")
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "unzoom"}), 200, "unzoom")
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "zoom_pane"}), 400, "zoom without a pane")
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "unzoom", "target": "w1:p2"}), 400, "unzoom with a pane")
	s := hd.typed()
	if len(s) != 2 || s[0]["pane_id"] != "w1:p2" || s[0]["mode"] != "on" || s[1]["mode"] != "off" || s[1]["pane_id"] != nil {
		t.Fatalf("zoom requests: %v", s)
	}
}

// The shortcut panel's actions act on the focused pane or tab.
func TestHerdrPanelActions(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.tabs = []any{
		map[string]any{"tab_id": "w1:t2", "workspace_id": "w1", "number": 2, "focused": true},
		map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "number": 1},
		map[string]any{"tab_id": "w1:t3", "workspace_id": "w1", "number": 3},
		map[string]any{"tab_id": "w2:t1", "workspace_id": "w2", "number": 1},
	}
	_, id := herdrReplyEnv(t, h, admin, hd)
	path := "/api/sessions/" + id + "/herdr"
	for _, a := range []string{"zoom_toggle", "new_tab", "split_right", "split_down", "focus_left", "focus_down", "next_tab", "prev_tab"} {
		mustStatus(t, admin.do("POST", path, map[string]any{"action": a}), 200, a)
	}
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "split_right", "target": "w1:p2"}), 400, "split with a target")
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "split_left"}), 400, "unknown action")
	got := []string{}
	for _, p := range hd.typed() {
		got = append(got, fmt.Sprintf("%v mode=%v dir=%v focus=%v tab=%v", p["method"], p["mode"], p["direction"], p["focus"], p["tab_id"]))
	}
	want := []string{
		"pane.zoom mode=toggle dir=<nil> focus=<nil> tab=<nil>",
		"tab.create mode=<nil> dir=<nil> focus=true tab=<nil>",
		"pane.split mode=<nil> dir=right focus=true tab=<nil>",
		"pane.split mode=<nil> dir=down focus=true tab=<nil>",
		"pane.focus_direction mode=<nil> dir=left focus=<nil> tab=<nil>",
		"pane.focus_direction mode=<nil> dir=down focus=<nil> tab=<nil>",
		"tab.focus mode=<nil> dir=<nil> focus=<nil> tab=w1:t3", // next after 2 (of 1, 2, 3; w2's aside)
		"tab.focus mode=<nil> dir=<nil> focus=<nil> tab=w1:t1",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("requests:\n got %q\nwant %q", got, want)
	}
}

// Renaming from the conversation page: a workspace's or tab's name is
// required (cleaned); a pane's may be none (its own taken away).
func TestHerdrRename(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	_, id := herdrReplyEnv(t, h, admin, hd)
	path := "/api/sessions/" + id + "/herdr"
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "rename_workspace", "target": "w1", "label": "  build\tfix  "}), 200, "workspace")
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "rename_tab", "target": "w1:t1", "label": "logs"}), 200, "tab")
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "rename_pane", "target": "w1:p2", "label": ""}), 200, "pane, none")
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "rename_workspace", "target": "w1", "label": " \n "}), 400, "workspace, none")
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "rename_tab", "target": "w1:t1"}), 400, "tab, none")
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "rename_pane", "target": "w1 p2", "label": "x"}), 400, "a bad id")
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "rename_pane", "label": "x"}), 400, "no target")
	long := strings.Repeat("名", 60)
	mustStatus(t, admin.do("POST", path, map[string]any{"action": "rename_pane", "target": "w1:p2", "label": long}), 200, "long")
	got := []string{}
	for _, p := range hd.typed() {
		got = append(got, fmt.Sprintf("%v ws=%v tab=%v pane=%v label=%v", p["method"], p["workspace_id"], p["tab_id"], p["pane_id"], p["label"]))
	}
	want := []string{
		"workspace.rename ws=w1 tab=<nil> pane=<nil> label=buildfix",
		"tab.rename ws=<nil> tab=w1:t1 pane=<nil> label=logs",
		"pane.rename ws=<nil> tab=<nil> pane=w1:p2 label=",
		"pane.rename ws=<nil> tab=<nil> pane=w1:p2 label=" + strings.Repeat("名", maxAgentLabel),
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("requests:\n got %q\nwant %q", got, want)
	}
}

// remove_worktree is no longer exposed on /api/sessions/{id}/herdr: it must
// return 400 and never send worktree.remove to herdr.
func TestHerdrActionRemoveWorktreeRejected(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	_, id := herdrReplyEnv(t, h, admin, hd)
	path := "/api/sessions/" + id + "/herdr"

	r := admin.do("POST", path, map[string]any{"action": "remove_worktree", "target": "w1"})
	mustStatus(t, r, 400, "remove_worktree rejected")
	if msg, _ := r.json()["message"].(string); msg != "unknown action" {
		t.Fatalf("remove_worktree message = %q, want %q (body=%s)", msg, "unknown action", r.Body)
	}

	rForce := admin.do("POST", path, map[string]any{"action": "remove_worktree", "target": "w1", "force": true})
	mustStatus(t, rForce, 400, "remove_worktree with force rejected")

	for _, req := range hd.typed() {
		if req["method"] == "worktree.remove" {
			t.Fatalf("fake herdr unexpectedly received worktree.remove: %v", req)
		}
	}
}

// Phase A: Devin approval over a >64 KiB (81 KB) truncated herdr screen renders
// read-only (approval_readonly=true) and refuses POST /reply with 409
// approval_terminal_only (0 keys). The generic >64 KiB full-screen digest,
// arrow navigation, and cursor-hijack protection is preserved below via Codex.
func TestHerdrDevinReplyTruncatedScreen(t *testing.T) {
	pad := strings.Repeat("scrollback output line 0123456789abcdef\n", 2100) // ~84 KB (> 64 KiB maxScreenBytes)

	// Part A: Devin 81 KB screen is read-only and refuses approval key replay.
	{
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "devin", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "devin", "status": "blocked"}},
		)
		base, id := herdrReplyEnv(t, h, admin, hd)
		eventually(t, "devin herdr pane not registered", func() bool {
			return h.srv.isDevinHerdrPane(id, "w1:p1")
		})
		bigExec := pad + string(readDevinScreenFixture(t, "04-approve-exec.txt"))
		if len(bigExec) < 81*1024 {
			t.Fatalf("expected >=81 KB screen, got %d bytes", len(bigExec))
		}
		hd.setScreen(bigExec)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "get 81KB devin screen")
		if r.json()["cut"] != true {
			t.Fatalf("expected truncated screen (cut=true), got %v", r.json()["cut"])
		}
		if ro, _ := r.json()["approval_readonly"].(bool); !ro {
			t.Fatalf("expected approval_readonly=true for devin 81KB screen, got %v", r.json()["approval_readonly"])
		}
		dig, _ := r.json()["digest"].(string)
		rep := admin.do("POST", base+"reply", map[string]any{"digest": dig, "keys": []string{"enter"}})
		mustStatus(t, rep, 409, "devin 81KB reply must refuse")
		if rep.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
			t.Fatalf("devin 81KB reply = (%q, typed=%v), want %s and 0 keys", rep.code(), hd.typed(), errCodeApprovalTerminalOnly)
		}
	}

	// Part B: Generic >64 KiB truncated-screen digest + arrow-nav + cursor-hijack
	// protection preserved via Codex V2 call_id binding.
	const cxTruncSID = "11111111-2222-4333-8444-555555555501"
	cxTruncLog := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_trunc_1","arguments":"{\"cmd\":\"ls -la\"}"}}` + "\n"
	var cxTruncLogMu sync.Mutex
	cxTruncLogCur := cxTruncLog
	codexInstanceLogMu.Lock()
	prevCxTruncHook := codexInstanceLogHook
	codexInstanceLogHook = func(_ context.Context, _ *term.Session, _, _ string) ([]byte, bool) {
		cxTruncLogMu.Lock()
		defer cxTruncLogMu.Unlock()
		return []byte(cxTruncLogCur), true
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = prevCxTruncHook
		codexInstanceLogMu.Unlock()
	})
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": cxTruncSID}}},
		[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": cxTruncSID}}},
	)
	base, _ := herdrReplyEnv(t, h, admin, hd)

	codexOpt1 := strings.Join([]string{
		"Would you like to run the following command?",
		"  $ ls -la",
		"› 1. Yes, proceed (y)",
		"  2. Yes, and don't ask again for commands that start with `ls` (p)",
		"  3. No, and tell Codex what to do differently (esc)",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	codexOpt2 := strings.Replace(
		strings.Replace(codexOpt1, "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
		"  2. Yes, and don't ask again for commands that start with `ls` (p)", "› 2. Yes, and don't ask again for commands that start with `ls` (p)", 1,
	)
	codexOpt3 := strings.Replace(
		strings.Replace(codexOpt1, "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
		"  3. No, and tell Codex what to do differently (esc)", "› 3. No, and tell Codex what to do differently (esc)", 1,
	)

	// 1. Unchanged 81 KB screen (cursor already on option 1, keys=["enter"]): succeeds.
	hd.setScreen(pad + codexOpt1)
	r := admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "get 81KB codex screen")
	if r.json()["cut"] != true {
		t.Fatalf("expected truncated screen (cut=true), got %v", r.json()["cut"])
	}
	digest1, _ := r.json()["digest"].(string)
	inst1, _ := r.json()["instance_id"].(string)
	mustStatus(t, admin.do("POST", base+"reply", map[string]any{"digest": digest1, "instance_id": inst1, "choice": "Yes, proceed (y)", "keys": []string{"enter"}}), 200, "approve 81KB screen unchanged")
	if typed := hd.typed(); len(typed) != 1 || fmt.Sprint(typed[0]["keys"]) != "[enter]" {
		t.Fatalf("case 1 typed = %v, want single [enter]", typed)
	}

	// 2. Menu cursor changed before reply on 81 KB screen -> 409 menu_changed/already_answered, no extra keys sent.
	cxTruncLogMu.Lock()
	cxTruncLogCur = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_trunc_2","arguments":"{\"cmd\":\"ls -la\"}"}}` + "\n"
	cxTruncLogMu.Unlock()
	hd.setScreen(pad + codexOpt1)
	r2Scr := admin.do("GET", base+"screen", nil)
	mustStatus(t, r2Scr, 200, "get 81KB screen case 2")
	digest2, _ := r2Scr.json()["digest"].(string)
	inst2, _ := r2Scr.json()["instance_id"].(string)
	hd.setScreen(pad + codexOpt2)
	r = admin.do("POST", base+"reply", map[string]any{"digest": digest2, "instance_id": inst2, "choice": "Yes, proceed (y)", "keys": []string{"enter"}})
	mustStatus(t, r, 409, "changed 81KB screen")
	if r.code() != "menu_changed" && r.code() != "screen_changed" {
		t.Fatalf("case 2 code = %q, want menu_changed|screen_changed (%s)", r.code(), r.Body)
	}
	if len(hd.typed()) != 1 {
		t.Fatalf("case 2 must not send keys on menu_changed, typed=%v", hd.typed())
	}

	// 3. Unchanged 81 KB screen with arrow keys (option 3 -> option 1 = 2x up + enter):
	// arrow keys move cursor to option 1, re-read confirms option 1, Enter sent.
	cxTruncLogMu.Lock()
	cxTruncLogCur = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"t3"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_trunc_3","arguments":"{\"cmd\":\"ls -la\"}"}}` + "\n"
	cxTruncLogMu.Unlock()
	hd.mu.Lock()
	hd.sent = nil
	hd.screen = pad + codexOpt3
	hd.onKeys = func(keys []any) {
		if len(keys) == 2 && keys[0] == "up" {
			hd.screen = pad + codexOpt1
		}
	}
	hd.mu.Unlock()
	r = admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "get 81KB opt3 screen")
	digest3, _ := r.json()["digest"].(string)
	inst3, _ := r.json()["instance_id"].(string)
	mustStatus(t, admin.do("POST", base+"reply", map[string]any{"digest": digest3, "instance_id": inst3, "choice": "Yes, proceed (y)", "keys": []string{"up", "up", "enter"}}), 200, "approve 81KB screen with arrows")
	if typed := hd.typed(); len(typed) != 2 || fmt.Sprint(typed[0]["keys"]) != "[up up]" || fmt.Sprint(typed[1]["keys"]) != "[enter]" {
		t.Fatalf("case 3 typed = %v, want [up up] then [enter]", typed)
	}

	// 4. Cursor hijacked to option 2 (persistent allow) between arrow keys and Enter on 81 KB screen:
	// MUST return 409 menu_changed and MUST NOT send Enter or Esc.
	cxTruncLogMu.Lock()
	cxTruncLogCur = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"t4"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_trunc_4","arguments":"{\"cmd\":\"ls -la\"}"}}` + "\n"
	cxTruncLogMu.Unlock()
	hd.mu.Lock()
	hd.sent = nil
	hd.screen = "extra-line\n" + pad + codexOpt3
	hd.onKeys = func(keys []any) {
		if len(keys) == 2 && keys[0] == "up" {
			hd.screen = "extra-line\n" + pad + codexOpt2
		}
	}
	hd.mu.Unlock()
	r = admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "get 81KB hijack screen")
	digest4, _ := r.json()["digest"].(string)
	inst4, _ := r.json()["instance_id"].(string)
	r = admin.do("POST", base+"reply", map[string]any{"digest": digest4, "instance_id": inst4, "choice": "Yes, proceed (y)", "keys": []string{"up", "up", "enter"}})
	mustStatus(t, r, 409, "hijacked 81KB screen")
	extra4, _ := r.json()["extra"].(map[string]any)
	if r.code() != "menu_changed" && !(r.code() == "partial_sent" && extra4["detail"] == "menu_changed") {
		t.Fatalf("case 4 code = %q, want menu_changed or partial_sent(detail=menu_changed) (%s)", r.code(), r.Body)
	}
	for _, call := range hd.typed() {
		ks := fmt.Sprint(call["keys"])
		if strings.Contains(ks, "enter") || strings.Contains(ks, "esc") {
			t.Fatalf("case 4 must not send enter or esc after cursor moved to option 2: %v", hd.typed())
		}
	}
}

// Phase A: Devin itself refuses approval key replay with 409 approval_terminal_only
// (0 keys). The generic dial-wait cursor hijack & enterTyper dial failure
// protection in replyToPaneWithInstance is preserved below via Codex.
func TestHerdrDevinReplyDialWaitCursorHijack(t *testing.T) {
	// Part A: Devin refuses with 409 approval_terminal_only and sends 0 keys.
	{
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "devin", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "devin", "status": "blocked"}},
		)
		base, id := herdrReplyEnv(t, h, admin, hd)
		eventually(t, "devin herdr pane not registered", func() bool {
			return h.srv.isDevinHerdrPane(id, "w1:p1")
		})
		hd.setScreen(string(readDevinScreenFixture(t, "07b-approve-edit-deny-selected.txt")))
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "get devin screen")
		dig, _ := r.json()["digest"].(string)
		rep := admin.do("POST", base+"reply", map[string]any{"digest": dig, "keys": []string{"up", "up", "up", "enter"}})
		mustStatus(t, rep, 409, "devin reply refused in phase A")
		if rep.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
			t.Fatalf("devin reply = (%q, typed=%v), want %s and 0 keys", rep.code(), hd.typed(), errCodeApprovalTerminalOnly)
		}
	}

	// Part B: Generic dial-wait cursor hijack & enterTyper dial failure via Codex V2.
	const cxDialSID = "11111111-2222-4333-8444-555555555502"
	codexInstanceLogMu.Lock()
	prevCxDialHook := codexInstanceLogHook
	codexInstanceLogHook = func(_ context.Context, _ *term.Session, _, _ string) ([]byte, bool) {
		return []byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}` + "\n" +
			`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_dial_1","arguments":"{\"cmd\":\"ls -la\"}"}}` + "\n"), true
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = prevCxDialHook
		codexInstanceLogMu.Unlock()
	})
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": cxDialSID}}},
		[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": cxDialSID}}},
	)
	base, _ := herdrReplyEnv(t, h, admin, hd)

	codexOpt1 := strings.Join([]string{
		"Would you like to run the following command?",
		"  $ ls -la",
		"› 1. Yes, proceed (y)",
		"  2. Yes, and don't ask again for commands that start with `ls` (p)",
		"  3. No, and tell Codex what to do differently (esc)",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	codexOpt2 := strings.Replace(
		strings.Replace(codexOpt1, "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
		"  2. Yes, and don't ask again for commands that start with `ls` (p)", "› 2. Yes, and don't ask again for commands that start with `ls` (p)", 1,
	)
	codexOpt3 := strings.Replace(
		strings.Replace(codexOpt1, "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
		"  3. No, and tell Codex what to do differently (esc)", "› 3. No, and tell Codex what to do differently (esc)", 1,
	)

	origDial := herdrDialWaitFn
	t.Cleanup(func() { herdrDialWaitFn = origDial })

	// 1. Cursor starts on option 3; user picks option 1 (2x up + enter).
	// Arrow keys move cursor to option 1, then during enterTyper's DialWait
	// (dial #1 of herdrDialWaitFn) the cursor is moved to option 2 (persistent allow).
	// Final screen verification runs AFTER enterTyper connects and MUST reject
	// with 409 menu_changed without sending enter or esc.
	var dialCalls atomic.Int32
	hd.mu.Lock()
	hd.sent = nil
	hd.screen = codexOpt3
	hd.onKeys = func(keys []any) {
		if len(keys) == 2 && keys[0] == "up" {
			hd.screen = codexOpt1
		}
	}
	hd.mu.Unlock()

	r := admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "get codex opt3 screen")
	digest1, _ := r.json()["digest"].(string)
	inst1, _ := r.json()["instance_id"].(string)

	herdrDialWaitFn = func(ctx context.Context, client *ssh.Client, socket string, wait time.Duration) (*herdr.Client, error) {
		n := dialCalls.Add(1)
		if n == 1 {
			hd.setScreen(codexOpt2)
		}
		return origDial(ctx, client, socket, wait)
	}
	r = admin.do("POST", base+"reply", map[string]any{"digest": digest1, "instance_id": inst1, "choice": "Yes, proceed (y)", "keys": []string{"up", "up", "enter"}})
	mustStatus(t, r, 409, "cursor moved to option 2 during enterTyper dial wait")
	extraDial, _ := r.json()["extra"].(map[string]any)
	if r.code() != "menu_changed" && !(r.code() == "partial_sent" && extraDial["detail"] == "menu_changed") {
		t.Fatalf("dial-wait hijack code = %q, want menu_changed or partial_sent(detail=menu_changed) (%s)", r.code(), r.Body)
	}
	if dialCalls.Load() < 1 {
		t.Fatalf("expected at least 1 herdrDialWaitFn call, got %d", dialCalls.Load())
	}
	for _, call := range hd.typed() {
		ks := fmt.Sprint(call["keys"])
		if strings.Contains(ks, "enter") || strings.Contains(ks, "esc") {
			t.Fatalf("must not send enter or esc after dial-wait hijack: %v", hd.typed())
		}
	}

	// 2. Dial failure on enterTyper: returns error and sends NO enter/esc.
	herdrDialWaitFn = origDial
	dialCalls.Store(0)
	hd.mu.Lock()
	hd.sent = nil
	hd.screen = "line2\n" + codexOpt3
	hd.onKeys = func(keys []any) {
		if len(keys) == 2 && keys[0] == "up" {
			hd.screen = "line2\n" + codexOpt1
		}
	}
	hd.mu.Unlock()

	r = admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "get codex screen for dial failure")
	digest2, _ := r.json()["digest"].(string)
	inst2, _ := r.json()["instance_id"].(string)
	herdrDialWaitFn = func(ctx context.Context, client *ssh.Client, socket string, wait time.Duration) (*herdr.Client, error) {
		dialCalls.Add(1)
		return nil, errors.New("dial failed: channels busy")
	}
	r = admin.do("POST", base+"reply", map[string]any{"digest": digest2, "instance_id": inst2, "choice": "Yes, proceed (y)", "keys": []string{"up", "up", "enter"}})
	if r.Status < 400 {
		t.Fatalf("expected error status on enterTyper dial failure, got %d (%s)", r.Status, r.Body)
	}
	if dialCalls.Load() != 1 {
		t.Fatalf("expected 1 dial attempt on enterTyper failure, got %d", dialCalls.Load())
	}
	for _, call := range hd.typed() {
		ks := fmt.Sprint(call["keys"])
		if strings.Contains(ks, "enter") || strings.Contains(ks, "esc") {
			t.Fatalf("must not send enter or esc on dial failure: %v", hd.typed())
		}
	}
}

func TestHerdrUnboundRejectsClippedClaudeApproval(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked"}}
	hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked"}}

	clippedScreen := strings.Join([]string{
		" │ seen[q$x]=1; else seen[q$x]=; fi; done; echo done",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		"",
		" │ Claude Code can't be sure it read this command the way the shell will, so it can't rule out a dangerous",
		" │ removal. Read the command, and don't go ahead if you can't tell what it does.",
		" ⚠ Claude Code will automatically block this request in 1:26, to avoid holding up an unattended session",
		"",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" ↑ 5 more lines",
		" Tab to amend · Esc to cancel",
	}, "\n")
	hd.setScreen(clippedScreen)
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude"
	})

	rScr := admin.do("GET", base+"screen", nil)
	mustStatus(t, rScr, 200, "get clipped herdr screen")
	digClipped, _ := rScr.json()["digest"].(string)

	// 1. Clipped prompt quick-approve via unbound herdr endpoint MUST fail closed.
	rClip := admin.do("POST", base+"reply", map[string]any{"digest": digClipped, "keys": []string{"enter"}})
	mustStatus(t, rClip, 409, "clipped prompt on unbound herdr entry")
	if rClip.code() != errCodeApprovalTerminalOnly {
		t.Fatalf("clipped herdr reply code = %q, want %s (%s)", rClip.code(), errCodeApprovalTerminalOnly, rClip.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("expected 0 keys typed on clipped refusal, got %v", hd.typed())
	}

	// 2. Complete (unclipped) Claude prompt without a verified foreground
	//    process/log instance MUST also fail closed (Item 2), and succeeds once
	//    verified against the current session log.
	fullScreen := makeClaudeBashPromptScreen("echo full-visible-ok")
	hd.setScreen(fullScreen)
	rFullScr := admin.do("GET", base+"screen", nil)
	mustStatus(t, rFullScr, 200, "get full herdr screen")
	digFull, _ := rFullScr.json()["digest"].(string)
	rUnverified := admin.do("POST", base+"reply", map[string]any{"digest": digFull, "keys": []string{"enter"}})
	mustStatus(t, rUnverified, 409, "unverified claude prompt must fail closed")
	if rUnverified.code() != errCodeApprovalTerminalOnly {
		t.Fatalf("unverified claude reply code = %q, want %s (%s)", rUnverified.code(), errCodeApprovalTerminalOnly, rUnverified.Body)
	}
	const fullSID = "aaaaaaaa-1111-4111-8111-111111111111"
	const fullLog = "/home/user/.claude/projects/-work/" + fullSID + ".jsonl"
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			probed:        true,
			scanAt:        time.Now(),
			bootID:        "11111111-1111-4111-8111-111111111111",
			btime:         1700000000,
			hz:            100,
			fgClaudeCount: 1,
			fgClaude:      &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: fullSID, log: fullLog, herdrPane: pane, herdrSocket: sock},
			logBytes:      []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_full_ok","name":"Bash","input":{"command":"echo full-visible-ok"}}]}}` + "\n"),
			logOK:         true,
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})
	scrFull := admin.do("GET", base+"screen", nil).json()
	digFull, _ = scrFull["digest"].(string)
	instFull, _ := scrFull["instance_id"].(string)
	rFull := admin.do("POST", base+"reply", map[string]any{"digest": digFull, "instance_id": instFull, "keys": []string{"enter"}})
	mustStatus(t, rFull, 200, "full visible prompt with verified instance")
	if got := hd.typed(); len(got) != 1 || got[0]["keys"].([]any)[0] != "enter" {
		t.Fatalf("expected enter typed for verified full visible prompt, got %v", got)
	}
}

func TestHerdrDigitReplyReverifiesScreenBeforeSend(t *testing.T) {
	const digitSID = "aaaaaaaa-1111-4111-8111-111111111109"
	const digitLog = "/home/dev/.claude/projects/-work/" + digitSID + ".jsonl"
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			probed:        true,
			scanAt:        time.Now(),
			bootID:        "11111111-1111-4111-8111-111111111111",
			btime:         1700000000,
			hz:            100,
			fgClaudeCount: 1,
			fgClaude:      &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: digitSID, log: digitLog, herdrPane: pane, herdrSocket: sock},
			logBytes:      []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_digit_reverify","name":"Bash","input":{"command":"echo demo"}}]}}` + "\n"),
			logOK:         true,
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "claude", "agent_status": "blocked", "agent_session": map[string]any{"agent": "claude", "value": digitSID}}},
		[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "claude", "status": "blocked", "agent_session": map[string]any{"agent": "claude", "value": digitSID}}},
	)
	screenA := "────────────────────────────────────────\nBash command\n  echo demo\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	screenB := "────────────────────────────────────────\nBash command\n  echo demo\n\nDo you want to proceed?\n❯ 1. Yes\n  2. Always allow /work/demo\n\nEsc to cancel\n"
	goneScreen := "Done.\n$ \n"
	hd.setScreen(screenA)
	base, _ := herdrReplyEnv(t, h, admin, hd)

	// 1. Race: screen changes to a different menu between the initial read in
	// replyToPaneWithCheck and the pre-key re-read right before SendKeys.
	rScr := admin.do("GET", base+"screen", nil)
	mustStatus(t, rScr, 200, "get initial screen")
	digA, _ := rScr.json()["digest"].(string)
	instA, _ := rScr.json()["instance_id"].(string)

	var reads atomic.Int32
	hd.mu.Lock()
	hd.onRead = func(string) string {
		if reads.Add(1) == 1 {
			return screenA
		}
		return screenB
	}
	hd.mu.Unlock()

	rChanged := admin.do("POST", base+"reply", map[string]any{"digest": digA, "instance_id": instA, "keys": []string{"2"}, "choice": "No"})
	mustStatus(t, rChanged, 409, "herdr digit race menu changed")
	if rChanged.code() != "menu_changed" {
		t.Fatalf("herdr digit race code = %q, want menu_changed (%s)", rChanged.code(), rChanged.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("herdr digit race must not send keys, got %v", hd.typed())
	}
	if reads.Load() < 2 {
		t.Fatalf("expected at least 2 screen reads (initial + pre-key re-read), got %d", reads.Load())
	}

	// 2. Race: menu disappears before the pre-key re-read -> 409 screen_not_ready/menu_unreadable, 0 keys sent.
	reads.Store(0)
	hd.mu.Lock()
	hd.onRead = func(string) string {
		if reads.Add(1) == 1 {
			return screenA
		}
		return goneScreen
	}
	hd.mu.Unlock()

	rGone := admin.do("POST", base+"reply", map[string]any{"digest": digA, "instance_id": instA, "keys": []string{"2"}, "choice": "No"})
	mustStatus(t, rGone, 409, "herdr digit race menu unreadable")
	if rGone.code() != "menu_unreadable" && rGone.code() != "screen_not_ready" {
		t.Fatalf("herdr digit gone code = %q, want menu_unreadable|screen_not_ready (%s)", rGone.code(), rGone.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("herdr digit gone must not send keys, got %v", hd.typed())
	}

	// 3. Steady screen: re-read matches menuWant -> 200 OK and sends digit "2".
	reads.Store(0)
	hd.mu.Lock()
	hd.onRead = nil
	hd.screen = screenA
	hd.mu.Unlock()

	rOK := admin.do("POST", base+"reply", map[string]any{"digest": digA, "instance_id": instA, "keys": []string{"2"}, "choice": "No"})
	mustStatus(t, rOK, 200, "herdr digit steady screen")
	if got := hd.typed(); len(got) != 1 || got[0]["keys"].([]any)[0] != "2" {
		t.Fatalf("herdr digit steady typed = %v, want single key 2", got)
	}
}

func TestHerdrDigitAndEnterRejectChangedPromptSubjectOrCursor(t *testing.T) {
	const subjSID = "aaaaaaaa-1111-4111-8111-111111111110"
	const subjLog = "/home/dev/.claude/projects/-work/" + subjSID + ".jsonl"
	var probeReads atomic.Int32
	notifyTimingMu.Lock()
	prevSubjProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		n := probeReads.Add(1)
		logData := `{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_subj_a","name":"Bash","input":{"command":"echo task-alpha"}}]}}` + "\n"
		if n > 2 {
			// On final re-check inside POST /reply, toolu_subj_a was answered and replaced by toolu_subj_b.
			logData += `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_subj_a","content":"ok"}]}}` + "\n" +
				`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_subj_b","name":"Bash","input":{"command":"echo task-beta"}}]}}` + "\n"
		}
		return herdrClaudeProbeResult{
			probed:        true,
			scanAt:        time.Now(),
			bootID:        "11111111-1111-4111-8111-111111111111",
			btime:         1700000000,
			hz:            100,
			fgClaudeCount: 1,
			fgClaude:      &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: subjSID, log: subjLog, herdrPane: pane, herdrSocket: sock},
			logBytes:      []byte(logData),
			logOK:         true,
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevSubjProbe
		notifyTimingMu.Unlock()
	})

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "claude", "agent_status": "blocked", "agent_session": map[string]any{"agent": "claude", "value": subjSID}}},
		[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "claude", "status": "blocked", "agent_session": map[string]any{"agent": "claude", "value": subjSID}}},
	)
	cmdA := "────────────────────────────────────────\nBash command\n  echo task-alpha\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	cmdB := "────────────────────────────────────────\nBash command\n  echo task-beta\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	hd.setScreen(cmdA)
	base, _ := herdrReplyEnv(t, h, admin, hd)

	rScr := admin.do("GET", base+"screen", nil)
	mustStatus(t, rScr, 200, "get cmdA screen")
	digA, _ := rScr.json()["digest"].(string)
	instA, _ := rScr.json()["instance_id"].(string)

	// 1. Digit reply: Read 1 shows cmdA + "1. Yes", Read 2 swaps to cmdB + toolu_subj_b -> 409, 0 keys.
	var reads atomic.Int32
	hd.mu.Lock()
	hd.onRead = func(string) string {
		if reads.Add(1) == 1 {
			return cmdA
		}
		return cmdB
	}
	hd.mu.Unlock()

	probeReads.Store(1)
	rDigit := admin.do("POST", base+"reply", map[string]any{"digest": digA, "instance_id": instA, "keys": []string{"1"}, "choice": "Yes"})
	mustStatus(t, rDigit, 409, "herdr digit cmdA->cmdB")
	if rDigit.code() != "menu_changed" && rDigit.code() != "already_answered" && rDigit.code() != "instance_changed" {
		t.Fatalf("herdr digit cmdA->cmdB code = %q, want menu_changed|already_answered|instance_changed (%s)", rDigit.code(), rDigit.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("herdr digit cmdA->cmdB must not send keys, got %v", hd.typed())
	}

	// 2. Enter reply: Read 1 shows cmdA + "❯ 1. Yes", Read 2 swaps to cmdB + toolu_subj_b -> 409, 0 keys.
	reads.Store(0)
	probeReads.Store(1)
	rEnter := admin.do("POST", base+"reply", map[string]any{"digest": digA, "instance_id": instA, "keys": []string{"enter"}, "choice": "Yes"})
	mustStatus(t, rEnter, 409, "herdr enter cmdA->cmdB")
	if rEnter.code() != "menu_changed" && rEnter.code() != "already_answered" && rEnter.code() != "instance_changed" {
		t.Fatalf("herdr enter cmdA->cmdB code = %q, want menu_changed|already_answered|instance_changed (%s)", rEnter.code(), rEnter.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("herdr enter cmdA->cmdB must not send keys, got %v", hd.typed())
	}

	// 3. Digit reply: Read 2 moves cursor onto "Type something." -> 409 menu_changed, 0 keys.
	askOpt1 := "☐ Pick\nWhich option?\n\n❯ 1. Alpha\n  2. Beta\n  3. Type something.\n\nEnter to select · ↑/↓ to navigate · Esc to cancel\n"
	askOnOwn := strings.Replace(strings.Replace(askOpt1, "❯ 1. Alpha", "  1. Alpha", 1), "  3. Type something.", "❯ 3. Type something.", 1)
	const askSID = "dddddddd-4444-4444-8444-444444444455"
	const askLog = "/home/user/.claude/projects/-work/" + askSID + ".jsonl"
	notifyTimingMu.Lock()
	prevAskProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			probed:        true,
			scanAt:        time.Now(),
			bootID:        "11111111-1111-4111-8111-111111111111",
			btime:         1700000000,
			hz:            100,
			fgClaudeCount: 1,
			fgClaude:      &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: askSID, log: askLog, herdrPane: pane, herdrSocket: sock},
			logBytes:      []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_ask_pick","name":"AskUserQuestion","input":{"questions":[{"header":"Pick","question":"Which option?","options":[{"label":"Alpha"},{"label":"Beta"}]}]}}]}}` + "\n"),
			logOK:         true,
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevAskProbe
		notifyTimingMu.Unlock()
	})
	hd.mu.Lock()
	hd.onRead = nil
	hd.screen = askOpt1
	hd.mu.Unlock()
	scrAsk := admin.do("GET", base+"screen", nil).json()
	digAsk, _ := scrAsk["digest"].(string)
	instAsk, _ := scrAsk["instance_id"].(string)

	reads.Store(0)
	hd.mu.Lock()
	hd.onRead = func(string) string {
		if reads.Add(1) == 1 {
			return askOpt1
		}
		return askOnOwn
	}
	hd.mu.Unlock()
	rOwn := admin.do("POST", base+"reply", map[string]any{"digest": digAsk, "instance_id": instAsk, "keys": []string{"1"}, "choice": "Alpha"})
	mustStatus(t, rOwn, 409, "herdr digit cursor moved to Type something")
	if rOwn.code() != "menu_changed" {
		t.Fatalf("herdr digit cursor on Type something code = %q, want menu_changed (%s)", rOwn.code(), rOwn.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("herdr digit cursor on Type something must not send keys, got %v", hd.typed())
	}
}

func TestHerdrReplyRejectsDigitCombosZeroAndMissingChoice(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setScreen("plain shell output\n$ ")
	base, _ := herdrReplyEnv(t, h, admin, hd)
	digShell, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)

	// Item 2: multi-key digit arrays and standalone "0" are refused with 400 on plain shell screen.
	for name, keys := range map[string][]string{
		"down+digit":  {"down", "2"},
		"digit+enter": {"1", "enter"},
		"zero":        {"0"},
	} {
		r := admin.do("POST", base+"reply", map[string]any{"digest": digShell, "keys": keys})
		mustStatus(t, r, 400, name)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("rejected digit combos/zero must not send keys, got %v", hd.typed())
	}

	// Item 5: single digit without choice is refused with 409 menu_unreadable.
	curLog := []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_nochoice","name":"Bash","input":{"command":"pwd"}}]}}` + "\n")
	baseV2, _ := herdrReplyV2ClaudeEnv(t, h, admin, hd, func() []byte { return curLog })
	hd.setScreen("────────────────────────────────────────────────────────────\nBash command\n\n  pwd\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n")
	scrMenu := admin.do("GET", baseV2+"screen", nil).json()
	digMenu, _ := scrMenu["digest"].(string)
	instMenu, _ := scrMenu["instance_id"].(string)
	rNoChoice := admin.do("POST", baseV2+"reply", map[string]any{"digest": digMenu, "instance_id": instMenu, "keys": []string{"1"}})
	mustStatus(t, rNoChoice, 409, "digit reply without choice")
	if rNoChoice.code() != "menu_unreadable" {
		t.Fatalf("digit without choice code = %q, want menu_unreadable (%s)", rNoChoice.code(), rNoChoice.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("digit without choice must not send keys, got %v", hd.typed())
	}
}

func TestHerdrDigitReplyAgyReflowBetweenReads(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	narrow := strings.Join([]string{
		"Allow running this command?",
		"  /work/long-direct",
		"ory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-direct",
		"ory/bin/tool",
		"  3. Deny",
		"",
		"1-3 to select · Esc to cancel",
	}, "\n")
	wide := strings.Join([]string{
		"Allow running this command?",
		"  /work/long-directory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-directory/bin/tool",
		"  3. Deny",
		"",
		"1-3 to select · Esc to cancel",
	}, "\n")
	hd.setScreen(narrow)
	hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "blocked"}}
	hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "blocked"}}
	base, id := herdrReplyEnv(t, h, admin, hd)
	// Mark pane as agy so herdr runs agy screen parsing.
	h.srv.herdrSocks.setServer(id, "k-agy-reflow", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", Agent: "agy"}}}, time.Now()
	}, nil)

	scr := admin.do("GET", base+"screen", nil).json()
	if ro, _ := scr["approval_readonly"].(bool); !ro {
		t.Fatalf("agy screen must set approval_readonly=true, got %v", scr["approval_readonly"])
	}
	digNarrow, _ := scr["digest"].(string)
	var reads atomic.Int32
	hd.mu.Lock()
	hd.onRead = func(string) string {
		if reads.Add(1) == 1 {
			return narrow
		}
		return wide
	}
	hd.mu.Unlock()

	// Phase A: agy approval key replay is unconditionally refused (409 approval_terminal_only, 0 keys).
	r := admin.do("POST", base+"reply", map[string]any{
		"digest": digNarrow,
		"keys":   []string{"2"},
		"choice": "Always allow /work/long-directory/bin/tool",
	})
	mustStatus(t, r, 409, "agy approval reply refused in phase A")
	if r.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
		t.Fatalf("agy reflow reply = (%q, typed=%v), want %s and 0 keys", r.code(), hd.typed(), errCodeApprovalTerminalOnly)
	}
}

func TestHerdrReplyAgyWidenedRevealsOldOutput(t *testing.T) {
	// Phase A: agy approval cards are read-only (A+) and both single-digit and
	// Enter approval replies are refused with 409 approval_terminal_only (0 keys).
	narrow := strings.Join([]string{
		"Allow running this command?",
		"  /work/long-direct",
		"ory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-direct",
		"ory/bin/tool",
		"  3. Deny",
		"",
		"1-3 to select · Esc to cancel",
	}, "\n")
	wideWithOld := strings.Join([]string{
		"Built 14 targets in 2.3s.",
		"Allow running this command?",
		"  /work/long-directory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-directory/bin/tool",
		"  3. Deny",
		"",
		"1-3 to select · Esc to cancel",
	}, "\n")

	for _, tc := range []struct {
		name   string
		keys   []string
		choice string
	}{
		{"digit", []string{"2"}, "Always allow /work/long-directory/bin/tool"},
		{"enter", []string{"enter"}, "Allow once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			admin := h.admin()
			hd := newFakeHerdr(t)
			hd.setScreen(narrow)
			hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "blocked"}}
			hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "blocked"}}
			base, id := herdrReplyEnv(t, h, admin, hd)
			h.srv.herdrSocks.setServer(id, "k-agy-oldout-"+tc.name, 1, func() (*herdr.Snapshot, time.Time) {
				return &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", Agent: "agy"}}}, time.Now()
			}, nil)

			scr := admin.do("GET", base+"screen", nil).json()
			if ro, _ := scr["approval_readonly"].(bool); !ro {
				t.Fatalf("agy screen must set approval_readonly=true, got %v", scr["approval_readonly"])
			}
			digNarrow, _ := scr["digest"].(string)
			var reads atomic.Int32
			hd.mu.Lock()
			hd.onRead = func(string) string {
				if reads.Add(1) == 1 {
					return narrow
				}
				return wideWithOld
			}
			hd.mu.Unlock()

			r := admin.do("POST", base+"reply", map[string]any{
				"digest": digNarrow,
				"keys":   tc.keys,
				"choice": tc.choice,
			})
			mustStatus(t, r, 409, "agy approval reply refused in phase A")
			if r.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
				t.Fatalf("agy %s reply = (%q, typed=%v), want %s and 0 keys", tc.name, r.code(), hd.typed(), errCodeApprovalTerminalOnly)
			}
		})
	}
}

func TestHerdrAlertQuickReplyRefusesSwappedIdenticalInstanceOnFinalRead(t *testing.T) {
	// Review3 #1: First `pwd` approval (toolu_pwd_1) passes the initial still()
	// check; before the final pre-key re-read it is answered in the terminal and
	// replaced by an identical-looking second `pwd` approval (toolu_pwd_2).
	// The final pre-key check MUST re-verify the bound instance ID and refuse 410.
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	pwdScreen := strings.Join([]string{
		"────────────────────────────────────────",
		"Bash command",
		"  pwd",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"",
		"Esc to cancel",
	}, "\n")
	hd.setScreen(pwdScreen)
	hd.agents = []any{map[string]any{
		"pane_id":      "w1:p1",
		"agent":        "claude",
		"agent_status": "blocked",
	}}
	hd.panes = hd.agents
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude" && hp.AgentStatus == herdr.StatusBlocked
	})

	dig, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	tag := waitTagPrefix(id) + "w1-p1"

	var logMu sync.Mutex
	curLog := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_pwd_1","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	var logReads atomic.Int32
	notifyTimingMu.Lock()
	prevLogHook := alertInstanceLogHook
	alertInstanceLogHook = func(_ *term.Session, _ string) ([]byte, bool) {
		n := logReads.Add(1)
		logMu.Lock()
		defer logMu.Unlock()
		// After the initial still() check (call 1), simulate terminal answering
		// toolu_pwd_1 and Claude showing an identical second `pwd` approval toolu_pwd_2.
		if n == 2 {
			curLog += `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_pwd_1","content":"/work"}]}}` + "\n" +
				`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_pwd_2","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
		}
		return []byte(curLog), true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		alertInstanceLogHook = prevLogHook
		notifyTimingMu.Unlock()
	})

	w1 := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag:        tag,
		wait:       w1,
		user:       me,
		session:    id,
		pane:       "w1:p1",
		agent:      "claude",
		digest:     dig,
		token:      "tok-pwd-final-swap",
		keys:       map[string]bool{"1": true, "2": true},
		choices:    map[string]string{"1": "Yes", "2": "No"},
		instanceID: "toolu_pwd_1",
		promptKind: string(convo.PromptKindClaudePermission),
		promptTool: "Bash command",
		logPath:    "/tmp/claude-pwd.jsonl",
	}, func() bool { return true })

	r := admin.do("POST", "/api/alerts/answer", map[string]any{"token": "tok-pwd-final-swap", "key": "1"})
	mustStatus(t, r, 410, "disabled push quick-reply must return 410 alert_gone")
	if got := hd.typed(); len(got) != 0 {
		t.Fatalf("disabled push quick-reply must not type keys, got %v", got)
	}
	_ = logReads.Load()
}

func TestHerdrDialogRefusesStaleIdenticalClaudeInstanceAndMissingInstanceID(t *testing.T) {
	const r4SID = "aaaaaaaa-4444-4444-8444-444444444404"
	logPath := "/home/dev/.claude/projects/-work/" + r4SID + ".jsonl"
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	pwdScreen := "────────────────────────────────────────\nBash command\n  pwd\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	hd.setScreen(pwdScreen)
	hd.agents = []any{map[string]any{
		"pane_id":       "w1:p1",
		"agent":         "claude",
		"agent_status":  "blocked",
		"terminal_id":   "term-r4",
		"agent_session": map[string]any{"agent": "claude", "value": r4SID},
	}}
	hd.panes = hd.agents
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude" && agentSession(hp) == r4SID
	})
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 100, 200, "claude", r4SID, logPath, "term-r4", time.Now())
	st := h.srv.convos.get(id + "\x00w1:p1")
	st.mu.Lock()
	st.log = logPath
	st.mu.Unlock()

	var next atomic.Bool
	log1 := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_review4_1","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	log2 := log1 +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_review4_1","content":"/work"}]}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_review4_2","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	notifyTimingMu.Lock()
	saved := alertInstanceLogHook
	alertInstanceLogHook = func(_ *term.Session, _ string) ([]byte, bool) {
		if next.Load() {
			return []byte(log2), true
		}
		return []byte(log1), true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		alertInstanceLogHook = saved
		notifyTimingMu.Unlock()
	})

	// 1. Opening dialog binds instance_id = toolu_review4_1.
	shown := admin.do("GET", base+"screen", nil).json()
	dig, _ := shown["digest"].(string)
	inst1, _ := shown["instance_id"].(string)
	if inst1 != "toolu_review4_1" {
		t.Fatalf("GET screen instance_id = %q, want toolu_review4_1 (body=%v)", inst1, shown)
	}

	// 2. Legacy client omitting instance_id on a Claude tool approval MUST be refused fail-closed.
	rLegacy := admin.do("POST", base+"reply", map[string]any{"digest": dig, "keys": []string{"1"}, "choice": "Yes"})
	mustStatus(t, rLegacy, 409, "legacy reply without instance_id")
	if rLegacy.code() != errCodeApprovalTerminalOnly {
		t.Fatalf("legacy reply code = %q, want %s (%s)", rLegacy.code(), errCodeApprovalTerminalOnly, rLegacy.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("legacy reply must send 0 keys, got %v", hd.typed())
	}

	// 3. Terminal answers toolu_review4_1 and Claude displays an identical pwd prompt (toolu_review4_2).
	//    Clicking the stale dialog button (carrying toolu_review4_1) MUST be refused 409 (0 keys).
	next.Store(true)
	rStale := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": inst1, "keys": []string{"1"}, "choice": "Yes"})
	mustStatus(t, rStale, 409, "stale dialog button on identical new Claude instance")
	if rStale.code() != "already_answered" && rStale.code() != "instance_changed" && rStale.code() != "cannot_verify" {
		t.Fatalf("stale dialog code = %q, want already_answered|instance_changed (%s)", rStale.code(), rStale.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("stale dialog must send 0 keys, got %v", hd.typed())
	}

	// 4. Fresh dialog read binds toolu_review4_2 and succeeds.
	shown2 := admin.do("GET", base+"screen", nil).json()
	inst2, _ := shown2["instance_id"].(string)
	if inst2 != "toolu_review4_2" {
		t.Fatalf("second GET screen instance_id = %q, want toolu_review4_2", inst2)
	}
	rFresh := admin.do("POST", base+"reply", map[string]any{"digest": shown2["digest"], "instance_id": inst2, "keys": []string{"1"}, "choice": "Yes"})
	mustStatus(t, rFresh, 200, "fresh dialog button with matching instance_id")
	if got := hd.typed(); len(got) != 1 || got[0]["keys"].([]any)[0] != "1" {
		t.Fatalf("fresh dialog typed = %v, want [1]", got)
	}

	// 5. Duplicate submit of the SAME instance (toolu_review4_2) within 10s -> 409 already_answered.
	rDup := admin.do("POST", base+"reply", map[string]any{"digest": shown2["digest"], "instance_id": inst2, "keys": []string{"1"}, "choice": "Yes"})
	mustStatus(t, rDup, 409, "duplicate submit of same instance within 10s")
	if rDup.code() != "already_answered" || len(hd.typed()) != 1 {
		t.Fatalf("duplicate same-instance submit = (%q, typed=%v), want already_answered and 1 key total", rDup.code(), hd.typed())
	}

	// 6. A NEW identical-screen approval (toolu_review4_3) arrives within 10s after
	//    answering toolu_review4_2 through Corral: submitting with the new instance_id
	//    MUST succeed and NOT be blocked as already_answered.
	log3 := log2 +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_review4_2","content":"/work"}]}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_review4_3","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	notifyTimingMu.Lock()
	alertInstanceLogHook = func(_ *term.Session, _ string) ([]byte, bool) {
		return []byte(log3), true
	}
	notifyTimingMu.Unlock()
	shown3 := admin.do("GET", base+"screen", nil).json()
	inst3, _ := shown3["instance_id"].(string)
	if inst3 != "toolu_review4_3" || shown3["digest"] != shown2["digest"] {
		t.Fatalf("third GET screen = (inst=%q, dig=%v), want toolu_review4_3 with identical digest", inst3, shown3["digest"])
	}
	rNext := admin.do("POST", base+"reply", map[string]any{"digest": shown3["digest"], "instance_id": inst3, "keys": []string{"1"}, "choice": "Yes"})
	mustStatus(t, rNext, 200, "new identical-screen instance within 10s must not be blocked as already_answered")
	if got := hd.typed(); len(got) != 2 || got[1]["keys"].([]any)[0] != "1" {
		t.Fatalf("new identical-screen instance typed = %v, want 2 keys", got)
	}
}

func TestHerdrAgyNotificationQuickReplyMatchesRecentScrollback(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	visible := strings.Join([]string{
		"──────────────────────────────",
		"Run this command?",
		"  pwd",
		"❯ 1. Yes, run",
		"     command",
		"  2. No, cancel",
		"esc to cancel",
	}, "\n")
	hd.setScreen(visible)
	hd.setRecent("Previous turn completed.\n" + visible)
	hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "blocked"}}
	hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "blocked"}}
	_, id := herdrReplyEnv(t, h, admin, hd)
	pane := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusBlocked}
	h.srv.herdrSocks.setServer(id, "review4-agy-notify", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{pane}}, time.Now()
	}, nil)

	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatal(err)
	}
	w, dig, raw := h.srv.readWaitAskScreen(sess, pane)
	if !w.complete || len(w.menu) != 2 || w.menu[0].label != "Yes, run command" {
		t.Fatalf("expected complete agy notification: %+v / %q", w, raw)
	}
	tag := waitTagPrefix(id) + "w1-p1"
	wait := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag:     tag,
		wait:    wait,
		user:    me,
		session: id,
		pane:    pane.ID,
		agent:   "agy",
		digest:  dig,
		token:   "agy-review4-ok",
		keys:    map[string]bool{"1": true},
		choices: map[string]string{"1": w.menu[0].label},
	}, func() bool { return true })

	r := admin.do("POST", "/api/alerts/answer", map[string]any{"token": "agy-review4-ok", "key": "1"})
	mustStatus(t, r, 410, "push quick-reply disabled for agy alert")
	if got := hd.typed(); len(got) != 0 {
		t.Fatalf("disabled agy quick reply typed = %v, want empty", got)
	}
}

func TestHerdrOpenCodeHorizontalPermissionEnter(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	defer func() { convo.MenuEnterRepaintPause = origPause }()

	ocPlain := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ echo needs-ok\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	ocAllowOnceAnsi := strings.Replace(ocPlain, "Allow once", "\x1b[7mAllow once\x1b[0m", 1)
	ocAlwaysAnsi := strings.Replace(ocPlain, "Always allow", "\x1b[7mAlways allow\x1b[0m", 1)
	ocRejectAnsi := strings.Replace(ocPlain, "Reject", "\x1b[7mReject\x1b[0m", 1)

	const ocSID = "ses_v25horiz12"
	dbPath := p5MakeOCV25DB(t, ocSID, []map[string]any{
		{"type": "tool", "id": "call_oc_horiz_1", "tool": "bash", "state": map[string]any{"status": "running", "input": map[string]any{"command": "echo needs-ok"}}},
	}, "")
	env := setupP5OCHerdr(t, true, true, "v25", ocSID, dbPath, ocPlain, 500, 600)
	h, admin, hd, base, id := env.h, env.admin, env.hd, env.base, env.id
	pane := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "opencode",
		AgentStatus:  herdr.StatusBlocked,
		TerminalID:   "term-oc-p5",
		AgentSession: &herdr.AgentSessionInfo{Agent: "opencode", Value: ocSID},
	}

	// 1. Plain screen with NO ANSI highlight -> GET screen omits focused_choice and POST Enter refuses 409, 0 keys.
	shownPlain := admin.do("GET", base+"screen", nil).json()
	digPlain, _ := shownPlain["digest"].(string)
	if fc, _ := shownPlain["focused_choice"].(string); fc != "" {
		t.Fatalf("plain OpenCode screen must not report focused_choice, got %q", fc)
	}
	rPlain := admin.do("POST", base+"reply", map[string]any{"digest": digPlain, "keys": []string{"enter"}})
	mustStatus(t, rPlain, 409, "OpenCode plain screen without highlight must refuse")
	if (rPlain.code() != "menu_unreadable" && rPlain.code() != errCodeApprovalTerminalOnly && rPlain.code() != "screen_not_ready") || len(hd.typed()) != 0 {
		t.Fatalf("OpenCode plain Enter = (%q, typed=%v), want menu_unreadable|approval_terminal_only|screen_not_ready and 0 keys", rPlain.code(), hd.typed())
	}

	// 2. Dialog opens when ANSI highlights "Allow once" -> GET screen records focused_choice="Allow once" and instance_id.
	hd.setScreen(ocAllowOnceAnsi)
	shown := admin.do("GET", base+"screen", nil).json()
	dig, _ := shown["digest"].(string)
	instID, _ := shown["instance_id"].(string)
	focused, _ := shown["focused_choice"].(string)
	if focused != "Allow once" || instID != "call_oc_horiz_1" {
		t.Fatalf("GET screen focused_choice=%q instance_id=%q, want Allow once / call_oc_horiz_1 (body=%v)", focused, instID, shown)
	}

	// 3. Bare Enter without choice is refused fail-closed even when ANSI highlight is readable.
	rNoChoice := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": instID, "keys": []string{"enter"}})
	mustStatus(t, rNoChoice, 409, "OpenCode targetless Enter must refuse")
	if rNoChoice.code() != "menu_unreadable" || len(hd.typed()) != 0 {
		t.Fatalf("OpenCode targetless Enter = (%q, typed=%v), want menu_unreadable and 0 keys", rNoChoice.code(), hd.typed())
	}

	// 4. User switches focus in terminal from "Allow once" -> "Always allow" AFTER dialog opened
	//    and BEFORE clicking Enter (plain text & digest stay identical!). Submitting with the
	//    dialog's recorded target ("Allow once") MUST be refused 409 menu_changed, 0 keys.
	hd.setScreen(ocAlwaysAnsi)
	rSwitchedBeforeClick := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": instID, "keys": []string{"enter"}, "choice": focused})
	mustStatus(t, rSwitchedBeforeClick, 409, "OpenCode focus switched after open and before click")
	if rSwitchedBeforeClick.code() != "menu_changed" || len(hd.typed()) != 0 {
		t.Fatalf("OpenCode focus switched before click = (%q, typed=%v), want menu_changed and 0 keys", rSwitchedBeforeClick.code(), hd.typed())
	}

	// 5. Highlight shifts between POST's first read and final read ("Allow once" -> "Reject") -> 409 menu_changed, 0 keys.
	var reads atomic.Int32
	hd.mu.Lock()
	hd.onRead = func(string) string {
		if reads.Add(1) == 1 {
			return ocAllowOnceAnsi
		}
		return ocRejectAnsi
	}
	hd.mu.Unlock()
	rShift := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": instID, "keys": []string{"enter"}, "choice": focused})
	mustStatus(t, rShift, 409, "OpenCode highlight moved before Enter")
	if rShift.code() != "menu_changed" || len(hd.typed()) != 0 {
		t.Fatalf("OpenCode shifted highlight = (%q, typed=%v), want menu_changed and 0 keys", rShift.code(), hd.typed())
	}

	// 6. Steady ANSI-highlighted OpenCode horizontal permission menu with matching choice -> 200 OK and sends Enter.
	hd.mu.Lock()
	hd.onRead = nil
	hd.screen = ocAllowOnceAnsi
	hd.mu.Unlock()
	rOK := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": instID, "keys": []string{"enter"}, "choice": focused})
	mustStatus(t, rOK, 200, "OpenCode horizontal permission Enter")
	if got := hd.typed(); len(got) != 1 || got[0]["keys"].([]any)[0] != "enter" {
		t.Fatalf("OpenCode horizontal typed = %v, want [enter]", got)
	}

	// 7. Mid-flight TerminalID change invalidates bound v25 evidence before Enter -> 409 approval_terminal_only, 0 extra keys.
	ocAllowOnceAnsi2 := strings.Replace(ocAllowOnceAnsi, "echo needs-ok", "echo needs-ok-2", 1)
	switchedPane := pane
	switchedPane.TerminalID = "term-oc-switched"
	hd.mu.Lock()
	hd.sent = nil
	hd.screen = ocAllowOnceAnsi2
	hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "opencode", "agent_status": "blocked", "terminal_id": "term-oc-switched", "agent_session": map[string]any{"agent": "opencode", "value": ocSID}}}
	hd.agents = hd.panes
	hd.mu.Unlock()
	h.srv.herdrSocks.setServer(id, "review4-opencode-switched", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{switchedPane}}, time.Now()
	}, nil)
	dig2, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rSwitched := admin.do("POST", base+"reply", map[string]any{"digest": dig2, "instance_id": instID, "keys": []string{"enter"}, "choice": focused})
	mustStatus(t, rSwitched, 409, "OpenCode switched TerminalID must refuse")
	if rSwitched.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
		t.Fatalf("OpenCode switched TerminalID = (%q, typed=%v), want %s and 0 keys", rSwitched.code(), hd.typed(), errCodeApprovalTerminalOnly)
	}
}

func TestHerdrReplyFakeRejectsNullKeys(t *testing.T) {
	hd := newFakeHerdr(t)
	conn, err := net.Dial("unix", hd.path)
	if err != nil {
		t.Fatalf("dial fakeHerdr: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte(`{"id":"1","method":"pane.send_input","params":{"pane_id":"w1:p1","text":"a","keys":null}}` + "\n")); err != nil {
		t.Fatalf("write request: %v", err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var resp struct {
		ID    string `json:"id"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("unmarshal response %q: %v", string(line), err)
	}
	if resp.Error == nil || resp.Error.Code != "invalid_request" {
		t.Fatalf("expected invalid_request error for keys:null, got %s", string(line))
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("fakeHerdr recorded rejected send_input: %v", hd.typed())
	}
}
