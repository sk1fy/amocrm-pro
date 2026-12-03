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
					for _, status := range []string{"200", "400", "401", "403", "404", "409", "503"} {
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
