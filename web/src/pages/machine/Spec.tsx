import { createSignal, For, Show } from "solid-js";
import { describeError } from "../../api/client";
import { decideIncusConfig } from "../../api/incuscfg";
import { useSpec } from "../../api/queries";
import type { Environment, Machine, MachineSpec } from "../../api/types";
import { EnvSource } from "../../components/EnvSource";
import { Badge, Loading, Notice } from "../../components/ui";
import { classWords, keyState } from "../../lib/incuscfg";
import { plain } from "../../lib/egress";

function NetworkLine(p: { n: NonNullable<MachineSpec["networks"]>[number] }) {
  return p.n.type === "forwarded_port" ? (
    <li class="mono">
      forwarded port: {p.n.host_ip ?? "default host"}:{p.n.host} to {p.n.guest}/{p.n.protocol ?? "tcp"}
      {p.n.auto_correct ? " (auto-correct)" : ""}
    </li>
  ) : (
    <li class="mono">
      private network: {p.n.ip ?? "DHCP"}/{p.n.prefix_length ?? 24}
      {p.n.auto_config === false ? " (not configured)" : ""}
    </li>
  );
}

/**
 * The spec, in the Overview: a read-only view of the last one the CLI sent, as a group below the live state. What the Overview's own cards
 * already say (type, box, folders, how each provisioner went) is not repeated: the cards here add what only the spec holds (the box's
 * version, sizes, networks, the provisioners' scripts, Incus options). Secrets arrive masked from the daemon.
 */
export function SpecSection(p: { env: Environment; m: Machine }) {
  const spec = useSpec(() => p.env.name);
  const [revoking, setRevoking] = createSignal("");
  const [revokeError, setRevokeError] = createSignal<unknown>();
  async function takeBack(key: string, value: string) {
    setRevoking(key);
    setRevokeError(undefined);
    try {
      await decideIncusConfig(p.env.name, p.m.name, "revoke", [{ key, value }]);
    } catch (e) {
      setRevokeError(e);
    } finally {
      setRevoking("");
    }
  }
  const ms = () => spec.data?.machines.find((x) => x.name === p.m.name);
  return (
    <section class="stack" aria-labelledby="cfg-spec">
      <h2 id="cfg-spec" class="group-title anchor-section">
        Spec
      </h2>
      <Notice tone="info">
        {p.env.project_path
          ? "This is the spec the CLI sent last. Change the Vagrantfile and run the CLI to change it."
          : "This machine was launched without a project: this is the spec it was made from."}
      </Notice>
      <Show when={spec.isLoading}>
        <Loading what="the spec" />
      </Show>
      <Show when={spec.isError}>
        <Notice tone="bad" role="alert">
          Couldn't load the spec. {spec.error?.message}
        </Notice>
      </Show>
      <Show when={spec.data && !ms()}>
        <Notice tone="warn">This machine isn't in the current spec.</Notice>
      </Show>
      <Show when={ms()}>
        {(s) => (
          <>
            <section class="card" aria-labelledby="cfg-main">
              <h2 id="cfg-main" class="card-head section-title">
                Machine
              </h2>
              <dl class="kv card-body">
                <Show when={s().box_version}>
                  <dt>Box version</dt>
                  <dd class="mono">{s().box_version}</dd>
                </Show>
                <Show when={s().hostname}>
                  <dt>Hostname</dt>
                  <dd class="mono">{s().hostname}</dd>
                </Show>
                <dt>Starts with the environment</dt>
                <dd>{s().autostart === false ? "No" : "Yes"}</dd>
                <dt>Primary</dt>
                <dd>{s().primary ? "Yes" : "No"}</dd>
                <Show when={s().cpus}>
                  <dt>CPUs</dt>
                  <dd>{s().cpus}</dd>
                </Show>
                <Show when={s().memory_mib}>
                  <dt>Memory</dt>
                  <dd>{s().memory_mib} MiB</dd>
                </Show>
                <Show when={s().disk_gib}>
                  <dt>Disk</dt>
                  <dd>{s().disk_gib} GiB</dd>
                </Show>
                <dt>Boot timeout</dt>
                <dd>{s().boot_timeout_seconds ?? 300} s</dd>
                <dt>SSH user</dt>
                <dd class="mono">{s().ssh?.user ?? "vagrant"}</dd>
              </dl>
            </section>
            <Show when={s().networks?.length}>
              <section class="card" aria-labelledby="cfg-net">
                <h2 id="cfg-net" class="card-head section-title">
                  Networks
                </h2>
                <ul class="card-body plain-list">
                  <For each={s().networks}>{(n) => <NetworkLine n={n} />}</For>
                </ul>
              </section>
            </Show>
            <Show when={s().provisioners?.length}>
              <section class="card" aria-labelledby="cfg-prov">
                <h2 id="cfg-prov" class="card-head section-title">
                  Provisioner scripts
                </h2>
                <div class="card-body stack">
                  <For each={s().provisioners}>
                    {(pr) => (
                      <details class="disclosure">
                        <summary>
                          <span class="mono">{pr.name}</span> <span class="muted">{pr.type.replace("_", " ")}</span>
                        </summary>
                        <Show when={pr.type === "shell"}>
                          <pre class="cmd">{(pr as { script: string }).script}</pre>
                        </Show>
                        <Show when={pr.type === "file"}>
                          <p class="mono">to {(pr as { destination: string }).destination}</p>
                        </Show>
                        <Show when={pr.type === "ansible_local"}>
                          <p class="mono">playbook {(pr as { playbook: string }).playbook}</p>
                        </Show>
                      </details>
                    )}
                  </For>
                </div>
              </section>
            </Show>
            <Show when={s().incus_config && Object.keys(s().incus_config!).length}>
              <section class="card" aria-labelledby="cfg-incus">
                <h2 id="cfg-incus" class="card-head section-title">
                  Incus options
                </h2>
                <dl class="kv card-body">
                  <For each={Object.entries(s().incus_config!)}>
                    {([k, v]) => {
                      const st = () => keyState(p.m.incus_config, k, v);
                      const held = () => p.m.incus_config?.held?.find((h) => h.key === k && h.value === v);
                      return (
                        <>
                          <dt class="mono">{k}</dt>
                          <dd>
                            <span class="mono">{v}</span>{" "}
                            <Show when={st() === "pending"}>
                              <Badge tone="warn" data-testid="incus-key-state">
                                Waiting for you: not applied
                              </Badge>
                            </Show>
                            <Show when={st() === "declined"}>
                              <Badge data-testid="incus-key-state">You declined: not applied</Badge>
                            </Show>
                            <Show when={st() === "allowed"}>
                              <Badge tone="ok" data-testid="incus-key-state">
                                Allowed by you
                              </Badge>{" "}
                              <button
                                type="button"
                                class="btn small"
                                disabled={revoking() === k}
                                onClick={() => void takeBack(k, v)}
                              >
                                Take back
                                <span class="sr-only"> {plain(k)}</span>
                              </button>
                            </Show>
                            <Show when={held()}>
                              {(h) => (
                                <p class="hint">
                                  {classWords(h().class)}: {plain(k)} {plain(h().reason)}.
                                  <Show when={h().state === "pending"}> The requests tray asks you.</Show>
                                </p>
                              )}
                            </Show>
                          </dd>
                        </>
                      );
                    }}
                  </For>
                </dl>
                <Show when={revokeError()}>
                  {(e) => (
                    <Notice tone="bad" role="alert" label="Error">
                      {describeError(e())}
                    </Notice>
                  )}
                </Show>
              </section>
            </Show>
          </>
        )}
      </Show>
      <Show when={spec.data}>
        <section class="card" aria-labelledby="cfg-env">
          <h2 id="cfg-env" class="card-head section-title">
            Environment
          </h2>
          <dl class="kv card-body">
            <dt>{p.env.project_path ? "Project folder" : "Source"}</dt>
            <dd>
              <EnvSource env={p.env} />
            </dd>
            {/* The owner matters only to synced folders; without any, the daemon stores its default. */}
            <Show when={spec.data!.owner && spec.data!.machines.some((m) => m.synced_folders?.length)}>
              <dt>Files owned by</dt>
              <dd class="mono">
                uid {spec.data!.owner!.uid}, gid {spec.data!.owner!.gid}
              </dd>
            </Show>
          </dl>
          <Show when={spec.data!.host_steps?.length}>
            <div class="card-body">
              <Notice tone="warn">
                These run only from the CLI, so this page skips them:
                <ul class="plain-list">
                  <For each={spec.data!.host_steps}>
                    {(h) => (
                      <li>
                        {h.machine ? <span class="mono">{h.machine}: </span> : null}
                        {h.description}
                      </li>
                    )}
                  </For>
                </ul>
              </Notice>
            </div>
          </Show>
        </section>
      </Show>
    </section>
  );
}
