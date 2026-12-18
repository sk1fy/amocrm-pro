//go:build !rakurs_test_stand

package corelifecycle

import "testing"

func TestDisconnectProductionCannotEnableSingleInstallation(t *testing.T) {
	t.Setenv("PUBLIC_BASE_URL", "https://test-admin.rkrs.ru")
	t.Setenv("CORE_TEST_SINGLE_INSTALLATION_DISCONNECT_CONFIRM", "true")
	if enabled, err := TestDisconnectEnabled(); enabled || err == nil {
		t.Fatal("production accepted the private stand flag")
	}
}
