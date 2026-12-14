package wsl

import (
	"context"
	"testing"
	"time"
)

// ctxRunner records the context each call was given.
type ctxRunner struct {
	runCtx, startCtx context.Context
}

func (r *ctxRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	r.runCtx = ctx
	return nil, nil
}

func (r *ctxRunner) Start(ctx context.Context, name string, args ...string) (func(), error) {
	r.startCtx = ctx
	return func() {}, nil
}

// TestStartOutlivesABoundedStart is the property a deadline on an engine start
// needs: the deadline reaches every Exec, and the process Start launches is
// tied to the lifetime instead, so it survives the deadline.
func TestStartOutlivesABoundedStart(t *testing.T) {
	r := &ctxRunner{}
	l := &Local{Runner: r}

	life, endLife := context.WithCancel(context.Background())
	defer endLife()
	bounded, cancel := context.WithTimeout(WithProcessLifetime(context.Background(), life), time.Minute)

	if _, err := l.Start(bounded, "d", "root", "dockerd"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Exec(bounded, "d", "root", "true"); err != nil {
		t.Fatal(err)
	}
	cancel() // the start's deadline passes

	if err := r.startCtx.Err(); err != nil {
		t.Errorf("the launched process's context ended with the start's deadline (%v); "+
			"it would kill the engine", err)
	}
	if r.runCtx.Err() == nil {
		t.Error("Exec did not get the start's deadline")
	}
	endLife()
	if r.startCtx.Err() == nil {
		t.Error("the launched process's context outlived its lifetime")
	}
}

// TestStartWithoutALifetimeUsesItsContext keeps every other caller as it was.
func TestStartWithoutALifetimeUsesItsContext(t *testing.T) {
	r := &ctxRunner{}
	l := &Local{Runner: r}
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := l.Start(ctx, "d", "root", "dockerd"); err != nil {
		t.Fatal(err)
	}
	cancel()
	if r.startCtx.Err() == nil {
		t.Error("without a lifetime, Start's process should end with its context")
	}
}
