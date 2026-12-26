package web

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

func TestHostSharedAccountNoticeFlag(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")

	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	bobUser, err := h.store.UserByName(context.Background(), "bob")
	if err != nil {
		t.Fatal(err)
	}

	// Alice creates a host and pins its SSH host key.
	rA := alice.do("POST", "/api/hosts", map[string]any{
		"name": "gpu-a", "address": "10.0.0.5", "port": 22, "username": "dev", "auth": "password", "password": "test-pass",
	})
	mustStatus(t, rA, http.StatusCreated, "alice host")
	hostAID := int64(rA.json()["id"].(float64))
	if err := h.store.PinHostKey(context.Background(), aliceUser.ID, hostAID, &store.HostKey{
		KeyType: "ssh-ed25519", KeyData: []byte("k1"), Fingerprint: "SHA256:sharedfp1",
	}); err != nil {
		t.Fatal(err)
	}

	// Alone (or with a second host of Alice's own): shared_account is false.
	rA2 := alice.do("POST", "/api/hosts", map[string]any{
		"name": "gpu-a-dup", "address": "10.0.0.5", "port": 22, "username": "dev", "auth": "password", "password": "test-pass",
	})
	mustStatus(t, rA2, http.StatusCreated, "alice second host")
	hostA2ID := int64(rA2.json()["id"].(float64))
	_ = h.store.PinHostKey(context.Background(), aliceUser.ID, hostA2ID, &store.HostKey{
		KeyType: "ssh-ed25519", KeyData: []byte("k1"), Fingerprint: "SHA256:sharedfp1",
	})
	g1 := alice.do("GET", "/api/hosts/"+strconv.FormatInt(hostAID, 10), nil)
	mustStatus(t, g1, http.StatusOK, "get alice host alone")
	if shared, _ := g1.json()["shared_account"].(bool); shared {
		t.Fatalf("expected shared_account=false when only alice binds host, got true (%s)", g1.Body)
	}

	// Bob binds the same machine with a DIFFERENT Linux account: still false.
	rB1 := bob.do("POST", "/api/hosts", map[string]any{
		"name": "gpu-bob-own", "address": "10.0.0.5", "port": 22, "username": "bob", "auth": "password", "password": "test-pass",
	})
	mustStatus(t, rB1, http.StatusCreated, "bob different linux user")
	hostB1ID := int64(rB1.json()["id"].(float64))
	_ = h.store.PinHostKey(context.Background(), bobUser.ID, hostB1ID, &store.HostKey{
		KeyType: "ssh-ed25519", KeyData: []byte("k1"), Fingerprint: "SHA256:sharedfp1",
	})
	g2 := alice.do("GET", "/api/hosts/"+strconv.FormatInt(hostAID, 10), nil)
	mustStatus(t, g2, http.StatusOK, "get alice host with bob separate linux user")
	if shared, _ := g2.json()["shared_account"].(bool); shared {
		t.Fatalf("expected shared_account=false for different linux username, got true (%s)", g2.Body)
	}

	// Bob binds the SAME machine AND SAME Linux account ("dev"): shared_account becomes true for both.
	rB2 := bob.do("POST", "/api/hosts", map[string]any{
		"name": "gpu-bob-shared", "address": "10.0.0.5", "port": 22, "username": "dev", "auth": "password", "password": "test-pass",
	})
	mustStatus(t, rB2, http.StatusCreated, "bob shared linux user")
	hostB2ID := int64(rB2.json()["id"].(float64))
	_ = h.store.PinHostKey(context.Background(), bobUser.ID, hostB2ID, &store.HostKey{
		KeyType: "ssh-ed25519", KeyData: []byte("k1"), Fingerprint: "SHA256:sharedfp1",
	})
	g3 := alice.do("GET", "/api/hosts/"+strconv.FormatInt(hostAID, 10), nil)
	mustStatus(t, g3, http.StatusOK, "get alice host shared")
	if shared, _ := g3.json()["shared_account"].(bool); !shared {
		t.Fatalf("expected shared_account=true when bob binds same (fingerprint, username), got %s", g3.Body)
	}
	g4 := bob.do("GET", "/api/hosts/"+strconv.FormatInt(hostB2ID, 10), nil)
	mustStatus(t, g4, http.StatusOK, "get bob host shared")
	if shared, _ := g4.json()["shared_account"].(bool); !shared {
		t.Fatalf("expected shared_account=true for bob too, got %s", g4.Body)
	}
}

func TestHostSharedAccountNotRevealedOnFailedLogin(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")

	srv := testutil.StartSSHServer(t, "dev", "right-secret", t.TempDir())

	// Alice registers the host and logs in successfully (pins host key).
	rA := alice.do("POST", "/api/hosts", map[string]any{
		"name": "srv-a", "address": "127.0.0.1", "port": srv.Addr.Port, "username": "dev", "auth": "password", "password": "right-secret",
	})
	mustStatus(t, rA, http.StatusCreated, "alice create host")
	hostAID := int64(rA.json()["id"].(float64))

	openA := alice.do("POST", "/api/sessions", map[string]any{
		"host_id": hostAID, "open": map[string]any{"kind": "shell"},
	})
	mustStatus(t, openA, http.StatusCreated, "alice login")
	if sid, _ := openA.json()["id"].(string); sid != "" {
		t.Cleanup(func() { alice.do("DELETE", "/api/sessions/"+sid, nil) })
	}

	hkA := alice.do("GET", "/api/hosts/"+strconv.FormatInt(hostAID, 10)+"/hostkey", nil)
	mustStatus(t, hkA, http.StatusOK, "alice hostkey")
	if pinned, _ := hkA.json()["pinned"].(bool); !pinned {
		t.Fatalf("expected alice hostkey pinned=true after valid login, got %s", hkA.Body)
	}

	// Bob registers the same address+username and attempts login with a WRONG password.
	rB := bob.do("POST", "/api/hosts", map[string]any{
		"name": "srv-b", "address": "127.0.0.1", "port": srv.Addr.Port, "username": "dev", "auth": "password", "password": "wrong-password",
	})
	mustStatus(t, rB, http.StatusCreated, "bob create host")
	hostBID := int64(rB.json()["id"].(float64))

	badOpen := bob.do("POST", "/api/sessions", map[string]any{
		"host_id": hostBID, "open": map[string]any{"kind": "shell"},
	})
	mustStatus(t, badOpen, http.StatusUnprocessableEntity, "bob wrong password")

	// Failed login must NOT pin Bob's host key or reveal shared_account.
	hkB1 := bob.do("GET", "/api/hosts/"+strconv.FormatInt(hostBID, 10)+"/hostkey", nil)
	mustStatus(t, hkB1, http.StatusOK, "bob hostkey after failed login")
	if pinned, _ := hkB1.json()["pinned"].(bool); pinned {
		t.Fatalf("expected bob hostkey pinned=false after failed login, got %s", hkB1.Body)
	}

	gB1 := bob.do("GET", "/api/hosts/"+strconv.FormatInt(hostBID, 10), nil)
	mustStatus(t, gB1, http.StatusOK, "get bob host after failed login")
	if shared, _ := gB1.json()["shared_account"].(bool); shared {
		t.Fatalf("expected shared_account=false after failed login, got true (%s)", gB1.Body)
	}
	gA1 := alice.do("GET", "/api/hosts/"+strconv.FormatInt(hostAID, 10), nil)
	mustStatus(t, gA1, http.StatusOK, "get alice host after bob failed login")
	if shared, _ := gA1.json()["shared_account"].(bool); shared {
		t.Fatalf("expected alice shared_account=false after bob failed login, got true (%s)", gA1.Body)
	}

	// Once Bob updates to the right password and authenticates successfully, host key is pinned and shared_account becomes true for both.
	updB := bob.do("PUT", "/api/hosts/"+strconv.FormatInt(hostBID, 10), map[string]any{
		"name": "srv-b", "address": "127.0.0.1", "port": srv.Addr.Port, "username": "dev", "auth": "password", "password": "right-secret",
	})
	mustStatus(t, updB, http.StatusOK, "bob update password")
	goodOpen := bob.do("POST", "/api/sessions", map[string]any{
		"host_id": hostBID, "open": map[string]any{"kind": "shell"},
	})
	mustStatus(t, goodOpen, http.StatusCreated, "bob valid login")
	if sid, _ := goodOpen.json()["id"].(string); sid != "" {
		t.Cleanup(func() { bob.do("DELETE", "/api/sessions/"+sid, nil) })
	}

	hkB2 := bob.do("GET", "/api/hosts/"+strconv.FormatInt(hostBID, 10)+"/hostkey", nil)
	mustStatus(t, hkB2, http.StatusOK, "bob hostkey after valid login")
	if pinned, _ := hkB2.json()["pinned"].(bool); !pinned {
		t.Fatalf("expected bob hostkey pinned=true after valid login, got %s", hkB2.Body)
	}

	gB2 := bob.do("GET", "/api/hosts/"+strconv.FormatInt(hostBID, 10), nil)
	mustStatus(t, gB2, http.StatusOK, "get bob host after valid login")
	if shared, _ := gB2.json()["shared_account"].(bool); !shared {
		t.Fatalf("expected shared_account=true for bob after both authenticated, got %s", gB2.Body)
	}
	gA2 := alice.do("GET", "/api/hosts/"+strconv.FormatInt(hostAID, 10), nil)
	mustStatus(t, gA2, http.StatusOK, "get alice host after both authenticated")
	if shared, _ := gA2.json()["shared_account"].(bool); !shared {
		t.Fatalf("expected shared_account=true for alice after both authenticated, got %s", gA2.Body)
	}
}
