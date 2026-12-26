package web

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
	"github.com/ihainan/corral/internal/vault"
)

func TestCreateHostRejectsAskAuth(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)

	// 1. POST /api/hosts with auth="ask" is rejected with 422 invalid_field + reason="ask_retired".
	r := alice.do("POST", "/api/hosts", map[string]any{
		"name":     "ask-new",
		"address":  "10.0.0.10",
		"port":     22,
		"username": "alice",
		"auth":     "ask",
	})
	mustStatus(t, r, http.StatusUnprocessableEntity, "POST ask retired")
	if r.code() != "invalid_field" {
		t.Fatalf("code = %q, want invalid_field (%s)", r.code(), r.Body)
	}
	extra, _ := r.json()["extra"].(map[string]any)
	if extra["field"] != "auth" || extra["reason"] != "ask_retired" {
		t.Fatalf("extra = %v, want field=auth reason=ask_retired", extra)
	}

	// 2. auto_discover_agents defaults to true, honors explicit false, and preserves when omitted on PUT.
	r = alice.do("POST", "/api/hosts", map[string]any{
		"name":     "default-disc",
		"address":  "10.0.0.11",
		"port":     22,
		"username": "alice",
		"auth":     "password",
		"password": "secret",
	})
	mustStatus(t, r, http.StatusCreated, "create default auto_discover")
	hostID := int64(r.json()["id"].(float64))
	if r.json()["auto_discover_agents"] != true {
		t.Fatalf("expected auto_discover_agents=true by default, got %v", r.json()["auto_discover_agents"])
	}

	// Switching a password host to ask via PUT is rejected.
	r = alice.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":     "default-disc",
		"address":  "10.0.0.11",
		"port":     22,
		"username": "alice",
		"auth":     "ask",
	})
	mustStatus(t, r, http.StatusUnprocessableEntity, "PUT switch to ask rejected")
	extra, _ = r.json()["extra"].(map[string]any)
	if extra["field"] != "auth" || extra["reason"] != "ask_retired" {
		t.Fatalf("PUT ask extra = %v, want field=auth reason=ask_retired", extra)
	}

	// Explicit false on create is stored, and omitted on PUT preserves false.
	r = alice.do("POST", "/api/hosts", map[string]any{
		"name":                 "ops-only",
		"address":              "10.0.0.12",
		"port":                 22,
		"username":             "ops",
		"auth":                 "password",
		"password":             "secret",
		"auto_discover_agents": false,
	})
	mustStatus(t, r, http.StatusCreated, "create auto_discover=false")
	opsID := int64(r.json()["id"].(float64))
	if r.json()["auto_discover_agents"] != false {
		t.Fatalf("expected auto_discover_agents=false, got %v", r.json()["auto_discover_agents"])
	}
	r = alice.do("PUT", fmt.Sprintf("/api/hosts/%d", opsID), map[string]any{
		"name":     "ops-only-renamed",
		"address":  "10.0.0.12",
		"port":     22,
		"username": "ops",
		"auth":     "password",
	})
	mustStatus(t, r, http.StatusOK, "PUT omitting auto_discover_agents")
	if r.json()["auto_discover_agents"] != false {
		t.Fatalf("expected auto_discover_agents preserved as false, got %v", r.json()["auto_discover_agents"])
	}

	// 3. Legacy ask row in DB remains readable (access_state=legacy_ask) and upgradeable to key.
	legacy, err := h.store.CreateHost(t.Context(), &store.Host{
		OwnerID: uid, Name: "legacy-ask", Address: "10.0.0.13", Port: 22, Username: "alice",
		Auth: store.AuthAsk, Persistence: store.PersistTmux, AutoDiscoverAgents: true,
	})
	if err != nil {
		t.Fatalf("seed legacy ask: %v", err)
	}
	gr := alice.do("GET", fmt.Sprintf("/api/hosts/%d", legacy.ID), nil)
	mustStatus(t, gr, http.StatusOK, "get legacy ask")
	if gr.json()["access_state"] != store.AccessLegacyAsk || gr.json()["credential_kind"] != store.CredKindNone {
		t.Fatalf("legacy ask state=%v kind=%v", gr.json()["access_state"], gr.json()["credential_kind"])
	}
	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "upgrade-k", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "generate key")
	credID := int64(kr.json()["id"].(float64))
	ur := alice.do("PUT", fmt.Sprintf("/api/hosts/%d", legacy.ID), map[string]any{
		"name":          "legacy-ask",
		"address":       "10.0.0.13",
		"port":          22,
		"username":      "alice",
		"auth":          "key",
		"credential_id": credID,
	})
	mustStatus(t, ur, http.StatusOK, "upgrade legacy ask to key")
	if ur.json()["credential_kind"] != store.CredKindPrivateKey || ur.json()["access_state"] != store.AccessHostKeyUnverified {
		t.Fatalf("upgraded host kind=%v state=%v", ur.json()["credential_kind"], ur.json()["access_state"])
	}
}

func TestHostExperienceDecoupledAndJumpCascade(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "key-1", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	keyID := int64(kr.json()["id"].(float64))

	// Jump host (password) + downstream host (key) with full environment capabilities.
	rJump := alice.do("POST", "/api/hosts", map[string]any{
		"name": "jump-box", "address": "10.0.0.1", "port": 22, "username": "alice", "auth": "password", "password": "pw",
	})
	mustStatus(t, rJump, http.StatusCreated, "create jump")
	jumpID := int64(rJump.json()["id"].(float64))

	rDown := alice.do("POST", "/api/hosts", map[string]any{
		"name": "inner-box", "address": "10.0.0.2", "port": 22, "username": "alice", "auth": "key", "credential_id": keyID, "jump_host_id": jumpID,
	})
	mustStatus(t, rDown, http.StatusCreated, "create downstream")
	downID := int64(rDown.json()["id"].(float64))

	// Pin both host keys and seed herdr + corrald running on inner-box.
	for _, hid := range []int64{jumpID, downID} {
		if err := h.store.PinHostKey(ctx, uid, hid, &store.HostKey{KeyType: "ssh-ed25519", KeyData: []byte("k"), Fingerprint: "SHA256:fp" + strconv.FormatInt(hid, 10)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.store.SaveHostCapabilities(ctx, uid, downID, &store.HostCapabilities{
		Tmux: store.CapInstalled, Herdr: store.CapInstalled, OS: "Linux", Arch: "amd64", CheckedAt: 1700000000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpsertCorraldHost(ctx, &store.CorraldHost{HostID: downID, State: "running"}); err != nil {
		t.Fatal(err)
	}

	// Both ready before vault swap.
	gDown := alice.do("GET", fmt.Sprintf("/api/hosts/%d", downID), nil).json()
	if gDown["access_state"] != store.AccessReady || gDown["credential_kind"] != store.CredKindPrivateKey || gDown["experience_level"] != LevelFull {
		t.Fatalf("ready state mismatch: %v", gDown)
	}

	// Swap vault key -> unreadable credential preserves credential_id and ciphertext,
	// keeps experience_level="full" decoupled, and propagates jump_unavailable!
	origVault := h.srv.vault
	otherVault, err := vault.New(bytes.Repeat([]byte{0x44}, 32), bytes.Repeat([]byte{0x55}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h.srv.vault = otherVault
	gDownUnreadable := alice.do("GET", fmt.Sprintf("/api/hosts/%d", downID), nil).json()
	if gDownUnreadable["experience_level"] != LevelFull {
		t.Fatalf("experience_level must stay full when unreadable, got %v", gDownUnreadable["experience_level"])
	}
	if gDownUnreadable["access_state"] != store.AccessJumpUnavailable {
		t.Fatalf("expected jump_unavailable because jump host is unreadable, got %v", gDownUnreadable["access_state"])
	}
	if gDownUnreadable["credential_kind"] != store.CredKindPrivateKey {
		t.Fatalf("downstream credential_kind must stay private_key, got %v", gDownUnreadable["credential_kind"])
	}
	// Verify DB row preserved original credential_id and ciphertext untouched.
	dbHost, err := h.store.Host(ctx, uid, downID)
	if err != nil || dbHost.CredentialID == nil || *dbHost.CredentialID != keyID {
		t.Fatalf("credential_id was cleared or changed: %+v err=%v", dbHost, err)
	}
	dbCred, err := h.store.Credential(ctx, uid, keyID)
	if err != nil || len(dbCred.Ciphertext) == 0 {
		t.Fatalf("credential ciphertext was lost: err=%v", err)
	}

	// Restoring vault restores ready automatically.
	h.srv.vault = origVault
	gRestored := alice.do("GET", fmt.Sprintf("/api/hosts/%d", downID), nil).json()
	if gRestored["access_state"] != store.AccessReady {
		t.Fatalf("expected ready after vault restored, got %v", gRestored["access_state"])
	}

	// EvaluateHostAccess decision table sanity check.
	readyJump := &store.Host{ID: 1, Auth: store.AuthKey, CredentialID: &keyID, HostKeyTrusted: true, AccessState: store.AccessReady}
	brokenJump := &store.Host{ID: 1, Auth: store.AuthAsk, AccessReason: store.AccessReasonPasswordPolicy, AccessState: store.AccessNeedsCredential}
	downHost := &store.Host{ID: 2, Auth: store.AuthKey, CredentialID: &keyID, JumpHostID: &readyJump.ID, HostKeyTrusted: true}
	d1 := EvaluateHostAccess(downHost, readyJump)
	if !d1.CanOpenSession || !d1.CanDialUnattended || !d1.CanRestoreSession || !d1.CanStartCode || d1.CanServeAsJump {
		t.Fatalf("unexpected ready downstream decision: %+v", d1)
	}
	d2 := EvaluateHostAccess(downHost, brokenJump)
	if d2.AccessState != store.AccessJumpUnavailable || d2.CanOpenSession || d2.CanDialUnattended || d2.CanInstallTools || d2.CredentialKind != store.CredKindPrivateKey {
		t.Fatalf("unexpected blocked downstream decision: %+v", d2)
	}
}

func TestInstallKeyIdempotencyAndNoneAuthGuard(t *testing.T) {
	t.Run("idempotent operation_id reuses generated key, blocks conflict, never stores secrets", func(t *testing.T) {
		h := newHarness(t)
		alice := h.member(h.admin(), "alice")
		uid := h.userID(alice)
		home := t.TempDir()
		srv := h.sshServer(home)
		srv.AcceptKeysFrom(filepath.Join(home, ".ssh", "authorized_keys"))
		srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool { return strings.HasPrefix(cmd, "sh -c ") }))
		fp := ssh.FingerprintSHA256(srv.HostKey)

		const opID = "op-new-host-001"
		const secretPw = "alice-pass"
		payload := map[string]any{
			"name":               "fresh-box",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "key",
			"install_password":   secretPw,
			"generate_key_name":  "fresh-box key",
			"save_generated_key": true,
			"operation_id":       opID,
			"verify_first_use":   true,
			"accept_fingerprint": fp,
		}

		// First call installs key and returns created_credential_id + host_key_token.
		r1 := alice.do("POST", "/api/hosts/install-key", payload)
		mustStatus(t, r1, http.StatusOK, "first install-key")
		j1 := r1.json()
		if j1["ok"] != true || j1["installed"] != "added" {
			t.Fatalf("first install-key failed: %s", r1.Body)
		}
		credID1 := int64(j1["created_credential_id"].(float64))
		if credID1 <= 0 || j1["generated_key_name"] != "fresh-box key" || j1["generated_public_key_fp"] == "" || j1["host_key_token"] == "" {
			t.Fatalf("missing generated key metadata: %s", r1.Body)
		}

		// Second call with identical operation_id returns cached result with same credential_id and no duplicate key.
		r2 := alice.do("POST", "/api/hosts/install-key", payload)
		mustStatus(t, r2, http.StatusOK, "retry install-key")
		j2 := r2.json()
		if int64(j2["created_credential_id"].(float64)) != credID1 {
			t.Fatalf("retry created different credential: %v vs %d", j2["created_credential_id"], credID1)
		}
		creds, err := h.store.ListCredentials(t.Context(), uid)
		if err != nil || len(creds) != 1 {
			t.Fatalf("expected exactly 1 credential after idempotent retry, got %d (err=%v)", len(creds), err)
		}

		// Reusing same operation_id with a different target returns 409 operation_conflict.
		conflictPayload := map[string]any{
			"name":               "other-box",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "otheruser",
			"auth":               "key",
			"install_password":   secretPw,
			"generate_key_name":  "fresh-box key",
			"operation_id":       opID,
			"verify_first_use":   true,
			"accept_fingerprint": fp,
		}
		rc := alice.do("POST", "/api/hosts/install-key", conflictPayload)
		mustStatus(t, rc, http.StatusConflict, "operation_id conflict")
		if rc.code() != "operation_conflict" {
			t.Fatalf("expected operation_conflict, got %s", rc.Body)
		}

		// Verify host_install_key_ops stores zero plaintext password or private key material.
		opRow, err := h.store.GetInstallKeyOp(t.Context(), uid, opID)
		if err != nil {
			t.Fatalf("GetInstallKeyOp: %v", err)
		}
		if strings.Contains(opRow.ResultJSON, secretPw) || strings.Contains(opRow.ResultJSON, "PRIVATE KEY") {
			t.Fatalf("host_install_key_ops leaked secret material: %s", opRow.ResultJSON)
		}

		// Follow-up POST /api/hosts with created_credential_id + host_key_token saves host with pinned key.
		cr := alice.do("POST", "/api/hosts", map[string]any{
			"name":           "fresh-box",
			"address":        "127.0.0.1",
			"port":           srv.Addr.Port,
			"username":       "alice",
			"auth":           "key",
			"credential_id":  credID1,
			"host_key_token": j1["host_key_token"],
		})
		mustStatus(t, cr, http.StatusCreated, "follow-up create host")
		if cr.json()["host_key_trusted"] != true || cr.json()["access_state"] != store.AccessReady {
			t.Fatalf("expected trusted ready host, got %s", cr.Body)
		}
	})

	t.Run("concurrent identical operation_id claims atomically and creates at most 1 credential", func(t *testing.T) {
		h := newHarness(t)
		alice := h.member(h.admin(), "alice")
		uid := h.userID(alice)
		home := t.TempDir()
		srv := h.sshServer(home)
		srv.AcceptKeysFrom(filepath.Join(home, ".ssh", "authorized_keys"))
		baseExec := testutil.ShellExec(home, func(cmd string) bool { return strings.HasPrefix(cmd, "sh -c ") })
		srv.HandleExec(func(cmd string) func(ssh.Channel) {
			fn := baseExec(cmd)
			if fn == nil {
				return nil
			}
			return func(ch ssh.Channel) {
				// Hold the first request in-flight briefly so the second goroutine overlaps.
				time.Sleep(120 * time.Millisecond)
				fn(ch)
			}
		})
		fp := ssh.FingerprintSHA256(srv.HostKey)

		payload := map[string]any{
			"name":               "conc-box",
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "key",
			"install_password":   "alice-pass",
			"generate_key_name":  "conc-box key",
			"save_generated_key": true,
			"operation_id":       "op-concurrent-001",
			"verify_first_use":   true,
			"accept_fingerprint": fp,
		}

		startCh := make(chan struct{})
		resps := make([]resp, 2)
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-startCh
				resps[idx] = alice.do("POST", "/api/hosts/install-key", payload)
			}(i)
		}
		close(startCh)
		wg.Wait()

		okCount := 0
		inFlightCount := 0
		for _, r := range resps {
			if r.Status == http.StatusOK && r.json()["ok"] == true {
				okCount++
			} else if r.Status == http.StatusConflict && r.code() == "operation_in_flight" {
				inFlightCount++
			} else {
				t.Fatalf("unexpected concurrent install-key response: status=%d body=%s", r.Status, r.Body)
			}
		}
		if okCount != 1 || inFlightCount != 1 {
			t.Fatalf("expected 1 OK + 1 operation_in_flight (or cached), got ok=%d in_flight=%d", okCount, inFlightCount)
		}
		creds, err := h.store.ListCredentials(t.Context(), uid)
		if err != nil {
			t.Fatalf("ListCredentials: %v", err)
		}
		if len(creds) != 1 {
			t.Fatalf("expected at most 1 Ed25519 credential in credentials table, got %d", len(creds))
		}
	})

	t.Run("catches SSH none authentication false positive", func(t *testing.T) {
		h := newHarness(t)
		alice := h.member(h.admin(), "alice")

		// Start an in-process SSH server with NoClientAuth: true that answers installKeyCommand
		// with "<nonce> OK added" and accepts the verify dial via SSH "none" auth without
		// ever invoking PublicKeyCallback / signer.Sign!
		_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		hostSigner, err := ssh.NewSignerFromKey(hostPriv)
		if err != nil {
			t.Fatal(err)
		}
		hostFP := ssh.FingerprintSHA256(hostSigner.PublicKey())

		scfg := &ssh.ServerConfig{NoClientAuth: true}
		scfg.AddHostKey(hostSigner)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					sconn, chans, reqs, err := ssh.NewServerConn(c, scfg)
					if err != nil {
						return
					}
					defer sconn.Close()
					go ssh.DiscardRequests(reqs)
					for newCh := range chans {
						if newCh.ChannelType() != "session" {
							_ = newCh.Reject(ssh.UnknownChannelType, "unknown")
							continue
						}
						ch, creqs, err := newCh.Accept()
						if err != nil {
							continue
						}
						go func(ch ssh.Channel, creqs <-chan *ssh.Request) {
							for req := range creqs {
								if req.Type == "exec" && len(req.Payload) >= 4 {
									var payload struct{ Cmd string }
									_ = ssh.Unmarshal(req.Payload, &payload)
									_ = req.Reply(true, nil)
									// Extract the 24-char hex nonce passed right after " corral '".
									nonce := ""
									if _, after, ok := strings.Cut(payload.Cmd, " corral '"); ok {
										nonce, _, _ = strings.Cut(after, "'")
									}
									if nonce != "" {
										_, _ = io.WriteString(ch, "\n"+nonce+" OK added\n")
									}
									_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
									_ = ch.Close()
									return
								}
								_ = req.Reply(false, nil)
							}
						}(ch, creqs)
					}
				}(conn)
			}
		}()

		port := ln.Addr().(*net.TCPAddr).Port
		kr := alice.do("POST", "/api/credentials", map[string]any{"name": "none-test-key", "mode": "generate"})
		mustStatus(t, kr, http.StatusCreated, "create key")
		credID := int64(kr.json()["id"].(float64))

		r := alice.do("POST", "/api/hosts/install-key", map[string]any{
			"name":               "none-auth-box",
			"address":            "127.0.0.1",
			"port":               port,
			"username":           "alice",
			"auth":               "key",
			"credential_id":      credID,
			"install_password":   "unused",
			"verify_first_use":   true,
			"accept_fingerprint": hostFP,
		})
		mustStatus(t, r, http.StatusOK, "install-key against none-auth server")
		j := r.json()
		if j["ok"] != false || j["stage"] != "verify:auth" || j["reason"] != "key_not_challenged" {
			t.Fatalf("expected ok=false stage=verify:auth reason=key_not_challenged, got %s", r.Body)
		}
	})
}

func TestAdminSecurityPolicyCascadePreviewAndDisconnect(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		t.Run(fmt.Sprintf("disconnect=%v", disconnect), func(t *testing.T) {
			h := newHarness(t)
			admin := h.admin()
			bob := h.member(admin, "bob")
			home := t.TempDir()
			srv := h.sshServer(home)
			fp := ssh.FingerprintSHA256(srv.HostKey)

			// Create key for downstream host.
			kr := bob.do("POST", "/api/credentials", map[string]any{"name": "down-key", "mode": "generate"})
			mustStatus(t, kr, http.StatusCreated, "create key")
			keyID := int64(kr.json()["id"].(float64))
			pubKey := kr.json()["public_key"].(string)
			authPath := filepath.Join(home, ".ssh", "authorized_keys")
			if err := os.MkdirAll(filepath.Dir(authPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(authPath, []byte(pubKey+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			srv.AcceptKeysFrom(authPath)

			// Jump host with saved password.
			rJump := bob.do("POST", "/api/hosts", map[string]any{
				"name": "pw-jump", "address": "127.0.0.1", "port": srv.Addr.Port,
				"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
			})
			mustStatus(t, rJump, http.StatusCreated, "create jump")
			jumpID := int64(rJump.json()["id"].(float64))

			// Open live session on jump host (also pins host key).
			sJump := bob.do("POST", "/api/sessions", map[string]any{
				"host_id": jumpID, "open": map[string]any{"kind": "shell"}, "accept_fingerprint": fp,
			})
			mustStatus(t, sJump, http.StatusCreated, "open jump session")
			jumpSessID := sJump.json()["id"].(string)

			// Downstream key host through jump host.
			rDown := bob.do("POST", "/api/hosts", map[string]any{
				"name": "key-down", "address": "127.0.0.1", "port": srv.Addr.Port,
				"username": "alice", "auth": "key", "credential_id": keyID, "jump_host_id": jumpID, "persistence": "none",
			})
			mustStatus(t, rDown, http.StatusCreated, "create downstream")
			downID := int64(rDown.json()["id"].(float64))

			// Open live session on downstream host too.
			sDown := bob.do("POST", "/api/sessions", map[string]any{
				"host_id": downID, "open": map[string]any{"kind": "shell"}, "accept_fingerprint": fp,
			})
			mustStatus(t, sDown, http.StatusCreated, "open downstream session")
			downSessID := sDown.json()["id"].(string)

			// Preview must report total_hosts=1, downstream_blocked_count=1, active_session_count=2.
			prev := admin.do("GET", "/api/admin/security-policy", nil)
			mustStatus(t, prev, http.StatusOK, "get policy preview")
			imp, _ := prev.json()["saved_password_impact"].(map[string]any)
			if int(imp["total_hosts"].(float64)) != 1 || int(imp["downstream_blocked_count"].(float64)) != 1 || int(imp["active_session_count"].(float64)) != 2 {
				t.Fatalf("unexpected preview impact: %v", imp)
			}

			// Enable forbid_saved_password with disconnect_active_sessions flag.
			put := admin.do("PUT", "/api/admin/security-policy", map[string]any{
				"forbid_saved_password":      true,
				"disconnect_active_sessions": disconnect,
			})
			mustStatus(t, put, http.StatusOK, "enable forbid_saved_password")
			cleared, _ := put.json()["cleared"].(map[string]any)
			if int(cleared["hosts_cleared"].(float64)) != 1 {
				t.Fatalf("hosts_cleared = %v, want 1", cleared)
			}

			// Verify jump host is needs_credential (password_policy) and downstream is jump_unavailable with private_key intact.
			gj := bob.do("GET", fmt.Sprintf("/api/hosts/%d", jumpID), nil).json()
			if gj["access_state"] != store.AccessNeedsCredential || gj["access_reason"] != store.AccessReasonPasswordPolicy {
				t.Fatalf("jump host after policy: %v", gj)
			}
			gd := bob.do("GET", fmt.Sprintf("/api/hosts/%d", downID), nil).json()
			if gd["access_state"] != store.AccessJumpUnavailable || gd["credential_kind"] != store.CredKindPrivateKey {
				t.Fatalf("downstream host after policy: %v", gd)
			}

			// Check active sessions according to disconnect flag.
			bobUID := h.userID(bob)
			sj, _ := h.terms.Get(bobUID, jumpSessID)
			sd, _ := h.terms.Get(bobUID, downSessID)
			if disconnect {
				if int(cleared["disconnected_sessions"].(float64)) != 2 {
					t.Fatalf("disconnected_sessions = %v, want 2", cleared["disconnected_sessions"])
				}
				if sj.State() == "running" || sd.State() == "running" {
					t.Fatalf("expected sessions disconnected, got jump=%s down=%s", sj.State(), sd.State())
				}
			} else {
				if cleared["disconnected_sessions"] != nil && int(cleared["disconnected_sessions"].(float64)) != 0 {
					t.Fatalf("expected 0 disconnected sessions by default, got %v", cleared["disconnected_sessions"])
				}
				if sj.State() != "running" || sd.State() != "running" {
					t.Fatalf("expected sessions kept alive when disconnect=false, got jump=%s down=%s", sj.State(), sd.State())
				}
				_ = bob.do("DELETE", "/api/sessions/"+jumpSessID, nil)
				_ = bob.do("DELETE", "/api/sessions/"+downSessID, nil)
			}
		})
	}
}

func TestHostKeyChangeFreezesCorraldByDefault(t *testing.T) {
	h := newHarness(t)
	h.srv.corrald.SetDist(makeFakeCorraldDist())
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	srv := h.sshServer(t.TempDir())
	oldFP := ssh.FingerprintSHA256(srv.HostKey)

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "corrald-freeze", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))

	if err := h.store.PinHostKey(t.Context(), uid, hostID, &store.HostKey{
		KeyType: srv.HostKey.Type(), KeyData: srv.HostKey.Marshal(), Fingerprint: oldFP,
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpsertCorraldHost(t.Context(), &store.CorraldHost{
		HostID: hostID, State: "running", BoundFingerprint: oldFP, BoundUsername: "alice", BoundGateway: "gw-test",
	}); err != nil {
		t.Fatal(err)
	}

	// Rotate host key.
	srv.RotateHostKey()
	newFP := ssh.FingerprintSHA256(srv.HostKey)

	// Attempting to open session detects host_key_changed, reports corrald_enabled=true,
	// and IMMEDIATELY freezes corrald into rebind before user confirmation!
	r = alice.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID, "open": map[string]any{"kind": "shell"},
	})
	mustStatus(t, r, http.StatusConflict, "host_key_changed")
	if r.code() != "host_key_changed" {
		t.Fatalf("expected host_key_changed, got %s", r.Body)
	}
	extra, _ := r.json()["extra"].(map[string]any)
	if extra["corrald_enabled"] != true {
		t.Fatalf("expected corrald_enabled=true on mismatch, got %v", extra)
	}
	chFrozen, err := h.store.CorraldHost(t.Context(), uid, hostID)
	if err != nil || chFrozen.State != "rebind" {
		t.Fatalf("corrald must freeze immediately to rebind on host_key_changed, got %+v err=%v", chFrozen, err)
	}

	// Confirming rotation WITHOUT keep_corrald (omitted/nil) MUST default to false (keep frozen in rebind!).
	r = alice.do("POST", "/api/sessions", map[string]any{
		"host_id":            hostID,
		"open":               map[string]any{"kind": "shell"},
		"accept_fingerprint": newFP,
	})
	mustStatus(t, r, http.StatusCreated, "accept host key default keep_corrald=false")
	sid := r.json()["id"].(string)
	t.Cleanup(func() { alice.do("DELETE", "/api/sessions/"+sid, nil) })

	chAfter, err := h.store.CorraldHost(t.Context(), uid, hostID)
	if err != nil || chAfter.State != "rebind" {
		t.Fatalf("omitting keep_corrald must leave corrald frozen in rebind, got state=%q fp=%q", chAfter.State, chAfter.BoundFingerprint)
	}
}

func TestAdhocTemporaryTerminal(t *testing.T) {
	t.Run("opens ephemeral session without writing DB rows", func(t *testing.T) {
		h := newHarness(t)
		alice := h.member(h.admin(), "alice")
		uid := h.userID(alice)
		srv := h.sshServer(t.TempDir())
		wantFP := ssh.FingerprintSHA256(srv.HostKey)

		// 1. First connect without accept_fingerprint stops with 409 host_key_unknown + full 43-char SHA256 fp.
		r1 := alice.do("POST", "/api/adhoc/sessions", map[string]any{
			"address":  "127.0.0.1",
			"port":     srv.Addr.Port,
			"username": "alice",
			"auth":     "password",
			"password": "alice-pass",
		})
		mustStatus(t, r1, http.StatusConflict, "adhoc first-use stop")
		if r1.code() != "host_key_unknown" {
			t.Fatalf("code = %q, want host_key_unknown (%s)", r1.code(), r1.Body)
		}
		extra, _ := r1.json()["extra"].(map[string]any)
		gotFP, _ := extra["got"].(string)
		if gotFP != wantFP || !strings.HasPrefix(gotFP, "SHA256:") || len(strings.TrimPrefix(gotFP, "SHA256:")) != 43 {
			t.Fatalf("expected full 43-char SHA256 fingerprint %q, got %q", wantFP, gotFP)
		}

		// 2. Confirm fingerprint -> opens live ephemeral shell.
		r2 := alice.do("POST", "/api/adhoc/sessions", map[string]any{
			"address":            "127.0.0.1",
			"port":               srv.Addr.Port,
			"username":           "alice",
			"auth":               "password",
			"password":           "alice-pass",
			"accept_fingerprint": wantFP,
			"cols":               80,
			"rows":               24,
		})
		mustStatus(t, r2, http.StatusCreated, "adhoc open")
		j2 := r2.json()
		sid := j2["id"].(string)
		t.Cleanup(func() { alice.do("DELETE", "/api/sessions/"+sid, nil) })
		if int64(j2["host_id"].(float64)) != 0 || j2["ephemeral"] != true || j2["persistence"] != store.PersistNone {
			t.Fatalf("unexpected adhoc session payload: %s", r2.Body)
		}

		// 3. Verify ZERO rows written to hosts, credentials, host_keys, open_tabs!
		hosts, err := h.store.ListHosts(t.Context(), uid)
		if err != nil || len(hosts) != 0 {
			t.Fatalf("expected 0 hosts, got %d (err=%v)", len(hosts), err)
		}
		creds, err := h.store.ListCredentials(t.Context(), uid)
		if err != nil || len(creds) != 0 {
			t.Fatalf("expected 0 credentials, got %d (err=%v)", len(creds), err)
		}
		pinned, err := h.store.ListPinnedHostIDs(t.Context(), uid)
		if err != nil || len(pinned) != 0 {
			t.Fatalf("expected 0 pinned host keys, got %d (err=%v)", len(pinned), err)
		}
		tabs, err := h.store.OpenTabs(t.Context(), 100)
		if err != nil || len(tabs) != 0 {
			t.Fatalf("expected 0 open_tabs, got %d (err=%v)", len(tabs), err)
		}
	})

	t.Run("enforces netguard allowed/denied networks", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.AllowedNetworks = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
		})
		alice := h.member(h.admin(), "alice")
		r := alice.do("POST", "/api/adhoc/sessions", map[string]any{
			"address":  "127.0.0.1",
			"port":     22,
			"username": "alice",
			"auth":     "password",
			"password": "pw",
		})
		mustStatus(t, r, http.StatusForbidden, "adhoc netguard")
		if r.code() != "target_forbidden" {
			t.Fatalf("expected target_forbidden, got %s", r.Body)
		}
	})

	// Sanity check JSON marshaling of Host includes new fields.
	raw, _ := json.Marshal(&store.Host{AutoDiscoverAgents: true, CredentialKind: store.CredKindPrivateKey, AccessState: store.AccessReady})
	if !strings.Contains(string(raw), `"auto_discover_agents":true`) || !strings.Contains(string(raw), `"access_state":"ready"`) {
		t.Fatalf("unexpected Host json: %s", raw)
	}
}

func TestM1InstallKeyStaysInFlightDuringRemoteInstall(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	home := t.TempDir()
	srv := h.sshServer(home)
	srv.AcceptKeysFrom(filepath.Join(home, ".ssh", "authorized_keys"))
	baseExec := testutil.ShellExec(home, func(cmd string) bool { return strings.HasPrefix(cmd, "sh -c ") })

	execStarted := make(chan struct{})
	releaseExec := make(chan struct{})
	var execOnce sync.Once
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		fn := baseExec(cmd)
		if fn == nil {
			return nil
		}
		return func(ch ssh.Channel) {
			execOnce.Do(func() { close(execStarted) })
			<-releaseExec
			fn(ch)
		}
	})
	fp := ssh.FingerprintSHA256(srv.HostKey)

	const opID = "op-midflight-key-saved-001"
	payload := map[string]any{
		"name":               "midflight-box",
		"address":            "127.0.0.1",
		"port":               srv.Addr.Port,
		"username":           "alice",
		"auth":               "key",
		"install_password":   "alice-pass",
		"generate_key_name":  "midflight-box key",
		"save_generated_key": true,
		"operation_id":       opID,
		"verify_first_use":   true,
		"accept_fingerprint": fp,
	}

	firstDone := make(chan resp, 1)
	go func() {
		firstDone <- alice.do("POST", "/api/hosts/install-key", payload)
	}()

	// Wait until genKey has already persisted the generated credential and
	// remote install exec has started on the SSH server.
	select {
	case <-execStarted:
	case <-time.After(5 * time.Second):
		close(releaseExec)
		t.Fatal("timed out waiting for remote install exec to start")
	}

	// Verify DB row STILL holds state='in_flight' alongside the saved credential_id.
	opRow, err := h.store.GetInstallKeyOp(t.Context(), uid, opID)
	if err != nil {
		close(releaseExec)
		t.Fatalf("GetInstallKeyOp mid-flight: %v", err)
	}
	if opRow.State != store.InstallKeyStateInFlight {
		close(releaseExec)
		t.Fatalf("mid-flight state = %q, want %q", opRow.State, store.InstallKeyStateInFlight)
	}
	if opRow.CredentialID == nil || *opRow.CredentialID <= 0 {
		close(releaseExec)
		t.Fatalf("expected credential_id persisted via SaveInstallKeyProgress mid-flight, got %+v", opRow)
	}

	// Second concurrent request arriving AFTER key save / during remote install
	// MUST receive 409 operation_in_flight (not claim concurrently!).
	r2 := alice.do("POST", "/api/hosts/install-key", payload)
	close(releaseExec)

	if r2.Status != http.StatusConflict || r2.code() != "operation_in_flight" {
		t.Fatalf("concurrent mid-flight request: status=%d body=%s, want 409 operation_in_flight", r2.Status, r2.Body)
	}

	r1 := <-firstDone
	mustStatus(t, r1, http.StatusOK, "first install-key completes")
	if r1.json()["ok"] != true {
		t.Fatalf("first install-key not ok: %s", r1.Body)
	}
	creds, err := h.store.ListCredentials(t.Context(), uid)
	if err != nil || len(creds) != 1 {
		t.Fatalf("expected exactly 1 generated credential, got %d (err=%v)", len(creds), err)
	}
}
