import type { Environment, IncusConfigHeld } from "../api/types";
import { plain } from "./egress";

// What the tray and the machine page say of the `incus_config` keys that a Vagrantfile sets and that are not on the daemon's list. The keys,
// their values and the reasons come from the daemon (a key and its value from a Vagrantfile, which a guest may have written), and go through
// `plain` where they are shown.

/** The words for what kind of reason a key is held for. */
export const CLASS_WORDS: Record<string, string> = {
  raw: "Raw configuration",
  privilege: "More privilege",
  host: "Reaches the host",
  network: "The guest's network",
  management: "Gets in the daemon's way",
  unchecked: "Not judged",
  unknown: "Unknown option",
  value: "Value outside the bounds",
};

export const classWords = (c: string) => CLASS_WORDS[c] ?? c;

export interface HeldMachine {
  env: string;
  machine: string;
  /** The keys that wait for an answer (pending). */
  held: IncusConfigHeld[];
  n: number;
}

/** The machines that have keys waiting for a person, in the order the environments list them. */
export function machinesWithHeld(envs: readonly Environment[] | undefined): HeldMachine[] {
  const out: HeldMachine[] = [];
  for (const e of envs ?? [])
    for (const m of e.machines) {
      const held = (m.incus_config?.held ?? []).filter((h) => h.state === "pending");
      if (held.length) out.push({ env: e.name, machine: m.name, held, n: held.length });
    }
  return out;
}

/** What identifies the question: the machine and the keys with their values, so that a changed value is a new question. */
export const heldKey = (m: Pick<HeldMachine, "env" | "machine" | "held">) =>
  `incus-config:${m.env}/${m.machine}:${m.held.map((h) => `${h.key}=${h.value}`).join("\n")}`;

/** The value as a person reads it: one line, clipped, and never a control character. */
export function valueWords(v: string, max = 120): string {
  const one = plain(v.replace(/\s+/g, " ")).trim();
  const chars = [...one];
  return chars.length > max ? `${chars.slice(0, max - 1).join("")}…` : one;
}

export const heldAnnouncement = (m: Pick<HeldMachine, "machine" | "n">, waiting: number) =>
  `The Vagrantfile of ${plain(m.machine)} sets ${m.n === 1 ? "an Incus option" : `${m.n} Incus options`} that ${
    m.n === 1 ? "is" : "are"
  } not on the list of safe ones. ${m.n === 1 ? "It is" : "They are"} not applied until you allow ${m.n === 1 ? "it" : "them"}.${
    waiting > 1 ? ` ${waiting} requests wait.` : ""
  }`;

/** How a key of the machine's spec stands, for the machine page: applied (on the list), waiting, declined or allowed by a person. */
export function keyState(
  ic:
    | {
        held?: readonly IncusConfigHeld[];
        allowed?: readonly { key: string; value: string }[];
      }
    | undefined,
  key: string,
  value: string,
): "applied" | "pending" | "declined" | "allowed" {
  const h = ic?.held?.find((x) => x.key === key && x.value === value);
  if (h) return h.state === "declined" ? "declined" : "pending";
  if (ic?.allowed?.some((x) => x.key === key && x.value === value)) return "allowed";
  return "applied";
}
