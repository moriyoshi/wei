import { Show } from "solid-js";
import { useNavigate } from "@solidjs/router";
import type { Environment, Machine } from "../api/types";
import { terminalAvailability } from "../lib/rules";

export const terminalHref = (env: string, machine: string) =>
  `/environments/${encodeURIComponent(env)}/machines/${encodeURIComponent(machine)}/terminal`;

/**
 * Opens the machine's terminal. It is always one element: a real link while the terminal can open, so
 * it can go to a new tab, and the same element without an address, marked disabled, while it can't.
 * That way it turns active by itself without losing the keyboard focus, and the reason stays on screen.
 */
export function TerminalLink(p: {
  env: Environment;
  m: Machine;
  /** The main action of its place, when the machine is up. */
  primary?: boolean;
  small?: boolean;
  /** Names the machine in the accessible name, for places that show several. */
  named?: boolean;
  /** Called when the link is followed inside the app, so a dialog around it can close. */
  onNavigate?: () => void;
}) {
  const navigate = useNavigate();
  const can = () => terminalAvailability(p.m);
  const href = () => (can().enabled ? terminalHref(p.env.name, p.m.name) : undefined);
  const whyId = () => `terminal-why-${p.env.name}-${p.m.name}`.replace(/[^A-Za-z0-9_-]/g, "_");
  return (
    <span class="open-action">
      <a
        class={`btn ${p.small ? "small" : ""} ${p.primary && can().enabled ? "primary" : ""}`}
        href={href()}
        role={can().enabled ? undefined : "link"}
        aria-disabled={can().enabled ? undefined : "true"}
        tabindex={can().enabled ? undefined : 0}
        aria-label={p.named ? `Open terminal in ${p.m.name}` : undefined}
        aria-describedby={can().enabled ? undefined : whyId()}
        onClick={(e) => {
          if (!can().enabled) return e.preventDefault();
          // Let the browser handle new-tab clicks; stay inside the app otherwise.
          if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
          e.preventDefault();
          p.onNavigate?.();
          navigate(href()!);
        }}
        onKeyDown={(e) => {
          // A link without an address does nothing on Enter; say so rather than looking broken.
          if (!can().enabled && e.key === "Enter") e.preventDefault();
        }}
      >
        Open terminal
      </a>
      <Show when={!can().enabled}>
        <span id={whyId()} class="hint open-why">
          Terminal unavailable: {can().reason}
        </span>
      </Show>
    </span>
  );
}
