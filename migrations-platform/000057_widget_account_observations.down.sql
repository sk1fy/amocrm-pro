DROP VIEW platform_manager.observed_account_identities;
DROP INDEX platform_manager.account_domains_lookup;
DROP INDEX platform_manager.account_identities_lookup;
ALTER TABLE platform_manager.account_domains DROP COLUMN observed_at, DROP COLUMN source;

DELETE FROM platform_manager.account_tariff_fields WHERE field IN ('tariff_name','paid_till');
ALTER TABLE platform_manager.account_tariff_fields
    DROP CONSTRAINT account_tariff_fields_check,
    ADD CONSTRAINT account_tariff_fields_check CHECK (CASE field
        WHEN 'tariff_id' THEN numeric_value IS NOT NULL AND numeric_value BETWEEN 1 AND 9007199254740991
            AND text_value IS NULL AND trial_reset_at IS NULL
        WHEN 'trial_end' THEN numeric_value IS NOT NULL AND numeric_value BETWEEN 1 AND 253402300799
            AND text_value IS NULL AND trial_reset_at IS NULL
        WHEN 'pay_type' THEN numeric_value IS NULL AND text_value IS NOT NULL AND octet_length(text_value) BETWEEN 1 AND 64
            AND (trial_reset_at IS NULL OR trial_reset_at <= observed_at)
        ELSE FALSE END);
