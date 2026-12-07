package provision

import (
	"slices"
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/gpu"
)

// The D3D12 spec (#583) rides along with every vendor, so it must never be
// removed while GPU access is on, and must go with the rest when it is off.
func TestStaleGPUSpecs(t *testing.T) {
	for _, c := range []struct {
		name    string
		opts    Options
		removed []string
	}{
		{"off removes everything", Options{GPUEnabled: false},
			[]string{"/etc/cdi/nvidia.yaml", "/etc/cdi/amd.yaml", gpu.D3D12SpecPath}},
		{"nvidia keeps its own and d3d12", Options{GPUEnabled: true, GPUVendor: "nvidia"},
			[]string{"/etc/cdi/amd.yaml"}},
		{"default vendor is nvidia", Options{GPUEnabled: true},
			[]string{"/etc/cdi/amd.yaml"}},
		{"amd keeps its own and d3d12", Options{GPUEnabled: true, GPUVendor: "amd"},
			[]string{"/etc/cdi/nvidia.yaml"}},
		{"dxg keeps only d3d12", Options{GPUEnabled: true, GPUVendor: "dxg"},
			[]string{"/etc/cdi/nvidia.yaml", "/etc/cdi/amd.yaml"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := staleGPUSpecs(c.opts)
			slices.Sort(got)
			want := slices.Clone(c.removed)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("stale = %v, want %v", got, want)
			}
		})
	}
}

// The render-node fixup runs in the same exec as the write: a missing
// /dev/dri/renderD128 must not leave a spec that fails every container.
func TestD3D12WriteFixupTargetsTheSpec(t *testing.T) {
	f := gpu.D3D12WriteFixup(gpu.D3D12SpecPath)
	for _, want := range []string{"[ -c " + gpu.RenderNode + " ]", "sed -i", gpu.D3D12SpecPath} {
		if !strings.Contains(f, want) {
			t.Errorf("fixup %q lacks %q", f, want)
		}
	}
}
