import { describe, expect, it } from "vitest";
import type { PluginPermission, PluginReview } from "../src/api/types";
import {
  canAccept,
  cleanDigest,
  elevatedLabel,
  elevatedReasons,
  isPackage,
  limitLines,
  looksLikePackage,
  machinesAnswered,
  machinesScope,
  permissionsElevatedFirst,
  pluginLabel,
  publisherClaim,
  publisherText,
  reviewSections,
  reviewSentences,
  shortDigest,
  sourceOfPackage,
} from "../src/lib/plugins";

const perm = (
  id: string,
  kind: PluginPermission["kind"],
  cls: PluginPermission["class"] = "standard",
): PluginPermission => ({
  id,
  kind,
  summary: `Summary of ${id}.`,
  class: cls,
});
const review = (over: Partial<PluginReview> = {}): PluginReview => ({
  statements: ["It runs in a container with no network card."],
  not_allowed: "A third party may not ask for loopback listeners.",
  disk_limit: "enforced",
  elevated: false,
  limits: { memory_mib: 128, cpus: 1, processes: 64, volume_bytes: 64 * 1024 * 1024, root_disk_mib: 256 },
  ...over,
});

describe("where a plugin comes from", () => {
  it("says a plugin with a package source is a package, and one with no source is not", () => {
    expect(isPackage({ source: { kind: "package", digest: "a".repeat(64) } })).toBe(true);
    expect(isPackage({ source: { kind: "builtin" } })).toBe(false);
    expect(isPackage({})).toBe(false);
    expect(isPackage(undefined)).toBe(false);
  });

  it("shows the digest as sha256: and its first 8 hexadecimal digits", () => {
    expect(shortDigest("3f9a1c20aabbccddeeff00112233445566778899aabbccddeeff001122334455")).toBe("sha256:3f9a1c20");
    expect(shortDigest(undefined)).toBe("sha256:");
  });

  it("writes the publisher as a claim, and says so when none is named", () => {
    expect(publisherClaim({ publisher: "Acme Ltd" })).toBe("Acme Ltd (claimed)");
    expect(publisherClaim({ publisher: "" })).toBe("no publisher named (claimed)");
    expect(publisherClaim(undefined)).toBe("no publisher named (claimed)");
    // a key's fingerprint takes the place of the claim when the daemon says one signed it
    expect(publisherClaim({ publisher: "Acme Ltd", signed_by: "ab12cd34" })).toContain("ab12cd34");
  });

  it("cleans the publisher's words: direction changes and controls never reach the page", () => {
    expect(publisherClaim({ publisher: "Acme‮ Ltd\u0007" })).toBe("Acme� Ltd� (claimed)");
    expect(publisherText("a\r\nb\tc‮d\u0000")).toBe("a\nb\tc�d�");
  });

  it("calls a package by its local name, never by the title the publisher gave", () => {
    const pkg = { name: "pgbackup", title: "<b>Best</b>", source: { kind: "package" as const } };
    expect(pluginLabel(pkg)).toBe("pgbackup");
    expect(pluginLabel({ name: "certs", title: "Certificate manager", source: { kind: "builtin" } })).toBe(
      "Certificate manager",
    );
  });

  it("makes the source of a package record the way a plugin says it", () => {
    expect(sourceOfPackage({ digest: "d", version: "1", publisher: "P" })).toEqual({
      kind: "package",
      digest: "d",
      version: "1",
      publisher: "P",
    });
  });
});

describe("the sections of a review", () => {
  it("has the machines part only for a plugin that serves machines", () => {
    expect(reviewSections({ serves_machines: true })).toEqual(["origin", "what", "may", "machines", "limits", "notes"]);
    expect(reviewSections({})).toEqual(["origin", "what", "may", "limits", "notes"]);
  });

  it("lists the elevated permissions first and keeps the manifest's order inside each group", () => {
    const list = [
      perm("volume:data", "volume"),
      perm("callback:machines.list", "callback", "elevated"),
      perm("serves-machines:status", "serves-machines"),
      perm("feature:x", "feature", "elevated"),
    ];
    expect(permissionsElevatedFirst(list).map((x) => x.id)).toEqual([
      "callback:machines.list",
      "feature:x",
      "volume:data",
      "serves-machines:status",
    ]);
    // the list that came in is left alone
    expect(list[0]!.id).toBe("volume:data");
  });

  it("gives the daemon's sentences in order and leaves out the ones it did not say", () => {
    expect(reviewSentences(review())).toEqual([
      "It runs in a container with no network card.",
      "A third party may not ask for loopback listeners.",
    ]);
    expect(
      reviewSentences(
        review({ disk_note: "Disk limits are not enforced.", data_note: "Data from another package exists." }),
      ),
    ).toEqual([
      "It runs in a container with no network card.",
      "A third party may not ask for loopback listeners.",
      "Disk limits are not enforced.",
      "Data from another package exists.",
    ]);
  });

  it("words the limits with units", () => {
    const l = limitLines(review().limits, (n) => `${n / 1024 / 1024} MiB`);
    expect(l.map((x) => x.text)).toEqual(["128 MiB of memory", "1 CPU", "64 processes", "64 MiB of volume"]);
    expect(limitLines({ ...review().limits, cpus: 2 }, String)[1]!.text).toBe("2 CPUs");
  });
});

describe("the machines a person chooses", () => {
  it("makes the scope of the request, and none for a plugin that serves no machine or before a choice", () => {
    expect(machinesScope(true, { mode: "all" })).toEqual({ all: true, names: [] });
    expect(machinesScope(true, { mode: "only", names: ["web", "db"] })).toEqual({ all: false, names: ["web", "db"] });
    expect(machinesScope(true, undefined)).toBeUndefined();
    expect(machinesScope(false, { mode: "all" })).toBeUndefined();
    expect(machinesScope(undefined, { mode: "all" })).toBeUndefined();
  });

  it("is answered when it is not needed, or all, or a list that names a machine", () => {
    expect(machinesAnswered(false, undefined)).toBe(true);
    expect(machinesAnswered(undefined, undefined)).toBe(true);
    expect(machinesAnswered(true, undefined)).toBe(false);
    expect(machinesAnswered(true, { mode: "all" })).toBe(true);
    expect(machinesAnswered(true, { mode: "only", names: [] })).toBe(false);
    expect(machinesAnswered(true, { mode: "only", names: ["web"] })).toBe(true);
  });
});

describe("when the button Accept and turn on works", () => {
  const rv = (over: Partial<PluginReview> = {}) => review(over);
  it("needs a machines answer when the plugin serves machines, and never preselects one", () => {
    expect(canAccept({ review: rv({ serves_machines: true }), choice: undefined, confirmed: false })).toBe(false);
    expect(canAccept({ review: rv({ serves_machines: true }), choice: { mode: "all" }, confirmed: false })).toBe(true);
    expect(
      canAccept({ review: rv({ serves_machines: true }), choice: { mode: "only", names: [] }, confirmed: false }),
    ).toBe(false);
  });
  it("needs nothing for a standard plugin that serves no machine", () => {
    expect(canAccept({ review: rv(), choice: undefined, confirmed: false })).toBe(true);
  });
  it("needs the box ticked for an elevated plugin, and the machines too", () => {
    const e = rv({ elevated: true, serves_machines: true });
    expect(canAccept({ review: e, choice: { mode: "all" }, confirmed: false })).toBe(false);
    expect(canAccept({ review: e, choice: undefined, confirmed: true })).toBe(false);
    expect(canAccept({ review: e, choice: { mode: "all" }, confirmed: true })).toBe(true);
  });
  it("is off while the request runs", () => {
    expect(canAccept({ review: rv(), choice: undefined, confirmed: true, busy: true })).toBe(false);
  });
});

describe("the box of an elevated plugin", () => {
  const perms = [perm("callback:machines.list", "callback", "elevated"), perm("volume:data", "volume")];
  it("names the plugin by its local name and says why in the web UI's words by kind", () => {
    const label = elevatedLabel("pgbackup", review({ elevated: true }), perms);
    expect(label).toBe("I understand that pgbackup is elevated: it can ask the daemon about this environment.");
  });
  it("never carries the publisher's words: the reasons come from kinds, not from summaries or ids", () => {
    const hostile = [{ ...perm("callback:<b>evil</b>", "callback", "elevated"), summary: "<script>x</script>" }];
    const label = elevatedLabel("pgbackup", review({ elevated: true }), hostile);
    expect(label).not.toContain("evil");
    expect(label).not.toContain("<");
  });
  it("adds the disk limit when the pool does not enforce it, and says it once for repeated kinds", () => {
    const r = review({ elevated: true, disk_limit: "not_enforced" });
    expect(elevatedReasons(r, [perm("a:1", "callback", "elevated"), perm("a:2", "callback", "elevated")])).toEqual([
      "it can ask the daemon about this environment",
      "this computer does not enforce its disk limit",
    ]);
  });
  it("has no reasons for a review that is not elevated, and a plain one when only the daemon says so", () => {
    expect(elevatedReasons(review(), perms)).toEqual([]);
    expect(elevatedReasons(review({ elevated: true }), [])).toEqual(["the daemon marked it elevated"]);
  });
});

describe("what the add dialog checks before it sends", () => {
  it("takes .weiplugin files, whatever the case", () => {
    expect(looksLikePackage("x.weiplugin")).toBe(true);
    expect(looksLikePackage("X.WEIPLUGIN")).toBe(true);
    expect(looksLikePackage("x.tar")).toBe(false);
  });
  it("takes a digest as 64 hexadecimal digits, with sha256: in front or not", () => {
    const h = "ab".repeat(32);
    expect(cleanDigest(h)).toBe(h);
    expect(cleanDigest(`  sha256:${h.toUpperCase()} `)).toBe(h);
    expect(cleanDigest("abc")).toBeUndefined();
    expect(cleanDigest(`${h}0`)).toBeUndefined();
  });
});
