package workforcebridge

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/crmreferences"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/platformaccess"
	lifecycle "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	api "github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
	"github.com/sk1fy/amocrm-pro/internal/widgetauth"
)

func testAccessKeys(t *testing.T) (*platformaccess.Signer, *platformaccess.Verifier) {
	t.Helper()
	pub, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: name, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	signer, err := platformaccess.LoadSigner("pilot", write("PRIVATE KEY", key))
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := platformaccess.LoadVerifier(fmt.Sprintf(`{"pilot":%q}`, write("PUBLIC KEY", cert)))
	if err != nil {
		t.Fatal(err)
	}
	return signer, verifier
}

type directoryCRM struct {
	installation uuid.UUID
	calls        int
}

func (c *directoryCRM) DistributionAccountTimezone(_ context.Context, installation uuid.UUID, account int64) (string, error) {
	c.calls++
	if account != 42 || installation != c.installation {
		return "", errors.New("wrong CRM scope")
	}
	return "Europe/Moscow", nil
}
func (c *directoryCRM) CRMUsers(_ context.Context, installation uuid.UUID) ([]amocrm.CRMUser, error) {
	if installation != c.installation {
		return nil, errors.New("wrong CRM scope")
	}
	active, inactive, group := true, false, int64(9)
	return []amocrm.CRMUser{
		{ID: 7, Name: "Owner", Rights: amocrm.CRMRights{IsActive: &active, IsAdmin: true}},
		{ID: 8, Name: "Recipient", Rights: amocrm.CRMRights{IsActive: &active, GroupID: &group}},
		{ID: 9, Name: "Inactive", Rights: amocrm.CRMRights{IsActive: &inactive}},
		{ID: 10, Name: "Free", Rights: amocrm.CRMRights{IsActive: &active, IsFree: true}},
		{ID: 11, Name: "Unknown"},
	}, nil
}
func (c *directoryCRM) CRMReferencePipelines(_ context.Context, installation uuid.UUID, account int64) ([]crmreferences.Pipeline, error) {
	if installation != c.installation || account != 42 {
		return nil, errors.New("wrong CRM scope")
	}
	return []crmreferences.Pipeline{{ID: "99", Archived: true}, {ID: "100", Name: "Pipeline", Statuses: []crmreferences.LeadStatus{{Status: crmreferences.Status{ID: "200", Name: "First"}}}}}, nil
}

// Capture the actual browser grant before the worker consumes it. No product
// database or real CRM is involved in this integration test.
type captureGrant struct {
	api.Workforce
	actor api.WorkforceActor
}

func (c *captureGrant) References(_ context.Context, a api.WorkforceActor) (api.WorkforceReferences, error) {
	c.actor = a
	return api.WorkforceReferences{}, nil
}

func TestGatewayAdmissionAndDirectory(t *testing.T) {
	ctx := t.Context()
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	s := api.WorkforceScope{AccountID: 42, Product: api.DistributionProduct, IntegrationID: uuid.New(),
		InstallationID: uuid.New(), OwnerID: uuid.New(), Generation: 1, AuthorizationSequence: 1}
	p := widgetauth.Principal{AccountID: 42, InstallationID: s.InstallationID, IntegrationID: s.IntegrationID, Issuer: "https://test.amocrm.ru", UserID: 7, TokenIssuedAt: time.Now().UTC()}
	exec(`INSERT INTO integrations(id,code,client_id,client_secret_ciphertext,redirect_uri) VALUES($1,$2,$3,'x','https://example.test')`, s.IntegrationID, "test-installation", uuid.NewString())
	exec(`INSERT INTO installations(id,integration_id,account_id,account_domain,status) VALUES($1,$2,42,'test.amocrm.ru','active')`, s.InstallationID, s.IntegrationID)
	exec(`INSERT INTO integration_services(integration_id,service_code,enabled) VALUES($1,'workforce-distribution',true)`, s.IntegrationID)
	exec(`INSERT INTO oauth_credentials(installation_id,access_token_ciphertext,refresh_token_ciphertext,expires_at,key_version)
 VALUES($1,'x','y',now()+interval '1 hour',1)`, s.InstallationID)
	exec(`INSERT INTO platform_lifecycle_integrations(integration_id,product_code,auto_enroll) VALUES($1,$2,true)`, s.IntegrationID, s.Product)
	exec(`INSERT INTO platform_lifecycle_scope VALUES($1,42)`, s.IntegrationID)
	exec(`INSERT INTO platform_lifecycle_cursors VALUES($1,1,1,1,false)`, s.InstallationID)
	event := lifecycle.Event{Version: 1, Account: "42", Integration: s.IntegrationID, Installation: s.InstallationID, ID: uuid.New(),
		Kind: lifecycle.Installed, OccurredAt: time.Now().Add(-time.Minute).UTC(), Generation: 1, Sequence: 1, Evidence: lifecycle.Evidence{ID: uuid.New(), Source: "core_oauth"}}
	body, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO platform_lifecycle_ledger(event_id,installation_id,sequence,evidence_id,reason,body)
 VALUES($1,$2,1,$3,'oauth_insert',$4)`, event.ID, s.InstallationID, event.Evidence.ID, body)
	exec(`INSERT INTO widget_activation_confirmations VALUES($1,1)`, s.InstallationID)
	exec(`INSERT INTO workforce_owners(owner_id,installation_id,integration_id,account_id,generation,authorization_sequence,mode)
 VALUES($1,$2,$3,42,1,1,'shadow')`, s.OwnerID, s.InstallationID, s.IntegrationID)

	signer, verifier := testAccessKeys(t)
	var reply atomic.Value
	reply.Store("active")
	var licenseCalls atomic.Int32
	platform := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		licenseCalls.Add(1)
		proof := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		claims, err := verifier.Verify(proof, time.Now())
		if err != nil || claims.Scope != (platformaccess.Scope{Account: "42", Installation: s.InstallationID, Integration: s.IntegrationID, Generation: 1, AuthorizationSequence: 1, Product: s.Product}) ||
			r.Method != http.MethodGet || r.URL.Path != "/v1/access/42/"+s.Product || r.URL.RawQuery != "" {
			t.Error("invalid delegated scope", err)
			w.WriteHeader(403)
			return
		}
		switch reply.Load() {
		case "forbidden":
			w.WriteHeader(403)
		case "unavailable":
			w.WriteHeader(503)
		case "expired":
			fmt.Fprint(w, `{"active":true,"valid_until":"2021-01-01T00:00:00Z"}`)
		case "free_only":
			fmt.Fprint(w, `{"active":false,"effective_free_access":true,"valid_until":null}`)
		case "oversized":
			fmt.Fprint(w, `{"active":true,"valid_until":"2099-01-01T00:00:00Z"}`+strings.Repeat(" ", 16384))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"active": true, "valid_until": time.Now().Add(time.Hour)})
		}
	}))
	defer platform.Close()
	license, err := NewLicense(platform.URL, signer)
	if err != nil {
		t.Fatal(err)
	}
	license.client.Transport = platform.Client().Transport
	crm := &directoryCRM{installation: s.InstallationID}
	gateway := NewGateway(pool, crm, license)
	capture := &captureGrant{}
	router := chi.NewRouter()
	Register(router, pool, capture, func(_ bool, h http.Handler) http.Handler { return h }, func(h http.Handler) http.Handler { return h })
	grant := func(action string) api.WorkforceActor {
		t.Helper()
		req := httptest.NewRequestWithContext(widgetauth.ContextWithPrincipal(ctx, p), http.MethodGet, Prefix+"distribution/"+action, nil)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, req)
		if recorder.Code != 200 || capture.actor.Ticket == uuid.Nil || capture.actor.Scope != s || capture.actor.Action != action {
			t.Fatalf("grant response %d %s, actor %+v", recorder.Code, recorder.Body.String(), capture.actor)
		}
		return capture.actor
	}
	denied := func(err error) {
		t.Helper()
		if !errors.Is(err, api.ErrWorkforceDenied) {
			t.Fatalf("expected permission denied, got %v", err)
		}
	}
	if err := gateway.Check(ctx, s); err != nil {
		t.Fatal(err)
	}
	a := grant("references")
	for _, change := range []func(*api.WorkforceActor){
		func(a *api.WorkforceActor) { a.UserID++ },
		func(a *api.WorkforceActor) { a.Scope.AccountID++ },
		func(a *api.WorkforceActor) { a.Scope.OwnerID = uuid.New() },
		func(a *api.WorkforceActor) { a.Scope.Product = api.ScheduleProduct },
		func(a *api.WorkforceActor) { a.Scope.InstallationID = uuid.New() },
		func(a *api.WorkforceActor) { a.Scope.IntegrationID = uuid.New() },
		func(a *api.WorkforceActor) { a.Action = "config" },
		func(a *api.WorkforceActor) { a.Scope.Generation++ },
		func(a *api.WorkforceActor) { a.Scope.AuthorizationSequence++ },
	} {
		wrong := a
		change(&wrong)
		_, err = gateway.Directory(ctx, wrong)
		denied(err)
	}
	ref, err := gateway.Directory(ctx, a)
	if err != nil || ref.Mode != "shadow" || ref.Timezone != "Europe/Moscow" || len(ref.Users) != 2 || ref.Users[0].Role != "admin" ||
		ref.Users[1].GroupID != 9 || len(ref.Pipelines) != 1 || len(ref.Pipelines[0].Stages) != 1 || ref.Pipelines[0].Stages[0].ID != 200 {
		t.Fatalf("directory = %+v, %v", ref, err)
	}
	_, err = gateway.Directory(ctx, a)
	denied(err)
	if crm.calls != 1 || licenseCalls.Load() != 2 {
		t.Fatalf("denied grants reached dependencies %d/%d", crm.calls, licenseCalls.Load())
	}
	a = grant("users")
	exec(`UPDATE workforce_grants SET expires_at=now()-interval '1 second' WHERE id=$1`, a.Ticket)
	_, err = gateway.Directory(ctx, a)
	denied(err)
	if ref, err = gateway.Refresh(ctx, s); err != nil || len(ref.Pipelines) != 0 || len(ref.Users) != 2 {
		t.Fatal(ref, err)
	}
	for _, state := range []string{"forbidden", "expired", "free_only"} {
		reply.Store(state)
		denied(gateway.Check(ctx, s))
	}
	for _, state := range []string{"unavailable", "oversized"} {
		reply.Store(state)
		if err := gateway.Check(ctx, s); err == nil || errors.Is(err, api.ErrWorkforceDenied) {
			t.Fatal("outage must remain retryable", err)
		}
	}
	reply.Store("active")
	calls := licenseCalls.Load()
	wrong := s
	wrong.Product = api.ScheduleProduct
	denied(gateway.Check(ctx, wrong))
	wrong = s
	wrong.OwnerID = uuid.New()
	denied(gateway.Check(ctx, wrong))
	exec(`UPDATE integration_services SET enabled=false`)
	denied(gateway.Check(ctx, s))
	exec(`UPDATE integration_services SET enabled=true`)
	exec(`DELETE FROM widget_activation_confirmations`)
	denied(gateway.Check(ctx, s))
	exec(`INSERT INTO widget_activation_confirmations VALUES($1,1)`, s.InstallationID)
	exec(`UPDATE platform_lifecycle_cursors SET sequence=2,authorization_sequence=2`)
	denied(gateway.Check(ctx, s))
	if licenseCalls.Load() != calls || crm.calls != 2 {
		t.Fatal("stale or cross-scope calls reached dependencies")
	}
}
