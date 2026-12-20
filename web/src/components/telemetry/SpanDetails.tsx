import { For, Show } from "solid-js";
import type { Span } from "../../api/types";
import { fullTimeOf, pieces } from "../../lib/logs";
import { durationText, isError, MAX_KEY, MAX_NAME, MAX_VALUE, splitAttrs } from "../../lib/telemetry";
import { CopyButton } from "../CopyButton";
import { MessageText } from "../logs/LogList";
import { AppText } from "./Text";
import { Badge } from "../ui";

function Attrs(p: { title: string; attrs: [string, string][]; note?: string }) {
  return (
    <Show when={p.attrs.length > 0}>
      <div class="field">
        <span class="label">{p.title}</span>
        <Show when={p.note}>
          <span class="hint">{p.note}</span>
        </Show>
        <dl class="kv dense">
          <For each={p.attrs}>
            {([k, v]) => (
              <>
                <dt>
                  <AppText text={k} limit={MAX_KEY} max={200} />
                </dt>
                <dd>
                  <AppText text={v} limit={MAX_VALUE} />
                </dd>
              </>
            )}
          </For>
        </dl>
      </div>
    </Show>
  );
}

/** Everything of one span, beside the waterfall: what the application said about it, and what the daemon added. */
export function SpanDetails(p: { span: Span; traceStart: number; onClose: () => void }) {
  const s = () => p.span;
  const offset = () => (Date.parse(s().start) - p.traceStart) * 1e6;
  const attrs = () => splitAttrs(s().attributes);
  const res = () => splitAttrs(s().resource);
  return (
    <aside class="span-details stack" aria-label="Span details" data-testid="span-details">
      <div class="row row-between">
        <h3 class="group-title">
          <AppText text={s().name} limit={MAX_NAME} max={MAX_NAME} />
        </h3>
        <button type="button" class="btn small" onClick={p.onClose}>
          Close
        </button>
      </div>
      <dl class="kv dense">
        <Show when={s().service}>
          <dt>Service</dt>
          <dd>
            <AppText text={s().service} max={120} />
          </dd>
        </Show>
        <dt>Status</dt>
        <dd>
          <Badge tone={isError(s()) ? "bad" : s().status_code === "OK" ? "ok" : ""}>{s().status_code ?? "unset"}</Badge>
          <Show when={s().status_message}>
            {" "}
            <AppText text={s().status_message} max={1200} />
          </Show>
        </dd>
        <Show when={s().kind}>
          <dt>Kind</dt>
          <dd>{s().kind}</dd>
        </Show>
        <dt>Started</dt>
        <dd>
          {fullTimeOf(s().start)} <span class="muted">(+{durationText(offset())} from the start of the trace)</span>
          <Show when={s().time_skewed}>
            {" "}
            <span
              class="tag"
              title="The application's clock was far from the host's: the start is when the span arrived."
            >
              clock differs
            </span>
          </Show>
        </dd>
        <dt>Duration</dt>
        <dd>{durationText(s().duration_ns)}</dd>
        <dt>Span</dt>
        <dd class="mono">{s().span_id}</dd>
        <Show when={s().parent_span_id}>
          <dt>Parent</dt>
          <dd class="mono">{s().parent_span_id}</dd>
        </Show>
      </dl>
      <Attrs title="Attributes" attrs={attrs().app} />
      <Show when={(s().events ?? []).length > 0}>
        <div class="field">
          <span class="label">Events</span>
          <ul class="span-events">
            <For each={s().events}>
              {(ev) => (
                <li>
                  <strong>
                    <MessageText
                      pieces={pieces(ev.name, {
                        newline: "mark",
                        max: MAX_NAME,
                      })}
                    />
                  </strong>{" "}
                  <span class="muted">+{durationText((Date.parse(ev.time) - p.traceStart) * 1e6)}</span>
                  <Show when={ev.attributes && Object.keys(ev.attributes).length > 0}>
                    <dl class="kv dense">
                      <For each={Object.entries(ev.attributes!).sort(([a], [b]) => a.localeCompare(b))}>
                        {([k, v]) => (
                          <>
                            <dt>
                              <AppText text={k} limit={MAX_KEY} max={200} />
                            </dt>
                            <dd>
                              <AppText text={v} limit={MAX_VALUE} />
                            </dd>
                          </>
                        )}
                      </For>
                    </dl>
                  </Show>
                </li>
              )}
            </For>
          </ul>
        </div>
      </Show>
      <Attrs title="Resource" attrs={res().app} note="What the application said about itself." />
      <Attrs
        title="Added by the daemon"
        attrs={[...attrs().daemon, ...res().daemon]}
        note="These are the daemon's word, not the application's."
      />
      <div class="row">
        <CopyButton small label="Copy the span id" text={() => s().span_id} />
      </div>
    </aside>
  );
}
