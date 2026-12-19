-- Resolve the directory once per statement. Joining its UNION ALL branches
-- inside the membership loop can rescan all installations for each account.
CREATE OR REPLACE VIEW platform_manager.free_widget_access AS
WITH directory AS MATERIALIZED (
    SELECT d.id, d.lifecycle, d.authorization FROM platform_manager.installation_directory d
)
SELECT m.installation_id, m.generation, m.authorization_sequence,
       COALESCE(m.current AND m.effective_authorization='authorized'
           AND d.lifecycle='current' AND d.authorization='authorized'
           AND p.line='FREE' AND p.catalog_version IS NOT NULL
           AND p.availability IN ('active','pilot')
           AND a.classification IS DISTINCT FROM 'Запрет работы',false) AS eligible,
       c.episode_id IS NOT NULL AS activated
FROM platform_manager.account_memberships m
JOIN platform_lifecycle.products p ON p.id=m.product_id
JOIN platform_lifecycle.episodes e ON e.installation_id=m.installation_id AND e.generation=m.generation
JOIN directory d ON d.id=e.id
LEFT JOIN platform_manager.installation_contacts c ON c.episode_id=e.id
LEFT JOIN platform_manager.account_profiles a ON a.account_id=m.account_id
WHERE p.code IN ('rkrs_compact_fields','rkrs_client_avatar');
