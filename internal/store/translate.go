package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// TranslateConfig holds a user's thinking-translation settings.
// The API key is vault-sealed in Ciphertext/WrappedKey/KeyID.
type TranslateConfig struct {
	UserID     int64
	HasSaved   bool // true when a row exists in user_translate_config
	Enabled    bool
	Mode       string // "translate" (default) or "summarize"
	TargetLang string
	AuxSource  string // "", "org", or "user"
	BaseURL    string
	Model      string
	Ciphertext []byte
	WrappedKey []byte
	KeyID      string
	UpdatedAt  int64
}

const (
	DefaultTranslateMode    = "translate"
	DefaultTranslateLang    = "zh-CN"
	DefaultTranslateBaseURL = "https://api.deepseek.com/v1"
	DefaultTranslateModel   = "deepseek-flash"
	AuxSourceOrg            = "org"
	AuxSourceUser           = "user"
	maxCachedTranslations   = 5000
)

func normalizeAuxSource(s string) string {
	switch strings.TrimSpace(s) {
	case AuxSourceOrg:
		return AuxSourceOrg
	case AuxSourceUser:
		return AuxSourceUser
	default:
		return ""
	}
}

// TranslateConfigOf returns the user's saved thinking-translation config, or
// defaults (enabled=false, no key) if none has been saved yet.
func (s *Store) TranslateConfigOf(ctx context.Context, userID int64) (*TranslateConfig, error) {
	c := &TranslateConfig{
		UserID:     userID,
		Mode:       DefaultTranslateMode,
		TargetLang: DefaultTranslateLang,
		BaseURL:    DefaultTranslateBaseURL,
		Model:      DefaultTranslateModel,
	}
	var enabled int
	err := s.db.QueryRowContext(ctx,
		`SELECT enabled, mode, target_lang, aux_source, base_url, model, ciphertext, wrapped_key, key_id, updated_at
		 FROM user_translate_config WHERE user_id = ?`, userID).
		Scan(&enabled, &c.Mode, &c.TargetLang, &c.AuxSource, &c.BaseURL, &c.Model, &c.Ciphertext, &c.WrappedKey, &c.KeyID, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	c.HasSaved = true
	c.Enabled = enabled != 0
	if c.Mode != "summarize" {
		c.Mode = DefaultTranslateMode
	}
	c.AuxSource = normalizeAuxSource(c.AuxSource)
	return c, nil
}

// SaveTranslateConfig upserts the user's thinking-translation config including
// the sealed API key columns (used when the API key is set or cleared).
func (s *Store) SaveTranslateConfig(ctx context.Context, c *TranslateConfig) error {
	now := time.Now().Unix()
	enabled := 0
	if c.Enabled {
		enabled = 1
	}
	mode := c.Mode
	if mode != "summarize" {
		mode = DefaultTranslateMode
	}
	auxSource := normalizeAuxSource(c.AuxSource)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_translate_config (user_id, enabled, mode, target_lang, aux_source, base_url, model, ciphertext, wrapped_key, key_id, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
		   enabled = excluded.enabled,
		   mode = excluded.mode,
		   target_lang = excluded.target_lang,
		   aux_source = excluded.aux_source,
		   base_url = excluded.base_url,
		   model = excluded.model,
		   ciphertext = excluded.ciphertext,
		   wrapped_key = excluded.wrapped_key,
		   key_id = excluded.key_id,
		   updated_at = excluded.updated_at`,
		c.UserID, enabled, mode, c.TargetLang, auxSource, c.BaseURL, c.Model, c.Ciphertext, c.WrappedKey, c.KeyID, now)
	return err
}

// SaveTranslateConfigKeepKey conditionally upserts the user's non-secret
// thinking-translation settings without touching ciphertext, wrapped_key, or
// key_id on an existing row so concurrent `corral rekey` writes are never
// reverted by a stale read. The write only succeeds if the row's current
// presence, base_url, and key presence still match the validated snapshot;
// otherwise ErrConflict is returned so concurrent saves cannot leave another
// endpoint's key bound to this base_url.
func (s *Store) SaveTranslateConfigKeepKey(ctx context.Context, c *TranslateConfig, expectHasSaved bool, expectBaseURL string, expectHadKey bool) error {
	now := time.Now().Unix()
	enabled := 0
	if c.Enabled {
		enabled = 1
	}
	mode := c.Mode
	if mode != "summarize" {
		mode = DefaultTranslateMode
	}
	auxSource := normalizeAuxSource(c.AuxSource)
	if !expectHasSaved {
		res, err := s.db.ExecContext(ctx,
			`INSERT INTO user_translate_config (user_id, enabled, mode, target_lang, aux_source, base_url, model, ciphertext, wrapped_key, key_id, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL, '', ?)
			 ON CONFLICT(user_id) DO NOTHING`,
			c.UserID, enabled, mode, c.TargetLang, auxSource, c.BaseURL, c.Model, now)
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
		`UPDATE user_translate_config
		 SET enabled = ?, mode = ?, target_lang = ?, aux_source = ?, base_url = ?, model = ?, updated_at = ?
		 WHERE user_id = ?
		   AND base_url = ?
		   AND (CASE WHEN ciphertext IS NOT NULL AND length(ciphertext) > 0 THEN 1 ELSE 0 END) = ?`,
		enabled, mode, c.TargetLang, auxSource, c.BaseURL, c.Model, now, c.UserID, expectBaseURL, expectKeyFlag)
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

// CachedThoughtTranslations fetches any cached translations for userID and
// targetLang among hashes, returning a map of text_hash -> translated text.
func (s *Store) CachedThoughtTranslations(ctx context.Context, userID int64, targetLang string, hashes []string) (map[string]string, error) {
	out := map[string]string{}
	if len(hashes) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(hashes)+2)
	args = append(args, userID, targetLang)
	ph := make([]string, len(hashes))
	for i, h := range hashes {
		ph[i] = "?"
		args = append(args, h)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT text_hash, translated FROM thought_translations
		 WHERE user_id = ? AND target_lang = ? AND text_hash IN (`+strings.Join(ph, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h, txt string
		if err := rows.Scan(&h, &txt); err != nil {
			return nil, err
		}
		out[h] = txt
	}
	return out, rows.Err()
}

// PutThoughtTranslation saves a translated thinking block and prunes old entries
// beyond maxCachedTranslations for this user.
func (s *Store) PutThoughtTranslation(ctx context.Context, userID int64, textHash, targetLang, translated string) error {
	now := time.Now().Unix()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO thought_translations (user_id, text_hash, target_lang, translated, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, text_hash, target_lang) DO UPDATE SET
		   translated = excluded.translated,
		   updated_at = excluded.updated_at`,
		userID, textHash, targetLang, translated, now); err != nil {
		return err
	}
	// Keep the cache bounded per user (prune only when over the cap).
	_, _ = s.db.ExecContext(ctx,
		`DELETE FROM thought_translations
		 WHERE user_id = ? AND rowid IN (
		   SELECT rowid FROM thought_translations WHERE user_id = ?
		   ORDER BY updated_at DESC, rowid DESC LIMIT -1 OFFSET ?
		 )`, userID, userID, maxCachedTranslations)
	return nil
}

// GetOrgAuxUsedChars returns the organization auxiliary-LLM input characters
// already consumed by userID on usageDate (YYYY-MM-DD in server local timezone).
func (s *Store) GetOrgAuxUsedChars(ctx context.Context, userID int64, usageDate string) (int, error) {
	var used int
	err := s.db.QueryRowContext(ctx,
		`SELECT org_chars FROM aux_llm_usage WHERE user_id = ? AND usage_date = ?`,
		userID, usageDate).Scan(&used)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return used, nil
}

// ConsumeOrgAuxQuota atomically checks whether adding addChars stays within
// limitChars (when limitChars > 0; 0 means unlimited) and, if so, records the
// characters and request count in aux_llm_usage. Returns (usedAfter, allowed, err).
func (s *Store) ConsumeOrgAuxQuota(ctx context.Context, userID int64, usageDate string, addChars, limitChars int) (int, bool, error) {
	if addChars < 0 {
		addChars = 0
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	var current int
	err = tx.QueryRowContext(ctx,
		`SELECT org_chars FROM aux_llm_usage WHERE user_id = ? AND usage_date = ?`,
		userID, usageDate).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}

	if limitChars > 0 && current+addChars > limitChars {
		return current, false, nil
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO aux_llm_usage (user_id, usage_date, org_chars, org_requests)
		 VALUES (?, ?, ?, 1)
		 ON CONFLICT(user_id, usage_date) DO UPDATE SET
		   org_chars = org_chars + excluded.org_chars,
		   org_requests = org_requests + 1`,
		userID, usageDate, addChars); err != nil {
		return 0, false, err
	}

	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return current + addChars, true, nil
}
