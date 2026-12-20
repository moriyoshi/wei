import { createMemo, createSignal, For, lazy, Show, Suspense } from "solid-js";
import { A, useParams } from "@solidjs/router";
import { cancelWithToast } from "../api/actions";
import { useEnvironments, useOperation, useRecentOperations } from "../api/queries";
import type { OperationStatus } from "../api/types";
import { Empty, Loading, Notice, OpStatus, PageTitle, Time } from "../components/ui";
import { duration } from "../lib/format";
import { label } from "../lib/rules";

const OperationLogView = lazy(() => import("../components/OperationLogView"));

export function ActivityPage() {
  const [env, setEnv] = createSignal("");
  const [status, setStatus] = createSignal<"" | OperationStatus>("");
  const envs = useEnvironments();
  const ops = useRecentOperations(() => env() || undefined);
  const rows = createMemo(() => (ops.data ?? []).filter((o) => !status() || o.status === status()));
  return (
    <>
      <div class="page-head">
        <PageTitle title="Activity" />
        <span class="page-sub">Recent operations, newest first</span>
      </div>
      <div class="row mb-4">
        <div class="field">
          <label for="act-env">Environment</label>
          <select id="act-env" class="select" value={env()} onChange={(e) => setEnv(e.currentTarget.value)}>
            <option value="">All</option>
            <For each={envs.data}>{(e) => <option value={e.name}>{e.name}</option>}</For>
          </select>
        </div>
        <div class="field">
          <label for="act-status">Status</label>
          <select
            id="act-status"
            class="select"
            value={status()}
            onChange={(e) => setStatus(e.currentTarget.value as OperationStatus | "")}
          >
            <option value="">Any</option>
            <option value="running">Running</option>
            <option value="succeeded">Succeeded</option>
            <option value="failed">Failed</option>
            <option value="cancelled">Cancelled</option>
          </select>
        </div>
      </div>
      <Show when={ops.isError}>
        <Notice tone="bad" role="alert">
          Couldn't load operations. {ops.error?.message}
        </Notice>
      </Show>
      <Show
        when={ops.data}
        fallback={
          <Show when={!ops.isError}>
            <Loading what="operations" />
          </Show>
        }
      >
        <Show
          when={rows().length > 0}
          fallback={
            <Empty title="No operations to show">
              <p class="m-0">Operations appear here when you or the CLI run an action.</p>
            </Empty>
          }
        >
          <div class="card table-wrap">
            <table class="t act-end">
              <thead>
                <tr>
                  <th>Action</th>
                  <th>Where</th>
                  <th>Status</th>
                  <th class="hide-sm">Started</th>
                  <th class="hide-sm">Took</th>
                  <th>
                    <span class="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                <For each={rows()}>
                  {(o) => (
                    <tr>
                      <td>
                        {label(o.action)}
                        <div class="hint show-sm">
                          <Time iso={o.created_at} />
                        </div>
                      </td>
                      <td>
                        <span class="mono">{o.environment ?? "-"}</span>
                        <Show when={o.machines?.length}>
                          <span class="hint mono"> {o.machines!.join(", ")}</span>
                        </Show>
                        <Show when={o.error}>
                          <div class="field-error">{o.error}</div>
                        </Show>
                      </td>
                      <td>
                        <OpStatus status={o.status} />
                      </td>
                      <td class="hide-sm">
                        <Time iso={o.created_at} />
                      </td>
                      <td class="hide-sm">{duration(o.created_at, o.finished_at)}</td>
                      <td class="nowrap-lg">
                        <span class="row-inline">
                          <A href={`/activity/${o.id}`}>Log</A>
                          <Show when={o.status === "running"}>
                            <button type="button" class="btn small" onClick={() => void cancelWithToast(o.id)}>
                              Cancel
                            </button>
                          </Show>
                        </span>
                      </td>
                    </tr>
                  )}
                </For>
              </tbody>
            </table>
          </div>
        </Show>
      </Show>
    </>
  );
}

export function OperationPage() {
  const params = useParams<{ id: string }>();
  const q = useOperation(() => params.id);
  return (
    <>
      <div class="page-head">
        <nav class="crumbs" aria-label="Breadcrumb">
          <A href="/activity">Activity</A> <span aria-hidden="true">/</span>
        </nav>
        <PageTitle title={q.data ? `${label(q.data.action)} log` : "Operation log"}>
          {q.data ? label(q.data.action) : "Operation"} <span class="mono muted">{params.id.slice(0, 8)}</span>
        </PageTitle>
        <Show when={q.data}>
          <OpStatus status={q.data!.status} />
          <Show when={q.data!.status === "running"}>
            <button type="button" class="btn small danger" onClick={() => void cancelWithToast(q.data!.id)}>
              Cancel operation
            </button>
          </Show>
        </Show>
      </div>
      <Show when={q.isError}>
        <Empty page title="That operation isn't known">
          <p class="m-0">{q.error?.message} Old operations are cleaned up after a while.</p>
          <A class="btn" href="/activity">
            Back to activity
          </A>
        </Empty>
      </Show>
      <Show when={q.data}>
        {(o) => (
          <>
            <p class="page-sub">
              <Show when={o().environment}>
                In <span class="mono">{o().environment}</span>
                {o().machines?.length ? (
                  <>
                    {" "}
                    on <span class="mono">{o().machines!.join(", ")}</span>
                  </>
                ) : null}
                .{" "}
              </Show>
              Started <Time iso={o().created_at} />.
            </p>
            <Show when={o().error}>
              <Notice tone="bad" role="alert">
                {o().error}
              </Notice>
            </Show>
            <Suspense fallback={<Loading what="the log viewer" />}>
              <OperationLogView id={params.id} />
            </Suspense>
          </>
        )}
      </Show>
    </>
  );
}
