import { For, Show } from "solid-js";
import type { ShippedPlugin } from "../api/types";
import { plain } from "../lib/egress";

/** The title of a plugin by its name; a name the daemon doesn't ship is shown as it is. */
export const pluginTitle = (list: readonly ShippedPlugin[], name: string) =>
  plain(list.find((x) => x.name === name)?.title ?? name);

/**
 * What a box suggests, as a line of words: the titles of the plugins it suggests, and the names the daemon doesn't have marked as unavailable.
 * Empty when it suggests none.
 */
export function suggestedLine(list: readonly ShippedPlugin[], names: readonly string[] | undefined): string {
  return (names ?? [])
    .map((n) => (list.some((x) => x.name === n) ? pluginTitle(list, n) : `${n} (unavailable)`))
    .join(", ");
}

/**
 * The plugins a box suggests, as boxes to tick: one for each plugin that ships with the daemon, and one for each suggested name the daemon does not
 * have, marked unavailable and still there to be unticked. A suggestion turns nothing on: the launch dialog offers the ticked ones.
 */
export function SuggestedPlugins(p: {
  /** The plugins that ship with the daemon. */
  list: readonly ShippedPlugin[];
  /** The names suggested. */
  value: readonly string[];
  onChange: (names: string[]) => void;
  /** Distinguishes the boxes when the picker is on a page twice. */
  idPrefix: string;
  /** What the daemon said about the list (`/suggested_plugins/...`). */
  problem?: string;
}) {
  const unavailable = () => p.value.filter((n) => !p.list.some((x) => x.name === n));
  const set = (name: string, on: boolean) => {
    const rest = p.value.filter((n) => n !== name);
    p.onChange(on ? [...rest, name] : rest);
  };
  return (
    <div class="stack" data-testid={`${p.idPrefix}-picker`}>
      <For each={p.list}>
        {(x) => {
          const id = `${p.idPrefix}-${x.name}`;
          return (
            <label class="check">
              <input
                type="checkbox"
                id={id}
                checked={p.value.includes(x.name)}
                onChange={(e) => set(x.name, e.currentTarget.checked)}
              />
              <span>
                {plain(x.title)} <span class="mono tag">{x.name}</span>
                <span class="why">{plain(x.description)}</span>
              </span>
            </label>
          );
        }}
      </For>
      <For each={unavailable()}>
        {(n) => (
          <label class="check" data-testid={`${p.idPrefix}-unavailable-${n}`}>
            <input type="checkbox" checked onChange={(e) => set(n, e.currentTarget.checked)} />
            <span>
              <span class="mono tag">{n}</span> (unavailable)
              <span class="why">
                This daemon does not ship a plugin of that name. Untick it to drop the suggestion.
              </span>
            </span>
          </label>
        )}
      </For>
      <Show when={p.problem}>
        <span class="field-error" role="alert">
          {p.problem}
        </span>
      </Show>
    </div>
  );
}
