import { describe, expect, it } from "vitest";
import type { DesktopWindow } from "../src/api/types";
import { appNames, closeNote, cleanOutput, focusedRow, launchNote, windowTree } from "../src/lib/windows";

const w = (id: number, o: Partial<DesktopWindow> = {}): DesktopWindow => ({
  id,
  x: 0,
  y: 0,
  width: 100,
  height: 100,
  ...o,
});
const names = appNames([
  { id: "foot.desktop", name: "Terminal" },
  { id: "firefox.desktop", name: "Web Browser" },
]);

describe("windowTree", () => {
  it("keeps a window in its place when another is raised: the order is by window id, not by stacking", () => {
    const stacking = [w(3, { title: "c" }), w(1, { title: "a" }), w(2, { title: "b" })]; // the daemon's order: lowest first
    const again = [w(1, { title: "a" }), w(2, { title: "b" }), w(3, { title: "c" })]; // after the first was raised
    expect(windowTree(stacking, names).rows.map((r) => r.id)).toEqual([1, 2, 3]);
    expect(windowTree(again, names).rows.map((r) => r.id)).toEqual([1, 2, 3]);
  });

  it("shows a dialog under its window, and a dialog whose window is not listed by itself", () => {
    const t = windowTree(
      [
        w(1, { title: "Editor" }),
        w(2, { parent_id: 1, modal: true, title: "Save changes?" }),
        w(3, { parent_id: 2, title: "Really?" }),
        w(4, { parent_id: 99, title: "Orphan" }),
      ],
      names,
    );
    expect(t.rows.map((r) => r.id)).toEqual([1, 4]);
    expect(t.rows[0]!.children.map((r) => r.id)).toEqual([2]);
    expect(t.rows[0]!.children[0]!.modal).toBe(true);
    expect(t.rows[0]!.children[0]!.children.map((r) => r.id)).toEqual([3]);
    expect(t.shown).toBe(4);
  });

  it("is not caught by a window that is its own parent, or by parents that point at each other", () => {
    const t = windowTree([w(1, { parent_id: 1 }), w(2, { parent_id: 3 }), w(3, { parent_id: 2 })], names);
    // 2 and 3 are each other's child: both are listed once, under whichever comes first
    expect(t.shown).toBe(3);
    const all: number[] = [];
    const walk = (rs: typeof t.rows) => rs.forEach((r) => (all.push(r.id), walk(r.children)));
    walk(t.rows);
    expect(new Set(all).size).toBe(all.length);
  });

  it("names the application from the menu, else from what the window says, else from its process", () => {
    const t = windowTree(
      [
        w(1, { app: "firefox.desktop", title: "Home" }),
        w(2, { app_id: "org.gnome.Calculator", title: "Calc" }),
        w(3, { process: "xterm", title: "x" }),
        w(4),
      ],
      names,
    );
    expect(t.rows.map((r) => r.app)).toEqual(["Web Browser", "org.gnome.Calculator", "xterm", "Program"]);
    expect(t.rows[0]!.label).toBe("Web Browser: Home");
    expect(t.rows[3]!.label).toBe("Program");
  });

  it("marks the window that has the keyboard, wherever it is", () => {
    const t = windowTree([w(1), w(2, { parent_id: 1, focused: true })], names);
    expect(focusedRow(t.rows)?.id).toBe(2);
  });

  it("treats titles as untrusted text: no controls, no bidirectional overrides, no markup run, cut short", () => {
    const evil = "<img src=x onerror=alert(1)>‮elif.txt\u0007\u001b[31mred" + "N".repeat(500);
    const r = windowTree([w(1, { title: evil, app_id: "A".repeat(500) })], names).rows[0]!;
    expect(r.title).not.toMatch(/[‮\u0007\u001b]/);
    expect(Array.from(r.title).length).toBeLessThanOrEqual(80);
    expect(Array.from(r.app).length).toBeLessThanOrEqual(40);
    expect(r.title.startsWith("<img src=x onerror=alert(1)>")).toBe(true); // text, kept as text: Solid never makes markup of it
  });

  it("lists at most so many windows and says how many it left out", () => {
    const many = Array.from({ length: 130 }, (_, i) => w(i + 1));
    const t = windowTree(many, names);
    expect(t.rows.length).toBe(100);
    expect(t.hidden).toBe(30);
  });

  it("ignores a window without a usable id", () => {
    expect(windowTree([w(0), w(-3), w(1.5 as number), w(7)], names).rows.map((r) => r.id)).toEqual([7]);
  });
});

describe("launchNote", () => {
  it("says what happened for each outcome", () => {
    expect(launchNote({ outcome: "window", running: true }, "Terminal")).toEqual({
      tone: "info",
      text: "Terminal opened a window.",
    });
    expect(launchNote({ outcome: "existing", running: true }, "Terminal").text).toBe(
      "Terminal was already open: its window is shown.",
    );
    const n = launchNote({ outcome: "nothing", running: true }, "Terminal");
    expect(n.tone).toBe("warn");
    expect(n.text).toMatch(/No window appeared for Terminal/);
    expect(n.text).toMatch(/asking something/);
    expect(n.text).toMatch(/not started again/);
  });

  it("gives the status and the start of the output of a program that ended, as clean text", () => {
    const n = launchNote(
      {
        outcome: "exited",
        running: false,
        exited: true,
        exit_code: 1,
        output: "false: it was told to fail\n‮\u0007evil\n",
      },
      "false",
    );
    expect(n.text).toBe("false ended with status 1 before it showed a window.");
    expect(n.output).toBe("false: it was told to fail\nevil");
  });

  it("names the signal that ended a program", () => {
    expect(launchNote({ outcome: "exited", running: false, signal: "SIGSEGV" }, "x").text).toBe(
      "x was ended by SIGSEGV before it showed a window.",
    );
  });
});

describe("closeNote", () => {
  it("is silent when the window closed, and says the program may be asking something otherwise, without repeating the request", () => {
    expect(closeNote({ outcome: "closed" }, "Editor")).toBeUndefined();
    expect(closeNote({ outcome: "dialog" }, "Editor")!.text).toMatch(/Editor may be asking something/);
    expect(closeNote({ outcome: "dialog" }, "Editor")!.text).toMatch(/not repeated/);
    expect(closeNote({ outcome: "nothing" }, "Editor")!.text).toMatch(/may be asking something or busy/);
    expect(closeNote({ outcome: "nothing" }, "Editor")!.text).toMatch(/not repeated/);
  });
});

describe("cleanOutput", () => {
  it("keeps a few short lines", () => {
    expect(cleanOutput(Array.from({ length: 20 }, (_, i) => `line ${i}`).join("\n")).split("\n")).toHaveLength(6);
    expect(cleanOutput("x".repeat(1000)).length).toBeLessThanOrEqual(120);
    expect(cleanOutput(undefined)).toBe("");
  });
});
