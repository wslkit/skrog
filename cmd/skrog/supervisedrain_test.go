package main

import (
	"testing"
	"time"
)

// The loop must be told to stop and then waited for: returning straight after
// Serve is what skipped the prune grace period (#423) in production.
func TestDrainSupervisorStopsAndWaitsForTheLoop(t *testing.T) {
	done := make(chan struct{})
	stopped := make(chan struct{})
	stop := func() {
		close(stopped)
		go func() {
			time.Sleep(50 * time.Millisecond) // the loop finishing its prune
			close(done)
		}()
	}
	began := time.Now()
	drainSupervisor(stop, done, 5*time.Second, nil)
	select {
	case <-stopped:
	default:
		t.Fatal("the loop's context was never cancelled")
	}
	select {
	case <-done:
	default:
		t.Fatal("returned before the loop did")
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("took %v for a loop that finished in 50ms", took)
	}
}

// A loop that never returns must not keep the process alive.
func TestDrainSupervisorGivesUpAtTheLimit(t *testing.T) {
	began := time.Now()
	drainSupervisor(func() {}, make(chan struct{}), 100*time.Millisecond, nil)
	if took := time.Since(began); took < 100*time.Millisecond || took > 2*time.Second {
		t.Errorf("took %v, want about the 100ms limit", took)
	}
}
