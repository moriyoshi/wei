# Observability as plugins: a collector in each machine, sinks in each environment (study, 2026-12-31)

> **Status: a study; phase O1 (the sink contract and the router) is built, see "O1 as built" at the end. The rest is not.** It answers one question from the owner (below) with options and a recommendation for each part,
> and ends with the decisions that are still the owner's. "Found" marks what was read in the code or the documents on 2026-12-31;
> "Guess" marks what was not measured or not read. The built parts it starts from are in [observability.md](observability.md) (steps 1 to 3),
> [plugins.md](plugins.md) and [third-party-plugins.md](third-party-plugins.md); the user's side is in `docs/telemetry.md`, `docs/logs.md` and
> `docs/plugins.md`.

## The owner's direction (2026-12-31)

- *(owner)* "Per-machine embedded OpenTelemetry collector, and per-environment OpenTelemetry-capable observability plugins (IMBH-backed stuff out
  of the box, pitot, etc.)". This is the answer to the idea that telemetry should be a plugin, not built in.
- *(owner, decision)* The console and journal logs that the daemon collects should be able to be plumbed to the OTLP collector.
- *(owner, decision)* "There are no viable alternatives to the IMBH server, and having it as a sole bundled plugin makes sense." The IMBH
  plugin is the **only** observability plugin we ship. Taken by default from it: the query contract (`otlp-query`) is designed for IMBH alone and
  stays first-party (no Grafana-compatible LogQL/TraceQL/PromQL contract, which was weighed as an option the same day); other backends (Pitot,
  a collector) are only ever third-party write-only sinks; and the `wei-logs` package's host-wide store is replaced by the plugin, not kept beside it.
- *(owner, decision)* "Retire wei-logs. We won't have a host-wide log collector." The `wei-logs` package goes, and with it the host-wide
  store program, `logs.store: remote` and `internal/logstore/remote`'s host service. Taken by default from it: the IMBH plugin ships **inside the `wei`
  package** (decision 5), its native store program carried in the plugin's box image, not run on the host; the retirement lands with O2, so until
  the plugin works the existing store keeps the Logs and Telemetry tabs working (nothing released, so no migration and no upgrade path for
  `wei-logs`); without the plugin turned on in an environment, nothing of that environment's logs or telemetry is kept (`memory` stays for tests
  and the fake daemon). To check: the size of the `wei` package with the store in it, and the arm64 build (decision 12).
- *(owner, decision, later the same day)* "The log parser should reside in the guest." See "The parser in the guest" below: it replaces
  R1 and the daemon-side conversion of section 6.

## What exists today (found)

```
app in the machine ─OTLP/HTTP 127.0.0.1:4318─► wei-agent receiver ─frames over the mux stream "otlp"─► weid ─► otlpintake ─► log store (wei-logs)
journal in the machine ─journalctl─► wei-agent ─"logs" stream, ack after store─► weid ─► logintake ─► log store (wei-logs)
```

- **The guest side is already a small collector.** `internal/agent/otlp/receiver.go` takes OTLP/HTTP (`/v1/logs`, `/v1/traces`, `/v1/metrics`;
  protobuf or JSON; gzip) on loopback only while the daemon holds the stream open. It checks method, path, content type and size (2 MiB, 4 MiB
  after gzip), applies a rate (100 requests/s, 1 MiB/s), keeps a bounded queue (8 MiB, 256 requests) and answers 429/503 when it is full, and
  counts what it refused. **It does not decode protobuf** (its header says so). It has no gRPC, no batching, no processors, and the queue is in
  memory only. The daemon opens the stream (`OpenOTLP`) only for a machine whose `telemetry` is on and that runs.
- **The daemon decodes everything** (`internal/otlpintake`: protobuf with `go.opentelemetry.io/proto`, JSON too). It stamps `wei.environment` and
  `wei.machine`, removes `wei.*` attributes the guest sent, caps attributes, names, events, series (1,000 a machine), time skew, and rates (about
  2,000 items/s, 1 MiB/s). For traces and metrics it **rebuilds** the request and hands the bytes to `logstore.Telemetry.IngestTelemetry`; **logs
  are not kept as OTLP**: they become `api.LogRecord` with `source: otlp` and go through `Store.Append`. So there is no OTLP log request to forward
  today; one would have to be written from the record.
- **Journal lines** come over their own stream from the agent's `journalctl`. `logintake.EntryRecord` makes an `api.LogRecord` (severity from the
  syslog priority, unit, identifier, pid, boot, message cut at 64 KiB, at most 16 fields). `logMgr.flush` calls `store.Append(recs, checkpoint)` and
  only then acks the agent: the record and the position are stored together, so a restart neither loses nor repeats a line; the journal is the
  buffer when the store is away. A hub then publishes the kept records to followers.
- **There is no console log.** No code reads an Incus instance's console log (`GET /1.0/instances/NAME/console`) or any console stream for logs. The
  only machine logs the daemon keeps are the journal and the OTLP logs. See "Machine logs" and decision 8.
- **The store is one program for the host.** `wei-logd` (package `wei-logs`, `packaging/logd/`, 82 MB stripped, IMBH in Rust linked through
  `.syso` files, glibc 2.35 or newer) listens on a Unix socket under systemd and keeps one database per machine under `/var/lib/wei-logd`. The
  daemon talks to it over JSON frames (`internal/logstore/remote`, protocol version 1, 16 MiB frames). `logs.store: auto` uses it when the socket
  exists; without it the logs API answers 503 "not installed", and nothing is kept. `memory` is for tests. The `.syso` build is **amd64 only**
  (TODO, "Rebuild the native files for arm64": the Rust shim was killed for memory at 8 and 10 GB).
- **A plugin** (`docs/plugins.md`): its own container with no network card, a volume of the environment, endpoints that the daemon calls or that
  machines/people/AI agents call through the daemon, a manifest a person accepts, health. It runs while the environment has a running machine and
  stops 20 s after the last halts; a call to a stopped plugin is refused at once (`503 plugin_down`). Its data goes with the environment, never
  with machines. Its image is embedded (`certs`), a catalogue box (`plugin_image`), or the image inside a third-party package.
  The daemon is a possible caller already (`callers: [daemon]`; health uses it), with `max_request` up to 64 MiB and `rate` up to 100,000 calls a
  minute for each caller.
- **Size of the agent** (found, built files at `internal/agent/embedded/bin/`, built 2026-12-31; there is no separate `wei-agent` under `bin/` or
  `build/`): `wei-agent` for Linux 13,959,328 bytes (13.3 MiB), `wei-agent.exe` 11,227,648 bytes (10.7 MiB).

## 1. The per-machine collector

The owner's words say "embedded collector". The agent has the receiver, the bound and the queue already; what it lacks is listed in the table.

| What a collector does | In the agent today | Missing |
|---|---|---|
| Receive OTLP/HTTP | yes (4318, loopback) | |
| Receive OTLP/gRPC | no (4317; `docs/telemetry.md` says so) | the form some SDKs default to |
| Bounded queue, backpressure | yes (8 MiB, 256 requests, 429/503, counters; the stream's window holds it back) | a queue that survives the agent or the daemon being away (memory only) |
| Batch, compress | no: one frame for each request | batching helps the daemon's per-call rate to a plugin (see 2) |
| Processors (filter, redact, sample) | no | wanted only if a person asks |
| Resource attributes | none: the daemon stamps them | |

**Options.**

- **A. Keep the minimal receiver in `wei-agent`, extend it as needed.** Pure Go, libc-free, still the byte-shoveller it is. gRPC can be added
  without the grpc library: a unary OTLP `Export` is HTTP/2 with a 5-byte message prefix and trailers, and the agent could carry the message bytes
  undecoded like the HTTP ones (**guess**: a few hundred lines, to be tried in a spike; the agent's rule is no cgo, which holds either way).
  Size: a few tens of KiB for the receiver, a little more with gRPC.
- **B. Embed `otelcol` components** (the OTLP receiver, the batch processor, an exporter) in `wei-agent`. It would give processors and a known
  configuration, and cost the agent: **estimate, not measured**, 10 to 25 MiB more in the binary (collector's `pdata`, `grpc`, `zap`, `confmap`, a
  large dependency tree and a licence list to keep in `notices-check`), a second decoder of guest bytes in every guest, and a configuration
  surface the person has to understand. The guest agent runs in guests we know nothing about; its size is paid in every machine and every update.
- **C. A real collector as a machine's own program** (a catalogue box, or the person's own `otelcol` in the machine, sending to `127.0.0.1:4318`).
  Costs the agent nothing and gives a person processors when they want them; the agent's receiver is its upstream.

**Does the agent decode?** No: prefer not (it is what keeps A small, and the daemon must check anyway because a guest is not trusted).

**Resource attributes** for environment and machine are set by the daemon, never by the guest (as built: `wei.environment`, `wei.machine`;
guest `wei.*` removed). Proposed additions, all daemon-side: `wei.machine.id` (the instance's id, so a machine replaced under the same name is
told apart) and `wei.log.source` (below). Nothing about identity is ever taken from the request.

**Recommendation: A**, with gRPC (4317) as a later step, C as the answer to "I want processors", and B refused unless a spike shows a size under
about 2 MiB (it will not). The "embedded collector" the owner names is, in this reading, the receiver that is there.

## 2. The daemon as a router

Today: the daemon decodes, checks, rebuilds and stores. The owner's direction makes the store one destination among the plugins' sinks.

**Options for what the daemon does with the bytes.**

- **R1. Decode once, forward the rebuilt bytes** (what `otlpintake` does for traces and metrics, plus a writer for logs). The daemon stays the only
  parser of guest bytes and the only one that stamps identity; every sink gets clean, bounded, standard OTLP, so **any OTLP-capable backend works
  with no adapter** (pitot, a collector, an IMBH plugin). Cost: parsing in the root daemon, bounded by its caps (2,000 items/s a machine, found).
- **R2. Forward the bytes undecoded** (the agent's caps and the daemon's size and rate caps are all it applies). The parser moves into each plugin's
  sandbox, which is a better place for a parser of hostile bytes. But identity cannot be stamped without parsing, so every sink must stamp it from
  `Wei-Environment` and `Wei-Machine` headers and drop the guest's `wei.*` itself; a backend that does not know these headers (pitot) needs an
  adapter in its box, and a third party's adapter is a third party's promise. Series caps, time skew and attribute caps would be the plugin's too.
  A wire-level trick (append a `Resource` message to each `ResourceLogs`, since protobuf merges repeated fields) adds attributes without a full decode,
  but cannot remove the guest's `wei.*` ones or its look-alikes (**guess**; not tried).

**Recommendation: R1 for the first phases.** It is built, it keeps the rule "the daemon says where it came from", it makes third-party sinks
simple, and the sink never sees a structure the daemon did not check. R2 stays an option if the parser in the daemon ever worries us; the
interface to a sink (below) would not change.

**The router itself.**

- One decode, then **fan-out to every enabled sink** of the machine's environment. A sink is a plugin that declares it can take OTLP (below).
- **A bounded queue for each sink** (bytes and requests, like the agent's), so a slow plugin never holds back the others or the guest. When a
  queue is full the oldest request is dropped and counted for that sink and signal; the application is never refused because a sink is slow
  (the agent's queue and the stream window already answer for the daemon being slow).
- **Batching.** The agent can send 100 requests a second; a plugin endpoint is rate-limited by the daemon to at most 100,000 calls a minute (about 1,666
  a second) for each caller, and the manifest's default is 600. The router joins the `ResourceLogs`/`ResourceSpans`/`ResourceMetrics` of
  requests of one signal into one request (at most 250 ms or 1 MiB, **guess**) before the call. Retries: 429/503 and `plugin_down` back off and
  keep the batch in the queue; it is dropped when it ages past a limit (**guess**: 2 minutes).
- **Counters** for each (machine, sink, signal): sent, failed, dropped by the queue, bytes, last error and time. They go in `observe telemetry`
  and on the plugin's card next to the plugin's own health. Dropped data is never silent.
- **Which sinks receive a machine's data.** Three levels, all person's choices: the machine's own `telemetry` (and `logs`) switch decides whether
  anything is collected at all (as today); a plugin must be enabled in the environment (a person accepts its manifest); and a plugin has a
  **machine scope** ("all machines" or names) already, for third-party plugins ([plugins.md](../../../docs/plugins.md), "Which machines"). **Option
  P1: the scope is the per-machine choice** (give the built-in plugins the same scope field). **Option P2: a per-machine list of sinks** next to the
  switch. **Recommendation: P1.** It is built, and the person reads the same screen they read when they accepted the plugin. A per-machine list
  can be added later without changing the sink contract.
- **With no plugin on.** Today the daemon keeps the data in the store of `wei-logs`, and without that package nothing is kept (503). The same rule
  carries over: **no query-capable sink on means the Logs and Telemetry tabs say so, in words, and offer to turn the IMBH plugin on.** With
  telemetry on and **no sink at all**, the receiver does not listen (apps get "connection refused" and drop, the cheapest answer) and the
  machine's status says `no destination`. `logs.store: memory` stays for tests and for the fake daemon.

## 3. The plugin contract

Two capabilities in the manifest, in this order of importance.

**`otlp-sink` (write).** The plugin takes OTLP.

- A manifest field that names the capability and the three endpoints, which are ordinary `http` endpoints for caller `daemon` and method `POST`:
  `/v1/logs`, `/v1/traces`, `/v1/metrics` on the plugin's `port` (so the manifest checks exact paths as it does now). The body is protobuf
  (`application/x-protobuf`), already checked, with the machine's identity in the resource. A plugin may take only some signals (it says which).
  Pitot's own paths and its port 7520 fit this shape unchanged (**found** in its README: OTLP HTTP and gRPC on 7520).
- The permission in words, derived by the daemon like the others: "Receives the logs, traces and metrics of the machines it serves (what
  applications and the journal write, which can hold secrets)." Class `elevated`. A third party may declare it: a sink has **no network**, so
  what it receives cannot leave the host except through what it writes into its own volume and what a person reads through the daemon.
  (Egress is a separate permission, not built for third parties.)
- A fixed `delivery.headers` (for instance `Authorization: Bearer ...`) declared in the manifest, because some backends insist on a token. It is
  not a secret: only the daemon reaches the port. (Pitot requires an ingest bearer token, **found**.)
- **Guess, to check in the dispatcher:** whether a request's `Content-Type` and body length pass for a daemon-originated call as they do for a
  machine's.

**`otlp-query` (read), optional.** The built-in Telemetry and Logs tabs, the CLI (`observe logs|traces|metrics`) and the `observe` MCP tools
render from one contract: the Go interfaces `logstore.Store` and `logstore.Telemetry` carried over a plugin endpoint.

- **For the first-party IMBH plugin,** the contract can be the existing frame protocol (`internal/logstore/remote`, protocol 1) over a plugin
  `stream` endpoint: the daemon dials the plugin's loopback port through the relay (the manifest line of JSON first, then frames), and the remote
  client takes a dialer instead of a socket path. Nothing about the operations, the checkpoint-with-records rule or the paging changes. (Guess:
  the client reconnects as `auto.go` does today; a stream endpoint's `idle_seconds` is 1 to 3600, so the client must reconnect.)
- **For any other plugin,** the contract would be HTTP and JSON, one endpoint for each operation, with the shapes of `api.LogPage`,
  `api.TracePage`, `api.Trace`, `api.AppMetricList`, `api.AppMetricRange`, usage and delete. Write it only when a second plugin wants it; a design
  made from one consumer is a guess.
- At most one **primary store** for the tabs in an environment (the first query-capable plugin turned on; the person can change it). Other sinks
  are write-only mirrors.

**A plugin that only has the write contract** (pitot, unless someone writes an adapter from our query shapes to its PitotQL) gets no data in the
built-in tabs. The tabs say who receives the machine's data and why there is nothing to show here. Its own tools are the other way in:

- **How a plugin's UI is exposed today (found): it is not.** A plugin has no network and no page. The Plugins tab shows a generic card (state,
  health, endpoints, counters, permissions) and `:call` lets a person fetch an endpoint up to 1 MiB, shown as text. There is no reverse proxy to
  a plugin's web page, no iframe, no link out (a link to what? the plugin has no address a person can reach).
- **How its MCP tools are exposed today (found):** a manifest endpoint with `callers: [mcp]` and an `mcp:` tool declaration (name, description,
  JSON schema) becomes a tool of the machines' MCP endpoint once a person granted it (`certs_trust_coverage`, Gossip's). The tools are **declared
  statically by the manifest**; the daemon does not speak MCP to the plugin. **A third party may not do this yet**: `serves-agents` is held for
  phase T4 (tool names `plugin.<name>.<tool>`, answers marked as untrusted text, a size cap), and `mcp` is not an allowed caller in a package.
- **What is missing for a plugin with its own UI:** a person-facing proxy under a separate origin per plugin (so that its cookies and scripts do
  not share the daemon's origin; see [web-ui-security](../web-ui-security.md)), with its own login question (pitot has one). **Recommendation: not now.**
  It is a large decision of its own; the tabs, the CLI and the tools of the contract cover what people do daily.
- **What is missing for its MCP tools:** T4's `serves-agents` for third parties, and a package author who writes the static tool list and a shim
  that turns each tool into an HTTP call to the plugin. The daemon should not pass through a plugin's own `/mcp` (pitot's uses Streamable HTTP with
  OAuth discovery and a public HTTPS URL, **found**), which would also let a plugin change its tool list at run time.

## 4. Lifecycle gaps

| Gap | Today | Options | Recommendation |
|---|---|---|---|
| **Reading after the machines stop** | The store is a host program; logs of a stopped machine can be read. A plugin is stopped 20 s after the last machine halts and a call gets `503 plugin_down`. | **(a)** start it on demand for a person's (or a token's) read, stop it after an idle time; the caller waits or is told "starting". **(b)** a manifest flag that keeps a query-capable plugin up as long as the daemon runs. **(c)** accept it: the tabs say "the store runs while a machine runs". | **(a)**, with a manifest field (`reads_while_stopped`) that only a query-capable plugin may use, an idle time of 5 minutes (**guess**) and a visible "Starting the log store..." state that the page polls. (c) loses what makes logs useful: reading after the crash. (b) holds up to 768 MiB for nothing. Measure the cold start of the container (not measured; IMBH alone restarts in about 0.25 s, found in `docs/logs.md`). |
| **Writes while it is down** | Journal: the record waits in the journal, the guest's position is not moved. OTLP: refused to the app (503), the SDK retries; nothing is kept. | The sink queue (2) holds a few minutes. | Keep this; say it in the docs. No disk queue in the daemon. |
| **Machine destroyed** | `destroy` deletes the machine's records (and says so first). | A callback: the plugin service implements `MachineGone` (the hub exists, [plugins.md](plugins.md) "The service contract") and calls the sink's `forget` endpoint (`DELETE`, caller `daemon`, by machine name). If the plugin is stopped: **start it for the call, or keep a tombstone** in the daemon's state and replay it at the next start. | Tombstones: `destroy` never waits and never fails because a plugin sleeps; the entry is removed when the sink answers. A plugin with no `forget` endpoint is **named in the destroy dialog** ("kept by pitot for its retention"), because we then cannot delete. The same call is `observe logs --delete`. |
| **The environment removed** | The plugin's volume goes with the environment (decided 2026-12-27). | none needed | Unchanged: the records go with the volume. |
| **Retention and size** | `/etc/wei/logd.env` for the host store (7 days, 512 MiB for all machines, a share each); the daemon's `logs.*` only for `memory`. | Manifest `settings` of the plugin (retention hours, max MiB), which the daemon already turns into `WEI_SETTING_*` and restarts the program for. | Settings, per environment. The budget is now per environment, not for the host: n environments can each hold 512 MiB (say it in `docs/logs.md`). |
| **Usage figures** | `TelemetryUsage` and the counts shown in the destroy dialog. | a `usage` operation in the query contract | Part of the query contract. |

## 5. The IMBH-backed first-party plugin

The store becomes **a plugin whose image holds `wei-logd`**, one container for each environment, its database on the environment's volume.

- **Why it fits.** The reason `wei-logd` is a package of its own is that the daemon is one static program and IMBH needs glibc. A plugin container
  has its own root file system, so **glibc moves inside the container** and the host's libc stops mattering: the floor "glibc 2.35 or newer" and
  the untested Ubuntu 22.04 / Debian 12 item in TODO disappear. The unit's hardening (`PrivateNetwork`, `ProtectSystem`, memory and task limits)
  is replaced by the plugin sandbox (no network, unprivileged, own id range, memory in `resources`).
- **Where the image comes from.** The daemon cannot carry it (82 MB, glibc). The three kinds of image of `docs/plugins.md` do not fit: `embedded`
  is the daemon's own program, a catalogue `box` is built locally from a recipe (the recipe would have to fetch the binary), and a third-party package is
  not trusted to ask for `needs`, `serves-agents` or a query contract. **Proposed fourth kind: a package file installed by a `.deb`.** The package
  `wei-logs` ships `/usr/share/wei/plugins/logs.weiplugin` (a normal package: `plugin.yaml`, `images/amd64.tar.gz`, the digest), and the daemon
  trusts it because it is a root-owned file in that folder whose digest is the one the package's own manifest lists. It would be a first-party
  tier: it may use what first-party plugins may use. It must appear in `GET /plugins/shipped` so that the launch dialog's **Plugins** group and
  `wei up --enable-plugin logs` offer it. (Guess: the work is a second source of "shipped" manifests and a pinned digest list; the unpacking,
  the digest check, the review and the soft limit are the third-party code.) Alternative: put it in the daemon's package as a 60 to 100 MB file
  (compressed, **guess**); it makes every install pay for a plugin most never use. Alternative: build the container locally on first use; it
  needs the network and a recipe, and the plugin is `image_unavailable` without it.
- **The Go side** is the program that exists (`logd/`), with its listener changed from a Unix socket under systemd to the loopback port the plugin
  contract wants, and `--allow-uid` replaced by "the daemon is the only client" (the relay says who calls). The store tests (`make logs-test`) stay.
- **No migration.** Nothing has been released (memory: 0.1 to 0.3 were test labels). The package stops installing a systemd service and a socket;
  `/var/lib/wei-logd` is not read. No compatibility line in the daemon.
- **What changes for a person:** turning on logs needs the plugin on in the environment (a click in the Logs tab, or ticked in the launch dialog),
  one store for each environment, nothing at boot, and reading after the machines stop wakes the plugin (4).
- **arm64.** The native files are amd64 only (`native.sha256` names an amd64 tarball, 11.7 MB). The arm64 build of the Rust shim was killed for memory
  at 8 and 10 GB with fat LTO (TODO). A plugin image is built for the host's architecture, so an arm64 host has **no IMBH plugin** until this is
  done. **Recommendation:** build the arm64 native files once on a bigger machine (CI), keep fat LTO (thin LTO changes the output: the TODO's own
  warning), and say in the meantime that an arm64 host keeps no logs.
- **Memory.** `wei-logd` ran with `MemoryHigh=768M`, `MemoryMax=1G`, `--memory-mb=256`. As a plugin the manifest's `resources.memory_mib`
  would be chosen by us (the 1 GiB ceiling is for third parties). Each environment with logs on and a running machine holds up to that; the
  host-wide single process did not. **Measured and decided on 2027-01-01** (256 MiB, 1 CPU, buffers a quarter of the memory): see "Resources" below.

## 6. Machine logs into the same pipeline (the owner's decision)

The journal's lines (and a console's, once there is one) become **OTLP log records** and go to the sinks the way an application's do.

**Where the conversion happens: in the daemon.** `logMgr.flush` already has the kept `api.LogRecord`s. Convert there, after `store.Append`, and hand them to the
router. The guest's lines are still untrusted text: everything in the record has been through `logintake` (labels cut, controls counted, fields
capped). The conversion adds nothing the guest chose except what is already data.

| OTLP | From |
|---|---|
| Resource `wei.environment`, `wei.machine` | the daemon (the connection), as for applications |
| Resource `service.name` | `Unit` (else `Identifier`): the inverse of what OTLP-in does today (`unit` is the application's `service.name`) |
| `wei.log.source` (resource) | `journal` (later `console`); an application's OTLP logs get `otlp` |
| `TimeUnixNano` | the record's `Time` (the machine's word); `ObservedTimeUnixNano` the daemon's `ReceivedAt`; `wei.time_skewed` as for OTLP in |
| `SeverityNumber`, `SeverityText` | syslog priority 0..7 to OTLP: emerg 21, alert 19, crit 18, err 17, warning 13, notice 10, info 9, debug 5 (the data model's appendix, **from memory: check it**), the syslog name as the text |
| Body | the message, as text (already cut at 64 KiB, `truncated` kept as an attribute) |
| Attributes | `process.pid`, `wei.journal.identifier`, `wei.journal.boot`, the journal's other fields as `wei.journal.<name>` (the 16 fields already kept), `log.record.uid` = a hash of boot and cursor so a sink can drop a repeat |
| `gap`, `dropped`, `restored`, `started` records | not log lines: sent as records with `wei.log.kind` set, so a sink knows there is a hole (or left out of the first version: **decision 7**) |

**Reliability.** The primary store keeps what it keeps today: record and checkpoint in one call, ack after. Mirrors are best-effort: they get the
batch after the primary stored it, from a bounded queue; a daemon crash between the two can send a batch twice (hence `log.record.uid`) or lose it
to a mirror. In an environment **with no primary store** (only pitot), the daemon would need to hold the checkpoint itself and ack the agent after
the sinks took the batch; it is a second delivery mode with its own failure cases. **Recommendation:** in the first version, no primary store
means no journal reading (the switch says "needs a log store"), and the mirror mode is built when someone needs a pitot-only environment.

**One switch or a sub-switch.** `logs` is the person's consent to read the journal's text; `telemetry` is the consent to take what applications
send. Both hold secrets for different reasons. **Recommendation: no new switch.** `logs` on means the journal goes wherever logs go (the primary store and
every sink that serves the machine); `telemetry` on means applications' OTLP goes the same way. Both stay off by default. The Telemetry tab's
panel and the plugin's enable dialog **offer** the other switch ("also take the journal"), never turn it on alone. Enabling a sink does not turn a
switch on.

**What the Logs tab shows without a plugin.** The same as today without `wei-logs`: it says there is no log store and offers the plugin. The
`memory` store remains a configuration for tests. (A short live tail from the follower's hub, without history, would work with no store; it is not
the same product and is left out.)

**Duplicates.** An application that writes to the journal and also exports OTLP logs puts the line in twice, once without the trace id. Options:
**(a)** keep both and mark the origin (`wei.log.source`) so the sink and the tabs can filter (the Logs tab already has "where from"); **(b)**
try to match them (by text and time: unreliable, and a guest could use it to hide lines); **(c)** a per-unit exclude list of the journal. **Recommendation: (a);** (c) later if someone asks.

**Retention and deletion.** Each sink has its own (settings); `observe logs --delete` and `destroy` call each sink's `forget` (4), and say which
sinks cannot.

## 7. Pitot as a third-party plugin

Facts from its README (**found**, fetched 2026-12-31): one binary and one data directory (Parquet, DuckDB state, SQLite); OTLP HTTP and gRPC, the UI, the
API and MCP all on port 7520; ingest needs a bearer token (`PITOT_INGEST_TOKEN`); UI login by a link or OIDC, `PITOT_AUTH_CODE_SECRET` of 32 characters or
more required in local mode; retention 30 days by default (`PITOT_RETENTION_DAYS`); configuration only from environment variables; MCP at `/mcp`
(Streamable HTTP, OAuth, needs `PITOT_PUBLIC_URL`); Docker image `labstack/pitot` (also `ghcr.io/labstack/pitot`), volume at `/var/lib/pitot/data`;
Apache-2.0, with a separate trademark policy; **pre-release ("alpha"), changes without migration paths, one node, no replication.**

- **How it gets in.** A Docker Hub image is not a plugin image. A package needs an Incus unified image (`images/amd64.tar.gz`, a root file system)
  plus `plugin.yaml`. The route: someone exports the image's file system (an OCI export), adds a **launcher** as `command` (the manifest's `command`
  is one program with no shell, and its environment is only `WEI_*`; pitot wants `PITOT_*` variables, an auth secret and a token), and runs
  `wei plugin pack`. The launcher sets `PITOT_DATA_DIR` to `$WEI_PLUGIN_DATA`, makes the auth secret once and keeps it in the volume, sets a
  fixed ingest token that the manifest's `delivery.headers` repeats, maps `WEI_SETTING_RETENTION_DAYS`, and runs pitot. The package is the
  packager's, signed by their key; **we should not ship or sign one** while pitot is alpha, and should not use its name or logo as if it were an
  endorsement (trademark policy). `docs/plugin-authors.md` can use it as a worked example once someone has tried it.
- **What works with the contract above.** `otlp-sink` (logs, traces, metrics on `/v1/*` and port 7520) works as the manifest is today plus the
  new capability. Its memory (DuckDB) must fit `resources.memory_mib` (at most 1 GiB by default policy): **not measured**.
- **What does not work yet.** Its UI (no proxy, and its login by email needs the network); its alerts by webhook (no network); `pitot login-link`
  (no exec in a plugin); its MCP server (3); deletion of one machine's data on destroy (**guess**: no per-resource delete, so it is "kept for
  retention" in the destroy dialog); the built-in tabs (no query contract).
- **Risks.** An update of an alpha product may not read the old data ("no migration paths"): telemetry is disposable, but the plugin update flow
  keeps data and a person should be told; pin the digest. A single node is fine for one environment. A fast-changing MCP and API means the
  adapter's tool list breaks often.
- **Recommendation:** document pitot as the example of a write-only sink, do nothing for it in code beyond the contract, and revisit when it has a release.

### Pitot's query side (read 2026-12-31: pitot.dev/docs/reference/api, /reference/mcp, /guides/mcp; the repository's README, docs/operations.md, docs/authentication.md)

- **HTTP:** query routes exist on port 7520 (`POST /api/queries/run`, `/api/queries/exemplars`, `GET /api/traces/:id`, `/api/telemetry/schema`,
  the PitotQL parse, format and complete routes), all needing `telemetry:read`. Their bodies and answers are not documented, a browser session is
  the documented credential, and the page says the `/api/*` routes "serve the browser client and can change without migration paths". Not a
  contract to build on.
- **MCP is its stable interface** ("MCP is the agent interface"): `/mcp`, 17 model-visible tools, read-only for telemetry: `query_telemetry`
  (PitotQL text such as `spans where status:error | count() by service`, a structured query, or one SQL `SELECT`), `search_logs`, `inspect_trace`,
  `get_overview`, `get_service_performance`, `get_service_topology`, `get_service_dependencies`, `get_telemetry_schema`, `get_insights`, plus
  dashboard tools. It needs OAuth (dynamic registration, tokens bound to a stable `https` `PITOT_PUBLIC_URL`) and an `Origin` that matches it.
- **No delete:** no route or tool deletes telemetry; only `PITOT_RETENTION_DAYS` (default 30) expires it. So "forget on destroy" can't be honoured.
- **Its tools filter by `namespace` and `service`**, which an adapter could fill from the identity headers (`service.namespace` = the
  environment, a machine attribute), once 1a's adapter exists.
- **What it means here:** wei's built-in tabs can't read from Pitot (no documented query contract). The way in is its MCP server, passed through
  the plugin's MCP mechanism, which needs the OAuth flow brokered by the daemon (not built; third-party MCP waits for T4) and a stable public URL
  inside a box with no network. Pitot stays "write-only sink, community package" (decision 10); its own UI waits for the UI proxy (decision 11).

## 8. Security

- **What parsing leaves the daemon:** with R1, none; the daemon is the one parser, as today. The plugin gets bytes the daemon wrote. With R2 the
  parser would move into sandboxes, and identity would depend on each plugin; refused for now (2).
- **Guest-untrusted rules kept.** Identity (`wei.*`) only from the daemon; every guest string through the existing cutters; the journal's record
  fields as before; no path, command or address from a guest reaches the host (a sink gets bytes and attributes, and chooses nothing). A plugin's
  own writes are its volume's, with the disk limit.
- **The sink is a new reader of secrets.** A sink holds what applications and the journal wrote. Mitigations: no network for first-party and
  third-party plugins (egress is separate and not allowed for a third party); the permission is `elevated` and is read in words by the person
  turning it on; the machine scope is theirs; `delivery.headers` carries nothing secret. Residue: a plugin that is also reachable by `person` and
  `mcp` callers serves what it holds to them (the daemon's rules for those callers apply).
- **Person only.** Turning a plugin on, choosing a primary store, scope, and the `logs` and `telemetry` switches stay a person's: the API of a
  signed-in person, the web UI, the command line; not a machine, not an MCP client, not a Vagrantfile alone (a Vagrantfile may propose, as for
  other plugins). Nothing turns a switch on because a plugin was turned on.
- **Answers back from a plugin are its word and untrusted**: sizes, shapes and text of a query answer are checked by the daemon as the store's are
  (the remote client already validates), and shown as text.
- **Rates and sizes** at every hop: the agent's, the daemon's intake, each sink's queue and `max_request`, and the plugin's own.

## 9. Phases

| Phase | What | Needs |
|---|---|---|
| **O0** | This study decided. | the owner's answers below |
| **O1** | The sink: the `otlp-sink` capability in the manifest and its permission words; the router (one decode, a writer for log records, per-sink bounded queues, batching, retries, counters in `observe telemetry` and the card); a **test sink** in the fake daemon and in an e2e scenario (a plugin that stores what it gets); the `no destination` state. Changes `docs/telemetry.md`, `docs/plugins.md`, `docs/plugin-authors.md`, the OpenAPI (status fields, the manifest). | R1, sink scope = plugin scope |
| **O2** | The IMBH plugin: the `.weiplugin` in the `wei-logs` package, the first-party package tier and `plugins/shipped`, the remote client over a stream endpoint, `reads_while_stopped`, `forget` and tombstones, settings for retention, the Logs and Telemetry tabs reading the primary store, the launch dialog's Plugins group offering it. Removes the systemd units and the socket. | decisions 3, 5, 6, 12 |
| **O3** | Journal lines to the sinks (conversion in `flush`, `wei.log.source`, `log.record.uid`, the offer of the other switch). | O1, decisions 7, 9 |
| **O4** | Console logs (Incus's console log, if that is what is meant). | decision 8 |
| **O5** | gRPC receiver in the agent (4317); the per-machine sink list if wanted; T4's `serves-agents` for third parties; a first query-less third-party sink tried for real (pitot's package by someone else). | decisions 2, 4, 10, 11 |

Tests that O1 and O2 owe, by the rules of `AGENTS.md`: a fake sink that behaves like the real dispatcher (rate, size, 429, down), a test that a guest's
`wei.*` never reaches a sink, one that a slow sink does not slow another or the guest, one that a destroyed machine's tombstone survives a daemon restart
and a sleeping plugin, the e2e scenario on podman with a real plugin box, and a measurement of the cold start and of memory per environment.

## The parser in the guest (the owner's decision, 2026-12-31)

The owner: "the log parser should reside in the guest". What follows is taken by default from it; the open points are marked.

- **The guest agent parses and converts.** It reads the journal (as today) and turns each line into an OTLP log record itself (the table of
  section 6, built in the agent: severity from the priority, `service.name` from the unit, the journal fields as attributes). It also normalizes
  what applications send (decode, apply the caps, encode again). The agent stays libc-free: protobuf in pure Go, no otelcol (decision 2 stands).
  The Windows agent does the same for what it reads later (the event log); until then it sends nothing.
- **The guest is still untrusted**, so nothing the agent did is relied on. Its normalizing helps an honest guest and costs a hostile one
  nothing it didn't already have. The rule that keeps the daemon safe moves from "the daemon checks the structure" to "**the daemon parses no
  guest bytes**".
- **So the daemon forwards undecoded: R2 instead of R1** (taken by default; it follows from the decision). The daemon applies what it can
  without parsing: byte and request caps, a rate per machine, and the counters. It never reads a field of the payload.
- **Identity travels beside the payload, not in it.** Every delivery carries `Wei-Environment`, `Wei-Machine` and `Wei-Log-Source` headers set by
  the daemon from the connection. A sink must stamp them on what it stores and must drop or rename any `wei.*` attribute the guest put in. This
  is part of the `otlp-sink` contract, and the test sink checks it.
- **The sink is the trusted parser, in its sandbox.** It is the one that must survive hostile bytes: series caps, time skew and attribute caps
  become the sink's job (the IMBH plugin takes `otlpintake`'s checks with it, moved out of the daemon). A third-party sink that is not adapted
  (pitot) can't honour the headers. **Open: whether such a sink is allowed at all**, or only through an adapter in its box (recommended: only
  with an adapter; otherwise the guest could claim to be another machine in what that sink shows).
- **What leaves the daemon.** `internal/otlpintake` (decode, sanitize, rebuild) and the journal conversion move out of the daemon: the parts
  that check go to the IMBH plugin, the parts that convert go to the agent. `logintake`'s text checks go with the store too. The daemon keeps
  the framing of the agent's stream, which it already parses.
- **The built-in store, while it exists** (before O2), needs a parser somewhere. Recommended: O1 ships the router and the test sink, and the
  existing store reads through the same sink interface in a sandboxed helper, so the daemon never decodes even in the interim. **Open.**
- **The console log is the daemon's job** (owner, 2026-12-31: "console logs should be then handled by the daemon"; "console" is Incus's
  console log of an instance, the serial output: boot messages, kernel panics, which nothing collects today). Incus keeps it on the host, so the
  daemon reads it from Incus and sends it on, under the `logs` switch, `Wei-Log-Source: console`. Taken by default: the bytes are still the
  guest's, so the daemon only **frames** them (splits lines, caps a line and the rate, makes invalid UTF-8 and control bytes harmless, the time is
  the daemon's) and never interprets them (no severity guessed, no fields); each line is one log record body, the identity in the headers. It
  works for a machine with no agent, which is the point of it (a VM that does not boot). Open: whether the Activity log (the daemon's change log)
  and the operations' output go to the sinks as well.
- **Checkpoints.** The agent keeps the journal cursor today and the daemon acks after the store took the batch; that stays, with the ack after the
  primary sink took it.

What this changes in the decisions below: decision 1 is answered (undecoded, R2); a new decision is whether an unadapted sink is allowed;
decision 8 is answered (the console is Incus's, handled by the daemon); decision 9 stands.

## The owner's decisions still open

1. ~~**Decode once in the daemon, or forward undecoded?**~~ **Answered (owner, 2026-12-31): the parser is in the guest**, so the daemon forwards
   undecoded (R2) and identity travels in headers ("The parser in the guest"). New open point: 1a. **May a sink that can't honour the identity
   headers (pitot unadapted) receive data?** Recommendation: only through an adapter in its box.
2. **The collector in the agent:** extend the minimal receiver (gRPC later, by hand, no otelcol components), and send people who want processors to
   their own collector in the machine. Recommendation: yes.
3. **May a third party declare `otlp-sink`?** Recommendation: yes, class `elevated`, because a sink has no network; the query contract stays
   first-party until a second plugin wants it.
4. **Which machines a sink serves:** the plugin's machine scope (give first-party plugins the same field), not a per-machine list. Recommendation: scope.
5. **How the IMBH plugin is delivered:** answered (owner, 2026-12-31): `wei-logs` is retired and the IMBH plugin is the sole bundled observability
   plugin, so it ships inside the `wei` package.
6. **Reads after the machines stop:** start the plugin on demand for a read, stop it after 5 idle minutes. Recommendation: yes; and measure the
   cold start before promising "no wait".
7. **Machine logs' records that are not lines** (`gap`, `dropped`, `restored`, `started`): send them to sinks as marked records, or only to the primary
   store. Recommendation: the primary store only in the first version.
8. **What "console" means.** **Answered (owner, 2026-12-31): Incus's instance console, handled by the daemon** ("The parser in the guest"). Open: 8a, the Activity log and operations' output to sinks too? Recommendation: Activity yes, by environment; operation output as raw text. The notes kept: the daemon keeps no console log today. If it is the instance console of Incus (boot and kernel output, the serial log of a
   VM), it is a new collector with no cursor to resume from (it has to be read whole and compared), a per-boot id, and size limits to measure (**guess**:
   Incus bounds the buffer). Recommendation: after O3, under the `logs` switch, `wei.log.source=console`; confirm that this is what was meant.
9. **Journal and OTLP duplicates:** keep both and mark the source. Recommendation: yes.
10. **Pitot:** no package from us while it is alpha; the contract is enough for a community package; a worked example in `plugin-authors.md` later.
11. **A person-facing proxy for a plugin's own UI:** not now. Recommendation: wait until a plugin needs it and the web-ui-security design has an answer for
    a second origin.
12. **arm64:** build the native files once on a bigger machine and keep fat LTO. Without it, an arm64 host has no log store. Recommendation: yes, a CI job.
13. **Switches:** no new switch; `logs` for the journal, `telemetry` for applications; the dialogs offer the other one. Recommendation: yes.
14. **No primary store means no journal reading** in the first version (a pitot-only environment waits for a second delivery mode). Recommendation: yes.

### The rest, taken by default (2026-12-31)

The owner answered 1, 5 and 8 and the direction of the rest; every other open decision is taken by its recommendation above, so that building
can go on. Each can be reversed by saying so; none is built beyond O1 yet.

| # | Taken by default |
|---|---|
| 1a | A sink that can't honour the identity headers (an unadapted pitot) is allowed only through an adapter in its box. The contract says the sink stamps and drops `wei.*`; the daemon can't check it (it reads no payload), so the permission words say it, the class of a third party's sink is elevated, and the test sink shows what honouring it means. |
| 2 | The collector in the agent stays the minimal receiver (no otelcol components); gRPC (4317) comes later, written by hand (O5). Whoever wants processors runs their own collector in the machine and points it at 4318. |
| 3 | A third party may declare `otlp-sink` (class `elevated`, because a sink has no network). The query contract stays first-party. |
| 4 | Which machines a sink serves is the plugin's machine scope (P1), not a per-machine list. A third-party package needs `machines` when it turns on (a sink counts as a plugin that serves machines); the built-in plugins serve all machines until they get the same field (O2). |
| 6 | Reads after the machines stop: the plugin starts on demand for a read and stops after 5 idle minutes (`reads_while_stopped`, O2). The cold start is to be measured before promising "no wait". |
| 7 | The records that are not lines (`gap`, `dropped`, `restored`, `started`) go to the primary store only, in the first version (O3). |
| 8a | The Activity log goes to the sinks too, by environment; the operations' output as raw text (O4). |
| 9 | Journal and OTLP duplicates: keep both, marked by `Wei-Log-Source` (O3). |
| 10 | No pitot package from us while it is alpha; the contract is enough for a community package; a worked example in `plugin-authors.md`. |
| 11 | No person-facing proxy for a plugin's own page, until a plugin needs one and the web-ui-security design has an answer for a second origin. |
| 12 | arm64: build the native files once on a bigger machine and keep fat LTO, a CI job (O2). Without it an arm64 host has no log store. |
| 13 | No new switch: `logs` for the journal, `telemetry` for applications; the dialogs offer the other one. |
| 14 | No primary store means no journal reading in the first version: a pitot-only environment waits for a second delivery mode. |

## O1 as built (2026-12-31)

What O1 of "9. Phases" is, adapted to the owner's decisions (the daemon parses no guest bytes; the parser is the sink). Not built: the journal
and console logs to sinks (O3, O4), the IMBH plugin (O2), gRPC (O5), the Logs and Telemetry tabs reading a plugin, the web card for the counters.

**The contract (`internal/plugin/manifest/sink.go`).**

- A manifest field `otlp_sink: {logs, traces, metrics, headers}`: each of the three names an endpoint of the manifest (a plugin may take only some
  signals). The endpoint must be `http`, method `POST` only, the exact path `/v1/logs`, `/v1/traces` or `/v1/metrics`, callers exactly `[daemon]`
  (a person or a machine can't hand a sink a delivery in the daemon's name; no MCP), one endpoint for one signal. `headers` are at most 4 fixed
  headers the daemon adds to every delivery (a token some backends insist on); names are plain tokens, not `Wei-*`, hop-by-hop, `Content-*`,
  `Host`, `Cookie` or the like; values 1 to 256 printable ASCII. They are not secret: only the daemon reaches the port.
- The permission is `otlp-sink:logs+traces+metrics` (the signals it takes), words "Receives the logs, traces and metrics of the machines it
  serves (what applications write, which can hold secrets) ...". Class `standard` for a first-party plugin, `elevated` for one from a package.
  `permitted()` refuses a daemon call to a sink endpoint with 403 until a person accepted that permission.
- Each delivery is a `POST /v1/logs|traces|metrics` with `Content-Type: application/x-protobuf` or `application/json`, the body exactly as an
  application sent it (or several protobuf bodies joined, below), and the headers the daemon sets from the connection and never from the guest:
  `Wei-Caller: daemon`, `Wei-Environment`, `Wei-Machine`, `Wei-Log-Source` (`otlp` now; `journal` and `console` later), plus the manifest's
  fixed headers. Guest `Wei-*`, `Authorization` and `Cookie` are stripped, as for every call. The sink **must** stamp the three on what it stores,
  drop or rename every `wei.*` attribute of the guest, and refuse what does not decode (400, which the router does not retry). The answer's status
  is the router's only input: 2xx taken; 429, 502, 503, 504 and a plugin that is down are retried (`Retry-After` honoured, in seconds); 400, 415
  and 422 on a joined delivery re-deliver its requests one by one; anything else is a failure for good.

**The router (`internal/otlprouter`).** A leaf package; the plugin service implements its two interfaces (`Sinks`: which plugins take which
signals for a machine, with the endpoint's request limit; `Deliverer`: one delivery through the dispatcher, so rate, size, permission and `plugin_down`
are the ones of every call). It imports no decoder, and a test fails if it ever does.

- Fan-out: every sink that is enabled, has a manifest with `otlp_sink`, has the permission accepted, is not in the state `error` and whose machine
  scope includes the machine. A sink is asked for a signal only if its manifest names that endpoint.
- Caps the daemon applies without reading: 4 MiB a request, 1.25 MiB/s (a burst of 10 MiB) and 125 requests/s (a burst of 250) for each machine
  (the agent's own are 1 MiB/s and 100/s, with room for its bursts). Over them the request is counted in `dropped.limited` and not passed on.
- A bounded queue for each sink (8 MiB and 256 requests) with one worker; when it is full the **oldest request of the machine that holds the most
  bytes** is dropped and counted for that (machine, sink, signal), so one noisy machine does not push out the others, and a slow sink never holds back
  another sink or the guest. A request waits at most 2 minutes (`expired`). Backoff 0.5 s up to 30 s, doubling, or the `Retry-After`.
- **Batching without decoding.** Protobuf joins by plain concatenation: the export requests have only the repeated field 1 (`resource_logs`,
  `resource_spans`, `resource_metrics`), and the concatenation of serialized messages is their merge, so the bodies of one machine and one signal are joined (at most
  1 MiB or the endpoint's limit, lingering 250 ms) with no parse. JSON requests are never joined (no safe way without parsing). If a joined
  delivery is refused with 400, 415 or 422 it is delivered again request by request, so one hostile request costs only itself; a hostile body can corrupt only
  the batch of its own machine, which the sink refuses as a whole. The counters count the requests an application made, not deliveries.
- Counters for each (machine, sink, signal): `sent`, `retries`, `failed`, `dropped`, `expired`, `bytes`, `queued`, `last_error`, `last_at`.
  They are `sinks` in the telemetry status, `observe telemetry` prints them, and the plugin's card has `sink` (all machines). Dropped data is never silent.

**The engine.** `incusengine` hands every frame the agent took to the router first, unread (`Submit`). A machine whose telemetry is on has a
destination if the daemon's own store keeps traces and metrics or a sink serves it; with none the state is `no_destination` (new in the contract), the
agent does not listen (the application's connection is refused), and no shell gets the `OTEL_*` variables. The telemetry manager no longer needs a log
store, so a daemon with `logs.store: off` still serves sinks. `taken.requests` and `taken.bytes` are counted from the frames; `logs`, `spans`
and `points` are the numbers of the daemon's own decoder, which is zero when only sinks take it (the sinks are the ones that read).

**The built-in store, interim.** While the store exists (until O2) the daemon still decodes with `otlpintake` for it, after the router has the
bytes. This is the **last parser of guest bytes in the daemon** (TODO.md); it goes with the store in O2. It was not routed through a sandboxed helper:
that costs a process and an interface for code that is deleted in the next phase.

**The test sink (`internal/plugin/testsink`).** A test-only plugin (build tag `egress_test`, like the probe; `scripts/check-release.sh` looks for
it in the shipped daemon). On every delivery it checks the contract (caller `daemon`, the identity headers present and `Wei-Log-Source` a known one,
the fixed header, no `Wei-Person`), stamps the identity, drops and counts the guest's `wei.*`, decodes protobuf and JSON itself and refuses what does
not decode with 400, and lists violations. `GET /v1/received` shows all of it; `PUT /v1/mode {status, count, retry_after}` makes the next
deliveries fail on purpose.

**Tests.** `internal/otlprouter` (fan-out, scope, queue-full drops counted, retries, hostile random bytes forwarded byte for byte, JSON never joined, a
joined delivery split, age-out, Close, no decoder imported); `internal/plugin` (a sink only when enabled, accepted and in scope; the whole
path through the dispatcher with the identity and the stamping; 429/503/down retried; the endpoints daemon-only); `internal/plugin/manifest`;
`internal/engine/incusengine` (no store, no sink: `no_destination` and nothing listens; a sink: delivered unread; store and sink both); the contracts of
`api` (`PluginOTLPSink`, `TelemetrySinkCounters`, `TelemetryStatus`); the CLI's description; and the e2e scenario `otlp_sink` on the fake target
(`fake_otlp_send` drops a request in a folder the fake engine polls).

**Found while building it.**

- The dispatcher checked neither the content type nor the body of any caller, so a sink gets whatever the daemon sets; and `Wei-Machine` was not set for
  a daemon caller before this (only for a machine's).
- The OTLP collector's Go packages (`go.opentelemetry.io/proto/otlp/collector/*`) need gRPC, which the module does not carry; the test sink decodes
  with `LogsData`, `TracesData` and `MetricsData`, which have the same wire layout as the export requests.
- The fake engine always has a store of its own (as `logs.store: memory`), so the fake daemon never shows `no_destination`; the engine's tests do.

**What O2 needs.** The IMBH plugin as a package inside `wei`, and in it `otlpintake`'s checks (series caps, time skew, attribute and name caps,
the `wei.*` handling) as the sink's parser; then delete the daemon's decoder, the store and `wei-logs`; `reads_while_stopped`, `forget` with
tombstones; the machine scope for built-in plugins; the query contract and the tabs reading it; the card and the Telemetry tab showing the
`sink` counters; native files for arm64.

### O2 plan (2026-12-31)

Written before the build, from what the code showed. Every line is **taken by default** (the owner's decisions above stand; nothing here needs an answer to go on), and where the build differs
the "O2 as built" note below says so.

**What the plugin is.** A first-party plugin named `logs` ("Logs and telemetry", IMBH inside). One container for each environment, its database on the plugin's volume `data`
(4 GiB quota; retention and size are settings, below). The plugin does three jobs through three kinds of endpoint, all for the caller `daemon` only:

| Endpoint | Contract | Who calls |
|---|---|---|
| `ingest-logs`, `ingest-traces`, `ingest-metrics` (`POST /v1/logs|traces|metrics`) | the `otlp_sink` of O1, unchanged | the router, with the identity in headers |
| `store` (`POST /v1/store`) | **the existing frame protocol of `internal/logstore/remote`, one request for one call**: the body is a `remote.Request` (`op`, `params`), the answer a `remote.Response`. Same operations (`append`, `checkpoint`, `query`, `delete_machine`, `machine_usage`, `usage`, `problems`, `tel_traces`, `tel_trace`, `tel_metrics`, `tel_metric`, `tel_usage`), same errors, same paging. Declared in the manifest as `otlp_query: {store, forget}` (first party only: a package that has the field is refused). | the daemon, for the Logs and Telemetry tabs, the CLI, the AI tools, and the journal's records |
| `forget` (`POST /v1/forget {machine}`), `health` | delete a machine's records; the plugin's health | the daemon |

*Why unary HTTP and not the stream of the first sketch.* A stream endpoint is a machine's (the relay carries a machine's bytes to a port; the daemon has no dialer to a plugin's stream), and it
would add a connection with its own reconnect rules. A unary call goes through the dispatcher, so rate, size, permission and `plugin_down` are the ones of every call, a call to a stopped plugin has
one place to start it (below), and the socket's client, its reconnect and its hello disappear. The protocol's frames are the cost only in a JSON wrapper. The limits: `max_request` and `max_response`
16 MiB (`remote.MaxFrame`; a page is cut at 8 MiB as before), `rate` 6,000 a minute, `concurrent` 32.

**How the native program gets into the image.** Like Gossip, the image is a *box* made from the built-in catalogue (new entry `logs-image`: Debian 13, the account `wei-plugin`, the units that wait for
a network switched off; no program of ours in it, no database) and the daemon **pushes the plugin's program into the container at every start**. Gossip's program is the daemon's own embedded static
file; this plugin's is `wei-logd`, a glibc program (Debian 13 has glibc 2.41, so the host's libc stops mattering). It is not embedded in `weid` (82 MB): the **`wei` package installs it as
`/usr/libexec/wei/wei-logd`** (root-owned, like `wei-tailscale` and `wei-isolate`) and the plugin's `Program()` reads that file (next to the daemon's own executable for a build in the tree). The
hash of the manifest covers the program's digest, as for Gossip, so a new program is a new manifest a person accepts. A host that has no such file (arm64 until the native files exist, a package built
without it) has the plugin in the state `error` with the reason "this install has no store program for this architecture"; nothing else changes. The container's self-test (`--selftest`) is the
program's own, as the others'.

**The program is the plugin.** `logd/main.go` stops being a socket server: it serves the plugin's HTTP on `WEI_PLUGIN_LISTEN` (loopback), as `wei-plugin` does, with the same preparations
(loopback up, drop to the account `wei-plugin`, `WEI_PLUGIN_DATA`, `WEI_SETTING_*`). Its handler is a package of the main module (`internal/plugin/logsplugin`) that takes any `logstore.Store`: IMBH
in the program, the memory store when the fake daemon runs the plugin's code in its own process (as it does Gossip's), so the whole path is tested on the fake without IMBH.

**The checks move into the plugin.** The sink handler takes the daemon's deliveries and runs what `otlpintake` ran in the daemon, per (environment, machine) taken from the **headers** (names
checked again: the daemon is trusted, a bug is not): size and rate, series cap, time skew, attribute/name/event caps, every guest `wei.*` dropped (and counted) and `wei.environment`,
`wei.machine` stamped from `Wei-Environment` and `Wei-Machine`; logs become records (`source: otlp`) appended to the store, traces and metrics rebuilt and ingested. A body that does not decode is
400. `internal/otlpintake` is not deleted (the plugin and the fake daemon's own model use it), but **the daemon's real engine no longer imports it**: a test fails if `weid` has it among its
dependencies. `logintake`'s text checks (labels, caps, control characters) apply in the plugin too: its `append` handler re-checks each record it is given before the store sees it, so a bug in
the daemon's journal conversion can't put an uncut line in the store. **The journal** is not converted to OTLP yet (O3): the agent's journal stream is still read by the daemon (`logintake`
makes the records, as before) and the daemon calls the plugin's `append` with the records and the checkpoint in one call, acks the agent after, as today. That path is the daemon parsing the
*agent's* framed stream, which the owner's rule allows; its move to the guest is O3.

**The daemon's side.** `logs.store: plugin` (the default; empty means it; `memory` for tests, `off`) builds a routing store, `internal/logstore/pluginstore`, which implements `Store`,
`Telemetry`, `Describer` and a new `Forgetter` and picks the plugin of `Key.Env`: the enabled plugin of the environment whose manifest has `otlp_query` (the primary store; there is one first
party). It carries every call as a `store` request through the plugin service (`Service.StoreCall`). With no such plugin on, the call fails with `logstore.NoStoreError`, which is an
`ErrUnavailable` with words: "no log store is turned on for this environment: turn on the IMBH plugin (`wei plugin enable logs`, or the Plugins tab)". The API says
`503 log_store_unavailable` with that text, the Logs tab shows it with a button that turns the plugin on, and the machine's log status says `failing` with it (the journal waits where it is, as
for any store that is down). `memory` stays for the fake daemon and tests; `auto`, `remote`, `logs.socket` and the host service (`internal/logstore/remote`'s client, `Auto`, the socket server,
`wei-logs`) are removed.

**`reads_while_stopped`.** A manifest field only a plugin with `otlp_query` may set (a package that sets it is refused). A plugin runs while a machine of the environment runs; with the field, a
**person's or a tool's read** (`StoreCall` from a request that is not the journal's follower) on a stopped plugin extends the plugin's want for **5 minutes** (`wakeUntil`, renewed by each call),
starts the container and waits for the plugin to answer for at most 20 s; if it is not up by then the call fails with 503 and the text "the log store is starting", and the page asks again (the
web UI polls). The idle stop is the existing one, after the wake ends. The follower's `append` and `checkpoint` do **not** wake it: a stopped plugin means no machine runs, so there is nothing to
write; and a read never keeps a plugin up beyond the 5 minutes of the last read. The cold start is **to be measured**: IMBH alone restarts in about 0.25 s; the container's start and the
program's push (82 MB) are not measured here and may make the first read take seconds.

**`forget` and the tombstones.** A destroyed machine, and `observe logs --delete`, forget the machine's records in the plugin. The daemon never waits for a sleeping plugin: `Forget(env, machine)`
writes a **tombstone** in the plugin service's own state file (per environment, plugin, machine, time) and returns; the reconcile loop wakes the plugin (as a read does) and calls `POST
/v1/forget`; the tombstone is removed when it answers 2xx. A restart of the daemon keeps them (the file). Tombstones of a plugin that is turned off with its data, or of an environment that is
removed, are dropped with it (the volume goes). The person's `observe logs --delete` calls `delete_machine` directly and says how many records went; it falls back to a tombstone only when the plugin
is not reachable, and says "will be deleted when the log store starts". Not done in O2: naming the sinks that can't forget in the destroy dialog (a third party's sink with no `forget` endpoint),
because no third-party sink exists.

**Retention as plugin settings.** Typed settings of the plugin (`retention_hours` 1 to 8760, default 168; `max_mib` 16 to 1048576, default 512), shown on its card, given to the program as
`WEI_SETTING_RETENTION_HOURS` and `WEI_SETTING_MAX_MIB`; a change restarts the plugin's program (the existing rule for settings). `logs.retention_hours` and `logs.max_mib` of the daemon's
configuration stay for `memory` only. The budget is for each environment, not for the host: n environments can each hold 512 MiB (said in `docs/logs.md`).

**Machine scope for built-in plugins.** The plugin has a machine scope like a third party's (P1): `machines: all` by default; the sink and the query path both honour it (a machine out of scope
has its OTLP not delivered, and its journal's `append` refused with a clear 403). The field is the one the third-party manifest has; built-ins now carry it too.

**Tests and scenarios.** Unit: the handler over the memory store (sink path, headers, `wei.*`, the caps, `store` ops, `forget`); the routing store against `storetest.Run` through a loopback
transport; the manifest checks (`otlp_query`, `reads_while_stopped`, first-party only); the service's wake and tombstones (stub engine); a test that `weid` does not depend on `otlpintake`. Fake
target: a scenario `logs_plugin` turns the plugin on in an environment with `logs.store: plugin`, sends OTLP and journal lines, reads them through the same API the tabs use, stops the
machine and reads again (the wake), and destroys the machine (the tombstone). Podman: the existing `logs_remote*` scenarios become `logs_plugin_real*` and run the real program in the real
box; they need the `wei` package with `wei-logd` and the box built from the catalogue, so they are marked for the next podman run.

**The package.** `wei` carries `wei-logd` and the notices of IMBH; `wei-logs` (its deb, units, `logd.env`, the socket) is deleted from the Makefile, the packaging, the WSL image and the CI.

### O2 as built (2026-12-31)

The build follows the plan above, with these differences and facts.

- **The plugin is named `imbh`, not `logs`.** `logs` is a relay name the guest agent uses itself, and the manifest validator refuses it.
  `api.LogsPlugin = "imbh"`; its settings are `retention-hours` and `max-mib` (hyphens are the settings' rule; the program reads them as
  `WEI_SETTING_RETENTION_HOURS` and `WEI_SETTING_MAX_MIB`). They are typed settings of a first-party plugin, so the settings call
  (`PUT .../plugins/imbh/settings`) now works for a built-in that declares them; for the others it is refused as before.
- **The store protocol is unary HTTP.** `POST /v1/store` carries one `remote.Request` and gets one `remote.Response` (JSON, 16 MiB
  limits); `POST /v1/forget` and `GET /v1/health` are beside it. No socket, no stream: the daemon's existing plugin dispatcher carries it
  (`otlp_query` in the manifest names the endpoints, `reads_while_stopped` lets a read wake a stopped plugin).
- **Wake and forget.** A plugin runs while a machine of the environment runs and for the grace after. A read of a stopped store wakes it
  (5 minutes, the call waits up to 20 s), and extends the wake only inside a period that a read began: a plugin that runs because a machine
  runs is not held up by reads. Appends, status and checkpoints never wake it. Deleting a machine's logs while the store sleeps is a
  tombstone in `plugins.json` (`Forgets`), sent when the plugin next runs.
- **Where the checks live.** `internal/logstore/logsrv` is a leaf package (the HTTP handler, `otlpintake` per machine, and the re-check of
  journal records by `logintake.Recheck`), so the program `logd/` links only it and `imagecheck`. The journal path still sends
  daemon-parsed records and keeps working through the store's `append`, re-checked by the plugin; O3 (the guest parses the journal) is not done.
- **The real engine has no decoder.** `incusengine` imports neither `otlpintake` nor the OTLP protos (a test, `deps_test.go`, fails if it
  does); `weid` still links `otlpintake` through the fake engine and `logsrv`, which is not the real engine's path. The daemon counts frames
  only; the sink's counters count the items and the failures.
- **Retired.** The host store service and `logs.store: auto|remote`, `logs.socket`, `internal/logstore/remote`'s socket client and the
  `wei-logs` package (its files under `packaging/logd/` and the `logs_remote` scenarios were deleted the same day, with the owner's yes). `logs.store` is `plugin` (default), `off` or `memory`.
  The program ships in the package `wei` as `/usr/libexec/wei/wei-logd` (amd64 only: the native files exist for amd64 only).
- **Left.** A podman scenario for the disk-full case (the plugin's volume has a quota, which the `dir` pool of the test environment does
  not enforce) and a run of `logs_plugin*` and `otlp_basic` on a real Incus; the old `logs_remote*` scenario files are superseded.

### Resources: memory, CPU and buffers of the store's container (2027-01-01)

**Why.** The plugin's container had 768 MiB and 2 CPUs, which were the limits of the old host-wide `wei-logs` unit (`MemoryHigh=768M`, `MemoryMax=1G`, `--memory-mb=256`),
sized for one store that served every environment of the host. Now there is one store for each environment, and the owner found 768 MiB / 2 CPUs too demanding for that.
**The owner's figure (2027-01-01): "256 MB and 1 CPU is just enough."** It is the default, and the measurements below confirm it holds in the heaviest case tried.

**How the limits are applied** (read, not changed): `limits.memory` is a hard cap (the cgroup's `memory.max`, no swap), not a reservation; `limits.cpu` is the number of CPUs
(pinned where the cgroup has a `cpuset`; on the podman target it has none, so the CPU runs below used `limits.cpu.allowance=100ms/100ms`, which is one CPU of time). The
web card and `wei plugin enable` show the manifest's `memory_mib` and `cpus` as "requires".

**Measured** on the podman target (real Incus 7.7, container `limits.memory` set through the setting `memory-mib`), five machines in one environment, each at the agent's caps
for 60 s after a store of 240 s at the caps had been built (journal about 400 records a second, and each second 1,000 OTLP log records, 800 spans and 60 points, about
0.6 MiB/s of the 1 MiB/s cap): the container's cgroup, sampled every second from inside it. "Anon" is the memory the kernel cannot take back (the thing an OOM kill is
about); the rest of `memory.current` is page cache, mostly the 82 MB program file, which is reclaimed first. Reads: a search that matches nothing (every page, both orders),
the frequent term, traces (the `ORDER BY` over spans), one trace, metrics and a range; "reads+ingest" is the same with the load running.

| Container / buffers (`--memory-mb`) | Anon at rest | Anon peak, ingest | Anon peak, reads | Anon peak, reads+ingest | CPU in ingest (avg / busiest 5 s) | Hit the limit (`memory.events max`) | OOM kills |
|---|---|---|---|---|---|---|---|
| 768 / 256 (today) | 44 MiB | 153 | 166 | 168 | 0.73 / 1.27 cores | 0 | 0 |
| 256 / 256 | 43 | 160 | 168 | 177 | 1.5 / 1.86 | 8,796 | 0 |
| 256 / 128 | 42 | 123 | 138 | 146 | 1.0 / 1.31 | 549 | 0 |
| **256 / 64 (chosen)** | 42 | 116 | 134 | **143** | 0.99 / 1.28 | 1,399 | 0 |
| 256 / 32 | 42 | 107 | 123 | 124 | 1.05 / 1.28 | 2,539 | 0 |
| 160 / 256 (too small on purpose) | 42 | 151 | 142 | 151 | up to 3.2 / 8.5 (thrashing) | 812,681 | 3 |
| 128 / 32 | 90 (after a restart) | 119 | 103 | 116 | up to 2.8 / 8.2 (thrashing) | 372,641 | 2 (3 OOM events) |

At rest the program's resident set is 22 MiB (the 19 MB of IMBH 0.10 plus the Go runtime; 50 MiB right after the container's first start, while the binary's pages are read in).
The five stores on disk grew to 250 MiB over the runs (130 MiB after the first).

CPU, one CPU (`limits.cpu.allowance`), five machines, store already built: a typical load (10 % of the caps: about 40 journal records and 180 OTLP records a second each) takes
**0.17 cores** (busiest 5 s: 0.21); 30 % of the caps takes 0.28 to 0.31; the caps themselves take 0.84 to 0.99 (the one CPU is used up) and still keep up (a line written at the
end is readable 2.4 to 3.1 s later, no delivery failed, at most 8 retries). A burst at the caps leaves the program busy on compaction for tens of seconds afterwards (a line
written right after a burst was readable after 22 to 51 s at one CPU), which is a delay, not a loss.

**Decisions, taken by default (2027-01-01) unless marked.**

- **Memory 256 MiB, 1 CPU: the owner's figures.** In the heaviest case measured (five machines at the caps, every kind of read, at the same time) the program held 143 MiB
  it could not give back, so 113 MiB (44 %) is left before the kernel would stop it. It breaks between 160 and 256 MiB: at 160 and at 128 the kernel killed the program (3 and 2
  to 3 times in the run) and the container thrashed (3 CPUs of reclaim work and restarts, reads answered `503` while the daemon started the program again). 256 is not generous, so
  the setting below exists for the environments that need more. **Not enough for:** more than about five machines logging at the agent's caps for long, which is
  not what a development environment does (a 10 % load costs 0.17 cores and 85 to 110 MiB of anon in all). That is what `memory-mib` is for.
- **Buffers are a quarter of the container's memory, read by the program from its cgroup** (`logsrv.BufferMiB`: 256 MiB gives 64, 512 gives 128, 4096 gives 1024; `--memory-mb` overrides it
  for a person who runs the program by hand), so that the two cannot disagree: before, the buffer (256) was fixed in the program's flag and the container's memory was a separate
  number in the manifest. The measurements show why a quarter: the buffer is not what dominates (anon 143 MiB at 64, 146 at 128, 124 at 32); 256 MiB of buffers in a 256 MiB
  container never got an OOM kill but leaned on the limit 8,796 times and used half a CPU more; 32 saved 19 MiB of anon and nothing else. `--max-open` follows the buffers
  (`logsrv.MaxOpenFor`: buffers / 8 MiB, between 4 and 16), because IMBH gives each open database at least 8 MiB: at 64 MiB the program keeps 8 machines' databases open (the
  least recently used is closed, sealing its buffer, when a ninth is used).
- **CPU 1** (the owner's figure; no measurement asks for more). The caps of five machines at once use it up and the store keeps up; a typical load needs a sixth of it.
- **A setting `memory-mib`** (int, 128 to 4096, default 256) on the plugin's card and in `wei plugin settings imbh --set memory-mib=512`. The manifest says
  `memory_setting: memory-mib` (first-party only; the field is checked to name an int setting whose default is `memory_mib`, so what the review says the plugin requires is
  what it gets); the service gives the engine `Manifest.MemoryFor(settings)`; `PluginEnsure` updates `limits.memory` of the container that is there (Incus applies it to a
  running container at once), and the settings change that restarts the program makes it read the new limit and size its buffers. Below 256 it is for one or two machines only (128
  was killed by the heaviest load here). Nothing else of the container is a setting: the CPU stays 1 (**to take later if a measurement asks**).
- **When the cap is reached** (the runs at 160 and 128 MiB): the kernel stops the program, the daemon sees "the plugin's process ended" and starts it again within seconds
  (the plugin's health says failing, then ok); reads in that time are `503`; the journal waits where it is (the agent's checkpoint), so lines are delayed, not lost.
  ZDRAIN
- **Not measured:** an environment with more than five machines or a store of many gigabytes; CPU on a host where `limits.cpu` pins a core (the podman target cannot, so the
  allowance stood for it); memory with `max-mib` at its upper bound; arm64 (there is no program).

## Sources

Code and documents read on 2026-12-31: `internal/agent/otlp/receiver.go`, `internal/agent/api/otlp.go`, `internal/agent/host/otlp.go`,
`internal/otlpintake/`, `internal/engine/incusengine/telemetry.go` and `logs.go`, `internal/logintake/`, `internal/logstore/` and `remote/`,
`logd/`, `packaging/logd/`, `Makefile` (log store package), `internal/plugin/certs/certs.go`, `docs/plugins.md`, `docs/plugin-authors.md`,
`docs/telemetry.md`, `docs/logs.md`, [plugins.md](plugins.md), [third-party-plugins.md](third-party-plugins.md), [observability.md](observability.md),
TODO.md. Pitot: its public README, fetched once.
