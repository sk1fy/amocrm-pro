package amocrm

import (
	"context"
	"encoding/json"
	"fmt"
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

const ownMarketPath = "/ajax/settings/widgets/category/own_integrations/1?limit=19&offset=0"

type ownMarketWidget struct {
	Code    string `json:"code"`
	Type    string `json:"type"`
	Status  string `json:"status"`
	Private *bool  `json:"is_private"`
	Active  *bool  `json:"active"`
}

// ReconcileMarketInstallations includes installed storefront widgets missing from the v4 widget list.
func (c *Client) ReconcileMarketInstallations(ctx context.Context, installation uuid.UUID, codes []string, observed serviceapi.ObservedAmoMarket) error {
	access, err := c.tokens.Token(ctx, installation)
	if err != nil {
		return err
	}
	if err := c.waitBudget(ctx, access); err != nil {
		return err
	}
	status, headers, response, err := c.request(ctx, access, http.MethodGet, ownMarketPath, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return classifyResponse(status, headers, time.Now())
	}
	var page struct {
		Count        *int            `json:"count"`
		Integrations json.RawMessage `json:"integrations"`
	}
	if json.Unmarshal(response, &page) != nil || page.Count == nil || len(page.Integrations) == 0 {
		return ErrIncompleteResponse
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
		return ErrIncompleteResponse
	}
	if err != nil || *page.Count < 0 || *page.Count > len(rows) {
		return ErrIncompleteResponse
	}

	public := make(map[string]bool, len(codes))
	for _, code := range codes {
		public[code] = true
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if !public[row.Code] {
			continue
		}
		if seen[row.Code] {
			return ErrIncompleteResponse
		}
		seen[row.Code] = true
		switch {
		case row.Private == nil || *row.Private || row.Type != "widget":
			delete(observed, row.Code)
		case row.Status == "installed" && row.Active != nil && *row.Active:
			observed[row.Code] = true
		case row.Status == "install" && row.Active != nil && !*row.Active:
			observed[row.Code] = false
		default:
			delete(observed, row.Code)
		}
	}
	return nil
}
