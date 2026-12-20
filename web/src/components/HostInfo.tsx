import { createMemo, createUniqueId, For, Show } from "solid-js";
import { useEnvironments, useServer } from "../api/queries";
import { Loading, Notice } from "./ui";
import { bytes } from "../lib/format";

function Meter(p: { label: string; used: number; total: number }) {
  const uid = `meter-${createUniqueId()}`;
  const pct = () => (p.total > 0 ? Math.min(100, Math.round((p.used / p.total) * 100)) : 0);
  return (
    <div class="stack">
      <div class="row row-between">
        <span id={uid}>{p.label}</span>
        <span class="mono">
          {bytes(p.used)} of {bytes(p.total)} ({pct()}%)
        </span>
      </div>
      <div
        class="meter"
        role="meter"
        aria-labelledby={uid}
        aria-valuemin="0"
        aria-valuemax="100"
        aria-valuenow={pct()}
        aria-valuetext={`${pct()} percent used`}
      >
        <span class="meter-fill" style={{ width: `${pct()}%` }} />
      </div>
    </div>
  );
}

/** The guest agents of every machine, from the environment list (a query of its own: the host section never waits for it). */
function useAgents() {
  const envs = useEnvironments();
  return createMemo(() =>
    (envs.data ?? []).flatMap((e) =>
      e.machines.filter((m) => m.agent).map((m) => ({ env: e.name, name: m.name, ...m.agent! })),
    ),
  );
}

/** At the very top of the Overview: a warning if Incus isn't ready (the details are in the Host section under it). */
export function HostWarning() {
  const q = useServer();
  return (
    <Show when={q.data && !q.data.host.incus_ready}>
      <Notice tone="warn" role="status">
        Incus isn't ready yet. {q.data!.host.incus_error ?? "It is starting or being set up."} Actions stay off until it
        is.
      </Notice>
    </Show>
  );
}

/** The full host information: System, Resources and Guest agents. Its own section of the Overview, with its own loading and error state. */
export function HostDetails() {
  const q = useServer();
  const agents = useAgents();
  const outdated = () => agents().filter((a) => !a.current).length;
  return (
    <section id="host" class="host-details" aria-labelledby="h-host" tabindex="-1">
      <h2 id="h-host" class="section-label">
        Host <span class="host-sub">The machine that runs Incus and the daemon</span>
      </h2>
      <Show when={q.isError}>
        <Notice tone="bad" role="alert">
          Couldn't read host information. {q.error?.message}
        </Notice>
      </Show>
      <Show
        when={q.data}
        fallback={
          <Show when={!q.isError}>
            <Loading what="host information" />
          </Show>
        }
      >
        {(s) => (
          <div class="stack">
            <p class="host-head card" data-testid="host-head">
              <span class="host-fact">
                <span class="host-fact-k">Incus</span>
                <span class="mono">{s().host.incus_version}</span>
                <span class={`badge ${s().host.incus_ready ? "ok" : "warn"}`}>
                  {s().host.incus_ready ? "ready" : "not ready"}
                </span>
              </span>
              <span class="host-fact">
                <span class="host-fact-k">Daemon</span>
                <span class="mono">{s().version}</span>
              </span>
              <span class="host-fact">
                <span class="host-fact-k">Guest agents</span>
                <Show when={agents().length} fallback={<span class="muted">none yet</span>}>
                  <Show when={outdated()} fallback={<span class="badge ok">up to date</span>}>
                    <span class="badge warn">{outdated()} outdated</span>
                  </Show>
                </Show>
              </span>
            </p>
            <div class="grid-2">
              <section class="card" aria-labelledby="h-sys">
                <h3 id="h-sys" class="card-head section-title">
                  System
                </h3>
                <dl class="kv card-body">
                  <dt>Operating system</dt>
                  <dd>{s().host.os_name}</dd>
                  <dt>API version</dt>
                  <dd class="mono">{s().api_version}</dd>
                  <dt>CPUs</dt>
                  <dd>{s().host.cpus}</dd>
                  <dt>Virtual machines</dt>
                  <dd>{s().features.vm ? "Supported" : "Not available on this host"}</dd>
                  <dt>IncusOS API</dt>
                  <dd>{s().features.incusos_api ? "On" : "Off"}</dd>
                </dl>
              </section>
              <section class="card" aria-labelledby="h-res">
                <h3 id="h-res" class="card-head section-title">
                  Resources
                </h3>
                <div class="card-body stack">
                  <Meter label="Memory" used={s().host.memory_used_bytes} total={s().host.memory_total_bytes} />
                  <Show when={s().host.storage?.total_bytes}>
                    <Meter
                      label={`Storage (${s().host.storage?.pool ?? "pool"}, ${s().host.storage?.driver ?? ""})`}
                      used={s().host.storage!.used_bytes ?? 0}
                      total={s().host.storage!.total_bytes!}
                    />
                  </Show>
                </div>
              </section>
            </div>
            <section class="card" aria-labelledby="h-agents">
              <h3 id="h-agents" class="card-head section-title">
                Guest agents
              </h3>
              <Show when={agents().length} fallback={<p class="card-body muted m-0">No machine has an agent yet.</p>}>
                <div class="table-wrap">
                  <table class="t">
                    <thead>
                      <tr>
                        <th>Machine</th>
                        <th>Agent version</th>
                        <th>Status</th>
                      </tr>
                    </thead>
                    <tbody>
                      <For each={agents()}>
                        {(a) => (
                          <tr>
                            <td class="mono">
                              {a.env} / {a.name}
                            </td>
                            <td class="mono">{a.version}</td>
                            <td>
                              <span class={`badge ${a.current ? "ok" : "warn"}`}>
                                {a.current ? "up to date" : "outdated"}
                              </span>
                            </td>
                          </tr>
                        )}
                      </For>
                    </tbody>
                  </table>
                </div>
              </Show>
            </section>
          </div>
        )}
      </Show>
    </section>
  );
}
