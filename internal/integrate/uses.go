package integrate

import (
	"context"
	"path"
	"strings"
)

// Use is one container or volume that uses a distro's files.
type Use struct {
	Distro string
	Kind   string // "container" or "volume"
	Name   string
	// Mounted is whether the engine can see the distro's files now.
	Mounted bool
	// Gated is whether the distro is integrated through the gated relay,
	// without which its files are never made visible.
	Gated bool
}

const useMark = "skrog-use:"

// usesScript is usedRootsScript with names: which container or volume uses
// each root, and whether it is mounted. A container's name is the one "Name"
// in its config that starts with a slash.
const usesScript = `for f in /var/lib/docker/containers/*/hostconfig.json /var/lib/docker/volumes/*/opts.json; do ` +
	`for p in $(grep -o '` + MountsDir + `/[A-Za-z0-9._-][A-Za-z0-9._-]*' "$f" 2>/dev/null | sort -u); do ` +
	`d=${f%/*}; s=missing; if grep -qF " $p " /proc/self/mounts; then s=mounted; fi; ` +
	`case "$f" in */hostconfig.json) n="container $(grep -o '"Name":"/[^"]*"' "$d/config.v2.json" | head -n 1 | cut -d/ -f2 | tr -d '"')";; ` +
	`*) n="volume ${d##*/}";; esac; echo "` + useMark + `$p $s $n"; done; done`

// Uses lists the containers and volumes that use an integrated, or once
// integrated, distro's files. It runs in the engine distro, so only call it
// with the engine up.
func (m *Manager) Uses(ctx context.Context, engineDistro string) ([]Use, error) {
	out, err := m.WSL.Exec(ctx, engineDistro, "root", "sh", "-c", usesScript)
	if err != nil {
		return nil, err
	}
	var uses []Use
	for _, line := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), useMark)
		f := strings.Fields(rest)
		if !ok || len(f) != 4 {
			continue
		}
		distro := path.Base(f[0])
		if f[0] != MountRoot(distro) || distro == "." || distro == ".." {
			continue
		}
		uses = append(uses, Use{Distro: distro, Mounted: f[1] == "mounted", Kind: f[2], Name: f[3], Gated: m.Gated(distro)})
	}
	return uses, nil
}
