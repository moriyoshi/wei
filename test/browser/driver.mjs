// The browser driver: a small TCP server around Playwright, started by the harness in the Playwright image.
//
//   E2E_DRIVER_SECRET        the secret every connection must open with (required, at least 16 characters)
//   E2E_DRIVER_PORT          the loopback port to listen on (required)
//   E2E_DRIVER_STDIN=1       exit when standard input ends: it is the runner's pipe, so a runner that was killed
//                            leaves no browser behind, and a long run without a browser scenario keeps it
//   E2E_DRIVER_IDLE_MINUTES  exit after this long with no connection (default 15); the runner sets it far longer
//                            than a run, as a last resort
//
// It prints "driver ready <port>" when it can take connections, and never prints a secret, a token or an address's
// query. See protocol.mjs for the protocol and backend.mjs for the commands.

import { chromium } from "playwright-core";
import { createBackend } from "./backend.mjs";
import { createServer, redact } from "./protocol.mjs";

const secret = process.env.E2E_DRIVER_SECRET ?? "";
delete process.env.E2E_DRIVER_SECRET; // not for the browser's environment
const port = Number(process.env.E2E_DRIVER_PORT ?? "");
const idleMs = Number(process.env.E2E_DRIVER_IDLE_MINUTES ?? "15") * 60_000;

if (!Number.isInteger(port) || port < 1024 || port > 65535) {
  console.error("driver: E2E_DRIVER_PORT must be a port number from 1024 to 65535");
  process.exit(2);
}

const log = (m) => console.error("driver: " + redact(m));
const backend = createBackend({ chromium, log });

let idleTimer;
const armIdle = () => {
  clearTimeout(idleTimer);
  idleTimer = setTimeout(() => {
    log("no connection for a long time; exiting");
    process.exit(0);
  }, idleMs);
};

let server;
try {
  server = createServer({ secret, backend, log, onIdle: armIdle, onBusy: () => clearTimeout(idleTimer) });
} catch (e) {
  console.error("driver: " + e.message);
  process.exit(2);
}
try {
  await server.listen(port);
} catch (e) {
  console.error(`driver: cannot listen on 127.0.0.1:${port}: ${e.message}`);
  process.exit(3);
}
armIdle();
const stop = async () => {
  await server.close().catch(() => {});
  process.exit(0);
};
if (process.env.E2E_DRIVER_STDIN === "1") {
  process.stdin.on("end", stop);
  process.stdin.on("error", stop);
  process.stdin.resume();
}
process.on("SIGTERM", stop);
process.on("SIGINT", stop);
process.on("unhandledRejection", (e) => log("unhandled rejection: " + (e?.message ?? e)));
console.log(`driver ready ${port}`);
