package main

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sk1fy/amocrm-pro/internal/admincrm"
	"github.com/sk1fy/amocrm-pro/internal/buildinfo"
	"github.com/sk1fy/amocrm-pro/internal/companycrm"
	"github.com/sk1fy/amocrm-pro/internal/companyentry"
	"github.com/sk1fy/amocrm-pro/internal/componentruntime"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/distribution"
	"github.com/sk1fy/amocrm-pro/internal/employeeimport"
	amocrmclient "github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	"github.com/sk1fy/amocrm-pro/internal/maintenance"
	oauthflow "github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platform/config"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	"github.com/sk1fy/amocrm-pro/internal/platform/logging"
	"github.com/sk1fy/amocrm-pro/internal/platform/postgres"
	"github.com/sk1fy/amocrm-pro/internal/services/leadstatus"
	"github.com/sk1fy/amocrm-pro/internal/taskcontrol"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpmiddleware"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpserver"
	"github.com/sk1fy/amocrm-pro/internal/webhook"
	"github.com/sk1fy/amocrm-pro/internal/widgetapi"
)

func main() {
	if buildinfo.PrintVersion(os.Args, os.Stdout) {
		return
	}
	if err := run(); err != nil {
		slog.Error("worker stopped", "error", err)
		os.Exit(1)
	}
}

// outboundBudget keeps the worker the single owner of the amoCRM API v4
// budgets: the pair budget is keyed by [account, integration] and every pair
// of an account also shares that account's ceiling.
func outboundBudget(cfg config.AmoCRMBudget) amocrmclient.LimiterConfig {
	return amocrmclient.LimiterConfig{
		PairRPS: cfg.PairRPS, PairBurst: cfg.PairBurst,
		AccountRPS: cfg.AccountRPS, AccountBurst: cfg.AccountBurst,
		PairRPSByAccount: cfg.PairRPSByAccount, Replicas: cfg.Replicas,
		MaxWait: cfg.MaxWait, PairWaiters: cfg.PairWaiters,
		AccountWaiters: cfg.AccountWaiters, ProcessWaiters: cfg.ProcessWaiters,
		InactiveTTL: cfg.InactiveTTL, MaxEntries: cfg.MaxEntries,
	}
}

func run() error {
	if _, err := corelifecycle.TestDisconnectEnabled(); err != nil {
		return err
	}
	cfg, err := config.LoadWorker()
	if err != nil {
		return err
	}
	logger := logging.New(cfg.ServiceName, cfg.Environment, cfg.LogLevel)
	slog.SetDefault(logger)
	keyRing, err := cryptox.ParseKeyRing(cfg.EncryptionKeys, cfg.EncryptionKeyVersion)
	if err != nil {
		return err
	}

	signalContext, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancelAll := context.WithCancel(signalContext)
	defer cancelAll()

	databaseContext, cancel := context.WithTimeout(ctx, cfg.DatabaseTimeout)
	pool, err := postgres.Open(databaseContext, cfg.DatabaseURL, cfg.ServiceName, cfg.DBMaxConns)
	cancel()
	if err != nil {
		return err
	}
	defer pool.Close()

	registry := prometheus.NewRegistry()
	monitorWidgetHealth(ctx, pool, registry, logger)
	registry.MustRegister(prometheus.NewGoCollector(), prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}))
	cleanupMetrics := maintenance.NewMetrics(registry)
	jobMetrics := jobs.NewMetrics(registry)
	jobBacklogCollector, err := jobs.NewBacklogCollector(pool, cfg.DatabaseTimeout)
	if err != nil {
		return err
	}
	registry.MustRegister(jobBacklogCollector)
	serviceBacklogCollector, err := jobs.NewServiceBacklogCollector(pool, cfg.DatabaseTimeout)
	if err != nil {
		return err
	}
	registry.MustRegister(serviceBacklogCollector)
	webhookMetrics := webhook.NewMetrics(registry)
	webhookStore := webhook.NewStore(pool, webhookMetrics)
	jobStore := jobs.NewStore(pool)
	externalHTTPClient := &http.Client{
		Timeout: cfg.ExternalRequestTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	oauthGateway := oauthflow.NewGateway(amocrmclient.NewOAuthClient(externalHTTPClient))
	tokenProvider := oauthflow.NewTokenProvider(pool, keyRing, oauthGateway)
	go tokenProvider.RunRefreshRecovery(ctx, logger, true)
	amocrmAPI, err := amocrmclient.NewClientWithLimits(externalHTTPClient, tokenProvider, outboundBudget(cfg.AmoCRMBudget))
	if err != nil {
		return err
	}
	amocrmAPI.SetMetrics(amocrmclient.NewMetrics(registry))
	componentConfig, err := componentruntime.Load("worker")
	if err != nil {
		return err
	}
	components, err := componentruntime.StartGateway(ctx, componentConfig, pool, amocrmAPI, registry)
	if err != nil {
		return err
	}
	defer components.Close()
	workforceGraph, err := componentruntime.StartWorkforce(ctx, "worker", pool, amocrmAPI, registry)
	if err != nil {
		return err
	}
	defer workforceGraph.Close()
	go func() {
		select {
		case <-components.Failed():
			cancelAll()
		case <-workforceGraph.Failed():
			cancelAll()
		case <-ctx.Done():
		}
	}()
	widgetExecutionStore := widgetapi.NewExecutionStore(pool)
	leadStatusModule := leadstatus.NewModule(pool, jobStore)
	leadStatusModule.RegisterEvents(webhookStore)
	reconcileHandler, err := webhook.ReconcileJobHandler(
		webhook.NewReconcileStore(pool, keyRing), amocrmAPI, cfg.PublicBaseURL,
	)
	if err != nil {
		return err
	}
	handlers := map[string]jobs.Handler{
		"webhook.parse":         webhook.ParseJobHandler(webhookStore),
		"webhook.process_event": webhook.ProcessEventJobHandler(webhookStore),
		"webhook.reconcile":     reconcileHandler,
		widgetapi.PingJobType:   widgetapi.PingJobHandler(widgetExecutionStore),
	}
	disconnectTokens := oauthflow.NewTokenProvider(pool, keyRing, oauthGateway)
	handlers[oauthflow.DisconnectJobType] = oauthflow.NewDisconnectHandlerWithProvider(oauthflow.NewStore(pool, keyRing), oauthGateway, disconnectTokens, amocrmAPI)
	go disconnectTokens.RunRefreshRecovery(ctx, logger, false)
	observers := map[string]jobs.FailureObserver{
		oauthflow.DisconnectJobType: oauthflow.DisconnectFailure,
		"webhook.parse":             webhook.JobFailureObserver(webhookStore),
		"webhook.process_event":     webhook.JobFailureObserver(webhookStore),
	}
	leadStatusModule.RegisterJobs(handlers, observers, amocrmAPI)
	distributionConfig, err := distribution.LoadConfig()
	if err != nil {
		return err
	}
	distributionStore := distribution.NewStore(pool)
	distributionPolicy := &distribution.Handler{Store: distributionStore, CRM: amocrmAPI, TeamOSURL: distributionConfig.TeamOSURL, TeamOSKeyID: distributionConfig.TeamOSKeyID, Keys: distributionConfig.Keys}
	assignmentWorker := &distribution.AssignmentWorker{Store: distributionStore, CRM: amocrmAPI, Policy: distributionPolicy}
	assignmentWorker.RegisterJobs(handlers, observers)
	sourceWorker := &distribution.SourceWorker{Store: distributionStore, Webhooks: webhookStore, CRM: amocrmAPI}
	sourceWorker.RegisterEvents(webhookStore, handlers)
	handlers[distribution.DPTriggerJobType] = (&distribution.DPTriggerWorker{Store: distributionStore, CRM: amocrmAPI}).Handler
	observers[distribution.NormalizeEventJobType] = webhook.JobFailureObserver(webhookStore)
	if distributionConfig.Address != "" {
		deliveryWorker := &distribution.DeliveryWorker{Store: distributionStore, URL: distributionConfig.TeamOSURL, KeyID: distributionConfig.TeamOSKeyID, Keys: distributionConfig.Keys, OnError: func(code string) { logger.Error("distribution delivery tick failed", "code", code) }}
		recoveryWorker := &distribution.RecoveryWorker{Store: distributionStore, CRM: amocrmAPI, OnError: func(code string) { logger.Error("distribution recovery tick failed", "code", code) }}
		go func() { _ = deliveryWorker.Run(ctx) }()
		go func() { _ = recoveryWorker.Run(ctx) }()
	}
	registry.MustRegister(distribution.NewDeliveryCollector(pool))

	handlers[corelifecycle.JobType] = func(context.Context, jobs.Job) (json.RawMessage, error) {
		return nil, errors.New("Platform lifecycle delivery is not configured")
	}
	if origin := os.Getenv("PLATFORM_DELIVERY_ORIGIN"); origin != "" {
		handler, err := corelifecycle.DeliveryHandler(corelifecycle.NewStore(pool), origin, os.Getenv("PLATFORM_CORE_IDENTITY_DIR"))
		if err != nil {
			return err
		}
		handlers[corelifecycle.JobType] = handler
		catalog, err := corelifecycle.NewCatalogClient(origin, os.Getenv("PLATFORM_CORE_IDENTITY_DIR"))
		if err != nil {
			return err
		}
		corelifecycle.NewStore(pool).MonitorInventory(ctx, catalog, registry, logger)
		go corelifecycle.NewStore(pool).RunPositionSync(ctx, catalog, logger)
		go corelifecycle.NewStore(pool).RunCatalogSync(ctx, catalog, logger)
		installerEmail, err := corelifecycle.NewInstallerEmailSync(corelifecycle.NewStore(pool), amocrmAPI, origin, os.Getenv("PLATFORM_CORE_IDENTITY_DIR"))
		if err != nil {
			return err
		}
		go installerEmail.Run(ctx, logger)
	}

	adminExecutor := admincommand.NewWorkerExecutor(pool, amocrmAPI, keyRing, oauthGateway)
	handlers[admincommand.DistributionReconcileJobType] = adminExecutor.Handler
	observers[admincommand.DistributionReconcileJobType] = admincommand.FailReceipt
	handlers[admincommand.CheckJobType] = adminExecutor.Handler
	handlers[admincommand.UninstallJobType] = adminExecutor.Handler
	observers[admincommand.CheckJobType] = admincommand.FailReceipt
	observers[admincommand.UninstallJobType] = admincommand.FailReceipt

	worker := jobs.NewWorker(jobStore, logger, jobs.WorkerConfig{
		ID:                     cfg.WorkerID,
		PollInterval:           cfg.PollInterval,
		LeaseDuration:          cfg.LeaseDuration,
		JobTimeout:             cfg.JobTimeout,
		BatchSize:              cfg.BatchSize,
		ReapBatchSize:          cfg.ReapBatchSize,
		Concurrency:            cfg.Concurrency,
		IntegrationConcurrency: cfg.IntegrationConcurrency,
		DrainTimeout:           cfg.ShutdownTimeout,
		ClaimTimeout:           cfg.DatabaseTimeout,
	}, handlers, observers)
	worker.SetMetrics(jobMetrics)
	worker.SetCompletionObservers(map[string]jobs.CompletionObserver{
		oauthflow.DisconnectJobType:               oauthflow.DisconnectCompletion,
		admincommand.CheckJobType:                 admincommand.CompleteReceipt,
		admincommand.DistributionReconcileJobType: admincommand.CompleteReceipt,
		admincommand.UninstallJobType:             admincommand.CompleteReceipt,
	})
	cleanupScheduler, err := maintenance.NewScheduler(
		maintenance.NewStore(pool), logger, maintenance.SchedulerConfig{
			Interval: cfg.CleanupInterval,
			Timeout:  cfg.CleanupTimeout,
			Policy: maintenance.Policy{
				SafetyMargin:             cfg.CleanupSafetyMargin,
				WebhookInboxRetention:    cfg.WebhookInboxRetention,
				WebhookDeliveryRetention: cfg.WebhookDeliveryRetention,
				BatchSize:                cfg.CleanupBatchSize,
				MaxBatches:               cfg.CleanupMaxBatches,
			},
		}, cleanupMetrics,
	)
	if err != nil {
		return err
	}

	router := chi.NewRouter()
	router.Use(httpmiddleware.RequestID)
	router.Use(httpmiddleware.Recover(logger))
	router.Use(httpmiddleware.AccessLog(logger))
	router.Get("/live", httpserver.Live)
	if workforceGraph.Workforce() != nil {
		router.Get("/components/workforce/ready", workforceGraph.Readiness)
		router.Get("/components/workforce", workforceGraph.Catalog)
	}
	router.Get("/ready", httpserver.Ready(pool, cfg.DatabaseTimeout))
	if componentConfig.Mode != "off" {
		router.Get("/components", components.Catalog)
	}
	router.Handle("/metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	healthServer := httpserver.New(cfg.HTTPAddress, router)
	companyEntryConfig, err := companyentry.LoadConfig()
	if err != nil {
		return err
	}
	if companyEntryConfig.Address != "" {
		distributionConfig.CompanyStatus = companyentry.NewAuthority(companyEntryConfig)
	}
	var distributionServer *http.Server
	if distributionConfig.Address != "" {
		distributionRouter, err := distribution.Router(ctx, pool, keyRing, amocrmAPI, distributionConfig)
		if err != nil {
			return err
		}
		distributionServer = httpserver.New(distributionConfig.Address, distributionRouter)
	}

	taskControlConfig, err := taskcontrol.LoadConfig()
	if err != nil {
		return err
	}
	var taskControlServer *http.Server
	if taskControlConfig.Address != "" {
		taskControlRouter, e := taskcontrol.Router(ctx, pool, keyRing, amocrmAPI, taskControlConfig)
		if e != nil {
			return e
		}
		taskControlServer = httpserver.New(taskControlConfig.Address, taskControlRouter)
	}
	var companyEntryServer *http.Server
	if companyEntryConfig.Address != "" {
		entryRouter, e := companyentry.Router(ctx, pool, keyRing, amocrmAPI, companyEntryConfig)
		if e != nil {
			return e
		}
		companyEntryServer = httpserver.New(companyEntryConfig.Address, entryRouter)
	}
	var adminCRMServer *http.Server
	if cfg.AdminCRMHTTPAddress != "" {
		// Admin CRM reads share this process's OAuth provider and outbound
		// budget; the api admin listener never calls amoCRM (ADR-0042).
		resolver := &admincrm.Store{Pool: pool, Timeout: cfg.DatabaseTimeout}
		adminCRM := &admincrm.Service{Resolver: resolver, CRM: amocrmAPI}
		mux := http.NewServeMux()
		mux.Handle("/", admincrm.Router(logger, cfg.AdminAPIToken, adminCRM))
		employeeimport.Mount(mux, cfg.AdminAPIToken, resolver, amocrmAPI)
		adminCRMServer = httpserver.New(cfg.AdminCRMHTTPAddress, mux)
	}
	platformGateway, _, platformGatewayFailed, err := startPlatformAccountGateway(pool, amocrmAPI, os.Getenv("PLATFORM_ACCOUNT_GATEWAY_GRPC_ADDRESS"))
	if err != nil {
		return err
	}
	companyConfig, err := companycrm.LoadConfig()
	if err != nil {
		return err
	}
	companyServer, err := companyCRMServer(pool, amocrmAPI, tokenProvider, companyConfig)
	if err != nil {
		return err
	}
	errChannel := make(chan error, 8)
	var processes sync.WaitGroup
	processes.Add(3)
	if companyServer != nil {
		processes.Add(1)
		go func() {
			defer processes.Done()
			errChannel <- runCompanyCRM(ctx, companyServer, logger, cfg.ShutdownTimeout)
		}()
	}
	if companyEntryServer != nil {
		processes.Add(1)
		go func() {
			defer processes.Done()
			errChannel <- httpserver.Run(ctx, companyEntryServer, logger, cfg.ShutdownTimeout)
		}()
	}
	if adminCRMServer != nil {
		processes.Add(1)
		go func() {
			defer processes.Done()
			errChannel <- httpserver.Run(ctx, adminCRMServer, logger, cfg.ShutdownTimeout)
		}()
	}
	if taskControlServer != nil {
		processes.Add(1)
		go func() {
			defer processes.Done()
			errChannel <- httpserver.Run(ctx, taskControlServer, logger, cfg.ShutdownTimeout)
		}()
	}
	if distributionServer != nil {
		processes.Add(1)
		go func() {
			defer processes.Done()
			errChannel <- httpserver.Run(ctx, distributionServer, logger, cfg.ShutdownTimeout)
		}()
	}
	go func() {
		defer processes.Done()
		errChannel <- httpserver.Run(ctx, healthServer, logger, cfg.ShutdownTimeout)
	}()
	go func() {
		defer processes.Done()
		errChannel <- worker.Run(ctx)
	}()
	go func() {
		defer processes.Done()
		errChannel <- cleanupScheduler.Run(ctx)
	}()

	var runError error
	select {
	case <-signalContext.Done():
	case <-workforceGraph.Failed():
		runError = workforceGraph.Err()
	case <-components.Failed():
		runError = components.Err()
	case runError = <-platformGatewayFailed:
	case runError = <-errChannel:
	}
	cancelAll()
	if platformGateway != nil {
		platformGateway.Stop()
	}
	processes.Wait()
	if runError != nil && !errors.Is(runError, context.Canceled) {
		return runError
	}
	return nil
}
