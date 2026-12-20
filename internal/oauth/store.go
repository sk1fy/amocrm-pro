package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/services"
)

var (
	ErrProductArchived     = errors.New("widget is archived for new installations")
	ErrIntegrationNotFound = errors.New("integration not found")
	ErrInvalidState        = errors.New("OAuth state is invalid, expired, or already used")
)

var integrationCodePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,62}[a-z0-9]$`)

type IntegrationInput struct {
	Code          string
	ClientID      string
	ClientSecret  string
	RedirectURI   string
	WebhookEvents []string
}

type Store struct {
	legacyCheck   func(context.Context, wire.LegacyCheck) (bool, error)
	installPolicy func(context.Context, uuid.UUID) (bool, error)
	pool          *pgxpool.Pool
	cipher        Cipher
}

func NewStore(pool *pgxpool.Pool, cipher Cipher) *Store {
	return &Store{pool: pool, cipher: cipher}
}

// SetInstallPolicy wires the Platform decision before the OAuth HTTP listener starts.
func (s *Store) SetInstallPolicy(policy func(context.Context, uuid.UUID) (bool, error)) {
	s.installPolicy = policy
}

// EnsureIntegration is initial bootstrap only. Existing configuration, secrets,
// status and service grants are never overwritten by process startup.
func (s *Store) EnsureIntegration(ctx context.Context, input IntegrationInput) (Integration, error) {
	if !integrationCodePattern.MatchString(input.Code) {
		return Integration{}, errors.New("integration code must contain 3-64 lowercase letters, digits, underscores, or hyphens")
	}
	if _, err := uuid.Parse(input.ClientID); err != nil {
		return Integration{}, errors.New("amoCRM client id must be a UUID")
	}
	redirect, err := url.Parse(input.RedirectURI)
	if err != nil || redirect.Scheme != "https" || redirect.Host == "" || redirect.User != nil || redirect.Fragment != "" {
		return Integration{}, errors.New("amoCRM redirect URI must be an absolute HTTPS URL without user info or fragment")
	}
	if input.ClientSecret == "" {
		return Integration{}, errors.New("amoCRM client secret is required")
	}
	for _, event := range input.WebhookEvents {
		if strings.TrimSpace(event) == "" || len(event) > 100 {
			return Integration{}, errors.New("webhook event names must be non-empty and at most 100 bytes")
		}
	}
	events, err := json.Marshal(input.WebhookEvents)
	if err != nil {
		return Integration{}, fmt.Errorf("encode webhook events: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Integration{}, fmt.Errorf("begin integration bootstrap: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "integration:"+input.Code); err != nil {
		return Integration{}, fmt.Errorf("lock integration bootstrap: %w", err)
	}
	var existing Integration
	var existingEvents json.RawMessage
	err = tx.QueryRow(ctx, `SELECT id,code,client_id,client_secret_ciphertext,client_secret_key_version,redirect_uri,webhook_events FROM integrations WHERE code=$1 FOR UPDATE`, input.Code).Scan(&existing.ID, &existing.Code, &existing.ClientID, &existing.ClientSecretCiphertext, &existing.ClientSecretKeyVersion, &existing.RedirectURI, &existingEvents)
	if err == nil {
		if err := json.Unmarshal(existingEvents, &existing.WebhookEvents); err != nil {
			return Integration{}, fmt.Errorf("decode bootstrap integration events: %w", err)
		}
		return existing, nil
	}
	integrationID := uuid.New()
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Integration{}, fmt.Errorf("find bootstrap integration: %w", err)
	}
	secret := []byte(input.ClientSecret)
	ciphertext, keyVersion, err := s.cipher.Seal(secret, integrationSecretAAD(integrationID))
	clear(secret)
	if err != nil {
		return Integration{}, fmt.Errorf("encrypt integration secret: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO integrations (
			id, code, client_id, client_secret_ciphertext,
			client_secret_key_version, redirect_uri, status, webhook_events
		) VALUES ($1, $2, $3, $4, $5, $6, 'active', $7)`,
		integrationID, input.Code, input.ClientID, ciphertext, keyVersion, input.RedirectURI, events,
	); err != nil {
		return Integration{}, fmt.Errorf("create bootstrap integration: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO integration_services(integration_id,service_code,enabled) VALUES($1,$2,true)`, integrationID, services.LeadStatus); err != nil {
		return Integration{}, fmt.Errorf("grant bootstrap service: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_log(actor_type,action,object_type,object_id) VALUES('bootstrap','integration.created','integration',$1)`, integrationID.String()); err != nil {
		return Integration{}, fmt.Errorf("audit bootstrap integration: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Integration{}, fmt.Errorf("commit integration bootstrap: %w", err)
	}
	return Integration{ID: integrationID, Code: input.Code, ClientID: input.ClientID, ClientSecretCiphertext: ciphertext, ClientSecretKeyVersion: keyVersion, RedirectURI: input.RedirectURI, WebhookEvents: input.WebhookEvents}, nil
}

func (s *Store) FindIntegrationByCode(ctx context.Context, code string) (Integration, error) {
	return s.findActiveIntegration(ctx, "code", code)
}

func (s *Store) FindIntegrationByClientID(ctx context.Context, clientID string) (Integration, error) {
	return s.findActiveIntegration(ctx, "client_id", clientID)
}

func (s *Store) findActiveIntegration(ctx context.Context, column, value string) (Integration, error) {
	if column != "code" && column != "client_id" {
		return Integration{}, fmt.Errorf("unsupported integration lookup %q", column)
	}
	var integration Integration
	var events json.RawMessage
	err := s.pool.QueryRow(ctx, `
		SELECT id, code, client_id, client_secret_ciphertext,
			client_secret_key_version, redirect_uri, webhook_events
		FROM integrations
		WHERE `+column+` = $1 AND status = 'active'`, value,
	).Scan(
		&integration.ID,
		&integration.Code,
		&integration.ClientID,
		&integration.ClientSecretCiphertext,
		&integration.ClientSecretKeyVersion,
		&integration.RedirectURI,
		&events,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Integration{}, ErrIntegrationNotFound
	}
	if err != nil {
		return Integration{}, fmt.Errorf("find integration: %w", err)
	}
	if err := json.Unmarshal(events, &integration.WebhookEvents); err != nil {
		return Integration{}, fmt.Errorf("decode integration webhook events: %w", err)
	}
	return integration, nil
}

const reauthorizationTargetSQL = `
	SELECT i.integration_id, g.client_id, i.account_id, i.account_domain,i.updated_at
	FROM installations i JOIN integrations g ON g.id=i.integration_id
	LEFT JOIN platform_lifecycle_cursors c ON c.installation_id=i.id
	LEFT JOIN platform_lifecycle_scope s ON s.integration_id=i.integration_id AND s.account_id=i.account_id
	WHERE i.id=$1 AND i.status='reauth_required' AND g.status='active'
		AND COALESCE(c.sequence,0)=$2 AND NOT COALESCE(c.closed,false)
		AND (s.account_id IS NOT NULL
			OR (s.account_id IS NULL AND c.installation_id IS NULL
				AND EXISTS(SELECT 1 FROM platform_observation_bindings b
					WHERE b.installation_id=i.id AND b.integration_id=i.integration_id AND b.amo_account_id=i.account_id)))`

type reauthorizationScope struct {
	legacyInsert bool
	installation uuid.UUID
	sequence     int64
	revision     time.Time
}

type reauthorizationTarget struct {
	integration uuid.UUID
	clientID    string
	account     int64
	domain      string
	revision    time.Time
}

func (s *Store) reauthorizationTarget(ctx context.Context, installation uuid.UUID, sequence int64) (reauthorizationTarget, error) {
	var target reauthorizationTarget
	err := s.pool.QueryRow(ctx, reauthorizationTargetSQL, installation, sequence).Scan(&target.integration, &target.clientID, &target.account, &target.domain, &target.revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return reauthorizationTarget{}, ErrInvalidState
	}
	if err != nil {
		return reauthorizationTarget{}, fmt.Errorf("read reauthorization installation: %w", err)
	}
	return target, nil
}

func (s *Store) CreateState(
	ctx context.Context,
	integrationID uuid.UUID,
	returnURL string,
	ttl time.Duration,
) (string, time.Time, error) {
	return s.createState(ctx, integrationID, returnURL, ttl, reauthorizationScope{})
}

func (s *Store) createState(ctx context.Context, integrationID uuid.UUID, returnURL string, ttl time.Duration, scope reauthorizationScope) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, fmt.Errorf("generate OAuth state: %w", err)
	}
	state := base64.RawURLEncoding.EncodeToString(raw)
	var installationID *uuid.UUID
	var revision *time.Time
	if scope.installation != uuid.Nil {
		installationID = &scope.installation
		revision = &scope.revision
		state = reauthorizationStatePrefix + state
	}
	hash := oauthStateHash(state)
	expiresAt := time.Now().UTC().Add(ttl)
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO oauth_states (integration_id, state_hash, return_url, expires_at, installation_id, metadata)
		VALUES ($1, $2, $3, $4, $5, CASE WHEN $5::uuid IS NULL THEN '{}'::jsonb
			ELSE jsonb_build_object('lifecycle_sequence', $6::bigint, 'installation_revision', $7::timestamptz) END)`, integrationID, hash[:], returnURL, expiresAt, installationID, scope.sequence, revision); err != nil {
		return "", time.Time{}, fmt.Errorf("save OAuth state: %w", err)
	}
	return state, expiresAt, nil
}

const reauthorizationStatePrefix = "reauth-v1."

func oauthStateHash(state string) [sha256.Size]byte {
	if strings.HasPrefix(state, reauthorizationStatePrefix) {
		return sha256.Sum256(scopedStateHashInput(state))
	}
	return sha256.Sum256([]byte(state))
}

// Legacy Core hashes raw callback state. Keep this preimage longer than the
// legacy handler's fixed 256-byte limit, even when supplied directly to it.
func scopedStateHashInput(state string) []byte {
	const domain = "amocrm-reauthorization-state"
	var padding [257]byte
	return []byte(domain + string(padding[:]) + state)
}

// ClaimInstallCode records an amoCRM install code as an already consumed state,
// so a replayed or concurrent widget-install callback is rejected like a used
// state. Only the hash is stored; cleanup removes it after ttl.
func (s *Store) ClaimInstallCode(ctx context.Context, integrationID uuid.UUID, code string, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return withCallbackOutcome(err, callbackRepeatable)
	}
	hash := installCodeHash(code)
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO oauth_states (integration_id, state_hash, metadata, expires_at, consumed_at)
		VALUES ($1, $2, '{"kind":"widget_install"}', $3, now())
		ON CONFLICT (state_hash) DO NOTHING`, integrationID, hash[:], time.Now().UTC().Add(ttl))
	if err != nil {
		return withCallbackOutcome(fmt.Errorf("claim install code: %w", err), callbackUncertain)
	}
	if tag.RowsAffected() != 1 {
		return ErrInvalidState
	}
	return nil
}

func installCodeHash(code string) [sha256.Size]byte {
	return sha256.Sum256([]byte("amocrm-install-code\x00" + code))
}

func (s *Store) HasInstallCodeClaim(ctx context.Context, code string) (bool, error) {
	hash := installCodeHash(code)
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM oauth_states WHERE state_hash = $1)`, hash[:]).Scan(&exists); err != nil {
		return false, fmt.Errorf("find install code claim: %w", err)
	}
	return exists, nil
}

func (s *Store) ConsumeState(ctx context.Context, rawState string) (State, error) {
	if err := ctx.Err(); err != nil {
		return State{}, withCallbackOutcome(err, callbackRepeatable)
	}
	hash := oauthStateHash(rawState)
	var state State
	var events json.RawMessage
	var installationID *uuid.UUID
	var revision *time.Time
	err := s.pool.QueryRow(ctx, `
		WITH consumed AS (
			UPDATE oauth_states
			SET consumed_at = now()
			WHERE state_hash = $1 AND consumed_at IS NULL AND expires_at > now()
			  AND (installation_id IS NOT NULL) = $2
			RETURNING id, integration_id, return_url, expires_at, installation_id, metadata
		)
		SELECT consumed.id, COALESCE(consumed.return_url, ''), consumed.expires_at,
			i.id, i.code, i.client_id, i.client_secret_ciphertext,
			i.client_secret_key_version, i.redirect_uri, i.webhook_events, consumed.installation_id,
			COALESCE((consumed.metadata->>'lifecycle_sequence')::bigint,0),
			(consumed.metadata->>'installation_revision')::timestamptz
		FROM consumed
		JOIN integrations i ON i.id = consumed.integration_id
		WHERE i.status = 'active'`, hash[:], strings.HasPrefix(rawState, reauthorizationStatePrefix),
	).Scan(
		&state.ID,
		&state.ReturnURL,
		&state.ExpiresAt,
		&state.Integration.ID,
		&state.Integration.Code,
		&state.Integration.ClientID,
		&state.Integration.ClientSecretCiphertext,
		&state.Integration.ClientSecretKeyVersion,
		&state.Integration.RedirectURI,
		&events,
		&installationID,
		&state.Reauthorization.sequence,
		&revision,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return State{}, ErrInvalidState
	}
	if err != nil {
		return State{}, withCallbackOutcome(fmt.Errorf("consume OAuth state: %w", err), callbackUncertain)
	}
	if err := json.Unmarshal(events, &state.Integration.WebhookEvents); err != nil {
		return State{}, withCallbackOutcome(fmt.Errorf("decode integration webhook events: %w", err), callbackConsumed)
	}
	if installationID != nil {
		if revision == nil {
			return State{}, ErrInvalidState
		}
		state.Reauthorization.installation = *installationID
		state.Reauthorization.revision = *revision
	}
	return state, nil
}

func (s *Store) checkInstallAdmission(ctx context.Context, tx pgx.Tx, integration uuid.UUID, account int64) error {
	// Keep a concurrent uninstall from turning a permitted renewal into a reinstall.
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM installations WHERE integration_id=$1 AND account_id=$2 FOR UPDATE`, integration, account).Scan(&status)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if status == "active" || status == "reauth_required" {
		return nil
	}

	if s.installPolicy == nil {
		// Standalone Core has no catalog. If this integration was enrolled by
		// Platform, missing configuration cannot authorize a new installation.
		var managed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_lifecycle_integrations WHERE integration_id=$1 AND auto_enroll)`, integration).Scan(&managed); err != nil {
			return err
		}
		if managed {
			return errors.New("Platform catalog is not configured")
		}
		return nil
	}
	allowed, err := s.installPolicy(ctx, integration)
	if err != nil {
		return fmt.Errorf("check catalog availability: %w", err)
	}
	if !allowed {
		return ErrProductArchived
	}
	return nil
}

func (s *Store) SaveInstallation(
	ctx context.Context,
	integration Integration,
	account Account,
	accountDomain string,
	token Token,
) (InstallationResult, error) {
	return s.saveInstallation(ctx, integration, account, accountDomain, token, reauthorizationScope{}, wire.OAuthSourceState)
}

func (s *Store) saveInstallation(ctx context.Context, integration Integration, account Account, accountDomain string, token Token, scope reauthorizationScope, source string) (InstallationResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return InstallationResult{}, fmt.Errorf("begin save installation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Serialize installation authorization with operator disable. An OAuth state
	// may have been consumed before the integration was disabled.
	var activeIntegrationID uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM integrations WHERE id=$1 AND status='active' FOR SHARE`, integration.ID).Scan(&activeIntegrationID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return InstallationResult{}, ErrIntegrationNotFound
		}
		return InstallationResult{}, fmt.Errorf("check integration before authorization: %w", err)
	}

	if scope.legacyInsert {
		// Serialize imports per integration without taking table locks.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, integration.ID.String()); err != nil {
			return InstallationResult{}, err
		}
		var conflict bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM installations WHERE integration_id=$1 AND lower(account_domain)=$2 AND account_id<>$3)`, integration.ID, accountDomain, account.ID).Scan(&conflict); err != nil {
			return InstallationResult{}, err
		}
		if conflict {
			return InstallationResult{}, errLegacyConflict
		}
		var valid bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM integrations n JOIN platform_lifecycle_integrations m ON m.integration_id=n.id WHERE n.id=$1 AND n.client_id=$2 AND n.code=$3 AND m.auto_enroll AND m.product_code=n.code)`, integration.ID, integration.ClientID, integration.Code).Scan(&valid); err != nil || !valid {
			return InstallationResult{}, ErrIntegrationNotFound
		}
	}
	if scope.installation != uuid.Nil {
		var locked uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id FROM installations WHERE id=$1 AND integration_id=$2 FOR UPDATE`,
			scope.installation, integration.ID).Scan(&locked); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return InstallationResult{}, ErrInvalidState
			}
			return InstallationResult{}, fmt.Errorf("lock reauthorization installation: %w", err)
		}
		var expected reauthorizationTarget
		err := tx.QueryRow(ctx, reauthorizationTargetSQL, scope.installation, scope.sequence).Scan(
			&expected.integration, &expected.clientID, &expected.account, &expected.domain, &expected.revision,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return InstallationResult{}, ErrInvalidState
		}
		if err != nil {
			return InstallationResult{}, fmt.Errorf("check locked reauthorization installation: %w", err)
		}
		expectedURL, err := amocrm.AccountBaseURL(expected.domain)
		if err != nil || expectedURL.Host != accountDomain || expected.integration != integration.ID || expected.account != account.ID ||
			!expected.revision.Equal(scope.revision) {
			return InstallationResult{}, ErrInvalidState
		}
	}
	if err := s.checkInstallAdmission(ctx, tx, integration.ID, account.ID); err != nil {
		return InstallationResult{}, err
	}
	candidateID := uuid.New()
	var installationID uuid.UUID
	var existingWebhookHash, existingWebhookCiphertext []byte
	var existingWebhookKeyVersion *int
	if err := tx.QueryRow(ctx, `
		INSERT INTO installations (
			id, integration_id, account_id, account_domain, status,
			webhook_status, webhook_settings, installed_by
		) VALUES ($1, $2, $3, $4, CASE WHEN $7::boolean THEN 'pending' ELSE 'active' END, 'pending', $5, NULLIF($6::bigint,0))
		ON CONFLICT (integration_id, account_id) DO UPDATE
		SET account_domain = EXCLUDED.account_domain,
            installed_by = CASE WHEN installations.status='uninstalled' THEN EXCLUDED.installed_by ELSE installations.installed_by END,
			status = 'active',
			webhook_status = 'pending',
			webhook_settings = EXCLUDED.webhook_settings,
			webhook_last_error = NULL,
			updated_at = now()
		WHERE NOT $7::boolean
		RETURNING id, webhook_key_hash, webhook_key_ciphertext, webhook_key_key_version`,
		candidateID, integration.ID, account.ID, accountDomain, integration.WebhookEvents, account.CurrentUserID, scope.legacyInsert,
	).Scan(&installationID, &existingWebhookHash, &existingWebhookCiphertext, &existingWebhookKeyVersion); err != nil {
		return InstallationResult{}, fmt.Errorf("upsert installation: %w", err)
	}

	if scope.legacyInsert {
		if _, err := tx.Exec(ctx, `INSERT INTO audit_log(installation_id,actor_type,action,object_type,object_id,metadata)
 VALUES($1,'oauth','oauth.legacy_staged','installation',$1::uuid::text,'{}')`, installationID); err != nil {
			return InstallationResult{}, err
		}
	}
	// The callback host alone is not an identity observation. Require the
	// subdomain returned by the authenticated account lookup to agree.
	var verifiedDomain string
	if label, _, _ := strings.Cut(accountDomain, "."); wire.ValidOAuthAccountDomain(accountDomain) &&
		strings.EqualFold(label, account.Subdomain) {
		verifiedDomain = accountDomain
	}
	evidence := uuid.New()
	rotateWebhook, err := corelifecycle.NewStore(s.pool).RecordOAuth(ctx, tx, corelifecycle.Installation{
		ID: installationID, Integration: integration.ID, Account: account.ID, InstalledBy: account.CurrentUserID,
		OAuthSource: source, AccountDomain: verifiedDomain, LegacyImport: scope.legacyInsert,
	}, installationID == candidateID, evidence)
	if err != nil {
		return InstallationResult{}, fmt.Errorf("record Platform OAuth lifecycle: %w", err)
	}
	var lifecycleEventID *string
	var eventID uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT event_id FROM platform_lifecycle_ledger WHERE installation_id=$1 AND evidence_id=$2`, installationID, evidence).Scan(&eventID); err == nil {
		text := eventID.String()
		lifecycleEventID = &text
	}
	if scope.legacyInsert && lifecycleEventID == nil {
		return InstallationResult{}, errors.New("legacy import requires a scoped lifecycle event")
	}
	if rotateWebhook || len(existingWebhookHash) == 0 || len(existingWebhookCiphertext) == 0 || existingWebhookKeyVersion == nil {
		plainWebhookKey := make([]byte, 32)
		if _, err := rand.Read(plainWebhookKey); err != nil {
			return InstallationResult{}, fmt.Errorf("generate webhook key: %w", err)
		}
		encodedWebhookKey := base64.RawURLEncoding.EncodeToString(plainWebhookKey)
		webhookHash := sha256.Sum256([]byte(encodedWebhookKey))
		webhookCiphertext, keyVersion, err := s.cipher.Seal([]byte(encodedWebhookKey), webhookKeyAAD(installationID))
		if err != nil {
			return InstallationResult{}, fmt.Errorf("encrypt webhook key: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE installations
			SET webhook_key_hash = $2, webhook_key_ciphertext = $3,
				webhook_key_key_version = $4, webhook_status = 'pending', updated_at = now()
			WHERE id = $1`, installationID, webhookHash[:], webhookCiphertext, keyVersion); err != nil {
			return InstallationResult{}, fmt.Errorf("save webhook key: %w", err)
		}
	}

	accessCiphertext, keyVersion, err := s.cipher.Seal([]byte(token.AccessToken), credentialsAAD(installationID))
	if err != nil {
		return InstallationResult{}, fmt.Errorf("encrypt access token: %w", err)
	}
	refreshCiphertext, refreshKeyVersion, err := s.cipher.Seal([]byte(token.RefreshToken), credentialsAAD(installationID))
	if err != nil {
		return InstallationResult{}, fmt.Errorf("encrypt refresh token: %w", err)
	}
	if refreshKeyVersion != keyVersion {
		return InstallationResult{}, errors.New("active encryption key changed during credential encryption")
	}
	expiresAt := tokenExpiry(token)
	// Reauthorization must drop an in-flight refresh lease so a late finalize
	// cannot persist the previous one-time rotation over the new tokens.
	if _, err := tx.Exec(ctx, `
		INSERT INTO oauth_credentials (
			installation_id, access_token_ciphertext, refresh_token_ciphertext,
			expires_at, token_version, key_version, refreshed_at
		) VALUES ($1, $2, $3, $4, 1, $5, now())
		ON CONFLICT (installation_id) DO UPDATE
		SET access_token_ciphertext = EXCLUDED.access_token_ciphertext,
			refresh_token_ciphertext = EXCLUDED.refresh_token_ciphertext,
			expires_at = EXCLUDED.expires_at,
			token_version = oauth_credentials.token_version + 1,
			key_version = EXCLUDED.key_version,
			lease_token = NULL,
			lease_until = NULL,
			refresh_retry_after = NULL,
			refresh_uncertain = false,
			last_failure_operation = NULL,
			last_failure_category = NULL,
			last_failure_status = NULL,
			last_failure_token_version = NULL,
			last_failure_at = NULL,
			refreshed_at = now(), updated_at = now()`,
		installationID, accessCiphertext, refreshCiphertext, expiresAt, keyVersion,
	); err != nil {
		return InstallationResult{}, fmt.Errorf("save OAuth credentials: %w", err)
	}

	if scope.legacyInsert {
		if err := tx.Commit(ctx); err != nil {
			return InstallationResult{}, err
		}
		return InstallationResult{ID: installationID, AccountID: account.ID, Status: "pending"}, nil
	}
	// A new OAuth authorization fences Task Control even if a disconnect hook
	// was lost and the registry still said active. Refresh does not use this path.
	if _, err := tx.Exec(ctx, `UPDATE task_control_installation_versions SET generation=generation+1,revision=revision+1,evidence='registry',signal_pending=false WHERE installation_id=$1`, installationID); err != nil {
		return InstallationResult{}, fmt.Errorf("fence task control authorization: %w", err)
	}
	payload, _ := json.Marshal(map[string]string{"installation_id": installationID.String()})
	if _, err := tx.Exec(ctx, `
		INSERT INTO jobs (installation_id, type, priority, payload)
		VALUES ($1, 'webhook.reconcile', 10, $2)`, installationID, payload); err != nil {
		return InstallationResult{}, fmt.Errorf("enqueue webhook reconcile: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO audit_log (installation_id, actor_type, action, object_type, object_id, metadata)
		VALUES ($1, 'oauth', 'installation.authorized', 'installation', $2,
			jsonb_strip_nulls(jsonb_build_object('evidence_ref',$3::text,'oauth_source',NULLIF($4,''),
				'account_id',$5::text,'event_id',$6::text)))`,
		installationID, installationID.String(), evidence.String(), source, strconv.FormatInt(account.ID, 10), lifecycleEventID); err != nil {
		return InstallationResult{}, fmt.Errorf("audit installation authorization: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return InstallationResult{}, fmt.Errorf("commit installation: %w", err)
	}
	return InstallationResult{ID: installationID, AccountID: account.ID, Status: "active"}, nil
}

func tokenExpiry(token Token) time.Time {
	base := time.Now().UTC()
	if token.ServerTime > 0 {
		serverTime := time.Unix(token.ServerTime, 0).UTC()
		if delta := serverTime.Sub(base); delta > -24*time.Hour && delta < 24*time.Hour {
			base = serverTime
		}
	}
	return base.Add(time.Duration(token.ExpiresIn) * time.Second)
}
