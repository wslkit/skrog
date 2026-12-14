# VPNs

A corporate VPN is the second "works at home, breaks at work" failure after a
TLS-inspecting proxy ([corporate-network.md](corporate-network.md)). The tunnel
clamps the path MTU or hijacks DNS, and the symptom is maddeningly indirect:
`docker pull` hangs partway, or a container cannot resolve a hostname — with
nothing that points at the VPN.

`skrog doctor` recognizes the common VPN clients from your active network
adapters and prints the settings that fix egress through the tunnel:

```
skrog doctor
...
[warn] corporate VPN: a VPN is active (Palo Alto GlobalProtect); container egress
       may need MTU/DNS tuning
  Palo Alto GlobalProtect  (adapter: Ethernet 4)
    recommended engine MTU: 1400
    DNS fallback: 1.1.1.1, 8.8.8.8
    GlobalProtect clamps the tunnel MTU and enforces split DNS; ...
```

Detection reads the adapter's **description** (what the vendor's driver sets,
e.g. `PANGP Virtual Ethernet Adapter`), not its connection name, so a renamed
connection is still recognized. Reading adapters uses `Get-NetAdapter` — a
standard-user cmdlet, **no elevation**.

## Recognized clients

| VPN | Recognized by | Recommended MTU |
| --- | --- | --- |
| Palo Alto GlobalProtect | `PANGP` / `globalprotect` | 1400 |
| Cisco AnyConnect / Secure Client | `anyconnect` / `cisco secure client` | 1300 |
| Zscaler | `zscaler` | 1400 |
| Fortinet FortiClient | `forticlient` / `fortissl` | 1400 |
| OpenVPN | `tap-windows` / `openvpn` | 1400 |
| WireGuard | `wireguard` / `wintun` | 1420 |

## Applying the fix

The strongest fix for a split-tunnel VPN is **mirrored networking**, a global
WSL2 setting that lets every distro share the host's VPN routes and DNS. It lives
in `~/.wslconfig`, and because it affects **every** WSL2 distro on the machine —
not just Skrog's — Skrog never writes it unasked. Ask for it, review the diff,
and say yes:

```
skrog config set wsl.networking-mode mirrored
skrog wsl-config apply
```

That writes these keys, and nothing else in the file moves, apart from older
copies of the same three keys under `[experimental]` (where WSL read them
before 2.0.9), which the diff shows being removed:

```ini
# ~/.wslconfig
[wsl2]
networkingMode=mirrored
dnsTunneling=true
autoProxy=true
```

It needs Windows 11 22H2 or later and WSL 2.0.9 or later (`wsl --version`);
`apply` refuses on anything older, where WSL would ignore the setting. On a
runner, `skrog wsl-config apply --yes` skips the question and changes nothing
when run again. The change takes effect when the WSL VM next starts: `wsl
--shutdown` when nothing else is running, then `skrog start`. To undo it,
`skrog config set wsl.networking-mode nat` and apply again.

If the engine still stalls on large pulls, the remaining lever is the engine's
own MTU. Unlike `~/.wslconfig`, that is Skrog's distro, so there is a command
for it — use the value `doctor` reports:

```
skrog config set engine.mtu 1400
```

It goes into the engine's `daemon.json` as the MTU for the default bridge
network, is checked with `dockerd --validate` before it applies, and rolls back
if the engine will not come back. With two tunnels up at once, `doctor`
recommends the **smallest** clamp, because the larger one still fragments.


Behind a VPN that also inspects TLS (Zscaler especially), the engine must trust
the VPN's root CA as well, or pulls fail with an x509 error before MTU ever
matters:

```
skrog config set network.import-host-cas on
skrog restart
```

## Published ports under mirrored networking

Mirrored networking changes how `docker run -p` has to be plumbed, and Skrog
sets the engine up for it: `engine.userland-proxy` defaults to **false**, so
published ports are plain iptables NAT.

With the userland proxy on (dockerd's own default), a connection from Windows to
`127.0.0.1:<port>` is DNAT'd into the container with its loopback source address
intact — the container answers into its own loopback and the connection hangs,
while `docker ps`, logs and everything else look perfectly healthy (#163).
Turning the proxy off makes dockerd install the `MASQUERADE` rule that fixes the
return path.

Skrog applies the default to installs that predate it, on the next engine
start, and never overrides a value you set yourself:

```
skrog config get engine.userland-proxy     # false
skrog config set engine.userland-proxy on  # your choice wins from then on
```

The one thing the userland proxy still does better is publishing on an address
the NAT path cannot see; if you need that, turn it back on and reach containers
by their IP instead.

### Loopback ports reached from inside the engine

The reverse direction is a second problem. Here the connection to a port
published on `127.0.0.1` is opened inside the WSL VM, most often by dockerd
itself, which reaches [`skrog cache`](registry-cache.md) at
`http://127.0.0.1:5000`. Mirrored mode routes all TCP and UDP to `127.0.0.1`
out to Windows through policy rules. Packets arriving on WSL's own interfaces
are exempt, but container bridges aren't. The request reaches the container,
and its reply, rewritten back to `127.0.0.1`, is sent to Windows instead of
the waiting socket. dockerd times out on the mirror and pulls from Docker Hub
directly, or crawls through the cache at about one request every 30 seconds
(#592).

On every engine start, Skrog marks connections opened inside the VM to
`127.0.0.0/8` and routes their replies locally, ahead of WSL's rules. Windows'
own localhost connections aren't marked, so their replies still go back to
Windows. The rules carry the comment `skrog #592`:

```
iptables -t mangle -S | grep 'skrog #592'
ip rule | grep 'fwmark 0x100000/0x100000'
```

They are VM-wide, like all WSL2 networking: every distro shares the same
kernel, and `wsl --shutdown` clears them. Outside mirrored mode they change
nothing, because the kernel's own first rule already routes these replies
locally.

### Loopback ports reached from Windows

A port published on `127.0.0.1` only (`docker run -p 127.0.0.1:8080:80`) is
the safe way to publish something meant for this machine alone, and tools do
it for you: `docker model install-runner` publishes its API on
`127.0.0.1:12434`. Under mirrored networking, Windows could not reach such a
port, though `-p 8080:80` worked (#597).

For every port published on `127.0.0.1`, Docker adds a rule that drops packets
addressed to it unless they arrive on `lo`, so other hosts on the network can't
route to the loopback address. Under mirrored mode, Windows' own localhost
connections arrive on `loopback0`, WSL's link to the Windows host's loopback,
so that rule dropped them too.

On every engine start, Skrog accepts loopback traffic arriving on `loopback0`
ahead of Docker's rules. Only this machine reaches `loopback0`; traffic from
the network still arrives on `eth0` and is still dropped. The rule carries the
comment `skrog #597`:

```
iptables -t raw -S PREROUTING | grep 'skrog #597'
```

Outside mirrored mode there is no `loopback0`, so the rule never matches.

## Docker networks on the VPN's addresses

dockerd puts the default bridge on `172.17.0.0/16` and carves compose networks
out of `172.18`–`172.31` and `192.168`. Corporate VPNs and LANs use the same
private ranges, and WSL's own NAT network can land there too. When a docker
network overlaps one of them, the engine sends traffic for those hosts to its
own bridge. A container can't reach the VPN host, every docker command still
works, and nothing says why: "it works off the VPN".

`skrog doctor` compares every docker network's subnet with Windows' routes and
names each overlap. macvlan and ipvlan networks are skipped: they sit on a real
network by design, so sharing its range is the point.

```
[warn] docker networks vs. Windows routes: 2 docker network(s) overlap a network Windows routes to
         bridge (172.17.0.0/16) overlaps 172.16.0.0/12 on "PANGP Virtual Ethernet Adapter"
         app_default (172.18.0.0/16) overlaps 172.16.0.0/12 on "PANGP Virtual Ethernet Adapter"
       fix: give new networks a range nothing else uses: `skrog config set
            engine.default-address-pools 10.201.0.0/16:24`; for the default bridge,
            `skrog config set engine.bip 10.202.0.1/24`.
```

The ranges it suggests are ones that overlap nothing on this machine; with
`10.0.0.0/8` routed, it suggests ranges high in `192.168` instead. Both
settings are engine settings, validated like the others, and `config set`
restarts a running engine to apply them. A network that already exists keeps its subnet until it is
recreated, so run `docker compose down` and `up` for a compose project.

## Why the global settings stay advisory

`skrog doctor` names the VPN and shows the exact settings rather than applying
them, because the effective fix (`~/.wslconfig`) is global to your WSL
environment. That is a change you should make deliberately, seeing the diff:
`skrog wsl-config apply` shows it and asks. It is not one a `docker` wrapper
should make behind your back.

The engine's own settings are a different matter: `engine.mtu` and `engine.dns`
change only Skrog's distro, so those are commands rather than advice. The line
is ownership — Skrog configures what it owns and tells you about the rest.

The MTU and DNS values are conservative starting points; a particular
deployment's tunnel overhead may want a lower MTU still.
