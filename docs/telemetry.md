# Traces, metrics and logs of applications

An application in a machine that uses OpenTelemetry can send its **logs, traces and metrics** to the machine's guest agent,
and the daemon keeps them next to the machine's journal logs. You read them from the command line or the API. **It is off
for every machine until you turn it on**, because what applications send can hold secrets (a URL with a token, a query
with a customer's name).

What it takes: the log store (the package `wei-logs`, see [logs.md](logs.md#the-store-package)), because
telemetry is kept there, and a Linux machine with the guest agent that comes with this version. Windows machines say
"unsupported" for now, and so does an agent from before this feature (restart the machine's agent by rebuilding or
upgrading the machine's tools).

## Turning it on

```
wei observe telemetry --on web       # from now on
wei observe telemetry --off web      # stop listening; what was kept stays
wei observe telemetry --forget web   # forget your choice: the Vagrantfile's value, or off
wei observe telemetry web            # how it goes
```

or in the Vagrantfile, in the provider block:

```ruby
config.vm.provider :incus do |i|
  i.telemetry = true
end
```

It follows the same rules as `logs`: your choice wins over the Vagrantfile, which wins over off; an `up` of a Vagrantfile that
says `telemetry` puts that value in force and forgets your choice. One switch covers all three signals.

## What an application does

While it is on and the machine runs, the agent listens for **OTLP over HTTP** on the machine's own loopback address,
`127.0.0.1:4318` (and `[::1]:4318` when the machine has IPv6). Nothing listens when it is off, and the port is not
reachable from outside the machine. The paths are the standard ones: `/v1/logs`, `/v1/traces` and `/v1/metrics`, with
bodies in protobuf (`application/x-protobuf`) or JSON (`application/json`), optionally gzip.

Most OpenTelemetry SDKs take it from the environment, so in the machine:

```
export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
```

`wei` does not set these for you yet (that is planned); an SDK's default for the HTTP form is already this
address. The gRPC form (port 4317) is not supported: use `http/protobuf` or `http/json`.

A quick try, with curl, from inside the machine:

```
curl -s -XPOST http://127.0.0.1:4318/v1/logs -H 'Content-Type: application/json' -d '{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"demo"}}]},"scopeLogs":[{"logRecords":[{"severityNumber":9,"body":{"stringValue":"hello"}}]}]}]}'
```

Answers are the standard ones: 200 with an empty body (`{}` for JSON), 400 for a body that is not gzip when it says it is, 404 for another path,
405 for another method, 413 above 2 MiB (4 MiB after gzip is undone), 415 for another content type, 429 when the rate limit
is reached and 503 when the daemon is behind (an SDK retries those). The agent does not read what is inside a body: one that is not valid OTLP gets 200 and is counted as `invalid` by the daemon (`observe telemetry` shows it).

## Reading it

```
wei observe traces web                      # newest first
wei observe traces --errors -s shop web     # only traces with an error, of one service
wei observe traces --trace 0123...cdef web  # one trace as a waterfall
wei observe logs --trace 0123...cdef web    # the log records written inside it
wei observe logs --source otlp web          # only what applications sent, not the journal
wei observe metrics web                     # the names
wei observe metrics --name http.server.duration --since 1h --step 1m -l service.name=shop web
```

`--json` on `traces` and `metrics` gives the API's answer. The API is `GET /api/v1/environments/{env}/machines/{machine}/telemetry/...`
(`status`, `settings`, `traces`, `traces/{trace}`, `metrics`, `metrics/range`); the log records are the logs API's, with
`source`, `trace_id` and `span_id`.

The machine's logs from OTLP are in the same list as the journal's: `unit` is the application's `service.name`, and its
attributes are in `fields`. Text from a machine is shown as text, with control characters made visible, as in
[logs.md](logs.md#text-from-a-machine-is-shown-as-text).

## In the web page

The machine's **Telemetry** tab shows what applications in the machine sent. Logs from OTLP are not in this tab: they are in
the **Logs** tab, in the same list as the journal's ([logs.md](logs.md#in-the-web-page)).

![The Telemetry tab of a machine with telemetry off: the switch, the explanation, who set it, and the two variables to export in the machine.](images/web-ui/telemetry-setup.png)

*The Telemetry tab while it is off: what switching on does, and how to point an application at it.*

**The switch** **Take this machine's telemetry** is the one switch of `observe telemetry --on` and `telemetry` in the
Vagrantfile, with the same rules: the page says whether the setting is **a person's**, **the project's** or **nobody's**, and
**Forget this choice** goes back to the project's value, or to off. **Settings** (open while it is off, folded once it is on)
says what switching on does and that what applications send can hold secrets; it shows the address the agent listens on, the
two `OTEL_*` variables to export in the machine with a **Copy** button, how many requests, log records, spans and points have
arrived and when the last did, what the limits left out ("12 requests came too fast and were refused", "41 attributes were left
out"), and the limits themselves. A line under the switch says how it goes: **Listening**, **Waiting for the machine** (it is
stopped, or its agent can't be reached), a **failing** port with the reason, or **not supported** (a Windows machine, an agent
older than this feature, a log store that keeps no traces): then the switch is disabled and nothing can be done here.

The tab has two views, **Traces** and **Metrics**; the view, the filters and the trace or metric you are looking at are in
the address, so that you can send them to somebody.

### Traces

![The traces of a machine, newest first, with filters for the service, the span name, errors, duration and time.](images/web-ui/telemetry-traces.png)

*Traces, newest first, with the filters above them.*

The list shows, for each trace, when it began, the name of its first span, its service, how long it took (with a bar in
proportion to the longest on the page), its number of spans and its errors, in words as well as colour. The filters are the
**service** (what a span's `service.name` is), a text that a **span name contains**, **only traces with an error**, **at least**
a duration in milliseconds, and the **time** it began (the last 15 minutes to 7 days, or from a time to a time). **Older traces**
asks for the next page; the page asks for the newest again every ten seconds while you have not asked for older ones.

A trace opens as a **waterfall**:

![One trace as a waterfall: spans as a tree with bars on a time axis, the failing ones marked, and the details of one span beside it.](images/web-ui/telemetry-trace.png)

*A trace: its spans as a tree on a time axis, and the details of the span that was chosen.*

- each row is a span, indented under its parent, with its service and a bar from where it began to where it ended, with its
  duration. A span whose status is error has a **!** and a hatched bar, so that it shows without colours. **▾** folds what is
  under a span; the arrow keys move between spans;
- a span whose parent is not in the trace (the parent never ended, or was not kept) is marked **parent missing** and is shown
  as a root of its own; a trace that is very deep is indented to a point, then shows its depth as a number;
- a span opens in a panel beside the waterfall (below it on a narrow window): status and message, kind, when it began and how
  long it lasted, the span and its parent, its attributes, its events with theirs, the resource's attributes, and, apart,
  the ones the **daemon added** (`wei.*`: those are the daemon's word, not the application's);
- **Log lines of this trace** goes to the Logs tab filtered by the trace, and a log line that has a trace has **Open the trace**
  and **Only this trace**.

### Metrics

![The metrics an application sent, and a histogram's mean over an hour, one line for each route.](images/web-ui/telemetry-metrics.png)

*Metrics: the names, and the chart of the one chosen.*

The list has each metric's name, kind (gauge, sum or histogram), unit and number of series; **Find a metric** narrows it.
Choosing one draws its series over 15 minutes to 7 days, asked again every 15 seconds while the page is shown:

- one line for each series (the labels that tell it apart are its name; a label that every series has is not repeated).
  Where an application sent nothing for a step or more the line **stops and begins again**: a gap is a gap, never a line across
  it. A gauge and a sum are drawn as the application sent them (a counter that adds up is a rising line);
- a **histogram** is drawn as its **mean**: the daemon keeps the mean and the number of observations for each point, not the
  buckets, so there are no percentiles. The observations are in the readout and in the table;
- pointing at the chart, or the arrow keys, read the figures at a time; **Table** lists the last figure of each series;
- **Only series with `key=value`** (or **only** next to a series) narrows to the series that have a label.

### Text from a machine

Everything in this tab was written by applications in the machine and is shown as text: markup is not read, control
characters, escape sequences and direction overrides are made visible as marks like `‹ESC›`, nothing is made into a link, and a
value that has the daemon's length limit (1 KiB, or 256 bytes for a name) says it was probably cut there.

### AI clients

The page for [AI clients](mcp.md) offers **Observation** when you make a token: it lets the client read the machines' logs,
traces and metrics, and says in one line that these often hold secrets.

## What the daemon does to it

The agent in the machine does not look into what it takes; the daemon decodes and checks it, because a machine is not
trusted:

- **Where it came from is the daemon's to say.** Every resource gets `wei.environment` and
  `wei.machine`. Attributes whose key starts with `wei.` that an application sent are removed.
  Other attributes, such as `host.name` or `service.instance.id`, are what the application said and are kept as data.
- **Time.** A span, log record or point whose time is more than a minute ahead of the host's, or older than the retention,
  is given the time it arrived, and carries `wei.time_skewed` and `wei.original_time_unix_nano`.
- **Limits.** At most 32 attributes for a resource, span, log or point (keys up to 128 bytes, values up to 1 KiB), names up to
  256 characters, 32 events and 32 links for a span, 256 buckets for a histogram, 10,000 items for a request, and 1,000 series for
  a machine. Exemplars and descriptions are dropped, and points that are not finite numbers are dropped.
- **Rates.** About 2,000 items a second (a burst of 10,000) and 1 MiB a second (a burst of 8 MiB) for a machine. The agent
  answers 429 beyond them.

What was left out is counted: `observe telemetry web` says how many requests, items and attributes, since the daemon began.

## AI clients

A token with `--allow observe` lets an AI client search traces, read a trace with the log lines written inside it, query
metrics and read logs and usage, without a terminal: see [mcp.md](mcp.md#observing-logs-traces-metrics-and-usage).

## How long it is kept

Telemetry has the retention and the room of logs: it is in the same per-machine database, so the `logs` limits
([logs.md](logs.md#how-long-it-is-kept)) hold for all three signals together, and a machine that sends a lot can fill its share.
`observe logs --delete web` deletes everything of the machine, its traces and metrics too. Turning telemetry off keeps
what was kept.

## Where it can't work

- A machine that is stopped, or whose agent can't be reached: `waiting`.
- A Windows machine, an agent older than this, or a log store that is too old to keep traces: `unsupported`.
- Something else already holds port 4318 in the machine: `failing`, with the reason. Only one program can listen there.
- Applications that send somewhere other than loopback of the machine, or by gRPC: not supported.
