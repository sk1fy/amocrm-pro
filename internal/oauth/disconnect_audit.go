package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// DisconnectCompletion runs in the job transaction. ConfirmDisconnect already
// records a confirmed removal atomically with the installation and ledger.
func DisconnectCompletion(ctx context.Context, tx jobs.TxExecutor, job jobs.Job, result json.RawMessage) error {
	var r disconnectOutcome
	if err := json.Unmarshal(result, &r); err != nil {
		return err
	}
	switch r.Outcome {
	case DisconnectOutcomeAccessRetained, DisconnectOutcomeOAuthRevoked, DisconnectOutcomeSuperseded:
		return recordDisconnectOutcome(ctx, tx, job, "disconnect."+r.Outcome, r.Reason)
	case DisconnectOutcomeReview:
		return recordDisconnectOutcome(ctx, tx, job, "disconnect.review", r.Reason)
	}
	return nil
}

func DisconnectFailure(ctx context.Context, tx jobs.TxExecutor, job jobs.Job, failure jobs.Failure, status jobs.Status) error {
	if status != jobs.StatusDead && status != jobs.StatusFailed {
		return nil
	}
	return recordDisconnectOutcome(ctx, tx, job, "disconnect.review", failure.Code)
}

func recordDisconnectOutcome(ctx context.Context, tx jobs.TxExecutor, job jobs.Job, action, reason string) error {
	// A final lease can expire after closing the episode, or after new OAuth.
	// In neither case should the operator be asked to check the new access.
	var seq int64
	if job.ResourceID != nil {
		seq, _ = strconv.ParseInt(*job.ResourceID, 10, 64)
	}
	rowTx, ok := tx.(interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	})
	if !ok {
		return errors.New("disconnect audit requires a transaction")
	}
	var actualAction string
	err := rowTx.QueryRow(ctx, `
		INSERT INTO audit_log
		(installation_id,actor_type,action,object_type,object_id,metadata)
		SELECT i.id,'worker',CASE WHEN i.status='uninstalled' OR EXISTS (
			SELECT FROM platform_lifecycle_ledger l WHERE l.installation_id=i.id
			AND l.sequence > $3::bigint AND l.reason IN ('oauth_insert','oauth_upsert')
		) THEN 'disconnect.superseded' ELSE $4 END,'installation',i.id::text,
		jsonb_strip_nulls(jsonb_build_object('check_id',$2::uuid,'reason',$5::text))
		FROM installations i WHERE i.id=$1 AND NOT EXISTS (
			SELECT FROM platform_lifecycle_ledger WHERE installation_id=i.id
			AND evidence_id=$2 AND reason='amo_disconnect_confirmed'
		) RETURNING action`, job.InstallationID, job.ID, seq, action, reason).Scan(&actualAction)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if job.InstallationID == nil {
		return nil
	}
	var signal disconnectSignal
	if len(job.Payload) > 0 {
		_ = json.Unmarshal(job.Payload, &signal)
	}
	generation := signal.Generation
	if generation < 1 {
		if err := rowTx.QueryRow(ctx, `SELECT generation FROM platform_lifecycle_cursors WHERE installation_id=$1`, *job.InstallationID).Scan(&generation); err != nil {
			return err
		}
	}
	kind := wire.DiagnosticDisconnectReview
	switch actualAction {
	case "disconnect.access_retained":
		kind = wire.DiagnosticDisconnectAccessRetained
	case "disconnect.oauth_revoked":
		kind = wire.DiagnosticDisconnectOAuthRevoked
	case "disconnect.superseded":
		kind = wire.DiagnosticDisconnectSuperseded
	}
	var checkID *uuid.UUID
	if job.ID != uuid.Nil {
		id := job.ID
		checkID = &id
	}
	received := job.CreatedAt
	if received.IsZero() {
		received = time.Now().UTC()
	}
	return corelifecycle.RecordDisconnectResult(ctx, tx, *job.InstallationID, generation, checkID, received, kind, reason)
}
