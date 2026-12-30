-- Short-lived one-use delegation between the verified browser endpoint
-- and the worker. Do not persist browser JWTs or OAuth material here.
CREATE TABLE workforce_grants (
    id uuid PRIMARY KEY,
    account_id bigint NOT NULL,
    installation_id uuid NOT NULL,
    integration_id uuid NOT NULL,
    generation bigint NOT NULL,
    authorization_sequence bigint NOT NULL,
    user_id bigint NOT NULL CHECK (user_id>0),
    owner_id uuid NOT NULL,
    product_code text NOT NULL CHECK (product_code IN ('rkrs_work_schedule','rkrs_lead_distribution')),
    action text NOT NULL CHECK (action IN ('bootstrap','users','pipelines','references','config','draft','publish')),
    expires_at timestamptz NOT NULL,
    FOREIGN KEY (installation_id,integration_id,account_id) REFERENCES installations(id,integration_id,account_id) ON DELETE CASCADE
);
CREATE INDEX workforce_grants_expire ON workforce_grants(expires_at);
