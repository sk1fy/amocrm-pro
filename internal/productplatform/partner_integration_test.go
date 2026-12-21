package productplatform

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
)

func TestPlatformPartnerPortal(t *testing.T) {
	if os.Getenv("PLATFORM_TEST_BINARY") == "" {
		t.Skip("run make platform-test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_OWNER_DSN"), storage.Owner, 2)
	mustManager(t, err)
	defer owner.Close()
	pilot := managerPilot{ctx: ctx, owner: owner}
	pilot.fixture(t)
	_, err = owner.Exec(ctx, `TRUNCATE platform_manager.partner_plans CASCADE`)
	mustManager(t, err)
	process := startManagerProcess(t)
	certs := os.Getenv("PLATFORM_TEST_CERTS_DIR")
	manager, core := tlsClient(t, certs, "manager-bff"), tlsClient(t, certs, "core")
	pilot.deliver(t, core, process.private)
	pilot.deliverEvent(t, core, process.private, wire.Event{ID: uuid.New(), Version: 1, Kind: wire.Reauthorized, Installation: pilot.installation, Integration: pilot.integration, Account: "9007199254740993", Sequence: 7, Generation: 2, OccurredAt: time.Now().UTC(), Evidence: wire.Evidence{ID: uuid.New(), Source: "core_oauth"}})
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.verified_trial_policies SELECT product_id,version,rule,evidence FROM platform_lifecycle.initial_term_policies;
 INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule,source_version,evidence) SELECT product_id,version,rule,version,evidence FROM platform_lifecycle.initial_term_policies;
 UPDATE platform_lifecycle.products SET catalog_policy_version=1,catalog_version=1,availability='active',links='[{"label":"Установка","url":"https://example.test/install"}]',tariff_options='[{"name":"Year","months":12,"price_kopecks":1000000,"per_user":false}]' WHERE code='pilot-review';
 INSERT INTO platform_manager.installation_contacts(episode_id,amo_user_id,name,phone,consent_version)
 SELECT id,1,'Contact',CASE WHEN generation=2 THEN '+79991234567' ELSE '+79991234568' END,'v1' FROM platform_manager.installations WHERE amo_account_id=9007199254740993;
 INSERT INTO platform_manager.account_rosters(account_id,roster,active_count,evidence_id,observed_at,fresh_until)
 SELECT id,'[{"id":"301","name":"Visible","is_admin":true,"is_active":true},{"id":"302","name":"Secret","is_admin":false,"is_active":true},{"id":"303","name":"Disabled","is_admin":true,"is_active":false}]',2,gen_random_uuid(),now(),now()+interval '1 day' FROM platform_lifecycle.accounts WHERE amo_account_id=9007199254740993`)
	mustManager(t, err)
	_, err = owner.Exec(ctx, `UPDATE platform_manager.account_rosters SET admin_contact_evidence=evidence_id,
 admin_contacts='{"301":{"email":"visible@example.invalid","phone":"+70000000000"},"302":{"email":"hidden@example.invalid"},"303":{"email":"inactive@example.invalid"}}';
 INSERT INTO platform_manager.partner_catalog_copy(product_code,category,description) VALUES('pilot-review','Аналитика','Описание для партнёра')
 ON CONFLICT(product_code) DO UPDATE SET category=excluded.category,description=excluded.description`)
	mustManager(t, err)
	primary, other := uuid.New(), uuid.New()
	body := map[string]any{"partner_id": other, "action": "read", "phones": []string{"+79991234568"}, "pro": false}
	call := func(client *http.Client, path string, key uuid.UUID, status int) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		mustManager(t, err)
		req, err := http.NewRequestWithContext(ctx, "POST", process.private+managerPath+"partner/"+path, bytes.NewReader(raw))
		mustManager(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Request-ID", uuid.NewString())
		if key != uuid.Nil {
			req.Header.Set("Idempotency-Key", key.String())
		}
		res, err := client.Do(req)
		mustManager(t, err)
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		mustManager(t, err)
		if res.StatusCode != status {
			t.Fatalf("got %d, expected %d: %s", res.StatusCode, status, data)
		}
		return data
	}
	call(core, "scope", uuid.Nil, 403)
	call(manager, "scope", uuid.Nil, 409)
	revision := time.Now().UTC().Truncate(time.Microsecond)
	syncPlan := func(id uuid.UUID, at time.Time, phone string) {
		t.Helper()
		old := body
		body = map[string]any{"partner_id": id, "revision": at, "pro_until": revision.Add(time.Hour), "action": "sync", "partner_name": "Partner example", "phones": []string{phone}}
		call(manager, "promos", uuid.Nil, 200)
		body = old
	}
	syncPlan(other, revision, "+79991234568")
	syncPlan(primary, revision, "+79991234567")
	for id, phone := range map[uuid.UUID]string{primary: "+79991234567", other: "+79991234568"} {
		prev := body
		body = map[string]any{"partner_id": id, "revision": revision, "pro_until": revision.Add(time.Hour), "action": "read", "phones": []string{phone}}
		direct := call(manager, "promos", uuid.Nil, 200)
		if bytes.Contains(direct, []byte("Contact")) != (id == primary) || bytes.Contains(direct, []byte("+79991234568")) {
			t.Fatalf("wrong phone attribution: %s", direct)
		}
		body = prev
	}
	read := func() partnerScope { return managerJSON[partnerScope](t, call(manager, "scope", uuid.Nil, 200)) }
	if scope := read(); len(scope.Accounts)+len(scope.Installations) != 0 {
		t.Fatal("old contact still linked")
	}
	body["partner_id"], body["phones"] = primary, []string{"+79991234567"}
	scope := read()
	if len(scope.Accounts) != 1 || len(scope.Installations) != 1 || len(scope.Products) != 1 || scope.Products[0].Install == "" || bytes.Contains(scope.Accounts[0], []byte("admins")) || bytes.Contains(scope.Accounts[0], []byte("widgets")) {
		t.Fatalf("base scope: %+v", scope)
	}
	if bytes.Contains(scope.Accounts[0], []byte("inventory")) {
		t.Fatal("inventory exposed without PRO")
	}
	if scope.Products[0].Category != "Аналитика" || scope.Products[0].Description != "Описание для партнёра" {
		t.Fatal("missing publication copy")
	}
	if scope.NoticeFacts != nil {
		t.Fatal("unexpected notice projection")
	}
	body["notice_snapshot"] = true
	facts := read().NoticeFacts
	if facts == nil || len(*facts) != 1 || !bytes.Contains((*facts)[0], []byte("phone")) || bytes.Contains((*facts)[0], []byte("+7999")) {
		t.Fatal("missing phone evidence or exposed contact")
	}
	body["include_admins"] = true
	call(manager, "scope", uuid.Nil, 400)
	delete(body, "include_admins")
	delete(body, "notice_snapshot")
	x := scope.Installations[0]
	if x.Price != 5000 || !x.Trial || x.Until == nil {
		t.Fatalf("quote: %+v", x)
	}
	_, err = owner.Exec(ctx, `INSERT INTO platform_manager.partner_widget_publishers(product_code,publisher,evidence)
 VALUES ('demo-previous','ssd','isolated test') ON CONFLICT(product_code) DO UPDATE SET publisher=excluded.publisher`)
	mustManager(t, err)

	_, err = owner.Exec(ctx, `INSERT INTO platform_manager.amo_market_facts
 (account_id,code,name,mark,active,first_seen_at,observed_at,source_epoch)
 SELECT id,'demo-previous','Former widget','unknown',false,now()-interval '2 days',now(),'test'
 FROM platform_lifecycle.accounts WHERE amo_account_id=9007199254740993`)
	mustManager(t, err)
	body["include_admins"] = true
	base := read().Accounts[0]
	if !bytes.Contains(base, []byte("visible@example.invalid")) || !bytes.Contains(base, []byte("+70000000000")) ||
		bytes.Contains(base, []byte("Secret")) || bytes.Contains(base, []byte("Disabled")) ||
		bytes.Contains(base, []byte("inventory")) || !bytes.Contains(base, []byte(`"users":2`)) || bytes.Contains(base, []byte("widgets")) {
		t.Fatal("unexpected administrator or PRO data in ordinary partner scope")
	}
	delete(body, "include_admins")
	body["pro"] = true
	body["inventory_snapshot"] = true
	snapshot := read().Accounts[0]
	if bytes.Contains(snapshot, []byte("admins")) || !bytes.Contains(snapshot, []byte(`"name":"Former widget"`)) ||
		!bytes.Contains(snapshot, []byte(`"inventory_stale":true`)) || !bytes.Contains(snapshot, []byte(`"has_widget_source"`)) {
		t.Fatal("invalid background inventory")
	}
	_, err = owner.Exec(ctx, `INSERT INTO platform_manager.amo_market_outbox(account_id,position,observed_at,snapshot)
 SELECT id,nextval('platform_manager.amo_market_snapshot_position'),now()-interval '1 day','{}'
 FROM platform_lifecycle.accounts WHERE amo_account_id=9007199254740993
 ON CONFLICT(account_id) DO UPDATE SET observed_at=excluded.observed_at`)
	mustManager(t, err)
	if !bytes.Contains(read().Accounts[0], []byte(`"inventory_stale":true`)) {
		t.Fatal("yesterday's inventory presented as current")
	}
	_, err = owner.Exec(ctx, `UPDATE platform_manager.amo_market_outbox SET observed_at=now()
 WHERE account_id=(SELECT id FROM platform_lifecycle.accounts WHERE amo_account_id=9007199254740993)`)
	mustManager(t, err)
	if !bytes.Contains(read().Accounts[0], []byte(`"inventory_stale":false`)) {
		t.Fatal("fresh inventory still stale")
	}
	delete(body, "inventory_snapshot")
	data := read().Accounts[0]
	if !bytes.Contains(data, []byte(`"owner":"ssd"`)) {
		t.Fatal("verified publisher missing")
	}
	_, err = owner.Exec(ctx, "DELETE FROM platform_manager.partner_widget_publishers WHERE product_code='demo-previous'")
	mustManager(t, err)
	var details struct {
		Inventory []struct {
			Name    string     `json:"name"`
			Active  bool       `json:"active"`
			First   time.Time  `json:"first_seen_at"`
			Removed *time.Time `json:"removal_observed_at"`
		} `json:"inventory"`
	}
	mustManager(t, json.Unmarshal(data, &details))
	var currentWidget, former bool
	for _, widget := range details.Inventory {
		if widget.Active {
			currentWidget = !widget.First.IsZero() && widget.Removed == nil
		}
		if widget.Name == "Former widget" {
			former = !widget.Active && widget.Removed != nil && widget.Removed.Sub(widget.First) == 48*time.Hour
		}
	}
	if !currentWidget || !former {
		t.Fatal("invalid dates for current or previously observed widget")
	}
	if !bytes.Contains(data, []byte("Former widget")) || !bytes.Contains(data, []byte("Visible")) || bytes.Contains(data, []byte("Secret")) || bytes.Contains(data, []byte("Disabled")) {
		t.Fatalf("admin scope: %s", data)
	}
	if !bytes.Contains(data, []byte("visible@example.invalid")) || !bytes.Contains(data, []byte("+70000000000")) || bytes.Count(data, []byte("example.invalid")) != 1 {
		t.Fatal("active-administrator contacts did not match the evidence")
	}
	var count int
	mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_manager.partner_admin_reads WHERE partner_id=$1 AND admin_count=1`, body["partner_id"]).Scan(&count))
	if count != 2 {
		t.Fatal("expected one disclosure audit for each interactive scope")
	}
	_, err = owner.Exec(ctx, `UPDATE platform_manager.account_rosters SET failure_code='stale'`)
	mustManager(t, err)
	for _, pro := range []bool{false, true} {
		body["pro"], body["include_admins"] = pro, !pro
		if bytes.Contains(read().Accounts[0], []byte("admins")) {
			t.Fatal("stale roster disclosed administrator data")
		}
	}
	delete(body, "include_admins")
	_, err = owner.Exec(ctx, `UPDATE platform_manager.account_rosters SET failure_code=NULL,evidence_id=gen_random_uuid()`)
	mustManager(t, err)
	if bytes.Contains(read().Accounts[0], []byte("example.invalid")) {
		t.Fatal("contacts from a previous roster leaked")
	}
	body["action"], body["episode_id"] = "trial", x.ID
	key := uuid.New()
	body["partner_id"], body["phones"] = other, []string{"+79991234568"}
	call(manager, "action", key, 404)
	body["partner_id"], body["phones"] = primary, []string{"+79991234567"}
	call(manager, "action", key, 200)
	call(manager, "action", key, 200)
	call(manager, "action", uuid.New(), 422)
	order := uuid.New()
	body["action"], body["order_id"], body["price_rub"] = "purchase", order, 1
	if !bytes.Contains(call(manager, "action", order, 422), []byte("purchase_rejected")) {
		t.Fatal("missing final denial")
	}
	body["price_rub"] = 5000
	call(manager, "action", order, 409)
	order = uuid.New()
	body["order_id"] = order
	call(manager, "action", order, 200)
	call(manager, "action", order, 200)
	body["price_rub"] = 6000
	call(manager, "action", order, 409)
	delete(body, "price_rub")
	delete(body, "order_id")
	delete(body, "episode_id")
	body["action"] = "read"
	after := read().Installations[0]
	if after.Price != 6000 || !after.Renewal || !after.Trial || after.Until == nil || !after.Until.Equal(x.Until.AddDate(0, 0, 7).AddDate(1, 0, 0)) {
		t.Fatalf("renewal: %+v", after)
	}

	// A second product with no prior trial exercises promo grants without a term.
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule)
 SELECT id,1,'none' FROM platform_lifecycle.products WHERE code='other-review';
 UPDATE platform_lifecycle.products SET display_name='Other',line='TOP',catalog_policy_version=1,catalog_version=1,availability='active',links='[]' WHERE code='other-review'`)
	mustManager(t, err)

	// Grant requires a fresh paid renewal with an active partner and a PRO plan.
	_, err = owner.Exec(ctx, `
 INSERT INTO platform_manager.account_amostart_licenses(account_id,license_until,tariff,observed_at,evidence_id)
 SELECT id,now()+interval '7 months','base',now(),gen_random_uuid() FROM platform_lifecycle.accounts WHERE amo_account_id=9007199254740993;
 INSERT INTO platform_manager.account_license_history(id,account_id,source,previous_until,license_until,observed_at,duration_months,renewal_channel)
 SELECT gen_random_uuid(),account_id,'amoSTART',now(),license_until,now()-interval '168 hours 1 minute',7,'partner'
 FROM platform_manager.account_amostart_licenses`)
	mustManager(t, err)
	body["action"], body["episode_id"], body["active"] = "subscription", x.ID, true
	grantKey := uuid.New()
	call(manager, "action", grantKey, 422)
	_, err = owner.Exec(ctx, `UPDATE platform_manager.account_license_history SET observed_at=now()-interval '167 hours 59 minutes'`)
	mustManager(t, err)
	body["active"] = false
	call(manager, "action", grantKey, 422)
	body["active"], body["pro"] = true, false
	call(manager, "action", grantKey, 422)
	body["pro"], body["action"] = true, "read"
	delete(body, "episode_id")
	for _, pro := range []bool{false, true} {
		body["pro"] = pro
		var account struct {
			History []struct {
				Channel string `json:"renewal_channel"`
				Months  int    `json:"duration_months"`
			} `json:"license_history"`
		}
		mustManager(t, json.Unmarshal(read().Accounts[0], &account))
		if len(account.History) != 1 || account.History[0].Channel != "partner" || account.History[0].Months != 7 {
			t.Fatalf("missing license history for pro=%v", pro)
		}
	}
	if !bytes.Contains(read().Accounts[0], []byte(`"subscription_available":true`)) {
		t.Fatal("partner grant not available")
	}
	body["action"], body["episode_id"] = "subscription", x.ID
	body["partner_id"], body["phones"] = other, []string{"+79991234568"}
	call(manager, "action", grantKey, 404)
	body["partner_id"], body["phones"] = primary, []string{"+79991234567"}
	call(manager, "action", grantKey, 200)
	call(manager, "action", grantKey, 200)
	call(manager, "action", uuid.New(), 422)
	body["action"] = "read"
	delete(body, "episode_id")
	checkPackage := func(want int) {
		t.Helper()
		mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_access.subscription_terms s JOIN platform_lifecycle.products p ON p.id=s.product_id WHERE p.line='TOP'`).Scan(&count))
		if count != want {
			t.Fatalf("got %d TOP products; want %d", count, want)
		}
	}
	checkPackage(1)
	_, err = owner.Exec(ctx, `UPDATE platform_manager.account_rosters SET active_count=3`)
	mustManager(t, err)
	checkPackage(1)
	if a := read().Accounts[0]; !bytes.Contains(a, []byte(`"subscription_seats":2`)) || !bytes.Contains(a, []byte("suspension_at")) {
		t.Fatalf("missing warning %s", a)
	}
	_, err = owner.Exec(ctx, `UPDATE platform_manager.partner_subscriptions SET over_limit_at=now()-interval '47 hours 59 minutes'`)
	mustManager(t, err)
	checkPackage(1)
	_, err = owner.Exec(ctx, `UPDATE platform_manager.partner_subscriptions SET over_limit_at=now()-interval '48 hours'`)
	mustManager(t, err)
	checkPackage(0)
	_, err = owner.Exec(ctx, `UPDATE platform_manager.account_rosters SET active_count=2`)
	mustManager(t, err)
	checkPackage(1)
	if bytes.Contains(read().Accounts[0], []byte("suspension_at")) {
		t.Fatal("warning not cleared")
	}

	syncPlan(other, revision.Add(time.Second), "+79991234569")
	body = map[string]any{"partner_id": primary, "phones": []string{"+79991234567"}, "revision": revision, "pro_until": revision.Add(time.Hour), "action": "create", "code": "ALPHA-1"}
	createKey, disableKey := uuid.New(), uuid.New()
	call(manager, "promos", uuid.Nil, 400)
	ack := call(manager, "promos", createKey, 200)
	call(manager, "promos", createKey, 200)
	body["action"], body["enabled"] = "toggle", false
	call(manager, "promos", createKey, 409)
	call(manager, "promos", disableKey, 200)
	input := wire.ActivationRequest{Scope: wire.ActivationScope{Installation: pilot.otherInstallation, Integration: pilot.otherIntegration, Account: 2542, Generation: 1, AuthorizationSequence: 1}, Contact: &wire.ActivationContact{UserID: 35, Name: "Referral", Phone: "+79991234569", Consent: wire.ContactConsent, Promo: "alpha-1"}}
	activate := func(status int) {
		t.Helper()
		raw, err := json.Marshal(input)
		mustManager(t, err)
		res, err := core.Post(process.private+wire.ActivationPath, "application/json", bytes.NewReader(raw))
		mustManager(t, err)
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("activation: got %d, want %d", res.StatusCode, status)
		}
	}
	activate(422)
	body["enabled"] = true
	call(manager, "promos", disableKey, 409)
	call(manager, "promos", uuid.New(), 200)
	body["enabled"] = false
	if !bytes.Equal(call(manager, "promos", disableKey, 200), ack) {
		t.Fatal("unstable promo receipt")
	}
	activate(200)
	activate(200)
	mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_manager.partner_redemptions r
 JOIN platform_manager.installation_deals d USING(episode_id) JOIN platform_lifecycle.terms t USING(account_id,product_id)
 WHERE d.status='skipped' AND r.new_client AND r.valid_until=t.valid_until AND t.entitlement_version=2 AND r.valid_until>now()+interval '27 days'`).Scan(&count))
	if count != 1 {
		t.Fatal("missing grant or deal suppression")
	}
	// An existing account can redeem once, but cannot become a new lead.
	for n, kind := range []wire.Kind{wire.Uninstalled, wire.Reinstalled, wire.Uninstalled, wire.Reinstalled} {
		seq := int64(8 + n)
		generation := int64(2 + (n+1)/2)
		source := "core_oauth"
		if kind == wire.Uninstalled {
			source = "core_uninstall"
		}
		pilot.deliverEvent(t, core, process.private, wire.Event{ID: uuid.New(), Version: 1, Kind: kind, Installation: pilot.installation, Integration: pilot.integration, Account: "9007199254740993", Sequence: seq, Generation: generation, OccurredAt: time.Now().UTC(), Evidence: wire.Evidence{ID: uuid.New(), Source: source}})
		if kind == wire.Reinstalled {
			input.Scope = wire.ActivationScope{Installation: pilot.installation, Integration: pilot.integration, Account: 9007199254740993, Generation: generation, AuthorizationSequence: seq}
			input.Contact.Name = "AlreadyKnown"
			if generation == 3 {
				activate(200)
			} else {
				activate(422)
			}
		}
	}
	delete(body, "enabled")
	delete(body, "code")
	delete(body, "pro_until")
	body["action"], body["revision"] = "sync", revision.Add(time.Second)
	call(manager, "promos", uuid.Nil, 200)
	body["revision"] = revision
	call(manager, "promos", uuid.Nil, 409)
	body["action"], body["revision"] = "read", revision.Add(time.Second)
	stats := call(manager, "promos", uuid.Nil, 200)
	if bytes.Contains(stats, []byte("AlreadyKnown")) || !bytes.Contains(stats, []byte(`"accounts":2`)) || !bytes.Contains(stats, []byte(`"clients":1`)) {
		t.Fatalf("unexpected disclosure: %s", stats)
	}
	if !bytes.Contains(stats, []byte("Referral")) {
		t.Fatal("prior referral lost after expiry")
	}
	body["action"], body["code"] = "create", "ALPHA-2"
	call(manager, "promos", uuid.New(), 403)
	body["code"] = "alpha-1"
	if !bytes.Equal(call(manager, "promos", createKey, 200), ack) {
		t.Fatal("old receipt leaked referrals")
	}
	// A promo overrides the registered phone, even after PRO expiry.
	scopeFor := func(id uuid.UUID, phone string) partnerScope {
		t.Helper()
		body = map[string]any{"partner_id": id, "action": "read", "phones": []string{phone}, "pro": false}
		return read()
	}
	primaryScope := scopeFor(primary, "+79991234567")
	if len(primaryScope.Installations) != 1 || primaryScope.Installations[0].Account != "2542" {
		t.Fatalf("promo scope: %+v", primaryScope)
	}
	claim := primaryScope.Installations[0]
	if len(scopeFor(other, "+79991234569").Installations) != 0 {
		t.Fatal("phone overrode promo")
	}
	body["action"], body["episode_id"] = "trial", claim.ID
	call(manager, "action", uuid.New(), 404)
	body["partner_id"], body["phones"] = primary, []string{"+79991234567"}
	call(manager, "action", uuid.New(), 200)

	// A later installation belongs to the acquired account's partner until
	// a direct phone claim supersedes it. A transfer cannot expose both.
	for n, kind := range []wire.Kind{wire.Uninstalled, wire.Reinstalled} {
		source := "core_uninstall"
		if n == 1 {
			source = "core_oauth"
		}
		pilot.deliverEvent(t, core, process.private, wire.Event{ID: uuid.New(), Version: 1, Kind: kind, Installation: pilot.otherInstallation, Integration: pilot.otherIntegration, Account: "2542", Sequence: int64(2 + n), Generation: int64(n + 1), OccurredAt: time.Now().UTC(), Evidence: wire.Evidence{ID: uuid.New(), Source: source}})
	}
	input.Scope = wire.ActivationScope{Installation: pilot.otherInstallation, Integration: pilot.otherIntegration, Account: 2542, Generation: 2, AuthorizationSequence: 3}
	input.Contact.Promo = ""
	input.Contact.Phone = "+79991234560"
	activate(200)
	if len(scopeFor(primary, "+79991234567").Installations) != 1 {
		t.Fatal("missing acquisition fallback")
	}
	syncPlan(other, revision.Add(2*time.Second), "+79991234560")
	if len(scopeFor(primary, "+79991234567").Installations) != 0 || len(scopeFor(other, "+79991234560").Installations) != 1 {
		t.Fatal("direct claim priority failed")
	}
	syncPlan(primary, revision.Add(3*time.Second), "+79991234560")
	if len(scopeFor(primary, "+79991234560").Installations) != 0 || len(scopeFor(other, "+79991234560").Installations) != 0 {
		t.Fatal("ambiguous phone was disclosed")
	}
	syncPlan(other, revision.Add(4*time.Second), "+79991234561")
	current := scopeFor(primary, "+79991234560")
	if len(current.Installations) != 1 {
		t.Fatal("failed to transfer phone")
	}
	item := current.Installations[0]
	// A direct payment followed by a manager renewal remains evidence of
	// renewal pricing, a fresh +7 and the need for approval.
	var account uuid.UUID
	var version int64
	mustManager(t, owner.QueryRow(ctx, `UPDATE platform_lifecycle.terms SET source='own_paid',entitlement_version=entitlement_version+1 WHERE product_id=$1 RETURNING account_id,entitlement_version`, item.Product).Scan(&account, &version))
	actor := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.renew"}}
	managerRequest(t, manager, http.MethodPost, process.private+managerPath+"accounts/"+account.String()+"/renewals", actor, newManagerTestCommand(account, version), renewalTestBody(item.Product, item.Until.AddDate(0, 3, 0), "Manual adjustment"), 201)
	_, err = owner.Exec(ctx, `UPDATE platform_lifecycle.products SET tariff_options='[{"name":"Year","months":12,"price_kopecks":1000000,"per_user":false}]' WHERE code='other-review'`)
	mustManager(t, err)
	quote := read().Installations[0]
	if !quote.Approval || !quote.Renewal || !quote.Trial || quote.Price != 6000 {
		t.Fatalf("payment evidence lost: %+v", quote)
	}
	// Rebuild from the real manager change while keeping test receipts intact.
	tx, err := owner.Begin(ctx)
	mustManager(t, err)
	defer tx.Rollback(ctx)
	for _, direction := range []string{"down", "up"} {
		sql, err := os.ReadFile("../../migrations-platform/000050_partner_payment_evidence." + direction + ".sql")
		mustManager(t, err)
		_, err = tx.Exec(ctx, string(sql))
		mustManager(t, err)
	}
	mustManager(t, tx.QueryRow(ctx, `SELECT count(*) FROM platform_manager.direct_widget_payments WHERE account_id=$1 AND product_id=$2 AND version=$3`, account, item.Product, version).Scan(&count))
	if count != 1 {
		t.Fatal("manager history backfill failed")
	}
	mustManager(t, tx.Rollback(ctx))
	denied := uuid.New()
	body["action"], body["order_id"], body["price_rub"], body["episode_id"] = "purchase", denied, 6000, item.ID
	call(manager, "action", denied, 422)
	body["approved"] = true
	call(manager, "action", denied, 422)
	accepted := uuid.New()
	body["order_id"] = accepted
	call(manager, "action", accepted, 200)

	// One existing account plus fifteen new clients. Direct episode lookup
	// must use the same ordering as the unfiltered lists.
	_, err = owner.Exec(ctx, `
 CREATE TEMP TABLE place_fixture AS SELECT n,gen_random_uuid() AS account,gen_random_uuid() AS installation,gen_random_uuid() AS episode FROM generate_series(1,15) n;
 INSERT INTO platform_lifecycle.accounts(id,amo_account_id) SELECT account,70000+n FROM place_fixture;
 INSERT INTO platform_lifecycle.cursors(installation_id,sequence,generation,authorization_sequence,effective_authorization)
 SELECT installation,1,1,1,'authorized' FROM place_fixture;
 INSERT INTO platform_lifecycle.scope(integration_id,amo_account_id) SELECT i.id,70000+n FROM place_fixture CROSS JOIN platform_lifecycle.integrations i JOIN platform_lifecycle.products p ON p.id=i.product_id WHERE p.code='pilot-review';
 INSERT INTO platform_lifecycle.account_products(account_id,installation_id,product_id,integration_id)
 SELECT account,installation,p.id,i.id FROM place_fixture CROSS JOIN platform_lifecycle.integrations i JOIN platform_lifecycle.products p ON p.id=i.product_id WHERE p.code='pilot-review';
 INSERT INTO platform_lifecycle.episodes(id,installation_id,generation,opened_at,last_lifecycle_event)
 SELECT episode,installation,1,now()+n*interval '1 minute','installed' FROM place_fixture;
 INSERT INTO platform_manager.installation_contacts(episode_id,amo_user_id,name,phone,consent_version)
 SELECT episode,n,'Client-'||n,'+79991234560','v1' FROM place_fixture;
 INSERT INTO platform_manager.account_rosters(account_id,roster,active_count,evidence_id,observed_at,fresh_until)
 SELECT account,'[{"id":"301","name":"Hidden admin","is_admin":true,"is_active":true}]',1,gen_random_uuid(),now(),now()+interval '1 day' FROM place_fixture WHERE n=15;
 DROP TABLE place_fixture`)
	mustManager(t, err)
	var last uuid.UUID
	for _, pro := range []bool{false, true} {
		body = map[string]any{"partner_id": primary, "action": "read", "phones": []string{"+79991234560"}, "pro": pro, "include_admins": !pro}
		got := read()
		if len(got.Accounts) != 16 || len(got.Installations) != 16 {
			t.Fatalf("incomplete scope %d %d", len(got.Accounts), len(got.Installations))
		}
		locked := 0
		for _, x := range got.Installations {
			if x.Account == "70015" {
				last = x.ID
			}
			if x.OverLimit {
				locked++
				if x.Price != 0 || x.Until != nil || x.Trial || x.AccessSource != "" {
					t.Fatal("locked quote exposed")
				}
			}
		}
		if locked != map[bool]int{false: 13, true: 1}[pro] {
			t.Fatalf("wrong limit %v %d", pro, locked)
		}
		raw := got.Accounts[len(got.Accounts)-1]
		if !bytes.Contains(raw, []byte(`"over_limit":true`)) || bytes.Contains(raw, []byte("admins")) || bytes.Contains(raw, []byte("inventory")) {
			t.Fatalf("locked details %s", raw)
		}
	}
	body = map[string]any{"partner_id": primary, "action": "read", "phones": []string{"+79991234560"}, "revision": revision.Add(3 * time.Second), "pro_until": revision.Add(time.Hour)}
	clients := call(manager, "promos", uuid.Nil, 200)
	if bytes.Contains(clients, []byte("Client-15")) || !bytes.Contains(clients, []byte("Client-14")) || !bytes.Contains(clients, []byte(`"source":"phone"`)) {
		t.Fatal("wrong client projection")
	}
	body = map[string]any{"partner_id": primary, "phones": []string{"+79991234560"}, "episode_id": last, "pro": true, "action": "trial"}
	call(manager, "action", uuid.New(), 404)
	body["action"], body["active"] = "subscription", true
	call(manager, "action", uuid.New(), 422)
	delete(body, "active")
	key = uuid.New()
	body["action"], body["order_id"], body["price_rub"] = "purchase", key, 5000
	call(manager, "action", key, 422)
	if got := scopeFor(other, "+79991234561"); len(got.Installations) != 0 {
		t.Fatal("cross-partner scope")
	}
	_, err = owner.Exec(ctx, `UPDATE platform_lifecycle.episodes SET closed_at=now()+interval '1 day'
 WHERE id=(SELECT id FROM platform_manager.partner_installation_owners WHERE amo_account_id=70001)`)
	mustManager(t, err)
	mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_manager.partner_closures h JOIN platform_lifecycle.accounts a ON a.id=h.account_id WHERE h.partner_id=$1 AND a.amo_account_id=70001`, primary).Scan(&count))
	if count != 1 {
		t.Fatal("owner snapshot absent")
	}
	body = map[string]any{"partner_id": primary, "action": "read", "phones": []string{"+79991234560"}, "pro": true}
	body["notice_snapshot"] = true
	snapshotAfterClose := read()
	closed := false
	for _, f := range *snapshotAfterClose.NoticeFacts {
		var fact struct{ Topic, Account string }
		if json.Unmarshal(f, &fact) != nil {
			t.Fatal("bad notice")
		}
		if fact.Topic == "removed" && fact.Account == "70001" {
			closed = true
		}
	}
	if !closed {
		t.Fatal("missing closure evidence")
	}
	delete(body, "notice_snapshot")
	for _, x := range read().Installations {
		if x.OverLimit {
			t.Fatal("place not released")
		}
	}
	// Reconnecting after the last removal must not displace a waiting account.
	_, err = owner.Exec(ctx, `
 UPDATE platform_lifecycle.cursors SET generation=2,sequence=2 WHERE installation_id IN (
 SELECT installation_id FROM platform_manager.installations WHERE amo_account_id=70001);
 INSERT INTO platform_lifecycle.episodes(id,installation_id,generation,opened_at,last_lifecycle_event)
 SELECT gen_random_uuid(),installation_id,2,now()+interval '2 days','reinstalled'
 FROM platform_manager.installations WHERE amo_account_id=70001;
 INSERT INTO platform_manager.installation_contacts(episode_id,amo_user_id,name,phone,consent_version)
 SELECT id,1,'Returning','+79991234560','v1' FROM platform_manager.installations WHERE amo_account_id=70001 AND generation=2`)
	mustManager(t, err)
	rejoined := read()
	if len(rejoined.Installations) != 16 {
		t.Fatal("reinstalled episode missing")
	}
	for _, x := range rejoined.Installations {
		if x.OverLimit != (x.Account == "70001") {
			t.Fatal("reinstall took another account's place")
		}
	}
	prevScope := body
	for _, size := range []int{3, 5} {
		body = map[string]any{"partner_id": primary, "revision": revision.Add(time.Duration(10+size) * time.Second), "phones": []string{"+79991234560"}, "pro_until": revision.Add(time.Hour), "action": "sync", "place_grants": []placeGrant{{size, revision.Add(time.Hour)}, {3, revision.Add(-time.Hour)}}}
		for range 2 {
			call(manager, "promos", uuid.Nil, 200)
		}
		body = prevScope
		for _, x := range read().Installations {
			if x.OverLimit {
				t.Fatal("paid package not applied")
			}
		}
		var capacity int
		mustManager(t, owner.QueryRow(ctx, `SELECT capacity FROM platform_manager.partner_account_places WHERE partner_id=$1 LIMIT 1`, primary).Scan(&capacity))
		if capacity != 15+size {
			t.Fatal("wrong package capacity", capacity)
		}
	}
	syncPlan(primary, revision.Add(20*time.Second), "+79991234560")
	_, err = owner.Exec(ctx, `UPDATE platform_lifecycle.episodes SET closed_at=now()+interval '3 days'
 WHERE id=(SELECT id FROM platform_manager.partner_installation_owners WHERE amo_account_id=70002)`)
	mustManager(t, err)
	restored := read()
	if !bytes.Contains(restored.Accounts[1], []byte(`"removed_at"`)) {
		t.Fatalf("missing removal history: %s", restored.Accounts[1])
	}
	// Another product is linked before the first one closes. The account
	// must keep its position and only its owner may see the removal.
	_, err = owner.Exec(ctx, `
 INSERT INTO platform_lifecycle.scope(integration_id,amo_account_id)
 SELECT i.id,70003 FROM platform_lifecycle.integrations i JOIN platform_lifecycle.products p ON p.id=i.product_id WHERE p.code='other-review';
 WITH added AS (
   INSERT INTO platform_lifecycle.cursors(installation_id,sequence,generation,authorization_sequence,effective_authorization)
   VALUES(gen_random_uuid(),1,1,1,'authorized') RETURNING installation_id)
 INSERT INTO platform_lifecycle.account_products(account_id,installation_id,product_id,integration_id)
 SELECT a.id,added.installation_id,p.id,i.id FROM added CROSS JOIN platform_lifecycle.accounts a
 CROSS JOIN platform_lifecycle.integrations i JOIN platform_lifecycle.products p ON p.id=i.product_id
 WHERE a.amo_account_id=70003 AND p.code='other-review';
 INSERT INTO platform_lifecycle.episodes(id,installation_id,generation,opened_at,last_lifecycle_event)
 SELECT gen_random_uuid(),ap.installation_id,1,now()+interval '4 days','installed'
 FROM platform_lifecycle.account_products ap JOIN platform_lifecycle.accounts a ON a.id=ap.account_id
 JOIN platform_lifecycle.products p ON p.id=ap.product_id WHERE a.amo_account_id=70003 AND p.code='other-review';
 INSERT INTO platform_manager.installation_contacts(episode_id,amo_user_id,name,phone,consent_version)
 SELECT id,1,'Overlap','+79991234560','v1' FROM platform_manager.installations WHERE amo_account_id=70003 AND product_code='other-review';`)
	mustManager(t, err)
	basePlaces := scopeFor(primary, "+79991234560")
	if len(basePlaces.Accounts) != 15 || len(basePlaces.Installations) != 16 {
		t.Fatal("duplicate place")
	}
	_, err = owner.Exec(ctx, `UPDATE platform_lifecycle.episodes SET closed_at=now()+interval '5 days'
 WHERE id=(SELECT id FROM platform_manager.partner_installation_owners WHERE amo_account_id=70003 AND product_code='pilot-review')`)
	mustManager(t, err)
	overlapScope := read()
	for _, row := range overlapScope.Installations {
		if row.Account == "70003" && row.OverLimit {
			t.Fatal("lost continuous place")
		}
	}
	if !bytes.Contains(overlapScope.Accounts[2], []byte(`"removed_at"`)) {
		t.Fatal("missing removal for overlapping installation")
	}
	// Transfer the remaining installation without giving its new owner the first owner's history.
	syncPlan(primary, revision.Add(21*time.Second), "+79991234562")
	syncPlan(other, revision.Add(22*time.Second), "+79991234560")
	transferred := scopeFor(other, "+79991234560")
	if len(transferred.Accounts) != 15 {
		t.Fatalf("wrong account transfer count: %d", len(transferred.Accounts))
	}
	for _, row := range transferred.Accounts {
		if bytes.Contains(row, []byte(`"removed_at"`)) {
			t.Fatal("cross-partner history disclosure")
		}
	}
}

func TestPlatformPartnerFreePromo(t *testing.T) {
	if os.Getenv("PLATFORM_TEST_BINARY") == "" {
		t.Skip("run make platform-test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_OWNER_DSN"), storage.Owner, 2)
	mustManager(t, err)
	defer owner.Close()
	process := startManagerProcess(t)
	core := tlsClient(t, os.Getenv("PLATFORM_TEST_CERTS_DIR"), "core")
	for _, rule := range []string{"free", "none", "pro", "protected"} {
		t.Run(rule, func(t *testing.T) {
			pilot := managerPilot{ctx: ctx, owner: owner}
			pilot.fixture(t)
			_, err := owner.Exec(ctx, `TRUNCATE platform_manager.partner_plans CASCADE;
 INSERT INTO platform_manager.partner_plans(partner_id,revision,pro_until,phones,partner_name)
 VALUES(gen_random_uuid(),now(),now()+interval '1 day',ARRAY['+79991234567'],'Partner example');
 INSERT INTO platform_manager.partner_promos(code,partner_id) SELECT 'FREE-1',partner_id FROM platform_manager.partner_plans`)
			mustManager(t, err)
			if rule == "free" {
				_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.initial_term_policies(product_id,rule,version,evidence)
 SELECT id,'free',1,'free policy' FROM platform_lifecycle.products WHERE code='other-review';
 INSERT INTO platform_lifecycle.verified_trial_policies SELECT product_id,version,rule,evidence FROM platform_lifecycle.initial_term_policies WHERE rule='free';
 INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule,source_version,evidence)
 SELECT product_id,version,rule,version,evidence FROM platform_lifecycle.initial_term_policies WHERE rule='free'`)
			} else {
				_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule)
 SELECT id,1,'none' FROM platform_lifecycle.products WHERE code='other-review'`)
			}
			mustManager(t, err)
			line := "FREE"
			if rule == "pro" || rule == "protected" {
				line = "PRO"
			}
			_, err = owner.Exec(ctx, `UPDATE platform_lifecycle.products SET display_name='Test widget',line=$1,catalog_policy_version=1,catalog_version=1,availability='active',links='[]' WHERE code='other-review'`, line)
			mustManager(t, err)
			first := time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC)
			send := func(kind wire.Kind, seq, generation int64, at time.Time) {
				source := "core_oauth"
				if kind == wire.Uninstalled {
					source = "core_uninstall"
				}
				pilot.deliverEvent(t, core, process.private, wire.Event{ID: uuid.New(), Version: 1, Kind: kind, Installation: pilot.otherInstallation, Integration: pilot.otherIntegration, Account: "2542", Sequence: seq, Generation: generation, OccurredAt: at, Evidence: wire.Evidence{ID: uuid.New(), Source: source}})
			}
			send(wire.Installed, 1, 1, first)
			// Another installation arrives before the first activation form.
			_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.scope(integration_id,amo_account_id) VALUES($1,2542)`, pilot.integration)
			mustManager(t, err)
			pilot.deliverEvent(t, core, process.private, wire.Event{ID: uuid.New(), Version: 1, Kind: wire.Installed, Installation: pilot.installation, Integration: pilot.integration, Account: "2542", Sequence: 1, Generation: 1, OccurredAt: first.Add(time.Hour), Evidence: wire.Evidence{ID: uuid.New(), Source: "core_oauth"}})
			if rule == "protected" {
				_, err = owner.Exec(ctx, `INSERT INTO platform_manager.account_profiles(account_id,classification) SELECT id,'Наш клиент' FROM platform_lifecycle.accounts WHERE amo_account_id=2542 ON CONFLICT(account_id) DO UPDATE SET classification='Наш клиент'`)
				mustManager(t, err)
			}
			input := wire.ActivationRequest{Scope: wire.ActivationScope{Installation: pilot.otherInstallation, Integration: pilot.otherIntegration, Account: 2542, Generation: 1, AuthorizationSequence: 1}, Contact: &wire.ActivationContact{UserID: 100, Name: "Free referral", Phone: "+79991234569", Consent: wire.ContactConsent, Promo: "free-1"}}
			activate := func(want int) {
				t.Helper()
				raw, err := json.Marshal(input)
				mustManager(t, err)
				res, err := core.Post(process.private+wire.ActivationPath, "application/json", bytes.NewReader(raw))
				mustManager(t, err)
				defer res.Body.Close()
				if res.StatusCode != want {
					t.Fatalf("activation got %d, want %d", res.StatusCode, want)
				}
			}
			if line == "FREE" {
				activate(422)
				var clean bool
				mustManager(t, owner.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM platform_manager.partner_redemptions)
                  AND NOT EXISTS(SELECT FROM platform_manager.installation_contacts c JOIN platform_lifecycle.episodes e ON e.id=c.episode_id WHERE e.installation_id=$1)`, pilot.otherInstallation).Scan(&clean))
				if !clean {
					t.Fatal("FREE accepted a promo or stored a partial contact")
				}
				input.Contact.Promo = ""
				activate(200)
				return
			}
			activate(200)
			activate(200)
			var ok bool
			mustManager(t, owner.QueryRow(ctx, `SELECT r.new_client=$1 AND (NOT r.new_client OR EXISTS(SELECT FROM platform_manager.partner_referral_access ar WHERE ar.episode_id=r.episode_id AND ar.accessible)) AND o.partner_id=p.partner_id AND d.status='skipped'
 AND t.entitlement_version=2 AND t.valid_until=r.valid_until AND t.valid_until>now()+interval '27 days'
 AND NOT EXISTS(SELECT FROM platform_manager.direct_widget_payments)
 AND NOT EXISTS(SELECT FROM platform_manager.partner_extensions)
 FROM platform_manager.partner_redemptions r
 JOIN platform_manager.partner_promos p USING(code)
 JOIN platform_manager.partner_installation_owners o ON o.id=r.episode_id
 JOIN platform_manager.installation_deals d ON d.episode_id=r.episode_id
 JOIN platform_lifecycle.terms t ON t.account_id=r.account_id AND t.product_id=r.product_id`, rule != "protected").Scan(&ok))
			if !ok {
				t.Fatal("wrong PRO term, attribution or payment")
			}
			if rule == "protected" {
				mustManager(t, owner.QueryRow(ctx, `SELECT classification='Наш клиент' AND NOT EXISTS(SELECT FROM platform_manager.partner_profile_assignments) FROM platform_manager.account_profiles`).Scan(&ok))
			} else {
				mustManager(t, owner.QueryRow(ctx, `SELECT a.classification='Клиент партнёра' AND a.partner_name='Partner example'
  AND a.version=history.version AND (SELECT count(*) FROM platform_manager.partner_installation_owners d WHERE d.partner_id=history.partner_id)=2
  FROM platform_manager.account_profiles a JOIN platform_manager.partner_profile_assignments history USING(account_id)`).Scan(&ok))
			}
			if !ok {
				t.Fatal("wrong classification or missing referral fallback")
			}
			send(wire.Uninstalled, 2, 1, first.AddDate(0, 1, 0))
			send(wire.Reinstalled, 3, 2, first.AddDate(0, 2, 0))
			input.Scope.Generation, input.Scope.AuthorizationSequence = 2, 3
			activate(422)
			mustManager(t, owner.QueryRow(ctx, `SELECT count(*)=1 FROM platform_manager.partner_redemptions`).Scan(&ok))
			if !ok {
				t.Fatal("promo applied twice after reinstall")
			}
		})
	}
}
