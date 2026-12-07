package doctor

import (
	"github.com/wslkit/skrog/internal/gpu"
)

// checkGPU reports on GPU passthrough (#83, #583). The states worth
// distinguishing: not set up at all, set up and working, and the two ways it
// silently breaks — enabled but a spec is gone (a reinstall the engine has not
// re-applied yet), or enabled but the GPU is no longer visible (a driver/WSL
// regression). When the engine is down, doctor reports the config intent but
// cannot verify the distro (probing would boot it, which doctor must not do).
//
// When it works, the result names the devices containers can ask for, and says
// so when the D3D12 library is missing: skrog.dev/gpu then still starts
// containers, but they render in software.
func checkGPU() Check {
	c := Check{Name: "gpu", Title: "GPU passthrough"}
	c.Run = func(f Facts) Result {
		g := f.GPU
		if !g.EngineInstalled {
			return result(c, Skip, "no engine installed")
		}
		v, err := gpu.ParseVendor(g.Vendor)
		if err != nil {
			v = gpu.DefaultVendor
		}

		if !g.ConfigEnabled {
			// Not enabled. If we can see the GPU is present, nudge; otherwise stay quiet.
			if g.Probed && g.Visible {
				r := result(c, Skip, "an NVIDIA GPU is visible but passthrough is off")
				r.Remedy = "run `skrog enable-gpu` to let containers use it " +
					"(`docker run --device nvidia.com/gpu=all ...`)."
				return r
			}
			return result(c, Skip, "GPU passthrough is off")
		}

		// Enabled. Verify against the running engine when we could probe it.
		if !g.Probed {
			r := result(c, OK, "GPU passthrough is enabled (engine down; not verified)")
			r.Detail = []string{"  start the engine and re-run doctor to verify the CDI spec"}
			return r
		}
		switch {
		case g.Visible && g.SpecInstalled:
			r := result(c, OK, "GPU passthrough enabled and the CDI specs are installed")
			if v.HasComputeSpec() {
				r.Detail = append(r.Detail, "  compute:            --device "+v.Kind()+"=all")
			}
			r.Detail = append(r.Detail, "  graphics and video: --device "+gpu.D3D12Ref)
			if !g.D3D12 {
				r.Detail = append(r.Detail,
					"  "+gpu.D3D12Lib+" is not projected, so "+gpu.D3D12Kind+" renders in software;",
					"  a newer Windows GPU driver adds it")
			}
			return r
		case !g.Visible:
			r := result(c, Warn, "GPU passthrough is on but no GPU is visible in the distro")
			r.Detail = []string{"  the Windows GPU driver or WSL may have changed"}
			r.Remedy = "check the Windows GPU driver and run `wsl --update`; " +
				"`skrog enable-gpu --off` if this machine no longer has the GPU."
			return r
		default: // visible but spec missing
			r := result(c, Warn, "GPU passthrough is on but a CDI spec is missing from the engine")
			r.Remedy = "run `skrog restart` (re-installs the specs), or `skrog enable-gpu` again."
			return r
		}
	}
	return c
}
