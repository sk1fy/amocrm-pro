package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

const DisconnectJobType = "oauth.disconnect"

const (
	DisconnectOutcomeConfirmed      = "confirmed"
	DisconnectOutcomeAccessRetained = "access_retained"
	DisconnectOutcomeOAuthRevoked   = "oauth_revoked"
	DisconnectOutcomeReview         = "review"
	DisconnectOutcomeSuperseded     = "superseded"
)

type disconnectSignal struct {
	Sequence              int64     `json:"sequence"`
	AuthorizationSequence int64     `json:"authorization_sequence,omitempty"`
	ReceivedAt            time.Time `json:"received_at,omitempty"`
	Generation            int64     `json:"generation,omitempty"`
	TokenVersion          int64     `json:"token_version,omitempty"`
	HookReason            string    `json:"hook_reason,omitempty"`
}

type disconnectOutcome struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

type WidgetVerifier interface {
	CheckWidget(context.Context, string, string, string) (amocrm.WidgetCheck, error)
}

var errDisconnectSignature = errors.New("invalid disconnect signature")

func normalizeHookReason(q url.Values) (string, error) {
	values, present := q["hook_reason"]
	if !present {
		return wire.HookReasonMissing, nil
	}
	if len(values) != 1 {
		return "", errors.New("duplicate disconnect hook reason")
	}
	switch values[0] {
	case wire.HookReasonIntegrationUninstalled:
		return wire.HookReasonIntegrationUninstalled, nil
	case wire.HookReasonLastAdminUserAccessRevoked:
		return wire.HookReasonLastAdminUserAccessRevoked, nil
	default:
		return wire.HookReasonUnknown, nil
	}
}

func NewDisconnectHandler(store *Store) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		q := r.URL.Query()
		client, clientErr := uuid.Parse(q.Get("client_uuid"))
		accountText := q.Get("account_id")
		account, accountErr := strconv.ParseInt(accountText, 10, 64)
		signature := q.Get("signature")
		hookReason, reasonErr := normalizeHookReason(q)
		if clientErr != nil || client == uuid.Nil || client.String() != q.Get("client_uuid") ||
			accountErr != nil || account <= 0 || strconv.FormatInt(account, 10) != accountText ||
			len(signature) != 64 || len(q["client_uuid"]) != 1 || len(q["account_id"]) != 1 || len(q["signature"]) != 1 ||
			reasonErr != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		err := store.enqueueDisconnect(ctx, client, account, signature, hookReason, time.Now().UTC())
		switch {
		case err == nil:
			w.WriteHeader(http.StatusAccepted)
		case errors.Is(err, pgx.ErrNoRows), errors.Is(err, errDisconnectSignature):
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
}

func (s *Store) enqueueDisconnect(ctx context.Context, client uuid.UUID, account int64, signature, hookReason string, receivedAt time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var integration, installation uuid.UUID
	var receivedSequence, receivedTokenVersion int64
	var encrypted []byte
	var keyVersion int
	err = tx.QueryRow(ctx, `
		SELECT g.id,i.id,COALESCE(c.sequence,0),COALESCE(oc.token_version,0),
			g.client_secret_ciphertext,g.client_secret_key_version
		FROM integrations g
		JOIN installations i ON i.integration_id=g.id AND i.account_id=$2
		LEFT JOIN platform_lifecycle_cursors c ON c.installation_id=i.id
		LEFT JOIN oauth_credentials oc ON oc.installation_id=i.id
		JOIN platform_lifecycle_integrations m ON m.integration_id=g.id AND m.product_code=g.code
		WHERE g.client_id=$1 AND g.code IN ('rkrs_compact_fields','rkrs_client_avatar','rkrs_dynamic_fields')
		FOR SHARE OF g`, client.String(), account).Scan(&integration, &installation, &receivedSequence, &receivedTokenVersion, &encrypted, &keyVersion)
	if err != nil {
		return err
	}
	secret, err := s.cipher.Open(keyVersion, encrypted, integrationSecretAAD(integration))
	if err != nil {
		return err
	}
	defer clear(secret)
	if !amocrm.ValidDisconnectSignature(client.String(), strconv.FormatInt(account, 10), signature, secret) {
		return errDisconnectSignature
	}

	// Use the same lock order as OAuth and serialize duplicate notifications.
	current, err := corelifecycle.LockInstallation(ctx, tx, installation)
	if err != nil {
		return err
	}
	// Read the sequence before waiting for the installation lock. OAuth may
	// have committed while we were verifying the signature.
	record := func(action string, jobID *uuid.UUID) error {
		_, err := tx.Exec(ctx, `INSERT INTO audit_log
			(installation_id,actor_type,action,object_type,object_id,metadata)
			VALUES ($1,'integration',$2,'installation',$1::uuid::text,
				jsonb_strip_nulls(jsonb_build_object('sequence',$3::bigint,'check_id',$4::uuid,
					'hook_reason',$5::text,'received_at',$6::timestamptz,'token_version',NULLIF($7::bigint,0))))`,
			installation, action, receivedSequence, jobID, hookReason, receivedAt, receivedTokenVersion)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if current.Status == "uninstalled" {
		return record("disconnect.already_closed", nil)
	}
	if receivedSequence == 0 {
		return record("disconnect.review", nil)
	}
	var sequence, generation, authorizationSequence int64
	var superseded bool
	err = tx.QueryRow(ctx, `SELECT generation,sequence,authorization_sequence, EXISTS (
		SELECT FROM platform_lifecycle_ledger
		WHERE installation_id=$1 AND sequence>$2 AND reason IN ('oauth_insert','oauth_upsert')
	) FROM platform_lifecycle_cursors WHERE installation_id=$1 AND NOT closed`,
		installation, receivedSequence).Scan(&generation, &sequence, &authorizationSequence, &superseded)
	if err != nil {
		return err
	}
	if superseded {
		if err := corelifecycle.RecordDisconnectResult(ctx, tx, installation, generation, nil, receivedAt,
			wire.DiagnosticDisconnectSuperseded, "new_authorization"); err != nil {
			return err
		}
		return record("disconnect.superseded", nil)
	}
	resourceID := strconv.FormatInt(sequence, 10)
	// Only a check that has not started can cover this signal. Lock it so a
	// worker cannot claim it before this transaction accepts the new hook.
	var waiting uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM jobs WHERE installation_id=$1 AND type=$2
		AND resource_type='oauth_disconnect' AND resource_id=$3
		AND status IN ('queued','retry') AND attempts<max_attempts
		ORDER BY created_at,id LIMIT 1 FOR UPDATE`, installation, DisconnectJobType, resourceID).Scan(&waiting)
	if err == nil {
		return record("disconnect.received", &waiting)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	check, err := jobs.NewStore(s.pool).EnqueueTx(ctx, tx, jobs.EnqueueParams{
		InstallationID: &installation, Type: DisconnectJobType, ResourceType: "oauth_disconnect",
		ResourceID: resourceID, Payload: disconnectSignal{
			Sequence: sequence, Generation: generation, AuthorizationSequence: authorizationSequence, ReceivedAt: receivedAt, TokenVersion: receivedTokenVersion, HookReason: hookReason,
		}, MaxAttempts: 8,
	})
	if err != nil {
		return err
	}
	if err := corelifecycle.RecordDisconnectSignal(ctx, tx, current, generation, authorizationSequence, check.ID, receivedAt, hookReason); err != nil {
		return err
	}
	return record("disconnect.received", &check.ID)
}

func rejectedOAuthFailure(failure *OAuthFailure) bool {
	switch failure.Category {
	case amocrm.OAuthCategoryInvalidGrant, amocrm.OAuthCategoryInvalidClient,
		amocrm.OAuthCategoryAmbiguousUnauthorized, amocrm.OAuthCategoryInvalidRequest,
		amocrm.OAuthCategoryAmbiguousResponse:
		return true
	}
	return false
}

func retryableOAuthFailure(failure *OAuthFailure) bool {
	switch failure.Category {
	case amocrm.OAuthCategoryRateLimited, amocrm.OAuthCategoryTemporary,
		amocrm.OAuthCategoryNetwork, amocrm.OAuthCategoryDeadline, amocrm.OAuthCategoryCanceled:
		return true
	}
	return false
}

// NewDisconnectJobHandler uses the normal refresh lease, including for a
// credential previously marked as requiring reauthorization. OAuth rejection
// alone never proves removal: when an allowed credential of the same account
// exists, /api/v4/widgets is checked for an explicit inactive state.
func NewDisconnectJobHandler(store *Store, gateway OAuthGateway, budget ...*amocrm.Client) jobs.Handler {
	return NewDisconnectHandlerWithProvider(store, gateway, NewTokenProvider(store.pool, store.cipher, gateway), budget...)
}

// NewDisconnectHandlerWithProvider takes a dedicated provider owned by the disconnect worker.
func NewDisconnectHandlerWithProvider(store *Store, gateway OAuthGateway, tokens *TokenProvider, budget ...*amocrm.Client) jobs.Handler {
	tokens.disconnectProbe = true
	lifecycle := corelifecycle.NewStore(store.pool)
	verifier, _ := gateway.(WidgetVerifier)
	return func(ctx context.Context, job jobs.Job) (json.RawMessage, error) {
		var signal disconnectSignal
		if job.InstallationID == nil || json.Unmarshal(job.Payload, &signal) != nil || signal.Sequence <= 0 || job.CreatedAt.IsZero() {
			return nil, jobs.Permanent("invalid_disconnect_job", errors.New("invalid disconnect job"))
		}
		if signal.HookReason == "" {
			signal.HookReason = wire.HookReasonMissing
		}
		if !wire.ValidHookReason(signal.HookReason) {
			signal.HookReason = wire.HookReasonUnknown
		}
		id := *job.InstallationID
		priorOutcome := func() (json.RawMessage, error) {
			recorded, err := lifecycle.DisconnectRecorded(ctx, id, job.ID)
			if err != nil {
				return nil, err
			}
			if recorded {
				return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeConfirmed})
			}
			return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeSuperseded})
		}
		observed, loadErr := tokens.load(ctx, tokens.pool, id, false)
		stale, err := lifecycle.DisconnectSuperseded(ctx, id, signal.Sequence)
		if err != nil {
			return nil, err
		}
		if stale {
			return priorOutcome()
		}
		if errors.Is(loadErr, pgx.ErrNoRows) {
			return nil, jobs.Retryable("disconnect_missing_credentials", 0, loadErr)
		}
		if loadErr != nil {
			return nil, loadErr
		}
		var accountID int64
		if err := store.pool.QueryRow(ctx, `SELECT account_id FROM installations WHERE id=$1`, id).Scan(&accountID); err != nil {
			return nil, err
		}
		var integrationClientID string
		if err := store.pool.QueryRow(ctx, `SELECT client_id FROM integrations WHERE id=$1`, observed.IntegrationID).Scan(&integrationClientID); err != nil {
			return nil, err
		}

		probe := func(access amocrm.AccessToken) error {
			if access.TokenVersion != observed.TokenVersion {
				stale, checkErr := lifecycle.DisconnectSuperseded(ctx, id, signal.Sequence)
				if stale || checkErr != nil {
					return checkErr
				}
			}
			return checkDisconnectAccount(ctx, gateway, access)
		}
		var access amocrm.AccessToken
		var authErr error
		usingCachedAccess := observed.ExpiresAt.After(time.Now().Add(tokens.refreshAhead))
		if usingCachedAccess {
			access, authErr = tokens.decryptAccess(observed)
		} else {
			access, authErr = tokens.refreshForCheck(ctx, id, observed.TokenVersion, false, job.ID)
		}
		version := observed.TokenVersion
		if authErr == nil {
			authErr = probe(access)
			var api *amocrm.APIError
			if usingCachedAccess && errors.As(authErr, &api) && api.Kind == amocrm.ErrorUnauthorized {
				version = access.TokenVersion
				access, authErr = tokens.refreshForCheck(ctx, id, access.TokenVersion, true, job.ID)
				if authErr == nil {
					authErr = probe(access)
				}
			}
		}
		if stale, err := lifecycle.DisconnectSuperseded(ctx, id, signal.Sequence); err != nil {
			return nil, err
		} else if stale {
			return priorOutcome()
		}

		if access.TokenVersion > 0 {
			version = access.TokenVersion
		}
		var authFailure *OAuthFailure
		if authErr != nil {
			authFailure = newOAuthFailure("account", version, authErr)
			var failure *OAuthFailure
			if errors.As(authErr, &failure) {
				authFailure = failure
			}
			if authFailure.Operation == "account" {
				if err := store.recordAccountProbeFailure(ctx, id, authFailure); err != nil {
					return nil, err
				}
			}
		}

		check := amocrm.WidgetCheck{State: amocrm.WidgetStateUnknown, Reason: "verification_unavailable"}
		var observedWidget corelifecycle.WidgetObservation
		if verifier != nil {
			check, observedWidget = verifyDisconnectWidget(ctx, store, tokens, verifier, id, accountID, integrationClientID, budget...)
		}
		if stale, err := lifecycle.DisconnectSuperseded(ctx, id, signal.Sequence); err != nil {
			return nil, err
		} else if stale {
			return priorOutcome()
		}

		if check.RetryAfter > 0 && job.Attempts < 3 {
			return nil, jobs.Retryable("disconnect_widget_rate_limited", check.RetryAfter, errors.New("widget list unavailable"))
		}
		if authFailure != nil && authFailure.DefinitiveClientRejection() {
			return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeReview, Reason: "invalid_client"})
		}
		// A hook cannot authorize a closure alone. Only a verified list
		// result or a narrowly scoped test stand exception may confirm it.
		explicitInactive := check.State == amocrm.WidgetStateInactive && check.Reason == "active_false"
		deniedRefresh := authFailure != nil && authFailure.Operation == "refresh" && (authFailure.DefinitiveGrantRejection() ||
			authFailure.Category == amocrm.OAuthCategoryAmbiguousUnauthorized && authFailure.StatusCode == http.StatusUnauthorized)
		unknown := check.State == amocrm.WidgetStateUnknown && (check.Reason == "no_verification_source" || check.Reason == "widget_row_absent")
		if signal.HookReason == wire.HookReasonIntegrationUninstalled && (explicitInactive || unknown && deniedRefresh) {
			observedWidget.Reason = check.Reason
			observedWidget.TargetVersion = version
			confirmed, err := lifecycle.ConfirmWidgetCheck(ctx, job, observedWidget)
			if err != nil {
				return nil, err
			}
			if confirmed {
				return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeConfirmed})
			}
		}
		switch check.State {
		case amocrm.WidgetStateInactive:
			return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeReview, Reason: check.Reason})
		case amocrm.WidgetStateActive:
			if authErr != nil && authFailure != nil && rejectedOAuthFailure(authFailure) {
				if authFailure.Operation != "refresh" || (authFailure.Category != amocrm.OAuthCategoryInvalidGrant && authFailure.Category != amocrm.OAuthCategoryAmbiguousUnauthorized) {
					return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeReview, Reason: "widget_active_" + authFailure.Category})
				}
				return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeOAuthRevoked,
					Reason: "widget_active_" + authFailure.Category})
			}
			return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeAccessRetained, Reason: check.Reason})
		}
		if authErr == nil {
			// The hook may arrive before revocation is visible at the account
			// endpoint. Keep the existing bounded recheck only when no widget
			// verifier exists or the widget list could not decide.
			if verifier == nil && job.Attempts < 4 {
				return nil, jobs.Retryable("disconnect_not_yet_visible", 10*time.Second,
					errors.New("amoCRM still accepts the current OAuth grant"))
			}
			if verifier != nil && job.Attempts < 3 && check.Reason == "provider_error" {
				return nil, jobs.Retryable("disconnect_unverified", 10*time.Second,
					errors.New("amoCRM widget list is temporarily unavailable"))
			}
			if verifier == nil {
				return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeAccessRetained})
			}
			return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeReview, Reason: check.Reason})
		}
		if authFailure != nil && retryableOAuthFailure(authFailure) && (authFailure.Operation != "refresh" || authFailure.Category == amocrm.OAuthCategoryRateLimited) {
			return nil, jobs.Retryable("disconnect_oauth_"+authFailure.Category, authFailure.RetryAfter, authFailure)
		}
		if authFailure != nil && rejectedOAuthFailure(authFailure) {
			// No allowed credential could prove the widget state. Do not wait
			// for repeated refresh attempts; complete with an explicit review.
			reason := check.Reason
			if verifier == nil || strings.HasPrefix(check.Reason, "no_verification_source") ||
				check.Reason == "verification_unavailable" || check.Reason == "verification_source_unavailable" {
				reason = "no_verification_source_" + authFailure.Category
			}
			return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeReview, Reason: reason})
		}
		return json.Marshal(disconnectOutcome{Outcome: DisconnectOutcomeReview, Reason: check.Reason})
	}
}

func safeWidgetCheck(check amocrm.WidgetCheck, err error) amocrm.WidgetCheck {
	if check.State == "" {
		check.State = amocrm.WidgetStateUnknown
	}
	if check.State != amocrm.WidgetStateUnknown || check.Reason != "" {
		if check.Reason == "" {
			check.Reason = "widget_check_failed"
		}
		if check.Category == "" {
			check.Category = widgetReasonCategory(check.Reason)
		}
		return check
	}
	result := amocrm.WidgetCheck{State: amocrm.WidgetStateUnknown}
	var apiErr *amocrm.APIError
	switch {
	case errors.As(err, &apiErr):
		result.Reason, result.Category = "provider_error", amocrm.WidgetCategoryHTTPError
	case errors.Is(err, amocrm.ErrTransport), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		result.Reason, result.Category = "transport_error", amocrm.WidgetCategoryTransport
	case errors.Is(err, amocrm.ErrIncompleteResponse):
		result.Reason, result.Category = "incomplete_response", amocrm.WidgetCategoryPagination
	default:
		result.Reason, result.Category = "invalid_response", amocrm.WidgetCategoryJSON
	}
	return result
}

func widgetReasonCategory(reason string) string {
	switch reason {
	case "provider_error":
		return amocrm.WidgetCategoryHTTPError
	case "transport_error":
		return amocrm.WidgetCategoryTransport
	case "invalid_response":
		return amocrm.WidgetCategoryJSON
	case "incomplete_response":
		return amocrm.WidgetCategoryPagination
	case "widget_row_absent":
		return amocrm.WidgetCategoryRowAbsent
	case "duplicate_client_uuid":
		return amocrm.WidgetCategoryDuplicate
	case "active_field_missing":
		return amocrm.WidgetCategoryActiveField
	case "invalid_widget_check_input":
		return amocrm.WidgetCategoryInvalidInput
	case "invalid_account_domain":
		return amocrm.WidgetCategoryInvalidAccount
	case "request_failed":
		return amocrm.WidgetCategoryRequestCreation
	default:
		return amocrm.WidgetCategoryIndeterminate
	}
}

// Independent verification never refreshes the source credential or changes
// the rights of another integration. Expired or blocked sources are skipped.
func verifyDisconnectWidget(ctx context.Context, store *Store, tokens *TokenProvider, verifier WidgetVerifier,
	installationID uuid.UUID, accountID int64, clientUUID string, budget ...*amocrm.Client) (amocrm.WidgetCheck, corelifecycle.WidgetObservation) {
	try := func(access amocrm.AccessToken) (amocrm.WidgetCheck, error) {
		if access.AccountID != accountID || access.Value == "" {
			return amocrm.WidgetCheck{State: amocrm.WidgetStateUnknown, Reason: "account_mismatch"}, nil
		}
		readCtx := ctx
		if len(budget) > 0 && budget[0] != nil {
			readCtx = amocrm.WithWidgetBudget(ctx, budget[0], access)
		}
		return verifier.CheckWidget(readCtx, access.AccountDomain, access.Value, clientUUID)
	}

	var none, source corelifecycle.WidgetObservation
	unknown := func(reason string) (amocrm.WidgetCheck, corelifecycle.WidgetObservation) {
		return amocrm.WidgetCheck{State: amocrm.WidgetStateUnknown, Reason: reason, Category: amocrm.WidgetCategoryIndeterminate}, none
	}
	candidates, err := store.disconnectVerificationSources(ctx, installationID, accountID)
	if err != nil {
		return unknown("verification_source_unavailable")
	}
	if len(candidates) == 0 {
		return unknown("no_verification_source")
	}
	var matched amocrm.WidgetCheck
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return unknown("verification_canceled")
		}
		snapshot, tokenErr := loadCredential(ctx, tokens.pool, candidate, false)
		if tokenErr != nil || snapshot.AccountID != accountID || !snapshot.ExpiresAt.After(time.Now()) {
			return unknown("verification_credential_unavailable")
		}
		access, tokenErr := tokens.decryptAccess(snapshot)
		if tokenErr != nil {
			return unknown("verification_credential_unavailable")
		}
		check, checkErr := try(access)
		if checkErr != nil {
			failure := safeWidgetCheck(check, checkErr)
			var api *amocrm.APIError
			if errors.As(checkErr, &api) && api.Kind == amocrm.ErrorRateLimited {
				failure.RetryAfter = max(time.Second, api.RetryAfter)
				failure.Reason = "widget_rate_limited"
			}
			return failure, none
		}
		if check.State == amocrm.WidgetStateUnknown && check.Reason != "widget_row_absent" {
			return check, none
		}
		if source.Source != uuid.Nil && (matched.State != check.State || matched.Reason != check.Reason) {
			return unknown("conflicting_sources")
		}
		source = corelifecycle.WidgetObservation{Source: candidate, SourceVersion: access.TokenVersion}
		matched = check
	}
	return matched, source
}

func (s *Store) disconnectVerificationSources(ctx context.Context, installationID uuid.UUID, accountID int64) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT i.id
		FROM installations i
		JOIN integrations g ON g.id=i.integration_id
		JOIN oauth_credentials oc ON oc.installation_id=i.id
		JOIN platform_lifecycle_scope sc ON sc.integration_id=i.integration_id AND sc.account_id=i.account_id
		JOIN platform_lifecycle_cursors cur ON cur.installation_id=i.id AND NOT cur.closed
		WHERE i.account_id=$1 AND i.id<>$2 AND oc.expires_at>now() AND NOT oc.refresh_uncertain AND i.status='active' AND g.status='active'
		ORDER BY i.created_at, i.id LIMIT 8`, accountID, installationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func checkDisconnectAccount(ctx context.Context, gateway OAuthGateway, access amocrm.AccessToken) error {
	profile, err := gateway.GetAccount(ctx, access.AccountDomain, access.Value)
	if err == nil && profile.ID != access.AccountID {
		return errors.New("disconnect probe returned a different amoCRM account")
	}
	return err
}

func (s *Store) recordAccountProbeFailure(ctx context.Context, installationID uuid.UUID, failure *OAuthFailure) error {
	var status any
	if failure.StatusCode > 0 {
		status = failure.StatusCode
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO audit_log
		(installation_id,actor_type,action,object_type,object_id,metadata)
		VALUES($1,'oauth','oauth.account_failed','installation',$1::uuid::text,
			jsonb_strip_nulls(jsonb_build_object('operation',$2::text,'category',$3::text,
				'status_code',$4::integer,'token_version',$5::bigint)))`,
		installationID, failure.Operation, failure.Category, status, failure.TokenVersion)
	return err
}
