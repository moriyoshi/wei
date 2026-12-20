import { createSignal, For, Show } from "solid-js";
import type { LogRecord } from "../../api/types";
import { CopyButton } from "../CopyButton";
import { Modal } from "../Modal";
import { Notice } from "../ui";
import { isMargin, marginWords, pieceText, pieces, fullTimeOf, countControls } from "../../lib/logs";
import { MessageText } from "./LogList";

/** Showing everything of a long message is a page of its own; the first part is enough to read, the rest is a press away. */
const SHOWN = 20_000;

/** A record as JSON that has no character that must not act: what JSON does not escape (an override, a zero width space) is. */
export function safeJSON(r: LogRecord): string {
  return JSON.stringify(r, null, 2).replace(
    /[\u007f-\u009f\u00ad\u061c\u180e\u200b-\u200f\u2028\u2029\u202a-\u202e\u2060-\u2064\u2066-\u2069\ufeff\ufff9-\ufffb]/g,
    (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, "0")}`,
  );
}

/** What is visible of a line, as text that is safe to paste anywhere: the marks stand for the characters that are not. */
export function lineAsText(r: LogRecord): string {
  if (isMargin(r)) return `${fullTimeOf(r.received_at)}  ${marginWords(r)}`;
  const msg = pieceText(pieces(r.message ?? "", { newline: "keep" }));
  const who = pieceText(pieces(r.unit || r.identifier || "", { newline: "mark" }));
  return `${fullTimeOf(r.received_at)}  ${r.severity ?? ""}  ${who}: ${msg}`;
}

/** The details of one line: every field it has, with what must not act made visible, and ways to take it away. */
export function LogDetails(p: {
  record: LogRecord | undefined;
  onClose: () => void;
  onUnit: (u: string) => void;
  onBoot: (b: string) => void;
  /** the trace the line was written in: filter by it, or open it as a waterfall */
  onTrace?: (t: string) => void;
  onOpenTrace?: (t: string) => void;
}) {
  const [all, setAll] = createSignal(false);
  const rec = () => p.record;
  const long = () => (rec()?.message?.length ?? 0) > SHOWN;
  const msg = () => pieces(rec()?.message ?? "", { newline: "keep", ...(all() ? {} : { max: SHOWN }) });
  const row = (label: string, value: string | undefined) => (
    <Show when={value}>
      <dt>{label}</dt>
      <dd>
        <MessageText pieces={pieces(value!, { newline: "mark", max: 1200 })} />
      </dd>
    </Show>
  );
  return (
    <Modal
      open={!!rec()}
      onClose={() => {
        setAll(false);
        p.onClose();
      }}
      title={rec() && isMargin(rec()!) ? "Log note" : "Log line"}
    >
      <Show when={rec()}>
        {(r) => (
          <div class="stack log-details">
            <Show when={isMargin(r())}>
              <p class="m-0">{marginWords(r())}</p>
            </Show>
            <dl class="log-dl">
              <dt>Received</dt>
              <dd>
                {fullTimeOf(r().received_at)} <span class="muted">(the host's clock; lines are in this order)</span>
              </dd>
              <dt>The machine said</dt>
              <dd>
                {fullTimeOf(r().time)}
                <Show when={r().time_skewed}>
                  {" "}
                  <span class="log-flag">clock differs</span>{" "}
                  <span class="muted">more than a minute from the host's</span>
                </Show>
              </dd>
              <Show when={r().severity}>
                <dt>Severity</dt>
                <dd>{r().severity}</dd>
              </Show>
              <Show when={r().source === "otlp"}>
                <dt>Where from</dt>
                <dd>
                  An application, over OpenTelemetry <span class="muted">(its service name is the unit)</span>
                </dd>
              </Show>
              <Show when={r().trace_id}>
                <dt>Trace</dt>
                <dd class="mono" data-testid="log-trace">
                  {r().trace_id}
                </dd>
              </Show>
              <Show when={r().span_id}>
                <dt>Span</dt>
                <dd class="mono">{r().span_id}</dd>
              </Show>
              {row("Unit", r().unit)}
              {row("Identifier", r().identifier)}
              <Show when={r().pid !== undefined}>
                <dt>Process</dt>
                <dd>{r().pid}</dd>
              </Show>
              {row("Start of the machine", r().boot)}
              <dt>Record</dt>
              <dd>
                {r().kind} <span class="muted mono">{r().id}</span>
              </dd>
            </dl>
            <Show when={!isMargin(r())}>
              <div class="field">
                <span class="label" id="log-msg-h">
                  Message
                </span>
                <Show when={r().truncated}>
                  <Notice tone="info">
                    The daemon cut this message: it keeps the first part of a long one (at most 64 KiB). What is shown
                    is that part.
                  </Notice>
                </Show>
                <Show when={(r().control ?? countControls(r().message ?? "")) > 0}>
                  <Notice tone="info">
                    The message has {r().control ?? countControls(r().message ?? "")} control or direction-changing
                    characters. They are shown as marks like <span class="log-mark">‹ESC›</span> and were not acted on.
                  </Notice>
                </Show>
                <pre class="log-pre" aria-labelledby="log-msg-h" tabindex="0">
                  <MessageText pieces={msg()} />
                </pre>
                <Show when={long() && !all()}>
                  <button type="button" class="btn small" onClick={() => setAll(true)}>
                    Show all {(r().message?.length ?? 0).toLocaleString("en-US")} characters
                  </button>
                </Show>
              </div>
            </Show>
            <Show when={r().fields && Object.keys(r().fields!).length > 0}>
              <div class="field">
                <span class="label">
                  {r().source === "otlp" ? "Attributes the application sent" : "Other fields of the journal"}
                </span>
                <dl class="log-dl">
                  <For each={Object.entries(r().fields!)}>
                    {([k, v]) => (
                      <>
                        <dt>
                          <MessageText pieces={pieces(k, { newline: "mark", max: 100 })} />
                        </dt>
                        <dd>
                          <MessageText pieces={pieces(v, { newline: "mark", max: 1200 })} />
                        </dd>
                      </>
                    )}
                  </For>
                </dl>
              </div>
            </Show>
            <div class="row log-actions">
              <CopyButton small label="Copy the line" text={() => lineAsText(r())} />
              <CopyButton small label="Copy as JSON" text={() => safeJSON(r())} />
              <Show when={r().unit || r().identifier}>
                <button type="button" class="btn small" onClick={() => p.onUnit((r().unit || r().identifier)!)}>
                  Only this unit
                </button>
              </Show>
              <Show when={r().boot}>
                <button type="button" class="btn small" onClick={() => p.onBoot(r().boot!)}>
                  Only this start
                </button>
              </Show>
              <Show when={r().trace_id && p.onTrace}>
                <button type="button" class="btn small" onClick={() => p.onTrace!(r().trace_id!)}>
                  Only this trace
                </button>
              </Show>
              <Show when={r().trace_id && p.onOpenTrace}>
                <button type="button" class="btn small" onClick={() => p.onOpenTrace!(r().trace_id!)}>
                  Open the trace
                </button>
              </Show>
              <button type="button" class="btn small" onClick={p.onClose}>
                Close
              </button>
            </div>
            <p class="hint m-0">
              Copying puts the marks on the clipboard, never the characters themselves: pasted into a terminal it does
              nothing.
            </p>
          </div>
        )}
      </Show>
    </Modal>
  );
}
