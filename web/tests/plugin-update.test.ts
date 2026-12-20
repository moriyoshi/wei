import { describe, expect, it } from "vitest";
import type { Plugin, PluginDiffLine, PluginSetting, PluginUpdate, PluginUpdateBlock } from "../src/api/types";
import {
  acceptRequest,
  blockLabel,
  blockOverrides,
  blocksAnswered,
  canAcceptUpdate,
  checkSetting,
  configToSend,
  diffInOrder,
  diffMarks,
  otherVersionsOn,
  PROPOSAL_STATE_TEXT,
  proposalStateWords,
  settingBounds,
  settingDefaultText,
  settingProblems,
  settingsOf,
  typedNameOk,
  updateNeedsMachines,
  wideningCount,
} from "../src/lib/plugins";

const line = (o: Partial<PluginDiffLine>): PluginDiffLine => ({
  field: "/x",
  change: "changed",
  summary: "s",
  widens: false,
  ...o,
});

describe("the diff of an update", () => {
  it("marks a widening line in words, and an elevated one twice", () => {
    expect(diffMarks(line({}))).toEqual([]);
    expect(diffMarks(line({ widens: true })).map((m) => m.text)).toEqual(["More access"]);
    expect(diffMarks(line({ widens: true, elevated: true })).map((m) => m.text)).toEqual(["More access", "Elevated"]);
    // elevated without widening is not a mark: the daemon only sets it on a widening line
    expect(diffMarks(line({ elevated: true }))).toEqual([]);
  });

  it("puts the widening lines first and keeps each group's order", () => {
    const l = [
      line({ field: "/a" }),
      line({ field: "/b", widens: true }),
      line({ field: "/c" }),
      line({ field: "/d", widens: true }),
    ];
    expect(diffInOrder(l).map((x) => x.field)).toEqual(["/b", "/d", "/a", "/c"]);
    expect(wideningCount(l)).toBe(2);
    expect(l.map((x) => x.field)).toEqual(["/a", "/b", "/c", "/d"]);
  });
});

const block = (
  override: PluginUpdateBlock["override"],
  code: PluginUpdateBlock["code"] = "version_lower",
): PluginUpdateBlock => ({ code, pointer: "/version", reason: "r", override });
const upd = (o: Partial<PluginUpdate> = {}) =>
  ({
    digest: "d".repeat(64),
    hash: "h".repeat(64),
    blocked: [],
    elevated: false,
    review: { serves_machines: false },
    ...o,
  }) as unknown as PluginUpdate;
const plug = (o: Partial<Plugin> = {}) => ({ name: "pgbackup", ...o }) as Plugin;

describe("what accepting an update needs", () => {
  it("asks nothing of an update that only narrows or keeps", () => {
    expect(canAcceptUpdate({ update: upd(), plugin: plug(), ticked: {}, typed: "", choice: undefined })).toBe(true);
    expect(
      canAcceptUpdate({ update: upd(), plugin: plug(), ticked: {}, typed: "", choice: undefined, busy: true }),
    ).toBe(false);
  });

  it("needs a box for every block, and says which request fields they are", () => {
    const blocked = [block("allow_downgrade"), block("allow_publisher_change", "publisher_changed")];
    const u = upd({ blocked });
    expect(blocksAnswered(blocked, {})).toBe(false);
    expect(blocksAnswered(blocked, { allow_downgrade: true })).toBe(false);
    expect(blocksAnswered(blocked, { allow_downgrade: true, allow_publisher_change: true })).toBe(true);
    expect(
      canAcceptUpdate({ update: u, plugin: plug(), ticked: { allow_downgrade: true }, typed: "", choice: undefined }),
    ).toBe(false);
    expect(blockOverrides(blocked, { allow_downgrade: true })).toEqual({ allow_downgrade: true });
    expect(blockOverrides(blocked, { allow_downgrade: true, allow_publisher_change: true })).toEqual({
      allow_downgrade: true,
      allow_publisher_change: true,
    });
    expect(blockOverrides(blocked, {})).toEqual({});
    expect(blockLabel(blocked[0]!)).toBe("I mean to go to a lower version");
    expect(blockLabel(blocked[1]!)).toBe("I accept another publisher's claim");
  });

  it("needs the plugin's name typed, exactly, when the update adds an elevated permission", () => {
    const u = upd({ elevated: true });
    const ask = (typed: string) => canAcceptUpdate({ update: u, plugin: plug(), ticked: {}, typed, choice: undefined });
    expect(ask("")).toBe(false);
    expect(ask("pgbacku")).toBe(false);
    expect(ask("PGBACKUP")).toBe(false);
    expect(ask("pgbackup")).toBe(true);
    expect(ask("  pgbackup ")).toBe(true);
    expect(typedNameOk("pgbackup", "pgbackup")).toBe(true);
  });

  it("needs the machines only when the update serves machines and the plugin had none", () => {
    const serves = upd({ review: { serves_machines: true } as PluginUpdate["review"] });
    expect(updateNeedsMachines(serves, plug())).toBe(true);
    expect(updateNeedsMachines(serves, plug({ machines: { all: true, names: [] } }))).toBe(false);
    expect(updateNeedsMachines(upd(), plug())).toBe(false);
    const ask = (choice: Parameters<typeof canAcceptUpdate>[0]["choice"]) =>
      canAcceptUpdate({ update: serves, plugin: plug(), ticked: {}, typed: "", choice });
    expect(ask(undefined)).toBe(false);
    expect(ask({ mode: "only", names: [] })).toBe(false);
    expect(ask({ mode: "only", names: ["web"] })).toBe(true);
    expect(ask({ mode: "all" })).toBe(true);
  });

  it("makes the request: the package, the hash that was shown, the boxes and the machines", () => {
    const u = upd({ blocked: [block("allow_downgrade")], review: { serves_machines: true } as PluginUpdate["review"] });
    expect(
      acceptRequest({ update: u, plugin: plug(), ticked: { allow_downgrade: true }, choice: { mode: "all" } }),
    ).toEqual({
      package: "d".repeat(64),
      accept: "h".repeat(64),
      allow_downgrade: true,
      machines: { all: true, names: [] },
    });
    // a plugin that has its machines already sends none; an untouched box sends nothing
    expect(
      acceptRequest({
        update: u,
        plugin: plug({ machines: { all: false, names: ["web"] } }),
        ticked: {},
        choice: { mode: "all" },
      }),
    ).toEqual({ package: "d".repeat(64), accept: "h".repeat(64) });
  });
});

const set = (o: Partial<PluginSetting>): PluginSetting => ({ name: "n", type: "string", default: "", ...o });

describe("checkSetting mirrors the daemon's rules", () => {
  it("takes a bool as true or false only", () => {
    const d = set({ type: "bool", default: "false" });
    expect(checkSetting(d, "true")).toBe("");
    expect(checkSetting(d, "false")).toBe("");
    for (const v of ["", "True", "1", "yes"]) expect(checkSetting(d, v), v).not.toBe("");
  });

  it("takes an int as a whole number in decimal within its bounds", () => {
    const d = set({ type: "int", default: "2", min: 1, max: 8 });
    for (const v of ["1", "8", "5"]) expect(checkSetting(d, v), v).toBe("");
    for (const v of ["0", "9", "-3"]) expect(checkSetting(d, v), v).toContain("1 to 8");
    // the daemon's int is the text that formatting the number gives back: no sign, no leading zero, no fraction, no exponent
    for (const v of ["", "+5", "05", "-0", "1.5", "1e1", " 5", "five", "0x5"])
      expect(checkSetting(d, v), v).not.toBe("");
    expect(checkSetting(set({ type: "int", default: "0", min: -5, max: 5 }), "-5")).toBe("");
    expect(checkSetting(set({ type: "int", default: "0" }), "99999999999999999999")).not.toBe("");
  });

  it("takes an enum as one of its values", () => {
    const d = set({ type: "enum", default: "safe", values: ["safe", "fast"] });
    expect(checkSetting(d, "fast")).toBe("");
    expect(checkSetting(d, "Fast")).toContain("safe, fast");
    expect(checkSetting(d, "")).not.toBe("");
  });

  it("takes a string up to max_length characters, without control characters", () => {
    const d = set({ type: "string", max_length: 5 });
    expect(checkSetting(d, "")).toBe("");
    expect(checkSetting(d, "abcde")).toBe("");
    expect(checkSetting(d, "abcdef")).toContain("at most 5");
    // characters, not bytes or UTF-16 units
    expect(checkSetting(d, "\u{1F600}\u{1F600}\u{1F600}\u{1F600}\u{1F600}")).toBe("");
    expect(checkSetting(d, "a\tb")).toBe("");
    for (const v of ["a\nb", "a\u0000", "a\u007f", "a�"]) expect(checkSetting(d, v), JSON.stringify(v)).not.toBe("");
    expect(checkSetting(set({ type: "string" }), "x")).toContain("at most 0");
  });

  it("does not guess a type it does not know", () => {
    expect(checkSetting(set({ type: "float" as PluginSetting["type"] }), "1")).not.toBe("");
  });
});

describe("the values of the settings", () => {
  const defs: PluginSetting[] = [
    set({ name: "workers", type: "int", default: "2", min: 1, max: 8 }),
    set({ name: "mode", type: "enum", default: "safe", values: ["safe", "fast"] }),
    set({ name: "verbose", type: "bool", default: "false" }),
    set({ name: "label", type: "string", default: "", max_length: 10 }),
  ];
  const p = (config?: Record<string, string>) =>
    ({ manifest: { settings: defs }, ...(config ? { config } : {}) }) as unknown as Plugin;

  it("is the value that was set, else the default, for each setting the plugin declares", () => {
    expect(settingsOf(p())).toEqual({ workers: "2", mode: "safe", verbose: "false", label: "" });
    expect(settingsOf(p({ workers: "4", label: "" }))).toEqual({
      workers: "4",
      mode: "safe",
      verbose: "false",
      label: "",
    });
    // a value of a setting that is not declared (dropped by an update) is not shown
    expect(settingsOf(p({ gone: "x" }))).not.toHaveProperty("gone");
    expect(settingsOf({ manifest: {} } as Plugin)).toEqual({});
  });

  it("sends only what differs from the default, and nothing to reset", () => {
    expect(configToSend(defs, { workers: "2", mode: "fast", verbose: "false", label: "" })).toEqual({ mode: "fast" });
    expect(configToSend(defs, { workers: "2", mode: "safe", verbose: "false", label: "" })).toEqual({});
  });

  it("finds the problem of each setting that has one", () => {
    expect(Object.keys(settingProblems(defs, { workers: "99", mode: "fast", verbose: "maybe", label: "" }))).toEqual([
      "workers",
      "verbose",
    ]);
    expect(settingProblems(defs, {})).toEqual({});
  });

  it("says the bounds and the default in words", () => {
    expect(settingBounds(defs[0]!)).toBe("A whole number, 1 to 8.");
    expect(settingBounds(defs[1]!)).toBe("One of: safe, fast.");
    expect(settingBounds(defs[2]!)).toBe("");
    expect(settingBounds(defs[3]!)).toBe("Text of up to 10 characters.");
    expect(settingDefaultText(defs[2]!)).toBe("off");
    expect(settingDefaultText(set({ type: "bool", default: "true" }))).toBe("on");
    expect(settingDefaultText(defs[3]!)).toBe("empty");
    expect(settingDefaultText(defs[0]!)).toBe("2");
  });
});

describe("where a name is on from another file", () => {
  const pkg = (digest: string, version: string, enabled_in: string[]) => ({
    local_name: "pgbackup",
    digest,
    version,
    enabled_in,
  });
  const all = [pkg("a", "1.2.0", ["shop", "blog"]), pkg("b", "1.3.0", [])];
  it("lists the environments that run another file, and the version they run", () => {
    expect(otherVersionsOn(all, all[1]!)).toEqual([
      { env: "blog", version: "1.2.0" },
      { env: "shop", version: "1.2.0" },
    ]);
  });
  it("leaves out the file itself, an environment that has it on, and another name", () => {
    expect(otherVersionsOn(all, all[0]!)).toEqual([]);
    expect(otherVersionsOn(all, { local_name: "pgbackup", digest: "c", enabled_in: ["blog"] })).toEqual([
      { env: "shop", version: "1.2.0" },
    ]);
    expect(otherVersionsOn(all, { local_name: "tidy", digest: "z" })).toEqual([]);
  });
});

describe("the proposal of a package by digest", () => {
  it("has words for each state, and the ones that need the file say nothing is fetched", () => {
    for (const s of ["missing", "ready", "other_build"]) {
      expect(PROPOSAL_STATE_TEXT[s], s).toBeTruthy();
      expect(proposalStateWords({ state: s as "missing" }), s).not.toBe("");
    }
    expect(proposalStateWords({ state: "missing" })).toContain("Nothing is fetched");
    expect(proposalStateWords({ state: "missing" })).toContain("Packages tab");
    expect(proposalStateWords({ state: "other_build" })).toContain("Nothing changes until you act");
  });
});
