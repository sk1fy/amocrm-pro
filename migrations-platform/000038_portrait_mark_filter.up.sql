CREATE VIEW platform_manager.portrait_mark_changes AS
SELECT account_id, occurred_at
FROM platform_manager.account_change_events
WHERE kind = 'portrait_updated'
    AND COALESCE(details->'before'->'Maturity', 'null'::jsonb)
        IS DISTINCT FROM COALESCE(details->'after'->'Maturity', 'null'::jsonb);

CREATE INDEX account_change_events_portrait_marks_by_account
ON platform_manager.account_change_events (account_id, occurred_at)
WHERE kind = 'portrait_updated'
    AND COALESCE(details->'before'->'Maturity', 'null'::jsonb)
        IS DISTINCT FROM COALESCE(details->'after'->'Maturity', 'null'::jsonb);

GRANT SELECT ON platform_manager.portrait_mark_changes TO platform_jobs;
