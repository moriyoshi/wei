import { beforeEach, describe, expect, it } from "vitest";
import { screen } from "@solidjs/testing-library";
import { Operations } from "../src/pages/machine/Operations";
import type { Environment, Machine } from "../src/api/types";
import { renderApp, serverReady, signIn, stubApi, sync } from "./helpers";

beforeEach(async () => {
  await signIn();
});

const env = { name: "shop", machines: [] } as unknown as Environment;
const machine = { name: "web" } as unknown as Machine;

/** The daemon's answer: filtered by machine before the limit, newest first. */
const op = (id: string, action: string, machines: string[], ago: number) => ({
  id,
  action,
  status: "succeeded",
  environment: "shop",
  machines,
  created_at: new Date(Date.now() - ago * 1000).toISOString(),
});

describe("Operations tab", () => {
  it("asks the daemon for this machine's operations and lists what it answers, however old", async () => {
    const calls = stubApi(serverReady, (url) => {
      if (!url.startsWith("/wei/1.0/operations?")) return undefined;
      const q = new URL(url, "http://x").searchParams;
      // 150 newer operations of db are not in the answer for web: the daemon filtered before it cut the list
      return sync(q.get("machine") === "web" ? [op("old-web-op", "provision", ["web"], 90_000)] : []);
    });
    renderApp(() => <Operations env={env} m={machine} />);
    await screen.findByRole("link", { name: "Log of provision" });
    const asked = calls.find((c) => c.url.includes("/operations?"));
    const q = new URL(asked!.url, "http://x").searchParams;
    expect(q.get("environment")).toBe("shop");
    expect(q.get("machine")).toBe("web");
    expect(q.get("limit")).toBe("100");
    expect(screen.queryByText(/No operations have run on this machine yet/)).toBeNull();
  });

  it("says there are none when the daemon has none for the machine", async () => {
    stubApi(serverReady, (url) => (url.startsWith("/wei/1.0/operations?") ? sync([]) : undefined));
    renderApp(() => <Operations env={env} m={machine} />);
    await screen.findByText(/No operations have run on this machine yet/);
  });

  it("puts a running operation first", async () => {
    const running = { ...op("r", "up", ["web"], 5), status: "running" };
    stubApi(serverReady, (url) =>
      url.startsWith("/wei/1.0/operations?") ? sync([op("a", "halt", ["web"], 10), running]) : undefined,
    );
    renderApp(() => <Operations env={env} m={machine} />);
    await screen.findByRole("link", { name: "Log of up" });
    const rows = screen.getAllByRole("row");
    expect(rows[1]!.textContent).toContain("up");
  });
});
