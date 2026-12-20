package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/platformaccess"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpmiddleware"
	"github.com/sk1fy/amocrm-pro/internal/widgetauth"
	"github.com/sk1fy/amocrm-pro/internal/widgetusage"
)

const widgetUsagePath = "/api/v1/widget/usage"

const maxUsageBody = 2048

type widgetUsageRequest struct {
	Episode   string    `json:"episode"`
	EventID   uuid.UUID `json:"event_id"`
	Feature   string    `json:"feature"`
	AppliedAt time.Time `json:"applied_at"`
}

func registerWidgetUsage(router chi.Router, store *widgetusage.Store,
	scopeFor func(context.Context, widgetauth.Principal) (platformaccess.Scope, error),
	activation activationApplier,
	protect func(bool, http.Handler) http.Handler, cors func(http.Handler) http.Handler,
) {
	handler := protect(true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		w.Header().Set("Cache-Control", "no-store")
		fail := func(status int, code string, retry int) { platformaccess.WriteError(w, ctx, status, code, retry) }
		if r.Method != http.MethodPost {
			fail(http.StatusMethodNotAllowed, "method_not_allowed", 0)
			return
		}
		contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if contentType != "application/json" || r.URL.RawQuery != "" {
			fail(http.StatusBadRequest, "invalid_usage_event", 0)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxUsageBody))
		if err != nil {
			fail(http.StatusBadRequest, "invalid_usage_event", 0)
			return
		}
		var input widgetUsageRequest
		if wire.Decode(raw, &input) != nil || input.EventID == uuid.Nil || input.Episode == "" || input.Feature == "" || input.AppliedAt.IsZero() {
			fail(http.StatusBadRequest, "invalid_usage_event", 0)
			return
		}
		principal, ok := widgetauth.PrincipalFromContext(ctx)
		if !ok {
			fail(http.StatusUnauthorized, "unauthenticated", 0)
			return
		}
		scope, err := scopeFor(ctx, principal)
		if errors.Is(err, corelifecycle.ErrAccessProofDenied) || errors.Is(err, corelifecycle.ErrAccessProofPolicy) {
			httpmiddleware.WidgetReason(w, "usage_scope_denied")
			fail(http.StatusForbidden, "usage_unavailable", 0)
			return
		}
		if err != nil {
			httpmiddleware.WidgetReason(w, "usage_scope_lookup")
			fail(http.StatusServiceUnavailable, "usage_unavailable", 2)
			return
		}
		if input.Episode != fmt.Sprintf("%s.%d.%d", scope.Installation, scope.Generation, scope.AuthorizationSequence) {
			fail(http.StatusConflict, "activation_changed", 0)
			return
		}
		if !wire.ValidUsageFeature(scope.Product, input.Feature) {
			httpmiddleware.WidgetReason(w, "usage_feature_denied")
			fail(http.StatusForbidden, "usage_unavailable", 0)
			return
		}
		now := time.Now().UTC()
		applied := input.AppliedAt.UTC()
		if applied.After(now) || applied.Before(now.Add(-24*time.Hour)) {
			fail(http.StatusBadRequest, "invalid_usage_event", 0)
			return
		}
		check, err := activation.Apply(ctx, wire.ActivationRequest{Scope: wire.ActivationScope{
			Installation: scope.Installation, Integration: scope.Integration, Account: principal.AccountID,
			Generation: scope.Generation, AuthorizationSequence: scope.AuthorizationSequence}})
		if errors.Is(err, corelifecycle.ErrWidgetBlocked) {
			httpmiddleware.WidgetReason(w, "usage_blocked")
			fail(http.StatusForbidden, "usage_unavailable", 0)
			return
		}
		if err != nil {
			httpmiddleware.WidgetReason(w, "usage_activation_lookup")
			fail(http.StatusServiceUnavailable, "usage_unavailable", 2)
			return
		}
		if !check.Activated {
			httpmiddleware.WidgetReason(w, "usage_activation_required")
			fail(http.StatusForbidden, "activation_required", 0)
			return
		}
		result, err := store.Record(ctx, wire.UsageEvent{
			Version: 1, EventID: input.EventID, Account: strconv.FormatInt(principal.AccountID, 10),
			Integration: principal.IntegrationID, Installation: scope.Installation, Generation: scope.Generation, AuthorizationSequence: scope.AuthorizationSequence,
			Product: scope.Product, Feature: input.Feature, AppliedAt: applied, ObservedAt: now, Source: "widget",
		})
		if errors.Is(err, widgetusage.ErrInvalid) {
			fail(http.StatusConflict, "usage_conflict", 0)
			return
		}
		if err != nil {
			httpmiddleware.WidgetReason(w, "usage_persist")
			fail(http.StatusServiceUnavailable, "usage_unavailable", 2)
			return
		}
		platformaccess.WriteJSON(w, http.StatusAccepted, result)
	}))
	router.Method(http.MethodPost, widgetUsagePath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		handler.ServeHTTP(w, r)
	}))
	preflight := cors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpmiddleware.WidgetReason(w, "preflight_method")
		w.WriteHeader(http.StatusForbidden)
	}))
	router.Method(http.MethodOptions, widgetUsagePath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin, Access-Control-Request-Method, Access-Control-Request-Headers")
		if methods := r.Header.Values("Access-Control-Request-Method"); len(methods) != 1 || methods[0] != http.MethodPost {
			httpmiddleware.WidgetReason(w, "preflight_method")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		preflight.ServeHTTP(w, r)
	}))
}
