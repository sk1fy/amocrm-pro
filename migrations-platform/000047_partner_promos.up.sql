CREATE TABLE platform_manager.partner_plans (
    partner_id uuid PRIMARY KEY,
    revision timestamptz NOT NULL,
    pro_until timestamptz
);
GRANT SELECT,INSERT,UPDATE(revision,pro_until) ON platform_manager.partner_plans TO platform_jobs;

CREATE TABLE platform_manager.partner_promos (
    code text PRIMARY KEY CHECK (code ~ '^[A-Z0-9-]{3,20}$'),
    partner_id uuid NOT NULL REFERENCES platform_manager.partner_plans(partner_id),
    enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT statement_timestamp()
);
CREATE INDEX partner_promo_owner ON platform_manager.partner_promos(partner_id);
GRANT SELECT,INSERT,UPDATE(enabled) ON platform_manager.partner_promos TO platform_jobs;

CREATE TABLE platform_manager.partner_redemptions (
    account_id uuid NOT NULL,
    product_id uuid NOT NULL,
    episode_id uuid NOT NULL UNIQUE REFERENCES platform_manager.installation_contacts(episode_id),
    code text NOT NULL REFERENCES platform_manager.partner_promos(code),
    new_client boolean NOT NULL,
    valid_until timestamptz NOT NULL,
    version bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY(account_id, product_id),
    FOREIGN KEY(account_id,product_id) REFERENCES platform_lifecycle.account_products(account_id,product_id)
);
CREATE INDEX partner_redemption_code ON platform_manager.partner_redemptions(code,account_id);
GRANT SELECT,INSERT ON platform_manager.partner_redemptions TO platform_jobs;
CREATE UNIQUE INDEX partner_new_client ON platform_manager.partner_redemptions(account_id) WHERE new_client;
