package workforcecore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

type attempt struct {
	state     string
	observed  api.WorkforceLead
	ack       int64
	timedOut  bool
	responded bool
}

// Reserve before the preflight GET. A second decision must not use an old GET
// obtained while the first decision's PATCH was still running. The row lock
// on the owner serializes this insert with operator cutover.
func (a *Adapter) reserve(ctx context.Context, s api.WorkforceScope, c api.WorkforceAssignment) (attempt, error) {
	var current attempt
	raw, err := json.Marshal(c)
	if err != nil {
		return current, err
	}
	_, err = a.pool.Exec(ctx, `INSERT INTO workforce_assignment_attempts
 (id,owner_id,installation_id,account_id,lead_id,command,state)
 SELECT $1,owner_id,installation_id,account_id,$3,$4,'checking' FROM workforce_owners
 WHERE owner_id=$2 AND installation_id=$5 AND integration_id=$6 AND account_id=$7
 AND generation=$8 AND authorization_sequence=$9 FOR SHARE ON CONFLICT DO NOTHING`,
		c.ID, s.OwnerID, c.Expected.ID, raw, s.InstallationID, s.IntegrationID, s.AccountID, s.Generation, s.AuthorizationSequence)
	if err != nil {
		return current, err
	}
	var match bool
	err = a.pool.QueryRow(ctx, `SELECT owner_id=$2 AND command=$3,state,coalesce(observed,'{}'::jsonb),
 coalesce(ack_updated_at,0),coalesce(dispatched_at < clock_timestamp()-interval '10 minutes',false),response_at IS NOT NULL
 FROM workforce_assignment_attempts WHERE id=$1`, c.ID, s.OwnerID, raw).
		Scan(&match, &current.state, &current.observed, &current.ack, &current.timedOut, &current.responded)
	if errors.Is(err, pgx.ErrNoRows) {
		// Another operation owns the lead, or the owner was revoked concurrently.
		// Persist this rejection too, so the same decision cannot later send.
		tag, err := a.pool.Exec(ctx, `INSERT INTO workforce_assignment_attempts
			(id,owner_id,installation_id,account_id,lead_id,command,state,resolved_at)
			VALUES ($1,$2,$3,$4,$5,$6,'rejected',clock_timestamp()) ON CONFLICT DO NOTHING`,
			c.ID, s.OwnerID, s.InstallationID, s.AccountID, c.Expected.ID, raw)
		if err != nil {
			return current, err
		}
		if tag.RowsAffected() != 1 {
			return current, api.ErrWorkforceConflict
		}
		return attempt{state: "rejected"}, nil
	}
	if err != nil {
		return current, err
	}
	if !match {
		return attempt{}, api.ErrWorkforceConflict
	}
	return current, nil
}

func (a *Adapter) Assign(ctx context.Context, s api.WorkforceScope, c api.WorkforceAssignment) (api.WorkforceAssignmentResult, error) {
	var result api.WorkforceAssignmentResult
	lead := c.Expected
	if c.ID == uuid.Nil || c.TargetUserID <= 0 || lead.ID <= 0 || lead.PipelineID <= 0 || lead.StatusID <= 0 ||
		lead.ResponsibleUserID <= 0 || lead.UpdatedAt <= 0 || lead.Absent || c.ValidUntil.IsZero() {
		return result, api.ErrWorkforceInvalid
	}
	c.ValidUntil = c.ValidUntil.UTC().Truncate(time.Microsecond)
	mode, err := a.check(ctx, s)
	if err != nil {
		return result, err
	}
	current, err := a.reserve(ctx, s, c)
	if err != nil {
		return result, err
	}
	switch current.state {
	case "unknown", "confirming":
		return a.reconcile(ctx, s, c, current)
	case "checking":
	default:
		return api.WorkforceAssignmentResult{State: current.state, Lead: current.observed}, nil
	}
	finish := func(state string, observed api.WorkforceLead) (api.WorkforceAssignmentResult, error) {
		return a.finish(ctx, c, "checking", state, observed)
	}
	if !time.Now().Before(c.ValidUntil) {
		return finish("expired", api.WorkforceLead{})
	}
	user, err := a.crm.DistributionUser(ctx, s.InstallationID, c.TargetUserID)
	if err != nil {
		return result, err
	}
	allowed, err := a.recipientAllowed(ctx, s, c, user)
	if err != nil {
		return result, err
	}
	if !allowed {
		return finish("recipient_unavailable", api.WorkforceLead{})
	}
	var sender amocrm.LeadResponsibleMutation
	if mode == "active" && lead.ResponsibleUserID != c.TargetUserID {
		sender, err = a.crm.PrepareLeadResponsible(ctx, s.InstallationID)
		if err != nil {
			return result, err
		}
	}
	fresh, err := a.Observe(ctx, s, lead.ID)
	if err != nil {
		return result, err
	}
	if fresh != lead {
		return finish("conflict", fresh)
	}
	if fresh.ResponsibleUserID == c.TargetUserID {
		return finish("already_target", fresh)
	}
	if mode == "shadow" {
		return finish("shadow", fresh)
	}

	// Only the caller winning this committed transition can reach Assign.
	// After a crash at any later point, redelivery can only request a readback.
	tag, err := a.pool.Exec(ctx, `UPDATE workforce_assignment_attempts SET state='unknown', dispatched_at=clock_timestamp()
 WHERE id=$1 AND state='checking' AND clock_timestamp()<$2`, c.ID, c.ValidUntil)
	if err != nil {
		return result, err
	}
	if tag.RowsAffected() == 0 {
		return finish("expired", fresh)
	}
	mode, err = a.check(ctx, s)
	if err != nil || mode != "active" || ctx.Err() != nil || !time.Now().Before(c.ValidUntil) {
		state := "rejected"
		if !time.Now().Before(c.ValidUntil) {
			state = "expired"
		}
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		return a.finish(record, c, "unknown", state, fresh)
	}
	response, sendErr := sender.Assign(ctx, lead.ID, c.TargetUserID)
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var dispatch *amocrm.ResponsibleDispatchError
	if errors.As(sendErr, &dispatch) && !dispatch.Dispatched {
		return a.finish(record, c, "unknown", "rejected", fresh)
	}
	current = attempt{state: "unknown", responded: true}
	if sendErr == nil && response.Accepted && response.UpdatedAt > 0 {
		current.ack = response.UpdatedAt
		current.state = "confirming"
	}
	tag, err = a.pool.Exec(record, `UPDATE workforce_assignment_attempts SET state=$2,ack_updated_at=NULLIF($3::bigint,0),
 response_at=clock_timestamp() WHERE id=$1 AND state='unknown' AND response_at IS NULL`, c.ID, current.state, current.ack)
	if err != nil {
		return result, err
	}
	if tag.RowsAffected() != 1 {
		return result, api.ErrWorkforceConflict
	}
	return a.reconcile(ctx, s, c, current)
}

// Evaluate the recipient's access as the prospective responsible user. A
// subscription alone does not grant the edit right required to work a lead.
func (a *Adapter) recipientAllowed(ctx context.Context, s api.WorkforceScope, c api.WorkforceAssignment, user amocrm.CRMUser) (bool, error) {
	r := user.Rights
	if user.ID != c.TargetUserID || r.IsActive == nil || !*r.IsActive || r.IsFree {
		return false, nil
	}
	if r.IsAdmin {
		return true, nil
	}
	if r.RoleID != nil && *r.RoleID > 0 {
		role, err := a.crm.DistributionRole(ctx, s.InstallationID, *r.RoleID)
		if err != nil {
			return false, err
		}
		r.Leads, r.StatusRights = role.Leads, role.StatusRights
	}
	var override map[string]string
	for _, stage := range r.StatusRights {
		if stage.EntityType != "leads" || stage.PipelineID != c.Expected.PipelineID || stage.StatusID != c.Expected.StatusID {
			continue
		}
		if override != nil || stage.Rights == nil {
			return false, nil
		}
		override = stage.Rights
	}
	for _, action := range []string{"view", "edit"} {
		level := r.Leads[action]
		if override != nil {
			level = override[action]
		}
		switch level {
		case "A", "M":
		case "G":
			if r.GroupID == nil || *r.GroupID <= 0 {
				return false, nil
			}
		default:
			return false, nil
		}
	}
	return true, nil
}

func (a *Adapter) reconcile(ctx context.Context, s api.WorkforceScope, c api.WorkforceAssignment, p attempt) (api.WorkforceAssignmentResult, error) {
	lead, err := a.Observe(ctx, s, c.Expected.ID)
	sameStage := !lead.Absent && lead.PipelineID == c.Expected.PipelineID && lead.StatusID == c.Expected.StatusID
	if err == nil && !lead.Absent && p.ack > 0 && lead.UpdatedAt >= p.ack {
		state := "conflict"
		if sameStage && lead.ResponsibleUserID == c.TargetUserID {
			state = "assigned"
		}
		return a.finish(ctx, c, p.state, state, lead)
	}
	// An observation alone cannot prove that our write caused the change.
	// Do not release a guard while the original sender can still be in flight.
	if err == nil && (p.responded || p.timedOut) && p.ack == 0 && sameStage &&
		lead.ResponsibleUserID == c.TargetUserID && lead.UpdatedAt >= c.Expected.UpdatedAt {
		return a.finish(ctx, c, p.state, "observed_target", lead)
	}
	if p.timedOut {
		// Let the group continue. This specific lead remains fenced for review.
		return a.finish(ctx, c, p.state, "unconfirmed", lead)
	}
	return api.WorkforceAssignmentResult{State: p.state, Lead: lead}, nil
}

func (a *Adapter) finish(ctx context.Context, c api.WorkforceAssignment, from, to string, lead api.WorkforceLead) (api.WorkforceAssignmentResult, error) {
	tag, err := a.pool.Exec(ctx, `UPDATE workforce_assignment_attempts SET state=$3, observed=$4,
 resolved_at=CASE WHEN $3='unconfirmed' THEN NULL ELSE clock_timestamp() END WHERE id=$1 AND state=$2`, c.ID, from, to, lead)
	if err != nil {
		return api.WorkforceAssignmentResult{}, err
	}
	if tag.RowsAffected() != 1 {
		return api.WorkforceAssignmentResult{}, api.ErrWorkforceConflict
	}
	return api.WorkforceAssignmentResult{State: to, Lead: lead}, nil
}
