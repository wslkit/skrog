package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/wslkit/skrog/internal/integrate"
	"github.com/wslkit/skrog/internal/provision"
	"github.com/wslkit/skrog/internal/selfexe"
	"github.com/wslkit/skrog/internal/wsl"
)

func runWSLIntegrate(args []string) int {
	fs := flag.NewFlagSet("wsl-integrate", flag.ContinueOnError)
	var (
		stateDir = fs.String("state-dir", "", "override Skrog's state directory")
		remove   = fs.Bool("remove", false, "unwire the distro instead")
		raw      = fs.Bool("raw-socket", false, "use the engine socket shared at /mnt/wsl directly: faster, but past Skrog's policy, audit log and idle wake")
	)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `usage: skrog wsl-integrate [--raw-socket] <distro>   wire a distro to the engine
       skrog wsl-integrate --remove <distro>
       skrog wsl-integrate                            without arguments: list wired distros

Points docker inside one of your own WSL distros at the Skrog engine. Takes
effect in new login shells. Never touches a distro you did not name, and
`+"`skrog uninstall`"+` unwires everything it wired.

By default docker there goes through skrog.exe, exactly as on Windows: Skrog's
policy, audit log and idle wake apply. It installs skrog-relay in the distro
(%s), which serves an owner-only socket and starts `+"`skrog.exe pipe-relay`"+`
through WSL interop once per connection, about 70 ms each. Interop must be on
in that distro.

--raw-socket instead points DOCKER_HOST at the engine socket, which Skrog
shares at /mnt/wsl only while some distro is integrated this way: no
per-connection cost and no interop needed, but no policy, no audit, every
process in every one of your distros can reach it, and it cannot wake an
idle-stopped engine (run `+"`skrog start`"+` first, or keep idle-timeout off).

Bind mounts of the distro's own paths (-v ~/proj:/src) work under the default:
Skrog makes the distro's root visible to the engine at /mnt/wsl/skrog/mounts/<distro>
the first time one is needed. Under --raw-socket they name the engine distro's
paths instead, as before.

Both write %s.

Exit codes: 0 ok, %d error, %d usage.
`, integrate.RelayPath, integrate.ProfilePath, exitError, exitUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	opts := optsWithResolvedStateDir(provision.Options{StateDir: *stateDir})
	log := cliLogger(false)
	m := &integrate.Manager{WSL: &wsl.Local{}, StateDir: opts.StateDir, Logger: log}

	rest := fs.Args()
	if len(rest) == 0 && !*remove {
		wired, err := m.List()
		if err != nil {
			fmt.Fprintf(os.Stderr, "skrog: %v\n", err)
			return exitError
		}
		if len(wired) == 0 {
			fmt.Println("no distros wired; `skrog wsl-integrate <distro>` wires one")
			return exitOK
		}
		for _, d := range wired {
			transport := "raw socket"
			if m.Gated(d) {
				transport = "gated"
			}
			fmt.Printf("%s\t%s\n", d, transport)
		}
		return exitOK
	}
	if len(rest) != 1 {
		fs.Usage()
		return exitUsage
	}
	target := rest[0]
	ctx := context.Background()

	if *remove {
		if err := m.Remove(ctx, target); err != nil {
			fmt.Fprintf(os.Stderr, "skrog: %v\n", err)
			return exitError
		}
		// The last raw-socket integration gone withdraws the /mnt/wsl share.
		syncSocketShare(ctx, opts, log)
		fmt.Printf("%s unwired; open a new shell there for it to take effect\n", target)
		return exitOK
	}

	p := &provision.Provisioner{Logger: log}
	engineDistro, ok := requireDistroInstall(p, opts)
	if !ok {
		return exitNotFound
	}
	if err := integrateDistro(ctx, m, target, engineDistro, opts.StateDir, *raw); err != nil {
		fmt.Fprintf(os.Stderr, "skrog: %v\n", err)
		return exitError
	}
	// Publishes the share for a raw integration, or withdraws it when this
	// distro was the last raw one and is now gated.
	syncSocketShare(ctx, opts, log)
	how := "through Skrog: policy, audit log and idle wake apply"
	if *raw {
		how = "over the raw engine socket: Skrog's policy, audit log and idle wake do not apply"
	}
	fmt.Printf(`%s wired to the Skrog engine, %s.

Open a new shell in it and docker just works:

  wsl -d %s
  docker ps

Undo anytime with: skrog wsl-integrate --remove %s
`, target, how, target, target)
	return exitOK
}

// distroMounts provides the pipe server's DistroRoot and DistroResolve: an
// integrated distro's root, bound where the engine can see it, and where the
// symlinks in its paths lead, for rewriting that distro's bind sources (#656).
func distroMounts(stateDir string, log *slog.Logger) *integrate.Mounts {
	return &integrate.Mounts{Manager: &integrate.Manager{WSL: &wsl.Local{}, StateDir: stateDir, Logger: log}}
}

// syncSocketShare makes the engine's /mnt/wsl share match the recorded
// integrations now, rather than at the next engine start. The share exists
// only while some distro is integrated with --raw-socket (#656).
func syncSocketShare(ctx context.Context, opts provision.Options, log *slog.Logger) {
	p := &provision.Provisioner{Logger: log}
	if d, ok := resolveDistro(p, opts); ok {
		opts.Distro = d
		p.SyncSocketShare(ctx, opts)
	}
}

// integrateDistro wires one distro, gated unless raw.
func integrateDistro(ctx context.Context, m *integrate.Manager, target, engineDistro, stateDir string, raw bool) error {
	if raw {
		return m.Integrate(ctx, target, engineDistro, provision.SharedSocketPath(engineDistro))
	}
	r, err := gatedRelay(stateDir)
	if err != nil {
		return err
	}
	return m.IntegrateGated(ctx, target, engineDistro, r)
}

// gatedRelay finds what a gated integration needs: skrog-relay, shipped
// beside skrog.exe in a release.
func gatedRelay(stateDir string) (integrate.Relay, error) {
	self, err := selfexe.Path()
	if err != nil {
		return integrate.Relay{}, err
	}
	bin := filepath.Join(filepath.Dir(self), "skrog-relay")
	if !fileExists(bin) {
		return integrate.Relay{}, fmt.Errorf("skrog-relay is not beside %s. A release has it; from a source "+
			"build, run `GOOS=linux go build -o %s ./cmd/skrog-relay`. Or use --raw-socket, which skips "+
			"Skrog's policy, audit log and idle wake", self, bin)
	}
	return integrate.Relay{Binary: bin, Exe: self, StateDir: stateDir}, nil
}
