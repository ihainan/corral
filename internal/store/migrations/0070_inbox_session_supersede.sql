-- Inbox v3 streamlined: collapse accumulated active (pending/snoozed)
-- non-crash deliveries to 1 latest row per logical conversation while
-- backfilling inbox_delivery_events first so deleted rows never resurrect.

-- Step 1: Anti-resurrection backfill BEFORE deleting duplicate rows.
INSERT OR IGNORE INTO inbox_delivery_events (owner_id, host_id, event_key, seen_at)
SELECT owner_id, host_id, event_key, created_at
FROM inbox_deliveries
WHERE event_key != '';

-- Step 2: Collapse existing accumulated pending/snoozed non-crash deliveries
-- to 1 latest row per logical conversation.
DELETE FROM inbox_deliveries
WHERE state IN ('pending', 'snoozed')
  AND outcome_kind != 'abnormal_exit'
  AND id NOT IN (
      SELECT id FROM (
          SELECT id,
                 ROW_NUMBER() OVER (
                     PARTITION BY owner_id, host_id, server, pane,
                         CASE WHEN agent_session != '' THEN 's:' || agent_session ELSE 'p:' || instance_id END
                     ORDER BY created_at DESC, id DESC
                 ) AS rn
          FROM inbox_deliveries
          WHERE state IN ('pending', 'snoozed')
            AND outcome_kind != 'abnormal_exit'
      )
      WHERE rn = 1
  );
