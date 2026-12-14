package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// App settings -----------------------------------------------------------

func (s *Store) AppSetting(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM app_settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

// SetAppSettingOnce stores a value unless one exists, and returns the stored value.
func (s *Store) SetAppSettingOnce(ctx context.Context, key, value string) (string, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO app_settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`, key, value); err != nil {
		return "", err
	}
	v, _, err := s.AppSetting(ctx, key)
	return v, err
}

// SetAppSetting stores or updates a value in app_settings.
func (s *Store) SetAppSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO app_settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value)
	return err
}

// ResetVAPIDTx atomically replaces the Web Push VAPID public key and encrypted
// private key, removes any legacy plaintext vapid_private row, and clears all
// existing push subscriptions (which were bound to the old VAPID key).
func (s *Store) ResetVAPIDTx(ctx context.Context, pub string, sec *SystemSecretRow) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO app_settings (key, value) VALUES ('vapid_public', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		pub); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM app_settings WHERE key = 'vapid_private'`); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO system_secrets (name, ciphertext, wrapped_key, key_id, hint, updated_by, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET
		     ciphertext = excluded.ciphertext,
		     wrapped_key = excluded.wrapped_key,
		     key_id = excluded.key_id,
		     hint = excluded.hint,
		     updated_by = excluded.updated_by,
		     updated_at = excluded.updated_at`,
		sec.Name, sec.Ciphertext, sec.WrappedKey, sec.KeyID, sec.Hint, sec.UpdatedBy, s.unix()); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM push_subscriptions`)
	if err != nil {
		return 0, err
	}
	deleted, _ := res.RowsAffected()
	return deleted, tx.Commit()
}

// Push subscriptions -----------------------------------------------------

type PushSubscription struct {
	ID             int64  `json:"id"`
	UserID         int64  `json:"-"`
	LoginHash      string `json:"-"` // the browser login it belongs to; deleting that login deletes it
	Version        int64  `json:"-"` // registration sequence: changes whenever the endpoint is registered again
	Endpoint       string `json:"-"`
	P256dh         string `json:"-"` // legacy plaintext column; empty once vault-sealed
	Auth           string `json:"-"` // legacy plaintext column; empty once vault-sealed
	KeysCiphertext []byte `json:"-"`
	KeysWrappedKey []byte `json:"-"`
	KeysKeyID      string `json:"-"`
	UserAgent      string `json:"user_agent"`
	CreatedAt      int64  `json:"created_at"`
	LastOKAt       int64  `json:"last_ok_at"`
}

// SavePushSubscription upserts by endpoint. An endpoint moving to another user
// or login (shared device, new sign-in) is reassigned rather than duplicated.
// The login must still exist (ErrNotFound otherwise). Beyond keep
// subscriptions per user, the least recently registered are dropped, never
// the one just registered. It returns the registration's version.
func (s *Store) SavePushSubscription(ctx context.Context, p *PushSubscription, keep int) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// A fresh version from a counter that never repeats, also after deletes.
	res, err := tx.ExecContext(ctx, `INSERT INTO push_registration_seq DEFAULT VALUES`)
	if err != nil {
		return 0, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM push_registration_seq WHERE id = ?`, seq); err != nil {
		return 0, err
	}
	p256dh, auth := p.P256dh, p.Auth
	if len(p.KeysCiphertext) > 0 {
		// Never store plaintext alongside vault-sealed keys.
		p256dh, auth = "", ""
	}
	if err := affectedOrNotFound(tx.ExecContext(ctx,
		`INSERT INTO push_subscriptions (user_id, login_hash, endpoint, p256dh, auth, keys_ciphertext, keys_wrapped_key, keys_key_id, user_agent, created_at, registered)
		 SELECT user_id, token_hash, ?, ?, ?, ?, ?, ?, ?, ?, ? FROM login_sessions WHERE token_hash = ? AND user_id = ?
		 ON CONFLICT(endpoint) DO UPDATE SET user_id = excluded.user_id, login_hash = excluded.login_hash,
		   p256dh = excluded.p256dh, auth = excluded.auth,
		   keys_ciphertext = excluded.keys_ciphertext, keys_wrapped_key = excluded.keys_wrapped_key, keys_key_id = excluded.keys_key_id,
		   user_agent = excluded.user_agent, failures = 0,
		   registered = excluded.registered`,
		p.Endpoint, p256dh, auth, p.KeysCiphertext, p.KeysWrappedKey, p.KeysKeyID, p.UserAgent, s.unix(), seq, p.LoginHash, p.UserID)); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint != ? AND id NOT IN
		   (SELECT id FROM push_subscriptions WHERE user_id = ? AND endpoint != ? ORDER BY registered DESC LIMIT ?)`,
		p.UserID, p.Endpoint, p.UserID, p.Endpoint, max(keep-1, 0)); err != nil {
		return 0, err
	}
	return seq, tx.Commit()
}

func (s *Store) PushSubscriptions(ctx context.Context, userID int64) ([]*PushSubscription, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, COALESCE(login_hash, ''), registered, endpoint, p256dh, auth, keys_ciphertext, keys_wrapped_key, keys_key_id, user_agent, created_at, last_ok_at
		 FROM push_subscriptions WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*PushSubscription{}
	for rows.Next() {
		p := &PushSubscription{}
		if err := rows.Scan(&p.ID, &p.UserID, &p.LoginHash, &p.Version, &p.Endpoint, &p.P256dh, &p.Auth, &p.KeysCiphertext, &p.KeysWrappedKey, &p.KeysKeyID, &p.UserAgent, &p.CreatedAt, &p.LastOKAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListPlaintextPushSubscriptions returns all push_subscriptions rows whose
// p256dh/auth keys are still stored in plaintext (for startup encryption migration).
func (s *Store) ListPlaintextPushSubscriptions(ctx context.Context) ([]*PushSubscription, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, COALESCE(login_hash, ''), registered, endpoint, p256dh, auth, user_agent, created_at, last_ok_at
		 FROM push_subscriptions
		 WHERE (keys_ciphertext IS NULL OR length(keys_ciphertext) = 0)
		   AND (p256dh != '' OR auth != '')
		 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*PushSubscription{}
	for rows.Next() {
		p := &PushSubscription{}
		if err := rows.Scan(&p.ID, &p.UserID, &p.LoginHash, &p.Version, &p.Endpoint, &p.P256dh, &p.Auth, &p.UserAgent, &p.CreatedAt, &p.LastOKAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SealPushSubscriptionKeys replaces a legacy plaintext push subscription's
// p256dh/auth columns with vault-sealed blobs, guarded by registration version.
func (s *Store) SealPushSubscriptionKeys(ctx context.Context, id, version int64, ct, wk []byte, keyID string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE push_subscriptions
		 SET p256dh = '', auth = '', keys_ciphertext = ?, keys_wrapped_key = ?, keys_key_id = ?
		 WHERE id = ? AND registered = ? AND (keys_ciphertext IS NULL OR length(keys_ciphertext) = 0)`,
		ct, wk, keyID, id, version)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *Store) DeletePushSubscription(ctx context.Context, userID int64, endpoint string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint = ?`, userID, endpoint)
	return err
}

func (s *Store) DeletePushSubscriptionByID(ctx context.Context, userID, id int64) error {
	return affectedOrNotFound(s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE user_id = ? AND id = ?`, userID, id))
}

// PushSubscriptionCurrent reports whether a subscription still has the
// registration version a delivery read (it was not registered again since,
// possibly by someone else).
func (s *Store) PushSubscriptionCurrent(ctx context.Context, id, version int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_subscriptions WHERE id = ? AND registered = ?`, id, version).Scan(&n)
	return n > 0, err
}

// MarkPushResult records a delivery outcome, for that registration version only.
func (s *Store) MarkPushResult(ctx context.Context, id, version int64, ok bool) error {
	if ok {
		_, err := s.db.ExecContext(ctx, `UPDATE push_subscriptions SET last_ok_at = ?, failures = 0 WHERE id = ? AND registered = ?`,
			s.unix(), id, version)
		return err
	}
	// Endpoints that keep failing are dropped; the browser re-subscribes on next visit.
	if _, err := s.db.ExecContext(ctx, `UPDATE push_subscriptions SET failures = failures + 1 WHERE id = ? AND registered = ?`, id, version); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE id = ? AND registered = ? AND failures >= 5`, id, version)
	return err
}

// DeletePushSubscriptionHard removes a subscription the sender found dead,
// unless it was registered again meanwhile.
func (s *Store) DeletePushSubscriptionHard(ctx context.Context, id, version int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE id = ? AND registered = ?`, id, version)
	return err
}

// Webhook channel config -------------------------------------------------

// WebhookConfig holds a user's notification webhook channel configuration.
// All sensitive material (raw webhook URL including path/query credentials,
// signing secret, Telegram bot token, ntfy topic, ntfy access token) is
// vault-sealed in Ciphertext/WrappedKey/KeyID. Plaintext columns carry only
// non-secret display or routing metadata, presence flags, a keyed HMAC
// fingerprint for change detection, and a monotonic concurrency version.
type WebhookConfig struct {
	UserID              int64
	HasSaved            bool
	Channel             string // "generic", "bark", "dingtalk", "wecom", "feishu", "telegram", "ntfy", "slack", "discord"
	DisplayURL          string // origin-only masked URL ("scheme://host/••••")
	EndpointFingerprint string // keyed HMAC-SHA256 fingerprint for URL/endpoint change detection
	ChatID              string // Telegram chat_id
	HasTopic            bool   // whether ntfy topic is stored in ciphertext
	HasSecret           bool   // whether optional/required secret (sign_secret / bot_token / access_token) is stored
	Ciphertext          []byte
	WrappedKey          []byte
	KeyID               string
	Version             int64 // globally monotonic optimistic-concurrency version (never reused after delete)
	UpdatedAt           int64
}

// WebhookTxAction describes an atomic webhook change executed inside the same
// SQLite transaction as a user_settings merge.
type WebhookTxAction struct {
	Delete bool
	Save   *WebhookConfig
}

func clearLegacyWebhookTx(ctx context.Context, tx *sql.Tx, userID int64) error {
	var old string
	err := tx.QueryRowContext(ctx, `SELECT data FROM user_settings WHERE user_id = ?`, userID).Scan(&old)
	if errors.Is(err, sql.ErrNoRows) || strings.TrimSpace(old) == "" {
		return nil
	}
	if err != nil {
		return err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(old), &obj); err != nil {
		return err
	}
	if obj == nil {
		return nil
	}
	if _, exists := obj["webhook"]; !exists {
		return nil
	}
	delete(obj, "webhook")
	out, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO user_settings (user_id, data) VALUES (?, ?) ON CONFLICT(user_id) DO UPDATE SET data = excluded.data`,
		userID, string(out))
	return err
}

func nextWebhookVersionTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO webhook_config_version_seq DEFAULT VALUES`)
	if err != nil {
		return 0, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM webhook_config_version_seq WHERE id = ?`, seq); err != nil {
		return 0, err
	}
	return seq, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func upsertWebhookConfigTx(ctx context.Context, tx *sql.Tx, c *WebhookConfig, now int64) error {
	ch := strings.TrimSpace(c.Channel)
	if ch == "" {
		ch = "generic"
	}
	ver, err := nextWebhookVersionTx(ctx, tx)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO user_webhook_config (user_id, channel, display_url, endpoint_fingerprint, chat_id, has_topic, has_secret, ciphertext, wrapped_key, key_id, version, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
		   channel = excluded.channel,
		   display_url = excluded.display_url,
		   endpoint_fingerprint = excluded.endpoint_fingerprint,
		   chat_id = excluded.chat_id,
		   has_topic = excluded.has_topic,
		   has_secret = excluded.has_secret,
		   ciphertext = excluded.ciphertext,
		   wrapped_key = excluded.wrapped_key,
		   key_id = excluded.key_id,
		   version = excluded.version,
		   updated_at = excluded.updated_at`,
		c.UserID, ch, c.DisplayURL, c.EndpointFingerprint, c.ChatID, boolToInt(c.HasTopic), boolToInt(c.HasSecret), c.Ciphertext, c.WrappedKey, c.KeyID, ver, now)
	if err == nil {
		c.Version = ver
	}
	return err
}

// WebhookConfigOf returns the user's saved webhook config (HasSaved == false if none).
func (s *Store) WebhookConfigOf(ctx context.Context, userID int64) (*WebhookConfig, error) {
	c := &WebhookConfig{
		UserID:  userID,
		Channel: "generic",
	}
	var hasTopic, hasSec int
	err := s.db.QueryRowContext(ctx,
		`SELECT channel, display_url, endpoint_fingerprint, chat_id, has_topic, has_secret, ciphertext, wrapped_key, key_id, version, updated_at
		 FROM user_webhook_config WHERE user_id = ?`, userID).
		Scan(&c.Channel, &c.DisplayURL, &c.EndpointFingerprint, &c.ChatID, &hasTopic, &hasSec, &c.Ciphertext, &c.WrappedKey, &c.KeyID, &c.Version, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	c.HasSaved = true
	c.HasTopic = hasTopic != 0
	c.HasSecret = hasSec != 0
	if c.Channel == "" {
		c.Channel = "generic"
	}
	return c, nil
}

// SaveWebhookConfig upserts the user's webhook configuration including its
// vault-sealed secret blob and clears any legacy plaintext webhook in
// user_settings within the same transaction.
func (s *Store) SaveWebhookConfig(ctx context.Context, c *WebhookConfig) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := upsertWebhookConfigTx(ctx, tx, c, s.unix()); err != nil {
		return err
	}
	if err := clearLegacyWebhookTx(ctx, tx, c.UserID); err != nil {
		return err
	}
	return tx.Commit()
}

// SaveWebhookConfigVersioned writes a user's webhook configuration with
// optimistic concurrency control against expectedVersion (0 requires no
// existing row; >0 requires the row to currently have version == expectedVersion)
// and clears any legacy plaintext user_settings.data.webhook in the same
// transaction. Version numbers come from webhook_config_version_seq so they are
// never reused after deletes. Returns ErrConflict if modified concurrently.
func (s *Store) SaveWebhookConfigVersioned(ctx context.Context, c *WebhookConfig, expectedVersion int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.unix()
	ch := strings.TrimSpace(c.Channel)
	if ch == "" {
		ch = "generic"
	}
	ver, err := nextWebhookVersionTx(ctx, tx)
	if err != nil {
		return err
	}
	var res sql.Result
	if expectedVersion <= 0 {
		res, err = tx.ExecContext(ctx,
			`INSERT INTO user_webhook_config (user_id, channel, display_url, endpoint_fingerprint, chat_id, has_topic, has_secret, ciphertext, wrapped_key, key_id, version, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(user_id) DO NOTHING`,
			c.UserID, ch, c.DisplayURL, c.EndpointFingerprint, c.ChatID, boolToInt(c.HasTopic), boolToInt(c.HasSecret), c.Ciphertext, c.WrappedKey, c.KeyID, ver, now)
	} else {
		res, err = tx.ExecContext(ctx,
			`UPDATE user_webhook_config
			 SET channel = ?, display_url = ?, endpoint_fingerprint = ?, chat_id = ?, has_topic = ?, has_secret = ?,
			     ciphertext = ?, wrapped_key = ?, key_id = ?, version = ?, updated_at = ?
			 WHERE user_id = ? AND version = ?`,
			ch, c.DisplayURL, c.EndpointFingerprint, c.ChatID, boolToInt(c.HasTopic), boolToInt(c.HasSecret),
			c.Ciphertext, c.WrappedKey, c.KeyID, ver, now, c.UserID, expectedVersion)
	}
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrConflict
	}
	if err := clearLegacyWebhookTx(ctx, tx, c.UserID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	c.Version = ver
	return nil
}

// SaveWebhookConfigKeepSecret updates only non-secret webhook columns without
// touching ciphertext/wrapped_key/key_id so concurrent `corral rekey` writes
// are never reverted, and clears any legacy user_settings.data.webhook in the
// same transaction. Returns ErrConflict if the row's channel,
// endpoint_fingerprint, topic/secret presence, or version changed concurrently.
func (s *Store) SaveWebhookConfigKeepSecret(ctx context.Context, c *WebhookConfig, expectChannel, expectFingerprint string, expectHasTopic, expectHasSecret bool, expectedVersion int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.unix()
	ver, err := nextWebhookVersionTx(ctx, tx)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE user_webhook_config
		 SET display_url = ?, chat_id = ?, version = ?, updated_at = ?
		 WHERE user_id = ?
		   AND channel = ?
		   AND endpoint_fingerprint = ?
		   AND has_topic = ?
		   AND has_secret = ?
		   AND version = ?
		   AND ciphertext IS NOT NULL AND length(ciphertext) > 0`,
		c.DisplayURL, c.ChatID, ver, now, c.UserID, expectChannel, expectFingerprint, boolToInt(expectHasTopic), boolToInt(expectHasSecret), expectedVersion)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrConflict
	}
	if err := clearLegacyWebhookTx(ctx, tx, c.UserID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	c.Version = ver
	return nil
}

// DeleteWebhookConfig removes a user's stored webhook configuration and clears
// any legacy plaintext webhook in user_settings within the same transaction.
func (s *Store) DeleteWebhookConfig(ctx context.Context, userID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_webhook_config WHERE user_id = ?`, userID); err != nil {
		return err
	}
	if err := clearLegacyWebhookTx(ctx, tx, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteWebhookConfigVersioned removes a user's stored webhook configuration
// guarded by expectedVersion (0 requires no row in user_webhook_config, e.g.
// clearing a legacy user_settings webhook; >0 requires the row to currently
// have version == expectedVersion) and clears any legacy plaintext webhook in
// user_settings within the same transaction. Returns ErrConflict on mismatch.
func (s *Store) DeleteWebhookConfigVersioned(ctx context.Context, userID, expectedVersion int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if expectedVersion <= 0 {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_webhook_config WHERE user_id = ?`, userID).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			return ErrConflict
		}
	} else {
		res, err := tx.ExecContext(ctx, `DELETE FROM user_webhook_config WHERE user_id = ? AND version = ?`, userID, expectedVersion)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrConflict
		}
	}
	if err := clearLegacyWebhookTx(ctx, tx, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// MergeUserSettingsWithHintMaxAndWebhook executes a user_settings merge
// (including corrald_host_hints max timestamp) and an optional webhook
// save/delete atomically in a single SQLite transaction.
func (s *Store) MergeUserSettingsWithHintMaxAndWebhook(
	ctx context.Context,
	userID int64,
	merge func(old string, maxHintTS int64) (string, *WebhookTxAction, error),
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	old := "{}"
	err = tx.QueryRowContext(ctx, `SELECT data FROM user_settings WHERE user_id = ?`, userID).Scan(&old)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var rawMaxShown, rawMaxDismissed int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(shown_at), 0), COALESCE(MAX(dismissed_at), 0) FROM corrald_host_hints WHERE user_id = ?`,
		userID,
	).Scan(&rawMaxShown, &rawMaxDismissed); err != nil {
		return err
	}
	maxHintTS := max(HintTimestampMillis(rawMaxShown), HintTimestampMillis(rawMaxDismissed))

	data, action, err := merge(old, maxHintTS)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO user_settings (user_id, data) VALUES (?, ?) ON CONFLICT(user_id) DO UPDATE SET data = excluded.data`, userID, data); err != nil {
		return err
	}
	if action != nil {
		if action.Delete {
			if _, err := tx.ExecContext(ctx, `DELETE FROM user_webhook_config WHERE user_id = ?`, userID); err != nil {
				return err
			}
		} else if action.Save != nil {
			if err := upsertWebhookConfigTx(ctx, tx, action.Save, s.unix()); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// ListUserIDsWithLegacyWebhook returns user IDs whose user_settings.data
// potentially contains a legacy "webhook" JSON property.
func (s *Store) ListUserIDsWithLegacyWebhook(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id FROM user_settings WHERE data LIKE '%"webhook"%' ORDER BY user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// MigrateLegacyWebhookForUser atomically migrates a single user's legacy
// plaintext user_settings.data.webhook into an encrypted user_webhook_config
// row (if none exists yet and the legacy URL is non-empty) and removes the
// legacy field from user_settings.data in the same transaction. Idempotent.
// Returns (migrated, cleaned, err): migrated is true when an encrypted config
// was created; cleaned is true whenever a legacy "webhook" key was removed from
// user_settings.data.
func (s *Store) MigrateLegacyWebhookForUser(ctx context.Context, userID int64, buildCfg func(rawURL string) (*WebhookConfig, error)) (bool, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback()

	var old string
	err = tx.QueryRowContext(ctx, `SELECT data FROM user_settings WHERE user_id = ?`, userID).Scan(&old)
	if errors.Is(err, sql.ErrNoRows) || strings.TrimSpace(old) == "" {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(old), &obj); err != nil || obj == nil {
		return false, false, nil
	}
	rawField, exists := obj["webhook"]
	if !exists {
		return false, false, nil
	}
	var rawURL string
	_ = json.Unmarshal(rawField, &rawURL)
	rawURL = strings.TrimSpace(rawURL)

	migrated := false
	if rawURL != "" {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_webhook_config WHERE user_id = ?`, userID).Scan(&count); err != nil {
			return false, false, err
		}
		if count == 0 {
			cfg, err := buildCfg(rawURL)
			if err != nil {
				return false, false, err
			}
			if cfg != nil {
				if err := upsertWebhookConfigTx(ctx, tx, cfg, s.unix()); err != nil {
					return false, false, err
				}
				migrated = true
			}
		}
	}

	delete(obj, "webhook")
	out, err := json.Marshal(obj)
	if err != nil {
		return false, false, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO user_settings (user_id, data) VALUES (?, ?) ON CONFLICT(user_id) DO UPDATE SET data = excluded.data`,
		userID, string(out)); err != nil {
		return false, false, err
	}
	if err := tx.Commit(); err != nil {
		return false, false, err
	}
	return migrated, true, nil
}

// Vacuum rebuilds the SQLite database file into fresh pages and checkpoints/truncates
// the WAL so previously deleted or overwritten plaintext values (such as migrated
// legacy webhooks) are purged from on-disk bytes.
func (s *Store) Vacuum(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `VACUUM`); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}

// ListAllWebhookConfigs returns every row in user_webhook_config for startup
// migration and metadata backfill.
func (s *Store) ListAllWebhookConfigs(ctx context.Context) ([]*WebhookConfig, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT user_id, channel, display_url, endpoint_fingerprint, chat_id, has_topic, has_secret, ciphertext, wrapped_key, key_id, version, updated_at
		 FROM user_webhook_config ORDER BY user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*WebhookConfig
	for rows.Next() {
		c := &WebhookConfig{HasSaved: true}
		var hasTopic, hasSec int
		if err := rows.Scan(&c.UserID, &c.Channel, &c.DisplayURL, &c.EndpointFingerprint, &c.ChatID, &hasTopic, &hasSec, &c.Ciphertext, &c.WrappedKey, &c.KeyID, &c.Version, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.HasTopic = hasTopic != 0
		c.HasSecret = hasSec != 0
		if c.Channel == "" {
			c.Channel = "generic"
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateWebhookMetadata updates display_url and endpoint_fingerprint for an
// existing row guarded by expectedVersion (used by startup backfill/re-MAC
// without bumping version or overwriting concurrent user edits).
func (s *Store) UpdateWebhookMetadata(ctx context.Context, userID int64, displayURL, fingerprint string, expectedVersion int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE user_webhook_config SET display_url = ?, endpoint_fingerprint = ? WHERE user_id = ? AND version = ?`,
		displayURL, fingerprint, userID, expectedVersion)
	return err
}

// Push delivery log ------------------------------------------------------

// MaxPushDeliveriesPerUser is the maximum number of recent delivery records
// retained per user in push_deliveries.
const MaxPushDeliveriesPerUser = 50

const (
	DeliverySent       = "sent"
	DeliverySuppressed = "suppressed"
	DeliveryFailed     = "failed"
)

// PushDelivery records a single notification delivery attempt (sent,
// suppressed, or failed) without storing credentials or URL query strings.
type PushDelivery struct {
	ID        int64  `json:"id"`
	UserID    int64  `json:"-"`
	CreatedAt int64  `json:"created_at"` // Unix milliseconds
	Channel   string `json:"channel"`
	Target    string `json:"target"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`
}

// RecordPushDelivery inserts one delivery attempt for d.UserID and prunes
// older rows so at most keep (default MaxPushDeliveriesPerUser) rows remain
// for that user.
func (s *Store) RecordPushDelivery(ctx context.Context, d *PushDelivery, keep int) error {
	if d == nil || d.UserID <= 0 {
		return nil
	}
	if keep <= 0 {
		keep = MaxPushDeliveriesPerUser
	}
	createdAt := d.CreatedAt
	if createdAt <= 0 {
		createdAt = s.unixMilli()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`INSERT INTO push_deliveries (user_id, created_at, channel, target, kind, title, status, reason)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		d.UserID, createdAt, d.Channel, d.Target, d.Kind, d.Title, d.Status, d.Reason)
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil {
		d.ID = id
	}
	d.CreatedAt = createdAt

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM push_deliveries
		 WHERE user_id = ? AND id NOT IN (
		   SELECT id FROM push_deliveries WHERE user_id = ? ORDER BY id DESC LIMIT ?
		 )`,
		d.UserID, d.UserID, keep); err != nil {
		return err
	}
	return tx.Commit()
}

// ListPushDeliveries returns up to limit (capped at MaxPushDeliveriesPerUser)
// most recent delivery attempts for userID, newest first.
func (s *Store) ListPushDeliveries(ctx context.Context, userID int64, limit int) ([]*PushDelivery, error) {
	if limit <= 0 || limit > MaxPushDeliveriesPerUser {
		limit = MaxPushDeliveriesPerUser
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, created_at, channel, target, kind, title, status, reason
		 FROM push_deliveries
		 WHERE user_id = ?
		 ORDER BY id DESC
		 LIMIT ?`,
		userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*PushDelivery{}
	for rows.Next() {
		d := &PushDelivery{}
		if err := rows.Scan(&d.ID, &d.UserID, &d.CreatedAt, &d.Channel, &d.Target, &d.Kind, &d.Title, &d.Status, &d.Reason); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// PrunePushDeliveries trims push_deliveries across all users to keepPerUser
// rows each (used by periodic cleanup).
func (s *Store) PrunePushDeliveries(ctx context.Context, keepPerUser int) error {
	if keepPerUser <= 0 {
		keepPerUser = MaxPushDeliveriesPerUser
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT user_id FROM push_deliveries`)
	if err != nil {
		return err
	}
	var uids []int64
	for rows.Next() {
		var uid int64
		if err := rows.Scan(&uid); err != nil {
			rows.Close()
			return err
		}
		uids = append(uids, uid)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, uid := range uids {
		if _, err := s.db.ExecContext(ctx,
			`DELETE FROM push_deliveries
			 WHERE user_id = ? AND id NOT IN (
			   SELECT id FROM push_deliveries WHERE user_id = ? ORDER BY id DESC LIMIT ?
			 )`,
			uid, uid, keepPerUser); err != nil {
			return err
		}
	}
	return nil
}

// Forwards ---------------------------------------------------------------

const (
	SharePrivate = "private" // only the owner
	ShareUsers   = "users"   // anyone signed in to this Corral
)

// Forward kinds.
const (
	KindPort = "port" // a TCP port on the host
	KindCode = "code" // the owner's code-server on the host; Port is 0, always private
)

type Forward struct {
	ID        string `json:"id"`
	OwnerID   int64  `json:"-"`
	HostID    int64  `json:"host_id"`
	Port      int    `json:"port"`
	Kind      string `json:"kind"`
	Sharing   string `json:"sharing"`
	CreatedAt int64  `json:"created_at"`
}

const forwardAlphabet = "abcdefghijkmnpqrstuvwxyz23456789" // no look-alikes (l, o, 0, 1)

func newForwardID() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, c := range b {
		sb.WriteByte(forwardAlphabet[int(c)%len(forwardAlphabet)])
	}
	return sb.String(), nil
}

// EnsureForward returns the forward for (owner, host, port), creating it with
// a fresh random id if needed.
func (s *Store) EnsureForward(ctx context.Context, ownerID, hostID int64, port int) (*Forward, error) {
	if port < 1 {
		return nil, errors.New("invalid port")
	}
	return s.ensureForward(ctx, ownerID, hostID, port, KindPort)
}

// EnsureCodeForward returns the owner's code forward for a host (one per
// owner and host, stable while it exists), creating it if needed.
func (s *Store) EnsureCodeForward(ctx context.Context, ownerID, hostID int64) (*Forward, error) {
	return s.ensureForward(ctx, ownerID, hostID, 0, KindCode)
}

func (s *Store) ensureForward(ctx context.Context, ownerID, hostID int64, port int, kind string) (*Forward, error) {
	if f, err := s.forwardFor(ctx, ownerID, hostID, port); err == nil {
		return f, nil
	}
	for i := 0; i < 8; i++ {
		id, err := newForwardID()
		if err != nil {
			return nil, err
		}
		_, err = s.db.ExecContext(ctx,
			`INSERT INTO forwards (id, owner_id, host_id, port, kind, created_at)
			 SELECT ?, ?, id, ?, ?, ? FROM hosts WHERE owner_id = ? AND id = ?`, id, ownerID, port, kind, s.unix(), ownerID, hostID)
		if err == nil {
			return s.forwardFor(ctx, ownerID, hostID, port)
		}
		if !strings.Contains(err.Error(), "UNIQUE") {
			return nil, err
		}
		if f, err := s.forwardFor(ctx, ownerID, hostID, port); err == nil {
			return f, nil // created concurrently
		}
	}
	return nil, errors.New("could not allocate a forward id")
}

func scanForward(row interface{ Scan(...any) error }) (*Forward, error) {
	f := &Forward{}
	if err := row.Scan(&f.ID, &f.OwnerID, &f.HostID, &f.Port, &f.Kind, &f.Sharing, &f.CreatedAt); err != nil {
		return nil, notFound(err)
	}
	return f, nil
}

func (s *Store) forwardFor(ctx context.Context, ownerID, hostID int64, port int) (*Forward, error) {
	return scanForward(s.db.QueryRowContext(ctx,
		`SELECT id, owner_id, host_id, port, kind, sharing, created_at FROM forwards WHERE owner_id = ? AND host_id = ? AND port = ?`, ownerID, hostID, port))
}

// HasCodeForward reports whether VS Code was ever opened for the host.
func (s *Store) HasCodeForward(ctx context.Context, ownerID, hostID int64) bool {
	_, err := s.forwardFor(ctx, ownerID, hostID, 0)
	return err == nil
}

// ForwardByID looks a forward up by its public id; callers must check access.
func (s *Store) ForwardByID(ctx context.Context, id string) (*Forward, error) {
	return scanForward(s.db.QueryRowContext(ctx,
		`SELECT id, owner_id, host_id, port, kind, sharing, created_at FROM forwards WHERE id = ?`, id))
}

func (s *Store) ListForwards(ctx context.Context, ownerID int64) ([]*Forward, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, owner_id, host_id, port, kind, sharing, created_at FROM forwards WHERE owner_id = ? AND kind = 'port' ORDER BY created_at DESC, id ASC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Forward{}
	for rows.Next() {
		f, err := scanForward(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SetForwardSharing changes a port forward's sharing; code forwards stay private.
func (s *Store) SetForwardSharing(ctx context.Context, ownerID int64, id, sharing string) error {
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`UPDATE forwards SET sharing = ? WHERE owner_id = ? AND id = ? AND kind = 'port'`, sharing, ownerID, id))
}

func (s *Store) DeleteForward(ctx context.Context, ownerID int64, id string) error {
	return affectedOrNotFound(s.db.ExecContext(ctx, `DELETE FROM forwards WHERE owner_id = ? AND id = ?`, ownerID, id))
}
