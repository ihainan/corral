package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/store"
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

	// Seed a legacy ask-password host (no stored credential).
	askSeed, err := h.store.CreateHost(t.Context(), &store.Host{
		OwnerID: h.userID(a), Name: "box-ask", Address: "127.0.0.1", Port: srv.Addr.Port, Username: "alice", Auth: store.AuthAsk, Persistence: store.PersistTmux,
	})
	if err != nil {
		t.Fatalf("seed legacy ask host: %v", err)
	}
	askHostID := askSeed.ID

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

func TestJumpHostUnreadableCredentialReturns409AndTestReportsJump(t *testing.T) {
	h := newHarness(t)
	a := h.member(h.admin(), "alice")
	srv := h.sshServer(t.TempDir())

	// Create jump host with a saved password under the original master key.
	r := a.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "bastion-box"}))
	mustStatus(t, r, http.StatusCreated, "create jump host")
	jumpID := int64(r.json()["id"].(float64))

	// Create target host pointing through bastion-box.
	r = a.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{
		"name":         "inner-box",
		"jump_host_id": jumpID,
	}))
	mustStatus(t, r, http.StatusCreated, "create target host")
	targetID := int64(r.json()["id"].(float64))

	// Swap vault so bastion-box's stored credential cannot be decrypted, then
	// re-enter inner-box's password under the new vault so ONLY the jump host is unreadable.
	vOther, err := vault.New(bytes.Repeat([]byte{0x95}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h.srv.vault = vOther
	r = a.do("PUT", "/api/hosts/"+strconv.FormatInt(targetID, 10), checkForm(srv.Addr.Port, map[string]any{
		"name":         "inner-box",
		"jump_host_id": jumpID,
		"password":     "alice-pass",
	}))
	mustStatus(t, r, http.StatusOK, "re-seal target password under new vault")

	// Opening a session through the unreadable jump host returns 409 credential_unreadable
	// pointing at the jump host (not errJumpNoCredential / 400).
	r = a.do("POST", "/api/sessions", map[string]any{"host_id": targetID})
	mustStatus(t, r, http.StatusConflict, "open via unreadable jump host")
	j := r.json()
	extra, _ := j["extra"].(map[string]any)
	if j["error"] != "credential_unreadable" || int64(extra["jump_host_id"].(float64)) != jumpID || extra["jump_host_name"] != "bastion-box" {
		t.Fatalf("unexpected jump open error: %v", j)
	}

	// Testing connection through the unreadable jump host returns stage=jump,
	// reason=credential_unreadable, with jump_host_id and jump_host_name.
	r = a.do("POST", "/api/hosts/test", checkForm(srv.Addr.Port, map[string]any{
		"id":           targetID,
		"jump_host_id": jumpID,
		"password":     "",
	}))
	mustStatus(t, r, http.StatusOK, "test via unreadable jump host")
	tj := r.json()
	if tj["ok"] != false || tj["stage"] != "jump" || tj["reason"] != "credential_unreadable" ||
		int64(tj["jump_host_id"].(float64)) != jumpID || tj["jump_host_name"] != "bastion-box" {
		t.Fatalf("unexpected jump test response: %v", tj)
	}
}

func TestTranslateSaveWithoutKeyChangeDoesNotOverwriteRekeyedCiphertext(t *testing.T) {
	h := newHarness(t)
	a := h.member(h.admin(), "alice")
	ctx := context.Background()

	// Save initial translate config with an API key under the original vault.
	r := a.do("PUT", "/api/me/translate", map[string]any{
		"enabled":     true,
		"mode":        "translate",
		"target_lang": "zh-CN",
		"base_url":    "https://api.example.com/v1",
		"model":       "gpt-test",
		"api_key":     "sk-keep-me-12345",
	})
	mustStatus(t, r, http.StatusOK, "save initial translate config")

	me := a.do("GET", "/api/me", nil).json()
	uid := int64(me["id"].(float64))

	// Rotate vault to a new key and rekey the translate config row directly in the store
	// (simulating `corral rekey` finishing right before a non-key settings save).
	newKey := bytes.Repeat([]byte{0x77}, 32)
	vNew, err := vault.New(newKey)
	if err != nil {
		t.Fatal(err)
	}
	before, err := h.srv.store.TranslateConfigOf(ctx, uid)
	if err != nil || before == nil {
		t.Fatalf("TranslateConfigOf: %v %v", before, err)
	}
	aad := (store.SealedSecret{Table: store.SealedKindTranslate, ID: uid, OwnerID: uid}).AAD()
	plain, err := h.srv.vault.Open(vault.Sealed{Ciphertext: before.Ciphertext, WrappedKey: before.WrappedKey, KeyID: before.KeyID}, aad)
	if err != nil {
		t.Fatal(err)
	}
	rekeyed, err := vNew.Seal(plain, aad)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := h.srv.store.ReplaceSealedSecret(ctx, store.SealedSecret{
		Table: store.SealedKindTranslate, ID: uid, OwnerID: uid,
		Ciphertext: before.Ciphertext, WrappedKey: before.WrappedKey, KeyID: before.KeyID,
	}, rekeyed.Ciphertext, rekeyed.WrappedKey, rekeyed.KeyID)
	if err != nil || !ok {
		t.Fatalf("ReplaceSealedSecret: ok=%v err=%v", ok, err)
	}

	// Update translate settings WITHOUT changing api_key (server still holds old vault in memory,
	// or user saved metadata without passing a new key): ciphertext columns must NOT be overwritten.
	r = a.do("PUT", "/api/me/translate", map[string]any{
		"enabled":     true,
		"mode":        "translate",
		"target_lang": "en",
		"base_url":    "https://api.example.com/v1",
		"model":       "gpt-test-2",
	})
	mustStatus(t, r, http.StatusOK, "save translate metadata only")

	after, err := h.srv.store.TranslateConfigOf(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if after.KeyID != vNew.CurrentKeyID() || !bytes.Equal(after.Ciphertext, rekeyed.Ciphertext) {
		t.Fatalf("metadata-only save overwrote rekeyed ciphertext: key_id=%q want %q", after.KeyID, vNew.CurrentKeyID())
	}
	if after.Model != "gpt-test-2" || after.TargetLang != "en" {
		t.Fatalf("metadata fields not updated: %+v", after)
	}
	opened, err := vNew.Open(vault.Sealed{Ciphertext: after.Ciphertext, WrappedKey: after.WrappedKey, KeyID: after.KeyID}, aad)
	if err != nil || string(opened) != "sk-keep-me-12345" {
		t.Fatalf("new-key open failed: %q %v", opened, err)
	}
}
