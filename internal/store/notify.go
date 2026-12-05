package store

import (
	"context"
	"crypto/rand"
	"database/sql"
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

// Push subscriptions -----------------------------------------------------

type PushSubscription struct {
	ID        int64  `json:"id"`
	UserID    int64  `json:"-"`
	LoginHash string `json:"-"` // the browser login it belongs to; deleting that login deletes it
	Version   int64  `json:"-"` // registration sequence: changes whenever the endpoint is registered again
	Endpoint  string `json:"-"`
	P256dh    string `json:"-"`
	Auth      string `json:"-"`
	UserAgent string `json:"user_agent"`
	CreatedAt int64  `json:"created_at"`
	LastOKAt  int64  `json:"last_ok_at"`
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
	if err := affectedOrNotFound(tx.ExecContext(ctx,
		`INSERT INTO push_subscriptions (user_id, login_hash, endpoint, p256dh, auth, user_agent, created_at, registered)
		 SELECT user_id, token_hash, ?, ?, ?, ?, ?, ? FROM login_sessions WHERE token_hash = ? AND user_id = ?
		 ON CONFLICT(endpoint) DO UPDATE SET user_id = excluded.user_id, login_hash = excluded.login_hash,
		   p256dh = excluded.p256dh, auth = excluded.auth, user_agent = excluded.user_agent, failures = 0,
		   registered = excluded.registered`,
		p.Endpoint, p.P256dh, p.Auth, p.UserAgent, s.unix(), seq, p.LoginHash, p.UserID)); err != nil {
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
		`SELECT id, user_id, COALESCE(login_hash, ''), registered, endpoint, p256dh, auth, user_agent, created_at, last_ok_at
		 FROM push_subscriptions WHERE user_id = ? ORDER BY id`, userID)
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
// All sensitive material (webhook URL containing tokens/keys, signing secret,
// Telegram bot token, ntfy access token) is vault-sealed in
// Ciphertext/WrappedKey/KeyID. Plaintext columns carry only non-secret display
// or routing fields.
type WebhookConfig struct {
	UserID       int64
	HasSaved     bool
	Channel      string // "generic", "bark", "dingtalk", "wecom", "feishu", "telegram", "ntfy", "slack", "discord"
	DisplayURL   string // masked URL for UI display (never plaintext credentials)
	EndpointBase string // canonical non-secret endpoint identity for URL-change detection
	ChatID       string // Telegram chat_id
	Topic        string // ntfy topic
	HasSecret    bool   // whether optional/required secret (sign_secret / bot_token / access_token) is stored
	Ciphertext   []byte
	WrappedKey   []byte
	KeyID        string
	UpdatedAt    int64
}

// WebhookConfigOf returns the user's saved webhook config (HasSaved == false if none).
func (s *Store) WebhookConfigOf(ctx context.Context, userID int64) (*WebhookConfig, error) {
	c := &WebhookConfig{
		UserID:  userID,
		Channel: "generic",
	}
	var hasSec int
	err := s.db.QueryRowContext(ctx,
		`SELECT channel, display_url, endpoint_base, chat_id, topic, has_secret, ciphertext, wrapped_key, key_id, updated_at
		 FROM user_webhook_config WHERE user_id = ?`, userID).
		Scan(&c.Channel, &c.DisplayURL, &c.EndpointBase, &c.ChatID, &c.Topic, &hasSec, &c.Ciphertext, &c.WrappedKey, &c.KeyID, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	c.HasSaved = true
	c.HasSecret = hasSec != 0
	if c.Channel == "" {
		c.Channel = "generic"
	}
	return c, nil
}

// SaveWebhookConfig upserts the user's webhook configuration including its
// vault-sealed secret blob.
func (s *Store) SaveWebhookConfig(ctx context.Context, c *WebhookConfig) error {
	now := s.unix()
	ch := strings.TrimSpace(c.Channel)
	if ch == "" {
		ch = "generic"
	}
	hasSec := 0
	if c.HasSecret {
		hasSec = 1
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_webhook_config (user_id, channel, display_url, endpoint_base, chat_id, topic, has_secret, ciphertext, wrapped_key, key_id, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
		   channel = excluded.channel,
		   display_url = excluded.display_url,
		   endpoint_base = excluded.endpoint_base,
		   chat_id = excluded.chat_id,
		   topic = excluded.topic,
		   has_secret = excluded.has_secret,
		   ciphertext = excluded.ciphertext,
		   wrapped_key = excluded.wrapped_key,
		   key_id = excluded.key_id,
		   updated_at = excluded.updated_at`,
		c.UserID, ch, c.DisplayURL, c.EndpointBase, c.ChatID, c.Topic, hasSec, c.Ciphertext, c.WrappedKey, c.KeyID, now)
	return err
}

// SaveWebhookConfigKeepSecret updates only non-secret webhook columns without
// touching ciphertext/wrapped_key/key_id so concurrent `corral rekey` writes
// are never reverted. Returns ErrConflict if the row's channel, endpoint_base,
// or secret presence changed concurrently.
func (s *Store) SaveWebhookConfigKeepSecret(ctx context.Context, c *WebhookConfig, expectChannel, expectEndpointBase string, expectHasSecret bool) error {
	now := s.unix()
	ch := strings.TrimSpace(c.Channel)
	if ch == "" {
		ch = "generic"
	}
	expectSecFlag := 0
	if expectHasSecret {
		expectSecFlag = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE user_webhook_config
		 SET display_url = ?, chat_id = ?, topic = ?, updated_at = ?
		 WHERE user_id = ?
		   AND channel = ?
		   AND endpoint_base = ?
		   AND has_secret = ?
		   AND ciphertext IS NOT NULL AND length(ciphertext) > 0`,
		c.DisplayURL, c.ChatID, c.Topic, now, c.UserID, expectChannel, expectEndpointBase, expectSecFlag)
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
	return nil
}

// DeleteWebhookConfig removes a user's stored webhook configuration.
func (s *Store) DeleteWebhookConfig(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM user_webhook_config WHERE user_id = ?`, userID)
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
		`SELECT id, owner_id, host_id, port, kind, sharing, created_at FROM forwards WHERE owner_id = ? AND kind = 'port' ORDER BY created_at DESC`, ownerID)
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
