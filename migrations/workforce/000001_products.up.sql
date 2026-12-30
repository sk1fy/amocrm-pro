-- One versioned aggregate per product. A schedule publication and a complete
-- set of routing rules must each be visible atomically to queue readers.
CREATE TABLE workforce_products (
    account_id bigint NOT NULL CHECK (account_id > 0),
    product text NOT NULL CHECK (product IN ('rkrs_work_schedule','rkrs_lead_distribution')),
    scope jsonb NOT NULL CHECK (jsonb_typeof(scope)='object'),
    timezone text NOT NULL,
    version bigint NOT NULL DEFAULT 0,
    config jsonb NOT NULL CHECK (jsonb_typeof(config)='object'),
    draft jsonb,
    enabled_at jsonb NOT NULL DEFAULT '{}',
    directory jsonb NOT NULL,
    refreshed_at timestamptz NOT NULL DEFAULT now(),
    linked_scope jsonb,
    linked_until timestamptz,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id,product)
);
-- Only metadata and hash are needed to deduplicate the command. The audit
-- never includes personal data from the calendar or the browser token.
CREATE TABLE workforce_commands (
    account_id bigint NOT NULL,
    installation_id uuid NOT NULL,
    generation bigint NOT NULL,
    product text NOT NULL,
    command_id uuid NOT NULL,
    actor_id bigint NOT NULL,
    action text NOT NULL,
    fingerprint bytea NOT NULL,
    version bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY(account_id,installation_id,generation,command_id)
);
CREATE INDEX workforce_commands_age ON workforce_commands(created_at);
CREATE TABLE workforce_publications (
    account_id bigint NOT NULL,
    installation_id uuid NOT NULL,
    generation bigint NOT NULL,
    version bigint NOT NULL,
    author_id bigint NOT NULL,
    published_at timestamptz NOT NULL DEFAULT now(),
    config jsonb NOT NULL,
    PRIMARY KEY(account_id,installation_id,generation,version)
);
CREATE INDEX workforce_publications_age ON workforce_publications(published_at);
