import { EnvKind } from "../components/EnvSource";
import { EnvTailnetKey } from "../components/EnvTailnetKey";
import { createEffect, createMemo, Match, Show, Switch } from "solid-js";
import { A, useLocation, useNavigate, useParams } from "@solidjs/router";
import { useChanges } from "../api/changes";
import { useGossipOn } from "../api/gossip";
import { useJobsOn } from "../api/jobs";
import { usePluginsOverview } from "../api/plugins";
import { useEnvironments } from "../api/queries";
import { useTailnet } from "../api/tailnet";
import { ChangeTable } from "../components/ChangeTable";
import { EnvironmentCard } from "../components/EnvironmentCard";
import { EnvCerts } from "../components/EnvCerts";
import { EnvEgress, useEgressShown } from "../components/EnvEgress";
import { EnvVolumes } from "../components/EnvVolumes";
import { EnvGossip } from "../components/EnvGossip";
import { JobsQueue } from "../components/JobsQueue";
import { EnvPlugins } from "../components/EnvPlugins";
import { KeptVolumes } from "../components/KeptVolumes";
import { EnvSnapshots } from "../components/EnvSnapshots";
import { PageTabs } from "../components/PageTabs";
import { Empty, EmptyLine, Loading, Notice, PageTitle } from "../components/ui";
import { activityHref } from "../lib/changes";
import { CLI } from "../lib/cli";
import { decodeParam } from "../lib/format";
import { removingEnvironment, setRemovingEnvironment } from "../lib/requests";

export function EmptyEnvironments() {
  return (
    <Empty title="No environments yet">
      <p class="measure">
        An environment is a group of machines. You can launch a machine straight from a box, an image that is already on
        this host, or add one first.
      </p>
      <div class="row">
        <A class="btn primary" href="/boxes">
          Launch from a box
        </A>
      </div>
      <p class="measure">
        To work on a project instead, go to its folder in a terminal and run <code class="mono">{CLI} up</code>. The
        environment shows up here as soon as <span class="mono">{CLI}</span> sends it.
      </p>
    </Empty>
  );
}

/** The tabs of an environment page, in order. The address of the first one that is there has no segment: `/environments/shop`. */
const ENV_TABS = [
  ["network", "Network"],
  ["volumes", "Volumes"],
  ["plugins", "Plugins"],
  ["gossip", "Gossip"],
  ["jobs", "Jobs"],
  ["snapshots", "Snapshots"],
  ["activity", "Activity"],
] as const;
type EnvTab = (typeof ENV_TABS)[number][0];

/**
 * The sections were one page once: an address with one of their ids (`#volumes`, `#egress`) leads to the tab that has it now, with the
 * id of the section when the tab has several (the Network tab has `#tailnet`, `#egress` and `#certs`).
 */
const OLD_SECTIONS: Record<string, [EnvTab, string?]> = {
  tailnet: ["network", "tailnet"],
  "env-tailnet": ["network", "tailnet"],
  network: ["network"],
  "env-network": ["network"],
  egress: ["network", "egress"],
  certs: ["network", "certs"],
  "env-certs": ["network", "certs"],
  volumes: ["volumes"],
  "env-volumes": ["volumes"],
  plugins: ["plugins"],
  "env-plugins": ["plugins"],
  gossip: ["gossip"],
  jobs: ["jobs"],
  snapshots: ["snapshots"],
  operations: ["activity"],
  activity: ["activity"],
};

export function EnvironmentPage() {
  const raw = useParams<{ env: string; tab?: string }>();
  const params = {
    get env() {
      return decodeParam(raw.env);
    },
    get tab() {
      return raw.tab;
    },
  };
  const q = useEnvironments();
  const env = () => q.data?.find((e) => e.name === params.env);
  const navigate = useNavigate();
  const loc = useLocation();
  const base = () => `/environments/${encodeURIComponent(params.env)}`;
  // This window removed the environment: its page is of nothing now, and the person goes to the Overview (where the kept volumes are).
  createEffect(() => {
    if (removingEnvironment() === params.env && q.data && !env()) {
      setRemovingEnvironment(undefined);
      navigate("/", { replace: true });
    }
  });
  // Which tabs there are: the Network tab (the tailnet key and the egress rules, two sections) while the Tailscale feature is on, or the
  // egress feature is on, or a machine is isolated. They are not shown before the daemon has said (the first tab would change under the
  // person's pointer).
  const tailnet = useTailnet();
  const egress = useEgressShown(() => params.env);
  // The Gossip tab is there while the plugin is on in this environment (the plugins overview says), and not before it has said.
  const overview = usePluginsOverview();
  const gossipOn = useGossipOn(() => params.env);
  const jobsOn = useJobsOn(() => params.env);
  const ready = () => !tailnet.isPending && egress.ready() && !overview.isPending;
  const tabs = createMemo(() =>
    ENV_TABS.filter(([id]) =>
      id === "network"
        ? !!tailnet.data?.configured || egress.shown()
        : id === "gossip"
          ? gossipOn()
          : id === "jobs"
            ? jobsOn()
            : true,
    ),
  );
  const first = (): EnvTab => tabs()[0]?.[0] ?? "volumes";
  const tab = (): EnvTab => {
    const t = tabs().find(([id]) => id === params.tab);
    return t ? t[0] : first();
  };
  const hrefOf = (id: EnvTab) => (id === first() ? base() : `${base()}/${id}`);
  // An old address (an anchor of the page when it was one page, or the Tailnet tab that is a section of the Network tab now) leads to the
  // tab that has the section; an address of a tab that this host doesn't have (the feature is off) leads to the first one.
  createEffect(() => {
    if (!env() || !ready()) return;
    const hash = loc.hash.slice(1);
    if (params.tab === "tailnet" && tabs().some(([id]) => id === "network"))
      return void navigate(`${hrefOf("network")}#tailnet`, {
        replace: true,
        scroll: false,
      });
    const old = params.tab ? undefined : OLD_SECTIONS[hash];
    if (old && tabs().some(([id]) => id === old[0]) && hash !== (old[1] ?? ""))
      return void navigate(hrefOf(old[0]) + (old[1] ? `#${old[1]}` : ""), {
        replace: true,
        scroll: false,
      });
    if (params.tab && !tabs().some(([id]) => id === params.tab)) navigate(base(), { replace: true, scroll: false });
  });
  // An address with the id of a section of the Network tab (`#tailnet`, `#egress`) scrolls to it once the tab has drawn it.
  createEffect(() => {
    const hash = loc.hash.slice(1);
    if (!ready() || !env() || tab() !== "network" || !(hash === "tailnet" || hash === "egress" || hash === "certs"))
      return;
    requestAnimationFrame(() => document.getElementById(hash)?.scrollIntoView());
  });
  return (
    <>
      <div class="page-head">
        <nav class="crumbs" aria-label="Breadcrumb">
          <A href="/">Environments</A> <span aria-hidden="true">/</span>
        </nav>
        <Show when={env()}>{(e) => <EnvKind env={e()} />}</Show>
        <PageTitle title={params.env}>
          <span class="mono">{params.env}</span>
        </PageTitle>
      </div>
      <Show when={q.data} fallback={<Loading what="environment" />}>
        <Show
          when={env()}
          fallback={
            <>
              <Empty page title="That environment doesn't exist">
                <p>
                  It may have been forgotten, or the name is wrong. An environment launched from a box goes away with
                  its machine.
                </p>
                <A class="btn" href="/">
                  Back to environments
                </A>
              </Empty>
              <KeptVolumes env={params.env} />
            </>
          }
        >
          {(e) => (
            <>
              <EnvironmentCard env={e()} link={false} usage />
              <Show when={ready()} fallback={<Loading what="the environment's sections" />}>
                <PageTabs
                  label="Environment sections"
                  tabs={tabs()}
                  value={tab()}
                  onChange={(v) => navigate(hrefOf(v as EnvTab))}
                  class="env-tabs"
                  data-testid="env-tabs"
                >
                  <Switch>
                    <Match when={tab() === "network"}>
                      <EnvTailnetKey env={e().name} />
                      <EnvEgress env={e().name} />
                      <EnvCerts env={e().name} />
                    </Match>
                    <Match when={tab() === "volumes"}>
                      <EnvVolumes env={e()} />
                    </Match>
                    <Match when={tab() === "plugins"}>
                      <EnvPlugins env={e().name} />
                    </Match>
                    <Match when={tab() === "gossip"}>
                      <EnvGossip env={e().name} />
                    </Match>
                    <Match when={tab() === "jobs"}>
                      <JobsQueue env={e().name} />
                    </Match>
                    <Match when={tab() === "snapshots"}>
                      <h2 class="sr-only">Snapshots</h2>
                      <EnvSnapshots env={e()} />
                    </Match>
                    <Match when={tab() === "activity"}>
                      <EnvActivity env={e().name} />
                    </Match>
                  </Switch>
                </PageTabs>
              </Show>
            </>
          )}
        </Show>
      </Show>
    </>
  );
}

/** The Activity tab: the last changes of the environment (operations, volumes, network rules), and the way to all of them. */
function EnvActivity(p: { env: string }) {
  const changes = useChanges(() => ({ environment: p.env, limit: 20 }));
  return (
    <section aria-labelledby="env-activity" data-testid="env-activity">
      <h2 id="env-activity" class="sr-only">
        Recent activity
      </h2>
      <Show when={changes.isError}>
        <Notice tone="bad" role="alert">
          Couldn't load the changes. {changes.error?.message}
        </Notice>
      </Show>
      <Show
        when={changes.data}
        fallback={
          <Show when={!changes.isError}>
            <Loading what="the activity" />
          </Show>
        }
      >
        <Show
          when={changes.data!.entries.length > 0}
          fallback={
            <div class="card">
              <EmptyLine card>No changes yet.</EmptyLine>
            </div>
          }
        >
          <ChangeTable entries={changes.data!.entries} caption={`Recent activity of ${p.env}`} />
          <p class="hint">
            <A href={activityHref({ env: p.env })} data-testid="env-activity-all">
              All the activity of {p.env}
            </A>
            , with filters
          </p>
        </Show>
      </Show>
    </section>
  );
}
