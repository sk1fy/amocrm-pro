//go:build !rakurs_test_stand

package corelifecycle

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"os"
)

func TestDisconnectEnabled() (bool, error) {
	if value := os.Getenv("CORE_TEST_SINGLE_INSTALLATION_DISCONNECT_CONFIRM"); value != "" && value != "false" {
		return false, errors.New("single-installation confirmation requires a test stand build")
	}
	return false, nil
}

func allowTestDisconnect(context.Context, pgx.Tx, Installation, *DisconnectConfirmation, WidgetObservation, bool) (bool, error) {
	return false, nil
}
