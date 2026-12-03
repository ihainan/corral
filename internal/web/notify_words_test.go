package web

import (
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
)

// A finished alert's line: the agent's last words, Markdown's marks out, cut
// at a sentence's end where one falls early enough; a terminal title only
// where it says something.
func TestPlainWords(t *testing.T) {
	for in, want := range map[string]string{
		"这一轮又上线了 5 项，当前版本 147a98a： - **权限模式菜单**：每个模式加了图标":       "这一轮又上线了 5 项，当前版本 147a98a： 权限模式菜单：每个模式加了图标",
		"Fixed `foo()` in [notify.go](internal/web/notify.go).": "Fixed foo() in notify.go.",
		"## Done 1. built 2. deployed": "Done built deployed",
	} {
		if got := plainWords(in); got != want {
			t.Errorf("plainWords(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("长", 50) + "。" + strings.Repeat("后", 200)
	if got := plainWords(long); got != strings.Repeat("长", 50)+"。" {
		t.Errorf("cut at the sentence: %q", got)
	}
	if got := []rune(plainWords(strings.Repeat("字", 300))); len(got) != doneSaidMax || got[len(got)-1] != '…' {
		t.Errorf("cut with an ellipsis: %d runes", len(got))
	}
	for title, says := range map[string]bool{"AI": false, "codex": false, "Claude Code": false, "✳ 修复下载按钮没反应": true} {
		if titleSays(title, "codex") != says {
			t.Errorf("titleSays(%q) = %v", title, !says)
		}
	}

	// (What may be a secret, by its shape: not on a lock screen.)
	for in, want := range map[string]string{
		"登录链接 https://x.example.com/login?k=0123456789abcdef0123456789abcdef 已生成":          "登录链接 https://x.example.com/login… 已生成",
		"用 https://user:pw@host.example/a/b#frag 访问":                                       "用 https://host.example/a/b… 访问",
		"key is sk-ant-api03-AbCdEf0123456789xyzXYZ0123 now":                               "key is … now",
		"这一轮消耗了 2M token 左右，secret sauce 不变":                                               "这一轮消耗了 2M token 左右，secret sauce 不变",
		"Authorization: Bearer eyJhbGciOi.payload":                                         "Authorization: …",
		"curl -H 'bearer abc123'":                                                          "curl -H 'bearer …",
		"password=hunter2 and token: abc":                                                  "password=… and token: …",
		"k=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef":               "k=…",
		"已部署 v0.2.0-steps-20261114-1248-d376905，回滚 corral:rollback-20261114-1248":          "已部署 v0.2.0-steps-20261114-1248-d376905，回滚 corral:rollback-20261114-1248",
		"会话 91df602d-a996-48a5-8d8a-b9a5d7ba136d 里 0174c2b 已推送":                            "会话 91df602d-a996-48a5-8d8a-b9a5d7ba136d 里 0174c2b 已推送",
		"token ghp_A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8 泄露了":                               "token … 泄露了",
		"commit 0174c2b, sha 2a895c3c2af0a71804159612500377e73b7c96da":                     "commit 0174c2b, sha …",
		"/home/ihainan/tmp/corral-devtools/research/leak 下的 internationalization_settings": "/home/ihainan/tmp/corral-devtools/research/leak 下的 internationalization_settings",
	} {
		if got := maskSecrets(in); got != want {
			t.Errorf("maskSecrets(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDoneDetailFromSaid(t *testing.T) {
	// Strips multiline and collapsed Markdown cleanly.
	md := strings.Join([]string{
		"## 本轮完成",
		"- 修复了 **通知卡片** 的 *排版* 与 ~~旧样式~~，详见 [InPageAlerts.tsx](web/src/components/InPageAlerts.tsx)",
		"> 运行 `go test ./internal/...` 全部通过",
		"```bash",
		"pnpm run build",
		"```",
		"![preview](https://example.com/shot.png?token=secret123)",
	}, "\n")
	got := doneDetailFromSaid(md, "", "claude")
	for _, forbidden := range []string{"##", "**", "~~", "```", "web/src/components/InPageAlerts.tsx", "secret123", "https://"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("doneDetailFromSaid left markdown/url %q in %q", forbidden, got)
		}
	}
	for _, want := range []string{"本轮完成", "通知卡片", "InPageAlerts.tsx", "go test ./internal/...", "pnpm run build", "preview"} {
		if !strings.Contains(got, want) {
			t.Errorf("doneDetailFromSaid missing %q in %q", want, got)
		}
	}

	// Masks secrets BEFORE clipping so a token straddling the 160-rune boundary
	// is never half-truncated into an unmasked stub.
	prefix := strings.Repeat("已完成功能验证并更新文档，", 12) // 144 runes
	rawWithBoundarySecret := prefix + "key=sk-ant-api03-AbCdEf0123456789xyzXYZ0123456789 and more text"
	masked := doneDetailFromSaid(rawWithBoundarySecret, "", "claude")
	if strings.Contains(masked, "sk-ant") || strings.Contains(masked, "AbCdEf") {
		t.Errorf("secret leaked near clip boundary: %q", masked)
	}
	if len([]rune(masked)) > inPageDetailMax {
		t.Errorf("masked detail len = %d runes, want <= %d", len([]rune(masked)), inPageDetailMax)
	}

	// Masks URL query params, credentials, bearer tokens, and password assignments.
	secretReply := "部署完成，登录 https://admin:pw123@app.example.com/auth?code=abcdef0123456789abcdef0123456789 并设置 password=supersecret 和 Authorization: Bearer eyJhbGciOi.sig"
	maskedReply := doneDetailFromSaid(secretReply, "", "codex")
	for _, leak := range []string{"pw123", "abcdef0123456789", "supersecret", "eyJhbGciOi"} {
		if strings.Contains(maskedReply, leak) {
			t.Errorf("doneDetailFromSaid leaked %q in %q", leak, maskedReply)
		}
	}
	if !strings.Contains(maskedReply, "https://app.example.com/auth…") {
		t.Errorf("doneDetailFromSaid should keep sanitized host/path: %q", maskedReply)
	}

	// Clips long plain text cleanly to ~160 runes with ellipsis, without splitting
	// an English word in half.
	longZh := strings.Repeat("字", 220)
	gotZh := []rune(doneDetailFromSaid(longZh, "", "claude"))
	if len(gotZh) != inPageDetailMax || gotZh[len(gotZh)-1] != '…' {
		t.Errorf("long Chinese detail = %d runes (%q), want %d ending with ellipsis", len(gotZh), string(gotZh), inPageDetailMax)
	}
	longEn := strings.Repeat("architecture ", 20)
	gotEn := doneDetailFromSaid(longEn, "", "claude")
	if len([]rune(gotEn)) > inPageDetailMax || !strings.HasSuffix(gotEn, "…") {
		t.Errorf("long English detail = %d runes (%q), want <= %d ending with ellipsis", len([]rune(gotEn)), gotEn, inPageDetailMax)
	}
	// Must not end with a broken half-word like "archit…".
	beforeEllipsis := strings.TrimSuffix(gotEn, "…")
	if !strings.HasSuffix(beforeEllipsis, "architecture") {
		t.Errorf("word-boundary clip split an English word: %q", gotEn)
	}

	// Fallback to meaningful terminal title when rawSaid is empty; empty when title is generic.
	if fb := doneDetailFromSaid("", "✳ 修复下载按钮没反应", "codex"); fb != "✳ 修复下载按钮没反应" {
		t.Errorf("title fallback = %q, want terminal title", fb)
	}
	if fb := doneDetailFromSaid("", "Claude Code", "claude"); fb != "" {
		t.Errorf("generic title should produce empty detail, got %q", fb)
	}
	if fb := doneDetailFromSaid("", "secret token=hunter2 fix", "claude"); strings.Contains(fb, "hunter2") {
		t.Errorf("title fallback leaked secret: %q", fb)
	}
}

func TestLastConvoAssistantReply(t *testing.T) {
	s := &Server{}
	pane := herdr.Pane{ID: "w1:p1", Agent: "claude"}

	// Populate an in-memory Claude parser with a user message followed by assistant reply.
	p := &convo.Claude{}
	p.Feed([]byte(strings.Join([]string{
		`{"type":"user","uuid":"u1","message":{"role":"user","content":"Check the alerts"}}`,
		`{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"text","text":"First turn reply."}]}}`,
		`{"type":"user","uuid":"u2","message":{"role":"user","content":"Now polish the card"}}`,
		`{"type":"assistant","uuid":"a2","message":{"role":"assistant","content":[{"type":"text","text":"Updated **InPageAlerts** with ` + "`detail`" + ` and relative time."}]}}`,
	}, "\n") + "\n"))
	st := s.convos.get("sess1\x00w1:p1")
	st.mu.Lock()
	st.parser = p
	st.agent = "claude"
	st.mu.Unlock()

	got := s.lastConvoAssistantReply("sess1", pane)
	if !strings.Contains(got, "Updated **InPageAlerts**") {
		t.Fatalf("lastConvoAssistantReply = %q, want latest assistant reply", got)
	}
	if detail := doneDetailFromSaid(got, "", "claude"); detail != "Updated InPageAlerts with detail and relative time." {
		t.Fatalf("doneDetailFromSaid(lastConvoAssistantReply) = %q", detail)
	}

	// If the last message is a user turn with no assistant reply yet, return "".
	p.Feed([]byte(`{"type":"user","uuid":"u3","message":{"role":"user","content":"Next question"}}` + "\n"))
	if got := s.lastConvoAssistantReply("sess1", pane); got != "" {
		t.Fatalf("lastConvoAssistantReply after unanswered user turn = %q, want empty", got)
	}
}
