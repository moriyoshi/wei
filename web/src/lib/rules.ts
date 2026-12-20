import type { Environment, Machine, Operation } from "../api/types";

export type ActionId =
  | "up"
  | "halt"
  | "reload"
  | "suspend"
  | "resume"
  | "destroy"
  | "provision"
  | "package"
  | "snapshot"
  | "terminal"
  | "ssh";

export const ACTION_IDS: ActionId[] = [
  "up",
  "halt",
  "reload",
  "suspend",
  "resume",
  "destroy",
  "provision",
  "package",
  "snapshot",
  "terminal",
  "ssh",
];

export interface Availability {
  enabled: boolean;
  /** Why it is off. Always set when `enabled` is false. */
  reason?: string;
}

export interface RuleContext {
  incusReady: boolean;
  incusError?: string;
  runningOps: readonly Operation[];
}

const ok: Availability = { enabled: true };
const no = (reason: string): Availability => ({ enabled: false, reason });

/** Why nothing can be done to this machine right now, if that is so. */
export function blockReason(m: Machine, ctx: RuleContext): string | undefined {
  if (!ctx.incusReady) return ctx.incusError ? `Incus isn't ready: ${ctx.incusError}` : "Incus isn't ready yet.";
  if (!m.operation) return undefined;
  const busyOp = ctx.runningOps.find((o) => o.id === m.operation);
  return busyOp ? `Busy: ${label(busyOp.action)} is running.` : "Busy: another operation is running.";
}

/**
 * The terminal runs a shell through the guest agent, so a machine that is up but whose agent hasn't
 * reported yet can't open one. Busy machines can still be looked at.
 */
export function terminalAvailability(m: Machine): Availability {
  if (m.state === "not_created") return no("It doesn't exist yet.");
  if (m.state !== "running") return no("It isn't running.");
  if (!m.agent) return no("Its guest agent isn't ready yet.");
  return ok;
}

/**
 * Whether a Windows machine's console password can be reset (`POST .../:reset-sign-in`): the daemon refuses it unless the
 * machine is running and has no operation, and it needs the guest agent to set the password. Says why not, in the words of
 * the other rules.
 */
export function resetSignInAvailability(m: Machine, ctx: RuleContext): Availability {
  if (m.state === "not_created") return no("It doesn't exist yet.");
  const why = blockReason(m, ctx);
  if (why) return no(why);
  if (m.state !== "running") return no("It isn't running.");
  return ok;
}

/** Which actions make sense for one machine right now, and why not otherwise. */
export function machineActions(m: Machine, ctx: RuleContext): Record<ActionId, Availability> {
  const why = blockReason(m, ctx);
  const blocked: Availability | undefined = why ? no(why) : undefined;

  const when = (states: Machine["state"][], reason: string, extra?: Availability): Availability => {
    if (blocked) return blocked;
    if (!states.includes(m.state)) return no(reason);
    return extra ?? ok;
  };
  const inSpec = (a: Availability) => (m.orphaned && a.enabled ? no("It's no longer in the spec.") : a);
  const created = m.state !== "not_created";

  return {
    up: inSpec(
      when(
        ["not_created", "poweroff", "saved", "error"],
        m.state === "running" ? "Already running." : "Can't start from here.",
      ),
    ),
    halt: when(["running", "saved"], created ? "It isn't running." : "It doesn't exist yet."),
    reload: inSpec(
      when(["running", "poweroff"], created ? "It needs to be running or stopped." : "It doesn't exist yet."),
    ),
    suspend: when(["running"], created ? "It isn't running." : "It doesn't exist yet."),
    resume: when(["saved"], "It isn't suspended."),
    destroy: when(["running", "poweroff", "saved", "error"], "There's nothing to destroy."),
    provision: inSpec(when(["running"], created ? "It isn't running." : "It doesn't exist yet.")),
    package: when(["running", "poweroff"], created ? "Resume or halt it first." : "It doesn't exist yet."),
    snapshot: when(["running", "poweroff"], created ? "Resume or halt it first." : "It doesn't exist yet."),
    terminal: terminalAvailability(m),
    ssh: m.state === "running" ? ok : no(created ? "It isn't running." : "It doesn't exist yet."),
  };
}

export function label(action: Operation["action"]): string {
  if (action === "desktop_install_deps") return "installing the desktop's packages";
  if (action === "app_restart") return "restarting the application";
  return action.replaceAll("_", " ");
}

export interface EnvironmentAction {
  availability: Availability;
  /** The machines the action would touch, so the UI can name them. */
  machines: string[];
  /** Machines that could do this but are left out on purpose (see `autostart`). */
  excluded: string[];
}

/**
 * An environment-wide action applies to every machine it can. Without
 * `explicit`, `up` leaves out machines that don't start with the environment.
 */
export function environmentActions(
  env: Environment,
  ctx: RuleContext,
  o: { explicit?: boolean } = {},
): Record<ActionId, EnvironmentAction> {
  const per = env.machines.map((m) => ({ m, rules: machineActions(m, ctx) }));
  const out = {} as Record<ActionId, EnvironmentAction>;
  for (const id of ACTION_IDS) {
    const able = per.filter((p) => p.rules[id].enabled);
    const left = id === "up" && !o.explicit ? able.filter((p) => !p.m.autostart) : [];
    const eligible = able.filter((p) => !left.includes(p)).map((p) => p.m.name);
    let availability: Availability = ok;
    if (eligible.length === 0) {
      const reasons = per.map((p) => p.rules[id].reason).filter((r): r is string => !!r);
      availability =
        left.length > 0
          ? no("Nothing here starts with the environment. Bring those up one at a time.")
          : no(reasons.length === 0 ? "There are no machines." : mostCommon(reasons));
    }
    out[id] = {
      availability,
      machines: eligible,
      excluded: left.map((p) => p.m.name),
    };
  }
  return out;
}

const IDLE: RuleContext = { incusReady: true, runningOps: [] };

export interface Layout {
  /** The most useful next step, shown as the filled button. */
  primary?: "up" | "resume";
  /** Buttons to show, primary first. Everything else lives in the More menu. */
  buttons: ("up" | "resume" | "halt" | "reload" | "provision")[];
}

/**
 * Which buttons to show, judged by state alone (busy and not-ready only turn
 * them off, they don't change which ones make sense).
 */
export function layoutFor(env: Environment, o: { explicit?: boolean } = {}): Layout {
  const calm = {
    ...env,
    machines: env.machines.map((m) => ({ ...m, operation: undefined })),
  };
  const a = environmentActions(calm, IDLE, o);
  const can = (id: ActionId) => a[id].availability.enabled;
  // `up` also works on a suspended machine, but Resume is the better word for it.
  const needsUp = calm.machines.some((m) => m.state !== "saved" && a.up.machines.includes(m.name));
  const primary: Layout["primary"] = needsUp ? "up" : can("resume") ? "resume" : undefined;
  const buttons: Layout["buttons"] = [];
  if (primary) buttons.push(primary);
  if (can("halt")) buttons.push("halt");
  if (can("reload")) buttons.push("reload");
  if (can("provision")) buttons.push("provision");
  return primary ? { primary, buttons } : { buttons };
}

function mostCommon(xs: string[]): string {
  const n = new Map<string, number>();
  for (const x of xs) n.set(x, (n.get(x) ?? 0) + 1);
  return [...n.entries()].sort((a, b) => b[1] - a[1])[0]![0];
}

/** Group disabled actions by reason, for one line under the header. */
export function explainDisabled(
  actions: Record<ActionId, Availability>,
  names: Partial<Record<ActionId, string>>,
  only: ActionId[],
): { labels: string[]; reason: string }[] {
  const groups = new Map<string, string[]>();
  for (const id of only) {
    const a = actions[id];
    if (a.enabled || !a.reason) continue;
    groups.set(a.reason, [...(groups.get(a.reason) ?? []), names[id] ?? id]);
  }
  return [...groups.entries()].map(([reason, labels]) => ({ labels, reason }));
}
