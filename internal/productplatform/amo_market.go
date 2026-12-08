package productplatform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/queue"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/servicerpc/platformpb"
	"google.golang.org/grpc"
)

type AmoMarketConfig struct {
	accounts         []int64
	allAccounts      bool
	catalog          *amoMarketCatalogFile
	coverage         string
	widgets          map[string]marketWidget
	verifiedRemovals map[string]bool
	codes            []string
}

type marketWidget struct {
	Code     string  `json:"code"`
	Name     string  `json:"name"`
	Category *string `json:"category"`
	Mark     string  `json:"mark"`
}

var (
	marketCoveragePattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
	marketDomainPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}\.(amocrm\.ru|amocrm\.com|kommo\.com|amocrm\.test)$`)
)

func validMarketText(value string, maxRunes int) bool {
	return value != "" && strings.TrimSpace(value) == value && utf8.RuneCountInString(value) <= maxRunes &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func marketAccountName(name, domain string) string {
	cleaned := strings.TrimSpace(strings.Map(func(ch rune) rune {
		if unicode.IsControl(ch) {
			return ' '
		}
		return ch
	}, name))
	runes := []rune(cleaned)
	if len(runes) > 200 {
		cleaned = strings.TrimSpace(string(runes[:200]))
	}
	if cleaned == "" {
		return domain
	}
	return cleaned
}

func ParseAmoMarketConfig(accounts, registry string) (*AmoMarketConfig, error) {
	if accounts == "" && registry == "" {
		return nil, nil
	}
	out, err := parseAmoMarketAccounts(accounts)
	if err != nil {
		return nil, err
	}
	out.widgets = make(map[string]marketWidget)
	out.verifiedRemovals = make(map[string]bool)
	invalid := errors.New("invalid Platform amoMarket public catalogue")
	if len(registry) > marketRegistryMaxBytes {
		return nil, invalid
	}
	var input struct {
		Version string `json:"version"`
		Widgets []struct {
			marketWidget
			RemovalVerified bool `json:"removal_verified"`
		} `json:"widgets"`
	}
	decoder := json.NewDecoder(strings.NewReader(registry))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF || !marketCoveragePattern.MatchString(input.Version) {
		return nil, invalid
	}
	for _, widget := range input.Widgets {
		if !validMarketText(widget.Name, 200) ||
			widget.Category != nil && !validMarketText(*widget.Category, 100) ||
			(widget.Mark != "unknown" && widget.Mark != "partner" && widget.Mark != "ours") {
			return nil, invalid
		}
		out.codes = append(out.codes, widget.Code)
		out.widgets[widget.Code] = widget.marketWidget
		out.verifiedRemovals[widget.Code] = widget.RemovalVerified
	}
	if !serviceapi.ValidPublicWidgetCodes(out.codes) {
		return nil, invalid
	}
	slices.Sort(out.codes)
	sorted := make([]marketWidget, 0, len(out.codes))
	for _, code := range out.codes {
		sorted = append(sorted, out.widgets[code])
	}
	metadata, err := json.Marshal(sorted)
	if err != nil {
		return nil, invalid
	}
	out.coverage = fmt.Sprintf("%s:%x", input.Version, sha256.Sum256(metadata))
	return out, nil
}

func parseAmoMarketAccounts(accounts string) (*AmoMarketConfig, error) {
	out := &AmoMarketConfig{}
	invalid := errors.New("invalid Platform amoMarket account scope")
	if len(accounts) > 4096 {
		return nil, invalid
	}
	out.allAccounts = accounts == "all-eligible"
	if !out.allAccounts {
		for _, raw := range strings.Split(accounts, ",") {
			id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
			if err != nil || id < 1 || slices.Contains(out.accounts, id) {
				return nil, invalid
			}
			out.accounts = append(out.accounts, id)
		}
	}
	return out, nil
}

const marketRegistryMaxBytes = 2 << 20

type amoMarketCatalogFile struct {
	mu       sync.Mutex
	path     string
	accounts string
	info     os.FileInfo
	registry *AmoMarketConfig
}

func LoadAmoMarketConfig(accounts, registry, path string) (*AmoMarketConfig, error) {
	if path == "" {
		if accounts == "all-eligible" {
			return nil, errors.New("all-eligible amoMarket scope requires a catalogue file")
		}
		return ParseAmoMarketConfig(accounts, registry)
	}
	if registry != "" {
		return nil, errors.New("configure only one amoMarket catalogue source")
	}
	config, err := parseAmoMarketAccounts(accounts)
	if err != nil {
		return nil, err
	}
	config.catalog = &amoMarketCatalogFile{path: path, accounts: accounts}
	return config, nil
}

func (f *amoMarketCatalogFile) load() (*AmoMarketConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	file, err := os.Open(f.path)
	if err != nil {
		return nil, errors.New("amoMarket catalogue file unavailable")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > marketRegistryMaxBytes ||
		time.Since(info.ModTime()) > 24*time.Hour {
		return nil, errors.New("amoMarket catalogue file invalid or stale")
	}
	if f.info != nil && os.SameFile(info, f.info) && info.ModTime() == f.info.ModTime() && info.Size() == f.info.Size() {
		return f.registry, nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, marketRegistryMaxBytes+1))
	if err != nil || len(raw) == 0 {
		return nil, errors.New("amoMarket catalogue file unreadable")
	}
	parsed, err := ParseAmoMarketConfig(f.accounts, string(raw))
	if err != nil {
		return nil, err
	}
	// A catalogue row does not establish how a confirmed disconnection is reported.
	clear(parsed.verifiedRemovals)
	parsed.catalog = f
	f.info, f.registry = info, parsed
	return parsed, nil
}

func (c *AmoMarketConfig) current() (*AmoMarketConfig, error) {
	if c.catalog == nil {
		return c, nil
	}
	return c.catalog.load()
}

func (c *AmoMarketConfig) sourceCoverage() string {
	if c.catalog != nil {
		// A published catalogue update does not change the OAuth authority for confirmed status.
		return strings.SplitN(c.coverage, ":", 2)[0]
	}
	return c.coverage
}

func (c *AmoMarketConfig) accountIDs() []int64 {
	if c == nil {
		return nil
	}
	return c.accounts
}

func (c *AmoMarketConfig) russianOnly() bool {
	return c != nil && (c.catalog != nil || c.allAccounts)
}

func (c *AmoMarketConfig) allowed(id int64) bool {
	return c != nil && (c.allAccounts || slices.Contains(c.accounts, id))
}

func (o *AccountObserver) SetAmoMarket(config *AmoMarketConfig) {
	o.market = config
}

type marketObservation struct {
	active   map[string]bool
	excluded []string
	registry *AmoMarketConfig
}

type amoMarketGateway interface {
	ObserveAmoMarket(context.Context, *platformpb.ObserveAmoMarketRequest, ...grpc.CallOption) (*platformpb.AccountObservation, error)
}

func amoMarketSource(ctx context.Context, db accountScopeReader, account uuid.UUID, russianOnly bool) (sourceScope, error) {
	var scope sourceScope
	err := db.QueryRow(ctx, `
		SELECT amo_account_id,installation_id,integration_id,generation,authorization_sequence
		FROM platform_manager.account_read_sources m
		WHERE account_id=$1 AND NOT observation_only
		AND (NOT $2 OR EXISTS(SELECT FROM platform_manager.account_identities ai
		    WHERE ai.account_id=m.account_id AND ai.current_domain LIKE '%.amocrm.ru'))
		AND NOT EXISTS(SELECT FROM platform_manager.account_refresh_exclusions x WHERE x.account_id=m.account_id AND (x.manual_block OR x.technical))
		ORDER BY installation_id LIMIT 1`, account, russianOnly).
		Scan(&scope.AmoAccount, &scope.Installation, &scope.Integration, &scope.Generation, &scope.AuthorizationSequence)
	return scope, err
}

func (o *AccountObserver) readAmoMarket(ctx context.Context, account uuid.UUID) (sourceScope, accountObservation, queue.Outcome) {
	var obs accountObservation
	scope, err := amoMarketSource(ctx, o.pool, account, o.market.russianOnly())
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return scope, obs, o.missingSource(ctx, account)
	case err != nil:
		return scope, obs, queue.Outcome{FailureCode: accountSourceUnavailable, Retry: true}
	case !o.market.allowed(scope.AmoAccount):
		return scope, obs, queue.Outcome{FailureCode: "market_account_not_in_pilot"}
	}
	market, err := o.market.current()
	if err != nil {
		return scope, obs, queue.Outcome{FailureCode: "market_catalog_unavailable", Retry: true}
	}
	gateway, ok := o.gateway.(amoMarketGateway)
	if !ok {
		return scope, obs, queue.Outcome{FailureCode: accountSourceUnavailable}
	}
	response, err := gateway.ObserveAmoMarket(ctx, &platformpb.ObserveAmoMarketRequest{
		Scope: &platformpb.ObserveAccountRequest{
			AmoAccountId: scope.AmoAccount, CoreInstallationId: scope.Installation.String(), IntegrationId: scope.Integration.String(),
			Generation: uint64(scope.Generation), AuthorizationSequence: uint64(scope.AuthorizationSequence),
		},
		PublicCodes: market.codes, IncludeMarketInstallations: market.catalog != nil,
	})
	if err != nil {
		return scope, obs, accountGatewayOutcome(err)
	}
	at, result := response.GetObservedAt(), response.GetAmoMarket()
	if at.CheckValid() != nil || result == nil || market.catalog != nil && (!result.GetMarketInstallationsChecked() || !result.GetVisibilityChecked()) || at.AsTime().Year() < 2000 ||
		at.AsTime().After(time.Now().Add(time.Minute)) || len(result.Active) > len(market.codes) {
		return scope, obs, queue.Outcome{FailureCode: "source_incomplete", Retry: true}
	}
	for code := range result.Active {
		if _, approved := market.widgets[code]; !approved {
			return scope, obs, queue.Outcome{FailureCode: "source_incomplete", Retry: true}
		}
	}
	seenExcluded := make(map[string]bool, len(result.ExcludedCodes))
	for _, code := range result.ExcludedCodes {
		_, approved := market.widgets[code]
		_, observed := result.Active[code]
		if !approved || observed || seenExcluded[code] {
			return scope, obs, queue.Outcome{FailureCode: "source_incomplete", Retry: true}
		}
		seenExcluded[code] = true
	}
	obs.At = at.AsTime().Truncate(time.Microsecond)
	obs.AmoMarket = &marketObservation{active: result.Active, excluded: result.ExcludedCodes, registry: market}
	return scope, obs, queue.Outcome{}
}

func amoMarketJobPolicy(ctx context.Context, db accountScopeReader, job uuid.UUID) (enabled, legacyManual bool, err error) {
	// Existing command links identify jobs admitted before collection became scheduled-only.
	err = db.QueryRow(ctx, `SELECT enabled, EXISTS (
		SELECT FROM platform_manager.account_refresh_work WHERE component='amo_market' AND job_id=$1)
		FROM platform_manager.amo_market_settings`, job).Scan(&enabled, &legacyManual)
	return enabled, legacyManual, err
}

func skipAmoMarket(account, job uuid.UUID, failure string) queue.Completion {
	return queue.Completion{Publish: func(ctx context.Context, tx pgx.Tx) (queue.Outcome, error) {
		_, err := tx.Exec(ctx, `UPDATE platform_manager.account_refresh_slots SET next_check_at=statement_timestamp()
			WHERE account_id=$1 AND component='amo_market' AND job_id=$2`, account, job)
		return queue.Outcome{FailureCode: failure}, err
	}}
}

type marketFact struct {
	marketWidget
	Active      bool      `json:"active"`
	FirstSeenAt time.Time `json:"first_seen_at"`
	ObservedAt  time.Time `json:"observed_at"`
}

type marketSnapshot struct {
	ID            uuid.UUID    `json:"id"`
	Position      string       `json:"position"`
	Account       uuid.UUID    `json:"account_id"`
	AmoAccount    string       `json:"amo_account_id"`
	Name          string       `json:"name"`
	Domain        string       `json:"domain"`
	ObservedAt    time.Time    `json:"observed_at"`
	SourceEpoch   string       `json:"source_epoch"`
	Coverage      string       `json:"coverage"`
	Facts         []marketFact `json:"facts"`
	ExcludedCodes []string     `json:"excluded_codes,omitempty"`
}

func publishAmoMarket(ctx context.Context, tx pgx.Tx, account uuid.UUID, scope sourceScope, obs accountObservation) (queue.Outcome, error) {
	if _, err := lockAccountClassification(ctx, tx, account); err != nil {
		return queue.Outcome{}, err
	}
	var blocked bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_manager.account_refresh_exclusions
		WHERE account_id=$1 AND (manual_block OR technical))`, account).Scan(&blocked)
	if err != nil {
		return queue.Outcome{}, err
	}
	if blocked {
		return queue.Outcome{FailureCode: "account_blocked"}, nil
	}
	registry := obs.AmoMarket.registry
	source := sha256.Sum256(fmt.Appendf(nil, "%s/%s/%d/%d/%s", scope.Installation, scope.Integration, scope.Generation, scope.AuthorizationSequence, registry.sourceCoverage()))
	snapshot := marketSnapshot{
		ID: uuid.New(), Account: account, AmoAccount: strconv.FormatInt(scope.AmoAccount, 10), ObservedAt: obs.At,
		SourceEpoch: fmt.Sprintf("%x", source), Coverage: registry.coverage,
	}
	err = tx.QueryRow(ctx, `SELECT current_domain, display_name FROM platform_manager.account_identities WHERE account_id=$1 FOR SHARE`, account).
		Scan(&snapshot.Domain, &snapshot.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return queue.Outcome{FailureCode: "market_account_identity_unavailable", Retry: true}, nil
	}
	if err != nil {
		return queue.Outcome{}, err
	}
	if !marketDomainPattern.MatchString(snapshot.Domain) || registry.russianOnly() && !strings.HasSuffix(snapshot.Domain, ".amocrm.ru") {
		return queue.Outcome{FailureCode: "market_account_identity_unavailable", Retry: true}, nil
	}
	snapshot.Name = marketAccountName(snapshot.Name, snapshot.Domain)
	// Serialize outbox position assignment through commit. A consumer can never
	// see a later position while an earlier committed value is still in flight.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1579107215,4)`); err != nil {
		return queue.Outcome{}, err
	}
	var latest time.Time
	var priorExcluded []string
	err = tx.QueryRow(ctx, `SELECT observed_at, COALESCE(snapshot->'excluded_codes','[]'::jsonb)
		FROM platform_manager.amo_market_outbox WHERE account_id=$1`, account).Scan(&latest, &priorExcluded)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return queue.Outcome{}, err
	}
	if !obs.At.After(latest) {
		return queue.Outcome{}, nil
	}
	for _, code := range registry.codes {
		active, confirmed := obs.AmoMarket.active[code]
		if !confirmed || !active && !registry.verifiedRemovals[code] {
			continue
		}
		widget := registry.widgets[code]
		var factErr error
		if active {
			_, factErr = tx.Exec(ctx, `
				INSERT INTO platform_manager.amo_market_facts (account_id,code,name,category,mark,active,first_seen_at,observed_at,source_epoch)
				VALUES($1,$2,$3,$4,$5,true,$6,$6,$7)
				ON CONFLICT(account_id,code) DO UPDATE SET name=excluded.name,category=excluded.category,mark=excluded.mark,
					active=true,observed_at=excluded.observed_at,source_epoch=excluded.source_epoch`,
				account, code, widget.Name, widget.Category, widget.Mark, obs.At, snapshot.SourceEpoch)
		} else {
			_, factErr = tx.Exec(ctx, `UPDATE platform_manager.amo_market_facts SET active=false, observed_at=$3
				WHERE account_id=$1 AND code=$2 AND active AND source_epoch=$4`, account, code, obs.At, snapshot.SourceEpoch)
		}
		if factErr != nil {
			return queue.Outcome{}, factErr
		}
	}
	rows, err := tx.Query(ctx, `SELECT code,name,category,mark,active,first_seen_at,observed_at
		FROM platform_manager.amo_market_facts WHERE account_id=$1 ORDER BY code`, account)
	if err != nil {
		return queue.Outcome{}, err
	}
	facts, err := pgx.AppendRows(make([]marketFact, 0), rows, func(row pgx.CollectableRow) (marketFact, error) {
		var fact marketFact
		err := row.Scan(&fact.Code, &fact.Name, &fact.Category, &fact.Mark, &fact.Active, &fact.FirstSeenAt, &fact.ObservedAt)
		return fact, err
	})
	if err != nil {
		return queue.Outcome{}, err
	}
	excluded := make(map[string]bool, len(priorExcluded)+len(obs.AmoMarket.excluded))
	for _, code := range priorExcluded {
		excluded[code] = true
	}
	for _, code := range obs.AmoMarket.excluded {
		excluded[code] = true
	}
	snapshot.Facts = make([]marketFact, 0, len(facts))
	for _, fact := range facts {
		_, listed := registry.widgets[fact.Code]
		if registry.catalog != nil && !listed || excluded[fact.Code] && !obs.AmoMarket.active[fact.Code] {
			snapshot.ExcludedCodes = append(snapshot.ExcludedCodes, fact.Code)
			continue
		}
		snapshot.Facts = append(snapshot.Facts, fact)
	}
	var position int64
	if err := tx.QueryRow(ctx, `SELECT nextval('platform_manager.amo_market_snapshot_position')`).Scan(&position); err != nil {
		return queue.Outcome{}, err
	}
	snapshot.Position = strconv.FormatInt(position, 10)
	payload, err := json.Marshal(snapshot)
	if err != nil {
		return queue.Outcome{}, err
	}
	if len(payload) > 512<<10 {
		return queue.Outcome{}, errors.New("amoMarket snapshot exceeds transport limit")
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO platform_manager.amo_market_outbox(account_id,position,observed_at,snapshot)
		VALUES($1,$2,$3,$4) ON CONFLICT(account_id) DO UPDATE SET
			position=excluded.position,observed_at=excluded.observed_at,snapshot=excluded.snapshot`,
		account, position, obs.At, payload)
	return queue.Outcome{}, err
}
