package convo

import (
	"strings"
	"testing"
)

func TestCleanPromptTitle(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "terse follow-up 做吧",
			raw:  "做吧",
			want: "",
		},
		{
			name: "polite follow-up 可以，做吧",
			raw:  "可以，做吧",
			want: "",
		},
		{
			name: "bare deploy 部署",
			raw:  "部署",
			want: "",
		},
		{
			name: "progress check 汇报进度",
			raw:  "汇报进度",
			want: "",
		},
		{
			name: "progress check verbose",
			raw:  "汇报一下当前的进度",
			want: "",
		},
		{
			name: "plan ask verbose",
			raw:  "你来整理和设计方案",
			want: "",
		},
		{
			name: "killed notice",
			raw:  "你又被 kill 了",
			want: "",
		},
		{
			name: "handoff with task in fullwidth parens",
			raw:  "请接手 claude:858958eb（完善门户模型白名单需求），详细上下文见 HANDOFF.md",
			want: "完善门户模型白名单需求",
		},
		{
			name: "handoff with task in ascii parens",
			raw:  "请接手 agy:1234abcd (Fix OAuth Redirect) and finish tests",
			want: "Fix OAuth Redirect",
		},
		{
			name: "bare handoff without task",
			raw:  "请接手 claude:858958eb",
			want: "",
		},
		{
			name: "bare handoff followed by substantive line",
			raw:  "请接手 claude:858958eb\n修复登录 403 问题",
			want: "修复登录 403 问题",
		},
		{
			name: "corral upload path stripped",
			raw:  "/home/alice/.cache/corral/uploads/20261229-101112-abcd.png 修复侧边栏标题显示",
			want: "修复侧边栏标题显示",
		},
		{
			name: "only upload path and placeholder",
			raw:  "[Image #1] /home/alice/screenshots/bug.png [Pasted text #1 +42 lines]",
			want: "",
		},
		{
			name: "USER_REQUEST after large CONTEXT_SUMMARY",
			raw:  "<CONTEXT_SUMMARY>\n" + strings.Repeat("background context line\n", 40) + "</CONTEXT_SUMMARY>\n<USER_REQUEST>\n排查网关超时与重连风暴\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nlocal time: 2026-12-29\n</ADDITIONAL_METADATA>",
			want: "排查网关超时与重连风暴",
		},
		{
			name: "literal XML tags quoted inside USER_REQUEST preserved",
			raw:  "<USER_REQUEST>\nWhy did <SYSTEM_MESSAGE> and <CONTEXT_SUMMARY> appear?\n</USER_REQUEST>",
			want: "Why did <SYSTEM_MESSAGE> and <CONTEXT_SUMMARY> appear?",
		},
		{
			name: "unclosed CONTEXT_SUMMARY without USER_REQUEST returns empty",
			raw:  "<CONTEXT_SUMMARY>\nThis was truncated before closing tag...",
			want: "",
		},
		{
			name: "markdown fence header ts skipped",
			raw:  "```ts\nconst x = 1\n```\n修复 TypeScript 类型推导错误",
			want: "修复 TypeScript 类型推导错误",
		},
		{
			name: "markdown heading and list stripped",
			raw:  "# 修复登录 403\n- 更多细节",
			want: "修复登录 403",
		},
		{
			name: "short valid domain nouns kept",
			raw:  "Corral Dev",
			want: "Corral Dev",
		},
		{
			name: "short valid UI kept",
			raw:  "UI",
			want: "UI",
		},
		{
			name: "short valid PR kept",
			raw:  "PR",
			want: "PR",
		},
		{
			name: "short valid Go kept",
			raw:  "Go",
			want: "Go",
		},
		{
			name: "short valid V2 kept",
			raw:  "V2",
			want: "V2",
		},
		{
			name: "short valid upgrade kept",
			raw:  "升级 Go 1.24",
			want: "升级 Go 1.24",
		},
		{
			name: "short valid Model Hub kept",
			raw:  "Model Hub 网关",
			want: "Model Hub 网关",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CleanPromptTitle(tc.raw); got != tc.want {
				t.Errorf("CleanPromptTitle(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestIsFollowUpPrompt(t *testing.T) {
	followUps := []string{
		"", "   ", "...", "?!",
		"/compact", "/clear", "/model sonnet", "/login",
		"A", "B", "1", "2", "方案 A", "选 A", "option 1",
		"https://example.com/foo/bar",
		"/home/alice/project/main.go",
		"做吧", "可以，做吧", "好的，继续吧", "继续你的工作", "按你的建议做",
		"部署", "部署到测试环境", "部署到生产环境", "上线", "重启",
		"提交", "推送", "commit", "push", "commit + push",
		"汇报进度", "汇报一下当前的进度", "你来整理和设计方案",
		"你被 kill 了", "你又被 kill 了",
		"ok", "LGTM", "go ahead", "yes, continue", "ok, deploy",
	}
	for _, s := range followUps {
		if !IsFollowUpPrompt(s) {
			t.Errorf("IsFollowUpPrompt(%q) = false, want true", s)
		}
	}

	substantive := []string{
		"UI", "PR", "Go", "DB", "V2", "P0", "KVM", "Corral Dev",
		"修复登录 403", "升级 Go 1.24", "Model Hub 网关", "跑一下测试",
		"排查 nginx 502 错误", "帮我部署 Model Hub 测试集群", "继续优化首页加载速度",
	}
	for _, s := range substantive {
		if IsFollowUpPrompt(s) {
			t.Errorf("IsFollowUpPrompt(%q) = true, want false", s)
		}
	}
}

func TestIsGenericGeneratedTitle(t *testing.T) {
	for _, g := range []string{
		"用户要求继续", "继续当前任务", "Greeting", "OC | Greeting",
		"New Chat", "New conversation", "Untitled",
		"Claude Code", "Antigravity", "Antigravity CLI", "Codex",
	} {
		if !IsGenericGeneratedTitle(g) {
			t.Errorf("IsGenericGeneratedTitle(%q) = false, want true", g)
		}
	}
	for _, ok := range []string{"修复登录 403", "Fix OAuth Redirect", "Corral Dev", "UI", "Go"} {
		if IsGenericGeneratedTitle(ok) {
			t.Errorf("IsGenericGeneratedTitle(%q) = true, want false", ok)
		}
	}
}

func TestCleanTerminalAgentTitle(t *testing.T) {
	cases := []struct {
		agent string
		raw   string
		want  string
		bare  bool
	}{
		{"agy", "Antigravity CLI · Fix OAuth Redirect", "Fix OAuth Redirect", false},
		{"agy", "✳ Antigravity CLI · 排查侧边栏标题", "排查侧边栏标题", false},
		{"agy", "Antigravity CLI", "", true},
		{"agy", "Antigravity", "", true},
		{"agy", "Antigravity CLI · 做吧", "", true},
		{"claude", "✳ Claude Code", "", true},
		{"claude", "⠂ Claude Code - Refactor Auth", "Refactor Auth", false},
		{"opencode", "OC | Greeting", "", true},
		{"opencode", "OC | Implement Webhook", "Implement Webhook", false},
		{"codex", "Codex", "", true},
		{"codex", "Codex · Fix Migration", "Fix Migration", false},
		{"agy", "zsh", "", true},
		{"agy", "/bin/bash", "", true},
		{"agy", "cd /home/alice/tmp/inboxv2_1798849481/Projects/Corral-Inbox-Core && exec ag", "", true},
		{"claude", "cd '/work/app' && PATH=/usr/local/bin exec claude", "", true},
		{"codex", "bash -lc 'exec codex'", "", true},
		{"claude", "Fix exec timeout in runner", "Fix exec timeout in runner", false},
		{"claude", "排查 cd 目录跳转问题", "排查 cd 目录跳转问题", false},
		{"claude", "Update bash -c quoting in test", "Update bash -c quoting in test", false},
		{"claude", "exec code review", "exec code review", false},
		{"claude", "exec device diagnostics", "exec device diagnostics", false},
		{"claude", "Corral Dev", "Corral Dev", false},
	}
	for _, tc := range cases {
		got, bare := CleanTerminalAgentTitle(tc.agent, tc.raw)
		if got != tc.want || bare != tc.bare {
			t.Errorf("CleanTerminalAgentTitle(%q, %q) = (%q, %v), want (%q, %v)", tc.agent, tc.raw, got, bare, tc.want, tc.bare)
		}
	}
}

func TestIsShellLaunchTitle(t *testing.T) {
	positives := []string{
		"cd /home/alice/tmp/inboxv2_1798849481/Projects/Corral-Inbox-Core && exec ag",
		"cd '/work/my app' && PATH=/usr/local/bin exec claude",
		`cd "/work/app"; exec codex --model o3`,
		"foo && env FOO=1 exec ag",
		"exec ag",
		"exec /usr/local/bin/agy --yolo",
		"exec claude",
		"exec clau",
		"exec codex",
		"exec openc",
		"exec devin",
		"exec devi",
		"sh -c 'exec agy'",
		"/bin/bash -lc 'claude'",
		"zsh -lc 'codex'",
		"env FOO=1 BAR='a b' exec claude",
		"PATH=/opt/bin:/usr/bin claude",
		"env -u HERDR_ENV exec ag",
		"env exec agy",
		"agy --resume",
		"/bin/zsh",
	}
	for _, s := range positives {
		if !IsShellLaunchTitle(s) {
			t.Errorf("IsShellLaunchTitle(%q) = false, want true", s)
		}
	}

	negatives := []string{
		"",
		"   ",
		"Fix exec timeout in runner",
		"排查 cd 目录跳转问题",
		"Update bash -c quoting in test",
		"env setup for staging",
		"修复登录 403",
		"Refactor multi-host connection pool",
		"Corral Dev",
		"exec plan review for migration",
		"exec code review",
		"exec device diagnostics",
	}
	for _, s := range negatives {
		if IsShellLaunchTitle(s) {
			t.Errorf("IsShellLaunchTitle(%q) = true, want false", s)
		}
	}
}

func TestFallbackTitleFromCwd(t *testing.T) {
	cases := []struct {
		cwd  string
		want string
	}{
		{"/home/alice/tmp/inboxv2_1798849481/Projects/Corral-Inbox-Core", "Corral-Inbox-Core"},
		{"/home/alice/Projects/corral/", "corral"},
		{"/Users/alice/code/my-app", "my-app"},
		{"/var/workspace/demo", "demo"},
		{"/", ""},
		{".", ""},
		{"..", ""},
		{"~", ""},
		{"", ""},
		{"/root", ""},
		{"/root/", ""},
		{"/home", ""},
		{"/home/alice", ""},
		{"/home/alice/", ""},
		{"/Users/bob", ""},
		{"/Users/bob/", ""},
	}
	for _, tc := range cases {
		if got := FallbackTitleFromCwd(tc.cwd); got != tc.want {
			t.Errorf("FallbackTitleFromCwd(%q) = %q, want %q", tc.cwd, got, tc.want)
		}
	}
}

func TestIsAutoWorkspaceSlugTitle(t *testing.T) {
	cases := []struct {
		name  string
		title string
		cwd   string
		want  bool
	}{
		{"ai random slug", "ai-zkipf", "/home/alice/shared/Projects/AI", true},
		{"corral random slug", "corral-wbdrs", "/home/alice/shared/Projects/AI/Corral", true},
		{"alnum slug", "corral-a1b2c", "/work/Corral", true},
		{"hyphenated base dir", "corral-inbox-core-9x8y7", "/work/Corral-Inbox-Core", true},
		{"uppercase suffix not slug", "AI-ZKIPF", "/home/alice/shared/Projects/AI", false},
		{"common dev word fixes", "api-fixes", "/work/api", false},
		{"common dev word tests", "web-tests", "/work/web", false},
		{"common dev word build", "corral-build", "/work/Corral", false},
		{"common dev word inbox", "corral-inbox", "/work/Corral", false},
		{"common dev word phase", "app-phase", "/work/app", false},
		{"too short suffix", "corral-v2", "/work/Corral", false},
		{"too long suffix", "corral-abcdef", "/work/Corral", false},
		{"mismatched base", "other-zkipf", "/work/Corral", false},
		{"home cwd returns false", "alice-zkipf", "/home/alice", false},
		{"empty cwd returns false", "ai-zkipf", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsAutoWorkspaceSlugTitle(tc.title, tc.cwd); got != tc.want {
				t.Errorf("IsAutoWorkspaceSlugTitle(%q, %q) = %v, want %v", tc.title, tc.cwd, got, tc.want)
			}
		})
	}
}

func TestPiSetTitlePreservedAcrossFeedAndFollowUpSkip(t *testing.T) {
	// 1. SetTitle called before Feed (tail read) must survive rebuildFromNodes().
	p := NewPi()
	p.SetTitle("Initial Head Title")
	p.Feed([]byte(`{"type":"message","id":"u2","parentId":"u1","message":{"role":"user","content":"做吧"}}` + "\n" +
		`{"type":"message","id":"u3","parentId":"u2","message":{"role":"user","content":"tail turn"}}` + "\n"))
	if p.Title() != "Initial Head Title" {
		t.Fatalf("Pi SetTitle wiped after Feed: got %q, want %q", p.Title(), "Initial Head Title")
	}
	// Explicit session_info.name in tail still wins over seedTitle.
	p.Feed([]byte(`{"type":"session_info","id":"s1","parentId":"u3","name":"Renamed Session"}` + "\n"))
	if p.Title() != "Renamed Session" {
		t.Fatalf("Pi session_info.name should override seedTitle: got %q", p.Title())
	}

	// 2. Without SetTitle, terse follow-up "做吧" is skipped in favor of substantive prompt.
	p2 := NewPi()
	p2.Feed([]byte(`{"type":"message","id":"u1","parentId":null,"message":{"role":"user","content":"做吧"}}` + "\n" +
		`{"type":"message","id":"u2","parentId":"u1","message":{"role":"user","content":"排查 Model Hub 502 错误"}}` + "\n"))
	if p2.Title() != "排查 Model Hub 502 错误" {
		t.Fatalf("Pi follow-up skip failed: got %q", p2.Title())
	}
}

func TestCodexSetTitleAndFollowUpSkip(t *testing.T) {
	cx := NewCodex()
	cx.SetTitle("Head Codex Title")
	cx.Feed([]byte(`{"timestamp":"2026-12-29T00:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"tail message"}]}}}` + "\n"))
	if cx.Title() != "Head Codex Title" {
		t.Fatalf("Codex SetTitle overwritten: got %q", cx.Title())
	}

	cx2 := NewCodex()
	cx2.Feed([]byte(
		`{"timestamp":"2026-12-29T00:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"做吧"}]}}}` + "\n" +
			`{"timestamp":"2026-12-29T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"/home/alice/.cache/corral/uploads/a.png 修复网关鉴权"}]}}}` + "\n"))
	if cx2.Title() != "修复网关鉴权" {
		t.Fatalf("Codex follow-up/upload skip failed: got %q", cx2.Title())
	}
}

func TestAgyPrependHeadTitleRepairAndUploadStrip(t *testing.T) {
	// Tail loaded without SetTitle gets a tail turn title, then Prepend loads earlier chunk and repairs title.
	tail := NewAgy()
	tail.Feed([]byte(
		`{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-29T00:10:00Z","content":"<USER_REQUEST>\n做吧\n</USER_REQUEST>"}` + "\n" +
			`{"step_index":11,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-29T00:11:00Z","content":"<USER_REQUEST>\n/home/u/.cache/corral/uploads/x.png 尾部的普通消息\n</USER_REQUEST>"}` + "\n"))
	if tail.Title() != "尾部的普通消息" {
		t.Fatalf("tail title = %q, want %q", tail.Title(), "尾部的普通消息")
	}

	head := NewAgy()
	head.Feed([]byte(`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-29T00:01:00Z","content":"<USER_REQUEST>\n最初的核心任务标题\n</USER_REQUEST>"}` + "\n"))
	tail.Prepend(head)
	if tail.Title() != "最初的核心任务标题" {
		t.Fatalf("tail title after Prepend = %q, want %q", tail.Title(), "最初的核心任务标题")
	}

	// When SetTitle supplied an explicit head/summary title, Prepend should keep it.
	seeded := NewAgy()
	seeded.SetTitle("Native Summary Title")
	seeded.Feed([]byte(`{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-29T00:10:00Z","content":"<USER_REQUEST>\n尾部消息\n</USER_REQUEST>"}` + "\n"))
	seeded.Prepend(head)
	if seeded.Title() != "Native Summary Title" {
		t.Fatalf("seeded title overwritten by Prepend: got %q", seeded.Title())
	}
}

func TestClaudeSummaryAndAITitleAndFollowUpFallback(t *testing.T) {
	c := NewClaude()
	c.Feed([]byte(
		`{"type":"user","uuid":"u1","message":{"role":"user","content":"做吧"}}` + "\n" +
			`{"type":"user","uuid":"u2","message":{"role":"user","content":"修复 OAuth 回调重定向"}}` + "\n"))
	if c.Title() != "修复 OAuth 回调重定向" {
		t.Fatalf("Claude raw user fallback = %q", c.Title())
	}
	c.Feed([]byte(`{"type":"summary","summary":"OAuth 回调修复总结"}` + "\n"))
	if c.Title() != "OAuth 回调修复总结" {
		t.Fatalf("Claude summary title = %q", c.Title())
	}
	c.EarlierTitle([]byte(`{"type":"ai-title","aiTitle":"Fix OAuth Redirect"}`))
	if c.Title() != "Fix OAuth Redirect" {
		t.Fatalf("Claude EarlierTitle ai-title = %q", c.Title())
	}
	c.EarlierTitle([]byte(`{"type":"custom-title","customTitle":"My Custom Title"}`))
	if c.Title() != "My Custom Title" {
		t.Fatalf("Claude EarlierTitle custom-title = %q", c.Title())
	}
}
