package distribution

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/companyentry"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
)

type widgetCompanyStatus struct{ state companyentry.Status }

func (s *widgetCompanyStatus) Status(_ context.Context, id string) (companyentry.Status, error) {
	if id != "123" {
		return companyentry.Status{}, ErrUnavailable
	}
	return s.state, nil
}

// Separate schedule and distribution installations share only the CRM account.
// The real router verifies SDK tokens and the TLS peer checks Core's HMAC.
func TestScheduleAndSetupWidgetRoutes(t *testing.T) {
	f := assignmentFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	crypto, e := cryptox.NewKeyRing(map[int][]byte{1: bytes.Repeat([]byte{0x42}, cryptox.KeySize)}, 1)
	if e != nil {
		t.Fatal(e)
	}
	scheduleInstall, scheduleIntegration := uuid.New(), uuid.New()
	scheduleClient, distributionClient := uuid.NewString(), uuid.NewString()
	secret := []byte("disposable-fixture-secret")
	encrypt := func(id uuid.UUID) []byte {
		ciphertext, _, e := crypto.Seal(secret, cryptox.IntegrationSecretAAD(id))
		if e != nil {
			t.Fatal(e)
		}
		return ciphertext
	}
	ds := f.Assignment.Scope
	exec(`UPDATE integrations SET client_id=$1,client_secret_ciphertext=$2,client_secret_key_version=1 WHERE id=$3`, distributionClient, encrypt(ds.IntegrationID), ds.IntegrationID)
	exec(`INSERT INTO integrations(id,code,client_id,client_secret_ciphertext,client_secret_key_version,redirect_uri) VALUES($1,'rkrs_work_schedule',$2,$3,1,'https://service.test/oauth')`, scheduleIntegration, scheduleClient, encrypt(scheduleIntegration))
	exec(`INSERT INTO installations(id,integration_id,account_id,account_domain,status) VALUES($1,$2,123,'test.amocrm.ru','active')`, scheduleInstall, scheduleIntegration)
	exec(`INSERT INTO distribution_service_grants(key_id,company_id,installation_id,enabled) VALUES('service',$1,$2,true)`, ds.CompanyID, scheduleInstall)
	keyring := map[string]string{"service": strings.Repeat("s", 32)}
	company := &widgetCompanyStatus{companyentry.Status{State: "present", CompanyID: ds.CompanyID}}
	group := uuid.New()
	var employee uuid.UUID
	if e = f.Pool.QueryRow(ctx, `SELECT employee_id FROM distribution_actor_mappings WHERE binding_id=$1 AND user_id=2`, ds.BindingID).Scan(&employee); e != nil {
		t.Fatal(e)
	}
	pendingMapping := false
	setupGranted := true
	upstream := httptest.NewTLSServer(Auth{Keys: keyring, Store: f.Store}.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/distribution/widget-setup":
			var in setupCall
			if decode(r, &in) != nil || !in.CRMAdmin || in.InstallationID != ds.InstallationID || in.UserID != 2 {
				t.Error("wrong setup scope")
			}
			if !setupGranted {
				fail(w, 403, "permission_denied")
				return
			}
			if pendingMapping {
				write(w, 200, map[string]any{"mappingSync": "pending", "groupCount": 3})
				return
			}
			if in.GroupID == nil || *in.GroupID != group {
				t.Error("wrong diagnostic group")
			}
			write(w, 200, map[string]string{"mappingSync": "confirmed"})
		case "/internal/v1/distribution/widget-access":
			if pendingMapping {
				write(w, 200, map[string]any{"allowed": false, "reason": "mapping_pending"})
				return
			}
			write(w, 200, map[string]any{"allowed": true, "employeeId": employee})
		default:
			var in scheduleCall
			if decode(r, &in) != nil || in.CompanyID != ds.CompanyID || in.UserID != 2 || in.IntegrationID != scheduleIntegration || in.InstallationID != scheduleInstall || in.Expires.Before(time.Now()) {
				t.Error("wrong schedule scope")
			}
			switch r.URL.Path {
			case "/internal/v1/schedule/bootstrap":
				if in.Timezone != "UTC" {
					t.Errorf("wrong timezone %q", in.Timezone)
				}
			case "/internal/v1/schedule/templates", "/internal/v1/schedule/members":
				if in.ID == nil || *in.ID != employee || string(in.Payload) != `{"template":{"type":"week","days":[0],"start":"09:00","end":"14:00"}}` {
					t.Error("template body or subject lost")
				}
			case "/internal/v1/schedule/exceptions":
				if len(in.Payload) == 0 || in.Payload[0] != '[' {
					t.Error("missing exceptions array")
				}
			case "/internal/v1/schedule/candidates":
				if in.Limit != 50 || in.Offset != 10 {
					t.Error("incorrect page")
				}
			case "/internal/v1/schedule/month":
				if in.Month != "2026-12" {
					t.Error("wrong month")
				}
			default:
				t.Errorf("unexpected private call: %s", r.URL.Path)
			}
			write(w, 200, map[string]bool{"ok": true})
		}
	})))
	defer upstream.Close()
	router, e := routerWithHTTPClient(ctx, f.Pool, crypto, f.CRM, Config{TeamOSURL: upstream.URL, TeamOSKeyID: "service", Keys: keyring, CompanyStatus: company, JWTLeeway: 5 * time.Second, JWTMaxLifetime: 15 * time.Minute}, upstream.Client())
	if e != nil {
		t.Fatal(e)
	}
	token := func(client string) string {
		t.Helper()
		now := time.Now()
		raw, e := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"iss": "https://test.amocrm.ru", "aud": "https://service.test", "jti": uuid.NewString(), "iat": now.Add(-time.Minute).Unix(), "nbf": now.Add(-time.Minute).Unix(), "exp": now.Add(5 * time.Minute).Unix(), "account_id": 123, "user_id": 2, "client_uuid": client}).SignedString(secret)
		if e != nil {
			t.Fatal(e)
		}
		return raw
	}
	call := func(method, path, bearer, body string, status int) string {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/widget/"+path, strings.NewReader(body))
		r.Header.Set("Origin", "https://test.amocrm.ru")
		if bearer != "" {
			r.Header.Set("X-Auth-Token", bearer)
		}
		if method == http.MethodOptions {
			r.Header.Set("Access-Control-Request-Method", "PUT")
			r.Header.Set("Access-Control-Request-Headers", "X-Auth-Token,Content-Type")
		}
		var w *httptest.ResponseRecorder
		// Wait for the router's installation bucket whenever a previous
		// scenario exhausted it. A rate-limited PUT must retain its token.
		for i := 0; i < 2; i++ {
			w = httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != 429 {
				break
			}
			time.Sleep(230 * time.Millisecond)
		}
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		if status >= 400 {
			var reply struct {
				Error struct {
					Status                   int
					Code, Message, RequestID string
				}
			}
			if json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Error.Status != status || reply.Error.Code == "" || reply.Error.Message == "" || reply.Error.RequestID == "" {
				t.Fatal("incomplete error", w.Body)
			}
		}
		return w.Body.String()
	}
	const bootstrap = "schedule/bootstrap"
	monthly := "schedule/month?month=2026-12"
	template := "schedule/templates/" + employee.String()
	call("OPTIONS", template, "", "", 204)
	for method, status := range map[string]int{http.MethodGet: 204, http.MethodPost: 403} {
		req := httptest.NewRequest(http.MethodOptions, "/api/v1/widget/distribution/setup", nil)
		req.Header.Set("Origin", "https://test.amocrm.ru")
		req.Header.Set("Access-Control-Request-Method", method)
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("setup preflight %s: got %d, want %d", method, out.Code, status)
		}
	}
	call("GET", bootstrap, "", "", 401)
	call("GET", bootstrap, token(distributionClient), "", 403)
	call("GET", monthly, token(scheduleClient), "", 200)
	call("GET", bootstrap, token(scheduleClient), "", 200)
	call("GET", "schedule/candidates", token(scheduleClient), "", 403)
	call("GET", "schedule/month?month=2026-12&companyId=1", token(scheduleClient), "", 400)
	call("GET", "distribution/setup", token(distributionClient), "", 403)
	pendingMapping = true
	call("GET", "distribution/bootstrap", token(distributionClient), "", 403)
	user := f.CRM.users[2]
	user.Rights.IsAdmin = true
	f.CRM.users[2] = user
	setupGranted = false
	call("GET", "distribution/bootstrap", token(distributionClient), "", 403)
	setupGranted = true
	pending := call("GET", "distribution/bootstrap", token(distributionClient), "", 200)
	var limited map[string]any
	if err := json.Unmarshal([]byte(pending), &limited); err != nil || limited["state"] != "mapping_pending" || limited["canManage"] != false || len(limited) != 5 || limited["groupCount"] != nil || limited["binding"] != nil {
		t.Fatalf("unexpected pending bootstrap: %s", pending)
	}
	pendingMapping = false
	call("GET", "distribution/setup?groupId="+group.String(), token(distributionClient), "", 200)
	call("GET", "schedule/candidates?offset=10", token(scheduleClient), "", 200)
	const value = `{"template":{"type":"week","days":[0],"start":"09:00","end":"14:00"}}`
	singleUse := token(scheduleClient)
	call("PUT", template, singleUse, value, 200)
	call("PUT", template, singleUse, value, 401)
	call("PUT", "schedule/members/"+employee.String(), token(scheduleClient), value, 200)
	call("PUT", "schedule/exceptions", token(scheduleClient), `[{"date":"2026-12-03","type":"vacation","userId":"`+employee.String()+`"}]`, 200)
	company.state = companyentry.Status{State: "absent"}
	if body := call("GET", bootstrap, token(scheduleClient), "", 200); !strings.Contains(body, "not_connected") {
		t.Fatal(body)
	}
	company.state = companyentry.Status{State: "blocked"}
	if body := call("GET", bootstrap, token(scheduleClient), "", 200); !strings.Contains(body, "ambiguous") {
		t.Fatal(body)
	}
	company.state = companyentry.Status{State: "present", CompanyID: uuid.New()}
	call("GET", "distribution/setup", token(distributionClient), "", 409)
	call("GET", "distribution/bootstrap", token(distributionClient), "", 409)
	call("POST", "distribution/runtime", token(distributionClient), `{"kind":"groups"}`, 409)
}
