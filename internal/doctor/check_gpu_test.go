package doctor

import (
	"strings"
	"testing"
)

func TestCheckGPU(t *testing.T) {
	cases := []struct {
		name string
		gpu  GPUStatus
		want Status
	}{
		{"no engine", GPUStatus{EngineInstalled: false}, Skip},
		{"off, no gpu seen", GPUStatus{EngineInstalled: true, ConfigEnabled: false}, Skip},
		{"off but gpu visible", GPUStatus{EngineInstalled: true, ConfigEnabled: false, Probed: true, Visible: true}, Skip},
		{"on, engine down", GPUStatus{EngineInstalled: true, ConfigEnabled: true, Probed: false}, OK},
		{"on, working", GPUStatus{EngineInstalled: true, ConfigEnabled: true, Probed: true, Visible: true, SpecInstalled: true, D3D12: true}, OK},
		{"on but gpu gone", GPUStatus{EngineInstalled: true, ConfigEnabled: true, Probed: true, Visible: false, SpecInstalled: true}, Warn},
		{"on but spec missing", GPUStatus{EngineInstalled: true, ConfigEnabled: true, Probed: true, Visible: true, SpecInstalled: false}, Warn},
	}
	c := checkGPU()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.Run(Facts{GPU: tc.gpu}).Status; got != tc.want {
				t.Fatalf("status = %v, want %v", got, tc.want)
			}
		})
	}
}

// A working install names the devices a container can ask for (#583): the
// vendor's compute device, when there is one, and always skrog.dev/gpu.
func TestCheckGPUNamesTheDevices(t *testing.T) {
	working := GPUStatus{EngineInstalled: true, ConfigEnabled: true, Probed: true, Visible: true, SpecInstalled: true, D3D12: true}
	for vendor, want := range map[string][]string{
		"":       {"nvidia.com/gpu=all", "skrog.dev/gpu=all"},
		"amd":    {"amd.com/gpu=all", "skrog.dev/gpu=all"},
		"dxg":    {"skrog.dev/gpu=all"},
		"nvidia": {"nvidia.com/gpu=all", "skrog.dev/gpu=all"},
	} {
		g := working
		g.Vendor = vendor
		detail := strings.Join(checkGPU().Run(Facts{GPU: g}).Detail, "\n")
		for _, w := range want {
			if !strings.Contains(detail, w) {
				t.Errorf("vendor %q: detail lacks %s:\n%s", vendor, w, detail)
			}
		}
		if vendor == "dxg" && strings.Contains(detail, "compute") {
			t.Errorf("dxg has no compute device:\n%s", detail)
		}
	}

	g := working
	g.D3D12 = false
	if detail := strings.Join(checkGPU().Run(Facts{GPU: g}).Detail, "\n"); !strings.Contains(detail, "renders in software") {
		t.Errorf("a missing libd3d12.so should be called out:\n%s", detail)
	}
}
