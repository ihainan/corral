-- Inbox v3 follow-up dedup (for hosts that already applied 0070):
-- Backfill inbox_delivery_events for active rows and delete pre-session
-- (agent_session = '') active non-crash rows superseded by a newer
-- initialized-session row sharing the exact same (owner_id, host_id, server, pane, instance_id).

-- Step 1: Anti-resurrection backfill BEFORE deleting duplicate rows.
INSERT OR IGNORE INTO inbox_delivery_events (owner_id, host_id, event_key, seen_at)
SELECT owner_id, host_id, event_key, created_at
FROM inbox_deliveries
WHERE state IN ('pending', 'snoozed')
  AND outcome_kind != 'abnormal_exit'
  AND event_key != '';

-- Step 2: Delete pre-session rows superseded by a newer initialized-session row
-- on the exact same (owner_id, host_id, server, pane, instance_id).
DELETE FROM inbox_deliveries
WHERE state IN ('pending', 'snoozed')
  AND outcome_kind != 'abnormal_exit'
  AND agent_session = ''
  AND instance_id != ''
  AND EXISTS (
      SELECT 1 FROM inbox_deliveries AS newer
      WHERE newer.owner_id = inbox_deliveries.owner_id
        AND newer.host_id = inbox_deliveries.host_id
        AND newer.server = inbox_deliveries.server
        AND newer.pane = inbox_deliveries.pane
        AND newer.instance_id = inbox_deliveries.instance_id
        AND newer.agent_session != ''
        AND newer.state IN ('pending', 'snoozed')
        AND newer.outcome_kind != 'abnormal_exit'
        AND (
            newer.created_at > inbox_deliveries.created_at
            OR (newer.created_at = inbox_deliveries.created_at AND newer.id > inbox_deliveries.id)
        )
  );
