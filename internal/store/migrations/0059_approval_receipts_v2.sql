-- Approval receipts v2: track evidence source, log-derived verdict, and actor
-- attribution source; isolate unique deduplication and session queries by
-- agent_session so sequential agent sessions on the same pane never collide.
-- Pre-existing rows automatically receive evidence_source = 'legacy' and are
-- excluded from v2 queries while aging out under normal 14-day retention.
ALTER TABLE approval_receipts ADD COLUMN evidence_source TEXT NOT NULL DEFAULT 'legacy';
ALTER TABLE approval_receipts ADD COLUMN verdict         TEXT NOT NULL DEFAULT '';
ALTER TABLE approval_receipts ADD COLUMN actor_source    TEXT NOT NULL DEFAULT '';

DROP INDEX IF EXISTS idx_approval_receipts_uniq_instance;
CREATE UNIQUE INDEX idx_approval_receipts_uniq_instance
  ON approval_receipts (session_id, pane, agent_session, instance_id)
  WHERE agent_session != '' AND instance_id != '' AND evidence_source IN ('log_result', 'rpc');

DROP INDEX IF EXISTS idx_approval_receipts_session;
CREATE INDEX idx_approval_receipts_session
  ON approval_receipts (session_id, pane, agent_session, created_at DESC);
