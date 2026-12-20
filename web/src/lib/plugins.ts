import type {
  BadgeTone,
  Plugin,
  PluginDiffLine,
  PluginDisk,
  PluginHealth,
  PluginHealthCheck,
  PluginLimits,
  PluginMachines,
  PluginPermission,
  PluginProposal,
  PluginProposalPackage,
  PluginReview,
  PluginSetting,
  PluginSignature,
  PluginSource,
  PluginUpdate,
  PluginUpdateBlock,
  PluginUpdateRequest,
} from "../api/types";
import { bytes } from "./format";
import { plain } from "./egress";

/** The words for a health state, and the badge that goes with it. */
export const HEALTH_TEXT: Record<string, string> = {
  ok: "Healthy",
  degraded: "Degraded",
  failing: "Failing",
};
export const HEALTH_TONE: Record<string, BadgeTone> = {
  ok: "ok",
  degraded: "warn",
  failing: "bad",
};

/** A check's number with its unit ("12 days"); nothing when the plugin gave none. */
export function checkValue(c: PluginHealthCheck): string {
  if (c.value === undefined || c.value === null) return "";
  const n = Number.isInteger(c.value) ? String(c.value) : c.value.toFixed(1);
  return c.unit ? `${n} ${plain(c.unit)}` : n;
}

/** What a check says, in one line, all of it the plugin's own words (the daemon cleaned and clipped them). */
export function checkLine(c: PluginHealthCheck): string {
  const parts = [plain(c.detail ?? ""), checkValue(c)].filter(Boolean);
  return parts.join(" - ");
}

/** The health of a plugin in one phrase for a screen reader and the badge's title. */
export function healthSummary(h: PluginHealth | undefined): string {
  if (!h) return "Not checked yet";
  const bad = h.checks.filter((c) => c.state !== "ok");
  const base = HEALTH_TEXT[h.state] ?? h.state;
  const stale = h.stale ? " (last answer, the plugin is not running)" : "";
  return bad.length ? `${base}: ${bad.map((c) => plain(c.name)).join(", ")}${stale}` : `${base}${stale}`;
}

/** The soft disk limit of a third-party plugin in one line: what the last exact count found against the limit, or why none is kept. */
export function diskHeadline(d: PluginDisk): string {
  if (d.watch === "unavailable")
    return `The limit is not kept: ${plain(d.note ?? "the daemon can't see the pool's folders")}`;
  if (d.used_bytes === undefined || !d.counted_at)
    return `Soft limit of ${bytes(d.limit_bytes)}; the first count has not finished.`;
  return `${bytes(d.used_bytes)} of ${bytes(d.limit_bytes)} at the last count`;
}

/** How the daemon watches for changes, as words (the note is the daemon's own sentence, shown as text). */
export function diskWatchText(d: PluginDisk): string {
  switch (d.watch) {
    case "watching":
      return `Watching changes (${d.watches ?? 0} directories): a count reads only what changed.`;
    case "unwatched":
      return `Not watching changes${d.note ? `: ${plain(d.note)}` : ""}. Every count reads everything.`;
    default:
      return "";
  }
}

/** The proposals that wait for a person, as the requests tray counts them. */
export const proposalKey = (p: PluginProposal) => `plugin-proposal:${p.environment}/${p.plugin}`;

/**
 * What a proposal in the requests tray says and what a person can do about it. A proposal that pins no package is a plugin the daemon ships: off
 * until a person turns it on. One that pins a package (`package`, a claim of the Vagrantfile) is in one of three states, and each is told as it is:
 * the file is not on this computer (nothing is fetched; where to get it is the project's business), it is (it can be reviewed and turned on), or the
 * plugin is on from another build (turning on needs the pinned digest, and nothing changes by itself).
 */
export function proposalCardWords(p: Pick<PluginProposal, "package">): {
  /** What stands, in a sentence that follows "its Vagrantfile". */
  says: string;
  /** What the person can do. */
  next: string;
  /** The label of the primary way on: it opens the environment's Plugins tab either way. */
  action: string;
} {
  switch (p.package?.state) {
    case "missing":
      return {
        says: "pins a package that is not installed on this computer. There is nothing to turn on yet, and the plugin is off.",
        next: "Nothing is fetched: where to get the file is the project's business. Once you have it, install it with wei plugin install FILE, or with Add plugin in the environment's Plugins tab. Installing does not turn it on.",
        action: "Open the Plugins tab",
      };
    case "ready":
      return {
        says: "pins a package that is installed. The plugin is off, and it stays off until you turn it on.",
        next: "Review what it requires and turn it on, or decline.",
        action: "Review what it requires",
      };
    case "other_build":
      return {
        says: "pins another build of this plugin than the one that is on. Nothing changes by itself.",
        next: "Turning it on from the Vagrantfile's build needs the pinned digest: install that file and update to it from the Plugins tab, or decline to stop being asked.",
        action: "Open the Plugins tab",
      };
    default:
      return {
        says: "lists this plugin. It is off, and it stays off until you turn it on.",
        next: "",
        action: "Review what it requires",
      };
  }
}

export const proposalAnnouncement = (p: PluginProposal, waiting: number) => {
  const more = waiting > 1 ? ` ${waiting} requests wait.` : "";
  const who = `The Vagrantfile of ${plain(p.environment)} lists the plugin ${plain(p.title)}.`;
  switch (p.package?.state) {
    case "missing":
      return `${who} It pins a package that is not installed on this computer.${more}`;
    case "other_build":
      return `${who} It pins another build than the one that is on. Nothing changes by itself.${more}`;
    default:
      return `${who} It is off until you turn it on.${more}`;
  }
};

/** A plugin another plugin needs for something, and what it is needed for. */
export type PluginRequirement = {
  /** The name of the plugin that is needed. */
  plugin: string;
  /** What it gives, in words that follow "gets". */
  gives: string;
  /** What the plugin does without it. */
  without: string;
};

/**
 * What a plugin needs another plugin for. The manifest has no field for it yet (api/openapi.yaml is unchanged), so the web code keeps the
 * table, and the CLI keeps the same one (`pluginRequires` in internal/vagrantcli/cmd_plugin.go). Gossip gets its HTTPS certificate from
 * `certs`; it works without it only in the shared-mount transport.
 */
export const PLUGIN_REQUIRES: Record<string, PluginRequirement[]> = {
  gossip: [
    {
      plugin: "certs",
      gives: "its HTTPS certificate",
      without: "Gossip serves no HTTPS and shows `certificate pending`",
    },
  ],
};

/** The plugins that `name` needs and that are off in this environment (listed and not enabled), each with its requirement. A list that is not known gives none. */
export function offRequirements(
  name: string,
  list: Plugin[] | undefined,
): { need: PluginRequirement; plugin: Plugin }[] {
  const out: { need: PluginRequirement; plugin: Plugin }[] = [];
  for (const need of PLUGIN_REQUIRES[name] ?? []) {
    const plugin = list?.find((x) => x.name === need.plugin);
    if (plugin && !plugin.enabled) out.push({ need, plugin });
  }
  return out;
}

// ---- Where a plugin comes from (third-party packages) ---------------------------------------------------------------------------------------
// A package's text (title, description, publisher, README, version) is the publisher's claim and untrusted: it is shown as text, cleaned of
// control and direction-changing characters, framed as "written by the publisher", and never turned into markup or a link.

// C0 and C1 controls except tab and line feed (a README has lines), the characters that change the direction of text, the zero-width ones and
// the line and paragraph separators.
// eslint-disable-next-line no-control-regex
const UNSAFE_TEXT = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u061c\u200b-\u200f\u2028-\u202e\u2060-\u2069\ufeff]/g;

/** A publisher's multi-line text (the README) as text a person can read: lines stay, controls and direction changes become U+FFFD. */
export function publisherText(s: string | undefined): string {
  return (s ?? "").replace(/\r\n?/g, "\n").replace(UNSAFE_TEXT, "\ufffd");
}

/** The package of a plugin: its source says so. A plugin without a source (an older daemon) is built in. */
export const isPackage = (x: { source?: PluginSource } | undefined): boolean => x?.source?.kind === "package";

/** "sha256:3f9a1c20": the digest as the badge shows it, the first 8 hexadecimal digits. */
export const shortDigest = (digest: string | undefined): string => `sha256:${(digest ?? "").slice(0, 8)}`;

/** The publisher as a claim: "Acme Ltd (claimed)", or the plain statement that the manifest names none. */
export function publisherClaim(source: Pick<PluginSource, "publisher" | "signed_by"> | undefined): string {
  if (source?.signed_by) return `signed by key ${plain(source.signed_by).slice(0, 16)}`;
  const name = plain(source?.publisher).trim();
  return name ? `${name} (claimed)` : "no publisher named (claimed)";
}

/**
 * Who signed a package, in words a person reads before they trust a package: the name they gave the key, or that nobody listed it. A signature that
 * checks out says that the holder of the key made the package, not who that is, so a key that is not on the trust list is said to count for nothing.
 * Every word of the key's comment and the person's name for it is text (cleaned).
 */
export function signerHeadline(sig: PluginSignature | undefined): string {
  switch (sig?.state) {
    case "trusted":
      return `Signed by ${plain(sig.name ?? "")} (a key on your trust list)`;
    case "unknown":
      return "Signed by a key that is not on your trust list";
    default:
      return "Not signed";
  }
}

/** The key behind a signature: its type and fingerprint, "" for an unsigned package. */
export const signerKey = (sig: PluginSignature | undefined): string =>
  sig && sig.state !== "none" && sig.fingerprint ? `${plain(sig.key_type ?? "")} ${plain(sig.fingerprint)}`.trim() : "";

/** The short form that stands for a signature in a list: "signed by acme", "signed by an unlisted key", or nothing. */
export function signerBadge(sig: PluginSignature | undefined): string {
  if (sig?.state === "trusted") return `signed by ${plain(sig.name ?? "")}`;
  if (sig?.state === "unknown") return "signed by an unlisted key";
  return "";
}

/** A name for the trust list is up to 40 characters with nothing that is not text. */
export const TRUST_NAME_MAX = 40;

/** What a plugin is called on screen: a built-in plugin by its title; a package by its local name, because its title is the publisher's claim. */
export const pluginLabel = (p: Pick<Plugin, "name" | "title" | "source">): string =>
  isPackage(p) ? plain(p.name) : p.title;

/** The source of a package record (the list of stored packages), as the plugin's `source` says it. */
export const sourceOfPackage = (p: {
  digest: string;
  version: string;
  publisher: string;
  signature?: PluginSignature;
}): PluginSource => ({
  kind: "package",
  digest: p.digest,
  version: p.version,
  publisher: p.publisher,
  ...(p.signature ? { signature: p.signature } : {}),
  ...(p.signature?.state === "trusted" && p.signature.fingerprint ? { signed_by: p.signature.fingerprint } : {}),
});

/** The permissions in the order the review shows them: the elevated ones first, each group in the manifest's order. */
export function permissionsElevatedFirst(list: readonly PluginPermission[]): PluginPermission[] {
  return [...list.filter((x) => x.class === "elevated"), ...list.filter((x) => x.class !== "elevated")];
}

/** The reason an elevated permission is elevated, in the web UI's words (by kind: the permission's own id has the publisher's names in it). */
const ELEVATED_KIND: Record<string, string> = {
  callback: "it can ask the daemon about this environment",
  feature: "a feature of the daemon depends on it",
  "serves-machines": "machines can reach it",
  "serves-agents": "AI agents can reach it",
  egress: "it can reach the network",
  volume: "it keeps data in a volume",
};

/** Why a review is elevated, in words: one clause per distinct reason. Empty when it is not elevated. */
export function elevatedReasons(
  review: Pick<PluginReview, "elevated" | "disk_limit">,
  perms: readonly PluginPermission[],
) {
  if (!review.elevated) return [];
  const out: string[] = [];
  for (const x of perms) {
    if (x.class !== "elevated") continue;
    const w = ELEVATED_KIND[x.kind] ?? "the daemon marked a permission elevated";
    if (!out.includes(w)) out.push(w);
  }
  if (review.disk_limit === "not_enforced") out.push("this computer does not enforce its disk limit");
  if (out.length === 0) out.push("the daemon marked it elevated");
  return out;
}

/**
 * The words of the box a person ticks for an elevated plugin. Only the plugin's local name (the person's own choice) is in it; the
 * reasons are the web UI's, by kind, never the publisher's text.
 */
export function elevatedLabel(
  local: string,
  review: Pick<PluginReview, "elevated" | "disk_limit">,
  perms: readonly PluginPermission[],
): string {
  return `I understand that ${plain(local)} is elevated: ${elevatedReasons(review, perms).join("; ")}.`;
}

/** Which machines a person chose in the review: nothing yet, all of them, or a list. */
export type MachinesChoice = { mode: "all" } | { mode: "only"; names: string[] } | undefined;

/** The `machines` of the request for a choice (undefined while none is made, or when the plugin serves no machine). */
export function machinesScope(serves: boolean | undefined, choice: MachinesChoice): PluginMachines | undefined {
  if (!serves || !choice) return undefined;
  return choice.mode === "all" ? { all: true, names: [] } : { all: false, names: [...choice.names] };
}

/** Whether the machines part of the review is answered: not needed, or "all", or a list with at least one name. */
export const machinesAnswered = (serves: boolean | undefined, choice: MachinesChoice): boolean =>
  !serves || (choice !== undefined && (choice.mode === "all" || choice.names.length > 0));

/** The rules of the button "Accept and turn on": a machines answer when the plugin serves machines, and the box ticked when it is elevated. */
export function canAccept(o: {
  review: Pick<PluginReview, "elevated" | "serves_machines">;
  choice: MachinesChoice;
  confirmed: boolean;
  busy?: boolean;
}): boolean {
  if (o.busy) return false;
  if (!machinesAnswered(o.review.serves_machines, o.choice)) return false;
  return !o.review.elevated || o.confirmed;
}

/** The sections of a review, in the order they are shown; "machines" is there only for a plugin that serves machines. */
export type ReviewSection = "origin" | "what" | "may" | "machines" | "limits" | "notes";
export function reviewSections(review: Pick<PluginReview, "serves_machines">): ReviewSection[] {
  return ["origin", "what", "may", ...(review.serves_machines ? (["machines"] as const) : []), "limits", "notes"];
}

/** The daemon's own sentences of a review, in the order they read: the fixed statements, what is not allowed, the disk note, the data note. */
export function reviewSentences(review: PluginReview): string[] {
  return [...review.statements, review.not_allowed, review.disk_note ?? "", review.data_note ?? ""].filter((x) => x);
}

/** The limits as lines: "128 MiB of memory", "1 CPU", ... */
export function limitLines(l: PluginLimits, bytesWords: (n: number) => string): { id: string; text: string }[] {
  return [
    { id: "memory", text: `${l.memory_mib} MiB of memory` },
    { id: "cpus", text: `${l.cpus} ${l.cpus === 1 ? "CPU" : "CPUs"}` },
    { id: "processes", text: `${l.processes} processes` },
    { id: "volume", text: `${bytesWords(l.volume_bytes)} of volume` },
  ];
}

/** Whether a file name looks like a package (the picker filters on it; the daemon reads the bytes and decides). */
export const looksLikePackage = (name: string): boolean => name.toLowerCase().endsWith(".weiplugin");

const HEX64 = /^[0-9a-f]{64}$/;
/** A pasted digest, as the daemon wants it (64 lower-case hex digits, `sha256:` allowed in front); undefined when it is not one. */
export function cleanDigest(s: string): string | undefined {
  const t = s
    .trim()
    .toLowerCase()
    .replace(/^sha256:/, "");
  return HEX64.test(t) ? t : undefined;
}

/** A local name's shape (the API's pattern; the daemon checks it again, and the reserved names and the skeleton rule too). */
export const NAME_RE = /^[a-z][a-z0-9-]{0,23}$/;

// ---- Updates ----------------------------------------------------------------------------------------------------------------------------------
// A package staged beside the one a plugin runs. The daemon's diff is shown as it is (its sentences are the daemon's, with what a publisher wrote
// cleaned and quoted); the web UI marks the lines that give the plugin more, in words, and asks for what the daemon asks for.

/** The way a line of the diff changes things, in a word. */
export const DIFF_CHANGE_TEXT: Record<string, string> = {
  added: "Added",
  removed: "Removed",
  changed: "Changed",
  same: "No change",
};

/** A mark on a line of the diff: the word, and the tone of its badge. */
export type DiffMark = {
  id: "more" | "elevated";
  text: string;
  tone: BadgeTone;
};

/** The marks of a line: "More access" for one that widens, and "Elevated" for a widening line that is an elevated permission. Words, not colour alone. */
export function diffMarks(l: Pick<PluginDiffLine, "widens" | "elevated">): DiffMark[] {
  const out: DiffMark[] = [];
  if (l.widens) out.push({ id: "more", text: "More access", tone: "warn" });
  if (l.widens && l.elevated) out.push({ id: "elevated", text: "Elevated", tone: "bad" });
  return out;
}

/** The lines of a diff, the ones that widen first (the daemon sends them so; this keeps it so for a list that arrives in another order), each group in its own order. */
export function diffInOrder(lines: readonly PluginDiffLine[]): PluginDiffLine[] {
  return [...lines.filter((l) => l.widens), ...lines.filter((l) => !l.widens)];
}

/** How many lines give the plugin more, for a heading and a screen reader. */
export const wideningCount = (lines: readonly PluginDiffLine[]): number => lines.filter((l) => l.widens).length;

/** The sentence of a block's box: what the person says by ticking it (the daemon's reason is shown with it, as text). */
export const BLOCK_LABEL: Record<string, string> = {
  allow_downgrade: "I mean to go to a lower version",
  allow_publisher_change: "I accept another publisher's claim",
};

/** The label of the box for a block; a block this web UI does not know is still shown, by the daemon's own words. */
export const blockLabel = (b: Pick<PluginUpdateBlock, "override" | "code"> & { pointer?: string }): string =>
  b.override === "allow_publisher_change" && b.pointer === "/plugin.sig"
    ? "I accept a package signed by another key, or by none"
    : (BLOCK_LABEL[b.override] ?? `I mean this (${plain(b.code)})`);

/** The request fields that ticked blocks make (`allow_downgrade: true`, ...), for the overrides the daemon knows. */
export function blockOverrides(
  blocked: readonly PluginUpdateBlock[],
  ticked: Readonly<Record<string, boolean>>,
): Pick<PluginUpdateRequest, "allow_downgrade" | "allow_publisher_change"> {
  const out: Pick<PluginUpdateRequest, "allow_downgrade" | "allow_publisher_change"> = {};
  for (const b of blocked) {
    if (!ticked[b.override]) continue;
    if (b.override === "allow_downgrade") out.allow_downgrade = true;
    if (b.override === "allow_publisher_change") out.allow_publisher_change = true;
  }
  return out;
}

/** Every block of the update has its box ticked. */
export const blocksAnswered = (
  blocked: readonly PluginUpdateBlock[],
  ticked: Readonly<Record<string, boolean>>,
): boolean => blocked.every((b) => ticked[b.override] === true);

/** The name a person types for an update that widens an elevated permission: it is the plugin's local name, exactly. */
export const typedNameOk = (typed: string, local: string): boolean => typed.trim() === local;

/** The update asks for the machines to be chosen: it serves machines and the plugin has no machines accepted yet (it did not serve any). */
export const updateNeedsMachines = (update: Pick<PluginUpdate, "review">, plugin: Pick<Plugin, "machines">): boolean =>
  !!update.review.serves_machines && !plugin.machines;

/**
 * The rules of the button "Accept the update": every block has its box ticked, the name is typed when an elevated permission is added, and
 * the machines are chosen when the update serves machines and the plugin had none. An update that only narrows or keeps asks for nothing more.
 */
export function canAcceptUpdate(o: {
  update: Pick<PluginUpdate, "blocked" | "elevated" | "review">;
  plugin: Pick<Plugin, "name" | "machines">;
  ticked: Readonly<Record<string, boolean>>;
  typed: string;
  choice: MachinesChoice;
  busy?: boolean;
}): boolean {
  if (o.busy) return false;
  if (!blocksAnswered(o.update.blocked, o.ticked)) return false;
  if (o.update.elevated && !typedNameOk(o.typed, o.plugin.name)) return false;
  return !updateNeedsMachines(o.update, o.plugin) || machinesAnswered(true, o.choice);
}

/** What the request that accepts the update says: the package, the hash seen, the overrides ticked, and the machines when they are asked for. */
export function acceptRequest(o: {
  update: Pick<PluginUpdate, "digest" | "hash" | "blocked" | "review">;
  plugin: Pick<Plugin, "machines">;
  ticked: Readonly<Record<string, boolean>>;
  choice: MachinesChoice;
}): PluginUpdateRequest {
  const scope = updateNeedsMachines(o.update, o.plugin) ? machinesScope(true, o.choice) : undefined;
  return {
    package: o.update.digest,
    accept: o.update.hash,
    ...blockOverrides(o.update.blocked, o.ticked),
    ...(scope ? { machines: scope } : {}),
  };
}

// ---- Settings --------------------------------------------------------------------------------------------------------------------------------
// The plugin declares typed settings in its manifest; the values are text on the wire. The daemon is the authority: checkSetting mirrors its rules
// only to say what is wrong before a request is made.

const INT_TEXT = /^(0|-?[1-9][0-9]*)$/;
const INT64_MAX = 9223372036854775807n;
const INT64_MIN = -9223372036854775808n;

/** Why `text` is not a value of the setting, or "" when it is (the daemon's rules: an int is a whole number in decimal within its bounds, a string is not longer than `max_length` and has no control character, a bool is `true` or `false`, an enum is one of its values). */
export function checkSetting(def: PluginSetting, text: string): string {
  switch (def.type) {
    case "bool":
      return text === "true" || text === "false" ? "" : "Must be on or off (true or false).";
    case "int": {
      if (!INT_TEXT.test(text)) return "Must be a whole number in decimal, like 12.";
      const n = BigInt(text);
      if (n > INT64_MAX || n < INT64_MIN) return "Must be a whole number in decimal, like 12.";
      const lo = def.min === undefined ? undefined : BigInt(def.min);
      const hi = def.max === undefined ? undefined : BigInt(def.max);
      if ((lo !== undefined && n < lo) || (hi !== undefined && n > hi))
        return lo !== undefined && hi !== undefined
          ? `Must be ${lo} to ${hi}; ${text} is outside that.`
          : `Must be within the bounds of the setting; ${text} is outside them.`;
      return "";
    }
    case "enum":
      return (def.values ?? []).includes(text) ? "" : `Must be one of: ${(def.values ?? []).map(plain).join(", ")}.`;
    case "string": {
      const n = [...text].length;
      const max = def.max_length ?? 0;
      if (n > max) return `Must be at most ${max} characters; this is ${n}.`;
      // eslint-disable-next-line no-control-regex
      if (/[\u0000-\u0008\u000a-\u001f\u007f\ufffd]/.test(text)) return "Must be text without control characters.";
      return "";
    }
    default:
      return "This web UI does not know this type of setting.";
  }
}

/** The settings a plugin declares (none for a built-in plugin). */
export const settingDefs = (p: Pick<Plugin, "manifest">): PluginSetting[] => p.manifest.settings ?? [];

/** The values the plugin gets: the one that was set, else the default, for each setting it declares. */
export function settingsOf(p: Pick<Plugin, "manifest" | "config">): Record<string, string> {
  const out: Record<string, string> = {};
  for (const d of settingDefs(p)) out[d.name] = p.config?.[d.name] ?? d.default;
  return out;
}

/** The `config` a form sends: only the values that differ from the default (a setting that is not in it is its default, so "reset" is an empty one). */
export function configToSend(
  defs: readonly PluginSetting[],
  values: Readonly<Record<string, string>>,
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const d of defs) {
    const v = values[d.name];
    if (v !== undefined && v !== d.default) out[d.name] = v;
  }
  return out;
}

/** The first problem of each setting that has one, by name. */
export function settingProblems(
  defs: readonly PluginSetting[],
  values: Readonly<Record<string, string>>,
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const d of defs) {
    const w = checkSetting(d, values[d.name] ?? d.default);
    if (w) out[d.name] = w;
  }
  return out;
}

/** The bounds of a setting in a few words, for its help text ("1 to 64", "up to 40 characters", "one of a, b"); empty for a bool. */
export function settingBounds(d: PluginSetting): string {
  switch (d.type) {
    case "int":
      return d.min !== undefined && d.max !== undefined ? `A whole number, ${d.min} to ${d.max}.` : "A whole number.";
    case "string":
      return `Text of up to ${d.max_length ?? 0} characters.`;
    case "enum":
      return `One of: ${(d.values ?? []).map(plain).join(", ")}.`;
    default:
      return "";
  }
}

/** What a setting's default is, as a person reads it ("on", "off", the text, or "empty"). */
export function settingDefaultText(d: PluginSetting): string {
  if (d.type === "bool") return d.default === "true" ? "on" : "off";
  return d.default === "" ? "empty" : plain(d.default);
}

/** The field of a daemon's refusal that is a setting's: `/config/<name>` gives the name. */
export const settingPointer = (name: string): string => `/config/${name}`;

// ---- Proposals by digest ---------------------------------------------------------------------------------------------------------------------

/** A short word for how the package a Vagrantfile pins stands. */
export const PROPOSAL_STATE_TEXT: Record<string, string> = {
  missing: "Package not installed",
  ready: "Package installed",
  other_build: "On from another build",
};

export const PROPOSAL_STATE_TONE: Record<string, BadgeTone> = {
  missing: "warn",
  ready: "info",
  other_build: "warn",
};

/** What the state means for the person, in the web UI's words (the project's url is shown apart, as text). */
export function proposalStateWords(pp: Pick<PluginProposalPackage, "state">): string {
  switch (pp.state) {
    case "missing":
      return "This computer does not have the file. Nothing is fetched: get the file from where the project says, and install it from the Packages tab with Add plugin. The plugin stays off until then.";
    case "ready":
      return "The file is installed. Review it and turn the plugin on, or decline.";
    case "other_build":
      return "The plugin is on from another build than the one the Vagrantfile pins. Nothing changes until you act: install the pinned file and update to it, or decline.";
    default:
      return "";
  }
}

/**
 * Where a package's name is on from another file: the environment and the version it runs there, for each environment that has the name on
 * from a package other than `pkg` and does not have `pkg` on. A name that is on from no other file gives none.
 */
export function otherVersionsOn(
  all: readonly {
    local_name: string;
    digest: string;
    version: string;
    enabled_in: string[];
  }[],
  pkg: { local_name: string; digest: string; enabled_in?: readonly string[] },
): { env: string; version: string }[] {
  const out: { env: string; version: string }[] = [];
  for (const x of all) {
    if (x.local_name !== pkg.local_name || x.digest === pkg.digest) continue;
    for (const env of x.enabled_in) if (!pkg.enabled_in?.includes(env)) out.push({ env, version: x.version });
  }
  return out.sort((a, b) => a.env.localeCompare(b.env));
}
