-- Before upgrading an existing dedicated heartbeat database, back it up and
-- pause API/worker writes until this script finishes. Run with psql -v ON_ERROR_STOP=1.
-- Keep a scheduled monitor if possible, otherwise the most recently updated one.
DELETE FROM heartbeat_monitors WHERE id IN (
    SELECT id FROM (
        SELECT id, row_number() OVER (
            PARTITION BY user_id, owner
            ORDER BY (COALESCE(queue_id, '') <> '') DESC, updated_at DESC NULLS LAST, id
        ) AS position
        FROM heartbeat_monitors
    ) AS ranked
    WHERE position > 1
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_heartbeat_monitors_user_owner
    ON heartbeat_monitors (user_id, owner);
