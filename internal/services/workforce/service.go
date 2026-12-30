// Package workforce is the application boundary shared by embedded and
// standalone deployments. Neither product needs the other to be installed.
package workforce

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/distribution"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/schedule"
)

type State struct {
	Scope         api.WorkforceScope
	Version       int64
	Config, Draft json.RawMessage
	Enabled       map[int64]time.Time
	Timezone      string
	Directory     Directory
	Refreshed     time.Time
	Linked        *api.WorkforceScope
	LinkedUntil   *time.Time
}
type Change struct {
	Command api.WorkforceCommand
	Updated State
}
type Repository interface {
	Read(context.Context, int64, string) (State, error)
	Apply(context.Context, Change) (int64, error)
	Dashboard(context.Context, api.WorkforceScope, int64, string) (distribution.Dashboard, error)
	Ingest(context.Context, api.WorkforceScope, api.WorkforceEvent) error
	Refresh(context.Context, api.WorkforceScope, *api.WorkforceScope, *api.WorkforceReferences, bool) error
}
type Service struct {
	repo Repository
	core api.WorkforceGateway
	now  func() time.Time
}

func New(repo Repository, gateway api.WorkforceGateway) *Service {
	return &Service{repo, gateway, time.Now}
}

func SameProduct(a, b api.WorkforceScope) bool {
	return a.AccountID == b.AccountID && a.Product == b.Product && a.InstallationID == b.InstallationID && a.IntegrationID == b.IntegrationID && a.Generation == b.Generation
}

type request struct {
	state State
	ref   api.WorkforceReferences
	at    time.Time
	user  api.WorkforceUser
	rules Rules
}

func (s *Service) load(ctx context.Context, a api.WorkforceActor, action string) (request, error) {
	var r request
	sc := a.Scope
	if sc.AccountID <= 0 || sc.InstallationID == uuid.Nil || sc.IntegrationID == uuid.Nil || sc.Generation < 1 || sc.AuthorizationSequence < sc.Generation || a.UserID <= 0 || a.Action != action || a.Ticket == uuid.Nil || sc.Product != api.ScheduleProduct && sc.Product != api.DistributionProduct {
		return r, api.ErrWorkforceDenied
	}
	ref, err := s.core.Directory(ctx, a)
	if err != nil {
		return r, err
	}
	if ref.Timezone == "" || ref.Timezone == "Local" {
		return r, api.ErrWorkforceInvalid
	}
	loc, err := time.LoadLocation(ref.Timezone)
	if err != nil {
		return r, err
	}
	r.at = s.now().In(loc)
	r.ref = ref
	users := Users(ref)
	r.user = users[a.UserID]
	if r.user.ID == 0 || sc.Product == api.ScheduleProduct && r.user.Role != "admin" {
		return r, api.ErrWorkforceDenied
	}
	st, err := s.repo.Read(ctx, sc.AccountID, sc.Product)
	if err != nil {
		return r, err
	}
	if !SameProduct(st.Scope, sc) {
		st = State{}
		if sc.Product == api.ScheduleProduct {
			st.Config, err = json.Marshal(schedule.Default(r.at.Format(time.DateOnly)))
		} else {
			st.Config, err = json.Marshal(Rules{Groups: []Group{}, Preferences: Preferences{Order: "old"}})
		}
		if err != nil {
			return r, err
		}
	}
	st.Scope = sc
	st.Timezone = ref.Timezone
	st.Directory = users
	r.state = st
	if sc.Product == api.DistributionProduct {
		if err = json.Unmarshal(st.Config, &r.rules); err != nil {
			return r, err
		}
		if r.user.Role != "admin" && len(r.rules.Visible(r.user, users).Groups) == 0 {
			return r, api.ErrWorkforceDenied
		}
	}
	return r, nil
}

// A lost schedule authorization never broadens the candidate set. A separate
// product outage must still allow groups which ignore the individual calendar.
func (s *Service) linked(ctx context.Context, account int64) (State, schedule.Config, bool) {
	var cfg schedule.Config
	st, err := s.repo.Read(ctx, account, api.ScheduleProduct)
	if err != nil || st.Scope.AccountID != account || st.Scope.Product != api.ScheduleProduct || json.Unmarshal(st.Config, &cfg) != nil || !cfg.Shared {
		return State{}, schedule.Config{}, false
	}
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if s.core.Check(check, st.Scope) != nil {
		return State{}, schedule.Config{}, false
	}
	return st, cfg, true
}
func (s *Service) Bootstrap(ctx context.Context, a api.WorkforceActor) (api.WorkforceView, error) {
	var out api.WorkforceView
	r, err := s.load(ctx, a, "bootstrap")
	if err != nil {
		return out, err
	}
	st := r.state
	out = api.WorkforceView{Version: st.Version, Mode: r.ref.Mode, CanManage: true, IsAdmin: r.user.Role == "admin", Date: r.at.Format(time.DateOnly), Time: r.at.Format("15:04"), Timezone: st.Timezone, Config: st.Config, Draft: st.Draft, Availability: map[int64]bool{}}
	if a.Scope.Product == api.ScheduleProduct {
		return out, nil
	}
	rules := r.rules.Visible(r.user, st.Directory)
	out.Config, err = json.Marshal(rules)
	if err != nil {
		return out, err
	}
	_, cfg, shared := s.linked(ctx, a.Scope.AccountID)
	out.ScheduleAvailable = shared
	var shifts map[int64]bool
	if shared {
		shifts = cfg.Availability(r.at)
	}
	boards := map[int64]distribution.Dashboard{}
	for _, g := range rules.Groups {
		for _, id := range g.Users {
			out.Availability[id] = shifts[id]
		}
		if st.Scope.OwnerID == uuid.Nil {
			continue
		}
		board, e := s.repo.Dashboard(ctx, st.Scope, g.ID, st.Timezone)
		if e != nil {
			return out, e
		}
		for id, stat := range board.Stats {
			if _, current := g.Members[id]; !current {
				if !out.IsAdmin || stat.Month+stat.Week+stat.Day == 0 {
					delete(board.Stats, id)
				} else {
					stat.Stage = 0
					board.Stats[id] = stat
				}
			}
		}
		if !out.IsAdmin {
			for i, h := range board.History {
				if _, ok := g.Members[h.ID]; !ok {
					board.History[i].ID = 0
				}
			}
			for i, h := range board.Queue {
				if _, ok := g.Members[h.ID]; !ok {
					board.Queue[i].ID = 0
				}
			}
		}
		boards[g.ID] = board
	}
	out.Dashboard, err = json.Marshal(boards)
	return out, err
}
func (s *Service) References(ctx context.Context, a api.WorkforceActor) (api.WorkforceReferences, error) {
	routes := a.Action == "pipelines" || a.Action == "references"
	if a.Action != "users" && (!routes || a.Scope.Product != api.DistributionProduct) {
		return api.WorkforceReferences{}, api.ErrWorkforceDenied
	}
	r, err := s.load(ctx, a, a.Action)
	if err != nil {
		return api.WorkforceReferences{}, err
	}
	ref := r.ref
	if r.user.Role != "admin" {
		ref.Users = slices.DeleteFunc(ref.Users, func(u api.WorkforceUser) bool { return u.GroupID != r.user.GroupID })
		if a.Action != "users" {
			return api.WorkforceReferences{}, api.ErrWorkforceDenied
		}
	}
	return ref, nil
}

func (s *Service) Save(ctx context.Context, c api.WorkforceCommand) (int64, error) {
	if c.ID == uuid.Nil || c.Version < 0 || len(c.Config) == 0 || len(c.Config) > 1<<20 || c.Action != "config" && (c.Actor.Scope.Product != api.ScheduleProduct || c.Action != "draft" && c.Action != "publish") {
		return 0, api.ErrWorkforceInvalid
	}
	r, err := s.load(ctx, c.Actor, c.Action)
	if err != nil {
		return 0, err
	}
	st := r.state
	if c.Version > st.Version {
		return 0, api.ErrWorkforceConflict
	}
	if c.Actor.Scope.Product == api.ScheduleProduct {
		var cfg schedule.Config
		if err = decode(c.Config, &cfg); err != nil {
			return 0, err
		}
		if err = cfg.Validate(st.Directory); err != nil {
			return 0, err
		}
		if c.Action == "draft" {
			st.Draft, err = json.Marshal(cfg)
		} else {
			st.Config, err = json.Marshal(cfg)
			st.Draft = nil
		}
	} else {
		var rules Rules
		if err = decode(c.Config, &rules); err != nil {
			return 0, err
		}
		rules, err = r.rules.Merge(r.user, st.Directory, rules)
		if err != nil {
			return 0, err
		}
		if err = rules.Validate(r.ref); err != nil {
			return 0, err
		}
		st.Enabled = rules.EnabledAt(r.rules, st.Enabled, r.at)
		st.Config, err = json.Marshal(rules)
		st.Linked = nil
		st.LinkedUntil = nil
		if slices.ContainsFunc(rules.Groups, func(g Group) bool { return g.Linked }) {
			if source, _, ok := s.linked(ctx, st.Scope.AccountID); ok {
				until := s.now().Add(time.Minute)
				st.Linked = &source.Scope
				st.LinkedUntil = &until
			} else {
				for _, g := range rules.Groups {
					if g.Linked && !slices.ContainsFunc(r.rules.Groups, func(prev Group) bool { return prev.ID == g.ID && prev.Linked }) {
						return 0, api.ErrWorkforceConflict
					}
				}
			}
		}
	}
	if err != nil {
		return 0, err
	}
	// Recheck authorization after the directory and optional schedule
	// round trips. No remote calls are made under the database lock.
	if err = s.core.Check(ctx, st.Scope); err != nil {
		return 0, err
	}
	return s.repo.Apply(ctx, Change{c, st})
}

func (s *Service) Ingest(ctx context.Context, scope api.WorkforceScope, e api.WorkforceEvent) error {
	if scope.Product != api.DistributionProduct || scope.OwnerID == uuid.Nil {
		return api.ErrWorkforceDenied
	}
	if err := s.core.Check(ctx, scope); err != nil {
		return err
	}
	st, err := s.repo.Read(ctx, scope.AccountID, scope.Product)
	if err != nil {
		return err
	}
	if !SameProduct(scope, st.Scope) {
		return nil
	}
	if st.Scope != scope {
		if err = s.repo.Refresh(ctx, scope, nil, nil, true); err != nil {
			return err
		}
	}
	return s.repo.Ingest(ctx, scope, e)
}

// Refresh runs outside the reservation transaction. The active directory is
// short-lived. Core rechecks the actual recipient immediately before dispatch.
func (s *Service) Refresh(ctx context.Context, scope api.WorkforceScope) error {
	st, err := s.repo.Read(ctx, scope.AccountID, scope.Product)
	if err != nil {
		return err
	}
	if st.Scope != scope || scope.Product != api.DistributionProduct {
		return api.ErrWorkforceDenied
	}
	var ref *api.WorkforceReferences
	if s.now().Sub(st.Refreshed) >= time.Minute {
		updated, e := s.core.Refresh(ctx, scope)
		if e != nil {
			return e
		}
		ref = &updated
	} else if err = s.core.Check(ctx, scope); err != nil {
		return err
	}
	var rules Rules
	if err = json.Unmarshal(st.Config, &rules); err != nil {
		return err
	}
	var target *api.WorkforceScope
	if slices.ContainsFunc(rules.Groups, func(g Group) bool { return g.Active && g.Linked }) {
		if source, _, ok := s.linked(ctx, scope.AccountID); ok {
			target = &source.Scope
		}
	}
	return s.repo.Refresh(ctx, scope, target, ref, false)
}
