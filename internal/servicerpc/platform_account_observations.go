package servicerpc

import (
	"context"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/servicerpc/platformpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type platformAccountObservationsServer struct {
	platformpb.UnimplementedCoreAccountObservationsServer
	impl serviceapi.CoreAccountObservations
}

func (s *platformAccountObservationsServer) ObserveAccount(ctx context.Context, req *platformpb.ObserveAccountRequest) (*platformpb.AccountObservation, error) {
	var component serviceapi.AccountObservationComponent
	switch req.GetComponent() {
	case platformpb.AccountObservationComponent_ACCOUNT_OBSERVATION_COMPONENT_LICENSE:
		component = serviceapi.AccountObservationIdentity
	case platformpb.AccountObservationComponent_ACCOUNT_OBSERVATION_COMPONENT_USERS:
		component = serviceapi.AccountObservationUsers
	case platformpb.AccountObservationComponent_ACCOUNT_OBSERVATION_COMPONENT_CALLS:
		component = serviceapi.AccountObservationCalls
	case platformpb.AccountObservationComponent_ACCOUNT_OBSERVATION_COMPONENT_PIPELINES:
		component = serviceapi.AccountObservationPipelines
	case platformpb.AccountObservationComponent_ACCOUNT_OBSERVATION_COMPONENT_PIPELINE_CATALOG:
		component = serviceapi.AccountObservationPipelineCatalog
	default:
		return nil, serviceapi.Fail(serviceapi.InvalidArgument, "invalid account observation component")
	}
	return s.observe(ctx, req, component, nil, false)
}

func (s *platformAccountObservationsServer) ObserveAmoMarket(ctx context.Context, req *platformpb.ObserveAmoMarketRequest) (*platformpb.AccountObservation, error) {
	if !serviceapi.ValidPublicWidgetCodes(req.GetPublicCodes()) || req.GetScope().GetComponent() != platformpb.AccountObservationComponent_ACCOUNT_OBSERVATION_COMPONENT_UNSPECIFIED {
		return nil, serviceapi.Fail(serviceapi.InvalidArgument, "invalid amoMarket observation request")
	}
	return s.observe(ctx, req.GetScope(), serviceapi.AccountObservationAmoMarket, req.GetPublicCodes(), req.GetIncludeMarketInstallations())
}

func (s *platformAccountObservationsServer) observe(ctx context.Context, req *platformpb.ObserveAccountRequest, component serviceapi.AccountObservationComponent, publicCodes []string, includeMarketInstallations bool) (*platformpb.AccountObservation, error) {
	installation, installationErr := uuid.Parse(req.GetCoreInstallationId())
	integration, integrationErr := uuid.Parse(req.GetIntegrationId())
	if installationErr != nil || integrationErr != nil {
		return nil, serviceapi.Fail(serviceapi.InvalidArgument, "invalid account observation scope")
	}
	result, err := s.impl.ObserveAccount(ctx, serviceapi.AccountObservationScope{
		PipelinePeriod:    serviceapi.PipelinePeriod{From: req.GetPeriodFrom(), To: req.GetPeriodTo()},
		PublicWidgetCodes: publicCodes, IncludeMarketInstallations: includeMarketInstallations, ObservationOnly: req.GetObservationOnly(), Installation: installation, Integration: integration, Account: req.GetAmoAccountId(),
		Generation: int64(req.GetGeneration()), AuthorizationSequence: int64(req.GetAuthorizationSequence()),
	}, component)
	if err != nil {
		return nil, err
	}
	response := &platformpb.AccountObservation{ObservedAt: timestamppb.New(result.ObservedAt)}
	switch observed := result.Result.(type) {
	case serviceapi.ObservedAccountIdentity:
		response.Result = &platformpb.AccountObservation_Identity{Identity: &platformpb.AccountIdentity{
			CurrentDomain: observed.CurrentDomain, DisplayName: observed.DisplayName, TimeZone: observed.TimeZone, WidgetVersions: observed.WidgetVersions,
		}}
	case serviceapi.ObservedAccountPaymentRequired:
		response.Result = &platformpb.AccountObservation_PaymentRequired{PaymentRequired: &platformpb.AccountPaymentRequired{}}
	case serviceapi.ObservedCRMUserRoster:
		roster := &platformpb.CRMUserRoster{Users: make([]*platformpb.ObservedCRMUser, 0, len(observed))}
		for _, user := range observed {
			entry := &platformpb.ObservedCRMUser{
				Id: user.ID, Name: user.Name, IsActive: user.IsActive, IsAdmin: user.IsAdmin,
			}
			if user.IsAdmin && user.IsActive {
				entry.AdminEmail = user.AdminEmail
				entry.AdminPhone = user.AdminPhone
			}
			roster.Users = append(roster.Users, entry)
		}
		response.Result = &platformpb.AccountObservation_Roster{Roster: roster}
	case serviceapi.ObservedAmoMarket:
		response.Result = &platformpb.AccountObservation_AmoMarket{AmoMarket: &platformpb.AmoMarketObservation{Active: observed}}
	case serviceapi.ObservedMarketInstallations:
		response.Result = &platformpb.AccountObservation_AmoMarket{AmoMarket: &platformpb.AmoMarketObservation{
			Active: observed.Active, MarketInstallationsChecked: true, ExcludedCodes: observed.Excluded, VisibilityChecked: true,
		}}
	case serviceapi.ObservedPipelineCatalog:
		catalog := &platformpb.PipelineCatalog{}
		for _, row := range observed.Pipelines {
			pipe := &platformpb.PipelineReportRow{Id: row.ID, Name: row.Name}
			for _, stage := range row.Stages {
				pipe.Stages = append(pipe.Stages, &platformpb.PipelineReportStage{Id: stage.ID, Name: stage.Name, Kind: stage.Kind})
			}
			catalog.Pipelines = append(catalog.Pipelines, pipe)
		}
		response.Result = &platformpb.AccountObservation_PipelineCatalog{PipelineCatalog: catalog}
	case serviceapi.ObservedPipelineReport:
		report := &platformpb.PipelineReport{TimeZone: observed.TimeZone}
		for _, row := range observed.Pipelines {
			pipe := &platformpb.PipelineReportRow{Id: row.ID, Name: row.Name}
			for _, stage := range row.Stages {
				pipe.Stages = append(pipe.Stages, &platformpb.PipelineReportStage{
					Id: stage.ID, Name: stage.Name, Kind: stage.Kind, CreatedCount: stage.CreatedCount,
					CreatedSum: stage.CreatedSum, ClosedCount: stage.ClosedCount, ClosedSum: stage.ClosedSum,
				})
			}
			report.Pipelines = append(report.Pipelines, pipe)
		}
		response.Result = &platformpb.AccountObservation_PipelineReport{PipelineReport: report}
	case serviceapi.ObservedAccountCallReport:
		report := &platformpb.AccountCallReport{TimeZone: observed.TimeZone, Months: make([]*platformpb.AccountCallMonth, 0, len(observed.Months))}
		for _, month := range observed.Months {
			report.Months = append(report.Months, &platformpb.AccountCallMonth{
				From: month.From, Until: month.Until, CallsCount: &month.Count, CallsTimeSeconds: &month.Seconds,
			})
		}
		response.Result = &platformpb.AccountObservation_CallReport{CallReport: report}
	default:
		return nil, serviceapi.Fail(serviceapi.Internal, "invalid account observation result")
	}
	return response, nil
}
