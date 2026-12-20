import type { Environment, Machine } from "../api/types";
import { terminalAvailability } from "../lib/rules";
import { ActionLink } from "./Reason";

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
  const can = () => terminalAvailability(p.m);
  return (
    <ActionLink
      href={terminalHref(p.env.name, p.m.name)}
      enabled={can().enabled}
      reason={`Terminal unavailable: ${can().reason}`}
      primary={p.primary}
      small={p.small}
      label={p.named ? `Open terminal in ${p.m.name}` : undefined}
      onNavigate={p.onNavigate}
    >
      Open terminal
    </ActionLink>
  );
}
