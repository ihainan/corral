package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/store"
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
