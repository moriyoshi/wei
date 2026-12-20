import type { JSX } from "solid-js";
import { createEffect, createSignal, For, lazy, on, onCleanup, onMount, Show, Suspense } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { A } from "@solidjs/router";
import { runMachineAction, reportAction } from "../../api/actions";
import { keys } from "../../api/keys";
import { fetchSSHKey, useRuleContext, useSSHConfig } from "../../api/queries";
import type { BadgeTone, Environment, Machine, ServiceStatus } from "../../api/types";
import { MachineActions, MachineStatePulldown, OtherActions, ProvisionButton } from "../../components/ActionBar";
import { CopyButton } from "../../components/CopyButton";
import { IconCheck, IconClock, IconCross, IconDownload, IconSpinner } from "../../components/icons";
import { PortList } from "../../components/MachineParts";
import { Badge, EmptyLine, Loading, StatusBadge, Time } from "../../components/ui";
import { ConsoleSignIn } from "./ConsoleSignIn";
import { ParametersCard } from "./Parameters";
import { LiveSummary } from "./LiveSummary";
import { SpecSection } from "./Spec";
import { machineActions } from "../../lib/rules";
import { saveBlob } from "../../lib/download";
import { ReasonButton } from "../../components/Reason";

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
    <MachineActions env={p.env} machine={p.m.name}>
      <OverviewPanes env={p.env} m={p.m} />
    </MachineActions>
  );
}

function OverviewPanes(p: { env: Environment; m: Machine }) {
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
              <MachineStatePulldown />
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
                <div class="hint" data-testid="address-source">
                  from the DHCP lease (Incus's agent in the machine isn't answering)
                </div>
              </Show>
            </dd>
            <Show when={p.m.agent}>
              <dt>Agent</dt>
              <dd>
                <span class="mono">{p.m.agent!.version}</span>{" "}
                <Badge tone={p.m.agent!.current ? "ok" : "warn"}>
                  {p.m.agent!.current ? "up to date" : "outdated"}
                </Badge>
              </dd>
            </Show>
            <Show when={p.m.console_sign_in}>
              <ConsoleSignIn env={p.env} m={p.m} />
            </Show>
            <LiveSummary env={p.env} m={p.m} />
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
                          <Badge>read only</Badge>
                        </Show>
                        <Show when={f.optional}>
                          {" "}
                          <Badge>optional</Badge>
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
      <Show when={p.m.service}>{(sv) => <Service env={p.env} service={sv()} />}</Show>
      <ParametersCard m={p.m} />
      <OtherActions />
      <UsageSection env={p.env} m={p.m} />
      <SpecSection env={p.env} m={p.m} />
    </div>
  );
}

function Provisioners(p: { env: Environment; m: Machine }) {
  const ctx = useRuleContext();
  const can = () => machineActions(p.m, ctx()).provision;
  return (
    <section class="card" aria-labelledby="ov-prov">
      <header class="card-head">
        <h2 id="ov-prov" class="section-title">
          Provisioners
        </h2>
        <Show when={p.m.provisioners?.length}>
          <span class="row-inline loose card-actions">
            <ProvisionButton />
          </span>
        </Show>
      </header>
      <Show when={p.m.provisioners?.length} fallback={<EmptyLine card>This machine has no provisioners.</EmptyLine>}>
        <div class="table-wrap">
          <table class="t act-end">
            <caption class="sr-only">Provisioners of this machine</caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col" class="hide-sm">
                  Type
                </th>
                <th scope="col" class="hide-sm">
                  Runs
                </th>
                <th scope="col">Result</th>
                <th scope="col" class="hide-sm">
                  Finished
                </th>
                <th scope="col">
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
                      <StatusBadge status={pr.status} raw />
                      <Show when={pr.exit_code !== undefined && pr.exit_code !== 0}>
                        {" "}
                        <span class="muted">exit {pr.exit_code}</span>
                      </Show>
                    </td>
                    <td class="hide-sm">
                      {pr.finished_at ? <Time iso={pr.finished_at} /> : <span class="muted">-</span>}
                    </td>
                    <td>
                      <span class="row-inline">
                        <Show when={pr.operation}>
                          <A href={`/activity/${pr.operation}`}>Output</A>
                        </Show>
                        <ReasonButton
                          class="small"
                          enabled={can().enabled}
                          reason={can().reason}
                          title={`Run only ${pr.name} again`}
                          aria-label={`Run again: ${pr.name}`}
                          onClick={() =>
                            void reportAction(
                              `Provisioner ${pr.name}`,
                              runMachineAction(p.env.name, p.m.name, "provision", { only: [pr.name] }),
                            )
                          }
                        >
                          Run again
                        </ReasonButton>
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
  );
}

const SERVICE_STATE: Record<ServiceStatus["state"], { tone: BadgeTone; icon: () => JSX.Element }> = {
  ready: { tone: "ok", icon: () => <IconCheck /> },
  starting: { tone: "info", icon: () => <IconSpinner /> },
  failed: { tone: "bad", icon: () => <IconCross /> },
  unknown: { tone: "", icon: () => <IconClock /> },
};

/**
 * The service of a machine made from a box that is one (a database, a cache): how it stands, where to reach it and where its password
 * is. The password is never here (nor is the file that holds it fetched): it is a secret volume of the environment, and this says which.
 */
function Service(p: { env: Environment; service: ServiceStatus }) {
  const st = () => SERVICE_STATE[p.service.state] ?? SERVICE_STATE.unknown;
  return (
    <section class="card" aria-labelledby="ov-service" data-testid="service-pane">
      <h2 id="ov-service" class="card-head section-title">
        Service
      </h2>
      <div class="card-body stack">
        <dl class="kv">
          <dt>Service</dt>
          <dd class="mono" data-testid="service-entry">
            {p.service.entry} {p.service.version}
          </dd>
          <dt>State</dt>
          <dd>
            <Badge tone={st().tone} data-testid="service-state" data-state={p.service.state}>
              {st().icon()}
              {p.service.state}
            </Badge>
            <Show when={p.service.detail}>
              <div class="hint" data-testid="service-detail">
                {p.service.detail}
              </div>
            </Show>
          </dd>
          <dt>Ports</dt>
          <dd data-testid="service-ports">
            <Show when={p.service.ports.length} fallback={<span class="muted">None</span>}>
              <ul class="plain-list">
                <For each={p.service.ports}>
                  {(pt) => (
                    <li class="mono">
                      {pt.name} <span class="muted">on</span> {pt.port}
                    </li>
                  )}
                </For>
              </ul>
            </Show>
          </dd>
        </dl>
        <Show when={p.service.connection}>
          {(c) => (
            <>
              <pre class="cmd" data-testid="service-connection">
                {c()}
              </pre>
              <div class="row">
                <CopyButton small named text={c} label="Copy connection string" />
              </div>
            </>
          )}
        </Show>
        <Show when={p.service.credentials}>
          {(c) => (
            <p class="hint" data-testid="service-credentials">
              The password is in the volume{" "}
              <A href={`/environments/${encodeURIComponent(p.env.name)}/volumes`} class="mono">
                {c().volume}
              </A>{" "}
              (at <span class="mono">{c().keys.includes("password") ? `${c().path}/password` : c().path}</span> in this
              machine). It is a secret, so it isn't shown here.
            </p>
          )}
        </Show>
      </div>
    </section>
  );
}

function Ssh(p: { env: Environment; m: Machine }) {
  const running = () => p.m.state === "running";
  // The daemon's word on the SSH server (it follows the machine live): no details to show while there is none.
  const server = () => p.m.ssh?.server ?? true;
  const noServer = () => {
    const st = p.m.ssh;
    if (!st || st.server) return "";
    const by = st.watching;
    switch (st.state) {
      case "absent":
        return by
          ? "No SSH server in the machine yet. Install and start sshd; wei picks it up by itself."
          : "No SSH server in the machine. Install and start sshd, then run Provision to look for it.";
      case "stopped":
        return by
          ? "The SSH server in the machine isn't running. Start it; wei notices by itself."
          : "The SSH server in the machine isn't running. Start it, then run Provision to look for it.";
      case "unsupported":
        return st.detail ?? "This machine has no SSH server of ours.";
      default:
        return "";
    }
  };
  // Nothing secret is in the connection details, so they show at once; the private key is asked for only when it is downloaded.
  const q = useSSHConfig(
    () => p.env.name,
    () => p.m.name,
    () => running() && server(),
  );
  const qc = useQueryClient();
  // A server that stopped and came back, or a machine that was reloaded, may have another port: ask again when the machine's word changes.
  createEffect(
    on(
      () => `${p.m.state}/${p.m.ssh?.server}/${p.m.ssh?.state}`,
      () => void qc.invalidateQueries({ queryKey: keys.ssh(p.env.name, p.m.name) }),
      { defer: true },
    ),
  );
  const keyFile = () => `${p.env.name}-${p.m.name}.key`;
  const command = () => (q.data ? `ssh -i ${keyFile()} -p ${q.data.port} ${q.data.user}@${q.data.host}` : "");
  const config = () =>
    q.data
      ? `Host ${p.env.name}-${p.m.name}\n  HostName ${q.data.host}\n  Port ${q.data.port}\n  User ${q.data.user}\n  IdentityFile ~/.ssh/${keyFile()}\n  IdentitiesOnly yes\n` +
        (q.data.forward_agent ? "  ForwardAgent yes\n" : "")
      : "";

  const [fetching, setFetching] = createSignal(false);
  const [keyProblem, setKeyProblem] = createSignal("");
  /** Asks for the key, hands it to the browser as a file and keeps nothing: it is in no signal, no query cache and not in the page. */
  async function downloadKey() {
    setFetching(true);
    setKeyProblem("");
    try {
      const key = await fetchSSHKey(p.env.name, p.m.name);
      saveBlob(keyFile(), key, "application/x-pem-file");
    } catch (e) {
      setKeyProblem(e instanceof Error ? e.message : "Could not get the key.");
    } finally {
      setFetching(false);
    }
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
          <Show when={noServer()}>
            <p class="muted" data-testid="ssh-no-server">
              {noServer()}
            </p>
          </Show>
          <Show when={!noServer()}>
            <Show when={q.isError}>
              <span class="field-error" role="alert">
                Couldn't get SSH details. {q.error?.message}
              </span>
            </Show>
            <Show when={q.isPending}>
              <span class="muted">Loading SSH details...</span>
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
                    <CopyButton small named text={command} label="Copy command" />
                    <CopyButton small named text={config} label="Copy ssh config" />
                    <button type="button" class="btn small" disabled={fetching()} onClick={downloadKey}>
                      <IconDownload /> Download private key
                    </button>
                  </div>
                  <Show when={keyProblem()}>
                    <span class="field-error" role="alert">
                      Couldn't get the private key. {keyProblem()}
                    </span>
                  </Show>
                  <p class="hint">
                    Save the key as <span class="mono">~/.ssh/{keyFile()}</span> and run{" "}
                    <span class="mono">chmod 600</span> on it. It is a secret, so it is fetched only when you download
                    it and isn't kept on this page.
                  </p>
                  <details class="disclosure">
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
