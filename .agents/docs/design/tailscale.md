# Tailscale: reaching machines, and publishing their services

> **Status: a plan, with a trial first.** Nothing of this is in the product. The
> facts about Tailscale are from its documentation, read on 2026-12-17 (links at
> the end). What is marked *to find out* decides whether we build it, and how.

## What it is for

1. `ssh web-shop` from any device of the user's tailnet opens a shell in the
   machine `web` of the environment `shop`.
2. A service in a machine can be opened from the tailnet, and only from there.
3. A service in a machine can be published on the internet with Tailscale Funnel.

Nothing is installed in the machine for it, and the machine needs no SSH server,
no key and no reachable address.

## The shape

A separate program, `wei-tailscale`, runs as its own systemd unit
next to the daemon. It uses Tailscale's Go library (`tsnet`, BSD-3-Clause), which
lets a program join a tailnet as a device of its own, in user space: no
`/dev/net/tun`, no route and no firewall rule on the host.

- **One tailnet device per enabled machine**, named `<machine>-<environment>` (the
  name Tailscale settled on is shown, as it may add a number). Access rules in the
  tailnet then work per machine.
- **A separate program, not part of the daemon**, because the library is large,
  talks to the internet, and handles traffic from outside, and a fault in it does not
  stop the daemon. It was also a separate *package* ("who does not use it does not
  install it"); since 2026-12-19 it is in the main package, off until a person turns
  it on (see the journal entry of that day for why).
- **A narrow door to the daemon.** The normal socket is as good as root, so this
  program does not get it. It gets a socket of its own, on which the daemon offers
  only: the list of enabled machines, a shell in one of them, and a connection to a
  port that a person has enabled. Everything else is refused by the daemon, not by
  the program's good behaviour. It runs as its own user.

```
tailnet device --WireGuard--> wei-tailscale --own socket--> weid --agent--> machine
internet --Funnel relay------^
```

### SSH

`tsnet.Server.ListenSSH` accepts Tailscale SSH: the tailnet's rules say who may
connect and as which user, and whether they must sign in again ("check mode").
The session opens the shell that the web terminal opens.

- The user name asked for must be one that the machine's settings allow; by default
  that is the machine's normal user only. `root` has to be allowed explicitly, both
  by us and by the tailnet's rules.
- *To find out:* what works over such a listener beyond a shell: a command
  (`ssh web-shop uname`) with its exit status and separate error output, window
  size, signals, `scp` and `sftp`, port forwarding, agent forwarding, and VS Code's
  remote mode. What doesn't work is refused with a message, not left hanging.

### Ports

A connection to a port goes through the guest agent, which dials the port on the
machine's own loopback. So services that listen only on `127.0.0.1` work, and the
host never uses an address that a guest reports. TCP only. A port is enabled one by
one; there is no "all ports".

This needs a new kind of connection in the daemon and the agent. It is useful
without Tailscale as well.

### Funnel

- Public ports are 443, 8443 and 10000 only, always with TLS, on a name under
  `ts.net`; the certificate comes from Let's Encrypt through Tailscale. The feature
  is in beta and has a bandwidth limit that can't be changed. Public DNS can take up
  to ten minutes.
- The tailnet's policy must allow it (`nodeAttrs: funnel`), and HTTPS must be on. We
  read the refusal and say what to change; we never change the tailnet's policy.
- **Only a person publishes.** It takes a confirmation that names the machine, the
  port, the address and the words "public on the internet". It is not in the
  Vagrantfile and not an MCP tool, so a project or an AI client can't do it. It ends
  by itself (default 8 hours, at most 30 days), when the machine is destroyed, and
  with one click.
- As long as anything is public, every page of the web UI says so.
- A public name appears in certificate transparency logs, so machine and environment
  names become public. The confirmation says that.

## Joining the tailnet

- The user creates a key in Tailscale's console and stores it on the host with a
  command that reads it from standard input or asks for it. It never goes through
  the web UI, the API's answers, a log, a command line or the project.
- Best is an OAuth client that may only create keys for one tag (for example
  `tag:wei`): devices then belong to the tag and not to a person, and the
  tailnet's rules can name them. *To find out:* signing in by link for one person
  without a key.
- A device's state (its node key) is kept in a folder of the program, mode 0700. A
  destroyed machine's device logs out. Machines that come and go use ephemeral
  devices, which Tailscale removes by itself.

## In WSL

Tailscale advises against running it in Windows and in WSL at the same time:
Tailscale packets sent from WSL over the tailnet connection of Windows don't fit.
It also raises the MTU of WSL's interface itself when it finds 1280. A user space
node changes no interface, and its packets go to the internet, not to the tailnet of
the host, so it may not be affected. *To find out*, on a computer with Tailscale on
Windows. Our design does not depend on WSL in either case; if it fails there, it is
documented for that image.

WSL also stops an idle distribution, and then nothing in it can be reached.

## Dangers

| Danger | Answer |
|---|---|
| Someone in the tailnet gets a shell they shouldn't | Off by default, per machine; the tailnet's own rules; our list of users; every connection is recorded with who and when |
| Something is published by accident | Confirmation, expiry, a standing notice; not available to projects and AI clients |
| The program is attacked from outside | Own user, systemd confinement, the narrow socket, no guest data as paths or addresses |
| A guest attacks through the connection | It sees a plain TCP connection; nothing it sends is interpreted by us |
| The library changes or breaks | Pinned version; only this program depends on it |
| The key leaks | Standard input only, mode 0600, a key limited to one tag; the docs say how to revoke it |

## The trial

In a copy of the tree, with nothing in the release. It answers, with measurements:

1. Size of the program, and memory with 1, 5 and 20 devices.
2. SSH: the list above, item by item, with OpenSSH's own client.
3. A port through the agent: a service on the machine's loopback, throughput, many
   connections, a half-closed connection.
4. A daemon restart, a machine's stop and start, the network going away.
5. The refusals: a user not allowed, a port not enabled, a machine not enabled.

A control server from Tailscale's own test suite, on this computer, stands in for
the tailnet, so no account is needed. Funnel, HTTPS certificates, check mode and the
question about WSL need the user's tailnet, and come after, with a key that the user
stores on the machine.

Then we decide: build it, build only a part, or describe how to install Tailscale in
a machine by hand. The likely order: ports through the agent, SSH, private
ports, the web UI, Funnel.

## Findings of the trial

Done on 2026-12-17 in a copy of the tree (`build/ts-trial/tree`, not in Git; the
release tree was not touched), with `tailscale.com` v1.106.7 (the newest stable
one; go.mod gets it and about 80 more `require` lines, of which 30 modules are
compiled into the program and the daemon does not have them: see the licences
below). The stand-in for the tailnet is Tailscale's own `testcontrol` plus its
DERP and STUN test helpers, on 127.0.0.1, in a network namespace whose only way
out is a dummy interface with a sniffer on it. The OpenSSH client is 9.6p1. Two
engines were behind the narrow socket: a test double (a local `bash` on a PTY, a
local dial) for the SSH and tailnet items, and **a real Incus** (the podman
environment, a Debian 13 container) for the daemon/agent/Incus items. Nothing
left the computer: with logtail switched off the sniffer saw only the kernel's
IPv6 router solicitations (see "What goes outside").

What was built in the copy: `internal/narrow` (the narrow socket, server and
client, with tests), `Engine.Exec` and `DialPort` in the Incus engine, a `tcp`
connection kind in the agent (`internal/agent/guest/tcp.go`,
`internal/agent/host/tcp.go`, with tests in `host/tcp_test.go`), the program
`cmd/wei-tailscale`, and a scenario for the podman target (`tailscale_chain.star`, since removed: it used
the trial's flags, and the product's API does not expose ports). The second trial and the work that followed it (a
machine as a full member, enabled by a person through the API and the command line, in a package of its own) are
described in `docs/tailscale.md` (for users) and in the journal.

### What works

| Item | Result | Where it is decided |
|---|---|---|
| Shell (PTY) over SSH | works; Ctrl-C reaches the foreground command and the shell survives; shell exit status is the ssh status | our terminal |
| Window size | works, initial 45x123 and a resize to 30x90 seen in the shell, also on the real Incus | `Terminal` already takes sizes |
| Command, exit status, separate stderr | works (`ssh h 'echo out; echo err >&2; exit 3'` gives status 3, the streams apart), also on the real Incus; needs a non-PTY exec that the daemon did not have (added `Engine.Exec`) | the daemon |
| stdin to end of file | works (`cat | wc -c`, 20 MiB through `cat`, byte for byte, 283 ms on Incus); a command that ends while the client's stdin is still open ends the session at once (needed a fix in the double, not the product) | |
| `ssh -T h` with a script on stdin | works (runs the login shell, status kept) | |
| Signals | works as the SSH signal request (TERM gives 143, INT reaches a `trap` and its status 9 comes back) on the real Incus; needed `ExecIO.Signals` over Incus's control socket | |
| Client vanishes | works once the program watches `Session.Context()`: then the daemon session is closed and the command in the machine dies (checked in the machine, no leftover process) | `tailssh.Session.Context` |
| Wrong user | refused at once with a message and status 1: `user "other" is not allowed on web-shop; allowed: trial` | our policy |
| Stopped machine | refused at once: `machine "web" is not running` for a command, a shell and a port | the daemon |
| Daemon killed during a session | the client gets `the session was cut off before the command ended` and status 1 (a first version exited 0: found by the trial, fixed) | the program |
| `ssh -tt h cmd` (command with a terminal) | **does not work**: refused with a message | the daemon has no "terminal with a command"; small |
| `scp -O` | works only if the machine has `scp`; it is a command over a non-PTY exec | |
| `sftp`, modern `scp` | **did not work in the first trial** ("Connection closed"): the listener has no SFTP, and we refused the subsystem. Since then the subsystem runs the guest's own `sftp-server` (`docs/tailscale.md`) | see below |
| `-L`, `-R`, `-D` | **does not work**: `ListenSSH` serves session channels only (`tsnet/tsnet.go:1387`) | see below |
| Agent forwarding, `SendEnv`/`SetEnv` | **does not work**: no agent channel, environment not passed | same |
| VS Code Remote-SSH | **would not work**, not run (VS Code was not installed). It starts `ssh -T -D port host bash` and feeds a script through stdin (that part works), then needs a forwarded port to reach the server it started: forwarding is not there | same |
| Tailnet SSH rules (`ssh` section, check mode, recording) | **not applied at all** by `ListenSSH`: `ipn/ipnlocal/local.go:157-159` says "The ACL's SSHPolicy is not used". Only the ACL's TCP rule for the port decides who can connect; the rest is our `SSHAuthCallback` | see below |
| Refusal by `SSHAuthCallback` | works, but the client sees status 1 and **no text** (`ssh/tailssh/listen.go:132-135`); to give a reason the program must accept the session and say it itself (the identity is `Session.Peer` and `UserProfile`: `user-2@...` in the test control) | the program |
| Port through the agent, real Incus | works: echo, half-close in both directions (3 MiB, then end of file, then the answer "got 3145728 bytes"), listener on 127.0.0.1 only | agent + daemon |
| Port refusals | not enabled: `port 22 of web-... is not enabled` at once; enabled but nothing listens: `connection refused: nothing listens on port 19009 in web-...` in 76 ms; machine not enabled: 403 naming `machine` | the daemon |
| Many connections | limit of 16 per machine in the host, 24 of 40 refused with a named message; the places come back when connections close | `api.MaxTCPConns` |
| Machine stops (`incus stop`) | a command session, a terminal and an idle port connection all end within 100 ms (exit 137, EOF); the list shows `poweroff`; `incus start`: commands work again 1.9 s later | |
| Daemon restart | new connections fail at once with `the daemon can't be reached: ...`, devices stay up, one warning, "the daemon is back" about 2 s after the daemon is | the program |
| Control server away | open sessions keep running, new connections through a device that is up work; **a restart of the program while control is away leaves the device down** (`Up` blocks) until control is back | tsnet |
| Interactive sign-in by link | works: the program prints `To start this tsnet server, restart with TS_AUTHKEY set, or go to: <url>` (`tsnet.go:1228`) through `UserLogf`; the device comes up when the link is visited (tested with testcontrol `RequireAuth` and `CompleteAuth`); state is kept so no second link after a restart | needs a place to show the link: the log is not enough |
| Auth key | works; a wrong key gives `tsnet.Up: backend: invalid authkey` and the device does not come up; the key from a file is not left in the state folder | |
| Device removal | `LocalClient().Logout` then removing the state folder: "device logged out"; the test control keeps the node, with an expired key (`testcontrol.go` ~1402) | real Tailscale unproven |

### The numbers

Program, `CGO_ENABLED=0`, linux/amd64:

| Build | Size |
|---|---|
| default | 35.9 MB |
| `-ldflags="-s -w"` | 24.7 MB |
| plus `-trimpath` | 24.6 MB |
| plus only `ts_omit_logtail` | 24.4 MB |
| plus 47 `ts_omit_*` tags (list below) | **21.2 MB**, works (SSH command, PTY and port tested) |
| plus another 21 tags (acme, serve, dns, c2n, peerapi, ...) | 19.4 MB, **broken** (nothing came through; not narrowed down which tag; do not use) |
| for comparison: `weid`, stripped | 59.4 MB |

The tags of the 21.2 MB build: `ts_omit_` + logtail, captiveportal, clientupdate,
debug, drive, taildrop, tailnetlock, portmapper, netlog, appconnectors, ace, aws,
bird, capture, cli, completion, conn25, connreject, cloud, doctor, kube, linkspeed,
listenrawdisco, outboundproxy, posture, qrcodes, relayserver, remoteconfig,
runtimemetrics, syspolicy, systray, tap, tpm, webclient, wakeonlan, useexitnode,
advertiseexitnode, advertiseroutes, dbus, networkmanager, resolved, iptables,
syslog, debugportmapper, health, clientmetrics. Funnel needs `serve` and `acme`,
so a build with Funnel is bigger than this one.

Memory, the program with N machines (a tailnet of 3 devices; a real, larger tailnet
holds a bigger network map in each device: **unmeasured**):

| N devices | RSS idle | heap in use | goroutines | all devices up, state on disk | idle CPU |
|---|---|---|---|---|---|
| 1 | 35 MB | 10 MB | 143 | 0.11 s | none measurable |
| 5 | 58 MB | 49 MB | 691 | 0.21 s | none |
| 20 | 193 MB | 238 MB | 2746 | 0.21 s | 1 tick in 10 s |

About 9 MB and 135 goroutines per device. First start, with registration at the
local control server: 0.11 s for 1 and 5 devices, 0.44 s for 20. These start times
are against a control server on the same computer; a real one adds its round trips.

A port, tailnet device to the program to the narrow socket to a local dial (the
test double, same computer, 200 MB):

| Path | Throughput | One-byte round trip, median (p95) |
|---|---|---|
| direct loopback | 897 MB/s | 93 us (137 us) |
| device, program, narrow socket | 393 MB/s | 554 us (659 us) |

So the tailnet leg adds about 0.45 ms and halves the speed. SSH moved 200 MB in
about 2 s (upload) and under 1 s (download), by the clock in whole seconds.

The same service reached on the real Incus (container, 200 MiB echoed, 2000
one-byte round trips), not counting the tailnet:

| Path | Throughput | Round trip, median (p95) |
|---|---|---|
| Incus's own proxy device | 396-410 MB/s | 222-236 us (289-315 us) |
| narrow socket, agent through Incus exec | 202-214 MB/s | 523-559 us (609-643 us) |

The narrow-socket path is about half as fast and about 0.3 ms slower than the proxy
device, because every byte passes the daemon and an Incus exec of the agent. It is
the slower leg: the tailnet leg (above) is faster than it. A command takes 40-91
ms (median 76 ms) from a request to its exit status. A port to a machine that has
none of this (a service on a non-loopback address only) is not reachable this
way, by design.

### What goes outside

- **tsnet uploads logs to Tailscale's log server by default** (`startLogger`,
  `tsnet/tsnet.go:1136`; skipped only in tests or when built without the feature).
  The sniffer saw DNS for `log.tailscale.com` and SYNs to DERP addresses from the
  compiled-in DNS fallback list (`net/dnsfallback`) when it was left on. The
  program calls `logtail.Disable()` (`logtail/logtail.go:965`, a process-wide kill
  switch) before any node starts; or build with `ts_omit_logtail`, which also removes
  the log files in the state folder. `TS_NO_LOGS_NO_SUPPORT` alone does **not** stop
  tsnet's uploads. With logtail off (idle for 25 s, and in the runs of the SSH and port items): only IPv6
  router solicitations left the namespace. The product does not need the upload;
  the program's own log is what we read. Other telemetry (clientmetrics, netlog) is
  local counters or off by the tags above; not separately measured. Contact with
  the real control server and DERP servers of a real tailnet is, of course, the
  point of the program, and unmeasured here.
- The state folder holds `ssh/` (host keys), `tailscaled.state` (node key) and, with
  logtail, log buffers; 0700 is created by tsnet (`tsnet.go:889`).

### Surprises

1. **The tailnet's SSH rules do not apply to `ListenSSH`.** The plan said the
   tailnet decides who may connect and as which user, with check mode. It does not:
   it is the tailnet's TCP rule for port 22, and our callback. Whom to allow becomes
   our setting (by login name or tag of the peer), and check mode and session
   recording are not available through tsnet.
2. **No port forwarding, no SFTP, no agent forwarding** over `ListenSSH`, so also
   no VS Code Remote-SSH. A shell, a command, scp over `scp -O` and nothing more.
3. **A port that no listener serves is not refused: the client waits for its own
   timeout** (15 s here), although the code (`tsnet.go:1325`) says the packet is
   dropped, and a service on the host's own loopback was not reachable through
   the device. I did not find why no reset is sent.
4. **A restart while control is away leaves the device down**; a device that
   was already up keeps working.
5. Without a usable network interface (only `lo`) the control client stays paused
   and `Up` never returns (`awaiting unpause`). A host with no network at all at
   boot will wait, not fail.
6. Logs go to Tailscale by default (above).
7. A disabled machine's removed device comes back as a **new** device on enabling
   again (the test control then lists two); on the real service the old one may
   linger and the new one be named `web-shop-1`: unproven.
8. A refused SSH session by callback is silent.
9. The first idea of a port limit in the agent (16) refused a connection made
   right after another closed, because the agent frees a place a moment after the
   host does; the agent's bound is now twice the host's.

### Our own SSH server (replaces `ListenSSH`, found by the SFTP run)

`tsnet.Server.ListenSSH` serves session channels only and its server has no
subsystem handler, so `sftp` and `scp` got "subsystem request failed" before our
code saw the request, and the unit tests missed it because they did not go
through an SSH server. The program now serves SSH itself
(`cmd/wei-tailscale/sshserver.go`): `tsnet.Server.Listen(":22")` and
`gliderssh.Server` (the library tailssh uses), a host key of its own (ed25519, in
the device's state folder), who is known by `LocalClient().WhoIs` (a peer that does
not resolve is refused with a sentence), the `sftp` subsystem and session channels
only (no port forwarding, no agent forwarding). `TestSSHServer*` go through a real
SSH client against that server object.

### The device's name is a DNS label we make

Machine names (`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`, Vagrant compatible) and environment names
(`^[A-Za-z_][A-Za-z0-9_]{0,255}$`) are not DNS labels, and the first version passed
`<machine>-<environment>` to tsnet as it was. What tsnet and the control server do with
a bad `Hostname` (read in tailscale.com v1.106.7, and tried with testcontrol):

- `tsnet.Server.Hostname` goes to `ipn.Prefs.Hostname` and from there, unchanged, to
  `Hostinfo.Hostname` (`ipn/ipnlocal/local.go`, `prefs.Hostname()`); the client checks and
  sanitises nothing.
- The test control server (`tstest/integration/testcontrol`) takes it as it is
  (`Name: req.Hostinfo.Hostname`). Tried with `Web_1-My_Shop`, `web.1-shop`, `web-1-shop-` and a name
  of 80 letters: each joined, and the device's MagicDNS name was `Web_1-My_Shop.<suffix>.`,
  `web.1-shop.<suffix>.` (a name with two labels), `web-1-shop-.<suffix>.` and the 80-letter name. None of
  them can be looked up as a host name. So the name must be made right before it is asked for.
- The real control server is known to clean such names (`util/dnsname.SanitizeHostname` is its
  tool, in this module), and to add `-1` to a name that is taken. Not tried: nothing here talks
  to it. Our derivation must make that irrelevant: what we ask for is already what it would make of it.

The derivation is `narrow.DeviceLabel` (`internal/narrow/label.go`, table tests in
`label_test.go`): lower case, everything outside `a-z0-9` becomes `-`, runs collapse, no hyphen at either end;
`machine-environment`; at most 63 characters; a name that is too long, or one that is taken, ends with
`-` and the first six hex digits of SHA-256 of `<machine>\x00<environment>`, and the two parts are cut
in proportion (a part of at most half of the room stays whole). A part that comes out empty (an
environment of underscores) is `env` (machine: `machine`).

Collisions are decided by what is stored, not by order at run time: `tailnet.json` keeps the
label of each entry (`label`), chosen when the machine is enabled (the plain one unless another entry has it, then
the hashed one; a longer hash in the unlikely case that two hashes meet). An entry that is on the list
keeps its label whatever happens to the others and after a restart; a list without labels (written
before) gets them in the order of the list, which is the order of enabling. A machine that is taken off the list
gives its label back. The daemon sends the label as `node` (API and narrow socket); the program
asks for it and keeps the device's keys in a folder of that name. The name the network gave (`assigned`: first
label of the device's MagicDNS name, the label with `-1` when the tailnet had it) goes back through
`PUT /status` and is what `tailnet status` shows and what `ssh` is given.
`tailnet_labels` (real Incus, simulated tailnet) runs `Web_1`, `web.1` and a long name.

### What I would change in the plan

- **SSH: our own SSH server in place of `ListenSSH`**, if a shell and commands are
  not enough. Take `tsnet.Server.Listen(":22")` and serve with the SSH library
  that tailssh itself uses (`github.com/tailscale/gliderssh`, already in the
  module graph; its server has `LocalPortForwardingCallback`,
  `ReversePortForwardingCallback` and subsystem handlers), who is known by
  `LocalClient().WhoIs`. That gives `-L`, `-R`, SFTP and VS Code a place to
  work, at the cost of writing the auth and the channels. Estimates, not
  measured: about 300-600 lines for `direct-tcpip` through the agent's `tcp` kind
  (which the trial has) and a small SFTP of our own over Incus's file API or the
  guest's `sftp-server`; agent forwarding needs a guest-side socket and is the
  largest. Do not promise VS Code before this is run with VS Code.
- Say in the plan that **we** decide who may log in (peer identity against a list
  in the machine's settings); the tailnet only gates the port. Add the text to the
  session for a refusal.
- **Ports**: keep the agent's `tcp` kind as built (`internal/agent/api/tcp.go`,
  with refusal, 16 per machine, half-close, cancellation, machine stopping: all
  tested on a real Incus). Add a per-host limit as well, and the fact that
  one-byte latency is 0.5 ms and speed 200 MB/s.
- **The program polls** the daemon for the list (every few seconds). Use an event
  stream or a long poll, to be as quick as the rest of the product.
- The enabled machines are a **file** in the trial; make it a field in the
  machine's spec (and the API, OpenAPI first) so that it is part of the
  environment and the web UI can show it.
- Disabling a machine should **keep the device's state** and wipe it only when the
  machine is destroyed, or the name changes each time (point 7).
- Run the program with `logtail.Disable()` and the 21.2 MB tag list, and have a
  test that fails if anything is sent outside (the sniffer here is the model).
- Set `TS_NETSTACK_KEEPALIVE_IDLE` and `_INTERVAL` (`wgengine/netstack/netstack.go:134-140`)
  if half-dead connections must not live two hours.
- Signing in by link needs a place where a person sees the link (the web UI or
  `wei tailscale login`), not only the log.
- Process-per-machine is not needed: one process with 20 devices is 193 MB; but
  the memory grows with the tailnet's size, so measure with the user's tailnet.

### Read in the source

- **Funnel**: `ListenFunnel` (`tsnet/tsnet.go:1585`) needs `Up`, then
  `ipn.CheckFunnelAccess` (`ipn/serve.go:648`): the node must have the HTTPS and
  `funnel` capabilities, and the port must be in the `funnel-ports` attribute;
  the messages are "Funnel not available; HTTPS must be enabled. See
  https://tailscale.com/s/https." and "... \"funnel\" node attribute not set. See
  https://tailscale.com/s/no-funnel." and "port N is not allowed for funnel;
  allowed ports are: ...". These come back as the error of `ListenFunnel`, so
  they can be shown to the person as they are. Then it writes the node's *serve
  config* (`AllowFunnel[host:port] = true`, `tsnet.go:1653-1657`; it is removed
  again when the listener is closed), and the connections come in as plain TCP
  from the funnel relay with TLS to terminate in the program, with a
  certificate from `getCert` (`tsnet/maybe_acme.go:19`, needs the `acme` and
  `serve` features, so not in the smallest build). So Funnel changes the
  device's own serve config, not the tailnet's policy; and a Funnel listener
  must be closed (or the serve config removed) when the timeout ends. Not run:
  it needs a tailnet with HTTPS and Funnel on and Let's Encrypt.
- **A refusal by the policy**: `CheckFunnelAccess` as above for Funnel; for SSH the
  tailnet's TCP rule drops the packets (the client waits); our own callback gives
  silence (point 8). Tailscale's own SSH server would print `tailnet policy does not
  permit you to SSH ...` (`ssh/tailssh/tailssh.go:480-482`), but that is not
  `ListenSSH`'s.
- **WSL**: tsnet passes no router, tun or DNS manager to the engine, so
  `wgengine/userspace.go:324-330` uses the fake ones (`tstun.NewFake`,
  `router.NewFake`, a no-op DNS manager). The code that raises the MTU of
  `eth0` under WSL is `fixupWSLMTU` in the Linux OS router
  (`wgengine/router/osrouter/router_linux.go:192` and `:1451`), which tsnet
  does not construct. So the program touches no interface and no MTU in a WSL
  distribution. What Tailscale on the Windows side does to the packets of a user
  space node is not provable here (needs Windows with Tailscale).
- **Interactive sign-in**: `tsnet.go:51-72` (the order is AuthKey, `TS_AUTHKEY`,
  `TS_AUTH_KEY`, OAuth client secret, workload identity, then the link, printed
  every few seconds by `printAuthURLLoop`, `tsnet.go:1199`). Tested above.
- **OAuth client**: `Server.ClientSecret` / `TS_CLIENT_SECRET` mints a key; with
  `AdvertiseTags` the device belongs to the tag (`tsnet.go:292-353`). Not run
  (needs the real service). **Ephemeral**: `Server.Ephemeral` registers an ephemeral
  node (`tsnet.go:272`, `:1008`); an in-memory store is allowed only with it
  (`tsnet.go:877`).
- `SSHAuthCallback`: `tsnet.go:284`; the queue of 16 sessions, and `TS_SSH_LOGIN_GRACE_TIME`
  (120 s) and `TS_SSH_IDLE_TIMEOUT` (none): `ssh/tailssh/listen.go:107` and the doc at
  `tsnet.go:1387-1400`.

### Not proven

Funnel, HTTPS certificates, check mode, the real control server's names for a
returning device, ephemeral cleanup, OAuth clients, WSL with Tailscale on
Windows, memory against a large tailnet, VS Code Remote-SSH, SFTP, and how
the real DERP path changes speed and latency (all of it was on one computer). VMs
(the agent's session is the same code; only containers were tried). The second
build with fewer tags that broke. The speed of the whole chain (device, program,
daemon, agent, Incus) was not measured in one piece: only its two halves.

### Recommendation

Build in this order, each useful alone:

1. **Ports through the agent and the narrow socket** (the `tcp` kind, the narrow
   socket with its policy, `Engine.Exec`): measured on a real Incus and sound; it is
   useful without Tailscale and without the rest.
2. **The program with a shell and commands over `ListenSSH`**, with our own check of
   the peer and of the user, `logtail` off, the 21.2 MB build. Say clearly that
   it is a shell and commands, not VS Code, SFTP or forwarding.
3. Decide about **our own SSH server** when somebody needs forwarding, SFTP or VS Code:
   it is where the work is, and it can replace step 2's listener without changing the
   rest.
4. Funnel last, and only after a run with the user's tailnet.

Do not build it in the daemon: 35.9 MB of dependencies and the uploads are good
reasons for the separate program (not for a separate package any more), and the sizes show it (21 MB against the
daemon's 59 MB).

### Licences of the modules the program adds

The 30 modules compiled in that the daemon does not have (the same set of
module versions as in the trial's go.mod; the build with the tags above
leaves out filippo.io/edwards25519, creachadair/msync, fxamacker/cbor,
hdevalence/ed25519consensus, huin/goupnp, tailscale/web-client-prebuilt and
x448/float16, so 23 modules): BSD-3-Clause 12 (tailscale.com, filippo.io/edwards25519,
creachadair/msync, go-json-experiment/json, hdevalence/ed25519consensus,
tailscale/gliderssh, tailscale/hujson, tailscale/peercred,
tailscale/web-client-prebuilt, u-root/u-root, go4.org/netipx, golang.org/x/exp), MIT
10 (anmitsu/go-shlex, creack/pty, fxamacker/cbor, gaissmai/bart,
jsimonetti/rtnetlink, mdlayher/netlink, mdlayher/socket, mitchellh/go-ps,
tailscale/wireguard-go, x448/float16), Apache-2.0 6 (golang/groupcache,
google/btree, pires/go-proxyproto, safchain/ethtool, go4.org/mem, gvisor.dev/gvisor),
BSD-2-Clause 2 (godbus/dbus, huin/goupnp). Read from each module's LICENSE file
by its text, not from a database; none is GPL, LGPL or AGPL. tailscale.com
itself is BSD-3-Clause (the "ISC" my first script printed was the word in
"DISCLAIMED"). The trial's tree and its lab are in `build/ts-trial/` (not in Git).

## Sources

- [tsnet.Server](https://tailscale.com/docs/reference/tsnet-server-api)
- [Tailscale SSH](https://tailscale.com/docs/features/tailscale-ssh)
- [Tailscale Funnel](https://tailscale.com/docs/features/tailscale-funnel)
- [Tailscale and WSL 2](https://tailscale.com/docs/install/windows/wsl2)
- [Userspace networking](https://tailscale.com/docs/concepts/userspace-networking)
