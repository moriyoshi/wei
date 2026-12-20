import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createSignal } from "solid-js";
import { Route, Router } from "@solidjs/router";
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

import { ScreenLink } from "../src/components/ScreenLink";
import { ScreenTab } from "../src/pages/machine/ScreenTab";
import type { Environment, Machine, ScreenInfo } from "../src/api/types";
import { toasts } from "../src/lib/toasts";
import real from "../mock/keyboard-layouts.json";
import { fail, signIn, stubApi as stubApiOnly, sync } from "./helpers";

/** Every page that has a desktop asks the daemon for the keyboard layouts once. */
const stubApi = (...h: Parameters<typeof stubApiOnly>) =>
  stubApiOnly((url) => (url.endsWith("/keyboard-layouts") ? sync(real) : undefined), ...h);
const languages = (...l: string[]) => vi.spyOn(navigator, "languages", "get").mockReturnValue(l);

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
const SESSION = { id: "f".repeat(32), kind: "console", ticket: "t", password: "", expires_at: T };

let list: ScreenInfo[];
const listing = () => sync({ screens: list });
const NO_CONSOLE: ScreenInfo = {
  kind: "console",
  available: false,
  windows: false,
  reason: "A container has no display of its own: open its desktop instead.",
};
const DESKTOP: ScreenInfo = { kind: "desktop", available: true, windows: true, running: false };
const VM_CONSOLE: ScreenInfo = { kind: "console", available: true, windows: false };

function tab(m = machine(), active: () => boolean = () => true) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(() => (
    <QueryClientProvider client={qc}>
      <Router root={(p) => <>{p.children}</>}>
        {[{ path: "*", component: () => <ScreenTab env={env(m)} m={m} active={active()} /> }]}
      </Router>
    </QueryClientProvider>
  ));
}

const stageRect = () =>
  vi
    .spyOn(HTMLElement.prototype, "getBoundingClientRect")
    .mockReturnValue({ x: 0, y: 0, left: 0, top: 0, right: 1000, bottom: 600, width: 1000, height: 600, toJSON() {} });
beforeEach(async () => {
  await signIn();
  vi.spyOn(navigator, "language", "get").mockReturnValue("en");
  languages("en");
  list = [NO_CONSOLE, DESKTOP];
  // jsdom lays nothing out: the screen's frame has the rectangle of a stage of 1000 by 600 here.
  stageRect();
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  localStorage.clear();
});

describe("ScreenTab chooser", () => {
  it("offers the desktop of a container, and shows the API's reason for the console in plain words", async () => {
    stubApi((url, init) => (url.endsWith("/screens") && init.method !== "POST" ? listing() : undefined));
    tab();
    const consoleOpt = await screen.findByRole("radio", { name: /Console/ });
    expect((consoleOpt as HTMLInputElement).disabled).toBe(true);
    expect(screen.getByText(/Not available: A container has no display of its own/)).toBeTruthy();
    expect((screen.getByRole("radio", { name: /Desktop/ }) as HTMLInputElement).checked).toBe(true);
    expect(screen.getByRole("button", { name: "Open the desktop" })).toBeTruthy();
  });

  it("shows a reason from the daemon as text, cleaned", async () => {
    list = [
      { kind: "console", available: false, windows: false, reason: `<b>x</b>${String.fromCharCode(0x202e)}y` },
      { kind: "desktop", available: false, windows: false, reason: "The machine is not running." },
    ];
    stubApi((url) => (url.endsWith("/screens") ? listing() : undefined));
    const { container } = tab();
    expect(await screen.findByText(/Not available: <b>x<\/b>y/)).toBeTruthy();
    expect(container.querySelector("b")).toBeNull();
    expect((screen.getByRole("button", { name: "No screen to open" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("loads nothing from the viewer until a screen is opened, then says what is loading", async () => {
    const calls = stubApi((url, init) =>
      url.endsWith("/screens") && init.method === "POST"
        ? sync({ ...SESSION, kind: "desktop" }, 201)
        : url.endsWith("/screens")
          ? listing()
          : undefined,
    );
    tab();
    await screen.findByRole("button", { name: "Open the desktop" });
    expect(view.props).toBeUndefined();
    await userEvent.click(screen.getByRole("button", { name: "Open the desktop" }));
    await waitFor(() => expect(view.props).toBeDefined());
    const post = calls.find((c) => c.init.method === "POST")!;
    expect(JSON.parse(post.init.body as string)).toEqual({ kind: "desktop", keymap: "us", width: 1000, height: 600 }); // the size of the frame's stage, measured
    expect(view.props.session.url).toContain(`/screens/${SESSION.id}/channel?ticket=t`);
  });

  const open = async (m = machine()) => {
    const calls = stubApi((url, init) =>
      url.endsWith("/screens") && init.method === "POST"
        ? sync({ ...SESSION, kind: "desktop" }, 201)
        : url.endsWith("/screens")
          ? listing()
          : undefined,
    );
    tab(m);
    await userEvent.click(await screen.findByRole("button", { name: "Open the desktop" }));
    await waitFor(() => expect(calls.some((c) => c.init.method === "POST")).toBe(true));
    return JSON.parse(calls.find((c) => c.init.method === "POST")!.init.body as string);
  };

  it("has no keyboard layout choice of its own: the toolbar changes it while the desktop runs", async () => {
    stubApi((url, init) => (url.endsWith("/screens") && init.method !== "POST" ? listing() : undefined));
    tab();
    await screen.findByRole("button", { name: "Open the desktop" });
    expect(screen.queryByRole("group", { name: "Keyboard layout" })).toBeNull();
    expect(screen.queryByRole("radio", { name: "Japanese" })).toBeNull();
    expect(screen.queryByText(/Keyboard layout/)).toBeNull();
  });

  it("sends the running desktop's size and no layout: opening one that runs changes neither, however the browser is set", async () => {
    languages("ja-JP");
    localStorage.setItem("wei.keymap", "de");
    list = [
      NO_CONSOLE,
      {
        kind: "desktop",
        available: true,
        windows: true,
        running: true,
        size: { width: 1280, height: 720 },
        keymap: "jp",
      },
    ];
    const body = await open();
    expect(body).toEqual({ kind: "desktop", width: 1280, height: 720 });
  });

  it("names the layout of a running desktop in words", async () => {
    list = [
      NO_CONSOLE,
      {
        kind: "desktop",
        available: true,
        windows: true,
        running: true,
        size: { width: 1280, height: 720 },
        keymap: "de(nodeadkeys)",
      },
    ];
    stubApi((url, init) => (url.endsWith("/screens") && init.method !== "POST" ? listing() : undefined));
    tab();
    expect(await screen.findByText(/keyboard layout German \(no dead keys\)\./)).toBeTruthy();
  });

  describe("the layout a desktop is started with", () => {
    it("is what this person last picked in this browser, even where the machine's desktop had another", async () => {
      localStorage.setItem("wei.keymap", "de(nodeadkeys)");
      list = [NO_CONSOLE, { ...DESKTOP, last_keymap: "jp" }];
      languages("ja-JP");
      expect(await open()).toMatchObject({ kind: "desktop", keymap: "de(nodeadkeys)" });
    });
    it("is none when the machine's desktop has run before and there is no pick: the guest starts it as it was, and a guess must not override that", async () => {
      list = [NO_CONSOLE, { ...DESKTOP, last_keymap: "jp" }];
      languages("de-CH");
      const body = await open();
      expect(body.keymap).toBeUndefined();
    });
    it("is a guess from the browser's languages when there is neither: ja leads to jp, de-CH to ch, pt-BR to br", async () => {
      for (const [langs, want] of [
        [["ja"], "jp"],
        [["de-CH", "en"], "ch"],
        [["pt-BR"], "br"],
        [["en-GB"], "gb"],
        [["xx"], "us"],
      ] as const) {
        vi.restoreAllMocks();
        stageRect();
        vi.spyOn(navigator, "language", "get").mockReturnValue(langs[0]);
        languages(...langs);
        localStorage.clear();
        list = [NO_CONSOLE, DESKTOP];
        expect((await open()).keymap, langs.join()).toBe(want);
        document.body.innerHTML = "";
      }
    });
    it("is never taken from a pick that is not in the list, and a guess is never remembered", async () => {
      localStorage.setItem("wei.keymap", "nosuchlayout");
      languages("fr");
      list = [NO_CONSOLE, DESKTOP];
      expect((await open()).keymap).toBe("fr");
      expect(localStorage.getItem("wei.keymap")).toBe("nosuchlayout"); // untouched
    });
    it("is none, and the locale as before, when the list can't be had", async () => {
      languages("ja-JP");
      vi.spyOn(navigator, "language", "get").mockReturnValue("ja-JP");
      list = [NO_CONSOLE, DESKTOP];
      const calls = stubApiOnly((url, init) =>
        url.endsWith("/keyboard-layouts")
          ? fail(500, "no list")
          : url.endsWith("/screens") && init.method === "POST"
            ? sync({ ...SESSION, kind: "desktop" }, 201)
            : url.endsWith("/screens")
              ? listing()
              : undefined,
      );
      tab();
      await userEvent.click(await screen.findByRole("button", { name: "Open the desktop" }));
      await waitFor(() => expect(calls.some((c) => c.init.method === "POST")).toBe(true));
      expect(JSON.parse(calls.find((c) => c.init.method === "POST")!.init.body as string)).toEqual({
        kind: "desktop",
        locale: "ja_JP.UTF-8",
        width: 1000,
        height: 600,
      });
    });
  });
});

describe("a virtual machine", () => {
  it("offers its console only: the daemon's unavailable desktop is not listed, not even greyed out", async () => {
    list = [
      VM_CONSOLE,
      {
        kind: "desktop",
        available: false,
        windows: false,
        reason: "A virtual machine's screen is its console: open that. A desktop is for containers.",
      },
    ];
    stubApi((url) => (url.endsWith("/screens") ? listing() : undefined));
    tab(machine({ type: "vm" }));
    expect(((await screen.findByRole("radio", { name: /Console/ })) as HTMLInputElement).checked).toBe(true);
    expect(screen.queryByRole("radio", { name: /Desktop/ })).toBeNull();
    expect(screen.queryByText(/A desktop is for containers/)).toBeNull();
  });
});

describe("windows", () => {
  it("a console is not asked for windows because the machine's desktop has them: the screen's own report decides", async () => {
    list = [VM_CONSOLE, { kind: "desktop", available: true, windows: true, running: true }];
    const calls = stubApi((url, init) =>
      url.endsWith("/screens") && init.method === "POST"
        ? sync({ ...SESSION, kind: "console" }, 201)
        : url.endsWith("/screens")
          ? listing()
          : undefined,
    );
    tab(machine({ type: "vm" }));
    await userEvent.click(await screen.findByRole("radio", { name: /Console/ }));
    await userEvent.click(screen.getByRole("button", { name: "Open the console" }));
    await waitFor(() => expect(view.props?.session?.kind).toBe("console"));
    view.props.onState({ state: "connected" });
    await new Promise((r) => setTimeout(r, 100));
    expect(screen.queryByRole("region", { name: "Windows" })).toBeNull();
    expect(calls.some((c) => c.url.includes("/desktop/windows"))).toBe(false);
  });
});

describe("a desktop that runs the version from before an update", () => {
  const OLD: ScreenInfo = {
    kind: "desktop",
    available: true,
    windows: true,
    running: true,
    outdated: true,
    size: { width: 1280, height: 720 },
    keymap: "jp",
  };
  const calls = (c: ReturnType<typeof stubApi>) =>
    c.filter((x) => x.init.method === "POST").map((x) => `${x.init.method} ${x.url.replace(/^.*machines\/web\//, "")}`);
  const handler =
    (
      o: {
        stop?: () => ReturnType<typeof sync> | ReturnType<typeof fail>;
        open?: () => ReturnType<typeof sync> | ReturnType<typeof fail>;
      } = {},
    ) =>
    (url: string, init: RequestInit) => {
      if (url.endsWith("/desktop/:stop")) return o.stop ? o.stop() : sync(null);
      if (url.endsWith("/screens") && init.method === "POST")
        return o.open ? o.open() : sync({ ...SESSION, kind: "desktop" }, 201);
      if (url.endsWith("/screens")) return listing();
      return undefined;
    };

  it("says so in plain words, and stops nothing until the person has been asked", async () => {
    list = [NO_CONSOLE, OLD];
    const c = stubApi(handler());
    tab();
    const notice = await screen.findByRole("group", { name: "The desktop is out of date" });
    expect(notice.textContent).toContain(
      "This desktop still runs the version from before the update. Restart it to get the new one; programs open in it will close.",
    );
    await userEvent.click(screen.getByRole("button", { name: "Restart desktop" }));
    const d = await screen.findByRole("dialog", { name: "Restart the desktop?" });
    expect(d.textContent).toContain("Every app running on it ends");
    expect(calls(c)).toEqual([]);
    await userEvent.click(within(d).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(calls(c)).toEqual([]);
  });

  it("stops it and opens it again in one go, at the size and layout it had", async () => {
    list = [NO_CONSOLE, OLD];
    const c = stubApi(handler());
    tab();
    await userEvent.click(await screen.findByRole("button", { name: "Restart desktop" }));
    await userEvent.click(
      within(await screen.findByRole("dialog", { name: "Restart the desktop?" })).getByRole("button", {
        name: "Restart desktop",
      }),
    );
    await waitFor(() => expect(view.props).toBeDefined());
    expect(calls(c)).toEqual(["POST desktop/:stop", "POST screens"]);
    expect(
      JSON.parse(c.find((x) => x.url.endsWith("/screens") && x.init.method === "POST")!.init.body as string),
    ).toMatchObject({ kind: "desktop", keymap: "jp", width: 1280, height: 720 });
  });

  it("says that it was not restarted, and still runs, when it could not be stopped", async () => {
    list = [NO_CONSOLE, OLD];
    const c = stubApi(handler({ stop: () => fail(409, "The machine is busy.") }));
    tab();
    await userEvent.click(await screen.findByRole("button", { name: "Restart desktop" }));
    await userEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Restart desktop" }));
    const n = await screen.findByRole("alert", { name: "The desktop could not be stopped" });
    expect(n.textContent).toContain("not restarted and still runs as before: The machine is busy.");
    expect(calls(c)).toEqual(["POST desktop/:stop"]);
  });

  it("says that it was stopped but not started again, and offers to start a new one", async () => {
    list = [NO_CONSOLE, OLD];
    stubApi(handler({ open: () => fail(500, "The desktop didn't start.") }));
    tab();
    await userEvent.click(await screen.findByRole("button", { name: "Restart desktop" }));
    await userEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Restart desktop" }));
    const n = await screen.findByRole("alert", { name: "The desktop could not be started again" });
    expect(n.textContent).toContain(
      "The desktop was stopped, and every program on it ended, but it couldn't be started again: The desktop didn't start.",
    );
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });

  it("is not shown for a current desktop, one that isn't running, or an older daemon without the field", async () => {
    for (const d of [
      { ...OLD, outdated: false },
      { ...OLD, outdated: undefined },
      { ...OLD, running: false },
    ]) {
      list = [NO_CONSOLE, d as ScreenInfo];
      stubApi(handler());
      const { unmount } = tab();
      await screen.findByRole("button", { name: "Open the desktop" });
      expect(screen.queryByRole("group", { name: "The desktop is out of date" })).toBeNull();
      unmount();
    }
  });
});

describe("the desktop's own report", () => {
  it("offers to install D-Bus only when it is missing, and installs nothing until asked", async () => {
    list = [
      NO_CONSOLE,
      { kind: "desktop", available: true, windows: true, running: false, enabled: false, missing: ["dbus"] },
    ];
    const calls = stubApi((url, init) => {
      if (url.endsWith("/desktop/:install-deps"))
        return sync(
          {
            id: "op1",
            action: "desktop_install_deps",
            status: "running",
            environment: "shop",
            machines: ["web"],
            created_at: T,
          },
          202,
        );
      return url.endsWith("/screens") && init.method !== "POST" ? listing() : undefined;
    });
    tab();
    const note = await screen.findByRole("group", { name: "D-Bus is missing" });
    expect(note.textContent).toMatch(/This machine has no D-Bus\./);
    expect(note.textContent).toMatch(/Nothing is installed unless you press the button\./);
    expect(calls.some((c) => c.url.includes(":install-deps"))).toBe(false);
    await userEvent.click(screen.getByRole("button", { name: "Install D-Bus" }));
    await waitFor(() =>
      expect(
        calls.some(
          (c) => c.url === "/wei/1.0/environments/shop/machines/web/desktop/:install-deps" && c.init.method === "POST",
        ),
      ).toBe(true),
    );
    await waitFor(() => expect(toasts.map((t) => t.text)).toContain("Installing D-Bus on web started."));
  });

  it("shows no notice when nothing is missing, and the terminal hint only for an enabled desktop", async () => {
    list = [
      NO_CONSOLE,
      {
        kind: "desktop",
        available: true,
        windows: true,
        running: true,
        enabled: true,
        missing: [],
        size: { width: 1280, height: 720 },
        keymap: "us",
        profile_script: "/etc/profile.d/desktop-x.sh",
      },
    ];
    stubApi((url, init) => (url.endsWith("/screens") && init.method !== "POST" ? listing() : undefined));
    tab();
    await screen.findByRole("button", { name: "Open the desktop" });
    expect(screen.queryByRole("group", { name: "D-Bus is missing" })).toBeNull();
    expect(screen.getByText(/The desktop is on, so you can start programs/)).toBeTruthy();
    // the file is the daemon's word, not a path the page knows
    expect(screen.getByText(". /etc/profile.d/desktop-x.sh")).toBeTruthy();
  });

  it("shows no command to load the desktop's variables when the daemon names no file", async () => {
    list = [
      NO_CONSOLE,
      {
        kind: "desktop",
        available: true,
        windows: true,
        running: true,
        enabled: true,
        size: { width: 1280, height: 720 },
        keymap: "us",
      },
    ];
    stubApi((url, init) => (url.endsWith("/screens") && init.method !== "POST" ? listing() : undefined));
    tab();
    await screen.findByRole("button", { name: "Open the desktop" });
    expect(screen.getByText(/The desktop is on, so you can start programs/)).toBeTruthy();
    expect(screen.queryByText(/profile\.d/)).toBeNull();
  });

  it("says nothing about terminals while the desktop is off", async () => {
    stubApi((url, init) => (url.endsWith("/screens") && init.method !== "POST" ? listing() : undefined));
    tab();
    await screen.findByRole("button", { name: "Open the desktop" });
    expect(screen.queryByText(/The desktop is on, so you can start programs/)).toBeNull();
  });

  it("sends the browser's language as the locale of a desktop, and none for a console", async () => {
    vi.spyOn(navigator, "language", "get").mockReturnValue("ja-JP");
    list = [NO_CONSOLE, DESKTOP];
    const calls = stubApi((url, init) =>
      url.endsWith("/screens") && init.method === "POST"
        ? sync({ ...SESSION, kind: "desktop" }, 201)
        : url.endsWith("/screens")
          ? listing()
          : undefined,
    );
    tab(machine());
    await userEvent.click(await screen.findByRole("radio", { name: /Desktop/ }));
    await userEvent.click(screen.getByRole("button", { name: "Open the desktop" }));
    await waitFor(() => expect(calls.some((c) => c.init.method === "POST")).toBe(true));
    expect(JSON.parse(calls.find((c) => c.init.method === "POST")!.init.body as string)).toEqual({
      kind: "desktop",
      keymap: "us",
      locale: "ja_JP.UTF-8",
      width: 1000,
      height: 600,
    });
  });
});

describe("console in use", () => {
  beforeEach(() => {
    list = [VM_CONSOLE, DESKTOP];
  });

  it("explains, offers to take over, and takes over only when asked", async () => {
    let taken = false;
    const calls = stubApi((url, init) => {
      if (url.endsWith("/screens") && init.method === "POST") {
        taken = JSON.parse(init.body as string).take_over === true;
        return taken
          ? sync(SESSION, 201)
          : fail(409, 'The console of "web" is open in another session. Take it over to use it here.', {
              code: "screen_in_use",
            });
      }
      return url.endsWith("/screens") ? listing() : undefined;
    });
    tab(machine({ type: "vm" }));
    await userEvent.click(await screen.findByRole("button", { name: "Open the console" }));
    const take = await screen.findByRole("button", { name: "Take over the console" });
    expect(screen.getByText(/The console is open somewhere else/)).toBeTruthy();
    expect(calls.filter((c) => c.init.method === "POST")).toHaveLength(1);
    await userEvent.click(take);
    await waitFor(() => expect(view.props).toBeDefined());
    expect(taken).toBe(true);
    expect(JSON.parse(calls.filter((c) => c.init.method === "POST")[1]!.init.body as string)).toEqual({
      kind: "console",
      take_over: true,
    });
  });

  it("a desktop in use says so with the daemon's words and takes over the desktop, not the console", async () => {
    list = [NO_CONSOLE, DESKTOP];
    let body: any;
    stubApi((url, init) => {
      if (url.endsWith("/screens") && init.method === "POST") {
        body = JSON.parse(init.body as string);
        return body.take_over
          ? sync(SESSION, 201)
          : fail(409, 'An AI client (tester) is using the desktop of "web".', { code: "screen_in_use" });
      }
      return url.endsWith("/screens") ? listing() : undefined;
    });
    tab(machine({ type: "container" }));
    await userEvent.click(await screen.findByRole("button", { name: "Open the desktop" }));
    expect(await screen.findByText(/The desktop is in use somewhere else/)).toBeTruthy();
    expect(screen.getByText(/An AI client \(tester\) is using the desktop/)).toBeTruthy();
    expect(screen.queryByText(/incus console/)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Take over the desktop" }));
    await waitFor(() => expect(view.props).toBeDefined());
    expect(body).toMatchObject({ kind: "desktop", take_over: true });
  });

  it("a screen that an AI client holds says so, and taking it over sends take_over", async () => {
    list = [NO_CONSOLE, DESKTOP];
    let body: any;
    stubApi((url, init) => {
      if (url.endsWith("/mcp/screens"))
        return sync({
          screens: [
            {
              id: "scr_0123456789abcdef",
              environment: "shop",
              machine: "web",
              kind: "desktop",
              owner: "token:x",
              client: "Claude Code",
              state: "open",
              created_at: "2026-01-01T00:00:00Z",
              last_used_at: "2026-01-01T00:00:00Z",
            },
          ],
        });
      if (url.endsWith("/screens") && init.method === "POST") {
        body = JSON.parse(init.body as string);
        // The watch that the tab opens by itself finds the client gone a moment before the list says so.
        if (body.watch) return fail(409, "No AI client is using the desktop.", { code: "screen_not_held" });
        return body.take_over
          ? sync(SESSION, 201)
          : fail(
              409,
              'An AI client (Claude Code) is using the desktop of "web". Take it over to use it here; it is told that you did.',
              { code: "screen_in_use" },
            );
      }
      return url.endsWith("/screens") ? listing() : undefined;
    });
    tab(machine({ type: "container" }));
    await userEvent.click(await screen.findByRole("button", { name: "Open the desktop" }));
    expect(await screen.findByText(/An AI client is using the desktop/)).toBeTruthy();
    expect(screen.getByText(/Nothing in the machine is stopped/)).toBeTruthy();
    expect(screen.queryByText(/in use somewhere else/)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Take over the desktop" }));
    await waitFor(() => expect(body).toMatchObject({ kind: "desktop", take_over: true }));
  });

  it("Cancel goes back without taking over", async () => {
    const calls = stubApi((url, init) =>
      url.endsWith("/screens") && init.method === "POST"
        ? fail(409, "in use", { code: "screen_in_use" })
        : url.endsWith("/screens")
          ? listing()
          : undefined,
    );
    tab(machine({ type: "vm" }));
    await userEvent.click(await screen.findByRole("button", { name: "Open the console" }));
    await userEvent.click(await screen.findByRole("button", { name: "Cancel" }));
    expect(await screen.findByRole("button", { name: "Open the console" })).toBeTruthy();
    expect(calls.filter((c) => c.init.method === "POST")).toHaveLength(1);
  });

  it("another conflict is shown as it is, not as a take-over offer", async () => {
    stubApi((url, init) =>
      url.endsWith("/screens") && init.method === "POST"
        ? fail(409, "The machine is stopped: bring it up to see its screen.", { code: "screen_unavailable" })
        : url.endsWith("/screens")
          ? listing()
          : undefined,
    );
    tab(machine({ type: "vm" }));
    await userEvent.click(await screen.findByRole("button", { name: "Open the console" }));
    expect(await screen.findByText(/The machine is stopped: bring it up to see its screen\./)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Take over the console" })).toBeNull();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });
});

describe("a closed screen without a reason", () => {
  it("says the machine stopped when it is not running, and keeps the generic words when it is", async () => {
    list = [NO_CONSOLE, DESKTOP];
    stubApi((url, init) =>
      url.endsWith("/screens") && init.method === "POST"
        ? sync(SESSION, 201)
        : url.endsWith("/screens")
          ? listing()
          : undefined,
    );
    const r = tab(machine({ state: "poweroff" }));
    await userEvent.click(await screen.findByRole("button", { name: "Open the desktop" }));
    await waitFor(() => expect(view.props).toBeDefined());
    view.props.onState({ state: "closed", reason: "" });
    expect(await screen.findByText("The machine stopped.")).toBeTruthy();
    expect(screen.queryByText("The session ended.")).toBeNull();
    expect(screen.getByRole("alert", { name: "Screen closed" })).toBeTruthy();
    r.unmount();
  });

  it("a reason the daemon gave is never replaced", async () => {
    list = [NO_CONSOLE, DESKTOP];
    stubApi((url, init) =>
      url.endsWith("/screens") && init.method === "POST"
        ? sync(SESSION, 201)
        : url.endsWith("/screens")
          ? listing()
          : undefined,
    );
    tab(machine({ state: "poweroff" }));
    await userEvent.click(await screen.findByRole("button", { name: "Open the desktop" }));
    await waitFor(() => expect(view.props).toBeDefined());
    view.props.onState({ state: "closed", reason: "Another viewer took over this desktop." });
    expect(await screen.findByText("Another viewer took over this desktop.")).toBeTruthy();
  });
});

describe("a closed screen", () => {
  it("shows the close reason from the daemon and reconnects on request", async () => {
    list = [VM_CONSOLE, DESKTOP];
    let opens = 0;
    stubApi((url, init) => {
      if (url.endsWith("/screens") && init.method === "POST")
        return sync({ ...SESSION, id: String(++opens).repeat(32) }, 201);
      return url.endsWith("/screens") ? listing() : init.method === "DELETE" ? sync(null) : undefined;
    });
    tab(machine({ type: "vm" }));
    await userEvent.click(await screen.findByRole("button", { name: "Open the console" }));
    await waitFor(() => expect(view.props).toBeDefined());
    view.props.onState({ state: "closed", reason: "the console was taken over by another viewer" });
    expect(await screen.findByText("The console was taken over by another viewer.")).toBeTruthy(); // a sentence, from the daemon's phrase
    await userEvent.click(screen.getByRole("button", { name: "Reconnect" }));
    await waitFor(() => expect(opens).toBe(2));
  });
});

describe("ScreenLink", () => {
  function link(m: Machine, named = false) {
    history.replaceState(null, "", "/start");
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    return render(() => (
      <QueryClientProvider client={qc}>
        <Router>
          <Route path="/start" component={() => <ScreenLink env={env(m)} m={m} named={named} />} />
        </Router>
      </QueryClientProvider>
    ));
  }
  it("is a real link to the Screen tab when a screen can open", async () => {
    stubApi((url) => (url.endsWith("/screens") ? listing() : undefined));
    link(machine(), true);
    const a = await screen.findByRole("link", { name: "Open screen of web" });
    expect(a.getAttribute("href")).toBe("/environments/shop/machines/web/screen");
  });
  it("says why when neither can", async () => {
    list = [
      NO_CONSOLE,
      { kind: "desktop", available: false, windows: false, reason: "The desktop needs the guest agent." },
    ];
    stubApi((url) => (url.endsWith("/screens") ? listing() : undefined));
    link(machine());
    const a = await screen.findByRole("link", { name: /Open screen/ });
    expect(a.getAttribute("aria-disabled")).toBe("true");
    expect(a.getAttribute("href")).toBeNull();
    expect(await screen.findByText(/Screen unavailable: A container has no display of its own/)).toBeTruthy();
  });
  it("is not there, and asks nothing, for a machine that doesn't run", () => {
    const calls = stubApi(() => listing());
    link(machine({ state: "poweroff" }));
    expect(screen.queryByRole("link", { name: /Open screen/ })).toBeNull();
    expect(calls).toHaveLength(0);
  });
  it("turns on by itself when the machine starts", async () => {
    const [m, setM] = createSignal(machine({ state: "poweroff" }));
    stubApi((url) => (url.endsWith("/screens") ? listing() : undefined));
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    history.replaceState(null, "", "/start");
    render(() => (
      <QueryClientProvider client={qc}>
        <Router>
          <Route path="/start" component={() => <ScreenLink env={env(m())} m={m()} />} />
        </Router>
      </QueryClientProvider>
    ));
    expect(screen.queryByRole("link", { name: /Open screen/ })).toBeNull();
    setM(machine());
    expect(await screen.findByRole("link", { name: /Open screen/ })).toBeTruthy();
  });
});

describe("a screen that is out of sight is closed after a while, and opened again by itself", () => {
  const MIN = 60_000;
  const [shown, setShown] = createSignal(true);
  let posts: any[];
  let deletes: string[];
  let nextPost: () => ReturnType<typeof sync> | ReturnType<typeof fail>;
  const hidden = (h: boolean) => {
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => (h ? "hidden" : "visible") });
    document.dispatchEvent(new Event("visibilitychange"));
  };
  const advance = (ms: number) => vi.advanceTimersByTimeAsync(ms);

  async function openIt(m = machine()) {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    setShown(true);
    posts = [];
    deletes = [];
    list = [NO_CONSOLE, { ...DESKTOP, running: true, size: { width: 1280, height: 720 } }];
    nextPost = () => sync({ ...SESSION, kind: "desktop" }, 201);
    stubApi((url, init) => {
      if (url.endsWith("/screens") && init.method === "POST") {
        posts.push(JSON.parse(init.body as string));
        return nextPost();
      }
      if (init.method === "DELETE" && url.includes("/screens/")) {
        deletes.push(url);
        return sync(null, 204);
      }
      return url.endsWith("/screens") ? listing() : undefined;
    });
    view.props = undefined;
    tab(m, shown);
    await userEvent
      .setup({ advanceTimers: vi.advanceTimersByTime })
      .click(await screen.findByRole("button", { name: "Open the desktop" }));
    await waitFor(() => expect(view.props).toBeDefined());
    view.props.onState({ state: "connected" });
  }
  afterEach(() => {
    hidden(false);
    vi.useRealTimers();
  });

  it("stays at 9:59 away, and is the same session on return", async () => {
    await openIt();
    const url = view.props.session.url;
    setShown(false);
    await advance(9 * MIN + 59_000);
    expect(deletes).toEqual([]);
    setShown(true);
    await advance(200);
    expect(deletes).toEqual([]);
    expect(posts).toHaveLength(1);
    expect(view.props.session.url).toBe(url);
  });

  it("is closed at 10:00, once, and opened again on return without taking over, with the choices as they were", async () => {
    await openIt();
    await userEvent
      .setup({ advanceTimers: vi.advanceTimersByTime })
      .selectOptions(screen.getByLabelText("Fit"), "none");
    await userEvent
      .setup({ advanceTimers: vi.advanceTimersByTime })
      .click(screen.getByRole("switch", { name: /Clipboard/ }));
    setShown(false);
    await advance(10 * MIN + 100);
    await waitFor(() => expect(deletes).toHaveLength(1));
    expect(posts).toHaveLength(1);
    await advance(30 * MIN);
    expect(deletes).toHaveLength(1); // no more, and nothing opened while out of sight
    expect(posts).toHaveLength(1);
    setShown(true);
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1]).toEqual({ kind: "desktop", width: 1280, height: 720 }); // no take_over, and the layout it has is kept
    await waitFor(() => expect(view.props.fit).toBe("none"));
    expect(view.props.clipboard).toBe(true);
  });

  it("idle in front of a visible screen never disconnects", async () => {
    await openIt();
    await advance(60 * MIN);
    expect(deletes).toEqual([]);
    expect(posts).toHaveLength(1);
  });

  it("is closed when the browser tab is hidden, too, and opened again when it is shown", async () => {
    await openIt();
    hidden(true);
    await advance(10 * MIN + 100);
    await waitFor(() => expect(deletes).toHaveLength(1));
    hidden(false);
    await waitFor(() => expect(posts).toHaveLength(2));
  });

  it("counts the wall clock: a sleep that slowed every timer still closes it on return", async () => {
    await openIt();
    hidden(true);
    vi.setSystemTime(Date.now() + 45 * MIN); // the laptop slept: no timer ran
    hidden(false);
    await waitFor(() => expect(deletes).toHaveLength(1));
    await waitFor(() => expect(posts).toHaveLength(2));
  });

  it("says that somebody else has the screen, and offers to take over, instead of taking it", async () => {
    await openIt();
    setShown(false);
    await advance(10 * MIN + 100);
    nextPost = () => fail(409, "The desktop is in use.", { code: "screen_in_use" });
    setShown(true);
    const take = await screen.findByRole("button", { name: "Take over the desktop" });
    expect(posts).toHaveLength(2);
    expect(posts[1].take_over).toBeUndefined();
    expect(take).toBeTruthy();
  });

  it("does not start a desktop that was stopped meanwhile: the chooser says so", async () => {
    await openIt();
    setShown(false);
    await advance(10 * MIN + 100);
    list = [NO_CONSOLE, { ...DESKTOP, running: false }];
    setShown(true);
    expect(await screen.findByRole("status", { name: "Why the screen is closed" })).toBeTruthy();
    expect(screen.getByText(/stopped meanwhile/)).toBeTruthy();
    expect(posts).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Open the desktop" })).toBeTruthy();
  });

  it("does not open a screen that is not available any more, and gives the reason", async () => {
    await openIt();
    setShown(false);
    await advance(10 * MIN + 100);
    list = [NO_CONSOLE, { kind: "desktop", available: false, windows: false, reason: "The machine is not running." }];
    setShown(true);
    expect(await screen.findByText(/it can't be opened now: The machine is not running/)).toBeTruthy();
    expect(posts).toHaveLength(1);
  });

  it("a screen that was taken over or has ended is not opened again by itself", async () => {
    await openIt();
    view.props.onState({ state: "closed", reason: "Another viewer took over this desktop." });
    expect(await screen.findByRole("button", { name: "Reconnect" })).toBeTruthy();
    setShown(false);
    await advance(10 * MIN + 100);
    setShown(true);
    await advance(300);
    expect(posts).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Reconnect" })).toBeTruthy();
  });
});
