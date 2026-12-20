import { defineConfig } from "vite";
import solid from "vite-plugin-solid";

// Builds the page the screen browser tests use (e2e-screen/harness): the real ScreenView, its worker and
// the wasm, with nothing else. `make screen` must have been run.
export default defineConfig({
  root: "e2e-screen/harness",
  plugins: [solid()],
  base: "./",
  build: { target: "es2022", outDir: "../../.screen-test", emptyOutDir: true },
});
