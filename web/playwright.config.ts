import { defineConfig } from "@playwright/test";
import { assertFreshBuild } from "./scripts/fresh.mjs";

// The tests serve .og/client: refuse to run against a build that is older than the sources.
assertFreshBuild();

const PORT = Number(process.env.E2E_PORT ?? 8470);

// Tests run against the og-built files (npm run build:og) served by the mock
// with the production CSP, so what is tested is what ships.
export default defineConfig({
  testDir: "e2e",
  testMatch: /.*\.spec\.ts/,
  fullyParallel: false,
  workers: 1,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: [["list"]],
  outputDir: "test-results",
  use: {
    baseURL: `http://127.0.0.1:${PORT}`,
    viewport: { width: 1440, height: 900 },
    // A failure leaves its trace (test-results/): a test that fails now and then in a full run, and never alone, needs what the page showed.
    trace: "retain-on-failure",
    permissions: ["clipboard-read", "clipboard-write"],
    // The container has no GPU: WebGL is SwiftShader (the CPU), which recent Chromium allows only when asked.
    launchOptions: { args: ["--enable-unsafe-swiftshader"] },
  },
  webServer: {
    command: `node mock/server.mjs --port ${PORT} --static .og/client`,
    url: `http://127.0.0.1:${PORT}/`,
    env: { MOCK_SPEED: process.env.MOCK_SPEED ?? "0.25" },
    reuseExistingServer: false,
    timeout: 20_000,
  },
});
