package productplatform

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sk1fy/amocrm-pro/internal/companycrm"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/queue"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
)

func TestPlatformCompanyObservationDeduplication(t *testing.T) {
	requireCompanyProcess(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_OWNER_DSN"), storage.Owner, 2)
	mustManager(t, err)
	defer owner.Close()
	jobs, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_JOBS_DSN"), storage.Jobs, 2)
	mustManager(t, err)
	defer jobs.Close()
	for _, part := range []companyComponent{companyClients, companyMetadata} {
		t.Run(string(part), func(t *testing.T) {
			_, err := owner.Exec(ctx, `TRUNCATE platform_company.source_scopes CASCADE`)
			mustManager(t, err)
			var active companyActivation
			mustManager(t, jobs.QueryRow(ctx, `SELECT scope_id,epoch FROM platform_company.register_source(12,'dedup')`).Scan(&active.Scope, &active.Epoch))
			newJob := func() uuid.UUID {
				t.Helper()
				id := uuid.New()
				_, err := owner.Exec(ctx, `INSERT INTO platform_jobs.jobs(id,kind,payload) VALUES($1,$2,'{}')`, id, companyRefreshKind(active))
				mustManager(t, err)
				_, err = owner.Exec(ctx, `UPDATE platform_company.source_components SET current_job_id=$3 WHERE scope_id=$1 AND component=$2`, active.Scope, part, id)
				mustManager(t, err)
				return id
			}
			publish := func(o companyObservation) queue.Outcome {
				t.Helper()
				id := newJob()
				tx, err := jobs.Begin(ctx)
				mustManager(t, err)
				defer func() { _ = tx.Rollback(ctx) }()
				out, err := publishCompanyObservation(ctx, tx, companyJobPayload{active, part}, id, o)
				mustManager(t, err)
				mustManager(t, tx.Commit(ctx))
				return out
			}
			read := func(pin *uuid.UUID) companyProjection {
				t.Helper()
				tx, err := jobs.Begin(ctx)
				mustManager(t, err)
				defer func() { _ = tx.Rollback(ctx) }()
				p, err := readCompanyProjection(ctx, tx, part, pin)
				mustManager(t, err)
				return p
			}
			counts := func() map[string]int {
				t.Helper()
				result := map[string]int{}
				for _, table := range []string{"generations", "company_identities", "company_rows", "company_account_claims", "contact_rows", "contact_company_links", "workflow_pipelines", "workflow_stages"} {
					var n int
					mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_company.`+table).Scan(&n))
					result[table] = n
				}
				return result
			}
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-12 * time.Minute)
			until := at.Add(time.Minute)
			o := companyObservation{source: companycrm.Source{AccountID: 12, BindingRevision: "dedup", Complete: true, State: "fresh", ObservedAt: &at, FreshUntil: &until}}
			if part == companyClients {
				o.clients = &companycrm.Clients{Companies: []companycrm.Client{{CompanyID: 11, Name: "Company", AccountIDs: []int64{1, 2}, Resolution: "multiple"}}, Contacts: []companycrm.Contact{{ID: 33, Name: "Contact", CompanyIDs: []int64{11, 99}}}}
			} else {
				pipeline := amocrm.CompanyCRMPipeline{ID: 100, AccountID: 12, Name: "Sales"}
				pipeline.Embedded.Statuses = []amocrm.CompanyCRMStage{{ID: 101, AccountID: 12, PipelineID: 100, Name: "New"}}
				employees := []companycrm.WorkflowEmployee{{ID: "42", Name: "Owner"}}
				o.metadata = &companycrm.WorkflowMetadata{RequiredFieldsState: "unknown", Employees: &employees, Pipelines: []amocrm.CompanyCRMPipeline{pipeline}}
			}
			if out := publish(o); out.FailureCode != "" {
				t.Fatal(out)
			}
			initial := read(nil)
			if initial.generation == nil || initial.source.State != "stale" {
				t.Fatal(initial)
			}
			before := counts()
			var immutableBefore, immutableAfter []byte
			mustManager(t, owner.QueryRow(ctx, `SELECT to_jsonb(g) FROM platform_company.generations g WHERE id=$1`, initial.generation).Scan(&immutableBefore))
			for i := 0; i < 3; i++ {
				at = at.Add(time.Minute * 4)
				until = at.Add(5 * time.Minute)
				if out := publish(o); out.FailureCode != "" {
					t.Fatal(out)
				}
			}
			assertCurrent := func(state string) {
				t.Helper()
				for _, pin := range []*uuid.UUID{nil, initial.generation} {
					p := read(pin)
					if p.generation == nil || *p.generation != *initial.generation || !p.source.ObservedAt.Equal(at) || !p.source.FreshUntil.Equal(until) || p.source.State != state || !p.source.Complete {
						t.Fatalf("latest confirmation missing: %+v", p.source)
					}
				}
				if got := counts(); !reflect.DeepEqual(got, before) {
					t.Fatalf("unchanged content copied: before=%v after=%v", before, got)
				}
			}
			assertCurrent("fresh")
			mustManager(t, owner.QueryRow(ctx, `SELECT to_jsonb(g) FROM platform_company.generations g WHERE id=$1`, initial.generation).Scan(&immutableAfter))
			if string(immutableBefore) != string(immutableAfter) {
				t.Fatal("dedup mutated immutable generation")
			}
			// Same-time replay retains the attempt overlay but cannot extend freshness.
			extended := until.Add(time.Hour)
			o.source.FreshUntil, o.source.State = &extended, "stale"
			publish(o)
			assertCurrent("stale")
			o.source.FreshUntil, o.source.State = &until, "fresh"
			publish(o)
			assertCurrent("fresh")
			// The latest watermark has no generations row. It still fences divergent
			// payloads, including a timestamp carrying sub-microsecond precision.
			changed := o
			if part == companyClients {
				raw, err := json.Marshal(o.clients)
				mustManager(t, err)
				changed.clients = nil
				mustManager(t, json.Unmarshal(raw, &changed.clients))
				changed.clients.Companies[0].Name = "Changed"
			} else {
				raw, err := json.Marshal(o.metadata)
				mustManager(t, err)
				changed.metadata = nil
				mustManager(t, json.Unmarshal(raw, &changed.metadata))
				changed.metadata.Pipelines[0].Name = "Changed"
			}
			legacy := changed
			legacyAt := at.Add(-time.Second)
			legacy.source.ObservedAt = &legacyAt
			legacyJob := newJob()
			legacyTx, err := jobs.Begin(ctx)
			mustManager(t, err)
			_, err = publishCompanyObservationV35(ctx, legacyTx, companyJobPayload{active, part}, legacyJob, legacy)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "40001" {
				t.Fatalf("old worker bypassed dedup watermark: %v", err)
			}
			mustManager(t, legacyTx.Rollback(ctx))
			assertCurrent("fresh")

			nanos := at.Add(123 * time.Nanosecond)
			changed.source.ObservedAt = &nanos
			if out := publish(changed); out.FailureCode != "source_inconsistent" {
				t.Fatalf("divergent same-time data accepted: %+v", out)
			}
			assertCurrent("error")
			older := at.Add(-time.Second)
			changed.source.ObservedAt = &older
			publish(changed)
			assertCurrent("error")
			for _, code := range []string{"source_unavailable", "source_incomplete", "source_invalid", "source_rate_limited"} {
				publish(companyObservation{code: code})
				assertCurrent("error")
			}
			publish(companyObservation{source: companycrm.Source{State: "disabled"}, code: "source_incomplete"})
			assertCurrent("disabled")
			at = at.Add(time.Second)
			until = at.Add(5 * time.Minute)
			publish(o)
			assertCurrent("fresh")
			// A later content change gets a new generation; historical pins retain
			// their immutable publication metadata, including the original expiry.
			changed.source.ObservedAt, changed.source.FreshUntil = &at, &until
			at = at.Add(time.Second)
			publish(changed)
			current := read(nil)
			if *current.generation == *initial.generation || counts()["generations"] != 2 {
				t.Fatal("changed content did not create a generation")
			}
			old := read(initial.generation)
			if !old.source.ObservedAt.Equal(*initial.source.ObservedAt) || !old.source.FreshUntil.Equal(*initial.source.FreshUntil) || old.source.State != "stale" {
				t.Fatalf("historical pin mutated: %+v", old.source)
			}
			// Preserve the existing JSON hash contract, including array order,
			// employee changes, and nil versus explicitly empty collections.
			var mutations []func()
			if part == companyClients {
				mutations = []func(){
					func() { changed.clients.Contacts[0].Name = "Renamed contact" },
					func() { changed.clients.Companies[0].AccountIDs = []int64{2, 1} },
					func() {
						changed.clients = &companycrm.Clients{Companies: []companycrm.Client{}, Contacts: []companycrm.Contact{}}
					},
					func() { changed.clients = &companycrm.Clients{} },
				}
			} else {
				mutations = []func(){
					func() { (*changed.metadata.Employees)[0].Name = "Renamed employee" },
					func() { empty := []companycrm.WorkflowEmployee{}; changed.metadata.Employees = &empty },
					func() { changed.metadata.Employees = nil },
					func() { changed.metadata.LeadFields = []amocrm.CompanyCRMField{} },
					func() { changed.metadata.Pipelines = []amocrm.CompanyCRMPipeline{} },
				}
			}
			for _, mutate := range mutations {
				mutate()
				at = at.Add(time.Second)
				if out := publish(changed); out.FailureCode != "" {
					t.Fatal(out)
				}
				next := read(nil)
				if *next.generation == *current.generation {
					t.Fatal("content hash contract changed")
				}
				current = next
				at = at.Add(time.Second)
				publish(changed)
				if repeat := read(nil); *repeat.generation != *current.generation {
					t.Fatal("unchanged variant copied")
				}
			}
			// A valid newer v35 publication remains compatible. Its new pointer
			// leaves the confirmation marker behind, so reads use its own metadata.
			if part == companyClients {
				changed.clients = &companycrm.Clients{Companies: []companycrm.Client{}, Contacts: []companycrm.Contact{}}
			} else {
				changed.metadata.Pipelines = nil
			}
			at = at.Add(time.Second)
			legacyJob = newJob()
			legacyTx, err = jobs.Begin(ctx)
			mustManager(t, err)
			out, err := publishCompanyObservationV35(ctx, legacyTx, companyJobPayload{active, part}, legacyJob, changed)
			mustManager(t, err)
			mustManager(t, legacyTx.Commit(ctx))
			if out.FailureCode != "" {
				t.Fatal(out)
			}
			fallback := read(nil)
			if !fallback.source.ObservedAt.Equal(at) || !fallback.source.FreshUntil.Equal(until) || *fallback.generation == *current.generation {
				t.Fatalf("old writer used another generation's observation: %+v", fallback.source)
			}
			var rebound, aba companyActivation
			mustManager(t, owner.QueryRow(ctx, `SELECT scope_id,epoch FROM platform_company.activate_source($1,$2,13,'other',$3)`, active.Scope, active.Epoch, uuid.New()).Scan(&rebound.Scope, &rebound.Epoch))
			mustManager(t, owner.QueryRow(ctx, `SELECT scope_id,epoch FROM platform_company.activate_source($1,$2,12,'dedup',$3)`, rebound.Scope, rebound.Epoch, uuid.New()).Scan(&aba.Scope, &aba.Epoch))
			var retained int
			mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_company.source_components WHERE scope_id=$1 AND num_nonnulls(current_generation,current_job_id,latest_generation,latest_observed_at,latest_fresh_until,latest_source_state)>0`, aba.Scope).Scan(&retained))
			if retained != 0 || read(nil).source.Complete {
				t.Fatal("ABA activation retained old current observation")
			}
			if out := publish(o); out.FailureCode != "source_scope_changed" {
				t.Fatal("obsolete epoch published after rebind", out)
			}
		})
	}
}

func TestPlatformCompanyObservationMigration(t *testing.T) {
	requireCompanyProcess(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_OWNER_DSN"), storage.Owner, 1)
	mustManager(t, err)
	defer owner.Close()
	_, err = owner.Exec(ctx, `TRUNCATE platform_company.source_scopes CASCADE`)
	mustManager(t, err)
	_, err = owner.Exec(ctx, `SELECT platform_company.register_source(12,'migration')`)
	mustManager(t, err)
	for _, direction := range []string{"down", "up"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "migrations-platform", "000036_company_observation_freshness."+direction+".sql"))
		mustManager(t, err)
		_, err = owner.Exec(ctx, string(raw))
		mustManager(t, err)
		if direction == "down" {
			// A v35 worker writes a generation while the new observation columns
			// do not exist. Applying v36 must recover its successful observation.
			_, err = owner.Exec(ctx, `INSERT INTO platform_company.generations(id,scope_id,component,observed_at,fresh_until,source_state,content_hash)
 SELECT gen_random_uuid(),scope_id,'clients',statement_timestamp(),statement_timestamp()+interval '5 minutes','fresh',decode(repeat('ab',32),'hex') FROM platform_company.source_control;
 UPDATE platform_company.source_components c SET current_generation=g.id FROM platform_company.generations g WHERE c.scope_id=g.scope_id AND c.component=g.component`)
			mustManager(t, err)
		}
	}
	var backfilled bool
	mustManager(t, owner.QueryRow(ctx, `SELECT c.latest_generation=g.id AND c.latest_observed_at=g.observed_at AND c.latest_fresh_until=g.fresh_until AND c.latest_source_state=g.source_state FROM platform_company.source_components c JOIN platform_company.generations g ON g.id=c.current_generation`).Scan(&backfilled))
	if !backfilled {
		t.Fatal("legacy observation not backfilled")
	}
	jobs, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_JOBS_DSN"), storage.Jobs, 1)
	mustManager(t, err)
	defer jobs.Close()
	var allowed bool
	mustManager(t, jobs.QueryRow(ctx, `SELECT bool_and(has_column_privilege('platform_company.source_components',field,'UPDATE')) FROM unnest(ARRAY['latest_generation','latest_observed_at','latest_fresh_until','latest_source_state']) field`).Scan(&allowed))
	if !allowed {
		t.Fatal("observation column grants missing")
	}
	for _, query := range []string{`UPDATE platform_company.source_components SET component='clients' WHERE false`, `UPDATE platform_company.generations SET fresh_until=statement_timestamp() WHERE false`} {
		if _, err = jobs.Exec(ctx, query); err == nil {
			t.Fatal("runtime obtained broader update permissions", query)
		}
	}
	// The empty component is also compatible with the migrated schema.
	tx, err := jobs.Begin(ctx)
	mustManager(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	p, err := readCompanyProjection(ctx, tx, companyMetadata, nil)
	mustManager(t, err)
	if p.source.State != "disabled" || p.source.Complete {
		t.Fatal(p)
	}
}
