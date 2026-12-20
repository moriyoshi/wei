# Peers isolation: what a compromised machine can do to its peers, and safer defaults

Asked for on 2026-12-27 (the review's question 2, "In peers isolation, may a compromised machine see its peers' traffic?"; the owner:
"If we could have safer defaults, do so."). Status: **P0 (the spikes) and P1 (filtered peers, the default) are built (2026-12-28; see "As built: P1" at the end), and P2 (a static
switch) is built (2026-12-29; "As built: P2"); P3 (routed peers) is too ("As built: P3"); P4 (rules between peers) has its own design, [peer-rules](peer-rules.md), which waits for the owner.** It is part of
[egress](egress.md) ("The network side", "Security"): that design keeps the **host** out of reach of an isolated machine and gives
the machines one switched network. It says of the machines themselves only "they are peers: they trust each other as much as the
environment's members do" (the card's own comment in `internal/machine/isolate.go` says the same). This document is about what that
sentence costs, and what to do instead.

What was done to write it: the code and the journal read (`internal/machine/isolate.go`, `internal/isolate`, the S1 results), and the
Incus 7.7 source for the NIC keys and the firewall it makes (`internal/server/device/nic_bridged.go`,
`internal/server/firewall/drivers/drivers_nftables*.go`, read as data), then run on the podman target (section "Phase 0: what was
measured"). Every statement about the Linux kernel's bridge that was from memory and not from a measurement was marked *(to
measure)*; those marks are now replaced with a result, `(measured Rn)`, pointing at "Phase 0: what was measured" below, or stay as
*(to measure)* where P0 did not cover them (noted there too). The attack rows were a checklist to prove on the podman target; most
are now findings, a few are not yet measured (said so below), and two are corrected from what the first draft assumed.

## The threat, in one paragraph

Machine A of an environment is compromised: someone has root in it. In a container that is root of a user namespace that owns the
machine's network namespace, so it holds `CAP_NET_ADMIN` and `CAP_NET_RAW` there: it can change the card's MAC address, send and
read raw frames, turn promiscuous mode on, add addresses and routes. In a VM it is more: the card is whatever the guest driver
makes of it. The host side of both is the same thing: **a port on a Linux bridge** (`iso<hash>`), the host end of a veth (container)
or a tap (VM). The guest cannot change anything on the host side. The question is what the bridge and the host's firewall do about
frames that A sends and A reads.

## 1. What A can do to B and C today

### What is already there

| Control | State | What it covers |
|---|---|---|
| The isolated bridge's config (`IsolatedBridgeConfig`) | `ipv4.dhcp=false`, `ipv4.nat/firewall/routing=false`, `dns.mode=none`, `ipv6.address=none`, one address (the gateway `10.99.<h>.1/24`) | Incus runs no DHCP, DNS, router advertisement or NAT on it. It does **not** stop a guest from running its own. |
| The `wei_isolate` table of `wei-isolate` (`inet`, priority -100) | input from the bridges dropped except the transparent mode's two ports, and those only from a card pair `ether saddr . ip saddr @cards`; forward from or to a bridge dropped unless in and out are the same bridge; output to a bridge dropped except answers | **The host** is protected from the machines. It looks at nothing that goes from one machine to another: frames that the bridge switches never reach the `inet` hooks (they do, with the bridge as both interfaces, only when `br_netfilter` is loaded, which we cannot count on; the table leaves them alone, on purpose). |
| `security.mac_filtering`, `security.ipv4_filtering`, `security.ipv6_filtering`, `security.acls` on the card | **not set** (`IsolatedDevice` makes `type`, `network`, `hwaddr` and, for containers, `name`) | Nothing. In Incus 7.7 these make nftables chains of the **`bridge`** family (the frame's source MAC, ARP's sender, IPv4 and IPv6 sources, router advertisements and DHCP replies from an instance) plus a `netdev` ingress chain on the host end for the source MAC. S1 found that the WSL 6.6 kernel has no `bridge` family and Incus then fails the *start* ("Failed to create table bridge ... Operation not supported"); that is why they were left out. |
| `security.port_isolation` on the card | **not set** | Nothing. See section 2. |
| Per-machine rate limits on the card (`limits.ingress`, `limits.egress`, `limits.max`) | not set | Nothing. |
| The guest's own settings | the agent writes an address `/24` and, for transparent mode, the default route and resolver; it sets no `arp_ignore`, `accept_ra` or `rp_filter`; cloud images keep their own DHCP client on the card (S2: `systemd-networkd-wait-online` waits two minutes for it) | Nothing a hostile peer respects: a guest's own settings are not a control, the peer is root there. |

So **the machines of an environment are on one unfiltered Ethernet segment**, and the only thing the host adds is that the
segment ends at the host. The `cards` pairs bind a source to the *gateway*, not between machines.

### What A can do (to be proven on the podman target, spike S-A)

"Sees" means reads the content of frames that are not addressed to A. "Gets" means gets B's or C's traffic to go through A.

| Attack | Needs | Result today | Kept out by |
|---|---|---|---|
| **Read unicast between B and C, passively** (promiscuous mode, `tcpdump`) | nothing | **Not possible in the normal case** *(measured R1)*. A Linux bridge learns each source MAC's port and sends a known unicast frame to that port only; A's port never gets it (a marker in a B-to-C TCP stream, 0 of 0 captured). It does get **unknown-unicast flooding**: a frame for a MAC the bridge has no entry for (removed by hand with the bridge's `flush` sysfs file, standing in for the 300 s ageing of a silent machine, which was not itself timed; also true after a bridge restart, or one-way UDP to a machine that never speaks) goes to every port, and A captured it. | nothing |
| **MAC flooding** (`macof`) to make the bridge a hub | nothing | **Does not turn it into a hub** *(measured R2, R3)*: a program on A that put 20,000 forged source MACs on the wire in 0.14 s was learned in full (20,003 FDB entries after), and B and C's own stream was still never seen by A once the flood had passed; not a hub, but also **not capped**. The limit the first draft hoped for, `fdb_max_learned`, does not exist on this kernel: `ip link set <br> type bridge fdb_max_learned 50` returns success and `bridge -d link show` reports no such attribute, but a flood of 5,000 forged MACs afterwards still grew the table past 5,000 entries. The effect is **host memory and CPU**, uncapped by this kernel, aged out after 300 s (not independently timed). A DoS of the host, not a way to read. *(PROPOSED, changed: do not rely on `fdb_max_learned`; it is a no-op on the WSL 6.6 kernel. Section 2C's static switch, or option A's per-port pin, is the only cap that was shown to hold.)* | nothing |
| **Port stealing / MAC spoofing of a peer** | change the card's MAC (root in a container, VM) | **Confirmed** *(measured R4)*: A sends frames with C's source MAC; `bridge fdb show` moves C's entry to A's port at once, and ping to C's address got no reply once A held the entry (A would read them, and can send them on to C after restoring the entry: a man in the middle without ARP). | nothing |
| **ARP spoofing / poisoning** (unsolicited or forged replies; gratuitous ARP) | raw sockets | **Partly corrected** *(measured R5, R6)*: a **gratuitous ARP reply** (opcode 2, unsolicited, sender = target) to an existing neighbour entry did **not** change it on Debian 13 (`arp_accept=0`, the image's default, and Linux does not use an unsolicited reply to update or create an entry under that setting). A forged **ARP request** (opcode 1, "who-has B tell &lt;gateway's address&gt;=A's MAC") **did** overwrite an existing entry for the gateway (STALE, A's MAC); B's own next ping to the gateway address was then captured at A, confirming the hijack. So the vector that works by default is the request, not the reply; the row's "or forged replies" undersold the request's role and oversold the plain gratuitous reply's. | nothing |
| **Impersonating the gateway** (ARP for `10.99.<h>.1`) | raw sockets | **Confirmed by the ARP-request method above** *(measured R6)*: once B's neighbour entry for the gateway points to A, B's traffic to that address (the default route and the resolver) is captured at A. TLS still verifies (not independently retested; follows from the host's CA key never leaving it, unaffected by this measurement). | nothing |
| **Impersonating a peer toward the host** (A sends with B's MAC and address to the gateway) | change the card's MAC, set B's address | **Not measured**: this needs the real daemon's transparent or proxy way out and the `wei-isolate` `cards` set in force, which P0 did not stand up (time; the mechanism itself — that `ether saddr . ip saddr @cards` is satisfied by anything the card can be told to send, since changing both is exactly what port stealing (R4) and MAC spoofing already showed working — was not re-derived against a running daemon). | nothing (the pair set binds identity to a MAC and address the card can forge; unchanged from the design read) |
| **DHCP spoofing** (a DHCP server on A) | a socket on 67 | **Measured on debian/13, worse than hedged** *(measured R7)*: `dnsmasq` on A, offering a lease with itself as router and DNS, was accepted outright by the image's `isc-dhcp-client` with no server on the segment to compete. The agent's static address and a default route at metric 1 were then added on top (as the agent would), but **`ip route get` still chose the DHCP route** (installed with no metric, effectively 0, which beats metric 1): A would hijack **both the default route and DNS**, not only DNS as the first draft hedged. DNS stayed pointed at A regardless. *(PROPOSED, changed: "which wins is by metric" is resolved, and resolved against the agent, at least for `isc-dhcp-client`; the agent's route needs a lower metric than any DHCP client can be expected to use, or the agent needs to remove a foreign default route, to hold even the route.)* Ubuntu 24.04 (`systemd-networkd`'s own DHCP client) was not measured (time): the row is not yet closed for every image. | nothing |
| **Router advertisement / NDP spoofing** | raw IPv6 sockets | **Confirmed** *(measured R8)*: a forged RA from A (default router, a bogus `/64` prefix, an RDNSS option) was accepted by B with `accept_ra=2`: a SLAAC address in A's prefix, and an IPv6 default route via A's link-local address at metric 1024, both visible in `ip -6 route show` afterwards. The RDNSS/DNS half was not confirmed: `resolvectl` still showed only the IPv4 server in this ad hoc setup, where the interface was not under `systemd-networkd`'s management (as a real guest's would be) and so never consumed the RA's DNS option; the route hijack itself needs no such management and is proven. | nothing |
| **Listening to broadcast and multicast** (ARP requests, mDNS, LLMNR, SSDP, NetBIOS, DHCP requests, IGMP/MLD) | nothing | **Confirmed** *(measured R9)*: A, promiscuous, captured B's `arping` broadcast aimed at the gateway. A learns names, addresses, MACs and services of its peers. The bridge's multicast snooping makes no difference without a querier (registered groups can also be joined by A; not independently retested). | nothing |
| **Reaching the peers' services** | nothing | By design (decision 3 of egress.md); not independently tested (a listener plus a connect was not run), but it follows from every other row: nothing on the segment stops a TCP connect to an open port. **The largest exposure and no option below removes it by itself**: lateral movement into B's open ports is a firewall matter inside B, or a host-side pair rule (section 2, routed). | nothing |
| **DoS**: a broadcast or ARP storm, flooding a peer, flooding the host's end of the bridge (`wei-isolate` drops those frames at the input hook, which costs CPU, not safety), conntrack entries (every redirected TCP SYN makes one: the table is the host's, not the machine's) | nothing | **Not measured** (time: no dedicated line-rate storm or host-counter run). The MAC-flood number above (R2, R3: 20,000 frames in 0.14 s, uncapped) stands in for the FDB half of this row; the broadcast-storm and conntrack halves are still as the design read them. | nothing |

What A **cannot** do, and the controls that make it so: reach or route through the host (the `wei_isolate` table, proven by
`isolate_hostile`); reach another environment's machines (a bridge each, forward between bridges dropped); go around the daemon to
the internet (no route, the table's drops); read the host's secrets.

**Containers and VMs.** At L2 they are the same: the host end of the card is a bridge port, and everything in the table above is done
by the guest. Differences that matter: a container needs `CAP_NET_ADMIN` or `CAP_NET_RAW` in its namespace for most of it (an Incus profile that drops them would close the easy ways, but that is not a control we set or can assume); a VM has them always, and can also use a second virtual card if the profile gave it one (the profile's cards are masked,
`isolation: peers` leaves only ours). **Windows guests** are VMs: the same, and Windows adds its own broadcast traffic (NetBIOS,
LLMNR, SSDP, WS-Discovery) which every peer hears.

## 2. Safer defaults and what each costs

Five ways, from least to most change. They combine: the filter (A) is the foundation of the others.

### A. Pin each port's source (wei-isolate, `netdev` or `inet` ingress hook on the host end of the card)

For every machine's card, `wei-isolate` installs a small chain at the **ingress hook of the host-side interface** (the veth or tap),
so it runs before the bridge learns anything, and drops what is not the machine's own: source MAC other than the card's; ARP whose
sender MAC or sender IP is not the card's pair (a probe with sender `0.0.0.0` is allowed); IPv4 whose source is not the machine's
address (DHCP discover from `0.0.0.0` allowed, as Incus does); every Ethernet type except ARP and IPv4 (this kills IPv6 RAs and NDP
and the IPv6 route-through); `udp sport 67` and `sport 547` (a DHCP or DHCPv6 server on a machine); plus a **rate limit** on
broadcast and multicast frames per port (storms), and on frames per second in total as a ceiling.

- **Stops**: MAC spoofing and port stealing, ARP poisoning (the gateway included), impersonating a peer toward the host (the card
  pair can no longer be forged: the MAC is pinned at the port, the address at the same chain), DHCP and RA spoofing, MAC flooding
  (one source MAC per port, so no entries to forge), IPv6 detours, storms.
- **Does not stop**: reading broadcast and multicast; unknown-unicast flooding (see C); lateral movement to peers' services; a
  machine that sends too much unicast.
- **Why this and not Incus's own keys**: Incus's `security.mac_filtering`/`ipv4_filtering` do most of it, but with the `bridge`
  family, which the WSL kernel lacks (S1), so they cannot be the default for a product that ships as a WSL distribution, and they
  leave DHCP servers and unknown unicast alone. The helper's chain uses only the ingress hook; Incus 7.7 itself uses a `netdev`
  ingress chain for the source MAC, and that is what this must use too *(measured R10, changed from the first draft)*: on the
  WSL 6.6 kernel, an `inet`-family ingress chain filters correctly on a **veth** (a container's port) — the same MAC-pin rule
  that stops port stealing on a container (R4) also blocked it when installed on A's own port — but **never fires at all on a
  tap** (a VM's port): an unconditional counter rule at the tap's ingress hook, tried at priorities -500, 0, 100 and the named
  `filter` priority, stayed at zero for every frame written into the tap, while the identical rule in the **`netdev`** family
  caught every one. `nft` accepts the `inet` rule on a tap with no error, so a kernel that filters containers under `inet` and
  silently lets every VM's forged frame through is exactly the kind of control AGENTS.md says not to ship quietly: **PROPOSED
  (changed): the helper's chain must use the `netdev` family for every port, container and VM alike, not `inet`** (dropping the
  "netdev older" framing — on this kernel `netdev` is required for VMs regardless of kernel age, and using it everywhere avoids
  a filter that silently differs by instance type). The helper already probes kernel features and the daemon already names a
  missing one, so a kernel without the `netdev` ingress hook refuses `peers` naming the feature, and says to use `alone` or
  `open` (below), never a silent downgrade.
- **Cost**: **breaks** a guest that legitimately sends other source MACs or addresses from its card: nested virtualization or
  containers with bridged or macvlan networking on the card (libvirt, `lxd`, Docker `macvlan`), VRRP and MetalLB's layer 2 mode,
  more than one address on the card, IPv6 between peers, a machine acting as a router for peers, PXE/DHCP between peers. Docker's
  default NAT bridge in a guest is fine (the source is the card's). A **host** cost: one chain per machine, kept by a privileged
  program that now reacts to interfaces coming and going.
- **The port's name has to be known** before the machine starts: the card gets `host_name` (an Incus NIC key, "the name of the
  interface on the host"; for a VM it is the tap's name), e.g. `wp` plus 10 hex of a hash of the instance. The helper then installs
  the chain when the interface appears (it watches netlink, `AF_NETLINK` is already allowed in its unit). The ingress hook needs the
  device to exist, so there is a window between Incus creating the port and the helper's chain; **measured on a container** *(measured
  R11)*: netlink reports the new port 40 to 75 ms after `incus start` returns, the chain goes in about 5 ms after that (under 7 ms
  in four runs), and the guest's first real frame on the bridge was not seen until roughly 150 to 200 ms after the port appeared —
  comfortably after the chain, not before it. A VM's timing (when its guest actually boots and the driver sends its first frame)
  was not measured: there is no KVM in the podman target, so S-B's tap was made by hand and never had a guest behind it; the
  window is plausibly similar (the tap exists before QEMU attaches, same as the veth exists before Incus moves it into the
  container) but that is not proven. The daemon closes it from the other side: after every start it asks the helper whether the
  machine's port has its chain (`check`, now with the port) and **stops the machine if it has not**; before every start it
  already checks the table. The chain is kept in a **table of its own** (`inet wei_ports`; now `netdev wei_ports`, R10), so that a
  port that has just gone away cannot make the main table's atomic update fail. **Also measured** *(measured R12)*: the chain
  survives the device going down and up, being taken off its bridge and put back on (`nomaster`/`master`), and being renamed; it
  does **not** survive the device being deleted (the table is left behind, empty: `nft list table` shows no chain), and a new
  device made with the same name does **not** pick the old chain back up — the helper must notice the deletion and either drop
  the stale table or treat a same-named device as new and reinstall, since nothing does that for it.
- **Windows guests**: nothing to do in the guest (host side only). Its IPv6 and NetBIOS-over-IPv6 traffic is dropped.
- **VMs and containers**: both are ports; for a VM the tap name is `host_name` too.

### B. Port isolation, and the host routes between the peers ("routed peers")

Incus has `security.port_isolation` for bridged cards ("prevent the NIC from communicating with other NICs in the network that have
port isolation enabled"; it sets the kernel's per-port `isolated` flag; API extension `instance_nic_bridged_port_isolation`; native
bridges only, **no nftables bridge family needed**). With the flag on every card, a frame from one machine is never delivered to
another machine's port, **broadcast, multicast and unknown unicast included**, but is delivered to the bridge itself (the host, a
non-isolated port). The machines then talk **through the host**, which routes between them (in and out on the same bridge).

- **Stops**: everything in section 1 that is about the *other machines' frames*: A hears no peer's broadcast or multicast, there is
  no flooding to read, no ARP or RA or DHCP to forge toward a peer (A's frames never reach one), a machine's traffic to a peer is
  never visible to a third. It needs **A** (the pin) as well for the one thing left, a machine claiming another's MAC or address to
  the *host* (the card pair), because the host's FDB is still shared. **Measured** *(measured R13)*: with `security.port_isolation`
  set on both ends, a direct ping between the two failed outright (`Network is unreachable`, since the guest had no route but the
  default one through the gateway), and a peer's `arping` broadcast was no longer captured by the other isolated port, while
  traffic to the host's own (non-isolated) bridge port still worked in both directions — matching the row above exactly.
- **Gives the host a place to decide**: peer traffic crosses `wei-isolate`'s `forward` hook, so a **pair or port rule** is possible
  later (`web` may reach `db:5432` and nothing else; today every peer reaches every port). That is the only option that touches the
  lateral movement row, and it is the real prize of this option.
- **What it needs**: (1) forwarding between two machines of one bridge: `forward` rules that accept in=out=bridge for card pairs
  that the daemon knows (today they drop everything routed), the interface's forwarding on (`net.ipv4.conf.<bridge>.forwarding=1`
  is enough, the global `ip_forward` is not needed — **confirmed** *(measured R14)*: with the global sysctl held at 0 throughout,
  turning the per-bridge `forwarding` flag off broke a routed ping between two peers and turning it back on fixed it, with the
  global flag never touched; Incus's `ipv4.routing=true` sets the **global** switch and also
  makes the host a router for its other interfaces, which we do not want, so the helper would write the one sysctl, and its unit
  gets `ProtectKernelTunables=no` and `ReadWritePaths=/proc/sys/net/ipv4/conf`: a small widening of an already small unit); (2) the
  guests must not ARP for peers, since their ARP would never be answered: the agent sets the card's address as **`/32`** with an
  on-link route to the gateway and the default route through it. **Corrected** *(measured R15)*: a `/32` does not stop the
  **host** from sending an ICMP redirect — one was seen on the wire (`10.99.77.1 > B: ICMP redirect 10.99.77.3 to host
  10.99.77.3`) the first time the host routed B to C — but it does stop the **guest** from acting on one: with no on-link prefix
  broader than the peer's own `/32`, there is nothing for the guest to build a shortcut route onto, and B's route to C stayed via
  the gateway after the redirect arrived, even with the image's own `accept_redirects` left on. The black-hole risk the first
  draft worried about is not from the redirect being accepted (it measurably was not, on Debian 13); it would have to come from
  somewhere else. An agent that cannot (no capability `net-peers-routed/1`) leaves the
  machine with no route to its peers and says `update the agent`, as for `net-gateway/1`; (3) the daemon starts no machine on the
  bridge unless the helper's `check` says the isolation flags and rules are in place.
- **Cost**:
  - **Broadcast and multicast discovery between machines is gone**: mDNS/Avahi, LLMNR, SSDP, NetBIOS browsing, Samba browsing,
    Corosync/Pacemaker and VRRP multicast, anything that finds a peer by shouting. Names work (the hosts block), so the usual
    development use (app finds db by name) does not notice. Cluster managers that discover by multicast do.
  - **Layer 2 protocols between machines** (ARP-based failover, MetalLB layer 2, DHCP/PXE from one machine to another, bridging
    VMs of two machines) do not work. Layer 3 overlays (VXLAN, WireGuard, Flannel) do, over UDP.
  - **Performance**: peer traffic crosses the host's IP stack and the firewall (twice the veth hops, a route lookup and the
    `forward` chain) instead of being switched in the bridge. **Measured** *(measured R16)*, two containers on the podman
    target: `iperf3` over 5 s gave about 23.6 Gbit/s switched and about 22.6 Gbit/s routed, a 4% difference; `ping` gave an
    average of 0.117 ms switched against 0.119 to 0.205 ms routed, a few tens of microseconds as hedged. Smaller than "expect a
    cost" suggested, but this ran on one shared podman/WSL host with no other load controlled for, not a clean benchmark, and
    says nothing about real hardware, VMs, or a host under its ordinary load.
  - **Windows guests**: a `/32` card means the Windows firewall's "local subnet" scope no longer includes the peers (File and
    Printer Sharing, RDP and the like are scoped to it by default), so a peer's connection is refused until a rule names the
    peers' range. The Windows agent's route code was never run on a real Windows (egress.md); this is one more thing to check there.
  - **Containers and VMs**: the same for both (a port is a port). The agent change is Linux and Windows.
  - **Host kernels**: `BR_ISOLATED` is kernel 4.18 or later; present in the WSL 6.6 kernel; nothing from nftables beyond what
    transparent mode already needs.
  - It changes what "peers" **is**; the docs promise today that machines "reach each other directly".

### C. Make the shared segment a static switch (with A)

Without B, remove what the bridge still gives away: **unknown-unicast flooding** and learning. The helper, which owns the bridge, adds
for each card a static FDB entry (`bridge fdb add <MAC> dev <port> master static`) and sets the port's `flood off` and
`learning off`, or, simpler and with fewer netlink calls, sets the **ageing time of the bridge to the maximum**
(`IFLA_BR_AGEING_TIME`) so that, once a machine has spoken (its first ARP), its entry never expires, and relies on A so that no
other MAC can be learned. Broadcast and multicast still reach every port.

- **Stops**: A reading a flooded unicast frame; the hub-like behaviour after a restart.
- **Cost**: small, kernel 3.x netlink; breaks guests that **move** a MAC between ports (a VRRP master, a migrated VM) until the
  entry is replaced; a static entry per card kept in step with starts and stops. It does not need the guests to change.

### D. One network (one bridge or one link) per machine, routed

Every machine alone on its own link, the host routing between links: no shared L2 at all, and a host-side interface per machine
that `wei-isolate` can name (`iifname`), which is a better identity than a MAC. Done with a bridge per machine it is B with more
objects (an interface name, an address on the host, and a table entry per machine: up to 253 bridges per environment), so B is the
same result for less. Done with Incus's **`routed` NIC** (a veth to the host with static host routes and proxy ARP, no bridge; the
host side's forwarding is set by Incus), it removes our need for the sysctl and the L2 questions in one stroke, but it is **a rewrite of
the network side**: the gateway is per card and link-local (169.254.0.1 for a `routed` NIC), the bridge-keyed helper, the `cards`
set, the `10.99.<h>.1` gateway and the agent's route logic all change, and VMs need their gateway set by the guest. Worth a
look as the long-term shape if B proves out; **not proposed now.**

### E. Encrypt the peer links (WireGuard or similar between the guests)

An encrypted link per pair protects the **content** of a peer's traffic from a sniffer or a man in the middle, on any L2, even a
hostile one, and across hosts. It does not stop spoofing toward the host, floods or DoS, and it is the most expensive: keys
generated by the daemon and distributed through the agent, a WireGuard implementation in the guest (the agent is libc-free and
has no TUN driver on Windows, where `transparent` is already refused for the lack of Wintun; the kernel's WireGuard is Linux
only), an extra MTU and CPU cost on all peer traffic, and every program must be pointed at the tunnel's addresses. Programs that
need confidentiality between machines should use TLS, which the environment's certificate authority
([cert-manager-plugin](cert-manager-plugin.md), `wei certs`) already makes easy for peers' names. **Not proposed**; revisit if
peers on different hosts are ever a goal.

### Summary of the options

| | Spoof, poison, steal, DHCP/RA, flood the FDB | Read unknown-unicast flood | Read broadcast/multicast | Lateral movement | Breaks | Guest change | Kernel/host needs |
|---|---|---|---|---|---|---|---|
| Today | all possible | possible | possible | open | | | |
| **A** pin | **stopped** | possible | possible | open | nested virtualization, VRRP, extra addresses, IPv6 between peers | none | `ingress` hook (5.10), one more chain per machine, watch for interfaces |
| A + **C** | stopped | **stopped** | possible | open | the same, plus MAC moves | none | static FDB or ageing, netlink |
| A + **B** | stopped | **stopped** | **stopped** | **host-side rules possible** | multicast discovery, L2 protocols, Windows "local subnet" rules; slower | `/32` and an on-link route (Linux and Windows agents) | `BR_ISOLATED` (4.18), per-interface forwarding, `forward` rules, a sysctl write |
| D (routed NIC) | stopped | stopped | stopped | possible | as B | per-card gateway | a rewrite |
| E | content protected only | content | content | open | cross-hosts only | WireGuard in the guest | no Windows |

## 3. Recommendation

**Default: A with C (filtered peers).** It stops every *active* attack in section 1 (poisoning, port stealing, impersonating the
gateway or a peer to the host, DHCP and RA spoofing, MAC floods, storms) and the one passive way to read unicast (flooding), and
costs the machines almost nothing: the segment stays a switched Ethernet with broadcast and multicast, the agent and the guests
change nothing (no Windows work), speed is the bridge's. What is left is what a shared segment is: A hears broadcasts and
multicast, and can reach its peers' open ports.

**Opt-in: B (routed peers)**, `peer_network: routed`, for environments that want no layer 2 between machines at all, or that want
the host to enforce which machine reaches which port. It should become the default **only if** the spikes show the performance and
the Windows rules are acceptable and the owner agrees that multicast discovery between machines is not needed (question 2 below);
I do not recommend deciding that before S-C and a real Windows test.

**Opt-out: `peer_network: open`**, today's behaviour, named so (a spec field, the Vagrantfile's provider block `peer_network = :open`
and the launch form), for guests that need other MACs, addresses or IPv6 on the card (nested virtualization, VRRP, a router in the
environment). The daemon can forbid it (`egress.allow_open_peers`, default true; the same shape as `force_isolation`), and the
machine's chip in the web UI says "open peers" so that a person sees it. The level is **per environment**, not per
machine: the bridge is shared, and one `open` machine could poison and read all the others, so the first machine's level sets it and
a machine that asks for another is refused, naming `/egress/peer_network` and the machines that have the other level.

**Refuse what cannot be given, naming the field.** If the kernel lacks the ingress hook, `peers` with the default is refused ("this
host cannot filter the ports of the isolated network (missing: `nft ingress hook`); use `isolation: alone`, or
`peer_network: open` and accept that peers can spoof each other"). An agent without `net-peers-routed/1` under `routed` is refused
the same way. There is no silent downgrade: the default only weakens when a person says `open`.

**Existing machines** get it at their next start (the card gains `host_name`; a device change needs a restart, which the engine
already does for `isolation` changes). Nothing is released, so no migration path is kept:
the record in `user.wei.egress` gains `peer_network`, and an instance without it is read as `filtered` and re-planned.

## 4. Build plan

Each step is one change that ships and is tested alone.

**P0. Spikes on the podman target** (one day; under `flock -w 3000 build/heavy.lock` and a memory cap; the machines and bridges are
ours, nothing else is touched). Each ends with a journal entry and, where it overturns this design, a fix to this text. **Done
2026-12-28**; results in "Phase 0: what was measured" below, and folded into sections 1 and 2 above.
- **S-A, the attacks as a control**: scenario `isolate_peers_hostile_open` (section 5) against today's build: ARP poisoning of a peer
  and of the gateway, port stealing, MAC flood (count `bridge fdb show`), rogue DHCP and RA (debian/13 and ubuntu/24.04 images),
  unknown-unicast flood, impersonating a peer toward the gateway (the `cards` pair). Result: the table above with every cell
  measured. If a row does not reproduce, it is removed, not kept. **Done** by hand (not yet as the Starlark scenario; R1 to R9),
  except the `cards`-pair row (not measured, needs the real daemon) and the Ubuntu 24.04 half of S-D.
- **S-B, the ingress hook**: a chain at `ingress device "<host_name>"` (family `inet` and `netdev`) on a veth and on a tap (no KVM
  in the podman target: a tap made by hand), the WSL 6.6 kernel's support, whether a chain survives the device being deleted and made
  again with the same name, how long between the port appearing and the chain, with `host_name` pinned on the NIC. **Done** (R10
  to R12); changed the family the chain must use (`netdev`, not `inet` — `inet` never filters a tap on this kernel) and found
  that a deleted-and-recreated device does not get its chain back automatically.
- **S-C, port isolation and routing**: `security.port_isolation` on two containers, `/32` plus an on-link route in the guest,
  `forwarding=1` on the bridge only (global `ip_forward=0`), what the host's `forward` chain sees, ICMP redirects, iperf3 and
  ping latency, switched against routed. **Done** (R13 to R16); corrected the ICMP-redirect claim (the host still sends one; the
  `/32` stops the guest from using it, not the host from sending it).
- **S-D, the guests' DHCP**: what each image's DHCP client does with a lease from a peer next to the agent's static address
  (this decides how real the DHCP row is). **Debian 13 done** (R7): worse than hedged, the route is hijacked too, not only DNS.
  **Ubuntu 24.04 not done** (time).

**P1. Filtered peers, the default** (A). Files: `api/openapi.yaml` first (`egress.peer_network`: `filtered` (default), `routed`
(refused until P3), `open`; the machine's view says which), then `api/types.go` and `validate.go`, `npm run gen`;
`internal/machine/isolate.go` (`IsolatedDevice` with `host_name`; `EgressRecord.PeerNetwork`), `internal/isolate` (the `ports`
operation: `{bridge, ifname, mac, ip}` list, validated like the names now are: `^wp[0-9a-f]{10}$`, MAC, address inside the
environment's subnet; the table `inet wei_ports` made of it; the netlink watcher; `check` with ports; the feature probe for the
ingress hook; `testdata/nft-list-ports.json` from real nft output), `internal/engine/incusengine/isolate.go` (send the ports with the
cards before a start, `check` after it and stop on failure, forget a port when the machine goes), the fakes (`incustest` learns
`host_name` and the `security.*` NIC keys; `isolatetest` learns ports), `internal/vagrantfile` and `vagrantcli` mapping, the
launch form (a select under isolation `peers`, shown only when `open` is allowed), `docs/egress.md` (a section "What the machines can do to each other" in the user's words,
and the old sentence "They trust each other" removed), `egress.md` here (an "as built" note and the Security table row), the
web chip, `wei egress` output. The `up` of a machine on an environment that has one of another level is refused naming the field.

**P2. The static switch** (C): bridge ageing time and per-card static FDB entries in the same watcher, with a test that the
unknown-unicast flood of S-A is gone. Small; may merge into P1 if S-B shows the netlink code is shared.

**P3. Routed peers** (B), opt-in: the isolated flag on the card (`security.port_isolation=true`, refused naming the field if the
Incus server lacks the extension), `forward` rules for card pairs (in the `wei_isolate` table, and a pair or port allow list in the
data model, default every peer to every port, so nothing changes for the person), the sysctl write and the unit's two settings,
the agent's `/32` and on-link route (Linux: netlink; Windows: the route code and `netsh`, never run on a real Windows: written from
the documentation and marked unproven), capability `net-peers-routed/1`, docs, web. Then decide whether it becomes the default
(question 2).

**P4. Peer rules** (later, on top of P3): a person's or Vagrantfile's list "web -> db:5432" enforced in `forward`, with the same
approval and audit paths as egress rules. Out of scope here; listed because B is only worth its cost with it. **Designed in its own note, [peer-rules](peer-rules.md)** (2026-12-29; it waits for the owner, nothing built).

Not planned: D (routed NIC), E (encrypted links).

## 5. Tests

Fakes first (AGENTS.md: a bug found on a real Incus gets the fix, a fake and a failing test):

- **Contract, `make e2e-fake` and `go test`**: the spec field and its refusals (`routed` before P3, `open` when forbidden, a mixed
  environment, naming `/egress/peer_network`), the device the plan makes (`host_name` stable per instance, valid length,
  `security.port_isolation` only under `routed`), the record round trip and the default of an old record, `ports` validation (a
  fuzz test of the name, MAC and address; a port of another environment's subnet refused), the `isolatetest` fake produces the same
  JSON as the real script (the existing pattern), the daemon refuses a start when the helper's `check` lacks the port, stops a
  machine whose port has no chain after the start, and names the missing kernel feature. No fake can test L2; the fake says only
  that the right calls were made.
- **Podman scenarios (containers; real Incus, real bridge)**, each with a **control**: the same attack against `peer_network: open`
  must succeed, or the test proves nothing (the pattern of `isolate_hostile`, which runs the host attack with the rule removed).
  - `isolate_peers_hostile` (three machines, `a` hostile, `b` and `c` peers that exchange a TCP stream with a marker and use the
    gateway; raw sockets with Python's `AF_PACKET`, which the images have):
    1. **Sniffing**: `a` captures promiscuously for the length of an exchange between `b` and `c`; the marker is not in the capture
       (also after `bridge fdb flush` and a one-way UDP stream to a silent `c`: the flooded frames do not reach `a`).
    2. **ARP poisoning**: `a` sends gratuitous and forged replies for `c`'s address and the gateway's; `b`'s neighbour entries still
       hold the right MACs, `b` still reaches `c` and the gateway; a stream from `b` to `c` is still unseen by `a`.
    3. **Port stealing**: `a` sets `c`'s MAC on its card and talks; `c` still receives its stream; `bridge fdb` shows `c`'s MAC on
       `c`'s port.
    4. **Identity**: `a` takes `b`'s MAC and address and connects out through the gateway: reset, and the daemon's counters for `b`
       did not move (the scenario asks `wei egress` for them).
    5. **FDB flood**: `a` sends 20,000 frames with random source MACs; the bridge has no more than the cards' entries.
    6. **DHCP and RA**: `a` runs a DHCP server and sends RAs; `b`'s routes, address and resolver are unchanged.
    7. **Storm**: `a` broadcasts at line rate; `b` and `c` still exchange their stream above a floor, and the host's
       counters show the rate limit dropped most.
    8. The peers still reach each other by name, the host attack of `isolate_hostile` is still stopped, and `a` can still reach
       `b`'s open port (the stated exposure: asserted, so it is written down).
  - `isolate_peers_hostile_open`: the controls of 1 to 6 must **succeed** (they are the proof of the exposure; S-A).
  - `isolate_peers_ports` (P1): the port chain follows the machine through stop, start, destroy and recreate, restart of
    `wei-isolate` (`systemctl restart`), a restart of `weid`; the daemon stops a machine whose chain was removed, and a
    kernel without the hook (the helper's feature probe faked through its seam) refuses naming it.
  - `isolate_peers_routed` (P3): `a` hears none of `b`'s broadcast or multicast; `a`'s ARP for `b` is not answered; `b` reaches
    `c` by name through the host (the `forward` counter moves); a pair rule that denies `a` to `b:5432` works; iperf3 recorded.
- **VMs** need `--target host` in a WSL distribution made from our image (AGENTS.md; ask first), or the dev distribution when the
  owner has approved it: the same scenarios with `kvm`, for the tap path (S-B) and for a Windows guest (where the ARP and the
  routed rules are checked, which no test has ever done).
- **Unit**: the script's shape (`TestScriptHasThe...` style, golden nft JSON from the real `nft -j list`), the agent's `/32` route
  (Linux, Windows with the existing fakes), the chip and the form (`web/e2e`, a11y).

## 6. Open questions for the owner

1. **Default level.** Filtered (A+C) now, routed only as an opt-in, to be revisited with the spike's numbers? Recommendation: yes.
2. **Is multicast and broadcast discovery between the machines of an environment something users need** (mDNS, cluster managers
   that find each other by shouting, VRRP)? If not, routed (B) can become the default after P3, which also gives pair rules.
   Recommendation: ask the first users; keep filtered as the default until then.
3. **Is `open` allowed by default?** (Nested virtualization, VRRP, an in-environment router need it.) Recommendation: allowed,
   with `egress.allow_open_peers: false` for a team that wants it off, and shown as a chip.
4. **One level per environment** (the bridge is shared), refusing a mix? Recommendation: yes.
5. **Pair and port rules between peers** (P4): worth building after routed peers, with the approval flow of egress (a person
   decides, never a guest or a token)? Recommendation: yes, but a separate design. The design is written: [peer-rules](peer-rules.md).
6. **The privileged unit grows**: `wei-isolate` would watch interfaces (netlink) and, with routed peers, write one sysctl. Fine, or
   split the watcher into a second unit? Recommendation: one unit, still `CAP_NET_ADMIN` only, with the widening limited to the
   one `/proc/sys/net/ipv4/conf` path, and the unit's own tests of what it refuses.
7. **A machine's first milliseconds** (the window before its chain exists, closed by the post-start check) are acceptable?
   Recommendation: yes; a hostile image can do nothing in that window that the stop does not undo; pinning the NIC is the only
   alternative, and Incus gives no hook between the port and the guest.

### New, from P0 (2026-12-28)

8. **`peer_network: open`'s warning text.** P0 measured that a rogue DHCP server on a peer wins the **default route**, not only
   DNS (R7: the lease's unmetered route beat the agent's metric-1 one on Debian 13's `isc-dhcp-client`). Under the recommended
   default (filtered, A+C) this is already closed — option A drops a machine's own DHCP traffic outright — but a team that opts
   into `peer_network: open` (question 3) has no pin at all, so an open peer can redirect **all** of another's traffic, not just
   its lookups, which is a stronger claim than section 3's "open" paragraph makes today. Should the chip, the CLI output and
   `docs/egress.md` say so explicitly for `open`? Recommendation: yes; add a sentence to the `open` warning text ("a peer can
   also redirect your network traffic, not only your DNS, by running its own DHCP or router advertisements") rather than let the
   existing wording undersell it.

## The owner's answers (2026-12-27)

"I'd follow the recommendation": all seven questions of section 6 as recommended (filtered by default, routed opt-in until the
spikes and a Windows test, `open` allowed unless `egress.allow_open_peers: false`, one level per environment, peer rules later as a
separate design, one privileged unit, the first milliseconds accepted). The overall default stays `isolation: none`; isolating every
machine by default is not decided (`egress.force_isolation` covers a team that wants it). Order: P0 (the spikes) and P1 after
Gossip G1, since both need the podman harness.

## Phase 0: what was measured (2026-12-28)

**Method.** A separate test environment (`INCUS_TEST_CONTAINER=wei-test-peerspike test/incus/run.sh`: rootless podman, Incus
7.7, unprivileged containers, one WSL2 kernel 6.6.87.2, no KVM — so no VM was ever actually booted; a tap made by hand stood in
for one, per S-B), removed afterwards with `--down`, plus the one anonymous podman volume that run's own container made
(matched by its creation time against the list taken before the run started). Three containers on an isolated bridge made by
hand (`peerspike-a/b/c`, Debian 13 images, `ipv4.dhcp=false` etc. as `IsolatedBridgeConfig` sets it) stood in for peers; their
cards were given fixed MACs and `host_name`s and configured by hand the way the agent would (an address, a default route at
metric 1 through the gateway, later `/32` plus an on-link route for the routed-peers spike). Tools were the image's own
(`tcpdump`, `python3-scapy`, `iperf3`, `arping`, `nc`, `dnsmasq`) plus two short scripts kept outside the repository: one that
writes raw Ethernet frames to a tap's file descriptor (stands in for a VM's guest sending a frame) and one that forges ARP and
RA packets over `AF_PACKET`. Nothing in the product was changed; nothing beyond objects named `peerspike-*` inside that one
container was touched, and all of it (including the container and the one volume) was removed at the end.

| # | Spike | What was measured | Result |
|---|---|---|---|
| R1 | S-A | Promiscuous capture of a B-to-C TCP stream, from A | 0 of a marker frame seen; a Linux bridge's unicast delivery held. |
| R2 | S-A | FDB entry removed by hand (`bridge/flush` sysfs file; stands in for 300 s ageing, not itself timed) then a one-way UDP datagram from B to a silent C | The unknown-unicast flood reached A (promiscuous capture caught it); once C answered once, a repeat of the same datagram was not seen by A again. |
| R3 | S-A | 20,000, then 5,000, forged source MACs from A in under 0.2 s; `ip link set <br> type bridge fdb_max_learned 50` (and `100`) applied first | The bridge learned every one (20,003 and 5,002 FDB entries after); the `fdb_max_learned` attribute is accepted by `ip link set` with no error but has **no effect** on this kernel (`bridge -d link show` reports no such attribute at all) and did not cap the flood. B and C's own traffic was still not visible to A once the flood had passed. |
| R4 | S-A | A sets C's MAC on its own card and sends | `bridge fdb show` moved C's entry to A's port at once; a ping to C's address got no reply while A held it. |
| R5 | S-A | A gratuitous ARP **reply** (opcode 2, unsolicited) for an address B already had a neighbour entry for, against a forged ARP **request** (opcode 1, "who-has B tell &lt;address&gt;") for the same | The reply alone did not change B's entry (`arp_accept=0`, Debian 13's default); the request did, overwriting it with A's MAC. |
| R6 | S-A | Following R5's request-based method, B's entry for the gateway's address pointed at A; B then pinged that address | A's capture caught the ping that was meant for the gateway. |
| R7 | S-A, S-D | `dnsmasq` on A (router and DNS both set to itself) against a Debian 13 peer's unmodified `isc-dhcp-client`, then the agent's own static address and a default route at metric 1 added on top | The rogue lease was taken outright (no competing server); the DHCP route (no explicit metric, effectively 0) beat the agent's metric-1 route in `ip route get`, and DNS stayed pointed at A. Ubuntu 24.04 (`systemd-networkd`'s client) not measured (time). |
| R8 | S-A | A forged IPv6 RA (default router, a bogus `/64`, an RDNSS option) sent to B with `accept_ra=2` | B SLAAC'd an address in A's prefix and installed an IPv6 default route via A (`ip -6 route show`, metric 1024). The RDNSS/DNS half was not confirmed: this ad hoc setup had no `systemd-networkd` managing the interface to consume it. |
| R9 | S-A | A promiscuous while B `arping`s the gateway | A's capture caught B's broadcast ARP. |
| R10 | S-B | An ingress chain (`ether saddr != <mac> counter drop`, then an unconditional counter alone) in both the `inet` and `netdev` families, on a container's veth and on a tap made by hand, at ingress priorities -500, 0, 100 and `filter` | On the veth, `inet` filtered correctly (blocked a MAC-spoofed ping; same mechanism as R4's control). On the tap, `inet` **never fired at all** at any priority tried (0 of 3 injected frames counted, every time); `netdev` fired reliably on the same tap (3 of 3, every time). |
| R11 | S-B | Netlink-watched port creation to chain-installed, and chain-installed to the guest's first real frame, over four container starts | Port seen 40–75 ms after `incus start` returned; chain installed 4.7–6.5 ms after that; the guest's first frame arrived roughly 150–200 ms after the port appeared. VM/tap timing (a real guest's first frame) not measured — no KVM in this target. |
| R12 | S-B | A tap's ingress chain through `down`/`up`, `nomaster`/`master`, a rename, then the device's deletion and a same-named device made again | Survived the first three; the table was left behind empty after deletion, and a new device of the same name did not get the chain back automatically. |
| R13 | S-C | `security.port_isolation=true` on both ends of a pair, then a direct ping, an `arping` broadcast, and a ping to the host's own (non-isolated) bridge port | The direct ping failed (`Network is unreachable`); the broadcast was not seen by the other isolated port; the host port still answered both ways. |
| R14 | S-C | Global `net.ipv4.ip_forward` held at 0 throughout; the per-bridge `net.ipv4.conf.<br>.forwarding` flag toggled 1 → 0 → 1 with a routed ping repeated at each step | The ping failed exactly when the per-bridge flag was 0 and worked exactly when it was 1; the global flag was never touched and stayed 0 the whole time. |
| R15 | S-C | `/32` addresses with an on-link route to the gateway on both ends, a routed ping between them, `tcpdump` on the sender | The **host** sent an ICMP redirect on the first packet regardless; the **guest**'s route table was unchanged by it (still via the gateway), because there was no on-link prefix broader than the peer's own `/32` for a shortcut route to attach to. |
| R16 | S-C | `iperf3` (5 s) and `ping` (20 packets) between the same two containers, switched (port isolation off) then routed (on, with R13's setup) | Switched: ≈23.6 Gbit/s, 0.117 ms average. Routed: ≈22.6 Gbit/s (≈4% lower), 0.119–0.205 ms average. One shared podman/WSL host, not a controlled benchmark; says nothing about real hardware, a host under load, or VMs. |

**Not measured in P0** (time, or needs more than the podman target gives): the `cards`-pair impersonation-toward-the-host row
(needs the real daemon's transparent or proxy way out running, not just the mechanism read from the code); a dedicated
broadcast-storm or conntrack-exhaustion run with the host's own rate-limit counters; the natural 300 s FDB ageing timed rather
than forced with `flush`; Ubuntu 24.04's DHCP client (R7's Ubuntu half); a real VM's first-frame timing for R11 (no KVM in this
target); a listener-plus-connect proof of the "reaching peers' services" row (it is not in doubt, but was not run as its own
test). Everything else P0 named was measured; the attack-table rows and sections 2A/2B above carry the results and the two
corrections (R10's chain family, R15's redirect wording) inline, each marked `(measured Rn)`.

## As built: P1 (2026-12-28)

**What exists.** `isolation: peers` has a level, `peer_network`: `filtered` (the default), `open`, and `routed` (refused, naming
`/egress/peer_network`, until P3). The overall default stays `isolation: none`.

- **The filter** (option A with the P0 correction). `wei-isolate` keeps a second table, `wei_ports` (family `netdev`), one chain per port
  named after the interface, hooked at ingress of that interface at priority -500 (`internal/isolate/ports.go`: `PortsScript`; the rules
  are listed there in order, and `EnforcedPorts` reads `nft -j list table netdev wei_ports` back and compares the chain set and the exact
  rules). Per port: drop a frame whose source MAC is not the card's; drop what is not ARP or IPv4; drop ARP whose sender MAC is not the card's
  or whose sender IP is not `0.0.0.0` or the card's address; **then the broadcast and multicast limit** (1000 a second over, burst 2000);
  accept a DHCP client's DISCOVER-shaped frame (`0.0.0.0` port 68 to port 67); drop IP from any address but the card's; drop UDP from port
  67. The limit comes before the DHCP accept so a flood can't be dressed as DHCP. All of it is in a table and a chain of our own; no
  interface, table or rule that Incus or anyone else made is read or touched.
- **The port's name.** The card of a filtered machine gets the NIC key `host_name` = `wp` plus ten hex digits of
  `sha256("wei-port\x00" + instance)` (`machine.HostPort`; 12 characters, under the kernel's 15), so the daemon can hand the program the
  port's name before the machine exists and the program can install the chain at once. The key is only set for `filtered`; an `open` card is the card it was.
- **When the chain is made.** The program follows the host's links by netlink (`internal/isolate/watch_linux.go`, with a 2-second
  tick as a belt), and makes a chain for each listed port whose interface exists. R12 (a chain does not survive its device, and a new device
  of the same name does not get it back) is handled by remembering each port's interface index: a different index means a new device, and the
  chain is made again. The ten-second heal also forces a look. A chain for an interface that is gone is removed with it (the table is
  rewritten as a whole, as `wei_isolate` is).
- **The daemon's side.** Before it starts a filtered machine the daemon sends the program the list of the environment's ports (from its
  own records and plans; nothing from a guest), refuses the start if the program or kernel can't (naming the part: `nf_tables_netdev` or
  `nft_limit`, in `Features.PortsMissing`, a list apart from `Missing` so a machine on `open` or `alone` is not refused for a transparent-way-out
  part), and **after** the start asks `checkport`, which waits up to five seconds for the interface (R11: it appears 40 to 75 ms after the
  start returns) and for its chain. If it is not held, the machine is stopped (forced) and the error says so. After a destroy it sends the list again, so
  the port goes. Two machines starting together can't send lists that lack each other: the list is made and sent under one lock.
- **One level per environment**, twice: the spec is refused with a pointer at the first machine that differs, and a start is refused
  when another running (or frozen, or starting) machine of the environment has a different recorded level (`halt` them all, then `up`).
- **Switches.** `egress.allow_open_peers: false` refuses `open` naming `egress.allow_open_peers` (code `egress_off`); `settings` carries
  it as `allow_open_peers` so the UI can switch the choice off with its reason.
- **Existing environments.** A record without `peer_network` reads as `filtered` (`EgressRecord.PeerNetworkOf`), and the spec hash always
  includes the level, so machines made before are reported as outdated and are made again at their next `up` (they gain the
  `host_name`; the restart that comes with it is the one that comes with any change of isolation). A halted old machine that is started by anything
  other than `up` is refused, with a message that says to run `up`. A running one stays unfiltered until then. There is no migration code;
  nothing was released.
- **Not built.** P2 (static switch: `ageing_time` 0 and the FDB entries made by the program; R2's flood and R3's FDB growth stay), P3 (routed), rules
  between peers, a total frames-a-second ceiling (the limit is on broadcast and multicast only; a flood of unicast to one peer is a flood
  to that peer), the agent's route-metric fix for DHCP route hijacking (only relevant under `open`, said in the warning), IPv6 between peers.
- **The warning of `open`** names traffic redirection as well as DNS and the gateway, as the pending recommendation of question 8 says (yes,
  it names it): in `api/openapi.yaml` (`EgressSpec.peer_network`), `docs/egress.md`, the launch dialog and `wei egress status`.

**Evidence.** Unit: `internal/isolate` (the rules' text, `EnforcedPorts` against **nft 1.1.3's own JSON of the same script**
(`testdata/nft-list-ports.json`, made on the podman target's image and compared with what the fake lists: the real output carries a `dev` key
per chain, nft 1.0.9's does not, and the fake now says it), netlink-driven reconcile with a recreated device, restart, heal, remove, refusals);
`internal/engine/incusengine` (the card has the name only when filtered, ports sent before and verified after, a failed verify stops the machine,
a missing kernel part refuses naming it, one level while running, an old record is read as filtered and made again, a destroy sends the list; the
fake Incus now refuses two running cards with one `host_name`, as Incus's "file exists" does, and a name that is not an interface name); `api`
(validation); `internal/vagrantcli` and `internal/vagrantfile` (`peer_network`); the web (launch dialog, chip, mock). End to end on the podman
target (a real Incus, containers): `isolate_peers_hostile` (filtered: IP spoof, MAC spoof, both, an ARP request for a peer and for the gateway,
DHCP server replies to one and to all, an RA, a broadcast flood of 6000 frames; the peers reach each other by address, by name and through the
zone's names; the chain follows halt, up, a program restart, a deleted table, a refused start with the program away, a destroy),
`isolate_peers_hostile_open` (the control: every one of the same attacks reaches the victim, so the first scenario proves something),
`isolate_validation` (the `peer_network` refusals), and the existing `isolate_peers`, `isolate_hostile`, `isolate_alone`,
`egress_transparent_*`, `egress_resolver_zone` and `egress_resolver_system` unchanged. The resolver on `127.0.0.57` is loopback inside the
guest; no host-side port pin can reach it, and `egress_resolver_zone` shows it.

**Proposed decisions** (for the owner; each is the least that does the job, and can be changed):

1. **The numbers**: 1000 broadcast and multicast frames a second, burst 2000, per port. Chosen so that ordinary traffic (ARP, mDNS, DHCP, a
   service announcing itself) is far under; a flood of 6000 frames sent in a fraction of a second has the burst and little more let through (the scenario's bound is under 3500 of
   6000 reaching the victim's port, and over 5500 on `open`). No total ceiling: a flood of unicast is the flooder's own link.
2. **DHCP discover from `0.0.0.0` is allowed**, the one frame with that source, because the machine's own DHCP client (and a Windows or
   Ubuntu one) sends it before it has an address; a machine that is given its address by the agent never sends it, but a guest image that
   runs its own client must not break. The cost is a way to talk to a peer's port 67 from `0.0.0.0`, which is the same as from its own address.
3. **Chain name = interface name**, and the verification trusts that convention where nft 1.0 lists no device (1.1 does, and the check requires
   it to match).
4. **`checkport` waits five seconds** for the interface; the start is unwound after, not before (the owner accepted the first milliseconds).
5. **The level is always in the spec hash** for `peers`, even for the default, so old environments are found by the same mechanism as any
   other change.
6. **A mixed environment is refused at the start** against running machines only. Stopped ones are not looked at; they are made again at their own `up`.
7. **`PortsMissing` apart from `Missing`**, so asking for filtered peers names a kernel lack and leaves `open` and `alone` working.
8. **Open question 8** (the warning of `open` names traffic redirection): written as the recommendation says; the owner's answer is still
   pending.

**What was found, not predicted.**

- The real nft (1.1.3 on the podman image) lists the device of an ingress chain (`"dev"`); 1.0.9 does not. The golden file is from the real image.
- Incus's own image cache raced when three new machines of a never-used image were created at once on a fresh environment (`mkdir
  /var/cache/incus/...: file exists`); not ours, and gone on a second run. Noted so nobody chases it.
- `pkill -f` and `pgrep -f` by a string inside the script's own command line match the script's shell (exit 143); the scenario helpers use the `[x]` form.
- Nothing needed the sysctl widening or a change of the `wei-isolate` unit: it already has `AF_NETLINK` and `CAP_NET_ADMIN`.

**Not proven.**

- **Virtual machines.** No KVM here. The choice of the `netdev` family comes from R10 (a hand-made tap), and a unit test says the table is
  `netdev` and the hook is ingress; no VM tap has had this chain on it. A VM's `host_name` and Incus's own tap name are the same Incus code
  path as a container's veth, but it is not run.
- Ubuntu 24.04's DHCP client against the DISCOVER allowance; Windows machines on filtered peers; arm64.
- A real netlink subscription is exercised by the podman scenario (a halt/up and a deleted table), but not on a host with many interfaces
  coming and going; the heal tick covers a missed event.
- The helper's `ports` op on a kernel with `nft_limit` but a different `limit` syntax (older nft): `PortProbes` makes the program say so.


## The owner's answers on P0 and P1 (2026-12-28)

"I'd follow the recommendations for peers isolation": question 8 yes (the `open` warning names traffic redirection, as built); P1's proposed
decisions 1 to 7 accepted as built; P0's five corrections accepted (the `netdev` family for every port, DHCP as route hijacking, the ICMP redirect
correction, `fdb_max_learned` dropped, ARP poisoning by forged requests).

## As built: P2 (2026-12-29)

**What exists.** On a `filtered` network the bridge is a static switch: the unknown-unicast flood of spike S-A (R2) is gone. `wei-isolate`
does it in the same watcher and the same reconcile as the port chains (`internal/isolate/portsrv.go`, `reconcileSwitchLocked`), through a seam,
`isolate.Switch` (`switch.go`), whose real side is netlink (`switch_linux.go`, `NetlinkSwitch`). For each port whose interface exists **and is on
its bridge**:

- a **static, sticky FDB entry** for the card's MAC on that port (`bridge fdb replace <mac> dev <port> master static sticky`);
- the port's **unicast flooding off** (`bridge link set dev <port> flood off`);
- the bridge's **ageing time** set to 100,000,000 hundredths of a second (1,000,000 s), once for the bridge (`isolate.StaticAgeing`).

Nothing else on the bridge is touched: not its other ports, not other entries, not learning (left on), not multicast or broadcast flooding. The
helper acts only for the bridges it was told of (`ValidBridge`, added by the daemon) and ports it was told of (`ValidPort`), and refuses an
interface of that name that is not a bridge. No API, spec, daemon or agent change: the daemon already sends the ports with their MACs and asks
`checkport`, and `checkport` now also waits for the entry (the interface appears a moment before Incus puts it on its bridge), so a machine
whose entry is not held is stopped as one whose chain is not. The entries come back like the chains: a new device of the same name (another
index) is pinned again, the ten-second heal asks the kernel (`Pinned`) and makes it again, a restart of `wei-isolate` pins the ports that exist.
A port that leaves the list while its interface is still there is given back (`Unpin`). `open` networks are not touched (no ports are sent).

**What the measurements changed** (all on this kernel, 6.6.87.2, in a private user+network namespace and then on the podman target):

- **The design said "ageing time to the maximum", and P1 wrote "ageing_time 0". Zero is the opposite**: with `ageing_time 0` a learned entry
  is gone at once (a ping from a peer left no entry, and so every unicast frame floods). The kernel takes values up to at least 2,000,000,000
  (4,294,967,295 is stored as ...294); the program uses 1,000,000 s, the limit older kernels document, so that it is taken everywhere.
- **A static entry alone moves**: a frame with that source MAC from another port takes a *static* entry to that port (seen: `02:..:0c dev wpa
  static`). The `sticky` flag stops it; the test proves both (the control without `sticky` moves, the pinned one does not). The pin chain
  already stops a machine sending another's MAC, so this is a second wall, not the first.
- **Ageing and a static entry do not remove the flood to a *stopped* peer**: a peer that is stopped has no port, so no entry (the kernel
  removes an interface's entries with it), and a frame for its MAC is a frame for an unknown MAC again; the others still send to it from their
  neighbour tables. Only the port flag (`flood off`) stops that, and so it is part of P2 though the plan named only the entry and the ageing time.
  Learning stays on, so a machine whose entry is not there yet (the moment before the program has made it) is still reachable: its first frame
  teaches the bridge.
- **A link query does not carry the port's flood flag** (`LinkByName`'s `Protinfo` is only filled from the bridge family's dump): the program
  reads it with a `RTM_GETLINK` dump of family `AF_BRIDGE`, as `bridge link show` does.
- **A delete of an FDB entry is refused (EPERM) to a program whose CAP_NET_ADMIN is that of a user namespace** (the podman test environment, and
  the unit test's namespace); an add or replace is not. So `Unpin` does not delete: it replaces the entry with an ordinary learned one and turns the
  flood back on. The kernel deletes the entries of a deleted interface itself, which is the case that matters.

**Evidence.**

- `internal/isolate/switch_linux_test.go` (`TestNetlinkSwitchOnTheKernel`): the real `NetlinkSwitch` against the kernel's bridge, in a network
  namespace of its own (the test starts itself again under `unshare -rn`: no privilege, nothing of the host touched; skipped where that is not
  allowed). A frame for an unknown MAC is **heard** on a port before it is pinned (the control) and **not heard** after; another port still
  gets the flood; the entry does not move when another port sends its MAC (with the control that an entry without `sticky` does move); a lost
  entry and a port that floods again read as not pinned; pin is idempotent; unpin gives the port back; a bridge that is a dummy and a group MAC
  are refused; the bridge's MTU and queue length are unchanged.
- `internal/isolate/switch_test.go` (the server against `isolatetest.Switch`, a fake that remembers what it was told and can lose an entry
  as the kernel does): the entry and the ageing time after the interface and the list; a port that is not on its bridge yet is waited for by
  `checkport` and one that never is is not held; a lost entry is noticed by the check and made again by the heal; a device made again is pinned
  again; an event that changes nothing makes no call; a changed MAC; a port that leaves the list; refused requests never reach the switch; without
  a switch the chains are as before. `ValidatePorts` refuses a group MAC.
- Podman target (real Incus, containers): the new scenario `isolate_peers_switch`: each card has a static, sticky entry on its own port and the
  port has `flood off`, the bridge has `ageing_time 100000000`; after a flush of the bridge's learned entries a frame from `b` to `c` reaches `c`
  and not a promiscuous `a`; with `c` stopped (no entry), a frame to its MAC is **not** heard by `a`; **the control**: with `bridge link set dev
  <a's port> flood on` the same frame **is** heard by `a`; the program makes the flag, a demoted entry and the ageing time again within the heal;
  `c` started again has its entry on its new device; a restart of `wei-isolate` leaves them; 3,000 frames from random MACs make no entries.
  `isolate_peers_hostile_open` (the control for the whole design) now also says an open network has no static entries, the bridge's usual ageing
  time and no port with its flooding off.
  Run with `isolate_*` (the other isolate scenarios unchanged): see TODO.md for the numbers.
- A trap in the scenario, so nobody repeats it: the listener's log was first emptied with `rm`, but the listener kept the deleted file open, so the
  "heard nothing" checks were vacuous and only the control (which failed) showed it. The log is emptied with `: >` now.

**PROPOSED decisions** (the design left room; each is the least that does the job):

1. **`flood off` is part of P2**, not only the entry and the ageing time (above: a stopped peer's MAC). It is the one change beyond the plan's text.
2. **`sticky`** on the entry (a static entry alone is moved by a frame from another port).
3. **Ageing 1,000,000 s** (not the largest the kernel takes), set when the first port of the bridge is pinned and **left** when the ports go (the
   bridge is the environment's and goes with its last machine; an `open` machine cannot join a `filtered` environment, so a bridge never changes level).
4. **Learning stays on.** `learning off` was in the design's first sentence of option C; with the pin chain only a card's own MAC can appear, and
   leaving learning on means a machine is reachable in the moment before its entry is made, and after another tool removed it, instead of silent.
5. **A failure to pin is an error of the port** (the machine is stopped, as for the chain), not a warning: the switch is part of what "filtered" means.
   `ErrNotOnBridge` is not an error, it is a wait.
6. **`Unpin` demotes, it does not delete** (above).
7. **A group MAC is refused by `ValidatePorts`** (an entry for it would be an entry for every machine).

**Not proven.**

- **Virtual machines.** The tap of a VM is a bridge port like a veth's, and the netlink calls are the same, but no VM has run (no KVM here); the
  static entry and `flood off` on a tap were never made.
- **A real host with a kernel older than 6.6**, or a bridge with VLAN filtering on (Incus's bridges have none): the entry is made with the
  bridge's default VLAN, which is what the kernel does for `bridge fdb` without `vlan`. Another kernel's setting of `ageing_time` (a maximum below
  1,000,000 s) is refused by it and would be an error of the port, naming the bridge.
- **The natural ageing of 300 s** is still not timed (it no longer matters for a card: its entry does not age).
- **A machine that moves its MAC on purpose** (a VRRP master, a migrated VM) is stopped by the pin chain already; the static entry changes nothing there.
- **A running machine whose entry another tool removed** (the seconds before the heal): with its port's flood off and no entry, a frame for
  its MAC is not delivered to it; the next frame it sends teaches the bridge (learning is on), or the heal makes the entry. A peer can be unreachable
  for up to ten seconds, never readable. Not made to happen in a scenario except by `bridge fdb replace ... dynamic`, which the heal repairs.

## As built: P3 (2026-12-29)

**What exists.** `peer_network: routed` is accepted, opt-in (the default is still `filtered`). Routed peers are filtered peers with the segment taken away:
everything P1 and P2 do (the card's `host_name`, the `wei_ports` pin chain, the static switch) applies to level `routed` as well, and on top of it:

- **The card** has `security.port_isolation: "true"` (`machine.IsolatedDevice`), so Incus sets the kernel's per-port `isolated` flag. No other `security.*` key (the
  bridge-family ones need `nft` tables that the WSL kernel lacks). The daemon refuses the start of a machine whose record says routed and whose card lacks the key.
- **Incus**: the server must have the API extension `instance_nic_bridged_port_isolation` (`incus.ServerInfo.Extensions`, `HasExtension`). Without it the spec is refused
  naming `/machines/N/egress/peer_network` with code `egress_off`, and a start is refused naming the field. The fake Incus knows the key, validates it as a boolean, and
  refuses it when told it lacks the extension (`LackExtension`).
- **The host** (`wei-isolate`, `internal/isolate/routed*.go`, `forwarding.go`): the new op `routed` takes `Routed{Only, Allow []PeerRule}` (or nothing: take it away). For
  a bridge that has it the program writes into the table `wei_isolate`: a set `peers_<bridge>` of the machines' addresses (from the ports the daemon sent, kept up to
  date as they change), and in the `forward` chain, after the two drops that already stop the host routing between a bridge and anything else, the rule
  `iifname B oifname B ip saddr @peers ip daddr @peers counter accept` (the default: every peer to every port) and then `iifname B oifname B counter drop`. With `Only` set
  there is no set: `ct state established,related accept`, one rule per `PeerRule{From, To, Proto, Port}`, then the drop. It then turns on the one kernel setting,
  `net.ipv4.conf.<bridge>.forwarding`, through `Forwarding` (`ProcForwarding` writes `/proc/sys/net/ipv4/conf/<bridge>/forwarding`; the name is checked by `ValidBridge`
  again, the file is opened write-only and never created, `all` and `default` can't be named). **The rules are in before the switch is on, and the switch is off before the rules go.**
  The setting is **per interface**: the host's global `net.ipv4.ip_forward` and `conf/all`, `conf/default` are never written (the scenario compares all three before and after).
- **Incus writes that setting to 0** whenever it sets the network up (`ipv4.routing: false`), so the program re-asserts it: at `check` (the daemon's look before a start), in the
  ten-second heal, on link events, and at start from the persisted state. `Features` gets `RoutedMissing` (the nft set probe, and a probe that the unit can write the setting);
  `PeerRoutedUnavailable` reaches the daemon's spec validation (`api.EgressOptions.PeerRoutedUnavailable`), `wei egress` (the helper message) and the start.
- **`checkport`** also asks the kernel (`Switch.Isolated`, `IFLA_BRPORT_ISOLATED`) that the port is isolated, for a routed bridge. The program **verifies** the flag, it never sets
  it (Incus's; the daemon stops a machine whose port is not isolated, as it stops one whose chain is not held).
- **The agent** (`net-peers-routed/1`): `InterfaceConfig.PeerRoute{Network, Via}`. The daemon sends the machine a `/32` address (not `/24`) and the route: an **on-link** `/32` route to
  the host's address on the network, and the peers' `/24` via the host. With the transparent way out the default route is also via the host; the agent accepts a gateway equal to
  `PeerRoute.Via`. The agent checks them (static mode, IPv4, network `/8` to `/30` masked, `Via` inside it and not the machine's own, no address whose own subnet contains `Via`) and
  makes only the routes it recorded, removing them in reverse order (`internal/agent/guest/route*.go`, Linux netlink with scope link for the on-link route; Windows
  `CreateIpForwardEntry2` with next hop `0.0.0.0` for on-link). An agent without the capability is not sent the route: it keeps the `/24`, the machine can't reach its
  peers, and the step says to update it.
- **Web**: the launch dialog's peers' network has a third radio, Routed, with a note of what it costs (`ROUTED_PEERS_NOTE`), not the default and never preselected; the chip says
  "Isolated, with routed peers"; the network page says the host routes between them. The Vagrantfile loader and `wei egress status` say `routed`. Docs: `egress.md` (a section
  "Routed peers", with the costs), `windows.md`, `vagrant-compat.md`, `concepts.md`, `configuration.md`.

**Findings.**

- **The unit needs three settings, not two.** The design said `ProtectKernelTunables=no` and `ReadWritePaths`. The unit also has `ProcSubset=pid`, which hides `/proc/sys` altogether, so
  the write fails with `ENOENT`-like errors whatever else is set. Measured with `systemd-run --user` (user namespace): `ProcSubset=pid` hides `/proc/sys`; `ProcSubset=all` with
  `ProtectKernelTunables=yes` and `ReadWritePaths=/proc/sys/net/ipv4/conf` makes exactly `/proc/sys/net/ipv4/conf` a read-write submount, the rest of `/proc/sys` stays read-only.
  So the shipped unit has `ProtectKernelTunables=yes` (the unit did not set it before: the default is off, and it was `ProcSubset=pid` that kept `/proc/sys` out of sight; with `yes` the rest of `/proc/sys`
  is read-only, which is the point), `ReadWritePaths=/proc/sys/net/ipv4/conf`, and `ProcSubset=pid` removed. **Proved on the podman target** with the real `.deb` unit under systemd (the scenario writes the setting through the program and watches it come back).
  This widens the unit: it can now write any interface's forwarding, `accept_redirects`, `rp_filter` and the rest of that folder. The program writes only the one file named by a valid isolated
  bridge. `packaging/deb/verify.sh` now checks these three lines.
- **`serveConn` read at most 4096 bytes of a request.** A `ports` request with more than about 35 machines was cut and answered "not a line of JSON". Latent since P1 (a
  bridge holds up to 253). The limit is 1 MiB (`maxRequest`); a test sends a full bridge.
- **nft 1.0.9 lists sets before chains, 1.1.3 chains first.** The golden files `nft-list-routed*.json` were made with the local 1.0.9 in `unshare -rn`; the comparison with the fake's
  listing groups the items (tables, chains, sets sorted, the rules in order), which is the part that matters. The podman run (Debian trixie's nft, 1.1.x) accepted the same script and
  `Enforced` read it back, so both are covered. The version line is dropped before comparing.
- **The route on the guest reads `10.99.N.1 proto static scope link` and `10.99.N.0/24 via 10.99.N.1 proto static`** (the scenario checks the text).
- **Throughput is not a useful figure here.** The scenario pushes 512 MiB from a to b with a Python sender and sink: 4,207 MiB/s routed, 4,244 MiB/s filtered. Two containers on one
  host over veths move bytes at memory speed, so the routing cost is below what this can see (the design's P0 measurement R16 said the same). It was run, and it is not evidence of
  anything about a real network or a VM.
- **The ARP and broadcast behaviour is as designed**: on routed peers a sent 403 broadcast and multicast frames (the host's port saw them) and c's port was given **0**; a's ARP
  request for b got no answer. The control on filtered peers: 402 sent, **402** delivered to c, ARP answered.

**Evidence.**

- Go: `internal/isolate/routed_test.go` (validation of the rule data, the script text for the default and for `Only`, the fake firewall listing the two real nft outputs, `EnforcedRouted`
  seeing a lost drop, an accept for a drop, a lost pair, a rule out of order, a machine missing from the set; the server op: rules then switch on, switch off then rules out,
  refused requests write nothing, features name what is lacking, the switch put back after a reset and by the watcher, persistence across a restart, the set following the ports,
  `checkport` wanting the isolated flag, `ProcForwarding` on a temporary directory with no path out of it, a full bridge's request). `switch_linux_test.go` (real kernel in a private
  namespace): a broadcast of one port reaches another before both are isolated, **not after**, and still reaches the host's own port, which is where the host routes from.
  `internal/agent/guest` (`route_netns_test.go`: real routes in a namespace; the validation table; only its own routes removed; the order; the Windows route rows).
  `internal/engine/incusengine` (the card key and record, the `/32` and `PeerRoute` sent, `Routed` before the verify, level change to filtered takes it away, refusals naming the field and
  what is lacking, the missing extension, a card without the key, an old agent). `api`, `internal/egress`, `internal/machine`, web unit tests and Playwright.
- Podman target, real Incus 7.7 in containers: new scenario **`isolate_peers_routed`** (passes, with the real package's unit): the cards, the isolated flag on each port, the host's
  setting on for the bridge and the global and default ones unchanged, the `/32` and the routes in the guests, the machines reach each other by address and by name, the counter of the
  `forward` chain moves, no broadcast or multicast of a reaches c and its ARP request is not answered, the setting comes back after `sysctl -w ...=0` (heal) and after a restart of the
  program with it at 0, the table deleted comes back with its rules, a list of pairs spoken to the program's socket directly (`only`: a pair that is listed works, others, the reverse and
  an empty list do not; back to the default works; a rule naming no machine is refused), a machine stopped and started again has its isolated port, destroy leaves nothing, and the control on
  `filtered` (the same frames are all heard, the ARP is answered). `isolate_validation` takes routed where the computer can route and names the field where it can't.

**PROPOSED decisions** (the design left room; each is the least or the most conservative):

1. **Routed includes filtered** (pin chain, static switch, `host_name`): the pin is still the wall against a machine spoofing the host, and the flag does not stop that.
2. **One sysctl, the bridge's `forwarding`.** Not `send_redirects` (the host still sends ICMP redirects; a guest with no `/24` can't use them, measured in P0 and unchanged: the machines
   reach each other in the scenario), not any global one. The setting is the program's from the moment it turns it on and the program says so (`docs/egress.md`).
3. **The unit changes in the three settings above**: `ProcSubset=pid` goes (the unit sees all of `/proc`, not only the processes) and one folder of `/proc/sys` is writable, which is the only way the program can write it; `ProtectKernelTunables=yes` is added so that nothing else of `/proc/sys` is. Said in the unit's comment, the docs and here.
4. **The program verifies the isolated flag and never sets it**; the daemon stops a machine whose port is not isolated. (Setting it ourselves would be a change to an Incus object we did not make.)
5. **Rules in before the switch, switch off before rules out; heal and events re-assert the setting.** A bridge whose interface is not there yet gets the rules and no switch until it appears.
6. **The data model is the program's only** (`Routed{Only, Allow}`, `PeerRule{From, To, Proto, Port}`, up to 1,024 rules, addresses in the bridge's own network, protocol tcp/udp/icmp/any).
   The daemon sends `Routed{}` (every peer to every port). No API field, spec field or UI for rules; P4 adds them. `Only` is exercised by the scenario through the socket.
7. **`routed` is refused with code `egress_off`** (the code that a way the daemon can't carry already has), the reason being the filter's first, then the host's, then Incus's.
8. **An old agent keeps its `/24` and the step says to update**, rather than sending it a `/32` it would apply without the route (the machine would then reach nothing, not even the host).
9. **Windows is documented, not handled for the firewall**: a rule scoped to the local subnet no longer covers the peers. Told in `windows.md`; the agent does not edit the user's rules.
10. **The routed state of a bridge is taken away at the next start of a machine of a level that is not routed**, and with the bridge. It is *not* taken away when the last machine is destroyed
    (the rules apply to nothing then, and the forwarding setting of a bridge with no machine reaches nothing); the network goes with the environment.
11. **`maxRequest` is 1 MiB.** The web launch form offers Routed always and shows the daemon's refusal on the field (no pre-check: the overview carries the reason only in the helper's message).

**Not proven.**

- **Virtual machines.** The tap's isolated flag was never set by Incus here (no KVM); the code is the same netlink read and the same `security.port_isolation` key.
- **Windows**: the agent's `/32`, on-link route and network route (`CreateIpForwardEntry2`) were written from the documentation and built with `GOOS=windows`, with the route rows checked in a unit test; never run on a Windows machine. The Windows Firewall's treatment of a `/32` and the local-subnet scope is as the documentation says.
- **Ubuntu 24.04** and other guests' network managers: the agent sets the routes itself with netlink, and a distribution's own network manager could remove them; tried on Debian 13 containers only.
- **Kernels older than 6.6** (the `isolated` port flag arrived in 5.17; `netlink.LinkSetIsolated` was used in the test only), a **bridge with VLAN filtering**.
- **Throughput and latency of a real network or VM** (above).
- **A routed network with 250 machines**: the set and the request were tested to a full bridge's request size, not run.

## The owner's answers on P2 and P3 (2026-12-29)

"I'd follow the recommendations for P2 and P3": P2's 7 and P3's 11 proposed decisions are accepted as built, including the wider unit
(P3 decision 3). On question 2, routed stays opt-in and filtered stays the default until the first users have tried routed (and it has run
on VMs, Ubuntu 24.04's network manager and Windows).
