CREATE OR REPLACE VIEW platform_lifecycle.current_disconnect AS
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
