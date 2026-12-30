// Package schedule resolves published employee calendars in the account's civil time.
package schedule

import (
	"strings"
	"time"

	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

type Hours struct {
	Start string `json:"a"`
	End   string `json:"b"`
}
type Shift struct {
	Type string `json:"type"`
	Hours
}
type Template struct {
	Name string `json:"name"`
	Hours
	Days    []int         `json:"days"`
	Cycle   bool          `json:"cycle"`
	Anchor  string        `json:"anchor"`
	On      int           `json:"on"`
	Off     int           `json:"off"`
	Uniform bool          `json:"uniform"`
	ByDay   map[int]Hours `json:"byDay"`
}
type Employee struct {
	ID         int64            `json:"amoUserId"`
	Name       string           `json:"name"`
	Role       string           `json:"role"`
	Position   string           `json:"position"`
	Phone      string           `json:"phone,omitempty"`
	Calendar   bool             `json:"calendar"`
	Fired      bool             `json:"fired"`
	Template   int              `json:"template"`
	Personal   *Template        `json:"personal,omitempty"`
	Exceptions map[string]Shift `json:"exceptions"`
}
type Preferences struct {
	View    string `json:"view"`
	Compact bool   `json:"compact"`
}
type Config struct {
	People      []Employee  `json:"people"`
	Templates   []Template  `json:"templates"`
	Preferences Preferences `json:"preferences"`
	Shared      bool        `json:"installed"`
}

func Default(date string) Config {
	return Config{People: []Employee{}, Preferences: Preferences{View: "month"}, Templates: []Template{
		{Name: "Пятидневка", Hours: Hours{"09:00", "18:00"}, Days: []int{0, 1, 2, 3, 4}, Uniform: true, ByDay: map[int]Hours{}, Anchor: date, On: 2, Off: 2},
	}}
}
func ValidHours(a, b string) bool {
	for _, s := range []string{a, b} {
		if _, err := time.Parse("15:04", s); len(s) != 5 || err != nil {
			return false
		}
	}
	return a != b
}
func ValidDays(days []int) bool {
	var seen [7]bool
	for _, d := range days {
		if d < 0 || d > 6 || seen[d] {
			return false
		}
		seen[d] = true
	}
	return len(days) > 0
}
func (t Template) valid() bool {
	if len(t.Name) > 512 || !ValidHours(t.Start, t.End) {
		return false
	}
	for d, h := range t.ByDay {
		if d < 0 || d > 6 || !ValidHours(h.Start, h.End) {
			return false
		}
	}
	if t.Cycle {
		_, err := time.Parse(time.DateOnly, t.Anchor)
		return err == nil && t.On >= 1 && t.Off >= 1 && t.On <= 31 && t.Off <= 31
	}
	return ValidDays(t.Days)
}
func (c *Config) Validate(users map[int64]serviceapi.WorkforceUser) error {
	invalid := serviceapi.ErrWorkforceInvalid
	if len(c.Templates) > 200 || len(c.People) > 1000 || c.People == nil || c.Templates == nil || (c.Preferences.View != "week" && c.Preferences.View != "month") {
		return invalid
	}
	for _, t := range c.Templates {
		if !t.valid() || strings.TrimSpace(t.Name) == "" {
			return invalid
		}
	}
	seen := map[int64]bool{}
	for i := range c.People {
		p := &c.People[i]
		u, ok := users[p.ID]
		if p.ID <= 0 || seen[p.ID] || (!ok && p.Calendar && !p.Fired) || len(p.Position) > 512 || len(p.Phone) > 80 || len(p.Name) > 512 || len(p.Exceptions) > 3660 {
			return invalid
		}
		if ok {
			p.Name = u.Name
			p.Role = u.Role
		} else {
			p.Role = "employee"
			p.Calendar = false
		}
		seen[p.ID] = true
		if p.Personal != nil {
			if !p.Personal.valid() {
				return invalid
			}
		} else if p.Template < 0 || p.Template >= len(c.Templates) {
			return invalid
		}
		if p.Exceptions == nil {
			p.Exceptions = map[string]Shift{}
		}
		for d, s := range p.Exceptions {
			if _, err := time.Parse(time.DateOnly, d); err != nil {
				return invalid
			}
			switch s.Type {
			case "work":
				if !ValidHours(s.Start, s.End) {
					return invalid
				}
			case "off", "sick", "vac", "trip":
			default:
				return invalid
			}
		}
	}
	return nil
}

func (c Config) Shift(p Employee, date time.Time) Shift {
	d := date.Format(time.DateOnly)
	if s, ok := p.Exceptions[d]; ok {
		return s
	}
	t := p.Personal
	if t == nil {
		if p.Template < 0 || p.Template >= len(c.Templates) {
			return Shift{Type: "off"}
		}
		t = &c.Templates[p.Template]
	}
	day := (int(date.Weekday()) + 6) % 7
	hours := t.Hours
	work := false
	if t.Cycle {
		// Periods use civil dates. Subtracting local midnights loses a day during DST.
		anchor, err := time.Parse(time.DateOnly, t.Anchor)
		if err != nil || t.On <= 0 || t.Off <= 0 {
			return Shift{Type: "off"}
		}
		now, _ := time.Parse(time.DateOnly, d)
		n := int((now.Unix() - anchor.Unix()) / 86400)
		period := t.On + t.Off
		work = (n%period+period)%period < t.On
	} else {
		for _, v := range t.Days {
			if v == day {
				work = true
				break
			}
		}
		if h, ok := t.ByDay[day]; !t.Uniform && ok {
			hours = h
		}
	}
	if work {
		return Shift{Type: "work", Hours: hours}
	}
	return Shift{Type: "off"}
}
func (c Config) Available(p Employee, at time.Time) bool {
	if !p.Calendar || p.Fired {
		return false
	}
	clock := at.Format("15:04")
	s := c.Shift(p, at)
	if s.Type == "work" && s.Start <= clock && (s.Start > s.End || clock < s.End) {
		return true
	}
	// An explicit exception overrides even the tail of yesterday's night shift.
	if _, exists := p.Exceptions[at.Format(time.DateOnly)]; exists {
		return false
	}
	prev := c.Shift(p, at.AddDate(0, 0, -1))
	return prev.Type == "work" && prev.Start > prev.End && clock < prev.End
}
func (c Config) Availability(at time.Time) map[int64]bool {
	result := make(map[int64]bool, len(c.People))
	for _, p := range c.People {
		result[p.ID] = c.Available(p, at)
	}
	return result
}
func (c Config) NextAvailable(p Employee, at time.Time, days int) (time.Time, bool) {
	if c.Available(p, at) {
		return at, true
	}
	if !p.Calendar || p.Fired {
		return time.Time{}, false
	}
	for i := 0; i <= min(days, 366); i++ {
		date := at.AddDate(0, 0, i)
		s := c.Shift(p, date)
		if s.Type != "work" {
			continue
		}
		start, err := time.ParseInLocation("2006-01-02 15:04", date.Format(time.DateOnly)+" "+s.Start, at.Location())
		if err == nil && start.After(at) && c.Available(p, start) {
			return start, true
		}
	}
	return time.Time{}, false
}
