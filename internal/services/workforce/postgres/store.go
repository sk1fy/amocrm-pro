package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	wf "github.com/sk1fy/amocrm-pro/internal/services/workforce"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/distribution"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/schedule"
)

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool} }

var _ wf.Repository = (*Store)(nil)

type querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func read(ctx context.Context, q querier, account int64, product string) (wf.State, error) {
	var st wf.State
	err := q.QueryRow(ctx, `SELECT scope,timezone,version,config,draft,enabled_at,directory,refreshed_at,linked_scope,linked_until
 FROM workforce_products WHERE account_id=$1 AND product=$2`, account, product).
		Scan(&st.Scope, &st.Timezone, &st.Version, &st.Config, &st.Draft, &st.Enabled, &st.Directory, &st.Refreshed, &st.Linked, &st.LinkedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return wf.State{}, nil
	}
	return st, err
}
func (s *Store) Read(ctx context.Context, account int64, product string) (wf.State, error) {
	return read(ctx, s.pool, account, product)
}

// Serialize first publication as well as later changes for both products in
// an account. Queue workers read only committed schedules and never need this lock.
func lockAccount(ctx context.Context, tx pgx.Tx, account int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, account)
	return err
}
func (s *Store) Apply(ctx context.Context, v wf.Change) (int64, error) {
	c, st := v.Command, v.Updated
	scope := c.Actor.Scope
	if scope != st.Scope {
		return 0, api.ErrWorkforceDenied
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err = lockAccount(ctx, tx, scope.AccountID); err != nil {
		return 0, err
	}
	data, err := json.Marshal(struct {
		UserID  int64
		Action  string
		Version int64
		Config  json.RawMessage
	}{c.Actor.UserID, c.Action, c.Version, c.Config})
	if err != nil {
		return 0, err
	}
	digest := sha256.Sum256(data)
	var ver int64
	var match bool
	err = tx.QueryRow(ctx, `SELECT version,fingerprint=$5 FROM workforce_commands WHERE account_id=$1 AND installation_id=$2 AND generation=$3 AND command_id=$4`, scope.AccountID, scope.InstallationID, scope.Generation, c.ID, digest[:]).Scan(&ver, &match)
	if err == nil {
		if !match {
			return 0, api.ErrWorkforceConflict
		}
		return ver, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	old, err := read(ctx, tx, scope.AccountID, scope.Product)
	if err != nil {
		return 0, err
	}
	if wf.SameProduct(old.Scope, scope) {
		if old.Version != c.Version || old.Scope.AuthorizationSequence > scope.AuthorizationSequence {
			return 0, api.ErrWorkforceConflict
		}
	} else if c.Version != 0 || old.Scope.InstallationID == scope.InstallationID && old.Scope.Generation > scope.Generation {
		return 0, api.ErrWorkforceConflict
	}
	ver = c.Version + 1
	if st.Enabled == nil {
		st.Enabled = map[int64]time.Time{}
	}
	_, err = tx.Exec(ctx, `INSERT INTO workforce_products(account_id,product,scope,timezone,version,config,draft,enabled_at,directory,linked_scope,linked_until)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
 ON CONFLICT (account_id,product) DO UPDATE SET scope=excluded.scope, timezone=excluded.timezone,version=excluded.version,
 config=excluded.config,draft=excluded.draft,enabled_at=excluded.enabled_at,directory=excluded.directory,
 linked_scope=excluded.linked_scope,linked_until=excluded.linked_until,refreshed_at=now(),updated_at=now()`,
		scope.AccountID, scope.Product, scope, st.Timezone, ver, st.Config, st.Draft, st.Enabled, st.Directory, st.Linked, st.LinkedUntil)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO workforce_commands(account_id,installation_id,generation,product,command_id,actor_id,action,fingerprint,version)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, scope.AccountID, scope.InstallationID, scope.Generation, scope.Product, c.ID, c.Actor.UserID, c.Action, digest[:], ver)
	if err != nil {
		return 0, err
	}
	if scope.Product == api.DistributionProduct {
		err = s.WakeDistribution(ctx, tx, scope)
	} else if c.Action != "draft" {
		_, err = tx.Exec(ctx, `INSERT INTO workforce_publications(account_id,installation_id,generation,version,author_id,config)
 VALUES($1,$2,$3,$4,$5,$6)`, scope.AccountID, scope.InstallationID, scope.Generation, ver, c.Actor.UserID, st.Config)
		if err == nil {
			// Only linked groups are affected. Re-evaluate against the latest published state.
			_, err = tx.Exec(ctx, `UPDATE workforce_rounds SET run_at=now(),lease_until=NULL,lease_token=NULL
 WHERE account_id=$1 AND active AND group_id IN (
 SELECT (g->>'id')::bigint FROM workforce_products p, jsonb_array_elements(p.config->'groups') g
 WHERE p.account_id=$1 AND p.product=$2 AND (g->>'linked')::boolean)`, scope.AccountID, api.DistributionProduct)
		}
	}
	if err != nil {
		return 0, err
	}
	return ver, tx.Commit(ctx)
}

func (s *Store) Refresh(ctx context.Context, scope api.WorkforceScope, linked *api.WorkforceScope, ref *api.WorkforceReferences, rebind bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockAccount(ctx, tx, scope.AccountID); err != nil {
		return err
	}
	st, err := read(ctx, tx, scope.AccountID, scope.Product)
	if err != nil {
		return err
	}
	if !wf.SameProduct(st.Scope, scope) || st.Scope.AuthorizationSequence > scope.AuthorizationSequence || !rebind && scope != st.Scope {
		return api.ErrWorkforceDenied
	}
	if rebind && st.Scope == scope {
		return nil
	}
	if ref != nil {
		st.Directory = wf.Users(*ref)
		st.Timezone = ref.Timezone
		st.Refreshed = time.Now()
	}
	_, err = tx.Exec(ctx, `UPDATE workforce_products SET scope=$3,linked_scope=$4,linked_until=CASE WHEN $4::jsonb IS NULL THEN NULL ELSE now()+interval '1 minute' END,
 directory=$5,timezone=$6,refreshed_at=$7 WHERE account_id=$1 AND product=$2`, scope.AccountID, scope.Product, scope, linked, st.Directory, st.Timezone, st.Refreshed)
	if err != nil {
		return err
	}
	if rebind {
		if err = s.WakeDistribution(ctx, tx, scope); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) policies(ctx context.Context, tx pgx.Tx, scope api.WorkforceScope, now time.Time) ([]distribution.Policy, error) {
	st, err := read(ctx, tx, scope.AccountID, api.DistributionProduct)
	if err != nil || st.Scope != scope || scope.OwnerID == uuid.Nil {
		return nil, err
	}
	loc, err := time.LoadLocation(st.Timezone)
	if err != nil {
		return nil, err
	}
	var rules wf.Rules
	if err = json.Unmarshal(st.Config, &rules); err != nil {
		return nil, err
	}
	var shifts map[int64]bool
	if st.Linked != nil && st.LinkedUntil != nil && now.Before(*st.LinkedUntil) {
		source, e := read(ctx, tx, scope.AccountID, api.ScheduleProduct)
		if e != nil {
			return nil, e
		}
		if source.Scope == *st.Linked {
			var cal schedule.Config
			if err = json.Unmarshal(source.Config, &cal); err != nil {
				return nil, err
			}
			if cal.Shared {
				shifts = cal.Availability(now.In(loc))
			}
		}
	}
	return rules.Policies(now.In(loc), st.Enabled, st.Directory, shifts), nil
}
func (s *Store) Prune(ctx context.Context) error {
	for _, q := range []string{
		`DELETE FROM workforce_commands WHERE ctid IN (SELECT ctid FROM workforce_commands WHERE created_at<now()-interval '180 days' LIMIT 1000)`,
		`DELETE FROM workforce_publications WHERE ctid IN (SELECT ctid FROM workforce_publications WHERE published_at<now()-interval '180 days' LIMIT 1000)`,
	} {
		if _, err := s.pool.Exec(ctx, q); err != nil {
			return err
		}
	}
	return s.PruneDistribution(ctx)
}
