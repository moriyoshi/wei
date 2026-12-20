import { defineConfig } from "vite";
import solid from "vite-plugin-solid";
import tailwind from "@tailwindcss/vite";

// `npm run dev` starts the mock server and points this at it. Set
// PROVISION_TARGET to proxy to a real daemon instead.
const target = process.env.PROVISION_TARGET ?? "http://127.0.0.1:8461";

export default defineConfig({
  plugins: [solid(), tailwind()],
  server: {
    proxy: { "/provision": { target, ws: true } },
  },
  // The screen worker imports its WebAssembly file by URL. An IIFE worker (the default) loses import.meta, which
  // that URL is built from, so the worker is a module, which every browser we support runs.
  worker: { format: "es" },
  build: { target: "es2022" },
});
