import { AgentChip } from "./AgentUpdate";
import { For, Show } from "solid-js";
import { A, useNavigate } from "@solidjs/router";
import { DropdownMenu } from "@kobalte/core/dropdown-menu";
import { notifyStarted, runMachineAction } from "../api/actions";
import { ApiError } from "../api/client";
import { toast } from "../lib/toasts";
import { describeError } from "../api/client";
import { useRuleContext } from "../api/queries";
import { memberOf, useTailnet } from "../api/tailnet";
import { deviceName } from "./Tailnet";
import { notKept, useEnvironmentTrend } from "../api/usage";
import { sparksOf, type SparkChart } from "../lib/usage";
import type { Environment, Machine, MachineTrend, MetricsTrend } from "../api/types";
import { isolationChips } from "../lib/egress";
import { machineActions } from "../lib/rules";
import { ActionBar } from "./ActionBar";
import { EnvKind, EnvMeta } from "./EnvSource";
import { IconChevron, IconWarn } from "./icons";
import { BusyLine, MachineNotes, PortList } from "./MachineParts";
import { AiBadge } from "./AiBadge";
import { PublicBadge } from "./Funnel";
import { RestartPendingBadge } from "./Lifecycle";
import { pendingNames } from "../lib/lifecycle";
import { Badge, STATE_LABEL, stateIcon } from "./ui";
import { ReasonItem } from "./Reason";

const SPARK_W = 120;
const SPARK_H = 22;

/**
 * Four small charts of the last half hour, one for each figure (processors, memory, disk, network), each on the scale of its big
 * chart. The drawing only decorates the words of its box (label and figure), so it is hidden from a screen reader; the boxes have
 * a fixed size, empty while the figures come and for a machine that doesn't run, so the pane never changes height. Hovering a box
 * says the lowest and highest value. The pane opens the machine, also from a click on a box (they are raised above the stretched
 * link to have a tooltip, so they pass the click on).
 */
function UsageCharts(p: {
  trend: MetricsTrend | undefined;
  m: MachineTrend | undefined;
  running: boolean;
  open: (e: MouseEvent) => void;
}) {
  const charts = (): SparkChart[] | undefined =>
    p.running && p.trend && p.m ? sparksOf(p.m, Date.parse(p.trend.end) / 1000, SPARK_W, SPARK_H) : undefined;
  const boxes = () =>
    charts() ??
    (["cpu", "memory", "network", "disk"] as const).map((id) => ({
      id,
      label: { cpu: "CPU", memory: "Memory", disk: "Disk", network: "Network" }[id],
      value: "",
      paths: [] as string[],
      title: p.running ? "" : "Not running",
    }));
  return (
    <div
      class="mrow-charts"
      data-testid={p.running ? "usage-spark" : "usage-spark-none"}
      data-ready={charts() ? "" : undefined}
      title={p.running ? undefined : "Not running"}
      onClick={p.open}
      onAuxClick={p.open}
    >
      <For each={boxes()}>
        {(c) => (
          <div class="uchart" data-testid={`usage-chart-${c.id}`} data-chart={c.id} title={c.title || undefined}>
            <span class="uchart-label">{c.label}</span>
            <span class="truncate-1 uchart-value">{c.value || "\u2013"}</span>
            <svg
              class="uchart-draw"
              aria-hidden="true"
              data-clip-ok=""
              viewBox={`0 0 ${SPARK_W} ${SPARK_H}`}
              preserveAspectRatio="none"
            >
              <For each={c.paths}>
                {(d, i) => <path class={`usage-line s${i() + 1}`} d={d} vector-effect="non-scaling-stroke" />}
              </For>
            </svg>
          </div>
        )}
      </For>
    </div>
  );
}

/** The state as a pill that opens the machine's actions: the pane has no buttons of its own. */
function StateMenu(p: { env: Environment; m: Machine }) {
  const ctx = useRuleContext();
  const acts = () => machineActions(p.m, ctx());
  let box: HTMLSpanElement | undefined;

  async function run(action: "up" | "halt" | "resume" | "suspend" | "reload") {
    try {
      notifyStarted(`${NAMES[action]} on ${p.m.name}`, await runMachineAction(p.env.name, p.m.name, action));
    } catch (e) {
      toast({
        kind: "error",
        text: describeError(e),
        ...(e instanceof ApiError && e.operation
          ? {
              href: `/activity/${e.operation}`,
              linkLabel: "View the operation in the way",
            }
          : {}),
      });
    }
  }
  const item = (id: "up" | "resume" | "halt" | "suspend" | "reload") => (
    <ReasonItem enabled={acts()[id].enabled} reason={acts()[id].reason} onSelect={() => void run(id)}>
      {NAMES[id]}
    </ReasonItem>
  );
  return (
    <span class="state-menu" ref={(el) => (box = el)}>
      <DropdownMenu placement="bottom-start" modal={false}>
        <DropdownMenu.Trigger
          class={`state state-pill ${p.m.state}`}
          aria-label={`${STATE_LABEL[p.m.state]}: actions for ${p.m.name}`}
        >
          {stateIcon(p.m.state)}
          {STATE_LABEL[p.m.state]}
          <IconChevron size={12} />
        </DropdownMenu.Trigger>
        <DropdownMenu.Portal mount={box}>
          <DropdownMenu.Content class="menu">
            {item("up")}
            {item("resume")}
            {item("halt")}
            {item("reload")}
            {item("suspend")}
          </DropdownMenu.Content>
        </DropdownMenu.Portal>
      </DropdownMenu>
    </span>
  );
}

const NAMES = {
  up: "Up",
  halt: "Halt",
  resume: "Resume",
  suspend: "Suspend",
  reload: "Reload",
} as const;

export function MachineRow(p: {
  env: Environment;
  m: Machine;
  trend?: MetricsTrend;
  shown?: boolean;
  /** The tailnet name (MagicDNS) of a machine that is a member and has joined. */ dnsName?: string;
}) {
  const href = () => `/environments/${encodeURIComponent(p.env.name)}/machines/${encodeURIComponent(p.m.name)}`;
  const navigate = useNavigate();
  // A click on a chart does what a click on the pane does (ctrl, shift, and the middle button open a new tab).
  const open = (e: MouseEvent) => {
    if (e.type === "auxclick" && e.button !== 1) return;
    e.preventDefault();
    if (e.type === "auxclick" || e.ctrlKey || e.metaKey || e.shiftKey) window.open(href(), "_blank", "noopener");
    else navigate(href());
  };
  const warnings = () =>
    Boolean(
      p.m.error ||
      p.m.orphaned ||
      p.m.spec_pending ||
      (p.m.agent && !p.m.agent.current) ||
      p.m.windows_license?.evaluation ||
      p.m.notes?.length,
    );

  return (
    <li
      class="mrow"
      data-state={p.m.state}
      data-busy={p.m.operation ? "" : undefined}
      data-charts={p.shown ? "" : undefined}
    >
      <div class="mrow-name">
        <A class="name" href={href()}>
          {p.m.name}
        </A>
        <AiBadge env={p.env.name} machine={p.m.name} />
        <PublicBadge env={p.env.name} machine={p.m.name} />
      </div>
      <div class="mrow-state">
        <StateMenu env={p.env} m={p.m} />
      </div>
      <div class="mrow-meta hint">
        {p.m.type}, <span class="mono">{p.m.box}</span>
        <Show when={p.m.state === "running"}>
          {" "}
          <AgentChip m={p.m} />
        </Show>
        <Show when={pendingNames(p.m).length > 0}>
          {" "}
          <RestartPendingBadge m={p.m} />
        </Show>
        <Show when={isolationChips(p.m)}>
          {(c) => (
            <span class="mrow-iso" data-testid="mrow-isolation">
              {" "}
              <Badge
                tone={c().tone}
                title={
                  c().tone === "warn"
                    ? "This machine is on a network of open peers: the machines of the environment can pass for each other and redirect each other's traffic (see Network on the environment's page)."
                    : "This machine has no network of its own on the host. It reaches the internet only as the host allows (see Network on the environment's page)."
                }
              >
                {c().label}
              </Badge>{" "}
              <Badge>{c().via}</Badge>
            </span>
          )}
        </Show>
      </div>
      <div class="mrow-figs">
        <Show when={p.m.operation}>
          <BusyLine id={p.m.operation!} />
        </Show>
      </div>
      <Show when={p.m.addresses?.length || p.dnsName}>
        <div class="mrow-addr muted">
          <Show when={p.m.addresses?.length}>
            <div data-testid="mrow-addresses">
              {p.m.addresses!.join(", ")}
              <Show when={p.m.address_source === "dhcp-lease"}>
                {" "}
                <span class="muted" data-testid="mrow-address-source">
                  (from the DHCP lease)
                </span>
              </Show>
            </div>
          </Show>
          <Show when={p.dnsName}>
            <div data-testid="mrow-dns">{p.dnsName}</div>
          </Show>
        </div>
      </Show>
      <Show when={p.shown}>
        <UsageCharts
          trend={p.trend}
          m={p.trend?.machines.find((x) => x.machine === p.m.name)}
          running={p.m.state === "running"}
          open={open}
        />
      </Show>
      <Show when={p.m.ports?.length}>
        <div class="mrow-ports">
          <PortList ports={p.m.ports} />
        </div>
      </Show>
      <Show when={warnings()}>
        <div class="mrow-notes">
          <MachineNotes env={p.env.name} m={p.m} />
        </div>
      </Show>
    </li>
  );
}

export function EnvironmentCard(p: {
  env: Environment;
  link?: boolean;
  /** Show what the machines use: four small charts with the figures now, from one request for all of them, asked while the page is shown. */ usage?: boolean;
}) {
  const trend = useEnvironmentTrend(
    () => p.env.name,
    () => p.usage === true && p.env.machines.some((m) => m.state === "running"),
  );
  // A daemon that keeps no figures shows no chart at all (not an empty box in every row).
  const shown = () => p.usage === true && !notKept(trend.error) && p.env.machines.some((m) => m.state === "running");
  // From the overview of the tailnet (one request, then the state stream feeds it): no request for each machine.
  const tn = useTailnet();
  const dnsName = (name: string): string | undefined => {
    const t = memberOf(tn.data, p.env.name, name);
    const dev = t && t.enabled && t.state === "up" ? deviceName(t) : undefined;
    const net = t?.tailnet ?? tn.data?.tailnet;
    return dev && net ? `${dev}.${net}` : undefined;
  };
  return (
    <section class="card" aria-labelledby={`env-${p.env.name}`}>
      <header class="card-head items-start">
        <div class="env-id">
          <div class="env-line">
            <EnvKind env={p.env} />
            <h2 id={`env-${p.env.name}`} class="env-h">
              <Show when={p.link !== false} fallback={<span class="env-name">{p.env.name}</span>}>
                <A class="env-name" href={`/environments/${encodeURIComponent(p.env.name)}`}>
                  {p.env.name}
                </A>
              </Show>
            </h2>
            <EnvMeta env={p.env} />
          </div>
          <Show when={p.env.host_steps}>
            <span class="note-warn text-sm">
              <IconWarn size={14} /> Some steps run only from the CLI. This page skips them.
            </span>
          </Show>
        </div>
        <ActionBar env={p.env} />
      </header>
      <ul class="rows">
        <For each={p.env.machines}>
          {(m) => <MachineRow env={p.env} m={m} trend={trend.data} shown={shown()} dnsName={dnsName(m.name)} />}
        </For>
      </ul>
    </section>
  );
}
