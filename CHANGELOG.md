# Changelog

Notable changes per release. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versioning is
[semver](https://semver.org/), with what each bump promises while we are
pre-1.0 written down in [RELEASING.md](RELEASING.md#semver-while-we-are-pre-10).

This file starts at 0.6.0. Earlier releases have hand-written notes on their
[GitHub release pages](https://github.com/wslkit/skrog/releases) and are not
reconstructed here — inventing a tidy history after the fact would be less
useful than saying where the real one is.

## [Unreleased]

### Added

- **Bind mounts from a gated `wsl-integrate` distro mount that distro's files** (#656).
  `docker run -v ~/proj:/src` in Ubuntu named `/home/you/proj` in the *engine's*
  distro, where it does not exist, so dockerd silently created an empty directory
  there and mounted that. Skrog now knows which distro a connection came from, makes
  that distro's root visible to the engine under `/mnt/wsl/skrog/mounts/<distro>` on
  the first create that needs it, and rewrites the source to it. Paths under `/mnt`
  (your Windows drives, `/mnt/wsl`), `/dev`, `/proc`, `/sys` and the docker socket
  keep meaning the engine's, as on Docker Desktop. Policy judges the distro's paths
  in their Windows spelling, `\\wsl.localhost\<distro>\home\you\proj`, so
  `allow-bind-sources` can name them. The bind is not recursive: a path on another
  filesystem inside the distro, such as `/run/user`, arrives empty. `--raw-socket`
  integrations are unchanged. A `local` volume that binds a path
  (`docker volume create -o type=none -o o=bind -o device=/home/you/data`, or a
  compose file's `driver_opts`) works the same way; `docker volume inspect` shows the
  path the engine uses. After `wsl --shutdown`, the next engine start makes the distro's
  root visible again before any container runs, booting the distro if a container or
  volume uses its files. If that fails, or the distro is no longer integrated, those
  containers fail to start with an error instead of running on an empty directory.
  Symlinks in a distro's path are followed inside that distro, so an absolute one
  leads to the distro's file and not to the same path in the engine; policy judges
  the real path, and `docker inspect` shows it.
- **`skrog doctor` says when a container's WSL distro files are out of reach** (#656).
  A container using the files of a distro that was unwired, removed or will not start
  fails with Docker's "not a directory", which names no cause. Doctor lists the distro,
  the containers and volumes using it, and what to run.
- **The audit log says which WSL distro a call came from** (#656). A record of a call
  from a distro wired with `skrog wsl-integrate` carries `"origin":"<distro>"`, in
  `audit.log` and the Windows Event Log alike. It is also the groundwork for
  translating that distro's own paths in bind mounts.
- **`skrog doctor` says what holds a published port under `publish-scope lan`** (#540).
  The relay could not bind a port another program held, such as IIS on 80 or SMB on
  445, and said so only in `supervisor.log`, while doctor reported the port as relayed.
  Doctor now reads the Windows socket table and names the holder, or says nothing holds
  the port, and notes that UDP ports stay on this machine.
- **The machine policy file can default or lock `skrog config` settings** (#657). A
  `config:` section in `%ProgramData%\skrog\policy.yaml` sets `defaults:`, used when a
  user has not set a key, and `locked:`, which wins over whatever they set: for
  example `network.publish-scope`, `network.proxy` or `install.verify-signature`.
  `skrog config set` refuses to change a locked key and names the file, `skrog config`
  marks locked and machine-defaulted keys, and the supervisor picks up a changed file
  without a restart. The file's existing owner check applies, so a file a standard
  user could have written locks nothing. The same defaults and locks can also come
  from `HKLM\Software\Policies\Skrog\Config\{Defaults,Locked}`, where Group
  Policy writes; for the same key the registry wins. `admx/` holds an ADMX/ADML
  template for those values: **Administrative Templates > Skrog**, with Locked and
  Default settings for network reach, proxy, signature verification, audit, idle stop,
  emulation, GPU and GUI access, disk warnings and pruning.
- **`skrog config set network.proxy system` makes the engine follow the Windows proxy**
  (#659). On a laptop that moves between networks, or whose proxy comes from a setup
  (PAC) script, a fixed proxy URL was wrong half the time. At every engine start Skrog
  now reads the Windows proxy settings, resolves a setup script or auto-detection for
  Docker Hub, and turns the Windows bypass list into `NO_PROXY`. A proxy on Windows' own
  loopback is used only under mirrored networking, where the engine can reach it.
  `skrog config get network.proxy` shows what it resolves to, and a new `skrog doctor`
  check warns when Windows uses a proxy and the engine has none or a different one.
- **`skrog doctor --bundle` writes one redacted zip for a bug report** (#658). A good
  report used to need half a dozen commands. The bundle holds `doctor`, `version`,
  `status --stats`, `config` and `policy show` output, the last 1000 lines of the
  supervisor, engine and watchdog logs, `.wslconfig` and `wsl --version`, plus a
  `manifest.txt` saying what is inside, what couldn't be collected and what was masked.
  It is written locally and uploaded nowhere. Passwords in proxy URLs, token-shaped
  values, fields named like secrets, private keys and the Windows user name in paths
  are replaced with `****` (`--keep-paths` keeps the user name). The audit log, docker's
  `config.json` and TLS keys are never read.

### Changed

- **`skrog wsl-integrate` goes through Skrog's policy, audit log and idle wake** (#656).
  Docker in an integrated distro used the engine socket shared at `/mnt/wsl`
  directly, past all three, and failed while the engine was idle-stopped. It now
  goes through a new listener, `skrog-relay` (shipped in the zip, installed in the
  distro), which carries each connection to `skrog.exe pipe-relay` and the same pipe
  Windows clients use. The socket is owner-only rather than `0666`. It costs about
  70 ms per connection and needs WSL interop on in the distro. `--raw-socket` keeps
  the old transport. A distro integrated before this keeps the raw socket until you
  run `skrog wsl-integrate <distro>` again, and `skrog wsl-integrate` with no
  arguments now shows each distro's transport. `skrog upgrade` adds `skrog-relay`
  to an install that lacks it. The engine idles more readily when every integrated
  distro is gated, since their connections now count at the pipe.
- **The engine socket is shared at `/mnt/wsl` only while a distro uses
  `wsl-integrate --raw-socket`** (#656). It used to be published on every engine
  start, so any process in any of your WSL distros could reach the engine past the
  policy gate and the audit log, integrated or not. Integrating with `--raw-socket`
  publishes it at once and removing the last such distro withdraws it. A distro
  integrated before this release counts as raw, so it keeps working. Anything else
  that used `/mnt/wsl/<distro>/docker.sock` directly should integrate that distro
  with `--raw-socket`, or better, without it.
- **`skrog doctor --report` masks secrets and your Windows user name** (#658), with the
  same redaction as the bundle, since it is pasted into public issues. `--keep-paths`
  keeps the user name.

### Fixed

- **`allow-bind-sources` and `deny-engine-socket` could be avoided by spelling a volume's
  options twice** (found in a code review). A request with both `DriverOpts` and
  `driveropts`, or `Options` and `options` inline in a container create, had one judged
  while dockerd merged the two. Such a request is now refused, as it already was for
  the other fields the policy reads. The docker CLI never sends one.
- **An engine that dies during a stalled upload no longer leaves the connection stuck**
  (found in a code review). If the client had gone quiet partway through a `docker
  build` or `docker load` when the engine went away, the bridge waited for the rest of
  the upload with no time limit. The connection then counted as open until the client
  went away, which kept the engine from idle-stopping. #435 fixed the same wait for an
  engine that had answered; this covers one that never does.
- **Policy reads a bind's source the way the bridge does.** It took any one-character
  first field for a Windows drive letter, so a Linux bind with options, such as
  `-v /:/host:ro`, was judged as the source `/:/host` rather than `/`. A drive is now a
  letter, a colon and a separator, as the bridge's path rewrite already read it.
- **Two processes writing the same state file at once no longer keep colliding.** A write
  that found the file in use was retried on a fixed 20 ms delay, so a `skrog` command and
  the supervisor could retry in step until one gave up with "Access is denied". The
  waits now grow and vary. It showed up as a test failure on a slow CI runner.
- **`skrog uninstall` no longer waits forever on a hung WSL.** Each step that waits on
  WSL or docker had no time limit, so a wedged WSL service left the uninstall hanging
  with nothing on screen. The acceptance suite's cleanup sat in one for 37 minutes. Each
  step now gives up after 2 minutes (5 for removing a distro, which deletes its disk)
  and says to run `wsl --shutdown` and uninstall again, which is safe to repeat. A stuck
  `wsl-integrate` distro is a warning, since it belongs to you, not the engine.
- **A hung WSL can no longer freeze the supervisor while it starts the engine** (found
  in a code review). 0.16.3 put time limits on stopping the engine and on the check for
  running containers; starting it still ran `wsl.exe` with no limit while holding the
  supervisor's lock, so a wedged WSL service blocked it, and every docker command
  waiting to wake the engine. A start now gives up after 5 minutes and is retried on the
  usual backoff. dockerd and the agent, which the start launches, aren't bound by that
  limit and keep running for as long as the supervisor does.
- **`skrog doctor --bundle` and `--report` mask secrets they used to miss** (found in a
  code review): a private key cut off by the end of a log, npm tokens, the signature in
  a pre-signed URL, `Authorization` headers of any scheme rather than only Basic and
  Bearer, URL passwords holding an unescaped `/` or `@`, and unquoted passwords holding
  a comma or spaces. A key with no `END` line takes the rest of that file with it, and
  the bundle says so. Read a bundle before you attach it: no pattern list is complete.

## [0.16.4] — 2026-12-13

A fix release from the same code review. `skrog relocate`'s errors now say what
happened and how to recover, removing a named engine keeps its snapshots and audit log
unless `--purge`, and `skrog prune --volumes --until` is refused instead of removing
every unused volume. Saving a snapshot over an existing name keeps the old one until the
new one is complete, and `skrog doctor` and `skrog wsl-config apply` lose two false
alarms.

### Fixed

- **`skrog relocate`'s errors now say what actually happened** (found in a code
  review). A `--fast` that fell back to the export after stopping the engine, then
  found too little space, said "Nothing was changed" about an engine it had left
  stopped. Every failed import was reported as "the engine distro was removed", even
  when it failed before anything was removed, and a `--restart` that failed at the new
  location printed a `wsl --import` that fails, because the distro is still
  registered there. Each case now gets its own message and recovery, and after a real
  failed import the manifest names the directory the printed command imports into.
- **Removing a named engine no longer deletes its snapshots and audit log** (found in
  a code review). `skrog uninstall` keeps both unless `--purge`, and its help says so,
  but the named engines it removes along the way, and `skrog target remove`, deleted
  the engine's whole directory. Both are now kept in `kept-engines\<name>` in the state
  directory, outside the engines folder so the removed engine isn't listed. `skrog
  target remove` gains `--purge` to delete them, and `skrog uninstall --purge` deletes
  them as before.
- **`skrog prune --volumes --until <age>` is refused instead of removing every unused
  volume** (found in a code review). `--until` said "only remove objects older than
  this", but docker's `volume prune` has no age filter, so the volume step ignored it.
  The combination now exits with a usage error before anything runs, and the help says
  `--until` covers containers, images and the build cache. Scheduled prunes never
  touch volumes and are unaffected.
- **Saving a snapshot over an existing name no longer risks losing both** (found in a
  code review). The old archive was replaced before the new one's record was written,
  so if that write failed (a full disk, typically), the new archive was discarded and
  the old one was already gone. The old archive is now set aside until the new record
  is written, and put back if it isn't.
- **Two writers of the same supervisor state file no longer collide** (found in a code
  review). Every write of a file such as the desired state went through one fixed
  temporary file, so the supervisor and a command writing at the same moment could
  overwrite each other's or fail with "being used by another process". Each write now
  has its own temporary file.
- **`skrog doctor` no longer flags macvlan and ipvlan networks as subnet clashes**
  (found in a code review). Those networks put containers on a real network, so their
  subnet matches that network's route on purpose; the check from 0.16.0 warned about
  them anyway.
- **`wsl.networking-mode` removes older `[experimental]` copies of its keys** (found in
  a code review). Before WSL 2.0.9, `networkingMode`, `dnsTunneling` and `autoProxy`
  were `[experimental]` keys, and a `.wslconfig` edited by hand then kept those lines
  after `skrog wsl-config apply` wrote the `[wsl2]` ones, so the file held two copies
  that could disagree. The diff now shows the old copies going, as it already did for
  `autoMemoryReclaim`.

## [0.16.3] — 2026-12-13

A fix release with three security fixes from a code review. `allow-registries` now
refuses `docker import <URL>`, Event Log audit records carry the writer's SID, and
release builds no longer honour the upgrade test override. A leftover lock file from a power cut no
longer stops `skrog start`, a hung WSL can no longer freeze the supervisor, and `skrog
upgrade --apply` now restarts named engines' supervisors too.

### Security

- **`allow-registries` now refuses `docker import <URL>`** (found in a code review). The
  engine downloads that URL itself and turns the file into an image, but the policy
  gate treated every import as a local tarball and let it through, so an image could
  arrive from any host while the allowlist was set. A URL import is now refused whenever
  `allow-registries` is set, whatever the host, because it isn't a registry pull. The
  refusal leaves out the URL's user name, password and query string. `docker import
  file.tar` is unaffected, like `docker load`.
- **Event Log audit records now carry the writer's SID, and docs/audit.md says who can
  read and write them** (found in a code review). Any process can write under the Skrog
  source without elevation, including the 500s IDs a "policy denied" alert fires on, and
  records had no user, so a forged one looked the same as a real one. Each record now has
  the SID of the account Skrog runs as, so a SIEM rule can filter on it. The docs also
  say that every local user can read the Application log, unlike `audit.log` in your own
  state folder.
- **Release builds no longer read `SKROG_UPGRADE_TEST_SOURCE`** (found in a code review).
  The variable points `skrog upgrade` at a local stand-in for GitHub, for the acceptance
  suite. It accepted only loopback addresses, but left set on a machine with released
  binaries (a CI profile, say), any local account that bound that port first could serve
  both the checksum list and the zip. Only builds made with the `upgradetestsource` tag
  honour it now; a release build refuses to upgrade while it's set, rather than quietly
  ignoring it.

### Fixed

- **`skrog start` works after a power cut** (found in a code review). The supervisor's
  lock file is deleted when the supervisor exits, but a power cut skips that, and every
  command that checks for a running supervisor read the leftover file as one. `skrog
  start` then started none and failed with "engine did not come up", and `skrog restart
  --supervisor` and `skrog upgrade --apply` misbehaved the same way until the file was
  deleted by hand. A leftover file that nobody holds now reads as not running.
- **A hung WSL can no longer freeze the supervisor while it stops the engine** (found in
  a code review). An idle stop, a `skrog stop` and the check for running containers ran
  `wsl.exe` with no time limit while holding the supervisor's lock, so a wedged WSL
  service blocked it, and with it every docker command waiting to wake the engine. The
  stop now gives up after 2 minutes and the container check after 30 seconds. Starting
  the engine isn't covered yet: its context also owns the process dockerd runs under.
- **A restart during a scheduled prune no longer makes the next supervisor prune
  again at once** (found in a code review). 0.8.0 gave a prune in progress 5 seconds to
  record its finish time when the supervisor stops, but the process exited without
  waiting for that, so the time was lost and the new supervisor started a full prune
  on its first check. The supervisor now waits up to 10 seconds for it.
- **`skrog upgrade --apply` now restarts named engines' supervisors too** (found in a
  code review). It restarted only the default engine's, so a named engine (`skrog
  target create`) kept running the old `skrog.exe` until its next logon, although the
  help says the new one takes effect immediately.
- **A second `skrog upgrade --apply` before the tray restarts says what to do** (found in
  a code review). The tray moves onto a new build only when it next starts, so the
  previous upgrade's `skrogtray.exe.old` is still running and can't be replaced. The
  upgrade rolled back with "moving skrogtray.exe aside: Access is denied"; it now says
  to quit the tray, or sign out and back in, and run the upgrade again.
- **The audit log and the Event Log no longer go quiet without saying so** (found in a
  code review). A record that couldn't be written, because of a full disk or a stopped
  Event Log service, was dropped with nothing logged; the supervisor log now says when
  records stop arriving and when they arrive again. A destination that couldn't be
  opened stayed off until you turned the setting off and on; it's now retried after 30
  seconds, doubling up to every 10 minutes, so a failure at logon no longer turns
  auditing off for the session.

## [0.16.2] — 2026-12-13

A fix release with two security fixes from a code review. `install.verify-signature on`
now also covers engine upgrades and rollbacks, and `skrog engine upgrade` no longer lets a
`$(...)` in a path run as root in the engine. The watchdog now backs off when the
supervisor keeps crashing, and `skrog doctor`'s subnet check from 0.16.0 handles
full-tunnel VPNs, VPN host routes and an unreadable route table.

### Fixed

- **A quote in your Windows user name no longer breaks writes into the engine** (found
  in a code review). Files Skrog copies into the engine distro (the proxy settings, the
  CA bundle, the GPU device specs) went through a shell command that quoted the path in
  single quotes. A profile like `C:\Users\O'Brien` ended the quoting early, and each of
  those writes failed with only a warning. Paths now reach the command as arguments.
- **The watchdog now backs off when the supervisor keeps crashing** (found in a code
  review). It counted crashes in a row against the 2-second threshold below which it
  never restarts at all, so the count stayed at zero and every restart came after one
  second. A supervisor dying a few seconds after each start used up the 10 restarts per
  hour in under a minute, and then the watchdog gave up. A run shorter than a minute now
  counts as another crash in a row, so the delay doubles from 1 to 30 seconds.
- **`skrog doctor`'s subnet check from 0.16.0 is more accurate** (found in a code review).
  - **Full-tunnel VPNs:** many install `0.0.0.0/1` and `128.0.0.0/1` instead of a
    default route. Those overlap everything, so every docker network was flagged, and
    no free range could be suggested. Routes shorter than `/8` are now ignored.
  - **Single-host VPN routes:** a split-tunnel VPN's `/32` route, for a corporate DNS
    server say, was ignored. It now counts, except an interface's own address.
  - **Unreadable routes:** if Windows' route table can't be read, the check now skips
    instead of reporting no overlap. The read gives up after 15 seconds, so a hung WMI
    no longer hangs `skrog doctor`.
  - **Its advice:** it no longer says to run `skrog restart` after `config set`, which
    already restarts a running engine. docs/vpn.md said the same and is corrected.
- **`skrog doctor`'s VPN advice no longer says to switch to mirrored networking when
  `~/.wslconfig` already has it.** It says to run `wsl --shutdown` if the setting
  hasn't taken effect yet.

### Security

- **`install.verify-signature on` now covers engine upgrades** (found in a code review). Only
  `skrog install` checked the rootfs signature. `skrog engine upgrade`, `skrog engine
  rollback`, the engine step of `skrog upgrade` and `skrog install --config` checked only
  the SHA-256 pin, although docs/security.md said upgrades were verified too. They now
  check the signature after downloading and before anything reaches the engine, and
  refuse as install does. `engine upgrade --no-verify-signature` skips it for one run,
  with a warning. The automatic restore after a failed upgrade still relies on the pin
  alone, so that it can always put the previous engine back.
- **`skrog engine upgrade` no longer builds its root shell command from paths** (found
  in a code review). It quoted the staging path into the script with Go's `%q`, which
  isn't shell quoting: inside double quotes, `$(...)` still runs. A state dir, or the
  file name of a `--rootfs-url`, holding `$(...)` ran that command as root in the engine
  during an upgrade or rollback. Paths now reach the script as arguments, and an engine
  ref made of anything but letters, digits and `. _ + -` is refused before any work,
  because it names a folder under the state dir that is deleted afterwards.

## [0.16.1] — 2026-12-12

A fix release with one security fix. `skrog uninstall` no longer deletes everything in
a data folder you chose with `--data-dir` or `skrog relocate`; it removes only the
engine's disk. The `deny-engine-socket` policy rule now refuses mounts under `/proc`,
which let a container reach the engine's socket. **If you rely on `deny-engine-socket`
without `allow-bind-sources`, upgrade.**

### Fixed

- **`skrog uninstall` no longer deletes the whole data folder** (#646). It ran
  a recursive delete on the folder holding the engine's disk, and that folder can be one
  you chose: `install --data-dir D:\VMs`, skrog.yaml `data-dir:`, or `skrog relocate D:\`.
  Uninstalling then deleted everything in it. It now removes only `ext4.vhdx`, and the
  folder only if that left it empty. If WSL couldn't list or unregister the distro, it
  removes nothing and keeps its record of the install, so a second `skrog uninstall`
  can finish. A relative `--data-dir` is recorded as an absolute path, so an uninstall
  run from another folder removes the same one.

### Security

- **`deny-engine-socket` now refuses mounts under `/proc`** (#647). A
  container started with `-v /proc/1/root:/host` got the engine distro's whole
  filesystem, `docker.sock` included, and could use it to start a privileged container
  the policy gate never sees. Paths under `/proc`, and the `/dev/fd` and `/dev/std*`
  links into it, now count as reaching the socket, including through `..` after them.
  Only rule sets with `deny-engine-socket` and without `allow-bind-sources` were open.

## [0.16.0] — 2026-12-12

A networking and visibility release. `skrog doctor` finds docker networks that overlap
your VPN's or LAN's addresses, and two new engine settings move them. Mirrored WSL
networking is one setting away. Audit records can go to the Windows Event Log. Doctor
stops recommending virtiofs: on it, a container running as a non-root user can't write
files it creates in a mounted Windows folder (WSL's bug, microsoft/WSL#41991). **If you
switched to virtiofs and use dev containers, consider switching back** (docs/vm-sizing.md).

### Added

- **`skrog doctor` finds docker networks on your VPN's addresses** (#540). dockerd's
  default subnets (172.17.0.0/16 for the bridge, 172.18 and up for compose) are private
  ranges that corporate VPNs, LANs and WSL's own network also use. When they overlap,
  containers can't reach those hosts, and nothing says why. The new `subnets` check
  compares each docker network with Windows' routes, names every overlap, and suggests
  ranges that are free on this machine. Two new engine settings make the fix:
  `engine.default-address-pools` (for example `10.201.0.0/16:24`) and `engine.bip`
  (for example `10.202.0.1/24`). Both are validated, and both apply on `skrog restart`.
- **Mirrored WSL networking is one setting away** (#540). Run
  `skrog config set wsl.networking-mode mirrored`, then `skrog wsl-config apply`. That
  writes `networkingMode=mirrored`, `dnsTunneling=true` and `autoProxy=true` to
  `~/.wslconfig`, which is the VPN fix docs/vpn.md used to tell you to type by hand.
  - `apply` shows the diff and explains what changes for every WSL distro, then asks.
  - It refuses on Windows 10 and on WSL before 2.0.9, where WSL would ignore the setting.
  - `--yes` changes nothing when run again, and `nat` puts the mode back.
  - `skrog doctor`'s VPN and published-ports advice now points to it.
- **Audit records can go to the Windows Event Log** (#585). Run
  `skrog config set audit.eventlog on` and each record also lands in the Application log
  under the source "Skrog", so Windows Event Forwarding and SIEM agents collect it with no
  log shipper. The message is the same JSON line `audit.log` holds. Each action has a
  stable event ID, listed in docs/audit.md (a pull is 100, a container create 110). A
  call the policy gate refused is a warning, under the action's ID plus 400. The setting
  is independent of `audit`, and it is followed live. `skrog doctor` warns while it is on
  and the source is not registered, which needs one elevated command.
- **The acceptance suite runs a real `skrog upgrade --apply`** (#629). It builds this
  source twice, as an older and a newer version, serves the newer one as a local release,
  upgrades a running install, and checks that the supervisor and its watchdog come back
  on the new binary and docker still answers on a custom pipe. That is the failure #627
  shipped. To make it possible, `skrog upgrade` reads `SKROG_UPGRADE_TEST_SOURCE`, a
  test-only override of where releases come from. Only a loopback `http://` address is
  accepted, and anything else is refused with an error rather than ignored.

### Changed

- **virtiofs re-measured against 9p on WSL 3.1.0** (#523): reads 3.3×, many small files 2-3×,
  writes 2.2× (no longer a wash), `ls -l` 1.7× (was 3.1×). docs/vm-sizing.md, doctor and the
  install hint quote the new numbers.
- **The `docker model` plugin is v1.2.11, built with Go 1.27.5** (#606), the same Go as
  the docker CLI that `skrog cli install` lays down beside it. Upstream has tagged
  v1.2.11 but not published a release for it. Against v1.2.10, registries whose token
  service is on the same host can log in again (docker/model-runner#1053), and the
  Diffusers inference backend is removed (docker/model-runner#1119).

### Fixed

- **Doctor, install and docs no longer describe virtiofs as only an upgrade** (#641).
  Measured through Skrog's engine on WSL 3.0.5, with a Windows folder bind-mounted into
  a container:
  - a container running as a non-root user creates files there owned by root, mode 644;
  - it then can't write to them or chmod them;
  - root's `chown` reports success and changes nothing.

  That is WSL's bug (microsoft/WSL#41991), and 9p doesn't have it. Doctor's virtiofs
  message, the install hint and docs/vm-sizing.md now say so; they used to say only that
  chmod works, which is true as root. A new acceptance stage measures both transports on
  every run and fails once a WSL release fixes it.
- **`skrog doctor` no longer warns that Windows drives are mounted over 9p** (#641). It
  used to recommend virtiofs. Given the ownership problem above, 9p is now `ok`, and the
  switch is described as an option for workloads whose containers all run as root.
- **`network.publish-scope lan` no longer listens for ports published on loopback**
  (#540). With `-p 127.0.0.1:5432:5432`, the relay opened `0.0.0.0:5432` on Windows,
  a listener on every interface for a port you kept local. The forward behind it failed,
  because dockerd answers that port only on the distro's loopback. The relay now skips
  such ports, and `skrog doctor` no longer warns that they can't be reached from the LAN.
  docs/ports.md also said ports below 1024 are skipped because binding them needs
  elevation. That was never true: Windows lets a normal user bind them, and the relay
  does. What it skips is a port something on Windows already holds, which it logs.
- **`skrog upgrade --apply` no longer says the watchdog updates at your next logon**
  (#627). Since 0.15.1 the watchdog restarts with the supervisor, so only the tray waits
  for its next start. `skrog upgrade --help` and docs/upgrading.md said the same thing and
  are corrected too.

## [0.15.1] — 2026-12-12

A fix release. `skrog upgrade --apply` now starts the supervisor again after replacing the
binaries; it used to leave docker unable to connect until `skrog start`. Nothing else
changes.

### Fixed

- **`skrog upgrade --apply` starts the supervisor again** (#627). It stopped the running
  supervisor to move it onto the new binary and expected the watchdog to restart it. A
  requested stop is exactly what the watchdog does not restart, so after every app upgrade
  docker could not connect until `skrog start`, while the command reported success, and
  the watchdog itself was gone until the next logon. The new binary now starts the
  supervisor and its watchdog, keeping a custom pipe. A supervisor that was not running
  before the upgrade is left stopped. **Upgrading to this release still goes through the
  old code**, so run `skrog start` afterwards if `skrog status` says the supervisor is
  stopped.

## [0.15.0] — 2026-12-12

A policy release. `skrog policy` gains four rules for host access that `--privileged`
does not cover: devices, unconfined security options, and the engine's own socket, which
a container can use to start a privileged one without passing the bridge. Existing rules
close four gaps: `deny-privileged` now judges `docker exec --privileged`,
`deny-host-namespaces` covers the user and cgroup namespaces, and `allow-bind-sources`
judges volumes a `--mount` creates. Fields written in lower case, which dockerd accepts,
are now judged too. **A rule set that allowed one of those requests before refuses it
now.** The new rules are off unless set.

### Added

- **Policy rules for host access that `deny-privileged` does not cover** (#581). A rule
  set with `deny-privileged`, `deny-added-capabilities` and `deny-host-namespaces` still
  allowed `--device /dev/sda` (the engine VM's disk), `--security-opt
  seccomp=unconfined`, and `-v /var/run/docker.sock:/var/run/docker.sock`, from which a
  container can start a privileged one without passing the bridge. Four new rules, all
  off unless set, and all subject to the machine layer like the others:
  - `deny-devices` refuses `--device`, `--device-cgroup-rule` and `--gpus`.
    `allow-devices` permits only the devices it lists instead: guest paths, CDI names or
    kinds such as `skrog.dev/gpu`, and `gpus` for `--gpus`.
  - `deny-unconfined` refuses `seccomp`, `apparmor` and `systempaths` set to
    `unconfined`, `label=disable`, a seccomp profile that allows by default, and a body
    that replaces the engine's masked or read-only paths.
  - `deny-engine-socket` refuses mounting dockerd's or containerd's socket, a directory
    that holds one, a named pipe (which the bridge maps to the socket), or anything under
    `/mnt/wsl`. It also judges volumes whose `device` is one of those paths.

### Security

- **`allow-bind-sources` now judges volumes a `--mount` creates** (#581). `--mount
  type=volume,volume-opt=type=none,volume-opt=o=bind,volume-opt=device=<path>` makes
  dockerd create a volume bound to that path. `docker volume create` with the same options
  was refused (#419), but this route was not judged. The rule also missed a `Mounts` entry
  whose keys were written in lower case, which dockerd accepts.

- **`deny-privileged` now judges `docker exec --privileged`** (#581). It was judged only
  when a container was created, so an exec into a container the rule had allowed could
  still run a process with every capability and no seccomp filter.

- **`deny-host-namespaces` now refuses `--userns=host` and `--cgroupns=host`**, and reads
  its fields the way dockerd does (#581). The user and cgroup namespaces were missing
  from the rule, and the fields were matched by exact key, so a body written
  `{"hostconfig":{"networkmode":"host"}}`, which dockerd reads as host networking, passed.
  A body that spells one of these fields twice is now refused, as the other judged fields
  already were.

## [0.14.0] — 2026-12-12

Prepared against WSL 3.1.0. When WSL cannot start the engine, docker commands fail in a
few seconds and say why, where they used to wait about 70 s for `The pipe has been
ended`; `skrog status` and `skrog doctor` name WSL's error. `skrog relocate --fast` moves
the disk in place on WSL 3.1, and `skrog doctor` explains WSL 3.1's new settings.
`skrog uninstall` no longer removes an engine it did not install. One behaviour change:
**`skrog doctor` exits 1 while the engine cannot start**.

### Added

- **`skrog relocate --fast` moves the disk in place** (#613). Instead of exporting the
  engine to a checksummed archive and importing it at the target, it runs
  `wsl --manage <distro> --move`: no archive, and the target needs the disk's size free
  rather than twice that. It needs WSL 3.1.0 or later, the first release that moves a
  disk to another drive with a correct ACL, and every other distro stopped, because WSL
  holds every disk open while any distro runs; it waits up to 90 s for WSL to release the
  disk. When it cannot move it says why and uses the export path, which stays the default.
  If a move leaves the distro neither where it was nor at the target, it stops and deletes
  nothing. `--json` gains `method` (`export` or `move`) and `fallbackReason`.

- **`skrog doctor` explains two WSL 3.1 settings when they are set** (#613). The VM-sizing
  check adds a note for `[experimental] memoryPageSize=medium` (2 MiB host pages, which
  WSL says cost host memory) and for `[general] instanceIdleTimeout` below 0, which the
  WSL settings app's new "Keep WSL VM alive" option writes: distros then never stop on
  their own, so `skrog compact` needs them stopped by hand, and its refusal now says so
  when the option is on. The verdict does not change, and neither setting is ever
  written.

### Fixed

- **`docker` says why the engine is unreachable** (#609). When the bridge could not reach
  the engine (a start that failed, an engine stopped with `skrog stop`), it closed the
  connection, and the docker CLI printed `The pipe has been ended` or `error during
  connect`. It now answers the request with a 503 in the Docker API's error format, so the
  CLI prints `Error response from daemon: skrog: the engine is not reachable: <reason>`.
  Compose, Testcontainers and other API clients get the same error body. A connection
  that does not start with an HTTP request is still just closed.

- **`skrog uninstall` no longer removes another install's engine** (#610). With no install
  manifest in the state directory and no `--distro`, it used to fall back to the default
  name and unregister whatever distro was called `skrog-engine`, deleting its images,
  containers and volumes. `uninstall --state-dir <another dir>` could therefore take the
  machine's real engine, and the e2e suite's cleanup did, on any developer machine with a
  real install. Now it removes `skrog-engine` only if WSL keeps that distro's disk in this
  state directory, which is still true of an install interrupted before its manifest was
  written. Otherwise it refuses with exit code 2 and says where the disk is;
  `--distro skrog-engine` removes it by name. The e2e suite now always names its own
  distro, and it fails if any distro registered before the run is missing afterwards.

- **A failed engine start no longer costs the fast path** (#611). When WSL could not run
  the engine distro at all (for example `HCS/ERROR_LOGON_TYPE_NOT_GRANTED` until a
  reboot), the start took the failed agent-version probe for an old agent and deleted the
  host copy of the agent secret. The next supervisor read no secret, refused the agent's
  authenticated handshake, and sent every connection through socat until it was
  restarted: about 100 ms more on every docker command (177 ms against 77 ms, measured).
  A probe that does not run now leaves the secret alone, and the bridge reads the secret
  on each connection, so one written after the supervisor started takes effect at once.

- **An engine WSL cannot start is reported as failing, not idle, and fails in seconds**
  (#609). When WSL could not create its VM (for example
  `HCS/ERROR_LOGON_TYPE_NOT_GRANTED`, which a reboot or `Restart-Service vmcompute`
  clears), every `docker` command waited about 70 s and then printed only `The pipe has
  been ended`, `skrog status` said `engine idle`, and `skrog doctor` said a docker command
  would wake it. The start now stops at its first WSL call that fails this way, so a
  docker command fails in a few seconds. `status` shows the failure and WSL's error code
  beside `engine`, and `status --json` gains an additive `lastStartError` object, present
  only while starts are failing; `engine` keeps its documented values. `doctor` fails the
  supervisor check with the error code and what to do about it, so **`skrog doctor` now
  exits 1 while the engine cannot start**, where it used to exit 0.

- **`skrog migrate` skips anonymous volumes, as its help always said** (#607). It used to
  copy them too. Volumes that dockerd labels `com.docker.volume.anonymous` belong to
  specific containers, and containers do not migrate, so on the Skrog engine nothing would
  mount them again. On a real Docker Desktop that was 9 of 10 volumes. The plan now lists
  how many were skipped and their size, because a database's data is often one of them
  (the postgres image declares its data directory a `VOLUME`). To keep one, copy it into a
  named volume on the source first.

## [0.13.1] — 2026-12-11

A security release. The default engine moves to 29.10.2, which fixes nine BuildKit CVEs
and moves to Go 1.27.5, and the bundled docker CLI moves with it, picking up a fix for
Windows junction handling (CVE-2026-115540). Nothing else changes.

### Security

- **The default engine is 29.10.2** (#602), built with Go 1.27.5. It vendors BuildKit
  0.35.2 into dockerd, which fixes nine BuildKit CVEs: writes outside the state directory
  during local source transfers (CVE-2026-147367, CVE-2026-147368), daemon crashes from
  malformed input (CVE-2026-147362, CVE-2026-147363, CVE-2026-147364, CVE-2026-147369),
  build cache poisoning through ambiguous or inconsistent Git references (CVE-2026-147365,
  CVE-2026-147366), and unsigned content appended to signed Git tags (CVE-2026-148832). It
  also takes `golang.org/x/net` 0.64.0 (CVE-2026-97044, CVE-2026-97047), `x/crypto`
  0.60.0 and gRPC 1.85.1. Existing installs move with `skrog engine upgrade`; 29.10.1
  stays in the manifest, so `skrog engine rollback` returns to it.
- **The standalone `buildkitd` in the rootfs is 0.35.2**, from 0.33.1. The same CVEs affect
  every BuildKit up to 0.35.1 and there is no 0.33.x fix. Nothing starts it by default,
  but it ships.
- **The bundled docker CLI is 29.10.2**, from 29.10.1, built with Go 1.27.5. It fixes
  Windows junction handling in scoped path resolution (CVE-2026-115540, `moby/sys/symlink`
  0.3.1) and takes `golang.org/x/net` 0.64.0. Its TLS connections now use hybrid
  post-quantum key exchange by default. amd64 is Docker's own zip, checksum verified
  against Docker's published `.sha256`; arm64 is built here (`dockercli-v29.10.2`).

### Changed

- **containerd is 2.3.8**, from 2.3.7, a patch release with no CVEs: image pushes no
  longer hang when registry authorization fails, and pulls no longer try registry hosts
  configured without pull capability. Skrog stays on the 2.3 line, as decided in #573,
  even though moby's own build moved to 2.4. runc stays at 1.5.3.

### Fixed

- **docker CLI 29.10.2 brings upstream fixes**: a failed connection upgrade now shows the
  daemon's error message instead of a generic one, and canceling a streaming request
  (such as `docker logs -f` or `docker events`) no longer prints spurious connection
  errors (docker/cli#7600).

## [0.13.0] — 2026-12-07

The default engine moves to 29.10.1 for two upstream security fixes, and the
bundled docker CLI moves with it. Containers can render graphics on any vendor's GPU
(`skrog.dev/gpu`), show Linux GUI apps and play sound on the Windows desktop
(`skrog enable-gui`), and run local AI models with `docker model`. Under mirrored
networking, ports published on `127.0.0.1` reach Windows and the registry cache works, and
`skrog uninstall` now removes what Skrog created.

### Security

- **The default engine is 29.10.1** (#579), for two upstream fixes. CVE-2026-135124: a
  process in a running container could make a read-only bind mount writable while `docker
  cp` copied files into the container, so the copied files could change the host directory
  behind that mount. CVE-2026-135844: reading the user, group and ID-mapping files had no
  size limit (`moby/sys/user` 0.5.1). Go stays at 1.27.4, runc at 1.5.3, containerd at
  2.3.7 and BuildKit at 0.33.1, as in 29.10.0. Existing installs move with `skrog engine
  upgrade`; 29.10.0 stays in the manifest, so `skrog engine rollback` returns to it.

### Added

- **`docker model`: local AI models, on the GPU** (#584). `skrog cli install` now includes
  the Docker Model Runner plugin, so `docker model install-runner --gpu cuda`, `docker
  model run ai/smollm2` and the OpenAI-compatible API on `localhost:12434` work against
  Skrog's engine. Docker publishes no Windows build of the plugin outside Docker Desktop,
  so Skrog builds it from the pinned v1.2.10 commit for amd64 and arm64
  (`third_party/docker-model/`). The build is reproducible, and it's published as a new
  `dockermodel-v*` release stream with provenance and signed checksums, starting with
  `dockermodel-v1.2.10`. See [docs/models.md](docs/models.md).
- **Hardware graphics and video in containers on any GPU: `skrog.dev/gpu`** (#583). A
  container that asks for `--device skrog.dev/gpu=all` gets OpenGL on the GPU through
  WSL's D3D12 driver instead of llvmpipe software rendering, whether the GPU is Intel,
  AMD, NVIDIA or Qualcomm. With `skrog.dev/gui=all` that means GPU-rendered Linux GUI
  apps on the Windows desktop. `skrog enable-gpu` now installs this device alongside
  `nvidia.com/gpu`, and the new `skrog enable-gpu --vendor dxg` installs it on machines
  without an NVIDIA GPU. The device sets `GALLIUM_DRIVER=d3d12`, which is what stops Mesa
  falling back to llvmpipe in containers. It needs a glibc image with Mesa 25 or newer
  (Ubuntu 24.04, Debian 13 and Fedora 42 tested), and stays out of `nvidia.com/gpu`
  because the variable breaks musl images. VA-API video is set up too and is
  experimental: it works end to end on NVIDIA, while on Intel only decoding into VA
  surfaces works. OpenCL is not available this way. `skrog doctor` names the devices a
  container can use. See [docs/gpu.md](docs/gpu.md#graphics-and-video-on-any-gpu).
- **`skrog enable-gui`: Linux GUI apps and sound from containers, through WSLg** (#582).
  A container that asks for `--device skrog.dev/gui=all` opens its windows as ordinary
  Windows windows and plays sound, with no X server installed. The same device name works
  in compose `devices:` and devcontainer `runArgs`. It works the way `enable-gpu` does: a
  CDI spec binds WSLg's Wayland and PulseAudio sockets into the container read-only,
  one socket at a time, so no container can replace a socket other apps connect to. X11
  is available as `skrog.dev/gui=x11` but is never part of `all`, because X11 clients can
  read each other's input and windows. `skrog doctor` reports when GUI access is on but
  WSLg isn't running. See [docs/gui.md](docs/gui.md), and the step-by-step tutorial
  [docs/tutorial-gui-apps.md](docs/tutorial-gui-apps.md).

### Changed

- **The bundled docker CLI is 29.10.1**, from 29.10.0, which picks up the same
  `moby/sys/user` fix. amd64 is Docker's own zip, checksum computed from the download;
  arm64 is built here (`dockercli-v29.10.1`).

### Fixed

- **`skrog target` and `skrog remote` accept flags after the verb and name.** The
  commands in [docs/targets.md](docs/targets.md), such as `skrog target create proj-b
  --engine-version 29.7.2`, and the `target remove <name> [--yes]` form in the help,
  printed the usage text and did nothing, because flags were only read before the verb.
  Both commands now use the same parsing as `snapshot` and `runner` (#244).
- **Under mirrored networking, ports published on `127.0.0.1` are reachable from Windows**
  (#597). `docker run -p 127.0.0.1:8080:80` answered inside the VM but not on Windows'
  `localhost`, while `-p 8080:80` worked. For every loopback-published port, Docker drops
  packets to it that don't arrive on `lo`, and under mirrored mode Windows' own localhost
  traffic arrives on `loopback0`. Skrog now accepts loopback traffic from `loopback0`
  ahead of those rules on every engine start, and when the supervisor adopts a running
  engine. Traffic from the network still arrives on `eth0` and is still dropped. This was
  what made `docker model install-runner` (#584) time out on its first run. See
  [docs/vpn.md](docs/vpn.md#loopback-ports-reached-from-windows).
- **`skrog uninstall` removes Skrog's own state** (#577). It used to remove only the distro
  and the install manifest, then report "Nothing else on the system was modified" while the
  agent secret, settings, logs and every downloaded engine image (hundreds of MB) stayed in
  the state directory. It now removes everything Skrog creates there. Your exported
  snapshots, the audit log and the docker CLI bundle stay, and uninstall lists them;
  `--purge` removes them too, taking the CLI's PATH entry with it. `--keep-cache` keeps the
  engine download for a reinstall. Files Skrog didn't create are never deleted, and a test
  fails if new code writes a state file that uninstall doesn't know about.
- **`skrog cache` works under mirrored networking** (#592). With `networkingMode=mirrored`,
  replies from a container to a connection opened inside the WSL VM to a port published on
  `127.0.0.1` were routed out to Windows and lost. dockerd timed out on the cache, so pulls
  either bypassed it and went to Docker Hub or crawled through it at about 30 seconds per
  request. Skrog now marks connections opened inside the VM to `127.0.0.0/8` on every engine start and routes their
  replies locally, ahead of WSL's own routing rules. Windows → `-p` ports are unaffected. A pull that took
  minutes now takes seconds. See
  [docs/vpn.md](docs/vpn.md#loopback-ports-reached-from-inside-the-engine).
- **Engine 29.10.1 brings upstream fixes**:
  - Image builds that send `Expect: 100-continue` no longer fail with "http: invalid Read
    on closed Body" (moby/moby#54228), a Go 1.27 regression in 29.10.0. Clients going
    through Skrog's bridge never hit it, because the bridge strips the header (#90). Only
    `skrog proxy --no-rewrite` and direct use of the distro's `/var/run/docker.sock` did.
  - `docker network rm` no longer fails with "has active endpoints" for endpoints that no
    longer exist (moby/moby#54281).
- **`skrog cache status` and `skrog doctor` now say when the engine can't reach the
  registry cache** (#576). When the mirror can't be reached, pulls don't fail: dockerd falls back to the
  upstream, so nothing is cached and the rate limit is back. `cache status` still reported
  `running`. It now asks the mirror's `/v2/` from inside the engine distro, where dockerd
  asks it, with a 4-second bound, and prints a warning with the reason. `--json` has new
  `reachable`, `reachChecked` and `reachError` fields. `skrog doctor` has a new
  `cache` check that warns on an unreachable mirror, a stopped cache container or a cache the engine isn't
  pointed at.

## [0.12.0] — 2026-11-20

The default engine moves to 29.10.0, built with Go 1.27.4, with runc 1.5.3 for a
container-escape fix on restore, and the bundled docker CLI moves with it. A corporate
`engine.insecure-registries` entry no longer cuts `skrog cache` off on the new engine, and
`skrog compact` now handles EFS-encrypted disks on Windows 11 23H2 and later.

### Security

- **The default engine is 29.10.0, built with Go 1.27.4, with runc 1.5.3.** Go 1.27.4 is
  the toolchain moby 29.10.0 itself ships with, and the first move of the rootfs onto the
  1.27 line. runc moves from 1.5.2 to 1.5.3, as in moby's own static binaries, for
  CVE-2026-119101 (a crafted image could make `runc restore` bind-mount a host directory
  into a restored container). containerd stays at 2.3.7 and BuildKit at 0.33.1: moby
  29.10.0 vendors newer ones, but neither has a security fix that ours lacks. Existing
  installs move with `skrog engine upgrade`; 29.9.2 stays in the manifest, so `skrog engine
  rollback` returns to it.

### Changed

- **The bundled docker CLI is 29.10.0**, from 29.9.2, built with Go 1.27.4. amd64 is
  Docker's own zip, checksum computed from the download; arm64 is built here
  (`dockercli-v29.10.0`).
- **`engine.insecure-registries` keeps loopback insecure.** From engine 29.10.0 dockerd
  treats loopback as insecure only while `insecure-registries` is unset (moby/moby#53868),
  so setting it for one corporate registry would have cut off `skrog cache` (which dockerd
  reaches at `http://127.0.0.1:5000`) and any plain-HTTP registry on `localhost`. Skrog now
  adds `127.0.0.0/8` and `::1/128` to any list it writes, and before the engine starts to a
  list already in `daemon.json`, so the key means what it did before the upgrade. Unset,
  nothing is written and dockerd's own default applies.

### Fixed

- **`skrog compact` works on an EFS-encrypted disk** on Windows 11 23H2 (build 22631) and
  later. It refused one up front (#565), because Windows will not open an encrypted
  `.vhdx` for compaction unless asked to with `OPEN_VIRTUAL_DISK_FLAG_SUPPORT_ENCRYPTED_FILES`.
  `compact` now passes that flag, as WSL 3.0.5 does for its own compact
  (microsoft/WSL#42008). Older builds reject the flag even for an unencrypted disk
  (microsoft/WSL#42041), so there nothing changes: no flag, and the encrypted disk is
  still refused before anything is stopped. Tested against a real encrypted disk.

## [0.11.0] — 2026-10-25

Each project can have its own engine: `skrog target create` installs a second,
fully isolated one, and `skrog use` switches docker between them. The default
engine moves to 29.9.2, with Go and containerd security fixes. `skrog compact`
works again on WSL 3.0, and `--distro` can no longer act on the wrong engine.

### Security

- **The default engine is 29.9.2, built with Go 1.26.10, with containerd 2.3.7.**
  Go 1.26.10 is the whole of moby 29.9.2: it rejects TLS chains through eight eMudhra
  intermediates whose keys were compromised (CVE-2026-111943), so a pull from a registry
  that still chains through one now fails verification instead of succeeding. containerd
  moves from 2.3.6 to 2.3.7, the patch on the same line, for CVE-2026-95839 and
  GHSA-8647-2jxj-p2rc (a crafted image manifest, or a registry's `Content-Length`, could
  crash containerd) and GHSA-5p7c-hggf-c748 (a CRI-plugin mount leak). moby 29.9.1 took
  containerd 2.4.2 for the first two; staying on 2.3 gets them without a minor-version
  move. runc and BuildKit are unchanged. Existing installs
  move with `skrog engine upgrade`; 29.9.0 stays in the manifest, so `skrog engine
  rollback` returns to it.

### Fixed

- **`skrog compact` works on WSL 3.0** ([#560](https://github.com/wslkit/skrog/issues/560)).
  It failed twice over. WSL 3.0's `wsl --exec` does not find tools in `/sbin` by name, so
  the first step failed with `execvpe(fstrim) failed`; it now runs `/sbin/fstrim`. And the
  wait for WSL to release the disk ended at once, because opening the disk now succeeds
  while the utility VM still holds it, so the compaction failed with "being used by another
  process". It now retries the compaction itself until the disk is released (about a
  minute) or `--wait` runs out. `compact` also no longer boots an engine that was already
  stopped just to stop it, which with `--no-trim` saves that minute.
- **`skrog compact` says up front when Windows cannot compact the disk** ([#565](https://github.com/wslkit/skrog/issues/565)).
  Windows will not compact a sparse, compressed or encrypted `.vhdx`, and WSL 3.0.2+ makes
  a disk sparse (`wsl --manage --set-sparse true`) without any unsafe flag. `compact`
  trimmed and stopped the engine, then failed with Windows' raw "virtual disk system
  limitation" error. It now checks before anything is stopped, `--dry-run` included, names
  the cause, and gives the remedy (for sparse: `--set-sparse false` with WSL idle).
- **`--distro` no longer acts on a different engine** ([#561](https://github.com/wslkit/skrog/issues/561)).
  Wherever an install exists, its manifest decided the distro and the flag was silently
  ignored: `skrog compact --distro X` compacted the installed engine instead. `compact`,
  `enable-gpu`, `relocate`, `serve`, `proxy`, `supervise` and `uninstall` now refuse a
  `--distro` that differs from the installed one (exit 2) and point at `--state-dir`, which
  is how another install is reached. The installed name itself, in any case, is accepted.
- **`wsl.auto-memory-reclaim` now takes effect** ([#550](https://github.com/wslkit/skrog/issues/550)).
  `skrog wsl-config apply` wrote `autoMemoryReclaim` under `[wsl2]`, but WSL reads it only
  as `experimental.autoMemoryReclaim`: it ignored the line and printed `Unknown key
  'wsl2.autoMemoryReclaim'` when the VM started, so the setting never worked. It is now
  written under `[experimental]`, and a line an earlier release left under `[wsl2]` is
  moved by the next `apply` — the diff shows the move before anything is written. `skrog
  wsl-config` and `skrog top` no longer report the ignored line as in effect.
  `wsl-config --json` pending changes gain `section`, and `moved_from` for a move.
- **`skrog upgrade --apply` under winget or scoop does what its plan says** ([#545](https://github.com/wslkit/skrog/issues/545)).
  It listed the app step, upgraded the engine and CLI, and only then refused the app
  because a package manager owns it, exiting 1 after doing everything else. Ownership is
  now decided before the plan is shown: the app step appears under "will not run" with the
  manager's command, the rest is applied, and the exit is 0. With only the app behind it
  prints the command without asking. `--force` still replaces the binary.

### Added

- **An engine per project** ([#539](https://github.com/wslkit/skrog/issues/539)).
  `skrog target create <name>` installs a second, fully independent engine: its own WSL
  distro and virtual disk, supervisor, pipe (`\\.\pipe\skrog-<name>`), docker context
  (`skrog-<name>`), images, containers, volumes, settings and snapshots. A poisoned
  image in one cannot be run from another, and each can pin its own dockerd version.
  `skrog use <name>|local` switches docker (and everything that follows the docker
  context) between the shared engine, a named engine and a remote; `skrog target list`
  shows all three with state, dockerd version and disk, per engine and in total;
  `skrog target remove` deletes one, and nothing else. An engine is created stopped,
  started by `skrog use`, and idle-stopped like any other, so the cost is disk rather
  than memory. `skrog remote use` still works and is the same command. Names are
  lowercase letters, digits, `-` and `_`; `local` and `engine` are reserved, and a name
  cannot be both an engine and a remote. See [docs/targets.md](docs/targets.md).
- **`target:` in `skrog.yaml`.** `skrog install --config` creates the named engine when
  it is missing, converges the file's settings onto it, and selects it. It is `target:`
  rather than the `engine:` the design drafted, because `engine:` already holds
  `daemon.json` settings.
- **`skrog autostart --engine <name>`** (and `skrog target create --autostart`) gives one
  named engine its own logon entry, a separate Run-key value, leaving the default
  engine's alone. Named engines do not start at logon unless asked.
- **`skrog engine`, `skrog config` and `skrog status` act on the current target** when
  `--state-dir` is not given, so `skrog engine upgrade` changes the engine docker is
  talking to. Nothing changes, and nothing extra is run, on a machine with no named
  engines. `skrog status --json` gains `target`, additively.
- **The tray follows the current target.** The dot describes the engine docker is on, the
  tooltip names it when it is a named engine, and Start, Stop, Restart and Open logs act
  on it. The menu is still the same seven items.
- **`skrog doctor` judges the disk floor against every engine.** The free-space check
  uses the fullest volume any engine lives on, lists what each holds, and names
  `skrog target remove` as the way out.

### Known limits

- Emulation (`emulation.platforms`) registers `binfmt_misc` handlers, which are kernel
  state shared by every WSL2 distro. Stopping or removing any engine deregisters them
  for all, so with several engines running an idle-stop of one can take foreign
  architecture support away from another until an engine next starts.
- **On engine 29.9.0, `docker run` output was sometimes lost right after a start**
  ([#569](https://github.com/wslkit/skrog/issues/569)): exit 0, empty stdout, in 4 of 23
  runs measured immediately after a start, against 0 of 53 on 29.9.2. Not introduced by
  this release, and the cause is not yet known. It matters here because `skrog engine
  rollback` from 29.9.2 returns to 29.9.0.

### Changed

- `skrog uninstall` also removes the named engines under the same state directory, and its
  prompt lists them; running it against a named engine's own state directory is refused in
  favour of `skrog target remove`.
- The install flags that choose which engine to install and from where (`--locked`,
  `--offline`, `--rootfs-url`, `--engine-version`) are now one shared code path used by
  `skrog install` and `skrog target create`. Behaviour is unchanged.
- The verified rootfs download is cached in the base state directory when installing a
  named engine, so a second engine does not download it again.
- **The bundled docker CLI is 29.9.2**, from 29.8.2. amd64 is Docker's own zip, checksum
  computed from the official download as before; the arm64 `docker.exe` is built from
  docker/cli at commit `a82e528`, pinned, with Go 1.26.10 to match the engine. Compose,
  buildx and the credential helper are unchanged.

## [0.10.0] — 2026-10-12

The engine moves to 29.9.0, built with the Go release that fixes five
standard-library vulnerabilities in `dockerd`. Two bugs that kept the engine
from idling or from starting cleanly are fixed.

### Security

- **The default engine is 29.9.0, built with Go 1.26.9.** Moby 29.9.0 ships on
  Go 1.26.9, which fixes CVE-2026-97032, CVE-2026-78659, CVE-2026-78663 and
  CVE-2026-78669 (an HTTP/2 client could crash the daemon, exhaust its memory,
  bypass its flow control or burn its CPU) and CVE-2026-56857 (on Windows, a
  directory created outside the data root through a junction). containerd,
  runc and BuildKit stay at 2.3.6, 1.5.2 and 0.33.1: moby's own Dockerfile
  names newer ones, but those values describe its dev container and are not
  a reason to move ours. Existing installs move with `skrog engine upgrade`;
  29.8.2 stays in the manifest, so `skrog engine rollback` returns to it.

  **Use `rootfs-v29.9.0-2`, not `-1`.** The first rootfs for 29.9.0 was built
  with Go 1.26.8, the floor in moby's `go.mod`, and so does not have those
  five fixes. It was superseded within the day; the manifest in this release
  points at `-2`, and the bump procedure in
  [docs/bumping-upstream.md](docs/bumping-upstream.md) now says to match
  moby's own Go version rather than its floor.

### Fixed

- **A short `prune.every` no longer stops the engine idling**
  ([#496](https://github.com/wslkit/skrog/issues/496)). The scheduled prune ran
  `docker` through Skrog's own pipe, so every sweep counted as client activity
  and reset the idle clock; with `prune.every` at or below `idle-timeout` the
  engine never idle-stopped. The supervisor now talks to the engine API
  directly, which the idle clock does not see. `skrog doctor` no longer warns
  about the combination, because it is no longer a problem. `skrog prune` run
  by hand is unchanged.
- **`skrog start` right after `wsl --shutdown` could time out.** Since 0.9.0
  a `wsl --shutdown` is left alone until the next docker command. If `skrog
  start` ran before the supervisor's next health check, it wrote nothing the
  supervisor could see as new, and that check then filed the engine as stopped
  from outside and left it down: start waited its two minutes and failed.
  `skrog start` now leaves a start-request token the supervisor always sees,
  and a start always wins over that verdict. Found by the nightly e2e, which
  failed this way on roughly one run in three.

### Removed

- **The `prune-idle` check in `skrog doctor`.** It warned when `prune.every`
  was at or below `idle-timeout`, because the scheduled prune used to keep the
  engine awake. That is fixed above, so the warning would now describe
  something that no longer happens.

## [0.9.0] — 2026-10-05

The engine moves to 29.8.2 and takes containerd, runc and BuildKit with it,
for the security fixes moby itself already builds against. The engine now
gives its memory back after five idle minutes, as Docker Desktop does, and a
`wsl --shutdown` finally sticks. WSL 3.0 shipped while this was being cut: its
per-distro cgroup namespaces broke `skrog top` before it reached a release,
and its stable virtiofs is now worth pointing at.

### Added

- **Published ports can reach further than `localhost`**
  ([#507](https://github.com/wslkit/skrog/issues/507),
  [#508](https://github.com/wslkit/skrog/issues/508)).
  `docker run -p 8080:80` works, and then it does not work from your phone.
  Under WSL2's default NAT networking dockerd publishes inside the distro and
  WSL's own forwarder binds `127.0.0.1` on the Windows side — so the container
  answers on the machine that started it and nowhere else, with nothing in
  `docker ps`, the logs or the engine saying so.

  **`skrog doctor` now says so**, silent unless a container is actually
  publishing something:

  ```
  [warn] published ports beyond this machine: port 18080 reachable from this machine only
  ```

  **And one opt-in key fixes it:**

  ```powershell
  skrog config set network.publish-scope lan
  ```

  The supervisor then watches what the engine publishes and opens matching
  listeners on every interface. They appear and disappear with the containers
  that published them, because a listener outliving its container is a port
  answering from somewhere surprising. Measured on the reference machine: the
  relay binds `0.0.0.0` **and** `[::]`, so the port answers over IPv6 too.

  **Opt-in, and loud about why.** "lan" puts your dev containers on the
  network — a development database with no password, published on a
  coffee-shop wifi, is reachable by everyone on that wifi. The same bar
  `emulation.platforms` is held to: a setting that reaches past the thing you
  were configuring is a decision, not a default to discover afterwards.

  TCP only, deliberately: a stream relay cannot carry datagrams, and a UDP port
  that silently dropped every packet would be worse than one that was never
  relayed. Ports below 1024 need elevation the supervisor does not have and are
  skipped with a line in the log.

  The other route — `networkingMode=mirrored` in `~/.wslconfig` — still works
  and is documented beside it. It is machine-wide, affecting every WSL distro,
  which is why `publish-scope` exists as the narrower tool.
  [docs/ports.md](docs/ports.md) has all of it, including the measurement and
  why this is **not** [#163](https://github.com/wslkit/skrog/issues/163) (that
  was mirrored networking breaking loopback itself, and it is fixed — here
  loopback is the only thing that works).

  **The relay follows container events** rather than a 5 s poll
  ([#510](https://github.com/wslkit/skrog/issues/510)), so a port is relayed
  when its container starts. Measured on the reference host, `docker run -p`
  to the first answer on the LAN address: 1.3–1.8 s, against 1.3–3.4 s on the
  poll and 0.5–1.1 s for the same server over `localhost` — most of it is the
  server starting.

  **Found before release, fixed in the same change:** with the scope at `lan`,
  the relay's poll could reach an idle-stopped engine through the socat
  fallback, and `wsl.exe` booted the distro straight back up — so turning the
  relay on quietly cancelled idle-stop. Driven on the reference host: the
  engine idle-stopped and was running again 6 s later. Every relay dial now
  waits for the supervisor to report the engine serving; the same run with the
  fix stayed stopped.

- **`skrog doctor` names the port trap `localhost` cannot fix**
  ([#510](https://github.com/wslkit/skrog/issues/510)). A dev server bound to
  `127.0.0.1` *inside* the container — the default for Vite, Next.js's dev
  server, Flask — cannot be reached through `-p` at all, and neither can a
  mapping whose right-hand side names a port nothing listens on. `docker ps`
  shows the mapping either way. The new `container-listeners` check reads each
  publishing container's sockets from its own network namespace, with nothing
  installed in the image:

  ```
  [warn] published ports have something -p can reach: web: port 8000 listens on 127.0.0.1 only, inside the container (published as 18081)
  ```

  Measured: `python -m http.server --bind 127.0.0.1` published with `-p`
  answered nothing, and `--bind ::` answered `200`.

- **`skrog top`: where the VM's memory and CPU go**
  ([#511](https://github.com/wslkit/skrog/issues/511)). `docker stats` shows
  containers; the number people worry about is Vmmem, and most of it is
  usually not a container. `top` shows each container, the engine's own
  daemons, page cache, other WSL distros sharing the VM, WSL itself and the
  kernel, next to what Windows says Vmmem holds (Task Manager's figure, read
  without elevation), with PSI stall figures that say whether anything is
  actually short. It refreshes like `docker stats`; `--once` (or
  `--no-stream`) and `--json` take one reading, and `--json --stream` prints
  one JSON object per line for `jq` or a log shipper.

  The VM's "used" is split into four parts that add up to it, including the
  share `/proc/meminfo` does not itemise at all — about 245 MiB on the
  reference host, most likely driver allocations. The first draft left that
  out and its parts summed to 319 of 592 MiB. When Windows holds much more
  for the VM than the VM uses (288 MiB on the reference host), `top` says so.
  Container rows carry each container's own memory limit (a dash when it has
  none, rather than the VM total `docker stats` prints) and its PIDs.

  It never starts the engine and never keeps it from idling: it reads inside
  the distro, not through the pipe. Driven on the reference host: with `top`
  refreshing every 2 s and a 1 minute idle timeout, the engine idle-stopped at
  66 s and stayed down, and `top` waited for it. Other distros are measured,
  not inferred — a running Ubuntu showed up as its own group. One refresh
  costs one `wsl.exe` round trip, about 0.2 s. [docs/memory.md](docs/memory.md)
  has how to read it and how it differs from `docker stats`.

  Works on WSL 3.0 too ([#522](https://github.com/wslkit/skrog/issues/522)).
  From WSL 2.9.13 each distro gets its own cgroup namespace, which hides every
  other distro from inside the engine's, and the first build of `top` read
  "other WSL distros (0)" and "WSL itself 0 B" with Ubuntu running. It now
  mounts the VM-wide hierarchy from PID 1's namespace (once per distro boot,
  under `/run/skrog/vmcgroup`) and finds the containers under the engine's own
  distro group. Driven on WSL 3.0.1 with Ubuntu running: one other distro,
  445.9 MiB, and both test containers with their limit.

### Changed

- **The engine now idle-stops after 5 minutes by default**
  ([#520](https://github.com/wslkit/skrog/issues/520)), like Docker Desktop's
  Resource Saver: measured on the reference host, Desktop logged its last
  request at 00:38:23 and `idle: shutdown` at 00:43:24. The default was `off`,
  so an engine nobody used held its RAM until someone stopped it. The next
  `docker` command wakes it, with a cold start of 4–8 s. It still never stops
  while containers run or a client is connected, and `skrog config set
  idle-timeout off` keeps the old behaviour. An install that set a value keeps
  it.

  **`skrog serve` is now visible to the idle stop.** Its remote clients never
  cross the supervisor's pipe, so with idle stops on, the engine could be
  stopped under them, even mid-build: a BuildKit build runs no containers.
  `serve` now publishes its own connections to the supervisor, and a remote
  client connecting to an idle engine wakes it, as a local command does. Before
  this, the docs told remote users to keep idle stops off; a 5-minute default
  would have broken every one of them unasked.

  The settings watcher also used a blank configuration for a missing settings
  file, rather than the defaults `Load` uses. The two now share one
  `config.Defaults()`, which is what makes "no file" mean 5 minutes
  everywhere.

  Driven live on WSL 3.0.1 with a 1-minute timeout: a remote `docker events`
  over `skrog serve` held the engine up for 3 minutes; once it closed, the
  engine idle-stopped 61-71 s later; a remote `docker run` then woke it and
  answered in 5.8 s.

- **`wsl --shutdown` sticks** ([#518](https://github.com/wslkit/skrog/issues/518)).
  The supervisor used to treat any down engine as a crash, so a `wsl
  --shutdown` was undone within seconds: it booted the engine, and with it the
  whole WSL VM, straight back up. Now, when the engine's distro stops while the
  supervisor was watching it run and nobody asked for a stop, the engine is
  left down and marked **idle**. `skrog status` says `idle`, and the next
  `docker` command wakes it through the same path an idle stop uses.
  `wsl --terminate skrog-engine` behaves the same way.

  A dockerd crash, where the distro keeps running, is still restarted. So is
  every stop Skrog asks for itself: `skrog restart`, a daemon.json change, a
  snapshot restore, `compact`, an engine upgrade. A supervisor that never saw
  the engine run (after a reboot, `restart --supervisor`, the watchdog) starts
  it as before. When the distro's state cannot be read, the supervisor
  restarts rather than guesses.

  **`snapshot save` brings the engine back.** On 0.8.0 it did not: the export
  terminates the distro, and the engine was left `stopped` with the supervisor
  running and `desired running`, with every `docker` command failing until
  `skrog start` (seen on the reference host while preparing this release).
  The export now runs under a maintenance hold, the mechanism `engine upgrade`
  uses, so the engine is started again afterwards.

  Driven live on WSL 3.0.1: after `wsl --shutdown` the engine stayed down and
  `idle` for 80 s and more; the next `docker ps` woke it in 6 s; a `kill -9` of
  dockerd was restarted within 5 s; `skrog restart`, two daemon.json changes,
  `snapshot save` and `snapshot restore` each brought the engine back.

  One consequence to know: containers with a restart policy used to come back
  after a `wsl --shutdown` by themselves, and now wait for the next `docker`
  command. Whether a sleep/resume ever stops the distro is not measured; if it
  does, the same applies.

- **The bundled docker CLI is 29.8.2**, from 29.8.1. amd64 is Docker's own
  zip, checksum computed from the official download as before; the arm64
  `docker.exe` is built from docker/cli at commit `7fc2dff`, pinned. Its
  toolchain moves to Go 1.26.8, in step with the engine. Compose, buildx and
  the credential helper are unchanged.

- **virtiofs is on stable WSL now, and `install` says so**
  ([#523](https://github.com/wslkit/skrog/issues/523)). WSL 3.0 (2026-09-29)
  is the first stable release that honours `wsl.virtiofs`; until then it was
  2.9 pre-releases only. When the engine `install` just started mounts Windows
  folders over 9p on a WSL that supports virtiofs, `install` now prints the same
  three commands doctor gives. It is a hint, never a prompt or a write:
  `~/.wslconfig` is shared by every distro and the switch needs a
  `wsl --shutdown`. Doctor, `skrog wsl-config --help` and
  [docs/vm-sizing.md](docs/vm-sizing.md) name WSL 3.0. The speed table there is
  still the 2.9.11 measurement and says so.

### Security

- **The default engine is 29.8.2, with containerd, runc and BuildKit moved
  to the versions moby 29.8.2 itself builds against.** Moby 29.8.2 fixes
  CVE-2026-92543 (a malicious DNS response could make registry connections
  skip TLS verification or fall back to HTTP) and CVE-2026-92542. The other
  three components are pinned separately in Skrog, and bumping moby alone
  would have left them behind:

  | component | was | now | why |
  |---|---|---|---|
  | containerd | 2.1.4 | 2.3.6 | CVE-2026-53493 affects `>= 2.1.0, < 2.2.9`; the 2.1 line has no fix |
  | runc | 1.3.0 | 1.5.2 | three high container-escape advisories (2025-11), fixed in 1.3.3 |
  | buildkitd | 0.27.0 | 0.33.1 | the ten BuildKit CVEs listed in moby 29.8.2's notes |

  The toolchain moves to Go 1.26.8, the floor moby, containerd and BuildKit
  all now require. 29.8.1 stays in the manifest: `skrog engine rollback`
  returns to it. Existing installs move with `skrog engine upgrade`.

### Fixed

- **Three CodeQL log-injection alerts that a previous fix only claimed to
  close.** `logSafe` already made image references safe to log, but
  go/log-injection does not recognise a hand-written rune loop as a
  sanitizer, and the reordering in #504 left alerts 13–15 open. It now ends
  with the `strings.ReplaceAll` of `\n` and `\r` that the query does
  recognise. That changes nothing at runtime; it lets the checker see the
  sanitizer.

- **`skrog doctor` says when Skrog will not start at logon**
  ([#515](https://github.com/wslkit/skrog/issues/515)). An install with no
  autostart entry works until the machine restarts, and then docker has no
  engine until someone runs `skrog start`. That is how this was found: a
  supervisor healthy for 26 hours, killed at shutdown, and nothing registered
  to start it again. Doctor used to mention a missing entry only as a skip
  that called it irrelevant outside headless hosts. A new `autostart` check
  now warns when an engine is installed, set to run, and not registered:

  ```
  [warn] starts at logon: Skrog will not start at logon: no autostart entry is registered
  ```

  It is quiet when the engine is stopped by request.

  **And the choice is now recorded**, as a new `autostart` setting:

  ```powershell
  skrog config set autostart on    # or off
  ```

  It writes or removes the logon entry at once, exactly like `skrog autostart
  enable|disable`, which now record the choice too. So do `install`,
  `install --no-autostart` and `install --config`. A missing entry the user
  asked for is then a real finding: doctor warns that "autostart is on, but no
  logon entry is registered", and **`skrog doctor --fix` registers it again**.
  An entry turned off on purpose is reported as that, and stays quiet. An
  install from before the setting keeps the heuristic, with no `--fix`: nothing
  says whether its missing entry was deliberate. `skrog config` shows the live
  state beside the setting when the two disagree.

  Driven on the reference host with the entry deleted from the Run key by
  hand: doctor warned, `--fix` re-registered it, and `config set autostart
  off` removed it and turned the check into "not started at logon, by choice".

## [0.8.0] — 2026-09-22

Admission control learns to ask where an image came from, the engine start path
finally says where its time goes, and a chain of silent failures gets found —
several of them by running the product rather than by reading the diff, and
four of them by an independent review of this release's own code.

### Added

- **`skrog doctor` catches a `prune.every` that stops the engine ever idling**
  ([#496](https://github.com/wslkit/skrog/issues/496)). The automatic prune
  talks to the engine through Skrog's own pipe, and that traffic restarts the
  idle window — so a prune interval at or below `idle-timeout` resets the clock
  before it can expire and the RAM is never returned.

  ```
  [warn] idle-stop versus automatic prune: prune.every 10m is not longer than
         idle-timeout 30m, so the engine will never idle-stop
         fix: set prune.every longer than idle-timeout:
              `skrog config set prune.every 2h` (or lower idle-timeout)
  ```

  Both settings are off by default, so nothing ships in this state — it takes
  turning both on *and* setting the prune shorter, which is the opposite of how
  either is normally tuned. But the symptom is "my engine never releases its
  RAM", which people notice, cannot explain, and have no reason to connect to a
  housekeeping setting.

  Judged from the **configuration**, not from the idle-stop counters. The
  counters look like the obvious evidence and are the weaker signal: a machine
  that has simply been busy also shows zero idle stops. Two durations and a
  comparison is a verdict; a counter at zero is a guess.

  The underlying fix — having the prune reach the engine without crossing the
  pipe — is still open. The issue's cheap route (`wsl -d skrog-engine docker …`)
  turns out not to exist: there is **no docker client in the engine distro**,
  only the daemon. The workable version talks the engine API directly, the way
  the idle probe and provenance already do, and wants its own release window
  rather than this one.

- **`skrog stop --supervisor`** ([#482](https://github.com/wslkit/skrog/issues/482)).
  There was no supported way to stop the supervisor, and the installer told
  people to use one: refusing to overwrite a running `skrog.exe`, it said
  *"Stop it first: `skrog stop`"*. `skrog stop` is the engine only — by design
  and by its own usage text — so the supervisor and its watchdog kept the
  binary locked, the user followed the instruction, retried, and got the
  identical error with no next step. Every in-place upgrade hit this.

  The flag stops the engine, then the supervisor. The watchdog goes with it
  without being asked, because a clean exit is final (`internal/watchdog`) —
  the same property that stops it racing `restart --supervisor`. The installer
  now names the command that works.

  Still the rarer intent by far, which is why it is a flag and not the
  default: nearly everything anyone wants from `stop` is the engine, and a
  supervisor that survives is what makes `skrog start` quick and keeps the pipe
  where it was.

- **`skrog doctor` checks the emulation you asked for is actually live**
  ([#480](https://github.com/wslkit/skrog/issues/480)).
  `skrog config set emulation.platforms linux/arm64` reports success and takes
  effect on the next engine start — where registration can fail. When it did,
  the only evidence was a `WARN` in `supervisor.log`: `skrog restart` printed
  "engine is running", and the container then died with `exec format error`,
  which is the exact symptom the setting was turned on to remove.

  ```
  [warn] foreign-architecture containers: emulation.platforms asks for
         linux/arm64, but no handler is registered for arm64
  ```

  Separate from the `cross-architecture builds` check next door, which reads
  the same table. That one asks *what can this machine do* and never warns,
  because a standing warning about a capability nobody uses is what teaches
  people to skim. This one asks *did what you asked for happen*, is silent
  unless you asked, and warns when the answer is no. The first cannot catch
  this: with no handlers at all it reports "the default builder is native-only
  … nothing is wrong here", which on a machine that requested emulation is
  wrong twice.

  The remedy names the likeliest cause, which is not guessable: the emulator
  ships **in the engine image**, and images before `29.8.1-3` do not carry it
  (#479).

- **`deny-unattributable-images`: refuse an image this machine has no record of**
  ([#343](https://github.com/wslkit/skrog/issues/343)).
  `allow-registries` judges a *reference*, and a reference is a label anyone
  can reattach. `docker load` a tarball, `docker tag` it
  `registry.example.com/app:1`, and every reference-based rule passes on bytes
  that never came from `registry.example.com`.

  Skrog now records where each image came from — keyed by image ID, written
  after a pull it allowed — and with this rule set, refuses to run one it has
  no record of. Keyed by ID is the whole point: retagging does not create
  provenance.

  Opt-in, and inert without `allow-registries`, exactly like
  `deny-unattributable-builds`; `skrog policy show` says so rather than letting
  you believe otherwise. It also reports the recorded/pre-existing split,
  because turning this on without knowing how much of a machine's image set has
  a record is how a security feature gets switched off again an hour later.

  **Images you already had are trusted.** The first start with this present
  records the existing image set as `pre-existing`, once. Refusing a machine's
  entire cache on upgrade is not a defensible default, and the count is
  reported rather than implied.

  **It is drift protection, not a boundary, and the docs say so.** Anyone who
  can run `wsl -d skrog-engine -u root docker load` talks to the engine
  directly and nothing at the pipe sees it (#418). What it catches is the
  ordinary accidental laundering: a tarball copied off a laptop, a `docker
  save` from a machine with different rules, an image left behind by a setup
  nobody remembers. It also **fails open** — an engine it cannot reach or a
  record it cannot read allows the request, because a container that will not
  start because a lookup timed out is the worse outcome.

  **It refuses your own builds too.** The build is not judged, but the image it
  produces has no recorded origin, so the `docker run` after it is refused — at
  the pipe a BuildKit build is an opaque gRPC stream with nothing to attribute
  it to. So this is a rule for machines that *consume* images (a CI runner, a
  locked-down workstation), not ones that build them. `docs/policy.md` says so
  where someone deciding whether to turn it on will read it, rather than
  leaving them to find out from a refusal.

  Applied by every listener that serves the engine, not just the supervisor's
  pipe: `skrog serve` and `skrog proxy` too, for the reason
  [#257](https://github.com/wslkit/skrog/issues/257) gives.

- **`skrog` logs where an engine start spent its time**
  ([#398](https://github.com/wslkit/skrog/issues/398)). One line per start:

  ```
  engine start phases probe=17ms prelaunch=1.085s launch=17ms
                      dockerdReady=2.96s agent=0s shareSocket=129ms total=4.206s
  ```

  #404 had to reconstruct this from the timestamps of three unrelated log
  lines, and a 1.2 s stretch sat unexamined in the gap between two of them for
  two releases. Anyone asking "where does a start go" now gets the answer from
  one run instead of arithmetic on a log.

  **What it immediately showed is that there is no five-second win in Skrog's
  own code.** Of a ~4.2 s start: ~1.1 s is the WSL distro booting, ~2.6–3.3 s is
  dockerd starting itself, and Skrog's own share — the health probe, the launch
  call, the socket share — is about **160 ms**. Two optimisations were written
  against this issue and measured; one is in this release and one was reverted,
  both described below.

  It also settled the ROADMAP item that has carried "measure the real number"
  since v0.2: the **idle-wake** path is **4.8–6.3 s**, against **5.0–8.4 s** for
  a full `stop`/`start`. The wake is not meaningfully cheaper, and the reason
  the README gave for expecting it to be was wrong — an idle stop is
  `wsl --terminate`, the same operation `skrog stop` performs, so the wake pays
  the same distro boot and the same dockerd startup. There is no cheaper resume
  path to reach for. The README and ROADMAP now say the measured numbers.

- **The engine agent starts alongside the wait for dockerd, not before it**
  ([#398](https://github.com/wslkit/skrog/issues/398)). Provisioning the agent
  secret and launching the agent are ~430 ms of `wsl` round trips, and they sat
  between launching dockerd and starting to wait for it — while dockerd was
  already busy taking ~3 s to come up. They now overlap that wait, and the
  phase log reads `agent=0s` on every start.

  Still fully started before `StartEngine` returns, on every exit path
  including the failure one: nothing may observe a half-started agent, because
  the symptom would not be a crash but a silent fall back to the socat relay at
  ~165 ms per connection instead of ~0.6 ms.

  **End to end this is worth about 100 ms, not 430** — median 4.50 s → 4.20 s
  over ten paired runs — because dockerd's own startup is the binding
  constraint and the agent work was already hiding inside it. Reported that way
  rather than quoting the 430 ms the phase log removes.

### Changed

- **`skrog version` and `skrog doctor` name the rootfs revision, not just its
  checksum** ([#484](https://github.com/wslkit/skrog/issues/484)).

  ```
  rootfs   29.8.1-3  (f1be49d99b9a...)
  ```

  It used to be the truncated SHA-256 alone — a value that identifies the bytes
  exactly and answers none of the questions asked of it. Which revision am I
  on, and is it the one that carries the emulator, were unanswerable from the
  output of the two commands whose job is to answer them. `doctor` was worse:
  it printed `version 29.8.1` one line above, so the two lines together gave
  the engine version twice and the revision never.

  The checksum stays, because it is what `--rootfs-sha256`, the manifest and a
  bug report speak, and it is the only identifier an image installed from
  outside the manifest has. Without a ref the line degrades to the checksum
  alone rather than inventing one.

  `version --json` gains `engineRef` as a **new field**; `rootfsSha256` and
  `version` are untouched, because `docs/cli-json.md` pins them and a reader
  switching on either must keep working.

  The naming rule moved to `internal/release` on the way. It had one caller
  when it was written and now has four, and a rule with four copies is a rule
  that drifts.

### Security

- **The registry cache's upstream is judged by policy, and may not be plain
  HTTP** ([#421](https://github.com/wslkit/skrog/issues/421)).
  `skrog cache enable --upstream <url>` wires a mirror into the engine, and
  dockerd applies `registry-mirrors` to **every unpinned Docker Hub pull**
  without changing the reference. So a mirror aimed at any host served that
  host's content under an allowed name, and `allow-registries` passed because
  the reference was never the thing in question.

  The upstream is now checked against the effective allowlist, and `http://` is
  refused unless `--insecure` is passed — a plaintext mirror for Docker Hub is
  a content-substitution position on every unpinned pull on the machine, held
  by anyone on the network path.

  Three places in the code and docs asserted this could not happen, on the
  ground that "a mirror changes where bytes come from, not which image was
  asked for". The premise is true and the conclusion does not follow: where the
  bytes come from is what a registry allowlist is for. All three are corrected
  rather than deleted.

- **A machine policy file that a standard user could have written is refused**
  ([#418](https://github.com/wslkit/skrog/issues/418)). `C:\ProgramData` ships
  with `BUILTIN\Users:(CI)(WD,AD)` and `CREATOR OWNER:(OI)(CI)(IO)(F)`, so on
  any machine where a fleet policy has not landed yet a standard user can
  create `ProgramData\skrog` first and own it. Loading was a bare `os.ReadFile`
  with no owner check, so the "machine layer" could be the user's own rules
  wearing its authority — worse than no machine layer, because `skrog policy
  show` reported it as in force.

  The owner must be `Administrators` or `SYSTEM`. Owner and not the full DACL,
  deliberately: the hole is an ownership one, and a hand-written ACE walker
  that gets an edge case wrong fails a correctly deployed fleet silently.

  **`skrog policy show` reports provenance now**, which is the honest half of
  the promise. The layer cannot be made unbypassable — the supervisor runs as
  the user — so what it can do is not lie about which bypass happened:

  ```
  machine rules: C:\ProgramData\skrog\policy.yaml  REFUSED
    ignored because it is owned by CONTOSO\alice, not by Administrators or SYSTEM.
  ```

  and the documented `SKROG_MACHINE_POLICY_DIR` redirect, which used to be
  indistinguishable from a machine that simply had no fleet policy:

  ```
  machine rules: none found
    SKROG_MACHINE_POLICY_DIR redirects the machine layer to C:\Users\me\empty,
    which holds no policy.yaml.
  ```

  `policy show --json` gains `machineProvenance` for the fleet-dashboard case:
  a machine whose policy was *refused* is the one worth an alert, and it looked
  identical to one that never had any.

  The third route in #418 — `wsl -d <distro> -u root`, `proxy
  --no-path-translation`, `wsl-integrate` — is unchanged and still documented
  as a limit. It is not fixable in this package.

### Fixed

- **Findings from an independent pre-release review.** Two reviewers were run
  over everything since v0.7.1 with no knowledge of why any of it was written.
  Between them they found four defects serious enough to have held the release,
  all of them in code added this cycle:

  - **The reconciler held its lock across the adopted-engine repair**, with no
    timeout — reintroducing [#437](https://github.com/wslkit/skrog/issues/437)
    on a path added days earlier. A `wslservice` that stopped answering would
    have parked the supervisor while holding `mu`, so every `docker` command
    hung instead of failing and `skrog status` could not even report it. The
    repair now runs outside the lock and bounded, like the health probe beside
    it, and a test holds it in flight and checks that `Demand` still answers.

  - **The provenance engine round trip had no timeout at all.** `resolveTimeout`
    bounded only the dial; after that it blocked in `ReadResponse` with no
    deadline, and the vsock dialer clears the deadline it used for its own
    handshake before handing the connection over. An engine that accepted the
    connection and wedged would hang `docker run` forever with no output, and —
    on the recording path, which runs on the relay goroutine — leave the
    bridge's client count above zero so idle-stop was vetoed for the life of
    the process. It goes through an `http.Client` now, the way the container
    probe already did.

  - **An unreadable store refused every container**, which is the exact
    opposite of what this page and the changelog both promised. `read` returned
    `nil` for any failure and `Lookup` could not tell "no record" from "could
    not read"; `sc.Err()` was never checked either, so one over-long line
    silently discarded every record after it. Read failures are now an error
    all the way up and the request is allowed, with `skrog policy show` saying
    the store could not be read rather than quietly reporting zero.

  - **Pre-existing images were never seeded on the ordinary first boot.**
    Seeding was gated on the store existing, and the store is also created by
    the first recorded pull — so on the normal sequence (supervisor starts
    before the engine, pull creates the store) the seed short-circuited
    forever and a machine's whole pre-upgrade image cache stayed
    unattributable, silently. It has its own marker file now.

  Also from the review: compaction could evict the record of an image that is
  **still installed** (a base image pulled months ago, refused today), so the
  180-day expiry is gone and compaction asks what the engine still holds before
  evicting anything; `ReapplyRunning` always returned nil, making the
  supervisor's warning about a failed re-apply dead code; and four tests
  asserted less than their names claimed — including the one added for the
  previous release's `Close` fix, which never reaches the line it was written
  for on Windows.

- **`logSafe` is a sanitizer CodeQL can see again.** Rewriting it to bound its
  output instead of its input (previous entry) moved the untrusted rune into a
  variable computed *before* the `unicode.IsControl` guard and overwritten
  inside it — identical at runtime, invisible to taint analysis. CodeQL stopped
  recognising the function as a barrier and re-raised `go/log-injection` on all
  three call sites, which is how it was found.

  The rune is written only inside the guarded branch now. A sanitizer a checker
  cannot see is one that stops being checked the next time someone edits it.

- **`skrog --help` lines up.** The command list was padded to a fixed width of
  10 and `healthcheck` is 11, so that row had no gap at all and `wsl-integrate`
  overflowed by three. The column is derived from the longest name now, with a
  three-space gap, and a test fails if any name collides.

  The settings list in `skrog config --help` had the same problem differently:
  its column was baked into a format string per row, at 22 for some keys and 26
  for others, and **`gpu` and `gpu.vendor` were missing from it entirely** —
  settable, documented nowhere, and therefore absent from `docs/reference.md`
  too. Both lists now render through one helper.

- **A supervisor that adopts a running engine re-applies its settings**
  ([#501](https://github.com/wslkit/skrog/issues/501)). Found on a real machine
  while writing the multi-platform docs for this release: `emulation.platforms`
  was set, `skrog config get` echoed it back, the supervisor log said the
  handlers were registered, and `docker run --platform` still failed with the
  `exec format error` the setting exists to remove. The `binfmt_misc` table was
  empty.

  `binfmt_misc` handlers are **kernel** state, the socket share is a VM-level
  bind, and the agent is a separate process — any of them can be gone while
  dockerd itself is perfectly healthy. `StartEngine` has an already-running
  branch that re-applies exactly this, and its comment says it exists for "a
  supervisor that finds a healthy engine". Nothing reached it: the supervisor
  called `Start` only when the engine was **down**.

  So the exposed paths are the ones with no command behind them — the watchdog
  restarting after a crash, and logon autostart finding an engine still up.
  `skrog start` and `skrog restart --supervisor` were never affected, because
  those commands call `StartEngine` themselves, which is precisely why this was
  invisible to anyone testing by hand.

  Re-applied **once**, on adoption, not every tick: that branch is four `wsl`
  round trips and paying it at the health interval would be the worse bug. A
  table cleared later, under a supervisor that keeps running, is still only
  reported — by `skrog doctor` ([#480](https://github.com/wslkit/skrog/issues/480)) —
  and not repaired.

- **A scheduled prune is part of the supervisor's lifetime**
  ([#423](https://github.com/wslkit/skrog/issues/423)). It ran on a bare
  goroutine that nothing could wait for, cancel or recover from, with three
  consequences:

  Shutdown did not stop it. On `skrog restart`, a logoff or a service stop, the
  reconciler returned while a `docker system prune -a` kept deleting for up to
  thirty minutes, with the process about to exit underneath it. `Run` now waits
  for a prune in flight, bounded at five seconds — long enough for a sweep that
  is finishing to record its clock, short enough that a wedged prune cannot
  hold a logoff open. After that it is abandoned to its own timeout, which is
  the deliberate outcome rather than an error.

  A panic in it took the bridge down. `Prune` is caller-supplied and ran with
  no `recover`, so a bad implementation killed the supervisor and every docker
  command with it. A failed prune is a disk that stays full; a dead supervisor
  is a machine where docker stops working. Recovered and reported now, with the
  guard still cleared so one bad sweep cannot disable pruning until restart.

  An interrupted prune re-ran immediately. Killed before it recorded the clock,
  the old value stood and the next supervisor was instantly due — a prune on
  the first healthy tick after every logon. The clock is written before the
  sweep as well as after, which changes the failure from "prunes too often" to
  "may skip one interval", the safer direction for a feature whose rules are
  about not deleting things unexpectedly.

- **`skrog engine upgrade` no longer races the supervisor**
  ([#486](https://github.com/wslkit/skrog/issues/486)). It failed
  intermittently, with `exit status 1` and no message, on a different file each
  time — and succeeded every time with the supervisor stopped. 0.7.1 shipped it
  as a known issue with "run it again" as the remedy.

  The upgrade already wrote `desired=stopped` before the swap, with a comment
  saying it was to keep the supervisor out of the way. **Honoring that state is
  what caused the failure.** The reconciler, seeing "stopped but up", calls
  `Terminate` — and terminating a WSL distro kills every process in it,
  including the `wsl --exec` copying binaries into that same distro. The exec
  itself boots the distro, dockerd comes up with it, and the next tick sees
  exactly the state that makes it terminate. Both sides agreed on the goal and
  fought over the route.

  "Stop the engine" and "keep your hands off the distro" are different
  instructions, and the second could not be written as a desired state. So
  there is now a maintenance hold: while it is held the reconciler does
  nothing — not even probe, since the probe boots the distro it asks about. It
  carries an expiry, because a crashed holder must not leave a supervisor that
  has silently stopped reconciling forever; that would present as an engine
  that never recovers with nothing in any log to say why.

  Four upgrades in a row on the machine that reproduced it, supervisor running
  throughout, all clean.

- **A restart after `engine upgrade`, `compact`, `relocate` or a snapshot
  restore no longer drops emulation, GPU, proxy and host CA settings**
  ([#490](https://github.com/wslkit/skrog/issues/490)). Found while validating
  the fix above: after an upgrade, `docker run --platform linux/arm64` failed
  with `exec format error` on a machine where it had just worked.

  The supervisor re-reads every per-start setting and has since #83 and #202.
  Every one-shot command that restarts the engine built its own options and
  read no config at all, so the engine came back with emulation off, no GPU
  spec, no proxy and no imported CAs — until something else restarted it.

  Emulation is the one that fails loudly. On a corporate network the others are
  worse: pulls stop working, or fail on a certificate, some time after an
  unrelated maintenance command, with nothing connecting the two.

  There is one list now, used by the supervisor and by all seven one-shot
  paths. The bug was that there were two — the supervisor's, which was right,
  and everyone else's, which did not exist.

- **`skrog doctor` no longer reports WSL's own COM stub as an injected
  third-party module** ([#488](https://github.com/wslkit/skrog/issues/488)).

  ```
  [warn] injected modules: 1 third-party module(s) are loaded into this process
         wslserviceproxystub.dll  (C:\Program Files\WSL\wslserviceproxystub.dll)
       fix: ... ask whoever manages the agent for an exclusion
  ```

  There is no agent and nobody to ask. That DLL is Microsoft-signed, ships with
  WSL, and **Skrog loads it itself**: it talks to `wslservice` over COM (#380),
  and Windows maps the marshalling stub into any process that does. Doctor said
  as much two lines above, in the `WSL service access` check.

  The filter treated only `C:\Windows\...` as the platform's own, and modern
  WSL is serviced separately and installs to `%ProgramFiles%\WSL`. It now
  exempts a directory named `wsl`, matched as a whole path segment so that
  something shipping in `wslhook\` is still reported — the point is to quieten
  one component, not to hand anything WSL-shaped a free pass.

  This fired on every healthy machine, which is the specific way a check whose
  value is that its output means something becomes a check people skim.

## [0.7.1] — 2026-09-21

A patch release for one thing: 0.7.0's headline feature could not reach an
existing install. Everything here was found by installing 0.7.0 on a real
machine and driving it, not by reading the diff.

### Fixed

- **`skrog engine upgrade` now carries the foreign-architecture emulator**
  ([#479](https://github.com/wslkit/skrog/issues/479)). 0.7.0 shipped
  `emulation.platforms` (#462) with its payload in the rootfs, and the
  extractor took one directory — `/usr/local/bin`. The emulator lives in
  `/usr/bin`. So an existing install could move to engine `29.8.1-3`, the
  revision cut to carry it, and not receive it: handler registration then
  failed on `test -x /usr/bin/qemu-aarch64`, and **the feature was unreachable
  for anyone who had not installed fresh**.

  0.7.0's entry for #462 said `skrog engine upgrade` was the fix for an older
  image. It was not, and that line was wrong on the release page as well as
  here. It is now true.

  The extractor takes the interpreter from `/usr/bin` as well, checking the
  directory and the name as a pair — `dockerd` under `/usr/bin` is not the
  engine, and an interpreter under `/usr/local/bin` is not an interpreter. The
  matching `binfmt.d` conf is deliberately not carried: Skrog composes the
  registration itself and this distro runs without systemd, so nothing would
  read it.

- **`skrog upgrade` sees rootfs revisions**
  ([#481](https://github.com/wslkit/skrog/issues/481)). It compared bare
  engine versions, so `29.8.1-1` and `29.8.1-3` both read as "29.8.1" and the
  answer was "current" — on exactly the machines that needed the newer
  revision. It compares refs now, and the engine row names them, so the report
  says `29.8.1-1 -> 29.8.1-3 available` rather than repeating one number. An
  install with no recorded ref still falls back to versions, because an empty
  ref compared against a real one would read as an upgrade forever.

- **A failed engine upgrade says which file it died on**
  ([#483](https://github.com/wslkit/skrog/issues/483)). One copy failed in the
  field with `exit status 1` and no output at all, which read as a truncated
  message and named neither a cause nor a file. Each file is now announced
  before it is copied, so the last name in the transcript is the one that
  failed, and silence is reported as silence — "the command produced no
  output, so it likely never ran" is a clue, where a bare trailing colon is
  not. Rollback already worked correctly and is unchanged.

  That diagnostic paid for itself within the hour: it is what turned the
  failure below from "a flake" into a named file and, from there, into #486.

### Known issues

- **`skrog engine upgrade` fails intermittently while a supervisor is
  running** ([#486](https://github.com/wslkit/skrog/issues/486)). The binary
  copy dies with `exit status 1` and no message, on a different file each
  time; stopping the supervisor first makes it succeed every time. **Rollback
  works** — the engine comes back on the previous revision with images,
  containers and volumes intact — so the cost is a retry, not a broken engine.

  Pre-existing, not introduced here: 0.7.0 does it too. It is called out now
  because this release makes `engine upgrade` the way an existing install gets
  the emulator, so a command that needs retrying matters more than it did.
  **If it fails, run it again.** The guard that was supposed to prevent this
  is already in the code and is evidently not sufficient, which is why the
  issue is open rather than a line in Fixed above.

- **A failed emulation registration is still invisible**
  ([#480](https://github.com/wslkit/skrog/issues/480)) — a `WARN` in
  `supervisor.log` and nothing else; `skrog doctor` has no check for it. Not
  fixed here because a new doctor check is added surface, which belongs in a
  minor. #479 removes its likeliest cause.

## [0.7.0] — 2026-09-21

### Added

- **`skrog doctor` says when the engine is still on 9p**
  ([#327](https://github.com/wslkit/skrog/issues/327)). `wsl.virtiofs` has
  existed as a setting, and `docs/vm-sizing.md` has carried the measurements —
  reads **4.0×**, `ls -l` of 1000 files **3.1×** — since the evaluation that
  added it. Nothing ever told anyone. The key was there for people who already
  knew to look for it.

  It warns rather than merely noting, unlike the multi-arch check next door,
  and the difference is deliberate: every `docker run -v ${PWD}:/app` goes
  through this mount, so it is the common path rather than a capability you
  opt into — and the warning is permanently silenceable by taking the action,
  so it is not the kind that trains people to skim.

  The verdict comes from `/proc/mounts` in the running engine, not from
  `~/.wslconfig`, because those two disagree exactly when someone would ask:
  WSL below 2.9 ignores the key silently, and it takes effect only after
  `wsl --shutdown`. Both look like success in the config file. Skipped
  entirely when the engine is down — doctor never boots a distro to answer
  (#82).

- **Run containers built for another CPU architecture, if you ask**
  ([#462](https://github.com/wslkit/skrog/issues/462)).

  ```
  skrog config set emulation.platforms linux/amd64
  skrog restart
  ```

  This is for `docker run --platform`. On Windows on ARM most of Docker Hub
  is amd64-only: the pull succeeds and the container dies with `exec format
  error`, which is an engine that can fetch an image and not start it.

  Cross-architecture **builds** already worked and still need nothing — a
  `docker-container` buildx builder bundles its own emulators.
  `docs/docker-cli.md` has had that recipe since #384 and now covers both
  cases side by side, because they look like one problem and are not.

  **Off by default, and that is the substance of it.** `binfmt_misc` belongs
  to the kernel, and on WSL2 one kernel is shared by every distro in the
  utility VM — so a handler Skrog registers changes how your Ubuntu executes
  foreign binaries too, and replaces any that `tonistiigi/binfmt` or a
  distro's `qemu-user-static` had put there. `docs/docker-cli.md` argued from
  exactly that to "Skrog does not do this unasked", on the same consent
  grounds as `~/.wslconfig`; this key is the asking, and that section is
  amended rather than contradicted.

  Registered on every engine start, because `wsl --shutdown` wipes the table,
  and **removed again on `skrog stop` and on uninstall** — unconditionally, so
  that turning the setting off and stopping gives you your kernel back. When
  the key is empty, which is the default, the start path runs no extra command
  at all.

  The emulators ship in the rootfs (`qemu-aarch64` at 6.3 MB in the amd64
  image, `qemu-x86_64` at 3.6 MB in the arm64 one), so nothing is downloaded,
  and CI proves both directions on native runners of each architecture — the
  one thing the Windows e2e suite cannot test. `linux/amd64` and `linux/arm64`
  only.

  Because the emulator is *in the image*, this needs engine **29.8.1-3 or
  newer** — the revision that first carries it. On an older image the start
  path says `missing interpreter` and carries on without emulation, rather
  than registering a handler that points at nothing; `skrog engine upgrade`
  is the fix. A fresh `skrog install` is already on a new enough image.

  Worth knowing: it is slow, and the thing that changes is not only what you
  asked for — an amd64-only image that fails fast today will start succeeding
  *slowly* instead, with nothing announcing it. `skrog doctor` reports which
  handlers are live.

  > **Two corrections to the two paragraphs above, found validating this
  > release on a real machine.** They are left as written, because this section
  > is the record of what 0.7.0 shipped, and corrected here rather than
  > silently edited.
  >
  > `skrog engine upgrade` was **not** the fix for an older image: it copied
  > only `/usr/local/bin`, so it could move an install to `29.8.1-3` and still
  > not deliver the emulator. In 0.7.0, emulation works **only on a fresh
  > install**. Fixed in 0.7.1 ([#479](https://github.com/wslkit/skrog/issues/479)).
  >
  > `skrog doctor` does **not** report which handlers are live. Its only
  > emulation check is about cross-architecture *builds*, and it reports OK on
  > a machine where runtime registration has failed. Tracked as
  > [#480](https://github.com/wslkit/skrog/issues/480); the failure is a `WARN`
  > in `supervisor.log` and nowhere else.

- **Windows on ARM: a `docker` CLI, built here because upstream ships none**
  ([#450](https://github.com/wslkit/skrog/issues/450)). `skrog cli install` on
  arm64 laid down compose, buildx and the credential helper — all of which
  have real arm64 builds — and skipped the one command anybody types.
  `download.docker.com`'s static tree has exactly one directory, `x86_64/`,
  and `docker/cli` attaches no release assets. It now installs all four, and
  **the arm64 toolchain is complete**: engine, CLI, plugins and helper.

  So Skrog builds it: `docker/cli` at a commit-pinned tag, in the same pinned
  Go toolchain as the engine, with SLSA provenance and a cosign-signed
  checksum, published as a `dockercli-v*` release of this repository. The
  build asserts the PE machine type is really `0xaa64` before anything is
  attached — a cross-compile that quietly produced an x86-64 binary would
  pass every other check and fail only on a user's ARM machine.

  **amd64 still comes from Docker**, deliberately. Those bytes are verifiable
  by anyone against the pinned digest with no reference to Skrog, and building
  them too would put every user behind our build rather than only the arm64
  users who have no alternative. It is not about code signing: Docker's
  published Windows CLI is not Authenticode-signed either. `docs/docker-cli.md`
  has the table and the reasoning, and the asymmetry ends when upstream ships
  an arm64 build. This amends the CLI-repackaging line in PLAN §09.

  The arm64 binary reports its version and upstream commit, and deliberately
  does **not** claim `Docker Engine - Community` — that is Docker's build
  string for Docker's builds.

  **The build is reproducible**, which matters more than the attestation: it
  has no timestamp and no build host in it, so the same commit produces the
  same bytes anywhere. Three independent builds — one local, two in CI — all
  came out at `910087c0d9a8…`, 28,319,232 bytes. Run
  `third_party/docker-cli/build.sh` and compare.

  One internal change came out of it: `zipEntry` moved from the component to
  the **asset** in `internal/dockercli/manifest.json`. Docker publishes the
  amd64 CLI as a zip and the arm64 binary is a bare `.exe` — one component,
  two shapes — and while that flag was per-component, staging arm64 would
  have tried to extract a zip entry from a Windows executable.

- **Windows on ARM: `skrog install` works**
  ([#388](https://github.com/wslkit/skrog/issues/388)). `skrog.exe` has
  shipped an arm64 build for months while the engine was amd64-only, so
  `install` on a Snapdragon or Surface machine downloaded a rootfs whose every
  binary was the wrong ISA — the SHA-256 passed, `wsl --import` succeeded, and
  then dockerd could not exec. As of `rootfs-v29.8.1-2` there is an arm64
  engine, and `skrog install` selects by host architecture with no flag.

  **Not verified on real hardware.** The arm64 engine is compiled natively
  from the same pinned sources as amd64 and CI boots it, but that is in a
  container on arm64 Linux — it has never run inside a WSL2 utility VM on
  Windows on ARM, because hosted arm64 Windows runners expose no nested
  virtualization and WSL2 cannot start there at all. `docs/install.md` says
  so, and [#458](https://github.com/wslkit/skrog/issues/458) collects the
  first report. The docker **CLI** on arm64 is still missing upstream
  ([#450](https://github.com/wslkit/skrog/issues/450)).

  The two halves, for anyone reading the diff:

  The build: `rootfs.yml` runs a matrix over native amd64 and arm64 runners,
  compiling the whole engine from upstream source on each and naming the
  result `skrog-rootfs-<version>-<rev>-<arch>.tar.gz`. Not QEMU — an emulated
  toolchain is a difference between what CI exercises and what users run.
  CI now boots the arm64 engine and diffs it against Docker's aarch64
  reference bundle on every change to `guest/rootfs/**`.

  The selection: `internal/release/manifest.json` is **schema 2**, where
  `engines[].rootfs` is a map keyed by GOARCH instead of a single object.
  `skrog install`, `engine upgrade`, `lock`, `bundle` and declarative install
  all pick the entry for `runtime.GOARCH`. `skrog engine list` reports what
  *this* machine can install, so an engine with no build for the host is
  marked accordingly rather than offered.

  A missing architecture and an unreleased one are now different errors,
  because the user's next move differs: nothing they wait for fixes the first.

  **A lock file and an air-gap bundle pin one architecture** — they always
  held one URL and one digest, and that is the point of them. `skrog lock` and
  `skrog bundle` now record the host's, and refuse rather than emit something
  unusable when there is no build for it. An arm64 bundle is built on an arm64
  machine, which is the rule air-gap transfer follows anyway.

### Removed

- **The WSL container session backend is gone**
  ([#451](https://github.com/wslkit/skrog/issues/451)). Skrog serves one
  engine: Docker Engine in a WSL2 distro it owns and can pin.

  `skrog install --engine wslc`, `skrog proxy --engine wslc`, the
  `wslc.ignore-plugins` setting, the `skrog-wslc` docker context, the `--agent`
  flags on `install`, `proxy` and `supervise`, the session doctor check and the
  `session` field in `skrog status --json` are all removed, along with
  `docs/wsl-containers.md`, `docs/wslc-backend.md` and `docs/wslc-deep-dive.md`.
  `skrog-agent` no longer ships beside `skrog.exe`; it lives in the rootfs,
  which is the only place it is used.

  **Why.** That backend served a *different engine* — Microsoft's, inside a
  session — with its own API version, its own command surface and its own
  limits. Skrog's whole promise is that the real Docker API answers on
  `\\.\pipe\docker_engine` and unmodified tooling works. A second backend that
  could not keep that promise put the promise itself in question, and the
  maintenance cost was paid on every feature.

  **If you installed with `--engine wslc`**, Skrog will tell you so and stop
  rather than misbehave. Move over with `skrog uninstall` then `skrog install`.
  Containers and images in the old session are **not** carried over: they
  belong to the other engine, so save anything you need with `wslc` first.

  `backend` stays in `skrog status --json` and `skrog version --json`, always
  `"distro"`. It is part of a pinned contract
  ([docs/cli-json.md](docs/cli-json.md)) and a reader that switches on it must
  keep parsing.

### Changed

- **`allow-registries` now applies to `docker plugin install`**
  ([#420](https://github.com/wslkit/skrog/issues/420)). A plugin pull names its
  registry, so it is judged exactly like `docker pull` — including
  `require-digest` if you have set it. Previously the plugin endpoints were
  grouped with swarm as "unattributable" and inherited the permissive **build**
  default, so a plain `allow-registries` let a plugin from any registry
  through. A plugin gets host device and mount access where an image gets a
  container, which made that a worse hole than the build one the default was
  chosen to tolerate.

  **This can refuse something that worked before:** installing a plugin from a
  registry your allowlist does not list now returns 403. A plugin from a listed
  registry is unaffected. Swarm and `/swarm/init` are unchanged — they still
  need `deny-unattributable-builds`, because a TaskSpec genuinely cannot be
  attributed.

### Fixed

- **Doctor remedies no longer collapse into one paragraph.** `wrapIndent` ran
  `strings.Fields` over the whole remedy, which splits on newlines too, so a
  remedy written as a sequence of commands rendered as prose:

  ```
  fix: needs WSL 2.9 or newer: skrog config set wsl.virtiofs true skrog
       wsl-config apply wsl --shutdown ~/.wslconfig is shared by every...
  ```

  Worse than ugly — it looks copy-pasteable and is not. The same flattening
  ran the numbered steps of the injected-modules remedy together. Author line
  breaks are preserved now, and each line wraps on its own keeping its
  indentation. Found while adding the virtiofs check, whose fix is three
  commands and was unusable as rendered.

The concurrency findings from the pre-0.6.0 review, which were filed but not
fixed in time for it, plus the first of the policy gaps.

- **A stalled upload could wedge the bridge and permanently disable
  idle-stop** ([#435](https://github.com/wslkit/skrog/issues/435)). The
  teardown for an abandoned request body closed the engine and then waited
  forever — which frees a writer blocked *writing*, and does nothing for one
  blocked *reading* a client that went quiet. `ActiveConns` then never dropped,
  so `maybeIdleStop` vetoed for the life of the process, silently, and shutdown
  hung holding the single-instance lock. A sleeping laptop mid-`docker build`
  was enough.
- **A 101 upgrade with a still-streaming body shared one `bufio.Reader`
  between two goroutines** ([#436](https://github.com/wslkit/skrog/issues/436))
  — the heap-corruption class of #166, which this package had already fixed
  once. The upgrade is now refused in that state: a failed `docker exec` is
  visible and retryable, a corrupted heap is neither.
- **A wedged `wslservice` could hang every docker command**
  ([#437](https://github.com/wslkit/skrog/issues/437)). The health probe ran
  under the reconciler's mutex with a context that never fires. Three parts:
  the COM call is bounded, `Engine.Running` gained an error so a *failed* probe
  is no longer read as a *stopped engine* (which used to provoke starting an
  engine that was already running), and the probe no longer holds the lock.
  A panicking COM call is also recovered and reported rather than taking the
  supervisor down.
- **`docker volume create` could reach a path `allow-bind-sources` forbids**
  ([#419](https://github.com/wslkit/skrog/issues/419)). `POST /volumes/create`
  was judged by nothing, and a `local`-driver volume can name a host path
  through `-o type=none -o o=bind -o device=...`. The container that mounted it
  afterwards carried only the volume's *name*, so nothing downstream caught it
  either. Now judged, including `device=/`. See
  [docs/policy.md](docs/policy.md) for what this means for third-party volume
  drivers.

Then the chain the acceptance suite found once it actually ran (#11). Each of
these was uncovered by the stage after the one before it was fixed, which is
the suite doing its job rather than a run of bad luck: #429 had been killing
the run two stages in since 0.6.0, so nothing behind it had ever executed in
CI at all.

- **`skrog restart --supervisor` keeps the pipe it was serving**
  ([#429](https://github.com/wslkit/skrog/issues/429)). 0.6.0 shipped with
  this in Known issues. The replacement supervisor re-ran pipe selection from
  scratch, so a `skrog supervise --pipe <custom>` setup came back on the
  default, `DOCKER_HOST` stopped working, and the error named a missing
  *file* rather than a moved pipe. The watchdog path had the same gap — skrogw
  relaunches through the same choke point — so a crash lost the pipe the same
  way.

  Two attempts failed before this one, both reading the pipe out of
  `endpoint.json`, and the third is the first that explains why neither could
  have worked. That record is cleared on a clean exit, and it must be (#288):
  a record outliving its process makes `skrog status` name a pipe nothing is
  listening on. **A record that is correctly deleted cannot also be a handoff
  channel.** So the two facts were separated by lifetime — `endpoint.json` is
  where the engine is answering *right now*, `served-pipe` is what the
  supervisor was *asked* to serve and survives the process that served it.

  Only a genuinely custom pipe is carried over. The default is not pinned,
  because normal selection takes it again when it is free and falls back
  correctly when Docker Desktop has it; the fallback is not pinned either, or
  a machine that stopped running Desktop would never take the default back.
  Ordinary installs see no change at all.

- **A dead `dockerd` reads as DOWN, not as "cannot tell"**
  ([#468](https://github.com/wslkit/skrog/issues/468)). `enginePing` pipes
  into `socat`, and `socat` exits non-zero when nothing is listening — an exit
  status that reached `engineRunning` as an *error* rather than as the answer
  "no". Since #437 the supervisor skips its tick entirely on a probe error,
  which is correct reasoning ("cannot tell" must not start an engine that is
  probably already running) applied to a value that was lying. **The
  supervisor stopped repairing a dead engine whenever the distro stayed up**,
  which is its whole job, and `enginePing` had claimed to handle exactly this
  since #82: a stale socket left by a crashed dockerd must read as down.

  Any dockerd that dies while its distro survives is this shape.
  `skrog reset --to <snapshot>` is simply the routine path that produces it
  reliably, and it sat behind an e2e stage that had never once run.

  A failed restore also says what it saw now, per case, because each wants a
  different next move: the probe failing, with the underlying error; the
  engine arriving just after the wait expired, which is a timeout too short
  for that machine rather than a broken restore; or genuinely down, with or
  without a supervisor — the last being the entire explanation, since on that
  branch nothing was ever going to start it. Every case names the distro. The
  old message named nothing, and the bug report written from it was three
  hypotheses and no evidence.

- **`skrog uninstall` no longer disowns a docker context its own supervisor
  set** ([#471](https://github.com/wslkit/skrog/issues/471)). `install`
  records the context it wired — normally `docker_engine`. A supervisor
  started with `--pipe <custom>` then re-points that same shared context at
  its own endpoint, and nothing writes that back to the manifest. Uninstall
  compared the live endpoint against the install-time value, concluded another
  install owned it, and left a `skrog` context pointing at a pipe it was about
  to delete — so every later `docker --context skrog` failed, on a machine
  that had just uninstalled Skrog. The #217 protection against reaching too
  far is right and stays; it was simply also not reaching far enough. The
  `served-pipe` record added for #429 turns out to be the missing fact here
  too.

- **`skrog uninstall` stops the supervisor**
  ([#472](https://github.com/wslkit/skrog/issues/472)). It removed the distro,
  the data directory, the manifest, the autostart entry and the docker
  context — and left the always-on process that serves the pipe running.
  Nothing was stopping it, and nothing could have: on a real install the
  supervisor is detached. `skrog start` spawns it and releases it, autostart
  launches it at logon, skrogw relaunches it after a crash, so uninstall was
  never its parent. The only uninstall that ever ran beside a live supervisor
  and still looked clean was the acceptance suite's, which kills its own child
  by handle first.

  What survived served a pipe into a distro that had just been unregistered,
  could re-point the shared context the step above had just unwired, rewrote
  endpoint records into the state directory being emptied, and held
  `skrog.exe` open — so on Windows the directory Skrog was installed into
  could not be deleted, which is what a package-manager uninstall does next.
  "Removed. Nothing else on the system was modified." was printed over all of
  it. A supervisor that will not exit is now a warning, not an aborted
  uninstall.

- **Autostart works on a profile with no `Run` key**
  ([#444](https://github.com/wslkit/skrog/issues/444)).
  `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` is created by Windows
  on demand, so a profile that has never registered a logon entry does not
  have one — the normal state of a fresh hosted runner, and of a new or
  freshly imaged user profile. All three entry points opened it expecting it
  to exist: `enable` could not register autostart at all, and `status` and
  `disable` returned errors, which made `skrog status` and `skrog doctor` fail
  outright. "The system cannot find the file specified" then read as a missing
  file and sent people looking for `skrogw.exe`. `enable` creates the key now,
  and an absent key reads as "not registered" rather than as a failure.

## [0.6.0] — 2026-09-18

**The first release not flagged as a pre-release.** Every earlier tag,
including the plain `vX.Y.Z` ones, was marked pre-release because
`RELEASING.md` only ever described that case. Dropping the flag is a claim
that the front page is true, so a large part of this release is making that
so — see **Fixed → Honesty** below, which is not a euphemism for "docs".

### Added

- **`skrog cache enable`** — a pull-through registry cache on the engine, so
  repeated pulls of the same image come off the local disk (#385).
- **Scheduled pruning** — `skrog config set prune.every 24h` lets the
  supervisor reclaim disk unattended. Off by default, never volumes, always an
  age guard (#393).
- **`skrog status --prometheus`** — the status reading as Prometheus text for
  node_exporter's textfile collector. No listener, no telemetry (#390).
- **Shell completions** for PowerShell and bash, generated from the binary and
  drift-checked in CI (#392).
- **`skrog migrate --from-rancher` / `--from-podman`** — Rancher Desktop and
  Podman join Docker Desktop as migration sources (#387).
- **Machine-wide policy layer** at `%ProgramData%\skrog\policy.yaml`, which
  the user layer may only tighten (#386). Read its limits in
  [docs/policy.md](docs/policy.md) before deploying it — see Fixed.
- **`deny-unattributable-builds`** — opt-in refusal of builds while a registry
  allowlist is in force (#376).
- **COM fast path for `wslservice`** — the distro list and terminate no longer
  spawn `wsl.exe`, which is ~85× faster on the supervisor's health tick
  (#356, #379, #380).
- **arm64 CI** — build and test on `windows-11-arm` (#389).
- **CodeQL and govulncheck** in CI, and `govulncheck` in `scripts/lint.ps1`
  (#414, #415).
- **`SECURITY.md`** and GitHub private vulnerability reporting.
- **`CHANGELOG.md`**, this file.
- `skrog doctor` gained two checks: SSH agent backing `docker build --ssh`
  (#391) and cross-architecture build capability (#384).

### Changed

Behaviour changes. **A call that used to succeed can now be refused** — which
is what a minor bump is for at 0.x, but read these before upgrading a fleet.

- **Policy judges `pull` and `push`, not only `create`** (#375, #377). An
  `allow-registries` rule that previously only affected `docker run` now also
  refuses `docker pull` and `docker push`.
- **`skrog upgrade --apply` refuses inside a package-manager directory**
  (#378) — if scoop or winget owns the binary, the package manager has to do
  the upgrade, and skrog now says so instead of fighting it.
- **The wslc backend refuses to serve when WSL plugins are registered**
  (#407). A working install can become a refusal; the message names the
  plugin.
- **Image references are resolved with Docker's own parser** (#374), so
  `ubuntu`, `library/ubuntu` and `docker.io/library/ubuntu` are one thing to
  the allowlist. Rules that relied on the old string matching may match
  differently.
- **`skrog start` is noticed immediately** rather than at the next health tick
  (#398).
- **New exit code `4`, "unsupported platform"** — see Fixed/arm64. Additive;
  existing codes are unchanged. Documented in
  [docs/cli-json.md](docs/cli-json.md).

### Fixed

- **arm64 installs now refuse instead of failing obscurely** (#388). skrog
  ships an arm64 CLI through three channels while the engine rootfs is
  amd64-only, and nothing checked: the download succeeded, the SHA-256 pin
  passed, `wsl --import` succeeded, and then dockerd could not exec. The
  failure never mentioned architecture. `skrog install` and `skrog engine
  upgrade` now exit `4` with an explanation; `--rootfs-url` stays open for
  anyone who built their own.
- **`deny-unattributable-builds` was a complete no-op.** `Watcher.DenyBuild`
  returned a hardcoded allow, and `Watcher` — not `Rules` — is what the bridge
  installs as its gate. The rule shipped, was documented, was reported active
  by `policy show`, and did nothing on any backend (#416).
- **The machine-wide policy layer failed open.** A machine `policy.yaml` that
  had never parsed left the layer empty rather than refusing, so one typo in
  an Intune deployment meant every machine that received it ran unenforced —
  while `skrog policy show` reported the file as broken (#416).
- **The automatic prune's age guard was applied to the log line, not the
  prune.** `guard()` appeared in three places, all `slog` calls; the value
  reaching `docker image prune -a` was the raw field. A policy built without
  an explicit window would have logged "keepSince: 168h" and swept every
  unused image.
- **`internal/wsl` stopped building for non-Windows** (#408). CI builds only
  Windows, so nothing caught it.
- **Seven CodeQL alerts** (#417), of which one was a real bug: `humanBytes`
  narrowed the engine's `uint64` sizes to `int64`, rendering a large byte
  count as `-1 B`.
- The tray's **"Run doctor"** item works. It shipped disabled and labelled
  "Run doctor (v0.3)" in every release since v0.3 — the release that shipped
  `skrog doctor`.

#### Honesty

Claims the product made that were not true. Listed separately because they are
the reason this release took the time it did, not because they are a lesser
category.

- **The README's two performance numbers are gone.** "~80 ms `docker version`,
  measured at parity with Desktop" — the project's own benchmark issue
  measured 226 ms, and contains no Docker Desktop column at all, so neither
  half had a measurement behind it. "~1 s engine start" was never measured
  either. Replaced with what #326 and #398 actually show, labelled as such.
- **`docs/policy.md` no longer claims the machine layer is a boundary against
  a standard user.** It is not: `%ProgramData%` is not administrator-only by
  default and skrog never checked, `SKROG_MACHINE_POLICY_DIR` redirects the
  whole layer, and the pipe is not the only route to the engine. It is
  tamper-evident fleet configuration, which is a real and useful thing, and is
  now what the page says (#418).
- **`docs/reference.md` described the pipe ACL vulnerability fixed in v0.3 as
  current behaviour** — the `--sddl` help said the default grants interactive
  users, which it has not since v0.3 (#416).
- **`docs/security.md` invited private reports and gave no channel**, while
  private reporting was disabled in the repository settings.
- **The README said the tray has "six menu items, forever"**; it has seven.
  The scope tripwire in `ROADMAP.md` now says seven and records that it was
  crossed once without being invoked.
- Known gaps found in the same review and left open rather than quietly
  papered over, each now documented where someone would look for it:
  `/volumes/create` is not judged (#419), `/plugins/pull` passes under a
  default allowlist (#420), and `cache --upstream` is unchecked against it
  (#421).

### Known issues

- **`skrog restart --supervisor` loses a custom pipe**
  ([#429](https://github.com/wslkit/skrog/issues/429)). The replacement
  supervisor re-runs pipe selection from scratch instead of reusing what it
  was serving, so a `skrog supervise --pipe <custom>` setup comes back on the
  default or fallback pipe and `DOCKER_HOST` stops working. Pre-existing, not
  new in 0.6.0; it surfaced because the acceptance suite now runs in CI and
  isolates itself with a custom pipe. Plain `skrog restart` — the one almost
  everyone wants — is unaffected.

Below are not ours, but you will hit them.

- **Container DNS fails on the wslc backend with WSL 2.9.12**
  ([#424](https://github.com/wslkit/skrog/issues/424)). A container is handed
  the Windows host's LAN router as its nameserver and it answers `SERVFAIL`,
  so `apk add`, `curl` and any build step reaching the network fail. Working
  on 2.9.11, broken on 2.9.12. **Workaround: `docker run --dns=1.1.1.1`**, or
  set `dns` in the engine config. Note `docker pull` still works — dockerd
  resolves on the session VM's behalf, not the container's — so a successful
  pull does not mean DNS is fine. The distro backend is unaffected.

### Upstream fixes worth knowing

- **WSL 2.9.12 fixes bind-mount file ownership on the wslc backend**
  ([microsoft/WSL#40719](https://github.com/microsoft/WSL/issues/40719)).
  Below 2.9.12, every file under a Windows share reported as `root:root` mode
  `0777` and `chmod` was a silent no-op, so a container running as a non-root
  user could not own the files it created. On 2.9.12 ownership and mode are
  both preserved. If you use the wslc backend with non-root containers, this
  is a reason to update WSL. The distro backend was never affected.

[Unreleased]: https://github.com/wslkit/skrog/compare/v0.16.4...HEAD
[0.16.4]: https://github.com/wslkit/skrog/compare/v0.16.3...v0.16.4
[0.16.3]: https://github.com/wslkit/skrog/compare/v0.16.2...v0.16.3
[0.16.2]: https://github.com/wslkit/skrog/compare/v0.16.1...v0.16.2
[0.16.1]: https://github.com/wslkit/skrog/compare/v0.16.0...v0.16.1
[0.16.0]: https://github.com/wslkit/skrog/compare/v0.15.1...v0.16.0
[0.15.1]: https://github.com/wslkit/skrog/compare/v0.15.0...v0.15.1
[0.15.0]: https://github.com/wslkit/skrog/compare/v0.14.0...v0.15.0
[0.14.0]: https://github.com/wslkit/skrog/compare/v0.13.1...v0.14.0
[0.13.1]: https://github.com/wslkit/skrog/compare/v0.13.0...v0.13.1
[0.13.0]: https://github.com/wslkit/skrog/compare/v0.12.0...v0.13.0
[0.12.0]: https://github.com/wslkit/skrog/compare/v0.11.0...v0.12.0
[0.11.0]: https://github.com/wslkit/skrog/compare/v0.10.0...v0.11.0
[0.10.0]: https://github.com/wslkit/skrog/compare/v0.9.0...v0.10.0
[0.9.0]: https://github.com/wslkit/skrog/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/wslkit/skrog/compare/v0.7.1...v0.8.0
[0.7.1]: https://github.com/wslkit/skrog/compare/v0.7.0...v0.7.1
[0.7.0]: https://github.com/wslkit/skrog/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/wslkit/skrog/compare/v0.5.1...v0.6.0
