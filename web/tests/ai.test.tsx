import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Router } from "@solidjs/router";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";

// The live view needs xterm and a WebSocket; its own behaviour is covered in the browser tests.
vi.mock("../src/components/ai/WatchTerminal", () => ({
  default: (p: any) => <div data-testid="watch">watching {p.session.id}</div>,
}));

import { AiBadge } from "../src/components/AiBadge";
import { AiClientsPage } from "../src/pages/AiClients";
import { sentence, withReason } from "../src/lib/screen";
import {
  clientName,
  controllerText,
  reachText,
  runningIn,
  screenKindText,
  screenSizeText,
  screenStateText,
  screensOpenIn,
  stateText,
  tokenName,
} from "../src/lib/ai";
import type { McpScreen, McpToken, TerminalSession } from "../src/api/types";
import { fail, signIn, stubApi, sync } from "./helpers";

const T = "2026-01-01T00:00:00Z";
const ch = (...n: number[]) => String.fromCharCode(...n);
const session = (o: Partial<TerminalSession> = {}): TerminalSession => ({
  id: "term_0123456789abcdef",
  environment: "shop",
  machine: "web",
  owner: "token:x",
  client: "Claude Code",
  state: "running",
  cols: 100,
  rows: 28,
  created_at: T,
  last_used_at: T,
  position: 1,
  controller: "client",
  watchers: 0,
  ...o,
});
const mcpScreen = (o: Partial<McpScreen> = {}): McpScreen => ({
  id: "scr_0123456789abcdef",
  environment: "shop",
  machine: "web",
  kind: "desktop",
  owner: "token:x",
  client: "Claude Code",
  state: "open",
  width: 1280,
  height: 800,
  created_at: T,
  last_used_at: T,
  ...o,
});
const token = (o: Partial<McpToken> = {}): McpToken => ({
  id: "0a1b2c3d4e5f6071",
  name: "laptop",
  environments: ["shop"],
  allow: ["terminal"],
  created_at: T,
  expires_at: "2999-01-01T00:00:00Z",
  ...o,
});

describe("lib/ai", () => {
  it("shows what an AI client calls itself as short, clean text", () => {
    expect(
      clientName({ client: `<b>x</b>${ch(0x202e)}${"y".repeat(200)}`, owner: "uid:1" }).length,
    ).toBeLessThanOrEqual(60);
    expect(clientName({ client: `<b>x</b>`, owner: "uid:1" })).toBe("<b>x</b>");
    expect(clientName({ client: undefined, owner: "uid:1000" })).toBe("uid:1000");
    expect(tokenName({ name: "", id: "a" })).toBe("Unnamed");
    expect(tokenName({ name: ch(7, 8), id: "a" })).toBe("Unnamed");
  });
  it("finds the running terminals of one machine", () => {
    const list = [
      session(),
      session({ id: "term_1111111111111111", state: "ended" }),
      session({ id: "term_2222222222222222", machine: "db" }),
      session({ id: "term_3333333333333333", environment: "blog" }),
    ];
    expect(runningIn(list, "shop", "web").map((s) => s.id)).toEqual(["term_0123456789abcdef"]);
    expect(runningIn(undefined, "shop", "web")).toEqual([]);
  });
  it("says in words what happened to a terminal", () => {
    expect(stateText(session())).toBe("Running");
    expect(stateText(session({ state: "exited", exit_code: 3 }))).toBe("The shell exited with status 3.");
    expect(stateText(session({ state: "ended", reason: "idle for 30 minutes" }))).toBe("Idle for 30 minutes.");
    expect(stateText(session({ state: "ended" }))).toBe("Ended");
    expect(controllerText(session({ controller: "person" }))).toBe("A person");
    expect(controllerText(session())).toBe("The AI client");
    expect(controllerText(session({ state: "ended" }))).toBe("");
  });
  it("finds the open screens of one machine and says in words what happened to one", () => {
    const list = [
      mcpScreen(),
      mcpScreen({ id: "scr_1111111111111111", state: "ended" }),
      mcpScreen({ id: "scr_2222222222222222", machine: "db" }),
    ];
    expect(screensOpenIn(list, "shop", "web").map((s) => s.id)).toEqual(["scr_0123456789abcdef"]);
    expect(screensOpenIn(undefined, "shop", "web")).toEqual([]);
    expect(screenKindText({ kind: "console" })).toBe("Console");
    expect(screenSizeText({ width: 1280, height: 800 })).toBe("1280 by 800");
    expect(screenSizeText({})).toBe("");
    expect(screenStateText(mcpScreen())).toBe("Open");
    expect(screenStateText(mcpScreen({ state: "ended", reason: "a person took the desktop over" }))).toBe(
      "A person took the desktop over.",
    );
    expect(screenStateText(mcpScreen({ state: "ended", reason: ch(0x202e, 7) }))).toBe("Ended");
    expect(
      clientName({ client: `<b>x</b>${ch(0x202e)}${"y".repeat(200)}`, owner: "token:1" }).length,
    ).toBeLessThanOrEqual(60);
  });
  it("makes sentences of the daemon's reasons, once, in one place", () => {
    expect(sentence("the machine stopped")).toBe("The machine stopped.");
    expect(sentence("The machine stopped.")).toBe("The machine stopped.");
    expect(sentence("is it?")).toBe("Is it?");
    expect(sentence(`idle${ch(7)} for 30 minutes`)).toBe("Idle for 30 minutes.");
    expect(sentence("")).toBe("");
    expect(sentence(undefined)).toBe("");
    expect(sentence("x".repeat(500), 20)).toMatch(/…$/);
    expect(withReason("The terminal ended", "the machine stopped")).toBe("The terminal ended: the machine stopped.");
    expect(withReason("The terminal ended", "closed.")).toBe("The terminal ended: closed.");
    expect(withReason("The terminal ended", ch(0x202e))).toBe("The terminal ended.");
  });
  it("says what a token reaches", () => {
    expect(reachText(token({ environments: ["shop", "blog"] }))).toBe("shop, blog");
    expect(reachText(token({ environments: ["*"] }))).toBe("Every environment, including ones made later");
  });
});

function renderWith(ui: () => any, path = "/ai") {
  history.replaceState(null, "", path);
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(() => (
    <QueryClientProvider client={qc}>
      <Router>
        <Route path="/ai/:id?" component={ui} />
        <Route path="*" component={ui} />
      </Router>
    </QueryClientProvider>
  ));
}

let sessions: TerminalSession[];
let tokens: McpToken[];
let mcpScreens: McpScreen[];
let calls: ReturnType<typeof stubApi>;
beforeEach(async () => {
  await signIn();
  sessions = [session()];
  tokens = [
    token(),
    token({ id: "1b2c3d4e5f607182", name: "ci", environments: ["*"], expires_at: "2000-01-01T00:00:00Z" }),
  ];
  mcpScreens = [];
  calls = stubApi((url, init) => {
    if (url.endsWith("/terminal-sessions") && init.method === "GET") return sync({ sessions });
    if (url.endsWith("/mcp/tokens") && init.method === "GET") return sync({ tokens });
    if (url.endsWith("/mcp/screens") && init.method === "GET") return sync({ screens: mcpScreens });
    if (/\/mcp\/screens\/scr_[0-9a-f]{16}$/.test(url) && init.method === "DELETE") return sync(null);
    if (/\/terminal-sessions\/term_[0-9a-f]{16}$/.test(url) && init.method === "DELETE") return sync(null);
    return undefined;
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("AiBadge", () => {
  it("marks a machine with a running terminal, linking to its watch page, and not another one", async () => {
    renderWith(
      () => (
        <>
          <AiBadge env="shop" machine="web" />
          <AiBadge env="shop" machine="db" />
        </>
      ),
      "/x",
    );
    const link = await screen.findByRole("link", { name: /AI client at work in web/ });
    expect(link.getAttribute("href")).toBe("/ai/term_0123456789abcdef");
    expect(screen.queryByRole("link", { name: /in db/ })).toBeNull();
  });
  it("marks a machine that has only a screen open, linking to the list of AI clients", async () => {
    sessions = [];
    mcpScreens = [mcpScreen()];
    renderWith(() => <AiBadge env="shop" machine="web" />, "/x");
    const link = await screen.findByRole("link", {
      name: /AI client at work in web: Claude Code, 1 screen\. See what it holds/,
    });
    expect(link.getAttribute("href")).toBe("/ai");
  });
  it("counts terminals and screens, and still links to the terminal", async () => {
    mcpScreens = [mcpScreen(), mcpScreen({ id: "scr_1111111111111111", kind: "console" })];
    renderWith(() => <AiBadge env="shop" machine="web" />, "/x");
    const link = await screen.findByRole("link", {
      name: /AI client at work in web: Claude Code, 1 terminal and 2 screens\. Watch it/,
    });
    expect(link.getAttribute("href")).toBe("/ai/term_0123456789abcdef");
  });
  it("says nothing when no AI client works there", async () => {
    sessions = [session({ state: "ended" })];
    renderWith(() => <AiBadge env="shop" machine="web" />, "/x");
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/terminal-sessions"))).toBe(true));
    expect(screen.queryByRole("link")).toBeNull();
  });
});

describe("AiClientsPage", () => {
  it("lists terminals and tokens, and offers no way to make or revoke a token", async () => {
    renderWith(() => <AiClientsPage />);
    const table = await screen.findByRole("table", { name: "Terminals held by AI clients" });
    expect(within(table).getByText("Claude Code")).toBeTruthy();
    expect(within(table).getByText("Running")).toBeTruthy();
    const tk = await screen.findByRole("table", { name: "MCP tokens" });
    expect(within(tk).getByText("Expired")).toBeTruthy();
    expect(within(tk).getByText("Every environment, including ones made later")).toBeTruthy();
    expect(within(tk).getByText("wei mcp token revoke 0a1b2c3d4e5f6071")).toBeTruthy();
    // The command to make a token is built in the "Connect a client" section, not repeated here.
    expect(screen.getByRole("button", { name: "Build the command to make one" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^(revoke|create|new)/i })).toBeNull();
    // Reading only: nothing but GET was asked.
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/mcp/tokens"))).toBe(true));
    expect(calls.filter((c) => c.url.includes("/mcp/tokens") && c.init.method !== "GET")).toEqual([]);
  });

  it("shows hostile names as text", async () => {
    sessions = [session({ client: "<img src=x onerror=alert(1)>" })];
    tokens = [token({ name: "<script>alert(1)</script>" })];
    const { container } = renderWith(() => <AiClientsPage />);
    await screen.findByText("<img src=x onerror=alert(1)>");
    await screen.findByText("<script>alert(1)</script>");
    expect(container.querySelector("img, script")).toBeNull();
  });

  it("says so when no terminal is held", async () => {
    sessions = [];
    renderWith(() => <AiClientsPage />);
    expect(await screen.findByText("No AI client has a terminal open")).toBeTruthy();
  });

  it("opens the live view of the terminal in the address, and says when it isn't there", async () => {
    renderWith(() => <AiClientsPage />, "/ai/term_0123456789abcdef");
    expect((await screen.findByTestId("watch")).textContent).toBe("watching term_0123456789abcdef");
  });
  it("says a terminal that is gone isn't held any more", async () => {
    renderWith(() => <AiClientsPage />, "/ai/term_ffffffffffffffff");
    expect(await screen.findByText(/That terminal isn't held any more/)).toBeTruthy();
  });

  it("ends a terminal only after asking, and only a running one", async () => {
    sessions = [session(), session({ id: "term_1111111111111111", state: "ended", reason: "closed" })];
    renderWith(() => <AiClientsPage />);
    await screen.findByRole("table", { name: "Terminals held by AI clients" });
    expect(screen.getAllByRole("button", { name: /^End / })).toHaveLength(1);
    await userEvent.click(screen.getByRole("button", { name: /^End Claude Code/ }));
    const d = await screen.findByRole("dialog", { name: "End this terminal?" });
    expect(d.textContent).toMatch(/closes the shell in web and everything running in it/);
    expect(calls.some((c) => c.init.method === "DELETE")).toBe(false);
    await userEvent.click(within(d).getByRole("button", { name: "End terminal" }));
    await waitFor(() =>
      expect(
        calls.some((c) => c.init.method === "DELETE" && c.url.endsWith("/terminal-sessions/term_0123456789abcdef")),
      ).toBe(true),
    );
  });

  it("lists the screens that AI clients hold, each with a link to the machine's Screen tab", async () => {
    mcpScreens = [
      mcpScreen(),
      mcpScreen({
        id: "scr_1111111111111111",
        kind: "console",
        machine: "db",
        state: "ended",
        reason: "a person took the console over",
        width: undefined,
        height: undefined,
      }),
    ];
    renderWith(() => <AiClientsPage />);
    const table = await screen.findByRole("table", { name: "Screens held by AI clients" });
    const rows = within(table).getAllByRole("row");
    expect(rows).toHaveLength(3);
    expect(within(rows[1]!).getByText("Desktop")).toBeTruthy();
    expect(within(rows[1]!).getByText("1280 by 800")).toBeTruthy();
    expect(within(rows[1]!).getByText("Open", { selector: ".badge" })).toBeTruthy();
    expect(
      within(rows[1]!)
        .getByRole("link", { name: /Watch the desktop of web/ })
        .getAttribute("href"),
    ).toBe("/environments/shop/machines/web/screen");
    expect(within(rows[2]!).getByText("A person took the console over.")).toBeTruthy();
    // An ended screen can't be opened or ended again.
    expect(within(rows[2]!).queryByRole("button")).toBeNull();
    expect(within(rows[2]!).queryByRole("link", { name: /Watch the/ })).toBeNull();
  });
  it("says when the client last read the clipboard, as the watching page does, and nothing before it did", async () => {
    mcpScreens = [
      mcpScreen({ clipboard_read_at: new Date(Date.now() - 2 * 60_000).toISOString() }),
      mcpScreen({ id: "scr_1111111111111111", machine: "db" }),
    ];
    renderWith(() => <AiClientsPage />);
    const table = await screen.findByRole("table", { name: "Screens held by AI clients" });
    const rows = within(table).getAllByRole("row");
    expect(within(rows[1]!).getByText("It read the clipboard 2 minutes ago.")).toBeTruthy();
    expect(within(rows[2]!).queryByText(/clipboard/)).toBeNull();
  });
  it("says so when no screen is held", async () => {
    renderWith(() => <AiClientsPage />);
    expect(await screen.findByText(/No AI client has a screen open/)).toBeTruthy();
  });
  it("shows a hostile client name of a screen as text, and cleaned", async () => {
    mcpScreens = [mcpScreen({ client: `<img src=x onerror=alert(2)>${ch(0x202e)}`, reason: undefined })];
    const { container } = renderWith(() => <AiClientsPage />);
    const table = await screen.findByRole("table", { name: "Screens held by AI clients" });
    expect(within(table).getByText("<img src=x onerror=alert(2)>")).toBeTruthy();
    expect(container.querySelector("img")).toBeNull();
  });
  it("ends a screen only after asking", async () => {
    mcpScreens = [mcpScreen()];
    renderWith(() => <AiClientsPage />);
    await screen.findByRole("table", { name: "Screens held by AI clients" });
    await userEvent.click(screen.getByRole("button", { name: /^End Claude Code's desktop of web/ }));
    const d = await screen.findByRole("dialog", { name: "End this screen?" });
    expect(d.textContent).toMatch(/Nothing in the machine is stopped/);
    expect(calls.some((c) => c.init.method === "DELETE")).toBe(false);
    await userEvent.click(within(d).getByRole("button", { name: "End screen" }));
    await waitFor(() =>
      expect(calls.some((c) => c.init.method === "DELETE" && c.url.endsWith("/mcp/screens/scr_0123456789abcdef"))).toBe(
        true,
      ),
    );
  });
  it("shows an API error for the screens apart from the terminals", async () => {
    stubApi((url, _init) => {
      if (url.endsWith("/terminal-sessions")) return sync({ sessions });
      if (url.endsWith("/mcp/tokens")) return sync({ tokens });
      if (url.endsWith("/mcp/screens")) return fail(500, "the screens are unwell");
      return undefined;
    });
    renderWith(() => <AiClientsPage />);
    expect(await screen.findByText(/the screens are unwell/)).toBeTruthy();
    expect(await screen.findByRole("table", { name: "Terminals held by AI clients" })).toBeTruthy();
  });

  it("shows an API error for the list", async () => {
    stubApi(() => fail(500, "the daemon is unwell"));
    renderWith(() => <AiClientsPage />);
    expect(await screen.findAllByText(/the daemon is unwell/)).toBeTruthy();
  });
});
