// Package integrate shares the Skrog engine into the user's own WSL distros
// (#42): Desktop parity for people whose workflow lives inside a distro.
//
// Two transports. The default (#656) is gated: a small listener, skrog-relay,
// serves a per-user socket in the target distro and carries each connection
// to skrog.exe on Windows through WSL interop, so it reaches the engine
// through the supervisor's pipe: the policy gate, the audit log and idle wake
// apply exactly as they do on Windows. The opt-out is the raw socket, the
// /mnt/wsl bind mount the provisioner publishes (provision.SharedSocketPath):
// faster, but past all three. Either way the target distro's environment is
// wired through a profile.d script. Consent is the command itself —
// nothing here runs unless the user asked for that specific distro — and
// every integration is recorded so `skrog uninstall` can reverse it.
package integrate

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wslkit/skrog/internal/wsl"
)

// ProfilePath is the script written inside a target distro. profile.d keeps
// it out of the user's own dotfiles and makes removal a single rm.
const ProfilePath = "/etc/profile.d/skrog.sh"

// Manager wires and unwires distros.
type Manager struct {
	// WSL runs commands in distros. Required.
	WSL wsl.WSL
	// StateDir is where integrations are recorded. Required.
	StateDir string
	// Logger defaults to slog.Default().
	Logger *slog.Logger
}

func (m *Manager) log() *slog.Logger {
	if m.Logger != nil {
		return m.Logger
	}
	return slog.Default()
}

func (m *Manager) recordPath() string {
	return filepath.Join(m.StateDir, "integrations.json")
}

// gatedPath lists the integrations that use the gated relay. It is kept apart
// from integrations.json, whose format is unchanged, so an older skrog still
// reads and unwires every integration; an entry missing here is a raw-socket
// one, which every integration made before the relay was.
func (m *Manager) gatedPath() string {
	return filepath.Join(m.StateDir, "integrations-gated.json")
}

// RelayDir holds skrog-relay inside an integrated distro.
const RelayDir = "/usr/local/lib/skrog"

// RelayPath is the installed listener.
const RelayPath = RelayDir + "/skrog-relay"

// Relay names, as Windows paths, what a gated integration runs.
type Relay struct {
	// Binary is skrog-relay, the Linux listener shipped beside skrog.exe.
	Binary string
	// Exe is skrog.exe, which the listener runs once per connection.
	Exe string
	// StateDir is passed to `skrog.exe pipe-relay`, so a distro wired to a
	// non-default install reaches that install's supervisor.
	StateDir string
}

// Integrate wires DOCKER_HOST inside target to the engine's shared socket:
// the raw transport, past the supervisor (`wsl-integrate --raw-socket`).
func (m *Manager) Integrate(ctx context.Context, target, engineDistro, socketPath string) error {
	if err := m.check(ctx, target, engineDistro); err != nil {
		return err
	}
	// The script announces its origin and its undo, because the person who
	// finds it in six months may not be the person who ran the command.
	content := fmt.Sprintf(
		"# Written by `skrog wsl-integrate --raw-socket %s`; remove with `skrog wsl-integrate --remove %s`.\n"+
			"# Points docker at the Skrog engine shared from the %s distro, directly: Skrog's\n"+
			"# policy, audit log and idle wake do not apply to it.\n"+
			`export DOCKER_HOST="unix://%s"`+"\n",
		target, target, engineDistro, socketPath)
	if err := m.writeProfile(ctx, target, content); err != nil {
		return err
	}
	// A distro switching from the gated transport keeps no relay: one left
	// running would go on serving the gated socket to any shell that still
	// has it in DOCKER_HOST, which is not what the user just chose.
	if _, err := m.WSL.Exec(ctx, target, "root", "sh", "-c", stopRelayScript, "sh", MountRoot(target)); err != nil {
		return fmt.Errorf("removing skrog-relay from %s: %w", target, err)
	}
	if err := m.record(target, true, false); err != nil {
		return err
	}
	m.log().Info("distro integrated", "distro", target, "transport", "raw socket", "socket", socketPath)
	return nil
}

// IntegrateGated installs skrog-relay in target and wires DOCKER_HOST to the
// socket it serves, so docker there goes through the supervisor (#656).
//
// Every precondition is checked before the profile script is written: a
// script pointing at a listener that cannot run would leave docker broken in
// every new shell, with the reason nowhere in sight.
func (m *Manager) IntegrateGated(ctx context.Context, target, engineDistro string, r Relay) error {
	if err := m.check(ctx, target, engineDistro); err != nil {
		return err
	}

	// Copy, then rename: a relay already running from the old file keeps
	// running, and nothing ever sees half a binary.
	if out, err := m.WSL.Exec(ctx, target, "root", "sh", "-c",
		`set -e; src=$(wslpath -u "$1"); mkdir -p `+RelayDir+`; cp "$src" `+RelayPath+`.new; `+
			`chmod 755 `+RelayPath+`.new; mv -f `+RelayPath+`.new `+RelayPath,
		"sh", r.Binary); err != nil {
		return fmt.Errorf("installing skrog-relay in %s: %w %s", target, err, strings.TrimSpace(out))
	}

	// The rest runs as the distro's default user: the person who will type
	// docker there.
	if _, err := m.WSL.Exec(ctx, target, "", RelayPath, "-version"); err != nil {
		return fmt.Errorf("skrog-relay does not run in %s (built for another architecture?): %w", target, err)
	}
	linuxExe, err := m.WSL.Exec(ctx, target, "", "wslpath", "-u", r.Exe)
	linuxExe = strings.TrimSpace(linuxExe)
	if err != nil || linuxExe == "" {
		return fmt.Errorf("%s cannot see %s (is the Windows drive mounted there?): %v", target, r.Exe, err)
	}
	if _, err := m.WSL.Exec(ctx, target, "", linuxExe, "help"); err != nil {
		return fmt.Errorf("%s cannot run Windows programs, which the gated transport needs: "+
			"WSL interop is off there ([interop] enabled=false in its /etc/wsl.conf?). "+
			"Turn it on, or use --raw-socket, which skips Skrog's policy, audit log and idle wake: %w",
			target, err)
	}

	if err := m.writeProfile(ctx, target, gatedProfile(target, linuxExe, r.StateDir)); err != nil {
		return err
	}
	if err := m.record(target, true, true); err != nil {
		return err
	}
	m.log().Info("distro integrated", "distro", target, "transport", "gated relay", "exe", linuxExe)
	return nil
}

// gatedProfile is the profile.d script for the gated transport.
//
// On each login shell it starts the user's relay if none is serving (that
// returns at once when one is) and only then exports DOCKER_HOST, so a shell
// where the relay could not start keeps whatever docker setup it had rather
// than pointing at a dead socket. The socket lives in the user's runtime
// directory, owner-only: other Linux users of the distro do not get the
// engine, where the raw socket is 0666.
func gatedProfile(target, linuxExe, stateDir string) string {
	return "# Written by `skrog wsl-integrate " + target + "`; remove with `skrog wsl-integrate --remove " + target + "`.\n" +
		"# Points docker at the Skrog engine through skrog.exe on Windows (WSL interop),\n" +
		"# so Skrog's policy, audit log and idle wake apply here as they do on Windows.\n" +
		"if [ -x " + RelayPath + " ]; then\n" +
		`  _skrog_dir="${XDG_RUNTIME_DIR:-/tmp/skrog-$(id -u)}"` + "\n" +
		`  [ -d "$_skrog_dir" ] || mkdir -m 700 "$_skrog_dir" 2>/dev/null` + "\n" +
		`  if [ -O "$_skrog_dir" ] && ` + RelayPath + ` -socket "$_skrog_dir/skrog-docker.sock" -- ` +
		shQuote(linuxExe) + ` pipe-relay --from-distro ` + shQuote(target) + ` --state-dir ` + shQuote(stateDir) +
		` 2>>"$_skrog_dir/skrog-relay.log"; then` + "\n" +
		`    export DOCKER_HOST="unix://$_skrog_dir/skrog-docker.sock"` + "\n" +
		"  fi\n" +
		"  unset _skrog_dir\n" +
		"fi\n"
}

// shQuote makes s one shell word, whatever it contains.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (m *Manager) check(ctx context.Context, target, engineDistro string) error {
	if target == engineDistro {
		return fmt.Errorf("%q is the engine distro itself; it talks to its own socket already", target)
	}
	return m.distroExists(ctx, target)
}

// writeProfile writes the script. Content travels as a positional parameter,
// never spliced into the script, so nothing in it can become shell.
func (m *Manager) writeProfile(ctx context.Context, target, content string) error {
	if _, err := m.WSL.Exec(ctx, target, "root",
		"sh", "-c", `printf '%s' "$1" > `+ProfilePath, "sh", content); err != nil {
		return fmt.Errorf("writing %s in %s: %w", ProfilePath, target, err)
	}
	return nil
}

// stopRelayScript stops every skrog-relay running in the distro and deletes
// it. Processes are found by executable, since pkill is not in every distro;
// one whose file was replaced by a reinstall reads as "... (deleted)". A
// relay removes its own socket when stopped.
//
// It also takes down the distro's root bind ($1, MountRoot), which only a
// gated integration uses: a distro switching to the raw socket or unwired
// should not stay visible to the engine. The unmount is lazy (-l) so a
// container still using it does not make the command fail; a mount point
// that is not one is left alone.
const stopRelayScript = `for p in /proc/[0-9]*; do case "$(readlink "$p/exe" 2>/dev/null)" in "` +
	RelayPath + `"|"` + RelayPath + ` (deleted)") kill "${p#/proc/}" 2>/dev/null;; esac; done; rm -rf ` + RelayDir +
	`; if grep -qF " $1 " /proc/self/mounts; then umount -l "$1"; fi; rmdir "$1" 2>/dev/null; true`

// removeScript undoes either transport: the relay, then the script.
const removeScript = stopRelayScript + `; rm -f ` + ProfilePath

// Remove unwires a distro. A distro that is already clean — or no longer
// exists — counts as success: the user asked for a state, not an action.
func (m *Manager) Remove(ctx context.Context, target string) error {
	if err := m.distroExists(ctx, target); err == nil {
		if _, err := m.WSL.Exec(ctx, target, "root", "sh", "-c", removeScript, "sh", MountRoot(target)); err != nil {
			return fmt.Errorf("removing %s from %s: %w", ProfilePath, target, err)
		}
	} else {
		m.log().Info("distro no longer exists; unrecording only", "distro", target)
	}
	if err := m.record(target, false, false); err != nil {
		return err
	}
	m.log().Info("distro integration removed", "distro", target)
	return nil
}

// RawCount is how many recorded integrations use the raw socket: the only
// ones whose traffic the supervisor cannot see, so the only reason for the
// idle check to probe the engine socket.
func (m *Manager) RawCount() (int, error) {
	all, err := m.loadList(m.recordPath())
	if err != nil {
		return 0, err
	}
	gated, err := m.loadList(m.gatedPath())
	if err != nil {
		return 0, err
	}
	n := 0
	for d := range all {
		if !gated[d] {
			n++
		}
	}
	return n, nil
}

// Gated reports whether target is recorded as using the gated relay.
func (m *Manager) Gated(target string) bool {
	gated, err := m.loadList(m.gatedPath())
	return err == nil && gated[target]
}

// List returns the recorded integrations, sorted.
func (m *Manager) List() ([]string, error) {
	set, err := m.loadList(m.recordPath())
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	sort.Strings(out)
	return out, nil
}

// RemoveAll unwires every recorded distro, best-effort, for uninstall.
func (m *Manager) RemoveAll(ctx context.Context) {
	distros, err := m.List()
	if err != nil {
		m.log().Warn("could not read integrations; profile scripts may remain", "error", err)
		return
	}
	for _, d := range distros {
		if err := m.Remove(ctx, d); err != nil {
			m.log().Warn("could not unwire distro", "distro", d, "error", err)
		}
	}
}

func (m *Manager) distroExists(ctx context.Context, target string) error {
	distros, err := m.WSL.List(ctx)
	if err != nil {
		return fmt.Errorf("listing distros: %w", err)
	}
	names := make([]string, 0, len(distros))
	for _, d := range distros {
		if d.Name == target {
			return nil
		}
		names = append(names, d.Name)
	}
	return fmt.Errorf("no WSL distro named %q (have: %s)", target, strings.Join(names, ", "))
}

func (m *Manager) loadList(path string) (map[string]bool, error) {
	set := map[string]bool{}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return set, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading integrations: %w", err)
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	for _, d := range list {
		set[d] = true
	}
	return set, nil
}

// record adds or removes target, and notes whether it is gated.
func (m *Manager) record(target string, present, gated bool) error {
	if err := m.update(m.recordPath(), target, present); err != nil {
		return err
	}
	return m.update(m.gatedPath(), target, present && gated)
}

func (m *Manager) update(path, target string, present bool) error {
	set, err := m.loadList(path)
	if err != nil {
		return err
	}
	if set[target] == present {
		return nil
	}
	if present {
		set[target] = true
	} else {
		delete(set, target)
	}
	list := make([]string, 0, len(set))
	for d := range set {
		list = append(list, d)
	}
	sort.Strings(list)

	if err := os.MkdirAll(m.StateDir, 0o755); err != nil {
		return fmt.Errorf("creating state dir: %w", err)
	}
	b, _ := json.MarshalIndent(list, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("recording integration: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("committing integration record: %w", err)
	}
	return nil
}
