package widgetusage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

const DeliveryJobType = "platform.lifecycle_delivery"

var ErrInvalid = errors.New("invalid widget usage proof")

type Store struct {
	pool *pgxpool.Pool
	jobs *jobs.Store
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, jobs: jobs.NewStore(pool)}
}

type Result struct {
	EventID uuid.UUID `json:"event_id"`
	State   string    `json:"state"`
}

// Record stores an idempotent feature-application proof and queues delivery.
// One fact per installation generation, feature and UTC day is sufficient.
func (s *Store) Record(ctx context.Context, event wire.UsageEvent) (Result, error) {
	if _, err := wire.DecodeUsageEvent(mustJSON(event)); err != nil {
		return Result{}, ErrInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	raw, err := json.Marshal(event)
	if err != nil {
		return Result{}, err
	}
	// Keep the cursor locked through enqueue. A reinstall or a new OAuth
	// between HTTP admission and the transaction invalidates the request.
	var start []byte
	err = tx.QueryRow(ctx, `SELECT l.body FROM platform_lifecycle_cursors c
		JOIN installations i ON i.id=c.installation_id
		JOIN integrations n ON n.id=i.integration_id
		JOIN platform_lifecycle_integrations m ON m.integration_id=n.id
		JOIN widget_activation_confirmations a ON a.installation_id=i.id AND a.generation=c.generation
		JOIN platform_lifecycle_ledger l ON l.installation_id=c.installation_id AND l.sequence=c.authorization_sequence
		WHERE i.id=$1 AND n.id=$2 AND i.account_id::text=$3 AND m.product_code=$4
			AND c.generation=$5 AND c.authorization_sequence=$6 AND NOT c.closed
			AND n.status='active' AND i.status='active' FOR SHARE OF c`,
		event.Installation, event.Integration, event.Account, event.Product, event.Generation, event.AuthorizationSequence).Scan(&start)
	if errors.Is(err, pgx.ErrNoRows) {
		return Result{}, ErrInvalid
	}
	if err != nil {
		return Result{}, err
	}
	binding, err := wire.DecodeEvent(start)
	if err != nil || event.AppliedAt.Before(binding.OccurredAt) {
		return Result{}, ErrInvalid
	}
	tag, err := tx.Exec(ctx, `INSERT INTO widget_feature_usage(
		event_id,installation_id,integration_id,account_id,product_code,feature,applied_at,observed_at,body,generation,authorization_sequence)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT DO NOTHING`, event.EventID, event.Installation, event.Integration,
		event.Account, event.Product, event.Feature, event.AppliedAt, event.ObservedAt, raw, event.Generation, event.AuthorizationSequence)
	if err != nil {
		return Result{}, err
	}
	fresh := tag.RowsAffected() == 1
	id := event.EventID
	if !fresh {
		var existing []byte
		err = tx.QueryRow(ctx, `SELECT event_id,body FROM widget_feature_usage
			WHERE event_id=$1 OR (installation_id=$2 AND generation=$3 AND product_code=$4 AND feature=$5 AND activity_date=$6)
			ORDER BY (event_id=$1) DESC LIMIT 1`, event.EventID, event.Installation, event.Generation, event.Product, event.Feature,
			event.AppliedAt.UTC().Format(time.DateOnly)).Scan(&id, &existing)
		if err != nil {
			return Result{}, err
		}
		prev, err := wire.DecodeUsageEvent(existing)
		if err != nil || prev.Installation != event.Installation || prev.Account != event.Account || prev.Integration != event.Integration ||
			(id == event.EventID && (!prev.AppliedAt.Equal(event.AppliedAt) || prev.Generation != event.Generation ||
				prev.AuthorizationSequence != event.AuthorizationSequence || prev.Feature != event.Feature || prev.Product != event.Product)) {
			return Result{}, ErrInvalid
		}
	}
	// Bind the request ID in both paths. Comparing the canonical event
	// covers account, installation, product, generation and feature.
	// RFC3339Nano preserves precision beyond PostgreSQL microseconds.
	applied := event.AppliedAt.UTC().Format(time.RFC3339Nano)
	tag, err = tx.Exec(ctx, `INSERT INTO widget_usage_receipts(request_id,event_id,authorization_sequence,applied_at_utc)
	VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, event.EventID, id, event.AuthorizationSequence, applied)
	if err != nil {
		return Result{}, err
	}
	if tag.RowsAffected() == 0 {
		var same bool
		err = tx.QueryRow(ctx, `SELECT event_id=$2 AND authorization_sequence=$3 AND applied_at_utc=$4
			FROM widget_usage_receipts WHERE request_id=$1`, event.EventID, id, event.AuthorizationSequence, applied).Scan(&same)
		if err != nil {
			return Result{}, err
		}
		if !same {
			return Result{}, ErrInvalid
		}
	}
	if !fresh {
		return Result{EventID: id, State: "recorded"}, tx.Commit(ctx)
	}
	if _, err := s.jobs.EnqueueTx(ctx, tx, jobs.EnqueueParams{
		InstallationID: &event.Installation, Type: DeliveryJobType, ResourceType: "platform_usage",
		ResourceID: event.EventID.String(), Payload: map[string]any{"event_id": event.EventID}, MaxAttempts: 8,
	}); err != nil {
		return Result{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Result{}, err
	}
	return Result{EventID: event.EventID, State: "recorded"}, nil
}

func (s *Store) MarkDelivered(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `UPDATE widget_feature_usage SET delivered_at=COALESCE(delivered_at,now()) WHERE event_id=$1`, id)
	return err
}

func (s *Store) Body(ctx context.Context, id, installation uuid.UUID) ([]byte, error) {
	var body []byte
	err := s.pool.QueryRow(ctx, `SELECT body FROM widget_feature_usage WHERE event_id=$1 AND installation_id=$2`, id, installation).Scan(&body)
	return body, err
}

func mustJSON(value any) []byte {
	raw, _ := json.Marshal(value)
	return raw
}
