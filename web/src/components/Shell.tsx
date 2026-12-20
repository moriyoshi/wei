import { createMemo, createSignal, For, type ParentProps, Show } from "solid-js";
import { A, useLocation } from "@solidjs/router";
import { Dialog } from "@kobalte/core/dialog";
import { useEnvironments, useMcpScreens, useRunningOps, useServer, useTerminalSessions } from "../api/queries";
import { stateLink } from "../api/events";
import { session } from "../api/session";
import { setSidebarHidden, sidebarHidden } from "../lib/sidebar";
import { setTheme, themeChoice, type ThemeChoice } from "../lib/theme";
import { Logo } from "./Logo";
import {
  IconActivity,
  IconBot,
  IconBox,
  IconEnvs,
  IconTailnet,
  IconLogout,
  IconMenu,
  IconMonitor,
  IconMoon,
  IconSidebar,
  IconSpinner,
  IconSun,
} from "./icons";
import { EgressPrompts, EgressShield } from "./EgressPrompts";
import { PublicBanner } from "./Funnel";
import { MachineRequests, RequestsShield } from "./MachineRequests";
import { Toaster } from "./Toaster";
import { Badge, Notice } from "./ui";

function NavItems(p: { onNavigate?: () => void }) {
  const envs = useEnvironments();
  const ops = useRunningOps();
  const loc = useLocation();
  const terminals = useTerminalSessions();
  const screens = useMcpScreens();
  const aiRunning = () =>
    (terminals.data ?? []).filter((s) => s.state === "running").length +
    (screens.data ?? []).filter((s) => s.state === "open").length;
  return (
    <nav
      aria-label="Main"
      class="stack loose"
      onClick={(e) => {
        if ((e.target as HTMLElement).closest("a")) p.onNavigate?.();
      }}
    >
      <ul class="nav-list">
        <li>
          <A class="nav-link" href="/" end classList={{ active: loc.pathname === "/" }}>
            <IconEnvs /> Overview
          </A>
        </li>
        <li>
          <A class="nav-link" href="/boxes" activeClass="active">
            <IconBox /> Boxes
          </A>
        </li>
        <li>
          <A class="nav-link" href="/activity" activeClass="active">
            <IconActivity /> Activity
            <Show when={(ops.data?.length ?? 0) > 0}>
              <Badge tone="info" class="ml-auto">
                {ops.data!.length}
                <span class="sr-only"> running</span>
              </Badge>
            </Show>
          </A>
        </li>
        {/* Always there: this is also where a person finds how to connect an AI client, before any has connected. */}
        <li>
          <A class="nav-link" href="/ai" activeClass="active">
            <IconBot /> AI clients (MCP)
            <Show when={aiRunning() > 0}>
              <Badge tone="info" class="ml-auto">
                {aiRunning()}
                <span class="sr-only"> open</span>
              </Badge>
            </Show>
          </A>
        </li>
        <li>
          <A class="nav-link" href="/tailnet" activeClass="active">
            <IconTailnet /> Tailnet
          </A>
        </li>
      </ul>
      <Show when={(envs.data?.length ?? 0) > 0}>
        <div>
          <div class="nav-label" id="nav-envs">
            Environments
          </div>
          <ul class="nav-list" aria-labelledby="nav-envs">
            <For each={envs.data}>
              {(e) => {
                const running = () => e.machines.filter((m) => m.state === "running").length;
                const busy = () => e.machines.some((m) => m.operation);
                return (
                  <li>
                    <A
                      class="nav-link"
                      href={`/environments/${encodeURIComponent(e.name)}`}
                      activeClass="active"
                      title={e.name}
                    >
                      <span class="mono truncate-1">{e.name}</span>
                      <Show when={busy()}>
                        <IconSpinner size={12} />
                      </Show>
                      <span class="nav-count">
                        {running()}/{e.machines.length}
                        <span class="sr-only"> running</span>
                      </span>
                    </A>
                  </li>
                );
              }}
            </For>
          </ul>
        </div>
      </Show>
    </nav>
  );
}

/** The sidebar's foot: the daemon link, and (in the persistent sidebar, not the drawer) the request shields beside it. */
function SidebarFoot(p: { shields?: boolean }) {
  const choice = themeChoice;
  const link = stateLink;
  return (
    <div class="sidebar-foot">
      <div class="sidebar-status">
        <div role="status" class="hint" aria-live="polite" aria-label="Connection to the daemon">
          <Show
            when={link() === "reconnecting"}
            fallback={
              <Show when={link() === "live"}>
                <span class="live-dot" aria-hidden="true" /> Live
              </Show>
            }
          >
            <IconSpinner size={12} /> Reconnecting...
          </Show>
        </div>
        <Show when={p.shields}>
          <span class="sidebar-tools">
            <EgressShield small />
            <RequestsShield small />
          </span>
        </Show>
      </div>
      <div class="seg fill" role="group" aria-label="Theme">
        <For each={["system", "light", "dark"] as ThemeChoice[]}>
          {(t) => (
            <button type="button" aria-pressed={choice() === t} onClick={() => setTheme(t)}>
              {t === "system" ? (
                <IconMonitor size={14} />
              ) : t === "light" ? (
                <IconSun size={14} />
              ) : (
                <IconMoon size={14} />
              )}
              {t[0]!.toUpperCase() + t.slice(1)}
            </button>
          )}
        </For>
      </div>
      <button type="button" class="btn small" onClick={() => void session.logOut()}>
        <IconLogout /> Log out
      </button>
    </div>
  );
}

function Brand() {
  return (
    <A class="brand" href="/">
      <Logo class="brand-mark" />
      wei
    </A>
  );
}

export function Shell(p: ParentProps) {
  const [drawer, setDrawer] = createSignal(false);
  let hideBtn: HTMLButtonElement | undefined;
  let showBtn: HTMLButtonElement | undefined;
  // The focus goes to the other button: the one that was pressed is gone from the page.
  const hideSidebar = () => {
    setSidebarHidden(true);
    showBtn?.focus();
  };
  const showSidebar = () => {
    setSidebarHidden(false);
    hideBtn?.focus();
  };
  const server = useServer();
  // The terminal and the screen use the whole width of the window, with the sidebar shown or hidden: what they show is only as
  // good as the room they have. Other pages keep their readable maximum width.
  const loc = useLocation();
  const wide = () => /\/machines\/[^/]+\/(terminal|screen)\/?$/.test(loc.pathname);
  const ready = createMemo(() => server.data?.host.incus_ready !== false);
  return (
    <>
      <a class="skip-link" href="#main">
        Skip to content
      </a>
      <div class="shell">
        <aside class="sidebar persistent" id="sidebar" aria-label="Sidebar">
          <div class="sidebar-head">
            <Brand />
            <span class="sidebar-tools">
              <button
                ref={hideBtn}
                type="button"
                class="btn small icon ghost"
                aria-label="Hide sidebar"
                title="Hide sidebar"
                aria-expanded="true"
                aria-controls="sidebar"
                onClick={hideSidebar}
              >
                <IconSidebar />
              </button>
            </span>
          </div>
          <NavItems />
          <SidebarFoot shields />
        </aside>
        <div class="main">
          <header class="topbar">
            <Dialog open={drawer()} onOpenChange={setDrawer}>
              <Dialog.Trigger class="btn icon nav-open" aria-label="Open navigation">
                <IconMenu />
              </Dialog.Trigger>
              <Dialog.Portal>
                <Dialog.Overlay class="drawer-overlay" />
                <Dialog.Content class="drawer">
                  <Dialog.Title class="sr-only">Navigation</Dialog.Title>
                  <Brand />
                  <NavItems onNavigate={() => setDrawer(false)} />
                  <SidebarFoot />
                </Dialog.Content>
              </Dialog.Portal>
            </Dialog>
            <button
              ref={showBtn}
              type="button"
              class="btn icon sidebar-show"
              aria-label="Show sidebar"
              title="Show sidebar"
              aria-expanded={!sidebarHidden()}
              aria-controls="sidebar"
              onClick={showSidebar}
            >
              <IconSidebar />
            </button>
            <Brand />
            <span class="ml-auto hint" role="status" aria-live="polite" aria-label="Connection to the daemon">
              <Show when={stateLink() === "reconnecting"}>
                <IconSpinner size={12} /> Reconnecting...
              </Show>
            </span>
            <EgressShield />
            <RequestsShield />
          </header>
          <Show when={!ready()}>
            <div class="main-notice">
              <Notice tone="warn" role="status" label="Incus status">
                Incus isn't ready yet
                {server.data?.host.incus_error ? `: ${server.data.host.incus_error}` : "."} Actions stay off until it
                is. This page checks again every few seconds.
              </Notice>
            </div>
          </Show>
          <PublicBanner />
          <main id="main" class="content" classList={{ wide: wide() }} tabindex="-1">
            {p.children}
          </main>
        </div>
      </div>
      <EgressPrompts />
      <MachineRequests />
      <Toaster />
    </>
  );
}
