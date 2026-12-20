package oauth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// amoCRM authorization codes live 20 minutes; a claimed code is remembered as long.
const installCodeTTL = 20 * time.Minute

type Service struct {
	store            *Store
	cipher           Cipher
	gateway          OAuthGateway
	stateTTL         time.Duration
	requestTTL       time.Duration
	authorizeURL     string
	installAdmission *installAdmission
}

func NewService(store *Store, cipher Cipher, gateway OAuthGateway, stateTTL, requestTTL time.Duration, limits InstallLimits) (*Service, error) {
	admission, err := newInstallAdmission(limits)
	if err != nil {
		return nil, err
	}
	return &Service{
		store: store, cipher: cipher, gateway: gateway,
		stateTTL: stateTTL, requestTTL: requestTTL,
		authorizeURL:     "https://www.amocrm.ru/oauth",
		installAdmission: admission,
	}, nil
}

func (s *Service) Start(ctx context.Context, integrationCode, returnURL string) (string, error) {
	integration, err := s.store.FindIntegrationByCode(ctx, strings.TrimSpace(integrationCode))
	if err != nil {
		return "", err
	}
	if err := validateReturnURL(returnURL); err != nil {
		return "", err
	}
	state, _, err := s.store.CreateState(ctx, integration.ID, returnURL, s.stateTTL)
	if err != nil {
		return "", err
	}
	return s.authorizationURL(integration.ClientID, state)
}

func (s *Service) StartReauthorization(ctx context.Context, installation uuid.UUID, sequence int64) (string, error) {
	target, err := s.store.reauthorizationTarget(ctx, installation, sequence)
	if err != nil {
		return "", err
	}
	state, _, err := s.store.createState(ctx, target.integration, "", s.stateTTL, reauthorizationScope{installation: installation, sequence: sequence, revision: target.revision})
	if err != nil {
		return "", err
	}
	return s.authorizationURL(target.clientID, state)
}

func (s *Service) authorizationURL(clientID, state string) (string, error) {
	authorize, err := url.Parse(s.authorizeURL)
	if err != nil {
		return "", err
	}
	query := authorize.Query()
	query.Set("client_id", clientID)
	query.Set("state", state)
	query.Set("mode", "popup")
	authorize.RawQuery = query.Encode()
	return authorize.String(), nil
}

func (s *Service) Callback(ctx context.Context, rawState, code, referer string) (InstallationResult, error) {
	if strings.TrimSpace(code) == "" {
		return InstallationResult{}, ErrInvalidState
	}
	accountURL, err := amocrm.AccountBaseURL(referer)
	if err != nil {
		return InstallationResult{}, fmt.Errorf("%w: invalid account referer", ErrInvalidState)
	}
	state, err := s.store.ConsumeState(ctx, strings.TrimSpace(rawState))
	if err != nil {
		return InstallationResult{}, err
	}
	if state.Reauthorization.installation != uuid.Nil {
		target, err := s.store.reauthorizationTarget(ctx, state.Reauthorization.installation, state.Reauthorization.sequence)
		if err != nil {
			return InstallationResult{}, withCallbackOutcome(err, callbackConsumed)
		}
		targetURL, err := amocrm.AccountBaseURL(target.domain)
		if err != nil || targetURL.Host != accountURL.Host || target.integration != state.Integration.ID ||
			!target.revision.Equal(state.Reauthorization.revision) {
			return InstallationResult{}, ErrInvalidState
		}
	}
	secret, err := s.decryptSecret(state.Integration)
	if err != nil {
		return InstallationResult{}, withCallbackOutcome(err, callbackConsumed)
	}
	// State consumption alone does not prevent exchange of the same code
	// with a different valid state after an uncertain provider response.
	if err := s.store.ClaimInstallCode(ctx, state.Integration.ID, code, installCodeTTL); err != nil {
		return InstallationResult{}, withCallbackOutcome(err, callbackConsumed)
	}
	result, err := s.exchangeAndSave(ctx, state.Integration, accountURL.Host, code, secret, state.Reauthorization, wire.OAuthSourceState)
	if err == nil && (state.Reauthorization.installation != uuid.Nil || supportsPrivateInstall(state.Integration.Code)) {
		accountURL.Path = "/amo-market/"
		accountURL.Fragment = state.Integration.Code
		result.browserReturnURL = accountURL.String()
	}
	return result, withCallbackOutcome(err, callbackConsumed)
}

func supportsPrivateInstall(code string) bool {
	switch code {
	case "rkrs_compact_fields", "rkrs_client_avatar", "rkrs_dynamic_fields":
		return true
	}
	return false
}

// InstallCallback completes the authorization amoCRM sends by itself when a
// widget archive is installed from amoMarket. That request has client_id and
// from_widget. The integration comes from its active
// client_id and every code is claimed once before the exchange. Only the
// client secret can redeem the code; the account still comes from the token.
func (s *Service) InstallCallback(ctx context.Context, rawClientID, code, referer string) (InstallationResult, error) {
	return s.installCallback(ctx, rawClientID, code, referer, false)
}

func (s *Service) installCallback(ctx context.Context, rawClientID, code, referer string, private bool) (InstallationResult, error) {
	clientID := strings.TrimSpace(rawClientID)
	if _, err := uuid.Parse(clientID); err != nil || strings.TrimSpace(code) == "" {
		return InstallationResult{}, ErrInvalidState
	}
	accountURL, err := amocrm.AccountBaseURL(referer)
	if err != nil {
		return InstallationResult{}, fmt.Errorf("%w: invalid account referer", ErrInvalidState)
	}
	integration, err := s.store.FindIntegrationByClientID(ctx, clientID)
	if errors.Is(err, ErrIntegrationNotFound) {
		return InstallationResult{}, ErrInvalidState
	}
	if err != nil {
		return InstallationResult{}, withCallbackOutcome(err, callbackRepeatable)
	}
	if private && !supportsPrivateInstall(integration.Code) {
		return InstallationResult{}, ErrInvalidState
	}
	permit, err := s.installAdmission.acquire(integration.ID)
	if err != nil {
		return InstallationResult{}, withCallbackOutcome(err, callbackRepeatable)
	}
	defer permit.release()
	claimed, err := s.store.HasInstallCodeClaim(ctx, code)
	if err != nil {
		return InstallationResult{}, withCallbackOutcome(err, callbackRepeatable)
	}
	if claimed {
		return InstallationResult{}, ErrInvalidState
	}
	clientSecret, err := s.decryptSecret(integration)
	if err != nil {
		return InstallationResult{}, withCallbackOutcome(err, callbackRepeatable)
	}
	if err := permit.wait(ctx); err != nil {
		return InstallationResult{}, withCallbackOutcome(err, callbackRepeatable)
	}
	if err := ctx.Err(); err != nil {
		return InstallationResult{}, withCallbackOutcome(err, callbackRepeatable)
	}
	if err := s.store.ClaimInstallCode(ctx, integration.ID, code, installCodeTTL); err != nil {
		return InstallationResult{}, err
	}
	source := wire.OAuthSourceFromWidget
	if private {
		source = wire.OAuthSourcePrivate
	}
	result, err := s.exchangeAndSave(ctx, integration, accountURL.Host, code, clientSecret, reauthorizationScope{}, source)
	if err == nil && private {
		accountURL.Path = "/amo-market/"
		accountURL.Fragment = integration.Code
		result.browserReturnURL = accountURL.String()
	}
	return result, withCallbackOutcome(err, callbackConsumed)
}

func (s *Service) decryptSecret(integration Integration) ([]byte, error) {
	clientSecret, err := s.cipher.Open(
		integration.ClientSecretKeyVersion,
		integration.ClientSecretCiphertext,
		integrationSecretAAD(integration.ID),
	)
	if err != nil {
		return nil, fmt.Errorf("decrypt integration secret: %w", err)
	}
	return clientSecret, nil
}

func (s *Service) exchangeAndSave(ctx context.Context, integration Integration, accountDomain, code string, clientSecret []byte, scope reauthorizationScope, source string) (InstallationResult, error) {
	requestContext, cancel := context.WithTimeout(ctx, s.requestTTL)
	token, err := s.gateway.ExchangeCode(
		requestContext,
		accountDomain,
		integration.ClientID,
		string(clientSecret),
		integration.RedirectURI,
		code,
	)
	if err != nil {
		cancel()
		return InstallationResult{}, callbackStageError{stage: "exchange", cause: err}
	}
	var account Account
	// The budget identity comes from the verified state or claimed install
	// code, not callback parameters. This keeps the OAuth port compatible.
	accountContext := context.WithValue(requestContext, accountBudgetContextKey{}, integration.ID)
	account, err = s.gateway.GetAccount(accountContext, accountDomain, token.AccessToken)
	if err != nil {
		cancel()
		return InstallationResult{}, callbackStageError{stage: "account", cause: err}
	}
	if account.ID <= 0 {
		cancel()
		return InstallationResult{}, callbackStageError{stage: "account", cause: errors.New("amoCRM returned invalid account id")}
	}
	result, saveErr := s.store.saveInstallation(ctx, integration, account, accountDomain, token, scope, source)
	cancel()
	if saveErr != nil {
		return InstallationResult{}, callbackStageError{stage: "save", cause: saveErr}
	}
	return result, nil
}

func validateReturnURL(raw string) error {
	if raw == "" {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") {
		return errors.New("return_url must be an absolute-path reference on this service")
	}
	return nil
}
