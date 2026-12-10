package productplatform

import (
	"context"
	"io"
	"mime"
	"net/http"

	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

func (s *LifecycleStore) recordInstallerEmail(ctx context.Context, input wire.InstallerEmail) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE platform_lifecycle.episodes AS e SET installer_email=COALESCE(e.installer_email,$6)
		FROM platform_lifecycle.account_products p
		JOIN platform_lifecycle.accounts a ON a.id=p.account_id
		JOIN platform_lifecycle.products w ON w.id=p.product_id
		WHERE e.installation_id=$1 AND p.installation_id=e.installation_id
		  AND p.integration_id=$2 AND a.amo_account_id=$3
		  AND e.generation=$4 AND e.installed_by=$5
		  AND w.code IN ('rkrs_compact_fields','rkrs_client_avatar','rkrs_dynamic_fields')`,
		input.Installation, input.Integration, input.Account, input.Generation, input.User, input.Email)
	return tag.RowsAffected() == 1, err
}

func (s *LifecycleStore) installerEmail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || contentType != "application/json" || r.URL.RawQuery != "" {
		lifecycleHTTPError(w, http.StatusBadRequest, "invalid_installer_email")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, wire.MaxBody))
	var input wire.InstallerEmail
	if err != nil || wire.Decode(raw, &input) != nil || !input.Valid() {
		lifecycleHTTPError(w, http.StatusBadRequest, "invalid_installer_email")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lifecycleTimeout)
	defer cancel()
	found, err := s.recordInstallerEmail(ctx, input)
	switch {
	case err != nil:
		lifecycleHTTPError(w, http.StatusServiceUnavailable, "installer_email_unavailable")
	case !found:
		lifecycleHTTPError(w, http.StatusNotFound, "installer_episode_unavailable")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
