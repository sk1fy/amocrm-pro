package amocrm

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

func TestPipelineCatalogOmitsArchivedPipelines(t *testing.T) {
	client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/leads/pipelines" {
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("page") == "1" {
			archived := make([]string, 50)
			for i := range archived {
				archived[i] = fmt.Sprintf(`{"id":%d,"name":"Архив","is_archive":true,"_embedded":{"statuses":[]}}`, 100+i)
			}
			fmt.Fprintf(w, `{"_links":{"next":{"href":"?page=2"}},"_embedded":{"pipelines":[%s]}}`, strings.Join(archived, ","))
			return
		}
		fmt.Fprint(w, `{"_embedded":{"pipelines":[{"id":18,"name":"Продажи","is_archive":false,"_embedded":{"statuses":[{"id":142,"name":"Успех"}]}}]}}`)
	})
	catalog, err := client.ObservePipelineCatalog(t.Context(), uuid.New(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Pipelines) != 1 || catalog.Pipelines[0].ID != "18" || len(catalog.Pipelines[0].Stages) != 1 {
		t.Fatalf("unexpected active pipelines: %+v", catalog.Pipelines)
	}
}

func TestPipelineReportSeparatesCreatedAndClosed(t *testing.T) {
	location, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, location).Unix()
	to := time.Date(2026, 12, 1, 0, 0, 0, 0, location).Unix() - 1
	client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/account":
			fmt.Fprint(w, `{"id":42,"name":"Fixture","subdomain":"fixture","_embedded":{"datetime_settings":{"timezone":"Europe/Moscow"}}}`)
		case "/api/v4/leads/pipelines":
			fmt.Fprint(w, `{"_embedded":{"pipelines":[{"id":17,"name":"Воронка","_embedded":{"statuses":[{"id":142,"name":"Успех","sort":10000},{"id":111,"name":"Новая","sort":10},{"id":143,"name":"Отказ","sort":11000}]}}]}}`)
		case "/api/v4/leads":
			query := r.URL.Query()
			field := "created_at"
			if query.Has("filter[closed_at][from]") {
				field = "closed_at"
			}
			if query.Get("filter["+field+"][from]") != strconv.FormatInt(from, 10) ||
				query.Get("filter["+field+"][to]") != strconv.FormatInt(to, 10) || query.Get("order[id]") != "asc" {
				t.Errorf("wrong period filter: %s", r.URL.RawQuery)
			}
			if field == "closed_at" {
				fmt.Fprintf(w, `{"_links":{},"_embedded":{"leads":[{"id":2,"pipeline_id":17,"status_id":142,"price":2500,"closed_at":%d},{"id":3,"pipeline_id":17,"status_id":143,"price":450,"closed_at":%d}]}}`, to, from)
			} else if query.Get("page") == "1" {
				fmt.Fprintf(w, `{"_links":{"next":{"href":"https://fixture.amocrm.ru/api/v4/leads?page=2"}},"_embedded":{"leads":[{"id":1,"pipeline_id":17,"status_id":111,"price":0,"created_at":%d}]}}`, from)
			} else {
				fmt.Fprintf(w, `{"_links":{},"_embedded":{"leads":[{"id":2,"pipeline_id":17,"status_id":142,"price":2500,"created_at":%d}]}}`, to)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	report, err := client.ObservePipelineReport(t.Context(), uuid.New(), 42, "fixture.amocrm.ru", serviceapi.PipelinePeriod{From: "2026-11-01", To: "2026-11-30"})
	if err != nil || len(report.Pipelines) != 1 || len(report.Pipelines[0].Stages) != 3 {
		t.Fatalf("invalid report: %+v, %v", report, err)
	}
	stages := report.Pipelines[0].Stages
	want := []serviceapi.PipelineMetrics{
		{CreatedCount: 1},
		{CreatedCount: 1, CreatedSum: 2500, ClosedCount: 1, ClosedSum: 2500},
		{ClosedCount: 1, ClosedSum: 450},
	}
	for i, stage := range stages {
		if stage.PipelineMetrics != want[i] {
			t.Errorf("stage %s: got %+v, want %+v", stage.ID, stage.PipelineMetrics, want[i])
		}
	}
}

func TestPipelineLeadScanRejectsUnfilteredOrMissingBudget(t *testing.T) {
	for _, body := range []string{
		`{"_links":{},"_embedded":{"leads":[{"id":1,"pipeline_id":17,"status_id":142,"price":500,"closed_at":30}]}}`,
		`{"_links":{},"_embedded":{"leads":[{"id":1,"pipeline_id":17,"status_id":142,"closed_at":15}]}}`,
	} {
		client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, body)
		})
		err := client.scanPipelineLeads(t.Context(), uuid.New(), 42, "closed_at", 10, 20, func(_, _, _ int64) error {
			t.Error("invalid deal reached the aggregator")
			return nil
		})
		if !errors.Is(err, ErrIncompleteResponse) {
			t.Fatalf("got %v", err)
		}
	}
}

func TestPipelineCivilDateWithSkippedMidnight(t *testing.T) {
	location, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2024, time.September, 8, 0, 0, 0, 0, time.UTC)
	start := time.Unix(firstLocalDateSecond(day, location), 0).In(location)
	if start.Format(time.DateTime) != "2024-09-08 01:00:00" {
		t.Fatalf("start of transition date: %s", start)
	}
	if prior := start.Add(-time.Second).Format(time.DateTime); prior != "2024-09-07 23:59:59" {
		t.Fatalf("end of preceding date: %s", prior)
	}
}

func TestPipelineCivilDateWithFutureAndSkippedDays(t *testing.T) {
	for _, item := range []struct{ zone, day, first string }{
		{"America/Santiago", "2040-12-31", "2040-12-31"},
		{"Pacific/Apia", "2011-12-30", "2011-12-31"},
	} {
		location, err := time.LoadLocation(item.zone)
		if err != nil {
			t.Fatal(err)
		}
		day, err := time.Parse(time.DateOnly, item.day)
		if err != nil {
			t.Fatal(err)
		}
		got := time.Unix(firstLocalDateSecond(day, location), 0).In(location)
		if got.Format(time.DateOnly) != item.first || got.Add(-time.Second).Format(time.DateOnly) >= item.day {
			t.Errorf("%s %s starts at %s", item.zone, item.day, got)
		}
	}
}

func TestPipelineLeadScanRejectsIncompletePageCoverage(t *testing.T) {
	for _, scenario := range []struct{ name, first, next string }{
		{
			name:  "total without a next link",
			first: `{"_page":1,"_total_items":2,"_page_count":2,"_links":{},"_embedded":{"leads":[{"id":1,"pipeline_id":17,"status_id":142,"price":500,"closed_at":15}]}}`,
		},
		{
			name:  "advertised empty next page",
			first: `{"_page":1,"_links":{"next":{"href":"https://fixture.amocrm.ru/api/v4/leads?page=2"}},"_embedded":{"leads":[{"id":1,"pipeline_id":17,"status_id":142,"price":500,"closed_at":15}]}}`,
			next:  `{"_page":2,"_links":{},"_embedded":{"leads":[]}}`,
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "1" {
					fmt.Fprint(w, scenario.first)
					return
				}
				fmt.Fprint(w, scenario.next)
			})
			err := client.scanPipelineLeads(t.Context(), uuid.New(), 42, "closed_at", 10, 20, func(_, _, _ int64) error { return nil })
			if !errors.Is(err, ErrIncompleteResponse) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
