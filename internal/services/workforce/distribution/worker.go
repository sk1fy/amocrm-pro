package distribution

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

var ErrLeaseLost = errors.New("workforce distribution lease lost")

type Job struct {
	Scope                         api.WorkforceScope
	GroupID, PipelineID, StatusID int64
	Token, EventID                uuid.UUID
	LeadID                        int64
	Intent                        *api.WorkforceAssignment
}

// Reserve either releases a job (paused, no capacity, kept or departed)
// or commits an immutable intent before the first network write.
type Repository interface {
	Claim(context.Context) (Job, bool, error)
	Reserve(context.Context, Job, api.WorkforceLead, map[int64]int) (*api.WorkforceAssignment, error)
	CanDispatch(context.Context, Job) (bool, error)
	Finish(context.Context, Job, string) error
	Retry(context.Context, Job) error
}

type Worker struct {
	repo    Repository
	source  api.WorkforceSource
	refresh func(context.Context, api.WorkforceScope) error
}

func NewWorker(repo Repository, source api.WorkforceSource, refresh func(context.Context, api.WorkforceScope) error) *Worker {
	return &Worker{repo, source, refresh}
}

// Tick processes one group. A crash anywhere after Reserve replays the same
// ID and preconditions to Core, which owns the idempotency receipt and readback.
func (w *Worker) Tick(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	job, ok, err := w.repo.Claim(ctx)
	if err != nil || !ok {
		return ok, err
	}
	if err = w.process(ctx, job); err != nil && !errors.Is(err, ErrLeaseLost) {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		err = errors.Join(err, w.repo.Retry(cleanup, job))
	}
	return true, err
}

func (w *Worker) process(ctx context.Context, job Job) error {
	if w.refresh != nil {
		if err := w.refresh(ctx, job.Scope); err != nil {
			return err
		}
	}
	if job.Intent == nil {
		var lead api.WorkforceLead
		var err error
		if job.LeadID > 0 {
			lead, err = w.source.Observe(ctx, job.Scope, job.LeadID)
			if err != nil {
				return err
			}
			if !lead.Absent && lead.ID != job.LeadID {
				return api.ErrWorkforceInvalid
			}
		}
		var load map[int64]int
		if job.LeadID == 0 || job.Matches(lead) {
			load, err = w.source.StageLoad(ctx, job.Scope, job.PipelineID, job.StatusID)
			if err != nil {
				return err
			}
			if load == nil || (job.LeadID > 0 && load[lead.ResponsibleUserID] == 0) {
				return api.ErrWorkforceInvalid
			}
			for user, n := range load {
				if user <= 0 || n < 0 {
					return api.ErrWorkforceInvalid
				}
			}
		}
		job.Intent, err = w.repo.Reserve(ctx, job, lead, load)
		if err != nil || job.Intent == nil {
			return err
		}
		ok, err := w.repo.CanDispatch(ctx, job)
		if err != nil {
			return err
		}
		if !ok {
			// No dispatch took place. The current reservation can be released.
			return w.repo.Finish(ctx, job, "expired")
		}
	} else if time.Now().Before(job.Intent.ValidUntil) {
		// On recovery Core may or may not have seen the request. Wait until
		// the original write window closes so replay can only read its result.
		return w.repo.Retry(ctx, job)
	}
	result, err := w.source.Assign(ctx, job.Scope, *job.Intent)
	if err != nil {
		return err
	}
	switch result.State {
	case "assigned", "observed_target":
		if result.Lead.ID != job.LeadID || !job.Matches(result.Lead) || result.Lead.ResponsibleUserID != job.Intent.TargetUserID || result.Lead.UpdatedAt < job.Intent.Expected.UpdatedAt {
			return api.ErrWorkforceInvalid
		}
	case "recipient_unavailable", "already_target", "conflict", "rejected", "expired", "unconfirmed", "shadow":
	case "unknown", "confirming":
		return w.repo.Retry(ctx, job)
	default:
		return api.ErrWorkforceInvalid
	}
	return w.repo.Finish(ctx, job, result.State)
}

func (j Job) Matches(lead api.WorkforceLead) bool {
	return !lead.Absent && lead.PipelineID == j.PipelineID && lead.StatusID == j.StatusID
}
