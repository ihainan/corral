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

-- Step 3: Delete pre-session (agent_session = '') active non-crash rows superseded
-- by a newer initialized-session row sharing the exact same (owner_id, host_id, server, pane, instance_id),
-- unless multiple distinct active non-empty sessions share that instance_id (e.g. /resume).
DELETE FROM inbox_deliveries
WHERE state IN ('pending', 'snoozed')
  AND outcome_kind != 'abnormal_exit'
  AND TRIM(agent_session) = ''
  AND TRIM(instance_id) != ''
  AND EXISTS (
      SELECT 1 FROM inbox_deliveries AS newer
      WHERE newer.owner_id = inbox_deliveries.owner_id
        AND newer.host_id = inbox_deliveries.host_id
        AND newer.server = inbox_deliveries.server
        AND newer.pane = inbox_deliveries.pane
        AND TRIM(newer.instance_id) = TRIM(inbox_deliveries.instance_id)
        AND TRIM(newer.agent_session) != ''
        AND newer.state IN ('pending', 'snoozed')
        AND newer.outcome_kind != 'abnormal_exit'
        AND (
            newer.created_at > inbox_deliveries.created_at
            OR (newer.created_at = inbox_deliveries.created_at AND newer.id > inbox_deliveries.id)
        )
        AND NOT EXISTS (
            SELECT 1 FROM inbox_deliveries AS conflict
            WHERE conflict.owner_id = inbox_deliveries.owner_id
              AND conflict.host_id = inbox_deliveries.host_id
              AND conflict.server = inbox_deliveries.server
              AND conflict.pane = inbox_deliveries.pane
              AND TRIM(conflict.instance_id) = TRIM(inbox_deliveries.instance_id)
              AND TRIM(conflict.agent_session) != ''
              AND TRIM(conflict.agent_session) != TRIM(newer.agent_session)
              AND conflict.state IN ('pending', 'snoozed')
              AND conflict.outcome_kind != 'abnormal_exit'
        )
  );
