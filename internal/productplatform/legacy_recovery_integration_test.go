package productplatform_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/integrations"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

type recoveredAccount struct {
	account   int64
	subdomain string
}

func (v recoveredAccount) GetAccount(context.Context, string, string) (oauth.Account, error) {
	return oauth.Account{ID: v.account, Subdomain: v.subdomain}, nil
}

func (recoveredAccount) CheckWidget(context.Context, string, string, string) (amocrm.WidgetCheck, error) {
	return amocrm.WidgetCheck{State: amocrm.WidgetStateActive}, nil
}

func TestLegacyRecoveryAcrossOwners(t *testing.T) {
	ctx := t.Context()
	certs := os.Getenv("PLATFORM_TEST_CERTS_DIR")
	if certs == "" {
		t.Skip("needs local Platform certs")
	}
	core := testkit.Postgres(t)
	testkit.Reset(t, core)
	owner, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_OWNER_DSN"), storage.Owner, 2)
	require(t, err)
	defer owner.Close()
	writer, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_JOBS_DSN"), storage.Jobs, 2)
	require(t, err)
	defer writer.Close()
	keys, err := cryptox.NewKeyRing(map[int][]byte{1: bytes.Repeat([]byte{4}, 32)}, 1)
	require(t, err)
	store := oauth.NewStore(core, keys)
	const code = "rkrs_client_avatar"
	integration := createIntegration(t, ctx, store, code)
	journal := corelifecycle.NewStore(core)
	server := startInbox(t, productplatform.NewLifecycleStore(writer), certs)
	client, err := corelifecycle.NewCatalogClient(server, filepath.Join(certs, "core"))
	require(t, err)
	defer client.Close()
	store.SetInstallPolicy(client.AllowsNewInstallation)
	store.SetLegacyCheck(client.CheckLegacy)
	delivery, err := corelifecycle.DeliveryHandler(journal, server, filepath.Join(certs, "core"))
	require(t, err)
	require(t, journal.SyncCatalog(ctx, client, nil))
	id := uuid.New()
	candidate := wire.LegacyCheck{Integration: integration.ID, Product: code, Account: 827361}
	allowed, err := client.CheckLegacy(ctx, candidate)
	require(t, err)
	if allowed {
		t.Fatal("Core-only allowed")
	}
	_, err = owner.Exec(ctx, "INSERT INTO platform_lifecycle.products(id,code,display_name,line) VALUES($1,$2,'Test','FREE')", id, code)
	require(t, err)
	defer func() {
		_, _ = owner.Exec(context.Background(), "UPDATE platform_lifecycle.products SET code=$2 WHERE id=$1", id, "test-"+id.String())
	}()
	_, err = owner.Exec(ctx, "INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule) VALUES($1,1,'none')", id)
	require(t, err)
	_, err = owner.Exec(ctx, "UPDATE platform_lifecycle.products SET catalog_version=1,catalog_policy_version=1,availability='pilot',links='[]' WHERE id=$1", id)
	require(t, err)
	_, err = owner.Exec(ctx, "INSERT INTO platform_lifecycle.integrations(id,product_id) VALUES($1,$2)", integration.ID, id)
	require(t, err)
	require(t, journal.SyncCatalog(ctx, client, nil))
	wrong := candidate
	wrong.Product = "rkrs_compact_fields"
	allowed, err = client.CheckLegacy(ctx, wrong)
	require(t, err)
	if allowed {
		t.Fatal("wrong product allowed")
	}
	g := oauth.LegacyGrant{Code: code, ClientID: integration.ClientID, AccountID: candidate.Account, Domain: "proof.amocrm.ru", Access: "synthetic", Refresh: "synthetic", Expires: time.Now().Add(time.Hour)}
	got, err := store.RecoverLegacy(ctx, recoveredAccount{g.AccountID, "proof"}, g, true)
	require(t, err)
	if got != "staged" {
		t.Fatal(got)
	}
	var install, jid uuid.UUID
	require(t, core.QueryRow(ctx, `SELECT a.id,j.id FROM installations a JOIN jobs j ON j.installation_id=a.id WHERE a.status='pending' AND j.resource_type='platform_widget_recovery'`).Scan(&install, &jid))
	assertCount(t, ctx, core, 0, "SELECT count(*) FROM jobs WHERE type='webhook.reconcile'")
	job, err := jobs.NewStore(core).GetForInstallation(ctx, jid, install)
	require(t, err)
	// A changed catalog between the preflight and delivery must not activate Core.
	_, err = owner.Exec(ctx, "UPDATE platform_lifecycle.products SET availability='archived' WHERE id=$1", id)
	require(t, err)
	if _, err = delivery(ctx, job); err == nil {
		t.Fatal("archive admitted")
	}
	assertCount(t, ctx, core, 0, "SELECT count(*) FROM installations WHERE status='active'")
	_, err = owner.Exec(ctx, "UPDATE platform_lifecycle.products SET availability='pilot' WHERE id=$1", id)
	require(t, err)
	for range 2 {
		_, err = delivery(ctx, job)
		require(t, err)
	}
	assertCount(t, ctx, core, 1, "SELECT count(*) FROM installations WHERE status='active' AND id=$1", install)
	assertCount(t, ctx, core, 1, "SELECT count(*) FROM jobs WHERE type='webhook.reconcile'")
	assertCount(t, ctx, owner, 1, "SELECT count(*) FROM platform_lifecycle.account_products WHERE installation_id=$1 AND product_id=$2", install, id)
	allowed, err = client.CheckLegacy(ctx, candidate)
	require(t, err)
	if allowed {
		t.Fatal("occupied product/account admitted")
	}

	for _, first := range []bool{true, false} {
		g.AccountID++
		sub := "first"
		if !first {
			sub = "second"
		}
		g.Domain = sub + ".amocrm.ru"
		got, err := store.RecoverLegacy(ctx, recoveredAccount{g.AccountID, sub}, g, true)
		if err != nil || got != "staged" {
			t.Fatal(got, err)
		}
		fresh, err := store.SaveInstallation(ctx, integration, oauth.Account{ID: g.AccountID, Subdomain: sub}, g.Domain, credential())
		require(t, err)
		order := []int{1, 2}
		if !first {
			order = []int{2, 1}
		}
		for _, seq := range order {
			var jobID uuid.UUID
			require(t, core.QueryRow(ctx, `SELECT j.id FROM jobs j JOIN platform_lifecycle_ledger l ON j.resource_id=l.event_id::text WHERE l.installation_id=$1 AND l.sequence=$2`, fresh.ID, seq).Scan(&jobID))
			item, err := jobs.NewStore(core).GetForInstallation(ctx, jobID, fresh.ID)
			require(t, err)
			_, err = delivery(ctx, item)
			require(t, err)
		}
		assertCount(t, ctx, owner, 2, "SELECT sequence FROM platform_lifecycle.cursors WHERE installation_id=$1", fresh.ID)
		assertCount(t, ctx, core, 2, "SELECT token_version FROM oauth_credentials WHERE installation_id=$1", fresh.ID)
		assertCount(t, ctx, core, 0, "SELECT count(*) FROM audit_log WHERE installation_id=$1 AND action='oauth.legacy_import'", fresh.ID)
	}

	// A different installation takes the same account and product after preflight.
	g.AccountID++
	g.Domain = "occupied.amocrm.ru"
	got, err = store.RecoverLegacy(ctx, recoveredAccount{g.AccountID, "occupied"}, g, true)
	require(t, err)
	if got != "staged" {
		t.Fatal(got)
	}
	require(t, core.QueryRow(ctx, `SELECT a.id,j.id FROM installations a JOIN jobs j ON j.installation_id=a.id WHERE a.status='pending' AND j.resource_type='platform_widget_recovery'`).Scan(&install, &jid))
	competitor := wire.Event{Version: 1, ID: uuid.New(), Account: account(g.AccountID), Integration: integration.ID, Installation: uuid.New(), Kind: wire.Installed, Generation: 1, Sequence: 1, OccurredAt: time.Now().UTC(), Evidence: wire.Evidence{Source: "core_oauth", ID: uuid.New()}}
	_, err = productplatform.NewLifecycleStore(writer).Record(ctx, eventBody(t, competitor))
	require(t, err)
	job, err = jobs.NewStore(core).GetForInstallation(ctx, jid, install)
	require(t, err)
	if _, err = delivery(ctx, job); err == nil {
		t.Fatal("conflicting import acknowledged")
	}
	assertCount(t, ctx, core, 1, "SELECT count(*) FROM installations WHERE id=$1 AND status='pending'", install)
	assertCount(t, ctx, owner, 0, "SELECT count(*) FROM platform_lifecycle.inbox WHERE installation_id=$1", install)
	operator := integrations.NewStore(core, keys)
	command := integrations.Command{Action: "disable-installation", Actor: "test", Code: code, InstallationID: install}
	_, err = operator.Apply(ctx, command)
	require(t, err)
	command.Action = "enable-installation"
	if _, err = operator.Apply(ctx, command); err == nil {
		t.Fatal("operator bypassed staging")
	}
}
