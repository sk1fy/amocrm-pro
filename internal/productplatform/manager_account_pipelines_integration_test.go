package productplatform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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

type pipelineReportTestGateway struct{ paymentRequired atomic.Bool }

func (g *pipelineReportTestGateway) ObserveAccount(_ context.Context, req *platformpb.ObserveAccountRequest, _ ...grpc.CallOption) (*platformpb.AccountObservation, error) {
	if req.GetAmoAccountId() == 2542 && !req.GetObservationOnly() && req.GetComponent() == platformpb.AccountObservationComponent_ACCOUNT_OBSERVATION_COMPONENT_PIPELINE_CATALOG && req.GetPeriodFrom() == "" && req.GetPeriodTo() == "" {
		return &platformpb.AccountObservation{ObservedAt: timestamppb.Now(), Result: &platformpb.AccountObservation_PipelineCatalog{
			PipelineCatalog: &platformpb.PipelineCatalog{Pipelines: []*platformpb.PipelineReportRow{{Id: "21", Name: "Воронка", Stages: []*platformpb.PipelineReportStage{{Id: "142", Name: "Успешно", Kind: "won"}}}}},
		}}, nil
	}
	if req.GetAmoAccountId() != 2542 || req.GetObservationOnly() || req.GetComponent() != platformpb.AccountObservationComponent_ACCOUNT_OBSERVATION_COMPONENT_PIPELINES ||
		req.GetPeriodFrom() != "2026-11-01" || req.GetPeriodTo() != "2026-11-30" {
		return nil, status.Error(codes.InvalidArgument, "wrong pipeline report scope")
	}
	if g.paymentRequired.Load() {
		return &platformpb.AccountObservation{
			ObservedAt: timestamppb.Now(),
			Result:     &platformpb.AccountObservation_PaymentRequired{PaymentRequired: &platformpb.AccountPaymentRequired{}},
		}, nil
	}
	return &platformpb.AccountObservation{
		ObservedAt: timestamppb.Now(),
		Result: &platformpb.AccountObservation_PipelineReport{PipelineReport: &platformpb.PipelineReport{
			TimeZone: "Europe/Moscow",
			Pipelines: []*platformpb.PipelineReportRow{{Id: "21", Name: "Воронка", Stages: []*platformpb.PipelineReportStage{
				{Id: "142", Name: "Успешно", Kind: "won", CreatedCount: 3, CreatedSum: 762, ClosedCount: 2, ClosedSum: 550},
			}}},
		}},
	}, nil
}

func TestPlatformPipelineReport(t *testing.T) {
	if os.Getenv("PLATFORM_TEST_BINARY") == "" || os.Getenv("PLATFORM_TEST_OWNER_DSN") == "" {
		t.Skip("run make platform-test for the pipeline report checks")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_OWNER_DSN"), storage.Owner, 2)
	mustManager(t, err)
	defer owner.Close()
	jobs, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_JOBS_DSN"), storage.Jobs, 4)
	mustManager(t, err)
	defer jobs.Close()
	pilot := managerPilot{ctx: ctx, owner: owner}
	pilot.fixture(t)
	first := startManagerProcess(t)
	pilot.deliver(t, tlsClient(t, os.Getenv("PLATFORM_TEST_CERTS_DIR"), "core"), first.private)
	_, err = owner.Exec(ctx, `DELETE FROM platform_jobs.jobs WHERE kind='accounts.refresh'`)
	mustManager(t, err)

	var account uuid.UUID
	mustManager(t, owner.QueryRow(ctx, `SELECT id FROM platform_lifecycle.accounts WHERE amo_account_id=2542`).Scan(&account))
	cfg, err := ParseManagerOptions("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8", "UTC")
	mustManager(t, err)
	gateway := &pipelineReportTestGateway{}
	observer := NewAccountObserver(jobs, gateway)
	server := httptest.NewServer(ManagerHandler(jobs, cfg, true, observer))
	defer server.Close()
	writer := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.read", "clients.write"}}
	reader := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.read"}}
	path := server.URL + managerPath + "accounts/" + account.String() + "/pipeline-report"
	read := func(path string) pipelineReportResponse {
		return managerJSON[pipelineReportResponse](t, managerRequest(t, http.DefaultClient, http.MethodGet, path, reader,
			managerTestCommand{}, "", http.StatusOK).body)
	}
	const period = `{"from":"2026-11-01","to":"2026-11-30"}`
	const otherPeriod = `{"from":"2026-10-01","to":"2026-10-31"}`
	const query = "?from=2026-11-01&to=2026-11-30"
	if got := read(path + query); got.State != "unknown" || got.Value != nil {
		t.Fatalf("initial report: %+v", got)
	}
	catalogPath := server.URL + managerPath + "accounts/" + account.String() + "/pipeline-catalog"
	catalog := managerJSON[serviceapi.ObservedPipelineCatalog](t,
		managerRequest(t, http.DefaultClient, http.MethodGet, catalogPath, reader, managerTestCommand{}, "", http.StatusOK).body)
	if len(catalog.Pipelines) != 1 || catalog.Pipelines[0].Name != "Воронка" {
		t.Fatalf("empty report should have a catalog: %+v", catalog)
	}
	historyPath := server.URL + managerPath + "accounts/" + account.String() + "/pipeline-reports"
	history := func() []savedPipelineReport {
		return managerJSON[struct{ Items []savedPipelineReport }](t,
			managerRequest(t, http.DefaultClient, http.MethodGet, historyPath, reader, managerTestCommand{}, "", http.StatusOK).body).Items
	}
	if items := history(); len(items) != 0 {
		t.Fatalf("initial saved reports: %+v", items)
	}
	managerRequest(t, http.DefaultClient, http.MethodPost, path+"/refresh", reader, newManagerTestCommand(account, 0), period, http.StatusForbidden)
	initial, samePeriod := newManagerTestCommand(account, 0), newManagerTestCommand(account, 0)
	managerRequest(t, http.DefaultClient, http.MethodPost, path+"/refresh", writer, initial, period, http.StatusAccepted)
	managerRequest(t, http.DefaultClient, http.MethodPost, path+"/refresh", writer, samePeriod, period, http.StatusAccepted)
	managerRequest(t, http.DefaultClient, http.MethodPost, path+"/refresh", writer, initial, otherPeriod, http.StatusConflict)
	managerRequest(t, http.DefaultClient, http.MethodPost, path+"/refresh", writer, newManagerTestCommand(account, 0), otherPeriod, http.StatusConflict)
	var work int
	mustManager(t, owner.QueryRow(ctx, `SELECT count(DISTINCT job_id) FROM platform_manager.account_refresh_work
		WHERE command_id IN ($1,$2)`, initial.id, samePeriod.id).Scan(&work))
	if work != 1 {
		t.Fatalf("expected one job for two requests, got %d", work)
	}

	workerConfig := queue.DefaultConfig(1)
	workerConfig.PollInterval = 10 * time.Millisecond
	worker := queue.NewWorker(queue.NewStore(jobs), map[queue.Kind]queue.Handler{AccountRefreshJob: observer.RefreshJob}, workerConfig, prometheus.NewRegistry())
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); worker.Run(workerCtx) }()
	defer func() { stop(); <-done }()
	waitAccountOperation(t, ctx, http.DefaultClient, server.URL+managerPath+"operations/"+initial.id.String(), writer, "succeeded")
	got := read(path + query)
	if got.State != "fresh" || got.ObservedAt == nil || got.Value == nil || len(got.Value.Pipelines) != 1 ||
		len(got.Value.Pipelines[0].Stages) != 1 || got.Value.Pipelines[0].Stages[0].ClosedSum != 550 {
		t.Fatalf("saved report: %+v", got)
	}
	if got := read(path + "?from=2026-10-01&to=2026-10-31"); got.State != "unknown" || got.Value != nil {
		t.Fatalf("report leaked across periods: %+v", got)
	}
	saved := history()
	if len(saved) != 1 || saved[0].From != "2026-11-01" || saved[0].Revision == uuid.Nil {
		t.Fatalf("expected one saved revision: %+v", saved)
	}
	deleter := managerTestActor{subject: uuid.New(), version: 1, grants: []string{
		"catalog.manage", "catalog.read", "clients.read", "clients.renew", pipelineReportDeleteGrant, "clients.write",
		"configuration.manage", "feed.read", "identity.manage", "security.audit.read", "staff.manage", "stats.read",
	}}
	rawSaved, err := json.Marshal(saved[0])
	mustManager(t, err)
	managerRequest(t, http.DefaultClient, http.MethodPost, historyPath+"/delete", writer, newManagerTestCommand(account, 0), string(rawSaved), http.StatusForbidden)
	gateway.paymentRequired.Store(true)
	replacement := newManagerTestCommand(account, 0)
	managerRequest(t, http.DefaultClient, http.MethodPost, path+"/refresh", writer, replacement, period, http.StatusAccepted)
	waitAccountOperation(t, ctx, http.DefaultClient, server.URL+managerPath+"operations/"+replacement.id.String(), writer, "failed")
	stale := read(path + query)
	if stale.State != "stale" || stale.ObservedAt == nil || !stale.ObservedAt.Equal(*got.ObservedAt) ||
		stale.Value == nil || stale.Value.Pipelines[0].Stages[0].ClosedSum != 550 {
		t.Fatalf("failed refresh replaced full report: %+v", stale)
	}
	gateway.paymentRequired.Store(false)
	refreshed := newManagerTestCommand(account, 0)
	managerRequest(t, http.DefaultClient, http.MethodPost, path+"/refresh", writer, refreshed, period, http.StatusAccepted)
	waitAccountOperation(t, ctx, http.DefaultClient, server.URL+managerPath+"operations/"+refreshed.id.String(), writer, "succeeded")
	managerRequest(t, http.DefaultClient, http.MethodPost, historyPath+"/delete", deleter, newManagerTestCommand(account, 0), string(rawSaved), http.StatusConflict)
	current := history()
	if len(current) != 1 || current[0].Revision == saved[0].Revision {
		t.Fatalf("expected exactly one new published revision: %+v", current)
	}
	rawCurrent, err := json.Marshal(current[0])
	mustManager(t, err)
	deleteCommand := newManagerTestCommand(account, 0)
	for range 2 {
		managerRequest(t, http.DefaultClient, http.MethodPost, historyPath+"/delete", deleter, deleteCommand, string(rawCurrent), http.StatusNoContent)
	}
	if got := read(path + query); got.State != "unknown" || len(history()) != 0 {
		t.Fatalf("deleted period still visible: %+v", got)
	}
	var logs int
	mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_manager.pipeline_report_deletions
		WHERE account_id=$1 AND actor_id=$2 AND published_job_id=$3`, account, deleter.subject, current[0].Revision).Scan(&logs))
	if logs != 1 {
		t.Fatalf("expected one deletion audit entry, got %d", logs)
	}

}
