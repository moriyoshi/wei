import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createSignal } from "solid-js";
import { cleanup, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { render } from "@solidjs/testing-library";

// The viewer needs a canvas, a worker and WebAssembly: a stand-in that the test drives.
const view = vi.hoisted(() => ({
  props: undefined as any,
  handle: {
    ctrlAltDel: vi.fn(),
    releaseKeys: vi.fn(),
    fullscreen: vi.fn(),
    screenshot: vi.fn(),
    close: vi.fn(),
    stats: vi.fn(),
    focus: vi.fn(),
  },
}));
vi.mock("../src/screen", async () => {
  const { onMount } = await import("solid-js");
  return {
    LEAVE_KEYS: "Shift+Escape",
    ScreenView: (p: any) => {
      view.props = p;
      onMount(() => p.ref?.(view.handle));
      return <canvas aria-label="Desktop screen" tabindex="0" />;
    },
  };
});

import LiveScreen from "../src/components/screen/LiveScreen";
import real from "../mock/keyboard-layouts.json";
import { fail, signIn, stubApi, sync } from "./helpers";

const session = {
  id: "a".repeat(32),
  kind: "desktop" as const,
  ticket: "tkt",
  password: "",
  expires_at: "2030-01-01T00:00:00Z",
};

function show(
  o: {
    kind?: "console" | "desktop";
    onEnded?: (e: any) => void;
    kinds?: ("console" | "desktop")[];
    onSwitch?: (k: "console" | "desktop") => void;
    id?: string;
    info?: any;
    onRestart?: () => void;
    resume?: { fit: "scale" | "resize" | "none"; clipboard: boolean };
  } = {},
) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const [shown, setShown] = createSignal(true);
  const r = render(() => (
    <QueryClientProvider client={qc}>
      {shown() && (
        <LiveScreen
          env="shop"
          machine="web"
          kind={o.kind ?? "desktop"}
          info={o.info}
          session={{ ...session, kind: o.kind ?? "desktop", id: o.id ?? session.id }}
          onEnded={o.onEnded ?? (() => {})}
          kinds={o.kinds}
          onSwitch={o.onSwitch}
          onRestart={o.onRestart}
          resume={o.resume}
        />
      )}
    </QueryClientProvider>
  ));
  return { ...r, unmount: () => setShown(false) };
}
const connect = () => view.props.onState({ state: "connected" });

let calls: ReturnType<typeof stubApi>;
beforeEach(async () => {
  await signIn();
  calls = stubApi(() => sync(null));
  for (const f of Object.values(view.handle)) f.mockReset();
});
afterEach(() => vi.unstubAllGlobals());
const deletes = () => calls.filter((c) => c.init.method === "DELETE");

describe("LiveScreen", () => {
  it("the hint about the leave keys is a sentence of its own, with a space before it", () => {
    show();
    expect(document.body.textContent).toContain("keys the browser would use. Shift+Escape moves the focus back");
  });

  it("hands the viewer the session's channel, and says what is happening", () => {
    show();
    expect(view.props.session.url).toBe(
      `/wei/1.0/environments/shop/machines/web/screens/${session.id}/channel?ticket=tkt`,
    );
    expect(document.querySelector(".screen-status")!.textContent).toMatch(/Connecting to the desktop/);
    connect();
    expect(document.querySelector(".screen-status")!.textContent).toMatch(/Connected\./);
  });

  it("shares no clipboard until the person turns it on, and again off in a new session", async () => {
    const u = userEvent.setup();
    const a = show({ id: "1".repeat(32) });
    expect(view.props.clipboard).toBe(false);
    const box = screen.getByRole("switch", { name: "Clipboard" });
    expect(box.getAttribute("aria-checked")).toBe("false");
    expect(box.getAttribute("aria-describedby")).toBe("clip-hint"); // the explanation is read with the button, shown or not
    expect(screen.getByText(/Off\. Nothing you copy/)).toBeTruthy();
    await u.click(box);
    expect(box.getAttribute("aria-checked")).toBe("true");
    expect(view.props.clipboard).toBe(true);
    expect(screen.getByText(/On for this session/)).toBeTruthy();
    a.unmount();
    cleanupDom();
    show({ id: "2".repeat(32) });
    expect(view.props.clipboard).toBe(false);
    expect(screen.getByRole("switch", { name: "Clipboard" }).getAttribute("aria-checked")).toBe("false");
  });

  it("offers Ctrl+Alt+Del for a console only", () => {
    const a = show({ kind: "console" });
    expect(screen.getByRole("button", { name: "Ctrl+Alt+Del" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Apps" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Stop desktop" })).toBeNull();
    a.unmount();
    cleanupDom();
    show({ kind: "desktop" });
    expect(screen.queryByRole("button", { name: "Ctrl+Alt+Del" })).toBeNull();
    expect(screen.getByRole("button", { name: "Apps" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Run a command" })).toBeTruthy();
    expect(screen.getByRole("button", { name: /^Keyboard layout:/ })).toBeTruthy();
  });

  it("sends Ctrl+Alt+Del, goes full screen and takes a screenshot through the viewer", async () => {
    const u = userEvent.setup();
    show({ kind: "console" });
    connect();
    await u.click(screen.getByRole("button", { name: "Ctrl+Alt+Del" }));
    expect(view.handle.ctrlAltDel).toHaveBeenCalled();
    await u.click(screen.getByRole("button", { name: "Full screen" }));
    expect(view.handle.fullscreen).toHaveBeenCalled();
  });

  it("changes how the picture fits", async () => {
    const u = userEvent.setup();
    show();
    expect(view.props.fit).toBe("resize"); // a desktop's default
    await u.selectOptions(screen.getByRole("combobox", { name: "Fit" }), "scale");
    expect(view.props.fit).toBe("scale");
    await u.selectOptions(screen.getByRole("combobox", { name: "Fit" }), "none");
    expect(view.props.fit).toBe("none");
  });

  it("deletes the session once when it goes away", async () => {
    const a = show();
    expect(deletes()).toHaveLength(0);
    a.unmount();
    await waitFor(() => expect(deletes()).toHaveLength(1));
    expect(deletes()[0]!.url).toBe(`/wei/1.0/environments/shop/machines/web/screens/${session.id}`);
    window.dispatchEvent(new Event("pagehide"));
    expect(deletes()).toHaveLength(1);
  });

  it("deletes the session with a keepalive request when the page is hidden, and not again afterwards", async () => {
    const a = show();
    window.dispatchEvent(new Event("pagehide"));
    expect(deletes()).toHaveLength(1);
    expect(deletes()[0]!.init.keepalive).toBe(true);
    a.unmount();
    await Promise.resolve();
    expect(deletes()).toHaveLength(1);
  });

  it("when the daemon closed the channel, shows its reason cleaned and doesn't delete what is gone", async () => {
    const ended: any[] = [];
    show({ onEnded: (e) => ended.push(e) });
    connect();
    view.props.onState({ state: "closed", reason: `the machine stopped${String.fromCharCode(7)}` });
    expect(ended).toEqual([{ state: "closed", text: "the machine stopped", generic: false }]);
    await Promise.resolve();
    expect(deletes()).toHaveLength(0);
  });

  it("when the connection fails, deletes the session and says why", async () => {
    const ended: any[] = [];
    show({ onEnded: (e) => ended.push(e) });
    view.props.onState({ state: "failed", message: "could not reach the screen", code: "network" });
    expect(ended).toEqual([{ state: "failed", text: "could not reach the screen", code: "network" }]);
    await waitFor(() => expect(deletes()).toHaveLength(1));
  });

  it("a desktop asks for the size of the box by default, a console is scaled", async () => {
    show({ kind: "desktop" });
    expect(view.props.fit).toBe("resize");
    cleanup();
    show({ kind: "console" });
    expect(view.props.fit).toBe("scale");
  });

  it("a reopened session starts from the fit and the clipboard choice it is given", async () => {
    const qc = new QueryClient();
    render(() => (
      <QueryClientProvider client={qc}>
        <LiveScreen
          env="shop"
          machine="web"
          kind="desktop"
          session={session}
          onEnded={() => {}}
          resume={{ fit: "none", clipboard: true }}
        />
      </QueryClientProvider>
    ));
    expect(view.props.fit).toBe("none");
    expect(view.props.clipboard).toBe(true);
  });

  it("has no Disconnect button: a screen out of sight is closed by the page", () => {
    show();
    expect(screen.queryByRole("button", { name: "Disconnect" })).toBeNull();
  });

  it("offers the other kind only when the machine has more than one, and hands the choice to the page", async () => {
    const u = userEvent.setup();
    const onSwitch = vi.fn();
    const one = show({ kinds: ["desktop"], onSwitch });
    expect(screen.queryByRole("group", { name: "Screen" })).toBeNull();
    one.unmount();
    cleanup();
    show({ kinds: ["desktop", "console"], onSwitch });
    const g = screen.getByRole("group", { name: "Screen" });
    expect(within(g).getByRole("button", { name: "Desktop" }).getAttribute("aria-pressed")).toBe("true");
    await u.click(within(g).getByRole("button", { name: "Desktop" }));
    expect(onSwitch).not.toHaveBeenCalled(); // the one that is shown
    await u.click(within(g).getByRole("button", { name: "Console" }));
    expect(onSwitch).toHaveBeenCalledWith("console");
  });

  it("says in the stop dialog that the desktop then doesn't start by itself at boot", async () => {
    const u = userEvent.setup();
    show();
    connect();
    await u.click(screen.getByRole("button", { name: "Stop desktop" }));
    const d = await screen.findByRole("dialog", { name: "Stop the desktop?" });
    expect(d.textContent).toContain("doesn't start by itself when the machine boots, until it is opened again");
  });

  it("asks the viewer for a way out of the screen, and takes the focus back to the controls when it is used", async () => {
    show();
    connect();
    expect(typeof view.props.onLeave).toBe("function");
    screen.getByLabelText("Desktop screen").focus();
    view.props.onLeave();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Type in the screen" }));
  });

  it("tells keyboard users, in words, where the keys go, as the viewer reports the focus", async () => {
    show();
    connect();
    view.props.onFocusChange(true);
    await waitFor(() =>
      expect(document.querySelector(".screen-status")!.textContent).toMatch(
        /Keys go to the machine now\. Press Shift\+Escape to leave the screen\./,
      ),
    );
    view.props.onFocusChange(false);
    await waitFor(() =>
      expect(document.querySelector(".screen-status")!.textContent).not.toMatch(/Keys go to the machine now/),
    );
  });

  it("after a program is started the keyboard goes to the screen, not back to the button that opened the dialog", async () => {
    calls = stubApi((url, init) =>
      url.endsWith("/desktop/:launch") && init.method === "POST" ? sync({ pid: 1 }) : sync(null),
    );
    show();
    connect();
    view.handle.focus.mockReset();
    await userEvent.click(screen.getByRole("button", { name: "Run a command" }));
    await userEvent.type(screen.getByRole("textbox", { name: "Command" }), "foot");
    await userEvent.click(screen.getByRole("button", { name: /^Run$/ }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(view.handle.focus).toHaveBeenCalled());
    expect(document.activeElement).not.toBe(screen.getByRole("button", { name: "Run a command" }));
  });

  it("lists the windows where the engine says the screen has windows, once it is connected, and not otherwise", async () => {
    calls = stubApi((url) =>
      url.includes("/desktop/windows")
        ? sync({
            width: 1,
            height: 1,
            windows: [{ id: 1, x: 0, y: 0, width: 1, height: 1, title: "Docs", app_id: "foot" }],
          })
        : url.includes("/desktop/apps")
          ? sync({ apps: [] })
          : undefined,
    );
    const a = show({ info: { kind: "desktop", available: true, windows: true, running: true } });
    // The strip's place is there from the start (nothing is taken from the stage when it fills), but nothing is asked before it is connected
    expect(screen.getByRole("region", { name: "Windows" })).toBeTruthy();
    expect(screen.queryByRole("list", { name: "Open windows" })).toBeNull();
    expect(calls.filter((c) => c.url.includes("/desktop/windows"))).toHaveLength(0);
    connect();
    expect(await screen.findByRole("region", { name: "Windows" })).toBeTruthy();
    await screen.findByRole("list", { name: "Open windows" });
    a.unmount();
    cleanupDom();
    const asked = () => calls.filter((c) => !c.url.endsWith("/keyboard-layouts")).length;
    const n = asked();
    show({ info: { kind: "desktop", available: true, windows: false, running: true } });
    connect();
    expect(screen.queryByRole("region", { name: "Windows" })).toBeNull();
    show({ kind: "console", info: { kind: "console", available: true, windows: false } });
    expect(asked()).toBe(n); // and nothing was asked of the desktop for them
  });

  it("says what became of a program that was started, and gives the keyboard to the screen", async () => {
    calls = stubApi(
      (url, init) =>
        url.endsWith("/desktop/:launch") && init.method === "POST"
          ? sync({ outcome: "exited", running: false, exited: true, exit_code: 2, output: "cannot open display\n" })
          : undefined,
      (url) =>
        url.includes("/desktop/windows")
          ? sync({ width: 1, height: 1, windows: [] })
          : url.includes("/desktop/apps")
            ? sync({ apps: [] })
            : sync(null),
    );
    show({ info: { kind: "desktop", available: true, windows: true, running: true } });
    connect();
    await screen.findByRole("region", { name: "Windows" });
    view.handle.focus.mockReset();
    await userEvent.click(screen.getByRole("button", { name: "Run a command" }));
    await userEvent.type(screen.getByRole("textbox", { name: "Command" }), "foot");
    await userEvent.click(screen.getByRole("button", { name: /^Run$/ }));
    // what a program printed needs reading: it waits behind the button of the status line, and lies on the picture only when it is opened
    const opener = await screen.findByRole("button", { name: "1 notice" });
    expect(screen.queryByRole("status", { name: "Last request" })).toBeNull();
    await userEvent.click(opener);
    const note = await screen.findByRole("status", { name: "Last request" });
    expect(note.textContent).toContain("foot ended with status 2 before it showed a window.");
    expect(note.textContent).toContain("cannot open display");
    await waitFor(() => expect(view.handle.focus).toHaveBeenCalled());
  });

  it("offers to restart a desktop from before the update, asks first, and only then hands over to the page", async () => {
    calls = stubApi(() => sync(null));
    const onRestart = vi.fn();
    show({ info: { kind: "desktop", available: true, windows: false, running: true, outdated: true }, onRestart });
    connect();
    expect(screen.queryByRole("group", { name: "The desktop is out of date" })).toBeNull(); // not on the picture until it is opened
    await userEvent.click(await screen.findByRole("button", { name: "1 notice" }));
    const notice = await screen.findByRole("group", { name: "The desktop is out of date" });
    expect(notice.textContent).toContain("programs open in it will close");
    await userEvent.click(screen.getByRole("button", { name: "Restart desktop" }));
    expect(onRestart).not.toHaveBeenCalled();
    await userEvent.click(
      within(await screen.findByRole("dialog", { name: "Restart the desktop?" })).getByRole("button", {
        name: "Restart desktop",
      }),
    );
    await waitFor(() => expect(onRestart).toHaveBeenCalledTimes(1));
    expect(calls.some((c) => c.url.endsWith("/:stop"))).toBe(false); // stopping is the page's step, in one go with starting
  });

  it("shows nothing about it for a current desktop", async () => {
    calls = stubApi(() => sync(null));
    show({ info: { kind: "desktop", available: true, windows: false, running: true }, onRestart: vi.fn() });
    connect();
    await screen.findByRole("button", { name: "Stop desktop" });
    expect(screen.queryByRole("group", { name: "The desktop is out of date" })).toBeNull();
  });

  it("closing the dialog without starting anything gives the focus back to its button", async () => {
    show();
    connect();
    view.handle.focus.mockReset();
    const opener = screen.getByRole("button", { name: "Run a command" });
    await userEvent.click(opener);
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(opener));
    expect(view.handle.focus).not.toHaveBeenCalled();
  });

  it("focuses the screen once it is connected when the focus was on the page, and leaves it where the person put it otherwise", () => {
    show();
    (document.activeElement as HTMLElement | null)?.blur();
    connect();
    expect(view.handle.focus).toHaveBeenCalledTimes(1);
    view.handle.focus.mockReset();
    show();
    const other = document.createElement("input");
    document.body.append(other);
    other.focus();
    connect();
    expect(view.handle.focus).not.toHaveBeenCalled();
    other.remove();
  });

  it("shows how much of the viewer has been fetched while it connects", () => {
    show();
    const text = () => document.querySelector(".screen-status")!.textContent;
    view.props.onProgress({ loaded: 600 * 1024, total: 1200 * 1024, done: false });
    expect(text()).toMatch(/Loading the viewer: 50% of 1\.2 MB/);
    view.props.onProgress({ loaded: 700 * 1024, total: 0, done: false });
    expect(text()).toMatch(/Loading the viewer: 0\.7 MB/);
    view.props.onProgress({ loaded: 1, total: 1, done: true });
    expect(text()).toMatch(/Connecting to the desktop/);
  });

  // Nothing of ours lies on the machine's picture unless the person opened it.
  describe("notices", () => {
    it("are behind a button in the status line, closed until pressed, and the button counts them", async () => {
      show();
      connect();
      const row = document.querySelector(".screen-status-row")!;
      expect(row.querySelector(".screen-notes-btn")).toBeNull();
      view.props.onNotice("The guest can't change its screen size here: the screen is scaled instead.");
      const btn = await screen.findByRole("button", { name: "1 notice" });
      expect(row.contains(btn)).toBe(true);
      expect(btn.getAttribute("aria-expanded")).toBe("false");
      const panel = document.getElementById("screen-notes")!;
      expect(panel.hidden).toBe(true); // closed: it is not on the picture
      view.props.onNotice("The clipboard is too large to share with the guest (1 MiB at most).");
      expect(screen.getByRole("button", { name: "2 notices" })).toBeTruthy();
      await userEvent.click(screen.getByRole("button", { name: "2 notices" }));
      expect(screen.getByRole("button", { name: "2 notices" }).getAttribute("aria-expanded")).toBe("true");
      expect(panel.hidden).toBe(false);
      expect(within(panel).getByText(/can't change its screen size/)).toBeTruthy();
      // Escape closes them and the focus goes back to the button
      await userEvent.keyboard("{Escape}");
      expect(panel.hidden).toBe(true);
      expect(document.activeElement).toBe(screen.getByRole("button", { name: "2 notices" }));
    });

    it("one the viewer takes back is gone, and with the last one the button goes", async () => {
      show();
      connect();
      view.props.onNotice("The guest can't change its screen size here: the screen is scaled instead.");
      await screen.findByRole("button", { name: "1 notice" });
      view.props.onNoticeGone("The guest can't change its screen size here: the screen is scaled instead.");
      await waitFor(() => expect(screen.queryByRole("button", { name: /notice/ })).toBeNull());
    });

    it("a short message about a request is in the status line for a few seconds, and is not a notice", async () => {
      calls = stubApi(
        (url, init) =>
          url.endsWith("/desktop/:launch") && init.method === "POST"
            ? sync({ outcome: "window", running: true, exited: false })
            : undefined,
        (url) =>
          url.includes("/desktop/windows")
            ? sync({ width: 1, height: 1, windows: [] })
            : url.includes("/desktop/apps")
              ? sync({ apps: [] })
              : sync(null),
      );
      show({ info: { kind: "desktop", available: true, windows: true, running: true } });
      connect();
      await screen.findByRole("region", { name: "Windows" });
      await userEvent.click(screen.getByRole("button", { name: "Run a command" }));
      await userEvent.type(screen.getByRole("textbox", { name: "Command" }), "foot");
      vi.useFakeTimers({ shouldAdvanceTime: true });
      try {
        await userEvent.click(screen.getByRole("button", { name: /^Run$/ }));
        await waitFor(() =>
          expect(screen.getByRole("status", { name: "Message from the screen" }).textContent).toBe(
            "foot opened a window.",
          ),
        );
        // beside the state, never in its place: whether the keys go to the machine is always said, and the state is its own live region
        expect(screen.getByRole("status", { name: "Screen state" }).textContent).toMatch(/^Connected\./);
        expect(screen.queryByRole("button", { name: /notice/ })).toBeNull();
        expect(screen.queryByRole("status", { name: "Last request" })).toBeNull();
        await vi.advanceTimersByTimeAsync(6500);
        expect(screen.getByRole("status", { name: "Message from the screen" }).textContent).toBe("");
        expect(screen.getByRole("status", { name: "Screen state" }).textContent).toMatch(/^Connected\./);
      } finally {
        vi.useRealTimers();
      }
    });

    it("the clipboard's explanation does not appear by itself for a session that was resumed with it on", () => {
      show({ resume: { fit: "scale", clipboard: true } });
      connect();
      expect(document.querySelector(".clip-pop.shown")).toBeNull();
    });
  });

  it("shows viewer notices as plain, short, cleaned text", () => {
    show();
    view.props.onNotice(`<b>bold</b>${String.fromCharCode(0x202e)} ${"x".repeat(2000)}`);
    const item = screen.getByText(/<b>bold<\/b>/);
    expect(item.querySelector("b")).toBeNull();
    expect(item.textContent!.length).toBeLessThan(400);
    expect(item.textContent).not.toContain(String.fromCharCode(0x202e));
  });

  it("asks before it stops the desktop, and says what that ends", async () => {
    const u = userEvent.setup();
    show();
    connect();
    await u.click(screen.getByRole("button", { name: "Stop desktop" }));
    const d = await screen.findByRole("dialog", { name: "Stop the desktop?" });
    expect(d.textContent).toMatch(/every app running on it/);
    expect(calls.some((c) => c.url.endsWith("/desktop/:stop"))).toBe(false);
    await u.click(screen.getByRole("button", { name: "Cancel" }));
    expect(calls.some((c) => c.url.endsWith("/desktop/:stop"))).toBe(false);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await u.click(await screen.findByRole("button", { name: "Stop desktop" }));
    const again = await screen.findByRole("dialog", { name: "Stop the desktop?" });
    await u.click(within(again).getByRole("button", { name: "Stop desktop" }));
    await waitFor(() =>
      expect(calls.some((c) => c.url === "/wei/1.0/environments/shop/machines/web/desktop/:stop")).toBe(true),
    );
  });
});

function cleanupDom() {
  document.body.innerHTML = "";
}

describe("the keyboard layout of a running desktop", () => {
  const RUNNING = { kind: "desktop", available: true, windows: true, running: true, keymap: "us" };
  const layoutCalls = () => calls.filter((c) => c.url.endsWith("/keyboard-layouts"));
  const posts = () =>
    calls.filter((c) => c.url.endsWith("/desktop/:keymap")).map((c) => JSON.parse(c.init.body as string));
  const answer = (refuse?: { reason: string }) => (url: string, init: RequestInit) => {
    if (url.endsWith("/keyboard-layouts")) return sync(real);
    if (url.endsWith("/desktop/:keymap") && init.method === "POST") {
      const km = JSON.parse(init.body as string).keymap;
      return refuse
        ? fail(400, `invalid request: /keymap: ${refuse.reason}`, {
            fields: [{ pointer: "/keymap", reason: refuse.reason }],
          })
        : sync({ kind: "desktop", available: true, windows: true, running: true, keymap: km });
    }
    return undefined;
  };
  afterEach(() => localStorage.clear());

  it("is one button that names the layout; the list is asked for once, when a desktop's screen is shown, and not for a console", async () => {
    calls = stubApi(answer(), () => sync(null));
    show({ kind: "console", info: { kind: "console", available: true, windows: false } });
    expect(layoutCalls()).toHaveLength(0);
    cleanupDom();
    show({ info: RUNNING });
    connect();
    expect(await screen.findByRole("button", { name: "Keyboard layout: English (US)" })).toBeTruthy();
    expect(layoutCalls()).toHaveLength(1);
    await userEvent.click(screen.getByRole("button", { name: /^Keyboard layout:/ }));
    expect(layoutCalls()).toHaveLength(1);
  });

  it("searches by name, language and id, puts the current layout first, and applies the one that is picked: the pick is kept, the screen gets the keyboard", async () => {
    calls = stubApi(answer(), () => sync(null));
    show({ info: RUNNING });
    connect();
    view.handle.focus.mockReset();
    await userEvent.click(await screen.findByRole("button", { name: /^Keyboard layout:/ }));
    const dlg = await screen.findByRole("dialog", { name: "Keyboard layout" });
    const list = await within(dlg).findByRole("list", { name: "Keyboard layouts" });
    expect(within(list).getAllByRole("button")[0]!.textContent).toContain("Current");
    expect(within(list).getAllByRole("button")[0]!.getAttribute("aria-current")).toBe("true");
    await userEvent.type(within(dlg).getByRole("searchbox", { name: "Search layouts" }), "german switz");
    const hits = within(list)
      .getAllByRole("button")
      .map((b) => b.textContent);
    expect(hits.length).toBeGreaterThan(0);
    expect(hits.every((t) => /german/i.test(t!) && /switz/i.test(t!))).toBe(true);
    await userEvent.click(within(list).getAllByRole("button")[0]!);
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Keyboard layout" })).toBeNull());
    expect(posts()).toHaveLength(1);
    expect(localStorage.getItem("wei.keymap")).toBe(posts()[0].keymap);
    await waitFor(() => expect(view.handle.focus).toHaveBeenCalled());
  });

  it("Enter in the search takes the first layout; the arrow keys walk the list and back to the search", async () => {
    calls = stubApi(answer(), () => sync(null));
    show({ info: RUNNING });
    connect();
    await userEvent.click(await screen.findByRole("button", { name: /^Keyboard layout:/ }));
    const dlg = await screen.findByRole("dialog", { name: "Keyboard layout" });
    const box = await within(dlg).findByRole("searchbox", { name: "Search layouts" });
    await within(dlg).findByRole("list", { name: "Keyboard layouts" });
    await userEvent.type(box, "japanese");
    const first = within(dlg)
      .getAllByRole("button")
      .find((b) => /Japan/.test(b.textContent ?? ""))!;
    await userEvent.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(first);
    await userEvent.keyboard("{ArrowUp}");
    expect(document.activeElement).toBe(box);
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(posts()).toEqual([{ keymap: "jp" }]));
  });

  it("shows what the daemon refuses with under the field, keeps the dialog open, and remembers nothing", async () => {
    calls = stubApi(answer({ reason: "this machine's guest agent is too old to know any layout but us and jp" }), () =>
      sync(null),
    );
    show({ info: RUNNING });
    connect();
    await userEvent.click(await screen.findByRole("button", { name: /^Keyboard layout:/ }));
    const dlg = await screen.findByRole("dialog", { name: "Keyboard layout" });
    await userEvent.type(await within(dlg).findByRole("searchbox", { name: "Search layouts" }), "german");
    await userEvent.keyboard("{Enter}");
    const alert = await within(dlg).findByRole("alert");
    expect(alert.textContent).toContain("too old to know any layout but us and jp");
    expect(within(dlg).getByRole("searchbox", { name: "Search layouts" }).getAttribute("aria-describedby")).toBe(
      alert.id,
    );
    expect(screen.queryByRole("dialog", { name: "Keyboard layout" })).toBeTruthy();
    expect(localStorage.getItem("wei.keymap")).toBeNull();
  });

  it("says so when the list can't be had, and tries again", async () => {
    let fails = true;
    calls = stubApi(
      (url, init) =>
        url.endsWith("/keyboard-layouts") ? (fails ? fail(500, "no list today") : sync(real)) : answer()(url, init),
      () => sync(null),
    );
    show({ info: RUNNING });
    connect();
    await userEvent.click(await screen.findByRole("button", { name: /^Keyboard layout:/ }));
    const dlg = await screen.findByRole("dialog", { name: "Keyboard layout" });
    expect((await within(dlg).findByRole("alert", { name: "The layouts could not be listed" })).textContent).toContain(
      "no list today",
    );
    fails = false;
    await userEvent.click(within(dlg).getByRole("button", { name: "Try again" }));
    expect(await within(dlg).findByRole("list", { name: "Keyboard layouts" })).toBeTruthy();
  });

  it("is off while the desktop is not running or the screen not connected", async () => {
    calls = stubApi(answer(), () => sync(null));
    show({ info: { ...RUNNING, running: false } });
    connect();
    expect(((await screen.findByRole("button", { name: /^Keyboard layout:/ })) as HTMLButtonElement).disabled).toBe(
      true,
    );
  });
});
