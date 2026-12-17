package productplatform_test

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

func TestWidgetLifecyclePlatformIntakeKeepsReceiptAndReinstallHistory(t *testing.T) {
	ownerDSN, jobsDSN := os.Getenv("PLATFORM_TEST_OWNER_DSN"), os.Getenv("PLATFORM_TEST_JOBS_DSN")
	if ownerDSN == "" || jobsDSN == "" {
		t.Skip("requires local Core and Platform databases")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	core := testkitPostgresForLifecycle(t)
	owner, err := storage.Open(ctx, ownerDSN, storage.Owner, 2)
	require(t, err)
	defer owner.Close()
	writer, err := storage.Open(ctx, jobsDSN, storage.Jobs, 2)
	require(t, err)
	defer writer.Close()

	keys := oauthTestKeyRingForLifecycle(t)
	store := oauth.NewStore(core, keys)
	store.SetInstallPolicy(func(context.Context, uuid.UUID) (bool, error) { return true, nil })
	const productCode = "rkrs_compact_fields"
	integration, err := store.EnsureIntegration(ctx, oauth.IntegrationInput{
		Code: productCode, ClientID: uuid.NewString(), ClientSecret: "synthetic-platform-secret",
		RedirectURI: "https://core.test/oauth/amocrm/callback", WebhookEvents: []string{},
	})
	require(t, err)
	_, err = core.Exec(ctx, `INSERT INTO platform_lifecycle_integrations(integration_id,product_code,auto_enroll)
		VALUES($1,$2,true)`, integration.ID, productCode)
	require(t, err)
	product := uuid.New()
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.products(id,code,display_name,line)
		VALUES($1,$2,'Тестовые поля','FREE')`, product, "fixture-"+product.String())
	require(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule) VALUES($1,1,'none')`, product)
	require(t, err)
	_, err = owner.Exec(ctx, `UPDATE platform_lifecycle.products
		SET catalog_version=1,catalog_policy_version=1,availability='active',links='[]' WHERE id=$1`, product)
	require(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.integrations(id,product_id) VALUES($1,$2)`, integration.ID, product)
	require(t, err)

	const accountID int64 = 8201
	installation, err := store.SaveInstallation(ctx, integration, oauth.Account{ID: accountID},
		"contract.amocrm.test", oauth.Token{AccessToken: "contract-access", RefreshToken: "contract-refresh", ExpiresIn: 3600})
	require(t, err)
	inbox := productplatform.NewLifecycleStore(writer)
	deliver := func(raw []byte) {
		t.Helper()
		if _, err := inbox.Record(ctx, raw); err != nil {
			t.Fatal(err)
		}
	}
	recordEvent := func(event wire.Event) {
		t.Helper()
		raw, err := json.Marshal(event)
		require(t, err)
		deliver(raw)
	}
	eventBody := func(sequence int64, kind wire.Kind, evidenceSource string) wire.Event {
		return wire.Event{
			Version: 1, Account: strconv.FormatInt(accountID, 10), Integration: integration.ID,
			Installation: installation.ID, ID: uuid.New(), Kind: kind,
			OccurredAt: time.Date(2026, 12, 16, 10, int(sequence), 0, 0, time.UTC),
			Generation: 1, Sequence: sequence, Evidence: wire.Evidence{Source: evidenceSource, ID: uuid.New()},
		}
	}

	installed := eventBody(1, wire.Installed, "core_oauth")
	installed.OAuthSource = wire.OAuthSourceFromWidget
	recordEvent(installed)
	var episode uuid.UUID
	require(t, owner.QueryRow(ctx, `SELECT id FROM platform_lifecycle.episodes
		WHERE installation_id=$1 AND generation=1`, installation.ID).Scan(&episode))
	var source string
	require(t, owner.QueryRow(ctx, `SELECT oauth_source FROM platform_lifecycle.episodes WHERE id=$1`, episode).Scan(&source))
	if source != wire.OAuthSourceFromWidget {
		t.Fatalf("episode oauth source = %q", source)
	}
	// Preserve a manager review and an activation contact on the removed episode.
	reviewer := uuid.New()
	reviewedAt := installed.OccurredAt.Add(time.Minute)
	_, err = owner.Exec(ctx, `UPDATE platform_lifecycle.episodes SET reviewed_by=$2,reviewed_at=$3,version=version+1 WHERE id=$1`,
		episode, reviewer, reviewedAt)
	require(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO platform_manager.installation_contacts
		(episode_id,amo_user_id,name,phone,consent_version) VALUES($1,1,'Old Contact','+79990000001','contact-v1')`, episode)
	require(t, err)
	termUntil := installed.OccurredAt.Add(30 * 24 * time.Hour)
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.terms(account_id,product_id,valid_until,source)
		SELECT account_id,product_id,$2,'fixture' FROM platform_lifecycle.account_products WHERE installation_id=$1`,
		installation.ID, termUntil)
	require(t, err)
	var dealsBefore, dealJobsBefore int
	require(t, owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM platform_manager.installation_deals),
		(SELECT count(*) FROM platform_jobs.jobs WHERE kind='installation.deal')`).Scan(&dealsBefore, &dealJobsBefore))

	receivedAt := installed.OccurredAt.Add(2 * time.Hour)
	confirmedAt := receivedAt.Add(45 * time.Second)
	checkID := uuid.New()
	removed := eventBody(2, wire.Uninstalled, "core_uninstall")
	removed.OccurredAt = confirmedAt
	removed.ReceivedAt = &receivedAt
	removed.CheckID = &checkID
	removed.HookReason = wire.HookReasonLastAdminUserAccessRevoked
	recordEvent(removed)

	var closedAt, storedReceived time.Time
	var storedCheck uuid.UUID
	var storedReason string
	require(t, owner.QueryRow(ctx, `SELECT closed_at,disconnect_received_at,disconnect_check_id,disconnect_hook_reason
		FROM platform_lifecycle.episodes WHERE id=$1`, episode).Scan(&closedAt, &storedReceived, &storedCheck, &storedReason))
	if !closedAt.Equal(confirmedAt) || !storedReceived.Equal(receivedAt) || storedCheck != checkID || storedReason != wire.HookReasonLastAdminUserAccessRevoked {
		t.Fatalf("stored disconnect = %s/%s/%s/%s", closedAt, storedReceived, storedCheck, storedReason)
	}
	var historyReceived time.Time
	var historyCheck uuid.UUID
	var historyReason string
	require(t, owner.QueryRow(ctx, `SELECT received_at,check_id,hook_reason FROM platform_lifecycle.history
		WHERE event_id=$1`, removed.ID).Scan(&historyReceived, &historyCheck, &historyReason))
	if !historyReceived.Equal(receivedAt) || historyCheck != checkID || historyReason != wire.HookReasonLastAdminUserAccessRevoked {
		t.Fatalf("history disconnect = %s/%s/%s", historyReceived, historyCheck, historyReason)
	}
	var termAfter time.Time
	require(t, owner.QueryRow(ctx, `SELECT valid_until FROM platform_lifecycle.terms
		WHERE account_id=(SELECT account_id FROM platform_lifecycle.account_products WHERE installation_id=$1)
		AND product_id=$2`, installation.ID, product).Scan(&termAfter))
	if !termAfter.Equal(termUntil) {
		t.Fatalf("disconnect changed term %s -> %s", termUntil, termAfter)
	}

	// Late old-generation removal must not close the reinstalled episode.
	reinstalledAt := confirmedAt.Add(time.Hour)
	reinstalled := eventBody(3, wire.Reinstalled, "core_oauth")
	reinstalled.Generation = 2
	reinstalled.OccurredAt = reinstalledAt
	reinstalled.OAuthSource = wire.OAuthSourcePrivate
	recordEvent(reinstalled)
	var newEpisode uuid.UUID
	require(t, owner.QueryRow(ctx, `SELECT id FROM platform_lifecycle.episodes
		WHERE installation_id=$1 AND generation=2 AND closed_at IS NULL`, installation.ID).Scan(&newEpisode))
	if newEpisode == episode {
		t.Fatal("reinstall reused removed episode")
	}
	var contacts int
	require(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_manager.installation_contacts WHERE episode_id=$1`, newEpisode).Scan(&contacts))
	if contacts != 0 {
		t.Fatal("activation contact was carried into reinstalled episode")
	}
	var newReviewer *uuid.UUID
	var newReviewedAt *time.Time
	require(t, owner.QueryRow(ctx, `SELECT reviewed_by,reviewed_at FROM platform_lifecycle.episodes WHERE id=$1`, newEpisode).Scan(&newReviewer, &newReviewedAt))
	if newReviewer == nil || *newReviewer != reviewer || newReviewedAt == nil || !newReviewedAt.Equal(reviewedAt) {
		t.Fatalf("manager review was not preserved: %v %v", newReviewer, newReviewedAt)
	}
	var termReinstalled time.Time
	require(t, owner.QueryRow(ctx, `SELECT valid_until FROM platform_lifecycle.terms
		WHERE account_id=(SELECT account_id FROM platform_lifecycle.account_products WHERE installation_id=$1)
		AND product_id=$2`, installation.ID, product).Scan(&termReinstalled))
	if !termReinstalled.Equal(termUntil) {
		t.Fatalf("reinstall changed term %s -> %s", termUntil, termReinstalled)
	}
	var dealsAfter, dealJobsAfter int
	require(t, owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM platform_manager.installation_deals),
		(SELECT count(*) FROM platform_jobs.jobs WHERE kind='installation.deal')`).Scan(&dealsAfter, &dealJobsAfter))
	if dealsAfter != dealsBefore || dealJobsAfter != dealJobsBefore {
		t.Fatalf("reinstall created duplicate deal/trial work: %d/%d -> %d/%d", dealsBefore, dealJobsBefore, dealsAfter, dealJobsAfter)
	}

	// Technical disconnect diagnostics are accepted independently, deduplicated
	// and do not create deals or change the confirmed lifecycle sequence.
	var seqBefore int64
	require(t, owner.QueryRow(ctx, `SELECT sequence FROM platform_lifecycle.cursors WHERE installation_id=$1`, installation.ID).Scan(&seqBefore))
	diagCheckID := uuid.New()
	receivedDiag := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	diagnostic := wire.DiagnosticEvent{
		Version: 1, ID: uuid.New(), Account: strconv.FormatInt(accountID, 10), Integration: integration.ID,
		Installation: installation.ID, Generation: 2, Kind: wire.DiagnosticDisconnectReceived,
		OccurredAt: receivedDiag, ReceivedAt: &receivedDiag, CheckID: &diagCheckID, HookReason: wire.HookReasonMissing,
		Evidence: wire.Evidence{Source: "core_disconnect", ID: uuid.New()},
	}
	diagnosticRaw, err2 := json.Marshal(diagnostic)
	if err2 != nil {
		t.Fatal(err2)
	}
	certs := os.Getenv("PLATFORM_TEST_CERTS_DIR")
	if certs == "" {
		t.Fatal("PLATFORM_TEST_CERTS_DIR is required for the diagnostic transport test")
	}
	server := startInbox(t, inbox, certs)
	postDiagnostic := func(identity string, want int) {
		t.Helper()
		resp, err := httpClient(t, certs, identity).Post(server+wire.DiagnosticsPath, "application/json", bytes.NewReader(diagnosticRaw))
		require(t, err)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s diagnostic status = %d, want %d", identity, resp.StatusCode, want)
		}
	}
	postDiagnostic("manager-bff", http.StatusForbidden)
	original := diagnosticRaw
	wrong := diagnostic
	wrong.Installation = uuid.New()
	diagnosticRaw, err = json.Marshal(wrong)
	require(t, err)
	postDiagnostic("core", http.StatusServiceUnavailable)
	wrong = diagnostic
	wrong.Account = "8202"
	diagnosticRaw, err = json.Marshal(wrong)
	require(t, err)
	postDiagnostic("core", http.StatusNotFound)
	diagnosticRaw = original
	_, err = core.Exec(ctx, `INSERT INTO platform_lifecycle_diagnostic_ledger(event_id,installation_id,check_id,kind,body)
		VALUES($1,$2,$3,$4,$5)`, diagnostic.ID, installation.ID, diagCheckID, diagnostic.Kind, diagnosticRaw)
	require(t, err)
	journal := corelifecycle.NewStore(core)
	for range 2 {
		require(t, journal.ReplayDiagnostic(ctx, installation.ID, diagnostic.ID))
	}
	assertCount(t, ctx, core, 1, `SELECT count(*) FROM jobs WHERE installation_id=$1 AND resource_id=$2`, installation.ID, diagnostic.ID.String())
	delivery, err := corelifecycle.DeliveryHandler(journal, server, filepath.Join(certs, "core"))
	require(t, err)
	resource, resourceID := "platform_lifecycle_diagnostic", diagnostic.ID.String()
	job := jobs.Job{InstallationID: &installation.ID, ResourceType: &resource, ResourceID: &resourceID,
		Payload: []byte(`{"event_id":"` + resourceID + `"}`)}
	for range 2 {
		_, err = delivery(ctx, job)
		require(t, err)
	}
	assertCount(t, ctx, core, 1, `SELECT count(*) FROM platform_lifecycle_diagnostic_ledger WHERE event_id=$1 AND delivered_at IS NOT NULL`, diagnostic.ID)
	require(t, journal.ReplayDiagnostic(ctx, installation.ID, diagnostic.ID))
	assertCount(t, ctx, core, 1, `SELECT count(*) FROM jobs WHERE installation_id=$1 AND resource_id=$2`, installation.ID, diagnostic.ID.String())
	assertCount(t, ctx, core, 0, `SELECT count(*) FROM platform_lifecycle_deliveries WHERE event_id=$1`, diagnostic.ID)
	var diagnosticRows int
	require(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_lifecycle.diagnostics WHERE event_id=$1`, diagnostic.ID).Scan(&diagnosticRows))
	if diagnosticRows != 1 {
		t.Fatalf("repeated diagnostic delivery duplicated history: %d", diagnosticRows)
	}
	var seqAfter int64
	require(t, owner.QueryRow(ctx, `SELECT sequence FROM platform_lifecycle.cursors WHERE installation_id=$1`, installation.ID).Scan(&seqAfter))
	var dealsDiag, dealJobsDiag int
	require(t, owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM platform_manager.installation_deals),
		(SELECT count(*) FROM platform_jobs.jobs WHERE kind='installation.deal')`).Scan(&dealsDiag, &dealJobsDiag))
	if seqAfter != seqBefore || dealsDiag != dealsAfter || dealJobsDiag != dealJobsAfter {
		t.Fatalf("diagnostic changed lifecycle or created sales work: seq %d->%d deals %d/%d -> %d/%d",
			seqBefore, seqAfter, dealsAfter, dealJobsAfter, dealsDiag, dealJobsDiag)
	}
	var diagnosticEvents int
	require(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_manager.lifecycle_business_events WHERE id=$1 AND kind='disconnect_received'`, diagnostic.ID).Scan(&diagnosticEvents))
	if diagnosticEvents != 1 {
		t.Fatalf("diagnostic absent from manager history view: %d", diagnosticEvents)
	}

	// Out-of-order and old-shape events converge in sequence order.
	reauthorized := eventBody(5, wire.Reauthorized, "core_oauth")
	reauthorized.Generation = 2
	reauthorized.OccurredAt = reinstalledAt.Add(2 * time.Minute)
	reauthorized.OAuthSource = wire.OAuthSourceState
	recordEvent(reauthorized)
	olderAuth := eventBody(4, wire.AuthorizationChanged, "core_policy")
	olderAuth.Generation = 2
	olderAuth.OccurredAt = reinstalledAt.Add(time.Minute)
	olderAuth.Authorization = wire.ReauthRequired
	recordEvent(olderAuth)
	var sequence int64
	require(t, owner.QueryRow(ctx, `SELECT sequence FROM platform_lifecycle.cursors WHERE installation_id=$1`, installation.ID).Scan(&sequence))
	if sequence != 5 {
		t.Fatalf("out-of-order lifecycle cursor = %d, want 5", sequence)
	}
	var histories, oldShape int
	require(t, owner.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE oauth_source IS NULL AND received_at IS NULL)
		FROM platform_lifecycle.history WHERE episode_id=$1`, newEpisode).Scan(&histories, &oldShape))
	if histories != 3 || oldShape != 1 {
		t.Fatalf("history rows=%d old-shape=%d", histories, oldShape)
	}
	// Simultaneous duplicate delivery produces one inbox/history fact.
	reauthorizedRaw, err := json.Marshal(reauthorized)
	require(t, err)
	var group sync.WaitGroup
	receipts := make([]wire.Receipt, 2)
	errs := make([]error, 2)
	for i := range 2 {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			receipts[index], errs[index] = inbox.Record(ctx, reauthorizedRaw)
		}(i)
	}
	group.Wait()
	if errs[0] != nil || errs[1] != nil || receipts[0] != receipts[1] || receipts[0].EventID != reauthorized.ID {
		t.Fatalf("concurrent delivery receipts=%+v errors=%v", receipts, errs)
	}
	var duplicateRows int
	require(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_lifecycle.history WHERE event_id=$1`, reauthorized.ID).Scan(&duplicateRows))
	if duplicateRows != 1 {
		t.Fatalf("concurrent delivery duplicated history: %d", duplicateRows)
	}
	// A late old-generation disconnect cannot close the new authorization.
	stale := eventBody(6, wire.Uninstalled, "core_uninstall")
	stale.Generation = 1
	stale.OccurredAt = reinstalledAt.Add(3 * time.Minute)
	stale.HookReason = wire.HookReasonIntegrationUninstalled
	recordEvent(stale)
	var openEpisodes int
	require(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_lifecycle.episodes
		WHERE id=$1 AND closed_at IS NULL`, newEpisode).Scan(&openEpisodes))
	if openEpisodes != 1 {
		t.Fatal("late old-generation disconnect closed new authorization")
	}
	var reconciliation string
	require(t, owner.QueryRow(ctx, `SELECT reason FROM platform_lifecycle.reconciliation
		WHERE installation_id=$1 AND event_id=$2`, installation.ID, stale.ID).Scan(&reconciliation))
	if reconciliation != "invalid_transition" {
		t.Fatalf("late disconnect reconciliation = %q", reconciliation)
	}
}

func testkitPostgresForLifecycle(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	return pool
}

func oauthTestKeyRingForLifecycle(t *testing.T) *cryptox.KeyRing {
	t.Helper()
	keys, err := cryptox.NewKeyRing(map[int][]byte{1: bytes.Repeat([]byte{5}, 32)}, 1)
	if err != nil {
		t.Fatal(err)
	}
	return keys
}
