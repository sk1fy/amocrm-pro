package corelifecycle

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

func TestDetectPlatformOnlyWithoutGrant(t *testing.T) {
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	id := uuid.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]uuid.UUID{id})
	}))
	defer srv.Close()
	count, err := NewStore(pool).inventory(t.Context(), &CatalogClient{endpoint: srv.URL, http: srv.Client()}, slog.New(slog.DiscardHandler))
	if err != nil || count != 1 {
		t.Fatal(count, err)
	}
	var n int
	if err = pool.QueryRow(t.Context(), "SELECT count(*) FROM installations").Scan(&n); err != nil || n != 0 {
		t.Fatal("synthetic installation", n, err)
	}
}
