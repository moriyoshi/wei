import { beforeEach, describe, expect, it } from "vitest";
import { createSignal } from "solid-js";
import { Route, Router } from "@solidjs/router";
import { fireEvent, render, screen } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { TerminalLink } from "../src/components/TerminalLink";
import type { Environment, Machine } from "../src/api/types";

const T = "2026-01-01T00:00:00Z";
const machine = (o: Partial<Machine> = {}): Machine => ({
  name: "web",
  state: "running",
  type: "container",
  box: "b",
  autostart: true,
  orphaned: false,
  spec_pending: false,
  agent: { version: "1", current: true },
  ...o,
});
const env = (m: Machine): Environment => ({
  name: "shop",
  project_path: "/p",
  spec_updated_at: T,
  host_steps: false,
  machines: [m],
});

function show(m: () => Machine, props: { named?: boolean; primary?: boolean } = {}) {
  history.replaceState(null, "", "/start");
  return render(() => (
    <Router>
      <Route path="/start" component={() => <TerminalLink env={env(m())} m={m()} {...props} />} />
      <Route path="*" component={() => <p>elsewhere: {location.pathname}</p>} />
    </Router>
  ));
}
const link = () => screen.getByRole("link", { name: /Open terminal/ });

beforeEach(() => history.replaceState(null, "", "/"));

describe("TerminalLink", () => {
  it("is a real link to the terminal while the machine is ready", () => {
    show(() => machine(), { primary: true });
    expect(link().getAttribute("href")).toBe("/environments/shop/machines/web/terminal");
    expect(link().className).toContain("primary");
    expect(link().getAttribute("aria-disabled")).toBeNull();
    expect(screen.queryByText(/Terminal unavailable/)).toBeNull();
  });

  it("encodes names in the address", () => {
    history.replaceState(null, "", "/start");
    render(() => (
      <Router>
        <Route
          path="/start"
          component={() => <TerminalLink env={{ ...env(machine()), name: "a b" }} m={machine({ name: "c/d" })} />}
        />
      </Router>
    ));
    expect(link().getAttribute("href")).toBe("/environments/a%20b/machines/c%2Fd/terminal");
  });

  it("says why it is off, on screen and to assistive technology, and has no address", () => {
    show(() => machine({ state: "poweroff" }));
    expect(link().getAttribute("href")).toBeNull();
    expect(link().getAttribute("aria-disabled")).toBe("true");
    expect(link().className).not.toContain("primary");
    const why = screen.getByText("Terminal unavailable: It isn't running.");
    expect(link().getAttribute("aria-describedby")).toBe(why.id);
  });

  it("waits for the guest agent", () => {
    show(() => machine({ agent: undefined }));
    expect(screen.getByText("Terminal unavailable: Its guest agent isn't ready yet.")).toBeTruthy();
  });

  it("turns on by itself, as the same element, so the focus stays", () => {
    const [m, setM] = createSignal(machine({ state: "poweroff" }));
    show(m);
    const before = link();
    before.focus();
    expect(document.activeElement).toBe(before);
    setM(machine());
    expect(link()).toBe(before);
    expect(before.getAttribute("href")).toBe("/environments/shop/machines/web/terminal");
    expect(document.activeElement).toBe(before);
  });

  it("can be reached with the keyboard while off, and Enter does nothing", async () => {
    show(() => machine({ state: "poweroff" }));
    await userEvent.tab();
    expect(document.activeElement).toBe(link());
    await userEvent.keyboard("{Enter}");
    expect(location.pathname).toBe("/start");
  });

  it("opens inside the app on a plain click and on Enter", async () => {
    show(() => machine());
    await userEvent.click(link());
    expect(location.pathname).toBe("/environments/shop/machines/web/terminal");
    history.replaceState(null, "", "/start");
    document.body.innerHTML = "";
    show(() => machine());
    link().focus();
    await userEvent.keyboard("{Enter}");
    expect(location.pathname).toBe("/environments/shop/machines/web/terminal");
  });

  it("leaves modified clicks to the browser, which opens a new tab", () => {
    show(() => machine());
    for (const init of [{ ctrlKey: true }, { metaKey: true }, { shiftKey: true }, { button: 1 }]) {
      const notCancelled = fireEvent.click(link(), init);
      expect(notCancelled, JSON.stringify(init)).toBe(true);
    }
    expect(location.pathname).toBe("/start");
  });

  it("names the machine when asked to", () => {
    show(() => machine(), { named: true });
    expect(screen.getByRole("link", { name: "Open terminal in web" })).toBeTruthy();
  });
});
