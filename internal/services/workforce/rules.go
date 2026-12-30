package workforce

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"time"

	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/distribution"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/schedule"
)

type Member struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Max     int    `json:"max"`
	Limit   int    `json:"limit"`
	Period  string `json:"period"`
}
type Group struct {
	ID          int64                    `json:"id"`
	Name        string                   `json:"groupName"`
	PipelineID  int64                    `json:"pipelineId"`
	StageID     int64                    `json:"stageId"`
	Pipeline    string                   `json:"pipeline"`
	StageName   string                   `json:"stageName"`
	Users       []int64                  `json:"group"`
	Managers    []int64                  `json:"managerIds,omitempty"`
	Members     map[int64]Member         `json:"members"`
	Active      bool                     `json:"active"`
	Linked      bool                     `json:"linked"`
	KeepCurrent bool                     `json:"keepCurrent"`
	Hours       bool                     `json:"hours"`
	Start       string                   `json:"a"`
	End         string                   `json:"b"`
	Days        []int                    `json:"days"`
	Order       string                   `json:"order"`
	Plans       map[string]map[int64]int `json:"plans"`
}
type Preferences struct {
	Order  string `json:"order"`
	Linked bool   `json:"linked"`
}
type Rules struct {
	Groups      []Group     `json:"groups"`
	Preferences Preferences `json:"preferences"`
}
type Directory map[int64]api.WorkforceUser

func Users(ref api.WorkforceReferences) Directory {
	users := Directory{}
	for _, u := range ref.Users {
		users[u.ID] = u
	}
	return users
}
func decode(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil || dec.Decode(new(any)) != io.EOF {
		return api.ErrWorkforceInvalid
	}
	return nil
}
func (g Group) Manages(user api.WorkforceUser, users Directory) bool {
	if user.Role == "admin" {
		return true
	}
	if user.GroupID <= 0 || !slices.Contains(g.Managers, user.ID) {
		return false
	}
	for _, id := range g.Users {
		if users[id].GroupID != user.GroupID {
			return false
		}
	}
	return true
}
func (r Rules) Visible(user api.WorkforceUser, users Directory) Rules {
	filtered := Rules{Preferences: r.Preferences, Groups: []Group{}}
	for _, g := range r.Groups {
		if g.Manages(user, users) {
			filtered.Groups = append(filtered.Groups, g)
		}
	}
	return filtered
}
func (r Rules) Merge(user api.WorkforceUser, users Directory, next Rules) (Rules, error) {
	if user.Role == "admin" {
		return next, nil
	}
	filtered := r.Visible(user, users)
	if len(filtered.Groups) == 0 || len(filtered.Groups) != len(next.Groups) || filtered.Preferences != next.Preferences {
		return Rules{}, api.ErrWorkforceDenied
	}
	r.Groups = slices.Clone(r.Groups)
	byID := map[int64]Group{}
	for _, g := range next.Groups {
		byID[g.ID] = g
	}
	for i, g := range r.Groups {
		if !g.Manages(user, users) {
			continue
		}
		v, ok := byID[g.ID]
		if !ok || !v.Manages(user, users) || !slices.Equal(g.Managers, v.Managers) || g.Name != v.Name || g.PipelineID != v.PipelineID || g.StageID != v.StageID {
			return Rules{}, api.ErrWorkforceDenied
		}
		r.Groups[i] = v
	}
	return r, nil
}
func (r *Rules) Validate(ref api.WorkforceReferences) error {
	invalid := api.ErrWorkforceInvalid
	users := Users(ref)
	if r.Groups == nil || len(r.Groups) > 40 || r.Preferences.Order != "old" && r.Preferences.Order != "new" {
		return invalid
	}
	ids, names, routes := map[int64]bool{}, map[string]bool{}, map[[2]int64]bool{}
	for i := range r.Groups {
		g := &r.Groups[i]
		name := strings.ToLower(strings.TrimSpace(g.Name))
		if g.ID <= 0 || g.ID > 9007199254740991 || ids[g.ID] || name == "" || len(name) > 512 || names[name] || g.Order != "old" && g.Order != "new" {
			return invalid
		}
		ids[g.ID] = true
		names[name] = true
		key := [2]int64{g.PipelineID, g.StageID}
		if g.Active && routes[key] {
			return invalid
		}
		routes[key] = g.Active || routes[key]
		found := false
		for _, p := range ref.Pipelines {
			if p.ID != g.PipelineID {
				continue
			}
			for _, s := range p.Stages {
				if s.ID == g.StageID {
					found = true
					g.Pipeline = p.Name
					g.StageName = s.Name
					break
				}
			}
		}
		if !found || g.Hours && (!schedule.ValidDays(g.Days) || !schedule.ValidHours(g.Start, g.End) || g.Start >= g.End) {
			return invalid
		}
		if len(g.Users) == 0 || len(g.Users) > 250 || len(g.Users) != len(g.Members) || len(g.Managers) > 50 {
			return invalid
		}
		seen := map[int64]bool{}
		for _, id := range g.Users {
			u, active := users[id]
			m, ok := g.Members[id]
			if id <= 0 || !ok || seen[id] || (!active && m.Enabled) || len(m.Name) > 512 || m.Max < 1 || m.Max > 999 || m.Limit < 1 || m.Limit > 999 || !slices.Contains([]string{"day", "week", "month"}, m.Period) {
				return invalid
			}
			seen[id] = true
			if active {
				m.Name = u.Name
				g.Members[id] = m
			}
		}
		managers := map[int64]bool{}
		for _, id := range g.Managers {
			manager, ok := users[id]
			if !ok || managers[id] || manager.GroupID <= 0 {
				return invalid
			}
			managers[id] = true
			for _, memberID := range g.Users {
				if users[memberID].GroupID != manager.GroupID {
					return invalid
				}
			}
		}
		if len(g.Plans) > 730 {
			return invalid
		}
		for date, plan := range g.Plans {
			if _, err := time.Parse(time.DateOnly, date); err != nil {
				return invalid
			}
			for id, n := range plan {
				if !seen[id] || n < 0 || n > 999 {
					return invalid
				}
			}
		}
	}
	return nil
}

// EnabledAt belongs to the server. Editing limits must not reset stage-entry time.
func (r Rules) EnabledAt(old Rules, previous map[int64]time.Time, now time.Time) map[int64]time.Time {
	result := map[int64]time.Time{}
	for _, g := range r.Groups {
		result[g.ID] = now
		for _, v := range old.Groups {
			if g.ID == v.ID && g.PipelineID == v.PipelineID && g.StageID == v.StageID && g.Active && v.Active && !previous[g.ID].IsZero() {
				result[g.ID] = previous[g.ID]
				break
			}
		}
	}
	return result
}

func (r Rules) Policies(at time.Time, enabled map[int64]time.Time, users Directory, availability map[int64]bool) []distribution.Policy {
	result := make([]distribution.Policy, 0, len(r.Groups))
	for _, g := range r.Groups {
		clock := at.Format("15:04")
		open := !g.Hours || (slices.Contains(g.Days, (int(at.Weekday())+6)%7) && clock >= g.Start && clock < g.End)
		policy := distribution.Policy{GroupID: g.ID, PipelineID: g.PipelineID, StatusID: g.StageID, Active: g.Active, EnabledAt: enabled[g.ID], Timezone: at.Location().String(), NewestFirst: g.Order == "new", Open: open && (!g.Linked || availability != nil), KeepCurrent: g.KeepCurrent}
		for _, id := range g.Users {
			v := g.Members[id]
			_, active := users[id]
			m := distribution.Member{ID: id, Enabled: v.Enabled, Available: active && (!g.Linked || availability[id]), Max: v.Max, Limit: v.Limit, Period: v.Period}
			if n, ok := g.Plans[at.Format(time.DateOnly)][id]; ok {
				m.Plan = &n
			}
			policy.Members = append(policy.Members, m)
		}
		result = append(result, policy)
	}
	return result
}
