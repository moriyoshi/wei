import { afterEach, describe, expect, it, vi } from "vitest";
import { appRows, filterRows } from "../src/components/screen/AppLauncher";
import { channelURL, closeScreenOnExit } from "../src/api/screens";
import {
  cleanText,
  desktopEnabled,
  lacksDBus,
  localeFromLanguage,
  screenLinkState,
  screenshotName,
  splitCommand,
} from "../src/lib/screen";
import { clipboardReadAt, clipboardReadText } from "../src/lib/ai";
import type { ScreenInfo } from "../src/api/types";
import { signIn } from "./helpers";

// Hostile characters are written as code points, so this file holds none of them.
const ch = (...n: number[]) => String.fromCharCode(...n);

describe("cleanText", () => {
  it("removes controls, escapes and direction overrides, and joins whitespace", () => {
    expect(cleanText(`a${ch(7)}b${ch(0x1b)}[31mc${ch(0x202e)}d${ch(0x200b)}e${ch(0x2066)}f`)).toBe("a b [31mcdef");
    expect(cleanText(`one\n two\t\tthree${ch(0x2028)}four`)).toBe("one two threefour");
    expect(cleanText(ch(1, 2, 3))).toBe("");
    expect(cleanText(`${ch(0xfeff)}x${ch(0xad)}y${ch(0x3164)}`)).toBe("xy");
  });
  it("keeps markup as plain characters", () => {
    expect(cleanText("<img src=x onerror=alert(1)>")).toBe("<img src=x onerror=alert(1)>");
  });
  it("cuts by characters, not UTF-16 units, and says so", () => {
    const s = cleanText("N".repeat(500), 20);
    expect(Array.from(s)).toHaveLength(20);
    expect(s.endsWith("…")).toBe(true);
    const emoji = Array.from({ length: 30 }, () => String.fromCodePoint(0x1f600)).join("");
    expect(Array.from(cleanText(emoji, 10))).toHaveLength(10);
    expect(cleanText("short", 10)).toBe("short");
  });
  it("accepts only text", () => {
    expect(cleanText(undefined)).toBe("");
    expect(cleanText(42)).toBe("");
    expect(cleanText({ toString: () => "x" })).toBe("");
  });
  it("does not walk a huge string", () => {
    const t = performance.now();
    expect(Array.from(cleanText("x".repeat(5_000_000), 80))).toHaveLength(80);
    expect(performance.now() - t).toBeLessThan(500);
  });
});

describe("splitCommand", () => {
  it("splits on blanks and keeps quoted text together", () => {
    expect(splitCommand('foot -T "my terminal" --server').args).toEqual(["foot", "-T", "my terminal", "--server"]);
    expect(splitCommand("a 'b  c' d").args).toEqual(["a", "b  c", "d"]);
    expect(splitCommand("a\\ b c").args).toEqual(["a b", "c"]);
    expect(splitCommand('say "he said \\"hi\\""').args).toEqual(["say", 'he said "hi"']);
    expect(splitCommand('x ""').args).toEqual(["x", ""]);
  });
  it("does not run a shell: pipes and variables are plain arguments", () => {
    expect(splitCommand("ls | wc $HOME").args).toEqual(["ls", "|", "wc", "$HOME"]);
  });
  it("names what is wrong", () => {
    expect(splitCommand("   ").error).toBe("Give a command to run.");
    expect(splitCommand('a "b').error).toBe("A double quote isn't closed.");
    expect(splitCommand("a 'b").error).toBe("A single quote isn't closed.");
    expect(splitCommand(Array.from({ length: 65 }, () => "a").join(" ")).error).toBe(
      "A command can have at most 64 arguments.",
    );
    expect(splitCommand(`a ${"b".repeat(4097)}`).error).toBe("An argument can be at most 4096 characters.");
    expect(splitCommand(Array.from({ length: 64 }, () => "a").join(" ")).error).toBeUndefined();
  });
});

const kinds = (c: Partial<ScreenInfo>, d: Partial<ScreenInfo>): ScreenInfo[] => [
  { kind: "console", available: false, windows: false, ...c },
  { kind: "desktop", available: false, windows: false, ...d },
];

describe("screenLinkState", () => {
  it("is hidden for a machine that doesn't run, or before the list is known", () => {
    expect(screenLinkState({ state: "poweroff" }, kinds({}, { available: true }))).toEqual({ show: false });
    expect(screenLinkState({ state: "running" }, undefined)).toEqual({ show: false });
  });
  it("is on when either screen is available", () => {
    expect(screenLinkState({ state: "running" }, kinds({}, { available: true }))).toEqual({
      show: true,
      enabled: true,
    });
  });
  it("is off with the first reason, cleaned, when none is", () => {
    const s = screenLinkState(
      { state: "running" },
      kinds({ reason: `A ${ch(0x202e)}reason${ch(7)}` }, { reason: "other" }),
    );
    expect(s).toEqual({ show: true, enabled: false, reason: "A reason" });
    expect(screenLinkState({ state: "running" }, kinds({}, {}))).toEqual({
      show: true,
      enabled: false,
      reason: "Neither screen is available.",
    });
  });
});

describe("apps", () => {
  const apps = [
    { id: "b.desktop", name: "Browser", comment: "Browse the web" },
    { id: "a.desktop", name: "Calculator" },
    { id: "c.desktop", name: ch(1, 2), comment: "N".repeat(900) },
    { id: "", name: "No id" },
    { id: "x".repeat(201), name: "Long id" },
  ];
  it("drops apps without a usable id, cleans and shortens names and comments, and sorts", () => {
    const rows = appRows(apps);
    expect(rows.map((r) => r.name)).toEqual(["Browser", "c.desktop", "Calculator"].sort((a, b) => a.localeCompare(b)));
    expect(rows.find((r) => r.app.id === "c.desktop")!.comment.length).toBeLessThanOrEqual(120);
  });
  it("searches names and comments, ignoring case", () => {
    const rows = appRows(apps);
    expect(filterRows(rows, "BROW").map((r) => r.app.id)).toEqual(["b.desktop"]);
    expect(filterRows(rows, "web").map((r) => r.app.id)).toEqual(["b.desktop"]);
    expect(filterRows(rows, "  ")).toHaveLength(3);
    expect(filterRows(rows, "zzz")).toEqual([]);
  });
});

describe("screenshotName", () => {
  it("names the machine, the kind and the time, with nothing a file system dislikes", () => {
    expect(screenshotName("web", "desktop", new Date(2026, 0, 2, 3, 4, 5))).toBe("web-desktop-20260102-030405.png");
    expect(screenshotName("a/b c", "console", new Date(2026, 11, 31, 23, 59, 59))).toBe(
      "a_b_c-console-20261231-235959.png",
    );
  });
});

describe("session requests", () => {
  afterEach(() => vi.unstubAllGlobals());
  it("puts the ticket in the channel address, encoded", () => {
    expect(channelURL("a b", "m", { id: "0".repeat(32), ticket: "t/+=" })).toBe(
      `/wei/1.0/environments/a%20b/machines/m/screens/${"0".repeat(32)}/channel?ticket=t%2F%2B%3D`,
    );
  });
  it("closes on the way out with a request that survives the page", async () => {
    await signIn();
    const f = vi.fn(async () => new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", f);
    closeScreenOnExit("e", "m", "abc");
    expect(f).toHaveBeenCalledTimes(1);
    const [url, init] = f.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe("/wei/1.0/environments/e/machines/m/screens/abc");
    expect(init.method).toBe("DELETE");
    expect(init.keepalive).toBe(true);
    expect((init.headers as Record<string, string>).Authorization).toMatch(/^Bearer /);
  });
});

describe("localeFromLanguage", () => {
  it("turns a language with a region into a locale, and says nothing for one without", () => {
    expect(localeFromLanguage("ja-JP")).toBe("ja_JP.UTF-8");
    expect(localeFromLanguage("en-us")).toBe("en_US.UTF-8");
    expect(localeFromLanguage("pt_BR")).toBe("pt_BR.UTF-8");
    expect(localeFromLanguage("de-DE-u-co-phonebk")).toBe("de_DE.UTF-8");
    expect(localeFromLanguage("en")).toBeUndefined();
    expect(localeFromLanguage("zh-Hant")).toBeUndefined();
    expect(localeFromLanguage("")).toBeUndefined();
    expect(localeFromLanguage(undefined)).toBeUndefined();
  });
  it("only ever gives what the API accepts", () => {
    for (const l of ["ja-JP", "es-419", "fr-CA"]) expect(localeFromLanguage(l)).toMatch(/^[A-Za-z0-9_.@-]{1,64}$/);
  });
});

describe("what the desktop reports about itself", () => {
  it("knows when D-Bus is missing", () => {
    expect(lacksDBus({ missing: ["dbus"] })).toBe(true);
    expect(lacksDBus({ missing: [] })).toBe(false);
    expect(lacksDBus({})).toBe(false);
    expect(lacksDBus(undefined)).toBe(false);
  });
  it("says a desktop is enabled by what the daemon says, and by it running when the daemon says nothing", () => {
    expect(desktopEnabled({ enabled: true })).toBe(true);
    expect(desktopEnabled({ enabled: false, running: true })).toBe(false);
    expect(desktopEnabled({ running: true })).toBe(true);
    expect(desktopEnabled({})).toBe(false);
  });
});

import { stageSize } from "../src/lib/screen";
import { wantedGuestSize } from "../src/screen/geometry";
describe("stageSize", () => {
  it("is the viewer's own formula for the box: its size, even", () => {
    expect(stageSize(1000, 628)).toEqual({ width: 1000, height: 628 });
    expect(stageSize(1201, 767.9)).toEqual({ width: 1200, height: 766 });
    expect(stageSize(900.7, 489.99999999999994)).toEqual({ width: 900, height: 488 });
  });
  it("agrees with what the viewer asks for the same box (one formula)", () => {
    for (const [w, h] of [
      [1000, 628],
      [1201, 767.9],
      [2200.4, 900.2],
      [640, 480],
      [1366, 650],
      [390, 444],
      [300, 150],
    ] as const) {
      const want = wantedGuestSize(w, h);
      expect(stageSize(w, h)).toEqual({ width: want.w, height: want.h });
    }
  });
  it("caps at the API's limit", () => {
    expect(stageSize(20000, 900)?.width).toBe(8192);
  });
  it("asks for what is there, down to 320 by 200, and for the minimum of a dimension under it", () => {
    expect(stageSize(600, 900)).toEqual({ width: 600, height: 900 });
    expect(stageSize(1000, 420)).toEqual({ width: 1000, height: 420 });
    expect(stageSize(1366, 650)).toEqual({ width: 1366, height: 650 });
    expect(stageSize(390, 445)).toEqual({ width: 390, height: 444 });
    expect(stageSize(300, 150)).toEqual({ width: 320, height: 200 });
  });
  it("is undefined when there is no area: a hidden tab has no width", () => {
    expect(stageSize(0, 900)).toBeUndefined();
    expect(stageSize(900, 0)).toBeUndefined();
  });
});

describe("clipboardReadText", () => {
  const now = Date.parse("2026-01-01T12:00:00Z");
  const ago = (ms: number) => new Date(now - ms).toISOString();
  it("is empty until the client has read the clipboard", () => {
    expect(clipboardReadText(undefined, now)).toBe("");
    expect(clipboardReadAt({ id: "scr_x" })).toBeUndefined();
  });
  it("says how long ago, in the unit that fits", () => {
    expect(clipboardReadText(ago(2_000), now)).toBe("read the clipboard just now");
    expect(clipboardReadText(ago(30_000), now)).toBe("read the clipboard 30 seconds ago");
    expect(clipboardReadText(ago(60_000), now)).toBe("read the clipboard 1 minute ago");
    expect(clipboardReadText(ago(2 * 60_000), now)).toBe("read the clipboard 2 minutes ago");
    expect(clipboardReadText(ago(3 * 3600_000), now)).toBe("read the clipboard 3 hours ago");
    expect(clipboardReadText(ago(2 * 86400_000), now)).toBe("read the clipboard 2 days ago");
  });
  it("takes only a time from the daemon: anything else is not shown", () => {
    expect(clipboardReadAt({ id: "x", clipboard_read_at: "yesterday-ish" } as never)).toBeUndefined();
    expect(clipboardReadAt({ id: "x", clipboard_read_at: { text: "secret" } } as never)).toBeUndefined();
    expect(clipboardReadAt({ id: "x", clipboard_read_at: ago(0) } as never)).toBe(ago(0));
  });
});
