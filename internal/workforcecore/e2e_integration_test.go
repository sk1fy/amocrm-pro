package workforcecore

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/installations"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/distribution"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/postgres"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpmiddleware"
	"github.com/sk1fy/amocrm-pro/internal/webhook"
)

// Use a fresh schema in the module's test database. The application receives
// only the module repository and its limited Core gateway.
func productStore(t *testing.T) *postgres.Store {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(os.Getenv("WORKFORCE_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	schema := "wf_e2e_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err = pool.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	files, err := filepath.Glob("../../migrations/workforce/*.up.sql")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, name := range files {
		sql, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = pool.Exec(t.Context(), string(sql)); err != nil {
			t.Fatal(name, err)
		}
	}
	return postgres.New(pool)
}

type workflowGateway struct {
	*Adapter
	scope api.WorkforceScope
}

func (g workflowGateway) Check(ctx context.Context, s api.WorkforceScope) error {
	if s != g.scope {
		return api.ErrWorkforceDenied
	}
	_, err := g.check(ctx, s)
	return err
}
func (g workflowGateway) Directory(ctx context.Context, a api.WorkforceActor) (api.WorkforceReferences, error) {
	return g.Refresh(ctx, a.Scope)
}
func (g workflowGateway) Refresh(ctx context.Context, s api.WorkforceScope) (api.WorkforceReferences, error) {
	return api.WorkforceReferences{
		Mode: "active", Timezone: "UTC",
		Users:     []api.WorkforceUser{{ID: 1, Name: "Admin", Role: "admin"}, {ID: 2, Name: "Recipient", Role: "employee"}},
		Pipelines: []api.WorkforcePipeline{{ID: 20, Name: "Sales", Stages: []api.WorkforceStage{{ID: 30, Name: "New"}}}},
	}, g.Check(ctx, s)
}

func TestWorkforceWebhookToAssignment(t *testing.T) {
	ctx := t.Context()
	if os.Getenv("WORKFORCE_TEST_DATABASE_URL") == "" {
		t.Skip("requires Core and Workforce test databases")
	}
	f := setup(t, "active")
	product := productStore(t)
	gateway := workflowGateway{f.Adapter, f.s}
	app := workforce.New(product, gateway)
	worker := distribution.NewWorker(product, gateway, app.Refresh)
	rules, err := json.Marshal(workforce.Rules{
		Preferences: workforce.Preferences{Order: "old"},
		Groups: []workforce.Group{{ID: 4, Name: "Sales", Active: true, PipelineID: 20, StageID: 30, Order: "old", Users: []int64{2},
			Members: map[int64]workforce.Member{2: {Enabled: true, Limit: 2, Period: "day", Max: 1}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	actor := api.WorkforceActor{Scope: f.s, Action: "config", Ticket: uuid.New(), UserID: 1}
	if version, err := app.Save(ctx, api.WorkforceCommand{Actor: actor, Action: "config", ID: uuid.New(), Config: rules}); err != nil || version != 1 {
		t.Fatal("enable distribution", version, err)
	}

	// Post two copies of the same status change through the HTTP ingress.
	key := uuid.NewString()
	hash := sha256.Sum256([]byte(key))
	f.exec(t, `UPDATE installations SET webhook_key_hash=$2,webhook_status='active' WHERE id=$1`, f.s.InstallationID, hash[:])
	store := webhook.NewStore(f.pool)
	limiter, err := webhook.NewIngressLimiter(webhook.IngressLimiterConfig{
		GlobalRate: 10, GlobalBurst: 10, InstallationRate: 10, InstallationBurst: 10, InactiveTTL: time.Minute,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := webhook.NewHandler(installations.NewStore(f.pool), store, slog.New(slog.DiscardHandler), 1<<20, 5*time.Second, limiter)
	router := chi.NewRouter()
	router.Use(httpmiddleware.RequestID)
	router.Post("/hooks/amocrm/v1/{webhookKey}", handler.Receive)
	// The CRM fixture's paginated stage includes lead 1. Use the first full
	// second after group activation for amoCRM's second-resolution timestamp.
	f.fake.lead.ID = 1
	f.fake.lead.UpdatedAt = time.Now().Unix() + 1
	body := fmt.Sprintf("account[id]=123&leads[status][0][id]=1&leads[status][0][pipeline_id]=20&leads[status][0][old_status_id]=29&leads[status][0][status_id]=30&leads[status][0][last_modified]=%d", f.fake.lead.UpdatedAt)
	for range 2 {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/hooks/amocrm/v1/"+key, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatal("webhook", rec.Code, rec.Body.String())
		}
	}
	claimed, err := jobs.NewStore(f.pool).Claim(ctx, "wf-e2e", 10, time.Minute)
	if err != nil || len(claimed) != 2 {
		t.Fatal("parse jobs", len(claimed), err)
	}
	for _, job := range claimed {
		if job.Type != "webhook.parse" {
			t.Fatal(job.Type)
		}
		if _, err := webhook.ParseJobHandler(store)(ctx, job); err != nil {
			t.Fatal(err)
		}
	}

	// Lose the first acknowledgement after the product has committed its inbox.
	var receipt uuid.UUID
	lostAck := func(ctx context.Context, s api.WorkforceScope, e api.WorkforceEvent) error {
		if err := app.Ingest(ctx, s, e); err != nil {
			t.Fatal(err)
		}
		receipt = e.ID
		return context.DeadlineExceeded
	}
	if ok, err := f.deliverOne(ctx, lostAck); !ok || err != nil || receipt == uuid.Nil {
		t.Fatal("first delivery", ok, err)
	}
	f.exec(t, `UPDATE webhook_consumer_receipts SET workforce_ready_at=now() WHERE id=$1 AND state='pending'`, receipt)
	if ok, err := f.deliverOne(ctx, app.Ingest); !ok || err != nil {
		t.Fatal("redelivery", ok, err)
	}
	if ok, err := f.deliverOne(ctx, app.Ingest); ok || err != nil {
		t.Fatal("duplicate receipt", ok, err)
	}
	board, err := product.Dashboard(ctx, f.s, 4, "UTC")
	if err != nil || board.Waiting != 1 || len(board.Queue) != 1 || board.Queue[0].Lead != 1 {
		t.Fatal("admission", board, err)
	}

	// A reservation expires at the following minute even for an all-day
	// shift. Keep this happy-path test out of the rollover window.
	if left := time.Until(time.Now().Truncate(time.Minute).Add(time.Minute)); left < time.Second {
		time.Sleep(left)
	}
	if ok, err := worker.Tick(ctx); !ok || err != nil {
		t.Fatal("distribution", ok, err)
	}
	if f.fake.patches != 1 || f.fake.lead.ResponsibleUserID != 2 || f.fake.reads < 3 {
		t.Fatalf("unexpected CRM state %+v", f.fake)
	}
	board, err = product.Dashboard(ctx, f.s, 4, "UTC")
	if err != nil || board.Waiting != 0 || len(board.History) != 1 || board.History[0].Lead != 1 || board.History[0].Kind != "assigned" ||
		board.History[0].ID != 2 || board.Stats[2].Day != 1 || board.Stats[2].Stage != 1 {
		t.Fatal("assignment result", board, err)
	}
	var delivered, confirmed bool
	err = f.pool.QueryRow(ctx, `SELECT
 EXISTS(SELECT FROM webhook_consumer_receipts WHERE id=$1 AND state='processed' AND workforce_attempt=2),
 EXISTS(SELECT FROM workforce_assignment_attempts WHERE owner_id=$2 AND lead_id=1 AND state='assigned'
 AND resolved_at IS NOT NULL AND ack_updated_at=$3)`, receipt, f.s.OwnerID, f.fake.lead.UpdatedAt).Scan(&delivered, &confirmed)
	if err != nil || !delivered || !confirmed {
		t.Fatal("Core receipts", delivered, confirmed, err)
	}
}
