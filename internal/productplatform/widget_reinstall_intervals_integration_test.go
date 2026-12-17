package productplatform

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
)

func TestWidgetReinstallIntervalsKeepSingleEpisodeAndDealWithControlledTime(t *testing.T) {
	ownerDSN, jobsDSN := os.Getenv("PLATFORM_TEST_OWNER_DSN"), os.Getenv("PLATFORM_TEST_JOBS_DSN")
	if ownerDSN == "" || jobsDSN == "" {
		t.Skip("requires a disposable migrated Platform database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, ownerDSN, storage.Owner, 1)
	mustManager(t, err)
	defer owner.Close()
	jobsPool, err := storage.Open(ctx, jobsDSN, storage.Jobs, 1)
	mustManager(t, err)
	defer jobsPool.Close()

	pilot := managerPilot{ctx: ctx, owner: owner}
	pilot.fixture(t)
	lifecycle := NewLifecycleStore(jobsPool)
	sequence := int64(0)
	record := func(kind wire.Kind, generation int64, at time.Time, source, id string) wire.Event {
		sequence++
		event := wire.Event{
			Version: 1, ID: uuid.MustParse(id), Kind: kind, Installation: pilot.installation,
			Integration: pilot.integration, Account: "9007199254740993", Sequence: sequence,
			Generation: generation, OccurredAt: at, Evidence: wire.Evidence{ID: uuid.New(), Source: source},
		}
		if source == "core_uninstall" {
			event.Evidence.Source = "core_uninstall"
		}
		raw, err := json.Marshal(event)
		mustManager(t, err)
		_, err = lifecycle.Record(ctx, raw)
		mustManager(t, err)
		return event
	}
	installed := record(wire.Installed, 1, pilot.opened, "core_oauth", uuid.NewString())
	var firstEpisode uuid.UUID
	mustManager(t, owner.QueryRow(ctx, `SELECT id FROM platform_lifecycle.episodes
		WHERE installation_id=$1 AND generation=1 AND closed_at IS NULL`, pilot.installation).Scan(&firstEpisode))
	var termBefore time.Time
	mustManager(t, owner.QueryRow(ctx, `SELECT valid_until FROM platform_lifecycle.terms
		WHERE account_id=(SELECT account_id FROM platform_lifecycle.account_products WHERE installation_id=$1)
		AND product_id=$2`, pilot.installation, pilot.product).Scan(&termBefore))
	var dealsBefore, dealJobsBefore int
	mustManager(t, owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM platform_manager.installation_deals),
		(SELECT count(*) FROM platform_jobs.jobs WHERE kind='installation.deal')`).Scan(&dealsBefore, &dealJobsBefore))
	_, err = owner.Exec(ctx, `INSERT INTO platform_manager.installation_contacts
		(episode_id,amo_user_id,name,phone,consent_version) VALUES($1,1,'Old contact','+79990000001','contact-v1')`, firstEpisode)
	mustManager(t, err)

	generation := int64(1)
	currentEpisode := firstEpisode
	lastAt := installed.OccurredAt
	for _, interval := range []time.Duration{10 * time.Second, 15 * time.Minute} {
		reconnectedAt := lastAt.Add(30 * time.Second)
		record(wire.Reauthorized, generation, reconnectedAt, "core_oauth", uuid.NewString())
		uninstalledAt := lastAt.Add(time.Minute)
		record(wire.Uninstalled, generation, uninstalledAt, "core_uninstall", uuid.NewString())
		reinstalledAt := uninstalledAt.Add(interval)
		reinstalled := record(wire.Reinstalled, generation+1, reinstalledAt, "core_oauth", uuid.NewString())
		// Duplicate delivery of the same event does not create another episode/history row.
		raw, err := json.Marshal(reinstalled)
		mustManager(t, err)
		receipt, err := lifecycle.Record(ctx, raw)
		mustManager(t, err)
		if receipt.EventID != reinstalled.ID || receipt.State != "recorded" {
			t.Fatalf("duplicate reinstall receipt = %+v", receipt)
		}
		generation++
		var nextEpisode uuid.UUID
		mustManager(t, owner.QueryRow(ctx, `SELECT id FROM platform_lifecycle.episodes
			WHERE installation_id=$1 AND generation=$2 AND closed_at IS NULL`, pilot.installation, generation).Scan(&nextEpisode))
		if nextEpisode == currentEpisode {
			t.Fatalf("interval %s reused removed episode", interval)
		}
		// A subsequent installation must not overwrite a closed episode's
		// own last successful connection, even for the same Core installation.
		for id, want := range map[uuid.UUID]time.Time{currentEpisode: reconnectedAt, nextEpisode: reinstalledAt} {
			item, err := scanManagerInstallation(jobsPool.QueryRow(ctx, `SELECT `+installationColumns+installationFrom+` WHERE inst.id=$1`, id), reinstalledAt, false)
			mustManager(t, err)
			if item.DisconnectReceivedAt != nil || item.Disconnect.ReceivedAt != nil {
				t.Fatal("legacy uninstall without a signal must not manufacture its timestamp")
			}
			if (id == currentEpisode && item.Disconnect.Status != "confirmed") || (id == nextEpisode && item.Disconnect.Status != "not_reported") {
				t.Fatalf("unexpected disconnect for generation %d: %s", item.Generation, item.Disconnect.Status)
			}
			if !item.LastConnectedAt.Equal(want) || !item.FirstInstalledAt.Equal(installed.OccurredAt) {
				t.Fatalf("generation %d: first %v, last %v; want %v, %v", item.Generation, item.FirstInstalledAt, item.LastConnectedAt, installed.OccurredAt, want)
			}
		}
		var contacts, historyRows int
		mustManager(t, owner.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM platform_manager.installation_contacts WHERE episode_id=$1),
			(SELECT count(*) FROM platform_lifecycle.history WHERE event_id=$2)`, nextEpisode, reinstalled.ID).Scan(&contacts, &historyRows))
		if contacts != 0 || historyRows != 1 {
			t.Fatalf("interval %s contacts=%d history=%d", interval, contacts, historyRows)
		}
		var termAfter time.Time
		mustManager(t, owner.QueryRow(ctx, `SELECT valid_until FROM platform_lifecycle.terms
			WHERE account_id=(SELECT account_id FROM platform_lifecycle.account_products WHERE installation_id=$1)
			AND product_id=$2`, pilot.installation, pilot.product).Scan(&termAfter))
		if !termAfter.Equal(termBefore) {
			t.Fatalf("interval %s changed term %s -> %s", interval, termBefore, termAfter)
		}
		var dealsAfter, dealJobsAfter int
		mustManager(t, owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM platform_manager.installation_deals),
			(SELECT count(*) FROM platform_jobs.jobs WHERE kind='installation.deal')`).Scan(&dealsAfter, &dealJobsAfter))
		if dealsAfter != dealsBefore || dealJobsAfter != dealJobsBefore {
			t.Fatalf("interval %s created deal work: %d/%d -> %d/%d", interval, dealsBefore, dealJobsBefore, dealsAfter, dealJobsAfter)
		}
		currentEpisode, lastAt = nextEpisode, reinstalledAt
	}
	// A result for check B can arrive before B's own signal delivery.
	// Its timestamp must not come from check A or from B's completion time.
	signalA, signalB := lastAt.Add(time.Second), lastAt.Add(2*time.Second)
	for i, kind := range []wire.DiagnosticKind{wire.DiagnosticDisconnectReceived, wire.DiagnosticDisconnectReview, wire.DiagnosticDisconnectSuperseded} {
		check := uuid.New()
		received := []*time.Time{&signalA, &signalB, nil}[i]
		event := wire.DiagnosticEvent{Version: 1, ID: uuid.New(), Account: installed.Account, Installation: pilot.installation,
			Integration: pilot.integration, Generation: generation, AuthorizationSequence: sequence, CheckID: &check, Kind: kind,
			OccurredAt: signalA.Add(time.Duration(i) * 2 * time.Second), ReceivedAt: received,
			Evidence: wire.Evidence{ID: uuid.New(), Source: "core_disconnect"}}
		raw, err := json.Marshal(event)
		mustManager(t, err)
		_, err = lifecycle.RecordDiagnostic(ctx, raw)
		mustManager(t, err)
		item, err := scanManagerInstallation(jobsPool.QueryRow(ctx, `SELECT `+installationColumns+installationFrom+` WHERE inst.id=$1`, currentEpisode), time.Now(), false)
		mustManager(t, err)
		got := item.DisconnectReceivedAt
		if item.Disconnect.CheckID == nil || *item.Disconnect.CheckID != check || (received == nil) != (got == nil) || (got != nil && !got.Equal(*received)) {
			t.Fatalf("check %s: got %v, want %v", kind, got, received)
		}
	}
	// A late event from an old generation cannot close the fresh episode.
	late := record(wire.Uninstalled, generation-1, lastAt.Add(time.Second), "core_uninstall", uuid.NewString())
	var reconciliation string
	mustManager(t, owner.QueryRow(ctx, `SELECT reason FROM platform_lifecycle.reconciliation
		WHERE installation_id=$1 AND event_id=$2`, pilot.installation, late.ID).Scan(&reconciliation))
	if reconciliation != "invalid_transition" {
		t.Fatalf("late event reconciliation = %q", reconciliation)
	}
	var open int
	mustManager(t, owner.QueryRow(ctx, `SELECT count(*) FROM platform_lifecycle.episodes WHERE id=$1 AND closed_at IS NULL`, currentEpisode).Scan(&open))
	if open != 1 {
		t.Fatal("late event closed new episode")
	}

	// The inventory can arrive before a matching uninstall event.
	_, err = owner.Exec(ctx, `INSERT INTO platform_manager.core_inventory(
			installation_id,account_id,integration_id,product_id,registered_at,observed_at,
			current,lifecycle_sequence,observation_only,auth_state)
		SELECT c.installation_id,p.account_id,p.integration_id,p.product_id,$2,now(),false,c.sequence,false,'disabled'
		FROM platform_lifecycle.cursors c JOIN platform_lifecycle.account_products p USING(installation_id)
		WHERE c.installation_id=$1`, pilot.installation, pilot.opened)
	mustManager(t, err)
	inventory, err := scanManagerInstallation(jobsPool.QueryRow(ctx, `SELECT `+installationColumns+installationFrom+` WHERE inst.id=$1`, currentEpisode), time.Now(), false)
	mustManager(t, err)
	if inventory.Lifecycle != "removed" || inventory.RemovedAt != nil || inventory.Disconnect.Status != "unknown" {
		t.Fatalf("inventory-only removal: %s %v %s", inventory.Lifecycle, inventory.RemovedAt, inventory.Disconnect.Status)
	}
}
