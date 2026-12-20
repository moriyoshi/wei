import { createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useEnvironments } from "../api/queries";
import { useTailnet } from "../api/tailnet";
import type { TailnetEnvKey } from "../api/types";
import type { TailnetMachine } from "../api/types";
import {
  AuthKeyDialog,
  deviceName,
  ServiceCard,
  keyWords,
  LeaveDialog,
  Problems,
  RemoveKeyDialog,
  settingsText,
  TailnetBadge,
  TailnetSettingsDialog,
} from "../components/Tailnet";
import { defaultWords } from "../components/EnvTailnetMembers";
import { Loading, Notice, PageTitle, Time } from "../components/ui";

export function TailnetPage() {
  const q = useTailnet();
  const envs = useEnvironments();
  const [keyDialog, setKeyDialog] = createSignal(false);
  const [removeKey, setRemoveKey] = createSignal(false);
  const [envKey, setEnvKey] = createSignal<{ env: string; replacing: boolean }>();
  const [removeEnvKey, setRemoveEnvKey] = createSignal<string>();
  const [pick, setPick] = createSignal("");
  const [editing, setEditing] = createSignal<TailnetMachine>();
  const [leaving, setLeaving] = createSignal<TailnetMachine>();
  const machineExists = (m: TailnetMachine) =>
    envs.data?.some((e) => e.name === m.environment && e.machines.some((x) => x.name === m.machine));

  return (
    <>
      <div class="page-head">
        <PageTitle title="Tailnet" />
        <span class="page-sub">Machines as devices of your Tailscale network</span>
      </div>
      <Show when={q.isError}>
        <Notice tone="bad" role="alert">
          Couldn't read the tailnet. {q.error?.message}
        </Notice>
      </Show>
      <Show
        when={q.data}
        fallback={
          <Show when={!q.isError}>
            <Loading what="the tailnet" />
          </Show>
        }
      >
        {(o) => (
          <div class="stack">
            <ServiceCard o={o()} />
            <Show when={o().configured}>
              <section class="card" aria-labelledby="tn-host">
                <h2 id="tn-host" class="card-head section-title">
                  Host
                </h2>
                <div class="card-body stack">
                  <dl class="kv">
                    <dt>Host program</dt>
                    <dd>
                      <Show when={o().program.connected} fallback={<span class="badge warn">Not running</span>}>
                        <span class="badge ok">Connected</span>
                      </Show>
                      <Show when={o().program.last_seen && !o().program.connected}>
                        {" "}
                        <span class="muted">
                          last seen <Time iso={o().program.last_seen!} />
                        </span>
                      </Show>
                    </dd>
                    <dt>Tailnet</dt>
                    <dd>
                      <Show
                        when={o().tailnet}
                        fallback={<span class="muted">Not known until a machine has joined</span>}
                      >
                        <span class="mono" data-testid="tailnet-name">
                          {o().tailnet}
                        </span>
                      </Show>
                    </dd>
                    <dt>Auth key</dt>
                    <dd data-testid="key-status">
                      <Show when={o().auth_key_set} fallback={<span class="badge warn">None kept</span>}>
                        <span class="badge ok">Kept</span>
                      </Show>
                      <span class="muted"> It is never shown again after it is set.</span>
                    </dd>
                  </dl>
                  <div class="row">
                    <button type="button" class="btn" onClick={() => setKeyDialog(true)}>
                      {o().auth_key_set ? "Replace the key" : "Set the key"}
                    </button>
                    <Show when={o().auth_key_set}>
                      <button type="button" class="btn danger" onClick={() => setRemoveKey(true)}>
                        Remove the key
                      </button>
                    </Show>
                  </div>
                  <Show when={o().problems.length}>
                    <Notice tone="warn" role="status" label="What stops machines from joining">
                      <Problems problems={o().problems} />
                    </Notice>
                  </Show>
                </div>
              </section>
              <section class="card" aria-labelledby="tn-envkeys">
                <h2 id="tn-envkeys" class="card-head section-title">
                  Keys of environments
                </h2>
                <div class="card-body stack">
                  <p class="hint m-0">
                    An environment can have an auth key of its own: its machines join with it, and the others with the
                    host-wide key. Each environment may use a key of another tailnet; devices of different tailnets
                    can't reach each other. A key is used only when a machine joins.
                  </p>
                  <Show
                    when={o().environment_keys.length}
                    fallback={
                      <span class="muted" data-testid="no-env-keys">
                        No environment has a key of its own.
                      </span>
                    }
                  >
                    <div class="table-wrap">
                      <table class="t act-end">
                        <thead>
                          <tr>
                            <th>Environment</th>
                            <th>Key</th>
                            <th class="hide-sm">Tailnet</th>
                            <th>
                              <span class="sr-only">Actions</span>
                            </th>
                          </tr>
                        </thead>
                        <tbody>
                          <For each={o().environment_keys}>
                            {(k: TailnetEnvKey) => (
                              <tr>
                                <td>
                                  <A href={`/environments/${encodeURIComponent(k.environment)}`}>{k.environment}</A>
                                </td>
                                <td>
                                  <span class="badge ok">Kept</span>
                                  <Show when={k.ephemeral}>
                                    {" "}
                                    <span class="badge info">ephemeral</span>
                                  </Show>
                                  <Show when={!k.held}>
                                    {" "}
                                    <span class="badge warn">not held by the host program</span>
                                  </Show>
                                </td>
                                <td class="mono hide-sm">{k.tailnet ?? <span class="muted">-</span>}</td>
                                <td class="nowrap">
                                  <button
                                    type="button"
                                    class="btn small"
                                    aria-label={`Replace the key of ${k.environment}`}
                                    onClick={() => setEnvKey({ env: k.environment, replacing: true })}
                                  >
                                    Replace
                                  </button>{" "}
                                  <button
                                    type="button"
                                    class="btn small danger"
                                    aria-label={`Remove the key of ${k.environment}`}
                                    onClick={() => setRemoveEnvKey(k.environment)}
                                  >
                                    Remove
                                  </button>
                                </td>
                              </tr>
                            )}
                          </For>
                        </tbody>
                      </table>
                    </div>
                  </Show>
                  <div class="row">
                    <label class="inline-field">
                      <span>Give a key to</span>
                      <select
                        class="input"
                        value={pick()}
                        onChange={(e) => setPick(e.currentTarget.value)}
                        aria-label="Environment to give a key"
                      >
                        <option value="">choose an environment</option>
                        <For
                          each={(envs.data ?? []).filter(
                            (e) => !o().environment_keys.some((k) => k.environment === e.name),
                          )}
                        >
                          {(e) => <option value={e.name}>{e.name}</option>}
                        </For>
                      </select>
                    </label>
                    <button
                      type="button"
                      class="btn"
                      disabled={!pick()}
                      onClick={() => {
                        setEnvKey({ env: pick(), replacing: false });
                        setPick("");
                      }}
                    >
                      Set a key
                    </button>
                  </div>
                </div>
              </section>
              <section class="card" aria-labelledby="tn-defaults">
                <h2 id="tn-defaults" class="card-head section-title">
                  Machines made later
                </h2>
                <div class="card-body stack">
                  <p class="hint m-0">
                    An environment can put the machines that are added to it, or made again in it, on the tailnet by
                    themselves, with the settings it was given. Set it on the environment's page.
                  </p>
                  <Show
                    when={o().environment_defaults.length}
                    fallback={
                      <span class="muted" data-testid="no-env-defaults">
                        No environment does.
                      </span>
                    }
                  >
                    <ul class="plain-list" data-testid="env-defaults">
                      <For each={o().environment_defaults}>
                        {(d) => (
                          <li>
                            <A href={`/environments/${encodeURIComponent(d.environment)}#tailnet`}>{d.environment}</A>{" "}
                            <span class="muted">{defaultWords(d.settings)}</span>
                          </li>
                        )}
                      </For>
                    </ul>
                  </Show>
                </div>
              </section>
              <section class="card" aria-labelledby="tn-machines">
                <h2 id="tn-machines" class="card-head section-title">
                  Machines on the tailnet
                </h2>
                <Show
                  when={o().machines.length}
                  fallback={
                    <p class="card-body muted m-0">
                      No machine is on the tailnet. Open a machine and use its Tailnet section to put it there.
                    </p>
                  }
                >
                  <div class="table-wrap">
                    <table class="t act-end">
                      <thead>
                        <tr>
                          <th>Machine</th>
                          <th>Device</th>
                          <th>State</th>
                          <th class="hide-sm">Addresses</th>
                          <th class="hide-sm">Joined with</th>
                          <th class="hide-sm">Settings</th>
                          <th>
                            <span class="sr-only">Actions</span>
                          </th>
                        </tr>
                      </thead>
                      <tbody>
                        <For each={o().machines}>
                          {(m) => (
                            <tr>
                              <td>
                                <A
                                  href={`/environments/${encodeURIComponent(m.environment)}/machines/${encodeURIComponent(m.machine)}`}
                                >
                                  {m.environment} / {m.machine}
                                </A>
                              </td>
                              <td class="mono">
                                {deviceName(m) ?? <span class="muted">-</span>}
                                <Show when={m.assigned && m.node && m.assigned !== m.node}>
                                  {" "}
                                  <span class="muted">(asked for {m.node})</span>
                                </Show>
                              </td>
                              <td>
                                <TailnetBadge m={m} />
                                <Show when={m.message}>
                                  <div class="hint m-0">{m.message}</div>
                                </Show>
                              </td>
                              <td class="mono hide-sm">
                                {[m.ip4, m.ip6].filter(Boolean).join(", ") || <span class="muted">-</span>}
                              </td>
                              <td class="hide-sm">
                                {keyWords(m.key) ?? <span class="muted">-</span>}
                                <Show when={m.tailnet}>
                                  <div class="mono hint m-0">{m.tailnet}</div>
                                </Show>
                              </td>
                              <td class="hide-sm">
                                <ul class="plain-list">
                                  <For each={settingsText(m)}>{(t) => <li>{t}</li>}</For>
                                </ul>
                              </td>
                              <td class="nowrap">
                                <button
                                  type="button"
                                  class="btn small"
                                  disabled={!machineExists(m)}
                                  aria-label={`Settings: ${m.environment} / ${m.machine}`}
                                  onClick={() => setEditing(m)}
                                >
                                  Settings
                                </button>{" "}
                                <button
                                  type="button"
                                  class="btn small danger"
                                  aria-label={`Take off the tailnet: ${m.environment} / ${m.machine}`}
                                  onClick={() => setLeaving(m)}
                                >
                                  Take off
                                </button>
                              </td>
                            </tr>
                          )}
                        </For>
                      </tbody>
                    </table>
                  </div>
                </Show>
              </section>
              <AuthKeyDialog open={keyDialog()} onClose={() => setKeyDialog(false)} replacing={o().auth_key_set} />
              <RemoveKeyDialog open={removeKey()} onClose={() => setRemoveKey(false)} />
              <Show when={envKey()}>
                {(k) => (
                  <AuthKeyDialog open onClose={() => setEnvKey(undefined)} replacing={k().replacing} env={k().env} />
                )}
              </Show>
              <Show when={removeEnvKey()}>
                {(env) => <RemoveKeyDialog open onClose={() => setRemoveEnvKey(undefined)} env={env()} />}
              </Show>
              <Show when={editing()}>
                {(m) => (
                  <TailnetSettingsDialog
                    open
                    onClose={() => setEditing(undefined)}
                    env={m().environment}
                    machine={m().machine}
                    current={m()}
                  />
                )}
              </Show>
              <Show when={leaving()}>
                {(m) => (
                  <LeaveDialog open onClose={() => setLeaving(undefined)} env={m().environment} machine={m().machine} />
                )}
              </Show>
            </Show>
          </div>
        )}
      </Show>
    </>
  );
}
