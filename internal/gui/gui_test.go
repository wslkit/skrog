package gui

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type mount struct {
	HostPath      string   `yaml:"hostPath"`
	ContainerPath string   `yaml:"containerPath"`
	Options       []string `yaml:"options"`
}

type cdiFile struct {
	CDIVersion string `yaml:"cdiVersion"`
	Kind       string `yaml:"kind"`
	Devices    []struct {
		Name           string `yaml:"name"`
		ContainerEdits struct {
			Env    []string `yaml:"env"`
			Mounts []mount  `yaml:"mounts"`
			Hooks  []any    `yaml:"hooks"`
		} `yaml:"containerEdits"`
	} `yaml:"devices"`
	ContainerEdits *struct{} `yaml:"containerEdits"`
}

func parse(t *testing.T) cdiFile {
	t.Helper()
	var f cdiFile
	if err := yaml.Unmarshal(Spec(), &f); err != nil {
		t.Fatalf("CDI spec is not valid YAML: %v", err)
	}
	return f
}

// TestSpecIsWellFormed guards the embedded spec: dockerd rejects a malformed
// CDI file as a whole, so a typo here breaks every GUI container silently.
func TestSpecIsWellFormed(t *testing.T) {
	f := parse(t)
	if f.CDIVersion == "" {
		t.Error("cdiVersion is required")
	}
	if f.Kind != Kind {
		t.Errorf("kind = %q, want %q", f.Kind, Kind)
	}
	// Edits at spec level would apply to every device, x11 included in "all"
	// and vice versa; each device must carry exactly its own.
	if f.ContainerEdits != nil {
		t.Error("spec-level containerEdits must stay empty: every edit belongs to a device")
	}

	var names []string
	for _, d := range f.Devices {
		names = append(names, d.Name)
		e := d.ContainerEdits
		// CDI rejects a device with no edits, and with it the whole file.
		if len(e.Mounts) == 0 {
			t.Errorf("device %q has no mounts", d.Name)
		}
		if len(e.Hooks) != 0 {
			t.Errorf("device %q has hooks; the spec is hookless like the GPU one", d.Name)
		}
		seen := map[string]bool{}
		for _, m := range e.Mounts {
			if seen[m.ContainerPath] {
				t.Errorf("device %q mounts %s twice", d.Name, m.ContainerPath)
			}
			seen[m.ContainerPath] = true
			// Read-only is the isolation argument in the package doc: a
			// writable bind would let one container replace a socket every
			// other client connects to.
			for _, want := range []string{"ro", "bind", "nosuid", "nodev"} {
				if !slices.Contains(m.Options, want) {
					t.Errorf("device %q mount %s lacks %q (options %v)", d.Name, m.HostPath, want, m.Options)
				}
			}
			if !strings.HasPrefix(m.HostPath, "/mnt/wslg/") {
				t.Errorf("device %q mounts %s, outside WSLg's tree", d.Name, m.HostPath)
			}
		}
	}
	want := Devices()
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("devices = %v, want %v", names, want)
	}
}

// TestAllExcludesX11 pins the security decision in the package doc: X11 has
// no isolation between clients, so it is never granted by "all".
func TestAllExcludesX11(t *testing.T) {
	for _, d := range parse(t).Devices {
		if d.Name != DeviceAll {
			continue
		}
		for _, m := range d.ContainerEdits.Mounts {
			if strings.Contains(m.HostPath, "X11") {
				t.Errorf(`"all" mounts %s; X11 must be requested by name`, m.HostPath)
			}
		}
		for _, e := range d.ContainerEdits.Env {
			if strings.HasPrefix(e, "DISPLAY=") {
				t.Errorf(`"all" sets %s; X11 must be requested by name`, e)
			}
		}
		return
	}
	t.Fatal(`no "all" device`)
}

// TestAllIsWaylandPlusAudio keeps "all" from drifting away from its parts.
func TestAllIsWaylandPlusAudio(t *testing.T) {
	edits := map[string][]string{}
	for _, d := range parse(t).Devices {
		var s []string
		s = append(s, d.ContainerEdits.Env...)
		for _, m := range d.ContainerEdits.Mounts {
			s = append(s, m.HostPath+"->"+m.ContainerPath)
		}
		slices.Sort(s)
		edits[d.Name] = s
	}
	union := append(slices.Clone(edits[DeviceWayland]), edits[DeviceAudio]...)
	slices.Sort(union)
	if !slices.Equal(edits[DeviceAll], union) {
		t.Errorf("all = %v\nwayland+audio = %v", edits[DeviceAll], union)
	}
}

func TestParseProbe(t *testing.T) {
	for _, tc := range []struct {
		out  string
		want Sockets
	}{
		{"wayland yes\naudio yes\nx11 yes\n", Sockets{true, true, true}},
		{"wayland no\naudio yes\nx11 no\n", Sockets{Audio: true}},
		{"", Sockets{}},
		// Noise from the distro's shell must not read as a socket.
		{"wsl: something yes\nwayland yes please\nx11  yes\n", Sockets{X11: true}},
	} {
		if got := ParseProbe(tc.out); got != tc.want {
			t.Errorf("ParseProbe(%q) = %+v, want %+v", tc.out, got, tc.want)
		}
	}
}

func TestProbeScriptNamesEverySocket(t *testing.T) {
	s := ProbeScript()
	for _, p := range []string{WaylandSocket, PulseSocket, X11Socket} {
		if !strings.Contains(s, p) {
			t.Errorf("probe script does not check %s", p)
		}
	}
}
