import type { OperationEvent, WindowsEdition, WindowsISO } from "../api/types";

/** The stages of the build, in order; the daemon announces each with a step "Stage: <name>". */
export const STAGES = [
  {
    id: "prepare",
    label: "Prepare",
    hint: "Check the ISO and make the machine's disks",
  },
  {
    id: "install",
    label: "Install",
    hint: "Windows installs itself, with the drivers and the agent",
  },
  { id: "finish", label: "Finish", hint: "Generalize and shut down" },
  { id: "publish", label: "Publish", hint: "Make the box and clean up" },
] as const;

export type StageId = (typeof STAGES)[number]["id"];

/** Which stage the operation is in, from its events: the last "Stage: x" step. */
export function currentStage(events: OperationEvent[]): StageId | undefined {
  let at: StageId | undefined;
  for (const ev of events) {
    if (ev.kind !== "step") continue;
    const m = /^Stage: (\w+)$/.exec(ev.message);
    if (m && STAGES.some((s) => s.id === m[1])) at = m[1] as StageId;
  }
  return at;
}

/** A box name to start from: "windows-server-2025-standard-evaluation" from the edition's name. */
export function defaultBoxName(edition: string): string {
  const n = edition
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .replace(/-desktop-experience$/, "");
  return n || "windows";
}

/** The licence text of an edition, with the hash that proves which text was shown. */
export function licenceOf(iso: WindowsISO, e: WindowsEdition) {
  return iso.licences.find((l) => l.sha256 === e.licence_sha256);
}

export function evaluationNote(until: string | undefined): string | undefined {
  if (!until) return undefined;
  const d = new Date(until);
  if (Number.isNaN(d.getTime())) return undefined;
  return `evaluation, until ${d.toLocaleDateString("en", { year: "numeric", month: "short", day: "numeric" })}`;
}
