DROP TABLE platform_manager.account_call_reports;
WITH removed AS (
    DELETE FROM platform_manager.account_refresh_work WHERE component='calls'
    RETURNING command_id
)
DELETE FROM platform_manager.commands c USING removed
WHERE c.id=removed.command_id AND c.kind='account.refresh'
  AND NOT EXISTS (SELECT FROM platform_manager.account_refresh_work w
                  WHERE w.command_id=c.id AND w.component<>'calls');
DELETE FROM platform_manager.account_refresh_slots WHERE component='calls';
DELETE FROM platform_jobs.jobs WHERE kind='accounts.refresh' AND payload->>'component'='calls';
ALTER TABLE platform_manager.account_refresh_work
    DROP CONSTRAINT account_refresh_work_component_check,
    ADD CHECK (component IN ('users','license','amostart'));
ALTER TABLE platform_manager.account_refresh_slots
    DROP CONSTRAINT account_refresh_slots_component_check,
    ADD CHECK (component IN ('users','license','installations','amostart'));
