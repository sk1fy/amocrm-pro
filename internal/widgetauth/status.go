package widgetauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpmiddleware"
)

// StatusStore is only for connection and activation. The general and product
// repositories never resolve inactive installations. CASE keeps the diagnostic
// lookup off the active path. Never infer revocation from an expired lease.
type StatusStore struct{ *Store }

func NewStatusStore(pool *pgxpool.Pool) *StatusStore { return &StatusStore{NewStore(pool)} }
func (s *StatusStore) FindVerificationMaterial(ctx context.Context, client string, account int64) (VerificationMaterial, error) {
	var m VerificationMaterial
	err := s.pool.QueryRow(ctx, `SELECT n.id,a.id,n.client_id,n.client_secret_ciphertext,n.client_secret_key_version,
 n.redirect_uri,a.account_id,a.account_domain,n.code,a.status,
 CASE WHEN a.status='reauth_required' THEN COALESCE((
 SELECT d.kind='disconnect_oauth_revoked' FROM platform_lifecycle_diagnostic_ledger d
 WHERE d.installation_id=a.id AND d.created_at>=a.updated_at ORDER BY d.created_at DESC,d.event_id DESC LIMIT 1
 ),false) ELSE false END
 FROM integrations n JOIN installations a ON a.integration_id=n.id
 WHERE n.client_id=$1 AND a.account_id=$2 AND n.status='active'`, client, account).Scan(
		&m.IntegrationID, &m.InstallationID, &m.ClientUUID, &m.ClientSecretCiphertext, &m.ClientSecretKeyVersion, &m.RedirectURI, &m.AccountID, &m.AccountDomain, &m.product, &m.status, &m.revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return VerificationMaterial{}, ErrUnknownTenant
	}
	if err != nil {
		return VerificationMaterial{}, fmt.Errorf("status material: %w", err)
	}
	return m, nil
}

// A denial never carries a principal into downstream business handlers.
type statusDenial struct {
	code         string
	token        UsedToken
	installation uuid.UUID
	product      string
}

func (d *statusDenial) Error() string { return d.code }
func (d *statusDenial) Unwrap() error { return ErrInvalidToken }
func (m VerificationMaterial) denial(token UsedToken) error {
	switch m.status {
	case "", "active":
		return nil
	case "reauth_required":
		if m.revoked {
			return &statusDenial{"oauth_revoked", token, m.InstallationID, m.product}
		}
		return &statusDenial{"reauth_required", token, m.InstallationID, m.product}
	case "authorizing", "pending":
		return &statusDenial{"installation_pending", token, m.InstallationID, m.product}
	case "error":
		return &statusDenial{"installation_error", token, m.InstallationID, m.product}
	case "uninstalled":
		return &statusDenial{"uninstalled", token, m.InstallationID, m.product}
	default:
		return &statusDenial{"installation_disabled", token, m.InstallationID, m.product}
	}
}

func (a *Authenticator) rejectStatus(w http.ResponseWriter, r *http.Request, d *statusDenial, admit func(http.ResponseWriter, Principal) bool) {
	if origin := r.Header.Get("Origin"); origin != "" && origin != d.token.Issuer {
		unauthorized(w)
		return
	}
	httpmiddleware.VerifiedWidget(w, d.token.AccountID, d.token.IntegrationID, d.installation, d.product)
	// Only a confirmed revocation changes the public response. Consume its
	// one-time token before showing the recovery link.
	if d.code != "oauth_revoked" || admit == nil {
		httpmiddleware.WidgetReason(w, d.code)
		unauthorized(w)
		return
	}
	if !admit(w, Principal{IntegrationID: d.token.IntegrationID, InstallationID: d.installation, AccountID: d.token.AccountID, Product: d.product}) {
		return
	}
	if err := a.repository.ConsumeToken(r.Context(), d.token); err != nil {
		httpmiddleware.WidgetReason(w, failureReason(err))
		a.logAuthRejection(r, err)
		unauthorized(w)
		return
	}
	httpmiddleware.WidgetReason(w, d.code)
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":{"code":"oauth_revoked"}}`))
}
