import { afterEach, describe, expect, it, vi } from "vitest";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { GossipPush } from "../src/api/types";
import { GossipPushCard } from "../src/components/GossipPushes";
import { lingeringRequests } from "../src/lib/requests";
import { fail, renderApp, signIn, stubApi, sync } from "./helpers";

const push = (o: Partial<GossipPush> = {}): GossipPush => ({
  id: "p_0000000000000001",
  remote: "origin",
  machine: "web",
  ref: "refs/heads/feature",
  to: "wei/feature",
  state: "waiting",
  decision: {
    action: "ask",
    rule: -1,
    override: false,
    reason: "No rule matches: a person is asked.",
    protected: false,
  },
  rule: "",
  preview: {
    kind: "commits",
    tip: "a".repeat(40),
    fast_forward: true,
    commits: 7,
    files: 4,
    bytes: 2048,
    list: [{ commit: "0123456789abcdef", author: "dev", subject: "Add the thing" }],
    flags: [],
  },
  sign: "resign",
  key: "SHA256:abcdefghijklmnopqrstuvwxyz0123456789",
  committer: { name: "Wei Bot", email: "bot@example.org" },
  override: false,
  by: "person (web)",
  created_at: "2026-12-30T10:00:00Z",
  expires_at: new Date(Date.now() + 3600_000).toISOString(),
  ...o,
});

afterEach(() => vi.unstubAllGlobals());

describe("the card of a push that waits", () => {
  it("shows where it goes, what goes, and the flags by file and kind", async () => {
    await signIn();
    stubApi();
    renderApp(() => (
      <GossipPushCard
        env="shop"
        push={push({
          force: true,
          decision: { action: "ask", rule: 0, override: false, reason: "Protected.", protected: true },
          preview: {
            ...push().preview,
            fast_forward: false,
            flags: [
              { kind: "private-key", file: "deploy/id_ed25519" },
              { kind: "token", file: "ci.yml" },
            ],
          },
        })}
      />
    ));
    const card = screen.getByTestId("gossip-push-card");
    expect(card.textContent).toContain("web");
    expect(card.textContent).toContain("origin");
    expect(card.textContent).toContain("wei/feature");
    expect(card.textContent).toContain("7 commits, 4 files");
    expect(card.textContent).toContain("not a fast-forward");
    expect(card.textContent).toContain("Force push");
    expect(card.textContent).toContain("Protected branch");
    const flags = screen.getByTestId("gossip-push-flags");
    expect(flags.textContent).toContain("a private key in deploy/id_ed25519");
    expect(flags.textContent).toContain("something that looks like a token in ci.yml");
    expect(screen.getByTestId("gossip-push-signing").textContent).toContain("Wei Bot <bot@example.org>");
  });

  it("approves with the rule's way of signing unless the person chose another", async () => {
    await signIn();
    const calls = stubApi((url, init) =>
      url.endsWith("/environments/shop/gossip/pushes/p_0000000000000001/decision") && init.method === "POST"
        ? sync(push({ state: "running" }))
        : undefined,
    );
    renderApp(() => <GossipPushCard env="shop" push={push({ override: true })} />);
    await userEvent.selectOptions(screen.getByLabelText("Sign it"), "squash");
    await userEvent.click(screen.getByRole("button", { name: /Approve/ }));
    await waitFor(() => expect(calls.some((c) => c.init.method === "POST")).toBe(true));
    const body = JSON.parse(String(calls.find((c) => c.init.method === "POST")!.init.body));
    expect(body).toEqual({ decision: "approve", sign: "squash" });
  });

  it("declines without a way of signing", async () => {
    await signIn();
    const calls = stubApi(() => sync(push({ state: "declined" })));
    renderApp(() => <GossipPushCard env="shop" push={push({ override: true })} />);
    await userEvent.click(screen.getByRole("button", { name: /Decline/ }));
    await waitFor(() => expect(calls.some((c) => c.init.method === "POST")).toBe(true));
    expect(JSON.parse(String(calls.find((c) => c.init.method === "POST")!.init.body))).toEqual({ decision: "decline" });
  });

  it("says so when somebody else answered first", async () => {
    await signIn();
    stubApi((url, init) =>
      init.method === "POST" && url.endsWith("/decision")
        ? fail(409, "The push is not waiting for an answer.", { code: "gossip_push_not_waiting" })
        : undefined,
    );
    renderApp(() => <GossipPushCard env="shop" push={push()} />);
    await userEvent.click(screen.getByRole("button", { name: /Approve/ }));
    await waitFor(() => expect(lingeringRequests()).toHaveLength(1));
    expect(lingeringRequests()[0]!.note).toContain("answered this push first");
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("does not offer approval after the wait is over", async () => {
    await signIn();
    stubApi();
    renderApp(() => (
      <GossipPushCard env="shop" push={push({ expires_at: new Date(Date.now() - 1000).toISOString() })} />
    ));
    expect((screen.getByRole("button", { name: /Approve/ }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByTestId("gossip-push-card").textContent).toContain("the wait is over");
  });
});
