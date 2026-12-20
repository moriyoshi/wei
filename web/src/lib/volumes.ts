import type {
  BadgeTone,
  MachineVolume,
  Volume,
  VolumeAsk,
  VolumeAskDecision,
  VolumeAttachment,
  VolumeFileRequest,
  VolumeKind,
  VolumesOverview,
  VolumeSettings,
} from "../api/types";
import { bytes } from "./format";
import { plain } from "./egress";
import { DECIDED_ELSEWHERE } from "./sshagent";
import { count } from "./words";

/** The limits of a config or secret volume (api/volume.go): they are the daemon's, and a form that knows them says so before it asks. */
export const MAX_FILE_BYTES = 1 << 20;
export const MAX_VOLUME_BYTES = 4 << 20;
export const MAX_FILES = 128;

export const KIND_LABEL: Record<VolumeKind, string> = {
  shared: "Shared",
  config: "Config",
  secret: "Secret",
};
export const KIND_WORDS: Record<VolumeKind, string> = {
  shared: "Files the machines share, on a disk of the host.",
  config: "Files the daemon holds and each machine gets, read-only, at once when they change.",
  secret: "Like config, but the values are never shown again, and the machine keeps them in memory.",
};

export const STATE_WORDS: Record<VolumeAttachment["state"], string> = {
  attached: "Attached",
  pending_restart: "Waiting",
  detached: "Not mounted",
  unsupported: "Not possible here",
  error: "Failed",
};
export const STATE_TONE: Record<VolumeAttachment["state"], BadgeTone> = {
  attached: "ok",
  pending_restart: "warn",
  detached: "",
  unsupported: "bad",
  error: "bad",
};

/** A file name that the daemon refuses for a config volume because it looks like a secret's (api.SecretLikeVolumeKey). */
const SECRET_WORDS = [
  "password",
  "passwd",
  "secret",
  "token",
  "credential",
  "api_key",
  "api-key",
  "apikey",
  "private_key",
  "private-key",
  "privatekey",
  // The same words in Japanese, Chinese and Korean.
  "パスワード",
  "暗証",
  "秘密",
  "シークレット",
  "トークン",
  "認証情報",
  "資格情報",
  "クレデンシャル",
  "密码",
  "密碼",
  "密钥",
  "密鑰",
  "비밀",
  "토큰",
];
const SECRET_EXT = [".key", ".p12", ".pfx", ".jks"];
export function secretLikeKey(key: string): string {
  const l = key.normalize("NFKC").toLowerCase();
  return SECRET_WORDS.find((w) => l.includes(w)) ?? SECRET_EXT.find((e) => l.endsWith(e)) ?? "";
}

/**
 * The name of a file of a config or secret volume: any ordinary name (api/volumekey.go says it once; this mirrors it for the forms, and
 * the daemon checks again). Letters, marks, digits, spaces, punctuation and symbols of any script, at most 255 bytes of UTF-8, stored
 * in NFC. Refused: "/" and "\\", control characters, invisible format characters (a right-to-left override, zero-width characters),
 * private-use and unassigned code points, U+FFFD, the characters Windows does not allow (< > : " | ? *), a leading dot, a leading or
 * trailing space, a trailing dot, and the Windows device names. The browser's Unicode tables may be a version off the daemon's for the
 * newest characters: the daemon has the last word.
 */
export const MAX_KEY_BYTES = 255;
const MAX_RAW_KEY_BYTES = 4 * MAX_KEY_BYTES;
const WINDOWS_DEVICES = ["CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"];
const utf8Len = (s: string) => new TextEncoder().encode(s).length;
const hex = (ch: string) => "U+" + (ch.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, "0");

function badChar(ch: string): string | undefined {
  if (ch === "/" || ch === "\\") return `contains "${ch}": a file name is one name, not a path`;
  if (/\p{Cs}/u.test(ch)) return "is not valid text";
  if (ch === "\u0000") return "contains NUL";
  if (/\p{Cc}/u.test(ch)) return `contains the control character ${hex(ch)}`;
  if (ch === "\uFFFD") return "contains U+FFFD, the replacement character: the name was not valid text";
  if ('<>:"|?*'.includes(ch)) return `contains ${ch}, which Windows does not allow in a file name`;
  if (/\p{Cf}/u.test(ch)) return `contains the invisible format character ${hex(ch)}`;
  if (/\p{Co}/u.test(ch)) return `contains the private-use character ${hex(ch)}`;
  if (/[\p{Zl}\p{Zp}]/u.test(ch)) return `contains the line or paragraph separator ${hex(ch)}`;
  if (!/[\p{L}\p{M}\p{N}\p{P}\p{S}\p{Zs}]/u.test(ch)) return `contains the unassigned code point ${hex(ch)}`;
  return undefined;
}

function windowsDevice(name: string): string | undefined {
  const stem = (name.split(".")[0] ?? "").replace(/ +$/, "").toUpperCase();
  if (WINDOWS_DEVICES.includes(stem)) return stem;
  if (/^(COM|LPT)[1-9\u00B9\u00B2\u00B3]$/.test(stem)) return stem;
  return undefined;
}

/** A name as it is shown when it is refused: a character that can't be seen or that reorders the line (U+202E) is written out as <U+202E>. */
export function visibleKey(s: string): string {
  return s.replace(
    /[\p{Cc}\p{Cf}\p{Co}\p{Cs}\p{Cn}\p{Zl}\p{Zp}\uFFFD]/gu,
    (c) => `<U+${(c.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, "0")}>`,
  );
}

/** The stored form of a file name (NFC) and, when it can't be one, what is wrong with it (a phrase that follows "The name"). */
export function cleanFileKey(raw: string): { key: string; problem?: undefined } | { key?: undefined; problem: string } {
  if (raw === "") return { problem: "is empty" };
  if (utf8Len(raw) > MAX_RAW_KEY_BYTES)
    return {
      problem: `is longer than ${MAX_KEY_BYTES} bytes of UTF-8, the most a file name has`,
    };
  const key = raw.normalize("NFC");
  const n = utf8Len(key);
  if (n > MAX_KEY_BYTES)
    return {
      problem: `is ${n} bytes of UTF-8; a file name has at most ${MAX_KEY_BYTES}`,
    };
  for (const ch of key) {
    const why = badChar(ch);
    if (why) return { problem: why };
  }
  if (key.startsWith("."))
    return {
      problem: "starts with a dot (the projection keeps ..data and its versions under dot names)",
    };
  if (/^\p{White_Space}/u.test(key)) return { problem: "starts with a space (Windows drops it)" };
  if (/\p{White_Space}$/u.test(key)) return { problem: "ends with a space (Windows drops it)" };
  if (key.endsWith(".")) return { problem: "ends with a dot (Windows drops it)" };
  const dev = windowsDevice(key);
  if (dev)
    return {
      problem: `is the name of the Windows device ${dev} (with or without an extension)`,
    };
  return { key };
}

/**
 * A key in a form in which two names are the same exactly when a case-insensitive folder holds one file for both (as far as JavaScript's
 * case mapping goes: it is the daemon's FoldVolumeKey in spirit, and the daemon decides).
 */
export function foldFileKey(key: string): string {
  const one = (s: string) => ([...s].length === 1 ? s : undefined);
  let out = "";
  for (const ch of key) {
    const up = one(ch.toUpperCase()) ?? ch;
    out += one(up.toLowerCase()) ?? up;
  }
  return out;
}

const NAME = /^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/;
const MODE = /^0?[0-7]{3,4}$/;

export function checkVolumeName(name: string): string | undefined {
  if (!name) return "Give the volume a name.";
  if (!NAME.test(name))
    return "Use letters, digits, '.', '_' and '-', starting with a letter or digit, up to 63 characters.";
  return undefined;
}

/** What is wrong with the name of a file of a config or secret volume, or undefined. `taken` holds the names the volume has already. */
export function checkFileKey(key: string, kind: VolumeKind, taken: readonly string[] = []): string | undefined {
  if (!key) return "Give the file a name.";
  const c = cleanFileKey(key);
  if (c.problem !== undefined) return `The name ${c.problem}.`;
  const fold = foldFileKey(c.key);
  const same = taken.find((t) => foldFileKey(t) === fold);
  if (same === c.key) return `The volume has a file named ${c.key} already.`;
  if (same !== undefined)
    return `The volume has a file named ${same}, the same name apart from case: a Windows machine's folder can't hold both.`;
  if (kind === "config") {
    const w = secretLikeKey(c.key);
    if (w)
      return `${c.key} looks like the name of a secret (${w}). A config volume is read by everyone who sees the project: use a secret volume.`;
  }
  return undefined;
}

export function checkMode(mode: string): string | undefined {
  return mode === "" || MODE.test(mode) ? undefined : "The mode is octal, such as 0440.";
}

/** What is wrong with a path for a member, as far as a form can tell (the daemon has the last word), or undefined. */
export function checkMemberPath(p: string): string | undefined {
  if (p === "") return undefined;
  if (!p.startsWith("/") && !/^[A-Za-z]:\\/.test(p))
    return "The path is absolute: it starts with /, or with a drive such as C:\\.";
  return undefined;
}

/** One file of a request: text is sent as text. A value that is empty is a file with no contents, which is allowed. */
export function textFile(key: string, content: string): VolumeFileRequest {
  return { key, content };
}

/** Reads a file the person chose: text as text, anything else as base64. The size is checked first. */
export async function readPicked(
  file: File,
): Promise<{ content?: string; content_base64?: string } | { error: string }> {
  if (file.size > MAX_FILE_BYTES)
    return {
      error: `${file.name} is ${file.size} bytes; a file of a volume is at most ${MAX_FILE_BYTES}.`,
    };
  const buf = new Uint8Array(await file.arrayBuffer());
  try {
    if (buf.includes(0)) throw new Error("binary");
    return { content: new TextDecoder("utf-8", { fatal: true }).decode(buf) };
  } catch {
    let bin = "";
    for (const b of buf) bin += String.fromCharCode(b);
    return { content_base64: btoa(bin) };
  }
}

export function isFiles(v: Pick<Volume, "kind">): boolean {
  return v.kind === "config" || v.kind === "secret";
}

/** How much a volume holds and what it may hold, in words. */
export function sizeWords(v: Volume, fmt: (n: number | undefined) => string): string {
  if (isFiles(v)) {
    const n = v.files?.length ?? 0;
    return `${count(n, "file")}, ${fmt(v.used_bytes ?? 0)} of ${fmt(MAX_VOLUME_BYTES)}`;
  }
  return v.used_bytes !== undefined ? `${fmt(v.used_bytes)} of ${fmt(v.size_bytes)}` : fmt(v.size_bytes);
}

/** The volumes a machine has: how many are not attached (a number that wants a person's eye), for a chip. */
export function troubled(vs: readonly MachineVolume[]): number {
  return vs.filter((v) => v.state === "unsupported" || v.state === "error").length;
}

/** The machines of an environment that a member entry covers (a name or a pattern with * and ?). */
export function memberMatches(pattern: string, machine: string): boolean {
  const re = new RegExp(
    "^" +
      pattern
        .toLowerCase()
        .replace(/[.+^${}()|[\]\\]/g, "\\$&")
        .replace(/\*/g, ".*")
        .replace(/\?/g, ".") +
      "$",
  );
  return re.test(machine.toLowerCase());
}

// ---- the requests of machines for a volume they are not members of -----------------------------------------------------------------
// What a program in a machine says (the path it wants the volume at, its own name and user) is untrusted text: it is shown as text,
// with `plain`, and never decides what is sent.

/** The requests that wait for a person, the oldest first. Those answered or given up in the last minutes are in the list too. */
export function waitingAsks(o: Pick<VolumesOverview, "requests"> | undefined): VolumeAsk[] {
  return (o?.requests ?? [])
    .filter((a) => a.state === "waiting")
    .sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at));
}

/** "the volume data at /srv/x" for the card's one line and the live region. */
export function askWhat(a: Pick<VolumeAsk, "volume" | "path">): string {
  return `use the volume ${plain(a.volume)}${a.path ? ` at ${plain(a.path)}` : ""}`;
}

export type AskChoice = { kind: "once" | "member"; access: "ro" | "rw" } | { kind: "deny" };

export function askDecisionBody(c: AskChoice): VolumeAskDecision {
  // A refusal carries no scope or access (the daemon refuses a "deny" that has them); the generated type has them because they have defaults.
  if (c.kind === "deny") return { decision: "deny" } as VolumeAskDecision;
  return { decision: "allow", scope: c.kind, access: c.access };
}

/** A config or secret volume is read-only whatever the person says (the daemon refuses read-write naming /access). */
export const askAccessChoosable = (a: Pick<VolumeAsk, "kind">) => a.kind === "shared";

/** How long a program's request waits for a person before it fails (api.VolumeAskHoldSeconds: fixed, not a setting). */
export const ASK_HOLD_SECONDS = 120;

/** The line a screen reader hears when a request arrives. */
export function askAnnouncement(a: VolumeAsk, waiting: number): string {
  return `Volume request: ${plain(a.machine)} wants to ${askWhat(a)}. ${waiting} waiting.`;
}

/** The words of an answer that was taken, for the live region. */
export function askDecidedText(a: VolumeAsk, c: AskChoice): string {
  const what = `${plain(a.machine)} ${askWhat(a)}`;
  if (c.kind === "deny") return `Denied: ${what}`;
  return `Allowed ${c.kind === "once" ? "until it stops" : "as a member"}, ${c.access === "rw" ? "read-write" : "read-only"}: ${what}`;
}

/** What a person is told when the request was answered already, in another window's way. */
export function askStandingNote(a: Pick<VolumeAsk, "state" | "scope"> | undefined): string {
  const verb = a?.state === "allowed" ? "allowed" : a?.state === "denied" ? "denied" : "";
  if (!verb) return DECIDED_ELSEWHERE;
  return `Already ${verb}${a?.state === "allowed" ? (a.scope === "member" ? " as a member" : " until it stops") : ""} in another window`;
}

/** The tip of "Allow once" and of "Allow as a member", the two ways to say yes. */
export const ASK_ONCE_WORDS =
  "The machine has the volume until it stops (or you remove it in the Volumes tab). It is not a member afterwards.";
export const ASK_MEMBER_WORDS =
  "The machine becomes a member of the volume, as if you had added it in the Volumes tab, and has it from now on.";

/**
 * The daemon's cap on the sizes of all shared volumes, with how much of it is used: "3 GiB of 10 GiB (volumes.max_total_bytes)", or
 * what they add up to when the daemon has no cap. Config and secret volumes have no size to count.
 */
export function capLine(
  s: Pick<VolumeSettings, "max_total_bytes" | "total_bytes" | "snapshot_bytes" | "snapshot_count"> | undefined,
): string | undefined {
  if (!s) return undefined;
  const snaps =
    s.snapshot_count > 0 ? ` (${bytes(s.snapshot_bytes)} of it for ${count(s.snapshot_count, "snapshot")})` : "";
  if (s.max_total_bytes > 0)
    return `The shared volumes of all environments add up to ${bytes(s.total_bytes)}${snaps} of the ${bytes(s.max_total_bytes)} this daemon allows (volumes.max_total_bytes).`;
  if (s.total_bytes > 0) return `The shared volumes of all environments add up to ${bytes(s.total_bytes)}${snaps}.`;
  return undefined;
}

/** How full the cap is, 0 to 1, or undefined when there is none. */
export function capFill(s: Pick<VolumeSettings, "max_total_bytes" | "total_bytes"> | undefined): number | undefined {
  if (!s || s.max_total_bytes <= 0) return undefined;
  return Math.min(1, s.total_bytes / s.max_total_bytes);
}

/** The words for who a member was added by ("request": a person allowed a machine's own request). */
export function memberSourceWords(src: string): string {
  switch (src) {
    case "vagrantfile":
      return "Vagrantfile";
    case "request":
      return "allowed on request";
    case "person":
      return "";
    default:
      return plain(src);
  }
}

/** The volumes that were kept when their environment was removed, by environment. */
export function keptVolumes(o: Pick<VolumesOverview, "volumes"> | undefined): Map<string, Volume[]> {
  const out = new Map<string, Volume[]>();
  for (const v of o?.volumes ?? []) if (v.kept) out.set(v.environment, [...(out.get(v.environment) ?? []), v]);
  return out;
}

/**
 * The plugin whose data a volume holds (`source` is `plugin:NAME`), or undefined. The catalog's credentials volumes (`plugin:catalog`) are
 * a person's, as the daemon has it (`api.PluginOfSource`).
 */
export function pluginDataOf(v: Pick<Volume, "source">): string | undefined {
  const name = v.source.startsWith("plugin:") ? v.source.slice("plugin:".length) : "";
  return name && v.source !== "plugin:catalog" ? name : undefined;
}

/**
 * The volumes the daemon deletes when the machines in `names` are destroyed: those of the environment, if no created machine is left
 * (the daemon removes an environment's volumes with its last machine). Not a plugin's data (it stays), nor a machine's own parameters
 * volume (it goes with its machine whatever else is left, so it is no news). Empty when other machines stay.
 */
export function volumesLostWithLastMachine(
  machines: { name: string; state: string }[],
  names: string[],
  volumes: Pick<Volume, "name" | "source">[],
): string[] {
  const created = machines.filter((m) => m.state !== "not_created");
  if (names.length === 0 || !created.every((m) => names.includes(m.name))) return [];
  return volumes
    .filter((v) => !pluginDataOf(v) && !(v.source === "plugin:catalog" && v.name.endsWith("-parameters")))
    .map((v) => v.name);
}

/**
 * The plugins that keep a launched environment from being forgotten when the machines in `names` are destroyed: the environment is
 * forgotten with its last machine unless a plugin is on in it or has data in it (`volumes`, `plugins`). Empty when other machines stay,
 * when the environment was not launched (an ordinary one always stays), or when no plugin is involved. The environment then stays, with its
 * plugins and their data, until a person removes it.
 */
export function pluginsKeepingLaunched(
  env: { machines: { name: string; state: string }[]; launched_from?: string },
  names: string[],
  volumes: Pick<Volume, "source">[],
  plugins: { name: string; enabled: boolean }[],
): string[] {
  if (!env.launched_from || !lastMachines(env.machines, names)) return [];
  const on = plugins.filter((p) => p.enabled).map((p) => p.name);
  const data = volumes.flatMap((v) => pluginDataOf(v) ?? []);
  return [...new Set([...on, ...data])].sort();
}

function lastMachines(machines: { name: string; state: string }[], names: string[]): boolean {
  return names.length > 0 && machines.filter((m) => m.state !== "not_created").every((m) => names.includes(m.name));
}

/** What a kept or about-to-be-removed volume holds, for one line: "shared, 2 GiB" or "config, 3 files". */
export function volumeSummary(v: Pick<Volume, "kind" | "size_bytes" | "files">): string {
  if (v.kind === "shared") return `shared, ${bytes(v.size_bytes)}`;
  return `${v.kind}, ${count(v.files?.length ?? 0, "file")}`;
}
