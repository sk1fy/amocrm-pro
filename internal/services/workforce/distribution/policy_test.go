package distribution

import (
	"testing"
	"time"
)

func TestMemberCaps(t *testing.T) {
	zero, three := 0, 3
	for _, tc := range []struct {
		name, period string
		plan         *int
		stats        Stats
		ok           bool
	}{
		{"manual stage load", "day", nil, Stats{Stage: 2}, false},
		{"daily exhausted", "day", nil, Stats{Day: 2}, false},
		{"plan replaces daily cap", "day", &three, Stats{Day: 2}, true},
		{"zero plan", "month", &zero, Stats{}, false},
		{"plan caps day even with month", "month", &three, Stats{Day: 3}, false},
		{"plan cannot raise week", "week", &three, Stats{Week: 2}, false},
		{"plan cannot raise month", "month", &three, Stats{Month: 2}, false},
		{"today has no plan", "week", nil, Stats{Week: 1}, true},
		{"unknown period", "other", nil, Stats{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Member{ID: 1, Enabled: true, Available: true, Max: 2, Limit: 2, Period: tc.period, Plan: tc.plan}
			if got := m.accepts(tc.stats, false); got != tc.ok {
				t.Fatalf("accepted=%v", got)
			}
		})
	}
}

func TestPolicyRotation(t *testing.T) {
	p := Policy{Active: true, Open: true}
	for id := int64(1); id <= 4; id++ {
		p.Members = append(p.Members, Member{ID: id, Enabled: true, Available: true, Max: 1, Limit: 4, Period: "day"})
	}
	p.Members[1].Available = false
	p.Members[2].Enabled = false
	stats := map[int64]Stats{1: {Stage: 1}}
	if got := p.Choose(1, 99, stats); got != (Choice{4, 0, false}) {
		t.Fatal(got)
	}
	if got := p.Choose(3, 1, stats); got != (Choice{4, 0, false}) {
		t.Fatal(got)
	}
	if got := p.Choose(0, 1, stats); got != (Choice{1, 1, true}) {
		t.Fatal(got)
	}
	p.KeepCurrent = true
	if got := p.Choose(3, 1, stats); got != (Choice{1, 3, true}) {
		t.Fatal(got)
	}
	stats[4] = Stats{Day: 4}
	if got := p.Choose(3, 99, stats); got.UserID != 0 {
		t.Fatal(got)
	}
	p.Open = false
	if got := p.Choose(3, 1, nil); got.UserID != 0 {
		t.Fatal(got)
	}
	p.Open = true
	p.Active = false
	if got := p.Choose(3, 1, nil); got.UserID != 0 {
		t.Fatal(got)
	}
}

func TestPeriodsUseLocalCivilDates(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 29, 21, 30, 0, 0, time.UTC)
	day, week, month := Periods(now, loc)
	if day.UTC().Format(time.RFC3339) != "2026-03-28T23:00:00Z" || week.Format(time.DateOnly) != "2026-03-23" || month.Format(time.DateOnly) != "2026-03-01" {
		t.Fatal(day, week, month)
	}
	day, week, _ = Periods(now.Add(time.Hour), loc)
	if !day.Equal(week) || day.UTC().Format(time.RFC3339) != "2026-03-29T22:00:00Z" {
		t.Fatal(day, week)
	}
}
