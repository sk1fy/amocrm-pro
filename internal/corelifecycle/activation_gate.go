package corelifecycle

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/widgetauth"
)

// The confirmation belongs to one installation generation. Reinstalling opens a
// new generation; a review or a previous generation's phone cannot grant access.
func (s *Store) CanUseWidget(ctx context.Context, p widgetauth.Principal, c *CatalogClient, a *ActivationClient) (bool, error) {
	var scoped, confirmed bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_lifecycle_integrations WHERE integration_id=$1),
 EXISTS(SELECT FROM widget_activation_confirmations a JOIN platform_lifecycle_cursors c USING(installation_id)
 WHERE a.installation_id=$2 AND c.generation=a.generation AND NOT c.closed
 AND NOT EXISTS (SELECT FROM platform_lifecycle_integrations m WHERE m.integration_id=$1
 AND m.product_code IN ('rkrs_compact_fields','rkrs_client_avatar')))`, p.IntegrationID, p.InstallationID).Scan(&scoped, &confirmed)
	if err != nil || confirmed {
		return confirmed, err
	}
	if !scoped {
		if c == nil {
			return true, nil
		}
		scoped, err = c.Managed(ctx, p.IntegrationID)
		if err != nil || !scoped {
			return !scoped && err == nil, err
		}
	}
	if a == nil {
		return false, errors.New("Platform activation unavailable")
	}
	scope, err := s.AccessProofScope(ctx, p)
	if errors.Is(err, ErrAccessProofPolicy) || errors.Is(err, ErrAccessProofDenied) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	result, err := a.Apply(ctx, wire.ActivationRequest{Scope: wire.ActivationScope{Installation: scope.Installation, Integration: scope.Integration, Account: p.AccountID, Generation: scope.Generation, AuthorizationSequence: scope.AuthorizationSequence}})
	if errors.Is(err, ErrActivationUnavailable) || errors.Is(err, ErrWidgetBlocked) {
		return false, nil
	}
	if err != nil || !result.Activated {
		return false, err
	}
	err = s.ConfirmActivation(ctx, p.InstallationID, scope.Generation, scope.AuthorizationSequence)
	return err == nil, err
}

// ConfirmActivation must never cache a response for an authorization that
// changed while the Platform request was in flight.
func (s *Store) ConfirmActivation(ctx context.Context, id uuid.UUID, generation, sequence int64) error {
	var ok bool
	err := s.pool.QueryRow(ctx, `WITH current AS (
		SELECT installation_id,generation FROM platform_lifecycle_cursors
		WHERE installation_id=$1 AND generation=$2 AND authorization_sequence=$3 AND NOT closed FOR SHARE
	), saved AS (
		INSERT INTO widget_activation_confirmations AS a(installation_id,generation)
		SELECT installation_id,generation FROM current
		ON CONFLICT(installation_id) DO UPDATE SET generation=excluded.generation
		WHERE a.generation<excluded.generation
	) SELECT EXISTS(SELECT FROM current)`, id, generation, sequence).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrActivationUnavailable
	}
	return nil
}

// WithCurrentAuthorization serializes a verified write with OAuth and
// uninstall. Only the bounded internal Platform write runs under this lock.
// Profile lookups, retries and browser waits are outside the transaction.
func (s *Store) WithCurrentAuthorization(ctx context.Context, p wire.ActivationScope, apply func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id uuid.UUID
	err = tx.QueryRow(ctx, `SELECT c.installation_id FROM platform_lifecycle_cursors c
		JOIN installations i ON i.id=c.installation_id
		WHERE c.installation_id=$1 AND c.generation=$2 AND c.authorization_sequence=$3 AND NOT c.closed
		AND i.integration_id=$4 AND i.account_id=$5 AND i.status='active' FOR SHARE OF c`,
		p.Installation, p.Generation, p.AuthorizationSequence, p.Integration, p.Account).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrActivationUnavailable
	}
	if err != nil {
		return err
	}
	if err = apply(ctx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RememberActivationRead supports old packages that cannot echo an episode.
// Only a successful unactivated GET can open the short compatibility window.
func (s *Store) RememberActivationRead(ctx context.Context, p wire.ActivationScope, user int64) error {
	tag, err := s.pool.Exec(ctx, `INSERT INTO widget_activation_reads AS r
		(installation_id,user_id,generation,authorization_sequence)
		SELECT installation_id,$2,generation,authorization_sequence FROM platform_lifecycle_cursors
		WHERE installation_id=$1 AND generation=$3 AND authorization_sequence=$4 AND NOT closed
		ON CONFLICT(installation_id,user_id) DO UPDATE SET
			generation=EXCLUDED.generation,authorization_sequence=EXCLUDED.authorization_sequence,observed_at=now()
		WHERE (r.generation,r.authorization_sequence)<=(EXCLUDED.generation,EXCLUDED.authorization_sequence)`,
		p.Installation, user, p.Generation, p.AuthorizationSequence)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrActivationUnavailable
	}
	return err
}

func (s *Store) HasActivationRead(ctx context.Context, p wire.ActivationScope, user int64) (bool, error) {
	var found bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM widget_activation_reads
		WHERE installation_id=$1 AND user_id=$2 AND generation=$3 AND authorization_sequence=$4
		AND observed_at>now()-interval '10 minutes')`, p.Installation, user, p.Generation, p.AuthorizationSequence).Scan(&found)
	return found, err
}
