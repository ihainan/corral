package web

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/store"
)

func generateEncryptedOpenSSHKey(t *testing.T, passphrase string) string {
	t.Helper()
	_, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(sk, "test@corral", []byte(passphrase))
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(block))
}

// B05: Importing an encrypted private key with a wrong passphrase must be
// classified as wrong_passphrase on the passphrase field, not invalid_private_key.
func TestCredentialImportPassphraseErrors(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	encKey := generateEncryptedOpenSSHKey(t, "correct-horse")

	cases := []struct {
		name       string
		key        string
		passphrase string
		wantStatus int
		wantField  string
		wantReason string
	}{
		{
			name:       "missing passphrase",
			key:        encKey,
			passphrase: "",
			wantStatus: http.StatusUnprocessableEntity,
			wantField:  "passphrase",
			wantReason: "missing_passphrase",
		},
		{
			name:       "wrong passphrase",
			key:        encKey,
			passphrase: "wrong-passphrase",
			wantStatus: http.StatusUnprocessableEntity,
			wantField:  "passphrase",
			wantReason: "wrong_passphrase",
		},
		{
			name:       "valid encrypted key and passphrase",
			key:        encKey,
			passphrase: "correct-horse",
			wantStatus: http.StatusCreated,
		},
		{
			name:       "invalid key with passphrase still blames private_key",
			key:        "not a key at all",
			passphrase: "some-passphrase",
			wantStatus: http.StatusUnprocessableEntity,
			wantField:  "private_key",
			wantReason: "invalid_private_key",
		},
		{
			name:       "invalid key without passphrase blames private_key",
			key:        "not a key at all",
			passphrase: "",
			wantStatus: http.StatusUnprocessableEntity,
			wantField:  "private_key",
			wantReason: "invalid_private_key",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := alice.do("POST", "/api/credentials", map[string]any{
				"name":        "k-" + tc.name,
				"mode":        "import",
				"private_key": tc.key,
				"passphrase":  tc.passphrase,
			})
			mustStatus(t, r, tc.wantStatus, tc.name)
			if tc.wantStatus == http.StatusCreated {
				return
			}
			extra, _ := r.json()["extra"].(map[string]any)
			if got := extra["field"]; got != tc.wantField {
				t.Fatalf("field = %v, want %q (body=%s)", got, tc.wantField, r.Body)
			}
			if got := extra["reason"]; got != tc.wantReason {
				t.Fatalf("reason = %v, want %q (body=%s)", got, tc.wantReason, r.Body)
			}
		})
	}
}

// B10, B17, D14: First-use fingerprint verification stops before sending
// credentials; confirming yields a host_key_token that pins the key on save,
// immediately enabling jump-host usage and accurate shared_account reporting.
func TestFirstUseFingerprintVerificationAndPinOnSave(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")
	srv := h.sshServer(t.TempDir())
	wantFP := ssh.FingerprintSHA256(srv.HostKey)

	// 1. Test with verify_first_use=true must stop BEFORE sending the password.
	before := srv.Attempts()
	r := alice.do("POST", "/api/hosts/test", map[string]any{
		"address":          "127.0.0.1",
		"port":             srv.Addr.Port,
		"username":         "alice",
		"auth":             "password",
		"password":         "alice-pass",
		"verify_first_use": true,
	})
	mustStatus(t, r, http.StatusOK, "first-use test")
	got := r.json()
	if got["ok"] != false || got["stage"] != "hostkey" || got["reason"] != "unknown" || got["fingerprint"] != wantFP {
		t.Fatalf("expected hostkey/unknown with fp %s, got %s", wantFP, r.Body)
	}
	if srv.Attempts() != before {
		t.Fatalf("credentials were sent before fingerprint confirmation (%d attempts)", srv.Attempts()-before)
	}

	// 2. Confirming with accept_fingerprint authenticates and issues host_key_token.
	r = alice.do("POST", "/api/hosts/test", map[string]any{
		"address":            "127.0.0.1",
		"port":               srv.Addr.Port,
		"username":           "alice",
		"auth":               "password",
		"password":           "alice-pass",
		"verify_first_use":   true,
		"accept_fingerprint": wantFP,
	})
	mustStatus(t, r, http.StatusOK, "confirmed test")
	got = r.json()
	tok, _ := got["host_key_token"].(string)
	if got["ok"] != true || tok == "" {
		t.Fatalf("expected ok=true and non-empty host_key_token, got %s", r.Body)
	}

	// 3. Saving with host_key_token pins the key immediately (host_key_trusted=true).
	r = alice.do("POST", "/api/hosts", map[string]any{
		"name":           "bastion",
		"address":        "127.0.0.1",
		"port":           srv.Addr.Port,
		"username":       "alice",
		"auth":           "password",
		"password":       "alice-pass",
		"host_key_token": tok,
	})
	mustStatus(t, r, http.StatusCreated, "create with token")
	created := r.json()
	jumpID := int64(created["id"].(float64))
	if trusted, _ := created["host_key_trusted"].(bool); !trusted {
		t.Fatalf("expected host_key_trusted=true after saving with host_key_token, got %s", r.Body)
	}
	hk := alice.do("GET", fmt.Sprintf("/api/hosts/%d/hostkey", jumpID), nil)
	mustStatus(t, hk, http.StatusOK, "get pinned hostkey")
	if pinned, _ := hk.json()["pinned"].(bool); !pinned {
		t.Fatalf("expected host key pinned immediately, got %s", hk.Body)
	}

	// 4. B17: Because bastion was pinned on save, it immediately works as a jump host!
	innerSrv := h.sshServer(t.TempDir())
	r = alice.do("POST", "/api/hosts/test", map[string]any{
		"address":      "localhost",
		"port":         innerSrv.Addr.Port,
		"username":     "alice",
		"auth":         "password",
		"password":     "alice-pass",
		"jump_host_id": jumpID,
	})
	mustStatus(t, r, http.StatusOK, "test through newly saved jump host")
	if r.json()["ok"] != true {
		t.Fatalf("expected jump host pinned on save to work immediately, got %s", r.Body)
	}

	// 5. D14: Bob testing with valid credentials and saving with token receives shared_account=true on create.
	r = bob.do("POST", "/api/hosts/test", map[string]any{
		"address":            "127.0.0.1",
		"port":               srv.Addr.Port,
		"username":           "alice",
		"auth":               "password",
		"password":           "alice-pass",
		"verify_first_use":   true,
		"accept_fingerprint": wantFP,
	})
	mustStatus(t, r, http.StatusOK, "bob test")
	bobTest := r.json()
	if shared, _ := bobTest["shared_account"].(bool); !shared {
		t.Fatalf("expected shared_account=true on verified test, got %s", r.Body)
	}
	bobTok, _ := bobTest["host_key_token"].(string)
	r = bob.do("POST", "/api/hosts", map[string]any{
		"name":           "bob-shared",
		"address":        "127.0.0.1",
		"port":           srv.Addr.Port,
		"username":       "alice",
		"auth":           "password",
		"password":       "alice-pass",
		"host_key_token": bobTok,
	})
	mustStatus(t, r, http.StatusCreated, "bob create shared")
	if shared, _ := r.json()["shared_account"].(bool); !shared {
		t.Fatalf("expected shared_account=true in POST /api/hosts response, got %s", r.Body)
	}

	// 6. B10 on POST /api/sessions with verify_first_use=true for an untrusted host.
	r = alice.do("POST", "/api/hosts", map[string]any{
		"name":     "untrusted-host",
		"address":  "127.0.0.1",
		"port":     innerSrv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, r, http.StatusCreated, "create untrusted host")
	untrustedID := int64(r.json()["id"].(float64))
	beforeInner := innerSrv.Attempts()
	r = alice.do("POST", "/api/sessions", map[string]any{
		"host_id":          untrustedID,
		"verify_first_use": true,
		"open":             map[string]any{"kind": "shell"},
	})
	mustStatus(t, r, http.StatusConflict, "first-use session stop")
	if r.code() != "host_key_unknown" {
		t.Fatalf("expected code host_key_unknown, got %s", r.Body)
	}
	if innerSrv.Attempts() != beforeInner {
		t.Fatalf("credentials were sent before first-use confirmation on session open")
	}
	innerFP := ssh.FingerprintSHA256(innerSrv.HostKey)
	extra, _ := r.json()["extra"].(map[string]any)
	if extra["got"] != innerFP {
		t.Fatalf("got fp = %v, want %s", extra["got"], innerFP)
	}
	r = alice.do("POST", "/api/sessions", map[string]any{
		"host_id":            untrustedID,
		"verify_first_use":   true,
		"accept_fingerprint": innerFP,
		"open":               map[string]any{"kind": "shell"},
	})
	mustStatus(t, r, http.StatusCreated, "session open after first-use trust")
	if sid, _ := r.json()["id"].(string); sid != "" {
		t.Cleanup(func() { alice.do("DELETE", "/api/sessions/"+sid, nil) })
	}
}

// B12: Host configured as auth="ask" against a server with password auth disabled
// must return auth_not_offered (not auth_failed) so the UI does not loop asking for password.
func TestSessionAuthNotOfferedOnAskHost(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	srv := h.sshServer(t.TempDir())
	srv.PasswordOff()

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name":     "key-only",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "ask",
	})
	mustStatus(t, r, http.StatusCreated, "create ask host")
	hostID := int64(r.json()["id"].(float64))

	r = alice.do("POST", "/api/sessions", map[string]any{
		"host_id":  hostID,
		"password": "any-password",
		"open":     map[string]any{"kind": "shell"},
	})
	mustStatus(t, r, http.StatusUnprocessableEntity, "open session with password disabled")
	if r.code() != "auth_not_offered" {
		t.Fatalf("expected auth_not_offered, got %s", r.Body)
	}
	extra, _ := r.json()["extra"].(map[string]any)
	if extra["auth"] != "ask" {
		t.Fatalf("expected extra.auth=ask, got %v", extra)
	}
}

// B14: failureReason and checkFailure distinguish algorithm incompatibility and
// connection reset during handshake from non-SSH port banner errors.
func TestFailureReasonHandshakeSubcategories(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		name       string
		err        error
		wantReason string
		wantStage  string
		wantCheck  string
		wantField  string
	}{
		{
			name:       "algorithm mismatch",
			err:        errors.New("ssh: handshake failed: ssh: no common algorithm for key exchange; client offered: [curve25519-sha256], server offered: [diffie-hellman-group1-sha1]"),
			wantReason: "handshake_algo",
			wantStage:  "ssh",
			wantCheck:  "algo",
			wantField:  "",
		},
		{
			name:       "connection reset during handshake",
			err:        errors.New("ssh: handshake failed: read tcp 127.0.0.1:1234->127.0.0.1:22: read: connection reset by peer"),
			wantReason: "handshake_reset",
			wantStage:  "ssh",
			wantCheck:  "reset",
			wantField:  "",
		},
		{
			name:       "server disconnect during handshake",
			err:        errors.New("ssh: handshake failed: ssh: disconnect, reason 2: Too many authentication failures"),
			wantReason: "handshake_reset",
			wantStage:  "ssh",
			wantCheck:  "reset",
			wantField:  "",
		},
		{
			name:       "generic handshake EOF (e.g. non-SSH port)",
			err:        errors.New("ssh: handshake failed: EOF"),
			wantReason: "handshake",
			wantStage:  "ssh",
			wantCheck:  "handshake",
			wantField:  "port",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := failureReason(tc.err); got != tc.wantReason {
				t.Fatalf("failureReason() = %q, want %q", got, tc.wantReason)
			}
			hc, err := h.srv.checkFailure(context.Background(), tc.err)
			if err != nil {
				t.Fatal(err)
			}
			if hc.Stage != tc.wantStage || hc.Reason != tc.wantCheck || hc.Field != tc.wantField {
				t.Fatalf("checkFailure() = %+v, want stage=%q reason=%q field=%q", hc, tc.wantStage, tc.wantCheck, tc.wantField)
			}
		})
	}
}

// B17 & B18: Untrusted jump host carries jump_host_id/name and can be pinned via
// POST /api/hosts/test with pin_host_key=true; hop 1 vs hop 2 failures report distinct hops.
func TestJumpHostTrustAndHopSeparation(t *testing.T) {
	e := newJumpEnv(t)
	jID := int64(e.jID)

	// 1. Untrusted jump host returns jump_not_trusted with jump_host_id and jump_host_name.
	r := e.admin.do("POST", "/api/hosts/test", map[string]any{
		"address":      "localhost",
		"port":         e.target.Addr.Port,
		"username":     "alice",
		"auth":         "password",
		"password":     "alice-pass",
		"jump_host_id": jID,
	})
	mustStatus(t, r, http.StatusOK, "test untrusted jump")
	got := r.json()
	if got["stage"] != "jump" || got["reason"] != "jump_not_trusted" || int64(got["jump_host_id"].(float64)) != jID || got["jump_host_name"] != "jump" {
		t.Fatalf("expected jump_not_trusted with jump_host_id=%d name=jump, got %s", jID, r.Body)
	}

	// 2. Trust and pin the jump host directly via POST /api/hosts/test with pin_host_key=true.
	jFP := ssh.FingerprintSHA256(e.jsrv.HostKey)
	r = e.admin.do("POST", "/api/hosts/test", map[string]any{
		"id":                 jID,
		"name":               "jump",
		"address":            "127.0.0.1",
		"port":               e.jsrv.Addr.Port,
		"username":           "alice",
		"auth":               "password",
		"verify_first_use":   true,
		"accept_fingerprint": jFP,
		"pin_host_key":       true,
	})
	mustStatus(t, r, http.StatusOK, "pin jump host")
	if r.json()["ok"] != true {
		t.Fatalf("expected ok=true pinning jump host, got %s", r.Body)
	}

	// 3. Hop 2 failure: target port closed -> jump_hop="target" in test, extra.hop="target" in session.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	r = e.admin.do("POST", "/api/hosts/test", map[string]any{
		"address":      "127.0.0.1",
		"port":         closedPort,
		"username":     "alice",
		"auth":         "password",
		"password":     "alice-pass",
		"jump_host_id": jID,
	})
	mustStatus(t, r, http.StatusOK, "hop 2 refused test")
	if r.json()["stage"] != "jump" || r.json()["jump_hop"] != "target" {
		t.Fatalf("expected stage=jump jump_hop=target, got %s", r.Body)
	}

	// Create inner host pointing to closedPort and open session -> extra.hop="target"
	r = e.admin.do("POST", "/api/hosts", map[string]any{
		"name": "inner-closed", "address": "127.0.0.1", "port": closedPort,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none", "jump_host_id": jID,
	})
	mustStatus(t, r, http.StatusCreated, "create inner-closed")
	innerClosedID := int64(r.json()["id"].(float64))
	r = e.admin.do("POST", "/api/sessions", map[string]any{"host_id": innerClosedID})
	mustStatus(t, r, http.StatusBadGateway, "hop 2 session fail")
	extra, _ := r.json()["extra"].(map[string]any)
	if extra["hop"] != "target" {
		t.Fatalf("expected extra.hop=target, got %s", r.Body)
	}

	// 4. Hop 1 failure: shut down jump server -> jump_hop="jump" in test, extra.hop="jump" in session.
	e.jsrv.Close()
	r = e.admin.do("POST", "/api/hosts/test", map[string]any{
		"address":      "127.0.0.1",
		"port":         e.target.Addr.Port,
		"username":     "alice",
		"auth":         "password",
		"password":     "alice-pass",
		"jump_host_id": jID,
	})
	mustStatus(t, r, http.StatusOK, "hop 1 refused test")
	if r.json()["stage"] != "jump" || r.json()["jump_hop"] != "jump" {
		t.Fatalf("expected stage=jump jump_hop=jump, got %s", r.Body)
	}
	r = e.admin.do("POST", "/api/sessions", map[string]any{"host_id": innerClosedID})
	mustStatus(t, r, http.StatusBadGateway, "hop 1 session fail")
	extra, _ = r.json()["extra"].(map[string]any)
	if extra["hop"] != "jump" {
		t.Fatalf("expected extra.hop=jump, got %s", r.Body)
	}
}

// B11: Accepting a changed host key via POST /api/hosts/test replaces the pinned
// key, bumps ConnVersion, and audits hostkey.accept just like POST /api/sessions.
func TestHostKeyRotationViaHostTestRunsPostRotationSteps(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	srv := h.sshServer(t.TempDir())

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name":     "rot-box",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, r, http.StatusCreated, "create rot-box")
	hostID := int64(r.json()["id"].(float64))

	// Initial session pins original host key.
	r = alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "shell"}})
	mustStatus(t, r, http.StatusCreated, "initial open")
	if sid, _ := r.json()["id"].(string); sid != "" {
		alice.do("DELETE", "/api/sessions/"+sid, nil)
	}

	uid := h.userID(alice)
	beforeHost, err := h.store.Host(t.Context(), uid, hostID)
	if err != nil {
		t.Fatal(err)
	}
	beforeConnVer := beforeHost.ConnVersion

	// Rotate server host key.
	srv.RotateHostKey()
	newFP := ssh.FingerprintSHA256(srv.HostKey)

	// Confirm via POST /api/hosts/test with accept_fingerprint.
	r = alice.do("POST", "/api/hosts/test", map[string]any{
		"id":                 hostID,
		"name":               "rot-box",
		"address":            "127.0.0.1",
		"port":               srv.Addr.Port,
		"username":           "alice",
		"auth":               "password",
		"accept_fingerprint": newFP,
	})
	mustStatus(t, r, http.StatusOK, "accept rotated key via test")
	if r.json()["ok"] != true {
		t.Fatalf("expected ok=true accepting rotated key, got %s", r.Body)
	}

	// Verify pinned key updated and ConnVersion bumped.
	hk := alice.do("GET", "/api/hosts/"+strconv.FormatInt(hostID, 10)+"/hostkey", nil)
	mustStatus(t, hk, http.StatusOK, "get rotated hostkey")
	if hk.json()["fingerprint"] != newFP {
		t.Fatalf("pinned fingerprint = %v, want %s", hk.json()["fingerprint"], newFP)
	}
	afterHost, err := h.store.Host(t.Context(), uid, hostID)
	if err != nil {
		t.Fatal(err)
	}
	if afterHost.ConnVersion <= beforeConnVer {
		t.Fatalf("ConnVersion was not bumped on host key rotation via test (%d -> %d)", beforeConnVer, afterHost.ConnVersion)
	}

	// Verify hostkey.accept audit entry exists.
	rows, err := h.store.ListAudit(t.Context(), store.AuditQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, row := range rows {
		if row.Action == "hostkey.accept" {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("expected hostkey.accept audit entry after accepting key rotation via test (checked at %s)", time.Now().Format(time.RFC3339))
	}
}
