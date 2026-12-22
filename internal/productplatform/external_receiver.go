package productplatform

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

type ExternalOptions struct {
	Policy   *sona.Policy
	Product  uuid.UUID
	Readers  map[uuid.UUID]bool
	FreshFor time.Duration
	Enabled  bool
}

func ParseExternalOptions(env func(string) string) (*ExternalOptions, error) {
	cfg, err := sona.LoadConfig(env)
	if err != nil {
		return nil, err
	}
	policy, err := sona.NewPolicy(cfg)
	if err != nil {
		return nil, err
	}
	opt := &ExternalOptions{Policy: policy, Enabled: cfg.Enabled, Readers: map[uuid.UUID]bool{}, FreshFor: 24 * time.Hour}
	if raw := env("SONA_FRESH_FOR"); raw != "" {
		opt.FreshFor, err = time.ParseDuration(raw)
		if err != nil || opt.FreshFor <= 0 {
			return nil, errors.New("invalid SONA_FRESH_FOR")
		}
	}
	if raw := env("SONA_MANAGER_SUBJECTS"); raw != "" {
		for _, key := range strings.Split(raw, ",") {
			id, err := managerUUID(strings.TrimSpace(key))
			if err != nil {
				return nil, errors.New("invalid SONA_MANAGER_SUBJECTS")
			}
			opt.Readers[id] = true
		}
	}
	if raw := env("SONA_PRODUCT_ID"); raw != "" || cfg.Enabled || len(opt.Readers) > 0 {
		opt.Product, err = managerUUID(raw)
		if err != nil {
			return nil, errors.New("SONA_PRODUCT_ID must identify the FREE catalog product")
		}
	}
	return opt, nil
}

const externalBinding = `SELECT EXISTS (SELECT 1 FROM platform_lifecycle.products p
 JOIN platform_lifecycle.product_trial_revisions r ON r.product_id=p.id AND r.version=p.catalog_policy_version
 WHERE p.id=$1 AND p.code='sona_a5x' AND p.line='FREE' AND p.availability IN ('pilot','active')
 AND p.tariff_version IS NULL AND r.rule='free'
 AND NOT EXISTS (SELECT FROM platform_lifecycle.integrations x WHERE x.product_id=p.id))`

type ExternalReceiver struct {
	pool     *pgxpool.Pool
	options  *ExternalOptions
	now      func() time.Time
	expired  prometheus.Counter
	failures prometheus.Counter
}

func NewExternalReceiver(ctx context.Context, pool *pgxpool.Pool, opt *ExternalOptions, registry prometheus.Registerer) (*ExternalReceiver, error) {
	r := &ExternalReceiver{pool: pool, options: opt, now: time.Now, expired: prometheus.NewCounter(prometheus.CounterOpts{Name: "platform_external_expired_attempts_total", Help: "Expired pending attempts."})}
	r.failures = prometheus.NewCounter(prometheus.CounterOpts{Name: "platform_external_cleanup_errors_total", Help: "Failed cleanup attempts."})
	registry.MustRegister(r.expired, r.failures)
	if opt.Enabled {
		var bound bool
		if err := pool.QueryRow(ctx, externalBinding, opt.Product).Scan(&bound); err != nil || !bound {
			return nil, errors.New("Sona requires a dedicated FREE pilot or active product without integration references")
		}
	}
	return r, nil
}

func (h *ExternalReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if len(r.Header.Values("X-Platform-Actor")) > 0 {
		sona.WriteError(w, sona.ErrForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if r.URL.Path == sona.StatusPath && r.Method == http.MethodGet {
		h.status(ctx, w, r)
		return
	}
	if _, err := managerUUID(singleManagerHeader(r.Header, "X-Request-ID")); err != nil || r.URL.Path != sona.InternalPath {
		sona.WriteError(w, sona.ErrInvalidRequest)
		return
	}
	at := h.now().UTC()
	e, err := h.options.Policy.ReadEvent(w, r, at)
	if err != nil {
		sona.WriteError(w, err)
		return
	}
	receipt, err := h.record(ctx, e, at)
	if err != nil {
		sona.WriteError(w, err)
		return
	}
	writeLifecycleJSON(w, http.StatusAccepted, receipt)
}

func (h *ExternalReceiver) status(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	var status sona.Status
	var account *int64
	if r.URL.RawQuery != "" {
		id, err := strconv.ParseInt(r.URL.Query().Get("account_id"), 10, 64)
		if err != nil || id <= 0 || r.URL.RawQuery != "account_id="+strconv.FormatInt(id, 10) {
			sona.WriteError(w, sona.ErrInvalidRequest)
			return
		}
		account = &id
	}
	err := h.pool.QueryRow(ctx, `SELECT last_received_at,widget_version FROM platform_external.directory
 WHERE product_id=$1 AND ($2::bigint IS NULL OR (amo_account_id=$2 AND link_state='verified'))
 ORDER BY last_received_at DESC LIMIT 1`, h.options.Product, account).Scan(&status.LastReceivedAt, &status.WidgetVersion)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		sona.WriteError(w, sona.ErrUnavailable)
		return
	}
	writeLifecycleJSON(w, http.StatusOK, status)
}

// Expiry runs independently of the ingress switch, including during rollback.
func (h *ExternalReceiver) Cleanup(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		cleanup, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := h.expire(cleanup, h.now().UTC()); err != nil && ctx.Err() == nil {
			h.failures.Inc()
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (h *ExternalReceiver) expire(ctx context.Context, now time.Time) error {
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var count int
	err = tx.QueryRow(ctx, `WITH expired AS (
 UPDATE platform_external.attempts SET expired=true,name=NULL,phone=NULL
 WHERE installed_at IS NULL AND NOT expired AND first_at<=$1 RETURNING id
 ), clear_pending AS (DELETE FROM platform_external.observations WHERE attempt_id IN (SELECT id FROM expired)),
 clear_usage AS (DELETE FROM platform_external.usage_days WHERE attempt_id IN (SELECT id FROM expired))
 SELECT count(*) FROM expired`, now.Add(-24*time.Hour)).Scan(&count)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM platform_external.snapshots WHERE expires_at<=$1`, now); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	h.expired.Add(float64(count))
	return nil
}
