// Builds the UI the way the packager does (og install, check, build) in a scratch copy,
// then puts the static files in .og/client. The copy keeps your node_modules, which
// are the native ones npm installs, apart from the WASM ones og installs.
import { spawnSync } from "node:child_process";
import { cpSync, existsSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

const root = resolve(import.meta.dirname, "..");
const og = process.env.OG ?? resolve(root, "../.tools/og/og-v0.4.0-linux-amd64/og");
if (!existsSync(og)) {
  console.error(`og not found at ${og}. Set OG to the og binary.`);
  process.exit(1);
}
const work = mkdtempSync(join(tmpdir(), "og-web-"));
try {
  const skip = new Set(["node_modules", ".og", "dist", "test-results", "playwright-report"]);
  cpSync(root, work, { recursive: true, filter: (src) => !skip.has(src.slice(root.length + 1).split("/")[0] ?? "") });
  for (const step of [
    ["install", work],
    ["check", work],
    ["build", work],
  ]) {
    const r = spawnSync(og, step, { stdio: "inherit" });
    if (r.status !== 0) process.exit(r.status ?? 1);
  }
  rmSync(join(root, ".og"), { recursive: true, force: true });
  cpSync(join(work, ".og"), join(root, ".og"), { recursive: true });
  console.log(`Built into ${join(root, ".og/client")}`);
} finally {
  rmSync(work, { recursive: true, force: true });
}
