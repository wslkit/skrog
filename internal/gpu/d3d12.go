package gpu

// # The vendor-neutral D3D12 device (#583)
//
// The vendor specs (nvidia.com/gpu, amd.com/gpu) are for compute: CUDA and
// ROCm bring their own userspace and talk to /dev/dxg directly. Graphics and
// video go a different way. Mesa ships a "d3d12" Gallium driver that turns
// OpenGL into Direct3D 12 calls, and a d3d12 VA-API driver for video. Both run
// on the libd3d12.so the Windows driver projects into /usr/lib/wsl/lib. The
// path is the same for every GPU vendor, because the vendor's own D3D12 driver
// sits on the Windows side.
//
// What a container needs for that is /dev/dxg, the /usr/lib/wsl tree, and one
// thing the spike found the hard way: GALLIUM_DRIVER=d3d12. Mesa does not pick
// d3d12 on its own inside a container, so without the variable every image
// renders on llvmpipe with the GPU sitting right there.
//
// The variable is also why this is a device of its own and not part of the
// vendor specs. musl images (Alpine) have no d3d12 Gallium driver, and the
// projected Windows libraries are glibc in any case. Without the variable such
// an image renders in software; with it, EGL fails outright ("failed to create
// dri2 screen"). Putting it in nvidia.com/gpu would break every musl GUI app
// that asks for CUDA. So a container opts in by name:
//
//	docker run --device skrog.dev/gpu=all ...
//
// # /dev/dri
//
// Under WSL, /dev/dri/card0 and renderD128 belong to "faux_driver", a
// placeholder with no hardware behind it. OpenGL does not need them. VA-API
// does: libva wants a DRM node to open before the d3d12 driver routes the
// actual work through /dev/dxg. So the spec carries renderD128 when the engine
// distro has one. Older WSL kernels do not, and a CDI device that names a
// missing node makes every container that asks for it fail to start, so the
// line is dropped when the node is absent (see D3D12WriteFixup).
//
// # What works (spike results, #583)
//
// OpenGL on glibc images with Mesa 25.x: Ubuntu 24.04, Debian 13, Fedora 42,
// on Intel and NVIDIA. VA-API decode and encode on NVIDIA; on Intel only
// decode into VA surfaces works, and encode can hang inside the kernel until
// SIGKILL. No OpenCL: Mesa's rusticl has no d3d12 backend. Those limits are
// Mesa's and the GPU drivers', and docs/gpu.md lists them.

// D3D12Kind is the CDI kind of the vendor-neutral device.
const D3D12Kind = "skrog.dev/gpu"

// D3D12SpecPath is where the vendor-neutral spec lives in the engine distro,
// beside the vendor specs and the GUI spec in /etc/cdi.
const D3D12SpecPath = "/etc/cdi/skrog-gpu.yaml"

// D3D12Lib is the library the D3D12 path runs on. The Windows driver projects
// it for every vendor that has a WSL-capable driver.
const D3D12Lib = WSLLibDir + "/libd3d12.so"

// RenderNode is the DRM node VA-API opens. Under WSL it is a placeholder
// (faux_driver); the work goes through /dev/dxg.
const RenderNode = "/dev/dri/renderD128"

// D3D12Ref is the --device value a container asks for.
const D3D12Ref = D3D12Kind + "=all"

// D3D12Spec returns the vendor-neutral CDI spec. It always lists RenderNode;
// D3D12WriteFixup removes that line in the distro when the node is missing.
func D3D12Spec() []byte { return []byte(d3d12Spec) }

// D3D12WriteFixup is a POSIX sh command to run in the distro after the spec
// has been written to path: it drops the render node from the spec when the
// distro has none. Done in the same exec as the write, so it costs the engine
// start nothing (#398).
func D3D12WriteFixup(path string) string {
	return "{ [ -c " + RenderNode + " ] || sed -i '\\#" + RenderNode + "#d' " + path + "; }"
}

// d3d12Spec. Each edit:
//   - /dev/dxg: the GPU, as in the vendor specs.
//   - /dev/dri/renderD128: the placeholder DRM node libva opens. Its line must
//     stay a single line; D3D12WriteFixup deletes it by matching the path.
//   - rbind /usr/lib/wsl read-only, LD_LIBRARY_PATH: libd3d12.so and
//     libdxcore.so, the same way the vendor specs find their libraries.
//   - GALLIUM_DRIVER=d3d12: Mesa's OpenGL uses the GPU instead of llvmpipe.
//   - LIBVA_DRIVER_NAME=d3d12: libva loads Mesa's d3d12 video driver by name.
//     Ubuntu 24.04's libva finds it without the variable too; naming it keeps
//     the choice from resting on libva's own driver lookup.
//
// MESA_D3D12_DEFAULT_ADAPTER_NAME is deliberately not set. On a machine with
// two GPUs Mesa picks one, and the user overrides it per container with -e.
const d3d12Spec = `cdiVersion: "0.5.0"
kind: "skrog.dev/gpu"
devices:
  - name: all
    containerEdits:
      deviceNodes:
        - path: /dev/dxg
        - path: /dev/dri/renderD128
containerEdits:
  env:
    - LD_LIBRARY_PATH=/usr/lib/wsl/lib
    - GALLIUM_DRIVER=d3d12
    - LIBVA_DRIVER_NAME=d3d12
  mounts:
    - hostPath: /usr/lib/wsl
      containerPath: /usr/lib/wsl
      options: [ro, nosuid, nodev, rbind]
`
