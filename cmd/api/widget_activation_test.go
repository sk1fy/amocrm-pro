package main

import "testing"

func TestActivationContactNameSource(t *testing.T) {
	for _, product := range []string{"rkrs_client_avatar", "rkrs_dynamic_fields", "rkrs_advanced_fields", "rkrs_compact_fields"} {
		if !requiresActivationName(product) {
			t.Errorf("%s must collect the contact name from its form", product)
		}
	}
	if requiresActivationName("rkrs_system_check") {
		t.Error("system check must keep using the amoCRM profile name")
	}
}
