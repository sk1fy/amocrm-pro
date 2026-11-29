ALTER TABLE platform_manager.account_refresh_slots
    DROP CONSTRAINT account_refresh_slots_component_check,
    ADD CHECK (component IN ('users','license','installations','amostart','calls'));
ALTER TABLE platform_manager.account_refresh_work
    DROP CONSTRAINT account_refresh_work_component_check,
    ADD CHECK (component IN ('users','license','amostart','calls'));

CREATE TABLE platform_manager.account_call_reports (
    account_id uuid PRIMARY KEY REFERENCES platform_lifecycle.accounts(id),
    observed_at timestamptz NOT NULL,
    saved_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    time_zone text NOT NULL CHECK (char_length(time_zone) BETWEEN 1 AND 128),
    months jsonb NOT NULL CHECK (jsonb_typeof(months) = 'array' AND jsonb_array_length(months) = 3)
);
GRANT SELECT, INSERT, UPDATE ON platform_manager.account_call_reports TO platform_jobs;
