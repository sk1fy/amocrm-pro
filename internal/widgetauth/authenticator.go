package widgetauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
)

const maxTokenLength = 16 * 1024

// DefaultMaxTokenLifetime matches the 30-minute lifetime of amoCRM disposable JWTs.
const DefaultMaxTokenLifetime = 30 * time.Minute

var integerJSON = regexp.MustCompile(`^(0|-?[1-9][0-9]*)$`)

type tokenHint struct {
	ClientUUID string
	AccountID  int64
}

type unverifiedClaims struct {
	jwt.RegisteredClaims
	AccountID  int64  `json:"account_id"`
	ClientUUID string `json:"client_uuid"`
}

// Authenticator validates amoCRM disposable JWTs and consumes their jti in the
// durable repository before returning a principal.
type Authenticator struct {
	repository  Repository
	secrets     SecretOpener
	clock       func() time.Time
	leeway      time.Duration
	maxLifetime time.Duration
	logger      *slog.Logger
}

// Option configures an Authenticator.
type Option func(*Authenticator) error

// WithClock overrides time.Now. It is primarily useful for deterministic tests.
func WithClock(clock func() time.Time) Option {
	return func(authenticator *Authenticator) error {
		if clock == nil {
			return fmt.Errorf("widget auth clock is nil")
		}
		authenticator.clock = clock
		return nil
	}
}

// WithLeeway allows a non-negative amount of clock skew for iat, nbf, and exp.
// The default is zero for strict validation.
func WithLeeway(leeway time.Duration) Option {
	return func(authenticator *Authenticator) error {
		if leeway < 0 {
			return fmt.Errorf("widget auth leeway must not be negative")
		}
		authenticator.leeway = leeway
		return nil
	}
}

// WithMaxLifetime bounds replay-row retention and limits how long a stolen
// disposable token can remain acceptable. The default is DefaultMaxTokenLifetime.
func WithMaxLifetime(lifetime time.Duration) Option {
	return func(authenticator *Authenticator) error {
		if lifetime <= 0 {
			return fmt.Errorf("widget auth maximum lifetime must be positive")
		}
		authenticator.maxLifetime = lifetime
		return nil
	}
}

// WithLogger enables safe structured diagnostics for widget-auth rejections.
// A nil logger disables diagnostics.
func WithLogger(logger *slog.Logger) Option {
	return func(authenticator *Authenticator) error {
		authenticator.logger = logger
		return nil
	}
}

func NewAuthenticator(repository Repository, secrets SecretOpener, options ...Option) (*Authenticator, error) {
	if repository == nil {
		return nil, fmt.Errorf("widget auth repository is nil")
	}
	if secrets == nil {
		return nil, fmt.Errorf("widget auth secret opener is nil")
	}

	authenticator := &Authenticator{
		repository:  repository,
		secrets:     secrets,
		clock:       time.Now,
		maxLifetime: DefaultMaxTokenLifetime,
	}
	for _, option := range options {
		if option == nil {
			return nil, fmt.Errorf("widget auth option is nil")
		}
		if err := option(authenticator); err != nil {
			return nil, err
		}
	}
	return authenticator, nil
}

// Verify validates rawToken without consuming its jti. Callers must either use
// Authenticate or durably consume Principal.UsedToken in the same transaction
// as the operation authorized by the token.
func (a *Authenticator) Verify(ctx context.Context, rawToken string) (Principal, error) {
	if a == nil {
		return Principal{}, fmt.Errorf("widget authenticator is nil")
	}

	hint, err := parseUnverifiedHint(rawToken)
	if err != nil {
		return Principal{}, newFailure(reasonTokenFormat, err)
	}
	material, err := a.repository.FindVerificationMaterial(ctx, hint.ClientUUID, hint.AccountID)
	if errors.Is(err, ErrUnknownTenant) {
		return Principal{}, newFailure(reasonTenantNotFound, fmt.Errorf("%w: tenant lookup failed", ErrInvalidToken))
	}
	if err != nil {
		return Principal{}, newFailure(reasonTenantLookupError, fmt.Errorf("lookup widget verification material: %w", err))
	}
	if err := validateMaterial(material, hint); err != nil {
		return Principal{}, newFailure(reasonMaterialMismatch, fmt.Errorf("invalid widget verification material: %w", err))
	}

	expectedAudience, err := AudienceForRedirectURI(material.RedirectURI)
	if err != nil {
		return Principal{}, newFailure(reasonDeriveAudienceError, fmt.Errorf("derive widget audience: %w", err))
	}
	expectedIssuer, err := IssuerForAccountDomain(material.AccountDomain)
	if err != nil {
		return Principal{}, newFailure(reasonDeriveIssuerError, fmt.Errorf("derive widget issuer: %w", err))
	}

	secret, err := a.secrets.Open(
		material.ClientSecretKeyVersion,
		material.ClientSecretCiphertext,
		cryptox.IntegrationSecretAAD(material.IntegrationID),
	)
	if err != nil {
		return Principal{}, newFailure(reasonDecryptSecretError, fmt.Errorf("decrypt widget signing secret: %w", err))
	}
	defer clear(secret)
	if len(secret) == 0 {
		return Principal{}, newFailure(reasonDecryptSecretError, fmt.Errorf("decrypted widget signing secret is empty"))
	}

	now := a.clock().UTC()
	claims, err := a.parseVerified(rawToken, secret, now)
	if err != nil {
		return Principal{}, newFailure(reasonSignatureInvalid, err)
	}
	if err := validateStrictPayloadShape(rawToken); err != nil {
		return Principal{}, newFailure(reasonPayloadShapeInvalid, fmt.Errorf("%w: payload shape: %v", ErrInvalidToken, err))
	}
	if failure := validateClaims(
		claims, material, expectedAudience, expectedIssuer, now, a.leeway, a.maxLifetime,
	); failure != nil {
		failure.Err = fmt.Errorf("%w: claims: %v", ErrInvalidToken, failure.Err)
		return Principal{}, failure
	}

	principal := Principal{
		Product:          material.product,
		IntegrationID:    material.IntegrationID,
		InstallationID:   material.InstallationID,
		AccountID:        claims.AccountID,
		UserID:           claims.UserID,
		ClientUUID:       claims.ClientUUID,
		Issuer:           expectedIssuer,
		TokenID:          claims.ID,
		TokenIssuedAt:    claims.IssuedAt.Time.UTC(),
		TokenClockLeeway: a.leeway,
		TokenRetainUntil: claims.ExpiresAt.Time.UTC().Add(a.leeway),
		TokenExpiresAt:   claims.ExpiresAt.Time.UTC(),
	}
	if err := material.denial(principal.UsedToken()); err != nil {
		return Principal{}, err
	}
	return principal, nil
}

// Authenticate validates rawToken and atomically consumes its jti. A principal
// is never returned for a replayed token.
func (a *Authenticator) Authenticate(ctx context.Context, rawToken string) (Principal, error) {
	principal, err := a.Verify(ctx, rawToken)
	if err != nil {
		return Principal{}, err
	}
	if err := a.repository.ConsumeToken(ctx, principal.UsedToken()); err != nil {
		if errors.Is(err, ErrReplay) {
			return Principal{}, ErrReplay
		}
		return Principal{}, fmt.Errorf("persist widget token consumption: %w", err)
	}
	return principal, nil
}

func parseUnverifiedHint(rawToken string) (tokenHint, error) {
	if rawToken == "" || len(rawToken) > maxTokenLength || rawToken != strings.TrimSpace(rawToken) {
		return tokenHint{}, fmt.Errorf("%w: token is empty, too large, or has surrounding whitespace", ErrInvalidToken)
	}

	unverified := &unverifiedClaims{}
	parser := jwt.NewParser(jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	token, _, err := parser.ParseUnverified(rawToken, unverified)
	if err != nil || token == nil || token.Method == nil {
		return tokenHint{}, fmt.Errorf("%w: malformed compact token", ErrInvalidToken)
	}
	if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
		return tokenHint{}, fmt.Errorf("%w: signing algorithm must be HS256", ErrInvalidToken)
	}
	if !isSafeIdentifier(unverified.ClientUUID) || unverified.AccountID <= 0 {
		return tokenHint{}, fmt.Errorf("%w: invalid client_uuid or account_id hint", ErrInvalidToken)
	}
	return tokenHint{ClientUUID: unverified.ClientUUID, AccountID: unverified.AccountID}, nil
}

func (a *Authenticator) parseVerified(rawToken string, secret []byte, now time.Time) (*Claims, error) {
	claims := &Claims{}
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(a.leeway),
		jwt.WithTimeFunc(func() time.Time { return now }),
	)
	token, err := parser.ParseWithClaims(rawToken, claims, func(token *jwt.Token) (any, error) {
		if token.Method != jwt.SigningMethodHS256 || token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("unexpected signing algorithm")
		}
		return secret, nil
	})
	if err != nil || token == nil || !token.Valid {
		return nil, fmt.Errorf("%w: signature or registered claims validation failed", ErrInvalidToken)
	}
	return claims, nil
}

func validateMaterial(material VerificationMaterial, hint tokenHint) error {
	if material.IntegrationID == uuid.Nil || material.InstallationID == uuid.Nil {
		return fmt.Errorf("integration and installation IDs are required")
	}
	if material.ClientUUID != hint.ClientUUID || material.AccountID != hint.AccountID {
		return fmt.Errorf("lookup result does not match token hint")
	}
	if !isSafeIdentifier(material.ClientUUID) {
		return fmt.Errorf("client UUID is invalid")
	}
	if len(material.ClientSecretCiphertext) == 0 || material.ClientSecretKeyVersion <= 0 {
		return fmt.Errorf("encrypted client secret and positive key version are required")
	}
	if material.RedirectURI == "" || material.AccountDomain == "" {
		return fmt.Errorf("redirect URI and account domain are required")
	}
	return nil
}

func validateClaims(
	claims *Claims,
	material VerificationMaterial,
	expectedAudience string,
	expectedIssuer string,
	now time.Time,
	leeway time.Duration,
	maxLifetime time.Duration,
) *Failure {
	if claims == nil || claims.ExpiresAt == nil || claims.IssuedAt == nil || claims.NotBefore == nil {
		return newFailure(reasonClaimsInvalid, fmt.Errorf("iat, nbf, and exp are required"))
	}

	failure := newFailure(reasonClaimsInvalid, nil)
	failure.ClientUUIDMatch = boolPtr(claims.ClientUUID == material.ClientUUID && isSafeIdentifier(claims.ClientUUID))
	failure.AccountIDMatch = boolPtr(claims.AccountID == material.AccountID && claims.AccountID > 0)
	failure.UserIDValid = boolPtr(claims.UserID > 0)

	if !isSafeIdentifier(claims.ID) {
		failure.Err = fmt.Errorf("jti is invalid")
		return failure
	}
	if claims.ClientUUID != material.ClientUUID || !isSafeIdentifier(claims.ClientUUID) {
		failure.Err = fmt.Errorf("client_uuid mismatch")
		return failure
	}
	if claims.AccountID != material.AccountID || claims.AccountID <= 0 || claims.UserID <= 0 {
		failure.Err = fmt.Errorf("account_id or user_id is invalid")
		return failure
	}
	if len(claims.Audience) != 1 {
		failure.AudienceMatch = boolPtr(false)
		failure.Err = fmt.Errorf("aud must contain exactly one origin")
		return failure
	}
	audience, err := normalizeClaimOrigin(claims.Audience[0], false)
	failure.AudienceMatch = boolPtr(err == nil && audience == expectedAudience)
	if err != nil || audience != expectedAudience {
		failure.Err = fmt.Errorf("aud mismatch")
		return failure
	}
	issuer, err := normalizeClaimOrigin(claims.Issuer, true)
	failure.IssuerMatch = boolPtr(err == nil && issuer == expectedIssuer)
	if err != nil || issuer != expectedIssuer {
		failure.Err = fmt.Errorf("iss mismatch")
		return failure
	}

	if !claims.ExpiresAt.Time.After(claims.IssuedAt.Time) || !claims.ExpiresAt.Time.After(claims.NotBefore.Time) {
		failure.Err = fmt.Errorf("exp must be after iat and nbf")
		return failure
	}
	lifetime := claims.ExpiresAt.Time.Sub(claims.IssuedAt.Time)
	failure.TokenLifetimeSec = float64Ptr(lifetime.Seconds())
	failure.MaxLifetimeSec = float64Ptr(maxLifetime.Seconds())
	failure.LeewaySec = float64Ptr(leeway.Seconds())
	if lifetime > maxLifetime {
		failure.Err = fmt.Errorf("token lifetime exceeds maximum")
		return failure
	}
	if !now.Before(claims.ExpiresAt.Time.Add(leeway)) {
		failure.Err = fmt.Errorf("token is expired")
		return failure
	}
	if now.Add(leeway).Before(claims.NotBefore.Time) {
		failure.Err = fmt.Errorf("token is not active yet")
		return failure
	}
	if now.Add(leeway).Before(claims.IssuedAt.Time) {
		failure.Err = fmt.Errorf("token was issued in the future")
		return failure
	}
	return nil
}

func isSafeIdentifier(value string) bool {
	if value == "" || len(value) > 128 || value != strings.TrimSpace(value) {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) || unicode.IsSpace(character) {
			return false
		}
	}
	return true
}

// validateStrictPayloadShape rejects lossy JSON representations (for example
// fractional NumericDate values or an aud array) while still allowing future
// amoCRM claims such as subdomain.
func validateStrictPayloadShape(rawToken string) error {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 || parts[1] == "" {
		return fmt.Errorf("compact token must have three non-empty segments")
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil {
		return fmt.Errorf("payload is not strict unpadded base64url")
	}

	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return fmt.Errorf("payload must be a JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		nameToken, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("read claim name")
		}
		name, ok := nameToken.(string)
		if !ok {
			return fmt.Errorf("claim name must be a string")
		}
		if _, duplicate := fields[name]; duplicate {
			return fmt.Errorf("claim %q is duplicated", name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return fmt.Errorf("decode claim %q", name)
		}
		fields[name] = value
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') {
		return fmt.Errorf("payload object is not terminated")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("payload has trailing JSON data")
	}

	for _, name := range []string{"iss", "aud", "jti", "client_uuid"} {
		raw, exists := fields[name]
		if !exists {
			return fmt.Errorf("claim %q is required", name)
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil || value == "" {
			return fmt.Errorf("claim %q must be a non-empty string", name)
		}
	}
	for _, name := range []string{"iat", "nbf", "exp", "account_id", "user_id"} {
		raw, exists := fields[name]
		if !exists {
			return fmt.Errorf("claim %q is required", name)
		}
		if !integerJSON.Match(raw) {
			return fmt.Errorf("claim %q must be a JSON integer", name)
		}
	}
	return nil
}
