import { For, type JSX } from "solid-js";
import { Tabs } from "@kobalte/core/tabs";

/**
 * The tabs of a page (an environment's sections, a machine's): one list, one panel that stays mounted (`forceMount`; the page puts
 * the selected section in it). The page owns the route: `value` is the selected id and `onChange` goes to that tab's address.
 */
export function PageTabs(p: {
  /** The list's accessible name ("Machine sections"). */
  label: string;
  tabs: readonly (readonly [id: string, words: string])[];
  value: string;
  onChange: (id: string) => void;
  /** Added to `tabs-root` (a page's own hook for its CSS). */
  class?: string;
  "data-testid"?: string;
  children: JSX.Element;
}) {
  return (
    <Tabs value={p.value} onChange={p.onChange} class={`tabs-root ${p.class ?? ""}`} data-testid={p["data-testid"]}>
      <Tabs.List class="tabs" aria-label={p.label}>
        <For each={p.tabs}>
          {([id, words]) => (
            <Tabs.Trigger value={id} class="tab">
              {words}
            </Tabs.Trigger>
          )}
        </For>
      </Tabs.List>
      <Tabs.Content value={p.value} forceMount class="tabs-panel">
        {p.children}
      </Tabs.Content>
    </Tabs>
  );
}
