package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestQuotaOfConfig(t *testing.T) {
	now := time.Date(2026, 11, 6, 4, 0, 0, 0, time.UTC)
	const signedIn = `"oauthAccount":{"accountUuid":"acc-1"},`
	rec := func(account, five, week string) string {
		return `{` + signedIn + `"other":{"a":1},"cachedUsageUtilization":{"fetchedAtMs":1793937000000,"accountUuid":"` + account + `","utilization":{"five_hour":` + five + `,"seven_day":` + week + `,"seven_day_opus":null}}}`
	}
	const later = `{"utilization":62,"resets_at":"2026-11-08T14:59:59.676874+00:00","limit_dollars":null}`
	const passed = `{"utilization":99,"resets_at":"2026-11-06T03:00:00+00:00"}`

	q, in, _ := quotaOfConfig([]byte(rec("acc-1", later, later)), now)
	if !in || !q.Known || q.UpdatedAt != 1793937000 || q.Weekly == nil || q.Weekly.Used != 62 || q.Weekly.ResetsAt != 1794149999 || q.FiveHour == nil {
		t.Fatalf("%+v %v", q, in)
	}
	// (A window not begun is null: left out, the other said.)
	if q, _, _ := quotaOfConfig([]byte(rec("acc-1", "null", later)), now); !q.Known || q.FiveHour != nil || q.Weekly == nil {
		t.Errorf("no five hours: %+v", q)
	}
	// (Its reset passed: nothing of now.)
	if q, _, _ := quotaOfConfig([]byte(rec("acc-1", passed, later)), now); q.FiveHour != nil || q.Weekly == nil {
		t.Errorf("reset passed: %+v", q)
	}
	if q, in, _ := quotaOfConfig([]byte(rec("acc-1", passed, passed)), now); q.Known || !in {
		t.Errorf("both passed: %+v %v", q, in)
	}
	// (Another account's record: nothing of this one; still signed in.)
	if q, in, _ := quotaOfConfig([]byte(rec("acc-2", later, later)), now); q.Known || !in {
		t.Errorf("another's: %+v %v", q, in)
	}
	// (Not signed in with an account, an API key's say: no record, nothing to ask.)
	if q, in, _ := quotaOfConfig([]byte(`{"cachedUsageUtilization":{"accountUuid":"acc-1","utilization":{"seven_day":`+later+`}}}`), now); q.Known || in {
		t.Errorf("signed out: %+v %v", q, in)
	}
	if q, in, _ := quotaOfConfig([]byte(`{`+signedIn+`"x":1}`), now); q.Known || !in {
		t.Errorf("signed in, nothing kept: %+v %v", q, in)
	}
	// (Of a kind not looked for, or not read: nothing, and no error.)
	if _, _, ok := quotaOfConfig([]byte(`{"oauthAccount":{"accountUuid":"a"},"cachedUsageUtilization":{"fetched`), now); ok {
		t.Error("cut short: taken as read")
	}
	for _, bad := range []string{`not json`, ``, `[]`, rec("acc-1", `{"utilization":"62","resets_at":"x"}`, `{"utilization":140,"resets_at":"2026-11-08T14:59:59Z"}`)} {
		if q, _, _ := quotaOfConfig([]byte(bad), now); q.Known {
			t.Errorf("%q: %+v", bad, q)
		}
	}
}

func TestQuotaOfConfigWeeklyScoped(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	// Real-shaped sample with weekly_all + weekly_scoped (Fable) + weekly_scoped_shares.
	raw := `{"oauthAccount":{"accountUuid":"acc-1"},"cachedUsageUtilization":{"fetchedAtMs":1795868405000,"accountUuid":"acc-1","utilization":{"five_hour":null,"seven_day":{"utilization":84,"resets_at":"2026-11-29T14:59:59.53+00:00"},"limits":[{"kind":"weekly_all","group":"weekly","percent":84,"severity":"warning","resets_at":"2026-11-29T14:59:59.53+00:00","scope":null,"is_active":true},{"kind":"weekly_scoped","group":"weekly","percent":0,"severity":"normal","resets_at":"2026-11-29T15:00:00+00:00","scope":{"model":{"id":null,"display_name":"Fable"},"surface":null},"is_active":false}],"weekly_scoped_shares":[{"limit_index":1,"used_percent_of_weekly":0,"allowance_percent_of_weekly":50}]}}}`
	q, in, ok := quotaOfConfig([]byte(raw), now)
	if !ok || !in || !q.Known || q.Weekly == nil || q.Weekly.Used != 84 {
		t.Fatalf("unexpected base quota: ok=%v in=%v q=%+v", ok, in, q)
	}
	if len(q.WeeklyScoped) != 1 {
		t.Fatalf("expected 1 weekly_scoped entry, got %+v", q.WeeklyScoped)
	}
	fable := q.WeeklyScoped[0]
	if fable.Name != "Fable" || fable.Used != 0 || fable.IsActive || fable.ResetsAt != time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("unexpected fable entry: %+v", fable)
	}
	if fable.AllowancePctOfWeekly == nil || *fable.AllowancePctOfWeekly != 50 {
		t.Fatalf("expected allowance 50, got %+v", fable.AllowancePctOfWeekly)
	}

	// Multiple scoped models: one with share & active, one without share, one expired, one garbled.
	multi := `{"oauthAccount":{"accountUuid":"acc-1"},"cachedUsageUtilization":{"fetchedAtMs":1795868405000,"accountUuid":"acc-1","utilization":{"seven_day":{"utilization":50,"resets_at":"2026-11-29T15:00:00Z"},"limits":[{"kind":"weekly_all","group":"weekly","percent":50,"resets_at":"2026-11-29T15:00:00Z"},{"kind":"weekly_scoped","group":"weekly","percent":20,"resets_at":"2026-11-29T15:00:00Z","scope":{"model":{"display_name":"Fable"}},"is_active":true},{"kind":"weekly_scoped","group":"weekly","percent":10,"resets_at":"2026-11-29T15:00:00Z","scope":{"model":{"display_name":"Sonnet"}},"is_active":false},{"kind":"weekly_scoped","group":"weekly","percent":90,"resets_at":"2026-11-27T15:00:00Z","scope":{"model":{"display_name":"Expired"}}},{"kind":"weekly_scoped","percent":"bad","resets_at":"2026-11-29T15:00:00Z","scope":{"model":{"display_name":"BadPct"}}},{"kind":"weekly_scoped","percent":5,"resets_at":"2026-11-29T15:00:00Z","scope":{"model":{"display_name":""}}}],"weekly_scoped_shares":[{"limit_index":1,"allowance_percent_of_weekly":50},{"limit_index":2,"allowance_percent_of_weekly":0},{"limit_index":99,"allowance_percent_of_weekly":30},"bad-share"]}}}`
	q, _, ok = quotaOfConfig([]byte(multi), now)
	if !ok || !q.Known || len(q.WeeklyScoped) != 2 {
		t.Fatalf("multi scoped failed: ok=%v q=%+v", ok, q)
	}
	if q.WeeklyScoped[0].Name != "Fable" || !q.WeeklyScoped[0].IsActive || q.WeeklyScoped[0].Used != 20 || q.WeeklyScoped[0].AllowancePctOfWeekly == nil || *q.WeeklyScoped[0].AllowancePctOfWeekly != 50 {
		t.Fatalf("unexpected entry 0: %+v", q.WeeklyScoped[0])
	}
	if q.WeeklyScoped[1].Name != "Sonnet" || q.WeeklyScoped[1].IsActive || q.WeeklyScoped[1].Used != 10 || q.WeeklyScoped[1].AllowancePctOfWeekly != nil {
		t.Fatalf("unexpected entry 1: %+v", q.WeeklyScoped[1])
	}

	// Garbled limits/shares types must NEVER break five_hour / seven_day.
	garbled := `{"oauthAccount":{"accountUuid":"acc-1"},"cachedUsageUtilization":{"fetchedAtMs":1795868405000,"accountUuid":"acc-1","utilization":{"five_hour":{"utilization":12,"resets_at":"2026-11-28T16:00:00Z"},"seven_day":{"utilization":84,"resets_at":"2026-11-29T15:00:00Z"},"limits":"unexpected-string","weekly_scoped_shares":42}}}`
	q, _, ok = quotaOfConfig([]byte(garbled), now)
	if !ok || !q.Known || q.FiveHour == nil || q.FiveHour.Used != 12 || q.Weekly == nil || q.Weekly.Used != 84 || len(q.WeeklyScoped) != 0 {
		t.Fatalf("garbled limits broke base windows: ok=%v q=%+v", ok, q)
	}
}

// However many look, an account on a host has it asked at most once in quotaEvery.
func TestQuotaRunsAtMostSoOften(t *testing.T) {
	var r quotaRuns
	at := time.Date(2026, 11, 6, 4, 0, 0, 0, time.UTC)
	n := 0
	for i := 0; i < 24*60; i++ { // (a look a minute for a day)
		if r.due("a", at.Add(time.Duration(i)*time.Minute)) {
			n++
		}
	}
	if n != 96 {
		t.Errorf("%d in a day", n)
	}
	if !r.due("b", at) {
		t.Error("another account is its own")
	}
}

// Run on a shell as the host's, on a config as Claude Code writes it: what is printed
// is the account's id and the quota, read as they are; nothing else of the file.
func TestQuotaRead(t *testing.T) {
	home := t.TempDir()
	run := func() (string, error) {
		c := exec.Command("sh", "-c", quotaReadCommand())
		c.Env = append(os.Environ(), "HOME="+home)
		out, err := c.Output()
		return string(out), err
	}
	f := filepath.Join(home, ".claude.json")
	if out, err := run(); err != nil || strings.TrimSpace(out) != "{}" {
		t.Fatalf("no file: %q %v", out, err)
	}
	later := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339Nano)
	cfg := map[string]any{
		"numStartups":   3,
		"mcpServers":    map[string]any{"x": map[string]any{"env": map[string]any{"TOKEN": "server-key-kept-here"}}},
		"primaryApiKey": "sk-kept-here",
		"oauthAccount":  map[string]any{"accountUuid": "acc-1", "emailAddress": "someone@example.com", "organizationUuid": "org-1"},
		"cachedUsageUtilization": map[string]any{"fetchedAtMs": 1793937000000, "accountUuid": "acc-1", "utilization": map[string]any{
			"five_hour": nil, "seven_day": map[string]any{"utilization": 62, "resets_at": later}, "extra_usage": map[string]any{"is_enabled": false},
			"limits": []any{
				map[string]any{"kind": "weekly_all", "group": "weekly", "percent": 62, "resets_at": later, "is_active": true},
				map[string]any{"kind": "weekly_scoped", "group": "weekly", "percent": 0, "resets_at": later, "scope": map[string]any{"model": map[string]any{"id": nil, "display_name": "Fable"}, "surface": nil}, "is_active": false},
			},
			"weekly_scoped_shares": []any{
				map[string]any{"limit_index": 1, "used_percent_of_weekly": 0, "allowance_percent_of_weekly": 50},
			}}},
		"zLast": map[string]any{"utilization": 1},
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	os.WriteFile(f, b, 0o600)
	out, err := run()
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{"server-key-kept-here", "sk-kept-here", "someone@example.com", "org-1", "numStartups"} {
		if strings.Contains(out, kept) {
			t.Errorf("%q left the host: %s", kept, out)
		}
	}
	q, in, ok := quotaOfConfig([]byte(out), time.Now())
	if !ok || !in || !q.Known || q.Weekly == nil || q.Weekly.Used != 62 || q.FiveHour != nil || q.UpdatedAt != 1793937000 {
		t.Errorf("%q: %+v %v %v", out, q, in, ok)
	}
	if len(q.WeeklyScoped) != 1 || q.WeeklyScoped[0].Name != "Fable" || q.WeeklyScoped[0].AllowancePctOfWeekly == nil || *q.WeeklyScoped[0].AllowancePctOfWeekly != 50 {
		t.Errorf("weekly_scoped through quotaReadCommand: %+v", q.WeeklyScoped)
	}
	// (As the last key of the file too: no comma after its block.)
	b, _ = json.MarshalIndent(map[string]any{"a": 1, "cachedUsageUtilization": cfg["cachedUsageUtilization"], "oauthAccount": map[string]any{"accountUuid": "acc-1"}}, "", "  ")
	os.WriteFile(f, b, 0o600)
	out, _ = run()
	if q, in, ok := quotaOfConfig([]byte(out), time.Now()); !ok || !in || !q.Known {
		t.Errorf("last key: %q", out)
	}
	// (Signed in, nothing kept; neither.)
	os.WriteFile(f, []byte("{\n  \"oauthAccount\": {\n    \"accountUuid\": \"a\"\n  }\n}\n"), 0o600)
	out, _ = run()
	if _, in, ok := quotaOfConfig([]byte(out), time.Now()); !ok || !in {
		t.Errorf("signed in: %q", out)
	}
	os.WriteFile(f, []byte("{\n  \"x\": 1\n}\n"), 0o600)
	out, _ = run()
	if _, in, ok := quotaOfConfig([]byte(out), time.Now()); !ok || in {
		t.Errorf("neither: %q", out)
	}
	// (Cut short in its block: an error, not "none". All on one line: nothing found.)
	os.WriteFile(f, []byte("{\n  \"cachedUsageUtilization\": {\n    \"fetchedAtMs\": 1"), 0o600)
	if _, err := run(); err == nil {
		t.Error("cut short: no error")
	}
	os.WriteFile(f, []byte(`{"oauthAccount":{"accountUuid":"a"},"cachedUsageUtilization":{}}`), 0o600)
	out, _ = run()
	if _, in, ok := quotaOfConfig([]byte(out), time.Now()); !ok || in {
		t.Errorf("one line: %q", out)
	}
	// (A link in its place: no config of this account's.)
	os.Remove(f)
	target := filepath.Join(t.TempDir(), "other")
	os.WriteFile(target, []byte("{\n  \"oauthAccount\": {\n    \"accountUuid\": \"a\"\n  }\n}\n"), 0o600)
	os.Symlink(target, f)
	if out, _ := run(); strings.TrimSpace(out) != "{}" {
		t.Errorf("a link: %q", out)
	}
}

// The limit on the host: a second run within it does not start Claude Code, whoever
// sets it going; and with no nice there, it starts all the same.
func TestQuotaRefreshOnTheHost(t *testing.T) {
	home := t.TempDir()
	emptyProc := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	os.MkdirAll(bin, 0o755)
	seen := filepath.Join(home, "asked")
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+seen+"\n"), 0o755)
	run := func() {
		c := exec.Command("sh", "-c", quotaRefreshCommand(0))
		c.Env = append(os.Environ(),
			"HOME="+home,
			"CLAUDE_CONFIG_DIR=",
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=",
			"CORRAL_TEST_PROC_ROOT="+emptyProc,
		)
		if err := c.Run(); err != nil {
			t.Fatal(err)
		}
	}
	run()
	run()
	b, _ := os.ReadFile(seen)
	if got := strings.Count(string(b), "\n"); got != 1 || !strings.HasPrefix(string(b), "-p /usage --output-format json --tools  --strict-mcp-config --setting-sources  --no-session-persistence") {
		t.Fatalf("%q", b)
	}
	// (The mark old: again.)
	old := time.Now().Add(-quotaEvery - time.Minute)
	os.Chtimes(filepath.Join(home, ".cache", "corral", "usage-asked"), old, old)
	run()
	b, _ = os.ReadFile(seen)
	if strings.Count(string(b), "\n") != 2 {
		t.Errorf("after the limit: %q", b)
	}
}

func TestQuotaRefreshRespectsDisableNonessentialTraffic(t *testing.T) {
	cmdStr := quotaRefreshCommand(0)
	if strings.Contains(cmdStr, "unset CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC") {
		t.Fatalf("quotaRefreshCommand must not unset CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: %s", cmdStr)
	}
	shCheck := exec.Command("sh", "-n")
	shCheck.Stdin = strings.NewReader(cmdStr)
	if out, err := shCheck.CombinedOutput(); err != nil {
		t.Fatalf("quotaRefreshCommand sh -n failed: %v\n%s", err, out)
	}

	home := t.TempDir()
	emptyProc := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	os.MkdirAll(bin, 0o755)
	seen := filepath.Join(home, "asked")
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nprintf 'ran\\n' >> "+seen+"\n"), 0o755)

	// 1. Shell environment sets CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 -> must skip.
	c1 := exec.Command("sh", "-c", quotaRefreshCommand(0))
	c1.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CORRAL_TEST_PROC_ROOT="+emptyProc)
	out1, err := c1.Output()
	if err != nil {
		t.Fatalf("shell env skip run failed: %v", err)
	}
	if strings.TrimSpace(string(out1)) != "skipped" {
		t.Fatalf("expected skipped output, got %q", string(out1))
	}
	if b, _ := os.ReadFile(seen); len(b) != 0 {
		t.Fatalf("claude must not run when shell has CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1, got %q", b)
	}

	// 2. Target Claude process /proc/<pid>/environ sets CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 -> must skip.
	//    Use a synthetic /proc root so host processes never interfere.
	pidProc := t.TempDir()
	const targetPID = 4242
	pidDir := filepath.Join(pidProc, fmt.Sprintf("%d", targetPID))
	if err := os.MkdirAll(pidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "environ"), []byte("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	c2 := exec.Command("sh", "-c", quotaRefreshCommand(targetPID))
	c2.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=", "CORRAL_TEST_PROC_ROOT="+pidProc)
	out2, err := c2.Output()
	if err != nil {
		t.Fatalf("proc environ skip run failed: %v", err)
	}
	if strings.TrimSpace(string(out2)) != "skipped" {
		t.Fatalf("expected skipped output for pid, got %q", string(out2))
	}
	if b, _ := os.ReadFile(seen); len(b) != 0 {
		t.Fatalf("claude must not run when /proc/<pid>/environ sets CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1, got %q", b)
	}

	// 3. pid == 0 (e.g. manual refresh from Subscriptions page without opening
	//    the conversation): host scan finds a running user-owned `claude` process
	//    with CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 and skips.
	scanProc := t.TempDir()
	clDir := filepath.Join(scanProc, "4243")
	if err := os.MkdirAll(clDir, 0o755); err != nil {
		t.Fatal(err)
	}
	uid := os.Getuid()
	if err := os.WriteFile(filepath.Join(clDir, "comm"), []byte("claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clDir, "status"), []byte(fmt.Sprintf("Name:\tclaude\nUid:\t%d\t%d\t%d\t%d\n", uid, uid, uid, uid)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clDir, "environ"), []byte("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1\x00SECRET_TOKEN=must-not-leak\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	c3 := exec.Command("sh", "-c", quotaRefreshCommand(0))
	c3.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=", "CORRAL_TEST_PROC_ROOT="+scanProc)
	out3, err := c3.Output()
	if err != nil {
		t.Fatalf("pid=0 proc scan skip run failed: %v", err)
	}
	if strings.TrimSpace(string(out3)) != "skipped" || strings.Contains(string(out3), "must-not-leak") {
		t.Fatalf("expected clean 'skipped' output from proc scan, got %q", string(out3))
	}

	// 3b. Stale/dead positive pid: /proc/<pid>/environ is gone, but the host
	//     scan must still run and find the user's live `claude` process with
	//     CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1.
	const stalePID = 99999
	c3b := exec.Command("sh", "-c", quotaRefreshCommand(stalePID))
	c3b.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=", "CORRAL_TEST_PROC_ROOT="+scanProc)
	out3b, err := c3b.Output()
	if err != nil {
		t.Fatalf("stale positive pid proc scan skip run failed: %v", err)
	}
	if strings.TrimSpace(string(out3b)) != "skipped" || strings.Contains(string(out3b), "must-not-leak") {
		t.Fatalf("expected clean 'skipped' output for stale pid=%d, got %q", stalePID, string(out3b))
	}
	if b, _ := os.ReadFile(seen); len(b) != 0 {
		t.Fatalf("claude must not run when proc scan finds CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1, got %q", b)
	}

	// 4. ~/.claude/settings.json sets env.CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC -> must skip on host without leaking secrets.
	cfgDir := filepath.Join(home, ".claude")
	os.MkdirAll(cfgDir, 0o700)
	settingsPath := filepath.Join(cfgDir, "settings.json")
	os.WriteFile(settingsPath, []byte(`{"apiKey":"sk-settings-secret","env":{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1"}}`), 0o600)
	c4 := exec.Command("sh", "-c", quotaRefreshCommand(0))
	c4.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=", "CORRAL_TEST_PROC_ROOT="+emptyProc)
	out4, err := c4.Output()
	if err != nil {
		t.Fatalf("settings.json skip run failed: %v", err)
	}
	if strings.TrimSpace(string(out4)) != "skipped" || strings.Contains(string(out4), "sk-settings-secret") {
		t.Fatalf("expected clean 'skipped' output from settings.json check, got %q", string(out4))
	}
	if b, _ := os.ReadFile(seen); len(b) != 0 {
		t.Fatalf("claude must not run when settings.json disables nonessential traffic, got %q", b)
	}
	os.Remove(settingsPath)

	// 5. When unset (or =0), claude runs normally.
	c5 := exec.Command("sh", "-c", quotaRefreshCommand(0))
	c5.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=0", "CORRAL_TEST_PROC_ROOT="+emptyProc)
	if err := c5.Run(); err != nil {
		t.Fatalf("normal run failed: %v", err)
	}
	if b, _ := os.ReadFile(seen); strings.Count(string(b), "\n") != 1 {
		t.Fatalf("expected claude to run once when CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=0, got %q", b)
	}
}

func TestPlanOfClaudeAuthStatus(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "claude max",
			raw:  `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","email":"user@example.com","orgId":"org-1","subscriptionType":"max"}`,
			want: "Claude Max",
		},
		{
			name: "claude pro",
			raw:  `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"pro"}`,
			want: "Claude Pro",
		},
		{
			name: "claude team",
			raw:  `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"team"}`,
			want: "Claude Team",
		},
		{
			name: "claude enterprise",
			raw:  `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"enterprise"}`,
			want: "Claude Enterprise",
		},
		{
			name: "claude max 20x via rateLimitTier",
			raw:  `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"max","rateLimitTier":"default_claude_max_20x"}`,
			want: "Claude Max 20x",
		},
		{
			name: "claude max 5x via rateLimitTier",
			raw:  `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"max","rateLimitTier":"default_claude_max_5x"}`,
			want: "Claude Max 5x",
		},
		{
			name: "api key auth ignored",
			raw:  `{"loggedIn":true,"authMethod":"api_key","apiProvider":"firstParty","subscriptionType":"max"}`,
			want: "",
		},
		{
			name: "bedrock provider ignored",
			raw:  `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"bedrock","subscriptionType":"enterprise"}`,
			want: "",
		},
		{
			name: "logged out",
			raw:  `{"loggedIn":false,"authMethod":"none","subscriptionType":"max"}`,
			want: "",
		},
		{
			name: "unknown subscriptionType omitted",
			raw:  `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"unknown"}`,
			want: "",
		},
		{
			name: "invalid json",
			raw:  `not json`,
			want: "",
		},
	}
	for _, tc := range cases {
		if got := planOfClaudeAuthStatus([]byte(tc.raw)); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}

	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(claudeAuthStatusCommand())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("claudeAuthStatusCommand sh -n failed: %v\n%s", err, out)
	}
}

func TestClaudePlanCache(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	c := &claudePlanCache{nowFn: clock, wait: 100 * time.Millisecond}
	var calls int
	fetch := func(ctx context.Context) (string, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return "Claude Max", nil
	}
	if got := c.get(context.Background(), "1\x001\x00acc-1", fetch); got != "Claude Max" {
		t.Fatalf("cold get = %q, want Claude Max", got)
	}
	// Second call within TTL hits cache without calling fetch again.
	if got := c.get(context.Background(), "1\x001\x00acc-1", fetch); got != "Claude Max" {
		t.Fatalf("cached get = %q, want Claude Max", got)
	}
	mu.Lock()
	if calls != 1 {
		t.Fatalf("expected 1 fetch call, got %d", calls)
	}
	mu.Unlock()

	// Advancing past TTL refreshes.
	advance(claudePlanFresh + time.Minute)
	if got := c.get(context.Background(), "1\x001\x00acc-1", func(context.Context) (string, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return "Claude Pro", nil
	}); got != "Claude Pro" {
		t.Fatalf("refreshed get = %q, want Claude Pro", got)
	}

	// A slow fetch beyond wait budget returns "" without blocking quota, and populates cache once done.
	done := make(chan struct{})
	slow := func(context.Context) (string, error) {
		<-done
		return "Claude Team", nil
	}
	if got := c.get(context.Background(), "1\x002\x00acc-2", slow); got != "" {
		t.Fatalf("slow get = %q, want empty on wait timeout", got)
	}
	close(done)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if got := c.get(context.Background(), "1\x002\x00acc-2", slow); got == "Claude Team" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected background completion of slow fetch to populate cache")
}

func TestQuotaOfAgyUsage(t *testing.T) {
	raw := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
		{"name":"Gemini Models","buckets":[
			{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.4768,"reset_time":"2026-11-26T12:20:38Z"},
			{"id":"gemini-5h","window":"5h","remaining_fraction":0.8371,"reset_time":"2026-11-21T05:24:40Z"}
		]},
		{"name":"Claude and GPT models","buckets":[
			{"id":"3p-weekly","window":"weekly","remaining_fraction":1,"reset_time":"2026-11-28T01:04:04Z"},
			{"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"2026-11-21T06:04:04Z"}
		]},
		{"name":"Gemini 4 Argon","buckets":[
			{"id":"gemini-argon-wtu-weekly","window":"weekly","remaining_fraction":1,"reset_time":"2026-11-28T01:04:04Z"}
		]}
	]}}}`)
	now := time.Date(2026, 11, 21, 1, 5, 0, 0, time.UTC)
	q, ok := quotaOfAgyUsage(raw, now)
	if !ok || !q.Known || len(q.Groups) != 3 {
		t.Fatalf("got ok=%v q=%+v", ok, q)
	}
	if q.Groups[0].Name != "Gemini Models" || q.Groups[0].FiveHour == nil || q.Groups[0].Weekly == nil {
		t.Fatalf("group 0 = %+v", q.Groups[0])
	}
	if q.Groups[0].FiveHour.Used < 16 || q.Groups[0].FiveHour.Used > 16.5 {
		t.Fatalf("5h used = %v, want ~16.3", q.Groups[0].FiveHour.Used)
	}
	if q.Groups[0].Weekly.Used < 52 || q.Groups[0].Weekly.Used > 52.5 {
		t.Fatalf("weekly used = %v, want ~52.3", q.Groups[0].Weekly.Used)
	}
	if q.Groups[1].FiveHour.Used != 0 || q.Groups[2].FiveHour != nil || q.Groups[2].Weekly.Used != 0 {
		t.Fatalf("groups 1/2 = %+v / %+v", q.Groups[1], q.Groups[2])
	}
	if q.UpdatedAt != now.Unix() {
		t.Fatalf("UpdatedAt = %d, want %d", q.UpdatedAt, now.Unix())
	}
	if _, ok := quotaOfAgyUsage([]byte(`not json`), now); ok {
		t.Fatal("expected invalid json to fail")
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(agyQuotaCommand())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("agyQuotaCommand sh -n failed: %v\n%s", err, out)
	}
}

func TestQuotaOfAgyUsageWithCreditsPlan(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	usageJSON := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
		{"name":"Gemini Models","buckets":[
			{"id":"gemini-5h","window":"5h","remaining_fraction":0.99,"reset_time":"2026-11-26T17:00:00Z"},
			{"id":"gemini-weekly","window":"weekly","remaining_fraction":1,"reset_time":"2026-12-03T12:00:00Z"}
		]}
	]}}}`
	creditsUltra := `{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":25000,"plan_name":"Google AI Ultra","upgrade_uri":"https://one.google.com"}}}`
	creditsPro := `{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":1000,"plan_name":"  Google AI   Pro  "}}}`
	creditsUnknown := `{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":0,"plan_name":"Unknown"}}}`
	creditsEmpty := `{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":0}}}`

	q, ok := quotaOfAgyUsage([]byte(usageJSON+"\n"+creditsUltra), now)
	if !ok || !q.Known || q.Plan != "Google AI Ultra" || len(q.Groups) != 1 {
		t.Fatalf("usage + ultra credits: ok=%v q=%+v", ok, q)
	}
	if q.RemainingCredits == nil || *q.RemainingCredits != 25000 {
		t.Fatalf("usage + ultra remaining_credits = %v, want 25000", q.RemainingCredits)
	}
	q, ok = quotaOfAgyUsage([]byte(usageJSON+"\n"+creditsPro), now)
	if !ok || !q.Known || q.Plan != "Google AI Pro" {
		t.Fatalf("usage + pro credits: ok=%v q=%+v", ok, q)
	}
	if q.RemainingCredits == nil || *q.RemainingCredits != 1000 {
		t.Fatalf("usage + pro remaining_credits = %v, want 1000", q.RemainingCredits)
	}
	// Unknown or missing plan_name must remain empty (never "Unknown"), and 0/omitted remaining_credits must remain nil.
	for _, tail := range []string{creditsUnknown, creditsEmpty, `{"status":"ERROR"}`, `warning: credits unavailable`} {
		q, ok := quotaOfAgyUsage([]byte(usageJSON+"\n"+tail), now)
		if !ok || !q.Known || q.Plan != "" || len(q.Groups) != 1 || q.RemainingCredits != nil {
			t.Errorf("tail %q: ok=%v q=%+v", tail, ok, q)
		}
	}
	// Credits alone without usage must not pass as valid quota.
	if _, ok := quotaOfAgyUsage([]byte(creditsUltra), now); ok {
		t.Error("credits without usage should fail")
	}
	// Real agy output where /credits has only remaining_credits (no plan_name) and
	// a 100%-remaining bucket uses epoch reset_time.
	realUsage := `{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.2320464551448822,"reset_time":"2026-12-03T07:01:52Z"},{"id":"gemini-5h","window":"5h","remaining_fraction":0.9241782426834106,"reset_time":"2026-12-01T07:14:17Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},{"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`
	realCredits := `{"conversation_id":"","status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":0}}}`
	q, ok = quotaOfAgyUsage([]byte(realUsage+"\n\n"+realCredits), now)
	if !ok || !q.Known || q.Plan != "" || len(q.Groups) != 2 || q.RemainingCredits != nil {
		t.Fatalf("real agy output: ok=%v q=%+v", ok, q)
	}
	if q.Groups[0].Weekly == nil || q.Groups[0].Weekly.Used < 76.5 || q.Groups[0].Weekly.Used > 77.0 {
		t.Fatalf("real agy gemini weekly used = %+v, want ~76.8", q.Groups[0].Weekly)
	}
}

func TestLoadPersistedAgyQuotaMetadataFallback(t *testing.T) {
	newer := quotaInfo{Known: true, UpdatedAt: 2000}
	persisted := &quotaInfo{Known: true, UpdatedAt: 1000, Account: "user@example.com", Plan: "Google AI Ultra"}
	got, _ := newerQuota(newer, time.Unix(2000, 0), persisted)
	if got.UpdatedAt != 2000 || got.Account != "user@example.com" || got.Plan != "Google AI Ultra" {
		t.Fatalf("newerQuota metadata preserve = %+v", got)
	}
	persistedHost := &quotaInfo{Known: true, UpdatedAt: 1000, Account: "host:42", Plan: "Unknown"}
	got2, _ := newerQuota(newer, time.Unix(2000, 0), persistedHost)
	if got2.Account != "" || got2.Plan != "" {
		t.Fatalf("newerQuota should ignore host:* account and Unknown plan, got %+v", got2)
	}
}

func TestQuotaOfAgyUsageExhaustedOmittedAndTierDisplayName(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	// 1. agy 1.6.1 omits remaining_fraction when 0.0 (100% used) while keeping window + post-epoch reset_time.
	//    Explicit JSON null, epoch reset_time, missing reset_time, or unknown window must still be skipped.
	exhaustedRaw := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
		{"name":"Gemini Models","buckets":[
			{"id":"gemini-5h","window":"5h","reset_time":"2026-12-19T17:00:00Z"},
			{"id":"gemini-weekly","window":"weekly","reset_time":"2026-12-26T12:00:00Z"}
		]},
		{"name":"Claude and GPT models","buckets":[
			{"id":"3p-5h","window":"5h","remaining_fraction":null,"reset_time":"2026-12-19T17:00:00Z"},
			{"id":"3p-weekly","window":"weekly","remaining_fraction":0.25,"reset_time":"2026-12-26T12:00:00Z"}
		]},
		{"name":"Invalid Omitted Buckets","buckets":[
			{"id":"epoch-5h","window":"5h","reset_time":"1970-01-01T00:00:00Z"},
			{"id":"empty-weekly","window":"weekly","reset_time":""},
			{"id":"bad-ts","window":"5h","reset_time":"not-a-timestamp"},
			{"id":"other-win","window":"monthly","reset_time":"2026-12-26T12:00:00Z"}
		]}
	]}}}`)
	q, ok := quotaOfAgyUsage(exhaustedRaw, now)
	if !ok || !q.Known {
		t.Fatalf("exhausted parse failed: ok=%v q=%+v", ok, q)
	}
	if len(q.Groups) != 2 {
		t.Fatalf("expected 2 valid groups (invalid omitted group skipped), got %d: %+v", len(q.Groups), q.Groups)
	}
	g0 := q.Groups[0]
	if g0.Name != "Gemini Models" || g0.FiveHour == nil || g0.Weekly == nil {
		t.Fatalf("group 0 = %+v, want both 5h and weekly exhausted windows", g0)
	}
	if g0.FiveHour.Used != 100 || g0.FiveHour.ResetsAt != time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("group 0 5h = %+v, want Used=100 and valid ResetsAt", g0.FiveHour)
	}
	if g0.Weekly.Used != 100 || g0.Weekly.ResetsAt != time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("group 0 weekly = %+v, want Used=100 and valid ResetsAt", g0.Weekly)
	}
	g1 := q.Groups[1]
	if g1.Name != "Claude and GPT models" || g1.FiveHour != nil {
		t.Fatalf("explicit remaining_fraction: null must be skipped, got group 1 = %+v", g1)
	}
	if g1.Weekly == nil || g1.Weekly.Used != 75 {
		t.Fatalf("group 1 weekly = %+v, want Used=75", g1.Weekly)
	}

	// 2. tier_display_name fallback in credits and usage payloads, normalized via cleanPlanName.
	usageBase := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"g-5h","window":"5h","reset_time":"2026-12-19T17:00:00Z"}]}]}}}`
	creditsTierOnly := `{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":1000,"tier_display_name":"  Google AI   Ultra  "}}}`
	creditsPlanUnknownTierValid := `{"status":"SUCCESS","command":{"name":"credits","data":{"plan_name":"Unknown","tier_display_name":"Google AI Pro"}}}`
	creditsBothPresent := `{"status":"SUCCESS","command":{"name":"credits","data":{"plan_name":"Google AI Ultra","tier_display_name":"Google AI Pro"}}}`
	creditsTierPlaceholder := `{"status":"SUCCESS","command":{"name":"credits","data":{"tier_display_name":"Unknown"}}}`
	usageWithTier := `{"status":"SUCCESS","command":{"name":"usage","data":{"tier_display_name":"Google AI Enterprise","groups":[{"name":"Gemini Models","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.5,"reset_time":"2026-12-19T17:00:00Z"}]}]}}}`

	q, ok = quotaOfAgyUsage([]byte(usageBase+"\n"+creditsTierOnly), now)
	if !ok || !q.Known || q.Plan != "Google AI Ultra" {
		t.Fatalf("credits tier_display_name only: ok=%v q=%+v", ok, q)
	}
	q, ok = quotaOfAgyUsage([]byte(usageBase+"\n"+creditsPlanUnknownTierValid), now)
	if !ok || !q.Known || q.Plan != "Google AI Pro" {
		t.Fatalf("credits Unknown plan_name fallback to tier_display_name: ok=%v q=%+v", ok, q)
	}
	q, ok = quotaOfAgyUsage([]byte(usageBase+"\n"+creditsBothPresent), now)
	if !ok || !q.Known || q.Plan != "Google AI Ultra" {
		t.Fatalf("credits plan_name should take precedence over tier_display_name: ok=%v q=%+v", ok, q)
	}
	q, ok = quotaOfAgyUsage([]byte(usageBase+"\n"+creditsTierPlaceholder), now)
	if !ok || !q.Known || q.Plan != "" {
		t.Fatalf("credits placeholder tier_display_name must be cleaned to empty: ok=%v q=%+v", ok, q)
	}
	q, ok = quotaOfAgyUsage([]byte(usageWithTier), now)
	if !ok || !q.Known || q.Plan != "Google AI Enterprise" {
		t.Fatalf("usage tier_display_name fallback: ok=%v q=%+v", ok, q)
	}
}

func TestAgyQuotaCommandHostMarkerAndLoginChecks(t *testing.T) {
	now := time.Now()
	usageJSON := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.75,"reset_time":"2026-12-02T17:00:00Z"}]}]}}}`
	creditsJSON := `{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":25000,"plan_name":"Google AI Ultra"}}}`

	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(home, "agy-calls.log")
	markerPath := filepath.Join(home, ".cache", "corral", "agy-usage-asked")

	runCmd := func(extraPath string) ([]byte, error) {
		c := exec.Command("sh", "-c", agyQuotaCommand())
		pathEnv := "/usr/bin:/bin"
		if extraPath != "" {
			pathEnv = extraPath + ":" + pathEnv
		}
		c.Env = []string{"HOME=" + home, "PATH=" + pathEnv}
		return c.Output()
	}

	// 1. No agy binary on host -> exits 127 without creating marker.
	if _, err := runCmd(""); err == nil {
		t.Fatal("expected exit 127 when agy is missing")
	} else {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 127 {
			t.Fatalf("expected exit 127, got %v", err)
		}
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("marker must not be created when agy is missing")
	}

	// Install fake agy binary.
	fakeAgy := filepath.Join(bin, "agy")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + logFile + "\nif [ \"$1\" = \"usage\" ] || [ \"$2\" = \"/usage\" ]; then\n  printf '%s\\n' '" + usageJSON + "'\nelif [ \"$2\" = \"/credits\" ]; then\n  printf '%s\\n' '" + creditsJSON + "'\nfi\n"
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// 2. agy binary present, but ~/.gemini/antigravity-cli missing (not signed in) -> exits 0, runs 0 times, no marker.
	out, err := runCmd("")
	if err != nil {
		t.Fatalf("not signed in run failed: %v", err)
	}
	if len(bytes.TrimSpace(out)) != 0 {
		t.Fatalf("expected empty output when not signed in, got %q", out)
	}
	if b, _ := os.ReadFile(logFile); len(b) != 0 {
		t.Fatalf("agy must not run when ~/.gemini/antigravity-cli does not exist, got %q", b)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("marker must not be created when not signed in")
	}

	// 3. Create ~/.gemini/antigravity-cli -> first run invokes /usage + /credits and writes marker.
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err = runCmd("")
	if err != nil {
		t.Fatalf("first agyQuotaCommand failed: %v", err)
	}
	if q, ok := quotaOfAgyUsage(out, now); !ok || !q.Known || q.Plan != "Google AI Ultra" {
		t.Fatalf("first run parse failed: ok=%v q=%+v out=%q", ok, q, out)
	}
	if b, _ := os.ReadFile(logFile); strings.Count(string(b), "\n") != 2 {
		t.Fatalf("expected 2 agy invocations (/usage + /credits), got %q", b)
	}

	// 4. Second run within 15 min -> host marker blocks it and prints "throttled <mtime>", zero new agy runs.
	out2, err := runCmd("")
	if err != nil {
		t.Fatalf("throttled run failed: %v", err)
	}
	if hostLast, throttled := parseAgyThrottled(out2, time.Now().Add(time.Second)); !throttled || hostLast.IsZero() {
		t.Fatalf("expected throttled output with mtime, got %q (throttled=%v last=%v)", out2, throttled, hostLast)
	}
	if b, _ := os.ReadFile(logFile); strings.Count(string(b), "\n") != 2 {
		t.Fatalf("second run within 15 min must not invoke agy, got %q", b)
	}

	// 5. Backdate marker past 15 minutes and test /credits failure tolerance.
	failCreditsScript := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + logFile + "\nif [ \"$1\" = \"usage\" ] || [ \"$2\" = \"/usage\" ]; then\n  printf '%s\\n' '" + usageJSON + "'\nelse\n  exit 1\nfi\n"
	if err := os.WriteFile(fakeAgy, []byte(failCreditsScript), 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-agyQuotaEvery - time.Minute)
	if err := os.Chtimes(markerPath, old, old); err != nil {
		t.Fatal(err)
	}
	out3, err := runCmd("")
	if err != nil {
		t.Fatalf("post-15m run should tolerate /credits failure: %v", err)
	}
	if q, ok := quotaOfAgyUsage(out3, now); !ok || !q.Known || q.Plan != "" {
		t.Fatalf("post-15m parse without credits: ok=%v q=%+v", ok, q)
	}
	if b, _ := os.ReadFile(logFile); strings.Count(string(b), "\n") != 4 {
		t.Fatalf("expected 4 total agy invocations after 15m, got %q", b)
	}

	// 6. installation_id present with all three OAuth token files missing -> prints signed_out without invoking agy.
	t.Run("installation_id_without_oauth_tokens_signed_out", func(t *testing.T) {
		h := t.TempDir()
		bDir := filepath.Join(h, ".local", "bin")
		if err := os.MkdirAll(bDir, 0o755); err != nil {
			t.Fatal(err)
		}
		agyDir := filepath.Join(h, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(agyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agyDir, "installation_id"), []byte("inst-1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		subLog := filepath.Join(h, "agy-calls.log")
		subScript := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + subLog + "\n"
		if err := os.WriteFile(filepath.Join(bDir, "agy"), []byte(subScript), 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("sh", "-c", agyQuotaCommand())
		c.Env = []string{"HOME=" + h, "PATH=/usr/bin:/bin"}
		out, err := c.Output()
		if err != nil {
			t.Fatalf("signed_out run failed: %v", err)
		}
		if strings.TrimSpace(string(out)) != "signed_out" {
			t.Fatalf("expected signed_out when all oauth token files are missing, got %q", out)
		}
		if b, _ := os.ReadFile(subLog); len(b) != 0 {
			t.Fatalf("agy must not run when signed_out, got %q", b)
		}
	})

	// 7. Standalone CLI login (only legacy non-empty antigravity-oauth-token alongside installation_id,
	//    no -unified / -unified-session) must NOT report signed_out and must invoke `agy usage --output-format json`.
	t.Run("installation_id_with_legacy_oauth_token_runs_usage", func(t *testing.T) {
		h := t.TempDir()
		bDir := filepath.Join(h, ".local", "bin")
		if err := os.MkdirAll(bDir, 0o755); err != nil {
			t.Fatal(err)
		}
		agyDir := filepath.Join(h, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(agyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agyDir, "installation_id"), []byte("inst-legacy\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agyDir, "antigravity-oauth-token"), []byte("tok\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		subLog := filepath.Join(h, "agy-calls.log")
		subScript := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + subLog + "\nif [ \"$1\" = \"usage\" ]; then\n  printf '%s\\n' '" + usageJSON + "'\nelif [ \"$2\" = \"/credits\" ]; then\n  printf '%s\\n' '" + creditsJSON + "'\nfi\n"
		if err := os.WriteFile(filepath.Join(bDir, "agy"), []byte(subScript), 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("sh", "-c", agyQuotaCommand())
		c.Env = []string{"HOME=" + h, "PATH=/usr/bin:/bin"}
		out, err := c.Output()
		if err != nil {
			t.Fatalf("legacy oauth token run failed: %v", err)
		}
		if strings.TrimSpace(string(out)) == "signed_out" {
			t.Fatalf("legacy antigravity-oauth-token was misclassified as signed_out")
		}
		if q, ok := quotaOfAgyUsage(out, now); !ok || !q.Known || q.Plan != "Google AI Ultra" {
			t.Fatalf("legacy oauth token parse failed: ok=%v q=%+v out=%q", ok, q, out)
		}
		logBytes, err := os.ReadFile(subLog)
		if err != nil {
			t.Fatalf("read agy log: %v", err)
		}
		if !strings.Contains(string(logBytes), "usage --output-format json") {
			t.Fatalf("expected `agy usage --output-format json` invocation, got %q", string(logBytes))
		}
	})
}

func TestAgyQuotaCommandParallelAndCleanupOnFailure(t *testing.T) {
	shCheck := exec.Command("sh", "-n")
	shCheck.Stdin = strings.NewReader(agyQuotaClearMarkerCommand())
	if out, err := shCheck.CombinedOutput(); err != nil {
		t.Fatalf("agyQuotaClearMarkerCommand sh -n failed: %v\n%s", err, out)
	}

	usageJSON := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.8,"reset_time":"2026-12-02T17:00:00Z"}]}]}}}`
	creditsJSON := `{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":500,"plan_name":"Google AI Pro"}}}`

	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeAgy := filepath.Join(bin, "agy")
	markerPath := filepath.Join(home, ".cache", "corral", "agy-usage-asked")
	corralCache := filepath.Join(home, ".cache", "corral")

	runCmd := func() ([]byte, error) {
		c := exec.Command("sh", "-c", agyQuotaCommand())
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		return c.Output()
	}

	assertNoTempFiles := func(label string) {
		t.Helper()
		entries, _ := os.ReadDir(corralCache)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "agy-usage.") || strings.HasPrefix(e.Name(), "agy-credits.") || strings.HasPrefix(e.Name(), "agy-err.") {
				t.Fatalf("%s: leftover temp file %q in %s", label, e.Name(), corralCache)
			}
		}
	}

	// 1. /usage and /credits run in parallel, preserve usage-then-credits output
	//    order, and clean up temp files. Shown without a clock: each call marks
	//    that it started and waits for the other's mark before it answers, so
	//    run one after the other the first waits in vain, gives up (10s) and
	//    leaves "serial" behind. (A <550ms bound on two 300ms calls failed under
	//    load on the build server — 593ms, 12-10.)
	meet := t.TempDir()
	parallelScript := "#!/bin/sh\nif [ \"$1\" = \"usage\" ]; then n=usage; else n=$(printf '%s' \"$2\" | tr -d /); fi\n: > '" + meet + "'/started.$n\ni=0\nwhile [ ! -e '" + meet + "'/started.usage ] || [ ! -e '" + meet + "'/started.credits ]; do\n  i=$((i+1))\n  if [ $i -gt 200 ]; then : > '" + meet + "'/serial; exit 3; fi\n  sleep 0.05\ndone\nif [ \"$n\" = \"usage\" ]; then\n  printf '%s\\n' '" + usageJSON + "'\nelif [ \"$n\" = \"credits\" ]; then\n  printf '%s\\n' '" + creditsJSON + "'\nfi\n"
	if err := os.WriteFile(fakeAgy, []byte(parallelScript), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runCmd()
	if _, serr := os.Stat(filepath.Join(meet, "serial")); serr == nil {
		t.Fatalf("expected /usage and /credits to run in parallel: one waited 10s for the other to start")
	}
	if err != nil {
		t.Fatalf("parallel run failed: %v", err)
	}
	if q, ok := quotaOfAgyUsage(out, time.Now()); !ok || !q.Known || q.Plan != "Google AI Pro" {
		t.Fatalf("parallel output parse failed: ok=%v q=%+v out=%q", ok, q, out)
	}
	assertNoTempFiles("parallel success")
	// Remove marker before testing failure scenarios.
	_ = os.Remove(markerPath)

	// 2. Non-zero /usage exit removes marker and temp files so host is not locked out.
	failScript := "#!/bin/sh\nif [ \"$1\" = \"usage\" ] || [ \"$2\" = \"/usage\" ]; then\n  exit 2\nelse\n  sleep 0.5\nfi\n"
	if err := os.WriteFile(fakeAgy, []byte(failScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(); err == nil {
		t.Fatal("expected error when /usage exits 2")
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("marker must be deleted when /usage exits non-zero")
	}
	assertNoTempFiles("non-zero usage")

	// 3. Invalid /usage payload (missing "groups") removes marker and temp files.
	badJSONScript := "#!/bin/sh\nif [ \"$1\" = \"usage\" ] || [ \"$2\" = \"/usage\" ]; then\n  printf 'not json\\n'\nfi\n"
	if err := os.WriteFile(fakeAgy, []byte(badJSONScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(); err == nil {
		t.Fatal("expected error when /usage returns unparseable output")
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("marker must be deleted when /usage output has no groups")
	}
	assertNoTempFiles("invalid usage")

	// 4. Signal termination (SIGTERM, simulating timeout) interrupts wait immediately
	//    and removes marker + temp files via trap.
	slowScript := "#!/bin/sh\nexec sleep 10\n"
	if err := os.WriteFile(fakeAgy, []byte(slowScript), 0o755); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh", "-c", "exec "+agyQuotaCommand())
	c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(markerPath); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tSig := time.Now()
	_ = c.Process.Signal(syscall.SIGTERM)
	_ = c.Wait()
	if time.Since(tSig) >= 2*time.Second {
		t.Fatalf("SIGTERM cleanup took %v, expected immediate trap exit", time.Since(tSig))
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("marker must be deleted on SIGTERM")
	}
	assertNoTempFiles("signal termination")
}

func TestAgyQuotaCacheRateLimitAndSingleflight(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	c := &agyQuotaCache{nowFn: clock}
	var calls int
	gate := make(chan struct{})
	fetch := func(ctx context.Context) (quotaInfo, bool, time.Time, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			<-gate
		}
		return quotaInfo{
			Known:     true,
			UpdatedAt: clock().Unix(),
			Groups:    []quotaGroup{{Name: "Gemini Models", FiveHour: &quotaWindow{Used: float64(n * 10)}}},
		}, false, time.Time{}, nil
	}

	// 1. Two concurrent cold requests coalesce into a single fetch.
	errCh := make(chan error, 2)
	qCh := make(chan quotaInfo, 2)
	for i := 0; i < 2; i++ {
		go func() {
			q, _, _, err := c.getOrFetch(context.Background(), "1\x001", nil, fetch)
			errCh <- err
			qCh <- q
		}()
	}
	time.Sleep(25 * time.Millisecond)
	close(gate)
	for i := 0; i < 2; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("cold fetch err: %v", err)
		}
		q := <-qCh
		if !q.Known || len(q.Groups) != 1 || q.Groups[0].FiveHour.Used != 10 {
			t.Fatalf("unexpected cold quota: %+v", q)
		}
	}
	mu.Lock()
	if calls != 1 {
		t.Fatalf("expected singleflight 1 call, got %d", calls)
	}
	mu.Unlock()

	// 2. Within 15 minutes (even at 14m59s): returns cached immediately, zero new calls.
	advance(agyQuotaEvery - time.Second)
	q, throttled, _, err := c.getOrFetch(context.Background(), "1\x001", nil, fetch)
	if err != nil || throttled || !q.Known || q.Groups[0].FiveHour.Used != 10 {
		t.Fatalf("within 15m expected cached 10: q=%+v throttled=%v err=%v", q, throttled, err)
	}
	mu.Lock()
	if calls != 1 {
		t.Fatalf("within 15m must not fetch again, got %d calls", calls)
	}
	mu.Unlock()

	// 3. Past 15 minutes: fetches once and updates cache.
	advance(2 * time.Second)
	q, throttled, _, err = c.getOrFetch(context.Background(), "1\x001", nil, fetch)
	if err != nil || throttled || !q.Known || q.Groups[0].FiveHour.Used != 20 {
		t.Fatalf("after 15m expected refreshed 20: q=%+v throttled=%v err=%v", q, throttled, err)
	}
	mu.Lock()
	if calls != 2 {
		t.Fatalf("after 15m expected 2 total calls, got %d", calls)
	}
	mu.Unlock()
}

func TestQuotaScriptsRefuseSymlinksAndUseMktemp(t *testing.T) {
	shells := []struct {
		name string
		bin  string
		args []string
	}{
		{name: "sh", bin: "sh", args: []string{"-c"}},
	}
	if p, err := exec.LookPath("dash"); err == nil {
		shells = append(shells, struct {
			name string
			bin  string
			args []string
		}{name: "dash", bin: p, args: []string{"-c"}})
	}
	if p, err := exec.LookPath("busybox"); err == nil {
		shells = append(shells, struct {
			name string
			bin  string
			args []string
		}{name: "busybox-sh", bin: p, args: []string{"sh", "-c"}})
	}

	// Verify static script safety properties: no PID-predictable output files, uses mktemp and owner/symlink guards.
	agyCmd := agyQuotaCommand()
	if strings.Contains(agyCmd, "agy-usage.$$") || strings.Contains(agyCmd, "agy-credits.$$") {
		t.Fatalf("agyQuotaCommand still uses PID-predictable output files: %s", agyCmd)
	}
	if !strings.Contains(agyCmd, "mktemp") {
		t.Fatalf("agyQuotaCommand must create output files with mktemp: %s", agyCmd)
	}

	usageJSON := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.75,"reset_time":"2026-12-02T17:00:00Z"}]}]}}}`
	creditsJSON := `{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":25000,"plan_name":"Google AI Ultra"}}}`
	oldTime := time.Now().Add(-2 * time.Hour).Truncate(time.Second)

	for _, sh := range shells {
		t.Run(sh.name, func(t *testing.T) {
			runShell := func(cmdStr, home, emptyProc string) ([]byte, error) {
				args := append(append([]string(nil), sh.args...), cmdStr)
				c := exec.Command(sh.bin, args...)
				c.Env = []string{
					"HOME=" + home,
					"PATH=/usr/bin:/bin",
					"CLAUDE_CONFIG_DIR=",
					"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=",
					"CORRAL_TEST_PROC_ROOT=" + emptyProc,
				}
				return c.CombinedOutput()
			}

			// Syntax check under each shell.
			for name, script := range map[string]string{
				"quotaRefreshCommand":        quotaRefreshCommand(0),
				"agyQuotaCommand":            agyQuotaCommand(),
				"agyQuotaClearMarkerCommand": agyQuotaClearMarkerCommand(),
			} {
				checkArgs := append(append([]string(nil), sh.args[:len(sh.args)-1]...), "-n")
				chk := exec.Command(sh.bin, checkArgs...)
				chk.Stdin = strings.NewReader(script)
				if out, err := chk.CombinedOutput(); err != nil {
					t.Fatalf("%s syntax check failed under %s: %v\n%s", name, sh.name, err, out)
				}
			}

			setupHome := func(t *testing.T) (home, emptyProc, claudeLog, agyLog string) {
				t.Helper()
				home = t.TempDir()
				emptyProc = t.TempDir()
				bin := filepath.Join(home, ".local", "bin")
				if err := os.MkdirAll(bin, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o700); err != nil {
					t.Fatal(err)
				}
				claudeLog = filepath.Join(home, "claude.log")
				agyLog = filepath.Join(home, "agy.log")
				if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nprintf 'ran\\n' >> "+claudeLog+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				agyScript := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + agyLog + "\nif [ \"$1\" = \"usage\" ] || [ \"$2\" = \"/usage\" ]; then\n  printf '%s\\n' '" + usageJSON + "'\nelif [ \"$2\" = \"/credits\" ]; then\n  printf '%s\\n' '" + creditsJSON + "'\nfi\n"
				if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(agyScript), 0o755); err != nil {
					t.Fatal(err)
				}
				return home, emptyProc, claudeLog, agyLog
			}

			// 1. quotaRefreshCommand refuses symlink marker (existing target) without touching target or running claude.
			t.Run("claude_symlink_marker_existing", func(t *testing.T) {
				home, emptyProc, claudeLog, _ := setupHome(t)
				victim := filepath.Join(t.TempDir(), "victim")
				if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(victim, oldTime, oldTime); err != nil {
					t.Fatal(err)
				}
				cacheDir := filepath.Join(home, ".cache", "corral")
				if err := os.MkdirAll(cacheDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(victim, filepath.Join(cacheDir, "usage-asked")); err != nil {
					t.Fatal(err)
				}
				if _, err := runShell(quotaRefreshCommand(0), home, emptyProc); err == nil {
					t.Fatal("expected quotaRefreshCommand to fail on symlink marker")
				}
				fi, err := os.Stat(victim)
				if err != nil {
					t.Fatal(err)
				}
				if !fi.ModTime().Truncate(time.Second).Equal(oldTime) {
					t.Fatalf("victim mtime modified via symlink: got %v, want %v", fi.ModTime(), oldTime)
				}
				if b, _ := os.ReadFile(claudeLog); len(b) != 0 {
					t.Fatalf("claude ran despite symlink marker: %q", b)
				}
			})

			// 2. quotaRefreshCommand refuses dangling symlink marker without creating target.
			t.Run("claude_symlink_marker_dangling", func(t *testing.T) {
				home, emptyProc, claudeLog, _ := setupHome(t)
				victim := filepath.Join(t.TempDir(), "created-via-dangling")
				cacheDir := filepath.Join(home, ".cache", "corral")
				if err := os.MkdirAll(cacheDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(victim, filepath.Join(cacheDir, "usage-asked")); err != nil {
					t.Fatal(err)
				}
				if _, err := runShell(quotaRefreshCommand(0), home, emptyProc); err == nil {
					t.Fatal("expected quotaRefreshCommand to fail on dangling symlink marker")
				}
				if _, err := os.Lstat(victim); !os.IsNotExist(err) {
					t.Fatalf("dangling symlink target was created: %v", err)
				}
				if b, _ := os.ReadFile(claudeLog); len(b) != 0 {
					t.Fatalf("claude ran despite dangling symlink marker: %q", b)
				}
			})

			// 3. quotaRefreshCommand refuses symlinked .cache/corral and .cache directories.
			t.Run("claude_symlink_cache_dirs", func(t *testing.T) {
				for _, linkAt := range []string{".cache", filepath.Join(".cache", "corral")} {
					home, emptyProc, claudeLog, _ := setupHome(t)
					outside := t.TempDir()
					if linkAt == filepath.Join(".cache", "corral") {
						if err := os.MkdirAll(filepath.Join(home, ".cache"), 0o700); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.Symlink(outside, filepath.Join(home, linkAt)); err != nil {
						t.Fatal(err)
					}
					if _, err := runShell(quotaRefreshCommand(0), home, emptyProc); err == nil {
						t.Fatalf("expected quotaRefreshCommand to fail when %s is symlink", linkAt)
					}
					entries, _ := os.ReadDir(outside)
					if len(entries) != 0 {
						t.Fatalf("outside dir written via symlink %s: %v", linkAt, entries)
					}
					if b, _ := os.ReadFile(claudeLog); len(b) != 0 {
						t.Fatalf("claude ran despite symlink %s: %q", linkAt, b)
					}
				}
			})

			// 4. agyQuotaCommand refuses symlink marker (existing + dangling) and symlinked cache dirs.
			t.Run("agy_symlink_marker_and_dirs", func(t *testing.T) {
				// 4a. Existing target symlink marker.
				home, emptyProc, _, agyLog := setupHome(t)
				victim := filepath.Join(t.TempDir(), "victim")
				if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(victim, oldTime, oldTime); err != nil {
					t.Fatal(err)
				}
				cacheDir := filepath.Join(home, ".cache", "corral")
				if err := os.MkdirAll(cacheDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(victim, filepath.Join(cacheDir, "agy-usage-asked")); err != nil {
					t.Fatal(err)
				}
				if _, err := runShell(agyQuotaCommand(), home, emptyProc); err == nil {
					t.Fatal("expected agyQuotaCommand to fail on symlink marker")
				}
				fi, err := os.Stat(victim)
				if err != nil {
					t.Fatal(err)
				}
				if !fi.ModTime().Truncate(time.Second).Equal(oldTime) {
					t.Fatalf("agy victim mtime modified via symlink: got %v, want %v", fi.ModTime(), oldTime)
				}
				if b, _ := os.ReadFile(agyLog); len(b) != 0 {
					t.Fatalf("agy ran despite symlink marker: %q", b)
				}

				// 4b. Dangling symlink marker.
				home2, emptyProc2, _, agyLog2 := setupHome(t)
				victim2 := filepath.Join(t.TempDir(), "dangling-agy")
				cacheDir2 := filepath.Join(home2, ".cache", "corral")
				if err := os.MkdirAll(cacheDir2, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(victim2, filepath.Join(cacheDir2, "agy-usage-asked")); err != nil {
					t.Fatal(err)
				}
				if _, err := runShell(agyQuotaCommand(), home2, emptyProc2); err == nil {
					t.Fatal("expected agyQuotaCommand to fail on dangling symlink marker")
				}
				if _, err := os.Lstat(victim2); !os.IsNotExist(err) {
					t.Fatalf("agy dangling symlink target was created: %v", err)
				}
				if b, _ := os.ReadFile(agyLog2); len(b) != 0 {
					t.Fatalf("agy ran despite dangling symlink marker: %q", b)
				}

				// 4c. Symlinked .cache/corral directory.
				home3, emptyProc3, _, agyLog3 := setupHome(t)
				outside := t.TempDir()
				if err := os.MkdirAll(filepath.Join(home3, ".cache"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(home3, ".cache", "corral")); err != nil {
					t.Fatal(err)
				}
				if _, err := runShell(agyQuotaCommand(), home3, emptyProc3); err == nil {
					t.Fatal("expected agyQuotaCommand to fail on symlinked .cache/corral")
				}
				if entries, _ := os.ReadDir(outside); len(entries) != 0 {
					t.Fatalf("outside dir written via agy symlink: %v", entries)
				}
				if b, _ := os.ReadFile(agyLog3); len(b) != 0 {
					t.Fatalf("agy ran despite symlinked .cache/corral: %q", b)
				}
			})

			// 5. agyQuotaClearMarkerCommand refuses symlinks in marker or parent dirs, removes owned regular marker.
			t.Run("agy_clear_marker_symlink_guard", func(t *testing.T) {
				// 5a. Marker itself is a symlink -> must not remove it.
				home := t.TempDir()
				victim := filepath.Join(t.TempDir(), "victim")
				if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
				cacheDir := filepath.Join(home, ".cache", "corral")
				if err := os.MkdirAll(cacheDir, 0o700); err != nil {
					t.Fatal(err)
				}
				marker := filepath.Join(cacheDir, "agy-usage-asked")
				if err := os.Symlink(victim, marker); err != nil {
					t.Fatal(err)
				}
				_, _ = runShell(agyQuotaClearMarkerCommand(), home, t.TempDir())
				if _, err := os.Lstat(marker); err != nil {
					t.Fatalf("clear marker must not delete symlink marker: %v", err)
				}

				// 5b. .cache/corral is a symlink -> must not delete file inside target dir.
				home2 := t.TempDir()
				outside := t.TempDir()
				outsideFile := filepath.Join(outside, "agy-usage-asked")
				if err := os.WriteFile(outsideFile, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(home2, ".cache"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(home2, ".cache", "corral")); err != nil {
					t.Fatal(err)
				}
				_, _ = runShell(agyQuotaClearMarkerCommand(), home2, t.TempDir())
				if _, err := os.Stat(outsideFile); err != nil {
					t.Fatalf("clear marker followed symlinked .cache/corral and deleted outside file: %v", err)
				}

				// 5c. Owned regular marker in owned non-symlink dirs -> deleted cleanly.
				home3 := t.TempDir()
				cacheDir3 := filepath.Join(home3, ".cache", "corral")
				if err := os.MkdirAll(cacheDir3, 0o700); err != nil {
					t.Fatal(err)
				}
				marker3 := filepath.Join(cacheDir3, "agy-usage-asked")
				if err := os.WriteFile(marker3, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if out, err := runShell(agyQuotaClearMarkerCommand(), home3, t.TempDir()); err != nil {
					t.Fatalf("clear owned regular marker failed: %v\n%s", err, out)
				}
				if _, err := os.Lstat(marker3); !os.IsNotExist(err) {
					t.Fatalf("owned regular marker was not deleted: %v", err)
				}
			})

			// 6. Normal end-to-end execution works under this shell (dash & busybox sh) and leaves no temp files.
			t.Run("normal_runs_ok", func(t *testing.T) {
				home, emptyProc, claudeLog, agyLog := setupHome(t)
				if out, err := runShell(quotaRefreshCommand(0), home, emptyProc); err != nil {
					t.Fatalf("quotaRefreshCommand failed under %s: %v\n%s", sh.name, err, out)
				}
				if b, _ := os.ReadFile(claudeLog); strings.Count(string(b), "\n") != 1 {
					t.Fatalf("expected 1 claude run under %s, got %q", sh.name, b)
				}
				out, err := runShell(agyQuotaCommand(), home, emptyProc)
				if err != nil {
					t.Fatalf("agyQuotaCommand failed under %s: %v\n%s", sh.name, err, out)
				}
				if q, ok := quotaOfAgyUsage(out, time.Now()); !ok || !q.Known || q.Plan != "Google AI Ultra" {
					t.Fatalf("agy parse under %s failed: ok=%v q=%+v out=%q", sh.name, ok, q, out)
				}
				if b, _ := os.ReadFile(agyLog); strings.Count(string(b), "\n") != 2 {
					t.Fatalf("expected 2 agy runs under %s, got %q", sh.name, b)
				}
				entries, _ := os.ReadDir(filepath.Join(home, ".cache", "corral"))
				for _, e := range entries {
					if strings.HasPrefix(e.Name(), "agy-usage.") || strings.HasPrefix(e.Name(), "agy-credits.") || strings.HasPrefix(e.Name(), "agy-err.") {
						t.Fatalf("leftover mktemp file under %s: %s", sh.name, e.Name())
					}
				}
			})
			// 7. Non-owned directory is rejected by ownership checks (-O).
			t.Run("rejects_non_owned_dir", func(t *testing.T) {
				nonOwned := "/etc"
				fi, err := os.Stat(nonOwned)
				if err != nil {
					t.Skip("/etc unavailable")
				}
				st, ok := fi.Sys().(*syscall.Stat_t)
				if !ok || int(st.Uid) == os.Getuid() {
					t.Skip("no non-owned /etc directory available in this environment")
				}
				args := append(append([]string(nil), sh.args...), quotaSafeCacheSh+`_qdir_ok "$1"`)
				args = append(args, "corral", nonOwned)
				if err := exec.Command(sh.bin, args...).Run(); err == nil {
					t.Fatalf("_qdir_ok accepted non-owned dir %s under %s", nonOwned, sh.name)
				}
				// Passing a non-owned HOME must fail quotaRefreshCommand without running claude.
				if _, err := runShell(quotaRefreshCommand(0), nonOwned, t.TempDir()); err == nil {
					t.Fatalf("quotaRefreshCommand accepted non-owned HOME under %s", sh.name)
				}
			})
		})
	}
}

func TestAgyQuotaCommandUsageFallbackAutoUpdateAndProcessTreeCleanup(t *testing.T) {
	cmdStr := agyQuotaCommand()
	for _, want := range []string{
		"AGY_CLI_DISABLE_AUTO_UPDATE=true",
		"agy usage --output-format json",
		"agy -p /usage --output-format json",
		"kill_tree",
	} {
		if !strings.Contains(cmdStr, want) {
			t.Fatalf("agyQuotaCommand missing %q:\n%s", want, cmdStr)
		}
	}

	usageJSON := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.6,"reset_time":"2026-12-22T17:00:00Z"}]}]}}}`
	creditsJSON := `{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":1200,"plan_name":"Google AI Ultra"}}}`
	now := time.Now()

	newHome := func(t *testing.T) (home, fakeAgy, markerPath, corralCache, logFile string) {
		t.Helper()
		home = t.TempDir()
		bin := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o700); err != nil {
			t.Fatal(err)
		}
		fakeAgy = filepath.Join(bin, "agy")
		corralCache = filepath.Join(home, ".cache", "corral")
		markerPath = filepath.Join(corralCache, "agy-usage-asked")
		logFile = filepath.Join(home, "agy.log")
		return home, fakeAgy, markerPath, corralCache, logFile
	}

	assertNoTempFiles := func(t *testing.T, corralCache string) {
		t.Helper()
		entries, _ := os.ReadDir(corralCache)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "agy-usage.") || strings.HasPrefix(e.Name(), "agy-credits.") || strings.HasPrefix(e.Name(), "agy-err.") {
				t.Fatalf("leftover temp file %q in %s", e.Name(), corralCache)
			}
		}
	}

	// 1. Modern agy (>= 1.5.22): `agy usage --output-format json` succeeds directly
	//    without calling `-p /usage`, with AGY_CLI_DISABLE_AUTO_UPDATE=true set.
	t.Run("modern_usage_direct_success", func(t *testing.T) {
		home, fakeAgy, markerPath, corralCache, logFile := newHome(t)
		script := "#!/bin/sh\nprintf 'auto=%s args=%s\\n' \"$AGY_CLI_DISABLE_AUTO_UPDATE\" \"$*\" >> " + logFile + "\n" +
			"if [ \"$1\" = \"usage\" ]; then\n  printf '%s\\n' '" + usageJSON + "'\n" +
			"elif [ \"$2\" = \"/credits\" ]; then\n  printf '%s\\n' '" + creditsJSON + "'\n" +
			"else\n  exit 99\nfi\n"
		if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("sh", "-c", cmdStr)
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		out, err := c.Output()
		if err != nil {
			t.Fatalf("modern usage run failed: %v", err)
		}
		q, ok := quotaOfAgyUsage(out, now)
		if !ok || !q.Known || q.Plan != "Google AI Ultra" || len(q.Groups) != 1 {
			t.Fatalf("unexpected parsed quota: ok=%v q=%+v out=%q", ok, q, out)
		}
		logBytes, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
		if len(lines) != 2 {
			t.Fatalf("expected 2 agy calls (usage + credits), got %d: %q", len(lines), string(logBytes))
		}
		var sawUsage, sawCredits bool
		for _, line := range lines {
			if !strings.HasPrefix(line, "auto=true ") {
				t.Fatalf("missing AGY_CLI_DISABLE_AUTO_UPDATE=true in call %q", line)
			}
			if line == "auto=true args=usage --output-format json" {
				sawUsage = true
			}
			if line == "auto=true args=-p /credits --output-format json" {
				sawCredits = true
			}
		}
		if !sawUsage || !sawCredits {
			t.Fatalf("unexpected agy calls: %q", string(logBytes))
		}
		if _, err := os.Stat(markerPath); err != nil {
			t.Fatalf("expected marker after success: %v", err)
		}
		assertNoTempFiles(t, corralCache)
	})

	// 2. Legacy agy: `agy usage` writes an unknown-subcommand error to stderr
	//    (and partial stdout) and exits 2 -> seamlessly truncates temp file and
	//    falls back to `agy -p /usage` with clean output.
	t.Run("legacy_fallback_on_nonzero_clean_output", func(t *testing.T) {
		home, fakeAgy, markerPath, corralCache, logFile := newHome(t)
		script := "#!/bin/sh\nprintf 'auto=%s args=%s\\n' \"$AGY_CLI_DISABLE_AUTO_UPDATE\" \"$*\" >> " + logFile + "\n" +
			"if [ \"$1\" = \"usage\" ]; then\n  printf '{\"partial\":'\n  printf 'Error: unexpected argument \"usage\".\\n' >&2\n  exit 2\n" +
			"elif [ \"$2\" = \"/usage\" ]; then\n  printf '%s\\n' '" + usageJSON + "'\n" +
			"elif [ \"$2\" = \"/credits\" ]; then\n  printf '%s\\n' '" + creditsJSON + "'\n" +
			"fi\n"
		if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("sh", "-c", cmdStr)
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		out, err := c.Output()
		if err != nil {
			t.Fatalf("legacy fallback run failed: %v", err)
		}
		if bytes.Contains(out, []byte("unexpected argument")) || bytes.Contains(out, []byte("partial")) || bytes.IndexByte(out, 0) >= 0 {
			t.Fatalf("dirty prefix leaked into fallback output: %q", out)
		}
		if !bytes.HasPrefix(out, []byte(usageJSON)) {
			t.Fatalf("fallback output does not start cleanly with usage JSON: %q", out)
		}
		q, ok := quotaOfAgyUsage(out, now)
		if !ok || !q.Known || q.Plan != "Google AI Ultra" {
			t.Fatalf("fallback parse failed: ok=%v q=%+v out=%q", ok, q, out)
		}
		logBytes, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(logBytes), "auto=true args=usage --output-format json") ||
			!strings.Contains(string(logBytes), "auto=true args=-p /usage --output-format json") ||
			!strings.Contains(string(logBytes), "auto=true args=-p /credits --output-format json") {
			t.Fatalf("expected usage -> -p /usage fallback + credits calls, got %q", string(logBytes))
		}
		if _, err := os.Stat(markerPath); err != nil {
			t.Fatalf("expected marker after fallback success: %v", err)
		}
		assertNoTempFiles(t, corralCache)
	})

	// 2a. Auth or runtime failure on modern `agy usage` must NOT fall back to
	//     `agy -p /usage` (preserving silent-auth boundaries) and must remove
	//     the marker and temp files.
	t.Run("no_fallback_on_auth_or_runtime_error", func(t *testing.T) {
		home, fakeAgy, markerPath, corralCache, logFile := newHome(t)
		script := "#!/bin/sh\nprintf 'auto=%s args=%s\\n' \"$AGY_CLI_DISABLE_AUTO_UPDATE\" \"$*\" >> " + logFile + "\n" +
			"if [ \"$1\" = \"usage\" ]; then\n  printf 'Error: authentication expired\\n' >&2\n  exit 1\n" +
			"elif [ \"$2\" = \"/usage\" ]; then\n  printf '%s\\n' '" + usageJSON + "'\n" +
			"elif [ \"$2\" = \"/credits\" ]; then\n  printf '%s\\n' '" + creditsJSON + "'\n" +
			"fi\n"
		if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("sh", "-c", cmdStr)
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		_, err := c.Output()
		if err == nil {
			t.Fatal("expected failure when `agy usage` fails with auth error")
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 1 {
			t.Fatalf("expected exit code 1, got %v", err)
		}
		if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
			t.Fatalf("marker must be deleted when `agy usage` fails with auth error")
		}
		logBytes, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(logBytes), "-p /usage") {
			t.Fatalf("auth/runtime error must NOT fall back to `agy -p /usage`, got log:\n%s", string(logBytes))
		}
		assertNoTempFiles(t, corralCache)
	})

	// 2b. `agy usage` exits 0 without `"groups"` -> also falls back cleanly.
	t.Run("fallback_when_usage_lacks_groups", func(t *testing.T) {
		home, fakeAgy, _, corralCache, _ := newHome(t)
		script := "#!/bin/sh\n" +
			"if [ \"$1\" = \"usage\" ]; then\n  printf '{\"status\":\"ERROR\",\"message\":\"unsupported\"}\\n'\n  exit 0\n" +
			"elif [ \"$2\" = \"/usage\" ]; then\n  printf '%s\\n' '" + usageJSON + "'\n" +
			"elif [ \"$2\" = \"/credits\" ]; then\n  printf '%s\\n' '" + creditsJSON + "'\n" +
			"fi\n"
		if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("sh", "-c", cmdStr)
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		out, err := c.Output()
		if err != nil {
			t.Fatalf("missing-groups fallback failed: %v", err)
		}
		if bytes.Contains(out, []byte("unsupported")) || !bytes.HasPrefix(out, []byte(usageJSON)) {
			t.Fatalf("dirty prefix leaked on missing-groups fallback: %q", out)
		}
		if q, ok := quotaOfAgyUsage(out, now); !ok || !q.Known || q.Plan != "Google AI Ultra" {
			t.Fatalf("missing-groups fallback parse failed: ok=%v q=%+v", ok, q)
		}
		assertNoTempFiles(t, corralCache)
	})

	// 3. Both `agy usage` and fallback `agy -p /usage` fail -> deletes marker and temp files.
	t.Run("both_fail_removes_marker", func(t *testing.T) {
		home, fakeAgy, markerPath, corralCache, _ := newHome(t)
		script := "#!/bin/sh\n" +
			"if [ \"$1\" = \"usage\" ]; then\n  printf 'Error: unexpected argument \"usage\".\\n' >&2\n  exit 2\n" +
			"elif [ \"$2\" = \"/usage\" ]; then\n  printf 'auth failed\\n'\n  exit 3\n" +
			"else\n  sleep 0.5\nfi\n"
		if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("sh", "-c", cmdStr)
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		_, err := c.Output()
		if err == nil {
			t.Fatal("expected failure when both usage and -p /usage fail")
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 3 {
			t.Fatalf("expected fallback exit code 3, got %v", err)
		}
		if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
			t.Fatalf("marker must be deleted when both usage commands fail")
		}
		assertNoTempFiles(t, corralCache)
	})

	// 4. Descendant and orphaned processes spawned by agy (simulating stdio MCP
	//    servers, including those reparented to PID 1 after agy exits) are
	//    cleaned up via POSIX process groups + kill_tree under both sh and dash.
	cleanupShells := []struct {
		name string
		bin  string
	}{
		{name: "sh", bin: "sh"},
	}
	if p, err := exec.LookPath("dash"); err == nil {
		cleanupShells = append(cleanupShells, struct {
			name string
			bin  string
		}{name: "dash", bin: p})
	}

	readPID := func(dir, name string) (int, bool) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return 0, false
		}
		p, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || p <= 0 {
			return 0, false
		}
		return p, true
	}
	isDead := func(pid int) bool {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		// In container/sandbox PID namespaces PID 1 may not reap reparented
		// children immediately, leaving terminated processes as zombies (Z/X).
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return false
		}
		if idx := bytes.LastIndexByte(b, ')'); idx >= 0 {
			rest := bytes.TrimSpace(b[idx+1:])
			if len(rest) > 0 && (rest[0] == 'Z' || rest[0] == 'X') {
				return true
			}
		}
		return false
	}
	waitDead := func(t *testing.T, pid int, label string) {
		t.Helper()
		end := time.Now().Add(1500 * time.Millisecond)
		for time.Now().Before(end) {
			if isDead(pid) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s grandchild PID %d survived cleanup", label, pid)
	}
	isReparentedToInit := func(pid int) (bool, bool) {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return false, false
		}
		idx := bytes.LastIndexByte(b, ')')
		if idx < 0 {
			return false, false
		}
		fields := strings.Fields(string(b[idx+1:]))
		if len(fields) < 2 {
			return false, false
		}
		return fields[1] == "1", true
	}

	for _, sh := range cleanupShells {
		sh := sh
		t.Run("cleanup_kills_descendant_process_tree_"+sh.name, func(t *testing.T) {
			home, fakeAgy, markerPath, corralCache, _ := newHome(t)
			pidDir := t.TempDir()
			fallbackFlag := filepath.Join(pidDir, "fallback-ran")
			script := "#!/bin/sh\n" +
				"if [ \"$2\" = \"/usage\" ]; then\n  : > '" + fallbackFlag + "'\n  exit 0\nfi\n" +
				"if [ \"$1\" = \"usage\" ]; then tag=usage; else tag=credits; fi\n" +
				"sleep 30 </dev/null >/dev/null 2>&1 &\n" +
				"gc=$!\n" +
				"printf '%s\\n' \"$gc\" > '" + pidDir + "'/$tag.pid.tmp\n" +
				"mv '" + pidDir + "'/$tag.pid.tmp '" + pidDir + "'/$tag.pid\n" +
				"exec sleep 30\n"
			if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			c := exec.Command(sh.bin, "-c", "exec "+cmdStr)
			c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}

			var usageGC, creditsGC int
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				uPID, uOK := readPID(pidDir, "usage.pid")
				cPID, cOK := readPID(pidDir, "credits.pid")
				if uOK && cOK {
					usageGC, creditsGC = uPID, cPID
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if usageGC == 0 || creditsGC == 0 {
				_ = c.Process.Kill()
				_ = c.Wait()
				t.Fatalf("grandchild PIDs did not appear in time (usage=%d credits=%d)", usageGC, creditsGC)
			}
			t.Cleanup(func() {
				_ = syscall.Kill(usageGC, syscall.SIGKILL)
				_ = syscall.Kill(creditsGC, syscall.SIGKILL)
			})

			if err := syscall.Kill(usageGC, 0); err != nil {
				t.Fatalf("usage grandchild %d not alive before SIGTERM: %v", usageGC, err)
			}
			if err := syscall.Kill(creditsGC, 0); err != nil {
				t.Fatalf("credits grandchild %d not alive before SIGTERM: %v", creditsGC, err)
			}

			_ = c.Process.Signal(syscall.SIGTERM)
			_ = c.Wait()

			waitDead(t, usageGC, "usage")
			waitDead(t, creditsGC, "credits")

			if _, err := os.Stat(fallbackFlag); err == nil {
				t.Fatalf("p1 raced into fallback `agy -p /usage` after SIGTERM")
			}
			if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
				t.Fatalf("marker must be deleted after SIGTERM")
			}
			assertNoTempFiles(t, corralCache)
		})

		// 4a. Normal exit orphan cleanup: agy usage (and credits) spawn a background
		//     sleep 30 child, print valid JSON, and exit 0 -> orphaned children
		//     reparented to PID 1 are terminated on normal script exit.
		t.Run("cleanup_kills_orphans_on_normal_exit_"+sh.name, func(t *testing.T) {
			home, fakeAgy, markerPath, corralCache, _ := newHome(t)
			pidDir := t.TempDir()
			script := "#!/bin/sh\n" +
				"if [ \"$1\" = \"usage\" ]; then\n" +
				"  sleep 30 </dev/null >/dev/null 2>&1 &\n" +
				"  gc=$!\n" +
				"  printf '%s\\n' \"$gc\" > '" + pidDir + "'/usage.pid.tmp\n" +
				"  mv '" + pidDir + "'/usage.pid.tmp '" + pidDir + "'/usage.pid\n" +
				"  printf '%s\\n' '" + usageJSON + "'\n" +
				"  exit 0\n" +
				"elif [ \"$2\" = \"/credits\" ]; then\n" +
				"  sleep 30 </dev/null >/dev/null 2>&1 &\n" +
				"  gc=$!\n" +
				"  printf '%s\\n' \"$gc\" > '" + pidDir + "'/credits.pid.tmp\n" +
				"  mv '" + pidDir + "'/credits.pid.tmp '" + pidDir + "'/credits.pid\n" +
				"  printf '%s\\n' '" + creditsJSON + "'\n" +
				"  exit 0\n" +
				"fi\n"
			if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			c := exec.Command(sh.bin, "-c", cmdStr)
			c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
			out, err := c.Output()
			if err != nil {
				t.Fatalf("normal exit orphan run failed: %v", err)
			}

			usageGC, uOK := readPID(pidDir, "usage.pid")
			creditsGC, cOK := readPID(pidDir, "credits.pid")
			if !uOK || !cOK {
				t.Fatalf("expected both orphan PIDs to be recorded (usageOK=%v creditsOK=%v)", uOK, cOK)
			}
			t.Cleanup(func() {
				_ = syscall.Kill(usageGC, syscall.SIGKILL)
				_ = syscall.Kill(creditsGC, syscall.SIGKILL)
			})

			waitDead(t, usageGC, "usage orphan")
			waitDead(t, creditsGC, "credits orphan")

			q, ok := quotaOfAgyUsage(out, now)
			if !ok || !q.Known || q.Plan != "Google AI Ultra" {
				t.Fatalf("unexpected quota on normal exit orphan test: ok=%v q=%+v out=%q", ok, q, out)
			}
			if _, err := os.Stat(markerPath); err != nil {
				t.Fatalf("expected marker after successful run: %v", err)
			}
			assertNoTempFiles(t, corralCache)
		})

		// 4b. Failure exit orphan cleanup: agy usage spawns a background sleep 30
		//     child, writes an auth error to stderr, and exits 1 -> orphan is
		//     terminated and host marker is removed.
		t.Run("cleanup_kills_orphans_on_failure_exit_"+sh.name, func(t *testing.T) {
			home, fakeAgy, markerPath, corralCache, _ := newHome(t)
			pidDir := t.TempDir()
			fallbackFlag := filepath.Join(pidDir, "fallback-ran")
			script := "#!/bin/sh\n" +
				"if [ \"$1\" = \"usage\" ]; then\n" +
				"  sleep 30 </dev/null >/dev/null 2>&1 &\n" +
				"  gc=$!\n" +
				"  printf '%s\\n' \"$gc\" > '" + pidDir + "'/usage.pid.tmp\n" +
				"  mv '" + pidDir + "'/usage.pid.tmp '" + pidDir + "'/usage.pid\n" +
				"  printf 'Error: authentication expired\\n' >&2\n" +
				"  exit 1\n" +
				"elif [ \"$2\" = \"/usage\" ]; then\n" +
				"  : > '" + fallbackFlag + "'\n" +
				"  exit 0\n" +
				"else\n" +
				"  exec sleep 30\n" +
				"fi\n"
			if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			c := exec.Command(sh.bin, "-c", cmdStr)
			c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
			_, err := c.Output()
			if err == nil {
				t.Fatal("expected failure exit when agy usage exits 1")
			}
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 1 {
				t.Fatalf("expected exit code 1, got %v", err)
			}

			usageGC, uOK := readPID(pidDir, "usage.pid")
			if !uOK {
				t.Fatal("expected usage orphan PID to be recorded")
			}
			t.Cleanup(func() {
				_ = syscall.Kill(usageGC, syscall.SIGKILL)
			})

			waitDead(t, usageGC, "usage failure orphan")

			if _, err := os.Stat(fallbackFlag); err == nil {
				t.Fatalf("auth failure must not trigger fallback `agy -p /usage`")
			}
			if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
				t.Fatalf("marker must be deleted after usage failure")
			}
			assertNoTempFiles(t, corralCache)
		})

		// 4c. Mixed completion SIGTERM cleanup: agy usage spawns a background
		//     sleep 30 child and exits 0 quickly (so wait "$p1" completes and the
		//     orphan is reparented to PID 1) while credits blocks on sleep 30 ->
		//     SIGTERM kills both the reparented usage orphan and the live credits tree.
		t.Run("cleanup_kills_mixed_completion_on_sigterm_"+sh.name, func(t *testing.T) {
			home, fakeAgy, markerPath, corralCache, _ := newHome(t)
			pidDir := t.TempDir()
			script := "#!/bin/sh\n" +
				"if [ \"$1\" = \"usage\" ]; then\n" +
				"  sleep 30 </dev/null >/dev/null 2>&1 &\n" +
				"  gc=$!\n" +
				"  printf '%s\\n' \"$gc\" > '" + pidDir + "'/usage.pid.tmp\n" +
				"  mv '" + pidDir + "'/usage.pid.tmp '" + pidDir + "'/usage.pid\n" +
				"  printf '%s\\n' '" + usageJSON + "'\n" +
				"  : > '" + pidDir + "'/usage.done\n" +
				"  exit 0\n" +
				"elif [ \"$2\" = \"/credits\" ]; then\n" +
				"  sleep 30 </dev/null >/dev/null 2>&1 &\n" +
				"  gc=$!\n" +
				"  printf '%s\\n' \"$gc\" > '" + pidDir + "'/credits.pid.tmp\n" +
				"  mv '" + pidDir + "'/credits.pid.tmp '" + pidDir + "'/credits.pid\n" +
				"  exec sleep 30\n" +
				"fi\n"
			if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			c := exec.Command(sh.bin, "-c", "exec "+cmdStr)
			c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}

			var usageGC, creditsGC int
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				uPID, uOK := readPID(pidDir, "usage.pid")
				cPID, cOK := readPID(pidDir, "credits.pid")
				_, uDoneErr := os.Stat(filepath.Join(pidDir, "usage.done"))
				if uOK && cOK && uDoneErr == nil {
					reparented, hasProc := isReparentedToInit(uPID)
					if !hasProc || reparented {
						usageGC, creditsGC = uPID, cPID
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
			}
			if usageGC == 0 || creditsGC == 0 {
				_ = c.Process.Kill()
				_ = c.Wait()
				t.Fatalf("mixed completion setup did not settle in time (usage=%d credits=%d)", usageGC, creditsGC)
			}
			t.Cleanup(func() {
				_ = syscall.Kill(usageGC, syscall.SIGKILL)
				_ = syscall.Kill(creditsGC, syscall.SIGKILL)
			})
			// Give outer shell a moment to finish wait "$p1" and enter wait "$p2".
			time.Sleep(80 * time.Millisecond)

			if err := syscall.Kill(usageGC, 0); err != nil {
				t.Fatalf("usage orphan %d not alive before SIGTERM: %v", usageGC, err)
			}
			if err := syscall.Kill(creditsGC, 0); err != nil {
				t.Fatalf("credits grandchild %d not alive before SIGTERM: %v", creditsGC, err)
			}

			_ = c.Process.Signal(syscall.SIGTERM)
			_ = c.Wait()

			waitDead(t, usageGC, "reparented usage orphan")
			waitDead(t, creditsGC, "live credits grandchild")

			if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
				t.Fatalf("marker must be deleted after mixed-completion SIGTERM")
			}
			assertNoTempFiles(t, corralCache)
		})
	}
}
