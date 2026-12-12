CREATE INDEX activation_phone_episodes ON platform_manager.installation_contacts(phone,episode_id);

-- Partner IDs belong to the BFF, never to the employee command namespace.
CREATE TABLE platform_manager.partner_extensions (
    key uuid PRIMARY KEY,
    request_id uuid NOT NULL,
    partner_id uuid NOT NULL,
    episode_id uuid NOT NULL REFERENCES platform_lifecycle.episodes(id),
    account_id uuid NOT NULL,
    product_id uuid NOT NULL,
    action text NOT NULL CHECK (action IN ('trial','purchase')),
    price_rub bigint NOT NULL CHECK ((action='trial' AND price_rub=0) OR (action='purchase' AND price_rub>0)),
    approved boolean NOT NULL,
    period bigint NOT NULL CHECK (period>=0),
    version bigint NOT NULL CHECK (version>period),
    before_until timestamptz,
    valid_until timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    FOREIGN KEY (account_id,product_id) REFERENCES platform_lifecycle.account_products(account_id,product_id),
    UNIQUE (account_id,product_id,version),
    UNIQUE (account_id,product_id,period,action)
);
GRANT SELECT, INSERT ON platform_manager.partner_extensions TO platform_jobs;

CREATE TABLE platform_manager.partner_admin_reads (
    request_id uuid NOT NULL,
    partner_id uuid NOT NULL,
    account_id uuid NOT NULL REFERENCES platform_lifecycle.accounts(id),
    roster_evidence_id uuid NOT NULL,
    admin_count integer NOT NULL CHECK (admin_count>0),
    recorded_at timestamptz NOT NULL DEFAULT statement_timestamp()
);
GRANT INSERT ON platform_manager.partner_admin_reads TO platform_jobs;
