package productplatform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
)

func TestFreeWidgetRollingWindow(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	day := now.Truncate(24 * time.Hour)
	user := int64(7)
	f := freeEpisode{current: true, authorized: true, contactUser: &user,
		cycle: freeWidgetCycle{StartedAt: day.AddDate(0, 0, -20)}}
	for _, tc := range []struct {
		name  string
		dates []time.Time
		days  int
		state string
	}{
		{"two recent days", []time.Time{day.AddDate(0, 0, -13), now}, 2, "confirmed"},
		{"one recent day", []time.Time{day.AddDate(0, 0, -13).Add(-time.Nanosecond), now}, 1, "insufficient_data"},
		{"only old usage", []time.Time{day.AddDate(0, 0, -16), day.AddDate(0, 0, -14)}, 0, "no_usage"},
		{"UTC boundary", []time.Time{day.Add(-time.Second), day}, 2, "confirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.cycle.UsageDates = tc.dates
			f.cycle.ActiveDays = len(tc.dates)
			got := summarizeFreeWidget([]freeEpisode{f}, defaultFreeWidgetConfig(), now, false)
			if got.ActiveDays != tc.days || got.UsageState != tc.state || got.Cycles[0].ActiveDays != len(tc.dates) || got.LastUsedAt == nil || !got.LastUsedAt.Equal(tc.dates[len(tc.dates)-1]) {
				t.Fatalf("unexpected observation %+v", got)
			}
		})
	}
}

func TestFreeWidgetOfferRequiresLifecycleAndBothGrants(t *testing.T) {
	for _, tc := range []struct{ read, write, extended bool }{
		{false, true, true}, {true, false, true}, {true, true, false},
	} {
		req := httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(fmt.Sprintf(
			`{"reason":"fixture","offer_confirmation":{"offer_id":"%s","product_id":"%s","decision":"confirmed"}}`, uuid.New(), uuid.New())))
		req.SetPathValue("id", uuid.NewString())
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
		req.Header.Set("If-Match", `"1"`)
		if tc.extended {
			req.Header.Set("X-Platform-Widget-Lifecycle", "1")
		}
		env := managerEnvelope{Actor: managerActor{Grants: map[string]bool{"clients.read": tc.read, "clients.write": tc.write}}}
		response := httptest.NewRecorder()
		(managerHTTP{}).updateAccountProfile(response, req, env)
		if response.Code != http.StatusForbidden {
			t.Fatalf("grants %+v: status %d", tc, response.Code)
		}
	}
}

func TestFreeWidgetProfilePolicy(t *testing.T) {
	ownerDSN, jobsDSN := os.Getenv("PLATFORM_TEST_OWNER_DSN"), os.Getenv("PLATFORM_TEST_JOBS_DSN")
	if ownerDSN == "" || jobsDSN == "" {
		t.Skip("requires a disposable migrated Platform database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, ownerDSN, storage.Owner, 1)
	mustManager(t, err)
	defer owner.Close()
	jobs, err := storage.Open(ctx, jobsDSN, storage.Jobs, 3)
	mustManager(t, err)
	defer jobs.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := owner.Exec(ctx, q, args...)
		mustManager(t, err)
	}
	clear := func() {
		exec(`TRUNCATE platform_lifecycle.accounts,platform_lifecycle.products,platform_lifecycle.cursors,platform_lifecycle.inbox CASCADE`)
	}
	defer clear()
	f := newFreeProfileRegressionFixture(t, owner, jobs, clear)
	day := f.now.Truncate(24 * time.Hour)
	f.record(wire.Installed, 1, day.AddDate(0, 0, -7))
	cfg := defaultFreeWidgetConfig()
	profile := func(wantAccess bool, exclusion string) freeWidgetProfile {
		t.Helper()
		p, err := loadFreeWidgetProfile(ctx, jobs, f.accountID, cfg, f.now)
		mustManager(t, err)
		if len(p.Widgets) != 1 || p.Widgets[0].EffectiveFreeAccess == nil || *p.Widgets[0].EffectiveFreeAccess != wantAccess || p.OfferExclusion != exclusion || (exclusion != "" && len(p.Offers) > 0) {
			t.Fatalf("unexpected access or exclusion: %+v", p)
		}
		return p
	}
	activate := func(generation int64) {
		t.Helper()
		exec(`INSERT INTO platform_manager.installation_contacts(episode_id,amo_user_id,name,phone,consent_version)
          SELECT id,9001,'Fixture','+19995550000','contact-v1' FROM platform_lifecycle.episodes WHERE installation_id=$1 AND generation=$2`, f.installation, generation)
	}
	usage := func(generation int64, at time.Time) {
		t.Helper()
		exec(`INSERT INTO platform_lifecycle.widget_usage_events(event_id,account_id,product_id,installation_id,generation,authorization_sequence,product_code,feature,applied_at,observed_at,source,body)
         VALUES($1,$2,$3,$4,$5,$7,'rkrs_compact_fields','compact_fields_applied',$6,$6,'widget','{}')`,
			uuid.New(), f.accountID, f.productID, f.installation, generation, at, f.sequence)
	}
	profile(false, "insufficient_data")
	activate(1)
	profile(true, "insufficient_data")
	if f.managerItem().Access.Active {
		t.Fatal("FREE access changed the commercial term")
	}
	boundary := day.AddDate(0, 0, -3)
	usage(1, boundary)
	f.record(wire.Uninstalled, 1, boundary)
	profile(false, "insufficient_data")
	f.record(wire.Reinstalled, 2, boundary)
	p := profile(false, "insufficient_data")
	if p.Contact.Present || p.Widgets[0].ActiveDays != 0 || p.Widgets[0].Cycles[0].ActiveDays != 1 {
		t.Fatal("previous contact or usage leaked across equal timestamps")
	}
	activate(2)
	usage(2, boundary.Add(time.Hour))
	profile(true, "insufficient_data")
	usage(2, day.AddDate(0, 0, -1))
	p = profile(true, "no_consent")
	raw, err := json.Marshal(p)
	mustManager(t, err)
	if p.Contact.Allowed || !p.Contact.Present || bytes.Contains(raw, []byte("retention_")) || p.Widgets[0].ActiveDays != 2 {
		t.Fatal("activation granted permission or fabricated retention")
	}
	exec(`UPDATE platform_lifecycle.products SET availability='archived' WHERE id=$1`, f.productID)
	profile(false, "insufficient_data")
	exec(`UPDATE platform_lifecycle.products SET availability='active' WHERE id=$1`, f.productID)
	exec(`UPDATE platform_manager.account_profiles SET classification='Запрет работы' WHERE account_id=$1`, f.accountID)
	profile(false, "work_blocked")
	_, err = f.lifecycle.storeActivation(ctx, wire.ActivationRequest{Scope: wire.ActivationScope{Installation: f.installation,
		Integration: f.integration, Account: f.amoAccount, Generation: 2, AuthorizationSequence: f.sequence}})
	if !errors.Is(err, errWidgetBlocked) {
		t.Fatalf("blocked FREE lookup: %v", err)
	}
	var access bool
	mustManager(t, owner.QueryRow(ctx, `SELECT effective_free_access FROM platform_access.free_widget_access WHERE installation_id=$1`, f.installation).Scan(&access))
	if access {
		t.Fatal("blocked account granted FREE access")
	}
	exec(`UPDATE platform_manager.account_profiles SET classification='Клиент партнёра',partner_name='Fixture' WHERE account_id=$1`, f.accountID)
	profile(true, "partner_account")
	exec(`UPDATE platform_manager.account_profiles SET classification='Свободный клиент',partner_name=NULL WHERE account_id=$1`, f.accountID)
	cfg.offerPermission = func(r freeOfferRecipient) freeOfferPermission {
		return freeOfferPermission{Recipient: r, OptedOut: true, Until: f.now.Add(time.Hour), ConsentVersion: "fixture-offers", RetentionUntil: f.now.Add(2 * time.Hour)}
	}
	profile(true, "contact_opt_out")
	cfg.offerPermission = func(r freeOfferRecipient) freeOfferPermission {
		return freeOfferPermission{Recipient: r, Until: f.now, ConsentVersion: "fixture-offers", RetentionUntil: f.now.Add(2 * time.Hour)}
	}
	profile(true, "no_consent")
	cfg.offerPermission = func(r freeOfferRecipient) freeOfferPermission {
		return freeOfferPermission{Recipient: r, Until: f.now.Add(time.Hour), ConsentVersion: "fixture-offers"}
	}
	profile(true, "no_consent")
	cfg.offerPermission = func(r freeOfferRecipient) freeOfferPermission {
		r.UserID++
		return freeOfferPermission{Recipient: r, Until: f.now.Add(time.Hour), ConsentVersion: "fixture-offers", RetentionUntil: f.now.Add(2 * time.Hour)}
	}
	profile(true, "no_consent")
	cfg.offerPermission = func(r freeOfferRecipient) freeOfferPermission {
		return freeOfferPermission{Recipient: r, Until: f.now.Add(time.Hour), ConsentVersion: "fixture-offers", RetentionUntil: f.now.Add(2 * time.Hour)}
	}
	profile(true, "no_catalog_offers")
	for _, line := range []string{"FREE", "TOP", "PRO"} {
		id := uuid.New()
		exec(`INSERT INTO platform_lifecycle.products(id,code,display_name,line)
               VALUES($1,$2,'Fixture',$3)`, id, "fixture-"+strings.ToLower(line), line)
		exec(`INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule) VALUES($1,1,'none')`, id)
		exec(`UPDATE platform_lifecycle.products SET catalog_version=1,catalog_policy_version=1,availability='active',links='[]' WHERE id=$1`, id)
	}
	p = profile(true, "")
	if len(p.Offers) != 3 {
		t.Fatalf("expected one candidate per line, got %d", len(p.Offers))
	}
	for _, offer := range p.Offers {
		if offer.ProductID == f.productID || offer.Activity != "returned_active_usage" || offer.State != "available" || !offer.FreshUntil.Equal(f.now.Add(time.Hour)) {
			t.Fatalf("invalid offer %+v", offer)
		}
	}
	offer := p.Offers[0]
	store := managerStore{pool: jobs}
	run := func(cmd managerCommand, patch profilePatch) (managerOutcome, error) {
		return store.mutate(ctx, cmd, patch, func(ctx context.Context, tx pgx.Tx) (managerOutcome, error) {
			return updateAccountProfileConfigured(ctx, tx, cmd, patch, cfg)
		})
	}
	command := func() managerCommand {
		return managerCommand{
			ID: uuid.New(), Key: uuid.New(), Subject: uuid.New(), RequestID: uuid.New(), Account: f.accountID, Kind: profileCommandKind, Version: 1}
	}
	decision := func(value string) profilePatch {
		return profilePatch{Reason: "fixture", OfferConfirmation: &offerConfirmation{
			OfferID: offer.ID.String(), ProductID: offer.ProductID.String(), Decision: value}}
	}
	bad := decision("confirmed")
	bad.OfferConfirmation.ProductID = uuid.NewString()
	out, err := run(command(), bad)
	mustManager(t, err)
	if out.status != http.StatusUnprocessableEntity {
		t.Fatal("unrelated product accepted")
	}
	type result struct {
		cmd   managerCommand
		patch profilePatch
		out   managerOutcome
		err   error
	}
	done := make(chan result, 2)
	for _, value := range []string{"confirmed", "declined"} {
		go func() {
			cmd, patch := command(), decision(value)
			outcome, err := run(cmd, patch)
			done <- result{cmd, patch, outcome, err}
		}()
	}
	a, b := <-done, <-done
	mustManager(t, a.err)
	mustManager(t, b.err)
	if b.out.status == http.StatusOK {
		a, b = b, a
	}
	if a.out.status != http.StatusOK || b.out.status != http.StatusConflict || a.out.etag == nil || *a.out.etag != managerETag(2) {
		t.Fatalf("status pair %d, %d", a.out.status, b.out.status)
	}
	out, err = run(a.cmd, a.patch)
	mustManager(t, err)
	if out.status != http.StatusOK || !bytes.Equal(out.body, a.out.body) {
		t.Fatal("lost command receipt")
	}
	retry := command()
	retry.Version = 2
	out, err = run(retry, b.patch)
	mustManager(t, err)
	if out.status != http.StatusConflict {
		t.Fatal("overwrote the first manager's decision")
	}
	var actor uuid.UUID
	var state, reason string
	mustManager(t, owner.QueryRow(ctx, `SELECT actor_id,state,reason FROM platform_manager.sales_offers WHERE id=$1`, offer.ID).Scan(&actor, &state, &reason))
	if actor != a.cmd.Subject || state != a.patch.OfferConfirmation.Decision || reason != a.patch.Reason {
		t.Fatal("manager decision lost its audit information")
	}
	// A matching subscription excludes the entire paid line, even if no
	// installation exists yet for the specific target product.
	exec(`INSERT INTO platform_manager.account_rosters(account_id,roster,active_count,evidence_id,observed_at,fresh_until)
	 VALUES($1,'[{"id":"9001","name":"Fixture","is_active":true,"is_admin":true}]',1,$2,now(),now()+interval '1 day')`, f.accountID, uuid.New())
	sub := subscriptionInput{Plan: "unified", Action: "grant", Seats: 2, Deal: "80001", EndsOn: f.now.AddDate(0, 0, 7).Format(time.DateOnly)}
	subCmd := command()
	subCmd.Version = 2
	subCmd.Kind = subscriptionCommandKind
	out, err = store.mutate(ctx, subCmd, sub, func(ctx context.Context, tx pgx.Tx) (managerOutcome, error) {
		return applySubscription(ctx, tx, subCmd, sub)
	})
	mustManager(t, err)
	if out.status != http.StatusOK {
		t.Fatalf("synthetic subscription failed: %d", out.status)
	}
	p = profile(true, "")
	if len(p.Offers) != 1 || p.Offers[0].OfferKind != "widget" {
		t.Fatal("a product covered by a subscription was offered again")
	}
	// Core deduplicates per generation and UTC day. Rotating OAuth later
	// that same day must leave both existing facts and the decision intact.
	reauth := day.AddDate(0, 0, -1).Add(time.Hour)
	f.record(wire.Reauthorized, 2, reauth)
	p = profile(true, "")
	current := p.Widgets[0]
	if current.ActiveDays != 2 || current.Cycles[1].ActiveDays != 2 || current.ReinstallCount != 1 ||
		current.LastUsedAt == nil || !current.LastUsedAt.Equal(day.AddDate(0, 0, -1)) ||
		current.ConnectedAt == nil || !current.ConnectedAt.Equal(reauth) {
		t.Fatal("reauthorization reset usage or changed episode history")
	}
	if len(p.Offers) != 1 || p.Offers[0].ID != offer.ID || p.Offers[0].State != state {
		t.Fatal("same-cycle login lost the existing decision")
	}
	f.record(wire.AuthorizationChanged, 2, f.now)
	profile(false, "insufficient_data")
}
