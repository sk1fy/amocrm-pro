package servicerpc

import (
	"context"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/corepolicy"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/servicerpc/pb"
)

type workforceCall struct {
	caller, method string
	args           []any
}

type workforceReceiver struct {
	last atomic.Pointer[workforceCall]
	view api.WorkforceView
	refs api.WorkforceReferences
	lead api.WorkforceLead
	err  error
}

func (r *workforceReceiver) record(ctx context.Context, method string, args ...any) error {
	r.last.Store(&workforceCall{corepolicy.Caller(ctx), method, args})
	return r.err
}

func (r *workforceReceiver) Bootstrap(ctx context.Context, a api.WorkforceActor) (api.WorkforceView, error) {
	return r.view, r.record(ctx, "Bootstrap", a)
}

func (r *workforceReceiver) References(ctx context.Context, a api.WorkforceActor) (api.WorkforceReferences, error) {
	return r.refs, r.record(ctx, "References", a)
}

func (r *workforceReceiver) Save(ctx context.Context, c api.WorkforceCommand) (int64, error) {
	return c.Version + 1, r.record(ctx, "Save", c)
}

func (r *workforceReceiver) Ingest(ctx context.Context, s api.WorkforceScope, e api.WorkforceEvent) error {
	return r.record(ctx, "Ingest", s, e)
}

func (r *workforceReceiver) Directory(ctx context.Context, a api.WorkforceActor) (api.WorkforceReferences, error) {
	return r.refs, r.record(ctx, "Directory", a)
}

func (r *workforceReceiver) Check(ctx context.Context, s api.WorkforceScope) error {
	return r.record(ctx, "Check", s)
}

func (r *workforceReceiver) Refresh(ctx context.Context, s api.WorkforceScope) (api.WorkforceReferences, error) {
	return r.refs, r.record(ctx, "Refresh", s)
}

func (r *workforceReceiver) Observe(ctx context.Context, s api.WorkforceScope, id int64) (api.WorkforceLead, error) {
	return r.lead, r.record(ctx, "Observe", s, id)
}

func (r *workforceReceiver) StageLoad(ctx context.Context, s api.WorkforceScope, pipeline, status int64) (map[int64]int, error) {
	return map[int64]int{7: 0, 9: 2}, r.record(ctx, "StageLoad", s, pipeline, status)
}

func (r *workforceReceiver) Assign(ctx context.Context, s api.WorkforceScope, a api.WorkforceAssignment) (api.WorkforceAssignmentResult, error) {
	lead := a.Expected
	lead.ResponsibleUserID = a.TargetUserID
	return api.WorkforceAssignmentResult{State: "assigned", Lead: lead}, r.record(ctx, "Assign", s, a)
}

func workforceTestActor() api.WorkforceActor {
	return api.WorkforceActor{
		Scope: api.WorkforceScope{AccountID: 31, InstallationID: uuid.New(), IntegrationID: uuid.New(),
			Generation: 3, AuthorizationSequence: 8, Product: api.DistributionProduct, OwnerID: uuid.New()},
		UserID: 7, Ticket: uuid.New(), Action: "bootstrap",
	}
}

func TestWorkforceMTLSParityAndCallerIsolation(t *testing.T) {
	ctx := t.Context()
	a := workforceTestActor()
	s := a.Scope
	ref := a
	ref.Action = "references"
	editor := a
	editor.Scope.Product, editor.Scope.OwnerID, editor.Action = api.ScheduleProduct, uuid.Nil, "publish"
	cmd := api.WorkforceCommand{Actor: editor, ID: uuid.New(), Action: editor.Action, Version: 4, Config: []byte(`{"days":[]}`)}
	at := time.UnixMicro(1750000000123456).UTC()
	event := api.WorkforceEvent{ID: uuid.New(), Kind: "status", LeadID: 11, OldStatusID: 13, StatusID: 17,
		PipelineID: 19, ResponsibleUserID: 7, OccurredAt: at, ReceivedAt: at.Add(time.Second)}
	lead := api.WorkforceLead{ID: 11, PipelineID: 19, StatusID: 17, ResponsibleUserID: 7, UpdatedAt: at.Unix()}
	assign := api.WorkforceAssignment{ID: uuid.New(), Expected: lead, TargetUserID: 9, ValidUntil: at.Add(time.Minute)}
	r := &workforceReceiver{
		view: api.WorkforceView{Version: 4, Mode: "active", CanManage: true, IsAdmin: true,
			Date: "2026-05-02", Time: "13:01", Timezone: "Europe/Moscow", Config: []byte(`{"groups":[]}`),
			Draft: []byte(`{"draft":true}`), Dashboard: []byte(`{"queue":[]}`),
			ScheduleAvailable: true, Availability: map[int64]bool{7: true, 9: false}},
		refs: api.WorkforceReferences{Mode: "active", Timezone: "Europe/Moscow",
			Users:     []api.WorkforceUser{{ID: 7, Name: "Анна", Role: "admin", GroupID: 12}},
			Pipelines: []api.WorkforcePipeline{{ID: 19, Name: "Продажи", Stages: []api.WorkforceStage{{ID: 17, Name: "Новая"}}}}},
		lead: lead,
	}
	ca := newCA(t)
	address := start(t, ca, &Endpoints{Workforce: r, WorkforceGateway: r})
	// Invoke the same calls locally and over mTLS. Compare both sides of the
	// boundary, including the caller set by the interceptor and the grant.
	calls := []struct {
		caller, method string
		invoke         func(api.Workforce, api.WorkforceGateway) (any, error)
	}{
		{api.CoreService, "Bootstrap", func(w api.Workforce, _ api.WorkforceGateway) (any, error) { return w.Bootstrap(ctx, a) }},
		{api.CoreService, "References", func(w api.Workforce, _ api.WorkforceGateway) (any, error) { return w.References(ctx, ref) }},
		{api.CoreService, "Save", func(w api.Workforce, _ api.WorkforceGateway) (any, error) { return w.Save(ctx, cmd) }},
		{api.GatewayService, "Ingest", func(w api.Workforce, _ api.WorkforceGateway) (any, error) { return nil, w.Ingest(ctx, s, event) }},
		{api.WorkforceService, "Directory", func(_ api.Workforce, g api.WorkforceGateway) (any, error) { return g.Directory(ctx, ref) }},
		{api.WorkforceService, "Check", func(_ api.Workforce, g api.WorkforceGateway) (any, error) { return nil, g.Check(ctx, s) }},
		{api.WorkforceService, "Refresh", func(_ api.Workforce, g api.WorkforceGateway) (any, error) { return g.Refresh(ctx, s) }},
		{api.WorkforceService, "Observe", func(_ api.Workforce, g api.WorkforceGateway) (any, error) { return g.Observe(ctx, s, lead.ID) }},
		{api.WorkforceService, "StageLoad", func(_ api.Workforce, g api.WorkforceGateway) (any, error) {
			return g.StageLoad(ctx, s, lead.PipelineID, lead.StatusID)
		}},
		{api.WorkforceService, "Assign", func(_ api.Workforce, g api.WorkforceGateway) (any, error) { return g.Assign(ctx, s, assign) }},
	}
	for _, identity := range []string{api.CoreService, api.GatewayService, api.WorkforceService, api.ActivityService, api.EventsService, "unknown"} {
		client := dialTest(t, ca, address, identity)
		for _, tc := range calls {
			t.Run(identity+"/"+tc.method, func(t *testing.T) {
				want, err := tc.invoke(r, r)
				if err != nil {
					t.Fatal(err)
				}
				expected := r.last.Swap(nil)
				expected.caller = tc.caller
				got, err := tc.invoke(client.Workforce, client.WorkforceGateway)
				actual := r.last.Swap(nil)
				if identity != tc.caller {
					if api.ErrorCode(err) != api.PermissionDenied || actual != nil {
						t.Fatalf("unauthorized call reached receiver: %+v, err=%v", actual, err)
					}
					return
				}
				if err != nil || !reflect.DeepEqual(actual, expected) || !reflect.DeepEqual(got, want) {
					t.Fatalf("local=%+v -> %+v, RPC=%+v -> %+v, err=%v", expected, want, actual, got, err)
				}
			})
		}
	}
	for _, method := range []string{pb.Policy_Issue_FullMethodName, pb.Policy_Validate_FullMethodName, pb.Gateway_Users_FullMethodName, pb.WorkforceGateway_Assign_FullMethodName + "Extra"} {
		if allowedCaller(method, api.WorkforceService) {
			t.Errorf("workforce allowed to call %s", method)
		}
	}
}

func TestWorkforceMTLSRejectsMalformedInputBeforeDispatch(t *testing.T) {
	ctx := t.Context()
	ca := newCA(t)
	r := &workforceReceiver{}
	address := start(t, ca, &Endpoints{Workforce: r, WorkforceGateway: r})
	app := dialTest(t, ca, address, api.CoreService).Workforce
	gw := dialTest(t, ca, address, api.WorkforceService).WorkforceGateway
	a := workforceTestActor()
	cmd := api.WorkforceCommand{Actor: a, ID: uuid.New(), Action: "config"}
	if _, err := app.Save(ctx, cmd); api.ErrorCode(err) != api.PermissionDenied {
		t.Fatalf("action mismatch: %v", err)
	}
	a.Ticket = uuid.Nil
	if _, err := app.Bootstrap(ctx, a); api.ErrorCode(err) != api.InvalidArgument {
		t.Fatalf("missing ticket: %v", err)
	}
	a.Scope.AuthorizationSequence = a.Scope.Generation - 1
	if err := gw.Check(ctx, a.Scope); api.ErrorCode(err) != api.InvalidArgument {
		t.Fatalf("invalid generation: %v", err)
	}
	if got := r.last.Load(); got != nil {
		t.Fatalf("malformed request reached receiver: %+v", got)
	}
}

func TestWorkforceMTLSIngestErrorParity(t *testing.T) {
	ca := newCA(t)
	s := workforceTestActor().Scope
	at := time.Unix(1750000000, 0).UTC()
	event := api.WorkforceEvent{ID: uuid.New(), Kind: "reconcile", LeadID: 11, OccurredAt: at, ReceivedAt: at}
	for _, failure := range []error{api.ErrWorkforceConflict, api.ErrWorkforceDenied, api.ErrWorkforceInvalid} {
		r := &workforceReceiver{err: failure}
		client := dialTest(t, ca, start(t, ca, &Endpoints{Workforce: r}), api.GatewayService)
		err := client.Workforce.Ingest(t.Context(), s, event)
		if r.last.Load() == nil || api.ErrorCode(err) != api.ErrorCode(failure) {
			t.Errorf("local=%v RPC=%v", failure, err)
		}
	}
}
