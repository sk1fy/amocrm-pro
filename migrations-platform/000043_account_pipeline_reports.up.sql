ALTER TABLE platform_manager.account_refresh_slots
    DROP CONSTRAINT account_refresh_slots_component_check,
    ADD CHECK (component IN ('users','license','installations','amostart','calls','amo_market','pipelines'));
ALTER TABLE platform_manager.account_refresh_work
    DROP CONSTRAINT account_refresh_work_component_check,
    ADD CHECK (component IN ('users','license','amostart','calls','amo_market','pipelines'));

CREATE TABLE platform_manager.account_pipeline_reports (
    account_id UUID NOT NULL REFERENCES platform_lifecycle.accounts(id),
    period_from DATE NOT NULL,
    period_to DATE NOT NULL CHECK (period_to >= period_from AND period_to - period_from <= 365),
    job_id UUID NOT NULL UNIQUE,
    observed_at TIMESTAMPTZ,
    report JSONB,
    PRIMARY KEY (account_id, period_from, period_to),
    CHECK ((report IS NULL) = (observed_at IS NULL))
);
GRANT SELECT, INSERT, UPDATE ON platform_manager.account_pipeline_reports TO platform_jobs;
