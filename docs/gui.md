# GUI apps and sound (WSLg)

Run Linux GUI apps in containers and have their windows open on the Windows
desktop, with sound and microphone, without installing an X server:

```
skrog enable-gui
docker run --rm --device skrog.dev/gui=all alpine:3.22 sh -c \
    "apk add -q gnome-calculator font-dejavu mesa-gles mesa-egl mesa-dri-gallium && gnome-calculator"
```

The calculator opens as an ordinary Windows window with its own taskbar entry.
For a step-by-step walkthrough with sound and compose, see the
[tutorial](tutorial-gui-apps.md).

## How it works

WSL already ships the hard part. **WSLg** runs a Wayland compositor (Weston,
with XWayland for X11 apps) and a PulseAudio server for every WSL2 distro, and
shows their windows on the Windows desktop through RDP. Their sockets appear in
each distro under `/mnt/wslg`, the Skrog engine's distro included, and dockerd
runs in that distro's own mount namespace, so they are one bind mount away from
a container.

`skrog enable-gui` installs a **Container Device Interface (CDI)** spec that
describes those bind mounts and the environment variables apps need, the same
way [`skrog enable-gpu`](gpu.md) describes the GPU. A container asks for it by
device name, and nothing is installed in the engine.

```
Windows desktop  <-- RDP --  WSLg (Weston + PulseAudio, in the WSL VM)
                                  |  /mnt/wslg/runtime-dir/wayland-0
                                  |  /mnt/wslg/PulseServer
                                  v
                     skrog engine distro (dockerd, /etc/cdi/skrog-gui.yaml)
                                  |  --device skrog.dev/gui=all
                                  v
                     container: same socket paths, read-only,
                     WAYLAND_DISPLAY, XDG_RUNTIME_DIR, PULSE_SERVER set
```

## Devices

| `--device` | gives the container | for |
| --- | --- | --- |
| `skrog.dev/gui=all` | Wayland + audio | most apps: GTK 3/4, Qt 5/6, Electron with Wayland, SDL2, browsers |
| `skrog.dev/gui=wayland` | the Wayland socket only | windows without sound |
| `skrog.dev/gui=audio` | the PulseAudio socket only | playback and recording, no windows |
| `skrog.dev/gui=x11` | the X11 socket, `DISPLAY=:0` | apps with no Wayland support |

Compose:

```yaml
services:
  app:
    image: my-gui-app
    devices:
      - skrog.dev/gui=all
```

Dev Containers (`devcontainer.json`):

```json
"runArgs": ["--device", "skrog.dev/gui=all"]
```

### Why X11 is separate

X11 has no isolation between clients: any app connected to the X server can
read every other X window's keystrokes and contents, and on WSLg that includes
the X11 apps of every other distro on the machine. Wayland clients cannot see
each other. So `all` is Wayland and audio only, and X11 is something a
container asks for by name, where the choice shows in the run command or
compose file. Ask for `x11` when an app has no Wayland support, for example
Java AWT/Swing, older Qt or GTK 2, and Electron apps not started with
`--ozone-platform=wayland`.

### Isolation

Each socket is bound into the container **read-only**, and on its own rather
than as WSLg's directory. WSLg's runtime directory is shared by every client in
the session and is world-writable; binding it would let a container replace the
Wayland socket and sit between every other app and the compositor. Connecting
to a socket on a read-only mount works normally, and works as a non-root
container user too.

## Graphics acceleration

**Add `--device skrog.dev/gpu=all` and apps render on the GPU**, whatever its
vendor (Intel, AMD, NVIDIA, Qualcomm), through WSL's D3D12 driver:

```
skrog enable-gpu                 # or, without an NVIDIA GPU: skrog enable-gpu --vendor dxg
docker run --rm --device skrog.dev/gpu=all --device skrog.dev/gui=all ubuntu:24.04 sh -c "apt-get update -qq && apt-get install -y -qq mesa-utils >/dev/null && es2gears_wayland"
```

It needs a glibc image with Mesa 25 or newer (Ubuntu 24.04, Debian 13,
Fedora 42); not Alpine. The details, the two-GPU adapter choice and the video
(VA-API) results are in [Graphics and video on any
GPU](gpu.md#graphics-and-video-on-any-gpu).

Without that device, apps render in software through Mesa's `llvmpipe`, which
is fine for ordinary apps. GTK 4 needs Mesa's GL libraries even then; without
them it aborts with `Couldn't open libGLESv2.so.2`. On Alpine they come from
`mesa-gles mesa-egl mesa-dri-gallium`, and on Debian or Ubuntu from
`libgl1 libegl1 libgles2`.

## Apps that use ALSA

The audio device hands the container WSLg's **PulseAudio** server. Apps that
use PulseAudio (anything built on libpulse, `pactl`, `pacat`, `paplay`, most
desktop apps and browsers) play sound with nothing else to do.

Apps that talk to **ALSA** directly, such as sox's `play`, `aplay`,
`speaker-test`, some SDL and OpenAL builds, emulators and older games, find no
sound card in a container and fail with:

```
ALSA lib confmisc.c:855:(parse_card) cannot find card '0'
```

Fix it in the image by installing the ALSA PulseAudio plugin and making it
ALSA's default device:

| image | install | make it the default |
| --- | --- | --- |
| Alpine | `apk add alsa-plugins-pulse` | nothing else: the package does it |
| Debian, Ubuntu | `apt-get install libasound2-plugins` | `cp /etc/alsa/conf.d/99-pulseaudio-default.conf.example /etc/alsa/conf.d/99-pulseaudio-default.conf` |
| any other | the distribution's ALSA pulse plugin | an `/etc/asound.conf` containing `pcm.!default { type pulse }` and `ctl.!default { type pulse }` |

For example, a Debian image whose ALSA apps play through WSLg:

```dockerfile
FROM debian:13-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends libasound2-plugins alsa-utils \
 && cp /etc/alsa/conf.d/99-pulseaudio-default.conf.example \
       /etc/alsa/conf.d/99-pulseaudio-default.conf \
 && rm -rf /var/lib/apt/lists/*
```

Skrog doesn't put this in the device itself on purpose. An ALSA config that
routes to `pulse` makes every ALSA app fail when the plugin isn't installed,
including apps that would otherwise just run without sound, and it would
override an image's own ALSA setup. Like the Mesa libraries above, the plugin
has to come from the image
([#588](https://github.com/wslkit/skrog/issues/588)).

## Requirements

- Windows 11, or Windows 10 with WSL from the Microsoft Store (the in-box
  Windows 10 WSL has no WSLg). `wsl --version` lists a `WSLg version` when it
  is present.
- GUI apps not turned off: no `guiApplications=false` in
  `%USERPROFILE%\.wslconfig`.

`skrog enable-gui` checks the engine distro for the WSLg sockets before
enabling, and says what to fix if they are missing. `skrog doctor` checks again
whenever GUI access is on.

## Known limits

- **WSLg restarts.** A container keeps the sockets it started with. After
  `wsl --shutdown` (which restarts the engine too) or a WSLg crash, restart
  running GUI containers.
- **Window titles.** Windows groups GUI apps by the WSL distro they came from,
  so container apps appear under the engine distro's name.
- **Clipboard and file drag-and-drop** go through WSLg's RDP channel and work for
  text. Dragging files between Windows and container apps is not supported by
  WSLg.
- **D-Bus.** Apps that want a session bus print warnings without one. Most still
  run; those that need it (some GNOME apps) need `dbus-launch` in the image.
- **Audio cookie warning.** PulseAudio clients may print `Failed to load cookie
  file`. It is harmless: WSLg's server accepts anonymous clients.

## Turning it off

```
skrog enable-gui --off
```

New containers no longer get the device. Containers already running keep their
sockets until they stop.
