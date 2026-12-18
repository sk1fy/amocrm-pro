package productplatform

import (
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
)

func TestDynamicTrialStartsAtActivation(t *testing.T) {
	if os.Getenv("PLATFORM_TEST_OWNER_DSN") == "" || os.Getenv("PLATFORM_TEST_JOBS_DSN") == "" {
		t.Skip("requires a disposable migrated Platform database")
	}
	ctx := t.Context()
	owner, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_OWNER_DSN"), storage.Owner, 2)
	mustManager(t, err)
	defer owner.Close()
	jobs, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_JOBS_DSN"), storage.Jobs, 2)
	mustManager(t, err)
	defer jobs.Close()
	pilot := managerPilot{ctx: ctx, owner: owner}
	pilot.fixture(t)
	_, err = owner.Exec(ctx, `
		UPDATE platform_lifecycle.initial_term_policies SET rule='top_90d' WHERE rule='pro_7d';
		INSERT INTO platform_lifecycle.verified_trial_policies SELECT product_id,version,rule,evidence FROM platform_lifecycle.initial_term_policies;
		INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule,source_version,evidence)
		SELECT product_id,version,rule,version,evidence FROM platform_lifecycle.initial_term_policies;
		UPDATE platform_lifecycle.products SET code='rkrs_dynamic_fields',line='TOP',catalog_version=1,
		catalog_policy_version=1,availability='active',links='[]' WHERE code='pilot-review'`)
	mustManager(t, err)
	promo := normalizedPromo("TRIAL-" + uuid.NewString()[:8])
	_, err = owner.Exec(ctx, `WITH partner AS (
			INSERT INTO platform_manager.partner_plans(partner_id,revision,pro_until,phones,partner_name)
			VALUES(gen_random_uuid(),now(),now()+interval '1 day',ARRAY['+79991234567'],'Partner example') RETURNING partner_id)
		INSERT INTO platform_manager.partner_promos(code,partner_id) SELECT $1,partner_id FROM partner`, promo)
	mustManager(t, err)
	store := NewLifecycleStore(jobs)
	for index, scenario := range []string{"first", "reinstalled before activation", "expired", "paid", "promo", "disabled at activation"} {
		t.Run(scenario, func(t *testing.T) {
			account := int64(544100 + index)
			scope := wire.ActivationScope{Installation: uuid.New(), Integration: pilot.integration, Account: account}
			contact := wire.ActivationContact{UserID: 10, Name: "Example", Phone: "+79001234567", Consent: wire.ContactConsent}
			record := func(kind wire.Kind, at time.Time) uuid.UUID {
				t.Helper()
				source := "core_oauth"
				if kind == wire.Uninstalled {
					source = "core_uninstall"
				} else if kind != wire.Reauthorized {
					scope.Generation++
				}
				scope.AuthorizationSequence++
				event := wire.Event{ID: uuid.New(), Version: 1, Kind: kind, Installation: scope.Installation, Integration: scope.Integration,
					Account: strconv.FormatInt(account, 10), Sequence: scope.AuthorizationSequence, Generation: scope.Generation,
					OccurredAt: at, Evidence: wire.Evidence{ID: uuid.New(), Source: source}}
				_, err := store.Record(ctx, []byte(mustJSONString(t, event)))
				mustManager(t, err)
				return event.ID
			}
			activate := func() error {
				_, err := store.storeActivation(ctx, wire.ActivationRequest{Scope: scope, Contact: &contact})
				return err
			}
			noTerm := func() {
				t.Helper()
				var n int
				mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_lifecycle.terms
					JOIN platform_lifecycle.account_products USING(account_id,product_id) WHERE installation_id=$1`, scope.Installation).Scan(&n))
				if n != 0 {
					t.Fatalf("unexpected terms: %d", n)
				}
			}
			start := time.Now().UTC().AddDate(0, 0, -120).Truncate(time.Microsecond)
			opening := record(wire.Installed, start)
			_, err := store.storeActivation(ctx, wire.ActivationRequest{Scope: scope})
			mustManager(t, err)
			noTerm()
			if scenario == "reinstalled before activation" {
				record(wire.Uninstalled, start.Add(time.Hour))
				opening = record(wire.Reinstalled, start.Add(2*time.Hour))
			}
			if scenario == "disabled at activation" {
				_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule)
					VALUES($1,2,'none')`, pilot.product)
				mustManager(t, err)
				setPolicy := func(version int64) {
					t.Helper()
					tx, err := owner.Begin(ctx)
					mustManager(t, err)
					defer tx.Rollback(ctx)
					_, err = tx.Exec(ctx, `UPDATE platform_lifecycle.products SET catalog_policy_version=$2,
						catalog_version=catalog_version+1 WHERE id=$1`, pilot.product, version)
					mustManager(t, err)
					_, err = tx.Exec(ctx, `SELECT platform_manager.apply_catalog_policy($1,$2)`, pilot.product, version)
					mustManager(t, err)
					mustManager(t, tx.Commit(ctx))
				}
				setPolicy(2)
				mustManager(t, activate())
				noTerm()
				setPolicy(1)
				record(wire.Uninstalled, time.Now().UTC())
				record(wire.Reinstalled, time.Now().UTC())
				mustManager(t, activate())
				noTerm()
				return
			}
			if scenario == "expired" || scenario == "paid" {
				source, until := "own_trial", start.AddDate(0, 0, 90)
				if scenario == "paid" {
					source, until = "own_paid", start.AddDate(1, 0, 0)
				}
				_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.terms(account_id,product_id,source,valid_until)
				SELECT account_id,product_id,$2,$3 FROM platform_lifecycle.account_products WHERE installation_id=$1`, scope.Installation, source, until)
				mustManager(t, err)
				mustManager(t, activate())
				var unchanged bool
				mustManager(t, owner.QueryRow(ctx, `SELECT source=$2 AND valid_until=$3 AND entitlement_version=1
				FROM platform_lifecycle.terms JOIN platform_lifecycle.account_products USING(account_id,product_id)
				WHERE installation_id=$1`, scope.Installation, source, until).Scan(&unchanged))
				if !unchanged {
					t.Fatal("activation overwrote existing grant")
				}
				return
			}
			contact.Promo = "UNKNOWN-1"
			if err := activate(); !errors.Is(err, errInvalidPromo) {
				t.Fatalf("invalid promo: %v", err)
			}
			noTerm()
			contact.Promo = ""
			if scenario == "promo" {
				contact.Promo = promo
			}
			firstGen := scope.Generation
			record(wire.Reauthorized, start.Add(3*time.Hour))
			errs := make(chan error, 2)
			for range 2 {
				go func() { errs <- activate() }()
			}
			mustManager(t, <-errs)
			mustManager(t, <-errs)
			check := func() {
				t.Helper()
				var ok bool
				mustManager(t, owner.QueryRow(ctx, `SELECT t.grant_event_id=$3 AND t.granted_at=c.activated_at
					AND t.source='own_trial' AND t.policy_rule='top_90d' AND t.policy_version=1
					AND t.entitlement_version=CASE WHEN $4 THEN 3 ELSE 2 END
					AND t.valid_until=c.activated_at + interval '2160 hours' + CASE WHEN $4 THEN interval '1 month' ELSE interval '0' END
					FROM platform_lifecycle.terms t JOIN platform_lifecycle.account_products USING(account_id,product_id)
					JOIN platform_lifecycle.episodes e USING(installation_id)
					JOIN platform_manager.installation_contacts c ON c.episode_id=e.id
					WHERE e.installation_id=$1 AND e.generation=$2`, scope.Installation, firstGen, opening, scenario == "promo").Scan(&ok))
				if !ok {
					t.Fatal("trial did not preserve activation deadline or provenance")
				}
			}
			check()
			record(wire.Uninstalled, time.Now().UTC())
			record(wire.Reinstalled, time.Now().UTC())
			contact.UserID, contact.Name, contact.Phone, contact.Promo = 20, "Changed", "+79000000000", ""
			mustManager(t, activate())
			check()
		})
	}
}
