-- Multi-account Antigravity (agy) host auth state, per-session (PID, start_ticks)
-- account bindings, and per-(owner, host, account_key) quota refresh cooldowns.

CREATE TABLE IF NOT EXISTS agy_host_auth_state (
    owner_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id INTEGER NOT NULL,
    active_email TEXT NOT NULL DEFAULT '',
    signed_out INTEGER NOT NULL DEFAULT 0,
    token_sig TEXT NOT NULL DEFAULT '',
    verified_since INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (owner_id, host_id)
);

CREATE TABLE IF NOT EXISTS agy_session_accounts (
    owner_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id INTEGER NOT NULL,
    sid TEXT NOT NULL,
    auth_pid INTEGER NOT NULL DEFAULT 0,
    start_ticks INTEGER NOT NULL DEFAULT 0,
    account_email TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'unknown',
    shared_server INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (owner_id, host_id, sid)
);

CREATE TABLE IF NOT EXISTS agy_account_refresh_cooldowns (
    owner_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id INTEGER NOT NULL,
    account_key TEXT NOT NULL,
    last_refresh_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (owner_id, host_id, account_key)
);
