package postgres

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	d "github.com/sk1fy/amocrm-pro/internal/services/workforce/distribution"
)

var _ d.Repository = (*Store)(nil)

func (s *Store) Claim(ctx context.Context) (d.Job, bool, error) {
	var j d.Job
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return j, false, err
	}
	defer tx.Rollback(ctx)
	var active, newest bool
	j.Token = uuid.New()
	err = tx.QueryRow(ctx, `WITH due AS (
			SELECT account_id,group_id FROM workforce_rounds
			WHERE coalesce(lease_until,run_at)<=now()
			ORDER BY coalesce(lease_until,run_at),account_id,group_id
			FOR UPDATE SKIP LOCKED LIMIT 1
		) UPDATE workforce_rounds r SET lease_token=$1,lease_until=now()+interval '60 seconds',run_at=NULL
		FROM due WHERE (r.account_id,r.group_id)=(due.account_id,due.group_id)
		RETURNING r.scope,r.group_id,r.pipeline_id,r.status_id,r.active,r.newest_first`, j.Token).
		Scan(&j.Scope, &j.GroupID, &j.PipelineID, &j.StatusID, &active, &newest)
	if errors.Is(err, pgx.ErrNoRows) {
		return j, false, nil
	}
	if err != nil {
		return j, false, err
	}
	// Finish a previous attempt before reserving any new capacity.
	err = tx.QueryRow(ctx, `SELECT event_id,lead_id,intent FROM workforce_entries
		WHERE account_id=$1 AND group_id=$2 AND state='confirming'`, j.Scope.AccountID, j.GroupID).
		Scan(&j.EventID, &j.LeadID, &j.Intent)
	if errors.Is(err, pgx.ErrNoRows) && active {
		j.EventID, j.LeadID, err = head(ctx, tx, j, newest)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return j, false, err
	}
	if err = tx.Commit(ctx); err != nil {
		return j, false, err
	}
	return j, true, nil
}

func head(ctx context.Context, tx pgx.Tx, j d.Job, newest bool) (uuid.UUID, int64, error) {
	var id uuid.UUID
	var lead int64
	order := "entered_at,event_id"
	if newest {
		order = "entered_at DESC,event_id DESC"
	}
	err := tx.QueryRow(ctx, `SELECT event_id,lead_id FROM workforce_entries WHERE account_id=$1
		AND group_id=$2 AND state='waiting' ORDER BY `+order+` LIMIT 1`, j.Scope.AccountID, j.GroupID).Scan(&id, &lead)
	return id, lead, err
}

func lockRound(ctx context.Context, tx pgx.Tx, j d.Job) (int, error) {
	var cursor int
	err := tx.QueryRow(ctx, `SELECT cursor_index FROM workforce_rounds WHERE account_id=$1 AND group_id=$2
		AND lease_token=$3 AND lease_until>clock_timestamp() AND scope=$4 FOR UPDATE`,
		j.Scope.AccountID, j.GroupID, j.Token, j.Scope).Scan(&cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, d.ErrLeaseLost
	}
	return cursor, err
}

// release preserves a wakeup received while the worker was outside SQL.
// A negative delay leaves a quiet group asleep until an event/settings edit.
func release(ctx context.Context, tx pgx.Tx, j d.Job, delay time.Duration) error {
	tag, err := tx.Exec(ctx, `UPDATE workforce_rounds SET lease_token=NULL,lease_until=NULL,
		run_at=least(run_at,CASE WHEN $4::bigint>=0 THEN now()+$4*interval '1 millisecond' END)
		WHERE account_id=$1 AND group_id=$2 AND lease_token=$3`, j.Scope.AccountID, j.GroupID, j.Token, delay.Milliseconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return d.ErrLeaseLost
	}
	return tx.Commit(ctx)
}

func (s *Store) Retry(ctx context.Context, j d.Job) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = lockRound(ctx, tx, j); err != nil {
		return err
	}
	return release(ctx, tx, j, 15*time.Second)
}

func (s *Store) currentPolicy(ctx context.Context, tx pgx.Tx, j d.Job, now time.Time) (d.Policy, error) {
	policies, err := s.policies(ctx, tx, j.Scope, now)
	if err != nil {
		return d.Policy{}, err
	}
	for _, p := range policies {
		if p.GroupID == j.GroupID {
			var denied map[int64]int64
			if err := tx.QueryRow(ctx, `SELECT denied_until FROM workforce_rounds WHERE account_id=$1 AND group_id=$2`, j.Scope.AccountID, j.GroupID).Scan(&denied); err != nil {
				return d.Policy{}, err
			}
			for i, m := range p.Members {
				if denied[m.ID] > now.Unix() {
					p.Members[i].Available = false
				}
			}
			return p, nil
		}
	}
	return d.Policy{}, nil
}

// Recheck after the reservation commit. Owner changes or edits fence the
// lease, while an exit, expired shift grant or pause invalidates the decision.
func (s *Store) CanDispatch(ctx context.Context, j d.Job) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	cursor, err := lockRound(ctx, tx, j)
	if err != nil {
		return false, err
	}
	var load map[int64]int
	err = tx.QueryRow(ctx, `SELECT r.stage_load FROM workforce_rounds r JOIN workforce_entries e USING(account_id,group_id)
		WHERE r.account_id=$1 AND r.group_id=$2 AND e.event_id=$3 AND e.state='confirming'
		AND NOT e.departed AND e.intent=$4 AND r.active`, j.Scope.AccountID, j.GroupID, j.EventID, j.Intent).Scan(&load)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now := time.Now()
	p, err := s.currentPolicy(ctx, tx, j, now)
	if err != nil {
		return false, err
	}
	if !p.Active || !p.Open || p.PipelineID != j.PipelineID || p.StatusID != j.StatusID {
		return false, nil
	}
	loc, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return false, err
	}
	stats, err := counts(ctx, tx, j.Scope, j.GroupID, now, loc, load)
	if err != nil {
		return false, err
	}
	choice := p.Choose(cursor, j.Intent.Expected.ResponsibleUserID, stats)
	return !choice.Keep && choice.UserID == j.Intent.TargetUserID && time.Now().Before(j.Intent.ValidUntil), nil
}

func (s *Store) Reserve(ctx context.Context, j d.Job, lead api.WorkforceLead, load map[int64]int) (*api.WorkforceAssignment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	cursor, err := lockRound(ctx, tx, j)
	if err != nil {
		return nil, err
	}
	if load != nil {
		_, err = tx.Exec(ctx, `UPDATE workforce_rounds SET stage_load=$3,stage_as_of=now() WHERE account_id=$1 AND group_id=$2`, j.Scope.AccountID, j.GroupID, load)
		if err != nil {
			return nil, err
		}
	}
	if j.LeadID == 0 {
		return nil, release(ctx, tx, j, -time.Second)
	}
	now := time.Now()
	policy, err := s.currentPolicy(ctx, tx, j, now)
	if err != nil {
		return nil, err
	}
	if !policy.Active || policy.PipelineID != j.PipelineID || policy.StatusID != j.StatusID {
		return nil, release(ctx, tx, j, -time.Second)
	}
	id, _, err := head(ctx, tx, j, policy.NewestFirst)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, release(ctx, tx, j, -time.Second)
	}
	if err != nil {
		return nil, err
	}
	if id != j.EventID {
		return nil, release(ctx, tx, j, 0)
	}
	if !j.Matches(lead) {
		return nil, closeWaiting(ctx, tx, j, "left", 0, cursor)
	}
	if load == nil || lead.ID != j.LeadID {
		return nil, api.ErrWorkforceInvalid
	}
	loc, err := time.LoadLocation(policy.Timezone)
	if err != nil {
		return nil, err
	}
	stats, err := counts(ctx, tx, j.Scope, j.GroupID, now, loc, load)
	if err != nil {
		return nil, err
	}
	choice := policy.Choose(cursor, lead.ResponsibleUserID, stats)
	if choice.UserID == 0 {
		// Poll at the next minute boundary for a shift start or local rollover.
		return nil, release(ctx, tx, j, now.Truncate(time.Minute).Add(time.Minute).Sub(now))
	}
	if choice.Keep {
		return nil, closeWaiting(ctx, tx, j, "kept", choice.UserID, choice.Next)
	}
	assignment := api.WorkforceAssignment{ID: uuid.New(), Expected: lead, TargetUserID: choice.UserID,
		ValidUntil: minTime(now.Add(15*time.Second), now.Truncate(time.Minute).Add(time.Minute)).UTC().Truncate(time.Microsecond)}
	tag, err := tx.Exec(ctx, `UPDATE workforce_entries SET state='confirming',user_id=$4,intent=$5,next_cursor=$6,assignment_id=$7
		WHERE account_id=$1 AND group_id=$2 AND event_id=$3 AND state='waiting'`, j.Scope.AccountID, j.GroupID, j.EventID, choice.UserID, assignment, choice.Next, assignment.ID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() != 1 {
		return nil, d.ErrLeaseLost
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &assignment, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func closeWaiting(ctx context.Context, tx pgx.Tx, j d.Job, state string, user int64, cursor int) error {
	if state == "left" {
		// A readback may precede or replace a missed exit webhook. The next
		// genuine transition into this stage must create a fresh entry.
		_, err := tx.Exec(ctx, `UPDATE workforce_positions SET pipeline_id=0,status_id=0
			WHERE account_id=$1 AND owner_id=$2 AND lead_id=$3 AND pipeline_id=$4 AND status_id=$5`,
			j.Scope.AccountID, j.Scope.OwnerID, j.LeadID, j.PipelineID, j.StatusID)
		if err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE workforce_entries SET state=$4,user_id=$5,finished_at=now()
		WHERE account_id=$1 AND group_id=$2 AND event_id=$3 AND state='waiting'`, j.Scope.AccountID, j.GroupID, j.EventID, state, user)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE workforce_rounds SET cursor_index=$3 WHERE account_id=$1 AND group_id=$2`, j.Scope.AccountID, j.GroupID, cursor)
	if err != nil {
		return err
	}
	return release(ctx, tx, j, 0)
}

func (s *Store) Finish(ctx context.Context, j d.Job, state string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = lockRound(ctx, tx, j); err != nil {
		return err
	}
	if state == "already_target" {
		state = "kept"
	}
	if state == "recipient_unavailable" {
		// A definitive rights refusal happened before dispatch. Keep the entry
		// and try the next eligible participant without consuming a turn.
		_, err = tx.Exec(ctx, `UPDATE workforce_rounds SET denied_until=denied_until||jsonb_build_object($3::text,$4::bigint)
 WHERE account_id=$1 AND group_id=$2`, j.Scope.AccountID, j.GroupID, strconv.FormatInt(j.Intent.TargetUserID, 10), time.Now().Add(time.Minute).Unix())
		if err != nil {
			return err
		}
		state = "waiting"
	}
	if state == "expired" {
		state = "waiting"
	}
	var next int
	err = tx.QueryRow(ctx, `UPDATE workforce_entries SET
			state=CASE WHEN $4='waiting' AND departed THEN 'left' ELSE $4 END,
			finished_at=CASE WHEN $4<>'waiting' OR departed THEN now() END,
			intent=NULL,user_id=CASE WHEN $4='waiting' THEN 0 ELSE user_id END
		WHERE account_id=$1 AND group_id=$2 AND event_id=$3 AND state='confirming' AND intent=$5
		RETURNING next_cursor`, j.Scope.AccountID, j.GroupID, j.EventID, state, j.Intent).Scan(&next)
	if errors.Is(err, pgx.ErrNoRows) {
		return d.ErrLeaseLost
	}
	if err != nil {
		return err
	}
	// Shadow previews the rotation but never contributes to confirmed counts.
	if state == "assigned" || state == "observed_target" || state == "shadow" {
		// Update the UI snapshot in the same commit as the outcome. The next
		// allocation always gets a new full stage scan, including manual work.
		_, err = tx.Exec(ctx, `UPDATE workforce_rounds SET cursor_index=$3,
			stage_load=CASE WHEN $4 THEN stage_load || jsonb_build_object(
				$5::text, greatest(0,coalesce((stage_load->>$5)::int,0)-1),
				$6::text, coalesce((stage_load->>$6)::int,0)+1) ELSE stage_load END
			WHERE account_id=$1 AND group_id=$2`, j.Scope.AccountID, j.GroupID, next, state != "shadow",
			strconv.FormatInt(j.Intent.Expected.ResponsibleUserID, 10), strconv.FormatInt(j.Intent.TargetUserID, 10))
		if err != nil {
			return err
		}
	}
	return release(ctx, tx, j, 0)
}
