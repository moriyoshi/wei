# API compatibility

weid serves two APIs. Both use Incus's response format (a JSON
envelope with `type`, `status` and `metadata`).

| API | Path | Always on? | Purpose |
|---|---|---|---|
| Provisioning | `/wei/1.0` | Yes | What the Vagrant-compatible CLI and the web UI use. The contract is `api/openapi.yaml`, installed as `/usr/share/doc/wei/openapi.yaml`. |
| IncusOS-compatible | `/1.0` | No: `incusos_api: true` | A subset of the IncusOS management API, so `incus admin os` and the Incus web UI's "Incus OS" pages work. |

> **Status.** Pre-release. See [features](features.md).

The provisioning API also serves the machines' graphical screens (a VM's
console, a desktop in any machine) and their WebSocket channels: see
[screens.md](screens.md).

## How to reach them

| From | Provisioning API | IncusOS API |
|---|---|---|
| On the host | Unix socket `/run/wei/api.socket` (`root:incus-admin`, 0660, no token) | Unix socket `/run/incus-os/unix.socket`, normally used only by `incusd` |
| Another machine, or Windows | `https://HOST:8443/os/wei/1.0/...` through `incusd`, with an Incus client certificate. Needs `incusos_api: true` | `https://HOST:8443/os/1.0/...` the same way |
| Browser | `http://127.0.0.1:8460/wei/1.0/...` with a session token, after a login link from `weid ui` | not served |

The browser address is the loopback address and the ones in `ui.public_urls` ([configuration.md](configuration.md#reaching-the-ui-by-another-address)). A
session token is sent as `Authorization: Bearer ...`, or, away from loopback, as `X-Wei-Token` (the header wins when both are there).

`incusd` forwards every `/os/*` request to the IncusOS socket only when the
directory `/var/lib/incus-os` exists. The daemon creates it, with a marker
file of its own, when `incusos_api` is on. Incus must start after that
(the WSL image orders it so). A directory there without the daemon's marker
looks like a real IncusOS, and the daemon then refuses to start.
The daemon refuses to enable `incusos_api` on a real IncusOS host, where it
would clash with `incus-osd`.

## The IncusOS-compatible subset

What is implemented:

- Read: `/1.0`, `applications`, `applications/{name}`, `services`,
  `services/{name}`, `system`, `system/resources`, `system/network`,
  `system/security`, `system/storage`, `system/update`, `debug`,
  `debug/log`, `debug/processes`, `licenses`, `licenses/{name}`.
- Act: `applications/{name}/:start`, `:restart`, `:check-update`, `:stop`,
  `system/update/:check`, `system/:poweroff`, and `PUT applications/incus`
  (what it accepts is limited; an unsupported request is refused).

Other behaviour:

- Every other route that IncusOS has answers **501 not implemented**. A path
  IncusOS does not have answers 404. A client can tell "this host lacks it"
  from "nobody has it".
- `applications/incus/:stop` returns 400, as IncusOS does without a fallback
  listener.
- `system/security` is truthful: no Secure Boot, no TPM, not trusted.
- The reported operating system name is the host's real one from
  `/etc/os-release`, so it is not mistaken for IncusOS.
- Updates are manual only in this version.

## Side effects of IncusOS mode on `incusd`

When `/var/lib/incus-os` exists, `incusd` behaves as it does on IncusOS:

- It refuses to create loop-backed storage pools. The WSL image mounts a
  btrfs image itself and creates the pool from a path (see
  [install-wsl.md](install-wsl.md#storage)).
- OVN, Ceph, LVM and iSCSI are not available.
- `incus network list` depends on `system/network`, which therefore must
  always answer.
- Hairpin handling for NAT-mode proxies is skipped. This product does not use
  NAT-mode proxies.

## Provisioning API rules

- Slow actions return `202` with an operation; follow it at
  `GET /operations/{id}/events` (server-sent events), cancel it with
  `DELETE /operations/{id}`.
- One operation runs per machine at a time; a second request gets `409`.
- Unknown or unsupported fields get `400`, with the JSON pointer of each in
  `metadata.fields`. Nothing is silently ignored.
- The agent API (daemon to guest) is internal and may change without notice.
