// `npm run e2e:screen`: the screen browser tests (see test/screen/browser.sh, which also builds what they need
// and runs Chromium in the Playwright image when the machine has no browser of its own).
import { spawnSync } from "node:child_process";
import { resolve } from "node:path";

const script = resolve(import.meta.dirname, "../../test/screen/browser.sh");
const r = spawnSync(script, process.argv.slice(2), { stdio: "inherit" });
process.exit(r.status ?? 1);
