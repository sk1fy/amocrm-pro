package productplatform

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/amostart"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/queue"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
)

func TestWidgetLicenseFieldsAndOAuthIdentity(t *testing.T) {
	ownerDSN, jobsDSN := os.Getenv("PLATFORM_TEST_OWNER_DSN"), os.Getenv("PLATFORM_TEST_JOBS_DSN")
	if ownerDSN == "" || jobsDSN == "" {
		t.Skip("requires isolated Platform PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, ownerDSN, storage.Owner, 1)
	mustManager(t, err)
	defer owner.Close()
	jobs, err := storage.Open(ctx, jobsDSN, storage.Jobs, 2)
	mustManager(t, err)
	defer jobs.Close()
	pilot := managerPilot{ctx: ctx, owner: owner}
	pilot.fixture(t)
	const amoID = 9007199254740993
	const first = "fixture-first.amocrm.ru"
	const current = "fixture-current.amocrm.ru"
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.scope(integration_id,amo_account_id) VALUES($1,$2)`, pilot.otherIntegration, int64(amoID))
	mustManager(t, err)
	store := NewLifecycleStore(jobs)
	managers := managerStore{pool: jobs}
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	emit := func(scope wire.ActivationScope, domain string, when time.Time) {
		t.Helper()
		kind := wire.Installed
		if scope.AuthorizationSequence > 1 {
			kind = wire.Reauthorized
		}
		event := wire.Event{
			Version: 1, ID: uuid.New(), Kind: kind, Installation: scope.Installation, Integration: scope.Integration,
			Account: strconv.FormatInt(scope.Account, 10), AccountDomain: domain, Sequence: scope.AuthorizationSequence, Generation: 1,
			OccurredAt: when, Evidence: wire.Evidence{ID: uuid.New(), Source: "core_oauth"},
		}
		body, err := json.Marshal(event)
		mustManager(t, err)
		_, err = store.Record(ctx, body)
		mustManager(t, err)
	}
	scope := wire.ActivationScope{Installation: pilot.installation, Integration: pilot.integration, Account: amoID, Generation: 1, AuthorizationSequence: 1}
	other := wire.ActivationScope{Installation: pilot.otherInstallation, Integration: pilot.otherIntegration, Account: amoID, Generation: 1, AuthorizationSequence: 1}
	emit(scope, first, at)
	var account uuid.UUID
	mustManager(t, jobs.QueryRow(ctx, `SELECT account_id FROM platform_manager.visible_accounts WHERE amo_account_id=$1`, int64(amoID)).Scan(&account))
	read := func() []byte {
		t.Helper()
		body, _, err := readAccountDetail(ctx, jobs, account, []accountCapability{})
		mustManager(t, err)
		return body
	}
	var baseline struct {
		Domain string          `json:"current_domain"`
		Name   *string         `json:"display_name"`
		Hints  json.RawMessage `json:"widget_license"`
	}
	mustManager(t, json.Unmarshal(read(), &baseline))
	if baseline.Domain != first || baseline.Name != nil || baseline.Hints != nil {
		t.Fatalf("OAuth-only identity was lost or fabricated: %+v", baseline)
	}
	scope.AuthorizationSequence++
	emit(scope, current, at.Add(2*time.Minute))
	emit(other, first, at.Add(time.Minute)) // older event from another integration
	collision := other
	collision.Account, collision.Installation = 2542, uuid.New()
	emit(collision, current, at.Add(3*time.Minute))
	for _, term := range []string{"fixture-first", first, current, "fixture-current", "9007199254740993"} {
		accounts, _, err := managers.listAccounts(ctx, managerActor{}, accountFilters{Q: term, Limit: 25, Sort: "amo_account_id"}, accountSeek{})
		mustManager(t, err)
		if len(accounts.Items) != 1 {
			t.Fatalf("account search %q returned %d", term, len(accounts.Items))
		}
		page, _, err := managers.list(ctx, managerActor{}, installationFilters{Q: term, Limit: 25}, installationSeek{})
		mustManager(t, err)
		if len(page.Items) != 2 {
			t.Fatalf("installation search %q returned %d", term, len(page.Items))
		}
		for _, item := range page.Items {
			if item.Account != account || item.AccountDomain == nil || *item.AccountDomain != current || item.WidgetVersion != nil {
				t.Fatalf("unexpected identity for %q", term)
			}
		}
	}
	t.Run("version belongs only to observed installation", func(t *testing.T) {
		tx, err := jobs.Begin(ctx)
		mustManager(t, err)
		defer tx.Rollback(ctx)
		observed := at.Add(4 * time.Minute)
		outcome, err := publishAccountObservation(ctx, tx, accountRefreshPayload{Account: account, Component: refreshLicense},
			sourceScope{AmoAccount: amoID, Installation: scope.Installation, Integration: scope.Integration, Generation: 1, AuthorizationSequence: scope.AuthorizationSequence},
			accountObservation{At: observed, Identity: &accountIdentityObservation{Domain: current, Name: "Fixture", WidgetVersions: map[string]string{
				scope.Installation.String(): "250", collision.Installation.String(): "7.0",
			}}}, queue.Outcome{}, false)
		mustManager(t, err)
		if outcome.FailureCode != "" {
			t.Fatal(outcome.FailureCode)
		}
		mustManager(t, tx.Commit(ctx))
		page, _, err := managers.list(ctx, managerActor{}, installationFilters{Limit: 25}, installationSeek{})
		mustManager(t, err)
		if len(page.Items) != 3 {
			t.Fatalf("got %d installations", len(page.Items))
		}
		for _, item := range page.Items {
			if item.Installation == scope.Installation {
				if item.WidgetVersion == nil || *item.WidgetVersion != "250" || item.WidgetVersionObservedAt == nil || !item.WidgetVersionObservedAt.Equal(observed) {
					t.Fatal("missing current version or observation time")
				}
			} else if item.WidgetVersion != nil || item.WidgetVersionObservedAt != nil {
				t.Fatal("version copied across installations or accounts")
			}
		}
	})
	t.Run("independent observations do not prove payment", func(t *testing.T) {
		report := func(scope wire.ActivationScope, offset int, hints wire.AccountLicenseHints) {
			t.Helper()
			mustManager(t, store.RecordAccountLicense(ctx, wire.AccountLicenseRequest{
				Scope: scope, ReceivedAt: at.Add(time.Duration(offset) * time.Minute), Hints: hints,
			}))
		}
		until := at.Add(90 * 24 * time.Hour)
		report(scope, 5, wire.AccountLicenseHints{TariffName: new("First"), PaidTill: new(until.Unix())})
		report(other, 6, wire.AccountLicenseHints{PaidTill: new(until.Unix())})
		report(scope, 7, wire.AccountLicenseHints{TariffName: new("Second")})
		report(scope, 4, wire.AccountLicenseHints{TariffName: new("Old"), PaidTill: new(until.Add(time.Hour).Unix())})
		check := func(state string) {
			t.Helper()
			var detail struct {
				Widget struct {
					Tariff   string    `json:"tariff_name"`
					NameAt   time.Time `json:"tariff_name_observed_at"`
					PaidTill time.Time `json:"paid_till"`
					PaidAt   time.Time `json:"paid_till_observed_at"`
					Source   string    `json:"source"`
				} `json:"widget_license"`
				Count   int `json:"license_history_count"`
				License struct {
					State string `json:"state"`
				} `json:"amo_license_status"`
			}
			mustManager(t, json.Unmarshal(read(), &detail))
			hint := detail.Widget
			if hint.Source != "widget" || hint.Tariff != "Second" || !hint.NameAt.Equal(at.Add(7*time.Minute)) ||
				!hint.PaidTill.Equal(until) || !hint.PaidAt.Equal(at.Add(6*time.Minute)) || detail.Count != 0 || detail.License.State != state {
				t.Fatalf("unexpected tariff projection: %+v", detail)
			}
		}
		check("unknown")
		tx, err := jobs.Begin(ctx)
		mustManager(t, err)
		defer tx.Rollback(ctx)
		out, err := publishAmoStart(ctx, tx, account, amoStartObservation{AmoAccount: amoID, At: at.Add(8 * time.Minute),
			License: amostart.License{Until: until.Add(60 * 24 * time.Hour), Tariff: "Verified tariff"}})
		mustManager(t, err)
		if out.FailureCode != "" {
			t.Fatal(out.FailureCode)
		}
		mustManager(t, tx.Commit(ctx))
		report(other, 9, wire.AccountLicenseHints{PaidTill: new(at.Unix())})
		var status struct {
			License struct{ State, Source string } `json:"amo_license_status"`
			Count   int                            `json:"license_history_count"`
		}
		mustManager(t, json.Unmarshal(read(), &status))
		if status.License.State != "paid" || status.License.Source != "amostart" || status.Count != 0 {
			t.Fatalf("browser changed trusted evidence: %+v", status)
		}
	})
}
