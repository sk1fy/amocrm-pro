package amocrm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type WidgetState string

const (
	WidgetStateActive   WidgetState = "active"
	WidgetStateInactive WidgetState = "inactive"
	WidgetStateUnknown  WidgetState = "unknown"
)

// Safe, bounded diagnostic categories for widget list checks. They never
// contain response bodies, URLs, credentials or provider payloads.
const (
	WidgetCategoryHTTPError       = "http_error"
	WidgetCategoryTransport       = "transport_error"
	WidgetCategoryJSON            = "json_error"
	WidgetCategoryPagination      = "incomplete_pagination"
	WidgetCategoryRowAbsent       = "row_absent"
	WidgetCategoryIndeterminate   = "indeterminate"
	WidgetCategoryInvalidInput    = "invalid_input"
	WidgetCategoryInvalidAccount  = "invalid_account_domain"
	WidgetCategoryRequestCreation = "request_failed"
	WidgetCategoryDuplicate       = "duplicate_row"
	WidgetCategoryActiveField     = "active_field_missing"
)

type WidgetCheck struct {
	RetryAfter time.Duration
	State      WidgetState
	Version    string
	Reason     string
	Category   string
}

const widgetCheckPageSize = 250

type widgetRow struct {
	ClientUUID     *string
	Active         *bool
	Version        string
	VersionValid   bool
	VersionPresent bool
}

type widgetListPage struct {
	noContent bool
	present   bool

	pagePresent  bool
	page         *int
	totalPresent bool
	total        *int
	pagesPresent bool
	pages        *int

	metadataInvalid bool

	linksPresent bool
	linksInvalid bool
	nextPresent  bool
	nextHref     string

	embeddedPresent bool
	embeddedInvalid bool
	widgetsPresent  bool
	rowInvalid      bool
	widgets         []widgetRow
}

func (p *widgetListPage) NoContent() { p.noContent = true }

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func parseWidgetInt(raw json.RawMessage) (*int, bool, bool) {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return nil, false, true
	}
	if text[0] == '"' {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return nil, true, false
		}
		text = strings.TrimSpace(value)
	}
	if text == "" || strings.ContainsAny(text, ".eE+") {
		return nil, true, false
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	if err != nil || int64(int(parsed)) != parsed {
		return nil, true, false
	}
	value := int(parsed)
	return &value, true, true
}

// A map decoder alone silently accepts repeated keys and their final value.
func decodeWidgetFields(raw []byte, out *map[string]json.RawMessage) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if first, err := decoder.Token(); err != nil || first != json.Delim('{') {
		return errors.New("invalid widget object")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return errors.New("invalid widget key")
		}
		if _, seen := fields[key]; seen {
			return errors.New("duplicate widget key")
		}
		var v json.RawMessage
		if err := decoder.Decode(&v); err != nil {
			return err
		}
		fields[key] = v
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return errors.New("invalid widget object")
	}
	*out = fields
	return nil
}

// WithWidgetBudget shares the Worker's existing external request limiter.
// Only the verified source keys are retained; no token is put in context.
type widgetBudgetKey struct{}

func WithWidgetBudget(ctx context.Context, client *Client, access AccessToken) context.Context {
	key := budgetKey{AccountID: access.AccountID, IntegrationID: access.IntegrationID}
	return context.WithValue(ctx, widgetBudgetKey{}, func() error {
		return client.waitKey(ctx, key)
	})
}
func chargeWidgetRead(ctx context.Context) error {
	if wait, ok := ctx.Value(widgetBudgetKey{}).(func() error); ok {
		return wait()
	}
	return nil
}

func parseWidgetRow(raw json.RawMessage) (widgetRow, bool) {
	var fields map[string]json.RawMessage
	if decodeWidgetFields(raw, &fields) != nil || fields == nil {
		return widgetRow{}, false
	}
	var row widgetRow
	if clientRaw, ok := fields["client_uuid"]; ok && !isJSONNull(clientRaw) {
		var client string
		if json.Unmarshal(clientRaw, &client) == nil {
			row.ClientUUID = &client
		}
	}
	if activeRaw, ok := fields["is_active_in_account"]; ok {
		switch strings.TrimSpace(string(activeRaw)) {
		case "true":
			value := true
			row.Active = &value
		case "false":
			value := false
			row.Active = &value
		}
	}
	if versionRaw, ok := fields["version"]; ok && !isJSONNull(versionRaw) {
		row.VersionPresent = true
		text := strings.TrimSpace(string(versionRaw))
		if text != "" && text[0] == '"' {
			var value string
			if json.Unmarshal(versionRaw, &value) == nil {
				row.Version = value
				row.VersionValid = true
			}
		} else {
			var number json.Number
			if json.Unmarshal(versionRaw, &number) == nil {
				row.Version = number.String()
				row.VersionValid = true
			}
		}
	}
	return row, true
}

// UnmarshalJSON reads only fields relevant to widget checks. Unknown and
// unrelated fields, including nullable fields and numeric versions, can never
// fail the whole page.
func (p *widgetListPage) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("widget page must be a JSON object")
	}
	var fields map[string]json.RawMessage
	if err := decodeWidgetFields(trimmed, &fields); err != nil {
		return err
	}
	p.present = true

	var valid bool
	if p.page, p.pagePresent, valid = parseWidgetInt(fields["_page"]); !valid {
		p.metadataInvalid = true
	}
	if p.total, p.totalPresent, valid = parseWidgetInt(fields["_total_items"]); !valid {
		p.metadataInvalid = true
	}
	if p.pages, p.pagesPresent, valid = parseWidgetInt(fields["_page_count"]); !valid {
		p.metadataInvalid = true
	}

	if rawLinks, ok := fields["_links"]; ok && !isJSONNull(rawLinks) {
		p.linksPresent = true
		var links map[string]json.RawMessage
		if decodeWidgetFields(rawLinks, &links) != nil || links == nil {
			p.linksInvalid = true
		} else if rawNext, ok := links["next"]; ok && !isJSONNull(rawNext) {
			var next map[string]json.RawMessage
			if decodeWidgetFields(rawNext, &next) != nil || next == nil {
				p.linksInvalid = true
			} else {
				p.nextPresent = true
				if rawHref, ok := next["href"]; ok && !isJSONNull(rawHref) {
					if json.Unmarshal(rawHref, &p.nextHref) != nil {
						p.linksInvalid = true
						p.nextHref = ""
					}
				}
			}
		}
	}

	if rawEmbedded, ok := fields["_embedded"]; ok && !isJSONNull(rawEmbedded) {
		p.embeddedPresent = true
		var embedded map[string]json.RawMessage
		if decodeWidgetFields(rawEmbedded, &embedded) != nil || embedded == nil {
			p.embeddedInvalid = true
		} else if rawWidgets, ok := embedded["widgets"]; ok && !isJSONNull(rawWidgets) {
			p.widgetsPresent = true
			var rows []json.RawMessage
			if json.Unmarshal(rawWidgets, &rows) != nil {
				p.embeddedInvalid = true
			} else {
				p.widgets = make([]widgetRow, 0, len(rows))
				for _, rawRow := range rows {
					row, ok := parseWidgetRow(rawRow)
					if !ok {
						p.rowInvalid = true
						continue
					}
					p.widgets = append(p.widgets, row)
				}
			}
		}
	}
	return nil
}

func validateWidgetPage(page *widgetListPage, pageNumber, pageSize int) (string, error) {
	if !page.present || !page.embeddedPresent || page.embeddedInvalid || !page.widgetsPresent ||
		page.rowInvalid || page.metadataInvalid || page.linksInvalid || len(page.widgets) > pageSize {
		return "incomplete_response", ErrIncompleteResponse
	}
	if page.pagePresent && (page.page == nil || *page.page != pageNumber) {
		return "incomplete_response", ErrIncompleteResponse
	}
	if page.nextPresent && (page.nextHref == "" || len(page.widgets) == 0) {
		return "incomplete_response", ErrIncompleteResponse
	}
	return "", nil
}

func widgetCheckResult(state WidgetState, reason, category, version string) WidgetCheck {
	return WidgetCheck{State: state, Reason: reason, Category: category, Version: version}
}

// CheckWidget reads /api/v4/widgets with an already verified access token and
// classifies one exact client_uuid. Only an explicit boolean on the exact row
// is definitive. Missing fields, null values, numeric or absent versions,
// absent rows and truncated pages are never treated as a confirmed removal.
func (c *OAuthClient) CheckWidget(ctx context.Context, accountDomain, accessToken, clientUUID string) (WidgetCheck, error) {
	if strings.TrimSpace(accountDomain) == "" || strings.TrimSpace(accessToken) == "" || strings.TrimSpace(clientUUID) == "" {
		return widgetCheckResult(WidgetStateUnknown, "invalid_widget_check_input", WidgetCategoryInvalidInput, ""), errors.New("invalid widget check input")
	}
	baseURL, err := c.resolveAccount(accountDomain)
	if err != nil {
		return widgetCheckResult(WidgetStateUnknown, "invalid_account_domain", WidgetCategoryInvalidAccount, ""), err
	}
	var matched bool
	var duplicate bool
	var active *bool
	var version string
	seen := 0
	var total, pages *int
	var completed bool
	for pageNumber := 1; pageNumber <= 32; pageNumber++ {
		endpoint := baseURL.ResolveReference(&url.URL{Path: "/api/v4/widgets", RawQuery: fmt.Sprintf("limit=%d&page=%d", widgetCheckPageSize, pageNumber)})
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return widgetCheckResult(WidgetStateUnknown, "request_failed", WidgetCategoryRequestCreation, ""), err
		}
		request.Header.Set("Authorization", "Bearer "+accessToken)
		request.Header.Set("Accept", "application/json")
		if err := chargeWidgetRead(ctx); err != nil {
			return widgetCheckResult(WidgetStateUnknown, "provider_error", WidgetCategoryHTTPError, ""), err
		}
		response, err := c.httpClient.Do(request)
		if err != nil {
			return widgetCheckResult(WidgetStateUnknown, "transport_error", WidgetCategoryTransport, ""), &OAuthTransportError{Operation: "widgets", Err: err}
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(response.Body, maxOAuthResponseBody))
			response.Body.Close()
			apiErr := oauthResponseError(response.StatusCode, response.Header, raw, "widgets", time.Now())
			return widgetCheckResult(WidgetStateUnknown, "provider_error", WidgetCategoryHTTPError, ""), apiErr
		}
		var body widgetListPage
		decodeErr := decodeLimitedJSON(response.Body, maxOAuthResponseBody, &body)
		response.Body.Close()
		if decodeErr != nil {
			return widgetCheckResult(WidgetStateUnknown, "invalid_response", WidgetCategoryJSON, ""), ErrIncompleteResponse
		}
		if reason, err := validateWidgetPage(&body, pageNumber, widgetCheckPageSize); err != nil {
			return widgetCheckResult(WidgetStateUnknown, reason, WidgetCategoryPagination, ""), err
		}
		more := body.nextPresent
		if !agreePageMetadata(&total, body.total, widgetCheckPageSize*32) ||
			!agreePageMetadata(&pages, body.pages, 32) {
			return widgetCheckResult(WidgetStateUnknown, "incomplete_response", WidgetCategoryPagination, ""), ErrIncompleteResponse
		}
		for _, widget := range body.widgets {
			seen++
			if widget.ClientUUID == nil || *widget.ClientUUID != clientUUID {
				continue
			}
			if matched {
				duplicate = true
				continue
			}
			matched = true
			active = widget.Active
			version = widget.Version
		}
		if pages != nil {
			if *pages < 0 || seen != 0 && *pages == 0 || pageNumber > *pages ||
				more != (pageNumber < *pages) {
				return widgetCheckResult(WidgetStateUnknown, "incomplete_response", WidgetCategoryPagination, ""), ErrIncompleteResponse
			}
		}
		if total != nil {
			if seen > *total || more != (seen < *total) {
				return widgetCheckResult(WidgetStateUnknown, "incomplete_response", WidgetCategoryPagination, ""), ErrIncompleteResponse
			}
		}
		if more {
			continue
		}
		if pages != nil && *pages > 0 && *pages != pageNumber {
			return widgetCheckResult(WidgetStateUnknown, "incomplete_response", WidgetCategoryPagination, ""), ErrIncompleteResponse
		}
		if pages != nil && *pages == 0 && (seen > 0 || pageNumber != 1) {
			return widgetCheckResult(WidgetStateUnknown, "incomplete_response", WidgetCategoryPagination, ""), ErrIncompleteResponse
		}
		if total != nil && (seen != *total || seen > widgetCheckPageSize*32) {
			return widgetCheckResult(WidgetStateUnknown, "incomplete_response", WidgetCategoryPagination, ""), ErrIncompleteResponse
		}
		if total == nil && pages == nil && len(body.widgets) == widgetCheckPageSize {
			// An unlinked full page may be a complete unpaginated response or a
			// truncated page list. Confirm with an empty next-page witness.
			probe, probeErr := c.probeWidgetTail(ctx, baseURL, accessToken, pageNumber+1)
			if probeErr != nil || !probe {
				return widgetCheckResult(WidgetStateUnknown, "incomplete_response", WidgetCategoryPagination, ""), ErrIncompleteResponse
			}
		}
		completed = true
		break
	}
	if !completed {
		return widgetCheckResult(WidgetStateUnknown, "incomplete_response", WidgetCategoryPagination, ""), ErrIncompleteResponse
	}
	if duplicate {
		return widgetCheckResult(WidgetStateUnknown, "duplicate_client_uuid", WidgetCategoryDuplicate, version), nil
	}
	if !matched {
		return widgetCheckResult(WidgetStateUnknown, "widget_row_absent", WidgetCategoryRowAbsent, ""), nil
	}
	if active == nil {
		return widgetCheckResult(WidgetStateUnknown, "active_field_missing", WidgetCategoryActiveField, version), nil
	}
	if !*active {
		return widgetCheckResult(WidgetStateInactive, "active_false", WidgetCategoryIndeterminate, version), nil
	}
	// Installation checks do not require a version. A numeric/string version
	// is retained exactly when present; null, absent or malformed is ignored.
	return widgetCheckResult(WidgetStateActive, "active_true", WidgetCategoryIndeterminate, version), nil
}

func (c *OAuthClient) probeWidgetTail(ctx context.Context, baseURL *url.URL, accessToken string, nextPage int) (bool, error) {
	endpoint := baseURL.ResolveReference(&url.URL{Path: "/api/v4/widgets", RawQuery: fmt.Sprintf("limit=%d&page=%d", widgetCheckPageSize, nextPage)})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return false, err
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("Accept", "application/json")
	if err := chargeWidgetRead(ctx); err != nil {
		return false, err
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNoContent {
		return true, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return false, errors.New("widget tail probe failed")
	}
	var body widgetListPage
	if decodeLimitedJSON(response.Body, maxOAuthResponseBody, &body) != nil ||
		!body.present || !body.embeddedPresent || body.embeddedInvalid || !body.widgetsPresent ||
		body.rowInvalid || body.metadataInvalid || body.linksInvalid {
		return false, errors.New("widget tail probe incomplete")
	}
	if body.pagePresent && (body.page == nil || *body.page != nextPage) {
		return false, errors.New("widget tail probe page mismatch")
	}
	return len(body.widgets) == 0 && !body.nextPresent, nil
}
