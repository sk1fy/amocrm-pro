package productplatform

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var errPurchaseRejected = errors.New("purchase definitively rejected")

// The order key is global. A retry may arrive after a reinstall or a change of
// phone. Only acknowledge an identical, already committed receipt in that case.
func applyPartnerExtension(ctx context.Context, tx pgx.Tx, p partnerRequest) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, p.Key.String()); err != nil {
		return err
	}
	var match, rejected bool
	err := tx.QueryRow(ctx, `SELECT partner_id=$2 AND episode_id=$3 AND action=$4 AND price_rub=$5,false
 FROM platform_manager.partner_extensions WHERE key=$1
 UNION ALL SELECT partner_id=$2 AND episode_id=$3 AND $4='purchase' AND price_rub=$5,true
 FROM platform_manager.partner_purchase_rejections WHERE key=$1`, p.Key, p.Partner, p.Episode, p.Action, p.Price).Scan(&match, &rejected)
	if err == nil {
		if !match {
			return errManagerConflict
		}
		if rejected {
			return errPurchaseRejected
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}

	if err := verifyPartnerDirectory(ctx, tx, p); err != nil {
		return err
	}
	// Roll back partial writes to a savepoint on denial, keeping the key locked
	// until either the successful grant or an irrevocable rejection has committed.
	err = pgx.BeginFunc(ctx, tx, func(attempt pgx.Tx) error { return extendPartnerTerm(ctx, attempt, p) })
	if p.Action != "purchase" || !(errors.Is(err, errManagerInput) || errors.Is(err, errManagerNotFound)) {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO platform_manager.partner_purchase_rejections(key,partner_id,episode_id,price_rub,request_id)
 VALUES($1,$2,$3,$4,$5)`, p.Key, p.Partner, p.Episode, p.Price, p.Request)
	if err != nil {
		return err
	}
	return errPurchaseRejected
}

func extendPartnerTerm(ctx context.Context, tx pgx.Tx, p partnerRequest) error {
	var installation, product uuid.UUID
	err := tx.QueryRow(ctx, `SELECT d.installation_id,d.product_id`+partnerFrom+` AND d.id=$2`, p.Partner, p.Episode).Scan(&installation, &product)
	if err != nil {
		return accountReadError(err)
	}
	// Same lock order as a lifecycle event and a manual renewal. Evaluate the
	// phone, current episode, tariff and remaining trial again under the locks.
	stream, err := lockStream(ctx, tx, installation)
	if err != nil {
		return accountReadError(err)
	}
	if stream.authorization != "authorized" {
		return errManagerInput
	}
	if _, err = tx.Exec(ctx, `SELECT id FROM platform_lifecycle.products WHERE id=$1 FOR SHARE`, product); err != nil {
		return err
	}
	items, err := partnerInstallations(ctx, tx, p)
	if err != nil {
		return err
	}
	if len(items) != 1 || items[0].OverLimit {
		return errManagerNotFound
	}
	x := items[0]
	if p.Action == "trial" && !x.Trial || p.Action == "purchase" && (x.Approval && !p.Approved || p.Price != x.Price) {
		return errManagerInput
	}

	var until time.Time
	err = tx.QueryRow(ctx, `SELECT greatest(statement_timestamp(),$1::timestamptz) +
 CASE WHEN $2='trial' THEN interval '168 hours' ELSE interval '1 year' END`, x.Until, p.Action).Scan(&until)
	if err != nil {
		return err
	}
	source := x.source
	if source == "" {
		source = "own_trial"
	}
	if p.Action == "purchase" {
		source = "own_paid"
	}
	_, err = tx.Exec(ctx, `INSERT INTO platform_manager.partner_extensions
 (key,request_id,partner_id,episode_id,account_id,product_id,action,price_rub,approved,period,version,before_until,valid_until)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`, p.Key, p.Request, p.Partner, p.Episode, x.account, x.Product, p.Action, p.Price, p.Approved, x.period, x.version+1, x.Until, until)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO platform_lifecycle.terms AS t(account_id,product_id,valid_until,source,reason,entitlement_version)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(account_id,product_id) DO UPDATE SET
 valid_until=$3,source=$4,reason=$5,entitlement_version=$6 WHERE t.entitlement_version=$6-1`,
		x.account, x.Product, until, source, "partner "+p.Action+" "+p.Key.String(), x.version+1)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errManagerInput
	}
	return nil
}
