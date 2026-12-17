ALTER TABLE platform_lifecycle_diagnostic_ledger
    ADD COLUMN delivered_at TIMESTAMPTZ;

CREATE INDEX platform_lifecycle_diagnostic_ledger_undelivered_idx
    ON platform_lifecycle_diagnostic_ledger(created_at)
    WHERE delivered_at IS NULL;
