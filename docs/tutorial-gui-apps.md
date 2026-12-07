# Tutorial: run a Linux GUI app in a container

In about five minutes, a Linux desktop app running in a container will open as an
ordinary window on your Windows desktop, and you'll hear sound from a container.
No X server to install, nothing to configure in the engine.

You will:

1. turn on GUI access with `skrog enable-gui`;
2. open a window from a one-line `docker run`;
3. play a sound from a container;
4. package the app as an image and run it with compose.

How it works, the device names and the security model are in
[GUI apps and sound (WSLg)](gui.md). This page is the hands-on part.

## Before you start

- Skrog is installed and the engine is running (`skrog status` shows
  `engine      running`).
  If not, start with [Installing Skrog](install.md).
- WSLg is available. Run `wsl --version` in PowerShell and look for a
  `WSLg version` line. It's there on Windows 11, and on Windows 10 with WSL from
  the Microsoft Store. If it's missing, run `wsl --update`.

## Step 1: turn on GUI access

```powershell
skrog enable-gui
```

```
GUI access enabled. Open a window from a container:
...
```

This checks that WSLg is running in the engine and installs a device
definition the engine reads on every `docker run`. You do this once: the
setting survives restarts and engine upgrades.

If it says `WSLg is not running`, the message lists the three usual causes.
The most common one is `guiApplications=false` in `%USERPROFILE%\.wslconfig`.

## Step 2: open a window

```powershell
docker run --rm --device skrog.dev/gui=all alpine:3.22 sh -c "apk add -q gnome-calculator font-dejavu mesa-gles mesa-egl mesa-dri-gallium && gnome-calculator"
```

After a few seconds of package downloads, **GNOME Calculator opens as a
window on your desktop**, with its own taskbar entry. Click around: it's a
normal window you can move, resize and use. Close it, and the container exits
and removes itself.

What happened:

- `--device skrog.dev/gui=all` is the only Skrog-specific part. It gives the
  container WSLg's display and audio sockets, read-only, and sets
  `WAYLAND_DISPLAY`, `XDG_RUNTIME_DIR` and `PULSE_SERVER`.
- `mesa-gles mesa-egl mesa-dri-gallium` are the OpenGL libraries. GTK 4
  needs them even without a GPU, and renders in software with them. Leave them
  out and the app stops with `Couldn't open libGLESv2.so.2`.

The terminal may show a few warnings about currency rates, a session bus or
`machine-id`. They come from the app finding a minimal container, not from
Skrog, and don't stop it working.

## Step 3: play a sound

```powershell
docker run --rm --device skrog.dev/gui=audio alpine:3.22 sh -c "apk add -q sox pulseaudio-utils && sox -n -t raw -r 44100 -e signed -b 16 -c 2 - synth 1 sine 440 vol 0.3 | pacat --rate=44100 --channels=2 --format=s16le"
```

You should hear a one-second tone (A4, 440 Hz) on your default Windows output
device. `skrog.dev/gui=audio` gives the container sound only, no display.
`pacat` is the PulseAudio player; `sox` just generates the tone.

To check the connection without making a sound:

```powershell
docker run --rm --device skrog.dev/gui=audio alpine:3.22 sh -c "apk add -q pulseaudio-utils && pactl info"
```

Look for `Default Sink: RDPSink`. That's WSLg forwarding sound to Windows.

## Step 4: make it an image and run it with compose

Installing packages on every run gets old. Put the app in an image, and run
it as a normal user rather than root while you're at it. In an empty folder,
create a `Dockerfile`:

```dockerfile
FROM alpine:3.22
RUN apk add --no-cache gnome-calculator font-dejavu mesa-gles mesa-egl mesa-dri-gallium \
 && adduser -D app
USER app
CMD ["gnome-calculator"]
```

and a `compose.yaml` next to it:

```yaml
services:
  calculator:
    build: .
    devices:
      - skrog.dev/gui=all
```

Then:

```powershell
docker compose up --build
```

The calculator opens again, this time in seconds, because the image already
has everything. Stop it by closing the window, or with `Ctrl+C` and then
`docker compose down`.

The `devices:` entry is all compose needs. The same name works in a Dev
Container's `devcontainer.json`:

```json
"runArgs": ["--device", "skrog.dev/gui=all"]
```

## Apps that need X11

Some apps don't speak Wayland, for example Java Swing, older Qt or GTK 2, and
Electron apps unless they're started with `--ozone-platform=wayland`. If a
window never appears and the app complains about `DISPLAY` or "cannot open
display", give it X11 instead:

```powershell
docker run --rm --device skrog.dev/gui=x11 alpine:3.22 sh -c "apk add -q xeyes && xeyes"
```

Two eyes follow your mouse pointer. Ask for X11 only for apps that need it: an
X11 app can read the keystrokes and windows of every other X11 app on the
machine, which is why `skrog.dev/gui=all` never includes it. More in
[Why X11 is separate](gui.md#why-x11-is-separate).

## Render on the GPU

The calculator rendered in software, which is fine for a calculator. For
anything that draws more, such as 3D viewers, CAD, games and map apps, add the
GPU. Any GPU vendor works:

```powershell
skrog enable-gpu                 # on a machine without an NVIDIA GPU: skrog enable-gpu --vendor dxg
docker run --rm --device skrog.dev/gpu=all --device skrog.dev/gui=all ubuntu:24.04 sh -c "apt-get update -qq && apt-get install -y -qq mesa-utils >/dev/null && es2gears_wayland"
```

Spinning gears open in a window, drawn by your GPU. Close the window or press
`Ctrl+C` to stop them. To see which GPU did the drawing, ask Mesa:

```powershell
docker run --rm --device skrog.dev/gpu=all ubuntu:24.04 sh -c "apt-get update -qq && apt-get install -y -qq mesa-utils >/dev/null && eglinfo -B -p surfaceless | grep -m1 'OpenGL core profile renderer'"
```

`D3D12 (...)` with your GPU's name means the GPU; `llvmpipe` means software.

Two things differ from the calculator: the image is **Ubuntu**, not Alpine,
because Alpine's Mesa has no D3D12 driver, and the extra device is
`skrog.dev/gpu=all`. In compose, list both under `devices:`. The details are
in [Graphics and video on any GPU](gpu.md#graphics-and-video-on-any-gpu).

## If something doesn't work

| What you see | What to do |
| --- | --- |
| `unresolvable CDI devices skrog.dev/gui=all` | GUI access is off. Run `skrog enable-gui`. |
| `WSLg is not running` from `skrog enable-gui` | Follow the causes it lists, then `wsl --shutdown` and `skrog start`. |
| The container starts but no window appears | Run `skrog doctor` and look at the `WSLg GUI passthrough` line. Try `skrog.dev/gui=x11` for X11-only apps. |
| No sound, and `cannot find card '0'` | The app uses ALSA, not PulseAudio. Install the ALSA PulseAudio plugin in the image: see [Apps that use ALSA](gui.md#apps-that-use-alsa). |
| `Couldn't open libGLESv2.so.2` | Add the Mesa packages from step 2 to the image (`libgl1 libegl1 libgles2` on Debian or Ubuntu). |
| Windows worked earlier, now a running container lost its display | WSLg restarted, for example after `wsl --shutdown`. Restart the container. |
| `unresolvable CDI devices skrog.dev/gpu=all` | GPU access is off. Run `skrog enable-gpu` (or `skrog enable-gpu --vendor dxg` without an NVIDIA GPU). |
| The renderer says `llvmpipe`, not `D3D12` | The container lacks `--device skrog.dev/gpu=all`, or the image's Mesa is older than 25. |
| `failed to create dri2 screen` | A musl (Alpine) image with `skrog.dev/gpu`. Use a glibc image, or drop the GPU device. |

## Turn it off

```powershell
skrog enable-gui --off
```

New containers can no longer ask for `skrog.dev/gui`. Containers already
running keep their window until they stop.

## Next

- [GUI apps and sound (WSLg)](gui.md): devices, isolation and known limits.
- [GPU access](gpu.md): hardware rendering and video on any GPU, and CUDA.
- [Dev Containers](devcontainers.md): run your editor's dev container with
  `skrog.dev/gui=all` and debug GUI apps inside it.
