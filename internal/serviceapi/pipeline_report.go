package serviceapi

import "time"

const PipelineReportTimeout = 90 * time.Second

type PipelinePeriod struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (p PipelinePeriod) Valid() bool {
	from, errFrom := time.Parse(time.DateOnly, p.From)
	to, errTo := time.Parse(time.DateOnly, p.To)
	return errFrom == nil && errTo == nil && from.Year() >= 2000 && to.Year() <= 9998 &&
		!to.Before(from) && to.Sub(from) < 366*24*time.Hour
}

type PipelineMetrics struct {
	CreatedCount int64 `json:"created_count"`
	CreatedSum   int64 `json:"created_sum"`
	ClosedCount  int64 `json:"closed_count"`
	ClosedSum    int64 `json:"closed_sum"`
}

type PipelineReportStage struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	PipelineMetrics
}

type PipelineReportRow struct {
	ID     string                `json:"id"`
	Name   string                `json:"name"`
	Stages []PipelineReportStage `json:"stages"`
}

type ObservedPipelineReport struct {
	TimeZone  string              `json:"time_zone"`
	Pipelines []PipelineReportRow `json:"pipelines"`
}

func (ObservedPipelineReport) isAccountObservation() {}

type PipelineCatalogStage struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type PipelineCatalogRow struct {
	ID     string                 `json:"id"`
	Name   string                 `json:"name"`
	Stages []PipelineCatalogStage `json:"stages"`
}

type ObservedPipelineCatalog struct {
	Pipelines []PipelineCatalogRow `json:"pipelines"`
}

func (ObservedPipelineCatalog) isAccountObservation() {}
