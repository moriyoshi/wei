// The mock browser tests and the daemon tests serve the files of `npm run build:og` (.og/client), not the sources. A test
// that runs against an old build tests the old page: it can fail for a bug that is fixed, and it can pass for one that
// isn't. This refuses to go on when anything the build is made from is newer than the build.
//
// Set E2E_STALE_OK=1 to run anyway (say so in the report).
import { existsSync, readdirSync, statSync } from "node:fs";
import { join, relative, resolve } from "node:path";

const web = resolve(import.meta.dirname, "..");
const SOURCES = ["src", "index.html", "vite.config.ts", "package.json"];

function newest(path) {
  let best = { mtime: 0, file: "" };
  const walk = (p) => {
    const st = statSync(p);
    if (st.isDirectory()) {
      if (p.endsWith("node_modules")) return;
      for (const f of readdirSync(p)) walk(join(p, f));
    } else if (st.mtimeMs > best.mtime) best = { mtime: st.mtimeMs, file: p };
  };
  if (existsSync(path)) walk(path);
  return best;
}

/** Throws, naming the command to run, when `.og/client` is missing or older than what it is built from. */
export function assertFreshBuild() {
  if (process.env.E2E_STALE_OK === "1") return;
  const built = join(web, ".og", "client", "index.html");
  if (!existsSync(built))
    throw new Error("There is no UI build to test (.og/client). Run `npm run build:og` in web/ first.");
  const at = statSync(built).mtimeMs;
  for (const s of SOURCES) {
    const n = newest(join(web, s));
    if (n.mtime > at) {
      throw new Error(
        `The UI build is older than its sources: ${relative(web, n.file)} changed after .og/client was built, so the tests would run an old page. ` +
          "Run `npm run build:og` in web/ (it takes about 15 s), then run the tests again. (E2E_STALE_OK=1 runs them anyway.)",
      );
    }
  }
}
