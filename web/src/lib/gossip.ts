import type {
  BadgeTone,
  GossipPush,
  GossipPushFlag,
  GossipPushRule,
  GossipRemote,
  GossipRemoteProposal,
} from "../api/types";
import { plain, span } from "./egress";
import { plural } from "./words";

// The words and the rules of the Gossip section of an environment (docs/gossip.md): what a push says to a person, how a remote's push policy is
// edited as a form and put back as the API's rules, and how a state is told. Nothing here asks the daemon.

/** The states of a push, in words and tones. `waiting` is a card. */
export const PUSH_STATE: Record<GossipPush["state"], { text: string; tone: BadgeTone }> = {
  waiting: { text: "Waiting for you", tone: "warn" },
  running: { text: "Pushing", tone: "info" },
  pushed: { text: "Pushed", tone: "ok" },
  failed: { text: "Failed", tone: "bad" },
  denied: { text: "Refused by a rule", tone: "bad" },
  declined: { text: "Declined", tone: "" },
  expired: { text: "Expired", tone: "" },
};

/** The cards that wait, the oldest first (the one that ends first is answered first). */
export function waitingPushes(list: readonly GossipPush[] | undefined): GossipPush[] {
  return (list ?? []).filter((p) => p.state === "waiting").sort((a, b) => a.created_at.localeCompare(b.created_at));
}

/** A commit id as a person reads it. */
export const shortCommit = (c: string | undefined): string => (c ?? "").slice(0, 8);

const FLAG_KIND: Record<string, string> = {
  "private-key": "a private key",
  token: "something that looks like a token",
  "secret-file": "a file that is usually secret",
};

/** What the preview found, by file and kind. Never the text: the plugin never says it. */
export function flagWords(f: GossipPushFlag): string {
  const what = FLAG_KIND[f.kind] ?? plain(f.kind);
  return f.file ? `${what} in ${plain(f.file)}` : what;
}

/** How the commits go out, in words. */
export function signingWords(p: Pick<GossipPush, "sign" | "key" | "committer">): string {
  const who = p.committer ? `${plain(p.committer.name)} <${plain(p.committer.email)}>` : "";
  switch (p.sign) {
    case "resign":
      return `Each commit is made again with ${who || "the remote's committer"} as its committer and signed with the key ${shortKey(p.key)}; the authors, messages and order stay.`;
    case "squash":
      return `All the commits become one, by ${who || "the remote's committer"}, signed with the key ${shortKey(p.key)}.`;
    default:
      return "The commits go out as they are, unsigned.";
  }
}

/** A key's fingerprint, short (the whole one in the title). */
export function shortKey(fp: string | undefined): string {
  const f = plain(fp);
  if (!f) return "";
  return f.length > 20 ? `${f.slice(0, 15)}...${f.slice(-4)}` : f;
}

/** The size of a push in a line: "3 commits, 5 files, 1.2 KiB". */
export function sizeWords(p: GossipPush["preview"], bytes: (n: number) => string): string {
  return [
    `${p.commits} ${plural(p.commits, "commit")}`,
    `${p.files} ${plural(p.files, "file")}`,
    bytes(p.bytes),
    p.fast_forward ? "a fast-forward" : "not a fast-forward",
  ].join(", ");
}

/** One line for the screen reader when a card arrives. */
export function pushAnnouncement(env: string, p: GossipPush, waitingNow: number): string {
  const n = waitingNow > 1 ? ` ${waitingNow} requests are waiting.` : "";
  return `${plain(p.machine)} of ${plain(env)} would push ${plain(p.ref)} to ${plain(p.remote)} as ${plain(p.to)}, and waits for you.${n}`;
}

/** What a card says it waits for, as a short span ("23 h", "4 min"). */
export function waitsSpan(p: GossipPush, nowMs: number): { text: string; over: boolean } {
  const t = Date.parse(p.expires_at ?? "");
  if (Number.isNaN(t)) return { text: "", over: false };
  if (t <= nowMs) return { text: "the wait is over", over: true };
  return { text: `waits ${span(t - nowMs)} more`, over: false };
}

/** The history's line for a push that has ended or goes: what it did, or why it did not. */
export function pushOutcome(p: GossipPush): string {
  switch (p.state) {
    case "pushed":
      return `${p.pushed ? `The remote's branch is at ${shortCommit(p.pushed)}` : "The remote has it"}${p.signed ? `, ${p.signed} ${plural(p.signed, "commit")} signed` : ""}.`;
    case "failed":
    case "denied":
      return plain(p.error) || (p.state === "denied" ? plain(p.decision.reason) : "It did not arrive.");
    case "declined":
      return `Declined by ${plain(p.decided_by) || "a person"}.`;
    case "expired":
      return "Nobody answered in time; nothing was sent.";
    case "running":
      return "It goes now.";
    default:
      return plain(p.decision.reason);
  }
}

// ---- the remote's push policy, as a form ----------------------------------------------------------------------------------------------

/** One rule of the policy while it is edited: every field is the text of its input ("" is not set). */
export interface RuleDraft {
  from: string;
  machine: string;
  label: string;
  kind: "" | "commits" | "snapshot" | "notes";
  to: string;
  commits: string;
  files: string;
  bytes: string;
  ff: boolean;
  action: "allow" | "ask" | "deny";
  protected: "" | "allow" | "ask";
  sign: "" | "resign" | "squash" | "none";
  key: string;
  override: "" | "allowed" | "never";
  rate: string;
}

export const emptyRule = (): RuleDraft => ({
  from: "",
  machine: "",
  label: "",
  kind: "",
  to: "",
  commits: "",
  files: "",
  bytes: "",
  ff: false,
  action: "ask",
  protected: "",
  sign: "",
  key: "",
  override: "",
  rate: "",
});

/** A rule of the API as a draft. */
export function draftOf(r: GossipPushRule): RuleDraft {
  const n = (v: number | undefined) => (v === undefined ? "" : String(v));
  return {
    from: r.from ?? "",
    machine: r.machine ?? "",
    label: r.label ?? "",
    kind: r.kind ?? "",
    to: r.to ?? "",
    commits: n(r.where?.commits),
    files: n(r.where?.files),
    bytes: n(r.where?.bytes),
    ff: r.where?.ff ?? false,
    action: r.action ?? "ask",
    protected: r.protected ?? "",
    sign: r.sign ?? "",
    key: r.key ?? "",
    override: r.override ?? "",
    rate: n(r.rate),
  };
}

/** A problem with one rule's text: the field's pointer (inside the rule) and the words. */
export interface RuleProblem {
  field: keyof RuleDraft;
  reason: string;
}

const intIn = (s: string, min: number, max: number): number | undefined => {
  if (!/^[0-9]+$/.test(s.trim())) return undefined;
  const n = Number(s);
  return n >= min && n <= max ? n : undefined;
};

/**
 * The API's rule for a draft, or what is wrong with it. The daemon checks everything again (and names the field); this catches what a person can
 * fix without asking: a number that is not one, an allow that says no way to sign.
 */
export function ruleOf(d: RuleDraft): { rule: GossipPushRule } | { problem: RuleProblem } {
  const rule: GossipPushRule = {};
  const text = (k: "from" | "machine" | "label" | "to" | "key", max: number): RuleProblem | undefined => {
    const v = d[k].trim();
    if (v.length > max) return { field: k, reason: `At most ${max} characters.` };
    if (v) rule[k] = v;
    return undefined;
  };
  for (const [k, max] of [
    ["from", 300],
    ["machine", 64],
    ["label", 32],
    ["to", 300],
    ["key", 100],
  ] as const) {
    const p = text(k, max);
    if (p) return { problem: p };
  }
  if (d.kind) rule.kind = d.kind;
  const where: NonNullable<GossipPushRule["where"]> = {};
  if (d.commits.trim()) {
    const n = intIn(d.commits, 1, 100000);
    if (n === undefined) return { problem: { field: "commits", reason: "A whole number from 1 to 100000." } };
    where.commits = n;
  }
  if (d.files.trim()) {
    const n = intIn(d.files, 1, 1000000);
    if (n === undefined) return { problem: { field: "files", reason: "A whole number from 1 to 1000000." } };
    where.files = n;
  }
  if (d.bytes.trim()) {
    const n = intIn(d.bytes, 1, Number.MAX_SAFE_INTEGER);
    if (n === undefined) return { problem: { field: "bytes", reason: "A whole number of bytes, 1 or more." } };
    where.bytes = n;
  }
  if (d.ff) where.ff = true;
  if (Object.keys(where).length) rule.where = where;
  rule.action = d.action;
  if (d.protected) rule.protected = d.protected;
  if (d.sign) rule.sign = d.sign;
  if (d.action === "allow" && !d.sign)
    return {
      problem: { field: "sign", reason: "A rule that lets a push go without asking says how the commits are signed." },
    };
  if (d.override) rule.override = d.override;
  if (d.rate.trim()) {
    const n = intIn(d.rate, 1, 1000);
    if (n === undefined) return { problem: { field: "rate", reason: "A whole number from 1 to 1000." } };
    rule.rate = n;
  }
  return { rule };
}

/** What a rule says, in one line, for the table. */
export function ruleLine(r: GossipPushRule): string {
  const who = [r.machine && `machine ${r.machine}`, r.label && `label ${r.label}`, r.from && `from ${r.from}`, r.kind]
    .filter(Boolean)
    .join(", ");
  const w = r.where
    ? [
        r.where.commits && `up to ${r.where.commits} ${plural(r.where.commits, "commit")}`,
        r.where.files && `up to ${r.where.files} ${plural(r.where.files, "file")}`,
        r.where.bytes && `up to ${r.where.bytes} bytes`,
        r.where.ff && "fast-forward only",
      ]
        .filter(Boolean)
        .join(", ")
    : "";
  const act = { allow: "lets it go", ask: "asks you", deny: "refuses" }[r.action ?? "ask"];
  const sign = r.sign ? `, ${{ resign: "re-signed", squash: "squashed and signed", none: "unsigned" }[r.sign]}` : "";
  return `${who || "Any push"}${r.to ? ` to ${r.to}` : ""}${w ? ` (${w})` : ""}: ${act}${r.action === "allow" ? sign : ""}`;
}

/** What a remote's whole policy comes to in a few words, for its row. */
export function policyWords(rules: readonly GossipPushRule[] | undefined): string {
  const n = rules?.length ?? 0;
  if (n === 0) return "Every push asks you";
  const allow = rules!.filter((r) => r.action === "allow").length;
  return `${n} ${plural(n, "rule")}${allow ? `, ${allow} ${plural(allow, "lets", "let")} a push go without asking` : ""}`;
}

/** What a remote says of its last fetch, in a short line. */
export function fetchWords(r: GossipRemote, now: number, relative: (iso: string, now: number) => string): string {
  const f = r.last_fetch;
  if (!f) return "Not fetched yet";
  if (!f.ok) return `Failed ${relative(f.at, now)}: ${plain(f.error) || "no reason given"}`;
  return `${f.refs} ${plural(f.refs, "ref")} ${relative(f.at, now)}${f.by ? ` (${plain(f.by)})` : ""}`;
}

/** How a credential is said: never its value. */
export function credentialWords(r: GossipRemote): string {
  const c = r.credential;
  if (!c.set || c.kind === "none") return "None: a push needs one";
  return c.kind === "basic" ? `A token for the user ${plain(c.user) || "git"}` : "A bearer token";
}

/** The host of an address for a row: what a person recognises. */
export function hostOf(url: string): string {
  try {
    return new URL(url).host;
  } catch {
    return url;
  }
}

const CHANGE_WORDS: Record<GossipRemoteProposal["change"], string> = {
  new: "A new remote",
  looser: "It would let more happen than the remote you accepted",
  tighter: "It only narrows the remote you accepted",
  same: "The same as the remote you accepted",
};
export const proposalChange = (c: GossipRemoteProposal["change"]) => CHANGE_WORDS[c] ?? c;

/** A glob a person types for a rule, in a sentence. */
export const GLOB_HINT =
  "A glob: * matches any run of characters (slashes too), ? matches one character that is not a slash. Empty matches anything.";

/** A guest's text of several lines (a diff): each line as `plain` says, with the line breaks and the tabs kept. */
export function multiline(s: string | undefined): string {
  return (s ?? "")
    .replace(/\r\n?/g, "\n")
    .split("\n")
    .map((l) => plain(l.replace(/\t/g, "    ")))
    .join("\n");
}
