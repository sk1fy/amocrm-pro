package adminread

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

type SonaDiagnostics interface {
	Diagnostics(ctx context.Context, accountID int64) (sona.Diagnostics, error)
}

func (h *handler) externalWidgets(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
		writeError(w, r, errInvalid("unexpected query or body"))
		return
	}
	var accountID int64
	if raw := chi.URLParam(r, "account_id"); raw != "" {
		var err error
		accountID, err = parseAccountID(raw)
		if err != nil {
			writeError(w, r, err)
			return
		}
	}
	if h.sona == nil {
		writeError(w, r, errUnavailable("external diagnostics unavailable"))
		return
	}
	status, err := h.sona.Diagnostics(r.Context(), accountID)
	if err != nil {
		writeError(w, r, errUnavailable("external diagnostics unavailable"))
		return
	}
	items := []sona.Diagnostics{}
	// Platform withholds account observations until it has a verified link.
	if accountID == 0 || status.LastReceivedAt != nil {
		items = append(items, status)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
