package httpmiddleware

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
)

const repeatThreshold = 300

type successKey struct {
	installation uuid.UUID
	route        string
}
type successSample struct {
	key     successKey
	product string
	minute  int64
}
type widgetMonitor struct {
	failures *prometheus.CounterVec
	samples  chan successSample
	dropped  prometheus.Counter
	bursts   *prometheus.CounterVec
}

func (m *widgetMonitor) observeSuccess(s *statusWriter, route, method string, at time.Time) {
	if method != "GET" || s.widget.installation == uuid.Nil || (route != "/api/v1/widget/connection" && route != "/api/v1/widget/activation") {
		return
	}
	sample := successSample{successKey{s.widget.installation, route}, s.widget.product, at.Unix() / 60}
	select {
	case m.samples <- sample:
	default:
		m.dropped.Inc()
	}
}

// One bounded window, independent of database and Prometheus latency. An ID
// is logged once per burst and never becomes a time-series label.
func (m *widgetMonitor) run(ctx context.Context, log *slog.Logger) {
	window := make(map[successKey]int)
	var minute int64
	for {
		select {
		case <-ctx.Done():
			return
		case s := <-m.samples:
			if s.minute > minute {
				clear(window)
				minute = s.minute
			}
			if s.minute < minute {
				continue
			}
			if _, ok := window[s.key]; !ok && len(window) >= 20000 {
				m.dropped.Inc()
				continue
			}
			window[s.key]++
			if window[s.key] == repeatThreshold {
				m.bursts.WithLabelValues(s.key.route, s.product).Inc()
				log.Warn("repeated successful widget requests", "installation_id", s.key.installation, "route", s.key.route, "product", s.product, "threshold", repeatThreshold)
			}
		}
	}
}
