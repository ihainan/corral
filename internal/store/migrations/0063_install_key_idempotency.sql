CREATE TABLE host_install_key_ops (
    operation_id    TEXT NOT NULL,
    owner_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id         INTEGER NOT NULL DEFAULT 0,
    target          TEXT NOT NULL DEFAULT '',
    request_hash    TEXT NOT NULL,
    state           TEXT NOT NULL, -- 'key_saved' | 'remote_installed' | 'verified' | 'bound' | 'failed'
    credential_id   INTEGER REFERENCES credentials(id) ON DELETE SET NULL,
    public_key_fp   TEXT NOT NULL DEFAULT '',
    result_json     TEXT NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    PRIMARY KEY (owner_id, operation_id)
);
CREATE INDEX idx_host_install_key_ops_updated ON host_install_key_ops(updated_at);
