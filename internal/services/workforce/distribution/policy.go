// Package distribution owns Workforce's stage-entry queue and allocation policy.
package distribution

import "time"

type Policy struct {
	GroupID, PipelineID, StatusID          int64
	Active, KeepCurrent, NewestFirst, Open bool
	Timezone                               string
	EnabledAt                              time.Time
	Members                                []Member
}

type Member struct {
	ID                 int64
	Enabled, Available bool
	Max, Limit         int
	Period             string
	Plan               *int
}

type Stats struct {
	Day   int `json:"day"`
	Week  int `json:"week"`
	Month int `json:"month"`
	Stage int `json:"stage"`
}

type Record struct {
	Lead int64  `json:"lead"`
	ID   int64  `json:"id"`
	Date string `json:"date"`
	Time string `json:"time"`
	Kind string `json:"kind"`
}

type Dashboard struct {
	Cursor    int             `json:"cursor"`
	Waiting   int             `json:"waiting"`
	Queue     []Record        `json:"queue"`
	History   []Record        `json:"history"`
	Stats     map[int64]Stats `json:"stats"`
	StageAsOf *time.Time      `json:"stageAsOf,omitempty"`
}

// Periods returns the local starts of the day, Monday-based week and month.
// Calendar arithmetic preserves boundaries across clock changes.
func Periods(now time.Time, loc *time.Location) (day, week, month time.Time) {
	y, m, d := now.In(loc).Date()
	day = time.Date(y, m, d, 0, 0, 0, 0, loc)
	week = day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	month = time.Date(y, m, 1, 0, 0, 0, 0, loc)
	return
}

type Choice struct {
	UserID int64
	Next   int
	Keep   bool
}

func (m Member) accepts(s Stats, current bool) bool {
	if m.ID <= 0 || !m.Enabled || !m.Available || m.Max <= 0 || m.Limit <= 0 {
		return false
	}
	// The lead already contributes one to the incumbent's CRM stage load.
	if s.Stage >= m.Max && !(current && s.Stage == m.Max) {
		return false
	}
	if m.Plan != nil && s.Day >= *m.Plan {
		return false
	}
	switch m.Period {
	case "day":
		return m.Plan != nil || s.Day < m.Limit
	case "week":
		return s.Week < m.Limit
	case "month":
		return s.Month < m.Limit
	default:
		return false
	}
}

// Choose considers each member at most once. A kept owner consumes neither
// a new assignment nor a turn when KeepCurrent applies. An incumbent
// selected in strict order takes their turn without spending a period limit.
func (p Policy) Choose(cursor int, current int64, stats map[int64]Stats) Choice {
	if !p.Active || !p.Open || cursor < 0 {
		return Choice{}
	}
	if p.KeepCurrent {
		for _, m := range p.Members {
			if current == m.ID && m.accepts(stats[m.ID], true) {
				return Choice{m.ID, cursor, true}
			}
		}
	}
	for offset := range p.Members {
		i := (cursor + offset) % len(p.Members)
		m := p.Members[i]
		if m.accepts(stats[m.ID], current == m.ID) {
			return Choice{m.ID, (i + 1) % len(p.Members), current == m.ID}
		}
	}
	return Choice{}
}
