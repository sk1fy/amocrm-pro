package productplatform

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

func TestSonaDirectory(t *testing.T) {
	certs := os.Getenv("PLATFORM_TEST_CERTS_DIR")
	if certs == "" {
		t.Skip("requires ephemeral Platform test identities")
	}
	receiver, owner, m, env := externalFixture(t)
	server := httptest.NewUnstartedServer(PrivateHandler(nil, ManagerHandler(receiver.pool, m.options, false), receiver))
	platform := filepath.Join(certs, "platform")
	var err error
	server.TLS, err = PrivateTLS(filepath.Join(platform, "tls.crt"), filepath.Join(platform, "tls.key"), filepath.Join(platform, "ca.crt"))
	mustManager(t, err)
	server.StartTLS()
	defer server.Close()
	origin := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	upstream, err := corelifecycle.NewSonaClient(origin, filepath.Join(certs, "core"))
	mustManager(t, err)
	defer upstream.Close()
	cfg := sona.Config{Enabled: true, Origins: []string{"https://fixture-1.amocrm.test"}, CatalogVersion: "demo-2026-12-22", WidgetCodes: []string{"sona_a5x", "demo_public_notes", "demo_public_filters"}}
	ingress, err := sona.NewReceiver(cfg, upstream, nil, nil)
	mustManager(t, err)
	client := tlsClient(t, certs, "manager-bff")
	expectStatus(t, client, origin+sona.StatusPath, 403)
	expectStatus(t, tlsClient(t, certs, "core"), origin+managerPath+"widget-directory/accounts", 403)
	actor := managerTestActor{subject: env.Actor.Subject, version: 1, grants: []string{"clients.read", "clients.write", "stats.read", "catalog.read"}}
	contract, err := openapi3.NewLoader().LoadFromFile("../../api/platform-v1-openapi.yaml")
	mustManager(t, err)
	checkSchema := func(name string, raw []byte) {
		t.Helper()
		var payload any
		mustManager(t, json.Unmarshal(raw, &payload))
		mustManager(t, contract.Components.Schemas[name].Value.VisitJSON(payload, openapi3.EnableFormatValidation()))
	}
	list := func(path string) directoryPage {
		res := managerRequest(t, client, "GET", origin+managerPath+"widget-directory/"+path, actor, managerTestCommand{}, "", 200)
		if strings.HasPrefix(path, "installations") {
			checkSchema("WidgetDirectoryInstallations", res.body)
		} else {
			checkSchema("WidgetDirectoryAccounts", res.body)
		}
		return managerJSON[directoryPage](t, res.body)
	}
	raw, err := os.ReadFile("../../api/testdata/sona/examples.json")
	mustManager(t, err)
	var events []sona.Event
	mustManager(t, json.Unmarshal(raw, &events))
	now := time.Now().UTC().Add(-time.Minute)
	for i := range events {
		events[i].ObservedAt = now.Add(time.Duration(i) * time.Second)
	}
	post := func(e sona.Event) (int, string) {
		body, _ := json.Marshal(e)
		req := httptest.NewRequest("POST", sona.PublicPath, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", cfg.Origins[0])
		rec := httptest.NewRecorder()
		ingress.ServeHTTP(rec, req)
		var receipt sona.Receipt
		if rec.Code == 202 {
			if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil || receipt.EventID != e.EventID {
				t.Error("invalid receipt")
			}
		}
		return rec.Code, receipt.Result
	}
	start := events[0]
	results := make(chan string, 3)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			code, result := post(start)
			if code != 202 {
				t.Errorf("concurrent start HTTP %d", code)
			}
			results <- result
		})
	}
	wg.Wait()
	close(results)
	counts := map[string]int{}
	for result := range results {
		counts[result]++
	}
	if counts["accepted"] != 1 || counts["duplicate"] != 2 {
		t.Fatalf("receipts %+v", counts)
	}
	pending := list("installations?review=unreviewed&state=current&line=FREE&q=80000000000")
	if pending.Attempts != 1 || len(pending.Items) != 1 || pending.Queue.Unreviewed != 1 || len(list("accounts").Items) != 0 || len(list("installations?state=installed").Items) != 0 {
		t.Fatalf("pending row missing or counted as installed: %d", len(pending.Items))
	}
	first := managerJSON[externalInstallation](t, pending.Items[0])
	for _, i := range []int{3, 2, 1, 4, 5, 6} {
		if code, result := post(events[i]); code != 202 || result != "accepted" {
			t.Fatalf("event %d: %d %q", i, code, result)
		}
	}
	current := list("installations?review=unreviewed&line=FREE")
	if len(current.Items) != 1 {
		t.Fatalf("got %d installs", len(current.Items))
	}
	row := managerJSON[externalInstallation](t, current.Items[0])
	if row.ID != first.ID || row.Installed == nil || row.UsersActive == nil || *row.UsersActive != 2 || row.UsageDays < 1 {
		t.Fatal("pending snapshots not published on the same installation")
	}
	for _, q := range []string{"accounts?tariff=FREE", "accounts?q=sona_a5x", "accounts?q=70000000000", "accounts?q=" + url.QueryEscape("Демо-компания")} {
		if p := list(q); p.External != 1 || len(p.Items) != 1 {
			t.Fatalf("external account filter %s: %d", q, len(p.Items))
		}
	}
	detail := managerRequest(t, client, "GET", origin+managerPath+"external-accounts/"+row.ExternalAccount.String(), actor, managerTestCommand{}, "", 200)
	checkSchema("ExternalDetails", detail.body)
	if d := managerJSON[externalDetails](t, detail.body); d.WidgetsActive == nil || *d.WidgetsActive != 1 || d.UsersTotal == nil || *d.UsersTotal != 3 {
		t.Fatal("account totals")
	}
	cmd := newManagerTestCommand(row.ID, row.Version)
	reviewURL := origin + managerPath + "external-installations/" + row.ID.String() + "/review"
	for range 2 {
		result := managerRequest(t, client, "PUT", reviewURL, actor, cmd, `{"reviewed":true}`, 200)
		if result.etag != managerETag(row.Version+1) {
			t.Fatal("review replay")
		}
	}
	managerRequest(t, client, "PUT", reviewURL, actor, newManagerTestCommand(row.ID, row.Version), `{"reviewed":false}`, 409)
	managerRequest(t, client, "PUT", reviewURL, actor, cmd, `{"reviewed":false}`, 409)
	res := managerRequest(t, client, "GET", origin+cmd.receiptPath(), actor, managerTestCommand{}, "", 200)
	if receipt := managerJSON[managerReceipt](t, res.body); receipt.Kind != externalReviewKind || receipt.State != "completed" {
		t.Fatal("receipt")
	}
	another := events[1]
	another.EventID = uuid.New()
	another.AttemptID = uuid.New()
	another.AmoAccountID = "2542"
	if status, _ := post(another); status != 202 {
		t.Fatal(status)
	}
	// Add an independent, real Core installation with the same numeric account ID.
	var integration uuid.UUID
	mustManager(t, owner.QueryRow(t.Context(), `SELECT i.id FROM platform_lifecycle.integrations i JOIN platform_lifecycle.products p ON i.product_id=p.id WHERE p.code='other-review'`).Scan(&integration))
	lifecycle, _ := json.Marshal(wire.Event{Version: 1, ID: uuid.New(), Kind: wire.Installed, Installation: uuid.New(), Integration: integration, Account: "2542", Sequence: 1, Generation: 1, OccurredAt: now, Evidence: wire.Evidence{ID: uuid.New(), Source: "core_oauth"}})
	_, err = NewLifecycleStore(receiver.pool).Record(t.Context(), lifecycle)
	mustManager(t, err)
	for _, path := range []string{"accounts", "installations"} {
		p := list(path + "?limit=1")
		if len(p.Items) != 1 || p.Next == nil {
			t.Fatalf("no cursor for %s", path)
		}
		secondURL := path + "?limit=1&page=2&cursor=" + url.QueryEscape(*p.Next)
		second := list(secondURL)
		if len(second.Items) != 1 || bytes.Equal(p.Items[0], second.Items[0]) || !second.SnapshotAt.Equal(p.SnapshotAt) {
			t.Fatalf("incorrect second page for %s", path)
		}
		if path == "accounts" {
			if second.Next != nil || !bytes.Contains(p.Items[0], []byte(`"source":"core"`)) || !bytes.Contains(p.Items[0], []byte(`"link_state":"matched"`)) {
				t.Fatal("Core client duplicated or hidden")
			}
		} else if p.Queue.Total != 3 || p.Queue.Reviewed != 1 {
			t.Fatalf("wrong queue: %+v", p.Queue)
		}
		other := actor
		other.version++
		managerRequest(t, client, "GET", origin+managerPath+"widget-directory/"+secondURL, other, managerTestCommand{}, "", 400)
		other.subject = uuid.New()
		denied := managerRequest(t, client, "GET", origin+managerPath+"widget-directory/"+path, other, managerTestCommand{}, "", 200)
		if bytes.Contains(denied.body, []byte("widget_browser")) || bytes.Contains(denied.body, []byte("70000000000")) {
			t.Fatal("leaked external data")
		}
		managerRequest(t, client, "GET", origin+managerPath+"external-accounts/"+row.ExternalAccount.String(), other, managerTestCommand{}, "", 403)
	}
	if _, err := upstream.SonaStatus(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	status, err := upstream.SonaStatus(t.Context(), 2542)
	if err != nil || status.LastReceivedAt != nil {
		t.Fatal("unverified observation exposed to technical client")
	}
	metrics := managerRequest(t, client, "GET", origin+managerPath+"products/"+row.Product.String()+"/external-metrics", actor, managerTestCommand{}, "", http.StatusOK)
	checkSchema("ExternalMetrics", metrics.body)
	var coreAccount uuid.UUID
	mustManager(t, owner.QueryRow(t.Context(), `SELECT account_id FROM platform_manager.visible_accounts WHERE amo_account_id=2542`).Scan(&coreAccount))
	_, err = owner.Exec(t.Context(), `INSERT INTO platform_manager.account_identities(account_id,current_domain,display_name,observed_at)
 VALUES($1,'fixture-1.amocrm.test','Core fixture',now())`, coreAccount)
	mustManager(t, err)
	_, err = owner.Exec(t.Context(), `INSERT INTO platform_manager.amo_market_facts(account_id,code,name,mark,active,first_seen_at,observed_at,source_epoch)
 VALUES($1,'sona_a5x','Fixture','public',true,now(),now(),'fixture')`, coreAccount)
	mustManager(t, err)
	linkURL := origin + managerPath + "accounts/" + coreAccount.String() + "/external-installations"
	linked := managerRequest(t, client, "GET", linkURL, actor, managerTestCommand{}, "", 200)
	checkSchema("ExternalInstallations", linked.body)
	if !bytes.Contains(linked.body, []byte(`"link_state":"verified"`)) {
		t.Fatal("independently verified link missing")
	}
	status, err = upstream.SonaStatus(t.Context(), 2542)
	if err != nil || status.LastReceivedAt == nil {
		t.Fatal("missing verified diagnostic")
	}
	linkedPage := list("accounts?limit=1")
	if linkedPage.Next == nil {
		t.Fatal("missing verified snapshot cursor")
	}
	_, err = owner.Exec(t.Context(), `UPDATE platform_manager.account_identities SET current_domain='fixture-2.amocrm.test' WHERE account_id=$1`, coreAccount)
	mustManager(t, err)
	managerRequest(t, client, "GET", origin+managerPath+"widget-directory/accounts?limit=1&page=1&cursor="+url.QueryEscape(*linkedPage.Next), actor, managerTestCommand{}, "", 400)
	if filtered := list("installations?activation=activated&line=FREE"); filtered.External != 2 {
		t.Fatal("activation without a contact was lost")
	}
	conflict := managerRequest(t, client, "GET", linkURL, actor, managerTestCommand{}, "", 200)
	if !bytes.Contains(conflict.body, []byte(`"items":[]`)) {
		t.Fatal("domain change retained the verified link")
	}
	conflictPage := list("accounts?q=2542")
	if len(conflictPage.Items) != 1 || !bytes.Contains(conflictPage.Items[0], []byte(`"link_state":"conflict"`)) {
		t.Fatal("domain conflict was hidden")
	}
}
