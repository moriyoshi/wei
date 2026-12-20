import { beforeEach, describe, expect, it } from "vitest";
import { Router } from "@solidjs/router";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { render, screen } from "@solidjs/testing-library";
import { OverviewPage } from "../src/pages/Overview";
import type { Environment } from "../src/api/types";
import { keys } from "../src/api/keys";
import { serverInfo, signIn, stubApi, sync, runningOps } from "./helpers";

const env = (): Environment => ({
  name: "shop",
  spec_updated_at: "2026-01-01T00:00:00Z",
  host_steps: false,
  machines: [
    {
      name: "web",
      state: "running",
      type: "container",
      box: "b",
      autostart: true,
      orphaned: false,
      spec_pending: false,
      agent: { version: "1.0", current: false },
    } as never,
  ],
});

function show(setup: (qc: QueryClient) => void) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  setup(qc);
  return render(() => (
    <QueryClientProvider client={qc}>
      <Router root={(p) => <>{p.children}</>}>{[{ path: "*", component: OverviewPage }]}</Router>
    </QueryClientProvider>
  ));
}

beforeEach(async () => {
  await signIn();
  stubApi(
    runningOps(),
    (u) => (u === "/wei/1.0/environments" ? sync([env()]) : undefined),
    (u) =>
      u.includes("/metrics/trend")
        ? sync({
            start: "",
            end: "",
            step_seconds: 30,
            machines: [],
            sampling: { state: "sampling", interval_seconds: 15 },
          })
        : undefined,
  );
});

describe("the Overview", () => {
  it("has the title, the environments and the host: h1, then h2 sections", async () => {
    show((qc) => qc.setQueryData(keys.server, serverInfo()));
    expect(screen.getByRole("heading", { level: 1, name: "Overview" })).toBeTruthy();
    expect(await screen.findByRole("heading", { level: 2, name: "shop" })).toBeTruthy();
    expect(screen.getByRole("heading", { level: 2, name: "Environments" })).toBeTruthy();
    expect(screen.getByRole("heading", { level: 2, name: /^Host/ })).toBeTruthy();
    for (const h of ["System", "Resources", "Guest agents"])
      expect(screen.getByRole("heading", { level: 3, name: h })).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Host summary" })).toBeNull();
    // the host comes first
    expect(
      screen
        .getByRole("heading", { level: 2, name: /^Host/ })
        .compareDocumentPosition(screen.getByRole("heading", { level: 2, name: "Environments" })) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(await screen.findByText("outdated", { selector: ".badge" })).toBeTruthy();
  });

  it("warns that Incus isn't ready, above the environments", async () => {
    show((qc) =>
      qc.setQueryData(keys.server, {
        ...serverInfo(false),
        host: { ...serverInfo(false).host, incus_error: "Waiting for incusd." },
      }),
    );
    const warn = screen.getByText(/Incus isn.t ready yet\. Waiting for incusd\./);
    expect(warn.textContent).toContain("Incus isn't ready yet. Waiting for incusd.");
    expect(
      warn.compareDocumentPosition(screen.getByRole("heading", { level: 2, name: "Environments" })) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });

  it("lists the environments even when the host query failed, and says so in the host section", async () => {
    show((qc) =>
      qc
        .getQueryCache()
        .build(qc, { queryKey: keys.server })
        .setState({ status: "error", error: new Error("no host"), data: undefined, fetchStatus: "idle" } as never),
    );
    expect(await screen.findByRole("heading", { level: 2, name: "shop" })).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("Couldn't read host information. no host");
  });
});
