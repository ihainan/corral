-- Decouple each recording segment's primary key from its Corral session_id so
-- sessions restored under their preserved SessionID across a gateway restart
-- create a fresh recording row and file without colliding with prior segments.
ALTER TABLE recordings ADD COLUMN session_id TEXT NOT NULL DEFAULT '';
UPDATE recordings SET session_id = id WHERE session_id = '';
CREATE INDEX IF NOT EXISTS recordings_session_idx ON recordings (session_id);
