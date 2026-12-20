# Tailscale: a machine as a full member of the tailnet

> **Status (2026-12-19): in the product.** The second trial, the stage that made it usable (API, daemon, program status, command
> line, package, per-machine SSH, SFTP, device labels) and the merge into main are done. This page is the design and the evidence
> behind it, written while it was built; what a user needs is in `docs/tailscale.md` and `docs/tailscale-reference.md`. Not built:
> the web page (`design/tailnet-web-ui.md`). Funnel was built on 2026-12-27 (see "Funnel: as built" below; its public path is not proven). Wording below such as "the patch", "the trial" and
> "`rebase`" refers to the way the work was prepared (a copy of the tree, rebased on main more than once); the numbers are from a
> computer and from a real Incus in the podman environment, never from a real tailnet.

## What it is for

1. From any device of the user's tailnet, `ssh web-shop`, `curl web-shop:8080`,
   `ping web-shop`, a database client to `db-shop:5432`: the machine is just
   there, by address and by name, and the service sees who is calling.
2. From the machine, the same the other way: it reaches the user's other
   devices (a NAS, a laptop's dev server) by address and by name.
3. Nothing is installed in the machine, no key is in it, and the program in it
   believes it has an ordinary network interface.
4. Later, on the same device: SSH without a key, Funnel to a service on the
   machine's loopback (see "Later features").

It is off by default, per machine.

## The shape

```
machine: program --- wei0 (TUN made by the agent) ---+
                                                            | frames: u16 length + IP packet
agent (already there) --- the existing connection (mux, target "api") --- daemon
                                                            |
daemon --- narrow socket (own user, own policy) --- wei-tailscale (host)
                                                            |
                           one tsnet node per enabled machine; its Tun is our vtun.Device
                                                            |
                                          WireGuard --- the tailnet (control, DERP, peers)
```

- **In the machine: only the agent that is already there.** It makes a TUN
  interface `wei0` in pure Go (no cgo, no libc: the libc-free test still
  passes), gives it the device's two tailnet addresses (a /32 and a /128) and
  routes **only** `100.64.0.0/10` and `fd7a:115c:a1e0::/48` through it. It never
  adds a default route and never touches an interface it did not make. MTU 1280
  (Tailscale's own).
- **On the host: the program of the first trial** (`wei-tailscale`,
  own user, own socket, `logtail` off). For each enabled machine it runs a
  `tsnet.Server` whose `Tun` is a `vtun.Device` (our code, `internal/vtun`): a
  `tun.Device` fed by the machine's frames instead of by a kernel interface.
  tsnet then does everything else (WireGuard, DERP, direct paths, the network map,
  MagicDNS, filtering by the tailnet's rules).
- **The narrow socket** gets two more calls per machine (`POST|DELETE
  /machines/{env}/{machine}/link`) and the daemon a stream route
  (`GET /v1/link/stream`, upgrade `wei-link/1`) carried over the
  agent's mux. The narrow policy has a rule `link: {incoming_only, dns}` per
  machine. The program still gets nothing else of the daemon.
- **Node name** `<machine>-<environment>`; one device per machine; the device
  keeps its state (address, node key) when the machine is disabled, halted,
  reloaded, or restored; it is removed when the machine is destroyed.
- **Two executables in one package on the host; in the machine, no new file.**
  The program and the daemon are separate processes; the machine needs no
  download and no systemd unit.

## Why a TUN in the machine and not a port proxy

The first trial gave one port at a time, TCP only, with the connection arriving
from the daemon's side: a service saw the wrong source address, UDP and ping did
not exist, and the machine could not start a connection to the tailnet at all.
The TUN gives all of it with nothing more to configure in the machine; the cost
is that the machine's whole IP stack meets the tailnet, which is the security
section below.

## The frames, and what the host does with them

A frame is a 16-bit length and one IP packet. The stream is a connection of the
agent's mux (the same one that carries the terminal and the commands), so it
shares fate with the machine: when the agent goes, the stream ends and the
engine sees "no guest" at once.

`vtun.Device` treats every frame as hostile. In this order, a packet is dropped
and counted (per reason) unless:

1. it parses as IPv4 or IPv6, and the frame length is sane (oversize frames are
   discarded and the stream goes on; a malformed one is counted);
2. the link is ready (otherwise the *agent* in the machine answers "host
   unreachable", see below, so `connect()` fails at once);
3. its **source** is the machine's own tailnet address (no forging: another
   machine's, the peer's own, a made-up one, a LAN one);
4. it is not a fragment (a fragment can't be checked, and nothing needs it
   at 1280);
5. it is TCP, UDP or ICMP (no GRE, IPIP, SCTP, ...);
6. its **destination** is inside the tailnet ranges and not the device's own
   address (no loopback through the node);
7. if it is for `100.100.100.100` / `fd7a:115c:a1e0::53` (the resolver): only
   DNS (port 53 over UDP or TCP) and, when DNS is allowed, a ping; the resolver's
   other services (its web page on 80 and 5252, the local API) are not reachable;
8. with "incoming only": only packets that belong to a flow the tailnet
   started (a conntrack of our own; the machine can't make an entry by itself).

Toward the machine: only packets addressed to the machine's own tailnet
addresses are written; `Write` never blocks the engine: when the queue is full
or no machine is attached, the packet is dropped and counted. From the machine
to the engine the queue is bounded (256 packets) and gives back-pressure to
that one machine's stream only. A stalled machine can't stall the engine, the
mux, or another machine (tests below).

## What a hostile machine can reach

Everything here is a test that fails without the rule; the first column says
which one. "Lab" is the pure-Go bench (`internal/tslab`: Tailscale's own
`testcontrol`, DERP and STUN on 127.0.0.1 and real tsnet nodes); "E2E" is a
Starlark scenario on a real Incus.

| What the machine tries | Result | Test |
|---|---|---|
| A packet with a forged source (another machine's address, the peer's, a made-up tailnet address, a LAN address) | dropped, counted `spoofed`; and the peer receives nothing, since WireGuard's allowed IPs refuse it too (checked with our check switched off) | `TestHostileFrames`, `TestWithoutOurChecks`, E2E `tailnet_hostile` |
| Malformed packets (9 kinds), oversize frames, fragments, protocols 4, 47, 132 | dropped and counted; the stream recovers | `TestHostileFrames` |
| A packet to a non-tailnet address (10 IPv4 and 6 IPv6 destinations, including the host's loopback and LAN addresses) | dropped before the engine, counted `destination`; with our check off, still nothing comes back | `TestHostileFrames`, `TestWithoutOurChecks`; E2E (a listener on the host's loopback and all its addresses sees nothing) |
| A SYN to the node's own tailnet address while a tsnet listener is on it | not delivered, no answer, counted `self` | `TestHostileFrames` |
| The resolver, `100.100.100.100`: anything but DNS (TCP 80, 5252, UDP 41641) | dropped, counted `service`; DNS works; a name outside the tailnet gets SERVFAIL, not an upstream lookup | `TestMagicDNSFromTheMachine` |
| Subnet routes and exit nodes that a tailnet device advertises | not used: the program sets `RouteAll=false` and the destination check refuses anything outside the tailnet ranges anyway; with `RouteAll` on (the control experiment), traffic does go to the router | `TestSubnetRoutesAndExitNodesAreNotUsed` |
| Another machine's node, in the same process | reachable the way any tailnet peer is (it *is* a peer), as itself and with its own address; the two nodes share nothing but the process; forged sources are dropped | `TestTwoMembersInOneProcess` |
| A flood | the queue is bounded; the drops are counted; the other streams of the same machine (a terminal) and other machines keep working | `TestFloodFromGuestIsBounded`, `TestStalledGuestDoesNotBlockTheEngine`, E2E `tailnet_hostile` |
| The node's own listeners (tsnet `Listen`, later SSH/Funnel) | only what we start; there is none unless a feature adds it | `TestNodeListenersBesideTheMachine` |
| The local API and the peer API of the tsnet node | they are Unix-socket/in-process; the machine only has IP packets; the peer API's own port is a tsnet listener that the guest can reach only by an address that is dropped as `self` | read in the source, `self` test above |
| A user of the machine, not root, using the interface | cannot attach (the owner of the TUN is root, `IFF_TUN_EXCL`, not persistent), cannot make a TUN (needs `CAP_NET_ADMIN`), cannot open raw/packet sockets | agent lab; see below |
| Root in the machine | can do all of the above; every item is already covered by the host's checks, which assume exactly that | all of it |

What the machine **can** do is what any member can: talk to the devices that
the tailnet's rules allow it to talk to, as the identity of its own device. A
compromised machine is a compromised device: the tailnet's tags and rules
(`tag:incus-machine` as the device's owner, `grants`/ACLs limiting who the tag
may reach) are the real limit, and the docs must say so in the user's words:
*"A machine that joins is as trusted as any other device with that tag. Give the
tag only the access it needs."* "Incoming only" (below) is a second limit that
does not depend on the tailnet's rules.

### The interface inside the machine, and what the others see

`/dev/net/tun` is mode 0666 in a default Incus container (10:200), which does
**not** let an ordinary user make or use a TUN: creating one needs
`CAP_NET_ADMIN`. Checked in a lab with uid 1000 and no capabilities: attaching
to `wei0` is refused (`EPERM`, the agent sets the owner to 0 with
`TUNSETOWNER`); multi-queue and TAP attaches are refused; making an own TUN is
refused; raw and packet sockets are refused; `ip` changes are refused. Root in
the machine (with caps) gets `EBUSY` for the interface (`IFF_TUN_EXCL`, single
queue, non-persistent) and can only make TUNs of its own, which reach nowhere.
Another container on the same host has its own network namespace and sees none
of it; only root of the host can see the interface of the machine (as with any
interface of any container).

If the agent is killed, the interface and its routes vanish with it (not
persistent). A new agent restores it from `<StateDir>/link.json`.

## What the machine feels when the host program is away

The agent itself answers, for each outgoing packet while no host program is
attached, an ICMP "host unreachable" (rate limited). A program in the machine
sees `connect()` fail in 3-4 ms ("No route to host"), a ping error at once; UDP
just gets no answer. No timeout of 2 minutes, no hanging terminal. The
interface and the addresses stay, so nothing in the machine needs to
reconfigure when the program comes back; traffic resumes within a second or two
of its return (E2E `tailnet_lifecycle`).

## Names

The device's resolver is `100.100.100.100` (MagicDNS). The agent configures the
machine's resolver for the tailnet's domain only, and only when the machine
runs **systemd-resolved**: over D-Bus (the agent's own small client,
`internal/agent/console/dbus.go`; no library) it calls `SetLinkDNS`,
`SetLinkDomains` with a routing-only `~<suffix>` domain, `SetLinkDefaultRoute(false)`
and switches DNS-over-TLS, DNSSEC, LLMNR and mDNS off for that link. resolved
forgets all of it when the interface vanishes, and the agent calls `RevertLink`
when it removes the link. So:

- `laptop.<tailnet>.ts.net` and short names of the tailnet resolve in the
  machine; every other lookup goes where it went before. Never a default route
  for DNS, never a change of `/etc/resolv.conf`.
- With plain `resolv.conf`, NetworkManager, or no resolved at all: **nothing is
  changed**; the link's status says `dns: not set`, the machine can use
  addresses, and the docs say what to add by hand.
- When the host program is away, a name of the tailnet fails at once (the
  agent's ICMP answer reaches the resolver); other names are not slowed.
- The tailnet's own domain suffix must have two or more labels; `.`, `net` are
  refused naming the field.

The first lab run of this part reached the host's real system D-Bus (the lab
did not set `DBUS_SYSTEM_BUS_ADDRESS`); polkit refused ("Interactive
authentication required"), so nothing was changed. The agent now honors
`DBUS_SYSTEM_BUS_ADDRESS`, and the lab sets it to a non-existent path.

## Direction per machine ("incoming only")

`link: {incoming_only: true}` limits the machine to **answering**: the
tailnet may open connections, send UDP and ping; the machine's own packets pass
only when they belong to a flow the tailnet started (a conntrack in
`vtun.IncomingOnly`; an outgoing SYN gets "administratively prohibited" back at
once). Tailscale's own filter cannot express this (its ACLs are about who may
talk to whom, symmetric for replies), so it is ours, and the machine can't add
a conntrack entry by itself (`TestIncomingOnlyDoesNotLetTheGuestMakeEntries`).

What it does **not** limit: a flow the tailnet started carries data both ways
for as long as it lives, so a compromised service can exfiltrate through a
connection that a visitor opened; and it says nothing about UDP "flows" that a
peer keeps alive. What else limits a compromised machine is the tailnet's
side: the device's tag, the ACLs for that tag as a source, and, per device,
key expiry and "disable device". All of that stays with the user; the product
never changes the tailnet's policy.

## What enables a machine, and what becomes of its keys

**The rule is for the machine, not for its name.** A rule of the narrow
socket's policy carries `instance`: the identity of the machine that the
person enabled (Incus's `volatile.uuid` of its instance; `incus config get
<instance> volatile.uuid`). The daemon compares it with the machine that has
the name *now* (`Engine.MachineID`). When they differ, or the rule has no
`instance`, the machine is not enabled: `GET /machines` lists it with the state
`replaced` or `unbound` and nothing else, session, port and link requests get
the same 403 as for a machine that doesn't exist, and the program takes the
device away. A machine made again under the same name (after `destroy`, from
another box, by another project) is therefore not a member until a person
enables it again. A machine whose identity can't be told at all (it is not there,
or being made again right now) is listed with the state `unidentified` and is
treated the same way; found on a real Incus: reading "can't tell" as "enabled"
let a machine that was being made again start a device of its own for a moment
(`TestAMachineThatCantBeIdentifiedIsNotEnabled`).

**"Can't tell yet" is not "not there".** While the daemon has not read Incus
(it has just started, or Incus is restarting) it knows no instance, so every
machine would look destroyed and the program would log every device out and
delete its keys. `Engine.MachineID` therefore answers 503 while Incus is not
ready and `GET /machines` refuses the whole list with 503; the program's
reaction to a refused list is to keep every device as it is
(`TestAListThatCantBeToldYetIsUnavailableNotEmpty`,
`TestMachineIDWhileIncusIsDownIsUnavailableNotMissing`). The window was about
25 ms at each restart of the daemon in the E2E runs; it is the length of an Incus
restart in real life. Before this change the rule went by the name only: a machine
made again got the old machine's access by itself (the E2E scenario
`tailnet_recreate` would have failed on its step 2).

A person who wants a re-created machine to stay enabled says so on the rule:
`follow_recreate: true`. Then the name decides, but the machine is still
another machine: it gets a device of its own, with new keys (below). This is
the weaker rule and the person chose it; the daemon never sets it.

**Keys.** The program keeps the keys of each device in its own directory
(`<state>/<node>.<hash of the machine's identity>`, mode 0700, the program's own
user), never in the machine. The directory is named after the identity, so a
machine made again can't find the keys of the one before it.

| What happens | What is left, and how a person sees it |
|---|---|
| Machine destroyed, control server reachable | The program removes the link, logs the device out (`device logged out` in its log, the device is gone from the tailnet's list) and deletes the directory. Tested: `tailnet_destroy_keys`, `tailnet_recreate`. |
| Machine destroyed, control server not reachable | The logout cannot be done and needs the keys, so they are **kept** on the host, in that directory, marked `.logout-pending`, and tried again every 30 s (`--logout-retry`). The log says `device could not be logged out; its keys are kept until it can be`. On the tailnet the device stays listed (offline) until then; with `--ephemeral` the control server removes it by itself after a while. When the logout works the directory is deleted (`device logged out; its keys are deleted`). Tested: `tailnet_destroy_keys` (control away at the destroy, then back). The case that the program itself is stopped for good with a pending logout leaves the keys until it runs again. |
| Machine destroyed and made again, rule by identity | Old device removed as above; the new machine is not enabled; nothing is created. |
| Rule that follows a re-creation | Old device removed, new device with new keys and a new address. |
| Rule removed (disabled) | The device is removed and logged out as for destroy. |
| Machine halted | Nothing: the device and its keys stay, the link is gone. |

**Two machines never share an identity.** The device's keys are not in the
machine (nothing to copy), their directory carries the machine's identity, and
the machine's identity is Incus's, which `incus copy` and a new machine do not
share. Snapshot restore keeps the machine's identity (it is the same instance):
`tailnet_lifecycle` restores a snapshot of a member and checks that there is
exactly one device, with the same address. A copy made by hand with `incus
copy` holds the original's link settings on its disk, and its agent does bring the
interface up with the original's address (measured: `wei0 100.64.0.2/32 ...` in
the copy), but nothing carries its packets: the daemon's link needs a rule for *its*
identity, so the copy's connections get "unreachable". That leftover interface is
harmless but untidy; an agent that removed a link no one has asked for in a while
would be the cleaner fix (not done). `tailnet_copy` starts such a copy
and checks that it can't reach the tailnet, that there is one device and one
set of keys, and that the original goes on working.

**When the feature is off.** A daemon started without `--narrow-socket` makes no
second socket, no listener and no goroutine for it, and its log does not
mention it (`TestFeatureOffCostsNothing`). With the socket but no program
connected, it says one line at the start and nothing after
(`TestSocketOnWithoutAProgramIsQuiet`). A machine that is not enabled has no
interface, no route and no goroutine of the link in its agent (the E2E scenarios
assert "no interface" before enabling, in `tailnet_member_basic`). The package
without the program installed carries only the agent's and the daemon's
added code, measured below.

## Life cycle

| Event | What happens | Where it is tested |
|---|---|---|
| Daemon restarted or killed | the stream ends; the agent answers "unreachable"; the daemon, once back, asks the program again; traffic resumes. While it has not read Incus yet it refuses the list (503) and the program keeps every device | E2E `tailnet_lifecycle`; the two unit tests above |
| Host program restarted or killed | the node goes away from the tailnet (offline); machine sees "unreachable" at once; on return it is the same device with the same address | `tailnet_lifecycle` |
| Agent replaced (upgrade) or killed | interface vanishes with the process, the new agent restores it from its state file | agent lab; `tailnet_lifecycle` |
| Machine halted / started / reloaded | the device stays registered (offline while halted) and returns with the same address | `tailnet_lifecycle` |
| Snapshot restored | the restored disk may hold an old link file; the **device identity is not in the machine** (it is the host's), so a copy can't make a second device with the same identity: there is exactly one device per machine | `tailnet_lifecycle` |
| Machine destroyed | the node is logged out and its state removed; the device disappears from the control server | `tailnet_lifecycle` |
| Control server away | open flows keep going; new flows to peers already known work; a restart of the program while control is away leaves the device down until control returns (tsnet's `Up` blocks); the machine sees "unreachable" then | `tailnet_lifecycle` |
| Disable | interface, routes, DNS settings removed; the host keeps the device state | `tailnet_member_basic` |

## Refusals

Each names what is in the way, and changes nothing in the machine:

| Situation | Message (from the agent, shown by the daemon) |
|---|---|
| The machine runs Tailscale | `... already runs Tailscale: tailscaled.sock exists` / a `tailscaled` process / an interface `tailscale0` |
| A route into the range that is not ours | `a route to 100.64.5.0/24 exists (table 254) and overlaps the network's range 100.64.0.0/10` |
| An address from the range on another interface | `interface d1 has the address 100.101.1.1 ...` |
| An interface called `wei0` that the agent did not make | `... that this agent did not make; it is left alone` |
| No `/dev/net/tun` | `this machine has no /dev/net/tun: the device is not there (in a container it has to be passed in by the container's configuration)` |
| Windows (wintun is out of scope) | `the link is not offered on this system: a Windows machine would need the Wintun driver (wintun.net), which this agent does not install` (from the agent's `link_other.go`; compiled for Windows, not run: no Windows here) |
| Bad fields | 400 naming the field (`addrs`, `mtu`, `dns.server`, `domains`) |

An unknown JSON field in `PUT /v1/link` is refused with 400 naming it (`the
link has no field "x"`, `TestLinkPutRefusesAnUnknownField`). The agent's other
endpoints decode leniently in the main tree; the trial changed only this one.

## Later features on the same node

- **SSH without a key.** `tsnet.Server.ListenSSH` is a tsnet listener on the
  node (`Listen(":22")` with the SSH server of the first trial). With our Tun
  it works in the same way, as the listener test shows (`TestNodeListenersBesideTheMachine`):
  the node answers on its own listeners and passes other ports to the machine.
  A node listener takes its port from the machine: a machine's own sshd on 22
  would be shadowed from the tailnet, so SSH by tsnet must be a setting that
  says so. Everything the first trial found about `ListenSSH` still stands (no
  SFTP, no forwarding, silent refusals).
- **Funnel to a loopback service.** It needs the node's own listener (`ListenFunnel`)
  that dials the machine's loopback port through the agent's `tcp` kind of the
  first trial. The Tun does not change it. It is not run here: it needs a real
  tailnet (see "Not proven").

## The numbers

All of it on this computer and in the podman environment (a real Incus, a
default unprivileged Debian 13 container as the machine); never a real tailnet,
so no real DERP path and no real control latency. The computer was shared with
other test rounds, so the CPU figures are rough.

**Speed, a machine with its kernel TUN and the agent, to a tsnet peer:**

| Where | Machine to peer (up) | Peer to machine (down) | TCP round trip, median |
|---|---|---|---|
| Lab (namespaces, kernel TUN, our agent and narrow socket) | 145 MB/s (108 MB/s in the run that measured CPU) | 200 MB/s (127 MB/s) | 0.68 ms |
| Real Incus (container), machine starts | 126 MB/s | 116 MB/s | 0.99 ms |
| Real Incus, peer starts the connection | 106 MB/s | 111 MB/s | 1.03 ms |
| IPv6 in the lab | 123 MB/s | | |
| Ping, real Incus | v4 about 2.6 ms, v6 about 1.7 ms | | |
| The first trial's port proxy (for comparison, through the daemon and an Incus exec, no tailnet) | about 200 MB/s | | 0.55 ms |
| Incus's own proxy device (first trial) | about 400 MB/s | | 0.23 ms |

So the TUN is as fast as the first trial's port proxy for one stream (the
limits are of the same size), and it gives UDP, ping, IPv6 and the real source
address, which the proxy could not.

**Which side limits it** (lab, 300 MB, CPU of each process as percent of one
core during the transfer):

| | machine to peer | peer to machine |
|---|---|---|
| guest agent (reads and writes the TUN, frames onto the mux) | **93%** | **84%** |
| daemon (carries the mux stream) | 45% | 37% |
| host program (WireGuard, gVisor, our `vtun`) | 190% (several cores) | 140% |
| the peer (a plain tsnet node) | 173% | 131% |

The agent is a single read loop on the TUN and a single write loop on the mux
for 1280-byte packets, about 100 000 packets a second: it is close to one full
core, the others are not. The mux and websocket (the daemon at 40%) are not the
limit, and neither is WireGuard or gVisor (the host program has spare cores). The
limit being per packet, one frame carrying several packets or fewer system calls
per packet in the agent would be the place to look (an expectation, not tried here);
the MTU stays at 1280, which is Tailscale's own. The speed of a plain tsnet node to another on one
computer is 820 MB/s up and 690 MB/s down; the member behind a gVisor machine
simulator is 35 MB/s up and 222 MB/s down (the simulator, not the product, is
slow going up).

**What a terminal feels** is measured by the scenario `tailnet_load`: the time
for a typed command to be echoed in the machine's web terminal, idle and during
a transfer at full speed in each direction. Each sample opens a session and
types one command, so about 40-70 ms of it is the opening. On a real Incus
(podman environment), two runs:

| Run | TCP up | TCP down | Terminal idle (ms) | During upload (ms) | During download (ms) |
|---|---|---|---|---|---|
| 1 | 133 MB/s | 133 MB/s | 74, 32, 33 | 75, 72, 100, 71, 67 | 76, 39, 83, 76, 56 |
| 2 | 143 MB/s | 148 MB/s | 59, 59, 48 | 83, 42, 89, 88, 41 | 80, 64, 83, 72, 75 |

The terminal gets slower by 20-40 ms at the worst sample and stays usable: it
shares the machine's one connection to the daemon with the link, and the mux
shares it fairly enough. `tailnet_hostile` does not measure the terminal during a
flood; it measures that a flood does not stop other streams of the same machine.

**Run times of the scenarios** (E2E, podman, one real Incus, machine = Debian 13
cloud container; the first start of an image is not in them, the image was
cached; the last full run): `tailnet_hermetic` 15 s, `tailnet_refusals` 14 s,
`tailnet_names` 14 s, `tailnet_member_basic` 19 s, `tailnet_load` 28 s,
`tailnet_two_environments` 30 s, `tailnet_copy` 31 s, `tailnet_access_rules`
34 s, `tailnet_destroy_keys` 36 s, `tailnet_hostile` 39 s, `tailnet_recreate` 51 s,
`tailnet_lifecycle` 61 s. Together about 6 minutes of the 20 that
`make e2e-podman` takes. The scenarios start a simulated tailnet in a namespace
without a way out; `tailnet_hermetic` counts what tries to leave (it must be
nothing) and `tn_no_leaks()` ends the others.

**What was run for this state** (on the rebased tree, a real Incus in the podman
environment, the simulated control server only; never the real service):
all `tailnet_*` scenarios once (12 passed, `tailnet_real_member` skipped on purpose:
it needs a real key), then `tailnet_lifecycle`, `tailnet_destroy_keys`,
`tailnet_recreate` and `tailnet_copy` three more times in a row, all passed each
time (`tmp/e2e19-*`). `go test -race ./...`, `go vet ./...`, `gofmt -l`, `make e2e-check`
(156 scenarios), `make e2e-fake` (29 passed) and `make docs-check` pass on the
rebased tree; `go test ./...` and the build pass again on the final tree, after
main had moved once more (the race run was on the tree of an hour before; main's
later changes are outside this work: docs, a launcher, the Makefile's notices).

**Size** (built as the Makefile builds, `-trimpath -s -w`, linux/amd64; the
main tree's own build next to it):

| | Main tree | With the member | Difference |
|---|---|---|---|
| `weid` (embeds the agents and the web UI) | 60 526 752 B | 60 674 208 B | +147 456 B (+0.2%) |
| its gzip | 23 757 583 B | 23 826 485 B | +68 902 B |
| guest agent, linux (in the daemon; the one that is put in each machine) | 11 567 264 B | 11 759 776 B | +192 512 B (+1.7%) |
| guest agent, windows (in the daemon) | 9 142 784 B | 9 136 640 B | -6 144 B (the link is a stub there) |
| `wei-tailscale` (new program, the first trial's tsnet plus the link) | | 24 719 520 B (gzip 9 680 025 B) | new |

So the daemon and the agent barely change; the new program is a package of its
own, about 24 MB (9.7 MB compressed), and a person who does not install it pays
nothing else. (In the second stage the package is built: 7.1 MB, from a program of 24.4 MB made with
`-tags ts_omit_webclient`.)

**Memory and CPU of the program, idle** (lab: kernel and network namespace,
Tailscale's test control server on loopback, links attached to nothing, the
stripped program, a computer shared with other work):

| Enabled machines | Resident memory | Processor time, 60 s idle | Open files |
|---|---|---|---|
| 1 | 33.5 MB | 0.13% of one core | 45 |
| 10 | 91.1 MB | 0.14% of one core | 378 |

About 6.4 MB and 37 files for each machine after the first, and no measurable
idle cost in the lab. A real control server and real DERP add their own
keep-alives, which this did not measure. Under load the member costs what the table
of CPU above says. The machine's side is the agent's one interface and two
goroutines.

## Putting it into main

`ts-member.patch` (with `parts/`, the same patch in seven pieces) is
`diff -ruN base rebase`: `base` is the main tree as it was when `mkrebase.sh` ran
(what Git says is source: tracked and not ignored), `rebase` is that plus this work.
It applies with `patch -p1` from the root of the main tree and has no web, docs
or JOURNAL/TODO changes (those are plans and `journal-entry.md`). Nothing in it is
a hand-kept file list: `mkrebase.sh` takes the work's new files (files of the work
tree that main does not have), and for a file that both have it takes the work's
copy only when the copy was edited here and main has not changed it since the work
tree was made (the copy was taken with `rsync -a`, which keeps modification times);
a file that both changed stops the script until it has an explicit edit (three
files had: `internal/agent/api/api.go`, `internal/agent/host/client.go`,
`internal/incus/agent.go`; the fourth, `.agents/docs/testing.md`, is regenerated by
`make e2e-docs`, which adds only the tailnet builtins).

**Every line the patch removes from a file of main** (`parts/removed-lines.txt`),
17 lines in 7 files, all meant:

| File | Removed | Why |
|---|---|---|
| `go.mod` | `golang.org/x/text v0.45.0 // indirect` | the same requirement, now in the direct block (our code imports it); 82 requirements are added and none of main's changes version |
| `go.sum` | 2 lines of `kr/pretty v0.2.1`, 2 of `golang.org/x/tools v0.53.0` | the module graph with `tailscale.com` selects `x/tools v0.54.0` (an indirect requirement that is added); `go mod tidy` on the result changes nothing |
| `internal/agent/api/api.go` | `CodeNoDesktop  = ...` | the same line, realigned by gofmt next to the new `CodeUnsupported` |
| `internal/agent/guest/shell.go` | the capability list | the same list with `CapTCP` and `CapLink` added |
| `internal/daemon/daemon.go` | 8 fields of `Daemon` | the same fields, realigned by gofmt next to the two new `narrowLn`, `narrowSrv` |
| `internal/e2e/builtins.go` | the list of builtin groups | the same list with `tailnetBuiltins()` added |
| `internal/e2e/target.go` | `KnownCaps` | the same list with `CapTailnet`, `CapTailnetReal` added |

**Where it collides with the log feature** (`build/logs-all/tree`, which goes in
first). Found by applying the patch to a copy of that tree
(`patch --dry-run`), then really, then building and testing the result
(`build/ts-member/combined`: `go build ./...`, `go vet ./...` and the tests of the
agent, daemon, narrow, netframe and vtun packages pass):

| File | What both change | Result |
|---|---|---|
| `internal/agent/guest/shell.go` | the capability list in `capabilities()` (logs: `CapLogs`; this work: `CapTCP`, `CapLink`) | **one real conflict**, one line: the result is `[]string{api.CapMux, api.CapKeymaps, api.CapLogs, api.CapTCP, api.CapLink}` |
| `internal/agent/guest/mux.go` | the `switch` on the stream's target in `serveStream` (logs adds the `logs` target and a parameter; this work adds the `tcp` and `link` targets) | applies with an offset of 6 lines; the two cases are side by side and independent |
| `internal/daemon/daemon.go` | `Daemon` and `Options` fields, `Start`, the shutdown (logs: the log store, opened before the engine and closed after it; this work: the narrow socket, started before the OS API and shut down with the others) | applies, offsets 1 to 6; the two features' hunks are in different places (the log store is opened and closed around the engine, the narrow socket is started and shut down with the other servers) |
| `internal/incus/agent.go` | both append interfaces at the end of the file (`LogsAgent`, `DesktopClipboardAgent` there; `LoopbackAgent`, `LinkAgent` here) | applies, offset 10 |
| `internal/agent/host/client.go`, `Makefile` | different places | apply with offsets of 1 and 39 lines |
| `api/openapi.yaml`, `web/src/pages/Machine.tsx`, `go.mod` | the log feature changes the first two (this work's first stage did not; the second stage changes `openapi.yaml`, see below); the `go.mod` of `logs-all` equals main's | no collision in `go.mod`: but **this work does change `go.mod` and `go.sum`** (82 requirement lines added, `golang.org/x/text` moved from indirect to direct, no existing version changed; `go mod tidy` is clean). The earlier wording "does not" meant "does not collide". |

The agent's capability strings must also agree on the wire: `tcp/1` and `link/1`
are new and do not clash with `logs/1`.

## What a person needs: built, and what was left out

Built in `build/ts-member/rebase`, in the order that was asked: API contract, daemon, program status, command
line, package. **The web page is not built** (it comes separately; the contract is complete for it).

### Decisions that were followed

1. Only a person enables a machine: the API (UI login or the socket) and the command line. Not the Vagrantfile (an
   unknown setting is refused as before) and not MCP.
2. (Superseded 2026-12-19: the program, units and settings file are in the main package; see JOURNAL.md.) A second package, `wei-tailscale`, which the main package Suggests at its own version. Made the way the
   log package is made (`packaging/logd`): `build.sh`, `copyright`, a hardened unit, a sysusers file, a settings
   file that is a conffile, `lintian-overrides`, `postinst`/`prerm`/`postrm`, `verify.sh`, `test-install.sh`, and
   licence notices made by `packaging/notices/notices.py --package tailscale`.
3. Both ways by default; "incoming only" is offered in the same place and said plainly (the command line's question and
   `docs/tailscale.md`).
4. SSH is offered, per machine, off unless the person asks (`--ssh`, API field `ssh`). The question says who decides who
   may sign in (the tailnet's access rules), that it answers on port 22 in place of the machine's own sshd, and that
   forwarding does not work; SFTP and scp do, through the machine's own sftp-server (stage 2b, below). A session is refused (403, naming the field `ssh`) for a machine that did not
   ask for it.
5. Funnel: built 2026-12-27, "Funnel: as built", below.

### The API (`api/openapi.yaml` first)

- Tag `tailnet`. `GET /tailnet`: the overview; always answered, with `configured: false` and the `problems` when the
  feature is off. `GET`, `PUT`, `DELETE /environments/{env}/machines/{machine}/tailnet`.
- `TailnetRequest` (no other field is accepted): `incoming_only`, `dns` (default true), `ssh`, `follow_recreate`.
- `TailnetState`: `off`, `pending`, `up`, `link_down`, `halted`, `replaced`, `missing`, `program_away`, `error`. Each state
  has a message in words. An agent that is too old, and a Windows machine, show `link_down` with the agent's own sentence
  (there is no separate "unsupported" code).
- The state stream carries a `tailnet` event (an overview) after the snapshot and after each change. **The machine view does
  not embed a tailnet summary** (this differs from the earlier plan): the page reads the overview event and `GET` per machine.
- 409 codes: `tailnet_off` (feature off), `machine_not_created`.
- `api/types.go` mirrors it; `web/src/api/schema.d.ts` is regenerated with `npm run gen`.

### The daemon

- `internal/tailnet.Service` owns the list of enabled machines, in `<state>/tailnet.json` (mode 0600, versioned,
  written atomically). It builds the narrow socket's policy in memory: **the policy file and the flags `--narrow-socket`
  and `--narrow-policy` are gone**. With the feature off there is no service, no file, no goroutine and no log line
  (`TestFeatureOffCostsNothing`).
- Membership belongs to Incus's `volatile.uuid`, as in the trial: a machine made again, or a copy, does not join unless
  `follow_recreate` was chosen. `MachineID` is a 503 while Incus is not ready, and the program keeps the devices when the
  list errors.
- `config.yaml` has `tailscale: {enabled, authkey_file}` only (an unknown key is an error; a relative path is refused).
  `control_url` and `ephemeral` stay in the program's settings file (`/etc/wei/tailscale.env`,
  `TAILSCALE_ARGS`), because they are the program's affairs. The narrow socket is `/run/wei/narrow.sock`,
  group `wei-tailscale` (0660; a missing group only warns).
- The program reports what it knows with `PUT /status` on the narrow socket (states `pending`, `up`, `link_down`,
  `error`, the addresses, the DNS state, warnings). The daemon says `program_away` when it has not heard for 15 seconds.
  Only enabled machines are accepted and passed on, and the text is cleaned (length, control characters).
- The sessions of Tailscale SSH are opened on the narrow socket only for a rule with `ssh` set.

### The program

`--ssh` is gone as a flag: the node opens or closes its SSH listener when the machine's choice changes
(`applySSH`; closing and listening again is tested on a real Incus by `tailnet_api`). It has `--version`, and when
`--authkey-file` is not given it takes `$CREDENTIALS_DIRECTORY/authkey`, which is where systemd puts the credential of
the unit. It is built with `-tags ts_omit_webclient` (see the licences below).

### The command line

`wei tailnet [status|enable|disable] [name|id]`; `enable` has `--incoming-only`, `--[no-]dns`, `--ssh`,
`--follow-recreate`, `-f`, `--[no-]wait`. It says what the choice does, per machine, in plain words, asks once, and with no
terminal refuses unless `-f`. `--machine-readable` gives records. `status` of a machine gets a "Tailnet:" line.

### The package

(Since 2026-12-19 this is part of the main package; `Replaces`/`Breaks` the old one below `<< version`. The text that follows describes the separate package as first built.)

`wei-tailscale_VERSION_amd64.deb` (7.1 MB; the program is 24 MB, static, no libc dependency). `Depends:
wei (= VERSION)`. Installing turns nothing on and starts nothing; it prints the four steps. The unit
(`Type=simple`, no socket activation) is skipped without `/etc/wei/tailscale.authkey`, takes the key as a
`LoadCredential`, runs as its own user with no capabilities, `ProtectSystem=strict`, `MemoryMax=2G`, and only
`AF_UNIX AF_INET AF_INET6 AF_NETLINK`. An upgrade restarts it only if it runs, and keeps it enabled if it was.
Remove keeps the keys; purge deletes them, and says so. `verify.sh` (43 checks) passes. `test-install.sh` runs the
install, the sandbox line by line, an upgrade, remove and purge in a Debian 13 container with no network
(`--network=none`): its result is in the final report.

### Licences of the new modules

The program links 29 modules that no other program of the product links (8 more are shared with the daemon). Read in the module cache (each module's licence file, and the
SPDX lines and text of the files that are linked): **all permissive, none that is not**. BSD-3-Clause: tailscale.com,
tailscale/gliderssh, tailscale/hujson, tailscale/peercred, 
filippo.io/edwards25519, go-json-experiment/json, hdevalence/ed25519consensus, go4.org/netipx, u-root/u-root,
golang.org/x/exp. BSD-2-Clause: creachadair/msync, godbus/dbus, huin/goupnp. MIT: anmitsu/go-shlex, creack/pty,
fxamacker/cbor, gaissmai/bart, jsimonetti/rtnetlink, mdlayher/netlink, mdlayher/socket, mitchellh/go-ps,
tailscale/wireguard-go, x448/float16. Apache-2.0: golang/groupcache, google/btree, pires/go-proxyproto, safchain/ethtool,
go4.org/mem. gvisor.dev/gvisor: Apache-2.0 for most files, with files under MIT and under a BSD-3-Clause licence that
the module's LICENSE file reproduces. Two of the new modules carry a PATENTS file (tailscale.com and golang.org/x/exp, like the Go modules the daemon already had): an
additional patent grant, not a restriction. A search of every linked source file for GPL, LGPL, AGPL, MPL, CC, SSPL and
BUSL found only the word "MPLS" and similar in comments. The one non-"ok" entry of the inventory,
`filepath-securejoin (BSD-3-Clause AND MPL-2.0)`, was already there, is linked only by the daemon, and was accepted before.

**`tailscale/web-client-prebuilt` is left out on purpose.** `tailscale.com/client/web` embeds a JavaScript bundle and a
font that are not described by the module's one LICENSE file (their own third-party licences are not listed there), and
the program never serves a web client. The Makefile builds with `-tags ts_omit_webclient`, `notices.py` lists the program
with the same tag, `build.sh` refuses a program that contains the module, and `verify.sh` checks it again. Without the tag
the inventory would have to answer for software that nothing here can read the licence of.

`inventory.txt` has 123 entries (it had 94 Go modules before); the new ones are marked as belonging to `tailscale`, and the main
package's notices do not carry them.

### What was left out of this stage

- The web page (asked for later). The contract has what it needs: the overview event, the per-machine `GET`, `PUT`, `DELETE`.
- Funnel (below). SFTP was left out here and built afterwards, the cheap way (below).
- A Vagrantfile key (not offered, decision 1).
- `tailscale_chain.star`, the first trial's scenario that used the removed flags, is deleted: the product's API does not expose
  ports.

## SFTP over Tailscale SSH: built the cheap way (stage 2b)

Correction found by the real-Incus run: `ListenSSH`'s own server has no subsystem handler, so the sftp request was refused by the
library before our code ran ("ssh: subsystem request failed"; the unit tests did not go through an SSH server). The program now serves
SSH itself (`sshserver.go`: tsnet `Listen(":22")` plus `gliderssh.Server`, own host key, WhoIs, session channels and `sftp` only), with
unit tests through a real SSH client.

Before: SFTP was refused with "the subsystem sftp is not offered". Now `subsystem sftp` runs the guest's own `sftp-server` through
the session that already carries shells and commands (`cmd/wei-tailscale/ssh.go`: `sftpCommand`). What was decided
and built:

- The command is fixed text of ours: a `/bin/sh -c` snippet that runs the first executable of `/usr/lib/openssh/sftp-server`,
  `/usr/libexec/openssh/sftp-server`, `/usr/lib/ssh/sftp-server`, `/usr/libexec/sftp-server`, `/usr/lib/sftp-server`. Nothing the
  client sent reaches a shell. It runs as the signed-in (normal) user, in the same way every command does, and only where SSH is on
  for the machine (the daemon already refuses sessions for the others).
- A guest without one: "SFTP is not available on this machine: it has no sftp-server (on Debian and Ubuntu: apt install
  openssh-sftp-server)" on the session's error stream and exit status 127. A Windows machine: the daemon refuses commands there
  ("runs Windows: commands and ports are not offered there yet") and the program says "SFTP is not available on this machine: ...
  (Windows machines have no SFTP here)". No Windows machine was run.
- scp works because OpenSSH's scp has used SFTP since version 9. Port forwarding and agent forwarding stay out (refused).
- Tests: `TestSFTPCommand*` (a machine with none; the first executable of the list is run and 70 000 binary bytes pass unchanged;
  the text is fixed); the scenario `tailnet_sftp` (real Incus, simulated tailnet) writes binary files of 0.3, 6, 2 and 1.5 MB with a
  Go SFTP client, the real `scp` and the real `sftp` of the runner (through a forwarder in the simulation's namespace, through the
  peer), compares sums with `sha256sum` in the machine, checks the owner, that a machine without SSH on gives no SFTP, and that
  after the sftp-server is moved away the message and status 127 come back for the SFTP client and for scp. (Its result is in the
  final report.)
- The simulation got two operations for it: `peer_sftp` and `peer_scp` (`internal/tailnetsim/sftp.go`); `github.com/pkg/sftp`
  (BSD-2-Clause, already in the module graph) is now a direct requirement of `go.mod` because of them. It is in the test runner
  only, never in a shipped program (`check-release.sh` refuses the simulation there).

The assessment that led here (kept):

**Through the agent's file functions: not cheaply.** The agent's file function (`POST /files`) is an upload only: it
unpacks a tar archive into a destination, as a named user, with the escape, symlink and limit rules. It has no download, no
directory listing, no stat, no rename, no delete and no ranged read or write, so it can carry `scp -t` style uploads at best,
and none of what an SFTP client needs (`stat`, `readdir`, `open`/`read`/`write` at an offset, `rename`, `remove`, `mkdir`,
`chmod`, `realpath`, `fsetstat`). To do it that way:

1. Agent: a new, libc-free set of calls (list, stat, read at an offset, write at an offset, rename, remove, mkdir,
   chmod/touch, readlink, symlink) that run **as the signed-in user** (the agent already switches user for `files` and
   sessions), with the same path discipline as `Unpack` (no escape through a symlink; the guest is the one that is
   untrusted, so nothing in the *results* may be used as a host path, and there is none here: it all stays in the guest).
   Roughly 600 to 800 lines plus tests, a new capability string (`files2/1`), and the Windows agent either implements it or
   answers `unsupported`.
2. Narrow socket: one more kind of session (`sftp`) that carries those calls, so the program stays free of the guest's data
   other than what the SSH client sees.
3. Program: an SFTP server on the SSH session. `github.com/pkg/sftp` (BSD-2-Clause) is already in the module graph (indirect)
   and has a request-server interface, so the program would be glue of about 400 lines.
4. Tests: every operation against a real Incus container, the tricky cases (a symlink that points out of a folder, a file
   being written while it is read, a huge directory, a client that disappears) and the limits.

About two to three days of work and a new part of the agent that every guest runs, which is why it is not recommended as the
first way.

**Cheaper: use the guest's own `sftp-server`.** The session that already carries shells and commands is a binary-clean stream
(the same one that `ssh host command` uses). For `subsystem sftp` the program would open a session whose command is a fixed
snippet that finds and runs the guest's `sftp-server` (`/usr/lib/openssh/sftp-server`, `/usr/libexec/openssh/sftp-server`,
`/usr/lib/ssh/sftp-server`, `/usr/libexec/sftp-server`) and says "this machine has no sftp-server (install openssh-sftp-server)"
and exits 127 when there is none. About 40 lines in `ssh.go`, no change to the agent or the daemon (the command is fixed text of
ours; no word from the tailnet reaches a shell), plus tests with a fake session and one scenario on a real Incus container that
copies a file in and out. Limits: the guest must have the package (Debian's `openssh-server` installs it; minimal images and
Alpine may not), it runs as the signed-in user with that user's rights, and Windows machines do not get it. `scp` (which uses
SFTP in current OpenSSH) then works too. Port forwarding is a different matter (`direct-tcpip` requests): it would need the
agent's `tcp` kind and a policy of its own, and is not covered.

My advice, if it is wanted: the cheap way, about half a day, told plainly in the question of `--ssh`.

## Funnel: a plan (built 2026-12-27; "Funnel: as built" is at the end of this page)

Funnel makes a service in a machine reachable from the **public internet** at `https://<device>.<tailnet>.ts.net[:port]`.
Everything below follows from that: it must be hard to turn on by accident, impossible to turn on by a project or an AI
client, and visible wherever the machine is shown.

**What it is technically.** tsnet's `ListenFunnel("tcp", ":443")` (public ports 443, 8443 and 10000 only, TLS terminated by the
node with a certificate from the tailnet). The program dials the machine's loopback port through the agent's existing `tcp`
kind and copies the bytes. It needs the tailnet to allow Funnel for the device (a `funnel` node attribute in the access rules,
and HTTPS certificates enabled), which only the tailnet's owner can do; the program cannot, and says so when it is missing.

**Who and how.**

1. Per port, never per machine: a rule is `{public_port: 443 | 8443 | 10000, machine_port: 1..65535}`. No "all ports".
2. Only a person: the same two doors as enabling a machine (the API with a UI login or the socket, and the command line). Not
   the Vagrantfile, not MCP, not the agent, not the program.
3. Needs the machine to be a member already, with its identity (`volatile.uuid`) recorded; refused with the field named
   otherwise.
4. An extra confirmation that contains the public address: `PUT .../tailnet/funnel/{public_port}` needs `{machine_port,
   confirm_url}`, where `confirm_url` must equal the address the daemon computes (`GET` of the same path says it,
   `https://web-shop.tailnet-name.ts.net/`); a wrong or missing one is a 400 naming the field. The command line shows the address and the
   sentence "Anyone on the internet can reach this service. Nothing on this computer or in the tailnet's rules asks them
   who they are." and asks the person to **type the address**; `-f` does not skip it (a script passes `--confirm-url`).
   The web page does the same with a typed address, never a single button.

**Where it is shown.** Every place that shows a machine, with the word "Public" and a distinct colour: the machine list, the
machine page, `wei status`, `tailnet status`, the state event, and `GET .../tailnet` (a `funnel` array with
`public_port`, `machine_port`, `url`, `state`: `pending|up|error`). A machine with an open Funnel cannot show as plain "up".

**When it goes off, by itself.**

- After the machine is destroyed and made again, or is a copy: **off**, always, and never carried by `follow_recreate` (that
  setting carries the tailnet membership only). The rules are keyed on the machine's `volatile.uuid` like the membership, and
  are deleted with it.
- When the person disables the machine's membership, or turns the feature off in the config.
- When the program's report says a rule failed for a while (it is shown as `error`, not retried silently forever).
- A halted machine keeps the rule but serves nothing (the dial fails); the state says `halted`.
- A daemon that restarts loads the rules back from `tailnet.json`; a program that restarts only opens what the daemon lists.

**Limits and records.** The narrow policy lists the ports; the program opens nothing else and refuses a machine-port the
person did not choose (the visitor never chooses the destination). Connections per rule and bytes per rule are counted and
bounded (a cap on concurrent connections, a read deadline before the first byte), and the program logs each rule opening and
closing, and a count of connections per hour, never the visitors' addresses or content. The daemon logs the person's action
with the address that was confirmed.

**Narrow socket.** `Rule.Funnel []FunnelPort`; the program reports the state of each in `PUT /status`.

**Tests.** The simulated control server cannot give Funnel, so the pieces are tested in parts: the API and the CLI (the typed
address, the refusals, the keys on the machine's identity, the off-after-recreate rule) with the daemon alone; the narrow
policy and the program's dial path with a fake listener; and the real thing (`ListenFunnel`, certificates, the public path)
**needs a real tailnet and is not provable here**: the first run on one must be done by a person, watched.

Work: the contract and the daemon about two days, the program one, the command line half a day, the web page one, the tests
as above. (Built 2026-12-27, with the owner's changes below; this is the plan as it was written.)

## What the first trial found

(The first trial's text, unchanged in its facts, is in `.agents/docs/design/tailscale.md`
of the main tree: shell and commands over `ListenSSH`, no SFTP or forwarding,
the narrow socket, the `tcp` kind, logs going to Tailscale unless `logtail.Disable()`,
the 21 MB build, memory 9 MB and 135 goroutines per device, the licences. All of it is
still true and the program here is that program plus the link.)

## Not proven

Real tailnet: Funnel's public path (a visitor from the internet reaching the machine through Tailscale's ingress; the HTTPS
certificates it needs; the `funnel` attribute in a real policy), key expiry, tags
and access rules of a real policy, `grants`, the real DERP path and its effect
on speed and latency, ephemeral devices' cleanup, names that the real service
gives a returning device (`web-shop-1`), MagicDNS names of a real tailnet (the
suffix is random there), memory against a large network map. A VM guest (only
containers were tried; the agent is the same code, but `/dev/net/tun` in a VM is
the VM's own kernel and nothing needs to be passed in). A machine with
NetworkManager or plain `resolv.conf` (read from the code and the refusals,
status "not set"; not run on such an image). Windows. Firewalls inside the
machine (nftables rules that drop the interface's packets are the machine's own
affair). A very large number of members in one process (the first trial's 20
devices at 193 MB is the only data). The check-release rule was run on the
trial's tree only: it says the tailnet simulator is not in any shipped program.
`make e2e-pkg` needs the inventory to include the new modules: it does now (`inventory.txt` lists the program `tailscale`).

### The owner's answers on Funnel (2026-12-27)

1. **Build it**, after Gossip G1 (both change `api/openapi.yaml`).
2. **Uses: mainly webhooks and demos.** The per-port rules stay (443, 8443, 10000).
3. **The safeguards are right, with one change:** "without an explicit allowance, only a person can open it." So a Vagrantfile (or
   another non-person source) may *ask* for a Funnel rule, but it is held, like an `incus_config` key outside the safe list, until a
   person allows it, with the typed address. **Proposed** shape, to confirm: the allowance is per machine, public port and machine
   port, ends when the machine is destroyed, made again or copied, or when the rule leaves the Vagrantfile; MCP, the agent and the
   program still can never open one; a daemon setting can forbid Funnel entirely.

## Funnel: as built (2026-12-27)

Built to the plan and the owner's answers above. **PROPOSED** marks a choice that the plan or the answers did not settle; each is
open to the owner's change. Nothing in this section was run against a real tailnet.

### What exists

- **Contract** (`api/openapi.yaml`, `api/tailnet_funnel.go`): `GET|PUT|DELETE /environments/{env}/machines/{machine}/tailnet/funnel/{public_port}`
  and `POST .../decline`; `TailnetMachine.funnel` (the `funnel` array: `public_port`, `machine_port`, `url`, `state` of
  `pending|up|error|halted`, `source`, `opened_at`, `opened_by`), `TailnetOverview.funnel_requests` and `funnel_forbidden`;
  `MachineSpec.tailnet.funnel` (the Vagrantfile's asks). The PUT body is `{machine_port, confirm_url}`. The sentence is `api.FunnelNotice`.
- **Daemon** (`internal/tailnet/funnel.go`): rules are in `tailnet.json` (mode 0600) with the machine's `volatile.uuid` they were
  opened for (`Instance`); a rule is served and shown only while the live id is that instance, so a machine made again or copied
  stops being served at once, before the daemon prunes the rule (it prunes on the next tick and on `MachineGone`). `follow_recreate`
  never carries a rule (`narrow` lists a rule only for the same instance, and fail-closed when the id cannot be read). Rules end with
  the membership, with the environment, and with the feature (`Switch(off)` closes them; a daemon that starts with the feature off removes
  those a file holds: `ForgetFunnel`, which reads nothing when there is no file, so `TestFeatureOffCostsNothing` still holds).
- **Narrow socket** (`internal/narrow/funnel.go`): `Rule.Funnel []FunnelPort`; the program is told `MachineInfo.Funnel` (public port and a
  revision) and asks `GET /machines/{env}/{machine}/funnel/{public}` to reach the machine; the daemon looks up the machine port itself
  (the visitor, and the program, never choose it), re-checks the identity, and caps connections per rule (`Options.MaxFunnelConns`,
  64). The program reports each rule in `PUT /status` (`up|error` with a message). Nothing of Funnel exists for the guest agent: a
  test scans its sources (`TestTheGuestAgentHasNoWayToOpenFunnel`), and `TestNoToolOpensFunnelOrTouchesTheTailnet` does the same for MCP.
- **Program** (`cmd/wei-tailscale/funnel.go`): one set of rules per device; `tsnet.ListenFunnel("tcp", ":N", tsnet.FunnelOnly())`
  (so tailnet traffic to the same port still goes to the machine); a first-byte deadline (`--funnel-first-byte`, 15 s) before the
  machine is asked; `--funnel-max-conns` (64); counters of connections, refused connections, silent ones, unreachable machines and bytes
  logged hourly and when a rule closes, with no visitor address; failures are retried 5 times with doubling pauses and then left as
  `error` until the daemon's revision for the rule changes (a person acted). At a device's start it clears a Funnel setting that a killed
  run left in the device's own serve config.
- **Doors**: the REST routes are reachable from the web UI's login, the Unix socket and the Incus proxy only (the same handler kinds as
  enabling a machine); opening and declining are refused over plain http away from loopback (`403 insecure_origin`).
- **Vagrantfile**: `tailnet_funnel` in the provider block (an integer, `{port:, public:}`, or a list); `config.tailnet.*` is still
  refused. The ask is kept in memory by the daemon (`SyncSpec` through the services hub, and `SyncAll` when the feature turns on), is
  not part of the machine's spec hash, and a rule opened on a matching ask has `source: vagrantfile` and ends when the ask changes or
  leaves.
- **Command line**: `wei tailnet funnel [status|open|close|decline]`; `-f` is refused with an explanation; `--confirm-url` for scripts.
  `wei status` and `wei tailnet status` list what is public.
- **Web UI**: `PublicBadge` (machine lists, the Tailnet table, the machine's page), `PublicBanner` (every page), the machine's Funnel
  section, the dialog with the typed address, and a `FunnelAskCard` in the requests tray and on the Tailnet page.
- **Setting**: `tailscale.funnel: allow|forbid` (default `allow`).

### Decisions that are not in the plan (PROPOSED)

1. The public ports are exactly 443, 8443 and 10000 in the API, whatever the tailnet's policy allows (the policy can allow fewer; the
   library's refusal is shown to the person).
2. The typed address is compared without case and with one trailing `/` ignored; nothing else is lenient. The address for 8443 and
   10000 has the port; for 443 it does not.
3. "Not a member" is a `400` with field `/tailnet` (the plan says "refused with the field named"); an address that is not known yet
   (the device has not reported its name) is `409 funnel_address_unknown`; `funnel_forbidden` and `funnel_confirm_url` are new codes.
4. The setting is `tailscale.funnel: allow|forbid`, and `forbid` also closes rules that were in the file.
5. The Vagrantfile spelling is `tailnet_funnel`, and the spec's is `tailnet.funnel`; there is no `enabled` in the spec's `tailnet`
   (a Vagrantfile can't make a machine a member).
6. An allowance is the rule that a person opened on an ask. It is "per machine + public port + machine port": a different machine port
   in the Vagrantfile is a new ask, and a rule that came from an ask ends when the ask changes or goes (a rule that a person opened without an
   ask is theirs and is not tied to the Vagrantfile). Declines are kept in `tailnet.json` until the ask changes.
7. The state `halted` is shown by the daemon when the machine is not running; the program does not know it.
8. After repeated failures a rule is `error` and is not tried again until a person opens it again (the daemon's revision for the rule
   is a counter that changes with each open); it is not removed.
9. `opened_by` is `web`, `socket` or `incus` (the way in of the person), not a user name.
10. ~~No entry in the change log~~ **Reversed and built 2026-12-28** (see the owner's answer at the end): the daemon's log and the change log (kind `funnel`) both have the action.
11. The ask is held at the overview level (`funnel_requests`), so the web UI, `wei tailnet funnel` and the tray read one list.
12. The web UI host device does not exist yet, so its "never Funnel" test is not written (see `tailnet-web-ui.md`): the guard today is that
    no Funnel route or narrow entry takes anything but a machine of an environment.
13. Connection cap and first-byte deadline are flags of the program (`--funnel-max-conns`, `--funnel-first-byte`) and the cap is also the
    daemon's `MaxFunnelConns` per rule on the narrow socket; neither is a setting of the daemon.

### What the tests prove, and what they cannot

- With the daemon alone (`internal/rest/provision/tailnet_funnel_test.go`, `internal/daemon/tailnet_funnel_test.go`,
  `internal/tailnet/funnel_test.go`, `internal/vagrantcli/cmd_tailnet_funnel_test.go`): the typed address and every refusal naming its
  field, the keys on the identity, off after recreate and with the feature, the Vagrantfile hold, allow and decline, the forbid setting,
  and a rule surviving a restart of the daemon.
- The narrow policy and the program with a fake listener (`internal/narrow/funnel_test.go`, `cmd/wei-tailscale/funnel_test.go`): reach
  limited to the rule's port, the cap, the first-byte deadline, the retry-then-error, and that the log never has a visitor's address or
  content.
- On the simulated tailnet (`internal/tslab`, `TestFunnelListenerOnTheDeviceAndTheTailnetsOwnRefusal`): the device's own Funnel listener
  is accepted on 443 and refused by the library for a port the tailnet does not list. The simulated control server grants the `funnel`
  attribute and HTTPS by default, but there are no ingress nodes: **no visitor can arrive**.
- Web: vitest (`web/tests/funnel.test.tsx`) and a browser spec against the mock (`web/e2e/funnel.spec.ts`). The fake e2e scenario
  `tailnet_funnel_gate` covers the spec checks and the off-feature answers on every target.
- **Not proven, and not provable here**: a request from the internet through Tailscale's ingress reaching the machine; the tailnet's
  certificate for the device's name being issued; the `funnel` node attribute in a real policy; what a real tailnet says when a port
  is not allowed (the words of the refusal are the library's). The first run on a real tailnet must be done by a person, watched.

### The owner's answer on Funnel's proposed decisions (2026-12-28)

Accepted, with one change as recommended: opening, closing and declining a Funnel rule go in the **change log** (with the confirmed
public address and who acted), as other person-allowed actions do, not only in the daemon's log (proposed decision 10 reversed).

### As built: Funnel in the change log (2026-12-28)

- Kind `funnel` (`api.ChangeFunnel`, in `ChangeKind` of the OpenAPI; the Activity page says "Public (Funnel)"; there is no `tailnet` kind). One entry has `environment`,
  `subject` and `machines` of the machine, and a `detail` such as `public port 443 to machine port 8080, address https://web-shop.tail1234.ts.net/, source person`
  (the address is the one the daemon computed and the person confirmed; `source` is `person` or `vagrantfile`). Nothing of a visitor exists in the daemon to put there.
- Actions: `open` (also when it replaces the machine port of an open rule), `close`, `decline` by the person, `by` being `web`, `socket` or `incus` (class
  `person`); a refused request writes nothing. By `daemon`: `close` with the reason after the detail (machine destroyed, or made again/copied; environment
  deleted; taken off the tailnet; feature turned off, at once or found off at start; `tailscale.funnel: forbid` closed it at start; the Vagrantfile no
  longer asks), and `error` (outcome `failed`) when the host program's report for a rule moves to `error`, i.e. after its retries.
- The `error` line is made when the report changes, so it is once for each revision of a rule while the daemon runs, and again once after a daemon restart
  while the program still reports the same failure. A rule that was already closed by a person is not closed again by the daemon.
- `internal/tailnet/funnel.go` (`funnelLog`, `funnelEnded`, `noteFunnelErrorsLocked`); `tailnet.Options.Changes`; `ForgetFunnel(path, changes)`.
  Tests: `internal/tailnet/funnel_changes_test.go`; the scenarios `tailnet_funnel_gate` (fake: the kind is known, a refused request writes nothing) and
  `tailnet_funnel` (podman: the sequence of lines of a real run on the simulated tailnet).
