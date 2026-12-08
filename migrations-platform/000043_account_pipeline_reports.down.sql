DROP TABLE platform_manager.account_pipeline_reports;
WITH removed_work AS (
    DELETE FROM platform_manager.account_refresh_work WHERE component='pipelines' RETURNING command_id
)
DELETE FROM platform_manager.commands WHERE id IN (SELECT command_id FROM removed_work);
DELETE FROM platform_manager.account_refresh_slots WHERE component='pipelines';
DELETE FROM platform_jobs.jobs WHERE kind='accounts.refresh' AND payload->>'component'='pipelines';
ALTER TABLE platform_manager.account_refresh_slots
    DROP CONSTRAINT account_refresh_slots_component_check,
    ADD CHECK (component IN ('users','license','installations','amostart','calls','amo_market'));
ALTER TABLE platform_manager.account_refresh_work
    DROP CONSTRAINT account_refresh_work_component_check,
    ADD CHECK (component IN ('users','license','amostart','calls','amo_market'));
