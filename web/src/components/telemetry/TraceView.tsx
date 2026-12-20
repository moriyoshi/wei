import { createMemo, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useQuery } from "../../api/query";
import { describeError } from "../../api/client";
import { fetchTrace } from "../../api/telemetry";
import { ApiError } from "../../api/client";
import { session } from "../../api/session";
import type { Trace } from "../../api/types";
import { fullTimeOf, pieces } from "../../lib/logs";
import { durationText, isError, layoutTrace } from "../../lib/telemetry";
import { CopyButton } from "../CopyButton";
import { Loading, Notice } from "../ui";
import { count } from "../../lib/words";
import { MessageText } from "../logs/LogList";
import { SpanDetails } from "./SpanDetails";
import { Waterfall } from "./Waterfall";

/** One trace: its spans as a waterfall, the details of the span chosen, and the way to the log lines written inside it. */
export function TraceView(p: {
  env: string;
  machine: string;
  id: string;
  span: string | undefined;
  onSpan: (id: string | undefined) => void;
  onBack: () => void;
  /** the address of the logs of this trace */
  logsHref: string;
}) {
  const q = useQuery<Trace>(() => ({
    queryKey: ["telemetry-trace", p.env, p.machine, p.id],
    queryFn: ({ signal }) => fetchTrace(p.env, p.machine, p.id, signal),
    staleTime: 30_000,
    gcTime: 60_000,
    retry: (n: number, e: unknown) => !(e instanceof ApiError && e.status < 500 && e.status !== 0) && n < 1,
    enabled: session.auth().signedIn,
  }));
  const spans = () => q.data?.spans ?? [];
  const wf = createMemo(() => layoutTrace(spans()));
  const root = () => wf().rows[0]?.span;
  const errors = () => spans().filter(isError).length;
  const picked = () => spans().find((s) => s.span_id === p.span);
  return (
    <div class="trace-view stack" data-testid="trace-view">
      <div class="row">
        <button type="button" class="btn small" onClick={p.onBack}>
          Back to traces
        </button>
        <A class="btn small" href={p.logsHref}>
          Log lines of this trace
        </A>
        <CopyButton small label="Copy the trace id" text={() => p.id} />
      </div>
      <Show
        when={!q.isError}
        fallback={
          <Notice tone="bad" role="alert">
            Couldn't read this trace. {describeError(q.error)}{" "}
            <button type="button" class="btn small" onClick={() => void q.refetch()}>
              Try again
            </button>
          </Notice>
        }
      >
        <Show when={q.data} fallback={<Loading what="the trace" />}>
          <Show
            when={spans().length > 0}
            fallback={
              <Notice tone="info" role="status" label="The trace">
                This machine has no spans of the trace <span class="mono">{p.id}</span>. It may be older than what is
                kept, or was never sent.
              </Notice>
            }
          >
            <header>
              <h3 class="group-title">
                <MessageText
                  pieces={pieces(root()?.name ?? "", {
                    newline: "mark",
                    max: 256,
                  })}
                />
              </h3>
              <p class="hint">
                <span class="mono" data-testid="trace-id">
                  {p.id}
                </span>
                {" · "}
                {fullTimeOf(wf().rows[0]!.span.start)}
                {" · "}
                {durationText(wf().total)}
                {" · "}
                {count(spans().length, "span")}
                <Show when={errors() > 0}>
                  {" · "}
                  <span class="trace-errors">{count(errors(), "error")}</span>
                </Show>
              </p>
            </header>
            <Show when={q.data?.truncated}>
              <Notice tone="info">This trace has more spans than the 5,000 that are shown.</Notice>
            </Show>
            <div class="trace-grid" classList={{ "with-details": !!picked() }}>
              <Waterfall
                spans={spans()}
                selected={p.span}
                onSelect={(id) => p.onSpan(id === p.span ? undefined : id)}
              />
              <Show when={picked()}>
                {(s) => <SpanDetails span={s()} traceStart={wf().start} onClose={() => p.onSpan(undefined)} />}
              </Show>
            </div>
            <Show when={!picked()}>
              <p class="hint">Choose a span to see its attributes and events.</p>
            </Show>
          </Show>
        </Show>
      </Show>
    </div>
  );
}
