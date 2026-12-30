package workforcebridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/apicontract"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/platformaccess"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/widgetauth"
)

const Prefix = apicontract.WorkforcePrefix

type grantFunc func(context.Context, widgetauth.Principal, string, string) (api.WorkforceActor, error)
type handler struct {
	service api.Workforce
	grant   grantFunc
}

func Register(router chi.Router, pool *pgxpool.Pool, service api.Workforce, protect func(bool, http.Handler) http.Handler, cors func(http.Handler) http.Handler) {
	lifecycle := corelifecycle.NewStore(pool)
	h := handler{service: service, grant: func(ctx context.Context, p widgetauth.Principal, product, action string) (api.WorkforceActor, error) {
		scope, _, err := scopeFor(ctx, pool, lifecycle, p, product)
		if err != nil {
			return api.WorkforceActor{}, err
		}
		// Reject disposable tokens minted before this installation authorization.
		current, err := lifecycle.AccountLicenseScope(ctx, p, time.Now())
		if err != nil {
			return api.WorkforceActor{}, err
		}
		if current.Generation != scope.Generation || current.AuthorizationSequence != scope.AuthorizationSequence {
			return api.WorkforceActor{}, api.ErrWorkforceDenied
		}
		actor := api.WorkforceActor{Scope: scope, Ticket: uuid.New(), UserID: p.UserID, Action: action}
		_, err = pool.Exec(ctx, `WITH cleanup AS (DELETE FROM workforce_grants WHERE id IN (SELECT id FROM workforce_grants WHERE expires_at<now() LIMIT 64))
 INSERT INTO workforce_grants(id,account_id,installation_id,integration_id,generation,authorization_sequence,user_id,action,owner_id,product_code,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,now()+interval '15 seconds')`, actor.Ticket, p.AccountID, p.InstallationID, p.IntegrationID, scope.Generation, scope.AuthorizationSequence, p.UserID, action, scope.OwnerID, scope.Product)
		return actor, err
	}}
	h.routes(router, protect, cors)
}
func (h handler) routes(r chi.Router, protect func(bool, http.Handler) http.Handler, cors func(http.Handler) http.Handler) {
	products := map[string]string{"schedule": api.ScheduleProduct, "distribution": api.DistributionProduct}
	for _, route := range apicontract.WorkforceRoutes() {
		kind, action, _ := strings.Cut(strings.TrimPrefix(route.Path, Prefix), "/")
		product := products[kind]
		r.Method(route.Method, route.Path, protect(true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.serve(w, r, product, action) })))
		r.Method("OPTIONS", route.Path, cors(http.NotFoundHandler()))
	}
}
func (h handler) serve(w http.ResponseWriter, r *http.Request, product, action string) {
	w.Header().Set("Cache-Control", "no-store")
	p, ok := widgetauth.PrincipalFromContext(r.Context())
	if !ok || p.UserID <= 0 {
		http.Error(w, "unauthenticated", 401)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	var c api.WorkforceCommand
	if r.Method == "POST" {
		id, err := uuid.Parse(r.Header.Get("Idempotency-Key"))
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, (1<<20)+256))
		dec.DisallowUnknownFields()
		c.Version = -1
		if err != nil || len(r.Header.Values("Idempotency-Key")) != 1 || id == uuid.Nil || dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF || c.Version < 0 || len(c.Config) == 0 {
			platformaccess.WriteError(w, ctx, 400, "invalid_argument", 0)
			return
		}
		c.ID = id
		c.Action = action
	}
	a, err := h.grant(ctx, p, product, action)
	if err != nil {
		writeFailure(ctx, w, err)
		return
	}
	var data any
	switch action {
	case "bootstrap":
		data, err = h.service.Bootstrap(ctx, a)
	case "users", "pipelines", "references":
		var refs api.WorkforceReferences
		refs, err = h.service.References(ctx, a)
		switch action {
		case "users":
			data = map[string]any{"users": refs.Users}
		case "pipelines":
			data = map[string]any{"pipelines": refs.Pipelines}
		default:
			data = refs
		}
	default:
		c.Actor = a
		var v int64
		v, err = h.service.Save(ctx, c)
		data = map[string]int64{"version": v}
	}
	if err != nil {
		writeFailure(ctx, w, err)
		return
	}
	platformaccess.WriteJSON(w, 200, data)
}
func writeFailure(ctx context.Context, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, api.ErrWorkforceDenied) || api.ErrorCode(err) == api.PermissionDenied:
		platformaccess.WriteError(w, ctx, 403, "permission_denied", 0)
	case errors.Is(err, api.ErrWorkforceInvalid) || api.ErrorCode(err) == api.InvalidArgument:
		platformaccess.WriteError(w, ctx, 422, "invalid_argument", 0)
	case errors.Is(err, api.ErrWorkforceConflict) || api.ErrorCode(err) == api.Conflict:
		platformaccess.WriteError(w, ctx, 409, "conflict", 0)
	default:
		platformaccess.WriteError(w, ctx, 503, "workforce_unavailable", 1)
	}
}
