CREATE TABLE platform_manager.partner_purchase_rejections (
    key uuid PRIMARY KEY,
    partner_id uuid NOT NULL,
    episode_id uuid NOT NULL,
    price_rub bigint NOT NULL CHECK (price_rub>0),
    request_id uuid NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT statement_timestamp()
);
GRANT SELECT,INSERT ON platform_manager.partner_purchase_rejections TO platform_jobs;

-- A manual renewal overwrites terms.source. Keep the last independently
-- paid version even after the current term or installation has changed.
CREATE TABLE platform_manager.direct_widget_payments (
    account_id uuid NOT NULL,
    product_id uuid NOT NULL,
    version bigint NOT NULL CHECK (version>0),
    PRIMARY KEY(account_id,product_id),
    FOREIGN KEY(account_id,product_id) REFERENCES platform_lifecycle.account_products(account_id,product_id)
);
GRANT SELECT ON platform_manager.direct_widget_payments TO platform_jobs;

CREATE FUNCTION platform_manager.remember_direct_widget_payment() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    -- Partner commands and promo grants write their evidence before terms.
    IF NOT EXISTS (SELECT FROM platform_manager.partner_extensions
            WHERE account_id=NEW.account_id AND product_id=NEW.product_id AND version=NEW.entitlement_version)
       AND NOT EXISTS (SELECT FROM platform_manager.partner_redemptions
            WHERE account_id=NEW.account_id AND product_id=NEW.product_id AND version=NEW.entitlement_version) THEN
        INSERT INTO platform_manager.direct_widget_payments AS paid(account_id,product_id,version)
        VALUES(NEW.account_id,NEW.product_id,NEW.entitlement_version)
        ON CONFLICT(account_id,product_id) DO UPDATE SET version=greatest(paid.version,excluded.version);
    END IF;
    RETURN NEW;
END;
$$;
REVOKE ALL ON FUNCTION platform_manager.remember_direct_widget_payment() FROM PUBLIC;
CREATE TRIGGER remember_direct_widget_payment
AFTER INSERT OR UPDATE OF source,entitlement_version ON platform_lifecycle.terms
FOR EACH ROW WHEN (NEW.source='own_paid')
EXECUTE FUNCTION platform_manager.remember_direct_widget_payment();

WITH evidence AS (
    SELECT account_id,product_id,entitlement_version AS version FROM platform_lifecycle.terms WHERE source='own_paid'
    UNION ALL
    SELECT e.account_id,e.product_id,(term->>'entitlement_version')::bigint
    FROM platform_manager.account_change_events e
    CROSS JOIN LATERAL (VALUES(e.details->'before'),(e.details->'after')) t(term)
    WHERE e.kind='access_renewed' AND term->>'source'='own_paid'
      AND term->>'entitlement_version' ~ '^[1-9][0-9]{0,15}$'
)
INSERT INTO platform_manager.direct_widget_payments(account_id,product_id,version)
SELECT account_id,product_id,max(version)
FROM evidence e
WHERE NOT EXISTS(SELECT FROM platform_manager.partner_extensions x
    WHERE x.account_id=e.account_id AND x.product_id=e.product_id AND x.version=e.version)
AND NOT EXISTS(SELECT FROM platform_manager.partner_redemptions r
    WHERE r.account_id=e.account_id AND r.product_id=e.product_id AND r.version=e.version)
GROUP BY account_id,product_id;
