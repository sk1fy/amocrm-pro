package productplatform

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Called by TestPlatformAmoMarketScheduleAndDelivery with both a native and
// an observation-only source. All DDL and row locks stay in the test transaction.
func verifyEnrollmentMigration(t *testing.T, ctx context.Context, owner *pgxpool.Pool, installation uuid.UUID) {
	t.Helper()
	tx, err := owner.Begin(ctx)
	mustManager(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	read := func(path string) string {
		data, err := os.ReadFile(path)
		mustManager(t, err)
		return string(data)
	}
	exec := func(query string, args ...any) {
		_, err := tx.Exec(ctx, query, args...)
		mustManager(t, err)
	}
	signature := func() string {
		var def string
		var granted bool
		mustManager(t, tx.QueryRow(ctx, `SELECT pg_get_viewdef('platform_manager.account_memberships'::regclass),
 has_table_privilege('platform_jobs','platform_manager.account_memberships','SELECT')`).Scan(&def, &granted))
		if !granted {
			t.Fatal("jobs lost membership access")
		}
		return def
	}
	var integration uuid.UUID
	var account, generation, sequence int64
	mustManager(t, tx.QueryRow(ctx, `SELECT integration_id,amo_account_id,generation,authorization_sequence
 FROM platform_manager.account_memberships WHERE installation_id=$1`, installation).Scan(&integration, &account, &generation, &sequence))
	measure := func(version int) {
		var raw []byte
		mustManager(t, tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+activationScopeSQL, installation, integration, account, generation, sequence).Scan(&raw))
		var plan []struct {
			Time float64 `json:"Execution Time"`
			Plan struct {
				Rows int `json:"Actual Rows"`
				Hits int `json:"Shared Hit Blocks"`
			} `json:"Plan"`
		}
		mustManager(t, json.Unmarshal(raw, &plan))
		if len(plan) != 1 || plan[0].Plan.Rows != 1 {
			t.Fatalf("v%d: expected one active installation", version)
		}
		t.Logf("activation v%d: %.3f ms, %d shared hits", version, plan[0].Time, plan[0].Plan.Hits)
	}
	// Include an actual free widget in the comparison. The fixture is restored
	// by the enclosing rollback before the scheduler uses it.
	_, err = tx.Exec(ctx, `UPDATE platform_lifecycle.products SET code='rkrs_compact_fields'
	WHERE id=(SELECT product_id FROM platform_lifecycle.account_products WHERE installation_id=$1)`, installation)
	mustManager(t, err)
	current := signature()
	exec(read("../../migrations-platform/000061_widget_access_directory.down.sql"))
	exec(read("../../migrations-platform/000060_account_memberships.down.sql"))
	if signature() == current {
		t.Fatal("down migration did not change account_memberships")
	}
	measure(59)
	exec("CREATE TEMP TABLE previous_access ON COMMIT DROP AS TABLE platform_manager.free_widget_access")
	args := []any{100, true, []int64{}, true, true}
	exec("CREATE TEMP TABLE previous_candidates ON COMMIT DROP AS "+read("testdata/enrollment_v59.sql"), args...)
	exec(read("../../migrations-platform/000060_account_memberships.up.sql"))
	if signature() != current {
		t.Fatal("up migration did not restore account_memberships")
	}
	exec(read("../../migrations-platform/000061_widget_access_directory.up.sql"))
	measure(61)
	var accessRows, accessDelta int
	mustManager(t, tx.QueryRow(ctx, `WITH delta AS (
	    (TABLE previous_access EXCEPT ALL TABLE platform_manager.free_widget_access)
	    UNION ALL (TABLE platform_manager.free_widget_access EXCEPT ALL TABLE previous_access))
	    SELECT (SELECT count(*) FROM previous_access), (SELECT count(*) FROM delta)`).Scan(&accessRows, &accessDelta))
	if accessRows == 0 || accessDelta != 0 {
		t.Fatalf("widget access rows=%d, changed decisions=%d", accessRows, accessDelta)
	}
	var count, difference int
	mustManager(t, tx.QueryRow(ctx, `WITH candidates AS MATERIALIZED (`+accountEnrollmentSQL+`),
 delta AS ((TABLE previous_candidates EXCEPT ALL TABLE candidates)
 UNION ALL (TABLE candidates EXCEPT ALL TABLE previous_candidates))
 SELECT (SELECT count(*) FROM previous_candidates WHERE component='amo_market'),
        (SELECT count(*) FROM delta)`, args...).Scan(&count, &difference))
	if count == 0 || difference != 0 {
		t.Fatalf("market candidates=%d, changed candidates=%d", count, difference)
	}
}
