# GPU access

One command, two kinds of GPU access:

| Device | What it's for | Which GPUs |
| --- | --- | --- |
| `nvidia.com/gpu=all` | **compute**: CUDA, Ollama, vLLM, PyTorch, `nvidia-smi` | NVIDIA (AMD's `amd.com/gpu` is [experimental](#amd-experimental)) |
| `skrog.dev/gpu=all` | **graphics and video**: hardware OpenGL for GUI apps, VA-API video | **any GPU** with a WSL driver: Intel, AMD, NVIDIA, Qualcomm |

```
skrog enable-gpu                 # NVIDIA machine: both devices
skrog enable-gpu --vendor dxg    # any other GPU: skrog.dev/gpu only
```

```
docker run --rm --device nvidia.com/gpu=all nvidia/cuda:12.4.1-base-ubuntu22.04 nvidia-smi
docker run --rm --device skrog.dev/gpu=all --device skrog.dev/gui=all <glibc image with Mesa> es2gears_wayland
```

The second line is what [Graphics and video on any GPU](#graphics-and-video-on-any-gpu)
is about: GUI apps in containers render on the GPU instead of in software, on
whatever GPU the machine has. Docker Desktop's GPU support on Windows covers
NVIDIA compute only.

WSL2 already does the hard part: the Windows GPU driver projects its Linux
libraries into every WSL2 distro at `/usr/lib/wsl/lib` and exposes the GPU at
`/dev/dxg`. `skrog enable-gpu` installs **Container Device Interface (CDI)**
specs so the engine injects those into containers. dockerd supports CDI natively
(on by default since Docker 28.3.0), so nothing else is configured.

## Requirements

- For `nvidia.com/gpu`: an **NVIDIA** GPU with a recent, WSL-capable Windows
  driver (`nvidia-smi` works in a WSL distro).
- For `skrog.dev/gpu`: any GPU whose Windows driver supports WSL, which is
  every current Intel, AMD, NVIDIA and Qualcomm driver. See
  [what it needs in the image](#what-the-image-needs).
- WSL up to date (`wsl --update`) and the Skrog engine installed.

`skrog enable-gpu` checks that the distro actually sees the GPU (`/dev/dxg` and
the vendor's library: `libcuda.so.1`, or `libd3d12.so` for `--vendor dxg`)
before enabling, and tells you which of driver/WSL/GPU is missing if not.

## CUDA: the invocation

Use the CDI device form:

```
docker run --rm --device nvidia.com/gpu=all <image> <cmd>
```

Compose:

```yaml
services:
  app:
    image: nvidia/cuda:12.4.1-base-ubuntu22.04
    deploy:
      resources:
        reservations:
          devices:
            - driver: cdi
              device_ids: ["nvidia.com/gpu=all"]
```

### `--gpus all` too — on rootfs 29.7.2-4 and later

`docker run --gpus all` (and VS Code Dev Containers' `"hostRequirements":
{"gpu": true}`, which passes `--gpus all`) also reaches the GPU, with one
condition: the engine must find an `nvidia-cdi-hook` binary **when dockerd
starts** — that is what makes moby register its NVIDIA GPU driver and route
`--gpus` to the CDI spec instead of the legacy runtime hook. Rootfs 29.7.2-4
and later ship it; `skrog enable-gpu` tells you which spelling your rootfs
supports. On an older rootfs `--gpus all` fails to find a CDI spec —
use `--device nvidia.com/gpu=all`, which works everywhere.

Two honest notes about that binary. It is the one glibc program in the
otherwise-musl rootfs (NVIDIA's `go-nvml` does not build on musl), built as a
static binary from the pinned toolkit tag; and it is **never executed** for GPU
injection — the spec is hookless — it only has to exist. `--gpus device=0` also
works: the spec names the single WSL GPU both `all` and `0`.

## Why this works on the musl engine

The Skrog engine is Alpine (musl libc). The usual NVIDIA container stack targets
glibc — `libnvidia-container` does not build for musl, and the standard WSL CDI
spec runs an `ldconfig` hook that also breaks inside musl. Skrog's spec is
**hookless**: it rbind-mounts `/usr/lib/wsl` into the container and sets
`LD_LIBRARY_PATH=/usr/lib/wsl/lib` — which both glibc and musl containers honor —
so the driver libraries are found with no hook, no `libnvidia-container`, and no
binary to build for Alpine.

Prefer **glibc** CUDA base images (`nvidia/cuda`, `ubuntu`); they are the
best-tested path. musl (Alpine) containers can find the libraries too via
`LD_LIBRARY_PATH`, but CUDA userspace on musl is its own adventure.

## Graphics and video on any GPU

`skrog.dev/gpu=all` gives a container hardware **OpenGL** and **VA-API video**
through WSL's D3D12 driver, on any GPU vendor. Its main use is GUI apps: with
[`skrog enable-gui`](gui.md) alone, apps render in software through Mesa's
`llvmpipe`; add this device and they render on the GPU.

```
docker run --rm --device skrog.dev/gpu=all ubuntu:24.04 sh -c "apt-get update -qq && apt-get install -y -qq mesa-utils >/dev/null && eglinfo -B -p surfaceless | grep -m1 'OpenGL core profile renderer'"
```

```
OpenGL core profile renderer: D3D12 (Intel(R) Iris(R) Xe Graphics)
```

`D3D12 (<your GPU>)` means the GPU is rendering. `llvmpipe` means software.

With a window, together with the GUI device:

```
docker run --rm --device skrog.dev/gpu=all --device skrog.dev/gui=all ubuntu:24.04 sh -c "apt-get update -qq && apt-get install -y -qq mesa-utils >/dev/null && es2gears_wayland"
```

Compose and Dev Containers take the device by name, like the GUI one:

```yaml
services:
  app:
    image: my-gui-app
    devices:
      - skrog.dev/gpu=all
      - skrog.dev/gui=all
```

```json
"runArgs": ["--device", "skrog.dev/gpu=all", "--device", "skrog.dev/gui=all"]
```

### How it works

Mesa ships a `d3d12` Gallium driver that turns OpenGL into Direct3D 12 calls,
and a `d3d12` VA-API driver for video. Both run on the `libd3d12.so` that the
Windows driver projects into `/usr/lib/wsl/lib`, and the vendor's own D3D12
driver does the rest on the Windows side. That's why one device works for
every GPU vendor.

The device gives the container `/dev/dxg`, `/usr/lib/wsl` read-only, and
`/dev/dri/renderD128` (a placeholder node VA-API needs to open; the work still
goes through `/dev/dxg`). It also sets three variables:

| Variable | Why |
| --- | --- |
| `GALLIUM_DRIVER=d3d12` | Mesa does **not** pick d3d12 on its own inside a container. Without this, every app renders on `llvmpipe` with the GPU right there. This is the usual cause of "my container GPU falls back to llvmpipe" reports |
| `LIBVA_DRIVER_NAME=d3d12` | loads Mesa's d3d12 video driver by name. Ubuntu 24.04's libva also finds it without the variable; naming it means the choice does not rest on that |
| `LD_LIBRARY_PATH=/usr/lib/wsl/lib` | finds `libd3d12.so` and `libdxcore.so`, as in the vendor specs |

### What the image needs

- **glibc** and **Mesa 25 or newer** with the d3d12 driver. Tested: Ubuntu
  24.04 (Mesa 25.2), Debian 13 (25.0), Fedora 42 (25.1). Install the distro's
  Mesa packages (`mesa-utils`/`libgl1`/`libegl1` on Debian and Ubuntu,
  `mesa-dri-drivers` on Fedora).
- **Not Alpine or other musl images.** Alpine's Mesa has no d3d12 driver, and
  the projected Windows libraries are glibc anyway. With `GALLIUM_DRIVER=d3d12`
  set, EGL fails outright (`failed to create dri2 screen`), so don't give musl
  images this device; they keep rendering in software with `skrog.dev/gui`
  alone. This is also why the variable lives in its own device rather than in
  `nvidia.com/gpu`: there it would break musl GUI apps that ask for CUDA.

### Choosing the GPU on a two-GPU laptop

Mesa picks an adapter. Choose one per container by name, any substring of the
adapter's name:

```
docker run --rm --device skrog.dev/gpu=all -e MESA_D3D12_DEFAULT_ADAPTER_NAME=NVIDIA ...
docker run --rm --device skrog.dev/gpu=all -e MESA_D3D12_DEFAULT_ADAPTER_NAME=Intel ...
```

### Video (VA-API): experimental

The device sets up VA-API, so `vainfo` and `ffmpeg -hwaccel vaapi
-vaapi_device /dev/dri/renderD128` find the GPU. Ubuntu 24.04 and Debian 13
list H.264 and HEVC decode and encode. Fedora 42's Mesa lists AV1 decode only,
because Fedora builds Mesa without H.264 and HEVC.

What works depends on the GPU's D3D12 video driver. Tested with ffmpeg on
Ubuntu 24.04 and Debian 13, the same result on both:

| | Intel Iris Xe | NVIDIA RTX A1000 |
| --- | --- | --- |
| decode to VA surfaces (`-hwaccel_output_format vaapi`) | ✅ | ✅ |
| decode to system memory (`-hwaccel vaapi`) | ❌ crashes | ✅ |
| encode (`h264_vaapi`) | ❌ hangs | ✅ |
| full hardware transcode | ❌ hangs | ✅ |

The Intel hangs block in the kernel and ignore SIGTERM. `docker stop` still
works, because it falls back to SIGKILL after its grace period. On a laptop
with both GPUs, `-e MESA_D3D12_DEFAULT_ADAPTER_NAME=NVIDIA` picks the working
one. These limits are Mesa's and the GPU drivers', not Skrog's; if your GPU
behaves differently, say so on [#583].

### Not included

- **OpenCL.** Mesa's OpenCL (rusticl) has no d3d12 backend, so it lists no
  devices. Microsoft's OpenCLOn12 does the job, but no distro packages it.
- **Vulkan.** Mesa's Vulkan-on-D3D12 driver (`dzn`) is not part of what was
  tested here.
- **CUDA and ROCm.** That's what `nvidia.com/gpu` and `amd.com/gpu` are for.
  A container can ask for both devices at once.

[#583]: https://github.com/wslkit/skrog/issues/583

## Persistence and turning it off

The setting persists: the CDI specs are re-applied on every engine start, so a
reinstall keeps GPU access. dockerd reads CDI specs dynamically, so
`skrog enable-gpu` takes effect on the next `docker run` — no restart.

```
skrog enable-gpu --off      # remove the specs, both devices
skrog doctor                # reports GPU visible / enabled / specs installed, and the devices to use
```

## AMD (experimental)

**Untested on real hardware.** This is written from AMD's ROCm-on-WSL
documentation, not from a machine anyone has run it on ([#185]). It is opt-in
by name so nothing claims to work until somebody with a Radeon reports back.
If you try it, please say so on that issue either way.

```
skrog enable-gpu --vendor amd
docker run --rm --device amd.com/gpu=all rocm/rocm-terminal rocm-smi
```

### Why it plausibly works

The mechanism is not NVIDIA-specific. `/dev/dxg` is Microsoft's **DXCore**
interface, not CUDA, and AMD's ROCm reaches the GPU through it the same way:
"ROCDXG communicates with the Windows GPU driver through Microsoft's DXCore
interface (/dev/dxg)". The Windows driver projects `libdxcore.so` into the
same `/usr/lib/wsl/lib`. So the AMD CDI spec is the NVIDIA one with a
different `kind` and without the `nvidia-smi` bind, and it does by CDI exactly
what AMD's own documentation tells you to pass to `docker run` by hand.

The ROCm userspace (`librocdxg.so`, `/opt/rocm`) comes from the **image**, not
the host — AMD states ROCDXG needs no Radeon Software for Linux packages in
the distro. That is also why the musl engine is irrelevant here: nothing is
installed into it either way.

### What you need

| | |
| --- | --- |
| Windows driver | **AMD Software: Adrenalin Edition 26.2.2 for WSL2** or newer |
| Hardware | the discrete Radeon lineup, plus Ryzen **Strix** / **Strix Halo** APUs |
| Container image | a **ROCm** image. ROCm supports Ubuntu 24.04/22.04 — glibc, so a musl image will not work whatever the spec mounts |

### Limits, all AMD's rather than Skrog's

- **multi-GPU** is not supported under WSL
- **MIGraphX** is not supported under WSL
- the ROCm build of **JAX** is "not currently enabled or validated" under WSL
- `docker run --gpus all` does **not** route here — that path is
  NVIDIA-specific inside moby. Use `--device amd.com/gpu=all`.

### Why you have to name the vendor

`enable-gpu` cannot detect AMD on its own. For NVIDIA the probe is
`libcuda.so.1`, which only the NVIDIA driver projects. AMD's equivalent is
`libdxcore.so` — and DXCore is vendor-neutral, present on NVIDIA machines too,
with no AMD-specific marker documented in that directory. So `--vendor amd`
takes you at your word: it verifies a WSL GPU projection exists, and trusts
you about whose it is. Guessing would be worse — a silent false positive on an
NVIDIA machine.

Switching vendors removes the other spec, so you never end up with two kinds
installed. `skrog enable-gpu --off` removes both.

[#185]: https://github.com/wslkit/skrog/issues/185
