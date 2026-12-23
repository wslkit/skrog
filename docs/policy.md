# Admission control

A local, scriptable guardrail on the docker API. Skrog already sits in the
request path — every `docker` call crosses the named-pipe bridge — so it can
refuse a container this machine's owner has ruled out, before the engine ever
sees it.

```
skrog policy show                       # the rules in effect
skrog policy check                      # validate the file without applying it
skrog policy test create-body.json      # judge one request, and say why
```

## Two layers, and only one of them is yours

Rules come from two files:

| | Where | Who can write it |
| --- | --- | --- |
| **Machine** | `%ProgramData%\skrog\policy.yaml` | must be owned by `Administrators` or `SYSTEM`, or it is refused — see [what it is not](#what-it-is-not) |
| **You** | `policy.yaml` in the state dir (`skrog policy show` prints the path) | you |

They merge with one rule: **the user layer may only tighten.** You can forbid
more than the machine does. You cannot permit anything it forbids.

```
$ skrog policy show
machine rules: C:\ProgramData\skrog\policy.yaml  (deployed machine-wide; you cannot loosen these)
  deny --privileged
  bind mounts only from: C:\work

your rules: C:\Users\you\AppData\Local\Skrog\policy.yaml
  images must be pinned by digest

in effect (machine rules, tightened by yours):
  deny --privileged
  bind mounts only from: C:\work
  images must be pinned by digest
```

Most machines have no machine file, and on those nothing above changes: one
file, one layer, as before.

### How the merge works

- **Deny rules OR.** A machine `deny-privileged: true` cannot be un-denied.
- **`deny-capabilities` unions.** Both lists are forbidden.
- **Allow-lists intersect**, which is the subtle one. An allow-list is a
  *permission*, so tightening means keeping fewer entries: a user entry
  survives only if the machine layer already permitted it.

That last point is worth an example, because "intersect" is not quite set
intersection. With machine `allow-bind-sources: [C:\work]`:

| Your file says | In effect | Why |
| --- | --- | --- |
| nothing | `C:\work` | the machine's |
| `C:\work\proj` | `C:\work\proj` | it is *under* a machine root, so it was already permitted |
| `D:\other` | `C:\work` | nothing you asked for was permitted, so you get the machine's list |

A tightening step never produces an *empty* allow-list, because empty means
"no restriction" — the one value that grants more than it looks like.

## What it is not

**Not a security boundary against a local ADMINISTRATOR.** They can edit the
machine file, or uninstall Skrog. Nothing here survives someone who owns the
box outright.

**Not a boundary against a standard user either.** This section used to claim
the opposite — that a standard user "cannot write to `%ProgramData%\skrog`,
cannot loosen what is there, and cannot make `skrog policy show` lie about
it." That was wrong on every clause, and it is the kind of wrong that matters,
because it is the sentence a security team would have relied on:

- **The directory is not administrator-only by default.** `C:\ProgramData`
  ships with `BUILTIN\Users:(CI)(WD,AD)` and `CREATOR OWNER:(OI)(CI)(IO)(F)`,
  so on any machine where an administrator has not already created
  `ProgramData\skrog`, a standard user can create it first and own it outright.

  **Skrog checks the owner now and refuses the file if it fails.** A machine
  file not owned by `Administrators` or `SYSTEM` is not merged, and
  `skrog policy show` says so and why:

  ```
  machine rules: C:\ProgramData\skrog\policy.yaml  REFUSED
    ignored because it is owned by CONTOSO\alice, not by Administrators or SYSTEM.
  ```

  The owner, not the full DACL. The hole above is an *ownership* one — `CREATOR
  OWNER` grants Full Control because the user owns the object — so the owner
  answers it. A DACL walk would also catch "an administrator created it and then
  granted Users write", which is a misconfiguration rather than a bypass, and a
  hand-written ACE walker that gets an edge case wrong fails a correctly
  deployed fleet silently.
- **The location can be redirected.** `SKROG_MACHINE_POLICY_DIR` overrides it,
  and the supervisor runs as the ordinary user, who owns their own environment
  block. `setx` is enough.

  This is still true, and it is now **reported** rather than silent. Pointing
  the variable at a directory with no `policy.yaml` used to be
  indistinguishable from a machine that never had fleet policy; `skrog policy
  show` now says which one you are looking at:

  ```
  machine rules: none found
    SKROG_MACHINE_POLICY_DIR redirects the machine layer to C:\Users\me\empty,
    which holds no policy.yaml.
  ```

  A redirected location that *does* hold a trusted file is legitimate — a fleet
  may keep `ProgramData` elsewhere — and is reported too, because the variable
  is also the cheapest way to retire the layer and a reader deserves to know
  which they are looking at.
- **The gate is not the only route to the engine.** The distro is registered in
  the user's own WSL installation, so `wsl -d <distro> -u root` reaches
  `/var/run/docker.sock` with nothing in the way. `skrog proxy
  --no-path-translation` serves the pipe with the HTTP layer, gate included,
  switched off. `skrog wsl-integrate --raw-socket` shares the engine socket
  at `/mnt/wsl/<distro>/docker.sock`, mode `0666`, to every distro of yours
  for as long as any distro is integrated that way. The default integration
  goes through the gate, and with no raw-socket integration there is no share.

What the machine layer honestly is: **tamper-evident fleet configuration,
enforced at the pipe.** It stops a user from casually loosening the rules by
editing their own `policy.yaml` — which is the realistic accident on a managed
laptop — and `skrog policy show` tells you what is in force. It does not stop
someone who sets out to get around it. Treat it as configuration management,
not as access control. The tracking issue for closing the gaps above is
[#418](https://github.com/wslkit/skrog/issues/418).

**Not a rule language.** No Rego, no expressions. The vocabulary is small and
fixed so a reader can tell at a glance what is forbidden — which is most of
the value of writing a policy down.

## The rules

They live in `policy.yaml` in the state dir (`skrog policy show` prints the
path). A missing file means no rules, which is the default state of a machine
nobody has configured.

```yaml
deny-privileged: true                 # refuse --privileged, on run and exec
deny-added-capabilities: true         # refuse any --cap-add
deny-capabilities: [SYS_ADMIN]        # ...or only these
deny-host-namespaces: true            # refuse --network/--pid/--ipc/--uts/--userns/--cgroupns=host
allow-bind-sources:                   # bind mounts may only come from here
  - C:\work
allow-registries:                     # images may only come from here
  - registry.example.com
  - "*.internal"
require-digest: true                  # images must be pinned by digest
deny-unattributable-builds: true      # refuse `docker build` while the above is set
deny-unattributable-images: true      # ...and an image this machine has no record of
deny-devices: true                    # refuse --device, --device-cgroup-rule, --gpus
allow-devices:                        # ...or allow only these
  - skrog.dev/gpu                     #    a CDI kind: every skrog.dev/gpu=... device
  - gpus                              #    --gpus
deny-unconfined: true                 # refuse --security-opt seccomp/apparmor/systempaths=unconfined
deny-engine-socket: true              # refuse mounting the engine's socket
```

A rule set that means "nothing gets out of the container" needs more than
`deny-privileged`. `--device /dev/sda` hands over the engine VM's disk,
`--security-opt seccomp=unconfined` removes the syscall filter, and
`-v /var/run/docker.sock:/var/run/docker.sock` hands over the engine itself, from
which a container can start a privileged one directly and never meet this gate.
Until [#581](https://github.com/wslkit/skrog/issues/581) none of those was judged.
The closed set is:

```yaml
deny-privileged: true
deny-added-capabilities: true
deny-host-namespaces: true
deny-devices: true          # or allow-devices, to keep the GPU
deny-unconfined: true
deny-engine-socket: true
```

Changing the file takes effect on the **next container create** — no
restart, nothing to reload. Creating the file for the first time works the
same way, and deleting it removes every rule.

> An earlier draft read the file once when the supervisor started and told you
> to run `skrog restart`. That was wrong twice: `restart` bounces the engine,
> not the supervisor that holds the rules, so the advice did not work even
> when followed — and a policy file written after the supervisor started
> installed no rules at all. Both were found by running a real
> `docker run --privileged` against a machine that had just been told to deny
> it, and watching it succeed.

### Notes that matter in practice

**`deny-capabilities` is spelling-insensitive.** `SYS_ADMIN`, `sys_admin` and
`CAP_SYS_ADMIN` are the same capability; a rule that only caught one spelling
would be trivially bypassed.

**`allow-bind-sources` matches path prefixes at a boundary.** `C:\work` allows
`C:\work\proj` but not `C:\workshop`. Case and separators do not matter, so
`c:/work` is the same root. **Named volumes are not binds** — `-v myvol:/data`
carries only a name at create time, so this rule does not apply to it.

**From a `wsl-integrate` distro, the distro's own paths are judged as
`\\wsl.localhost\<distro>\...`** (#656). `docker run -v ~/proj:/src` in Ubuntu
mounts Ubuntu's `/home/you/proj`, which from Windows is
`\\wsl.localhost\Ubuntu\home\you\proj`, so that is what this rule sees and what
you write to allow it. Paths that mean the engine's from any distro, `/mnt/...`
(including your drives as `/mnt/c`), `/dev`, `/proc`, `/sys` and the docker
socket, are judged as typed, as before. `deny-engine-socket` therefore refuses
`-v /var/run/docker.sock:...` from a distro, but not `-v /:/host`, which there is
the distro's root and holds no engine socket. A `local` volume whose `device` is
the distro's own path is judged the same way. Symlinks in such a path are
followed first, inside the distro, and the file they lead to is what is judged: a
rule has to name the real path, and a link to the docker socket is refused as the
socket.

> **But a volume that names a host path is judged as one.** A `local`-driver
> volume *can* point at a directory:
>
> ```
> docker volume create -d local -o type=none -o o=bind -o device=/mnt/c/secrets esc
> ```
>
> `POST /volumes/create` was not judged at all until
> [#419](https://github.com/wslkit/skrog/issues/419), so that volume — and any
> container later mounting it — reached a directory the rule would have
> refused. The container create that follows carries only the volume's *name*,
> and a name is not a path, so nothing downstream could catch it either.
>
> It is judged now. The `device` is a guest path, so it is mapped back from
> `/mnt/<drive>/...` to Windows form before being compared against the allowed
> roots. Two consequences worth knowing:
>
> - **A device that is not under a Windows drive is refused** — `device=/`,
>   `/etc`, `/var/lib/docker`. They are under no allowed root, and refusing is
>   the point of the rule. From a `wsl-integrate` distro those are the distro's
>   paths, so there a rule naming `\\wsl.localhost\<distro>\...` can allow them.
> - **A third-party volume driver is refused while this rule is in force**,
>   because its options are its own vocabulary and Skrog cannot tell whether
>   they name a host path. Saying "checked" would be a lie. The `local` driver
>   — the default, and what `docker volume create` uses unless told otherwise —
>   is unaffected.
>
> The same options can arrive inside a container create, as
> `--mount type=volume,volume-opt=type=none,volume-opt=o=bind,volume-opt=device=...`,
> and dockerd creates the volume from them. Those are judged the same way
> ([#581](https://github.com/wslkit/skrog/issues/581)).

**`allow-registries` blocks Docker Hub unless you list it.** Docker's own rule
is that the first component of an image reference is a registry only if it
looks like a host, so `ubuntu` and `library/ubuntu` are both `docker.io`. A
bare hostname in the allowlist matches that host on **any port**; write
`host:5000` if you mean only that port. A leading `*.` matches a whole domain.

**`require-digest`** refuses anything without `@sha256:` — including
`ubuntu:24.04`, because a tag can move.

**`allow-devices` entries come in three forms.** A guest path permits itself
and what is under it, so `/dev/dri` permits `/dev/dri/renderD128`, but not
`/dev/drix`. A CDI name (`nvidia.com/gpu=all`) permits exactly that device, and
a CDI kind (`skrog.dev/gpu`) every device of that kind. `gpus` permits
`--gpus`, which names a capability rather than a device. For what
`skrog enable-gpu` and `skrog enable-gui` set up, that is:

```yaml
allow-devices: [nvidia.com/gpu, skrog.dev/gpu, skrog.dev/gui, gpus]
```

A `--device-cgroup-rule` is refused whenever either device rule is set. It
grants device *numbers*, including devices that do not exist yet, so no list of
devices can stand for it.

**`deny-unconfined`** refuses `seccomp`, `apparmor` and `systempaths` set to
`unconfined`, `label=disable`, and a seccomp profile whose default action is
to allow. A stricter custom profile is allowed; judging what a profile permits
would be a rule language. It also refuses a create body that sets `MaskedPaths`
or `ReadonlyPaths`, because a list there replaces the engine's protected paths
rather than adding to them. The docker CLI never sends either.

**`deny-engine-socket`** refuses a mount of dockerd's or containerd's socket,
of a directory holding one (`/run`, `/var/run`, `/`), of anything under
`/mnt/wsl`, where the engine socket is shared, and of anything
under `/proc` or the `/dev/fd` and `/dev/std*` links into it, because
`/proc/<pid>/root` is the engine's whole filesystem. Before 0.16.1,
`-v /proc/1/root:/host` got past this rule. It judges the path as written and
does not follow symlinks, so a container that can write to an engine-distro
path could plant a link there for a later one to mount; `allow-bind-sources`,
which refuses engine-distro paths outright, closes that. A Windows named pipe
counts, because the bridge mounts the engine socket for it
([#164](https://github.com/wslkit/skrog/issues/164)). So do volumes whose
`device` is one of those paths, whether made with `docker volume create` or by
a `--mount type=volume` with `volume-opt`. Testcontainers needs the socket for
its Ryuk container, so set `TESTCONTAINERS_RYUK_DISABLED=true` under this rule,
and expect Docker-in-Docker setups that mount the socket to be refused. That is
the rule working.

### Which calls each rule judges

The image rules apply at **pull and push**, not only at container create. That
matters: gating only `create` would stop a blocked image *running* while still
letting it be *fetched onto the machine*, which is not what either rule says.

| rule | judged on |
|---|---|
| `deny-privileged` | `create` / `run`, **`exec`** |
| `deny-added-capabilities`, `deny-capabilities`, `deny-host-namespaces`, `deny-devices`, `allow-devices`, `deny-unconfined` | `create` / `run` |
| `allow-bind-sources`, `deny-engine-socket` | `create` / `run`, **`volume create`** |
| `allow-registries` | `create` / `run`, **`pull`**, **`push`**, **`import <URL>`** |
| `require-digest` | `create` / `run`, **`pull`** |
| `deny-unattributable-images` | `create` / `run` |

`deny-privileged` applies to `docker exec --privileged` as well as to `docker run`
([#581](https://github.com/wslkit/skrog/issues/581)). It used to be judged only at
create, so an exec into a container the rule had allowed got the same thing a
privileged container gets, for that process.

`allow-registries` also refuses **`docker import <URL>`**, whatever the host.
The engine downloads that file itself and turns it into an image, so it is an
image entering the machine from outside any registry. Matching the host against
the list would let `https://registry.example.com/anything.tar` through as if it
were a pull, so the host isn't consulted. `docker import file.tar`, where the
client sends a tarball it already has, isn't judged, the same as `docker load`.
The refusal names the URL without its user name, password or query string.
Before 0.16.3, a URL import passed the gate unjudged.

`require-digest` does **not** apply to a push. It exists to stop unpinned images
being *consumed*; a push publishes something you just built, and requiring a
digest there would refuse every ordinary `docker push app:v1`.

> **This is a behaviour change if you already use `allow-registries` or
> `require-digest`.** A `docker pull` that worked before is now refused on both
> backends, at the pull rather than at the container create. That is the rule
> doing what it always said, but it will look new.

### What `allow-registries` does not stop

**A build.** A Dockerfile's `FROM` and any `RUN` can reach any registry, and at
the pipe a BuildKit build is an opaque gRPC stream, so a build cannot be
attributed to a registry in advance. `policy.yaml` lets builds through rather
than refusing them.

That is a deliberate default, not an oversight. An administrator's deployed
WSL policy *does* refuse builds while `WSLContainerRegistryAllowlist` is
active — but that policy arrives by GPO against a user who cannot edit it,
where failing closed is the only coherent answer. `policy.yaml` is your own
file: refusing every build on a machine that merely lists its registries would
break working setups to close a hole its author can walk around by editing one
line.

**If you want the strict reading, ask for it:**

```yaml
allow-registries:
  - registry.example.com
deny-unattributable-builds: true
```

`docker build` is then refused outright, with the same reasoning the
administrator's policy applies by default — reached here because you chose it
rather than because we assumed it.

The rule is **inert without `allow-registries`**, and `skrog policy show` says
so rather than letting you believe otherwise:

```
deny unattributable builds — INERT: it needs allow-registries to bite
```

Refusing every build on a machine with no registry restriction would be closing
a hole that is not open.

Worth knowing if you deploy a [machine layer](#two-layers-and-only-one-of-them-is-yours):
the machine can set `deny-unattributable-builds` while a user's own file
supplies the `allow-registries` that makes it bite. That is the intended
outcome — the administrator said "no unattributable builds where images are
restricted", and they are.

**Swarm services.** `POST /services/create`, `/services/{id}/update` and `/swarm/init` run an image
from a TaskSpec this gate does not parse, so they cannot be attributed to a
registry. They are refused only when `deny-unattributable-builds` is on — which
is off by default. Refusing beats parsing a TaskSpec and getting it subtly
wrong, which is how two earlier bypasses happened.

> **Plugins used to be in this list, and should not have been**
> ([#420](https://github.com/wslkit/skrog/issues/420)). `docker plugin install`
> names its registry in the request, so it *is* attributable — and because it
> was lumped in with swarm it inherited the permissive **build** default, so a
> plain `allow-registries` let `docker plugin install evil.example.com/p`
> through. A plugin gets host device and mount access where an image gets a
> container, which made it a worse hole than the build one the default was
> chosen to tolerate.
>
> **`allow-registries` now applies to plugins**, with no opt-in, exactly as it
> does to `docker pull` — including `require-digest` if you have set it. A
> plugin from a listed registry installs as before. A plugin pull that somehow
> names no registry keeps the old conservative treatment rather than passing
> unjudged.

> **A registry mirror used to be in this list, and is not any more**
> ([#421](https://github.com/wslkit/skrog/issues/421)). `skrog cache enable
> --upstream <url>` wires `registry-mirrors` into the engine, and dockerd
> applies those to **every unpinned Docker Hub pull** without changing the
> reference — so a mirror aimed anywhere served that host's content under an
> allowed name, and `allow-registries` passed because the reference was never
> the thing in question.
>
> **The upstream is now judged against the effective allowlist**, and `http://`
> is refused unless `--insecure` is passed. This page argued for two releases
> that it could not happen, on the ground that "a mirror changes where bytes
> come from, not which image was asked for". The premise is true and the
> conclusion did not follow: where the bytes come from is what a registry
> allowlist is *for*. See [registry-cache.md](registry-cache.md#three-things-it-deliberately-does-not-do).

**The network.** This is admission control at the Docker API. A running
container can reach any registry it likes, and `docker load` plus `docker tag`
will launder an image past a reference-based rule
([#343](https://github.com/wslkit/skrog/issues/343)). `deny-unattributable-images`
narrows that last one — see below — but only to the extent that the request
comes through the bridge at all. The rules are a guardrail against mistakes,
which is the claim this page has always made.

### Images this machine has no record of

`allow-registries` judges a **reference**, and a reference is a label anyone can
reattach. `docker load` a tarball, `docker tag` it `registry.example.com/app:1`,
and every reference-based rule passes on bytes that never came from
`registry.example.com` ([#343](https://github.com/wslkit/skrog/issues/343)).

With `deny-unattributable-images` set, Skrog keeps a record of where each image
came from and refuses to run one it has no record of:

```yaml
allow-registries:
  - registry.example.com
deny-unattributable-images: true
```

```
$ docker run registry.example.com/app:1
docker: Error response from daemon: policy refuses registry.example.com/app:1:
this machine has no record of where it came from. An image that was built
locally, loaded from a tarball or imported outside Skrog carries no provenance,
and deny-unattributable-images is set. Pull it from an allowed registry
(registry.example.com), or clear the rule
```

The record is written when a pull **Skrog allowed** completes, keyed by image
ID rather than by reference — so retagging does not create provenance, which is
the whole point.

**What it does and does not buy you.** This is drift protection, not a
boundary. Anyone who can run `wsl -d skrog-engine -u root docker load` talks to
the engine directly, and nothing at the pipe sees it
([#418](https://github.com/wslkit/skrog/issues/418)). What it catches is the
ordinary way images get laundered by accident: a tarball copied off a laptop, a
`docker save` from a machine with different rules, an image left behind by a
setup nobody remembers.

**Images you already had are trusted.** The first time a Skrog bridge starts
with this feature present it records every image already on the machine as
`pre-existing`, once. Without that, turning the rule on would refuse the entire
existing cache. `skrog policy show` reports the split so the trust is visible
rather than implied:

```
image provenance: 41 image(s) recorded — 12 pulled, 29 pre-existing
```

**It is opt-in and inert without `allow-registries`**, exactly like
`deny-unattributable-builds`, and `skrog policy show` says so:

```
deny unattributable images — INERT: it needs allow-registries to bite
```

**It fails open.** If the engine cannot be reached to resolve a reference, or
the record cannot be read, the request is **allowed**. A container that will not
start because a lookup timed out is a worse outcome than an unattributed image
running on a cooperating machine — and unlike the other rules, this one answers
a question that has a legitimate "cannot say".

**It refuses your own builds too, and that is the catch.** The build itself is
not judged — `docker build` runs — but the image it produces has no recorded
origin, so the `docker run` that follows is refused:

```
$ docker build -t app:1 .
=> naming to docker.io/library/app:1     done
$ docker run --rm app:1
docker: Error response from daemon: policy refuses app:1: this machine has no
record of where it came from. ...
```

At the pipe a BuildKit build is an opaque gRPC stream, so there is nothing to
attribute it to — the same reason `allow-registries` lets builds through. This
rule is therefore for machines that **consume** images, not ones that build
them: a CI runner or a locked-down workstation that pulls from one registry and
runs what it pulled. On a developer machine that builds and runs its own
images, leave it off.

(If what you want is builds *refused*, that is `deny-unattributable-builds` —
a different rule with a different answer.)

## What a denial looks like

The bridge answers **403** with the reason, and the docker CLI prints it
verbatim:

```
$ docker run --privileged ubuntu
docker: Error response from daemon: policy denies --privileged: it turns off
container isolation wholesale
```

403 rather than 400 is deliberate: the request is well-formed, this machine
simply will not run it. Every denial is also recorded by the
[audit log](audit.md) when it is enabled.

## Testing a rule set before trusting it

`skrog policy test` judges a container-create body without running anything,
and exits **13** when the rules refuse it — so it can gate a script.

```
$ skrog policy test --rules policy.yaml request.json
DENIED by allow-bind-sources
  policy does not allow bind mounts from C:/secrets (allowed: C:\work)

$ skrog policy test --json --rules policy.yaml request.json
{
  "denied": true,
  "rule": "allow-bind-sources",
  "reason": "policy does not allow bind mounts from C:/secrets (allowed: C:\\work)"
}
```

The body is the JSON the docker CLI POSTs to `/containers/create`.

The [audit log](audit.md) will **not** give you one, and this page used to say
it would: an audit event is derived from the request line and query string
only, **never the body** — deliberately, so credentials and payloads never
reach the log. A `container-create` event carries the name (a query field) and
not the image or the mounts (body fields).

Hand-write the handful of fields your rule cares about; a create body is
mostly optional, and `policy test` judges what is there. `docker inspect` on a
container that already exists is the other source.

## Failure direction

A rules file that will not parse is an **error**, not an empty policy. The
supervisor logs it loudly and runs with admission control **off** rather than
silently enforcing nothing while looking enforced — a guardrail that quietly
fails open is worse than none, because it is believed.

Unknown keys are refused for the same reason: a misspelled rule that silently
does nothing looks exactly like one that works.

```
$ skrog policy check
skrog: policy: yaml: unmarshal errors:
  line 1: field deny-priviliged not found in type policy.Rules
```

Run `skrog policy check` after editing, before restarting.

## Deploying the machine layer

It is one file, so anything that puts a file on a machine will do: Intune, an
Ansible task, a Packer provisioner, Group Policy Preferences, or a line in
your golden-image script. `contrib/` already has
[Ansible and Packer](../contrib/README.md) examples to hang it off.

```powershell
# elevated
$dir = "$env:ProgramData\skrog"
New-Item -ItemType Directory -Force $dir | Out-Null

# Set the ACL explicitly. ProgramData's default gives Users (CI)(WD,AD) and
# CREATOR OWNER full control of what they create, so a directory a standard
# user created first is NOT administrator-only. Skrog refuses a machine policy
# file whose owner is not Administrators or SYSTEM (#418), so the wrong ACL now
# means the layer does not load rather than the user's own rules wearing its
# authority -- but deploying this before anyone runs skrog is still how you get
# a machine layer that works rather than one that is correctly refused.
icacls $dir /inheritance:r `
  /grant "*S-1-5-18:(OI)(CI)F" `
  /grant "*S-1-5-32-544:(OI)(CI)F" `
  /grant "*S-1-5-32-545:(OI)(CI)RX" | Out-Null
$acl = Get-Acl $dir
$acl.SetOwner([System.Security.Principal.SecurityIdentifier]"S-1-5-32-544")
Set-Acl $dir $acl

Set-Content "$dir\policy.yaml" @'
deny-privileged: true
deny-host-namespaces: true
allow-registries:
  - registry.example.com
'@
```

The SIDs are used rather than names so the snippet works on a non-English
Windows: `S-1-5-18` is SYSTEM, `S-1-5-32-544` Administrators, `S-1-5-32-545`
Users (read + execute, which is what every user needs to have the rules
applied to them).

Check it before you ship it to a fleet — `skrog policy check` validates a file,
and `skrog policy test` judges a real request against the *effective* rules:

```powershell
echo '{"Image":"ubuntu","HostConfig":{"Privileged":true}}' | skrog policy test -
# DENIED by deny-privileged
```

A machine file that does not parse is an **error**, not an empty layer: a typo
in a deployment must not quietly turn into an unenforced machine. The
supervisor keeps the rules that were working and says so.

### Settings: defaults and locks

The machine file can also pin `skrog config` settings, under a `config:`
section that only the machine file may carry
([#657](https://github.com/wslkit/skrog/issues/657)):

```yaml
deny-privileged: true

config:
  defaults:            # used when the user has not set the key
    idle-timeout: 20m
  locked:              # wins over whatever the user set
    network.publish-scope: loopback
    install.verify-signature: "on"
    network.proxy: system
```

Any key `skrog config set` takes is allowed, spelled and validated the same way,
except `autostart`, which is a registry entry rather than a stored value. A key
resolves, lowest first: the built-in default, the machine default, the user's
own value, the machine lock.

- `skrog config set` on a locked key refuses and names this file. Setting the
  locked value itself is allowed, so a `skrog.yaml` that agrees with the fleet
  still applies cleanly.
- `skrog config` marks locked keys and machine defaults, and `skrog config
  get` says so on stderr. `skrog policy show` counts them.
- A user's own value for a locked key is kept, not deleted: lifting the lock
  gives it back.
- The supervisor picks up a changed machine file the way it picks up a changed
  `config.json`; settings that configure the engine land on its next start.
- An unknown key, a bad value, or a key under both `defaults` and `locked` is
  an error, for the same reason a misspelled rule is.

The owner check above applies here too: a file the machine layer refuses
locks nothing. The limits under [What it is not](#what-it-is-not) apply
unchanged — this stops a developer changing a fleet setting by accident, not
one who sets out to.

A `config:` section in your own `policy.yaml` is an error: locking your own
settings would mean nothing. Use `skrog config set`.

### Settings from the registry (Group Policy)

The same defaults and locks can come from the registry, which is where Group
Policy, Intune and similar tools write:

```text
HKEY_LOCAL_MACHINE\Software\Policies\Skrog\Config\Defaults
HKEY_LOCAL_MACHINE\Software\Policies\Skrog\Config\Locked
```

Each value's name is a `skrog config` key and its data the value, as a string
(`REG_SZ`; a `REG_DWORD` is read as its decimal):

```powershell
# elevated
$k = 'HKLM:\Software\Policies\Skrog\Config\Locked'
New-Item $k -Force | Out-Null
New-ItemProperty $k -Name 'network.publish-scope' -Value 'loopback' -PropertyType String -Force
New-ItemProperty $k -Name 'install.verify-signature' -Value 'on' -PropertyType String -Force
```

- Both sources may be used at once. For the same key **the registry wins**,
  the way other Group Policy-managed products behave, and a lock in either
  source beats a default in the other.
- Only administrators can write below `HKLM\Software\Policies`, so this
  source needs no owner check, and `SKROG_MACHINE_POLICY_DIR` does not move
  it. It is the stronger of the two.
- A refusal from `skrog config set` names the registry key or the file the
  lock came from, and `skrog policy show` counts how many came from the
  registry. The supervisor picks up registry changes live, as it does for the
  file.
- The same rules apply as for the file: an unknown key, a bad value, a key
  under both `Defaults` and `Locked`, or a value that is not a string or a
  number is an error.

The admission rules above are still read from the file only.

### The Group Policy template (ADMX)

[`admx/`](https://github.com/wslkit/skrog/tree/main/admx) holds
`skrog.admx` and `en-US/skrog.adml`, an Administrative Template that writes
exactly the registry values above. It appears as **Computer Configuration >
Administrative Templates > Skrog**, with two folders: **Locked settings** and
**Default settings**. Each has one policy per setting. Enabled writes the value
you choose; Disabled or Not Configured removes it, which hands the setting back
to the user (or to the built-in default).

To use it, take the two files from the release tag you deploy, so the template
matches the binaries:

- **A domain:** copy `skrog.admx` to the Central Store,
  `\\<domain>\SYSVOL\<domain>\Policies\PolicyDefinitions\`, and
  `skrog.adml` to its `en-US\` subfolder. Group Policy Management Editor then
  shows the Skrog folder in every GPO.
- **One machine** (`gpedit.msc`): copy them to `%WINDIR%\PolicyDefinitions\`
  and `%WINDIR%\PolicyDefinitions\en-US\`, elevated.
- **Intune:** import `skrog.admx` and `skrog.adml` as an imported
  Administrative Template (Devices > Configuration > Import ADMX), then create
  a profile from it.

The template offers the settings a fleet is most likely to pin: network
reach (`network.publish-scope`), proxy and certificate trust, image signature
verification, audit logging, idle stop, emulation, GPU and GUI access, disk
warnings and automatic pruning. Every other `skrog config` key can still be
set through the registry directly, as above. A test
(`internal/config/admx_test.go`) checks every policy in the template against
the values `skrog config set` accepts, so the template cannot offer a value the
machine layer would refuse.

How far this is tested, plainly: the template is well-formed, every string
and presentation it references exists, and the test above checks what it
writes. It has not yet been loaded into `gpedit.msc` or tried against a real
domain. If it misbehaves in either, please open an issue; the registry values
above work without it.

## Scope today

Judged: `POST /containers/create` (where `--privileged`, capabilities,
namespaces, binds and the image reference all arrive), `POST /images/create`
(pull, and import from a URL) and `POST /images/{name}/push` — see the rule table above for which
rule applies where. With `deny-unattributable-builds` set, the build endpoints
(`/build`, `/session`, `/grpc`) and the other calls that carry no attributable
image reference are refused too.

Also judged: `POST /volumes/create`, when `allow-bind-sources` is set — a
`local`-driver volume can name a host path through its driver options, and the
container create that follows carries only the volume's name
([#419](https://github.com/wslkit/skrog/issues/419)).

Also judged: `POST /plugins/pull` and `/plugins/{name}/upgrade`, against
`allow-registries`, because a plugin names the registry it comes from
([#420](https://github.com/wslkit/skrog/issues/420)).

Also judged: `POST /containers/create` a second time, against the provenance
record, when `deny-unattributable-images` is set
([#343](https://github.com/wslkit/skrog/issues/343)). The record itself is
written after a successful `POST /images/create`, and lives in
`image-provenance.jsonl` in the state dir.

Not judged: the swarm and service endpoints, which run an image from a
TaskSpec this gate does not parse and so are refused only when
`deny-unattributable-builds` is on.

Every listener that serves the engine applies all of this — the supervisor's
pipe, `skrog serve` and `skrog proxy` — for the reason
[#257](https://github.com/wslkit/skrog/issues/257) gives: a rule that stopped
at one listener would not be the rule the operator wrote.

Resource caps on an unset container — the one *mutating* rule in the original
proposal — are deliberately not implemented: mutating a user's request
silently deserves its own review, and every rule here refuses rather than
edits.
