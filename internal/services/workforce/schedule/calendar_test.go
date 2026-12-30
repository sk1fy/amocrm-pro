package schedule

import (
	"testing"
	"time"

	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

func TestOvernightAndExceptionPrecedence(t *testing.T) {
	c := Default("2026-12-24")
	p := Employee{ID: 71, Calendar: true, Template: 0, Exceptions: map[string]Shift{}}
	c.Templates[0].Hours = Hours{"22:00", "06:00"}
	at := func(day, h int) time.Time { return time.Date(2026, 12, day, h, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		day, h int
		want   bool
	}{{25, 21, false}, {25, 22, true}, {26, 5, true}, {26, 6, false}, {26, 22, false}} {
		if c.Available(p, at(tc.day, tc.h)) != tc.want {
			t.Errorf("%+v", tc)
		}
	}
	for _, kind := range []string{"sick", "vac", "trip", "off"} {
		p.Exceptions["2026-12-26"] = Shift{Type: kind}
		if c.Available(p, at(26, 3)) {
			t.Fatal("night shift overrode exception", kind)
		}
	}
	p.Exceptions["2026-12-26"] = Shift{Type: "work", Hours: Hours{"10:00", "20:00"}}
	if c.Available(p, at(26, 4)) || !c.Available(p, at(26, 10)) || c.Available(p, at(26, 20)) {
		t.Fatal("manual change lost")
	}
	next, ok := c.NextAvailable(p, at(26, 20), 4)
	if !ok || !next.Equal(at(28, 22)) {
		t.Fatal(next, ok)
	}
	p.Fired = true
	if c.Available(p, at(28, 22)) {
		t.Fatal("fired employee available")
	}
}
func TestCycleBeforeAnchorAndDST(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	c := Default("2026-03-28")
	c.Templates[0].Cycle = true
	p := Employee{ID: 2, Calendar: true}
	for _, tc := range []struct {
		d  int
		ok bool
	}{{24, true}, {25, true}, {26, false}, {27, false}, {28, true}, {29, true}, {30, false}, {31, false}, {32, true}} {
		day := time.Date(2026, 3, tc.d, 12, 0, 0, 0, loc)
		if c.Available(p, day) != tc.ok {
			t.Error(day)
		}
	}
	p.Personal = &Template{Days: []int{0}, Hours: Hours{"08:00", "16:00"}, ByDay: map[int]Hours{0: {"13:00", "19:00"}}}
	if c.Available(p, time.Date(2026, 3, 30, 12, 0, 0, 0, loc)) || !c.Available(p, time.Date(2026, 3, 30, 17, 0, 0, 0, loc)) {
		t.Fatal("personal hours ignored")
	}
}
func TestValidateCalendar(t *testing.T) {
	c := Default("2026-01-01")
	users := map[int64]api.WorkforceUser{7: {ID: 7, Role: "employee", Name: "CRM"}}
	c.People = []Employee{{ID: 7, Calendar: true, Name: "Other", Role: "admin"}}
	if err := c.Validate(users); err != nil || c.People[0].Name != "CRM" || c.People[0].Role != "employee" {
		t.Fatal(c, err)
	}
	c.People[0].Exceptions["2026-02-31"] = Shift{Type: "off"}
	if c.Validate(users) == nil {
		t.Fatal("invalid date")
	}
	c.People[0].Exceptions = nil
	c.People = append(c.People, c.People[0])
	if c.Validate(users) == nil {
		t.Fatal("duplicate")
	}
	if ValidHours("09:00", "09:00") || ValidHours("24:00", "09:00") || ValidDays([]int{0, 0}) {
		t.Fatal("invalid template")
	}
}
