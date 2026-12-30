-- Each activation has a new identity. A queued shadow decision must never
-- acquire write permission by being replayed after a cutover.
CREATE TABLE workforce_owners (
    owner_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    installation_id uuid NOT NULL UNIQUE,
    integration_id uuid NOT NULL,
    account_id bigint NOT NULL UNIQUE CHECK (account_id > 0),
    generation bigint NOT NULL CHECK (generation > 0),
    authorization_sequence bigint NOT NULL CHECK (authorization_sequence > 0),
    mode text NOT NULL CHECK (mode IN ('shadow', 'active')),
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (installation_id, integration_id, account_id)
        REFERENCES installations (id, integration_id, account_id)
);
-- Retain the small activation tombstone when an owner is removed, including
-- when an operator attempts to reinsert a previous shadow UUID by mistake.
CREATE TABLE workforce_activation_ids (
    owner_id uuid PRIMARY KEY,
    installation_id uuid NOT NULL REFERENCES installations(id)
);

-- The immutable command and dispatch intent survive a response lost to either
-- network. No request body, token, lead name or raw webhook is retained here.
CREATE TABLE workforce_assignment_attempts (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    installation_id uuid NOT NULL REFERENCES installations(id),
    account_id bigint NOT NULL CHECK (account_id > 0),
    lead_id bigint NOT NULL CHECK (lead_id > 0),
    command jsonb NOT NULL,
    state text NOT NULL CHECK (state IN ('checking','unknown','confirming','unconfirmed',
        'assigned','already_target','observed_target','conflict','expired','rejected','recipient_unavailable','shadow')),
    dispatched_at timestamptz,
    ack_updated_at bigint CHECK (ack_updated_at > 0),
    response_at timestamptz,
    observed jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    resolved_at timestamptz
);
CREATE UNIQUE INDEX workforce_assignment_guard ON workforce_assignment_attempts(account_id,lead_id)
    WHERE resolved_at IS NULL;
CREATE INDEX workforce_assignment_owner ON workforce_assignment_attempts(owner_id)
    WHERE resolved_at IS NULL;

-- Serialize both producers on the account, including legacy Bind on another
-- installation. Legacy admission already takes FOR SHARE on its active binding
-- until the corresponding distribution_lead_guards row has been committed.
CREATE FUNCTION workforce_check_owner() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        RAISE EXCEPTION 'replace workforce owner to change activation' USING ERRCODE = '23514';
    ELSIF TG_OP = 'DELETE' THEN
        IF EXISTS (SELECT FROM workforce_assignment_attempts
                   WHERE owner_id=OLD.owner_id AND resolved_at IS NULL) THEN
            RAISE EXCEPTION 'workforce assignments outstanding' USING ERRCODE = '23514';
        END IF;
        RETURN OLD;
    END IF;
    INSERT INTO workforce_activation_ids(owner_id,installation_id) VALUES (NEW.owner_id,NEW.installation_id);
    IF NEW.mode='active' THEN
        PERFORM pg_advisory_xact_lock(hashtextextended('workforce:' || NEW.account_id::text, 0));
        IF EXISTS (SELECT FROM distribution_bindings WHERE account_id=NEW.account_id AND state='active')
           OR EXISTS (SELECT FROM distribution_lead_guards WHERE account_id=NEW.account_id) THEN
            RAISE EXCEPTION 'legacy distribution owns account' USING ERRCODE = '23514';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER workforce_owner_gate BEFORE INSERT OR UPDATE OR DELETE ON workforce_owners
    FOR EACH ROW EXECUTE FUNCTION workforce_check_owner();

CREATE FUNCTION workforce_check_legacy_binding() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state='active' THEN
        PERFORM pg_advisory_xact_lock(hashtextextended('workforce:' || NEW.account_id::text, 0));
        IF EXISTS (SELECT FROM workforce_owners WHERE account_id=NEW.account_id AND mode='active') THEN
            RAISE EXCEPTION 'workforce owns account' USING ERRCODE = '23514';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER workforce_legacy_gate BEFORE INSERT OR UPDATE OF state,account_id ON distribution_bindings
    FOR EACH ROW EXECUTE FUNCTION workforce_check_legacy_binding();

ALTER TABLE webhook_consumer_receipts DROP CONSTRAINT webhook_consumer_receipts_consumer_id_check;
ALTER TABLE webhook_consumer_receipts ADD CONSTRAINT webhook_consumer_receipts_consumer_id_check
    CHECK (consumer_id IN ('core-lead-status-v1','core-lead-distribution-v1','core-workforce-v1'));
ALTER TABLE webhook_consumer_receipts
    ADD COLUMN workforce_ready_at timestamptz,
    ADD COLUMN workforce_attempt integer NOT NULL DEFAULT 0;
CREATE INDEX workforce_delivery_ready ON webhook_consumer_receipts(workforce_ready_at,created_at)
    WHERE consumer_id='core-workforce-v1' AND state='pending';
