import { createEffect, createSignal, lazy, Match, onCleanup, Show, Suspense, Switch } from "solid-js";
import { A, useLocation, useNavigate, useParams } from "@solidjs/router";
import { useEnvironments } from "../api/queries";
import { MachineNotes } from "../components/MachineParts";
import { RestartBanner, RestartPendingBadge } from "../components/Lifecycle";
import { AiBadge } from "../components/AiBadge";
import { PublicBadge } from "../components/Funnel";
import { PageTabs } from "../components/PageTabs";
import { BuyLicenseButton, evaluationOf } from "../components/WindowsLicense";
import { decodeParam } from "../lib/format";
import { Badge, Empty, Loading, Notice, PageTitle } from "../components/ui";
import { Operations } from "./machine/Operations";
import { Overview } from "./machine/Overview";
import { ScreenTab } from "./machine/ScreenTab";
import { Settings } from "./machine/Settings";
import { Snapshots } from "./machine/Snapshots";
import { TerminalTab } from "./machine/TerminalTab";

/** The sections of the Settings tab that older addresses name as sections of the Overview. */
const SETTINGS_SECTIONS: readonly string[] = ["tailnet", "ssh-agent", "introspection"];
/**
 * The spec was the Configuration tab's, below the settings; it is in the Overview now. Old addresses `…/configuration#ID` with one of
 * these ids lead there (the synced folders card was merged into the Overview's Folders).
 */
const SPEC_SECTIONS: Readonly<Record<string, string>> = {
  "cfg-spec": "cfg-spec",
  "cfg-main": "cfg-main",
  "cfg-net": "cfg-net",
  "cfg-fold": "ov-folders",
  "cfg-prov": "cfg-prov",
  "cfg-incus": "cfg-incus",
  "cfg-env": "cfg-env",
};

// What the machine wrote to its journal (a list with filters, kept by the daemon): the code comes when the tab is first opened.
const Logs = lazy(() => import("./machine/Logs"));
// What applications in the machine send over OpenTelemetry: traces as waterfalls, metrics as charts; also when the tab is first opened.
const Telemetry = lazy(() => import("./machine/Telemetry"));

const TABS = [
  ["overview", "Overview"],
  ["terminal", "Terminal"],
  ["screen", "Screen"],
  ["logs", "Logs"],
  ["operations", "Operations"],
  ["telemetry", "Telemetry"],
  ["snapshots", "Snapshots"],
  ["settings", "Settings"],
] as const;

export function MachinePage() {
  const raw = useParams<{ env: string; machine: string; tab?: string }>();
  const params = {
    get env() {
      return decodeParam(raw.env);
    },
    get machine() {
      return decodeParam(raw.machine);
    },
    get tab() {
      return raw.tab;
    },
  };
  const navigate = useNavigate();
  const q = useEnvironments();
  const env = () => q.data?.find((e) => e.name === params.env);
  const m = () => env()?.machines.find((x) => x.name === params.machine);
  // Usage was a tab once: its link goes to the section of the Overview. Log was one, and its section of the Overview came back as the
  // Operations tab: `…/log` and the old `#log` lead there.
  const moved = () => (params.tab === "usage" ? params.tab : undefined);
  // The Settings tab was called Configuration: its old address leads to it, and a spec section named there to the Overview.
  const renamed = () => params.tab === "configuration";
  const tab = () => (TABS.some(([id]) => id === params.tab) ? params.tab! : "overview");
  const base = () => `/environments/${encodeURIComponent(params.env)}/machines/${encodeURIComponent(params.machine)}`;
  // Once opened, the terminal and the screen stay in the page (hidden) while another tab of this machine is shown, so that
  // the shell and the screen's session live on and people can go back and forth between them. Going to another machine
  // or leaving the page ends them: the `keyed` below makes them anew for each machine.
  const kept = (id: "terminal" | "screen") => {
    const [of, setOf] = createSignal("");
    createEffect(() => {
      if (tab() === id) setOf(base());
      else if (of() !== base()) setOf("");
    });
    return () => (of() === base() ? base() : undefined);
  };
  const loc = useLocation();
  createEffect(() => {
    const t = moved();
    if (t) navigate(`${base()}#${t}`, { replace: true, scroll: false });
  });
  createEffect(() => {
    if (params.tab === "log" || (tab() === "overview" && !moved() && !renamed() && loc.hash === "#log"))
      navigate(`${base()}/operations`, { replace: true, scroll: false });
  });
  createEffect(() => {
    if (!renamed()) return;
    const id = loc.hash.slice(1);
    navigate(Object.hasOwn(SPEC_SECTIONS, id) ? `${base()}#${SPEC_SECTIONS[id]}` : `${base()}/settings${loc.hash}`, {
      replace: true,
      scroll: false,
    });
  });
  // Tailnet, SSH agent and Introspection were sections of the Overview: addresses that name them go to the Settings tab.
  createEffect(() => {
    const id = loc.hash.slice(1);
    if (tab() === "overview" && !moved() && !renamed() && SETTINGS_SECTIONS.includes(id))
      navigate(`${base()}/settings#${id}`, { replace: true, scroll: false });
  });
  // Scrolls to the section the address names (on the Overview or the Settings tab), once the page has it (the machine is read first). The sections above it are
  // still growing for a moment (the charts are fetched when they come near), so it is done again a few times, unless the
  // person has begun to scroll by then.
  createEffect(() => {
    const id = loc.hash.slice(1);
    if (!id || (tab() !== "overview" && tab() !== "settings") || moved() || renamed() || !m()) return;
    if (tab() === "overview" && SETTINGS_SECTIONS.includes(id)) return; // the effect above is taking it to the Settings tab
    let stopped = false;
    const stop = () => {
      stopped = true;
    };
    const events = ["wheel", "touchstart", "keydown", "pointerdown"] as const;
    events.forEach((e) => window.addEventListener(e, stop, { passive: true }));
    const timers = [0, 150, 400, 800, 1500].map((ms) =>
      setTimeout(() => {
        if (!stopped) document.getElementById(id)?.scrollIntoView?.({ block: "start" });
      }, ms),
    );
    onCleanup(() => {
      timers.forEach(clearTimeout);
      events.forEach((e) => window.removeEventListener(e, stop));
    });
  });
  const terminal = kept("terminal");
  const screen = kept("screen");

  return (
    <Show when={q.data} fallback={<Loading what="machine" />}>
      <Show
        when={env() && m()}
        fallback={
          <Empty page title="That machine doesn't exist">
            <p>
              It may have been destroyed and removed from the spec, or the name is wrong. A machine launched from a box
              goes away with its environment.
            </p>
            <A class="btn" href="/">
              Back to environments
            </A>
          </Empty>
        }
      >
        {/* One header on every tab (see `.machine-top`): the head on the left, the actions on the right, the notes below. The tab bar stays put when the tab changes. */}
        <div class="machine-top">
          <div class="page-head">
            <nav class="crumbs" aria-label="Breadcrumb">
              <A href="/">Environments</A> <span aria-hidden="true">/</span>
              <A href={`/environments/${encodeURIComponent(params.env)}`} class="mono">
                {params.env}
              </A>{" "}
              <span aria-hidden="true">/</span>
            </nav>
            <PageTitle title={`${params.machine} - ${params.env}`}>
              <span class="mono">{params.machine}</span>
            </PageTitle>
            <Badge>{m()!.type}</Badge>
            <RestartPendingBadge m={m()!} />
            <AiBadge env={params.env} machine={params.machine} />
            <PublicBadge env={params.env} machine={params.machine} />
            <Show when={evaluationOf(m()!)}>{(l) => <BuyLicenseButton license={l()} />}</Show>
          </div>
          <div class="stack machine-head">
            <Show
              when={
                m()!.orphaned ||
                m()!.spec_pending ||
                m()!.error ||
                m()!.notes?.length ||
                (m()!.agent && !m()!.agent!.current) ||
                m()!.windows_license?.evaluation
              }
            >
              <MachineNotes env={params.env} m={m()!} detailed />
            </Show>
            <Show when={env()!.host_steps}>
              <Notice tone="warn">Some steps run only from the CLI. Actions here skip them.</Notice>
            </Show>
            <RestartBanner env={env()!} m={m()!} />
          </div>
        </div>
        <PageTabs
          label="Machine sections"
          tabs={TABS}
          value={tab()}
          onChange={(v) => navigate(v === "overview" ? base() : `${base()}/${v}`)}
          class="machine-tabs"
        >
          <Switch>
            <Match when={tab() === "overview"}>
              <Overview env={env()!} m={m()!} />
            </Match>
            <Match when={tab() === "logs"}>
              <Suspense fallback={<Loading what="the logs" />}>
                <Logs env={env()!} m={m()!} />
              </Suspense>
            </Match>
            <Match when={tab() === "telemetry"}>
              <Suspense fallback={<Loading what="the telemetry" />}>
                <Telemetry env={env()!} m={m()!} />
              </Suspense>
            </Match>
            <Match when={tab() === "operations"}>
              <Operations env={env()!} m={m()!} />
            </Match>
            <Match when={tab() === "snapshots"}>
              <Snapshots env={env()!} m={m()!} />
            </Match>
            <Match when={tab() === "settings"}>
              <Settings env={env()!} m={m()!} />
            </Match>
          </Switch>
          <Show when={terminal()} keyed>
            <div hidden={tab() !== "terminal"}>
              <TerminalTab env={env()!} m={m()!} active={tab() === "terminal"} />
            </div>
          </Show>
          <Show when={screen()} keyed>
            <div hidden={tab() !== "screen"}>
              <ScreenTab env={env()!} m={m()!} active={tab() === "screen"} />
            </div>
          </Show>
        </PageTabs>
      </Show>
    </Show>
  );
}
