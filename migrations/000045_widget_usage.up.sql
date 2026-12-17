CREATE TABLE widget_feature_usage (
    event_id UUID PRIMARY KEY,
    installation_id UUID NOT NULL REFERENCES installations(id) ON DELETE RESTRICT,
    integration_id UUID NOT NULL REFERENCES integrations(id) ON DELETE RESTRICT,
    account_id BIGINT NOT NULL CHECK (account_id > 0),
    generation BIGINT NOT NULL CHECK (generation > 0),
    authorization_sequence BIGINT NOT NULL CHECK (authorization_sequence >= generation),
    activity_date DATE GENERATED ALWAYS AS ((applied_at AT TIME ZONE 'UTC')::date) STORED,
    product_code TEXT NOT NULL CHECK (product_code IN ('rkrs_compact_fields','rkrs_client_avatar')),
    feature TEXT NOT NULL CHECK (feature IN ('compact_fields_applied','client_avatar_applied')),
    applied_at TIMESTAMPTZ NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    body BYTEA NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 8192),
    delivered_at TIMESTAMPTZ,
    UNIQUE (installation_id, generation, product_code, feature, activity_date),
    CHECK ((product_code='rkrs_compact_fields') = (feature='compact_fields_applied')),
    CHECK ((product_code='rkrs_client_avatar') = (feature='client_avatar_applied'))
);
CREATE INDEX widget_feature_usage_installation_idx ON widget_feature_usage(installation_id, applied_at DESC);
CREATE INDEX widget_feature_usage_undelivered_idx ON widget_feature_usage(observed_at) WHERE delivered_at IS NULL;
