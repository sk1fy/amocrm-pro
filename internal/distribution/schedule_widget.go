package distribution

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/companyentry"
	"github.com/sk1fy/amocrm-pro/internal/widgetauth"
)

type CompanyStatusReader interface {
	Status(context.Context, string) (companyentry.Status, error)
}

func (h *Handler) registerSchedule(router chi.Router, read, readCors, put, putCors func(http.Handler) http.Handler) {
	for _, route := range []struct{ method, path, operation string }{
		{"GET", "bootstrap", "bootstrap"},
		{"GET", "month", "month"},
		{"GET", "candidates", "candidates"},
		{"PUT", "members/{userId}", "members"},
		{"PUT", "templates/{userId}", "templates"},
		{"PUT", "exceptions", "exceptions"},
	} {
		protect, cors := read, readCors
		if route.method == "PUT" {
			protect, cors = put, putCors
		}
		path := "/api/v1/widget/schedule/" + route.path
		router.Method(route.method, path, widgetAPIResponse(protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.schedule(w, r, route.operation)
		}))))
		router.Method("OPTIONS", path, widgetAPIResponse(cors(http.NotFoundHandler())))
	}
}

// The public caller can supply only the operation arguments. Scope and actor
// come from Core; TeamOS resolves the actor's current employee identity.
type widgetSubject struct {
	CompanyID      uuid.UUID `json:"companyId"`
	InstallationID uuid.UUID `json:"installationId"`
	IntegrationID  uuid.UUID `json:"integrationId"`
	AccountID      int64     `json:"accountId,string"`
	UserID         int64     `json:"userId,string"`
	Expires        time.Time `json:"principalExpiresAt"`
	CRMAdmin       bool      `json:"crmAdmin"`
}

func signedSubject(p widgetauth.Principal, company uuid.UUID, admin bool) widgetSubject {
	expires := p.TokenExpiresAt
	if maximum := time.Now().Add(15 * time.Minute); expires.After(maximum) {
		expires = maximum
	}
	return widgetSubject{CompanyID: company, InstallationID: p.InstallationID, IntegrationID: p.IntegrationID, AccountID: p.AccountID, UserID: p.UserID, Expires: expires, CRMAdmin: admin}
}

type scheduleCall struct {
	widgetSubject
	ID       *uuid.UUID      `json:"id,omitempty"`
	Timezone string          `json:"timezone,omitempty"`
	Month    string          `json:"month,omitempty"`
	Limit    int             `json:"limit,omitempty"`
	Offset   int             `json:"offset,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}

var errInvalidArguments = errors.New("invalid widget arguments")

func widgetQuery(r *http.Request, keys ...string) (url.Values, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, errInvalidArguments
	}
	for key, v := range values {
		if !slices.Contains(keys, key) || len(v) != 1 || v[0] == "" {
			return nil, errInvalidArguments
		}
	}
	if r.Method == http.MethodGet && (r.ContentLength != 0 || len(r.TransferEncoding) > 0) {
		return nil, errInvalidArguments
	}
	return values, nil
}

func queryNumber(q url.Values, key string, def, min, max int) (int, error) {
	if !q.Has(key) {
		return def, nil
	}
	v, e := strconv.Atoi(q.Get(key))
	if e != nil || v < min || v > max || strconv.Itoa(v) != q.Get(key) {
		return 0, errInvalidArguments
	}
	return v, nil
}

func parseScheduleCall(w http.ResponseWriter, r *http.Request, op string) (out scheduleCall, err error) {
	switch op {
	case "month":
		q, e := widgetQuery(r, "month")
		if e != nil {
			return out, e
		}
		out.Month = q.Get("month")
		_, e = time.Parse("2006-01", out.Month)
		return out, e
	case "candidates":
		q, e := widgetQuery(r, "limit", "offset")
		if e != nil {
			return out, e
		}
		out.Limit, e = queryNumber(q, "limit", 50, 1, 100)
		if e != nil {
			return out, e
		}
		out.Offset, e = queryNumber(q, "offset", 0, 0, math.MaxInt32)
		return out, e
	}
	if _, e := widgetQuery(r); e != nil {
		return out, e
	}
	if op == "bootstrap" {
		return out, nil
	}
	if op == "members" || op == "templates" {
		id, e := uuid.Parse(chi.URLParam(r, "userId"))
		if e != nil || id == uuid.Nil {
			return out, errInvalidArguments
		}
		out.ID = &id
	}
	// The private handler checks the public payload's exact schema and all
	// affected employees before performing the atomic write.
	if r.Body == nil {
		return out, errInvalidArguments
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBody))
	if d.Decode(&out.Payload) != nil || d.Decode(new(any)) != io.EOF || len(out.Payload) == 0 {
		return out, errInvalidArguments
	}
	if op == "exceptions" && out.Payload[0] != '[' || op != "exceptions" && out.Payload[0] != '{' {
		return out, errInvalidArguments
	}
	return out, nil
}

func (s *Store) requireSchedule(ctx context.Context, p widgetauth.Principal) error {
	var enabled bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM installations i JOIN integrations n ON n.id=i.integration_id
		WHERE i.id=$1 AND n.id=$2 AND i.account_id=$3 AND n.code='rkrs_work_schedule'
		  AND i.status='active' AND n.status='active' AND widget_work_enabled(i.id,n.id))`, p.InstallationID, p.IntegrationID, p.AccountID).Scan(&enabled)
	if err == nil && !enabled {
		return ErrDenied
	}
	return err
}

// TeamOS is authoritative even on first use before an admin opens company/status.
// A disagreement with Core's previously confirmed association fails closed.
func (h *Handler) confirmedCompany(ctx context.Context, account int64) (uuid.UUID, error) {
	if h.CompanyStatus == nil {
		return uuid.Nil, ErrUnavailable
	}
	status, e := h.CompanyStatus.Status(ctx, strconv.FormatInt(account, 10))
	if e != nil {
		return uuid.Nil, ErrUnavailable
	}
	var previous uuid.UUID
	e = h.Store.pool.QueryRow(ctx, `SELECT company_id FROM teamos_account_companies WHERE account_id=$1`, account).Scan(&previous)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		return uuid.Nil, e
	}
	switch status.State {
	case "blocked":
		return uuid.Nil, ErrConflict
	case "absent":
		if previous != uuid.Nil {
			return uuid.Nil, ErrConflict
		}
		return uuid.Nil, ErrNotFound
	case "present":
		if status.CompanyID == uuid.Nil {
			return uuid.Nil, ErrUnavailable
		}
		if previous != uuid.Nil && previous != status.CompanyID {
			return uuid.Nil, ErrConflict
		}
		return status.CompanyID, nil
	default:
		return uuid.Nil, ErrUnavailable
	}
}

func (h *Handler) currentCRMAdmin(ctx context.Context, p widgetauth.Principal) (bool, error) {
	if !time.Now().Before(p.TokenExpiresAt) {
		return false, widgetauth.ErrInvalidToken
	}
	user, e := h.CRM.DistributionUser(ctx, p.InstallationID, p.UserID)
	if e != nil || user.ID != p.UserID || user.Rights.IsActive == nil {
		return false, ErrUnavailable
	}
	if !*user.Rights.IsActive || user.Rights.IsFree {
		return false, ErrDenied
	}
	return user.Rights.IsAdmin, nil
}

func (h *Handler) schedule(w http.ResponseWriter, r *http.Request, op string) {
	ctx := r.Context()
	p, ok := widgetauth.PrincipalFromContext(ctx)
	if !ok {
		fail(w, 401, "unauthenticated")
		return
	}
	args, e := parseScheduleCall(w, r, op)
	if e != nil {
		fail(w, 400, "validation_failed")
		return
	}
	if e = h.Store.requireSchedule(ctx, p); e != nil {
		h.resultError(w, e)
		return
	}
	admin, e := h.currentCRMAdmin(ctx, p)
	if e != nil {
		h.resultError(w, e)
		return
	}
	requiresManager := op != "month" && op != "bootstrap"
	if requiresManager && !admin {
		h.resultError(w, ErrDenied)
		return
	}
	company, e := h.confirmedCompany(ctx, p.AccountID)
	if op == "bootstrap" && (errors.Is(e, ErrNotFound) || errors.Is(e, ErrConflict)) {
		state := "not_connected"
		if errors.Is(e, ErrConflict) {
			state = "ambiguous"
		}
		write(w, 200, map[string]any{"state": state, "canRead": false, "canManage": false})
		return
	}
	if e != nil {
		h.resultError(w, e)
		return
	}
	if op == "bootstrap" {
		args.Timezone, _ = h.CRM.DistributionAccountTimezone(ctx, p.InstallationID, p.AccountID)
	}
	args.widgetSubject = signedSubject(p, company, admin)
	b := Binding{CompanyID: company, InstallationID: p.InstallationID}
	status, body, e := h.signedWidgetCall(ctx, b, "/internal/v1/schedule/"+op, args, 16<<20)
	if r.Method == http.MethodPut && (e != nil && !errors.Is(e, errInvalidArguments) || status >= 500) {
		// The private call may have committed before its response was lost.
		fail(w, http.StatusServiceUnavailable, "outcome_unknown")
		return
	}
	if !h.widgetCallSucceeded(w, status, e) {
		return
	}
	if e = h.Store.requireSchedule(ctx, p); e == nil {
		var current bool
		current, e = h.currentCRMAdmin(ctx, p)
		if e == nil && admin && !current {
			e = ErrDenied
		}
	}
	if e != nil {
		h.widgetPostDispatchError(w, r.Method == "PUT", e)
		return
	}
	write(w, 200, body)
}

func (h *Handler) widgetCallSucceeded(w http.ResponseWriter, status int, e error) bool {
	if errors.Is(e, errInvalidArguments) {
		fail(w, 400, "validation_failed")
		return false
	}
	if e != nil {
		h.resultError(w, e)
		return false
	}
	switch status {
	case 200:
		return true
	case 400:
		fail(w, 400, "validation_failed")
	case 403:
		h.resultError(w, ErrDenied)
	case 404:
		h.resultError(w, ErrNotFound)
	case 409:
		h.resultError(w, ErrConflict)
	default:
		h.resultError(w, ErrUnavailable)
	}
	return false
}
