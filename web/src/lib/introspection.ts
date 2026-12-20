import type {
  BadgeTone,
  IntrospectionGrant,
  IntrospectionGrantEntry,
  IntrospectionGroup,
  IntrospectionLogEntry,
  IntrospectionMachine,
  IntrospectionOverview,
  IntrospectionProposal,
  IntrospectionScope,
} from "../api/types";
import { plain } from "./egress";
import { count } from "./words";

// What the introspection pages show and send, as plain functions, so that each can be tested without a page. The grants, the proposals and
// the log are the daemon's; the names in them come from a Vagrantfile (a machine's own file, so a guest may have written it), and go
// through `plain` where they are shown.

// ---- the words that must be used (design doc, "Wording the web UI must use") -------------------------------------------------------

/** Anywhere the scope `environment` is chosen or shown. */
export const ENVIRONMENT_WARNING =
  "Every machine of this environment: its AI agent can read what they show and log: screens, terminals' text, logs. Private data and secrets may be among it.";
/** The scope `machines`: the same reach, over the machines that are named. */
export const MACHINES_WARNING =
  "The machines named here: its AI agent can read what they show and log: screens, terminals' text, logs. Private data and secrets may be among it.";
/** For the tools that act (there is no scope to choose: the machine itself). */
export const TERMINAL_WORDS = "It can type into a terminal of this machine, as the machine's user.";
export const SCREEN_CONTROL_WORDS = "It can click and type in this machine's desktop, as the machine's user.";

export const SCOPE_LABEL: Record<IntrospectionScope, string> = {
  self: "This machine only",
  machines: "Named machines of this environment",
  environment: "Every machine of this environment",
};

const RANK: Record<IntrospectionScope, number> = {
  self: 0,
  machines: 1,
  environment: 2,
};
export const scopeRank = (s: IntrospectionScope) => RANK[s];

/** The warning that goes with a scope, or nothing for `self`. */
export function scopeWarning(scope: IntrospectionScope): string | undefined {
  return scope === "environment" ? ENVIRONMENT_WARNING : scope === "machines" ? MACHINES_WARNING : undefined;
}

/** The scope of a grant or a proposal in words: "this machine only", "every machine of this environment", "machines db and cache". */
export function scopeWords(g: { scope: IntrospectionScope; machines?: readonly string[] }): string {
  if (g.scope === "environment") return "every machine of this environment";
  if (g.scope === "machines") {
    const m = (g.machines ?? []).map(plain);
    return m.length ? `machines ${m.join(", ")}` : "named machines";
  }
  return "this machine only";
}

// ---- the table of what can be granted -------------------------------------------------------------------------------------------------

export interface Choice {
  /** The tool's name, or the group's. */
  value: string;
  label: string;
  group: IntrospectionGroup;
  isGroup: boolean;
  /** The widest scope the table allows it, narrowed by the daemon's `max_scope`. */
  maxScope: IntrospectionScope;
  /** Why the daemon's `allow_tools` does not have it: it can't be granted here. */
  capped?: string;
}

const inAllow = (allow: readonly string[] | undefined, names: string[]) =>
  !allow?.length || names.some((n) => allow.includes(n));

/** The groups, then their tools: everything the table says can be granted, and nothing else. A name on the never list is not in it. */
export function choicesOf(
  ov: Pick<IntrospectionOverview, "groups" | "allow_tools" | "max_scope"> | undefined,
): Choice[] {
  const out: Choice[] = [];
  const cap = ov?.max_scope;
  const narrow = (s: IntrospectionScope): IntrospectionScope => (cap && RANK[cap] < RANK[s] ? cap : s);
  const why = "The daemon's introspection.allow_tools does not list it.";
  for (const g of ov?.groups ?? []) {
    out.push({
      value: g.name,
      label: `${g.name} (all ${g.tools.length} tools)`,
      group: g,
      isGroup: true,
      maxScope: narrow(g.max_scope),
      ...(inAllow(ov?.allow_tools, [g.name, ...g.tools]) ? {} : { capped: why }),
    });
  }
  for (const g of ov?.groups ?? [])
    for (const t of g.tools)
      out.push({
        value: t,
        label: `${t} (${g.name})`,
        group: g,
        isGroup: false,
        maxScope: narrow(g.max_scope),
        ...(inAllow(ov?.allow_tools, [g.name, t]) ? {} : { capped: why }),
      });
  return out;
}

/** The scopes a choice may be granted at, the narrowest first. An acting group has one: the machine itself. */
export function scopesOf(c: Pick<Choice, "maxScope"> | undefined): IntrospectionScope[] {
  const all: IntrospectionScope[] = ["self", "machines", "environment"];
  return all.filter((s) => !c || RANK[s] <= RANK[c.maxScope]);
}

/** What acting costs, in the words the design says, for a group that acts. */
export function actingWords(g: Pick<IntrospectionGroup, "name" | "acting">): string | undefined {
  if (!g.acting) return undefined;
  return g.name === "terminal" ? TERMINAL_WORDS : SCREEN_CONTROL_WORDS;
}

/** The group that holds a tool or is the group, among the table's. */
export function groupOf(
  name: string,
  groups: readonly IntrospectionGroup[] | undefined,
): IntrospectionGroup | undefined {
  return (groups ?? []).find((g) => g.name === name || g.tools.includes(name));
}

export interface GrantForm {
  tool: string;
  scope: IntrospectionScope;
  /** The machines of `scope: machines`. */
  machines: string[];
}

/** What the form asks for, or why it can't be asked yet. */
export function checkGrant(f: GrantForm, c: Choice | undefined): string | undefined {
  if (!c) return "Choose a tool or a group.";
  if (c.capped) return c.capped;
  if (!scopesOf(c).includes(f.scope)) return "That is wider than this tool can be granted.";
  if (f.scope === "machines" && !f.machines.length) return "Choose at least one machine.";
  return undefined;
}

export function grantRequest(f: GrantForm): IntrospectionGrant {
  return {
    tool: f.tool,
    scope: f.scope,
    ...(f.scope === "machines" ? { machines: [...f.machines].sort() } : {}),
  };
}

/** A grant's name: a tool, or a group with how many tools it stands for. */
export function grantName(
  g: Pick<IntrospectionGrantEntry, "tool" | "tools">,
  groups?: readonly IntrospectionGroup[],
): string {
  const grp = (groups ?? []).find((x) => x.name === g.tool);
  const n = g.tools?.length ?? grp?.tools.length ?? 0;
  return grp || n > 1 ? `${plain(g.tool)} (group, ${n} tools)` : plain(g.tool);
}

// ---- the endpoint ---------------------------------------------------------------------------------------------------------------------

export const ENDPOINT_WORDS: Record<string, { label: string; tone: BadgeTone; what: string }> = {
  off: {
    label: "Off",
    tone: "",
    what: "Nothing turned the endpoint on for this machine.",
  },
  waiting: {
    label: "Waiting",
    tone: "info",
    what: "The machine is not running yet, or has not finished its setup. The daemon connects when it can.",
  },
  connected: {
    label: "Connected",
    tone: "ok",
    what: "The endpoint is up. If the AI agent sees no tool, nothing is granted.",
  },
  unsupported: {
    label: "Not supported",
    tone: "warn",
    what: "The guest agent in this machine can't serve it.",
  },
  error: {
    label: "Error",
    tone: "bad",
    what: "The endpoint could not be set up.",
  },
  disabled: {
    label: "Turned off in the daemon",
    tone: "warn",
    what: "The daemon's introspection.enabled is false.",
  },
};

export const endpointWords = (state: string | undefined) =>
  ENDPOINT_WORDS[state ?? "off"] ?? {
    label: plain(state),
    tone: "" as const,
    what: "",
  };

/** Whose word the endpoint's setting is. */
export function endpointOrigin(e: { origin: string } | undefined): string {
  return e?.origin === "person"
    ? "Set by a person"
    : e?.origin === "vagrantfile"
      ? "From the Vagrantfile"
      : "Not set by anyone";
}

// ---- proposals --------------------------------------------------------------------------------------------------------------------------

export const PROPOSAL_WORDS: Record<IntrospectionProposal["state"], { label: string; tone: BadgeTone }> = {
  pending: { label: "Waits for you", tone: "warn" },
  adopted: { label: "Granted", tone: "ok" },
  declined: { label: "Declined", tone: "" },
  ignored: { label: "Ignored", tone: "" },
  invalid: { label: "Can't be granted", tone: "bad" },
  capped: { label: "Held back by the daemon", tone: "warn" },
};

export const pendingProposals = (m: Pick<IntrospectionMachine, "proposals"> | undefined) =>
  (m?.proposals ?? []).filter((p) => p.state === "pending");

/** The machines that have proposals that wait, from the overview's lines. */
export function machinesWithProposals(
  ov: IntrospectionOverview | undefined,
): { env: string; machine: string; n: number }[] {
  if (!ov?.enabled) return [];
  return ov.machines
    .filter((m) => m.proposals > 0)
    .map((m) => ({ env: m.environment, machine: m.machine, n: m.proposals }))
    .sort((a, b) => `${a.env}/${a.machine}`.localeCompare(`${b.env}/${b.machine}`));
}

/** "observe, at this machine only". */
export function proposalText(p: Pick<IntrospectionProposal, "tool" | "scope" | "machines">): string {
  return `${plain(p.tool)}, ${scopeWords(p)}`;
}

/** The line a screen reader hears when proposals arrive for a machine. */
export function proposalAnnouncement(machine: string, n: number, waiting: number): string {
  return `Introspection request: the Vagrantfile of ${plain(machine)} asks for ${count(n, "tool")}. ${waiting} waiting.`;
}

// ---- the log ----------------------------------------------------------------------------------------------------------------------------

export const RESULT_TONE: Record<string, "ok" | "warn" | "bad" | ""> = {
  ok: "ok",
  refused: "bad",
  invalid: "warn",
  error: "bad",
  timeout: "warn",
  limited: "warn",
  too_large: "warn",
  cancelled: "",
};

/** What the call was, in a few words: the tool, or the method when no tool was named. */
export function callWords(e: Pick<IntrospectionLogEntry, "method" | "tool">): string {
  return e.tool ? plain(e.tool) : plain(e.method);
}

/** The newest first, at most `n`. */
export const recentCalls = (entries: readonly IntrospectionLogEntry[], n = 20) => entries.slice(-n).reverse();
