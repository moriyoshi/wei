import type { Machine, MachineParameter, Operation } from "../api/types";
import { middleTruncate, plain } from "./egress";
import { blockReason, type Availability, type RuleContext } from "./rules";

// What a box knows of the application inside its machine (`Machine.lifecycle`, `Machine.parameters`). Every text here is the box's word,
// and a box may be someone else's: it is shown as text, cleaned by `plain`, never as markup, and cut where it could swamp the page.

export type Apply = MachineParameter["apply"];

/** What a change of a parameter needs, in the words the Parameters card and the docs use. */
export const APPLY_WORDS: Record<Apply, string> = {
  refuse: "fixed when the machine is made",
  none: "applied at once",
  configure: "applied by the box's configure step",
  restart: "applied after a restart",
};

/** What a change needs; a word this page doesn't know is shown as the daemon says it (cleaned), not guessed at. */
export function applyWords(apply: string): string {
  return Object.hasOwn(APPLY_WORDS, apply)
    ? APPLY_WORDS[apply as Apply]
    : `unknown (${middleTruncate(plain(apply), 24)})`;
}

const NAME_MAX = 48;

/** Text of a box, on one line, cleaned and cut in the middle. */
export const oneLine = (s: string | undefined, max = NAME_MAX) => middleTruncate(plain(s).trim(), max);

/** The names of the parameters that wait for a restart, each once, as text a page may show. */
export function pendingNames(m: Pick<Machine, "lifecycle">): string[] {
  const seen = new Set<string>();
  for (const p of m.lifecycle?.pending ?? []) {
    const n = oneLine(p.name);
    if (n) seen.add(n);
  }
  return [...seen];
}

/** "a", "a and b", "a, b and c", "a, b, c, d and 3 more". */
export function joinNames(names: readonly string[], max = 4): string {
  if (names.length <= 1) return names[0] ?? "";
  if (names.length <= max) return `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;
  const rest = names.length - max;
  return `${names.slice(0, max).join(", ")} and ${rest} more`;
}

/** How long the box lets a restart take, for a person: "up to 5 minutes". */
export function restartWindow(seconds: number | undefined): string {
  const s = seconds && seconds > 0 ? seconds : 300;
  if (s < 120) return `up to ${s} seconds`;
  return `up to ${Math.ceil(s / 60)} minutes`;
}

/** A name for the snapshot that "Take a snapshot first" saves: valid for the daemon (letters, digits, `.`, `_`, `-`), and sorted by time. */
export function snapshotName(at: Date = new Date()): string {
  const t = at
    .toISOString()
    .replace(/[-:]/g, "")
    .replace(/\.\d+Z$/, "Z");
  return `wei-pre-restart-${t}`;
}

/**
 * A box's value for a parameter as text for a person: a line break and a tab stay (a certificate has lines), `\r\n` is one break, every other
 * control character, the zero-width ones and those that turn the text around (RTL marks) are replaced.
 */
export function plainLines(s: string | undefined): string {
  return (s ?? "")
    .replace(/\r\n?/g, "\n")
    .split("\n")
    .map((l) => l.split("\t").map(plain).join("\t"))
    .join("\n");
}

/** The newest `app_restart` operation of a list (the daemon sends it newest first; this does not rely on that). */
export function lastRestart(ops: readonly Operation[] | undefined): Operation | undefined {
  return (ops ?? [])
    .filter((o) => o.action === "app_restart")
    .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at))[0];
}

/** Whether "Restart application" can be pressed now, and if not, why (the reasons of the other actions' rules). */
export function restartAvailability(m: Machine, ctx: RuleContext): Availability {
  const lc = m.lifecycle;
  if (!lc?.launcher) return { enabled: false, reason: "This machine's box has no launcher to restart." };
  if (!lc.supported)
    return {
      enabled: false,
      reason: "The guest agent in this machine is too old to restart the application. Update the agent first.",
    };
  if (m.state !== "running") return { enabled: false, reason: "The machine isn't running." };
  if (lc.phase === "restarting") return { enabled: false, reason: "The application is restarting now." };
  const busy = blockReason(m, ctx);
  if (busy) return { enabled: false, reason: busy };
  return { enabled: true };
}

/**
 * The banner's sentence for a restart that failed. The daemon's error already begins "the application did not come back: ..." (and says
 * that nothing was rolled back), so that lead is not said twice; any other error follows the lead.
 */
export function failedSentence(error: string | undefined): string {
  const lead = "The application did not come back";
  const e = oneLine(error, 400);
  if (!e) return `${lead}.`;
  if (e.toLowerCase().startsWith(lead.toLowerCase())) return `${e[0]!.toUpperCase()}${e.slice(1)}`;
  return `${lead}: ${e}`;
}

/** What the banner says, for the machine now: the state it shows, or nothing. */
export type BannerView =
  | { kind: "restarting"; op?: Operation }
  | { kind: "failed"; op: Operation; names: string[] }
  | { kind: "pending"; names: string[] };

export function bannerView(m: Machine, ops: readonly Operation[] | undefined): BannerView | undefined {
  const names = pendingNames(m);
  const last = lastRestart(ops);
  if (m.lifecycle?.phase === "restarting")
    return { kind: "restarting", op: last?.status === "running" ? last : undefined };
  if (names.length === 0) return undefined;
  // A restart that failed is not rolled back, so the change stays pending: the page says both. A hook that ran after the failure
  // (the person changed the answer and ran `up` again) makes the failure an old story, and the banner is the plain one.
  const failedAt = last ? Date.parse(last.finished_at ?? last.created_at) : NaN;
  const configuredAt = Date.parse(m.lifecycle?.last?.at ?? "");
  if (last?.status === "failed" && !(configuredAt > failedAt)) return { kind: "failed", op: last, names };
  return { kind: "pending", names };
}
