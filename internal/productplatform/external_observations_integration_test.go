package productplatform

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

func TestSonaObservations(t *testing.T) {
	h, pool, m, env := externalFixture(t)
	ctx := t.Context()
	raw, err := os.ReadFile("../../api/testdata/sona/examples.json")
	mustManager(t, err)
	var examples []sona.Event
	mustManager(t, json.Unmarshal(raw, &examples))
	now := time.Now().UTC().Add(-time.Minute)
	send := func(e sona.Event, dt int, want string) {
		e.ObservedAt = now.Add(time.Duration(dt) * time.Second)
		e.EventID = uuid.New()
		receipt, err := h.record(ctx, e, now.Add(30*time.Second))
		if err != nil || receipt.Result != want {
			t.Fatalf("%s: got %s (%v), want %s", e.Type, receipt.Result, err, want)
		}
	}
	send(examples[0], 0, "accepted")
	send(examples[1], 1, "accepted")
	send(examples[4], 2, "accepted")
	license := examples[4]
	license.Data = json.RawMessage(`{"pay_type":"paid","tariff_id":333}`)
	send(license, 5, "accepted")
	license.Data = json.RawMessage(`{"tariffName":"Базовый","tariff_id":122,"pay_type":"trial","trial_end":1799107200}`)
	send(license, 3, "accepted")
	license.Data = json.RawMessage(`{"pay_type":"trial"}`)
	send(license, 6, "accepted")
	license.Data = json.RawMessage(`{"trial_end":1799107200}`)
	send(license, 4, "stale")
	send(examples[7], 7, "accepted")
	send(examples[3], 8, "accepted")
	other := examples[1]
	// All receipts have the same server timestamp. Both later attempts sort
	// before the original UUID and must leave its contact and version intact.
	other.AttemptID = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	send(other, 9, "accepted")
	click := examples[0]
	click.AttemptID = other.AttemptID
	click.Data = json.RawMessage(`{"name":"Другой сотрудник","phone":"+70000000001"}`)
	send(click, 10, "accepted")
	other.AttemptID = uuid.MustParse("22222222-2222-4222-8222-222222222222")
	click.AttemptID = other.AttemptID
	send(click, 11, "accepted")
	send(other, 12, "accepted")
	bad := examples[0]
	bad.EventID = uuid.New()
	bad.AmoUserID = "9999"
	if _, err = h.record(ctx, bad, now); !errors.Is(err, sona.ErrInvalidEvent) {
		t.Fatal("mismatched user accepted")
	}
	page, err := m.directorySnapshot(ctx, env.Actor, directoryQuery{accounts: &accountFilters{Limit: 25}, limit: 25})
	mustManager(t, err)
	if len(page.Items) != 1 {
		t.Fatal("no account")
	}
	row := managerJSON[externalInstallation](t, page.Items[0])
	if row.Contact == nil || row.Contact.Phone != "+70000000000" {
		t.Fatal("another attempt replaced the selected contact")
	}
	if row.Version != 2 {
		t.Fatalf("unexpected review version after later attempts: %d", row.Version)
	}
	tx, err := h.pool.Begin(ctx)
	mustManager(t, err)
	details, err := m.details(ctx, tx, row)
	mustManager(t, tx.Rollback(ctx))
	mustManager(t, err)
	if string(details.License["tariff_id"]) != "333" || string(details.License["tariffName"]) != `"Базовый"` || details.License["trial_end"] != nil || details.Components["users"].Error != nil {
		t.Fatal("independent observations or error recovery incorrect")
	}
	_, err = pool.Exec(ctx, "INSERT INTO platform_external.suppressed(product_id,amo_account_id) VALUES($1,12345678)", h.options.Product)
	mustManager(t, err)
	if _, err = h.record(ctx, examples[0], now); !errors.Is(err, sona.ErrForbidden) {
		t.Fatal("suppression bypassed")
	}
	_, err = pool.Exec(ctx, "REVOKE SELECT ON platform_external.directory FROM platform_jobs")
	mustManager(t, err)
	defer func() {
		_, err := pool.Exec(ctx, "GRANT SELECT ON platform_external.directory TO platform_jobs")
		mustManager(t, err)
	}()
	req := httptest.NewRequest("GET", managerPath+"widget-directory/installations", nil)
	rec := httptest.NewRecorder()
	m.externalDirectory(rec, req, env)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"external_available":false`) {
		t.Fatal("missing fallback to Core")
	}
}
