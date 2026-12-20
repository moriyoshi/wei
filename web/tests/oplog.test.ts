import { describe, expect, it } from "vitest";
import { labelWidth, MAX_ENTRIES, OperationLog, renderEntry, visible } from "../src/lib/oplog";
import type { OperationEvent } from "../src/api/types";

const t = "2026-01-01T00:00:00Z";
const b64 = (b: Uint8Array | string) => Buffer.from(b).toString("base64");
const out = (
  machine: string,
  data: string | Uint8Array,
  stream: "stdout" | "stderr" = "stdout",
  provisioner = "p",
): OperationEvent => ({
  kind: "output",
  time: t,
  machine,
  provisioner,
  stream,
  data: b64(data),
});
const lines = (l: OperationLog) => l.entries.filter((e) => e.kind === "output").map((e) => e.plain);

describe("OperationLog output", () => {
  it("rebuilds lines split across events", () => {
    const l = new OperationLog();
    l.ingest(out("web", "hel"));
    l.ingest(out("web", "lo\nwor"));
    l.ingest(out("web", "ld\n"));
    expect(lines(l)).toEqual(["hello", "world"]);
  });

  it("keeps a UTF-8 character split across events", () => {
    const bytes = new TextEncoder().encode("café 日本語 🎉\n");
    const l = new OperationLog();
    for (const byte of bytes) l.ingest(out("web", new Uint8Array([byte])));
    expect(lines(l)).toEqual(["café 日本語 🎉"]);
  });

  it("keeps output of different machines and streams apart", () => {
    const l = new OperationLog();
    l.ingest(out("web", "a"));
    l.ingest(out("db", "x\n"));
    l.ingest(out("web", "b\n"));
    l.ingest(out("web", "err\n", "stderr"));
    expect(l.entries.map((e) => [e.machine, e.plain, e.stream])).toEqual([
      ["db", "x", "stdout"],
      ["web", "ab", "stdout"],
      ["web", "err", "stderr"],
    ]);
  });

  it("flushes a partial line when the operation is done", () => {
    const l = new OperationLog();
    l.ingest(out("web", "no newline"));
    l.ingest({ kind: "done", time: t, operation: { id: "1", action: "up", status: "succeeded", created_at: t } });
    expect(lines(l)).toEqual(["no newline"]);
    expect(l.entries.at(-1)?.kind).toBe("done");
  });

  it("shows only what a terminal would show after carriage returns", () => {
    const l = new OperationLog();
    l.ingest(out("web", "  10%\r  50%\r100%\r\n"));
    expect(lines(l)).toEqual(["100%"]);
  });

  it("carries colour across lines of one stream only", () => {
    const l = new OperationLog();
    l.ingest(out("web", "\x1b[32mgreen\nstill\n"));
    l.ingest(out("db", "plain\n"));
    const [a, b, c] = l.entries;
    expect(a?.text.startsWith("\x1b[32m")).toBe(true);
    expect(b?.text.startsWith("\x1b[32m")).toBe(true);
    expect(c?.text.startsWith("\x1b")).toBe(false);
  });

  it("neutralises hostile output", () => {
    const l = new OperationLog();
    l.ingest(out("web", "<img src=x onerror=1>\n\x1b]52;c;AAAA\x07\x1b]8;;https://e/\x07link\x1b]8;;\x07\x1b[2J\n"));
    expect(l.entries[0]?.text).toBe("<img src=x onerror=1>");
    expect(l.entries[1]?.text).toBe("link");
  });

  it("ignores data that isn't base64", () => {
    const l = new OperationLog();
    expect(() =>
      l.ingest({ kind: "output", time: t, machine: "web", provisioner: "p", stream: "stdout", data: "***" }),
    ).not.toThrow();
    expect(l.entries).toHaveLength(0);
  });

  it("splits a very long line instead of holding it forever", () => {
    const l = new OperationLog();
    l.ingest(out("web", "x".repeat(70_000)));
    expect(l.entries.length).toBe(1);
  });

  it("drops the oldest entries past the cap and says how many", () => {
    const l = new OperationLog();
    const big = "a\n".repeat(MAX_ENTRIES + 10);
    l.ingest(out("web", big));
    expect(l.entries.length).toBeLessThanOrEqual(MAX_ENTRIES);
    expect(l.dropped).toBeGreaterThan(0);
  });
});

describe("OperationLog steps and progress", () => {
  it("records steps with their machine and tracks machines", () => {
    const l = new OperationLog();
    l.ingest({ kind: "step", time: t, machine: "web", message: "Starting" });
    expect(l.entries[0]).toMatchObject({ kind: "step", machine: "web", plain: "> Starting" });
    expect([...l.machines]).toEqual(["web"]);
  });

  it("logs a progress line when the message changes or reaches 100, and keeps the latest value", () => {
    const l = new OperationLog();
    for (const p of [0, 10, 20])
      l.ingest({ kind: "progress", time: t, machine: "web", message: "Downloading", percent: p });
    expect(l.entries).toHaveLength(1);
    expect(l.progress.get("web")).toEqual({ message: "Downloading", percent: 20 });
    l.ingest({ kind: "progress", time: t, machine: "web", message: "Downloading", percent: 100 });
    expect(l.entries).toHaveLength(2);
  });

  it("clears progress and reports the end state on done", () => {
    const l = new OperationLog();
    l.ingest({ kind: "progress", time: t, message: "x", percent: 5 });
    l.ingest({
      kind: "done",
      time: t,
      operation: { id: "1", action: "up", status: "failed", error: "boom", created_at: t },
    });
    expect(l.progress.size).toBe(0);
    expect(l.entries.at(-1)?.plain).toBe("!! up failed: boom");
  });

  it("treats step messages as text", () => {
    const l = new OperationLog();
    l.ingest({ kind: "step", time: t, machine: "web", message: "<b>bold</b>\x1b]52;c;x\x07" });
    expect(l.entries[0]?.plain).toBe("> <b>bold</b>");
  });
});

describe("rendering per machine", () => {
  it("adds labels and filters by machine", () => {
    const l = new OperationLog();
    l.ingest(out("web", "a\n"));
    l.ingest(out("db", "b\n"));
    const o = { labels: true, only: undefined, labelWidth: labelWidth(l.machines) };
    expect(l.entries.map((e) => renderEntry(e, o).plain)).toEqual(["web | a", "db  | b"]);
    expect(l.entries.filter((e) => visible(e, { ...o, only: "db" })).map((e) => e.plain)).toEqual(["b"]);
  });

  it("marks stderr in the gutter", () => {
    const l = new OperationLog();
    l.ingest(out("web", "oops\n", "stderr"));
    expect(renderEntry(l.entries[0]!, { labels: true, labelWidth: 3 }).plain).toBe("web ! oops");
  });

  it("sanitises machine names used as labels", () => {
    const l = new OperationLog();
    l.ingest(out("we\x1b[2Jb", "a\n"));
    expect(renderEntry(l.entries[0]!, { labels: true, labelWidth: 3 }).text).not.toContain("[2J");
  });
});
