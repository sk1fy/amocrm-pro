package productplatform

import "testing"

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
