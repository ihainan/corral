package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

type fakeAgySwitchDriver struct {
	mu       sync.Mutex
	onEvent  func(agySwitchDriverEvent)
	onCode   func(code string)
	onPlan   func(index int)
	codes    []string
	plans    []int
	closed   atomic.Bool
	closeCnt atomic.Int32
}

func (f *fakeAgySwitchDriver) SendCode(code string) error {
	if f.closed.Load() {
		return errors.New("driver closed")
	}
	f.mu.Lock()
	f.codes = append(f.codes, code)
	cb := f.onCode
	f.mu.Unlock()
	if cb != nil {
		go cb(code)
	}
	return nil
}

func (f *fakeAgySwitchDriver) SendPlan(index int) error {
	if f.closed.Load() {
		return errors.New("driver closed")
	}
	f.mu.Lock()
	f.plans = append(f.plans, index)
	cb := f.onPlan
	f.mu.Unlock()
	if cb != nil {
		go cb(index)
	}
	return nil
}

func (f *fakeAgySwitchDriver) Close() error {
	f.closed.Store(true)
	f.closeCnt.Add(1)
	return nil
}

func TestAgySwitchValidateAuthURLAndCode(t *testing.T) {
	goodURLs := []string{
		"https://accounts.google.com/o/oauth2/v2/auth?client_id=abc&redirect_uri=http%3A%2F%2Flocalhost%3A8080",
		"https://oauth.google.com/v1/login?state=123",
		"https://ACCOUNTS.GOOGLE.COM/signin",
	}
	for _, u := range goodURLs {
		if got, err := validateAgySwitchAuthURL(u); err != nil || got != u {
			t.Errorf("expected valid URL %q, got err=%v", u, err)
		}
	}

	badURLs := []string{
		"",
		"http://accounts.google.com/o/oauth2/v2/auth",
		"javascript:alert(1)",
		"https://evil.example.com/o/oauth2/v2/auth",
		"https://accounts.google.com.evil.com/auth",
		"https://notgoogle.com/auth",
		"https://.google.com/auth",
		"https://attacker@accounts.google.com/auth",
		"https://accounts.google.com/auth?a=1 b=2",
		"https://accounts.google.com/auth\nLocation: evil",
		"https://accounts.google.com/auth\x00x",
		"https://accounts.google.com/" + strings.Repeat("a", agySwitchMaxURLLen),
	}
	for _, u := range badURLs {
		if _, err := validateAgySwitchAuthURL(u); err == nil {
			t.Errorf("expected invalid URL %q to be rejected", u)
		}
	}

	if got, ok := validateAgySwitchCode("  4/0A-code-123  "); !ok || got != "4/0A-code-123" {
		t.Fatalf("expected trimmed single-line code valid, got ok=%v got=%q", ok, got)
	}
	for _, bad := range []string{"", "   ", "abc\ndef", "abc\rdef", "abc\x00def", strings.Repeat("x", agySwitchMaxCodeLen+1)} {
		if _, ok := validateAgySwitchCode(bad); ok {
			t.Errorf("expected bad code %q to be rejected", bad)
		}
	}
}

func TestAgySwitchPreviewStartSubmitAndSecretRedaction(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	srv := h.sshServer(t.TempDir())
	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "switch-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	hostPath := fmt.Sprintf("/api/hosts/%d", hostID)

	// Offline host returns 409 host_offline for preview and start.
	rOff := alice.do("GET", hostPath+"/agy-switch/preview", nil)
	mustStatus(t, rOff, http.StatusConflict, "offline preview")
	if rOff.code() != "host_offline" {
		t.Fatalf("expected host_offline, got %q", rOff.code())
	}

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)
	sess, err := h.terms.Get(aliceUser.ID, sessID)
	if err != nil {
		t.Fatal(err)
	}

	const (
		sidAliceIdle = "11111111-1111-4111-8111-111111111111"
		sidAliceBusy = "22222222-2222-4222-8222-222222222222"
		sidUnknown   = "33333333-3333-4333-8333-333333333333"
	)

	// Publish herdr meta with 3 open agy panes (idle confirmed, busy confirmed, unknown).
	metaBytes, _ := json.Marshal(herdrSummary{
		T: "herdr",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "work",
			Agents: []herdrAgent{
				{PaneID: "w1:p1", Agent: "agy", Status: "idle", Title: "Idle Task", Cwd: "/repo/a", Session: sidAliceIdle},
				{PaneID: "w1:p2", Agent: "agy", Status: "working", Title: "Busy Task", Cwd: "/repo/b", Session: sidAliceBusy},
				{PaneID: "w1:p3", Agent: "agy", Status: "idle", Title: "Cold Start Task", Cwd: "/repo/c", Session: sidUnknown},
			},
		}},
	})
	sess.PublishMeta(metaBytes)

	// Seed multi-account host history (switched carol -> alice) so sidUnknown (started before switch)
	// legitimately resolves as "unknown", while sidAliceIdle & sidAliceBusy are confirmed Alice.
	nowUnix := time.Now().Unix()
	h.store.SetClock(func() time.Time { return time.Unix(nowUnix, 0) })
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "carol@example.com", false, "sig-carol")
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "alice@example.com", false, "sig-alice")
	_ = h.store.UpsertAgySessionAccount(context.Background(), store.AgySessionAccount{
		OwnerID: aliceUser.ID, HostID: hostID, SID: sidAliceIdle, AuthPID: 1001, StartTicks: 10, AccountEmail: "alice@example.com", State: "confirmed", UpdatedAt: nowUnix,
	})
	_ = h.store.UpsertAgySessionAccount(context.Background(), store.AgySessionAccount{
		OwnerID: aliceUser.ID, HostID: hostID, SID: sidAliceBusy, AuthPID: 1002, StartTicks: 20, AccountEmail: "alice@example.com", State: "confirmed", UpdatedAt: nowUnix,
	})
	_ = h.srv.recordSubscriptionSnapshot(aliceUser.ID, "agy", "acct:carol@example.com", "carol@example.com", hostID, "switch-box", quotaInfo{
		Known: true, UpdatedAt: nowUnix, Plan: "Google AI Pro",
		Groups: []quotaGroup{{Name: "Gemini Models", FiveHour: &quotaWindow{Used: 15, ResetsAt: nowUnix + 3600}}},
	})

	var stateMu sync.Mutex
	hostEmail := "alice@example.com"
	hostSignedOut := false
	driverLaunchCount := 0
	var nextDriverMode string // "evil_url" | "http_url" | "fail_with_secret" | "ok"
	var lastDrv *fakeAgySwitchDriver

	h.srv.agySwitchOps = &agySwitchTestOps{
		startWait:  2 * time.Second,
		submitWait: 2 * time.Second,
		planWait:   2 * time.Second,
		probeHostAuth: func(ctx context.Context, _ *term.Session, sid string, _ int64, force bool) (*agyHostProbeResult, *store.AgyHostAuthState) {
			stateMu.Lock()
			em, so := hostEmail, hostSignedOut
			stateMu.Unlock()
			sig := "sig-" + em
			if so {
				sig = "signed_out"
			}
			var st *store.AgyHostAuthState
			if force {
				st, _ = h.store.UpsertAgyHostAuthState(ctx, aliceUser.ID, hostID, em, so, sig)
			} else {
				st, _ = h.store.GetAgyHostAuthState(ctx, aliceUser.ID, hostID)
			}
			probe := &agyHostProbeResult{DirExists: true, Initialized: true, TokenSig: sig}
			switch sid {
			case sidAliceIdle:
				probe.AuthPID, probe.StartTicks = 1001, 10
			case sidAliceBusy:
				probe.AuthPID, probe.StartTicks = 1002, 20
			case sidUnknown:
				probe.AuthPID, probe.StartTicks, probe.ProcStartUnix = 1003, 30, nowUnix-3600
			}
			return probe, st
		},
		fetchQuota: func(_ context.Context, _ *term.Session, accountKey string) (quotaInfo, error) {
			if accountKey != "acct:bob@example.com" {
				return quotaInfo{}, errors.New("unexpected accountKey: " + accountKey)
			}
			return quotaInfo{
				Known:     true,
				UpdatedAt: nowUnix,
				Plan:      "Google AI Ultra",
				Account:   "bob@example.com",
				Groups:    []quotaGroup{{Name: "Gemini Models", FiveHour: &quotaWindow{Used: 12, ResetsAt: nowUnix + 7200}}},
			}, nil
		},
		launchDriver: func(_ context.Context, _ *term.Session, onEvent func(agySwitchDriverEvent)) (agySwitchDriverHandle, error) {
			stateMu.Lock()
			driverLaunchCount++
			mode := nextDriverMode
			stateMu.Unlock()

			drv := &fakeAgySwitchDriver{onEvent: onEvent}
			stateMu.Lock()
			lastDrv = drv
			stateMu.Unlock()

			switch mode {
			case "evil_url":
				go func() {
					onEvent(agySwitchDriverEvent{Type: "logged_out"})
					onEvent(agySwitchDriverEvent{Type: "auth_url", URL: "https://evil.example.com/phish?x=1"})
				}()
			case "http_url":
				go func() {
					onEvent(agySwitchDriverEvent{Type: "logged_out"})
					onEvent(agySwitchDriverEvent{Type: "auth_url", URL: "http://accounts.google.com/o/oauth2/auth"})
				}()
			case "fail_with_secret":
				drv.onCode = func(code string) {
					onEvent(agySwitchDriverEvent{
						Type:    "error",
						Code:    "login_failed",
						Message: "invalid grant for callback " + code + " failed",
					})
				}
				go func() {
					onEvent(agySwitchDriverEvent{Type: "logged_out"})
					onEvent(agySwitchDriverEvent{Type: "auth_url", URL: "https://accounts.google.com/o/oauth2/v2/auth?client_id=test"})
				}()
			case "ok":
				drv.onCode = func(code string) {
					stateMu.Lock()
					hostEmail = "bob@example.com"
					hostSignedOut = false
					stateMu.Unlock()
					onEvent(agySwitchDriverEvent{Type: "done", RC: 0})
				}
				go func() {
					onEvent(agySwitchDriverEvent{Type: "logged_out"})
					onEvent(agySwitchDriverEvent{Type: "auth_url", URL: "https://accounts.google.com/o/oauth2/v2/auth?client_id=test&scope=openid"})
				}()
			}
			return drv, nil
		},
	}

	// 1. Preview is read-only (0 driver launches) and accurately classifies sessions + other_accounts.
	rPrev := alice.do("GET", hostPath+"/agy-switch/preview", nil)
	mustStatus(t, rPrev, http.StatusOK, "preview")
	if !strings.Contains(string(rPrev.Body), `"shared_server":false`) {
		t.Fatalf("expected explicit shared_server:false in preview JSON, got %s", rPrev.Body)
	}
	var prev agySwitchPreviewResponse
	if err := json.Unmarshal(rPrev.Body, &prev); err != nil {
		t.Fatal(err)
	}
	if driverLaunchCount != 0 {
		t.Fatalf("preview must be read-only, got driverLaunchCount=%d", driverLaunchCount)
	}
	if prev.HostID != hostID || prev.HostName != "switch-box" || prev.CurrentAccount != "alice@example.com" || prev.SignedOut {
		t.Fatalf("unexpected preview header: %+v", prev)
	}
	if len(prev.OtherAccounts) != 1 || prev.OtherAccounts[0].Account != "carol@example.com" {
		t.Fatalf("expected carol@example.com in other_accounts, got %+v", prev.OtherAccounts)
	}
	if len(prev.Sessions) != 3 {
		t.Fatalf("expected 3 candidate sessions, got %+v", prev.Sessions)
	}
	bySID := map[string]agySwitchCandidateSession{}
	for _, cs := range prev.Sessions {
		bySID[cs.AgySID] = cs
	}
	if !bySID[sidAliceIdle].Idle || bySID[sidAliceIdle].BoundAccount != "alice@example.com" || bySID[sidAliceIdle].AccountState != "confirmed" {
		t.Fatalf("expected sidAliceIdle idle & confirmed, got %+v", bySID[sidAliceIdle])
	}
	if bySID[sidAliceBusy].Idle || !bySID[sidAliceBusy].TurnActive {
		t.Fatalf("expected sidAliceBusy not idle & turn_active=true, got %+v", bySID[sidAliceBusy])
	}
	if bySID[sidUnknown].Idle || bySID[sidUnknown].AccountState != "unknown" {
		t.Fatalf("expected sidUnknown not idle & account_state=unknown, got %+v", bySID[sidUnknown])
	}

	// 2. Reject untrusted non-Google URL and non-HTTPS URL.
	for _, badMode := range []string{"evil_url", "http_url"} {
		stateMu.Lock()
		nextDriverMode = badMode
		stateMu.Unlock()
		rBad := alice.do("POST", hostPath+"/agy-switch/start", nil)
		mustStatus(t, rBad, http.StatusOK, "start with "+badMode)
		var st agySwitchFlowState
		if err := json.Unmarshal(rBad.Body, &st); err != nil {
			t.Fatal(err)
		}
		if st.Phase != "failed" || st.ErrorCode != "invalid_auth_url" || st.AuthURL != "" {
			t.Fatalf("expected %s to fail with invalid_auth_url and empty auth_url, got %+v", badMode, st)
		}
	}

	// 3. Error redaction: secret code must NEVER leak into error_message on driver error.
	const leakedSecret = "SUPER_SECRET_OAUTH_CODE_LEAK_TEST_999"
	stateMu.Lock()
	nextDriverMode = "fail_with_secret"
	stateMu.Unlock()
	rStartErr := alice.do("POST", hostPath+"/agy-switch/start", nil)
	mustStatus(t, rStartErr, http.StatusOK, "start for secret redaction")
	var stErrStart agySwitchFlowState
	_ = json.Unmarshal(rStartErr.Body, &stErrStart)
	if stErrStart.Phase != "awaiting_code" {
		t.Fatalf("expected awaiting_code, got %+v", stErrStart)
	}
	rSubErr := alice.do("POST", hostPath+"/agy-switch/submit", map[string]any{
		"flow_id": stErrStart.FlowID,
		"code":    "http://localhost:8080/cb?code=" + leakedSecret,
	})
	mustStatus(t, rSubErr, http.StatusOK, "submit triggering error")
	if strings.Contains(string(rSubErr.Body), leakedSecret) {
		t.Fatalf("secret auth code leaked in error response: %s", rSubErr.Body)
	}

	// 4. Happy path: start -> awaiting_code -> status -> submit -> completed!
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "alice@example.com", false, "sig-alice")
	stateMu.Lock()
	nextDriverMode = "ok"
	stateMu.Unlock()

	rStart := alice.do("POST", hostPath+"/agy-switch/start", nil)
	mustStatus(t, rStart, http.StatusOK, "start ok flow")
	var stStart agySwitchFlowState
	if err := json.Unmarshal(rStart.Body, &stStart); err != nil {
		t.Fatal(err)
	}
	if stStart.Phase != "awaiting_code" || stStart.FlowID == "" || !strings.HasPrefix(stStart.AuthURL, "https://accounts.google.com/") || stStart.PreviousAccount != "alice@example.com" {
		t.Fatalf("unexpected start state: %+v", stStart)
	}
	// Verify agy_host_auth_state was immediately marked signed_out when logged_out emitted!
	midAuth, err := h.store.GetAgyHostAuthState(context.Background(), aliceUser.ID, hostID)
	if err != nil || !midAuth.SignedOut || midAuth.ActiveEmail != "" {
		t.Fatalf("expected host auth state immediately signed_out after agy logout, got %+v err=%v", midAuth, err)
	}

	// Status endpoint returns the active flow, and 404 for unknown flow_id.
	rStat := alice.do("GET", hostPath+"/agy-switch/status?flow_id="+stStart.FlowID, nil)
	mustStatus(t, rStat, http.StatusOK, "status ok")
	mustStatus(t, alice.do("GET", hostPath+"/agy-switch/status?flow_id=deadbeef", nil), http.StatusNotFound, "unknown flow_id")

	// Reject multi-line code.
	mustStatus(t, alice.do("POST", hostPath+"/agy-switch/submit", map[string]any{
		"flow_id": stStart.FlowID, "code": "line1\nline2",
	}), http.StatusBadRequest, "multiline code rejected")

	// Submit real OAuth callback URL containing secret code.
	const secretCode = "4/0A_ULTRA_SECRET_AUTH_CODE_1234567890"
	callbackVal := "http://localhost:51121/oauth-callback?code=" + secretCode + "&scope=email"
	rSub := alice.do("POST", hostPath+"/agy-switch/submit", map[string]any{
		"flow_id": stStart.FlowID,
		"code":    callbackVal,
	})
	mustStatus(t, rSub, http.StatusOK, "submit code")
	if strings.Contains(string(rSub.Body), secretCode) {
		t.Fatalf("secret auth code leaked in submit response: %s", rSub.Body)
	}
	var stDone agySwitchFlowState
	if err := json.Unmarshal(rSub.Body, &stDone); err != nil {
		t.Fatal(err)
	}
	if stDone.Phase != "completed" || stDone.NewAccount != "bob@example.com" || stDone.PreviousAccount != "alice@example.com" {
		t.Fatalf("expected completed flow for bob@example.com, got %+v", stDone)
	}
	if stDone.Quota == nil || !stDone.Quota.Known || stDone.Quota.Plan != "Google AI Ultra" {
		t.Fatalf("expected fresh quota populated on completion, got %+v", stDone.Quota)
	}
	if stDone.Sessions == nil || len(*stDone.Sessions) != 3 {
		t.Fatalf("expected 3 previous-account/unknown sessions listed on completion, got %+v", stDone.Sessions)
	}
	stateMu.Lock()
	drvRef := lastDrv
	stateMu.Unlock()
	drvRef.mu.Lock()
	gotCodes := append([]string(nil), drvRef.codes...)
	drvRef.mu.Unlock()
	if len(gotCodes) != 1 || gotCodes[0] != callbackVal {
		t.Fatalf("expected driver SendCode to receive exact callback URL, got %+v", gotCodes)
	}

	// Verify audit trail recorded agy.account_switch with ONLY host and new_account — NEVER code!
	entries, err := h.store.ListAudit(context.Background(), storeAuditQuery())
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, e := range entries {
		detail := string(e.Detail)
		if strings.Contains(detail, secretCode) || strings.Contains(detail, leakedSecret) {
			t.Fatalf("secret auth code leaked in audit entry %s: %s", e.Action, detail)
		}
		if e.Action == "agy.account_switch" {
			foundAudit = true
			if !strings.Contains(detail, "bob@example.com") || !strings.Contains(detail, "switch-box") {
				t.Fatalf("expected host & new_account in audit detail, got %s", detail)
			}
		}
	}
	if !foundAudit {
		t.Fatal("expected agy.account_switch audit entry")
	}
}

func TestAgySwitchMultiPlanSelection(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	srv := h.sshServer(t.TempDir())
	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "plan-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	hostPath := fmt.Sprintf("/api/hosts/%d", hostID)

	mustStatus(t, alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID}), http.StatusCreated, "open session")

	var chosenPlan atomic.Int32
	chosenPlan.Store(-1)

	h.srv.agySwitchOps = &agySwitchTestOps{
		startWait:  2 * time.Second,
		submitWait: 2 * time.Second,
		planWait:   2 * time.Second,
		probeHostAuth: func(ctx context.Context, _ *term.Session, _ string, _ int64, force bool) (*agyHostProbeResult, *store.AgyHostAuthState) {
			if force {
				st, _ := h.store.UpsertAgyHostAuthState(ctx, aliceUser.ID, hostID, "multi@example.com", false, "sig-multi")
				return &agyHostProbeResult{DirExists: true, Initialized: true, TokenSig: "sig-multi"}, st
			}
			st, _ := h.store.GetAgyHostAuthState(ctx, aliceUser.ID, hostID)
			return &agyHostProbeResult{DirExists: true, Initialized: true}, st
		},
		fetchQuota: func(_ context.Context, _ *term.Session, _ string) (quotaInfo, error) {
			return quotaInfo{Known: true, Plan: "Team Enterprise", Account: "multi@example.com", UpdatedAt: time.Now().Unix()}, nil
		},
		launchDriver: func(_ context.Context, _ *term.Session, onEvent func(agySwitchDriverEvent)) (agySwitchDriverHandle, error) {
			drv := &fakeAgySwitchDriver{onEvent: onEvent}
			drv.onCode = func(_ string) {
				onEvent(agySwitchDriverEvent{
					Type: "awaiting_plan",
					Plans: []agySwitchPlanOption{
						{Index: 0, Label: "Personal Pro"},
						{Index: 1, Label: "Team Enterprise"},
					},
				})
			}
			drv.onPlan = func(idx int) {
				chosenPlan.Store(int32(idx))
				onEvent(agySwitchDriverEvent{Type: "done", RC: 0})
			}
			go func() {
				onEvent(agySwitchDriverEvent{Type: "logged_out"})
				onEvent(agySwitchDriverEvent{Type: "auth_url", URL: "https://accounts.google.com/o/oauth2/v2/auth?client_id=multi"})
			}()
			return drv, nil
		},
	}

	rStart := alice.do("POST", hostPath+"/agy-switch/start", nil)
	mustStatus(t, rStart, http.StatusOK, "start multi-plan")
	var st1 agySwitchFlowState
	_ = json.Unmarshal(rStart.Body, &st1)
	if st1.Phase != "awaiting_code" {
		t.Fatalf("expected awaiting_code, got %+v", st1)
	}

	rCode := alice.do("POST", hostPath+"/agy-switch/submit", map[string]any{
		"flow_id": st1.FlowID,
		"code":    "4/0A-multi-plan-code",
	})
	mustStatus(t, rCode, http.StatusOK, "submit code transitions to awaiting_plan")
	var st2 agySwitchFlowState
	_ = json.Unmarshal(rCode.Body, &st2)
	if st2.Phase != "awaiting_plan" || len(st2.Plans) != 2 || st2.Plans[1].Label != "Team Enterprise" {
		t.Fatalf("expected awaiting_plan with 2 plans, got %+v", st2)
	}

	// Out-of-range plan index returns 400.
	mustStatus(t, alice.do("POST", hostPath+"/agy-switch/submit", map[string]any{
		"flow_id":    st1.FlowID,
		"plan_index": 5,
	}), http.StatusBadRequest, "out-of-range plan_index")

	// Submit plan_index=1 -> completed.
	rPlan := alice.do("POST", hostPath+"/agy-switch/submit", map[string]any{
		"flow_id":    st1.FlowID,
		"plan_index": 1,
	})
	mustStatus(t, rPlan, http.StatusOK, "submit plan_index")
	if !strings.Contains(string(rPlan.Body), `"sessions":[]`) {
		t.Fatalf("expected explicit empty sessions:[] on completed flow, got %s", rPlan.Body)
	}
	var st3 agySwitchFlowState
	_ = json.Unmarshal(rPlan.Body, &st3)
	if st3.Phase != "completed" || st3.NewAccount != "multi@example.com" || chosenPlan.Load() != 1 || st3.Sessions == nil || len(*st3.Sessions) != 0 {
		t.Fatalf("expected completed with chosenPlan=1 and empty sessions slice, got st=%+v chosen=%d", st3, chosenPlan.Load())
	}
}

func TestAgySwitchMidFlowCancelRecordsSignedOut(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	srv := h.sshServer(t.TempDir())
	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "cancel-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	hostPath := fmt.Sprintf("/api/hosts/%d", hostID)

	mustStatus(t, alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID}), http.StatusCreated, "open session")
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "alice@example.com", false, "sig-alice")

	var drvRef *fakeAgySwitchDriver
	var reprobeCalls atomic.Int32

	h.srv.agySwitchOps = &agySwitchTestOps{
		startWait: 2 * time.Second,
		probeHostAuth: func(ctx context.Context, _ *term.Session, _ string, _ int64, force bool) (*agyHostProbeResult, *store.AgyHostAuthState) {
			if force {
				reprobeCalls.Add(1)
				st, _ := h.store.UpsertAgyHostAuthState(ctx, aliceUser.ID, hostID, "", true, "signed_out")
				return &agyHostProbeResult{DirExists: true, Initialized: true, TokenSig: "signed_out"}, st
			}
			st, _ := h.store.GetAgyHostAuthState(ctx, aliceUser.ID, hostID)
			return &agyHostProbeResult{DirExists: true, Initialized: true, TokenSig: "signed_out"}, st
		},
		launchDriver: func(_ context.Context, _ *term.Session, onEvent func(agySwitchDriverEvent)) (agySwitchDriverHandle, error) {
			drv := &fakeAgySwitchDriver{onEvent: onEvent}
			drvRef = drv
			go func() {
				onEvent(agySwitchDriverEvent{Type: "logged_out"})
				onEvent(agySwitchDriverEvent{Type: "auth_url", URL: "https://accounts.google.com/o/oauth2/v2/auth?client_id=cancel"})
			}()
			return drv, nil
		},
	}

	rStart := alice.do("POST", hostPath+"/agy-switch/start", nil)
	mustStatus(t, rStart, http.StatusOK, "start before cancel")
	var stStart agySwitchFlowState
	_ = json.Unmarshal(rStart.Body, &stStart)
	if stStart.Phase != "awaiting_code" {
		t.Fatalf("expected awaiting_code, got %+v", stStart)
	}

	rCancel := alice.do("POST", hostPath+"/agy-switch/cancel", map[string]any{"flow_id": stStart.FlowID})
	mustStatus(t, rCancel, http.StatusOK, "cancel flow")
	var stCancel agySwitchFlowState
	_ = json.Unmarshal(rCancel.Body, &stCancel)
	if stCancel.Phase != "cancelled" || stCancel.AuthURL != "" {
		t.Fatalf("expected cancelled state with empty auth_url, got %+v", stCancel)
	}
	if !drvRef.closed.Load() {
		t.Fatal("expected driver Close() called immediately on cancel")
	}
	if reprobeCalls.Load() < 1 {
		t.Fatal("expected force re-probe of agy login --status on cancel")
	}
	authSt, err := h.store.GetAgyHostAuthState(context.Background(), aliceUser.ID, hostID)
	if err != nil || !authSt.SignedOut || authSt.ActiveEmail != "" {
		t.Fatalf("expected host auth state truthfully signed_out=true after cancel, got %+v err=%v", authSt, err)
	}
}

func TestAgySwitchBatchRestartGuardsAndPartialSuccess(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	srv := h.sshServer(t.TempDir())
	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "batch-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	hostPath := fmt.Sprintf("/api/hosts/%d", hostID)

	rHost2 := alice.do("POST", "/api/hosts", map[string]any{
		"name": "other-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost2, http.StatusCreated, "create second host")
	hostID2 := int64(rHost2.json()["id"].(float64))

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)

	rSess2 := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID2})
	mustStatus(t, rSess2, http.StatusCreated, "open session on host2")
	sessID2 := rSess2.json()["id"].(string)

	const (
		paneIdle     = "w1:p1"
		sidIdle      = "11111111-1111-4111-8111-111111111111"
		paneBusy     = "w1:p2"
		sidBusy      = "22222222-2222-4222-8222-222222222222"
		paneUnknown  = "w1:p3"
		sidUnknown   = "33333333-3333-4333-8333-333333333333"
		paneShared   = "w1:p4"
		sidShared    = "44444444-4444-4444-8444-444444444444"
		paneCurrent  = "w1:p5"
		sidCurrent   = "55555555-5555-4555-8555-555555555555"
		paneMetaBusy = "w1:p6"
		sidMetaBusy  = "66666666-6666-4666-8666-666666666666"
	)

	// Seed multi-account host snapshot (alice) so after switching to bob, sidUnknown
	// (started before switch) legitimately resolves as "unknown".
	nowUnix := time.Now().Unix()
	h.store.SetClock(func() time.Time { return time.Unix(nowUnix, 0) })
	_ = h.srv.recordSubscriptionSnapshot(aliceUser.ID, "agy", "acct:alice@example.com", "alice@example.com", hostID, "batch-box", quotaInfo{
		Known: true, UpdatedAt: nowUnix - 600, Plan: "Google AI Pro",
	})
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "alice@example.com", false, "sig-alice")
	_ = h.store.UpsertAgySessionAccount(context.Background(), store.AgySessionAccount{
		OwnerID: aliceUser.ID, HostID: hostID, SID: sidIdle, AuthPID: 201, StartTicks: 1, AccountEmail: "alice@example.com", State: "confirmed", UpdatedAt: nowUnix,
	})
	_ = h.store.UpsertAgySessionAccount(context.Background(), store.AgySessionAccount{
		OwnerID: aliceUser.ID, HostID: hostID, SID: sidBusy, AuthPID: 202, StartTicks: 2, AccountEmail: "alice@example.com", State: "confirmed", UpdatedAt: nowUnix,
	})
	_ = h.store.UpsertAgySessionAccount(context.Background(), store.AgySessionAccount{
		OwnerID: aliceUser.ID, HostID: hostID, SID: sidShared, AuthPID: 204, StartTicks: 4, AccountEmail: "alice@example.com", State: "confirmed", SharedServer: true, UpdatedAt: nowUnix,
	})
	_ = h.store.UpsertAgySessionAccount(context.Background(), store.AgySessionAccount{
		OwnerID: aliceUser.ID, HostID: hostID, SID: sidCurrent, AuthPID: 205, StartTicks: 5, AccountEmail: "bob@example.com", State: "confirmed", UpdatedAt: nowUnix,
	})
	_ = h.store.UpsertAgySessionAccount(context.Background(), store.AgySessionAccount{
		OwnerID: aliceUser.ID, HostID: hostID, SID: sidMetaBusy, AuthPID: 206, StartTicks: 6, AccountEmail: "alice@example.com", State: "confirmed", UpdatedAt: nowUnix,
	})

	// Publish terminal summary meta marking paneMetaBusy as working (with NO convoState open!).
	batchSess, err := h.terms.Get(aliceUser.ID, sessID)
	if err != nil {
		t.Fatal(err)
	}
	metaBusyBytes, _ := json.Marshal(herdrSummary{
		T: "herdr",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "work",
			Agents: []herdrAgent{
				{PaneID: paneMetaBusy, Agent: "agy", Status: "working", Session: sidMetaBusy},
			},
		}},
	})
	batchSess.PublishMeta(metaBusyBytes)

	// Make paneBusy actively busy in convoState.
	stBusy := h.srv.convos.get(sessID + "\x00" + paneBusy)
	stBusy.mu.Lock()
	stBusy.agent = "agy"
	stBusy.sid = sidBusy
	stBusy.status = "busy"
	stBusy.parser = convo.NewAgy()
	stBusy.mu.Unlock()
	stBusy.done()

	var hostSignedOut atomic.Bool
	hostSignedOut.Store(true)

	h.srv.agySwitchOps = &agySwitchTestOps{
		probeHostAuth: func(ctx context.Context, _ *term.Session, sid string, _ int64, force bool) (*agyHostProbeResult, *store.AgyHostAuthState) {
			if hostSignedOut.Load() {
				st, _ := h.store.UpsertAgyHostAuthState(ctx, aliceUser.ID, hostID, "", true, "signed_out")
				return &agyHostProbeResult{DirExists: true, Initialized: true, TokenSig: "signed_out"}, st
			}
			st, _ := h.store.UpsertAgyHostAuthState(ctx, aliceUser.ID, hostID, "bob@example.com", false, "sig-bob")
			pr := &agyHostProbeResult{DirExists: true, Initialized: true, TokenSig: "sig-bob"}
			switch sid {
			case sidIdle:
				pr.AuthPID, pr.StartTicks = 201, 1
			case sidBusy:
				pr.AuthPID, pr.StartTicks = 202, 2
			case sidUnknown:
				pr.AuthPID, pr.StartTicks, pr.ProcStartUnix = 203, 3, nowUnix-3600
			case sidShared:
				pr.AuthPID, pr.StartTicks, pr.SharedServer = 204, 4, true
			case sidCurrent:
				pr.AuthPID, pr.StartTicks = 205, 5
			case sidMetaBusy:
				pr.AuthPID, pr.StartTicks = 206, 6
			}
			return pr, st
		},
	}

	var mu sync.Mutex
	fgRunning := map[string]bool{paneIdle: true, paneBusy: true, paneUnknown: true, paneShared: true, paneCurrent: true, paneMetaBusy: true}
	restartedPanes := []string{}
	var sharedServerRestarts atomic.Int32

	paneToSID := map[string]string{
		paneIdle:     sidIdle,
		paneBusy:     sidBusy,
		paneUnknown:  sidUnknown,
		paneShared:   sidShared,
		paneCurrent:  sidCurrent,
		paneMetaBusy: sidMetaBusy,
	}

	h.srv.restartOps = &restartTestOps{
		herdrSnapshot: func(_ context.Context, _ *term.Session, _ string) (*herdr.Snapshot, error) {
			panes := []herdr.Pane{
				{ID: paneIdle, WorkspaceID: "w1", Agent: "agy", Label: "agy", Cwd: "/repo"},
				{ID: paneBusy, WorkspaceID: "w1", Agent: "agy", Label: "agy", Cwd: "/repo"},
				{ID: paneUnknown, WorkspaceID: "w1", Agent: "agy", Label: "agy", Cwd: "/repo"},
				{ID: paneShared, WorkspaceID: "w1", Agent: "agy", Label: "agy", Cwd: "/repo"},
				{ID: paneCurrent, WorkspaceID: "w1", Agent: "agy", Label: "agy", Cwd: "/repo"},
				{ID: paneMetaBusy, WorkspaceID: "w1", Agent: "agy", Label: "agy", Cwd: "/repo"},
			}
			return &herdr.Snapshot{Agents: panes, Panes: panes}, nil
		},
		herdrProcInfo: func(_ context.Context, _ *term.Session, _, pane string) (*herdr.PaneProcessInfoResult, error) {
			mu.Lock()
			alive := fgRunning[pane]
			mu.Unlock()
			if alive {
				return &herdr.PaneProcessInfoResult{
					PaneID:                   pane,
					ShellPID:                 100,
					ForegroundProcessGroupID: 200,
					ForegroundProcesses:      []herdr.ProcessEntry{{PID: 200, Name: "agy", Argv: []string{"agy", "--conversation", paneToSID[pane]}, Cwd: "/repo"}},
				}, nil
			}
			return &herdr.PaneProcessInfoResult{PaneID: pane, ShellPID: 100, ForegroundProcessGroupID: 100}, nil
		},
		sendStopKeys: func(_ context.Context, _ *term.Session, _, pane string, _ []string) error {
			mu.Lock()
			fgRunning[pane] = false
			mu.Unlock()
			return nil
		},
		herdrSendInput: func(_ context.Context, _ *term.Session, _, _, _ string, _ []string) error { return nil },
		herdrStartAgent: func(_ context.Context, _ *term.Session, _, pane, _, _ string, _ agentStart) (bool, bool, string) {
			mu.Lock()
			fgRunning[pane] = true
			restartedPanes = append(restartedPanes, pane)
			mu.Unlock()
			return false, false, ""
		},
		agySharedServerInfo: func(_ context.Context, _ *term.Session, sid string) (bool, int) {
			return sid == sidShared, 0
		},
		restartSharedServer: func(_ context.Context, _ *term.Session) error {
			sharedServerRestarts.Add(1)
			return nil
		},
		graceTimeout: 200 * time.Millisecond,
		pollInterval: 20 * time.Millisecond,
	}

	// 1. Validate target count bounds (0 and 33 rejected).
	mustStatus(t, alice.do("POST", hostPath+"/agy-switch/batch-restart", map[string]any{"targets": []any{}}), http.StatusBadRequest, "empty targets")
	tooMany := make([]map[string]any, 33)
	for i := range tooMany {
		tooMany[i] = map[string]any{"work_session_id": sessID, "pane": paneIdle, "agy_sid": sidIdle}
	}
	mustStatus(t, alice.do("POST", hostPath+"/agy-switch/batch-restart", map[string]any{"targets": tooMany}), http.StatusBadRequest, "33 targets")

	// 2. Host signed out -> refuses whole batch with 409 signed_out.
	rSO := alice.do("POST", hostPath+"/agy-switch/batch-restart", map[string]any{
		"targets": []map[string]any{{"work_session_id": sessID, "pane": paneIdle, "agy_sid": sidIdle}},
	})
	mustStatus(t, rSO, http.StatusConflict, "signed out refuses batch")
	if rSO.code() != "signed_out" {
		t.Fatalf("expected signed_out, got %q", rSO.code())
	}

	// 3. Host signed into Bob: first verify expected_host_account mismatch returns 409 host_account_changed!
	hostSignedOut.Store(false)
	rMismatch := alice.do("POST", hostPath+"/agy-switch/batch-restart", map[string]any{
		"expected_host_account": "carol@example.com",
		"targets":               []map[string]any{{"work_session_id": sessID, "pane": paneIdle, "agy_sid": sidIdle}},
	})
	mustStatus(t, rMismatch, http.StatusConflict, "expected_host_account mismatch")
	if rMismatch.code() != "host_account_changed" {
		t.Fatalf("expected host_account_changed, got %q", rMismatch.code())
	}

	// 3b. Run batch with idle, busy (convo), unknown, shared (no restart_shared_server),
	//     wrong-host, already-current (bob), and terminal-summary busy (meta only).
	rBatch := alice.do("POST", hostPath+"/agy-switch/batch-restart", map[string]any{
		"expected_host_account": "bob@example.com",
		"restart_shared_server": false,
		"targets": []map[string]any{
			{"work_session_id": sessID, "pane": paneIdle, "agy_sid": sidIdle},
			{"work_session_id": sessID, "pane": paneBusy, "agy_sid": sidBusy},
			{"work_session_id": sessID, "pane": paneUnknown, "agy_sid": sidUnknown},
			{"work_session_id": sessID, "pane": paneShared, "agy_sid": sidShared},
			{"work_session_id": sessID2, "pane": paneIdle, "agy_sid": sidIdle},
			{"work_session_id": sessID, "pane": paneCurrent, "agy_sid": sidCurrent},
			{"work_session_id": sessID, "pane": paneMetaBusy, "agy_sid": sidMetaBusy},
		},
	})
	mustStatus(t, rBatch, http.StatusOK, "batch restart partial success")
	var br agyBatchRestartResponse
	if err := json.Unmarshal(rBatch.Body, &br); err != nil {
		t.Fatal(err)
	}
	if len(br.Results) != 7 {
		t.Fatalf("expected 7 results, got %+v", br.Results)
	}
	if !br.Results[0].OK {
		t.Fatalf("expected target 0 (idle confirmed) ok=true, got %+v", br.Results[0])
	}
	if br.Results[1].OK || !br.Results[1].SkippedBusy {
		t.Fatalf("expected target 1 (busy) skipped_busy=true, got %+v", br.Results[1])
	}
	if br.Results[2].OK || br.Results[2].ErrorCode != "unknown_account" {
		t.Fatalf("expected target 2 (unknown) error_code=unknown_account, got %+v", br.Results[2])
	}
	if br.Results[3].OK || br.Results[3].ErrorCode != "shared_server" {
		t.Fatalf("expected target 3 (shared_server) error_code=shared_server, got %+v", br.Results[3])
	}
	if br.Results[4].OK || br.Results[4].ErrorCode != "not_found" {
		t.Fatalf("expected target 4 (wrong host) error_code=not_found, got %+v", br.Results[4])
	}
	if !br.Results[5].OK {
		t.Fatalf("expected target 5 (already on bob) ok=true without restarting, got %+v", br.Results[5])
	}
	if br.Results[6].OK || !br.Results[6].SkippedBusy {
		t.Fatalf("expected target 6 (meta-only busy) skipped_busy=true, got %+v", br.Results[6])
	}
	mu.Lock()
	gotRestarted := append([]string(nil), restartedPanes...)
	mu.Unlock()
	if len(gotRestarted) != 1 || gotRestarted[0] != paneIdle {
		t.Fatalf("expected ONLY paneIdle restarted (not paneCurrent or paneMetaBusy), got %+v", gotRestarted)
	}
	// Verify target 0 rebound to Bob via agyPendingLaunch!
	if email, _, ok := h.srv.agyPendingLaunch.lookup(aliceUser.ID, hostID, sidIdle, paneIdle, h.srv.agyQuota.now(), false); !ok || email != "bob@example.com" {
		t.Fatalf("expected idle restarted session rebound to bob@example.com, got ok=%v email=%q", ok, email)
	}

	// 4a. Lazy shared-server restart: when restart_shared_server=true but NO eligible target
	//     uses the shared server, sharedServerRestarts must remain 0!
	rLazy := alice.do("POST", hostPath+"/agy-switch/batch-restart", map[string]any{
		"restart_shared_server": true,
		"targets": []map[string]any{
			{"work_session_id": sessID, "pane": paneCurrent, "agy_sid": sidCurrent},
		},
	})
	mustStatus(t, rLazy, http.StatusOK, "lazy shared server skip when unneeded")
	if sharedServerRestarts.Load() != 0 {
		t.Fatalf("expected 0 shared server restarts when no eligible shared-server target exists, got %d", sharedServerRestarts.Load())
	}

	// 4b. Now confirm restart_shared_server=true with paneShared -> restarts shared server ONCE and restarts paneShared!
	rShared := alice.do("POST", hostPath+"/agy-switch/batch-restart", map[string]any{
		"restart_shared_server": true,
		"targets": []map[string]any{
			{"work_session_id": sessID, "pane": paneShared, "agy_sid": sidShared},
		},
	})
	mustStatus(t, rShared, http.StatusOK, "batch restart with shared server")
	var br2 agyBatchRestartResponse
	_ = json.Unmarshal(rShared.Body, &br2)
	if len(br2.Results) != 1 || !br2.Results[0].OK {
		t.Fatalf("expected shared server target ok=true, got %+v", br2.Results)
	}
	if sharedServerRestarts.Load() != 1 {
		t.Fatalf("expected shared server restarted exactly once, got %d", sharedServerRestarts.Load())
	}
}

func TestAgySwitchDriverPythonEndToEndAndEOFWatchdog(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	shells := []string{"sh"}
	if p, err := exec.LookPath("dash"); err == nil {
		shells = append(shells, p)
	}
	for _, sh := range shells {
		chk := exec.Command(sh, "-n")
		chk.Stdin = strings.NewReader(agySwitchDriverCommand())
		if out, err := chk.CombinedOutput(); err != nil {
			t.Fatalf("agySwitchDriverCommand syntax check failed under %s: %v\n%s", sh, err, out)
		}
	}

	// Subtest 1: Full interactive flow with fake agy (logout -> auth_url -> code -> multi-plan -> done)
	t.Run("interactive_multi_plan_flow", func(t *testing.T) {
		home := t.TempDir()
		binDir := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		receivedFile := filepath.Join(home, "received.txt")
		fakeAgy := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "logout" ]; then
  echo "Logged out."
  exit 0
fi
if [ "$1" = "login" ] && [ "$2" = "--no-browser" ]; then
  printf 'Open this URL in a browser to sign in with Google:\n'
  printf '  https://accounts.google.com/o/oauth2/v2/auth?client_id=fake&redirect_uri=http%%3A%%2F%%2Flocalhost\n'
  printf 'Paste the authorization code (or full callback URL) and press Enter: '
  IFS= read -r code
  printf 'CODE=%%s\n' "$code" >> %q
  printf 'Select a plan for test@example.com:\n'
  printf '  1. Personal Pro\n'
  printf '  2. Google AI Ultra\n'
  printf 'Enter number: '
  IFS= read -r plan
  printf 'PLAN=%%s\n' "$plan" >> %q
  printf 'Signed in as test@example.com\n'
  exit 0
fi
exit 1
`, receivedFile, receivedFile)
		if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte(fakeAgy), 0o755); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", agySwitchDriverCommand())
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}

		const secretCode = "SECRET_PY_DRIVER_CODE_777"
		sc := bufio.NewScanner(stdout)
		var sawLoggedOut, sawURL, sawPlan, sawDone bool
		for sc.Scan() {
			line := sc.Text()
			if strings.Contains(line, secretCode) {
				t.Fatalf("secret code leaked on driver stdout: %s", line)
			}
			var ev agySwitchDriverEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				t.Fatalf("non-JSON driver output %q: %v", line, err)
			}
			switch ev.Type {
			case "logged_out":
				sawLoggedOut = true
			case "auth_url":
				if _, err := validateAgySwitchAuthURL(ev.URL); err != nil {
					t.Fatalf("driver emitted invalid URL %q: %v", ev.URL, err)
				}
				sawURL = true
				_, _ = io.WriteString(stdin, `{"cmd":"code","value":"`+secretCode+`"}`+"\n")
			case "awaiting_plan":
				if len(ev.Plans) != 2 || ev.Plans[1].Label != "Google AI Ultra" {
					t.Fatalf("unexpected plans: %+v", ev.Plans)
				}
				sawPlan = true
				_, _ = io.WriteString(stdin, `{"cmd":"plan","index":1}`+"\n")
			case "done":
				if ev.RC != 0 {
					t.Fatalf("expected rc=0, got %d", ev.RC)
				}
				sawDone = true
				_ = stdin.Close()
			case "error":
				t.Fatalf("unexpected driver error: %+v", ev)
			}
		}
		_ = cmd.Wait()
		if !sawLoggedOut || !sawURL || !sawPlan || !sawDone {
			t.Fatalf("missing driver events: loggedOut=%v url=%v plan=%v done=%v", sawLoggedOut, sawURL, sawPlan, sawDone)
		}
		gotRec, _ := os.ReadFile(receivedFile)
		if !strings.Contains(string(gotRec), "CODE="+secretCode) || !strings.Contains(string(gotRec), "PLAN=2") {
			t.Fatalf("unexpected fake agy received input: %q", string(gotRec))
		}
	})

	// Subtest 2: Stdin EOF watchdog immediately kills child process group!
	t.Run("stdin_eof_kills_process_group", func(t *testing.T) {
		home := t.TempDir()
		binDir := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		childPIDFile := filepath.Join(home, "bg-child.pid")
		fakeAgy := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "logout" ]; then exit 0; fi
if [ "$1" = "login" ]; then
  sleep 60 &
  echo $! > %q
  printf 'Open this URL in a browser to sign in with Google:\n'
  printf '  https://accounts.google.com/o/oauth2/v2/auth?client_id=eof\n'
  printf 'Paste the authorization code and press Enter: '
  sleep 60
fi
`, childPIDFile)
		if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte(fakeAgy), 0o755); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", agySwitchDriverCommand())
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}

		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			var ev agySwitchDriverEvent
			if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Type == "auth_url" {
				// Simulate abrupt SSH channel close by closing stdin without sending cancel!
				_ = stdin.Close()
				break
			}
		}
		doneCh := make(chan error, 1)
		go func() { doneCh <- cmd.Wait() }()
		select {
		case <-doneCh:
		case <-time.After(4 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatal("driver did not exit promptly after stdin EOF")
		}

		// Verify the grandchild sleep process in the child process group was also killed!
		rawPID, err := os.ReadFile(childPIDFile)
		if err != nil {
			t.Fatalf("expected child PID file: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
		if err != nil || pid <= 1 {
			t.Fatalf("invalid child pid %q", string(rawPID))
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("grandchild process %d survived stdin EOF process-group kill", pid)
	})
}
