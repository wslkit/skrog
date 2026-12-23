package integrate

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// MountsDir is where integrated distros' roots are made visible to the engine
// (#656). /mnt/wsl is a tmpfs every distro in the VM shares, with shared
// mount propagation, so a bind made there inside one distro is seen by the
// engine distro.
const MountsDir = "/mnt/wsl/skrog/mounts"

// MountRoot is where target's root is visible to the engine.
func MountRoot(target string) string { return MountsDir + "/" + target }

// ensureMountScript binds the distro's root at $1 unless something is already
// mounted there. Non-recursive on purpose: a recursive bind of / would carry
// /mnt/wsl into itself, and the distro's /mnt/c and friends are the same for
// the engine anyway. /proc/self/mounts rather than mountpoint(1), which not
// every distro has.
//
// The mounts folder is root-only: /mnt/wsl is visible to every distro in the
// VM, and an ordinary user elsewhere has no business browsing this one's
// files through it. dockerd runs as root and is unaffected.
//
// A file at $1 is GuardScript's, left while the root could not be bound.
const ensureMountScript = `grep -qF " $1 " /proc/self/mounts && exit 0; [ -d "$1" ] || rm -f "$1"; mkdir -p "$1" && chmod 0700 "${1%/*}" && mount --bind / "$1"`

// mountFresh is how long a made mount is trusted before it is checked again.
// The check is a wsl.exe round trip, and `docker compose up` creates many
// containers in a row. It is short because trusting a mount that is gone
// brings back the bug this exists to fix: after `wsl --shutdown` the bind is
// gone, and dockerd would silently create an empty directory in its place.
const mountFresh = 10 * time.Second

// Mounts makes an integrated distro's root visible to the engine on demand,
// for the supervisor's bind rewrite (pipeproxy.Server.DistroRoot).
type Mounts struct {
	Manager *Manager

	mu    sync.Mutex
	until map[string]time.Time
	now   func() time.Time
}

// Root returns where distro's root is visible to the engine, making the bind
// first if it is not there.
//
// Only a distro recorded as a gated integration gets one. The distro name on
// a connection is the relay's own claim; refusing every other name keeps a
// made-up or stale one from binding some other distro's files, or booting a
// stopped distro to do it.
func (m *Mounts) Root(distro string) (string, error) {
	if err := m.checkGated(distro); err != nil {
		return "", err
	}
	dir := MountRoot(distro)

	m.mu.Lock()
	now := m.clock()
	if t, ok := m.until[distro]; ok && now.Before(t) {
		m.mu.Unlock()
		return dir, nil
	}
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := m.ensure(ctx, distro); err != nil {
		return "", err
	}
	return dir, nil
}

func (m *Mounts) checkGated(distro string) error {
	if !m.Manager.Gated(distro) {
		return fmt.Errorf("%s is not integrated with `skrog wsl-integrate`, so its paths cannot be mounted; "+
			"run `skrog wsl-integrate %s`", distro, distro)
	}
	return nil
}

// ensure binds distro's root unless it already is, and trusts it for a while.
func (m *Mounts) ensure(ctx context.Context, distro string) error {
	dir := MountRoot(distro)
	if out, err := m.Manager.WSL.Exec(ctx, distro, "root", "sh", "-c", ensureMountScript, "sh", dir); err != nil {
		return fmt.Errorf("making %s's files visible to the engine at %s: %w %s", distro, dir, err, out)
	}

	m.mu.Lock()
	if m.until == nil {
		m.until = map[string]time.Time{}
	}
	m.until[distro] = m.clock().Add(mountFresh)
	m.mu.Unlock()
	m.Manager.log().Info("distro root visible to the engine", "distro", distro, "at", dir)
	return nil
}

func (m *Mounts) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}
