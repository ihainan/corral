-- Organization-level vault-sealed secrets (e.g. auxiliary model API key).
-- Plaintext secrets are never stored in system_settings.
CREATE TABLE system_secrets (
    name        TEXT    PRIMARY KEY,
    ciphertext  BLOB    NOT NULL,
    wrapped_key BLOB    NOT NULL,
    key_id      TEXT    NOT NULL DEFAULT '',
    hint        TEXT    NOT NULL DEFAULT '',
    updated_by  INTEGER REFERENCES users(id) ON DELETE SET NULL,
    updated_at  INTEGER NOT NULL DEFAULT 0
);

-- Per-user auxiliary model connection preference: '' (follow default), 'org', or 'user'.
ALTER TABLE user_translate_config ADD COLUMN aux_source TEXT NOT NULL DEFAULT '';

-- Preserve existing personal connections as explicit 'user' overrides so upgrading
-- never silently redirects users who already configured their own key or endpoint.
UPDATE user_translate_config
SET aux_source = 'user'
WHERE (ciphertext IS NOT NULL AND length(ciphertext) > 0)
   OR base_url != 'https://api.deepseek.com/v1'
   OR model != 'deepseek-flash';
