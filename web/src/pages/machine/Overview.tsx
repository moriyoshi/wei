import { createSignal, For, lazy, onCleanup, onMount, Show, Suspense } from "solid-js";
import { A } from "@solidjs/router";
import { runMachineAction, reportAction } from "../../api/actions";
import { useRuleContext, useSSHConfig } from "../../api/queries";
import type { Environment, Machine } from "../../api/types";
import { CopyButton } from "../../components/CopyButton";
import { IconDownload } from "../../components/icons";
import { PortList } from "../../components/MachineParts";
import { Loading, ProvisionerStatus, StateBadge, Time } from "../../components/ui";
import { ConsoleSignIn } from "./ConsoleSignIn";
import { LogTab } from "./LogTab";
import { TailnetSection } from "./TailnetSection";
import { machineActions } from "../../lib/rules";

// The charts are drawn by code that most visits never need: it comes when the section is about to be seen.
const Usage = lazy(() => import("./Usage"));

/** True once the element has come within a screen of the viewport (at once where there is no IntersectionObserver). */
function useNear() {
  const [near, setNear] = createSignal(typeof IntersectionObserver === "undefined");
  let el: HTMLElement | undefined;
  onMount(() => {
    if (near() || !el) return;
    const io = new IntersectionObserver(
      (es) => {
        if (es.some((e) => e.isIntersecting)) {
          setNear(true);
          io.disconnect();
        }
      },
      { rootMargin: "100% 0px" },
    );
    io.observe(el);
    onCleanup(() => io.disconnect());
  });
  return [
    near,
    (e: HTMLElement) => {
      el = e;
    },
  ] as const;
}

function UsageSection(p: { env: Environment; m: Machine }) {
  const [near, ref] = useNear();
  return (
    <div id="usage" ref={ref} class="anchor-section">
      <Show
        when={near()}
        fallback={
          <section class="card usage" aria-labelledby="usage-h">
            <h2 id="usage-h" class="card-head section-title">
              Usage
            </h2>
            <div class="card-body usage-body">
              <Loading what="figures" />
            </div>
          </section>
        }
      >
        <Suspense
          fallback={
            <section class="card usage" aria-labelledby="usage-h">
              <h2 id="usage-h" class="card-head section-title">
                Usage
              </h2>
              <div class="card-body usage-body">
                <Loading what="the charts" />
              </div>
            </section>
          }
        >
          <Usage env={p.env} m={p.m} />
        </Suspense>
      </Show>
    </div>
  );
}

export function Overview(p: { env: Environment; m: Machine }) {
  return (
    <div class="stack">
      <div class="grid-2">
        <section class="card" aria-labelledby="ov-status">
          <h2 id="ov-status" class="card-head section-title">
            Status
          </h2>
          <dl class="kv card-body">
            <dt>State</dt>
            <dd>
              <StateBadge state={p.m.state} />
            </dd>
            <dt>Type</dt>
            <dd>{p.m.type}</dd>
            <dt>Box</dt>
            <dd class="mono">{p.m.box}</dd>
            <Show when={p.m.instance}>
              <dt>Incus instance</dt>
              <dd class="mono">{p.m.instance}</dd>
            </Show>
            <Show when={p.m.created_at}>
              <dt>Created</dt>
              <dd>
                <Time iso={p.m.created_at!} />
              </dd>
            </Show>
            <dt>Addresses</dt>
            <dd>
              <span class="mono">
                {p.m.addresses?.length ? p.m.addresses.join(", ") : <span class="muted">None yet</span>}
              </span>
              <Show when={p.m.addresses?.length && p.m.address_source === "dhcp-lease"}>
                <div class="hint m-0" data-testid="address-source">
                  from the DHCP lease (Incus's agent in the machine isn't answering)
                </div>
              </Show>
            </dd>
            <Show when={p.m.agent}>
              <dt>Agent</dt>
              <dd>
                <span class="mono">{p.m.agent!.version}</span>{" "}
                <span class={`badge ${p.m.agent!.current ? "ok" : "warn"}`}>
                  {p.m.agent!.current ? "up to date" : "outdated"}
                </span>
              </dd>
            </Show>
            <Show when={p.m.console_sign_in}>
              <ConsoleSignIn env={p.env} m={p.m} />
            </Show>
            <dt>{p.env.project_path ? "Spec last sent" : "Launched from"}</dt>
            <dd>
              <Show
                when={p.env.project_path}
                fallback={
                  <>
                    <span class="mono">{p.env.launched_from}</span>, <Time iso={p.env.spec_updated_at} />
                  </>
                }
              >
                <Time iso={p.env.spec_updated_at} />
              </Show>
            </dd>
          </dl>
        </section>
        <div class="stack">
          <section class="card" aria-labelledby="ov-ports">
            <h2 id="ov-ports" class="card-head section-title">
              Ports
            </h2>
            <div class="card-body">
              <PortList ports={p.m.ports} />
            </div>
          </section>
          <section class="card" aria-labelledby="ov-folders">
            <h2 id="ov-folders" class="card-head section-title">
              Folders
            </h2>
            <div class="card-body">
              <Show when={p.m.synced_folders?.length} fallback={<span class="muted">No synced folders</span>}>
                <ul class="plain-list">
                  <For each={p.m.synced_folders}>
                    {(f) => (
                      <li class="mono">
                        {f.host} <span class="muted">to</span> {f.guest}
                        <Show when={f.read_only}>
                          {" "}
                          <span class="badge">read only</span>
                        </Show>
                      </li>
                    )}
                  </For>
                </ul>
              </Show>
            </div>
          </section>
        </div>
      </div>
      <Provisioners env={p.env} m={p.m} />
      <Ssh env={p.env} m={p.m} />
      <TailnetSection env={p.env} m={p.m} />
      <UsageSection env={p.env} m={p.m} />
      <div id="log" class="anchor-section">
        <LogTab env={p.env} m={p.m} />
      </div>
    </div>
  );
}

function Provisioners(p: { env: Environment; m: Machine }) {
  const ctx = useRuleContext();
  const can = () => machineActions(p.m, ctx()).provision;
  return (
    <section class="card" aria-labelledby="ov-prov">
      <h2 id="ov-prov" class="card-head section-title">
        Provisioners
      </h2>
      <Show
        when={p.m.provisioners?.length}
        fallback={<p class="card-body muted m-0">This machine has no provisioners.</p>}
      >
        <div class="table-wrap">
          <table class="t act-end">
            <thead>
              <tr>
                <th>Name</th>
                <th class="hide-sm">Type</th>
                <th class="hide-sm">Runs</th>
                <th>Result</th>
                <th class="hide-sm">Finished</th>
                <th>
                  <span class="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              <For each={p.m.provisioners}>
                {(pr) => (
                  <tr>
                    <td class="mono">{pr.name}</td>
                    <td class="hide-sm">{pr.type.replace("_", " ")}</td>
                    <td class="hide-sm">{pr.run}</td>
                    <td>
                      <ProvisionerStatus status={pr.status} />
                      <Show when={pr.exit_code !== undefined && pr.exit_code !== 0}>
                        {" "}
                        <span class="muted">exit {pr.exit_code}</span>
                      </Show>
                    </td>
                    <td class="hide-sm">
                      {pr.finished_at ? <Time iso={pr.finished_at} /> : <span class="muted">-</span>}
                    </td>
                    <td class="nowrap">
                      <Show when={pr.operation}>
                        <A href={`/activity/${pr.operation}`}>Output</A>{" "}
                      </Show>
                      <button
                        type="button"
                        class="btn small"
                        disabled={!can().enabled}
                        title={can().reason ?? `Run only ${pr.name} again`}
                        aria-label={`Run again: ${pr.name}`}
                        onClick={() =>
                          void reportAction(
                            `Provisioner ${pr.name}`,
                            runMachineAction(p.env.name, p.m.name, "provision", { only: [pr.name] }),
                          )
                        }
                      >
                        Run again
                      </button>
                    </td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </div>
        <Show when={!can().enabled}>
          <p class="hint card-body m-0">Running again is unavailable: {can().reason}</p>
        </Show>
      </Show>
    </section>
  );
}

function Ssh(p: { env: Environment; m: Machine }) {
  const [open, setOpen] = createSignal(false);
  const running = () => p.m.state === "running";
  const q = useSSHConfig(
    () => p.env.name,
    () => p.m.name,
    () => open() && running(),
  );
  const keyFile = () => `${p.env.name}-${p.m.name}.key`;
  const command = () => (q.data ? `ssh -i ${keyFile()} -p ${q.data.port} ${q.data.user}@${q.data.host}` : "");
  const config = () =>
    q.data
      ? `Host ${p.env.name}-${p.m.name}\n  HostName ${q.data.host}\n  Port ${q.data.port}\n  User ${q.data.user}\n  IdentityFile ~/.ssh/${keyFile()}\n  IdentitiesOnly yes\n` +
        (q.data.forward_agent ? "  ForwardAgent yes\n" : "")
      : "";

  function downloadKey() {
    const url = URL.createObjectURL(new Blob([q.data!.private_key], { type: "application/x-pem-file" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = keyFile();
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  return (
    <section class="card" aria-labelledby="ov-ssh">
      <h2 id="ov-ssh" class="card-head section-title">
        SSH
      </h2>
      <div class="card-body stack">
        <Show
          when={running()}
          fallback={<span class="muted">SSH details are available while the machine is running.</span>}
        >
          <Show when={!open()}>
            <div>
              <button type="button" class="btn" onClick={() => setOpen(true)}>
                Show SSH details
              </button>
            </div>
          </Show>
          <Show when={open()}>
            <Show when={q.isError}>
              <span class="field-error" role="alert">
                Couldn't get SSH details. {q.error?.message}
              </span>
            </Show>
            <Show when={q.data}>
              {(d) => (
                <>
                  <dl class="kv">
                    <dt>Host</dt>
                    <dd class="mono">{d().host}</dd>
                    <dt>Port</dt>
                    <dd class="mono">{d().port}</dd>
                    <dt>User</dt>
                    <dd class="mono">{d().user}</dd>
                  </dl>
                  <pre class="cmd">{command()}</pre>
                  <div class="row">
                    <CopyButton small text={command} label="Copy command" />
                    <CopyButton small text={config} label="Copy ssh config" />
                    <button type="button" class="btn small" onClick={downloadKey}>
                      <IconDownload /> Download private key
                    </button>
                  </div>
                  <p class="hint m-0">
                    Save the key as <span class="mono">~/.ssh/{keyFile()}</span> and run{" "}
                    <span class="mono">chmod 600</span> on it. It is a secret, so it isn't kept on this page.
                  </p>
                  <details>
                    <summary>Host keys ({d().host_keys.length})</summary>
                    <pre class="cmd">{d().host_keys.join("\n")}</pre>
                  </details>
                </>
              )}
            </Show>
          </Show>
        </Show>
      </div>
    </section>
  );
}
