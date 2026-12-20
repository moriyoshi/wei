import { createMemo, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useRecentOperations } from "../../api/queries";
import type { Environment, Machine } from "../../api/types";
import { CancelOp, EmptyLine, Loading, StatusBadge, Time } from "../../components/ui";
import { label } from "../../lib/rules";

/**
 * The Operations tab: what was done to this machine, newest first, a running one on top with Cancel. A table of Action, Status,
 * Started and a link to the log, for one machine, from the daemon's operations of this machine (`GET /operations?machine=`, filtered
 * there before the limit, so old ones are found too; the `/changes` entries are not shown, so this is not `ChangeTable`); its Machines column is there only when an operation also covered other machines. The output is on
 * the operation's own page (`/activity/:id`).
 */
export function Operations(p: { env: Environment; m: Machine }) {
  const ops = useRecentOperations(
    () => p.env.name,
    () => p.m.name,
  );
  const mine = createMemo(() => {
    const own = ops.data ?? [];
    return [...own.filter((o) => o.status === "running"), ...own.filter((o) => o.status !== "running")];
  });
  const withOthers = () => mine().some((o) => (o.machines ?? []).some((n) => n !== p.m.name));

  return (
    <section class="card" aria-labelledby="ops-h">
      <h2 id="ops-h" class="card-head group-title">
        Operations
      </h2>
      <Show
        when={mine().length > 0}
        fallback={
          <Show
            when={!ops.isLoading}
            fallback={
              <p class="card-body">
                <Loading what="operations" />
              </p>
            }
          >
            <EmptyLine card>
              No operations have run on this machine yet. What up, provision and the other actions print is in each
              operation's log.
            </EmptyLine>
          </Show>
        }
      >
        <div class="table-wrap">
          <table class="t act-end">
            <caption class="sr-only">Operations of this machine</caption>
            <thead>
              <tr>
                <th scope="col">Action</th>
                <Show when={withOthers()}>
                  <th scope="col">Machines</th>
                </Show>
                <th scope="col">Status</th>
                <th scope="col" class="hide-sm">
                  Started
                </th>
                <th scope="col">
                  <span class="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              <For each={mine()}>
                {(o) => (
                  <tr>
                    <td>{label(o.action)}</td>
                    <Show when={withOthers()}>
                      <td class="mono">{(o.machines ?? []).join(", ")}</td>
                    </Show>
                    <td>
                      <StatusBadge status={o.status} />
                    </td>
                    <td class="hide-sm">
                      <Time iso={o.created_at} />
                    </td>
                    <td>
                      <span class="row-inline">
                        <Show when={o.status === "running"}>
                          <CancelOp id={o.id} small label={`Cancel ${label(o.action)}`} />
                        </Show>
                        <A href={`/activity/${o.id}`} aria-label={`Log of ${label(o.action)}`}>
                          Log
                        </A>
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
