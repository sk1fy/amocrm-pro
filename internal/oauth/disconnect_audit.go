package oauth

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/sk1fy/amocrm-pro/internal/jobs"
)

// DisconnectCompletion runs in the job transaction. ConfirmDisconnect already
// records a confirmed removal atomically with the installation and ledger.
func DisconnectCompletion(ctx context.Context, tx jobs.TxExecutor, job jobs.Job, result json.RawMessage) error {
	var r struct {
		Outcome string `json:"outcome"`
	}
	if err := json.Unmarshal(result, &r); err != nil {
		return err
	}
	switch r.Outcome {
	case "access_retained", "superseded":
		return recordDisconnectOutcome(ctx, tx, job, "disconnect."+r.Outcome)
	}
	return nil
}

func DisconnectFailure(ctx context.Context, tx jobs.TxExecutor, job jobs.Job, _ jobs.Failure, status jobs.Status) error {
	if status != jobs.StatusDead && status != jobs.StatusFailed {
		return nil
	}
	return recordDisconnectOutcome(ctx, tx, job, "disconnect.review")
}

func recordDisconnectOutcome(ctx context.Context, tx jobs.TxExecutor, job jobs.Job, action string) error {
	// A final lease can expire after closing the episode, or after new OAuth.
	// In neither case should the operator be asked to check the new access.
	var seq int64
	if job.ResourceID != nil {
		seq, _ = strconv.ParseInt(*job.ResourceID, 10, 64)
	}
	_, err := tx.Exec(ctx, `INSERT INTO audit_log
		(installation_id,actor_type,action,object_type,object_id,metadata)
		SELECT i.id,'worker',CASE WHEN i.status='uninstalled' OR EXISTS (
			SELECT FROM platform_lifecycle_ledger l WHERE l.installation_id=i.id
			AND l.sequence > $3::bigint AND l.reason IN ('oauth_insert','oauth_upsert')
		) THEN 'disconnect.superseded' ELSE $4 END,'installation',i.id::text,
		jsonb_build_object('check_id',$2::uuid)
		FROM installations i WHERE i.id=$1 AND NOT EXISTS (
			SELECT FROM platform_lifecycle_ledger WHERE installation_id=i.id
			AND evidence_id=$2 AND reason='amo_disconnect_confirmed'
		)`, job.InstallationID, job.ID, seq, action)
	return err
}
