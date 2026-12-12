package supervise_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/wslkit/skrog/internal/supervise"
	"github.com/wslkit/skrog/internal/wsl"
)

const logonCode = "Wsl/Service/CreateInstance/CreateVm/HCS/ERROR_LOGON_TYPE_NOT_GRANTED"

func vmError() error {
	return fmt.Errorf("WSL cannot run the skrog-engine distro: %w", &wsl.ExecError{
		Err:    errors.New("exit status 0xffffffff"),
		Output: "Logon failure.\nError code: " + logonCode + "\n",
		Code:   logonCode,
	})
}

// #609: a failing start is recorded where status and doctor can see it, and
// the record goes as soon as the engine is up.
func TestFailedStartIsRecordedAndClearedOnRecovery(t *testing.T) {
	e := &fakeEngine{startErr: vmError()}
	s, dir := newSup(t, e, 0)

	s.TickForTest(context.Background())
	f := supervise.ReadStartFailure(dir)
	if f == nil {
		t.Fatal("no start-failure record after a failed start")
	}
	if f.Attempts != 1 || f.Code != logonCode || f.At.IsZero() {
		t.Errorf("record = %+v, want 1 attempt, code %s, a time", f, logonCode)
	}

	// The engine comes up (a reboot, say); the healthy tick clears it.
	e.mu.Lock()
	e.startErr, e.running = nil, true
	e.mu.Unlock()
	s.TickForTest(context.Background())
	if f := supervise.ReadStartFailure(dir); f != nil {
		t.Errorf("record still present with the engine up: %+v", f)
	}
}

// A record left by a supervisor that was failing before it exited must not
// outlive the next one's first healthy tick.
func TestPredecessorsStartFailureIsSwept(t *testing.T) {
	failing := &fakeEngine{startErr: vmError()}
	s1, dir := newSup(t, failing, 0)
	s1.TickForTest(context.Background())
	if supervise.ReadStartFailure(dir) == nil {
		t.Fatal("setup: no record written")
	}

	s2 := &supervise.Supervisor{Engine: &fakeEngine{running: true}, Config: s1.Config, Log: quiet()}
	s2.TickForTest(context.Background())
	if f := supervise.ReadStartFailure(dir); f != nil {
		t.Errorf("the previous supervisor's record survived a healthy tick: %+v", f)
	}
}

func TestDemandRecordsAFailedColdStart(t *testing.T) {
	e := &fakeEngine{startErr: vmError()}
	s, dir := newSup(t, e, 0)
	if err := supervise.WriteEngineState(dir, supervise.EngineIdle); err != nil {
		t.Fatal(err)
	}
	if err := s.Demand(context.Background()); err == nil {
		t.Fatal("Demand succeeded with a failing start")
	}
	if f := supervise.ReadStartFailure(dir); f == nil || f.Code != logonCode {
		t.Errorf("record after a failed cold start = %+v, want code %s", f, logonCode)
	}
}
