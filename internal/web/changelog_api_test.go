package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAppChangelogDatedUnreleasedAndReleases(t *testing.T) {
	en := `
# Changelog

## [Unreleased]

### 2026-12-22

- **In-app changelog dialog**: View the latest changes in Corral via ` + "`GET /api/changelog`" + ` without leaving the app.
- See [Configuration](docs/configuration.md#exited-agents) and [Ref guide][ref1] for details.
  wrapped continuation line for the second item.
  - nested sub-bullet should be ignored so verbose details stay compact

### 2026-12-19 – 2026-12-21

- **Devin structured command approval**:
  - nested detail 1
  - nested detail 2
- ` + "`**keep_bold_in_code**` and `[keep_link](https://example.com)` stay intact." + `

` + "```markdown\n## [9.9.9] - 2099-01-01\n- Fake bullet inside fenced code block\n```" + `

## [0.4.1] - 2026-12-09

### Fixed

- Fixed crash when opening empty session.

### Documentation

- Updated [README](README.md).

## [0.4.0]

### Added

- Initial workbench layout.

## Earlier releases

- Should not be folded into 0.4.0.
`

	zh := `
# 更新日志

## [未发布]

### 2026-12-22

- **应用内更新日志弹窗**：通过 ` + "`GET /api/changelog`" + ` 在应用内直接查看最新更新。
- 详见[配置说明](docs/zh-CN/configuration.md)与[参考指南][ref1]。
  续行内容也会合并到本条。
  - 嵌套子条目应被忽略

### 2026-12-19 - 2026-12-21

- **Devin 结构化命令审批**：
  - 细节 1
- ` + "`**keep_bold_in_code**` 与 `[keep_link](https://example.com)` 保持原样。" + `

~~~markdown
- 围栏代码块里的内容应被忽略
~~~

## [0.4.1] - 2026-12-09

### 修复

- 修复打开空会话时的崩溃问题。

### 文档

- 更新[说明文档](README.zh-CN.md)。

## [0.4.0]

### 新增

- 初始工作台布局。
`

	entries := parseAppChangelog(en, zh)
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(entries), entries)
	}

	// Entry 0: 2026-12-22 (latest)
	e0 := entries[0]
	if e0.ID != "2026-12-22" || e0.TitleEN != "2026-12-22" || e0.TitleZH != "2026-12-22" || !e0.Latest {
		t.Fatalf("unexpected entry[0]: %+v", e0)
	}
	if len(e0.EN) != 2 || len(e0.ZH) != 2 {
		t.Fatalf("entry[0] bullet counts = (%d, %d), want (2, 2): %+v", len(e0.EN), len(e0.ZH), e0)
	}
	if e0.EN[0] != "In-app changelog dialog: View the latest changes in Corral via `GET /api/changelog` without leaving the app." {
		t.Errorf("unexpected e0.EN[0]: %q", e0.EN[0])
	}
	if e0.EN[1] != "See Configuration and Ref guide for details. wrapped continuation line for the second item." {
		t.Errorf("unexpected e0.EN[1]: %q", e0.EN[1])
	}
	if e0.ZH[0] != "应用内更新日志弹窗：通过 `GET /api/changelog` 在应用内直接查看最新更新。" {
		t.Errorf("unexpected e0.ZH[0]: %q", e0.ZH[0])
	}
	if e0.ZH[1] != "详见配置说明与参考指南。 续行内容也会合并到本条。" {
		t.Errorf("unexpected e0.ZH[1]: %q", e0.ZH[1])
	}

	// Entry 1: 2026-12-19 – 2026-12-21 paired even when ZH uses ASCII hyphen
	e1 := entries[1]
	if e1.ID != "2026-12-19 – 2026-12-21" || e1.Latest {
		t.Fatalf("unexpected entry[1]: %+v", e1)
	}
	if e1.TitleZH != "2026-12-19 - 2026-12-21" {
		t.Errorf("entry[1] TitleZH = %q, want %q", e1.TitleZH, "2026-12-19 - 2026-12-21")
	}
	if len(e1.EN) != 2 || e1.EN[0] != "Devin structured command approval" {
		t.Errorf("unexpected e1.EN: %+v", e1.EN)
	}
	if e1.EN[1] != "`**keep_bold_in_code**` and `[keep_link](https://example.com)` stay intact." {
		t.Errorf("inline backticks not preserved in e1.EN[1]: %q", e1.EN[1])
	}
	if len(e1.ZH) != 2 || e1.ZH[0] != "Devin 结构化命令审批" {
		t.Errorf("unexpected e1.ZH: %+v", e1.ZH)
	}

	// Entry 2: released 0.4.1 with date
	e2 := entries[2]
	if e2.ID != "0.4.1" || e2.TitleEN != "0.4.1 · 2026-12-09" || e2.TitleZH != "0.4.1 · 2026-12-09" || e2.Latest {
		t.Fatalf("unexpected entry[2]: %+v", e2)
	}
	if len(e2.EN) != 2 || e2.EN[0] != "Fixed crash when opening empty session." || e2.EN[1] != "Updated README." {
		t.Errorf("unexpected e2.EN: %+v", e2.EN)
	}
	if len(e2.ZH) != 2 || e2.ZH[1] != "更新说明文档。" {
		t.Errorf("unexpected e2.ZH: %+v", e2.ZH)
	}

	// Entry 3: released 0.4.0 without date; trailing non-version heading ignored
	e3 := entries[3]
	if e3.ID != "0.4.0" || e3.TitleEN != "0.4.0" || e3.TitleZH != "0.4.0" {
		t.Fatalf("unexpected entry[3]: %+v", e3)
	}
	if len(e3.EN) != 1 || e3.EN[0] != "Initial workbench layout." {
		t.Errorf("unexpected e3.EN: %+v", e3.EN)
	}
}

func TestAppChangelogLegacyCategoryUnreleased(t *testing.T) {
	en := `
## [Unreleased]

### Added

- Added feature A.

### Fixed

- Fixed bug B.

## [0.3.0] - 2026-12-06

### Added

- Old release item.
`
	zh := `
## [未发布]

### 新增

- 新增功能 A。

### 修复

- 修复问题 B。

## [0.3.0] - 2026-12-06

### 新增

- 旧版本条目。
`
	entries := parseAppChangelog(en, zh)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(entries), entries)
	}
	if entries[0].ID != "unreleased" || entries[0].TitleEN != "Unreleased" || entries[0].TitleZH != "未发布" || !entries[0].Latest {
		t.Fatalf("unexpected unreleased entry: %+v", entries[0])
	}
	if len(entries[0].EN) != 2 || len(entries[0].ZH) != 2 {
		t.Fatalf("unreleased bullets = (%d, %d), want (2, 2)", len(entries[0].EN), len(entries[0].ZH))
	}
	if entries[1].ID != "0.3.0" || entries[1].TitleEN != "0.3.0 · 2026-12-06" {
		t.Fatalf("unexpected released entry: %+v", entries[1])
	}
}

func TestAppChangelogCleanBulletTruncationAndBackticks(t *testing.T) {
	// Link containing inline code and bold inside link
	got := cleanChangelogBullet("See [**`corral`**](https://example.com/a_(b)) and `**raw** [x](y)`.")
	want := "See `corral` and `**raw** [x](y)`."
	if got != want {
		t.Fatalf("cleanChangelogBullet = %q, want %q", got, want)
	}

	// Long bullet truncated cleanly at <= 360 runes without dangling backtick
	long := strings.Repeat("word ", 70) + "`very_long_inline_code_token_that_crosses_boundary` tail"
	trunc := cleanChangelogBullet(long)
	if utf8.RuneCountInString(trunc) > maxChangelogBulletRunes {
		t.Fatalf("truncated length %d exceeds %d: %q", utf8.RuneCountInString(trunc), maxChangelogBulletRunes, trunc)
	}
	if !strings.HasSuffix(trunc, "…") {
		t.Fatalf("expected ellipsis suffix, got %q", trunc)
	}
	if strings.Count(trunc, "`")%2 != 0 {
		t.Fatalf("truncated bullet left unmatched backtick: %q", trunc)
	}
}

func TestAppChangelogHTTPHandler(t *testing.T) {
	h := newHarness(t)
	origVer, origCommit := Version, Commit
	Version, Commit = "v0.4.2-test", "abc123456789"
	t.Cleanup(func() { Version, Commit = origVer, origCommit })

	admin := h.admin()

	// Unauthenticated request -> 401
	anon := &client{h: h}
	mustStatus(t, anon.do("GET", "/api/changelog", nil), http.StatusUnauthorized, "unauthenticated changelog")

	// Signed-in request -> 200 with Cache-Control: no-store and parsed embedded entries
	req, err := http.NewRequest("GET", h.ts.URL+"/api/changelog", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", h.cfg.Origin())
	req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: admin.cookie})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/changelog status = %d, want 200", res.StatusCode)
	}
	if cc := res.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want %q", cc, "no-store")
	}

	var payload AppChangelogResponse
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.CurrentVersion != "v0.4.2-test" || payload.CurrentCommit != "abc123456789" {
		t.Errorf("unexpected version/commit: %+v", payload)
	}
	if len(payload.Entries) == 0 {
		t.Fatal("expected non-empty embedded changelog entries")
	}
	if !payload.Entries[0].Latest {
		t.Errorf("expected entries[0].Latest == true: %+v", payload.Entries[0])
	}
	if len(payload.Entries[0].EN) == 0 || len(payload.Entries[0].ZH) == 0 {
		t.Errorf("expected both EN and ZH bullets in latest entry: en=%d zh=%d", len(payload.Entries[0].EN), len(payload.Entries[0].ZH))
	}
}
