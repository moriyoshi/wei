import { createMemo, createSignal, createUniqueId, For, Show } from "solid-js";
import type { Machine, MachineParameter } from "../../api/types";
import { IconClock } from "../../components/icons";
import { Badge } from "../../components/ui";
import { applyWords, oneLine, pendingNames, plainLines } from "../../lib/lifecycle";

/** A value is "long" when it has several lines or does not fit a line or two of a phone: it then starts folded, with a way to read it all. */
const LONG = 80;

/**
 * One answer of the machine, as text. The box's value may be hostile (control characters, a very long unbroken word, direction marks,
 * markup), so it is cleaned, shown with `white-space: pre-wrap` as text, and starts folded to the first line (two at most).
 */
function ParamValue(p: { name: string; value: string; truncated?: boolean }) {
  const id = createUniqueId();
  const text = () => plainLines(p.value);
  const lines = () => text().split("\n");
  const long = () => lines().length > 1 || [...text()].length > LONG;
  const [open, setOpen] = createSignal(false);
  const shown = () => (open() || !long() ? text() : lines()[0]!);
  const verb = () => (open() ? "Show less" : "Show all");
  return (
    <div class="param-value">
      <Show when={text() !== ""} fallback={<span class="muted">(empty)</span>}>
        <div id={id} class={`mono param-text${open() || !long() ? " open" : ""}`} data-testid="param-text">
          {shown()}
        </div>
      </Show>
      <Show when={long() || p.truncated}>
        <div class="row-inline param-more">
          <Show when={long()}>
            <button
              type="button"
              class="link-btn"
              aria-expanded={open()}
              aria-controls={id}
              aria-label={`${verb()} of ${oneLine(p.name)}`}
              onClick={() => setOpen(!open())}
            >
              {verb()}
              <Show when={lines().length > 1 && !open()}> ({lines().length} lines)</Show>
            </button>
          </Show>
          <Show when={p.truncated}>
            <span
              class="muted"
              data-testid="param-cut"
              title="The box's value is longer than the API sends, and is cut."
            >
              (cut)
            </span>
          </Show>
        </div>
      </Show>
    </div>
  );
}

/**
 * What a change of the answers needs, for one parameter: a parameter that waits for a restart says so with a tone and a word (not colour
 * alone), the others say what a change needs.
 */
function Needs(p: { apply: string; pending: boolean }) {
  return (
    <Show when={p.pending} fallback={<span data-testid="param-apply">{applyWords(p.apply)}</span>}>
      <Badge tone="warn" data-testid="param-apply" data-pending="">
        <IconClock size={12} />
        applied after restart
      </Badge>
    </Show>
  );
}

/**
 * The answers a machine has for its box's parameters (`Machine.parameters`), and what a change of each needs. It is a read view: a change is
 * made in the Vagrantfile (or `wei up -P`). The card is not there when the box has none. The service's password is never listed by the API
 * and is never shown here either (a parameter by that name is skipped, which the daemon does not send).
 */
export function ParametersCard(p: { m: Machine }) {
  // Rows are keyed by name (and its occurrence), so that a value that was opened stays open when the state is sent again.
  const rows = createMemo(() => {
    const seen = new Map<string, number>();
    return (p.m.parameters ?? [])
      .filter((x) => x.name !== "password")
      .map((x) => {
        const n = seen.get(x.name) ?? 0;
        seen.set(x.name, n + 1);
        return { key: `${n}:${x.name}`, x };
      });
  });
  const keys = createMemo(() => rows().map((r) => r.key));
  const row = (key: string): MachineParameter | undefined => rows().find((r) => r.key === key)?.x;
  const pending = createMemo(() => new Set(pendingNames(p.m)));
  return (
    <Show when={keys().length > 0}>
      <section class="card" aria-labelledby="ov-params" data-testid="parameters-pane">
        <h2 id="ov-params" class="card-head section-title">
          Parameters
        </h2>
        <div class="table-wrap">
          <table class="t params-table">
            <caption class="sr-only">Parameters of this machine, their values and what a change of each needs</caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Value</th>
                <th scope="col">A change is</th>
              </tr>
            </thead>
            <tbody>
              <For each={keys()}>
                {(k) => (
                  <Show when={row(k)}>
                    {(x) => (
                      <tr data-testid="param-row" data-param={x().name}>
                        <td class="param-name">
                          <span class="mono item-name">{oneLine(x().name)}</span>
                          <Show when={x().title}>
                            <div class="hint">{oneLine(x().title, 80)}</div>
                          </Show>
                        </td>
                        <td>
                          <ParamValue name={x().name} value={x().value} truncated={x().truncated} />
                        </td>
                        <td>
                          <Needs
                            apply={x().apply}
                            pending={x().apply === "restart" && pending().has(oneLine(x().name))}
                          />
                        </td>
                      </tr>
                    )}
                  </Show>
                )}
              </For>
            </tbody>
          </table>
        </div>
      </section>
    </Show>
  );
}
