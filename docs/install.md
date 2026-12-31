# Installing Skrog

Installing Skrog is three separate steps, and knowing they are separate saves
the most common confusion — "I installed it and `docker` says command not
found":

| | what it gives you |
|---|---|
| 1. **Get `skrog.exe`** | the command-line tool, on your PATH. Nothing is provisioned |
| 2. **`skrog install`** | the Docker **engine**, and a bridge serving it on a Windows named pipe |
| 3. **`skrog cli install`** | the **`docker` command** itself — *only if you do not already have one* |

Step 3 is not automatic, and that is deliberate: most people arrive with Docker
Desktop's `docker.exe` already on PATH and would not want a second one. On a
clean machine you do need it, and `skrog install` now says so when it finishes.

## Requirements

- **Windows 11**, or **Windows 10 22H2** (build 19045) — both tested.
- **x64 or ARM64.** Both are native end to end, engine included — see
  [Windows on ARM](#windows-on-arm) below.
- **WSL 2.x**, from the Microsoft Store or the MSI. `wsl --version` should
  print something; if it errors, run `wsl --update`.
- Virtualization enabled in firmware.

### Choosing wsl.exe

Skrog looks for `wsl.exe` in absolute directories on PATH, in order. A second
copy in the supervisor's working directory does not take precedence.

To pin a particular launcher, set `SKROG_WSL_EXE` to the absolute path of an
existing `wsl.exe` before starting Skrog. For example, in PowerShell:

```powershell
$env:SKROG_WSL_EXE = "$env:SystemRoot\System32\wsl.exe"
```

A relative path or a path to a missing file reports an error. Unset the variable
to return to automatic selection. A running supervisor keeps its original
environment. For logon startup, set the variable in your Windows user
environment and sign out and back in.

### Windows on ARM

**Supported since `rootfs-v29.8.1-2`** ([#388](https://github.com/wslkit/skrog/issues/388)).
`skrog.exe` has an arm64 build, and so does the engine. `skrog install` picks
the rootfs for your architecture automatically — there is no flag.

The arm64 engine is compiled from the same pinned upstream sources as amd64,
natively on an arm64 runner rather than under emulation, and CI boots it and
checks it against Docker's aarch64 reference bundle on every change.

> **One honest caveat.** The arm64 rootfs has never been run inside a WSL2
> utility VM on Windows on ARM. There is no maintainer hardware, and GitHub's
> hosted arm64 Windows runners expose no nested virtualization, so WSL2 cannot
> start on them at all — the engine is boot-tested in a container on arm64
> Linux instead, which exercises dockerd but not WSL2's side of it.
>
> If you are running this on a Snapdragon or Surface machine, you are the
> first real test. Please report what happens either way:
> [#458](https://github.com/wslkit/skrog/issues/458).

The docker **CLI** works too. Upstream publishes no Windows arm64
`docker.exe`, so Skrog builds it from `docker/cli` source — reproducibly, and
`skrog cli install` places it like any other tool. compose, buildx and the
credential helper are upstream's own arm64 releases.
[docs/docker-cli.md](docker-cli.md) explains which binary comes from where and
why only one of them is ours ([#450](https://github.com/wslkit/skrog/issues/450)).

Nothing else. Skrog does not need Docker Desktop, and coexists with it if you
keep it.

## Step 1 — get `skrog.exe`

### The one-liner

```powershell
irm https://wslkit.github.io/skrog/install.ps1 | iex
```

It resolves the newest release, downloads the zip for your architecture,
**verifies it against the release's `SHA256SUMS`**, unpacks it to
`%LOCALAPPDATA%\Programs\skrog`, and adds that to your user PATH (no
elevation). It provisions nothing — that is step 2.

Options come from the environment, because `irm | iex` cannot take arguments:

```powershell
$env:SKROG_VERSION = '0.16.4'           # default: newest release
$env:SKROG_DIR     = 'C:\tools\skrog'   # default: %LOCALAPPDATA%\Programs\skrog
$env:SKROG_NO_PATH = '1'                # do not touch PATH
```

[Read the script first](https://github.com/wslkit/skrog/blob/main/scripts/install.ps1)
if you would rather not pipe a URL into your shell. It does nothing the manual
steps below do not.

It installs the newest **stable** release. `skrog upgrade --check` deliberately
counts pre-releases too, so it can tell you a preview exists on a machine this
script put on the stable build — first contact should be stable, an explicit
"what is new?" should be complete.

### Or with winget

```powershell
winget install wslkit.skrog
```

It installs per-user with no elevation, and puts a `skrog` alias in
`%LOCALAPPDATA%\Microsoft\WinGet\Links`. Open a new shell afterwards — winget
adds that folder to PATH, and a shell that was already open does not see it.
Then `winget upgrade wslkit.skrog` keeps it current.

A new release reaches winget only after its manifest passes review in
[microsoft/winget-pkgs](https://github.com/microsoft/winget-pkgs), so winget
can trail the [latest release](https://github.com/wslkit/skrog/releases) by
days. `winget show wslkit.skrog` says which version it has.

### Or with scoop

```powershell
scoop bucket add skrog https://github.com/wslkit/scoop-skrog
scoop install skrog
```

Then `scoop update skrog` keeps it current.

Skrog notices when winget or scoop manages it — `skrog upgrade --apply`
still upgrades the engine and CLI, but leaves the app to the manager and names
its upgrade command, rather than fighting it for the same files. Neither package is
blocked on code signing, which this project believed for longer than it should
have; only the MSI is.

### Pick one way to install

A second install does not replace the first: you get two copies, and whichever
folder comes first on your PATH wins. The install script and winget both append
their folder to the user PATH, so the one you ran *first* keeps winning — run the install
script and later `winget install`, and a plain `skrog` still runs the script's
copy, at whatever version that was. Remove one —
`winget uninstall wslkit.skrog`, or delete `%LOCALAPPDATA%\Programs\skrog` and
its PATH entry — and check with `Get-Command skrog -All`.

### Or by hand

1. Open the [latest release](https://github.com/wslkit/skrog/releases).
2. Download the zip for your architecture and the `SHA256SUMS` file beside it:

   | you have | download |
   |---|---|
   | 64-bit Intel/AMD (almost everyone) | `skrog_<version>_windows_amd64.zip` |
   | Windows on ARM (Snapdragon, Surface Pro X) | `skrog_<version>_windows_arm64.zip` — [read this first](#windows-on-arm) |

   Not sure? `$env:PROCESSOR_ARCHITECTURE` prints `AMD64` or `ARM64`.

3. Check it, and compare the line for your zip:

   ```powershell
   Get-FileHash .\skrog_<version>_windows_amd64.zip -Algorithm SHA256
   Get-Content .\SHA256SUMS
   ```

4. Unpack it somewhere on your PATH — `%LOCALAPPDATA%\Programs\skrog` is what
   the script uses:

   ```powershell
   Expand-Archive .\skrog_<version>_windows_amd64.zip -DestinationPath "$env:LOCALAPPDATA\Programs\skrog"
   ```

The zip contains `skrog.exe`, `skrogw.exe` (the windowless logon launcher —
autostart needs it), `skrogtray.exe` (an optional status tray), plus `LICENSE`
and `README.md`. Keep them together.

> **SmartScreen will warn on first run.** The binaries are not
> Authenticode-signed. The [SignPath Foundation](https://signpath.org)'s free
> programme declined for now — it is for projects with an established user base
> — and invited a reapplication as visibility grows; paying for a certificate
> is the other route. Which one, and when, is
> [#358](https://github.com/wslkit/skrog/issues/358), so no date is promised here.
>
> An **MSI** waits on the same answer, because an installer that asks for
> elevation unsigned is a worse experience than a zip, not a better one. A
> **winget** package does not — winget's `portable` type unpacks per-user and
> needs no elevation or signature — and [it is published](#or-with-winget).
> winget checks the zip against the hash in its manifest before unpacking; by
> hand, that check is yours, which is why the step above is written out in full
> rather than waved at.
>
> What every release *does* carry today is **SLSA build provenance** and a
> **cosign-signed `SHA256SUMS`** — two things an Authenticode signature does not
> give you, because they tie the artifact to a workflow run and a commit. See
> [verifying a download](security.md#verifying-a-download).

## Step 2 — install the engine

```powershell
skrog install
```

This downloads the checksum-verified engine rootfs, imports it as the
`skrog-engine` WSL2 distro, starts the engine, wires a `skrog` docker context,
and registers the supervisor to start at logon. It prints the pipe it took.

Then bring the bridge up now (from your next logon it starts itself):

```powershell
skrog start
```

Useful flags:

| flag | why |
|---|---|
| `--no-autostart` | do not start the supervisor at logon. Skrog then does not come back after a reboot until you run `skrog start`. The choice is recorded as `autostart = off`, so `skrog doctor` treats it as deliberate; `skrog config set autostart on` (or `skrog autostart enable`) turns it on later |
| `--headless` | never prompt; for CI and unattended installs |
| `--locked skrog.lock` | install the exact engine a `skrog lock` pinned |
| `--offline bundle.zip` | install from an air-gap bundle ([air-gap.md](air-gap.md)) |

## Step 3 — make sure you have a `docker` command

**Skrog does not install one by default.** Check:

```powershell
docker version
```

If that works, you are done — skip to *Verify*. It usually works when Docker
Desktop is installed, because its CLI is already on PATH.

If it says *"command not found"*, install the upstream tools:

```powershell
skrog cli install
```

That fetches and checksum-verifies pinned versions of the Docker CLI, Compose
v2, Buildx and the Windows credential helper, straight from each project's own
release assets — no Docker Desktop and no third-party mirror. Open a **new**
terminal afterwards so PATH is picked up. Details in
[docker-cli.md](docker-cli.md).

## Verify

```powershell
docker run --rm hello-world
skrog status
skrog doctor
```

`skrog status` should show the engine running and name the pipe it bound.
`skrog doctor` checks the host, the engine, PATH, contexts, VPN/DNS/proxy
interference and more, and `--fix` applies the safe remedies.

### Which pipe, and when you need a context

If Docker Desktop is not serving it, Skrog takes `\\.\pipe\docker_engine` — the
pipe `docker` already talks to — and plain `docker` reaches Skrog with no flag
and no context.

If Desktop owns that pipe, Skrog serves its own and you select it:

```powershell
docker context use skrog      # or: docker --context skrog ps
```

The install output names which case you are in, and `docker context inspect
skrog` shows it at any time.

## Tab completion

Optional, and worth the one line: `skrog` has 36 commands and a config surface
of around 25 dotted keys, which is more than anyone should type from memory.

The release zip contains a `completions` folder.

**PowerShell** — dot-source it from your profile:

```powershell
# see where your profile lives, and create it if it does not exist
if (-not (Test-Path $PROFILE)) { New-Item -ItemType File -Path $PROFILE -Force }
Add-Content $PROFILE ". '$env:LOCALAPPDATA\Programs\skrog\completions\skrog.ps1'"
```

Open a new terminal, then `skrog sn<TAB>` completes to `snapshot`, and
`skrog status --<TAB>` offers that command's flags.

**bash** (Git Bash, or a distro you have `wsl-integrate`d):

```bash
source /c/Users/you/AppData/Local/Programs/skrog/completions/skrog.bash
# or, to make it permanent
echo "source .../completions/skrog.bash" >> ~/.bashrc
```

Both scripts complete commands, subcommands and flags from a list generated
from the binary itself — CI fails if they drift from what the CLI accepts.
Where the useful answer is something only your machine knows, they ask it at
the moment you press TAB:

| You type | It offers |
| --- | --- |
| `skrog config set <TAB>` | every setting key, including `engine.*` and `hook.*` |
| `skrog profile switch <TAB>` | your saved profiles |
| `skrog snapshot restore <TAB>` | your snapshots |
| `skrog remote use <TAB>` | your registered remotes, plus `local` |

Those lookups are read-only and never start the engine, so completing a word
never costs you a cold start.

## Upgrading

```powershell
skrog upgrade --apply
```

That replaces `skrog.exe` itself — unless winget or scoop installed it, in
which case `winget upgrade wslkit.skrog` or `scoop update skrog` does, and
`--apply` refuses and says so. The engine is a separate, pinned thing:
`skrog engine list`, `skrog engine upgrade`, `skrog engine rollback`. See
[upgrading.md](upgrading.md) and [engine-upgrade.md](engine-upgrade.md).

## Uninstalling

```powershell
skrog uninstall
```

Removes the distro, the supervisor registration and the docker context. It also
removes Skrog's own state from `%LOCALAPPDATA%\Skrog`: settings, logs, the agent
secret and the downloaded engine image. It asks first, because the images and
volumes in the distro can't be recovered.

Three things in that folder belong to you rather than the engine, and stay
unless you pass `--purge`:

| Kept | What it is |
|---|---|
| `snapshots\` | images and volumes you exported with `skrog snapshot` |
| `audit.log` | the audit record, if you turned auditing on |
| `bin\` | the docker CLI from `skrog cli install`, which can drive other engines; `skrog cli uninstall` removes just that |

The snapshots and audit logs of named engines (`skrog target create`) are kept
the same way, in `kept-engines\`.

Uninstall lists anything it kept. It never deletes a file it didn't create.
`--keep-cache` keeps the engine image download (about 100 MB per version), so a
reinstall doesn't fetch it again.

If WSL stops responding, uninstall doesn't wait forever: a step that waits on WSL
gives up after a few minutes and says so. Run `wsl --shutdown` (or restart the
WSL service) and `skrog uninstall` again; it is safe to run more than once.

Then remove `skrog.exe` the way it arrived: delete the folder from step 1, or
`winget uninstall wslkit.skrog`, or `scoop uninstall skrog`.

## If something goes wrong

`skrog doctor` first: it diagnoses most of it and explains the rest.

- **Corporate network, proxy or TLS inspection** —
  [corporate-network.md](corporate-network.md)
- **A VPN breaks networking after connecting** — [vpn.md](vpn.md)
- **No internet on the machine at all** — [air-gap.md](air-gap.md)
- **`docker` resolves to the wrong binary** — `skrog doctor` names it and says
  what will move it

If you still need to open an issue, attach a diagnostics bundle:

```powershell
skrog doctor --bundle
```

It writes `skrog-diagnostics-<time>.zip` in the current folder (or give a path)
and uploads nothing. Inside: `doctor`, `version`, `status --stats`, `config`
and `policy show` output, the last 1000 lines of the supervisor, engine and
watchdog logs, your `.wslconfig`, `wsl --version`, and a `manifest.txt`
listing all of it.

Before anything is written, passwords in proxy URLs, token-shaped values,
fields named like secrets, private keys and your Windows user name in paths are
replaced with `****`; `--keep-paths` keeps the user name. The audit log,
docker's `config.json` and TLS keys are never read. The manifest says what was
masked. **Read it before you attach it anyway**: redaction catches the shapes
it knows. `skrog doctor --report`, the Markdown summary for pasting into an
issue, goes through the same redaction.
