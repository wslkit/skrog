package integrate

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// resolveMark starts each answer of resolveScript. wsl.exe mixes its own
// notices ("wsl: A localhost proxy configuration was detected...") into the
// output, and one of those must not be read as a path.
const resolveMark = "skrog-path:"

// resolveScript prints where each argument, an absolute path, leads once its
// symlinks are followed. What does not exist yet is kept as typed below the
// deepest part that does: dockerd makes a missing bind source.
const resolveScript = `for p; do q=$p; t=; ` +
	`while [ ! -e "$q" ] && [ ! -L "$q" ]; do t="/${q##*/}$t"; q=${q%/*}; [ -n "$q" ] || q=/; done; ` +
	`r=$(readlink -f "$q") && [ -n "$r" ] || { echo "$q is a broken symlink"; exit 1; }; ` +
	`[ "$r" = / ] && [ -n "$t" ] && r=; echo "` + resolveMark + `$r$t"; done`

// Resolve follows the symlinks in paths as distro sees them
// (pipeproxy.Server.DistroResolve). The engine opens a path below the distro's
// root bind, where a link to /srv/data would lead to the ENGINE's /srv/data.
//
// Only for a gated distro, for the reason Root gives.
func (m *Mounts) Resolve(distro string, paths []string) ([]string, error) {
	if err := m.checkGated(distro); err != nil {
		return nil, err
	}
	for _, p := range paths {
		if strings.ContainsAny(p, "\r\n") {
			return nil, fmt.Errorf("%q: a path with a line break cannot be mounted from %s", p, distro)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := m.Manager.WSL.Exec(ctx, distro, "root", append([]string{"sh", "-c", resolveScript, "sh"}, paths...)...)
	if err != nil {
		return nil, fmt.Errorf("following symlinks in %s: %w %s", distro, err, strings.TrimSpace(out))
	}
	var real []string
	for _, line := range strings.Split(out, "\n") {
		if r, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), resolveMark); ok {
			real = append(real, r)
		}
	}
	if len(real) != len(paths) {
		return nil, fmt.Errorf("following symlinks in %s: %d answers for %d paths: %q", distro, len(real), len(paths), out)
	}
	return real, nil
}
