import { createEffect, createSignal, lazy, Match, onCleanup, Show, Suspense, Switch } from "solid-js";
import { A, useLocation, useNavigate, useParams } from "@solidjs/router";
import { Tabs } from "@kobalte/core/tabs";
import { useEnvironments } from "../api/queries";
import { ActionBar } from "../components/ActionBar";
import { MachineNotes } from "../components/MachineParts";
import { AiBadge } from "../components/AiBadge";
import { BuyLicenseButton, evaluationOf } from "../components/WindowsLicense";
import { decodeParam } from "../lib/format";
import { Empty, Loading, Notice, PageTitle } from "../components/ui";
import { Configuration } from "./machine/Configuration";
import { Overview } from "./machine/Overview";
import { ScreenTab } from "./machine/ScreenTab";
import { Snapshots } from "./machine/Snapshots";
import { TerminalTab } from "./machine/TerminalTab";

// What the machine wrote to its journal (a list with filters, kept by the daemon): the code comes when the tab is first opened.
const Logs = lazy(() => import("./machine/Logs"));
// What applications in the machine send over OpenTelemetry: traces as waterfalls, metrics as charts; also when the tab is first opened.
const Telemetry = lazy(() => import("./machine/Telemetry"));

const TABS = [
  ["overview", "Overview"],
  ["terminal", "Terminal"],
  ["screen", "Screen"],
  ["logs", "Logs"],
  ["telemetry", "Telemetry"],
  ["snapshots", "Snapshots"],
  ["configuration", "Configuration"],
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
  // Usage and Log were tabs once: their links go to the sections of the Overview.
  const moved = () => (params.tab === "usage" || params.tab === "log" ? params.tab : undefined);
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
  // Scrolls to the section the address names, once the page has it (the machine is read first). The sections above it are
  // still growing for a moment (the charts are fetched when they come near), so it is done again a few times, unless the
  // person has begun to scroll by then.
  createEffect(() => {
    const id = loc.hash.slice(1);
    if (!id || tab() !== "overview" || moved() || !m()) return;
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
            <p class="m-0">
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
            <span class="badge">{m()!.type}</span>
            <AiBadge env={params.env} machine={params.machine} />
            <ActionBar env={env()!} only={params.machine} stateMenu />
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
          </div>
        </div>
        <Tabs
          value={tab()}
          onChange={(v) => navigate(v === "overview" ? base() : `${base()}/${v}`)}
          class="tabs-root machine-tabs"
        >
          <Tabs.List class="tabs" aria-label="Machine sections">
            {TABS.map(([id, label]) => (
              <Tabs.Trigger value={id} class="tab">
                {label}
              </Tabs.Trigger>
            ))}
          </Tabs.List>
          <Tabs.Content value={tab()} forceMount class="tabs-panel">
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
              <Match when={tab() === "snapshots"}>
                <Snapshots env={env()!} m={m()!} />
              </Match>
              <Match when={tab() === "configuration"}>
                <Configuration env={env()!} m={m()!} />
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
          </Tabs.Content>
        </Tabs>
      </Show>
    </Show>
  );
}
