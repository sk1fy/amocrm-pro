// Package workforcecore owns Core-side delivery and the limited CRM operations
// exposed to Workforce. Only the existing worker's client holds OAuth and budgets.
package workforcecore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

type CRM interface {
	GetLeadSnapshot(context.Context, uuid.UUID, int64) (amocrm.LeadState, error)
	DistributionUser(context.Context, uuid.UUID, int64) (amocrm.DistributionUser, error)
	DistributionRole(context.Context, uuid.UUID, int64) (amocrm.DistributionRights, error)
	PrepareLeadResponsible(context.Context, uuid.UUID) (amocrm.LeadResponsibleMutation, error)
	DoJSON(context.Context, uuid.UUID, string, string, any, any) error
}

type Adapter struct {
	pool      *pgxpool.Pool
	crm       CRM
	authorize func(context.Context, api.WorkforceScope) error
}

var _ CRM = (*amocrm.Client)(nil)
var _ api.WorkforceSource = (*Adapter)(nil)

func New(pool *pgxpool.Pool, crm CRM, authorize func(context.Context, api.WorkforceScope) error) *Adapter {
	return &Adapter{pool: pool, crm: crm, authorize: authorize}
}

func (a *Adapter) check(ctx context.Context, s api.WorkforceScope) (string, error) {
	if s.Product != api.DistributionProduct || s.OwnerID == uuid.Nil || s.InstallationID == uuid.Nil || s.IntegrationID == uuid.Nil ||
		s.AccountID <= 0 || s.AuthorizationSequence <= 0 || s.Generation <= 0 || a.authorize == nil {
		return "", api.ErrWorkforceDenied
	}
	var mode string
	err := a.pool.QueryRow(ctx, `SELECT w.mode FROM workforce_owners w
 JOIN installations i ON i.id=w.installation_id AND i.status='active'
 JOIN integrations p ON p.id=w.integration_id AND p.status='active'
 WHERE w.owner_id=$1 AND w.installation_id=$2 AND w.integration_id=$3
 AND w.account_id=$4 AND w.generation=$5 AND w.authorization_sequence=$6`,
		s.OwnerID, s.InstallationID, s.IntegrationID, s.AccountID, s.Generation, s.AuthorizationSequence).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", api.ErrWorkforceDenied
	}
	if err != nil {
		return "", err
	}
	return mode, a.authorize(ctx, s)
}

func (a *Adapter) Observe(ctx context.Context, s api.WorkforceScope, leadID int64) (api.WorkforceLead, error) {
	var result api.WorkforceLead
	if leadID <= 0 {
		return result, api.ErrWorkforceInvalid
	}
	if _, err := a.check(ctx, s); err != nil {
		return result, err
	}
	lead, err := a.crm.GetLeadSnapshot(ctx, s.InstallationID, leadID)
	if errors.Is(err, amocrm.ErrLeadAbsent) || errors.Is(err, amocrm.ErrLeadDeleted) {
		return api.WorkforceLead{ID: leadID, Absent: true}, nil
	}
	if err != nil {
		return result, err
	}
	if lead.ID != leadID || lead.PipelineID <= 0 || lead.StatusID <= 0 || lead.ResponsibleUserID <= 0 || lead.UpdatedAt <= 0 {
		return result, amocrm.ErrIncompleteResponse
	}
	return api.WorkforceLead{ID: lead.ID, PipelineID: lead.PipelineID, StatusID: lead.StatusID, ResponsibleUserID: lead.ResponsibleUserID, UpdatedAt: lead.UpdatedAt}, nil
}

type stagePage struct {
	Embedded struct {
		Leads []amocrm.LeadState `json:"leads"`
	} `json:"_embedded"`
	Links map[string]json.RawMessage `json:"_links"`
	empty bool
}

func (p *stagePage) NoContent() { p.empty = true }

// StageLoad includes existing and manually assigned leads. The API's next link
// is a continuation flag only. An incomplete scan cannot lower anyone's load.
func (a *Adapter) StageLoad(ctx context.Context, s api.WorkforceScope, pipelineID, statusID int64) (map[int64]int, error) {
	if pipelineID <= 0 || statusID <= 0 {
		return nil, api.ErrWorkforceInvalid
	}
	q := url.Values{
		"filter[statuses][0][pipeline_id]": {strconv.FormatInt(pipelineID, 10)},
		"filter[statuses][0][status_id]":   {strconv.FormatInt(statusID, 10)},
		"limit":                            {"250"}, "order[id]": {"asc"},
	}
	counts := map[int64]int{}
	var last int64
	for page := 1; page <= 20; page++ {
		if _, err := a.check(ctx, s); err != nil {
			return nil, err
		}
		q.Set("page", strconv.Itoa(page))
		var p stagePage
		if err := a.crm.DoJSON(ctx, s.InstallationID, http.MethodGet, "/api/v4/leads?"+q.Encode(), nil, &p); err != nil {
			return nil, err
		}
		if p.empty && page == 1 {
			return counts, nil
		}
		if p.Embedded.Leads == nil || p.Links == nil || len(p.Embedded.Leads) > 250 || (page > 1 && len(p.Embedded.Leads) == 0) {
			return nil, amocrm.ErrIncompleteResponse
		}
		for _, lead := range p.Embedded.Leads {
			if lead.ID <= last || lead.PipelineID != pipelineID || lead.StatusID != statusID || lead.ResponsibleUserID <= 0 {
				return nil, amocrm.ErrIncompleteResponse
			}
			counts[lead.ResponsibleUserID]++
			last = lead.ID
		}
		next, ok := p.Links["next"]
		if !ok || string(next) == "null" {
			return counts, nil
		}
		var link struct {
			Href string `json:"href"`
		}
		if len(p.Embedded.Leads) == 0 || json.Unmarshal(next, &link) != nil || link.Href == "" {
			return nil, amocrm.ErrIncompleteResponse
		}
	}
	return nil, amocrm.ErrIncompleteResponse
}
