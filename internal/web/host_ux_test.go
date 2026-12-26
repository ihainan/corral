package web

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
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

	askSeed, err := h.store.CreateHost(t.Context(), &store.Host{
		OwnerID: h.userID(alice), Name: "key-only", Address: "127.0.0.1", Port: srv.Addr.Port, Username: "alice", Auth: store.AuthAsk, Persistence: store.PersistTmux,
	})
	if err != nil {
		t.Fatalf("seed legacy ask host: %v", err)
	}
	hostID := askSeed.ID

	r := alice.do("POST", "/api/sessions", map[string]any{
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

// Review fix #2: install-key with switch_to_key and a confirmed rotated host key
// must rotate the pinned fingerprint through applyHostKeyRotation (including keep_corrald),
// instead of calling insert-only PinHostKey.
func TestInstallKeySwitchToKeyRotatesHostKeyWithKeepCorrald(t *testing.T) {
	for _, keepCorrald := range []bool{true, false} {
		name := fmt.Sprintf("keep_corrald=%v", keepCorrald)
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			alice := h.member(h.admin(), "alice")
			home := t.TempDir()
			srv := h.sshServer(home)
			srv.AcceptKeysFrom(filepath.Join(home, ".ssh", "authorized_keys"))
			srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool { return strings.HasPrefix(cmd, "sh -c ") }))
			oldFP := ssh.FingerprintSHA256(srv.HostKey)

			// 1. Create a saved password host and pin its initial host key.
			r := alice.do("POST", "/api/hosts", map[string]any{
				"name":     "switch-rot",
				"address":  "127.0.0.1",
				"port":     srv.Addr.Port,
				"username": "alice",
				"auth":     "password",
				"password": "alice-pass",
			})
			mustStatus(t, r, http.StatusCreated, "create host")
			hostID := int64(r.json()["id"].(float64))
			uid := h.userID(alice)

			if err := h.store.PinHostKey(t.Context(), uid, hostID, &store.HostKey{
				KeyType:     srv.HostKey.Type(),
				KeyData:     srv.HostKey.Marshal(),
				Fingerprint: oldFP,
			}); err != nil {
				t.Fatal(err)
			}
			// Seed an active corrald binding to verify keep_corrald behavior.
			if err := h.store.UpsertCorraldHost(t.Context(), &store.CorraldHost{
				HostID:           hostID,
				State:            "running",
				BoundFingerprint: oldFP,
				BoundUsername:    "alice",
				BoundGateway:     "gw-test",
			}); err != nil {
				t.Fatal(err)
			}

			// Generate a key credential to switch to.
			kr := alice.do("POST", "/api/credentials", map[string]any{
				"name": "switch-key",
				"mode": "generate",
			})
			mustStatus(t, kr, http.StatusCreated, "generate key")
			credID := int64(kr.json()["id"].(float64))

			beforeHost, err := h.store.Host(t.Context(), uid, hostID)
			if err != nil {
				t.Fatal(err)
			}
			beforeConnVer := beforeHost.ConnVersion

			// 2. Rotate host key on server.
			srv.RotateHostKey()
			newFP := ssh.FingerprintSHA256(srv.HostKey)
			if newFP == oldFP {
				t.Fatal("host key did not rotate")
			}

			// 3. First install-key attempt stops at hostkey/changed with corrald_enabled=true.
			r = alice.do("POST", "/api/hosts/install-key", map[string]any{
				"id":               hostID,
				"name":             "switch-rot",
				"address":          "127.0.0.1",
				"port":             srv.Addr.Port,
				"username":         "alice",
				"auth":             "key",
				"credential_id":    credID,
				"install_password": "alice-pass",
				"switch_to_key":    true,
				"verify_first_use": true,
			})
			mustStatus(t, r, http.StatusOK, "install-key mismatch")
			if r.json()["ok"] != false || r.json()["stage"] != "hostkey" || r.json()["reason"] != "changed" || r.json()["fingerprint"] != newFP {
				t.Fatalf("expected hostkey/changed with fp %s, got %s", newFP, r.Body)
			}

			// 4. Confirm rotated key and switch_to_key with keep_corrald.
			r = alice.do("POST", "/api/hosts/install-key", map[string]any{
				"id":                 hostID,
				"name":               "switch-rot",
				"address":            "127.0.0.1",
				"port":               srv.Addr.Port,
				"username":           "alice",
				"auth":               "key",
				"credential_id":      credID,
				"install_password":   "alice-pass",
				"switch_to_key":      true,
				"verify_first_use":   true,
				"accept_fingerprint": newFP,
				"keep_corrald":       keepCorrald,
			})
			mustStatus(t, r, http.StatusOK, "install-key confirm rotate")
			if r.json()["ok"] != true || r.json()["switched"] != true {
				t.Fatalf("expected ok=true switched=true, got %s", r.Body)
			}

			// 5. Pinned key must be updated to newFP, ConnVersion bumped, audit recorded, corrald updated.
			hk := alice.do("GET", fmt.Sprintf("/api/hosts/%d/hostkey", hostID), nil)
			mustStatus(t, hk, http.StatusOK, "get rotated hostkey")
			if hk.json()["fingerprint"] != newFP {
				t.Fatalf("pinned fingerprint = %v, want %s", hk.json()["fingerprint"], newFP)
			}
			afterHost, err := h.store.Host(t.Context(), uid, hostID)
			if err != nil {
				t.Fatal(err)
			}
			if afterHost.ConnVersion <= beforeConnVer {
				t.Fatalf("ConnVersion not bumped (%d -> %d)", beforeConnVer, afterHost.ConnVersion)
			}
			ch, err := h.store.CorraldHost(t.Context(), uid, hostID)
			if err != nil {
				t.Fatal(err)
			}
			if keepCorrald {
				if ch.State != "running" || ch.BoundFingerprint != newFP {
					t.Fatalf("keep_corrald=true: got state=%q fp=%q, want running/%s", ch.State, ch.BoundFingerprint, newFP)
				}
			} else {
				if ch.State != "rebind" {
					t.Fatalf("keep_corrald=false: got state=%q, want rebind", ch.State)
				}
			}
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
				t.Fatalf("expected hostkey.accept audit entry after switch_to_key rotation")
			}

			// 6. Opening a session now succeeds directly without another host-key prompt.
			sr := alice.do("POST", "/api/sessions", map[string]any{
				"host_id": hostID,
				"open":    map[string]any{"kind": "shell"},
			})
			mustStatus(t, sr, http.StatusCreated, "open session after switch_to_key rotation")
			if sid, _ := sr.json()["id"].(string); sid != "" {
				t.Cleanup(func() { alice.do("DELETE", "/api/sessions/"+sid, nil) })
			}
		})
	}
}

// Review fix #3: auth=ask with verify_first_use=true must stop at fingerprint verification;
// confirming a rotated key on a saved auth=ask host without logging in must NOT return ok=true;
// and a fingerprint write failure during test must NOT return ok=true.
func TestAuthAskVerifyFirstUseAndRotationSemantics(t *testing.T) {
	t.Run("auth=ask with verify_first_use stops at hostkey/unknown", func(t *testing.T) {
		h := newHarness(t)
		alice := h.member(h.admin(), "alice")
		srv := h.sshServer(t.TempDir())
		wantFP := ssh.FingerprintSHA256(srv.HostKey)

		r := alice.do("POST", "/api/hosts/test", map[string]any{
			"address":          "127.0.0.1",
			"port":             srv.Addr.Port,
			"username":         "alice",
			"auth":             "ask",
			"verify_first_use": true,
		})
		mustStatus(t, r, http.StatusOK, "ask first-use stop")
		got := r.json()
		if got["ok"] != false || got["stage"] != "hostkey" || got["reason"] != "unknown" || got["fingerprint"] != wantFP {
			t.Fatalf("expected hostkey/unknown fp=%s for auth=ask, got %s", wantFP, r.Body)
		}

		// After confirming fingerprint, probe succeeds with login_tested=false and no token.
		r = alice.do("POST", "/api/hosts/test", map[string]any{
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "ask",
			"verify_first_use":   true,
			"accept_fingerprint": wantFP,
		})
		mustStatus(t, r, http.StatusOK, "ask confirmed probe")
		got = r.json()
		if got["ok"] != true || got["login_tested"] != false {
			t.Fatalf("expected ok=true login_tested=false, got %s", r.Body)
		}
		if tok, _ := got["host_key_token"].(string); tok != "" {
			t.Fatalf("auth=ask probe must not issue host_key_token, got %q", tok)
		}
	})

	t.Run("saved auth=ask host confirming rotated key without login does not return ok=true", func(t *testing.T) {
		h := newHarness(t)
		alice := h.member(h.admin(), "alice")
		srv := h.sshServer(t.TempDir())
		oldFP := ssh.FingerprintSHA256(srv.HostKey)

		uid := h.userID(alice)
		askSeed, err := h.store.CreateHost(t.Context(), &store.Host{
			OwnerID: uid, Name: "ask-box", Address: "127.0.0.1", Port: srv.Addr.Port, Username: "alice", Auth: store.AuthAsk, Persistence: store.PersistTmux,
		})
		if err != nil {
			t.Fatalf("seed legacy ask host: %v", err)
		}
		hostID := askSeed.ID
		if err := h.store.PinHostKey(t.Context(), uid, hostID, &store.HostKey{
			KeyType:     srv.HostKey.Type(),
			KeyData:     srv.HostKey.Marshal(),
			Fingerprint: oldFP,
		}); err != nil {
			t.Fatal(err)
		}

		srv.RotateHostKey()
		newFP := ssh.FingerprintSHA256(srv.HostKey)

		// Confirming newFP on auth=ask test cannot authenticate, so it must refuse to report ok=true.
		r := alice.do("POST", "/api/hosts/test", map[string]any{
			"id":                 hostID,
			"name":               "ask-box",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "ask",
			"accept_fingerprint": newFP,
		})
		mustStatus(t, r, http.StatusOK, "ask confirm rotated key")
		got := r.json()
		if got["ok"] != false || got["stage"] != "hostkey" || got["reason"] != "rotation_needs_login" {
			t.Fatalf("expected ok=false hostkey/rotation_needs_login, got %s", r.Body)
		}

		// Pinned key in store must remain oldFP (not rotated without auth).
		hk, err := h.store.HostKey(t.Context(), uid, hostID)
		if err != nil {
			t.Fatal(err)
		}
		if hk.Fingerprint != oldFP {
			t.Fatalf("pinned key changed to %s without login, want %s", hk.Fingerprint, oldFP)
		}
	})

	t.Run("fingerprint write failure during test must not return ok=true", func(t *testing.T) {
		h := newHarness(t)
		alice := h.member(h.admin(), "alice")
		srv := h.sshServer(t.TempDir())
		oldFP := ssh.FingerprintSHA256(srv.HostKey)

		r := alice.do("POST", "/api/hosts", map[string]any{
			"name":     "fail-pin",
			"address":  "127.0.0.1",
			"port":     srv.Addr.Port,
			"username": "alice",
			"auth":     "password",
			"password": "alice-pass",
		})
		mustStatus(t, r, http.StatusCreated, "create fail-pin")
		hostID := int64(r.json()["id"].(float64))
		uid := h.userID(alice)
		if err := h.store.PinHostKey(t.Context(), uid, hostID, &store.HostKey{
			KeyType:     srv.HostKey.Type(),
			KeyData:     srv.HostKey.Marshal(),
			Fingerprint: oldFP,
		}); err != nil {
			t.Fatal(err)
		}

		srv.RotateHostKey()
		newFP := ssh.FingerprintSHA256(srv.HostKey)

		// Inject a failure on the second checkHostKey read (after dial, before rotation commit).
		origCheck := checkHostKey
		calls := 0
		checkHostKey = func(s *Server, ctx context.Context, ownerID, hid int64) (*store.HostKey, error) {
			calls++
			if calls == 2 {
				return nil, errors.New("simulated host key store failure")
			}
			return origCheck(s, ctx, ownerID, hid)
		}
		t.Cleanup(func() { checkHostKey = origCheck })

		r = alice.do("POST", "/api/hosts/test", map[string]any{
			"id":                 hostID,
			"name":               "fail-pin",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "password",
			"accept_fingerprint": newFP,
		})
		mustStatus(t, r, http.StatusOK, "test with simulated write failure")
		got := r.json()
		if got["ok"] != false || got["stage"] != "hostkey" || got["reason"] != "save_failed" {
			t.Fatalf("expected ok=false hostkey/save_failed when key write fails, got %s", r.Body)
		}
	})
}

// Review fix #4: host_key_token binds SSH username and the jump host's current
// address, port, and fingerprint. Any mismatch saves the host normally without
// pinning or returning shared_account=true.
func TestHostKeyTokenBindsUsernameAndJumpHost(t *testing.T) {
	t.Run("username mismatch skips pinning and hides shared_account", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		alice := h.member(admin, "alice")
		bob := h.member(admin, "bob")
		srv := h.sshServer(t.TempDir())
		fp := ssh.FingerprintSHA256(srv.HostKey)

		// Alice binds (srv, username="dev") with pinned key.
		r := alice.do("POST", "/api/hosts", map[string]any{
			"name":     "alice-dev",
			"address":  "127.0.0.1",
			"port":     srv.Addr.Port,
			"username": "dev",
			"auth":     "password",
			"password": "alice-pass",
		})
		mustStatus(t, r, http.StatusCreated, "alice create dev")
		aliceHostID := int64(r.json()["id"].(float64))
		if err := h.store.PinHostKey(t.Context(), h.userID(alice), aliceHostID, &store.HostKey{
			KeyType:     srv.HostKey.Type(),
			KeyData:     srv.HostKey.Marshal(),
			Fingerprint: fp,
		}); err != nil {
			t.Fatal(err)
		}

		// Bob tests as username="alice" (valid login) and obtains a host_key_token.
		r = bob.do("POST", "/api/hosts/test", map[string]any{
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "password",
			"password":           "alice-pass",
			"verify_first_use":   true,
			"accept_fingerprint": fp,
		})
		mustStatus(t, r, http.StatusOK, "bob test alice")
		tok, _ := r.json()["host_key_token"].(string)
		if tok == "" {
			t.Fatalf("expected non-empty host_key_token, got %s", r.Body)
		}

		// Bob saves with username="dev" using the token issued for "alice":
		// must succeed (201) as a normal unpinned save, with host_key_trusted=false and shared_account=false.
		r = bob.do("POST", "/api/hosts", map[string]any{
			"name":           "bob-probe-dev",
			"address":        "127.0.0.1",
			"port":           srv.Addr.Port,
			"username":       "dev",
			"auth":           "password",
			"password":       "alice-pass",
			"host_key_token": tok,
		})
		mustStatus(t, r, http.StatusCreated, "bob create with mismatched username token")
		created := r.json()
		if trusted, _ := created["host_key_trusted"].(bool); trusted {
			t.Fatalf("expected host_key_trusted=false on username mismatch, got %s", r.Body)
		}
		if shared, _ := created["shared_account"].(bool); shared {
			t.Fatalf("expected shared_account=false when token username mismatched, got %s", r.Body)
		}
		bobHostID := int64(created["id"].(float64))
		if _, err := h.store.HostKey(t.Context(), h.userID(bob), bobHostID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected no host key pinned on username mismatch, err=%v", err)
		}
	})

	t.Run("jump host fingerprint or endpoint change invalidates host_key_token", func(t *testing.T) {
		e := newJumpEnv(t)
		jID := int64(e.jID)
		uid := e.h.userID(e.admin)

		// Pin the jump host key so target tests can go through it.
		jFP1 := ssh.FingerprintSHA256(e.jsrv.HostKey)
		if err := e.h.store.PinHostKey(t.Context(), uid, jID, &store.HostKey{
			KeyType:     e.jsrv.HostKey.Type(),
			KeyData:     e.jsrv.HostKey.Marshal(),
			Fingerprint: jFP1,
		}); err != nil {
			t.Fatal(err)
		}
		targetFP := ssh.FingerprintSHA256(e.target.HostKey)

		// Test target through jump host -> get token bound to (jAddr, jPort, jFP1).
		r := e.admin.do("POST", "/api/hosts/test", map[string]any{
			"address":            "127.0.0.1",
			"port":               e.target.Addr.Port,
			"username":           "alice",
			"auth":               "password",
			"password":           "alice-pass",
			"jump_host_id":       jID,
			"verify_first_use":   true,
			"accept_fingerprint": targetFP,
		})
		mustStatus(t, r, http.StatusOK, "test through jump")
		tok1, _ := r.json()["host_key_token"].(string)
		if tok1 == "" {
			t.Fatalf("expected host_key_token, got %s", r.Body)
		}

		// Change jump host's pinned fingerprint before saving target -> tok1 must NOT pin.
		e.jsrv.RotateHostKey()
		jFP2 := ssh.FingerprintSHA256(e.jsrv.HostKey)
		if err := e.h.store.ReplaceHostKey(t.Context(), uid, jID, jFP1, &store.HostKey{
			KeyType:     e.jsrv.HostKey.Type(),
			KeyData:     e.jsrv.HostKey.Marshal(),
			Fingerprint: jFP2,
		}); err != nil {
			t.Fatal(err)
		}
		r = e.admin.do("POST", "/api/hosts", map[string]any{
			"name":           "inner-stale-jump-fp",
			"address":        "127.0.0.1",
			"port":           e.target.Addr.Port,
			"username":       "alice",
			"auth":           "password",
			"password":       "alice-pass",
			"jump_host_id":   jID,
			"host_key_token": tok1,
		})
		mustStatus(t, r, http.StatusCreated, "create with stale jump fp token")
		if trusted, _ := r.json()["host_key_trusted"].(bool); trusted {
			t.Fatalf("expected host_key_trusted=false after jump fingerprint changed, got %s", r.Body)
		}
		h1ID := int64(r.json()["id"].(float64))
		if _, err := e.h.store.HostKey(t.Context(), uid, h1ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected no host key pinned after jump fp change, err=%v", err)
		}

		// Issue a fresh token under jFP2, then change jump host address/port -> token must NOT pin.
		r = e.admin.do("POST", "/api/hosts/test", map[string]any{
			"address":            "127.0.0.1",
			"port":               e.target.Addr.Port,
			"username":           "alice",
			"auth":               "password",
			"password":           "alice-pass",
			"jump_host_id":       jID,
			"verify_first_use":   true,
			"accept_fingerprint": targetFP,
		})
		mustStatus(t, r, http.StatusOK, "re-test through jump")
		tok2, _ := r.json()["host_key_token"].(string)
		if tok2 == "" {
			t.Fatalf("expected second host_key_token, got %s", r.Body)
		}

		// Edit jump host address (127.0.0.1 -> localhost) and re-pin jFP2 on it so it stays trusted
		// at the new address: tok2 was bound to 127.0.0.1 so it must still not match.
		jHost, err := e.h.store.Host(t.Context(), uid, jID)
		if err != nil {
			t.Fatal(err)
		}
		jHost.Address = "localhost"
		if err := e.h.store.UpdateHost(t.Context(), jHost, true); err != nil {
			t.Fatal(err)
		}
		r = e.admin.do("POST", "/api/hosts", map[string]any{
			"name":           "inner-stale-jump-addr",
			"address":        "127.0.0.1",
			"port":           e.target.Addr.Port,
			"username":       "alice",
			"auth":           "password",
			"password":       "alice-pass",
			"jump_host_id":   jID,
			"host_key_token": tok2,
		})
		mustStatus(t, r, http.StatusCreated, "create with stale jump addr token")
		if trusted, _ := r.json()["host_key_trusted"].(bool); trusted {
			t.Fatalf("expected host_key_trusted=false after jump address changed, got %s", r.Body)
		}
	})
}

// Review fix #5: store conditional host-key writes (PinHostKeyIfMatch / ReplaceHostKeyIfMatch)
// check owner, host id, address, port, and jump_host_id in SQL so concurrent endpoint edits
// cannot write host A's fingerprint onto host B.
func TestConditionalHostKeyWritePreventsCrossEndpointPin(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")
	uid := h.userID(alice)
	bobUID := h.userID(bob)

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name":     "cond-host",
		"address":  "10.0.0.1",
		"port":     2222,
		"username": "alice",
		"auth":     "password",
		"password": "test-pass",
	})
	mustStatus(t, r, http.StatusCreated, "create cond-host")
	hostID := int64(r.json()["id"].(float64))

	kA := &store.HostKey{KeyType: "ssh-ed25519", KeyData: []byte("key-A"), Fingerprint: "SHA256:fpA"}
	kB := &store.HostKey{KeyType: "ssh-ed25519", KeyData: []byte("key-B"), Fingerprint: "SHA256:fpB"}
	wrongJump := int64(999)

	// Mismatched owner, address, port, or jump_host_id must fail without writing.
	for _, tc := range []struct {
		name    string
		ownerID int64
		addr    string
		port    int
		jumpID  *int64
	}{
		{"wrong owner", bobUID, "10.0.0.1", 2222, nil},
		{"wrong address", uid, "10.0.0.2", 2222, nil},
		{"wrong port", uid, "10.0.0.1", 22, nil},
		{"wrong jump_host_id", uid, "10.0.0.1", 2222, &wrongJump},
	} {
		err := h.store.PinHostKeyIfMatch(t.Context(), tc.ownerID, hostID, tc.addr, tc.port, tc.jumpID, kA)
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("PinHostKeyIfMatch(%s) = %v, want ErrNotFound", tc.name, err)
		}
	}
	if _, err := h.store.HostKey(t.Context(), uid, hostID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected no key written on mismatched PinHostKeyIfMatch, err=%v", err)
	}

	// Exact match succeeds.
	if err := h.store.PinHostKeyIfMatch(t.Context(), uid, hostID, "10.0.0.1", 2222, nil, kA); err != nil {
		t.Fatalf("PinHostKeyIfMatch(exact) failed: %v", err)
	}

	// ReplaceHostKeyIfMatch with mismatched endpoint or old fingerprint must fail without modifying kA.
	if err := h.store.ReplaceHostKeyIfMatch(t.Context(), uid, hostID, "10.0.0.2", 2222, nil, kA.Fingerprint, kB); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ReplaceHostKeyIfMatch(wrong addr) = %v, want ErrNotFound", err)
	}
	if err := h.store.ReplaceHostKeyIfMatch(t.Context(), uid, hostID, "10.0.0.1", 2223, nil, kA.Fingerprint, kB); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ReplaceHostKeyIfMatch(wrong port) = %v, want ErrNotFound", err)
	}
	if err := h.store.ReplaceHostKeyIfMatch(t.Context(), uid, hostID, "10.0.0.1", 2222, &wrongJump, kA.Fingerprint, kB); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ReplaceHostKeyIfMatch(wrong jump) = %v, want ErrNotFound", err)
	}
	if err := h.store.ReplaceHostKeyIfMatch(t.Context(), bobUID, hostID, "10.0.0.1", 2222, nil, kA.Fingerprint, kB); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ReplaceHostKeyIfMatch(wrong owner) = %v, want ErrNotFound", err)
	}
	if err := h.store.ReplaceHostKeyIfMatch(t.Context(), uid, hostID, "10.0.0.1", 2222, nil, "SHA256:wrongOld", kB); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ReplaceHostKeyIfMatch(wrong old fp) = %v, want ErrNotFound", err)
	}
	cur, err := h.store.HostKey(t.Context(), uid, hostID)
	if err != nil || cur.Fingerprint != kA.Fingerprint {
		t.Fatalf("expected kA preserved after failed replaces, got %+v err=%v", cur, err)
	}

	// Exact match replaces kA with kB.
	if err := h.store.ReplaceHostKeyIfMatch(t.Context(), uid, hostID, "10.0.0.1", 2222, nil, kA.Fingerprint, kB); err != nil {
		t.Fatalf("ReplaceHostKeyIfMatch(exact) failed: %v", err)
	}
	cur, err = h.store.HostKey(t.Context(), uid, hostID)
	if err != nil || cur.Fingerprint != kB.Fingerprint {
		t.Fatalf("expected kB after exact replace, got %+v err=%v", cur, err)
	}

	// Also verify trustHostKey refuses to pin/replace when host snapshot's endpoint no longer matches DB.
	staleHost := &store.Host{ID: hostID, OwnerID: uid, Address: "10.0.0.99", Port: 2222}
	_, _, terr := h.srv.trustHostKey(t.Context(), staleHost, &sshx.Pinned{
		KeyType: "ssh-ed25519", KeyData: []byte("key-C"), Fingerprint: "SHA256:fpC",
	}, "SHA256:fpC")
	if !errors.Is(terr, errHostEndpointChanged) {
		t.Fatalf("trustHostKey(stale endpoint) = %v, want errHostEndpointChanged", terr)
	}
	cur, err = h.store.HostKey(t.Context(), uid, hostID)
	if err != nil || cur.Fingerprint != kB.Fingerprint {
		t.Fatalf("expected kB untouched after stale trustHostKey, got %+v err=%v", cur, err)
	}
}

// Live-test fix #3: generating and installing a new SSH key with a password
// must verify the host fingerprint BEFORE persisting any new key credential,
// so cancelling fingerprint confirmation (or hitting auth/install/version
// errors) leaves zero orphan keys and never touches existing user keys.
func TestInstallKeyGenerateDefersKeyCreationUntilFingerprintConfirmed(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	home := t.TempDir()
	srv := h.sshServer(home)
	srv.AcceptKeysFrom(filepath.Join(home, ".ssh", "authorized_keys"))
	shellExec := testutil.ShellExec(home, func(cmd string) bool { return strings.HasPrefix(cmd, "sh -c ") })
	execFail := false
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if execFail && strings.HasPrefix(cmd, "sh -c ") {
			return func(ch ssh.Channel) { ch.Close() }
		}
		return shellExec(cmd)
	})
	wantFP := ssh.FingerprintSHA256(srv.HostKey)

	// Seed one existing user key to verify it is never deleted on cancel or failure.
	kr := alice.do("POST", "/api/credentials", map[string]any{
		"name": "existing-key",
		"mode": "generate",
	})
	mustStatus(t, kr, http.StatusCreated, "seed existing key")
	existingID := int64(kr.json()["id"].(float64))

	listKeyNames := func(t *testing.T) []string {
		t.Helper()
		r := alice.do("GET", "/api/credentials", nil)
		mustStatus(t, r, http.StatusOK, "list credentials")
		var rows []map[string]any
		if err := json.Unmarshal([]byte(r.Body), &rows); err != nil {
			t.Fatalf("decode credentials: %v", err)
		}
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, row["name"].(string))
		}
		return out
	}

	t.Run("cancel on first-use fingerprint leaves no new key and preserves existing key", func(t *testing.T) {
		r := alice.do("POST", "/api/hosts/install-key", map[string]any{
			"name":              "fresh-box",
			"address":           "127.0.0.1",
			"port":              srv.Addr.Port,
			"username":          "alice",
			"auth":              "key",
			"credential_id":     nil,
			"generate_key_name": "corral key",
			"install_password":  "alice-pass",
			"verify_first_use":  true,
		})
		mustStatus(t, r, http.StatusOK, "install-key first-use prompt")
		got := r.json()
		if got["ok"] != false || got["stage"] != "hostkey" || got["reason"] != "unknown" || got["fingerprint"] != wantFP {
			t.Fatalf("expected hostkey/unknown with fp %s, got %s", wantFP, r.Body)
		}
		if got["credential"] != nil {
			t.Fatalf("must not create or return a credential before fingerprint confirmation, got %s", r.Body)
		}
		names := listKeyNames(t)
		if len(names) != 1 || names[0] != "existing-key" {
			t.Fatalf("credentials after cancelled fingerprint = %v, want [existing-key]", names)
		}
	})

	t.Run("wrong password or install failure after fingerprint leaves no orphan key", func(t *testing.T) {
		r := alice.do("POST", "/api/hosts/install-key", map[string]any{
			"name":               "fresh-box",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "key",
			"credential_id":      nil,
			"generate_key_name":  "corral key",
			"install_password":   "wrong-pass",
			"verify_first_use":   true,
			"accept_fingerprint": wantFP,
		})
		mustStatus(t, r, http.StatusOK, "install-key wrong password")
		if r.json()["ok"] != false || r.json()["stage"] != "auth" {
			t.Fatalf("expected auth failure, got %s", r.Body)
		}
		if names := listKeyNames(t); len(names) != 1 || names[0] != "existing-key" {
			t.Fatalf("credentials after wrong password = %v, want [existing-key]", names)
		}

		execFail = true
		defer func() { execFail = false }()
		r = alice.do("POST", "/api/hosts/install-key", map[string]any{
			"name":               "fresh-box",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "key",
			"credential_id":      nil,
			"generate_key_name":  "corral key",
			"install_password":   "alice-pass",
			"verify_first_use":   true,
			"accept_fingerprint": wantFP,
		})
		mustStatus(t, r, http.StatusOK, "install-key exec failure")
		if r.json()["ok"] != false || r.json()["stage"] != "install" {
			t.Fatalf("expected install failure, got %s", r.Body)
		}
		if names := listKeyNames(t); len(names) != 1 || names[0] != "existing-key" {
			t.Fatalf("credentials after install failure = %v, want [existing-key]", names)
		}
	})

	t.Run("confirming fingerprint generates installs verifies and persists new key", func(t *testing.T) {
		r := alice.do("POST", "/api/hosts/install-key", map[string]any{
			"name":               "fresh-box",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "key",
			"credential_id":      nil,
			"generate_key_name":  "corral key",
			"install_password":   "alice-pass",
			"verify_first_use":   true,
			"accept_fingerprint": wantFP,
		})
		mustStatus(t, r, http.StatusOK, "install-key confirmed")
		got := r.json()
		if got["ok"] != true || got["installed"] != "added" {
			t.Fatalf("expected ok=true installed=added, got %s", r.Body)
		}
		cred, _ := got["credential"].(map[string]any)
		if cred == nil || cred["name"] != "corral key" || int64(cred["id"].(float64)) == existingID {
			t.Fatalf("expected new credential in response, got %s", r.Body)
		}
		if tok, _ := got["host_key_token"].(string); tok == "" {
			t.Fatalf("expected host_key_token after confirmed install-key, got %s", r.Body)
		}
		names := listKeyNames(t)
		if len(names) != 2 {
			t.Fatalf("credentials after confirmed install = %v, want 2 keys", names)
		}
	})

	t.Run("switch_to_key stale host version leaves no orphan key", func(t *testing.T) {
		cr := alice.do("POST", "/api/hosts", map[string]any{
			"name":     "pw-box",
			"address":  "127.0.0.1",
			"port":     srv.Addr.Port,
			"username": "alice",
			"auth":     "password",
			"password": "alice-pass",
		})
		mustStatus(t, cr, http.StatusCreated, "create password host")
		hostID := int64(cr.json()["id"].(float64))
		beforeCount := len(listKeyNames(t))

		r := alice.do("POST", "/api/hosts/install-key", map[string]any{
			"id":                 hostID,
			"version":            999,
			"name":               "pw-box",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "key",
			"credential_id":      nil,
			"generate_key_name":  "stale-box key",
			"install_password":   "alice-pass",
			"switch_to_key":      true,
			"verify_first_use":   true,
			"accept_fingerprint": wantFP,
		})
		mustStatus(t, r, http.StatusConflict, "stale switch_to_key")
		if got := len(listKeyNames(t)); got != beforeCount {
			t.Fatalf("credential count after stale switch_to_key = %d, want %d", got, beforeCount)
		}
	})
}

// Review fix #1: POST /api/hosts/install-key must enforce first-use host key
// fingerprint confirmation server-side whenever the target has no pinned
// fingerprint, regardless of whether verify_first_use is omitted or false, for
// both generate_key_name and credential_id paths. No password may be sent and
// no key may be generated before confirmation.
func TestInstallKeyEnforcesFirstUseFingerprint(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	home := t.TempDir()
	srv := h.sshServer(home)
	ak := filepath.Join(home, ".ssh", "authorized_keys")
	srv.AcceptKeysFrom(ak)
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool { return strings.HasPrefix(cmd, "sh -c ") }))
	wantFP := ssh.FingerprintSHA256(srv.HostKey)

	// Seed one existing key for the credential_id path and to confirm no extra keys are created.
	kr := alice.do("POST", "/api/credentials", map[string]any{
		"name": "existing-key",
		"mode": "generate",
	})
	mustStatus(t, kr, http.StatusCreated, "seed key")
	credID := int64(kr.json()["id"].(float64))

	credCount := func(t *testing.T) int {
		t.Helper()
		r := alice.do("GET", "/api/credentials", nil)
		mustStatus(t, r, http.StatusOK, "list credentials")
		var rows []map[string]any
		if err := json.Unmarshal(r.Body, &rows); err != nil {
			t.Fatalf("decode credentials: %v", err)
		}
		return len(rows)
	}

	// Also create a pinned host whose port is changed in the form (moved endpoint => unpinned).
	cr := alice.do("POST", "/api/hosts", map[string]any{
		"name":     "pinned-box",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, cr, http.StatusCreated, "create pinned-box")
	pinnedHostID := int64(cr.json()["id"].(float64))
	if err := h.store.PinHostKey(t.Context(), h.userID(alice), pinnedHostID, &store.HostKey{
		KeyType:     srv.HostKey.Type(),
		KeyData:     srv.HostKey.Marshal(),
		Fingerprint: wantFP,
	}); err != nil {
		t.Fatal(err)
	}
	otherHome := t.TempDir()
	otherSrv := h.sshServer(otherHome)
	otherSrv.AcceptKeysFrom(filepath.Join(otherHome, ".ssh", "authorized_keys"))
	otherSrv.HandleExec(testutil.ShellExec(otherHome, func(cmd string) bool { return strings.HasPrefix(cmd, "sh -c ") }))
	otherFP := ssh.FingerprintSHA256(otherSrv.HostKey)

	type modeCase struct {
		name  string
		extra map[string]any
	}
	modes := []modeCase{
		{name: "generate_key_name", extra: map[string]any{"credential_id": nil, "generate_key_name": "new-box key"}},
		{name: "credential_id", extra: map[string]any{"credential_id": credID}},
	}
	verifyVariants := []struct {
		name string
		set  bool
		val  bool
	}{
		{name: "verify_first_use omitted", set: false},
		{name: "verify_first_use=false", set: true, val: false},
	}

	for _, mode := range modes {
		for _, v := range verifyVariants {
			t.Run(mode.name+"/"+v.name, func(t *testing.T) {
				beforeAttempts := srv.Attempts()
				beforeCreds := credCount(t)
				body := map[string]any{
					"name":             "fresh-box",
					"address":          "127.0.0.1",
					"port":             srv.Addr.Port,
					"username":         "alice",
					"auth":             "key",
					"install_password": "alice-pass",
				}
				for k, val := range mode.extra {
					body[k] = val
				}
				if v.set {
					body["verify_first_use"] = v.val
				}
				r := alice.do("POST", "/api/hosts/install-key", body)
				mustStatus(t, r, http.StatusOK, "first-use install-key")
				got := r.json()
				if got["ok"] != false || got["stage"] != "hostkey" || got["reason"] != "unknown" || got["fingerprint"] != wantFP {
					t.Fatalf("expected ok=false hostkey/unknown fp=%s, got %s", wantFP, r.Body)
				}
				if got["credential"] != nil {
					t.Fatalf("must not create or return credential before fingerprint confirmation, got %s", r.Body)
				}
				if srv.Attempts() != beforeAttempts {
					t.Fatalf("password was sent before fingerprint confirmation (%d attempts)", srv.Attempts()-beforeAttempts)
				}
				if credCount(t) != beforeCreds {
					t.Fatalf("key was generated before fingerprint confirmation (count %d -> %d)", beforeCreds, credCount(t))
				}
			})
		}
	}

	// Moved endpoint on an existing pinned host must also require first-use confirmation
	// when verify_first_use is omitted or false.
	for _, v := range verifyVariants {
		t.Run("moved_endpoint/"+v.name, func(t *testing.T) {
			beforeAttempts := otherSrv.Attempts()
			beforeCreds := credCount(t)
			body := map[string]any{
				"id":                pinnedHostID,
				"name":              "pinned-box",
				"address":           "127.0.0.1",
				"port":              otherSrv.Addr.Port,
				"username":          "alice",
				"auth":              "key",
				"credential_id":     nil,
				"generate_key_name": "moved key",
				"install_password":  "alice-pass",
			}
			if v.set {
				body["verify_first_use"] = v.val
			}
			r := alice.do("POST", "/api/hosts/install-key", body)
			mustStatus(t, r, http.StatusOK, "moved endpoint install-key")
			got := r.json()
			if got["ok"] != false || got["stage"] != "hostkey" || got["reason"] != "unknown" || got["fingerprint"] != otherFP {
				t.Fatalf("expected ok=false hostkey/unknown fp=%s, got %s", otherFP, r.Body)
			}
			if otherSrv.Attempts() != beforeAttempts {
				t.Fatalf("password was sent to moved endpoint before fingerprint confirmation (%d attempts)", otherSrv.Attempts()-beforeAttempts)
			}
			if credCount(t) != beforeCreds {
				t.Fatalf("key was generated on moved endpoint before fingerprint confirmation")
			}
		})
	}

	// After confirming with accept_fingerprint (even with verify_first_use=false or omitted),
	// both paths send the password and succeed.
	t.Run("confirmed accept_fingerprint succeeds with verify_first_use=false", func(t *testing.T) {
		beforeAttempts := srv.Attempts()
		r := alice.do("POST", "/api/hosts/install-key", map[string]any{
			"name":               "fresh-box",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "key",
			"credential_id":      credID,
			"install_password":   "alice-pass",
			"verify_first_use":   false,
			"accept_fingerprint": wantFP,
		})
		mustStatus(t, r, http.StatusOK, "confirmed credential_id install-key")
		if got := r.json(); got["ok"] != true || got["installed"] != "added" {
			t.Fatalf("expected ok=true installed=added, got %s", r.Body)
		}
		if srv.Attempts() <= beforeAttempts {
			t.Fatalf("expected password auth attempt after confirmation")
		}

		beforeCreds := credCount(t)
		r = alice.do("POST", "/api/hosts/install-key", map[string]any{
			"name":               "fresh-box",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "key",
			"credential_id":      nil,
			"generate_key_name":  "confirmed gen key",
			"install_password":   "alice-pass",
			"accept_fingerprint": wantFP,
		})
		mustStatus(t, r, http.StatusOK, "confirmed generate_key_name install-key")
		if got := r.json(); got["ok"] != true || got["installed"] != "added" || got["credential"] == nil {
			t.Fatalf("expected ok=true installed=added with credential, got %s", r.Body)
		}
		if credCount(t) != beforeCreds+1 {
			t.Fatalf("expected credential count %d, got %d", beforeCreds+1, credCount(t))
		}
	})

	// Sanity check: POST /api/hosts/test behavior is unchanged when verify_first_use is omitted or false.
	t.Run("host test endpoint unchanged", func(t *testing.T) {
		for _, v := range verifyVariants {
			body := map[string]any{
				"address":  "127.0.0.1",
				"port":     srv.Addr.Port,
				"username": "alice",
				"auth":     "password",
				"password": "alice-pass",
			}
			if v.set {
				body["verify_first_use"] = v.val
			}
			r := alice.do("POST", "/api/hosts/test", body)
			mustStatus(t, r, http.StatusOK, "host test")
			if r.json()["ok"] != true {
				t.Fatalf("expected /api/hosts/test to remain unchanged (%s), got %s", v.name, r.Body)
			}
		}
	})
}
