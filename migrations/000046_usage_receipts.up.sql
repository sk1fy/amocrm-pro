-- Every accepted caller ID identifies one immutable request, even when a
-- different ID had already recorded this feature on the same UTC day.
CREATE TABLE widget_usage_receipts (
    request_id UUID PRIMARY KEY,
    event_id UUID NOT NULL REFERENCES widget_feature_usage(event_id) ON DELETE CASCADE,
    authorization_sequence BIGINT NOT NULL CHECK (authorization_sequence > 0),
    applied_at_utc TEXT NOT NULL CHECK (length(applied_at_utc) BETWEEN 20 AND 30)
);
CREATE INDEX widget_usage_receipts_event_idx ON widget_usage_receipts(event_id);
