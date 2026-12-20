# Egress: isolated machines that reach the internet only through the agent

Asked for on 2026-12-22. Status: **phase 1 (isolation, no way out) and phase 2 (the proxy and the policy engine, for Linux guests, and the Windows proxy, which has never run on a real Windows) are built; the web UI (3), the transparent way out (4) and HTTPS inspection with added headers (6, the host side: API, CLI, agent capability; its web UI is built too: see "Web UI, second pass") and phase 5 (limits, polish and extras; browser notifications were done with the web UI, ICMP is not built) are built.** The text below was
written from the code before phase 1; where phase 1 found the design wrong, the paragraph says **Built, and different:** and why.
S1 and S2 (the Incus behaviour that was not tried) are settled, with their evidence, in "The network side" and in JOURNAL.md.

A machine can be made **isolated**: it has no network card on the host's normal network, nothing on the host's own addresses
is reachable from it, and the only way out to the internet is the guest agent that is already there, either as an **HTTP/HTTPS
proxy** on the machine's loopback or **transparently** (an interface that carries packets to the host). The host decides, per
destination, whether a connection may go out; the first reach to a destination nobody allowed yet **waits for a person** (a popup
in the web UI, also in the API, the event stream and the command line), who allows or denies it, and the decision is remembered.

## Decisions (the owner's, and what follows from them)

| # | Decision | Where it bites |
|---|---|---|
| 1 | Only the **public internet** is reachable. Loopback, private (RFC 1918, ULA, CGNAT 100.64/10), link-local, multicast, reserved ranges, the host's own addresses, and the daemon's and Incus's endpoints are **always refused**, whatever a rule says. | `internal/egress/refuse.go`, checked again at dial time. |
| 2 | The list is **dynamic**: an unknown destination is held and a person is asked (allow once, allow always for the environment, deny, deny always). A project may pre-list destinations. | Policy engine, approvals, popup. |
| 3 | **Peers or alone.** `peers`: the isolated machines of one environment share one isolated bridge (no NAT, no route out, no address on the host) and reach each other. `alone`: no network card at all. The host reaches both for port forwards and SSH without any network. | `internal/machine/netplan.go`, `build.go`. |
| 4 | Set in the **Vagrantfile** (provider block of `incus`, an extension that other providers never evaluate) and in the web UI's launch form. The daemon's configuration can **force** isolation and **cap** what may be allowed. | `loader.rb`, `LaunchDialog.tsx`, `internal/config`. |
| 5 | Only a **person** decides: web session or the Unix socket; never an MCP token, never the guest, never a Vagrantfile (a Vagrantfile may *declare* allowed destinations, which are bounded by the cap). | Same rule as the tailnet routes. |
| 6 | **Fail closed.** Isolation is made on the host (no card, or a card on an isolated bridge) and does not depend on the agent. An old or dead agent means an isolated machine with no way out, never one with a way around. | Phasing: isolation ships first. |
| 7 | (2026-12-22, open question 1) If Incus ACLs don't stop a `peers` machine reaching the host, a **separate small unit** (`wei-isolate`, `CAP_NET_ADMIN` only, its own nftables table) does it; `weid` is not widened. | S1. |
| 8 | (open question 3) Destinations a Vagrantfile lists are **honoured** at `up`, within the cap; `egress.spec_rules` can switch to `propose` or `ignore`. | Policy engine. |
| 9 | (open question 10) One approval covers **this name and this port**. The daemon keeps each machine's **last few DNS lookups** (name, answers, time), so a prompt for an address names what the machine looked up for it, in both modes (proxy mode has the name itself; transparent mode and a proxy CONNECT to a bare address match the address against the recent lookups). | `internal/egress` (a small per-machine ring), prompts, audit. |
| 10 | (open question 2) How long **allow once** lasts is **configurable** (daemon configuration `egress.once_seconds`, default 300). | `internal/config`, policy engine. |
| 11 | (2026-12-22, open question 8) **Windows proxy mode is part of phase 2**, not later: the Windows agent listens on its loopback and sets the machine's proxy settings (see "Guests"). `transparent` stays refused on Windows. | Phase 2. |
| 12 | (2026-12-22) **Access restrictions** (see that section): R1, R2, R4, R5 and R8 in phase 2 (R5 because Debian's images use `http://deb.debian.org`); R3 in phase 4, the default for transparent mode; R6 and R7 in a phase of their own after phase 4, opt-in per rule. | Phases 2, 4, 6. |
| 13 | (2026-12-22) **Transparent mode is done on the host** and is the **default**: an isolated machine with a card (`peers`) gets `via: transparent` unless it says otherwise; `alone` has no card, so its default is `via: proxy`. The agent-interface variant (`wei1`, gVisor helper) is dropped. See "Egress mode (b), as decided". | Phase 4, spec defaults, `wei-isolate`. |

**Peers' trust in each other** (2026-12-27, the review's question 2): the shared segment of `peers` is unfiltered; [peers-isolation](peers-isolation.md) says what a compromised machine can do to its peers and proposes filtered ports as the default, routed peers as an opt-in and `open` as the opt-out. Nothing of it is built.

The remaining open questions take the design's own answer until the owner says otherwise: ICMP echo refused; DNS free but
rate-limited; SOCKS5 and SSH over CONNECT in phase 5; peers IPv4 `10.99.<h>.0/24`; Windows transparent never;
browser notifications opt-in.

## What it looks like

Vagrantfile (inside the provider block, so that Vagrant with another provider never reads it):

```ruby
config.vm.provider "incus" do |i|
  i.isolation = :peers              # :none (default), :peers, :alone
  i.egress = :proxy                 # :proxy (default when isolated), :transparent, :none
  i.egress_allow = [                # optional; the same grammar as the rules the person makes
    "archive.ubuntu.com:80",
    "**.ubuntu.com:443",            # any name under it, at any depth, not the bare domain (`*.` is one label; see "Wildcards as built")
    "registry.npmjs.org:443",
    "udp://pool.ntp.org:123",
    { host: "104.16.0.0/13", ports: [443] },
    { host: "*.tracker.example", action: :deny },
  ]
  i.egress_ask = true               # false: what is not listed is refused and nobody is asked (CI)
  i.egress_proxy_port = 3128
end
```

The string form is `[tcp://|udp://|any://]pattern[:port[,port]]`; a pattern is a name, `*.name` (one label), `**.name` (any depth), an IP, a CIDR, or `*` (every
public destination, which a cap can forbid). No port means every port.

Inside the machine: `alone` shows `lo` (and `wei1` in transparent mode); `peers` adds `eth0` with `10.99.<h>.<n>/24`, no
gateway. With `proxy`, `curl https://example.com` works because `https_proxy=http://127.0.0.1:3128` is set, and a program that
ignores the proxy gets "network is unreachable" at once.

## The specification

`MachineSpec` (api/openapi.yaml, api/types.go) gets one optional object, `egress`. OpenAPI is changed first, then the code, then
`npm run gen`.

```yaml
EgressSpec:
  type: object
  additionalProperties: false
  properties:
    isolation: { enum: [none, peers, alone], default: none }
    via:       { enum: [proxy, transparent, none], description: "Default: transparent for `peers`, proxy for `alone` (decision 13). `none`: no way out. Needs isolation other than none." }
    proxy_port: { type: integer, minimum: 1024, maximum: 65535, default: 3128 }
    ask:       { type: boolean, default: true }
    allow:     { type: array, maxItems: 200, items: { $ref: "#/components/schemas/EgressRuleSpec" } }
EgressRuleSpec:
  type: object
  additionalProperties: false
  required: [host]
  properties:
    action: { enum: [allow, deny], default: allow }
    host:   { type: string, description: "A name, `*.name`, `**.name`, an IP, a CIDR or `*`." }
    proto:  { enum: [tcp, udp, any], default: tcp }
    ports:  { type: array, items: { $ref: "#/components/schemas/Port" }, description: "Empty: every port." }
```

`BoxLaunchRequest` (the launch form's body) gets the same `egress`. Refusals name the field (`/egress/allow/2/host`), as the
other spec rules do (`internal/rest/provision/spec_rules_test.go`, `api/validate.go`):

- `via` or `allow` or `ask` or `proxy_port` with `isolation: none` (`/egress/via`); `allow` with `via: none` (`/egress/allow`).
- `isolation` other than `none` together with a `private_network` (`/networks/N`): a private network's bridge has an address on
  the host and so is a way to the host's services. Forwarded ports are fine.
- A pattern that is always refused (`/egress/allow/N/host`, code `egress_refused_destination`), or outside the daemon's cap
  (`egress_cap`). `*` in the middle of a name; a port outside 1-65535; an IDN that does not convert.
- A Windows machine with `via: transparent` (`/egress/via`): see "Windows".
- `isolation` weaker than the daemon forces (`/egress/isolation`, code `isolation_forced`); an unset one is raised, and the
  machine's notes say "isolated by the daemon's configuration".

`isolation`, `via` and `proxy_port` are in `machine.SpecHash` (changing them makes the machine out of date and takes a restart,
the network card being attached at start). `allow` and `ask` are **not**: they are read when needed and take effect at the next
`up` (the Vagrantfile's rules are replaced as a set, tagged `source: spec`) or at once through the API, like
`agent_auto_update`.

Vagrantfile plumbing: `IncusProvider::SETTINGS` and `assign` in `internal/vagrantfile/loader.rb` (new keys `isolation`, `egress`,
`egress_allow`, `egress_ask`, `egress_proxy_port`, with `want_*` checks and "did you mean"), `Machine` in
`internal/vagrantfile/types.go`, and the copy into the spec in `internal/vagrantcli/mapping.go` beside `Telemetry`.
`egress_allow=` takes an array, so it fits the loader's assignment style (a method call with arguments would be "unknown").

## The daemon's configuration (`internal/config`, `packaging/deb/config.yaml`, `docs/configuration.md`)

```yaml
egress:
  enabled: true            # false: no machine may have `via` other than none
  force_isolation: none    # none | peers | alone: the weakest a machine may have; applies to every machine
  allow_via: [proxy, transparent]
  ask: true                # false: nobody is asked; unlisted means refused
  hold_seconds: 120        # 10-600: how long a first reach waits for a person
  once_seconds: 300        # what "allow once" grants (see Policy)
  dns: { gate: connect }   # connect | strict (see Transparent)
  cap:
    allow: []              # when set, nothing outside these patterns can be allowed by anyone
    deny: []               # patterns that are refused whatever a rule says
    ports: []              # when set, only these ports
    max_rules_per_env: 200
  limits: { connections_per_machine: 64, pending_per_machine: 8, bytes_per_second: 0 }
```

It is a struct `Egress` in `internal/config/config.go` with pointer fields for tri-states, like `Tailscale` and `Agent`; an unknown
key is an error. `GET /egress` reports the effective values, so the UI can grey out what the administrator fixed.

## The network side (isolation)

**Alone.** The machine gets no network card. The default profile gives every instance a NIC (`eth0` from the bootstrap, or
whatever the person's profile has), so the engine overrides each profile NIC with a device of the same name and `type: none`
(Incus's way to remove an inherited device). `machine.Build` takes a new `BuildInput.MaskNICs []string`, filled by
`incusengine.planMachine` from `inst.ExpandedDevices` (existing machine) or `GetProfile` for each profile (new one). The
Windows box builder already creates an instance with no profile (`winbuild/builder.go`), which is the precedent for "no network".
Nothing else is made: no bridge, no ACL, no firewall rule, so there is nothing to misconfigure, and a container or a VM has `lo`
only. The agent is reached through Incus's exec (liblxc attach for a container, vsock for a VM), which needs no network, and
`wei ssh`, forwarded ports and the web terminal already go through the agent's loopback (`DialLoopback`, the proxy device of a
container), so they work unchanged.

**Peers.** One Incus network per environment, created and owned by us:

- Name `iso` + 8 hex of `sha256("wei-iso\0" + env)` (11 characters, under the interface limit): `machine.IsolatedBridgeName`, next
  to `BridgeName`. The existing `prv` bridges are untouched and the `IsOurBridge` checks (plan.go, reconcile.go) stay as they
  are; a new `IsOurIsolated(cfg, name)` accepts `user.wei.managed=true`, `user.wei.isolated=<env>` and the name matching the hash.
  The journal's rule holds: a network of that name that is not ours is never adopted, the `up` fails naming it.
- Config (`machine.IsolatedBridgeConfig`): `ipv4.address=none`, `ipv6.address=none` (no address on the host, no DHCP, no DNS
  service, no router advertisement, no NAT, nothing for Incus to forward), the two `user.wei.*` marks, and a description.
- The card (`machine.NICPlan` gets `Isolated bool`): `type: nic`, `network: iso…`, a fixed `hwaddr` (the existing `mac()`),
  device name `provision-iso0` (the journal keeps the `provision-` prefix of device names). **Built, and different:** no
  `security.mac_filtering`. It needs the `bridge` family of nftables, which the WSL kernel and some others lack (Incus fails
  the start: "Failed to create table bridge ... Operation not supported"), and it would only protect peers from each other,
  which the environment's members do not need. The host is protected by the table of `wei-isolate`, not by the card.
- Addresses: IPv4 only, `10.99.<h>.0/24` with `h` the first byte of the environment's hash, `.n` chosen by the daemon per
  machine (stable, kept in the instance's `user.wei.egress` record, checked like `checkAddresses`), set **by the agent**
  through the existing `NetworkConfig.Interfaces[].Addresses` (the agent has no DHCP client, and there is no DHCP server). The
  subnet is the same shape in every environment on purpose: the bridge has no host address, so nothing on the host can overlap.
  No gateway, no default route, no IPv6 beyond the kernel's link-local.
- Names: `NetworkConfig` gets `Hosts []HostEntry` (a marked block in `/etc/hosts`, like the agent's existing hostname line,
  `network_unix.go`), listing the peers as `<machine>` and `<machine>.<env>`. Capability `net-hosts/1`; the host checks it
  before sending (an older agent would refuse an unknown field, naming it).
- Lifetime: `ensureNetworks` (plan.go) learns the isolated variant (create when missing, `pendingNets` while a machine is being
  made, remove what a failed `up` created). The cleanup that deletes unused networks at `destroy` and in `reconcile.go` deletes
  an isolated network when no instance has a card on it, and **only** a network `IsOurIsolated` accepts. `KeyBridges` records it.
  `destroy leaves nothing` gains it as a case.
- The agent's update over the network binds `gateway:8470` on bridges we made (`agentupdate`): an isolated bridge has no gateway,
  so it is never bound; an isolated machine is updated through exec, as every machine can be. A test says so.

**Why not let the bridge have an address and rely on "no NAT".** A bridge with no host address is still a host interface. A
guest that sets a static neighbour for the host's other addresses to the bridge's MAC reaches the host's services listening on
`0.0.0.0` (the weak host model), and with `net.ipv4.ip_forward=1` and a loose `rp_filter` the host may forward its packets out.
"No NAT" is not "no route out". Isolation of `peers` must therefore also stop the host from answering the bridge.

**S1 (first task of phase 1, on real Incus): which control stops it.** The daemon's unit has no `CAP_NET_ADMIN`
(`CapabilityBoundingSet` in `packaging/deb/weid.service`), `ProtectKernelTunables=yes` and `RestrictNamespaces=yes`, so it
cannot write nftables or sysctls itself, and we do not widen it for this if Incus can do it. In order of preference:

1. (Not enough, see the S1 result.) An **Incus network ACL** that we create (`wei-iso-<hash>`, `user.wei.managed`), set as `security.acls` on the isolated
   network and on each card, with `security.acls.default.ingress.action` and `egress` `drop` and one egress and one ingress
   rule allowing only the peers' subnet. Needs `CreateNetworkACL`, `UpdateNetwork`, `DeleteNetworkACL` on `incus.API`
   (`internal/incus/api.go`, `conn.go`) and in the fake. To be proven: that Incus applies the ACL to frames addressed to the
   bridge itself when it has no address, and that the nftables driver is in use. Pass criteria are the E2E scenario
   `isolate_hostile` below.
2. If (1) does not cover it: a **small separate unit** `wei-isolate.service` (not `weid`), `CAP_NET_ADMIN` only, that keeps one
   nftables table `bridge wei_isolate` with a set of our bridge names and one rule in the `input` hook, `meta ibrname @iso drop`
   (frames to the host from those bridges are dropped before the IP stack). The daemon asks it over a socket for add and remove
   of a name. It touches nothing but its own table.
3. Widen `weid`'s capabilities. Not preferred: the daemon is root and reads untrusted guests' data.

In every case the daemon **verifies before it starts a machine with a card on the bridge** and refuses the start otherwise
("the host's firewall can't isolate the network; use `isolation = :alone`"). `alone` never depends on it.

**S1 result (2026-12-22, real Incus 7.7 in the podman environment, kernel 6.6 WSL2; containers; VMs are not measurable there, there is no KVM).**
The ACL (option 1) does **not** cover it, so option 2 was built, with one change: the table is of the `inet` family, not `bridge`.

- Baseline: an isolated bridge (`ipv4.address=none`, no ACL, no table). A guest that sets `ip neigh replace H lladdr <bridge MAC>
  nud permanent` and a host route for `H/32` reaches a UDP listener of the host on `0.0.0.0` and every other port, **when the
  host's `rp_filter` is 0** (or the interface's). With the default `rp_filter=2` the host drops it (the counter of
  `IPReversePathFilter` goes up). **The design's "a loose rp_filter lets it through" was wrong:** loose mode needs a route back
  through the *arriving* interface, and the bridge has none; the leak is with the filter off, which is the "weak host" the
  scenario `isolate_hostile` makes. With `ip_forward=1` and the filter off, a packet to 203.0.113.9 sent to the bridge's MAC is
  forwarded (a counter in the forward hook goes up). TCP cannot complete (the reply has no way back), so the evidence is one-way
  UDP, the listener's log and the hook counters.
- Incus network ACL (`security.acls` on the network, default ingress and egress `drop`): Incus makes `inet incus` chains
  `aclin/aclout/aclfwd.<bridge>` and **accepts before the ACL**: tcp/udp port 53, udp 67 and 547, ICMP errors and neighbour
  discovery. UDP 9999, 9998, 5353 and 123 and the forward were dropped, but **UDP 53 and 67 to the host's addresses reached the
  host**. An ACL is not enough.
- NIC-level ACLs and `security.mac_filtering` fail on this kernel (no `bridge` family in nftables): "Failed to create table
  bridge ... Operation not supported". The `wei-isolate` table therefore uses `inet`, hooked at `input`, `forward` and `output`
  with priority -100: `iifname @bridges drop` (input), `oifname @bridges drop` (output), and in forward, per bridge,
  `iifname B oifname != B drop` and `oifname B iifname != B drop`. With it, no packet of any port (53 and 67 included)
  reached the host's listeners and the routed-forward counter did not move. **Built, and different (found by `isolate_peers`):**
  the first forward rules dropped by the set alone. With `br_netfilter` loaded (`bridge-nf-call-iptables=1`, as Docker leaves
  it) the frames between two machines of one bridge pass the forward hook with the bridge as both interfaces, and those rules cut
  the peers off from each other. Hence the per-bridge rules that leave in=out=bridge alone and drop everything routed.
- Built: `cmd/wei-isolate` and `internal/isolate` (a one-line-JSON protocol on `/run/wei-isolate/isolate.sock`: `add`, `remove`,
  `check`, `list`, `ping`; names must match `^iso[0-9a-f]{8}$`; the list kept in `/var/lib/wei-isolate` and the table made again
  at start; a look every 10 s that restores a table something removed; `check` reads `nft -j list table inet wei_isolate`
  and verifies the shape, `internal/isolate/testdata/nft-list.json` is the real output), `packaging/deb/wei-isolate.service`
  (user `wei-isolate`, `CapabilityBoundingSet=CAP_NET_ADMIN`, `AmbientCapabilities=CAP_NET_ADMIN`, `ProtectSystem=strict`,
  `RestrictAddressFamilies=AF_UNIX AF_NETLINK`, `weid.service` `Wants=`/`After=` it), `nftables` in `Depends`. The daemon asks
  `add` before it creates the network and `check` before **every** start of a machine that has a card on an isolated bridge
  (`mc.state`, the one place all starts go through); it refuses otherwise, naming `wei-isolate` and `alone`. `weid` gained no
  capability. The table is not removed when the unit stops (machines may be running); it is removed from the set with `remove`
  after the network is deleted.

**S2 result (containers; debian/13/cloud and ubuntu/24.04/cloud images; time from `incus start` until systemd leaves "starting").**

| image | DHCP bridge | isolated bridge, no DHCP | no card at all |
|---|---|---|---|
| debian/13/cloud | 3.9 s | **123.8 s, degraded** | **123.4 s, degraded** |
| ubuntu/24.04/cloud | 4.3 s | **124.6 s, degraded** | 4.4 s, running |

`systemd-networkd-wait-online.service` waits two minutes and fails; every unit ordered after `network-online.target` and the cloud-init
network stage waits with it, **and so does the start of the guest agent** (`wei-agent.service` is queued behind `sysinit.target`; `systemctl
restart wei-agent` in `wei-agent install` blocks for the whole time). A drop-in for the wait-online unit (`ExecStart=` then
`ExecStart=/bin/true`) plus `systemctl --no-block stop` of the waiting unit brings the boot to "running" in 3.3 s, and the
second boot with the drop-in in place in 2.1 s. Built: (1) the guest agent writes that drop-in when `NetworkConfig.Isolated` is
set (a marked file; only its own is ever removed; `internal/agent/guest/isolated_unix.go`), for the boots after the first; (2) the
daemon runs `systemctl --no-block stop` of the waiting units with Incus's exec while the first boot is "starting"
(`mc.releaseBootWait`), because the agent cannot do it the first time (it is not running). `isolate_alone` and `isolate_peers`
assert the time.

## Egress mode (a): the proxy

The daemon and the agent only; no helper, no new package.

```
program in the machine --HTTP proxy--> agent (127.0.0.1:3128, [::1]:3128)
   agent --nested mux stream "connect"--> daemon (policy, approvals) --dial from the host--> internet
```

**The control stream.** The mux's streams are opened by the host only (`Session.Open` is `client`-only), and the proxy needs the
guest to start connections. Without changing the mux protocol: the host opens `GET /v1/egress/control`, `Upgrade: wei-egress/1`
(like `DialLink` in `internal/agent/host/link.go`), and over that upgraded stream the two run a **second `mux.Session` with the
roles reversed**: the agent is `mux.Client` and opens a stream for each proxied connection; the host is `mux.Server` and calls
`Accept`. `mux.Client` and `mux.Server` are exported and take any reader, writer and closer, and they are already fuzzed and
tested against hostile peers (`adversary_test.go`, `fuzz_test.go`); nothing in them is new. Capability `egress/1`. The nested
session shares one stream of the outer one (32 by default) and its own `MaxStreams`, so many proxied connections do not crowd
out terminals; the host's per-machine count (`connections_per_machine`) is the limit that matters.

**The agent** (`internal/agent/guest/egress_proxy.go`, `internal/agent/api/egress.go`, no libc, nothing new beyond the standard
library; `libcfree_test.go` keeps passing):

- Listens on `127.0.0.1:<port>` and `[::1]:<port>` (best effort, status says which). If the port is in use the status says so and
  the machine's state is `egress_down` with the reason; nothing is picked silently, since the environment variables name the port.
- Reads the first request with `http.ReadRequest` (headers at most 16 KiB, 30 s). `CONNECT host:port`: validates (host is a name
  of letters, digits, `-` and `.`, or an IPv4 or bracketed IPv6 literal; length 253; port 1-65535 required), opens the stream with
  `EgressOpen{Kind: "connect", Host, Port}`, waits for `EgressOpened`, then answers `200 Connection established` and copies bytes
  with `mux.Bridge`. An absolute-URI request (`GET http://host[:port]/path`; `https://` in absolute form is a `400`): opens
  `Kind: "http"`, then writes the request in origin form (path only, `Host` set to the authority, `Proxy-*` headers removed,
  `Connection: close` unless it is an `Upgrade`) and copies both ways. One stream is one request, so one stream is one decision
  and the daemon never parses HTTP.
- What the guest sees when the host says no: `403` (denied by a rule, a cap, or an always-refused destination), `407` is never
  used, `429` (too many connections or prompts), `502` (the host could not connect: the reason), `503` (the host is not
  attached), `504` (nobody answered the prompt in time). Each has `X-Wei-Egress: denied|refused|limit|unreachable|away|timeout`
  and a plain-text body that says what was asked, why not, and, for a prompt, where to approve it. A tool that prints the body
  tells the user what to do; one that does not still gets a distinct status.
- Holds the proxy connection open while the host waits for a person; the agent's own timeout is the host's `hold_seconds` plus 5.

**The host** (`internal/egress/proxy.go`, `internal/agent/host/egress.go`):

- `Client.DialEgressControl(ctx)` opens the upgrade and returns a `*mux.Session` (server role). A goroutine per machine accepts
  streams, reads one JSON line `EgressOpen`, calls `Policy.Decide`, and answers one JSON line `EgressOpened{OK, Status, Reason,
  Code}`. Reattach with backoff when the session ends; the agent keeps its listener and answers `503 away` meanwhile.
- The destination is the guest's text and nothing else (rule from AGENTS.md): it is only ever a candidate for the policy and a
  string to resolve. See "Dialing".

**Configuring the guest** (`PUT /v1/egress`, the agent writes only files it marks and removes them on `DELETE`): a block in
`/etc/environment` and `/etc/profile.d/wei-egress.sh` (`http_proxy`, `https_proxy`, `HTTP_PROXY`, `HTTPS_PROXY`, and `no_proxy`/
`NO_PROXY` = `localhost,127.0.0.0/8,::1` plus the peers' subnet), `/etc/apt/apt.conf.d/99wei-egress` (`Acquire::http::Proxy`,
`Acquire::https::Proxy`), and, when systemd is the init, `/etc/systemd/system.conf.d/wei-egress.conf` and the same for user
managers with `DefaultEnvironment=` followed by `systemctl daemon-reexec` so services see it. `dnf`, `zypper`, `apk`, `curl`,
`wget`, `pip`, `npm` (environment only), `go` and `git` over HTTPS honour the environment, so they are covered. **Not covered,
and said in the docs:** SSH (`git@host`), Docker or Podman daemons and pulls, `snap`, `flatpak`, JVM defaults, a program that
makes its own sockets, and any UDP. For those, use `transparent`. A Windows guest: see below.

## Egress mode (b), as decided (2026-12-22): transparent, on the host

Supersedes the next section (the agent's `wei1` interface and a gVisor helper), which is kept for the record only.

- **Who gets it.** Machines with a card on an isolated bridge (`peers`), Linux and Windows; it is their default `via`. The guest
  needs nothing of ours for the traffic itself: no proxy settings, no agent in the path. `alone` machines have no card and use
  the proxy (their default); `via: transparent` with `alone` is refused naming `/egress/via`.
- **The bridge gets one host address**, the gateway: `10.99.<h>.1/24` on `iso…` (phase 1 gave it none). The agent (Linux:
  `NetworkConfig`; Windows: `winnet.go`) sets the default route and the resolver to that address; on Windows peers, phase 1's
  refusal is lifted for this. The address is reachable on two ports only.
- **`wei-isolate` redirects**, in its own `inet wei_isolate` table and nothing else: TCP from an isolated bridge to any address
  but the gateway → `redirect to :<egress port>` (prerouting, nat); UDP and TCP 53 to anything → the host's resolver port;
  input from the bridges accepts only those two ports at the gateway address and drops everything else (as phase 1); forward
  from the bridges drops everything (no routing out, as phase 1); other UDP is dropped, so QUIC falls back to TCP. Kernel parts:
  conntrack, `nft_nat`, `nft_redir` (present on the WSL 6.6 kernel); `wei-isolate` checks them and the daemon refuses
  `transparent` naming the missing one.
- **Source binding.** A guest can set a peer's address. `wei-isolate` drops packets to the gateway whose source address does not
  belong to the card's fixed MAC (`ether saddr` and `ip saddr` pairs, kept from the machines' records), so a machine can't
  take another's approvals. Traffic between peers on the bridge itself is not checked (it never reaches the host).
- **`weid`, unprivileged,** listens on the egress port and the resolver port (high ports on the gateway addresses, bound with
  `IP_FREEBIND` if the bridge isn't up yet, or one listener on the wildcard address with input rules doing the restriction),
  reads each connection's original destination with `SO_ORIGINAL_DST` (no privilege), finds the machine by the bridge and the
  source address, and runs the same path as the proxy: always-refused set, cap, rules, ask, R1/R2/R4/R5 by peeking, dial,
  relay. A held connection is accepted and held (the guest sees a slow connect); a denied one is reset.
- **DNS** (the host's resolver for the bridge): R3 is the default here: names the policy allows resolve (resolved on the host,
  A/AAAA/CNAME only); a name that is neither allowed nor denied raises the prompt and the answer waits up to the hold time
  (resolvers retry), a denied one gets NXDOMAIN; every answer goes into the machine's ring of recent lookups (decision 9), which
  also names a connection to a bare address. Rate-limited per machine.
- **Lost against the agent variant:** which program asked (R8; the host can't see inside the guest; the prompt says so), UDP
  other than DNS, and `alone` machines (they have the proxy).

## Egress mode (b): transparent (superseded by the section above)

For the program that ignores proxies, for UDP, and for the machine that should simply have a network.

```
program --- wei1 (TUN made by the agent) --- netframe over a stream of the host session --- daemon --- wei-egress (host)
                                                                                      gVisor stack, no network of its own
                                              flows over a mux session on a socket <----+  decision, dial, bytes: daemon
```

**In the machine.** The agent's link code (`internal/agent/guest/link_linux.go`, `api/link.go`) is parametrised and used a second
time: a new interface `wei1` (`api.EgressInterface`; `wei0` stays the tailnet's, and the agent still refuses to start when an
interface of either name exists that it did not make), the same TUN made in pure Go, the same "host away" behaviour (the agent
itself answers ICMP unreachable at once). Differences, as a policy value of the link manager so that the tailnet's rule "only
addresses and routes of the tailnet's ranges" is not weakened for `wei0`: addresses `198.18.0.2/30` and `fd77:6569::2/64`
(benchmark and ULA ranges: no real network uses them, and both are always refused as destinations), a **default route** through
`wei1` (metric 100), MTU 1500 (`netframe.MaxFrame` is 1500), and the resolver `198.18.0.1` and `fd77:6569::1`. A machine that is
also a tailnet member keeps `wei0` with its more specific routes, so both work; a person who does that has given the tailnet
to an isolated machine on purpose, and the machine's egress status says "also on the tailnet".

New agent calls (capability `egress/1`, `internal/agent/api/egress.go`): `PUT|GET|DELETE /v1/egress` (`EgressConfig{Via, Proxy,
Link, Hosts}` and `EgressStatus`, persisted like `link.json`), `GET /v1/egress/control` (the proxy's), `GET /v1/egress/link`
(upgrade `wei-egress-link/1`, frames of `netframe`). `PathLink` and `link/1` are not touched.

**DNS in the machine.** With `systemd-resolved`, the agent sets the link's DNS to the two addresses and `~.` as its domain
(`link_dns_linux.go` already speaks D-Bus to resolved for the tailnet). Without resolved it replaces a plain-file
`/etc/resolv.conf` with a marked one and puts the old content back on `DELETE`; a symlink it does not know, or NetworkManager,
leaves the file alone and the status says `dns: not set` with the instruction. This is the one place we change more than the
tailnet does, because an isolated machine has no other resolver, and the person asked for the machine to be isolated.

**On the host: a separate program, `wei-egress`** (`cmd/wei-egress`, package `internal/egress/stack`). Decided against putting
the stack in `weid`:

- `weid` has no gVisor today (0 packages; `wei-tailscale` has 41) and no tailscale code; it is a root daemon (`User=root`) and
  would parse every guest's packets in a large library. A bug in the stack must not be a bug in the root process that holds the
  Incus socket.
- A separate unit can be fully confined by systemd, which `weid` cannot do to a child (it has no `CAP_SETUID` and
  `RestrictNamespaces=yes`): `wei-egress.service`, `User=wei-egress`, **`PrivateNetwork=yes`** (no network at all; Unix sockets by
  path still work), `CapabilityBoundingSet=` empty, `MemoryMax=512M`, the rest copied from `wei-tailscale.service`. Started and
  stopped by the daemon as `wei-tailscale` is (`tailnet.Units`, generalised, or a copy with its own unit names).
- The helper has **no network**, so it cannot dial. It can only talk to the daemon over `/run/wei/egress.sock`. It terminates
  guest TCP and UDP in the stack and hands each flow to the daemon over a `mux.Session` on that socket (helper = `mux.Client`):
  `link` (attach a machine: the daemon splices that machine's `wei-egress-link/1` stream into it), `flow` (one per TCP
  connection or UDP flow), `dns` (queries). **The daemon decides, resolves and dials; the helper never learns an address
  outside the guest's own packets.**
- Expected size: gVisor's `tcpip` without tsnet, wireguard or Tailscale's control plane; budget 15 MB, measured in phase 4 (for
  comparison `wei-tailscale` is 23 MB). A test (`TestWeidHasNoNetstack`) fails if `go list -deps ./cmd/weid ./cmd/wei-agent`
  gains `gvisor.dev`.
- Without systemd (a host that does not run units) `via: transparent` is refused naming the field; `proxy` needs none of this.

Per machine the helper runs one stack (a `channel` link endpoint, promiscuous and spoofing on, both IP versions, a default route,
a `tcp.Forwarder` and a `udp.Forwarder`), so addresses need not differ between machines and machines cannot see each other.
Frames from the guest are checked as `vtun` checks the tailnet's (source must be the machine's address, no fragments, TCP, UDP
and ICMP only, bounded queue with drops counted); package `netframe` is shared and unchanged apart from the new ranges.

**What a flow does.**
- TCP: on SYN the helper opens a `flow` stream with `FlowOpen{Machine, Proto, Dst, DstPort}`; the daemon answers `allow`,
  `refuse`, or `hold`. `refuse`: RST at once (the guest sees "connection refused"; UDP gets ICMP "administratively prohibited").
  `allow`: the helper completes the handshake, and the daemon dials from the host and the bytes flow both ways, half-close
  included. `hold`: the helper **completes the handshake and reads nothing** until the verdict, so the guest's connect does not
  time out while a person decides and its SYN retransmissions do not make approval latency bursty; on deny or timeout the helper
  sends RST (the guest sees "connection reset"), on allow the daemon dials. The cost is that the guest thinks it is connected
  for a while; the web UI says the attempt is waiting.
- UDP: a flow is (source port, destination, port) with a 60 s idle timeout and datagram framing on its stream. While the verdict
  is pending its datagrams are dropped (UDP is lossy; QUIC and NTP retry), then pass. Allowed by the same rules (`udp://…`).
  A denied flow gets ICMP unreachable (admin prohibited) once.
- **ICMP echo to the internet: no** (decision, open to the owner). It needs raw or ping sockets on the host, it is a scanning
  and covert channel, and it adds nothing a person needs once TCP and DNS work. The stack answers echo to its own two addresses
  so that "is the network up" checks pass, and sends proper "fragmentation needed" for oversize packets. Other protocols are dropped.
- **UDP: yes**, same policy, because NTP, QUIC (browsers fall back to TCP when it is refused), WireGuard clients and game servers
  need it, and refusing it silently breaks things people debug for hours. A deny of `udp/443` is a one-click rule.

**DNS.** The helper answers on the two addresses (UDP and TCP, port 53) by passing each query to the daemon on a `dns` stream. The
daemon (`internal/egress/dns.go`, `golang.org/x/net/dns/dnsmessage`, already linked) answers only `A`, `AAAA` and, by following
them, `CNAME` (the answer is flattened under the asked name, TTL clamped to 30 s - 1 h); `HTTPS` and `SVCB` get NODATA; every
other type gets REFUSED (no `TXT`, `NULL`, `ANY`, `MX`...). It resolves with the **host's** resolver (`net.Resolver`, system
configuration), filters out every address that is always refused (so the guest never learns a private address for a public
name, and a rebinding name gets NXDOMAIN with a log line), and keeps a **per-machine name table**: address to names, with expiry,
an LRU of 4096. Uses:
(1) the prompt and the log say `archive.ubuntu.com:443`, not `91.189.91.83:443`; (2) a name rule allows **the addresses that name
resolved to for this machine recently**, not whatever the guest connects to: a rule is an IP rule for the addresses of a name;
(3) a connection to an address with no name in the table is judged by IP and CIDR rules only, and prompts as an IP ("no name
known"). A shared address (a CDN) may carry several names; any matching allowed name allows it. This is the policy of a
connection-level filter and the docs say so; it does not look inside TLS.

The lookup itself is a way out: a name can carry a few bytes to whoever runs its zone. `dns.gate: connect` (the default) lets
lookups pass without a prompt, but limits them to 50 per second with a burst of 100 per machine, 253 characters, A and AAAA only,
and logs and counts them; **a lookup is not free of consequence and the docs say so.** `dns.gate: strict` holds a lookup of a name
no rule allows exactly like a connection (the prompt reads "look up"); approving it creates the name rule.

In `proxy` mode there is no DNS in the guest at all: the name is the proxy request's text and the host resolves it.

## Dialing (both modes): `internal/egress/dial.go`

One function dials every outgoing connection of the feature. It never uses the system's proxy settings and:

1. Resolves a name with the host's resolver; IP literals are used as they are (IPv4-mapped IPv6 is unmapped).
2. Drops from the answers every address `refuse.go` refuses; none left means refuse with "resolves to a private address".
3. Dials the rest in order, with a `net.Dialer.Control` hook that applies the same check to the **connected address of each
   attempt** (so a redirect of the dial, a race with a changed answer, or an address chosen by Happy Eyeballs cannot slip by).
4. Applies the connect timeout (15 s), a per-machine connection count, and optional rate limit (`limits.bytes_per_second`).

`refuse.go` is a table, tested with about a hundred addresses: IPv4 `0.0.0.0/8`, `10/8`, `100.64/10`, `127/8`, `169.254/16`,
`172.16/12`, `192.0.0.0/24`, `192.0.2.0/24`, `192.168/16`, `198.18/15`, `198.51.100/24`, `203.0.113/24`, `224/4`, `240/4`, and
any address of an interface of the host (re-read at each dial) or of an Incus network; IPv6 is **allowed only in `2000::/3`**
minus `2001::/32` (Teredo), `2001:db8::/32`, `2002::/16` (6to4 can embed a private IPv4) and `2001:10::/28`, so `::1`, `fe80::/10`,
`fc00::/7`, `ff00::/8`, `64:ff9b::/96` and the rest are out. The daemon's own listeners (the web UI, the narrow socket, the
Incus HTTPS address) are covered because they are on the host's addresses; `cap.deny` takes the rest (a **hairpin to the host's
public address behind a NAT** is not detectable from here: the docs tell an administrator to list it).

## The policy engine: `internal/egress`

Files: `policy.go` (rules, evaluation), `refuse.go`, `store.go` (persistence), `pending.go` (approvals), `names.go` (name table),
`dial.go`, `dns.go`, `proxy.go`, `service.go` (per machine attachments, the bus), `audit.go`, and `egresstest` (fakes).

**Rule** (also the API object `EgressRule`):

```go
type Rule struct {
    ID       string    // "r_" + random; stable
    Env      string
    Machine  string    // empty: the whole environment
    Action   string    // "allow" | "deny"
    Host     string    // "example.com", "*.example.com" (one label), "**.example.com" (any depth, not the bare domain), "203.0.113.5", "10.0.0.0/8", "*"
    Proto    string    // "tcp" | "udp" | "any"
    Ports    []PortRange // empty: any
    Source   string    // "spec" | "person" | "daemon"
    Expires  time.Time // zero: never ("allow once" sets it to now + once_seconds)
    Once     bool      // made by "allow once"; shown as such
    CreatedAt time.Time
    CreatedBy string   // "web:<login label>", "socket", "vagrantfile"
    Hits     uint64; LastHit time.Time // counters; flushed at most once a minute
}
```

Names are lower-cased, a trailing dot dropped, converted to ASCII with `golang.org/x/net/idna`, and checked: a leading `*.` or `**.` only,
no other `*`, no whitespace; a pattern that is an IP or a CIDR is canonicalised.

**Order of evaluation** for a destination (name or address, protocol, port) of a machine:

1. **Always refused** (`refuse.go`, and `cap.deny`): refuse, not promptable, not overridable, and a rule that would allow it cannot be saved.
2. **Cap**: if `cap.allow` or `cap.ports` is set and the destination is outside it: refuse (`egress_cap`), not promptable.
3. **Deny rules** (any source, environment-wide or this machine's): refuse. Deny beats allow, so a person's later "allow" never
   overrides a project's deny, and the UI says "blocked by the project's rule; edit the Vagrantfile".
4. **Allow rules** (any source, unexpired): allow.
5. **Otherwise**: if `ask` (the machine's and the daemon's) is true, **pending**; else refuse.

Rules from `source: spec` are replaced as a set at each `up` or `reload` from the Vagrantfile and cannot be edited through the API
(`409 rule_from_vagrantfile`); the person's rules are kept apart in the daemon's state, so `up` never touches them; a daemon's
`cap` is applied when rules are read, so lowering a cap takes effect on rules already saved (they show `capped: true`).

**Pending requests** (`pending.go`). Key: (environment, machine, destination key, proto, port), the destination key being the
name when known and the address otherwise. A repeat while one is waiting only increments `attempts` and extends `last_at`, so
retries never raise more prompts. One decision resolves all waiters of the key: every held connection of that key continues
(allow) or is refused (deny). Per machine: at most `pending_per_machine` (8) distinct keys; a ninth gets `429 limit` at once. A
machine whose prompts were denied or expired five times in ten minutes is **muted** for ten minutes (new unknown destinations
are refused without a prompt, and one summary prompt says so with a button to unmute), so a guest cannot flood a person's screen.
Prompts are in memory only; a daemon restart drops them and the guests ask again. The hold is `hold_seconds` (default 120). A
request that timed out stays listed as `expired` for ten more minutes, and a decision on it still saves the rule, so that the
guest's retry succeeds at once.

**Decisions.** `POST` with `decision` (`allow`|`deny`), `scope` (`once`, `machine`, `environment`) and an optional `rule` (the
pattern, ports and protocol the person chose; the server also returns **suggestions** so that every client offers the same:
exact name and this port; the registrable domain with `**.`; any port). `allow` + `once` makes a rule with `once: true` that
expires after `once_seconds` (default 300), because a single connection is not what a person means when a package manager opens
six; `deny` + `once` refuses the waiters and the same key for 60 s without a prompt. The other four are saved rules
(`source: person`). Decisions are remembered across restarts in the daemon's state; the creator is recorded.

**Persistence.** `<StateDir>/egress.json`, `0600`, written atomically (same pattern as `internal/tailnet/store.go`), versioned.
Rules of an environment are removed when its last machine is destroyed (`destroy` calls `Service.ForgetEnvironment`); rules
survive `halt`, `up`, `reload` and a machine being made again under the same environment.

**Audit.** (Since 2026-12-23 a rule that is created, changed or deleted is not here but in the permanent change log, `GET /changes?kind=egress-rule`, [change-log.md](change-log.md): by a person, the Vagrantfile's sync as a difference, `ask`, forgetting an environment.) Every prompt shown, decided, expired or muted, and aggregated refusals (per machine,
destination and minute) are slog lines and entries of `<StateDir>/egress-audit.jsonl` (10 MiB, 3 files), and the last 500 per
environment are in memory for `GET .../egress/log`. Connections that a rule allows are counted on the rule, not logged one by one.
Nothing logged holds a guest's payload; destinations are guest-supplied text and are escaped like other guest text in logs.

## The API (api/openapi.yaml first; tag `egress`)

| Request | Answers |
|---|---|
| `GET /egress` | `EgressOverview`: `enabled`, `helper` (`state`: `ok`, `absent`, `down`, `unsupported`, and `message`), the effective configuration (`force_isolation`, `allow_via`, `ask`, `hold_seconds`, whether a cap is set), and `pending`: every request waiting, all environments. Always `200`. Also the payload of the `egress` event. |
| `GET /environments/{env}/egress` | The environment's rules, pending and each machine's `EgressMachine` (isolation, via, network, address, agent state, counters). |
| `GET /environments/{env}/machines/{m}/egress` | One machine's `EgressMachine`; `404` for a machine that does not exist. |
| `GET, POST /environments/{env}/egress/rules` | List; add a rule (`EgressRuleSpec` plus `machine`, `expires_in`). `400` naming `host`, `ports`, `proto`; `egress_refused_destination`; `egress_cap`; `409 too_many_rules`. |
| `PATCH, DELETE /environments/{env}/egress/rules/{id}` | Edit or remove a person's rule; `409 rule_from_vagrantfile` for a spec rule. `DELETE` of a rule that is gone answers `200`. |
| `POST /environments/{env}/egress/forget` | Removes every rule that is not the Vagrantfile's; answers `{forgotten: n}`. |
| `GET /environments/{env}/egress/pending` | The environment's waiting and recently expired requests. |
| `POST /environments/{env}/egress/pending/{id}` | A decision (`EgressDecision`). `404` unknown id; `409 already_decided` with the standing decision when another window decided first (idempotent for the same answer). Answers the resulting rule, if any. |
| `GET /environments/{env}/egress/log` | The audit entries in memory, `since` and `limit`. |
| `GET /events` | A new `StateEvent` kind `egress` (`EgressOverview`), sent after the first state of the stream and after each change, as `tailnet` is. |

**Who may call.** Reads and decisions go on the web listener (a session) and the Unix socket, and nowhere else: an MCP token
reaches `/mcp` alone, there is no MCP tool, and the guest cannot reach either listener (loopback and the host's addresses are
refused). Decisions and rule changes over plain `http://` at an address that is not loopback answer `403 insecure_origin`, as the
tailnet routes do (`insecureOrigin`), and each is logged with the kind of listener. Spec `egress` can be sent by anyone who can
send a spec (`up`), and the daemon's cap and forced isolation bound it; the MCP tools cannot create machines.

New error codes in `api` (beside `CodeTailnetOff`): `egress_off`, `egress_unavailable`, `egress_refused_destination`, `egress_cap`,
`isolation_forced`, `already_decided`, `rule_from_vagrantfile`, `too_many_rules`. `api/egress_contract_test.go` compares the Go
types with the contract's properties, as `tailnet_contract_test.go` does.

Operations: while a machine's `up` or provisioner waits for a prompt, the operation emits a step (`Waiting for approval:
web -> archive.ubuntu.com:443`), so `wei up` shows why it stands still and where to approve.

## The web UI

**The popup** (`web/src/components/EgressPrompts.tsx`, mounted in the shell beside `Toaster`; state in `web/src/lib/egress.ts`
from the `egress` event). Not a modal and not a toast: toasts vanish, a modal blocks the work that triggers the request.

- A **tray** docked at the bottom right, `role="region" aria-label="Network access requests"`, with one card per pending
  request; it opens by itself when one arrives and can be collapsed to a **shield button with a count** in the top bar (always
  visible while anything is pending or the environment is isolated). The page title gets `(2) ` in front while any waits.
- Card: `web (shop) wants to reach archive.ubuntu.com:443 (tcp)`, `via proxy|transparent`, `3 attempts, first 12 s ago`, a countdown
  ("waits 1:48 more"; not announced every second), the addresses and "no name known" when an address has none, and the
  machines that asked. Buttons: **Allow once** (the tooltip says five minutes), **Allow always** with a menu (this name and port;
  this name, any port; `*.domain`, any port; only this machine), **Deny**, and **Deny always**. Defaults follow "Decisions".
- Accessibility (see `design-system.md`): focus is **not** stolen; the region is `aria-live="polite"` and announces one line per new
  request ("Network request: web wants archive.ubuntu.com port 443. 2 waiting."); every control is a button with a visible
  label; the tray is reachable by a landmark and by the top-bar button; Esc collapses; the countdown is text, not colour alone.
  A browser notification is **opt-in** (a checkbox on the Network section, off by default; a request carries guest-supplied text).
- **Several tabs and people.** The `egress` event goes to every open `/events` stream, so every window shows the same cards; a
  decision removes the card everywhere. A late `POST` gets `409 already_decided` and the card says "Already allowed in another
  window" and vanishes. Guest-supplied text (the destination) is rendered as text, never as HTML or a link, and long names are
  truncated in the middle with the full text in the title.

**The environment's Network section** (`web/src/components/EnvEgress.tsx`, in `EnvironmentCard`/the environment page): each
machine's chip (`Isolated alone`, `Isolated with peers`, `via proxy`...), the agent's state (`egress_down` with the reason), the
rules table (source badge: Vagrantfile, You, Daemon; allow or deny; destination; protocol and ports; hits; last used; expiry;
delete, except for the Vagrantfile's), an add-rule row with the same grammar as the Vagrantfile, the recent log with filters
(allowed, denied, refused), and "Forget my rules". Capped rules show why.

**The launch form** (`LaunchDialog.tsx`, `web/src/lib/launch.ts`: `LaunchForm`, `launchBody`, `checkLaunch`): a "Network" disclosure
with three radios (Normal; Isolated, the machines of the environment can talk to each other; Isolated, alone), then "How it
reaches the internet" (Proxy; Transparent, disabled with the reason when the host has no helper; Not at all), a textarea of
allowed destinations (one per line) and "Ask me when something else is needed". When the daemon forces a level, the weaker
choices are disabled with its sentence. `FIELD_POINTER` in the dialog gets `/egress/...`, so errors appear at the fields.

`web/mock/server.mjs` gets the routes and an `egress` SSE with a control (`/__mock/egress`) to raise requests; `schema.d.ts` is
generated.

## The command line (`internal/vagrantcli/cmd_egress.go`, kong, like `TailnetCmd`)

```
wei egress status [machine...]                    # isolation, via, state, counters, "N waiting"
wei egress pending [-w|--watch]                   # list; with --watch on a terminal, asks for each: (o)nce (a)lways (d)eny (n)ever
wei egress allow <dest> [--machine M] [--once]    # answers a waiting request for <dest>, or adds a rule
wei egress deny <dest> [--machine M] [--once]
wei egress rules [--env E]                        # list;  `rules rm <id>`
wei egress log [-f]
```

The same `machineArgs` and environment selection as `tailnet`, the same questions before a broad rule (`*`, `*.tld`), exit
status 0 on success and 1 on `not found`. `wei up` of an isolated machine ends by saying how many requests wait. Kong tree,
completions, the man page and `docs/cli.md` gain the command (completion handles three levels since `tailnet key set`). It uses
the Unix socket, which is a person by file permission.

## Guests

- **Linux containers and VMs** with an agent that has `egress/1` (and `net-hosts/1` for peers): everything above.
- **Windows VMs.** `isolation` `alone` or `peers` with `via: none` works (no card, or the isolated card; the Windows agent
  already takes addresses through its own network code `winnet.go`; the Incus agent's known viosock fault in
  `docs/windows.md` is unrelated). `via: proxy` is **built in phase 2** (owner, 2026-12-22): the agent listens on loopback and
  sets the machine-wide WinHTTP proxy and the users' WinINet proxy settings, plus `HTTP(S)_PROXY` in the machine environment,
  and puts back what it found when the machine leaves proxy mode (**Built**, never run on a real Windows: see "Windows proxy as built"). `transparent` is not possible: there is no
  Wintun (`link_other.go` says so for the tailnet already). Stated in the docs.
- **An agent without the capability** (the machine's agent is older, or has `egress/1` but not `net-hosts/1`): the machine is
  isolated anyway (the host did that), and its egress state is `egress_down` with the sentence "update the agent in the machine"
  (`agentupdate`; `up` updates it first when it can, by exec, which an isolated machine allows). Never a state that is open.

## Plugins as subjects of egress (2026-12-29: a design, written, waits for the owner)

This document knows machines only. How a plugin's container (Gossip's, and a third party's) becomes a subject of the same service, which
modes apply (the proxy only), who may write its rules, how the daemon adds a credential so that the plugin never holds it, and what the tests
are: [plugin-egress.md](plugin-egress.md). Nothing of it is built; the decisions above are unchanged.

## Security

Guests are untrusted (AGENTS.md); every row is a test that fails without the rule.

| What the machine tries | Result |
|---|---|
| Connect to a private, loopback, link-local, multicast or reserved address, to the host's addresses, or to the Incus or daemon endpoints | refused before any prompt: proxy `403 refused`, transparent RST; never reaches a person |
| A name that resolves to a private address (DNS rebinding), or whose answers mix public and private | the private answers are dropped, none left means refuse; the dial re-checks the connected address |
| An address with the same text as a name rule (`CONNECT 1.2.3.4`) | an IP is judged by IP and CIDR rules only; a name rule is never a rule for an address that the name did not resolve to for this machine |
| `Host` or SNI that differs from the connection | not inspected (connection-level filter, stated); for plain HTTP the agent rewrites `Host` to the authority it asked the host for |
| A proxy request with a hostile target (`CONNECT a b:1`, a 300-character name, `host:99999`, an `@`, a control byte, a `https://` absolute URI) | `400`/`403` in the agent; the host validates again (same function, in `internal/egress`); fuzz test |
| Forged source address or fragments or odd protocols on `wei1` | dropped and counted (as `vtun`) |
| Packets to `198.18.0.1` other than DNS and ping | dropped; the stack has no other service |
| A flood of connections, of new destinations, of lookups | per-machine caps and rates, `429`, mute; counted; other machines and the terminal unaffected |
| Raising prompts to hide a harmful one, or a name that looks like another (`paypa1.com`, an IDN) | at most 8 waiting per machine; names are shown in ASCII (punycode) with the Unicode form beside it and a note when they differ |
| A second machine of the environment (`peers`) | it is a peer: reaches the other machine's own services, as designed; it cannot reach the host (S1) or anything else. **What a compromised peer can do to the others** (poison ARP, steal a MAC, impersonate the gateway or a peer to the host, spoof DHCP and RAs, read flooded and broadcast frames) is not stopped today; study and plan in [peers-isolation](peers-isolation.md) |
| A guest that approves its own request | cannot: no listener it can reach takes a decision, and an MCP token cannot |
| A Vagrantfile that allows `*` | bounded by the cap; shown as a Vagrantfile rule; see open question 3 |
| The proxy or the link going away | `503 away`, or the agent answers ICMP unreachable at once; no hang |
| The daemon's restart | agent listeners stay; pending prompts are lost; rules stay |
| A machine asks for the CA's key, or for the key's file | it is never sent: the agent gets the certificate only (`PUT /v1/egress/ca` takes a PEM CERTIFICATE and refuses anything else, a key included); `egress-ca.json` is 0600 in the daemon's state directory; the e2e and unit tests scan the machine's files for `PRIVATE KEY` |
| A machine reads the value of a header that a rule adds | the value is in `egress-secrets.json` (0600, apart from the rules) and goes nowhere but the upstream request; no API answer, event, log line, audit entry or agent message has it (a test scans each for a sentinel); the CLI takes it from a file, stdin or the terminal, never an argument |
| A machine makes the host add its credentials to another destination | a rule with headers must name a host (never `*`, an address or a CIDR); the request's `Host` must equal the name of the connection (the SNI the certificate was made for, or the CONNECT name) or it is answered 421/403 and not carried; the upstream TLS verifies that same name |
| A machine sends its own `Authorization` (or `X_Api_Key`) so that both reach the server | the header and its underscore spelling are taken off before the host's is set |
| A machine downgrades inspection: skips the CA, uses another SNI, h2, a second request with another Host, a request body that hides a second request, `Upgrade` | an agent that can't install the CA makes the connection refused, never uninspected; the hello is checked as in R2 and the certificate is only for that name; only http/1.1 is offered; the Host of each request is checked; the host reads the request and writes it again (no byte of the machine's framing reaches the server); a 101 is carried on only after the host judged the request that asked for it |
| A machine uses the CA of another environment, or an environment uses another's | the store refuses an entry whose tag does not match the environment; the agent refuses a CA of another label while one is installed; a leaf is signed by the environment's own CA only |
| A server whose certificate does not verify | 502 to the machine with the reason; nothing (including a credential) is sent to it |
| A Vagrantfile or an MCP token that sets credentials | the Vagrantfile loader refuses the key naming it; the spec has no such member (unknown field); MCP has no tool for egress and the API route refuses plain http from another computer |

What it does **not** do, stated in the docs: it does not stop data leaving to a destination a person allowed; a name can carry a
few bytes through DNS in transparent mode (rate-limited); a person who allows `*` allows everything public; an allowed shared
address (a CDN) is shared with other names.

## Tests

Fakes that behave like the real thing (AGENTS.md: a bug found on a real Incus gets the fix, the fake, and a test).

- **Fake Incus** (`internal/incus/incustest`): devices of `type: none` that mask profile devices, in `ExpandedDevices` too;
  networks with `ipv4.address=none`; ACL objects (`security.acls`, deleting one in use is refused, deleting a network with
  cards is refused); the new `API` methods. `internal/machine`: `Build` with masks, `IsolatedBridgeName`, `IsOurIsolated`
  (a `prv` or foreign network is never matched), `SpecHash` ignores `allow` and `ask`, the address allocator.
  `internal/engine/incusengine`: lifecycle tests with the fake (create, share, remove; failed `up` removes what it made; foreign
  network of that name refused; destroy leaves nothing).
- **Policy** (`internal/egress`): table tests of `refuse.go` (about 100 addresses, IPv4-mapped, 6to4, NAT64); order of
  evaluation; deny beats allow; cap lowered after saving; pending dedupe and coalescing; hold and expiry with a fake clock;
  mute; persistence round trip and corruption; audit rotation; the name table and name rules over addresses; `idna` cases.
  Fuzz: the proxy request parser (agent and host), the DNS handler, `EgressOpen`. Run under `systemd-run MemoryMax` (journal).
- **A fake internet.** `Dial` and the resolver are fields of `egress.Options`; `egresstest` supplies public-looking addresses
  (`8.8.4.4`) mapped to listeners on loopback, **after** the refusal check ran on the requested address. For the E2E harness,
  which runs the real `weid`, the same hook exists only in a build with the tag `egress_test` (`internal/egress/seam_test_on.go`),
  and `cmd/weid/release_test.go` gains a check that the release binary is built without it. No configuration key or environment
  variable weakens the refusals.
- **Agent** (`internal/agent/guest`): the proxy with a real HTTP client for CONNECT, absolute URI, `Upgrade`, keep-alive,
  half-close, big bodies; every refusal shape; files written and removed (idempotent, marked, other content untouched);
  `libcfree_test.go`; `TestWeidHasNoNetstack`. Link with `wei1` follows the existing link tests (`link_put_test.go`).
  Host (`internal/agent/host`): `DialEgressControl` against a fake agent over `net.Pipe`, with the mux adversary tests extended
  to the reversed roles.
- **Helper** (`internal/egress/stack`, `cmd/wei-egress`): a lab like `internal/tslab`: a stack, a fake guest that writes frames,
  a fake daemon on the mux; TCP echo, half-close, hold then allow and hold then deny (RST seen), UDP flows and drops while
  pending, DNS answers and refusals, hostile frames (as `TestHostileFrames`), flood bounded, a stalled guest does not stall others.
- **E2E scenarios** (`e2e/scenarios`, Starlark; podman target, containers; VMs with `--target host`; the fake target where it
  can): `isolate_alone` (no card; `ip -o link` shows `lo`; forward and SSH work), `isolate_peers` (two machines ping each other
  by name, boot time bound), `isolate_hostile` (S1: a listener on the host's `0.0.0.0` and loopback, raw packets with spoofed
  sources and MACs from the guest, ARP for the host's addresses; nothing arrives; a `prv` network's behaviour unchanged),
  `isolate_cleanup` (destroy removes the network and ACL and nothing else; a foreign network of a similar name survives),
  `isolate_forced` (daemon config), `egress_proxy_basic`, `egress_proxy_prompt` (the request waits, the API lists it, the CLI
  allows it, the curl in the machine finishes; a denial gives `403` with the body; a timeout gives `504`; a late approval makes
  the retry pass), `egress_cap`, `egress_refused` (loopback, the host's address, a rebinding name), `egress_transparent_tcp_udp_dns`,
  `egress_daemon_restart` (rules stay, listener reattaches), `egress_old_agent` (state `egress_down`, still isolated),
  `egress_vagrantfile` (pre-listed rules, replaced on `up`, spec rules not editable), `egress_recreate`. New builtins in
  `internal/e2e/builtins_egress.go` (`egress_pending`, `egress_decide`, `origin_start` for the fake internet); `make e2e-docs`
  regenerates the builtin reference.
- **Browser** (`web/e2e/egress.spec.ts`, mock): a request raised through the mock control shows the tray; Allow, Deny and the
  menu; two pages, the second gets `already_decided`; keyboard-only; the shield button count; guest text with `<script>` and
  a 300-character name rendered as text; the launch form with forced isolation; axe in `a11y.spec.ts` with the tray open.
  `web/src` unit tests for `lib/egress.ts` and `lib/launch.ts`.
- Before done: the list in AGENTS.md, plus `make e2e-podman` and the new scenarios on `--target host` in the dev distribution.

## Phase 2 as built (Linux guests): where it is different

Phase 2 is in `internal/egress` (policy, pending, audit, dial, peek, relay, proxy, service, api; `dest` for the destination syntax),
`internal/agent/guest/egress*.go` (the listener and the settings), `internal/agent/host/egress.go`, `internal/engine/egress.go` with
`incusengine/egress.go`, `internal/rest/provision/egress.go`, `internal/vagrantcli/cmd_egress.go`, the Vagrantfile's `egress_*`
keys, and the e2e harness (`internal/e2e/origin.go`, `builtins_egress.go`, `e2e/scenarios/egress_*.star`). What differs from the text above:

- **Programs (R8):** on Windows see "Windows proxy as built"; on Linux, TCP has no `SO_PEERCRED`, so the agent finds the program by the connection's socket inode in `/proc/net/tcp*`
  and `/proc/*/fd` (`egress_peer_linux.go`). It is shown, never a condition of a rule.
- **Questions** are keyed by environment, destination, protocol and port, with the set of machines that asked; one answer serves all.
  A question that nobody answers ends in a 504 and stays listed as expired; the next try raises a new one. Five denials in a row
  mute a machine (a synthetic entry in the list; `unmute` route and command). Two windows answering at once: the first wins
  (`already_decided`), serialised per question.
- **Rules of the Vagrantfile** are kept in `egress.json`, replaced per (environment, machine) whenever the spec is applied, and
  evaluated at read time against the current cap and `egress.spec_rules` (`honor`, `propose`, `ignore`); a spec deny always holds;
  `Adopt` turns proposals into the person's rules. `ask` is in the policy file, not in the spec hash (it is not a reason to restart
  a machine). A rule for an environment can't be deleted by a person when it comes from the Vagrantfile (`rule_from_vagrantfile`).
- **R5 and R2** need the host to read the bytes, so the host parses one HTTP request per connection (`Connection: close`) and
  answers a restricted request with HTTP 403 and `X-Wei-Egress: denied`. ECH is closed unless the rule says `ech: allow`. A
  protocol that does not match the port (R1) is closed and audited. The rule fields added to the spec are `protocol`, `ech`,
  `during`, `expires_in`, `until_stop`, `methods`, `path_prefixes`.
- **Refused set** is a little stricter than the table in the design: `2001::/23`, `192.88.99.0/24`, `3fff::/20`, the names `localhost`,
  `.local`, `.internal`, `.lan`, `.home.arpa`, and any range that lies inside a range of the computer's own addresses (a rule for
  it is refused: `Refuser.CheckPrefix`). The host's addresses are read again when connecting, and the check is on every address
  a name resolved to, at dial time. A test (`weaken_test.go`) shows that no key of the configuration widens the set.
- **Only a person decides:** the REST calls that change what machines may reach are refused over a plain-`http` origin of another
  computer (`insecure_origin`, as for the tailnet); guests have no way to the REST at all; MCP has no tool for it.
- **Caps** `connections_total` and `pending_total` were added to the per-machine limits. `hold_seconds` has a floor of 5 and
  `once_seconds` of 10 (to keep a scenario short, not for any safety).
- **mux:** `Stream.Close` sends a reset when the peer has not finished, and a reset drops what the peer has not read. So every
  place that answers and closes (a refusal, a restricted HTTP request, the end of a response) does `CloseWrite`, drains the
  peer's side for a bounded time (5 s, 1 MiB), and only then closes (`refuseReply`, `finish`). Before that, short responses and
  the tail of big downloads were lost, found by `service2_test.go`.
- **Windows:** `via: proxy` is built; see "Windows proxy as built" below. `transparent` is refused naming `/egress/via`.
- **Test seam:** the build tag `egress_test` (`internal/egress/seam_on.go`) lets the daemon map public-looking addresses and names to
  servers a scenario started (a file `WEI_EGRESS_TEST_ORIGINS_FILE`, read at each dial), always after the refusal check. A test
  build never dials anything real. `daemon-fake` and the e2e package (`weid-egress-test`) have it; the shipped daemon does not
  (`scripts/check-release.sh`, `TestShippedDaemonHasNoEgressTestSeam`).
- **Rules that end on their own:** `until_stop` rules end when the machine's control stream ends (the machine stopped, however
  briefly) and when the daemon starts (it can't know what happened while it was away).


## Windows proxy as built (phase 2, never run on a real Windows)

The listener, the control stream and the manager are the portable code (`egress.go`, `egress_proxy.go`); the Windows agent says
`egress/1` (an `init` in `egress_settings_windows.go`) and `egressCanRun = true`. The host needed no change but the removal of the
refusals (`internal/machine/guest.go`, `internal/vagrantcli/mapping.go`: `transparent` stays refused on Windows, naming
`/egress/via`; `peers` on Windows is as phase 1 left it, refused: the agent writes neither addresses nor a hosts file there) and the
fake agent (`incustest`), which now answers for a Windows machine with Windows' settings text.

- **Files.** `egress_winsettings.go` (no build tag: the logic, the saved record, the connection-blob codec, the bypass list),
  `egress_settings_windows.go` (the registry, hive loading, the WinHTTP call, the broadcast; each function is one documented call),
  `egress_peer_tcptable.go` (no tag: the parser of `GetExtendedTcpTable` rows and the match of a connection's two ends) and
  `egress_peer_windows.go` (R8: the table, then `QueryFullProcessImageName` and the token's account; a protected process is a
  number only). The logic runs on Linux in tests against `fakeReg`/`fakeWinSys` (`egress_winsettings_test.go`).
- **Three places** (decided with reasons; the per-user choice is the one that matters):
  - *WinHTTP, machine-wide.* Through `WinHttpSetDefaultProxyConfiguration` (named proxy, `127.0.0.1:<port>`, bypass
    `localhost;127.*;[::1]` plus the host's `no_proxy`), not by writing the `WinHttpSettings` registry blob: the blob has no
    public format, the function is documented. The raw value that was there is saved and put back byte for byte, so no format
    is ever written or round-tripped. After the call the value is read again, and that is what Remove compares with.
  - *WinINet, per user, in every hive.* The agent is SYSTEM and has no `HKCU` of the people. The alternative was the machine-wide
    policy `ProxySettingsPerUser = 0` with the settings under `HKLM`: one place, no hive loading, but the Internet Options page
    greys out, Edge and Chrome treat it as managed, and whether WinINet then reads `ProxyEnable`/`ProxyServer` under `HKLM`
    (rather than the connection blob) is less certain than the per-user values every script sets. So: `ProxyEnable`,
    `ProxyServer`, `ProxyOverride` in `HKU\<SID>` for every loaded hive (`.DEFAULT` is SYSTEM's, which services use; `_Classes`
    skipped), in the `NTUSER.DAT` of every `S-1-5-21-*` and `S-1-12-1-*` profile of `ProfileList` that is not loaded (loaded under
    `HKU\wei-egress-<sid>` with `SeBackupPrivilege` and `SeRestorePrivilege` enabled for the moment, unloaded after, retried ten
    times), and in the Default profile's file (the `Default` value of `ProfileList`), which new users are copied from. The paths
    come from the machine's own registry and are used only by the agent in that machine. When a profile has the connection blob
    `Connections\DefaultConnectionSettings` and it parses (version, counter, flags, three counted strings, a tail kept as it is:
    the layout seen in real values, not published), its flags become "direct+proxy", "detect automatically" and "script" are
    cleared (an isolated machine can't use them, and WPAD would only delay) and the counter grows by one; a blob that does not
    parse is left alone with a warning. A profile with no blob does not get one. A hive that can't be loaded (a locked file) is a
    warning and is tried again at the next Apply.
  - *Environment.* `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` (REG_SZ, one spelling: the names are not case-sensitive) in
    `HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, then `WM_SETTINGCHANGE "Environment"` through
    `SendMessageTimeoutW(HWND_BROADCAST)` (user32, pure Go). From the service in session 0 it reaches that session's windows only,
    so a signed-in user's already running shell keeps the old environment until the next sign-in; the registry settings above
    are read fresh. Running a helper in each user's session for the broadcast was left out.
- **The record** (`<state>\egress-settings.json`, mode 0600, format version 1) lists every value the agent wrote: scope (`machine`
  or the hive id), key, name, whether it existed, the type and bytes it had, and the value it left (`Wrote`). The record and the
  intent are saved *before* the write, so a crash leaves something Remove understands. Apply: a place with a record keeps its
  original and is only brought to what is wanted (a new port, a drifted value); nothing is written when it already is, which is
  what makes a restart or an upgrade a no-op (`TestWinApplyIsIdempotentAcrossRestartsAndKeepsTheOriginal`). Remove puts the
  original back only where the value is still the one the agent left; one that a person changed since, or that is already as it
  was, is left (a log line), and the record is dropped for it. A place that can't be reached stays in the record and Remove
  answers an error, so a later Remove retries. A record of another format or not readable stops both Apply and Remove without
  writing. The record of a profile that no longer exists is dropped. Creating a key that was missing is not undone (an empty
  `Internet Settings` key is left in a profile that had none).
- **Agent uninstall.** `wei-agent uninstall` calls `guest.RemoveEgressSettings(stateDir)` after the service is stopped: it reads the
  record, puts everything back, and removes `egress.json` so that a reinstalled agent does not start the proxy before the daemon
  has said so. Failures are listed in the uninstall's error. A new agent at the same state folder takes over the record.
- **Differs from Linux, on purpose:** an existing proxy setting in these places is replaced while in proxy mode (an isolated
  machine can't reach a proxy of its own) and restored after; Linux leaves a foreign dnf proxy alone.
- **Unproven on a real Windows** (it was written from the documentation): that `WinHttpSetDefaultProxyConfiguration` from SYSTEM
  takes effect for new WinHTTP sessions and writes the value read back; that `RegLoadKey` of a signed-out user's file works
  and unloads promptly; that `HKU\<SID>` values are noticed by a running Edge/Chrome without the user's help (WinINet
  registers change notifications in each process, but Chrome reads the proxy at start and on network change); the blob layout
  on every Windows version; a bypass entry in CIDR form (Windows 10 and later accept it in WinINet's list, WinHTTP's is not
  documented to); that the program lookup finds the row of a loopback connection in both address families; the IPv6 table's
  row size (56 bytes, from the header). `peers` on Windows and `transparent` are not done.

## Phase 4 as built: the host-side transparent way out (default for `peers`)

Code: `internal/isolate` (the helper's table and `transparent`/`features` ops), `internal/egress/{transparent,dns,origdst_linux}.go`
(listeners, resolver, `SO_ORIGINAL_DST`), `admit`/`judge` in `proxy.go` (the one policy path of both ways out),
`internal/engine/incusengine/isolate.go` (`syncTransparent`, the gateway config, `guestNetwork`), the guest agent's route and
resolver (`internal/agent/guest/{route,resolver_unix,winnet,winnet_dns}.go`), and the scenarios `egress_transparent_*`.

What differs from the text of decision 13 above:

- **Ports are global settings**, `egress.transparent_port` (3129) and `egress.transparent_dns_port` (5300), pushed to the helper
  with the cards. Not per bridge. The daemon listens on each gateway address (`IP_FREEBIND`, so a listener may start before
  the address is up), TCP for connections, TCP and UDP for DNS.
- **The redirect leaves the bridge's own /24 alone.** With `br_netfilter` loaded the peers' frames pass `prerouting` with the
  bridge as the input interface, so a rule on "from the bridge" caught machine-to-machine traffic. The forward rule is per
  bridge (`iifname B oifname != B drop`), never "from any bridge", for the same reason.
- **nat and the card set exist only while a bridge has the transparent way out** (the table is otherwise what phase 1 made, so a
  host without `nft_nat` keeps `via: none` working). `output` accepts `ct state established,related` toward a bridge before
  its drop: the host's own answers to the machines' connections to the gateway.
- **The card set** is `ether saddr . ip saddr`, from the machines' records, sent by the daemon in `transparent` before a start
  (deduped by MAC and by address). A stale pair stays until the next sync. The helper's `Verify` checks the redirect and the set
  too, not only the drop rules.
- **Gateway** `10.99.<h>.1/24` is on every isolated bridge, with Incus's DHCP, DNS, NAT, firewall and routing off
  (`dns.mode=none`, `ipv6.address=none`). A bridge of phase 1 (no address) gets it at the next `up` (`ensureIsolated`).
- **`SO_ORIGINAL_DST`** is read in pure Go (`GetsockoptIPv6Mreq` returns the raw `sockaddr_in`). With conntrack, an
  unredirected connection returns its own destination rather than `ENOENT`, so the daemon rejects a connection whose original
  destination is its own local address (a machine that connects to the port directly): reset, no question, counted.
- **Machine lookup** is by (gateway, source address); the firewall has already tied the address to the card.
- **DNS.** A, AAAA are answered from the host's lookups; CNAME chains are flattened (the answer is the addresses under the name
  asked); HTTPS, SVCB and CNAME questions get an empty `NOERROR`; other types `REFUSED`; single-label and refused names
  `NXDOMAIN`; answers that are never reachable are dropped (and a name with only those is `NXDOMAIN`). A name with no rule
  raises a question of kind `dns` (port 0) and waits up to the hold time, then `SERVFAIL`; a deny is `NXDOMAIN`. The lookup
  has "any port" semantics (`Query.Lookup`): an allow rule matches whatever its ports and protocol, a deny rule only when it
  lists no ports (a deny of port 25 does not stop the lookup), the cap's ports are ignored. 50 requests a second per machine
  (burst 100), 32 in flight. Every answer is in the machine's ring, and so a later connection to that address is named.
- **R8 (program)** is unavailable: the daemon sees an address, not a process. The questions say so (`program` empty).
- **Defaults and refusals.** `EffectiveVia`: `alone` is `proxy`, `peers` is `transparent`; `via: transparent` with `alone` is
  refused naming `/egress/via`. A default that the daemon can't give (not in `allow_via`, `egress.enabled: false`, a missing
  kernel feature) is not an error of the spec: the machine is isolated with no way out and `wei egress` says why; an explicit
  `via: transparent` is refused naming the part (`nf_conntrack`, `nft_nat`, `nft_redir` or `nft_concat_sets`).
- **An agent without `net-gateway/1`** leaves the machine with no route: its state is `down` (`update the agent`), the
  machine is never open.
- **The agent's status** has to survive the host's validation: `validNetworkStatus` dropped `Routed` and `DNS`, so every real
  transparent machine stayed `down` while the fake agent (which skips validation) said `ok`. Found by the first podman run;
  fixed, with `TestNetworkStatusKeepsTheRouteAndTheResolver`.
- **A planning race** found on the way: `planMachine` released the isolated address claim right after planning, so two `peers`
  machines of one `up` could get the same address. Only ports are released there now (`releasePortClaims`).
- **Windows.** The agent sets the route (`CreateIpForwardEntry2`), the DNS (`netsh`), the hosts block, and says
  `net-gateway/1`. Written from the documentation, compiled (`GOOS=windows go vet`), **never run**; the layout of
  `MIB_IPFORWARD_ROW2` in particular needs a check on a real machine. The phase-1 refusal of `peers` on Windows is gone.
- **Not touched:** the web UI and the desktop app (they show `via` and the new states from the API as strings, the pending kind
  `dns` is new to them).

## Phase 3 as built: the web UI

Code: `web/src/components/EgressPrompts.tsx` (the tray, the cards, the shield), `EnvEgress.tsx` (the Network section),
`LaunchDialog.tsx` and `web/src/lib/{egress,launch}.ts` (pure logic, tested in `web/tests/egress.test.ts` and `launch.test.ts`),
`web/src/api/egress.ts` and the `egress` case of `web/src/api/state.ts`, the mock `web/mock/egress.mjs` (`/__mock/egress/*`),
`web/e2e/egress.spec.ts`. User text: `docs/web-ui.md` ("Network access"); the pattern: `.agents/docs/design-system.md`. What differs from
"The web UI" above:

- **(Superseded by "Web UI, second pass": the machines carry `isolation` now.)** **The shield is not "always visible while the environment is isolated".** Neither `Environment` nor `Machine` carries the isolation, and
  the overview carries none either, so the page can't know without a request per environment. It is shown while something waits and while
  the tray is open; the environment page's Network section is where an isolated machine is seen (one request, `GET .../egress`).
- **The `egress` event feeds the overview only** (`keys.egress`); an environment's rules, machines and pending list are asked again
  (`["egress-env", env]`, stale on every event, refetched by what is open). Connections that are allowed raise no event, so the log
  (`GET .../egress/log`) also polls every 10 s while the section is on the page.
- **One tray, one live line.** The tray is a `role="region"`, not a live region (its countdown would be read every second); a separate
  visually hidden `role="status"` says one line for each new request and for each answer taken or lost. Menus and tooltips open inside the
  tray (a portal `mount`), so that axe's `region` rule holds and the list that scrolls does not clip them.
- **Allow always** is a split button: the button is the question's own name and port for the environment (no `rule`), the menu is the
  daemon's `suggestions` (their `label` words, their `host` and `ports` as the `rule`) and "Only <machine>" (`scope: machine`; off with a
  reason when several machines asked: the contract says "the machine that asked" and there is no way to name one; superseded: `machine` names it).
- **(Superseded: the 409 carries `pending`, and the card says what stands.)** **A late answer** (`409 already_decided`) says "Already decided in another window" and not "allowed" or "denied": the error
  envelope does not carry the decision that stands (only `code`), so the card can't say which. The card stays 3.5 s with the note, then goes
  (`lib/egress.ts` `lingerWithNote`), whatever the event does meanwhile.
- **(Superseded: `POST .../egress/forget`.)** **"Forget my rules"** has no route of its own: the page deletes the rules whose `source` is `person` one at a time. A rule of the
  Vagrantfile has no button (`409 rule_from_vagrantfile` is never provoked). Editing a rule (`PATCH`) is not offered; delete and add.
- **Expired questions** (state `expired`) are listed in the Network section ("gave up waiting") with the same card; answering one makes the
  rule for the machine's next try (the contract says so). Muted machines show "Unmute".
- **The launch form** sends `egress: {isolation, via?, allow?, ask?}` only when the machine is isolated. `via` is left out when it is the
  default of the isolation (`peers` transparent, `alone` proxy), so the daemon's `via_default` stays true. A daemon that forces an
  isolation has that radio chosen and the weaker ones off with the daemon's sentence; `via` choices are off with the reason from the
  overview (`enabled`, `allow_via`, `helper.state` and `helper.message`, `transparent` with `alone`). Errors under `/egress/allow/N/...` are
  shown under the textarea as "Line L: reason" (N is the index of the rule, L the line of the text: blank lines and `#` lines are skipped).
  `FIELD_POINTER` knows `/egress/isolation|via|ask|allow...`.
- **Title.** `PageTitle` writes `document.title` on each route, so a `MutationObserver` on `<title>` puts the `(n) ` back.
- **Guest text** passes through `plain()` (controls, zero-width and bidi characters become U+FFFD), `middleTruncate` (the middle goes; the whole
  is in `title`) and `unicode-bidi: isolate`; it is never markup or a link. The program (R8) is "as the machine reports it". A browser
  notification (opt-in, `localStorage` key `wei.egress-notify`, only when `document.hidden`, `tag` = the question's id so tabs share one)
  carries the machine's name and the destination, both cut short, and nothing else.
- **Not done:** pictures in `docs/images/web-ui/` (the docs-screenshots specs would need the mock to hold a request and a rule list; left
  for a pass of their own), `inspect` and credentials of a rule (phase 6), the Overview cards' chips.
- **Missing from the API, built around:** an isolation flag on the machine or environment (above); the standing decision in `409
  already_decided`; a way to forget a person's rules in one call; the machine that asked, by name, for `scope: machine`.

## Phase 6 as built: HTTPS inspection (R6) and headers the host adds (R7)

Files: `internal/egress/{ca,secrets,inspect,inspection}.go` (the CA store, the secrets, the relay, the machines' trust state),
`internal/agent/guest/egress_ca*.go` (the agent's capability `egress-ca/1`, `PUT|GET|DELETE /v1/egress/ca`), the host client,
`incus.EgressAgent`, `engine.Egresser`, the fakes (`incustest`, `fakeguest`, `egresstest`, `fakeengine`), `api/egress.go`, the
REST handlers, `vagrantcli/cmd_egress.go`, the Vagrantfile loader.

Decisions, where the plan above left them open:

- **ALPN:** only `http/1.1` is offered, to the machine and to the server. A client that needs h2 fails its handshake and the
  audit says why. HTTP/2 inside would need a framing parser per stream for little gain; it can come later without an API change.
- **Inspect wins.** If any allow rule that covers a connection inspects, the connection is inspected; the covering rules that
  do not inspect count as "any request". Each request needs one rule that is satisfied; the headers come from the rules that
  were satisfied, the first rule that has a given header wins.
- **Validity.** `inspect` needs `allow`, TCP, protocol tls (the default for inspect) and no `ech: allow`; `methods` and
  `path_prefixes` are allowed with protocol http or with inspect. Headers (at most 8; token names; no `Host`, `Content-Length`,
  `Transfer-Encoding`, `Connection`, `Upgrade`, `Expect`, `TE`, `Trailer`, `Keep-Alive`, `Content-Encoding`, `Proxy-*`; value
  up to 4096 printable bytes without CR or LF) only on an allow rule that has exactly one of `inspect` or `protocol: http`
  and whose host is a name or `*.name`.
- **The Vagrantfile may set `inspect`** (subject to `egress.spec_rules`): inspection only narrows what an allow does, and the
  project already controls its guests. It can't carry a header: there is no member for it, and the loader refuses `credentials`,
  `header(s)`, `token`, `secret`, `password`, `authorization`, `api_key`, `bearer` naming the key.
- **PATCH of headers:** absent = keep; `[]` = clear; a header with no value keeps its stored value (400 `credentials/N/value`
  when it has none); with one, replaces it. `omitzero` carries the difference between absent and empty.
- **Secrets:** `egress-secrets.json` (0600) maps rule id to lower-cased header to value. `Rule.Credentials` has the names only.
  The store is pruned whenever the rules are saved. A rule whose value is gone fails closed (403), it does not send without it.
- **The CA:** ECDSA P-256 per environment, CN `wei egress CA <8 hex>` (a tag of the environment's name), a year, path length 0,
  renewed under 30 days, rotated by `POST .../egress/ca/rotate`; stored in `egress-ca.json` (0600) with the machines that were given
  it, so a removal survives a restart. Leaves: ECDSA, one key in memory, NotBefore now-6h, NotAfter now+24h, cached per name.
- **Trust state per machine** (`EgressMachine.inspection`: off, ok, pending, down, unsupported; reason; fingerprint). `Reconcile`
  looks at it every pass and at once after a rule change (a kick). A connection that a rule inspects waits for the machine to have
  the CA (up to 20 s, synchronously, for a machine that just started) and is refused with the reason otherwise. `unsupported` (agent
  without `egress-ca/1`, or a system without `update-ca-certificates` and `update-ca-trust`) is looked at again every 20 seconds (an agent that was updated is found then).
- **Agent:** Debian/Ubuntu/Alpine (`/usr/local/share/ca-certificates`, `update-ca-certificates`), Fedora/RHEL
  (`/etc/pki/ca-trust/source/anchors`, `update-ca-trust extract`), Arch, SUSE; the file is `wei-egress-<tag>` and only such files
  are removed; a file of that name that is not a certificate is not overwritten. Windows: `CertOpenStore(SYSTEM, LOCAL_MACHINE,
  "ROOT")`, add, delete by SHA-1 thumbprint, libc-free (`golang.org/x/sys/windows`); `wei-agent uninstall` removes it. A rotated CA
  replaces the old (the old is taken out first where the store keys by hash).
- **A connection keeps the rules it was made under**, as every connection did; with headers that means a connection made before a
  header was cleared fails closed on its next request (it does not send the machine's own header through unnoticed).
- The test seam gets the roots of the scenario's servers from `@root=<base64 DER>` lines of the origins file (build tag
  `egress_test`); a shipped daemon verifies against the host's own roots only.

Unproven: the Windows store code (compiled and vetted with `GOOS=windows`, never run), the distribution families other than
Debian/Ubuntu on a real system (tested with a rooted fake store that records the commands), HTTP/1.1 edge cases beyond what the
standard library parses (the host re-serialises a parsed request, so framing tricks are dropped, not forwarded).

## Web UI, second pass: the gaps of phase 3 and the web side of phase 6

Done on 2026-12-22 after phases 3, 5 and 6. Code: the same files as phase 3, plus the API additions below. User text: `docs/web-ui.md`
("Network access"), with two pictures (`egress-tray.png`, `environment-network.png`, made by `make docs-screenshots`; the other pictures
there were made before the shield and the chips and are due a remake).

**API gaps closed** (OpenAPI first; `api/egress_contract_test.go` and the REST tests cover each):

- **Isolation on the machine.** `Machine.isolation` (`peers`, `alone`; absent is none) and `Machine.egress_via`, from the instance's
  `user.wei.egress` record once the machine exists, and for one that is not made yet from its spec with the daemon's forced level
  (`incusengine.isolationView`). Not on `Environment`: it has machines, and a flag of its own would be a second answer to keep in step.
  The shield is shown while the feature is on and any machine of any environment is isolated (the environments are in the page already),
  and the Overview's machine rows carry chips.
- **`POST /environments/{env}/egress/forget`** answers `{forgotten: n}`: removes the rules whose source is not the Vagrantfile (the secrets
  of their headers are pruned by the save, as for a delete). The CLI has `wei egress forget`. It was `Service.ForgetPersonal` already.
- **`EgressDecision.machine`.** With `scope: machine`, names the one machine of a question that several machines asked; `400 /machine`
  when it did not ask or the scope is another. Absent keeps the old meaning (every machine that asked). The CLI's `--machine` is
  sent for a question too. An answer's `rule.inspect` had been dropped on the way to the saved rule (`pendingSet.Decide` copied the
  other restrictions only): fixed, with a test.
- **`ErrorMetadata.pending`** on `409 already_decided`: the question as it stands (`decision`, `scope`, `decided_by`).

**Web, as built.**

- **Card:** "Allow always" has one "Only <machine>" for each machine that asked (the old disabled item is gone); a late answer says
  "Already denied always in another window" (`standingNote`), from `ApiError.pending`.
- **Rule form** (`RuleForm` in `EnvEgress.tsx`) is one component for the dialog that adds a rule (the "Add a rule..." button in the rules table's foot, as built 2026-12-23: it had been a card under the table) and the dialog that edits one (`PATCH`,
  which replaces the rule: the form sends what the rule has, and what it has no box for, `protocol`, `ech` and `during`, is kept; "Lasts"
  is "As it is" by default, since an `expires_in` of 0 keeps the old end). A disclosure holds the phase 6 options: **Look inside HTTPS**
  (`inspect`), **Methods** and **Paths** (comma or blank separated; methods are upper-cased), and the **headers** form.
- **Headers are write-only.** Password boxes (`type=password`, `autocomplete=new-password`, `data-secret`), the value is in the
  component's signal while it is typed and nowhere else; it goes in the one request that sets it (`credentialsRequest`: undefined keeps,
  `[]` clears, a list replaces, a header with no value keeps its stored one) and every value is cleared from the form when that request
  has been sent, whatever the answer (a refused request says "type them again"). Replacing starts from an empty box; "set" is all a
  header shows. A secret is never in a toast, a live region, a log line, the query cache (these calls are plain `api()` calls, not
  queries; the rule that comes back has `credentials: [{header, set}]`) or `localStorage` (the browser test scans the DOM, every input
  and attribute, both storages, the title, every request and every response). Not offered: plain-HTTP headers (`protocol: http`; the secret
  would cross the internet unencrypted: the CLI can still do it). Turning inspection off for a rule that has headers is refused in the
  form, naming the headers, rather than dropping them silently.
- **Machine inspection state** is a line under each machine in the Network section (`ok`, `pending`, `down`, `unsupported` with the reason
  and the start of the fingerprint; `off` shows nothing). **The CA** has its own block, shown when the environment has made one:
  fingerprint (grouped SHA-256), subject, end of validity, "Download certificate (PEM)" (a `Blob` from the `certificate` of the answer;
  public) and "Make a new one" behind a confirmation (`POST .../ca/rotate`).
- **The mock** (`web/mock/egress.mjs`) follows the daemon on all of it: option and credential validation in the daemon's order and with its
  pointers, `PATCH` as a replacement with the keep/clear/replace rule for headers, secrets held apart (and read only through a test control),
  `calls` with the values taken out, a CA made when the first rule that inspects is saved, per-machine inspection state, `forget`, the
  decision's `machine`, `pending` in the 409.

**Phase 5 fields, added the same day** (the phase-5 helper's API): the Network section shows `EgressMachine.bytes_per_second` ("Speed limit:
..., each way") and, in one line below the machines, `EgressSettings.bytes_per_second` and `dns_gate`; the card shows
`EgressPending.claimed_name` as a note in the machine's own words ("The machine says it is connecting to ..."), through the same `plain()`
as every guest text; it takes no part in `alwaysChoices` or `decisionBody`, and the browser test checks that no menu item and no request
carries it. The launch form has a **Speed limit** box in KiB (bytes on the wire are KiB times 1024; the contract's 1024 B to 1 TiB becomes
1 to 2^30 KiB), hidden for `via: none`, with the daemon's own pointer `/egress/bytes_per_second` shown at it. `Policy.ForgetPersonal` leaves
the per-machine rates, the no-ask marks and the daemon's limit alone (only `Policy.Forget`, for a destroyed environment, clears them):
`TestForgetPersonalLeavesSpecRulesAndRates`.

**Unproven / not done:** a real daemon was not run with the page (the mock stands for it; the REST tests and the contract test hold the
daemon side); the Overview pictures of `docs/images/web-ui` predate the shield and the chips; a machine's own page shows no isolation chip
(the Network section of its environment does).

## Phase 5 as built: limits, polish and extras

Seven independent items, built on 2026-12-22.

**Byte rate (`limits.bytes_per_second`).** `internal/egress/ratelimit.go`: a token bucket per machine and direction
(`counters.limIn`, `limOut`; capacity a quarter second of the rate, at least 1500 bytes; a debt is allowed, so a big write
is not refused, only delays the next one). `shaped` is the `io.Writer` the relay writes through: it splits a write into pieces
of rate/10 (512 B to 32 KiB) and sleeps the delay `reserve` returns before each, so the host never holds more than one piece
of unaccounted bytes and the other connections of the machine, sharing the bucket, take their turn. Every writer of
bytes between machine and internet goes through `counters.toGuest` or `toServer`: `bridge`, the HTTP relay, the SSH banner
write, the raw TLS hello, and the inspected connection (`inspect.go`: what the host writes to the machine's TLS and to
the server's). Both modes call the same `relay`/`admit`. The rate of a machine is the lower of the daemon's
(`egress.limits.bytes_per_second`) and the spec's (`Policy.rates`, persisted in `egress.json` as `rates`, set by
`Service.SetRates` from `syncEgressSpec`; `machine.applyRate` sets the buckets, and `relay` calls it first, so a change reaches
open connections at their next write). A spec can lower, never raise (decision: the daemon's is the operator's cap). It is not in
`SpecHash` (a rate is not a reason to restart a machine). Validation: 0 or 1024 to 1<<40, refused naming
`/egress/bytes_per_second`, and refused with isolation none or via none. A terminal is the agent's own channel and does not pass
here; the e2e `egress_limit` measures the keystroke latency under three throttled downloads (podman).
Byte counters now update live (the counting writer was replaced by `shaped`).

**Claimed names (SNI/Host peek).** `PeekName` (`peek.go`) reads, without consuming and within 1.5 s, the first TLS record (the
ClientHello's `server_name`; ECH gives nothing) or an HTTP head's `Host`, validated by `dest.CheckName`. It is called by `admit`
only when a question is about to be raised for a bare address (`judge(..., peek)`), in the transparent way out only: with the proxy
the client waits for the `200` of a CONNECT before it sends a hello, so there is nothing to peek. Decision, as the design
required: the question still binds to the address and port. The name is `Pending.Claimed` / `EgressPending.claimed_name`, shown
as the machine's word (the CLI: "the machine's own hello says X (its word; the answer is for the address)"); the suggestions
never include it, and a rule for the claimed name does not cover the address. A server-speaks-first protocol (SSH) costs the
1.5 s and is asked by address. The web UI should show `claimed_name` (not done in this phase).

**`dns.gate`.** Phase 4's R3 already raises a question of kind `dns` for the first lookup of any unknown name: that is the
design's `strict`. `connect` (lookups answered unless denied, the question comes with the connection) is new: `egress.dns.gate:
strict|connect` (default strict), checked in `judge` (`q.Lookup && DNSGate == GateConnect`). Deny rules, never-reachable names and
`ask: false` still refuse at the lookup. The design's idea of rate-limiting the lookups in `connect` is not built: the per-machine
connection caps and the resolver's own limits stay the only ones.

**`wei egress log -f`.** It existed (polling the log route). Fixed a latent hole: denials are counted per minute and destination
and flushed with the time of their first, so an entry arrives up to a minute after later ones and the old `since=last` skipped it.
Follow now asks for the last two minutes each time and prints each entry once (a key of time, kind, machine, destination, port,
detail, count; keys older than the window are forgotten). Audit rotation (`audit.go`) had no test: the size and the number of files
are fields now (`maxSize`, `files`, defaults 10 MiB and 3) and tested (rotation chain, order, mode 0600, restart, an entry larger
than the limit, escaping of guest text). An `Entry` larger than the limit is the only one in its file (the rotation needs a
non-empty file, so it can't loop).

**SOCKS5 and `wei-agent connect`.** The agent's proxy port sniffs the first byte: 5 is SOCKS5 (`egress_socks.go`), anything else HTTP.
`CONNECT` only, method no-auth only; BIND and UDP ASSOCIATE answer 7; an unknown address type 8; an invalid host or port 1 (checked
by `EgressOpen.Check`, the same as for HTTP, before the host is asked). The host's refusal codes map to reply codes
(`socksReplyFor`). `openStream` was split into `openStreamErr` (returns the code) so that each protocol words the refusal itself.
`wei-agent connect HOST PORT` (`egress_connect.go`, linked in `cmd/wei-agent/main.go`; with no arguments `connect` is still the
host's bridge to the agent) sends a `CONNECT` and then copies standard input and output; it takes a proxy only on this machine's
loopback (`--proxy`, then the environment, then 127.0.0.1:3128) so that it is no way round the proxy. Both are guest-side only: the
host sees a `connect` opening and judges it as any (R1 applies to port 22). Unproven: on a real machine with `ssh -o ProxyCommand`
(the scenarios do not run ssh).

**The 8470 dial.** The agent's update over the network dials the default route's gateway on 8470. Since phase 4 an isolated
bridge has a gateway, whose firewall drops that port, so the dial timed out and was logged every ten minutes. `update.Updater.Skip`
(set from `Server.Isolated`, the persisted `Isolated` of the network configuration) makes `Run` not dial and say so once; it looks
again as soon as the machine is not isolated. An isolated machine gets its agent from the host's own push as before.

**Inspection in transparent mode (e2e).** `egress_inspect_transparent` (podman, host): path restriction, a header the host
adds (its secret never in the answer or the log), a server that does not verify (502), CA rotation, and the CA's removal, all
through a program with no proxy setting (`direct_http(tls=True)`). Its target list has no `fake`: the `direct_*` builtins run in the
machine of a real target (as `egress_transparent_basic`), and the fake has no redirect to go through.

## Wildcards as built (2026-12-22): `*.` is one label, `**.` is any depth

Decided by the owner. Nothing was released, so no stored rule is converted (a stored `*.name` rule now matches fewer names).

- `*.name` matches exactly one label under `name` (as the wildcard of a TLS certificate does): `*.ubuntu.com` matches
  `archive.ubuntu.com`, not `a.b.ubuntu.com` and not `ubuntu.com`. `**.name` (new, `dest.KindDeep`) matches any name under `name` at
  any depth, and not the bare name. `*` alone is every public destination. Any other `*` (`a*.x`, `*x.com`, `x.*.com`, `***.x`, `**`,
  `**.`, `*.`) is refused where a host is parsed (`dest.ParsePattern`): the API and the Vagrantfile name `/host`, the configuration
  names `egress.cap.allow` or `egress.cap.deny`, and the web's add-rule row says it before asking.
- Specificity (`Pattern.Specificity`): address 1000, name 900, CIDR 500 plus its prefix length, `*.name` 300 plus its labels,
  `**.name` 100 plus its labels, `*` 0. It was defined and never used; now, among the allow rules that match, the one with the
  highest specificity is the rule that the verdict names (the audit and the hit counter use it), the first made on a tie. Allow rules
  still all count for what they allow (a request is let through if any rule that matches allows it).
- Every place that took "a name pattern" takes both: credentials (`one name, *.name or **.name`), the cap (`Covers`: a cap on `*.x`
  lets `*.x` and names one label under it, not `**.x`; a cap on `**.x` lets all of `x`'s names and both wildcards under it), the TLS
  hello check, the inspected request's Host, the lookup of the names that gave an address, the DNS gate, `*.local` and `**.local`
  (never reachable, probed as `x.local`).
- Suggestions: "any name under this domain" offers `**.domain` (the registrable domain, the last two labels) and not `*.domain`: the
  name asked about may be several labels under the domain, and an offer that does not cover the question is useless. A person who
  wants one label types `*.domain` in the add-rule row. No `*.domain` suggestion is offered next to it (two near-identical entries).
- "Any port": `:*` after the destination of the web UI's add-rule row and launch box (they share one parser), so `name:*` and
  `*:*` work. It is the same as no port: the API keeps `ports: []`, and there is no `*` in `ports` or the Vagrantfile. The CLI's
  destination is a host only (`--port` gives ports) and the Vagrantfile has `ports:`, so neither got it. A rule with no ports is
  shown as it was (`tcp, any port` in the Ports column, and the edit box starts from the bare name, which also means any port): the
  column already says it in words, and `name:*` there would say the same thing twice.
- The launch form's allowed destinations (see "Phase 3 as built") are no longer spec rules: a launched machine has no Vagrantfile, so
  a rule of source `spec` could never be edited or deleted. They are the launching person's rules for the machine.
- The overview carries `rules_revision` (a counter of changes to the rules), since the event stream sends the overview only when it
  differs from the last one and the overview holds no rules: without it, no window learned of a rule that was added, changed or
  deleted by the API or the CLI (the web page that did it relied on an event that never came).

## Phasing

Each phase ships and is tested on its own; `isolation` is useful without egress (air-gapped machines), the proxy without the UI
(CLI), the UI without transparent mode.

1. **Isolation, no way out** (`isolation: peers|alone`, `via: none`, forced isolation, S1, S2).
   Touches: `api/openapi.yaml`, `api/types.go`, `api/validate.go`, `web/src/api/schema.d.ts` (generated); `internal/config`;
   `internal/machine` (`build.go`, `netplan.go`, `names.go`); `internal/incus` (`api.go`, `conn.go`, `incustest/*`: ACLs, masks);
   `internal/engine/incusengine` (`plan.go`, `up.go`, `reconcile.go`, `life.go` destroy, `agenttypes.go`);
   `internal/agent/api` and `guest` (hosts block, capability); `internal/vagrantfile` (`loader.rb`, `types.go`) and
   `internal/vagrantcli/mapping.go`; the optional `wei-isolate` unit (`packaging/deb`) if S1 needs it; e2e `isolate_*`;
   `docs/` (a page `docs/egress.md`, `configuration.md`, `vagrant-compat.md`).
2. **The proxy and the policy engine** (mode a, with rules, pending, decisions and audit; decisions by API and CLI),
   **Linux and Windows guests** (the Windows agent's listener and its proxy settings; tested with the Windows fakes, and on a
   real Windows VM where one can be run), and the access restrictions R1, R2, R4, R5 and R8.
   Touches: `internal/egress` (all but `stack`, `dns.go`), `internal/agent/api/egress.go`, `internal/agent/guest/egress_proxy.go`
   and its configuration of the guest, `internal/agent/host/egress.go`, `internal/daemon` (start the service, state dir),
   `internal/engine` (attach and detach per machine, restore after a restart, `KeyEgress`), `internal/rest/provision/egress.go`
   and its event (`withEgressEvents`), `internal/vagrantcli/cmd_egress.go`, the Vagrantfile's `egress_*` keys, `api/openapi.yaml`
   (routes, event, codes), `internal/e2e` (seam, builtins), e2e `egress_proxy_*`, `egress_cap`, `egress_refused`,
   `egress_vagrantfile`, `docs/egress.md`, `docs/cli.md`, man page.
3. **The web UI**: the tray and the shield, the environment's Network section, the launch form, the mock, browser tests, a11y,
   `docs/web-ui.md`. Touches `web/src/components/*`, `web/src/lib/{egress,launch}.ts`, `web/src/api`, `web/mock`, `web/e2e`,
   `.agents/docs/design-system.md` (the tray as a pattern).
4. **Transparent mode on the host, the default** (decision 13): the gateway address on isolated bridges, the redirect and source
   binding in `wei-isolate` (`internal/isolate`, its fake and the nft JSON testdata), `weid`'s transparent listener and resolver
   in `internal/egress` (`SO_ORIGINAL_DST`, R3), default route and resolver set by the agent (Linux and Windows, Windows peers
   allowed), spec defaults (`peers` → transparent, `alone` → proxy), docs, e2e `egress_transparent_*` on podman (containers)
   including a spoofing guest and a guest that ignores proxy settings.
5. **Limits, polish and extras**: `limits.bytes_per_second`, the SNI peek for prompts of unnamed addresses, browser notifications,
   `dns.gate: strict`, the `wei egress log -f`, audit rotation checks, `wei-agent connect host port` for `ProxyCommand` (SSH over
   CONNECT) and optionally a SOCKS5 listener, ICMP echo if the owner wants it. Each is independent.
6. **HTTPS inspection and credentials** (R6, R7), opt-in per rule: the per-environment CA, its installation in Linux and
   Windows trust stores and removal, the host's TLS client, method and path rules, secrets kept in the daemon's state and never
   shown back.

## Access restrictions on the host (explored 2026-12-22, at the owner's suggestion)

Every connection out of an isolated machine is opened by the host, so the host can restrict more than "which name and port".
What it can check, from cheapest to most intrusive (rate and volume limits are not meant here; the design's own guards against
exhausting the host stay as they were):

| # | Restriction | How the host knows | Cost and limits |
|---|---|---|---|
| R1 | **The protocol matches the port**: a connection allowed to `name:443` must start a TLS handshake; `:80` must be HTTP; `:22` must send an SSH banner. Anything else is closed. | Peek at the first bytes the guest sends (TLS ClientHello, HTTP request line) or the server's first line (SSH), before relaying. | Cheap, no decryption. Stops using an allowed port as a tunnel for something else. Rule field `protocol: tls|http|ssh|any`, default by port. |
| R2 | **The name in the connection matches the approved name**: the TLS ClientHello's SNI, or the HTTP `Host`, must be the name the person allowed; a CONNECT to `allowed.example:443` carrying SNI `other.example` is refused. | The same peek. | Cheap. Catches a guest that resolves an allowed name and then talks to another site behind the same address (shared CDNs). Not domain fronting inside TLS (the inner `Host` is encrypted), and Encrypted Client Hello hides SNI: a ClientHello with ECH is refused, or allowed only where a rule says `ech: allow`. |
| R3 | **Only names the person allowed resolve** (transparent mode): the host's resolver answers for allowed names and returns NXDOMAIN for the rest, instead of answering everything and holding the connection. | The host is the guest's only resolver. | Cheap. Closes the DNS side channel (data in query names) and makes scanners see nothing. The prompt then comes from the lookup, not the connection ("web-1 looked up registry.npmjs.org"). This is open question 5's `strict`, now a restriction in its own right. |
| R4 | **Time-boxed rules**: a rule valid only while the machine is being provisioned (`during: provision`), for a duration, or until the machine stops. | The daemon knows when `up` and provisioners run. | Cheap. A build can fetch packages at `up`, and the running machine can't. |
| R5 | **Plain HTTP by method and path**: `GET` only, path prefixes (`http://deb.debian.org/debian/...`). | Plain HTTP passes the host in the clear. | Cheap, but little of the internet is plain HTTP today; apt mirrors are the main case. |
| R6 | **HTTPS by method and path**, e.g. `github.com/acme/*` but not the rest of GitHub, `GET` only to a registry. | The host terminates TLS with a per-environment CA that the agent installs in the guest's trust store (and Windows' certificate store), reads the request, and makes its own TLS connection out, verifying the real server. | Intrusive. Programs that pin certificates or carry their own trust store fail (some language toolchains, `curl` built with its own bundle can be pointed at the CA, Go uses the system's). The CA's key stays on the host, one per environment, refused by any other environment. Opt-in per rule (`inspect: true`), never by default. |
| R7 | **Credentials added by the host**: a rule can say "add this token to requests to `ghcr.io`"; the secret never enters the guest. | Needs R5 (plain) or R6 (HTTPS). | High value for untrusted guests (an AI agent can pull private images without seeing the token). Secrets kept in the daemon's state, never shown back by the API, only replaced. |
| R8 | **Which program in the guest** opened the connection, shown in the prompt ("`npm` (pid 812, user vagrant) wants registry.npmjs.org:443"). | The agent knows the peer of its proxy socket (Linux `SO_PEERCRED` and `/proc`; Windows `GetExtendedTcpTable`). | Information only: the guest is untrusted, so it is never a rule's condition, only shown, marked "as the machine reports". |
| R9 | **Inbound**: nothing from the internet reaches the machine. | No port is opened outward; forwarded ports stay on the host's own addresses. | Already so; stated for completeness. |

**Recommendation.** R1, R2, R4 and R8 in phase 2 (they are a few hundred lines in the relay and the agent, and make the name and
port rule mean what the person thinks); R3 in phase 4 with the resolver, as the default for transparent mode with the old
behaviour as an option; R5 in phase 2 only if apt mirrors matter; R6 and R7 together in a phase of their own after phase 4,
opt-in, since they change what the machine trusts.

## Open questions for the owner

1. **S1 and the daemon's privileges.** Prefer Incus ACLs; if they do not cover traffic to a bridge with no address, is a separate
   small unit with `CAP_NET_ADMIN` (`wei-isolate`) acceptable, or should `weid` get the capability?
2. **"Allow once"** is five minutes (`once_seconds`), not one connection. Acceptable?
3. **Vagrantfile allow rules.** Honoured at `up` (bounded by the cap) because the person ran `up`, or shown as proposals that a
   person confirms once per environment (the safer reading when the project is the untrusted party)? A daemon setting
   `egress.spec_rules: honor|propose|ignore` is the knob; recommendation: `honor`, default.
4. **ICMP echo** to the internet: refused in this design. Allow it later, rate-limited, through the host's ping sockets?
5. **DNS** in transparent mode: lookups free (rate-limited, A/AAAA only) or held like connections (`strict`) by default?
6. **SOCKS5 and SSH.** Not in v1 (HTTP proxy only; git over SSH needs `transparent`). Add a SOCKS5 listener and a `ProxyCommand` helper in phase 5?
7. **Peers' addressing.** IPv4 only, `10.99.<h>.0/24`, at most 253 machines per environment, names in `/etc/hosts`. Enough?
8. **Windows** proxy mode later, and `transparent` never (no Wintun): confirm.
9. **Browser notifications** opt-in only: confirm. Is there a desktop shell (the Windows tray, the MSIX launcher) that should show
   the shield too?
10. **Granularity of the default prompt**: this name and this port (the design's default). Is "this name, any port" better for
    package managers and registries?
