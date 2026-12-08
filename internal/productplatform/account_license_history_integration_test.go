package productplatform

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/amostart"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
)

func TestPlatformAccountLicenseHistory(t *testing.T) {
	ownerDSN, jobsDSN := os.Getenv("PLATFORM_TEST_OWNER_DSN"), os.Getenv("PLATFORM_TEST_JOBS_DSN")
	if ownerDSN == "" || jobsDSN == "" {
		t.Skip("requires a disposable migrated Platform database")
	}
	ctx := t.Context()
	owner, err := storage.Open(ctx, ownerDSN, storage.Owner, 1)
	mustManager(t, err)
	defer owner.Close()
	jobs, err := storage.Open(ctx, jobsDSN, storage.Jobs, 2)
	mustManager(t, err)
	defer jobs.Close()
	pilot := managerPilot{ctx: ctx, owner: owner}
	pilot.fixture(t)
	_, err = owner.Exec(ctx, `DELETE FROM platform_jobs.jobs WHERE kind='accounts.refresh' AND payload->>'component'='amostart'`)
	mustManager(t, err)
	const amoID = 9007199254740993
	data, err := json.Marshal(wire.Event{Version: 1, ID: uuid.New(), Kind: wire.Installed, Installation: pilot.installation,
		Integration: pilot.integration, Account: fmt.Sprint(amoID), Sequence: 1, Generation: 1, OccurredAt: pilot.opened,
		Evidence: wire.Evidence{ID: uuid.New(), Source: "core_oauth"}})
	mustManager(t, err)
	_, err = NewLifecycleStore(jobs).Record(ctx, data)
	mustManager(t, err)
	var account uuid.UUID
	mustManager(t, jobs.QueryRow(ctx, `SELECT account_id FROM platform_manager.visible_accounts WHERE amo_account_id=$1`, int64(amoID)).Scan(&account))
	now := time.Now().UTC().Add(-time.Hour)
	until := time.Date(now.Year()+1, time.January, 31, 0, 0, 0, 0, pilot.zone)
	observe := func(at, end time.Time, widgetAt *time.Time, expectFailure string) {
		t.Helper()
		tx, err := jobs.Begin(ctx)
		mustManager(t, err)
		defer tx.Rollback(ctx)
		outcome, err := publishAmoStart(ctx, tx, account, amoStartObservation{AmoAccount: amoID, At: at, WidgetAt: widgetAt,
			License: amostart.License{Until: end, Tariff: "Fixture tariff"}})
		mustManager(t, err)
		if outcome.FailureCode != expectFailure {
			t.Fatalf("publish got %q, want %q", outcome.FailureCode, expectFailure)
		}
		mustManager(t, tx.Commit(ctx))
	}
	observe(now, until, nil, "")
	observe(now.Add(time.Minute), until.Add(time.Hour), nil, "")
	manager := managerHTTP{store: managerStore{pool: jobs}, options: &ManagerOptions{}}
	env := managerEnvelope{Actor: managerActor{Subject: uuid.New()}}
	read := func(query string) licenseHistoryPage {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/accounts/"+account.String()+"/license-history"+query, nil)
		request.SetPathValue("id", account.String())
		response := httptest.NewRecorder()
		manager.licenseHistory(response, request, env)
		if response.Code != http.StatusOK {
			t.Fatalf("history returned %d: %s", response.Code, response.Body)
		}
		var page licenseHistoryPage
		mustManager(t, json.Unmarshal(response.Body.Bytes(), &page))
		return page
	}
	if page := read(""); len(page.Items) != 0 || page.Next != nil {
		t.Fatalf("baseline or same-date refresh created history: %+v", page)
	}
	report := func(at time.Time) *time.Time {
		t.Helper()
		mustManager(t, NewLifecycleStore(jobs).RecordAccountLicense(ctx, wire.AccountLicenseRequest{
			Scope:      wire.ActivationScope{Installation: pilot.installation, Integration: pilot.integration, Account: amoID, Generation: 1, AuthorizationSequence: 1},
			ReceivedAt: at, Hints: wire.AccountLicenseHints{TariffID: new(int64(42))},
		}))
		return &at
	}
	// Daily scheduling does not require widget evidence; history still does.
	tx, err := jobs.Begin(ctx)
	mustManager(t, err)
	defer tx.Rollback(ctx)
	added, err := enrollAmoStart(ctx, tx)
	mustManager(t, err)
	if !added {
		t.Fatal("account without widget evidence was not enrolled for daily amoSTART refresh")
	}
	mustManager(t, tx.Commit(ctx))
	var scheduled uuid.UUID
	mustManager(t, jobs.QueryRow(ctx, `SELECT account_id FROM platform_manager.account_refresh_slots WHERE component='amostart' AND job_id IS NOT NULL`).Scan(&scheduled))
	if scheduled != account {
		t.Fatalf("scheduled amoSTART account %s, want %s", scheduled, account)
	}
	firstWidgetAt := report(now.Add(time.Minute))
	firstEnd := until.AddDate(0, 6, 0)
	secondEnd := time.Date(firstEnd.Year()+1, time.May, 31, 0, 0, 0, 0, pilot.zone)
	observe(now.Add(2*time.Minute), firstEnd, nil, "")
	if page := read(""); len(page.Items) != 0 {
		t.Fatalf("a manual lookup without a widget observation created history: %+v", page)
	}
	observe(now.Add(3*time.Minute), firstEnd, firstWidgetAt, "")
	secondWidgetAt := report(now.Add(3 * time.Minute))
	observe(now.Add(4*time.Minute), secondEnd, secondWidgetAt, "")
	observe(now.Add(3*time.Minute+time.Second), firstEnd, secondWidgetAt, accountSourceChanged)
	page := read("?limit=1")
	if len(page.Items) != 1 || page.Next == nil {
		t.Fatalf("first page should contain a change and a cursor: %+v", page)
	}
	var row struct {
		Channel string `json:"renewal_channel"`
		Months  int    `json:"duration_months"`
	}
	mustManager(t, json.Unmarshal(page.Items[0], &row))
	if row.Channel != "partner" || row.Months != 10 {
		t.Fatalf("latest renewal = %+v, want partner with 10 months", row)
	}
	previous := read("?limit=1&cursor=" + *page.Next)
	if len(previous.Items) != 1 || previous.Next != nil {
		t.Fatalf("second page should contain one change: %+v", previous)
	}
	mustManager(t, json.Unmarshal(previous.Items[0], &row))
	if row.Channel != "direct" || row.Months != 6 {
		t.Fatalf("previous renewal = %+v, want direct with 6 months", row)
	}
	detail, _, err := readAccountDetail(ctx, jobs, account, []accountCapability{})
	mustManager(t, err)
	var summary struct {
		Count   int    `json:"license_history_count"`
		Channel string `json:"license_renewal_channel"`
	}
	mustManager(t, json.Unmarshal(detail, &summary))
	if summary.Count != 2 || summary.Channel != "partner" {
		t.Fatalf("detail history summary = %+v, want two changes and partner", summary)
	}
	afterExpiry := secondEnd.AddDate(0, 0, 1)
	observe(afterExpiry, secondEnd.AddDate(0, 6, 0), report(afterExpiry.Add(-time.Minute)), "")
	detail, _, err = readAccountDetail(ctx, jobs, account, []accountCapability{})
	mustManager(t, err)
	mustManager(t, json.Unmarshal(detail, &summary))
	if summary.Count != 3 || summary.Channel != "unknown" {
		t.Fatalf("renewal after expiry without payment date = %+v, want three changes and unknown", summary)
	}

	// A tariff from amoSTART governs scheduling independently of the paid date.
	// The existing widget-based profile and manual manager bans stay intact.
	checkTariff := func(at time.Time, kind amostart.TariffKind, manual bool, wantFailure string) {
		t.Helper()
		tx, err := jobs.Begin(ctx)
		mustManager(t, err)
		defer tx.Rollback(ctx)
		license := amostart.License{Tariff: "Confirmed cabinet tariff", TariffKind: kind}
		if kind == amostart.TechnicalTariff {
			license.Until = at.AddDate(0, 6, 0)
		}
		outcome, err := publishAmoStart(ctx, tx, account, amoStartObservation{AmoAccount: amoID, At: at, Manual: manual,
			License: license})
		mustManager(t, err)
		if outcome.FailureCode != wantFailure {
			t.Fatalf("kind %q manual=%t outcome=%+v, want %q", kind, manual, outcome, wantFailure)
		}
		mustManager(t, tx.Commit(ctx))
	}
	assertTechnical := func(want bool) {
		t.Helper()
		var technical bool
		mustManager(t, jobs.QueryRow(ctx, `SELECT technical FROM platform_manager.account_refresh_exclusions WHERE account_id=$1`, account).Scan(&technical))
		if technical != want {
			t.Fatalf("technical=%t, want %t", technical, want)
		}
	}
	at := afterExpiry.Add(time.Minute)
	checkTariff(at, amostart.TechnicalTariff, false, "amostart_license_unavailable")
	assertTechnical(true)
	var paidEnd, paidBaseline time.Time
	mustManager(t, jobs.QueryRow(ctx, `SELECT license_until,history_until FROM platform_manager.account_amostart_licenses
		WHERE account_id=$1`, account).Scan(&paidEnd, &paidBaseline))
	if !paidEnd.Equal(secondEnd.AddDate(0, 6, 0)) || !paidBaseline.Equal(paidEnd) {
		t.Fatalf("technical period changed the paid expiry or history baseline: %s / %s", paidEnd, paidBaseline)
	}

	var backgroundJob uuid.UUID
	mustManager(t, jobs.QueryRow(ctx, `SELECT job_id FROM platform_manager.account_refresh_slots
		WHERE account_id=$1 AND component='amostart'`, account).Scan(&backgroundJob))
	manualRefresh := func() uuid.UUID {
		t.Helper()
		cmd := accountRefreshCommand{ID: uuid.New(), Key: uuid.New(), Account: account, Subject: env.Actor.Subject,
			Input: accountRefreshInput{Components: []accountComponent{refreshAmoStart, refreshLicense, refreshUsers}, Reason: "Tariff recheck"}}
		_, err := manager.store.refreshAccount(ctx, cmd, true)
		mustManager(t, err)
		var id uuid.UUID
		mustManager(t, jobs.QueryRow(ctx, `SELECT job_id FROM platform_manager.account_refresh_work
			WHERE command_id=$1 AND component='amostart'`, cmd.ID).Scan(&id))
		return id
	}
	manualJob := manualRefresh()
	if manualJob == backgroundJob || manualRefresh() != manualJob {
		t.Fatal("manual recheck must replace background work and reuse an existing manual recheck")
	}
	checkTariff(at.Add(time.Minute), amostart.OrdinaryTariff, false, accountSourceChanged)
	checkTariff(at.Add(time.Minute), "", true, "amostart_license_unavailable")
	assertTechnical(true)
	checkTariff(at.Add(time.Minute), amostart.OrdinaryTariff, true, "amostart_license_unavailable")
	assertTechnical(false)
	checkTariff(at, amostart.TechnicalTariff, true, "amostart_license_unavailable")
	assertTechnical(false)

	mustManager(t, NewLifecycleStore(jobs).RecordAccountLicense(ctx, wire.AccountLicenseRequest{
		Scope:      wire.ActivationScope{Installation: pilot.installation, Integration: pilot.integration, Account: amoID, Generation: 1, AuthorizationSequence: 1},
		ReceivedAt: at.Add(2 * time.Minute), Hints: wire.AccountLicenseHints{TariffID: new(technicalAccountTariffID)},
	}))
	assertTechnical(true)
	checkTariff(at.Add(time.Minute), amostart.OrdinaryTariff, true, "amostart_license_unavailable")
	assertTechnical(true)
	checkTariff(at.Add(3*time.Minute), amostart.OrdinaryTariff, true, "amostart_license_unavailable")
	assertTechnical(false)

	_, err = owner.Exec(ctx, `UPDATE platform_manager.account_profiles
		SET classification='Запрет работы',technical_classification_version=NULL WHERE account_id=$1`, account)
	mustManager(t, err)
	checkTariff(at.Add(4*time.Minute), amostart.OrdinaryTariff, true, accountSourceChanged)

}
