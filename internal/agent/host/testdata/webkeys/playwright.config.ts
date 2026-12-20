import { defineConfig } from "@playwright/test";
export default defineConfig({
  testDir: ".",
  outputDir: "/tmp/pw-out",
  testMatch: /.*\.spec\.ts/,
  workers: 1,
  timeout: 20 * 60_000,
  reporter: [["list"]],
  use: { viewport: { width: 1000, height: 700 } },
});
