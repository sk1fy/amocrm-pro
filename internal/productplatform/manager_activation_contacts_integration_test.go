package productplatform

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
)

func TestActivationPhoneAccounts(t *testing.T) {
	ownerDSN, jobsDSN := os.Getenv("PLATFORM_TEST_OWNER_DSN"), os.Getenv("PLATFORM_TEST_JOBS_DSN")
	if ownerDSN == "" || jobsDSN == "" {
		t.Skip("requires a disposable migrated Platform database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	owner, err := storage.Open(ctx, ownerDSN, storage.Owner, 1)
	mustManager(t, err)
	defer owner.Close()
	jobs, err := storage.Open(ctx, jobsDSN, storage.Jobs, 1)
	mustManager(t, err)
	defer jobs.Close()
	pilot := managerPilot{ctx: ctx, owner: owner}
	pilot.fixture(t)

	lifecycle := NewLifecycleStore(jobs)
	for i, event := range []wire.Event{
		{Kind: wire.Installed, Installation: pilot.installation, Integration: pilot.integration, Account: "9007199254740993", Sequence: 1, Generation: 1},
		{Kind: wire.Uninstalled, Installation: pilot.installation, Integration: pilot.integration, Account: "9007199254740993", Sequence: 2, Generation: 1},
		{Kind: wire.Reinstalled, Installation: pilot.installation, Integration: pilot.integration, Account: "9007199254740993", Sequence: 3, Generation: 2},
		{Kind: wire.Installed, Installation: pilot.otherInstallation, Integration: pilot.otherIntegration, Account: "2542", Sequence: 1, Generation: 1},
	} {
		event.Version, event.ID, event.OccurredAt = 1, uuid.New(), pilot.opened.Add(time.Duration(i)*time.Second)
		event.Evidence = wire.Evidence{ID: uuid.New(), Source: "core_oauth"}
		if event.Kind == wire.Uninstalled {
			event.Evidence.Source = "core_uninstall"
		}
		body, err := json.Marshal(event)
		mustManager(t, err)
		_, err = lifecycle.Record(ctx, body)
		mustManager(t, err)
	}
	var historical, other uuid.UUID
	mustManager(t, owner.QueryRow(ctx, `SELECT id FROM platform_manager.installations WHERE installation_id=$1 AND generation=1`, pilot.installation).Scan(&historical))
	mustManager(t, owner.QueryRow(ctx, `SELECT id FROM platform_manager.installations WHERE installation_id=$1`, pilot.otherInstallation).Scan(&other))
	const phone = "+79990000000"
	_, err = owner.Exec(ctx, `
		INSERT INTO platform_manager.installation_contacts(episode_id,amo_user_id,name,phone,consent_version)
		SELECT id,42,'Test Contact',$1,'test' FROM platform_manager.installations`, phone)
	mustManager(t, err)
	actor := managerActor{Subject: uuid.New(), GrantsVersion: 1}
	store := managerStore{pool: jobs}
	queueFilters := installationFilters{Limit: 1}
	queue, nextQueue, err := store.list(ctx, actor, queueFilters, installationSeek{})
	mustManager(t, err)
	var previousQueueSeek, historicalQueueSeek installationSeek
	for {
		if len(queue.Items) != 1 || queue.Items[0].ActivationPhoneAccountCount == nil || *queue.Items[0].ActivationPhoneAccountCount != 2 {
			t.Fatalf("expected two distinct accounts on every queue page: %+v", queue)
		}
		if queue.Items[0].ID == historical {
			historicalQueueSeek = previousQueueSeek
		}
		if nextQueue.Snapshot == uuid.Nil {
			break
		}
		previousQueueSeek = nextQueue
		queue, nextQueue, err = store.list(ctx, actor, queueFilters, nextQueue)
		mustManager(t, err)
	}

	filter, _, err := parseAccountFilters("activation_episode_id=" + historical.String() + "&limit=1")
	mustManager(t, err)
	page, next, err := store.listAccounts(ctx, actor, filter, accountSeek{})
	mustManager(t, err)
	if page.Summary.Total != 2 || page.ActivationPhone == nil || *page.ActivationPhone != phone || next.Snapshot == uuid.Nil {
		t.Fatalf("historical source did not resolve both accounts: %+v", page)
	}
	second, _, err := store.listAccounts(ctx, actor, filter, next)
	mustManager(t, err)
	if second.Summary.Total != 2 || second.ActivationPhone == nil || *second.ActivationPhone != phone || len(second.Items) != 1 {
		t.Fatalf("second page lost activation filter: %+v", second)
	}

	const correctedPhone = "+79990000002"
	_, err = owner.Exec(ctx, `UPDATE platform_manager.installation_contacts SET phone=$2 WHERE episode_id=$1`, historical, correctedPhone)
	mustManager(t, err)
	staleQueue, _, err := store.list(ctx, actor, queueFilters, historicalQueueSeek)
	mustManager(t, err)
	if len(staleQueue.Items) != 1 || staleQueue.Items[0].ID != historical || staleQueue.Items[0].ActivationPhoneAccountCount != nil {
		t.Fatalf("frozen queue must not show a link for a corrected phone: %+v", staleQueue)
	}
	if _, _, err := store.listAccounts(ctx, actor, filter, next); !errors.Is(err, errManagerCursor) {
		t.Fatalf("continuation used a snapshot for the old phone: %v", err)
	}
	corrected, _, err := store.listAccounts(ctx, actor, filter, accountSeek{})
	mustManager(t, err)
	if corrected.Summary.Total != 1 || corrected.ActivationPhone == nil || *corrected.ActivationPhone != correctedPhone {
		t.Fatalf("restart did not apply the corrected phone: %+v", corrected)
	}
	if corrected.QueryHash != page.QueryHash {
		t.Fatal("public query hash depends on the resolved phone")
	}
	_, err = owner.Exec(ctx, `UPDATE platform_manager.installation_contacts SET phone=$2 WHERE episode_id=$1`, historical, phone)
	mustManager(t, err)

	_, err = owner.Exec(ctx, `UPDATE platform_manager.installation_contacts SET phone=$2 WHERE episode_id=$1`, other, "+79990000001")
	mustManager(t, err)
	page, _, err = store.listAccounts(ctx, actor, filter, accountSeek{})
	mustManager(t, err)
	if page.Summary.Total != 1 {
		t.Fatalf("similar phone must not match: %+v", page)
	}
	_, err = owner.Exec(ctx, `UPDATE platform_manager.installation_contacts SET phone=$2 WHERE episode_id=$1`, other, phone)
	mustManager(t, err)
	_, err = owner.Exec(ctx, `DELETE FROM platform_lifecycle.scope WHERE integration_id=$1`, pilot.integration)
	mustManager(t, err)
	if _, _, err := store.listAccounts(ctx, actor, filter, next); !errors.Is(err, errManagerNotFound) {
		t.Fatalf("continuation granted access to revoked source: %v", err)
	}
	filter.ActivationEpisode = &other
	page, _, err = store.listAccounts(ctx, actor, filter, accountSeek{})
	mustManager(t, err)
	if page.Summary.Total != 1 {
		t.Fatalf("invisible episodes increased result count: %+v", page)
	}
}
