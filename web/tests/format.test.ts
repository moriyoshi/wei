import { afterEach, describe, expect, it, vi } from "vitest";
import { followDownload, saveBlob } from "../src/lib/download";
import {
  absoluteTime,
  bytes,
  clock,
  decodeParam,
  duration,
  isTime,
  num,
  relativeTime,
  shortID,
} from "../src/lib/format";
import { count, plural } from "../src/lib/words";
import { valueText } from "../src/lib/usage";
import { HM } from "./clock";

describe("bytes", () => {
  it("uses binary units, one decimal under 100 and none for bytes", () => {
    expect(bytes(0)).toBe("0 B");
    expect(bytes(1023)).toBe("1023 B");
    expect(bytes(1024)).toBe("1.0 KiB");
    expect(bytes(1536)).toBe("1.5 KiB");
    expect(bytes(100 * 1024)).toBe("100 KiB");
    expect(bytes(5 * 1024 ** 3)).toBe("5.0 GiB");
    expect(bytes(3 * 1024 ** 5)).toBe("3072 TiB");
  });
  it("says unknown for what is not a figure", () => {
    expect(bytes(undefined)).toBe("unknown");
    expect(bytes(Number.NaN)).toBe("unknown");
    expect(bytes(Infinity)).toBe("unknown");
  });
  it("is the byte branch of a usage figure", () => {
    for (const v of [0, 1, 999, 1024, 1536, 52_428_800, 3 * 1024 ** 3, 7 * 1024 ** 4]) {
      expect(valueText("bytes", v)).toBe(bytes(v));
      expect(valueText("rate", v)).toBe(`${bytes(v)}/s`);
    }
    expect(valueText("bytes", -5)).toBe("0 B");
  });
});

describe("num", () => {
  it("puts thousands separators in, whatever the browser's language", () => {
    expect(num(0)).toBe("0");
    expect(num(999)).toBe("999");
    expect(num(1000)).toBe("1,000");
    expect(num(1234567)).toBe("1,234,567");
  });
});

describe("plural and count", () => {
  it("picks the word for one and the word for the rest", () => {
    expect(plural(1, "line")).toBe("line");
    expect(plural(0, "line")).toBe("lines");
    expect(plural(2, "line")).toBe("lines");
    expect(plural(1, "was", "were")).toBe("was");
    expect(plural(3, "was", "were")).toBe("were");
    expect(plural(2, "series", "series")).toBe("series");
  });
  it("puts the figure first, with separators", () => {
    expect(count(1, "line")).toBe("1 line");
    expect(count(0, "line")).toBe("0 lines");
    expect(count(1204, "line")).toBe("1,204 lines");
    expect(count(1, "machine is", "machines are")).toBe("1 machine is");
    expect(count(2, "machine is", "machines are")).toBe("2 machines are");
  });
});

describe("isTime", () => {
  it("accepts what Date.parse does and not an empty field", () => {
    expect(isTime("2026-12-17T08:00:00Z")).toBe(true);
    expect(isTime("2026-12-17")).toBe(true);
    expect(isTime("")).toBe(false);
    expect(isTime("not a date")).toBe(false);
  });
});

describe("clock", () => {
  it("shows hours and minutes in the browser's language, and nothing for no time", () => {
    expect(clock(new Date(2026, 0, 1, 9, 3).toISOString())).toMatch(new RegExp(`^${HM}$`));
    expect(clock(undefined)).toBe("");
    expect(clock("")).toBe("");
    expect(clock("not a date")).toBe("");
  });
  it("is the local time, to the minute", () => {
    const d = new Date(2026, 0, 1, 14, 7);
    expect(clock(d.toISOString())).toBe(d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }));
  });
});

describe("times and durations", () => {
  const now = Date.parse("2026-12-17T12:00:00Z");
  it("names a time near now in words", () => {
    expect(relativeTime("2026-12-17T11:59:50Z", now)).toBe("just now");
    expect(relativeTime("2026-12-17T11:55:00Z", now)).toBe("5 minutes ago");
    expect(relativeTime("not a date", now)).toBe("unknown");
  });
  it("keeps what it can't read", () => {
    expect(absoluteTime("nope")).toBe("nope");
  });
  it("counts a duration", () => {
    expect(duration("2026-12-17T11:59:30Z", "2026-12-17T12:00:00Z")).toBe("30s");
    expect(duration("2026-12-17T11:00:00Z", "2026-12-17T12:05:00Z")).toBe("1h 5m");
  });
  it("shortens an id and decodes a route parameter once", () => {
    expect(shortID("0123456789abcdef")).toBe("01234567");
    expect(decodeParam("a%20b")).toBe("a b");
    expect(decodeParam("100%")).toBe("100%");
  });
});

describe("saveBlob", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    document.body.innerHTML = "";
  });
  function stubURL() {
    const made: Blob[] = [];
    const revoked: string[] = [];
    vi.stubGlobal("URL", {
      createObjectURL: (b: Blob) => (made.push(b), `blob:test/${made.length}`),
      revokeObjectURL: (u: string) => revoked.push(u),
    });
    return { made, revoked };
  }
  it("clicks a link that names the file, removes it, and lets the URL go a while later", async () => {
    vi.useFakeTimers();
    const { made, revoked } = stubURL();
    const clicked: { name: string; href: string; inBody: boolean }[] = [];
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
      clicked.push({
        name: this.download,
        href: this.href,
        inBody: document.body.contains(this),
      });
    });
    saveBlob("key.pem", "-----BEGIN-----", "application/x-pem-file");
    expect(clicked).toEqual([{ name: "key.pem", href: "blob:test/1", inBody: true }]);
    expect(document.querySelector("a")).toBeNull();
    expect(made[0]!.type).toBe("application/x-pem-file");
    expect(await made[0]!.text()).toBe("-----BEGIN-----");
    expect(revoked).toEqual([]);
    vi.advanceTimersByTime(10_000);
    expect(revoked).toEqual(["blob:test/1"]);
    click.mockRestore();
  });
  it("hands a Blob over as it is", () => {
    const { made } = stubURL();
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    const b = new Blob(["x"], { type: "image/png" });
    saveBlob("shot.png", b);
    expect(made[0]).toBe(b);
    click.mockRestore();
  });
});

describe("followDownload", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    document.body.innerHTML = "";
  });
  it("clicks a hidden link to the address that names the file, keeps the referrer from it, and removes it", () => {
    const clicked: {
      name: string;
      href: string;
      rel: string;
      inBody: boolean;
    }[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
      clicked.push({
        name: this.download,
        href: this.getAttribute("href") ?? "",
        rel: this.rel,
        inBody: document.body.contains(this),
      });
    });
    followDownload("/wei/1.0/x/export?token=t", "a.tar.gz");
    expect(clicked).toEqual([
      {
        name: "a.tar.gz",
        href: "/wei/1.0/x/export?token=t",
        rel: "noopener noreferrer",
        inBody: true,
      },
    ]);
    expect(document.querySelector("a")).toBeNull();
  });
});
