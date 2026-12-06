package vault

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestSealOpenAndBinding(t *testing.T) {
	v, _ := New(bytes.Repeat([]byte{1}, 32))
	s, err := v.Seal([]byte("secret"), []byte("row:1"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := v.Open(s, []byte("row:1")); err != nil || string(got) != "secret" {
		t.Fatalf("open: %q %v", got, err)
	}
	// A ciphertext copied onto another row must not decrypt.
	if _, err := v.Open(s, []byte("row:2")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("ciphertext opened under a different row binding: err=%v", err)
	}
	// A different master key cannot open it.
	other, _ := New(bytes.Repeat([]byte{2}, 32))
	if _, err := other.Open(s, []byte("row:1")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("opened with the wrong master key: err=%v", err)
	}
	// Rotation: a vault that lists the old key as previous still opens old secrets.
	rotated, _ := New(bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{1}, 32))
	if got, err := rotated.Open(s, []byte("row:1")); err != nil || string(got) != "secret" {
		t.Fatalf("rotated open: %q %v", got, err)
	}
	if rotated.IsCurrent(s.KeyID) {
		t.Fatalf("old secret should not be marked current")
	}
	if !rotated.CanOpen(s, []byte("row:1")) {
		t.Fatalf("CanOpen should be true for old key")
	}

	// Rewrap moves the secret onto the current master key so removing the old key still works.
	rewrapped, err := rotated.Rewrap(s, []byte("row:1"))
	if err != nil {
		t.Fatalf("Rewrap: %v", err)
	}
	if !rotated.IsCurrent(rewrapped.KeyID) || rewrapped.KeyID != rotated.CurrentKeyID() {
		t.Fatalf("rewrapped key id = %q, want %q", rewrapped.KeyID, rotated.CurrentKeyID())
	}
	// New-only vault opens the rewrapped secret, not the original.
	newOnly, _ := New(bytes.Repeat([]byte{2}, 32))
	if got, err := newOnly.Open(rewrapped, []byte("row:1")); err != nil || string(got) != "secret" {
		t.Fatalf("newOnly open rewrapped: %q %v", got, err)
	}
	if _, err := newOnly.Open(s, []byte("row:1")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("newOnly should reject old secret: %v", err)
	}
}

func TestOpenDoesNotLeakPlaintextOrKeysInErrors(t *testing.T) {
	mk1 := bytes.Repeat([]byte{0x41}, 32)
	mk2 := bytes.Repeat([]byte{0x42}, 32)
	v1, _ := New(mk1)
	v2, _ := New(mk2)
	secret := "super-secret-ssh-password-9999"
	s, err := v1.Seal([]byte(secret), []byte("row:1"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = v2.Open(s, []byte("row:1"))
	if !errors.Is(err, ErrDecrypt) {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), string(mk1)) || strings.Contains(err.Error(), string(mk2)) {
		t.Fatalf("error leaked secret material: %v", err)
	}
}

func TestNewRejectsIdenticalPreviousKey(t *testing.T) {
	k := bytes.Repeat([]byte{0x55}, 32)
	if _, err := New(k, append([]byte(nil), k...)); err == nil {
		t.Fatal("expected vault.New to reject identical current and previous master key")
	}
}

func TestFingerprintDomainSeparationAndRotation(t *testing.T) {
	mk1 := bytes.Repeat([]byte{0x11}, 32)
	mk2 := bytes.Repeat([]byte{0x22}, 32)
	v1, err := New(mk1)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("bark\x00https://api.day.app/my-device-secret")
	fp1 := v1.Fingerprint("webhook-endpoint", data)
	if !strings.HasPrefix(fp1, "v1:"+v1.CurrentKeyID()+":") {
		t.Fatalf("unexpected fingerprint format: %q", fp1)
	}
	if strings.Contains(fp1, "my-device-secret") {
		t.Fatalf("fingerprint leaked input: %q", fp1)
	}
	if !v1.IsCurrentFingerprint(fp1) {
		t.Fatalf("expected IsCurrentFingerprint=true for current key")
	}
	if !v1.VerifyFingerprint("webhook-endpoint", data, fp1) {
		t.Fatalf("expected VerifyFingerprint=true")
	}
	// Wrong purpose or modified data must fail.
	if v1.VerifyFingerprint("other-purpose", data, fp1) {
		t.Fatalf("expected VerifyFingerprint=false for different purpose")
	}
	if v1.VerifyFingerprint("webhook-endpoint", []byte("bark\x00https://api.day.app/other"), fp1) {
		t.Fatalf("expected VerifyFingerprint=false for different data")
	}
	// Different master key without previous key must fail.
	v2Only, err := New(mk2)
	if err != nil {
		t.Fatal(err)
	}
	if v2Only.VerifyFingerprint("webhook-endpoint", data, fp1) {
		t.Fatalf("expected VerifyFingerprint=false for unrelated master key")
	}
	// Rotated vault with previous key still verifies old fingerprint, reports !IsCurrentFingerprint,
	// and produces a new fingerprint under the active key.
	rotated, err := New(mk2, mk1)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.IsCurrentFingerprint(fp1) {
		t.Fatalf("expected IsCurrentFingerprint=false after rotation")
	}
	if !rotated.VerifyFingerprint("webhook-endpoint", data, fp1) {
		t.Fatalf("expected rotated vault to verify previous-key fingerprint")
	}
	fp2 := rotated.Fingerprint("webhook-endpoint", data)
	if fp2 == fp1 || !rotated.IsCurrentFingerprint(fp2) || !rotated.VerifyFingerprint("webhook-endpoint", data, fp2) {
		t.Fatalf("rotated fingerprint invalid: fp2=%q fp1=%q", fp2, fp1)
	}
}

func TestSignVerifyMACDomainSeparationAndRotation(t *testing.T) {
	mk1 := bytes.Repeat([]byte{0x31}, 32)
	mk2 := bytes.Repeat([]byte{0x42}, 32)
	v1, err := New(mk1)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("payload-bytes")
	tag, err := v1.SignMAC("permission-launch-token-v1", data)
	if err != nil || len(tag) != 32 {
		t.Fatalf("SignMAC = (len=%d, %v), want 32-byte tag", len(tag), err)
	}
	if !v1.VerifyMAC("permission-launch-token-v1", data, tag) {
		t.Fatal("VerifyMAC failed for valid tag")
	}
	if v1.VerifyMAC("other-purpose", data, tag) {
		t.Fatal("VerifyMAC accepted wrong purpose")
	}
	if v1.VerifyMAC("permission-launch-token-v1", []byte("tampered"), tag) {
		t.Fatal("VerifyMAC accepted tampered payload")
	}
	badTag := append([]byte(nil), tag...)
	badTag[0] ^= 0xff
	if v1.VerifyMAC("permission-launch-token-v1", data, badTag) {
		t.Fatal("VerifyMAC accepted tampered tag")
	}
	// Subkey is domain-separated from Fingerprint's purpose key.
	fp := v1.Fingerprint("permission-launch-token-v1", data)
	if strings.HasSuffix(fp, ":"+string(tag)) {
		t.Fatal("SignMAC must use a distinct derived subkey from Fingerprint")
	}
	v2Only, err := New(mk2)
	if err != nil {
		t.Fatal(err)
	}
	if v2Only.VerifyMAC("permission-launch-token-v1", data, tag) {
		t.Fatal("VerifyMAC accepted tag under unrelated master key")
	}
	rotated, err := New(mk2, mk1)
	if err != nil {
		t.Fatal(err)
	}
	if !rotated.VerifyMAC("permission-launch-token-v1", data, tag) {
		t.Fatal("rotated vault failed to verify tag signed by previous master key")
	}
}
