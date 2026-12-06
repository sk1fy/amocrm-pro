package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/companycrm"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	"github.com/sk1fy/amocrm-pro/internal/platform/postgres"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

const host = "rakurscrm.amocrm.ru"

var categories = []string{
	"chats_and_messengers", "telephony", "email_and_sms", "invoices", "analytics",
	"documents", "retail", "bots", "tasks", "access_control", "interface_and_usability",
	"industry_integrations", "website_integrations", "duplicates", "useful_services",
}

type entry struct {
	Code     string `json:"code"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Mark     string `json:"mark"`
}

type categoryItem struct {
	ID       int64  `json:"id"`
	Code     string `json:"code"`
	Name     string `json:"name"`
	Category string `json:"category_code"`
	Private  *bool  `json:"is_private"`
	Type     string `json:"type"`
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	version := 1
	if value := os.Getenv("ACTIVE_ENCRYPTION_KEY_VERSION"); value != "" {
		var err error
		version, err = strconv.Atoi(value)
		if err != nil {
			return errors.New("invalid Core encryption key version")
		}
	}
	keys, err := cryptox.ParseKeyRing(os.Getenv("ENCRYPTION_KEYS"), version)
	if err != nil {
		return errors.New("Core keyring unavailable")
	}
	id, idErr := uuid.Parse(os.Getenv("COMPANY_CRM_INSTALLATION_ID"))
	integration, integrationErr := uuid.Parse(os.Getenv("COMPANY_CRM_INTEGRATION_ID"))
	if idErr != nil || integrationErr != nil {
		return errors.New("company CRM OAuth binding is required")
	}
	pool, err := postgres.Open(ctx, os.Getenv("DATABASE_URL"), "amo-market-catalog", 1)
	if err != nil {
		return errors.New("Core database unavailable")
	}
	defer pool.Close()
	binding := companycrm.Binding{AccountID: 9780360, InstallationID: id, IntegrationID: integration}
	store := companycrm.Store{Pool: pool, Binding: binding, IntegrationCode: "rakurscrm-manager"}
	if _, err := store.Resolve(ctx); err != nil {
		return errors.New("company CRM binding unavailable")
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	tokens := companycrm.ScopedTokens{Binding: binding, Host: host,
		Provider: oauth.NewTokenProvider(pool, keys, oauth.NewGateway(amocrm.NewOAuthClient(client)))}
	token, err := tokens.Token(ctx, id)
	if err != nil {
		return errors.New("company CRM OAuth unavailable")
	}
	items, err := readCatalog(ctx, client, token.Value, "https://"+host)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Version string  `json:"version"`
		Widgets []entry `json:"widgets"`
	}{"amocrm-public-v1", items})
}

func readCatalog(ctx context.Context, client *http.Client, token, origin string) ([]entry, error) {
	approved := make(map[string]entry)
	excluded := make(map[string]bool)
	for _, category := range categories {
		const limit = 250
		expected := -1
		seen := make(map[string]int)
		for offset := 0; ; offset += limit {
			items, count, err := readPage(ctx, client, token, origin, category, limit, offset)
			if err != nil {
				return nil, err
			}
			if expected != -1 && count != expected || count < 0 || count > serviceapi.MaxPublicWidgetCodes ||
				len(items) > limit || offset < count && len(items) == 0 {
				return nil, fmt.Errorf("incomplete amoMarket category %s", category)
			}
			expected = count
			progress := false
			for _, item := range items {
				key := item.Code
				if item.ID > 0 {
					key = strconv.FormatInt(item.ID, 10) + ":" + item.Code
				}
				if key != "" {
					if previous, exists := seen[key]; exists && previous != offset {
						return nil, fmt.Errorf("amoMarket category %s overlaps an earlier page at offset %d", category, offset)
					}
					progress = true
					seen[key] = offset
				}
				if item.Code == "" {
					continue
				}
				if item.Private == nil || *item.Private {
					excluded[item.Code] = true
					continue
				}
				if item.Type != "widget" || !serviceapi.ValidPublicWidgetCodes([]string{item.Code}) {
					continue
				}
				name := catalogName(item.Name)
				if name == "" {
					name = item.Code
				}
				value := entry{Code: item.Code, Name: name, Category: category, Mark: "unknown"}
				current, exists := approved[item.Code]
				if !exists || item.Category == category && current.Category != category {
					approved[item.Code] = value
				}
			}
			if offset > 0 && !progress {
				return nil, fmt.Errorf("amoMarket category %s did not advance at offset %d", category, offset)
			}
			// count controls the offsets and can include entries filtered by amoCRM.
			if offset+limit >= count {
				break
			}
		}
	}
	items := make([]entry, 0, len(approved))
	for code, item := range approved {
		if !excluded[code] {
			items = append(items, item)
		}
	}
	if len(items) == 0 || len(items) > serviceapi.MaxPublicWidgetCodes {
		return nil, errors.New("amoMarket catalogue size is invalid")
	}
	slices.SortFunc(items, func(a, b entry) int { return strings.Compare(a.Code, b.Code) })
	return items, nil
}

func readPage(ctx context.Context, client *http.Client, token, origin, category string, limit, offset int) ([]categoryItem, int, error) {
	url := fmt.Sprintf("%s/ajax/settings/widgets/category/%s/1?limit=%d&offset=%d", origin, category, limit, offset)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Referer", origin)
	res, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("amoMarket category %s offset %d failed", category, offset)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("amoMarket category %s offset %d returned HTTP %d", category, offset, res.StatusCode)
	}
	var page struct {
		Count        *int
		Integrations json.RawMessage
	}
	if json.NewDecoder(http.MaxBytesReader(nil, res.Body, 32<<20)).Decode(&page) != nil ||
		page.Count == nil || len(page.Integrations) == 0 {
		return nil, 0, fmt.Errorf("invalid amoMarket category %s response", category)
	}
	var items []categoryItem
	switch page.Integrations[0] {
	case '[':
		err = json.Unmarshal(page.Integrations, &items)
	case '{':
		var indexed map[string]categoryItem
		err = json.Unmarshal(page.Integrations, &indexed)
		for _, item := range indexed {
			items = append(items, item)
		}
	default:
		err = errors.New("invalid integration list")
	}
	if err != nil {
		return nil, 0, fmt.Errorf("invalid amoMarket category %s integrations", category)
	}
	return items, *page.Count, nil
}

func catalogName(value string) string {
	value = strings.Join(strings.FieldsFunc(value, func(ch rune) bool {
		return unicode.IsControl(ch) || unicode.IsSpace(ch)
	}), " ")
	runes := []rune(value)
	if len(runes) > 200 {
		return strings.TrimSpace(string(runes[:200]))
	}
	return value
}
