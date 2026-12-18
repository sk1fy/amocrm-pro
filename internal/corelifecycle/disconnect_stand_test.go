//go:build rakurs_test_stand

package corelifecycle

import "testing"

func TestDisconnectRequiresStandOrigin(t *testing.T) {
	t.Setenv("CORE_TEST_SINGLE_INSTALLATION_DISCONNECT_CONFIRM", "true")
	t.Setenv("PUBLIC_BASE_URL", "https://core.example.test")
	if enabled, err := TestDisconnectEnabled(); enabled || err == nil {
		t.Fatal("stand override enabled on wrong origin")
	}
	t.Setenv("PUBLIC_BASE_URL", standOrigin)
	if enabled, err := TestDisconnectEnabled(); !enabled || err != nil {
		t.Fatal("stand override rejected")
	}
}
