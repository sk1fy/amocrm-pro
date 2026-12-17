CREATE TABLE platform_lifecycle_diagnostic_ledger (
    event_id UUID PRIMARY KEY,
    installation_id UUID NOT NULL REFERENCES platform_lifecycle_cursors(installation_id),
    check_id UUID,
    kind TEXT NOT NULL CHECK (kind IN (
        'disconnect_received', 'disconnect_review', 'disconnect_access_retained',
        'disconnect_oauth_revoked', 'disconnect_superseded'
    )),
    reason TEXT CHECK (reason IS NULL OR char_length(reason) <= 200),
    body BYTEA NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 8192),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (installation_id, kind, check_id)
);
