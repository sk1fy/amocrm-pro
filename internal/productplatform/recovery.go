package productplatform

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// Preflight is advisory. The event transaction checks the actual binding again.
func (s *LifecycleStore) legacyCheck(w http.ResponseWriter, r *http.Request) {
	var q wire.LegacyCheck
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, wire.MaxBody))
	if r.Method != "POST" || media != "application/json" || r.URL.RawQuery != "" || err != nil || wire.Decode(raw, &q) != nil || q.Account <= 0 || q.Integration == uuid.Nil || !wire.RecoveryProduct(q.Product) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lifecycleTimeout)
	defer cancel()
	var decision wire.LegacyDecision
	err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_lifecycle.integrations i
 JOIN platform_lifecycle.products p ON p.id=i.product_id WHERE i.id=$1 AND p.code=$2 AND p.catalog_version IS NOT NULL
 AND p.availability IN ('active','pilot') AND NOT EXISTS(
 SELECT FROM platform_lifecycle.account_products ap JOIN platform_lifecycle.accounts a ON a.id=ap.account_id
 WHERE ap.product_id=p.id AND a.amo_account_id=$3))`, q.Integration, q.Product, q.Account).Scan(&decision.Allowed)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	writeLifecycleJSON(w, 200, decision)
}

// lockStream has already serialized every writer to this inbox. Repeat the
// gap check here, even if Core saw no pending events during its earlier poll.
func checkRecoveryEvent(ctx context.Context, tx pgx.Tx, c stream, e wire.Event, product string) error {
	if !wire.RecoveryProduct(product) || e.Sequence < c.sequence || e.Sequence > c.sequence+1 {
		return ErrEventConflict
	}
	var pending bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_lifecycle.inbox WHERE installation_id=$1 AND sequence>$2)`, e.Installation, c.sequence).Scan(&pending)
	if err != nil {
		return err
	}
	if pending {
		return ErrEventConflict
	}
	var ok bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_lifecycle.integrations i JOIN platform_lifecycle.products p ON p.id=i.product_id
 WHERE i.id=$1 AND p.code=$2 AND p.catalog_version IS NOT NULL
 AND (NOT $3::boolean OR p.availability IN ('active','pilot')))`, e.Integration, product, e.Kind == wire.Installed).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrEventScope
	}
	return nil
}

func confirmRecoveryEvent(ctx context.Context, tx pgx.Tx, e wire.Event, product string) error {
	account, err := wire.AccountID(e.Account)
	if err != nil {
		return err
	}
	var ok bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_lifecycle.cursors c
 JOIN platform_lifecycle.inbox b ON b.installation_id=c.installation_id AND b.sequence=c.sequence
 JOIN platform_lifecycle.account_products ap ON ap.installation_id=c.installation_id
 JOIN platform_lifecycle.accounts a ON a.id=ap.account_id
 JOIN platform_lifecycle.products p ON p.id=ap.product_id
 WHERE c.installation_id=$1 AND c.sequence=$2 AND c.generation=$3 AND b.event_id=$4
 AND ap.integration_id=$5 AND a.amo_account_id=$6 AND p.code=$7
 AND (NOT $8::boolean OR c.effective_authorization='authorized'))`, e.Installation, e.Sequence, e.Generation, e.ID, e.Integration, account, product, e.Kind == wire.Installed).Scan(&ok)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !ok {
		return ErrEventConflict
	}
	return nil
}
