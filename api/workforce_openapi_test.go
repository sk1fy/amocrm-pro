package api

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/sk1fy/amocrm-pro/internal/apicontract"
)

func TestWorkforceWidgetContracts(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromFile("workforce-openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err = doc.Validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	routes := apicontract.WorkforceRoutes()
	if doc.Paths.Len() != len(routes) {
		t.Fatal("unexpected Workforce route count")
	}
	for _, r := range routes {
		path := doc.Paths.Find(r.Path)
		if path == nil || path.GetOperation(r.Method) == nil {
			t.Fatal("missing operation", r)
		}
		operation := path.GetOperation(r.Method)
		for _, code := range []string{"200", "401", "403", "429", "503"} {
			if operation.Responses.Value(code) == nil {
				t.Error("missing response", r, code)
			}
		}
		if r.Method == "POST" && (operation.RequestBody == nil || !operation.RequestBody.Value.Required || operation.Responses.Value("409") == nil) {
			t.Error("missing write contract", r)
		}
	}
	// Captured requests from the local AMD/SDK browser harness.
	for _, kind := range []string{"schedule", "distribution"} {
		body, err := os.ReadFile("../internal/services/workforce/postgres/testdata/" + kind + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var data any
		if err = json.Unmarshal(body, &data); err != nil {
			t.Fatal(err)
		}
		schema := doc.Paths.Find(apicontract.WorkforcePrefix + kind + "/config").Post.RequestBody.Value.Content.Get("application/json").Schema.Value
		if err = schema.VisitJSON(data); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
}
