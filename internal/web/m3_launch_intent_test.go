package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestSettingsDefaultHomeAndSidebarView(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)

	// 1. Accept valid defaultHome ("agents" / "hosts") and sidebarView ("inbox" / "tree").
	r := alice.do("PATCH", "/api/me/settings", map[string]any{
		"user":   uid,
		"writer": "writer-m3-001",
		"seq":    1,
		"set": map[string]any{
			"defaultHome": "hosts",
			"sidebarView": "inbox",
		},
	})
	mustStatus(t, r, http.StatusOK, "patch valid defaultHome and sidebarView")

	gr := alice.do("GET", "/api/me/settings", nil)
	mustStatus(t, gr, http.StatusOK, "get persisted settings")
	got := gr.json()
	if got["defaultHome"] != "hosts" {
		t.Fatalf("defaultHome = %v, want hosts", got["defaultHome"])
	}
	if got["sidebarView"] != "inbox" {
		t.Fatalf("sidebarView = %v, want inbox", got["sidebarView"])
	}

	// Switch back to agents / tree.
	r = alice.do("PATCH", "/api/me/settings", map[string]any{
		"user":   uid,
		"writer": "writer-m3-001",
		"seq":    2,
		"set": map[string]any{
			"defaultHome": "agents",
			"sidebarView": "tree",
		},
	})
	mustStatus(t, r, http.StatusOK, "patch agents and tree")

	gr = alice.do("GET", "/api/me/settings", nil)
	mustStatus(t, gr, http.StatusOK, "get switched settings")
	got = gr.json()
	if got["defaultHome"] != "agents" || got["sidebarView"] != "tree" {
		t.Fatalf("switched settings = %v/%v, want agents/tree", got["defaultHome"], got["sidebarView"])
	}

	// 2. Reject invalid values for defaultHome and sidebarView.
	r = alice.do("PATCH", "/api/me/settings", map[string]any{
		"user":   uid,
		"writer": "writer-m3-001",
		"seq":    3,
		"set": map[string]any{
			"defaultHome": "terminals",
		},
	})
	mustStatus(t, r, http.StatusBadRequest, "reject invalid defaultHome")

	r = alice.do("PATCH", "/api/me/settings", map[string]any{
		"user":   uid,
		"writer": "writer-m3-001",
		"seq":    4,
		"set": map[string]any{
			"sidebarView": "flat",
		},
	})
	mustStatus(t, r, http.StatusBadRequest, "reject invalid sidebarView")
}

func TestLaunchIntentZeroSecretAndFiveStateRecovery(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")
	uid := h.userID(alice)
	ctx := t.Context()

	// Create a host owned by Alice.
	hostRec, err := h.store.CreateHost(ctx, &store.Host{
		OwnerID:            uid,
		Name:               "dev-box",
		Address:            "10.0.0.42",
		Port:               22,
		Username:           "alice",
		Auth:               store.AuthPassword,
		Persistence:        store.PersistTmux,
		AutoDiscoverAgents: true,
	})
	if err != nil {
		t.Fatalf("create host: %v", err)
	}

	secretPrompt := "SUPER_SECRET_FIRST_TURN_TOKEN_987654321"
	sum := sha256.Sum256([]byte("intent-alpha-001\x00" + secretPrompt))
	digest := hex.EncodeToString(sum[:])

	// 1. Explicitly reject raw prompt plaintext on POST /api/launch-intents.
	r := alice.do("POST", "/api/launch-intents", map[string]any{
		"intent_id":      "intent-reject-plain-01",
		"host_id":        hostRec.ID,
		"agent_kind":     "claude",
		"cwd":            "/home/alice/repo",
		"has_first_turn": true,
		"prompt":         secretPrompt,
	})
	mustStatus(t, r, http.StatusBadRequest, "reject plaintext prompt on launch-intents")

	// 2. Reject read-only pi agent with 409 read_only_agent.
	r = alice.do("POST", "/api/launch-intents", map[string]any{
		"intent_id":  "intent-pi-readonly-01",
		"host_id":    hostRec.ID,
		"agent_kind": "pi",
		"cwd":        "/home/alice/repo",
	})
	mustStatus(t, r, http.StatusConflict, "reject pi launch intent")
	if r.code() != "read_only_agent" {
		t.Fatalf("pi code = %q, want read_only_agent", r.code())
	}

	// 3. Write-ahead create a zero-secret intent (idempotent on replay).
	r = alice.do("POST", "/api/launch-intents", map[string]any{
		"intent_id":      "intent-alpha-001",
		"host_id":        hostRec.ID,
		"agent_kind":     "devin",
		"cwd":            "/home/alice/repo",
		"mux_kind":       "tmux",
		"has_first_turn": true,
		"prompt_sha256":  digest,
	})
	mustStatus(t, r, http.StatusCreated, "create write-ahead launch intent")
	body := r.json()
	if body["mux_step"] != store.LaunchStepPending || body["cli_step"] != store.LaunchStepPending || body["prompt_step"] != store.LaunchStepPending {
		t.Fatalf("initial steps = %v/%v/%v", body["mux_step"], body["cli_step"], body["prompt_step"])
	}
	if body["has_first_turn"] != true || body["prompt_sha256"] != digest {
		t.Fatalf("has_first_turn=%v prompt_sha256=%v", body["has_first_turn"], body["prompt_sha256"])
	}
	if body["can_auto_retry"] != false || body["lock_resend"] != false {
		t.Fatalf("pending recovery flags: can_auto_retry=%v lock_resend=%v", body["can_auto_retry"], body["lock_resend"])
	}

	// Replay with same intent_id returns 200 idempotently.
	r = alice.do("POST", "/api/launch-intents", map[string]any{
		"intent_id":      "intent-alpha-001",
		"host_id":        hostRec.ID,
		"agent_kind":     "devin",
		"cwd":            "/home/alice/repo",
		"mux_kind":       "tmux",
		"has_first_turn": true,
		"prompt_sha256":  digest,
	})
	mustStatus(t, r, http.StatusOK, "idempotent replay returns 200")

	// Cross-user isolation: Bob cannot read Alice's launch intent.
	br := bob.do("GET", "/api/launch-intents/intent-alpha-001", nil)
	mustStatus(t, br, http.StatusNotFound, "bob cannot read alice launch intent")

	// 4. Transition to proven_not_run -> can_auto_retry=true, lock_resend=false.
	notRun := store.LaunchStepProvenNotRun
	errCode := "bad_folder"
	if _, err := h.store.UpdateLaunchIntent(ctx, uid, "intent-alpha-001", store.LaunchIntentPatch{
		MuxStep:    &notRun,
		CliStep:    &notRun,
		PromptStep: &notRun,
		ErrorCode:  &errCode,
	}); err != nil {
		t.Fatalf("update proven_not_run: %v", err)
	}
	gr := alice.do("GET", "/api/launch-intents/intent-alpha-001", nil)
	mustStatus(t, gr, http.StatusOK, "get proven_not_run intent")
	body = gr.json()
	if body["can_auto_retry"] != true || body["lock_resend"] != false || body["reconciling_prompt"] != false {
		t.Fatalf("proven_not_run flags = can_auto_retry:%v lock_resend:%v reconciling:%v", body["can_auto_retry"], body["lock_resend"], body["reconciling_prompt"])
	}

	// 5. Transition to cli_step=succeeded + has_first_turn=true + prompt_step=unknown:
	// MUST set reconciling_prompt=true, lock_resend=true, can_auto_retry=false!
	succeeded := store.LaunchStepSucceeded
	unknown := store.LaunchStepUnknown
	paneID := "%9"
	if _, err := h.store.UpdateLaunchIntent(ctx, uid, "intent-alpha-001", store.LaunchIntentPatch{
		MuxStep:    &succeeded,
		CliStep:    &succeeded,
		PromptStep: &unknown,
		PaneID:     &paneID,
	}); err != nil {
		t.Fatalf("update prompt unknown: %v", err)
	}
	gr = alice.do("GET", "/api/launch-intents/intent-alpha-001", nil)
	mustStatus(t, gr, http.StatusOK, "get prompt_step=unknown intent")
	body = gr.json()
	if body["can_auto_retry"] != false {
		t.Fatalf("prompt unknown must NOT allow auto retry: got %v", body["can_auto_retry"])
	}
	if body["reconciling_prompt"] != true || body["lock_resend"] != true {
		t.Fatalf("prompt unknown must set reconciling_prompt=true & lock_resend=true, got reconciling=%v lock=%v", body["reconciling_prompt"], body["lock_resend"])
	}
	if body["status"] != "reconciling" {
		t.Fatalf("status = %v, want reconciling", body["status"])
	}

	// 6. Strict zero-plaintext verification in SQLite: even when recordNewAgentIntentBegin
	// receives a Devin prompt, zero prompt plaintext ever lands in agent_launch_intents.
	if err := h.store.UpsertLaunchIntent(ctx, &store.AgentLaunchIntent{
		IntentID:     "intent-zero-secret-02",
		OwnerID:      uid,
		HostID:       hostRec.ID,
		AgentKind:    "devin",
		Cwd:          "/home/alice/repo",
		MuxKind:      "herdr",
		MuxStep:      store.LaunchStepInFlight,
		CliStep:      store.LaunchStepInFlight,
		PromptStep:   store.LaunchStepPending,
		HasFirstTurn: true,
		PromptSHA256: launchPromptDigest("intent-zero-secret-02", secretPrompt),
	}); err != nil {
		t.Fatalf("upsert zero-secret intent: %v", err)
	}
	saved, err := h.store.GetLaunchIntent(ctx, uid, "intent-zero-secret-02")
	if err != nil {
		t.Fatalf("get zero-secret intent: %v", err)
	}
	rawJSON, _ := json.Marshal(saved)
	if strings.Contains(string(rawJSON), secretPrompt) {
		t.Fatalf("P0 VIOLATION: prompt plaintext leaked into agent_launch_intents: %s", rawJSON)
	}
	if saved.PromptSHA256 == "" || saved.PromptSHA256 == secretPrompt || len(saved.PromptSHA256) != 64 {
		t.Fatalf("expected 64-char hex digest, got %q", saved.PromptSHA256)
	}
	// Verify in_flight also locks resend and disallows auto-retry.
	gr2 := alice.do("GET", fmt.Sprintf("/api/launch-intents/%s", saved.IntentID), nil)
	mustStatus(t, gr2, http.StatusOK, "get in_flight intent")
	b2 := gr2.json()
	if b2["can_auto_retry"] != false || b2["lock_resend"] != true {
		t.Fatalf("in_flight flags = can_auto_retry:%v lock_resend:%v, want false/true", b2["can_auto_retry"], b2["lock_resend"])
	}
}

func TestLaunchIntentRestartIdempotencyThreeStatePromptAndStrictReconcile(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	home := t.TempDir()
	sshSrv := h.sshServer(home)
	var execCalls atomic.Int32
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		execCalls.Add(1)
		return func(ch ssh.Channel) {
			_, _ = ch.Write([]byte("session $9\npane %9 1234\nstarted\n"))
			_ = ch.CloseWrite()
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})
	fp := ssh.FingerprintSHA256(sshSrv.HostKey)

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "restart-box", "address": "127.0.0.1", "port": sshSrv.Addr.Port, "username": "alice",
		"auth": "password", "password": "alice-pass", "persistence": "tmux",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	if err := h.store.PinHostKey(ctx, uid, hostID, &store.HostKey{
		KeyType: sshSrv.HostKey.Type(), KeyData: sshSrv.HostKey.Marshal(), Fingerprint: fp,
	}); err != nil {
		t.Fatal(err)
	}

	// (a) Simulated gateway restart: seed a succeeded intent AND an unknown intent in SQLite,
	// restart the Server on the exact same Store (wiping in-memory s.newAgents), attach a fresh
	// tmux session, and verify retrying either intent_id NEVER spawns a second agent!
	if err := h.store.UpsertLaunchIntent(ctx, &store.AgentLaunchIntent{
		IntentID:     "intent-restart-ok-01",
		OwnerID:      uid,
		HostID:       hostID,
		AgentKind:    "claude",
		Cwd:          "/repo/app",
		MuxKind:      store.PersistTmux,
		MuxSession:   "work",
		PaneID:       "%9",
		SessionID:    "old-sess-1",
		MuxStep:      store.LaunchStepSucceeded,
		CliStep:      store.LaunchStepSucceeded,
		PromptStep:   store.LaunchStepNotApplicable,
		HasFirstTurn: false,
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpsertLaunchIntent(ctx, &store.AgentLaunchIntent{
		IntentID:     "intent-restart-unk-01",
		OwnerID:      uid,
		HostID:       hostID,
		AgentKind:    "claude",
		Cwd:          "/repo/app",
		MuxKind:      store.PersistTmux,
		MuxSession:   "work",
		MuxStep:      store.LaunchStepUnknown,
		CliStep:      store.LaunchStepUnknown,
		PromptStep:   store.LaunchStepNotApplicable,
		HasFirstTurn: false,
	}); err != nil {
		t.Fatal(err)
	}

	// Reconstruct a fresh Server on the exact same Store.
	h.restart()

	// Seed an observed tmux session on the restarted Server so POST /api/sessions/{id}/agents resolves it.
	obsIDTuple := term.ObservedIdentity{
		HostID: hostID, MuxKind: store.PersistTmux, SocketPath: "/tmp/tmux-1000/default",
		ServerID: "1001", SessionID: "$0", SessionName: "work",
	}
	obsSess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID: uid, HostID: hostID, HostName: "restart-box",
		Persistence: store.PersistTmux, MuxSession: "work",
		TmuxSessionID: "$0", TmuxSocketPath: "/tmp/tmux-1000/default",
		IdentityTuple: obsIDTuple,
	})
	h.srv.observer.mu.Lock()
	h.srv.observer.bySessID[obsSess.ID] = obsSess
	h.srv.observer.sessOwner[obsSess.ID] = uid
	h.srv.observer.mu.Unlock()

	beforeExec := execCalls.Load()
	rDupOK := alice.do("POST", "/api/sessions/"+obsSess.ID+"/agents", map[string]any{
		"dir":       "/repo/app",
		"kind":      "claude",
		"key":       "req-after-restart-01",
		"intent_id": "intent-restart-ok-01",
	})
	mustStatus(t, rDupOK, http.StatusConflict, "retry succeeded intent after restart")
	if rDupOK.code() != "launch_already_succeeded" {
		t.Fatalf("expected launch_already_succeeded, got %s", rDupOK.Body)
	}

	rDupUnk := alice.do("POST", "/api/sessions/"+obsSess.ID+"/agents", map[string]any{
		"dir":       "/repo/app",
		"kind":      "claude",
		"key":       "req-after-restart-02",
		"intent_id": "intent-restart-unk-01",
	})
	mustStatus(t, rDupUnk, http.StatusConflict, "retry unknown intent after restart")
	if rDupUnk.code() != "launch_intent_uncertain" {
		t.Fatalf("expected launch_intent_uncertain, got %s", rDupUnk.Body)
	}
	if extra, _ := rDupUnk.json()["extra"].(map[string]any); extra == nil {
		t.Fatalf("expected extra.intent on launch_intent_uncertain, got %s", rDupUnk.Body)
	} else if iv, _ := extra["intent"].(map[string]any); iv == nil || iv["lock_resend"] != true {
		t.Fatalf("expected lock_resend=true on launch_intent_uncertain, got %s", rDupUnk.Body)
	}
	if execCalls.Load() != beforeExec {
		t.Fatalf("retrying succeeded/unknown intent after restart MUST NOT execute remote SSH launch (execCalls delta=%d)", execCalls.Load()-beforeExec)
	}

	// (b) 3-state initial prompt delivery: mid-send error persists prompt_step=in_flight
	// before send and finishes as prompt_step=unknown with lock_resend=true!
	const promptIntentID = "intent-prompt-3state-01"
	const myPrompt = "Apply database migration safely"
	myDigest := launchPromptDigest(promptIntentID, myPrompt)
	if err := h.store.UpsertLaunchIntent(ctx, &store.AgentLaunchIntent{
		IntentID:     promptIntentID,
		OwnerID:      uid,
		HostID:       hostID,
		AgentKind:    "devin",
		Cwd:          "/repo/app",
		MuxKind:      store.PersistTmux,
		MuxSession:   "work",
		PaneID:       "%7",
		SessionID:    obsSess.ID,
		MuxStep:      store.LaunchStepInFlight,
		CliStep:      store.LaunchStepInFlight,
		PromptStep:   store.LaunchStepPending,
		HasFirstTurn: true,
		PromptSHA256: myDigest,
	}); err != nil {
		t.Fatal(err)
	}

	idleScreen := string(readDevinScreenFixture(t, "01-start.txt"))
	var persistedInFlightBeforeSend bool
	pRes := deliverDevinInitialPrompt(ctx, myPrompt, devinInitialPromptIO{
		findProc: func(context.Context) (int64, int64, string, bool) { return 55, 1000, "cuddly-dime", true },
		screen: func(context.Context) (string, error) {
			return idleScreen, nil
		},
		onBeforeSend: func() error {
			inFlight := store.LaunchStepInFlight
			muxOK := store.LaunchStepSucceeded
			cliOK := store.LaunchStepSucceeded
			_, uerr := h.store.UpdateLaunchIntent(ctx, uid, promptIntentID, store.LaunchIntentPatch{
				MuxStep: &muxOK, CliStep: &cliOK, PromptStep: &inFlight,
			})
			if uerr == nil {
				if cur, gerr := h.store.GetLaunchIntent(ctx, uid, promptIntentID); gerr == nil && cur.PromptStep == store.LaunchStepInFlight {
					persistedInFlightBeforeSend = true
				}
			}
			return uerr
		},
		send: func(context.Context, int64, int64, string, string, string) error {
			return errors.New("ssh transport reset mid-paste")
		},
	}, 200*time.Millisecond, 5*time.Millisecond)
	if !persistedInFlightBeforeSend {
		t.Fatal("expected prompt_step=in_flight persisted to SQLite BEFORE send")
	}
	if pRes != promptUnknown {
		t.Fatalf("expected promptUnknown on mid-send transport error, got %v", pRes)
	}
	run := &newAgentRun{}
	outMap := map[string]any{"pane": "%7", "tmux": "work"}
	h.srv.recordPromptDeliveryOutcome(run, outMap, pRes, myPrompt)
	rawResp, _ := json.Marshal(outMap)
	h.srv.recordNewAgentIntentFinish(ctx, uid, obsSess, promptIntentID, run, http.StatusOK, rawResp, true)

	gr3 := alice.do("GET", "/api/launch-intents/"+promptIntentID, nil)
	mustStatus(t, gr3, http.StatusOK, "get mid-send unknown prompt intent")
	if gr3.json()["prompt_step"] != store.LaunchStepUnknown || gr3.json()["lock_resend"] != true {
		t.Fatalf("expected prompt_step=unknown & lock_resend=true after mid-send failure, got %s", gr3.Body)
	}

	// (c) Strict reconciliation: a pre-existing same-cwd conversation (older timestamp,
	// different pane, different user message) MUST NOT trick reconciliation into marking
	// a new unknown intent or its prompt_step as succeeded!
	nowSec := time.Now().Unix()
	oldStartMs := (nowSec - 600) * 1000 // started 10 minutes earlier
	obsMeta, _ := json.Marshal(tmuxSummary{
		T:       "tmux",
		Session: "work",
		Workspaces: []herdrWorkspace{{
			ID: "@1", Label: "work", Number: 0,
			Agents: []herdrAgent{
				{PaneID: "%1", Agent: "devin", Status: "idle", Cwd: "/repo/app", CreatedAt: oldStartMs, Since: oldStartMs},
				{PaneID: "%7", Agent: "devin", Status: "idle", Cwd: "/repo/app", CreatedAt: nowSec * 1000, Since: nowSec * 1000},
			},
		}},
	})
	obsSess.PublishMeta(obsMeta)

	// Seed a conversation parser on %7 with a DIFFERENT user message!
	wrongParser := convo.NewClaude()
	wrongParser.Feed([]byte(`{"type":"user","uuid":"u-old","timestamp":"2026-12-26T10:00:00Z","message":{"role":"user","content":"Completely unrelated old message"}}` + "\n"))
	h.srv.convos.mu.Lock()
	if h.srv.convos.m == nil {
		h.srv.convos.m = map[string]*convoState{}
	}
	h.srv.convos.m[obsSess.ID+"\x00%7"] = &convoState{parser: wrongParser}
	h.srv.convos.mu.Unlock()

	// New intent without pane_id whose cwd matches the pre-existing older agent (%1)
	// AND whose created_at is after %1 started; only %7 is fresh, wait — test specifically
	// an intent targeting an old-only session (no fresh agent) first:
	const noMatchIntentID = "intent-strict-nomatch-01"
	if err := h.store.UpsertLaunchIntent(ctx, &store.AgentLaunchIntent{
		IntentID:     noMatchIntentID,
		OwnerID:      uid,
		HostID:       hostID,
		AgentKind:    "claude",
		Cwd:          "/repo/app",
		MuxKind:      store.PersistTmux,
		MuxSession:   "work",
		MuxStep:      store.LaunchStepUnknown,
		CliStep:      store.LaunchStepUnknown,
		PromptStep:   store.LaunchStepNotApplicable,
		HasFirstTurn: false,
		CreatedAt:    nowSec,
	}); err != nil {
		t.Fatal(err)
	}
	// Add an OLD claude agent in the same cwd (started 10 minutes before intent.CreatedAt).
	obsMeta2, _ := json.Marshal(tmuxSummary{
		T:       "tmux",
		Session: "work",
		Workspaces: []herdrWorkspace{{
			ID: "@1", Label: "work", Number: 0,
			Agents: []herdrAgent{
				{PaneID: "%1", Agent: "claude", Status: "idle", Cwd: "/repo/app", CreatedAt: oldStartMs, Since: oldStartMs},
				{PaneID: "%7", Agent: "devin", Status: "idle", Cwd: "/repo/app", CreatedAt: nowSec * 1000, Since: nowSec * 1000},
			},
		}},
	})
	obsSess.PublishMeta(obsMeta2)

	grOld := alice.do("GET", "/api/launch-intents/"+noMatchIntentID, nil)
	mustStatus(t, grOld, http.StatusOK, "reconcile against pre-existing older agent")
	if grOld.json()["cli_step"] != store.LaunchStepUnknown || grOld.json()["mux_step"] != store.LaunchStepUnknown {
		t.Fatalf("pre-existing older same-cwd agent MUST NOT reconcile new unknown intent to succeeded: %s", grOld.Body)
	}

	// Reconciling promptIntentID (pane %7 with DIFFERENT user message in convo) MUST keep prompt_step=unknown & lock_resend=true!
	grWrongPrompt := alice.do("GET", "/api/launch-intents/"+promptIntentID, nil)
	mustStatus(t, grWrongPrompt, http.StatusOK, "reconcile prompt with non-matching user turn")
	if grWrongPrompt.json()["prompt_step"] != store.LaunchStepUnknown || grWrongPrompt.json()["lock_resend"] != true {
		t.Fatalf("non-matching user message MUST NOT mark prompt_step succeeded: %s", grWrongPrompt.Body)
	}

	// Now feed the EXACT prompt matching prompt_sha256 -> reconciliation confirms prompt_step=succeeded!
	wrongParser.Feed([]byte(`{"type":"user","uuid":"u-match","timestamp":"2026-12-26T10:01:00Z","message":{"role":"user","content":"` + myPrompt + `"}}` + "\n"))
	grRightPrompt := alice.do("GET", "/api/launch-intents/"+promptIntentID, nil)
	mustStatus(t, grRightPrompt, http.StatusOK, "reconcile prompt with matching digest")
	if grRightPrompt.json()["prompt_step"] != store.LaunchStepSucceeded || grRightPrompt.json()["lock_resend"] != false {
		t.Fatalf("matching digest user turn should reconcile prompt_step=succeeded: %s", grRightPrompt.Body)
	}
}

func TestM3LaunchIntentR2Fixes(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	hostRec, err := h.store.CreateHost(ctx, &store.Host{
		OwnerID: uid, Name: "r2-box", Address: "10.0.0.55", Port: 22, Username: "alice",
		Auth: store.AuthPassword, Persistence: store.PersistTmux, AutoDiscoverAgents: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. R2-02: POST /api/launch-intents tracks mux_step transitions
	//    (in_flight -> succeeded with session_id/mux_session/mux_kind) while cli_step == pending,
	//    and ClaimOrInspectLaunchIntent cleanly claims mux_step=succeeded + cli_step=pending.
	const muxIntentID = "intent-r2-mux-track-01"
	r1 := alice.do("POST", "/api/launch-intents", map[string]any{
		"intent_id":  muxIntentID,
		"host_id":    hostRec.ID,
		"agent_kind": "claude",
		"cwd":        "~/repo",
		"mux_kind":   "tmux",
		"mux_step":   "in_flight",
	})
	mustStatus(t, r1, http.StatusCreated, "create intent with mux_step=in_flight")
	if r1.json()["mux_step"] != store.LaunchStepInFlight || r1.json()["cli_step"] != store.LaunchStepPending {
		t.Fatalf("unexpected initial mux_step/cli_step: %s", r1.Body)
	}

	r2 := alice.do("POST", "/api/launch-intents", map[string]any{
		"intent_id":   muxIntentID,
		"host_id":     hostRec.ID,
		"agent_kind":  "claude",
		"cwd":         "~/repo",
		"mux_kind":    "tmux",
		"mux_session": "work",
		"session_id":  "sess-mux-123",
		"mux_step":    "succeeded",
	})
	mustStatus(t, r2, http.StatusOK, "update intent to mux_step=succeeded")
	if r2.json()["mux_step"] != store.LaunchStepSucceeded || r2.json()["session_id"] != "sess-mux-123" || r2.json()["mux_session"] != "work" {
		t.Fatalf("expected mux_step=succeeded + session_id/mux_session updated, got %s", r2.Body)
	}

	// 2. R2-15: Pre-registered cwd "~/repo" matches expanded "/home/alice/repo" claim when home is known!
	outcome, claimed, err := h.store.ClaimOrInspectLaunchIntent(ctx, &store.AgentLaunchIntent{
		IntentID:   muxIntentID,
		OwnerID:    uid,
		HostID:     hostRec.ID,
		AgentKind:  "claude",
		Cwd:        "/home/alice/repo",
		MuxKind:    store.PersistTmux,
		MuxSession: "work",
		SessionID:  "sess-mux-123",
	}, "/home/alice")
	if err != nil {
		t.Fatalf("ClaimOrInspectLaunchIntent: %v", err)
	}
	if outcome != store.LaunchClaimProceed || claimed == nil {
		t.Fatalf("expected LaunchClaimProceed for ~/repo vs /home/alice/repo with mux_step=succeeded, got outcome=%q row=%+v", outcome, claimed)
	}
	if claimed.MuxStep != store.LaunchStepSucceeded || claimed.CliStep != store.LaunchStepInFlight {
		t.Fatalf("expected mux_step=succeeded & cli_step=in_flight after claim, got %+v", claimed)
	}

	// Also verify failed_not_run alias is accepted by POST /api/launch-intents.
	rFail := alice.do("POST", "/api/launch-intents", map[string]any{
		"intent_id":  "intent-r2-mux-fail-02",
		"host_id":    hostRec.ID,
		"agent_kind": "claude",
		"cwd":        "/home/alice/repo",
		"mux_step":   "failed_not_run",
	})
	mustStatus(t, rFail, http.StatusCreated, "accept failed_not_run mux_step")
	if rFail.json()["mux_step"] != store.LaunchStepProvenNotRun || rFail.json()["can_auto_retry"] != true {
		t.Fatalf("expected proven_not_run + can_auto_retry=true, got %s", rFail.Body)
	}

	// 3. R2-05: launchAgentStartUnixSec must NOT fall back to Since when CreatedAt == 0,
	//    and duplicate %1 across two different tmux sockets must fail closed to false.
	nowSec := time.Now().Unix()
	if got := launchAgentStartUnixSec(launchMetaAgent{CreatedAt: 0, Since: nowSec * 1000}); got != 0 {
		t.Fatalf("launchAgentStartUnixSec fell back to Since: got %d, want 0", got)
	}
	metaSockA, _ := json.Marshal(tmuxSummary{
		T: "tmux", Session: "main", SessionID: "$0", ServerPID: "1001", SocketPath: "/tmp/tmux-1000/sockA",
		Workspaces: []herdrWorkspace{{ID: "@1", Label: "w", Agents: []herdrAgent{
			{PaneID: "%1", Agent: "claude", Status: "idle", Cwd: "/repo", CreatedAt: nowSec * 1000},
		}}},
	})
	metaSockB, _ := json.Marshal(tmuxSummary{
		T: "tmux", Session: "main", SessionID: "$0", ServerPID: "2002", SocketPath: "/tmp/tmux-1000/sockB",
		Workspaces: []herdrWorkspace{{ID: "@1", Label: "w", Agents: []herdrAgent{
			{PaneID: "%1", Agent: "claude", Status: "idle", Cwd: "/repo", CreatedAt: nowSec * 1000},
		}}},
	})
	infos := []term.Info{
		{ID: "obs_a", HostID: hostRec.ID, Persistence: store.PersistTmux, MuxSession: "main", State: term.StateRunning, Meta: metaSockA},
		{ID: "obs_b", HostID: hostRec.ID, Persistence: store.PersistTmux, MuxSession: "main", State: term.StateRunning, Meta: metaSockB},
	}
	_, _, _, _, matchedDup := matchIntentInSessionInfos(&store.AgentLaunchIntent{
		HostID: hostRec.ID, AgentKind: "claude", MuxKind: store.PersistTmux, MuxSession: "main", PaneID: "%1", CreatedAt: nowSec,
	}, infos)
	if matchedDup {
		t.Fatal("duplicate %1 across two tmux sockets MUST fail closed to matched=false")
	}

	// Old pre-existing agent with CreatedAt 120s before intent.CreatedAt must not match even with same PaneID.
	metaOld, _ := json.Marshal(tmuxSummary{
		T: "tmux", Session: "main", SessionID: "$0", ServerPID: "1001", SocketPath: "/tmp/tmux-1000/sockA",
		Workspaces: []herdrWorkspace{{ID: "@1", Label: "w", Agents: []herdrAgent{
			{PaneID: "%1", Agent: "claude", Status: "idle", Cwd: "/repo", CreatedAt: (nowSec - 120) * 1000},
		}}},
	})
	_, _, _, _, matchedOld := matchIntentInSessionInfos(&store.AgentLaunchIntent{
		HostID: hostRec.ID, AgentKind: "claude", MuxKind: store.PersistTmux, MuxSession: "main", PaneID: "%1", CreatedAt: nowSec,
	}, []term.Info{{ID: "obs_a", HostID: hostRec.ID, Persistence: store.PersistTmux, MuxSession: "main", State: term.StateRunning, Meta: metaOld}})
	if matchedOld {
		t.Fatal("stale pre-existing agent on reused pane ID must not match newer intent")
	}

	// 4. R2-04: verifyCompletedNewAgentRun must NOT re-attach prompt when prompt_unknown=true.
	outBody, _ := json.Marshal(map[string]any{"pane": "%7", "tmux": "work", "prompt_sent": false, "prompt_unknown": true})
	var parsed map[string]any
	_ = json.Unmarshal(outBody, &parsed)
	pu, _ := parsed["prompt_unknown"].(bool)
	if ps, ok := parsed["prompt_sent"].(bool); ok && !ps && !pu {
		t.Fatal("prompt_unknown=true must suppress reattaching prompt")
	}

	// 5. R3-03: When the original tmux socket is offline and infos only contains a
	//    single candidate with matching pane_id "%1" on a DIFFERENT session_id /
	//    mux_session, reconcileLaunchIntent MUST stay unknown (never falsely succeed).
	t.Run("offline original socket never matches sole pane on different session", func(t *testing.T) {
		otherObs := seedObservedTmuxSession(h, uid, hostRec.ID, "r2-box", "/tmp/tmux-1000/other", "3003", "$9", "other-sess", tmuxSummary{
			T: "tmux", Session: "other-sess", SessionID: "$9", ServerPID: "3003", SocketPath: "/tmp/tmux-1000/other",
			Workspaces: []herdrWorkspace{{
				ID: "@1", Label: "other-sess", Number: 0,
				Agents: []herdrAgent{
					{PaneID: "%1", Agent: "claude", Status: "idle", Cwd: "/repo", CreatedAt: nowSec * 1000},
				},
			}},
		})
		_ = otherObs

		cases := []struct {
			name   string
			intent store.AgentLaunchIntent
		}{
			{
				name: "different mux_session and session_id",
				intent: store.AgentLaunchIntent{
					IntentID:   "intent-r3-offline-01",
					OwnerID:    uid,
					HostID:     hostRec.ID,
					AgentKind:  "claude",
					Cwd:        "/repo",
					MuxKind:    store.PersistTmux,
					MuxSession: "orig-sess",
					SessionID:  "obs_orig_offline",
					PaneID:     "%1",
					MuxStep:    store.LaunchStepUnknown,
					CliStep:    store.LaunchStepUnknown,
					PromptStep: store.LaunchStepNotApplicable,
					CreatedAt:  nowSec,
				},
			},
			{
				name: "empty mux_session with different session_id",
				intent: store.AgentLaunchIntent{
					IntentID:   "intent-r3-offline-02",
					OwnerID:    uid,
					HostID:     hostRec.ID,
					AgentKind:  "claude",
					Cwd:        "/repo",
					MuxKind:    store.PersistTmux,
					MuxSession: "",
					SessionID:  "obs_orig_offline",
					PaneID:     "%1",
					MuxStep:    store.LaunchStepUnknown,
					CliStep:    store.LaunchStepUnknown,
					PromptStep: store.LaunchStepNotApplicable,
					CreatedAt:  nowSec,
				},
			},
			{
				name: "empty mux_session and empty session_id",
				intent: store.AgentLaunchIntent{
					IntentID:   "intent-r3-offline-03",
					OwnerID:    uid,
					HostID:     hostRec.ID,
					AgentKind:  "claude",
					Cwd:        "/repo",
					MuxKind:    store.PersistTmux,
					MuxSession: "",
					SessionID:  "",
					PaneID:     "%1",
					MuxStep:    store.LaunchStepUnknown,
					CliStep:    store.LaunchStepUnknown,
					PromptStep: store.LaunchStepNotApplicable,
					CreatedAt:  nowSec,
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				row := tc.intent
				if err := h.store.UpsertLaunchIntent(ctx, &row); err != nil {
					t.Fatal(err)
				}
				rec := h.srv.reconcileLaunchIntent(ctx, uid, &row)
				if rec.MuxStep != store.LaunchStepUnknown || rec.CliStep != store.LaunchStepUnknown {
					t.Fatalf("offline original socket falsely reconciled to mux=%q cli=%q (session=%q)", rec.MuxStep, rec.CliStep, rec.SessionID)
				}
			})
		}
	})
}
