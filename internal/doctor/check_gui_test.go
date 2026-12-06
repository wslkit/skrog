package doctor

import (
	"errors"
	"testing"

	"github.com/wslkit/skrog/internal/gui"
)

func TestCheckGUI(t *testing.T) {
	up := gui.Sockets{Wayland: true, Audio: true, X11: true}
	on := func(s gui.Sockets, spec bool) GUIStatus {
		return GUIStatus{EngineInstalled: true, ConfigEnabled: true, Probed: true, Sockets: s, SpecInstalled: spec}
	}
	cases := []struct {
		name string
		gui  GUIStatus
		want Status
	}{
		{"no engine", GUIStatus{}, Skip},
		{"off", GUIStatus{EngineInstalled: true}, Skip},
		// Off is quiet even with WSLg up: having it is not a problem.
		{"off, wslg up", GUIStatus{EngineInstalled: true, Probed: true, Sockets: up}, Skip},
		{"on, engine down", GUIStatus{EngineInstalled: true, ConfigEnabled: true}, OK},
		{"on, all good", on(up, true), OK},
		{"on, no x11 only", on(gui.Sockets{Wayland: true, Audio: true}, true), OK},
		{"on, wslg down", on(gui.Sockets{}, true), Warn},
		{"on, spec missing", on(up, false), Warn},
		{"on, no audio", on(gui.Sockets{Wayland: true, X11: true}, true), Warn},
		{"on, probe failed", GUIStatus{EngineInstalled: true, ConfigEnabled: true, Probed: true,
			ProbeErr: errors.New("wsl: exit 1")}, Warn},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := checkGUI().Run(Facts{GUI: tc.gui})
			if r.Status != tc.want {
				t.Errorf("status = %v, want %v (%s)", r.Status, tc.want, r.Summary)
			}
			if r.Status == Warn && r.Remedy == "" && tc.gui.ProbeErr == nil {
				t.Error("a warning with no remedy leaves the user nowhere to go")
			}
		})
	}
}
