-- Inbox v3 follow-up cleanup:
-- 1. Non-destructively archive low-confidence AGY instance_id='' pending 'done'
--    drift cards on panes that already have an active authoritative instance_id!=''
--    AGY delivery.
-- 2. Non-destructively archive historical already-read (read_at > 0) normal
--    Completed (outcome_kind = 'done') pending deliveries into Recent (state = 'done'),
--    preserving unread (read_at = 0), snoozed, and all failure/abnormal_exit cards.

UPDATE inbox_deliveries
SET state = 'done',
    done_at = CASE WHEN read_at > 0 THEN read_at ELSE created_at END,
    read_at = CASE WHEN read_at > 0 THEN read_at ELSE created_at END,
    version = version + 1
WHERE state = 'pending'
  AND outcome_kind = 'done'
  AND agent_kind = 'agy'
  AND TRIM(instance_id) = ''
  AND EXISTS (
      SELECT 1 FROM inbox_deliveries AS auth
      WHERE auth.owner_id = inbox_deliveries.owner_id
        AND auth.host_id = inbox_deliveries.host_id
        AND auth.server = inbox_deliveries.server
        AND auth.pane = inbox_deliveries.pane
        AND auth.agent_kind = 'agy'
        AND TRIM(auth.instance_id) != ''
        AND auth.outcome_kind != 'abnormal_exit'
        AND (
            auth.state IN ('pending', 'snoozed')
            OR (auth.state = 'done' AND auth.created_at >= inbox_deliveries.created_at)
        )
  );

UPDATE inbox_deliveries
SET state = 'done',
    done_at = read_at,
    version = version + 1
WHERE state = 'pending'
  AND outcome_kind = 'done'
  AND read_at > 0;
