package productplatform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type directoryQuery struct {
	installations *installationFilters
	accounts      *accountFilters
	installedOnly bool
	limit, page   int
	hash          [32]byte
	cursor        string
}

func (m managerHTTP) parseDirectory(w http.ResponseWriter, r *http.Request) (directoryQuery, error) {
	var q directoryQuery
	if r.URL.Path == managerPath+"widget-directory/installations" {
		f, c, err := parseInstallationFilters(r.URL.RawQuery, m.options.zone)
		f.requireKnownTariff = m.options.RequireKnownTariff
		q = directoryQuery{installations: &f, limit: f.Limit, page: f.Page, cursor: c, hash: f.hash(), installedOnly: r.URL.Query().Get("state") == "installed"}
		return q, err
	}
	f, c, err := parseAccountFilters(r.URL.RawQuery)
	if err == nil && r.Method == http.MethodPost {
		raw, readErr := readPortraitBody(w, r)
		filter, filterErr := parsePortraitFilterInput(raw)
		if readErr != nil || filterErr != nil {
			return q, errManagerInput
		}
		f.Portrait = &filter
	}
	return directoryQuery{accounts: &f, limit: f.Limit, page: f.Page, cursor: c, hash: f.hash()}, err
}

type directoryPage struct {
	Items           []json.RawMessage    `json:"items"`
	Next            *string              `json:"next_cursor"`
	SnapshotAt      time.Time            `json:"snapshot_at"`
	QueryHash       string               `json:"query_hash"`
	Summary         json.RawMessage      `json:"summary"`
	Queue           *installationSummary `json:"queue_counts,omitempty"`
	ActivationPhone *string              `json:"activation_phone,omitempty"`
	Available       bool                 `json:"external_available"`
	External        int                  `json:"external_count"`
	Attempts        int                  `json:"attempt_count"`
	expires         time.Time
}
type coreRow struct {
	Source   string                `json:"source"`
	Core     any                   `json:"core"`
	External *externalInstallation `json:"external,omitempty"`
}

func (m managerHTTP) externalDirectory(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	q, err := m.parseDirectory(w, r)
	if err != nil {
		writeManagerError(w, 400, "validation_failed", env.RequestID, 0)
		return
	}
	var page directoryPage
	if m.externalAllowed(env.Actor) {
		for range 3 {
			page, err = m.directorySnapshot(r.Context(), env.Actor, q)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "40001" {
				break
			}
			err = errManagerSnapshotLimit
		}
	}
	// A reader outside the pilot still gets the normal queue. If the external
	// tables are unavailable, preserve Core pagination and mark the source down.
	if !m.externalAllowed(env.Actor) || errors.Is(err, errExternalRead) {
		page, err = m.coreDirectory(r.Context(), env.Actor, q)
	}
	if errors.Is(err, errManagerInput) {
		writeManagerError(w, 400, "validation_failed", env.RequestID, 0)
		return
	}
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	writeLifecycleJSON(w, 200, page)
}

var errExternalRead = errors.New("external source unavailable")

func (m managerHTTP) coreDirectory(ctx context.Context, actor managerActor, q directoryQuery) (directoryPage, error) {
	p := directoryPage{QueryHash: hex.EncodeToString(q.hash[:]), Items: []json.RawMessage{}}
	if f := q.installations; f != nil {
		var after installationSeek
		var err error
		if q.cursor != "" {
			after, err = m.options.parseCursor(q.cursor, actor, q.hash)
			if err != nil {
				return p, err
			}
		}
		page, next, err := m.store.list(ctx, actor, *f, after)
		if err != nil {
			return p, err
		}
		if next.Snapshot != uuid.Nil {
			cursor := m.options.cursor(next, actor, q.hash)
			p.Next = &cursor
		}
		p.SnapshotAt, p.Queue = page.SnapshotAt, page.QueueCounts
		p.Summary, _ = json.Marshal(page.Summary)
		for _, item := range page.Items {
			raw, err := json.Marshal(coreRow{Source: "core", Core: item})
			if err != nil {
				return p, err
			}
			p.Items = append(p.Items, raw)
		}
	} else {
		var after accountSeek
		var err error
		if q.cursor != "" {
			after, err = m.options.parseAccountCursor(q.cursor, actor, q.hash)
			if err != nil {
				return p, err
			}
		}
		page, next, err := m.store.listAccounts(ctx, actor, *q.accounts, after)
		if err != nil {
			return p, err
		}
		if next.Snapshot != uuid.Nil {
			cursor := m.options.accountCursor(next, actor, q.hash)
			p.Next = &cursor
		}
		p.SnapshotAt, p.ActivationPhone = page.SnapshotAt, page.ActivationPhone
		p.Summary, _ = json.Marshal(page.Summary)
		for _, item := range page.Items {
			raw, err := json.Marshal(coreRow{Source: "core", Core: item})
			if err != nil {
				return p, err
			}
			p.Items = append(p.Items, raw)
		}
	}
	return p, nil
}

func (m managerHTTP) directorySnapshot(ctx context.Context, actor managerActor, q directoryQuery) (directoryPage, error) {
	var p directoryPage
	route := "accounts"
	if q.installations != nil {
		route = "installations"
		if q.installedOnly {
			route += "/installed"
		}
	}
	bound := sha256.Sum256(append([]byte("directory/v1/"+route+"/"+m.options.External.Product.String()), q.hash[:]...))
	var seek accountSeek
	var err error
	if q.cursor != "" {
		seek, err = m.options.parseAccountCursor(q.cursor, actor, bound)
		if err != nil {
			// During recovery only a valid, differently signed Core cursor can resume a Core snapshot.
			return m.coreDirectory(ctx, actor, q)
		}
	}
	tx, err := m.store.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return p, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Avoid compiling the profile and licensing joins even for an empty page.
	if _, err = tx.Exec(ctx, "SET LOCAL jit = off"); err != nil {
		return p, err
	}
	if seek.Snapshot != uuid.Nil {
		if q.page != 0 {
			seek.Ordinal = (q.page - 1) * q.limit
		}
		err = tx.QueryRow(ctx, `SELECT metadata FROM platform_external.snapshots WHERE id=$1 AND subject_id=$2 AND grants_version=$3
 AND query_hash=$4 AND scope_hash=`+approvedScopeHash+` AND expires_at>statement_timestamp()`, seek.Snapshot, actor.Subject, actor.GrantsVersion, bound[:]).Scan(&p)
		if errors.Is(err, pgx.ErrNoRows) {
			return p, errManagerCursor
		}
		if err != nil {
			return p, err
		}
		if q.accounts != nil && q.accounts.ActivationEpisode != nil {
			phone, err := readActivationPhone(ctx, tx, q.accounts.ActivationEpisode)
			if err != nil || phone == nil || p.ActivationPhone == nil || *phone != *p.ActivationPhone {
				return p, errManagerCursor
			}
		}
		rows, err := tx.Query(ctx, `SELECT item FROM platform_external.snapshot_items WHERE snapshot_id=$1 AND ordinal>$2 ORDER BY ordinal LIMIT $3`, seek.Snapshot, seek.Ordinal, q.limit+1)
		if err != nil {
			return p, err
		}
		p.Items, err = pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
		if err != nil {
			return p, err
		}
		if len(p.Items) == 0 {
			return p, errManagerCursor
		}
		if err = checkExternalPage(ctx, tx, p.Items); err != nil {
			return p, err
		}
	} else {
		p.QueryHash = hex.EncodeToString(q.hash[:])
		p.Available = true
		if err = tx.QueryRow(ctx, "SELECT transaction_timestamp()").Scan(&p.SnapshotAt); err != nil {
			return p, err
		}
		p.SnapshotAt = p.SnapshotAt.UTC()
		p.expires = p.SnapshotAt.Add(managerSnapshotTTL)
		if q.installations != nil {
			err = m.mergeInstallations(ctx, tx, &p, *q.installations, q.installedOnly)
		} else {
			err = m.mergeAccounts(ctx, tx, &p, *q.accounts)
		}
		if err != nil {
			return p, err
		}
		if len(p.Items) > q.limit {
			seek.Snapshot = uuid.New()
			if err = saveDirectory(ctx, tx, actor, seek.Snapshot, bound, p); err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code != "40001" {
					return p, errExternalRead
				}
				return p, err
			}
		}
	}
	if len(p.Items) > q.limit {
		seek.Ordinal += q.limit
		cursor := m.options.accountCursor(seek, actor, bound)
		p.Next = &cursor
		p.Items = p.Items[:q.limit]
	}
	if q.installations != nil {
		if err = directoryContactCounts(ctx, tx, p.Items); err != nil {
			return p, err
		}
	}
	return p, tx.Commit(ctx)
}

func directoryContactCounts(ctx context.Context, tx pgx.Tx, items []json.RawMessage) error {
	var core []managerInstallation
	var indexes []int
	for index, raw := range items {
		var item struct {
			Core *managerInstallation `json:"core"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return err
		}
		if item.Core != nil && item.Core.Contact != nil {
			core = append(core, *item.Core)
			indexes = append(indexes, index)
		}
	}
	if err := loadActivationPhoneAccountCounts(ctx, tx, core); err != nil {
		return err
	}
	for i, item := range core {
		raw, err := json.Marshal(coreRow{Source: "core", Core: item})
		if err != nil {
			return err
		}
		items[indexes[i]] = raw
	}
	return nil
}

func saveDirectory(ctx context.Context, tx pgx.Tx, actor managerActor, id uuid.UUID, hash [32]byte, p directoryPage) error {
	items := p.Items
	p.Items = nil
	if _, err := tx.Exec(ctx, `UPDATE platform_external.admission SET marker=NOT marker WHERE id`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM platform_external.snapshots WHERE expires_at<=statement_timestamp()
 OR id IN (SELECT id FROM platform_external.snapshots WHERE subject_id=$1 ORDER BY expires_at DESC,id DESC OFFSET 3)`, actor.Subject); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO platform_external.snapshots(id,subject_id,grants_version,query_hash,scope_hash,expires_at,metadata)
 SELECT $1,$2,$3,$4,`+approvedScopeHash+`,$5,$6 WHERE (SELECT count(*) FROM platform_external.snapshots)<$7`, id, actor.Subject, actor.GrantsVersion, hash[:], p.expires, p, accountGlobalSnapshots)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errManagerSnapshotLimit
	}
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"platform_external", "snapshot_items"}, []string{"snapshot_id", "ordinal", "item"}, pgx.CopyFromSlice(len(items), func(i int) ([]any, error) { return []any{id, i + 1, items[i]}, nil }))
	return err
}

// Read the current link again before returning a saved page. Both the domain
// and the independent presence evidence may change during the five-minute TTL.
func checkExternalPage(ctx context.Context, tx pgx.Tx, items []json.RawMessage) error {
	var valid bool
	err := tx.QueryRow(ctx, `WITH entries AS (
 SELECT CASE WHEN item->>'source'='core' THEN item->'external' ELSE item END AS row
 FROM jsonb_array_elements($1::jsonb) AS input(item)
 )
 SELECT NOT EXISTS (
 SELECT FROM entries e LEFT JOIN platform_external.directory d ON d.installation_id=(e.row->>'id')::uuid
 WHERE e.row IS NOT NULL AND (
 d.installation_id IS NULL OR d.link_state IS DISTINCT FROM e.row->>'link_state'
 OR (d.link_state='verified' AND d.candidate_id IS DISTINCT FROM (e.row->>'account_id')::uuid)
 OR (e.row->>'status'='started' AND d.started_at IS DISTINCT FROM (e.row->>'started_at')::timestamptz)))`, items).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return errManagerCursor
	}
	return nil
}
