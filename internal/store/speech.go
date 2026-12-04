package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// SpeechConfig holds a user's personal speech-to-text preferences and optional
// personal connection. The API key is vault-sealed in Ciphertext/WrappedKey/KeyID.
type SpeechConfig struct {
	UserID     int64
	HasSaved   bool
	Source     string // "", "org", or "user"
	BaseURL    string
	Model      string
	Ciphertext []byte
	WrappedKey []byte
	KeyID      string
	Language   string // "auto", "zh", or "en"
	Terms      string
	UpdatedAt  int64
}

const (
	SpeechSourceOrg  = "org"
	SpeechSourceUser = "user"
	SpeechLangAuto   = "auto"
	SpeechLangZh     = "zh"
	SpeechLangEn     = "en"
)

func normalizeSpeechSource(s string) string {
	switch strings.TrimSpace(s) {
	case SpeechSourceOrg:
		return SpeechSourceOrg
	case SpeechSourceUser:
		return SpeechSourceUser
	default:
		return ""
	}
}

func normalizeSpeechLang(s string) string {
	switch strings.TrimSpace(s) {
	case SpeechLangZh:
		return SpeechLangZh
	case SpeechLangEn:
		return SpeechLangEn
	default:
		return SpeechLangAuto
	}
}

// SpeechConfigOf returns the user's saved speech config or defaults if none exists.
func (s *Store) SpeechConfigOf(ctx context.Context, userID int64) (*SpeechConfig, error) {
	c := &SpeechConfig{
		UserID:   userID,
		Language: SpeechLangAuto,
	}
	err := s.db.QueryRowContext(ctx,
		`SELECT source, base_url, model, ciphertext, wrapped_key, key_id, language, terms, updated_at
		 FROM user_speech_config WHERE user_id = ?`, userID).
		Scan(&c.Source, &c.BaseURL, &c.Model, &c.Ciphertext, &c.WrappedKey, &c.KeyID, &c.Language, &c.Terms, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	c.HasSaved = true
	c.Source = normalizeSpeechSource(c.Source)
	c.Language = normalizeSpeechLang(c.Language)
	return c, nil
}

// SaveSpeechConfig upserts the user's speech config including the sealed API key
// columns (used when setting or clearing the personal key).
func (s *Store) SaveSpeechConfig(ctx context.Context, c *SpeechConfig) error {
	now := s.unix()
	src := normalizeSpeechSource(c.Source)
	lang := normalizeSpeechLang(c.Language)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_speech_config (user_id, source, base_url, model, ciphertext, wrapped_key, key_id, language, terms, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
		   source = excluded.source,
		   base_url = excluded.base_url,
		   model = excluded.model,
		   ciphertext = excluded.ciphertext,
		   wrapped_key = excluded.wrapped_key,
		   key_id = excluded.key_id,
		   language = excluded.language,
		   terms = excluded.terms,
		   updated_at = excluded.updated_at`,
		c.UserID, src, c.BaseURL, c.Model, c.Ciphertext, c.WrappedKey, c.KeyID, lang, c.Terms, now)
	return err
}

// SaveSpeechConfigKeepKey conditionally upserts the user's non-secret speech
// settings without touching ciphertext, wrapped_key, or key_id so concurrent
// `corral rekey` writes are never reverted by a stale read. The write only
// succeeds if the row's current presence, base_url, and key presence still
// match the validated snapshot; otherwise ErrConflict is returned so concurrent
// saves cannot leave another endpoint's key bound to this base_url.
func (s *Store) SaveSpeechConfigKeepKey(ctx context.Context, c *SpeechConfig, expectHasSaved bool, expectBaseURL string, expectHadKey bool) error {
	now := s.unix()
	src := normalizeSpeechSource(c.Source)
	lang := normalizeSpeechLang(c.Language)
	if !expectHasSaved {
		res, err := s.db.ExecContext(ctx,
			`INSERT INTO user_speech_config (user_id, source, base_url, model, ciphertext, wrapped_key, key_id, language, terms, updated_at)
			 VALUES (?, ?, ?, ?, NULL, NULL, '', ?, ?, ?)
			 ON CONFLICT(user_id) DO NOTHING`,
			c.UserID, src, c.BaseURL, c.Model, lang, c.Terms, now)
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
	expectKeyFlag := 0
	if expectHadKey {
		expectKeyFlag = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE user_speech_config
		 SET source = ?, base_url = ?, model = ?, language = ?, terms = ?, updated_at = ?
		 WHERE user_id = ?
		   AND base_url = ?
		   AND (CASE WHEN ciphertext IS NOT NULL AND length(ciphertext) > 0 THEN 1 ELSE 0 END) = ?`,
		src, c.BaseURL, c.Model, lang, c.Terms, now, c.UserID, expectBaseURL, expectKeyFlag)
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

// SaveSpeechPrefsKeepKey updates only language and terms without touching the
// user's personal connection or sealed API key.
func (s *Store) SaveSpeechPrefsKeepKey(ctx context.Context, userID int64, language, terms string) error {
	now := s.unix()
	lang := normalizeSpeechLang(language)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_speech_config (user_id, source, base_url, model, ciphertext, wrapped_key, key_id, language, terms, updated_at)
		 VALUES (?, '', '', '', NULL, NULL, '', ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
		   language = excluded.language,
		   terms = excluded.terms,
		   updated_at = excluded.updated_at`,
		userID, lang, terms, now)
	return err
}

// ClearUserSpeechConnection removes the user's personal connection URL, model,
// source override, and sealed API key while preserving language and terms.
func (s *Store) ClearUserSpeechConnection(ctx context.Context, userID int64) error {
	now := s.unix()
	_, err := s.db.ExecContext(ctx,
		`UPDATE user_speech_config
		 SET source = '', base_url = '', model = '', ciphertext = NULL, wrapped_key = NULL, key_id = '', updated_at = ?
		 WHERE user_id = ?`,
		now, userID)
	return err
}

// GetOrgSpeechUsedSeconds returns the organization speech seconds already
// consumed by userID on usageDate (YYYY-MM-DD in server local timezone).
func (s *Store) GetOrgSpeechUsedSeconds(ctx context.Context, userID int64, usageDate string) (int, error) {
	var used int
	err := s.db.QueryRowContext(ctx,
		`SELECT org_seconds FROM speech_usage WHERE user_id = ? AND usage_date = ?`,
		userID, usageDate).Scan(&used)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return used, nil
}

// ConsumeOrgSpeechQuota atomically checks whether adding addSeconds would stay
// within limitSeconds (when limitSeconds > 0; 0 means unlimited) and, if so,
// records the seconds in speech_usage. Returns (usedAfter, allowed, err).
// Once consumed, usage is never refunded.
func (s *Store) ConsumeOrgSpeechQuota(ctx context.Context, userID int64, usageDate string, addSeconds, limitSeconds int) (int, bool, error) {
	if addSeconds < 0 {
		addSeconds = 0
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	var current int
	err = tx.QueryRowContext(ctx,
		`SELECT org_seconds FROM speech_usage WHERE user_id = ? AND usage_date = ?`,
		userID, usageDate).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}

	if limitSeconds > 0 && current+addSeconds > limitSeconds {
		return current, false, nil
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO speech_usage (user_id, usage_date, org_seconds, org_requests)
		 VALUES (?, ?, ?, 1)
		 ON CONFLICT(user_id, usage_date) DO UPDATE SET
		   org_seconds = org_seconds + excluded.org_seconds,
		   org_requests = org_requests + 1`,
		userID, usageDate, addSeconds); err != nil {
		return 0, false, err
	}

	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return current + addSeconds, true, nil
}
