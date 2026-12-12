-- A plan revision includes the whole set of verified phones. During a swap
-- both owners can be registered temporarily. Such a number resolves to nobody.
ALTER TABLE platform_manager.partner_plans ADD COLUMN phones text[]
    CHECK (cardinality(phones) BETWEEN 1 AND 4);
CREATE INDEX partner_phones_lookup ON platform_manager.partner_plans USING gin(phones);
GRANT UPDATE(phones) ON platform_manager.partner_plans TO platform_jobs;

CREATE VIEW platform_manager.partner_installation_owners AS
SELECT d.*,
    CASE
        WHEN explicit.partner_id IS NOT NULL THEN explicit.partner_id
        WHEN cardinality(direct.owners)=1 THEN direct.owners[1]
        WHEN cardinality(direct.owners)=0 THEN referral.partner_id
    END AS partner_id
FROM platform_manager.installation_directory d
LEFT JOIN platform_manager.installation_contacts c ON c.episode_id=d.id
LEFT JOIN platform_manager.partner_redemptions redemption ON redemption.episode_id=d.id
LEFT JOIN platform_manager.partner_promos explicit ON explicit.code=redemption.code
LEFT JOIN platform_manager.partner_redemptions first_use
    ON first_use.account_id=d.account_id AND first_use.new_client AND first_use.episode_id<>d.id
LEFT JOIN platform_lifecycle.episodes original ON original.id=first_use.episode_id
LEFT JOIN platform_manager.partner_promos referral
    ON referral.code=first_use.code AND d.opened_at>original.opened_at
CROSS JOIN LATERAL (
    SELECT ARRAY(SELECT partner_id FROM platform_manager.partner_plans plan
                 WHERE c.phone IS NOT NULL AND plan.phones @> ARRAY[c.phone]) AS owners
) direct
WHERE d.lifecycle='current' AND d.generation>0;
GRANT SELECT ON platform_manager.partner_installation_owners TO platform_jobs;

CREATE TABLE platform_manager.partner_promo_receipts (
    partner_id uuid NOT NULL REFERENCES platform_manager.partner_plans(partner_id),
    key uuid NOT NULL,
    action text NOT NULL CHECK (action IN ('create','toggle')),
    code text NOT NULL REFERENCES platform_manager.partner_promos(code),
    enabled boolean NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY(partner_id,key)
);
GRANT SELECT,INSERT ON platform_manager.partner_promo_receipts TO platform_jobs;
