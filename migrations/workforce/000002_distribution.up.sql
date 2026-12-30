-- A single leased round per group also serializes its outstanding assignment.
CREATE TABLE workforce_rounds (
    account_id bigint NOT NULL,
    group_id bigint NOT NULL,
    scope jsonb NOT NULL,
    pipeline_id bigint NOT NULL,
    status_id bigint NOT NULL,
    active boolean NOT NULL,
    enabled_at timestamptz NOT NULL,
    newest_first boolean NOT NULL,
    cursor_index integer NOT NULL DEFAULT 0 CHECK (cursor_index >= 0),
    stage_load jsonb NOT NULL DEFAULT '{}',
    stage_as_of timestamptz,
    denied_until jsonb NOT NULL DEFAULT '{}',
    retired_at timestamptz,
    run_at timestamptz,
    lease_token uuid,
    lease_until timestamptz,
    PRIMARY KEY (account_id,group_id)
);
CREATE INDEX workforce_due ON workforce_rounds (coalesce(lease_until,run_at),account_id,group_id);

-- Scope-bound webhook inbox. Observations never enqueue a pre-existing lead.
CREATE TABLE workforce_receipts (
    account_id bigint NOT NULL,
    owner_id uuid NOT NULL,
    event_id uuid NOT NULL,
    event jsonb NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, owner_id, event_id)
);
CREATE INDEX workforce_receipts_age ON workforce_receipts (received_at);
CREATE TABLE workforce_positions (
    account_id bigint NOT NULL,
    owner_id uuid NOT NULL,
    lead_id bigint NOT NULL,
    pipeline_id bigint NOT NULL,
    status_id bigint NOT NULL,
    occurred_at timestamptz NOT NULL,
    PRIMARY KEY (account_id, owner_id, lead_id)
);
CREATE INDEX workforce_positions_age ON workforce_positions (occurred_at);

-- One entry spans admission, reservation, confirmation and the history row.
-- Only acknowledged and observed successes enter period counts.
CREATE TABLE workforce_entries (
    account_id bigint NOT NULL,
    owner_id uuid NOT NULL,
    group_id bigint NOT NULL,
    event_id uuid NOT NULL,
    lead_id bigint NOT NULL,
    entered_at timestamptz NOT NULL,
    state text NOT NULL CHECK (state IN ('waiting','confirming','assigned','observed_target','left','kept','conflict','rejected','unconfirmed','shadow')),
    user_id bigint NOT NULL DEFAULT 0,
    assignment_id uuid,
    intent jsonb,
    next_cursor integer,
    departed boolean NOT NULL DEFAULT false,
    finished_at timestamptz,
    PRIMARY KEY (account_id,group_id,owner_id,event_id),
    FOREIGN KEY (account_id,group_id) REFERENCES workforce_rounds,
    CHECK ((state IN ('waiting','confirming')) = (finished_at IS NULL)),
    CHECK ((state = 'confirming') = (intent IS NOT NULL)),
    CHECK (state <> 'confirming' OR assignment_id IS NOT NULL)
);
CREATE UNIQUE INDEX workforce_one_reservation ON workforce_entries (account_id,group_id) WHERE state='confirming';
CREATE INDEX workforce_queue ON workforce_entries (account_id,group_id,entered_at,event_id) WHERE state='waiting';
CREATE INDEX workforce_pending_lead ON workforce_entries (account_id,lead_id) WHERE finished_at IS NULL;
CREATE INDEX workforce_history ON workforce_entries (account_id,group_id,owner_id,finished_at DESC) WHERE finished_at IS NOT NULL;
CREATE INDEX workforce_entries_age ON workforce_entries (finished_at) WHERE finished_at IS NOT NULL;
