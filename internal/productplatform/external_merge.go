package productplatform

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const externalSearch = ` AND ($3='' OR strpos(d.amo_account_id::text,$3)>0 OR strpos(lower(d.domain),lower($3))>0
 OR strpos(lower(d.account_name),lower($3))>0 OR strpos(lower(d.name),lower($3))>0
 OR strpos(lower(d.product_name),lower($3))>0 OR strpos('sona_a5x',lower($3))>0
 OR ($3 ~ '^[0-9()+ .-]+$' AND length(regexp_replace($3,'[^0-9]','','g'))>=3 AND
 strpos(d.phone,regexp_replace(regexp_replace($3,'[^0-9]','','g'),'^8([0-9]{10})$','7\1'))>0)) `

func (m managerHTTP) findExternal(ctx context.Context, tx pgx.Tx, q, suffix string, args ...any) ([]externalInstallation, error) {
	params := append([]any{m.options.External.Product, m.options.WidgetObservationDays, q}, args...)
	rows, err := tx.Query(ctx, externalRows+externalSearch+suffix, params...)
	if err != nil {
		return nil, errExternalRead
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (externalInstallation, error) { return scanExternal(row) })
	if err != nil {
		return nil, errExternalRead
	}
	return items, nil
}

type directoryEntry struct {
	id           uuid.UUID
	date         time.Time
	amo          string
	name, domain *string
	license      *time.Time
	item         any
}

func encodeDirectory(entries []directoryEntry, p *directoryPage) error {
	p.Items = make([]json.RawMessage, len(entries))
	for i, e := range entries {
		value, err := json.Marshal(e.item)
		if err != nil {
			return err
		}
		p.Items[i] = value
	}
	return nil
}

func (m managerHTTP) mergeInstallations(ctx context.Context, tx pgx.Tx, p *directoryPage, f installationFilters, installedOnly bool) error {
	core := installationPage{SnapshotAt: p.SnapshotAt}
	items, err := matchingInstallations(ctx, tx, f, &core)
	if err != nil {
		return err
	}
	entries := make([]directoryEntry, 0, len(items))
	byConnection := strings.Contains(f.Sort, "last_connected_at")
	for i := range items {
		item := &items[i]
		at := item.InstalledAt
		if byConnection {
			at = item.LastConnectedAt
		}
		entries = append(entries, directoryEntry{id: item.ID, date: at, item: coreRow{Source: "core", Core: item}})
	}
	if (f.Line == "" || f.Line == "FREE") && (f.Product == nil || *f.Product == m.options.External.Product) && f.Authorization == "" && f.Access == "" &&
		f.Lifecycle != "removed" && f.Kind != "reinstall" && (f.LastLifecycle == "" || f.LastLifecycle == "installed") {
		extra, err := m.findExternal(ctx, tx, f.Q, `AND ($4::timestamptz IS NULL OR coalesce(d.installed_at,d.started_at)>=$4)
 AND ($5::timestamptz IS NULL OR coalesce(d.installed_at,d.started_at)<$5)
 AND (NOT $6 OR d.installed_at IS NOT NULL) AND (NOT $7 OR d.mode='new')
 AND ($8='' OR $8=CASE WHEN d.installed_at IS NULL THEN 'pending' ELSE 'activated' END)
 AND NOT EXISTS(SELECT FROM platform_manager.installation_directory i WHERE i.account_id=d.candidate_id AND i.product_id=d.product_id)
 LIMIT 10001`, f.start, f.before, installedOnly || f.LastLifecycle != "", f.Kind == "install", f.Activation)
		if err != nil {
			return err
		}
		if len(extra) > managerSnapshotRows {
			return errManagerQueryTooBroad
		}
		for i := range extra {
			v := &extra[i]
			core.QueueCounts.Total++
			if v.Review.Reviewed {
				core.QueueCounts.Reviewed++
			} else {
				core.QueueCounts.Unreviewed++
			}
			if f.Review != "" && v.Review.Reviewed != (f.Review == "reviewed") {
				continue
			}
			p.External++
			core.Summary.Total++
			if v.Review.Reviewed {
				core.Summary.Reviewed++
			} else {
				core.Summary.Unreviewed++
			}
			at := v.Installed
			if at == nil {
				p.Attempts++
				at = v.Started
				if v.expires.Before(p.expires) {
					p.expires = *v.expires
				}
			} else if byConnection {
				at = v.LastInstalled
			}
			entries = append(entries, directoryEntry{id: v.ID, date: *at, item: v})
		}
	}
	if len(entries) > managerSnapshotRows {
		return errManagerQueryTooBroad
	}
	slices.SortFunc(entries, func(a, b directoryEntry) int {
		order := a.date.Compare(b.date)
		if order == 0 {
			order = uuidCompare(a.id, b.id)
		}
		if !f.Ascending {
			return -order
		}
		return order
	})
	p.Queue = core.QueueCounts
	p.Summary, _ = json.Marshal(core.Summary)
	return encodeDirectory(entries, p)
}

func (m managerHTTP) mergeAccounts(ctx context.Context, tx pgx.Tx, p *directoryPage, f accountFilters) error {
	var phone *string
	phone, err := readActivationPhone(ctx, tx, f.ActivationEpisode)
	if err != nil {
		return err
	}
	p.ActivationPhone = phone
	extra := map[string]*externalInstallation{}
	matched := []uuid.UUID{}
	if f.Portrait == nil && f.ActivationEpisode == nil && f.DataGroup == "" && f.LicenseFrom == "" && f.LicenseTo == "" && f.LicenseBefore == nil &&
		f.RenewalChannel == "" && len(f.Classification) == 0 && (f.Product == nil || *f.Product == m.options.External.Product) && (f.Tariff == "" || f.Tariff == "FREE") {
		rows, err := m.findExternal(ctx, tx, f.Q, `AND d.installed_at IS NOT NULL
 AND ($4::int IS NULL OR d.users_active>=$4) AND ($5::int IS NULL OR d.users_active<=$5) LIMIT 40001`, f.UsersMin, f.UsersMax)
		if err != nil {
			return err
		}
		if len(rows) > accountSnapshotRows {
			return errManagerSnapshotLimit
		}
		for i := range rows {
			v := &rows[i]
			extra[v.AmoAccount] = v
			if v.candidate != nil {
				matched = append(matched, *v.candidate)
			}
		}
	}
	from, params, err := accountSelection(ctx, tx, f, accountPage{ActivationPhone: phone})
	if err != nil {
		return err
	}
	args := params(accountSnapshotRows + 1)
	if len(matched) > 0 {
		args = append(args, matched)
		from += " OR a.account_id=ANY($" + strconv.Itoa(len(args)) + "::uuid[])"
	}
	rows, err := tx.Query(ctx, `SELECT a.account_id,a.amo_account_id::text,`+managerAccountName+`,i.current_domain,l.license_until,`+accountListJSON+from+` LIMIT $12`, args...)
	if err != nil {
		return err
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (directoryEntry, error) {
		var e directoryEntry
		var raw json.RawMessage
		if err := row.Scan(&e.id, &e.amo, &e.name, &e.domain, &e.license, &raw); err != nil {
			return e, err
		}
		e.item = coreRow{Source: "core", Core: raw, External: extra[e.amo]}
		delete(extra, e.amo)
		return e, nil
	})
	if err != nil {
		return err
	}
	p.External = len(extra) + len(matched)
	for _, item := range extra {
		entries = append(entries, directoryEntry{id: item.ExternalAccount, amo: item.AmoAccount, name: item.Name, domain: &item.Domain, item: item})
	}
	if len(entries) > accountSnapshotRows {
		return errManagerSnapshotLimit
	}
	slices.SortFunc(entries, func(a, b directoryEntry) int {
		var order int
		switch f.Sort {
		case "current_domain":
			order = compareDirectoryText(a.domain, b.domain)
		case "display_name":
			order = compareDirectoryText(a.name, b.name)
		case "license_until", "-license_until":
			if a.license != nil && b.license != nil {
				order = a.license.Compare(*b.license)
				if f.Sort == "-license_until" {
					order = -order
				}
			} else if a.license != nil {
				return -1
			} else if b.license != nil {
				return 1
			}
		}
		if order != 0 {
			return order
		}
		if len(a.amo) != len(b.amo) {
			return cmp.Compare(len(a.amo), len(b.amo))
		}
		if a.amo != b.amo {
			return strings.Compare(a.amo, b.amo)
		}
		return uuidCompare(a.id, b.id)
	})
	overview, err := accountOverview(ctx, tx)
	if err != nil {
		return err
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM platform_external.directory WHERE product_id=$1 AND installed_at IS NOT NULL AND candidate_id IS NULL`, m.options.External.Product).Scan(&count); err != nil {
		return errExternalRead
	}
	all := overview["all"]
	all.Total += count
	all.ByClassification["unclassified"] += count
	overview["all"] = all
	p.Summary, _ = json.Marshal(accountSummary{Total: len(entries), Overview: overview})
	return encodeDirectory(entries, p)
}
func compareDirectoryText(a, b *string) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return 1
	}
	if b == nil {
		return -1
	}
	return strings.Compare(strings.ToLower(*a), strings.ToLower(*b))
}
