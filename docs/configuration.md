# Settings

The daemon reads one file, `/etc/wei/config.yaml`. The package installs it with every key commented out at its
default, so you only write down what you change.

- Every key is optional. An unknown key is an error, and the daemon says which one.
- Restart the service after editing: `sudo systemctl restart weid`. Machines keep running.
- On a package upgrade, `apt` keeps your edited file and puts the new one next to it
  ([install.md](install.md#upgrade-remove-purge)).
- In the WSL image the file is the same; the image's own choices are in [install-wsl.md](install-wsl.md).



| Key | Default | Meaning |
|---|---|---|
| `incusos_api` | `false` | Serve the IncusOS-compatible API. This switches `incusd` into IncusOS mode, which disables some of its features. Leave it off on a normal host. See [api-compat.md](api-compat.md). |
| `bootstrap` | `false` | Create the pool, bridge and default profile on first start. Needs `storage.path`. Never touches an existing setup when off. |
| `storage.pool` | empty | Pool for new machines. Empty means the pool of Incus's default profile. |
| `storage.path` | empty | The new directory in which `bootstrap` creates the pool, as an absolute path (for example on a btrfs mount). Required when `bootstrap` is on, ignored otherwise. |
| `forward_address` | `127.0.0.1` | Where forwarded ports listen. |
| `agent.auto_update` | `true` | The daemon replaces a machine's old guest agent by itself. `false`: only `up`, `agent update` and "Update now" do. A machine's `agent_auto_update` in the Vagrantfile overrides it. See [guest-agent.md](guest-agent.md). |
| `agent.update_over_network` | `true` | Guest agents may fetch their own update from the daemon, over the bridges the daemon created (port 8470 on the bridge's gateway address; signed; read only). `false`: the daemon does not listen for it. See [guest-agent.md](guest-agent.md#updates-over-the-network-on-by-default). |
| `ui.listen` | `127.0.0.1:8460` | Web UI address. Loopback IPs only. Empty turns the UI off. |
| `ui.public_urls` | empty | Other addresses at which the web UI is reached: an SSH tunnel on another port, a reverse proxy, HTTPS in front, a tailnet name (Tailscale on the host, with `tailscale serve`). A list of `http` or `https` URLs, each a host and an optional port. See [Reaching the UI by another address](#reaching-the-ui-by-another-address). |
| `ui.terminals.detach_minutes` | `10` | How long a web terminal that nobody looks at is kept (1 to 1440; 0 means 10). See [web-terminal.md](web-terminal.md). |
| `ui.terminals.max` | `8` | How many web terminals may run in all (1 to 64; 0 means 8). |
| `ui.terminals.max_per_machine` | `4` | How many may run on one machine (1 to 32; 0 means 4). |
| `tailscale.enabled` | not set | Settles the [Tailscale feature](tailscale.md) in the file: `true` is on at every start, `false` is off, and the API, the command and the web UI can't change either. Not set: a person turns it on and off (`wei tailnet on`, the Tailnet page), and it is off until then. See [tailscale-setup.md](tailscale-setup.md#settings-of-the-daemon). |
| `tailscale.manage_service` | `true` | The daemon starts and stops the host program's systemd service with the feature. `false` leaves the program to you. |
| `tailscale.authkey_file` | `/etc/wei/tailscale.authkey` | Where the auth key is, for the daemon to check that it is there and that others cannot read it. An absolute path. |
| `metrics.disabled` | `false` | Stops the sampler of what machines use: Incus's metrics are not read and no series are kept. |
| `metrics.interval_seconds` | `15` | The time between samples (5 to 300; 0 means 15). With many machines the sampler takes longer, so that Incus spends the same small share of a processor on it. |
| `logs.store` | `auto` | What keeps the logs of machines. `auto` uses the store program of the package `wei-logs` when its socket (`logs.socket`) exists, looked at when logs are first used and again whenever a call finds it missing, so installing or removing the package needs no restart; without it the logs API answers 503 "not installed" and how to install it. `remote` always asks for that program. `off` keeps no logs: the logs API answers 501 and nothing is read from any machine. `memory` is for trying it out: the records are lost when the daemon stops. Other values are refused. Logs are off for every machine until a person or the Vagrantfile turns them on (see [logs.md](logs.md)). |
| `logs.socket` | `/run/wei-logd/logd.sock` | Where the store program listens, for `auto` and `remote`. |
| `logs.memory_scan_budget` | `0` | For `logs.store: memory` only, for tests: a search looks at that many records at a time and answers with what it found (even nothing) and a next page, as the store program does when a search runs out of time. 0 means no limit. |
| `logs.retention_hours` | `168` | How long records are kept (1 to 8760; 0 means 168, seven days). For `logs.store: memory`; the store program of `remote` has its own limit, set in `/etc/wei/logd.env`. |
| `logs.max_mib` | `512` | The most the store holds in all, each machine having a share so that a noisy one can't push out the others (16 to 1048576; 0 means 512). For `logs.store: memory`; the store program of `remote` has its own limit, set in `/etc/wei/logd.env`. |

## Example

```yaml
# /etc/wei/config.yaml
storage:
  pool: fast            # new machines go to this Incus pool
ui:
  terminals:
    detach_minutes: 30  # keep a web terminal for half an hour after the last page left
metrics:
  interval_seconds: 30  # sample less often
```

## Reaching the UI by another address

For a tailnet address with `tailscale serve`, see [Through your tailnet](#through-your-tailnet).

The daemon accepts a request only if its `Host` is a loopback name (`127.0.0.1`, `localhost`, `[::1]`) with the port of
`ui.listen`. This is what stops a web page on another site from using the UI through your browser (DNS rebinding), so it
is not turned off, but widened: `ui.public_urls` lists the other addresses that are yours.

```yaml
ui:
  public_urls:
    - http://localhost:9000                    # ssh -L 9000:127.0.0.1:8460 HOST, on the computer with the browser
    - https://proxy.example:8443               # a reverse proxy with TLS in front
    - https://devbox.example.ts.net            # Tailscale on the host, with `tailscale serve`
```

Each entry must be an absolute URL with the scheme `http` or `https`, a host (a name, or an IP address; an IPv6 address
in brackets) and perhaps a port. A path (other than `/`), a query, a fragment, user information and `*` are refused,
and so is an entry that repeats another after the host is written in lowercase and the port of the scheme (80, 443)
is dropped. A name with non-ASCII letters is written in punycode. The daemon says which entry (`ui.public_urls[1]`) and why.
Two entries with the same host and port and different schemes are refused too, because a request can't tell them apart.
`ui.public_urls` needs `ui.listen` to be set. Changes take effect when the daemon starts, like every other setting.

The rules, for an entry:

| Request | Accepted when |
|---|---|
| `Host` | it is a loopback name with the listener's port (as without `public_urls`), or it is the host of an entry. The port may be left out when it is the scheme's default (`devbox.example.ts.net` and `devbox.example.ts.net:443` are both the entry `https://devbox.example.ts.net`). A different port is another address. |
| `Origin`, if there is one | it is exactly the origin of the entry that the `Host` named, scheme included (`https://devbox.example.ts.net`; an `http://` page on that host is refused), or `http://` plus the `Host` for the loopback listener. |
| the terminal and the screen | the same, and the `Origin` must be there. |
| `/mcp` | the same `Host` and `Origin` rules, and the bearer token as always: see [mcp.md](mcp.md#from-another-computer). |

A login link works only at the address it was made for, and the session it starts is accepted only at that address: a link
for `https://devbox.example.ts.net` is refused (and spent) at `localhost:9000` or at `127.0.0.1`, and the other way
round. Terminal tickets are bound the same way. Cookies are not used.

The daemon never reads `X-Forwarded-Host`, `X-Forwarded-Proto` or `Forwarded`: what counts is the `Host` the client sent.
A reverse proxy must pass it on (nginx: `proxy_set_header Host $host;`; Caddy and `tailscale serve` do), and must forward
WebSocket upgrades. The proxy may terminate TLS: the daemon itself speaks plain HTTP to it on the loopback listener.
Anything that can reach the loopback port can be a proxy, so the proxy, not the daemon, decides who may reach the page;
the login link and its token still stand between a visitor and the API.

`wei ui` (or `weid ui`) prints the link at the first entry, and a second link for the loopback
address on the standard error. `--url URL` makes the link for the entry you name (it must be in the list, or loopback).

### Behind a tunnel or an identity-aware proxy

A VS Code port forward or a Microsoft dev tunnel (`https://NAME-8460.REGION.devtunnels.ms`, private or public), and an
identity-aware proxy (Google Cloud IAP, Cloudflare Access, oauth2-proxy, Pomerium, Azure App Proxy) all work the same way:
list the proxy's `https` address and open the link for it.

```sh
weid ui --public-url https://NAME-8460.REGION.devtunnels.ms      # on HOST; or put it in ui.public_urls
```

What the web page does so that it works:

- **The proxy's cookie.** A private tunnel and most identity-aware proxies recognise the browser by a cookie of their own,
  and answer a call without it themselves (`401`, or a `302` to the identity provider). On any address that is not a loopback
  name the page sends same-origin cookies with its calls (a terminal or a screen is a WebSocket, which carries them
  anyway). On loopback it still sends none. The daemon sets no cookie and ignores every cookie it is sent; they are never logged.
- **The token is not in `Authorization`.** Google IAP and others read `Authorization: Bearer ...` as *their* credential and
  refuse or strip one they don't know. Away from loopback the page sends the session token in `X-Wei-Token`;
  the daemon accepts either (that header wins when both are there, because a proxy may add an `Authorization` of its own).
  A program that calls the API from behind such a proxy can use the header too. `/mcp` accepts the same header for an MCP
  token: put it in the client's header settings if the proxy owns `Authorization`.
- **A tunnel that rewrites `Host`.** A dev tunnel sends the daemon `Host: localhost:8460` (Microsoft documents this default)
  and keeps the browser's `Origin`. That works when the tunnel's address is listed: the page sends its own address in
  `X-Wei-Origin` with every call (a same-origin `GET` has no `Origin`), and for a request that reaches the daemon
  under a loopback `Host` that address, or the browser's `Origin`, decides which listed address the request is for, so the login
  link, session and terminal tickets must be the ones made for it. Only a listed address whose host is not a loopback name
  counts (`http://localhost:9000` does not), and nothing but your own list is believed.
- **A proxy's answers are told from the daemon's.** A `401` or `403` that is not the daemon's JSON error, or a redirect to
  a sign-in page (the page asks for redirects not to be followed), is shown on the sign-in page as the proxy's: "refused the
  request (it asked for: tunnel)" or "wants you to sign in again". Reload the page to sign in to the proxy again; the
  daemon's session is kept.
- **Identity headers are ignored.** `X-Goog-Authenticated-User-Email`, `X-Goog-Iap-Jwt-Assertion`,
  `Cf-Access-Authenticated-User-Email`, `X-Forwarded-User` and the like never log anyone in: the login link stays the only
  way in, so the proxy's sign-in and the daemon's link are two locks. Using the proxy's identity as the login (verifying its
  signed token) is not supported.
- `X-Forwarded-*` are never believed; they are shown in the log and on the refusal page.

The limits: the proxy has to pass the browser's `Origin` on (a proxy that replaces it makes the login fail with the reason on
the sign-in page, and the log shows what arrived), forward WebSocket upgrades, and
let the page's own requests through (an anti-phishing page of a tunnel is shown once for a page load, not for the
page's calls). An AI client reaching `/mcp` through an identity-aware proxy needs the proxy's credentials too (Cloudflare
Access service tokens, IAP programmatic access with a service-account token in `Proxy-Authorization`, or a tunnel
with anonymous access), and its MCP token in `X-Wei-Token` or `Authorization`; or use a tunnel instead.

If the page does not open or the sign-in fails, the page itself says which rule refused it and what address it is at (the
address is not allowed: add it with `--public-url`; the page's origin is not the address the request reached; the link was
made for another address; used, expired a number of seconds ago, or never made by this daemon run; or the proxy refused).
The daemon logs each refusal once a minute per kind (`web UI request refused` and `login refused`, with the rule, the
`Host`, `Origin` and `X-Forwarded-*` it saw and the addresses it accepts):

```sh
journalctl -u weid | grep -E "web UI request refused|login refused"
```

### Public URLs for a while

To accept an address without editing the file, add it when you need it:

```sh
ssh -L 9000:127.0.0.1:8460 HOST             # on the laptop
weid ui --public-url http://localhost:9000    # on HOST
```

The URL is accepted for `--ttl` (default 1 hour, at most 24 hours; `--ttl 4h`), the link it prints works at that address,
and running the command again for the same URL sets a new expiry and makes a new link, without ending the sessions that
are open. When it expires, or is removed with `weid ui --remove-public-url URL`, the address is refused and
the sessions that were started at it end, and the screens and terminal connections they opened close. (A terminal that
the UI keeps stays and can be opened again from another session.) `weid ui --list-public-urls` shows the
entries with their expiry. They are checked like those of the file, at most 16 are kept, and they are in memory only: a
restart forgets them. A program can do the same on the Unix socket with `POST`, `GET` and `DELETE` on
`/wei/1.0/public-urls`; the call sets the expiry and returns it, so it can be repeated to renew an address.

### Through your tailnet

With [Tailscale](https://tailscale.com/) that you run yourself, the web UI can be opened from any other device of your tailnet
at an address such as `https://devbox.example.ts.net`. This uses Tailscale's own `tailscale serve` in front of the daemon and
the setting `ui.public_urls`; the daemon needs nothing else.

The web UI listens on loopback only, and accepts other addresses only when you list them (this section). `tailscale serve`
is a reverse proxy that ends TLS, so it is one of those cases.

#### On a Linux host

1. Install Tailscale on the host and join your tailnet (see Tailscale's own instructions for your system), then check the
   device's name in `tailscale status`.
2. Serve the web UI's port. The port is the one of `ui.listen`, `8460` by default:

   ```sh
   tailscale serve --bg 8460
   ```

   (Use `sudo` if Tailscale says you may not.)

   Tailscale needs HTTPS certificates to be enabled for your tailnet; if they are not, the command tells you how, and waits.
   It prints the address, `https://DEVICE.TAILNET.ts.net`. `tailscale serve status` shows what is served, and
   `tailscale serve reset` removes it. The command's flags are Tailscale's: `tailscale serve --help` is the authority.
3. Tell the daemon about that address, in `/etc/wei/config.yaml`:

   ```yaml
   ui:
     public_urls:
       - https://DEVICE.TAILNET.ts.net
   ```

   and restart it: `sudo systemctl restart weid` (machines keep running). Or, to try it first, add the address for a
   while without editing the file:

   ```sh
   weid ui --public-url https://DEVICE.TAILNET.ts.net
   ```

   It is accepted for one hour (`--ttl` changes that, up to 24 hours) and is forgotten when the daemon restarts.
4. The command prints a login link at that address. Open it on the other device within a minute: it works once. The session it
   starts lasts 12 hours, and is bound to that address.

To get a new link later, run `weid ui` (with `--url https://DEVICE.TAILNET.ts.net` when you want the link for the
tailnet address; without it the link is made for the first entry of `ui.public_urls`).

#### On Windows with WSL

If Tailscale runs on **Windows**, which is what Tailscale recommends for WSL 2 (running it on Windows and inside the
distribution at once makes traffic from the distribution fail), serve the distribution's port from Windows:

```powershell
tailscale serve --bg http://127.0.0.1:8460
```

Then list the address in `ui.public_urls` inside the distribution, as above, and restart the daemon there. What lets Windows
reach `127.0.0.1:8460` in the distribution depends on WSL's networking mode (`%UserProfile%\.wslconfig`, section `[wsl2]`):

| Mode | What it takes |
|---|---|
| **NAT** (the default) | Nothing: `localhostForwarding` is on by default, and makes a port that a program in the distribution listens on at `localhost` reachable from Windows as `localhost:port`. Do not set it to `false`. |
| **Mirrored** (`networkingMode=mirrored`, Windows 11 22H2 or newer) | Nothing more: Windows and the distribution connect to each other with `127.0.0.1`. `hostAddressLoopback` is for reaching one by an address assigned to the other, and is not needed here. The Hyper-V firewall rule that Microsoft describes is for connections coming into the distribution from the network, not for Windows' own `localhost`. |

A change of `.wslconfig` takes effect only after WSL has stopped completely. `wsl --shutdown` does that, and **stops every
distribution**, so do it when that is acceptable. The distribution must be running (and not idle-stopped) for the tailnet address
to work: see [install-wsl.md](install-wsl.md).

If you install Tailscale **inside** the distribution instead, follow the Linux steps above in it, with systemd on. Do not run it
there and on Windows together.

#### What the daemon sees

From Tailscale's source (`ipn/ipnlocal/serve.go`), for a proxy to a local port or address, `tailscale serve` passes the client's
`Host` and `Origin` on unchanged, adds `X-Forwarded-Host`, `X-Forwarded-Proto` and `X-Forwarded-For`, and adds identity headers
(`Tailscale-User-Login`, `Tailscale-User-Name` and others) for requests from users. So the daemon normally sees the tailnet
name as `Host`, which is why that name must be in `ui.public_urls`. If a Tailscale version sent `Host: localhost:8460` instead,
the daemon still accepts the request when the page's own address (which the page sends along) is listed, as it does behind a dev
tunnel ([the section above](#behind-a-tunnel-or-an-identity-aware-proxy)). You need not tell the two cases
apart.

The daemon ignores every identity header, `X-Forwarded-*` too. Tailscale says who the person is to Tailscale; to the daemon,
**only the login link** is the way in. Anyone on your tailnet who can reach the address still needs a link, and links can only
be made by someone who can use the daemon's socket (the `incus-admin` group on the host).

#### Do not use Funnel

`tailscale funnel` makes a service **public on the internet**, with no tailnet in front of it. Do not use it for the web UI: the
sign-in link is the only lock, and the web UI is root-equivalent on the host. The daemon would accept a Funnel address if you
listed it in `ui.public_urls` (it cannot tell), and that is your choice and your risk. Tailscale also uses one port for either
Serve or Funnel, whichever command ran last.

#### AI clients over the tailnet

An AI client on another device can use the daemon's MCP address, `https://DEVICE.TAILNET.ts.net/mcp`, because `/mcp` follows the
same listed addresses as the web UI. It needs an MCP token, which you make on the host
(`wei mcp token create --environment NAME`); the URL that the command prints is the loopback one, so write the
tailnet address in the client's settings. `/mcp` answers only while a token exists. See [mcp.md](mcp.md#from-another-computer).

#### If it does not work

The sign-in page says which rule refused the request and at which address the page is, and `journalctl -u weid`
has one line per refusal (once a minute for each kind):

```sh
journalctl -u weid | grep -E "web UI request refused|login refused"
```

| Reason | Usual cause here |
|---|---|
| `host_not_allowed` (403) | The tailnet name is not in `ui.public_urls`, or has a different port, or the daemon was not restarted after the edit. |
| `origin_not_allowed` (403) | The page's origin is not the entry that its `Host` named: an `http://` entry for an `https://` address, or the entry is written differently. |
| `token_origin_mismatch` | The link or session was made for another address (for example the loopback one). Run `ui --url https://DEVICE.TAILNET.ts.net`. |
| `login_expired`, `login_used`, `login_unknown` | A link works once and for one minute; `unknown` also means the daemon was restarted since. Make a new one. |

If the page does not load at all, check `tailscale serve status` on the machine that serves, and that the daemon listens
(`ui.listen`, `systemctl status weid`).

## Where to read more

| Setting | Page |
|---|---|
| `incusos_api` | [api-compat.md](api-compat.md) |
| `ui.terminals.*` | [web-terminal.md](web-terminal.md) |
| `ui.public_urls` | [web-ui.md](web-ui.md#from-another-computer), [mcp.md](mcp.md#from-another-computer) |
| `metrics.*` | [usage.md](usage.md) |
| `tailscale.*` | [tailscale-setup.md](tailscale-setup.md#settings-of-the-daemon) |
| `logs.*` | [logs.md](logs.md#the-store-package) (traces and metrics use the same store and limits: [telemetry.md](telemetry.md#how-long-it-is-kept)) |
| `bootstrap`, `storage.path` | [install.md](install.md) and, on WSL, [install-wsl.md](install-wsl.md#storage) |
