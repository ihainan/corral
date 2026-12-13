package web

import (
	"context"
	"github.com/ihainan/corral/internal/herdr"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCodexTitleParts(t *testing.T) {
	for _, c := range []struct {
		agent, title, cwd, thread string
		bare                      bool
	}{
		{"codex", "调研项目最新进展 | AI", "/home/u/Projects/AI", "调研项目最新进展", false},
		{"codex", "AI", "/home/u/Projects/AI", "", true},
		{"codex", "", "/home/u/Projects/AI", "", true},
		{"codex", "  ⠋ AI", "/home/u/Projects/AI", "", true},
		{"codex", "Acme-Agent-Platform-...", "/home/u/AI/Acme-Agent-Platform-dev2", "", true},
		{"codex", "修 bug | Acme-Agent-Platform-…", "/home/u/AI/Acme-Agent-Platform-dev2", "修 bug", false},
		{"codex", "a | b | AI", "/x/AI", "a | b", false},
		{"codex", "下载全季 | Movie", "/home/u/smb/Movie/", "下载全季", false},
		{"codex", "something else", "/x/AI", "", false}, // (a title of its own: as it is)
		{"codex", "fix | Other", "/x/AI", "", false},    // (not its folder)
		{"codex", "home", "/home/u", "", false},         // (a home folder names no project)
		{"codex-cli", "AI", "/x/AI", "", true},
		{"claude", "AI", "/x/AI", "", false},   // (not a Codex)
		{"codex", "Z-...", "/x/AB", "", false}, // (cut short, not of it)
		{"codex", "...", "/x/AB", "", false},
		// Codex 0.177 status segments (Action Required blink states, spinner frames, run-state words).
		{"codex", "[ ! ] Action Required | 运行外部 touch 命令 | cxtest", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "[ . ] Action Required | 运行外部 touch 命令 | cxtest", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "[ ! ] Action Required | cxtest", "/home/u/cxtest", "", true},
		{"codex", "[ . ] Action Required | cxtest", "/home/u/cxtest", "", true},
		{"codex", "[ ! ] Action Required", "/home/u/cxtest", "", true},
		{"codex", "[ . ] Action Required", "/home/u/cxtest", "", true},
		{"codex", "运行外部 touch 命令 | cxtest | [ ! ] Action Required", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "cxtest | [ . ] Action Required", "/home/u/cxtest", "", true},
		{"codex", "⠋ | 运行外部 touch 命令 | cxtest", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "⠋ | cxtest", "/home/u/cxtest", "", true},
		{"codex", "运行外部 touch 命令 | cxtest | ⠙", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "◐ | 运行外部 touch 命令 | cxtest", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "· | cxtest", "/home/u/cxtest", "", true},
		{"codex", "✳ | 调研 | AI", "/x/AI", "调研", false},
		{"codex", "Ready | 运行外部 touch 命令 | cxtest", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "Working | 运行外部 touch 命令 | cxtest", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "Thinking | 运行外部 touch 命令 | cxtest", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "Working | cxtest", "/home/u/cxtest", "", true},
		{"codex", "Ready | cxtest", "/home/u/cxtest", "", true},
		{"codex", "Thinking | cxtest", "/home/u/cxtest", "", true},
		{"codex", "运行外部 touch 命令 | cxtest | Working", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "cxtest | Ready", "/home/u/cxtest", "", true},
		{"codex", "[ ! ] Action Required | Working | 运行外部 touch 命令 | cxtest", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "运行外部 touch 命令 | cxtest | Thinking | ⠹", "/home/u/cxtest", "运行外部 touch 命令", false},
		{"codex", "[ ! ] Action Required | a | b | cxtest", "/home/u/cxtest", "a | b", false},
		{"codex", "[ . ] Action Required | 修 bug | Acme-Agent-Platform-…", "/home/u/AI/Acme-Agent-Platform-dev2", "修 bug", false},
		{"codex", "[ ! ] Action Required | Acme-Agent-Platform-...", "/home/u/AI/Acme-Agent-Platform-dev2", "", true},
		// Conservative: unknown extra segments are not dropped or guessed from.
		{"codex", "gpt-5 | 运行外部 touch 命令 | cxtest", "/home/u/cxtest", "gpt-5 | 运行外部 touch 命令", false},
		{"codex", "运行外部 touch 命令 | cxtest | main", "/home/u/cxtest", "", false},
		{"codex", "运行外部 touch 命令 | Working | cxtest", "/home/u/cxtest", "运行外部 touch 命令 | Working", false},
		{"codex", "[ ! ] Action Required | Other", "/home/u/cxtest", "", false},
		{"codex", "Working | Other", "/home/u/cxtest", "", false},
		{"codex", "运行外部 touch 命令 | Working", "/home/u/cxtest", "", false},
		{"codex", "[ ? ] Action Required | 运行外部 touch 命令 | cxtest", "/home/u/cxtest", "[ ? ] Action Required | 运行外部 touch 命令", false},
	} {
		th, b := codexTitleParts(c.agent, c.title, c.cwd)
		if th != c.thread || b != c.bare {
			t.Errorf("%q %q %q: %q %v, want %q %v", c.agent, c.title, c.cwd, th, b, c.thread, c.bare)
		}
	}
}

func TestCodexName(t *testing.T) {
	long := strings.Repeat("字", 100)
	for _, c := range []struct{ name, title, first, want string }{
		{"命名", "标题", "第一句", "命名"},
		{"", "标题", "第一句", "标题"},
		{"  ", "", "第一句", "第一句"},
		{"", "[Image #1] 检查红圈问题。\n\n[external unsupported block: image]", "", "检查红圈问题。"},
		{"", "\n\n  第二行  有\t空白 \n第三行", "", "第二行 有 空白"},
		{"", "[Image #1]\n[Image #2]", "看这两张图", "看这两张图"},
		{"", long, "", strings.Repeat("字", codexNameRunes-1) + "…"},
		{"", "", "", ""},
	} {
		if got := codexName(c.name, c.title, c.first); got != c.want {
			t.Errorf("%q %q %q: %q, want %q", c.name, c.title, c.first, got, c.want)
		}
	}
}

func TestParseCodexPanes(t *testing.T) {
	const a = "01a1cd3b-8a27-75f1-ba56-dd9f7f22cd01"
	const b = "01a1cd3b-8685-7b23-9bfc-b218af59d6d1"
	rec := func(f ...string) string {
		return strings.Join(append(f, "1", "0", "argv", "0", "sub2api.example.org", "0", "\x02"), "\x1f") + "\x00"
	}
	out := rec("w2:p1", "965934", "69873389", "1794460425000", "/home/u/AI", a, "/home/u/.codex/sessions/2026/11/12/rollout-2026-11-12T08-49-53-"+a+".jsonl", "", "[Image #1] 检查红圈", "first") +
		rec("w3:p1", "100", "200", "0", "/home/u/AI", b, "/home/u/.codex/sessions/x/rollout-1-"+a+".jsonl", "named", "t", "f") + // (a log of another thread)
		rec("w4:p1", "101", "201", "0", "/x", b, "/home/u/.codex/sessions/../../etc/rollout-1-"+b+".jsonl", "", "", "") + // (a path leaving its folder)
		rec("w5:p1", "102", "202", "0", "/x", b, "/home/u/.codex/sessions/x/rollout-1-"+b+"_2.jsonl", "", "", "") + // (a segment)
		rec("w6:p1", "103", "203", "0", "/x", "", "", "", "", "") + // (no thread known)
		rec("w7:p1", "104", "204", "0", "/x", a, "", "", "", "") + rec("w7:p1", "105", "205", "0", "/x", b, "", "", "", "") + // (two in one pane)
		rec("bad pane", "1", "2", "0", "/x", a, "", "", "", "") +
		rec("w8:p1", "0", "2", "0", "/x", a, "", "", "", "") + // (no process)
		rec("%12", "106", "206", "0", "/x", a, "", "", "", "") + // (a tmux pane's)
		rec("%1x", "107", "207", "0", "/x", a, "", "", "", "") +
		"w9:p1\x1fshort\x00"
	got := parseCodexPanes(out)
	if w := got["w2:p1"]; w.Via != "sub2api.example.org" || !w.FG || w.PID != 965934 || w.Start != 69873389 || w.Started != 1794460425000 || w.Thread != a || !strings.HasSuffix(w.Path, a+".jsonl") || w.Cwd != "/home/u/AI" {
		t.Fatalf("w2: %+v", w)
	}
	if got["w3:p1"].Path != "" || got["w4:p1"].Path != "" || got["w5:p1"].Path == "" || got["w6:p1"].Thread != "" {
		t.Fatalf("paths: %+v %+v %+v %+v", got["w3:p1"], got["w4:p1"], got["w5:p1"], got["w6:p1"])
	}
	if got["%12"].PID != 106 || got["%1x"].PID != 0 {
		t.Fatalf("tmux panes: %+v %+v", got["%12"], got["%1x"])
	}
	if !got["w7:p1"].Several || got["w7:p1"].Thread != "" {
		t.Fatalf("two in a pane: %+v", got["w7:p1"])
	}
	if _, ok := got["bad pane"]; ok {
		t.Fatal("a bad pane id taken")
	}
	if _, ok := got["w8:p1"]; ok {
		t.Fatal("no process taken")
	}
	known := parseCodexPanes(strings.Join([]string{"w9:p1", "1", "2", "0", "/x", "", "", "", "", "", "1", "0", "", "0", "=", "0", "调研 | AI"}, "\x1f") + "\x00")["w9:p1"]
	if !known.viaKnown || known.Via != "" || !known.titleRead || known.TitleNow != "调研 | AI" {
		t.Fatalf("a known endpoint: %+v", known)
	}
	if bad := parseCodexPanes(strings.Join([]string{"w9:p1", "1", "2", "0", "/x", "", "", "", "", "", "1", "0", "", "0", "evil host;rm", "x", "\x02"}, "\x1f") + "\x00")["w9:p1"]; bad.Via != "" || bad.SameName != 99 || bad.titleRead {
		t.Fatalf("a host not a host: %+v", bad)
	}
	names := codexNames(got)
	if names["w2:p1"] != "检查红圈" || names["w3:p1"] != "named" || names["w7:p1"] != "" || len(names) != 2 {
		t.Fatalf("names %v", names)
	}
}

func TestCodexTitleAgrees(t *testing.T) {
	for _, c := range []struct {
		title, cwd, name string
		want             bool
	}{
		{"调研项目最新进展 | AI", "/x/AI", "调研项目最新进展", true},
		{"⠋ 调研项目最新进展 | AI", "/x/AI", "调研项目最新进展", true},
		{"AI", "/x/AI", "", true},                    // (no name: the folder alone)
		{"AI", "/x/AI", "named since", false},        // (a thread with a name, its title bare: another one)
		{"新会话 | AI", "/x/AI", "调研项目最新进展", false},     // (another thread: /new, /resume)
		{"新会话 | AI", "/x/AI", "", false},             // (a name where the thread has none)
		{"调研项目最... | AI", "/x/AI", "调研项目最新进展", true}, // (cut short)
		{"something else", "/x/AI", "x", false},      // (a title of another form)
		{"[ ! ] Action Required | 运行外部 touch 命令 | cxtest", "/x/cxtest", "运行外部 touch 命令", true},
		{"[ . ] Action Required | 运行外部 touch 命令 | cxtest", "/x/cxtest", "运行外部 touch 命令", true},
		{"[ ! ] Action Required | cxtest", "/x/cxtest", "", true},
		{"[ . ] Action Required | cxtest", "/x/cxtest", "", true},
		{"[ ! ] Action Required | cxtest", "/x/cxtest", "运行外部 touch 命令", false},
		{"[ ! ] Action Required | 别的 | cxtest", "/x/cxtest", "运行外部 touch 命令", false},
		{"[ ! ] Action Required | 运行外部... | cxtest", "/x/cxtest", "运行外部 touch 命令", true},
		{"运行外部 touch 命令 | cxtest | [ ! ] Action Required", "/x/cxtest", "运行外部 touch 命令", true},
		{"⠋ | 运行外部 touch 命令 | cxtest", "/x/cxtest", "运行外部 touch 命令", true},
		{"⠋ | cxtest", "/x/cxtest", "", true},
		{"Working | 运行外部 touch 命令 | cxtest", "/x/cxtest", "运行外部 touch 命令", true},
		{"Ready | cxtest", "/x/cxtest", "", true},
		{"Thinking | 运行外部 touch 命令 | cxtest", "/x/cxtest", "运行外部 touch 命令", true},
		{"gpt-5 | 运行外部 touch 命令 | cxtest", "/x/cxtest", "运行外部 touch 命令", false},
		{"运行外部 touch 命令 | cxtest | main", "/x/cxtest", "运行外部 touch 命令", false},
	} {
		if got := codexTitleAgrees(c.title, c.cwd, c.name); got != c.want {
			t.Errorf("%q %q %q: %v", c.title, c.cwd, c.name, got)
		}
	}
}

// Looked for only while a pane's title is bare: soon after it comes to be,
// told to that pane's summary; let go once its title names its thread.
func TestCodexTitler(t *testing.T) {
	var scans atomic.Int32
	c := newCodexTitler(func(context.Context) (map[string]string, error) {
		scans.Add(1)
		return map[string]string{"w1:p1": "检查红圈", "w9:p1": "another"}, nil
	})
	c.every = time.Hour
	poked := make(chan struct{}, 4)
	c.setPoke(func() { poked <- struct{}{} })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.run(ctx)
	sum := func(bare bool, thread string) herdrSummary {
		return herdrSummary{Workspaces: []herdrWorkspace{{ID: "w1", Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "codex", BareTitle: bare, ThreadTitle: thread}}}}}
	}
	time.Sleep(50 * time.Millisecond)
	if scans.Load() != 0 {
		t.Fatal("looked for with none wanted")
	}
	s := sum(true, "")
	c.track(&s)
	select {
	case <-poked:
	case <-time.After(5 * time.Second):
		t.Fatal("not looked for")
	}
	c.decorate(&s)
	if got := s.Workspaces[0].Agents[0].ThreadTitle; got != "检查红圈" {
		t.Fatalf("told %q", got)
	}
	if _, ok := c.found["w9:p1"]; ok {
		t.Fatal("kept one not wanted")
	}
	// Its title names its thread now: that stands, and what was found is let go.
	s = sum(false, "新名字")
	c.track(&s)
	c.decorate(&s)
	if got := s.Workspaces[0].Agents[0].ThreadTitle; got != "新名字" || len(c.found) != 0 {
		t.Fatalf("named: %q %v", got, c.found)
	}
	if n := scans.Load(); n != 1 {
		t.Fatalf("%d looks", n)
	}
}

// A pane's Codex taken for sure only on evidence: a thread with no name
// (its title the folder alone) where nothing else of its folder was talked
// in since it started, and never on the folder's say alone; a named one by
// its title; never one two panes are at.
func TestCodexPaneSure(t *testing.T) {
	const a = "01a1cd3b-8a27-75f1-ba56-dd9f7f22cd01"
	const b = "01a1cd3b-8685-7b23-9bfc-b218af59d6d1"
	pane := func(thread, name, src string, unexplained int) codexPane {
		return codexPane{PID: 1, Start: 2, Cwd: "/x/AI", Thread: thread, Path: "/h/.codex/sessions/1/2/3/rollout-1-" + thread + ".jsonl", Name: name, Src: src, Unexplained: unexplained}
	}
	hp := func(title string) herdr.Pane { return herdr.Pane{ID: "w1:p1", Agent: "codex", Title: title} }
	for _, c := range []struct {
		why   string
		p     codexPane
		title string
		want  bool
	}{
		{"unnamed, resumed at it, nothing else talked in", pane(a, "", "argv", 0), "AI", true},
		{"unnamed, another live one talked in since (/resume, /new)", pane(a, "", "argv", 1), "AI", false},
		{"unnamed, by the folder alone", pane(a, "", "db", 0), "AI", false},
		{"named, by the folder, its title says it", pane(a, "调研", "db", 0), "调研 | AI", true},
		{"named, its title another's", pane(a, "调研", "argv", 0), "别的 | AI", false},
		{"named, others talked in since: its title tells", pane(a, "调研", "fd", 3), "调研 | AI", true},
		{"named, action required [ ! ] with fd", pane(a, "运行外部 touch 命令", "fd", 0), "[ ! ] Action Required | 运行外部 touch 命令 | AI", true},
		{"named, action required [ . ] with fd", pane(a, "运行外部 touch 命令", "fd", 0), "[ . ] Action Required | 运行外部 touch 命令 | AI", true},
		{"named, spinner segment", pane(a, "调研", "fd", 0), "⠋ | 调研 | AI", true},
		{"named, run-state segment", pane(a, "调研", "db", 0), "Working | 调研 | AI", true},
		{"named, trailing action required", pane(a, "调研", "fd", 0), "调研 | AI | [ ! ] Action Required", true},
		{"unnamed, action required [ ! ] with fd", pane(a, "", "fd", 0), "[ ! ] Action Required | AI", true},
		{"unnamed, action required [ . ] with argv", pane(a, "", "argv", 0), "[ . ] Action Required | AI", true},
		{"unnamed, action required by folder alone refused", pane(a, "", "db", 0), "[ ! ] Action Required | AI", false},
		{"named, unknown extra segment refused", pane(a, "调研", "fd", 0), "gpt-5 | 调研 | AI", false},
		{"no log", codexPane{PID: 1, Start: 2, Cwd: "/x/AI", Thread: a, Src: "argv"}, "AI", false},
	} {
		_, got := codexPaneSure(map[string]codexPane{"w1:p1": c.p}, "w1:p1", hp(c.title))
		if got != c.want {
			t.Errorf("%s: %v", c.why, got)
		}
	}
	// Two panes at one thread: neither.
	two := map[string]codexPane{"w1:p1": pane(a, "", "argv", 0), "w2:p1": pane(a, "", "argv", 0)}
	if _, ok := codexPaneSure(two, "w1:p1", hp("AI")); ok {
		t.Fatal("two at one thread taken")
	}
	two["w2:p1"] = pane(b, "", "argv", 0)
	if _, ok := codexPaneSure(two, "w1:p1", hp("AI")); !ok {
		t.Fatal("two at two threads refused")
	}
}

// Keys go to a pane's Codex without the scan only on what proves it: its own
// log open, or a named thread its title shows now, with no other live one
// of that name or unexplained in its folder.
func TestCodexPressSure(t *testing.T) {
	named := codexPane{Cwd: "/x/AI", Name: "调研", Src: "argv", TitleNow: "调研 | AI", titleRead: true}
	for _, c := range []struct {
		why  string
		p    codexPane
		want bool
	}{
		{"its own log open", codexPane{Cwd: "/x/AI", Src: "fd"}, true},
		{"named, its title now", named, true},
		{"named, its title not read now", func() codexPane { p := named; p.titleRead = false; return p }(), false},
		{"named, its title now another's", func() codexPane { p := named; p.TitleNow = "别的 | AI"; return p }(), false},
		{"named, another live one of its name", func() codexPane { p := named; p.SameName = 1; return p }(), false},
		{"named, one unexplained: its title tells", func() codexPane { p := named; p.Unexplained = 1; return p }(), true},
		{"named, its title cut short (two names may cut alike)", func() codexPane {
			p := named
			p.Name = "调研项目最新进展"
			p.TitleNow = "调研项目... | AI"
			return p
		}(), false},
		{"unnamed, by its resume argument", codexPane{Cwd: "/x/AI", Src: "argv", TitleNow: "AI", titleRead: true}, false},
		{"unnamed, by its folder", codexPane{Cwd: "/x/AI", Src: "db", TitleNow: "AI", titleRead: true}, false},
		{"named, action required [ ! ]", func() codexPane { p := named; p.TitleNow = "[ ! ] Action Required | 调研 | AI"; return p }(), true},
		{"named, action required [ . ]", func() codexPane { p := named; p.TitleNow = "[ . ] Action Required | 调研 | AI"; return p }(), true},
		{"named, spinner segment", func() codexPane { p := named; p.TitleNow = "⠋ | 调研 | AI"; return p }(), true},
		{"named, run-state segment", func() codexPane { p := named; p.TitleNow = "Working | 调研 | AI"; return p }(), true},
		{"named, trailing status", func() codexPane { p := named; p.TitleNow = "调研 | AI | Ready"; return p }(), true},
		{"named, action required cut short refused", func() codexPane {
			p := named
			p.Name = "调研项目最新进展"
			p.TitleNow = "[ ! ] Action Required | 调研项目... | AI"
			return p
		}(), false},
		{"named, unknown extra segment refused", func() codexPane { p := named; p.TitleNow = "gpt-5 | 调研 | AI"; return p }(), false},
	} {
		if got := codexPressSure(c.p); got != c.want {
			t.Errorf("%s: %v", c.why, got)
		}
	}
}

// A Codex resumed (codex resume <id>) or holding its log: its time is its
// log's, as the daemon holds it; not one told by a guess, nor one whose
// time is known already, nor one of several.
func TestResumedWrote(t *testing.T) {
	cands := []convoCand{{log: "/h/.codex/sessions/a.jsonl", wrote: 500}, {log: "/h/.codex/sessions/b.jsonl", wrote: 700}, {log: "/h/.codex/sessions/c.jsonl", wrote: 900}}
	at := map[string]int64{"w4:p1": 100}
	resumedWrote(at, map[string]codexPane{
		"w1:p1": {Path: "/h/.codex/sessions/a.jsonl", Src: "argv"},
		"w2:p1": {Path: "/h/.codex/sessions/b.jsonl", Src: "fd"},
		"w3:p1": {Path: "/h/.codex/sessions/c.jsonl", Src: "db"},
		"w4:p1": {Path: "/h/.codex/sessions/c.jsonl", Src: "argv"},
		"w5:p1": {Path: "/h/.codex/sessions/c.jsonl", Src: "argv", Several: true},
		"w6:p1": {Path: "/h/.codex/sessions/gone.jsonl", Src: "argv"},
	}, cands)
	want := map[string]int64{"w1:p1": 500, "w2:p1": 700, "w4:p1": 100}
	if len(at) != len(want) {
		t.Fatalf("got %v", at)
	}
	for k, v := range want {
		if at[k] != v {
			t.Fatalf("got %v, want %v", at, want)
		}
	}
}

func TestCodexStatusTitleCallers(t *testing.T) {
	const tid = "01a1cd3b-8a27-75f1-ba56-dd9f7f22cd01"
	const logPath = "/h/.codex/sessions/2026/12/13/rollout-2026-12-13T10-00-00-" + tid + ".jsonl"

	// 1. herdr summary: named thread under Action Required keeps ThreadTitle and BareTitle=false;
	// unnamed thread and unmatched Action Required stay BareTitle=true.
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "cxtest"}},
		Agents: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusBlocked, Cwd: "/home/u/cxtest", Title: "[ ! ] Action Required | 运行外部 touch 命令 | cxtest"},
			{ID: "w1:p2", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusBlocked, Cwd: "/home/u/cxtest", Title: "[ . ] Action Required | cxtest"},
			{ID: "w1:p3", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusBlocked, Cwd: "/home/u/cxtest", Title: "[ ! ] Action Required | Other"},
			{ID: "w1:p4", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, Cwd: "/home/u/cxtest", Title: "⠋ | 运行外部 touch 命令 | cxtest"},
			{ID: "w1:p5", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, Cwd: "/home/u/cxtest", Title: "Working | cxtest"},
		},
	}
	sum := summarize("default", snap, &agentTimes{at: map[string]agentTime{}}, false)
	got := sum.Workspaces[0].Agents
	if got[0].ThreadTitle != "运行外部 touch 命令" || got[0].BareTitle {
		t.Errorf("herdr named Action Required: ThreadTitle=%q BareTitle=%v", got[0].ThreadTitle, got[0].BareTitle)
	}
	if got[1].ThreadTitle != "" || !got[1].BareTitle {
		t.Errorf("herdr unnamed Action Required: ThreadTitle=%q BareTitle=%v", got[1].ThreadTitle, got[1].BareTitle)
	}
	if got[2].ThreadTitle != "" || !got[2].BareTitle {
		t.Errorf("herdr unmatched Action Required: ThreadTitle=%q BareTitle=%v", got[2].ThreadTitle, got[2].BareTitle)
	}
	if got[3].ThreadTitle != "运行外部 touch 命令" || got[3].BareTitle {
		t.Errorf("herdr named spinner: ThreadTitle=%q BareTitle=%v", got[3].ThreadTitle, got[3].BareTitle)
	}
	if got[4].ThreadTitle != "" || !got[4].BareTitle {
		t.Errorf("herdr unnamed Working: ThreadTitle=%q BareTitle=%v", got[4].ThreadTitle, got[4].BareTitle)
	}

	// 2. tmux summary: named thread under Action Required keeps ThreadTitle and status=blocked.
	tr := newTmuxSessionTracker()
	now := time.Now()
	pNamed := tmuxPaneRecord{ServerPID: "1000", SessionID: "$0", SessionName: "dev", WindowID: "@0", WindowIndex: 0, WindowName: "cxtest", PaneID: "%0", PaneIndex: 0, PanePID: 100, PaneTTY: "/dev/pts/1", CurrentPath: "/home/u/cxtest", PaneTitle: "[ . ] Action Required | 运行外部 touch 命令 | cxtest"}
	pBare := tmuxPaneRecord{ServerPID: "1000", SessionID: "$0", SessionName: "dev", WindowID: "@0", WindowIndex: 0, WindowName: "cxtest", PaneID: "%1", PaneIndex: 1, PanePID: 101, PaneTTY: "/dev/pts/2", CurrentPath: "/home/u/cxtest", PaneTitle: "[ ! ] Action Required | cxtest"}
	procs := []convoProc{
		{pid: 200, start: 10, agent: "codex", sid: tid, cwd: "/home/u/cxtest", tmuxServerPID: "1000", tmuxPane: "%0", tty: "/dev/pts/1"},
		{pid: 201, start: 11, agent: "codex", sid: tid, cwd: "/home/u/cxtest", tmuxServerPID: "1000", tmuxPane: "%1", tty: "/dev/pts/2"},
	}
	tRes := tr.applyScan("dev", "$0", "1000", "", []tmuxPaneRecord{pNamed, pBare}, matchTmuxPaneProcs([]tmuxPaneRecord{pNamed, pBare}, procs), nil, now.UnixMilli(), now, nil)
	tAgents := tRes.summary.Workspaces[0].Agents
	if tAgents[0].Status != herdr.StatusBlocked || tAgents[0].ThreadTitle != "运行外部 touch 命令" || tAgents[0].BareTitle {
		t.Errorf("tmux named Action Required: %+v", tAgents[0])
	}
	if tAgents[1].Status != herdr.StatusBlocked || tAgents[1].ThreadTitle != "" || !tAgents[1].BareTitle {
		t.Errorf("tmux unnamed Action Required: %+v", tAgents[1])
	}

	// 3. Notifications (herdr existingConvoTitle & tmux tmuxPaneTaskName).
	var nilSrv *Server
	if name := nilSrv.existingConvoTitle("s1", herdr.Pane{ID: "w1:p1", Agent: "codex", Cwd: "/home/u/cxtest", Title: "[ ! ] Action Required | 运行外部 touch 命令 | cxtest"}); name != "运行外部 touch 命令" {
		t.Errorf("existingConvoTitle named Action Required = %q, want %q", name, "运行外部 touch 命令")
	}
	if name := nilSrv.existingConvoTitle("s1", herdr.Pane{ID: "w1:p2", Agent: "codex", Cwd: "/home/u/cxtest", Title: "[ . ] Action Required | cxtest"}); name != "" {
		t.Errorf("existingConvoTitle unnamed Action Required = %q, want empty", name)
	}
	if en, _ := nilSrv.tmuxPaneTaskName("s1", herdr.Pane{ID: "%0", Agent: "codex", Cwd: "/home/u/cxtest", Title: "[ ! ] Action Required | 运行外部 touch 命令 | cxtest"}); en != "运行外部 touch 命令" {
		t.Errorf("tmuxPaneTaskName named Action Required = %q, want %q", en, "运行外部 touch 命令")
	}
	if en, _ := nilSrv.tmuxPaneTaskName("s1", herdr.Pane{ID: "%1", Agent: "codex", Cwd: "/home/u/cxtest", Title: "[ ! ] Action Required | cxtest"}); en != "cxtest" {
		t.Errorf("tmuxPaneTaskName unnamed Action Required = %q, want cwd fallback %q", en, "cxtest")
	}

	// 4. Peer / lineage child titles (peerTitleFromHerdr & peerTitleFromTmux).
	if pt := peerTitleFromHerdr("ParentWs", "", "[ ! ] Action Required | 运行外部 touch 命令 | cxtest", "", "/home/u/cxtest", "codex", true); pt != "运行外部 touch 命令" {
		t.Errorf("peerTitleFromHerdr lineage named Action Required = %q", pt)
	}
	if pt := peerTitleFromHerdr("ParentWs", "", "[ . ] Action Required | cxtest", "", "/home/u/cxtest", "codex", true); pt != "codex" {
		t.Errorf("peerTitleFromHerdr lineage unnamed Action Required = %q, want %q", pt, "codex")
	}
	if pt := peerTitleFromHerdr("~", "", "Working | cxtest", "", "/home/u/cxtest", "codex", false); pt != "cxtest" {
		t.Errorf("peerTitleFromHerdr ~ unnamed Working = %q, want %q", pt, "cxtest")
	}
	if pt := peerTitleFromTmux("[ ! ] Action Required | 运行外部 touch 命令 | cxtest", "devbox", "dev", "codex", "/home/u/cxtest"); pt != "运行外部 touch 命令" {
		t.Errorf("peerTitleFromTmux named Action Required = %q", pt)
	}
	if pt := peerTitleFromTmux("[ . ] Action Required | cxtest", "devbox", "dev", "codex", "/home/u/cxtest"); pt != "devbox" {
		t.Errorf("peerTitleFromTmux unnamed Action Required = %q, want %q", pt, "devbox")
	}

	// 5. seen_recheck (codexRecheckLog) and background-command threadOf.
	for _, title := range []string{
		"[ ! ] Action Required | 运行外部 touch 命令 | cxtest",
		"[ . ] Action Required | 运行外部 touch 命令 | cxtest",
		"⠋ | 运行外部 touch 命令 | cxtest",
		"Working | 运行外部 touch 命令 | cxtest",
	} {
		p := codexPane{Cwd: "/home/u/cxtest", Thread: tid, Path: logPath, Name: "运行外部 touch 命令", Src: "db", TitleNow: title, titleRead: true}
		if lp := codexRecheckLog(map[string]codexPane{"w1:p1": p}, "w1:p1"); lp != logPath {
			t.Errorf("codexRecheckLog(%q) = %q, want %q", title, lp, logPath)
		}
		done := make(chan struct{})
		close(done)
		looks := &codexPaneLooks{by: map[string]*codexPaneLook{"s1": {done: done, at: time.Now(), got: map[string]codexPane{"w1:p1": p}}}}
		if gotTID, _ := looks.threadOf("s1", "w1:p1", title); gotTID != tid {
			t.Errorf("threadOf(%q) = %q, want %q", title, gotTID, tid)
		}
	}
}
