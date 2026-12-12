-- Each verified licensing event may grant TOP access once, irrespective of
-- the number of partner installations. Manager deals remain independent.
CREATE TABLE platform_manager.partner_subscriptions (
    key uuid PRIMARY KEY,
    request_id uuid NOT NULL,
    partner_id uuid NOT NULL,
    episode_id uuid NOT NULL REFERENCES platform_lifecycle.episodes(id),
    account_id uuid NOT NULL REFERENCES platform_lifecycle.accounts(id),
    history_id uuid NOT NULL UNIQUE REFERENCES platform_manager.account_license_history(id),
    seats integer NOT NULL CHECK (seats > 0),
    valid_until timestamptz NOT NULL,
    granted_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    over_limit_at timestamptz,
    CHECK (valid_until > granted_at)
);
CREATE INDEX partner_subscription_account ON platform_manager.partner_subscriptions(account_id, valid_until DESC);
GRANT SELECT, INSERT, UPDATE(over_limit_at) ON platform_manager.partner_subscriptions TO platform_jobs;

CREATE FUNCTION platform_manager.partner_seat_limit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE platform_manager.partner_subscriptions
    SET over_limit_at = CASE WHEN NEW.active_count > seats THEN statement_timestamp() END
    WHERE account_id=NEW.account_id AND valid_until>statement_timestamp()
      AND NEW.active_count IS NOT NULL
      AND (NEW.active_count>seats) IS DISTINCT FROM (over_limit_at IS NOT NULL);
    RETURN NEW;
END;
$$;
CREATE TRIGGER partner_seat_limit AFTER UPDATE OF active_count ON platform_manager.account_rosters
    FOR EACH ROW WHEN (OLD.active_count IS DISTINCT FROM NEW.active_count)
    EXECUTE FUNCTION platform_manager.partner_seat_limit();

CREATE OR REPLACE VIEW platform_access.subscription_terms AS
SELECT account_id,product_id,max(valid_until) AS package_until
FROM (
    SELECT s.account_id,p.id AS product_id,s.valid_until
    FROM platform_manager.account_subscriptions s
    JOIN platform_lifecycle.products p ON p.line='TOP' OR (s.plan='unified' AND p.line='PRO')
    WHERE s.state='active'
    UNION ALL
    SELECT s.account_id,p.id,s.valid_until
    FROM (SELECT DISTINCT ON (account_id) account_id,valid_until,over_limit_at
          FROM platform_manager.partner_subscriptions
          WHERE valid_until>statement_timestamp()
          ORDER BY account_id,valid_until DESC,granted_at DESC) s
    JOIN platform_lifecycle.products p ON p.line='TOP'
    WHERE s.over_limit_at IS NULL OR s.over_limit_at+interval '48 hours'>statement_timestamp()
) terms GROUP BY account_id,product_id;
