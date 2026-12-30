DO $$
BEGIN
    IF EXISTS (SELECT FROM workforce_owners)
       OR EXISTS (SELECT FROM workforce_activation_ids)
       OR EXISTS (SELECT FROM workforce_assignment_attempts)
       OR EXISTS (SELECT FROM webhook_consumer_receipts WHERE consumer_id='core-workforce-v1') THEN
        RAISE EXCEPTION 'cannot discard workforce receipts, owners or operations';
    END IF;
END;
$$;
DROP INDEX workforce_delivery_ready;
ALTER TABLE webhook_consumer_receipts DROP COLUMN workforce_ready_at, DROP COLUMN workforce_attempt;
ALTER TABLE webhook_consumer_receipts DROP CONSTRAINT webhook_consumer_receipts_consumer_id_check;
ALTER TABLE webhook_consumer_receipts ADD CONSTRAINT webhook_consumer_receipts_consumer_id_check
    CHECK (consumer_id IN ('core-lead-status-v1','core-lead-distribution-v1'));
DROP TRIGGER workforce_legacy_gate ON distribution_bindings;
DROP FUNCTION workforce_check_legacy_binding();
DROP TRIGGER workforce_owner_gate ON workforce_owners;
DROP FUNCTION workforce_check_owner();
DROP TABLE workforce_assignment_attempts;
DROP TABLE workforce_activation_ids;
DROP TABLE workforce_owners;
