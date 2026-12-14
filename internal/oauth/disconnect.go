package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
)

const DisconnectJobType = "oauth.disconnect"

type disconnectSignal struct {
	Sequence int64 `json:"sequence"`
}

var errDisconnectSignature = errors.New("invalid disconnect signature")

func NewDisconnectHandler(store *Store) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		q := r.URL.Query()
		client, clientErr := uuid.Parse(q.Get("client_uuid"))
		accountText := q.Get("account_id")
		account, accountErr := strconv.ParseInt(accountText, 10, 64)
		signature := q.Get("signature")
		if clientErr != nil || client == uuid.Nil || client.String() != q.Get("client_uuid") ||
			accountErr != nil || account <= 0 || strconv.FormatInt(account, 10) != accountText ||
			len(signature) != 64 || len(q["client_uuid"]) != 1 || len(q["account_id"]) != 1 || len(q["signature"]) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		err := store.enqueueDisconnect(ctx, client, account, signature)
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

func (s *Store) enqueueDisconnect(ctx context.Context, client uuid.UUID, account int64, signature string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var integration, installation uuid.UUID
	var encrypted []byte
	var keyVersion int
	err = tx.QueryRow(ctx, `
		SELECT g.id,i.id,g.client_secret_ciphertext,g.client_secret_key_version
		FROM integrations g
		JOIN installations i ON i.integration_id=g.id AND i.account_id=$2
		JOIN platform_lifecycle_integrations m ON m.integration_id=g.id AND m.product_code=g.code
		WHERE g.client_id=$1 AND g.code IN ('rkrs_compact_fields','rkrs_client_avatar','rkrs_dynamic_fields')
		FOR SHARE OF g`, client.String(), account).Scan(&integration, &installation, &encrypted, &keyVersion)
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
	if current.Status == "uninstalled" {
		return tx.Commit(ctx)
	}
	var sequence int64
	err = tx.QueryRow(ctx, `SELECT sequence FROM platform_lifecycle_cursors
		WHERE installation_id=$1 AND NOT closed`, installation).Scan(&sequence)
	if err != nil {
		return err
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
		return tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	_, err = jobs.NewStore(s.pool).EnqueueTx(ctx, tx, jobs.EnqueueParams{
		InstallationID: &installation, Type: DisconnectJobType, ResourceType: "oauth_disconnect",
		ResourceID: resourceID, Payload: disconnectSignal{Sequence: sequence}, MaxAttempts: 8,
	})
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// NewDisconnectJobHandler uses the normal refresh lease, including for a
// credential previously marked as requiring reauthorization.
func NewDisconnectJobHandler(store *Store, gateway OAuthGateway) jobs.Handler {
	tokens := NewTokenProvider(store.pool, store.cipher, gateway)
	tokens.disconnectProbe = true
	lifecycle := corelifecycle.NewStore(store.pool)
	return func(ctx context.Context, job jobs.Job) (json.RawMessage, error) {
		var signal disconnectSignal
		if job.InstallationID == nil || json.Unmarshal(job.Payload, &signal) != nil || signal.Sequence <= 0 || job.CreatedAt.IsZero() {
			return nil, jobs.Permanent("invalid_disconnect_job", errors.New("invalid disconnect job"))
		}
		id := *job.InstallationID
		superseded, err := lifecycle.DisconnectSuperseded(ctx, id, signal.Sequence)
		if err != nil {
			return nil, err
		}
		priorOutcome := func() (json.RawMessage, error) {
			recorded, err := lifecycle.DisconnectRecorded(ctx, id, job.ID)
			if err != nil {
				return nil, err
			}
			if recorded {
				return json.RawMessage(`{"outcome":"confirmed"}`), nil
			}
			return json.RawMessage(`{"outcome":"superseded"}`), nil
		}
		if superseded {
			return priorOutcome()
		}
		observed, err := tokens.load(ctx, tokens.pool, id, false)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, jobs.Retryable("disconnect_missing_credentials", 0, err)
		}
		if err != nil {
			return nil, err
		}
		var access amocrm.AccessToken
		if observed.ExpiresAt.After(time.Now().Add(tokens.refreshAhead)) {
			access, err = tokens.decryptAccess(observed)
		} else {
			access, err = tokens.refreshIfVersion(ctx, id, observed.TokenVersion, false)
		}
		version := observed.TokenVersion
		var api *amocrm.APIError
		if err == nil {
			err = checkDisconnectAccount(ctx, gateway, access)
			if errors.As(err, &api) && api.Kind == amocrm.ErrorUnauthorized {
				// A rejected access token can still have a valid refresh grant.
				version = access.TokenVersion
				access, err = tokens.RefreshIfCurrent(ctx, access)
				if err == nil {
					err = checkDisconnectAccount(ctx, gateway, access)
				}
			}
		}
		if err != nil {
			if errors.As(err, &api) && api.InvalidRefreshToken {
				closed, err := lifecycle.ConfirmDisconnect(ctx, id, signal.Sequence, version, job.ID, job.CreatedAt)
				if err != nil {
					return nil, err
				}
				if !closed {
					return priorOutcome()
				}
				return json.RawMessage(`{"outcome":"confirmed"}`), nil
			}
			if errors.As(err, &api) && (api.Kind == amocrm.ErrorUnauthorized || api.Kind == amocrm.ErrorValidation) {
				return nil, jobs.Retryable("disconnect_unconfirmed", 0, err)
			}
			return nil, err
		}
		// The hook may arrive before revocation is visible at the account endpoint.
		if job.Attempts < 4 {
			return nil, jobs.Retryable("disconnect_not_yet_visible", 10*time.Second,
				errors.New("amoCRM still accepts the current OAuth grant"))
		}
		return json.RawMessage(`{"outcome":"access_retained"}`), nil
	}
}

func checkDisconnectAccount(ctx context.Context, gateway OAuthGateway, access amocrm.AccessToken) error {
	profile, err := gateway.GetAccount(ctx, access.AccountDomain, access.Value)
	if err == nil && profile.ID != access.AccountID {
		return errors.New("disconnect probe returned a different amoCRM account")
	}
	return err
}
