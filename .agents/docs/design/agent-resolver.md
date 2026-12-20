# The agent's resolver: zone names and DNS through the guest agent (design, 2026-12-28)

Status: **phases 0, 1, 1b and 2 are built (2026-12-28), phase 5a (Windows, isolated machines) and phase 4 (hardening, but not the `udp/53` counter) on 2026-12-29, with nothing of 5a run on a Windows machine; see "As built" at the end. Phases 3 and 5b are plans.** Section "Phase 0: what was measured" has the
results (R1 to R22) and says what they changed (marked PROPOSED, for the owner to confirm). Asked for by the owner on 2026-12-28 ("even an isolated machine should be able to reach the DNS through
the guest agent, like Envoy does"; see [cert-manager-plugin.md](cert-manager-plugin.md), "The owner's answer on zone names in every
machine"). It replaces decision 7 of "As built: phase 4" there (`/etc/hosts` and `NO_PROXY` for the proxy and the no-way-out cases, the daemon's
DNS for the zone), item 1 of "As built: G1" in [gossip.md](gossip.md) (`RelayConfig.Host` as `/etc/hosts` lines), and the DNS half of the
transparent way out in [egress.md](egress.md) ("Phase 4 as built").

How to read the marks. Facts about this repository were read in code on 2026-12-28 and the file is named. **(not verified)** marks a
claim about behaviour of something we did not run (systemd-resolved, NetworkManager, glibc, musl, Docker, Windows), a number that is a
proposal, or a name of a file that does not exist yet. Section "What was and was not verified" at the end lists them again. **(measured Rn)** points to result n of "Phase 0: what
was measured" (2026-12-28, real images on the podman target); where a measurement changed a decision the text says **PROPOSED**.

## The owner's decisions (binding)

1. The agent runs a **resolver on the machine's loopback** for every machine of an environment that has a zone, isolated or not.
2. **Zone names** (`<machine>.<zone>`, aliases from grants, subdomains, service names such as `gossip.<zone>`) are answered from records the
   daemon pushes to the agent. Nothing leaves the machine for them.
3. **Other names** go to the daemon over the agent's existing channel (a mux session, not a network) and are judged by egress rules exactly
   as the transparent way out's DNS is today. A machine with no way out (`via none`) never has a name resolved for it. Machines that are not
   isolated (`isolation: none`) use the agent for zone names only and keep their own DNS for everything else.
4. The transparent way out moves to the same resolver, and **the gateway's DNS port goes away**.
5. Where the agent cannot take over DNS in an image, it **falls back to `/etc/hosts` lines and reports it** (a coverage state, like the CA's).
6. Windows later (an NRPT rule).

## What there is today (read in code)

- **The daemon's DNS** is `internal/egress/dns.go`: UDP and TCP listeners on each isolated gateway address (`transparent_dns_port`, 5300), the
  wire parser and builder (`answer`), the token bucket (50 a second, burst 100: `allowLookup`), 32 lookups in flight (`takeLookup`), the policy
  (`lookup` → `judge`), host resolution through `s.dialer.resolve`, the refusal of never-reachable answers, and `names.Record` (the machine's
  ring of 32 lookups, one hour, which names a later connection to a bare address). A, AAAA answered; CNAME, HTTPS, SVCB judged and answered
  empty; every other type REFUSED; a single-label name NXDOMAIN; a denied name NXDOMAIN; a held lookup that nobody answers SERVFAIL; the rate
  limit drops UDP silently (and closes TCP) with an aggregated `limit` audit line.
- **The zone** is `internal/egress/zone.go`: `zoneLookup` answers inside the *asking machine's own* zone (another environment's zone is
  NXDOMAIN), from the `Service`'s running machines with an address (`zoneMachine`) and the certs plugin's grants (`grantsOf`, a 5 s view,
  kept stale for up to a 2 s ask when the plugin is down). The label of a name is the last label before the zone. AAAA is an empty NOERROR.
  It is judged by no rule. TTL is the flat `dnsTTL` = 60. Only machines the egress service knows (isolation other than `none`) have an
  address there.
- **The redirect** is `internal/isolate/isolate.go` (`Script`): in `prerouting` (nat), per bridge that has the transparent way out, UDP and TCP 53
  to the gateway and to anything outside the bridge's /24 are redirected to the DNS port; TCP to anything outside the /24 to the connection
  port. `input` accepts, from a card pair, TCP to the connection port and TCP and UDP to the DNS port at the gateway; all other input from a
  bridge is dropped; `forward` from a bridge to another interface is dropped; `output` to a bridge accepts only `established,related`.
  `verify.go` checks all four DNS redirect rules and the two DNS input accepts.
- **The agent's DNS** is `internal/agent/guest/resolver_unix.go` (`applyResolvers`): for resolvers the daemon sent (`NetworkConfig.DNS`, at most 3,
  validated to be a non-loopback unicast address by `validateDNS`), a marked drop-in `/etc/systemd/resolved.conf.d/wei-egress.conf`
  (`DNS=`, `Domains=~.`, restart of the service) when `/etc/resolv.conf` links to resolved; a marked `/etc/resolv.conf` (the former kept as
  `.wei-orig`, put back when the list is emptied) when it is a plain file or absent; **nothing** (status `not set`, a warning) when it is a link
  the agent does not know (NetworkManager's, another stub). The tests run on files in a temporary directory; the file says **UNPROVEN on a real
  systemd-resolved and on a network manager that rewrites resolv.conf**. `link_dns_linux.go` already speaks D-Bus to resolved (its own small
  client, no library) for the tailnet: `SetLinkDNS`, `SetLinkDomains`, `SetLinkDefaultRoute`, `RevertLink`.
- **The hosts file**: `hosts.go` keeps a marked block (`# wei-peers`) from `NetworkConfig.Hosts`, which the engine fills in `peerHosts`
  (`internal/engine/incusengine/isolate.go`) with, for each other `peers` machine, its hostname, its name and `<machine>.<zone>`, and updates
  on `syncPeers` (a courtesy call to the running peers when a machine comes up). `relay_host.go` keeps one `# wei-relay-NAME` line per relay
  that has `RelayConfig.Host` (`gossip.<zone>` → `127.0.0.1`). `NO_PROXY` for the proxy gets the peers' /24 and the zone
  (`internal/engine/incusengine/egress.go`).
- **The channel.** The daemon reaches the agent through `incus exec` of `wei-agent mux` (package `internal/agent/mux`: frames of at most
  64 KiB, 32 streams by default, windows, ping, goodbye). Inside it, features use an HTTP call to the agent's API and, for long-lived traffic, a
  *control session*: `GET /v1/egress/control` with `Upgrade: wei-egress/1` turns the connection into a second mux session with the roles
  reversed (the agent opens a stream per connection, the host accepts it; one JSON line each way, then bytes). `GET /v1/relays/{name}/control`
  is the same for relays. The daemon decides who the machine is from the instance it dialled, never from what the guest says
  (`internal/agent/host/egress.go`, `internal/engine/incusengine/egress.go`: `EgressAttach`).
- **The agent** runs as root (systemd or OpenRC) or SYSTEM, and stays free of libc (`cmd/wei-agent/libcfree_test.go`). It keeps state under its
  state directory (`network.json`, `egress.json`).

## Threat model (first)

The guest is untrusted, and so is its agent: a root process in the guest can replace the agent, speak the control session itself or never start
it. **Every limit that matters is enforced by the daemon, per machine, keyed by the session the daemon opened.** The agent's own limits only
spare the channel and make the common failure quick; they are not a boundary.

What an attacker in a machine wants, and what stops each:

| Goal | Path | What stops it (and what does not) |
|---|---|---|
| **Exfiltrate data over DNS** from an isolated machine | Names carry bytes to whoever runs the zone: up to 253 characters, 63 per label, about 150 bytes of base32 a name. | `via none`: no name is ever resolved, so nothing leaves; the lookup is answered by the daemon without a host lookup. Others: a name no rule covers is a question for a person (`dns.gate: strict`, the default), and the prompt shows the name; with `dns.gate: connect` **DNS is a way out, rate limited, and the docs say so** (today: 50 a second, 6 KB/s at the extreme). Only A, AAAA and the empty answers for CNAME, HTTPS and SVCB are carried; **no TXT, NULL, SRV, MX, ANY, PTR** (they carry data the machine did not ask for, and TXT is the classic tunnel; REFUSED as today). Zone names never leave the machine, so a name under the zone carries nothing out. See "Limits" for the extra budgets proposed. |
| Learn something from the answers (**infiltration**, command and control) | The attacker's name server answers with addresses or CNAMEs. | Same gate. Answers are only addresses (never-reachable ones dropped), TTL fixed by the daemon, so the channel is a few bits an answer. |
| **Flood the channel or the daemon** | A hostile program sends queries to the loopback resolver as fast as it can; a hostile agent opens streams as fast as it can. | Three buckets (below): zone answers cost the channel nothing; outward questions are limited in the agent and again, authoritatively, in the daemon; at most 32 streams in a session (`mux` default) and 32 lookups in flight per machine (`dnsInflight`); the line a stream carries is at most 1 KiB, read with a deadline. A machine that exceeds its limit for a while is muted for lookups for a minute (the daemon's existing mute). A flood costs the *guest's own* CPU first. It does not starve other machines: the session, the buckets and the audit aggregation are per machine. |
| **Poison another machine's resolution** (cache poisoning between machines) | A peer forges DNS answers on the isolated bridge, impersonates the gateway (ARP), or runs a DHCP, RA or LLMNR/mDNS responder ([peers-isolation.md](peers-isolation.md): "Impersonating the gateway", "DHCP spoofing", "Router advertisement"). | **The agent's resolver is on the loopback, so DNS no longer crosses the bridge at all**: a forged answer from the bridge has no socket to reach (packets to `127.0.0.0/8` arriving on a card are martians, `route_localnet` off by default, **measured R15**: a frame addressed to `127.0.0.57` by MAC never reached the listener, and did reach it with
`route_localnet=1` on the card. Software that turns that on (kube-proxy does, **not measured here**) would open it, so the resolver also checks the
**source address** and answers only loopback and the machine's own addresses, **PROPOSED**). This closes the gateway-impersonation hole *for DNS*; TCP through the gateway stays as it was. LLMNR and mDNS answer short names on the segment, so the pointing for an isolated machine sets `LLMNR=no` and `MulticastDNS=no` in the resolved drop-in. A rogue DHCP lease can still add a resolver to a systemd-resolved link, or rewrite `resolv.conf`; the agent notices a displaced file (below) and reports it, and for an isolated machine `Domains=~.` on the global drop-in plus no `DNS=` on the card's link is the aim **(measured R3: the global `~.` wins for every name that is not under the card's own search domain, with a link that has DNS and the
default route; a name under that domain, such as `x.incus`, still goes to the card's server, so an isolated machine's card must have neither DNS nor a search domain)**. No cache is shared between machines: the agent has no answer cache, the daemon's `names` ring is per machine, and the judgement of a name is per machine. |
| **Make the person approve something false** | A crafted name in a prompt. | Names are LDH only, at most 253 characters and 63 per label (`dest.CheckName`), shown as text. Unchanged. |
| **Bypass the resolver** | Talk to `8.8.8.8:53`, DoT, DoH, a hard-coded server, or a nested container's own DNS. | An isolated machine has no packet path except what the host's firewall redirects: **UDP is dropped, TCP goes to the connection port** and is judged as any connection (a TCP connection to `8.8.8.8:53` is a bare-address question, DoH is a connection to a name). With the gateway DNS port gone, no UDP 53 is answered anywhere. For a machine that is not isolated, nothing is bypassed because nothing was enforced. |
| **Lie to the daemon about who is asking** | A hostile agent names another machine. | The question carries no machine. The daemon takes the machine from the session it dialled. |
| **Make other machines' records wrong** | A hostile guest reports another address. | Records are computed by the daemon from its own records (the instance's Incus config, the grants of the plugin). Nothing a guest says enters a record. A guest cannot push records to another machine: the call is the daemon's (the agent API is reached through the pipe the daemon opened, and **measured R16**: no local user can call it). |

### Limits (three buckets, and what each protects)

| Bucket | Applies to | Number (proposal, not measured) | Why |
|---|---|---|---|
| Zone | questions answered locally | 1000 a second, burst 2000, in the agent only | Costs only the guest's CPU. Separate, so that a flood of outward questions never delays `web.<zone>`. |
| Outward, agent | questions sent to the daemon | 50 a second, burst 100, at most 24 in flight; identical in-flight questions share one stream (see "Held lookups") | Spares the channel; same numbers as the daemon so a legitimate burst is never cut in the agent only. Over the limit: UDP dropped (the library retries), TCP closed; counted. |
| Outward, daemon | the same, per machine | today's `dnsRate` 50, `dnsBurst` 100, `dnsInflight` 32 | The only one that counts. Unchanged. Mute for a minute after sustained excess. |
| **Unmatched names** (new, phase 4) | outward questions that no allow rule covers (only `dns.gate: connect` lets such a name through) | 120 distinct names a minute and 20 names with a label of 40 characters or more a minute, per machine; beyond that REFUSED and an aggregated audit line | A tunnel is a stream of *distinct, long* names. Real traffic is not. At the limit the tunnel is about 2 names a second, some 300 bytes a second, instead of up to ~6 KB/s. Configurable (`egress.dns.limits`), counters first (phase 2), budgets after we have looked at real numbers. |

Name rules at the agent, which spare the channel and give a quick, uniform FORMERR/NXDOMAIN (the daemon repeats every check, `dest.CheckName`):
at most 253 characters, 63 per label, 127 labels, letters, digits, hyphen and underscore (underscore only as the first character of a label,
for `_acme-challenge` style zone names and SRV owners), no empty label, no escapes (`\.`, `\DDD`), no compression pointer in the question,
class IN only, one question, opcode QUERY only, query message at most 512 bytes (TCP included: a legitimate query is under 300).

### Query types

| Type | Zone name | Other name |
|---|---|---|
| A, AAAA | answered from the records; AAAA for an IPv4-only record is NOERROR with no answers | judged, resolved by the daemon, answered |
| CNAME, HTTPS, SVCB | NOERROR with no answers (name exists) | judged, empty NOERROR (as today: asking for them is the first thing a program does) |
| SRV, TXT | NOERROR with no answers; **records can gain them later** (the record kind is typed) with nothing leaving the machine | REFUSED, audited as `type` |
| PTR | answered for the peers' addresses once reverse records exist (phase 4); otherwise NXDOMAIN | REFUSED |
| SOA | the zone apex: a made-up SOA whose serial is the records' generation (useful when debugging), TTL and minimum 5 s | REFUSED |
| NS, MX, NULL, ANY, AXFR, DS, DNSKEY, everything else | REFUSED | REFUSED |

DNSSEC is not supported (the resolver answers without `AD` and ignores `DO`); resolved is told `DNSSEC=no`, `DNSOverTLS=no` for our server.
EDNS: an OPT in the query is answered with our own OPT (UDP size 1232, the 2020 flag-day size; version 0 only, higher gets BADVERS; options
ignored, no cookie, no client subnet). Without OPT the UDP answer is cut to 512 bytes. An answer that does not fit sets TC with the question only
(the existing `truncate`) and the library retries over TCP. TCP is served on the same address and port: length-prefixed messages, one at a time
per connection, idle close at 10 s, at most 8 connections. **musl before 1.2.4 does not retry over TCP, and no musl sends an OPT (measured R13: with 1.2.3 a truncated answer gives the program no address at all)**, so
answers must stay under 512 bytes; the agent caps the addresses of one answer at 8.

## Binding and pointing

### Address and port

- **`127.0.0.57`, UDP and TCP port 53**, in the agent (root, or SYSTEM). Reasons: `127.0.0.1` is where a developer's own `dnsmasq`, `unbound`
  or `bind` lives (these are development machines), `127.0.0.53` is systemd-resolved's stub, `127.0.0.54` is its proxy listener on newer
  systemd (measured R1: it listens there on 255, 257 and 258), `127.0.1.1` is Debian's hostname line, `127.0.0.11` is Docker's embedded DNS inside containers, and `127.53.53.53` is the
  address ICANN made famous for name collisions (a person who sees it will think of that). Linux gives a whole `127.0.0.0/8` to `lo` with no
  configuration. The daemon sends the address (`ResolverConfig.Listen`), validated by the agent to be in `127.0.0.0/8`, not `.0.0.1`, `.0.0.53`,
  `.0.0.54`, not `.0.0.0` or `.255.255.255`, so a later change is a value, not a protocol change.
- **Port 53, because `resolv.conf` cannot say another.** systemd-resolved can take a port (`DNS=ADDRESS:PORT`, since v240; the D-Bus
  `SetLinkDNSEx`, since v246, **measured R2: present on 255, 257 and 258**), glibc and musl cannot, and one port for every path is the simpler thing to test. Binding below 1024
  in an Incus unprivileged container works because the root of the container owns its network namespace's user namespace **(measured R1: bound on
  every image, in unprivileged containers of Incus 7.7; a VM is not measured)**.
- **No `::1`.** One `nameserver` line only: **musl asks all the listed servers at once and uses the first answer (measured R13; glibc asks them in turn)**, so a second line
  would double every question and its audit; glibc tries them in order. IPv4 loopback exists in every guest we make. A machine with IPv4 turned off
  gets `reported as down` with the reason.
- If the bind fails (something else holds `127.0.0.57:53`), state `down`, reason named; for an isolated machine DNS then does not work and the
  machine stays isolated (never open).

### Pointing the machine at it

The agent decides from facts in the machine, in this order, and writes only what carries its marker (the rule of `resolver_unix.go`, kept):

1. **systemd-resolved is the resolver** (`/etc/resolv.conf` links into `/run/systemd/resolve`, the service is active). Two different things, because
   phase 0 showed that a global `DNS=` cannot be a split resolver (R4):
   - **isolated machine**: a marked drop-in `/etc/systemd/resolved.conf.d/wei-resolver.conf` with `DNS=127.0.0.57`, `Domains=<zone> ~.` (the zone as a
     search domain so that `web` is `web.<zone>`, and every name routed to us), `LLMNR=no`, `MulticastDNS=no`, `DNSSEC=no`, `DNSOverTLS=no`,
     `Cache=no`. **Measured R3 on 255, 257 and 258: it works as designed.** Applied and removed with `systemctl restart systemd-resolved`, never
     `reload` (R7). `Cache=no` is not needed (R14: resolved never caches an answer from a loopback server) and stays as a free guard.
   - **non-isolated machine**, **PROPOSED (changed)**: the drop-in of the first draft (`DNS=127.0.0.57`, `Domains=~wei.internal`, no `~.`) sends **every**
     question also to us (R4), which an agent that answers NXDOMAIN for other names turns into a race with the person's real server. Instead only
     names under `wei.internal` are routed to us, and by one of two means, chosen by what the machine has:
     (a) **systemd 258 or later** (Fedora 43): a marked delegate file `/etc/systemd/dns-delegate.d/wei.dns-delegate` (`[Delegate]`, `DNS=127.0.0.57`,
     `Domains=~wei.internal`), applied by `systemctl reload systemd-resolved`. Measured R6: exact split, nothing else comes to us. No interface.
     (b) **systemd 255 to 257** (Ubuntu 24.04, Debian 13): a link of our own, a dummy interface `weidns0` with one global-scope address (`198.18.57.1/32`),
     set through the D-Bus calls the agent already has (`SetLinkDNS`, `SetLinkDomains` with `~wei.internal`, `SetLinkDefaultRoute` off). Measured R5:
     exact split; `lo` cannot be used ("Link lo is loopback device"); the link needs a non-link-local, non-loopback address to have a DNS scope; the
     settings survive a restart of resolved (the old claim that they are lost is false) but not the deletion of the link. It needs netlink in the
     agent (pure Go) and the `dummy` module in the host's kernel (autoloaded here; **not measured on other hosts**): if the link cannot be made,
     the machine gets the hosts fallback. **Open question 16** asks whether the owner accepts an extra interface in a person's machine.
2. **A plain `/etc/resolv.conf`** (a file, or none; Alpine, minimal Debian, `dhclient` and `networkd`-without-resolved images): the marked file
   with one line, `nameserver 127.0.0.57`, and for an isolated machine `search <zone>` and `options ndots:3` (below). The former file is kept as
   `.wei-orig` and put back when the resolver is removed (as today). A non-isolated machine with a plain `resolv.conf` is **not** pointed at us
   (we would have to forward to its real resolvers and track their changes; see "Non-isolated machines"): it gets the hosts fallback.
3. **NetworkManager's file, or a link the agent does not know**: left alone, as today; coverage `not_covered`, hosts fallback. Phase 4 may take
   over for an *isolated* machine (an NM drop-in with `dns=none`, then the plain file). **Measured R20**: it is feasible. NetworkManager 1.52 on Debian 13
   left a plain file it had not written alone through a DHCP renew, a restart and a link flap; NetworkManager 1.54 on Rocky 9, which writes the file
   itself, overwrote ours at the next `connection up` and at restart, and a `dns=none` file in `/etc/NetworkManager/conf.d/` stopped that; Alpine's
   `dhcpcd` overwrites at a rebind and `nohook resolv.conf` in `/etc/dhcpcd.conf` stops it. Fedora and Ubuntu desktops use NetworkManager *with*
   resolved and so take path 1; they were not measured as desktops.
4. **Windows**: see the last section.

Short names and `ndots`. `search <zone>` makes `web` mean `web.<zone>`, which today's `/etc/hosts` lines (`web`, the hostname, `web.<zone>`) did.
`options ndots:3` makes `api.web` (one dot) go through the search list first; without it glibc tries the absolute name `api.web.` first, which
the agent would send to the daemon (a single-label top level), and under `strict` a person would be asked "look up `api.web`". Zone queries are free
and local, so the extra searches of external names cost nothing and leave nothing. systemd-resolved does its own search logic (**measured R10**: it expands only a name with no dot; `api.web` is sent as it is, and `resolv.conf` is resolved's own stub
file, which has no `ndots`; so under resolved the plain-file pointing's `ndots:3` is not available). For a non-isolated machine **no search domain and no `ndots`** is written: the person's setup is not ours to change.

### When the agent is down, restarting or replaced

- **Isolated machine: no fallback to a direct path, ever.** There is no other server in the file (`resolv.conf`) or the drop-in; nothing on the
  host answers any more (the gateway port is gone). A lookup gets ICMP port unreachable (UDP) or a reset (TCP). **Measured R12: glibc, Go, dig, resolved and curl fail within 10 ms (EAI_AGAIN, "temporary
  failure"); musl's `getaddrinfo` does not look at ICMP and waits 5 s** (10 s for `getent hosts`, which asks A and AAAA in turn). Still the right failure: it
  names the cause to anyone who looks, and a resolver that is down is rare. No fallback anywhere (resolved with the isolated drop-in and a link that has
  DNS: still no fallback, R3).
- The agent saves its configuration and records (`resolver.json`, 0600, in the state directory) and restores them at start, before the daemon
  attaches, so zone names resolve at boot and while the daemon restarts.
- **Agent up, daemon away** (the control session ended): zone names are answered from the saved records; other names get SERVFAIL at once with an
  extended error (EDE 23 "network error": "wei: the host is not attached") instead of a timeout; the daemon's `away` state shows it. No queueing
  beyond one second while the session reattaches. **Measured R9: SERVFAIL is retried**, glibc asks four times, resolved six, musl twelve and stalls 5 s,
  so these repeats must cost the agent nothing (local, coalesced, counted and not audited one by one).
- **Agent replacement** (a new agent replaces the old within a minute of `up`; `agent_replacement`, `agent_upgrade` scenarios). **Measured R17, and the
  first draft's `SO_REUSEPORT` plan is dropped (PROPOSED)**: `install` restarts the service, which stops the old process before it starts the new one, so the
  two never hold the port together and `SO_REUSEPORT` changes nothing (two runs, same gap). The gap of a restart with `systemctl restart` was **40 to 46 ms**
  (three restarts, a query every 2 ms): UDP answered "connection refused" at once, TCP refused. A real lookup that falls into it either fails in about 2 ms
  (glibc, Go) or, when its packet was in the old socket's queue, stalls for the library's timeout (5 s in glibc and musl): 2 lookups in about 1350 during
  six restarts. That is far inside the target (no failed lookup longer than one second, as a gap), so **nothing is built for it**: no `SO_REUSEPORT`, no
  handoff of descriptors. A systemd machine could use socket activation later (a `.socket` unit holding `127.0.0.57:53`): measured with no lost query in
  4500 UDP and 450 TCP across three restarts; not for OpenRC or Windows, so it is an option, not the plan.
- **Displacement.** Something rewrites `resolv.conf` (dhclient, NetworkManager, cloud-init) or removes the drop-in. The agent watches the file
  and the drop-in with inotify (pure Go, no libc) and re-checks every 30 s; it writes ours again and reports `displaced` in the coverage and the
  audit (`attach` line) for a person. (`TODO.md` already lists "no watcher on `resolv.conf`".)
- **Probe.** After pointing, and on every re-check, the agent resolves `wei-probe.<zone>` (a record the daemon always pushes, `127.0.0.57`)
  through the system's own path (Go's resolver reading `resolv.conf` with `cgo` off, which for resolved goes through the stub: it checks the whole
  chain). The result is `verified` in the status, and decides `covered` or `not_covered`.

## What the machine sees

| Machine | `/etc/resolv.conf` | Zone names | Other names |
|---|---|---|---|
| Isolated, `via none` | ours (or resolved's, with our drop-in) | agent, from records | agent answers NXDOMAIN at once (below); the daemon is told, nothing is looked up |
| Isolated, `via proxy` (`alone`, or `peers` with the proxy) | same | agent | forwarded to the daemon, judged, looked up on the host (the proxy's programs that resolve first then pass the address work, and the ring names the address) |
| Isolated, `via transparent` | same | agent | forwarded to the daemon, judged, looked up on the host |
| `isolation: none` | the person's own; resolved with our `~wei.internal` route | agent | **their own upstream** |

### Other names, for a machine with no way out

**NXDOMAIN with an extended error, not REFUSED.** Reasons: it is what a denied name gets today (one behaviour for "this machine may not know this
name"); it is definitive, so glibc, musl, resolved, Go and curl give "name or service not known" once with two queries, where REFUSED makes glibc ask
again (four queries, "temporary failure"), musl stall for 5 s, and Go say "server misbehaving" **(measured R9; resolved does not mark the server
faulty on REFUSED, which the first draft feared: it fails that lookup at once and keeps its feature level, and the zone keeps answering)**; "temporary failure" invites retry loops (apt retries, language runtimes with backoff), each one an audit line. The extended error
(RFC 8914, code 15 "Blocked", text "wei: this machine has no way out (isolation via none)") is in the answer when the query had an OPT, for
`resolvectl` and `dig` to show; clients that do not know it ignore it. The answer carries a made-up SOA for the zone `.` with minimum 5 s, so
negative caching is at most five seconds and a change of way out takes effect quickly **(measured R14: resolved caches nothing from a loopback server, so the SOA does not matter to it; Java caches a negative answer 10 s whatever it says; the SOA is harmless and stays)**. The extended error is **not** passed on by resolved (R9): only `dig @127.0.0.57` shows it, `resolvectl` and `getent` do not. REFUSED stays
for what it means today: an unsupported type, a limit.

Whether the question is sent to the daemon: **yes, for audit** (a counted `refuse` line per name a minute, "no way out", from the daemon's
existing `Aggregate`), the daemon answers at once without `lookup`. A hostile agent that says nothing is no worse than a machine with no resolver.

## The protocol on the channel

A new capability **`resolver/1`** and a new control session, not a new kind of stream on the egress session (the proxy's session exists only for
`via proxy` machines, and a machine with the transparent way out or none has no such session).

```
PUT    /v1/resolver           ResolverConfig -> ResolverStatus   set up (again, for the same config: the same)
GET    /v1/resolver                           -> ResolverStatus
DELETE /v1/resolver                                              stop, and put back what was found
GET    /v1/resolver/control   Upgrade: wei-resolver/1            the host's end of the control session
```

`ReservedRelayNames` (`internal/agent/api/relay.go`) gains `resolver`. The control session is a mux session in which the **agent is the client and
opens one stream per outward question** (target `dns`); the host is the server. A stream is one JSON line from the agent and one from the host:

```
agent -> host  {"name":"registry.npmjs.org","type":1,"dropped":0}            type: the DNS type number
host -> agent  {"rcode":0,"addrs":["104.16.1.34"],"ede":0,"why":""}          rcode 0, 2 (SERVFAIL), 3 (NXDOMAIN), 5 (REFUSED)
```

- **Structured, not wire format.** The agent parses and builds DNS with the guest (a library in the agent, `golang.org/x/net/dns/dnsmessage`,
  pure Go), and **the daemon never parses a DNS message from a guest**. Today the daemon parses guest bytes in `answer`; this removes that surface
  from the privileged process. What it parses instead is one JSON line of known fields, 1 KiB at most, with unknown fields refused. `name` is
  lower case ASCII without a final dot, checked again by `dest.CheckName`; `type` is any number (the daemon's table decides, so TXT tunnelling is
  *seen*, counted and audited by the daemon and not only refused in the agent); `dropped` is how many questions the agent's own bucket dropped
  since the last stream (capped, and turned into an aggregated `limit` line, so a flood the agent absorbed is still visible).
- **One stream a question**, so that the mux's stream count is the in-flight bound, a held lookup is just a stream that waits, and the mux's flow
  control is the back-pressure. Cost: an open, a data and a fin each way, about four frames; at 50 a second this is nothing. (A single long stream
  of pipelined questions has lower overhead and head-of-line trouble with held lookups, which wait for a person for minutes; rejected.)
- **Answer line** at most 4 KiB: rcode, at most 8 addresses, an extended error code and a short text. The host always answers, or resets the stream
  with a reason; the agent's wait is the host's hold time plus five seconds (as the proxy's).
- **Held lookups.** Under `strict`, a name no rule covers waits for a person up to `hold_seconds` while the library retries every 5 s. **Measured R9: the library does not
  wait that long**: glibc gives up after 10 s, musl after 5 s, Go after 10 s, `dig` after 5 s, resolved after 21 s (and then asks over TCP only). A person
  who answers later makes the *next* lookup succeed, not the waiting one; this is what the gateway's DNS does today, so it is no regression, and it is
  why coalescing matters. The agent
  **coalesces** identical questions in flight (same name and type): one stream, every waiting client gets the answer under its own id. (The daemon's
  `pending` already dedups the *prompt*; this spares the stream slots.)
- **The agent's answer to the library** is built from the line: A/AAAA from `addrs` (TTL 60, the daemon's `dnsTTL`), the rcode, the OPT.
- **Records** come in `PUT /v1/resolver`, not on the stream, so that they are persisted, idempotent and survive a restart of either end:

```go
type ResolverConfig struct {
    Listen  string           // "127.0.0.57"
    Mode    string           // "all" (isolated: every name comes to us) | "zone" (only the zone)
    Zone    string           // "<env>.wei.internal"
    Search  bool             // write the zone as a search domain (isolated machines)
    Generation uint64        // grows with every change; the SOA serial
    Records []ResolverRecord // at most 1024; the request at most 256 KiB
    Hold    int              // seconds the host may hold a lookup (as EgressProxy.HoldSeconds)
}
type ResolverRecord struct {
    Name    string   // "web.<zone>"; lower case, under Zone, validated like a certificate name
    Subtree bool     // also every name below it (api.web.<zone>): a machine owns its subdomains
    Addrs   []string // at most 4, unicast, not loopback/link-local/multicast/unspecified
    TTL     int      // seconds, 1 to 60, default 5
}
```

  The agent validates everything again (names under the zone, address classes, counts), refuses the request naming the field, and keeps the old
  records if the new are bad. It adds **local records of its own** that the daemon does not send: `localhost` and `*.localhost` (127.0.0.1, ::1),
  `wei-probe.<zone>`, and one record per relay that has `RelayConfig.Host` (`gossip.<zone>` → `127.0.0.1`; the relay manager registers it, the daemon
  need not know the address). A pushed record for a name a relay owns is refused with a warning.
- **`ResolverStatus`** (what the agent reports): `state` (`ok`, `away`, `down`, `fallback`, `off`), `problem`, `listen`, `mode`, `generation`,
  `records`, `records_age_seconds`, `pointed` (`systemd-resolved`, `resolv.conf`, `not set`, `hosts`), `verified` and when, `coverage` (below),
  `warnings`, and counters: `zone_answered`, `forwarded`, `answered_locally_nxdomain`, `dropped_rate`, `malformed`, `refused_type`, `daemon_away`,
  `held`. The host validates it like every agent status (the `validNetworkStatus` lesson: the real status once lost fields in validation and every
  machine looked `down`; a test must feed the real shape).

Messages' caps in one place: request line 1 KiB, answer line 4 KiB, records body 256 KiB, query message 512 B, 8 answer addresses, 1024 records,
4 addresses a record, 32 streams a session, 24 in flight from the agent, 32 per machine in the daemon.

## Records: who, when, how fast

**Which records a machine gets.** The daemon computes, for each machine, the records of the *machines it can reach*, on the same network:
`peers` machines get the other `peers` machines of the environment (addresses on `10.99.H.0/24`, from the Incus config the daemon wrote, never
from the guest) and themselves; machines with `isolation: none` get the environment's other `none` machines (the address Incus gave, from the
instance's state, **(read in code during phase 0: the cache does not have it; today `zone.go` only has machines with an egress record, see question 15)**); `alone` machines get
themselves. Each machine's names: `<machine>.<zone>` and, if its hostname differs, `<hostname>.<zone>`, with `Subtree` on both (the machine owns
its subdomains), plus each **grant name** (`api.<zone>` for the grant's machine, exact) from `grantsOf`. A name asked for a machine that exists
but is not reachable from the asker is NXDOMAIN, like one that does not exist (the same answer for both: the asker learns nothing about the
other networks).

**Where it is computed.** In `internal/egress` (the `Service` already has the machines, the grants view and the machine run loops); the code of
`zoneLookup` and `zoneMachine` becomes `zoneRecords(env, forMachine)` and the DNS-facing function is deleted.

**When it is pushed.** A per-machine loop in the `Service` (next to `run` and `runTransparent`) does `PUT /v1/resolver` after attaching and then
whenever the machine's record set changes, found by comparing a hash of the set. It is woken by (a) any change in the machine list (a machine
starts, stops, is destroyed or renamed: the same moments `syncGateways` and `syncCAs` already run, in `Service.sync`), and (b) a 5 s tick for
the grants (the existing `grantsViewTTL`). The push is a call over the machine's session: tens of milliseconds, in parallel for all the
machines of the environment. **Design target (not measured)**: a machine that starts or stops is in its peers' DNS within one second; a grant within
six. This replaces `syncPeers` (a best-effort call to each running peer that carried a whole `NetworkConfig` and was lost when the peer was
unreachable: the loop retries until the peer is attached, with the same backoff as the proxy's).

**TTLs.** Zone answers 5 s (records say it, up to 60), negative zone answers 5 s (the SOA's minimum). Every answer is local and costs
nothing, so a short TTL is free; it bounds how long a program that caches keeps a name of a machine that has gone or moved (JVMs cache 30 s by
default **(measured R14: a JDK 21 asked at t=0 and again at t=30 s only, for a 5 s TTL; 10 s for a negative answer)**; nothing here can shorten that). Outward answers: the daemon's 60 s (the host's resolver gives no TTL), negative 5 s.
**The agent keeps no answer cache of outward names**: a hit would skip the judgement (a rule that was withdrawn would still be obeyed until the TTL),
would hide repeated lookups from the audit, and would age the daemon's `names` ring entry (one hour) out of step. It *coalesces* identical in-flight
questions only. systemd-resolved's own cache is turned off for isolated machines (`Cache=no`) for the same reason; if a cache is ever added it comes
with an opt-out.

**Records are never pushed to Windows** until its phase (below).

## `/etc/hosts` as the fallback, and coverage

The hosts file is read **before** DNS by glibc and musl, so a stale line beats a correct answer. Therefore the agent writes the marked block
**only when the resolver is not covering the machine**, and removes it as soon as it is. The lines come from the agent's own records (exact
machine names and `<machine>.<zone>`, as `hosts.go` writes them today; **no aliases or subdomains**: a hosts file has no wildcard, and the
status says so), and the relay names from the relay manager (`relay_host.go`, which keeps working as the fallback for `RelayConfig.Host`). The
daemon no longer sends `NetworkConfig.Hosts`.

`ResolverStatus.coverage` is a list like the CA's `EgressCACoverage` (`target`, `state` covered | not_covered | unknown, `detail`), shown to a
person and decided on by nothing:

| Target | covered when | not covered / unknown when |
|---|---|---|
| The system resolver (programs using `getaddrinfo`, `resolv.conf`) | the probe through the system path returned our answer | `resolv.conf` is not ours (a displaced or unknown link, NetworkManager) → `not_covered`, with the hosts fallback named |
| systemd-resolved | the drop-in is in force and the probe passed | not running / no drop-in permission → `unknown` |
| `/etc/hosts` (fallback) | lines written (names without aliases or subdomains) | not needed → not listed |
| Programs with their own DNS (DoH, a hard-coded server) | never claimed | `not_covered` always, with "their connections are judged as connections" for an isolated machine |
| Containers inside the machine (Docker, Podman, k3s pods) | **partly, PROPOSED (changed)**: Docker **user-defined networks** (what Compose makes) and `--network host` are covered; the **default bridge** is not | **Measured R19 on Docker 26 (Debian 13)**: on the default bridge the container's `resolv.conf` has `8.8.8.8` and `8.8.4.4` (the host's loopback server is dropped; on a resolved host Docker takes `/run/systemd/resolve/resolv.conf` and so the card's server, or 8.8.8.8), and the zone name was NXDOMAIN there; on a user-defined network Docker's own resolver `127.0.0.11` forwards from the host's namespace to the host's `127.0.0.57` (or `127.0.0.53`) and the zone name resolved and other names were judged by us. In an isolated machine the default bridge's 8.8.8.8 is dropped by the firewall (UDP) so it has no DNS; **not measured end to end under the real isolation, and Podman and k3s pods are not measured**. A listener on the machine's own addresses limited to local sources is the later answer for the default bridge, see question 7 |

The state of the whole is `ok` (covered), `fallback` (hosts only), `away` (resolver up, daemon not attached), `down` (cannot bind or point and no
fallback possible), `off`.

## How a person sees it

- **`wei egress status`**, and the web UI's Network section (`EnvEgress.tsx`), show a **Resolver** line for each machine: the state and the reason,
  the coverage list, the records' generation and age, and the counters. The state `down` or `away` of an isolated machine is in the row's badge
  as the proxy's and the transparent way out's states already are.
- **API (OpenAPI first):** `EgressMachine.resolver`: an `EgressResolver` object (`state`, `reason`, `pointed`, `verified`, `generation`, `records`,
  `coverage[]` reusing `EgressCoverage`, `counters`). Then `npm run gen`.
- **The transparent machine's own `state`** stays about the way out; the resolver does not flip it to `down`, because a machine that has a route
  but no DNS is one that can still be reached by address. Its reason text mentions the resolver when it is the cause. (Open question 9.)
- **The audit log** (`wei egress log`) gets only what is interesting, aggregated per machine, name and minute as the existing lines are:
  `limit` (rates, with the agent's `dropped`), `refuse` (a type refused, a name that is never reachable, `via none`), `deny`, `prompt`, `attach`
  (the resolver attached, lost, displaced, coverage changed). **Zone answers and ordinary allowed lookups are counters, not lines** (volume).
- **A person debugging a machine** can read `resolvectl query`, `dig @127.0.0.57 SOA <zone>` (the serial is the records' generation) and the
  extended error text.

## What is replaced or removed (nothing released: no migration)

| Where | What goes | What stays or comes |
|---|---|---|
| `internal/egress/dns.go` | `serveDNSUDP`, `acceptDNSTCP`, `handleDNSTCP`, the wire code in `answer`, `truncate`, `dnsUDPMaxSize`, `dnsMaxQuery`, `dnsTCPIdle` | `lookup` (judging and host resolution), `allowLookup`, `takeLookup`, `dnsTTL`; a `Resolve(ctx, m, name, type)` that takes a structured question; the table of types moves here from `answer` |
| `internal/egress/transparent.go` | `gateway.dnsTCP`, `gateway.dnsUDP`, two listeners, one `wg.Add`, `DefaultTransparentDNSPort`, the second result of `transparentPorts` | the connection listener, `machineAt` (still used by TCP) |
| `internal/egress/zone.go` | `zoneLookup` (it was DNS-facing) | `grantsOf`, `grantsKnown`, `forgetGrants`, `zoneMachine` (as the record computation `zoneRecords`), `hasGrants` |
| `internal/isolate/isolate.go`, `verify.go`, `server.go` | `Transparent.DNSPort` (`dns_port`) and its validation; in `prerouting` the four `dport 53` redirect lines; in `input` the `tcp`/`udp` accepts of the DNS port; the DNS part of `Verify`; the comparison of `DNSPort` | `prerouting`: `ip daddr != sub meta l4proto tcp redirect to :Port`, `input`: `tcp dport Port` from a card; test data and the nft JSON under `testdata` change |
| `internal/config/config.go`, `docs/configuration.md`, `packaging/deb/config.yaml`, `internal/daemon/egress.go`, `internal/egress/service.go` options | `egress.transparent_dns_port` and `Options.TransparentDNSPort` (refuse the key in a config, naming it: an old config is a config the person wrote) | `egress.transparent_port` |
| `internal/engine/incusengine/isolate.go` | `cfg.DNS = []string{gw}`, `peerHosts`, the `Hosts` of `guestNetwork`, `syncPeers` | the gateway and the route (`CapNetGateway`), `Isolated` (`CapNetHosts` keeps the boot wait) |
| `internal/agent/api/api.go`, `internal/agent/guest/network*.go` | `NetworkConfig.DNS`, `NetworkConfig.Hosts`, `NetworkStatus.DNS`, `validateDNS`, `netState.DNS`, `DNSSet` (Windows) | `resolver_unix.go`'s marker/restore code moves into the pointing code of the resolver; `hosts.go` stays as the fallback writer; `relay_host.go` as the fallback |
| `internal/engine/incusengine/egress.go` | nothing (`NO_PROXY` keeps the zone and the /24: a program that uses a proxy must not send `web.<zone>` to it) | aliases and subdomains now resolve in proxy mode too (the "does not resolve with the proxy" line of phase 4 is gone) |
| Docs | `docs/egress.md` ("The host's DNS answers", hosts-file text, the `wei-isolate` description of the DNS port); egress.md "DNS in the machine" and phase 4's DNS bullets get a note pointing here | |

**UDP 53 and TCP 53 after the change.** Nothing answers UDP 53 anywhere on the host side: UDP from a card to anywhere is dropped (to the gateway by
the `input` drop, to elsewhere by the `forward` drop) like all other UDP, and QUIC already falls back this way. **TCP 53 to anything is an
ordinary TCP connection**: it is redirected to the connection port and judged with the others (a bare address; the peek finds neither TLS nor HTTP;
a person is asked or a rule decides). A machine that wants DNS over TCP to a server of its choice needs a rule for that address and port, which is
the honest position. A counter on a final `udp dport 53 drop` rule is proposed so that `wei-isolate` can say "a program tried to bypass the
resolver" **(optional, not designed further)**.

## Non-isolated machines (`isolation: none`): split DNS, not forwarding

**Chosen: split DNS through systemd-resolved's routing domain `~wei.internal`, on a delegate file (258 and later) or a link of our own (255 to 257),
not on the global servers (above, R4 to R6; PROPOSED, changed). Where resolved is not the resolver, or the link cannot be made: the hosts fallback and
a `not_covered` line.** The other way, the agent forwarding to the machine's original resolvers, was rejected:

- It makes the agent the **only path of every name** of a machine whose person did not ask for isolation: an agent bug, a restart or an upgrade
  breaks all DNS. With split DNS the agent's absence breaks only `*.wei.internal`.
- A forwarder has to **track the machine's real resolvers** (DHCP renewals, VPNs, `resolvectl` per-link servers, search domains, split DNS of a
  company VPN), which `resolv.conf` shows in one line at one moment and which the agent would have to follow with watchers; resolved does it already.
- It needs the agent to **replace `resolv.conf`** on a machine where something else (dhclient, NetworkManager, cloud-init) owns it and rewrites it.
- Forwarded answers lose what the system resolver adds (DNSSEC, mDNS, LLMNR, per-interface routing).

What remains uncovered: images with no resolved (Alpine, minimal Debian, Rocky and RHEL 9 with NetworkManager's own file). They keep `<machine>.<zone>` by the
hosts block (exact names) and report `fallback`. A NetworkManager dnsmasq plug-in (`server=/wei.internal/127.0.0.57`) or the forwarding agent can come
later for them (question 8).

## Windows

The Windows agent has no resolver in phases 1 to 4, which is declared by the absence of `resolver/1` in its capabilities. **Meanwhile it does what
it does today**: the hosts block of exact peer names (`drivers\etc\hosts`, `UpdateHostsBlockEOL`), `NO_PROXY`, and for a transparent machine the
interface DNS set to the gateway by `netsh` (`winnet_dns.go`; **never run on Windows**). The daemon sends `Hosts` and `DNS` to an agent that lacks
the capability, and refuses nothing. Because the gateway's DNS port goes away in phase 3, **phase 3 waits for Windows phase 5a** (below), or
Windows transparent machines lose DNS; the Windows transparent path has never run on a real machine, so the owner may prefer to accept that
(question 9).

Phase 5a: the resolver code is Go and platform-neutral, so the Windows agent runs the same listener on `127.0.0.57:53` (SYSTEM; **whether another
program holds port 53, and whether Windows' DNS Client uses a loopback server, is not verified**), with the interface's DNS set to `127.0.0.57`
through `netsh` for an isolated machine. Phase 5b: **NRPT** for a machine that is not isolated: a rule for the namespace `.wei.internal` with
the name server `127.0.0.57` (`Add-DnsClientNrptRule` or the registry key under `Policies\DnsClient\DnsPolicyConfig`, written without PowerShell if
we can; **not verified**), removed with the resolver. Coverage lines say "Windows DNS Client" and "hosts file (fallback)".

## Tests

- **Unit** (all in packages with fakes): the wire code (queries of every type, class, opcode, count, EDNS version and size, compression, truncation
  at 512 and at the OPT size, TC and the TCP retry, an answer of 9 addresses cut to 8); the records (validation naming the field, a bad push keeps
  the old, `Subtree`, a relay's name wins, a name outside the zone, AAAA for IPv4 only, the SOA serial); the pointing on a temp directory for each of:
  resolved link, plain file, none, an unknown link, NM; the marker rules (never touches what is not ours, restore byte for byte); displacement (a file
  rewritten gets ours again and a `displaced` line); the hosts fallback (written only when not covered, removed when covered, a stale line never
  survives); the daemon's `Resolve` against the existing `dnsgate_test.go` and `lookup_test.go` cases; the three buckets with a fake clock; the
  coalescing of identical questions.
- **Fuzz** (native, under `systemd-run --user --scope -p MemoryMax=…`): `FuzzStubQuery` (bytes → the agent's parser: no panic, no allocation over a
  bound, nothing sent to the channel that fails `CheckName`), `FuzzQuestionLine` (the daemon's JSON line: unknown fields, huge numbers, names with
  every byte), `FuzzResolverConfig` (the agent's validation), `FuzzResolvConfEdit` (the marker logic on arbitrary files).
- **Fake scenarios** (`make e2e-fake`; the fake guest runs the real resolver code against a fake `netManager`, as `fakeguest` does for the proxy): the
  zone resolves with no daemon DNS at all; a machine added is in its peers' DNS within the target; a grant alias and a subdomain resolve in every mode
  (including `via proxy` and `via none`, which phase 4 of certs could not); another environment's zone is NXDOMAIN; `via none` gets NXDOMAIN and
  an aggregated `refuse` line and the fake host's resolver is **never called**; `via transparent` with `strict` raises one question for three retries of
  one name; the daemon away gives SERVFAIL at once; records survive a restart of the agent and of the daemon.
- **Hostile fake scenarios** (in `egress_resolver_hostile`, a new file next to `isolate_hostile`): *tunnelling* (a loop of distinct 60-character
  labels to an allowed suffix, then to a suffix with `connect`: counted, budgeted from phase 4, and the host sees at most the allowed count; the
  same loop with TXT, NULL, ANY, SRV: REFUSED and audited by the daemon); *floods* (UDP at line rate to `127.0.0.57`, many TCP connections, a held
  lookup per name: the channel's stream count stays under 32, other machines of the environment keep resolving, `web.<zone>` keeps answering,
  `dropped` shows up in the audit); *a hostile agent* (a test client that opens 1000 streams, sends a 1 MiB line, a name of 300 bytes, a type of 65535,
  `dropped: 4294967295`, never answers: the daemon bounds each, keeps its state, closes the session); *spoofed answers* (a peer on the bridge sends
  forged replies and a query to `127.0.0.57` by MAC: dropped as martian, the victim's resolution is unchanged; a peer that impersonates the gateway
  and answers DNS: nothing of the victim's DNS reaches it); *a displaced resolv.conf* (dhclient rewrites it: re-asserted and reported); *the
  drop-in removed*; *a rogue DHCP resolver* on resolved.
- **Podman scenarios** (a real Incus; one harness at a time, `make e2e-podman`): `egress_resolver_zone`, `_isolated`, `_split`, and an **image
  matrix** that also *measures* what this document marks (not verified): `debian/12` and `13` (with and without resolved), `ubuntu/24.04`
  (resolved), `alpine` (musl: parallel nameservers, no TCP retry, no OPT), `fedora` (NetworkManager), `arch`, `rocky`; what `resolv.conf` is, whether
  the global drop-in routes only the zone, whether `lo` can carry link DNS, NXDOMAIN against REFUSED as the clients react (glibc, musl, resolved, Go,
  curl, Node, Java), the SOA's effect on negative caching, `route_localnet`, port 53 in an unprivileged container, and a replacement gap with a lookup
  loop. `agent_replacement` and `agent_upgrade` gain the loop. A VM variant when the host has KVM. Phase 0 did the first rows by hand (R1 to R22); the scenario makes them repeatable. **Not on Windows**: nothing here runs there.
- **Browser:** the web UI's Resolver line and the coverage list (`web/e2e`), and `web/tests` for the pure logic.
- **A contract test** for `ResolverStatus` fed through the host's validation (the `TestNetworkStatusKeepsTheRouteAndTheResolver` lesson), and one
  that the OpenAPI schema and the Go type agree.

## Phases (smallest useful first)

| Phase | What | Why this order |
|---|---|---|
| 0 | **DONE 2026-12-28: measured on real images** (R1 to R22 below; throwaway spike code outside the repository): the image matrix above, resolved's global-drop-in behaviour, REFUSED against NXDOMAIN, `route_localnet`, port 53 in containers, the replacement gap, Docker. It changed the pointing of non-isolated machines, dropped `SO_REUSEPORT`, and added a source check. | The pointing is the part with the most unknowns; everything else is our own code. |
| 1 | **Zone names, from records, on isolated `via none` and `via proxy` machines, and non-isolated machines on systemd 258 (delegate file) or with the hosts fallback**; the dummy link for non-isolated machines on resolved 255 to 257 is **phase 1b**, only if the owner accepts it (question 16): `resolver/1`, `PUT /v1/resolver`, the agent's listener and wire code, zone answers, pointing (resolved drop-in, plain file), the probe, the hosts fallback and coverage, `EgressMachine.resolver`, `wei egress status`. Other names: NXDOMAIN (the daemon is told, for audit). The daemon keeps `Hosts` for nobody. Relay names become local records. | The smallest thing that gives the owner what the answer asked: aliases, subdomains and services resolving where they did not (proxy, none), with the hosts file demoted. It does not touch the transparent way out. |
| 2 | **BUILT 2026-12-28** ("As built: phase 2"). **Other names to the daemon**: the control session, `Resolve`, coalescing, the held lookup, counters and audit lines, EDE; **transparent and proxy machines move** (their `resolv.conf` points at us). The gateway DNS still runs, now unused. | Proves the channel before anything is removed. |
| 3 | **Remove the gateway's DNS** (the table in "What is replaced"), `wei-isolate` and its verify, the config key, the docs. After Windows 5a (or by the owner's choice before). | The step that cannot be undone by a setting. |
| 4 | **BUILT 2026-12-29** ("As built: phase 4"; the `udp/53` counter waits for phase 3). **Hardening**: inotify and displacement, the unmatched-names budgets, PTR for the peers, NetworkManager and `dhcpcd` takeover for isolated machines (R20), the `udp/53` counter. (The handoff of the sockets on replacement is dropped: the gap is 40 to 46 ms, R17.) | Needs numbers from phases 1 to 3. |
| 5 | **Windows**: 5a the listener and `netsh` for isolated machines (**BUILT 2026-12-29, unrun on Windows**: "As built: phase 5a"); 5b the NRPT rule for the rest. | Unproven platform; its own risk. |

## Open questions (with my recommendation)

1. **Every machine, always, or only where the zone is used?** The owner said every machine of an environment that has a zone. A machine of a person
   who runs one `isolation: none` box with no grants and no peers gains a drop-in and a restart of resolved for nothing.
   *Recommendation:* follow the owner (every machine, always: one rule, and `gossip.<zone>` or a grant can appear at any time) but limit what a
   non-isolated machine gets to one marked drop-in, written only when resolved is the resolver, and add a **spec opt-out** for a machine
   (a field under the machine's network settings, name chosen with OpenAPI first; `off` writes nothing and removes what we wrote). Refuse nothing
   silently: an environment-wide switch is not needed.
2. **The address.** *Recommendation:* `127.0.0.57`, port 53, sent by the daemon in `ResolverConfig.Listen` and validated by the agent as above.
3. **The answer for a machine with `via none`.** *Recommendation:* NXDOMAIN with EDE 15 and a 5 s negative TTL, sent to the daemon for the audit;
   REFUSED only for unsupported types and limits. **Measured R9: confirmed.** REFUSED is no better for any client we tried (resolved treats it like NXDOMAIN
   for the lookup and keeps the server; glibc asks twice and says "temporary failure"; musl stalls 5 s; Go says "server misbehaving").
4. **Search domain and `ndots` for isolated machines.** *Recommendation:* `search <zone>` and `ndots:3` (resolved: the zone as a search domain),
   none for non-isolated machines. **Measured R10:** confirmed for a plain `resolv.conf` (glibc and musl); under resolved `ndots` cannot be set, so a name with a dot
   (`api.web`) is not expanded there, see question 17.
5. **Proxy-mode machines: judged and resolved like transparent ones, or NXDOMAIN like `via none`?** Today they have no DNS at all and the proxy
   resolves the name. *Recommendation:* judged and resolved (one code path for "has a way out"; programs that resolve first and pass an address to the
   proxy work, and the ring names the address). The cost is a possible `dns` question for a program that looks up a name the proxy would have
   judged anyway; the approval's rule covers both.
6. **An answer cache in the agent.** *Recommendation:* none (coalescing only), for the reasons in "TTLs"; if one is added later it has an opt-out
   and a TTL under the ring's life.
7. **Containers inside a machine** (Docker, Podman, k3s: the catalogue has `k3s`). In an isolated machine their DNS fails (Docker falls back to
   8.8.8.8, which is dropped). *Recommendation:* report `not_covered` in coverage and document it now; later, an extra listener on the machine's
   own addresses that answers **only a source that is a local address** (so a peer on the bridge cannot use this machine's resolver to launder
   lookups under its approvals), phase 4 or after. Do not bind the isolated card's address without that check. **Measured R19: only the default bridge of
   Docker fails; user-defined networks (Compose) and `--network host` already resolve through the host's loopback resolver**, so the coverage line says which
   and the extra listener is needed only for the default bridge (and, not measured, Podman's and k3s's pods).
8. **Non-isolated machines without resolved.** *Recommendation:* hosts fallback and the coverage line now; NetworkManager's dnsmasq route
   (`server=/wei.internal/127.0.0.57`) or the forwarding agent only if people ask, after phase 3.
9. **Gateway DNS removal against Windows, and the transparent machine's state.** *Recommendation:* sequence 5a before 3, so no machine is left
   without DNS; and keep the egress `state` about the way out only, with the resolver as its own line (a machine with a route and no DNS reads
   `ok` there and `down` in the resolver line, and the reason is shown on both).
10. **Unmatched-names budgets** (120 names and 20 long-label names a minute). *Recommendation:* counters and the audit line in phase 2, the
    budgets in phase 4 as `egress.dns.limits` with these defaults, after looking at the real traffic of a development machine (package managers and
    CDNs have long labels).
11. **Who owns the push loop: the egress `Service` or the engine?** *Recommendation:* the egress `Service` (it holds the grants view, the machine
    list, the run loops and the audit); the engine only gives it `ResolverAttach`, `ResolverSet` and `ResolverStatus` as it gives `EgressAttach`.
12. **Replacement of the agent without a gap.** *Recommendation:* measure in phase 0; do `SO_REUSEPORT` or descriptor handoff only if the gap exceeds
    one second. **Measured R17: 40 to 46 ms, so neither; `SO_REUSEPORT` would not even apply under stop-then-start.**
13. **Reverse records (PTR) for the peers' addresses.** *Recommendation:* phase 4, answered locally (never forwarded), for the addresses of
    the environment's own records only; programs such as `sshd` log by name.
14. **NetworkManager takeover for an isolated machine** (an NM drop-in with `dns=none`, then the plain file). *Recommendation:* phase 4, after the
    measurement (done, R20: feasible with `dns=none` and `nohook resolv.conf`); until then NetworkManager images are `not_covered` with the hosts fallback, and the docs say an isolated Fedora desktop image
    has names but no DNS for other names.
15. **Zone records for `isolation: none` machines.** The daemon's machine list for egress has only machines with an egress record. *Recommendation:*
    give the zone the Incus address of a `none` machine from the instance's state (in its own cache), only to other `none` machines of the
    environment, and none to `peers` or `alone` machines.
16. **A dummy network interface for non-isolated machines on systemd-resolved 255 to 257** (Ubuntu 24.04, Debian 13; **new, from phase 0**). Phase 0
    showed that only a link (not the global servers) can give a split resolver there (R4, R5), and `lo` is refused. The link is a dummy interface `weidns0`
    with one `/32` address (`198.18.57.1`), made through netlink by the agent, removed with the resolver; visible in `ip link`, needs the `dummy` kernel
    module on the host (autoloaded in every nested container here; **not measured on other hosts**). Resolved 258 and later need none (R6). The other
    choices are the hosts fallback only (aliases, subdomains and services do not resolve on those machines) or telling the person to move to a newer
    systemd. *Recommendation:* make the link (phase 1b), mark it, fall back to hosts when it cannot be made, and say so in the coverage line; never touch
    a link we did not make.
17. **Names with a dot and no zone suffix under resolved** (`api.web` for `api.web.<zone>`; **new, from phase 0**). Under resolved there is no `ndots`, resolved
    expands only a name with no dot, and Fedora's `nss-resolve` never expands one (`getent hosts api.web` finds nothing on Fedora 43; Debian 13 and Ubuntu
    24.04 find it because glibc tries the search list after the first NXDOMAIN, but the agent first sees `api.web.` as an outward question and, under
    `strict`, a person could be asked about it). Emulating the search in the agent (answer `api.web.` from `api.web.<zone>`) would shadow a real name
    whenever a machine is called like a top-level domain (`dev`, `app`, `test`). *Recommendation:* do not emulate; document that the full name
    `api.web.<zone>` is the form to use and that only the one-label name (`web`) is short; answer `api.web.` outward as any name (the daemon's judgement
    decides). Plain-file machines get `ndots:3` and need no such rule.

## Phase 0: what was measured (2026-12-28)

**Method.** A separate test environment (`INCUS_TEST_CONTAINER=wei-test-dnsspike test/incus/run.sh`: rootless podman, Incus 7.7, **unprivileged**
containers, one WSL2 kernel 6.6.87.2, no KVM), removed afterwards with `--down`. Images from the Incus image server: Debian 13 (systemd 257, glibc 2.41;
and a copy with resolved masked and a plain `resolv.conf`), Ubuntu 24.04 (systemd 255, glibc 2.39), Fedora 43 (systemd 258, glibc 2.42, `nss-resolve`),
Alpine 3.22 (musl 1.2.5, OpenRC, `dhcpcd`), Alpine 3.17's packages in a chroot (musl 1.2.3; the server has no 3.17 image), Rocky 9 (NetworkManager 1.54),
and Debian 13 with `network-manager` 1.52 installed. The tools were the images' own (`getent`, `curl`, Python, `dig`, `host`, `nslookup`, `ping`, busybox
`wget`, `resolvectl`, a JDK 21 `InetAddress`, Docker 26 from Debian) and a small Go client (cgo off, so its resolver reads `resolv.conf` itself). The
server was a throwaway pure-Go stub (about 250 lines on `golang.org/x/net/dns/dnsmessage`) that listens on `127.0.0.57:53` over UDP and TCP, logs every
query, and answers as told: other names with an address, NXDOMAIN, REFUSED, SERVFAIL, NOTIMP, no data or nothing; unsupported types the same way; with or
without OPT, EDE and SOA; truncation over 512 bytes; `SO_REUSEPORT` and socket activation. It and the other spikes were kept outside the repository.
The results below are what the images did; nothing in the product was changed.

| # | The question (was "not verified") | Measured | Decision |
|---|---|---|---|
| R1 | Can the agent bind `127.0.0.57:53` (UDP and TCP) in an unprivileged container, and does it coexist with resolved? Does `127.0.0.54` exist? | **Yes on all five images.** The container's root maps to uid 0 of a user namespace that owns its network namespace; no sysctl. Resolved 255, 257 and 258 listen on `127.0.0.53` and `127.0.0.54` (UDP and TCP) next to us. VMs not measured. | Unchanged. |
| R2 | `SetLinkDNSEx`, and which D-Bus calls exist | `SetLinkDNS`, `SetLinkDNSEx`, `SetLinkDomains`, `SetLinkDefaultRoute`, `RevertLink`, `SetLinkLLMNR` and the like exist on 255, 257 and 258. **There is no D-Bus call for the global servers or domains**; 258 adds only `GetDelegate` and `ListDelegates` (read only). | The isolated pointing must be the drop-in; D-Bus is only for links. |
| R3 | Isolated machine: does a global `DNS=127.0.0.57`, `Domains=<zone> ~.` win over a link that has DNS, a search domain and the default route? | **Yes on 255, 257 and 258.** Three lookups of `example.org` reached only us (answered NXDOMAIN by the stub; the card's server was never asked, and `tcpdump` on `eth0` saw nothing for them). **One leak**: a name that ends in the card's own search domain (`example.org.incus`, which glibc tries after a NODATA) went to the card's server. With the stub stopped the lookup failed in 10 ms ("Connection refused"), no fallback to the card's server. | Unchanged; an isolated machine's card must have no DNS and no search domain (the machines the daemon isolates have neither; **PROPOSED**: the agent puts a `warnings` line in the status when it sees one). |
| R4 | Non-isolated machine: does a global `DNS=127.0.0.57` with only `Domains=~wei.internal` split? | **No.** On 255, 257 and 258 **every** name was also sent to our server (6 stub lines for 3 lookups of `example.org`) and the answers raced; the real answer won only because the stub said NXDOMAIN. Our server would see every name of a machine that did not ask for isolation, and answer it. | **PROPOSED (changed)**: not used for non-isolated machines; see R5 and R6. |
| R5 | Can the server sit on a link (`lo`, or a dummy one)? | **`lo`: refused** ("Link lo is loopback device" for `SetLinkDNS`, `SetLinkDomains` and `SetLinkDefaultRoute`). **A dummy link works on 255, 257 and 258**: `DNS=127.0.0.57`, `Domains=~wei.internal`, default route off gave an exact split (0 stub lines for `example.org`, the zone answered). The link must be up and have a non-link-local, non-loopback address (`198.18.57.1/32` worked; link-local only, or `127.0.0.58`, gave "Current Scopes: none"). The settings **survived** `systemctl restart` of resolved (all three) and, on 257, stop/start and a link down/up, and were **lost when the link was deleted** (257). | **PROPOSED (changed)**: for 255 to 257 a link `weidns0` of our own (question 16). The claim "D-Bus settings are lost when resolved restarts" was wrong. |
| R6 | Is there a better way on newer systemd? | **Yes: DNS delegates (258).** `/etc/systemd/dns-delegate.d/wei.dns-delegate` with `[Delegate]`, `DNS=127.0.0.57`, `Domains=~wei.internal`, then `systemctl reload`: exact split on Fedora 43 (zone answered, 0 stub lines for `example.org`), the same after a restart. No interface. | **PROPOSED (changed)**: use it where `systemctl --version` says 258 or later. |
| R7 | Does applying and removing the drop-in need a restart? | On 257 `systemctl reload systemd-resolved` applied a new drop-in, **but after the file was deleted a reload left the old `Domains=` in force** (`resolvectl status` still showed `~.`). On 255 `reload` is "not applicable". | Always `restart`, to add and to remove (the isolated drop-in). Reload only for a delegate file (R6, measured to apply). |
| R8 | What does resolved need from our answers? | It sends an OPT (UDP size **65508** on 257) and wants one back: a server whose answers had none was marked "Verified feature level: UDP" and resolved stopped sending OPT until a restart (seen by accident with a stub that dropped the OPT, then on purpose). A server that does not answer is given up on after **21 s** (28 packets) and then marked **TCP**: it is asked over TCP from then on. | The resolver always echoes the OPT of a query (design says so); it clamps to 1232 whatever the client says; **the TCP listener is required**, not a courtesy. |
| R9 | REFUSED against NXDOMAIN, and what clients do (names of type A/AAAA) | See the table after this one. NXDOMAIN: immediate, two queries, no retry, everywhere. REFUSED: **glibc asks four times and says "Temporary failure in name resolution"; musl `getaddrinfo` waits 5 s** (10 s for `getent hosts`); Go "server misbehaving"; **resolved fails the lookup at once, does not mark the server faulty and keeps UDP+EDNS0, and the zone name still resolved afterwards** (the first draft's fear is wrong for resolved). SERVFAIL is retried by everyone (glibc 4 queries, resolved 6, musl 12 and 5 s). A held lookup: glibc gives up after 10 s, musl 5 s, Go 10 s, `dig` 5 s, resolved 21 s. **EDE**: `dig @127.0.0.57` shows "EDE: 15 (Blocked): (text)", but resolved (258) does not pass it on: `resolvectl`, `getent` and `dig @127.0.0.53` show only "not found". | **Decision 3 stands** (NXDOMAIN for a denied name and for `via none`); the EDE is for `dig @127.0.0.57` only; the held lookup is shorter than `hold_seconds` for every client (a later approval helps the next lookup). |
| R10 | Search domain and `ndots` | **Plain file** (glibc 2.41 and musl 1.2.5): `search <zone>` with `options ndots:3` resolves `web` and `api.web` with two queries; without `ndots`, glibc finds `api.web` after four queries (the absolute name first) and **musl does not find it at all**. External names with `ndots:3` cost two extra questions answered locally (free): `example.org` made four queries. **Resolved** (255, 257, 258 with the isolated drop-in): the zone is in the stub file's `search`; `getent hosts web` and `resolvectl query web` work; **`resolvectl query api.web` does not** (resolved expands only a name with no dot, and `ndots` is not ours to set in its file); `getent hosts api.web` works on Debian 13 and Ubuntu 24.04 (after the stub's NXDOMAIN for `api.web.`) and **finds nothing on Fedora 43** (`nss-resolve`). | `ndots:3` and `search` for plain files confirmed; resolved: question 17. |
| R11 | Unsupported types: REFUSED or something else | REFUSED: `dig`, `host`, `nslookup` print REFUSED; Go says "server misbehaving" after **two** queries; resolved fails that lookup at once; an A lookup of the same name worked afterwards (all clients). NXDOMAIN: clients say "not found / no such host", which is wrong for a name that exists, and Go does not retry. SERVFAIL and NOTIMP: Go and resolved retry. NOERROR with no data: "no TXT record" / "No answer", no retry, the most polite, but it hides the refusal from whoever debugs. | REFUSED stays for unsupported types (an explicit no). `HTTPS` answered empty is fine (`dig` NOERROR). |
| R12 | The agent is down or restarting: what does a lookup do? | Nothing listening on `127.0.0.57`: glibc 2.41 (`getent`, `ping`, `curl`, Python), Go, `dig`, `nslookup`: **within 10 ms**; resolved (isolated drop-in): 10 ms, "Connection refused", no fallback. **musl `getaddrinfo` (`getent`, Python, `ping`, `wget`): 5 s** (10 s for `getent hosts`), because it ignores the ICMP error; musl's `curl` (c-ares) fails at once. | "Fails at once in glibc and musl" corrected in the text above (musl waits 5 s). |
| R13 | glibc and musl protocol behaviour | **Two `nameserver` lines**: glibc asked only the first (2 queries, 0 to the second); musl 1.2.5 and 1.2.3 asked **both** (2 and 2). **OPT**: neither glibc by default nor any musl sends one; glibc with `options edns0` sends size 1200. **Truncation** (a 673-byte answer of 40 addresses, TC set over UDP): glibc and musl 1.2.5 retried over TCP and got all 40; **musl 1.2.3 returned no address at all**. | One `nameserver` line; answers under 512 bytes with at most 8 addresses (musl 1.2.3 is the reason); the TCP listener stays. |
| R14 | Caching and the SOA | **Resolved caches nothing from a loopback server**: with `Cache=yes`, a positive answer with TTL 5 and a negative one (with a SOA of minimum 5, and without any SOA) were asked again at every try (the positive one at t=0, 2, 4, 7 and 12 s, the negative ones up to t=70 s; on 255, 257 and 258), "Cache Hits: 0, Cache Size: 0". **A JDK 21** cached a positive answer for 30 s whatever the 5 s TTL (queries at t=0 and t=30 only) and a negative answer for 10 s. | The TTLs and the SOA matter only to clients that cache (JVMs); `Cache=no` is not needed for resolved but costs nothing. The design's "five seconds" holds for no client measured except Java's rules above. |
| R15 | `route_localnet` and martian handling of a packet to `127.0.0.57` on a card | A frame built by hand (Ethernet, IP destination `127.0.0.57`, UDP/53, the machine's MAC) sent from a peer on the bridge: **never reached the listener with `route_localnet=0` (the default on all five images; the frames were tried on one pair of machines)**; with `route_localnet=1` on the card **all three frames arrived** and were answered. | The threat-model row holds by default. **PROPOSED (new)**: the resolver answers only a source address that is loopback or one of the machine's own, so that software which sets `route_localnet=1` (kube-proxy) does not open the resolver to the bridge (a peer could launder lookups under this machine's approvals). Not measured with kube-proxy itself. |
| R16 | Can a local user call the agent's API? | The current build (`wei-agent serve`) in a container: `/run/wei-agent` is 0700 and the socket 0600 (root); as `nobody` the connection failed with "Permission denied"; with the directory loosened to 0755 and the socket to 0666 the `credListener` reset the connection and logged "rejected connection from another user". | Holds. (A hostile *root* is the threat model's other case.) |
| R17 | The gap when the agent is replaced (question 12) | In a Debian 13 container with the stub as a systemd service, a query every 2 ms (UDP, and TCP every tenth): **`systemctl restart`, three times: the longest run of failures was 46 ms** (22 UDP and 2 TCP failures, "connection refused", all at once). With `SO_REUSEPORT` in both: the same (40 ms; the old one is stopped before the new one starts). New process started with `SO_REUSEPORT` **before** the old one stopped: **one** lost UDP packet in 4549 (a timeout). **systemd socket activation: 0 failures in 4554 UDP and 456 TCP across three restarts.** A kill -9 and a start: 45 ms. A real lookup loop (`getent`, no pause) over six restarts of the stub on glibc: 1348 lookups, **1 failed in 2 ms and 1 took 5.01 s**; on Alpine 2238 lookups, none hit the gap. | **PROPOSED**: no `SO_REUSEPORT`, no handoff; the gap is under 50 ms; a lookup that falls in it fails at once or waits one library timeout. Socket activation is an option on systemd later. Question 12 closed. |
| R18 | Does `golang.org/x/net/dns/dnsmessage` pass the libc-free rule? | `go list -deps` with the criterion of `cmd/wei-agent/libcfree_test.go` (no cgo files, no `.syso`, no `runtime/cgo`) on a program that imports it: **clean for linux/amd64, linux/arm64 and windows/amd64**; the static binary has no interpreter. | Allowed in the agent. (The real test runs on `cmd/wei-agent` once phase 1 imports it.) |
| R19 | Docker inside a machine (question 7) | Docker 26 (Debian 13), host `resolv.conf` `nameserver 127.0.0.57`. **Default bridge**: the container got `8.8.8.8` and `8.8.4.4` ("Used default nameservers"), and the zone name was NXDOMAIN. **User-defined network**: `127.0.0.11` with "ExtServers: [host(127.0.0.57)]", the zone name **resolved** and our server saw it from `127.0.0.1` (the host's namespace). **`--network host`**: resolved. On a resolved host (`/etc/resolv.conf` is the stub `127.0.0.53`): Docker took `/run/systemd/resolve/resolv.conf` (the loopback server dropped, the card's server kept) for the default bridge, and `host(127.0.0.53)` for a user-defined network, where the zone name resolved and another name was judged by our stub. | **PROPOSED (changed)**: containers are `partly` covered (user-defined networks and host networking yes, default bridge no); see question 7. |
| R20 | Who rewrites `/etc/resolv.conf` (NetworkManager, dhcpcd)? | Debian 13, NM 1.52, defaults (it wrote no `resolv.conf` of its own there): **left a plain file it had not written alone** through `connection up`, a restart and a link flap. NM 1.52 with `rc-manager=file`, and Rocky 9 (NM 1.54, which writes the file itself): **overwrote ours at the next `connection up` and at restart**; not at `device reapply` (no DNS change) or, in this run, at a link flap; **`dns=none` in `/etc/NetworkManager/conf.d/` kept ours through all three.** Alpine `dhcpcd`: **overwrote ours at a rebind and at a restart**; `nohook resolv.conf` in `/etc/dhcpcd.conf` kept it. | Phase 4's takeover is feasible with a marked NM or dhcpcd file; the agent's displacement watcher is needed on these images. |
| R21 | Does the first-draft probe work through resolved? | A Go program with cgo off, resolving through the stub `127.0.0.53` with our drop-in: `wei-probe.<zone>` and the zone name resolved (5 ms and 0 ms), `web` resolved by the search domain, `example.org` NXDOMAIN. | The probe design holds. |
| R22 | Unverified, now closed or still open | Closed: `127.0.0.54` (R1), `SetLinkDNSEx` (R2), the guest's local users (R16), `dnsmessage` (R18), Docker's loopback use (R19), JVM caching (R14), NM rewriting (R20), musl's TCP retry, parallel servers and no OPT (R13), martians (R15). Still open: the list in "What was and was not verified". | |

**R9, the clients' answers to a name (A and AAAA) the server refuses.** "q" is the number of queries our server saw for one lookup; times are the
lookup's total.

| Server says | glibc 2.41 (`getent`, `ping`, `curl`, Python) | musl 1.2.5 (`getent`, `ping`, `wget`, Python) | Go (cgo off) | `dig` | resolved (255, 257, 258) |
|---|---|---|---|---|---|
| NXDOMAIN | at once, q=2, "Name or service not known" | at once, q=2, "bad address" | at once, q=2, "no such host" | NXDOMAIN | at once, "not found" |
| REFUSED | at once, **q=4**, "Temporary failure in name resolution" | **5 s** (`getent hosts` 10 s), q=4 | at once, q=4, "server misbehaving" | prints REFUSED | **at once**, q=2, "REFUSED"; server kept |
| SERVFAIL | at once, q=4, "Temporary failure" | **5 s, q=12** (`getent hosts` 10 s) | at once, q=4 | prints SERVFAIL | at once, **q=6**, "SERVFAIL"; server kept |
| no answer at all | **10 s** (`getent hosts` 20 s), q=4 | **5 s** (`getent hosts` 10 s), q=4 | 10 s | 5 s (15 s by default) | **21 s**, q=28, then the server is marked TCP |
| nothing listening | at once | **5 s** (`getent hosts` 10 s); musl's `curl` at once | at once | at once ("connection refused") | at once |

musl's `curl` (c-ares) behaves like Go, not like musl's `getaddrinfo`. The `nslookup` on Alpine was bind's (bind-tools), not busybox's.

**Where this leaves the pointing.** Isolated machine, resolved: the global drop-in (R3, R7). Isolated machine, plain file: the marked file with one
`nameserver`, `search <zone>`, `ndots:3` (R10, R13). Non-isolated machine: delegate file on 258 and later (R6), a link `weidns0` on 255 to 257 (R5, question
16), the hosts fallback otherwise. Never the global servers for a non-isolated machine (R4).

## What was and was not verified

Read in code (2026-12-28): everything under "What there is today", the `Script` of `internal/isolate`, `dest.CheckName`, the mux frame limits, the
egress control session in the host client and the engine, `incusengine.guestNetwork` and `peerHosts`, `ReservedRelayNames`, the status types
(`EgressMachine`, `EgressCACoverage`), the audit kinds, the Windows DNS setter.

**Measured in phase 0 (2026-12-28):** everything under "Phase 0: what was measured" (R1 to R22).

**Still not verified:**
- every Windows statement (Dnscache, port 53, NRPT, `netsh`, the Windows transparent path);
- virtual machines (the podman target has no KVM; every result is from unprivileged containers of Incus 7.7 on one WSL2 kernel, so the `dummy` module, `ip_unprivileged_port_start` and the kernel's martian handling are **not measured on other kernels**);
- Docker's default bridge under the real isolation firewall, Podman and k3s pods, and whether kube-proxy's `route_localnet=1` reaches `127.0.0.57` (it does by the measured sysctl effect, R15; the software itself was not run);
- Arch, Debian 12, openSUSE, Fedora/Ubuntu *desktop* images with NetworkManager and resolved together; Node, Python's own resolvers, browsers; musl newer than 1.2.5;
- the SOA's effect on any client that caches (only resolved and a JVM were measured, R14);
- that the engine's cache has the address of a `none` machine (read in code: it does not);
- every number marked "proposal" (rates, budgets, caps, TTLs, the 1 s push target) and the file names and types of the parts that do not exist yet.

## The owner's answers (2026-12-28)

"I'd follow the recommendations for the DNS resolver design": all 15 open questions as recommended. Next: phase 0 (measuring on real
images) once the podman harness is free, then phase 1.

**Phase 0 done (2026-12-28).** The measurements are in "Phase 0: what was measured". Decisions that changed (all PROPOSED, to confirm): non-isolated
machines on resolved get a delegate file (258 and later) or a link of our own (255 to 257), not global servers; no `SO_REUSEPORT` or descriptor handoff on
replacement; the resolver checks the source address; containers are `partly` covered. New questions 16 and 17. Next: the owner's answers to those, then
phase 1.

## As built: phase 1 (2026-12-28)

What was built, where, and the decisions that are new (PROPOSED: the owner confirms them). Capability `resolver/1`; the agent's types are in
`internal/agent/api/resolver.go`, the OpenAPI schemas `EgressResolver` and `EgressResolverCounters` (field `resolver` of `EgressMachine`).

**In the agent** (`internal/agent/guest/`): `resolver_dns.go` is a DNS server written by hand (no library in the agent; the tests use `dnsmessage` as an
independent codec and a fuzz test): UDP and TCP on `127.0.0.57:53`, one question, at most one OPT, no compression pointers in a question, answers of 512
bytes at most (1232 with an OPT; over that, TC with a trimmed answer), the type table of "Query types", 1000 queries a second with a burst of 2000 for the
whole server, 8 TCP connections with 10 s idle. `resolver.go` is the manager: it validates a pushed configuration (refusing with the name of the field),
keeps it in `resolver.json` (so a restarted agent answers at once, before it has looked at the machine), starts the server, points the machine
(`resolver_point_unix.go`), probes (a lookup of `wei-probe.<zone>` through the machine's own `resolv.conf`, four tries), writes the hosts fallback
(marker `# wei-resolver`, only the records that carry `hosts`) while the resolver does not cover the machine, and re-checks every 30 s (this was phase 4's
work; it is here because a resolved that is not up when the agent starts, or a `resolv.conf` that something rewrote, would otherwise stay wrong). Windows:
no resolver, no capability. A relay's host name (the gossip plugin's `gossip.<zone>`) is answered by the resolver (127.0.0.1) and its `/etc/hosts` line is
written only while the resolver does not cover the machine.

**Pointing** (as measured in phase 0): isolated machines with systemd-resolved get the drop-in and a **restart**; with a plain `resolv.conf` a file of ours
(`nameserver`, `search <zone>`, `options ndots:3`) with the old one kept byte for byte; a link the agent does not know is left alone (`fallback`). Non-isolated
machines get the delegate file and a **reload** on resolved 258 or later (a restart on removal: not measured, see "Unproven"); resolved 255 to 257 and
everything else gets the hosts fallback only (no `weidns0`: phase 1b, below, adds it). Names with a dot under resolved are not emulated (question 17): the full name
`api.web.<zone>` is documented as the way that always works.

**In the daemon** (`internal/egress/resolver.go`): a loop of 1 s over the engine's machines (`engine.Resolverer`: `ResolverMachines`, `ResolverSet`,
`ResolverStatus`, `ResolverRemove`; the Incus engine builds the list from its cache, with the isolated address the daemon chose for `peers` machines and the
address Incus gave for non-isolated ones, never an address a guest said). `ResolverConfigFor` computes one machine's configuration: itself and the machines it
can reach on its network (`peers` with `peers`, not-isolated with not-isolated, `alone`: none), the grants' names for those machines (exact), up to 1024
records. A hash of the configuration without its generation decides whether to push; the generation is `max(previous + 1, unix time)`, so it is the SOA serial
and only grows, also across a restart of the daemon. Every 15 s each machine's status is asked; an agent that lost its resolver (state `off`, another
generation) is set again. A machine on the transparent way out is **not** given a resolver and one that had it is told to remove it, once: its DNS stays the
gateway's, and the hosts block of its network configuration stays (the daemon omits `Hosts` only when the agent has `resolver/1` and the machine is not on
the transparent way out). An old agent, or Windows, shows `unsupported`.

**What a person sees**: `EgressMachine.resolver` (state `ok`, `fallback`, `pending`, `stopped`, `down`, `off`, `unsupported`; mode, listen, pointed, verified,
generation, records, the agent's coverage text and counters); `wei egress status` prints it; the web page shows it (`EnvEgress.tsx`). A machine that is not
isolated is in `GET .../machines/{machine}/egress`, not in the environment's `machines` list (that list stays the isolated machines, so nothing that counts them
changes).

**Audit** (decision, PROPOSED): no control session in phase 1, so the daemon does not see names. It reads the agent's counters when it asks for the status,
and writes one aggregated `refuse` line per machine and minute ("names outside the environment's zone were answered NXDOMAIN ..., with the count") from the
change of `counters.outward`. A name-by-name audit is phase 2.

**Phase 0's PROPOSED changes relied on**: only loopback and own-address sources are answered (R15); resolved is restarted when the drop-in is applied or removed
(R7) and reloaded when the delegate file is applied (R6; the removal by restart is unmeasured); NXDOMAIN, not REFUSED, for names outside the zone, with EDE 15 (R9);
512 bytes without an OPT (R13); a TCP listener (R12); no `SO_REUSEPORT` or handoff (R17); one `nameserver` line (R14); no emulation of search for dotted names
(question 17); no `weidns0` (question 16, phase 1b).

**New findings and decisions in phase 1:**

1. **systemd-resolved does not use its global servers on a machine with no link besides `lo`** (an `alone` machine: no card). Every lookup through the stub
   is SERVFAIL ("network is down"), whatever the drop-in says (resolved's global scope needs a routable link). Found on the podman target (Debian 13, resolved
   257): `alone` machines stayed `fallback` for the whole run. Decision: when `resolv.conf` links into resolved's files and the machine has no up interface with an
   address besides the loopback, the agent replaces the link by a file of its own (`resolv.conf.wei-orig-link` keeps where it pointed) and puts the link back
   on removal. A unit test with a seam (`routableLink`) stands for the machine; the podman scenario `egress_resolver_zone` is the evidence.
2. A machine with an address-less identity (`alone`) has no record of its own: its own name is NXDOMAIN too (a record needs an address; the agent refuses one without).
3. The short name of a peer (`db`) on a machine on resolved resolves through the search domain that the drop-in sets (`Domains=<zone> ~.`), so the old behaviour (hosts
   lines) is kept without them.
4. The environment's zone label is cut to 24 characters (`machine.Zone`): the scenarios' helper `zone_of` does the same.
5. The `Docker default bridge` caveat is part of the coverage text and of `docs/egress.md`.

**Unproven** (not run, or run only against a fake): resolved 258 or later (the delegate file: the test images have 257; the unit tests use a fake `systemctl`);
the hosts fallback on a real non-isolated machine under every image except Debian 13; NetworkManager and `dhcpcd` machines (left alone: `fallback`); Fedora, Rocky,
Alpine and Ubuntu for the whole of phase 1 (phase 0 measured their pointing, the phase 1 code was run on the Debian box only); a restart of the agent while resolved
runs; the 1000 queries a second limit under a real flood; Windows; virtual machines; IPv6 loopback; the removal of the delegate file by restart.


### The owner's answer on question 17 (2026-12-28)

"Don't expand." The agent does not emulate the search list for dotted names: only the one-label name (`web`) is short, a subdomain needs the full
name (`api.web.<zone>`), and `api.web.` is an outward name like any other. Question 16 and phase 1's three proposed decisions are still open.

**Why resolved refuses loopback (read in systemd's source, `main`, 2026-12-28).** `verify_unmanaged_link()` in `src/resolve/resolved-link-bus.c`
returns `BUS_ERROR_LINK_BUSY`, "Link %s is loopback device.", when the link has `IFF_LOOPBACK`, before its "is managed" check; every per-link setter
calls it (DNS, domains, default route, LLMNR, mDNS, DNSSEC, DNS over TLS, revert). Separately, `link_relevant()` in `resolved-link.c` gives a link
no scope when it has `IFF_LOOPBACK` or `IFF_DORMANT`, lacks `IFF_UP|IFF_LOWER_UP` or carrier, or has no address better than link-local for unicast
(a `127.x` address has host scope): that is R5's "Current Scopes: none" for `127.0.0.58` or a link-local address. No comment or commit we could find
gives the reason; our reading is that per-link DNS means "servers reached through this link", which loopback is not. So a link other than `lo`, up,
with a routable address, is the only way on 255 to 257: question 16 stands as asked.

### The owner's answer on question 16 (2026-12-28)

"I'd follow the recommendation": phase 1b makes the dummy link `weidns0` for non-isolated machines on resolved 255 to 257, marked as ours, falls back
to the hosts file when it can't be made and says so in the coverage line, and never touches a link we did not make.

## As built: phase 1b (2026-12-28)

What was built (the owner accepted question 16 as recommended): for a machine that is **not isolated** on systemd-resolved **255 to 257**, the agent makes a dummy
interface `weidns0` and routes `~wei.internal` to the resolver through it. Files: `internal/agent/guest/resolver_link.go` (the decision and the two seams, `linkNet` for
netlink and `resolvedBus` for D-Bus), `resolver_link_linux.go` (the real sides: `github.com/vishvananda/netlink`, which the agent already used for its routes and its tun
interface, pure Go, so `libcfree_test.go` stays green; and the agent's own D-Bus client), `resolver_link_other.go` (no link off Linux), the `case` in
`resolver_point_unix.go`, and `linkDNSCalls` in `link_dns_linux.go` (the D-Bus calls as a list, so a test can read them). Resolved 258 and later keep the delegate file;
isolated machines are unchanged and drop a `weidns0` of ours if an earlier mode made one.

- **The link**: `weidns0`, type dummy, address `198.18.57.1/32`, up. Resolved is told over D-Bus `SetLinkDNS` (`127.0.0.57`), `SetLinkDomains` (`~wei.internal`, routing
  only), `SetLinkDefaultRoute` off, and DNSOverTLS, DNSSEC, LLMNR, mDNS `no` for the link (the call list of the tailnet's link, reused).
- **The mark** is the interface alias `wei-agent resolver link` (`ip link show weidns0`). A link named `weidns0` is ours only if it is a dummy **and** has that alias; any
  other is never changed, brought up, given an address or deleted, and the machine gets the hosts fallback with the reason ("an interface named weidns0 exists that the
  agent did not make"). The mark lives in the kernel with the link, so there is no state file to lose.
- **Found on the real kernel (WSL 6.6), not in the library's documentation:** an alias in the message that makes a link is **ignored** (`LinkAdd` with `Alias` set made a link with
  none), so the alias is set by a second message. A crash between the two would leave a pristine `weidns0` that no mark vouches for, so the agent writes a note
  (`resolver-link.pending` in its state directory) before making the link and removes it after the alias is set; a dummy named `weidns0` that has no alias, is down, has
  no address **and** is met with that note is adopted (the alias is set), and nothing else is. The unit tests (`resolver_link_test.go`: the fake keeps the same order of
  calls, adoption only with the note, a failed alias deletes the new link) and a netlink test in a user and network namespace of its own (`resolver_link_linux_test.go`;
  it asserts the kernel's behaviour, an empty alias after the link is made) are the fake and the test the rule asks for.
- **When it can't be made** (no dummy module: the error text "not supported"; no `CAP_NET_ADMIN`: "operation not permitted"; `198.18.57.1` is another interface's; a foreign
  `weidns0`; resolved is not on the bus) the pointing says `not set`, the manager goes to the hosts fallback (as phase 1 did on 255 to 257), the agent's warning is
  `the agent's link weidns0 could not be made: <reason>` (which is what the daemon's `resolver.reason` shows, first), and the coverage line `systemd-resolved` (not covered)
  carries the longer text. The 30 s re-check tries again. Systemd older than 255 (not measured) and a system that can't make links at all give the fallback with a
  coverage line that says so.
- **Healing**: the 30 s re-check calls `ensure` again: a deleted link is made again, a link that was brought down or lost its address is repaired, and resolved is told
  again when the link has a **new index or resolved's bus name has a new owner** (`GetNameOwner`, which changes with every restart of resolved). R5 measured that the settings
  survive a restart, so this is a guard, not a need: one D-Bus call a pass when nothing changed.
- **Removal**: `unpoint`, a change of mode (to isolated), systemd 258 or later, or no resolved: `RevertLink`, then the link is deleted, only if it is ours.
- **The source check**: resolved's questions to `127.0.0.57` through `weidns0` could come from `198.18.57.1`; the agent's list of own addresses is cached for 5 s, so it is
  dropped after each pointing (`ownAddrs.reset`). Not shown to matter: `foreign_source` stayed 0 in the scenario on both images.

**Decisions (PROPOSED, for the owner to confirm):**
1. The routing domain is `~wei.internal`, **the same as the delegate file's**, not `~<zone>`: names of another environment's zone then never leave the machine to the person's DNS
   (the agent answers them NXDOMAIN, as it does for the delegate), and one route is easier to explain. A narrower `~<zone>` is a one-line change of `ensure`.
2. Mark by alias plus the pending note (above), not by a state file alone: the kernel keeps the alias with the link, whichever way the agent stopped.
3. If resolved refuses the settings after the link was made, the link **stays** (the next pass tries again); the status says why. It is removed only with the resolver.
4. Systemd 255 to 257 only, as measured: 252 and 254 (Debian 12; Ubuntu 22.04 has 249) get the hosts fallback with a reason. Say if you want the link tried there.

**Evidence (podman target, Incus 7.7, unprivileged containers, WSL2 kernel 6.6.87.2):** `egress_resolver_link` (new; Debian 13, systemd 257, and Ubuntu 24.04, systemd 255): the
coverage line names `weidns0` and `ip link`; `ip link show weidns0` has the alias and `UP`, the address is `198.18.57.1/32`; `resolvectl status weidns0` shows `127.0.0.57`,
`~wei.internal` and no default route (`-DefaultRoute` on 255, `Default Route: no` on 257); no drop-in, no delegate, `/etc/resolv.conf` still the stub; own name, a peer's and a
subdomain resolve by `getent` and `resolvectl`; `example.org` and others leave the agent's `outward` counter at 0 and `foreign_source` at 0; a deleted link is made again and
works; `systemctl restart systemd-resolved` and the zone still resolves; `DELETE /v1/resolver` removes the link at once (`Device "weidns0" does not exist`) and the daemon sets
it again; a `weidns0` made by hand (no alias, down, no address) is untouched, the machine is `fallback` with the reason, `/etc/hosts` resolves the peer, and deleting that interface
lets the agent make its own and the machine is `ok`. `egress_resolver_zone` and `egress_resolver_system` pass on the podman target with the same build (the first run of the
second failed in Incus's image cache, `mkdir /var/cache/incus/...: file exists`, the known race of three machines made at once; it passed alone).

**Unproven:** a host kernel without the dummy module (only the error text and the fake are tested), a network manager that takes dummy links (NetworkManager, networkd with a
catch-all `.network` file: not run), virtual machines, Debian 12 and Ubuntu 22.04, a restart of the agent in the moment between the two netlink messages.

### The owner's answer on phase 1's and 1b's proposed decisions (2026-12-28)

"Sounds good": all eight accepted as built. Phase 1: the counter-only audit until phase 2; the agent's own `resolv.conf` on a machine with no link
besides `lo`; no record (and so NXDOMAIN) for a machine with no address; non-isolated machines' resolver state only on the machine's own egress view
(the environment's list may show it later, in TODO). Phase 1b: `~wei.internal` as the routing domain; the mark by alias plus the pending note; the
link stays when resolved refuses the settings; systemd 255 to 257 only. Asked whether a SOCKS5h-only proxy would make the link unneeded: no, the link
is for non-isolated machines, which use no proxy, and the HTTP proxy already resolves names on the host as SOCKS5h does.

## As built: phase 2 (2026-12-28)

What was built: every other name of an isolated machine goes to the daemon, which judges it by the egress rules exactly as the gateway's DNS does; transparent and proxy
machines are pointed at the agent; the gateway DNS still runs, unused by a machine whose agent has `resolver/1` (phase 3 removes it).

**The channel.** `GET /v1/resolver/control` with `Upgrade: wei-resolver/1` (`hResolverControl` in `internal/agent/guest/resolver.go`; 409 when there is no resolver or it is
not in mode `all`; 404 on an older agent, which the host client maps to `ErrAgentTooOld`) turns the connection into a nested mux session. The daemon dials it (the identity of a
question is the session it dialled: `env` and `machine` are never in the question) and is the mux server; the agent is the client and opens **one stream per outward question,
target `dns`**. The stream is one JSON line each way: question `{"name","type","dropped"}` (at most 1 KiB), answer `{"rcode","addrs","ede","why","drop"}` (at most 4 KiB).
Both are strict (unknown fields, a second value, a wrong type, a control byte in `why`, rcode other than 0, 2, 3, 5, EDE other than 0, 15, 18, 23: refused, naming the field).
The daemon never parses a guest's DNS message: the agent sends a name and a type number. The host finishes its side and waits for the agent's fin before it closes
(the stream's `Close` sends a reset unless both fins were seen, and a reset drops unread data: found in the first run).

**The agent** (`resolver_forward.go`): `forwarder` keeps the session, a map of flights (identical `name/type` questions in flight join one stream; **no cache of answers**),
a bucket of 50/s with a burst of 100, at most 24 streams in flight and 256 waiting questions. Over a limit the question is **dropped** (UDP: no answer; TCP: closed) and counted
into the `dropped` of the next line, so the daemon's log says how many were lost. With no session it waits up to 1 s for one, then answers SERVFAIL with EDE 23 "wei: the host is not attached".
It waits for an answer the hold time plus 5 s. A name with no dot or that `dest.CheckName` refuses (an underscore, a bad hyphen, a numeric last label) is NXDOMAIN at the agent; type 0 is REFUSED;
every other type number is **forwarded**, so the daemon sees and logs a TXT. The reply is built from the line: TTL 60, at most 8 addresses, only the family asked, a root SOA on a negative answer,
the EDE only when the query had an OPT.

**The daemon** (`internal/egress/resolve.go`): `ServeResolver` accepts streams; `resolveQuestion` checks in this order: the fields (a bad name is NXDOMAIN as at the gateway, the others REFUSED
naming the field), `dropped` (one aggregated `limit` line), the per-machine bucket (50/s, burst 100: `drop`), the type table (A, AAAA, CNAME, HTTPS, SVCB are judged, anything else is REFUSED, EDE 18, and a `refuse` line
names the type), `noWayOut` (the machine's way is not proxy or transparent, or egress is off: NXDOMAIN, EDE 15 "wei: this machine has no way out (...)", **and a `refuse` line that names the name**), a single label (NXDOMAIN), the
cap of 32 questions in flight per machine (REFUSED), and then **`lookupWhy`**, the function the gateway's DNS now calls too: the rules, `dns_gate`, the question to a person (the lookup waits the hold time), the
never-reachable refusal, the ring `names.Record`. The parity test (`TestTheQuestionIsJudgedAsTheGatewaysDNSJudgesIt`) sends 29 names, both gates, to the gateway (UDP and TCP) and to `ResolveFor`, and compares rcode and addresses.
When the agent resets the stream (its wait is over) the lookup ends and the question to the person **stays** until its hold time, as a connection's does: the decision is the next lookup's answer.

**The loop** (`resolver.go`): a control loop for each machine whose resolver is in mode `all`, started once the config is set; it is cancelled when the machine stops, its ID changes or it leaves the list, and it attaches
again after one second when the session ends. The new state `away` (provapi `ResolverAway`) says the resolver is ok or in fallback but the session is not attached. A host with no `ResolverAttacher` has no session.
The first question can arrive before the service has looked at the machine (the resolver loop and the reconcile loop are separate): the stream handler kicks the reconcile and waits up to 3 s (found by the fake scenario; the unit
test of it is the scenario).

**Moving the machines.** `wantResolver` gives every isolated machine mode `all`; `Outward` is `none`, `proxy` or `transparent`; `Hold` is `egress.hold_seconds` (0..3600). In `guestNetwork`, a transparent machine whose agent has
`CapResolver` is no longer given `DNS = gateway`, and `servedByResolver` is true for any agent with `CapResolver`, so no Hosts block is sent either (the resolver has the records). An agent without `CapResolver` (Windows today) keeps
both. The pointing code already replaces a file that carries the old transparent marker. The gateway's UDP and TCP DNS, its firewall redirect and `wei-isolate` are untouched.

**Removed:** phase 1's counter-only `refuse` line (the `counters.outward` delta); the `remove` branch of the transparent case in the loop. The counter `outward` now counts every question the agent had for the host (including the ones it answered locally as not-looked-up), and `forwarded`, `coalesced`, `daemon_away`, `held` are new (OpenAPI `EgressResolverCounters`).

**Decisions (PROPOSED, for the owner to confirm):**
1. **The capability stays `resolver/1`** (nothing is released, so no `resolver/2`); a 404 on the control route is "too old".
2. **`via none` is audited name by name**: the agent forwards the question, the daemon answers NXDOMAIN with EDE 15 and writes the `refuse` line. The alternative (the agent answers locally and counts) was phase 1's and loses the names.
3. **When the daemon is away the answer is SERVFAIL with EDE 23, in every mode, `via none` too** (the agent cannot know it would have said NXDOMAIN); the machine's state is `away`.
4. **Any type is forwarded**; the daemon refuses (EDE 18) and logs what it does not carry. The agent only answers locally what can never be looked up (no dot, `CheckName`, type 0).
5. **`drop` in the answer** for a rate-limited lookup, so the agent stays silent as the gateway did.
6. **The mute (new numbers): 1000 refusals by a machine's bucket within 10 s mute its lookups for 1 minute**, with one aggregated `limit` line. It lives in the bucket, so **it applies to the gateway path too**.
7. **EDE codes {0, 15, 18, 23}** only (0 other, 15 blocked, 18 prohibited, 23 network error), and the words are the host's, printable ASCII, at most 160 bytes.
8. **`away` as a host state** and **`hold_seconds` in `ResolverConfig`**: the agent needs the hold time to know how long to wait.
9. **The transparent machine's engine gives no `DNS` to an agent that has `resolver/1`**, and no hosts block.
10. **A question that the agent gave up on stays for the person** (until its hold time) instead of being withdrawn: a library that retries meets the decision.

**Evidence.** Unit: `internal/egress/resolve_test.go` (parity table, held lookup, give-up, stream protocol, hostile lines closing the session at 100, via none and its log line, limits and the mute with a fake clock, the 32 cap), `resolver_test.go`
(the loop: away, attach, attach again, session ends, machine gone), `internal/agent/guest/resolver_forward_test.go` and `resolver_control_test.go` (the engine over a fake asker; the forwarder over real mux sessions: line format, coalescing,
held, bucket, 24 streams, drops told, away, session ends, hold timeout, bad lines, replacement; the route), `internal/agent/api/resolver_stream_test.go`, fuzz of the question line and the answer line (api) and of the answer line through
`fill` and `build` into a real parser (guest, 1.1 million inputs, no failure), and the incusengine tests for no DNS and no hosts. Scenario: `egress_resolver_outward` (fake and podman). **Podman (Incus 7.7, 2026-12-28):** `egress_resolver_outward`, `egress_resolver_zone`, `egress_resolver_system`, `egress_resolver_link`, `egress_transparent_dns`,
`egress_transparent_basic`, `egress_transparent_noescape`, `egress_transparent_spoof`, `isolate_peers`, `certs_internal_zone`, `egress_inspect_transparent`, `egress_cap` pass (the first run of `isolate_peers` failed in an infrastructure error, "Lost connection to the event listener" after a 6-minute `up`, and passed in 25 s on the next).
`egress_transparent_basic` and `egress_transparent_dns` were changed: the machine's resolver is now `127.0.0.57`, not the gateway.

**Unproven:** the limits against a real flood from a program (only the unit tests and the fake clock); the 24-stream and 256-waiter caps with a real person holding questions for minutes; a machine whose agent restarts with a question held.

### The owner's answer on phase 2's proposed decisions (2026-12-28)

"I'd follow the recommendations": phase 2's 10 proposed decisions are accepted as built.

### The owner's answer on when phase 3 comes (2026-12-29)

"I'd follow the recommendations": phase 3 (the gateway's DNS port goes away) waits for Windows phase 5a, so Windows transparent machines keep their DNS.

## As built: phase 5a (2026-12-29)

What was built: the Windows agent runs the same platform-neutral resolver (`resolver.go`, `resolver_dns.go`, `resolver_forward.go`) on `127.0.0.57:53`, says `resolver/1`, and for an
**isolated** machine (mode `all`) sets the DNS server of its managed interfaces to `127.0.0.57` with `netsh`, in place of the gateway. **Nothing of it has run on Windows**: the unit
tests use fakes of netsh, ipconfig, the system's lookup and the hosts file, and `GOOS=windows go vet`, `go build` and `go test -c` of `cmd/wei-agent` and `internal/agent/...` are the only
checks the real parts have had. Phase 5b (NRPT) is **not** built.

**Files** (`internal/agent/guest/` unless said): `resolver_win.go` (no build tag, so its tests run on Linux: `winPointer`, `resolverNet`, `dnsOutcome`); `resolver_point_windows.go` (the real parts:
the capability `resolver/1`, `ipconfig /flushdns` from the system folder, the system's lookup through `net.DefaultResolver` with network `ip4`, which on Windows is `GetAddrInfoW` and so the DNS Client
service; `newResolverPointer` used to return nil); `resolver.go` (optional methods a pointer may have: `unsupported`, `probe`, `hostsTarget`, `hasContainers`; `pointsAtResolver`, which now includes
`netsh`; `listenProblem`, which knows the Windows texts of "in use", "no permission" and "not an address"); `winnet_dns.go` (`reconcileWindowsDNS`, moved out of `network_windows.go` so a test reaches it);
`network.go` (`netState.ResolverDNS`, `dnsWanted`); `network_windows.go` (`setResolverDNS`, `interfacesByMAC`, the status's `DNS` field stays about what the host sent); `hosts.go`
(`UpdateResolverHostsBlockEOL`: the fallback lines take the file's line ends, CRLF on Windows); `server.go` (gives the pointer the network manager); `api/resolver.go` (`ResolverPointedNetsh = "netsh"`); `api/openapi.yaml`
(the `pointed` and `unsupported` texts; `npm run gen`); the fake agent of `incustest` (a Windows agent has `resolver/1`, and refuses mode `zone`); docs (`docs/egress.md`, `docs/guest-agent.md`, `docs/windows.md`).
Tests: `resolver_win_test.go`, `winnet_dns_test.go` (`TestTheInterfacesGetTheResolversOfTheHostOrTheAgentsOwn...`), `incusengine/resolver_test.go`.

**How it works.**
- **One owner of the interfaces' DNS.** The resolver manager does not run netsh itself: it tells the network manager (`setResolverDNS`) to make `127.0.0.57` the resolvers of the interfaces it manages, and the
  network manager (which already did this for the gateway, with a record of what it set, `DNSSet`, and put-back to DHCP) does it. The wanted list is `ResolverDNS` while the machine is pointed at the resolver, else
  the host's `DNS` (an agent without the resolver is still given the gateway). `ResolverDNS` is in `network.json`, so the interfaces keep it across a restart of the agent and the first re-apply does not
  flip them to DHCP and back. The targets are the old rule's (`winDNSTargets`): the interfaces with a gateway, else every fixed-address interface the daemon configured. An `alone` machine has none: the
  outcome is "no interface", the pointing is `not set`, the machine is `fallback`.
- **The daemon sends nothing Windows needs any more** for an isolated machine: `servedByResolver` was already true for any agent with `resolver/1`, so a Windows `peers` machine is given the gateway as route but no
  `DNS` and no `Hosts`. The first Windows agent with `resolver/1` is the first that is not given the hosts block: if its resolver can't be pointed, the fallback is the agent's own hosts lines.
- **Probe.** `winPointer.probe` looks up `wei-probe.<zone>` through the system (IPv4) and wants `127.0.0.57`. Covered means that answer came back. **The DNS Client's cache is flushed** (`ipconfig /flushdns`) when
  the machine is pointed and whenever the records' generation changes, so a name that did not exist a moment ago is not remembered as absent.
- **Hosts fallback**: the manager's rule unchanged (written only while the resolver does not cover the machine, removed when it does), on `drivers\etc\hosts`, with the file's CRLF. The old peers block
  (`# wei-peers`) is the network configuration's, not sent to an agent with the resolver, and removed from the file when it stops being sent.
- **Coverage lines**: `Windows DNS Client` (covered when the interfaces' DNS is set, not covered with the reason), `The system resolver (programs that use getaddrinfo)` (the probe), `hosts file (fallback)`,
  `Programs with their own DNS`; no containers line (Docker's default bridge is a Linux matter); and, for an isolated machine, `Short names (web for web.<zone>)`, **not covered** (below).
- **A machine that is not isolated (mode `zone`) is refused**, `409 unsupported`, the message starting `mode:` and saying NRPT (`winPointer.unsupported`). The host already turns that into the resolver state
  `unsupported`, retried every 60 s, and the machine keeps today's behaviour (no resolver, no hosts block, its own DNS). If the machine had a resolver as an isolated one, the refusal **takes it away first**
  (interfaces back to DHCP, hosts lines and the kept configuration gone): its former resolver would answer for a network it has left.

**Decisions (PROPOSED, for the owner to confirm):**
1. **Mode `zone` on Windows is refused**, not half done (no listener, no hosts lines): "a non-isolated Windows machine keeps today's behaviour". The alternative (listener and hosts fallback, so a non-isolated Windows machine
   gets its peers' exact names as it gets nothing today) is a few lines (`unsupported` returns ""), and was not chosen because it changes what a machine that is not isolated has before 5b exists.
2. **A refused request removes the resolver that was there.** (Above.) The alternative leaves an isolated machine's DNS pointing at an agent that has stopped answering for it.
3. **The zone is not added to the DNS Client's suffix list in 5a**, so `web` alone does **not** resolve through the DNS Client while the machine is covered (`web.<zone>` and `api.web.<zone>` do), where the hosts block
   used to give `web`, the hostname and `<machine>.<zone>`. Said in the coverage list and in `docs/egress.md`. Two ways to give it back, both with unproven parts, for the owner to choose: (a) write the
   zone to the global `SearchList` (`HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters`, what `Set-DnsClientGlobalSetting -SuffixSearchList` writes), keeping the old value and putting it back; (b) the agent
   answers a one-label name from a record's short names (`Hosts`), which assumes Windows sends a one-label name to its DNS server (it does when no suffix applies, **not verified**).
4. **The resolver wins over the host's `DNS` list** when both are set for the interfaces, and the status's `dns` field (`netsh` / `not set`) stays about the host's list only.
5. **LLMNR, mDNS and NetBIOS are not turned off** (`EnableMulticast`, NetBT) in 5a: that is a registry change in a guest the design did not decide, and `peers` isolation already stops those frames at the bridge.
6. **No re-assertion of the interface DNS** on a failed probe: a person or DHCP that changed the DNS of the interface is seen as `fallback` (probe fails) and shown, not undone, until the next network configuration. The Linux
   side re-writes a displaced file every 30 s; Windows has no record to compare with except `DNSSet`.
7. The daemon's reason text for `fallback` still says "lines of /etc/hosts" for a Windows machine (cosmetic: the agent's coverage lines say `hosts file (fallback)`); not changed.

**Unproven, because nothing ran on Windows** (to be measured, by a person, on a real Windows guest; listed in `TODO.md`):
- that `127.0.0.57:53` UDP and TCP can be bound by SYSTEM (Go sets no `SO_REUSEADDR` on a Windows listener, `net/sockopt_windows.go`, so a port another socket holds, a wildcard `:53` included, is expected to fail with WSAEADDRINUSE, which `listenProblem` names; whether
  Internet Connection Sharing, the Windows Mobile Hotspot, Hyper-V's or WSL's network services, or a DNS role hold it on a guest we make is not known);
- that Windows lets a loopback address other than `127.0.0.1` be a DNS server of an interface, that `netsh interface ip set dns ... validate=no` accepts it, and that the DNS Client queries it (and what it
  does with source `127.0.0.1`, which the resolver's source check allows);
- that `net.DefaultResolver.LookupNetIP(..., "ip4", ...)` on Windows goes through `GetAddrInfoW` and the DNS Client (read in the Go source of Windows, not run), so that the probe tests the real chain;
- how long the DNS Client caches a positive and a negative answer from a loopback server (the SOA minimum of 5 s in our negative answers may be ignored: Windows has its own `MaxNegativeCacheTtl`, 900 s by default),
  which is why the flush on every change of records exists; whether `ipconfig /flushdns` from SYSTEM does what it should;
- Windows' "smart multi-homed name resolution", LLMNR and mDNS racing the resolver for a name (the isolated machine's other interfaces, if any, are not touched);
- what Windows Defender does when the agent writes `drivers\etc\hosts` (the peers block was already written there, equally unrun);
- that `netsh` is not affected by a reset-to-DHCP on an interface that has a static address (the existing gateway code did the same, unrun);
- the Windows machine's behaviour across a restart of the agent (the interfaces keep `127.0.0.57` while the resolver is down: lookups fail at once, never reach anywhere else, as on Linux), and an agent
  upgrade (the old agent has no `resolver/1`: the daemon sends the gateway as DNS and the hosts block again, which the new agent then replaces; not exercised);
- the machine's own services that resolve names through the DNS Client's cache before the first flush.

**Evidence.** Unit tests in `resolver_win_test.go` (run on Linux through the neutral pointer): pointed and covered, with the flush counted and the hosts file untouched; a probe that fails gives `fallback`
and CRLF hosts lines of the short names only, which go byte for byte when it passes; a probe's answer of another address is not covered, and a 4-in-6 form of the right one is; no managed interface; a failed
netsh; removal puts the interfaces back, flushes, and takes the lines; a refused `zone` configuration changes nothing and, after an isolated one, takes it away; the API's 409; the Windows listen texts; the CRLF
block; `dnsWanted`. `winnet_dns_test.go` runs the interface reconciliation against the fake `netsh` (host's list, the agent's own, back to the host's, DHCP, the administrator's interface never touched, no
interface, an absent interface, a failure). `incusengine`: a Windows `peers` machine is told neither DNS nor hosts, its resolver is set (`netsh`), a `zone` configuration is `ErrResolverUnsupported` and removes it.
The fake agent of `incustest` now has `resolver/1` on Windows. Build: `GOOS=windows go vet`, `go build ./cmd/wei-agent`, `go test -c` of `internal/agent/guest` and `cmd/wei-agent`. Nothing ran in a Windows
machine or a WSL distribution.

**What waits.** Phase 3 (the gateway's DNS goes) can follow now by the owner's order of 2026-12-29, at the risk, stated there, that the Windows transparent path has never run on a real machine. Phase 5b (NRPT for a
non-isolated Windows machine), the search suffix (decision 3), and a first real run are open.

### Phase 5a's proposed decisions, taken (2026-12-29)

The owner asked for the work to go on without waiting. Phase 5a's decisions 1, 2 and 4 to 7 are taken as proposed. Decision 3 (short names
on an isolated Windows machine) had no recommendation; the conservative choice is taken: no registry write, the gap stays documented, and the
agent answering one-label names is to be tried when a real Windows guest is available. Phase 3 waits until phase 5a has run on a real Windows
guest (the earlier answer stands).

## As built: phase 4 (2026-12-29)

What was built: the guest agent watches the files of its pointing with inotify and writes back what something else changed (counted, warned, one `attach` line in the log); the daemon has
the unmatched-names budgets as `egress.dns.limits`; the agent answers `PTR` for the addresses of its records; an isolated machine on NetworkManager or `dhcpcd` is told to leave
`resolv.conf` alone. **Not built:** the `udp/53` counter (decision 6 below); the handoff of the sockets on replacement was dropped by the design (R17). **No real traffic was measured**: the
budgets' defaults are the design's numbers (120 and 20), taken as they were, and nothing in this phase looked at what a development machine sends. Phase 3 still waits for phase 5a on a real Windows guest.

**Files.** Agent (`internal/agent/guest/`): `resolver_watch.go` (the watcher and loop, neutral), `resolver_watch_linux.go` (inotify through `golang.org/x/sys/unix`, no cgo), `resolver_watch_other.go`
(no watcher: the 30 s check), `resolver_watch_unix.go` (`watchTargets`: the directories and file names the pointer keeps); `resolver_ptr.go` (`reverseAddr`, the reverse table, `ptrAnswer`);
`resolver_netmgr_unix.go` (NetworkManager and `dhcpcd`); `resolver_point_unix.go` (`point` now says which files it had to write: `pointOutcome.changed`); `resolver.go` (displacement accounting, `run`);
`api/resolver.go` of the agent (`ptr_answered`, `displaced`, `displaced_at`). Daemon: `internal/egress/dnsbudget.go` (budgets), `proxy.go` (`judge`), `dns.go` (the text of the refusal),
`resolver.go` (the audit line and the counters), `internal/config/config.go` (`egress.dns.limits`), `internal/daemon/egress.go`; `api/openapi.yaml` (`EgressResolverCounters.ptr_answered`, `.displaced`);
web (`web/src/lib/egress.ts`, `EnvEgress.tsx`); `wei egress status` prints the resolver's warnings. Tests: `resolver_phase4_test.go`, `resolver_phase4_fuzz_test.go` (`FuzzReverseName`, `FuzzDhcpcdBlock`,
`FuzzResolvConfEdit`), `internal/egress/dnsbudget_test.go`; scenarios `egress_resolver_zone` (PTR), `egress_resolver_displaced` and `egress_resolver_netmgr` (new).

**inotify and displacement.** The watcher watches the *directories* of the files (a file that is replaced by rename or removed would end a watch on the file itself) and filters by name; an event only
says "look again": the agent runs the same `reconcile` as the 30 s tick, which stays as the backstop (a machine with no inotify, an overflow). Events are debounced (250 ms) and the re-checks they cause are
limited to 10 a minute; a program that fights for a file therefore costs a few writes a minute and the status warns that something fights (5 displacements in 5 minutes). A **displacement** is counted
when `reconcile` writes a file that its own pointing of the same configuration and the same way (`pointed`) had written before; a file it writes for the first time, or a pointing of another way, is the
agent's own decision changing and not a displacement. (Found on the podman target: at boot the network link comes up and NetworkManager starts a moment after the agent, so the agent's first two
pointings differ; the first version counted that as a displacement on every machine. Fixed, with `TestAFileTheAgentWritesForTheFirstTimeBecauseTheMachineChangedIsNoDisplacement`; the scenario
`egress_resolver_displaced` fails without it.) The daemon writes one `attach` line when the counter rises.

**Budgets.** `egress.dns.limits.unmatched_names_per_minute` (default 120) and `long_label_names_per_minute` (20; a label of 40 characters or more), per machine, a sliding minute of *distinct* names. They apply
where a name is asked and no allow rule covers it and `dns.gate: connect` lets it through (the only way such a name is answered): over the budget the answer is REFUSED with extended error 18 naming the key, and
one aggregated `limit` line (no destination) says so. A repeat of a counted name is not counted again; names that a rule covers, and the zone, are never counted. `-1` turns a budget off, `0` is the default.
They apply on the gateway's DNS path too (the one through which an older agent asks), so the budgets do not wait for phase 3.

**PTR.** Only for the addresses of the pushed records (IPv4 and IPv6), answered locally with `aa`, never forwarded: the machine's own name `<machine>.<zone>` first, aliases after, at most 4 names. A reverse name
of an address that is no record's goes outward as before and the daemon REFUSES `PTR` (it carries no such type) and logs it. The types A, AAAA, CNAME, HTTPS, SVCB, SRV and TXT asked of a reverse name
that is a record's are NOERROR with no data (and the root SOA); other types are refused as everywhere.

**NetworkManager and `dhcpcd` (R20).** Only for an *isolated* machine whose `resolv.conf` is a plain file, or a link into `/NetworkManager/`, and only where the program is there. NetworkManager (active):
`/etc/NetworkManager/conf.d/wei-resolver.conf` with the marker and `dns=none`, then `systemctl reload NetworkManager`. `dhcpcd` (installed): a block of three lines at the start of `/etc/dhcpcd.conf` (the begin
line, `nohook resolv.conf`, the end line), then `dhcpcd -n`; a `dhcpcd.conf` that was not there is made with the block alone and removed with it. Both go in `unpoint` (after resolv.conf is put back) and when the
machine stops being isolated; a file or block that is not exactly the agent's (no marker, edited) is never changed. The block removal restores the file byte for byte (fuzzed). A machine with systemd-resolved
is not told about NetworkManager: resolved is the resolver there.

### Phase 4's proposed decisions (taken as the design recommends; PROPOSED where it had no recommendation)

1. Budgets, PTR and NM/`dhcpcd` takeover as the design says (questions 10, 13, 14); the defaults are 120 and 20, **measured on nothing**.
2. **PROPOSED:** `-1` turns a budget off (`0` means the default, as every other limit in the config).
3. **PROPOSED:** a repeat of a name already counted in the minute passes (a program that retries one name is not a tunnel).
4. **PROPOSED:** the budget text is short (the extended error is cut at 160 characters) and names the config key.
5. **PROPOSED:** PTR names: the machine's own name first, then aliases, at most 4. Other reverse names are unchanged (REFUSED by the daemon, logged).
6. **PROPOSED:** the `udp/53` counter is **not built**. It makes sense only once the gateway's DNS redirect is gone (phase 3); nothing reads nft counters today; and it needs a new `wei-isolate` operation and
   verify entries in `internal/isolate`, which the peer-rules work was rewriting. It goes with phase 3.
7. **PROPOSED:** an event re-check costs at most 10 a minute and waits 250 ms for more events; the 30 s tick stays.
8. **PROPOSED:** NetworkManager is told with `reload`, not `restart` (a restart drops connections' state); `dhcpcd -n` rebinds. **Neither was proven on a real network that changes**: R20 measured the files'
   effect, and the scenario `egress_resolver_netmgr` checks a restart and a `connection up` on Rocky 9 and the block on Alpine, nothing more.
9. **PROPOSED:** `dns.limits` is a daemon configuration key only: `EgressSettings` (the per-environment settings) does not show it.
10. **PROPOSED:** deleting the agent's `weidns0` is the old self-heal, not a displacement (not counted).

**Not proven:** inotify on kernels other than this WSL2 one; `reload` of NetworkManager on a machine with several connections; `dhcpcd -n` on a lease that is renewing; Fedora and Ubuntu desktop images; the
budgets against real traffic (package managers and CDNs have long labels: **the 20 long-label names a minute may be too few**, which is the first thing to look at when someone runs `connect` on a development machine).

## As built: after the first full podman run (2026-12-30)

1. **The link is `weidns0`, not `wei0`** (PROPOSED). `wei0` is the tailnet's interface (`api.LinkInterface`; `wei1` is the egress one): on a machine that is not isolated, on systemd-resolved 255 to 257, the two features made the
   same name and the tailnet's link manager refused to start ("an interface named wei0 exists that this agent did not make"). Every `wei0` of the sections above that speaks of the resolver's link reads `weidns0`.
2. **The status is asked less often while the resolver is well** (PROPOSED): the interval of 15 s is for a machine whose resolver is not `ok`; an `ok` one is asked every 60 s (`resolverQuietFactor`). Each question is an `incus exec`; 20 idle machines were 1.3 of them a
   second and made incusd's idle cost 5% of a processor, which broke the budget of `idle_metrics_sampler`. A changed configuration is still pushed at once, and the agent puts back what it finds displaced by itself.
3. **The agent holds a socket** (127.0.0.57:53) by design; `agent_<distribution>` allows that one and no other. `egress_transparent_spoof`: a lookup from a machine that took a peer's address is asked about as that machine (the session identifies it), never as the peer.

### The podman recheck's proposed decisions, taken (2026-12-30)

Taken as proposed, by default: the resolver's link is `weidns0` (the tailnet's TUN keeps `wei0`), and a resolver whose state is `ok` is asked for its status every 60 s instead of 15 s, so `wei egress status` can be up to a minute old for a well resolver. Open: the idle baseline is still about 2.5 times the 2026-12-17 figure (TODO.md).
