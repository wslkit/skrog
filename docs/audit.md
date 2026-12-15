# Audit log

Because Skrog proxies the docker API at the pipe, it can record the
container-affecting calls that actually crossed it — image pulls, container
create / start / stop / remove, exec, and builds — something Docker Desktop
exposes nowhere. Useful for "what did that compose file pull and mount?", and
for security review on a shared or CI machine.

Off by default. Turn it on; it takes effect on the next docker call, with
nothing to restart:

```
skrog config set audit on
skrog audit tail
skrog audit tail --since 30m
skrog audit tail -n 50
```

## Tracing a command

`skrog audit trace` answers "what did *that* just do to the engine?" — run
anything, get a summary of the records written while it ran:

```
skrog audit trace -- act -j build
skrog audit trace -- docker compose up -d
skrog audit --json trace -- gitlab-ci-local test        # machine-readable
skrog audit --raw trace -- ./deploy.ps1                 # the records themselves
```

```
--- skrog audit trace: act -j build (exit 0, 41.2s) ---
  container-create   3
  container-start    3
  exec-start         1
  image-pull         2
  images:     catthehacker/ubuntu:act-latest, node:20
  containers: act-build-1a2b, db
```

It is the trace for opaque CI YAML — see exactly which images a pipeline pulls
and which containers it starts, locally, before pushing — and for auditing a
script you did not write. The traced command's exit code is propagated, so
`skrog audit trace -- make test` fails exactly when `make test` does.

Two honest limits: attribution is **by position in the log** (everything
appended after the command started), so concurrent docker use during the run is
included; and audit must already be on (it refuses with the recipe otherwise,
rather than restarting the engine behind your back).

## What a record looks like

One JSON line per call, written to `audit.log` in the state directory
(rotated):

```json
{"time":"2026-09-09T12:00:00.000Z","action":"image-pull","method":"POST","path":"/v1.44/images/create","image":"nginx:latest","status":200,"ms":812}
{"time":"2026-09-09T12:00:03.100Z","action":"container-create","method":"POST","path":"/v1.44/containers/create","name":"web","status":201,"ms":18}
{"time":"2026-09-09T12:00:03.200Z","action":"container-start","method":"POST","path":"/v1.44/containers/web/start","container":"web","status":204,"ms":140}
```

Recorded actions: `image-pull`, `image-push`, `image-build`, `container-create`,
`container-start` / `-stop` / `-kill` / `-restart` / `-pause` / `-unpause`,
`container-remove`, `exec-create`, `exec-start`, `volume-create`,
`network-create`. Everything else (the `/_ping` and `/containers/json` polls
docker makes constantly) is dropped, so the log stays meaningful.

A call from a distro wired with `skrog wsl-integrate` carries `"origin"`, the
distro's name, for example `"origin":"Ubuntu"`. A call from Windows has none.
The name is what the distro's relay reported: it tells you which of your own
distros a call came from, and is not a security boundary, since any process of
yours could claim any of your distros. Calls from a distro wired with
`--raw-socket` never reach the audit log at all.

## Windows Event Log

The same records can go to the Windows Event Log, so Windows Event Forwarding,
Defender for Endpoint, Sentinel and any SIEM agent that reads the Event Log
collect them with no log shipper ([#585](https://github.com/wslkit/skrog/issues/585)):

```
skrog config set audit.eventlog on
```

It is independent of `audit`: the file, the Event Log, both, or neither. It is
followed live, like `audit`.

Entries are in the **Application** log under the source **Skrog**. The message
is the record itself, the same JSON line `audit.log` would hold, so a query
parses it the way it parses the file. In Sentinel, for example:

```kusto
Event
| where Source == "Skrog" and EventID between (100 .. 599)  // registered source; see below
| extend r = parse_json(RenderedDescription)
| project TimeGenerated, Computer, EventID, action = r.action, image = r.image, reason = r.error
```

A call the policy gate refused is logged at **warning** level under its own
ID, the action's ID plus 400, with the rule and reason in `error`. Everything
else is informational. The IDs are a contract: they do not change meaning, and
a new action gets a new ID.

| Action | ID | Denied |
|---|---|---|
| `image-pull` | 100 | 500 |
| `image-push` | 101 | 501 |
| `image-build` | 102 | 502 |
| `container-create` | 110 | 510 |
| `container-start` | 111 | 511 |
| `container-stop` | 112 | 512 |
| `container-kill` | 113 | 513 |
| `container-restart` | 114 | 514 |
| `container-pause` | 115 | 515 |
| `container-unpause` | 116 | 516 |
| `container-remove` | 117 | 517 |
| `exec-create` | 120 | 520 |
| `exec-start` | 121 | 521 |
| `volume-create` | 130 | 530 |
| `network-create` | 131 | 531 |

ID 199 (599 when denied) is any action newer than this table, so a record is
never dropped for want of an ID. ID 1 is not an audit record: it is the
supervisor's own warnings and errors, which go to the same source.

**Registering the source.** Writing needs no administrator rights, but Event
Viewer renders an entry cleanly only when the source is registered, which
writes `HKLM` and so needs elevation. `skrog install` registers it when run
elevated. Otherwise, register it once from an elevated Windows PowerShell 5.1
(`New-EventLog` is not in PowerShell 7):

```powershell
New-EventLog -LogName Application -Source Skrog
```

Unregistered, every entry still holds the full record and forwarders still
collect it, but Event Viewer opens it with "the description for Event ID ...
cannot be found". `skrog doctor` warns about that while `audit.eventlog` is on.

The fields are the file's fields. Image digests and bind mounts are not in
either, because a record is built from the request line and query string only
(see [Privacy](#privacy)). Policy changes and engine upgrades are not audit
records yet.

**Who can read it, and who can write it.** Turning this on changes who can
see your records, and the log can't prove a record came from Skrog.

- **Every local user can read it.** `audit.log` lives in your own state
  folder. The Application log is readable by any account that signs in to the
  machine, so on a shared machine the other users can see your image names,
  container names and the reasons the policy refused your calls. Leave
  `audit.eventlog` off where that matters.
- **Any process can write under the Skrog source**, without elevation, with
  any ID, including the 500s a "policy denied" rule fires on. So a record
  under source Skrog with ID 510 isn't proof that Skrog refused anything.
  From 0.16.3 each record carries the SID of the account Skrog runs as: Event
  Viewer shows it as the record's **User**, and forwarders collect it as
  `UserName` in Sentinel's `Event` table or `Security/UserID` in forwarded
  XML. Filter on that, and a record another account wrote no longer matches.
  A process running as the same user can still write records that look like
  Skrog's; the log is evidence, not a boundary, like the rest of this page.

## Privacy

An event is derived from the request **line and query string only** — never the
request body. Credentials, build contexts, environment variables and mount
payloads are never written. That is why a `container-create` shows the name (a
query field) but not the image or mounts (body fields).

## Notes

- The setting is followed live: the supervisor opens the log when you turn it
  on and closes it when you turn it off, both on the next docker call.

  > An earlier version read the setting once when the supervisor started and
  > told you to run `skrog restart`. That did not work — `restart` bounces
  > the engine, not the supervisor that holds the setting — so turning the
  > audit log on produced no error and no log. Fixed in
  > [#202](https://github.com/wslkit/skrog/issues/202); the worst way for
  > a security feature to fail is the way you cannot see.
- Records are best-effort: a write failure never blocks or fails the docker
  command being proxied.
- It pairs with the policy engine ([#120](https://github.com/wslkit/skrog/issues/120)):
  every allow/deny decision there becomes one audit record here.
