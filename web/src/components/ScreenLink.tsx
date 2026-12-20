import { Show } from "solid-js";
import { useNavigate } from "@solidjs/router";
import { useScreens } from "../api/queries";
import type { Environment, Machine } from "../api/types";
import { screenLinkState } from "../lib/screen";

export const screenHref = (env: string, machine: string) =>
  `/environments/${encodeURIComponent(env)}/machines/${encodeURIComponent(machine)}/screen`;

/**
 * Opens the machine's screen tab, where one kind of screen is chosen. Like the terminal link it is a real
 * link, so it can go to a new tab. It shows only for a machine that runs, and only once the daemon has said
 * what the machine can show: nothing is offered that is not there.
 */
export function ScreenLink(p: { env: Environment; m: Machine; small?: boolean; named?: boolean }) {
  const navigate = useNavigate();
  // The agent's arrival changes what a desktop needs, so it is part of what the listing is asked for again on.
  const q = useScreens(
    () => p.env.name,
    () => p.m.name,
    {
      enabled: () => p.m.state === "running",
      state: () => `${p.m.state}-${p.m.agent ? "agent" : "no-agent"}`,
    },
  );
  const st = () => screenLinkState(p.m, q.data);
  const enabled = () => {
    const s = st();
    return s.show && s.enabled;
  };
  const reason = () => {
    const s = st();
    return s.show && !s.enabled ? s.reason : undefined;
  };
  const href = () => screenHref(p.env.name, p.m.name);
  const whyId = () => `screen-why-${p.env.name}-${p.m.name}`.replace(/[^A-Za-z0-9_-]/g, "_");
  return (
    <Show when={st().show}>
      <span class="open-action">
        <a
          class={`btn ${p.small ? "small" : ""}`}
          href={enabled() ? href() : undefined}
          role={enabled() ? undefined : "link"}
          aria-disabled={enabled() ? undefined : "true"}
          tabindex={enabled() ? undefined : 0}
          aria-label={p.named ? `Open screen of ${p.m.name}` : undefined}
          aria-describedby={enabled() ? undefined : whyId()}
          onClick={(e) => {
            if (!enabled()) return e.preventDefault();
            if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
            e.preventDefault();
            navigate(href());
          }}
          onKeyDown={(e) => {
            if (!enabled() && e.key === "Enter") e.preventDefault();
          }}
        >
          Open screen
        </a>
        <Show when={reason()}>
          {(r) => (
            <span id={whyId()} class="hint open-why">
              Screen unavailable: {r()}
            </span>
          )}
        </Show>
      </span>
    </Show>
  );
}
