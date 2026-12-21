package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/oauthcallback"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpmiddleware"
)

const (
	maxIntegrationCode = 128
	maxReturnURL       = 1024
	maxOAuthState      = 256
	maxOAuthCode       = 2048
	maxReferer         = 256
	maxClientID        = 64
)

type oauthFlow interface {
	Start(context.Context, string, string) (string, error)
	Callback(context.Context, string, string, string) (InstallationResult, error)
	installCallback(context.Context, string, string, string, bool) (InstallationResult, error)
}

type Handler struct {
	flow                 oauthFlow
	consume              func(context.Context, string)
	logger               *slog.Logger
	startReauthorization func(context.Context, uuid.UUID, int64) (string, error)
}

func NewHandler(service *Service, logger *slog.Logger) *Handler {
	return &Handler{
		flow:                 service,
		startReauthorization: service.StartReauthorization,
		consume: func(ctx context.Context, state string) {
			_, _ = service.store.ConsumeState(ctx, strings.TrimSpace(state))
		},
		logger: logger,
	}
}

func (h *Handler) Start(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("integration_code")
	returnURL := r.URL.Query().Get("return_url")
	if len(code) > maxIntegrationCode || len(returnURL) > maxReturnURL {
		writeOAuthError(w, r, http.StatusBadRequest, oauthErrorFields{Code: "invalid_argument", Message: "cannot start authorization"})
		return
	}
	var authorizeURL string
	var err error
	if r.URL.Query().Has("installation_id") || r.URL.Query().Has("lifecycle_sequence") {
		start := r.URL.Query()
		installation, idErr := uuid.Parse(start.Get("installation_id"))
		sequence, sequenceErr := strconv.ParseInt(start.Get("lifecycle_sequence"), 10, 64)
		if idErr != nil || installation == uuid.Nil || sequenceErr != nil || sequence < 0 ||
			len(start) != 2 || len(start["installation_id"]) != 1 || len(start["lifecycle_sequence"]) != 1 ||
			h.startReauthorization == nil {
			writeOAuthError(w, r, http.StatusBadRequest, oauthErrorFields{Code: "invalid_argument", Message: "cannot start authorization"})
			return
		}
		authorizeURL, err = h.startReauthorization(r.Context(), installation, sequence)
	} else {
		authorizeURL, err = h.flow.Start(r.Context(), code, returnURL)
	}
	if err != nil {
		if !errors.Is(err, ErrIntegrationNotFound) && !errors.Is(err, ErrInvalidState) {
			h.logger.Error("start OAuth", "category", "start_failed", "request_id", httpmiddleware.RequestIDFromContext(r.Context()))
		}
		writeOAuthError(w, r, http.StatusBadRequest, oauthErrorFields{Code: "invalid_argument", Message: "cannot start authorization", Category: "invalid_request"})
		return
	}
	http.Redirect(w, r, authorizeURL, http.StatusFound)
}

func (h *Handler) Callback(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	state := query.Get("state")
	code := query.Get("code")
	referer := query.Get("referer")
	denied := query.Get("error")
	clientID := query.Get("client_id")
	if len(state) > maxOAuthState || len(clientID) > maxClientID {
		writeOAuthError(w, r, http.StatusBadRequest, oauthErrorFields{Code: "invalid_argument", Message: "authorization failed"})
		return
	}
	if denied != "" {
		h.consume(r.Context(), state)
		writeOAuthError(w, r, http.StatusBadRequest, oauthErrorFields{Code: "invalid_argument", Message: "authorization failed", Category: "user_denied"})
		return
	}
	if len(code) > maxOAuthCode || len(referer) > maxReferer {
		writeOAuthError(w, r, http.StatusBadRequest, oauthErrorFields{Code: "invalid_argument", Message: "authorization failed"})
		return
	}
	var result InstallationResult
	var err error
	if len(query["state"]) > 1 {
		err = ErrInvalidState
	} else if kind := oauthcallback.Classify(query); kind != oauthcallback.KindState {
		result, err = h.flow.installCallback(r.Context(), clientID, code, referer, kind == oauthcallback.KindPrivate)
	} else {
		result, err = h.flow.Callback(r.Context(), state, code, referer)
	}
	if err != nil {
		status := http.StatusBadGateway
		code := "unavailable"
		retryable := callbackOutcomeOf(err) == callbackRepeatable
		if errors.Is(err, ErrInvalidState) {
			status = http.StatusBadRequest
			code = "invalid_argument"
			retryable = false
		}
		message := "authorization failed"
		if !retryable {
			message = "authorization failed; restart authorization"
		}
		if errors.Is(err, ErrProductArchived) {
			writeOAuthError(w, r, http.StatusForbidden, oauthErrorFields{Code: "widget_archived", Message: "Виджет в архиве. Новые установки закрыты.", Category: "widget_archived"})
			return
		}
		if retryable && errors.Is(err, errInstallCapacity) {
			status, code = http.StatusTooManyRequests, "rate_limited"
			w.Header().Set("Retry-After", "1")
		}
		category := callbackCategory(err)
		providerStatus := callbackProviderStatus(err)
		logger := h.logger
		if providerStatus != 0 {
			logger = logger.With("provider_status", providerStatus)
		}
		logger.Error("complete OAuth", "category", category, "request_id", httpmiddleware.RequestIDFromContext(r.Context()))
		writeOAuthError(w, r, status, oauthErrorFields{Code: code, Message: message, Retryable: retryable, Category: category, providerStatus: providerStatus, cause: err})
		return
	}
	if result.browserReturnURL != "" {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if isBrowserNavigation(r) {
			http.Redirect(w, r, result.browserReturnURL, http.StatusSeeOther)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(result)
}

func isBrowserNavigation(r *http.Request) bool {
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode == "navigate"
	}
	qualities := make(map[string]float64)
	for item := range strings.SplitSeq(strings.Join(r.Header.Values("Accept"), ","), ",") {
		mediaType, params, err := mime.ParseMediaType(item)
		if err != nil {
			continue
		}
		quality := 1.0
		if raw, ok := params["q"]; ok {
			quality, err = strconv.ParseFloat(raw, 64)
			if err != nil || !(quality >= 0 && quality <= 1) {
				continue
			}
		}
		delete(params, "q")
		if len(params) != 0 {
			if mediaType != "text/html" || len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8") {
				continue
			}
			mediaType = "text/html;charset=utf-8"
		}
		switch mediaType {
		case "text/html", "text/html;charset=utf-8", "application/json", "application/*", "*/*":
			qualities[mediaType] = max(qualities[mediaType], quality)
		}
	}
	htmlQuality, hasCharset := qualities["text/html;charset=utf-8"]
	if !hasCharset {
		htmlQuality = qualities["text/html"]
	}
	for _, mediaType := range []string{"application/json", "application/*", "*/*"} {
		if jsonQuality, ok := qualities[mediaType]; ok {
			return htmlQuality > jsonQuality
		}
	}
	return htmlQuality > 0
}

type oauthErrorBody struct {
	Error oauthErrorFields `json:"error"`
}

type oauthErrorFields struct {
	providerStatus int
	cause          error
	Code           string `json:"code"`
	Message        string `json:"message"`
	RequestID      string `json:"request_id"`
	Retryable      bool   `json:"retryable"`
	Category       string `json:"category,omitempty"`
}

// RateLimited handles requests rejected before OAuth state is consumed.
func RateLimited(w http.ResponseWriter, r *http.Request) {
	writeOAuthError(w, r, http.StatusTooManyRequests, oauthErrorFields{Code: "rate_limited", Message: "rate limited", Retryable: true})
}

func writeOAuthError(w http.ResponseWriter, r *http.Request, status int, failure oauthErrorFields) {
	failure.RequestID = w.Header().Get("X-Request-ID")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if isBrowserNavigation(r) {
		writeErrorPage(w, status, failure)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(oauthErrorBody{Error: failure})
}

func callbackProviderStatus(err error) int {
	var api *amocrm.APIError
	if errors.As(err, &api) {
		return api.StatusCode
	}
	var remote *serviceapi.Error
	if errors.As(err, &remote) {
		return remote.ProviderStatus
	}
	return 0
}

func callbackCategory(err error) string {
	switch {
	case errors.Is(err, ErrInvalidState):
		return "invalid_state"
	case errors.Is(err, errInstallCapacity):
		return "rate_limited"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	switch callbackStage(err) {
	case "exchange":
		var apiErr *amocrm.APIError
		if errors.As(err, &apiErr) {
			if apiErr.Category == amocrm.OAuthCategoryInvalidGrant {
				return "oauth_code_expired_or_used"
			}
			if apiErr.Category == amocrm.OAuthCategoryRateLimited {
				return "provider_rate_limited"
			}
		}
		return "provider_exchange_unavailable"
	case "account":
		return "provider_account_unavailable"
	case "save":
		return "storage_unavailable"
	}
	return "callback_unavailable"
}
