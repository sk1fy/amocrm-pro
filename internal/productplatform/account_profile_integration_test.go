package productplatform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/queue"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
)

func TestPlatformAccountProfileAcrossReplicas(t *testing.T) {
	for _, name := range []string{"PLATFORM_TEST_BINARY", "PLATFORM_TEST_CERTS_DIR",
		"PLATFORM_TEST_OWNER_DSN", "PLATFORM_TEST_JOBS_DSN", "PLATFORM_TEST_ACCESS_DSN"} {
		if os.Getenv(name) == "" {
			t.Skip("run make platform-test for Platform manager process checks")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_OWNER_DSN"), storage.Owner, 2)
	mustManager(t, err)
	defer owner.Close()
	pilot := managerPilot{ctx: ctx, owner: owner}
	pilot.fixture(t)
	legacy := uuid.New()
	_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.accounts(id,amo_account_id)
		VALUES($1,9007199254740993)`, legacy)
	mustManager(t, err)
	first, second := startManagerProcess(t), startManagerProcess(t)
	certs := os.Getenv("PLATFORM_TEST_CERTS_DIR")
	manager := tlsClient(t, certs, "manager-bff")
	manager.Timeout = 5 * time.Second
	core := tlsClient(t, certs, "core")
	core.Timeout = 8 * time.Second
	pilot.deliver(t, core, first.private)
	var legacyProfile bool
	mustManager(t, owner.QueryRow(ctx, `SELECT EXISTS(
		SELECT FROM platform_manager.account_profiles WHERE account_id=$1
	)`, legacy).Scan(&legacyProfile))
	if legacyProfile {
		t.Fatal("an installation changed the classification of an existing account")
	}

	var account uuid.UUID
	mustManager(t, owner.QueryRow(ctx, `SELECT account_id FROM platform_manager.visible_accounts WHERE amo_account_id=2542`).Scan(&account))

	writer := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.read", "clients.write"}}
	revoked := managerTestActor{subject: writer.subject, version: 2, grants: []string{"clients.read"}}
	foreign := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.read", "clients.write"}}
	accountPath := managerPath + "accounts/" + account.String()
	profilePath := accountPath + "/profile"
	unobserved := managerRequest(t, manager, http.MethodGet, first.private+accountPath, writer, managerTestCommand{}, "", http.StatusOK)
	if bytes.Contains(unobserved.body, []byte(`"identity_observed_at"`)) {
		t.Fatalf("identity observation time appeared without an observed identity: %s", unobserved.body)
	}
	observedAt := time.Date(2026, time.October, 1, 9, 0, 0, 0, time.UTC)
	_, err = owner.Exec(ctx, `
		INSERT INTO platform_manager.account_identities(account_id,current_domain,display_name,observed_at)
		VALUES($1,'profile.amocrm.ru','Observed &quot;account&quot; &amp; Co',$2)`, account, observedAt)
	mustManager(t, err)
	const observedName = `Observed "account" & Co`
	displayName := func(body []byte) string {
		t.Helper()
		var account struct {
			DisplayName string `json:"display_name"`
		}
		mustManager(t, json.Unmarshal(body, &account))
		return account.DisplayName
	}
	start := managerRequest(t, manager, http.MethodGet, first.private+accountPath, writer, managerTestCommand{}, "", http.StatusOK)
	if start.etag != `"1"` || displayName(start.body) != observedName ||
		!bytes.Contains(start.body, []byte(`"classification":"Свободный клиент"`)) {
		t.Fatalf("initial profile did not reflect the observed account: %s", start.body)
	}
	var observation struct {
		IdentityObservedAt time.Time `json:"identity_observed_at"`
	}
	mustManager(t, json.Unmarshal(start.body, &observation))
	if !observation.IdentityObservedAt.Equal(observedAt) {
		t.Fatalf("identity observation time = %s; want %s", observation.IdentityObservedAt, observedAt)
	}

	query := "?q=" + url.QueryEscape(`"account"`)
	nameLookup := managerRequest(t, manager, http.MethodGet, first.private+managerPath+"accounts"+query,
		writer, managerTestCommand{}, "", http.StatusOK)
	if page := managerJSON[accountPage](t, nameLookup.body); len(page.Items) != 1 || displayName(page.Items[0]) != observedName {
		t.Fatalf("account lookup did not match its displayed name: %s", nameLookup.body)
	}
	installations := managerList(t, manager, first.private, writer, query)
	if len(installations.Items) == 0 {
		t.Fatal("installation lookup did not match the displayed account name")
	}
	for _, item := range installations.Items {
		if item.Account != account || item.AccountName == nil || *item.AccountName != observedName {
			t.Fatalf("installation did not use the observed account name: %+v", item)
		}
	}

	cmd := newManagerTestCommand(account, 1)
	const patch = `{"display_name":"Managed account","classification":"Свободный клиент","note":"private note","reason":"private reason"}`
	applied := managerRequest(t, manager, http.MethodPatch, first.private+profilePath, writer, cmd, patch, http.StatusOK)
	if applied.etag != `"2"` || !bytes.Contains(applied.body, []byte(`"capabilities":[]`)) ||
		!bytes.Contains(applied.body, []byte(`"display_name":"Managed account"`)) {
		t.Fatalf("mutation did not return the versioned profile: %s", applied.body)
	}
	first.stop(t)
	first = startManagerProcess(t)
	persisted := managerRequest(t, manager, http.MethodGet, first.private+accountPath, writer, managerTestCommand{}, "", http.StatusOK)
	if persisted.etag != applied.etag || !bytes.Contains(persisted.body, []byte(`"note":"private note"`)) ||
		!bytes.Contains(persisted.body, []byte(`"action":"account.profile"`)) {
		t.Fatalf("profile did not persist after restart: %s", persisted.body)
	}
	lookup := managerRequest(t, manager, http.MethodGet, second.private+managerPath+"accounts?q=managed&classification="+
		url.QueryEscape("Свободный клиент"), writer, managerTestCommand{}, "", http.StatusOK)
	page := managerJSON[accountPage](t, lookup.body)
	if page.Summary.Total != 1 || len(page.Items) != 1 || !bytes.Contains(page.Items[0], []byte(`"version":2`)) {
		t.Fatalf("manager list did not use the saved profile: %s", lookup.body)
	}
	replayed := managerRequest(t, manager, http.MethodPatch, first.private+profilePath, writer, cmd,
		`{"reason":"private reason","display_name":" Managed account ","note":"private note","classification":"Свободный клиент"}`, http.StatusOK)
	if !bytes.Equal(replayed.body, applied.body) || replayed.etag != applied.etag {
		t.Fatalf("profile returned a different recorded response: %s / %s", applied.body, replayed.body)
	}
	managerRequest(t, manager, http.MethodPatch, second.private+profilePath, writer, cmd, `{"reason":"other"}`,
		http.StatusConflict).requireCode(t, "idempotency_conflict")

	stale := newManagerTestCommand(account, 1)
	conflict := managerRequest(t, manager, http.MethodPatch, second.private+profilePath, writer, stale,
		`{"note":null,"reason":"stale"}`, http.StatusConflict)
	if current := conflict.requireCode(t, "version_conflict").Version; current != 2 {
		t.Fatalf("stale profile mutation returned version %d", current)
	}
	unsupported := newManagerTestCommand(account, 2)
	managerRequest(t, manager, http.MethodPatch, second.private+profilePath, writer, unsupported,
		`{"classification":"Неизвестный статус","reason":"unsupported classification"}`, http.StatusUnprocessableEntity).
		requireCode(t, "classification_unavailable")
	unsupportedReceipt := managerRequest(t, manager, http.MethodGet, first.private+unsupported.receiptPath(),
		writer, managerTestCommand{}, "", http.StatusOK)
	if receipt := managerJSON[managerReceipt](t, unsupportedReceipt.body); receipt.State != "rejected" {
		t.Fatalf("ineligible classification did not register the rejection: %s", unsupportedReceipt.body)
	}

	clear := newManagerTestCommand(account, 2)
	cleared := managerRequest(t, manager, http.MethodPatch, first.private+profilePath, writer, clear,
		`{"display_name":null,"note":null,"reason":"clear optional fields"}`, http.StatusOK)
	if cleared.etag != `"3"` || displayName(cleared.body) != observedName ||
		!bytes.Contains(cleared.body, []byte(`"note":null`)) || !bytes.Contains(cleared.body, []byte(`"classification":"Свободный клиент"`)) {
		t.Fatalf("explicit null or omitted fields were not preserved: %s", cleared.body)
	}
	unchanged := managerRequest(t, manager, http.MethodPatch, second.private+profilePath, writer, newManagerTestCommand(account, 3),
		`{"note":null,"reason":"already empty"}`, http.StatusOK)
	if unchanged.etag != cleared.etag {
		t.Fatalf("unchanged profile advanced its version: %s", unchanged.etag)
	}
	rejected := managerRequest(t, manager, http.MethodPatch, first.private+profilePath, writer, stale,
		`{"note":null,"reason":"stale"}`, http.StatusConflict)
	if !bytes.Equal(rejected.body, conflict.body) {
		t.Fatalf("stale command replay returned a different version conflict: %s", rejected.body)
	}

	var events, matchingOutbox int
	mustManager(t, owner.QueryRow(ctx, `
		SELECT count(*),count(o.event_id) FILTER (WHERE o.payload->>'id'=e.id::text
			AND o.payload->>'kind'='account_profile_updated' AND o.payload->>'summary'='Обновлён профиль клиента'
			AND NOT(o.payload ?| ARRAY['reason','details','actor_id','note']))
		FROM platform_manager.account_change_events e LEFT JOIN platform_manager.account_event_outbox o ON o.event_id=e.id
		WHERE e.account_id=$1`, account).Scan(&events, &matchingOutbox))
	if events != 2 || matchingOutbox != 2 {
		t.Fatalf("profile changes have %d events and %d safe outbox entries", events, matchingOutbox)
	}
	var auditValues bool
	mustManager(t, owner.QueryRow(ctx, `
		SELECT actor_id=$2 AND reason='private reason' AND details#>>'{after,note}'='private note'
		FROM platform_manager.account_change_events WHERE command_id=$1`, cmd.id, writer.subject).Scan(&auditValues))
	if !auditValues {
		t.Fatal("profile audit lost the actor, reason, or changed values")
	}
	receiptResponse := managerRequest(t, manager, http.MethodGet, first.private+cmd.receiptPath(),
		writer, managerTestCommand{}, "", http.StatusOK)
	if receipt := managerJSON[managerReceipt](t, receiptResponse.body); receipt.Kind != profileCommandKind ||
		receipt.State != "completed" || receipt.OperationID != nil {
		t.Fatalf("invalid profile receipt: %s", receiptResponse.body)
	}
	managerRequest(t, manager, http.MethodGet, first.private+cmd.receiptPath(), foreign, managerTestCommand{}, "", http.StatusNotFound)
	managerRequest(t, manager, http.MethodGet, second.private+cmd.receiptPath(), revoked, managerTestCommand{}, "", http.StatusForbidden)
	managerRequest(t, manager, http.MethodPatch, second.private+profilePath, revoked, cmd, patch, http.StatusForbidden)
	listPath := managerPath + "accounts"
	list := managerRequest(t, manager, http.MethodGet, first.private+listPath+"?limit=1",
		writer, managerTestCommand{}, "", http.StatusOK)
	before := managerJSON[accountPage](t, list.body)
	if before.Next == nil || before.Summary.Overview["all"].Total != 2 ||
		before.Summary.Overview["all"].ByClassification["Свободный клиент"] != 1 {
		t.Fatalf("account overview is not based on the full snapshot: %s", list.body)
	}
	managerRequest(t, manager, http.MethodPatch, second.private+profilePath, writer, newManagerTestCommand(account, 3),
		`{"classification":"Клиент партнёра","reason":"missing partner"}`, http.StatusUnprocessableEntity).
		requireCode(t, "validation_failed")
	partner := managerRequest(t, manager, http.MethodPatch, second.private+profilePath,
		writer, newManagerTestCommand(account, 3),
		`{"classification":"Клиент партнёра","partner_name":" Fixture Partner ","reason":"confirmed by manager"}`, http.StatusOK)
	if partner.etag != `"4"` || !bytes.Contains(partner.body, []byte(`"partner_name":"Fixture Partner"`)) {
		t.Fatalf("partner assignment was not returned: %s", partner.body)
	}

	continued := managerRequest(t, manager, http.MethodGet, second.private+listPath+"?limit=1&cursor="+url.QueryEscape(*before.Next),
		writer, managerTestCommand{}, "", http.StatusOK)
	next := managerJSON[accountPage](t, continued.body)
	if !reflect.DeepEqual(next.Summary, before.Summary) {
		t.Fatalf("summary drifted between cursor pages: %s / %s", list.body, continued.body)
	}
	filter := "?renewal_channel=partner&data_group=no_data&q=fixture+partner&tariff=trial"
	withoutHistory := managerRequest(t, manager, http.MethodGet, first.private+listPath+filter,
		writer, managerTestCommand{}, "", http.StatusOK)
	if page := managerJSON[accountPage](t, withoutHistory.body); page.Summary.Total != 0 {
		t.Fatalf("partner profile matched before a license renewal: %s", withoutHistory.body)
	}
	addRenewal := func(channel string, recordedAt time.Time) {
		t.Helper()
		_, err := owner.Exec(ctx, `INSERT INTO platform_manager.account_license_history
		    (id,account_id,source,previous_until,license_until,observed_at,recorded_at,renewal_channel)
		    VALUES($1,$2,'amoSTART',$3::timestamptz,$3::timestamptz+interval '7 months',$3,$3,$4)`,
			uuid.New(), account, recordedAt, channel)
		mustManager(t, err)
	}
	addRenewal("partner", observedAt)
	filtered := managerRequest(t, manager, http.MethodGet,
		first.private+listPath+filter,
		writer, managerTestCommand{}, "", http.StatusOK)
	matched := managerJSON[accountPage](t, filtered.body)
	if matched.Summary.Total != 1 || matched.Summary.Overview["all"].Total != 2 ||
		matched.Summary.Overview["no_data"].ByClassification["Клиент партнёра"] != 1 ||
		!bytes.Contains(matched.Items[0], []byte(`"renewal_channel":"partner"`)) {
		t.Fatalf("partner and tariff filters disagreed with the overview: %s", filtered.body)
	}
	free := managerRequest(t, manager, http.MethodPatch, first.private+profilePath,
		writer, newManagerTestCommand(account, 4), `{"classification":"Свободный клиент","reason":"free again"}`, http.StatusOK)
	if !bytes.Contains(free.body, []byte(`"partner_name":null`)) {
		t.Fatalf("partner was retained after change to free: %s", free.body)
	}
	managerRequest(t, manager, http.MethodPatch, second.private+profilePath,
		writer, newManagerTestCommand(account, 5),
		`{"classification":"Клиент партнёра","partner_name":"Fixture Partner","reason":"review status"}`, http.StatusOK)
	own := managerRequest(t, manager, http.MethodPatch, first.private+profilePath,
		writer, newManagerTestCommand(account, 6),
		`{"classification":"Наш клиент","reason":"known returning client"}`, http.StatusOK)
	if own.etag != `"7"` || !bytes.Contains(own.body, []byte(`"classification":"Наш клиент"`)) ||
		!bytes.Contains(own.body, []byte(`"partner_name":null`)) {
		t.Fatalf("our client assignment did not replace the partner assignment: %s", own.body)
	}
	q := url.Values{"classification": {"Наш клиент"}}
	withHistory := managerRequest(t, manager, http.MethodGet, second.private+listPath+"?"+q.Encode(),
		writer, managerTestCommand{}, "", http.StatusOK)
	if page := managerJSON[accountPage](t, withHistory.body); len(page.Items) != 1 ||
		!bytes.Contains(page.Items[0], []byte(`"renewal_channel":"partner"`)) {
		t.Fatalf("classification change hid a recorded license renewal: %s", withHistory.body)
	}
	addRenewal("unknown", observedAt.Add(time.Hour))
	ownList := managerRequest(t, manager, http.MethodGet, second.private+listPath+"?"+q.Encode(),
		writer, managerTestCommand{}, "", http.StatusOK)
	ownPage := managerJSON[accountPage](t, ownList.body)
	if ownPage.Summary.Total != 1 || len(ownPage.Items) != 1 ||
		ownPage.Summary.Overview["all"].ByClassification["Наш клиент"] != 1 ||
		bytes.Contains(ownPage.Items[0], []byte(`"renewal_channel"`)) {
		t.Fatalf("our client assignment did not appear in the list and overview as expected: %s", ownList.body)
	}
	var product uuid.UUID
	mustManager(t, owner.QueryRow(ctx, `SELECT product_id FROM platform_manager.account_product_directory WHERE account_id=$1`, account).Scan(&product))
	feedback := func(product uuid.UUID, left bool) string {
		return fmt.Sprintf(`{"widget_feedback":{"product_id":"%s","left":%t},"reason":"feedback"}`, product, left)
	}
	managerRequest(t, manager, http.MethodPatch, first.private+profilePath, writer, newManagerTestCommand(account, 7), feedback(pilot.product, true), http.StatusUnprocessableEntity)
	mark := newManagerTestCommand(account, 7)
	for _, base := range []string{first.private, second.private} {
		res := managerRequest(t, manager, http.MethodPatch, base+profilePath, writer, mark, feedback(product, true), http.StatusOK)
		if res.etag != `"8"` {
			t.Fatalf("feedback version %s", res.etag)
		}
	}
	marked := managerRequest(t, manager, http.MethodGet, second.private+accountPath, writer, managerTestCommand{}, "", http.StatusOK)
	if !bytes.Contains(marked.body, []byte(`"feedback_product_ids":["`+product.String()+`"]`)) {
		t.Fatalf("missing saved feedback: %s", marked.body)
	}
	clearedFeedback := managerRequest(t, manager, http.MethodPatch, first.private+profilePath, writer, newManagerTestCommand(account, 8), feedback(product, false), http.StatusOK)
	if !bytes.Contains(clearedFeedback.body, []byte(`"feedback_product_ids":[]`)) {
		t.Fatal("feedback not cleared")
	}
	t.Run("change classification during TOP subscription", func(t *testing.T) {
		accountPath := second.private + accountPath
		profilePath := second.private + profilePath
		until := time.Now().AddDate(1, 0, 0).Format(time.DateOnly)
		grant := fmt.Sprintf(`{"action":"grant","plan":"top","seats":2,"deal_id":"123","ends_on":"%s"}`, until)
		renewer := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.renew"}}
		managerRequest(t, manager, http.MethodPost, accountPath+"/subscription", renewer,
			newManagerTestCommand(account, 9), grant, http.StatusOK)
		const free = `{"classification":"Свободный клиент","reason":"change during TOP"}`
		reader := managerTestActor{subject: uuid.New(), version: 1, grants: []string{"clients.read"}}
		managerRequest(t, manager, http.MethodPatch, profilePath, reader, newManagerTestCommand(account, 10), free, http.StatusForbidden)
		managerRequest(t, manager, http.MethodPatch, profilePath, writer, newManagerTestCommand(account, 9), free, http.StatusConflict).
			requireCode(t, "version_conflict")

		assertChange := func(version int64, state, previous, next, body string) {
			t.Helper()
			type result struct {
				Classification string
				Subscription   json.RawMessage
				Change         struct{ Source, Previous, Current string } `json:"classification_change"`
			}
			get := managerRequest(t, manager, http.MethodGet, accountPath, writer, managerTestCommand{}, "", http.StatusOK)
			var before, after result
			mustManager(t, json.Unmarshal(get.body, &before))
			var subscription struct{ State string }
			mustManager(t, json.Unmarshal(before.Subscription, &subscription))
			if subscription.State != state {
				t.Fatalf("expected %s TOP subscription, got %s", state, before.Subscription)
			}
			command := newManagerTestCommand(account, version)
			reply := managerRequest(t, manager, http.MethodPatch, profilePath, writer, command, body, http.StatusOK)
			mustManager(t, json.Unmarshal(reply.body, &after))
			if reply.etag != managerETag(version+1) || after.Classification != next ||
				after.Change.Source != "manual" || after.Change.Previous != previous || after.Change.Current != next ||
				!bytes.Equal(after.Subscription, before.Subscription) {
				t.Fatalf("unexpected profile or subscription after status change: %s", reply.body)
			}
			var eventRecorded bool
			mustManager(t, owner.QueryRow(ctx, `SELECT EXISTS (
				SELECT FROM platform_manager.account_change_events
				WHERE command_id=$1 AND kind='account_profile_updated' AND actor_id=$2
				AND details#>>'{before,classification}'=$3 AND details#>>'{after,classification}'=$4
			)`, command.id, writer.subject, previous, next).Scan(&eventRecorded))
			if !eventRecorded {
				t.Fatal("manual status change missing from account history")
			}
		}

		assertChange(10, "awaiting_users", "Наш клиент", "Свободный клиент", free)
		jobs, err := storage.Open(ctx, os.Getenv("PLATFORM_TEST_JOBS_DSN"), storage.Jobs, 1)
		mustManager(t, err)
		defer jobs.Close()
		publishRoster := func(active int) {
			t.Helper()
			tx, err := jobs.Begin(ctx)
			mustManager(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			roster := []accountCRMUser{{ID: "1", Active: true}, {ID: "2", Active: true}, {ID: "3", Active: true}}
			observation := accountObservation{Roster: roster[:active], Active: active}
			mustManager(t, tx.QueryRow(ctx, `SELECT statement_timestamp()`).Scan(&observation.At))
			_, err = publishAccountObservation(ctx, tx, accountRefreshPayload{Account: account, Component: refreshUsers},
				sourceScope{}, observation, queue.Outcome{}, true)
			mustManager(t, err)
			mustManager(t, tx.Commit(ctx))
		}
		publishRoster(2)
		assertChange(11, "active", "Свободный клиент", "Наш клиент",
			`{"classification":"Наш клиент","reason":"change during TOP"}`)
		publishRoster(3)
		publishRoster(3)
		assertChange(12, "suspended", "Наш клиент", "Свободный клиент", free)
	})
	_, err = owner.Exec(ctx, `DELETE FROM platform_lifecycle.scope WHERE integration_id=$1 AND amo_account_id=2542`, pilot.otherIntegration)
	mustManager(t, err)
	managerRequest(t, manager, http.MethodGet, first.private+cmd.receiptPath(), writer, managerTestCommand{}, "", http.StatusNotFound)
	managerRequest(t, manager, http.MethodPatch, second.private+profilePath, writer, cmd, patch, http.StatusNotFound)
}
