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

// ConfirmDisconnect closes the same installation in Core and Platform's
// lifecycle ledger, only if the credential denied by amoCRM is still current.
func (s *Store) ConfirmDisconnect(ctx context.Context, id uuid.UUID, sequence, tokenVersion int64, evidence uuid.UUID, receivedAt time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	i, err := LockInstallation(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var superseded bool
	if err = tx.QueryRow(ctx, disconnectSupersededSQL, id, sequence).Scan(&superseded); err != nil || superseded {
		return err
	}
	var currentVersion int64
	var leaseHeld bool
	err = tx.QueryRow(ctx, `SELECT token_version,lease_token IS NOT NULL AND lease_until>now()
		FROM oauth_credentials WHERE installation_id=$1 FOR UPDATE`, id).Scan(&currentVersion, &leaseHeld)
	if err != nil {
		return err
	}
	if currentVersion != tokenVersion || leaseHeld {
		return errors.New("OAuth credential changed during disconnect verification")
	}
	c, err := readCursor(ctx, tx, id)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE installations SET status='uninstalled',
		webhook_status='disabled',webhook_key_hash=NULL,webhook_key_ciphertext=NULL,
		webhook_key_key_version=NULL,webhook_last_error=NULL WHERE id=$1`, id); err != nil {
		return err
	}
	c.closed = true
	if err = s.appendAt(ctx, tx, i, c, wire.Uninstalled, "", "core_uninstall", evidence, "amo_disconnect_confirmed", receivedAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
