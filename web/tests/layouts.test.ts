import { afterEach, describe, expect, it, vi } from "vitest";
import real from "../mock/keyboard-layouts.json";
import type { KeyboardLayout } from "../src/api/types";
import { layoutFor, layoutName, layoutRows, lastPick, likelyLayouts, rememberPick } from "../src/lib/layouts";

// The daemon's own list (737 layouts and variants), as GET /keyboard-layouts answers.
const layouts = real.layouts as KeyboardLayout[];

describe("layoutFor: the layout to start a desktop with, from the browser's languages", () => {
  const table: [string[], string][] = [
    [["ja"], "jp"], // a language without a region, which is what the old locale logic could not use
    [["ja-JP"], "jp"],
    [["de"], "de"],
    [["de-DE"], "de"],
    [["de-CH"], "ch"],
    [["de-AT"], "at"],
    [["fr"], "fr"],
    [["fr-CA"], "ca"],
    [["fr-BE"], "be"],
    [["pt"], "pt"],
    [["pt-BR"], "br"],
    [["en"], "us"],
    [["en-US"], "us"],
    [["en-GB"], "gb"],
    [["en-AU"], "au"],
    [["es"], "es"],
    [["es-MX"], "latam"],
    [["ko"], "kr"],
    [["zh"], "cn"],
    [["zh-Hans-CN"], "cn"], // a script before the region
    [["sv"], "se"],
    [["ru"], "ru"],
    [["he"], "il"],
    [["ar"], "ara"],
    [["sr"], "rs"],
    [["nl"], "nl"],
    [["it"], "it"],
    // the first language that leads anywhere
    [["xx", "ja"], "jp"],
    [["xx-YY", "de-CH", "en"], "ch"],
    // nothing known, nothing given
    [["xx"], "us"],
    [["tlh-KL"], "us"],
    [[], "us"],
    [["", "-", "123"], "us"],
  ];
  it.each(table)("%j is %s", (langs, want) => {
    expect(layoutFor(langs, layouts)).toBe(want);
  });

  it("never picks a variant or a non-standard layout, and always a layout of the list", () => {
    for (const tag of ["de", "fr-CA", "ja", "en-GB", "pt-BR", "ar", "ru", "uk", "bg", "sr", "ne", "hi", "th"]) {
      const id = layoutFor([tag], layouts);
      const l = layouts.find((x) => x.id === id);
      expect(l, tag).toBeTruthy();
      expect(l!.extra, tag).toBe(false);
      expect(id.includes("("), tag).toBe(false);
    }
  });

  it("says us when the list is empty (it was not loaded)", () => {
    expect(layoutFor(["ja"], [])).toBe("us");
  });
});

describe("likelyLayouts", () => {
  it("are those of the browser's languages, the likeliest first, a few", () => {
    const ids = likelyLayouts(["de-CH", "en-GB"], layouts).map((l) => l.id);
    expect(ids.slice(0, 1)).toEqual(["ch"]);
    expect(ids).toContain("gb");
    expect(ids.length).toBeLessThanOrEqual(6);
    expect(likelyLayouts(["xx"], layouts)).toEqual([]);
  });
});

describe("layoutRows", () => {
  const langs = ["de-CH", "en"];
  const ids = (rows: ReturnType<typeof layoutRows>) => rows.map((r) => r.layout.id);

  it("starts with the current layout, then the likely ones, then the rest by name with variants under their layout", () => {
    const rows = layoutRows(layouts, { search: "", current: "jp", languages: langs });
    expect(ids(rows)[0]).toBe("jp");
    expect(rows[0]!.current).toBe(true);
    expect(ids(rows).slice(1, 3)).toContain("ch");
    expect(rows.find((r) => r.layout.id === "ch")!.likely).toBe(true);
    const i = ids(rows).indexOf("fr"); // not a likely one for these languages: in the alphabetical part
    expect(ids(rows)[i + 1]).toMatch(/^fr\(/); // a variant right under its layout
    expect(rows[i + 1]!.depth).toBe(1);
    expect(rows[i]!.depth).toBe(0);
  });

  it("has no duplicates and no non-standard layout without a search", () => {
    const rows = layoutRows(layouts, { search: "", current: "us", languages: langs });
    expect(new Set(ids(rows)).size).toBe(rows.length);
    expect(rows.some((r) => r.layout.extra)).toBe(false);
    expect(rows.length).toBe(layouts.filter((l) => !l.extra).length);
  });

  it("shows a current layout that is non-standard, first", () => {
    const extra = layouts.find((l) => l.extra)!;
    expect(ids(layoutRows(layouts, { search: "", current: extra.id, languages: [] }))[0]).toBe(extra.id);
  });

  it("finds by name, by id, by language code and by country code, and every word has to fit", () => {
    const find = (q: string) => ids(layoutRows(layouts, { search: q, current: undefined, languages: [] }));
    expect(find("japanese")).toContain("jp");
    expect(find("jp")[0]).toBe("jp"); // the id is the best fit
    expect(find("nodeadkeys")).toContain("de(nodeadkeys)");
    expect(find("deu")).toContain("de"); // a three-letter language code
    expect(find("DE")[0]).toBe("de");
    expect(
      find("swiss german").every((id) =>
        layouts
          .find((l) => l.id === id)!
          .description.toLowerCase()
          .match(/swiss|german/),
      ),
    ).toBe(true);
    expect(find("german no dead")).toContain("de(nodeadkeys)");
    expect(find("german no dead")).not.toContain("jp");
    expect(find("zzzzqq")).toEqual([]);
    expect(find("  ")).not.toEqual([]); // blanks are no search
  });

  it("finds a non-standard layout only when searched, and puts the current one ahead of equals", () => {
    const extra = layouts.find((l) => l.extra)!;
    const rows = layoutRows(layouts, { search: extra.id, current: undefined, languages: [] });
    expect(ids(rows)).toContain(extra.id);
    const a = layoutRows(layouts, { search: "dvorak", current: "us(dvorak)", languages: [] });
    expect(a.length).toBeGreaterThan(1);
    expect(a.find((r) => r.layout.id === "us(dvorak)")?.current).toBe(true);
  });

  it("ignores accents and case when searching", () => {
    expect(ids(layoutRows(layouts, { search: "JAPANESÉ", current: undefined, languages: [] }))).toContain("jp");
  });
});

describe("layoutName", () => {
  it("is the description of the list, else the id, cleaned", () => {
    expect(layoutName(layouts, "de(nodeadkeys)")).toBe("German (no dead keys)");
    expect(layoutName(undefined, "us")).toBe("us");
    expect(layoutName(layouts, "zz‮")).not.toContain("‮");
    expect(layoutName(layouts, undefined)).toBe("");
  });
});

describe("the pick kept in this browser", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    localStorage.clear();
  });
  it("is kept, and read back", () => {
    expect(lastPick()).toBeUndefined();
    rememberPick("de(nodeadkeys)");
    expect(lastPick()).toBe("de(nodeadkeys)");
  });
  it("is ignored when it is not a layout name", () => {
    localStorage.setItem("wei.keymap", "<script>");
    expect(lastPick()).toBeUndefined();
  });
  it("is no failure when storage throws", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    expect(lastPick()).toBeUndefined();
    expect(() => rememberPick("us")).not.toThrow();
  });
});
