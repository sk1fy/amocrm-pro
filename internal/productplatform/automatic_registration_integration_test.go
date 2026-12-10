package productplatform_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
	"github.com/sk1fy/amocrm-pro/internal/widgetauth"
)

func TestCatalogInstallationBeforeActivation(t *testing.T) {
	ctx := t.Context()
	certs := os.Getenv("PLATFORM_TEST_CERTS_DIR")
	if certs == "" {
		t.Skip("requires local Core and Platform databases and service certificates")
	}
	core := testkit.Postgres(t)
	testkit.Reset(t, core)
	owner, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_OWNER_DSN"), storage.Owner, 2)
	require(t, err)
	defer owner.Close()
	writer, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_JOBS_DSN"), storage.Jobs, 2)
	require(t, err)
	defer writer.Close()
	keys, err := cryptox.NewKeyRing(map[int][]byte{1: bytes.Repeat([]byte{3}, 32)}, 1)
	require(t, err)
	o := oauth.NewStore(core, keys)
	integration := createIntegration(t, ctx, o, "catalog-new")
	journal := corelifecycle.NewStore(core)
	server := startInbox(t, productplatform.NewLifecycleStore(writer), certs)
	client, err := corelifecycle.NewCatalogClient(server, filepath.Join(certs, "core"))
	require(t, err)
	defer client.Close()
	o.SetInstallPolicy(client.AllowsNewInstallation)
	activate, err := corelifecycle.NewActivationClient(server, filepath.Join(certs, "core"))
	require(t, err)
	defer activate.Close()
	delivery, err := corelifecycle.DeliveryHandler(journal, server, filepath.Join(certs, "core"))
	require(t, err)
	const earlier int64 = 613456
	old, err := o.SaveInstallation(ctx, integration, oauth.Account{ID: earlier, CurrentUserID: 765}, "sample.amocrm.ru", credential())
	require(t, err)
	_, err = o.SaveInstallation(ctx, integration, oauth.Account{ID: earlier, CurrentUserID: 999}, "sample.amocrm.ru", credential())
	require(t, err)
	require(t, journal.SyncCatalog(ctx, client, nil))
	assertCount(t, ctx, owner, 1, "SELECT count(*) FROM platform_lifecycle.core_integrations WHERE id=$1 AND active", integration.ID)
	product := uuid.New()
	_, err = owner.Exec(ctx, "INSERT INTO platform_lifecycle.products(id,code,display_name,line) VALUES($1,$2,'Test','FREE')", product, "rkrs_dynamic_fields")
	defer func() {
		_, _ = owner.Exec(context.Background(), "UPDATE platform_lifecycle.products SET code=$2 WHERE id=$1", product, "test-"+product.String())
	}()
	require(t, err)
	_, err = owner.Exec(ctx, "INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule) VALUES($1,1,'none')", product)
	require(t, err)
	_, err = owner.Exec(ctx, "UPDATE platform_lifecycle.products SET catalog_version=1,catalog_policy_version=1,availability='pilot',links='[]' WHERE id=$1", product)
	require(t, err)
	_, err = owner.Exec(ctx, "INSERT INTO platform_lifecycle.integrations(id,product_id) VALUES($1,$2)", integration.ID, product)
	require(t, err)
	require(t, journal.SyncCatalog(ctx, client, nil))
	require(t, journal.SyncCatalog(ctx, client, nil))
	current, err := o.SaveInstallation(ctx, integration, oauth.Account{ID: earlier + 1, CurrentUserID: 432}, "another.amocrm.ru", credential())
	require(t, err)
	assertCount(t, ctx, core, 765, "SELECT installed_by FROM installations WHERE id=$1", old.ID)
	assertCount(t, ctx, core, 432, "SELECT installed_by FROM installations WHERE id=$1", current.ID)
	emailSync, err := corelifecycle.NewInstallerEmailSync(journal, testInstallerProfiles{old.ID: 765, current.ID: 432}, server, filepath.Join(certs, "core"))
	require(t, err)
	for _, installation := range []oauth.InstallationResult{old, current} {
		sequence := 1
		if installation.ID == old.ID {
			sequence = 2
		}
		for seq := 1; seq <= sequence; seq++ {
			var jid uuid.UUID
			require(t, core.QueryRow(ctx, `SELECT j.id FROM jobs j JOIN platform_lifecycle_ledger l ON l.event_id::text=j.resource_id
                WHERE j.type=$1 AND j.installation_id=$2 AND l.sequence=$3`, corelifecycle.JobType, installation.ID, seq).Scan(&jid))
			job, err := jobs.NewStore(core).GetForInstallation(ctx, jid, installation.ID)
			require(t, err)
			_, err = delivery(ctx, job)
			require(t, err)
			_, err = delivery(ctx, job)
			require(t, err)
		}
	}
	syncCtx, stopSync := context.WithCancel(ctx)
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		emailSync.Run(syncCtx, slog.New(slog.DiscardHandler))
	}()
	defer func() { stopSync(); <-syncDone }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var delivered int
		require(t, core.QueryRow(ctx, `SELECT count(*) FROM platform_installer_email_sync WHERE delivered AND installation_id IN ($1,$2)`, old.ID, current.ID).Scan(&delivered))
		if delivered == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker delivered %d installer emails, want 2", delivered)
		}
		time.Sleep(20 * time.Millisecond)
	}
	stopSync()
	send := func(input wire.InstallerEmail, want int) {
		body, err := json.Marshal(input)
		require(t, err)
		resp, err := httpClient(t, certs, "core").Post(server+wire.InstallerEmailPath, "application/json", bytes.NewReader(body))
		require(t, err)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("installer-email status %d, want %d", resp.StatusCode, want)
		}
	}
	input := wire.InstallerEmail{Installation: old.ID, Integration: integration.ID, Account: old.AccountID, Generation: 1, User: 999, Email: "different@example.invalid"}
	send(input, http.StatusNotFound)
	input.User = 765
	input.Generation = 2
	send(input, http.StatusNotFound)
	input.Generation = 1
	send(input, http.StatusNoContent)
	for _, installation := range []oauth.InstallationResult{old, current} {
		sequence := 1
		if installation.ID == old.ID {
			sequence = 2
		}
		assertCount(t, ctx, owner, 1, `SELECT count(*) FROM platform_lifecycle.episodes WHERE installation_id=$1 AND installer_email='installer@example.invalid'`, installation.ID)
		assertCount(t, ctx, owner, 1, "SELECT count(*) FROM platform_manager.installation_directory WHERE installation_id=$1 AND reviewed_at IS NULL", installation.ID)
		p := widgetauth.Principal{IntegrationID: integration.ID, InstallationID: installation.ID, AccountID: installation.AccountID}
		ok, err := journal.CanUseWidget(ctx, p, client, activate)
		require(t, err)
		if ok {
			t.Fatal("installation granted work before activation")
		}
		scope := wire.ActivationScope{Installation: p.InstallationID, Integration: p.IntegrationID, Account: p.AccountID, Generation: 1, AuthorizationSequence: int64(sequence)}
		for range 2 {
			result, err := activate.Apply(ctx, wire.ActivationRequest{Scope: scope, Contact: &wire.ActivationContact{UserID: 12, Name: "Test", Phone: "+79991112233", Consent: wire.ContactConsent}})
			require(t, err)
			if !result.Activated {
				t.Fatal("missing contact")
			}
		}
		require(t, journal.SyncCatalog(ctx, client, nil))
		assertCount(t, ctx, core, 1, "SELECT count(*) FROM widget_activation_confirmations WHERE installation_id=$1 AND generation=1", installation.ID)
		assertCount(t, ctx, owner, 1, "SELECT count(*) FROM platform_lifecycle.episodes WHERE installation_id=$1 AND installed_by IS NOT NULL", installation.ID)
		ok, err = journal.CanUseWidget(ctx, p, client, activate)
		require(t, err)
		if !ok {
			t.Fatal("activation did not open access")
		}
		assertCount(t, ctx, owner, 1, "SELECT count(*) FROM platform_lifecycle.episodes e JOIN platform_manager.installation_contacts c ON c.episode_id=e.id WHERE e.installation_id=$1 AND reviewed_at IS NULL", installation.ID)
	}
	t.Run("archive closes admission without revoking existing access", func(t *testing.T) {
		_, err := owner.Exec(ctx, "UPDATE platform_lifecycle.products SET availability='archived' WHERE id=$1", product)
		require(t, err)
		const newAccount = earlier + 2
		save := func(account int64) (oauth.InstallationResult, error) {
			return o.SaveInstallation(ctx, integration, oauth.Account{ID: account}, "sample.amocrm.ru", credential())
		}
		_, err = save(newAccount)
		if !errors.Is(err, oauth.ErrProductArchived) {
			t.Fatalf("fresh installation: %v", err)
		}
		assertCount(t, ctx, core, 0, "SELECT count(*) FROM installations WHERE integration_id=$1 AND account_id=$2", integration.ID, newAccount)
		principal := widgetauth.Principal{IntegrationID: integration.ID, InstallationID: old.ID, AccountID: earlier}
		allowed, err := journal.CanUseWidget(ctx, principal, client, activate)
		require(t, err)
		if !allowed {
			t.Fatal("archiving revoked existing access")
		}
		_, err = core.Exec(ctx, "UPDATE installations SET status='reauth_required' WHERE id=$1", old.ID)
		require(t, err)
		renewed, err := save(earlier)
		require(t, err)
		if renewed.ID != old.ID {
			t.Fatal("reauthorization created a second installation")
		}
		_, err = core.Exec(ctx, "UPDATE installations SET status='uninstalled' WHERE id=$1", old.ID)
		require(t, err)
		_, err = save(earlier)
		if !errors.Is(err, oauth.ErrProductArchived) {
			t.Fatalf("reinstall: %v", err)
		}
		assertCount(t, ctx, core, 1, "SELECT count(*) FROM installations WHERE id=$1 AND status='uninstalled'", old.ID)
		_, err = owner.Exec(ctx, "UPDATE platform_lifecycle.products SET availability='active' WHERE id=$1", product)
		require(t, err)
		_, err = save(newAccount)
		require(t, err)
	})

}

type testInstallerProfiles map[uuid.UUID]int64

func (p testInstallerProfiles) InstallerEmail(_ context.Context, id uuid.UUID, user int64) (string, error) {
	if p[id] != user {
		return "", errors.New("unexpected installer profile lookup")
	}
	return "installer@example.invalid", nil
}
