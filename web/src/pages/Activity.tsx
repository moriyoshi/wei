import { createMemo, createSignal, For, lazy, Show, Suspense } from "solid-js";
import { A, useParams, useSearchParams } from "@solidjs/router";
import { useChanges } from "../api/changes";
import { useEnvironments, useOperation } from "../api/queries";
import { ChangeTable } from "../components/ChangeTable";
import { CancelOp, Empty, Loading, Notice, PageTitle, StatusBadge, Time } from "../components/ui";
import { BY_CHOICES, KIND_CHOICES } from "../lib/changes";
import { label } from "../lib/rules";

const OperationLogView = lazy(() => import("../components/OperationLogView"));

const PAGE = 50;
const MAX = 500;

/** One value of the address's query, or "" (it can be an array when the name is repeated). */
const one = (v: string | string[] | undefined) => (Array.isArray(v) ? (v[0] ?? "") : (v ?? ""));

/**
 * Activity: the change log (docs/web-ui.md). What changed in the environments and who changed it: operations, volumes, network rules.
 * The filters (environment, kind, by) are in the address's query, so that a view can be linked: /activity?env=shop&kind=volume.
 */
export function ActivityPage() {
  const [sp, setSp] = useSearchParams();
  const [limit, setLimit] = createSignal(PAGE);
  const env = () => one(sp.env);
  const kind = () => (KIND_CHOICES.some(([k]) => k === one(sp.kind)) ? one(sp.kind) : "");
  const by = () => (BY_CHOICES.some(([k]) => k === one(sp.by)) ? one(sp.by) : "");
  const set = (name: "env" | "kind" | "by", v: string) => {
    setLimit(PAGE);
    setSp({ [name]: v || undefined });
  };
  const envs = useEnvironments();
  const changes = useChanges(() => ({
    environment: env() || undefined,
    kind: kind() || undefined,
    by: by() || undefined,
    limit: limit(),
  }));
  const rows = () => changes.data?.entries ?? [];
  // An environment that was forgotten still has entries: the filter keeps its name.
  const envNames = createMemo(() => {
    const names = (envs.data ?? []).map((e) => e.name);
    return env() && !names.includes(env()) ? [...names, env()] : names;
  });
  return (
    <>
      <div class="page-head">
        <PageTitle title="Activity" />
        <span class="hint sub">What changed and who changed it, newest first</span>
      </div>
      <div class="row mb-4">
        <div class="field">
          <label for="act-env">Environment</label>
          <select id="act-env" class="select" value={env()} onChange={(e) => set("env", e.currentTarget.value)}>
            <option value="">All</option>
            <For each={envNames()}>{(name) => <option value={name}>{name}</option>}</For>
          </select>
        </div>
        <div class="field">
          <label for="act-kind">Kind</label>
          <select id="act-kind" class="select" value={kind()} onChange={(e) => set("kind", e.currentTarget.value)}>
            <option value="">All</option>
            <For each={KIND_CHOICES}>{([v, words]) => <option value={v}>{words}</option>}</For>
          </select>
        </div>
        <div class="field">
          <label for="act-by">Made by</label>
          <select id="act-by" class="select" value={by()} onChange={(e) => set("by", e.currentTarget.value)}>
            <option value="">Anyone</option>
            <For each={BY_CHOICES}>{([v, words]) => <option value={v}>{words}</option>}</For>
          </select>
        </div>
      </div>
      <Show when={changes.isError}>
        <Notice tone="bad" role="alert">
          Couldn't load the changes. {changes.error?.message}
        </Notice>
      </Show>
      <Show
        when={changes.data}
        fallback={
          <Show when={!changes.isError}>
            <Loading what="the changes" />
          </Show>
        }
      >
        <Show
          when={rows().length > 0}
          fallback={
            <Empty title="No changes to show">
              <p>
                Changes appear here when you, the command line or a Vagrantfile run an action or change a volume or a
                rule.
              </p>
            </Empty>
          }
        >
          <ChangeTable entries={rows()} showEnv caption="Changes, newest first" />
          <Show when={changes.data?.next_cursor && limit() < MAX}>
            <p>
              <button type="button" class="btn" onClick={() => setLimit((n) => Math.min(n + PAGE * 2, MAX))}>
                Show older
              </button>
            </p>
          </Show>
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
          <StatusBadge status={q.data!.status} />
          <Show when={q.data!.status === "running"}>
            <CancelOp id={q.data!.id} small text="Cancel operation" />
          </Show>
        </Show>
      </div>
      <Show when={q.isError}>
        <Empty page title="That operation isn't known">
          <p>{q.error?.message} Old operations are cleaned up after a while.</p>
          <A class="btn" href="/activity">
            Back to activity
          </A>
        </Empty>
      </Show>
      <Show when={q.data}>
        {(o) => (
          <>
            <p class="hint sub">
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
