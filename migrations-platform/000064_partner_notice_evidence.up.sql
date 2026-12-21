CREATE OR REPLACE VIEW platform_manager.partner_account_places AS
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
    ) ELSE 3 END AS capacity,lower(period.span) AS connected_at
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

CREATE TABLE platform_manager.partner_seat_changes(
 account_id uuid NOT NULL REFERENCES platform_lifecycle.accounts(id) ON DELETE CASCADE,
 check_number bigint NOT NULL,
 observed_at timestamptz NOT NULL,
 previous_count integer NOT NULL,
 new_count integer NOT NULL,
 PRIMARY KEY(account_id,check_number)
);
GRANT SELECT,INSERT ON platform_manager.partner_seat_changes TO platform_jobs;
CREATE FUNCTION platform_manager.record_partner_seat_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO platform_manager.partner_seat_changes(account_id,check_number,observed_at,previous_count,new_count)
 VALUES(NEW.account_id,NEW.check_number,NEW.observed_at,NEW.previous_active_count,NEW.active_count);
 RETURN NEW;
END $$;
CREATE TRIGGER partner_seat_change AFTER UPDATE ON platform_manager.account_subscription_rosters
 FOR EACH ROW WHEN (NEW.previous_active_count IS NOT NULL AND NEW.previous_active_count<>NEW.active_count
 AND NEW.observed_at>OLD.observed_at AND NEW.check_number>OLD.check_number)
 EXECUTE FUNCTION platform_manager.record_partner_seat_change();

ALTER TABLE platform_manager.partner_closures ADD COLUMN accessible boolean;
CREATE FUNCTION platform_manager.notice_closure_access() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 NEW.accessible := EXISTS (SELECT FROM platform_manager.partner_account_places
 WHERE partner_id=NEW.partner_id AND account_id=NEW.account_id AND position<=capacity);
 RETURN NEW;
END $$;
CREATE TRIGGER partner_closure_access BEFORE INSERT ON platform_manager.partner_closures
 FOR EACH ROW EXECUTE FUNCTION platform_manager.notice_closure_access();
