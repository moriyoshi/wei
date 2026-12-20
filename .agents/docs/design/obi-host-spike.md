# OpenTelemetry eBPF Instrumentation (OBI) on the host, for containers: a spike

> **Status: a spike, 2027-01-01. Nothing is built; no product code was changed.** The owner asked whether OBI
> ([docs](https://opentelemetry.io/docs/zero-code/obi/), v1.0 is its first stable release) can run on the host and
> instrument the services inside wei's Incus containers, with telemetry attributed to the right machine, and what it
> costs. This note says what was measured and what we would have to do. It sits beside
> [observability-plugins](observability-plugins.md) (the guest collector, the router, the sinks): OBI would be one more
> source that feeds the same router.

## Short answer

- It works. OBI v1.0.1 on the host saw an HTTP server inside an unprivileged system container and produced server spans
  (method, path, route, status, size, timings) and RED metrics, with no change to the guest.
- **What it reports is the guest's word.** `service.name`, and any attribute in `OTEL_RESOURCE_ATTRIBUTES` (`k8s.pod.name` too),
  are read from the guest process's environment and win over what the host configures. OBI adds no container, cgroup or
  Incus attribute of its own. A guest can therefore label its spans as another machine. The daemon has to attribute by
  the channel the telemetry arrives on, never by what is in it.
- **There is no cgroup or Incus-name selector.** The sound way to scope OBI to one instance is to run it inside that instance's
  PID namespace (tested: works, as an unprivileged user with those capabilities). That means one OBI process per instance.
- **Privileges:** five capabilities are needed, not root: `CAP_BPF`, `CAP_PERFMON`, `CAP_SYS_PTRACE`, `CAP_DAC_READ_SEARCH`,
  `CAP_NET_RAW` (measured by removing each; `CAP_CHECKPOINT_RESTORE` is the sixth the docs name and was kept). It still reads every byte of the guest's traffic and, with those, can read host
  memory through BPF: confinement limits what a bug lets an attacker *write*, not what it can read.
- **Cost:** about 95 to 190 MB resident and about 1% of a core when idle, about 1.7% of a core at 200 requests/s, per OBI process.
  The server's own CPU rose by about 20% in one run and its median latency by about 0.3 ms (noisy; see Q5).
- **Recommendation:** *yes, only confined, one OBI per instance in its PID namespace, opt-in per environment, telemetry
  stamped by the daemon.* Not a host-wide OBI that is trusted for names. Details at the end.

## How it was run

Throwaway container `wei-obispike-<hex>` (`images:debian/13`), plain `incus launch` outside weid, in the WSL
distribution `wei` as root (kernel 6.6.87.2, BTF present, `perf_event_paranoid=2`, cgroup v2, btrfs pool). Inside it: a
Python `ThreadingHTTPServer` on 8080 (`/api/items/<n>`, `/err` -> 500, `/missing/x` -> 404, `/slow`), copied to
`/srv/obispike-app` so that a discovery glob could be unique to it. Load came from inside the container (curl and a small paced
generator). OBI `v1.0.1` (linux-amd64 release, SHA256 checked against the published `SHA256SUMS`) ran in the foreground
under `timeout`, exported to a tiny OTLP receiver on 127.0.0.1 (a throwaway Go program, JSON for traces; OBI sends metrics as
protobuf only), and `bpftool` v7.8.1 (checked against its release digest) listed programs before and after each run.
Before: 128 BPF programs (58 `cgroup_device`, 70 `cgroup_skb`, systemd's). During a run: 227 (99 OBI: 94 `kprobe`-type
programs, which includes the uprobes, 3 `socket_filter`, 1 `tracepoint`, 1 `tracing`). After every run: back to
128. At the end: the container and the one image the launch cached were deleted, `/root/obispike` removed, and
`incus list` and `incus image list` matched the lists taken before.

## Q1. Does host OBI see the container's server?

Yes. With only `OTEL_EBPF_AUTO_TARGET_EXE='*/obispike-app'` and an OTLP endpoint, OBI logs

```
level=INFO msg="attaching uprobes as uprobe_multi links"
level=INFO msg="instrumenting process" cmd=/srv/obispike-app pid=1974613 ino=17994 type=generic service=""
```

(`pid` is the host PID of the container's process; `cmd` is the path inside the container.) The text trace printer shows one
line per request, for example

```
(591µs[210µs]) HTTP 200 GET /api/items/1(/api/items/*) [127.0.0.1]->[obispike-app:8080] contentLen:89B responseLen:166B svc=[obispike-app generic]
HTTP 500 GET /err(/err) ...        HTTP 404 GET /missing/x(...)       HTTP 200 GET /slow  (201 ms)
```

Exported trace: per request an `in queue` and a `processing` child and a `SERVER` span `GET /api/items/*` with
`http.request.method`, `http.response.status_code`, `url.path`, `url.scheme`, `http.route` (inferred: `/api/items/*`),
`server.port`, `client.address`, `network.peer.address/port`, `network.protocol.version`, `error.type=500` and status
ERROR for the 500. Metrics (OTLP, protobuf): `http.server.request.duration`, `http.server.request.body.size`,
`http.server.response.body.size`, per method, route and status, plus `target_info`. Configs that worked:

- Config v1 (a file or `OTEL_EBPF_*` and `OTEL_EXPORTER_OTLP_*` variables): `discovery.instrument: [{exe_path: '*/obispike-app'}]`,
  `trace_printer: text`, `meter_provider: {features: [application]}` (or `OTEL_EBPF_METRICS_FEATURES=application`; OBI refuses to
  start with no feature enabled).
- Config v2 (`file_format: '1.0'`, `extensions.obi.version: '2.0'`, `capture.policy.default_action: exclude`,
  `capture.rules[].match.process.exe_path_glob`, `tracer_provider.processors[].batch.exporter.otlp_http`, `obi config validate`
  works). v2 accepts only `service.name` and `service.namespace` under `resource.attributes`: a `wei.instance` attribute was refused
  ("not supported by the OBI runtime converter").

Notes: at startup OBI tries cloud metadata detectors (EC2, Azure) and logs "timed out while waiting for Cloud metadata", a
2 s attempt to reach link-local addresses; it also warns that `/sys/fs/bpf/otel` cannot be made (no bpffs mount) and falls
back to process-internal maps (harmless for what we use). The number in `service.instance.id` is not the host or container PID (host PID 1974613 appeared as
`...:34277`, 1977735 as `...:45372`), so do not use it to find a process.

## Q2. Attribution, and can a guest forge it?

What OBI puts in the resource, for an unmodified guest: `service.name` (the executable's name, `obispike-app`),
`service.instance.id` (host name plus a number, see above), `host.name` (the **host's** name), `host.id` (the host's),
`os.type`, `telemetry.*`. No container id, no cgroup path, no `k8s.*`, no PID. Spans carry no PID either. Its container and
Kubernetes decoration works only for Kubernetes and Docker-like runtimes; for Incus's `lxc.payload.<name>` cgroup it adds
nothing, and a selector `container_name: <instance>` matched nothing (no process was instrumented).

The host can find the instance for a PID itself (`/proc/<pid>/cgroup` says `0::/lxc.payload.wei-obispike-c6cf66/system.slice/app.service`;
the process runs as uid 1000000), but nothing in the exported data lets the *receiver* do that.

**Forgery, tested.** The app was restarted with `OTEL_SERVICE_NAME=forged-billing` and
`OTEL_RESOURCE_ATTRIBUTES=deployment.environment=prod,k8s.pod.name=forged-pod,wei.instance=other-instance` (any guest process owner can
set these). OBI log: `service=forged-billing`; exported resource:

```
{'service.name': 'forged-billing', 'deployment.environment': 'prod', 'k8s.pod.name': 'forged-pod', 'wei.instance': 'other-instance',
 'host.name': 'vienne.localdomain', 'service.namespace': 'env-real' ...}
```

The guest's variables beat everything the host configured: a selector's `name: wei-real-instance` (v1) lost to
`OTEL_SERVICE_NAME`; the `resource.attributes` `service.name` in v2 lost too; and `OTEL_RESOURCE_ATTRIBUTES` set on the *OBI* process
(`wei.instance=real,k8s.pod.name=real-pod`) lost for the same keys. A selector's/rule's `namespace` was applied only because the guest
had not set one (it is likely guest-overridable the same way: untested). I found no OBI option that ignores the guest's environment.

**What the daemon would have to stamp itself.** Attribution cannot be a field OBI fills. Options, best first:

1. **By channel.** One OBI per instance (see Q3), exporting to an endpoint only that process uses (a Unix socket or a loopback
   port per instance, or a per-instance header set in the *host's* `OTEL_EXPORTER_OTLP_HEADERS`). The router (O1's `otlprouter`)
   then **deletes the resource attributes it did not set, sets `wei.environment` / `wei.machine` from the channel**, and treats
   `service.name` as the guest's label only. The guest cannot reach another instance's channel.
2. A single host-wide OBI cannot be attributed this way: spans carry no PID or address that identifies the instance (for traffic
   leaving the machine, `client.address` is a kernel-supplied IP, which an instance with `security.ipv4_filtering` could not
   forge, but loopback traffic, the common case, is `127.0.0.1`). Not recommended.

## Q3. Scope control

Discovery selectors that exist (v1.0.1 docs and the binary): `exe_path` (a glob over the **path inside the container**, so
`/usr/bin/python3` is the same string in every instance), `open_ports`, `languages`, `cmd_args`, `target_pids`, `containers_only`
(the process's network namespace differs from OBI's: true for every container), `container_name`, `k8s_*`. **No cgroup, PID-namespace
or Incus-name selector.** Consequences:

- `containers_only`, `open_ports`, `exe_path` select across *all* instances on the host (and `exe_path` and `cmd_args` are
  chosen by the guest). Used alone they would attach to other instances' processes. During this spike only a unique exe glob
  on the one container was used, so nothing else was touched.
- `target_pids` is exact but static: a daemon would have to follow `cgroup.procs` and restart OBI on every change.
- **Tested, works: OBI inside the instance's PID namespace.** `nsenter -t <container init PID> -p -- unshare -m --mount-proc
  setpriv ... obi` shows OBI a `/proc` with only that instance's 14 processes. With `OTEL_EBPF_OPEN_PORT=8080` as the only selector it
  instrumented `pid=7388` (the PID inside the container) and produced the same spans, so scope is the namespace, not a glob the
  guest can influence, and OBI parses nothing of other instances' processes. This gives one OBI process per instance (an
  environment is a set of them; there is no way to give one OBI several PID namespaces).
- What scoping does not do: the kernel hooks are global. OBI attaches `kprobe`s on `tcp_sendmsg`, `tcp_recvmsg`, `sys_connect`,
  `sys_bind`, `sock_recvmsg` and so on, and uprobes by **inode**; its BPF code filters by PID, so other instances' processes execute
  the probes (a small cost) but are not reported. Two instances that share an executable inode (a shared image directory) share
  its uprobes. With one OBI per instance, N instances mean N sets of 99 kernel programs.

Processes of other containers and of the host are not instrumented under the PID-namespace approach (they are invisible); under the
glob approach they are if they match.

## Q4. Privileges

Run as an unprivileged user (uid 65534) with ambient and bounding capabilities (the five and `checkpoint_restore`) set by `setpriv`, started by exec of an already
opened file descriptor (no path to read), no config file:

```
setpriv --reuid 65534 --regid 65534 --clear-groups --bounding-set -all,+bpf,+checkpoint_restore,+dac_read_search,+perfmon,+net_raw,+sys_ptrace \
        --inh-caps <same> --ambient-caps <same> /proc/self/fd/3        # CapEff 000001c000082004
```

works end to end, also inside the instance's PID namespace. Removing one capability at a time (uid 65534, otherwise as above):

| dropped | result |
|---|---|
| `bpf` | does not start (`failed to set memlock rlimit: operation not permitted`) |
| `perfmon` | does not start (`Unable to load eBPF watcher ... kprobe`) |
| `dac_read_search` | starts, instruments nothing (silent: the watcher cannot read what it needs) |
| `sys_ptrace` | starts, instruments nothing (silent) |
| `net_raw` | finds the process, fails to attach (`attaching socket filter: operation not permitted`): no spans |
| `checkpoint_restore` | **still works** (a warning only); the docs name it for `/proc` symlinks, which were readable anyway here |
| (all six, no `sys_admin`) | works; two `ERROR error running iterator in netns: join target netns: operation not permitted` per start |
| adding `sys_admin` | the two errors go; the only function I saw them tied to is a socket iterator joining the target's network namespace; the effect of its absence was not found (spans were complete) |

So the minimal set measured is `bpf, perfmon, sys_ptrace, dac_read_search, net_raw` (keep `checkpoint_restore`, which the docs
name). `CAP_SYS_ADMIN` is only for `bpf_probe_write_user` features (Go context propagation), which stay off by default.
Per the docs `OTEL_EBPF_ENFORCE_SYS_CAPS=1` makes OBI fail at start instead of warning (not tried): use it in a unit, because two of the
missing-capability cases above are silent. `perf_event_paranoid` was 2 here; the docs say Debian-style 3 needs `CAP_SYS_ADMIN` or the tracefs fallback
(from OBI v0.14): not tested.

A weid unit could be `User=` a dedicated user, `AmbientCapabilities=` and `CapabilityBoundingSet=` those six,
`NoNewPrivileges=yes`, and `ProtectSystem=strict`. Not run under systemd here; `setpriv` reproduces the capability sets. Entering the
instance's PID namespace (`nsenter`, `mount /proc`) needs `CAP_SYS_ADMIN` over that namespace and its user namespace for a moment,
so a small launcher (root, in weid's helper or a separate unit) would do that and then drop to the six before `exec`, as the test did.

**Be honest about "confined".** With `CAP_BPF` + `CAP_PERFMON` + `CAP_SYS_PTRACE` + `CAP_DAC_READ_SEARCH` the process can read
any file and process memory on the host and, through BPF, kernel memory. It cannot (without `SYS_ADMIN`) mount, load modules or
change the host. Compromise of OBI by guest bytes is a **read-everything** compromise of the host, including other instances
and weid's keys. Mitigation is to keep the parsing surface small (Q6) and the process off the network except its one channel.

## Q5. Cost

Measured with OBI as uid 65534 + six capabilities, exporting traces and metrics to a local receiver, against the Python server
in the container. `CLK_TCK` 100. 16 vCPUs. (One OBI process; one run each, so treat the figures as orders of magnitude.)

| | |
|---|---|
| OBI idle (20 s, one instrumented process) | 17 ticks = 0.85% of a core |
| OBI at 200 req/s, new connection per request and keep-alive, 30 s | 50 ticks = about 1.7% of a core (0.08 ms CPU per request) |
| OBI at about 1000 req/s keep-alive | RSS 108 MB, no errors, 999 req/s achieved |
| OBI resident | 95 MB steady, peak (`VmHWM`) 190 MB at start (the Go runtime and the BPF object files); 23 threads |
| Server CPU, 30 s of 200 req/s (both modes) | 235, 267, 246 ticks without OBI (three runs); 309 with OBI: about +20 to +25% |
| Client p50, keep-alive | 0.34 to 0.39 ms without; 0.71 ms with (p99 1.6 to 1.9 -> 2.4 ms) |
| Client p50, new connection each time | 0.75 to 1.86 ms without; 1.67 ms with (inside the spread of the baselines) |

The extra latency is a few tenths of a millisecond for a request that costs 0.4 ms in this server, so the relative number is large and
the absolute one small; a Go or nginx server would show different ratios. The first attempt, before I set `TCP_NODELAY` on the Python
server, was dominated by a 40 ms Nagle stall in both the baseline and OBI runs; ignore it. Memory grows with instances (one process
each): ten instances is about 1 to 2 GB of resident memory and about 9% of a core idle. That is the price of the PID-namespace scoping,
and the strongest argument for making it opt-in.

Cardinality: 5000 requests to distinct random paths (`/u/<12 letters>?q=<n>`) produced about 205 distinct `http.route` values before
OBI's route heuristic generalised to `/u/*`, so a guest can inflate the series count by a few hundred per process at most, and 5000
distinct `url.path` values in spans (trace volume is the real exposure: the 5000 requests made 7 MB of JSON, 10 MB protobuf at 1000 req/s).

## Q6. Security assessment

Guest-controlled bytes OBI parses as root-equivalent on the host:

- **Network payloads in the kernel and in user space.** The BPF programs parse HTTP/1 request lines and headers, HTTP/2 and gRPC frames
  (`obi_protocol_http2_grpc_*`, including a Huffman scan), and, when enabled, the wire protocols of PostgreSQL, MySQL, MSSQL, Redis, Kafka,
  MongoDB, Couchbase, Aerospike, DNS and the AI and GraphQL extractors in HTTP bodies. The programs are verified by the kernel;
  the Go side decodes what they pass up (method, path, status, SQL text if `db.query.text` is on).
- **Files and process data from `/proc/<pid>/`**: `exe` (an ELF the guest chose, parsed for symbols with Go's `debug/elf`), `environ`
  (the OTEL_* variables, above), `cmdline`, `maps`. For a Go or Java binary it parses build info and may attach to runtime functions.
- **Java:** OBI can inject an agent into JVMs (`OTEL_EBPF_JAVAAGENT_ENABLED`); this writes into the guest. I did not check its default; keep
  it off.
- Spans carry guest text (`url.path`, up to about 250 characters; it cut a 10 000 character path to 252), and `url.query` is exported by
  default in v1.0.1 (`q=999` appeared), so a token in a query string leaves the guest. Request headers are not captured by default
  (`track_request_headers: false`; no header value appeared in any span, but the one request that carried a fake `Authorization`
  header also had NUL bytes in its path and produced no span, so that is not a clean test). OBI has `sensitive_query_params` to obfuscate.
- Hostile-input run (a 10 KB path, 100 x 1 KB headers (answered 431), 200 KB of random bytes, a fake HTTP/2 preface plus random data, a
  malformed `traceparent`, a NUL and `0xff` bytes in the path, 5000 distinct paths): OBI stayed up, no errors but the two namespace ones,
  RSS 99 MB. A short fuzz, not a proof.

Hardening knobs seen: per-protocol switches (`extensions.obi.capture.instrumentation.<proto>.enabled.{traces,metrics}`, v2; v1
`OTEL_EBPF_*` per feature), `OTEL_EBPF_BPF_BUFFER_SIZE_{HTTP,MYSQL,POSTGRES,MSSQL,KAFKA,TCP,AEROSPIKE}` (how much of a payload the
kernel part copies), `heuristic_sql_detect` (off), `track_request_headers` (off), `context_propagation` (off: it rewrites packets and needs
`CAP_NET_ADMIN`/`SYS_ADMIN`; keep off), `payload_extraction` (opt in), `sensitive_query_params`, `exclude_otel_instrumented_services`,
`OTEL_EBPF_ENFORCE_SYS_CAPS`. Not found: a switch to ignore the guest's `OTEL_*` environment, a way to turn off cloud-metadata
probing, or a static attribute that the guest cannot override.

**Not run:** TLS (OBI hooks OpenSSL and Go crypto/tls for plaintext), gRPC and SQL traffic, Go services (the Go tracer has its own
uprobes and wants `CAP_SYS_ADMIN` for propagation only), Node/Java/.NET, Config v2 under a real systemd unit, a real host
kernel other than the WSL one, a kernel where `perf_event_paranoid` is 3, an instance on a shared image.

## Q7. Virtual machines

Not tested (no VM was made). By construction host OBI cannot see inside an Incus VM: a VM's processes belong to the guest's kernel;
the host's uprobes and kprobes fire only for host-kernel tasks, and the host sees `qemu-system-*` and a tap or bridge port. The only
thing visible from the host is network traffic at L3 and L4 (OBI's separate network-metrics mode, per interface, bytes and flows
between addresses), no HTTP spans, and encrypted in practice. The OBI documentation does not mention VMs, tap interfaces or
network namespaces, so this is reasoning, not a quotation. For VMs the guest agent's own OTLP collector (observability-plugins) remains the route;
OBI could run *inside* a Linux VM, which is a separate question (it then needs those capabilities in the guest and we ship it there).

## Recommendation

**Yes, but only confined, per instance, and never trusted for names.** Concretely, if we build it:

1. A plugin or a host unit `wei-obi@<environment>/<machine>`: started by weid (not by the guest, not by the machine's own agent),
   in the instance's PID namespace (`nsenter -p` plus a private `/proc`), then `setpriv`-dropped to a dedicated unprivileged user with the
   six capabilities and `OTEL_EBPF_ENFORCE_SYS_CAPS=1`, a read-only root, and no network except one Unix socket to weid.
   Opt-in per machine (a switch beside the telemetry collector), refused with a reason for VMs ("OBI sees containers only").
2. Config: only the protocols we need switched on (HTTP and gRPC first; SQL, Redis, Kafka and the AI extractors off), BPF buffer sizes
   at their defaults or smaller, `url.query` and header capture off or obfuscated, Java agent off, `sensitive_query_params` extended,
   no cloud metadata detection if a knob appears (else block egress of 169.254.169.254).
3. Attribution by the socket: weid's router stamps `wei.environment` and `wei.machine` itself and drops the guest-chosen resource attributes
   (`k8s.*`, `deployment.*`, `wei.*`, `host.*`); `service.name` stays only as the guest's label, shown as such.
4. Treat OBI's output as what the guest says about itself, as with the collector: a guest can already lie about its own traffic;
   what must not be possible is lying as someone else.
5. Say in the docs that the OBI process can read the whole host while it runs, so it is for developer machines and a deliberate choice,
   not default.

What would change this: OBI gaining a cgroup or PID-namespace selector and a host-set, non-overridable resource (then one OBI per host,
which costs a tenth of the memory); a way to ignore the guest's environment. Both are worth an upstream issue. Until then the
guest-side collector plus the guest agent stays the cheaper, safer default and OBI is the zero-code option for unmodified
containers. If the owner prefers not to run any host-root-equivalent parser of guest bytes, the answer is **no**: the same data
is obtainable from inside the guest by an unprivileged OBI (or an OTel auto-instrumentation) that weid ships into the instance, with
the guest's own kernel privileges (a root process in an unprivileged container cannot load these BPF programs, so this is not
available for containers without `security.*` changes; for VMs it is).

## Evidence kept

Commands, scripts and outputs were run from a scratch directory outside the repository and are not stored; the numbers above are copied
from them. Everything created on the host (the container, its cached image, `/root/obispike`, temporary files) was deleted;
`incus list -c ns -f csv` and `incus image list -c f -f csv` matched the lists taken before; `bpftool prog list` showed 128 programs
before and after, and `uprobe_events`/`kprobe_events` were empty.
