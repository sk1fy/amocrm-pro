-- Preserve evidence at closure. A later phone transfer is not historical evidence.
CREATE TABLE platform_manager.partner_closures (
    episode_id uuid PRIMARY KEY REFERENCES platform_lifecycle.episodes(id),
    partner_id uuid NOT NULL REFERENCES platform_manager.partner_plans(partner_id),
    account_id uuid NOT NULL REFERENCES platform_lifecycle.accounts(id),
    product_id uuid NOT NULL REFERENCES platform_lifecycle.products(id),
    opened_at timestamptz NOT NULL,
    closed_at timestamptz NOT NULL
);
CREATE INDEX partner_closures_account ON platform_manager.partner_closures(partner_id,account_id,closed_at DESC);
GRANT SELECT,INSERT ON platform_manager.partner_closures TO platform_jobs;

-- Only explicit redemptions provide durable attribution for past removals.
INSERT INTO platform_manager.partner_closures
SELECT e.id,p.partner_id,r.account_id,r.product_id,e.opened_at,e.closed_at
FROM platform_manager.partner_redemptions r
JOIN platform_manager.partner_promos p USING(code)
JOIN platform_lifecycle.episodes e ON e.id=r.episode_id
WHERE e.closed_at IS NOT NULL;

CREATE FUNCTION platform_manager.partner_close_episode() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO platform_manager.partner_closures
    SELECT d.id,d.partner_id,d.account_id,d.product_id,d.opened_at,NEW.closed_at
    FROM platform_manager.partner_installation_owners d
    WHERE d.id=OLD.id AND d.partner_id IS NOT NULL
    ON CONFLICT (episode_id) DO NOTHING;
    RETURN NEW;
END;
$$;
CREATE TRIGGER partner_close_episode BEFORE UPDATE OF closed_at ON platform_lifecycle.episodes
FOR EACH ROW WHEN (OLD.closed_at IS NULL AND NEW.closed_at IS NOT NULL)
EXECUTE FUNCTION platform_manager.partner_close_episode();

-- Partition before filtering an individual installation. A product cannot
-- use an extra place, and filtering the list cannot move a row into the plan.
-- Explicit operator evidence only. A market mark alone does not identify SSD.
CREATE TABLE platform_manager.partner_widget_publishers (
    product_code text PRIMARY KEY,
    publisher text NOT NULL CHECK (publisher IN ('ssd','external','ours')),
    evidence text NOT NULL CHECK (btrim(evidence)<>'')
);
GRANT SELECT ON platform_manager.partner_widget_publishers TO platform_jobs;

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
    CASE WHEN plan.pro_until>statement_timestamp() THEN 15 ELSE 3 END AS capacity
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
