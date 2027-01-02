package web

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

type stubWebSSH struct {
	bindings map[int64][2]string
}

func (s *stubWebSSH) AcquireSSH(context.Context, int64, int64) (*ssh.Client, func(), string, string, error) {
	return nil, nil, "", "", gw.ErrNotConnected
}

func (s *stubWebSSH) HostBinding(_ context.Context, _ int64, hostID int64) (string, string, error) {
	if b, ok := s.bindings[hostID]; ok {
		return b[0], b[1], nil
	}
	return "", "", nil
}

func (s *stubWebSSH) UserLabel(context.Context, int64) string { return "admin" }

// TestCorraldAutoScopeRound3_HTTPBaseHashAndOpInProgress verifies the HTTP API
// contract for Round 3 Item A (op_in_progress keeps pending item retryable) and
// Item B (Status + /api/corrald/notices expose base_manifest_hash and /update
// rejects stale or missing base_manifest_hash with 409 manifest_changed).
func TestCorraldAutoScopeRound3_HTTPBaseHashAndOpInProgress(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.GatewayID = "gw-r3.local"
	})
	admin := h.admin()
	ctx := context.Background()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	hostRec, err := h.store.CreateHost(ctx, &store.Host{
		OwnerID: uid, Name: "r3-box", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = h.store.RecordSSHVerified(ctx, hostRec.ID, "fp-r3", "alice")

	baseM := proto.DefaultManifest()
	baseJSON, _ := proto.MarshalManifest(baseM)
	baseHash, _ := proto.ManifestSHA256(baseM)

	narrowerM := proto.DefaultManifest()
	narrowerM.Actions = []string{proto.ActionAnswerCard}
	narrowerJSON, _ := proto.MarshalManifest(narrowerM)
	narrowerHash, _ := proto.ManifestSHA256(narrowerM)

	targetM := proto.DefaultManifest()
	targetM.Writes = append(targetM.Writes, "r3-write")
	targetHash, _ := proto.ManifestSHA256(targetM)

	_ = h.store.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hostRec.ID, State: gw.StateRunning, BoundFingerprint: "fp-r3", BoundUsername: "alice",
		BoundGateway: "gw-r3.local", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
	})

	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      &gw.Dist{Version: "0.3.2", Release: 2000, Manifest: targetM, ManifestHash: targetHash},
		GatewayID: "gw-r3.local",
		SSH:       &stubWebSSH{bindings: map[int64][2]string{hostRec.ID: {"alice", "fp-r3"}}},
	}))
	t.Cleanup(func() { h.srv.CorraldManager().Close() })

	// 1. Both GET /api/hosts/{id}/corrald and GET /api/corrald/notices expose base_manifest_hash.
	stRes := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hostRec.ID), nil)
	mustStatus(t, stRes, http.StatusOK, "status")
	sc, _ := stRes.json()["scope_change"].(map[string]any)
	if sc == nil || sc["manifest_hash"] != targetHash || sc["base_manifest_hash"] != baseHash {
		t.Fatalf("unexpected status scope_change: %+v", sc)
	}

	nr := admin.do("GET", "/api/corrald/notices", nil)
	mustStatus(t, nr, http.StatusOK, "notices")
	pending, _ := nr.json()["scope_changes"].([]any)
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending scope_change, got %+v", pending)
	}
	p0, _ := pending[0].(map[string]any)
	if p0["manifest_hash"] != targetHash || p0["base_manifest_hash"] != baseHash {
		t.Fatalf("unexpected notices scope_change: %+v", p0)
	}

	// 2. Simulate another tab modifying stored consented manifest to narrowerM.
	_ = h.store.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hostRec.ID, State: gw.StateRunning, BoundFingerprint: "fp-r3", BoundUsername: "alice",
		BoundGateway: "gw-r3.local", ManifestJSON: string(narrowerJSON), Version: "0.3.1", Release: 1000,
	})

	// Stale base_manifest_hash -> 409 manifest_changed!
	staleRes := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/update", hostRec.ID), map[string]any{
		"manifest_hash":      targetHash,
		"base_manifest_hash": baseHash,
	})
	if staleRes.Status != http.StatusConflict || staleRes.code() != "manifest_changed" {
		t.Fatalf("stale base_manifest_hash: got %d %s, want 409 manifest_changed", staleRes.Status, staleRes.Body)
	}

	// Missing base_manifest_hash -> 409 manifest_changed!
	missingBaseRes := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/update", hostRec.ID), map[string]any{
		"manifest_hash": targetHash,
	})
	if missingBaseRes.Status != http.StatusConflict || missingBaseRes.code() != "manifest_changed" {
		t.Fatalf("missing base_manifest_hash: got %d %s, want 409 manifest_changed", missingBaseRes.Status, missingBaseRes.Body)
	}

	// Reload shows updated base_manifest_hash = narrowerHash.
	stRes2 := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hostRec.ID), nil)
	mustStatus(t, stRes2, http.StatusOK, "status reloaded")
	sc2, _ := stRes2.json()["scope_change"].(map[string]any)
	if sc2 == nil || sc2["base_manifest_hash"] != narrowerHash {
		t.Fatalf("expected reloaded base_manifest_hash %q, got %+v", narrowerHash, sc2)
	}

	// 3. While another op is active on the same account, /update returns 409 op_in_progress!
	peerHost, err := h.store.CreateHost(ctx, &store.Host{
		OwnerID: uid, Name: "r3-peer", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	activeOp := &store.CorraldOp{
		ID:         "acct-busy-op",
		HostID:     peerHost.ID,
		AccountKey: store.CorraldAccountKey("fp-r3", "alice"),
		Kind:       gw.OpUpdate,
		State:      gw.OpRunning,
		Step:       "upload",
		CreatedBy:  uid,
	}
	if err := h.store.CreateCorraldOp(ctx, activeOp, false); err != nil {
		t.Fatalf("create blocking op: %v", err)
	}
	busyRes := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/update", hostRec.ID), map[string]any{
		"manifest_hash":      targetHash,
		"base_manifest_hash": narrowerHash,
	})
	if busyRes.Status != http.StatusConflict || busyRes.code() != "op_in_progress" {
		t.Fatalf("busy account submit: got %d %s, want 409 op_in_progress", busyRes.Status, busyRes.Body)
	}

	// Release blocking op -> retrying with the exact same hashes succeeds (202 Accepted)!
	activeOp.State = gw.OpDone
	_, _ = h.store.UpdateCorraldOpIfActive(ctx, activeOp)
	okRes := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/update", hostRec.ID), map[string]any{
		"manifest_hash":      targetHash,
		"base_manifest_hash": narrowerHash,
	})
	mustStatus(t, okRes, http.StatusAccepted, "retry consent after op finishes")
	_ = h.srv.CorraldManager().WaitOpsIdle(ctx)
}
