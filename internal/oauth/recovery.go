package oauth

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
)

// RunRefreshRecovery first retries local persistence, never the remote exchange.
// Only the worker reconciles abandoned claims. The grace period allows a live
// owner in another process to finish persisting its rotated credentials.
func (p *TokenProvider) RunRefreshRecovery(ctx context.Context, logger *slog.Logger, worker bool) {
	var previous map[uuid.UUID]uuid.UUID
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			p.retryPending(ctx, logger)
			if worker {
				pass, cancel := context.WithTimeout(ctx, 10*time.Second)
				var err error
				previous, err = p.observeAbandoned(pass, previous)
				if err != nil {
					logger.Warn("widget refresh reconciliation failed", "error", err)
				}
				cancel()
			}
		}
	}
}

func (p *TokenProvider) retryPending(ctx context.Context, logger *slog.Logger) {
	p.mu.Lock()
	ids := make(map[uuid.UUID]int64, len(p.pending))
	for id, item := range p.pending {
		ids[id] = item.observedVersion
	}
	p.mu.Unlock()
	for id, version := range ids {
		if ctx.Err() != nil {
			return
		}
		if item, ok := p.pendingToken(id, version); ok {
			if _, err := p.persistRotated(ctx, id, item); err != nil {
				logger.Warn("pending OAuth persistence failed", "installation_id", id)
			}
		}
	}
}

const abandonedRefresh = `c.lease_token IS NOT NULL AND c.lease_until < now()-interval '10 minutes'
 AND c.expires_at < now() AND a.status='active' AND i.status='active'
 AND i.code IN ('rkrs_compact_fields','rkrs_dynamic_fields','rkrs_client_avatar')`

// Require consecutive healthy observations of the same lease. On database
// recovery every owner gets another chance to flush before a decision.
func (p *TokenProvider) observeAbandoned(ctx context.Context, previous map[uuid.UUID]uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	rows, err := p.pool.Query(ctx, `SELECT a.id,c.lease_token FROM oauth_credentials c JOIN installations a ON a.id=c.installation_id
 JOIN integrations i ON i.id=a.integration_id WHERE `+abandonedRefresh+` ORDER BY c.lease_until LIMIT 50`)
	if err != nil {
		return nil, err
	}
	type claim struct{ ID, Lease uuid.UUID }
	claims, err := pgx.CollectRows(rows, pgx.RowToStructByPos[claim])
	if err != nil {
		return nil, err
	}
	next := make(map[uuid.UUID]uuid.UUID)
	var failures error
	for _, c := range claims {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if previous[c.ID] == c.Lease {
			failures = errors.Join(failures, p.reconcileRefresh(ctx, c.ID, c.Lease))
		} else {
			next[c.ID] = c.Lease
		}
	}
	return next, failures
}

func (p *TokenProvider) reconcileRefresh(ctx context.Context, id, lease uuid.UUID) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = rollbackTokenTransaction(tx) }()
	inst, err := corelifecycle.LockInstallation(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var version int64
	err = tx.QueryRow(ctx, `SELECT c.token_version FROM oauth_credentials c JOIN installations a ON a.id=c.installation_id
 JOIN integrations i ON i.id=a.integration_id WHERE a.id=$1 AND c.lease_token=$2 AND `+abandonedRefresh+` FOR UPDATE OF c`, id, lease).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, ok := p.pendingToken(id, version); ok {
		return nil
	}
	// Keep the original grant fenced against a second exchange. Only its
	// owner can commit a late response for the same version and lease.
	if _, err = tx.Exec(ctx, `UPDATE installations SET status='reauth_required',updated_at=now() WHERE id=$1`, id); err != nil {
		return err
	}
	if err = p.recordReauth(ctx, tx, inst, "refresh_uncertain"); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO audit_log(installation_id,actor_type,action,object_type,object_id,metadata)
 VALUES($1,'worker','oauth.refresh_abandoned','installation',$1::uuid::text,jsonb_build_object('token_version',$2::bigint,
 'revision',(SELECT extract(epoch from updated_at) FROM installations WHERE id=$1),
 'sequence',COALESCE((SELECT sequence FROM platform_lifecycle_cursors WHERE installation_id=$1),0)))`, id, version); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

var errRotatedExpired = errors.New("rotated access token expired before persistence")

// The credential row is already locked and the exact lease/version checked.
// NOWAIT avoids waiting on a concurrent callback holding the installation lock.
// Only reverse the worker's own transition, never a later administrative change.
func (p *TokenProvider) restoreLateRotation(ctx context.Context, tx pgx.Tx, c credential) error {
	var i corelifecycle.Installation
	var recoverable bool
	err := tx.QueryRow(ctx, `SELECT a.id,a.integration_id,a.account_id,a.status,n.status,
 EXISTS(SELECT FROM audit_log l WHERE l.installation_id=a.id AND l.action='oauth.refresh_abandoned'
 AND (l.metadata->>'revision')::numeric=extract(epoch from a.updated_at) AND l.metadata->>'token_version'=$2::bigint::text
 AND l.metadata->>'sequence'=COALESCE((SELECT sequence FROM platform_lifecycle_cursors WHERE installation_id=a.id AND NOT closed),0)::text)
 AND NOT EXISTS(SELECT FROM platform_lifecycle_diagnostic_ledger d WHERE d.installation_id=a.id
 AND d.created_at>=a.updated_at AND d.kind IN ('disconnect_received','disconnect_oauth_revoked'))
 FROM installations a JOIN integrations n ON n.id=a.integration_id WHERE a.id=$1
 FOR SHARE OF n NOWAIT FOR UPDATE OF a NOWAIT`, c.InstallationID, c.TokenVersion).Scan(&i.ID, &i.Integration, &i.Account, &i.Status, &i.IntegrationStatus, &recoverable)
	if err != nil {
		return err
	}
	if i.Status != "reauth_required" || i.IntegrationStatus != "active" || !recoverable {
		return nil
	}
	if _, err = tx.Exec(ctx, `UPDATE installations SET status='active',updated_at=now() WHERE id=$1`, i.ID); err != nil {
		return err
	}
	before := corelifecycle.EffectiveAuthorization(i.IntegrationStatus, i.Status)
	after := corelifecycle.EffectiveAuthorization(i.IntegrationStatus, "active")
	return corelifecycle.NewStore(p.pool).RecordAuthorization(ctx, tx, i, before, after, "refresh_recovered", uuid.New())
}
