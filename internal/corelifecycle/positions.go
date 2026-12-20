package corelifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// RunPositionSync pages through scoped widget installations off the request
// path. Replay only missing immutable events, never fabricate OAuth or consent.
func (s *Store) RunPositionSync(ctx context.Context, c *CatalogClient, log *slog.Logger) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	var after uuid.UUID
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			pass, cancel := context.WithTimeout(ctx, 15*time.Second)
			next, err := s.syncPositions(pass, c, after)
			cancel()
			if err != nil {
				log.Warn("widget position sync failed", "error", err)
				continue
			}
			after = next
		}
	}
}

func (c *CatalogClient) positions(ctx context.Context, ids []uuid.UUID) ([]wire.Position, error) {
	u, err := url.Parse(c.endpoint)
	if err != nil {
		return nil, err
	}
	u.Path = wire.PositionsPath
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var remote []wire.Position
	body, err := io.ReadAll(io.LimitReader(res.Body, wire.MaxBody+1))
	if err != nil || res.StatusCode != 200 || wire.Decode(body, &remote) != nil || len(remote) != len(ids) {
		return nil, errors.New("invalid widget positions response")
	}
	for i, p := range remote {
		if p.Installation != ids[i] || p.Sequence < 0 || p.Generation < 0 || p.Generation > p.Sequence || p.AuthorizationSequence < p.Generation || p.AuthorizationSequence > p.Sequence || p.Sequence > wire.MaxPosition {
			return nil, errors.New("invalid widget stream identity")
		}
	}
	return remote, nil
}

func (s *Store) syncPositions(ctx context.Context, c *CatalogClient, after uuid.UUID) (uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.id,c.sequence,c.generation,c.authorization_sequence,c.closed,a.status,i.status,l.event_id,
 EXISTS(SELECT FROM platform_lifecycle_reconciliation r WHERE r.installation_id=a.id AND r.reason=$3 AND r.resolved_at IS NULL)
 FROM installations a JOIN platform_lifecycle_cursors c ON c.installation_id=a.id
 JOIN integrations i ON i.id=a.integration_id
 JOIN platform_lifecycle_ledger l ON l.installation_id=a.id AND l.sequence=c.sequence
 JOIN platform_lifecycle_scope s ON s.integration_id=a.integration_id AND s.account_id=a.account_id
 JOIN platform_lifecycle_integrations m ON m.integration_id=a.integration_id
 WHERE a.id>$1 AND m.product_code IN ('rkrs_client_avatar','rkrs_compact_fields','rkrs_dynamic_fields')
 ORDER BY a.id LIMIT $2`, after, wire.PositionBatch, positionDrift)
	if err != nil {
		return after, err
	}
	type observed struct {
		id                       uuid.UUID
		seq, generation, authSeq int64
		closed                   bool
		status, integration      string
		last                     uuid.UUID
		unresolved               bool
	}
	local, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (observed, error) {
		var v observed
		err := row.Scan(&v.id, &v.seq, &v.generation, &v.authSeq, &v.closed, &v.status, &v.integration, &v.last, &v.unresolved)
		return v, err
	})
	if err != nil || len(local) == 0 {
		return uuid.Nil, err
	}
	ids := make([]uuid.UUID, len(local))
	for j, v := range local {
		ids[j] = v.id
	}
	remote, err := c.positions(ctx, ids)
	if err != nil {
		return after, err
	}
	// Healthy installations require no per-row transaction or cursor lock.
	for j, p := range remote {
		v := local[j]
		expected := EffectiveAuthorization(v.integration, v.status)
		if v.closed {
			expected = wire.Disabled
		}
		if !v.unresolved && !p.Pending && v.seq == p.Sequence && v.generation == p.Generation && v.authSeq == p.AuthorizationSequence && v.last == p.Last && expected == p.Authorization {
			continue
		}
		if err = s.reconcilePosition(ctx, p); err != nil {
			return after, err
		}
	}
	if len(ids) < wire.PositionBatch {
		return uuid.Nil, nil
	}
	return ids[len(ids)-1], nil
}

const positionDrift = "widget_position_drift"

func (s *Store) reconcilePosition(ctx context.Context, p wire.Position) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var seq, generation, authSeq int64
	var installation, integration string
	var prefix, missing uuid.UUID
	var closed bool
	err = tx.QueryRow(ctx, `SELECT c.sequence,c.generation,c.authorization_sequence,c.closed,a.status,i.status,COALESCE(l.event_id,$3),COALESCE(n.event_id,$3)
 FROM platform_lifecycle_cursors c JOIN installations a ON a.id=c.installation_id
 JOIN integrations i ON i.id=a.integration_id JOIN platform_lifecycle_scope s ON s.integration_id=i.id AND s.account_id=a.account_id
 LEFT JOIN platform_lifecycle_ledger l ON l.installation_id=a.id AND l.sequence=$2
 LEFT JOIN platform_lifecycle_ledger n ON n.installation_id=a.id AND n.sequence=$2+1
 WHERE a.id=$1 FOR UPDATE OF c SKIP LOCKED`, p.Installation, p.Sequence, uuid.Nil).Scan(&seq, &generation, &authSeq, &closed, &installation, &integration, &prefix, &missing)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	auth := EffectiveAuthorization(integration, installation)
	if closed {
		auth = wire.Disabled
	}
	if !p.Pending && seq == p.Sequence && generation == p.Generation && authSeq == p.AuthorizationSequence && auth == p.Authorization && prefix != uuid.Nil && p.Last == prefix {
		if err = resolve(ctx, tx, p.Installation, positionDrift); err != nil {
			return err
		}
	} else {
		if err = reconcile(ctx, tx, p.Installation, positionDrift); err != nil {
			return err
		}
		// Do not override conflicts, pending transitions or newer Platform state.
		// Only repair a proven single missing transition. A partial replay
		// of an older grant could reopen access before a later revocation.
		if seq == p.Sequence+1 && !p.Pending && missing != uuid.Nil && prefix == p.Last && (p.Sequence == 0 || prefix != uuid.Nil) {
			var busy bool
			err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM jobs WHERE installation_id=$1 AND type=$2 AND resource_id=$3
 AND (status IN ('queued','processing','retry') OR created_at>now()-interval '30 minutes'))`, p.Installation, JobType, missing.String()).Scan(&busy)
			if err != nil {
				return err
			}
			if !busy {
				if err = s.enqueueEvent(ctx, tx, p.Installation, missing, true); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit(ctx)
}
