import { For, Show } from "solid-js";
import { useSpec } from "../../api/queries";
import type { Environment, Machine, MachineSpec } from "../../api/types";
import { EnvSource } from "../../components/EnvSource";
import { Loading, Notice, Time } from "../../components/ui";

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

/** Read-only view of the last spec the CLI sent. Secrets arrive masked from the daemon. */
export function Configuration(p: { env: Environment; m: Machine }) {
  const spec = useSpec(() => p.env.name);
  const ms = () => spec.data?.machines.find((x) => x.name === p.m.name);
  return (
    <div class="stack">
      <Show
        when={p.env.project_path}
        fallback={
          <Notice tone="info">
            This machine was launched from box <span class="mono">{p.env.launched_from}</span>{" "}
            <Time iso={p.env.spec_updated_at} />, without a project. This is the spec it was made from.
          </Notice>
        }
      >
        <Notice tone="info">
          This is the spec the CLI sent <Time iso={p.env.spec_updated_at} />. Change the Vagrantfile and run the CLI to
          change it.
        </Notice>
      </Show>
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
                <dt>Box</dt>
                <dd class="mono">
                  {s().box}
                  {s().box_version ? ` ${s().box_version}` : ""}
                </dd>
                <dt>Type</dt>
                <dd>{s().type ?? "container"}</dd>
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
            <Show when={s().synced_folders?.length}>
              <section class="card" aria-labelledby="cfg-fold">
                <h2 id="cfg-fold" class="card-head section-title">
                  Synced folders
                </h2>
                <ul class="card-body plain-list">
                  <For each={s().synced_folders}>
                    {(f) => (
                      <li class="mono">
                        {f.host} to {f.guest}
                        {f.read_only ? " (read only)" : ""}
                        {f.optional ? " (optional)" : ""}
                      </li>
                    )}
                  </For>
                </ul>
              </section>
            </Show>
            <Show when={s().provisioners?.length}>
              <section class="card" aria-labelledby="cfg-prov">
                <h2 id="cfg-prov" class="card-head section-title">
                  Provisioners
                </h2>
                <div class="card-body stack">
                  <For each={s().provisioners}>
                    {(pr) => (
                      <details>
                        <summary>
                          <span class="mono">{pr.name}</span>{" "}
                          <span class="muted">
                            {pr.type.replace("_", " ")}, runs {pr.run ?? "once"}
                          </span>
                        </summary>
                        <Show when={pr.type === "shell"}>
                          <pre class="cmd">{(pr as { script: string }).script}</pre>
                        </Show>
                        <Show when={pr.type === "file"}>
                          <p class="mono m-0">to {(pr as { destination: string }).destination}</p>
                        </Show>
                        <Show when={pr.type === "ansible_local"}>
                          <p class="mono m-0">playbook {(pr as { playbook: string }).playbook}</p>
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
                    {([k, v]) => (
                      <>
                        <dt class="mono">{k}</dt>
                        <dd class="mono">{v}</dd>
                      </>
                    )}
                  </For>
                </dl>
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
    </div>
  );
}
