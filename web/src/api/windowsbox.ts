// Create a Windows box from an installation ISO: the upload in pieces (which goes on after a reload), the inspection
// of the file and the build. See docs/web-ui.md.
import { api, ApiError } from "./client";
import { started } from "./actions";
import type { Operation, UploadSession, WindowsBoxCreate, WindowsISO } from "./types";

const enc = encodeURIComponent;

export const createUploadSession = (size: number, name: string) =>
  api<UploadSession>("POST", "/uploads/sessions", { body: { size, name } });
export const getUploadSession = (id: string) => api<UploadSession>("GET", `/uploads/sessions/${enc(id)}`);
export const deleteUploadSession = (id: string) => api<null>("DELETE", `/uploads/sessions/${enc(id)}`);
export const sendUploadPiece = (id: string, offset: number, piece: Blob, signal?: AbortSignal) =>
  api<UploadSession>("PATCH", `/uploads/sessions/${enc(id)}`, {
    blob: piece,
    query: { offset },
    signal,
  });
export const finishUploadSession = (id: string) =>
  api<{ id: string; size: number }>("POST", `/uploads/sessions/${enc(id)}/:finish`);
export const inspectWindowsUpload = (id: string) => api<WindowsISO>("GET", `/uploads/${enc(id)}/windows`);
export const createWindowsBox = (body: WindowsBoxCreate) =>
  api<Operation>("POST", "/boxes/:create", { body }).then(started);

// ---- The file and what is kept of it across a reload -----------------------------------------------------------------

/** Pieces are this long unless the daemon says less. */
const PIECE = 16 * 1024 * 1024;
/** How much of the start and the end of the file is hashed to tell a file from another with the same name and size. */
const SAMPLE = 1024 * 1024;

const STORE = "wei.windows-upload";

export interface Kept {
  session: string;
  /** name, size and a hash of the first and the last megabyte. */
  fingerprint: string;
}

async function digest(b: ArrayBuffer): Promise<string> {
  if (globalThis.crypto?.subtle) {
    const h = new Uint8Array(await crypto.subtle.digest("SHA-256", b));
    return Array.from(h, (x) => x.toString(16).padStart(2, "0")).join("");
  }
  // No Web Crypto (an insecure context or a test): FNV-1a is enough to tell two files apart here; the daemon checks the content itself.
  let h = 0x811c9dc5;
  for (const x of new Uint8Array(b)) h = Math.imul(h ^ x, 0x01000193) >>> 0;
  return `fnv${h.toString(16)}`;
}

/** Tells this file from another that has the same name and size: its start and its end are hashed. */
export async function fingerprint(f: File): Promise<string> {
  const head = await digest(await f.slice(0, SAMPLE).arrayBuffer());
  const tail = await digest(await f.slice(Math.max(0, f.size - SAMPLE)).arrayBuffer());
  return `${f.name}|${f.size}|${head}|${tail}`;
}

export function loadKept(): Kept | undefined {
  try {
    const v = JSON.parse(localStorage.getItem(STORE) ?? "null");
    return v && typeof v.session === "string" && typeof v.fingerprint === "string" ? v : undefined;
  } catch {
    return undefined;
  }
}
export function keep(k: Kept) {
  try {
    localStorage.setItem(STORE, JSON.stringify(k));
  } catch {
    // Without storage the upload just doesn't resume after a reload.
  }
}
export function forget() {
  try {
    localStorage.removeItem(STORE);
  } catch {
    // as above
  }
}

export interface UploadProgress {
  sent: number;
  total: number;
  /** The upload went on from a session of an earlier visit. */
  resumed: boolean;
}

/**
 * Sends the file in pieces and stores it; returns the upload's id. When this browser kept a session of the same file
 * (same name, size and start and end hashes) and the daemon still has it, the upload goes on from the daemon's offset.
 * A piece that fails is sent again after asking where the daemon is; `signal` stops it (the session is kept, so the
 * next try resumes).
 */
export async function uploadFile(
  f: File,
  onProgress: (p: UploadProgress) => void,
  signal: AbortSignal,
): Promise<string> {
  const fp = await fingerprint(f);
  signal.throwIfAborted();
  let s: UploadSession | undefined;
  let resumed = false;
  const kept = loadKept();
  if (kept) {
    if (kept.fingerprint === fp) {
      try {
        s = await getUploadSession(kept.session);
        resumed = s.received > 0;
      } catch (e) {
        if (!(e instanceof ApiError && e.status === 404)) throw e;
      }
    } else {
      // Another file: what the daemon holds of the earlier one is of no use.
      await deleteUploadSession(kept.session).catch(() => undefined);
      forget();
    }
  }
  if (!s || s.size !== f.size) {
    s = await createUploadSession(f.size, f.name);
    resumed = false;
  }
  keep({ session: s.id, fingerprint: fp });
  const piece = Math.min(s.piece_max || PIECE, PIECE);
  let at = s.received;
  onProgress({ sent: at, total: f.size, resumed });
  while (at < f.size) {
    signal.throwIfAborted();
    const end = Math.min(at + piece, f.size);
    let next: number | undefined;
    for (let attempt = 0; next === undefined; attempt++) {
      try {
        next = (await sendUploadPiece(s.id, at, f.slice(at, end), signal)).received;
      } catch (e) {
        signal.throwIfAborted();
        if (e instanceof ApiError && e.code === "upload_offset" && e.received !== undefined) {
          next = e.received; // the daemon is somewhere else: go on from there
        } else if (e instanceof ApiError && e.status !== 0 && e.status < 500) {
          throw e;
        } else if (attempt >= 3) {
          throw e;
        } else {
          await new Promise((r) => setTimeout(r, 400 * (attempt + 1)));
          const cur = await getUploadSession(s.id).catch(() => undefined);
          if (cur && cur.received > at) next = cur.received;
        }
      }
    }
    at = next;
    onProgress({ sent: at, total: f.size, resumed });
  }
  const res = await finishUploadSession(s.id);
  forget();
  return res.id;
}
