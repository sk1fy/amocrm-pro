package productplatform

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type accountLicenseTerms struct {
	trial, paid, previousTrial, historyUntil, historyWidgetAt *time.Time
}

func (t accountLicenseTerms) current() *time.Time {
	if t.trial != nil {
		return t.trial
	}
	return t.paid
}

func lockAccountLicenseHistory(ctx context.Context, tx pgx.Tx, account uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::uuid::text, 1579107238))`, account)
	return err
}

func readLicenseTermsForHistory(ctx context.Context, tx pgx.Tx, account uuid.UUID) (accountLicenseTerms, error) {
	var terms accountLicenseTerms
	err := tx.QueryRow(ctx, `SELECT
	    CASE WHEN amo_license.state IN ('trial','expired_pending') THEN signals.trial_end END,
	    l.license_until,to_timestamp(trial.numeric_value::double precision),l.history_until,l.history_widget_at
	    FROM platform_manager.visible_accounts a `+accountObservationJoins+accountLicenseTermsJoins+`
	    WHERE a.account_id=$1`, account).Scan(&terms.trial, &terms.paid, &terms.previousTrial, &terms.historyUntil, &terms.historyWidgetAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return terms, nil
	}
	return terms, err
}

func recordLicenseDateChange(ctx context.Context, tx pgx.Tx, account uuid.UUID, source string,
	previous *time.Time, until, observed time.Time, paidAt *time.Time,
) error {
	if previous == nil || previous.Equal(until) {
		return nil
	}
	zone, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		return err
	}
	previousDay, untilDay := licenseCalendarDay(*previous, zone), licenseCalendarDay(until, zone)
	if previousDay.Equal(untilDay) {
		return nil
	}
	channel := "unknown"
	var months *int
	if source == "amoSTART" {
		months, channel = classifyLicenseRenewal(previousDay, untilDay, observed, paidAt, zone)
	}
	_, err = tx.Exec(ctx, `INSERT INTO platform_manager.account_license_history
	    (id,account_id,source,previous_until,license_until,observed_at,paid_at,duration_months,renewal_channel)
	    VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, uuid.New(), account, source, previous, until, observed, paidAt, months, channel)
	return err
}

func licenseCalendarDay(at time.Time, zone *time.Location) time.Time {
	year, month, day := at.In(zone).Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func classifyLicenseRenewal(previousDay, untilDay, observed time.Time, paidAt *time.Time, zone *time.Location) (*int, string) {
	if !untilDay.After(previousDay) {
		return nil, "unknown"
	}
	basis := previousDay
	if paidAt != nil && !paidAt.After(observed) {
		if paymentDay := licenseCalendarDay(*paidAt, zone); paymentDay.After(basis) {
			basis = paymentDay
		}
	} else if previousDay.Before(licenseCalendarDay(observed, zone)) {
		return nil, "unknown"
	}
	months := (untilDay.Year()-basis.Year())*12 + int(untilDay.Month()-basis.Month())
	first := time.Date(untilDay.Year(), untilDay.Month(), 1, 0, 0, 0, 0, time.UTC)
	lastDay := first.AddDate(0, 1, -1).Day()
	if months <= 0 || untilDay.Day() != min(basis.Day(), lastDay) {
		return nil, "unknown"
	}
	switch months {
	case 6, 9, 12, 24:
		return &months, "direct"
	case 7, 10, 13, 25:
		return &months, "partner"
	default:
		return &months, "unknown"
	}
}
