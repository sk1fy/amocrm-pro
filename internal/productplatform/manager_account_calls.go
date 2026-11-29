package productplatform

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sk1fy/amocrm-pro/internal/productplatform/queue"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

var errInvalidCallReportSnapshot = errors.New("invalid call report snapshot")

type accountCallMonth struct {
	From    string `json:"from"`
	Until   string `json:"until"`
	Count   int64  `json:"calls_count"`
	Seconds int64  `json:"calls_time_seconds"`
}

type accountCallReportSnapshot struct {
	TimeZone   string              `json:"time_zone"`
	ObservedAt time.Time           `json:"observed_at"`
	Months     [3]accountCallMonth `json:"months"`
	Average    accountCallAverage  `json:"average"`
}

type accountCallAverage struct {
	Count   int64 `json:"calls_count"`
	Minutes int64 `json:"display_minutes"`
}

type accountCallReportResponse struct {
	State     string                     `json:"state"`
	Source    string                     `json:"source"`
	ErrorCode *string                    `json:"error_code,omitempty"`
	Value     *accountCallReportSnapshot `json:"value,omitempty"`
}

func (m managerHTTP) callReport(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	account, err := managerUUID(r.PathValue("id"))
	if err != nil || r.URL.RawQuery != "" {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	report, err := m.store.accountCallReport(r.Context(), account)
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	writeLifecycleJSON(w, http.StatusOK, report)
}

func (m managerHTTP) refreshCallReport(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	account, accountErr := managerUUID(r.PathValue("id"))
	key, keyErr := managerUUID(singleManagerHeader(r.Header, "Idempotency-Key"))
	if accountErr != nil || keyErr != nil || r.URL.RawQuery != "" || r.ContentLength != 0 || len(r.Header.Values("If-Match")) != 0 {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	m.writeAccountRefresh(w, r, env, account, key, accountRefreshInput{
		Components: []accountComponent{refreshCalls}, Reason: "manual_call_report",
	})
}

func (s managerStore) accountCallReport(ctx context.Context, account uuid.UUID) (accountCallReportResponse, error) {
	response := accountCallReportResponse{State: "unknown", Source: "amocrm"}
	var zone *string
	var savedAt *time.Time
	var months []accountCallMonth
	var now time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT r.time_zone,r.saved_at,r.months,COALESCE(j.failure_code,s.result_code),statement_timestamp()
		FROM platform_manager.visible_accounts a
		LEFT JOIN platform_manager.account_call_reports r ON r.account_id=a.account_id
		LEFT JOIN platform_manager.account_refresh_slots s ON s.account_id=a.account_id AND s.component='calls'
		LEFT JOIN platform_jobs.jobs j ON j.id=s.job_id
		WHERE a.account_id=$1`, account).Scan(&zone, &savedAt, &months, &response.ErrorCode, &now)
	if err != nil {
		return response, accountReadError(err)
	}
	if response.ErrorCode != nil {
		switch *response.ErrorCode {
		case accountSourceChanged, accountSourceUnavailable, accountPaymentRequired, "account_blocked",
			"lease_expired", "source_incomplete", "source_permission_denied", "source_rate_limited", "source_timeout":
		default:
			unavailable := accountSourceUnavailable
			response.ErrorCode = &unavailable
		}
	}
	if savedAt == nil {
		if response.ErrorCode != nil {
			response.State = "unavailable"
		}
		return response, nil
	}
	if zone == nil || len(months) != 3 {
		return response, errInvalidCallReportSnapshot
	}
	current, err := serviceapi.CallReportMonths(now, *zone)
	if err != nil {
		return response, errInvalidCallReportSnapshot
	}
	response.Value = &accountCallReportSnapshot{TimeZone: *zone, ObservedAt: savedAt.UTC()}
	copy(response.Value.Months[:], months)
	response.State = "fresh"
	if response.ErrorCode != nil || months[2].Until != current[2].Until {
		response.State = "stale"
	}
	var count, seconds int64
	for _, month := range months {
		count += month.Count
		seconds += month.Seconds
	}
	response.Value.Average = accountCallAverage{Count: (count + 1) / 3, Minutes: (seconds + 90) / 180}
	return response, nil
}

func publishCallReport(ctx context.Context, tx pgx.Tx, account uuid.UUID, obs accountObservation) (queue.Outcome, error) {
	classification, err := lockAccountClassification(ctx, tx, account)
	if err != nil {
		return queue.Outcome{}, err
	}
	if classification == "Запрет работы" {
		return queue.Outcome{FailureCode: "account_blocked"}, nil
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO platform_manager.account_call_reports AS report(account_id, observed_at, time_zone, months)
		VALUES($1,$2,$3,$4)
		ON CONFLICT(account_id) DO UPDATE SET observed_at=EXCLUDED.observed_at,
		  saved_at=statement_timestamp(),time_zone=EXCLUDED.time_zone,months=EXCLUDED.months
		WHERE report.observed_at <= EXCLUDED.observed_at`, account, obs.At, obs.CallReport.TimeZone, obs.CallReport.Months)
	return queue.Outcome{}, err
}
