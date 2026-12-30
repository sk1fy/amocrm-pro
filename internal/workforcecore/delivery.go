package workforcecore

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/webhook"
)

type ingestFunc func(context.Context, api.WorkforceScope, api.WorkforceEvent) error

// Deliver runs independently of Core job slots. The immutable receipt ID is the
// product inbox key even after a lease takeover or a lost acknowledgement.
func (a *Adapter) Deliver(ctx context.Context, ingest ingestFunc) {
	if ingest == nil {
		return
	}
	for ctx.Err() == nil {
		tick, cancel := context.WithTimeout(ctx, 20*time.Second)
		worked, err := a.deliverOne(tick, ingest)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Error("workforce webhook delivery failed")
		}
		if !worked || err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}

func (a *Adapter) deliverOne(ctx context.Context, ingest ingestFunc) (bool, error) {
	var id, installation uuid.UUID
	var fence int
	var body []byte
	err := a.pool.QueryRow(ctx, `WITH next AS (
 SELECT id FROM webhook_consumer_receipts
 WHERE consumer_id='core-workforce-v1' AND state='pending' AND workforce_ready_at<=now()
 ORDER BY workforce_ready_at,created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED)
 UPDATE webhook_consumer_receipts r SET workforce_attempt=r.workforce_attempt+1,
 workforce_ready_at=clock_timestamp()+interval '45 seconds'
 FROM next WHERE r.id=next.id
 RETURNING r.id,r.installation_id,r.workforce_attempt,r.frozen_payload`).Scan(&id, &installation, &fence, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s, event, err := decodeEvent(id, installation, body)
	if err == nil {
		if _, err = a.check(ctx, s); err == nil {
			err = ingest(ctx, s, event)
		}
	}
	state, reason := "processed", "delivered"
	switch code := api.ErrorCode(err); {
	case err == nil:
	case code == api.PermissionDenied:
		state, reason = "ignored", "access_revoked"
	case code == api.Conflict:
		state, reason = "blocked", "inbox_conflict"
	case code == api.InvalidArgument:
		state, reason = "blocked", "invalid_event"
	case fence >= 16:
		state, reason = "blocked", "delivery_exhausted"
	default:
		state, reason = "pending", "retry"
	}
	if state == "blocked" {
		slog.Warn("workforce webhook delivery blocked", "receipt_id", id, "code", reason)
	}
	delay := 1 << min(fence, 8)
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	tag, saveErr := a.pool.Exec(record, `UPDATE webhook_consumer_receipts SET state=$3,disposition=$4,
 finished_at=CASE WHEN $3='pending' THEN NULL ELSE now() END,
 workforce_ready_at=CASE WHEN $3='pending' THEN now()+$5::integer*interval '1 second' ELSE NULL END
 WHERE id=$1 AND workforce_attempt=$2 AND state='pending' AND workforce_ready_at>clock_timestamp()`, id, fence, state, reason, delay)
	if saveErr != nil {
		return true, saveErr
	}
	if tag.RowsAffected() != 1 {
		return true, errors.New("workforce delivery lease lost")
	}
	return true, nil
}

func decodeEvent(id, installation uuid.UUID, body []byte) (api.WorkforceScope, api.WorkforceEvent, error) {
	var frozen struct {
		api.WorkforceScope
		OwnerSince time.Time
	}
	var event api.WorkforceEvent
	var f webhook.FrozenConsumer
	if json.Unmarshal(body, &f) != nil || f.ReceiptID != id || f.ConsumerID != webhook.WorkforceConsumer ||
		f.Event.InstallationID != installation || f.Event.EntityType != "leads" || f.Event.EntityID == nil || *f.Event.EntityID <= 0 ||
		json.Unmarshal(f.Scope, &frozen) != nil || frozen.InstallationID != installation || frozen.OwnerSince.IsZero() || f.Event.ReceivedAt.IsZero() {
		return api.WorkforceScope{}, event, api.ErrWorkforceInvalid
	}
	s := frozen.WorkforceScope
	var fields map[string]any
	if json.Unmarshal(f.Event.Payload, &fields) != nil {
		return s, event, api.ErrWorkforceInvalid
	}
	field := func(name string) int64 {
		text, _ := fields[name].(string)
		value, err := strconv.ParseInt(text, 10, 64)
		if err != nil || value <= 0 {
			return 0
		}
		return value
	}
	event = api.WorkforceEvent{ID: id, Kind: f.Event.EventType, LeadID: *f.Event.EntityID, PipelineID: field("pipeline_id"),
		StatusID: field("status_id"), OldStatusID: field("old_status_id"), ResponsibleUserID: field("responsible_user_id"),
		ReceivedAt: f.Event.ReceivedAt.UTC()}
	// A restore refreshes stage load. It is not a new qualifying entry.
	if event.Kind == "restore" {
		event.Kind = "reconcile"
	}
	if f.Event.EventAt != nil {
		event.OccurredAt = f.Event.EventAt.UTC()
		if event.OccurredAt.Before(frozen.OwnerSince) {
			event.Kind = "reconcile"
		}
	}
	// Wake the queue for incomplete notifications without inventing an entry
	// timestamp or inferring a historical transition from the current GET.
	if event.Kind == "add" || event.Kind == "status" {
		if event.PipelineID == 0 || event.StatusID == 0 || event.OccurredAt.IsZero() ||
			(event.Kind == "status" && (event.OldStatusID == 0 || event.OldStatusID == event.StatusID)) {
			event.Kind = "reconcile"
		}
	}
	if event.OccurredAt.IsZero() {
		event.OccurredAt = event.ReceivedAt
	}
	return s, event, nil
}
