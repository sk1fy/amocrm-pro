package productplatform

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/queue"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/servicerpc/platformpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type callReportTestGateway struct {
	failure atomic.Int32
	pause   atomic.Bool
	entered chan struct{}
	resume  chan struct{}
}

func (g *callReportTestGateway) ObserveAccount(ctx context.Context, req *platformpb.ObserveAccountRequest, _ ...grpc.CallOption) (*platformpb.AccountObservation, error) {
	if req.ObservationOnly || req.Generation == 0 || req.AuthorizationSequence == 0 || req.AmoAccountId != 2542 ||
		req.Component != platformpb.AccountObservationComponent_ACCOUNT_OBSERVATION_COMPONENT_CALLS {
		return nil, status.Error(codes.InvalidArgument, "wrong account call report scope")
	}
	if code := codes.Code(g.failure.Load()); code != codes.OK {
		return nil, status.Error(code, "fake provider error with private data")
	}
	if g.pause.Swap(false) {
		close(g.entered)
		select {
		case <-g.resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	at := time.Now()
	const zone = "Europe/Moscow"
	months, err := serviceapi.CallReportMonths(at, zone)
	if err != nil {
		return nil, err
	}
	report := &platformpb.AccountCallReport{TimeZone: zone}
	for index, totals := range [3][2]int64{{101, 6089}, {0, 0}, {104, 6269}} {
		report.Months = append(report.Months, &platformpb.AccountCallMonth{
			From: months[index].From, Until: months[index].Until, CallsCount: &totals[0], CallsTimeSeconds: &totals[1],
		})
	}
	return &platformpb.AccountObservation{ObservedAt: timestamppb.New(at), Result: &platformpb.AccountObservation_CallReport{CallReport: report}}, nil
}

func TestPlatformCallReport(t *testing.T) {
	if os.Getenv("PLATFORM_TEST_BINARY") == "" || os.Getenv("PLATFORM_TEST_OWNER_DSN") == "" {
		t.Skip("run make platform-test for Platform call report checks")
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
	_, err = owner.Exec(ctx, `DELETE FROM platform_jobs.jobs WHERE kind='accounts.refresh'`)
	mustManager(t, err)
	cfg, err := ParseManagerOptions("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8", "UTC")
	mustManager(t, err)
	first := startManagerProcess(t)
	certs := os.Getenv("PLATFORM_TEST_CERTS_DIR")
	pilot.deliver(t, tlsClient(t, certs, "core"), first.private)
	var account uuid.UUID
	mustManager(t, owner.QueryRow(ctx, `SELECT id FROM platform_lifecycle.accounts WHERE amo_account_id=2542`).Scan(&account))
	// Two BFF-facing handlers share the same Platform queue and command receipts.
	firstHandler := httptest.NewServer(ManagerHandler(jobs, cfg, true))
	t.Cleanup(firstHandler.Close)
	secondHandler := httptest.NewServer(ManagerHandler(jobs, cfg, true))
	t.Cleanup(secondHandler.Close)
	server := firstHandler.URL
	reader := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.read"}}
	writer := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.read", "clients.write"}}
	other := managerTestActor{subject: uuid.New(), version: 1, grants: writer.grants}
	path := server + managerPath + "accounts/" + account.String() + "/call-report"
	read := func() accountCallReportResponse {
		return managerJSON[accountCallReportResponse](t, managerRequest(t, http.DefaultClient, http.MethodGet, path,
			reader, managerTestCommand{}, "", http.StatusOK).body)
	}
	submit := func(actor managerTestActor, command managerTestCommand, want int) observedManagerResponse {
		return managerRequest(t, http.DefaultClient, http.MethodPost, path+"/refresh", actor, command, "", want)
	}
	poll := func(actor managerTestActor, command managerTestCommand, want string) accountOperation {
		return waitAccountOperation(t, ctx, http.DefaultClient, server+managerPath+"operations/"+command.id.String(), actor, want)
	}
	if got := read(); got.State != "unknown" || got.Value != nil {
		t.Fatalf("new account read = %+v", got)
	}
	managerRequest(t, http.DefaultClient, http.MethodGet, path, managerTestActor{subject: uuid.New(), version: 1, grants: []string{"feed.read"}},
		managerTestCommand{}, "", http.StatusForbidden)
	initial := newManagerTestCommand(account, 0)
	submit(reader, initial, http.StatusForbidden)
	second := newManagerTestCommand(account, 0)
	secondPath := secondHandler.URL + managerPath + "accounts/" + account.String() + "/call-report/refresh"
	replies := make(chan observedManagerResponse, 2)
	go func() {
		replies <- managerCall(http.DefaultClient, http.MethodPost, path+"/refresh", writer, initial, "")
	}()
	go func() { replies <- managerCall(http.DefaultClient, http.MethodPost, secondPath, other, second, "") }()
	for range 2 {
		(<-replies).requireStatus(t, http.StatusAccepted)
	}
	var jobCount int
	mustManager(t, owner.QueryRow(ctx, `SELECT count(DISTINCT job_id) FROM platform_manager.account_refresh_work WHERE command_id IN ($1,$2)`,
		initial.id, second.id).Scan(&jobCount))
	if jobCount != 1 {
		t.Fatalf("expected one collection for both requests, got %d", jobCount)
	}
	managerRequest(t, http.DefaultClient, http.MethodPost, server+managerPath+"accounts/"+account.String()+"/refresh", writer,
		newManagerTestCommand(account, 0), `{"components":["calls"],"reason":"Fixture"}`, http.StatusBadRequest)
	unknown := server + managerPath + "accounts/" + uuid.NewString() + "/call-report"
	managerRequest(t, http.DefaultClient, http.MethodGet, unknown, reader, managerTestCommand{}, "", http.StatusNotFound)

	gateway := &callReportTestGateway{entered: make(chan struct{}), resume: make(chan struct{})}
	gateway.failure.Store(int32(codes.FailedPrecondition))
	observer := NewAccountObserver(jobs, gateway)
	queueConfig := queue.DefaultConfig(2)
	queueConfig.PollInterval = 10 * time.Millisecond
	worker := queue.NewWorker(queue.NewStore(jobs), map[queue.Kind]queue.Handler{AccountRefreshJob: observer.RefreshJob}, queueConfig, prometheus.NewRegistry())
	startWorker := func() func() {
		workerCtx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); worker.Run(workerCtx) }()
		return func() { stop(); <-done }
	}
	stopWorker := startWorker()
	defer func() { stopWorker() }()
	poll(writer, initial, "failed")
	poll(other, second, "failed")
	if got := read(); got.State != "unavailable" || got.Value != nil || got.ErrorCode == nil || *got.ErrorCode != "source_permission_denied" {
		t.Fatalf("first failure read = %+v", got)
	}

	gateway.failure.Store(int32(codes.OK))
	good := newManagerTestCommand(account, 0)
	receipt := submit(writer, good, http.StatusAccepted)
	if repeated := submit(writer, good, http.StatusAccepted); !bytes.Equal(repeated.body, receipt.body) || repeated.location != receipt.location {
		t.Fatalf("idempotent command changed receipt: %s / %s", receipt.body, repeated.body)
	}
	managerRequest(t, http.DefaultClient, http.MethodGet, server+receipt.location, other, managerTestCommand{}, "", http.StatusNotFound)
	poll(writer, good, "succeeded")
	confirmed := read()
	if confirmed.State != "fresh" || confirmed.Value == nil || confirmed.ErrorCode != nil ||
		confirmed.Value.Months[1].Count != 0 || confirmed.Value.Months[1].Seconds != 0 ||
		confirmed.Value.Average != (accountCallAverage{Count: 68, Minutes: 69}) || confirmed.Value.ObservedAt.IsZero() {
		t.Fatalf("bad successful report: %+v %+v", confirmed, confirmed.Value)
	}
	var checks int
	mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_manager.account_refresh_slots WHERE account_id=$1`, account).Scan(&checks))
	if checks != 1 {
		t.Fatalf("manual call report queued other components: %d slots", checks)
	}
	assertPreserved := func(code string) {
		t.Helper()
		stale := read()
		if stale.State != "stale" || stale.Value == nil || *stale.Value != *confirmed.Value ||
			stale.ErrorCode == nil || *stale.ErrorCode != code {
			t.Fatalf("%s changed or hid the saved report: %+v %+v", code, stale, stale.Value)
		}
	}

	stopWorker()
	expired := newManagerTestCommand(account, 0)
	submit(writer, expired, http.StatusAccepted)
	_, err = owner.Exec(ctx, `UPDATE platform_jobs.jobs SET max_attempts=1
		WHERE id=(SELECT job_id FROM platform_manager.account_refresh_work WHERE command_id=$1)`, expired.id)
	mustManager(t, err)
	store := queue.NewStore(jobs)
	lease, found, err := store.Claim(ctx, []queue.Kind{AccountRefreshJob}, time.Minute)
	mustManager(t, err)
	if !found {
		t.Fatal("call report job was not queued")
	}
	recoverAccountJob(t, ctx, pilot, store, lease.ID, true)
	poll(writer, expired, "failed")
	assertPreserved("lease_expired")
	replacement := newManagerTestCommand(account, 0)
	submit(writer, replacement, http.StatusAccepted)
	assertPreserved("lease_expired")
	stopWorker = startWorker()
	poll(writer, replacement, "succeeded")
	confirmed = read()
	if confirmed.State != "fresh" || confirmed.Value == nil || confirmed.ErrorCode != nil {
		t.Fatalf("successful replacement did not clear the lease failure: %+v", confirmed)
	}

	stopWorker()
	gateway.failure.Store(int32(codes.DataLoss))
	partial := newManagerTestCommand(account, 0)
	submit(writer, partial, http.StatusAccepted)
	_, err = owner.Exec(ctx, `UPDATE platform_jobs.jobs SET max_attempts=1
		WHERE id=(SELECT job_id FROM platform_manager.account_refresh_work WHERE command_id=$1)`, partial.id)
	mustManager(t, err)
	stopWorker = startWorker()
	poll(writer, partial, "failed")
	assertPreserved("source_incomplete")

	gateway.failure.Store(int32(codes.OK))
	gateway.pause.Store(true)
	blocked := newManagerTestCommand(account, 0)
	submit(writer, blocked, http.StatusAccepted)
	select {
	case <-gateway.entered:
	case <-ctx.Done():
		t.Fatal("missing in-flight report collection", ctx.Err())
	}
	accountPath := server + managerPath + "accounts/" + account.String()
	managerRequest(t, http.DefaultClient, http.MethodPatch, accountPath+"/profile", writer,
		newManagerTestCommand(account, 1), `{"classification":"Запрет работы","reason":"Fixture account block"}`, http.StatusOK)
	close(gateway.resume)
	poll(writer, blocked, "failed")
	assertPreserved("account_blocked")

	stopWorker()
	ordinary := newManagerTestCommand(account, 0)
	managerRequest(t, http.DefaultClient, http.MethodPost, accountPath+"/refresh", writer,
		ordinary, `{"components":["users"],"reason":"Ordinary refresh"}`, http.StatusAccepted)
	// Test the older rollback without leaving later refresh constraints downgraded.
	for _, migration := range []string{
		"000044_saved_pipeline_reports.down.sql",
		"000043_account_pipeline_reports.down.sql",
		"000035_account_call_report.down.sql",
		"000035_account_call_report.up.sql",
		"000043_account_pipeline_reports.up.sql",
		"000044_saved_pipeline_reports.up.sql",
	} {
		filename := filepath.Join("..", "..", "migrations-platform", migration)
		statement, err := os.ReadFile(filename)
		mustManager(t, err)
		_, err = owner.Exec(ctx, string(statement))
		mustManager(t, err)
	}
	managerRequest(t, http.DefaultClient, http.MethodGet, server+good.receiptPath(), writer, managerTestCommand{}, "", http.StatusNotFound)
	poll(writer, ordinary, "accepted")
	submit(writer, good, http.StatusAccepted)
	poll(writer, good, "accepted")
}
