// Package workforcebridge owns Core authorization and browser admission.
// Workforce never receives Core credentials, a Core pool, or browser tokens.
package workforcebridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/crmreferences"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/platformaccess"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/services"
	"github.com/sk1fy/amocrm-pro/internal/widgetauth"
)

type License struct {
	origin string
	signer *platformaccess.Signer
	client *http.Client
}

func NewLicense(origin string, signer *platformaccess.Signer) (*License, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" || signer == nil {
		return nil, errors.New("Workforce requires HTTPS Platform access origin and Core signer")
	}
	return &License{"https://" + u.Host, signer, &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (l *License) Check(ctx context.Context, scope platformaccess.Scope) error {
	if l == nil || l.signer == nil || l.client == nil {
		return errors.New("Workforce license verification unavailable")
	}
	proof, err := l.signer.Issue(scope, time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.origin+"/v1/access/"+scope.Account+"/"+scope.Product, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+proof.Proof)
	res, err := l.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == 403 || res.StatusCode == 404 {
		return api.ErrWorkforceDenied
	}
	if res.StatusCode != 200 {
		return errors.New("Platform access unavailable")
	}
	var result struct {
		Active bool      `json:"active"`
		Until  time.Time `json:"valid_until"`
	}
	const maxBytes = 16384
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxBytes || json.Unmarshal(body, &result) != nil {
		return errors.New("invalid Workforce license response")
	}
	if !result.Active || !result.Until.After(time.Now()) {
		return api.ErrWorkforceDenied
	}
	return nil
}

type reader interface {
	CRMUsers(context.Context, uuid.UUID) ([]amocrm.CRMUser, error)
	CRMReferencePipelines(context.Context, uuid.UUID, int64) ([]crmreferences.Pipeline, error)
	DistributionAccountTimezone(context.Context, uuid.UUID, int64) (string, error)
}
type Gateway struct {
	api.WorkforceSource
	pool      *pgxpool.Pool
	lifecycle *corelifecycle.Store
	crm       reader
	license   *License
}

func NewGateway(pool *pgxpool.Pool, crm reader, license *License) *Gateway {
	return &Gateway{pool: pool, lifecycle: corelifecycle.NewStore(pool), crm: crm, license: license}
}
func scopeFor(ctx context.Context, pool *pgxpool.Pool, lifecycle *corelifecycle.Store, p widgetauth.Principal, product string) (api.WorkforceScope, string, error) {
	var scope api.WorkforceScope
	switch product {
	case api.DistributionProduct, api.ScheduleProduct:
	default:
		return scope, "", api.ErrWorkforceDenied
	}
	proof, err := lifecycle.AccessProofScope(ctx, p)
	if errors.Is(err, corelifecycle.ErrAccessProofDenied) || errors.Is(err, corelifecycle.ErrAccessProofPolicy) {
		return scope, "", api.ErrWorkforceDenied
	}
	if err != nil {
		return scope, "", err
	}
	if product != proof.Product {
		return scope, "", api.ErrWorkforceDenied
	}
	capability := services.WorkSchedule
	if product == api.DistributionProduct {
		capability = services.WorkDistribution
	}
	scope = api.WorkforceScope{AccountID: p.AccountID, Generation: proof.Generation, AuthorizationSequence: proof.AuthorizationSequence, InstallationID: p.InstallationID, IntegrationID: p.IntegrationID, Product: product}
	var mode string
	err = pool.QueryRow(ctx, `SELECT coalesce(o.owner_id,$7::uuid),coalesce(o.mode,'off') FROM integration_services g
 JOIN integrations i ON i.id=g.integration_id AND i.status='active'
 LEFT JOIN workforce_owners o ON o.account_id=$1 AND o.installation_id=$2 AND o.integration_id=$3 AND o.generation=$4 AND o.authorization_sequence=$5 AND $6='workforce-distribution'
 WHERE g.integration_id=$3 AND g.service_code=$6 AND g.enabled AND widget_work_enabled($2,$3)`,
		scope.AccountID, scope.InstallationID, scope.IntegrationID, scope.Generation, scope.AuthorizationSequence, capability, uuid.Nil).Scan(&scope.OwnerID, &mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return scope, "", api.ErrWorkforceDenied
	}
	return scope, mode, err
}
func (g *Gateway) validate(ctx context.Context, s api.WorkforceScope) (string, error) {
	actual, mode, err := scopeFor(ctx, g.pool, g.lifecycle, widgetauth.Principal{AccountID: s.AccountID, IntegrationID: s.IntegrationID, InstallationID: s.InstallationID}, s.Product)
	if err != nil {
		return "", err
	}
	if s != actual {
		return "", api.ErrWorkforceDenied
	}
	return mode, g.license.Check(ctx, platformaccess.Scope{Product: s.Product, Account: strconv.FormatInt(s.AccountID, 10), Installation: s.InstallationID, Integration: s.IntegrationID, Generation: s.Generation, AuthorizationSequence: s.AuthorizationSequence})
}
func (g *Gateway) Check(ctx context.Context, s api.WorkforceScope) error {
	_, err := g.validate(ctx, s)
	return err
}
func (g *Gateway) Directory(ctx context.Context, a api.WorkforceActor) (api.WorkforceReferences, error) {
	s := a.Scope
	tag, err := g.pool.Exec(ctx, `DELETE FROM workforce_grants WHERE id=$1 AND account_id=$2 AND installation_id=$3 AND integration_id=$4 AND generation=$5 AND authorization_sequence=$6
 AND user_id=$7 AND action=$8 AND owner_id=$9 AND product_code=$10 AND expires_at>clock_timestamp()`,
		a.Ticket, s.AccountID, s.InstallationID, s.IntegrationID, s.Generation, s.AuthorizationSequence, a.UserID, a.Action, s.OwnerID, s.Product)
	if err != nil {
		return api.WorkforceReferences{}, err
	}
	if tag.RowsAffected() != 1 {
		return api.WorkforceReferences{}, api.ErrWorkforceDenied
	}
	return g.references(ctx, s, a.Action == "config" || a.Action == "pipelines" || a.Action == "references")
}
func (g *Gateway) Refresh(ctx context.Context, s api.WorkforceScope) (api.WorkforceReferences, error) {
	if s.OwnerID == uuid.Nil || s.Product != api.DistributionProduct {
		return api.WorkforceReferences{}, api.ErrWorkforceDenied
	}
	return g.references(ctx, s, false)
}
func (g *Gateway) references(ctx context.Context, s api.WorkforceScope, routes bool) (api.WorkforceReferences, error) {
	var ref api.WorkforceReferences
	mode, err := g.validate(ctx, s)
	if err != nil {
		return ref, err
	}
	ref.Mode = mode
	ref.Timezone, err = g.crm.DistributionAccountTimezone(ctx, s.InstallationID, s.AccountID)
	if err != nil {
		return ref, err
	}
	users, err := g.crm.CRMUsers(ctx, s.InstallationID)
	if err != nil {
		return ref, err
	}
	ref.Users = []api.WorkforceUser{}
	for _, u := range users {
		if u.Rights.IsActive == nil || !*u.Rights.IsActive || u.Rights.IsFree {
			continue
		}
		user := api.WorkforceUser{ID: u.ID, Name: u.Name, Role: "employee"}
		if u.Rights.IsAdmin {
			user.Role = "admin"
		}
		if u.Rights.GroupID != nil {
			user.GroupID = *u.Rights.GroupID
		}
		ref.Users = append(ref.Users, user)
	}
	if routes && s.Product == api.DistributionProduct {
		pipelines, err := g.crm.CRMReferencePipelines(ctx, s.InstallationID, s.AccountID)
		if err != nil {
			return ref, err
		}
		ref.Pipelines = []api.WorkforcePipeline{}
		for _, p := range pipelines {
			if p.Archived {
				continue
			}
			pid, err := strconv.ParseInt(p.ID, 10, 64)
			if err != nil || pid <= 0 {
				return ref, amocrm.ErrIncompleteResponse
			}
			pipeline := api.WorkforcePipeline{ID: pid, Name: p.Name, Stages: []api.WorkforceStage{}}
			seen := map[int64]bool{}
			for _, st := range p.Statuses {
				id, e := strconv.ParseInt(st.ID, 10, 64)
				if e != nil || id <= 0 || seen[id] {
					return ref, amocrm.ErrIncompleteResponse
				}
				seen[id] = true
				pipeline.Stages = append(pipeline.Stages, api.WorkforceStage{ID: id, Name: st.Name})
			}
			ref.Pipelines = append(ref.Pipelines, pipeline)
		}
	}
	return ref, nil
}
