package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestOpenCodePermissionMappingAndStandaloneIsolation(t *testing.T) {
	srv := &Server{permHooks: permHookStore{signer: testPermVault(t, 0x61)}}
	refs := []gw.HostUserRef{{UserID: 10, HostID: 100}}

	permReq := proto.PermissionRequestInfo{
		ID:          "oc:perm:p1",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   "ses_abc12345",
		ToolName:    "shell",
		ToolInput:   json.RawMessage(`{"request_id":"p1","action":"shell","resources":["git status"],"save":["git *"],"message":"Check git status"}`),
		CreatedAtMs: time.Now().UnixMilli(),
	}
	formReq := proto.PermissionRequestInfo{
		ID:          "oc:form:f1",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindForm,
		SessionID:   "ses_abc12345",
		ToolName:    "opencode_form",
		ToolInput:   json.RawMessage(`{"form_id":"f1","title":"Pick target","fields":[{"key":"env","type":"string","options":[{"value":"dev","label":"Dev"}]}]}`),
		CreatedAtMs: time.Now().UnixMilli() + 10,
	}
	srv.onCorraldPermissionRequest(refs, permReq)
	srv.onCorraldPermissionRequest(refs, formReq)

	sess := &term.Session{ID: "web-1", OwnerID: 10, HostID: 100, Persistence: store.PersistHerdr}

	// 1. Matching service-backed OpenCode conversation receives both pending requests in order.
	var ans convoAnswer
	srv.attachConversationPermission(sess, "w1:p1", &convoState{
		agent:     "opencode",
		sid:       "ses_abc12345",
		ocService: true,
	}, &ans)
	if len(ans.PermissionRequests) != 2 || ans.PermissionRequests[0].ID != "oc:perm:p1" || ans.PermissionRequests[1].ID != "oc:form:f1" {
		t.Fatalf("expected 2 OpenCode requests in order, got %+v", ans.PermissionRequests)
	}
	if ans.PermissionRequest == nil || ans.PermissionRequest.AgentKind != proto.PermissionAgentOpenCode || ans.PermissionRequest.Kind != proto.PermissionKindPermission {
		t.Fatalf("unexpected primary PermissionRequest: %+v", ans.PermissionRequest)
	}

	// 2. --standalone OpenCode session (ocService: false) stays on screen path even with same sid.
	var ansStandalone convoAnswer
	srv.attachConversationPermission(sess, "w1:p2", &convoState{
		agent:     "opencode",
		sid:       "ses_abc12345",
		ocService: false,
	}, &ansStandalone)
	if len(ansStandalone.PermissionRequests) != 0 || ansStandalone.PermissionRequest != nil {
		t.Fatalf("--standalone OpenCode must not receive structured bridge requests, got %+v", ansStandalone.PermissionRequests)
	}

	// 3. Different OpenCode session does not see ses_abc12345's requests.
	var ansOther convoAnswer
	srv.attachConversationPermission(sess, "w1:p3", &convoState{
		agent:     "opencode",
		sid:       "ses_other9999",
		ocService: true,
	}, &ansOther)
	if len(ansOther.PermissionRequests) != 0 {
		t.Fatalf("other OpenCode session must not see requests, got %+v", ansOther.PermissionRequests)
	}

	// 4. Claude conversation does not see OpenCode requests.
	var ansClaude convoAnswer
	srv.attachConversationPermission(sess, "w1:p1", &convoState{agent: "claude", sid: "ses_abc12345"}, &ansClaude)
	if len(ansClaude.PermissionRequests) != 0 {
		t.Fatalf("claude conversation must not see OpenCode requests, got %+v", ansClaude.PermissionRequests)
	}

	// 5. Answered elsewhere -> disappears and exposes terminal outcome.
	srv.onCorraldPermissionResolved(refs, proto.PermissionResolvedEventData{
		ID:        "oc:perm:p1",
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindPermission,
		SessionID: "ses_abc12345",
		ToolName:  "shell",
		Reason:    proto.PermissionReasonTerminal,
	})
	srv.onCorraldPermissionResolved(refs, proto.PermissionResolvedEventData{
		ID:        "oc:form:f1",
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindForm,
		SessionID: "ses_abc12345",
		ToolName:  "opencode_form",
		Reason:    proto.PermissionReasonTerminal,
	})
	var ansResolved convoAnswer
	srv.attachConversationPermission(sess, "w1:p1", &convoState{
		agent:     "opencode",
		sid:       "ses_abc12345",
		ocService: true,
	}, &ansResolved)
	if len(ansResolved.PermissionRequests) != 0 {
		t.Fatalf("expected resolved requests to be gone, got %+v", ansResolved.PermissionRequests)
	}
	if ansResolved.PermissionOutcome == nil || ansResolved.PermissionOutcome.Reason != proto.PermissionReasonTerminal {
		t.Fatalf("expected terminal outcome, got %+v", ansResolved.PermissionOutcome)
	}

	// 6. Disconnect falls back to screen path; reconnect sync restores surviving pending item.
	surviving := proto.PermissionRequestInfo{
		ID:          "oc:perm:p2",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   "ses_abc12345",
		ToolName:    "edit",
		ToolInput:   json.RawMessage(`{"request_id":"p2","action":"edit","resources":["a.go"]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	}
	srv.onCorraldPermissionRequest(refs, surviving)
	srv.onCorraldPermissionHostDisconnected(refs)
	var ansDisc convoAnswer
	srv.attachConversationPermission(sess, "w1:p1", &convoState{agent: "opencode", sid: "ses_abc12345", ocService: true}, &ansDisc)
	if len(ansDisc.PermissionRequests) != 0 || ansDisc.PermissionOutcome == nil || ansDisc.PermissionOutcome.Reason != proto.PermissionReasonDisconnected {
		t.Fatalf("expected disconnected fallback, reqs=%+v out=%+v", ansDisc.PermissionRequests, ansDisc.PermissionOutcome)
	}
	seq := srv.permHooks.currentSeq()
	srv.onCorraldPermissionSync(refs, []proto.PermissionRequestInfo{surviving}, seq)
	var ansRestored convoAnswer
	srv.attachConversationPermission(sess, "w1:p1", &convoState{agent: "opencode", sid: "ses_abc12345", ocService: true}, &ansRestored)
	if len(ansRestored.PermissionRequests) != 1 || ansRestored.PermissionRequests[0].ID != "oc:perm:p2" {
		t.Fatalf("expected surviving OpenCode request restored after sync, got %+v", ansRestored.PermissionRequests)
	}
}

func TestOpenCodePermissionRoutingValidationAndAudit(t *testing.T) {
	var (
		decideMu   sync.Mutex
		decideReqs []proto.PermissionDecideParams
	)
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPermissionDecide {
			var p proto.PermissionDecideParams
			_ = json.Unmarshal(req.Params, &p)
			decideMu.Lock()
			decideReqs = append(decideReqs, p)
			decideMu.Unlock()
			resBytes, _ := json.Marshal(proto.PermissionDecideResult{
				OK:         true,
				ID:         p.ID,
				ResolvedBy: proto.PermissionReasonCorral,
			})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})

	sess := env.sess
	sess.Persistence = store.PersistHerdr
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x62)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)

	// Bind pane w1:p1 to service-backed OpenCode ses_abc12345,
	// pane w1:p2 to --standalone OpenCode ses_abc12345,
	// pane w1:p3 to another OpenCode ses_other9999.
	stGood := env.srv.convos.get(convoStateKey(sess, "w1:p1"))
	stGood.agent = "opencode"
	stGood.sid = "ses_abc12345"
	stGood.ocService = true

	stStandalone := env.srv.convos.get(convoStateKey(sess, "w1:p2"))
	stStandalone.agent = "opencode"
	stStandalone.sid = "ses_abc12345"
	stStandalone.ocService = false

	stOther := env.srv.convos.get(convoStateKey(sess, "w1:p3"))
	stOther.agent = "opencode"
	stOther.sid = "ses_other9999"
	stOther.ocService = true

	refs := []gw.HostUserRef{{UserID: env.userID, HostID: env.hostID}}

	// Register permission request, normal multi-type form, and external-step form.
	env.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "oc:perm:r1",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   "ses_abc12345",
		ToolName:    "shell",
		ToolInput:   json.RawMessage(`{"request_id":"r1","action":"shell","resources":["rm -rf /tmp/x"],"message":"SECRET_PROMPT_BODY"}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})
	env.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:        "oc:form:f1",
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindForm,
		SessionID: "ses_abc12345",
		ToolName:  "opencode_form",
		ToolInput: json.RawMessage(`{
			"form_id":"f1",
			"title":"Deploy options",
			"fields":[
				{"key":"env","type":"string","required":true,"options":[{"value":"staging","label":"Staging"},{"value":"prod","label":"Prod"}]},
				{"key":"replicas","type":"integer","required":true,"minimum":1,"maximum":10},
				{"key":"ratio","type":"number","minimum":0,"maximum":1},
				{"key":"dryRun","type":"boolean","required":true},
				{"key":"tags","type":"multiselect","required":true,"options":[{"value":"fast","label":"Fast"}],"custom":true},
				{"key":"prodReason","type":"string","required":true,"when":[{"key":"env","op":"eq","value":"prod"}]}
			]
		}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})
	env.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "oc:form:fext",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindForm,
		SessionID:   "ses_abc12345",
		ToolName:    "opencode_form",
		ToolInput:   json.RawMessage(`{"form_id":"fext","title":"Sign in","fields":[{"key":"oauth","type":"external","url":"https://example.com/auth"}]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})

	doPost := func(body map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/permission", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", sess.ID)
		req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
		rec := httptest.NewRecorder()
		env.srv.apiConversationPermission(rec, req)
		return rec
	}

	// 1. Fail closed for wrong pane (other session) and --standalone pane.
	if rec := doPost(map[string]any{"request_id": "oc:perm:r1", "pane": "w1:p3", "behavior": "once"}); rec.Code != http.StatusNotFound {
		t.Fatalf("wrong OpenCode session pane: got %d, want 404", rec.Code)
	}
	if rec := doPost(map[string]any{"request_id": "oc:perm:r1", "pane": "w1:p2", "behavior": "once"}); rec.Code != http.StatusNotFound {
		t.Fatalf("--standalone OpenCode pane: got %d, want 404", rec.Code)
	}

	// 2. Reject OpenCode permission with note -> routed to corrald with exact decision "reject" + message.
	rec := doPost(map[string]any{
		"request_id": "oc:perm:r1",
		"pane":       "w1:p1",
		"behavior":   "reject",
		"message":    "SECRET_REJECT_NOTE_DO_NOT_AUDIT",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("reject OpenCode permission: got %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// 3. Form validation: missing conditional required field (prodReason when env=="prod") -> 400.
	rec = doPost(map[string]any{
		"request_id": "oc:form:f1",
		"pane":       "w1:p1",
		"behavior":   "answer",
		"answer": map[string]any{
			"env":      "prod",
			"replicas": 3,
			"ratio":    0.5,
			"dryRun":   false,
			"tags":     []string{"fast", "custom-tag"},
		},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing conditional required field: got %d (%s), want 400", rec.Code, rec.Body.String())
	}

	// 4. Valid form answer (env=="staging" -> prodReason inactive, integer/number/boolean/multiselect+custom) -> 200.
	rec = doPost(map[string]any{
		"request_id": "oc:form:f1",
		"pane":       "w1:p1",
		"behavior":   "answer",
		"answer": map[string]any{
			"env":      "staging",
			"replicas": 3,
			"ratio":    0.5,
			"dryRun":   true,
			"tags":     []string{"fast", "SECRET_CUSTOM_TAG"},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid form answer: got %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// 5. External form field cannot be submitted via web -> 400.
	rec = doPost(map[string]any{
		"request_id": "oc:form:fext",
		"pane":       "w1:p1",
		"behavior":   "answer",
		"answer":     map[string]any{"oauth": true},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("external form answer must be rejected on web: got %d (%s), want 400", rec.Code, rec.Body.String())
	}

	// Verify corrald received both routed decisions with exact payloads.
	decideMu.Lock()
	if len(decideReqs) != 2 {
		t.Fatalf("expected 2 corrald PermissionDecide calls, got %d: %+v", len(decideReqs), decideReqs)
	}
	if decideReqs[0].ID != "oc:perm:r1" || decideReqs[0].Behavior != "reject" || decideReqs[0].Message != "SECRET_REJECT_NOTE_DO_NOT_AUDIT" {
		t.Fatalf("unexpected perm decide params: %+v", decideReqs[0])
	}
	if decideReqs[1].ID != "oc:form:f1" || decideReqs[1].Behavior != "answer" || !strings.Contains(string(decideReqs[1].Answer), `"replicas":3`) {
		t.Fatalf("unexpected form decide params: %+v", decideReqs[1])
	}
	decideMu.Unlock()

	// Verify audit entries recorded session.permission_answer without leaking sensitive content.
	allEntries, err := env.srv.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	var entries []*store.AuditEntry
	for _, e := range allEntries {
		if e.Action == "session.permission_answer" {
			entries = append(entries, e)
		}
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 session.permission_answer audit rows, got %d", len(entries))
	}
	for _, e := range entries {
		detail := string(e.Detail)
		if strings.Contains(detail, "SECRET_") {
			t.Fatalf("audit detail leaked sensitive content: %s", detail)
		}
		if !strings.Contains(detail, `"agent":"opencode"`) {
			t.Fatalf("audit detail missing agent=opencode: %s", detail)
		}
	}
}
