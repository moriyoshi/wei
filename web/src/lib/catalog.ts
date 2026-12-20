import type { Box, CatalogBox, CatalogEntry, CatalogProblem } from "../api/types";
import { plain } from "./egress";

/** The stages of a build of the catalog, in order; the daemon announces each with a step "Stage: <name>". */
export const CATALOG_STAGES = [
  {
    id: "resolve",
    label: "Resolve",
    hint: "Look up the base image, and whether the box is built already",
  },
  {
    id: "launch",
    label: "Launch",
    hint: "Start a temporary machine from the base image",
  },
  {
    id: "isolate",
    label: "Isolate",
    hint: "Give it no network but the destinations it may reach",
  },
  { id: "build", label: "Build", hint: "Run the recipe in it" },
  { id: "stop", label: "Stop", hint: "Stop the temporary machine" },
  { id: "publish", label: "Publish", hint: "Make the box" },
  { id: "cleanup", label: "Clean up", hint: "Remove the temporary machine" },
] as const;

export type CatalogStageId = (typeof CATALOG_STAGES)[number]["id"];

/** The stage an operation is in, from the steps it has said: the last "Stage: x". */
export function catalogStage(steps: string[]): CatalogStageId | undefined {
  let at: CatalogStageId | undefined;
  for (const s of steps) {
    const m = /^Stage: (\w+)$/.exec(s);
    if (m && CATALOG_STAGES.some((x) => x.id === m[1])) at = m[1] as CatalogStageId;
  }
  return at;
}

/** Whether the entry came with the program (`wei/...`) or from the administrator's directory (`catalog/...`). */
export const isTeamEntry = (e: CatalogEntry) => e.origin !== "built-in";

/** Where an entry was read from, in words. The directory is the administrator's text and goes through `plain`. */
export const sourceWords = (e: CatalogEntry) => (isTeamEntry(e) ? plain(e.origin) : "Built in");

export const typeWords = (t: "container" | "vm") => (t === "vm" ? "Virtual machine" : "Container");

/** The version a box gets when its name has none. */
export const defaultVersion = (e: CatalogEntry) =>
  e.versions.find((v) => v.default)?.version ?? e.versions[0]?.version ?? "";

/** The box of one version and type. */
export const boxOf = (e: CatalogEntry, version: string, type: string): CatalogBox | undefined =>
  e.boxes.find((b) => b.version === version && b.type === type);

export type BuildState = "missing" | "built" | "outdated" | "cant";

/** How a box of the catalog stands here: not built, built from the recipe the entry has now, built from another, or not buildable here. */
export function buildState(b: CatalogBox | undefined): BuildState {
  if (!b) return "cant";
  // The daemon leaves the recipe hash empty for an entry it can't build on this computer (and `reason` says why).
  if (!b.recipe_hash) return "cant";
  if (!b.built) return "missing";
  return b.outdated ? "outdated" : "built";
}

/** Why the entry can't be built on this computer, when it can't: the daemon's reason, or the architecture. */
export function cantBuild(e: CatalogEntry): string | undefined {
  if (!e.supported)
    return `This entry is not built for this computer's architecture. It builds for ${e.arch.join(", ")}.`;
  return undefined;
}

/** The boxes of an entry that are built here, newest recipe problems first (an outdated one before the others). */
export function builtBoxes(e: CatalogEntry): CatalogBox[] {
  const built = e.boxes.filter((b) => b.built);
  return [...built.filter((b) => b.outdated), ...built.filter((b) => !b.outdated)];
}

/** The built box of the list of boxes that a catalog box is, or nothing while the list has not been asked for or the box was removed. */
export const boxFor = (boxes: Box[] | undefined, e: CatalogEntry, version: string, type: string) =>
  boxes?.find((b) => b.name === e.box && b.version === version && b.type === type);

/** What a grant is, in words. */
export const GRANT_WORDS: Record<string, string> = {
  nesting:
    "Nesting: its machines get security.nesting on an unprivileged container, so that they can run containers of their own.",
};
export const grantWords = (g: string) => GRANT_WORDS[g] ?? g;

/** One destination of the build as the entry lists it, `host:port,port`: the host and the ports. */
export function destination(s: string): { host: string; ports: string } {
  const i = s.lastIndexOf(":");
  return i < 0 ? { host: s, ports: "" } : { host: s.slice(0, i), ports: s.slice(i + 1) };
}

/** A file that the daemon left out, and the place in it. `plain`: the reason quotes the administrator's own file. */
export const problemWords = (p: CatalogProblem) => ({
  file: plain(p.path ?? p.origin),
  origin: plain(p.origin),
  field: p.pointer ? plain(p.pointer) : "",
  reason: plain(p.reason),
});

/** The entries that are the image of a plugin (`plugin_image`), by entry name, with the plugin's name. */
export function pluginImagesOf(entries: CatalogEntry[] | undefined): Map<string, string> {
  return new Map((entries ?? []).filter((e) => e.plugin_image).map((e) => [e.name, e.plugin_image as string]));
}
