-- Only the most recent unactivated scope per employee. No contact data.
CREATE TABLE widget_activation_reads (
    installation_id UUID NOT NULL REFERENCES installations(id) ON DELETE CASCADE,
    user_id BIGINT NOT NULL CHECK (user_id > 0),
    generation BIGINT NOT NULL CHECK (generation > 0),
    authorization_sequence BIGINT NOT NULL CHECK (authorization_sequence >= generation),
    observed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (installation_id, user_id)
);
