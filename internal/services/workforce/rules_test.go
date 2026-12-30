package workforce

import (
	"encoding/json"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"testing"
	"time"
)

func sampleRules() (Rules, api.WorkforceReferences) {
	r := Rules{Preferences: Preferences{Order: "old"}, Groups: []Group{
		{ID: 1, Name: "Main", PipelineID: 4, StageID: 5, Active: true, Order: "old", Users: []int64{7}, Managers: []int64{8}, Members: map[int64]Member{7: {Enabled: true, Max: 2, Period: "month", Limit: 5}}},
	}}
	ref := api.WorkforceReferences{Users: []api.WorkforceUser{{ID: 7, Name: "User", GroupID: 12}, {ID: 8, GroupID: 12, Role: "employee"}}, Pipelines: []api.WorkforcePipeline{{ID: 4, Name: "Pipeline", Stages: []api.WorkforceStage{{ID: 5, Name: "Stage"}}}}}
	return r, ref
}
func TestRulesValidationAndRouteConflicts(t *testing.T) {
	rules, ref := sampleRules()
	if err := rules.Validate(ref); err != nil {
		t.Fatal(err)
	}
	g := rules.Groups[0]
	if g.Members[7].Name != "User" || g.Pipeline != "Pipeline" || g.StageName != "Stage" {
		t.Fatal("did not resolve real names")
	}
	g.Name = "Second"
	g.ID = 2
	rules.Groups = append(rules.Groups, g)
	if rules.Validate(ref) == nil {
		t.Fatal("two active writers for one stage")
	}
	rules.Groups[1].Active = false
	if err := rules.Validate(ref); err != nil {
		t.Fatal(err)
	}
	rules.Groups[1].StageID = 666
	if rules.Validate(ref) == nil {
		t.Fatal("accepted unknown destination")
	}
	if decode([]byte(`{"groups":[],"owner_id":"injected"}`), &rules) == nil {
		t.Fatal("unknown configuration field")
	}
}
func TestWorkingWindowAndMissingShift(t *testing.T) {
	r, ref := sampleRules()
	g := &r.Groups[0]
	g.Hours = true
	g.Days = []int{0}
	g.Start = "09:00"
	g.End = "19:00"
	g.Linked = true
	g.Plans = map[string]map[int64]int{"2026-12-21": {7: 0}}
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	if err := r.Validate(ref); err != nil {
		t.Fatal(err)
	}
	users := Users(ref)
	shifts := map[int64]bool{7: true}
	if r.Policies(now, nil, users, nil)[0].Open {
		t.Fatal("linked group fell back to standalone")
	}
	policy := r.Policies(now, nil, users, shifts)[0]
	if !policy.Open || policy.Choose(0, 9, nil).UserID != 0 {
		t.Fatal("zero plan ignored")
	}
	g.Plans = nil
	if r.Policies(now, nil, users, shifts)[0].Choose(0, 9, nil).UserID != 7 {
		t.Fatal("on-shift user skipped")
	}
	if r.Policies(now.Add(10*time.Hour), nil, users, shifts)[0].Open {
		t.Fatal("end boundary")
	}
	g.Linked = false
	if r.Policies(now, nil, users, nil)[0].Choose(0, 9, nil).UserID != 7 {
		t.Fatal("independent group requires second product")
	}
}
func TestManagerCanOnlyEditOwnGroup(t *testing.T) {
	r, ref := sampleRules()
	users := Users(ref)
	for _, edit := range []func(*Group){
		func(g *Group) { g.StageID++ }, func(g *Group) { g.Name = "other" }, func(g *Group) { g.Managers = []int64{8, 7} }, func(g *Group) { g.Users = []int64{11} },
	} {
		var next Rules
		data, _ := json.Marshal(r)
		if err := json.Unmarshal(data, &next); err != nil {
			t.Fatal(err)
		}
		edit(&next.Groups[0])
		if _, err := r.Merge(users[8], users, next); err == nil {
			t.Fatal("accepted unauthorized changes", next)
		}
	}
}
