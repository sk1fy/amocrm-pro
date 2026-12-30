package workforcecore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
	"github.com/sk1fy/amocrm-pro/internal/webhook"
)

type fakeCRM struct {
	lead                            amocrm.LeadState
	mode                            string
	patches, prepares, reads, pages int
}

func (f *fakeCRM) GetLeadSnapshot(context.Context, uuid.UUID, int64) (amocrm.LeadState, error) {
	f.reads++
	if f.mode == "unavailable" && f.patches > 0 {
		return amocrm.LeadState{}, context.DeadlineExceeded
	}
	return f.lead, nil
}
func (f *fakeCRM) PrepareLeadResponsible(context.Context, uuid.UUID) (amocrm.LeadResponsibleMutation, error) {
	f.prepares++
	return f, nil
}
func (f *fakeCRM) DistributionUser(_ context.Context, _ uuid.UUID, id int64) (amocrm.DistributionUser, error) {
	active := f.mode != "inactive"
	r := amocrm.DistributionRights{IsActive: &active, Leads: map[string]string{"view": "M", "edit": "M"}}
	if strings.HasPrefix(f.mode, "role") {
		role := int64(18)
		r.RoleID = &role
	}
	return amocrm.DistributionUser{ID: id, Rights: r}, nil
}
func (f *fakeCRM) DistributionRole(context.Context, uuid.UUID, int64) (amocrm.DistributionRights, error) {
	if f.mode == "role_error" {
		return amocrm.DistributionRights{}, context.DeadlineExceeded
	}
	return amocrm.DistributionRights{Leads: map[string]string{"view": "A", "edit": "A"}, StatusRights: []amocrm.StatusRight{
		{EntityType: "leads", PipelineID: 20, StatusID: 30, Rights: map[string]string{"view": "A", "edit": "D"}},
	}}, nil
}
func (f *fakeCRM) Assign(_ context.Context, id, target int64) (amocrm.LeadResponsibleResult, error) {
	f.patches++
	if id != f.lead.ID {
		panic("wrong lead")
	}
	if f.mode != "lost" {
		f.lead.UpdatedAt++
		f.lead.ResponsibleUserID = target
	}
	if f.mode == "lost" || f.mode == "lost_applied" {
		return amocrm.LeadResponsibleResult{}, &amocrm.ResponsibleDispatchError{Dispatched: true, Cause: context.DeadlineExceeded}
	}
	ack := f.lead.UpdatedAt
	if f.mode == "manual" {
		f.lead.ResponsibleUserID = 3
		f.lead.UpdatedAt++
	}
	return amocrm.LeadResponsibleResult{HTTPStatus: 200, Accepted: true, UpdatedAt: ack}, nil
}
func (f *fakeCRM) DoJSON(_ context.Context, _ uuid.UUID, method, path string, body, out any) error {
	f.pages++
	u, err := url.Parse(path)
	if err != nil || u.Host != "" || u.Path != "/api/v4/leads" || body != nil || method != http.MethodGet || u.Query().Get("filter[statuses][0][pipeline_id]") != "20" ||
		u.Query().Get("filter[statuses][0][status_id]") != "30" || u.Query().Get("page") != fmt.Sprint(f.pages) {
		return fmt.Errorf("unexpected CRM path %s", path)
	}
	next := "null"
	if f.pages == 1 || f.mode == "overflow" {
		next = `{"href":"https://untrusted.test"}`
	}
	id := f.pages
	if f.mode == "duplicate" {
		id = 1
	}
	return json.Unmarshal([]byte(fmt.Sprintf(`{"_embedded":{"leads":[{"id":%d,"pipeline_id":20,"status_id":30,"responsible_user_id":1}]},"_links":{"next":%s}}`, id, next)), out)
}

type fixture struct {
	*Adapter
	s    api.WorkforceScope
	c    api.WorkforceAssignment
	fake *fakeCRM
}

func setup(t *testing.T, mode string) *fixture {
	t.Helper()
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	s := api.WorkforceScope{InstallationID: uuid.New(), IntegrationID: uuid.New(), OwnerID: uuid.New(), AccountID: 123,
		Generation: 1, AuthorizationSequence: 7, Product: api.DistributionProduct}
	c := api.WorkforceAssignment{ID: uuid.New(), Expected: api.WorkforceLead{ID: 10, PipelineID: 20, StatusID: 30, ResponsibleUserID: 1, UpdatedAt: 123}, TargetUserID: 2, ValidUntil: time.Now().Add(time.Minute)}
	fake := &fakeCRM{lead: amocrm.LeadState{ID: 10, PipelineID: 20, StatusID: 30, ResponsibleUserID: 1, UpdatedAt: 123}}
	f := &fixture{New(pool, fake, func(context.Context, api.WorkforceScope) error { return nil }), s, c, fake}
	f.exec(t, `INSERT INTO integrations(id,code,client_id,client_secret_ciphertext,redirect_uri) VALUES($1,$2,$3,'x','https://example.test')`, s.IntegrationID, uuid.NewString(), uuid.NewString())
	f.exec(t, `INSERT INTO installations(id,integration_id,account_id,account_domain,status,webhook_settings)
 VALUES($1,$2,123,'test.amocrm.ru','active','["update_lead","status_lead","delete_lead","add_contact"]')`, s.InstallationID, s.IntegrationID)
	f.exec(t, `INSERT INTO integration_services(integration_id,service_code,enabled) VALUES($1,'workforce-distribution',true)`, s.IntegrationID)
	f.exec(t, ownerInsert, s.OwnerID, s.InstallationID, s.IntegrationID, mode)
	return f
}

const ownerInsert = `INSERT INTO workforce_owners(owner_id,installation_id,integration_id,account_id,generation,authorization_sequence,mode,created_at)
 VALUES($1,$2,$3,123,1,7,$4,to_timestamp(100))`

func (f *fixture) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}
func (f *fixture) assign(t *testing.T, want string) {
	t.Helper()
	result, err := f.Assign(t.Context(), f.s, f.c)
	if err != nil || result.State != want {
		t.Fatalf("assign = %+v, %v, want %s", result, err, want)
	}
}

func TestAssignmentReplay(t *testing.T) {
	for _, tt := range []struct {
		mode, want string
		patches    int
	}{
		{"success", "assigned", 1}, {"manual", "conflict", 1}, {"inactive", "recipient_unavailable", 0}, {"lost_applied", "observed_target", 1},
		{"role_denied", "recipient_unavailable", 0},
		{"stale", "conflict", 0}, {"expired", "expired", 0}, {"keep", "already_target", 0},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			f := setup(t, "active")
			f.fake.mode = tt.mode
			switch tt.mode {
			case "stale":
				f.fake.lead.UpdatedAt++
			case "expired":
				f.c.ValidUntil = time.Now().Add(-time.Minute)
			case "keep":
				f.c.TargetUserID = 1
			}
			f.assign(t, tt.want)
			reads := f.fake.reads
			f.assign(t, tt.want)
			if f.fake.patches != tt.patches || f.fake.reads != reads {
				t.Fatalf("unexpected CRM effects %+v", f.fake)
			}
			f.c.TargetUserID = 100
			if _, err := f.Assign(t.Context(), f.s, f.c); !errors.Is(err, api.ErrWorkforceConflict) {
				t.Fatal("changed command accepted", err)
			}
		})
	}
}
func TestLostResponseAndGuard(t *testing.T) {
	f := setup(t, "active")
	f.fake.mode = "lost"
	f.assign(t, "unknown")
	f.assign(t, "unknown")
	first := f.c.ID
	f.c.ID = uuid.New()
	f.assign(t, "rejected")
	f.c.ID = first
	f.exec(t, `UPDATE workforce_assignment_attempts SET dispatched_at=now()-interval '11 minutes' WHERE id=$1`, first)
	f.assign(t, "unconfirmed")
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM workforce_owners`); err == nil {
		t.Fatal("cutover with unresolved lead")
	}
	if f.fake.patches != 1 {
		t.Fatal("PATCH replayed")
	}
}
func TestConfirmAfterLostRead(t *testing.T) {
	f := setup(t, "active")
	f.fake.mode = "unavailable"
	f.assign(t, "confirming")
	f.fake.mode = ""
	f.assign(t, "assigned")
	if f.fake.patches != 1 {
		t.Fatal("PATCH replayed")
	}
}
func TestOwnerGates(t *testing.T) {
	f := setup(t, "shadow")
	ctx := t.Context()
	bind := `INSERT INTO distribution_bindings(id,company_id,installation_id,integration_id,account_id,revision,intent_id,confirmed_by) VALUES(gen_random_uuid(),gen_random_uuid(),$1,$2,123,1,gen_random_uuid(),1)`
	f.exec(t, bind, f.s.InstallationID, f.s.IntegrationID)
	f.assign(t, "shadow")
	if f.fake.patches != 0 || f.fake.prepares != 0 {
		t.Fatal("shadow prepared write")
	}
	if _, err := f.pool.Exec(ctx, `UPDATE workforce_owners SET mode='active'`); err == nil {
		t.Fatal("shadow activated without new owner")
	}
	f.exec(t, `DELETE FROM workforce_owners`)
	if _, err := f.pool.Exec(ctx, ownerInsert, f.s.OwnerID, f.s.InstallationID, f.s.IntegrationID, "shadow"); err == nil {
		t.Fatal("reused shadow epoch")
	}
	newID := uuid.New()
	if _, err := f.pool.Exec(ctx, ownerInsert, newID, f.s.InstallationID, f.s.IntegrationID, "active"); err == nil {
		t.Fatal("dual writers")
	}
	f.exec(t, `UPDATE distribution_bindings SET state='revoked'`)
	f.exec(t, ownerInsert, newID, f.s.InstallationID, f.s.IntegrationID, "active")
	if _, err := f.pool.Exec(ctx, bind, f.s.InstallationID, f.s.IntegrationID); err == nil {
		t.Fatal("legacy took active account")
	}
	if _, err := f.Assign(ctx, f.s, f.c); !errors.Is(err, api.ErrWorkforceDenied) {
		t.Fatal("old epoch accepted", err)
	}
	f.s.OwnerID = newID
	f.s.AuthorizationSequence++
	if _, err := f.Observe(ctx, f.s, 10); !errors.Is(err, api.ErrWorkforceDenied) {
		t.Fatal("mismatched scope accepted", err)
	}
}
func TestStageLoad(t *testing.T) {
	f := setup(t, "active")
	counts, err := f.StageLoad(t.Context(), f.s, 20, 30)
	if err != nil || counts[1] != 2 {
		t.Fatal(counts, err)
	}
	for _, mode := range []string{"duplicate", "overflow"} {
		f.fake.pages = 0
		f.fake.mode = mode
		counts, err = f.StageLoad(t.Context(), f.s, 20, 30)
		if !errors.Is(err, amocrm.ErrIncompleteResponse) || counts != nil || f.fake.pages > 20 {
			t.Fatal(counts, err)
		}
	}
}

func TestDeliveryFrozenAndRetried(t *testing.T) {
	f := setup(t, "active")
	ctx := t.Context()
	w := webhook.NewStore(f.pool)
	raw := []byte("leads[status][0][id]=10&leads[status][0][status_id]=30&leads[status][0][old_status_id]=29&leads[status][0][pipeline_id]=20&leads[status][0][last_modified]=123&leads[status][0][name]=private&contacts[add][0][id]=5")
	parse := func() {
		id, err := w.SaveDeliveryAndEnqueue(ctx, f.s.InstallationID, uuid.New(), "application/x-www-form-urlencoded", raw)
		if err != nil {
			t.Fatal(err)
		}
		d, err := w.GetDelivery(ctx, id, f.s.InstallationID)
		if err != nil {
			t.Fatal(err)
		}
		events, err := webhook.ParseAllowed(d.InstallationID, raw, d.WebhookEvents)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.SaveParsedEvents(ctx, d, events); err != nil {
			t.Fatal(err)
		}
	}
	parse()
	parse()
	var deliveries int
	var payload string
	if err := f.pool.QueryRow(ctx, `SELECT count(*),max(frozen_payload::text) FROM webhook_consumer_receipts
 WHERE consumer_id='core-workforce-v1' AND job_id IS NULL`).Scan(&deliveries, &payload); err != nil || deliveries != 1 || strings.Contains(payload, "private") {
		t.Fatal("invalid frozen event", deliveries, err)
	}
	var first api.WorkforceEvent
	ingest := func(_ context.Context, s api.WorkforceScope, e api.WorkforceEvent) error {
		if s != f.s || e.Kind != "status" || e.OldStatusID != 29 || e.StatusID != 30 || e.LeadID != 10 || e.PipelineID != 20 || e.OccurredAt.Unix() != 123 {
			t.Fatalf("invalid delivery %+v %+v", s, e)
		}
		if first.ID == uuid.Nil {
			first = e
			return context.DeadlineExceeded
		}
		if e != first {
			t.Fatal("event changed on retry")
		}
		return nil
	}
	for i := 0; i < 2; i++ {
		if ok, err := f.deliverOne(ctx, ingest); err != nil || !ok {
			t.Fatal(ok, err)
		}
		f.exec(t, `UPDATE webhook_consumer_receipts SET workforce_ready_at=now() WHERE state='pending'`)
	}
	if ok, err := f.deliverOne(ctx, ingest); err != nil || ok || first.ID == uuid.Nil {
		t.Fatal(ok, err)
	}
}

func TestUnavailableRoleAndRevocation(t *testing.T) {
	f := setup(t, "active")
	f.fake.mode = "role_error"
	if _, err := f.Assign(t.Context(), f.s, f.c); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("role lookup failed open", err)
	}
	f.fake.mode = ""
	// Revoke between the preflight snapshot and the final dispatch gate.
	f.authorize = func(context.Context, api.WorkforceScope) error {
		if f.fake.reads > 0 {
			return api.ErrWorkforceDenied
		}
		return nil
	}
	f.assign(t, "rejected")
	if f.fake.patches != 0 {
		t.Fatal("unauthorized dispatch")
	}
}

func TestConcurrentLegacyAndWorkforceActivation(t *testing.T) {
	f := setup(t, "shadow")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f.exec(t, `DELETE FROM workforce_owners`)
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, ownerInsert, uuid.New(), f.s.InstallationID, f.s.IntegrationID, "active"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.pool.Exec(ctx, `INSERT INTO distribution_bindings(id,company_id,installation_id,integration_id,account_id,revision,intent_id,confirmed_by)
 VALUES(gen_random_uuid(),gen_random_uuid(),$1,$2,123,1,gen_random_uuid(),1)`, f.s.InstallationID, f.s.IntegrationID)
		done <- err
	}()
	var waiting bool
	for !waiting {
		err = f.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE locktype='advisory' AND NOT granted AND
 database=(SELECT oid FROM pg_database WHERE datname=current_database()))`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if !waiting {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "workforce owns account") {
		t.Fatalf("legacy activation got %v", err)
	}
}

func TestBeforeCutoverIsNotAnEntry(t *testing.T) {
	s := api.WorkforceScope{OwnerID: uuid.New(), InstallationID: uuid.New(), Product: api.DistributionProduct}
	scope, _ := json.Marshal(struct {
		api.WorkforceScope
		OwnerSince time.Time
	}{s, time.Unix(100, 0)})
	f := webhook.FrozenConsumer{ReceiptID: uuid.New(), ConsumerID: webhook.WorkforceConsumer, Scope: scope}
	id := int64(3)
	at := time.Unix(90, 0)
	f.Event.EntityID = &id
	f.Event.InstallationID = s.InstallationID
	f.Event.EntityType = "leads"
	f.Event.EventType = "status"
	f.Event.ReceivedAt = time.Unix(200, 0)
	f.Event.Payload = json.RawMessage(`{"pipeline_id":"1","status_id":"2","old_status_id":"5"}`)
	for _, occurred := range []*time.Time{&at, nil} {
		f.Event.EventAt = occurred
		raw, _ := json.Marshal(f)
		_, e, err := decodeEvent(f.ReceiptID, s.InstallationID, raw)
		if err != nil || e.Kind != "reconcile" {
			t.Fatalf("accepted historical transition %+v %v", e, err)
		}
	}
}

func TestRestoreOnlyReconcilesAndMapsRPCFailures(t *testing.T) {
	f := setup(t, "shadow")
	ctx := t.Context()
	f.exec(t, `UPDATE installations SET webhook_settings='["restore_lead"]'`)
	f.exec(t, `INSERT INTO integration_services(integration_id,service_code,enabled) VALUES($1,'lead-distribution',true)`, f.s.IntegrationID)
	f.exec(t, `INSERT INTO distribution_bindings(id,company_id,installation_id,integration_id,account_id,revision,intent_id,confirmed_by)
 VALUES(gen_random_uuid(),gen_random_uuid(),$1,$2,123,1,gen_random_uuid(),1)`, f.s.InstallationID, f.s.IntegrationID)
	w := webhook.NewStore(f.pool)
	for i, tc := range []struct {
		code          api.Code
		state, reason string
	}{
		{api.PermissionDenied, "ignored", "access_revoked"},
		{api.InvalidArgument, "blocked", "invalid_event"},
		{api.Conflict, "blocked", "inbox_conflict"},
	} {
		leadID := int64(100 + i)
		raw := []byte(fmt.Sprintf("leads[restore][0]=%d", leadID))
		id, err := w.SaveDeliveryAndEnqueue(ctx, f.s.InstallationID, uuid.New(), "application/x-www-form-urlencoded", raw)
		if err != nil {
			t.Fatal(err)
		}
		d, err := w.GetDelivery(ctx, id, f.s.InstallationID)
		if err != nil {
			t.Fatal(err)
		}
		events, err := webhook.ParseAllowed(d.InstallationID, raw, d.WebhookEvents)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.SaveParsedEvents(ctx, d, events); err != nil {
			t.Fatal(err)
		}
		var receipt uuid.UUID
		ok, err := f.deliverOne(ctx, func(_ context.Context, s api.WorkforceScope, e api.WorkforceEvent) error {
			if s != f.s || e.Kind != "reconcile" || e.LeadID != leadID {
				t.Fatal("restoration was treated as an entry", e)
			}
			receipt = e.ID
			return api.Fail(tc.code, "test RPC failure")
		})
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		var state, reason string
		if err = f.pool.QueryRow(ctx, `SELECT state,disposition FROM webhook_consumer_receipts WHERE id=$1`, receipt).Scan(&state, &reason); err != nil || state != tc.state || reason != tc.reason {
			t.Fatal(state, reason, err)
		}
	}
}
