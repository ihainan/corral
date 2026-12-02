-- Admin system settings (Phase 1): key-value runtime overrides persisted in SQLite.
-- Priority: environment variable > database (system_settings) > built-in default.

CREATE TABLE system_settings (
    key        TEXT    PRIMARY KEY,
    value      TEXT    NOT NULL,
    updated_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
    updated_at INTEGER NOT NULL DEFAULT 0
);

-- Migrate legacy corrald_policy from app_settings if present so both endpoints stay in sync.
INSERT OR IGNORE INTO system_settings (key, value, updated_at)
SELECT 'corrald_enabled',
       CASE WHEN value = 'disabled' THEN 'false' ELSE 'true' END,
       0
FROM app_settings
WHERE key = 'corrald_policy';
