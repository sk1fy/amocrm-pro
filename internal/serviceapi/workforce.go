package serviceapi

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

const (
	WorkforceService    = "workforce"
	ScheduleProduct     = "rkrs_work_schedule"
	DistributionProduct = "rkrs_lead_distribution"
)

type WorkforceScope struct {
	AccountID, Generation, AuthorizationSequence int64
	InstallationID, IntegrationID, OwnerID       uuid.UUID
	Product                                      string
}
type WorkforceLead struct {
	ID, PipelineID, StatusID, ResponsibleUserID, UpdatedAt int64
	Absent                                                 bool
}
type WorkforceAssignment struct {
	ID           uuid.UUID
	Expected     WorkforceLead
	TargetUserID int64
	ValidUntil   time.Time
}
type WorkforceAssignmentResult struct {
	State string
	Lead  WorkforceLead
}
type WorkforceEvent struct {
	ID                                                           uuid.UUID
	Kind                                                         string
	LeadID, OldStatusID, StatusID, PipelineID, ResponsibleUserID int64
	OccurredAt, ReceivedAt                                       time.Time
}
type WorkforceSource interface {
	Observe(context.Context, WorkforceScope, int64) (WorkforceLead, error)
	Assign(context.Context, WorkforceScope, WorkforceAssignment) (WorkforceAssignmentResult, error)
	StageLoad(context.Context, WorkforceScope, int64, int64) (map[int64]int, error)
}

var (
	ErrWorkforceInvalid  = errors.New("invalid workforce input")
	ErrWorkforceDenied   = errors.New("workforce access denied")
	ErrWorkforceConflict = errors.New("workforce version or idempotency conflict")
)

type WorkforceActor struct {
	Scope  WorkforceScope
	UserID int64
	Ticket uuid.UUID
	Action string
}

type WorkforceUser struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Role    string `json:"role"`
	GroupID int64  `json:"groupId,omitempty"`
}
type WorkforceStage struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}
type WorkforcePipeline struct {
	ID     int64            `json:"id"`
	Name   string           `json:"name"`
	Stages []WorkforceStage `json:"stages"`
}
type WorkforceReferences struct {
	Mode      string              `json:"mode"`
	Timezone  string              `json:"timezone"`
	Users     []WorkforceUser     `json:"users"`
	Pipelines []WorkforcePipeline `json:"pipelines,omitempty"`
}
type WorkforceCommand struct {
	Actor   WorkforceActor  `json:"-"`
	ID      uuid.UUID       `json:"-"`
	Action  string          `json:"-"`
	Version int64           `json:"version"`
	Config  json.RawMessage `json:"config"`
}
type WorkforceView struct {
	Version           int64           `json:"version"`
	Mode              string          `json:"mode"`
	CanManage         bool            `json:"can_manage"`
	IsAdmin           bool            `json:"is_admin"`
	Date              string          `json:"date"`
	Time              string          `json:"time"`
	Timezone          string          `json:"timezone"`
	Config            json.RawMessage `json:"config"`
	Draft             json.RawMessage `json:"draft,omitempty"`
	Dashboard         json.RawMessage `json:"dashboard,omitempty"`
	ScheduleAvailable bool            `json:"schedule_available"`
	Availability      map[int64]bool  `json:"availability"`
}
type Workforce interface {
	Bootstrap(context.Context, WorkforceActor) (WorkforceView, error)
	References(context.Context, WorkforceActor) (WorkforceReferences, error)
	Save(context.Context, WorkforceCommand) (int64, error)
	Ingest(context.Context, WorkforceScope, WorkforceEvent) error
}

// WorkforceGateway is hosted only by the Core worker. A directory request
// consumes a short-lived browser grant, never the original disposable JWT.
type WorkforceGateway interface {
	WorkforceSource
	Directory(context.Context, WorkforceActor) (WorkforceReferences, error)
	Check(context.Context, WorkforceScope) error
	Refresh(context.Context, WorkforceScope) (WorkforceReferences, error)
}
