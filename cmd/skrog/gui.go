package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/wslkit/skrog/internal/config"
	"github.com/wslkit/skrog/internal/gui"
	"github.com/wslkit/skrog/internal/provision"
)

// guiExample is a container that opens a real window, verified end to end
// with these exact packages: GTK 4 needs Mesa's GL libraries even with no GPU
// (it falls back to software rendering), and without them it aborts at start.
const guiExample = `docker run --rm --device skrog.dev/gui=all alpine:3.22 sh -c \
    "apk add -q gnome-calculator font-dejavu mesa-gles mesa-egl mesa-dri-gallium && gnome-calculator"`

// runEnableGUI is `skrog enable-gui`: install the WSLg CDI spec so containers
// can open windows on the Windows desktop and play sound (#582). WSLg already
// runs for the engine distro; this tells the engine how to hand its sockets
// to a container that asks.
func runEnableGUI(args []string) int {
	fs := flag.NewFlagSet("enable-gui", flag.ContinueOnError)
	var (
		stateDir = fs.String("state-dir", "", "override Skrog's state directory")
		distro   = fs.String("distro", "", "WSL distro (default: from the install manifest)")
		off      = fs.Bool("off", false, "disable GUI access (remove the CDI spec)")
	)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `usage: skrog enable-gui [--off]

Lets containers open windows on the Windows desktop and play sound, through
WSLg. A container asks for it as a device:

  %s

  --device skrog.dev/gui=all      Wayland + audio (what most apps need)
  --device skrog.dev/gui=wayland  windows only
  --device skrog.dev/gui=audio    sound and microphone only (PulseAudio)
  --device skrog.dev/gui=x11      X11, for apps without Wayland support

The same name works in compose (devices: ["skrog.dev/gui=all"]) and in a
devcontainer.json ("runArgs": ["--device", "skrog.dev/gui=all"]).

X11 is never part of "all": any X11 client can read every other X11 window's
keystrokes and contents, including other distros' apps. Ask for it by name,
per container, only when the app has no Wayland support.

WSLg comes with WSL on Windows 11 and with WSL from the Microsoft Store on
Windows 10; nothing is installed in the engine. The sockets are bound into
containers read-only, so no container can tamper with another's display.
After WSLg restarts (wsl --shutdown), restart running GUI containers.

The setting persists: the spec is re-installed on every engine start. --off
removes it.

Exit codes: 0 ok, %d error, %d usage, %d not installed / WSLg not running.

flags:
`, guiExample, exitError, exitUsage, exitNotFound)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	opts := optsWithResolvedStateDir(provision.Options{StateDir: *stateDir, Distro: *distro})
	log := cliLogger(false)
	p := &provision.Provisioner{Logger: log}
	if refuseDistroConflict(p, opts) {
		return exitUsage
	}

	targetDistro, ok := requireDistroInstall(p, opts)
	if !ok {
		return exitNotFound
	}
	opts.Distro = targetDistro

	ctx, stop := interruptible()
	defer stop()

	if *off {
		if err := config.Set(opts.StateDir, config.KeyGUI, "off"); err != nil {
			fmt.Fprintf(os.Stderr, "skrog: %v\n", err)
			return exitError
		}
		// dockerd reads CDI specs on every create, so removing the file takes
		// effect on the next `docker run`. Containers already running keep
		// their sockets until they stop.
		if err := p.ConfigureGUI(ctx, opts, false); err != nil {
			log.Warn("could not remove the CDI spec", "error", err)
		}
		fmt.Println("GUI access disabled. Running containers keep it until they stop.")
		return exitOK
	}

	// WSLg must actually be there, or every container asking for the device
	// would fail at create with a mount error that names a socket path and
	// says nothing about why.
	s, err := p.GUISockets(ctx, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "skrog: checking for WSLg in %q: %v\n", opts.Distro, err)
		return exitError
	}
	if !s.Wayland && !s.Audio {
		fmt.Fprintf(os.Stderr, `skrog: WSLg is not running in %q.

Looked for %s and %s and found neither. That means one of:
  - GUI apps are turned off: guiApplications=false in %%USERPROFILE%%\.wslconfig
    (remove it, then `+"`wsl --shutdown`"+`);
  - WSL is too old, or is the in-box Windows 10 WSL, which has no WSLg:
    run `+"`wsl --update`"+`;
  - WSLg failed to start: see /mnt/wslg/stderr.log in any distro, then
    `+"`wsl --shutdown`"+` and `+"`skrog start`"+`.
`, opts.Distro, gui.WaylandSocket, gui.PulseSocket)
		return exitNotFound
	}

	if err := config.Set(opts.StateDir, config.KeyGUI, "on"); err != nil {
		fmt.Fprintf(os.Stderr, "skrog: %v\n", err)
		return exitError
	}
	if err := p.ConfigureGUI(ctx, opts, true); err != nil {
		fmt.Fprintf(os.Stderr, "skrog: installing the CDI spec: %v\n", err)
		return exitError
	}

	fmt.Printf(`GUI access enabled. Open a window from a container:

  %s

Use --device skrog.dev/gui=all in docker run, or "skrog.dev/gui=all" under
devices: in compose. X11-only apps need skrog.dev/gui=x11 instead.
`, guiExample)
	// Partial WSLg is worth saying out loud: the devices that need the
	// missing socket will fail at create, and the reason is not in that error.
	for _, m := range []struct {
		have        bool
		what, which string
	}{
		{s.Wayland, "the Wayland socket", "skrog.dev/gui=wayland and =all"},
		{s.Audio, "the PulseAudio socket", "skrog.dev/gui=audio and =all"},
		{s.X11, "the X11 socket", "skrog.dev/gui=x11"},
	} {
		if !m.have {
			fmt.Printf("\nNote: WSLg has no %s right now, so %s will fail until it does.\n", m.what, m.which)
		}
	}
	return exitOK
}
