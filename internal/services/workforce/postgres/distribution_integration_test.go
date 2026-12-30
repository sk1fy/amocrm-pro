package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	wf "github.com/sk1fy/amocrm-pro/internal/services/workforce"
	d "github.com/sk1fy/amocrm-pro/internal/services/workforce/distribution"
)

func queueStore(t *testing.T) *Store {
	t.Helper()
	ctx := t.Context()
	dsn := os.Getenv("WORKFORCE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set WORKFORCE_TEST_DATABASE_URL to run isolated PostgreSQL tests")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "test_queue_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err = pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	files, err := filepath.Glob("../../../../migrations/workforce/*.up.sql")
	if err != nil || len(files) < 2 {
		t.Fatal(files, err)
	}
	for _, path := range files {
		migration, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = pool.Exec(ctx, string(migration)); err != nil {
			t.Fatal(err)
		}
	}
	return New(pool)
}

func queueScope() api.WorkforceScope {
	return api.WorkforceScope{AccountID: 42, Product: api.DistributionProduct, OwnerID: uuid.New(),
		InstallationID: uuid.New(), IntegrationID: uuid.New(), Generation: 1, AuthorizationSequence: 1}
}

func queueRules(t *testing.T, s *Store, scope api.WorkforceScope, active, newest bool) {
	t.Helper()
	ctx := t.Context()
	old, err := s.Read(ctx, scope.AccountID, scope.Product)
	if err != nil {
		t.Fatal(err)
	}
	m := wf.Member{Enabled: true, Max: 1, Limit: 2, Period: "week"}
	g := wf.Group{ID: 1, PipelineID: 10, StageID: 20, Users: []int64{7, 8}, Members: map[int64]wf.Member{7: m, 8: m}, Active: active, Order: "old"}
	if newest {
		g.Order = "new"
	}
	data, err := json.Marshal(wf.Rules{Groups: []wf.Group{g}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Apply(ctx, wf.Change{
		Command: api.WorkforceCommand{Actor: api.WorkforceActor{Scope: scope, UserID: 44}, ID: uuid.New(), Version: old.Version, Action: "config", Config: data},
		Updated: wf.State{Scope: scope, Timezone: "Europe/Moscow", Config: data, Directory: wf.Directory{7: {ID: 7}, 8: {ID: 8}},
			Enabled: map[int64]time.Time{1: time.Now().Add(-time.Hour)}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func queueEvent(lead int64, at time.Time) api.WorkforceEvent {
	return api.WorkforceEvent{Kind: "add", ID: uuid.New(), LeadID: lead, PipelineID: 10, StatusID: 20, OccurredAt: at, ReceivedAt: time.Now()}
}

func queueBoard(t *testing.T, s *Store, scope api.WorkforceScope) d.Dashboard {
	t.Helper()
	b, err := s.Dashboard(t.Context(), scope, 1, "Europe/Moscow")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDistributionAdmissionAndReentry(t *testing.T) {
	ctx := t.Context()
	s, scope := queueStore(t), queueScope()
	queueRules(t, s, scope, true, true)
	now := time.Now().Add(-time.Minute).Truncate(time.Second)
	old, first, second := queueEvent(100, now.Add(-2*time.Hour)), queueEvent(101, now), queueEvent(102, now.Add(time.Second))
	update := queueEvent(103, now)
	update.Kind = "responsible"
	duplicate := first
	duplicate.ID = uuid.New()
	duplicate.Kind = "status"
	duplicate.OldStatusID = 5
	for _, e := range []api.WorkforceEvent{old, first, first, duplicate, second, update} {
		if err := s.Ingest(ctx, scope, e); err != nil {
			t.Fatal(err)
		}
	}
	changed := first
	changed.LeadID = 300
	if err := s.Ingest(ctx, scope, changed); !errors.Is(err, api.ErrWorkforceConflict) {
		t.Fatal(err)
	}
	if b := queueBoard(t, s, scope); b.Waiting != 2 || b.Queue[0].Lead != 102 {
		t.Fatalf("%+v", b)
	}
	leave := queueEvent(101, now.Add(time.Second))
	leave.Kind, leave.OldStatusID, leave.StatusID = "status", 20, 21
	back := queueEvent(101, now.Add(2*time.Second))
	back.Kind, back.OldStatusID = "status", 21
	for _, e := range []api.WorkforceEvent{leave, back, leave, duplicate} {
		if err := s.Ingest(ctx, scope, e); err != nil {
			t.Fatal(err)
		}
	}
	if b := queueBoard(t, s, scope); b.Waiting != 2 || b.Queue[0].Lead != 101 || len(b.History) != 1 || b.History[0].Kind != "left" {
		t.Fatalf("%+v", b)
	}
	if err := s.PruneDistribution(ctx); err != nil {
		t.Fatal(err)
	}
	other := scope
	other.OwnerID = uuid.New()
	if b := queueBoard(t, s, other); b.Waiting != 0 || len(b.History) != 0 {
		t.Fatal(b)
	}
}

func TestDistributionReservationAndFencing(t *testing.T) {
	ctx := t.Context()
	s, scope := queueStore(t), queueScope()
	queueRules(t, s, scope, true, false)
	if err := s.Ingest(ctx, scope, queueEvent(100, time.Now())); err != nil {
		t.Fatal(err)
	}
	j, ok, err := s.Claim(ctx)
	if err != nil || !ok || j.LeadID != 100 {
		t.Fatal(j, ok, err)
	}
	if _, ok, err = s.Claim(ctx); ok || err != nil {
		t.Fatal("duplicate lease", err)
	}
	lead := api.WorkforceLead{ID: 100, PipelineID: 10, StatusID: 20, ResponsibleUserID: 9, UpdatedAt: time.Now().Unix()}
	j.Intent, err = s.Reserve(ctx, j, lead, map[int64]int{7: 1, 9: 1})
	if err != nil || j.Intent == nil || j.Intent.TargetUserID != 8 {
		t.Fatal(j.Intent, err)
	}
	if ok, err = s.CanDispatch(ctx, j); err != nil || !ok {
		t.Fatal("dispatch failed", err)
	}
	if b := queueBoard(t, s, scope); b.Waiting != 1 || b.Queue[0].Kind != "confirming" || b.Stats[8].Day != 0 {
		t.Fatal(b)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE workforce_rounds SET lease_until=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	reclaimed, ok, err := s.Claim(ctx)
	if err != nil || !ok || reclaimed.Intent == nil || *reclaimed.Intent != *j.Intent {
		t.Fatal(reclaimed, err)
	}
	if err = s.Finish(ctx, j, "assigned"); !errors.Is(err, d.ErrLeaseLost) {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, reclaimed, "assigned"); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, reclaimed, "assigned"); !errors.Is(err, d.ErrLeaseLost) {
		t.Fatal(err)
	}
	b := queueBoard(t, s, scope)
	if b.Waiting != 0 || len(b.History) != 1 || b.Stats[8].Day != 1 || b.Stats[8].Week != 1 || b.Stats[8].Month != 1 || b.Stats[7].Day != 0 {
		t.Fatal(b)
	}
}

type queueCRM struct {
	load  map[int64]int
	state string
	sent  []api.WorkforceAssignment
}

func (c *queueCRM) Observe(_ context.Context, _ api.WorkforceScope, id int64) (api.WorkforceLead, error) {
	return api.WorkforceLead{ID: id, PipelineID: 10, StatusID: 20, UpdatedAt: time.Now().Unix(), ResponsibleUserID: 9}, nil
}
func (c *queueCRM) StageLoad(context.Context, api.WorkforceScope, int64, int64) (map[int64]int, error) {
	return c.load, nil
}
func (c *queueCRM) Assign(_ context.Context, _ api.WorkforceScope, intent api.WorkforceAssignment) (api.WorkforceAssignmentResult, error) {
	c.sent = append(c.sent, intent)
	lead := intent.Expected
	lead.ResponsibleUserID = intent.TargetUserID
	return api.WorkforceAssignmentResult{State: c.state, Lead: lead}, nil
}

func TestDistributionWakeupAndShadow(t *testing.T) {
	ctx := t.Context()
	s, scope := queueStore(t), queueScope()
	queueRules(t, s, scope, true, false)
	crm := &queueCRM{state: "shadow", load: map[int64]int{7: 1, 8: 1, 9: 1}}
	w := d.NewWorker(s, crm, nil)
	tick := func() {
		t.Helper()
		if ok, err := w.Tick(ctx); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	for i := int64(100); i < 102; i++ {
		if err := s.Ingest(ctx, scope, queueEvent(i, time.Now().Add(time.Duration(i-105)*time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	tick()
	if len(crm.sent) != 0 || queueBoard(t, s, scope).Waiting != 2 {
		t.Fatal(crm.sent)
	}
	delete(crm.load, 7)
	update := queueEvent(103, time.Now())
	update.Kind = "responsible"
	if err := s.Ingest(ctx, scope, update); err != nil {
		t.Fatal(err)
	}
	tick()
	b := queueBoard(t, s, scope)
	if len(crm.sent) != 1 || crm.sent[0].TargetUserID != 7 || b.Cursor != 1 || b.Waiting != 1 || b.Stats[7].Day != 0 || b.History[0].Kind != "shadow" {
		t.Fatal(crm.sent, b)
	}
	delete(crm.load, 8)
	crm.state = "assigned"
	tick()
	b = queueBoard(t, s, scope)
	if len(crm.sent) != 2 || crm.sent[1].TargetUserID != 8 || b.Waiting != 0 || b.Stats[8].Day != 1 {
		t.Fatal(crm.sent, b)
	}
}

func TestDistributionPauseRetainsWorkAndFencesDispatch(t *testing.T) {
	ctx := t.Context()
	s, scope := queueStore(t), queueScope()
	queueRules(t, s, scope, true, false)
	if err := s.Ingest(ctx, scope, queueEvent(100, time.Now())); err != nil {
		t.Fatal(err)
	}
	j, ok, err := s.Claim(ctx)
	if err != nil || !ok {
		t.Fatal(j, ok, err)
	}
	lead := api.WorkforceLead{ID: 100, PipelineID: 10, StatusID: 20, ResponsibleUserID: 9, UpdatedAt: time.Now().Unix()}
	j.Intent, err = s.Reserve(ctx, j, lead, map[int64]int{9: 1})
	if err != nil || j.Intent == nil {
		t.Fatal(err)
	}
	queueRules(t, s, scope, false, false)
	if ok, err = s.CanDispatch(ctx, j); ok || !errors.Is(err, d.ErrLeaseLost) {
		t.Fatal(ok, err)
	}
	if err = s.Ingest(ctx, scope, queueEvent(101, time.Now())); err != nil {
		t.Fatal(err)
	}
	if b := queueBoard(t, s, scope); b.Waiting != 1 {
		t.Fatal(b)
	}
	// Only the new lease can resolve the old intent. Core reports no dispatch.
	reclaimed, ok, err := s.Claim(ctx)
	if err != nil || !ok || reclaimed.Intent == nil {
		t.Fatal(reclaimed, ok, err)
	}
	if err = s.Finish(ctx, reclaimed, "expired"); err != nil {
		t.Fatal(err)
	}
	if b := queueBoard(t, s, scope); b.Waiting != 1 || b.Queue[0].Kind != "waiting" {
		t.Fatal(b)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = syncRounds(ctx, tx, scope, nil); !errors.Is(err, api.ErrWorkforceConflict) {
		t.Fatalf("removed pending group: %v", err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// A fresh owner cannot dispatch a previous activation's queue.
	next := scope
	next.OwnerID = uuid.New()
	if err = s.Refresh(ctx, next, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if b := queueBoard(t, s, next); b.Waiting != 0 || len(b.History) > 0 {
		t.Fatal(b)
	}
}

func TestDistributionExitAndReadbackWithoutAcknowledgement(t *testing.T) {
	ctx := t.Context()
	s, scope := queueStore(t), queueScope()
	queueRules(t, s, scope, true, false)
	now := time.Now().Add(-time.Minute)
	if err := s.Ingest(ctx, scope, queueEvent(100, now)); err != nil {
		t.Fatal(err)
	}
	j, ok, err := s.Claim(ctx)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	lead := api.WorkforceLead{ID: 100, PipelineID: 10, StatusID: 20, ResponsibleUserID: 9, UpdatedAt: now.Unix()}
	j.Intent, err = s.Reserve(ctx, j, lead, map[int64]int{9: 1})
	if err != nil || j.Intent == nil {
		t.Fatal(err)
	}
	leave := queueEvent(100, now.Add(time.Second))
	leave.Kind, leave.OldStatusID, leave.StatusID = "status", 20, 21
	if err = s.Ingest(ctx, scope, leave); err != nil {
		t.Fatal(err)
	}
	if ok, err = s.CanDispatch(ctx, j); ok || err != nil {
		t.Fatal(ok, err)
	}
	if err = s.Finish(ctx, j, "expired"); err != nil {
		t.Fatal(err)
	}
	if b := queueBoard(t, s, scope); b.Waiting != 0 || b.History[0].Kind != "left" {
		t.Fatal(b)
	}

	back := queueEvent(100, now.Add(2*time.Second))
	back.Kind, back.OldStatusID = "status", 21
	if err = s.Ingest(ctx, scope, back); err != nil {
		t.Fatal(err)
	}
	crm := &queueCRM{state: "observed_target", load: map[int64]int{9: 1}}
	w := d.NewWorker(s, crm, nil)
	if ok, err = w.Tick(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	b := queueBoard(t, s, scope)
	if b.Waiting != 0 || b.History[0].Kind != "observed_target" || b.Stats[7].Day != 0 || b.Stats[7].Stage != 1 || b.Stats[9].Stage != 0 {
		t.Fatal(b)
	}
}

func TestDistributionCountersIgnorePageLimit(t *testing.T) {
	ctx := t.Context()
	s, scope := queueStore(t), queueScope()
	queueRules(t, s, scope, true, false)
	_, err := s.pool.Exec(ctx, `INSERT INTO workforce_entries(account_id,group_id,owner_id,event_id,lead_id,entered_at,state,user_id,finished_at)
		SELECT $1,1,$2,gen_random_uuid(),n,now(),'assigned',7,now() FROM generate_series(1,211) n`, scope.AccountID, scope.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	b := queueBoard(t, s, scope)
	if len(b.History) != 200 || b.Stats[7].Day != 211 || b.Waiting != 0 {
		t.Fatal(len(b.History), b.Stats)
	}
}

func TestRecipientUnavailableSelectsNextManager(t *testing.T) {
	ctx := t.Context()
	repo, scope := queueStore(t), queueScope()
	queueRules(t, repo, scope, true, false)
	if err := repo.Ingest(ctx, scope, queueEvent(111, time.Now().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	crm := &queueCRM{state: "recipient_unavailable", load: map[int64]int{9: 1}}
	w := d.NewWorker(repo, crm, nil)
	if _, err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if b := queueBoard(t, repo, scope); b.Waiting != 1 || b.Stats[7].Day != 0 || b.Cursor != 0 {
		t.Fatal(b)
	}
	crm.state = "assigned"
	if _, err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	b := queueBoard(t, repo, scope)
	if len(crm.sent) != 2 || crm.sent[0].TargetUserID != 7 || crm.sent[1].TargetUserID != 8 || b.Waiting != 0 || b.Stats[8].Day != 1 || b.Stats[7].Day != 0 {
		t.Fatal(b, crm.sent)
	}
}
