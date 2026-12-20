package httpmiddleware

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
)

type widgetFacts struct {
	account                   int64
	integration, installation uuid.UUID
	product, reason           string
}

// VerifiedWidget accepts only facts from a validated token and its bound installation.
func VerifiedWidget(w http.ResponseWriter, account int64, integration, installation uuid.UUID, product string) {
	if s, ok := w.(*statusWriter); ok {
		s.widget.account = account
		s.widget.integration = integration
		s.widget.installation = installation
		switch product {
		case "rkrs_compact_fields", "rkrs_client_avatar", "rkrs_dynamic_fields":
			s.widget.product = product
		default:
			s.widget.product = "other"
		}
	}
}

// WidgetReason accepts bounded application constants only, never provider text.
func WidgetReason(w http.ResponseWriter, reason string) {
	if s, ok := w.(*statusWriter); ok && s.widget.reason == "" {
		s.widget.reason = reason
	}
}

func WidgetAccessLog(ctx context.Context, logger *slog.Logger, reg prometheus.Registerer) func(http.Handler) http.Handler {
	failures := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "amocrm_widget_failures_total", Help: "Widget errors by registered route, verified product and bounded reason."}, []string{"route", "product", "status", "reason"})
	m := &widgetMonitor{failures: failures, samples: make(chan successSample, 2048),
		dropped: prometheus.NewCounter(prometheus.CounterOpts{Name: "amocrm_widget_samples_dropped_total", Help: "Successful request samples dropped at capacity."}),
		bursts:  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "amocrm_widget_success_bursts_total", Help: "Installation minutes with at least 300 successful reads of one route."}, []string{"route", "product"})}
	reg.MustRegister(failures, m.dropped, m.bursts)
	go m.run(ctx, logger)
	return accessLog(logger, m)
}

func (s *statusWriter) recordWidgetFailure(route string, counts *prometheus.CounterVec, logger *slog.Logger) *slog.Logger {
	if counts == nil || s.status < 400 || !strings.HasPrefix(route, "/api/v1/widget/") {
		return logger
	}
	f := s.widget
	if f.product == "" {
		f.product = "unverified"
	}
	if f.reason == "" {
		switch s.status {
		case 401:
			f.reason = "unauthorized"
		case 403:
			f.reason = "forbidden"
		case 429:
			f.reason = "inbound_limit"
		case 503:
			f.reason = "unavailable"
		default:
			f.reason = "other"
		}
	}
	counts.WithLabelValues(route, f.product, strconv.Itoa(s.status), f.reason).Inc()
	if f.account != 0 {
		return logger.With("reason_code", f.reason, "product", f.product, "account_id", f.account, "integration_id", f.integration, "installation_id", f.installation)
	}
	return logger.With("reason_code", f.reason)
}
