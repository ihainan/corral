-- Inbox v3 follow-up cleanup for hosts that already applied 0072:
-- Non-destructively archive historical low-confidence AGY instance_id=''
-- pending 'done' drift cards when an authoritative instance_id!='' AGY
-- delivery on the same pane is currently active (pending/snoozed) OR has
-- already moved to state='done' at or after the drift row's created_at.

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
