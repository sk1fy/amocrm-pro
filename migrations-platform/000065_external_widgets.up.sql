CREATE SCHEMA platform_external;
REVOKE ALL ON SCHEMA platform_external FROM PUBLIC;
GRANT USAGE ON SCHEMA platform_external TO platform_jobs;

CREATE TABLE platform_external.receipts (
    product_id uuid NOT NULL REFERENCES platform_lifecycle.products(id),
    event_id uuid NOT NULL,
    digest bytea NOT NULL CHECK (octet_length(digest)=32),
    kind text NOT NULL CHECK (kind IN ('activation.started','installation.observed','account','users','license','widgets','usage','source_error')),
    received_at timestamptz NOT NULL,
    result text NOT NULL CHECK (result IN ('accepted','stale')),
    PRIMARY KEY(product_id,event_id)
);
CREATE INDEX external_receipt_time ON platform_external.receipts(product_id,received_at DESC);

-- One external identity and one stable queue row per product and amoCRM account.
CREATE TABLE platform_external.accounts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    installation_id uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    product_id uuid NOT NULL REFERENCES platform_lifecycle.products(id),
    amo_account_id bigint NOT NULL CHECK (amo_account_id>0),
    domain text NOT NULL,
    installed_at timestamptz,
    installed_observed_at timestamptz,
    last_installed_at timestamptz,
    mode text CHECK (mode IN ('new','existing')),
    widget_version text,
    version_at timestamptz,
    last_received_at timestamptz NOT NULL,
    reviewed_by uuid,
    reviewed_at timestamptz,
    version bigint NOT NULL DEFAULT 1 CHECK (version>0),
    UNIQUE(product_id,amo_account_id),
    CHECK (num_nonnulls(installed_at,installed_observed_at,last_installed_at,mode) IN (0,4)),
    CHECK ((reviewed_by IS NULL)=(reviewed_at IS NULL)),
    CHECK (installed_at IS NOT NULL OR reviewed_by IS NULL)
);
CREATE INDEX external_queue ON platform_external.accounts((reviewed_by IS NULL),installed_at DESC,installation_id);
CREATE INDEX external_domain ON platform_external.accounts(domain);

-- Managed by the data owner, never by the receiver. Prevent resurrection after erasure.
CREATE TABLE platform_external.suppressed (
    product_id uuid NOT NULL REFERENCES platform_lifecycle.products(id),
    amo_account_id bigint NOT NULL,
    PRIMARY KEY(product_id,amo_account_id)
);
CREATE TABLE platform_external.attempts (
    id uuid PRIMARY KEY,
    external_id uuid NOT NULL REFERENCES platform_external.accounts(id) ON DELETE CASCADE,
    amo_user_id bigint NOT NULL CHECK (amo_user_id>0),
    consent_version text NOT NULL,
    first_at timestamptz NOT NULL,
    started_at timestamptz,
    started_observed_at timestamptz,
    installed_at timestamptz,
    mode text CHECK (mode IN ('new','existing')),
    name text,
    phone text CHECK (phone ~ '^[+]7[0-9]{10}$'),
    expired boolean NOT NULL DEFAULT false,
    UNIQUE(external_id,id),
    CHECK ((installed_at IS NULL)=(mode IS NULL)),
    CHECK ((phone IS NULL)=(name IS NULL) AND (NOT expired OR phone IS NULL))
);
CREATE INDEX external_deadline ON platform_external.attempts(first_at) WHERE installed_at IS NULL AND NOT expired;
CREATE INDEX external_contact ON platform_external.attempts(external_id,installed_at,started_at);
CREATE INDEX external_phone ON platform_external.attempts(phone) WHERE phone IS NOT NULL;
CREATE INDEX external_start ON platform_external.attempts(started_at) WHERE started_at IS NOT NULL;

-- The first completed attempt with a contact owns it, even if receipts tie.
ALTER TABLE platform_external.accounts
    ADD COLUMN contact_attempt_id uuid,
    ADD CHECK (contact_attempt_id IS NULL OR installed_at IS NOT NULL),
    ADD FOREIGN KEY (id,contact_attempt_id) REFERENCES platform_external.attempts(external_id,id);

-- At most one immutable, bounded JSON snapshot for each component and slot.
-- A null attempt_id denotes the published projection. Errors, partial snapshots
-- and individual licence fields have independent clocks.
CREATE TABLE platform_external.observations (
    external_id uuid NOT NULL REFERENCES platform_external.accounts(id) ON DELETE CASCADE,
    attempt_id uuid,
    component text NOT NULL CHECK (component IN ('account','users','widgets','license')),
    slot text NOT NULL CHECK (slot IN ('full','partial','error','tariff_id','tariffName','pay_type','trial_end','paid_till')),
    observed_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    event_id uuid NOT NULL,
    value jsonb NOT NULL,
    FOREIGN KEY (external_id,attempt_id) REFERENCES platform_external.attempts(external_id,id) ON DELETE CASCADE,
    UNIQUE NULLS NOT DISTINCT (external_id,attempt_id,component,slot)
);
CREATE INDEX external_pending_observations ON platform_external.observations(attempt_id) WHERE attempt_id IS NOT NULL;
CREATE TABLE platform_external.usage_days (
    external_id uuid NOT NULL REFERENCES platform_external.accounts(id) ON DELETE CASCADE,
    attempt_id uuid,
    day date NOT NULL,
    FOREIGN KEY (external_id,attempt_id) REFERENCES platform_external.attempts(external_id,id) ON DELETE CASCADE,
    UNIQUE NULLS NOT DISTINCT (external_id,attempt_id,day)
);
CREATE INDEX external_pending_usage ON platform_external.usage_days(attempt_id) WHERE attempt_id IS NOT NULL;
CREATE TABLE platform_external.history (
    id uuid PRIMARY KEY,
    external_id uuid NOT NULL REFERENCES platform_external.accounts(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('activation.started','installation.observed','account','users','license','widgets','usage','source_error','reviewed','returned','recovered')),
    component text,
    observed_at timestamptz,
    received_at timestamptz NOT NULL,
    actor_id uuid
);
CREATE INDEX external_history ON platform_external.history(external_id,received_at DESC,id DESC);
CREATE TABLE platform_external.reviews (
    id uuid PRIMARY KEY,
    subject_id uuid NOT NULL,
    idempotency_key uuid NOT NULL,
    installation_id uuid NOT NULL REFERENCES platform_external.accounts(installation_id) ON DELETE CASCADE,
    expected_version bigint NOT NULL,
    reviewed boolean NOT NULL,
    status integer NOT NULL CHECK (status IN (200,409)),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    response jsonb NOT NULL,
    UNIQUE(subject_id,idempotency_key)
);
-- Serialise admission on the first write of each new paginated snapshot.
CREATE TABLE platform_external.admission (id boolean PRIMARY KEY CHECK(id), marker boolean NOT NULL);
INSERT INTO platform_external.admission VALUES(true,false);
GRANT SELECT,UPDATE ON platform_external.admission TO platform_jobs;
CREATE TABLE platform_external.snapshots (
    id uuid PRIMARY KEY,
    subject_id uuid NOT NULL,
    grants_version bigint NOT NULL,
    query_hash bytea NOT NULL,
    scope_hash bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    metadata jsonb NOT NULL
);
CREATE INDEX external_snapshot_expiry ON platform_external.snapshots(expires_at);
CREATE TABLE platform_external.snapshot_items (
    snapshot_id uuid NOT NULL REFERENCES platform_external.snapshots(id) ON DELETE CASCADE,
    ordinal integer NOT NULL CHECK (ordinal BETWEEN 1 AND 40000),
    item jsonb NOT NULL,
    PRIMARY KEY(snapshot_id,ordinal)
);
GRANT SELECT ON platform_external.suppressed TO platform_jobs;
GRANT SELECT,INSERT,UPDATE ON platform_external.accounts,platform_external.receipts,platform_external.attempts TO platform_jobs;
GRANT SELECT,INSERT ON platform_external.history,platform_external.reviews TO platform_jobs;
GRANT SELECT,INSERT,UPDATE,DELETE ON platform_external.observations TO platform_jobs;
GRANT SELECT,INSERT,DELETE ON platform_external.usage_days,platform_external.snapshots,platform_external.snapshot_items TO platform_jobs;

-- Verification uses independent, current Core evidence, and is recomputed on every read.
CREATE VIEW platform_external.directory AS
SELECT a.id AS external_id,a.installation_id,a.product_id,p.display_name AS product_name,a.amo_account_id,a.domain,
       a.installed_at,a.installed_observed_at,a.last_installed_at,a.mode,a.widget_version,a.last_received_at,
       a.reviewed_by,a.reviewed_at,a.version,t.name,t.phone,t.started_at,t.started_observed_at,t.first_at,
       CASE WHEN v.account_id IS NULL THEN 'unlinked'
            WHEN i.current_domain IS NOT NULL AND i.current_domain<>a.domain THEN 'conflict'
            WHEN i.current_domain=a.domain AND market.active AND market.observed_at>=statement_timestamp()-interval '24 hours'
                AND a.installed_at IS NOT NULL THEN 'verified'
            ELSE 'matched' END AS link_state, v.account_id AS candidate_id,
       CASE WHEN char_length(profile.value->>'name')>512 THEN left(profile.value->>'name',511)||'…'
            ELSE profile.value->>'name' END AS account_name,profile.value->>'timezone' AS timezone,
       fee.value #>> '{}' AS tariff_name,
       CASE WHEN pay.value #>> '{}'='trial'
          THEN (ending.value #>> '{}')::bigint END AS trial_end,
       (roster.value->>'active_count')::integer AS users_active,
       (SELECT count(*)::integer FROM platform_external.usage_days d WHERE d.external_id=a.id AND d.attempt_id IS NULL) AS usage_days
FROM platform_external.accounts a
JOIN platform_lifecycle.products p ON p.id=a.product_id AND p.line='FREE' AND p.code='sona_a5x'
LEFT JOIN LATERAL (
    SELECT started_at,started_observed_at,first_at,name,phone
    FROM platform_external.attempts t
    WHERE t.external_id=a.id AND ((t.id=a.contact_attempt_id AND t.installed_at IS NOT NULL)
        OR (a.installed_at IS NULL AND t.started_at IS NOT NULL AND NOT t.expired
             AND t.first_at>statement_timestamp()-interval '24 hours'))
    ORDER BY t.started_at,t.id LIMIT 1
) t ON true
LEFT JOIN platform_manager.visible_accounts v ON v.amo_account_id=a.amo_account_id
LEFT JOIN platform_manager.observed_account_identities i USING (account_id)
LEFT JOIN platform_manager.amo_market_facts market ON market.account_id=v.account_id AND market.code=p.code
LEFT JOIN platform_external.observations profile ON profile.external_id=a.id AND profile.attempt_id IS NULL AND profile.component='account' AND profile.slot='full'
LEFT JOIN platform_external.observations roster ON roster.external_id=a.id AND roster.attempt_id IS NULL AND roster.component='users' AND roster.slot='full'
LEFT JOIN platform_external.observations fee ON fee.external_id=a.id AND fee.attempt_id IS NULL AND fee.slot='tariffName'
LEFT JOIN platform_external.observations pay ON pay.external_id=a.id AND pay.attempt_id IS NULL AND pay.slot='pay_type'
LEFT JOIN platform_external.observations ending ON ending.external_id=a.id AND ending.attempt_id IS NULL AND ending.slot='trial_end'
WHERE (a.installed_at IS NOT NULL OR t.started_at IS NOT NULL)
  AND NOT EXISTS (SELECT FROM platform_external.suppressed s WHERE s.product_id=a.product_id AND s.amo_account_id=a.amo_account_id);
GRANT SELECT ON platform_external.directory TO platform_jobs;
