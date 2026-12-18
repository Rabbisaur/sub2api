-- Run with psql -X -v ON_ERROR_STOP=1 -f test.sql from this directory.
BEGIN;
SET LOCAL search_path = pg_temp, pg_catalog;
CREATE TEMP TABLE accounts AS SELECT * FROM public.accounts WITH NO DATA;
CREATE TEMP TABLE groups AS SELECT * FROM public.groups WITH NO DATA;
CREATE TEMP TABLE account_groups AS SELECT * FROM public.account_groups WITH NO DATA;
CREATE TEMP TABLE scheduler_outbox AS SELECT * FROM public.scheduler_outbox WITH NO DATA;
INSERT INTO groups(id, platform, status) VALUES (4,'openai','active'),(9,'anthropic','active');
INSERT INTO accounts(id,platform,type,status,schedulable,priority,updated_at,auto_pause_on_expired,extra)
SELECT i, CASE WHEN i < 6 THEN 'openai' ELSE 'anthropic' END, 'oauth','active', i <> 9, 8, now(), false,
    CASE WHEN i < 6 THEN jsonb_build_object(
        'codex_7d_reset_at',now()+ interval '1 day' * (CASE WHEN i=1 THEN 3 ELSE 1 END),
        'codex_7d_used_percent',CASE WHEN i=4 THEN 100 ELSE 95 END,
        'codex_5h_reset_at',now()+interval '1 hour' * (5-i),'codex_5h_used_percent',0)
    ELSE jsonb_build_object('passive_usage_7d_reset',floor(extract(epoch FROM now()))::bigint + (10-i)*3600,
        'passive_usage_7d_utilization',CASE WHEN i=8 THEN 1 ELSE 0.1 END) END
FROM generate_series(1,9) i;
UPDATE accounts SET extra='{"codex_7d_reset_at":"invalid"}' WHERE id=5;
INSERT INTO account_groups(account_id, group_id) SELECT id, CASE WHEN id<6 THEN 4 ELSE 9 END FROM accounts;
\set openai_group 4
\set anthropic_group 9
\ir rank.sql
\ir rank.sql
DO $$
BEGIN
    IF (SELECT array_agg(priority ORDER BY id) FROM accounts) <> ARRAY[3,2,1,5,4,2,1,3,8]
        OR (SELECT count(*) FROM scheduler_outbox) <> 8 THEN
        RAISE EXCEPTION 'ranking, disabled account or idempotence failed';
    END IF;
END $$;
INSERT INTO account_groups(account_id,group_id) VALUES(3,99);
UPDATE accounts SET priority=9 WHERE id=3;
UPDATE accounts SET extra=extra || '{"passive_usage_7d_reset":1000000000}' WHERE id=7;
\ir rank.sql
DO $$
BEGIN
    IF (SELECT array_agg(priority ORDER BY id) FROM accounts) <> ARRAY[3,2,9,5,4,1,2,3,8] THEN
        RAISE EXCEPTION 'shared account or expired reset failed';
    END IF;
END $$;
ROLLBACK;
