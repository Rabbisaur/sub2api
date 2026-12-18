-- Supply openai_group and anthropic_group as psql variables.
-- Priority is global. Leave an entire pool alone if it has shared or mixed accounts.
WITH pool AS MATERIALIZED (
    SELECT a.*, ag.group_id,
           count(*) OVER (PARTITION BY ag.group_id) AS members,
           bool_and(a.platform = g.platform AND a.type = 'oauth' AND NOT EXISTS (
               SELECT 1 FROM account_groups other
               WHERE other.account_id = a.id AND other.group_id <> ag.group_id
           )) OVER (PARTITION BY ag.group_id) AS exclusive
    FROM accounts a
    JOIN account_groups ag ON ag.account_id = a.id
    JOIN groups g ON g.id = ag.group_id
    WHERE g.deleted_at IS NULL AND g.status = 'active' AND a.deleted_at IS NULL
      AND ((g.id = :'openai_group'::bigint AND g.platform = 'openai')
        OR (g.id = :'anthropic_group'::bigint AND g.platform = 'anthropic'))
), windows AS (
    SELECT id, group_id, updated_at, priority,
        CASE WHEN platform = 'anthropic' THEN
            CASE WHEN extra->>'passive_usage_7d_reset' ~ '^[0-9]{10}$'
                 THEN to_timestamp((extra->>'passive_usage_7d_reset')::bigint) END
        WHEN pg_input_is_valid(extra->>'codex_7d_reset_at', 'timestamptz')
            THEN (extra->>'codex_7d_reset_at')::timestamptz END AS weekly,
        CASE WHEN platform = 'anthropic' THEN session_window_end
        WHEN pg_input_is_valid(extra->>'codex_5h_reset_at', 'timestamptz')
            THEN (extra->>'codex_5h_reset_at')::timestamptz END AS short_end,
        CASE WHEN platform = 'anthropic' THEN extra->>'passive_usage_7d_utilization'
             ELSE extra->>'codex_7d_used_percent' END AS week_used,
        CASE WHEN platform = 'anthropic' THEN extra->>'session_window_utilization'
             ELSE extra->>'codex_5h_used_percent' END AS short_used,
        CASE WHEN platform = 'anthropic' THEN 1 ELSE 100 END AS cap
    FROM pool
    WHERE exclusive AND members > 1 AND schedulable AND status = 'active'
      AND (NOT auto_pause_on_expired OR expires_at IS NULL OR expires_at > now())
      AND coalesce(greatest(rate_limit_reset_at, overload_until, temp_unschedulable_until), now()) <= now()
), usage_data AS (
    SELECT *,
        CASE WHEN week_used ~ '^[0-9]+([.][0-9]+)?$' THEN week_used::numeric END AS used7,
        CASE WHEN short_used ~ '^[0-9]+([.][0-9]+)?$' THEN short_used::numeric END AS used5
    FROM windows
), ranked AS (
    SELECT *, row_number() OVER (PARTITION BY group_id ORDER BY
        CASE WHEN (weekly > now() AND used7 >= cap) OR (short_end > now() AND used5 >= cap) THEN 2
             WHEN weekly > now() AND used7 < cap THEN 0 ELSE 1 END,
        CASE WHEN weekly > now() THEN weekly END,
        CASE WHEN short_end > now() THEN short_end END, id) AS desired,
        count(*) OVER (PARTITION BY group_id) AS eligible
    FROM usage_data
), changed AS (
    UPDATE accounts a SET priority = r.desired, updated_at = now()
    FROM ranked r
    WHERE a.id = r.id AND r.eligible > 1 AND a.priority <> r.desired
      AND a.updated_at = r.updated_at AND a.priority = r.priority
    RETURNING a.id, r.group_id
)
INSERT INTO scheduler_outbox (event_type, account_id, payload)
SELECT 'account_changed', id, jsonb_build_object('group_ids', jsonb_build_array(group_id))
FROM changed;
