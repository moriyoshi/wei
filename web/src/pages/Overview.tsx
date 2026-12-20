import { createEffect, For, Show } from "solid-js";
import { useLocation } from "@solidjs/router";
import { useEnvironments } from "../api/queries";
import { EnvironmentCard } from "../components/EnvironmentCard";
import { HostDetails, HostWarning } from "../components/HostInfo";
import { KeptVolumes } from "../components/KeptVolumes";
import { Loading, Notice, PageTitle } from "../components/ui";
import { count } from "../lib/words";
import { EmptyEnvironments } from "./Environments";

/** The first page: the host, then the environments that run on it. The two read different queries, so neither waits for the other. */
export function OverviewPage() {
  const q = useEnvironments();
  const loc = useLocation();
  // `/#host` (and the old /host address, which leads here) scrolls to the host section once it is on the page.
  // It is the first section, so it goes once the page has its content (the environments below don't move it).
  let went = "";
  createEffect(() => {
    if (loc.hash !== "#host") {
      went = "";
      return;
    }
    if (went === loc.hash || !(q.data || q.isError)) return;
    went = loc.hash;
    queueMicrotask(() => document.getElementById("host")?.scrollIntoView({ block: "start" }));
  });
  return (
    <>
      <div class="page-head">
        <PageTitle title="Overview" />
        <Show when={q.data}>
          <span class="hint sub">
            {count(q.data!.length, "environment")},{" "}
            {q.data!.reduce((n, e) => n + e.machines.filter((m) => m.state === "running").length, 0)} machines running
          </span>
        </Show>
      </div>
      <HostWarning />
      <HostDetails />
      <h2 class="group-title">Environments</h2>
      <Show when={q.isError}>
        <Notice tone="bad" role="alert">
          Couldn't load environments. {String(q.error?.message ?? "")} The page will update once the daemon answers.
        </Notice>
      </Show>
      <Show
        when={q.data}
        fallback={
          <Show when={!q.isError}>
            <Loading what="environments" />
          </Show>
        }
      >
        <Show when={q.data!.length > 0} fallback={<EmptyEnvironments />}>
          <For each={q.data}>{(e) => <EnvironmentCard env={e} usage />}</For>
        </Show>
      </Show>
      <KeptVolumes />
    </>
  );
}
