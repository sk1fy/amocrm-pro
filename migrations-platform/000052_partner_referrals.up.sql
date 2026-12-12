ALTER TABLE platform_manager.partner_plans ADD COLUMN partner_name text
    CHECK (char_length(btrim(partner_name)) BETWEEN 1 AND 200);
GRANT UPDATE(partner_name) ON platform_manager.partner_plans TO platform_jobs;

-- A historical profile change. The name is a display snapshot, never an
-- ownership key. Subsequent manager changes take precedence.
CREATE TABLE platform_manager.partner_profile_assignments (
    account_id uuid PRIMARY KEY REFERENCES platform_lifecycle.accounts(id),
    version bigint NOT NULL CHECK (version>1),
    partner_id uuid NOT NULL REFERENCES platform_manager.partner_plans(partner_id),
    partner_name text NOT NULL,
    episode_id uuid NOT NULL UNIQUE REFERENCES platform_manager.partner_redemptions(episode_id),
    previous text CHECK (previous='Свободный клиент'),
    recorded_at timestamptz NOT NULL DEFAULT statement_timestamp()
);
GRANT SELECT,INSERT ON platform_manager.partner_profile_assignments TO platform_jobs;

CREATE OR REPLACE VIEW platform_manager.partner_installation_owners AS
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
    ON referral.code=first_use.code AND (d.opened_at,d.id)>(original.opened_at,original.id)
CROSS JOIN LATERAL (
    SELECT ARRAY(SELECT partner_id FROM platform_manager.partner_plans plan
                 WHERE c.phone IS NOT NULL AND plan.phones @> ARRAY[c.phone]) AS owners
) direct
WHERE d.lifecycle='current' AND d.generation>0;
