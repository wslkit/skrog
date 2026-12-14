package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// Time limits for the steps of `skrog uninstall` that wait on WSL or docker.
//
// Every one of them runs wsl.exe or docker.exe, which have no deadline of
// their own, so a wedged WSL service used to hang an uninstall forever with
// nothing on screen (the e2e suite sat 37 minutes in one, run 49167983931).
// Healthy, each step takes seconds. The distro step is longer because
// unregistering deletes the engine's disk.
const (
	uninstallStepTimeout   = 2 * time.Minute
	uninstallDistroTimeout = 5 * time.Minute
)

// uninstallStep runs fn under its own deadline and reports whether the deadline,
// rather than fn, ended it.
func uninstallStep(parent context.Context, d time.Duration, fn func(ctx context.Context)) (timedOut bool) {
	ctx, cancel := context.WithTimeout(parent, d)
	defer cancel()
	fn(ctx)
	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// wedgedWSLHelp is what a timed-out uninstall step prints: what probably
// happened, and the way out. Uninstall is safe to run again, which is what
// makes giving up the right answer.
func wedgedWSLHelp(step string, d time.Duration) {
	fmt.Fprintf(os.Stderr, "skrog: %s did not finish within %s; WSL is probably not responding.\n"+
		"  Run `wsl --shutdown` (or restart the WSL service), then `skrog uninstall` again;\n"+
		"  it is safe to run more than once and picks up where this one stopped.\n", step, d)
}
