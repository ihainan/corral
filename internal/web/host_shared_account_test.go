package web

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/ihainan/corral/internal/store"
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
		"name": "gpu-a", "address": "10.0.0.5", "port": 22, "username": "dev", "auth": "ask",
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
		"name": "gpu-a-dup", "address": "10.0.0.5", "port": 22, "username": "dev", "auth": "ask",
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
		"name": "gpu-bob-own", "address": "10.0.0.5", "port": 22, "username": "bob", "auth": "ask",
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
		"name": "gpu-bob-shared", "address": "10.0.0.5", "port": 22, "username": "dev", "auth": "ask",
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
