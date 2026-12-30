package componentruntime

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/platformaccess"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/servicerpc"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/distribution"
	store "github.com/sk1fy/amocrm-pro/internal/services/workforce/postgres"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpserver"
	"github.com/sk1fy/amocrm-pro/internal/workforcebridge"
	"github.com/sk1fy/amocrm-pro/internal/workforcecore"
)

// The embedded host is the worker, so only one process owns outbound CRM
// budgets. Core API uses exactly the same mTLS product port in either mode.
type WorkforceConfig struct {
	Mode, Address, Gateway, Listen, Identity, DSN string
	Pool                                          int32
}

func LoadWorkforce(role string) (WorkforceConfig, error) {
	c := WorkforceConfig{Mode: env("WORKFORCE_MODE", "off"), Address: env("WORKFORCE_ADDRESS", "workforce:9093"), Gateway: env("WORKFORCE_GATEWAY_ADDRESS", "worker:9094"), Listen: env("WORKFORCE_RPC_ADDRESS", ":9094"), Identity: env("WORKFORCE_IDENTITY_DIR", "/workforce-identity"), DSN: os.Getenv("WORKFORCE_DATABASE_URL")}
	if role == "workforce" {
		if c.Mode != "grpc" {
			return c, errors.New("standalone Workforce requires WORKFORCE_MODE=grpc")
		}
		c.Listen = env("WORKFORCE_RPC_ADDRESS", ":9093")
		for _, k := range []string{"DATABASE_URL", "ENCRYPTION_KEYS", "CORE_PLATFORM_ACCESS_PROOF_KEY_FILE", "AMOCRM_CLIENT_SECRET", "ACTIVITY_DATABASE_URL", "CRM_EVENTS_DATABASE_URL"} {
			if os.Getenv(k) != "" {
				return c, errors.New("standalone Workforce cannot receive other service secrets")
			}
		}
	} else if role != "api" && role != "worker" {
		return c, errors.New("invalid Workforce host")
	}
	if c.Mode == "off" {
		return c, nil
	}
	if c.Mode != "embedded" && c.Mode != "grpc" {
		return c, errors.New("WORKFORCE_MODE must be off, embedded or grpc")
	}
	if c.Mode == "embedded" {
		c.Address = c.Gateway
	}
	owns := role == "workforce" || role == "worker" && c.Mode == "embedded"
	if owns != (c.DSN != "") {
		return c, errors.New("only the Workforce database owner must receive WORKFORCE_DATABASE_URL")
	}
	var err error
	c.Pool, err = poolLimit("WORKFORCE_DB_MAX_CONNS", 5)
	return c, err
}
func (g *Graph) Workforce() api.Workforce { return g.components.Workforce() }

func (g *Graph) remoteWorkforce(c WorkforceConfig) error {
	client, err := g.connect(c.Address, c.Identity)
	if err != nil {
		return err
	}
	return g.components.Register(api.WorkforceService, client.Workforce, remotePlacement(), client.Ready)
}
func (g *Graph) localWorkforce(c WorkforceConfig, gw api.WorkforceGateway, ready func(context.Context) error, reg prometheus.Registerer) error {
	pool, err := openOwned(g.ctx, c.DSN, api.WorkforceService, c.Pool, reg)
	if err != nil {
		return err
	}
	g.closers = append(g.closers, pool.Close)
	dbReady := func(ctx context.Context) error {
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT bool_and(has_table_privilege(relation, privilege))
 FROM unnest(ARRAY['workforce_products','workforce_commands','workforce_publications','workforce_rounds','workforce_entries','workforce_receipts','workforce_positions']) relation
 CROSS JOIN unnest(ARRAY['SELECT','INSERT','UPDATE','DELETE']) privilege
 WHERE (relation<>'workforce_products' OR privilege<>'DELETE')
 AND (relation NOT IN ('workforce_commands','workforce_publications','workforce_receipts') OR privilege<>'UPDATE')`).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errors.New("workforce runtime permissions missing")
		}
		return nil
	}
	if err = dbReady(g.ctx); err != nil {
		return err
	}
	db := store.New(pool)
	app := workforce.New(db, gw)
	if err = g.components.Register(api.WorkforceService, app, ownedPlacement(c.Mode, c.Pool, 1), readyAll(dbReady, ready)); err != nil {
		return err
	}
	worker := distribution.NewWorker(db, gw, app.Refresh)
	ticks := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "workforce_queue_ticks_total", Help: "Workforce rounds processed by result."}, []string{"result"})
	if reg != nil {
		reg.MustRegister(ticks)
	}
	g.goRun(func(ctx context.Context) error {
		timer := time.NewTimer(0)
		defer timer.Stop()
		prune := time.NewTicker(5 * time.Minute)
		defer prune.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-prune.C:
				if err := db.Prune(ctx); err != nil && ctx.Err() == nil {
					slog.Warn("workforce retention failed")
				}
			case <-timer.C:
				worked, err := worker.Tick(ctx)
				wait := time.Second
				if err != nil && ctx.Err() == nil {
					ticks.WithLabelValues("error").Inc()
					slog.Warn("workforce round failed", "code", api.ErrorCode(err))
				} else if worked {
					ticks.WithLabelValues("processed").Inc()
					wait = 0
				}
				timer.Reset(wait)
			}
		}
	})
	return nil
}

// StartWorkforce is independent of the optional Activity/CRM Events graph.
// With the feature disabled no extra port, DSN, signer or certificates are read.
func StartWorkforce(ctx context.Context, role string, core *pgxpool.Pool, crm *amocrm.Client, reg prometheus.Registerer) (*Graph, error) {
	c, err := LoadWorkforce(role)
	if err != nil {
		return nil, err
	}
	g := newGraph(ctx)
	started := false
	defer func() {
		if !started {
			g.Close()
		}
	}()
	if c.Mode == "off" {
		started = true
		return g, g.components.Seal()
	}
	var gateway *workforcebridge.Gateway
	var adapter *workforcecore.Adapter
	if role == "worker" {
		signer, err := platformaccess.LoadSigner(os.Getenv("CORE_PLATFORM_ACCESS_PROOF_KID"), os.Getenv("CORE_PLATFORM_ACCESS_PROOF_KEY_FILE"))
		if err != nil {
			return nil, err
		}
		license, err := workforcebridge.NewLicense(os.Getenv("WORKFORCE_PLATFORM_ACCESS_ORIGIN"), signer)
		if err != nil {
			return nil, err
		}
		gateway = workforcebridge.NewGateway(core, crm, license)
		adapter = workforcecore.New(core, crm, gateway.Check)
		gateway.WorkforceSource = adapter
	}
	switch {
	case role == "workforce":
		client, e := g.connect(c.Gateway, c.Identity)
		if e != nil {
			return nil, e
		}
		err = g.localWorkforce(c, client.WorkforceGateway, client.Ready, reg)
	case role == "worker" && c.Mode == "embedded":
		err = g.localWorkforce(c, gateway, core.Ping, reg)
	default:
		err = g.remoteWorkforce(c)
	}
	if err != nil {
		return nil, err
	}
	if err = g.components.Seal(); err != nil {
		return nil, err
	}
	if role != "api" {
		endpoints := &servicerpc.Endpoints{Ready: g.Ready}
		if reg != nil {
			endpoints.Metrics = prometheus.WrapRegistererWithPrefix("workforce_", reg)
		}
		if role == "worker" && c.Mode == "grpc" {
			endpoints.WorkforceGateway = gateway
			// Gateway health must not recurse through product readiness.
			endpoints.Ready = core.Ping
		} else {
			endpoints.Workforce = g.Workforce()
		}
		if err = g.serve(c.Listen, c.Identity, endpoints); err != nil {
			return nil, err
		}
	}
	if adapter != nil {
		g.goRun(func(ctx context.Context) error { adapter.Deliver(ctx, g.Workforce().Ingest); return nil })
	}
	started = true
	return g, nil
}

func RunWorkforce(ctx context.Context) error {
	reg := prometheus.NewRegistry()
	reg.MustRegister(prometheus.NewGoCollector(), prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}))
	g, err := StartWorkforce(ctx, "workforce", nil, nil, reg)
	if err != nil {
		return err
	}
	defer g.Close()
	r := http.NewServeMux()
	r.HandleFunc("GET /live", httpserver.Live)
	r.HandleFunc("GET /ready", g.Readiness)
	r.HandleFunc("GET /components", g.Catalog)
	r.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	g.goRun(func(ctx context.Context) error {
		return httpserver.Run(ctx, httpserver.New(env("WORKFORCE_HEALTH_ADDRESS", ":8093"), r), slog.Default(), 10*time.Second)
	})
	select {
	case <-ctx.Done():
		return nil
	case <-g.Failed():
		return g.Err()
	}
}
