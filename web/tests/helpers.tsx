import type { JSX } from "solid-js";
import { Router } from "@solidjs/router";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { render } from "@solidjs/testing-library";
import { vi } from "vitest";
import { session } from "../src/api/session";
import { keys } from "../src/api/keys";
import type { Server } from "../src/api/types";

export type Handler = (url: string, init: RequestInit) => { status?: number; body: unknown } | undefined;

/** Stubs fetch with a list of handlers; the first that answers wins. */
export function stubApi(...handlers: Handler[]) {
  const calls: { url: string; init: RequestInit }[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    calls.push({ url, init });
    for (const h of handlers) {
      const r = h(url, init);
      if (r) return new Response(JSON.stringify(r.body), { status: r.status ?? 200 });
    }
    return new Response(JSON.stringify({ type: "error", error: `unhandled ${url}`, error_code: 404 }), { status: 404 });
  });
  return calls;
}

export const sync = (metadata: unknown, status = 200) => ({
  status,
  body: { type: "sync", status_code: status, metadata },
});
export const fail = (status: number, error: string, metadata?: unknown) => ({
  status,
  body: { type: "error", error, error_code: status, metadata },
});

export const serverInfo = (ready = true): Server => ({
  version: "t",
  api_version: "1.0",
  features: { vm: true, incusos_api: false },
  host: { os_name: "x", incus_version: "7", incus_ready: ready, cpus: 1, memory_total_bytes: 1, memory_used_bytes: 0 },
});
/** Kept so tests read the same; server info now arrives over /events, and renderApp seeds it. */
export const serverReady: Handler = () => undefined;
export const runningOps =
  (ops: unknown[] = []): Handler =>
  (url) =>
    url.startsWith("/wei/1.0/operations?") ? sync(ops) : undefined;

export async function signIn() {
  vi.stubGlobal("fetch", async () => new Response(JSON.stringify({ metadata: { token: "t" } }), { status: 200 }));
  history.replaceState(null, "", "/#login=x");
  await session.consumeLoginFragment();
}

export function renderApp(ui: () => JSX.Element, o: { server?: Server } = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(keys.server, o.server ?? serverInfo());
  return render(() => (
    <QueryClientProvider client={qc}>
      <Router root={(p) => <>{p.children}</>}>{[{ path: "*", component: ui }]}</Router>
    </QueryClientProvider>
  ));
}
