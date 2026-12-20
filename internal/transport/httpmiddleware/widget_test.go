package httpmiddleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
)

func TestWidgetMetricsBoundedIdentity(t *testing.T) {
	var buf bytes.Buffer
	reg := prometheus.NewRegistry()
	r := chi.NewRouter()
	r.Use(WidgetAccessLog(t.Context(), slog.New(slog.NewJSONHandler(&buf, nil)), reg))
	r.Get("/api/v1/widget/activation", func(w http.ResponseWriter, r *http.Request) {
		VerifiedWidget(w, 12345678, uuid.New(), uuid.New(), "rkrs_compact_fields")
		WidgetReason(w, "refresh_uncertain")
		w.WriteHeader(503)
	})
	req := httptest.NewRequest("GET", "/api/v1/widget/activation?token=secret-marker", nil)
	req.Header.Set("X-Auth-Token", "secret-marker")
	r.ServeHTTP(httptest.NewRecorder(), req)
	metrics, err := reg.Gather()
	if err != nil || len(metrics) != 2 || !strings.Contains(buf.String(), "12345678") || strings.Contains(buf.String(), "secret-marker") {
		t.Fatal("unexpected access diagnostics")
	}
	labels := metrics[0].String()
	if strings.Contains(labels, "12345678") || strings.Contains(labels, "secret-marker") || !strings.Contains(labels, "refresh_uncertain") {
		t.Fatal("unexpected metric labels")
	}
}

func TestSuccessfulWidgetBurst(t *testing.T) {
	reg := prometheus.NewRegistry()
	r := chi.NewRouter()
	r.Use(WidgetAccessLog(t.Context(), slog.New(slog.DiscardHandler), reg))
	id, integration := uuid.New(), uuid.New()
	r.Get("/api/v1/widget/connection", func(w http.ResponseWriter, r *http.Request) {
		VerifiedWidget(w, 123, integration, id, "rkrs_compact_fields")
		w.WriteHeader(204)
	})
	for range repeatThreshold * 2 {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/widget/connection", nil))
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		metrics, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range metrics {
			if m.GetName() == "amocrm_widget_success_bursts_total" {
				if m.Metric[0].GetCounter().GetValue() != 1 || strings.Contains(m.String(), id.String()) {
					t.Fatal("unexpected burst labels or count")
				}
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no burst detected")
}
