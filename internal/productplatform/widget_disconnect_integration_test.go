package productplatform_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	"github.com/sk1fy/amocrm-pro/internal/productplatform"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/storage"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

type disconnectGateway struct {
	oauth.OAuthGateway
	account    int64
	probeErr   error
	refreshErr error
	probe      func(string) error
	refresh    func() (oauth.Token, error)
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
	handler := oauth.NewDisconnectHandler(store)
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
			save := func() oauth.InstallationResult {
				t.Helper()
				result, err := store.SaveInstallation(ctx, integration, oauth.Account{ID: accountID},
					"disconnect-fixture.amocrm.ru", credential())
				require(t, err)
				return result
			}
			installation := save()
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
			send := func(signature string, want int) {
				t.Helper()
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/disconnect?client_uuid="+
					client+"&account_id="+accountText+"&signature="+signature, nil))
				if w.Code != want {
					t.Fatalf("disconnect status = %d, want %d", w.Code, want)
				}
			}
			known := client
			client = uuid.NewString()
			send(signature, http.StatusForbidden)
			client = known
			send(hex.EncodeToString(make([]byte, sha256.Size)), http.StatusForbidden)
			assertCount(t, ctx, core, 0, `SELECT count(*) FROM jobs WHERE installation_id=$1 AND type=$2`, installation.ID, oauth.DisconnectJobType)
			send(signature, http.StatusAccepted)
			send(signature, http.StatusAccepted)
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
			_, err = core.Exec(ctx, `UPDATE jobs SET status='dead',attempts=max_attempts,finished_at=now() WHERE id=$1`, stale.ID)
			require(t, err)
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
				account: accountID, probeErr: denied, refreshErr: revoked,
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
			healthy := oauth.NewDisconnectJobHandler(store, disconnectGateway{account: accountID})
			job.Attempts = 4
			outcome, err = healthy(ctx, job)
			if string(outcome) != `{"outcome":"access_retained"}` {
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
					account: accountID,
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
					account: accountID, probeErr: denied,
					refresh: func() (oauth.Token, error) { return credential(), nil },
				})
				_, err = stillUnauthorized(ctx, job)
				if !errors.Is(err, denied) {
					t.Fatalf("expected the second account probe to remain inconclusive, got %v", err)
				}
				assertCount(t, ctx, core, 0, `SELECT count(*) FROM platform_lifecycle_ledger WHERE installation_id=$1
					AND reason='amo_disconnect_confirmed'`, installation.ID)

				inFlight := oauth.NewDisconnectJobHandler(store, disconnectGateway{
					account: accountID, probeErr: denied,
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
				pending := oauth.NewDisconnectJobHandler(store, disconnectGateway{account: accountID, refreshErr: invalid})
				if _, err = pending(ctx, job); err == nil {
					t.Fatal("generic refresh failure was treated as a successful verification")
				}
				invalid.InvalidRefreshToken = true
				worker = oauth.NewDisconnectJobHandler(store, disconnectGateway{account: accountID, refreshErr: invalid})
			}

			outcome, err = worker(ctx, job)
			if string(outcome) != `{"outcome":"confirmed"}` {
				t.Fatalf("unexpected disconnect outcome %s (%v)", outcome, err)
			}
			require(t, err)
			replayed, err := worker(ctx, job)
			require(t, err)
			if !bytes.Equal(replayed, outcome) {
				t.Fatalf("replay changed outcome: %s", replayed)
			}
			send(signature, http.StatusAccepted)
			deliver(removalSequence)
			deliver(removalSequence)
			var removedAt time.Time
			require(t, owner.QueryRow(ctx, `SELECT closed_at FROM platform_manager.installation_directory
				WHERE installation_id=$1 AND lifecycle='removed'`, installation.ID).Scan(&removedAt))
			if !removedAt.Equal(job.CreatedAt) {
				t.Fatalf("removal time %s differs from notification time %s", removedAt, job.CreatedAt)
			}
			save()
			deliver(removalSequence + 1)
			assertCount(t, ctx, owner, 1, `SELECT count(*) FROM platform_manager.installation_directory
				WHERE installation_id=$1 AND lifecycle='current' AND kind='reinstall'`, installation.ID)
		})
	}
}
