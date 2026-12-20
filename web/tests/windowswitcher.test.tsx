import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createSignal, Suspense } from "solid-js";
import { render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { WindowSwitcher } from "../src/components/screen/WindowSwitcher";
import type { Note } from "../src/lib/windows";
import { fail, signIn, stubApi, sync } from "./helpers";

const win = (id: number, o: Record<string, unknown> = {}) => ({ id, x: 0, y: 0, width: 100, height: 100, ...o });
let windows: any[];
let calls: ReturnType<typeof stubApi>;
let focusScreen: ReturnType<typeof vi.fn<() => void>>;
let onSwitch: (url: string, init: RequestInit) => any;

/** Set when the page's Suspense boundary showed its fallback: the whole screen is hidden then, and its keyboard focus lost. */
let suspended = false;
/** The Suspense fallback's text; showing it records that the boundary fell back. */
const loading = () => {
  suspended = true;
  return "loading";
};

function setup(o: { handlers?: Parameters<typeof stubApi>; readOnly?: boolean } = {}) {
  suspended = false;
  calls = stubApi(...(o.handlers ?? []), (url, init) => {
    if (url.includes("/desktop/windows")) return sync({ width: 1920, height: 1080, windows });
    if (url.includes("/desktop/apps"))
      return sync({
        apps: [
          { id: "foot.desktop", name: "Terminal" },
          { id: "firefox.desktop", name: "Web Browser" },
        ],
      });
    if (url.endsWith("/desktop/:switch") || url.endsWith("/desktop/:close")) return onSwitch(url, init);
    return undefined;
  });
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const [note, setNote] = createSignal<Note>();
  focusScreen = vi.fn<() => void>();
  const [shown, setShown] = createSignal(true);
  const r = render(() => (
    <QueryClientProvider client={qc}>
      <Suspense fallback={<p>{loading()}</p>}>
        {shown() && (
          <WindowSwitcher env="shop" machine="web" focusScreen={focusScreen} setNote={setNote} readOnly={o.readOnly} />
        )}
      </Suspense>
    </QueryClientProvider>
  ));
  return { ...r, hide: () => setShown(false), note };
}
const posts = (suffix: string) => calls.filter((c) => c.url.endsWith(suffix) && c.init.method === "POST");

beforeEach(async () => {
  await signIn();
  windows = [
    win(2, { title: "~ : zsh", app: "foot.desktop", app_id: "foot", last_use: 5, focused: true }),
    win(1, { title: "Docs", app: "firefox.desktop", app_id: "firefox", last_use: 3 }),
  ];
  onSwitch = (url) =>
    url.endsWith(":switch") ? sync({ window: win(1), focus: win(1) }) : sync({ outcome: "closed", window: win(1) });
});
afterEach(() => vi.unstubAllGlobals());

describe("WindowSwitcher, read only (a watch)", () => {
  it("lists the windows and has nothing to press: no raising, no closing", async () => {
    setup({ readOnly: true });
    const list = await screen.findByRole("list", { name: "Open windows" });
    await waitFor(() => expect(list.textContent).toContain("Web Browser"));
    expect(within(list).getAllByRole("listitem")).toHaveLength(2);
    expect(within(list).queryAllByRole("button")).toHaveLength(0);
    expect(screen.queryByRole("button", { name: /Close/ })).toBeNull();
    expect(list.textContent).toContain("has the keyboard"); // which window has the client's keyboard is still said
    expect(within(list).getByText("Terminal", { exact: false }).closest("[aria-current]")).toBeTruthy();
  });

  it("an empty list does not tell the person to start an app", async () => {
    windows = [];
    setup({ readOnly: true });
    expect((await screen.findByRole("status", { name: "Windows list" })).textContent).toBe("No windows are open.");
  });
});

describe("WindowSwitcher", () => {
  it("lists the windows in a stable order, with the application's name, the title and which has the keyboard", async () => {
    setup();
    const list = await screen.findByRole("list", { name: "Open windows" });
    await waitFor(() => expect(list.textContent).toContain("Web Browser")); // the menu's names arrive a moment after the list
    const items = within(list).getAllByRole("listitem");
    expect(items).toHaveLength(2);
    // by window id: Docs (1) before the terminal (2), whatever the stacking order says
    expect(items[0]!.textContent).toContain("Web Browser");
    expect(items[0]!.textContent).toContain("Docs");
    expect(items[1]!.textContent).toContain("Terminal");
    const current = within(list).getByRole("button", { current: true });
    expect(current.textContent).toContain("Terminal");
    expect(current.textContent).toContain("has the keyboard");
    expect(screen.getByText("2 open")).toBeTruthy();
    expect(screen.getByRole("status", { name: "Keyboard" }).textContent).toBe("The keyboard is in Terminal: ~ : zsh.");
  });

  it("never makes the page's Suspense boundary show its fallback: the screen beside the list would be hidden, and lose the keyboard", async () => {
    // The menu's names are a query whose key changes when a window of an application the menu doesn't know appears.
    setup();
    await screen.findByRole("list", { name: "Open windows" });
    await waitFor(() => expect(calls.filter((c) => c.url.includes("/desktop/apps")).length).toBe(1));
    windows = [...windows, win(3, { title: "New", app: "kitty.desktop", app_id: "kitty", last_use: 7 })];
    await waitFor(() => expect(calls.filter((c) => c.url.includes("/desktop/apps")).length).toBeGreaterThan(1), {
      timeout: 8000,
    });
    await waitFor(() =>
      expect(within(screen.getByRole("list", { name: "Open windows" })).getAllByRole("listitem")).toHaveLength(3),
    );
    expect(suspended).toBe(false);
  });

  it("keeps a window's button, and the keyboard focus on it, when the list changes around it", async () => {
    setup();
    const list = await screen.findByRole("list", { name: "Open windows" });
    const first = within(list).getAllByRole("listitem")[0]!.querySelector("button")!;
    first.focus();
    await waitFor(() => expect(list.textContent).toContain("Web Browser")); // the menu's names arrive: the rows are renamed in place
    expect(within(list).getAllByRole("listitem")[0]!.querySelector("button")).toBe(first);
    expect(document.activeElement).toBe(first);
  });

  it("shows dialogs under their window", async () => {
    windows = [
      win(1, { title: "Editor", app_id: "gedit" }),
      win(2, { parent_id: 1, modal: true, title: "Save changes?", app_id: "gedit", focused: true }),
    ];
    setup();
    const dialogs = await screen.findByRole("list", { name: "Dialogs of gedit: Editor" });
    expect(within(dialogs).getByRole("button", { name: /^gedit Save changes\?/ }).textContent).toContain("dialog");
  });

  it("raises a window on a click and gives the keyboard back to the screen", async () => {
    const u = userEvent.setup();
    setup();
    await u.click(await screen.findByRole("button", { name: /^(Web Browser|firefox) Docs/ }));
    await new Promise((r) => setTimeout(r, 200));
    console.log(
      "CALLS",
      calls.map((c) => `${c.init.method ?? "GET"} ${c.url}`),
    );
    await waitFor(() => expect(focusScreen).toHaveBeenCalledTimes(1));
    expect(posts(":switch")).toHaveLength(1);
    expect(JSON.parse(String(posts(":switch")[0]!.init.body))).toEqual({ window: 1 });
  });

  it("says when someone is moving a window, and does not give the keyboard to the screen then", async () => {
    const u = userEvent.setup();
    onSwitch = () => fail(409, "A window is being moved.", { code: "user_busy" });
    const s = setup();
    await u.click(await screen.findByRole("button", { name: /^(Web Browser|firefox) Docs/ }));
    await waitFor(() => expect(s.note()?.text).toMatch(/moving or resizing a window/));
    expect(focusScreen).not.toHaveBeenCalled();
  });

  it("says when the window is gone", async () => {
    const u = userEvent.setup();
    onSwitch = () => fail(404, "no window 1");
    const s = setup();
    await u.click(await screen.findByRole("button", { name: /^(Web Browser|firefox) Docs/ }));
    await waitFor(() => expect(s.note()?.text).toMatch(/^(Web Browser|firefox): Docs is gone\.$/));
  });

  it("closes a window with one request and says nothing when it closed", async () => {
    const u = userEvent.setup();
    const s = setup();
    await u.click(await screen.findByRole("button", { name: /^Close (Web Browser|firefox): Docs/ }));
    await waitFor(() => expect(posts(":close")).toHaveLength(1));
    expect(JSON.parse(String(posts(":close")[0]!.init.body))).toEqual({ window: 1 });
    expect(s.note()).toBeUndefined();
  });

  it("after a close that opened a question, says the program may be asking something, and does not ask again", async () => {
    const u = userEvent.setup();
    onSwitch = () => sync({ outcome: "dialog", window: win(1), dialogs: [win(3, { parent_id: 1 })] });
    const s = setup();
    await u.click(await screen.findByRole("button", { name: /^Close (Web Browser|firefox): Docs/ }));
    await waitFor(() => expect(s.note()?.text).toMatch(/may be asking something/));
    expect(s.note()?.text).toMatch(/not repeated/);
    expect(posts(":close")).toHaveLength(1);
    expect(focusScreen).toHaveBeenCalled();
  });

  it("after a close that did nothing, says so in the same way", async () => {
    const u = userEvent.setup();
    onSwitch = () => sync({ outcome: "nothing", window: win(1) });
    const s = setup();
    await u.click(await screen.findByRole("button", { name: /^Close (Web Browser|firefox): Docs/ }));
    await waitFor(() => expect(s.note()?.text).toMatch(/did not close yet/));
    expect(posts(":close")).toHaveLength(1);
  });

  it("shows hostile titles as text, cleaned and cut", async () => {
    windows = [win(1, { title: "<img src=x onerror=alert(1)>‮elif\u0007" + "x".repeat(300), app_id: "evil" })];
    setup();
    const b = await screen.findByRole("button", { name: /^evil <img src=x/ });
    expect(b.querySelector("img")).toBeNull();
    expect(b.textContent).not.toMatch(/[‮\u0007]/);
    const title = b.querySelector(".win-title") as HTMLElement;
    expect(Array.from(title.textContent!).length).toBeLessThanOrEqual(80);
    expect(title.getAttribute("dir")).toBe("auto");
  });

  it("says there are no windows, and says why a list can't be had", async () => {
    windows = [];
    setup();
    expect(await screen.findByText(/No windows are open/)).toBeTruthy();
  });

  it("says the list can't be updated when the desktop doesn't answer, and tries again by itself", async () => {
    setup({
      handlers: [(url) => (url.includes("/desktop/windows") ? fail(409, "The desktop isn't running.") : undefined)],
    });
    expect(await screen.findByText(/The list of windows can't be updated now/)).toBeTruthy();
    expect(screen.getByText(/asked for again by itself/)).toBeTruthy();
  });

  it("asks nothing more once it is gone", async () => {
    const s = setup();
    await screen.findByRole("list", { name: "Open windows" });
    s.hide();
    const n = calls.filter((c) => c.url.includes("/desktop/windows")).length;
    await new Promise((r) => setTimeout(r, 300));
    expect(calls.filter((c) => c.url.includes("/desktop/windows")).length).toBe(n);
  });
});
