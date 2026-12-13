# Right-sizing the engine's VM

A runner with 8 GB should not let the engine take four of them. WSL2's sizing —
memory, processors, swap, and how idle memory is given back — lives in
`%USERPROFILE%\.wslconfig`, and that file is **global**: every WSL2 distro on
the machine reads it, Docker Desktop's and Rancher's included.

So Skrog splits it in two. You record what you want in Skrog's own settings;
one command writes it to the shared file, after showing you the diff.

```powershell
skrog config set wsl.memory 4GB
skrog config set wsl.processors 2
skrog wsl-config apply          # shows the diff, asks, then writes
```

## The keys

| Skrog setting | `.wslconfig` key | what it does |
| --- | --- | --- |
| `wsl.memory` | `memory` | cap on the VM's RAM (`4GB`, `512MB`) |
| `wsl.processors` | `processors` | how many CPUs the VM sees |
| `wsl.swap` | `swap` | swap file size; `0` disables it |
| `wsl.auto-memory-reclaim` | `autoMemoryReclaim`, under **`[experimental]`** | `gradual`, `dropcache` or `disabled` — hands idle memory back to Windows |
| `wsl.virtiofs` | `virtiofs` | `true` mounts Windows drives over virtiofs instead of 9p — see below |
| `wsl.networking-mode` | `networkingMode`, `dnsTunneling`, `autoProxy` | `mirrored` (all three) or `nat`: how every distro reaches the network, see below |

Every key goes under `[wsl2]` except `autoMemoryReclaim`, which WSL reads only
as `experimental.autoMemoryReclaim`. Under `[wsl2]` it is ignored, and WSL
prints `Unknown key 'wsl2.autoMemoryReclaim'` the next time the VM starts —
which is where Skrog wrote it before
[#550](https://github.com/wslkit/skrog/issues/550). If an earlier release left
it there, `skrog wsl-config` shows the move and `apply` makes it:

```
  - autoMemoryReclaim=gradual  (under [wsl2], where WSL ignores it)
  + autoMemoryReclaim=gradual  (under [experimental])
```

Values are validated when you set them, in the way WSL reads them, so a typo
fails at `skrog config set` rather than silently sizing the VM as something
else. `memory=4` in `.wslconfig` means *four bytes*; `skrog config set
wsl.memory 4` refuses and tells you to write `4GB`.

The networking keys (`networkingMode`, `dnsTunneling`, `autoProxy`) are set
together, through one preset rather than one by one:
`wsl.networking-mode mirrored` writes all three, and `nat` puts
`networkingMode` back. Because they change how every distro on the machine
reaches the network, `apply` explains that before asking, and refuses on
Windows 10 or WSL before 2.0.9, where WSL would ignore them. `skrog doctor`
recommends the preset for VPNs and for reaching published ports from the LAN;
see [vpn.md](vpn.md) and [ports.md](ports.md).

## `wsl.virtiofs`: a faster `/mnt/c`, and the one key here that is not about size

WSL2 has historically mounted Windows drives into distros over **9p**. WSL 2.9
can use **virtiofs** instead -- a pre-release feature until WSL 3.0 made it
stable (2026-09-29) -- and for a source tree on `C:` that is the single
largest performance difference available to the distro backend.

```powershell
skrog config set wsl.virtiofs true
skrog wsl-config apply
wsl --shutdown          # required, and it stops every distro on the machine
```

`skrog doctor` reports which transport the engine is on. On 9p it says `ok`
and lists those three commands as an option, not a fix, because of the
ownership problem below
([#641](https://github.com/wslkit/skrog/issues/641)); it warned on 9p before
that was measured. It reads `/proc/mounts` in the running engine rather than this
file, because the two disagree exactly when it matters: WSL below 2.9 ignores
the key silently, and setting it without the shutdown changes nothing. Both
look like success in `~/.wslconfig`.

### Measured

A Windows folder bind-mounted into a container through Skrog, timed inside the
container. Measured 2026-12-12 on WSL 3.1.0 (a pre-release; stable is 3.0.5),
Windows 11 build 26200, an i7-12800H laptop with an NVMe SSD, engine 29.10.2.
Both transports on the same machine, a `wsl --shutdown` between them, three
rounds each. The first write of each round is discarded, because a cold VM's
first write is not representative. Medians:

| | 9p | virtiofs | |
|---|---|---|---|
| write 256 MB (`conv=fsync`) | 281 MB/s | 606 MB/s | 2.2×, noisy on virtiofs (308–850) |
| read 256 MB (warm) | 352 MB/s | **1.17 GB/s** | **3.3×** |
| create 1000 files | 1.75 s | 0.76 s | 2.3× |
| `ls -l` 1000 files | 0.37 s | 0.22 s | 1.7× |
| read 1000 files | 1.54 s | 0.53 s | 2.9× |
| delete 1000 files | 0.86 s | 0.75 s | ~1.15× |

The first measurement, on WSL 2.9.11 and Windows 10 22H2, had reads at 4.0×,
`ls -l` at 3.1× and writes a wash. Since then 9p got faster at listing (0.68 s
then, 0.37 s now; virtiofs was 0.22 s both times), and virtiofs got faster at
writing. Different Windows installs, so read the two as shapes rather than a trend
([#523](https://github.com/wslkit/skrog/issues/523)).

Reading many files is where it pays most, which is the shape of `npm install`,
a gradle build, or a large `docker build` context. Writes now gain too, though
with enough variance on virtiofs that a single run can land anywhere in that
range.

### Side effects, checked rather than assumed

| | 9p | virtiofs |
|---|---|---|
| `chmod` as root | works | works |
| `chown` as root | works | **reports success, changes nothing** (owner stays root) |
| a non-root user's new file | owned by that user | **owned by root, mode 644** |
| that user writing to it | works | **`Permission denied`** |
| that user's `chmod` on it | works | **refused** |
| symlinks | work | work |
| case sensitivity | insensitive | insensitive, unchanged |
| `inotify` | events fire | events fire, so file watchers keep working |

The ownership rows are the catch. Measured through Skrog's own engine, on a
Windows folder bind-mounted into a container, on WSL 3.0.5. A container that
runs as a non-root user (most dev containers, the `node` images, anything with
a `USER` line) creates files there that it cannot then write to. That is
WSL's bug ([microsoft/WSL#41991](https://github.com/microsoft/WSL/issues/41991),
fix proposed in [#41995](https://github.com/microsoft/WSL/pull/41995)), not
Skrog's, and 9p does not have it. The acceptance suite measures both transports
on every run (`VirtiofsOwnershipRecorded`) and fails once a WSL release fixes
it ([#641](https://github.com/wslkit/skrog/issues/641)).

Root containers are unaffected. An earlier version of this page said only that
`chmod` works, which is true as root and is how it was checked.

### Caveats

- **WSL 2.9 or newer**, which means WSL 3.0 on the stable channel. On older WSL
  the key is ignored silently and you stay on 9p. Check with `wsl --version`.
- **Machine-wide**, like every key on this page. Every distro's `/mnt/*`
  changes, Docker Desktop's included.
- **Non-root containers can't write files they create** in a bind-mounted
  Windows folder, until WSL fixes microsoft/WSL#41991 (see the table above).
  If your dev container or image runs as a non-root user, stay on 9p for now.
- **Needs `wsl --shutdown`** to take effect, which stops everything.
- Confirm it took: `wsl -d skrog-engine -u root --exec sh -c "grep ' /mnt/c ' /proc/mounts"`
  should say `virtiofs`, not `9p`.

## Nothing is written without consent

```
$ skrog wsl-config apply
C:\Users\me\.wslconfig is shared by every WSL2 distro on this machine.

Skrog would change:
  + memory=4GB
  + processors=2
  + autoMemoryReclaim=gradual  (under [experimental])

apply these changes? [y/N]
```

Answer anything but yes and nothing is written. On a runner, where the owner
has already decided, `--yes` skips the prompt — and re-running it changes
nothing, so a converge run is safe to repeat:

```
$ skrog wsl-config apply --yes
wrote 3 change(s) to C:\Users\me\.wslconfig
$ skrog wsl-config apply --yes
C:\Users\me\.wslconfig already matches Skrog's settings; nothing to do
```

**Everything else in the file survives** — other sections, keys Skrog does not
manage, comments (including trailing ones on a line it edits), blank lines and
your ordering. The file belongs to you; Skrog edits the lines it was asked to
and nothing more.

`skrog wsl-config show` reports the effective sizing and anything pending, and
`--json` gives `effective`, `desired`, `pending` and `applied` for a converge
script.

## It takes effect on the next VM start, and Skrog will not force that

New sizing applies when the WSL2 VM next starts. The only way to force it is
`wsl --shutdown`, which stops **every** distro on the machine — someone else's
containers included — so Skrog tells you rather than doing it:

```
  the new sizing takes effect when the WSL VM next starts.
  `skrog stop` does not do that (it stops only Skrog's distro); a reboot,
  or `wsl --shutdown` when you are sure nothing else is running, does.
```

`skrog stop` is not enough on purpose: it stops Skrog's distro, and the
utility VM stays up for as long as any distro is running.

## What doctor says about it

`skrog doctor` always reports the effective sizing, and judges it in exactly
two cases:

- **Recorded but not applied.** You ran `skrog config set wsl.memory 4GB` and
  never applied it, so the cap you believe is in force is not. Warn, with
  `skrog wsl-config apply` as the remedy — this is the mistake the two-step
  design makes possible, so the tool watches for it.
- **A small host with no explicit sizing.** On ≤8 GB, WSL's default of half the
  host's RAM plus a build's own memory can push the machine into swap, and the
  symptom is a slow laptop rather than anything that looks like an engine
  problem. Warn, with a concrete starting point.

On a large machine with no sizing set it says so and stays `ok`: WSL's default
is a reasonable answer there, and a check that warned on every untuned machine
would be noise.

## See also

- [ci-runners.md](ci-runners.md) — running jobs against the engine
- [housekeeping.md](housekeeping.md) — `skrog prune` and `skrog compact` for
  the disk side of the same problem
- [vpn.md](vpn.md) — the networking keys, which stay advisory
