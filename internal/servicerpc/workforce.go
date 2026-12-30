package servicerpc

import (
	"context"
	"github.com/google/uuid"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/servicerpc/pb"
	"time"
)

type workforceServer struct {
	pb.UnimplementedWorkforceServer
	pb.UnimplementedWorkforceGatewayServer
	app     api.Workforce
	gateway api.WorkforceGateway
}
type workforceClient struct {
	app pb.WorkforceClient
	gw  pb.WorkforceGatewayClient
}

func wfScope(s api.WorkforceScope) *pb.WorkforceScope {
	return &pb.WorkforceScope{AccountId: s.AccountID, InstallationId: s.InstallationID.String(), IntegrationId: s.IntegrationID.String(), Generation: s.Generation, AuthorizationSequence: s.AuthorizationSequence, Product: s.Product, OwnerId: s.OwnerID.String()}
}
func parseWFScope(s *pb.WorkforceScope) (api.WorkforceScope, error) {
	var sc api.WorkforceScope
	inst, e1 := uuid.Parse(s.GetInstallationId())
	integration, e2 := uuid.Parse(s.GetIntegrationId())
	owner, e3 := uuid.Parse(s.GetOwnerId())
	if e1 != nil || e2 != nil || e3 != nil || inst == uuid.Nil || integration == uuid.Nil || s.GetAccountId() <= 0 || s.GetGeneration() < 1 || s.GetAuthorizationSequence() < s.GetGeneration() {
		return sc, api.ErrWorkforceInvalid
	}
	return api.WorkforceScope{AccountID: s.AccountId, InstallationID: inst, IntegrationID: integration, OwnerID: owner, Generation: s.Generation, AuthorizationSequence: s.AuthorizationSequence, Product: s.Product}, nil
}
func wfActor(a api.WorkforceActor) *pb.WorkforceActor {
	return &pb.WorkforceActor{Scope: wfScope(a.Scope), UserId: a.UserID, Ticket: a.Ticket.String(), Action: a.Action}
}
func parseWFActor(a *pb.WorkforceActor) (api.WorkforceActor, error) {
	s, err := parseWFScope(a.GetScope())
	ticket, e := uuid.Parse(a.GetTicket())
	if err != nil || e != nil || ticket == uuid.Nil || a.GetUserId() <= 0 {
		return api.WorkforceActor{}, api.ErrWorkforceInvalid
	}
	return api.WorkforceActor{Scope: s, Ticket: ticket, UserID: a.UserId, Action: a.Action}, nil
}
func wfLead(l api.WorkforceLead) *pb.WorkforceLead {
	return &pb.WorkforceLead{Id: l.ID, PipelineId: l.PipelineID, StatusId: l.StatusID, ResponsibleUserId: l.ResponsibleUserID, UpdatedAt: l.UpdatedAt, Absent: l.Absent}
}
func parseWFLead(l *pb.WorkforceLead) api.WorkforceLead {
	return api.WorkforceLead{ID: l.GetId(), PipelineID: l.GetPipelineId(), StatusID: l.GetStatusId(), ResponsibleUserID: l.GetResponsibleUserId(), UpdatedAt: l.GetUpdatedAt(), Absent: l.GetAbsent()}
}
func wfRefs(ref api.WorkforceReferences, err error) (*pb.WorkforceReferences, error) {
	if err != nil {
		return nil, err
	}
	v := &pb.WorkforceReferences{Mode: ref.Mode, Timezone: ref.Timezone}
	for _, u := range ref.Users {
		v.Users = append(v.Users, &pb.WorkforceUser{Id: u.ID, Name: u.Name, Role: u.Role, GroupId: u.GroupID})
	}
	for _, p := range ref.Pipelines {
		row := &pb.WorkforcePipeline{Id: p.ID, Name: p.Name}
		for _, stage := range p.Stages {
			row.Stages = append(row.Stages, &pb.WorkforceStatus{Id: stage.ID, Name: stage.Name})
		}
		v.Pipelines = append(v.Pipelines, row)
	}
	return v, nil
}
func parseWFRefs(ref *pb.WorkforceReferences, err error) (api.WorkforceReferences, error) {
	if err != nil {
		return api.WorkforceReferences{}, err
	}
	v := api.WorkforceReferences{Mode: ref.Mode, Timezone: ref.Timezone, Users: []api.WorkforceUser{}, Pipelines: []api.WorkforcePipeline{}}
	for _, u := range ref.Users {
		v.Users = append(v.Users, api.WorkforceUser{ID: u.Id, Name: u.Name, Role: u.Role, GroupID: u.GroupId})
	}
	for _, p := range ref.Pipelines {
		row := api.WorkforcePipeline{ID: p.Id, Name: p.Name, Stages: []api.WorkforceStage{}}
		for _, stage := range p.Stages {
			row.Stages = append(row.Stages, api.WorkforceStage{ID: stage.Id, Name: stage.Name})
		}
		v.Pipelines = append(v.Pipelines, row)
	}
	return v, nil
}

func (s *workforceServer) Bootstrap(ctx context.Context, req *pb.WorkforceActor) (*pb.WorkforceView, error) {
	a, err := parseWFActor(req)
	if err != nil {
		return nil, err
	}
	v, err := s.app.Bootstrap(ctx, a)
	if err != nil {
		return nil, err
	}
	return &pb.WorkforceView{Version: v.Version, Mode: v.Mode, CanManage: v.CanManage, IsAdmin: v.IsAdmin, Date: v.Date, Time: v.Time, Timezone: v.Timezone, ConfigJson: v.Config, DraftJson: v.Draft, DashboardJson: v.Dashboard, ScheduleAvailable: v.ScheduleAvailable, Availability: v.Availability}, nil
}
func (c workforceClient) Bootstrap(ctx context.Context, a api.WorkforceActor) (api.WorkforceView, error) {
	v, err := c.app.Bootstrap(ctx, wfActor(a))
	if err != nil {
		return api.WorkforceView{}, err
	}
	if v.Availability == nil {
		v.Availability = map[int64]bool{}
	}
	return api.WorkforceView{Version: v.Version, Mode: v.Mode, CanManage: v.CanManage, IsAdmin: v.IsAdmin, Date: v.Date, Time: v.Time, Timezone: v.Timezone, Config: v.ConfigJson, Draft: v.DraftJson, Dashboard: v.DashboardJson, ScheduleAvailable: v.ScheduleAvailable, Availability: v.Availability}, nil
}
func (s *workforceServer) References(ctx context.Context, req *pb.WorkforceActor) (*pb.WorkforceReferences, error) {
	a, err := parseWFActor(req)
	if err != nil {
		return nil, err
	}
	return wfRefs(s.app.References(ctx, a))
}
func (c workforceClient) References(ctx context.Context, a api.WorkforceActor) (api.WorkforceReferences, error) {
	return parseWFRefs(c.app.References(ctx, wfActor(a)))
}
func (s *workforceServer) Save(ctx context.Context, req *pb.WorkforceCommand) (*pb.WorkforceRevision, error) {
	a, err := parseWFActor(req.Actor)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.Id)
	if err != nil {
		return nil, api.ErrWorkforceInvalid
	}
	v, err := s.app.Save(ctx, api.WorkforceCommand{Actor: a, ID: id, Action: a.Action, Version: req.Version, Config: req.ConfigJson})
	return &pb.WorkforceRevision{Version: v}, err
}
func (c workforceClient) Save(ctx context.Context, cmd api.WorkforceCommand) (int64, error) {
	if cmd.Action != cmd.Actor.Action {
		return 0, api.ErrWorkforceDenied
	}
	v, err := c.app.Save(ctx, &pb.WorkforceCommand{Actor: wfActor(cmd.Actor), Id: cmd.ID.String(), Version: cmd.Version, ConfigJson: cmd.Config})
	return v.GetVersion(), err
}
func (s *workforceServer) Ingest(ctx context.Context, v *pb.WorkforceDelivery) (*pb.WorkforceEmpty, error) {
	scope, err := parseWFScope(v.Scope)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(v.Id)
	if err != nil || v.OccurredAtUs <= 0 {
		return nil, api.ErrWorkforceInvalid
	}
	e := api.WorkforceEvent{ID: id, Kind: v.Kind, LeadID: v.LeadId, OldStatusID: v.OldStatusId, StatusID: v.StatusId, PipelineID: v.PipelineId, ResponsibleUserID: v.ResponsibleUserId, OccurredAt: time.UnixMicro(v.OccurredAtUs).UTC(), ReceivedAt: time.UnixMicro(v.ReceivedAtUs).UTC()}
	return &pb.WorkforceEmpty{}, s.app.Ingest(ctx, scope, e)
}
func (c workforceClient) Ingest(ctx context.Context, scope api.WorkforceScope, e api.WorkforceEvent) error {
	_, err := c.app.Ingest(ctx, &pb.WorkforceDelivery{Scope: wfScope(scope), Id: e.ID.String(), Kind: e.Kind, LeadId: e.LeadID, OldStatusId: e.OldStatusID, StatusId: e.StatusID, PipelineId: e.PipelineID, ResponsibleUserId: e.ResponsibleUserID, OccurredAtUs: e.OccurredAt.UnixMicro(), ReceivedAtUs: e.ReceivedAt.UnixMicro()})
	return err
}

func (s *workforceServer) Directory(ctx context.Context, req *pb.WorkforceActor) (*pb.WorkforceReferences, error) {
	a, err := parseWFActor(req)
	if err != nil {
		return nil, err
	}
	return wfRefs(s.gateway.Directory(ctx, a))
}
func (c workforceClient) Directory(ctx context.Context, a api.WorkforceActor) (api.WorkforceReferences, error) {
	return parseWFRefs(c.gw.Directory(ctx, wfActor(a)))
}
func (s *workforceServer) Check(ctx context.Context, req *pb.WorkforceScope) (*pb.WorkforceEmpty, error) {
	sc, err := parseWFScope(req)
	if err != nil {
		return nil, err
	}
	return &pb.WorkforceEmpty{}, s.gateway.Check(ctx, sc)
}
func (c workforceClient) Check(ctx context.Context, scope api.WorkforceScope) error {
	_, err := c.gw.Check(ctx, wfScope(scope))
	return err
}
func (s *workforceServer) Refresh(ctx context.Context, req *pb.WorkforceScope) (*pb.WorkforceReferences, error) {
	sc, err := parseWFScope(req)
	if err != nil {
		return nil, err
	}
	return wfRefs(s.gateway.Refresh(ctx, sc))
}
func (c workforceClient) Refresh(ctx context.Context, scope api.WorkforceScope) (api.WorkforceReferences, error) {
	return parseWFRefs(c.gw.Refresh(ctx, wfScope(scope)))
}
func (s *workforceServer) Observe(ctx context.Context, req *pb.WorkforceQuery) (*pb.WorkforceLead, error) {
	sc, err := parseWFScope(req.Scope)
	if err != nil {
		return nil, err
	}
	v, err := s.gateway.Observe(ctx, sc, req.LeadId)
	return wfLead(v), err
}
func (c workforceClient) Observe(ctx context.Context, scope api.WorkforceScope, id int64) (api.WorkforceLead, error) {
	v, err := c.gw.Observe(ctx, &pb.WorkforceQuery{Scope: wfScope(scope), LeadId: id})
	return parseWFLead(v), err
}
func (s *workforceServer) StageLoad(ctx context.Context, req *pb.WorkforceStage) (*pb.WorkforceLoad, error) {
	sc, err := parseWFScope(req.Scope)
	if err != nil {
		return nil, err
	}
	v, err := s.gateway.StageLoad(ctx, sc, req.PipelineId, req.StatusId)
	if err != nil {
		return nil, err
	}
	out := &pb.WorkforceLoad{Counts: map[int64]int64{}}
	for k, n := range v {
		out.Counts[k] = int64(n)
	}
	return out, nil
}
func (c workforceClient) StageLoad(ctx context.Context, scope api.WorkforceScope, pipeline, status int64) (map[int64]int, error) {
	v, err := c.gw.StageLoad(ctx, &pb.WorkforceStage{Scope: wfScope(scope), PipelineId: pipeline, StatusId: status})
	if err != nil {
		return nil, err
	}
	out := map[int64]int{}
	for k, n := range v.Counts {
		out[k] = int(n)
	}
	return out, nil
}
func (s *workforceServer) Assign(ctx context.Context, v *pb.WorkforceAssignment) (*pb.WorkforceResult, error) {
	sc, err := parseWFScope(v.Scope)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(v.Id)
	if err != nil {
		return nil, api.ErrWorkforceInvalid
	}
	result, err := s.gateway.Assign(ctx, sc, api.WorkforceAssignment{ID: id, Expected: parseWFLead(v.Expected), TargetUserID: v.TargetUserId, ValidUntil: time.UnixMicro(v.ValidUntilUs).UTC()})
	return &pb.WorkforceResult{State: result.State, Lead: wfLead(result.Lead)}, err
}
func (c workforceClient) Assign(ctx context.Context, scope api.WorkforceScope, a api.WorkforceAssignment) (api.WorkforceAssignmentResult, error) {
	result, err := c.gw.Assign(ctx, &pb.WorkforceAssignment{Scope: wfScope(scope), Id: a.ID.String(), Expected: wfLead(a.Expected), TargetUserId: a.TargetUserID, ValidUntilUs: a.ValidUntil.UnixMicro()})
	if err != nil {
		return api.WorkforceAssignmentResult{}, err
	}
	return api.WorkforceAssignmentResult{State: result.State, Lead: parseWFLead(result.Lead)}, nil
}
