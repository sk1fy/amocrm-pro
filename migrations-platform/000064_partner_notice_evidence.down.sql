DROP TRIGGER partner_referral_access ON platform_manager.partner_redemptions;
DROP FUNCTION platform_manager.record_referral_access();
DROP TABLE platform_manager.partner_referral_access;
DROP TRIGGER partner_closure_access ON platform_manager.partner_closures;
DROP FUNCTION platform_manager.notice_closure_access();
ALTER TABLE platform_manager.partner_closures DROP COLUMN accessible;
DROP TRIGGER partner_seat_change ON platform_manager.account_subscription_rosters;
DROP FUNCTION platform_manager.record_partner_seat_change();
DROP TABLE platform_manager.partner_seat_changes;
DROP VIEW platform_manager.partner_account_places;
CREATE VIEW platform_manager.partner_account_places AS
WITH current_accounts AS (
    SELECT d.partner_id,d.account_id,min(greatest(d.opened_at,contact.activated_at)) AS first_open
    FROM platform_manager.partner_installation_owners d
    LEFT JOIN platform_manager.installation_contacts contact ON contact.episode_id=d.id
    LEFT JOIN platform_manager.account_profiles profile USING(account_id)
    WHERE d.partner_id IS NOT NULL AND profile.classification IS DISTINCT FROM 'Запрет работы'
    GROUP BY d.partner_id,d.account_id
)
-- Keep priority across overlapping episodes, but not after a complete gap.
SELECT c.partner_id,c.account_id,
    row_number() OVER (PARTITION BY c.partner_id ORDER BY lower(period.span),c.account_id) AS position,
    CASE WHEN plan.pro_until>statement_timestamp() THEN 15 + (
        SELECT coalesce(sum(g.places),0)::integer
        FROM jsonb_to_recordset(plan.place_grants) AS g(places integer, until timestamptz)
        WHERE g.until>statement_timestamp()
    ) ELSE 3 END AS capacity
FROM current_accounts c JOIN platform_manager.partner_plans plan USING(partner_id)
CROSS JOIN LATERAL (
    SELECT unnest(range_agg(r.span)) AS span FROM (
        SELECT tstzrange(c.first_open,NULL) AS span
        UNION ALL
        SELECT tstzrange(least(greatest(h.opened_at,contact.activated_at),h.closed_at),h.closed_at)
        FROM platform_manager.partner_closures h
        LEFT JOIN platform_manager.installation_contacts contact ON contact.episode_id=h.episode_id
        WHERE h.partner_id=c.partner_id AND h.account_id=c.account_id
    ) r
) period
WHERE upper_inf(period.span);
GRANT SELECT ON platform_manager.partner_account_places TO platform_jobs;
