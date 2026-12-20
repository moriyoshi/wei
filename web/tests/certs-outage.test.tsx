import { describe, expect, it, vi } from "vitest";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { setEgressInspection } from "../src/api/egress";
import type { Plugin } from "../src/api/types";
import { EnableDialog } from "../src/components/EnvPlugins";
import { renderApp, signIn, stubApi, sync } from "./helpers";

// The offer at the refusal of a rule that inspects while the certs plugin is off is the plugin's own dialog: the person reads the manifest and accepts
// its hash, and nothing else is sent (turning certs on never makes a rule). The opt-out of the cached certificates is one PUT.

const certs = {
  name: "certs",
  title: "Certificate manager",
  description: "Gives the environment a certificate authority of its own.",
  enabled: false,
  state: "off",
  manifest: {
    hash: "h1",
    memory_mib: 64,
    cpus: 1,
    image: { kind: "embedded", needs_programs: [] },
    volumes: [],
    egress: [],
    callbacks: [],
    permissions: [{ id: "feature:egress-inspection", summary: "HTTPS inspection uses it." }],
    endpoints: [],
  },
} as unknown as Plugin;

describe("the offer to turn certs on", () => {
  it("shows the manifest, sends the hash the person saw and nothing else, and says when it is on", async () => {
    await signIn();
    const calls = stubApi((url, init) =>
      url === "/wei/1.0/environments/shop/plugins/certs" && init.method === "PUT"
        ? sync({ ...certs, enabled: true, state: "starting" })
        : undefined,
    );
    const onEnabled = vi.fn();
    const onClose = vi.fn();
    renderApp(() => <EnableDialog env="shop" plugin={certs} open={true} onClose={onClose} onEnabled={onEnabled} />);
    expect(await screen.findByText("Turn on Certificate manager?")).toBeTruthy();
    expect(screen.getByTestId("plugin-permissions").textContent).toContain("HTTPS inspection uses it.");
    await userEvent.click(screen.getByRole("button", { name: "Accept and turn on" }));
    await waitFor(() => expect(onEnabled).toHaveBeenCalledTimes(1));
    expect(onClose).toHaveBeenCalled();
    const put = calls.find((c) => c.init.method === "PUT")!;
    expect(JSON.parse(String(put.init.body))).toEqual({ enabled: true, accept: "h1" });
    // nothing else was asked of the daemon: no rule was made
    expect(calls.filter((c) => c.url.includes("/egress")).length).toBe(0);
  });
});

describe("the opt-out of serving cached certificates", () => {
  it("is one PUT with the one field", async () => {
    await signIn();
    const calls = stubApi((url, init) =>
      url === "/wei/1.0/environments/shop/egress/inspection" && init.method === "PUT"
        ? sync({ serve_cached_leaves: false })
        : undefined,
    );
    expect(await setEgressInspection("shop", false)).toEqual({ serve_cached_leaves: false });
    expect(JSON.parse(String(calls[0]!.init.body))).toEqual({ serve_cached_leaves: false });
  });
});
