ALTER TABLE oauth_credentials
    ADD COLUMN refresh_retry_after TIMESTAMPTZ,
    ADD COLUMN refresh_uncertain BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN last_failure_operation TEXT,
    ADD COLUMN last_failure_category TEXT,
    ADD COLUMN last_failure_status INTEGER,
    ADD COLUMN last_failure_token_version BIGINT,
    ADD COLUMN last_failure_at TIMESTAMPTZ,
    ADD CONSTRAINT oauth_credentials_refresh_failure_operation
        CHECK (last_failure_operation IS NULL OR last_failure_operation IN ('account', 'refresh', 'exchange')),
    ADD CONSTRAINT oauth_credentials_refresh_failure_category
        CHECK (last_failure_category IS NULL OR last_failure_category IN (
            'invalid_grant', 'invalid_client', 'invalid_request',
            'ambiguous_unauthorized', 'ambiguous_response',
            'unauthorized', 'forbidden', 'rate_limited', 'temporary',
            'network', 'deadline', 'canceled'
        )),
    ADD CONSTRAINT oauth_credentials_refresh_failure_status
        CHECK (last_failure_status IS NULL OR last_failure_status BETWEEN 100 AND 599),
    ADD CONSTRAINT oauth_credentials_refresh_failure_version
        CHECK (last_failure_token_version IS NULL OR last_failure_token_version > 0),
    ADD CONSTRAINT oauth_credentials_refresh_failure_complete
        CHECK ((last_failure_at IS NULL) = (last_failure_operation IS NULL)
            AND (last_failure_at IS NULL) = (last_failure_category IS NULL))
