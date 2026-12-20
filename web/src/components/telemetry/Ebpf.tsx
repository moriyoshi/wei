import { createSignal, createUniqueId, Show } from "solid-js";
import { setTelemetryEbpf } from "../../api/telemetry";
import type { Environment, Machine, TelemetryEbpf, TelemetryStatus } from "../../api/types";
import { ebpfCantTurnOn, ebpfModeWords, ebpfOriginWords, ebpfSourceExplain, ebpfStateWords } from "../../lib/telemetry";
import { count } from "../../lib/words";
import { fullTimeOf } from "../../lib/logs";
import { ConfirmDialog, ErrorNotice } from "../Modal";
import { AppText } from "./Text";

/**
 * Tracing the machine's services with eBPF (OpenTelemetry eBPF Instrumentation, OBI), under telemetry's own switch: a second switch with the
 * same patterns (whose choice it is, "Forget this choice", the state in words with its reason). Turning it on asks first, because what it
 * records can hold secrets and, for a container, it runs on the host with the power to read the host's memory. A person's off is always
 * possible; turning on is refused (and the switch is off with the reason beside it) while telemetry is off or the machine can't run it.
 * The reason is the daemon's, and may hold text from the machine: it is shown as text.
 */
export function EbpfTracing(p: {
  env: Environment;
  m: Machine;
  s: TelemetryStatus;
  e: TelemetryEbpf;
  onStatus: (s: TelemetryStatus) => void;
}) {
  const ids = createUniqueId();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [asking, setAsking] = createSignal(false);
  const on = () => p.e.enabled;
  const cant = () => ebpfCantTurnOn(p.s.enabled, p.e);
  const state = () => ebpfStateWords(p.e);
  const container = () => p.m.type === "container";

  async function change(enabled: boolean | null) {
    setBusy(true);
    setError(undefined);
    try {
      p.onStatus(await setTelemetryEbpf(p.env.name, p.m.name, enabled));
    } catch (e) {
      if (!asking()) setError(e); // the dialog shows its own
      throw e;
    } finally {
      setBusy(false);
    }
  }
  const quietly = (enabled: boolean | null) => void change(enabled).catch(() => {});

  return (
    <section class="well ebpf" aria-labelledby={`${ids}-h`} data-testid="ebpf">
      <h3 id={`${ids}-h`} class="section-title">
        eBPF tracing
      </h3>
      <div class="row loose">
        <button
          type="button"
          role="switch"
          class="switch"
          aria-checked={on()}
          aria-describedby={`${ids}-explain ${ids}-state${cant() ? ` ${ids}-cant` : ""} ${ids}-source`}
          disabled={busy() || (!on() && cant() !== undefined)}
          onClick={() => (on() ? quietly(false) : (setError(undefined), setAsking(true)))}
        >
          <span class="switch-knob" aria-hidden="true" />
          <span>Trace this machine's services (eBPF)</span>
          <span class="switch-state" aria-hidden="true">
            {on() ? "on" : "off"}
          </span>
        </button>
        <span class="hint" data-testid="ebpf-origin">
          {ebpfOriginWords(p.e)}
        </span>
      </div>
      <p id={`${ids}-explain`} class="hint lead">
        Switching this on lets the daemon watch the HTTP and gRPC services of this machine, without changing them, and
        keep their traces and metrics with the machine's telemetry. What it records (URLs with their query strings, for
        one) can hold secrets, so it asks first.
      </p>
      <Show when={!on() && cant()}>
        <p id={`${ids}-cant`} class="note info compact" data-testid="ebpf-cant">
          {cant()}
        </p>
      </Show>
      <p id={`${ids}-source`} class="hint">
        <span data-testid="ebpf-source">{ebpfSourceExplain(p.e)}</span>
        <Show when={p.e.source === "person"}>
          {" "}
          <button type="button" class="link-btn" disabled={busy()} onClick={() => quietly(null)}>
            Forget this choice
          </button>{" "}
          to go back to what the project says, or to off.
        </Show>
        <Show when={p.e.source === "project"}>
          {" "}
          Your choice here stays until the next <span class="mono">up</span> of a Vagrantfile that says it.
        </Show>
      </p>
      <p
        id={`${ids}-state`}
        class={`note compact ${state().tone === "plain" ? "" : state().tone}`}
        role="status"
        aria-label="State of the eBPF tracing"
        data-testid="ebpf-state"
      >
        <span data-testid="ebpf-state-head">{state().head}</span>
        <Show when={on() && p.e.reason}>
          {" "}
          <span data-testid="ebpf-reason">
            <AppText text={p.e.reason} max={400} />
          </span>
        </Show>
        <Show when={on() && ebpfModeWords(p.e.mode)}>
          {(w) => (
            <>
              {" "}
              <span data-testid="ebpf-mode">{w()}</span>
            </>
          )}
        </Show>
        <Show when={p.e.version}>
          {" "}
          OBI{" "}
          <span class="mono" data-testid="ebpf-version">
            {p.e.version}
          </span>
          .
        </Show>
        <Show when={on() && p.e.state !== "off" && p.e.restarts !== undefined}>
          {" "}
          <span data-testid="ebpf-restarts">
            {p.e.restarts === 0 ? "Not restarted." : `Restarted ${count(p.e.restarts!, "time")}.`}
          </span>
        </Show>
        <Show when={p.e.state === "tracing" && p.e.since}> Since {fullTimeOf(p.e.since!)}.</Show>
      </p>
      <Show when={error() && !asking()}>
        <ErrorNotice error={error()} />
      </Show>
      <ConfirmDialog
        open={asking()}
        onClose={() => setAsking(false)}
        title="Trace this machine's services?"
        confirmLabel="Trace its services"
        busyWord="Turning on..."
        onConfirm={() => change(true)}
      >
        <p>
          It reads the traffic of the HTTP and gRPC services in <span class="mono">{p.m.name}</span>. What it records,
          such as URLs with their query strings, can contain secrets, and everyone who can sign in to this page can read
          it.
        </p>
        <Show
          when={container()}
          fallback={
            <p>
              It runs inside the machine, as root, started by the guest agent, and can read everything in the machine.
              It costs about 100 MB of memory and 1% of a core there.
            </p>
          }
        >
          <p>
            It runs on the host, with the ability to read the host's memory while it runs. For a development machine
            that is a deliberate choice. It costs about 100 MB of memory and 1% of a core for each traced container.
          </p>
        </Show>
        <p>
          The names in what it reports (<span class="mono">service.name</span>) are the machine's word, not ours.
        </p>
      </ConfirmDialog>
    </section>
  );
}
