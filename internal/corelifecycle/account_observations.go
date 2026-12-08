package corelifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

type AccountObservationService struct {
	store *Store
	crm   *amocrm.Client
}

func NewAccountObservationService(store *Store, crm *amocrm.Client) *AccountObservationService {
	return &AccountObservationService{store: store, crm: crm}
}

func (s *AccountObservationService) ObserveAccount(ctx context.Context, scope serviceapi.AccountObservationScope, component serviceapi.AccountObservationComponent) (serviceapi.AccountObservation, error) {
	if scope.Account <= 0 || scope.Installation == uuid.Nil || scope.Integration == uuid.Nil ||
		(scope.ObservationOnly && (scope.Generation != 0 || scope.AuthorizationSequence != 0)) || (!scope.ObservationOnly && scope.Generation <= 0) || scope.Generation > wire.MaxPosition ||
		scope.AuthorizationSequence < scope.Generation || scope.AuthorizationSequence > wire.MaxPosition ||
		(component != serviceapi.AccountObservationIdentity && component != serviceapi.AccountObservationUsers &&
			(scope.ObservationOnly || component != serviceapi.AccountObservationCalls && component != serviceapi.AccountObservationAmoMarket && component != serviceapi.AccountObservationPipelines && component != serviceapi.AccountObservationPipelineCatalog)) ||
		(component == serviceapi.AccountObservationPipelines && !scope.PipelinePeriod.Valid()) ||
		(component != serviceapi.AccountObservationPipelines && scope.PipelinePeriod != (serviceapi.PipelinePeriod{})) {
		return serviceapi.AccountObservation{}, serviceapi.Fail(serviceapi.InvalidArgument, "invalid account observation scope or component")
	}
	before, err := s.checkAuthority(ctx, scope)
	if err != nil {
		return serviceapi.AccountObservation{}, err
	}
	observedAt := time.Now().UTC()
	var result serviceapi.AccountObservationResult
	var providerErr error
	switch component {
	case serviceapi.AccountObservationIdentity:
		var identity serviceapi.ObservedAccountIdentity
		identity, providerErr = s.crm.ObserveAccountIdentity(ctx, scope.Installation, scope.Account, before.domain)
		if providerErr == nil {
			// Preserve the identity observation if the optional widget directory is unavailable.
			budget := 10 * time.Second
			if deadline, ok := ctx.Deadline(); ok {
				budget = min(budget, time.Until(deadline)/2)
			}
			directoryCtx, cancel := context.WithTimeout(ctx, budget)
			identity.WidgetVersions = s.widgetVersions(directoryCtx, scope)
			cancel()
		}
		result = identity
	case serviceapi.AccountObservationUsers:
		var users serviceapi.ObservedCRMUserRoster
		users, providerErr = s.crm.ObserveCRMUsers(ctx, scope.Installation)
		result = users
	case serviceapi.AccountObservationAmoMarket:
		if scope.IncludeMarketInstallations {
			if !strings.HasSuffix(before.domain, ".amocrm.ru") {
				return serviceapi.AccountObservation{}, serviceapi.Fail(serviceapi.PermissionDenied, "outside the Russian amoMarket")
			}
			result, providerErr = s.crm.ObserveMarketInstallations(ctx, scope.Installation, scope.PublicWidgetCodes)
		} else {
			result, providerErr = s.crm.ObserveAmoMarket(ctx, scope.Installation, scope.PublicWidgetCodes)
		}
	case serviceapi.AccountObservationPipelineCatalog:
		result, providerErr = s.crm.ObservePipelineCatalog(ctx, scope.Installation, scope.Account)
	case serviceapi.AccountObservationPipelines:
		result, providerErr = s.crm.ObservePipelineReport(ctx, scope.Installation, scope.Account, before.domain, scope.PipelinePeriod)
	case serviceapi.AccountObservationCalls:
		result, providerErr = s.crm.ObserveCallReport(ctx, scope.Installation, scope.Account, before.domain, observedAt)
	}
	if ctx.Err() != nil {
		return serviceapi.AccountObservation{}, ctx.Err()
	}
	after, err := s.checkAuthority(ctx, scope)
	if err != nil {
		return serviceapi.AccountObservation{}, err
	}
	if before != after {
		return serviceapi.AccountObservation{}, serviceapi.Fail(serviceapi.PermissionDenied, "account observation scope changed")
	}
	if component == serviceapi.AccountObservationIdentity && errors.Is(providerErr, amocrm.ErrAccountIdentityPaymentRequired) {
		return serviceapi.AccountObservation{ObservedAt: observedAt, Result: serviceapi.ObservedAccountPaymentRequired{}}, nil
	}
	if (component == serviceapi.AccountObservationCalls || component == serviceapi.AccountObservationPipelines) && providerErr != nil {
		var upstream *amocrm.APIError
		if errors.Is(providerErr, amocrm.ErrAccountIdentityPaymentRequired) ||
			(errors.As(providerErr, &upstream) && upstream.Kind == amocrm.ErrorPayment) {
			return serviceapi.AccountObservation{ObservedAt: observedAt, Result: serviceapi.ObservedAccountPaymentRequired{}}, nil
		}
		if errors.Is(providerErr, amocrm.ErrIncompleteResponse) || errors.Is(providerErr, amocrm.ErrResponseTooLarge) {
			return serviceapi.AccountObservation{}, serviceapi.Fail(serviceapi.IncompleteResponse, "amoCRM analytics incomplete")
		}
		if upstream != nil && (upstream.Kind == amocrm.ErrorUnauthorized || upstream.Kind == amocrm.ErrorForbidden) {
			return serviceapi.AccountObservation{}, serviceapi.Fail(serviceapi.ReauthRequired, "amoCRM analytics access denied")
		}
	}
	if component == serviceapi.AccountObservationAmoMarket && providerErr != nil {
		if errors.Is(providerErr, amocrm.ErrIncompleteResponse) || errors.Is(providerErr, amocrm.ErrResponseTooLarge) {
			return serviceapi.AccountObservation{}, serviceapi.Fail(serviceapi.IncompleteResponse, "amoCRM widget list incomplete")
		}
		var upstream *amocrm.APIError
		if errors.As(providerErr, &upstream) && (upstream.Kind == amocrm.ErrorUnauthorized || upstream.Kind == amocrm.ErrorForbidden) {
			return serviceapi.AccountObservation{}, serviceapi.Fail(serviceapi.ReauthRequired, "amoCRM widget list access denied")
		}
	}
	if providerErr != nil {
		return serviceapi.AccountObservation{}, observationProviderError(providerErr)
	}
	return serviceapi.AccountObservation{ObservedAt: observedAt, Result: result}, nil
}

func (s *AccountObservationService) checkAuthority(ctx context.Context, scope serviceapi.AccountObservationScope) (platformInstallationAuthority, error) {
	if scope.ObservationOnly {
		return s.legacyObservationAuthority(ctx, scope)
	}
	authority, err := s.store.platformInstallationAuthority(ctx, scope.Account, scope.Installation, scope.Integration)
	switch {
	case errors.Is(err, ErrAccessProofDenied), errors.Is(err, ErrAccessProofPolicy):
		return platformInstallationAuthority{}, serviceapi.Fail(serviceapi.PermissionDenied, "account observation scope denied")
	case err != nil:
		if ctx.Err() != nil {
			return platformInstallationAuthority{}, ctx.Err()
		}
		return platformInstallationAuthority{}, fmt.Errorf("%w: %w", serviceapi.Fail(serviceapi.Unavailable, "Core account observation scope unavailable"), err)
	case authority.generation != scope.Generation || authority.authorizationSequence != scope.AuthorizationSequence:
		return platformInstallationAuthority{}, serviceapi.Fail(serviceapi.PermissionDenied, "account observation scope changed")
	default:
		return authority, nil
	}
}

func observationProviderError(cause error) error {
	if errors.Is(cause, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", serviceapi.Fail(serviceapi.DeadlineExceeded, "amoCRM observation timed out"), cause)
	}
	failure := &serviceapi.Error{Code: serviceapi.Unavailable, Message: "amoCRM observation unavailable"}
	var upstream *amocrm.APIError
	if errors.As(cause, &upstream) {
		switch upstream.Kind {
		case amocrm.ErrorRateLimited, amocrm.ErrorOverloaded:
			failure = &serviceapi.Error{Code: serviceapi.ResourceExhausted, Message: "amoCRM observation rate limited", RetryAfter: upstream.RetryAfter}
		case amocrm.ErrorUnauthorized:
			failure = &serviceapi.Error{Code: serviceapi.ReauthRequired, Message: "amoCRM authorization required for observation"}
		}
	}
	return fmt.Errorf("%w: %w", failure, cause)
}

func (s *AccountObservationService) widgetVersions(ctx context.Context, scope serviceapi.AccountObservationScope) map[string]string {
	rows, err := s.store.pool.Query(ctx, `SELECT lower(n.client_id),i.id::text
        FROM installations i JOIN integrations n ON n.id=i.integration_id WHERE i.account_id=$1 AND (
        EXISTS (SELECT FROM platform_lifecycle_scope s WHERE s.integration_id=i.integration_id AND s.account_id=i.account_id)
        OR EXISTS (SELECT FROM platform_observation_bindings b WHERE b.installation_id=i.id AND b.amo_account_id=i.account_id))`, scope.Account)
	if err != nil {
		return nil
	}
	targets := map[string]string{}
	for rows.Next() {
		var client, id string
		if err := rows.Scan(&client, &id); err != nil {
			rows.Close()
			return nil
		}
		targets[client] = id
	}
	rows.Close()
	if rows.Err() != nil {
		return nil
	}
	versions, _ := s.crm.InstalledWidgetVersions(ctx, scope.Installation, targets)
	return versions
}
