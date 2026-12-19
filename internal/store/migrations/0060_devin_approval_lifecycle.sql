-- Devin structured approval lifecycle storage (v4 §3 二.4.4, v5 §2, §5):
-- Separates submission audit, hook delivery confirmation, and execution/adoption
-- outcomes strictly keyed by unified approval instance (host_id, request_id) so
-- repeated native tool_use_ids never cross-attribute across instances (P1-12)
-- and late/duplicate/out-of-order events merge atomically via ON CONFLICT (P1-13).
-- Also tracks per-host Devin approval toggle / circuit-breaker state (with
-- monotonic circuit_gen for race-free reset, P1-08), durable launch bindings
-- across gateway restarts (P2-04), and per-version capability degradation overrides.

CREATE TABLE IF NOT EXISTS devin_approval_submissions (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id      TEXT NOT NULL,
    owner_id        INTEGER NOT NULL,
    host_id         INTEGER NOT NULL,
    pane            TEXT NOT NULL,
    agent_session   TEXT NOT NULL,
    prompt_id       TEXT NOT NULL DEFAULT '',
    request_id      TEXT NOT NULL,
    tool_use_id     TEXT NOT NULL,
    launch_instance TEXT NOT NULL DEFAULT '',
    tool_name       TEXT NOT NULL DEFAULT '',
    tool_input_hash TEXT NOT NULL DEFAULT '',
    command_summary TEXT NOT NULL DEFAULT '',
    behavior        TEXT NOT NULL,
    submit_state    TEXT NOT NULL DEFAULT 'accepted', -- 'pending' | 'accepted' | 'unknown' | 'failed'
    db_path         TEXT NOT NULL DEFAULT '',
    revision        INTEGER NOT NULL DEFAULT 1,
    user_id         INTEGER NOT NULL DEFAULT 0,
    username        TEXT NOT NULL DEFAULT '',
    submitted_at    INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_devin_sub_host_req
    ON devin_approval_submissions (host_id, request_id);

CREATE INDEX IF NOT EXISTS idx_devin_sub_host_call
    ON devin_approval_submissions (host_id, agent_session, tool_use_id);

CREATE INDEX IF NOT EXISTS idx_devin_sub_session
    ON devin_approval_submissions (session_id, pane, agent_session, submitted_at DESC);

CREATE TABLE IF NOT EXISTS devin_approval_deliveries (
    host_id         INTEGER NOT NULL,
    request_id      TEXT NOT NULL,
    agent_session   TEXT NOT NULL DEFAULT '',
    tool_use_id     TEXT NOT NULL DEFAULT '',
    launch_instance TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL, -- 'delivered' | 'failed' | 'unknown'
    error_detail    TEXT NOT NULL DEFAULT '',
    delivered_at    INTEGER NOT NULL,
    PRIMARY KEY (host_id, request_id)
);

CREATE INDEX IF NOT EXISTS idx_devin_deliv_call
    ON devin_approval_deliveries (host_id, agent_session, tool_use_id);

CREATE TABLE IF NOT EXISTS devin_approval_executions (
    host_id           INTEGER NOT NULL,
    request_id        TEXT NOT NULL,
    agent_session     TEXT NOT NULL DEFAULT '',
    tool_use_id       TEXT NOT NULL DEFAULT '',
    outcome           TEXT NOT NULL DEFAULT '', -- 'completed' | 'failed' | 'background' | 'state_conflict' | 'input_mismatch' | 'rejected_web' | 'unknown'
    exit_code         INTEGER,
    background_id     TEXT NOT NULL DEFAULT '',
    tool_call_state   TEXT NOT NULL DEFAULT '',
    rejection_adopted INTEGER NOT NULL DEFAULT 0,
    input_mismatch    INTEGER NOT NULL DEFAULT 0,
    updated_at        INTEGER NOT NULL,
    PRIMARY KEY (host_id, request_id)
);

CREATE INDEX IF NOT EXISTS idx_devin_exec_call
    ON devin_approval_executions (host_id, agent_session, tool_use_id);

CREATE TABLE IF NOT EXISTS host_devin_approval_state (
    owner_id             INTEGER NOT NULL,
    host_id              INTEGER NOT NULL,
    enabled              INTEGER NOT NULL DEFAULT 0,
    hook_installed       INTEGER NOT NULL DEFAULT 0,
    devin_version        TEXT NOT NULL DEFAULT '',
    other_hooks_detected INTEGER NOT NULL DEFAULT 0,
    circuit_broken       INTEGER NOT NULL DEFAULT 0,
    circuit_reason       TEXT NOT NULL DEFAULT '',
    circuit_at           INTEGER NOT NULL DEFAULT 0,
    circuit_gen          INTEGER NOT NULL DEFAULT 0,
    updated_at           INTEGER NOT NULL,
    PRIMARY KEY (owner_id, host_id)
);

CREATE TABLE IF NOT EXISTS devin_capability_overrides (
    devin_version TEXT NOT NULL,
    capability    TEXT NOT NULL,
    disabled      INTEGER NOT NULL DEFAULT 1,
    reason        TEXT NOT NULL DEFAULT '',
    source        TEXT NOT NULL DEFAULT '',
    updated_at    INTEGER NOT NULL,
    PRIMARY KEY (devin_version, capability)
);

CREATE TABLE IF NOT EXISTS devin_launch_bindings (
    launch_token    TEXT PRIMARY KEY,
    owner_id        INTEGER NOT NULL,
    host_id         INTEGER NOT NULL,
    mode            TEXT NOT NULL,
    herdr_socket    TEXT NOT NULL DEFAULT '',
    herdr_workspace TEXT NOT NULL DEFAULT '',
    pane            TEXT NOT NULL DEFAULT '',
    tmux_socket     TEXT NOT NULL DEFAULT '',
    tmux_session_id TEXT NOT NULL DEFAULT '',
    tmux_pane       TEXT NOT NULL DEFAULT '',
    web_session_id  TEXT NOT NULL DEFAULT '',
    devin_version   TEXT NOT NULL DEFAULT '',
    config_hash     TEXT NOT NULL DEFAULT '',
    proc_bound      INTEGER NOT NULL DEFAULT 0,
    devin_pid       INTEGER NOT NULL DEFAULT 0,
    devin_start     TEXT NOT NULL DEFAULT '',
    acp_pid         INTEGER NOT NULL DEFAULT 0,
    acp_start       TEXT NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_devin_launch_owner_host
    ON devin_launch_bindings (owner_id, host_id, updated_at DESC);
