package productplatform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/queue"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
	pb "github.com/sk1fy/amocrm-pro/internal/servicerpc/platformpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type marketFixtureGateway struct {
	mu       sync.Mutex
	calls    int
	active   map[string]bool
	excluded []string
	failure  codes.Code
	entered  chan struct{}
	resume   chan struct{}
}

func (*marketFixtureGateway) ObserveAccount(context.Context, *pb.ObserveAccountRequest, ...grpc.CallOption) (*pb.AccountObservation, error) {
	return nil, status.Error(codes.FailedPrecondition, "fixture has only widget observations")
}

func (g *marketFixtureGateway) ObserveAmoMarket(ctx context.Context, req *pb.ObserveAmoMarketRequest, _ ...grpc.CallOption) (*pb.AccountObservation, error) {
	if req.Scope.GetAmoAccountId() != 2542 || req.Scope.GetGeneration() == 0 ||
		req.Scope.GetAuthorizationSequence() == 0 || req.Scope.GetObservationOnly() ||
		!req.GetIncludeMarketInstallations() || len(req.PublicCodes) != 2 || req.PublicCodes[0] != "fixture-pending" || req.PublicCodes[1] != "fixture-public" {
		return nil, status.Error(codes.InvalidArgument, "unexpected fixture scope")
	}
	g.mu.Lock()
	g.calls++
	entered, resume, active, excluded, failure := g.entered, g.resume, g.active, g.excluded, g.failure
	g.entered, g.resume = nil, nil
	g.mu.Unlock()
	if entered != nil {
		close(entered)
		select {
		case <-resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if failure != codes.OK {
		return nil, status.Error(failure, "fixture source failure")
	}
	return &pb.AccountObservation{
		ObservedAt: timestamppb.Now(), Result: &pb.AccountObservation_AmoMarket{AmoMarket: &pb.AmoMarketObservation{Active: active, ExcludedCodes: excluded, MarketInstallationsChecked: true, VisibilityChecked: true}},
	}, nil
}

func TestPlatformAmoMarketScheduleAndDelivery(t *testing.T) {
	if os.Getenv("PLATFORM_TEST_BINARY") == "" || os.Getenv("PLATFORM_TEST_OWNER_DSN") == "" {
		t.Skip("requires isolated Platform PostgreSQL and Manager mTLS fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_OWNER_DSN"), storage.Owner, 2)
	mustManager(t, err)
	defer owner.Close()
	jobs, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_JOBS_DSN"), storage.Jobs, 4)
	mustManager(t, err)
	defer jobs.Close()
	pilot := managerPilot{ctx: ctx, owner: owner}
	pilot.fixture(t)
	pilot.otherInstallation = uuid.MustParse("20000000-0000-4000-8000-000000000001")
	_, err = owner.Exec(ctx, `DELETE FROM platform_jobs.jobs WHERE kind='accounts.refresh';
		UPDATE platform_manager.amo_market_settings SET enabled=false,version=1`)
	mustManager(t, err)
	first := startManagerProcess(t)
	certs := os.Getenv("PLATFORM_TEST_CERTS_DIR")
	core := tlsClient(t, certs, "core")
	manager := tlsClient(t, certs, "manager-bff")
	pilot.deliver(t, core, first.private)
	var account uuid.UUID
	mustManager(t, owner.QueryRow(ctx, `SELECT id FROM platform_lifecycle.accounts WHERE amo_account_id=2542`).Scan(&account))
	_, err = owner.Exec(ctx, `INSERT INTO platform_manager.account_identities(account_id,current_domain,display_name,observed_at)
		VALUES($1,'fixture-market.amocrm.ru',$2,now())`, account, strings.Repeat("a", 198)+" \tMore")
	mustManager(t, err)

	cfg, err := ParseManagerOptions("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8", "UTC")
	mustManager(t, err)
	catalogPath := filepath.Join(t.TempDir(), "catalog.json")
	mustManager(t, os.WriteFile(catalogPath, []byte(`{"version":"fixture-v1","widgets":[{"code":"fixture-public","name":"Public fixture","mark":"partner","removal_verified":true},{"code":"fixture-pending","name":"Unverified fixture","mark":"unknown"}]}`), 0600))
	cfg.AmoMarket, err = LoadAmoMarketConfig("all-eligible", "", catalogPath)
	mustManager(t, err)
	server := httptest.NewServer(ManagerHandler(jobs, cfg, true))
	t.Cleanup(server.Close)
	settings := server.URL + managerPath + "amo-market/settings"
	refresh := server.URL + managerPath + "accounts/" + account.String() + "/refresh"
	reader := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.read"}}
	writer := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.read", "clients.write", "configuration.manage"}}
	managerRequest(t, http.DefaultClient, http.MethodGet, settings, reader, managerTestCommand{}, "", http.StatusForbidden)
	get := managerRequest(t, http.DefaultClient, http.MethodGet, settings, writer, managerTestCommand{}, "", http.StatusOK)
	if initial := managerJSON[amoMarketSettings](t, get.body); initial.Enabled || initial.Version != 1 || get.etag != `"1"` {
		t.Fatalf("initial settings = %+v, ETag %q", initial, get.etag)
	}

	for _, components := range []string{`["amo_market"]`, `["users","amo_market"]`} {
		managerRequest(t, http.DefaultClient, http.MethodPost, refresh, writer, newManagerTestCommand(account, 0),
			`{"components":`+components+`,"reason":"Fixture check"}`, http.StatusBadRequest).requireCode(t, "validation_failed")
	}
	manual := newManagerTestCommand(account, 0)
	managerRequest(t, http.DefaultClient, http.MethodPost, refresh, writer, manual,
		`{"components":["users","license","amostart"],"reason":"Fixture check"}`, http.StatusAccepted)
	var ordinaryComponents []string
	mustManager(t, owner.QueryRow(ctx, `SELECT array_agg(component ORDER BY component) FROM platform_manager.account_refresh_work
		WHERE command_id=$1`, manual.id).Scan(&ordinaryComponents))
	if strings.Join(ordinaryComponents, ",") != "amostart,license,users" {
		t.Fatalf("ordinary manual refresh components = %v", ordinaryComponents)
	}

	fixture := &marketFixtureGateway{active: map[string]bool{"fixture-pending": false}}
	observer := NewAccountObserver(jobs, fixture)
	observer.SetAmoMarket(cfg.AmoMarket)
	mustManager(t, observer.enroll(ctx, false))
	var marketSlots int
	mustManager(t, owner.QueryRow(ctx, "SELECT count(*) FROM platform_manager.account_refresh_slots WHERE component='amo_market'").Scan(&marketSlots))
	if marketSlots != 0 {
		t.Fatalf("auto checks scheduled while off: %d", marketSlots)
	}

	enable := newManagerTestCommand(uuid.Nil, 1)
	managerRequest(t, http.DefaultClient, http.MethodPut, settings, writer, enable, `{"enabled":true}`, http.StatusOK)
	filePilot, err := LoadAmoMarketConfig("2542", "", catalogPath)
	mustManager(t, err)
	observer.SetAmoMarket(filePilot)
	_, err = owner.Exec(ctx, `UPDATE platform_manager.account_identities SET current_domain='fixture-market.kommo.com' WHERE account_id=$1`, account)
	mustManager(t, err)
	mustManager(t, observer.enroll(ctx, false))
	mustManager(t, owner.QueryRow(ctx, "SELECT count(*) FROM platform_manager.account_refresh_slots WHERE component='amo_market'").Scan(&marketSlots))
	if marketSlots != 0 {
		t.Fatalf("file pilot enrolled a non-Russian account: %d", marketSlots)
	}
	_, err = owner.Exec(ctx, `UPDATE platform_manager.account_identities SET current_domain='fixture-market.amocrm.ru' WHERE account_id=$1`, account)
	mustManager(t, err)
	observer.SetAmoMarket(cfg.AmoMarket)
	managerRequest(t, http.DefaultClient, http.MethodPut, settings, writer, enable, `{"enabled":true}`, http.StatusOK)
	managerRequest(t, http.DefaultClient, http.MethodGet, server.URL+enable.receiptPath(), writer, managerTestCommand{}, "", http.StatusOK)
	// The first source in UUID order is observation-only. Market must still
	// select the native installation even when the ordinary winner is different.
	observed := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	_, err = owner.Exec(ctx, `INSERT INTO platform_manager.core_inventory
		(installation_id,account_id,integration_id,product_id,registered_at,observed_at,current,lifecycle_sequence,observation_only,auth_state)
		SELECT $1,account_id,integration_id,product_id,now(),now(),true,0,true,'authorized'
		FROM platform_lifecycle.account_products WHERE installation_id=$2`, observed, pilot.otherInstallation)
	mustManager(t, err)
	source, err := accountSourceScope(ctx, jobs, account)
	mustManager(t, err)
	if source.Installation != observed || !source.ObservationOnly {
		t.Fatal("expected observation-only source to sort first")
	}
	verifyEnrollmentMigration(t, ctx, owner, pilot.otherInstallation)
	registry := prometheus.NewRegistry()
	observer.RegisterMetrics(registry)
	mustManager(t, observer.enroll(ctx, false))
	families, err := registry.Gather()
	mustManager(t, err)
	if len(families) != 1 || families[0].GetName() != "platform_account_enrollment_duration_seconds" || families[0].Metric[0].GetHistogram().GetSampleCount() != 3 {
		t.Fatalf("expected two idle market checks and one eligible check in histogram: %v", families)
	}
	var scheduled, seed uuid.UUID
	mustManager(t, owner.QueryRow(ctx, "SELECT job_id,seed_installation_id FROM platform_manager.account_refresh_slots WHERE account_id=$1 AND component='amo_market'", account).Scan(&scheduled, &seed))
	if seed != pilot.otherInstallation {
		t.Fatalf("market seed = %s, want %s", seed, pilot.otherInstallation)
	}
	_, err = owner.Exec(ctx, "DELETE FROM platform_manager.core_inventory WHERE installation_id=$1", observed)
	mustManager(t, err)
	disable := newManagerTestCommand(uuid.Nil, 2)
	managerRequest(t, http.DefaultClient, http.MethodPut, settings, writer, disable, `{"enabled":false}`, http.StatusOK)
	var changes int
	mustManager(t, owner.QueryRow(ctx, "SELECT count(*) FROM platform_manager.amo_market_settings_history WHERE actor_id=$1", writer.subject).Scan(&changes))
	if changes != 2 {
		t.Fatalf("expected two audited changes after retry, got %d", changes)
	}

	workerCfg := queue.DefaultConfig(2)
	workerCfg.PollInterval = 10 * time.Millisecond
	worker := queue.NewWorker(queue.NewStore(jobs), map[queue.Kind]queue.Handler{
		AccountRefreshJob: observer.RefreshJob,
	}, workerCfg, prometheus.NewRegistry())
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(workerCtx)
	}()
	defer func() { stop(); <-done }()
	waitForJob := func(job uuid.UUID, expected queue.Status) {
		t.Helper()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			var actual queue.Status
			mustManager(t, owner.QueryRow(ctx, "SELECT status FROM platform_jobs.jobs WHERE id=$1", job).Scan(&actual))
			if actual == expected {
				return
			}
			if actual == queue.Succeeded || actual == queue.Dead {
				t.Fatalf("job %s finished as %s, want %s", job, actual, expected)
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	waitForJob(scheduled, queue.Succeeded)
	fixture.mu.Lock()
	callsWhileDisabled := fixture.calls
	fixture.mu.Unlock()
	if callsWhileDisabled != 0 {
		t.Fatalf("disabled automatic job reached the gateway: %d", callsWhileDisabled)
	}
	enable = newManagerTestCommand(uuid.Nil, 3)
	managerRequest(t, http.DefaultClient, http.MethodPut, settings, writer, enable, `{"enabled":true}`, http.StatusOK)
	managerRequest(t, http.DefaultClient, http.MethodPost, refresh, writer, newManagerTestCommand(account, 0),
		`{"components":["amo_market"],"reason":"Fixture check"}`, http.StatusBadRequest).requireCode(t, "validation_failed")
	legacy, err := jobs.Begin(ctx)
	mustManager(t, err)
	defer func() { _ = legacy.Rollback(ctx) }()
	mustManager(t, lockRefreshSlot(ctx, legacy, account, refreshAmoMarket))
	scope, err := amoMarketSource(ctx, legacy, account, true)
	mustManager(t, err)
	legacyJob, err := joinAccountRefresh(ctx, legacy, account, refreshAmoMarket, scope)
	mustManager(t, err)
	_, err = legacy.Exec(ctx, `INSERT INTO platform_manager.account_refresh_work (command_id,component,job_id)
		VALUES($1,'amo_market',$2)`, manual.id, legacyJob)
	mustManager(t, err)
	mustManager(t, legacy.Commit(ctx))
	waitForJob(legacyJob, queue.Dead)
	var failureCode string
	mustManager(t, owner.QueryRow(ctx, "SELECT failure_code FROM platform_jobs.jobs WHERE id=$1", legacyJob).Scan(&failureCode))
	fixture.mu.Lock()
	callsFromLegacy := fixture.calls
	fixture.mu.Unlock()
	if failureCode != "market_manual_refresh_retired" || callsFromLegacy != 0 {
		t.Fatalf("legacy refresh = %s with %d gateway calls", failureCode, callsFromLegacy)
	}
	scheduled = legacyJob
	enrollNext := func() uuid.UUID {
		t.Helper()
		mustManager(t, observer.enroll(ctx, false))
		var id uuid.UUID
		mustManager(t, owner.QueryRow(ctx, "SELECT job_id FROM platform_manager.account_refresh_slots WHERE account_id=$1 AND component='amo_market'", account).Scan(&id))
		if id == scheduled {
			t.Fatal("scheduler did not enqueue the next due job")
		}
		scheduled = id
		return id
	}
	waitForJob(enrollNext(), queue.Succeeded)
	schedule := func() uuid.UUID {
		t.Helper()
		_, err := owner.Exec(ctx, "UPDATE platform_manager.account_refresh_slots SET next_check_at=now() WHERE account_id=$1 AND component='amo_market'", account)
		mustManager(t, err)
		return enrollNext()
	}
	feed := first.private + marketSnapshotsPath + "?after="
	managerRequest(t, core, http.MethodGet, feed+"0", managerTestActor{}, managerTestCommand{}, "", http.StatusForbidden)
	readSnapshot := func(facts int) marketSnapshot {
		t.Helper()
		reply := managerRequest(t, manager, http.MethodGet, feed+"0", managerTestActor{}, managerTestCommand{}, "", http.StatusOK)
		result := managerJSON[struct{ Items []marketSnapshot }](t, reply.body)
		if len(result.Items) != 1 || result.Items[0].Facts == nil || len(result.Items[0].Facts) != facts || result.Items[0].Account != account {
			t.Fatalf("snapshot response = %+v", result)
		}
		return result.Items[0]
	}
	uninstalled := readSnapshot(0)
	snapshot := func() marketSnapshot { return readSnapshot(1) }
	fixture.mu.Lock()
	fixture.active = map[string]bool{"fixture-public": true}
	fixture.mu.Unlock()
	waitForJob(schedule(), queue.Succeeded)
	initial := snapshot()
	if initial.Position == uninstalled.Position || !initial.Facts[0].Active || initial.Name != strings.Repeat("a", 198) {
		t.Fatalf("initial active widget or account name did not survive export: %+v", initial)
	}
	empty := managerRequest(t, manager, http.MethodGet, feed+initial.Position, managerTestActor{}, managerTestCommand{}, "", http.StatusOK)
	if string(empty.body) != "{\"items\":[]}\n" && string(empty.body) != "{\"items\":[]}" {
		t.Fatalf("unexpected empty snapshot page: %s", empty.body)
	}

	check := func(active map[string]bool, failure codes.Code, expected queue.Status) marketSnapshot {
		t.Helper()
		fixture.mu.Lock()
		fixture.active, fixture.failure = active, failure
		fixture.mu.Unlock()
		waitForJob(schedule(), expected)
		return snapshot()
	}
	partial := check(nil, codes.OK, queue.Succeeded)
	if !partial.Facts[0].Active || !partial.Facts[0].ObservedAt.Equal(initial.Facts[0].ObservedAt) {
		t.Fatalf("missing code changed confirmation: %+v", partial)
	}
	failed := check(nil, codes.FailedPrecondition, queue.Dead)
	if failed.Position != partial.Position {
		t.Fatalf("failed source generated snapshot: %+v", failed)
	}
	unchanged := check(map[string]bool{"fixture-public": false}, codes.OK, queue.Succeeded)
	if !unchanged.Facts[0].Active || !unchanged.Facts[0].ObservedAt.Equal(initial.Facts[0].ObservedAt) {
		t.Fatalf("catalogue alone authorized removal: %+v", unchanged)
	}
	fixture.mu.Lock()
	fixture.active, fixture.excluded = nil, []string{"fixture-public"}
	fixture.mu.Unlock()
	waitForJob(schedule(), queue.Succeeded)
	private := readSnapshot(0)
	if len(private.ExcludedCodes) != 1 || private.ExcludedCodes[0] != "fixture-public" {
		t.Fatalf("private widget was not explicitly withdrawn: %+v", private)
	}
	fixture.mu.Lock()
	fixture.excluded = nil
	fixture.mu.Unlock()
	waitForJob(schedule(), queue.Succeeded)
	if latest := readSnapshot(0); len(latest.ExcludedCodes) != 1 {
		t.Fatalf("absence re-exposed excluded widget: %+v", latest)
	}
	reinstalled := check(map[string]bool{"fixture-public": true}, codes.OK, queue.Succeeded)
	if !reinstalled.Facts[0].Active || !reinstalled.Facts[0].FirstSeenAt.Equal(initial.Facts[0].FirstSeenAt) {
		t.Fatalf("reinstall lost first confirmation: %+v", reinstalled)
	}
	pilot.deliverEvent(t, core, first.private, wire.Event{
		ID: uuid.New(), Version: 1, Kind: wire.Reauthorized, Installation: pilot.otherInstallation, Integration: pilot.otherIntegration,
		Account: "2542", Sequence: 2, Generation: 1, OccurredAt: pilot.opened.Add(time.Second),
		Evidence: wire.Evidence{ID: uuid.New(), Source: "core_oauth"},
	})
	changed := check(map[string]bool{"fixture-public": false}, codes.OK, queue.Succeeded)
	if !changed.Facts[0].Active || changed.SourceEpoch == reinstalled.SourceEpoch {
		t.Fatalf("new authority removed older-source positive: %+v", changed)
	}
	entered, resume := make(chan struct{}), make(chan struct{})
	fixture.mu.Lock()
	fixture.entered, fixture.resume = entered, resume
	fixture.active = map[string]bool{"fixture-public": true}
	fixture.mu.Unlock()
	blocked := schedule()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, err = owner.Exec(ctx, `UPDATE platform_manager.account_profiles SET classification='Запрет работы' WHERE account_id=$1`, account)
	mustManager(t, err)
	close(resume)
	waitForJob(blocked, queue.Dead)
	if latest := snapshot(); latest.Position != changed.Position {
		t.Fatalf("in-flight result was published after account block: %+v", latest)
	}
	_, err = owner.Exec(ctx, "UPDATE platform_manager.account_refresh_slots SET next_check_at=now() WHERE account_id=$1 AND component='amo_market'", account)
	mustManager(t, err)
	mustManager(t, observer.enroll(ctx, false))
	var blockedJobs int
	mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_jobs.jobs WHERE kind='accounts.refresh'
		AND payload->>'component'='amo_market' AND status IN ('queued','running')`).Scan(&blockedJobs))
	if blockedJobs != 0 {
		t.Fatalf("plan enqueued %d jobs for a blocked account", blockedJobs)
	}
	disable = newManagerTestCommand(uuid.Nil, 4)
	managerRequest(t, http.DefaultClient, http.MethodPut, settings, writer, disable, `{"enabled":false}`, http.StatusOK)
}
