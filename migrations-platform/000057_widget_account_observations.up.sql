-- The two browser hints remain separate from verified amoSTART payment evidence.
ALTER TABLE platform_manager.account_tariff_fields
    DROP CONSTRAINT account_tariff_fields_check,
    ADD CONSTRAINT account_tariff_fields_check CHECK (CASE field
        WHEN 'tariff_id' THEN numeric_value IS NOT NULL AND numeric_value BETWEEN 1 AND 9007199254740991
            AND text_value IS NULL AND trial_reset_at IS NULL
        WHEN 'trial_end' THEN numeric_value IS NOT NULL AND numeric_value BETWEEN 1 AND 253402300799
            AND text_value IS NULL AND trial_reset_at IS NULL
        WHEN 'pay_type' THEN numeric_value IS NULL AND text_value IS NOT NULL AND octet_length(text_value) BETWEEN 1 AND 64
            AND (trial_reset_at IS NULL OR trial_reset_at <= observed_at)
        WHEN 'tariff_name' THEN numeric_value IS NULL AND text_value IS NOT NULL AND octet_length(text_value) BETWEEN 1 AND 512
            AND trial_reset_at IS NULL
        WHEN 'paid_till' THEN numeric_value IS NOT NULL AND numeric_value BETWEEN 1 AND 253402300799
            AND text_value IS NULL AND trial_reset_at IS NULL
        ELSE FALSE END);

-- An OAuth observation supplies a domain, not the account name or its time zone.
-- Retain the original identity record and its timestamp for payment/roster checks.
ALTER TABLE platform_manager.account_domains
    ADD COLUMN source TEXT CHECK (source IN ('core_oauth','amocrm')),
    ADD COLUMN observed_at TIMESTAMPTZ,
    ADD CONSTRAINT account_domain_evidence CHECK ((source IS NULL) = (observed_at IS NULL));
GRANT UPDATE(source,observed_at) ON platform_manager.account_domains TO platform_jobs;
CREATE INDEX account_domains_lookup ON platform_manager.account_domains(domain);
CREATE INDEX account_identities_lookup ON platform_manager.account_identities(current_domain);

CREATE VIEW platform_manager.observed_account_identities AS
    SELECT a.id AS account_id, COALESCE(latest.domain,i.current_domain) AS current_domain,
        i.display_name,i.time_zone,i.observed_at
    FROM platform_lifecycle.accounts a
    LEFT JOIN platform_manager.account_identities i ON i.account_id=a.id
    LEFT JOIN LATERAL (
        SELECT d.domain FROM platform_manager.account_domains d
        WHERE d.account_id=a.id AND d.observed_at IS NOT NULL
            AND (i.observed_at IS NULL OR d.observed_at>i.observed_at)
        ORDER BY d.observed_at DESC,d.domain LIMIT 1
    ) latest ON true
    WHERE i.account_id IS NOT NULL OR latest.domain IS NOT NULL;
GRANT SELECT ON platform_manager.observed_account_identities TO platform_jobs;
