CREATE TABLE platform_lifecycle.diagnostics (
    event_id UUID PRIMARY KEY,
    installation_id UUID NOT NULL REFERENCES platform_lifecycle.cursors(installation_id),
    integration_id UUID NOT NULL,
    amo_account_id BIGINT NOT NULL CHECK (amo_account_id > 0),
    product_id UUID NOT NULL,
    generation BIGINT NOT NULL CHECK (generation > 0),
    authorization_sequence BIGINT CHECK (authorization_sequence BETWEEN 1 AND 9007199254740991),
    kind TEXT NOT NULL CHECK (kind IN (
        'disconnect_received', 'disconnect_review', 'disconnect_access_retained',
        'disconnect_oauth_revoked', 'disconnect_superseded'
    )),
    occurred_at TIMESTAMPTZ NOT NULL,
    received_at TIMESTAMPTZ,
    check_id UUID,
    hook_reason TEXT CHECK (hook_reason IS NULL OR hook_reason IN (
        'integration_uninstalled', 'last_admin_user_access_revoked', 'unknown', 'missing'
    )),
    reason TEXT CHECK (reason IS NULL OR char_length(reason) <= 200),
    body BYTEA NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 8192),
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (received_at IS NULL OR occurred_at >= received_at)
);
CREATE UNIQUE INDEX diagnostics_natural_identity
    ON platform_lifecycle.diagnostics(installation_id, kind, check_id)
    WHERE check_id IS NOT NULL;
CREATE INDEX diagnostics_installation ON platform_lifecycle.diagnostics(installation_id, generation, occurred_at DESC);

ALTER TABLE platform_manager.snapshot_items
    ADD COLUMN last_connected_at TIMESTAMPTZ NOT NULL DEFAULT transaction_timestamp();

CREATE VIEW platform_manager.lifecycle_business_events AS
SELECT source,id,kind,occurred_at,recorded_at,account_id,product_id,episode_id
FROM platform_manager.business_events
UNION ALL
SELECT 'diagnostic', d.event_id, d.kind, d.occurred_at, d.applied_at,
       a.id, d.product_id, ep.id
FROM platform_lifecycle.diagnostics d
JOIN platform_lifecycle.accounts a ON a.amo_account_id=d.amo_account_id
JOIN platform_lifecycle.account_products pair
  ON pair.installation_id=d.installation_id AND pair.account_id=a.id AND pair.product_id=d.product_id
    AND pair.integration_id=d.integration_id
LEFT JOIN platform_lifecycle.episodes ep
  ON ep.installation_id=d.installation_id AND ep.generation=d.generation;

ALTER TABLE platform_manager.feed_snapshot_items
    DROP CONSTRAINT feed_snapshot_items_source_check;
ALTER TABLE platform_manager.feed_snapshot_items
    ADD CONSTRAINT feed_snapshot_items_source_check
    CHECK (source IN ('lifecycle','review','account','diagnostic'));

GRANT SELECT ON platform_manager.lifecycle_business_events TO platform_jobs;
GRANT SELECT, INSERT ON platform_lifecycle.diagnostics TO platform_jobs;

-- Only the exact, already applied revision may affect the current projection.
-- Older senders without a revision are accepted for the first authorization only.
CREATE VIEW platform_lifecycle.current_disconnect AS
SELECT d.event_id,d.installation_id,d.integration_id,d.amo_account_id,d.product_id,
       d.generation,d.kind,d.occurred_at,d.received_at,d.check_id,d.hook_reason,d.reason,d.applied_at
FROM platform_lifecycle.diagnostics d
JOIN platform_lifecycle.account_products pair ON pair.installation_id=d.installation_id
    AND pair.integration_id=d.integration_id AND pair.product_id=d.product_id
JOIN platform_lifecycle.accounts a ON a.id=pair.account_id AND a.amo_account_id=d.amo_account_id
JOIN platform_lifecycle.episodes ep ON ep.installation_id=d.installation_id AND ep.generation=d.generation
JOIN platform_lifecycle.cursors c ON c.installation_id=d.installation_id
WHERE c.generation=d.generation AND ep.closed_at IS NULL
  AND (d.authorization_sequence=c.authorization_sequence
       OR (d.authorization_sequence IS NULL AND COALESCE(d.received_at,d.occurred_at)>=ep.opened_at
           AND EXISTS (SELECT FROM platform_lifecycle.inbox i
               JOIN platform_lifecycle.history h ON h.event_id=i.event_id AND h.episode_id=ep.id
               WHERE i.installation_id=d.installation_id AND i.sequence=c.authorization_sequence
                 AND h.kind IN ('installed','reinstalled'))));
GRANT SELECT ON platform_lifecycle.current_disconnect TO platform_jobs;
