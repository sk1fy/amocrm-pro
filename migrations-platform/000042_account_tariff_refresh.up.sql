CREATE TABLE platform_manager.account_amostart_tariffs (
    account_id uuid PRIMARY KEY REFERENCES platform_lifecycle.accounts(id),
    kind text NOT NULL CHECK (kind IN ('technical', 'ordinary')),
    tariff text NOT NULL CHECK (char_length(tariff) BETWEEN 1 AND 512),
    observed_at timestamptz NOT NULL
);

-- A confirmed amoSTART lookup may supersede the widget's tariff for refresh
-- scheduling. A newer change of tariff reported by the widget takes precedence.
CREATE VIEW platform_manager.account_refresh_exclusions AS
SELECT a.id AS account_id,
       COALESCE(p.classification='Запрет работы' AND p.technical_classification_version IS NULL, false) AS manual_block,
       CASE WHEN s.observed_at > COALESCE(t.value_changed_at, '-infinity'::timestamptz)
            THEN s.kind='technical'
            ELSE COALESCE(t.numeric_value=22000000 OR p.technical_classification_version IS NOT NULL, false)
       END AS technical
FROM platform_lifecycle.accounts a
LEFT JOIN platform_manager.account_profiles p ON p.account_id=a.id
LEFT JOIN platform_manager.account_tariff_fields t ON t.account_id=a.id AND t.field='tariff_id'
LEFT JOIN platform_manager.account_amostart_tariffs s ON s.account_id=a.id
WHERE p.classification='Запрет работы' OR t.account_id IS NOT NULL OR s.account_id IS NOT NULL;

GRANT SELECT ON platform_manager.account_refresh_exclusions TO platform_jobs;
GRANT SELECT, INSERT, UPDATE ON platform_manager.account_amostart_tariffs TO platform_jobs;

CREATE INDEX account_refresh_work_job ON platform_manager.account_refresh_work(job_id);
