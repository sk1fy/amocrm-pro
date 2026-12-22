package sona

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
)

// Platform accepts only previously validated messages. The original bytes
// preserve the 2 MiB limit even if escaping text during encoding would grow it.
type Platform interface {
	SendSona(context.Context, string, uuid.UUID, []byte) (string, error)
	SonaStatus(context.Context, int64) (Status, error)
}

type Receiver struct {
	policy   *Policy
	platform Platform
	limit    *limiter
	inflight chan struct{}
	rejected atomic.Int64
	outcomes *prometheus.CounterVec
	partials *prometheus.CounterVec
	latency  prometheus.Histogram
}

func NewReceiver(cfg Config, client Platform, proxies []netip.Prefix, registry prometheus.Registerer) (*Receiver, error) {
	policy, err := NewPolicy(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Enabled && client == nil {
		return nil, ErrUnavailable
	}
	r := &Receiver{
		policy: policy, platform: client, limit: newLimiter(proxies), inflight: make(chan struct{}, 16),
		outcomes: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "amocrm_sona_events_total", Help: "Sona browser ingress by validated type and bounded result."}, []string{"type", "result"}),
		partials: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "amocrm_sona_partial_snapshots_total", Help: "Accepted partial Sona browser snapshots."}, []string{"type"}),
		latency:  prometheus.NewHistogram(prometheus.HistogramOpts{Name: "amocrm_sona_request_duration_seconds", Help: "Sona event processing including the Platform call."}),
	}
	if registry != nil {
		registry.MustRegister(r.outcomes, r.partials, r.latency)
	}
	return r, nil
}

func (h *Receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Origin")
	origin := r.Header.Get("Origin")
	allowed := len(r.Header.Values("Origin")) == 1 && h.policy.AllowsOrigin(origin)
	if r.Method == http.MethodOptions {
		if !allowed || r.URL.RawQuery != "" || r.URL.ForceQuery ||
			len(r.Header.Values("Access-Control-Request-Method")) != 1 || r.Header.Get("Access-Control-Request-Method") != http.MethodPost ||
			len(r.Header.Values("Access-Control-Request-Headers")) != 1 ||
			!strings.EqualFold(strings.TrimSpace(r.Header.Get("Access-Control-Request-Headers")), "content-type") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", http.MethodPost)
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	defer prometheus.NewTimer(h.latency).ObserveDuration()
	kind := "unknown"
	fail := func(err error) {
		h.rejected.Add(1)
		code, _ := responseError(err)
		h.outcomes.WithLabelValues(kind, code.Error()).Inc()
		WriteError(w, err)
	}
	if !allowed {
		fail(ErrForbidden)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Access-Control-Expose-Headers", "Retry-After")
	if !h.limit.allow(r, origin, time.Now()) {
		fail(ErrRateLimited)
		return
	}
	select {
	case h.inflight <- struct{}{}:
		defer func() { <-h.inflight }()
	default:
		fail(ErrRateLimited)
		return
	}
	ev, raw, err := h.policy.read(w, r, time.Now())
	if err != nil {
		fail(err)
		return
	}
	kind = ev.Type
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := h.platform.SendSona(ctx, origin, ev.EventID, raw)
	if err != nil {
		fail(err)
		return
	}
	switch result {
	case "accepted", "duplicate", "stale":
	default:
		fail(ErrUnavailable)
		return
	}
	h.outcomes.WithLabelValues(kind, result).Inc()
	if ev.partial && result == "accepted" {
		h.partials.WithLabelValues(kind).Inc()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	// UUIDv4 accepts upper-case hex too. Echo the actual wire spelling.
	_ = json.NewEncoder(w).Encode(map[string]string{"event_id": ev.wireID, "result": result})
}

type Diagnostics struct {
	Status
	ProductCode string `json:"product_code"`
	Enabled     bool   `json:"enabled"`
	Rejected    int64  `json:"rejected"`
}

func (h *Receiver) Diagnostics(ctx context.Context, accountID int64) (Diagnostics, error) {
	d := Diagnostics{ProductCode: ProductCode, Enabled: h.policy.catalogVersion != "", Rejected: h.rejected.Load()}
	if h.platform == nil {
		return d, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var err error
	d.Status, err = h.platform.SonaStatus(ctx, accountID)
	return d, err
}
