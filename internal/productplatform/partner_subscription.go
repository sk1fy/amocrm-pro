package productplatform

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Use the same gate in the snapshot and inside the grant transaction.
// An amoSTART observation must still agree with the last actual date change.
func partnerSubscriptionJoins(owner string) string {
	return `
 CROSS JOIN (SELECT ` + owner + `::uuid AS id) a_partner
 LEFT JOIN LATERAL (
   SELECT id,source,license_until,observed_at,duration_months,renewal_channel
   FROM platform_manager.account_license_history WHERE account_id=a.account_id
   ORDER BY recorded_at DESC,id DESC LIMIT 1
 ) change ON true
 LEFT JOIN LATERAL (
   SELECT partner_id,seats,valid_until,over_limit_at FROM platform_manager.partner_subscriptions
   WHERE account_id=a.account_id ORDER BY valid_until DESC,granted_at DESC LIMIT 1
 ) issued ON true
 CROSS JOIN LATERAL (
 SELECT CASE
   WHEN issued.valid_until>statement_timestamp() AND issued.valid_until >=
       ((license_terms.ends_on+1)::timestamp AT TIME ZONE 'Europe/Moscow') THEN
     CASE WHEN issued.partner_id<>a_partner.id THEN 'Подписка уже выдана'
          WHEN issued.over_limit_at+interval '48 hours'<=statement_timestamp() THEN 'Приостановлена: превышен лимит пользователей'
          WHEN issued.over_limit_at IS NOT NULL THEN 'Превышен лимит пользователей'
          ELSE 'Подписка уже выдана' END
   WHEN NOT $4::boolean THEN 'Нет оплат виджетов деньгами за 2 месяца'
   WHEN amo_license.state<>'paid' OR license_terms.ends_on IS NULL THEN 'Нет подтверждения действующей лицензии amoCRM'
   WHEN change.id IS NULL OR change.source<>'amoSTART' OR change.renewal_channel<>'partner'
        OR change.duration_months IS NULL OR change.duration_months NOT IN (7,10,13,25)
        OR change.license_until<>l.license_until THEN 'Нет продления через партнёра'
   WHEN change.observed_at NOT BETWEEN statement_timestamp()-interval '168 hours' AND statement_timestamp() THEN 'Продлили больше 7 дней назад'
   WHEN (` + rosterObservationState + `)<>'fresh' OR u.active_count IS NULL OR u.active_count<1 THEN 'Нет актуального числа пользователей'
   ELSE NULL END AS reason
 ) eligibility`
}

func grantPartnerSubscription(ctx context.Context, tx pgx.Tx, p partnerRequest) error {
	if !p.Pro || !p.Active {
		return errManagerInput
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, p.Key.String()); err != nil {
		return err
	}
	var matches bool
	err := tx.QueryRow(ctx, `SELECT partner_id=$2 AND episode_id=$3 FROM platform_manager.partner_subscriptions WHERE key=$1`, p.Key, p.Partner, p.Episode).Scan(&matches)
	if err == nil {
		if !matches {
			return errManagerConflict
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err := verifyPartnerDirectory(ctx, tx, p); err != nil {
		return err
	}
	var installation, account uuid.UUID
	err = tx.QueryRow(ctx, `SELECT d.installation_id,d.account_id`+partnerFrom+` AND d.id=$2`, p.Partner, p.Episode).Scan(&installation, &account)
	if err != nil {
		return accountReadError(err)
	}
	if _, err := lockStream(ctx, tx, installation); err != nil {
		return accountReadError(err)
	}
	if err := lockAccountLicenseHistory(ctx, tx, account); err != nil {
		return err
	}
	// Serialize issuance with roster changes so a simultaneous increase cannot
	// be lost between calculating the initial seat limit and enabling its trigger.
	if _, err := tx.Exec(ctx, `SELECT account_id FROM platform_manager.account_rosters WHERE account_id=$1 FOR UPDATE`, account); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
 INSERT INTO platform_manager.partner_subscriptions(key,request_id,partner_id,episode_id,account_id,history_id,seats,valid_until)
 SELECT $1,$2,$3,$5,a.account_id,change.id,u.active_count,(license_terms.ends_on+1)::timestamp AT TIME ZONE 'Europe/Moscow'
 FROM platform_manager.visible_accounts a `+accountObservationJoins+accountLicenseTermsJoins+partnerSubscriptionJoins("$3")+`
 WHERE a.account_id=$6 AND eligibility.reason IS NULL
 AND EXISTS(SELECT FROM platform_manager.partner_account_places place
  WHERE place.partner_id=$3 AND place.account_id=$6 AND place.capacity>=15 AND place.position<=place.capacity)
 AND EXISTS(SELECT 1 FROM platform_manager.partner_installation_owners d
 WHERE d.partner_id=$3 AND d.id=$5 AND d.account_id=a.account_id)
 AND p.classification IS DISTINCT FROM 'Запрет работы'
 ON CONFLICT(history_id) DO NOTHING`, p.Key, p.Request, p.Partner, p.Active, p.Episode, account)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errManagerInput
	}
	return nil
}
