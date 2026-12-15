package integrate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func gatedUbuntu(t *testing.T) (*Mounts, *fakeWSL, *time.Time) {
	t.Helper()
	m, f := manager(t, "Ubuntu", "Debian", "skrog-engine")
	f.out = map[string]string{"wslpath": "/mnt/c/Skrog/skrog.exe"}
	if err := m.IntegrateGated(context.Background(), "Ubuntu", "skrog-engine", gatedRelay()); err != nil {
		t.Fatal(err)
	}
	f.execs = nil
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	return &Mounts{Manager: m, now: func() time.Time { return now }}, f, &now
}

func TestMountsBindsAGatedDistroAndCaches(t *testing.T) {
	mt, f, now := gatedUbuntu(t)
	dir, err := mt.Root("Ubuntu")
	if err != nil || dir != "/mnt/wsl/skrog/mounts/Ubuntu" {
		t.Fatalf("Root = %q, %v", dir, err)
	}
	if len(f.execs) != 1 || f.execs[0][1] != "root" || !strings.Contains(strings.Join(f.execs[0], " "), "mount --bind / ") ||
		f.execs[0][len(f.execs[0])-1] != dir {
		t.Fatalf("execs = %v", f.execs)
	}
	mt.Root("Ubuntu")
	if len(f.execs) != 1 {
		t.Errorf("checked again within the freshness window: %d execs", len(f.execs))
	}
	*now = now.Add(2 * mountFresh)
	mt.Root("Ubuntu")
	if len(f.execs) != 2 {
		t.Errorf("not checked again after the window: %d execs", len(f.execs))
	}
}

// Only a recorded gated integration gets its root bound: the origin is the
// relay's claim, and must not be able to expose or boot any other distro.
func TestMountsRefusesADistroThatIsNotGated(t *testing.T) {
	mt, f, _ := gatedUbuntu(t)
	for _, d := range []string{"Debian", "skrog-engine", "Nope"} {
		if _, err := mt.Root(d); err == nil || !strings.Contains(err.Error(), "wsl-integrate") {
			t.Errorf("Root(%q) err = %v", d, err)
		}
	}
	if len(f.execs) != 0 {
		t.Errorf("ran commands for distros that are not gated: %v", f.execs)
	}
}

func TestMountsFailureIsNotCached(t *testing.T) {
	mt, f, _ := gatedUbuntu(t)
	f.execErr = errors.New("exit status 32")
	if _, err := mt.Root("Ubuntu"); err == nil || !strings.Contains(err.Error(), "visible to the engine") {
		t.Fatalf("err = %v", err)
	}
	f.execErr = nil
	if _, err := mt.Root("Ubuntu"); err != nil {
		t.Fatal(err)
	}
	if len(f.execs) != 2 {
		t.Errorf("a failure was cached: %d execs", len(f.execs))
	}
}

// Unwiring takes the bind down too.
func TestRemoveUnmountsTheDistroRoot(t *testing.T) {
	m, f := manager(t, "Ubuntu", "skrog-engine")
	if err := m.Remove(context.Background(), "Ubuntu"); err != nil {
		t.Fatal(err)
	}
	last := f.execs[len(f.execs)-1]
	if !strings.Contains(strings.Join(last, " "), "umount -l") || last[len(last)-1] != MountRoot("Ubuntu") {
		t.Errorf("remove = %v", last)
	}
}
