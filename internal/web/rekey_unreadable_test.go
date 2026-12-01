package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/vault"
)

func TestUnreadableCredentialMarksHostAndRefusesConnectCleanly(t *testing.T) {
	h := newHarness(t)
	a := h.member(h.admin(), "alice")
	srv := h.sshServer(t.TempDir())

	// Create a password host under the original master key.
	r := a.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "box-pw"}))
	mustStatus(t, r, http.StatusCreated, "create pw host")
	pwHostID := int64(r.json()["id"].(float64))

	// Create a key host under the original master key.
	r = a.do("POST", "/api/credentials", map[string]any{"name": "k1", "mode": "generate"})
	mustStatus(t, r, http.StatusCreated, "create key")
	keyID := int64(r.json()["id"].(float64))
	r = a.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "box-key", "auth": "key", "credential_id": keyID, "password": ""}))
	mustStatus(t, r, http.StatusCreated, "create key host")
	keyHostID := int64(r.json()["id"].(float64))

	// Create an ask-password host (no stored credential).
	r = a.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "box-ask", "auth": "ask", "password": ""}))
	mustStatus(t, r, http.StatusCreated, "create ask host")
	askHostID := int64(r.json()["id"].(float64))

	// Swap the server vault to an unrelated key pair (neither matches original key).
	vOther, err := vault.New(bytes.Repeat([]byte{0x91}, 32), bytes.Repeat([]byte{0x92}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h.srv.vault = vOther

	// GET /api/hosts marks the two saved-credential hosts unreadable, not the ask host.
	r = a.do("GET", "/api/hosts", nil)
	mustStatus(t, r, http.StatusOK, "list hosts")
	var list []map[string]any
	if err := json.Unmarshal(r.Body, &list); err != nil {
		t.Fatal(err)
	}
	byID := map[int64]map[string]any{}
	for _, item := range list {
		byID[int64(item["id"].(float64))] = item
	}
	if byID[pwHostID]["credential_unreadable"] != true {
		t.Fatalf("pw host should be credential_unreadable: %v", byID[pwHostID])
	}
	if byID[keyHostID]["credential_unreadable"] != true {
		t.Fatalf("key host should be credential_unreadable: %v", byID[keyHostID])
	}
	if byID[askHostID]["credential_unreadable"] == true {
		t.Fatalf("ask host must not be credential_unreadable: %v", byID[askHostID])
	}

	// GET /api/hosts/{id} also reports credential_unreadable.
	r = a.do("GET", "/api/hosts/"+strconv.FormatInt(pwHostID, 10), nil)
	mustStatus(t, r, http.StatusOK, "get host")
	if r.json()["credential_unreadable"] != true {
		t.Fatalf("GET host missing credential_unreadable: %v", r.json())
	}

	// Opening a session returns 409 credential_unreadable (not 500, and no plaintext).
	r = a.do("POST", "/api/sessions", map[string]any{"host_id": pwHostID})
	mustStatus(t, r, http.StatusConflict, "open unreadable host")
	if r.json()["error"] != "credential_unreadable" {
		t.Fatalf("want credential_unreadable, got %v", r.json())
	}
	if strings.Contains(string(r.Body), "alice-pass") {
		t.Fatalf("response leaked password")
	}

	// Testing connection with stored password returns 409 credential_unreadable on field password.
	r = a.do("POST", "/api/hosts/test", checkForm(srv.Addr.Port, map[string]any{"id": pwHostID, "password": ""}))
	mustStatus(t, r, http.StatusConflict, "test unreadable host")
	extra, _ := r.json()["extra"].(map[string]any)
	if r.json()["error"] != "credential_unreadable" || extra["field"] != "password" {
		t.Fatalf("unexpected test response: %v", r.json())
	}

	// Re-entering a password clears credential_unreadable immediately.
	r = a.do("PUT", "/api/hosts/"+strconv.FormatInt(pwHostID, 10), checkForm(srv.Addr.Port, map[string]any{"name": "box-pw", "password": "alice-pass"}))
	mustStatus(t, r, http.StatusOK, "update password")
	if r.json()["credential_unreadable"] == true {
		t.Fatalf("re-entered password should clear credential_unreadable: %v", r.json())
	}
}
