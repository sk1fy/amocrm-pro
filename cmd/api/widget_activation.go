package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platformaccess"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpmiddleware"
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

type activationApplier interface {
	Apply(context.Context, wire.ActivationRequest) (wire.ActivationResult, error)
}

type activationProfileSource interface {
	WidgetActivationProfile(context.Context, uuid.UUID, int64, bool) (amocrm.ActivationProfile, error)
}

type activationResponse struct {
	Activated bool                      `json:"activated"`
	Episode   string                    `json:"episode"`
	Profile   *amocrm.ActivationProfile `json:"profile,omitempty"`
}

func registerWidgetActivation(router chi.Router, store *corelifecycle.Store, crm activationProfileSource, client activationApplier,
	protect func(bool, http.Handler) http.Handler, cors func(http.Handler) http.Handler,
) {
	var checks activationReads
	handler := protect(true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		fail := func(status int, code string) {
			httpmiddleware.WidgetReason(w, code)
			platformaccess.WriteError(w, r.Context(), status, code, 0)
		}
		temporary := func(code string) {
			httpmiddleware.WidgetReason(w, code)
			platformaccess.WriteError(w, r.Context(), http.StatusServiceUnavailable, code, 2)
		}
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
			httpmiddleware.WidgetReason(w, "activation_policy_lookup")
			fail(http.StatusServiceUnavailable, "unavailable")
			return
		}
		// Older packages omit the episode. New forms echo the scope of their GET
		// so consent cannot cross a reinstall or a concurrent OAuth callback.
		episode := fmt.Sprintf("%s.%d.%d", scope.Installation, scope.Generation, scope.AuthorizationSequence)
		managed := scope.Product == "rkrs_compact_fields" || scope.Product == "rkrs_client_avatar" || scope.Product == "rkrs_dynamic_fields"
		changedScope := managed && (scope.Generation != 1 || scope.AuthorizationSequence != 1)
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
		// A legacy POST carries no form identifier. After a scope change,
		// require a successful read by the same employee in this revision.
		if changedScope && r.Method == http.MethodPost && input.Episode == "" {
			seen, readErr := store.HasActivationRead(r.Context(), request.Scope, principal.UserID)
			if readErr != nil {
				httpmiddleware.WidgetReason(w, "activation_read_lookup")
				temporary("unavailable")
				return
			}
			if !seen {
				fail(http.StatusConflict, "activation_changed")
				return
			}
		}
		var result wire.ActivationResult
		if r.Method == http.MethodGet {
			result, err = checks.status(r.Context(), client, request)
		} else {
			result, err = client.Apply(r.Context(), request)
		}
		if errors.Is(err, corelifecycle.ErrWidgetBlocked) {
			fail(http.StatusForbidden, "permission_denied")
			return
		}
		if errors.Is(err, corelifecycle.ErrActivationUnavailable) {
			if r.Method == http.MethodPost && input.Episode != "" {
				fail(http.StatusConflict, "activation_changed")
				return
			}
			// The local scope was valid, but Platform may still be applying it.
			temporary("activation_unavailable")
			return
		}
		if err != nil {
			httpmiddleware.WidgetReason(w, "platform_activation_read")
			temporary("unavailable")
			return
		}
		confirmed := func(activated bool, profile *amocrm.ActivationProfile) {
			if err := store.ConfirmActivation(r.Context(), principal.InstallationID, scope.Generation, scope.AuthorizationSequence); err != nil {
				if errors.Is(err, corelifecycle.ErrActivationUnavailable) {
					fail(http.StatusConflict, "activation_changed")
					return
				}
				httpmiddleware.WidgetReason(w, "activation_confirmation")
				temporary("unavailable")
				return
			}
			platformaccess.WriteJSON(w, http.StatusOK, activationResponse{Activated: activated, Episode: episode, Profile: profile})
		}
		if result.Activated && (r.Method == http.MethodGet || (!managed && input.Promo == "")) {
			confirmed(true, nil)
			return
		}
		var profile amocrm.ActivationProfile
		if r.Method == http.MethodGet {
			profile, err = checks.profile(r.Context(), crm, request.Scope, principal.UserID, !formName)
		} else if !result.Activated || !formName {
			profile, err = crm.WidgetActivationProfile(r.Context(), principal.InstallationID, principal.UserID, !formName)
		}
		if err != nil {
			httpmiddleware.WidgetReason(w, profileFailure(err))
			platformaccess.WriteError(w, r.Context(), 503, "activation_profile_unavailable", 2)
			return
		}
		if r.Method == http.MethodGet {
			if changedScope {
				err = store.RememberActivationRead(r.Context(), request.Scope, principal.UserID)
				if errors.Is(err, corelifecycle.ErrActivationUnavailable) {
					fail(http.StatusConflict, "activation_changed")
					return
				}
				if err != nil {
					httpmiddleware.WidgetReason(w, "activation_read_save")
					temporary("unavailable")
					return
				}
			}
			platformaccess.WriteJSON(w, http.StatusOK, activationResponse{Activated: false, Episode: episode, Profile: &profile})
			return
		}
		if formName {
			profile.Name = input.Name
		}
		request.Contact = &wire.ActivationContact{UserID: principal.UserID, Name: profile.Name, Role: profile.Role, Email: profile.Email,
			Phone: input.Phone, Consent: input.Consent, Promo: input.Promo}
		err = store.WithCurrentAuthorization(r.Context(), request.Scope, func(ctx context.Context) error {
			var applyErr error
			result, applyErr = client.Apply(ctx, request)
			return applyErr
		})
		if errors.Is(err, corelifecycle.ErrWidgetBlocked) {
			fail(http.StatusForbidden, "permission_denied")
			return
		}
		if errors.Is(err, corelifecycle.ErrInvalidPromo) {
			fail(http.StatusUnprocessableEntity, "invalid_promo_code")
			return
		}
		if errors.Is(err, corelifecycle.ErrActivationUnavailable) {
			fail(http.StatusConflict, "activation_changed")
			return
		}
		if err != nil || !result.Activated {
			httpmiddleware.WidgetReason(w, "platform_activation_write")
			temporary("unavailable")
			return
		}
		confirmed(true, nil)
	}))
	router.Method(http.MethodGet, widgetActivationPath, handler)
	router.Method(http.MethodPost, widgetActivationPath, handler)
	router.Method(http.MethodOptions, widgetActivationPath, cors(http.NotFoundHandler()))
}

func validActivationName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= 512 &&
		strings.IndexFunc(name, unicode.IsControl) == -1
}

func profileFailure(err error) string {
	var api *amocrm.APIError
	var failure *oauth.OAuthFailure
	switch {
	case errors.Is(err, oauth.ErrRefreshOutcomeUnknown):
		return "refresh_uncertain"
	case errors.Is(err, context.DeadlineExceeded):
		return "profile_timeout"
	case errors.Is(err, context.Canceled):
		return "profile_cancelled"
	case errors.As(err, &failure):
		return "oauth_refresh_failed"
	case errors.Is(err, amocrm.ErrOverloaded):
		return "outbound_budget"
	case errors.As(err, &api) && api.StatusCode == 429:
		return "provider_rate_limited"
	case errors.Is(err, amocrm.ErrIncompleteResponse):
		return "profile_incomplete"
	default:
		return "profile_unavailable"
	}
}
