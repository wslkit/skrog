# Housekeeping: disk

Runners die of full disks. Two levers, and a warning that fires before docker
starts erroring on its own.

## `skrog prune`

Reclaims disk on the engine through whatever docker currently targets — the
local engine, or the remote selected with `skrog remote use`:

```
skrog prune                         # stopped containers + dangling images
skrog prune --until 168h            # keep anything from the last week
skrog prune --all --build-cache     # the full sweep after a job
skrog prune --volumes               # also unused volumes (they hold data; off by default)
```

Steps run in the order that frees the most — containers first, so their images
become unused, then images, then volumes and the BuildKit cache when asked. A
failed step never stops the others; the exit code says whether all succeeded,
and `--json` reports bytes reclaimed per step (see
[cli-json.md](cli-json.md)). `--until` limits containers, images and the
build cache; docker cannot prune volumes by age, so `--volumes` with `--until`
is refused rather than removing every unused volume. A runner's post-job step
or a scheduled task is the natural caller:

```powershell
# after_script / post-job
skrog prune --all --until 168h
```

## Letting the supervisor do it: automatic prune

Off by default. When you turn it on, the supervisor reclaims disk on a cadence
without anyone remembering to:

```powershell
skrog config set prune.every 168h          # weekly; "off" is the default
skrog config set prune.keep-since 336h     # optional; 168h if unset
skrog config set prune.build-cache on      # optional; off by default
```

It applies live — the supervisor re-reads the file, so nothing needs a restart.

### What it will and will not do

It removes **stopped containers and unused images older than
`prune.keep-since`**, and the BuildKit cache if you asked for it.

It does **not** touch volumes, ever, and there is no setting that makes it.
`skrog prune --volumes` exists for a person who typed it and meant it; a timer
that can delete a database because nothing referenced it this week is a
different kind of tool, and not this one.

The age guard cannot be turned off either — `skrog config set prune.keep-since
off` is refused. Clearing the key restores the 168h default rather than
removing the window. Without a guard, an automatic sweep would take the image
you pulled an hour ago for tomorrow's demo, and the only evidence would be a
slow pull later.

### When it skips

- **While any container is running.** The same veto that defers an idle stop.
  A machine that is always busy therefore never auto-prunes; that is the
  conservative failure, and on a CI runner it is also the right one, because a
  build is exactly when losing the cache hurts most.
- **While the engine is down**, including idle-stopped. It never starts the
  engine to prune, the same rule `skrog status` follows.
- **The first time it sees the setting.** Turning it on starts the clock; the
  first sweep is one interval later. "I enabled it and it immediately deleted
  things" is a bad way to learn what a feature does.

An idle stop will also wait while a prune is running, rather than stopping the
engine out from under it.

The prune talks to the engine API directly rather than running `docker`, so
it does not count as client activity: a `prune.every` shorter than your
`idle-timeout` no longer keeps the engine awake
([#496](https://github.com/wslkit/skrog/issues/496)). Before 0.10.0 it did.

### Finding out what it did

Every run is logged, because a missing image needs an explanation somewhere:

```
skrog logs | Select-String "automatic prune"
```

```
automatic prune starting keepSince=168h0m0s buildCache=false
automatic prune done reclaimedBytes=4187593113 keepSince=168h0m0s took=12s
```

A failed prune is logged and the clock still advances, so a wedged engine
turns into one failure per interval rather than one per tick.

### Before this existed

A lifecycle hook gets you a cruder version, and still does if you want the
prune tied to an event rather than a clock:

```powershell
skrog config set hook.on-idle-stop C:\ops\prune.ps1
```

It is not a substitute. Hooks fire on engine events, so a machine whose engine
never idles never prunes.

## The free-space warning

`skrog doctor` fails below 2 GiB free on the engine data volume and warns below
a floor you can set:

```
skrog config set disk.warn-below 20GB     # default 5GiB; GB/GiB/MB/… accepted
```

Raise it on a runner with a small disk so a filling volume is flagged — with
`skrog prune` named as the remedy — before pulls start failing deep inside
dockerd.

With [named engines](targets.md) each one is its own virtual disk, so the floor is judged
against the fullest volume **any** engine lives on, and the report lists what each engine
holds. `skrog target list` shows every engine's disk and the total, and
`skrog target remove` frees an unused engine's whole disk.

## Giving space back to the host: `skrog compact`

`skrog prune` frees space *inside* the engine. It does not shrink the file on
your drive: a WSL2 distro's `ext4.vhdx` only ever grows, so deleting 50 GB of
images leaves the VHDX exactly as large as it was. Two separate things have to
happen to get that space back, and `skrog compact` does both:

1. **`fstrim` inside the engine** — the guest tells the disk which blocks it
   has freed. Without this, there is nothing for step 2 to find.
2. **`CompactVirtualDisk` on the file** — the disk stops reserving them.

```
skrog compact --restart
skrog-engine: 5.0 GiB reclaimed (14.0 GiB to 9.0 GiB)
```

**No administrator rights are needed.** Compaction of an *unattached* disk is
unelevated, which is what makes this work on Windows Home, where the Hyper-V
module — and therefore `Optimize-VHD` — does not exist.

### The engine has to be stopped, and so does everything else

The engine cannot be compacted while its disk is attached, so `compact` stops
it (`--restart` brings it back). The awkward part is not Skrog's: **the WSL
utility VM keeps every distro's disk open for as long as *any* distro is
running.** Docker Desktop's distros count. So when something else is up,
`compact` refuses and names it:

```
skrog: ext4.vhdx is still open in Ubuntu and docker-desktop
  The WSL utility VM keeps every disk open while any distro runs, so the
  disk cannot be released while those are up. Stop them and re-run;
  Skrog will not stop distros it does not own.
```

Exit code **11**. Skrog will not run `wsl --shutdown` to get around this —
that would kill whatever you had running in another window, containers
included, and that is your call. `skrog compact --dry-run` tells you in
advance whether it would refuse, and who is holding the disk.

With nothing else running, the utility VM releases the disk on its idle timer,
about a minute after the last distro stops (measured at ~66 s against WSL
2.7.8.0 and 60 s against 3.0.3, whose `vmIdleTimeout` defaults to 60 s).
`compact` waits 90 s for that; raise it with `--wait 3m` on a slow machine.
It tells by trying the compaction itself, because on WSL 3.0 opening the disk
succeeds while the VM still holds it
([#560](https://github.com/wslkit/skrog/issues/560)).

**"Keep WSL VM alive"**, an option in the WSL settings app from WSL 3.1, sets
`instanceIdleTimeout=-1` under `[general]` in `~/.wslconfig`. WSL then never
stops a distro just because it is idle, so a distro you finished with an hour ago
is still running and still holding the disk. `compact`'s refusal says so when
the option is on; `wsl --terminate <name>` the distros it names. Once every
distro has stopped, the VM still releases the disk on its idle timer, so the
wait above is unchanged. With the option on, Skrog's idle stop is the only
thing that stops the engine's distro and gives its memory back to Windows;
`skrog doctor` notes the setting under the VM-sizing check.

### What the numbers mean

`reclaimedBytes` — the difference in the file's **size on disk** — is the only
honest measure. `fstrim` also prints a byte count, and it is wildly
misleading: it reports the free extent of the whole virtual disk, so on the
1 TB default disk it can read as a terabyte "trimmed". `skrog compact` labels
that figure every time it shows it, and `--json` names the field `offeredBytes`
rather than anything that sounds like a result.

### Why not sparse mode

WSL can mark a disk sparse (`wsl --manage <distro> --set-sparse true`) so it
hands space back on its own, which sounds like it makes compaction
unnecessary. Skrog does **not** turn it on:

- **It is still experimental.** WSL 2.5.6 put it behind `--allow-unsafe` after
  reports of data corruption
  ([WSL#12103](https://github.com/microsoft/WSL/issues/12103)). WSL 3.0.2
  dropped that flag, but on 3.0.3 setting it still prints *"Sparse VHDs are
  currently experimental"*. A sparse disk corrupted when the host drive filled
  up ([WSL#41837](https://github.com/microsoft/WSL/issues/41837)) was open when
  this was written.
- **It does nothing for a disk that has already grown**, which is the disk you
  actually want to shrink. Marking a grown disk sparse left it the same size.
- **In one test on WSL 3.0.3 it gave nothing back at all.** The disk was set
  sparse while stopped, then 2 GiB was written and deleted. The size on disk
  did not change, even after the VM had gone idle.
- **It stops compaction working.** Windows will not compact a sparse disk:
  `skrog compact` and `wsl --manage <distro> --compact` both fail with
  *"Virtual hard disk files must be uncompressed and unencrypted and must not
  be sparse"*. By that wording, a disk that is NTFS-compressed is refused
  too (not tested). An **EFS-encrypted** disk is the exception on Windows 11
  23H2 (build 22631) and later: `skrog compact` opens it with the flag that
  allows it, as WSL 3.0.5 does for its own compact. Older builds reject that
  flag outright, so there it is still refused up front.

If you want it anyway, that is a deliberate choice to make yourself, with the
engine stopped. To undo it, stop the engine, wait for WSL to go idle (about a
minute with no distro running), and run
`wsl --manage skrog-engine --set-sparse false`. `skrog compact` works again
after that.

*The mechanics above — unelevated compaction, the utility VM's release timing,
and `fstrim`'s misleading figure — come from the research in
[wslkit/wsldisk](https://github.com/wslkit/wsldisk), which does this
for any WSL distro (and for Docker Desktop's own `docker_data.vhdx`).*

## Moving the engine to another drive: `skrog relocate`

`compact` gives space back on the drive the engine already lives on. When that
drive is simply the wrong one — a small C: SSD, a work laptop with a full
system volume — move the whole thing:

```
skrog relocate D:\skrog --dry-run    # what it would do, and whether it fits
skrog relocate D:\skrog --restart    # move it, then bring the engine back
```

Everything comes with it: images, containers, volumes, build cache. The
manifest records the new location, so `compact`, `prune`, `status --stats` and
the supervisor all follow it without further configuration.

### How it moves, and why that order

1. the engine stops
2. `wsl --export` writes a **checksummed archive** on the target drive
3. `wsl --unregister` removes the old distro — *this deletes the old disk*
4. `wsl --import` recreates it at the new location
5. the manifest is updated, and the archive is deleted

Step 3 is destructive and irreversible, which is why the archive is written and
verified first: between unregister and a completed import, that archive is the
only copy of your data. It is therefore never cleaned up on a failure. If the
import fails, the error prints the exact `wsl --import` command that puts
everything back, and the manifest already names the new location that command
imports into. `--keep-archive` keeps the archive even on success.

A failure before step 3 leaves the engine where it was, stopped: the error says
so, and `skrog start` brings it back. With `--restart`, a new location where the
engine will not start keeps the archive too, and the error prints the `wsl
--unregister` and `wsl --import` that re-create the engine from it.

The archive lands on the **target** drive, not beside the current one. The
reason to relocate is usually that the current drive is full, and staging there
would fail exactly when it is needed.

### `--fast`: move the disk itself (WSL 3.1+)

```
skrog relocate D:\skrog --fast --restart
```

`--fast` skips the archive: it stops the engine and runs `wsl --manage <distro>
--move`, which moves `ext4.vhdx` and updates WSL's record of where the distro
lives. Nothing is unregistered, so there is no point at which an archive is the
only copy, and the target needs the disk's size free, not twice that.

It has two conditions, and falls back to the export above, saying why, when
either does not hold:

- **WSL 3.1.0 or later.** Older releases have the command, but a disk moved to
  another drive could be left with an ACL that WSL itself then could not open
  ([microsoft/WSL#42487](https://github.com/microsoft/WSL/pull/42487)).
- **No other distro running.** WSL refuses to move a disk the utility VM still
  has open, and the VM keeps every disk open while any distro runs, the same
  rule as for `compact`. With nothing else up it lets go about a minute after
  the engine stops; `--fast` waits up to 90 s for that.

A move WSL refuses changes nothing, so the fallback starts from the engine as it
was. If WSL ever reports a move that left the distro neither where it was nor at
the target, Skrog stops there and deletes nothing, and says which directories to
check. `--dry-run --fast` shows which way it would go. The export stays the
default: it works on every WSL and with other distros running.

### Space, and what it refuses

The archive and the newly imported disk exist at the same time, so the target
needs roughly **twice** the current disk's size free. That is checked before
anything is stopped or moved; too little space exits **12** and changes
nothing.

It also refuses to move onto itself, into a subdirectory of the current data
dir (`wsl --unregister` would delete the target mid-move), or into a directory
that already holds an `ext4.vhdx` — that disk belongs to some other distro, and
overwriting it would destroy whatever engine that is.

The old directory is removed only if the move left it empty, so anything you
kept beside the disk stays where it is.

### `skrog config set data-dir` is not the spelling

Moving the engine is an operation, not a stored value, so it lives under a
command. `skrog config set data-dir` says so and points here.
