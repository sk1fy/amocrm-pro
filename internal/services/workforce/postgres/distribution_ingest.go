package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	d "github.com/sk1fy/amocrm-pro/internal/services/workforce/distribution"
)

// WakeDistribution is called in the settings transaction. Lock rounds in the
// same order as admission, then fence any executor holding obsolete settings.
func (s *Store) WakeDistribution(ctx context.Context, tx pgx.Tx, scope api.WorkforceScope) error {
	if scope.Product != api.DistributionProduct || scope.AccountID <= 0 {
		return api.ErrWorkforceInvalid
	}
	policies, err := s.policies(ctx, tx, scope, time.Now())
	if err != nil {
		return err
	}
	if scope.OwnerID == uuid.Nil {
		policies = nil
	}
	return syncRounds(ctx, tx, scope, policies)
}

func syncRounds(ctx context.Context, tx pgx.Tx, scope api.WorkforceScope, policies []d.Policy) error {
	type previous struct {
		group, pipeline, status int64
		scope                   api.WorkforceScope
	}
	rows, err := tx.Query(ctx, `SELECT group_id,pipeline_id,status_id,scope FROM workforce_rounds
		WHERE account_id=$1 AND retired_at IS NULL ORDER BY group_id FOR UPDATE`, scope.AccountID)
	if err != nil {
		return err
	}
	old, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (previous, error) {
		var p previous
		err := r.Scan(&p.group, &p.pipeline, &p.status, &p.scope)
		return p, err
	})
	if err != nil {
		return err
	}
	byID := make(map[int64]d.Policy, len(policies))
	for _, p := range policies {
		byID[p.GroupID] = p
	}
	for _, r := range old {
		p, exists := byID[r.group]
		if exists && r.scope == scope && r.pipeline == p.PipelineID && r.status == p.StatusID {
			continue
		}
		if r.scope == scope {
			var pending bool
			err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workforce_entries WHERE account_id=$1 AND group_id=$2 AND finished_at IS NULL)`, scope.AccountID, r.group).Scan(&pending)
			if err != nil {
				return err
			}
			if pending {
				return api.ErrWorkforceConflict
			}
		}
		// Never replay an assignment from a previous owner or installation.
		_, err = tx.Exec(ctx, `UPDATE workforce_entries SET state=CASE WHEN state='confirming' THEN 'unconfirmed' ELSE 'left' END,
			finished_at=now(),intent=NULL WHERE account_id=$1 AND group_id=$2 AND finished_at IS NULL`, scope.AccountID, r.group)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE workforce_rounds SET active=false,retired_at=now(),run_at=NULL,lease_token=NULL,lease_until=NULL,
			cursor_index=0,stage_load='{}',stage_as_of=NULL WHERE account_id=$1 AND group_id=$2`, scope.AccountID, r.group)
		if err != nil {
			return err
		}
	}
	for _, p := range policies {
		_, err = tx.Exec(ctx, `INSERT INTO workforce_rounds(account_id,group_id,scope,pipeline_id,status_id,active,enabled_at,newest_first,run_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,now())
			ON CONFLICT(account_id,group_id) DO UPDATE SET scope=excluded.scope,pipeline_id=excluded.pipeline_id,
			status_id=excluded.status_id,active=excluded.active,enabled_at=excluded.enabled_at,newest_first=excluded.newest_first,
			denied_until='{}',retired_at=NULL,run_at=now(),lease_token=NULL,lease_until=NULL`, scope.AccountID, p.GroupID, scope, p.PipelineID, p.StatusID, p.Active, p.EnabledAt, p.NewestFirst)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Ingest(ctx context.Context, scope api.WorkforceScope, event api.WorkforceEvent) error {
	if scope.Product != api.DistributionProduct || scope.AccountID <= 0 || scope.OwnerID == uuid.Nil ||
		event.ID == uuid.Nil || event.LeadID <= 0 || event.OccurredAt.IsZero() {
		return api.ErrWorkforceInvalid
	}
	transition := false
	switch event.Kind {
	case "add", "status":
		if event.PipelineID <= 0 || event.StatusID <= 0 {
			return api.ErrWorkforceInvalid
		}
		transition = true
	case "delete":
		event.PipelineID, event.StatusID = 0, 0
		transition = true
	case "responsible", "update", "reconcile":
	default:
		return api.ErrWorkforceInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// The same CRM fact may have a different delivery timestamp after retry.
	event.ReceivedAt = time.Time{}
	event.OccurredAt = event.OccurredAt.UTC()
	tag, err := tx.Exec(ctx, `INSERT INTO workforce_receipts(account_id,owner_id,event_id,event)
		VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, scope.AccountID, scope.OwnerID, event.ID, event)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var equal bool
		err = tx.QueryRow(ctx, `SELECT event=$4 FROM workforce_receipts WHERE account_id=$1 AND owner_id=$2 AND event_id=$3`,
			scope.AccountID, scope.OwnerID, event.ID, event).Scan(&equal)
		if err != nil {
			return err
		}
		if !equal {
			return api.ErrWorkforceConflict
		}
		return tx.Commit(ctx)
	}
	// Position changes and entry creation are serialized within an account,
	// including concurrent delivery of add/status for the same lead.
	rows, err := tx.Query(ctx, `SELECT group_id FROM workforce_rounds WHERE account_id=$1 AND scope=$2 AND retired_at IS NULL
		ORDER BY group_id FOR UPDATE`, scope.AccountID, scope)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return tx.Commit(ctx)
	}
	if transition {
		if err = admitTransition(ctx, tx, scope, event); err != nil {
			return err
		}
	}
	// A transfer or manual update can free capacity on another stage. Do not
	// replace the lease token of a running round. Its completion preserves wakeups.
	_, err = tx.Exec(ctx, `UPDATE workforce_rounds r SET run_at=least(run_at,now()) WHERE account_id=$1 AND scope=$2 AND active
		AND ((pipeline_id=$3 AND status_id=$4) OR status_id=$5 OR (($3=0 OR $4=0) AND EXISTS(SELECT 1 FROM workforce_entries e
			WHERE e.account_id=r.account_id AND e.group_id=r.group_id AND e.finished_at IS NULL)))`,
		scope.AccountID, scope, event.PipelineID, event.StatusID, event.OldStatusID)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func admitTransition(ctx context.Context, tx pgx.Tx, scope api.WorkforceScope, event api.WorkforceEvent) error {
	var pipeline, status int64
	var at time.Time
	err := tx.QueryRow(ctx, `SELECT pipeline_id,status_id,occurred_at FROM workforce_positions
		WHERE account_id=$1 AND owner_id=$2 AND lead_id=$3`, scope.AccountID, scope.OwnerID, event.LeadID).Scan(&pipeline, &status, &at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	// For second-resolution timestamps accept an explicit transition from the
	// observed stage. A late creation event cannot overwrite a newer position.
	if !at.IsZero() && (event.OccurredAt.Before(at) || event.Kind == "add" ||
		(event.OccurredAt.Equal(at) && event.Kind == "status" && event.OldStatusID != status)) {
		return nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO workforce_positions(account_id,owner_id,lead_id,pipeline_id,status_id,occurred_at)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (account_id,owner_id,lead_id) DO UPDATE
		SET pipeline_id=excluded.pipeline_id,status_id=excluded.status_id,occurred_at=excluded.occurred_at`,
		scope.AccountID, scope.OwnerID, event.LeadID, event.PipelineID, event.StatusID, event.OccurredAt)
	if err != nil {
		return err
	}
	if pipeline == event.PipelineID && status == event.StatusID {
		return nil
	}
	_, err = tx.Exec(ctx, `UPDATE workforce_entries SET departed=true,
		state=CASE WHEN state='waiting' THEN 'left' ELSE state END,
		finished_at=CASE WHEN state='waiting' THEN now() END
		WHERE account_id=$1 AND owner_id=$2 AND lead_id=$3 AND finished_at IS NULL`, scope.AccountID, scope.OwnerID, event.LeadID)
	if err != nil {
		return err
	}
	if event.Kind == "delete" || (event.Kind == "status" && event.StatusID == event.OldStatusID) {
		return nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO workforce_entries(account_id,owner_id,group_id,event_id,lead_id,entered_at,state)
		SELECT account_id,$2,group_id,$3,$4,$5,'waiting' FROM workforce_rounds
		WHERE account_id=$1 AND scope=$6 AND active AND pipeline_id=$7 AND status_id=$8 AND enabled_at<=$5`,
		scope.AccountID, scope.OwnerID, event.ID, event.LeadID, event.OccurredAt, scope, event.PipelineID, event.StatusID)
	return err
}
