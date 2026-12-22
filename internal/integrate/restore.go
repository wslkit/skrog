package integrate

import (
	"context"
	"path"
	"strings"
	"sync"
)

// Restoring the distro root binds at an engine start.
//
// A bind under MountsDir lives in the VM's memory, so `wsl --shutdown` takes
// it, while the containers and volumes that use it are on the engine's disk
// and come back. dockerd starts the ones with a restart policy by itself, and
// makes any missing bind source as an empty directory: a database would come
// up fresh, on a tmpfs. The VM going down takes dockerd with it, so putting
// the binds back before each dockerd launch covers every later start too,
// whoever asks for it.

// usedRootsScript prints the paths under MountsDir that the engine's
// containers and volumes use. Stopped containers count: one can be started at
// any time, from Windows as well.
const usedRootsScript = `cat /var/lib/docker/containers/*/hostconfig.json /var/lib/docker/volumes/*/opts.json 2>/dev/null | ` +
	`grep -o '` + MountsDir + `/[A-Za-z0-9._-][A-Za-z0-9._-]*' | sort -u`

// GuardScript runs in the engine distro just before dockerd. Where a root is
// used but not mounted, it leaves a file: dockerd cannot make a directory
// below a file, so the container fails to start and says why, rather than
// running on an empty directory. ensureMountScript replaces the file when the
// distro's root can be bound again.
//
// It never stops the launch; an engine with one unusable container is still
// an engine.
const GuardScript = `for p in $(` + usedRootsScript + `); do grep -qF " $p " /proc/self/mounts && continue; ` +
	`rmdir "$p" 2>/dev/null; [ -e "$p" ] && continue; ` +
	`mkdir -p ` + MountsDir + ` && chmod 0700 ` + MountsDir + ` && : >"$p"; done`

// Restore makes the root of every gated distro that the engine's containers
// or volumes use visible to it again. Call it while dockerd is down. It boots
// those distros, and only those.
//
// Failures are logged, not returned: GuardScript turns each into an error on
// the containers it concerns.
func (m *Mounts) Restore(ctx context.Context, engineDistro string) {
	gated, err := m.Manager.loadList(m.Manager.gatedPath())
	if err != nil {
		m.Manager.log().Warn("cannot read integrations; distro files are not made visible to the engine", "error", err)
		return
	}
	if len(gated) == 0 {
		return // most installs: no round trip
	}
	// grep exits 1 for no match, and sort hides it, so an error is WSL's.
	out, err := m.Manager.WSL.Exec(ctx, engineDistro, "root", "sh", "-c", usedRootsScript)
	if err != nil {
		m.Manager.log().Warn("cannot tell which containers use a distro's files", "error", err)
		return
	}
	var wg sync.WaitGroup
	for _, p := range strings.Fields(out) {
		distro := path.Base(p)
		if !gated[distro] || p != MountRoot(distro) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := m.ensure(ctx, distro); err != nil {
				m.Manager.log().Warn("containers that use this distro's files will not start", "distro", distro, "error", err)
			}
		}()
	}
	wg.Wait()
}
