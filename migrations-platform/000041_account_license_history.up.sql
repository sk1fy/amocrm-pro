CREATE TABLE platform_manager.account_license_history (
    id uuid PRIMARY KEY,
    account_id uuid NOT NULL REFERENCES platform_lifecycle.accounts(id),
    source text NOT NULL CHECK (source IN ('amoSTART', 'widget')),
    previous_until timestamptz NOT NULL,
    license_until timestamptz NOT NULL,
    observed_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    paid_at timestamptz,
    duration_months integer CHECK (duration_months > 0),
    renewal_channel text NOT NULL CHECK (renewal_channel IN ('direct', 'partner', 'unknown')),
    CHECK (previous_until <> license_until)
);

CREATE INDEX account_license_history_order
    ON platform_manager.account_license_history (account_id, recorded_at DESC, id DESC);

GRANT SELECT, INSERT ON platform_manager.account_license_history TO platform_jobs;

ALTER TABLE platform_manager.account_amostart_licenses
    ADD COLUMN history_until timestamptz,
    ADD COLUMN history_widget_at timestamptz;

UPDATE platform_manager.account_amostart_licenses SET history_until=license_until;
