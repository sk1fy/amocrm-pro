package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	wf "github.com/sk1fy/amocrm-pro/internal/services/workforce"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/distribution"
	"github.com/sk1fy/amocrm-pro/internal/services/workforce/schedule"
)

type testWorkforceGateway struct {
	queueCRM
	revoked bool
}

func (g *testWorkforceGateway) Check(_ context.Context, s api.WorkforceScope) error {
	if s.Product == api.ScheduleProduct && g.revoked {
		return api.ErrWorkforceDenied
	}
	return nil
}
func (g *testWorkforceGateway) Directory(ctx context.Context, a api.WorkforceActor) (api.WorkforceReferences, error) {
	return g.Refresh(ctx, a.Scope)
}
func (g *testWorkforceGateway) Refresh(ctx context.Context, s api.WorkforceScope) (api.WorkforceReferences, error) {
	return api.WorkforceReferences{Mode: "shadow", Timezone: "Europe/Moscow",
		Users:     []api.WorkforceUser{{ID: 1, Name: "Admin", Role: "admin"}, {ID: 909, Name: "Павел <b>Р</b>", Role: "employee", GroupID: 7}, {ID: 12111112, Name: "Ольга Ким", Role: "employee", GroupID: 7}, {ID: 8, Name: "Other", Role: "employee", GroupID: 8}},
		Pipelines: []api.WorkforcePipeline{{ID: 827, Name: "Бизнес", Stages: []api.WorkforceStage{{ID: 945, Name: "Новая"}, {ID: 944, Name: "Другая"}}}}}, g.Check(ctx, s)
}
func actor(sc api.WorkforceScope, id int64, action string) api.WorkforceActor {
	return api.WorkforceActor{Scope: sc, UserID: id, Ticket: uuid.New(), Action: action}
}
func command(t *testing.T, sc api.WorkforceScope, id, version int64, action string, v any) api.WorkforceCommand {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return api.WorkforceCommand{ID: uuid.New(), Actor: actor(sc, id, action), Action: action, Config: body, Version: version}
}
func TestWidgetPayloadsAndReceipts(t *testing.T) {
	ctx := t.Context()
	repo := queueStore(t)
	app := wf.New(repo, &testWorkforceGateway{})
	for _, kind := range []string{"schedule", "distribution"} {
		sc := queueScope()
		if kind == "schedule" {
			sc.Product = api.ScheduleProduct
			sc.OwnerID = uuid.Nil
		}
		raw, err := os.ReadFile("testdata/" + kind + ".json")
		if err != nil {
			t.Fatal(err)
		}
		c := command(t, sc, 1, 0, "config", nil)
		if err = json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		c.Version = 0
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if v, e := app.Save(ctx, c); e != nil || v != 1 {
					t.Errorf("%s duplicate %d %v", kind, v, e)
				}
			})
		}
		wg.Wait()
		c.ID = uuid.New()
		if _, err = app.Save(ctx, c); !errors.Is(err, api.ErrWorkforceConflict) {
			t.Fatal("stale version", err)
		}
		view, err := app.Bootstrap(ctx, actor(sc, 1, "bootstrap"))
		if err != nil || view.Version != 1 || !view.IsAdmin || view.Timezone != "Europe/Moscow" {
			t.Fatal(view, err)
		}
		foreign := sc
		foreign.AccountID++
		view, err = app.Bootstrap(ctx, actor(foreign, 1, "bootstrap"))
		if err != nil || view.Version != 0 {
			t.Fatal("cross-account read", view, err)
		}
		foreign = sc
		foreign.Generation++
		foreign.AuthorizationSequence++
		view, err = app.Bootstrap(ctx, actor(foreign, 1, "bootstrap"))
		if err != nil || view.Version != 0 {
			t.Fatal("stale installation", view, err)
		}
	}
}

func TestIndependentAndSharedSchedule(t *testing.T) {
	ctx := t.Context()
	repo := queueStore(t)
	gateway := &testWorkforceGateway{}
	app := wf.New(repo, gateway)
	sc := queueScope()
	calScope := queueScope()
	calScope.Product = api.ScheduleProduct
	calScope.OwnerID = uuid.Nil
	cfg := schedule.Default("2026-01-01")
	cfg.Shared = true
	cfg.Templates[0].Days = []int{0, 1, 2, 3, 4, 5, 6}
	// Keep the only non-working minute far from test execution.
	loc, _ := time.LoadLocation("Europe/Moscow")
	start := time.Now().In(loc).Add(-time.Hour)
	cfg.Templates[0].Hours = schedule.Hours{Start: start.Format("15:04"), End: start.Add(-time.Minute).Format("15:04")}
	cfg.People = []schedule.Employee{{ID: 909, Calendar: true}}
	member := wf.Member{Enabled: true, Limit: 2, Max: 2, Period: "day"}
	group := wf.Group{ID: 1, Name: "One", Users: []int64{909}, Managers: []int64{909}, Members: map[int64]wf.Member{909: member}, PipelineID: 827, StageID: 945, Order: "old", Active: true}
	other := wf.Group{ID: 2, Name: "Two", Users: []int64{8}, Members: map[int64]wf.Member{8: member}, PipelineID: 827, StageID: 944, Order: "old", Active: true}
	rules := wf.Rules{Groups: []wf.Group{group, other}, Preferences: wf.Preferences{Order: "old"}}
	save := func(sc api.WorkforceScope, version int64, action string, v any) {
		t.Helper()
		if got, err := app.Save(ctx, command(t, sc, 1, version, action, v)); err != nil || got != version+1 {
			t.Fatal(action, got, err)
		}
	}
	check := func(link, canUse bool) {
		t.Helper()
		view, err := app.Bootstrap(ctx, actor(sc, 1, "bootstrap"))
		if err != nil || view.ScheduleAvailable != link {
			t.Fatal(view, err)
		}
		if err = app.Refresh(ctx, sc); err != nil {
			t.Fatal(err)
		}
		tx, err := repo.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		ps, err := repo.policies(ctx, tx, sc, time.Now())
		if err != nil || len(ps) != 2 {
			t.Fatal(ps, err)
		}
		a := ps[0].Choose(0, 99, map[int64]distribution.Stats{})
		b := ps[1].Choose(0, 99, map[int64]distribution.Stats{})
		if (a.UserID == 909) != canUse || b.UserID != 8 {
			t.Fatal("unexpected eligible managers", a, b)
		}
	}
	save(sc, 0, "config", rules)
	check(false, true)
	rules.Groups[0].Linked = true
	if _, err := app.Save(ctx, command(t, sc, 1, 1, "config", rules)); !errors.Is(err, api.ErrWorkforceConflict) {
		t.Fatal("unapproved connection", err)
	}
	save(calScope, 0, "config", cfg)
	save(sc, 1, "config", rules)
	check(true, true)
	cfg.People[0].Calendar = false
	save(calScope, 1, "draft", cfg)
	check(true, true)
	view, err := app.Bootstrap(ctx, actor(calScope, 1, "bootstrap"))
	if err != nil || len(view.Draft) == 0 {
		t.Fatal(view, err)
	}
	save(calScope, 2, "publish", cfg)
	check(true, false)
	cfg.People[0].Calendar = true
	save(calScope, 3, "config", cfg)
	gateway.revoked = true
	check(false, false)
	gateway.revoked = false
	cfg.Shared = false
	save(calScope, 4, "config", cfg)
	check(false, false)
	rules.Groups[0].Linked = false
	save(sc, 2, "config", rules)
	check(false, true)

	// Scoped supervisors can only read and edit the group delegated to them.
	view, err = app.Bootstrap(ctx, actor(sc, 909, "bootstrap"))
	if err != nil || view.IsAdmin || !view.CanManage {
		t.Fatal(view, err)
	}
	var limited wf.Rules
	if err = json.Unmarshal(view.Config, &limited); err != nil || len(limited.Groups) != 1 {
		t.Fatal(limited, err)
	}
	limited.Groups[0].Active = false
	if _, err = app.Save(ctx, command(t, sc, 909, 3, "config", limited)); err != nil {
		t.Fatal(err)
	}
	limited.Groups[0].Users = []int64{8}
	limited.Groups[0].Members = map[int64]wf.Member{8: member}
	if _, err = app.Save(ctx, command(t, sc, 909, 4, "config", limited)); !errors.Is(err, api.ErrWorkforceDenied) {
		t.Fatal("department escape", err)
	}
	if _, err = app.Bootstrap(ctx, actor(sc, 8, "bootstrap")); !errors.Is(err, api.ErrWorkforceDenied) {
		t.Fatal("unassigned supervisor", err)
	}
	view, err = app.Bootstrap(ctx, actor(sc, 1, "bootstrap"))
	if err != nil || json.Unmarshal(view.Config, &rules) != nil || len(rules.Groups) != 2 || rules.Groups[0].Active || !rules.Groups[1].Active {
		t.Fatal("manager overwrote the other group")
	}
}

func TestConcurrentIngressDoesNotDuplicateOrCrossAccounts(t *testing.T) {
	ctx := t.Context()
	repo := queueStore(t)
	a, b := queueScope(), queueScope()
	b.AccountID++
	queueRules(t, repo, a, true, false)
	queueRules(t, repo, b, true, false)
	const n = 120
	events := make([]api.WorkforceEvent, n)
	for i := range events {
		events[i] = queueEvent(int64(5000+i), time.Now().Add(-time.Minute))
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for offset := i % 4; offset < len(events); offset += 4 {
				e := events[offset]
				if err := repo.Ingest(ctx, a, e); err != nil {
					t.Error(err)
					return
				}
				if offset%3 == 0 {
					if err := repo.Ingest(ctx, b, e); err != nil {
						t.Error(err)
						return
					}
				}
			}
		})
	}
	wg.Wait()
	if x, y := queueBoard(t, repo, a).Waiting, queueBoard(t, repo, b).Waiting; x != n || y != n/3 {
		t.Fatal(x, y)
	}
}
