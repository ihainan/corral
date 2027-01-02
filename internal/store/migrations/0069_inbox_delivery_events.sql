-- Idempotent ledger table for persistent multi-delivery anti-resurrection.
-- Ensures upgrades from pre-ledger 0068 test/dev databases always create
-- inbox_delivery_events safely.

CREATE TABLE IF NOT EXISTS inbox_delivery_events (
    owner_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id   INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    event_key TEXT    NOT NULL,
    seen_at   INTEGER NOT NULL,
    PRIMARY KEY (owner_id, host_id, event_key)
);

CREATE INDEX IF NOT EXISTS idx_inbox_delivery_events_owner_seen
    ON inbox_delivery_events(owner_id, seen_at DESC, event_key DESC);
