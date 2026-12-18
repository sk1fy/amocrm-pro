package corelifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sk1fy/amocrm-pro/internal/jobs"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// RecordDisconnectSignal appends the signed hook receipt independently from
// the ordered lifecycle ledger. The delivery job is committed with the hook.
func RecordDisconnectSignal(ctx context.Context, tx pgx.Tx, i Installation, generation, authSequence int64, checkID uuid.UUID, receivedAt time.Time, hookReason string) error {
	if generation < 1 || checkID == uuid.Nil || receivedAt.IsZero() {
		return errors.New("invalid disconnect signal diagnostic")
	}
	received := receivedAt.UTC()
	return appendDiagnostic(ctx, tx, wire.DiagnosticEvent{
		Version: 1, ID: uuid.New(), Account: formatAccount(i.Account), Integration: i.Integration,
		Installation: i.ID, Generation: generation, AuthorizationSequence: authSequence, Kind: wire.DiagnosticDisconnectReceived,
		OccurredAt: received, ReceivedAt: &received, CheckID: &checkID, HookReason: hookReason,
		Evidence: wire.Evidence{Source: "core_disconnect", ID: uuid.New()},
	})
}

// RecordDisconnectResult stores a completed check outcome (or superseded
// signal) without changing the installation or creating business events.
func RecordDisconnectResult(ctx context.Context, tx jobs.TxExecutor, installation uuid.UUID, generation int64,
	checkID *uuid.UUID, receivedAt time.Time, kind wire.DiagnosticKind, reason string) error {
	if installation == uuid.Nil || generation < 1 || !wire.ValidDiagnosticKind(kind) {
		return errors.New("invalid disconnect result diagnostic")
	}
	pgxTx, ok := tx.(pgx.Tx)
	if !ok {
		return errors.New("diagnostic observer requires a transaction")
	}
	var account int64
	var integration uuid.UUID
	if err := pgxTx.QueryRow(ctx, `SELECT account_id,integration_id FROM installations WHERE id=$1`, installation).Scan(&account, &integration); err != nil {
		return err
	}
	occurred := time.Now().UTC()
	if !receivedAt.IsZero() && occurred.Before(receivedAt) {
		occurred = receivedAt.UTC()
	}
	var received *time.Time
	if !receivedAt.IsZero() {
		value := receivedAt.UTC()
		received = &value
	}
	var signal disconnectSignalPayload
	if checkID != nil {
		var raw []byte
		if err := pgxTx.QueryRow(ctx, `SELECT payload FROM jobs WHERE id=$1 AND installation_id=$2`, *checkID, installation).Scan(&raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &signal); err != nil {
			return err
		}
		if !signal.ReceivedAt.IsZero() {
			at := signal.ReceivedAt.UTC()
			received = &at
			if occurred.Before(at) {
				occurred = at
			}
		}
	}
	return appendDiagnostic(ctx, pgxTx, wire.DiagnosticEvent{
		Version: 1, ID: uuid.New(), Account: formatAccount(account), Integration: integration,
		Installation: installation, Generation: generation, Kind: kind,
		OccurredAt: occurred, ReceivedAt: received, CheckID: checkID,
		HookReason: signal.HookReason, Reason: reason, AuthorizationSequence: signal.AuthorizationSequence,
		Evidence: wire.Evidence{Source: "core_disconnect", ID: uuid.New()},
	})
}

type disconnectSignalPayload struct {
	Sequence              int64     `json:"sequence"`
	Generation            int64     `json:"generation"`
	TokenVersion          int64     `json:"token_version"`
	AuthorizationSequence int64     `json:"authorization_sequence"`
	ReceivedAt            time.Time `json:"received_at"`
	HookReason            string    `json:"hook_reason"`
}

func formatAccount(account int64) string {
	return fmt.Sprintf("%d", account)
}

func appendDiagnostic(ctx context.Context, tx pgx.Tx, event wire.DiagnosticEvent) error {
	if !wire.ValidHookReason(event.HookReason) {
		event.HookReason = ""
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	var reason *string
	if event.Reason != "" {
		reason = &event.Reason
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO platform_lifecycle_diagnostic_ledger(event_id,installation_id,check_id,kind,reason,body)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
		event.ID, event.Installation, event.CheckID, event.Kind, reason, raw)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	_, err = jobs.NewStore(nil).EnqueueTx(ctx, tx, jobs.EnqueueParams{
		InstallationID: &event.Installation, Type: JobType, ResourceType: "platform_lifecycle_diagnostic",
		ResourceID: event.ID.String(), Payload: map[string]any{"event_id": event.ID}, MaxAttempts: 8,
	})
	return err
}
