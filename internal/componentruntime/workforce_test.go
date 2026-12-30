package componentruntime

import (
	"testing"
)

func TestWorkforcePlacementIndependentOfActivity(t *testing.T) {
	for _, key := range []string{"WORKFORCE_MODE", "WORKFORCE_DB_MAX_CONNS", "WORKFORCE_DATABASE_URL", "DATABASE_URL", "ENCRYPTION_KEYS", "CORE_PLATFORM_ACCESS_PROOF_KEY_FILE", "AMOCRM_CLIENT_SECRET", "ACTIVITY_DATABASE_URL", "CRM_EVENTS_DATABASE_URL", "WORKFORCE_GATEWAY_ADDRESS", "WORKFORCE_ADDRESS"} {
		t.Setenv(key, "")
	}
	t.Setenv("ACTIVITY_MODE", "off")
	g, err := StartWorkforce(t.Context(), "api", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if g.Workforce() != nil || len(g.Snapshot()) != 0 {
		t.Fatal("not opt-in")
	}
	expect := func(role string, allowed bool) WorkforceConfig {
		t.Helper()
		c, e := LoadWorkforce(role)
		if (e == nil) != allowed {
			t.Fatalf("%s %s: %v", role, c.Mode, e)
		}
		return c
	}
	t.Setenv("WORKFORCE_MODE", "embedded")
	if a := expect("api", true); a.Address != a.Gateway {
		t.Fatal("embedded endpoint")
	}
	expect("worker", false)
	t.Setenv("WORKFORCE_DATABASE_URL", "test-only")
	expect("worker", true)
	expect("api", false)
	expect("workforce", false)
	t.Setenv("WORKFORCE_MODE", "grpc")
	expect("worker", false)
	expect("api", false)
	expect("workforce", true)
	t.Setenv("ENCRYPTION_KEYS", "forbidden")
	expect("workforce", false)
	t.Setenv("WORKFORCE_DATABASE_URL", "")
	expect("worker", true)
	if a := expect("api", true); a.Address == a.Gateway {
		t.Fatal("unexpected fallback")
	}
	t.Setenv("WORKFORCE_MODE", "other")
	expect("worker", false)
}
