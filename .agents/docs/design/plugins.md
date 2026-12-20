# Plugins: what one is, how it is reached, how long it lives (design, 2026-12-25)

Status: **the one place that defines a plugin.** Phase 0 (the generic relay and the service contract) is **built**, see "Phase 0, as
built". Phase 1 (the mechanism, with `certs` as a stub) is a plan below, not built. What the owner decided is marked *(owner)* with the
date; everything else is **proposed** and listed again in "Open questions".

It replaces the parts of [gossip.md](gossip.md) ("Gossip is a plugin"), [cert-manager-plugin.md](cert-manager-plugin.md),
[registry-plugin.md](registry-plugin.md) and [volumes.md](volumes.md) ("Plugins") that say what a plugin is. Where they disagree with
this file, this file wins; "What each document must change" says what, and those documents carry a pointer to it. The architecture
review of 2026-12-25 (High 4 and High 7) is the reason the file exists: four designs described a plugin four ways.

## What a plugin is

A **plugin** is a service of one environment, made of:

1. **A container** the daemon makes for the environment from an image we ship, and supervises (start, restart, update, stop). It has no
   network card (`isolation: alone`) unless its manifest asks for an egress rule, and then the daemon decides.
2. **A manifest**, internal to the package (Go, validated at start; no file a person or a project can write). It names the plugin, its
   image, its volumes, its endpoints and who may call each, what it may ask of the daemon, and its limits.
3. **An API** that machines and the host reach **only through the daemon**, which says who is calling.
4. **A volume** for its data, which belongs to the environment and not to any machine.

A plugin is **never a machine**: it is not in the Vagrantfile, not in `wei status`' machines, not counted by `destroy` of the last
machine, not offered to egress, introspection or tailnet as a machine, and its container can't be named by a person's `wei up/ssh/destroy`.
Where the web UI shows it (an environment's plugin list), it says "plugin".

## What is decided and what is proposed

| # | Decision | By |
|---|---|---|
| 1 | `certs` is the first plugin; the mechanism is built for it; Gossip and the registry reuse it. | owner, 2026-12-23 |
| 2 | **The plugin holds its CA's keys** (each environment has its own CA; a compromised plugin reaches one environment's machines). | owner, 2026-12-23 |
| 3 | **Inspection requires the `certs` plugin**: an inspect rule is refused, naming the field, in an environment without it. | owner, 2026-12-23 |
| 4 | **A plugin's data is a volume of the environment** (`source: plugin:<name>`): destroying machines, the last one included, never touches it; removing the environment asks keep or delete, as for every volume. *Amended 2026-12-27: removing the environment deletes it, no question (see the answers of 2026-12-27, 4).* | owner, 2026-12-25, amended 2026-12-27 |
| 5 | **First-party plugins only, for now.** The manifest is internal, shaped so third parties could come later; no manifest signing, marketplace, or install from a URL. | owner, 2026-12-25 |
| 6 | **A generic relay first**: one service contract and one guest relay, an existing feature moved onto it, then the mechanism on top. | owner, 2026-12-25 |
| 7 | Plugin instances are a **separate kind** with their own marker and their own name space (below). | proposed |
| 8 | **One delivery mechanism** for everything a machine reaches: a relay socket (or loopback port) in the machine, carried by the generic relay. | proposed |
| 9 | One key rule: the plugin holds the keys of **what it issues for the environment as a service** (the CA); the daemon holds the keys that **act with a person's authority** (SSH signing, upstream credentials, the registry's signing keys). | owner, 2026-12-25 (the recommendation, accepted) |
| 10 | The zone is `<name>.wei.internal`, where `<name>` is the environment's name folded to a DNS label; no per-environment override in phase 1. | owner, 2026-12-25 (the recommendation, accepted) |
| 11 | Build order: phase 0, phase 1 (mechanism + `certs` stub), `certs` phases, then Gossip, then the registry. | owner, 2026-12-25 (`certs` first on 2026-12-23; Gossip before the registry accepted) |

## Reconciling the contradictions of the review (High 7)

| Contradiction | What the documents said | What stands |
|---|---|---|
| **Key custody** | certs: "the keys stay in the daemon" (the plan) vs the owner's decision 2 (in the plugin); registry decisions 4 and 5: keys and credentials stay in the daemon. | Decision 2 for the CA. Rule 9 reconciles the two: the registry's signing keys and upstream credentials stay in the daemon (they act for a person, with confirmation); the CA lives in the plugin (it is the environment's own authority). The `x509-sign` callback of the certs plan **goes**; the callback API has no signing call. |
| **Inspection needs a plugin** | The review recommended a daemon CA that works without `certs`. The owner decided the opposite (decision 3). | Decision 3 stands. Consequence, said in the UI and the docs: with the plugin down, an inspected connection **fails closed** (refused, naming the plugin), never goes through uninspected or with another CA. The cost is a plugin that must be as available as the proxy; phase 1 builds supervision and restart first for that reason. The review's question 5 is asked again at the end, with this consequence stated. |
| **Build order** | gossip: "mechanism built with the certificate plugin"; certs: "plugin first"; registry decision 6: "Gossip first". | Decision 11. Registry decision 6 means only "after Gossip" now; the mechanism is not built with Gossip. |
| **Three delivery models** | gossip: a socket per plugin in each machine plus `wei-agent plugin call`, `git-remote-wei` over a `gossip/1` stream, MCP tools; registry: the agent listens on `127.0.0.1:5000` and carries connections; certs: files projected from a volume, plus ACME on `localhost:8555`, plus `wei-agent cert get`. | One mechanism (decision 8): the generic relay. A manifest endpoint of kind `socket` or `loopback` makes the agent listen (a Unix socket, or a port on the machine's loopback) and carry each connection to the daemon, which routes it to the plugin. `git-remote-wei`, `wei-agent plugin call`, `wei-agent cert get`, the registry's `localhost:5000` and the ACME directory are all clients of such a listener. Files the plugin delivers to machines go through a **volume** (volumes.md), not a third path. |
| **Lifetime** | volumes: the last `destroy` removes the environment's volumes (a plugin's too); gossip: destroying the environment asks first; certs: "destroying the environment destroys the root". | Decision 4. The plugin's container and volume are not machines' and not counted. `destroy` of machines touches neither. Deleting the environment asks keep or delete for the volume (certs' CA included: deleting it means everything it issued stops being trusted, which the question says). *Amended 2026-12-27: it deletes the volume and asks nothing about it.* |
| **The zone name** | certs open question 2: `<env>.wei.internal` or per environment; egress and the registry docs use it unannounced. | Decision 10, because environment names allow dots, capitals and underscores and a DNS label doesn't. Folding is the one `InstanceName` uses (`internal/machine/names.go`); two environments that fold alike have separate zones, since a zone answers only inside its environment. A per-environment override is a later setting, not phase 1. |

## The parts

### Identity: a marker, a name space (proposed)

A plugin's Incus instance carries `user.wei.managed=true`, `user.wei.environment=<env>` and **`user.wei.plugin=<name>`**, and **not**
`user.wei.machine`. `machine.Identity` requires the machine key, so every list that walks the instances (`EgressMachines`,
`IntrospectMachines`, the machine views, the state bus) skips a plugin by construction; a test per list proves it. The instance name is
`InstanceName(api.DaemonOwned("plugin"), env+"/"+name)`: the `daemon:` prefix (`api/daemonowned.go`) can't be spelled by a person's
environment, as for the catalog's build machines, so no person's machine can take the name, and the name never collides with a machine's.
`machine.PluginIdentity(cfg, name)` is the plugin twin of `Identity`: it requires the same markers and the same derived name.

### The manifest (proposed; internal)

A Go value in `internal/plugin/<name>/` registered at start, checked by one validator (names, sizes, caller kinds, reserved names, every
limit set), and pinned for a container by its hash in an instance key, so an update is a visible change.

```
name         lower-case, a relay name (api.CheckRelayName) that is not mcp, callback or an agent-reserved one
image        the shipped image's fingerprint (a rootfs tarball in the package, imported at first enable; see "The image")
volumes      [{name: data, quota}]            -> volumes of the environment, source plugin:<name>, mounted in the container
endpoints    [{name, kind: http|stream, callers: [machine, person, daemon, mcp], max_request, max_response, rate, concurrent,
               listener: {socket|loopback: PORT}}]     what machines and the host may call; the daemon enforces callers and limits
callbacks    [machines.list, volumes.put, ask.person, ...]   what the plugin may ask of the daemon; only these
egress       none (default) or rules the daemon applies and a person confirms
resources    memory, cpu, disk caps
needs        [egress-inspection, ...]   features that call the plugin, so the daemon knows what a plugin being down breaks
```

### Supervision (proposed)

The daemon's plugin service (a `service.Service`, below) reconciles every few seconds as introspection does: for each environment with an
enabled plugin it makes sure the instance exists for the pinned image and manifest hash, is running **while the environment has a
running machine** (plus the plugin's own wish to stay up for a feature that needs it, such as inspection), and that its agent answers.
A plugin that exits is restarted with a back-off; one that fails to start N times shows `error` with the reason and stops being retried
until a person acts. An image update rebuilds the container and reattaches the volume. The state is a `plugins` state event and a
section of the environment's page.

### Reaching it: only through the daemon (proposed)

```
machine: program ─► the relay socket/port in the machine (made by its agent, owned by the machine's user)
                  ─► mux stream, one per connection (generic relay, "The relay") ─► daemon
host:    web UI / CLI / REST ─► daemon                                                         ─┐
                                                                                                ▼
                  daemon: the plugin dispatcher: caller from the session, manifest check, limits, tag ─► the plugin's agent ─► the plugin
```

- **Who is calling is said by the daemon, never by the caller.** For a machine it is the machine whose control session carried the
  stream (`relay.Who`, from the engine, never from the opening line: tested in `internal/relay`). For a person it is how the request came
  (web session or Unix socket).
- **`http` endpoints**: the daemon parses the request (size-bounded), strips every `Wei-*` header, adds `Wei-Caller: machine|person|daemon|mcp`,
  `Wei-Machine`, `Wei-Person: web|socket`, checks method and path against the endpoint's declaration and the caller against `callers`, applies
  the rate and concurrency limits, and forwards. The plugin trusts the headers because only the daemon reaches it.
- **`stream` endpoints** (Git's transport, a registry's blobs, anything not worth parsing): the daemon does not parse. It sends the plugin one
  JSON line first, `{"caller":"machine","machine":"web"}`, then the bytes both ways. The plugin's front reads the line before anything else.
  Limits are connection count and rate (the relay's) and an idle timeout; sizes are the plugin's own checks.
- **How the daemon reaches the plugin's process**: the plugin listens on a **loopback port of its container** and the daemon dials it with the
  existing `DialLoopback` (agent capability `tcp/1`, one mux stream per call); nothing new in the agent. A Unix socket in the container is
  the alternative if `tcp/1` ever proves too narrow (open question 5).
- **A call the manifest doesn't allow** is refused by the daemon naming the endpoint and the caller kind; the plugin never sees it.

### The callback: the plugin asks the daemon (proposed)

The callback is **a relay in the plugin's container** named `callback` (socket `/run/wei-agent-callback/callback.sock`): the same
agent code, the same host `relay.Server`, with `Who` = the plugin. HTTP over it; the daemon answers only the manifest's `callbacks`, and
only what the person accepted when turning the plugin on (a first-party plugin's manifest is shown, not negotiated). For `certs`:
`machines.list` (the environment's machines and states), `volumes.put` (write files into a volume the plugin owns or was granted:
volumes.md, "Who writes"), and later `ask.person` (a tray card). It never execs in a machine and never reads the host's files, and it has no
signing call (rule 9).

### Volumes: the plugin's data (owner, 2026-12-25)

A plugin's data is a volume `source: plugin:<name>` of the environment, mounted in the container by a disk device. Consequences:

- `destroy` of a machine, the last one included, never removes it, and the plugin container is not a machine for the "last machine" count.
  (This changes `internal/volumes`: today the last `destroy` removes the environment's volumes. Phase 1 makes that rule skip `plugin:*`
  volumes; that file is the volumes work's, so the change is made with it.)
- `DELETE /environments/{env}` removes the container and deletes the volume, always (amended 2026-12-27: the question `volumes=keep|delete` is about the person's volumes only; see "As built: plugin data goes with the environment").
- **Disable** stops and removes the container and keeps the volume; `wei plugin disable --delete-data` (and the same field in the API) removes it.
- A plugin that delivers files to machines (certs: the CA and leaves) writes them into a volume **it is granted** with machines as members
  (`config`/`secret`), through the callback `volumes.put`. A plugin can't add members to a volume it does not own.
- Snapshots of the volume are the volumes work's open question 4; `certs` doesn't need them, Gossip and the registry will.

### Enable and disable (proposed)

Per environment: `PUT /environments/{env}/plugins/{name}` `{enabled, config}`, `GET /environments/{env}/plugins[/{name}]`, `wei plugin
enable|disable|ls|status|call NAME`, and a section of the environment page. The record is part of the environment's stored record
(next to the spec), not of the Vagrantfile spec: a Vagrantfile may **propose** (`config.wei.plugins = ["certs"]`, a proposal a person
confirms once, as introspection's requests are) and never enables. Enabling shows the manifest's callbacks, volumes and egress; a person
confirms. An unknown plugin, a config field it doesn't have, or a Vagrantfile key that tries to carry plugin data is refused naming the field.
`SyncSpec` (below) brings the plugin set in line at every accepted spec and **at start, replayed** (review High 5: a spec accepted before a
daemon restart must not be forgotten by the plugin service).

### Lifetime (owner for the data, proposed for the container)

| Event | Container | Volume |
|---|---|---|
| enable | made, started | made |
| `up` of the first machine, `halt` of the last | started, stopped (after a grace) | kept |
| `destroy` of any machine, the last included | kept | **kept** |
| disable | removed | kept (`--delete-data` removes) |
| delete the environment | removed | **deleted** (not asked; amended 2026-12-27) |
| daemon restart | found by its marker, adopted | kept |
| image update | rebuilt | reattached |

### The image (proposed; a spike comes first)

A plugin container is made from an image that holds a static Go binary (the plugin and its front), our guest agent, and a minimal
root file system, shipped in the package (a rootfs tarball with metadata), imported at first enable and pinned by fingerprint; not built
on the user's machine, not pulled from anywhere. Containers only: a plugin never needs a VM. **Unchecked**: whether the guest agent's `install`
needs systemd (it matters for a minimal rootfs); the first step of phase 1 settles it on a real Incus. If it does, the image carries
a minimal systemd; if not, the plugin runs as an agent job.

### The spike, on a real Incus (podman target, `dir` pool, 2026-12-25)

A hand-made image (a unified tarball: `metadata.yaml` and a `rootfs/` that holds only `/sbin/init`, a 2 MB static Go init, and a static
Go HTTP server standing in for the plugin), a container made from it with **no profiles and no network card**, our unmodified guest agent,
and the real `host.Client` (not the CLI) over a throw-away `Executor` that ran `incus exec`:

- **The agent's `install` needs no systemd.** With neither `/run/systemd/system` nor `/run/openrc` it takes its `none` branch and starts the
  agent detached (`restartDetached`); it exited 0 and the agent answered `Info`. The image has no shell, no `ls`, nothing but the two
  binaries, and the agent installed anyway (`incus file push` made the parent directories). So the image carries **no systemd**, and the
  plugin runs as an **agent job** (`StartJob`, argv `[/usr/local/bin/<plugin>]`).
- **The container's `lo` is down** (`/sys/class/net/lo/flags` is `0x8`) when nothing brings it up: no network manager, no NIC. Our init does
  (an `SIOCSIFFLAGS` ioctl). Without it `DialLoopback` is refused ("nothing listens"). This is the one thing a plugin image must do.
- **`DialLoopback` works with no network card**: `StartJob` of the server, then `DialLoopback(9001)` and an HTTP request over the stream
  answered 200; the dial took about 270 ms for the first connection (it starts the agent's long session, which is the cost of the first
  call to any machine), later ones ride the session. `tcp/1` is in the agent's capabilities, so nothing is new in the agent for this.
- **A container with a 2 MB init and a 1 GiB root is ready in about 0.3 s** (from `incus start` until the first file push succeeded).
- **The agent's state is in the container's root file system**, so **a job survives a restart of the container as a record**: a new `StartJob`
  with the id of an old one answered the old, finished record (and started nothing), so the daemon must give each start of the plugin
  **a new job id** (`plugin-<name>-<n>`) and remove old ones.
- Without a `/run` that is a tmpfs, the agent's run directory is on the root file system; the init mounts a tmpfs there so that a
  restarted container has no stale socket or pid file.
- `incus init` of such an instance needs a root disk (`-d root,size=...`) when the profiles are left out; the daemon adds the device it wants.

Decisions that follow (all **proposed**, the spike answered the plan's question, the owner did not): the image is a unified tarball the daemon
**generates in memory from embedded binaries** (the init and the plugin; no tarball file in the package, no network), so its fingerprint is
stable for the same binaries and a changed plugin binary is a changed image, imported at first enable and found again by its alias; PID 1
is our init, not the agent; the agent is installed by the engine's normal `Agents.Ensure`.

## The relay

The generic relay (`internal/agent/api/relay.go`, `internal/agent/guest/relay.go`, `internal/agent/host/relay.go`, `internal/relay`) is the
one guest-to-daemon path for connections made from inside a machine or a plugin container.

```
program in the guest ─► Unix socket /run/wei-agent-<name>/<name>.sock (0600, the user's)
                    ─► the agent: one mux stream (target <name>) per connection on the relay's control session
                    ─► the daemon: relay.Server → feature
```

- **Routes** (agent): `PUT|GET|DELETE /v1/relays/{name}`, `GET /v1/relays/{name}/control` (`Upgrade: wei-relay/1`); capability `relay/1`.
  The control session is a nested mux session where **the agent is the client and the host the server**, one session per relay. The
  daemon opens it first and then asks for the socket, so a socket never outlives what carries its connections.
- **The agent forwards bytes and reads nothing** after the two opening lines. It makes the socket's path from the relay's name alone
  (`api.RelayDir`), refuses names the agent's own features use, caps relays per machine (8) and connections per relay (`max_conns`, at
  most 64), and refuses config fields it doesn't know.
- **The opening**: one JSON line from the agent (`RelayOpen{relay, protocol}`) and one from the daemon (`RelayOpened{ok, reason}`).
  `RelayOpen.Check` is one function that the agent and the daemon both run; the daemon never trusts that the agent did. The label
  `protocol` comes from the host's own config (`stdio` for MCP), not from the program.
- **Daemon side, for every feature the same way** (`internal/relay.Server`): the machine is the session's, the opening is read within 10 s and
  1024 bytes and parsed strictly (unknown fields, a second value, a name other than the stream's target: refused), connections at once and
  openings per minute are limited (a token bucket), the feature may refuse with its own words (`Admit`), and counts are kept. What runs over the
  bytes (MCP's JSON-RPC, a plugin's HTTP) is the feature's. A refusal is **read to its end by the agent**: the daemon ends a stream with a fin and
  waits briefly for the peer's, because a plain close resets it and the reason is lost (found by the relay's own test).
- **Older agents**: refused. An agent without `relay/1` answers `404` to the relay routes; the daemon says "the agent in the machine has no
  relay/1 (it is updated at the next `up`)" (`host.ErrAgentTooOld`) and the endpoint's state is `unsupported`. No fallback to the old `/v1/mcp` path:
  nothing is released, the agent is updated by hash with the daemon, and a second path is a second thing to keep right. Windows agents
  have no relay yet (`host.ErrRelayUnsupported`), as they had no MCP endpoint.

## The service contract

`internal/service`: what the daemon asks of each feature that keeps something for environments and machines, three calls and no more:

- `SyncSpec(ctx, env, spec)`: a spec was accepted (and, replayed, at start); idempotent.
- `MachineGone(env, machine)`: a machine was destroyed (the engine tells the hub from the destroy path, both the real and the "not created" one).
- `EnvironmentGone(env)`: the environment was deleted.

`service.Hub` fans the calls out, isolates a feature's panic from the others and the caller, and ignores a nil hub. A feature embeds
`service.Nop` for what it keeps nothing for. **Introspection** implements it (phase 0): `SyncSpec` brings the reconcile forward,
`MachineGone` ends the machine's connections and ~~keeps the grants~~ **forgets the machine's record (2026-12-27, the owner's answer 3: grants and
policies do not survive `destroy`)**, `EnvironmentGone` forgets everything of the environment. **Ssh-agent is on the hub too (2026-12-27)**:
`MachineGone` forgets a person's policy, the questions and the sockets, and keeps the Vagrantfile's own policy (see ssh-agent.md). Egress and
volumes keep their own calls from the REST handler until each is moved (each move is small and has the review's test per service: "a destroyed
machine's state is gone or deliberately kept"; introspection and ssh-agent have theirs); the plugin service is the first feature written against
the contract from the start.

## What each document must change

| Document | Change (the pointer is in each; the rest is for whoever builds the part) |
|---|---|
| [gossip.md](gossip.md) | (2026-12-27: its "Plan after the owner's answers" adds the `box` image kind, a stream endpoint with TLS in the plugin, the `certs.issue-service` callback and plugin-owned volumes with machine members, none built.) "Gossip is a plugin" is replaced by this file's "What a plugin is", "Reaching it" and "The callback". Its socket path `/run/wei-agent/plugins/<name>.sock` becomes the relay's `/run/wei-agent-<name>/<name>.sock`; "volume lifetime" follows decision 4; the plugin API socket in the container is a loopback port; `git-remote-wei` is a client of a `stream` endpoint; phase 1 there is no longer "the mechanism". |
| [cert-manager-plugin.md](cert-manager-plugin.md) | Key custody: decision 3 stands and **supersedes** "The trust: one root in the daemon": the hierarchy lives in the plugin's volume; `x509-sign` goes; the daemon re-checks only what a callback can ask (no signing). The zone is decision 10. Phase 1 there is this file's phase 1. Inspection failing closed is added to "Security". |
| [registry-plugin.md](registry-plugin.md) | Decision 6 (order) is decision 11 here. The loopback `127.0.0.1:5000` listener is a `stream` endpoint with a `loopback` listener. Decisions 4 and 5 stand and are the model of rule 9. |
| [volumes.md](volumes.md) | "Interaction with other features": the last `destroy` doesn't remove `plugin:*` volumes; "Plugins" follows decision 4; the plugin's writer goes through the callback `volumes.put`. |
| [introspection.md](introspection.md) | "Guest agent" routes are the relay's (`PUT|GET|DELETE /v1/relays/mcp`, `relay/1`): as built note added. The plugin-tools provider (phase 3 there) calls the dispatcher of this file. |

## Phase 0, as built

- `internal/agent/api/relay.go` (the contract and its validators), `internal/agent/guest/relay.go` (+ `relay_unix.go`, `relay_windows.go`),
  `internal/agent/host/relay.go` (`PutRelay`, `DeleteRelay`, `DialRelayControl`), `internal/incus` (`RelayAgent`), `internal/engine/relay.go`
  (`Relayer`) with the Incus engine, the fake engine and the test fakes implementing it, `internal/relay` (the host server), `internal/service`
  (the contract and the hub).
- **Introspection's MCP endpoint is the relay named `mcp`**: same socket path (`/run/wei-agent-mcp/mcp.sock`), same mode and owner, same
  reconcile loop in the service; the gateway is untouched. Removed: `/v1/mcp` routes, `PutMCP`, `DeleteMCP`, `DialMCPControl`,
  `IntrospectAttach/Detach` (now `RelayAttach/RelayDetach` of the engine), capability `mcp/1` (now `relay/1`), `MCPDir` of the agent's
  options (now `RelayRoot`). `wei-agent mcp` is unchanged.
- **What differs from before**, all small and on purpose: the relay limits openings to 600 a minute (burst 16) per machine; a refused opening
  now gets its reason read by the agent (the fin-then-wait above); `PUT /v1/relays/{name}` refuses a field it does not know.
- Tests: `internal/agent/api/relay_test.go` (validators, three fuzz targets), `internal/relay/relay_test.go` (hostile openings, limits, rate with a
  fake clock, the identity, the fuzz of the opening), `internal/agent/guest/relay_test.go` (two relays at once, refusals, the limit, the socket
  going with its session), `internal/service/service_test.go`, the introspection suites as they were (`introspect_basic` on fake and podman).

## Phase 1: the mechanism, with `certs` as a stub (plan)

Goal: enable a plugin in an environment and call it from a machine and from the host, with every property of this file tested, and a `certs`
that does nothing but answer. Nothing of CAs, ACME or inspection yet.

0. **Spike (half a day, a real Incus in podman)**: a minimal rootfs with the guest agent and a static binary; does `install` need systemd;
   how long a container takes to be ready; whether `DialLoopback` to the plugin's port works with no network card. Decide the image shape; amend
   "The image".
1. **`internal/plugin`**: the manifest type and validator (fuzz it), the registry of first-party plugins, `machine.PluginIdentity` and the marker
   keys, a test that every walker of instances skips a plugin.
2. **OpenAPI first**: `plugins` routes and schemas, the environment record's `plugins`, the `plugins` state event, error codes (`plugin_unknown`,
   `plugin_off`, `plugin_down`, `endpoint_refused`); then `npm run gen`.
3. **Engine**: build and adopt the plugin instance (no NIC, caps, the volume device, the manifest hash), the fake engine's twin (the plugin runs
   in the daemon's process behind the fake guest), `MachineGone` already hooked.
4. **The plugin service** (`service.Service`): reconcile and supervision, restart with back-off, `SyncSpec` replayed at start, `EnvironmentGone`
   asking about volumes through the handler, enable/disable and `--delete-data`.
5. **Reaching it**: the machine-side relay per enabled plugin (named after it), the dispatcher (http: strip and set `Wei-*`, method/path/caller
   checks, limits; stream: the preamble), the callback relay and its three calls, the loopback listener kind in the agent (`socket` is the relay as
   built; `loopback` adds a TCP listener on 127.0.0.1 to the same code).
6. **Volumes** (with the volumes work): `plugin:*` volumes exempt from the last-`destroy` rule; the environment delete's question lists them.
7. **`certs` stub**: a static binary with `GET /status`, `GET /echo` (the headers it was given), `POST /big` (to test limits), `wei-agent plugin call
   certs GET /status`; the CLI (`wei plugin enable|disable|ls|call`), a minimal environment-page section.
8. **Scenarios** (fake and podman): `plugin_basic` (enable, call from a machine and the host, identity), `plugin_hostile` (a guest forging `Wei-*`,
   oversize, rate, an endpoint or caller the manifest doesn't allow, a stream that lies in its opening, a machine of another environment),
   `plugin_lifetime` (destroy every machine: container and volume stay; disable keeps data; delete asks; restart of the daemon adopts), `plugin_crash`
   (kill it: it comes back; the call in flight fails with `plugin_down`, not a hang).

Done when: the checks of AGENTS.md pass, the four scenarios pass on fake and podman, and `certs` has no code that is not in the table above.

## As built: phase 1 (2026-12-26)

What exists, and what it decided where this file left it open. Each decision below that the owner did not make is marked **(proposed)**: it is
easy to change, and the place to change it is named.

**Parts.**

- `api/plugin.go`, the `plugins` routes and schemas of `api/openapi.yaml`, the `plugins` state event, the change kind `plugin`.
- `internal/plugin`: `Manifest` (normalised, validated naming the field, hashed together with the image digest), `Registry` (first-party
  plugins, with a check that no two share a relay name), `Service` (reconcile, supervision, enable and disable, `Call`), the dispatcher
  (`dispatch.go`: method, exact path, caller, limits, the daemon's `Wei-*` headers) and the callback relay. `internal/plugin/certs` is the stub;
  `internal/plugin/builtin` builds its image in memory from `cmd/wei-plugin`, one static program embedded in the daemon (`make plugins`).
- `internal/engine.Plugger` with `incusengine/plugin.go` (a container with `Profiles: []`, no network card, the volume as a disk, the manifest
  hash in its config, the marker `user.wei.plugin`; never in the machine cache, so no walker sees it) and the fake engine's twin
  (`fakeengine/plugin.go`: the plugin serves in the daemon's process behind the real guest agent of a fake machine).
- The agent: `RelayConfig.Port` (a relay may listen on a port of the machine's loopback), `wei-agent plugin call|connect`.
- `internal/volumes`: a volume whose source is `plugin:<name>` survives the destruction of the last machine, can't be changed or given
  members by a person while the plugin is on (`volume_plugin_owned`), is never asked for by a machine, and its name prefix `plugin-` is
  reserved. The change log records its making and removal as the daemon's, for the plugin.
- `wei plugin list|status|enable|disable|call`, the web UI's Plugins tab, `docs/plugins.md`.
- Scenarios: `plugin_basic`, `plugin_hostile`, `plugin_lifetime`, `plugin_crash` on the fake and podman targets, and `plugin_container`
  (a real Incus only: the container's devices, the data in the volume, adoption after a daemon restart).

**Decisions.**

- The owner's, unchanged: `certs` first; data is a volume of the environment; first-party only; a generic relay first; and, on 2026-12-25,
  inspection fails closed with the plugin down, the key rule, the zone `<folded env>.wei.internal` with no override, Gossip before the registry,
  and the plugin's API on a loopback port reached with `DialLoopback`. Phase 1 builds the first and the last of these (`dispatch` answers
  `plugin_down` and never waits; `PluginDial`); the key rule, the zone and the order have no code yet (nothing issues anything).
- **(proposed)** The records of enabled plugins are in `plugins.json` of the daemon's state, not in the stored spec: a plugin is not part of
  what a Vagrantfile says. `internal/plugin/store.go`.
- **(proposed)** A plugin runs while the environment has a running machine and stops after a grace (20 s; 3 s on the fake engine) when the
  last stops. `Options.Grace`, `stepIdle`.
- **(proposed)** A crash is restarted after `Backoff * 2^(n-1)` (at most 30 s); five starts in a row that fail within 30 s each put the plugin in
  `error`, and only a new enable starts it again. `Options.Backoff`, `BackoffMax`, `MaxFastFailures`, `FastFailure`. **Settable since 2026-12-26** (the owner's): `plugins.restart.initial_seconds|max_seconds|max_fast_failures|fast_seconds` in `config.yaml` (`config.PluginRestart`, read in `daemon.startPlugins`), daemon-wide and not per plugin (a plugin is first-party and there is no reason to tune one apart; a per-plugin table would also need the config loader to know the registry's names). 0 is the default as in every key, so the breaker can't be turned off, only set up to 1000; the grace stays fixed. Unit tests: `internal/plugin/restart_test.go` (fake clock), `TestPluginsRestartSettings`.
- **(owner's, 2026-12-26)** The Volumes tab deletes a disabled plugin's volume: `PluginVolumeCard` in `web/src/components/EnvVolumes.tsx` shows **Delete** only when the plugins list has the plugin and it is off (`dataDeletable`), confirms naming the plugin, and calls what the Plugins tab calls, `setPlugin(env, name, {enabled: false, delete_data: true})`, not `DELETE /volumes/...`, so that the plugin's record, container and volumes go by one rule. The daemon's `volume_plugin_owned` while it is on is unchanged. A plugin turned on while the question is open closes it (confirming would turn the plugin off).
- **(proposed)** A daemon that restarts finds a running plugin container and adopts it by a dial probe to its port, and does not start it again.
  `Service.ensure`, `probe`.
- **(proposed)** The image is a tarball made in memory (`/sbin/init`, the program, `etc/passwd`), imported under the alias
  `wei-plugin/<name>/<hash12>`: not under `provision-box/`, so that the leak check of the end-to-end harness (which looks for boxes) ignores it.
- **(proposed)** The manifest's hash covers the normalised manifest and the image digest, so a new image is a new manifest that a person
  confirms again (`accept`).
- **(proposed)** The callback is a relay named `callback` inside the container (root, HTTP): only `GET /v1/machines` (`machines.list`) is built;
  `volumes.put` of the design is not, since nothing needs it yet.
- **(proposed)** A person's call through the API is limited to 1 MiB each way whatever the manifest allows, and refuses a `Wei-*` header
  instead of overwriting it, so that nobody believes they said something they did not. A machine's `Wei-*` headers are overwritten, because a
  program in the machine can't be asked.
- **(proposed)** HTTP endpoints that listen on a socket share one relay named after the plugin; a stream, or an endpoint on a loopback
  port, has its own relay `<plugin>-<endpoint>`. A stream's first line, sent by the daemon, is JSON (`caller`, `environment`, `machine`,
  `endpoint`).
- **(proposed; renamed `wei-plugin-<name>` in phase 1b below)** The volume of a plugin is named `plugin-<name>` (`plugin-<name>-<volume>` for a second one) and its `source` is `plugin:<name>`
  (not `plugin:<name>/<volume>`: the name of the volume says which).
- **(proposed)** The stub has endpoints made to be tried (`status`, `echo`, `data`, `big`, `machines`, `crash`, a `lines` stream). They are
  not the real plugin's, and go with the stub.

**Where a different answer would change code** (each is small): fail closed (`Service.dispatch` and the stream admission check the plugin's
state); the dial (`PluginDial` in `incusengine/plugin.go` and the relay's `Port`); the key rule, the zone and the order of Gossip and the
registry change nothing in phase 1, they shape what `certs` does next.

**What was found.** A machine may open about ten connections in a moment (600 a minute): a scenario that walks a table of refusals through a
machine is itself refused, so `plugin_hostile` walks it through the API (the same dispatch) and uses a machine for a few rows. The change log
class of `plugin:*` is the Vagrantfile's; the volume service now says `daemon`. A card of the web UI that is made again at every event closed
the dialog open in it: the plugin list is keyed by name.

**Not proven yet** (needs a real Incus run, see the journal): a volume attached to a container whose id map is not the default; an image import
on every storage driver (the spike used a `dir` pool); a daemon restart that adopts a plugin on the podman target.

## As built: phase 1b (2026-12-26)

The owner's answers on phase 1's proposed decisions, built: a health probe, permissions, `config.wei.plugins`, and `wei-plugin-<name>`.
Everything marked **(proposed)** is the builder's choice, for the owner to confirm or change.

**Parts.**

- `api/plugin.go`, the plugin schemas and routes of `api/openapi.yaml` (`PluginPermission`, `PluginHealth`, `PluginHealthCheck`,
  `PluginHealthChange`, `PluginProposal`; `POST .../:probe`, `POST .../:decline`; `permissions` and `health_endpoint` in the manifest;
  `accepted_*`, `needs_review`, `unaccepted_permissions`, `health`, `proposal` in a plugin; `proposals` in the overview;
  `EnvironmentSpec.plugins`).
- `internal/plugin/health.go` (the wire types `Report` and `Check` that a plugin author writes, `ParseHealth`, the history ring, the probe loop),
  `permission.go` (the derivation and the checks), `proposals.go`, and the changes to `manifest.go`, `store.go`, `service.go`, `manage.go`,
  `calls.go`. `certs/health.go`, `probe/probe.go` (`health`, `health-set`). `certauth` gained `Log.Status` and `Trust.Check`.
- The Vagrantfile: `config.wei.plugins` (`internal/vagrantfile/loader.rb`, `Config.WeiPlugins`, `internal/vagrantcli/mapping.go`); `plugin decline`,
  `plugin status --probe` and the permissions in `plugin enable` (`internal/vagrantcli/cmd_plugin.go`).
- Web: `web/src/components/EnvPlugins.tsx` (permissions, health, review, proposal), `PluginProposalCard` in `MachineRequests.tsx`,
  `usePluginsOverview` fed by the `plugins` event, `web/mock/plugins.mjs`.
- Scenarios: `plugin_health`, `plugin_proposal`, `certs_health`; `plugin_basic` checks the permissions and the name. The harness's `env_put`
  takes `plugins=[...]`.

**Health (proposed).**

- The manifest names a **health endpoint** (`Manifest.Health`, a `GET` that `daemon` may call, with `MaxResponse` at most 16 KiB). It answers
  `{"status": ok|degraded|failing, "checks": [{name, state, detail, since, value, unit}]}`. `ParseHealth` is strict: an unknown field or
  state, a name outside `[a-z0-9._-]{1,40}`, more than 32 checks, a number that is not finite, a `since` in the far past or future, or a body
  over the limit is a failing probe. Text is cleaned (control and format characters removed, one line, 200 runes) because the plugin is
  untrusted text like a guest.
- Probes: right after the plugin is marked running, then every `HealthEvery` (10 s) on the reconcile tick, with `HealthTimeout` (3 s);
  on demand through `Service.Probe` (`:probe`, at most one a second). No configuration keys (`Options` only; the fake engine uses 1 s).
- The overall state is the worst of the plugin's word and its checks. A probe that fails is `failing` with a check named `probe`; a plugin that
  isn't running keeps its last answer, marked `stale`.
- **History**: a ring of 50 changes (overall and per check), **in memory only**: a daemon restart begins again. The change log (persistent)
  gets overall transitions only (kind `plugin`, action `health`). (Proposed: persisting the ring would be a file per plugin for a diagnosis
  aid; the change log already carries the transitions.)
- **Health does not affect the inspection gate this round.** `failing` does not restart the plugin, does not stop it and does not change
  what inspection does. The timers (grace, wait, back-off, breaker) are unchanged. A later round could let `failing` for the root or issuer
  refuse inspection; it is a one-line decision in `Service.State`, and not made.
- **Diagnostics bundle**: there is none in the daemon today (searched for a bundle, a report or a support export; none exists), so health is
  exposed through the plugin API, the `plugins` state event, the CLI and the web UI only. Whoever builds a bundle adds `Service.List` output
  (which carries `health`).
- `certs` checks: `root` (present; days left; degraded under 14, failing when expired), `issuer` (degraded under 7 days), `log`
  (writable by a temporary file; size, degraded over 1.5 times `MaxLogSize`), `trust` (re-reads `trust.json`: readable, counts). With no
  authority yet the certificate checks are ok and say so (nothing is expected before the first inspecting rule).
- The `probe` test plugin's `health-set` endpoint (`PUT`/`DELETE /v1/health`, person only) sets the raw body the health endpoint will answer
  (so bad answers can be tried) and `?delay_ms=` makes it slow.

**Permissions (proposed).**

- Ids are `kind:name`: `volume:<name>`, `callback:<name>`, `serves-machines:<endpoint>`, `serves-agents:<endpoint>`, `egress:<rule>`,
  `feature:<need>`. The manifest lists them (`Manifest.Permissions`), and `Validate` requires the list to equal `RequiredPermissions()`, what
  the rest of the manifest uses: a plugin can't use what it did not list or list what it doesn't use. The hash covers the list.
- Enabling stores the normalised list in the record (`record.Permissions`), beside the accepted hash. The API shows `accepted_permissions`.
- **Run-time refusal**: `ensure` refuses the volume (state `error`, naming the permission, no retry) without `volume:`; the callback relay
  and `serveCallback` need `callback:`; relays and `dispatch` for machines and agents need `serves-machines:` and `serves-agents:`; `State()`
  reports an error and `dispatch` refuses a `daemon` call (other than the health endpoint) when a `feature:` is not granted.
- A new manifest whose hash differs from `rec.Accepted` is `needs_review`; the plugin runs with the accepted list only and
  `unaccepted_permissions` says what it lacks. A record with no list (turned on before this round) is in the same case.
- CLI: `wei plugin enable` prints the permissions and asks (`--yes`). Web: the dialog lists them in the words of `PermissionViews` and its
  button is **Accept and turn on**.

**Listing plugins in a Vagrantfile (proposed).**

- `config.wei.plugins = ["certs"]` sets `EnvironmentSpec.plugins`: names only (a non-name is a problem in the loader; an unknown name is
  refused `/plugins/N` by `putEnvironment`; inside a machine block it is refused). It **never enables**.
- The daemon derives proposals like introspection does: `Service.SyncSpec` records which plugins the spec lists (`proposals.Listed`), and
  a listed plugin that is off, with no decision, is `pending`. The record is in `plugins.json` (`proposals`), because specs are not read for
  every plugin call. `Decline` marks it declined (kept only while the spec lists it, so removing and re-adding the line is a new
  proposal). **Turning a listed plugin off counts as a decline.** **Replay at start**: `Options.Specs` (the engine) lets `Start` call
  `replaySpecs`, so proposals exist after a daemon restart without a new `PUT`; environments that vanished lose their proposals.
- Confirm is a normal enable (the permissions are shown), so there is one acceptance path. `POST .../:decline`, `wei plugin decline`.
  `wei up` prints which listed plugins are waiting (`sayProposedPlugins`). The web UI shows a note in the card and a card in the requests tray
  (not counted in the tab title's clock: a proposal waits as long as a person likes, like introspection's).

**The volume name (proposed).** `wei-plugin-<name>` (`api.PluginVolumePrefix`), reserved like `plugin-` was (`internal/volumes` uses the
constant). **No migration**: nothing was released. An old `plugin-<name>` volume is an ordinary volume, no longer the plugin's; the plugin
starts with a new empty one. Adopting by rename was not built: it would need a rename in `internal/volumes` (the volume's pool path and
config keys), which is not in this change's scope, and the cost is a test build's certs authority being remade. `wei plugin disable
--delete-data` removes the legacy volume of the same plugin too, so that nothing of it is left behind by that command.

**Open.** Whether `failing` health should affect the inspection gate; whether the history ring should survive a restart; whether health
should be offered to MCP agents as a tool; a diagnostics bundle that carries `Service.List`; the per-check `since` that a plugin reports is
shown but not used.

The owner's answer on health (2026-12-27, "I'd follow the recommendations for plugin health"): as built. `failing` does not affect the
inspection gate; the history ring stays in memory (the change log keeps the transitions); an old `plugin-<name>` volume is not adopted
(no migration). Health as an MCP tool and a diagnostics bundle stay open, with no recommendation yet.

## Security

- **A guest never names itself.** The machine is the session's; the plugin name and the endpoint are the stream's target and the manifest's. A
  `Wei-*` header or preamble a guest sends is overwritten, not read (`plugin_hostile`).
- **A plugin's answer is not the daemon's word** (built 2026-12-28, `dispatch.go`, `TestAPluginCannotSetTheHeadersOfTheDaemon`, `plugin_hostile`). Of a plugin's
  response headers the daemon passes on only `Content-Type` (a valid media type), `Content-Disposition` (`attachment` or `inline` and a plain `filename`,
  rebuilt), `Cache-Control`, `Expires`, `Pragma`, `ETag`, `Last-Modified` and `Retry-After`: the first value of each, printable ASCII, at most 1 KiB. Every
  other header is dropped (`Set-Cookie`, `Location`, `Content-Security-Policy`, `Access-Control-*`, `Strict-Transport-Security`, a `Wei-*` or `X-Wei-*` of
  its own such as `Wei-Refused`, `Link`, `Refresh`, `Vary`, `Server`...), and the first time a plugin sets one the daemon logs the name (once for each plugin
  and name, 32 names at most, not once for each answer). `Content-Length` and `Connection` are the daemon's. The daemon sends the plugin no
  `Accept-Encoding` and does not decompress, so an answer with a `Content-Encoding` (other than `identity`) is refused `502 plugin_bad_answer` naming the header,
  and so is a status outside 200 to 599 (a `101`); the plugin is up, so it is not `plugin_down` (changed 2026-12-28; the OpenAPI `code` enum lists it). The request direction is the mirror: besides hop-by-hop headers and every `Wei-*`, the daemon does not
  forward `Authorization`, `Cookie`, `Cookie2` or `Accept-Encoding` to a plugin; a call through the API never carries the person's own session (the headers
  are the ones the person named in the body), so this is a second wall, not a leak that was found. Only `http` endpoints go through this: a `stream`
  endpoint (Gossip's Git) is bytes the daemon does not parse, and the web UI's and the API's own headers are the daemon's, never a plugin's (a plugin's headers
  reach a browser only as the values of `PluginCallResult.headers`).
- **The plugin is ours and holds guests' data** (CSRs, packs, blobs): it parses them in its container, where a bug costs the plugin. Its callbacks
  are only the manifest's, and none acts for a person.
- **The relay's socket is the user's** (0600, owned by the machine's normal user): another account in the machine can't connect; a process of
  that user can, as with any socket of theirs.
- **A plugin down is a refusal, never a bypass**: the daemon answers `plugin_down` (503) to callers and fails inspected connections closed.
- **First-party only**: the manifest is compiled in; a plugin the package doesn't ship can't be enabled. The shape (a validated value, hashed into
  the instance) is the part a third-party model would reuse, and nothing else of it is built.

## Open questions

For the owner (each has the recommendation I'd build; **all five were answered with the recommendation on 2026-12-25**, see the end of this file):

1. **Inspection fails closed with the plugin down** (decision 3 with its consequence). Keep? *Recommended: keep, as decided; the cost is that
   `certs` supervision is built before anything else uses it.*
2. **Rule 9** (CA in the plugin, person-authority keys in the daemon): is it the right line? *Recommended: yes.*
3. **Zone name** `<folded env>.wei.internal` (decision 10) and no override in phase 1? *Recommended: yes.*
4. **Order after `certs`**: Gossip, then the registry (registry decision 6), or the other way? *Recommended: Gossip then registry.*
5. **Plugin API transport**: a loopback port in the container reached by `DialLoopback` (nothing new in the agent), or a Unix socket and a new
   agent target. *Recommended: the loopback port.*

For whoever builds phase 1 (answered by the spike): does the agent install need systemd; is `plugin:*` the right `source` string for a volume
of a plugin that also holds a second, shared volume (`plugin:<name>/<volume>`?); whether a plugin that is enabled but whose environment has no
running machine should stay up for inspection's sake (the manifest's `needs`).

### The owner's answers (2026-12-25)

All five open questions: the recommendations. Inspection fails closed while the plugin is down; the key rule (the plugin holds
the keys of what it issues, the daemon those that act with a person's authority); the zone is `<folded env>.wei.internal`, with
no per-environment override in phase 1; Gossip before the registry; the plugin's API on a loopback port of its container,
reached with `DialLoopback`.

### The owner's answers on phase 1 (2026-12-26)

- The stub's test endpoints stay in the shipped `certs` until the real plugin replaces it.
- A disabled plugin's volume can be deleted from both the Plugins tab and the Volumes tab (the Volumes tab offers no delete today: to build).
- The crash back-off and its limit (the circuit breaker: 5 fast failures, then `error`) must be configurable (daemon configuration); the defaults stay. The 20 s stop grace is kept.

### The owner's answers on phase 1's proposed decisions (2026-12-26)

- **Records in `plugins.json`, not the spec:** a Vagrantfile **can list the plugins it depends on** (the design's proposal,
  `config.wei.plugins`, a person confirms; not built in phase 1). To build.
- **Runs while a machine runs, 20 s grace:** the owner wants a **reconciliation mechanism** (the same answer as certs phase 2's
  questions); being clarified.
- **Adopting a running container after a daemon restart; a new image is a new manifest to accept:** accepted.
- **Callbacks:** a plugin **must come with the list of permissions it requires**, shown and accepted when it is turned on.
- **1 MiB per person's call, `Wei-*` headers refused:** fine for now.
- **The volume's name:** `wei-plugin-<name>` instead of `plugin-<name>` (the owner's suggestion). To change.
- 2026-12-26, later, on the reconciliation mechanism: it **does not replace the timers** (the grace, the wait, the back-off stay). What
  the owner wants is a **health probe**: the plugin reports a detailed status to the daemon, which keeps it and uses it later for
  diagnostics.
- 2026-12-26, built (phase 1b above): the health probe, the permission list, `config.wei.plugins` and `wei-plugin-<name>`.

### The owner's answers to the review's 13 questions (2026-12-27)

Given in writing; recorded as given. Where an answer reverses an earlier decision it says so.

1. **Vagrantfile `incus_config`:** keep a list of safe Incus config items; audit a Vagrantfile's `incus_config` against it, warn and ask
   the person to allow anything outside it. **Built (2026-12-27):** [incus-config-allowlist.md](incus-config-allowlist.md).
2. **Peers isolation:** use safer defaults where possible (a compromised machine should not see its peers' traffic).
3. **SSH-agent policies and introspection grants do not survive `destroy`.** (Reverses introspection.md's "grants stay with the name".)
4. **Destroying every machine deletes plugin data** (CA, registry blobs, Gossip's repository): "they don't belong to the user".
   Confirmed the same day in this form: **a plugin's data is deleted when the environment is removed** (no keep-or-delete question
   for it: it isn't the person's data); destroying machines, the last one included, still leaves it. Amends the answer of 2026-12-25.
5. The owner asked how egress inspection relates to the `certs` plugin (answered in the conversation: decisions 1 and 3 of
   cert-manager-plugin.md).
6. **Third-party plugins: very soon.** (Moves on from "first-party only for now", 2026-12-25.)
7. **The Vagrantfile reader stays the front door** for now.
8. **Containers are a supported isolation for AI agents too**, not only VMs.
9. **A guest-facing panic:** splitting the services (separate processes) is the right shape.
10. **No migration from the old name.** The migration code goes.
11. **No scoped long-lived REST token for now;** tokens used by introspection may need an attended refresh.
12. **The first release a team uses has everything:** screens and desktops, Windows guests, tailnet and MCP.
13. **A dedicated Incus project is acceptable; Incus in Colima (macOS) is supported.**

## As built: plugin data goes with the environment (2026-12-27)

The owner's answer 4 above, built. Removing an environment (`DELETE /environments/{env}`, `wei env remove`, the web dialog) stops its plugins
and deletes their volumes (`source: plugin:<name>`, but not the catalog's credentials volumes, `plugin:catalog`, which are a person's as
before: `api.PluginOfSource` says which is which), whatever the person chose for their own volumes. Destroying machines still leaves the data.

- **Where.** The handler (`internal/rest/provision/environments.go`) splits the environment's volumes into the person's and the plugins'. The
  question (`volumes=keep|delete`, no default) is about the person's: with none of theirs there is no question and no word is needed. Removal
  of the containers first (`plugin.Service.RemoveEnvironment`), as before. The volumes service does the rest: `ForgetEnvironment` (delete)
  removes every volume; `KeepEnvironment` (keep) first removes the plugins' volumes (`removeVolumes`), then keeps what is left, and leaves
  nothing kept (no `Kept` environment) when nothing of the person's was left.
- **A request to keep it is refused.** `volumes=keep` when the environment's volumes are all plugins' data answers `400`, naming `/volumes` and the
  plugin (nothing is removed), because there is nothing of the person's to keep and an answer that looks like it keeps data it does not would
  be a lie; `delete` and no answer both work. `keep` next to a person's volume is the person's, the plugin's goes.
  **Proposed:** that is the reading of "a request that asks to keep a plugin volume is refused" (the API has one answer for the whole
  environment, not one per volume). Its price: `wei global-status --prune` (which always said keep) now looks at the volumes first and sends no
  word when only plugins' data is there (`internal/vagrantcli/cmd_info.go`); a script of someone else that always says `keep` meets a `400`
  for such an environment.
- **State outside the volume.** Checked, nothing keeps a plugin's own data in the daemon: the certificate authority, its issuer, the trust
  store, the leaf log and the grants of `certs` and Gossip's repository are all in the plugin's volume (`DataDir`). What the daemon holds
  keyed by environment is the egress service's (roots and trusts seen, the leaf cache, the grants held for the zone, the client certificates a
  person uploaded, the audit log) and the plugin service's own (the record with the accepted permissions, the proposals, the health ring
  in memory); `egress.ForgetEnvironment` and `plugin.Service.EnvironmentGone` already drop all of it when the environment is deleted
  (`environments.go` calls them), so nothing needed adding. `egress-ca-machines.json` (which machines were given the root) holds machine
  names only, no key or certificate, and goes as the machines are detached; it was left as it is.
- **Failure.** If Incus can't delete a plugin's volume, the change log says `failed` with the reason, the volume stays recorded under the
  environment's name (kept or not), and a person can delete it by name as a kept volume; the removal of the environment itself is not undone
  (it has no machines and no containers by then). This is the same as for the person's own volumes on a delete.
- **Audit.** One line per plugin volume in the change log (`kind: volume`, `action: delete`, subject `wei-plugin-<name>`, `by: daemon`, detail
  "for the plugin NAME; the environment was removed: the plugin's data was deleted with it", or, on a delete, "the environment was deleted"); the
  plugin service's own line (`kind: plugin`, `remove`) is as before.
- **The fake.** The fake engine keeps a plugin's files in a folder of its own and used to be told only by `disable --delete-data` that the
  volume was gone, so a removed environment made again found its old data (`plugin_lifetime` caught it). `volumes.Options.PluginDataGone` is
  now called by every deletion of a plugin's volume; the real engine needs nothing.
- **A stopped plugin container is removed too.** Found on podman: `stopPluginInstance` gave up on "The instance is already stopped" when the plugin
  had stopped itself, so the container (and the volume on it) stayed. Now a stop of a stopped container is what was wanted
  (`TestAStoppedPluginContainerIsRemoved`; `plugin_lifetime` waits for `stopped` before it removes the environment).
- **Tests.** `internal/volumes` (keep deletes the plugin's volume and logs it; nothing left when only plugin data was there), `internal/rest/provision`
  (no question for it, keep refused, the person's question names theirs and not the plugin's, delete takes both), `internal/vagrantcli`
  (`env remove`), the scenarios `plugin_lifetime` (fake, podman, host) and `plugin_container` (podman, host: the volume is gone from Incus),
  Playwright `environment-remove.spec.ts` and vitest `removeenv.test.tsx`.
