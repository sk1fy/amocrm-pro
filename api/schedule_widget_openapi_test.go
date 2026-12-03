package api

import (
	"context"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

func TestScheduleAndSetupWidgetContracts(t *testing.T) {
	contracts := map[string]map[string]string{
		"schedule-widget-openapi.yaml": {
			"/api/v1/widget/schedule/bootstrap":          "GET",
			"/api/v1/widget/schedule/month":              "GET",
			"/api/v1/widget/schedule/candidates":         "GET",
			"/api/v1/widget/schedule/members/{userId}":   "PUT",
			"/api/v1/widget/schedule/templates/{userId}": "PUT",
			"/api/v1/widget/schedule/exceptions":         "PUT",
		},
		"distribution-widget-openapi.yaml": {"/api/v1/widget/distribution/setup": "GET"},
	}
	for file, routes := range contracts {
		t.Run(file, func(t *testing.T) {
			doc, err := openapi3.NewLoader().LoadFromFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := doc.Validate(context.Background()); err != nil {
				t.Fatal(err)
			}
			for path, method := range routes {
				t.Run(path, func(t *testing.T) {
					item := doc.Paths.Find(path)
					if item == nil || item.GetOperation(method) == nil {
						t.Fatalf("missing %s", method)
					}
					op := item.GetOperation(method)
					for _, status := range []string{"200", "400", "401", "403", "404", "409", "429", "503"} {
						response := op.Responses.Value(status)
						if response == nil || response.Value.Headers["Cache-Control"] == nil {
							t.Fatalf("missing documented response or cache policy for %s", status)
						}
					}
					if method == "PUT" && (op.RequestBody == nil || !op.RequestBody.Value.Required) {
						t.Fatal("expected required JSON body")
					}
				})
			}
		})
	}
}

func TestScheduleExceptionBatchContract(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromFile("schedule-widget-openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	schema := doc.Paths.Find("/api/v1/widget/schedule/exceptions").Put.RequestBody.Value.Content.Get("application/json").Schema.Value
	for _, tc := range []struct {
		name  string
		kind  string
		start string
		end   string
		valid bool
	}{
		{name: "empty batch"},
		{name: "vacation", kind: "vacation", valid: true},
		{name: "vacation with start", kind: "vacation", start: "12:00"},
		{name: "off with end", kind: "off", end: "20:00"},
		{name: "work without end", kind: "work", start: "12:00"},
		{name: "night shift", kind: "work", start: "20:00", end: "08:00", valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			batch := []any{}
			if tc.kind != "" {
				record := map[string]any{"userId": "00000000-0000-4000-8000-000000000001", "date": "2026-12-01", "type": tc.kind}
				if tc.start != "" {
					record["start"] = tc.start
				}
				if tc.end != "" {
					record["end"] = tc.end
				}
				batch = append(batch, record)
			}
			if err := schema.VisitJSON(batch); (err == nil) != tc.valid {
				t.Fatalf("valid=%v; schema returned %v", tc.valid, err)
			}
		})
	}
}
