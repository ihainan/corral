package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

func mustDecodeKey(t *testing.T, b64 string) []byte {
	t.Helper()
	k, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(k) != 32 {
		t.Fatalf("decode key: %v", err)
	}
	return k
}

// seedAllSecretTypes inserts credentials (password + private_key), a TOTP
// secret, and a translate API key sealed under v. Returns the secret plaintexts
// so tests can assert they decrypt accurately and NEVER appear in logs/output.
func seedAllSecretTypes(t *testing.T, st *store.Store, v *vault.Vault, suffix string) (uid int64, credIDs []int64, plaintexts []string) {
	t.Helper()
	ctx := context.Background()
	u, err := st.CreateUser(ctx, "user-"+suffix, "User "+suffix, "hash", store.RoleMember)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	pwPlain := `{"password":"pw-secret-` + suffix + `-XYZ"}`
	keyPlain := `{"private_key":"-----BEGIN PRIVATE KEY-----\nkey-secret-` + suffix + `\n-----END PRIVATE KEY-----","passphrase":"pass-` + suffix + `"}`
	totpPlain := "totp-secret-" + suffix + "-ABC"
	transPlain := "sk-translate-secret-" + suffix + "-999"

	cid1, err := st.ReserveCredential(ctx, u.ID, "pw-"+suffix, store.CredPassword, "")
	if err != nil {
		t.Fatalf("ReserveCredential 1: %v", err)
	}
	s1, err := v.Seal([]byte(pwPlain), (store.SealedSecret{Table: store.SealedKindCredential, ID: cid1, OwnerID: u.ID}).AAD())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FillCredential(ctx, u.ID, cid1, s1.Ciphertext, s1.WrappedKey, s1.KeyID); err != nil {
		t.Fatal(err)
	}

	cid2, err := st.ReserveCredential(ctx, u.ID, "key-"+suffix, store.CredPrivateKey, "ssh-ed25519 AAAA")
	if err != nil {
		t.Fatalf("ReserveCredential 2: %v", err)
	}
	s2, err := v.Seal([]byte(keyPlain), (store.SealedSecret{Table: store.SealedKindCredential, ID: cid2, OwnerID: u.ID}).AAD())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FillCredential(ctx, u.ID, cid2, s2.Ciphertext, s2.WrappedKey, s2.KeyID); err != nil {
		t.Fatal(err)
	}

	// Enable TOTP directly via EnableTOTP requires a login session; use EnableTOTP with a test login session.
	if err := st.CreateLoginSession(ctx, "tok-"+suffix, u.ID, "127.0.0.1", "test"); err != nil {
		t.Fatal(err)
	}
	stotp, err := v.Seal([]byte(totpPlain), (store.SealedSecret{Table: store.SealedKindTOTP, ID: u.ID, OwnerID: u.ID}).AAD())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EnableTOTP(ctx, u.ID, store.TOTPSecret{
		Ciphertext: stotp.Ciphertext, WrappedKey: stotp.WrappedKey, KeyID: stotp.KeyID, LastStep: 1,
	}, []string{"rc1"}, "hash", "tok-"+suffix); err != nil {
		t.Fatal(err)
	}

	strans, err := v.Seal([]byte(transPlain), (store.SealedSecret{Table: store.SealedKindTranslate, ID: u.ID, OwnerID: u.ID}).AAD())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTranslateConfig(ctx, &store.TranslateConfig{
		UserID: u.ID, Enabled: true, Mode: "translate", TargetLang: "zh-CN",
		BaseURL: "https://api.example.com/v1", Model: "m",
		Ciphertext: strans.Ciphertext, WrappedKey: strans.WrappedKey, KeyID: strans.KeyID,
	}); err != nil {
		t.Fatal(err)
	}

	return u.ID, []int64{cid1, cid2}, []string{pwPlain, keyPlain, totpPlain, transPlain}
}

func assertNoSecrets(t *testing.T, label, text string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(text, s) {
			t.Fatalf("%s leaked secret %q", label, s)
		}
	}
}

func TestMasterKeyRotationEndToEnd(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	oldB64 := randomMasterKey(t)
	newB64 := randomMasterKey(t)
	oldKey := mustDecodeKey(t, oldB64)
	newKey := mustDecodeKey(t, newB64)

	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	vOld, err := vault.New(oldKey)
	if err != nil {
		t.Fatal(err)
	}
	uid, cids, plains := seedAllSecretTypes(t, st, vOld, "rot1")
	_ = st.Close()

	// Step 1: With current=new and previous=old, all secrets decrypt cleanly.
	vBoth, err := newVault(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	st, err = store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := st.ListAllSealedSecrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 4 {
		t.Fatalf("want 4 sealed secrets, got %d", len(secrets))
	}
	for _, sec := range secrets {
		if !vBoth.CanOpen(vault.Sealed{Ciphertext: sec.Ciphertext, WrappedKey: sec.WrappedKey, KeyID: sec.KeyID}, sec.AAD()) {
			t.Fatalf("failed to open %s/%d with (new, old)", sec.Table, sec.ID)
		}
	}
	_ = st.Close()

	// Step 2: Run `runRekey` via env (new + previous).
	t.Setenv("CORRAL_DATA_DIR", dataDir)
	t.Setenv("CORRAL_MASTER_KEY", newB64)
	t.Setenv("CORRAL_MASTER_KEY_FILE", "")
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS", oldB64)
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS_FILE", "")

	var outBuf, logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if err := runRekey(ctx, &outBuf, log); err != nil {
		t.Fatalf("runRekey: %v\nlogs: %s", err, logBuf.String())
	}
	if !strings.Contains(outBuf.String(), "processed=4") || !strings.Contains(outBuf.String(), "rekeyed=4") || !strings.Contains(outBuf.String(), "failed=0") || !strings.Contains(outBuf.String(), "remaining=0") {
		t.Fatalf("unexpected rekey output: %q", outBuf.String())
	}
	forbidden := append([]string{oldB64, newB64, "pw-secret-rot1-XYZ", "key-secret-rot1", "totp-secret-rot1-ABC", "sk-translate-secret-rot1-999"}, plains...)
	assertNoSecrets(t, "rekey stdout", outBuf.String(), forbidden...)
	assertNoSecrets(t, "rekey logs", logBuf.String(), forbidden...)

	// Step 3: Re-running `runRekey` is idempotent (skipped=4, rekeyed=0, failed=0).
	outBuf.Reset()
	if err := runRekey(ctx, &outBuf, log); err != nil {
		t.Fatalf("second runRekey: %v", err)
	}
	if !strings.Contains(outBuf.String(), "processed=4") || !strings.Contains(outBuf.String(), "rekeyed=0") || !strings.Contains(outBuf.String(), "skipped=4") || !strings.Contains(outBuf.String(), "failed=0") {
		t.Fatalf("unexpected second rekey output: %q", outBuf.String())
	}

	// Step 4: Remove previous key; new-key-only vault still decrypts every secret accurately.
	vNewOnly, err := newVault(newKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err = store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c1, err := st.Credential(ctx, uid, cids[0])
	if err != nil {
		t.Fatal(err)
	}
	got1, err := vNewOnly.Open(vault.Sealed{Ciphertext: c1.Ciphertext, WrappedKey: c1.WrappedKey, KeyID: c1.KeyID},
		(store.SealedSecret{Table: store.SealedKindCredential, ID: c1.ID, OwnerID: uid}).AAD())
	if err != nil {
		t.Fatalf("open rekeyed credential with new key only: %v", err)
	}
	var m map[string]string
	if err := json.Unmarshal(got1, &m); err != nil || m["password"] != "pw-secret-rot1-XYZ" {
		t.Fatalf("rekeyed plaintext mismatch: %q", got1)
	}
	totp, err := st.UserTOTP(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	gotTotp, err := vNewOnly.Open(vault.Sealed{Ciphertext: totp.Ciphertext, WrappedKey: totp.WrappedKey, KeyID: totp.KeyID},
		(store.SealedSecret{Table: store.SealedKindTOTP, ID: uid, OwnerID: uid}).AAD())
	if err != nil || string(gotTotp) != "totp-secret-rot1-ABC" {
		t.Fatalf("rekeyed totp mismatch: %q %v", gotTotp, err)
	}
	tc, err := st.TranslateConfigOf(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	gotTrans, err := vNewOnly.Open(vault.Sealed{Ciphertext: tc.Ciphertext, WrappedKey: tc.WrappedKey, KeyID: tc.KeyID},
		(store.SealedSecret{Table: store.SealedKindTranslate, ID: uid, OwnerID: uid}).AAD())
	if err != nil || string(gotTrans) != "sk-translate-secret-rot1-999" {
		t.Fatalf("rekeyed translate key mismatch: %q %v", gotTrans, err)
	}
}

func TestRekeyMidRunFailureNoDataLossAndResume(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	oldKey := mustDecodeKey(t, randomMasterKey(t))
	newKey := mustDecodeKey(t, randomMasterKey(t))
	vOld, _ := vault.New(oldKey)
	_, _, plains := seedAllSecretTypes(t, st, vOld, "mid")
	vBoth, _ := newVault(newKey, oldKey)

	// Simulate failure on the 2nd secret write.
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	writes := 0
	sum1, err := rekeyStore(ctx, st, vBoth, log, func(sec store.SealedSecret) error {
		writes++
		if writes == 2 {
			return errors.New("simulated disk io error")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("rekeyStore returned fatal error: %v", err)
	}
	if sum1.Processed != 4 || sum1.Rekeyed != 3 || sum1.Failed != 1 || sum1.Remaining != 1 {
		t.Fatalf("unexpected first run summary: %+v", sum1)
	}

	// All 4 secrets must STILL be decryptable under vBoth (zero data loss!).
	all, err := st.ListAllSealedSecrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sec := range all {
		if !vBoth.CanOpen(vault.Sealed{Ciphertext: sec.Ciphertext, WrappedKey: sec.WrappedKey, KeyID: sec.KeyID}, sec.AAD()) {
			t.Fatalf("data lost for %s/%d after simulated mid-run failure", sec.Table, sec.ID)
		}
	}

	// Re-running completes the remaining 1 row and skips the 3 already-current rows.
	sum2, err := rekeyStore(ctx, st, vBoth, log, nil)
	if err != nil {
		t.Fatalf("second rekeyStore: %v", err)
	}
	if sum2.Processed != 4 || sum2.Rekeyed != 1 || sum2.Skipped != 3 || sum2.Failed != 0 || sum2.Remaining != 0 {
		t.Fatalf("unexpected resume summary: %+v", sum2)
	}

	// Now new-only vault opens all 4 rows.
	vNewOnly, _ := newVault(newKey, nil)
	all, _ = st.ListAllSealedSecrets(ctx)
	for _, sec := range all {
		if !vNewOnly.CanOpen(vault.Sealed{Ciphertext: sec.Ciphertext, WrappedKey: sec.WrappedKey, KeyID: sec.KeyID}, sec.AAD()) {
			t.Fatalf("secret %s/%d not readable with new key after resume", sec.Table, sec.ID)
		}
	}
	assertNoSecrets(t, "mid-run logs", logBuf.String(), append([]string{"pw-secret-mid-XYZ", "key-secret-mid", "totp-secret-mid-ABC", "sk-translate-secret-mid-999"}, plains...)...)
}

func TestUnreadableSecretsDoNotBlockStartupAndLogOnceWithoutPlaintext(t *testing.T) {
	dataDir := t.TempDir()
	unknownB64 := randomMasterKey(t)
	oldB64 := randomMasterKey(t)
	newB64 := randomMasterKey(t)

	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	vUnknown, _ := vault.New(mustDecodeKey(t, unknownB64))
	vOld, _ := vault.New(mustDecodeKey(t, oldB64))
	_, _, badPlains := seedAllSecretTypes(t, st, vUnknown, "orphan")
	_, _, goodPlains := seedAllSecretTypes(t, st, vOld, "valid")
	_ = st.Close()

	// Start the real server with (new, old): must start cleanly despite 4 unreadable orphan secrets.
	addr := freeTCPAddr(t)
	srv, err := startHelperServerWithEnv(t, dataDir, addr, newB64, oldB64)
	if err != nil {
		t.Fatalf("server should not refuse startup on unreadable credentials: %v", err)
	}
	defer srv.stopSIGTERM(t)

	stderr := srv.stderr.String()
	// Each of the 4 unreadable secrets is logged once.
	if got := strings.Count(stderr, "stored secret cannot be decrypted with current or previous master key"); got != 4 {
		t.Fatalf("want 4 per-row unreadable warnings, got %d\nstderr:\n%s", got, stderr)
	}
	forbidden := append([]string{unknownB64, oldB64, newB64, "pw-secret-orphan-XYZ", "pw-secret-valid-XYZ", "totp-secret-orphan-ABC"}, append(badPlains, goodPlains...)...)
	assertNoSecrets(t, "startup stderr", stderr, forbidden...)
}

func startHelperServerWithEnv(t *testing.T, dataDir, listenAddr, masterKey, prevMasterKey string) (*runningServer, error) {
	t.Helper()
	env := cleanServerEnv(dataDir, listenAddr, masterKey)
	if prevMasterKey != "" {
		env = append(env, "CORRAL_MASTER_KEY_PREVIOUS="+prevMasterKey)
	}
	return runHelperWithEnv(t, env)
}

func TestRekeyReportsRemainingAndRejectsIdenticalKeys(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	oldB64 := randomMasterKey(t)
	newB64 := randomMasterKey(t)
	oldKey := mustDecodeKey(t, oldB64)
	newKey := mustDecodeKey(t, newB64)

	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	vOld, _ := vault.New(oldKey)
	uid, _, _ := seedAllSecretTypes(t, st, vOld, "rem")

	// Simulate an interleaved SaveTranslateConfigKeepKey after rekey:
	// user saves translate metadata (without changing API key) and must not
	// revert the newly rekeyed ciphertext or leave any old key_id remaining.
	vBoth, _ := newVault(newKey, oldKey)
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sum, err := rekeyStore(ctx, st, vBoth, log, nil)
	if err != nil {
		t.Fatalf("rekeyStore: %v", err)
	}
	if sum.Failed != 0 || sum.Remaining != 0 {
		t.Fatalf("want failed=0 remaining=0, got %+v", sum)
	}
	prev, err := st.TranslateConfigOf(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTranslateConfigKeepKey(ctx, &store.TranslateConfig{
		UserID: uid, Enabled: false, Mode: "polish", TargetLang: "en",
		BaseURL: prev.BaseURL, Model: "m2",
	}, prev.HasSaved, prev.BaseURL, len(prev.Ciphertext) > 0); err != nil {
		t.Fatalf("SaveTranslateConfigKeepKey: %v", err)
	}
	tc, err := st.TranslateConfigOf(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if !vBoth.IsCurrent(tc.KeyID) {
		t.Fatalf("SaveTranslateConfigKeepKey reverted key_id to %q", tc.KeyID)
	}
	vNewOnly, _ := newVault(newKey, nil)
	gotKey, err := vNewOnly.Open(vault.Sealed{Ciphertext: tc.Ciphertext, WrappedKey: tc.WrappedKey, KeyID: tc.KeyID},
		(store.SealedSecret{Table: store.SealedKindTranslate, ID: uid, OwnerID: uid}).AAD())
	if err != nil || string(gotKey) != "sk-translate-secret-rem-999" {
		t.Fatalf("new-only open after SaveTranslateConfigKeepKey failed: %q %v", gotKey, err)
	}

	// Now seed a row under an unknown key so runRekey finishes with remaining > 0
	// and exits non-zero.
	unknownKey := mustDecodeKey(t, randomMasterKey(t))
	vUnknown, _ := vault.New(unknownKey)
	seedAllSecretTypes(t, st, vUnknown, "stuck")
	_ = st.Close()

	t.Setenv("CORRAL_DATA_DIR", dataDir)
	t.Setenv("CORRAL_MASTER_KEY", newB64)
	t.Setenv("CORRAL_MASTER_KEY_FILE", "")
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS", oldB64)
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS_FILE", "")
	var outBuf bytes.Buffer
	if err := runRekey(ctx, &outBuf, log); err == nil {
		t.Fatalf("expected runRekey to exit non-zero when secrets remain under old/unknown keys; out=%q", outBuf.String())
	}
	if !strings.Contains(outBuf.String(), "remaining=4") {
		t.Fatalf("expected remaining=4 in output, got %q", outBuf.String())
	}

	// Identical current and previous master keys must be rejected by runRekey.
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS", newB64)
	outBuf.Reset()
	if err := runRekey(ctx, &outBuf, log); err == nil {
		t.Fatal("expected runRekey to reject identical current and previous master key")
	}
}
