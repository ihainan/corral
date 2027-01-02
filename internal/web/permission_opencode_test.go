package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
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
	sess.SetPersistence(store.PersistHerdr)
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x62)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
	env.srv.verifyOCSessionLiveFn = func(context.Context, *term.Session, string, string) error { return nil }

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

func TestOpenCodePermissionStrictPaneIsolationAndRelease(t *testing.T) {
	var (
		relMu   sync.Mutex
		relReqs []proto.PermissionReleaseParams
	)
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPermissionRelease {
			var p proto.PermissionReleaseParams
			_ = json.Unmarshal(req.Params, &p)
			relMu.Lock()
			relReqs = append(relReqs, p)
			relMu.Unlock()
			resBytes, _ := json.Marshal(proto.PermissionReleaseResult{
				OK:         true,
				ID:         p.ID,
				ResolvedBy: proto.PermissionReasonToTerminal,
			})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})

	sess := env.sess
	sess.SetPersistence(store.PersistHerdr)
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x63)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
	env.srv.verifyOCSessionLiveFn = func(context.Context, *term.Session, string, string) error { return nil }

	stGood := env.srv.convos.get(convoStateKey(sess, "w1:p1"))
	stGood.agent = proto.PermissionAgentOpenCode
	stGood.sid = "ses_abc12345"
	stGood.ocService = true

	stErr := env.srv.convos.get(convoStateKey(sess, "w1:p2"))
	stErr.agent = proto.PermissionAgentOpenCode
	stErr.sid = "ses_abc12345"
	stErr.ocService = true
	stErr.reason = convoNotTold

	stSub := env.srv.convos.get(convoStateKey(sess, "w1:p3"))
	stSub.agent = proto.PermissionAgentOpenCode
	stSub.sid = "ses_abc12345"
	stSub.ocService = true
	stSub.sub = true

	refs := []gw.HostUserRef{{UserID: env.userID, HostID: env.hostID}}
	env.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "oc:form:fext-rel",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindForm,
		SessionID:   "ses_abc12345",
		ToolName:    "opencode_form",
		ToolInput:   json.RawMessage(`{"form_id":"fext-rel","title":"Sign in","fields":[{"key":"oauth","type":"external","url":"https://example.com/auth"}]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})

	// 1. Read path: missing pane, error-state convo, subagent convo, and non-pane persistence must NEVER see the card.
	var ansNoPane convoAnswer
	env.srv.attachConversationPermission(sess, "", stGood, &ansNoPane)
	if len(ansNoPane.PermissionRequests) != 0 {
		t.Fatalf("empty pane must not see OpenCode card on read, got %+v", ansNoPane.PermissionRequests)
	}
	var ansErr convoAnswer
	env.srv.attachConversationPermission(sess, "w1:p2", stErr, &ansErr)
	if len(ansErr.PermissionRequests) != 0 {
		t.Fatalf("error-state convo must not see OpenCode card on read, got %+v", ansErr.PermissionRequests)
	}
	var ansSub convoAnswer
	env.srv.attachConversationPermission(sess, "w1:p3", stSub, &ansSub)
	if len(ansSub.PermissionRequests) != 0 {
		t.Fatalf("subagent convo must not see OpenCode card on read, got %+v", ansSub.PermissionRequests)
	}
	plainSess := &term.Session{ID: "web-plain", OwnerID: env.userID, HostID: env.hostID, Persistence: "none"}
	var ansPlain convoAnswer
	env.srv.attachConversationPermission(plainSess, "w1:p1", stGood, &ansPlain)
	if len(ansPlain.PermissionRequests) != 0 {
		t.Fatalf("non-pane persistence must not see OpenCode card on read, got %+v", ansPlain.PermissionRequests)
	}

	doPost := func(path string, body map[string]any, handler func(http.ResponseWriter, *http.Request)) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", sess.ID)
		req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}

	// 2. Submit & Release with empty pane, unbound pane, error-state pane, or subagent pane -> 404.
	for _, badPane := range []string{"", "w1:p9", "w1:p2", "w1:p3"} {
		if rec := doPost("/api/sessions/"+sess.ID+"/conversation/permission", map[string]any{
			"request_id": "oc:form:fext-rel", "pane": badPane, "behavior": "cancel",
		}, env.srv.apiConversationPermission); rec.Code != http.StatusNotFound {
			t.Fatalf("submit with pane=%q: got %d, want 404", badPane, rec.Code)
		}
		if rec := doPost("/api/sessions/"+sess.ID+"/conversation/permission/release", map[string]any{
			"request_id": "oc:form:fext-rel", "pane": badPane,
		}, env.srv.apiConversationPermissionRelease); rec.Code != http.StatusNotFound {
			t.Fatalf("release with pane=%q: got %d, want 404", badPane, rec.Code)
		}
	}

	// 3. Valid Release on matching pane succeeds and calls corrald PermissionRelease.
	rec := doPost("/api/sessions/"+sess.ID+"/conversation/permission/release", map[string]any{
		"request_id": "oc:form:fext-rel", "pane": "w1:p1",
	}, env.srv.apiConversationPermissionRelease)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid release: got %d (%s), want 200", rec.Code, rec.Body.String())
	}
	relMu.Lock()
	if len(relReqs) != 1 || relReqs[0].ID != "oc:form:fext-rel" {
		t.Fatalf("expected 1 PermissionRelease call for oc:form:fext-rel, got %+v", relReqs)
	}
	relMu.Unlock()
	// Releasing again returns 409 already_resolved (resolved_by=to_terminal).
	rec2 := doPost("/api/sessions/"+sess.ID+"/conversation/permission/release", map[string]any{
		"request_id": "oc:form:fext-rel", "pane": "w1:p1",
	}, env.srv.apiConversationPermissionRelease)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("duplicate release: got %d (%s), want 409", rec2.Code, rec2.Body.String())
	}
}

func TestOpenCodePermissionStrictValidationExactIntAndNull(t *testing.T) {
	formReq := proto.PermissionRequestInfo{
		ID:        "oc:form:strict1",
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindForm,
		SessionID: "ses_abc12345",
		ToolName:  "opencode_form",
		ToolInput: json.RawMessage(`{
			"form_id":"strict1",
			"title":"Strict check",
			"fields":[
				{"key":"env","type":"string","required":true,"options":[{"value":"dev","label":"Dev"}]},
				{"key":"bigid","type":"integer","minimum":1,"maximum":9007199254740991},
				{"key":"tags","type":"multiselect","options":[{"value":"a","label":"A"},{"value":"b","label":"B"}]}
			]
		}`),
	}

	// 1. JS MAX_SAFE_INTEGER (2^53-1) is accepted and preserved verbatim without rounding.
	got, err := formatOpenCodePermissionDecision(formReq, permissionAnswerBody{
		RequestID: formReq.ID,
		Behavior:  proto.PermissionBehaviorAnswer,
		Answer:    json.RawMessage(`{"env":"dev","bigid":9007199254740991,"tags":["a"]}`),
	})
	if err != nil {
		t.Fatalf("expected valid max safe int answer, got error: %v", err)
	}
	if !strings.Contains(string(got.Answer), `"bigid":9007199254740991`) {
		t.Fatalf("safe integer was rounded or lost: %s", string(got.Answer))
	}

	badCases := []struct {
		name string
		body permissionAnswerBody
	}{
		{
			name: "int64 above JS MAX_SAFE_INTEGER (2^53)",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","bigid":9007199254740992}`)},
		},
		{
			name: "int64 above JS MAX_SAFE_INTEGER (2^53+1)",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","bigid":9007199254740993}`)},
		},
		{
			name: "int64 below JS MIN_SAFE_INTEGER",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","bigid":-9007199254740992}`)},
		},
		{
			name: "float near integer (1.0000000000000001)",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","bigid":1.0000000000000001}`)},
		},
		{
			name: "int64 overflow",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","bigid":99999999999999999999}`)},
		},
		{
			name: "string for integer",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","bigid":"5"}`)},
		},
		{
			name: "null field value",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","bigid":null}`)},
		},
		{
			name: "null element inside multiselect",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","tags":["a",null]}`)},
		},
		{
			name: "invalid multiselect option when custom=false",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","tags":["c"]}`)},
		},
		{
			name: "padded string option rejected",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":" dev "}`)},
		},
		{
			name: "unknown form field",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","extra":1}`)},
		},
		{
			name: "duplicate JSON key",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev","env":"dev"}`)},
		},
		{
			name: "extraneous form_values on OpenCode body",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev"}`), FormValues: map[string]any{"x": 1}},
		},
		{
			name: "extraneous message on form answer",
			body: permissionAnswerBody{Behavior: "answer", Answer: json.RawMessage(`{"env":"dev"}`), Message: "note"},
		},
		{
			name: "extraneous answer on form cancel",
			body: permissionAnswerBody{Behavior: "cancel", Answer: json.RawMessage(`{"env":"dev"}`)},
		},
	}
	for _, tc := range badCases {
		if _, err := formatOpenCodePermissionDecision(formReq, tc.body); err == nil {
			t.Errorf("case %q: expected validation error, got nil", tc.name)
		}
	}

	// Extraneous message on permission once/always must fail.
	permReq := proto.PermissionRequestInfo{
		ID:        "oc:perm:p1",
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindPermission,
		SessionID: "ses_abc12345",
		ToolName:  "shell",
	}
	if _, err := formatOpenCodePermissionDecision(permReq, permissionAnswerBody{Behavior: "once", Message: "extra"}); err == nil {
		t.Errorf("expected error for extraneous message on once")
	}
}

func TestOpenCodePermissionExpiredDisconnectedAndHostDeleteCleanup(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {})
	sess := env.sess
	sess.SetPersistence(store.PersistHerdr)
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.permHooks = permHookStore{
		signer: testPermVault(t, 0x64),
		nowFn:  func() time.Time { return now },
	}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)

	st := env.srv.convos.get(convoStateKey(sess, "w1:p1"))
	st.agent = proto.PermissionAgentOpenCode
	st.sid = "ses_abc12345"
	st.ocService = true

	refs := []gw.HostUserRef{{UserID: env.userID, HostID: env.hostID}}
	env.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "oc:perm:exp1",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   "ses_abc12345",
		ToolName:    "shell",
		CreatedAtMs: now.Add(-10 * time.Second).UnixMilli(),
		ExpiresAtMs: now.Add(-1 * time.Millisecond).UnixMilli(),
	})

	// 1. Expired request is hidden on read.
	var ansExp convoAnswer
	env.srv.attachConversationPermission(sess, "w1:p1", st, &ansExp)
	if len(ansExp.PermissionRequests) != 0 {
		t.Fatalf("expired OpenCode request must be hidden on read, got %+v", ansExp.PermissionRequests)
	}

	// 2. Submitting expired request returns 409 already_resolved (resolved_by=timeout).
	raw, _ := json.Marshal(map[string]any{"request_id": "oc:perm:exp1", "pane": "w1:p1", "behavior": "once"})
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/permission", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", sess.ID)
	req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
	rec := httptest.NewRecorder()
	env.srv.apiConversationPermission(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"timeout"`) {
		t.Fatalf("expired submit: got %d (%s), want 409 with timeout", rec.Code, rec.Body.String())
	}

	// 3. Disconnected request returns 409 already_resolved (resolved_by=disconnected) with OpenCode copy.
	env.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "oc:perm:disc1",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   "ses_abc12345",
		ToolName:    "shell",
		CreatedAtMs: now.UnixMilli(),
	})
	env.srv.onCorraldPermissionHostDisconnected(refs)
	raw2, _ := json.Marshal(map[string]any{"request_id": "oc:perm:disc1", "pane": "w1:p1", "behavior": "once"})
	req2 := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/permission", bytes.NewReader(raw2))
	req2.Header.Set("Content-Type", "application/json")
	req2.SetPathValue("id", sess.ID)
	req2 = req2.WithContext(context.WithValue(req2.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
	rec2 := httptest.NewRecorder()
	env.srv.apiConversationPermission(rec2, req2)
	if rec2.Code != http.StatusConflict || !strings.Contains(rec2.Body.String(), `"disconnected"`) || !strings.Contains(rec2.Body.String(), "OpenCode disconnected") {
		t.Fatalf("disconnected submit: got %d (%s), want 409 with OpenCode disconnected", rec2.Code, rec2.Body.String())
	}

	// 4. Host delete cleanup clears permHooks and ocContested for that host only.
	otherHostID := env.hostID + 99
	env.srv.permHooks.upsertRequestTracked(env.userID, otherHostID, proto.PermissionRequestInfo{
		ID:          "oc:perm:other",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   "ses_abc12345",
		ToolName:    "shell",
		CreatedAtMs: now.UnixMilli(),
	}, permLaunchTarget{})
	env.srv.ocContested.note(fmt.Sprintf("%d\x00/w", env.hostID), true)
	env.srv.ocContested.note(fmt.Sprintf("%d\x00/w", otherHostID), true)

	env.srv.permHooks.forgetHost(env.userID, env.hostID)
	env.srv.ocContested.forgetHost(env.hostID)

	if _, ok := env.srv.permHooks.lookup(env.userID, env.hostID, "oc:perm:disc1"); ok {
		t.Fatalf("expected deleted host permHooks bucket to be removed")
	}
	if _, ok := env.srv.permHooks.lookup(env.userID, otherHostID, "oc:perm:other"); !ok {
		t.Fatalf("expected other host permHooks bucket to remain intact")
	}
	env.srv.ocContested.mu.Lock()
	_, deletedExists := env.srv.ocContested.m[fmt.Sprintf("%d\x00/w", env.hostID)]
	_, otherExists := env.srv.ocContested.m[fmt.Sprintf("%d\x00/w", otherHostID)]
	env.srv.ocContested.mu.Unlock()
	if deletedExists || !otherExists {
		t.Fatalf("ocContested.forgetHost mismatch: deletedExists=%v otherExists=%v", deletedExists, otherExists)
	}
}

func TestOpenCodePermissionMovedTmuxPaneBlocked(t *testing.T) {
	const ocSID = "ses_c1moved01"

	h := newHarness(t)
	admin := h.admin()
	sshSrv := h.sshServer(t.TempDir())

	var moved atomic.Bool
	var checkFail atomic.Bool

	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case cmd == tmuxResolveSessionIDCommand("dev"):
			return sshExecReply("$0 504 /tmp/tmux-1000/default\n", 0)
		case strings.Contains(cmd, "corral 'tmux_all'"):
			sessForPane1 := "$0\x1fdev"
			if moved.Load() {
				sessForPane1 = "$1\x1fother"
			}
			row0 := "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fbash\x1f/w\x1f1\x1f0\x1f0\x1fmain"
			row1 := "/tmp/tmux-1000/default\x1f504\x1f" + sessForPane1 + "\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%1\x1f1\x1f101\x1f/dev/pts/1\x1fopencode\x1f/w\x1f0\x1f0\x1f0\x1fOC | work"
			out := fmt.Sprintf("tmuxpanes=%s\n%s\x00hostnow=%d\x00", row0, row1, time.Now().Unix())
			return sshExecReply(out, 0)
		case strings.Contains(cmd, "#{pid} #{session_id} #{pane_id} #{pane_tty} #{pane_title}"):
			if checkFail.Load() {
				return sshExecReply("ssh error\n", 1)
			}
			if moved.Load() {
				return sshExecReply("paneother=1\x00", 0)
			}
			return sshExecReply("tmux=%1 504 /dev/pts/1 OC | work\x00panetty=/dev/pts/1\x00panetitle=OC | work\x00", 0)
		case strings.Contains(cmd, "python3 -c"):
			return sshExecReply("{\"k\":\"cur\",\"u\":1000}\n", 0)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "tmux", "tmux_session": "dev",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hostID := int64(hr.json()["id"].(float64))

	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)
	adminID := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	sess, err := h.srv.terms.Get(adminID, sessID)
	if err != nil {
		t.Fatal(err)
	}

	// Wait for tmuxWatch to hold a fresh snapshot (tmuxCacheHit) for pane %1.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL); state == tmuxCacheHit {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for fresh tmuxWatch snapshot")
		}
		time.Sleep(15 * time.Millisecond)
	}

	h.srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: adminID, HostID: hostID}}, proto.PermissionRequestInfo{
		ID:          "oc-c1-moved",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   ocSID,
		ToolName:    "shell",
		ToolInput:   json.RawMessage(`{"request_id":"r1","action":"shell","resources":["ls"]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})

	seedFreshCache := func() {
		st := h.srv.convos.get(convoStateKey(sess, "%1"))
		st.mu.Lock()
		st.agent = proto.PermissionAgentOpenCode
		st.sid = ocSID
		st.ocService = true
		st.reason = ""
		st.pane = "%1"
		st.log = "/home/alice/.local/share/opencode/opencode.db"
		st.located = time.Now()
		st.bind = &convoBind{Pane: "%1", PID: 201, Start: 999, Session: ocSID, Agent: proto.PermissionAgentOpenCode}
		st.mu.Unlock()
		h.srv.tmuxWatch.mu.Lock()
		if w := h.srv.tmuxWatch.sessToHost[sessID]; w != nil {
			w.mu.Lock()
			w.lastSnapAt = time.Now()
			w.lastSnapBegan = time.Now()
			w.mu.Unlock()
		}
		h.srv.tmuxWatch.mu.Unlock()
		if _, _, _, stCache := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL); stCache != tmuxCacheHit {
			t.Fatalf("expected fresh tmuxCacheHit before check, got %v", stCache)
		}
	}

	// Move pane %1 to session $1 while tmuxWatch snapshot is still fresh.
	moved.Store(true)

	// 1. Submit after pane move -> 409 already_resolved (resolved_by=closed).
	seedFreshCache()
	rSub := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission", map[string]any{
		"request_id": "oc-c1-moved", "pane": "%1", "behavior": "once",
	})
	mustStatus(t, rSub, http.StatusConflict, "submit after pane move")
	jSub := rSub.json()
	extraSub, _ := jSub["extra"].(map[string]any)
	if jSub["error"] != "already_resolved" || extraSub["resolved_by"] != proto.PermissionReasonClosed {
		t.Fatalf("submit after pane move: want already_resolved/closed, got %+v", jSub)
	}

	// 2. Release after pane move -> 409 already_resolved (resolved_by=closed).
	seedFreshCache()
	rRel := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission/release", map[string]any{
		"request_id": "oc-c1-moved", "pane": "%1",
	})
	mustStatus(t, rRel, http.StatusConflict, "release after pane move")
	jRel := rRel.json()
	extraRel, _ := jRel["extra"].(map[string]any)
	if jRel["error"] != "already_resolved" || extraRel["resolved_by"] != proto.PermissionReasonClosed {
		t.Fatalf("release after pane move: want already_resolved/closed, got %+v", jRel)
	}

	// 3. Read after pane move must NOT leak the OpenCode card or return 500.
	seedFreshCache()
	rRead := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251", sessID), nil)
	if rRead.Status == http.StatusInternalServerError {
		t.Fatalf("read after pane move must not return 500: %s", rRead.Body)
	}
	if rRead.Status == http.StatusOK {
		if reqs, _ := rRead.json()["permission_requests"].([]any); len(reqs) != 0 {
			t.Fatalf("read after pane move leaked OpenCode card: %s", rRead.Body)
		}
	} else if rRead.Status != http.StatusForbidden && rRead.Status != http.StatusConflict {
		t.Fatalf("unexpected read status after pane move: %d %s", rRead.Status, rRead.Body)
	}

	// 4. Verification failure: submit/release -> 409 already_resolved; read hides card without 500.
	moved.Store(false)
	checkFail.Store(true)
	seedFreshCache()
	rSubFail := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission", map[string]any{
		"request_id": "oc-c1-moved", "pane": "%1", "behavior": "once",
	})
	mustStatus(t, rSubFail, http.StatusConflict, "submit when live check fails")
	seedFreshCache()
	rRelFail := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission/release", map[string]any{
		"request_id": "oc-c1-moved", "pane": "%1",
	})
	mustStatus(t, rRelFail, http.StatusConflict, "release when live check fails")
	seedFreshCache()
	rReadFail := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251", sessID), nil)
	if rReadFail.Status == http.StatusInternalServerError {
		t.Fatalf("read when live check fails must not return 500: %s", rReadFail.Body)
	}
	if rReadFail.Status == http.StatusOK {
		if reqs, _ := rReadFail.json()["permission_requests"].([]any); len(reqs) != 0 {
			t.Fatalf("read when live check fails leaked OpenCode card: %s", rReadFail.Body)
		}
	}
}

func TestOpenCodePermissionLiveSessionSwitchBlockedTmuxAndHerdr(t *testing.T) {
	const (
		oldSID = "ses_old00001"
		newSID = "ses_new00002"
	)

	t.Run("tmux", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		sshSrv := h.sshServer(t.TempDir())

		var switched atomic.Bool
		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			curTitle := "OC | old"
			if switched.Load() {
				curTitle = "OC | new"
			}
			switch {
			case cmd == tmuxResolveSessionIDCommand("dev"):
				return sshExecReply("$0 504 /tmp/tmux-1000/default\n", 0)
			case strings.Contains(cmd, "corral 'tmux_all'"):
				row0 := "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fbash\x1f/w\x1f1\x1f0\x1f0\x1fmain\x1fbash"
				row1 := "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%1\x1f1\x1f101\x1f/dev/pts/1\x1fopencode\x1f/w\x1f0\x1f0\x1f0\x1fmain\x1f" + curTitle
				out := fmt.Sprintf("tmuxpanes=%s\n%s\x00hostnow=%d\x00", row0, row1, time.Now().Unix())
				return sshExecReply(out, 0)
			case strings.Contains(cmd, "#{pid} #{session_id} #{pane_id} #{pane_tty} #{pane_title}"):
				return sshExecReply("tmux=%1 504 /dev/pts/1 "+curTitle+"\x00panetty=/dev/pts/1\x00panetitle="+curTitle+"\x00", 0)
			case strings.Contains(cmd, "corral 'tmux'"):
				rec := convoRec(
					"pid=201", "start=999", "fg=1", "procstart=999",
					"sid="+convoNoSession, "agent=opencode", "via=service",
					"cwd=/w", "log=/home/alice/.local/share/opencode/opencode.db",
					"TMUX=/tmp/tmux-1000/default,504,0", "TMUX_PANE=%1", "tty=/dev/pts/1",
				)
				out := "tmux=%1 504 /dev/pts/1 " + curTitle + "\x00panetty=/dev/pts/1\x00panetitle=" + curTitle + "\x00" + rec
				return sshExecReply(out, 0)
			case strings.Contains(cmd, "python3 -c") && strings.Contains(cmd, "'find_title'"):
				if strings.Contains(cmd, "'new'") {
					return sshExecReply(`{"k":"sid","id":"`+newSID+`"}`+"\n", 0)
				}
				return sshExecReply(`{"k":"sid","id":"`+oldSID+`"}`+"\n", 0)
			case strings.Contains(cmd, "python3 -c"):
				return sshExecReply(`{"k":"cur","u":1000}`+"\n", 0)
			}
			return nil
		})

		hr := admin.do("POST", "/api/hosts", map[string]any{
			"name": "box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass",
			"persistence": "tmux", "tmux_session": "dev",
		})
		mustStatus(t, hr, http.StatusCreated, "create host")
		hostID := int64(hr.json()["id"].(float64))

		sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
		mustStatus(t, sr, http.StatusCreated, "open session")
		sessID := sr.json()["id"].(string)
		adminID := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

		sess, err := h.srv.terms.Get(adminID, sessID)
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, "tmuxWatch snapshot", func() bool {
			_, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL)
			return state == tmuxCacheHit
		})

		h.srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: adminID, HostID: hostID}}, proto.PermissionRequestInfo{
			ID:          "oc:perm:tmux-live",
			AgentKind:   proto.PermissionAgentOpenCode,
			Kind:        proto.PermissionKindPermission,
			SessionID:   oldSID,
			ToolName:    "shell",
			ToolInput:   json.RawMessage(`{"request_id":"r1","action":"shell","resources":["ls"]}`),
			CreatedAtMs: time.Now().UnixMilli(),
		})

		seedStaleCache := func() {
			st := h.srv.convos.get(convoStateKey(sess, "%1"))
			st.mu.Lock()
			st.agent = proto.PermissionAgentOpenCode
			st.sid = oldSID
			st.ocService = true
			st.reason = ""
			st.pane = "%1"
			st.log = "/home/alice/.local/share/opencode/opencode.db"
			st.parser = convo.NewOpenCode()
			st.size = 0
			st.located = time.Now()
			st.relocAfter.Store(0)
			st.bind = &convoBind{Pane: "%1", PID: 201, Start: 999, Session: oldSID, Agent: proto.PermissionAgentOpenCode}
			st.mu.Unlock()
		}

		// Before switch: live check matches oldSID and Read returns the card.
		seedStaleCache()
		if err := h.srv.verifyOpenCodeSessionLive(context.Background(), sess, "%1", oldSID); err != nil {
			t.Fatalf("expected matching tmux live verification, got: %v", err)
		}
		rReadOK := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251", sessID), nil)
		mustStatus(t, rReadOK, http.StatusOK, "read before switch")
		if reqs, _ := rReadOK.json()["permission_requests"].([]any); len(reqs) != 1 {
			t.Fatalf("expected 1 OpenCode card before switch, got %s", rReadOK.Body)
		}

		// Now switch the OpenCode session inside the SAME tmux pane while cache still says oldSID.
		switched.Store(true)

		// 1. Read must hide the card (live check sees newSID != oldSID).
		seedStaleCache()
		rReadSwitched := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251", sessID), nil)
		mustStatus(t, rReadSwitched, http.StatusOK, "read after switch")
		if reqs, _ := rReadSwitched.json()["permission_requests"].([]any); len(reqs) != 0 {
			t.Fatalf("read after OpenCode session switch leaked card: %s", rReadSwitched.Body)
		}

		// 2. Submit must fail closed with 409 already_resolved/closed.
		seedStaleCache()
		rSub := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission", map[string]any{
			"request_id": "oc:perm:tmux-live", "pane": "%1", "behavior": "once",
		})
		mustStatus(t, rSub, http.StatusConflict, "submit after switch")
		if extra, _ := rSub.json()["extra"].(map[string]any); extra["resolved_by"] != proto.PermissionReasonClosed {
			t.Fatalf("submit after switch: want closed, got %s", rSub.Body)
		}

		// 3. Release must fail closed with 409 already_resolved/closed.
		seedStaleCache()
		rRel := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission/release", map[string]any{
			"request_id": "oc:perm:tmux-live", "pane": "%1",
		})
		mustStatus(t, rRel, http.StatusConflict, "release after switch")
		if extra, _ := rRel.json()["extra"].(map[string]any); extra["resolved_by"] != proto.PermissionReasonClosed {
			t.Fatalf("release after switch: want closed, got %s", rRel.Body)
		}
	})

	t.Run("herdr", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		setHerdrTitle := func(title string) {
			pane := map[string]any{
				"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1",
				"agent": "opencode", "agent_status": "idle", "cwd": "/w", "terminal_title_stripped": title,
			}
			hd.setSnapshot([]any{pane}, []any{pane})
		}
		setHerdrTitle("OC | old")

		sessID := herdrExecEnv(t, h, admin, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
			switch {
			case strings.Contains(cmd, "corral 'herdr'"):
				rec := convoRec(
					"pid=201", "start=999", "fg=1", "procstart=999",
					"sid="+convoNoSession, "anc=50:zsh,40:herdr,", "agent=opencode", "via=service",
					"cwd=/w", "log=/home/alice/.local/share/opencode/opencode.db",
					"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hd.path,
				)
				return sshExecReply(rec, 0)
			case strings.Contains(cmd, "python3 -c") && strings.Contains(cmd, "'find_title'"):
				if strings.Contains(cmd, "'new'") {
					return sshExecReply(`{"k":"sid","id":"`+newSID+`"}`+"\n", 0)
				}
				return sshExecReply(`{"k":"sid","id":"`+oldSID+`"}`+"\n", 0)
			case strings.Contains(cmd, "python3 -c"):
				return sshExecReply(`{"k":"cur","u":1000}`+"\n", 0)
			}
			return nil
		})
		adminID := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		sess, err := h.srv.terms.Get(adminID, sessID)
		if err != nil {
			t.Fatal(err)
		}

		h.srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: adminID, HostID: sess.HostID}}, proto.PermissionRequestInfo{
			ID:          "oc:perm:herdr-live",
			AgentKind:   proto.PermissionAgentOpenCode,
			Kind:        proto.PermissionKindPermission,
			SessionID:   oldSID,
			ToolName:    "shell",
			ToolInput:   json.RawMessage(`{"request_id":"r1","action":"shell","resources":["ls"]}`),
			CreatedAtMs: time.Now().UnixMilli(),
		})

		seedStaleCache := func() {
			st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
			st.mu.Lock()
			st.agent = proto.PermissionAgentOpenCode
			st.sid = oldSID
			st.ocService = true
			st.reason = ""
			st.pane = "w1:p1"
			st.log = "/home/alice/.local/share/opencode/opencode.db"
			st.parser = convo.NewOpenCode()
			st.size = 0
			st.located = time.Now()
			st.relocAfter.Store(0)
			st.bind = &convoBind{Pane: "w1:p1", PID: 201, Start: 999, Session: oldSID, Agent: proto.PermissionAgentOpenCode}
			st.mu.Unlock()
		}

		// Before switch: live check matches oldSID and Read returns the card.
		seedStaleCache()
		if err := h.srv.verifyOpenCodeSessionLive(context.Background(), sess, "w1:p1", oldSID); err != nil {
			t.Fatalf("expected matching herdr live verification, got: %v", err)
		}
		rReadOK := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=w1:p1", sessID), nil)
		mustStatus(t, rReadOK, http.StatusOK, "herdr read before switch")
		if reqs, _ := rReadOK.json()["permission_requests"].([]any); len(reqs) != 1 {
			t.Fatalf("expected 1 OpenCode card before herdr switch, got %s", rReadOK.Body)
		}

		// Switch OpenCode session inside the SAME herdr pane while cache still holds oldSID.
		setHerdrTitle("OC | new")

		// 1. Read must hide the card.
		seedStaleCache()
		rReadSwitched := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=w1:p1", sessID), nil)
		mustStatus(t, rReadSwitched, http.StatusOK, "herdr read after switch")
		if reqs, _ := rReadSwitched.json()["permission_requests"].([]any); len(reqs) != 0 {
			t.Fatalf("herdr read after OpenCode session switch leaked card: %s", rReadSwitched.Body)
		}

		// 2. Submit must fail closed with 409 already_resolved/closed.
		seedStaleCache()
		rSub := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission", map[string]any{
			"request_id": "oc:perm:herdr-live", "pane": "w1:p1", "behavior": "once",
		})
		mustStatus(t, rSub, http.StatusConflict, "herdr submit after switch")
		if extra, _ := rSub.json()["extra"].(map[string]any); extra["resolved_by"] != proto.PermissionReasonClosed {
			t.Fatalf("herdr submit after switch: want closed, got %s", rSub.Body)
		}

		// 3. Release must fail closed with 409 already_resolved/closed.
		seedStaleCache()
		rRel := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission/release", map[string]any{
			"request_id": "oc:perm:herdr-live", "pane": "w1:p1",
		})
		mustStatus(t, rRel, http.StatusConflict, "herdr release after switch")
		if extra, _ := rRel.json()["extra"].(map[string]any); extra["resolved_by"] != proto.PermissionReasonClosed {
			t.Fatalf("herdr release after switch: want closed, got %s", rRel.Body)
		}
	})
}

func TestOpenCodePermissionScopeGatedEventsSyncAndRead(t *testing.T) {
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {})
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x65)}
	env.srv.verifyOCSessionLiveFn = func(context.Context, *term.Session, string, string) error { return nil }
	env.sess.SetPersistence(store.PersistHerdr)

	// Downgrade consented manifest in store so host lacks reads:opencode-service & egress:opencode-local.
	oldManifest := proto.DefaultManifest()
	var reads []string
	for _, r := range oldManifest.Reads {
		if r != proto.ReadOpenCodeService {
			reads = append(reads, r)
		}
	}
	var egress []string
	for _, e := range oldManifest.Egress {
		if e != proto.EgressOpenCodeLocal {
			egress = append(egress, e)
		}
	}
	oldManifest.Reads = reads
	oldManifest.Egress = egress
	oldBytes, _ := proto.MarshalManifest(oldManifest)
	ch, err := env.srv.store.CorraldHostByID(context.Background(), env.hostID)
	if err != nil {
		t.Fatal(err)
	}
	ch.ManifestJSON = string(oldBytes)
	if err := env.srv.store.UpsertCorraldHost(context.Background(), ch); err != nil {
		t.Fatal(err)
	}

	if env.srv.openCodePermissionAllowed(env.userID, env.hostID) {
		t.Fatal("expected unconsented host to fail openCodePermissionAllowed")
	}

	refs := []gw.HostUserRef{{UserID: env.userID, HostID: env.hostID}}
	ocReq := proto.PermissionRequestInfo{
		ID:          "oc:perm:scope-blocked",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   "ses_scope001",
		ToolName:    "shell",
		ToolInput:   json.RawMessage(`{"request_id":"r1","action":"shell","resources":["ls"]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	}

	// 1. onCorraldPermissionRequest drops OpenCode card when scope is unconsented.
	env.srv.onCorraldPermissionRequest(refs, ocReq)
	if _, ok := env.srv.permHooks.lookup(env.userID, env.hostID, ocReq.ID); ok {
		t.Fatal("unconsented host stored OpenCode request via onCorraldPermissionRequest")
	}

	// 2. onCorraldPermissionSync strips OpenCode cards when scope is unconsented.
	env.srv.onCorraldPermissionSync(refs, []proto.PermissionRequestInfo{ocReq}, env.srv.permHooks.currentSeq())
	if _, ok := env.srv.permHooks.lookup(env.userID, env.hostID, ocReq.ID); ok {
		t.Fatal("unconsented host stored OpenCode request via onCorraldPermissionSync")
	}

	// 3. Even if an OpenCode request was already in permHooks before scope revocation,
	//    attachConversationPermission and authorizeOpenCodePermission must refuse it.
	env.srv.permHooks.upsertRequestTracked(env.userID, env.hostID, ocReq, permLaunchTarget{})
	st := env.srv.convos.get(convoStateKey(env.sess, "w1:p1"))
	st.agent = proto.PermissionAgentOpenCode
	st.sid = "ses_scope001"
	st.ocService = true
	var ans convoAnswer
	env.srv.attachConversationPermission(env.sess, "w1:p1", st, &ans)
	if len(ans.PermissionRequests) != 0 {
		t.Fatalf("read path leaked OpenCode card after scope revocation: %+v", ans.PermissionRequests)
	}
	if env.srv.authorizeOpenCodePermission(env.sess, "w1:p1", ocReq) {
		t.Fatal("authorizeOpenCodePermission allowed unconsented host")
	}
}

func TestOpenCodeWakeDoesNotBlockOnBusyPaneLock(t *testing.T) {
	cs := &convoStates{}
	stBusy := cs.get("s1\x00%1")
	stBusy.agent = proto.PermissionAgentOpenCode
	stBusy.sid = "ses_busy0001"
	stBusy.ocService = true

	stFree := cs.get("s1\x00%2")
	stFree.agent = proto.PermissionAgentOpenCode
	stFree.sid = "ses_busy0001"
	stFree.ocService = true

	// Simulate an in-flight RPC/SSH read holding stBusy.mu.
	stBusy.mu.Lock()
	defer stBusy.mu.Unlock()

	done := make(chan struct{})
	var exact []openCodePaneMatch
	var busy []openCodePaneCandidate
	go func() {
		exact, _, busy = cs.openCodePanesForSession(map[string]bool{"s1": true}, "ses_busy0001")
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("openCodePanesForSession blocked on busy pane st.mu")
	}
	if len(exact) != 1 || exact[0].pane != "%2" {
		t.Fatalf("exact = %+v, want [%%2]", exact)
	}
	if len(busy) != 1 || busy[0].pane != "%1" {
		t.Fatalf("busy = %+v, want [%%1]", busy)
	}
}

func TestOpenCodeTmuxConversationReadNudgesBridgeLocate(t *testing.T) {
	var locateCalls atomic.Int32
	var lastOnly atomic.Value
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodAgentLocate {
			var p proto.AgentLocateParams
			_ = json.Unmarshal(req.Params, &p)
			lastOnly.Store(p.Only)
			locateCalls.Add(1)
			resBytes, _ := json.Marshal(proto.AgentLocateResult{})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x66)}
	env.sess.SetPersistence("tmux")

	st := &convoState{
		agent:     proto.PermissionAgentOpenCode,
		sid:       "ses_nudge001",
		ocService: true,
	}
	var ans convoAnswer
	env.srv.attachConversationPermission(env.sess, "%1", st, &ans)

	deadline := time.Now().Add(2 * time.Second)
	for locateCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if got := locateCalls.Load(); got != 1 {
		t.Fatalf("expected 1 throttled agent.locate nudge, got %d", got)
	}
	if gotOnly, _ := lastOnly.Load().(string); gotOnly != "opencode" {
		t.Fatalf("agent.locate Only = %q, want opencode", gotOnly)
	}

	// Second immediate read must be throttled and not spam corrald.
	var ans2 convoAnswer
	env.srv.attachConversationPermission(env.sess, "%1", st, &ans2)
	time.Sleep(60 * time.Millisecond)
	if got := locateCalls.Load(); got != 1 {
		t.Fatalf("expected second immediate nudge to be throttled, got %d calls", got)
	}
}

func TestPermissionHookStoreDeletedHostIgnoresLateSyncAndEvents(t *testing.T) {
	var store permHookStore
	req1 := proto.PermissionRequestInfo{
		ID:          "oc:perm:del1",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   "ses_del0001",
		ToolName:    "shell",
		CreatedAtMs: time.Now().UnixMilli(),
	}
	syncSeqBeforeDelete := store.currentSeq()
	store.upsertRequestTracked(10, 200, req1, permLaunchTarget{})
	if _, ok := store.lookup(10, 200, req1.ID); !ok {
		t.Fatal("expected request before host delete")
	}

	store.forgetHost(10, 200)
	if _, ok := store.lookup(10, 200, req1.ID); ok {
		t.Fatal("expected request removed on host delete")
	}

	// Late in-flight permission.list sync from before delete must NOT recreate bucket.
	store.syncHost(10, 200, []resolvedLaunchReq{{req: req1}}, syncSeqBeforeDelete)
	if _, ok := store.lookup(10, 200, req1.ID); ok {
		t.Fatal("late syncHost resurrected deleted host bucket")
	}

	// Late permission.request event after host delete must NOT recreate bucket.
	store.upsertRequestTracked(10, 200, req1, permLaunchTarget{})
	if _, ok := store.lookup(10, 200, req1.ID); ok {
		t.Fatal("late upsertRequestTracked resurrected deleted host bucket")
	}
}

func TestOpenCodeFormDecimalWhenConditionExactMatch(t *testing.T) {
	formReq := proto.PermissionRequestInfo{
		ID:        "oc:form:dec1",
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindForm,
		SessionID: "ses_dec0001",
		ToolName:  "opencode_form",
		ToolInput: json.RawMessage(`{
			"form_id":"dec1",
			"title":"Decimal when",
			"fields":[
				{"key":"rate","type":"number","required":true},
				{"key":"note","type":"string","required":true,"when":[{"key":"rate","op":"eq","value":0.1}]}
			]
		}`),
	}

	// 1. rate=0.1 activates required note; omitting note must fail validation.
	if _, err := formatOpenCodePermissionDecision(formReq, permissionAnswerBody{
		RequestID: formReq.ID,
		Behavior:  proto.PermissionBehaviorAnswer,
		Answer:    json.RawMessage(`{"rate":0.1}`),
	}); err == nil {
		t.Fatal("expected missing conditional required field note when rate=0.1 to fail")
	}

	// 2. rate=0.10 with note provided must pass validation (exact decimal equality with 0.1).
	got, err := formatOpenCodePermissionDecision(formReq, permissionAnswerBody{
		RequestID: formReq.ID,
		Behavior:  proto.PermissionBehaviorAnswer,
		Answer:    json.RawMessage(`{"rate":0.10,"note":"ten percent"}`),
	})
	if err != nil {
		t.Fatalf("expected decimal when match to succeed, got: %v", err)
	}
	if !strings.Contains(string(got.Answer), `"note":"ten percent"`) {
		t.Fatalf("unexpected formatted answer: %s", string(got.Answer))
	}
}

func TestOpenCodePermissionAlwaysRequiresNonEmptySave(t *testing.T) {
	noSaveReq := proto.PermissionRequestInfo{
		ID:        "oc:perm:nosave",
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindPermission,
		SessionID: "ses_save001",
		ToolName:  "shell",
		ToolInput: json.RawMessage(`{"request_id":"r1","action":"shell","resources":["ls"]}`),
	}
	emptySaveReq := proto.PermissionRequestInfo{
		ID:        "oc:perm:emptysave",
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindPermission,
		SessionID: "ses_save001",
		ToolName:  "shell",
		ToolInput: json.RawMessage(`{"request_id":"r2","action":"shell","resources":["ls"],"save":["","  "]}`),
	}
	withSaveReq := proto.PermissionRequestInfo{
		ID:        "oc:perm:withsave",
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      proto.PermissionKindPermission,
		SessionID: "ses_save001",
		ToolName:  "shell",
		ToolInput: json.RawMessage(`{"request_id":"r3","action":"shell","resources":["ls"],"save":["ls *"]}`),
	}

	if _, err := formatOpenCodePermissionDecision(noSaveReq, permissionAnswerBody{Behavior: proto.PermissionBehaviorAlways}); err == nil {
		t.Fatal("expected always without save to be rejected")
	}
	if _, err := formatOpenCodePermissionDecision(emptySaveReq, permissionAnswerBody{Behavior: proto.PermissionBehaviorAlways}); err == nil {
		t.Fatal("expected always with empty/whitespace save to be rejected")
	}
	if _, err := formatOpenCodePermissionDecision(noSaveReq, permissionAnswerBody{Behavior: proto.PermissionBehaviorOnce}); err != nil {
		t.Fatalf("expected once without save to succeed, got: %v", err)
	}
	if _, err := formatOpenCodePermissionDecision(withSaveReq, permissionAnswerBody{Behavior: proto.PermissionBehaviorAlways}); err != nil {
		t.Fatalf("expected always with non-empty save to succeed, got: %v", err)
	}
}
