package productplatform

import (
	"context"
	"io"
	"mime"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// positions is available only to the Core mTLS identity. Preserve request order
// and explicitly distinguish an empty stream from any future inbox entry.
func (s *LifecycleStore) positions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var ids []uuid.UUID
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, wire.MaxBody))
	if r.Method != "POST" || r.URL.RawQuery != "" || media != "application/json" || err != nil || wire.Decode(raw, &ids) != nil || len(ids) < 1 || len(ids) > wire.PositionBatch {
		w.WriteHeader(400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lifecycleTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT x.id,COALESCE(c.sequence,0),COALESCE(c.generation,0),COALESCE(c.authorization_sequence,0),COALESCE(c.effective_authorization,'unknown'),
 COALESCE(last.event_id,'00000000-0000-0000-0000-000000000000'::uuid),
 EXISTS(SELECT 1 FROM platform_lifecycle.inbox n WHERE n.installation_id=x.id AND n.sequence>COALESCE(c.sequence,0))
 FROM unnest($1::uuid[]) WITH ORDINALITY x(id,ord)
 LEFT JOIN platform_lifecycle.cursors c ON c.installation_id=x.id
 LEFT JOIN platform_lifecycle.inbox last ON last.installation_id=x.id AND last.sequence=c.sequence ORDER BY x.ord`, ids)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	positions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[wire.Position])
	if err != nil {
		w.WriteHeader(503)
		return
	}
	writeLifecycleJSON(w, 200, positions)
}

// inventory is paginated independently of Core, including closed episodes.
// Installation UUIDs are sufficient to detect missing owners.
func (s *LifecycleStore) inventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	after, err := uuid.Parse(r.URL.Query().Get("after"))
	if err != nil || r.Method != http.MethodGet {
		w.WriteHeader(400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lifecycleTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT ap.installation_id FROM platform_lifecycle.account_products ap
 JOIN platform_lifecycle.products p ON ap.product_id=p.id
 WHERE ap.installation_id>$1 AND p.code IN ('rkrs_compact_fields','rkrs_dynamic_fields','rkrs_client_avatar')
 ORDER BY ap.installation_id LIMIT $2`, after, wire.InventoryBatch)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		w.WriteHeader(503)
		return
	}
	writeLifecycleJSON(w, 200, ids)
}
