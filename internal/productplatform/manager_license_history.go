package productplatform

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type licenseHistorySeek struct {
	snapshot, recorded time.Time
	id                 uuid.UUID
}

type licenseHistoryPage struct {
	Items      []json.RawMessage `json:"items"`
	Next       *string           `json:"next_cursor"`
	SnapshotAt time.Time         `json:"snapshot_at"`
	QueryHash  string            `json:"query_hash"`
}

func (s managerStore) readLicenseHistory(ctx context.Context, account uuid.UUID, from, to string, limit int, seek licenseHistorySeek) (licenseHistoryPage, licenseHistorySeek, error) {
	page := licenseHistoryPage{Items: []json.RawMessage{}, SnapshotAt: seek.snapshot}
	at, err := s.accountVisibleAt(ctx, account)
	if err != nil {
		return page, licenseHistorySeek{}, err
	}
	if page.SnapshotAt.IsZero() {
		page.SnapshotAt = at
	}
	var after *time.Time
	if seek.id != uuid.Nil {
		after = &seek.recorded
	}
	rows, err := s.pool.Query(ctx, `
	    SELECT jsonb_strip_nulls(jsonb_build_object('id',h.id,'account_id',h.account_id,
	        'source',h.source,'previous_until',h.previous_until,'license_until',h.license_until,
	        'observed_at',h.observed_at,'duration_months',h.duration_months,'renewal_channel',h.renewal_channel))
	        || '{"paid_seat_limit":null,"active_users":null}'::jsonb, h.recorded_at, h.id
	    FROM platform_manager.account_license_history h
	    JOIN platform_manager.visible_accounts a ON a.account_id=h.account_id
	    WHERE h.account_id=$1 AND h.recorded_at<=$2
	      AND ($3::timestamptz IS NULL OR (h.recorded_at,h.id)<($3,$4))
	      AND (NULLIF($5,'') IS NULL OR (h.observed_at AT TIME ZONE 'Europe/Moscow')::date>=NULLIF($5,'')::date)
	      AND (NULLIF($6,'') IS NULL OR (h.observed_at AT TIME ZONE 'Europe/Moscow')::date<=NULLIF($6,'')::date)
	    ORDER BY h.recorded_at DESC,h.id DESC LIMIT $7`, account, page.SnapshotAt, after, seek.id, from, to, limit+1)
	if err != nil {
		return page, licenseHistorySeek{}, err
	}
	defer rows.Close()
	var next, last licenseHistorySeek
	for rows.Next() {
		if len(page.Items) == limit {
			next = last
			break
		}
		var item json.RawMessage
		if err := rows.Scan(&item, &last.recorded, &last.id); err != nil {
			return page, licenseHistorySeek{}, err
		}
		last.snapshot = page.SnapshotAt
		page.Items = append(page.Items, item)
	}
	return page, next, rows.Err()
}

const licenseHistoryCursorRoute = "platform-license-history-v1"

func (o ManagerOptions) licenseHistoryCursor(seek licenseHistorySeek, actor managerActor, query [32]byte) string {
	var body [32]byte
	binary.BigEndian.PutUint64(body[:8], uint64(seek.snapshot.UnixMicro()))
	binary.BigEndian.PutUint64(body[8:16], uint64(seek.recorded.UnixMicro()))
	copy(body[16:], seek.id[:])
	return base64.RawURLEncoding.EncodeToString(append(body[:], o.routeCursorMAC(licenseHistoryCursorRoute, body[:], actor, query)...))
}

func (o ManagerOptions) parseLicenseHistoryCursor(raw string, actor managerActor, query [32]byte) (licenseHistorySeek, error) {
	body, err := managerBase64(raw)
	if err != nil || len(body) != 32+sha256.Size || !hmac.Equal(body[32:], o.routeCursorMAC(licenseHistoryCursorRoute, body[:32], actor, query)) {
		return licenseHistorySeek{}, errManagerCursor
	}
	return licenseHistorySeek{
		snapshot: time.UnixMicro(int64(binary.BigEndian.Uint64(body[:8]))).UTC(),
		recorded: time.UnixMicro(int64(binary.BigEndian.Uint64(body[8:16]))).UTC(),
		id:       uuid.UUID(body[16:32]),
	}, nil
}
