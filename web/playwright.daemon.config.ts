import { defineConfig } from "@playwright/test";

// The real daemon (--fake-engine) is started by scripts/e2e-daemon.mjs, which
// passes its address in DAEMON_URL. No web server is started here.
export default defineConfig({
  testDir: "e2e-daemon",
  testMatch: /.*\.spec\.ts/,
  fullyParallel: false,
  workers: 1,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: [["list"]],
  outputDir: "test-results-daemon",
  use: {
    baseURL: process.env.DAEMON_URL,
    viewport: { width: 1440, height: 900 },
    trace: "off",
    permissions: ["clipboard-read", "clipboard-write"],
  },
});
