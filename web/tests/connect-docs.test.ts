// The page and the guide (docs/mcp.md) must give the same commands: each command and file the page builds for its
// canonical example must appear in the guide word for word (a command may be broken over lines with a backslash there).
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { canonicalFiles, canonicalLines } from "../src/lib/connect";

const docs = readFileSync(resolve(__dirname, "../../docs/mcp.md"), "utf8");
const flat = (s: string) => s.replace(/\\\r?\n\s*/g, "").replace(/[ \t]+/g, " ");

describe("docs/mcp.md says what the page says", () => {
  const text = flat(docs);
  for (const c of canonicalLines()) {
    it(`has the command: ${c.what}`, () => {
      expect(text, c.text).toContain(flat(c.text));
    });
  }
  for (const f of canonicalFiles()) {
    it(`has the file: ${f.what}`, () => {
      expect(docs, f.text).toContain(f.text);
    });
  }
  it("is not stale", () => {
    expect(docs).not.toMatch(/page for this comes later/i);
    expect(docs).not.toMatch(/What does not exist yet/i);
  });
  it("names where the client formats come from, and when they were read", () => {
    expect(docs).toMatch(/2026-12-17/);
    for (const u of [
      "code.claude.com/docs/en/mcp",
      "modelcontextprotocol.io/docs/develop/connect-local-servers",
      "code.visualstudio.com/docs/agents/reference/mcp-configuration",
    ])
      expect(docs).toContain(u);
  });
});
