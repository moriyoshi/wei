import { describe, expect, it } from "vitest";
import type { Environment, IncusConfigHeld } from "../src/api/types";
import {
  CLASS_WORDS,
  classWords,
  heldAnnouncement,
  heldKey,
  keyState,
  machinesWithHeld,
  valueWords,
} from "../src/lib/incuscfg";

const held = (key: string, value: string, state: "pending" | "declined" = "pending"): IncusConfigHeld => ({
  key,
  value,
  class: "raw",
  reason: "hands Incus's own configuration to the instance",
  state,
});
const env = (name: string, machines: { name: string; held?: IncusConfigHeld[] }[]): Environment =>
  ({
    name,
    machines: machines.map((m) => ({
      name: m.name,
      ...(m.held ? { incus_config: { held: m.held } } : {}),
    })),
  }) as unknown as Environment;

describe("the machines that wait for an answer about their Incus options", () => {
  it("lists a machine with pending keys, leaves out declined ones and machines with none", () => {
    const l = machinesWithHeld([
      env("shop", [
        {
          name: "web",
          held: [held("raw.lxc", "a"), held("security.nesting", "true", "declined")],
        },
        { name: "db" },
        { name: "cache", held: [held("linux.sysctl.x", "1", "declined")] },
      ]),
      env("blog", [
        {
          name: "app",
          held: [held("raw.qemu", "-x"), held("security.privileged", "true")],
        },
      ]),
    ]);
    expect(l.map((m) => `${m.env}/${m.machine}:${m.n}`)).toEqual(["shop/web:1", "blog/app:2"]);
    expect(l[0]!.held.map((h) => h.key)).toEqual(["raw.lxc"]);
    expect(machinesWithHeld(undefined)).toEqual([]);
  });

  it("makes a changed value a new question", () => {
    const a = machinesWithHeld([env("shop", [{ name: "web", held: [held("raw.lxc", "a")] }])])[0]!;
    const b = machinesWithHeld([env("shop", [{ name: "web", held: [held("raw.lxc", "b")] }])])[0]!;
    expect(heldKey(a)).not.toBe(heldKey(b));
    expect(heldKey(a)).toBe(
      heldKey(machinesWithHeld([env("shop", [{ name: "web", held: [held("raw.lxc", "a")] }])])[0]!),
    );
  });

  it("says one line, once, and counts the other requests", () => {
    expect(heldAnnouncement({ machine: "web", n: 1 }, 1)).toBe(
      "The Vagrantfile of web sets an Incus option that is not on the list of safe ones. It is not applied until you allow it.",
    );
    expect(heldAnnouncement({ machine: "web", n: 3 }, 4)).toContain("3 Incus options that are not");
    expect(heldAnnouncement({ machine: "web", n: 3 }, 4)).toContain("4 requests wait.");
  });
});

describe("the words", () => {
  it("has words for every class the daemon says", () => {
    for (const c of ["raw", "privilege", "host", "network", "management", "unchecked", "unknown", "value"])
      expect(CLASS_WORDS[c], c).toBeTruthy();
    expect(classWords("something new")).toBe("something new");
  });

  it("shows a value on one line, clipped, without control characters", () => {
    expect(valueWords("lxc.net.1.type=phys\nlxc.net.1.link=eth0")).toBe("lxc.net.1.type=phys lxc.net.1.link=eth0");
    expect(valueWords("a".repeat(500), 20)).toHaveLength(20);
    expect(valueWords("x‮y")).not.toContain("‮");
  });

  it("says how a key stands", () => {
    const ic = {
      held: [held("a", "1"), held("b", "2", "declined")],
      allowed: [{ key: "c", value: "3" }],
    };
    expect(keyState(ic, "a", "1")).toBe("pending");
    expect(keyState(ic, "b", "2")).toBe("declined");
    expect(keyState(ic, "c", "3")).toBe("allowed");
    expect(keyState(ic, "d", "4")).toBe("applied");
    // A key with another value than the one held is not the held one.
    expect(keyState(ic, "a", "other")).toBe("applied");
    expect(keyState(undefined, "a", "1")).toBe("applied");
  });
});
