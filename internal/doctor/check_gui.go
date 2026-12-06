package doctor

import (
	"strings"

	"github.com/wslkit/skrog/internal/gui"
)

// GUIStatus describes WSLg passthrough (#582): whether it is turned on, and —
// only when it is on and the engine is already running, so doctor never boots
// it (#82) — which WSLg sockets the distro has and whether the spec is there.
type GUIStatus struct {
	EngineInstalled bool `json:"engineInstalled"`
	// ConfigEnabled is the `gui` setting (`skrog enable-gui`).
	ConfigEnabled bool `json:"configEnabled"`
	// Probed is true when the running engine was asked; false means the
	// fields below are not authoritative.
	Probed        bool        `json:"probed"`
	Sockets       gui.Sockets `json:"sockets"`
	SpecInstalled bool        `json:"specInstalled"`
	// ProbeErr is a failure to ask, as distinct from asking and finding
	// nothing. Not serialized: it is for the check's message.
	ProbeErr error `json:"-"`
}

// checkGUI reports on WSLg passthrough. It is quiet unless GUI is on: nothing
// on a machine is wrong because it has WSLg and does not hand it to
// containers. When it is on, the ways it breaks without saying so are WSLg
// not running (every GUI container then fails at create with a bind-mount
// error naming a socket path) and the spec gone missing.
func checkGUI() Check {
	c := Check{Name: "gui", Title: "WSLg GUI passthrough"}
	c.Run = func(f Facts) Result {
		g := f.GUI
		if !g.EngineInstalled {
			return result(c, Skip, "no engine installed")
		}
		if !g.ConfigEnabled {
			return result(c, Skip, "GUI passthrough is off")
		}
		if !g.Probed {
			r := result(c, OK, "GUI passthrough is enabled (engine down; not verified)")
			r.Detail = []string{"  start the engine and re-run doctor to verify WSLg"}
			return r
		}
		if g.ProbeErr != nil {
			r := result(c, Warn, "GUI passthrough is on but the engine distro could not be checked")
			r.Detail = []string{"  " + g.ProbeErr.Error()}
			return r
		}
		s := g.Sockets
		if !s.Wayland && !s.Audio {
			r := result(c, Warn, "GUI passthrough is on but WSLg is not running in the engine distro")
			r.Detail = []string{"  containers asking for skrog.dev/gui will fail to start"}
			r.Remedy = "check guiApplications in %USERPROFILE%\\.wslconfig, run `wsl --update`, " +
				"then `wsl --shutdown` and `skrog start`."
			return r
		}
		if !g.SpecInstalled {
			r := result(c, Warn, "GUI passthrough is on but the CDI spec is missing from the engine")
			r.Remedy = "run `skrog restart` (re-installs the spec), or `skrog enable-gui` again."
			return r
		}
		var missing []string
		if !s.Wayland {
			missing = append(missing, "Wayland (gui=wayland, gui=all)")
		}
		if !s.Audio {
			missing = append(missing, "audio (gui=audio, gui=all)")
		}
		if len(missing) > 0 {
			r := result(c, Warn, "WSLg is only partly running: no "+strings.Join(missing, ", no "))
			r.Remedy = "see /mnt/wslg/stderr.log in any distro, then `wsl --shutdown` and `skrog start`."
			return r
		}
		// X11 missing on its own is not a warning: "all" does not use it, and
		// WSLg starts XWayland on demand on some versions.
		return result(c, OK, "GUI passthrough enabled and WSLg is running")
	}
	return c
}
