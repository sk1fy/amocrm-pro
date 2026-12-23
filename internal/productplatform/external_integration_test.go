package productplatform

import (
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

func externalFixture(t *testing.T) (*ExternalReceiver, *pgxpool.Pool, managerHTTP, managerEnvelope) {
	t.Helper()
	ownerDSN, jobsDSN := os.Getenv("PLATFORM_TEST_OWNER_DSN"), os.Getenv("PLATFORM_TEST_JOBS_DSN")
	if ownerDSN == "" || jobsDSN == "" {
		t.Skip("requires a disposable migrated Platform database")
	}
	ctx := t.Context()
	owner, err := storage.Open(ctx, ownerDSN, storage.Owner, 2)
	mustManager(t, err)
	t.Cleanup(owner.Close)
	jobs, err := storage.Open(ctx, jobsDSN, storage.Jobs, 4)
	mustManager(t, err)
	t.Cleanup(jobs.Close)
	pilot := managerPilot{ctx: ctx, owner: owner}
	pilot.fixture(t)
	_, err = owner.Exec(ctx, `TRUNCATE platform_external.snapshots CASCADE`)
	mustManager(t, err)
	actor := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"catalog.read", "catalog.manage", "clients.read", "clients.write", "stats.read"}}
	options, err := ParseManagerOptions("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8", "Europe/Moscow")
	mustManager(t, err)
	server := httptest.NewServer(ManagerHandler(jobs, options, false))
	defer server.Close()
	res := managerRequest(t, server.Client(), "POST", server.URL+managerPath+"products", actor, newManagerTestCommand(uuid.Nil, 0),
		`{"code":"sona_a5x","display_name":"Сона · A5X","line":"FREE","availability":"pilot","integration_refs":[],"tariff_version":null,"trial_policy":{"kind":"free","duration_days":null},"links":[]}`, 201)
	product := managerJSON[managerProduct](t, res.body)
	policy, err := sona.NewPolicy(sona.Config{Enabled: true, Origins: []string{"https://fixture-1.amocrm.test"}, CatalogVersion: "demo-2026-12-22", WidgetCodes: []string{"sona_a5x", "demo_public_notes", "demo_public_filters"}})
	mustManager(t, err)
	options.External = &ExternalOptions{Enabled: true, Product: product.ID, Policy: policy, Readers: map[uuid.UUID]bool{actor.subject: true}, FreshFor: 24 * time.Hour}
	receiver, err := NewExternalReceiver(ctx, jobs, options.External, prometheus.NewRegistry())
	mustManager(t, err)
	env := managerEnvelope{RequestID: uuid.New(), Actor: managerActor{Subject: actor.subject, GrantsVersion: 1, Grants: map[string]bool{"clients.read": true, "clients.write": true, "stats.read": true, "catalog.read": true}}}
	return receiver, owner, managerHTTP{store: managerStore{pool: jobs}, options: options}, env
}
