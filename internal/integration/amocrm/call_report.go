package amocrm

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

type callAnalyticsTotal struct {
	Count json.Number `json:"calls_count"`
	Time  json.Number `json:"calls_time"`
}

type callAnalyticsPayload struct {
	Reports json.RawMessage `json:"reports"`
	Items   json.RawMessage `json:"items"`
	Filter  struct {
		Date struct {
			From string `json:"from_name"`
			To   string `json:"to_name"`
		} `json:"date"`
	} `json:"filter"`
}

type callAnalyticsReports struct {
	Total struct {
		Total *callAnalyticsTotal `json:"total"`
	} `json:"total"`
}

func (c *Client) ObserveCallReport(ctx context.Context, installation uuid.UUID, account int64, domain string, at time.Time) (serviceapi.ObservedAccountCallReport, error) {
	identity, err := c.ObserveAccountIdentity(ctx, installation, account, domain)
	if err != nil {
		return serviceapi.ObservedAccountCallReport{}, err
	}
	if identity.TimeZone == nil {
		return serviceapi.ObservedAccountCallReport{}, ErrIncompleteResponse
	}
	months, err := serviceapi.CallReportMonths(at, *identity.TimeZone)
	if err != nil {
		return serviceapi.ObservedAccountCallReport{}, ErrIncompleteResponse
	}
	for index := range months {
		month := &months[index]
		month.Count, month.Seconds, err = c.callAnalyticsMonth(ctx, installation, account, *month)
		if err != nil {
			return serviceapi.ObservedAccountCallReport{}, err
		}
	}
	return serviceapi.ObservedAccountCallReport{TimeZone: *identity.TimeZone, Months: months[:]}, nil
}

// The private analytics endpoint is fixed here. The generic API client still
// accepts only /api/v4 paths. A report denial is not an OAuth lifecycle signal.
func (c *Client) callAnalyticsMonth(ctx context.Context, installation uuid.UUID, account int64, month serviceapi.ObservedAccountCallMonth) (int64, int64, error) {
	from, err := time.Parse(time.DateOnly, month.From)
	if err != nil {
		return 0, 0, err
	}
	until, err := time.Parse(time.DateOnly, month.Until)
	if err != nil {
		return 0, 0, err
	}
	access, err := c.tokens.Token(ctx, installation)
	if err != nil {
		return 0, 0, err
	}
	if access.AccountID != account || access.InstallationID != installation {
		return 0, 0, ErrIncompleteResponse
	}
	base, err := c.resolveAccount(access.AccountDomain)
	if err != nil {
		return 0, 0, err
	}
	endpoint := base.ResolveReference(&url.URL{Path: "/ajax/stats/calls/"})
	endpoint.RawQuery = url.Values{
		"filter_date_from": {from.Format("02.01.2006")},
		"filter_date_to":   {until.AddDate(0, 0, -1).Format("02.01.2006")},
	}.Encode()
	// GET returns the analytics page with reports. The old get_notes POST
	// returns only the notes pane and omits the aggregate report.
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return 0, 0, err
	}
	request.Header.Set("X-Requested-With", "XMLHttpRequest")
	request.Header.Set("Referer", base.String())
	if err := c.waitBudget(ctx, access); err != nil {
		return 0, 0, err
	}
	status, header, data, err := c.sendRequest(request, access)
	if err != nil {
		return 0, 0, err
	}
	if status >= http.StatusOK && status < http.StatusMultipleChoices && status != http.StatusOK {
		return 0, 0, ErrIncompleteResponse
	}
	if status != http.StatusOK {
		return 0, 0, classifyResponse(status, header, time.Now())
	}
	return decodeCallAnalyticsTotal(data)
}

func decodeCallAnalyticsTotal(data []byte) (int64, int64, error) {
	var response struct {
		callAnalyticsPayload
		Response *callAnalyticsPayload `json:"response"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return 0, 0, ErrIncompleteResponse
	}
	payload := response.callAnalyticsPayload
	if response.Response != nil {
		if len(payload.Reports) != 0 {
			return 0, 0, ErrIncompleteResponse
		}
		payload = *response.Response
	}
	if bytes.Equal(bytes.TrimSpace(payload.Reports), []byte("[]")) &&
		bytes.Equal(bytes.TrimSpace(payload.Items), []byte("[]")) &&
		payload.Filter.Date.From == "filter_date_from" && payload.Filter.Date.To == "filter_date_to" {
		return 0, 0, nil
	}
	var reports callAnalyticsReports
	if json.Unmarshal(payload.Reports, &reports) != nil || reports.Total.Total == nil {
		return 0, 0, ErrIncompleteResponse
	}
	count, cErr := strconv.ParseInt(reports.Total.Total.Count.String(), 10, 64)
	seconds, sErr := strconv.ParseInt(reports.Total.Total.Time.String(), 10, 64)
	if cErr != nil || sErr != nil || !serviceapi.ValidCallReportTotal(count, seconds) {
		return 0, 0, ErrIncompleteResponse
	}
	return count, seconds, nil
}
