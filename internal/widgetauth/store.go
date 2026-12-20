package widgetauth

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store is the PostgreSQL implementation of Repository.
type Store struct {
	pool              *pgxpool.Pool
	requireActivation bool
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// NewProductStore is for product endpoints which cannot perform activation themselves.
func NewProductStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool, requireActivation: true} }

// FindVerificationMaterial intentionally uses only unverified client_uuid and
// account_id hints. None of the returned or hinted values authorize a request;
// Authenticate verifies the signature and all claims afterwards.
func (s *Store) FindVerificationMaterial(
	ctx context.Context,
	clientUUID string,
	accountID int64,
) (VerificationMaterial, error) {
	var material VerificationMaterial
	err := s.pool.QueryRow(ctx, `
		SELECT integration.id,
			installation.id,
			integration.client_id,
			integration.client_secret_ciphertext,
			integration.client_secret_key_version,
			integration.redirect_uri,
			installation.account_id,
			installation.account_domain, integration.code
		FROM integrations AS integration
		JOIN installations AS installation
			ON installation.integration_id = integration.id
		WHERE integration.client_id = $1
		  AND installation.account_id = $2
		  AND integration.status = 'active'
		  AND installation.status = 'active' AND (NOT $3::boolean OR widget_work_enabled(installation.id,integration.id))`,
		clientUUID,
		accountID, s.requireActivation,
	).Scan(
		&material.IntegrationID,
		&material.InstallationID,
		&material.ClientUUID,
		&material.ClientSecretCiphertext,
		&material.ClientSecretKeyVersion,
		&material.RedirectURI,
		&material.AccountID,
		&material.AccountDomain, &material.product,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return VerificationMaterial{}, ErrUnknownTenant
	}
	if err != nil {
		return VerificationMaterial{}, fmt.Errorf("find widget verification material: %w", err)
	}
	return material, nil
}

const consumeSQL = `
		INSERT INTO used_widget_tokens (
			integration_id, jti, issuer, account_id, user_id, expires_at
		) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (integration_id, jti) DO NOTHING`

// QueueConsumption queues the same single-use insert for a batched check.
// The caller must verify exactly one affected row and a successful commit.
func QueueConsumption(b *pgx.Batch, t UsedToken) {
	b.Queue(consumeSQL, t.IntegrationID, t.TokenID, t.Issuer, t.AccountID, t.UserID, t.ExpiresAt)
}

// ConsumeToken inserts a jti exactly once. ON CONFLICT makes replay detection
// atomic across all API replicas without Redis.
func (s *Store) ConsumeToken(ctx context.Context, token UsedToken) error {
	command, err := s.pool.Exec(ctx, consumeSQL,
		token.IntegrationID,
		token.TokenID,
		token.Issuer,
		token.AccountID,
		token.UserID,
		token.ExpiresAt,
	)
	if err != nil {
		return fmt.Errorf("consume widget token: %w", err)
	}
	if command.RowsAffected() != 1 {
		return ErrReplay
	}
	return nil
}
