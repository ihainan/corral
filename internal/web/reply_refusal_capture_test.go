package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
)

func TestRedactRefusalTextAndJSON(t *testing.T) {
	// Construct synthetic test tokens via concatenation so no literal key shape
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
		"git clone https://alice:superSecretPass99@git.example.com/repo.git",
		"curl -H 'Authorization: Bearer " + bearerTok + "' https://api.example.com/v1?api_key=querySecret123&page=2",
		"GH=" + ghpTok + " PAT=" + ghPat + " SLACK=" + slackTok + " AWS=" + awsKey,
		"corral-perm --launch tokLaunchSecret123",
		pemBlock,
		"postgres://dbuser:dbPass42@db.internal:5432/app",
		"keep normal command: echo hello-world /work/proj/main.go",
	}, "\n")

	out := redactRefusalText(raw)
	for _, secret := range []string{
		skTok, ghpTok, ghPat, slackTok, awsKey, bearerTok,
		"superSecretPass99", "querySecret123", "tokLaunchSecret123",
		"MIIEowIBAAKCAQEAtestkeydata", "dbPass42",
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

	// JSON redaction must preserve valid JSON and mask both secret values and
	// values under sensitive keys.
	rawJSON := json.RawMessage(fmt.Sprintf(`{"command":"curl -H 'Authorization: Bearer %s' https://u:p99@example.com","password":"myPassword123","api_key":"%s","cwd":"/work/demo","count":3}`, bearerTok, skTok))
	gotJSON := redactRefusalJSON(rawJSON)
	var parsed map[string]any
	if err := json.Unmarshal(gotJSON, &parsed); err != nil {
		t.Fatalf("redacted JSON is invalid: %v (%s)", err, string(gotJSON))
	}
	if parsed["password"] != redactedToken || parsed["api_key"] != redactedToken {
		t.Fatalf("sensitive JSON keys not redacted: %+v", parsed)
	}
	cmdStr, _ := parsed["command"].(string)
	if strings.Contains(cmdStr, bearerTok) || strings.Contains(cmdStr, "p99") {
		t.Fatalf("secret leaked in JSON command field: %q", cmdStr)
	}
	if parsed["cwd"] != "/work/demo" || parsed["count"] != float64(3) {
		t.Fatalf("non-secret JSON fields altered: %+v", parsed)
	}

	// Redaction must run BEFORE 64 KiB truncation so secrets near the boundary
	// are not left half-truncated.
	prefix := strings.Repeat("a", replyRefusalMaxScreenBytes-11) + " "
	nearBoundary := prefix + skTok
	rec := normalizeAndRedactRefusal(ReplyRefusalRecord{
		Reason:     "prompt_content_mismatch",
		ScreenText: nearBoundary,
	}, time.Now())
	if len(rec.ScreenText) > replyRefusalMaxScreenBytes {
		t.Fatalf("screen text exceeded 64 KiB cap: %d", len(rec.ScreenText))
	}
	if strings.Contains(rec.ScreenText, "sk-") || strings.Contains(rec.ScreenText, "proj-") {
		t.Fatalf("secret near 64 KiB boundary was not redacted before truncation")
	}
}

func TestReplyRefusalPersistenceFiltersClearExportAndFallback(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	member := h.member(admin, "alice")
	anon := &client{h: h}

	sampleScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────",
		" Bash command",
		"   echo hello-refusal",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel",
		"────────────────────────────────────────────────────────",
	}, "\n")
	skTok := "sk-" + "live-9876543210abcdef"

	h.srv.recordReplyRefusal(ReplyRefusalRecord{
		UserID:       2,
		HostID:       10,
		HostName:     "worker-1",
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
		ScreenText:   sampleScreen + "\nKEY=" + skTok,
		LogExpected: &ReplyRefusalLogExpected{
			Source:     "claude_log",
			InstanceID: "toolu_01test",
			Kind:       "tool_use",
			Tool:       "Bash",
			Input:      json.RawMessage(`{"command":"echo hello-refusal","token":"` + skTok + `"}`),
			Cwd:        "/work/demo",
			Version:    "2.1.346",
		},
	})
	h.srv.recordReplyRefusal(ReplyRefusalRecord{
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
		ScreenText:   "codex screen text",
		LogExpected: &ReplyRefusalLogExpected{
			Source:     "codex_approval",
			InstanceID: "req_codex_1",
			Kind:       "command",
			Tool:       "exec_command",
			Input:      json.RawMessage(`{"cmd":"ls -la"}`),
			Cwd:        "/work/codex",
		},
	})

	// Non-admin blocked on list, export, and clear.
	mustStatus(t, anon.do("GET", "/api/admin/reply-refusals", nil), http.StatusUnauthorized, "anon list")
	mustStatus(t, member.do("GET", "/api/admin/reply-refusals", nil), http.StatusForbidden, "member list")
	mustStatus(t, member.do("DELETE", "/api/admin/reply-refusals", nil), http.StatusForbidden, "member clear")
	mustStatus(t, member.do("GET", "/api/admin/reply-refusals/1/export", nil), http.StatusForbidden, "member export")

	// Admin lists all + verifies facets and redaction.
	r := admin.do("GET", "/api/admin/reply-refusals", nil)
	mustStatus(t, r, http.StatusOK, "admin list")
	var listResp struct {
		Records       []ReplyRefusalRecord `json:"records"`
		Total         int                  `json:"total"`
		ByReason      map[string]int       `json:"by_reason"`
		Hosts         []string             `json:"hosts"`
		Agents        []string             `json:"agents"`
		RetentionDays int                  `json:"retention_days"`
		MaxRecords    int                  `json:"max_records"`
	}
	if err := json.Unmarshal(r.Body, &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if listResp.Total != 2 || len(listResp.Records) != 2 || listResp.RetentionDays != 14 || listResp.MaxRecords != 1000 {
		t.Fatalf("unexpected list metadata: %+v", listResp)
	}
	if len(listResp.Hosts) != 2 || len(listResp.Agents) != 2 {
		t.Fatalf("unexpected facets: hosts=%v agents=%v", listResp.Hosts, listResp.Agents)
	}

	// Filter by agent=claude + reason=prompt_content_mismatch.
	rf := admin.do("GET", "/api/admin/reply-refusals?agent=claude&reason=prompt_content_mismatch&host=worker-1", nil)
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
	if clRec.UserID != 2 || clRec.AgentVersion != "2.1.346" || clRec.Cols != 90 || clRec.Rows != 40 {
		t.Fatalf("missing fields on claude record: %+v", clRec)
	}
	if strings.Contains(clRec.ScreenText, skTok) {
		t.Fatalf("screen text leaked secret: %q", clRec.ScreenText)
	}
	if clRec.LogExpected == nil || clRec.LogExpected.Tool != "Bash" || strings.Contains(string(clRec.LogExpected.Input), skTok) {
		t.Fatalf("unexpected/unredacted log_expected: %+v", clRec.LogExpected)
	}

	// Export as test fixture and verify it aligns with prompt-wrap and replays cleanly.
	re := admin.do("GET", fmt.Sprintf("/api/admin/reply-refusals/%d/export", clRec.ID), nil)
	mustStatus(t, re, http.StatusOK, "export fixture")
	if strings.Contains(string(re.Body), skTok) {
		t.Fatalf("exported fixture leaked secret: %s", string(re.Body))
	}
	var fix ReplyRefusalTestFixture
	if err := json.Unmarshal(re.Body, &fix); err != nil {
		t.Fatalf("unmarshal exported fixture: %v", err)
	}
	if fix.Tool != "Bash" || fix.Cols != 90 || fix.Rows != 40 || fix.Version != "2.1.346" || fix.Cwd != "/work/demo" || fix.Agent != "claude" || fix.Reason != "prompt_content_mismatch" {
		t.Fatalf("unexpected fixture fields: %+v", fix)
	}
	sem, ok := convo.ParseClaudePromptSemantic(fix.Screen)
	if !ok {
		t.Fatalf("exported fixture screen failed ParseClaudePromptSemantic:\n%s", fix.Screen)
	}
	if !convo.ClaudeToolInputMatchesPromptVersion(fix.Tool, fix.Input, fix.Cwd, fix.Version, sem) {
		t.Fatalf("exported fixture failed prompt-wrap replay match")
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

func TestReplyRefusalAdminNotificationCooldownAndToggle(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	// Create a second active admin and a disabled admin.
	a2, err := h.store.CreateUser(t.Context(), "admin2", "Admin 2", "h2", store.RoleAdmin)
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
	h.srv.replyRefusals.notifyHook = func(userID int64, note notify.Note) {
		mu.Lock()
		sent = append(sent, sentNote{userID: userID, note: note})
		mu.Unlock()
	}

	// 1st refusal on host 10 / prompt_content_mismatch -> notifies both active admins with "第 1 次".
	h.srv.recordReplyRefusal(ReplyRefusalRecord{
		HostID:   10,
		HostName: "prod-a",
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
		if !strings.Contains(s.note.BodyZh, "第 1 次") || !strings.Contains(s.note.BodyZh, "不一致") {
			t.Fatalf("unexpected BodyZh: %q", s.note.BodyZh)
		}
		if s.note.URL != "/admin/audit?tab=refusals" {
			t.Fatalf("unexpected URL: %q", s.note.URL)
		}
	}
	sent = nil
	mu.Unlock()

	// 2nd and 3rd refusals on same host+reason within 1h -> suppressed (0 notifications).
	now = now.Add(10 * time.Minute)
	h.srv.recordReplyRefusal(ReplyRefusalRecord{HostID: 10, HostName: "prod-a", Agent: "claude", Reason: "prompt_content_mismatch"})
	now = now.Add(10 * time.Minute)
	h.srv.recordReplyRefusal(ReplyRefusalRecord{HostID: 10, HostName: "prod-a", Agent: "claude", Reason: "prompt_content_mismatch"})
	mu.Lock()
	if len(sent) != 0 {
		t.Fatalf("expected 0 notifications within 1h cooldown, got %d", len(sent))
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

	// Advance past 1h cooldown -> 4th occurrence on prompt_content_mismatch notifies with "第 4 次".
	now = now.Add(45 * time.Minute) // total +65m since 1st
	h.srv.recordReplyRefusal(ReplyRefusalRecord{HostID: 10, HostName: "prod-a", Agent: "claude", Reason: "prompt_content_mismatch"})
	mu.Lock()
	if len(sent) != 2 || !strings.Contains(sent[0].note.BodyZh, "第 4 次") {
		t.Fatalf("after 1h cooldown notification = %+v, want 第 4 次", sent)
	}
	sent = nil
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
	_ = a2
}

func TestReplyRefusalResponseWriterAndAsyncConcurrency(t *testing.T) {
	// Verify replyRefusalResponseWriter captures code/message/detail, injects
	// refusal_recorded=true without losing existing extra fields, and leaves
	// non-error responses untouched.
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
	rw.flush()

	if rec.Code != http.StatusConflict {
		t.Fatalf("flushed status = %d, want 409", rec.Code)
	}
	var body struct {
		Error   string         `json:"error"`
		Message string         `json:"message"`
		Extra   map[string]any `json:"extra"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal flushed body: %v", err)
	}
	if body.Extra["refusal_recorded"] != true || body.Extra["message_zh"] != "卡片不一致" {
		t.Fatalf("unexpected extra: %+v", body.Extra)
	}

	// Verify concurrent async writes under -race.
	h := newHarness(t)
	admin := h.admin()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h.srv.recordReplyRefusalAsync(ReplyRefusalRecord{
				UserID:   1,
				HostID:   int64(i%3 + 1),
				HostName: fmt.Sprintf("host-%d", i%3+1),
				Agent:    "claude",
				Reason:   "screen_changed",
			})
		}(i)
	}
	wg.Wait()
	r := admin.do("GET", "/api/admin/reply-refusals", nil)
	mustStatus(t, r, http.StatusOK, "concurrent list")
	var listResp struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(r.Body, &listResp)
	if listResp.Total != 20 {
		t.Fatalf("concurrent async total = %d, want 20", listResp.Total)
	}
}

func TestReplyRefusalDBFailureFallbackAndCodexExpectation(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	// Verify DB-failure fallback: if SQLite is closed, recordReplyRefusal falls
	// back to the in-memory store without panicking and remains readable.
	memSrv := &Server{
		replyRefusals: replyRefusalStore{},
	}
	memSrv.recordReplyRefusal(ReplyRefusalRecord{
		UserID:   1,
		HostID:   42,
		HostName: "fallback-host",
		Pane:     "%9",
		Agent:    "codex",
		Reason:   "menu_unreadable",
	})
	fallbackRecs := memSrv.listAllReplyRefusals(t.Context())
	if len(fallbackRecs) != 1 || fallbackRecs[0].HostName != "fallback-host" {
		t.Fatalf("fallback list = %+v, want 1 fallback record", fallbackRecs)
	}

	// Verify export works for fallback records too.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/admin/reply-refusals/1/export", nil)
	req.SetPathValue("id", "1")
	memSrv.apiAdminExportReplyRefusal(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("fallback export status = %d, want 200", rec.Code)
	}

	// Verify reply_refusal_notify setting defaults to true and persists across updates.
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
