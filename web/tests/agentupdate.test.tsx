import { describe, expect, it } from "vitest";
import { agentChip, agentUpdateText, canUpdateNow, clock } from "../src/components/AgentUpdate";

describe("agentUpdateText", () => {
  it("says nothing for a current agent or no answer", () => {
    expect(agentUpdateText(undefined)).toBe("");
    expect(agentUpdateText({ state: "current" })).toBe("");
  });
  it("words each state", () => {
    expect(agentUpdateText({ state: "waiting", reason: "jobs", jobs: 2 })).toBe(
      "Agent update waits for 2 jobs to finish",
    );
    expect(agentUpdateText({ state: "waiting", reason: "jobs", jobs: 1 })).toBe(
      "Agent update waits for 1 job to finish",
    );
    expect(agentUpdateText({ state: "waiting", reason: "operation" })).toContain("operation");
    expect(agentUpdateText({ state: "waiting", reason: "windows_terminal" })).toContain("terminal");
    expect(agentUpdateText({ state: "updating" })).toBe("Updating the agent…");
    expect(agentUpdateText({ state: "disabled" })).toBe("Automatic agent updates are off for this machine");
    const at = new Date(2026, 11, 19, 7, 5).toISOString();
    expect(agentUpdateText({ state: "failed", detail: "no space", next_try_at: at })).toBe(
      "Couldn't update the agent: no space. Next try at 07:05.",
    );
    expect(agentUpdateText({ state: "unreachable", reason: "incus_agent" })).toContain("Couldn't reach the agent");
  });
  it("offers Update now except when current or under way", () => {
    expect(canUpdateNow({ state: "failed" })).toBe(true);
    expect(canUpdateNow({ state: "waiting", reason: "jobs" })).toBe(true);
    expect(canUpdateNow({ state: "disabled" })).toBe(true);
    expect(canUpdateNow({ state: "updating" })).toBe(false);
    expect(canUpdateNow({ state: "current" })).toBe(false);
    expect(canUpdateNow(undefined)).toBe(false);
  });
  it("shows the clock in local time with two digits", () => {
    expect(clock(new Date(2026, 0, 1, 9, 3).toISOString())).toBe("09:03");
  });
});

import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { beforeEach } from "vitest";
import { AgentUpdateLine } from "../src/components/AgentUpdate";
import type { Machine } from "../src/api/types";
import { fail, renderApp, signIn, stubApi, sync } from "./helpers";

const machine = (update: unknown): Machine =>
  ({
    name: "web",
    state: "running",
    type: "container",
    box: "b",
    autostart: true,
    orphaned: false,
    spec_pending: false,
    instance: "shop-web",
    agent: { version: "1", current: false, update },
  }) as Machine;

describe("AgentUpdateLine", () => {
  beforeEach(async () => {
    await signIn();
  });

  it("renders nothing for a current agent", () => {
    stubApi();
    renderApp(() => <AgentUpdateLine env="shop" m={machine({ state: "current" })} />);
    expect(screen.queryByTestId("agent-update")).toBeNull();
  });

  it("Update now posts to the machine and does not send force", async () => {
    const calls = stubApi((url, init) =>
      url.endsWith("/machines/web/:update-agent") && init.method === "POST" ? sync({ state: "updating" }) : undefined,
    );
    renderApp(() => <AgentUpdateLine env="shop" m={machine({ state: "failed", detail: "boom" })} />);
    await userEvent.click(screen.getByRole("button", { name: "Update now" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith(":update-agent"))).toBe(true));
    expect(JSON.parse(String(calls.find((c) => c.url.endsWith(":update-agent"))!.init?.body ?? "{}"))).toEqual({});
  });

  it("asks before forcing when a terminal is open, and then sends force", async () => {
    let n = 0;
    const calls = stubApi((url, _init) => {
      if (!url.endsWith(":update-agent")) return undefined;
      return n++ === 0 ? fail(409, "a terminal is open", { code: "terminal_open" }) : sync({ state: "updating" });
    });
    renderApp(() => <AgentUpdateLine env="shop" m={machine({ state: "waiting", reason: "windows_terminal" })} />);
    await userEvent.click(screen.getByRole("button", { name: "Update now" }));
    expect(await screen.findByText(/terminal is open and the update may end it/)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Update anyway" }));
    await waitFor(() => expect(calls.filter((c) => c.url.endsWith(":update-agent")).length).toBe(2));
    expect(JSON.parse(String(calls.filter((c) => c.url.endsWith(":update-agent"))[1]!.init?.body))).toEqual({
      force: true,
    });
  });
});

describe("agentChip", () => {
  const a = (current: boolean, update?: Record<string, unknown>) => ({ version: "0.5.0", current, update }) as never;
  it("says up to date, outdated, and each update state in a few words", () => {
    expect(agentChip(undefined)).toBeUndefined();
    expect(agentChip(a(true))).toEqual({ text: "Agent up to date", kind: "ok" });
    expect(agentChip(a(false))).toEqual({ text: "Agent outdated", kind: "warn" });
    expect(agentChip(a(false, { state: "updating" }))?.text).toBe("Agent updating");
    expect(agentChip(a(false, { state: "waiting", reason: "jobs", jobs: 2 }))?.text).toBe("Agent update waiting");
    expect(agentChip(a(false, { state: "failed" }))?.kind).toBe("warn");
    expect(agentChip(a(false, { state: "unreachable" }))).toEqual({ text: "Agent unreachable", kind: "bad" });
    expect(agentChip(a(false, { state: "disabled" }))?.text).toBe("Agent outdated, updates off");
    expect(agentChip(a(true, { state: "current" }))?.text).toBe("Agent up to date");
  });
});
