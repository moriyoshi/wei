import type { VolumeFileRequest, VolumeKind } from "../api/types";
import {
  cleanFileKey,
  foldFileKey,
  MAX_FILE_BYTES,
  MAX_FILES,
  MAX_VOLUME_BYTES,
  readPicked,
  secretLikeKey,
  visibleKey,
} from "./volumes";

/**
 * Uploading a folder, or several files, to the files of a config or secret volume. A volume's keys are flat names, so only the files
 * at the top of a folder (and files chosen one by one) can be taken; anything else is listed with the reason and nothing is sent until
 * the person has seen every file. The limits and patterns are the daemon's (lib/volumes.ts, api/volume.go); the daemon checks them again.
 */

/** A file that was dropped or chosen, with where it lay: `depth` counts the subfolders between the folder that was picked and it. */
export type Candidate = {
  name: string;
  path: string;
  depth: number;
  size: number;
  file: File;
};

/** The part of the File and Directory Entries API that the walk uses (so that a test can stand in for the browser's entries). */
export type FsEntry = {
  isFile: boolean;
  isDirectory: boolean;
  name: string;
  file?: (ok: (f: File) => void, fail?: (e: unknown) => void) => void;
  createReader?: () => {
    readEntries: (ok: (e: FsEntry[]) => void, fail?: (e: unknown) => void) => void;
  };
};

/** Most files the walk of a dropped folder reads before it stops; the review says that it stopped. */
export const WALK_LIMIT = 2000;

const fileOf = (e: FsEntry) =>
  new Promise<File>((ok, fail) => (e.file ? e.file(ok, fail) : fail(new Error(`${e.name} can't be read`))));

/** All the entries of a directory: a reader gives them in batches (100 at a time in a browser) until it gives an empty one. */
async function childrenOf(dir: FsEntry): Promise<FsEntry[]> {
  const reader = dir.createReader?.();
  const out: FsEntry[] = [];
  if (!reader) return out;
  for (;;) {
    const batch = await new Promise<FsEntry[]>((ok, fail) => reader.readEntries(ok, fail));
    if (batch.length === 0) return out;
    out.push(...batch);
  }
}

/**
 * The files below dropped entries. A dropped file has depth 0; the files directly in a dropped folder have depth 0 too (their names are
 * the keys), and each folder inside it adds one. `truncated` says that the walk stopped at WALK_LIMIT files.
 */
export async function walkEntries(entries: FsEntry[]): Promise<{ files: Candidate[]; truncated: boolean }> {
  const files: Candidate[] = [];
  let truncated = false;
  async function walk(e: FsEntry, prefix: string, depth: number): Promise<void> {
    if (files.length >= WALK_LIMIT) {
      truncated = true;
      return;
    }
    if (e.isFile) {
      const f = await fileOf(e);
      files.push({
        name: e.name,
        path: prefix + e.name,
        depth,
        size: f.size,
        file: f,
      });
    } else if (e.isDirectory) {
      for (const c of await childrenOf(e)) await walk(c, `${prefix}${e.name}/`, c.isDirectory ? depth + 1 : depth);
    }
  }
  for (const e of entries) await walk(e, "", 0);
  return { files, truncated };
}

/** The files of a file input: with `webkitdirectory` each has the path below the folder that was chosen. */
export function fromFileList(list: ArrayLike<File>): Candidate[] {
  return Array.from(list).map((f) => {
    const rel = f.webkitRelativePath;
    if (!rel) return { name: f.name, path: f.name, depth: 0, size: f.size, file: f };
    return {
      name: f.name,
      path: rel,
      depth: Math.max(0, rel.split("/").length - 2),
      size: f.size,
      file: f,
    };
  });
}

export type Row = {
  key: string;
  path: string;
  size: number;
  file: File;
  /** Adds a key the volume does not have, or replaces the file it has under that name. */
  action: "add" | "replace";
  /** Why the file can't be taken, or undefined. */
  refused?: string;
};

export type Review = {
  rows: Row[];
  /** What is wrong with the whole selection, not one file (too many files or bytes, nothing to upload). */
  problems: string[];
  /** The files that can be taken: what an upload sends. */
  ok: Row[];
};

/**
 * Why one file can't be a file of the volume, or undefined; `key` is its stored (NFC) name. `seen` holds the names taken so far in this
 * selection and `have` the names the volume holds (both by folded name).
 */
function refusal(
  c: Candidate,
  key: string | undefined,
  problem: string | undefined,
  kind: VolumeKind,
  seen: Map<string, string>,
  have: Map<string, string>,
): string | undefined {
  if (c.depth > 0)
    return `In a subfolder (${visibleKey(c.path)}). A volume's files have flat names: upload the folder that holds the file, or choose the file by itself.`;
  if (key === undefined) return `The name ${problem}.`;
  if (c.size > MAX_FILE_BYTES)
    return `Too big: ${c.size} bytes. A file of a volume is at most ${MAX_FILE_BYTES} bytes (1 MiB).`;
  if (kind === "config") {
    const w = secretLikeKey(key);
    if (w)
      return `Looks like the name of a secret (${w}). A config volume is read by everyone who sees the project: use a secret volume.`;
  }
  const fold = foldFileKey(key);
  const first = seen.get(fold);
  if (first !== undefined) return `The same name as ${first} (names that differ in case only are one file on Windows).`;
  const held = have.get(fold);
  if (held !== undefined && held !== key)
    return `The volume has a file named ${held}: the same name apart from case, and a Windows machine's folder can't hold both. Remove it first.`;
  return undefined;
}

/** Looks at every file against the daemon's rules, and at the files together against what the volume already holds. */
export function review(
  files: Candidate[],
  kind: VolumeKind,
  existing: readonly { key: string; size_bytes: number }[],
): Review {
  const seen = new Map<string, string>(); // folded name -> the path that took it
  const have = new Map(existing.map((f) => [f.key, f.size_bytes]));
  const haveFold = new Map(existing.map((f) => [foldFileKey(f.key), f.key]));
  const rows: Row[] = files.map((c) => {
    // The key is the name as the daemon stores it (NFC): a name that a Mac gave decomposed is the same file.
    const cleaned = cleanFileKey(c.name);
    const key = cleaned.key;
    const refused = refusal(c, key, cleaned.problem, kind, seen, haveFold);
    if (!refused && key !== undefined) seen.set(foldFileKey(key), c.path);
    return {
      // A refused name is shown with what can't be seen written out (a right-to-left override would reorder the row); it is never sent.
      key: key ?? visibleKey(c.name),
      path: key === undefined ? visibleKey(c.path) : c.path,
      size: c.size,
      file: c.file,
      action: key !== undefined && have.has(key) ? "replace" : "add",
      refused,
    };
  });
  const ok = rows.filter((r) => !r.refused);
  const problems: string[] = [];
  if (rows.length === 0) problems.push("There are no files in what you chose.");
  const final = new Map(have);
  for (const r of ok) final.set(r.key, r.size);
  const total = [...final.values()].reduce((a, b) => a + b, 0);
  if (final.size > MAX_FILES)
    problems.push(`The volume would have ${final.size} files; it holds at most ${MAX_FILES}.`);
  if (total > MAX_VOLUME_BYTES)
    problems.push(
      `The files would hold ${total} bytes in all; a volume holds at most ${MAX_VOLUME_BYTES} bytes (4 MiB).`,
    );
  return { rows, problems, ok };
}

/**
 * The request's files: text as text, anything else as base64 (the API takes both). The values exist only in the array that is returned;
 * the caller sends it and drops it. Throws a sentence when a file can't be read.
 */
export async function requestFiles(rows: readonly Row[]): Promise<VolumeFileRequest[]> {
  const out: VolumeFileRequest[] = [];
  for (const r of rows) {
    const v = await readPicked(r.file).catch(() => ({
      error: `${r.key} can't be read.`,
    }));
    if ("error" in v) throw new Error(v.error);
    out.push({ key: r.key, ...v });
  }
  return out;
}
