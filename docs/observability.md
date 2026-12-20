# Observability

The daemon can show what a machine uses and what it logs, with nothing to install in the machine beyond the guest agent that `up`
puts there. There are two parts. They are separate, and only the first is on by itself.

| | Usage | Logs |
|---|---|---|
| What | Processors, memory, network, disk traffic and disk space of a machine | What a machine wrote to its journal |
| On by default | Yes (`metrics.disabled` turns it off) | **No**: off for every machine until you turn it on |
| Where it comes from | Incus, one request for all machines; nothing runs in the machine | The guest agent reads the journal (`journalctl`) and sends it to the daemon |
| How long it is kept | In the daemon's memory: every 15 seconds for the last hour, and a figure for each minute for the last 24 hours. Lost when the daemon restarts. | In the environment's log store (the plugin `imbh`): 7 days and 512 MiB for all machines by default |
| Needs | Nothing | The plugin `imbh` turned on in the environment ([logs.md](logs.md#the-log-store)) |
| Where you see it | The **Usage** section of a machine's Overview, and the latest figures in an environment's list | The machine's **Logs** tab, and `wei observe logs` |
| API | `GET /environments/{env}/machines/{machine}/metrics`, `GET /environments/{env}/metrics` | `/environments/{env}/machines/{machine}/logs` (with `/follow`, `/status` and `/settings`), `GET /environments/{env}/logs/status` |
| Details | [usage.md](usage.md) | [logs.md](logs.md) |

`wei observe` is the command for the logs: `observe logs` searches and follows them and turns them on and off, and
`observe status` says whether they are on and what is kept. Usage has no command; it is in the web UI and the API.

## Things to know

- **A missing figure is not a zero.** A stopped machine, a missed sample or a restarted counter shows as a gap, and so does a figure
  that Incus does not give for that kind of machine.
- **Logs can hold secrets**, which is why they are off until you ask. Everyone who can sign in to the web UI can read them.
  Destroying a machine deletes its logs. Windows machines have no logs yet.
- **What a machine writes is untrusted.** The daemon limits how much it takes from one machine, and shows control characters as
  marks, so that a machine cannot rewrite your screen.
- **The cost is small.** With many machines the sampler takes longer, so that Incus spends the same small share of a
  processor on it (`metrics.interval_seconds`); a machine whose logs are off costs nothing.
- **Operations are marked** on the usage charts, so you can see what was done to a machine when its figures changed. The output of
  operations themselves is the **Operations** tab of the machine's page; it is not a machine log.

- **Traces, metrics and logs of applications.** An application in a machine that speaks OpenTelemetry (OTLP over HTTP) can
  send them to `127.0.0.1:4318` in the machine, where the guest agent takes them in. They are kept beside the journal logs
  and read with `observe traces`, `observe metrics` and `observe logs`. Shells of the machine get the `OTEL_EXPORTER_OTLP_*`
  variables while it is on. Off until you turn it on:
  [telemetry.md](telemetry.md).
- **AI clients can investigate.** A token with the `observe` permission lets a client search traces and logs and read metrics and
  usage, without a terminal: [mcp.md](mcp.md#observing-logs-traces-metrics-and-usage).

## Not there yet

The gRPC form of OTLP, the `OTEL_*` variables for services (shells of the machine get them already), and Grafana or
forwarding to another backend are planned. The
command line and the API already read traces and metrics: see [telemetry.md](telemetry.md).

The settings are in [configuration.md](configuration.md) (`metrics.*`, `logs.*`).
