CREATE OR REPLACE VIEW platform_access.subscription_terms AS
SELECT s.account_id,p.id AS product_id,s.valid_until AS package_until
FROM platform_manager.account_subscriptions s
JOIN platform_lifecycle.products p ON p.line='TOP' OR (s.plan='unified' AND p.line='PRO')
WHERE s.state='active';

DROP TRIGGER partner_seat_limit ON platform_manager.account_rosters;
DROP FUNCTION platform_manager.partner_seat_limit();
DROP TABLE platform_manager.partner_subscriptions;
