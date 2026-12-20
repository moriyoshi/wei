// Fails if src/api/schema.d.ts is out of date with ../api/openapi.yaml.
import { execFileSync } from "node:child_process";
import { readFileSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const dir = mkdtempSync(join(tmpdir(), "gen-check-"));
const out = join(dir, "schema.d.ts");
try {
  execFileSync("node", ["node_modules/openapi-typescript/bin/cli.js", "../api/openapi.yaml", "-o", out], {
    stdio: "ignore",
  });
  if (readFileSync(out, "utf8") !== readFileSync("src/api/schema.d.ts", "utf8")) {
    console.error("src/api/schema.d.ts is stale. Run: npm run gen");
    process.exit(1);
  }
  console.log("src/api/schema.d.ts is up to date.");
} finally {
  rmSync(dir, { recursive: true, force: true });
}
