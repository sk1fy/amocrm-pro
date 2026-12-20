package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// Sample independently from API requests and Prometheus scrapes. All labels
// come from this fixed list, never from an incoming claim.
func monitorWidgetHealth(ctx context.Context, pool *pgxpool.Pool, reg prometheus.Registerer, log *slog.Logger) {
	states := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "amocrm_widget_installations", Help: "Current widget recovery states."}, []string{"product", "reason"})
	last := prometheus.NewGauge(prometheus.GaugeOpts{Name: "amocrm_widget_health_last_success_seconds", Help: "Unix timestamp of last successful widget health sample."})
	reg.MustRegister(states, last)
	go func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for ctx.Err() == nil {
			pass, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := sampleWidgetHealth(pass, pool, states)
			cancel()
			if err == nil {
				last.SetToCurrentTime()
			} else if ctx.Err() == nil {
				log.Warn("widget health sample failed")
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

func sampleWidgetHealth(ctx context.Context, pool *pgxpool.Pool, states *prometheus.GaugeVec) error {
	rows, err := pool.Query(ctx, `SELECT p.code,
 count(*) FILTER(WHERE i.status='active' AND a.status='active' AND c.lease_token IS NOT NULL AND c.lease_until<now()-interval '10 minutes' AND c.expires_at<now()),
 count(*) FILTER(WHERE a.status='reauth_required'),count(*) FILTER(WHERE r.resolved_at IS NULL AND r.opened_at IS NOT NULL),
 count(*) FILTER(WHERE a.id IS NOT NULL AND cur.installation_id IS NULL),
 count(*) FILTER(WHERE a.status='pending' AND EXISTS(SELECT FROM platform_lifecycle_ledger l WHERE l.installation_id=a.id AND l.sequence=1 AND l.reason='legacy_import'))
 FROM (VALUES('rkrs_compact_fields'),('rkrs_client_avatar'),('rkrs_dynamic_fields')) p(code)
 LEFT JOIN integrations i ON i.code=p.code LEFT JOIN installations a ON a.integration_id=i.id
 LEFT JOIN platform_lifecycle_cursors cur ON cur.installation_id=a.id
 LEFT JOIN oauth_credentials c ON c.installation_id=a.id
 LEFT JOIN platform_lifecycle_reconciliation r ON r.installation_id=a.id AND r.reason='widget_position_drift'
 GROUP BY p.code`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var code string
		var stale, reauth, drift, noCursor, pending int64
		if err = rows.Scan(&code, &stale, &reauth, &drift, &noCursor, &pending); err != nil {
			return err
		}
		states.WithLabelValues(code, "abandoned_refresh").Set(float64(stale))
		states.WithLabelValues(code, "reauth_required").Set(float64(reauth))
		states.WithLabelValues(code, "missing_cursor").Set(float64(noCursor))
		states.WithLabelValues(code, "legacy_pending").Set(float64(pending))
		states.WithLabelValues(code, "position_drift").Set(float64(drift))
	}
	return rows.Err()
}
