package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	d "github.com/sk1fy/amocrm-pro/internal/services/workforce/distribution"
)

// Counts are derived from confirmed assignments, never from the current CRM
// owner or a truncated history page. Manual work contributes only to Stage.
func counts(ctx context.Context, tx pgx.Tx, scope api.WorkforceScope, groupID int64, now time.Time, loc *time.Location, load map[int64]int) (map[int64]d.Stats, error) {
	day, week, month := d.Periods(now, loc)
	stats := make(map[int64]d.Stats, len(load))
	for id, n := range load {
		stats[id] = d.Stats{Stage: n}
	}
	rows, err := tx.Query(ctx, `SELECT user_id,count(*) FILTER(WHERE finished_at>=$4),
			count(*) FILTER(WHERE finished_at>=$5),count(*) FILTER(WHERE finished_at>=$6)
		FROM workforce_entries WHERE account_id=$1 AND group_id=$2 AND owner_id=$3
		AND state='assigned' AND finished_at>=least($5::timestamptz,$6::timestamptz)
		GROUP BY user_id`, scope.AccountID, groupID, scope.OwnerID, day, week, month)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var rec d.Stats
		if err = rows.Scan(&id, &rec.Day, &rec.Week, &rec.Month); err != nil {
			return nil, err
		}
		rec.Stage = load[id]
		stats[id] = rec
	}
	return stats, rows.Err()
}

func (s *Store) Dashboard(ctx context.Context, scope api.WorkforceScope, groupID int64, timezone string) (d.Dashboard, error) {
	result := d.Dashboard{Queue: []d.Record{}, History: []d.Record{}, Stats: map[int64]d.Stats{}}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return result, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	var load map[int64]int
	var newest bool
	err = tx.QueryRow(ctx, `SELECT cursor_index,stage_load,stage_as_of,newest_first,
		(SELECT count(*) FROM workforce_entries WHERE account_id=$1 AND group_id=$2 AND owner_id=$4 AND finished_at IS NULL)
		FROM workforce_rounds WHERE account_id=$1 AND group_id=$2 AND scope=$3 AND retired_at IS NULL`,
		scope.AccountID, groupID, scope, scope.OwnerID).Scan(&result.Cursor, &load, &result.StageAsOf, &newest, &result.Waiting)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	result.Stats, err = counts(ctx, tx, scope, groupID, time.Now(), loc, load)
	if err != nil {
		return result, err
	}
	order := "entered_at,event_id"
	if newest {
		order = "entered_at DESC,event_id DESC"
	}
	result.Queue, err = records(ctx, tx, scope, groupID, loc, `SELECT lead_id,user_id,state,entered_at FROM workforce_entries
		WHERE account_id=$1 AND group_id=$2 AND owner_id=$3 AND finished_at IS NULL
		ORDER BY state='confirming' DESC,`+order+` LIMIT 200`)
	if err != nil {
		return result, err
	}
	result.History, err = records(ctx, tx, scope, groupID, loc, `SELECT lead_id,user_id,state,finished_at FROM workforce_entries
		WHERE account_id=$1 AND group_id=$2 AND owner_id=$3 AND finished_at IS NOT NULL
		ORDER BY finished_at DESC,event_id DESC LIMIT 200`)
	if err != nil {
		return result, err
	}
	return result, tx.Commit(ctx)
}

func records(ctx context.Context, tx pgx.Tx, scope api.WorkforceScope, groupID int64, loc *time.Location, query string) ([]d.Record, error) {
	rows, err := tx.Query(ctx, query, scope.AccountID, groupID, scope.OwnerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (d.Record, error) {
		var rec d.Record
		var at time.Time
		err := row.Scan(&rec.Lead, &rec.ID, &rec.Kind, &at)
		rec.Date = at.In(loc).Format(time.DateOnly)
		rec.Time = at.In(loc).Format("15:04")
		return rec, err
	})
}

// Keep a longer replay horizon than the maximum counter period. Never reap
// pending work or its current position, even for an indefinitely paused group.
func (s *Store) PruneDistribution(ctx context.Context) error {
	for _, q := range []string{
		`DELETE FROM workforce_receipts WHERE ctid IN (SELECT ctid FROM workforce_receipts
			WHERE received_at<now()-interval '180 days' ORDER BY received_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`,
		`DELETE FROM workforce_entries WHERE ctid IN (SELECT ctid FROM workforce_entries
			WHERE finished_at<now()-interval '180 days' ORDER BY finished_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`,
		`DELETE FROM workforce_positions WHERE ctid IN (SELECT p.ctid FROM workforce_positions p
			WHERE occurred_at<now()-interval '180 days' AND NOT EXISTS(SELECT 1 FROM workforce_entries e
				WHERE p.account_id=e.account_id AND p.lead_id=e.lead_id AND e.finished_at IS NULL)
			ORDER BY occurred_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`,
		`DELETE FROM workforce_rounds WHERE ctid IN (SELECT r.ctid FROM workforce_rounds r
			WHERE retired_at<now()-interval '180 days' AND NOT EXISTS(SELECT 1 FROM workforce_entries e
				WHERE r.account_id=e.account_id AND r.group_id=e.group_id)
			ORDER BY retired_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`,
	} {
		if _, err := s.pool.Exec(ctx, q); err != nil {
			return err
		}
	}
	return nil
}
