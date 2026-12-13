package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestRedactRefusalTextAndJSON(t *testing.T) {
	// Synthetic test tokens constructed via concatenation so no literal key shape
	// appears verbatim as a single token in source.
	skTok := "sk-" + "proj-AbCdEfGh1234567890"
	ghpTok := "ghp_" + "1234567890abcdefABCDEF1234567890"
	ghPat := "github_pat_" + "11AAAAAA00000000000000_abcdefghijklmnopqrstuvwxyz"
	slackTok := "xoxb-" + "123456789012-123456789012-AbCdEfGhIjKlMnOp"
	awsKey := "AKIA" + "IOSFODNN7EXAMPLE"
	bearerTok := "eyJhbGciOiJIUzI1NiJ9." + "eyJzdWIiOiJ1c2VyMSJ9." + "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	pemBlock := "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAtestkeydata\n-----END RSA PRIVATE KEY-----"
	pemOpen := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAtruncated"

	raw := strings.Join([]string{
		"export OPENAI_API_KEY=" + skTok,
		"FOO_TOKEN=synthetic-opaque-foo-val",
		"db_password=synthetic-db-pass",
		"DB_PASSWD: synthetic-passwd-val",
		"APP_PWD=synthetic-pwd-99",
		"my_apikey=synthetic-apikey-77",
		"x-api-key: synthetic-xapi-88",
		"custom_auth_key=synthetic-auth-66",
		"aws_credential: synthetic-cred-55",
		`ssh_private_key="synthetic-priv-44"`,
		`{"password":"sample-pass123","Authorization":"Token opaque-token-val"}`,
		`{"Authorization":["Token arr-tok-1","Basic dXNlcjpwYXNz"],"credentials":{"user":"u","pass":"nested-secret-99"}}`,
		`{"password":123456789}`,
		"curl -H 'Authorization: Token header-opaque-tok' https://api.example.com/v1?api_key=querySecret123&page=2",
		"curl -H 'Authorization: Basic dXNlcjpzZWNyZXQ=' https://api.example.com/v2",
		"Authorization: CustomScheme custom-scheme-secret-val",
		"git clone https://alice:superSecretPass99@git.example.com/repo.git",
		"GH=" + ghpTok + " PAT=" + ghPat + " SLACK=" + slackTok + " AWS=" + awsKey,
		"corral-perm --launch tokLaunchSecret123",
		pemBlock,
		"postgres://dbuser:dbPass42@db.internal:5432/app",
		"keep normal command: echo hello-world /work/proj/main.go",
	}, "\n")

	out := redactRefusalText(raw)
	for _, secret := range []string{
		skTok, ghpTok, ghPat, slackTok, awsKey, bearerTok,
		"synthetic-opaque-foo-val", "synthetic-db-pass", "synthetic-passwd-val",
		"synthetic-pwd-99", "synthetic-apikey-77", "synthetic-xapi-88",
		"synthetic-auth-66", "synthetic-cred-55", "synthetic-priv-44",
		"sample-pass123", "opaque-token-val", "arr-tok-1", "dXNlcjpwYXNz",
		"nested-secret-99", "123456789", "header-opaque-tok", "dXNlcjpzZWNyZXQ=",
		"custom-scheme-secret-val", "superSecretPass99", "querySecret123",
		"tokLaunchSecret123", "MIIEowIBAAKCAQEAtestkeydata", "dbPass42",
	} {
		if strings.Contains(out, secret) {
			t.Errorf("redacted output leaked secret %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "echo hello-world /work/proj/main.go") {
		t.Errorf("redaction damaged normal command text:\n%s", out)
	}
	if !strings.Contains(out, "page=2") {
		t.Errorf("redaction dropped non-secret query parameter:\n%s", out)
	}
	if !strings.Contains(out, "[REDACTED PRIVATE KEY]") {
		t.Errorf("expected PEM marker in output:\n%s", out)
	}

	// Truncated PEM block without END marker must also be redacted.
	outOpen := redactRefusalText("header\n" + pemOpen)
	if strings.Contains(outOpen, "b3BlbnNzaC") || !strings.Contains(outOpen, "[REDACTED PRIVATE KEY]") {
		t.Fatalf("truncated PEM not redacted: %q", outOpen)
	}

	// Headless PEM private key (BEGIN scrolled off screen): >=3 consecutive
	// base64 lines of >=40 chars each must be redacted as private key body.
	b64Line1 := "MIIEowIBAAKCAQEA0Z3VS5JJcds3xfn/ygWyF8PbnGy0AHB7Mhg"
	b64Line2 := "kW7j2xP9nQp4L1vT8rYc6uDf3gHj5kLm7nPq9rSt1vWx3yZa5bCd"
	b64Line3 := "eFg7hIj9kLm1nOp3qRs5tUv7wXy9zAb1cDe3fGh5iJk7lMn9oPq1"
	b64Tail := "rSt3uVw5xYz=="
	headless := strings.Join([]string{
		"scrolled output above",
		b64Line1,
		b64Line2,
		b64Line3,
		b64Tail,
		"-----END RSA PRIVATE KEY-----",
		"echo after-key",
	}, "\n")
	outHeadless := redactRefusalText(headless)
	for _, s := range []string{b64Line1, b64Line2, b64Line3, b64Tail} {
		if strings.Contains(outHeadless, s) {
			t.Fatalf("headless PEM body leaked %q:\n%s", s, outHeadless)
		}
	}
	if !strings.Contains(outHeadless, redactedPrivateKey) || !strings.Contains(outHeadless, "echo after-key") {
		t.Fatalf("headless PEM output malformed:\n%s", outHeadless)
	}

	// Only 2 base64 lines should NOT trigger headless PEM redaction.
	twoLines := "prefix\n" + b64Line1 + "\n" + b64Line2 + "\nsuffix"
	if out2 := redactRefusalText(twoLines); strings.Contains(out2, redactedPrivateKey) {
		t.Fatalf("2 base64 lines should not be redacted as PEM: %q", out2)
	}

	// Soft-wrapped API key and URL credentials at known cols=40: join, redact, split back.
	wrappedKeyLine := "export OPENAI_API_KEY=" + skTok
	wrappedKey := strings.Join(splitLineAtCols(wrappedKeyLine, 40), "\n") + "\necho ok"
	outWrappedKey := redactRefusalTextWithCols(wrappedKey, 40)
	if strings.Contains(outWrappedKey, "AbCdEfGh") || strings.Contains(outWrappedKey, "1234567890") {
		t.Fatalf("wrapped API key leaked fragment:\n%s", outWrappedKey)
	}
	if !strings.Contains(outWrappedKey, "echo ok") {
		t.Fatalf("wrapped API key damaged following line:\n%s", outWrappedKey)
	}

	wrappedURLLine := "git clone https://alice:veryLongSecretPass9988@git.example.com/org/repo.git"
	wrappedURL := strings.Join(splitLineAtCols(wrappedURLLine, 40), "\n")
	outWrappedURL := redactRefusalTextWithCols(wrappedURL, 40)
	if strings.Contains(outWrappedURL, "veryLongSecret") || strings.Contains(outWrappedURL, "Pass9988") {
		t.Fatalf("wrapped URL password leaked fragment:\n%s", outWrappedURL)
	}
	if !strings.Contains(outWrappedURL, "[REDACTED]@") {
		t.Fatalf("expected redacted URL marker:\n%s", outWrappedURL)
	}

	// Continuation fragments when cols=0 (cannot rejoin by terminal width):
	// both unquoted token tail, quoted multi-line token, and wrapped URL.
	unwrappedFallback := strings.Join([]string{
		"  export KEY=" + skTok[:16],
		"  " + skTok[16:],
		"  Do you want to proceed?",
		`  TOKEN="firstHalfSecret`,
		`  secondHalfSecret" --flag`,
		"  git clone https://bob:splitPassPart1",
		"  Part2@git.example.com/repo.git",
	}, "\n")
	outCont := redactRefusalTextWithCols(unwrappedFallback, 0)
	for _, secret := range []string{skTok[:16], skTok[16:], "firstHalfSecret", "secondHalfSecret", "splitPassPart1", "Part2@"} {
		if strings.Contains(outCont, secret) {
			t.Errorf("continuation redaction leaked %q:\n%s", secret, outCont)
		}
	}
	if !strings.Contains(outCont, "Do you want to proceed?") {
		t.Errorf("continuation redaction damaged prompt line:\n%s", outCont)
	}

	// JSON redaction must mask sensitive keys regardless of value type (string,
	// number, array, object) while preserving valid JSON and non-secret fields.
	rawJSON := json.RawMessage(fmt.Sprintf(
		`{"command":"curl -H 'Authorization: Token %s' https://u:p99@example.com","password":123456,"api_key":"%s","Authorization":["Token t1","Basic dXNlcjpwYXNz"],"db_credentials":{"user":"a","pass":"b"},"foo_token":"barVal","cwd":"/work/demo","count":3}`,
		bearerTok, skTok,
	))
	gotJSON := redactRefusalJSON(rawJSON)
	var parsed map[string]any
	if err := json.Unmarshal(gotJSON, &parsed); err != nil {
		t.Fatalf("redacted JSON is invalid: %v (%s)", err, string(gotJSON))
	}
	for _, k := range []string{"password", "api_key", "Authorization", "db_credentials", "foo_token"} {
		if parsed[k] != redactedToken {
			t.Fatalf("sensitive JSON key %q = %#v, want %q", k, parsed[k], redactedToken)
		}
	}
	cmdStr, _ := parsed["command"].(string)
	if strings.Contains(cmdStr, bearerTok) || strings.Contains(cmdStr, "p99") {
		t.Fatalf("secret leaked in JSON command field: %q", cmdStr)
	}
	if parsed["cwd"] != "/work/demo" || parsed["count"] != float64(3) {
		t.Fatalf("non-secret JSON fields altered: %+v", parsed)
	}

	// Redaction must run BEFORE 64 KiB truncation in BOTH normalizeAndRedactRefusal
	// and semScreenStore.remember (so a URL whose '@' lies past 64 KiB is still redacted).
	urlNearEdge := "https://alice:boundaryPass99@host.example.com/repo"
	prefix := strings.Repeat("a", replyRefusalMaxScreenBytes-len("https://alice:boundaryPass99")+4) + " "
	rec := normalizeAndRedactRefusal(ReplyRefusalRecord{
		Reason:     "prompt_content_mismatch",
		HostName:   "https://bob:hostNameSecret42@prod.example.com",
		ScreenText: prefix + urlNearEdge,
	}, time.Now())
	if len(rec.ScreenText) > replyRefusalMaxScreenBytes {
		t.Fatalf("screen text exceeded 64 KiB cap: %d", len(rec.ScreenText))
	}
	if strings.Contains(rec.ScreenText, "boundaryPass99") {
		t.Fatalf("URL password straddling 64 KiB boundary leaked after normalizeAndRedactRefusal")
	}
	if strings.Contains(rec.HostName, "hostNameSecret42") {
		t.Fatalf("HostName was not redacted: %q", rec.HostName)
	}

	var cache semScreenStore
	cache.remember("k1", semScreenEntry{
		sem:        &convo.PromptSemantic{ScreenCols: 80},
		screenText: prefix + urlNearEdge,
	})
	cached, ok := cache.get("k1")
	if !ok {
		t.Fatalf("semScreenStore.get missed remembered entry")
	}
	if len(cached.screenText) > replyRefusalMaxScreenBytes || strings.Contains(cached.screenText, "boundaryPass99") {
		t.Fatalf("semScreenStore.remember truncated before redaction (len=%d)", len(cached.screenText))
	}
}

func TestReplyRefusalPersistenceFiltersClearExportAndExpect(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	member := h.member(admin, "alice")
	anon := &client{h: h}

	// Screen shows "echo actual-on-screen", while log expects "echo expected-in-log"
	// -> real prompt_content_mismatch fixture whose expect="mismatch" fails matching.
	mismatchScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────",
		" Bash command",
		"   echo actual-on-screen",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel",
		"────────────────────────────────────────────────────────",
	}, "\n")
	skTok := "sk-" + "live-9876543210abcdef"

	if !h.srv.recordReplyRefusal(ReplyRefusalRecord{
		UserID:       2,
		HostID:       10,
		HostName:     "https://ops:hostPass77@worker-1.example.com",
		Pane:         "%1",
		Agent:        "claude",
		AgentVersion: "2.1.346",
		Cols:         90,
		Rows:         40,
		GateType:     "sem",
		Stage:        "pre_submit",
		Reason:       "prompt_content_mismatch",
		ErrorCode:    "prompt_content_mismatch",
		ErrorMessage: "Card content does not match",
		ScreenText:   mismatchScreen + "\nFOO_TOKEN=" + skTok,
		ScreenSource: replyRefusalScreenSourceCache,
		LogExpected: &ReplyRefusalLogExpected{
			Source:     "claude_log",
			InstanceID: "toolu_01test",
			Kind:       "tool_use",
			Tool:       "Bash",
			Input:      json.RawMessage(`{"command":"echo expected-in-log","token":"` + skTok + `"}`),
			Cwd:        "/work/demo",
			Version:    "2.1.346",
		},
	}) {
		t.Fatalf("recordReplyRefusal 1 returned false")
	}
	if !h.srv.recordReplyRefusal(ReplyRefusalRecord{
		UserID:       2,
		HostID:       11,
		HostName:     "worker-2",
		Pane:         "%2",
		Agent:        "codex",
		AgentVersion: "0.172.0",
		Cols:         100,
		Rows:         30,
		GateType:     "creply",
		Stage:        "before_enter",
		Reason:       "menu_unreadable",
		ErrorCode:    "menu_unreadable",
		ErrorMessage: "menu unreadable",
		ScreenText:   "codex unreadable screen",
	}) {
		t.Fatalf("recordReplyRefusal 2 returned false")
	}

	// Non-admin blocked on list, export, and clear.
	mustStatus(t, anon.do("GET", "/api/admin/reply-refusals", nil), http.StatusUnauthorized, "anon list")
	mustStatus(t, member.do("GET", "/api/admin/reply-refusals", nil), http.StatusForbidden, "member list")
	mustStatus(t, member.do("DELETE", "/api/admin/reply-refusals", nil), http.StatusForbidden, "member clear")
	mustStatus(t, member.do("GET", "/api/admin/reply-refusals/1/export", nil), http.StatusForbidden, "member export")
	mustStatus(t, admin.do("GET", "/api/admin/reply-refusals/-1/export", nil), http.StatusBadRequest, "negative id export")
	mustStatus(t, admin.do("GET", "/api/admin/reply-refusals/9999/export", nil), http.StatusNotFound, "missing id export")

	// Admin lists all + verifies facets, redacted host name, and dropped count.
	r := admin.do("GET", "/api/admin/reply-refusals", nil)
	mustStatus(t, r, http.StatusOK, "admin list")
	var listResp struct {
		Records       []ReplyRefusalRecord `json:"records"`
		Total         int                  `json:"total"`
		Dropped       int64                `json:"dropped"`
		ByReason      map[string]int       `json:"by_reason"`
		Hosts         []string             `json:"hosts"`
		Agents        []string             `json:"agents"`
		RetentionDays int                  `json:"retention_days"`
		MaxRecords    int                  `json:"max_records"`
	}
	if err := json.Unmarshal(r.Body, &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if listResp.Total != 2 || len(listResp.Records) != 2 || listResp.Dropped != 0 || listResp.RetentionDays != 14 || listResp.MaxRecords != 1000 {
		t.Fatalf("unexpected list metadata: %+v", listResp)
	}
	if strings.Contains(string(r.Body), "hostPass77") || strings.Contains(string(r.Body), skTok) {
		t.Fatalf("list response leaked secret: %s", string(r.Body))
	}

	// Filter by agent=claude + reason=prompt_content_mismatch.
	rf := admin.do("GET", "/api/admin/reply-refusals?agent=claude&reason=prompt_content_mismatch", nil)
	mustStatus(t, rf, http.StatusOK, "filtered list")
	var filtResp struct {
		Records []ReplyRefusalRecord `json:"records"`
		Total   int                  `json:"total"`
	}
	if err := json.Unmarshal(rf.Body, &filtResp); err != nil {
		t.Fatalf("unmarshal filtered: %v", err)
	}
	if filtResp.Total != 2 || len(filtResp.Records) != 1 {
		t.Fatalf("filtered = (total=%d, len=%d), want (2, 1)", filtResp.Total, len(filtResp.Records))
	}
	clRec := filtResp.Records[0]
	if clRec.ScreenSource != replyRefusalScreenSourceCache {
		t.Fatalf("screen_source = %q, want %q", clRec.ScreenSource, replyRefusalScreenSourceCache)
	}

	// Export as test fixture: verify expect="mismatch", reason, screen_note, and replay mismatch.
	re := admin.do("GET", fmt.Sprintf("/api/admin/reply-refusals/%d/export", clRec.ID), nil)
	mustStatus(t, re, http.StatusOK, "export fixture")
	if strings.Contains(string(re.Body), skTok) {
		t.Fatalf("exported fixture leaked secret: %s", string(re.Body))
	}
	var fix ReplyRefusalTestFixture
	if err := json.Unmarshal(re.Body, &fix); err != nil {
		t.Fatalf("unmarshal exported fixture: %v", err)
	}
	if fix.Expect != "mismatch" || fix.Reason != "prompt_content_mismatch" || fix.Tool != "Bash" || fix.ScreenSource != replyRefusalScreenSourceCache || fix.ScreenNote == "" {
		t.Fatalf("unexpected fixture fields: %+v", fix)
	}
	sem, ok := convo.ParseClaudePromptSemantic(fix.Screen)
	if !ok {
		t.Fatalf("exported fixture screen failed ParseClaudePromptSemantic:\n%s", fix.Screen)
	}
	if convo.ClaudeToolInputMatchesPromptVersion(fix.Tool, fix.Input, fix.Cwd, fix.Version, sem) {
		t.Fatalf("exported expect=mismatch fixture unexpectedly matched")
	}

	// Export menu_unreadable -> expect="unreadable".
	var codexID int64
	for _, rec := range listResp.Records {
		if rec.Agent == "codex" {
			codexID = rec.ID
		}
	}
	re2 := admin.do("GET", fmt.Sprintf("/api/admin/reply-refusals/%d/export", codexID), nil)
	mustStatus(t, re2, http.StatusOK, "export unreadable fixture")
	var fix2 ReplyRefusalTestFixture
	_ = json.Unmarshal(re2.Body, &fix2)
	if fix2.Expect != "unreadable" || fix2.Reason != "menu_unreadable" {
		t.Fatalf("unreadable fixture = %+v", fix2)
	}

	// Clear deletes all rows and writes an audit entry.
	rc := admin.do("DELETE", "/api/admin/reply-refusals", nil)
	mustStatus(t, rc, http.StatusOK, "admin clear")
	rAfter := admin.do("GET", "/api/admin/reply-refusals", nil)
	mustStatus(t, rAfter, http.StatusOK, "list after clear")
	var afterResp struct {
		Records []ReplyRefusalRecord `json:"records"`
	}
	_ = json.Unmarshal(rAfter.Body, &afterResp)
	if len(afterResp.Records) != 0 {
		t.Fatalf("expected 0 records after clear, got %d", len(afterResp.Records))
	}
}

func TestReplyRefusalAdminNotificationDBDrivenAndRestart(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, err := h.store.CreateUser(t.Context(), "admin2", "Admin 2", "h2", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	aDisabled, err := h.store.CreateUser(t.Context(), "admin_off", "Off", "h3", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetDisabled(t.Context(), aDisabled.ID, true); err != nil {
		t.Fatal(err)
	}
	_ = h.member(admin, "member1")

	now := time.Now().UTC().Truncate(time.Second)
	h.srv.replyRefusals.nowFn = func() time.Time { return now }

	var mu sync.Mutex
	type sentNote struct {
		userID int64
		note   notify.Note
	}
	var sent []sentNote
	hook := func(userID int64, note notify.Note) {
		mu.Lock()
		sent = append(sent, sentNote{userID: userID, note: note})
		mu.Unlock()
	}
	h.srv.replyRefusals.notifyHook = hook

	// 1st refusal on host 10 / prompt_content_mismatch (with secret in HostName to test redaction in notification).
	h.srv.recordReplyRefusal(ReplyRefusalRecord{
		HostID:   10,
		HostName: "https://ops:notifySecret88@prod-a.example.com",
		Agent:    "claude",
		Reason:   "prompt_content_mismatch",
	})
	mu.Lock()
	if len(sent) != 2 {
		t.Fatalf("1st refusal sent %d notifications, want 2 (active admins only)", len(sent))
	}
	for _, s := range sent {
		if s.userID == aDisabled.ID {
			t.Fatalf("disabled admin received notification")
		}
		if strings.Contains(s.note.Title, "notifySecret88") || strings.Contains(s.note.TitleZh, "notifySecret88") || strings.Contains(s.note.Host, "notifySecret88") {
			t.Fatalf("notification leaked secret from HostName: %+v", s.note)
		}
		if !strings.Contains(s.note.BodyZh, "第 1 次") || !strings.Contains(s.note.BodyZh, "不一致") {
			t.Fatalf("unexpected BodyZh: %q", s.note.BodyZh)
		}
		if s.note.URL != "/admin/audit?tab=refusals" {
			t.Fatalf("unexpected URL: %q", s.note.URL)
		}
	}
	sent = nil
	mu.Unlock()

	// 2nd refusal within 1h -> suppressed.
	now = now.Add(10 * time.Minute)
	h.srv.recordReplyRefusal(ReplyRefusalRecord{HostID: 10, HostName: "prod-a", Agent: "claude", Reason: "prompt_content_mismatch"})
	mu.Lock()
	if len(sent) != 0 {
		t.Fatalf("expected 0 notifications within 1h cooldown, got %d", len(sent))
	}
	mu.Unlock()

	// Simulate gateway restart (fresh Server with empty memory sharing the same SQLite store)
	// within 1h -> DB-driven cooldown MUST still suppress notification!
	restarted := &Server{
		store:       h.store,
		sysSettings: h.srv.sysSettings,
		replyRefusals: replyRefusalStore{
			nowFn:      func() time.Time { return now },
			notifyHook: hook,
		},
	}
	now = now.Add(10 * time.Minute) // +20m since 1st, +10m since 2nd
	restarted.recordReplyRefusal(ReplyRefusalRecord{HostID: 10, HostName: "prod-a", Agent: "claude", Reason: "prompt_content_mismatch"})
	mu.Lock()
	if len(sent) != 0 {
		t.Fatalf("cooldown lost across restart: sent %d notifications", len(sent))
	}
	mu.Unlock()

	// Different reason on same host -> notifies immediately with "第 1 次".
	h.srv.recordReplyRefusal(ReplyRefusalRecord{HostID: 10, HostName: "prod-a", Agent: "claude", Reason: "menu_unreadable"})
	mu.Lock()
	if len(sent) != 2 || !strings.Contains(sent[0].note.BodyZh, "第 1 次") {
		t.Fatalf("different reason notification = %+v", sent)
	}
	sent = nil
	mu.Unlock()

	// Advance >1h past the most recent prompt_content_mismatch (+20m -> +85m) -> notifies with DB count "第 4 次".
	now = now.Add(65 * time.Minute)
	h.srv.recordReplyRefusal(ReplyRefusalRecord{HostID: 10, HostName: "prod-a", Agent: "claude", Reason: "prompt_content_mismatch"})
	mu.Lock()
	if len(sent) != 2 || !strings.Contains(sent[0].note.BodyZh, "第 4 次") {
		t.Fatalf("after 1h cooldown notification = %+v, want 第 4 次", sent)
	}
	sent = nil
	mu.Unlock()

	// Expired record (>14d old timestamp) is not retained -> MUST NOT notify.
	h.srv.recordReplyRefusal(ReplyRefusalRecord{
		At:       now.Add(-15 * 24 * time.Hour),
		HostID:   77,
		HostName: "stale-host",
		Agent:    "claude",
		Reason:   "screen_changed",
	})
	mu.Lock()
	if len(sent) != 0 {
		t.Fatalf("expired record triggered %d notifications, want 0", len(sent))
	}
	mu.Unlock()

	// Turn off reply_refusal_notify via admin settings -> no notifications sent.
	r := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingReplyRefusalNotify: false},
	})
	mustStatus(t, r, http.StatusOK, "disable reply_refusal_notify")
	now = now.Add(2 * time.Hour)
	h.srv.recordReplyRefusal(ReplyRefusalRecord{HostID: 99, HostName: "prod-z", Agent: "codex", Reason: "screen_changed"})
	mu.Lock()
	if len(sent) != 0 {
		t.Fatalf("expected 0 notifications when disabled, got %d", len(sent))
	}
	mu.Unlock()
}

func TestReplyRefusalBoundedQueueFullShutdownAndDBFailure(t *testing.T) {
	// 1. Response writer injects refusal_recorded ONLY when markRefusalRecorded
	// is called (gated on enqueueReplyRefusal return value), and writes normally
	// without premature Flusher.Flush.
	rec := httptest.NewRecorder()
	rw := newReplyRefusalWriter(rec)
	writeErrorExtra(rw, http.StatusConflict, "prompt_content_mismatch", "Card mismatch", map[string]any{
		"detail":     "prompt_content_mismatch",
		"message_zh": "卡片不一致",
	})
	status, code, msg, detail := rw.parsedError()
	if status != http.StatusConflict || code != "prompt_content_mismatch" || msg != "Card mismatch" || detail != "prompt_content_mismatch" {
		t.Fatalf("parsedError = (%d, %q, %q, %q)", status, code, msg, detail)
	}
	rw.markRefusalRecorded()
	rw.writeResponse()
	if rec.Flushed {
		t.Fatalf("replyRefusalResponseWriter must not prematurely Flush")
	}
	var body struct {
		Error   string         `json:"error"`
		Message string         `json:"message"`
		Extra   map[string]any `json:"extra"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body.Extra["refusal_recorded"] != true || body.Extra["message_zh"] != "卡片不一致" {
		t.Fatalf("unexpected extra: %+v", body.Extra)
	}

	// When enqueue fails (store nil / capture disabled), no refusal_recorded notice is added.
	noStoreSrv := &Server{}
	recNoStore := httptest.NewRecorder()
	rwNoStore := newReplyRefusalWriter(recNoStore)
	writeError(rwNoStore, http.StatusConflict, "screen_changed", "screen changed")
	if noStoreSrv.enqueueReplyRefusal(ReplyRefusalRecord{Reason: "screen_changed"}) {
		t.Fatalf("enqueueReplyRefusal should return false when store is nil")
	}
	rwNoStore.writeResponse()
	var bodyNoStore struct {
		Extra map[string]any `json:"extra"`
	}
	_ = json.Unmarshal(recNoStore.Body.Bytes(), &bodyNoStore)
	if bodyNoStore.Extra["refusal_recorded"] == true {
		t.Fatalf("refusal_recorded should not be set when enqueue fails")
	}

	// 2. Bounded queue full: blocks worker on 1st item, fills capacity=2, drops 4th,
	// increments dropped counter, omits refusal_recorded, and admin list/clear do NOT wait.
	h := newHarness(t)
	admin := h.admin()
	h.srv.replyRefusals.shutdown() // restart worker with small queue cap and pause hook

	blockCh := make(chan struct{})
	inWorker := make(chan struct{}, 1)
	var hookOnce sync.Once
	h.srv.replyRefusals = replyRefusalStore{
		queueCap:     2,
		shutdownWait: 200 * time.Millisecond,
		beforeInsert: func() {
			hookOnce.Do(func() {
				inWorker <- struct{}{}
				<-blockCh
			})
		},
	}
	h.srv.startReplyRefusalWorker()

	if !h.srv.enqueueReplyRefusal(ReplyRefusalRecord{HostID: 1, HostName: "h1", Agent: "claude", Reason: "r1"}) {
		t.Fatalf("enqueue 1 failed")
	}
	<-inWorker // 1st item is now in worker; queue buffer has 0/2 items.
	if !h.srv.enqueueReplyRefusal(ReplyRefusalRecord{HostID: 1, HostName: "h1", Agent: "claude", Reason: "r2"}) {
		t.Fatalf("enqueue 2 failed")
	}
	if !h.srv.enqueueReplyRefusal(ReplyRefusalRecord{HostID: 1, HostName: "h1", Agent: "claude", Reason: "r3"}) {
		t.Fatalf("enqueue 3 failed")
	}
	// Queue is now full (2/2): 4th must be dropped without blocking, returning false.
	recDrop := httptest.NewRecorder()
	rwDrop := newReplyRefusalWriter(recDrop)
	writeError(rwDrop, http.StatusConflict, "screen_changed", "screen changed")
	if h.srv.enqueueReplyRefusal(ReplyRefusalRecord{HostID: 1, HostName: "h1", Agent: "claude", Reason: "r4"}) {
		t.Fatalf("enqueue 4 should have returned false when queue is full")
	} else {
		// Notice NOT added because enqueue returned false.
	}
	rwDrop.writeResponse()
	var dropBody struct {
		Extra map[string]any `json:"extra"`
	}
	_ = json.Unmarshal(recDrop.Body.Bytes(), &dropBody)
	if dropBody.Extra["refusal_recorded"] == true {
		t.Fatalf("refusal_recorded must not be set when queue is full")
	}
	if got := h.srv.replyRefusals.droppedCount(); got != 1 {
		t.Fatalf("droppedCount = %d, want 1", got)
	}

	// Admin list must return immediately (not wait on paused worker) and report dropped=1.
	listDone := make(chan struct{})
	go func() {
		defer close(listDone)
		resp := admin.do("GET", "/api/admin/reply-refusals", nil)
		mustStatus(t, resp, http.StatusOK, "list while worker paused")
		var lr struct {
			Dropped int64 `json:"dropped"`
		}
		_ = json.Unmarshal(resp.Body, &lr)
		if lr.Dropped != 1 {
			t.Errorf("admin list dropped = %d, want 1", lr.Dropped)
		}
	}()
	select {
	case <-listDone:
	case <-time.After(2 * time.Second):
		close(blockCh)
		t.Fatalf("GET /api/admin/reply-refusals blocked waiting on background worker")
	}

	// Release worker and verify shutdown drains cleanly.
	close(blockCh)
	h.srv.replyRefusals.shutdown()

	// After shutdown, enqueueReplyRefusal returns false (no notice) and does not panic.
	if h.srv.enqueueReplyRefusal(ReplyRefusalRecord{HostID: 1, HostName: "h1", Reason: "after_close"}) {
		t.Fatalf("enqueueReplyRefusal after shutdown should return false")
	}
	all, err := h.srv.listAllReplyRefusals(t.Context())
	if err != nil {
		t.Fatalf("listAllReplyRefusals: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("persisted rows after drain = %d, want 3 (4th was dropped)", len(all))
	}

	// 3. Concurrent enqueue + Close under -race, including shutdown timeout when worker is stuck.
	h2 := newHarness(t)
	h2.srv.replyRefusals.shutdown()
	stuckCh := make(chan struct{})
	defer close(stuckCh)
	h2.srv.replyRefusals = replyRefusalStore{
		queueCap:     8,
		shutdownWait: 80 * time.Millisecond,
		beforeInsert: func() { <-stuckCh },
	}
	h2.srv.startReplyRefusalWorker()
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h2.srv.enqueueReplyRefusal(ReplyRefusalRecord{
				HostID:   int64(i%3 + 1),
				HostName: fmt.Sprintf("host-%d", i%3+1),
				Agent:    "claude",
				Reason:   "screen_changed",
			})
		}(i)
	}
	startClose := time.Now()
	h2.srv.Close()
	if elapsed := time.Since(startClose); elapsed > 2*time.Second {
		t.Fatalf("Close() did not respect shutdownWait timeout: %v", elapsed)
	}
	wg.Wait()

	// 4. DB write failure: logs reason+err WITHOUT screen content, keeps no
	// in-memory fallback copy, sends no notification, returns false from recordReplyRefusal.
	dbFailStore, err := store.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	_ = dbFailStore.Close()
	var logBuf bytes.Buffer
	notified := 0
	failSrv := &Server{
		store: dbFailStore,
		log:   slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
		replyRefusals: replyRefusalStore{
			notifyHook: func(int64, notify.Note) { notified++ },
		},
	}
	secretScreen := "TOP_SECRET_SCREEN_MARKER_9911"
	if failSrv.recordReplyRefusal(ReplyRefusalRecord{
		HostID:     42,
		HostName:   "db-down-host",
		Agent:      "claude",
		Reason:     "menu_unreadable",
		ScreenText: secretScreen,
	}) {
		t.Fatalf("recordReplyRefusal should return false when DB write fails")
	}
	if notified != 0 {
		t.Fatalf("DB failure should not trigger notifications, got %d", notified)
	}
	if strings.Contains(logBuf.String(), secretScreen) {
		t.Fatalf("DB failure log leaked screen text: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "persist reply refusal failed") || !strings.Contains(logBuf.String(), "menu_unreadable") {
		t.Fatalf("expected DB failure warning with reason in log, got: %s", logBuf.String())
	}

	// 5. Startup cleanup prunes >14d rows automatically without waiting for a new insert.
	pruneStore, err := store.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory pruneStore: %v", err)
	}
	defer pruneStore.Close()
	now := time.Now().UTC()
	if _, err := pruneStore.InsertReplyRefusal(t.Context(), store.ReplyRefusalRow{
		CreatedAtMs: now.Add(-15 * 24 * time.Hour).UnixMilli(),
		HostID:      5,
		HostName:    "old-host",
		Reason:      "screen_changed",
	}); err != nil {
		t.Fatalf("seed expired row: %v", err)
	}
	pruneSrv := &Server{
		store: pruneStore,
		replyRefusals: replyRefusalStore{
			nowFn: func() time.Time { return now },
		},
	}
	pruneSrv.startReplyRefusalWorker()
	pruneSrv.replyRefusals.shutdown()
	remaining, err := pruneStore.ListReplyRefusals(t.Context(), store.ReplyRefusalFilter{}, 0)
	if err != nil {
		t.Fatalf("ListReplyRefusals after startup prune: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected startup prune to delete expired row, got %d remaining", len(remaining))
	}
}

func TestEnrichReplyRefusalDoesNotBlockOnConvoLock(t *testing.T) {
	h := newHarness(t)
	sess := &term.Session{
		ID:          "sess-lock-test",
		OwnerID:     1,
		HostID:      10,
		HostName:    "lock-host",
		Persistence: store.PersistTmux,
	}
	key := convoStateKey(sess, "%1")
	st := h.srv.convos.get(key)
	// Hold st.mu to simulate an in-flight 20s SSH locateConvo on this pane.
	st.mu.Lock()
	defer st.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		recClaude := ReplyRefusalRecord{GateType: "sem", Reason: "already_answered"}
		h.srv.enrichReplyRefusalFromSession(sess, "%1", &recClaude)
		recCodex := ReplyRefusalRecord{Agent: "codex", GateType: "creply", Reason: "screen_changed"}
		h.srv.enrichReplyRefusalFromSession(sess, "%1", &recCodex)
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("enrichReplyRefusalFromSession blocked while convoState.mu was held")
	}
}

func TestCorraldRefusalEvidenceMetaAndSettingsDefault(t *testing.T) {
	// Verify refusalMetaFromPaneSend preserves live ScreenText and LogExpected.
	meta := refusalMetaFromPaneSend(&proto.PaneSendResult{
		Exit:         10,
		Stage:        "pre_submit",
		Reason:       "prompt_content_mismatch",
		PromptRegion: "Bash command\n  rm -rf /tmp/x",
		ScreenText:   "full live refusal screen",
		LogExpected: &proto.PaneSendLogExpected{
			InstanceID: "toolu_99",
			Tool:       "Bash",
			Input:      json.RawMessage(`{"command":"echo safe"}`),
			Cwd:        "/work/repo",
			Version:    "2.1.346",
		},
	})
	if meta == nil || meta.ScreenText != "full live refusal screen" || meta.LogExpected == nil || meta.LogExpected.Tool != "Bash" || meta.LogExpected.InstanceID != "toolu_99" {
		t.Fatalf("unexpected refusalMetaFromPaneSend: %+v", meta)
	}

	// Verify reply_refusal_notify setting defaults to true.
	h := newHarness(t)
	admin := h.admin()
	r := admin.do("GET", "/api/admin/settings", nil)
	mustStatus(t, r, http.StatusOK, "GET /api/admin/settings")
	var setResp struct {
		Settings []struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(r.Body, &setResp); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	found := false
	for _, item := range setResp.Settings {
		if item.Key == SettingReplyRefusalNotify {
			found = true
			if item.Value != true {
				t.Fatalf("default reply_refusal_notify = %v, want true", item.Value)
			}
		}
	}
	if !found {
		t.Fatalf("reply_refusal_notify setting missing from GET /api/admin/settings")
	}
}
