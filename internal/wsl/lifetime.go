package wsl

import "context"

type lifetimeKey struct{}

// WithProcessLifetime returns a copy of ctx that tells Start to tie the
// processes it launches to life instead of to ctx.
//
// Start launches long-lived processes such as dockerd, and the context it is
// given kills them when it ends. That makes a deadline on a whole engine start
// impossible: it would kill the engine the start had just launched. With this,
// a caller can bound the start's steps with ctx, every Exec included, while
// dockerd and the agent last as long as life.
func WithProcessLifetime(ctx, life context.Context) context.Context {
	return context.WithValue(ctx, lifetimeKey{}, life)
}

// processContext is the context Start ties a launched process to: the
// lifetime set with WithProcessLifetime, or ctx itself without one.
func processContext(ctx context.Context) context.Context {
	if life, ok := ctx.Value(lifetimeKey{}).(context.Context); ok && life != nil {
		return life
	}
	return ctx
}
