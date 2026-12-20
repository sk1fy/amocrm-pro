package main

import (
	"context"
	"errors"
	"testing"

	"golang.org/x/sync/singleflight"
)

func TestReadCoalescingCancellation(t *testing.T) {
	var g singleflight.Group
	ctx, cancel := context.WithCancel(t.Context())
	start, release := make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, err := sharedRead(ctx, &g, "episode", func(work context.Context) (int, error) {
			close(start)
			<-release
			return 42, work.Err()
		})
		result <- err
	}()
	<-start
	cancel()
	if !errors.Is(<-result, context.Canceled) {
		t.Fatal("first caller did not cancel")
	}
	other := g.DoChan("episode", func() (any, error) { return 0, errors.New("lost shared request") })
	close(release)
	if r := <-other; r.Err != nil || r.Val != 42 || !r.Shared {
		t.Fatalf("second caller: %+v", r)
	}
}
