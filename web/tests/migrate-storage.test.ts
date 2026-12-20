import { describe, expect, it } from "vitest";
import { migrateStorage } from "../src/lib/migrate-storage";

function fake(init: Record<string, string>): Storage {
  const m = new Map(Object.entries(init));
  return {
    get length() {
      return m.size;
    },
    key: (i: number) => [...m.keys()][i] ?? null,
    getItem: (k: string) => m.get(k) ?? null,
    setItem: (k: string, v: string) => void m.set(k, v),
    removeItem: (k: string) => void m.delete(k),
    clear: () => m.clear(),
  };
}

describe("storage keys of the name before wei", () => {
  it("are copied to the new names once, and the old ones removed", () => {
    const s = fake({ "incus-provision.theme": "dark", "incus-provision.session": "tok", other: "x" });
    expect(migrateStorage(s)).toBe(2);
    expect(s.getItem("wei.theme")).toBe("dark");
    expect(s.getItem("wei.session")).toBe("tok");
    expect(s.getItem("incus-provision.theme")).toBeNull();
    expect(s.getItem("other")).toBe("x");
    expect(migrateStorage(s)).toBe(0);
  });
  it("never overwrite a new key", () => {
    const s = fake({ "incus-provision.theme": "dark", "wei.theme": "light" });
    migrateStorage(s);
    expect(s.getItem("wei.theme")).toBe("light");
    expect(s.getItem("incus-provision.theme")).toBeNull();
  });
  it("go through sessionStorage as well", () => {
    const a = fake({}),
      b = fake({ "incus-provision.web-terminal:e/m": "id1" });
    migrateStorage(a, b);
    expect(b.getItem("wei.web-terminal:e/m")).toBe("id1");
  });
});
