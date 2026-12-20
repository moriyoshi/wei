import { defineConfig } from "@playwright/test";

// Browser tests of web/src/screen against a scripted SPICE server (internal/screen/scriptspice).
// Run test/screen/browser.sh, which builds what is needed: the wasm (make screen), the test page
// (vite build -c vite.screen.config.ts) and the server (.screen-test-serve).
//
// One server per way the guest can differ, each on its own port.
export const SERVERS = {
  default: { port: 8481, args: "-lz4 -text-input" },
  noagent: { port: 8482, args: "-no-agent" },
  relative: { port: 8483, args: "-relative-only" },
  password: { port: 8484, args: "-password secret" },
  slowtext: { port: 8486, args: "-text-input -text-delay 40ms" },
  quic: { port: 8487, args: "-quic" },
  slowinputs: { port: 8488, args: "-text-input -inputs-delay 1500ms" },
  ignoring: { port: 8489, args: "-ignore-resize" },
  limited: { port: 8485, args: "-no-resize -no-clipboard" },
  // The agent connects first and says what it can do a second later.
  slowagent: { port: 8490, args: "-announce-delay 1s" },
  slowlimited: { port: 8491, args: "-announce-delay 1s -no-resize -no-clipboard" },
  // A virtio-gpu machine, as QEMU does it: the device takes the monitors config and the agent never gets it. An agent that
  // announced the private resize hint (our own) applies the size it is told in it; one that did not changes nothing.
  virtiogpu: { port: 8492, args: "-host-resizes -resize-hint" },
  virtiogpunohint: { port: 8493, args: "-host-resizes" },
} as const;

export default defineConfig({
  testDir: "e2e-screen",
  testMatch: /.*\.spec\.ts/,
  fullyParallel: false,
  workers: 1,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: [["list"]],
  outputDir: "test-results-screen",
  use: {
    viewport: { width: 1000, height: 700 },
    trace: "off",
    permissions: ["clipboard-read", "clipboard-write"],
  },
  webServer: Object.values(SERVERS).map((s) => ({
    command: `./.screen-test-serve -listen 127.0.0.1:${s.port} -static .screen-test ${s.args}`,
    url: `http://127.0.0.1:${s.port}/`,
    reuseExistingServer: false,
    timeout: 20_000,
  })),
});
