import { createMemo, createSignal, lazy, Show, Suspense, For } from "solid-js";
import { cancelWithToast } from "../../api/actions";
import { useRecentOperations } from "../../api/queries";
import type { Environment, Machine } from "../../api/types";
import { Loading, OpStatus, Time } from "../../components/ui";
import { label } from "../../lib/rules";

const OperationLogView = lazy(() => import("../../components/OperationLogView"));

export function LogTab(p: { env: Environment; m: Machine }) {
  const ops = useRecentOperations(() => p.env.name);
  const mine = createMemo(() => (ops.data ?? []).filter((o) => (o.machines ?? []).includes(p.m.name)));
  const [picked, setPicked] = createSignal<string>();
  const current = () => picked() ?? p.m.operation ?? mine()[0]?.id;
  const op = () => mine().find((o) => o.id === current());

  return (
    <section class="card" aria-labelledby="log-h">
      <h2 id="log-h" class="card-head section-title">
        Operations
      </h2>
      <div class="card-body stack">
        <Show
          when={mine().length > 0 || p.m.operation}
          fallback={
            <p class="muted m-0">
              {ops.isLoading
                ? "Loading operations..."
                : "No operations have run on this machine yet. Output from up, provision and other actions shows here."}
            </p>
          }
        >
          <div class="row row-end">
            <div class="field grow">
              <label for="log-op">Operation</label>
              <select id="log-op" class="select" value={current()} onChange={(e) => setPicked(e.currentTarget.value)}>
                <Show when={p.m.operation && !mine().some((o) => o.id === p.m.operation)}>
                  <option value={p.m.operation}>Running now</option>
                </Show>
                <For each={mine()}>
                  {(o) => (
                    <option value={o.id}>
                      {label(o.action)}, {o.status}, {new Date(o.created_at).toLocaleString("en")}
                    </option>
                  )}
                </For>
              </select>
            </div>
            <Show when={op()}>
              <span class="row">
                <OpStatus status={op()!.status} />
                <Time iso={op()!.created_at} />
                <Show when={op()!.status === "running"}>
                  <button type="button" class="btn small danger" onClick={() => void cancelWithToast(op()!.id)}>
                    Cancel operation
                  </button>
                </Show>
              </span>
            </Show>
          </div>
          <Show when={current()} keyed>
            {(id) => (
              <Suspense fallback={<Loading what="the log viewer" />}>
                <OperationLogView id={id} />
              </Suspense>
            )}
          </Show>
        </Show>
      </div>
    </section>
  );
}
