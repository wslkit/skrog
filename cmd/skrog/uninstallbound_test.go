package main

import (
	"context"
	"testing"
	"time"
)

// A step that waits on WSL must end at its deadline and say it did; one that
// finishes must not be reported as timed out.
func TestUninstallStepEndsAHungStep(t *testing.T) {
	began := time.Now()
	timedOut := uninstallStep(context.Background(), 50*time.Millisecond, func(ctx context.Context) {
		<-ctx.Done() // a wsl.exe that never answers, killed by its context
	})
	if !timedOut {
		t.Error("a step that hit its deadline was not reported as timed out")
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("the step took %v to give up", d)
	}

	if uninstallStep(context.Background(), time.Minute, func(context.Context) {}) {
		t.Error("a step that finished was reported as timed out")
	}

	// An interrupt (Ctrl-C) is not a wedged WSL.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if uninstallStep(ctx, time.Minute, func(ctx context.Context) { <-ctx.Done() }) {
		t.Error("a cancelled uninstall was reported as a timeout")
	}
}
