package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/platformaccess"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/widgetauth"
)

const widgetActivationPath = "/api/v1/widget/activation"

func requiresActivationName(product string) bool {
	switch product {
	case "rkrs_compact_fields", "rkrs_client_avatar", "rkrs_dynamic_fields", "rkrs_advanced_fields":
		return true
	default:
		return false
	}
}

func registerWidgetActivation(router chi.Router, store *corelifecycle.Store, crm *amocrm.Client, client *corelifecycle.ActivationClient,
	protect func(bool, http.Handler) http.Handler, cors func(http.Handler) http.Handler,
) {
	handler := protect(true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		fail := func(status int, code string) { platformaccess.WriteError(w, r.Context(), status, code, 0) }
		var input struct {
			Episode string `json:"episode"`
			Promo   string `json:"promo_code"`
			Phone   string `json:"phone"`
			Name    string `json:"name"`
			Consent string `json:"consent_version"`
		}
		if r.Method == http.MethodPost {
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
			if err != nil || wire.Decode(raw, &input) != nil || input.Consent != wire.ContactConsent {
				fail(http.StatusBadRequest, "invalid_activation_contact")
				return
			}
			input.Phone, err = wire.ContactPhone(input.Phone)
			if err != nil {
				fail(http.StatusBadRequest, "invalid_activation_contact")
				return
			}
		}
		principal, ok := widgetauth.PrincipalFromContext(r.Context())
		if !ok {
			fail(http.StatusUnauthorized, "unauthenticated")
			return
		}
		scope, err := store.AccessProofScope(r.Context(), principal)
		if errors.Is(err, corelifecycle.ErrAccessProofPolicy) || errors.Is(err, corelifecycle.ErrAccessProofDenied) {
			fail(http.StatusNotFound, "activation_unavailable")
			return
		}
		if err != nil {
			fail(http.StatusServiceUnavailable, "unavailable")
			return
		}
		// Older packages omit the episode. New forms echo the scope of their GET
		// so consent cannot cross a reinstall or a concurrent OAuth callback.
		episode := fmt.Sprintf("%s.%d.%d", scope.Installation, scope.Generation, scope.AuthorizationSequence)
		if input.Episode != "" && input.Episode != episode {
			fail(http.StatusConflict, "activation_changed")
			return
		}
		formName := requiresActivationName(scope.Product)
		if formName && r.Method == http.MethodPost {
			input.Name = strings.TrimSpace(input.Name)
			if !validActivationName(input.Name) {
				fail(http.StatusBadRequest, "invalid_activation_contact")
				return
			}
		}
		request := wire.ActivationRequest{Scope: wire.ActivationScope{
			Installation: scope.Installation, Integration: scope.Integration, Account: principal.AccountID,
			Generation: scope.Generation, AuthorizationSequence: scope.AuthorizationSequence,
		}}
		result, err := client.Apply(r.Context(), request)
		if errors.Is(err, corelifecycle.ErrActivationUnavailable) {
			fail(http.StatusNotFound, "activation_unavailable")
			return
		}
		if err != nil {
			fail(http.StatusServiceUnavailable, "unavailable")
			return
		}
		confirmed := func() {
			if err := store.ConfirmActivation(r.Context(), principal.InstallationID, scope.Generation); err != nil {
				fail(http.StatusServiceUnavailable, "unavailable")
				return
			}
			platformaccess.WriteJSON(w, http.StatusOK, result)
		}
		if result.Activated && input.Promo == "" {
			confirmed()
			return
		}
		profile, err := crm.WidgetActivationProfile(r.Context(), principal.InstallationID, principal.UserID, !formName)
		if err != nil {
			fail(http.StatusServiceUnavailable, "activation_profile_unavailable")
			return
		}
		if r.Method == http.MethodGet {
			platformaccess.WriteJSON(w, http.StatusOK, struct {
				Activated bool                     `json:"activated"`
				Episode   string                   `json:"episode"`
				Profile   amocrm.ActivationProfile `json:"profile"`
			}{Profile: profile, Episode: episode})
			return
		}
		if formName {
			profile.Name = input.Name
		}
		request.Contact = &wire.ActivationContact{UserID: principal.UserID, Name: profile.Name, Role: profile.Role, Email: profile.Email,
			Phone: input.Phone, Consent: input.Consent, Promo: input.Promo}
		result, err = client.Apply(r.Context(), request)
		if errors.Is(err, corelifecycle.ErrInvalidPromo) {
			fail(http.StatusUnprocessableEntity, "invalid_promo_code")
			return
		}
		if err != nil || !result.Activated {
			fail(http.StatusServiceUnavailable, "unavailable")
			return
		}
		confirmed()
	}))
	router.Method(http.MethodGet, widgetActivationPath, handler)
	router.Method(http.MethodPost, widgetActivationPath, handler)
	router.Method(http.MethodOptions, widgetActivationPath, cors(http.NotFoundHandler()))
}

func validActivationName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= 512 &&
		strings.IndexFunc(name, unicode.IsControl) == -1
}
