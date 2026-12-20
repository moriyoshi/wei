import { describe, expect, it } from "vitest";
import type { ChangeEntry } from "../src/api/types";
import { actionWords, activityHref, byWords, KIND_CHOICES, KIND_WORDS, outcomeTone } from "../src/lib/changes";

const entry = (o: Partial<ChangeEntry>): ChangeEntry => ({
  id: "1",
  time: "2026-12-23T10:00:00Z",
  kind: "volume",
  action: "create",
  by: "person",
  by_class: "person",
  outcome: "ok",
  ...o,
});

describe("the words of a change", () => {
  it("says what happened for each kind, and shows what it doesn't know as it is", () => {
    expect(actionWords(entry({ kind: "operation", action: "snapshot_save" }))).toBe("snapshot save");
    expect(actionWords(entry({ kind: "volume", action: "member_add" }))).toBe("Volume member added");
    expect(actionWords(entry({ kind: "egress-rule", action: "sync_remove" }))).toBe(
      "Network: rule dropped by the Vagrantfile",
    );
    expect(actionWords(entry({ kind: "ssh-server", action: "found_again" }))).toBe("SSH server running again");
    expect(actionWords(entry({ kind: "service", action: "first_boot" }))).toBe("Service first boot done");
    expect(actionWords(entry({ kind: "service", action: "ready" }))).toBe("Service is ready");
    expect(actionWords(entry({ kind: "service", action: "not_ready" }))).toBe("Service stopped answering");
    expect(actionWords(entry({ kind: "service", action: "failed" }))).toBe("Service failed");
    expect(actionWords(entry({ kind: "service", action: "paused" }))).toBe("Service paused");
    expect(actionWords(entry({ kind: "plugin", action: "enable" }))).toBe("Plugin turned on");
    expect(actionWords(entry({ kind: "plugin", action: "restart" }))).toBe("Plugin crashed and is started again");
    expect(actionWords(entry({ kind: "plugin", action: "failed" }))).toBe("Plugin given up on");
    expect(actionWords(entry({ kind: "plugin", action: "somethingelse" }))).toBe("Plugin somethingelse");
    expect(actionWords(entry({ kind: "incus-config", action: "allow" }))).toBe("Incus options allowed");
    expect(actionWords(entry({ kind: "incus-config", action: "revoke" }))).toBe("Incus options taken back");
    expect(actionWords(entry({ kind: "incus-config", action: "other" }))).toBe("Incus options other");
    expect(actionWords(entry({ kind: "funnel", action: "open" }))).toBe("Funnel opened to the internet");
    expect(actionWords(entry({ kind: "funnel", action: "close", by: "daemon", by_class: "daemon" }))).toBe(
      "Funnel closed",
    );
    expect(actionWords(entry({ kind: "funnel", action: "decline" }))).toBe("Funnel ask declined");
    expect(actionWords(entry({ kind: "funnel", action: "error" }))).toBe(
      "Funnel gave up (the service is not reachable)",
    );
    expect(actionWords(entry({ kind: "funnel", action: "other" }))).toBe("Funnel other");
    expect(KIND_WORDS.funnel).toBe("Public (Funnel)");
    expect(KIND_CHOICES.map(([v]) => v)).toContain("funnel");
    expect(actionWords(entry({ kind: "volume", action: "brand_new" }))).toBe("Volume brand_new");
    expect(actionWords(entry({ kind: "something" as ChangeEntry["kind"], action: "x" }))).toBe("something: x");
  });
  it("says who, naming the machine of a machine's request", () => {
    expect(byWords(entry({}))).toBe("A person");
    expect(byWords(entry({ by: "machine:web", by_class: "machine" }))).toBe("Machine web");
    expect(byWords(entry({ by: "vagrantfile", by_class: "vagrantfile" }))).toBe("The Vagrantfile");
    expect(byWords(entry({ by: "daemon", by_class: "daemon" }))).toBe("The daemon");
  });
  it("colours the outcome", () => {
    expect(["ok", "failed", "refused", "started", "cancelled"].map(outcomeTone)).toEqual([
      "ok",
      "bad",
      "bad",
      "info",
      "warn",
    ]);
  });
  it("links to Activity with the filters that are set, in a fixed order", () => {
    expect(activityHref()).toBe("/activity");
    expect(activityHref({ env: "shop", kind: "volume" })).toBe("/activity?env=shop&kind=volume");
    expect(activityHref({ by: "machine", env: "a b" })).toBe("/activity?env=a+b&by=machine");
  });
});
