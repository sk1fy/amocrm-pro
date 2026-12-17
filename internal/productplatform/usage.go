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

var errUsagePending = errors.New("usage authorization has not been applied yet")

// RecordUsage stores a confirmed FREE-widget feature-application proof. It is
// idempotent by event id and by installation generation, feature and UTC day, and never creates accounts, products, contacts, deals or terms.
func (s *LifecycleStore) RecordUsage(ctx context.Context, raw []byte) (wire.Receipt, error) {
	event, err := wire.DecodeUsageEvent(raw)
	if err != nil {
		return wire.Receipt{}, err
	}
	accountNumber, _ := wire.AccountID(event.Account)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return wire.Receipt{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var recorded []byte
	err = tx.QueryRow(ctx, `SELECT body FROM platform_lifecycle.widget_usage_events WHERE event_id=$1`, event.EventID).Scan(&recorded)
	if err == nil {
		if !bytes.Equal(recorded, raw) {
			return wire.Receipt{}, ErrEventConflict
		}
		return wire.Receipt{EventID: event.EventID, State: "recorded"}, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return wire.Receipt{}, err
	}
	// Delivery runs independently of the lifecycle inbox. Delay the receipt
	// if the referenced authorization has not been applied yet.
	var ready bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_lifecycle.cursors WHERE installation_id=$1 AND sequence>=$2)`,
		event.Installation, event.AuthorizationSequence).Scan(&ready)
	if err != nil {
		return wire.Receipt{}, err
	}
	if !ready {
		return wire.Receipt{}, errUsagePending
	}
	var account, product uuid.UUID
	err = tx.QueryRow(ctx, `
		SELECT a.id,i.product_id FROM platform_lifecycle.accounts a
		JOIN platform_lifecycle.integrations i ON i.id=$2
		JOIN platform_lifecycle.products p ON p.id=i.product_id AND p.code=$3
		JOIN platform_lifecycle.account_products pair ON pair.account_id=a.id AND pair.product_id=i.product_id AND pair.integration_id=i.id
		JOIN platform_lifecycle.episodes ep ON ep.installation_id=pair.installation_id AND ep.generation=$5
		JOIN platform_lifecycle.inbox auth ON auth.installation_id=ep.installation_id AND auth.sequence=$6
		JOIN platform_lifecycle.history h ON h.event_id=auth.event_id AND h.episode_id=ep.id
		WHERE a.amo_account_id=$1 AND pair.installation_id=$4 AND p.line='FREE'
		  AND ep.opened_at<=$7 AND (ep.closed_at IS NULL OR ep.closed_at>=$7)
		  AND h.occurred_at<=$7
		  AND (p.catalog_version IS NOT NULL OR EXISTS(
			SELECT FROM platform_lifecycle.scope s WHERE s.integration_id=i.id AND s.amo_account_id=$1))`,
		accountNumber, event.Integration, event.Product, event.Installation, event.Generation, event.AuthorizationSequence, event.AppliedAt).Scan(&account, &product)
	if errors.Is(err, pgx.ErrNoRows) {
		return wire.Receipt{}, ErrEventScope
	}
	if err != nil {
		return wire.Receipt{}, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO platform_lifecycle.widget_usage_events(
		event_id,account_id,product_id,installation_id,product_code,feature,applied_at,observed_at,source,body,generation,authorization_sequence)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT DO NOTHING`, event.EventID, account, product, event.Installation,
		event.Product, event.Feature, event.AppliedAt.UTC(), event.ObservedAt.UTC(), event.Source, raw, event.Generation, event.AuthorizationSequence)
	if err != nil {
		return wire.Receipt{}, err
	}
	if tag.RowsAffected() == 0 {
		var canonical []byte
		err = tx.QueryRow(ctx, `SELECT body FROM platform_lifecycle.widget_usage_events WHERE event_id=$1`, event.EventID).Scan(&canonical)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !bytes.Equal(canonical, raw)) {
			return wire.Receipt{}, ErrEventConflict
		}
		if err != nil {
			return wire.Receipt{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return wire.Receipt{}, err
	}
	return wire.Receipt{EventID: event.EventID, State: "recorded"}, nil
}

func (s *LifecycleStore) widgetUsage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || contentType != "application/json" || r.URL.RawQuery != "" {
		lifecycleHTTPError(w, http.StatusBadRequest, "invalid_usage_event")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, wire.MaxBody))
	if err != nil {
		lifecycleHTTPError(w, http.StatusBadRequest, "invalid_usage_event")
		return
	}
	if _, err := wire.DecodeUsageEvent(raw); err != nil {
		lifecycleHTTPError(w, http.StatusBadRequest, "invalid_usage_event")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lifecycleTimeout)
	defer cancel()
	receipt, err := s.RecordUsage(ctx, raw)
	switch {
	case errors.Is(err, errUsagePending):
		w.Header().Set("Retry-After", "1")
		lifecycleHTTPError(w, http.StatusServiceUnavailable, "usage_pending")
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
