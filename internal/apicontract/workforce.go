package apicontract

import "net/http"

const WorkforcePrefix = "/api/v1/widget/workforce/"

// Workforce has its own optional OpenAPI document. Keep the mandatory
// Core widget routes unchanged when this component is disabled.
func WorkforceRoutes() []Route {
	const schedule = WorkforcePrefix + "schedule/"
	const distribution = WorkforcePrefix + "distribution/"
	return []Route{
		{http.MethodGet, schedule + "bootstrap"},
		{http.MethodGet, schedule + "users"},
		{http.MethodPost, schedule + "config"},
		{http.MethodPost, schedule + "draft"},
		{http.MethodPost, schedule + "publish"},
		{http.MethodGet, distribution + "bootstrap"},
		{http.MethodGet, distribution + "users"},
		{http.MethodGet, distribution + "pipelines"},
		{http.MethodGet, distribution + "references"},
		{http.MethodPost, distribution + "config"},
	}
}
