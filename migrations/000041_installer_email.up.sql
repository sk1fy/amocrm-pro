CREATE TABLE platform_installer_email_sync (
    installation_id uuid NOT NULL REFERENCES installations(id) ON DELETE CASCADE,
    generation bigint NOT NULL CHECK (generation>0),
    retry_at timestamptz NOT NULL,
    delivered boolean NOT NULL DEFAULT false,
    PRIMARY KEY (installation_id,generation)
);
