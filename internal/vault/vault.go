// Package vault encrypts stored SSH secrets with envelope encryption.
//
// Each secret gets its own random data key (AES-256-GCM). The data key is wrapped
// with the deployment's master key, and the key id is stored next to it so the
// master key can be rotated later. The associated data binds a ciphertext to the
// row it belongs to, so copying an encrypted blob onto another user's row fails
// to decrypt instead of silently working.
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
)

// ErrDecrypt is returned when a sealed secret cannot be decrypted with any
// master key known to the vault (unknown key id, wrong master key, corrupted
// ciphertext, or mismatched associated data).
var ErrDecrypt = errors.New("vault: cannot decrypt secret")

type keyEntry struct {
	id  string
	key []byte
}

type Vault struct {
	keys    map[string][]byte
	order   []keyEntry // current first, then older keys in supplied order
	current string
}

// Sealed is what gets persisted for one secret.
type Sealed struct {
	Ciphertext []byte
	WrappedKey []byte
	KeyID      string
}

func New(master []byte, older ...[]byte) (*Vault, error) {
	if len(master) != 32 {
		return nil, errors.New("vault: master key must be 32 bytes")
	}
	v := &Vault{keys: map[string][]byte{}}
	add := func(k []byte) error {
		if len(k) != 32 {
			return errors.New("vault: master key must be 32 bytes")
		}
		cp := make([]byte, 32)
		copy(cp, k)
		id := keyID(cp)
		if _, exists := v.keys[id]; !exists {
			v.keys[id] = cp
			v.order = append(v.order, keyEntry{id: id, key: cp})
		}
		return nil
	}
	if err := add(master); err != nil {
		return nil, err
	}
	v.current = v.order[0].id
	for _, k := range older {
		if len(k) == 0 {
			continue
		}
		if len(k) != 32 {
			return nil, errors.New("vault: master key must be 32 bytes")
		}
		if subtle.ConstantTimeCompare(master, k) == 1 {
			return nil, errors.New("vault: previous master key must differ from current master key")
		}
		if err := add(k); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// CurrentKeyID returns the identifier of the active master key used by Seal.
func (v *Vault) CurrentKeyID() string { return v.current }

// IsCurrent reports whether keyID matches the active master key.
func (v *Vault) IsCurrent(keyID string) bool { return keyID != "" && keyID == v.current }

func keyID(k []byte) string {
	sum := sha256.Sum256(append([]byte("corral-master-key-id:"), k...))
	return hex.EncodeToString(sum[:6])
}

func (v *Vault) Seal(plaintext, aad []byte) (Sealed, error) {
	dek := make([]byte, 32)
	defer clear(dek)
	if _, err := rand.Read(dek); err != nil {
		return Sealed{}, err
	}
	ct, err := gcmSeal(dek, plaintext, aad)
	if err != nil {
		return Sealed{}, err
	}
	wrapped, err := gcmSeal(v.keys[v.current], dek, []byte("dek:"+v.current))
	if err != nil {
		return Sealed{}, err
	}
	return Sealed{Ciphertext: ct, WrappedKey: wrapped, KeyID: v.current}, nil
}

func (v *Vault) Open(s Sealed, aad []byte) ([]byte, error) {
	// Try matching key(s) with current key prioritized first, then older keys.
	// If KeyID does not match any entry, also fall back to trying current then
	// older keys in case a caller rotated keys without an exact id match.
	unwrapAAD := []byte("dek:" + s.KeyID)
	var dek []byte
	var err error
	for _, e := range v.order {
		if e.id != s.KeyID {
			continue
		}
		dek, err = gcmOpen(e.key, s.WrappedKey, unwrapAAD)
		if err == nil {
			break
		}
	}
	if dek == nil {
		for _, e := range v.order {
			if e.id == s.KeyID {
				continue
			}
			if d, uerr := gcmOpen(e.key, s.WrappedKey, unwrapAAD); uerr == nil {
				dek = d
				break
			}
		}
	}
	if dek == nil {
		if _, ok := v.keys[s.KeyID]; !ok {
			return nil, fmt.Errorf("%w: unknown master key %s", ErrDecrypt, s.KeyID)
		}
		return nil, fmt.Errorf("%w: cannot unwrap data key", ErrDecrypt)
	}
	defer clear(dek)
	pt, err := gcmOpen(dek, s.Ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("%w: payload mismatch", ErrDecrypt)
	}
	return pt, nil
}

// CanOpen reports whether s can be decrypted under aad without returning
// plaintext to the caller.
func (v *Vault) CanOpen(s Sealed, aad []byte) bool {
	pt, err := v.Open(s, aad)
	if err != nil {
		return false
	}
	clear(pt)
	return true
}

// Rewrap decrypts s under aad and re-seals it under the current master key
// with a fresh data encryption key. Plaintext is cleared before returning.
func (v *Vault) Rewrap(s Sealed, aad []byte) (Sealed, error) {
	pt, err := v.Open(s, aad)
	if err != nil {
		return Sealed{}, err
	}
	defer clear(pt)
	return v.Seal(pt, aad)
}

func gcmSeal(key, plaintext, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, plaintext, aad), nil
}

func gcmOpen(key, sealed, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(sealed) < g.NonceSize() {
		return nil, errors.New("short ciphertext")
	}
	return g.Open(nil, sealed[:g.NonceSize()], sealed[g.NonceSize():], aad)
}
