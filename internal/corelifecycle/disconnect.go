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

// ConfirmDisconnect closes the same installation in Core and Platform's
// lifecycle ledger, only if the credential denied by amoCRM is still current.
func (s *Store) ConfirmDisconnect(ctx context.Context, id uuid.UUID, sequence, tokenVersion int64, evidence uuid.UUID, receivedAt time.Time) (bool, error) {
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
	var superseded bool
	if err = tx.QueryRow(ctx, disconnectSupersededSQL, id, sequence).Scan(&superseded); err != nil || superseded {
		return false, err
	}
	var currentVersion int64
	var leaseHeld bool
	err = tx.QueryRow(ctx, `SELECT token_version,lease_token IS NOT NULL AND lease_until>now()
		FROM oauth_credentials WHERE installation_id=$1 FOR UPDATE`, id).Scan(&currentVersion, &leaseHeld)
	if err != nil {
		return false, err
	}
	if currentVersion != tokenVersion || leaseHeld {
		return false, errors.New("OAuth credential changed during disconnect verification")
	}
	c, err := readCursor(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE installations SET status='uninstalled',
		webhook_status='disabled',webhook_key_hash=NULL,webhook_key_ciphertext=NULL,
		webhook_key_key_version=NULL,webhook_last_error=NULL WHERE id=$1`, id); err != nil {
		return false, err
	}
	c.closed = true
	if err = s.appendAt(ctx, tx, i, c, wire.Uninstalled, "", "core_uninstall", evidence, "amo_disconnect_confirmed", receivedAt); err != nil {
		return false, err
	}
	// The audit entry and lifecycle event must survive a worker crash together.
	if _, err = tx.Exec(ctx, `INSERT INTO audit_log
		(installation_id,actor_type,action,object_type,object_id,metadata)
		VALUES($1,'worker','installation.uninstall','installation',$1::uuid::text,
			jsonb_build_object('check_id',$2::uuid,'received_at',$3::timestamptz))`, id, evidence, receivedAt); err != nil {
		return false, err
	}
	err = tx.Commit(ctx)
	return err == nil, err
}
