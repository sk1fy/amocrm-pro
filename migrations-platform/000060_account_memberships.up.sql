-- approved_pairs is unique per product and amo account. Check membership
-- on the complete key so installations sharing an integration do not fan out.
CREATE OR REPLACE VIEW platform_manager.account_memberships AS
SELECT pair.account_id, a.amo_account_id, pair.product_id, pair.installation_id, pair.integration_id,
       live.generation, live.authorization_sequence, live.effective_authorization,
       ep.id IS NOT NULL AS current
FROM platform_lifecycle.account_products pair
JOIN platform_lifecycle.accounts a ON a.id = pair.account_id
JOIN platform_lifecycle.cursors live ON live.installation_id = pair.installation_id
LEFT JOIN platform_lifecycle.episodes ep ON ep.installation_id = pair.installation_id
    AND ep.generation = live.generation AND ep.closed_at IS NULL
WHERE EXISTS (
    SELECT FROM platform_manager.approved_pairs approved
    WHERE approved.integration_id = pair.integration_id
      AND approved.product_id = pair.product_id
      AND approved.amo_account_id = a.amo_account_id
);
