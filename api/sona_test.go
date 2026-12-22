package api

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

func TestSonaContract(t *testing.T) {
	d, err := openapi3.NewLoader().LoadFromFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	path := d.Paths.Find(sona.PublicPath)
	if path == nil || path.Post == nil || path.Options == nil || path.Post.Security == nil || len(*path.Post.Security) != 0 {
		t.Fatal("unexpected Sona route or credentials")
	}
	sc := path.Post.RequestBody.Value.Content.Get("application/json").Schema.Value
	raw, err := os.ReadFile("testdata/sona/examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var messages []map[string]any
	if err = json.Unmarshal(raw, &messages); err != nil || len(messages) != 8 {
		t.Fatal("expected eight fixtures")
	}
	for _, msg := range messages {
		if err = sc.VisitJSON(msg); err != nil {
			t.Fatalf("schema rejected %s: %v", msg["type"], err)
		}
		msg["data"].(map[string]any)["unexpected"] = true
		if sc.VisitJSON(msg) == nil {
			t.Errorf("schema accepted extra member for %s", msg["type"])
		}
	}
}
