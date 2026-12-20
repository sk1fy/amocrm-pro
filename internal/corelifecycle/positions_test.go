package corelifecycle

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

func TestWidgetPositionReconciliation(t *testing.T) {
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	ctx := t.Context()
	i, id, event := uuid.New(), uuid.New(), uuid.New()
	exec := func(s string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, s, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO integrations(id,code,client_id,client_secret_ciphertext,client_secret_key_version,redirect_uri)VALUES($1,'rkrs_compact_fields',$2,'secret',1,'https://test.example.org/callback')`, i, uuid.NewString())
	exec("INSERT INTO installations(id,integration_id,account_id,account_domain,status) VALUES($1,$2,42,'tenant.amocrm.ru','active')", id, i)
	exec("INSERT INTO platform_lifecycle_integrations(integration_id,product_code) VALUES($1,'rkrs_compact_fields')", i)
	exec("INSERT INTO platform_lifecycle_scope VALUES($1,42)", i)
	exec("INSERT INTO platform_lifecycle_cursors VALUES($1,1,1,1,false)", id)
	exec("INSERT INTO platform_lifecycle_ledger(event_id,installation_id,sequence,evidence_id,reason,body)VALUES($1,$2,1,gen_random_uuid(),'oauth_insert','{}')", event, id)
	store := NewStore(pool)
	pos := wire.Position{Installation: id, Authorization: wire.Unknown, Pending: true}
	check := func(jobs, drift int) {
		t.Helper()
		target := pos
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != wire.PositionsPath {
				t.Error("wrong path")
			}
			_ = json.NewEncoder(w).Encode([]wire.Position{target})
		}))
		defer server.Close()
		_, err := store.syncPositions(ctx, &CatalogClient{endpoint: server.URL, http: server.Client()}, uuid.Nil)
		if err != nil {
			t.Fatal(err)
		}
		var a, b int
		err = pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM jobs WHERE resource_id=$1),(SELECT count(*) FROM platform_lifecycle_reconciliation WHERE resolved_at IS NULL)`, event.String()).Scan(&a, &b)
		if err != nil || a != jobs || b != drift {
			t.Fatalf("jobs=%d drift=%d err=%v", a, b, err)
		}
	}
	check(0, 1)
	pos.Pending = false
	check(1, 1)
	check(1, 1)
	pos.AuthorizationSequence = 1
	pos.Sequence = 1
	pos.Generation = 1
	pos.Authorization = wire.Authorized
	pos.Last = uuid.New()
	check(1, 1)
	pos.Last = event
	check(1, 0)
}
