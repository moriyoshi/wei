# Peer rules: which machine may reach which port of another machine (design, 2026-12-29)

Status: **a design; nothing of it is built, and it waits for the owner.** It is phase P4 of [peers-isolation.md](peers-isolation.md), which
the owner accepted as "worth building, as a separate design" (question 5 there, 2026-12-27). It needs routed peers (P3, built, opt-in) and
adds to [egress.md](egress.md) a second kind of rule with the same people, approvals and audit. [plugin-egress.md](plugin-egress.md) asks the
same questions about plugins (who writes rules, what a Vagrantfile may do, the change log); this note stays consistent with it and does not
depend on its answers.

How to read the marks. A claim about this repository was read in the code on 2026-12-29 and names the file. **(not verified)** marks a claim
about something nobody ran (the kernel, nft, a real Incus with this change), a number that is a proposal, or a name that does not exist yet.
**PROPOSED** marks a decision that is mine where the documents leave room. "Open questions for the owner" at the end has a recommendation for
each, and the last section lists what I did not verify.

## The design in one page

| # | What | Proposed |
|---|---|---|
| 1 | **Where it works.** Only on `peer_network: routed`. The host sees a machine's traffic to a peer only there; on `filtered` and `open` the segment is switched and no rule can be enforced at layer 3. A rule is **refused naming `/egress/peer_network`**, never kept and silently inert. | "What a rule can and cannot do" |
| 2 | **The grammar** is `FROM -> [proto://]TO[:ports]`, as egress's string form is `[proto://]host[:ports]`. `FROM` and `TO` are **machine names of the environment** (or `*`), never a hostname, a zone name, an alias or an address; the daemon turns a name into the machine's port, so the rule follows the machine, not an address. | "The grammar" |
| 3 | **Defaults change nothing.** An environment is `open` (every peer to every port, as P3) until a person or a Vagrantfile makes it `restricted`. In `restricted` only what an allow rule says passes, and a deny rule beats an allow rule. Writing a rule does not flip the mode; making it restricted is a named, separate act. | "Defaults and the mode" |
| 4 | **Who writes rules: a person** (web session or the Unix socket), **and a Vagrantfile**, whose list is a proposal under the same `egress.spec_rules` knob as egress (default `honor`). Never a guest, an MCP token, a plugin or a setting. | "Who writes rules" |
| 5 | **A denied connection is dropped, not held**, and shows as: a counter on the rule and on the bridge, a short list of what was denied (who, to whom, port, how many times, when), an audit line, and, when `ask` is on, a card in the same tray as egress's with **Allow once / Allow always / Deny / Deny always**. The machine then tries again (a TCP connect retries by itself for a while). | "How a denied connection looks" |
| 6 | **A change of rules cuts what it no longer allows**: after the table is replaced the helper deletes the conntrack entries between the bridge's machines. | "The nft shape" |
| 7 | **The helper's model is changed**: `PeerRule` names ports (not addresses), has an id, a list of ports, an action; `Routed` gets a `Deny` list. The helper resolves names to addresses itself, in the same step in which it learns the ports. | "The nft shape" |
| 8 | **The mode and the rules survive a lost store as "restricted with nothing allowed"**, never as "open": the mode is also a mark on the environment's network, which the daemon made. | "State, restarts and failing closed" |
| 9 | **Audit**: every rule and mode change is a line of the permanent change log (kind `peer-rule`); traffic (denied tuples, questions, answers) is the egress audit's. | "Audit" |

## What there is today (read in the code)

| Fact | Where |
|---|---|
| The helper's data model already has the pairs: `Routed{Only, Allow []PeerRule}` and `PeerRule{From, To, Proto, Port}`; `From` and `To` are **addresses** `10.99.N.x` (`.2` to `.254`), `Proto` is `tcp`, `udp`, `icmp` or empty, `Port` is one port of tcp or udp. Up to `MaxPeerRules` = 1,024. Allow rules only: there is no deny rule and no id. | `internal/isolate/routed.go` |
| Default (`Only` false): the `forward` chain has `iifname B oifname B ip saddr @peers_B ip daddr @peers_B counter accept`, then `iifname B oifname B counter drop`; the set holds the ports' addresses and follows them. `Only` true: `ct state established,related accept`, one rule per `PeerRule`, then the drop. Every rule has a counter. | `routed.go` (`rules`, `setLines`) |
| The helper checks what it wrote (`EnforcedRouted` reads `nft -j list table`), re-asserts the bridge's forwarding switch in the 10-second heal and on link events, and **persists `Routed` in its state file**, so a restart of the program brings the rules back before the daemon speaks. Rules go in before the switch is turned on, and the switch off before the rules go. | `routedsrv.go`, `server.go` (`persistLocked`, `heal`), `forwarding.go` |
| **The daemon sends `Routed{}` only** (every peer to every port), in `checkBeforeStart` before each start of a machine, and `nil` (take it away) for a level that is not routed. Nothing calls `Routed` at any other time: no periodic check, no call when a setting changes. | `internal/engine/incusengine/isolate.go` (`syncRouted`, `checkBeforeStart`) |
| The machines' ports (`{host_name, MAC, address}`) are sent in one list built from **all existing instances of the environment, stopped ones included**, under one lock; an address is kept for a machine while it is free, and the first free one goes to a new machine, so **a destroyed machine's address can go to a different machine**. | `isolate.go` (`filteredPorts`, `syncPorts`), `internal/machine/isolate.go` (`PlanIsolated`) |
| The port's name is `wp` plus ten hex digits of a hash of the **instance** name (`machine.HostPort`), so it is computable from the environment and the machine name before the machine exists, and it is the same for a machine made again under that name. | `internal/machine/isolate.go` |
| A source address on a routed bridge is **pinned**: the port's chain drops a frame whose MAC, ARP sender or IPv4 source is not the card's (P1), and the ports are isolated from each other (P3), so a rule on `ip saddr` cannot be claimed by another machine. | [peers-isolation.md](peers-isolation.md), "As built: P1", "As built: P3" |
| Egress rules: `Rule{Env, Machine, Action, Host, Proto, Ports, Source (spec/person/daemon), Expires, Once, CreatedBy, Hits}`; order of evaluation never-reachable, cap, deny, allow, ask; `Source: spec` rules replaced as a set at each `up`, not editable (`409 rule_from_vagrantfile`), judged at read time against `egress.spec_rules` (`honor`, `propose`, `ignore`; a spec deny always holds), `Adopt` turns proposals into a person's rules; questions keyed by (environment, destination, proto, port), 8 waiting per machine, mute after five unanswered, `once_seconds` 300. | `internal/egress/policy.go`, `pending.go`, `api.go`; [egress.md](egress.md) "The policy engine", "Phase 2 as built" |
| The change log is permanent and has the kind `egress-rule` (`add`, `update`, `delete`, `sync_add`, `sync_remove`, `ask`); a secret's value never goes in; the traffic's decisions stay in `egress-audit.jsonl`. | [change-log.md](change-log.md) |
| An MCP token has no egress tool; REST changes of what machines may reach are refused over plain `http://` from another computer (`insecure_origin`); a guest reaches no REST route. | [egress.md](egress.md) "Who may call" |
| Names the guests use: `<machine>.<zone>` and the hostname through the agent's resolver and `/etc/hosts`; grants add aliases (`api.<zone>`) that the certs plugin owns. The hostname may differ from the machine's name and is the guest's word. | [agent-resolver.md](agent-resolver.md); `peerHosts` in `isolate.go` |
| A plugin's container has no card and is not a peer. Nothing in the product sends traffic from one machine to another: `syncPeers` is the daemon calling each peer's agent. *(Read for `syncPeers`; I did not search every feature for a machine-to-machine connection.)* | `plugin.go`; `isolate.go` |

## What a rule can and cannot do

**It works on `routed` only, and says so.** On `filtered` (the default) and `open` the machines are on one switched segment; a frame from `web`
to `db` goes through the bridge and never reaches the host's `forward` hook (peers-isolation.md, section 1: "the table leaves them alone, on
purpose"). Nothing the daemon can do at layer 3 sees it. Consequences, in the words of AGENTS.md ("refuse what isn't supported, naming the
field; don't ignore it silently"):

- A rule, or a mode `restricted`, on an environment that is not routed is **refused naming `/egress/peer_network`**, with the sentence "peer
  rules need `peer_network: routed`: on filtered peers the machines share one segment and the host sees none of their traffic".
- A Vagrantfile with `peer_rules` or `peer_default` and a `peer_network` that is not `:routed` is refused at `up`, naming the key.
- **A change away from routed (to `filtered` or `open`) while the environment has rules or is restricted is refused**, naming
  `/egress/peer_network` and the rules (`wei peers rules`): the person removes them or keeps routed. Losing enforcement with a single changed
  word, after rules gave the feeling of a wall, is the worst outcome and the one this design refuses.
- The state of the policy is always in the answer: `enforced`, or `not_enforced` with a reason (`not_routed`, `helper_down`,
  `table_missing`, `no_machines`), shown in the CLI and the web UI. *(The reasons are what the program can tell: not verified end to end.)*

**An alternative that is not proposed: filtering at the sender's port in `filtered` mode.** The per-port chains of `wei_ports` (netdev ingress)
see every frame a machine sends, so `ip daddr <db>` could be matched there. I did not build or measure it, and I do not propose it: the chain
has no conntrack (ingress is before it), so a rule would be stateless and need a second rule on `db`'s port for replies (UDP replies cannot be
told from requests); a frame sent to `db`'s MAC with another destination address (a broadcast address the peer's kernel accepts) goes around a
match on `ip daddr` *(from my reading of the kernel's behaviour, not tested)*; broadcast and multicast are not covered; and every rule change
becomes a change to the chains the filter's own heal depends on. Routed peers have the host decide in one place with conntrack. The price is
that rules require routed, which is opt-in and not yet tried by users (peers-isolation.md, "The owner's answers on P2 and P3").

**What a rule does not cover**, said in the docs when it is built:

- The host's own services and the gateway (`10.99.<h>.1`): they are the `input` hook, not `forward`. Peer rules do not change what a machine
  may reach on the host or the internet (egress's rules do).
- Broadcast, multicast and ARP: not delivered between machines at all on routed (P3), so nothing to allow.
- IPv6: the isolated network has none (`ipv6.address=none`, the port chain drops other Ethernet types).
- A machine that is not on the bridge (`isolation: none`, `alone`, a plugin's container): not a peer, no rule names it.
- **A name still resolves.** `db` resolves for `web` whether or not a rule lets it connect (the hosts block and the zone list every peer). A
  denied connection times out (or is refused, see "Drop or reject"); it is not hidden.
- Data that goes through a port a rule allowed: a rule says who may connect, not what is sent.

## The grammar

One rule is `{from, to, proto, ports, action}`; the string form, in a Vagrantfile and on the command line, is:

```
FROM -> [tcp://|udp://|icmp://|any://]TO[:PORTS]       PORTS = 5432 | 5432,5433 | 6000-6010 | a mix
```

| Part | Meaning |
|---|---|
| `FROM`, `TO` | A **machine name** of the environment (`ValidName`), or `*` (every machine of the environment). Never an address, a CIDR, a hostname, a zone name (`db.shop.wei.internal` or `db.<zone>`) or a grant's alias: a machine's name is what the daemon owns, and the others are the guest's or a plugin's to change. A name that is not a machine of the environment (the stored spec, or an instance that exists) is **refused naming `/from` or `/to`** with the names it knows. `FROM` equal to `TO` is refused (a machine does not route to itself). |
| `proto` | `tcp` (the default, as in egress), `udp`, `icmp` (**echo request only**; the answers and ICMP errors of a connection pass as part of it), `any` (every protocol, and every port). |
| `PORTS` | At most 16 entries, each 1 to 65535 or a range. Needs `tcp` or `udp`; with `icmp` or `any` it is refused naming `/ports`. **Absent means every port** of that protocol, as in egress. |
| `action` | `allow` (default) or `deny`. |

PROPOSED: ICMP is **echo request only** in this version. The helper's present `proto: icmp` matches every ICMP type (`meta l4proto icmp`), so a
peer could send a redirect or any type through the host; the helper gets the narrower match (`icmp type echo-request`, not verified in the
probe) for a rule and the related errors by conntrack.

Not in the grammar, on purpose: **groups or labels** (a rule per machine, or `*`; the CLI accepts `web,api -> db` and makes two rules, so the
list in the helper stays one nft rule per line), **a deny of a name that nobody has yet** (it names nothing yet; kept, shown as waiting, and
in force when the machine exists, see below), and **names that resolve through the agent's resolver**. On that last one: the resolver answers a
guest's question, which the guest chose and can change by editing `/etc/hosts` or its resolver; a rule must be about the machine that the
daemon made, and it is: the daemon turns the name into the instance's port name (`machine.HostPort`, a hash, computable before the machine
exists), and the helper turns the port name into an address when the port is there.

## Defaults and the mode

Two things are separate, and the first is what makes "nothing changes until someone writes a rule" true.

1. **A rule is stored and shown** (state `inert` when its action has no effect now). An allow rule in an `open` environment is inert (nothing is
   denied that it could allow); a deny rule always has an effect.
2. **The mode is a switch of its own**: `open` (the default: every peer to every port, as P3) or `restricted` (only what allow rules say). A
   person sets it (`wei peers mode restricted`, a toggle in the Network section), or a Vagrantfile does (`peer_default = :deny`).

Evaluation, as egress's: **a deny rule that matches, then an allow rule that matches, then the mode's default** (`open`: allow, `restricted`:
drop). Deny beats allow, so a person's later allow never overrides a project's deny. The mode is restricted if **either** the person or the
Vagrantfile says so: a Vagrantfile that says `:allow` (or says nothing) never opens what a person closed, and a person cannot open what a
Vagrantfile closed (the UI says "the Vagrantfile makes it restricted"). Only narrowing is automatic.

**Why not "the first allow rule makes it restricted".** It is what `web -> db:5432` most plainly means, and Kubernetes' network policies work so
(a pod that has a policy is closed to everything else). It is not proposed because a person who writes one allow rule and finds every other
connection of their machines stopped has been surprised by an action that looks additive; the mode is one visible switch, the first rule
offers it ("this rule has no effect until the environment is restricted: restrict it now?") and a Vagrantfile that lists allow rules and no
`peer_default` is refused naming it ("allow rules need `peer_default = :deny`, otherwise they allow what is already allowed"). A *scope per
destination* (only `db` is closed) is the other reading; it is more precise and needs a closed set in the helper per machine: **not proposed
now**; a deny rule `* -> db` and an allow `web -> db:5432` with `restricted` is the same wall, written once for the environment, and a later
version can add the scope without changing the rules' meaning.

What the person sees when a machine goes from `open` to `restricted` with rules: ICMP echo between machines stops unless a rule allows it
(`any://` or `icmp://`), and so does everything the person did not write down. The first "restricted" is a place where a **dry run** helps and
costs little: the denied list (below) is filled by the *would-be* drops only after the switch, so the toggle's dialog says what it does, and the
CLI's `wei peers mode restricted` prints the allow rules that are in force, or "nothing: every connection between your machines will fail".

## Who writes rules

| Source | May write rules? | How |
|---|---|---|
| **A person** (web session or Unix socket) | **Yes**, and set the mode | `POST /environments/{env}/peers/rules`, `PUT .../peers/mode`, a card's answer, `wei peers`. Over plain `http://` from another computer: `403 insecure_origin`, as egress's routes. `Source = person`, `CreatedBy` the listener's label. |
| **A Vagrantfile** | **Proposals**, under the same knob as egress: `egress.spec_rules` (`honor`: the default, `propose`, `ignore`). Allow rules take effect as the knob says; **deny rules and `peer_default = :deny` always hold**. | `i.peer_rules = [...]`, `i.peer_default = :deny` (below). Rules are `source: spec`, replaced as a set for the declaring machine at each of its `up`s, not editable through the API (`409 rule_from_vagrantfile`). `propose`: the allow rules wait and a person **adopts** them (the same `Adopt` call, which turns the environment's waiting spec rules, egress and peers, into the person's own; the change-log line for each is a proposal). |
| **The guest** | **No.** | No route reaches it; a machine sees only a timeout or a refusal. Its text is never a rule: the card names the machines by name and addresses by the daemon's own table (below). |
| **An MCP token, an introspection grant** | **No.** | MCP has no egress tool (egress.md) and gets no peers tool. |
| **A plugin, a setting** | **No.** | A plugin's settings never become a rule (plugin-egress.md, same sentence). |
| **The daemon** | **No rule of its own.** | Unlike a Gossip remote's daemon rule (plugin-egress.md), nothing in the product needs a machine to reach a machine, so nothing is minted by the daemon. (If a later feature does, it gets `Source = daemon` and a change-log line, as there.) |

Why a Vagrantfile gets the knob and not the stricter rule of plugin-egress.md: there, a project file must not widen where a credentialed
plugin may go. Here a Vagrantfile's allow rules matter only inside a `restricted` environment, which the same project or a person
made, so they cannot widen anything beyond what the environment had before the mode; a rule that only narrows is automatic, and the knob for
the rest is the one the owner already answered (egress.md, decision 8). If the owner wants a stricter reading for peers, `propose` is the way
and nothing in this design changes.

**A rule's limits**: `egress.peers.max_rules` (default 200 per environment, PROPOSED; the helper's hard limit is 1,024 nft rules per bridge,
after the CLI's expansion). Beyond it `409 too_many_rules`.

## How a denied connection looks

**In the guest.** The packet is dropped by the host, and the machine sees a **timeout**: a TCP connect that never answers (the SYN is
retransmitted; Linux gives up after about two minutes by default *(from memory, not verified here)*, a program's own connect timeout is usually
sooner), a UDP datagram with no answer, a ping with no reply. This is a worse experience than a refusal, and the next section says what to do
about it.

**Drop or reject.** `reject with tcp reset` (TCP) and `reject with icmp type admin-prohibited` (the rest) would answer at once, which a person
debugging `web -> db` wants, and tells a hostile peer only what a drop tells it a second later. The reply is a packet **the host sends**, so it
passes the table's `output` chain, which drops everything to a bridge except answers (egress.md, "S1 result"). Whether the generated reset or
unreachable is treated as an answer there (it carries the original packet's conntrack entry; I believe so) is **not verified**. PROPOSED:
P4a drops (what P3's last rule already does); a spike (S-P2) decides reject, and if it passes, P4's rules reject with a rate limit
(`limit rate 20/second`, then drop) so that a scan does not make the host a reflector.

**To the person**, three things, in the order they are built:

1. **Counters** (always). Each rule has the helper's packet and byte counters, shown as hits and last use, as egress's rules are (flushed at
   most once a minute); the bridge has a counter for the drops of the mode (`restricted`'s last rule) and one for the denied by a deny rule.
   Reading them is one `nft -j list table` that the helper already does to check itself; a new op `stats` returns them keyed by **rule id**
   (the id is the rule's `comment`; *comments in rules and their listing in nft 1.0.9 and 1.1.3 are not verified*).
2. **A list of what was denied** (always on a restricted environment): `GET /environments/{env}/peers/denied` and `wei peers denied`: each
   entry is `{from, to, proto, port, count, first, last}` with the machines **by name from the daemon's own table of ports**, never a guest's
   text, and the port a number. It is made without the helper parsing a packet: the last rule of a restricted bridge adds the tuple to a
   **dynamic set with a timeout and a size** (`update @denied_B { ip saddr . ip daddr . meta l4proto . th dport timeout 10m }`, behind a
   `limit rate` so a scan does not cost a set update per packet), the helper lists the set (`nft -j list set`) when asked, and the daemon
   maps the two addresses back to machines. A set that is full stops growing and the drop goes on, so a scan can crowd the *list* but never
   the rules or the host; the bridge's counter still counts every drop, and the list says "N more not listed". Whether `update`, `timeout`,
   `size`, per-element counters and the concatenated key work on the shipped nft versions (Debian 12's 1.0.6, 13's 1.1.3, Ubuntu 24.04's
   1.0.2) and on the WSL kernel is **not verified**: spike S-P1. The daemon reads the list every few seconds while a restricted environment
   has a running machine (one `nft` call per read for all bridges; the interval is a proposal, 5 s), and not at all otherwise.
3. **A question**, with `ask` on (the environment's, default on): a denied tuple that is **new** (not seen in the list in ten minutes) raises an
   `EgressPending` with `kind: peer`, in the same tray and the same `egress` event as egress's questions: "**web** (shop) wants to reach **db**
   port **5432** (tcp): dropped, not held". Buttons: **Allow once** (an allow rule that expires after `once_seconds`, 300), **Allow always**
   (the rule `web -> db:5432/tcp`), **Deny** (a deny for a minute: nothing more asked), **Deny always** (a deny rule). Suggestions are the
   exact rule and the same pair with every port; `*` as the sender is **not offered**, only writable by hand. Decisions go through the same
   route (`POST /environments/{env}/egress/pending/{id}`) with the scopes `once` and `always` (a new value of the enum, refused for a
   machine's question, as `plugin` is in plugin-egress.md), `409 already_decided` for a second window, and the tray's rules for guest text
   (it is the daemon's text here, so the escaping is for the machine names alone).

**Not held.** Egress holds a connection while a person decides because a proxy and a transparent redirect both **accept** it first. A routed
packet is judged in the kernel's `forward` hook; holding it would need a userspace verdict (nfqueue): a privileged program reading guest
packets and a queue that fails closed. **Not proposed.** The card says it plainly ("allow it and run it again"), and for TCP the next SYN
retransmission after the answer goes through, since the rule is in force within a second *(not measured)*. A UDP datagram or a ping that was
dropped is lost; the machine's program retries or the person does.

**Limits and abuse.** A hostile machine can scan: every new tuple is one list entry and, with `ask`, one question. The mechanisms are
egress's: at most `pending_per_machine` (8) distinct questions waiting **per sending machine**, a mute for ten minutes after five answers of
deny or expiry, a global cap, and a card's text that only names machines and a number. A question raised by a scan is therefore at most the
hostile machine's own eight, and the mute drops the rest to the list. This is **approval fatigue**, not injection, and the doc says so: a
person who allows whatever a possibly compromised machine asks for has allowed it (egress.md's "Security" says the same of a destination).

## Interplay with `open`, filtered peers and the rest

- **`peer_network: open`** (and `filtered`): rules refused as above. `egress.allow_open_peers: false` is unchanged; nothing in this design
  makes `open` safer or turns it into routed.
- **One level per environment** stays, so rules never meet a mix: a start is refused when another running machine has a different level, and
  now the policy is a second reason the level cannot change under it.
- **The transparent way out and the proxy** are untouched: a machine reaches the gateway at `input` (the card pair, two ports), the proxy is
  on its loopback; a peer rule says nothing about either. The host's own addresses stay unreachable.
- **`alone`, `none`, plugins**: no card on the bridge, no rule.
- **Windows**: routed peers on Windows were never run (P3). A rule is the host's, so nothing about it changes in the guest, but it can only
  be as proven as routed itself, and the Windows firewall's "local subnet" scope (a `/32` card) still sits in front of any connection. The docs
  say so when this ships.
- **A machine starting**: its ports are in the helper's list before it starts (`syncPorts`), and the policy is sent with the same call, so
  a machine's first packet meets the rules already in force (the order: ports and rules in one step, the switch last; unchanged).
- **A machine stopped or destroyed**: its port leaves the list at destroy; a stopped machine keeps its port and address (the instance
  exists). A rule for a machine without a port compiles to nothing in the same apply that makes the others (below). **A destroyed machine's
  address passes to the next machine without carrying a rule**: the rules are by port name, and the name is the new machine's own.
- **Names and DNS**: unchanged. A machine can resolve `db` and cannot connect.
- **The one rule that is never a rule**: a machine's answers to a connection it was allowed (conntrack's established), and ICMP errors for it.

## The API, the command line and the web UI

OpenAPI first, then the code, then `npm run gen` (AGENTS.md). Nothing is released, so these are the shapes to build.

**API** (new tag `peers`; `EgressPending` and the `egress` event are reused for the questions):

| Request | What |
|---|---|
| `GET /environments/{env}/peers` | `PeerPolicy`: `mode` (`open`, `restricted`), `mode_source` (`default`, `person`, `vagrantfile`), `ask`, `state` (`enforced`, `not_enforced`), `reason`, `rules` (`PeerRule`: `id`, `from`, `to`, `proto`, `ports`, `action`, `source`, `declared_by`, `inert`, `waiting_for` (a machine that does not exist yet), `expires`, `once`, `hits`, `last_hit`, `created_by`), `drops` (the bridge's counters), `denied_recent`. |
| `PUT /environments/{env}/peers/mode` | `{mode, ask}`. Refused naming `/mode` for an environment that is not routed; `409 mode_from_vagrantfile` to set `open` when a Vagrantfile makes it restricted. |
| `GET, POST /environments/{env}/peers/rules`; `PATCH, DELETE .../rules/{id}` | A person's rules; the body is the rule (the string form is also accepted in `rule`). `400` naming `/from`, `/to`, `/proto`, `/ports`; `peer_network_not_routed` (`400`, names `/egress/peer_network`); `409 too_many_rules`; `409 rule_from_vagrantfile`. A deleted rule that is gone answers `200`, as egress's. |
| `GET /environments/{env}/peers/denied` | The aggregated list above, with `more` (how many are not listed). |
| `POST /environments/{env}/egress/pending/{id}` | The existing decision route; scopes `once` and `always` for `kind: peer`. |
| `POST /environments/{env}/egress/adopt` (existing, extended) | Adopts the Vagrantfile's proposals of both kinds. |

New error codes: `peer_network_not_routed`, `mode_from_vagrantfile`. Everything is **person-only**; the guest and `/mcp` reach none of it. The
daemon's own switches: `egress.peers.max_rules` (200) and `egress.peers.ask` (true), reported by `GET /egress`.

**Command line** (kong, a new `peers` group in `internal/vagrantcli`, beside `egress`; same environment selection):

```
wei peers status [--env E]                       # mode, state, the rules with their hits, the number of denied tuples
wei peers allow 'web -> db:5432' [--once]        # a rule; `deny` likewise
wei peers rules [--env E]                        # the list, with source and ids; `rules rm <id>`
wei peers denied [--env E]                       # what was dropped, by machine names
wei peers mode restricted|open
wei egress pending                               # questions of both kinds ("(peers)" in the row), as the tray does
```

The quoted form is needed because `>` is a shell word; `wei peers allow web db 5432` (three words) is the same rule, so that no one has to
quote. Completions and the man page grow with it; `docs/cli.md` gets the group when it is built.

**Vagrantfile** (in the provider block, so another provider never reads it; `IncusProvider::SETTINGS` in `loader.rb`, the copy into the spec in
`vagrantcli/mapping.go`, as `egress_allow` is):

```ruby
config.vm.provider "incus" do |i|
  i.isolation    = :peers
  i.peer_network = :routed
  i.peer_default = :deny                 # :allow (the default) or :deny
  i.peer_rules   = [
    "web -> db:5432",
    "api -> udp://db:5433",
    "* -> icmp://*",
    { from: "web", to: "cache", ports: [6379], action: :allow },
    { from: "scan", to: "*", action: :deny },
  ]
end
```

A rule belongs to the machine whose block lists it (`declared_by`) and is replaced as a set at that machine's `up`; the same text in two
blocks is one rule. `peer_default` must be the same in every machine of the environment (as `peer_network` must) or `up` is refused naming
it. The loader refuses allow rules without `peer_default = :deny` (they allow what is allowed), a name that is not a machine of the
Vagrantfile, and an address; it never reads a credential, because there is none.

**Web UI.** In the environment's Network section (`EnvEgress.tsx`), a block **"Between machines"** that shows only for routed peers (for
filtered ones a sentence: "the machines share one segment; use routed peers to decide who reaches whom", with the link to the setting):
a state chip (`Rules enforced`, `Not enforced: <reason>`), the mode as a switch with its explanation, the rules table (From, To, Protocol and
ports, Source badge, Hits, Last used, Expires, delete except for the Vagrantfile's), an add row with the same grammar as the Vagrantfile, and
**"Denied recently"**: each row has an **Allow** button that opens the add row filled in (a person-initiated rule, no question needed). The
tray gets the peer card (a "between machines" badge so that it is not mistaken for an internet request); its text and buttons are above. The
launch form gets **nothing**: routed is a choice with a cost (P3's note), and a rule is a thing written after the machines exist. Docs:
`docs/egress.md` gets a section in the user's words; the pictures come from `make docs-screenshots`.

## The nft shape in `wei_isolate`

**The data model changes** (the program's own, so nothing to keep compatible; nothing is released):

```go
type PeerRule struct {
    ID     string      // "pr_" + 8 hex, written as the rule's comment so that the counters can be read back by it
    Action string      // "allow" | "deny"
    From   string      // a port name (wp + 10 hex) or "*"
    To     string      // a port name or "*"
    Proto  string      // "" (any), tcp, udp, icmp (echo request)
    Ports  []PortRange // tcp or udp only; empty is any port
}
type Routed struct {
    Only  bool        // restricted: the default is drop, and Allow is what passes
    Rules []PeerRule  // evaluated in the order sent: the daemon sends the deny rules first
}
```

Why **port names, not addresses**. Today a `PeerRule` has addresses, and the daemon would have to turn names into addresses and send two
operations (`ports`, then `routed`), each an atomic nft apply of its own. Between them a rule can name an address whose machine was destroyed
and given to another (a new machine takes the first free address, `PlanIsolated`): for the length of the gap the new machine **inherits a rule it was not
named in**. With port names the helper resolves them from the ports it holds, in the **one apply** that also makes the table (as the
default's set already follows the ports), and a rule for a name with no port compiles to nothing. A rule with `From` or `To` that is not `wp`
and ten hex digits or `*` is refused, as every value that ends up in a rule is (`ValidPort`, `Validate`).

**The script** for a restricted routed bridge `B` (the chain order is the order of the rules; the first two drops of the chain are P3's, and the
default for an `open` environment is unchanged):

```
iifname B oifname B ct state established,related counter accept
iifname B oifname B ct state invalid counter drop                       # explicit: not in the first accepts
# deny rules, in order, one nft rule each (a name with no port yet makes none)
iifname B oifname B ip saddr A ip daddr D tcp dport { 5432, 6000-6010 } counter drop comment "pr_1a2b3c4d"
# allow rules
iifname B oifname B ip saddr A ip daddr D tcp dport { 5432 } counter accept comment "pr_5e6f7a8b"
iifname B oifname B ip daddr D meta l4proto icmp icmp type echo-request counter accept comment "pr_..."   # saddr omitted for *
# the mode's drop, with the denied set
iifname B oifname B ct state new limit rate 200/second burst 400 packets update @denied_B { ip saddr . ip daddr . meta l4proto . th dport timeout 10m } counter drop
iifname B oifname B counter drop
```

with `set denied_B { type ipv4_addr . ipv4_addr . inet_proto . inet_service; flags dynamic,timeout; size 1024 }` (non-port protocols need their own
key without `th dport`: a second set; **exact keys not verified**). A `*` leaves out the `saddr` or `daddr` match; the sources are pinned, so
`*` is only the machines that have a port. A rule on a fragment: the kernel's `tcp dport` match does not match a non-first fragment
*(from my reading of nft's payload expression; not tested)*, but conntrack's defragmentation reassembles before `forward`, which is how routed
fragments work at all; a test sends a datagram larger than the MTU across an allowed pair and a fragmented hostile probe across a denied one.

**Limits.**

- **Rules**: a person's rule is one nft rule (a port list is one anonymous set inside it), so the 1,024 of `MaxPeerRules` is 1,024 lines
  walked in order by **new** connections only (`established` is the first rule), and the daemon's 200 is a fifth of it. The per-environment
  limit counts nft rules after the CLI's expansion. If a team ever has a mesh of per-machine rules in the hundreds, the alternative is one
  concatenated set of `ipv4_addr . ipv4_addr . inet_proto . inet_service` tuples with a single `accept` rule: O(1) and updated by element, but
  interval ports in a concatenation need kernel 5.6 and a recent nft, and one counter per element is heavier; **not proposed until a
  measured need**, and noted so that nobody expects the linear shape to scale to the full 253 by 253 pairs.
- **Conntrack**: a restricted bridge **puts every peer connection into the host's conntrack table**; the default's single accept rule has no
  `ct` expression, so it may not have been tracked at all *(not verified: whether the module's hooks are active anyway because of the
  transparent redirect or another tool)*. P0 did not measure exhaustion (peers-isolation.md, "Not measured in P0"), and this adds a way
  for a compromised peer to fill the host's table through an allowed port. PROPOSED: a per-sender limit on new connections to the bridge
  (`ct state new` with a dynamic `limit rate over` on `ip saddr`) in P4d, after the spike S-P3 measures the cost.
- **Request size**: the program's request limit is 1 MiB (P3); 1,024 rules of this shape are far under it.

**A change of rules cuts what it no longer allows.** `ct state established` accepts every packet of a flow that was once allowed, so a deleted
allow rule or a new deny rule would leave a running connection untouched. After the table is replaced, the helper deletes the conntrack
entries whose original source and destination are both in the bridge's subnet (the filter of `ConntrackDeleteFilters`, in the
`github.com/vishvananda/netlink` module the program already links at v1.3.1, which has that function; its use with the program's unit sandbox
is **not verified**). The unit needs nothing new (`CAP_NET_ADMIN`, `AF_NETLINK` are there). Allowed flows are picked up again from their next
packet (the kernel's loose TCP pick-up, a default I believe, not verified), with one hiccup if the first packet after the flush is a reply
rather than a request; the others are dropped by the rules, so a connection that a rule removed dies in at most its next packet. On the switch
from `open` to `restricted`, a flow that had no conntrack entry at all (no `ct` in the default rule) is judged by the rules from its next
packet, which has the same effect. Spike S-P3 measures this.

**The order that never leaves a gap** (P3's, extended): rules in before the switch, the switch off before the rules go; a table that is
replaced is replaced in **one** `nft -f` transaction; the heal re-asserts it. **Added**: when the heal finds the table of a *restricted*
bridge missing or wrong (a firewall tool that reloads the whole rule set, or `nft flush ruleset`), it first turns that bridge's forwarding
**off**, then makes the table again, then turns it on. Without that, a restricted bridge would route everything between machines until the
next heal (up to ten seconds) in a table that has no `forward` drop. For `open` (every peer to every port) there is nothing to fail open to.
A subscription to nftables' netlink events for the table's deletion would shorten the window to milliseconds; a candidate for a later step, not
verified. The daemon's `Verify` before each start sees a missing table in any case.

**Features.** `RoutedProbes` gains what the new rules need and the kernel may lack (a `limit` of the dynamic set, `update` with a timeout, the
concatenated key, `icmp type`, a rule comment), each named in `Features.RoutedMissing` and refused naming it, as now. A host whose nft cannot
write the denied-list rules still enforces rules (the list degrades to "unavailable: the host's nft is too old to list drops"), because
the list is a view and the rule is the wall *(PROPOSED; to confirm with S-P1)*.

## State, restarts and failing closed

- **The helper** persists `Routed` (so a restart of `wei-isolate` brings the rules back before the daemon asks), and the counters and the
  denied set start at zero after one (said in the docs: the totals in the change log are the daemon's, the live counts the table's).
- **The daemon** keeps rules and the mode in the egress store (`egress.json`, 0600, written atomically; a new top-level key in the same file
  and the same version rule) and **sends the policy to the helper**: at each start of a machine (as `syncRouted` does now), **after every
  change of rules, mode or Vagrantfile**, and **once when the daemon starts, for every routed environment** (today nothing speaks to the helper
  between starts, so a change made while the program was away, or a program that lost its state, would wait for the next start of a machine;
  *a periodic re-send is the alternative and is a proposal for the owner's taste*). A change is **applied first and kept second**: the new
  policy is sent, and only when the helper says it is in force is the rule saved and a line written, so that a rule the program refused is not
  a rule in the list.
- **If the store is lost or unreadable** (egress.json missing, a bad file), an environment must not become `open`. PROPOSED: the **mode is also
  a mark on the environment's isolated network** (`user.wei.peer_mode: restricted`, written by the daemon with the network's other `user.wei.*`
  marks, read back at the daemon's start and compared with the store). A restricted mark with no rules is "restricted, nothing allowed": the
  state is `enforced` with no allow rules, which says so, and the person writes them again. The cost is a new key in
  `IsolatedBridgeConfig` (and `IsolatedConfigCurrent` accepting a network without it); Incus is not told to do anything with a `user.*` key. It
  is only the network we made, so the rule "never change what we did not create" holds.
- **A machine that is destroyed and made again** under its name is in the same rules (names). **An environment that is destroyed** takes its
  rules and mode with it (`ForgetEnvironment`: the rules of an environment go when its last machine goes, as egress's do; the stored `egress.json`
  entry, the mark on the network that is deleted anyway, the helper's `routed` for the bridge at `remove`).
- **Fail closed, listed**: a helper that cannot apply refuses the start (as P3's `syncRouted` does) and fails the change (`502`, the program's
  words); a restricted bridge whose table is missing turns its forwarding off first; a mark with no store is restricted; a Vagrantfile that
  cannot be understood is refused at `up`, not read as "no rules". **Not closed**, and said: the running machines of an environment between a
  helper that lost both its state and its table and the daemon's re-send at the next start or its restart: they have no `forward` drop on a
  bridge whose forwarding the helper turned on earlier; the periodic re-send above would be what closes it.

## Audit

- **Rule and mode changes** go to the change log ([change-log.md](change-log.md)), kind `peer-rule`, in the environment: `add`, `update`,
  `delete`, `sync_add`, `sync_remove`, `mode` (detail `restricted` or `open`, and who), `ask`, `adopt`, `forget`; `by` the person
  (`web` or `socket`), `vagrantfile`, or `daemon` for the expiry of a once; `subject` the rule's string form; `machines` the two names. The
  rule of `egress-rule` holds here too: names, ports and ids only, and every text cleaned in `Add`.
- **Traffic**: the egress audit (`egress-audit.jsonl`, and the 500 in memory) gets, with `kind: peer`: a line per question raised, decided,
  expired and muted, and the denied tuples **aggregated per sender, receiver, protocol, port and minute** (the daemon makes them from its reads
  of the denied list, so a scan is a few lines a minute and not a line a packet). Allowed connections are counted on the rule, not logged one by
  one, as egress's are.
- The activity page and `wei changes --kind peer-rule` list it; `EgressLogEntry` gets `peer: {from, to}` so a client does not parse text.

## Security

Every row is a test (below) that fails without the control.

| What a compromised machine `a` tries | Result |
|---|---|
| Use `web`'s permission: send with `web`'s address (and MAC) | Dropped at its own port by the filter (P1), before the rules; the rule's counter does not move. *(Relies on P1; the "impersonating a peer toward the host" row of P0 was never measured against a running daemon: the same dependency.)* |
| Reach `db` by layer 2 (a static neighbour, a route on the card) | Port isolation (P3): no frame reaches another port; the host's `forward` drop is the only way across. |
| Reach `db` on a port nobody allowed | Dropped; counted; listed; asks with `ask`; a scan fills at most the eight questions, then the mute, and the list's size. |
| Keep a connection alive after the rule that allowed it is removed | The helper deletes the conntrack entries of the bridge after the change. |
| Fragments, a bare ACK or RST, an ICMP error, a `ct invalid` packet, IP options | A non-first fragment or `invalid` packet is dropped by the mode (the established rule needs a tracked flow); an error passes only as `related` to a flow that was allowed. *(Tests below; fragments not verified.)* |
| Send `ICMP` redirects or other types through the host | Only echo request is a rule; other types pass only as related errors. |
| Fill the denied list, the nft rules or the host's conntrack | The list has a size and a timeout and a limited rate; rules are the person's; conntrack is the open item above (a per-sender limit, S-P3). |
| Get a rule written by editing a file in the guest, a resolver answer, a hostname | Nothing the guest holds is read: names are the daemon's, addresses come from the daemon's records. |
| Make the card's text lie | The card has two machine names the daemon knows and an integer. |
| A Vagrantfile that opens everything (`* -> *`) | Only an allow, which matters only in a restricted environment, and which `propose` holds until adoption; it cannot widen what the person's deny rules say (deny wins). |
| A Vagrantfile that closes everything (`peer_default = :deny`, no rule) | A narrowing: applied; the machines cannot reach each other; the person sees "the Vagrantfile makes it restricted" and the denied list says why. |
| Kill the table, to be rid of the rules | The heal makes it again with the forwarding off in between; the daemon refuses a start while it is wrong. A gap of about the heal interval for the program's own recovery of a lost state: stated. |

## Tests

Fakes first (AGENTS.md: a bug found on a real Incus gets the fix, a fake and a failing test).

| Layer | What |
|---|---|
| **Unit, `internal/isolate`** | The new `PeerRule` and `Routed` validation (a table of bad names, ports, protocols, ids, duplicate ids, `from == to`, too many; a fuzz test of the request as P1 has for ports); the script text for every shape (open, restricted with no rules, one allow, a deny before an allow, `*`, a port list and a range, icmp, a name with no port, a bridge with no machines), against the fake firewall's listing and **a golden of the real `nft -j list` of the same script** (made on the podman image: 1.1.3, and the local 1.0.9; grouped as P3's goldens are); `EnforcedRouted` seeing a lost rule, a swapped accept and drop, a rule out of order, a missing set; the server: rules resolve against the ports in **one** apply (a port destroyed and another made at its address: the rule does not follow the address), the conntrack flush called with the right filter after a change and not for no change (the fake `isolatetest` learns a conntrack seam), the forwarding turned off before a missing table is rewritten, the state persisted, a restart brings it back. `stats` and `denied` against a fake that counts. |
| **Unit, `internal/egress`** | Peer rules as a second kind in the store: evaluation (deny wins, restricted default, `open` with an allow is inert), `appliesTo` for a rule `*`, spec rules and `spec_rules` honor, propose, ignore (a spec deny and `peer_default` always hold), `Adopt` of both kinds, `rule_from_vagrantfile`, `mode_from_vagrantfile`, the cap and the 409, the questions (keyed by the pair and the port, the 8 per sender, the mute, `already_decided`, the scopes), the change-log lines per source, the mark on the network against a lost store (restricted comes back restricted), expiry of a `once`. A guest's text never reaches a rule: a test with a hostile hostname and a zone name. |
| **Unit, engine and API** | The engine sends the policy at a start, at a change and at the daemon's start; refuses a rule on an environment that is not routed naming `/egress/peer_network`; refuses a change of level away from routed while there are rules; the apply-first-keep-second order (a helper that refuses leaves no rule); a name that is not a machine is refused naming `/from`. `api/egress_contract_test.go` compares the new types with the contract; `validate_test` for the refusals. |
| **Fakes** | `isolatetest` learns the new model, counters and a denied set; the fake Incus is unchanged (rules are not an Incus object). |
| **Podman scenarios** (containers; real Incus; under `flock` and a memory cap; each with a **control**) | `isolate_peers_rules`: `a`, `b`, `c` routed. Control: `open`, every pair connects (P3). Restricted with no rule: nothing connects, ping included, DNS names still resolve, `a` to the gateway's two ports (transparent) still works. `a -> b:5432` allows `a` to `b:5432` and nothing else (`a -> b:5433`, `b -> a:5432`, `a -> c:5432` all fail), UDP and icmp likewise; a deny beats an allow; a once expires; changing rules **cuts a running connection** (a long TCP stream from `a` to `b` stops after the allow is deleted: the control is that it ran before); a large UDP datagram crosses an allowed pair; counters move on the rule that matched; the denied list names `a`, `b`, 5433 and counts; machine destroyed and made again keeps the rule by name and a third machine on its address does not get it; `wei-isolate` restarted, the table deleted (forwarding goes off, then the table and the rules come back), the daemon restarted, `egress.json` removed (restricted stays restricted). `isolate_peers_rules_vagrantfile`: the three `spec_rules` modes, `peer_default`, the refusals naming the key. `isolate_validation` gains the refusals (filtered, open, a level change away from routed, an unknown name). **Hostile** (`isolate_peers_rules_hostile`): `a` forges `b`'s address and MAC to use `b`'s allow (the filter drops it, the rule's counter does not move); sends a fragmented and an `invalid` packet and a bare ACK across a denied pair; opens connections to a denied port at line rate (the list and the questions stay bounded, `b` and `c` keep their allowed flow above a floor); scans every address and port (the eight and the mute); opens as many connections as it can to an allowed port (the **conntrack** observation: whatever the number is, it is recorded, not asserted, until S-P3). |
| **VMs** | The same on `--target host` in a WSL distribution made from our image (AGENTS.md; ask first), for a tap behind routed peers, which is itself unproven (P3). |
| **Browser** | vitest for the card, the block and the denied list; Playwright for the add row, the mode switch with its dialog, an **Allow** from the denied list, the peer card in the tray (decide, a second window, "already decided"), the Vagrantfile's rules without a delete button, the not-routed sentence. A11y as the tray's. |

## Phasing

Each step ships and is tested alone; the order puts what is safe first.

**S-P (spikes, one day, podman, before P4a).** S-P1: the nft pieces (rule comments and their listing, `update` with `timeout` and `size`,
the concatenated key, per-element counters, `limit rate`, `icmp type`, `tcp dport` sets) on nft 1.0.9 and 1.1.3 and the 6.6 kernel, and the
JSON listing of each. S-P2: reject (does the generated reset or unreachable pass `output`? with a limit?). S-P3: conntrack (the flush, loose
pick-up, the hiccup, the cost and the table size with a connection flood, `open` against `restricted`, fragments). S-P4: a deleted or flushed
table (how long a restricted bridge routes with no drop, the forwarding-off-first fix, an nftables event subscription).

**P4a. The helper and the daemon, person only.** The new model, the script, the flush, `stats`, the port-name resolution, the heal's order; the
store, the engine's sync (start, change, daemon start), the API and CLI for rules and the mode, the change log, the refusals (not routed, a level
change); the scenario `isolate_peers_rules`. No questions, no Vagrantfile, no web. Exit: the scenario and the unit tests above.

**P4b. The Vagrantfile.** `peer_rules`, `peer_default`, `spec_rules`, `Adopt`, the refusals; `isolate_peers_rules_vagrantfile`.

**P4c. What was denied.** The denied set and list, the counters in the API, the aggregated audit lines, `wei peers denied`; reject if S-P2 says
so. Exit: the denied list in the hostile scenario.

**P4d. Questions and limits.** The `kind: peer` card, the scopes, the mute, `egress.peers.ask`; the per-sender limit if S-P3 asks for it.

**P4e. The web UI.** The block in the Network section, the toggle, the add row, "Denied recently", the tray's card, the docs and pictures.

P4a to P4c are worth building before routed has users, because they are the reason to choose routed and they exercise it. P4d and P4e are
better after first users have run routed (question 2 of peers-isolation.md), so the cards are shaped by what they actually hit. Both are
proposals for the owner (question 11).

## What I did not verify

- **Nothing here was run.** No test, no scenario, no nft, no real Incus. Every claim about the code is from reading the files named; every
  behaviour of the new design is a proposal.
- The **nft pieces**: rule comments and how nft 1.0.2, 1.0.6, 1.0.9 and 1.1.3 list them; dynamic sets with `timeout`, `size`, element
  counters and a concatenated key with `th dport`; `update` after a `limit`; `icmp type echo-request` in the same rule as `meta l4proto icmp`;
  anonymous port sets with ranges. (S-P1.)
- **Conntrack**: whether the default rule's traffic is tracked now; the flush with the library's filter inside the unit's sandbox; the loose
  pick-up; the cost and the table's behaviour under a flood; that fragments are reassembled before `forward` on this kernel.
- That a **generated reject** passes the table's `output` chain. (S-P2.)
- **Timing**: how soon after an answer a TCP retransmission goes through; the length of TCP's own retries (from memory).
- **Whether the helper's rules and the guests agree** on a real VM, on Windows (never run, P3), on Ubuntu's network manager: all as unproven as
  routed peers themselves.
- That **no product feature** opens a connection from one machine to another (read for the peer sync only).
- The **web UI** parts are the plan of the existing components (`EnvEgress.tsx`, `EgressPrompts.tsx`), not read line by line.
- The **egress store's file format** for a new top-level key, and the `Adopt` call's shape in the API for two kinds (read in `internal/egress/api.go`
  and `policy.go` for names, not for every caller).

## Open questions for the owner

Each has the recommendation I would build.

1. **Where rules work.** Only on `routed`; on `filtered` and `open` they are refused naming `/egress/peer_network`, and a change away from
   routed is refused while rules exist. No layer-2 filtering in `filtered` mode. *Recommended: yes.* It keeps one enforcement point with
   conntrack and never lets a person believe in a wall that is not there; the price is that rules need the opt-in level.
2. **The mode and the default.** `open` by default, `restricted` as a separate switch, deny beats allow, the mode is restricted if either a
   person or a Vagrantfile says so; the first allow rule does **not** flip it (it offers to). *Recommended: yes.* It is what "nothing changes
   until someone writes a rule" means in the owner's own words.
3. **Rules are by machine name only**, compiled by the daemon to the port's name and by the helper to an address in one apply; no address, no
   zone name, no alias, no groups (a CLI list makes several rules). *Recommended: yes.* A name the guest or a plugin can change must never
   be what a firewall rule follows.
4. **The Vagrantfile.** Its allow rules follow `egress.spec_rules` (`honor` by default, `propose` holds them for adoption); its deny rules and
   `peer_default = :deny` always hold; allow rules without `peer_default = :deny` are refused naming the key. *Recommended: yes*, consistent
   with the owner's answer on egress (decision 8) and with plugin-egress.md except that nothing here holds a credential.
5. **A denied connection is dropped, not held**, and shown as counters, a denied list and, with `ask`, a card that says "dropped, allow and
   run it again". Holding it would need a userspace verdict in the privileged helper. *Recommended: yes, not held.*
6. **Drop or reject.** Drop in P4a; reject (a reset for TCP, a rate-limited unreachable for the rest) only if spike S-P2 shows the host's own
   firewall lets the answer out. *Recommended: yes,* because a developer's `web -> db` should fail at once with "refused", not after two
   minutes; and still no reply the table's `output` chain would drop.
7. **A change of rules cuts the connections it no longer allows** (conntrack entries of the bridge deleted by the helper, through the netlink
   library it already links). *Recommended: yes.* Without it a deleted rule or a new deny is not a wall for any connection already open.
8. **The mode survives a lost store as a mark on the isolated network** (`user.wei.peer_mode`), so that losing `egress.json` never makes an
   environment `open`; and a restricted bridge's table that goes missing turns the forwarding off before it is made again. *Recommended: yes.*
   Both close a fail-open that P3's default never had, because P3 had nothing to fail open to.
9. **Limits.** 200 rules per environment (`egress.peers.max_rules`), one nft rule per rule, linear; the concatenated-set shape only after a
   measured need; a per-sender limit of new connections after S-P3 measures the conntrack cost. *Recommended: yes.* Restricted mode makes
   peer traffic go through the host's conntrack, which the default does not (not verified); that is a cost of rules and the docs say so.
10. **ICMP.** `icmp://` means echo request only, and a person who wants a ping between machines writes it (`* -> icmp://*`); it is not part of
    the mode's default. *Recommended: yes.* Everything the person does not write is denied in a restricted environment, and a surprise on the
    first ping is small next to a rule that passes redirects.
11. **When.** Build P4a to P4c (rules, Vagrantfile, the denied list) after the spikes and before routed has users, since they are what routed
    is for; P4d and P4e (cards and web) after the first users have run routed. *Recommended: yes.* The cards and the block are the part most
    shaped by how people use it.
12. **Questions on by default?** `egress.peers.ask` true, as egress's `ask` is, with the same caps and mute. *Recommended: yes,* once P4d is
    built; until then the denied list is the signal and nobody is interrupted.

## The owner's answers (2026-12-29)

"I'd follow the recommendations for peer rules": the 12 open questions are answered as recommended. Next: the spikes S-P1 to S-P4, then
P4a to P4c (rules, the Vagrantfile, the denied list) before routed has users; P4d and P4e (cards, web) after the first users have run routed.

## Measured: S-P1 to S-P4 (2026-12-29)

Done in private namespaces (`unshare -rnm` on this WSL machine: nft 1.0.9, kernel 6.6.87.2) and with `podman run --privileged` (the test image: nft
1.1.3 on Debian 13; `ubuntu:24.04`: nft 1.0.9; `debian:12`: nft 1.0.6). No Incus, no VM. What the spikes say, and what they changed in the design:

**S-P1, the nft pieces. They work, with one correction to a fact of the design.** The restricted script (rule `comment "pr_xxxxxxxx"`, `tcp dport { 5432, 6000-6010 }`,
`meta l4proto icmp icmp type echo-request`, `ct state new limit rate 200/second burst 400 packets update @denied_B {ip saddr . ip daddr . meta l4proto . th dport
timeout 10m} counter drop`, dynamic sets with `timeout` and `size`) applies and behaves the same on nft 1.0.6, 1.0.9 and 1.1.3.
- **Ubuntu 24.04 ships nft 1.0.9, not 1.0.2** as the design said. 1.0.2 itself was not tried.
- JSON listing: `comment` is a key of the rule; nft drops the `meta l4proto` that `icmp type` or `tcp dport` makes redundant; a one-element set is listed as a scalar;
  **nft merges overlapping and adjacent ports of an anonymous set** (`{80, 81, 82-90}` is listed as `80-90`), so the checker compares ports canonically
  (`portsOperand`, `canonicalPorts`); 1.1.3 lists chains before sets, 1.0.x sets before chains (as P3 found).
- A dynamic set's elements list as `{"elem":{"val":{"concat":[...]},"timeout":600,"expires":597}}`; the set flag `counter` gives a counter per element (1.0.9 and 1.1.3).
- **A full set: `update` fails, the rule BREAKs and the packet falls to the next rule.** Size 8 and 100 SYNs: 16 counted by the limited rule, 84 by the drop that follows. So the
  unconditional drop at the end of the chain is not optional; it is what makes a failed `update` safe.

**S-P2, reject. Feasible, not built (the owner allowed drop in P4a).**
- `reject with tcp reset` in `forward` works even with `oifname @bridges drop` in `output`: on this kernel the RST generated for a forwarded packet does not traverse the
  `output` or `postrouting` hooks (probe counters 0, the control, a reset made by the host itself, 1). That is kernel behaviour, not a promise: it needs to be re-measured on a
  kernel other than 6.6.
- The ICMP unreachable (admin-prohibited) **is** dropped by an `output` chain that drops the bridge, unless `oifname B ct state established,related accept` comes first. The kernel limits ICMP
  errors to about 1 a second per destination.
- A `limit rate 20/second burst 40` before the reject and the final drop after it: 300 SYNs gave 171 refused and 129 timeouts; without the final drop, what is over the limit falls to the
  policy, which accepts.
- So P4c can offer reject for TCP; for the rest it needs the `output` accept and gives one answer a second. Nothing changes in P4a.

**S-P3, conntrack. One design change: no bulk flush.**
- ctnetlink works inside a user namespace's network namespace.
- **Open mode tracks no peer flow** (the default rule has no `ct`, and there is no nat): count 0; restricted tracks them (1); a transparent-egress `nat` chain tracks peer flows even when open.
  So conntrack's cost is a cost of rules, as the design said, and it is paid on a bridge that has the nat chain already.
- `nf_conntrack_tcp_loose` is 1 (a flow the table has not seen is picked up in the middle); that is why a cut is needed at all.
- **A bulk flush hurts**: a request and response stream saw no hiccup (at most 1.3 ms), but a **stream where only the server pushes stalls for good** after the flush: the client never sends,
  nothing re-creates the entry. The design said "flush"; the code **deletes only the flows the new policy would not allow** (`RoutedPlan.Allows`), and keeps the rest. An allowed
  connection is not touched by a change that does not concern it.
- The cost of the library's `ConntrackDeleteFilters`: it loads the table. 50,000 flows: 159 ms and 34 MiB; delete 2.4 s. 262,143 flows: list 778 ms, **165 MiB RSS** (the unit has
  `MemoryMax=128M`) and 12.7 s to delete. So the helper has its own **streaming dump and a second socket for batched deletes** (`conntrack_linux.go`): memory is the batch, not the table.
- A table filled to 262,144 with unreplied UDP did not stop a new TCP connection (early drop). A flood of assured TCP flows was **not** measured.
- Fragments: conntrack reassembles them before `forward`. A 4000-byte UDP datagram of an allowed pair passes; one of a denied pair times out; a non-first fragment with no first one is never delivered.
- Not proved: the unit's sandbox (`RestrictAddressFamilies=AF_UNIX AF_NETLINK`, `SystemCallFilter`) with ctnetlink (the scenario is the proof), and a conntrack entry of another environment whose
  bridge has the same /24 hash would be taken for this bridge's by the prefix and cut once, wrongly.

**S-P4, a deleted table. The gap is real and the two fixes work.**
- After `nft delete table inet wei_isolate` the bridge routes **everything**: the denied port is reachable. `forwarding=0` on the bridge closes all; making the table again and then `forwarding=1`
  restores it.
- `nft monitor` (the subscription `NFNLGRP_NFTABLES`, group 7) delivers the event 2.7 to 4.2 ms after `delete table`, `flush ruleset` and `flush chain`. Our own apply (one transaction) makes about 22
  events, so the watcher only pokes the heal and the heal reads the state (it does not read the events). The gap goes from at most the heal's 10 s to milliseconds.

**Contradicted:** no owner decision. The design's "flush" and its "Ubuntu 24.04 has nft 1.0.2" were corrected as above.

## As built: P4a (2026-12-29)

The helper and the daemon, person only: the model, the script, the cut, `stats`, the heal, the mode, the daemon's sync, the API, the command line, the
refusals, the 200-rule limit. Not built: P4b (the Vagrantfile), P4c (the denied list, reject), P4d (cards), P4e (the web UI). Nothing in the model stops them: the helper's
`PeerRule` has an id and a source-neutral action, the store's records have `source` and `created_by`, the stats call can return more.

**Where it is**
- Helper: `internal/isolate/routed.go` (`PeerRule`, `Routed{Only, Rules}`, validation, the plan and its script), `verify.go` (the strict check, `Stats`), `conntrack*.go` (the cut: streaming dump,
  batched delete, `Conntrack` interface), `routedsrv.go` and `portsrv.go` (a change owes a cut, the cut is done under the lock), `server.go` (`stats` op, `heal`, `watchTables`),
  `watch_linux.go` (the nft subscription), `client.go`, `isolatetest/` (fakes: nft grammar, conntrack, stats). `cmd/wei-isolate/main.go` wires `NetlinkConntrack` and `WatchTables`.
- Daemon: `internal/egress/peers.go` (the store: rules, mode, the limit, `syncPeers`, the change log), `policy.go` (`peers` in `egress.json`), `internal/engine/incusengine/peers.go` (the mark
  `user.wei.peer_mode` on our own network, `PeerApply`, `PeerState`, `syncRouted` with the policy), `internal/daemon/egress.go` (the host's adapter), `internal/rest/provision/egress.go` (the handlers).
- API (`api/openapi.yaml` first): `GET /environments/{env}/peers`, `PUT .../peers/mode`, `GET`/`POST .../peers/rules`, `DELETE .../peers/rules/{id}`; change kind `peer-rule`; codes
  `peer_network_not_routed`, `peers_apply_failed`. CLI: `wei peers status|allow|deny|rules [rm]|mode` (`internal/vagrantcli/cmd_peers.go`). Docs: `docs/egress.md` "Between machines", `docs/cli.md`, `docs/configuration.md`.
- Tests: `internal/isolate/rules_test.go`, `conntrack_linux_test.go` (the kernel's, under `unshare -rn`), `internal/egress/peers_test.go`, `internal/rest/provision/peers_test.go`,
  `internal/vagrantcli/peers_test.go`; the scenarios `isolate_peers_rules` (podman), `isolate_peers_rules_api` (fake), `isolate_validation`, and `isolate_peers_routed` (moved to the new model).

**How it behaves** (as designed unless it says otherwise)
- A rule is `id` (`pr_` and 8 hex), action, `from` and `to` (a machine's name or `*`), protocol and ports. The daemon sends the **names of the machines' ports** (`wp` and 10 hex, computable before the machine
  exists); the helper resolves them in the same apply as the ports, so a machine made again under its name is in the rule.
- The helper writes deny rules, then allow rules, in `forward`; with `Only` nothing else passes (`ct state invalid drop`, then a counted drop); with no `Only` the P3 set-based accept is
  kept, and an allow rule is **inert** (shown as such) until the mode is restricted.
- A change that takes something away cuts, once, the flows the new policy does not allow. A cut that fails is **owed** and retried by the heal; it is not a failure of the call (the policy is already
  in force); `cut_pending` says so.
- The heal turns forwarding **off on every routed bridge** before it writes the table again and turns it on only when the table checks out strictly; the nft subscription calls it within milliseconds.
- The mode is a mark on the isolated network (`user.wei.peer_mode=restricted`, only on a network wei made); a lost store gives `restricted` with nothing allowed (`mode_source: network_mark`),
  never open. Opening again takes the mark away.
- The daemon sends the policy at each change, at a machine's start and at its own start (a digest per environment keeps `Reconcile` from sending twice). At most `egress.peers.max_rules` (200) rules.
- Refused naming the field: filtered or open levels (`/egress/peer_network`, also when the environment has no routed machine), a level change away from routed while rules or `restricted` exist
  (`/machines/N/egress/peer_network`), an unknown machine (`/from`, `/to`), the same machine on both sides, ports on `icmp` or `any`.

**PROPOSED decisions** (design silent or open; the conservative choice taken)
1. The helper sorts: deny rules first, whatever the order sent. 2. An allow rule in an open environment is inert, not refused. 3. Forwarding goes off for all routed bridges while the table is missing, not
only the restricted ones (an open bridge with no table routes to the network too). 4. A failed cut is owed, not an error. 5. A helper without a conntrack (a program that cannot cut) does not turn on a
restricted bridge it reads from its state (fail closed). 6. A machine "exists" if the environment has an instance of that name (not the stored spec). 7. The same rule twice is the rule that is there
(idempotent, same id). 8. Ports are `{from, to}` objects, not a string; the CLI parses `5432,6000-6010`; there is no `rule` string in the API. 9. No PATCH of a rule: delete and add.
10. The helper's `MaxPeerRules` is 1024 and the daemon's default 200; the daemon's limit is the one a person meets.

**Unproven** (no VM, no Windows, no WSL distribution was used)
- Everything on a VM's tap and on a Windows guest; nft 1.0.2; kernels other than 6.6.
- A conntrack entry of a second environment with the same /24 hash wrongly cut once; a flood of assured TCP flows; an open to restricted change while an idle server-push-only stream
  exists (it is cut, and nothing re-creates it, by design).
- Reject, the denied list, the Vagrantfile, cards and the web UI: not built.

**Run (podman, real Incus 7.7, containers only, 2026-12-29 and 30):** `make e2e-podman E2E_ARGS='isolate_*'`: 10 of 10 passed in 9m02s (`isolate_peers_rules` 2m13s,
`isolate_peers_rules_hostile` 33s, `isolate_peers_routed` 1m32s on the new model, `isolate_validation` 1s); `isolate_peers_rules_api` is the same API on the fake target. What that proved,
beyond the unit tests: the unit's sandbox is enough for ctnetlink (the cut) and the nft subscription, with no change to `wei-isolate.service`; Incus takes and returns the `user.wei.peer_mode` key on our
network; a running stream through an allowed rule stops when the rule is deleted (control: bytes were arriving); a large UDP datagram crosses an allowed pair; ping and UDP are rules of their own;
a machine made again under its name is in the same rules; a restart of `wei-isolate` and a deleted table bring the rules back; and a lost store is restricted, never open.
- **Found by the scenario, not by a unit test:** after a daemon restart with the store deleted, the status says `restricted` (from the mark) at once, but the helper holds the old rules until the daemon's
  next `Reconcile` sends the empty policy (a moment). It is never open; it is stale for a moment. The scenario waits for the empty policy; it is a limit of "sent at the daemon's start" (not before the
  daemon has seen the machines), recorded here, not changed.
- `isolate_peers_rules_hostile` (raw packets from the guests, a sniffer on the target): c's SYNs with a's address are not delivered (the rule follows the port the packet came in by); a's own SYNs
  to the allowed port are (the control); a bare ACK to a port with no rule is not delivered (conntrack's loose pick-up makes it a `new` flow, which the end of the chain drops); non-first fragments with no first one are
  not delivered; a scan of 4000 ports from each of two machines reached no port but the allowed one, counted 7000 or more drops, and the allowed port served after it. The host's conntrack table had 64
  entries after the scan (observed, not asserted): dropped packets do not leave entries.

## As built: P4b and P4c (2026-12-30)

The Vagrantfile's rules (P4b) and what was denied (P4c): the helper's denied lists and reject, the daemon's reading of them, the API, `wei peers denied`, the audit lines, the per-rule
counters. Not built: P4d (cards, questions, limits per sender) and P4e (the web UI). Nothing here stands in their way: a denied tuple has sender, receiver, protocol and port by machine
name, which is what a card needs; the rule records have `source` and `declared_by`.

**Where it is**
- Helper (`internal/isolate`): `routed.go` (the denied sets, the chain `deny_<bridge>`, `denyRules`, the probe), `verify.go` (`enforcedDenial`, the strict check of the new shapes, `StatsOf` counts the
  jump), `denied.go` (`DeniedOf`: reads both sets of the listing; IPv4 only), `server.go`/`routedsrv.go`/`client.go` (op `denied`), `isolatetest/` (`SetDenied`, `AddDenied`, the nft grammar of
  `update`, `jump`, `reject with tcp reset`, set attributes). Goldens in `testdata/nft-list-*.json` come from nft 1.0.9 under `unshare -rn` (`nft-list-denied.json` has real elements with counters).
- Daemon: `internal/egress/peers_spec.go` (`SyncPeerSpec`, `AdoptPeerRules`), `peers_denied.go` (the reading, the audit, last use), `peers.go` (spec records and `SpecDeny` in `PeerEnv`, `sendOf`, the
  mode), `internal/engine/incusengine/peers.go` (`PeerDenied`: addresses to names from the engine's own cache of its machines), `internal/daemon/egress.go`, `internal/rest/provision/egress.go`
  (`syncPeerSpec`, `getPeersDenied`, adopt with `peer_rules`).
- API (`api/openapi.yaml` first): `EgressSpec.peer_default` and `peer_rules`, `PeerRule` (`source` person|vagrantfile, `declared_by`, `held`, `bytes`, `last_hit`), `GET /environments/{env}/peers/denied`
  (`PeerDenied`), `EgressLogEntry.peer` and kind `peer_deny`, `EgressAdopted.peer_rules`, `mode_source: vagrantfile`, code `mode_from_vagrantfile`. Validation in `api/validate.go` (`validatePeerRules`).
- Vagrantfile: `loader.rb` (`peer_default`, `peer_rules` in `IncusProvider::SETTINGS`, `store_peer_rules`), `types.go` (`PeerRule`), `vagrantcli/mapping.go` (`peerRules`: the string grammar is `ParsePeerRule`,
  the one of `wei peers allow`). One Ruby file serves both interpreters (the built-in one and the host's Ruby); **no Ruby is installed here, so the host-Ruby path was not run** (the code is plain Ruby 2.7 and mruby).
- CLI/docs: `wei peers denied`, `wei peers` shows source, held and last use; `docs/egress.md` ("A Vagrantfile's rules", "What was denied"), `docs/cli.md`, `docs/configuration.md`, `docs/vagrant-compat.md`.
- Tests: `internal/isolate/denied_test.go`, `internal/egress/peers_spec_test.go`, `peers_denied_test.go`, `api/validate_test.go` (`TestPeerRulesOfASpec`), `internal/rest/provision/peers_test.go`,
  `internal/vagrantfile/builtin_test.go` (`TestPeerRulesOfTheProviderBlock`), `internal/vagrantcli/peers_test.go`; the scenarios `isolate_peers_rules_vagrantfile` (podman), the new parts of `isolate_peers_rules`,
  `isolate_peers_rules_hostile` and `isolate_peers_rules_api` (fake).

**How it behaves**
- The Vagrantfile's rules are records of source `vagrantfile`, declared by the machine whose block lists them, replaced as a set by each `up` (`SyncPeerSpec`: a rule that did not change keeps its id; a
  Vagrantfile that did not change writes nothing; lines `sync_add`, `sync_remove` and `mode` in the change log, by `vagrantfile`). `egress.spec_rules` decides the allow rules: `honor` puts them in the host's
  table, `propose` and `ignore` keep them out and the list says `held` (`proposed: ...` or `ignored: ...`). **Deny rules and `peer_default = :deny` always hold.** The environment is restricted when a person
  said so or the Vagrantfile did (`mode_source: vagrantfile`); a person cannot open what the Vagrantfile closes (`409 mode_from_vagrantfile`), nor delete its rules (`409 rule_from_vagrantfile`).
- `wei egress adopt` (`POST .../egress/adopt`) turns the Vagrantfile's allow rules between machines into the person's own (count in `peer_rules`); they stay when the Vagrantfile drops them; its deny rules stay its own.
- Refused naming the key (`api/validate.go`): `peer_rules` or `peer_default deny` on peers that are not routed (`/machines/N/egress/peer_rules`, `.../peer_default`, code `peer_network_not_routed`), an allow rule with
  no `peer_default` deny anywhere in the environment (`.../peer_default`), `peer_default deny` on some machines and not on others (the machine that lacks it), a name that is not a machine with isolation peers
  (`.../peer_rules/N/from|to`), a machine to itself, ports on icmp or any, a backwards range. A rule that the daemon's own check refuses later (the cap, `egress.peers.max_rules`) is left out and logged, the rest is kept.
- **The denied lists.** For a bridge that is restricted or has a deny rule, the table has two dynamic sets (`denied_<bridge>` for tcp and udp by port, `denied_np_<bridge>` for the rest, 10 minutes, 1024 and 256 entries, an
  `update` that is rate limited at 200 and 50 a second) and a chain `deny_<bridge>` that every denial jumps to: it lists the tuple, rejects TCP with a reset (20 a second, burst 40) and drops. The helper reads the
  sets, the daemon turns the addresses into machine names from its own table of cards and counts: **never a guest packet**. The count of a tuple is how often the host listed it (the rate limits it); the exact
  number is the bridge's `drops`. A full set sets `full` (the rules still hold: `update` that fails makes the rule not match, and the end of the chain drops). The daemon reads the list at each reconcile only when the
  counters moved, and when asked.
- **Reject.** Decided by measurement (below): TCP is answered with a reset, everything else is dropped.
- Audit: one line, kind `peer_deny`, for each sender, receiver, protocol, port and minute (`wei egress log`); `GET .../egress/log` entries carry `peer: {from, to}`. Per rule: `hits`, `bytes`, `last_hit`.

**Measured (2026-12-30; netns lab under `unshare -rnm`, nft 1.0.9; nft 1.1.3 from the test image checked for the script and the strict check)**
- `reject with tcp reset` reaches the sender at once, from the forward hook, on kernel 6.6: the client gets `ECONNREFUSED` in 0.0 s (control: a dropped packet waits for the timeout), one count per SYN, no retransmits.
- **`reject with icmpx admin-prohibited` is sent but never arrives.** The kernel answers a packet that it forwards back out of the interface it came in by with an ICMP redirect first, and the redirect
  and the unreachable draw from one per-destination token (`OutRateLimitHost` rises for every unreachable). With `send_redirects` off on `all` and on the bridge the UDP client gets `EHOSTUNREACH` at once and ping says
  "Packet filtered". But `all.send_redirects` is OR-ed with the device's and defaults to 1, and we may not change a sysctl that is not ours. So: **TCP is rejected, all else dropped**. The scenario checks the TCP
  case on a real Incus; UDP and ICMP are dropped, which is what P4a did.

**PROPOSED decisions** (design silent, open, or measured against; the conservative choice taken)
1. Reject TCP only (above); the design said "rate-limited unreachable for the rest" and the measurement says it does not arrive. 2. One chain per bridge that all denials jump to (a `limit` that is over its rate
would let a deny rule fall through to an allow rule below it; the jump cannot). 3. The lists exist only for a bridge that can deny (restricted, or with a deny rule); an open bridge with no deny rule has no list. 4. The
helper's probe `nft_peer_rules` includes the new pieces, so a host that lacks any refuses routed rules with the part named, instead of dropping the list. 5. `count` is how often listed, and `full` replaces "N more".
6. IPv4 only (as the rest of routed peers). 7. `peer_default` is compared as the effective value across the machines of the environment (absent is allow), and `deny` on one machine means the environment. 8. A Vagrantfile cannot say
`peer_default :allow` to override a person's `restricted`: restricted is restricted when either side says so. 9. A rule in the Vagrantfile that names a machine with isolation other than peers is refused, even if that
machine is in the Vagrantfile. 10. The `peer_deny` audit kind is aggregated by the minute like `deny`; an entry names the two machines in `peer` and the sender also in `machine`. 11. Adopt takes one call for both kinds (a person who
adopts egress rules adopts the peer rules too). 12. `PeerHost` is unchanged; `PeerDeniedHost` is an optional second interface so that a host without the list still works.

**Run (podman, real Incus, containers only, 2026-12-30):** `make e2e-podman E2E_ARGS='isolate_*'`: 11 of 11 passed in 10m26s (`isolate_peers_rules` 1m40s with the denied list, the audit lines, the counters, `wei peers denied` and the
reset check; `isolate_peers_rules_vagrantfile` 1m52s, new; `isolate_peers_rules_hostile` 32s with the bounded list after a scan of 4000 ports from two machines). The reset check on the real Incus: a denied TCP connection
fails with "Connection refused" in under 1.5 s (the scenario asserts it; control: the allowed port connects, and a datagram to a denied port gets no answer), so the drop fallback was not needed.
`isolate_peers_rules_api` (fake target, the Vagrantfile's modes and refusals through the API) passes in `make e2e-fake`.
- Two faults of the scenarios, not of the product, found by the first podman run: a list field that is left out of the JSON when empty (`held`, `port`) read as a key with `x["held"]`.

**Unproven**
- Host Ruby: no Ruby is installed here, so `loader.rb` ran only through the built-in interpreter. Windows machines, VMs, nft 1.0.6 (Debian 12; S-P1 had the earlier shape), IPv6.
- The reflection of resets: a machine that sends a TCP SYN with another machine's source address draws a reset to that machine (from the host, limited to 20 a second for the bridge). Bounded, not prevented.
- Whether ICMP errors could be had where `send_redirects` is off on the host: the host's setting is not ours to change, so it was not pursued.


### P4b and P4c's proposed decisions, taken (2026-12-30)

All 12 proposed decisions in "As built: P4b and P4c" are taken as proposed, by default. Rejects stay TCP-only (RST); UDP and ICMP are dropped, since the ICMP unreachable shares a rate token with the host's redirect and `all.send_redirects` is not ours to change. Open: the host-Ruby Vagrantfile path has not run, and Windows, VMs, IPv6 and nft 1.0.6 are unproven.
