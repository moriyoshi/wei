# Tailscale: the API

The requests, fields, states and errors for programs. Read the [overview](tailscale.md) first. To open the **web UI** from your tailnet, which is another matter, see [Through your tailnet](configuration.md#through-your-tailnet).

## The API

Under `/wei/1.0`, on the daemon's Unix socket (`/run/wei/api.socket`) or with a login of the web UI. The contract is
in `openapi.yaml` (tag `tailnet`); [the API page](api-compat.md) says how to reach it.

| Request | Answers |
|---|---|
| `GET /tailnet` | The overview, always (`200`), also when the feature is off: `configured` (the feature is on), `locked` (`on` or `off` when `tailscale.enabled` in the configuration file settles it), `service_error` (why the daemon could not start the program's service), `program` (`connected`, `last_seen`), `tailnet` (the network's name once a device joined), `problems`, `machines`. |
| `PUT /tailnet` | Turn the feature on or off, at run time. Body `{"enabled": true}`; answers the overview. On: the daemon opens the narrow socket and starts the program's service; off: stops it and closes the socket (devices keep their keys; machines stay chosen). `409` `tailnet_locked` when the configuration file settles it; `403` `insecure_origin` over plain http away from loopback. Only from a signed-in web session or the Unix socket (an MCP token reaches only `/mcp`). The `tailnet` event follows. |
| `GET /environments/{env}/machines/{machine}/tailnet` | The machine's membership. A machine that is not a member answers `200` with `enabled: false` and `state: off`. `404` for a machine that does not exist. |
| `PUT /environments/{env}/machines/{machine}/tailnet` | Make it a member, or change how. Body: `incoming_only` (false), `dns` (true), `ssh` (false), `follow_recreate` (false); **no other field is accepted** (`400`, naming it). The body replaces the settings. Answers at once, with `state: pending`. |
| `DELETE /environments/{env}/machines/{machine}/tailnet` | Take it off. `200` also when it was not a member. |
| `GET /tailnet/auth-key` | Whether an auth key is kept: `auth_key_set` only. Never the key. `409` `tailnet_off` when the feature is off. |
| `PUT /tailnet/auth-key` | Keep a key. Body `{"auth_key": "tskey-auth-..."}`. `400` naming `auth_key` for a key of another form; `403` `insecure_origin` over plain http away from loopback; `429` `too_many_attempts` after five a minute. The key is not logged or echoed. |
| `DELETE /tailnet/auth-key` | Remove the kept key (`200` also when none). Devices that joined stay. |
| `GET /environments/{env}/tailnet/auth-key` | Whether the environment has a key of its own: `auth_key_set`, `ephemeral`, `set_at`, `held` (the host program has it) and `tailnet`. Never the key. `404` for an environment that does not exist. |
| `PUT /environments/{env}/tailnet/auth-key` | Give the environment a key. Body `{"auth_key": "tskey-auth-...", "ephemeral": false}`; the same refusals as the host-wide key (`400`, `403` `insecure_origin`, `429`), and `503` with code `program_away` when the host program does not take it (nothing is kept). Answers when the program has stored the key. |
| `DELETE /environments/{env}/tailnet/auth-key` | Remove it (`200` also when none). Devices that joined stay. |
| `PUT /environments/{env}/tailnet/members` | Put every machine of the environment on the tailnet with one set of settings, as one operation. Body `{"settings": {"incoming_only": false, "dns": true, "ssh": false, "follow_recreate": false}, "include_future": false}`; the settings are those of the single-machine route (no other field). Answers `200` with `results`, one per machine (`machine`, `ok`, `member` when done, `error` with `code` and `message` when not, e.g. `machine_not_created`): some may fail and the others are done; a stopped machine is done (`halted`). `include_future: true` also keeps the settings as the environment's **default**, so a machine added or made again later joins with them; false ends a default. The answer has `default` when one is kept. Same rules as the single-machine route (a person, not an MCP token). `404` for an environment that does not exist, `409` `tailnet_off`. |
| `DELETE /environments/{env}/tailnet/members` | Take every member of the environment off, and end its default. The answer has `results` as above. |
| `DELETE /environments/{env}/tailnet/default` | End the default only; machines stay as they are (`200` also when none). |
| `GET /events` | A `tailnet` event (the overview) after the first state of the stream and after each change. |

```
curl --unix-socket /run/wei/api.socket -X PUT \
  -d '{"incoming_only": false, "dns": true, "ssh": true}' \
  http://localhost/wei/1.0/environments/shop/machines/web/tailnet
```

A machine in the answer has: `environment`, `machine`, `enabled`, `state`, `node` (the name asked for), `assigned` (the name the
network gave; **use this one**), `ip4`, `ip6`, `incoming_only`, `dns`, `ssh`, `follow_recreate` (always present), `dns_status`
(`systemd-resolved`, `not set: ...`, or `none` when `dns` is false), `message`, `enabled_at`, `key` (`environment` or `host`: the key the device registered with, once it has) and `tailnet` (the name of its network). The overview also has `environment_keys`, one entry for each environment that has a key of its own, and `environment_defaults`, one for each environment that puts machines added later on the tailnet (`environment` and `settings`, the four settings with their values).

The overview has `auth_key_set` as well (the key file is there).

Errors: `409` with `code` `tailnet_off` (the feature is not turned on in the daemon's configuration; the message says how) or
`machine_not_created` (run `up` first); `404` no such machine; `400` an unknown or invalid field, with its name. A machine whose agent
is too old, or that is a Windows machine, is not refused: its state is `link_down` and `message` says why.

---

Other pages: [overview](tailscale.md), [setting it up](tailscale-setup.md), [machines on the network](tailscale-machines.md), [SSH and SFTP](tailscale-ssh.md), [from the web UI](tailscale-web.md), [the `tailnet` command](tailscale-cli.md), [the API](tailscale-api.md), [troubleshooting, limits and security](tailscale-troubleshooting.md).
