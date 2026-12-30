package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/sk1fy/amocrm-pro/internal/admincommand"
	"github.com/sk1fy/amocrm-pro/internal/adminread"
	"github.com/sk1fy/amocrm-pro/internal/apicontract"
	"github.com/sk1fy/amocrm-pro/internal/buildinfo"
	"github.com/sk1fy/amocrm-pro/internal/componentruntime"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/installations"
	amocrmclient "github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	oauthflow "github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/oauthlimit"
	"github.com/sk1fy/amocrm-pro/internal/platform/config"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	"github.com/sk1fy/amocrm-pro/internal/platform/logging"
	"github.com/sk1fy/amocrm-pro/internal/platform/postgres"
	"github.com/sk1fy/amocrm-pro/internal/platformaccess"
	"github.com/sk1fy/amocrm-pro/internal/services/leadstatus"
	"github.com/sk1fy/amocrm-pro/internal/sona"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpmiddleware"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpserver"
	"github.com/sk1fy/amocrm-pro/internal/webhook"
	"github.com/sk1fy/amocrm-pro/internal/widgetapi"
	"github.com/sk1fy/amocrm-pro/internal/widgetauth"
	"github.com/sk1fy/amocrm-pro/internal/widgetcors"
	"github.com/sk1fy/amocrm-pro/internal/widgetlimit"
	"github.com/sk1fy/amocrm-pro/internal/widgetusage"
	"github.com/sk1fy/amocrm-pro/internal/workforcebridge"
	"golang.org/x/time/rate"
)

func main() {
	if buildinfo.PrintVersion(os.Args, os.Stdout) {
		return
	}
	if err := run(); err != nil {
		slog.Error("api stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadAPI()
	if err != nil {
		return err
	}
	logger := logging.New(cfg.ServiceName, cfg.Environment, cfg.LogLevel)
	slog.SetDefault(logger)
	keyRing, err := cryptox.ParseKeyRing(cfg.EncryptionKeys, cfg.EncryptionKeyVersion)
	if err != nil {
		return err
	}

	var proofSigner *platformaccess.Signer
	proofKID := os.Getenv("CORE_PLATFORM_ACCESS_PROOF_KID")
	proofKey := os.Getenv("CORE_PLATFORM_ACCESS_PROOF_KEY_FILE")
	if proofKID != "" || proofKey != "" {
		proofSigner, err = platformaccess.LoadSigner(proofKID, proofKey)
		if err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	databaseContext, cancel := context.WithTimeout(ctx, cfg.DatabaseTimeout)
	pool, err := postgres.Open(databaseContext, cfg.DatabaseURL, cfg.ServiceName, cfg.DBMaxConns)
	cancel()
	if err != nil {
		return err
	}
	defer pool.Close()
	componentConfig, err := componentruntime.Load("api")
	if err != nil {
		return err
	}
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		prometheus.NewGoCollector(),
		prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}),
	)
	components, err := componentruntime.StartAPI(ctx, componentConfig, pool, registry)
	if err != nil {
		return err
	}
	defer components.Close()
	workforceGraph, err := componentruntime.StartWorkforce(ctx, "api", pool, nil, registry)
	if err != nil {
		return err
	}
	defer workforceGraph.Close()
	go func() {
		select {
		case <-components.Failed():
			stop()
		case <-ctx.Done():
		}
	}()

	installationStore := installations.NewStore(pool)
	webhookStore := webhook.NewStore(pool)
	jobStore := jobs.NewStore(pool)
	webhookIngressMetrics := webhook.NewIngressMetrics(registry)
	webhookIngressLimiter, err := webhook.NewIngressLimiter(webhook.IngressLimiterConfig{
		GlobalRate:        rate.Limit(cfg.WebhookGlobalRate),
		GlobalBurst:       cfg.WebhookGlobalBurst,
		InstallationRate:  rate.Limit(cfg.WebhookInstallationRate),
		InstallationBurst: cfg.WebhookInstallationBurst,
		InactiveTTL:       cfg.WebhookLimiterInactiveTTL,
	}, webhookIngressMetrics)
	if err != nil {
		return err
	}
	limiterContext, stopLimiter := context.WithCancel(ctx)
	limiterDone := make(chan struct{})
	go func() {
		defer close(limiterDone)
		webhookIngressLimiter.Run(limiterContext)
	}()
	defer func() {
		stopLimiter()
		<-limiterDone
	}()
	webhookHandler := webhook.NewHandler(
		installationStore,
		webhookStore,
		logger,
		cfg.MaxWebhookBody,
		cfg.WebhookTimeout,
		webhookIngressLimiter,
	)

	externalHTTPClient := &http.Client{
		Timeout: cfg.ExternalRequestTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	var oauthGateway oauthflow.OAuthGateway = oauthflow.NewGateway(amocrmclient.NewOAuthClient(externalHTTPClient))
	if components.AccountReader != nil {
		oauthGateway = oauthflow.WithAccountReader(oauthGateway, components.AccountReader)
	}
	oauthStore := oauthflow.NewStore(pool, keyRing)
	if bootstrap := cfg.BootstrapIntegration; bootstrap != nil {
		bootstrapContext, bootstrapCancel := context.WithTimeout(ctx, cfg.DatabaseTimeout)
		integration, bootstrapErr := oauthStore.EnsureIntegration(bootstrapContext, oauthflow.IntegrationInput{
			Code: bootstrap.Code, ClientID: bootstrap.ClientID,
			ClientSecret: bootstrap.ClientSecret, RedirectURI: bootstrap.RedirectURI,
			WebhookEvents: bootstrap.WebhookEvents,
		})
		bootstrapCancel()
		if bootstrapErr != nil {
			return bootstrapErr
		}
		logger.Info("integration bootstrap applied", "integration_id", integration.ID, "integration_code", integration.Code)
	}
	oauthService, err := oauthflow.NewService(
		oauthStore, keyRing, oauthGateway, cfg.OAuthStateTTL, cfg.ExternalRequestTimeout,
		oauthflow.InstallLimits{Rate: cfg.OAuthIdentityRate, Burst: cfg.OAuthIdentityBurst,
			InactiveTTL: cfg.OAuthLimiterInactiveTTL, MaxEntries: cfg.OAuthLimiterMaxEntries},
	)
	if err != nil {
		return err
	}
	oauthHandler := oauthflow.NewHandler(oauthService, logger)
	oauthLimiter, err := oauthlimit.New(oauthlimit.Config{
		IPRate: cfg.OAuthIPRate, IPBurst: cfg.OAuthIPBurst,
		IdentityRate: cfg.OAuthIdentityRate, IdentityBurst: cfg.OAuthIdentityBurst,
		InactiveTTL: cfg.OAuthLimiterInactiveTTL, MaxEntries: cfg.OAuthLimiterMaxEntries,
		TrustedProxies: cfg.OAuthTrustedProxyCIDRs,
	}, registry)
	if err != nil {
		return err
	}
	oauthLimitContext, stopOAuthLimiter := context.WithCancel(ctx)
	oauthLimitDone := make(chan struct{})
	go func() { defer close(oauthLimitDone); oauthLimiter.Run(oauthLimitContext) }()
	defer func() { stopOAuthLimiter(); <-oauthLimitDone }()

	widgetAuthenticator, err := widgetauth.NewAuthenticator(
		widgetauth.NewStore(pool), keyRing,
		widgetauth.WithLeeway(cfg.WidgetJWTLeeway),
		widgetauth.WithMaxLifetime(cfg.WidgetJWTMaxLifetime),
		widgetauth.WithLogger(logger),
	)
	if err != nil {
		return err
	}
	widgetBudget := widgetlimit.Config{
		IntegrationRate: cfg.WidgetIntegrationRate, IntegrationBurst: cfg.WidgetIntegrationBurst,
		InstallationRate: cfg.WidgetInstallationRate, InstallationBurst: cfg.WidgetInstallationBurst,
		InactiveTTL: cfg.WidgetLimiterInactiveTTL, MaxEntries: cfg.WidgetLimiterMaxEntries,
	}
	// Preserve the existing per-class ceilings. Opening a card typically
	// spends one connection and one activation check in quick succession.
	widgetLimiter, err := widgetlimit.New(widgetBudget, registry)
	if err != nil {
		return err
	}
	connectionLimiter, err := widgetlimit.New(widgetBudget, prometheus.WrapRegistererWithPrefix("connection_", registry))
	if err != nil {
		return err
	}
	activationLimiter, err := widgetlimit.New(widgetBudget, prometheus.WrapRegistererWithPrefix("activation_", registry))
	if err != nil {
		return err
	}
	widgetLimitContext, stopWidgetLimiter := context.WithCancel(ctx)
	var sweeps sync.WaitGroup
	for _, lim := range []*widgetlimit.Limiter{widgetLimiter, connectionLimiter, activationLimiter} {
		sweeps.Go(func() { lim.Run(widgetLimitContext) })
	}
	defer func() { stopWidgetLimiter(); sweeps.Wait() }()
	widgetActionStore := widgetapi.NewActionStore(pool, jobStore)
	widgetHandler := widgetapi.NewHandler(jobStore, widgetActionStore)
	leadStatusModule := leadstatus.NewModule(pool, jobStore)
	leadStatusModule.RegisterResults(widgetHandler)

	router := chi.NewRouter()
	router.Use(httpmiddleware.RequestID)
	router.Use(httpmiddleware.Recover(logger))
	router.Use(httpmiddleware.WidgetAccessLog(ctx, logger, registry))
	httpserver.RegisterPublicSystemRoutes(router)
	router.Method(apicontract.CompanyCabinetActivation.Method, apicontract.CompanyCabinetActivation.Path,
		companyCabinetActivation(func(ctx context.Context) (bool, error) {
			var activated bool
			err := pool.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT FROM integrations i
					JOIN installations a ON a.integration_id=i.id
					JOIN oauth_credentials c ON c.installation_id=a.id
					WHERE i.code='rakurscrm-manager' AND i.status='active'
						AND a.account_domain=$1 AND a.status='active'
				)`, companyCabinetHost).Scan(&activated)
			return activated, err
		}))
	registerOAuthBrowserRoutes(router, oauthHandler, oauthLimiter)
	router.Method(apicontract.OAuthDisconnect.Method, apicontract.OAuthDisconnect.Path, oauthLimiter.Middleware(oauthflow.NewDisconnectHandler(oauthStore)))
	router.Method(apicontract.WebhookReceive.Method, apicontract.WebhookReceive.Path, http.HandlerFunc(webhookHandler.Receive))
	sonaConfig, err := sona.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	var sonaPlatform sona.Platform
	if sonaConfig.Enabled {
		client, err := corelifecycle.NewSonaClient(os.Getenv("PLATFORM_ACTIVATION_ORIGIN"), os.Getenv("PLATFORM_CORE_IDENTITY_DIR"))
		if err != nil {
			return err
		}
		defer client.Close()
		sonaPlatform = client
	}
	sonaReceiver, err := sona.NewReceiver(sonaConfig, sonaPlatform, cfg.OAuthTrustedProxyCIDRs, registry)
	if err != nil {
		return err
	}
	router.Method(apicontract.SonaPreflight.Method, apicontract.SonaPreflight.Path, sonaReceiver)
	router.Method(apicontract.SonaEvent.Method, apicontract.SonaEvent.Path, sonaReceiver)
	widgetCORSMiddleware := widgetcors.Middleware(widgetcors.NewPostgresAuthorizer(pool))
	widgetRoute := func(consume bool, handler http.Handler) http.Handler {
		return protectWidgetRoute(widgetAuthenticator, widgetLimiter, widgetCORSMiddleware, consume, handler)
	}
	var activation *corelifecycle.ActivationClient
	var catalog *corelifecycle.CatalogClient
	lifecycleStore := corelifecycle.NewStore(pool)
	statusAuth, err := widgetauth.NewAuthenticator(widgetauth.NewStatusStore(pool), keyRing, widgetauth.WithLeeway(cfg.WidgetJWTLeeway), widgetauth.WithMaxLifetime(cfg.WidgetJWTMaxLifetime), widgetauth.WithLogger(logger))
	if err != nil {
		return err
	}
	// Installation requests can precede the OAuth callback. Keep the
	// signature, replay and exact issuer checks on every actual request.
	activationCORS := widgetcors.Middleware(amoCRMConnectionOrigins{})
	licenseCORS := widgetcors.MethodMiddleware(amoCRMConnectionOrigins{}, http.MethodPost)
	licenseRoute := func(consume bool, h http.Handler) http.Handler {
		return protectWidgetRoute(widgetAuthenticator, widgetLimiter, licenseCORS, consume, h)
	}
	statusRoute := func(consume bool, handler http.Handler) http.Handler {
		read := protectWidgetRoute(statusAuth, activationLimiter, activationCORS, consume, handler)
		write := protectWidgetRoute(statusAuth, widgetLimiter, activationCORS, consume, handler)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				read.ServeHTTP(w, r)
				return
			}
			write.ServeHTTP(w, r)
		})
	}
	registerWidgetConnection(router, lifecycleStore, statusAuth, connectionLimiter)
	if origin := os.Getenv("PLATFORM_ACTIVATION_ORIGIN"); origin != "" {
		activation, err = corelifecycle.NewActivationClient(origin, os.Getenv("PLATFORM_CORE_IDENTITY_DIR"))
		if err != nil {
			return err
		}
		defer activation.Close()
		catalog, err = corelifecycle.NewCatalogClient(origin, os.Getenv("PLATFORM_CORE_IDENTITY_DIR"))
		if err != nil {
			return err
		}
		defer catalog.Close()
		accountLicense, err := corelifecycle.NewAccountLicenseClient(origin, os.Getenv("PLATFORM_CORE_IDENTITY_DIR"))
		if err != nil {
			return err
		}
		defer accountLicense.Close()
		oauthStore.SetInstallPolicy(catalog.AllowsNewInstallation)
		provider := oauthflow.NewTokenProvider(pool, keyRing, oauthGateway)
		go provider.RunRefreshRecovery(ctx, logger, false)
		crm := amocrmclient.NewClient(externalHTTPClient, provider)
		crm.SetMetrics(amocrmclient.NewMetrics(registry))
		registerWidgetActivation(router, lifecycleStore, crm, activation, statusRoute, activationCORS)
		registerWidgetUsage(router, widgetusage.NewStore(pool), lifecycleStore.AccessProofScope, activation, widgetRoute, widgetCORSMiddleware)
		registerWidgetAccountLicense(router, lifecycleStore, accountLicense.Report, licenseRoute, licenseCORS)
	}
	workRoute := func(consume bool, next http.Handler) http.Handler {
		return widgetRoute(consume, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := widgetauth.PrincipalFromContext(r.Context())
			if !ok {
				http.Error(w, "unauthenticated", http.StatusUnauthorized)
				return
			}
			allowed, err := lifecycleStore.CanUseWidget(r.Context(), p, catalog, activation)
			if err != nil {
				httpmiddleware.WidgetReason(w, "work_activation_lookup")
				platformaccess.WriteError(w, r.Context(), http.StatusServiceUnavailable, "activation_unavailable", 0)
				return
			}
			if !allowed {
				httpmiddleware.WidgetReason(w, "work_activation_required")
				platformaccess.WriteError(w, r.Context(), http.StatusForbidden, "activation_required", 0)
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
	if port := workforceGraph.Workforce(); port != nil {
		workforcebridge.Register(router, pool, port, workRoute, widgetCORSMiddleware)
	}
	if proofSigner != nil {
		registerPlatformAccessProof(router, corelifecycle.NewStore(pool), proofSigner,
			cfg.DatabaseTimeout, workRoute, widgetCORSMiddleware)
	}
	if components.Bridge != nil {
		components.Bridge.ConfigureShare(cfg.ActivityAppOrigins, cfg.ActivityManagementToken)
		components.Bridge.RegisterHTTP(router, func(handler http.Handler) http.Handler { return workRoute(true, handler) }, func(handler http.Handler) http.Handler { return workRoute(false, handler) })
		components.Bridge.RegisterShareHTTP(router)
	}
	router.Method(apicontract.WidgetBootstrap.Method, apicontract.WidgetBootstrap.Path,
		widgetRoute(true, http.HandlerFunc(widgetHandler.Bootstrap)))
	router.Method(apicontract.WidgetPing.Method, apicontract.WidgetPing.Path,
		workRoute(false, http.HandlerFunc(widgetHandler.Ping)))
	leadStatusModule.RegisterHTTP(router, func(handler http.Handler) http.Handler {
		return workRoute(false, handler)
	})
	router.Method(apicontract.WidgetJob.Method, apicontract.WidgetJob.Path,
		workRoute(true, http.HandlerFunc(widgetHandler.JobStatus)))
	for _, widgetRouteContract := range []apicontract.Route{
		apicontract.WidgetBootstrap,
		apicontract.WidgetPing,
		apicontract.WidgetJob,
	} {
		router.Method(http.MethodOptions, widgetRouteContract.Path,
			widgetCORSMiddleware(http.NotFoundHandler()))
	}
	router.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	})

	managementRouter := chi.NewRouter()
	managementRouter.Use(httpmiddleware.RequestID)
	managementRouter.Use(httpmiddleware.Recover(logger))
	managementRouter.Use(httpmiddleware.AccessLog(logger))
	httpserver.RegisterManagementRoutes(
		managementRouter,
		pool,
		cfg.DatabaseTimeout,
		promhttp.HandlerFor(registry, promhttp.HandlerOpts{}),
	)
	if components.Bridge != nil {
		// Product readiness must not withdraw unrelated Core widget traffic.
		managementRouter.Get("/components/activity/ready", components.Readiness)
		managementRouter.Get("/components", components.Catalog)
	}

	if workforceGraph.Workforce() != nil {
		managementRouter.Get("/components/workforce/ready", workforceGraph.Readiness)
		managementRouter.Get("/components/workforce", workforceGraph.Catalog)
	}
	publicServer := httpserver.New(cfg.HTTPAddress, router)
	managementServer := httpserver.New(cfg.ManagementHTTPAddress, managementRouter)
	servers := []*http.Server{publicServer, managementServer}
	if cfg.AdminHTTPAddress != "" {
		adminRouter := chi.NewRouter()
		adminRouter.Use(httpmiddleware.RequestID)
		adminRouter.Use(httpmiddleware.Recover(logger))
		adminRouter.Use(httpmiddleware.AccessLog(logger))
		adminread.Register(adminRouter, adminread.Dependencies{
			Sona:     sonaReceiver,
			Pool:     pool,
			Timeout:  cfg.DatabaseTimeout,
			Token:    cfg.AdminAPIToken,
			Logger:   logger,
			Revision: buildinfo.SourceRevision(),
			Bridge:   components.Bridge,
			RuntimeCatalog: func() any {
				return components.Snapshot()
			},
		})
		admincommand.Register(adminRouter, admincommand.NewStore(pool, keyRing, cfg.DatabaseTimeout, cfg.PublicBaseURL, components.Bridge, leadstatus.NewRuleStore(pool)))
		servers = append(servers, httpserver.New(cfg.AdminHTTPAddress, adminRouter))
	}
	var snapshotOutcome <-chan error
	if address := os.Getenv("PLATFORM_SNAPSHOT_RPC_ADDRESS"); address != "" {
		snapshotServer, outcome, err := startPlatformSnapshot(pool, address)
		if err != nil {
			return err
		}
		defer snapshotServer.Stop()
		snapshotOutcome = outcome
	}
	snapshotFailure := make(chan error, 1)
	go func() {
		select {
		case err := <-snapshotOutcome:
			snapshotFailure <- err
			stop()
		case <-ctx.Done():
		}
	}()
	if err := httpserver.RunAll(ctx, logger, cfg.ShutdownTimeout, servers...); err != nil {
		return err
	}
	select {
	case err := <-snapshotFailure:
		return err
	default:
		return components.Err()
	}
}

func registerOAuthBrowserRoutes(router chi.Router, handler *oauthflow.Handler, limiter *oauthlimit.Limiter) {
	limited := func(next http.HandlerFunc) http.Handler {
		return limiter.MiddlewareWithRejection(next, oauthflow.RateLimited)
	}
	router.Method(apicontract.OAuthStart.Method, apicontract.OAuthStart.Path, limited(handler.Start))
	router.Method(apicontract.OAuthCallback.Method, apicontract.OAuthCallback.Path, limited(handler.Callback))
}
