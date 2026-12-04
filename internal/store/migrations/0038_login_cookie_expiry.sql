-- Track the last issued browser session cookie expiry timestamp so cookie
-- lifetime refreshes work consistently across gateway restarts without
-- in-memory generation counters.
ALTER TABLE login_sessions ADD COLUMN cookie_expires_at INTEGER NOT NULL DEFAULT 0;
