package productplatform

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Report browser observations separately from the authoritative amoSTART
// response, which alone can confirm payment. No hint means no new property.
const widgetLicenseDetailJSON = `(
    SELECT jsonb_build_object('source','widget',
        'tariff_name',max(f.text_value),
        'tariff_name_observed_at',max(f.observed_at) FILTER (WHERE f.field='tariff_name'),
        'paid_till',to_char(to_timestamp(max(f.numeric_value)::double precision) AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"'),
        'paid_till_observed_at',max(f.observed_at) FILTER (WHERE f.field='paid_till'))
    FROM platform_manager.account_tariff_fields f
    WHERE f.account_id=a.account_id AND f.field IN ('tariff_name','paid_till')
    HAVING count(*)>0)`

const accountLicenseEvidenceJoins = `
    LEFT JOIN platform_manager.account_tariff_fields pay ON pay.account_id=a.account_id AND pay.field='pay_type'
    LEFT JOIN platform_manager.account_tariff_fields trial ON trial.account_id=a.account_id AND trial.field='trial_end'
    LEFT JOIN LATERAL (
        SELECT trial.numeric_value,trial.observed_at,trial.value_changed_at
        WHERE lower(pay.text_value)='trial' AND (pay.trial_reset_at IS NULL OR trial.observed_at>pay.trial_reset_at)
    ) applicable ON true
    LEFT JOIN platform_manager.account_refresh_slots ids ON ids.account_id=a.account_id AND ids.component='license'
    CROSS JOIN LATERAL (
        SELECT to_timestamp(applicable.numeric_value::double precision) AS trial_end,
            CASE WHEN lower(pay.text_value)='trial' THEN GREATEST(pay.value_changed_at,applicable.value_changed_at) END AS trial_at,
            GREATEST(pay.observed_at,applicable.observed_at) AS trial_observed_at,
            CASE WHEN lower(pay.text_value)='blocked' THEN pay.value_changed_at END AS widget_blocked_at,
            CASE WHEN i.observed_at IS NULL OR ids.payment_required_at>=i.observed_at
                 THEN ids.payment_required_at END AS identity_blocked_at
    ) signals
    CROSS JOIN LATERAL (
        SELECT GREATEST(signals.widget_blocked_at,signals.identity_blocked_at) AS blocked_at,
            -- Do not downgrade a fresh independent payment because of a browser hint.
            ids.payment_required_at AS paid_floor_at
    ) payment`

const accountLicenseStatusJoin = `
    CROSS JOIN LATERAL (
        SELECT CASE
            WHEN ls.result_code IS NULL AND l.observed_at<=license_clock.as_of
                 AND l.observed_at+interval '24 hours'>license_clock.as_of
                 AND (l.license_until AT TIME ZONE 'Europe/Moscow')::date>=(license_clock.as_of AT TIME ZONE 'Europe/Moscow')::date
                 AND (signals.trial_end IS NULL OR l.license_until>signals.trial_end)
                 AND (payment.paid_floor_at IS NULL OR l.observed_at>payment.paid_floor_at) THEN 'paid'
            WHEN payment.blocked_at IS NOT NULL
                 AND (signals.trial_at IS NULL OR payment.blocked_at>=signals.trial_at) THEN 'unpaid'
            WHEN signals.trial_end<=license_clock.as_of THEN 'expired_pending'
            WHEN signals.trial_at IS NOT NULL THEN 'trial'
            ELSE 'unknown'
        END AS state
    ) amo_license`

const accountLicenseTermsJoins = accountLicenseEvidenceJoins + `
    CROSS JOIN (SELECT transaction_timestamp() AS as_of) license_clock
    ` + accountLicenseStatusJoin + `
    CROSS JOIN LATERAL (
        SELECT (CASE
            WHEN amo_license.state IN ('trial', 'expired_pending') THEN signals.trial_end
            WHEN amo_license.state <> 'unpaid' THEN l.license_until
        END AT TIME ZONE 'Europe/Moscow')::date AS day
    ) license_day
    CROSS JOIN LATERAL (
        SELECT CASE WHEN license_day.day BETWEEN DATE '0001-01-01' AND DATE '9999-12-31'
            THEN license_day.day END AS ends_on
    ) license_terms
    CROSS JOIN LATERAL (
        SELECT CASE
            WHEN amo_license.state='trial' THEN 'trial'
            WHEN amo_license.state='expired_pending'
                 OR (ls.result_code IS NULL AND l.observed_at<=license_clock.as_of
                     AND l.observed_at+interval '24 hours'>license_clock.as_of
                     AND license_terms.ends_on<(license_clock.as_of AT TIME ZONE 'Europe/Moscow')::date)
                THEN 'expired'
        END AS segment
    ) license_group`

const amoLicenseStatusJSON = `jsonb_strip_nulls(jsonb_build_object(
    'state',amo_license.state,
    'source',CASE amo_license.state
        WHEN 'paid' THEN 'amostart'
        WHEN 'unpaid' THEN CASE WHEN payment.blocked_at=signals.widget_blocked_at THEN 'widget' ELSE 'amocrm' END
        WHEN 'trial' THEN 'widget'
        WHEN 'expired_pending' THEN 'widget'
    END,
    'observed_at',CASE amo_license.state
        WHEN 'paid' THEN l.observed_at
        WHEN 'unpaid' THEN CASE WHEN payment.blocked_at=signals.widget_blocked_at THEN pay.observed_at ELSE payment.blocked_at END
        WHEN 'trial' THEN signals.trial_observed_at
        WHEN 'expired_pending' THEN signals.trial_observed_at
    END,
    'trial_end',CASE WHEN amo_license.state IN ('trial','expired_pending')
        THEN to_char(signals.trial_end AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"') END))`

func enrollAmoStart(ctx context.Context, tx pgx.Tx) (bool, error) {
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
        SELECT FROM platform_jobs.jobs WHERE kind='accounts.refresh' AND status IN ('queued','running') AND payload->>'component'='amostart'
    ) OR EXISTS (
        SELECT FROM platform_manager.account_refresh_slots WHERE component='amostart'
        AND attempted_at>statement_timestamp()-interval '45 seconds'
    )`).Scan(&busy); err != nil || busy {
		return false, err
	}
	var account uuid.UUID
	err := tx.QueryRow(ctx, `
        SELECT a.account_id FROM platform_manager.visible_accounts a
        LEFT JOIN platform_manager.account_refresh_slots ls ON ls.account_id=a.account_id AND ls.component='amostart'
        LEFT JOIN platform_manager.account_refresh_exclusions x ON x.account_id=a.account_id
        WHERE (ls.next_check_at IS NULL OR ls.next_check_at<=statement_timestamp())
          AND NOT COALESCE(x.manual_block OR x.technical,false)
        ORDER BY COALESCE(ls.next_check_at, date_bin(interval '1 day',statement_timestamp(),
          timestamptz '2000-01-01 00:00:00+00' + mod(abs(hashtext(a.account_id::text)::bigint),86400)*interval '1 second')),
          a.account_id LIMIT 1`).Scan(&account)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := lockRefreshSlot(ctx, tx, account, refreshAmoStart); err != nil {
		return false, err
	}
	var due bool
	if err := tx.QueryRow(ctx, `SELECT next_check_at<=statement_timestamp() FROM platform_manager.account_refresh_slots
        WHERE account_id=$1 AND component='amostart'`, account).Scan(&due); err != nil || !due {
		return false, err
	}
	_, err = joinAccountRefresh(ctx, tx, account, refreshAmoStart, sourceScope{})
	return err == nil, err
}
