import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createSignal } from "solid-js";
import { Router } from "@solidjs/router";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";

const view = vi.hoisted(() => ({ props: undefined as any }));
vi.mock("../src/screen", () => ({
  LEAVE_KEYS: "Shift+Escape",
  ScreenView: (p: any) => {
    view.props = p;
    return <canvas aria-label="Screen" tabindex="0" />;
  },
}));

import { finishedWhy, ScreenTab } from "../src/pages/machine/ScreenTab";
import type { Environment, Machine, ScreenInfo } from "../src/api/types";
import real from "../mock/keyboard-layouts.json";
import { fail, signIn, stubApi as stubApiOnly, sync } from "./helpers";

const stubApi = (...h: Parameters<typeof stubApiOnly>) =>
  stubApiOnly((url) => (url.endsWith("/keyboard-layouts") ? sync(real) : undefined), ...h);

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
const WATCH = {
  id: "a".repeat(32),
  kind: "desktop",
  ticket: "t",
  password: "",
  expires_at: T,
  read_only: true,
  client: "Claude Code",
};
const OWN = { id: "b".repeat(32), kind: "desktop", ticket: "u", password: "", expires_at: T };
const NO_CONSOLE: ScreenInfo = {
  kind: "console",
  available: false,
  windows: false,
  reason: "A container has no display of its own: open its desktop instead.",
};
const DESKTOP: ScreenInfo = {
  kind: "desktop",
  available: true,
  windows: true,
  running: true,
  size: { width: 1280, height: 720 },
  keymap: "us",
};

let list: ScreenInfo[];
let held: any[];
let posts: any[];
let deletes: string[];
let postAnswer: (body: any) => ReturnType<typeof sync> | ReturnType<typeof fail>;

const heldScreen = (o: Record<string, unknown> = {}) => ({
  id: "scr_0123456789abcdef",
  environment: "shop",
  machine: "web",
  kind: "desktop",
  owner: "token:x",
  client: "Claude Code",
  state: "open",
  created_at: T,
  last_used_at: T,
  ...o,
});

function api() {
  posts = [];
  deletes = [];
  stubApi((url, init) => {
    if (url.endsWith("/mcp/screens")) return sync({ screens: held });
    if (url.endsWith("/screens") && init.method === "POST") {
      const body = JSON.parse(init.body as string);
      posts.push(body);
      return postAnswer(body);
    }
    if (init.method === "DELETE" && url.includes("/screens/")) {
      deletes.push(url);
      return sync(null, 204);
    }
    return url.endsWith("/screens") ? sync({ screens: list }) : undefined;
  });
}

function tab(active: () => boolean = () => true) {
  const m = machine();
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(() => (
    <QueryClientProvider client={qc}>
      <Router root={(p) => <>{p.children}</>}>
        {[{ path: "*", component: () => <ScreenTab env={env(m)} m={m} active={active()} /> }]}
      </Router>
    </QueryClientProvider>
  ));
}

/** The watch is open and the viewer has connected. */
async function watching() {
  api();
  tab();
  await waitFor(() => expect(view.props).toBeDefined());
  view.props.onState({ state: "connected" });
  await screen.findByText(/You're watching/);
}

beforeEach(async () => {
  await signIn();
  vi.spyOn(navigator, "language", "get").mockReturnValue("en");
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
    x: 0,
    y: 0,
    left: 0,
    top: 0,
    right: 1000,
    bottom: 600,
    width: 1000,
    height: 600,
    toJSON() {},
  });
  list = [NO_CONSOLE, DESKTOP];
  held = [heldScreen()];
  view.props = undefined;
  postAnswer = (b) => (b.watch ? sync(WATCH, 201) : sync(OWN, 201));
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
  localStorage.clear();
});

describe("a screen that an AI client holds is watched when the tab opens", () => {
  it("opens the watch by itself, with nothing but the kind and watch: true", async () => {
    await watching();
    expect(posts).toEqual([{ kind: "desktop", watch: true }]);
    expect(view.props.readOnly).toBe(true);
    expect(view.props.session.url).toContain(`/screens/${WATCH.id}/channel?ticket=t`);
  });

  it("says who is using it, and that you are watching, in one status line", async () => {
    await watching();
    const status = screen.getByRole("status", { name: "Screen state" });
    expect(status.textContent).toBe("Claude Code is using this desktop. You're watching.");
  });

  it('says that it connects while it does, and "You\'re watching" only once it has', async () => {
    api();
    tab();
    await waitFor(() => expect(view.props).toBeDefined());
    const status = screen.getByRole("status", { name: "Screen state" });
    expect(status.textContent).toContain("Connecting to watch the desktop...");
    expect(status.textContent).not.toContain("You're watching");
    view.props.onState({ state: "connected" });
    await screen.findByText(/You're watching/);
    expect(status.textContent).toBe("Claude Code is using this desktop. You're watching.");
  });

  it("gives Take over as the main button, keeps full screen, screenshot and fit, and drops everything that acts", async () => {
    await watching();
    const bar = screen.getByRole("group", { name: "Screen controls" });
    expect(within(bar).getByRole("button", { name: "Take over" }).className).toContain("primary");
    expect(within(bar).getByRole("button", { name: "Full screen" })).toBeTruthy();
    expect(within(bar).getByRole("button", { name: "Screenshot" })).toBeTruthy();
    const fit = within(bar).getByLabelText("Fit") as HTMLSelectElement;
    expect([...fit.options].map((o) => o.value)).toEqual(["scale", "none"]); // a watch never resizes the machine
    for (const name of [
      "Type in the screen",
      "Ctrl+Alt+Del",
      "Apps",
      "Run a command",
      "Stop desktop",
      /Keyboard layout/,
    ])
      expect(within(bar).queryByRole("button", { name })).toBeNull();
    expect(within(bar).queryByRole("switch")).toBeNull();
    expect(screen.queryByRole("button", { name: /Install|Restart/ })).toBeNull();
  });

  it("says what taking over does to the client before the press", async () => {
    await watching();
    const take = screen.getByRole("button", { name: "Take over" });
    const hint = document.getElementById(take.getAttribute("aria-describedby")!)!;
    expect(hint.textContent).toMatch(/ends Claude Code's use of the desktop/);
    expect(hint.textContent).toMatch(/Nothing in the machine is stopped/);
    expect(hint.textContent).toMatch(/is told that you did/);
  });

  it("takes over with take_over, and shows the normal screen without another click", async () => {
    await watching();
    await userEvent.click(screen.getByRole("button", { name: "Take over" }));
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1]).toMatchObject({ kind: "desktop", take_over: true });
    expect(posts[1].watch).toBeUndefined();
    await waitFor(() => expect(view.props.session.url).toContain(OWN.id));
    expect(view.props.readOnly).toBeFalsy();
    view.props.onState({ state: "connected" });
    expect(await screen.findByRole("button", { name: "Type in the screen" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Take over" })).toBeNull();
    expect(deletes.some((d) => d.includes(WATCH.id))).toBe(true); // the view is let go
  });

  it("is announced once, as a status and not an alert", async () => {
    await watching();
    expect(screen.queryAllByRole("alert")).toHaveLength(0);
    expect(screen.getAllByRole("status", { name: "Screen state" })).toHaveLength(1);
  });

  it("shows the client's name as short plain text", async () => {
    postAnswer = () => sync({ ...WATCH, client: `<img src=x onerror=1>${"n".repeat(100)}` }, 201);
    api();
    const { container } = tab();
    await waitFor(() => expect(view.props).toBeDefined());
    view.props.onState({ state: "connected" });
    const status = await screen.findByText(/You're watching/);
    expect(container.querySelector("img")).toBeNull();
    expect(status.textContent!.length).toBeLessThan(110);
  });

  it("leaves a place in the status line for when the client read the clipboard", async () => {
    held = [heldScreen({ clipboard_read_at: new Date(Date.now() - 2 * 60_000).toISOString() })];
    await watching();
    expect(screen.getByLabelText("Clipboard use").textContent).toBe("It read the clipboard 2 minutes ago.");
  });

  it("has no such line while the client has not read it", async () => {
    await watching();
    expect(screen.queryByLabelText("Clipboard use")).toBeNull();
  });

  it("opens the chooser, and no watch, when no client holds anything", async () => {
    held = [];
    api();
    tab();
    expect(await screen.findByRole("button", { name: "Open the desktop" })).toBeTruthy();
    expect(posts).toEqual([]);
  });

  it("does not watch what an ended client held", async () => {
    held = [heldScreen({ state: "ended", reason: "closed" })];
    api();
    tab();
    expect(await screen.findByRole("button", { name: "Open the desktop" })).toBeTruthy();
    expect(posts).toEqual([]);
  });

  it("goes to the chooser, with a word, when the client has gone by the time the watch is asked for", async () => {
    postAnswer = () => fail(409, "No AI client is using the desktop.", { code: "screen_not_held" });
    api();
    tab();
    expect(await screen.findByRole("button", { name: "Open the desktop" })).toBeTruthy();
    expect(screen.getByRole("status", { name: "Why the screen is closed" }).textContent).toMatch(
      /No AI client is using the desktop/,
    );
    expect(screen.queryAllByRole("alert")).toHaveLength(0);
  });

  it("says that the watchers are all taken, and offers to take over", async () => {
    postAnswer = () =>
      fail(409, 'The desktop of "web" has the most watchers it allows (8).', { code: "screen_watchers_full" });
    api();
    tab();
    expect(await screen.findByText(/has all the watchers it allows/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Take over the desktop" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Watch the desktop" })).toBeNull();
  });

  it("another failure is shown as it is, with Try again for a watch", async () => {
    postAnswer = () => fail(500, "The daemon is busy.");
    api();
    tab();
    expect(await screen.findByText(/The desktop couldn't be opened: The daemon is busy/)).toBeTruthy();
    postAnswer = (b) => (b.watch ? sync(WATCH, 201) : sync(OWN, 201));
    await userEvent.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1]).toEqual({ kind: "desktop", watch: true });
  });

  it("watches nothing for a screen that is not available", async () => {
    list = [NO_CONSOLE, { kind: "desktop", available: false, windows: false, reason: "The machine is not running." }];
    api();
    tab();
    await screen.findAllByText(/Not available/);
    expect(posts).toEqual([]);
  });

  it("does not open a watch while the tab is not on show, and does when it is", async () => {
    const [shown, setShown] = createSignal(false);
    api();
    tab(shown);
    await new Promise((r) => setTimeout(r, 200));
    expect(posts).toEqual([]);
    setShown(true);
    await waitFor(() => expect(posts).toHaveLength(1));
  });
});

describe("a watch ends", () => {
  it("4010 keeps the daemon's reason only where it adds something", async () => {
    for (const [reason, shown] of [
      ["idle for 10m0s", "Why: Idle for 10m0s."],
      ["its token was revoked or has expired", "Why: Its token was revoked or has expired."],
      ["another client took it over", "Why: Another client took it over."],
    ] as [string, string][]) {
      const { unmount } = render(() => (
        <p>{finishedWhy("client_finished", `The AI client has finished with the screen (${reason}).`)}</p>
      ));
      expect(screen.getByText(shown)).toBeTruthy();
      unmount();
    }
    expect(finishedWhy("client_finished", "The AI client has finished with the screen (closed by the client).")).toBe(
      "",
    );
    expect(finishedWhy("client_finished", "The AI client has finished with the screen.")).toBe("");
    expect(finishedWhy("person_took_over", "A person took the screen over.")).toBe("");
    expect(finishedWhy("client_finished", "The AI client has finished with the screen (<b>x</b>).")).toBe(
      "Why: <b>x</b>.",
    );
  });

  it("4010: says the client has finished, with Open, and does not open anything by itself", async () => {
    await watching();
    held = [];
    view.props.onState({
      state: "failed",
      code: "client_finished",
      message: "The AI client has finished with the screen (closed by the client).",
    });
    expect(await screen.findByText(/Claude Code has finished with the desktop/)).toBeTruthy();
    expect(screen.queryByText(/closed by the client/), "the page's sentence already says it").toBeNull();
    expect(screen.getByRole("status", { name: "The AI client has finished" }).textContent).toBe(
      "Claude Code has finished with the desktop.",
    );
    expect(screen.queryAllByRole("alert")).toHaveLength(0);
    expect(deletes, "the daemon ended the session itself: nothing to delete").toEqual([]);
    await new Promise((r) => setTimeout(r, 300));
    expect(posts).toHaveLength(1);
    await userEvent.click(screen.getByRole("button", { name: "Open the desktop" }));
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1].watch).toBeUndefined();
    expect(posts[1].take_over).toBeUndefined();
  });

  it("4011: says somebody else took the screen over", async () => {
    await watching();
    view.props.onState({ state: "failed", code: "person_took_over", message: "A person took the screen over." });
    expect(await screen.findByText(/Somebody else took the desktop over/)).toBeTruthy();
    expect(screen.queryByText(/A person took the screen over\./), "said once, in the page's words").toBeNull();
    expect(screen.queryByRole("button", { name: "Take over" })).toBeNull();
  });

  it("a lost connection offers Reconnect, which watches again, as for a screen of your own", async () => {
    await watching();
    view.props.onState({ state: "failed", code: "network", message: "The connection was lost." });
    const again = await screen.findByRole("button", { name: "Reconnect" });
    expect(screen.getByRole("alert").textContent).toMatch(/stopped working/);
    expect(deletes, "a lost connection leaves the session to be closed").toHaveLength(1);
    await userEvent.click(again);
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1]).toEqual({ kind: "desktop", watch: true });
  });

  it("the desktop stopping (an orderly close) offers Reconnect for a watch, too", async () => {
    await watching();
    view.props.onState({ state: "closed", reason: "the desktop was stopped" });
    await userEvent.click(await screen.findByRole("button", { name: "Reconnect" }));
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1]).toEqual({ kind: "desktop", watch: true });
  });
});

describe("an AI client takes the screen you had", () => {
  async function ownScreen() {
    held = [];
    api();
    tab();
    await userEvent.click(await screen.findByRole("button", { name: "Open the desktop" }));
    await waitFor(() => expect(view.props).toBeDefined());
    view.props.onState({ state: "connected" });
    await screen.findByRole("button", { name: "Type in the screen" });
  }

  it("4001: goes over to watching by itself, with a message, and no alert on the way", async () => {
    await ownScreen();
    held = [heldScreen()];
    view.props.onState({
      state: "failed",
      code: "taken_over",
      message: "an AI client (Claude Code) took the desktop over",
    });
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1]).toEqual({ kind: "desktop", watch: true });
    expect(screen.queryByText(/Screen closed/)).toBeNull();
    expect(deletes, "the daemon ended the session itself").toEqual([]);
    expect(screen.queryByText(/stopped working/)).toBeNull();
    await waitFor(() => expect(view.props.readOnly).toBe(true));
    await screen.findByText(/Connecting to watch the desktop/); // the watch's own viewer, not the one that was taken over
    view.props.onState({ state: "connected" });
    expect(await screen.findByText(/Claude Code took the desktop over\. You're watching\./)).toBeTruthy();
    // the reason is a notice behind the button of the status line, not on the picture; the tag is in the line too
    expect(document.querySelector(".screen-status-row .screen-tag")?.textContent).toBe("Watching");
    expect(document.querySelector(".screen-stagebox .screen-tag")).toBeNull();
    expect((document.getElementById("screen-notes") as HTMLElement).hidden).toBe(true);
    await userEvent.click(screen.getByRole("button", { name: "1 notice" }));
    expect(screen.getByLabelText("Why you are watching").textContent).toMatch(
      /^An AI client \(Claude Code\) took the desktop over/,
    );
    expect(screen.queryAllByRole("alert")).toHaveLength(0);
    expect(screen.queryByRole("button", { name: "Type in the screen" })).toBeNull();
    expect(screen.getByRole("button", { name: "Take over" })).toBeTruthy();
  });

  it("4001 and the client has finished already: the chooser says so", async () => {
    await ownScreen();
    postAnswer = () => fail(409, "No AI client is using the desktop.", { code: "screen_not_held" });
    view.props.onState({
      state: "failed",
      code: "taken_over",
      message: "an AI client (Claude Code) took the desktop over",
    });
    expect(await screen.findByRole("button", { name: "Open the desktop" })).toBeTruthy();
    expect(screen.getByRole("status", { name: "Why the screen is closed" }).textContent).toMatch(
      /took the desktop over.*finished/,
    );
  });
});

describe("a watch that is out of sight", () => {
  const MIN = 60_000;
  const hidden = (h: boolean) => {
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => (h ? "hidden" : "visible") });
    document.dispatchEvent(new Event("visibilitychange"));
  };
  afterEach(() => hidden(false));

  it("is closed after ten minutes and watched again on return, as a watch", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const [shown, setShown] = createSignal(true);
    api();
    tab(shown);
    await waitFor(() => expect(view.props).toBeDefined());
    view.props.onState({ state: "connected" });
    await screen.findByText(/You're watching/);
    setShown(false);
    await vi.advanceTimersByTimeAsync(10 * MIN + 100);
    await waitFor(() => expect(deletes).toHaveLength(1));
    await vi.advanceTimersByTimeAsync(30 * MIN);
    expect(posts).toHaveLength(1);
    setShown(true);
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1]).toEqual({ kind: "desktop", watch: true });
  });
});
