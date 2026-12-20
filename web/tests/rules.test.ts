import { describe, expect, it } from "vitest";
import {
  environmentActions,
  explainDisabled,
  layoutFor,
  machineActions,
  resetSignInAvailability,
  type RuleContext,
} from "../src/lib/rules";
import type { Environment, Machine, Operation } from "../src/api/types";

const ctx: RuleContext = { incusReady: true, runningOps: [] };
const m = (o: Partial<Machine> = {}): Machine => ({
  name: "web",
  state: "running",
  type: "container",
  box: "b",
  autostart: true,
  orphaned: false,
  spec_pending: false,
  agent: { version: "1", current: true },
  ...o,
});

describe("terminal availability", () => {
  it("needs a running machine whose guest agent has reported", () => {
    expect(machineActions(m(), ctx).terminal.enabled).toBe(true);
    expect(machineActions(m({ agent: undefined }), ctx).terminal).toEqual({
      enabled: false,
      reason: "Its guest agent isn't ready yet.",
    });
    expect(machineActions(m({ state: "poweroff" }), ctx).terminal).toEqual({
      enabled: false,
      reason: "It isn't running.",
    });
    expect(machineActions(m({ state: "not_created", agent: undefined }), ctx).terminal).toEqual({
      enabled: false,
      reason: "It doesn't exist yet.",
    });
  });
});

describe("resetSignInAvailability", () => {
  it("is on for a running machine with no operation", () => {
    expect(resetSignInAvailability(m(), ctx)).toEqual({ enabled: true });
  });
  it("says why not: not created, not running, busy, or Incus not ready", () => {
    expect(resetSignInAvailability(m({ state: "not_created" }), ctx).reason).toBe("It doesn't exist yet.");
    expect(resetSignInAvailability(m({ state: "poweroff" }), ctx)).toEqual({
      enabled: false,
      reason: "It isn't running.",
    });
    expect(resetSignInAvailability(m({ operation: "op1" }), ctx).reason).toBe("Busy: another operation is running.");
    expect(resetSignInAvailability(m(), { ...ctx, incusReady: false }).reason).toBe("Incus isn't ready yet.");
  });
});

describe("machineActions", () => {
  it("allows halt, reload, suspend, provision, snapshot and terminal on a running machine", () => {
    const a = machineActions(m(), ctx);
    for (const id of ["halt", "reload", "suspend", "provision", "snapshot", "terminal", "ssh", "destroy"] as const)
      expect(a[id].enabled, id).toBe(true);
    expect(a.up.enabled).toBe(false);
    expect(a.up.reason).toBe("Already running.");
    expect(a.resume.reason).toBe("It isn't suspended.");
    expect(a.package.reason).toBe("Halt it first.");
  });

  it("only allows up on a machine that doesn't exist yet", () => {
    const a = machineActions(m({ state: "not_created" }), ctx);
    expect(a.up.enabled).toBe(true);
    for (const id of ["halt", "reload", "suspend", "resume", "destroy", "provision", "snapshot", "terminal"] as const) {
      expect(a[id].enabled, id).toBe(false);
      expect(a[id].reason, id).toBeTruthy();
    }
  });

  it("allows resume and up on a suspended machine", () => {
    const a = machineActions(m({ state: "saved" }), ctx);
    expect(a.resume.enabled).toBe(true);
    expect(a.up.enabled).toBe(true);
    expect(a.suspend.enabled).toBe(false);
  });

  it("allows packaging only when stopped", () => {
    expect(machineActions(m({ state: "poweroff" }), ctx).package.enabled).toBe(true);
  });

  it("lets an errored machine be destroyed or started again", () => {
    const a = machineActions(m({ state: "error" }), ctx);
    expect(a.destroy.enabled).toBe(true);
    expect(a.up.enabled).toBe(true);
  });

  it("turns everything off while busy, and names the operation", () => {
    const op: Operation = { id: "op1", action: "provision", status: "running", created_at: "x" };
    const a = machineActions(m({ operation: "op1" }), { ...ctx, runningOps: [op] });
    expect(a.halt).toEqual({ enabled: false, reason: "Busy: provision is running." });
    // Looking at a machine (terminal, SSH details) stays possible while it is busy.
    const { terminal, ssh, ...changing } = a;
    expect(terminal.enabled && ssh.enabled).toBe(true);
    expect(Object.values(changing).every((x) => !x.enabled)).toBe(true);
  });

  it("turns actions off while Incus isn't ready", () => {
    const a = machineActions(m(), { incusReady: false, incusError: "starting", runningOps: [] });
    expect(a.halt.reason).toBe("Incus isn't ready: starting");
  });

  it("keeps destroy for orphaned machines but not up, reload or provision", () => {
    const a = machineActions(m({ orphaned: true, state: "poweroff" }), ctx);
    expect(a.destroy.enabled).toBe(true);
    expect(a.up.reason).toBe("It's no longer in the spec.");
    expect(machineActions(m({ orphaned: true }), ctx).provision.enabled).toBe(false);
  });
});

describe("environmentActions", () => {
  const env = (machines: Machine[]): Environment => ({
    name: "e",
    project_path: "/p",
    spec_updated_at: "x",
    host_steps: false,
    machines,
  });

  it("lists the machines each action would touch", () => {
    const e = env([
      m({ name: "a" }),
      m({ name: "b", state: "poweroff" }),
      m({ name: "c", state: "not_created" }),
      m({ name: "d", operation: "x" }),
    ]);
    const a = environmentActions(e, ctx);
    expect(a.halt.machines).toEqual(["a"]);
    expect(a.up.machines).toEqual(["b", "c"]);
    expect(a.destroy.machines).toEqual(["a", "b"]);
  });

  it("explains the most common reason when nothing qualifies", () => {
    const a = environmentActions(env([m({ state: "poweroff" }), m({ name: "b", state: "poweroff" })]), ctx);
    expect(a.halt.availability).toEqual({ enabled: false, reason: "It isn't running." });
  });

  it("groups disabled actions by reason", () => {
    const a = machineActions(m({ state: "poweroff" }), ctx);
    const g = explainDisabled(a, { halt: "Halt", suspend: "Suspend", resume: "Resume" }, ["halt", "suspend", "resume"]);
    expect(g).toEqual([
      { labels: ["Halt", "Suspend"], reason: "It isn't running." },
      { labels: ["Resume"], reason: "It isn't suspended." },
    ]);
  });
});

describe("layoutFor", () => {
  const env = (...ms: Machine[]): Environment => ({
    name: "e",
    project_path: "/p",
    spec_updated_at: "x",
    host_steps: false,
    machines: ms,
  });
  it("has no primary button on a running machine", () => {
    expect(layoutFor(env(m()), { explicit: true })).toEqual({ buttons: ["halt", "reload", "provision"] });
  });
  it("offers Up first for stopped, not created and failed machines", () => {
    for (const state of ["poweroff", "not_created", "error"] as const) {
      expect(layoutFor(env(m({ state })), { explicit: true }).primary).toBe("up");
    }
  });
  it("offers Resume first for a suspended machine, and not Up", () => {
    const l = layoutFor(env(m({ state: "saved" })), { explicit: true });
    expect(l.primary).toBe("resume");
    expect(l.buttons).toEqual(["resume", "halt"]);
  });
  it("keeps the same buttons while busy, so they can be shown off", () => {
    expect(layoutFor(env(m({ operation: "x" })), { explicit: true }).buttons).toEqual(["halt", "reload", "provision"]);
  });
  it("picks Up for an environment when any machine needs starting", () => {
    expect(layoutFor(env(m(), m({ name: "db", state: "poweroff" }))).primary).toBe("up");
  });
});

describe("autostart", () => {
  const env = (...ms: Machine[]): Environment => ({
    name: "e",
    project_path: "/p",
    spec_updated_at: "x",
    host_steps: false,
    machines: ms,
  });
  it("leaves machines that don't autostart out of an environment-wide up, and says so", () => {
    const e = env(m({ name: "a", state: "poweroff" }), m({ name: "b", state: "poweroff", autostart: false }));
    const up = environmentActions(e, ctx).up;
    expect(up.machines).toEqual(["a"]);
    expect(up.excluded).toEqual(["b"]);
  });
  it("still starts such a machine when asked for it by itself", () => {
    const e = env(m({ name: "b", state: "poweroff", autostart: false }));
    expect(environmentActions(e, ctx, { explicit: true }).up.machines).toEqual(["b"]);
  });
  it("explains when nothing is left to start", () => {
    const e = env(m({ name: "b", state: "poweroff", autostart: false }));
    const up = environmentActions(e, ctx).up;
    expect(up.availability.enabled).toBe(false);
    expect(up.availability.reason).toMatch(/starts with the environment/);
  });
});
