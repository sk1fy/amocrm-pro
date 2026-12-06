package amocrm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

type amoMarketPage struct {
	noContent bool
	Page      *int `json:"_page"`
	Total     *int `json:"_total_items"`
	Pages     *int `json:"_page_count"`
	Links     *struct {
		Next *struct {
			Href string `json:"href"`
		} `json:"next"`
	} `json:"_links"`
	Embedded *struct {
		Widgets []struct {
			Code   string `json:"code"`
			Active *bool  `json:"is_active_in_account"`
		} `json:"widgets"`
	} `json:"_embedded"`
}

func (p *amoMarketPage) NoContent() { p.noContent = true }

func (c *Client) ObserveAmoMarket(ctx context.Context, installation uuid.UUID, codes []string) (serviceapi.ObservedAmoMarket, error) {
	const pageSize, maxPages = 250, 32
	if !serviceapi.ValidPublicWidgetCodes(codes) {
		return nil, ErrIncompleteResponse
	}
	public := make(map[string]bool, len(codes))
	for _, code := range codes {
		public[code] = true
	}
	active := make(serviceapi.ObservedAmoMarket, len(codes))
	seen := make(map[string]bool)
	var total, pages *int
	var probeTail bool
	for page := 1; page <= maxPages; page++ {
		var response amoMarketPage
		path := fmt.Sprintf("/api/v4/widgets?limit=%d&page=%d", pageSize, page)
		if err := c.DoJSON(ctx, installation, http.MethodGet, path, nil, &response); err != nil {
			return nil, err
		}
		more := response.Links != nil && response.Links.Next != nil
		if probeTail {
			// An unlinked full page without a total needs an independent
			// empty-page witness. An advertised next page must contain records.
			if response.noContent || (response.Embedded != nil && response.Embedded.Widgets != nil &&
				len(response.Embedded.Widgets) == 0 && !more &&
				(response.Page == nil || *response.Page == page) &&
				(response.Total == nil || *response.Total == len(seen)) &&
				(response.Pages == nil || *response.Pages == page-1)) {
				return active, nil
			}
			return nil, ErrIncompleteResponse
		}
		if response.Embedded == nil || response.Embedded.Widgets == nil ||
			response.Page != nil && *response.Page != page || len(response.Embedded.Widgets) > pageSize ||
			page > 1 && len(response.Embedded.Widgets) == 0 {
			return nil, ErrIncompleteResponse
		}
		for _, widget := range response.Embedded.Widgets {
			if widget.Code == "" || len(widget.Code) > 256 || seen[widget.Code] {
				return nil, ErrIncompleteResponse
			}
			seen[widget.Code] = true
			if public[widget.Code] {
				if widget.Active == nil {
					return nil, ErrIncompleteResponse
				}
				active[widget.Code] = *widget.Active
			}
		}
		if (more && (response.Links.Next.Href == "" || len(response.Embedded.Widgets) == 0)) ||
			!agreePageMetadata(&total, response.Total, pageSize*maxPages) ||
			!agreePageMetadata(&pages, response.Pages, maxPages) {
			return nil, ErrIncompleteResponse
		}
		if !more && total == nil && pages == nil && len(response.Embedded.Widgets) == pageSize {
			probeTail = true
			continue
		}
		if !consistentObservedPage(page, len(response.Embedded.Widgets), len(seen), more, total, pages) {
			return nil, ErrIncompleteResponse
		}
		if !more {
			if total == nil && pages == nil && response.Links == nil {
				return nil, ErrIncompleteResponse
			}
			return active, nil
		}
	}
	return nil, ErrIncompleteResponse
}

const ownMarketPath = "/ajax/settings/widgets/category/own_integrations/1"

type ownMarketWidget struct {
	Code    string `json:"code"`
	Type    string `json:"type"`
	Status  string `json:"status"`
	Private *bool  `json:"is_private"`
	Active  *bool  `json:"active"`
}

func (c *Client) ObserveMarketInstallations(ctx context.Context, installation uuid.UUID, codes []string) (serviceapi.ObservedMarketInstallations, error) {
	var observation serviceapi.ObservedMarketInstallations
	if !serviceapi.ValidPublicWidgetCodes(codes) {
		return observation, ErrIncompleteResponse
	}
	access, err := c.tokens.Token(ctx, installation)
	if err != nil {
		return observation, err
	}
	public := make(map[string]bool, len(codes))
	for _, code := range codes {
		public[code] = true
	}
	observation.Active = make(serviceapi.ObservedAmoMarket)
	const limit, maxPages = 19, 128
	seen := make(map[string]bool)
	total, loaded := -1, 0
	var first []ownMarketWidget
	reauthChecked := false
	readPage := func(limit, offset int) ([]ownMarketWidget, int, error) {
		rows, count, err := c.readMarketInstallationsPage(ctx, access, limit, offset)
		var upstream *APIError
		if reauthChecked || !errors.As(err, &upstream) || upstream.Kind != ErrorUnauthorized {
			return rows, count, err
		}

		// Only the official account endpoint may refresh credentials or mark
		// the installation for reauthorization. The storefront alone cannot.
		reauthChecked = true
		var identity struct {
			ID int64 `json:"id"`
		}
		if err := c.DoJSON(ctx, installation, http.MethodGet, "/api/v4/account", nil, &identity); err != nil {
			return nil, 0, err
		}
		refreshed, refreshErr := c.tokens.Token(ctx, installation)
		if refreshErr != nil {
			return nil, 0, refreshErr
		}
		if identity.ID <= 0 || identity.ID != access.AccountID || refreshed.AccountID != access.AccountID ||
			refreshed.AccountDomain != access.AccountDomain || refreshed.IntegrationID != access.IntegrationID ||
			refreshed.InstallationID != access.InstallationID {
			return nil, 0, ErrIncompleteResponse
		}
		if refreshed.TokenVersion == access.TokenVersion {
			return nil, 0, err
		}
		access = refreshed
		return c.readMarketInstallationsPage(ctx, access, limit, offset)
	}
	for page := 0; page < maxPages; page++ {
		rows, count, err := readPage(limit, page*limit)
		if err != nil {
			return serviceapi.ObservedMarketInstallations{}, err
		}
		if total != -1 && total != count || count < 0 || count > maxPages*limit ||
			page > 0 && len(rows) > limit || count > 0 && (loaded+len(rows) > count || len(rows) == 0) {
			return serviceapi.ObservedMarketInstallations{}, ErrIncompleteResponse
		}
		total = count
		if page == 0 && count == 0 && len(rows) == limit {
			first = rows
		}
		if page == 1 && first != nil && sameOwnMarketRows(first, rows) {
			probe, probeCount, err := readPage(1, 0)
			if err != nil {
				return serviceapi.ObservedMarketInstallations{}, err
			}
			// A complete unpaginated list ignores both the offset and the
			// requested limit. A repeated page alone does not prove that.
			if probeCount == 0 && len(probe) > 1 && sameOwnMarketRows(first, probe) {
				return observation, nil
			}
			return serviceapi.ObservedMarketInstallations{}, ErrIncompleteResponse
		}
		for _, row := range rows {
			if row.Code != "" {
				if seen[row.Code] {
					return serviceapi.ObservedMarketInstallations{}, ErrIncompleteResponse
				}
				seen[row.Code] = true
			}
			if !public[row.Code] {
				continue
			}
			switch {
			case row.Private == nil || *row.Private || row.Type != "widget":
				observation.Excluded = append(observation.Excluded, row.Code)
			case row.Status == "installed" && row.Active != nil && *row.Active:
				observation.Active[row.Code] = true
			}
		}
		loaded += len(rows)
		// amoCRM also serves a complete unpaginated storefront (count=0,
		// with more than the requested limit in the first response).
		if count > 0 && loaded == count || count == 0 && len(rows) != limit {
			return observation, nil
		}
		if len(rows) != limit {
			return serviceapi.ObservedMarketInstallations{}, ErrIncompleteResponse
		}
	}
	return serviceapi.ObservedMarketInstallations{}, ErrIncompleteResponse
}

func sameOwnMarketRows(a, b []ownMarketWidget) bool {
	if len(a) != len(b) {
		return false
	}
	type rowKey struct {
		code, kind, status string
		private, active    int8
	}
	flag := func(value *bool) int8 {
		if value == nil {
			return -1
		}
		if *value {
			return 1
		}
		return 0
	}
	count := func(rows []ownMarketWidget) map[rowKey]int {
		keys := make(map[rowKey]int, len(rows))
		for _, row := range rows {
			keys[rowKey{row.Code, row.Type, row.Status, flag(row.Private), flag(row.Active)}]++
		}
		return keys
	}
	return maps.Equal(count(a), count(b))
}

func (c *Client) readMarketInstallationsPage(ctx context.Context, access AccessToken, limit, offset int) ([]ownMarketWidget, int, error) {
	if err := c.waitBudget(ctx, access); err != nil {
		return nil, 0, err
	}
	path := fmt.Sprintf("%s?limit=%d&offset=%d", ownMarketPath, limit, offset)
	status, headers, response, err := c.request(ctx, access, http.MethodGet, path, nil)
	if err != nil {
		return nil, 0, err
	}
	if status != http.StatusOK {
		return nil, 0, classifyResponse(status, headers, time.Now())
	}
	var page struct {
		Count        *int            `json:"count"`
		Integrations json.RawMessage `json:"integrations"`
	}
	if json.Unmarshal(response, &page) != nil || page.Count == nil || len(page.Integrations) == 0 {
		return nil, 0, ErrIncompleteResponse
	}
	var rows []ownMarketWidget
	switch page.Integrations[0] {
	case '[':
		err = json.Unmarshal(page.Integrations, &rows)
	case '{':
		var indexed map[string]ownMarketWidget
		err = json.Unmarshal(page.Integrations, &indexed)
		for _, row := range indexed {
			rows = append(rows, row)
		}
	default:
		return nil, 0, ErrIncompleteResponse
	}
	if err != nil {
		return nil, 0, ErrIncompleteResponse
	}
	return rows, *page.Count, nil
}
