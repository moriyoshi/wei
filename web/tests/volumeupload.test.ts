import { describe, expect, it } from "vitest";
import {
  fromFileList,
  requestFiles,
  review,
  walkEntries,
  WALK_LIMIT,
  type Candidate,
  type FsEntry,
} from "../src/lib/volumeUpload";

// A folder as the browser's File and Directory Entries API gives it: a reader that hands the children in batches of two, and an empty batch at the end.
const file = (name: string, content = "x", type = ""): File => new File([content], name, { type });
const fe = (name: string, f = file(name)): FsEntry => ({
  isFile: true,
  isDirectory: false,
  name,
  file: (ok) => ok(f),
});
const de = (name: string, kids: FsEntry[]): FsEntry => ({
  isFile: false,
  isDirectory: true,
  name,
  createReader: () => {
    let at = 0;
    return {
      readEntries: (ok) => {
        const batch = kids.slice(at, at + 2);
        at += 2;
        ok(batch);
      },
    };
  },
});
const cand = (name: string, size = 1, depth = 0, path = name): Candidate => ({
  name,
  path,
  depth,
  size,
  file: new File([new Uint8Array(0)], name),
});

describe("walking the entries of a dropped folder", () => {
  it("reads every batch, gives the files at the top depth 0 and each subfolder one more", async () => {
    const dir = de("conf", [
      fe("a.yml"),
      fe("b.yml"),
      fe("c.yml"),
      de("sub", [fe("d.yml"), de("deep", [fe("e.yml")])]),
    ]);
    const { files, truncated } = await walkEntries([dir]);
    expect(truncated).toBe(false);
    expect(files.map((f) => [f.path, f.depth])).toEqual([
      ["conf/a.yml", 0],
      ["conf/b.yml", 0],
      ["conf/c.yml", 0],
      ["conf/sub/d.yml", 1],
      ["conf/sub/deep/e.yml", 2],
    ]);
    expect(files.map((f) => f.name)).toEqual(["a.yml", "b.yml", "c.yml", "d.yml", "e.yml"]);
  });

  it("takes dropped files and folders together, and stops at the limit, saying so", async () => {
    const one = await walkEntries([fe("x.txt"), de("d", [fe("y.txt")])]);
    expect(one.files.map((f) => [f.path, f.depth])).toEqual([
      ["x.txt", 0],
      ["d/y.txt", 0],
    ]);
    const many = de(
      "big",
      Array.from({ length: WALK_LIMIT + 10 }, (_, i) => fe(`f${i}`)),
    );
    const r = await walkEntries([many]);
    expect(r.files).toHaveLength(WALK_LIMIT);
    expect(r.truncated).toBe(true);
  });

  it("gives the depth of a file input's files from the path below the chosen folder", () => {
    const f = (rel: string) => {
      const x = file(rel.split("/").pop()!);
      Object.defineProperty(x, "webkitRelativePath", { value: rel });
      return x;
    };
    const got = fromFileList([f("conf/a.yml"), f("conf/sub/b.yml"), file("loose.txt")]);
    expect(got.map((c) => [c.path, c.depth])).toEqual([
      ["conf/a.yml", 0],
      ["conf/sub/b.yml", 1],
      ["loose.txt", 0],
    ]);
  });
});

describe("reviewing an upload", () => {
  it("says add or replace by what the volume holds, and takes a clean selection whole", () => {
    const r = review([cand("app.yml"), cand("new.yml")], "config", [{ key: "app.yml", size_bytes: 3 }]);
    expect(r.rows.map((x) => [x.key, x.action, x.refused])).toEqual([
      ["app.yml", "replace", undefined],
      ["new.yml", "add", undefined],
    ]);
    expect(r.problems).toEqual([]);
    expect(r.ok).toHaveLength(2);
  });

  it("refuses a file in a subfolder naming its path, a dotfile, a bad name, a big file and a secret-like name of a config volume", () => {
    const r = review(
      [
        cand("b.yml", 1, 1, "conf/sub/b.yml"),
        cand(".env"),
        cand("a:b.txt"),
        cand("huge.bin", (1 << 20) + 1),
        cand("db_password"),
        cand("tls.key"),
        cand("ok.yml"),
      ],
      "config",
      [],
    );
    const why = Object.fromEntries(r.rows.map((x) => [x.key, x.refused]));
    expect(why["b.yml"]).toMatch(/In a subfolder \(conf\/sub\/b\.yml\).*flat names/);
    expect(why[".env"]).toMatch(/starts with a dot/);
    expect(why["a:b.txt"]).toMatch(/The name contains :, which Windows does not allow/);
    expect(why["huge.bin"]).toMatch(/Too big.*1 MiB/);
    expect(why["db_password"]).toMatch(/Looks like the name of a secret \(password\)/);
    expect(why["tls.key"]).toMatch(/secret/);
    expect(why["ok.yml"]).toBeUndefined();
    expect(r.ok.map((x) => x.key)).toEqual(["ok.yml"]);
  });

  it("takes a secret-like name for a secret volume, and a name that is listed twice only once", () => {
    const r = review([cand("db_password"), cand("a", 1, 0, "one/a"), cand("a", 1, 0, "two/a")], "secret", []);
    expect(r.rows.map((x) => x.refused)).toEqual([
      undefined,
      undefined,
      expect.stringMatching(/^The same name as one\/a/),
    ]);
  });

  it("takes a Japanese name with spaces and parentheses, as the daemon does, and stores it composed", () => {
    const jp = "レコーディング (2).m4a";
    const r = review([cand(jp), cand("e\u0301cole 1.txt"), cand("party \u{1F389}.txt")], "config", [
      { key: "\u00e9cole 1.txt", size_bytes: 1 },
    ]);
    expect(r.rows.map((x) => [x.key, x.action, x.refused])).toEqual([
      [jp, "add", undefined],
      ["\u00e9cole 1.txt", "replace", undefined],
      ["party \u{1F389}.txt", "add", undefined],
    ]);
    expect(r.ok).toHaveLength(3);
  });

  it("names the part that is wrong in a name, and refuses names that differ in case only", () => {
    const r = review(
      [
        cand("evil\u202Etxt"),
        cand("con.txt"),
        cand("trailing."),
        cand(" lead"),
        cand("a\u200Bb"),
        cand("x".repeat(256)),
        cand("Readme.md"),
        cand("README.MD"),
        cand("Notes.txt"),
      ],
      "config",
      [{ key: "notes.txt", size_bytes: 1 }],
    );
    expect(r.rows.map((x) => x.refused)).toEqual([
      expect.stringMatching(/invisible format character U\+202E/),
      expect.stringMatching(/Windows device CON/),
      expect.stringMatching(/ends with a dot/),
      expect.stringMatching(/starts with a space/),
      expect.stringMatching(/invisible format character U\+200B/),
      expect.stringMatching(/256 bytes.*at most 255/),
      undefined,
      expect.stringMatching(/The same name as Readme\.md.*case/),
      expect.stringMatching(/file named notes\.txt.*apart from case/),
    ]);
  });

  it("writes out what can't be seen in a refused name, so a right-to-left override can't reorder the row", () => {
    const r = review([cand("evil\u202Etxt.exe"), cand("a\u200Bb")], "config", []);
    expect(r.rows.map((x) => x.key)).toEqual(["evil<U+202E>txt.exe", "a<U+200B>b"]);
    expect(r.ok).toEqual([]);
  });

  it("counts the files together with what the volume holds: too many files, too many bytes, and nothing at all", () => {
    const have = Array.from({ length: 120 }, (_, i) => ({ key: `k${i}`, size_bytes: 1 }));
    const few = review(
      Array.from({ length: 10 }, (_, i) => cand(`n${i}`)),
      "config",
      have,
    );
    expect(few.problems[0]).toMatch(/130 files; it holds at most 128/);
    // a replaced key is not counted twice
    expect(review([cand("k0")], "config", have).problems).toEqual([]);
    const heavy = review([cand("a", 1 << 20), cand("b", 1 << 20), cand("c", 1 << 20), cand("d", 1 << 20)], "config", [
      { key: "old", size_bytes: 1 },
    ]);
    expect(heavy.problems[0]).toMatch(/in all.*4194304 bytes \(4 MiB\)/);
    expect(review([], "config", []).problems[0]).toMatch(/no files/);
  });
});

describe("the request", () => {
  it("sends text as text and anything else as base64, key by key", async () => {
    const text = new File(["hello"], "t.txt");
    const bin = new File([new Uint8Array([0xff, 0xfe, 0x00])], "b.bin");
    const rows = review(
      [
        { name: "t.txt", path: "t.txt", depth: 0, size: text.size, file: text },
        { name: "b.bin", path: "b.bin", depth: 0, size: bin.size, file: bin },
      ],
      "secret",
      [],
    ).ok;
    expect(await requestFiles(rows)).toEqual([
      { key: "t.txt", content: "hello" },
      { key: "b.bin", content_base64: "//4A" },
    ]);
  });
});
