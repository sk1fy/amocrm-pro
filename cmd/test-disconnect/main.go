//go:build rakurs_test_stand

// Command test-disconnect rechecks one saved no-source review on the private stand.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"

	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/platform/postgres"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 3 || (args[0] != "check" && args[0] != "apply") {
		return errors.New("usage: test-disconnect check|apply INSTALLATION_UUID CHECK_UUID")
	}
	id, err := uuid.Parse(args[1])
	if err != nil || id == uuid.Nil {
		return errors.New("invalid installation ID")
	}
	check, err := uuid.Parse(args[2])
	if err != nil || check == uuid.Nil {
		return errors.New("invalid check ID")
	}
	if enabled, err := corelifecycle.TestDisconnectEnabled(); err != nil || !enabled {
		return errors.New("test stand confirmation disabled")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := postgres.Open(ctx, os.Getenv("DATABASE_URL"), "test-disconnect", 1)
	if err != nil {
		return errors.New("cannot connect to test Core")
	}
	defer pool.Close()
	apply := args[0] == "apply"
	ok, err := corelifecycle.NewStore(pool).RetryTestDisconnect(ctx, id, check, apply)
	if err != nil {
		return errors.New("test disconnect verification failed")
	}
	if !ok {
		return errors.New("test disconnect blocked or already closed")
	}
	if apply {
		fmt.Println("confirmed")
	} else {
		fmt.Println("eligible")
	}
	return nil
}
