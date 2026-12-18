package productplatform

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

const dynamicFieldsCode = "rkrs_dynamic_fields"

type initialTermPolicy struct {
	rule, evidence string
	version        int64
}

func grantInitialTerm(ctx context.Context, tx pgx.Tx, account, product uuid.UUID, install wire.Event) error {
	var policy initialTermPolicy
	var code string
	err := tx.QueryRow(ctx, `
		SELECT p.code,t.rule,t.evidence,t.version FROM platform_lifecycle.initial_term_policies t
		JOIN platform_lifecycle.products p ON p.id=t.product_id
		WHERE t.product_id=$1`, product).Scan(&code, &policy.rule, &policy.evidence, &policy.version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if code == dynamicFieldsCode && policy.rule == "top_90d" {
		return nil
	}
	return policy.grant(ctx, tx, account, product, install.ID, install.OccurredAt, 1)
}

// The caller holds the installation cursor lock and has just inserted the
// contact. An unactivated earlier episode does not consume the first trial.
func grantActivationTrial(ctx context.Context, tx pgx.Tx, episode uuid.UUID) error {
	var policy initialTermPolicy
	var account, product, openingEvent uuid.UUID
	var activatedAt time.Time
	err := tx.QueryRow(ctx, `
		SELECT a.account_id,a.product_id,h.event_id,c.activated_at
		FROM platform_lifecycle.episodes e
		JOIN platform_manager.installation_contacts c ON c.episode_id=e.id
		JOIN platform_lifecycle.account_products a ON a.installation_id=e.installation_id
		JOIN platform_lifecycle.history h ON h.episode_id=e.id AND h.kind IN ('installed','reinstalled')
		JOIN platform_lifecycle.products p ON p.id=a.product_id
		WHERE e.id=$1 AND p.code=$2
		  AND NOT EXISTS (
			SELECT FROM platform_lifecycle.episodes older
			JOIN platform_manager.installation_contacts prior ON prior.episode_id=older.id
			WHERE older.installation_id=e.installation_id AND older.generation<e.generation)
		FOR SHARE OF p`, episode, dynamicFieldsCode).Scan(&account, &product, &openingEvent,
		&activatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Read a fresh policy snapshot after waiting for a concurrent catalog edit.
	err = tx.QueryRow(ctx, `
		SELECT rule,evidence,version FROM platform_lifecycle.initial_term_policies
		WHERE product_id=$1 AND rule='top_90d'`, product).Scan(&policy.rule, &policy.evidence, &policy.version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Before activation the manager's missing-term projection already has
	// version 1. Invalidate edits prepared from that snapshot.
	return policy.grant(ctx, tx, account, product, openingEvent, activatedAt, 2)
}

func (policy initialTermPolicy) grant(ctx context.Context, tx pgx.Tx, account, product, event uuid.UUID, at time.Time, version int64) error {
	until, source, err := policy.term(at)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO platform_lifecycle.terms(
			account_id,product_id,valid_until,source,policy_version,policy_rule,policy_evidence,grant_event_id,granted_at,entitlement_version)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT DO NOTHING`, account, product, until, source, policy.version, policy.rule, policy.evidence, event, at, version)
	return err
}

func (p initialTermPolicy) term(grantedAt time.Time) (time.Time, string, error) {
	start := grantedAt.UTC()
	switch p.rule {
	case "free":
		year, month, day := start.Date()
		year += 10
		day = min(day, time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day())
		return time.Date(year, month, day, start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), time.UTC), "free", nil
	case "top_90d":
		return start.AddDate(0, 0, 90), "own_trial", nil
	case "pro_7d":
		return start.AddDate(0, 0, 7), "own_trial", nil
	case "pro_14d":
		return start.AddDate(0, 0, 14), "own_trial", nil
	default:
		return time.Time{}, "", errors.New("unknown initial term rule")
	}
}
