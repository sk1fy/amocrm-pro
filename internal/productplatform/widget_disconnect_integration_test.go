package productplatform_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	"github.com/sk1fy/amocrm-pro/internal/productplatform"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

// Hook the signature check to reproduce OAuth committing between the
// first snapshot of the installation and acquisition of its row lock.
type disconnectRaceCipher struct {
	oauth.Cipher
	beforeLock func()
}

func (c disconnectRaceCipher) Open(version int, data, aad []byte) ([]byte, error) {
	c.beforeLock()
	return c.Cipher.Open(version, data, aad)
}

type disconnectGateway struct {
	oauth.OAuthGateway
	account    int64
	probeErr   error
	refreshErr error
	probe      func(string) error
	refresh    func() (oauth.Token, error)
	check      func(string) (amocrm.WidgetCheck, error)
}

func (g disconnectGateway) GetAccount(_ context.Context, _, token string) (oauth.Account, error) {
	if g.probe != nil {
		return oauth.Account{ID: g.account}, g.probe(token)
	}
	return oauth.Account{ID: g.account}, g.probeErr
}

func (g disconnectGateway) Refresh(context.Context, string, string, string, string, string) (oauth.Token, error) {
	if g.refresh != nil {
		return g.refresh()
	}
	return oauth.Token{}, g.refreshErr
}

func (g disconnectGateway) CheckWidget(_ context.Context, _, _, client string) (amocrm.WidgetCheck, error) {
	if g.check != nil {
		return g.check(client)
	}
	return amocrm.WidgetCheck{State: amocrm.WidgetStateActive, Version: "1.0.0", Reason: "active_true"}, nil
}

func TestWidgetDisconnectAppearsInManagerInstallations(t *testing.T) {
	ownerDSN, jobsDSN := os.Getenv("PLATFORM_TEST_OWNER_DSN"), os.Getenv("PLATFORM_TEST_JOBS_DSN")
	if ownerDSN == "" || jobsDSN == "" {
		t.Skip("requires local Core and Platform databases")
	}
	ctx := t.Context()
	core := testkit.Postgres(t)
	testkit.Reset(t, core)
	owner, err := storage.Open(ctx, ownerDSN, storage.Owner, 2)
	require(t, err)
	defer owner.Close()
	writer, err := storage.Open(ctx, jobsDSN, storage.Jobs, 2)
	require(t, err)
	defer writer.Close()

	keys, err := cryptox.NewKeyRing(map[int][]byte{1: bytes.Repeat([]byte{3}, 32)}, 1)
	require(t, err)
	store := oauth.NewStore(core, keys)
	store.SetInstallPolicy(func(context.Context, uuid.UUID) (bool, error) { return true, nil })
	inbox := productplatform.NewLifecycleStore(writer)
	for index, code := range []string{"rkrs_compact_fields", "rkrs_client_avatar", "rkrs_dynamic_fields"} {
		t.Run(code, func(t *testing.T) {
			const secret = "synthetic-disconnect-test-secret"
			client := uuid.NewString()
			integration, err := store.EnsureIntegration(ctx, oauth.IntegrationInput{
				Code: code, ClientID: client, ClientSecret: secret,
				RedirectURI: "https://core.test/oauth/amocrm/callback", WebhookEvents: []string{},
			})
			require(t, err)
			_, err = core.Exec(ctx, `INSERT INTO platform_lifecycle_integrations(integration_id,product_code,auto_enroll)
				VALUES($1,$2,true)`, integration.ID, code)
			require(t, err)
			product := uuid.New()
			_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.products(id,code,display_name,line)
				VALUES($1,$2,'Тестовый виджет','FREE')`, product, "fixture-disconnect-"+product.String())
			require(t, err)
			_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.product_trial_revisions(product_id,version,rule) VALUES($1,1,'none')`, product)
			require(t, err)
			_, err = owner.Exec(ctx, `UPDATE platform_lifecycle.products
				SET catalog_version=1,catalog_policy_version=1,availability='active',links='[]' WHERE id=$1`, product)
			require(t, err)
			_, err = owner.Exec(ctx, `INSERT INTO platform_lifecycle.integrations(id,product_id) VALUES($1,$2)`, integration.ID, product)
			require(t, err)

			accountID := int64(617700 + index)
			widgetState := amocrm.WidgetCheck{State: amocrm.WidgetStateActive, Version: "1.0.0", Reason: "active_true"}
			widgetCheck := func(string) (amocrm.WidgetCheck, error) { return widgetState, nil }
			save := func() oauth.InstallationResult {
				t.Helper()
				result, err := store.SaveInstallation(ctx, integration, oauth.Account{ID: accountID},
					"disconnect-fixture.amocrm.ru", credential())
				require(t, err)
				return result
			}
			installation := save()
			fallback, err := store.EnsureIntegration(ctx, oauth.IntegrationInput{
				Code: fmt.Sprintf("fixture-fallback-%d", index), ClientID: uuid.NewString(),
				ClientSecret: "synthetic-fallback-secret", RedirectURI: "https://core.test/oauth/amocrm/callback",
				WebhookEvents: []string{},
			})
			require(t, err)
			_, err = core.Exec(ctx, `INSERT INTO platform_lifecycle_integrations (integration_id,product_code,auto_enroll) VALUES ($1,$2,true)`, fallback.ID, fallback.Code)
			require(t, err)
			_, err = store.SaveInstallation(ctx, fallback, oauth.Account{ID: accountID},
				"disconnect-fixture.amocrm.ru", oauth.Token{
					AccessToken: "candidate-access", RefreshToken: "candidate-refresh", ExpiresIn: 7200,
				})
			require(t, err)
			deliver := func(sequence int64) {
				t.Helper()
				var body []byte
				require(t, core.QueryRow(ctx, `SELECT body FROM platform_lifecycle_ledger
					WHERE installation_id=$1 AND sequence=$2`, installation.ID, sequence).Scan(&body))
				_, err := inbox.Record(ctx, body)
				require(t, err)
			}
			deliver(1)

			accountText := strconv.FormatInt(accountID, 10)
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte(client + "|" + accountText))
			signature := hex.EncodeToString(mac.Sum(nil))
			handler := oauth.NewDisconnectHandler(store)
			send := func(signature string, want int) {
				t.Helper()
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/disconnect?client_uuid="+
					client+"&account_id="+accountText+"&signature="+signature, nil))
				if w.Code != want {
					t.Fatalf("disconnect status = %d, want %d", w.Code, want)
				}
			}
			audit := func(action string, n int) {
				t.Helper()
				assertCount(t, ctx, core, n, `SELECT count(*) FROM audit_log WHERE installation_id=$1 AND action=$2`, installation.ID, action)
			}
			known := client
			client = uuid.NewString()
			send(signature, http.StatusForbidden)
			client = known
			send(hex.EncodeToString(make([]byte, sha256.Size)), http.StatusForbidden)
			assertCount(t, ctx, core, 0, `SELECT count(*) FROM jobs WHERE installation_id=$1 AND type=$2`, installation.ID, oauth.DisconnectJobType)
			audit("disconnect.received", 0)
			send(signature, http.StatusAccepted)
			send(signature, http.StatusAccepted)
			audit("disconnect.received", 2)
			assertCount(t, ctx, core, 1, `SELECT count(*) FROM jobs WHERE installation_id=$1 AND type=$2`, installation.ID, oauth.DisconnectJobType)
			jobForSequence := func(sequence string) jobs.Job {
				t.Helper()
				var id uuid.UUID
				require(t, core.QueryRow(ctx, `SELECT id FROM jobs WHERE installation_id=$1 AND type=$2 AND resource_id=$3 ORDER BY created_at DESC,id DESC LIMIT 1`,
					installation.ID, oauth.DisconnectJobType, sequence).Scan(&id))
				job, err := jobs.NewStore(core).GetForInstallation(ctx, id, installation.ID)
				require(t, err)
				return job
			}

			stale := jobForSequence("1")
			// A dead attempt must be observable even after restarting the worker.
			// A subsequent authorization makes the old warning obsolete.
			reviewCount := func(want float64) {
				t.Helper()
				collector, err := jobs.NewServiceBacklogCollector(core, 3*time.Second)
				require(t, err)
				registry := prometheus.NewRegistry()
				registry.MustRegister(collector)
				families, err := registry.Gather()
				require(t, err)
				for _, family := range families {
					if family.GetName() != "amocrm_jobs_service_backlog" {
						continue
					}
					for _, metric := range family.Metric {
						for _, label := range metric.Label {
							if label.GetName() == "kind" && label.GetValue() == "review" {
								if n := metric.GetGauge().GetValue(); n != want {
									t.Fatalf("unresolved disconnects: %v, want %v", n, want)
								}
								return
							}
						}
					}
				}
				t.Fatal("missing disconnect review metric")
			}
			_, err = core.Exec(ctx, `UPDATE jobs SET status='processing',attempts=max_attempts,locked_by='fixture',locked_until=now()+interval '1 minute' WHERE id=$1`, stale.ID)
			require(t, err)
			stale.Attempts = stale.MaxAttempts
			_, err = jobs.NewStore(core).FailWithObserver(ctx, stale, "fixture", jobs.Failure{Retryable: true, Code: "disconnect_unconfirmed"}, 0, oauth.DisconnectFailure)
			require(t, err)
			audit("disconnect.review", 1)
			reviewCount(1)
			save()
			reviewCount(0)
			deliver(2)
			denied := &amocrm.APIError{Kind: amocrm.ErrorUnauthorized, StatusCode: http.StatusUnauthorized}
			revoked := &amocrm.APIError{Kind: amocrm.ErrorValidation, StatusCode: http.StatusBadRequest, InvalidRefreshToken: true}
			if code == "rkrs_dynamic_fields" {
				revoked = &amocrm.APIError{Kind: amocrm.ErrorUnauthorized, StatusCode: 401, InvalidRefreshToken: true}
			}
			worker := oauth.NewDisconnectJobHandler(store, disconnectGateway{
				account: accountID, probeErr: denied, refreshErr: revoked, check: widgetCheck,
			})
			outcome, err := worker(ctx, stale)
			if string(outcome) != `{"outcome":"superseded"}` {
				t.Fatalf("unexpected disconnect outcome %s (%v)", outcome, err)
			}
			require(t, err)
			assertCount(t, ctx, core, 0, `SELECT count(*) FROM platform_lifecycle_ledger WHERE installation_id=$1
				AND reason='amo_disconnect_confirmed'`, installation.ID)

			send(signature, http.StatusAccepted)
			job := jobForSequence("2")
			healthy := oauth.NewDisconnectJobHandler(store, disconnectGateway{account: accountID, check: widgetCheck})
			job.Attempts = 4
			outcome, err = healthy(ctx, job)
			if string(outcome) != `{"outcome":"access_retained","reason":"active_true"}` {
				t.Fatalf("unexpected disconnect outcome %s (%v)", outcome, err)
			}
			require(t, err)
			assertCount(t, ctx, owner, 1, `SELECT count(*) FROM platform_manager.installation_directory
				WHERE installation_id=$1 AND closed_at IS NULL`, installation.ID)

			removalSequence := int64(3)
			if code == "rkrs_compact_fields" {
				// A 401 for a cached access token must leave the installation open
				// when a refresh succeeds and amoCRM accepts the new token.
				var checked []string
				refreshCalls := 0
				recovered := oauth.NewDisconnectJobHandler(store, disconnectGateway{
					account: accountID, check: widgetCheck,
					probe: func(token string) error {
						checked = append(checked, token)
						if token == "local-test-access" {
							return denied
						}
						return nil
					},
					refresh: func() (oauth.Token, error) {
						refreshCalls++
						token := credential()
						token.AccessToken = "fixture-access-after-refresh"
						return token, nil
					},
				})
				_, err = recovered(ctx, job)
				require(t, err)
				if refreshCalls != 1 || len(checked) != 2 || checked[1] != "fixture-access-after-refresh" {
					t.Fatalf("expected one refresh and a probe with its new token, got %d refreshes and %d probes", refreshCalls, len(checked))
				}
				stillUnauthorized := oauth.NewDisconnectJobHandler(store, disconnectGateway{
					account: accountID, probeErr: denied, check: widgetCheck,
					refresh: func() (oauth.Token, error) { return credential(), nil },
				})
				outcome, err = stillUnauthorized(ctx, job)
				if err != nil || string(outcome) != `{"outcome":"review","reason":"widget_active_ambiguous_unauthorized"}` {
					t.Fatalf("active widget with rejected account probe should stay installed, got %s (%v)", outcome, err)
				}
				assertCount(t, ctx, core, 0, `SELECT count(*) FROM platform_lifecycle_ledger WHERE installation_id=$1
					AND reason='amo_disconnect_confirmed'`, installation.ID)

				inFlight := oauth.NewDisconnectJobHandler(store, disconnectGateway{
					account: accountID, probeErr: denied, check: widgetCheck,
					refresh: func() (oauth.Token, error) {
						save()
						return oauth.Token{}, revoked
					},
				})
				_, err = inFlight(ctx, job)
				require(t, err)
				deliver(3)
				assertCount(t, ctx, owner, 1, `SELECT count(*) FROM platform_manager.installation_directory
					WHERE installation_id=$1 AND closed_at IS NULL`, installation.ID)
				send(signature, http.StatusAccepted)
				job = jobForSequence("3")
				removalSequence++

				// Deliver a new hook while the last healthy probe is still
				// processing. Completing that probe must leave the new job queued.
				const workerID = "fixture-disconnect-worker"
				_, err = core.Exec(ctx, `UPDATE jobs SET status='processing',attempts=4,locked_by=$2,
					locked_until=now()+interval '1 minute' WHERE id=$1`, job.ID, workerID)
				require(t, err)
				job.Attempts = 4
				result, err := healthy(ctx, job)
				require(t, err)
				send(signature, http.StatusAccepted)
				send(signature, http.StatusAccepted)
				require(t, jobs.NewStore(core).Complete(ctx, job, workerID, result, 0))
				assertCount(t, ctx, core, 1, `SELECT count(*) FROM jobs
					WHERE installation_id=$1 AND type=$2 AND resource_id='3' AND status='queued'`,
					installation.ID, oauth.DisconnectJobType)
				followUp := jobForSequence("3")
				if followUp.ID == job.ID {
					t.Fatal("new notification did not get a separate check")
				}
				job = followUp
			}

			if code == "rkrs_client_avatar" {
				_, err = core.Exec(ctx, `UPDATE oauth_credentials SET expires_at=now()-interval '1 minute'
					WHERE installation_id=$1`, installation.ID)
				require(t, err)
				_, err = core.Exec(ctx, `UPDATE installations SET status='reauth_required' WHERE id=$1`, installation.ID)
				require(t, err)
				invalid := &amocrm.APIError{Kind: amocrm.ErrorValidation, StatusCode: http.StatusBadRequest}
				pending := oauth.NewDisconnectJobHandler(store, disconnectGateway{account: accountID, refreshErr: invalid, check: widgetCheck})
				outcome, err = pending(ctx, job)
				if err != nil || string(outcome) != `{"outcome":"review","reason":"widget_active_ambiguous_response"}` {
					t.Fatalf("generic refresh failure was treated as a successful verification: %s (%v)", outcome, err)
				}
				invalid.InvalidRefreshToken = true
				invalid.Category = amocrm.OAuthCategoryInvalidGrant
				worker = oauth.NewDisconnectJobHandler(store, disconnectGateway{account: accountID, refreshErr: invalid, check: widgetCheck})
			}

			widgetState = amocrm.WidgetCheck{State: amocrm.WidgetStateInactive, Reason: "active_false"}
			diagnostic, err := worker(ctx, job)
			require(t, err)
			if string(diagnostic) != `{"outcome":"review","reason":"active_false"}` {
				t.Fatalf("unapproved closing decision: %s", diagnostic)
			}
			assertCount(t, ctx, core, 0, `SELECT count(*) FROM installations WHERE id=$1 AND status='uninstalled'`, installation.ID)
			// Exercise the separate domain transition using a confirmed fixture.
			// The production diagnostic worker must not invoke this operation.
			confirmedFixture := func(ctx context.Context, job jobs.Job) ([]byte, error) {
				var version int64
				err := core.QueryRow(ctx, `SELECT token_version FROM oauth_credentials WHERE installation_id=$1`, installation.ID).Scan(&version)
				if err != nil {
					return nil, err
				}
				sequence, err := strconv.ParseInt(*job.ResourceID, 10, 64)
				if err != nil {
					return nil, err
				}
				_, err = corelifecycle.NewStore(core).ConfirmDisconnectAt(ctx, installation.ID, corelifecycle.DisconnectConfirmation{
					Sequence: sequence, Generation: 1, TokenVersion: version, Evidence: job.ID, ReceivedAt: job.CreatedAt, HookReason: "integration_uninstalled"})
				if err != nil {
					return nil, err
				}
				return worker(ctx, job)
			}
			if code == "rkrs_dynamic_fields" {
				// Failure to write history must roll back the whole removal.
				_, err = core.Exec(ctx, `ALTER TABLE audit_log ADD CONSTRAINT test_reject_disconnect
					CHECK(action <> 'installation.uninstall') NOT VALID`)
				require(t, err)
				_, failed := confirmedFixture(ctx, job)
				_, err = core.Exec(ctx, `ALTER TABLE audit_log DROP CONSTRAINT test_reject_disconnect`)
				require(t, err)
				if failed == nil {
					t.Fatal("removal committed without audit")
				}
				assertCount(t, ctx, core, 1, `SELECT count(*) FROM installations WHERE id=$1 AND status='reauth_required'`, installation.ID)
				assertCount(t, ctx, core, 0, `SELECT count(*) FROM platform_lifecycle_ledger WHERE evidence_id=$1`, job.ID)
			}
			receivedAt := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Microsecond)
			_, err = core.Exec(ctx, `UPDATE jobs SET created_at=$2 WHERE id=$1`, job.ID, receivedAt)
			require(t, err)
			job.CreatedAt = receivedAt
			outcome, err = confirmedFixture(ctx, job)
			if string(outcome) != `{"outcome":"confirmed"}` {
				t.Fatalf("unexpected disconnect outcome %s (%v)", outcome, err)
			}
			require(t, err)
			replayed, err := worker(ctx, job)
			require(t, err)
			if !bytes.Equal(replayed, outcome) {
				t.Fatalf("replay changed outcome: %s", replayed)
			}
			var removalEventSequence int64
			require(t, core.QueryRow(ctx, `SELECT max(sequence) FROM platform_lifecycle_ledger
				WHERE installation_id=$1`, installation.ID).Scan(&removalEventSequence))
			removalSequence = removalEventSequence
			send(signature, http.StatusAccepted)
			for seq := int64(1); seq <= removalSequence; seq++ {
				deliver(seq)
			}
			deliver(removalSequence)
			var removedAt, receivedStored time.Time
			var checkID uuid.UUID
			require(t, owner.QueryRow(ctx, `SELECT closed_at,disconnect_received_at,disconnect_check_id
				FROM platform_lifecycle.episodes WHERE installation_id=$1 AND generation=1`, installation.ID).Scan(&removedAt, &receivedStored, &checkID))
			if !removedAt.After(job.CreatedAt) {
				t.Fatalf("confirmation time %s was not separated from receipt time %s", removedAt, job.CreatedAt)
			}
			if !receivedStored.Equal(job.CreatedAt) || checkID != job.ID {
				t.Fatalf("stored disconnect receipt/check = %s/%s, want %s/%s", receivedStored, checkID, job.CreatedAt, job.ID)
			}
			var historyReceived time.Time
			var historyCheck uuid.UUID
			require(t, owner.QueryRow(ctx, `SELECT received_at,check_id FROM platform_lifecycle.history
				WHERE event_id=(SELECT event_id FROM platform_lifecycle.inbox WHERE installation_id=$1 AND sequence=$2)`,
				installation.ID, removalSequence).Scan(&historyReceived, &historyCheck))
			if !historyReceived.Equal(job.CreatedAt) || historyCheck != job.ID {
				t.Fatalf("Platform history lost receipt/check: %s/%s", historyReceived, historyCheck)
			}
			audit("installation.uninstall", 1)
			audit("disconnect.already_closed", 1)
			if code == "rkrs_dynamic_fields" {
				// Simulate a crash after the removal committed on the last attempt.
				_, err = core.Exec(ctx, `UPDATE jobs SET status='processing',attempts=max_attempts,locked_by='lost',
					locked_until=now()-interval '1 second' WHERE id=$1`, job.ID)
				require(t, err)
				_, err = jobs.NewStore(core).ClaimWithObserver(ctx, "reaper", 1, 100, time.Minute, oauth.DisconnectFailure)
				require(t, err)
				assertCount(t, ctx, core, 1, `SELECT count(*) FROM jobs WHERE id=$1 AND status='dead'`, job.ID)
				audit("installation.uninstall", 1)
				audit("disconnect.review", 1) // only the earlier, unrelated failure
			}
			provider := oauth.NewTokenProvider(core, keys, disconnectGateway{})
			if _, err := provider.Token(ctx, installation.ID); err == nil {
				t.Fatal("closed installation still issued a token")
			}
			widgetState = amocrm.WidgetCheck{State: amocrm.WidgetStateActive, Version: "1.0.0", Reason: "active_true"}
			reinstalled := save()
			if reinstalled.ID != installation.ID {
				t.Fatal("installation identity changed")
			}
			if _, err := provider.Token(ctx, installation.ID); err != nil {
				t.Fatal(err)
			}
			deliver(removalSequence + 1)
			assertCount(t, ctx, owner, 1, `SELECT count(*) FROM platform_manager.installation_directory
				WHERE installation_id=$1 AND lifecycle='current' AND kind='reinstall'`, installation.ID)
			assertCount(t, ctx, owner, 1, `SELECT count(*) FROM platform_lifecycle.episodes WHERE installation_id=$1 AND closed_at=$2`, installation.ID, removedAt)

			// The same signature can arrive after a reinstall. The current
			// grant still works, so this must not close the new episode.
			send(signature, http.StatusAccepted)
			late := jobForSequence(strconv.FormatInt(removalSequence+1, 10))
			late.Attempts = 4
			_, err = core.Exec(ctx, `UPDATE jobs SET status='processing',attempts=4,locked_by='fixture',locked_until=now()+interval '1 minute' WHERE id=$1`, late.ID)
			require(t, err)
			result, err := healthy(ctx, late)
			require(t, err)
			require(t, jobs.NewStore(core).CompleteWithObserver(ctx, late, "fixture", result, 0, oauth.DisconnectCompletion))
			audit("disconnect.access_retained", 1)

			// Reauthorization during the probe must win even if the old
			// request reports 401 and the provider returns the new grant.
			send(signature, http.StatusAccepted)
			concurrent := jobForSequence(strconv.FormatInt(removalSequence+1, 10))
			calls := 0
			racing := oauth.NewDisconnectJobHandler(store, disconnectGateway{account: accountID, probe: func(string) error {
				calls++
				if calls == 1 {
					save()
				}
				return denied
			}})
			result, err = racing(ctx, concurrent)
			require(t, err)
			if calls != 1 || string(result) != `{"outcome":"superseded"}` {
				t.Fatalf("old check used new grant: calls=%d result=%s", calls, result)
			}
			_, err = core.Exec(ctx, `UPDATE jobs SET status='processing',attempts=1,locked_by='fixture',locked_until=now()+interval '1 minute' WHERE id=$1`, concurrent.ID)
			require(t, err)
			concurrent.Attempts = 1
			require(t, jobs.NewStore(core).CompleteWithObserver(ctx, concurrent, "fixture", result, 0, oauth.DisconnectCompletion))
			audit("disconnect.superseded", 1)
			if code == "rkrs_dynamic_fields" {
				handler = oauth.NewDisconnectHandler(oauth.NewStore(core, disconnectRaceCipher{Cipher: keys, beforeLock: func() { save() }}))
				send(signature, http.StatusAccepted)
				audit("disconnect.superseded", 2)
				assertCount(t, ctx, core, 0, `SELECT count(*) FROM jobs WHERE installation_id=$1 AND type='oauth.disconnect'
					AND resource_id=(SELECT sequence::text FROM platform_lifecycle_cursors WHERE installation_id=$1)`, installation.ID)

				// A known legacy installation without a cursor needs review.
				handler = oauth.NewDisconnectHandler(store)
				var legacy uuid.UUID
				require(t, core.QueryRow(ctx, `INSERT INTO installations(integration_id,account_id,account_domain,status)
					VALUES($1,617799,'fixture-legacy.amocrm.test','active') RETURNING id`, integration.ID).Scan(&legacy))
				accountText = "617799"
				mac.Reset()
				mac.Write([]byte(client + "|" + accountText))
				send(hex.EncodeToString(mac.Sum(nil)), http.StatusAccepted)
				assertCount(t, ctx, core, 1, `SELECT count(*) FROM audit_log WHERE installation_id=$1 AND action='disconnect.review'`, legacy)
				assertCount(t, ctx, core, 0, `SELECT count(*) FROM jobs WHERE installation_id=$1 AND type='oauth.disconnect'`, legacy)
				assertCount(t, ctx, core, 1, `SELECT count(*) FROM installations WHERE id=$1 AND status='active'`, legacy)
			}
			audit("installation.uninstall", 1)
			assertCount(t, ctx, core, 1, `SELECT count(*) FROM installations WHERE id=$1 AND status='active'`, installation.ID)
			assertCount(t, ctx, core, 1, `SELECT count(*) FROM platform_lifecycle_cursors WHERE installation_id=$1 AND NOT closed AND generation=2`, installation.ID)
		})
	}
}
