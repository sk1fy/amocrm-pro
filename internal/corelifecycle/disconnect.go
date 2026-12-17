package corelifecycle

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// The signed amoCRM hook has no timestamp or generation. Fence the queued
// verification to the OAuth authorization current when the hook was accepted.
const disconnectSupersededSQL = `SELECT NOT EXISTS (
	SELECT FROM platform_lifecycle_cursors c
	JOIN installations i ON i.id=c.installation_id
	WHERE c.installation_id=$1 AND NOT c.closed AND i.status<>'uninstalled'
		AND NOT EXISTS (SELECT FROM platform_lifecycle_ledger l
			WHERE l.installation_id=c.installation_id AND l.sequence>$2
			AND l.reason IN ('oauth_insert','oauth_upsert'))
)`

func (s *Store) DisconnectSuperseded(ctx context.Context, id uuid.UUID, sequence int64) (bool, error) {
	var superseded bool
	err := s.pool.QueryRow(ctx, disconnectSupersededSQL, id, sequence).Scan(&superseded)
	return superseded, err
}

// A worker can lose its lease after committing the event but before completing
// the queue entry. Preserve the original outcome when that job is reclaimed.
func (s *Store) DisconnectRecorded(ctx context.Context, id, evidence uuid.UUID) (bool, error) {
	var recorded bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_lifecycle_ledger
        WHERE installation_id=$1 AND evidence_id=$2 AND reason='amo_disconnect_confirmed')`, id, evidence).Scan(&recorded)
	return recorded, err
}

type DisconnectConfirmation struct {
	Sequence     int64
	Generation   int64
	TokenVersion int64
	Evidence     uuid.UUID
	ReceivedAt   time.Time
	ConfirmedAt  time.Time
	HookReason   string
	Basis        string
	Reason       string
	Operator     string
}

// ConfirmDisconnect closes the same installation in Core and Platform's
// lifecycle ledger, only if the credential denied by amoCRM is still current.
// The signature does not carry a timestamp: receivedAt is the signed hook
// receipt time while the confirmation time is recorded separately.
func (s *Store) ConfirmDisconnect(ctx context.Context, id uuid.UUID, sequence, tokenVersion int64, evidence uuid.UUID, receivedAt time.Time) (bool, error) {
	return s.ConfirmDisconnectAt(ctx, id, DisconnectConfirmation{
		Sequence: sequence, TokenVersion: tokenVersion, Evidence: evidence,
		ReceivedAt: receivedAt, ConfirmedAt: time.Now().UTC(),
	})
}

// ConfirmDisconnectAt is the deterministic form used by workers and tests.
func (s *Store) ConfirmDisconnectAt(ctx context.Context, id uuid.UUID, input DisconnectConfirmation) (bool, error) {
	sequence, tokenVersion, evidence := input.Sequence, input.TokenVersion, input.Evidence
	receivedAt := input.ReceivedAt
	confirmedAt := input.ConfirmedAt
	if confirmedAt.IsZero() {
		confirmedAt = time.Now().UTC()
	}
	if receivedAt.IsZero() || confirmedAt.Before(receivedAt) {
		return false, errors.New("disconnect confirmation predates its receipt")
	}
	if input.HookReason == "" {
		input.HookReason = wire.HookReasonMissing
	}
	input.ReceivedAt, input.ConfirmedAt = receivedAt, confirmedAt
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	i, err := LockInstallation(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return s.confirmDisconnectTx(ctx, tx, i, input, sequence, tokenVersion, evidence)
}

func (s *Store) confirmDisconnectTx(ctx context.Context, tx pgx.Tx, i Installation, input DisconnectConfirmation,
	sequence, tokenVersion int64, evidence uuid.UUID) (bool, error) {
	if i.Status == "uninstalled" {
		return false, nil
	}
	var superseded bool
	if err := tx.QueryRow(ctx, disconnectSupersededSQL, i.ID, sequence).Scan(&superseded); err != nil || superseded {
		return false, err
	}
	var currentVersion int64
	var leaseHeld bool
	err := tx.QueryRow(ctx, `SELECT token_version,lease_token IS NOT NULL AND lease_until>now()
		FROM oauth_credentials WHERE installation_id=$1 FOR UPDATE`, i.ID).Scan(&currentVersion, &leaseHeld)
	if err != nil {
		return false, err
	}
	if currentVersion != tokenVersion || leaseHeld {
		return false, errors.New("OAuth credential changed during disconnect verification")
	}
	c, err := readCursor(ctx, tx, i.ID)
	if err != nil {
		return false, err
	}
	if c.closed {
		return false, nil
	}
	if input.Generation > 0 && c.generation != input.Generation {
		return false, nil
	}
	if sequence < 1 || sequence > c.sequence {
		return false, errors.New("disconnect signal sequence is outside the current cursor")
	}
	if _, err = tx.Exec(ctx, `UPDATE installations SET status='uninstalled',
		webhook_status='disabled',webhook_key_hash=NULL,webhook_key_ciphertext=NULL,
		webhook_key_key_version=NULL,webhook_last_error=NULL WHERE id=$1`, i.ID); err != nil {
		return false, err
	}
	c.closed = true
	i.ReceivedAt = &input.ReceivedAt
	i.CheckID = evidence
	i.HookReason = input.HookReason
	if err = s.appendAt(ctx, tx, i, c, wire.Uninstalled, "", "core_uninstall", evidence, "amo_disconnect_confirmed", input.ConfirmedAt); err != nil {
		return false, err
	}
	actorType := "worker"
	var actorID any
	if input.Operator != "" {
		actorType = "operator"
		actorID = input.Operator
	}
	// The audit entry and lifecycle event must survive a worker crash together.
	if _, err = tx.Exec(ctx, `INSERT INTO audit_log
		(installation_id,actor_type,actor_id,action,object_type,object_id,metadata)
		VALUES($1,$2,$3,'installation.uninstall','installation',$1::uuid::text,
			jsonb_strip_nulls(jsonb_build_object('check_id',$4::uuid,'received_at',$5::timestamptz,
				'confirmed_at',$6::timestamptz,'sequence',$7::bigint,
				'hook_reason',NULLIF($8,''),'token_version',$9::bigint,
				'basis',NULLIF($10,''),'reason',NULLIF($11,''))))`,
		i.ID, actorType, actorID, evidence, input.ReceivedAt, input.ConfirmedAt, sequence,
		input.HookReason, tokenVersion, input.Basis, input.Reason); err != nil {
		return false, err
	}
	err = tx.Commit(ctx)
	return err == nil, err
}
