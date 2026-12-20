package productplatform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
)

func mustJSONString(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	mustManager(t, err)
	return string(raw)
}

type freeProfileRegressionFixture struct {
	t            *testing.T
	ctx          context.Context
	owner, jobs  *pgxpool.Pool
	lifecycle    *LifecycleStore
	now          time.Time
	amoAccount   int64
	accountID    uuid.UUID
	productID    uuid.UUID
	integration  uuid.UUID
	installation uuid.UUID
	sequence     int64
}

func newFreeProfileRegressionFixture(t *testing.T, owner, jobs *pgxpool.Pool, clear func()) *freeProfileRegressionFixture {
	t.Helper()
	clear()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	f := &freeProfileRegressionFixture{
		t: t, ctx: ctx, owner: owner, jobs: jobs, lifecycle: NewLifecycleStore(jobs), now: now,
		amoAccount: 778001, accountID: uuid.New(), productID: uuid.New(), integration: uuid.New(), installation: uuid.New(),
	}
	_, err := owner.Exec(ctx, `INSERT INTO platform_lifecycle.accounts(id,amo_account_id) VALUES($1,$2)`, f.accountID, f.amoAccount)
	mustManager(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO platform_manager.account_identities(account_id,current_domain,display_name,time_zone,observed_at)
		VALUES($1,'fixture-regression.amocrm.test','Fixture Regression','UTC',now())`, f.accountID)
	mustManager(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO platform_manager.account_profiles(account_id,classification,version)
		VALUES($1,'Свободный клиент',1)`, f.accountID)
	mustManager(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.products(id,code,display_name,line)
		VALUES($1,'rkrs_compact_fields','Удобные поля','FREE')`, f.productID)
	mustManager(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule)
		VALUES($1,1,'none')`, f.productID)
	mustManager(t, err)
	_, err = owner.Exec(ctx, `UPDATE platform_lifecycle.products SET catalog_version=1,catalog_policy_version=1,
		availability='active',links='[]' WHERE id=$1`, f.productID)
	mustManager(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.integrations(id,product_id) VALUES($1,$2)`, f.integration, f.productID)
	mustManager(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.scope(integration_id,amo_account_id) VALUES($1,$2)`, f.integration, f.amoAccount)
	mustManager(t, err)
	return f
}

func (f *freeProfileRegressionFixture) rawEvent(kind wire.Kind, generation int64, at time.Time) []byte {
	f.t.Helper()
	f.sequence++
	source := "core_oauth"
	authorization := wire.Authorization("")
	if kind == wire.Uninstalled {
		source = "core_uninstall"
	} else if kind == wire.AuthorizationChanged {
		source, authorization = "core_policy", wire.ReauthRequired
	}
	event := wire.Event{
		Version: 1, ID: uuid.New(), Account: strconv.FormatInt(f.amoAccount, 10),
		Integration: f.integration, Installation: f.installation, Kind: kind,
		OccurredAt: at.UTC(), Generation: generation, Sequence: f.sequence,
		Authorization: authorization,
		Evidence:      wire.Evidence{Source: source, ID: uuid.New()},
	}
	if kind == wire.Installed || kind == wire.Reinstalled || kind == wire.Reauthorized {
		event.OAuthSource = wire.OAuthSourceFromWidget
	}
	raw, err := json.Marshal(event)
	mustManager(f.t, err)
	return raw
}

func (f *freeProfileRegressionFixture) record(kind wire.Kind, generation int64, at time.Time) []byte {
	f.t.Helper()
	raw := f.rawEvent(kind, generation, at)
	_, err := f.lifecycle.Record(f.ctx, raw)
	mustManager(f.t, err)
	return raw
}

func (f *freeProfileRegressionFixture) replay(raw []byte) {
	f.t.Helper()
	_, err := f.lifecycle.Record(f.ctx, raw)
	mustManager(f.t, err)
}

func (f *freeProfileRegressionFixture) diagnostic(kind wire.DiagnosticKind, generation int64, at time.Time) {
	f.t.Helper()
	check := uuid.New()
	event := wire.DiagnosticEvent{
		Version: 1, ID: uuid.New(), Account: strconv.FormatInt(f.amoAccount, 10),
		Integration: f.integration, Installation: f.installation, Generation: generation,
		Kind: kind, OccurredAt: at.UTC(), CheckID: &check, AuthorizationSequence: f.sequence,
		HookReason: wire.HookReasonIntegrationUninstalled, Reason: "review",
		Evidence: wire.Evidence{Source: "core_disconnect", ID: uuid.New()},
	}
	raw, err := json.Marshal(event)
	mustManager(f.t, err)
	_, err = f.lifecycle.RecordDiagnostic(f.ctx, raw)
	mustManager(f.t, err)
}

func (f *freeProfileRegressionFixture) usage(at time.Time) {
	f.t.Helper()
	var generation int64
	mustManager(f.t, f.jobs.QueryRow(f.ctx, `SELECT generation FROM platform_lifecycle.cursors WHERE installation_id=$1`, f.installation).Scan(&generation))
	_, err := f.lifecycle.RecordUsage(f.ctx, []byte(mustJSONString(f.t, wire.UsageEvent{
		Generation: generation, AuthorizationSequence: f.sequence,
		Version: 1, EventID: uuid.New(), Account: strconv.FormatInt(f.amoAccount, 10),
		Integration: f.integration, Installation: f.installation, Product: "rkrs_compact_fields",
		Feature: wire.FeatureCompactApplied, AppliedAt: at.UTC(), ObservedAt: at.UTC().Add(time.Second), Source: "widget",
	})))
	mustManager(f.t, err)
}

func (f *freeProfileRegressionFixture) summary() freeWidgetSummary {
	f.t.Helper()
	cfg := freeWidgetConfig{ActiveDays: 2, ObservationDays: 14, Zone: time.UTC}
	profile, err := loadFreeWidgetProfile(f.ctx, f.jobs, f.accountID, cfg, f.now)
	mustManager(f.t, err)
	for _, widget := range profile.Widgets {
		if widget.ProductID == f.productID {
			return widget
		}
	}
	f.t.Fatalf("FREE widget profile missing product: %+v", profile.Widgets)
	return freeWidgetSummary{}
}

func (f *freeProfileRegressionFixture) managerItem() managerInstallation {
	f.t.Helper()
	store := managerStore{pool: f.jobs}
	actor := managerActor{Subject: uuid.New(), GrantsVersion: 1, Grants: map[string]bool{"clients.read": true}}
	page, _, err := store.list(f.ctx, actor, installationFilters{Q: strconv.FormatInt(f.amoAccount, 10), Limit: 25, Sort: "-installed_at"}, installationSeek{})
	mustManager(f.t, err)
	if len(page.Items) == 0 {
		f.t.Fatalf("manager installation missing for account")
	}
	return page.Items[0]
}

func cycleByGeneration(t *testing.T, widget freeWidgetSummary, generation int64) freeWidgetCycle {
	t.Helper()
	for _, cycle := range widget.Cycles {
		if cycle.Generation == generation {
			return cycle
		}
	}
	t.Fatalf("cycle generation %d missing: %+v", generation, widget.Cycles)
	return freeWidgetCycle{}
}

func TestFreeWidgetProfileReinstallStatusAndUsageRegression(t *testing.T) {
	ownerDSN, jobsDSN := os.Getenv("PLATFORM_TEST_OWNER_DSN"), os.Getenv("PLATFORM_TEST_JOBS_DSN")
	if ownerDSN == "" || jobsDSN == "" {
		t.Skip("requires a disposable migrated Platform database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, ownerDSN, storage.Owner, 1)
	mustManager(t, err)
	defer owner.Close()
	jobs, err := storage.Open(ctx, jobsDSN, storage.Jobs, 1)
	mustManager(t, err)
	defer jobs.Close()
	mustManager(t, storage.CheckManager(ctx, jobs))

	clear := func() {
		_, err := owner.Exec(ctx, `TRUNCATE
		platform_lifecycle.widget_usage_events, platform_lifecycle.diagnostics, platform_lifecycle.history,
		platform_lifecycle.episodes, platform_lifecycle.terms, platform_lifecycle.account_products,
		platform_lifecycle.cursors, platform_lifecycle.accounts, platform_lifecycle.integrations,
		platform_lifecycle.products, platform_lifecycle.scope, platform_lifecycle.inbox,
		platform_lifecycle.reconciliation, platform_lifecycle.manifest,
		platform_manager.sales_offers, platform_manager.installation_contacts,
		platform_manager.installation_deals, platform_manager.review_events,
		platform_manager.account_change_events, platform_manager.account_profiles,
		platform_manager.account_identities, platform_manager.account_rosters,
		platform_manager.account_domains, platform_manager.widget_feedback,
		platform_manager.snapshots CASCADE`)
		mustManager(t, err)
	}
	defer clear()

	t.Run("repair_rejects_future_inbox", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		f.record(wire.Installed, 1, f.now)
		missing := f.rawEvent(wire.Reauthorized, 1, f.now.Add(time.Second))
		f.record(wire.Reauthorized, 1, f.now.Add(2*time.Second))
		if _, err := f.lifecycle.record(ctx, missing, "rkrs_compact_fields"); !errors.Is(err, ErrEventConflict) {
			t.Fatalf("recovery admitted future event: %v", err)
		}
		r := httptest.NewRequest("POST", wire.PositionsPath, strings.NewReader(mustJSONString(t, []uuid.UUID{f.installation})))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		LifecycleHandler(f.lifecycle).ServeHTTP(w, r)
		var positions []wire.Position
		mustManager(t, json.Unmarshal(w.Body.Bytes(), &positions))
		if len(positions) != 1 || !positions[0].Pending || positions[0].Sequence != 1 {
			t.Fatalf("unreported future event %+v", positions)
		}
	})

	t.Run("positions_and_warm_cache_respect_current_policy", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		raw := f.record(wire.Installed, 1, f.now)
		var ev wire.Event
		mustManager(t, json.Unmarshal(raw, &ev))
		inventory := httptest.NewRecorder()
		LifecycleHandler(f.lifecycle).ServeHTTP(inventory, httptest.NewRequest("GET", wire.InventoryPath+"?after="+uuid.Nil.String(), nil))
		var observed []uuid.UUID
		mustManager(t, json.Unmarshal(inventory.Body.Bytes(), &observed))
		if len(observed) != 1 || observed[0] != f.installation {
			t.Fatalf("inventory %+v", observed)
		}
		ids := []uuid.UUID{uuid.New(), f.installation}
		r := httptest.NewRequest("POST", wire.PositionsPath, strings.NewReader(mustJSONString(t, ids)))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		LifecycleHandler(f.lifecycle).ServeHTTP(w, r)
		var pos []wire.Position
		if w.Code != 200 {
			t.Fatalf("positions: %d", w.Code)
		}
		mustManager(t, json.Unmarshal(w.Body.Bytes(), &pos))
		if len(pos) != 2 || pos[0].Installation != ids[0] || pos[0].Sequence != 0 || pos[1].Last != ev.ID || pos[1].Pending {
			t.Fatalf("unexpected positions %+v", pos)
		}
		scope := wire.ActivationScope{Installation: f.installation, Integration: f.integration, Account: f.amoAccount, Generation: 1, AuthorizationSequence: 1}
		_, err := f.lifecycle.storeActivation(ctx, wire.ActivationRequest{Scope: scope, Contact: &wire.ActivationContact{Name: "Fixture", Phone: "+79991112233", UserID: 2, Consent: wire.ContactConsent}})
		mustManager(t, err)
		for range 2 {
			got, err := f.lifecycle.readActivation(ctx, scope)
			if err != nil || !got.Activated {
				t.Fatalf("read: %+v %v", got, err)
			}
		}
		_, err = owner.Exec(ctx, "UPDATE platform_manager.account_profiles SET classification='Запрет работы' WHERE account_id=$1", f.accountID)
		mustManager(t, err)
		if _, err = f.lifecycle.readActivation(ctx, scope); !errors.Is(err, errWidgetBlocked) {
			t.Fatalf("warm cache bypassed policy: %v", err)
		}
	})

	t.Run("activation point lookup agrees with directory on inventory changes", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		f.record(wire.Installed, 1, f.now)
		scope := wire.ActivationScope{Installation: f.installation, Integration: f.integration, Account: f.amoAccount, Generation: 1, AuthorizationSequence: 1}
		for _, tc := range []struct {
			sequence int
			current  bool
			state    string
			want     bool
		}{
			{0, false, "disabled", true}, // stale inventory
			{1, false, "authorized", false},
			{1, true, "reauth_required", false},
			{2, true, "unknown", false},
			{2, true, "authorized", true},
		} {
			_, err := owner.Exec(ctx, `INSERT INTO platform_manager.core_inventory
				(installation_id,account_id,integration_id,product_id,registered_at,observed_at,current,lifecycle_sequence,observation_only,auth_state)
				VALUES ($1,$2,$3,$4,now(),now(),$5,$6,false,$7)
				ON CONFLICT (installation_id) DO UPDATE SET current=excluded.current,
				lifecycle_sequence=excluded.lifecycle_sequence,auth_state=excluded.auth_state`,
				f.installation, f.accountID, f.integration, f.productID, tc.current, tc.sequence, tc.state)
			mustManager(t, err)
			var eligible bool
			mustManager(t, owner.QueryRow(ctx, `SELECT eligible FROM platform_manager.free_widget_access WHERE installation_id=$1`, f.installation).Scan(&eligible))
			_, err = f.lifecycle.readActivation(ctx, scope)
			if eligible != tc.want || (err == nil) != eligible || (!eligible && !errors.Is(err, errWidgetBlocked)) {
				t.Fatalf("inventory %+v: directory=%v, point lookup error=%v", tc, eligible, err)
			}
		}
	})

	t.Run("reinstall_counts_are_unique_and_ignore_reauth_and_duplicates", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		f.record(wire.Installed, 1, f.now.Add(-8*24*time.Hour))
		widget := f.summary()
		if widget.ReinstallCount != 0 || f.managerItem().ReinstallCount != 0 {
			t.Fatalf("first install count profile=%d manager=%d, want 0/0", widget.ReinstallCount, f.managerItem().ReinstallCount)
		}

		f.record(wire.Uninstalled, 1, f.now.Add(-7*24*time.Hour))
		reinstall2 := f.record(wire.Reinstalled, 2, f.now.Add(-6*24*time.Hour))
		widget = f.summary()
		if widget.ReinstallCount != 1 || f.managerItem().ReinstallCount != 1 {
			t.Fatalf("one reinstall count profile=%d manager=%d, want 1/1", widget.ReinstallCount, f.managerItem().ReinstallCount)
		}
		if cycle := cycleByGeneration(t, widget, 2); cycle.Kind != "reinstalled" || !cycle.Reinstalled || !cycle.Confirmed {
			t.Fatalf("reinstalled cycle = %+v", cycle)
		}
		f.replay(reinstall2)
		f.record(wire.Reauthorized, 2, f.now.Add(-5*24*time.Hour))
		f.record(wire.AuthorizationChanged, 2, f.now.Add(-4*24*time.Hour))
		widget = f.summary()
		if widget.ReinstallCount != 1 || f.managerItem().ReinstallCount != 1 {
			t.Fatalf("duplicate/reauth count profile=%d manager=%d, want 1/1", widget.ReinstallCount, f.managerItem().ReinstallCount)
		}
		if cycle := cycleByGeneration(t, widget, 2); cycle.Kind != "reinstalled" {
			t.Fatalf("reauth changed reinstall cycle kind: %+v", cycle)
		}

		f.record(wire.Uninstalled, 2, f.now.Add(-3*24*time.Hour))
		f.record(wire.Reinstalled, 3, f.now.Add(-2*24*time.Hour))
		widget = f.summary()
		if widget.ReinstallCount != 2 || f.managerItem().ReinstallCount != 2 {
			t.Fatalf("two reinstalls count profile=%d manager=%d, want 2/2", widget.ReinstallCount, f.managerItem().ReinstallCount)
		}
		var reinstalledHistory int
		mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_lifecycle.history h
			JOIN platform_lifecycle.episodes e ON e.id=h.episode_id
			WHERE e.installation_id=$1 AND h.kind='reinstalled'`, f.installation).Scan(&reinstalledHistory))
		if reinstalledHistory != 2 || len(widget.Cycles) != 3 {
			t.Fatalf("history/cycles not preserved: history=%d cycles=%d", reinstalledHistory, len(widget.Cycles))
		}
	})

	t.Run("paired_review_survives_refresh_denial_only", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		at := f.now.Add(-time.Hour).UTC()
		f.record(wire.Installed, 1, at.Add(-time.Minute))
		check := uuid.New()
		event := wire.DiagnosticEvent{Version: 1, Account: strconv.FormatInt(f.amoAccount, 10),
			Installation: f.installation, Integration: f.integration, Generation: 1, AuthorizationSequence: 1,
			CheckID: &check, ReceivedAt: &at, HookReason: wire.HookReasonIntegrationUninstalled,
			Evidence: wire.Evidence{Source: "core_disconnect", ID: uuid.New()}}
		send := func(kind wire.DiagnosticKind, ts time.Time) {
			t.Helper()
			event.ID, event.Kind, event.OccurredAt = uuid.New(), kind, ts
			_, err := f.lifecycle.RecordDiagnostic(ctx, []byte(mustJSONString(t, event)))
			mustManager(t, err)
		}
		f.record(wire.AuthorizationChanged, 1, at.Add(time.Second))
		// Results and receipts travel independently, including in reverse order.
		send(wire.DiagnosticDisconnectReview, at.Add(2*time.Second))
		if f.managerItem().Disconnect.Status != "not_reported" {
			t.Fatal("unpaired old result carried across a change of authorization")
		}
		send(wire.DiagnosticDisconnectReceived, at)
		row := f.managerItem()
		if row.Disconnect.Status != "review" || row.Lifecycle != "current" ||
			row.Disconnect.CheckID == nil || *row.Disconnect.CheckID != check || f.summary().Status != "review" {
			t.Fatalf("missing review after refresh denial: %+v", row.Disconnect)
		}
		f.record(wire.Reauthorized, 1, at.Add(3*time.Second))
		if f.managerItem().Disconnect.Status != "not_reported" || f.summary().Status == "review" {
			t.Fatal("review survived a later OAuth grant")
		}
	})

	t.Run("late_result_does_not_override_new_authorization", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		at := f.now.Add(-time.Hour)
		f.record(wire.Installed, 1, at)
		// Simulate receipt before the underlying OAuth event, then a reauth
		// with an identical timestamp and an old check completing later.
		check := uuid.New()
		event := wire.DiagnosticEvent{Version: 1, ID: uuid.New(), Account: strconv.FormatInt(f.amoAccount, 10),
			Installation: f.installation, Integration: f.integration, Generation: 1, AuthorizationSequence: 2,
			CheckID: &check, Kind: wire.DiagnosticDisconnectReview, OccurredAt: at, ReceivedAt: &at,
			Evidence: wire.Evidence{Source: "core_disconnect", ID: uuid.New()}}
		send := func(want error) {
			t.Helper()
			_, err := f.lifecycle.RecordDiagnostic(ctx, []byte(mustJSONString(t, event)))
			if !errors.Is(err, want) {
				t.Fatalf("diagnostic error %v, want %v", err, want)
			}
		}
		send(nil)
		if f.managerItem().Disconnect.Status == "review" {
			t.Fatal("future diagnostic applied early")
		}
		f.record(wire.Reauthorized, 1, at)
		if f.managerItem().Disconnect.Status != "review" {
			t.Fatal("pending diagnostic missing after OAuth")
		}
		event.ID = uuid.New()
		send(ErrEventConflict)
		check = uuid.New()
		event.AuthorizationSequence = 1
		event.OccurredAt = at.Add(time.Minute)
		event.Kind = wire.DiagnosticDisconnectAccessRetained
		send(nil)
		event.ID = uuid.New()
		event.AuthorizationSequence = 0
		check = uuid.New()
		send(nil)
		if f.managerItem().Disconnect.Status != "review" || f.summary().Status != "review" {
			t.Fatal("superseded result replaced current review")
		}
		f.record(wire.AuthorizationChanged, 1, at)
		event.ID = uuid.New()
		event.AuthorizationSequence = 2
		check = uuid.New()
		event.Kind = wire.DiagnosticDisconnectReview
		send(nil)
		if f.managerItem().Disconnect.Status == "review" || f.summary().Status == "review" {
			t.Fatal("late review crossed OAuth revision")
		}
	})

	t.Run("generation_without_confirmed_reinstall_is_not_counted", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		f.record(wire.Installed, 1, f.now.Add(-3*24*time.Hour))
		f.record(wire.Uninstalled, 1, f.now.Add(-2*24*time.Hour))
		_, err := owner.Exec(ctx, `INSERT INTO platform_lifecycle.episodes(id,installation_id,generation,opened_at,version,last_lifecycle_event)
			VALUES($1,$2,2,$3,1,'installed')`, uuid.New(), f.installation, f.now.Add(-time.Hour))
		mustManager(t, err)
		widget := f.summary()
		if widget.ReinstallCount != 0 || f.managerItem().ReinstallCount != 0 {
			t.Fatalf("mere generation counted as reinstall profile=%d manager=%d", widget.ReinstallCount, f.managerItem().ReinstallCount)
		}
		if cycle := cycleByGeneration(t, widget, 2); cycle.Reinstalled || cycle.Kind == "reinstalled" {
			t.Fatalf("mere generation marked reinstalled: %+v", cycle)
		}
	})

	t.Run("old_review_not_inherited_current_signal_still_visible", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		f.record(wire.Installed, 1, f.now.Add(-8*24*time.Hour))
		f.diagnostic(wire.DiagnosticDisconnectReview, 1, f.now.Add(-7*24*time.Hour))
		widget := f.summary()
		if widget.Status != "review" || widget.UsageState != "unconfirmed" || cycleByGeneration(t, widget, 1).Confirmed {
			t.Fatalf("current review not displayed: %+v", widget)
		}
		item := f.managerItem()
		if item.Disconnect.Status != "review" || item.Lifecycle != "current" {
			t.Fatalf("manager current review missing: %+v", item.Disconnect)
		}

		f.record(wire.Uninstalled, 1, f.now.Add(-6*24*time.Hour))
		widget = f.summary()
		if widget.Status != "removed" || cycleByGeneration(t, widget, 1).Kind != "removed" {
			t.Fatalf("confirmed removal not shown: status=%s cycles=%+v", widget.Status, widget.Cycles)
		}
		item = f.managerItem()
		if item.Lifecycle != "removed" || item.Disconnect.Status != "confirmed" {
			t.Fatalf("manager removal not confirmed: lifecycle=%s disconnect=%+v", item.Lifecycle, item.Disconnect)
		}

		f.record(wire.Reinstalled, 2, f.now.Add(-5*24*time.Hour))
		widget = f.summary()
		if widget.ReinstallCount != 1 || widget.Status == "review" || widget.UsageState == "unconfirmed" {
			t.Fatalf("old review inherited by active episode: count=%d status=%s usage=%s", widget.ReinstallCount, widget.Status, widget.UsageState)
		}
		if len(widget.Cycles) != 2 || cycleByGeneration(t, widget, 1).Kind != "removed" || !cycleByGeneration(t, widget, 2).Confirmed {
			t.Fatalf("history or active cycle wrong after reinstall: %+v", widget.Cycles)
		}
		item = f.managerItem()
		if item.Lifecycle != "current" || item.Disconnect.Status == "review" {
			t.Fatalf("manager inherited old review: lifecycle=%s disconnect=%+v", item.Lifecycle, item.Disconnect)
		}

		f.diagnostic(wire.DiagnosticDisconnectReview, 2, f.now.Add(-4*24*time.Hour))
		widget = f.summary()
		item = f.managerItem()
		if widget.Status != "review" || widget.UsageState != "unconfirmed" || cycleByGeneration(t, widget, 2).Confirmed ||
			item.Disconnect.Status != "review" {
			t.Fatalf("new current review not shown: status=%s usage=%s disconnect=%+v", widget.Status, widget.UsageState, item.Disconnect)
		}

		f.record(wire.Reauthorized, 2, f.now.Add(-3*24*time.Hour))
		widget = f.summary()
		item = f.managerItem()
		if widget.Status == "review" || widget.UsageState == "unconfirmed" || !cycleByGeneration(t, widget, 2).Confirmed ||
			item.Disconnect.Status == "review" {
			t.Fatalf("review from older authorization inherited: status=%s usage=%s disconnect=%+v", widget.Status, widget.UsageState, item.Disconnect)
		}
		var diagnosticRows int
		mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_lifecycle.diagnostics
			WHERE installation_id=$1`, f.installation).Scan(&diagnosticRows))
		if diagnosticRows != 2 {
			t.Fatalf("diagnostic history lost: %d", diagnosticRows)
		}

		f.diagnostic(wire.DiagnosticDisconnectReview, 2, f.now.Add(-2*24*time.Hour))
		widget = f.summary()
		if widget.Status != "review" || widget.UsageState != "unconfirmed" {
			t.Fatalf("unresolved current signal after reauth not shown: status=%s usage=%s", widget.Status, widget.UsageState)
		}
	})

	t.Run("usage_delivered_before_authorization", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		at := f.now.Add(-time.Hour).UTC()
		raw := []byte(mustJSONString(t, wire.UsageEvent{Generation: 1, AuthorizationSequence: 1, Version: 1, EventID: uuid.New(),
			Account: strconv.FormatInt(f.amoAccount, 10), Integration: f.integration, Installation: f.installation,
			Product: wire.UsageProductCompactFields, Feature: wire.FeatureCompactApplied, AppliedAt: at, ObservedAt: at, Source: "widget"}))
		if _, err := f.lifecycle.RecordUsage(ctx, raw); !errors.Is(err, errUsagePending) {
			t.Fatalf("want retry, got %v", err)
		}
		f.record(wire.Installed, 1, at)
		for range 2 {
			_, err := f.lifecycle.RecordUsage(ctx, raw)
			mustManager(t, err)
		}
		if f.summary().ActiveDays != 1 {
			t.Fatal("delayed usage missing")
		}
	})
	t.Run("same_date_new_installation_has_its_own_usage", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		today := f.now.Truncate(24 * time.Hour).Add(-24 * time.Hour)
		f.record(wire.Installed, 1, today)
		f.usage(today.Add(time.Hour))
		f.record(wire.Uninstalled, 1, today.Add(time.Hour*2))
		f.record(wire.Reinstalled, 2, today.Add(time.Hour*3))
		f.usage(today.Add(time.Hour * 4))
		widget := f.summary()
		if widget.ActiveDays != 1 || len(widget.Cycles) != 2 || widget.ReinstallCount != 1 || widget.Cycles[0].ActiveDays != 1 || widget.Cycles[1].ActiveDays != 1 {
			t.Fatalf("two installations on same day: %+v", widget)
		}
	})
	t.Run("active_days_exclude_previous_episode_and_deduplicate_day", func(t *testing.T) {
		f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
		day := func(offsetDays int, hour int) time.Time {
			base := f.now.AddDate(0, 0, -offsetDays)
			return time.Date(base.Year(), base.Month(), base.Day(), hour, 0, 0, 0, time.UTC)
		}
		f.record(wire.Installed, 1, day(7, 8))
		f.usage(day(7, 10))
		f.usage(day(6, 10))
		widget := f.summary()
		if cycle1 := cycleByGeneration(t, widget, 1); cycle1.ActiveDays != 2 || len(cycle1.UsageDates) != 2 || widget.ActiveDays != 2 {
			t.Fatalf("initial active days wrong: summary=%d cycle=%+v", widget.ActiveDays, cycle1)
		}

		f.record(wire.Uninstalled, 1, day(5, 8))
		f.record(wire.Reinstalled, 2, day(4, 8))
		widget = f.summary()
		if widget.ActiveDays != 0 || len(widget.UsageDates) != 0 || widget.LastUsedAt != nil {
			t.Fatalf("previous episode activity counted after return: active=%d dates=%v last=%v", widget.ActiveDays, widget.UsageDates, widget.LastUsedAt)
		}
		if cycle2 := cycleByGeneration(t, widget, 2); cycle2.ActiveDays != 0 || len(cycle2.UsageDates) != 0 {
			t.Fatalf("new cycle inherited old activity: %+v", cycle2)
		}

		f.usage(day(3, 10))
		widget = f.summary()
		if widget.ActiveDays != 1 || len(widget.UsageDates) != 1 {
			t.Fatalf("same day usage counted more than once: active=%d dates=%v", widget.ActiveDays, widget.UsageDates)
		}
		cycle1, cycle2 := cycleByGeneration(t, widget, 1), cycleByGeneration(t, widget, 2)
		if cycle1.ActiveDays != 2 || cycle2.ActiveDays != 1 || len(cycle2.UsageDates) != 1 {
			t.Fatalf("per-cycle active days wrong: cycle1=%+v cycle2=%+v", cycle1, cycle2)
		}
		for _, date := range cycle2.UsageDates {
			if date.Before(day(4, 8)) {
				t.Fatalf("cycle2 contains pre-return usage date %s", date)
			}
		}
		var uniqueDays int
		mustManager(t, owner.QueryRow(ctx, `SELECT count(DISTINCT (applied_at AT TIME ZONE 'UTC')::date)
			FROM platform_lifecycle.widget_usage_events WHERE account_id=$1`, f.accountID).Scan(&uniqueDays))
		if uniqueDays != 3 {
			t.Fatalf("aggregate unique usage days = %d, want 3", uniqueDays)
		}
	})
}

func TestConflictingLifecycleAliases(t *testing.T) {
	for _, query := range []string{"state=reinstalled&kind=install", "state=reauth_required&authorization=authorized"} {
		if _, _, err := parseInstallationFilters(query, time.UTC); !errors.Is(err, errManagerInput) {
			t.Fatalf("conflicting query accepted: %s", query)
		}
	}
}
