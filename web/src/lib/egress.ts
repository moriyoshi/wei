import { createSignal } from "solid-js";
import type {
  BadgeTone,
  EgressCA,
  EgressDecision,
  EgressLogEntry,
  EgressMachine,
  EgressPending,
  EgressPlugin,
  EgressRule,
  EgressRuleRequest,
  EgressRuleSpec,
  Environment,
  Machine,
} from "../api/types";
import { count } from "./words";

// What the egress pages show and send, as plain functions, so that each can be tested without a page. Anything a machine said (a
// destination, a program, a name) is untrusted text: it is shown as text only, never as markup or a link, with the characters
// that could make it read as something else taken out (`plain`).

// ---- text that came from a machine -----------------------------------------------------------------------------------------------

// C0 and C1 controls, and the characters that change the direction of text (a name can be made to read backwards), the zero-width
// ones and the line and paragraph separators.
// eslint-disable-next-line no-control-regex
const UNSAFE = /[\u0000-\u001f\u007f-\u009f\u061c\u200b-\u200f\u2028-\u202e\u2060-\u2069\ufeff]/g;

/** Text from a machine, as a person reads it: no control characters and nothing that reorders the text. */
export function plain(s: string | undefined): string {
  return (s ?? "").replace(UNSAFE, "\ufffd");
}

/** Shortens in the middle, where a long name keeps what tells it apart: how it begins and what it ends with. The full text goes in a `title`. */
export function middleTruncate(s: string, max = 56): string {
  const chars = [...s];
  if (chars.length <= max) return s;
  const keep = max - 1;
  const head = Math.ceil(keep * 0.6);
  const tail = keep - head;
  return `${chars.slice(0, head).join("")}\u2026${chars.slice(chars.length - tail).join("")}`;
}

// ---- a question that waits ---------------------------------------------------------------------------------------------------------

/** The questions that wait for an answer, the oldest first. An expired or decided one is not asked about again. */
export function waiting(list: readonly EgressPending[] | undefined): EgressPending[] {
  return (list ?? [])
    .filter((p) => p.state === "waiting")
    .sort((a, b) => Date.parse(a.first_at) - Date.parse(b.first_at));
}

/** The plugins that asked (a plugin's question has no machine: it is the plugin's own). */
export const pluginsAsking = (p: Pick<EgressPending, "plugins">): string[] => (p.plugins ?? []).map(plain);
/** A question of a plugin: answered with once or plugin only, and never offered a wider rule. */
export const isPluginQuestion = (p: Pick<EgressPending, "plugins">) => (p.plugins?.length ?? 0) > 0;

/** "web", "web and db", "web, db and 2 more". A plugin's question names the plugin. */
export function whoAsked(p: Pick<EgressPending, "machines"> & Partial<Pick<EgressPending, "plugins">>): string {
  if (isPluginQuestion(p)) return listWho(pluginsAsking(p), "A plugin");
  return listWho(p.machines.map(plain), "A machine");
}

function listWho(m: string[], none: string): string {
  if (m.length <= 1) return m[0] ?? none;
  if (m.length === 2) return `${m[0]} and ${m[1]}`;
  if (m.length === 3) return `${m[0]}, ${m[1]} and ${m[2]}`;
  return `${m[0]}, ${m[1]} and ${m.length - 2} more`;
}

/** What was asked for, as one piece of text: `archive.ubuntu.com:443`, or the name alone for a lookup. */
export function targetText(p: Pick<EgressPending, "destination" | "port" | "kind" | "address">): string {
  const d = plain(p.destination);
  if (p.kind === "dns" || !p.port) return d;
  return `${d.includes(":") ? `[${d}]` : d}:${p.port}`;
}

export const isLookup = (p: Pick<EgressPending, "kind">) => p.kind === "dns";

const askers = (p: Pick<EgressPending, "machines" | "plugins">) =>
  isPluginQuestion(p) ? p.plugins!.length : p.machines.length;

/** The question's own sentence: who wants what. */
export function sentence(p: EgressPending): {
  who: string;
  verb: string;
  what: string;
  proto: string;
} {
  const plural = askers(p) > 1;
  return {
    who: whoAsked(p),
    verb: isLookup(p) ? (plural ? "want to look up" : "wants to look up") : plural ? "want to reach" : "wants to reach",
    what: targetText(p),
    proto: isLookup(p) ? "DNS lookup" : plain(p.proto),
  };
}

/** The line a screen reader hears when a request arrives (one line, in the polite live region). */
export function announcement(p: EgressPending, waiting: number): string {
  const s = sentence(p);
  const what = isLookup(p) ? s.what : `${plain(p.destination)} port ${p.port}`;
  const verb = isLookup(p)
    ? askers(p) > 1
      ? "want to look up"
      : "wants to look up"
    : askers(p) > 1
      ? "want"
      : "wants";
  const who = isPluginQuestion(p) ? `${s.who} (plugin of ${plain(p.environment)})` : s.who;
  return `Network request: ${who} ${verb} ${what}. ${waiting} waiting.`;
}

/** Seconds, as `1:48`. */
export function clock(totalSeconds: number): string {
  const s = Math.max(0, Math.round(totalSeconds));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

/** How long the connection still waits, in words that do not depend on colour. */
export function countdown(expiresAt: string, nowMs: number): { text: string; over: boolean } {
  const t = Date.parse(expiresAt);
  if (Number.isNaN(t)) return { text: "", over: false };
  const left = Math.ceil((t - nowMs) / 1000);
  if (left <= 0) return { text: "the wait is over", over: true };
  return { text: `waits ${clock(left)} more`, over: false };
}

/** "12 s", "3 min", "2 h": a short span. */
export function span(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.round(s / 60)} min`;
  return `${Math.round(s / 3600)} h`;
}

/** "3 attempts, first 12 s ago". */
export function attemptsText(p: Pick<EgressPending, "attempts" | "first_at">, nowMs: number): string {
  const first = Date.parse(p.first_at);
  const n = count(p.attempts, "attempt");
  return Number.isNaN(first) ? n : `${n}, first ${span(nowMs - first)} ago`;
}

/** "5 minutes", "90 seconds": how long an allow-once lasts, in words. */
export function onceWords(seconds: number): string {
  if (seconds % 3600 === 0) return `${seconds / 3600} ${seconds === 3600 ? "hour" : "hours"}`;
  if (seconds >= 120 && seconds % 60 === 0) return `${seconds / 60} minutes`;
  if (seconds === 60) return "1 minute";
  return `${seconds} seconds`;
}

/** A name that has a form in Unicode that is not its ASCII one: a person should look at both. */
export const hasUnicodeForm = (p: Pick<EgressPending, "unicode" | "destination">) =>
  !!p.unicode && p.unicode !== p.destination;

// ---- the answer --------------------------------------------------------------------------------------------------------------------

export type Choice =
  | { kind: "once" }
  | { kind: "always" }
  | { kind: "suggestion"; index: number }
  | { kind: "machine"; machine?: string }
  | { kind: "deny" }
  | { kind: "deny-always" };

/** The protocol a rule made from a question must carry: the default (tcp) is left out. */
function protoOf(p: Pick<EgressPending, "proto">): Pick<EgressRuleSpec, "proto"> | Record<string, never> {
  return p.proto === "udp" || p.proto === "any" ? { proto: p.proto } : {};
}

/** The request for one of the buttons. "Allow always" with no rule given is the question's own destination and port, for the environment. */
export function decisionBody(p: EgressPending, c: Choice): EgressDecision {
  // A plugin's question has two scopes: once, and the plugin. An environment's or a machine's rule never reaches a plugin.
  if (isPluginQuestion(p)) {
    switch (c.kind) {
      case "once":
        return { decision: "allow", scope: "once" };
      case "deny":
        return { decision: "deny", scope: "once" };
      case "deny-always":
        return { decision: "deny", scope: "plugin" };
      default:
        return { decision: "allow", scope: "plugin" };
    }
  }
  switch (c.kind) {
    case "once":
      return { decision: "allow", scope: "once" };
    case "always":
      return { decision: "allow", scope: "environment" };
    case "machine":
      // With several machines asking, the rule is for the one that was chosen; one machine needs no name.
      return {
        decision: "allow",
        scope: "machine",
        ...(c.machine && p.machines.length > 1 ? { machine: c.machine } : {}),
      };
    case "deny":
      return { decision: "deny", scope: "once" };
    case "deny-always":
      return { decision: "deny", scope: "environment" };
    case "suggestion": {
      const s = p.suggestions[c.index];
      if (!s) return { decision: "allow", scope: "environment" };
      return {
        decision: "allow",
        scope: "environment",
        rule: {
          host: s.host,
          ...(s.ports.length ? { ports: s.ports } : {}),
          ...protoOf(p),
        },
      };
    }
  }
}

/** The menu of "Allow always": the daemon's own suggestions (its words), and a rule for the one machine that asked. */
export function alwaysChoices(p: EgressPending): { choice: Choice; label: string; why?: string; disabled?: boolean }[] {
  // A plugin's question has no menu: "Allow always" is this destination and port, for the plugin.
  if (isPluginQuestion(p)) return [];
  const out: {
    choice: Choice;
    label: string;
    why?: string;
    disabled?: boolean;
  }[] = p.suggestions.map((s, i) => ({
    choice: { kind: "suggestion", index: i },
    label: plain(s.label),
  }));
  // One "Only <machine>" for each machine that asked: the rule is for that one.
  if (p.machines.length <= 1) {
    out.push({
      choice: { kind: "machine" },
      label: `Only ${plain(p.machines[0] ?? "this machine")}`,
    });
  } else {
    for (const m of p.machines)
      out.push({
        choice: { kind: "machine", machine: m },
        label: `Only ${plain(m)}`,
      });
  }
  return out;
}

/** What a person is told when what they decided was decided already, in the other window's way or in ours. */
export const DECIDED_ELSEWHERE = "Already decided in another window";

/** The same, with the answer that stands (the daemon sends it in the `409`): "Already allowed always in another window". */
export function standingNote(p: Pick<EgressPending, "decision" | "scope"> | undefined): string {
  const verb = p?.decision === "allow" ? "allowed" : p?.decision === "deny" ? "denied" : "";
  if (!verb) return DECIDED_ELSEWHERE;
  const how =
    p?.scope === "once"
      ? " once"
      : p?.scope === "machine"
        ? " for one machine"
        : p?.scope === "plugin"
          ? " always for the plugin"
          : p?.scope === "environment"
            ? " always"
            : "";
  return `Already ${verb}${how} in another window`;
}

/** The words of an answer that was taken, for the live region and the toast. */
export function decidedText(p: EgressPending, c: Choice): string {
  const what = targetText(p);
  switch (c.kind) {
    case "once":
      return `Allowed once: ${what}`;
    case "deny":
      return `Denied: ${what}`;
    case "deny-always":
      return `Denied always: ${what}`;
    default:
      return `Allowed always: ${what}`;
  }
}

/** The cards of the tray: the questions that wait here, minus those this window just answered, plus those that are still saying why they went. */
export function trayCards(
  waitingNow: readonly EgressPending[],
  answered: ReadonlySet<string>,
  lingering: readonly { pending: EgressPending; note: string }[],
): { pending: EgressPending; note?: string }[] {
  const out: { pending: EgressPending; note?: string }[] = [];
  const seen = new Set<string>();
  for (const l of lingering) {
    seen.add(l.pending.id);
    out.push({ pending: l.pending, note: l.note });
  }
  for (const p of waitingNow) if (!seen.has(p.id) && !answered.has(p.id)) out.push({ pending: p });
  return out.sort((a, b) => Date.parse(a.pending.first_at) - Date.parse(b.pending.first_at));
}

// ---- the page's title ---------------------------------------------------------------------------------------------------------------

const COUNT_PREFIX = /^\(\d+\) /;
export const stripCount = (title: string) => title.replace(COUNT_PREFIX, "");
export const titleWithCount = (base: string, n: number) => (n > 0 ? `(${n}) ${stripCount(base)}` : stripCount(base));

// ---- what this window remembers --------------------------------------------------------------------------------------------------

const [open, setOpen] = createSignal(false);
/** Whether the tray is showing its cards (it opens when a request arrives, and a person collapses it). */
export const trayOpen = open;
export const setTrayOpen = setOpen;

const [answered, setAnswered] = createSignal<ReadonlySet<string>>(new Set<string>());
/** The questions that this window answered: their cards go at once, and not when the event says the same. */
export const answeredHere = answered;
export function markAnswered(id: string) {
  setAnswered((s) => new Set(s).add(id));
}
/** Forget the answers of questions that the daemon does not list any more (so the set does not grow). */
export function pruneAnswered(listed: ReadonlySet<string>) {
  const cur = answered();
  if ([...cur].every((id) => listed.has(id))) return;
  setAnswered(new Set<string>([...cur].filter((id) => listed.has(id))));
}

export interface Lingering {
  pending: EgressPending;
  note: string;
}
const [linger, setLinger] = createSignal<Lingering[]>([]);
export const lingering = linger;
/** A card that stays a moment longer to say what happened to it (answered in another window), then goes. */
export function lingerWithNote(pending: EgressPending, note: string, ms = 3500) {
  setLinger((l) => [...l.filter((x) => x.pending.id !== pending.id), { pending, note }]);
  setTimeout(() => setLinger((l) => l.filter((x) => x.pending.id !== pending.id)), ms);
}
export function resetEgressWindow() {
  setOpen(false);
  setAnswered(new Set<string>());
  setLinger([]);
}

// ---- browser notifications (opt-in, per browser) -------------------------------------------------------------------------------

const NOTIFY_KEY = "wei.egress-notify";
function readNotify(): boolean {
  try {
    return localStorage.getItem(NOTIFY_KEY) === "on";
  } catch {
    return false;
  }
}
const [notify, setNotify] = createSignal(readNotify());
/** Whether a person asked for a notification about a new request while the tab is hidden. Off unless they say so. */
export const notifyOptIn = notify;
export function setNotifyOptIn(on: boolean) {
  setNotify(on);
  try {
    if (on) localStorage.setItem(NOTIFY_KEY, "on");
    else localStorage.removeItem(NOTIFY_KEY);
  } catch {
    // The choice still holds for this page.
  }
}
export const notificationsSupported = () => typeof Notification !== "undefined";

/** Asks the browser, from the click on the checkbox. Answers whether notifications will show. */
export async function enableNotifications(): Promise<"on" | "denied" | "unsupported"> {
  if (!notificationsSupported()) return "unsupported";
  let permission = Notification.permission;
  if (permission === "default") permission = await Notification.requestPermission();
  if (permission !== "granted") {
    setNotifyOptIn(false);
    return "denied";
  }
  setNotifyOptIn(true);
  return "on";
}

/** What a notification says. It has the machine's name and the destination, as plain text cut short, and nothing else of what the machine sent. */
export function notificationText(p: EgressPending): {
  title: string;
  body: string;
} {
  return {
    title: "wei: a machine asks for network access",
    body: `${middleTruncate(whoAsked(p), 40)} ${isLookup(p) ? "looks up" : "wants to reach"} ${middleTruncate(targetText(p), 80)}`,
  };
}

const notified = new Set<string>();
/** Shows a notification for a request this window has not told about, when the tab is hidden and the person said yes. */
export function notifyNew(p: EgressPending): boolean {
  if (notified.has(p.id)) return false;
  notified.add(p.id);
  if (!notify() || !notificationsSupported() || Notification.permission !== "granted" || !document.hidden) return false;
  const t = notificationText(p);
  // `tag`: the same question in several tabs is one notification.
  const n = new Notification(t.title, {
    body: t.body,
    tag: `wei-egress-${p.id}`,
    requireInteraction: false,
  });
  n.onclick = () => {
    window.focus();
    setOpen(true);
    n.close();
  };
  return true;
}

// ---- rules ---------------------------------------------------------------------------------------------------------------------------

export const SOURCE_LABEL: Record<EgressRule["source"], string> = {
  spec: "Vagrantfile",
  person: "You",
  daemon: "Daemon",
};

/** `**.npmjs.org`, with where it applies: `only web`. */
export function ruleHost(r: Pick<EgressRule, "host">): string {
  return plain(r.host);
}

/** "tcp 80, 443", "tcp, any port". */
export function rulePorts(r: Pick<EgressRule, "proto" | "ports">): string {
  const proto = r.proto || "tcp";
  return r.ports.length ? `${proto} ${r.ports.join(", ")}` : `${proto}, any port`;
}

/** Why a rule is not in force, in words (the table says it beside the rule). */
export function ruleWhy(r: Pick<EgressRule, "state">): string | undefined {
  switch (r.state) {
    case "capped":
      return "Capped: the daemon's configuration does not let anybody allow this destination (egress.cap), so it has no effect.";
    case "proposed":
      return "Proposed: the Vagrantfile lists it, and the daemon waits for you to adopt it (egress.spec_rules).";
    case "ignored":
      return "Ignored: the daemon does not read the Vagrantfile's allow rules (egress.spec_rules).";
    case "expired":
      return "Expired.";
    case "not_declared":
      return "Not in force: not asked for by the plugin any more. The rule is kept, and is in force again when a manifest asks for this destination.";
    default:
      return undefined;
  }
}

// ---- plugins ----------------------------------------------------------------------------------------------------------------------

/** Who a rule is for: one machine, one plugin, or the whole environment. */
export function ruleFor(r: Pick<EgressRule, "machine" | "plugin">): {
  kind: "machine" | "plugin" | "environment";
  name?: string;
} {
  if (r.plugin) return { kind: "plugin", name: plain(r.plugin) };
  if (r.machine) return { kind: "machine", name: plain(r.machine) };
  return { kind: "environment" };
}

/**
 * Why a rule of the daemon has no Edit or Delete: what made it is what changes it. `created_by` reads `gossip remote origin`, from which the
 * remote's name is taken; anything else gets the general words.
 */
export function daemonRuleTip(r: Pick<EgressRule, "created_by">): string {
  const m = /^\S+ remote (\S+)$/.exec(r.created_by ?? "");
  return m ? `made by the remote ${plain(m[1])}; remove the remote` : "made by the daemon; change what made it";
}

/** What a plugin may ask for, in words: its declared destinations, and the daemon's own rules. */
export function pluginMayAsk(pl: Pick<EgressPlugin, "declared" | "daemon_rules">): string {
  const parts = pl.declared.map(plain);
  if (pl.daemon_rules) parts.push("the daemon's rules");
  return parts.length ? parts.join(", ") : "nothing";
}

/** The state of a plugin's way out, in the words a machine's has. */
export const pluginStateWords = (state: string) => STATE_WORDS[state as EgressMachine["state"]] ?? plain(state);
export const pluginStateTone = (state: string): BadgeTone => STATE_TONE[state as EgressMachine["state"]] ?? "";

/** When a rule ends: a time, or a way of ending. */
export function ruleEnds(r: Pick<EgressRule, "expires_at" | "until_stop" | "during">): { iso?: string; text?: string } {
  if (r.expires_at) return { iso: r.expires_at };
  if (r.until_stop) return { text: "when the machine stops" };
  if (r.during === "provision") return { text: "after provisioning" };
  return {};
}

/** The rules that people made, and the daemon (an answer to a question): what "Forget my rules" removes. The Vagrantfile's stay. */
// What "Forget my rules" removes: not the Vagrantfile's, and not what the daemon made for a feature of its own (a Gossip remote): that goes with the remote.
export const personRules = (rules: readonly EgressRule[]) =>
  rules.filter((r) => r.source !== "spec" && r.source !== "daemon");

// ---- the grammar of a destination (the Vagrantfile's, for the add-rule row and the launch form) ------------------------------------

export interface ParsedDestination {
  host: string;
  proto?: "tcp" | "udp" | "any";
  ports?: number[];
}
export type Parsed = { ok: true; rule: ParsedDestination } | { ok: false; error: string };

/**
 * `[tcp://|udp://|any://]pattern[:port[,port]|:*]`. A pattern is a name, `*.name` (one label under it), `**.name` (any name under
 * it), an address, a CIDR or `*`; `:*` says any port, as no port does. This takes the shape
 * apart and checks what is plainly wrong; the daemon says the rest (a destination that can never be reached, what the cap allows).
 */
export function parseDestination(text: string): Parsed {
  let s = text.trim();
  if (!s)
    return {
      ok: false,
      error: "Write a destination, such as archive.ubuntu.com:443.",
    };
  let proto: ParsedDestination["proto"];
  const scheme = /^(tcp|udp|any):\/\//i.exec(s);
  if (scheme) {
    proto = scheme[1]!.toLowerCase() as ParsedDestination["proto"];
    s = s.slice(scheme[0].length);
  } else if (/^[a-z][a-z0-9+.-]*:\/\//i.test(s))
    return {
      ok: false,
      error: "Start with tcp://, udp:// or any://, or leave it out.",
    };
  if (/\s/.test(s))
    return {
      ok: false,
      error: "A destination has no spaces. Put each on a line of its own.",
    };
  let host = s;
  let portText: string | undefined;
  if (s.startsWith("[")) {
    const close = s.indexOf("]");
    if (close < 0)
      return {
        ok: false,
        error: "An address in brackets must end with a bracket.",
      };
    host = s.slice(1, close);
    const tail = s.slice(close + 1);
    if (tail) {
      if (!tail.startsWith(":"))
        return {
          ok: false,
          error: "After the bracket, give a port as :443 or nothing.",
        };
      portText = tail.slice(1);
    }
  } else {
    const colons = (s.match(/:/g) ?? []).length;
    if (colons === 1) {
      const i = s.indexOf(":");
      host = s.slice(0, i);
      portText = s.slice(i + 1);
    }
  }
  if (!host) return { ok: false, error: "Name the destination before the port." };
  if (host.length > 300) return { ok: false, error: "That destination is too long." };
  if (host !== "*" && host.includes("*") && !/^\*{1,2}\.[^*]+$/.test(host))
    return {
      ok: false,
      error: "A * stands for the whole destination, or for the first label: *.name (one label) or **.name (any depth).",
    };
  let ports: number[] | undefined;
  // `:*` is "any port": the same as no port, which is what the daemon takes for a rule with `ports: []`.
  if (portText !== undefined && portText !== "*") {
    const parts = portText.split(",");
    ports = [];
    for (const part of parts) {
      if (!/^\d{1,5}$/.test(part) || Number(part) < 1 || Number(part) > 65535)
        return {
          ok: false,
          error: "Ports are numbers from 1 to 65535, separated by commas.",
        };
      ports.push(Number(part));
    }
    if (ports.length > 64) return { ok: false, error: "At most 64 ports." };
  }
  return {
    ok: true,
    rule: { host, ...(proto ? { proto } : {}), ...(ports ? { ports } : {}) },
  };
}

export interface ParsedLines {
  rules: ParsedDestination[];
  /** The text line (1 is the first) of each rule, for pointing at it. */
  lines: number[];
  errors: { line: number; reason: string }[];
}

/** The textarea of allowed destinations: one on each line; blank lines and lines that start with # are left out. */
export function parseAllowLines(text: string): ParsedLines {
  const out: ParsedLines = { rules: [], lines: [], errors: [] };
  text.split(/\r?\n/).forEach((raw, i) => {
    const line = raw.trim();
    if (!line || line.startsWith("#")) return;
    const r = parseDestination(line);
    if (r.ok) {
      out.rules.push(r.rule);
      out.lines.push(i + 1);
    } else out.errors.push({ line: i + 1, reason: r.error });
  });
  if (out.rules.length > 200)
    out.errors.push({
      line: out.lines[200] ?? 1,
      reason: "At most 200 destinations.",
    });
  return out;
}

// ---- machines ---------------------------------------------------------------------------------------------------------------------

export function isolationLabel(i: EgressMachine["isolation"], peerNetwork?: EgressMachine["peer_network"]): string {
  if (i === "peers")
    return peerNetwork === "open"
      ? "Isolated, with open peers"
      : peerNetwork === "routed"
        ? "Isolated, with routed peers"
        : "Isolated, with peers";
  return i === "alone" ? "Isolated, alone" : "Not isolated";
}
export function viaLabel(m: Pick<EgressMachine, "via" | "via_default">): string {
  const base = m.via === "proxy" ? "via proxy" : m.via === "transparent" ? "via transparent" : "no way out";
  return m.via_default && m.via !== "none" ? `${base} (default)` : base;
}
export const STATE_WORDS: Record<EgressMachine["state"], string> = {
  ok: "Working",
  off: "No way out, by design",
  stopped: "Machine stopped",
  away: "Starting up",
  down: "Not working",
  unsupported: "Not possible here",
};
export const STATE_TONE: Record<EgressMachine["state"], BadgeTone> = {
  ok: "ok",
  off: "",
  stopped: "",
  away: "info",
  down: "bad",
  unsupported: "bad",
};

// ---- the log ----------------------------------------------------------------------------------------------------------------------

export type LogFilter = "all" | "allowed" | "denied" | "refused";
export const LOG_FILTERS: { id: LogFilter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "allowed", label: "Allowed" },
  { id: "denied", label: "Denied" },
  { id: "refused", label: "Refused" },
];
const KINDS: Record<Exclude<LogFilter, "all">, string[]> = {
  allowed: ["allow"],
  denied: ["deny", "restrict"],
  refused: ["refuse"],
};
export const logMatches = (e: Pick<EgressLogEntry, "kind">, f: LogFilter) => f === "all" || KINDS[f].includes(e.kind);

const KIND_WORDS: Record<string, string> = {
  allow: "Allowed",
  deny: "Denied",
  refuse: "Refused",
  ask: "Asked",
  decide: "Decided",
  restrict: "Restricted",
  mute: "Muted",
  limit: "Limited",
  expire: "Expired",
  attach: "Attached",
  client_cert: "Presented a client certificate",
};
export const logKindWords = (kind: string) => KIND_WORDS[kind] ?? plain(kind);
export const logTone = (kind: string): BadgeTone =>
  kind === "allow"
    ? "ok"
    : kind === "deny" || kind === "refuse" || kind === "restrict"
      ? "bad"
      : kind === "mute" || kind === "limit"
        ? "warn"
        : kind === "ask"
          ? "info"
          : "";

/** The newest first, at most `n`. */
export const recentLog = (entries: readonly EgressLogEntry[], f: LogFilter, n = 50) =>
  entries
    .filter((e) => logMatches(e, f))
    .slice(-n)
    .reverse();

// ---- what the live region says -----------------------------------------------------------------------------------------------------

const [spoken, setSpoken] = createSignal("");
/** The line for the polite live region (a new request, an answer taken). */
export const egressSpoken = spoken;
export function sayEgress(text: string) {
  // Cleared first, so that the same words said twice are heard twice.
  setSpoken("");
  queueMicrotask(() => setSpoken(text));
}

// ---- isolation, as the environments' own answer says it (no request for each environment) -----------------------------------------

/** The machines of the environments that are isolated: what the shield and the chips on the overview are made of. */
export function isolatedMachines(envs: readonly Environment[] | undefined): { env: string; machine: Machine }[] {
  const out: { env: string; machine: Machine }[] = [];
  for (const e of envs ?? [])
    for (const m of e.machines) if (m.isolation && m.isolation !== "none") out.push({ env: e.name, machine: m });
  return out;
}

/** The chip words of a machine that is isolated: how, and how it gets out. Nothing for a machine that is not. */
export function isolationChips(
  m: Pick<Machine, "isolation" | "egress_via" | "peer_network">,
): { label: string; via?: string; tone: "info" | "warn" } | undefined {
  if (!m.isolation || m.isolation === "none") return undefined;
  const via =
    m.egress_via === "proxy" ? "via proxy" : m.egress_via === "transparent" ? "via transparent" : "no way out";
  return {
    label: isolationLabel(m.isolation, m.peer_network),
    via,
    // Open peers can spoof and redirect each other: a person should see it.
    tone: m.isolation === "peers" && m.peer_network === "open" ? "warn" : "info",
  };
}

// ---- a rule's options: HTTPS inspection, the requests it lets through, the headers the host adds -------------------------------------

/** The text of a list in one box: commas or blanks between the entries; empty entries are left out. */
export function splitList(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

/** `GET, HEAD` and `/v2/`: what the rule lets through, in words. Empty for a rule that lets everything of the connection through. */
export function ruleRequests(r: Pick<EgressRule, "methods" | "path_prefixes">): string {
  const m = (r.methods ?? []).join(", ");
  const p = (r.path_prefixes ?? []).map(plain).join(", ");
  return [m, p ? `paths ${p}` : ""].filter(Boolean).join(" ");
}

export interface RuleOptions {
  action: "allow" | "deny";
  inspect: boolean;
  methods: string[];
  paths: string[];
}

/** What is plainly wrong with the options of a rule, before it is sent (the daemon says the rest): the field and why. */
export function checkRuleOptions(
  o: RuleOptions,
): { field: "inspect" | "methods" | "paths"; reason: string } | undefined {
  if (o.inspect && o.action === "deny")
    return {
      field: "inspect",
      reason: "A deny rule refuses the connection: there is nothing to look inside.",
    };
  if (o.action === "deny" && (o.methods.length > 0 || o.paths.length > 0))
    return {
      field: "methods",
      reason: "Methods and paths narrow what an allow rule lets through; a deny rule has none.",
    };
  if (o.methods.length > 16) return { field: "methods", reason: "At most 16 methods." };
  for (const m of o.methods)
    if (!/^[A-Z]{1,20}$/.test(m))
      return {
        field: "methods",
        reason: "A method is a word in capitals, such as GET or HEAD. Separate them with commas.",
      };
  if (o.paths.length > 32) return { field: "paths", reason: "At most 32 paths." };
  for (const p of o.paths) {
    if (!p.startsWith("/"))
      return {
        field: "paths",
        reason: `A path starts with a slash: ${middleTruncate(p, 40)}.`,
      };
    if (p.length > 512) return { field: "paths", reason: "A path is at most 512 characters." };
  }
  return undefined;
}

const FORBIDDEN_HEADERS = new Set([
  "host",
  "content-length",
  "transfer-encoding",
  "connection",
  "upgrade",
  "expect",
  "te",
  "trailer",
  "keep-alive",
  "content-encoding",
]);

/** What is wrong with the name of a header the host would add (the daemon's own rule, said before the request). */
export function checkHeaderName(h: string): string | undefined {
  if (!h || h.length > 100) return "A header name has 1 to 100 characters.";
  if (!/^[A-Za-z0-9-]+$/.test(h)) return "A header name has letters, digits and hyphens only.";
  const l = h.toLowerCase();
  if (FORBIDDEN_HEADERS.has(l) || l.startsWith("proxy-"))
    return `The host does not add ${h}: it frames the request or says where it goes.`;
  return undefined;
}

/** What is wrong with the value of a header. The value is never in the answer. */
export function checkHeaderValue(v: string): string | undefined {
  if (v.length > 4096) return "A value has at most 4096 characters.";
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u0008\u000a-\u001f\u007f]/.test(v)) return "A value has no line break or other control character.";
  return undefined;
}

/** One header of a rule in the form: what it is called, whether the daemon holds a value, and what the person did with it. */
export interface CredentialDraft {
  header: string;
  /** The rule has a value for it already. */
  existing: boolean;
  /** The person typed a value (replaces the stored one, or sets a new header's). Never kept anywhere but the box it was typed in. */
  value: string;
  /** The person asked for it to go. */
  clear: boolean;
}

/**
 * The `credentials` of a request for what the person did: undefined to leave the rule's headers as they are, `[]` to remove them all,
 * otherwise the list that stays (a header with no `value` keeps what the daemon holds). A header the person added needs a value.
 */
export function credentialsRequest(drafts: readonly CredentialDraft[]): EgressRuleRequest["credentials"] | undefined {
  const changed = drafts.some((d) => d.clear || d.value !== "" || !d.existing);
  if (!changed) return undefined;
  return drafts
    .filter((d) => !d.clear)
    .map((d) => (d.value !== "" ? { header: d.header.trim(), value: d.value } : { header: d.header.trim() }));
}

/** What is wrong with the headers of the form, before the request: the draft's index and why. */
export function checkCredentialDrafts(
  drafts: readonly CredentialDraft[],
): { index: number; field: "header" | "value"; reason: string } | undefined {
  const seen = new Set<string>();
  for (const [i, d] of drafts.entries()) {
    if (d.clear) continue;
    const bad = checkHeaderName(d.header.trim());
    if (bad) return { index: i, field: "header", reason: bad };
    const l = d.header.trim().toLowerCase();
    if (seen.has(l))
      return {
        index: i,
        field: "header",
        reason: "This header is listed twice.",
      };
    seen.add(l);
    if (!d.existing && d.value === "")
      return {
        index: i,
        field: "value",
        reason: "Type the value the host should add.",
      };
    const v = checkHeaderValue(d.value);
    if (v) return { index: i, field: "value", reason: v };
  }
  if (drafts.filter((d) => !d.clear).length > 8) return { index: 8, field: "header", reason: "At most 8 headers." };
  return undefined;
}

/** The request that leaves a rule as it is (a `PATCH` replaces the rule: send what it has), with `over` changed. */
export function ruleRequest(r: EgressRule, over: Partial<EgressRuleRequest> = {}): EgressRuleRequest {
  return {
    action: r.action,
    host: r.host,
    ...(r.proto ? { proto: r.proto as EgressRuleRequest["proto"] } : {}),
    ...(r.ports?.length ? { ports: r.ports } : {}),
    ...(r.protocol ? { protocol: r.protocol as EgressRuleRequest["protocol"] } : {}),
    ...(r.ech ? { ech: r.ech as EgressRuleRequest["ech"] } : {}),
    ...(r.methods?.length ? { methods: r.methods } : {}),
    ...(r.path_prefixes?.length ? { path_prefixes: r.path_prefixes } : {}),
    ...(r.inspect ? { inspect: true } : {}),
    ...(r.during ? { during: r.during as EgressRuleRequest["during"] } : {}),
    ...(r.until_stop ? { until_stop: true } : {}),
    ...(r.machine ? { machine: r.machine } : {}),
    ...(r.client_cert ? { client_cert: r.client_cert } : {}),
    ...over,
  };
}

/** "Authorization (set)": the headers a rule adds, without values (there are none to show). */
export const credentialNames = (r: Pick<EgressRule, "credentials">) =>
  (r.credentials ?? []).map((c) => plain(c.header));

// ---- the environment's CA ---------------------------------------------------------------------------------------------------------

/** A SHA-256 as people compare it: pairs of hex digits, in groups. */
export function groupFingerprint(hex: string | undefined): string {
  const h = (hex ?? "").replace(/[^0-9a-fA-F]/g, "").toUpperCase();
  return (h.match(/.{1,2}/g) ?? []).join(":");
}
export const shortFingerprint = (hex: string | undefined) => groupFingerprint(hex).split(":").slice(0, 8).join(":");

/** What the daemon says of a machine's trust in the CA, in words. */
export function inspectionWords(i: EgressMachine["inspection"]): { text: string; tone: BadgeTone } | undefined {
  switch (i?.state) {
    case "ok":
      return {
        text: "HTTPS inspection: the machine trusts the CA",
        tone: "ok",
      };
    case "pending":
      return {
        text: "HTTPS inspection: the CA is being installed",
        tone: "info",
      };
    case "down":
      return { text: "HTTPS inspection: not working", tone: "bad" };
    case "unsupported":
      return { text: "HTTPS inspection: not possible here", tone: "bad" };
    default:
      return undefined;
  }
}

/** What the daemon says of a machine's trust in the environment CA (the root of the environment's own names), in words. */
export function environmentTrustWords(
  i: EgressMachine["environment_trust"],
): { text: string; tone: BadgeTone } | undefined {
  switch (i?.state) {
    case "ok":
      return { text: "Environment CA: the machine trusts it", tone: "ok" };
    case "pending":
      return { text: "Environment CA: being installed", tone: "info" };
    case "down":
      return { text: "Environment CA: not installed", tone: "bad" };
    case "unsupported":
      return { text: "Environment CA: not possible here", tone: "bad" };
    default:
      return undefined;
  }
}

/**
 * How the machine gets the names of its environment: its agent's resolver (a DNS server on the machine's own loopback). `ok` is the usual case and is
 * said in a few words; `away` is the daemon not being attached to the resolver's control session (the names outside the zone get SERVFAIL until it is).
 */
export function resolverWords(r: EgressMachine["resolver"]): { text: string; tone: BadgeTone } | undefined {
  switch (r?.state) {
    case "ok":
      return { text: "Names: the agent's resolver", tone: "ok" };
    case "fallback":
      return { text: "Names: in the hosts file", tone: "warn" };
    case "pending":
      return { text: "Names: being set up", tone: "info" };
    case "away":
      return { text: "Names: the host is not attached", tone: "warn" };
    case "down":
      return { text: "Names: the resolver is not working", tone: "bad" };
    case "unsupported":
      return { text: "Names: no resolver in this machine", tone: "warn" };
    default:
      return undefined;
  }
}

/**
 * What a person is told when something in the machine keeps changing the files that point its names at the agent (a DHCP client, a network manager,
 * cloud-init): the agent writes them again each time. Empty when nothing did.
 */
export function displacedWords(r: EgressMachine["resolver"]): string | undefined {
  const n = r?.counters?.displaced ?? 0;
  if (n <= 0) return undefined;
  return `Something in this machine changed the files that point its names at the agent ${n === 1 ? "once" : `${n} times`}; the agent wrote them again.`;
}

/** The file a person downloads: the CA certificate (public), named for the environment. */
export const caFileName = (env: string) => `wei-egress-ca-${env.replace(/[^A-Za-z0-9._-]/g, "_")}.pem`;

/** The file a person downloads for one of the two roots (public), named for the environment: `wei-environment-ca-shop.pem`. */
export const certCaFileName = (env: string, kind: string) =>
  `wei-${kind === "environment" ? "environment" : "egress"}-ca-${env.replace(/[^A-Za-z0-9._-]/g, "_")}.pem`;

/** Is `ca` something to show: the environment has made one. */
/** A byte rate in words: `512 KiB a second`, `4 MiB a second`. */
export function rateWords(bps: number): string {
  const unit = (n: number, u: string) => `${Number.isInteger(n) ? n : Math.round(n * 10) / 10} ${u} a second`;
  if (bps >= 1024 * 1024) return unit(bps / (1024 * 1024), "MiB");
  if (bps >= 1024) return unit(bps / 1024, "KiB");
  return `${bps} bytes a second`;
}

/** What `egress.dns.gate` means, for a person. Absent is the default, `strict`. */
export function dnsGateWords(gate: "strict" | "connect" | undefined): string {
  return gate === "connect"
    ? "A lookup of a name that no rule decides is answered, and the question comes with the connection (egress.dns.gate: connect)."
    : "A lookup of a name that no rule decides asks you, like a connection (egress.dns.gate: strict).";
}

export const hasCA = (ca: EgressCA | undefined): ca is EgressCA => !!ca && ca.present;

/** A rule's destination in the grammar the add-rule row reads (`udp://name:53`), so that editing a rule starts from what it says. */
export function ruleDestination(r: Pick<EgressRule, "host" | "proto" | "ports">): string {
  const scheme = r.proto === "udp" || r.proto === "any" ? `${r.proto}://` : "";
  const host = r.host.includes(":") && !r.host.startsWith("[") ? `[${r.host}]` : r.host;
  return `${scheme}${host}${r.ports?.length ? `:${r.ports.join(",")}` : ""}`;
}
