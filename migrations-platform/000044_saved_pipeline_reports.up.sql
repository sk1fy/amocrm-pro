ALTER TABLE platform_manager.commands
    DROP CONSTRAINT commands_target_shape,
    ADD CONSTRAINT commands_target_shape CHECK (
        (kind='installation.review' AND episode_id IS NOT NULL AND expected_version IS NOT NULL
            AND num_nonnulls(account_id,product_id,resource_id)=0)
        OR (kind IN ('account.refresh','pipeline_report.delete') AND account_id IS NOT NULL AND num_nonnulls(episode_id,expected_version,product_id,resource_id)=0)
        OR (kind IN ('account.subscription','account.profile','account.portrait','account.portrait_audit_date')
            AND account_id IS NOT NULL AND expected_version IS NOT NULL AND num_nonnulls(episode_id,product_id,resource_id)=0)
        OR (kind='account.renewal' AND num_nonnulls(account_id,product_id,expected_version)=3 AND num_nonnulls(episode_id,resource_id)=0)
        OR (kind IN ('portrait.template','installation.deal_settings.set','amo_market.settings') AND expected_version IS NOT NULL AND num_nonnulls(episode_id,account_id,product_id,resource_id)=0)
        OR (kind='portrait.niche.create' AND num_nonnulls(episode_id,account_id,product_id,resource_id,expected_version)=0)
        OR (kind IN ('portrait.niche.update','portrait.niche.delete','portrait.niche.merge')
            AND resource_id IS NOT NULL AND expected_version IS NOT NULL AND num_nonnulls(episode_id,account_id,product_id)=0)
        OR (kind='product.create' AND resource_id IS NOT NULL AND num_nonnulls(episode_id,account_id,product_id,expected_version)=0)
        OR (kind IN ('product.update','product.company_workflow.set') AND product_id IS NOT NULL AND expected_version IS NOT NULL
            AND num_nonnulls(episode_id,account_id,resource_id)=0));

ALTER TABLE platform_manager.account_pipeline_reports ADD COLUMN published_job_id uuid;
UPDATE platform_manager.account_pipeline_reports SET published_job_id=job_id WHERE report IS NOT NULL;
CREATE INDEX account_pipeline_reports_saved_idx
    ON platform_manager.account_pipeline_reports (account_id, observed_at DESC, published_job_id DESC)
    WHERE report IS NOT NULL;

CREATE FUNCTION platform_manager.set_pipeline_report_revision() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.published_job_id := CASE WHEN NEW.report IS NOT NULL THEN NEW.job_id END;
    RETURN NEW;
END;
$$;
CREATE TRIGGER pipeline_report_revision
    BEFORE INSERT OR UPDATE OF report ON platform_manager.account_pipeline_reports
    FOR EACH ROW EXECUTE FUNCTION platform_manager.set_pipeline_report_revision();

CREATE TABLE platform_manager.pipeline_report_deletions (
    command_id uuid PRIMARY KEY REFERENCES platform_manager.commands(id),
    actor_id uuid NOT NULL,
    account_id uuid NOT NULL REFERENCES platform_lifecycle.accounts(id),
    period_from date NOT NULL,
    period_to date NOT NULL,
    published_job_id uuid NOT NULL,
    deleted_at timestamptz NOT NULL DEFAULT statement_timestamp()
);
GRANT INSERT ON platform_manager.pipeline_report_deletions TO platform_jobs;
