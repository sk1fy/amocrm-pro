//go:build rakurs_test_stand

package main

import (
	"testing"

	"github.com/google/uuid"
)

func TestStandCommandRequiresAnExplicitPairAndMode(t *testing.T) {
	t.Setenv("CORE_TEST_SINGLE_INSTALLATION_DISCONNECT_CONFIRM", "false")
	id, check := uuid.NewString(), uuid.NewString()
	for _, args := range [][]string{
		nil, {"apply"}, {"check", id}, {"check", id, check, "extra"},
		{"all", id, check}, {"apply", uuid.Nil.String(), check}, {"apply", id, "bad"},
		{"check", id, check}, {"apply", id, check},
	} {
		if err := run(args); err == nil {
			t.Fatalf("accepted disabled or invalid operation %q", args)
		}
	}
}
