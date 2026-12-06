package store

import (
	"context"
	"fmt"
	"strconv"
)

// SealedSecretKind names which database table holds a vault-sealed blob.
const (
	SealedKindCredential       = "credential"
	SealedKindTOTP             = "totp"
	SealedKindTranslate        = "translate"
	SealedKindSpeech           = "speech"
	SealedKindWebhook          = "webhook"
	SealedKindPushSubscription = "push_subscription"
	SealedKindSystemSecret     = "system_secret"
)

// SealedSecret is a single vault-encrypted row across all tables that store
// secrets sealed by internal/vault. Used for startup health checks and
// master key rotation (`corral rekey`). Never contains plaintext.
type SealedSecret struct {
	Table      string // SealedKindCredential, SealedKindTOTP, SealedKindTranslate, or SealedKindSystemSecret
	ID         int64  // credential.id or user.id (0 for system_secret)
	Name       string // secret name for SealedKindSystemSecret
	OwnerID    int64  // owning user id (equals ID for totp and translate; 0 for system_secret)
	Kind       string // credential.kind ("password" / "private_key"), or table name
	Ciphertext []byte
	WrappedKey []byte
	KeyID      string
}

// AAD returns the associated data binding this row's ciphertext to its table
// and owning row. Must stay identical to internal/web and internal/auth.
func (s SealedSecret) AAD() []byte {
	switch s.Table {
	case SealedKindCredential:
		return []byte("corral-credential:" + strconv.FormatInt(s.OwnerID, 10) + ":" + strconv.FormatInt(s.ID, 10))
	case SealedKindTOTP:
		return []byte("totp:" + strconv.FormatInt(s.ID, 10))
	case SealedKindTranslate:
		return []byte("translate:" + strconv.FormatInt(s.ID, 10))
	case SealedKindSpeech:
		return []byte("speech:" + strconv.FormatInt(s.ID, 10))
	case SealedKindWebhook:
		return []byte("webhook:" + strconv.FormatInt(s.ID, 10))
	case SealedKindPushSubscription:
		return []byte("push-sub:" + strconv.FormatInt(s.OwnerID, 10) + ":" + s.Name)
	case SealedKindSystemSecret:
		return []byte("system-secret:" + s.Name)
	default:
		return nil
	}
}

// ListAllSealedSecrets returns every vault-sealed row across credentials,
// users (TOTP secrets), and user_translate_config (translation API keys),
// ordered deterministically by table and row id.
func (s *Store) ListAllSealedSecrets(ctx context.Context) ([]SealedSecret, error) {
	var out []SealedSecret

	// 1. Host SSH credentials (passwords and private keys).
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, owner_id, kind, ciphertext, wrapped_key, key_id
		 FROM credentials
		 ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list credentials: %w", err)
	}
	for rows.Next() {
		var sec SealedSecret
		sec.Table = SealedKindCredential
		if err := rows.Scan(&sec.ID, &sec.OwnerID, &sec.Kind, &sec.Ciphertext, &sec.WrappedKey, &sec.KeyID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan credential: %w", err)
		}
		out = append(out, sec)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// 2. User two-step authenticator (TOTP) secrets.
	rows, err = s.db.QueryContext(ctx,
		`SELECT id, totp_ciphertext, totp_wrapped_key, totp_key_id
		 FROM users
		 WHERE totp_ciphertext IS NOT NULL
		 ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list totp secrets: %w", err)
	}
	for rows.Next() {
		var sec SealedSecret
		sec.Table = SealedKindTOTP
		sec.Kind = SealedKindTOTP
		if err := rows.Scan(&sec.ID, &sec.Ciphertext, &sec.WrappedKey, &sec.KeyID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan totp secret: %w", err)
		}
		sec.OwnerID = sec.ID
		out = append(out, sec)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// 3. User thinking-translation API keys.
	rows, err = s.db.QueryContext(ctx,
		`SELECT user_id, ciphertext, wrapped_key, key_id
		 FROM user_translate_config
		 WHERE ciphertext IS NOT NULL AND length(ciphertext) > 0
		 ORDER BY user_id`)
	if err != nil {
		return nil, fmt.Errorf("list translate secrets: %w", err)
	}
	for rows.Next() {
		var sec SealedSecret
		sec.Table = SealedKindTranslate
		sec.Kind = SealedKindTranslate
		if err := rows.Scan(&sec.ID, &sec.Ciphertext, &sec.WrappedKey, &sec.KeyID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan translate secret: %w", err)
		}
		sec.OwnerID = sec.ID
		out = append(out, sec)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// 4. User speech-to-text personal API keys.
	rows, err = s.db.QueryContext(ctx,
		`SELECT user_id, ciphertext, wrapped_key, key_id
		 FROM user_speech_config
		 WHERE ciphertext IS NOT NULL AND length(ciphertext) > 0
		 ORDER BY user_id`)
	if err != nil {
		return nil, fmt.Errorf("list speech secrets: %w", err)
	}
	for rows.Next() {
		var sec SealedSecret
		sec.Table = SealedKindSpeech
		sec.Kind = SealedKindSpeech
		if err := rows.Scan(&sec.ID, &sec.Ciphertext, &sec.WrappedKey, &sec.KeyID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan speech secret: %w", err)
		}
		sec.OwnerID = sec.ID
		out = append(out, sec)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// 5. User notification webhook credentials.
	rows, err = s.db.QueryContext(ctx,
		`SELECT user_id, ciphertext, wrapped_key, key_id
		 FROM user_webhook_config
		 WHERE ciphertext IS NOT NULL AND length(ciphertext) > 0
		 ORDER BY user_id`)
	if err != nil {
		return nil, fmt.Errorf("list webhook secrets: %w", err)
	}
	for rows.Next() {
		var sec SealedSecret
		sec.Table = SealedKindWebhook
		sec.Kind = SealedKindWebhook
		if err := rows.Scan(&sec.ID, &sec.Ciphertext, &sec.WrappedKey, &sec.KeyID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan webhook secret: %w", err)
		}
		sec.OwnerID = sec.ID
		out = append(out, sec)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// 6. Browser push subscription keys (p256dh, auth).
	rows, err = s.db.QueryContext(ctx,
		`SELECT id, user_id, endpoint, keys_ciphertext, keys_wrapped_key, keys_key_id
		 FROM push_subscriptions
		 WHERE keys_ciphertext IS NOT NULL AND length(keys_ciphertext) > 0
		 ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list push subscription secrets: %w", err)
	}
	for rows.Next() {
		var sec SealedSecret
		sec.Table = SealedKindPushSubscription
		sec.Kind = SealedKindPushSubscription
		if err := rows.Scan(&sec.ID, &sec.OwnerID, &sec.Name, &sec.Ciphertext, &sec.WrappedKey, &sec.KeyID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan push subscription secret: %w", err)
		}
		out = append(out, sec)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// 7. Organization-level system secrets (e.g. auxiliary model / speech API keys, VAPID private key).
	rows, err = s.db.QueryContext(ctx,
		`SELECT name, ciphertext, wrapped_key, key_id
		 FROM system_secrets
		 WHERE ciphertext IS NOT NULL AND length(ciphertext) > 0
		 ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list system secrets: %w", err)
	}
	for rows.Next() {
		var sec SealedSecret
		sec.Table = SealedKindSystemSecret
		sec.Kind = SealedKindSystemSecret
		if err := rows.Scan(&sec.Name, &sec.Ciphertext, &sec.WrappedKey, &sec.KeyID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan system secret: %w", err)
		}
		out = append(out, sec)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	return out, nil
}

// ReplaceSealedSecret atomically replaces one vault-sealed row inside its own
// transaction, guarded by the previous ciphertext/wrapped_key/key_id so a
// concurrent user edit is never overwritten and a mid-run failure never leaves
// partial data behind. Returns (true, nil) if the row was updated, or
// (false, nil) if the row changed or was deleted concurrently.
func (s *Store) ReplaceSealedSecret(ctx context.Context, old SealedSecret, newCT, newWK []byte, newKeyID string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	now := s.unix()
	var n int64
	switch old.Table {
	case SealedKindCredential:
		res, err := tx.ExecContext(ctx,
			`UPDATE credentials
			 SET ciphertext = ?, wrapped_key = ?, key_id = ?, updated_at = ?
			 WHERE id = ? AND owner_id = ? AND ciphertext = ? AND wrapped_key = ? AND key_id = ?`,
			newCT, newWK, newKeyID, now,
			old.ID, old.OwnerID, old.Ciphertext, old.WrappedKey, old.KeyID)
		if err != nil {
			return false, err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return false, err
		}
	case SealedKindTOTP:
		res, err := tx.ExecContext(ctx,
			`UPDATE users
			 SET totp_ciphertext = ?, totp_wrapped_key = ?, totp_key_id = ?
			 WHERE id = ? AND totp_ciphertext = ? AND totp_wrapped_key = ? AND totp_key_id = ?`,
			newCT, newWK, newKeyID,
			old.ID, old.Ciphertext, old.WrappedKey, old.KeyID)
		if err != nil {
			return false, err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return false, err
		}
	case SealedKindTranslate:
		res, err := tx.ExecContext(ctx,
			`UPDATE user_translate_config
			 SET ciphertext = ?, wrapped_key = ?, key_id = ?, updated_at = ?
			 WHERE user_id = ? AND ciphertext = ? AND wrapped_key = ? AND key_id = ?`,
			newCT, newWK, newKeyID, now,
			old.ID, old.Ciphertext, old.WrappedKey, old.KeyID)
		if err != nil {
			return false, err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return false, err
		}
	case SealedKindSpeech:
		res, err := tx.ExecContext(ctx,
			`UPDATE user_speech_config
			 SET ciphertext = ?, wrapped_key = ?, key_id = ?, updated_at = ?
			 WHERE user_id = ? AND ciphertext = ? AND wrapped_key = ? AND key_id = ?`,
			newCT, newWK, newKeyID, now,
			old.ID, old.Ciphertext, old.WrappedKey, old.KeyID)
		if err != nil {
			return false, err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return false, err
		}
	case SealedKindWebhook:
		res, err := tx.ExecContext(ctx,
			`UPDATE user_webhook_config
			 SET ciphertext = ?, wrapped_key = ?, key_id = ?, updated_at = ?
			 WHERE user_id = ? AND ciphertext = ? AND wrapped_key = ? AND key_id = ?`,
			newCT, newWK, newKeyID, now,
			old.ID, old.Ciphertext, old.WrappedKey, old.KeyID)
		if err != nil {
			return false, err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return false, err
		}
	case SealedKindPushSubscription:
		res, err := tx.ExecContext(ctx,
			`UPDATE push_subscriptions
			 SET keys_ciphertext = ?, keys_wrapped_key = ?, keys_key_id = ?
			 WHERE id = ? AND user_id = ? AND keys_ciphertext = ? AND keys_wrapped_key = ? AND keys_key_id = ?`,
			newCT, newWK, newKeyID,
			old.ID, old.OwnerID, old.Ciphertext, old.WrappedKey, old.KeyID)
		if err != nil {
			return false, err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return false, err
		}
	case SealedKindSystemSecret:
		res, err := tx.ExecContext(ctx,
			`UPDATE system_secrets
			 SET ciphertext = ?, wrapped_key = ?, key_id = ?, updated_at = ?
			 WHERE name = ? AND ciphertext = ? AND wrapped_key = ? AND key_id = ?`,
			newCT, newWK, newKeyID, now,
			old.Name, old.Ciphertext, old.WrappedKey, old.KeyID)
		if err != nil {
			return false, err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return false, err
		}
	default:
		return false, fmt.Errorf("unknown sealed secret table %q", old.Table)
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}
