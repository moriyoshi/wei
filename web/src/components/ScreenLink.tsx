import { Show } from "solid-js";
import { useScreens } from "../api/queries";
import type { Environment, Machine } from "../api/types";
import { screenLinkState } from "../lib/screen";
import { ActionLink } from "./Reason";

export const screenHref = (env: string, machine: string) =>
  `/environments/${encodeURIComponent(env)}/machines/${encodeURIComponent(machine)}/screen`;

/**
 * Opens the machine's screen tab, where one kind of screen is chosen. Like the terminal link it is a real
 * link, so it can go to a new tab. It shows only for a machine that runs, and only once the daemon has said
 * what the machine can show: nothing is offered that is not there.
 */
export function ScreenLink(p: { env: Environment; m: Machine; small?: boolean; named?: boolean }) {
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
  return (
    <Show when={st().show}>
      <ActionLink
        href={screenHref(p.env.name, p.m.name)}
        enabled={enabled()}
        reason={reason() === undefined ? undefined : `Screen unavailable: ${reason()}`}
        small={p.small}
        label={p.named ? `Open screen of ${p.m.name}` : undefined}
      >
        Open screen
      </ActionLink>
    </Show>
  );
}
