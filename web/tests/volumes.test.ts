import { describe, expect, it } from "vitest";
import { bytes } from "../src/lib/format";
import { cleanKey } from "../mock/volumes.mjs";
import {
  askAccessChoosable,
  askAnnouncement,
  askDecidedText,
  askDecisionBody,
  askStandingNote,
  askWhat,
  capFill,
  capLine,
  checkFileKey,
  cleanFileKey,
  foldFileKey,
  checkMemberPath,
  checkMode,
  checkVolumeName,
  keptVolumes,
  memberMatches,
  memberSourceWords,
  readPicked,
  secretLikeKey,
  sizeWords,
  troubled,
  pluginsKeepingLaunched,
  volumesLostWithLastMachine,
  volumeSummary,
  waitingAsks,
} from "../src/lib/volumes";
import type { Volume } from "../src/api/types";

describe("volume names and files", () => {
  it("names a bad volume name", () => {
    expect(checkVolumeName("data")).toBeUndefined();
    expect(checkVolumeName("")).toMatch(/Give the volume a name/);
    expect(checkVolumeName("bad name")).toMatch(/letters, digits/);
    expect(checkVolumeName("x".repeat(64))).toMatch(/63/);
  });

  it("refuses a file name that is not one, one that is taken, and a config key that looks like a secret's, naming it", () => {
    expect(checkFileKey("app.yml", "config")).toBeUndefined();
    expect(checkFileKey("a/b", "config")).toMatch(/contains "\/"/);
    expect(checkFileKey(".hidden", "config")).toMatch(/starts with a dot/);
    expect(checkFileKey("app.yml", "config", ["app.yml"])).toMatch(/already/);
    expect(checkFileKey("db_password", "config")).toMatch(/db_password looks like the name of a secret/);
    expect(checkFileKey("tls.key", "config")).toMatch(/tls\.key looks like the name of a secret/);
    // a secret volume takes such names: that is what it is for
    expect(checkFileKey("db_password", "secret")).toBeUndefined();
  });

  it("takes any ordinary name and refuses each kind of name that is not one, saying which part is wrong", () => {
    const ok: [string, string][] = [
      ["app.yml", "app.yml"],
      ["レコーディング (2).m4a", "レコーディング (2).m4a"],
      ["全角\u3000スペース.txt", "全角\u3000スペース.txt"],
      ["my file (copy) [1].txt", "my file (copy) [1].txt"],
      ["party \u{1F389}.txt", "party \u{1F389}.txt"],
      ["heart \u2764\uFE0F.txt", "heart \u2764\uFE0F.txt"],
      ["e\u0301cole.txt", "\u00e9cole.txt"],
      ["\u30AB\u3099.txt", "\u30AC.txt"],
      ["%2F", "%2F"],
      ["CONSOLE.txt", "CONSOLE.txt"],
      ["com10", "com10"],
      ["x".repeat(255), "x".repeat(255)],
      ["あ".repeat(85), "あ".repeat(85)],
    ];
    for (const [raw, want] of ok) {
      expect(cleanFileKey(raw), raw).toEqual({ key: want });
      expect(cleanKey(raw), raw).toEqual([want, ""]);
    }
    const bad: [string, RegExp][] = [
      ["", /empty/],
      ["a/b", /contains "\/"/],
      ["a\\b", /contains "\\"/],
      ["a\0b", /NUL/],
      ["a\x07b", /control character U\+0007/],
      ["a\x7fb", /control character U\+007F/],
      ["evil\u202Etxt", /format character U\+202E/],
      ["a\u200Bb", /format character U\+200B/],
      ["\u{1F468}\u200D\u{1F469}", /format character U\+200D/],
      ["a\uE000", /private-use character U\+E000/],
      ["a\u0378", /unassigned code point U\+0378/],
      ["a\uFFFFb", /unassigned code point U\+FFFF/],
      ["a\uFFFDb", /U\+FFFD/],
      ["a\u2028b", /line or paragraph separator U\+2028/],
      ["a\uD800b", /not valid/],
      ["a<b", /contains <, which Windows/],
      ["a>b", /contains >/],
      ["a:b", /contains :/],
      ['a"b', /contains "/],
      ["a|b", /contains \|/],
      ["a?b", /contains \?/],
      ["a*b", /contains \*/],
      [".hidden", /starts with a dot/],
      ["..data", /starts with a dot/],
      [" a", /starts with a space/],
      ["a ", /ends with a space/],
      ["a\u3000", /ends with a space/],
      ["a.", /ends with a dot/],
      ["CON", /Windows device CON/],
      ["con.txt", /Windows device CON/],
      ["Prn.tar.gz", /Windows device PRN/],
      ["com9.log", /Windows device COM9/],
      ["LPT1", /Windows device LPT1/],
      ["COM\u00b9.txt", /Windows device COM\u00b9/],
      ["con .txt", /Windows device CON/],
      ["x".repeat(256), /256 bytes/],
      ["あ".repeat(86), /258 bytes/],
    ];
    for (const [raw, why] of bad) {
      const c = cleanFileKey(raw);
      expect(c.key, JSON.stringify(raw)).toBeUndefined();
      expect(c.problem, JSON.stringify(raw)).toMatch(why);
      // The mock that stands in for the daemon says the same.
      expect(cleanKey(raw)[1], JSON.stringify(raw)).not.toBe("");
    }
  });

  it("folds names the way a case-insensitive folder does", () => {
    for (const [a, b] of [
      ["App.yml", "app.yml"],
      ["\u00c5NGSTR\u00d6M", "\u00e5ngstr\u00f6m"],
      ["\u03a3\u0391\u03a3", "\u03c3\u03b1\u03c2"],
    ] as const)
      expect(foldFileKey(a)).toBe(foldFileKey(b));
    expect(foldFileKey("a")).not.toBe(foldFileKey("b"));
    expect(foldFileKey("\u00df")).not.toBe(foldFileKey("ss"));
    expect(checkFileKey("Notes.txt", "config", ["notes.txt"])).toMatch(/notes\.txt, the same name apart from case/);
    expect(checkFileKey("e\u0301cole", "config", ["\u00e9cole"])).toMatch(/already/);
    expect(checkFileKey("レコーディング (2).m4a", "config")).toBeUndefined();
  });

  it("knows the words the daemon refuses", () => {
    expect(secretLikeKey("パスワード.txt")).toBe("パスワード");
    expect(secretLikeKey("\uFF50\uFF41\uFF53\uFF53\uFF57\uFF4F\uFF52\uFF44.txt")).toBe("password");
    expect(secretLikeKey("設定ファイル.yml")).toBe("");
    expect(secretLikeKey("API-Token")).toBe("token");
    expect(secretLikeKey("id_rsa.p12")).toBe(".p12");
    expect(secretLikeKey("app.yml")).toBe("");
  });

  it("checks a mode and a path as far as a form can", () => {
    expect(checkMode("")).toBeUndefined();
    expect(checkMode("0440")).toBeUndefined();
    expect(checkMode("440")).toBeUndefined();
    expect(checkMode("0999")).toMatch(/octal/);
    expect(checkMemberPath("")).toBeUndefined();
    expect(checkMemberPath("/srv/x")).toBeUndefined();
    expect(checkMemberPath("C:\\ProgramData\\x")).toBeUndefined();
    expect(checkMemberPath("srv/x")).toMatch(/absolute/);
  });

  it("matches machines the way the daemon's patterns do", () => {
    expect(memberMatches("web*", "Web2")).toBe(true);
    expect(memberMatches("w?b", "web")).toBe(true);
    expect(memberMatches("w.b", "web")).toBe(false);
    expect(memberMatches("db", "db2")).toBe(false);
  });
});

describe("what a volume holds, in words", () => {
  const base: Record<string, unknown> = {
    name: "v",
    environment: "e",
    source: "person",
    state: "ready",
    members: [],
    attachments: [],
    created_at: "",
  };
  it("counts a config volume's files against its limit and a shared volume's bytes against its size", () => {
    const cfg = {
      ...base,
      kind: "config",
      size_bytes: 4 << 20,
      size_enforced: true,
      used_bytes: 2048,
      files: [{ key: "a", size_bytes: 2048, set: true }],
    } as unknown as Volume;
    expect(sizeWords(cfg, bytes)).toBe("1 file, 2.0 KiB of 4.0 MiB");
    const shared = {
      ...base,
      kind: "shared",
      size_bytes: 1 << 30,
      size_enforced: true,
      used_bytes: 1 << 20,
    } as unknown as Volume;
    expect(sizeWords(shared, bytes)).toBe("1.0 MiB of 1.0 GiB");
    expect(sizeWords({ ...shared, used_bytes: undefined }, bytes)).toBe("1.0 GiB");
  });

  it("counts the volumes that need a person's eye", () => {
    const v = (state: string) =>
      ({
        volume: "v",
        kind: "config",
        path: "/x",
        access: "ro",
        state,
      }) as never;
    expect(troubled([v("attached"), v("pending_restart"), v("error"), v("unsupported")])).toBe(2);
  });
});

describe("a file the person chooses", () => {
  it("is text when it is, base64 when it is not, and refused when it is too big", async () => {
    expect(await readPicked(new File(["a: 1\n"], "a.yml"))).toEqual({
      content: "a: 1\n",
    });
    expect(await readPicked(new File([new Uint8Array([0, 1, 2, 255])], "b.bin"))).toEqual({
      content_base64: "AAEC/w==",
    });
    const big = await readPicked(new File([new Uint8Array((1 << 20) + 1)], "big"));
    expect(big).toMatchObject({ error: expect.stringContaining("at most") });
  });
});

describe("requests of machines for a volume", () => {
  const ask = (o: Partial<import("../src/api/types").VolumeAsk> = {}) =>
    ({
      id: "vr_1",
      environment: "shop",
      machine: "web",
      volume: "app",
      kind: "config",
      path: "/srv/app",
      state: "waiting",
      attempts: 1,
      created_at: "2026-12-25T10:00:00Z",
      last_at: "2026-12-25T10:00:00Z",
      expires_at: "2026-12-25T10:02:00Z",
      ...o,
    }) as import("../src/api/types").VolumeAsk;

  it("lists the ones that wait, oldest first, and not those that were answered", () => {
    const l = waitingAsks({
      requests: [
        ask({ id: "vr_2", created_at: "2026-12-25T10:01:00Z" }),
        ask({ id: "vr_3", state: "allowed" }),
        ask({ id: "vr_1" }),
        ask({ id: "vr_4", state: "expired" }),
      ],
    });
    expect(l.map((a) => a.id)).toEqual(["vr_1", "vr_2"]);
    expect(waitingAsks(undefined)).toEqual([]);
  });

  it("says what is asked in words that a machine can't reshape", () => {
    expect(askWhat(ask())).toBe("use the volume app at /srv/app");
    expect(askWhat(ask({ path: undefined }))).toBe("use the volume app");
    // control and direction characters from the machine are replaced, not shown
    const hostile = askWhat(ask({ path: "/srv/a‮gpj.exe\n\u001b[2J" }));
    expect(hostile).not.toMatch(/[‮\n\u001b]/);
    expect(askAnnouncement(ask(), 2)).toBe("Volume request: web wants to use the volume app at /srv/app. 2 waiting.");
  });

  it("sends what the person chose, and a refusal carries nothing else", () => {
    expect(askDecisionBody({ kind: "once", access: "ro" })).toEqual({
      decision: "allow",
      scope: "once",
      access: "ro",
    });
    expect(askDecisionBody({ kind: "member", access: "rw" })).toEqual({
      decision: "allow",
      scope: "member",
      access: "rw",
    });
    expect(askDecisionBody({ kind: "deny" })).toEqual({ decision: "deny" });
  });

  it("offers read-write only for a shared volume", () => {
    expect(askAccessChoosable(ask({ kind: "shared" }))).toBe(true);
    expect(askAccessChoosable(ask({ kind: "config" }))).toBe(false);
    expect(askAccessChoosable(ask({ kind: "secret" }))).toBe(false);
  });

  it("says what happened to a request in the words of the answer", () => {
    expect(askDecidedText(ask(), { kind: "once", access: "ro" })).toBe(
      "Allowed until it stops, read-only: web use the volume app at /srv/app",
    );
    expect(askDecidedText(ask(), { kind: "member", access: "rw" })).toBe(
      "Allowed as a member, read-write: web use the volume app at /srv/app",
    );
    expect(askDecidedText(ask(), { kind: "deny" })).toBe("Denied: web use the volume app at /srv/app");
    expect(askStandingNote({ state: "denied", scope: undefined })).toBe("Already denied in another window");
    expect(askStandingNote({ state: "allowed", scope: "member" })).toBe(
      "Already allowed as a member in another window",
    );
    expect(askStandingNote({ state: "allowed", scope: "once" })).toBe(
      "Already allowed until it stops in another window",
    );
    expect(askStandingNote(undefined)).toBe("Already decided in another window");
  });
});

describe("the cap on shared volumes and the kept volumes", () => {
  it("says how full the cap is, or what the volumes add up to when there is none", () => {
    const none = { snapshot_bytes: 0, snapshot_count: 0 };
    expect(
      capLine({
        max_total_bytes: 10 * 2 ** 30,
        total_bytes: 3 * 2 ** 30,
        ...none,
      }),
    ).toBe(
      "The shared volumes of all environments add up to 3.0 GiB of the 10.0 GiB this daemon allows (volumes.max_total_bytes).",
    );
    expect(capLine({ max_total_bytes: 0, total_bytes: 3 * 2 ** 30, ...none })).toBe(
      "The shared volumes of all environments add up to 3.0 GiB.",
    );
    // Each snapshot counts at its volume's size, and the line says how much of the total that is.
    expect(
      capLine({
        max_total_bytes: 10 * 2 ** 30,
        total_bytes: 3 * 2 ** 30,
        snapshot_bytes: 2 ** 30,
        snapshot_count: 2,
      }),
    ).toBe(
      "The shared volumes of all environments add up to 3.0 GiB (1.0 GiB of it for 2 snapshots) of the 10.0 GiB this daemon allows (volumes.max_total_bytes).",
    );
    expect(capLine({ max_total_bytes: 0, total_bytes: 0, ...none })).toBeUndefined();
    expect(capLine(undefined)).toBeUndefined();
    expect(capFill({ max_total_bytes: 10, total_bytes: 25 })).toBe(1);
    expect(capFill({ max_total_bytes: 10, total_bytes: 5 })).toBe(0.5);
    expect(capFill({ max_total_bytes: 0, total_bytes: 5 })).toBeUndefined();
  });

  it("groups the kept volumes by environment and summarises each", () => {
    const v = (environment: string, name: string, extra: Partial<Volume> = {}) =>
      ({
        name,
        environment,
        kind: "shared",
        size_bytes: 2 * 2 ** 30,
        kept: true,
        ...extra,
      }) as Volume;
    const m = keptVolumes({
      volumes: [
        v("a", "data"),
        v("a", "app", {
          kind: "config",
          files: [{ key: "k", size_bytes: 1, set: true }],
        }),
        v("b", "live", { kept: undefined }),
      ],
    });
    expect([...m.keys()]).toEqual(["a"]);
    expect(m.get("a")!.map(volumeSummary)).toEqual(["shared, 2.0 GiB", "config, 1 file"]);
  });

  it("names who a member came from", () => {
    expect(memberSourceWords("request")).toBe("allowed on request");
    expect(memberSourceWords("vagrantfile")).toBe("Vagrantfile");
    expect(memberSourceWords("person")).toBe("");
  });
});

describe("the volumes that go with the last machine", () => {
  const ms = (...states: [string, string][]) => states.map(([name, state]) => ({ name, state }));
  const vols = [
    { name: "data", source: "person" },
    { name: "cache", source: "vagrantfile" },
    { name: "wei-plugin-certs", source: "plugin:certs" },
    { name: "web-parameters", source: "plugin:catalog" },
    { name: "db-credentials", source: "plugin:catalog" },
  ];
  it("names the volumes when every created machine is destroyed, and leaves out a plugin's data and a machine's own parameters", () => {
    const m = ms(["web", "running"], ["db", "poweroff"]);
    expect(volumesLostWithLastMachine(m, ["web", "db"], vols)).toEqual(["data", "cache", "db-credentials"]);
  });
  it("counts a machine that is not created as already gone", () => {
    const m = ms(["web", "running"], ["db", "not_created"]);
    expect(volumesLostWithLastMachine(m, ["web"], vols)).toEqual(["data", "cache", "db-credentials"]);
  });
  it("says nothing when a created machine stays, or nothing is destroyed", () => {
    const m = ms(["web", "running"], ["db", "poweroff"]);
    expect(volumesLostWithLastMachine(m, ["web"], vols)).toEqual([]);
    expect(volumesLostWithLastMachine(m, [], vols)).toEqual([]);
  });
  it("says nothing when the environment has only a plugin's data", () => {
    const m = ms(["web", "running"]);
    expect(volumesLostWithLastMachine(m, ["web"], [vols[2]!, vols[3]!])).toEqual([]);
  });
});

describe("pluginsKeepingLaunched", () => {
  const web = [{ name: "web", state: "running" }];
  const on = [{ name: "probe", enabled: true }];
  const off = [{ name: "probe", enabled: false }];
  const data = [{ source: "plugin:probe" }];
  it("names the plugins that keep a launched environment when its last machine is destroyed", () => {
    expect(pluginsKeepingLaunched({ machines: web, launched_from: "debian" }, ["web"], [], on)).toEqual(["probe"]);
    // data without the plugin on is kept just the same
    expect(pluginsKeepingLaunched({ machines: web, launched_from: "debian" }, ["web"], data, off)).toEqual(["probe"]);
    expect(pluginsKeepingLaunched({ machines: web, launched_from: "debian" }, ["web"], data, on)).toEqual(["probe"]);
  });
  it("says nothing for an ordinary environment, with no plugin, or when a created machine stays", () => {
    expect(pluginsKeepingLaunched({ machines: web }, ["web"], data, on)).toEqual([]);
    expect(
      pluginsKeepingLaunched({ machines: web, launched_from: "debian" }, ["web"], [{ source: "plugin:catalog" }], off),
    ).toEqual([]);
    const two = [...web, { name: "db", state: "running" }];
    expect(pluginsKeepingLaunched({ machines: two, launched_from: "debian" }, ["web"], data, on)).toEqual([]);
  });
});
