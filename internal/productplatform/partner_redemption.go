package productplatform

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

var errInvalidPromo = errors.New("invalid promo code")

// storeActivation owns the current installation cursor until commit. A code
// and its PRO plan are locked while granting the month. A rejected code rolls
// back the new contact, leaving the form available for a corrected submission.
func redeemPromo(ctx context.Context, tx pgx.Tx, episode uuid.UUID, raw string) error {
	code := normalizedPromo(raw)
	if code == "" {
		return errInvalidPromo
	}
	var account, product uuid.UUID
	var line string
	var firstInstall time.Time
	err := tx.QueryRow(ctx, `SELECT d.account_id,d.product_id,p.line,first_episode.opened_at
 FROM platform_manager.installation_directory d
 JOIN platform_lifecycle.episodes first_episode ON first_episode.installation_id=d.installation_id AND first_episode.generation=1
 JOIN platform_lifecycle.products p ON p.id=d.product_id
 WHERE d.id=$1 AND d.lifecycle='current' AND d."authorization"='authorized'
 AND p.availability='active' AND p.line IN ('PRO','TOP','FREE')
 AND NOT EXISTS(SELECT FROM platform_manager.account_profiles a WHERE a.account_id=d.account_id AND a.classification='Запрет работы')
 FOR SHARE OF p`, episode).Scan(&account, &product, &line, &firstInstall)
	if errors.Is(err, pgx.ErrNoRows) {
		return errInvalidPromo
	}
	if err != nil {
		return err
	}
	classification, err := lockAccountClassification(ctx, tx, account)
	if err != nil {
		return err
	}
	if classification == "Запрет работы" {
		return errInvalidPromo
	}
	var owner uuid.UUID
	var name *string
	err = tx.QueryRow(ctx, `SELECT plan.partner_id,plan.partner_name FROM platform_manager.partner_plans plan
 WHERE plan.partner_id=(SELECT partner_id FROM platform_manager.partner_promos WHERE code=$1)
 AND plan.pro_until>statement_timestamp() FOR SHARE`, code).Scan(&owner, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return errInvalidPromo
	}
	if err != nil {
		return err
	}
	var enabled bool
	if err = tx.QueryRow(ctx, `SELECT enabled FROM platform_manager.partner_promos WHERE code=$1 AND partner_id=$2 FOR SHARE`, code, owner).Scan(&enabled); err != nil {
		return err
	}
	if !enabled {
		return errInvalidPromo
	}

	term, err := lockRenewalTerm(ctx, tx, managerCommand{Account: account, Product: product})
	if err != nil {
		return err
	}
	if term == nil {
		term = &renewalTerm{Version: 1, Source: "own_trial"}
	} else if !term.renewable() || term.Version >= wire.MaxPosition {
		return errInvalidPromo
	}
	// A FREE product may predate its initial-term policy. Anchor the same
	// ten-year floor to the first installation, including after a reinstall.
	if line == "FREE" {
		floor, source, err := (initialTermPolicy{rule: "free"}).term(firstInstall)
		if err != nil {
			return err
		}
		if term.Until == nil || floor.After(*term.Until) {
			term.Until = &floor
		}
		term.Source = source
	}
	var until time.Time
	err = tx.QueryRow(ctx, `SELECT greatest(statement_timestamp(),$1::timestamptz,
 (SELECT package_until FROM platform_manager.subscription_terms WHERE account_id=$2 AND product_id=$3))
 + interval '1 month'`, term.Until, account, product).Scan(&until)
	if err != nil {
		return err
	}
	// Installation order, not form submission order, determines the first
	// client. Consider removed or no longer mapped episodes and imported rows.
	var acquired bool
	err = tx.QueryRow(ctx, `INSERT INTO platform_manager.partner_redemptions(account_id,product_id,episode_id,code,version,valid_until,new_client)
 SELECT $1,$2,$3,$4,$5,$6,
 NOT EXISTS(SELECT FROM platform_lifecycle.account_products ap JOIN platform_lifecycle.episodes e USING(installation_id)
            WHERE ap.account_id=$1 AND (e.opened_at,e.id)<(origin.opened_at,origin.id))
 AND NOT EXISTS(SELECT FROM platform_manager.installation_directory i WHERE i.account_id=$1 AND (i.opened_at,i.id)<(origin.opened_at,origin.id))
 AND NOT EXISTS(SELECT FROM platform_manager.partner_redemptions r WHERE r.account_id=$1 AND r.new_client)
 AND $7
 FROM platform_lifecycle.episodes origin WHERE origin.id=$3
 ON CONFLICT DO NOTHING RETURNING new_client`, account, product, episode, code, term.Version+1, until,
		classification == "" || classification == "Свободный клиент").Scan(&acquired)
	if errors.Is(err, pgx.ErrNoRows) {
		return errInvalidPromo
	}
	if err != nil {
		return err
	}
	if acquired && name != nil {
		// Do not overwrite an explicit manager decision, even if it selected the
		// free-client category. Preserve a separate immutable identity and snapshot.
		_, err = tx.Exec(ctx, `WITH changed AS (
 UPDATE platform_manager.account_profiles SET classification='Клиент партнёра',partner_name=$2,version=version+1
 WHERE account_id=$1 AND (classification IS NULL OR classification='Свободный клиент')
 AND NOT EXISTS(SELECT FROM platform_manager.account_classification_changes WHERE account_id=$1)
 RETURNING version
 )
 INSERT INTO platform_manager.partner_profile_assignments(account_id,version,partner_id,partner_name,episode_id,previous)
 SELECT $1,version,$3,$2,$4,nullif($5,'') FROM changed`, account, *name, owner, episode, classification)
		if err != nil {
			return err
		}
	}
	// Only suppress unreserved work. Never overwrite a CRM receipt or claim a
	// redemption when a deal has already been sent for this installation.
	var reserved bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_manager.installation_deals WHERE episode_id=$1 AND title IS NOT NULL)`, episode).Scan(&reserved)
	if err != nil {
		return err
	}
	if reserved {
		return errInvalidPromo
	}
	_, err = tx.Exec(ctx, `UPDATE platform_manager.installation_deals SET status='skipped',reason='partner_promo'
 WHERE episode_id=$1 AND status='pending' AND title IS NULL`, episode)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO platform_lifecycle.terms(account_id,product_id,valid_until,source,reason,entitlement_version)
 VALUES($1,$2,$3,$4,'partner promo',$5) ON CONFLICT(account_id,product_id) DO UPDATE SET
 valid_until=$3,source=$4,reason='partner promo',entitlement_version=$5`, account, product, until, term.Source, term.Version+1)
	return err
}
