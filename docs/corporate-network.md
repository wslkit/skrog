# Corporate networks

The most common "works at home, breaks at work" failure: behind a TLS-inspecting
proxy, `docker pull` fails with an x509 / certificate error because the engine
does not trust the corporate root CA. Skrog fixes that, opt-in.

```
skrog config set network.import-host-cas on     # trust the host's roots
skrog config set network.proxy http://proxy.corp:8080
skrog config set network.no-proxy internal.corp,10.0.0.0/8
skrog restart                                    # applies the above
```

`skrog doctor` flags the classic mistake — a proxy set without CA import — before
you hit the x509 error.

## Following the Windows proxy

On a laptop that moves between office and home, or whose proxy comes from a
setup (PAC) script, a fixed URL is wrong half the time. Let the engine follow
Windows instead:

```
skrog config set network.proxy system
skrog restart
```

At every engine start Skrog reads the proxy settings in Settings > Network &
internet > Proxy (the same ones your browser uses):

- **Manual proxy**: used as is. Its bypass list becomes `NO_PROXY`: `*.corp`
  becomes `.corp`, `10.*` becomes `10.0.0.0/8`, and `<local>` becomes
  `localhost,127.0.0.1`. Entries `NO_PROXY` has no way to say, such as `*corp*`,
  are left out and named in the supervisor log.
- **Setup script, or "Automatically detect settings"**: Windows runs the script
  for Docker Hub (`registry-1.docker.io`) and the engine uses that answer. A
  script that sends different registries to different proxies can't be expressed
  as one proxy; the Docker Hub answer wins. Auto-detection that finds no script
  falls back to the manual proxy, or to none, as Windows does. A setup script
  that can't be downloaded leaves the engine without a proxy, and `skrog doctor`
  says so.
- Your own `network.no-proxy` is added after the Windows bypass list.

`skrog config get network.proxy` prints what `system` means right now, and the
supervisor log records what each start used.

**It is read at engine start.** After moving networks, `skrog restart` picks up
the change; a running engine keeps the proxy it started with.

**A proxy on Windows' own loopback** (`127.0.0.1`, the usual shape of a VPN
client's or security agent's local proxy) is reachable from the engine only with
[mirrored networking](vpn.md). Under the default NAT networking, `127.0.0.1`
inside WSL is the engine's own distro, so Skrog starts the engine without a
proxy rather than one that fails every pull, and says why in the log. The
engine's traffic still leaves through Windows, where such agents do their work.

`skrog doctor` compares the two: it warns when Windows uses a proxy and the
engine has none or a different one.

### Proxies that need a login

Skrog doesn't authenticate to a proxy itself. For an NTLM or Kerberos proxy, run
a local proxy that does, such as [px](https://github.com/genotrance/px), and
point the engine at it. px listens on Windows' loopback, so either use mirrored
networking, or start px listening on all interfaces and set `network.proxy` to
the Windows host's address as WSL sees it.

## What each does

- **`network.import-host-cas`** — reads your Windows host's trusted root CA store
  (both LocalMachine and CurrentUser `Root`; **no elevation** — it's a readable
  store) and installs those roots into the engine's trust store on every start.
  This is what lets the engine pull through a proxy that re-signs TLS with a
  corporate root. Nothing silent: it is off by default, opt-in, and logged.
- **`network.proxy`** / **`network.no-proxy`** — set `HTTP_PROXY` / `HTTPS_PROXY`
  / `NO_PROXY` for dockerd, so its registry pulls go through your proxy.
  `localhost` and `127.0.0.1` are always bypassed.
- **Registry mirrors / insecure registries** are the engine `daemon.json` keys
  from [`skrog config set engine.*`](../README.md): `engine.registry-mirrors`,
  `engine.insecure-registries`.

## Notes

- These are re-read at **every engine start**, so `skrog restart` applies a
  change and a rootfs re-import (reinstall) keeps one. They configure dockerd
  itself, which is why they need the engine to come back rather than taking
  effect mid-flight.

  > They used to be captured once when the supervisor started, which meant
  > `skrog restart` re-applied whatever was set at logon and silently ignored
  > anything you had changed since. Fixed in
  > [#202](https://github.com/wslkit/skrog/issues/202).
- The proxy affects the **engine's** pulls. Containers and builds that need a
  proxy still take it the usual way (build args / a container's own env).
- Trusting the host CA store is a real trust decision — it means the engine
  accepts the same roots your machine does. That is exactly what a corporate
  TLS-inspecting proxy needs, and why it is opt-in.

## See also

- [vpn.md](vpn.md) — the other half of "works at home, breaks at work": a VPN
  that clamps the MTU or hijacks DNS. `skrog doctor` recognizes the common
  clients and prints the fix.
