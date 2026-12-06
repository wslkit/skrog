// Package gui lets containers open windows and play sound on the Windows
// desktop through WSLg (#582): `docker run --device skrog.dev/gui=all ...`.
//
// WSLg already runs a Wayland compositor (Weston, with XWayland) and a
// PulseAudio server for every WSL2 distro, and puts their sockets under
// /mnt/wslg; Windows shows the windows through RDP's RAIL, so they appear as
// ordinary windows on the taskbar. The engine distro gets those mounts like any
// other distro, and dockerd runs in the distro's own mount namespace, so the
// sockets are already one bind mount away from a container. What was missing is
// a way to ask for them that does not mean copying four -v and four -e flags
// out of Microsoft's sample. We do that the way GPU access is done
// (internal/gpu): a Container Device Interface (CDI) spec, which dockerd reads
// natively and which works the same from `docker run --device`, compose
// `devices:` and devcontainer `runArgs`.
//
// # Devices
//
//	skrog.dev/gui=wayland  the Wayland socket, WAYLAND_DISPLAY, XDG_RUNTIME_DIR
//	skrog.dev/gui=audio    the PulseAudio socket, PULSE_SERVER (playback and mic)
//	skrog.dev/gui=all      wayland + audio
//	skrog.dev/gui=x11      the X11 socket and DISPLAY, on its own
//
// # Why X11 is never part of "all"
//
// X11 has no isolation between clients: anything connected to the X server can
// read every other X client's keystrokes and window contents. On WSLg that
// includes the X apps of every other distro on the machine. Wayland clients are
// isolated from each other by the compositor. So "all" is the safe set, and a
// container that needs X11 (older toolkits, Java AWT/Swing, some Electron apps)
// has to ask for it by name, per container, where the choice is visible in the
// run command or compose file.
//
// # Sockets, not directories
//
// Each device binds the socket FILE, read-only, rather than WSLg's directory.
// /mnt/wslg/runtime-dir is shared by every client of the session and is
// world-writable; binding it would let a container delete or replace
// wayland-0 and sit in the middle of every other client's connection.
// Connecting to a socket on a read-only mount works (WSL mounts
// /tmp/.X11-unix read-only itself), so read-only costs nothing. The directories
// the sockets land in are created by the runtime inside the container's own
// root filesystem, private to it.
//
// The X11 device is the exception and binds /mnt/wslg/.X11-unix read-only as a
// directory: X clients find the server by the conventional path
// /tmp/.X11-unix/X0, and a directory bind survives XWayland restarting, which a
// file bind does not. Read-only keeps the same guarantee.
//
// The cost of binding a socket file is that a container keeps the socket it
// started with. If WSLg restarts (it does after `wsl --shutdown`, which
// restarts the engine too), new containers get the new socket and running ones
// must be restarted.
package gui

import "strings"

// Kind is the CDI device kind a container selects with --device <Kind>=<name>.
const Kind = "skrog.dev/gui"

// SpecPath is where the spec lives in the engine distro. /etc/cdi is one of
// dockerd's default cdi-spec-dirs and survives a distro restart; the file name
// keeps it apart from the GPU vendor specs written into the same directory.
const SpecPath = "/etc/cdi/skrog-gui.yaml"

// The WSLg sockets in the engine distro. WSLg creates them under /mnt/wslg for
// every WSL2 distro when GUI applications are enabled (the default).
const (
	WaylandSocket = "/mnt/wslg/runtime-dir/wayland-0"
	PulseSocket   = "/mnt/wslg/PulseServer"
	X11Dir        = "/mnt/wslg/.X11-unix"
	X11Socket     = X11Dir + "/X0"
)

// Device names within Kind.
const (
	DeviceWayland = "wayland"
	DeviceAudio   = "audio"
	DeviceAll     = "all"
	DeviceX11     = "x11"
)

// Devices lists the device names in the order help text shows them.
func Devices() []string { return []string{DeviceAll, DeviceWayland, DeviceAudio, DeviceX11} }

// Ref is the full --device value for a device name, e.g. skrog.dev/gui=all.
func Ref(device string) string { return Kind + "=" + device }

// ProbeScript is a POSIX sh snippet for the engine distro that prints one line
// per socket, "<name> yes" or "<name> no", so a single wsl round trip answers
// every question doctor and enable-gui ask. Names match the Device* constants.
func ProbeScript() string {
	var b strings.Builder
	for _, s := range []struct{ name, path string }{
		{DeviceWayland, WaylandSocket},
		{DeviceAudio, PulseSocket},
		{DeviceX11, X11Socket},
	} {
		b.WriteString(`if [ -S ` + s.path + ` ]; then echo "` + s.name + ` yes"; else echo "` + s.name + ` no"; fi; `)
	}
	return b.String()
}

// Sockets is what ProbeScript found.
type Sockets struct {
	Wayland bool `json:"wayland"`
	Audio   bool `json:"audio"`
	X11     bool `json:"x11"`
}

// Any reports whether WSLg is visibly present at all.
func (s Sockets) Any() bool { return s.Wayland || s.Audio || s.X11 }

// ParseProbe reads ProbeScript's output. Lines it does not recognise are
// ignored, so a stray message from the distro's shell cannot fake a socket.
func ParseProbe(out string) Sockets {
	var s Sockets
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || f[1] != "yes" {
			continue
		}
		switch f[0] {
		case DeviceWayland:
			s.Wayland = true
		case DeviceAudio:
			s.Audio = true
		case DeviceX11:
			s.X11 = true
		}
	}
	return s
}

// Spec is the CDI spec written to SpecPath. cdiVersion 0.5.0 is the first with
// container env edits; dockerd 28.3+ reads well beyond it.
//
// Every device carries at least one mount, which CDI requires of a device (a
// device with no edits is invalid and would make dockerd reject the whole
// file). XDG_RUNTIME_DIR points at the directory the Wayland socket is mounted
// into, so toolkits that look there find it; it is the container's own
// directory, not WSLg's.
func Spec() []byte { return []byte(spec) }

const spec = `# Written by ` + "`skrog enable-gui`" + ` (#582). Removed by ` + "`skrog enable-gui --off`" + `.
# Sockets are bound read-only and one at a time; see internal/gui for why.
cdiVersion: "0.5.0"
kind: "` + Kind + `"
devices:
  - name: ` + DeviceAll + `
    containerEdits:
      env:
        - WAYLAND_DISPLAY=wayland-0
        - XDG_RUNTIME_DIR=/mnt/wslg/runtime-dir
        - PULSE_SERVER=unix:` + PulseSocket + `
      mounts:
        - hostPath: ` + WaylandSocket + `
          containerPath: ` + WaylandSocket + `
          options: [ro, nosuid, nodev, noexec, bind]
        - hostPath: ` + PulseSocket + `
          containerPath: ` + PulseSocket + `
          options: [ro, nosuid, nodev, noexec, bind]
  - name: ` + DeviceWayland + `
    containerEdits:
      env:
        - WAYLAND_DISPLAY=wayland-0
        - XDG_RUNTIME_DIR=/mnt/wslg/runtime-dir
      mounts:
        - hostPath: ` + WaylandSocket + `
          containerPath: ` + WaylandSocket + `
          options: [ro, nosuid, nodev, noexec, bind]
  - name: ` + DeviceAudio + `
    containerEdits:
      env:
        - PULSE_SERVER=unix:` + PulseSocket + `
      mounts:
        - hostPath: ` + PulseSocket + `
          containerPath: ` + PulseSocket + `
          options: [ro, nosuid, nodev, noexec, bind]
  - name: ` + DeviceX11 + `
    containerEdits:
      env:
        - DISPLAY=:0
      mounts:
        - hostPath: ` + X11Dir + `
          containerPath: /tmp/.X11-unix
          options: [ro, nosuid, nodev, noexec, bind]
`
