package amocrm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/crmreferences"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

const maxPipelineReportPages = 80

type pipelineLeadPage struct {
	Page     *int `json:"_page"`
	Total    *int `json:"_total_items"`
	Pages    *int `json:"_page_count"`
	Embedded *struct {
		Leads []struct {
			ID         int64  `json:"id"`
			AccountID  *int64 `json:"account_id"`
			PipelineID int64  `json:"pipeline_id"`
			StatusID   int64  `json:"status_id"`
			Price      *int64 `json:"price"`
			CreatedAt  int64  `json:"created_at"`
			ClosedAt   int64  `json:"closed_at"`
			Deleted    bool   `json:"is_deleted"`
		} `json:"leads"`
	} `json:"_embedded"`
	Links *struct {
		Next *struct {
			Href string `json:"href"`
		} `json:"next"`
	} `json:"_links"`
	empty bool
}

func (p *pipelineLeadPage) NoContent() { p.empty = true }

func (c *Client) ObservePipelineCatalog(ctx context.Context, installation uuid.UUID, account int64) (serviceapi.ObservedPipelineCatalog, error) {
	pipelines, err := c.CRMReferencePipelines(ctx, installation, account)
	if err != nil {
		return serviceapi.ObservedPipelineCatalog{}, err
	}
	if len(pipelines) > 50 {
		return serviceapi.ObservedPipelineCatalog{}, ErrIncompleteResponse
	}
	sort.SliceStable(pipelines, func(i, j int) bool { return pipelines[i].Sort < pipelines[j].Sort })
	catalog := serviceapi.ObservedPipelineCatalog{Pipelines: make([]serviceapi.PipelineCatalogRow, 0, len(pipelines))}
	for _, pipeline := range pipelines {
		if len(pipeline.Statuses) > 100 {
			return serviceapi.ObservedPipelineCatalog{}, ErrIncompleteResponse
		}
		sort.SliceStable(pipeline.Statuses, func(i, j int) bool { return pipeline.Statuses[i].Sort < pipeline.Statuses[j].Sort })
		row := serviceapi.PipelineCatalogRow{ID: pipeline.ID, Name: pipeline.Name, Stages: make([]serviceapi.PipelineCatalogStage, 0, len(pipeline.Statuses))}
		for _, stage := range pipeline.Statuses {
			row.Stages = append(row.Stages, serviceapi.PipelineCatalogStage{ID: stage.ID, Name: stage.Name, Kind: stage.Kind})
		}
		catalog.Pipelines = append(catalog.Pipelines, row)
	}
	return catalog, nil
}

func (c *Client) ObservePipelineReport(ctx context.Context, installation uuid.UUID, account int64, domain string, period serviceapi.PipelinePeriod) (serviceapi.ObservedPipelineReport, error) {
	report := serviceapi.ObservedPipelineReport{}
	if !period.Valid() {
		return report, ErrIncompleteResponse
	}
	identity, err := c.ObserveAccountIdentity(ctx, installation, account, domain)
	if err != nil {
		return report, err
	}
	if identity.TimeZone == nil {
		return report, ErrIncompleteResponse
	}
	report.TimeZone = *identity.TimeZone
	location, err := time.LoadLocation(report.TimeZone)
	if err != nil || report.TimeZone == "Local" {
		return report, ErrIncompleteResponse
	}
	fromDay, _ := time.Parse(time.DateOnly, period.From)
	toDay, _ := time.Parse(time.DateOnly, period.To)
	from := firstLocalDateSecond(fromDay, location)
	until := firstLocalDateSecond(toDay.AddDate(0, 0, 1), location)
	pipelines, err := c.CRMReferencePipelines(ctx, installation, account)
	if err != nil {
		if errors.Is(err, crmreferences.ErrIncomplete) || errors.Is(err, crmreferences.ErrTooLarge) {
			return report, ErrIncompleteResponse
		}
		return report, err
	}
	sort.SliceStable(pipelines, func(i, j int) bool { return pipelines[i].Sort < pipelines[j].Sort })
	type stageKey [2]int64
	stages := make(map[stageKey]*serviceapi.PipelineReportStage)
	report.Pipelines = make([]serviceapi.PipelineReportRow, 0, len(pipelines))
	for _, pipeline := range pipelines {
		pipelineID, err := strconv.ParseInt(pipeline.ID, 10, 64)
		if err != nil || pipelineID <= 0 || pipeline.Name == "" || len(pipeline.Statuses) > 100 || len(pipelines) > 50 {
			return report, ErrIncompleteResponse
		}
		sort.SliceStable(pipeline.Statuses, func(i, j int) bool { return pipeline.Statuses[i].Sort < pipeline.Statuses[j].Sort })
		row := serviceapi.PipelineReportRow{ID: pipeline.ID, Name: pipeline.Name, Stages: make([]serviceapi.PipelineReportStage, len(pipeline.Statuses))}
		for i, stage := range pipeline.Statuses {
			stageID, err := strconv.ParseInt(stage.ID, 10, 64)
			key := stageKey{pipelineID, stageID}
			if err != nil || stageID <= 0 || stage.Name == "" || stages[key] != nil {
				return report, ErrIncompleteResponse
			}
			row.Stages[i] = serviceapi.PipelineReportStage{ID: stage.ID, Name: stage.Name, Kind: stage.Kind}
			stages[key] = &row.Stages[i]
		}
		report.Pipelines = append(report.Pipelines, row)
	}
	if from == until {
		return report, nil
	}
	for _, filter := range []string{"created_at", "closed_at"} {
		err := c.scanPipelineLeads(ctx, installation, account, filter, from, until-1,
			func(pipeline, status, price int64) error {
				stage := stages[stageKey{pipeline, status}]
				if stage == nil {
					return ErrIncompleteResponse
				}
				count, sum := &stage.CreatedCount, &stage.CreatedSum
				if filter == "closed_at" {
					if stage.Kind != "won" && stage.Kind != "lost" {
						return ErrIncompleteResponse
					}
					count, sum = &stage.ClosedCount, &stage.ClosedSum
				}
				if price > serviceapi.MaxCallReportTotal-*sum {
					return ErrIncompleteResponse
				}
				(*count)++
				*sum += price
				return nil
			})
		if err != nil {
			return report, err
		}
	}
	return report, nil
}

// Local clocks can skip midnight. Find the first instant of the civil day
// without relying on time.Date's choice for nonexistent local times.
func firstLocalDateSecond(day time.Time, location *time.Location) int64 {
	low := day.Add(-36 * time.Hour).Unix()
	high := day.Add(36 * time.Hour).Unix()
	want := day.Format(time.DateOnly)
	for low < high {
		mid := low + (high-low)/2
		if time.Unix(mid, 0).In(location).Format(time.DateOnly) < want {
			low = mid + 1
		} else {
			high = mid
		}
	}
	return low
}

func (c *Client) scanPipelineLeads(ctx context.Context, installation uuid.UUID, account int64, filter string, from, to int64, add func(int64, int64, int64) error) error {
	seen := make(map[int64]struct{})
	var total, pages *int
	var probeTail bool
	for page := 1; page <= maxPipelineReportPages || probeTail; page++ {
		const limit = 250
		query := url.Values{
			"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(limit)}, "order[id]": {"asc"},
			fmt.Sprintf("filter[%s][from]", filter): {strconv.FormatInt(from, 10)},
			fmt.Sprintf("filter[%s][to]", filter):   {strconv.FormatInt(to, 10)},
		}
		var result pipelineLeadPage
		if err := c.DoJSON(ctx, installation, http.MethodGet, "/api/v4/leads?"+query.Encode(), nil, &result); err != nil {
			return err
		}
		more := result.Links != nil && result.Links.Next != nil
		if result.empty {
			if page == 1 || probeTail {
				return nil
			}
			return ErrIncompleteResponse
		}
		if result.Embedded == nil || result.Embedded.Leads == nil || result.Links == nil ||
			len(result.Embedded.Leads) > limit || result.Page != nil && *result.Page != page {
			return ErrIncompleteResponse
		}
		entries := len(result.Embedded.Leads)
		if probeTail {
			if entries == 0 && !more && (result.Total == nil || *result.Total == len(seen)) &&
				(result.Pages == nil || *result.Pages == page-1) {
				return nil
			}
			return ErrIncompleteResponse
		}
		if page > 1 && entries == 0 || more && (result.Links.Next.Href == "" || entries == 0) ||
			!agreePageMetadata(&total, result.Total, limit*maxPipelineReportPages) ||
			!agreePageMetadata(&pages, result.Pages, maxPipelineReportPages) {
			return ErrIncompleteResponse
		}
		for _, lead := range result.Embedded.Leads {
			at := lead.CreatedAt
			if filter == "closed_at" {
				at = lead.ClosedAt
			}
			_, duplicate := seen[lead.ID]
			if lead.ID <= 0 || duplicate || lead.AccountID != nil && *lead.AccountID != account ||
				at < from || at > to || lead.Price == nil || *lead.Price < 0 || lead.Deleted {
				return ErrIncompleteResponse
			}
			seen[lead.ID] = struct{}{}
			if err := add(lead.PipelineID, lead.StatusID, *lead.Price); err != nil {
				return err
			}
		}
		if !more && entries == limit && total == nil && pages == nil {
			probeTail = true
			continue
		}
		if !consistentObservedPage(page, entries, len(seen), more, total, pages) {
			return ErrIncompleteResponse
		}
		if !more {
			return nil
		}
	}
	return ErrResponseTooLarge
}
