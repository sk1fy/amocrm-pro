CREATE TABLE platform_lifecycle.widget_usage_events (
    event_id UUID PRIMARY KEY,
    account_id UUID NOT NULL REFERENCES platform_lifecycle.accounts(id),
    product_id UUID NOT NULL REFERENCES platform_lifecycle.products(id),
    installation_id UUID NOT NULL,
    generation BIGINT NOT NULL CHECK (generation > 0),
    authorization_sequence BIGINT NOT NULL CHECK (authorization_sequence >= generation),
    activity_date DATE GENERATED ALWAYS AS ((applied_at AT TIME ZONE 'UTC')::date) STORED,
    product_code TEXT NOT NULL CHECK (product_code IN ('rkrs_compact_fields','rkrs_client_avatar')),
    feature TEXT NOT NULL CHECK (feature IN ('compact_fields_applied','client_avatar_applied')),
    applied_at TIMESTAMPTZ NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL,
    source TEXT NOT NULL CHECK (source='widget'),
    body BYTEA NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 8192),
    received_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (installation_id, generation, product_code, feature, activity_date),
    CHECK ((product_code='rkrs_compact_fields') = (feature='compact_fields_applied')),
    CHECK ((product_code='rkrs_client_avatar') = (feature='client_avatar_applied'))
);
CREATE INDEX widget_usage_events_account_idx ON platform_lifecycle.widget_usage_events(account_id, product_code, applied_at DESC);
GRANT SELECT, INSERT ON platform_lifecycle.widget_usage_events TO platform_jobs;

CREATE TABLE platform_manager.sales_offers (
    id UUID PRIMARY KEY,
    account_id UUID NOT NULL REFERENCES platform_lifecycle.accounts(id),
    product_id UUID NOT NULL REFERENCES platform_lifecycle.products(id),
    offer_kind TEXT NOT NULL CHECK (offer_kind IN ('widget','TOP','PRO')),
    basis TEXT NOT NULL CHECK (char_length(basis) BETWEEN 1 AND 200),
    source TEXT NOT NULL CHECK (char_length(source) BETWEEN 1 AND 200),
    observed_at TIMESTAMPTZ NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('confirmed','declined')),
    actor_id UUID NOT NULL,
    reason TEXT NOT NULL CHECK (char_length(reason) BETWEEN 1 AND 1000),
    decided_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX sales_offers_account_idx ON platform_manager.sales_offers(account_id, decided_at DESC);
GRANT SELECT, INSERT, UPDATE ON platform_manager.sales_offers TO platform_jobs;
