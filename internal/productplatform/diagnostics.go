package productplatform

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

var errDiagnosticPending = errors.New("diagnostic installation is pending")

func (s *LifecycleStore) RecordDiagnostic(ctx context.Context, raw []byte) (wire.Receipt, error) {
	event, err := wire.DecodeDiagnosticEvent(raw)
	if err != nil {
		return wire.Receipt{}, err
	}
	account, _ := wire.AccountID(event.Account)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return wire.Receipt{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// A diagnostic can race its installed event. Do not acknowledge it
	// until the installation is known; delivery will retry with the same ID.
	stream, err := lockStream(ctx, tx, event.Installation)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && stream.generation == 0) {
		return wire.Receipt{}, errDiagnosticPending
	}
	if err != nil {
		return wire.Receipt{}, err
	}
	var product uuid.UUID
	err = tx.QueryRow(ctx, `
		SELECT i.product_id FROM platform_lifecycle.integrations i
		JOIN platform_lifecycle.account_products pair ON pair.integration_id=i.id AND pair.product_id=i.product_id
		JOIN platform_lifecycle.accounts a ON a.id=pair.account_id AND a.amo_account_id=$2
		JOIN platform_lifecycle.products p ON p.id=i.product_id
		WHERE i.id=$1 AND pair.installation_id=$3 AND (p.catalog_version IS NOT NULL OR EXISTS(
			SELECT FROM platform_lifecycle.scope s WHERE s.integration_id=i.id AND s.amo_account_id=$2))`,
		event.Integration, account, event.Installation).Scan(&product)
	if errors.Is(err, pgx.ErrNoRows) {
		return wire.Receipt{}, ErrEventScope
	}
	if err != nil {
		return wire.Receipt{}, err
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO platform_lifecycle.diagnostics(
			event_id,installation_id,integration_id,amo_account_id,product_id,generation,kind,
			occurred_at,received_at,check_id,hook_reason,reason,body,authorization_sequence)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NULLIF($11,''),NULLIF($12,''),$13,NULLIF($14,0))
		ON CONFLICT DO NOTHING`,
		event.ID, event.Installation, event.Integration, account, product, event.Generation, event.Kind,
		event.OccurredAt.UTC(), event.ReceivedAt, event.CheckID, event.HookReason, event.Reason, raw, event.AuthorizationSequence)
	if err != nil {
		return wire.Receipt{}, err
	}
	if tag.RowsAffected() == 0 {
		var existing []byte
		err := tx.QueryRow(ctx, `SELECT body FROM platform_lifecycle.diagnostics WHERE event_id=$1`, event.ID).Scan(&existing)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !bytes.Equal(raw, existing)) {
			return wire.Receipt{}, ErrEventConflict
		}
		if err != nil {
			return wire.Receipt{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return wire.Receipt{}, err
	}
	return wire.Receipt{EventID: event.ID, State: "recorded"}, nil
}

func (s *LifecycleStore) diagnostic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		lifecycleHTTPError(w, http.StatusBadRequest, "invalid_event")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, wire.MaxBody))
	if err != nil {
		lifecycleHTTPError(w, http.StatusBadRequest, "invalid_event")
		return
	}
	if _, err := wire.DecodeDiagnosticEvent(raw); err != nil {
		lifecycleHTTPError(w, http.StatusBadRequest, "invalid_event")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lifecycleTimeout)
	defer cancel()
	receipt, err := s.RecordDiagnostic(ctx, raw)
	switch {
	case errors.Is(err, errDiagnosticPending):
		w.Header().Set("Retry-After", "1")
		lifecycleHTTPError(w, http.StatusServiceUnavailable, "installation_pending")
	case errors.Is(err, ErrEventScope):
		lifecycleHTTPError(w, http.StatusNotFound, "scope_unmapped")
	case errors.Is(err, ErrEventConflict):
		lifecycleHTTPError(w, http.StatusConflict, "event_conflict")
	case err != nil:
		lifecycleHTTPError(w, http.StatusServiceUnavailable, "inbox_unavailable")
	default:
		writeLifecycleJSON(w, http.StatusAccepted, receipt)
	}
}
