package distribution

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

// Recovered jobs carry a committed intent. No policy choice or fresh
// observation should mint a replacement command while one exists.
type recovered struct {
	Repository
	api.WorkforceSource
	job     Job
	seen    []api.WorkforceAssignment
	state   string
	retries int
	result  api.WorkforceAssignmentResult
}

func (f *recovered) Claim(context.Context) (Job, bool, error)            { return f.job, true, nil }
func (f *recovered) Finish(_ context.Context, _ Job, state string) error { f.state = state; return nil }
func (f *recovered) Retry(context.Context, Job) error                    { f.retries++; return nil }
func (f *recovered) Assign(_ context.Context, _ api.WorkforceScope, intent api.WorkforceAssignment) (api.WorkforceAssignmentResult, error) {
	f.seen = append(f.seen, intent)
	return f.result, nil
}

func TestRecoveredIntentOnlyReplayedAfterWriteWindow(t *testing.T) {
	lead := api.WorkforceLead{ID: 11, PipelineID: 1, StatusID: 22, ResponsibleUserID: 3, UpdatedAt: 100}
	intent := api.WorkforceAssignment{ID: uuid.New(), Expected: lead, TargetUserID: 7, ValidUntil: time.Now().Add(time.Minute)}
	f := &recovered{job: Job{LeadID: 11, PipelineID: 1, StatusID: 22, Intent: &intent}}
	w := NewWorker(f, f, nil)
	ctx := t.Context()
	if _, err := w.Tick(ctx); err != nil || f.retries != 1 || len(f.seen) > 0 {
		t.Fatal(err, f)
	}
	intent.ValidUntil = time.Now().Add(-time.Second)
	f.result.State = "confirming"
	if _, err := w.Tick(ctx); err != nil || f.retries != 2 || len(f.seen) != 1 || f.seen[0] != intent {
		t.Fatal(err, f)
	}
	f.result = api.WorkforceAssignmentResult{State: "assigned", Lead: lead}
	if _, err := w.Tick(ctx); !errors.Is(err, api.ErrWorkforceInvalid) || f.state != "" {
		t.Fatal(err, f)
	}
	f.result.Lead.ResponsibleUserID = 7
	if _, err := w.Tick(ctx); err != nil || f.state != "assigned" || f.seen[2] != intent {
		t.Fatal(err, f)
	}
}

func TestDeniedRefreshBlocksReconciliation(t *testing.T) {
	f := &recovered{job: Job{Intent: &api.WorkforceAssignment{}}}
	w := NewWorker(f, f, func(context.Context, api.WorkforceScope) error { return api.ErrWorkforceDenied })
	_, err := w.Tick(t.Context())
	if !errors.Is(err, api.ErrWorkforceDenied) || f.retries != 1 || len(f.seen) != 0 {
		t.Fatal(err, f)
	}
}
