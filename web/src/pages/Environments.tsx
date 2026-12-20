import { EnvKind } from "../components/EnvSource";
import { EnvTailnetKey } from "../components/EnvTailnetKey";
import { For, Show } from "solid-js";
import { A, useParams } from "@solidjs/router";
import { useEnvironments, useRecentOperations } from "../api/queries";
import { EnvironmentCard } from "../components/EnvironmentCard";
import { EnvSnapshots } from "../components/EnvSnapshots";
import { Empty, Loading, PageTitle, OpStatus, Time } from "../components/ui";
import { label } from "../lib/rules";
import { CLI } from "../lib/cli";
import { decodeParam } from "../lib/format";

export function EmptyEnvironments() {
  return (
    <Empty title="No environments yet">
      <p class="m-0 max-w-xl">
        An environment is a group of machines. You can launch a machine straight from a box, an image that is already on
        this host, or add one first.
      </p>
      <div class="row">
        <A class="btn primary" href="/boxes">
          Launch from a box
        </A>
      </div>
      <p class="m-0 max-w-xl">
        To work on a project instead, go to its folder in a terminal and run <code class="mono">{CLI} up</code>. The
        environment shows up here as soon as <span class="mono">{CLI}</span> sends it.
      </p>
    </Empty>
  );
}

export function EnvironmentPage() {
  const raw = useParams<{ env: string }>();
  const params = {
    get env() {
      return decodeParam(raw.env);
    },
  };
  const q = useEnvironments();
  const env = () => q.data?.find((e) => e.name === params.env);
  const ops = useRecentOperations(() => params.env);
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
            <Empty page title="That environment doesn't exist">
              <p class="m-0">
                It may have been forgotten, or the name is wrong. An environment launched from a box goes away with its
                machine.
              </p>
              <A class="btn" href="/">
                Back to environments
              </A>
            </Empty>
          }
        >
          {(e) => (
            <>
              <EnvironmentCard env={e()} link={false} usage />
              <EnvTailnetKey env={e().name} />
              <h2 class="section-label">Snapshots</h2>
              <EnvSnapshots env={e()} />
              <h2 class="section-label">Recent operations</h2>
              <div class="card table-wrap">
                <Show when={ops.data?.length} fallback={<p class="card-body muted m-0">No operations yet.</p>}>
                  <table class="t act-end">
                    <thead>
                      <tr>
                        <th>Action</th>
                        <th>Machines</th>
                        <th>Status</th>
                        <th class="hide-sm">Started</th>
                        <th>
                          <span class="sr-only">Log</span>
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      <For each={ops.data!.slice(0, 10)}>
                        {(o) => (
                          <tr>
                            <td>{label(o.action)}</td>
                            <td class="mono">{(o.machines ?? []).join(", ")}</td>
                            <td>
                              <OpStatus status={o.status} />
                            </td>
                            <td class="hide-sm">
                              <Time iso={o.created_at} />
                            </td>
                            <td>
                              <A href={`/activity/${o.id}`}>Log</A>
                            </td>
                          </tr>
                        )}
                      </For>
                    </tbody>
                  </table>
                </Show>
              </div>
            </>
          )}
        </Show>
      </Show>
    </>
  );
}
