import { defineConfig } from "@playwright/test";

// The screen tests against a real QEMU (test/screen/qemu.sh starts it and says which guest it runs in
// QEMU_FLAVOUR). The test server forwards the channel URL to QEMU's SPICE port.
export const PORT = 8490;

export default defineConfig({
  testDir: "e2e-screen-qemu",
  testMatch: /.*\.spec\.ts/,
  fullyParallel: false,
  workers: 1,
  timeout: 180_000,
  expect: { timeout: 60_000 },
  reporter: [["list"]],
  outputDir: "test-results-screen-qemu",
  use: {
    baseURL: `http://127.0.0.1:${PORT}`,
    viewport: { width: 1000, height: 700 },
    trace: "off",
    permissions: ["clipboard-read", "clipboard-write"],
  },
  webServer: {
    command: `./.screen-test-serve -listen 127.0.0.1:${PORT} -static .screen-test -spice tcp:127.0.0.1:5931`,
    url: `http://127.0.0.1:${PORT}/`,
    reuseExistingServer: false,
    timeout: 20_000,
  },
});
