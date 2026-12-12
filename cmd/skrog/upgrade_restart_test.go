package main

import (
	"errors"
	"strings"
	"testing"
)

// #627: upgrade --apply stopped the supervisor and relied on skrogw to bring
// it back, but a requested stop exits 0, which skrogw does not respawn. The
// supervisor must be started again, by the new binary.
func TestUpgradeRestartsTheSupervisorItStopped(t *testing.T) {
	var calls []string
	code := restartOntoNewBinary(supervisorRestart{
		held:    func() bool { return true },
		recycle: func() int { calls = append(calls, "recycle"); return exitOK },
		start:   func() error { calls = append(calls, "start"); return nil },
	})
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d", code, exitOK)
	}
	if got := strings.Join(calls, ","); got != "recycle,start" {
		t.Errorf("calls = %s, want recycle,start: stopping alone leaves docker down", got)
	}
}

// A supervisor that was not running stays not running: an upgrade is not a
// `skrog start`.
func TestUpgradeLeavesAStoppedSupervisorStopped(t *testing.T) {
	code := restartOntoNewBinary(supervisorRestart{
		held:    func() bool { return false },
		recycle: func() int { t.Error("recycled a supervisor that was not running"); return exitOK },
		start:   func() error { t.Error("started a supervisor that was not running"); return nil },
	})
	if code != exitOK {
		t.Errorf("exit code = %d, want %d", code, exitOK)
	}
}

// Either half failing is an error, never a reported success.
func TestUpgradeReportsARestartThatFailed(t *testing.T) {
	if code := restartOntoNewBinary(supervisorRestart{
		held:    func() bool { return true },
		recycle: func() int { return exitError },
		start:   func() error { t.Error("started after the old supervisor would not stop"); return nil },
	}); code == exitOK {
		t.Error("a supervisor that would not stop was reported as success")
	}
	if code := restartOntoNewBinary(supervisorRestart{
		held:    func() bool { return true },
		recycle: func() int { return exitOK },
		start:   func() error { return errors.New("engine did not come up") },
	}); code == exitOK {
		t.Error("a supervisor that did not come back was reported as success")
	}
}
