package productplatform

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
)

type externalMonth struct {
	Month    string `json:"month"`
	New      int    `json:"new_installations"`
	Existing int    `json:"existing"`
}
type externalMetrics struct {
	Started   int             `json:"started"`
	New       int             `json:"new_installations"`
	Activated int             `json:"activated_reported"`
	Contacts  int             `json:"with_contact"`
	Reviewed  int             `json:"reviewed"`
	Observed  int             `json:"observed_30d"`
	Active    int             `json:"active_usage"`
	Required  int             `json:"usage_days_required"`
	Window    int             `json:"usage_window_days"`
	Months    []externalMonth `json:"months"`
}

func (m managerHTTP) externalMetrics(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	if !m.externalAllowed(env.Actor) || !env.Actor.Grants["catalog.read"] {
		writeManagerStoreError(w, env.RequestID, errManagerPermission)
		return
	}
	product, err := managerUUID(r.PathValue("id"))
	if err != nil || product != m.options.External.Product {
		writeManagerStoreError(w, env.RequestID, errManagerNotFound)
		return
	}
	values, err := boundedAccountQuery(r.URL.RawQuery)
	zone := m.options.zone
	now := time.Now().In(zone)
	from := time.Date(now.Year(), now.Month()-11, 1, 0, 0, 0, 0, zone)
	until := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, zone)
	for key, entries := range values {
		if len(entries) != 1 || key != "from" && key != "to" {
			err = errManagerInput
			break
		}
		date, parseErr := time.ParseInLocation(time.DateOnly, entries[0], zone)
		if parseErr != nil {
			err = errManagerInput
			break
		}
		if key == "from" {
			from = date
		} else {
			until = date.AddDate(0, 0, 1)
		}
	}
	if err != nil || !from.Before(until) || until.After(from.AddDate(10, 0, 0)) {
		writeManagerError(w, 400, "validation_failed", env.RequestID, 0)
		return
	}
	result, err := m.metricPeriod(r.Context(), product, from, until)
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	writeLifecycleJSON(w, 200, result)
}

func (m managerHTTP) metricPeriod(ctx context.Context, product uuid.UUID, from, until time.Time) (externalMetrics, error) {
	out := externalMetrics{Window: m.options.WidgetObservationDays, Required: m.options.WidgetActiveDays}
	err := m.store.pool.QueryRow(ctx, `WITH cohort AS MATERIALIZED (
 SELECT d.external_id,d.mode,d.installed_at,d.reviewed_by,d.phone,d.last_received_at
 FROM platform_external.directory d WHERE d.product_id=$1 AND d.installed_at>=$2 AND d.installed_at<$3
 ), monthly AS (
 SELECT date_trunc('month',installed_at AT TIME ZONE $4) AS month,count(*) FILTER(WHERE mode='new') AS new_installations,
 count(*) FILTER(WHERE mode='existing') AS existing FROM cohort GROUP BY 1
 ), buckets AS (
 SELECT to_char(m,'YYYY-MM') AS month,coalesce(new_installations,0) AS new_installations,coalesce(existing,0) AS existing
 FROM generate_series(date_trunc('month',$2::timestamptz AT TIME ZONE $4),
 date_trunc('month',($3::timestamptz-interval '1 microsecond') AT TIME ZONE $4),interval '1 month') m
 LEFT JOIN monthly ON monthly.month=m)
 SELECT (SELECT count(*) FROM platform_external.attempts t JOIN platform_external.accounts a ON a.id=t.external_id
 WHERE a.product_id=$1 AND t.started_at>=$2 AND t.started_at<$3),
 count(*) FILTER(WHERE mode='new'),count(*),count(phone),count(reviewed_by),
 (SELECT count(*) FROM platform_external.directory WHERE product_id=$1 AND installed_at IS NOT NULL AND last_received_at>=statement_timestamp()-interval '30 days'),
 (SELECT count(*) FROM (SELECT u.external_id FROM platform_external.usage_days u JOIN platform_external.directory d USING(external_id)
 WHERE d.product_id=$1 AND u.attempt_id IS NULL AND u.day BETWEEN (statement_timestamp() AT TIME ZONE 'UTC')::date-($5::int-1)
 AND (statement_timestamp() AT TIME ZONE 'UTC')::date GROUP BY u.external_id HAVING count(*)>=$6) active),
 (SELECT jsonb_agg(b ORDER BY month) FROM buckets b)
 FROM cohort`, product, from, until, m.options.zone.String(), out.Window, out.Required).Scan(&out.Started, &out.New, &out.Activated, &out.Contacts, &out.Reviewed, &out.Observed, &out.Active, &out.Months)
	return out, err
}
