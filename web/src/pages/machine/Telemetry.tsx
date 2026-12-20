import { createMemo, createSignal, createUniqueId, Match, Show, Switch } from "solid-js";
import { A, useSearchParams } from "@solidjs/router";
import { describeError } from "../../api/client";
import { noTelemetry, setTelemetry, useTelemetryStatus } from "../../api/telemetry";
import { Metrics } from "../../components/telemetry/Metrics";
import { TraceView } from "../../components/telemetry/TraceView";
import { Traces } from "../../components/telemetry/Traces";
import { CodeBlock } from "../../components/CodeBlock";
import { ErrorNotice } from "../../components/Modal";
import { Loading, Notice } from "../../components/ui";
import type { Environment, Machine, TelemetryStatus } from "../../api/types";
import { fullTimeOf } from "../../lib/logs";
import {
  isMetricRange,
  isTraceId,
  kib,
  originWords,
  OTEL_EXPORT,
  sourceExplain,
  takenWords,
  telemetryDroppedWords,
  labelsFromAddress,
  traceFiltersFrom,
  traceFiltersToParams,
  type MetricRange,
  type TraceFilters,
} from "../../lib/telemetry";

type View = "traces" | "metrics";
const one = (v: string | string[] | undefined) => (Array.isArray(v) ? v[0] : v) ?? "";

/**
 * What the applications in the machine send over OpenTelemetry: traces as waterfalls and metrics as charts (the logs they send are
 * in the Logs tab, with the journal's). Off by default, because what applications send can hold secrets: the switch comes with what
 * it does. The text of everything here is the applications' and is only ever shown as text.
 */
export default function Telemetry(p: { env: Environment; m: Machine }) {
  const status = useTelemetryStatus(
    () => p.env.name,
    () => p.m.name,
  );
  const st = () => status.q.data;
  const [sp, setSp] = useSearchParams();
  const sparams = sp as Record<string, string | string[] | undefined>;
  const view = (): View => (one(sparams.view) === "metrics" ? "metrics" : "traces");
  const traceId = () => (isTraceId(one(sparams.trace)) ? one(sparams.trace).toLowerCase() : undefined);
  const spanId = () => (/^[0-9a-fA-F]{16}$/.test(one(sparams.span)) ? one(sparams.span).toLowerCase() : undefined);
  const filters = createMemo(() => traceFiltersFrom(sparams));
  const labels = createMemo(() => labelsFromAddress(one(sparams.labels)));
  const set = (patch: Record<string, string | undefined>) => setSp(patch);
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [settingsPick, setSettingsPick] = createSignal<boolean>();
  const on = () => st()?.enabled === true;
  const settingsOpen = () => settingsPick() ?? !on();
  const ids = createUniqueId();
  const base = () => `/environments/${encodeURIComponent(p.env.name)}/machines/${encodeURIComponent(p.m.name)}`;

  async function change(enabled: boolean | null) {
    setBusy(true);
    setError(undefined);
    try {
      status.set(await setTelemetry(p.env.name, p.m.name, enabled));
      setSettingsPick(undefined);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  /** Data may be there while it is off (what was kept stays); there is something to read when it is on, or the daemon has taken some. */
  const readable = (s: TelemetryStatus) =>
    s.state !== "unsupported" && (s.enabled || (s.store_bytes ?? 0) > 0 || s.taken.requests > 0);
  const live = (s: TelemetryStatus) => s.enabled && (s.state === "listening" || s.state === "waiting");

  return (
    <section class="card telemetry" aria-labelledby="telemetry-h">
      <header class="card-head log-head">
        <h2 id="telemetry-h" class="section-title">
          Telemetry
        </h2>
        <Show when={st()}>
          {(s) => (
            <>
              <button
                type="button"
                role="switch"
                class="log-switch"
                aria-checked={on()}
                aria-describedby={`${ids}-explain ${ids}-source`}
                disabled={busy() || s().state === "unsupported"}
                onClick={() => void change(!on())}
              >
                <span class="log-switch-knob" aria-hidden="true" />
                <span>Take this machine's telemetry</span>
                <span class="log-switch-state" aria-hidden="true">
                  {on() ? "on" : "off"}
                </span>
              </button>
              <span class="log-origin hint" data-testid="telemetry-origin">
                {originWords(s())}
              </span>
              <button
                type="button"
                class="btn small log-settings-btn"
                aria-expanded={settingsOpen()}
                aria-controls={`${ids}-settings`}
                onClick={() => setSettingsPick(!settingsOpen())}
              >
                Settings
              </button>
            </>
          )}
        </Show>
      </header>
      <div class="card-body logs-body stack">
        <Show
          when={st()}
          fallback={
            <Show when={status.q.isError} fallback={<Loading what="the telemetry settings" />}>
              <Show
                when={noTelemetry(status.q.error)}
                fallback={
                  <Notice tone="bad" role="alert">
                    Couldn't read the telemetry settings. {describeError(status.q.error)}{" "}
                    <button type="button" class="btn small" onClick={() => void status.q.refetch()}>
                      Try again
                    </button>
                  </Notice>
                }
              >
                <Notice tone="info">
                  This daemon doesn't take telemetry from machines, or its log store is too old to keep traces and
                  metrics. Install the current package wei-logs (see telemetry.md). Nothing can be turned on here until
                  then.
                </Notice>
              </Show>
            </Show>
          }
        >
          {(s) => (
            <>
              <div id={`${ids}-settings`} class="log-settings" hidden={!settingsOpen()}>
                <p id={`${ids}-explain`} class="m-0 log-explain">
                  Switching this on lets applications in this machine send their traces, metrics and logs
                  (OpenTelemetry) to a port that only the machine itself can reach; the daemon checks what arrives and
                  keeps it on the host with the machine's logs, for the same time and within the same room (7 days and
                  up to 512 MiB shared by every machine). Nothing is installed in the machine. What applications send
                  often holds secrets (a URL with a token, a query with a customer's name): everyone who can sign in to
                  this page can read it, so switch it on only where that is right.
                </p>
                <p id={`${ids}-source`} class="hint m-0">
                  <span data-testid="telemetry-source">{sourceExplain(s())}</span>
                  <Show when={s().source === "person"}>
                    {" "}
                    <button type="button" class="linklike" disabled={busy()} onClick={() => void change(null)}>
                      Forget this choice
                    </button>{" "}
                    to go back to what the project says, or to off.
                  </Show>
                  <Show when={s().source === "project"}>
                    {" "}
                    Your choice here stays until the next <span class="mono">up</span> of a Vagrantfile that says it.
                  </Show>
                </p>
                <Setup s={s()} />
                <Show when={s().enabled || s().taken.requests > 0}>
                  <p class="hint m-0" data-testid="telemetry-taken">
                    {takenWords(s())}
                    <Show when={s().last_at}> The last arrived at {fullTimeOf(s().last_at!)}.</Show>
                    <Show when={(s().store_bytes ?? 0) > 0}>
                      {" "}
                      {kib(s().store_bytes!)} of the machine's database are in use (logs, traces and metrics together).
                    </Show>
                  </p>
                </Show>
                <Limits s={s()} />
                <Show when={error()}>
                  <ErrorNotice error={error()} />
                </Show>
              </div>

              <StateNotice s={s()} onRetry={() => void status.q.refetch()} />

              <Show when={readable(s())}>
                <div class="telemetry-views">
                  <div class="usage-range" role="group" aria-label="What to look at">
                    <button
                      type="button"
                      class="btn small"
                      aria-pressed={view() === "traces"}
                      onClick={() => set({ view: undefined, trace: undefined, span: undefined })}
                    >
                      Traces
                    </button>
                    <button
                      type="button"
                      class="btn small"
                      aria-pressed={view() === "metrics"}
                      onClick={() => set({ view: "metrics", trace: undefined, span: undefined })}
                    >
                      Metrics
                    </button>
                  </div>
                  <span class="hint">
                    Log lines that applications send are in the <A href={`${base()}/logs?source=otlp`}>Logs tab</A>,
                    with the journal's.
                  </span>
                </div>
                <Switch>
                  <Match when={view() === "traces" && traceId()}>
                    {(_) => (
                      <TraceView
                        env={p.env.name}
                        machine={p.m.name}
                        id={traceId()!}
                        span={spanId()}
                        onSpan={(id) => set({ span: id })}
                        onBack={() => set({ trace: undefined, span: undefined })}
                        logsHref={`${base()}/logs?trace=${traceId()}`}
                      />
                    )}
                  </Match>
                  <Match when={view() === "traces"}>
                    <Traces
                      env={p.env.name}
                      machine={p.m.name}
                      filters={filters()}
                      onFilters={(f: TraceFilters) =>
                        setSp({ ...(traceFiltersToParams(f) as Record<string, string | undefined>) })
                      }
                      onOpen={(id) => set({ trace: id, span: undefined })}
                      live={live(s())}
                    />
                  </Match>
                  <Match when={view() === "metrics"}>
                    <Metrics
                      env={p.env.name}
                      machine={p.m.name}
                      metric={one(sparams.metric) || undefined}
                      range={one(sparams.mrange) || undefined}
                      labels={labels()}
                      onMetric={(name) => set({ metric: name, labels: undefined })}
                      onRange={(r: MetricRange) => set({ mrange: isMetricRange(r) && r !== "1h" ? r : undefined })}
                      onLabels={(l) => set({ labels: l.length ? JSON.stringify(l) : undefined })}
                      live={live(s())}
                    />
                  </Match>
                </Switch>
              </Show>
            </>
          )}
        </Show>
      </div>
    </section>
  );
}

/** How to point an application at it: the variables to export, as telemetry.md says. */
function Setup(p: { s: TelemetryStatus }) {
  return (
    <div class="field telemetry-setup">
      <span class="label">Point an application at it</span>
      <p class="hint m-0">
        Inside the machine, the agent listens on{" "}
        <span class="mono" data-testid="telemetry-listen">
          {(p.s.listen?.length ? p.s.listen : ["127.0.0.1:4318"]).join(" and ")}
        </span>{" "}
        while this is on and the machine runs. It takes OTLP over HTTP (protobuf or JSON), not gRPC. Most OpenTelemetry
        SDKs read these variables:
      </p>
      <CodeBlock title="Export these in the machine, where the application starts" text={OTEL_EXPORT} />
      <p class="hint m-0">
        The machine is not set up for you: an SDK's default for the HTTP form is already this address.
      </p>
    </div>
  );
}

/** What the limits left out, in words, with the limits themselves. */
function Limits(p: { s: TelemetryStatus }) {
  const lost = () => telemetryDroppedWords(p.s.dropped);
  return (
    <>
      <Show when={lost().length > 0}>
        <p class="hint m-0" data-testid="telemetry-dropped">
          Since the daemon began to follow this machine: {lost().join("; ")}.
        </p>
      </Show>
      <details class="log-about">
        <summary>Limits</summary>
        <ul class="m-0 mt-2 pl-5 list-disc">
          <li>
            At most 2,000 items a second (a burst of 10,000) and 1 MiB a second (a burst of 8 MiB) for a machine; a
            request is at most 2 MiB.
          </li>
          <li>
            At most 32 attributes for a resource, span, log or point; keys up to 128 bytes, values up to 1 KiB, names up
            to 256 bytes; 32 events and links for a span; 256 buckets for a histogram.
          </li>
          <li>
            At most 1,000 series for a machine. Exemplars and descriptions are dropped. A time more than a minute ahead
            of the host, or older than the retention, is given the time it arrived.
          </li>
          <li>
            Where it came from is the daemon's to say: attributes starting with <span class="mono">wei.</span> that an
            application sent are removed.
          </li>
        </ul>
      </details>
    </>
  );
}

/** The states that need more than a few words, and what a person can do about each. */
function StateNotice(p: { s: TelemetryStatus; onRetry: () => void }) {
  return (
    <>
      <Show when={p.s.state === "off"}>
        <p class="m-0 log-state-line" role="status" aria-label="State of the telemetry">
          Telemetry is off. Nothing is taken from this machine's applications.
          {(p.s.store_bytes ?? 0) > 0 ? " What was kept before is below." : ""}
        </p>
      </Show>
      <Show when={p.s.state === "listening"}>
        <p
          class="m-0 log-state-line ok"
          role="status"
          aria-label="State of the telemetry"
          data-testid="telemetry-state"
        >
          Listening on {(p.s.listen ?? ["127.0.0.1:4318"]).join(" and ")} in the machine.{" "}
          <Show when={p.s.taken.requests === 0}>Nothing has arrived yet.</Show>
        </p>
      </Show>
      <Show when={p.s.state === "waiting"}>
        <Notice tone="info" role="status" label="State of the telemetry">
          Waiting for the machine{p.s.reason ? `: ${p.s.reason}` : ""}. Nothing listens while it is stopped, or its
          agent can't be reached. Start it, and the agent listens by itself.
        </Notice>
      </Show>
      <Show when={p.s.state === "unsupported"}>
        <Notice tone="info" role="status" label="State of the telemetry">
          Telemetry is not supported for this machine{p.s.reason ? `: ${p.s.reason}` : ""}. Windows machines, a guest
          agent from before this feature, and a log store that keeps no traces or metrics all say this. Nothing is
          taken, and nothing can be done here.
        </Notice>
      </Show>
      <Show when={p.s.state === "failing"}>
        <Notice tone="bad" role="status" label="State of the telemetry">
          The agent can't listen{p.s.reason ? `: ${p.s.reason}` : ""}. Only one program can hold port 4318 in the
          machine. What was kept is below.{" "}
          <button type="button" class="btn small" onClick={p.onRetry}>
            Check again
          </button>
        </Notice>
      </Show>
    </>
  );
}
