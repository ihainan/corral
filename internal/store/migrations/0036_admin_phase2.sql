-- Admin phase 2:
-- 1. Security policy (singleton row): require_totp, forbid_saved_password.
-- 2. Make invites.created_by nullable (ON DELETE SET NULL) and snapshot creator/redeemer
--    usernames so deleting a user who created or used invites is not blocked by FK
--    and invite history preserves the original usernames.

CREATE TABLE security_policy (
    id                    INTEGER PRIMARY KEY CHECK (id = 1),
    require_totp          INTEGER NOT NULL DEFAULT 0,
    forbid_saved_password INTEGER NOT NULL DEFAULT 0,
    updated_at            INTEGER NOT NULL DEFAULT 0,
    updated_by            INTEGER REFERENCES users(id) ON DELETE SET NULL
);
INSERT INTO security_policy (id, require_totp, forbid_saved_password, updated_at) VALUES (1, 0, 0, 0);

CREATE TABLE invites_new (
    token_hash          TEXT    PRIMARY KEY,
    id                  TEXT    NOT NULL,
    role                TEXT    NOT NULL,
    note                TEXT    NOT NULL DEFAULT '',
    created_by          INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_by_username TEXT    NOT NULL DEFAULT '',
    created_at          INTEGER NOT NULL,
    expires_at          INTEGER NOT NULL,
    used_at             INTEGER NOT NULL DEFAULT 0,
    used_by             INTEGER,
    used_by_username    TEXT    NOT NULL DEFAULT '',
    revoked_at          INTEGER NOT NULL DEFAULT 0
);
INSERT INTO invites_new (
    token_hash, id, role, note, created_by, created_by_username,
    created_at, expires_at, used_at, used_by, used_by_username, revoked_at
)
SELECT
    i.token_hash,
    i.id,
    i.role,
    i.note,
    i.created_by,
    COALESCE(c.username, ''),
    i.created_at,
    i.expires_at,
    i.used_at,
    i.used_by,
    COALESCE(u.username, ''),
    i.revoked_at
FROM invites i
LEFT JOIN users c ON c.id = i.created_by
LEFT JOIN users u ON u.id = i.used_by;
DROP TABLE invites;
ALTER TABLE invites_new RENAME TO invites;
CREATE UNIQUE INDEX invites_id ON invites(id);
CREATE INDEX invites_created_at ON invites(created_at DESC);
