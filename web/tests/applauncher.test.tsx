import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createSignal, Suspense } from "solid-js";
import { fireEvent, render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { AppLauncher } from "../src/components/screen/AppLauncher";
import type { Note } from "../src/lib/windows";
import { fail, signIn, stubApi, sync } from "./helpers";

const APPS = [
  { id: "foot.desktop", name: "Terminal", comment: "A terminal emulator" },
  { id: "firefox.desktop", name: "Web Browser", comment: "Browse the web", running: true, windows: [4, 6] },
  { id: "calc.desktop", name: "Calculator" },
];
let calls: ReturnType<typeof stubApi>;
let launched: Note[];
let answer: (body: any) => any;
/** Set when the page's Suspense boundary showed its fallback: the screen behind the dialog would be hidden. */
let suspended = false;
/** The Suspense fallback's text; showing it records that the boundary fell back. */
const loading = () => {
  suspended = true;
  return "loading";
};
/** While set, the guest's answers to the apps requests wait for it (a slow list). */
let hold: Promise<void> | undefined;
const slow = (): (() => void) => {
  let go!: () => void;
  hold = new Promise<void>((r) => (go = r));
  return () => {
    go();
    hold = undefined;
  };
};
let setOpen: (o: boolean) => void;

function setup(handlers: Parameters<typeof stubApi> = []) {
  suspended = false;
  calls = stubApi(...handlers, (url, init) => {
    if (url.includes("/desktop/apps")) {
      const q = new URL(url, "http://x").searchParams.get("q");
      return q
        ? sync({ apps: APPS.filter((a) => a.name.toLowerCase().includes(q.toLowerCase())).reverse(), total: 7 })
        : sync({ apps: APPS });
    }
    if (url.endsWith("/desktop/:launch")) return answer(JSON.parse(String(init.body)));
    return undefined;
  });
  const plain = globalThis.fetch;
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    if (String(url).includes("/desktop/apps")) await hold;
    return plain(url, init);
  });
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const [open, setO] = createSignal(true);
  setOpen = setO;
  return render(() => (
    <QueryClientProvider client={qc}>
      <Suspense fallback={<p>{loading()}</p>}>
        <AppLauncher env="shop" machine="web" open={open()} onClose={() => {}} onLaunched={(n) => launched.push(n)} />
      </Suspense>
    </QueryClientProvider>
  ));
}
const appsCalls = () =>
  calls.filter((c) => c.url.includes("/desktop/apps")).map((c) => new URL(c.url, "http://x").searchParams.get("q"));

beforeEach(async () => {
  await signIn();
  launched = [];
  hold = undefined;
  answer = () => sync({ outcome: "window", running: true });
});
afterEach(() => vi.unstubAllGlobals());

const launches = () =>
  calls.filter((c) => c.url.endsWith("/desktop/:launch")).map((c) => JSON.parse(String(c.init.body)).app);
const waitingNote = () => screen.queryByRole("status", { name: "Waiting to start" });

describe("AppLauncher: Enter before the list is here", () => {
  it("is kept, shown, and carried out when the list arrives, once even if Enter is pressed again", async () => {
    const release = slow();
    setup();
    const box = await screen.findByRole("searchbox");
    await userEvent.type(box, "{Enter}");
    await waitFor(() =>
      expect(waitingNote()?.textContent).toContain("Starting the first match as soon as the list is here"),
    );
    await userEvent.type(box, "{Enter}{Enter}");
    expect(launches()).toEqual([]);
    release();
    await waitFor(() => expect(launches()).toEqual(["firefox.desktop"]));
    await waitFor(() => expect(launched).toHaveLength(1));
    expect(waitingNote()).toBeNull();
  });

  it("waits for the answer for exactly the text in the box, not the list of an older text", async () => {
    setup();
    const box = await screen.findByRole("searchbox");
    await screen.findByRole("list", { name: "Apps" });
    const release = slow();
    await userEvent.type(box, "o{Enter}"); // the list in hand is the whole one, narrowed here: its first is the browser
    expect(launches()).toEqual([]);
    expect(waitingNote()).not.toBeNull();
    release();
    // the guest ranks Calculator first for "o": that is the first match of this text
    await waitFor(() => expect(launches()).toEqual(["calc.desktop"]));
  });

  it("is dropped when the person types on, and nothing starts", async () => {
    const release = slow();
    setup();
    const box = await screen.findByRole("searchbox");
    await userEvent.type(box, "{Enter}");
    await waitFor(() => expect(waitingNote()).not.toBeNull());
    await userEvent.type(box, "x");
    await waitFor(() => expect(waitingNote()).toBeNull());
    release();
    await screen.findByText(/No app matches "x"/);
    expect(launches()).toEqual([]);
  });

  it("is dropped when the dialog is closed", async () => {
    const release = slow();
    setup();
    const box = await screen.findByRole("searchbox");
    await userEvent.type(box, "{Enter}");
    await waitFor(() => expect(waitingNote()).not.toBeNull());
    setOpen(false);
    release();
    await new Promise((r) => setTimeout(r, 150));
    expect(launches()).toEqual([]);
  });

  it("is dropped when the request fails, and the dialog says so", async () => {
    const release = slow();
    setup([(url) => (url.includes("/desktop/apps") ? fail(502, "the guest agent did not answer") : undefined)]);
    const box = await screen.findByRole("searchbox");
    await userEvent.type(box, "{Enter}");
    await waitFor(() => expect(waitingNote()).not.toBeNull());
    release();
    await screen.findByRole("alert", { name: "The apps could not be listed" });
    expect(waitingNote()).toBeNull();
    expect(launches()).toEqual([]);
  });

  it("starts nothing, and says nothing is waiting, when the list is empty", async () => {
    const release = slow();
    setup([(url) => (url.includes("/desktop/apps") ? sync({ apps: [] }) : undefined)]);
    const box = await screen.findByRole("searchbox");
    await userEvent.type(box, "{Enter}");
    await waitFor(() => expect(waitingNote()).not.toBeNull());
    release();
    await screen.findByText(/doesn't list any apps/);
    expect(waitingNote()).toBeNull();
    expect(launches()).toEqual([]);
  });

  it("starts the first app at once when the list for the text is here, and only one on a double Enter", async () => {
    setup();
    const box = await screen.findByRole("searchbox");
    await screen.findByRole("list", { name: "Apps" });
    fireEvent.keyDown(box, { key: "Enter" });
    fireEvent.keyDown(box, { key: "Enter" }); // before the first start has answered
    await waitFor(() => expect(launched).toHaveLength(1));
    expect(launches()).toEqual(["firefox.desktop"]);
    expect(waitingNote()).toBeNull();
  });
});

describe("AppLauncher", () => {
  it("loads and searches without making the page's Suspense boundary show its fallback (the screen would be hidden)", async () => {
    setup();
    await screen.findByRole("list", { name: "Apps" });
    await userEvent.type(screen.getByRole("searchbox"), "term");
    await waitFor(() => expect(appsCalls()).toContain("term"));
    await waitFor(() => expect(screen.getByRole("list", { name: "Apps" }).textContent).toContain("Terminal"));
    expect(suspended).toBe(false);
  });

  it("lists running apps first, and marks them with their windows", async () => {
    setup();
    const list = await screen.findByRole("list", { name: "Apps" });
    const items = within(list).getAllByRole("listitem");
    expect(items.map((i) => i.querySelector(".app-name")!.textContent)).toEqual([
      "Web Browser",
      "Calculator",
      "Terminal",
    ]);
    expect(items[0]!.textContent).toContain("Running, 2 windows");
    expect(items[1]!.textContent).not.toContain("Running");
  });

  it("has the guest search, and keeps the order the guest ranked the answer in", async () => {
    const u = userEvent.setup();
    setup();
    await screen.findByRole("list", { name: "Apps" });
    await u.type(screen.getByLabelText("Search apps"), "r");
    await waitFor(() => expect(appsCalls()).toContain("r"));
    await waitFor(() => {
      const names = within(screen.getByRole("list", { name: "Apps" }))
        .getAllByRole("listitem")
        .map((i) => i.querySelector(".app-name")!.textContent);
      // the fake answer is the menu in reverse: the order the guest gave is the order shown, not running-first or by name
      expect(names).toEqual(["Calculator", "Web Browser", "Terminal"]);
    });
  });

  it("narrows the list itself when the agent doesn't search (no total in its answer)", async () => {
    const u = userEvent.setup();
    setup([(url) => (url.includes("/desktop/apps") ? sync({ apps: APPS }) : undefined)]);
    await screen.findByRole("list", { name: "Apps" });
    await u.type(screen.getByLabelText("Search apps"), "calc");
    await waitFor(() =>
      expect(within(screen.getByRole("list", { name: "Apps" })).getAllByRole("listitem")).toHaveLength(1),
    );
    expect(screen.getByRole("list", { name: "Apps" }).textContent).toContain("Calculator");
  });

  it("tells what the start did: a new window, an existing window, nothing, an exit with its output", async () => {
    const u = userEvent.setup();
    setup();
    const pick = async (name: string) =>
      u.click(
        within(await screen.findByRole("list", { name: "Apps" })).getByRole("button", { name: new RegExp(name) }),
      );
    await pick("Terminal");
    await waitFor(() => expect(launched).toHaveLength(1));
    expect(launched[0]).toEqual({ tone: "info", text: "Terminal opened a window." });
    expect(JSON.parse(String(calls.filter((c) => c.url.endsWith(":launch"))[0]!.init.body))).toEqual({
      app: "foot.desktop",
    });

    answer = () => sync({ outcome: "existing", running: true });
    await pick("Web Browser");
    await waitFor(() => expect(launched).toHaveLength(2));
    expect(launched[1]!.text).toBe("Web Browser was already open: its window is shown.");

    answer = () => sync({ outcome: "nothing", running: true });
    await pick("Calculator");
    await waitFor(() => expect(launched).toHaveLength(3));
    expect(launched[2]!.tone).toBe("warn");

    answer = () => sync({ outcome: "exited", running: false, exited: true, exit_code: 3, output: "no display\n" });
    await pick("Terminal");
    await waitFor(() => expect(launched).toHaveLength(4));
    expect(launched[3]).toMatchObject({
      text: "Terminal ended with status 3 before it showed a window.",
      output: "no display",
    });
  });

  it("keeps the dialog and says why when the start was refused", async () => {
    const u = userEvent.setup();
    answer = () => fail(409, "The desktop isn't running.");
    setup();
    await u.click(within(await screen.findByRole("list", { name: "Apps" })).getByRole("button", { name: /Terminal/ }));
    expect(await screen.findByText(/The desktop isn't running/)).toBeTruthy();
    expect(launched).toEqual([]);
  });
});
