package productplatform

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// A domain is an observation about an established account, never a key for
// merging accounts. Serialize claimants without blocking unrelated domains.
func storeObservedDomain(ctx context.Context, tx pgx.Tx, account uuid.UUID, domain, source string, at time.Time) (bool, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,1579107291))`, domain); err != nil {
		return false, err
	}
	var conflict bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(SELECT FROM platform_manager.account_domains WHERE domain=$1 AND account_id<>$2)
			OR EXISTS(SELECT FROM platform_manager.account_identities WHERE current_domain=$1 AND account_id<>$2)`,
		domain, account).Scan(&conflict); err != nil {
		return false, err
	}
	if conflict {
		slog.WarnContext(ctx, "account domain observation rejected", "reason", "domain_conflict", "source", source)
		return false, nil
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO platform_manager.account_domains AS previous(account_id,domain,source,observed_at)
		VALUES($1,$2,$3,$4)
		ON CONFLICT(account_id,domain) DO UPDATE SET
			source=EXCLUDED.source,observed_at=EXCLUDED.observed_at
		WHERE previous.observed_at IS NULL OR previous.observed_at<EXCLUDED.observed_at`, account, domain, source, at)
	return err == nil, err
}
