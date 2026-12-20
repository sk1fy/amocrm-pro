package main

import (
	"context"
	"fmt"
	"time"

	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"golang.org/x/sync/singleflight"
)

// GET only, after per-request origin, JWT, replay and installation checks.
// Do not retain access decisions or profiles once an in-flight call finishes.
type activationReads struct{ states, profiles singleflight.Group }

func sharedRead[T any](ctx context.Context, g *singleflight.Group, key string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	ch := g.DoChan(key, func() (any, error) {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
		defer cancel()
		return fn(work)
	})
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case result := <-ch:
		if result.Err != nil {
			return zero, result.Err
		}
		return result.Val.(T), nil
	}
}

func (r *activationReads) status(ctx context.Context, c activationApplier, input wire.ActivationRequest) (wire.ActivationResult, error) {
	return sharedRead(ctx, &r.states, fmt.Sprint(input.Scope), func(ctx context.Context) (wire.ActivationResult, error) { return c.Apply(ctx, input) })
}

func (r *activationReads) profile(ctx context.Context, c activationProfileSource, p wire.ActivationScope, user int64, role bool) (amocrm.ActivationProfile, error) {
	return sharedRead(ctx, &r.profiles, fmt.Sprint(p, user, role), func(ctx context.Context) (amocrm.ActivationProfile, error) {
		return c.WidgetActivationProfile(ctx, p.Installation, user, role)
	})
}
