# OpenTelemetry eBPF Instrumentation (OBI) for containers and virtual machines (design and build, 2027-01-01)

> **Status: built on 2027-01-01, except the real runs; see "As built" and "Real-run checklist" at the end.** The owner decided on 2027-01-01 to make
> [OBI](https://opentelemetry.io/docs/zero-code/obi/) (v1.0.1 pinned) work **for both containers and virtual machines**, opt-in for each machine, with
> OBI shipped in the optional package `wei-obi` (first decided as part of `wei`; moved out the same day, see Packaging). This note is the plan and the decisions; [obi-host-spike](obi-host-spike.md) has the measurements it rests on
> (what OBI saw, that a guest can forge every name it reports, the five capabilities, the cost). It sits beside [observability-plugins](observability-plugins.md):
> OBI is one more *source* that feeds the daemon's router; the sinks (the IMBH plugin and the others) and the Telemetry tab are unchanged.

## What the owner decided

- OBI works for containers (OBI on the host, one for each instance) and for VMs (OBI in the guest, started by the guest agent).
- It is opt-in for each machine, next to telemetry: "Trace this machine's services (eBPF)".
- OBI is shipped in the optional package `wei-obi` (pinned by version and sha256 like the other tools; first decided as part of `wei`, moved out the same day), not downloaded by the daemon or the agent at run time.
- The owner's second thought on attribution: the daemon could resolve the Incus instance from the container's cgroup on the host, since `weid` is root.
  Checked, see "Attribution" (it can't be the data's attribution; it is used to *verify* the namespace that OBI is started in).

## Decisions taken by default (2027-01-01)

| # | Decision |
|---|---|
| 1 | **The switch is its own API**: `PUT .../machines/{machine}/telemetry/ebpf` `{enabled: true|false|null}` (null forgets the person's choice), the status of telemetry gets an `ebpf` object, the machine spec gets `telemetry_ebpf` (Vagrantfile: `i.telemetry_ebpf = true` in the provider block), the CLI is `wei observe telemetry --ebpf | --no-ebpf | --forget-ebpf`. Same precedence as `telemetry`: a person's choice, else the Vagrantfile, else off. It is a separate call so that turning telemetry on or off never changes it by accident. |
| 2 | **It needs telemetry on**, and a destination like telemetry has (a sink plugin of the environment such as `imbh`). *Refused naming the field*: the API refuses `enabled: true` while telemetry is off for the machine (400, `/enabled`: "turn telemetry on first"), and the Vagrantfile refuses `telemetry_ebpf = true` without `telemetry = true` in the same block (`config.vm.provider incus telemetry_ebpf`). Afterwards, if telemetry is turned off, or the sink goes, the switch stays as the person set it and the status says `waiting` ("telemetry is off for this machine") or `no_destination`, with nothing running. |
| 3 | **Containers: OBI on the host, in the instance's PID namespace, one process for each opted-in running container**, started by a separate program (`wei-obi`, systemd unit `wei-obi.service`) and never by `weid`, whose own unit has no capability to do it and should not. |
| 4 | **VMs: OBI inside the guest**, delivered by the daemon over a new agent stream (`obi`), checked by the agent against the sha256 the daemon states, run and supervised by the agent as root in the guest, exporting to the agent's own OTLP receiver on `127.0.0.1:4318` (the path every application's telemetry takes). The guest agent never downloads it. |
| 5 | **Discovery: every process of the instance that has a listening port** (`OTEL_EBPF_OPEN_PORT=1-65535`), not "all processes" (OBI would then also look into short-lived and non-network ones for nothing). The agent's own program is excluded (`exclude_instrument: exe_path */wei-agent`), or its receiver would trace the traffic that carries the traces. |
| 6 | **Parsers on: HTTP and gRPC only** (`OTEL_EBPF_TRACES_INSTRUMENTATIONS` and `..._METRICS_INSTRUMENTATIONS` = `http,grpc`), metrics feature `application` only (RED metrics: duration, sizes). SQL, Redis, Kafka, Mongo, DNS, the AI and GraphQL extractors, the Java agent, Node injection, context propagation, header tracking and Kubernetes metadata are all off. Every parser left on is host (or guest) root code reading guest bytes. A person who wants more says so later; there is no setting for it now. |
| 7 | **Export for containers: one loopback listener of the daemon** (`127.0.0.1`, an ephemeral port, started when the first container needs it), and one random 128-bit token for each instance in that OBI's `OTEL_EXPORTER_OTLP_HEADERS` (`Authorization=Bearer ...`). The listener maps the token to (environment, machine), reads nothing of the body (only the size and the content type), and hands the bytes to the router (`otlprouter.Submit`) exactly like the agent's frames: the sinks stamp `wei.environment` and `wei.machine` from the headers the daemon sets, and drop the guest's `wei.*`. OBI v1.0.1 has no Unix-socket exporter (the OTLP exporter is the OpenTelemetry Go SDK's, HTTP or gRPC to a URL), so a loopback port is the channel. A container cannot reach the host's loopback. |
| 8 | **Names stay the guest's word.** `service.name`, `service.namespace` and everything in the guest's `OTEL_RESOURCE_ATTRIBUTES` (including `k8s.*`, `deployment.*`, `host.*`) reach the sink as the guest wrote them, because the daemon reads no payload and OBI has no switch to ignore the guest's environment (spike). They are labels, never identity: identity is the channel (the token for a container, the agent's stream for a VM). The sink drops `wei.*` (the contract; the test sink checks it), so a forged `wei.machine=other` never survives. Nothing is dropped or renamed in the daemon: that would be parsing guest bytes. |
| 9 | **Supervision.** The helper restarts a failed OBI with a backoff of 1 s doubling to 60 s (reset after 5 minutes of running), and says why in the status (the exit and the last lines OBI wrote, cut and made harmless). The OBI of a machine stops when the machine stops (its init process goes), when the switch or telemetry goes off, when the machine is destroyed and when `weid` stops or stops answering (a lease of 20 seconds, renewed by each reconcile, and an explicit stop on a graceful shutdown): nothing is left running, and the kernel removes the BPF programs when the process ends. At most 16 instances at a time (the cost in the spike: about 100 MB each). |
| 10 | **Memory.** The unit has `MemoryMax=4G` and `TasksMax`; each OBI is also held by the helper to 1 GiB resident (checked every 2 s, the process is stopped and restarted with the reason `memory`): a cgroup for each OBI would be exact and needs a delegated, writable cgroup tree in the unit, which `ProtectControlGroups` would forbid; left as an improvement. |
| 11 | **Cloud-metadata probing** (EC2, Azure: a 2 s attempt to reach link-local addresses at start) has no switch in v1.0.1 (the docs name `cloud_metadata` overrides only for region and cluster). It is made harmless: the unit allows only loopback (`IPAddressAllow=localhost`, `IPAddressDeny=any`), so nothing leaves the host. |
| 12 | **Platforms.** Containers: Linux host with kernel 5.8 or newer and BTF (`/sys/kernel/btf/vmlinux`), cgroup v2, a package with `wei-obi`. VMs: a Linux guest, kernel 5.8 or newer, BTF, the same architecture as the host's OBI. Anything else is `unsupported` with the reason in words; nothing is attempted. Windows machines have no OBI. |
| 13 | **Package.** OBI's release binary for the architecture of the package (amd64 now; the pins for arm64 are in place for when the package is built for it), fetched at build time from the release, verified against the pinned sha256, installed as `/usr/libexec/wei/obi`, with its Apache-2.0 licence and its bundled-notices folder in the licence notices. It is big: see "As built" for the size. |

## What OBI sees and reports (from the spike and from the source of v1.0.1)

OBI attaches `kprobe`s and `uprobe`s and socket filters, parses HTTP/1, HTTP/2 and gRPC in BPF and in Go, and exports server and client spans with the
method, route, status, sizes and timings, and RED metrics. It reports `service.name` (the executable's name unless the process environment says),
`service.instance.id`, `host.name`, `telemetry.*`, and takes any `OTEL_RESOURCE_ATTRIBUTES` of the process. It adds no container, cgroup or Incus attribute. A
guest can therefore label its spans as it wishes. The source (`devdocs/config/CONFIG.md`) says `service.instance.id` is "the current hostname + the instrumented
process PID"; the spike saw numbers that matched neither the host nor the container PID, and a data field made from a guest-influenced process is the guest's
word anyway.

## Attribution (and the owner's cgroup idea)

*The owner:* the daemon could work out the Incus instance from the container and cgroup information at the host, since `weid` is root.

- **For the data, no.** The host can map a PID to its instance (`/proc/<pid>/cgroup` reads `0::/lxc.payload.<instance>/...`), but the exported spans and metrics
  carry no PID or cgroup (spike, Q2); `service.instance.id` is not usable (above). A single host-wide OBI would need the receiver to read the PID out of every
  span, which means decoding guest bytes in the daemon (the owner's rule since 2026-12-31: **the daemon parses no guest bytes**) and a field OBI does not emit.
  It would cost a tenth of the memory, so it is worth an upstream request (a PID or PID-namespace id on spans), and the design would then become one OBI
  and a stamping step; until then it is one OBI for each instance, in its PID namespace, and the channel is the identity.
- **For the start, yes.** The idea is used where the daemon *does* read host facts: the helper starts OBI inside the PID namespace of the instance's init
  process, and before it does it **verifies** the request: the PID comes from Incus's own state of the instance (never from the guest), the helper reads
  `/proc/<pid>/cgroup` and refuses unless the path is `/lxc.payload.<instance>` (or under it), and `/proc/<pid>/ns/pid` must differ from its own (a PID of
  the host's namespace would put OBI over the whole host). A stale PID (the instance restarted, the PID reused) therefore never attaches OBI to another
  instance or the host.

## Containers (OBI on the host)

```
weid ──sync (unix socket, every 3 s)──► wei-obi (unit, root with ten capabilities, loopback only)
                                           └─ per instance: nsenter -t <init pid> -p -- unshare -m --mount-proc
                                                setpriv --reuid wei-obi ... (bpf perfmon sys_ptrace dac_read_search net_raw checkpoint_restore) obi
OBI ──OTLP/HTTP, Authorization: Bearer <token>──► weid's loopback listener ──Submit──► otlprouter ──► sinks
```

- **`weid` decides, `wei-obi` acts.** `weid` (engine, `obiMgr`) computes the wanted set: containers that run, whose telemetry and eBPF switches are on, with a
  destination, on a host that can (`Support()` of the helper). Each reconcile sends the whole set to the helper (`sync`), with the lease; the helper converges.
  The helper never receives a string from a guest: an instance name (ours), a PID (Incus's), a token, a port, a memory limit.
- **The helper** (`cmd/wei-obi`, `internal/obihost`) is the one privileged piece. Its unit runs it as root with `CapabilityBoundingSet=` only what it needs to
  enter the namespace and to hand out the six (`CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_SETUID CAP_SETGID CAP_SETPCAP CAP_BPF CAP_PERFMON CAP_DAC_READ_SEARCH
  CAP_NET_RAW CAP_CHECKPOINT_RESTORE`), `NoNewPrivileges`, `ProtectSystem=strict`, `PrivateTmp`, `IPAddressDeny=any` with `localhost` allowed, `MemoryMax`, `Nice`.
  It uses the util-linux programs `nsenter`, `unshare` and `setpriv` by absolute path (the spike's recipe; a Go program cannot `setns` a PID namespace in a
  multi-threaded runtime without a re-exec, and these are already on every Debian and Ubuntu system the package installs on).
- **OBI's own privilege.** Dropped by `setpriv` to the user `wei-obi` (a system user from `wei.sysusers`), bounding, inheritable and ambient sets = the
  five capabilities of the spike plus `checkpoint_restore`, `OTEL_EBPF_ENFORCE_SYS_CAPS=1` so that a missing capability fails at start instead of tracing
  nothing, `--pdeathsig KILL` so that it dies with its launcher, an empty environment but ours. **Honest limit:** with `bpf`, `perfmon`, `sys_ptrace` and
  `dac_read_search` OBI can read any file and process memory on the host, and kernel memory through BPF. A bug in what it parses (guest bytes) is a
  read-everything compromise of the host; the confinement limits what it can write. Therefore it is opt-in, and the docs say so.
- **The listener** (`internal/obiintake`) is part of the daemon: HTTP on `127.0.0.1:0`; `POST /v1/traces` and `/v1/metrics` (`/v1/logs` is 404: OBI sends none), a token in
  `Authorization`, `Content-Type` protobuf or JSON, no `Content-Encoding` (OBI is told `none`; a gzip body is 415), 4 MiB at most, the router's caps. It answers
  200 with an empty OTLP response. It reads no byte of the body.
- **When the instance stops or restarts**: its init PID goes or changes; the next reconcile sends a set without it (or with the new PID) and the helper stops the
  OBI, then starts one for the new PID after the instance is running again. A crash is the helper's backoff.
- **No instance in the helper's view** (the unit isn't installed, as in a development tree or a Docker-run daemon): the status is `unsupported` with "the helper wei-obi
  can't be reached at /run/wei-obi/obi.sock", and nothing else changes.

## Virtual machines (OBI in the guest)

By construction host OBI cannot see inside a VM (spike, Q7). So the agent runs it.

Stream `obi` of the agent's mux (capability `obi/1`; `internal/agent/api/obi.go`). The host opens it for a machine whose telemetry and eBPF switches are on:

1. Host: one JSON line `OBIOpen {v, version, sha256, size, arch}`: what the daemon holds.
2. Agent: checks the guest first: Linux, running as root, the architecture equals `arch` (`uname -m`), kernel release 5.8 or newer, `/sys/kernel/btf/vmlinux` present. If
   not: one line `OBIReply {state: "unsupported", reason}` and it ends. If it has `/var/lib/wei-agent/obi/obi-<sha256>` whose size and sha256 match: `{state:"ready"}`. Else `{state:"need"}`.
3. Host, on `need`: exactly `size` raw bytes of the program. The agent writes them to a temporary file in the same directory (mode 0700, `O_EXCL`), hashing as it
   goes; a size over 512 MiB is refused before reading; a hash that is not the stated one deletes the file and ends with `{state:"failing", reason:"checksum"}`;
   then it is renamed into place and replied `{state:"ready"}`. **The agent trusts only the hash the daemon states and the file it computed**, and nothing it fetched.
4. Agent starts OBI with the same configuration as for containers (`internal/obi`), exporting to `http://127.0.0.1:4318` (its own receiver, same host stream
   rules), and sends a line `OBIState {state: "running"|"starting"|"failing", reason, restarts}` on each change. It restarts with the same backoff. When the host closes the stream, or the
   agent ends, it kills OBI and waits for it.
5. The receiver is the one in `internal/agent/otlp`; the telemetry stream has to be open for it to listen (the daemon opens it first; ebpf needs telemetry on). The caps
   of the receiver (100 requests/s, 1 MiB/s) apply to OBI's exports too, and its drops are counted in the machine's `dropped`.

The delivery is 149 MB for amd64 the first time (not compressed on the stream; the guest keeps it, so it is sent again only for a different version). It is the
cost of "the agent never downloads it".

## Status, errors and where they show

`TelemetryStatus.ebpf`: `enabled`, `source` (project, person, default), `state` (`off`, `tracing`, `starting`, `waiting`, `unsupported`, `failing`, `no_destination`),
`reason` (in words), `mode` (`container` or `vm`), `restarts`, `since`, `version` (OBI's). The web Telemetry tab shows the switch, the line and the reason; `observe telemetry`
prints them. "Refused with the reason" for a guest that can't run it: the reason is the agent's or the helper's own text, cut and made harmless (it can hold a path from the guest).

## Packaging

**OBI is its own, optional Debian package, `wei-obi`** (owner's decision, 2027-01-01; first it was inside `wei`, which made `wei` 52 MB larger for a feature most people leave off). `wei` stays at its old size and
ships nothing of OBI. `wei-obi` depends on `wei (= the same version)` and holds `/usr/libexec/wei/obi` (the pinned program, unmodified so its sha256 is the release's), `/usr/libexec/wei/wei-obi`, `wei-obi.service`,
the user `wei-obi` (its own sysusers file), and OBI's notices (Apache-2.0, and the notes for the GPL, LGPL and MPL parts).

- `scripts/obi.versions` and `scripts/obi.sha256` pin the version and the sha256 of each release tarball (amd64, arm64), of the program inside, and of the source tarball. `make obi` fetches into `build/obi/<version>/`
  (a new directory for each version; the tarball is checked before it is unpacked, the program after). `internal/obi.Version` must agree (`internal/obi/pins_test.go`).
- **The source is published by us**: `make deb` also produces the pinned OBI source tarball beside the debs (`build/wei-obi_<version>_source/opentelemetry-ebpf-instrumentation-<ver>.tar.gz`, the verified file
  from the pin), and the package's copyright file says where it is offered. The release has to publish it next to the debs (`.agents/docs/packaging.md`).
- **The daemon finds OBI on use, with no restart**: turning the switch on is refused with `409`, code `obi_not_installed`, "install the wei-obi package (apt install wei-obi)", when a virtual machine's program is not
  on this computer (`obi.Locate`) or, for a container, the helper's socket can't be reached (`obihost.Client.Support`). A Vagrantfile's `telemetry_ebpf = true` on such a computer shows the machine `unsupported` with the same
  words. Installing the package later is found by the next request or reconcile.
- The package depends on `util-linux` for `nsenter`, `unshare` and `setpriv`. The WSL image installs `wei-obi` as well (it is a full distribution).

## Tests

Go: the configuration (`internal/obi`), the helper's protocol, command building (the exact `nsenter ... setpriv ...` line), the verification of the PID (a fake `/proc`), the
supervisor with a **fake OBI program** (a test binary that records its arguments, its environment and its capabilities, and posts OTLP to the listener with its token):
start, a crash and the backoff, stop on instance stop, stop on lease expiry and on shutdown, nothing left; the listener (token to machine, wrong token, size, content
type, nothing read); attribution (a fake OBI that sends `wei.machine=other` in its resource reaches the test sink stamped with the real machine); the engine reconcile
(containers and VMs, the refusals, the states); the agent side with a fake file system and `uname` (unsupported kernel, no BTF, wrong arch, checksum mismatch refused, cache hit);
REST contract, CLI, Vagrantfile; an e2e scenario on the fake target; web unit and Playwright tests. A real run is the checklist below.

## Open and later

- A cgroup for each OBI (an exact memory limit); a person-chosen set of parsers; the host-wide OBI that the receiver stamps from a PID (needs OBI to emit it);
  arm64 build of the package; TLS, gRPC, SQL and Go-service coverage of the spike was not measured; OBI under `perf_event_paranoid=3`.

## As built

Where the build differs from, or settles, what is above (2027-01-01):

- **Packages**: `internal/obi` (the version, the environment and `-config` OBI is started with, `Check` for a computer that can't, `Locate` for the program), `internal/obihost` (the helper's protocol, supervisor, server and
  client, a `Fake` controller for tests), `cmd/wei-obi` (the helper), `internal/obiintake` (the daemon's loopback listener), `internal/engine/incusengine/obi.go` (`obiMgr`, run from `telMgr.reconcile` every 3 s).
  The engine's seam to the helper is `Options.OBI` (`obihost.Controller`; nil makes containers `unsupported`) and, for the program sent to VMs, `obiLocate`.
- **The state in the API** is `telemetry.ebpf`; the switch is `PUT /environments/{env}/machines/{machine}/telemetry/ebpf` with `{"enabled": true|false|null}` (`null` forgets the choice). It is refused with `/enabled` while telemetry is off
  for the machine. If telemetry goes off later the switch keeps its value and the state is `waiting`. The Vagrantfile's `telemetry_ebpf = true` without `telemetry = true` is refused, naming the setting. The fake engine, the
  browser mock (`web/mock/telemetry.mjs`) and the real engine follow the same rules.
- **Helper protocol**: a root-only unix socket, one JSON request per connection: `sync` (the whole wanted set and a lease, 20 s), `status`, `stop`, `support`. The helper validates every field (names `[a-z0-9-]`, a PID of 2 or more, a port of
  1024 or more, a 32-hex token, at most 16 instances) and answers with the state of each (`starting`, `running`, `failing`, `waiting`) and the reason, which is OBI's own last lines made harmless. Exit and start pauses 1 s up to 60 s,
  back to 1 s after five minutes of running. The memory watchdog reads the process group's RSS (1 GiB; the daemon may state another figure) and stops the group. `Pdeathsig` and a process group each end the OBI if the helper dies; the lease ends
  them if the daemon does.
- **Containers' PID check** (`obihost.Proc.Verify`): the PID must be 2 or more, its PID namespace must differ from the helper's, and the first path element of its `0::` cgroup line must be exactly `lxc.payload.<name>`; a cgroup v1 host is refused
  with that reason. A PID that does not verify keeps the instance `waiting` and is checked again.
- **Virtual machines** (`internal/agent/host/obi.go`, `internal/agent/guest/obi*.go`): as above, with these settled details. A bad request is answered `failing` naming the field; only `obi.Check` makes `unsupported`. The agent allows one stream at a time
  (a second says "OBI is already running in this machine"), reads the host with a 60 s idle deadline until `ready`, keeps one program in `/var/lib/wei-agent/obi/` (older `obi-*` files are removed), writes `obi.yml` there (0600),
  says `running` after the process has lived 3 s, restarts with 1 s up to 60 s (reset after a long run), stops with SIGTERM to the process group and SIGKILL after 5 s. It does not use `Pdeathsig` (it is tied to a thread in Go): if the agent is
  killed with SIGKILL an OBI can be orphaned (a sweep at the next start is not written). The engine starts the stream only while the machine's telemetry stream listens (OBI exports to the agent's receiver) and asks again
  after two minutes when the machine said it can't.
- **Window and ports**: the listener is 127.0.0.1 with a port the system picks, started when the first container needs it, closed at shutdown. The tokens are the daemon's memory only (a restart makes new ones and the helper's next sync restarts nothing
  unless the set changed; the OBI processes get the new token in the same sync because the token is part of the instance).
- **Tests**: Go unit tests for each package (`internal/obi`, `internal/obihost` with a fake OBI that is the test binary itself, `internal/obiintake`, the agent's host and guest sides and the fake in `incustest`), engine tests
  (`incusengine/obi_test.go`: containers, the PID change, stop with the machine, the switch, telemetry and the daemon, the Vagrantfile, a helper that is missing or unsupported, failures, attribution by token, VMs, unsupported VMs), the REST, CLI and Vagrantfile
  tests, the scenario `obi` (fake target) and `obi_real` (podman and host; it skips where OBI can't run, which is the podman environment, and states why), vitest and Playwright (`telemetry-ebpf.spec.ts`).
- **Size**: the program is shipped as released, with its debug info, so its checksum is the release's (stripping would save about 27 MB of the package). Sizes of both packages: see the journal entry of 2027-01-01.

## Real-run checklist

Nothing below has been run: the machine this was built on has no root (and the podman harness has no BPF), so every behaviour of OBI itself rests on the
spike's measurements and on fakes that behave as the spike says. Run this on a computer with root, a kernel of 5.8 or newer with BTF, and Incus, **in the WSL
distribution made from our image only after the owner agrees** (never `wsl --shutdown`; ask before importing, stopping or removing a distribution). Each line is a thing
that was assumed, with what a failure would mean.

Host and containers:

1. `systemctl start wei-obi` and `systemctl status wei-obi`: active, `Type=notify` reached, the socket `/run/wei-obi/obi.sock` is `0600 root`. `systemd-analyze security wei-obi` for the score. Failure: a
   directive of the unit the installed systemd does not know, or one that stops `nsenter`/`setpriv` (the unit hardening was reasoned, never run).
2. `wei observe telemetry --on c1`, then `--ebpf c1` for a container with an HTTP service: the state goes `tracing`; `ps -eo pid,user,args | grep obi` shows OBI as user `wei-obi`
   under `nsenter`/`unshare`, and `grep Cap /proc/<pid>/status` shows exactly six capabilities in `CapEff`, `CapPrm`, `CapAmb` and `CapBnd` (`bpf perfmon sys_ptrace dac_read_search net_raw
   checkpoint_restore` = `0x...`), with `NoNewPrivs: 1`. Failure: `OTEL_EBPF_ENFORCE_SYS_CAPS` names another capability, or ambient capabilities do not survive `no_new_privs` here.
3. Requests to the service become spans in `wei observe traces c1` within a minute: `GET /` with a status and a duration, for a Python `http.server`, a Go service (with and without
   TLS), an nginx, and a gRPC service. Record which of them show nothing (the spike did not measure TLS, gRPC or Go services). Metrics appear after the export interval (30 s).
4. `OTEL_EBPF_OPEN_PORT=1-65535` is read as a range and traces a service on an arbitrary port; if not, every listening port has to be listed (change `internal/obi.Env`).
5. Attribution: in container `c1`, run a service whose executable and `OTEL_SERVICE_NAME` say it is another machine's (`billing-of-c2`), and has a URL path that looks like an attribute. In the sink the spans
   are `wei.machine=c1` whatever they say, and `service.name` is the guest's word and is shown as data. The listener's port is on the host's loopback only: from inside the container `curl` to the host's
   address at that port (and to the intake's port by guessing) must not connect or must answer 401 without the token.
6. The guest agent's own OTLP receiver is not traced (the `exclude_instrument` of `-config`: unknown YAML keys are silently accepted, so spelling cannot be checked without a run): the
   agent's `127.0.0.1:4318` shows no span of its own. If it does, the key is wrong.
7. Memory: `systemd-cgls`/`smem` for each OBI after ten minutes of traffic against the "about 100 MB" the docs say; the 1 GiB watchdog stops an OBI that exceeds it (set a low `max_rss_mib` to see it fire).
8. Lifecycle: stop the container (OBI is gone, state `waiting`), start it (comes back with the new init PID), restart `weid` (OBI is stopped by `stop`, nothing is left after
   `systemctl stop weid`; and with `kill -9` of `weid` the lease of 20 s stops them), `systemctl stop wei-obi` (no OBI process remains: `pgrep -x obi`), `kill -9` of the helper (`--pdeathsig KILL` removes them).
   `bpftool prog list` and `bpftool map list` show no leftovers of OBI after each. Failure here is the worst kind: a privileged process left behind.
9. Failure and backoff: remove the BTF file or run on a kernel without it (or `sysctl kernel.perf_event_paranoid=3`, which the spike never tried with the capabilities): the state is `unsupported` or `failing`
   with OBI's own words, and the retries are 1 s up to 60 s apart (`journalctl -u wei-obi`).
10. 16 containers at once: the 17th says why it is not traced. Cost of 16 on the host.
11. Another instance's PID: the verification (`/proc/<pid>/cgroup` first path element `lxc.payload.<name>`) accepts every real container and refuses a PID from another one; also with
    nested containers, a container with `security.nesting`, and a snapshot restore.

Virtual machines:

12. A VM with a kernel of 5.8 or newer and BTF (Debian 13 cloud image): `--ebpf` transfers the program once (about 149 MB for amd64: time it), the agent says `ready`, OBI runs as root in the machine,
    spans reach the sink; the second start sends nothing (cache hit by checksum). `/var/lib/wei-agent/obi/` holds one file.
13. A VM with an old kernel or without BTF says `unsupported` with the kernel's version or the missing file; a machine of another architecture says so.
14. A corrupted transfer (cut the stream) leaves no partial file, and a program with the wrong checksum is refused (the agent's own checksum, not the daemon's).
15. Stop the machine, or `--no-ebpf`: OBI is gone from the machine (`pgrep -x obi`). Kill `wei-agent` in the machine: OBI goes with it.
16. The agent's receiver limits (100 requests/s, 1 MiB/s) against what OBI exports for a busy service: the machine's `dropped` counters in `wei observe telemetry`.

Package:

17. `dpkg -i wei_*.deb` alone on a clean Debian 13 and Ubuntu 24.04: no OBI, no user `wei-obi`, and `--ebpf` is refused with `409 obi_not_installed` naming the package. Then `dpkg -i wei-obi_*.deb` (or `apt install wei-obi`)
    with `weid` running: the same request works without restarting `weid`; the user `wei-obi` exists (`getent passwd wei-obi`), the unit is enabled and started like `wei-isolate`, `lintian` is clean,
    and `dpkg -r`/`purge` of `wei-obi` stops OBI first and removes the user only on purge (`wei` keeps working). The WSL image has `/usr/libexec/wei/obi` and the unit (systemd runs in the distribution).
18. The sizes of both packages against the figures in the journal entry, and the source tarball next to the debs.
