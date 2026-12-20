import { beforeEach, describe, expect, it } from "vitest";
import type { WebTerminal } from "../src/api/types";
import {
  DEFAULT_KEEP_MINUTES,
  endedWords,
  exitWords,
  keptHint,
  parseControl,
  pickUp,
  rememberedSession,
  rememberSession,
  retryDelay,
} from "../src/lib/webterminal";

const T = (o: Partial<WebTerminal>): WebTerminal => ({
  id: "wterm_" + "a".repeat(16),
  environment: "shop",
  machine: "web",
  state: "running",
  cols: 80,
  rows: 24,
  created_at: "2026-01-01T00:00:00Z",
  last_used_at: "2026-01-01T00:00:00Z",
  viewers: 0,
  full_screen: false,
  ...o,
});

describe("the kept terminal's words", () => {
  it("says how long a shell is kept, with the daemon's time when it has shown it", () => {
    expect(keptHint(undefined)).toContain(
      `kept on the machine for ${DEFAULT_KEEP_MINUTES} minutes after you leave this page (unless the daemon is set otherwise)`,
    );
    expect(keptHint(3)).toContain("kept on the machine for 3 minutes after you leave this page, with what it printed");
    expect(keptHint(3)).not.toContain("unless");
    expect(keptHint(1)).toContain("for 1 minute after");
    expect(keptHint(0)).toContain("unless the daemon is set otherwise");
  });
  it("gives the reasons in words, and passes an unknown one on as text", () => {
    expect(endedWords("ended by a person")).toBe("This session was ended by a person.");
    expect(endedWords("the machine stopped")).toBe("The machine stopped, which ends the shells in it.");
    expect(endedWords("the daemon is stopping")).toBe("The daemon was stopped, which ends the shells it keeps.");
    expect(endedWords("nobody came back in 10 minutes")).toBe(
      "Nobody came back within 10 minutes, so the shell was ended.",
    );
    expect(endedWords("nobody came back in 1 minute")).toBe(
      "Nobody came back within 1 minute, so the shell was ended.",
    );
    expect(endedWords("something new")).toBe("This session ended: something new.");
    expect(endedWords(undefined)).toBe("This session ended.");
    expect(exitWords(0)).toBe("The shell exited with status 0.");
    expect(exitWords(130)).toBe("The shell exited with status 130.");
  });
});

describe("the attach WebSocket's text messages", () => {
  it("knows the five of the contract", () => {
    expect(parseControl('{"viewers":2}')).toEqual({ viewers: 2 });
    expect(parseControl('{"size":{"cols":100,"rows":30}}')).toEqual({ size: { cols: 100, rows: 30 } });
    expect(parseControl('{"lost":512}')).toEqual({ lost: 512 });
    expect(parseControl('{"exit":0}')).toEqual({ exit: 0 });
    expect(parseControl('{"ended":"the machine stopped"}')).toEqual({ ended: "the machine stopped" });
  });
  it("ignores what it doesn't know, or can't read", () => {
    for (const bad of [
      "",
      "nope",
      "null",
      "[]",
      '{"viewers":"2"}',
      '{"size":{"cols":1}}',
      '{"other":1}',
      '{"exit":"x"}',
    ])
      expect(parseControl(bad), bad).toBeUndefined();
  });
});

describe("sessions to pick up", () => {
  it("lists the running ones other than this one", () => {
    const a = T({ id: "wterm_" + "a".repeat(16) });
    const b = T({ id: "wterm_" + "b".repeat(16) });
    const c = T({ id: "wterm_" + "c".repeat(16), state: "exited", exit_code: 0 });
    expect(pickUp([a, b, c], a.id)).toEqual([b]);
    expect(pickUp([a], a.id)).toEqual([]);
    expect(pickUp(undefined, a.id)).toEqual([]);
    expect(pickUp([a, b], undefined)).toEqual([a, b]);
  });
});

describe("what a tab remembers", () => {
  beforeEach(() => sessionStorage.clear());
  it("keeps one session per machine, and forgets it", () => {
    rememberSession("shop", "web", "wterm_x");
    rememberSession("shop", "db", "wterm_y");
    expect(rememberedSession("shop", "web")).toBe("wterm_x");
    expect(rememberedSession("shop", "db")).toBe("wterm_y");
    rememberSession("shop", "web", undefined);
    expect(rememberedSession("shop", "web")).toBeUndefined();
    expect(rememberedSession("shop", "db")).toBe("wterm_y");
  });
});

describe("reattaching", () => {
  it("backs off and gives up", () => {
    expect([0, 1, 2, 3, 4].map(retryDelay)).toEqual([500, 1000, 2000, 4000, 8000]);
    expect(retryDelay(5)).toBeUndefined();
  });
});
