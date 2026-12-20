import type { BadgeTone, Job, JobsStatus } from "../api/types";
import { plain } from "./egress";
import { plural } from "./words";

// The words of the job queue (docs/plugins.md, "jobs"): what a state, a wait and a budget say to a person. Nothing here asks the daemon. What a job's
// name and machine say is what the machine wrote, so it goes through `plain` wherever it is shown.

/** A wait in the words of a person: 45 s, 3 min, 2 h 5 min. */
export function waitWords(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  if (s < 60) return `${s} s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m} min`;
  const h = Math.floor(m / 60);
  return m % 60 === 0 ? `${h} h` : `${h} h ${m % 60} min`;
}

/** The state of a job as a word and a tone (the word is what says it: the tone only adds). */
export function jobState(j: Pick<Job, "state" | "position">): { text: string; tone: BadgeTone } {
  return j.state === "running"
    ? { text: "Running", tone: "ok" }
    : { text: `Waiting, number ${j.position}`, tone: j.position === 1 ? "info" : "" };
}

/** How the budget stands: "8 of 12 GiB held", or that there is none. */
export function memoryWords(m: JobsStatus["memory"]): string {
  const gib = (mib: number) => (mib >= 1024 ? `${Math.round((mib / 1024) * 10) / 10} GiB` : `${mib} MiB`);
  if (m.budget_mib <= 0) return "No memory budget";
  const from =
    m.source === "host" ? ", three quarters of the host's memory" : m.source === "setting" ? ", by the setting" : "";
  return `${gib(m.used_mib)} of ${gib(m.budget_mib)} held${from}`;
}

/** The queued jobs of one kind, in the order they will be served. */
export function queueOf(jobs: readonly Job[], slot: string): Job[] {
  return jobs.filter((j) => j.state === "queued" && j.slot === slot).sort((a, b) => a.position - b.position);
}

/** What a job is called in a sentence or a label: its name when it has one, else its id; the machine too. */
export function jobLabel(j: Pick<Job, "id" | "name" | "machine">): string {
  const what = plain(j.name) || `job ${j.id}`;
  return `${what} of ${plain(j.machine)}`;
}

/** What the slots say: "heavy 1 of 1 in use". */
export function slotWords(s: JobsStatus["slots"][number]): string {
  return `${s.kind} ${s.used} of ${s.total} ${plural(s.total, "slot")} in use`;
}
