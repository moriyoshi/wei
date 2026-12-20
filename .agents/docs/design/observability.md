# Observability: what machines use, log, and report

> **Status: step 1's daemon side is built (sampler, API, client, tests); the charts in the page are not.
> Steps 2 to 4 are a plan.**
> Modelled on Cornus, which does this for containers of applications. Its guide and
> the documentation of IMBH were read on 2026-12-17 (links at the end). Statements
> marked *to check* are not proven.

## What it is for

After the fact, and without preparing anything: how busy was the machine, what did it
log, and which request was slow. For people in the web UI and on the command line, and
for AI clients that look for the cause of a fault.

It is about the user's machines. The daemon's own log stays what it is.

## What we take from Cornus, and what differs

| Cornus | Here |
|---|---|
| Samples CPU, memory, network, disk per replica | The same per machine, from Incus, with nothing in the guest |
| Records stdout and stderr of a container | A machine has no such stream: our agent reads the systemd journal, the event log on Windows |
| A collector beside the workload, wired by `OTEL_*` variables | Our agent takes OTLP on the machine's loopback and sends it over the connection it has |
| The store (IMBH) is linked into the server with cgo | Linked without cgo through bao (step 2) |
| "Not observable" is not zero | The same rule, everywhere |
| PromQL, search, SQL, Grafana's APIs | The same, from the same store |

And we know what was done to a machine (`up`, provisioning, snapshots, reload, stops).
These operations are marked on every chart.

## Step 1: charts of a machine's resources

CPU, memory, disk and network on the machine's page, with operations marked, for the
last hour and the last 24 hours. No store and no new program.

- **Source.** One request to Incus for all machines at a time, not one per machine, and
  never through the guest. Candidates are `GET /1.0/metrics` and the instances' state;
  *to check*: cost with 1, 20 and 100 machines, what each has for containers and for
  VMs, and whether a VM without the Incus agent has memory and disk figures.
- **Cost is a requirement.** Too many requests to Incus have taken a whole processor
  once (JOURNAL, the event-stream flood). Budget: below 1 % of one processor for
  incusd and the daemon together with 20 running machines. One sample every 15
  seconds; none while no machine runs; if Incus answers slowly or not at all, the
  interval grows and nothing queues up. Measured in an `idle_*` scenario.
- **Only our machines.** Other Incus instances on the host are not shown or kept.
- **Kept in memory**, with a fixed size: 15-second values for an hour and one-minute
  values (mean and highest) for 24 hours. They are lost when the daemon restarts; the
  chart then starts anew and says so. Step 2 makes them last.
- **Gaps stay gaps.** A stopped machine, a missed sample or a daemon restart is a break
  in the line, not a zero and not a straight line across it. A counter that starts
  again (a restarted machine) is not a negative rate. A value that Incus doesn't give
  has no chart, with the reason in words.
- **Units.** CPU as processors used, against the machine's limit if it has one (a
  machine with 4 processors can show 4.0); memory without cache that can be given back,
  against its limit; disk as space used and as bytes per second; network in and out.
- **API.** `GET /environments/{env}/machines/{machine}/metrics?since=&step=`, and the
  latest values for a list of machines in one answer. Names follow OpenTelemetry's
  conventions, as in Cornus, so that step 2 stores the same series.

### Step 1, as built (2026-12-17)

What was measured on a real Incus 7.7 (podman environment, 16 processors, directory pool)
decided the design. `GET /1.0/metrics?project=...` is the source; the instance state is
not (it costs 5 to 10 times more and has fewer figures).

| Per request, incusd's CPU time | 1 running | 20 running | 100 running |
|---|---|---|---|
| `/1.0/metrics` | 17 ms | 70 ms | 310 ms (352 KB) |
| instances with `recursion=2` (what the daemon's own resync reads) | 89 ms | 133 ms | 651 ms |
| `recursion=1` | 10 ms | 13 ms | 36 ms |

That is about 7 ms and 3 ms for each running container. Every 15 seconds it is 0.1% of a
processor for 1 machine, 0.5% for 20 and 2.1% for 100. So the interval is the larger of
15 seconds and 0.6 seconds for each running machine (100 machines: a minute), and doubles
(up to 5 minutes) when Incus fails or answers in over 3 seconds.

- **What Incus keeps.** The answer is cached for 8 seconds for each project: a second
  request within it returns the same `incus_time_seconds`. A sample taken from such a copy
  is stored at the time the copy was made. `?project=` restricts it; without it, the
  instances of all projects come back, so the daemon always names its own project.
- **Rights.** The Unix socket gives the metrics to root, which is what the daemon is. A
  restricted client certificate over HTTPS was not tried; a 403 pauses the sampler with the
  reason and tries again after 5 minutes.
- **Containers.** CPU time (user, system), memory (limit or host's total, available, cache),
  network by interface (the loopback is left out), processes, boot time. Disk traffic
  needs the cgroup's `io` controller and the CPU count its `cpuset`: the podman
  environment has neither, and the series are then missing with that reason. File system
  figures are not given when the pool is a directory (it is the host's file system), also with
  a reason.
- **Virtual machines** (from the source of Incus 7.7; VMs cannot run in the test environment).
  With Incus's agent running in the guest: everything, as for a computer (CPU by mode,
  memory with cache, disk, file systems, network). Without it (or with
  `security.agent.metrics=false`), Incus falls back to what QEMU knows: memory is what the
  QEMU process holds (everything the guest has touched, cache included), disk is the
  block devices', network the host side of the interface, and the processor time is only the
  hypervisor's own, which says nothing about the guest. The sampler therefore marks such a
  VM as read from the host, leaves out its CPU (reason given) and puts a note on its memory;
  a change between the two sources is a break in the lines, never a rate across it.
- **Windows.** Incus's agent in a Windows guest stops answering after about 20 connections
  (JOURNAL 2026-12-17), and every metrics request with agent metrics on makes Incus connect
  to it. New Windows machines are made with `security.agent.metrics=false` (so Incus reads
  them from the host: memory, disk and network, no CPU). While a running Windows machine
  has it on (made by an older version, or by hand), the sampler pauses and says why. A machine
  of ours that has no value of its own for the key gets `false` the next time the daemon starts
  it (a default in `machine.Merge`, never while it runs, never over a value on the instance);
  a `true` that a person set is respected, and the sampler then stays paused.
- **What a guest can make up.** The figures of a container are read by Incus from its cgroup
  and from files in its namespaces (root in the container can create interfaces and mounts and
  name them), those of a virtual machine come from a process in the guest. What the daemon does:
  - *Labels.* Incus 7.7 escapes `\`, `"` and the newline in a label's value
    (`metrics.go`, `labelValueEscaper`) and puts `name`, `project` and `type` on every sample
    after the sample's own labels, so a device or mount named to look like labels or lines can't
    end its line or take another machine's name. The parser is built on that and also refuses
    a label named twice. Other control characters pass Incus raw: names of devices and mounts
    are made printable (`incus.Printable`: controls, invalid bytes and bidirectional overrides
    become `?`, at most 64 characters) before anything keeps them, and no series, reason or log
    line carries one.
  - *Devices.* At most 256 disks, file systems and interfaces of an instance are read, each
    kind found through a map (the time is linear in the size of the text). A total of only some of
    them would be wrong, so an instance with more has no figure of that kind, and the reason
    says how many were left out. A series that comes twice (a duplicated device) does the same.
  - *Numbers.* A value that is negative, NaN, infinite or over 2^60 is refused with a reason for
    its group (processor, memory, disk, file system, network), and the store also drops what is
    over 2^60, and a rate that is not finite. A test pins that every answer is valid
    JSON whatever the readings say (`MetricValue` gives `null` for a gap).
  - *Size.* A read is bounded at 8 MiB (100 containers are 352 KB: about 3.5 KB each; 8 MiB
    is about 2000 containers); more is an error and the sampler backs off like for any error.
    Incus gives no way to ask for one instance, only for a project, so one guest that makes
    megabytes of devices **can stop the charts of every machine in the project** until it
    stops (the interval grows to 5 minutes between tries). Incus's own agent bound for a
    virtual machine is 16 MiB. It is the one weakness left: the other limits keep the
    harm to the machine that causes it.
- **Names and units** follow OpenTelemetry (`system.cpu.usage` in processors,
  `system.memory.usage` and `system.memory.cached` in bytes, `system.disk.io` and
  `system.network.io` in bytes per second with `direction`, `system.filesystem.usage`,
  `system.*.limit`). Rates are worked out by the daemon from counters, using a clock that
  does not stop when the host sleeps. A counter that falls, a changed boot time or source,
  a gap over 10 minutes and a clock that jumped by over 5 seconds are each a break.
- **Memory**: for a machine, 256 slots of 15 seconds, 1440 slots of a minute (mean and
  highest), about 170 KiB; at most 256 machines (43 MiB) (the least recently sampled is dropped); the
  figures of a machine that no longer exists are dropped at the next sample.
- **Budget as measured** (20 running containers, nothing else going on): the sampler adds about 0.45% of a processor (incusd);
  the daemon's share is below the noise. The budget "below 1% together" is therefore about what the sampler adds: incusd
  alone idles at 1.6% with 20 containers, and the daemon did at 17% until the guest agent's hash stopped being made for
  every machine view (JOURNAL 2026-12-17).
- **Settings**: `metrics.disabled` and `metrics.interval_seconds` in `config.yaml`.

## Step 2: the store, and logs

The store is [IMBH](https://github.com/moriyoshi/imbh) through imbh-go and sable, linked
with [bao](https://github.com/moriyoshi/bao): bao translates the Rust library into
`.syso` files once, when we release it, and from then on stock Go builds and links it
with `CGO_ENABLED=0`. Nobody who builds our product needs Rust or a C compiler, and
nothing is unpacked or loaded at run time.

What that does not solve, from the documentation of bao and sable:

- **The result is not static.** On Linux the translated code expects glibc and imports it
  dynamically (static musl is not supported). Today the daemon is one static file. For
  the `.deb` and the WSL image that is no loss, but the oldest glibc has to be chosen
  and stated.
- **Versions of Go.** bao is checked with Go 1.26.11, sable with 1.26.4, where any
  upgrade of Go is a new audit of the ABI. We build with 1.27.5.
- **imbh-go and sable call through cgo today**, and sable has functions that Rust calls in
  Go. Their bindings have to be made for bao. bao's journal has sable running this way on
  macOS, as part of another library; IMBH, and this on Linux, are not mentioned there.

**Not in the guest agent.** The agent stays free of libc, since it runs in guests of any
distribution. IMBH and everything linked through bao stay on the host; the agent's part
(reading the journal, taking OTLP, sending both on) is plain Go. A test refuses an agent
with native code in it.

**One process or two?** No longer a question of the build, so it is one of safety: a fault
in native code ends the process it is in, and a large query takes memory there. The
daemon must not stop for either. So the plan is a process of its own, from the same
package, with its own systemd limits, that the daemon talks to over a Unix socket.
Whether it is a second program, or the daemon's own file started in another role, is
decided by the trial: the second is one file to ship, but then the daemon needs glibc.

- **Logs from the journal**, followed by our agent from a remembered position, so that
  a restart neither loses nor doubles entries. **Off until enabled for a machine or in
  the Vagrantfile**: logs contain secrets more often than anyone expects.
- Kept for 7 days and at most 512 MiB by default, with a share for each machine, so
  that a noisy one can't push out the others. Destroying a machine deletes its records,
  and the confirmation (the CLI's and the page's) says how many go with it. There is no
  `keep_logs`: a record kept for a machine that is gone is a secret kept for nothing.
- `wei observe logs|status` (metrics are in the page), and a search page in the web UI.
- *To check, in a trial:* IMBH through bao on amd64 and arm64 with Go 1.27; size, start time
  and memory at rest; the oldest glibc; a panic in Rust; behaviour on a full disk and after a
  power loss; licence texts of all crates.

### Step 2, logs as built (2026-12-17)

Everything below is behind `logstore.Store` (append with the position, query by
machine, time, text, severity and unit, delete a machine, usage, close). The only
implementation in the tree is the memory one, for tests and `logs: {store: memory}`; the
real store (IMBH) is the first-party plugin `imbh` (shipped in the package `wei`), reached
through `internal/logstore/pluginstore` (`logs.store: plugin`, the default; the package `wei-logs`
and its socket were retired in O2, see `observability-plugins.md` and `.agents/docs/packaging.md`).

**The setting.** `MachineSpec.logs` is `*bool`: absent means the Vagrantfile did not say.
A person's choice (`PUT .../logs/settings`, `observe logs --on|--off`, the page's switch) is kept in the
daemon's state beside the stored spec (`StoredSpec.Choices`), not in it: a new `PUT` of the
spec does not undo it, and it does not change the spec's time. The effective value is the
person's, else the spec's, else off, and `LogStatus.source` says which (`person`, `project`,
`default`). An explicit `logs: true|false` in the Vagrantfile applies at each `up` and
clears the person's choice; a Vagrantfile that says nothing never switches off what a
person switched on. `enabled: null` forgets the choice. Destroy clears the choice and
deletes the records.

**The agent.** One `journalctl -o export --follow` child per logs-enabled machine, in a fixed environment
(a fixed PATH, `LC_ALL=C`, no pager, nothing of the user's), ended with the agent
(`Pdeathsig`; the pipe closing) and never left over an upgrade. The export format puts the size
before binary fields, so an entry of any size is skipped without being read into memory;
the first 16 KiB of its message are kept with `truncated`. Reading the journal files in
Go would need lz4, zstd, xz and the file format in an agent that is kept small and free of libc.
The agent keeps no state and no queue: the journal is the buffer, and the position is the host's.

**The stream.** Mux target `logs` (capability `logs/1`), NDJSON of at most 1 MiB a line. The host sends
`LogsOpen` (the position it holds), then `LogsAck{cumulative bytes}`; the agent may have at
most the window (2 MiB; up to 16 MiB) unacknowledged. The agent sends `hello`, `state`,
`entry`, `gap`, `drop` and `pos`. The host stores the records and the position in one
`Append`, then acknowledges, so a restart of the daemon, of the agent or of the machine
neither loses nor repeats an entry (entries with a sequence number not above the position's are
dropped; a jump in the sequence is a `gap` with the count).

**A position that is gone** is classified from the journal's own tail: *resume* (it is there),
*behind* (the tail is older than the position: a restored snapshot; record `restored`) or
*gone* (vacuumed: record `gap`). Then the CURRENT boot is read from its beginning, and if it has no
entries, from the oldest there is; times only size the gap. What `journalctl --after-cursor` does
with a cursor that is not there is pinned in a test against the real journalctl
(`TestWhatJournalctlDoesWithACursorThatIsGone`) and, on other distributions, in the
`logs_cursor_*` scenarios.

**Limits** (agent, then the host again with 1.25 times the slack, since a guest is not trusted): 500
records a second with a burst of 2000; 2 MiB a second with a burst of 8 MiB; message 64 KiB; 16
extra fields of at most 1 KiB, at most 256 looked at; unit and identifier 256; time skew
one minute (a time far in the future, or far in the past on a live stream, sets
`time_skewed`: records are ordered by arrival). Everything dropped or cut is counted
(`LogStatus.dropped`, since the daemon began following; `dropped` records in the log). The
machine name on a record comes from the daemon, and `control` is counted again by the host.

**Text.** A record keeps the text as it was and counts the control characters and bidi
overrides in it (`control`). Everything that shows one to a person (the CLI, the page) goes
through `logtext.Visible`: marks instead of the characters, never raw; `--json` escapes them too. Unit,
identifier and field values are made plain (control becomes `?`).

**Cost.** Off: nothing, not even a process. On: one `journalctl` that sleeps, and one stream.
The `idle_logs` scenario measures 20 machines the way `idle_metrics_sampler` does.

**Known limits.** An instance deleted outside our flow leaves its records until retention. The
counters in the status are in memory since the follower started. A machine with Windows says
`unsupported`. MCP tools get no logs until step 3 (with a permission of their own).

## Step 3: what applications send, and AI clients

- The agent takes OTLP over HTTP on `127.0.0.1:4318` in the machine, when enabled. Login
  shells and services can get the `OTEL_*` variables; what a user set is never replaced.
- Traces as a list and as a waterfall, linked to the log lines of the same request.
- MCP tools to search logs, traces and metrics, with a permission of their own
  (`--allow observe`), since a token for terminals need not read the logs of a week. What a
  machine wrote is marked as data for the model: a log line can contain instructions.

### Step 3, as designed (2026-12-19)

Applications in a machine send OpenTelemetry to the guest agent; the daemon keeps it beside the journal logs; people and AI
clients read it. What was decided, and why.

- **OTLP/HTTP only**, protobuf and JSON, `/v1/logs`, `/v1/traces`, `/v1/metrics`, on `127.0.0.1:4318` (and `[::1]` when there is
  one), and only while telemetry is on for the machine and a stream from the daemon is open. gRPC (4317) is deferred: it needs
  HTTP/2 and the gRPC machinery in an agent that must stay small and free of libc. SDKs speak `http/protobuf` as a default or an
  option, so little is lost.
- **The agent does not decode.** It forwards bytes (gzip undone, bounded) as binary frames over a new mux target `otlp`
  (capability `otlp/1`); no acknowledgements, the mux window backpressures, and a bounded queue in the agent drops, counts and
  answers 429 or 503. The daemon decodes with the message packages of `go.opentelemetry.io/proto/otlp` (not its collector or
  gRPC packages), validates, limits, and rebuilds clean protobuf for the store. A guest is untrusted: what it sends is parsed by
  the daemon, never by something that has more rights than the agent.
- **The machine on a record is the daemon's.** `wei.environment` and `.machine` are set on every resource, and any
  guest attribute with the prefix `wei.` is removed. Other claims (`host.name`, `service.instance.id`) are kept as
  data. A time more than a minute ahead of the host, or older than the retention, gets the arrival time and the attribute
  `wei.time_skewed` (with the original time).
- **Limits** (all counted, and shown in the status): 32 attributes, key 128 bytes, value 1 KiB, names 256 bytes, 32 events and
  links, 256 buckets, 10,000 items a request, 1,000 series a machine; 2,000 items/s (burst 10,000) and 1 MiB/s (burst 8 MiB).
  Exemplars, descriptions and non-finite points are dropped.
- **One switch for the three signals** (`telemetry` in the Vagrantfile, `observe telemetry --on`), off by default, with the rules
  of `logs` (person, else project, else off). Retention and quota are the log store's, shared: telemetry lives in the machine's
  own IMBH database, so the janitor's disk limit covers it and deleting a machine's logs deletes its traces and metrics. No
  separate quota.
- **Logs from OTLP join the journal's** as records with `source: otlp`, `trace_id` and `span_id`, so one list and one follower
  serve both; traces and metrics go through an optional `logstore.Telemetry` interface (memory, remote and IMBH implement it).
  The remote protocol stays at version 1 with new `tel_*` operations; an old server answers "unknown operation", which the
  client turns into `ErrNoTelemetry`. IMBH needed nothing new: its ingest ops for traces (2) and metrics (3) and its SQL over
  `spans` and `metrics_*` are in the prebuilt library.
- **`OTEL_EXPORTER_OTLP_ENDPOINT` in machines, as built (2026-12-25)** for the shells of people, not for services:
  `http://127.0.0.1:4318` and `http/protobuf`, only while telemetry is on.
  *Terminals*: `Engine.Terminal` (`incusengine/terminal.go`; the REST terminal, the kept web terminals, the narrow session and
  MCP all end there) adds both to the environment of the login shell when the machine's setting is on and the state is not
  `unsupported` (`telemetryShellEnv`); the user's profile can still replace them. *Ssh logins*: the agent writes
  `/etc/profile.d/wei-telemetry.sh` (`guest/otlp_profile.go`) when the OTLP listener opens and removes it when the host's stream
  ends, so the file follows "on and listening". Its content is fixed POSIX sh and fills in only what is unset: the endpoint when
  it is unset and `OTEL_EXPORTER_OTLP_PROTOCOL` is unset or an HTTP form (never a user's gRPC protocol paired with our port), the
  protocol when it is unset. A stale file (a machine stopped without a goodbye, then telemetry turned off) is harmless: the
  script acts only while `/run/wei-telemetry` exists, which the agent creates and removes with it and a reboot clears. A file of
  that name that is not the agent's is left alone and logged. Still out: services (systemd units, `environment.d`, catalog
  boxes), fish, and Windows (no telemetry there yet).
- **Read paths now:** the API (`.../telemetry/status|settings|traces|traces/{trace}|metrics|metrics/range`, and `trace` and
  `source` on the logs query), the CLI (`observe telemetry|traces|metrics`, `observe logs --trace --source`), and MCP with the
  `observe` permission (`observe_status`, `logs_search`, `traces_search`, `trace_get`, `metrics_list`, `metrics_query`,
  `usage_get`). The MCP replies are bounded (rows, 48 KiB, range), fenced as untrusted data with control characters made visible,
  and say how to narrow a query. **Later:** gRPC 4317, the `OTEL_*` variables for services. The web UI is built (see below).

### Step 3, the web UI (2026-12-19)

What was decided for the machine page, and why. Code: `web/src/pages/machine/Telemetry.tsx`, `web/src/components/telemetry/*`,
`web/src/lib/telemetry.ts`; mock: `web/mock/telemetry.mjs`.

- **One tab, "Telemetry", with two views (Traces, Metrics), not two tabs.** The bar already has six tabs (Overview, Terminal,
  Screen, Logs, Snapshots, Configuration) and the two views share what a person needs first: the one switch, where it comes from,
  the status, the limits and how to point an application at it. The view, the filters, the trace and the metric are in the
  address (`?view=metrics&metric=...`, `?trace=ID&span=ID`, `service`, `name`, `errors`, `min`, `range`), so a view can be sent.
  The logs an application sends are not a third view: they are in the Logs tab with the journal's (`source`, and the new `trace`
  filter), because that is where a person reads lines; the Telemetry tab says so and links to it.
- **The switch is the logs switch** (same classes and the same rules: a person's choice, else the project's, else off; **Forget
  this choice**), with its own words about secrets. Settings are open while it is off. The way to point an application at it is
  in them: the address the agent reports, and the two `OTEL_*` variables with a copy button, as `docs/telemetry.md` says. The
  daemon sets none in the machine, so the page does not pretend it does. `unsupported` (Windows, an old agent, a store with no
  telemetry) disables the switch and says so; a `501` says the daemon takes no telemetry.
- **Traces** are a table, not a virtual list: the API pages by `limit` only, 50 a time. "Older traces" asks again with `until`
  set to the start of the oldest shown (ids are de-duplicated, so two traces with the same start cost nothing); the first page is
  refreshed every 10 s while nothing older was asked for (otherwise the list would move under the reader).
- **The waterfall** is a list of rows (a button for each span, with an `aria-label` that says name, service, duration and
  error), not a canvas: it is text, it can be folded (arrow keys fold and move), and a screen reader has the tree. The tree is
  built in the page from `parent_span_id`; a span whose parent is not in the trace is a root marked "parent missing"; parents that
  name each other (a guest can send anything) are cut, so the walk ends. Indent stops at 10 levels, then a number shows the depth.
  An error is a `!` and a hatched bar, not colour alone; the colour of a bar is the service's. The side panel keeps what the
  application said (attributes, events, resource) apart from `wei.*`, which are the daemon's.
- **Truncated values.** The API does not mark a value the daemon cut (1 KiB; 256 bytes for a name; 128 for a key), so the page
  marks a text of that many bytes as "probably cut" (`probablyCut`). A real marker in the API would be better; not asked for here.
- **Metrics reuse the look of the Usage charts but not their component.** `UsageChart` is bound to one shared time array, a
  fixed set of four charts and `restarts`; application metrics have their own points for each series, any number of series and a
  unit that the application chose. `MetricChart` is its own SVG (the same classes for the grid, ticks, crosshair and tooltip, eight
  series colours with a dash after the eighth). A gap is two runs: a step and a half with no point ends a run, so the line never
  crosses it. Gauges and sums are drawn as sent (no rate is computed: whether a sum is cumulative is the application's choice,
  and the API does not say). **Histograms are their mean**: the API gives a point's mean and observation count, not buckets, so
  percentiles can't be drawn; the count is in the readout, the tooltip and the table. If buckets are wanted later, the API has to
  give them first. Refreshed every 15 s while the page is shown; series are narrowed server side with `label=key=value`.
- **AI clients.** The token form has an Observation checkbox (`--allow terminal,screen,observe`, in that order) with a one-line
  warning that it reads what the machines' logs and telemetry hold.
- **Tests.** Unit: `web/tests/telemetry.test.ts` (tree, filters, units, runs, labels). Mock e2e: `web/e2e/telemetry.spec.ts`
  (both themes with axe, a narrow window, hostile text). The e2e-daemon harness has no way to feed OTLP (the fake engine takes
  `Fake.WriteOTLP` from Go tests only, and the daemon in that harness has no control hook), so there is no daemon-backed spec of
  the data; the API behind the page is covered by the Go tests (`internal/rest`, `internal/mcpserver`, `enginetest`).

## Step 4: Grafana and forwarding

Grafana's data source APIs for Prometheus, Loki and Tempo, read only and with a token;
forwarding to another backend by OTLP, with a bounded queue that drops and counts, so
that an outage there never holds up a machine.

## Guests are untrusted

Everything a machine sends has a limit on size, rate and the number of different series
and labels, per machine, and what exceeds it is dropped and counted visibly. The name of
the machine on a record comes from the daemon, never from the record. Text is shown as
text, with control characters made visible. A time far from the host's is kept as given and
flagged, but sorted by arrival.

## Order

Step 1 after the version that is being finished. Step 2 begins with a trial of IMBH
through bao. Steps 3 and 4 need the store.

## Sources

- [Cornus: observability guide](https://github.com/moriyoshi/cornus/blob/HEAD/docs/guides/observability.md)
- [Cornus: `observe`](https://github.com/moriyoshi/cornus/blob/HEAD/docs/cli/observe.md)
- [IMBH](https://github.com/moriyoshi/imbh), [imbh-go](https://github.com/moriyoshi/imbh-go),
  [sable](https://github.com/moriyoshi/sable), [bao](https://github.com/moriyoshi/bao) and its
  [Linux reference](https://github.com/moriyoshi/bao/blob/HEAD/docs/linux.md)
