package productplatform

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

type sonaStep struct {
	At               time.Time
	Type, Origin, Op string
	Patch            map[string]any
	Reviewed         bool
	Grants           []string
	Expect           struct {
		HTTP      int
		Result    string
		ErrorCode string   `json:"error_code"`
		Absent    []string `json:"absent_headers"`
		State     map[string]any
	}
}

// Each subtest starts from a fresh pilot product and uses the same eight
// requests and RFC 7396 patches as the browser contract's acceptance suite.
func TestSonaAcceptance(t *testing.T) {
	var suite struct {
		Setup struct{ Origin string }
		Cases []struct {
			ID    string
			Steps []sonaStep
		}
	}
	read := func(name string, v any) {
		raw, err := os.ReadFile("../../api/testdata/sona/" + name + ".json")
		mustManager(t, err)
		mustManager(t, json.Unmarshal(raw, v))
	}
	read("acceptance", &suite)
	var fixtures []json.RawMessage
	read("examples", &fixtures)
	examples := map[string]json.RawMessage{}
	for _, raw := range fixtures {
		var event struct{ Type string }
		mustManager(t, json.Unmarshal(raw, &event))
		examples[event.Type] = raw
	}
	total := 0
	for _, tc := range suite.Cases {
		total += len(tc.Steps)
		t.Run(tc.ID, func(t *testing.T) {
			receiver, pool, manager, env := externalFixture(t)
			baseline := sonaProtectedRows(t, pool)
			ids := make(map[int]uuid.UUID)
			// The directory also applies the 24-hour TTL at SQL statement time.
			// Advance the simulated receipt clock if the fixtures have aged.
			// Keep original browser times and the interval between all steps.
			offset := max(time.Duration(0), time.Since(tc.Steps[0].At).Truncate(time.Second))
			for idx, step := range tc.Steps {
				t.Logf("step %d: %s%s", idx+1, step.Op, step.Type)
				now := step.At.Add(offset)
				receiver.now = func() time.Time { return now }
				switch step.Op {
				case "expire":
					mustManager(t, receiver.expire(t.Context(), now))
				case "review":
					sonaReviewStep(t, manager, env, pool, step)
				case "":
					sonaEventStep(t, receiver, suite.Setup.Origin, examples[step.Type], step)
				default:
					t.Fatalf("unhandled operation %q", step.Op)
				}
				actual, id := sonaCheckState(t, manager, env, pool, now)
				ids[idx+1] = id
				if n, ok := step.Expect.State["same_row_as"].(float64); ok {
					if id == uuid.Nil || int(n) > idx || ids[int(n)] != id {
						t.Fatalf("queue row differs from step %v", n)
					}
					delete(step.Expect.State, "same_row_as")
				}
				for k, want := range step.Expect.State {
					got, present := actual[k]
					if !present || !reflect.DeepEqual(got, want) {
						t.Errorf("step %d: mismatch in %s (present=%v)", idx+1, k, present)
					}
				}
				if !slices.Equal(baseline, sonaProtectedRows(t, pool)) {
					t.Fatalf("step %d changed trusted records, commercial state or outboxes", idx+1)
				}
			}
		})
	}
	if len(examples) != 8 || len(suite.Cases) != 13 || total != 45 {
		t.Fatalf("expected 8 examples, 13 scenarios and 45 steps, got %d/%d/%d", len(examples), len(suite.Cases), total)
	}
}

func sonaMerge(dst, patch map[string]any) {
	for k, v := range patch {
		if v == nil {
			delete(dst, k)
			continue
		}
		if nested, ok := v.(map[string]any); ok {
			child, _ := dst[k].(map[string]any)
			if child == nil {
				child = make(map[string]any)
			}
			sonaMerge(child, nested)
			dst[k] = child
		} else {
			dst[k] = v
		}
	}
}

func sonaEventStep(t *testing.T, receiver *ExternalReceiver, origin string, example json.RawMessage, step sonaStep) {
	t.Helper()
	var body map[string]any
	mustManager(t, json.Unmarshal(example, &body))
	sonaMerge(body, step.Patch)
	raw, err := json.Marshal(body)
	mustManager(t, err)
	if step.Origin != "" {
		origin = step.Origin
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, sona.InternalPath, bytes.NewReader(raw))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-ID", uuid.NewString())
	w := httptest.NewRecorder()
	receiver.ServeHTTP(w, r)
	if w.Code != step.Expect.HTTP {
		t.Fatalf("intake status %d, want %d", w.Code, step.Expect.HTTP)
	}
	for _, name := range step.Expect.Absent {
		if len(w.Header().Values(name)) > 0 {
			t.Errorf("unexpected response header %s", name)
		}
	}
	var got map[string]any
	mustManager(t, json.Unmarshal(w.Body.Bytes(), &got))
	if w.Code == http.StatusAccepted {
		if len(got) != 2 || got["event_id"] != body["event_id"] || got["result"] != step.Expect.Result {
			t.Fatalf("invalid receipt, want %s", step.Expect.Result)
		}
	} else if code := step.Expect.ErrorCode; code != "" {
		issue, _ := got["error"].(map[string]any)
		if issue["code"] != code {
			t.Errorf("expected error code %s", code)
		}
	}
}

func sonaReviewStep(t *testing.T, m managerHTTP, env managerEnvelope, db *pgxpool.Pool, step sonaStep) {
	t.Helper()
	var id uuid.UUID
	var version int64
	mustManager(t, db.QueryRow(t.Context(), `SELECT installation_id,version FROM platform_external.directory WHERE product_id=$1`, m.options.External.Product).Scan(&id, &version))
	env.Actor.Grants = map[string]bool{}
	for _, grant := range step.Grants {
		env.Actor.Grants[grant] = true
	}
	env.Command = uuid.New()
	path := managerPath + "external-installations/" + id.String() + "/review"
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, path, strings.NewReader(`{"reviewed":`+strconv.FormatBool(step.Reviewed)+`}`))
	r.SetPathValue("id", id.String())
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("If-Match", strconv.Quote(strconv.FormatInt(version, 10)))
	r.Header.Set("Idempotency-Key", uuid.NewString())
	w := httptest.NewRecorder()
	m.reviewExternal(w, r, env)
	if w.Code != step.Expect.HTTP {
		t.Fatalf("review status %d, want %d", w.Code, step.Expect.HTTP)
	}
	if w.Code == http.StatusOK {
		var row externalInstallation
		mustManager(t, json.Unmarshal(w.Body.Bytes(), &row))
		if row.ID != id || row.Review.Reviewed != step.Reviewed || row.Version <= version || w.Header().Get("ETag") != strconv.Quote(strconv.FormatInt(row.Version, 10)) {
			t.Fatal("review did not return the updated row and its ETag")
		}
	}
}

func sonaProtectedRows(t *testing.T, pool *pgxpool.Pool) []int64 {
	t.Helper()
	var counts []int64
	mustManager(t, pool.QueryRow(t.Context(), `SELECT ARRAY[
	 (SELECT count(*) FROM platform_lifecycle.accounts), (SELECT count(*) FROM platform_lifecycle.episodes),
	 (SELECT count(*) FROM platform_lifecycle.account_products), (SELECT count(*) FROM platform_lifecycle.terms),
	 (SELECT count(*) FROM platform_lifecycle.widget_usage_events), (SELECT count(*) FROM platform_manager.installation_contacts),
	 (SELECT count(*) FROM platform_manager.installation_deals), (SELECT count(*) FROM platform_manager.account_subscription_revisions),
	 (SELECT count(*) FROM platform_manager.sales_offers), (SELECT count(*) FROM platform_manager.account_tariff_fields),
	 (SELECT count(*) FROM platform_manager.account_profiles), (SELECT count(*) FROM platform_manager.partner_profile_assignments),
	 (SELECT count(*) FROM platform_manager.account_event_outbox), (SELECT count(*) FROM platform_manager.event_outbox),
	 (SELECT count(*) FROM platform_jobs.jobs), (SELECT count(*) FROM platform_external.directory WHERE link_state='verified')
	]`).Scan(&counts))
	return counts
}

func sonaCheckState(t *testing.T, m managerHTTP, env managerEnvelope, db *pgxpool.Pool, now time.Time) (map[string]any, uuid.UUID) {
	t.Helper()
	var id uuid.UUID
	var rows, clients, newInstalls int
	var retained bool
	mustManager(t, db.QueryRow(t.Context(), `SELECT count(*),count(installed_at),count(*) FILTER(WHERE mode='new'),
	COALESCE((array_agg(installation_id))[1],'00000000-0000-0000-0000-000000000000'::uuid),
	EXISTS(SELECT FROM platform_external.attempts WHERE installed_at IS NULL AND (phone IS NOT NULL OR name IS NOT NULL))
	FROM platform_external.directory WHERE product_id=$1`, m.options.External.Product).Scan(&rows, &clients, &newInstalls, &id, &retained))
	metrics, err := m.metricPeriod(t.Context(), m.options.External.Product, now.Add(-48*time.Hour), now.Add(time.Minute))
	mustManager(t, err)
	if metrics.Activated != clients || metrics.New != newInstalls {
		t.Fatal("reported metrics disagree with the external queue")
	}
	state := map[string]any{
		"row_count": rows, "external_clients": clients, "activated_reported": metrics.Activated,
		"new_installations": metrics.New, "pending_contact_retained": retained, "contact": false,
	}
	if rows > 1 {
		t.Fatal("duplicate queue row")
	}
	if rows == 1 {
		get := func(resource string, id uuid.UUID, suffix string, want int, v any) {
			t.Helper()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, managerPath+resource+"/"+id.String()+suffix, nil)
			r.SetPathValue("id", id.String())
			w := httptest.NewRecorder()
			m.readExternal(w, r, env)
			if w.Code != want {
				t.Fatalf("%s%s returned %d, want %d", resource, suffix, w.Code, want)
			}
			if v != nil {
				mustManager(t, json.Unmarshal(w.Body.Bytes(), v))
			}
		}
		var detail externalDetails
		get("external-installations", id, "", 200, &detail)
		item := detail.Installation
		if item.ID != id || item.Source != "widget_browser" || item.Trust != "unverified" || item.Account != nil || item.ProductCode != sona.ProductCode {
			t.Fatal("wrong external identity or trust")
		}
		state["status"], state["trust"], state["line"] = item.Status, item.Trust, item.ProductLine
		state["reviewed"], state["account_name"], state["timezone"] = item.Review.Reviewed, item.Name, item.Zone
		if item.Contact != nil {
			state["contact"], state["contact_name"], state["contact_phone"] = true, item.Contact.Name, item.Contact.Phone
		}
		if item.Installed == nil {
			get("external-accounts", item.ExternalAccount, "", 404, nil)
		} else {
			var card externalDetails
			get("external-accounts", item.ExternalAccount, "", 200, &card)
			if card.Installation.ID != id || card.Installation.Review.Reviewed != item.Review.Reviewed {
				t.Fatal("client and queue disagree")
			}
			for k, v := range card.License {
				state[k] = v
			}
			for _, key := range []string{"users", "widgets"} {
				c := card.Components[key]
				if c == nil {
					t.Fatalf("missing %s observation", key)
				}
				state["last_full_"+key+"_at"] = c.Observed
				state[key+"_partial"] = c.Partial != nil
				state[key+"_error"] = c.Error
				if c.Error != nil && c.Observed != nil && c.State != "stale" {
					t.Fatal("failure replaced a successful snapshot")
				}
			}
			state["last_full_users_total"], state["last_full_users_active"] = card.UsersTotal, card.UsersActive
			if card.UsersActive != nil {
				var users externalPage
				get("external-accounts", item.ExternalAccount, "/users?filter=active", 200, &users)
				if users.Total != *card.UsersActive {
					t.Fatal("filtered user count mismatch")
				}
			}
			if card.WidgetsActive != nil {
				var page struct{ Items []struct{ Code string } }
				get("external-accounts", item.ExternalAccount, "/widgets", 200, &page)
				codes := []string{}
				for _, w := range page.Items {
					codes = append(codes, w.Code)
				}
				slices.Sort(codes)
				state["last_full_installed_codes"] = codes
				get("external-accounts", item.ExternalAccount, "/widgets?exclude_ours=true", 200, &page)
				if len(page.Items) != *card.WidgetsActive {
					t.Fatal("third-party widget count mismatch")
				}
				for _, w := range page.Items {
					if w.Code == sona.ProductCode {
						t.Fatal("own widget counted twice")
					}
				}
			}
			var days []string
			mustManager(t, db.QueryRow(t.Context(), `SELECT ARRAY(SELECT to_char(day,'YYYY-MM-DD') FROM platform_external.usage_days WHERE external_id=$1 AND attempt_id IS NULL ORDER BY day)`, item.ExternalAccount).Scan(&days))
			state["usage_days_utc"] = days
		}
	}
	// Decode both sides in the fixture's JSON representation.
	normalized, err := json.Marshal(state)
	mustManager(t, err)
	var actual map[string]any
	mustManager(t, json.Unmarshal(normalized, &actual))
	return actual, id
}
