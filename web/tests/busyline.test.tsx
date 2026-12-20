import { beforeEach, describe, expect, it } from "vitest";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { BusyLine } from "../src/components/MachineParts";
import { renderApp, runningOps, serverReady, signIn, stubApi, sync } from "./helpers";

beforeEach(async () => {
  await signIn();
});

const ops = [{ id: "op1", action: "up", status: "running", created_at: "x" }];

describe("BusyLine", () => {
  it("is a pill that opens a menu with View log and, last, Cancel", async () => {
    stubApi(serverReady, runningOps(ops));
    renderApp(() => <BusyLine id="op1" />);
    const pill = await screen.findByRole("button", { name: "up running: actions" });
    expect(screen.queryByRole("menuitem")).toBeNull();
    expect(pill.textContent).toContain("up running");
    await userEvent.click(pill);
    const items = await screen.findAllByRole("menuitem");
    expect(items.map((i) => i.textContent?.trim())).toEqual(["View log", "Cancel"]);
    expect(items[1]!.className).toContain("danger");
  });

  it("opens with the keyboard, moves with the arrows and closes on Escape, returning focus", async () => {
    stubApi(serverReady, runningOps(ops));
    renderApp(() => <BusyLine id="op1" />);
    const pill = await screen.findByRole("button", { name: "up running: actions" });
    pill.focus();
    await userEvent.keyboard("{Enter}");
    await screen.findAllByRole("menuitem");
    await userEvent.keyboard("{ArrowDown}");
    expect(document.activeElement?.getAttribute("role")).toBe("menuitem");
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menuitem")).toBeNull());
    expect(document.activeElement).toBe(pill);
  });

  it("cancels the operation from the menu", async () => {
    const calls = stubApi(serverReady, runningOps(ops), (url) =>
      url.includes("/operations/op1") ? sync({}) : undefined,
    );
    renderApp(() => <BusyLine id="op1" />);
    await userEvent.click(await screen.findByRole("button", { name: /actions/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "Cancel" }));
    await waitFor(() =>
      expect(calls.some((c) => c.url.includes("/operations/op1") && c.init.method === "DELETE")).toBe(true),
    );
  });

  it("still works when the operation is unknown", async () => {
    stubApi(serverReady, runningOps([]));
    renderApp(() => <BusyLine id="gone" />);
    const pill = await screen.findByRole("button", { name: "Busy: actions" });
    await userEvent.click(pill);
    expect((await screen.findAllByRole("menuitem")).length).toBe(2);
  });
});
