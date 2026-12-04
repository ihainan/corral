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
