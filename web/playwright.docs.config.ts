import { defineConfig } from "@playwright/test";
import { assertFreshBuild } from "./scripts/fresh.mjs";

// The pictures of the manuals (docs/images/web-ui): `make docs-screenshots`. The same mock and the same build as the browser
// tests, with a fixed window, time zone and theme so that a rerun gives the same pictures.
assertFreshBuild();

const PORT = Number(process.env.E2E_PORT ?? 8471);

export default defineConfig({
  testDir: "e2e-docs",
  testMatch: /.*\.spec\.ts/,
  fullyParallel: false,
  workers: 1,
  timeout: 120_000,
  expect: { timeout: 10_000 },
  reporter: [["list"]],
  outputDir: "test-results-docs",
  use: {
    baseURL: `http://127.0.0.1:${PORT}`,
    viewport: { width: 1280, height: 800 },
    deviceScaleFactor: 1,
    colorScheme: "light",
    reducedMotion: "reduce",
    locale: "en-US",
    timezoneId: "UTC",
  },
  webServer: {
    command: `node mock/server.mjs --port ${PORT} --static .og/client`,
    url: `http://127.0.0.1:${PORT}/`,
    env: { MOCK_SPEED: process.env.MOCK_SPEED ?? "0.25" },
    reuseExistingServer: false,
    timeout: 20_000,
  },
});
