ALTER TABLE platform_manager.commands
    DROP CONSTRAINT commands_target_shape,
    ADD CONSTRAINT commands_target_shape CHECK (
        (kind='installation.review' AND episode_id IS NOT NULL AND expected_version IS NOT NULL
            AND num_nonnulls(account_id,product_id,resource_id)=0)
        OR (kind='account.refresh' AND account_id IS NOT NULL AND num_nonnulls(episode_id,expected_version,product_id,resource_id)=0)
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

ALTER TABLE platform_manager.account_refresh_slots
    DROP CONSTRAINT account_refresh_slots_component_check,
    ADD CHECK (component IN ('users','license','installations','amostart','calls','amo_market'));
ALTER TABLE platform_manager.account_refresh_work
    DROP CONSTRAINT account_refresh_work_component_check,
    ADD CHECK (component IN ('users','license','amostart','calls','amo_market'));

CREATE TABLE platform_manager.amo_market_settings (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    enabled boolean NOT NULL DEFAULT false,
    version bigint NOT NULL DEFAULT 1 CHECK (version BETWEEN 1 AND 9007199254740991)
);
INSERT INTO platform_manager.amo_market_settings DEFAULT VALUES;
CREATE TABLE platform_manager.amo_market_settings_history (
    version bigint PRIMARY KEY,
    enabled boolean NOT NULL,
    command_id uuid NOT NULL UNIQUE REFERENCES platform_manager.commands(id),
    actor_id uuid NOT NULL,
    changed_at timestamptz NOT NULL DEFAULT statement_timestamp()
);

CREATE TABLE platform_manager.amo_market_facts (
    account_id uuid NOT NULL REFERENCES platform_lifecycle.accounts(id),
    code text NOT NULL,
    name text NOT NULL,
    category text,
    mark text NOT NULL,
    active boolean NOT NULL,
    first_seen_at timestamptz NOT NULL,
    observed_at timestamptz NOT NULL,
    source_epoch text NOT NULL,
    PRIMARY KEY (account_id, code),
    CHECK (first_seen_at <= observed_at)
);

CREATE SEQUENCE platform_manager.amo_market_snapshot_position;
CREATE TABLE platform_manager.amo_market_outbox (
    account_id uuid PRIMARY KEY REFERENCES platform_lifecycle.accounts(id),
    position bigint NOT NULL UNIQUE CHECK (position > 0),
    observed_at timestamptz NOT NULL,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object')
);
GRANT SELECT, UPDATE ON platform_manager.amo_market_settings TO platform_jobs;
GRANT SELECT, INSERT ON platform_manager.amo_market_settings_history TO platform_jobs;
GRANT SELECT, INSERT, UPDATE ON platform_manager.amo_market_facts, platform_manager.amo_market_outbox TO platform_jobs;
GRANT USAGE ON SEQUENCE platform_manager.amo_market_snapshot_position TO platform_jobs;
