package productplatform

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAmoMarketRegistryRejectsTextThatAdminCannotProject(t *testing.T) {
	for _, metadata := range []string{
		`{"code":"public","name":"Public\twidget","mark":"partner"}`,
		`{"code":"public","name":"Public widget","category":"Sales\tanalytics","mark":"partner"}`,
	} {
		input := `{"version":"v1","widgets":[` + metadata + `]}`
		if _, err := ParseAmoMarketConfig("1", input); err == nil {
			t.Fatalf("accepted control character in registry: %s", metadata)
		}
	}
}

func TestFileCatalogUnavailableDoesNotBlockPlatformConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	config, err := LoadAmoMarketConfig("all-eligible", "", path)
	if err != nil || !config.allAccounts {
		t.Fatalf("missing catalogue blocked configuration: %v", err)
	}
	if _, err := config.current(); err == nil {
		t.Fatal("missing catalogue allowed an observation")
	}
	if err := os.WriteFile(path, []byte(`{"version":"fixture","widgets":[{"code":"public","name":"Public","mark":"unknown","removal_verified":true}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	current, err := config.current()
	if err != nil || current.verifiedRemovals["public"] {
		t.Fatalf("fresh catalogue did not recover safely: %v", err)
	}
	stale := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(path, stale, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAmoMarketConfig("all-eligible", "", path); err != nil {
		t.Fatalf("stale catalogue blocked configuration: %v", err)
	}
	if _, err := config.current(); err == nil {
		t.Fatal("stale catalogue allowed an observation")
	}
}
