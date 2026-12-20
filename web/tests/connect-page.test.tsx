import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Router } from "@solidjs/router";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { render, screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";

vi.mock("../src/components/ai/WatchTerminal", () => ({
  default: (p: any) => <div data-testid="watch">watching {p.session.id}</div>,
}));

import { AiClientsPage } from "../src/pages/AiClients";
import type { McpToken, TerminalSession } from "../src/api/types";
import { signIn, stubApi, sync } from "./helpers";

const T = "2026-01-01T00:00:00Z";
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
const token = (o: Partial<McpToken> = {}): McpToken => ({
  id: "0a1b2c3d4e5f6071",
  name: "laptop",
  environments: ["shop"],
  allow: ["terminal"],
  created_at: T,
  expires_at: "2999-01-01T00:00:00Z",
  ...o,
});

let sessions: TerminalSession[], tokens: McpToken[], envs: string[];
let calls: ReturnType<typeof stubApi>;
let qc: QueryClient;

function setUserAgent(ua: string) {
  Object.defineProperty(navigator, "userAgent", { value: ua, configurable: true });
}
const realUa = navigator.userAgent;

function renderPage(path = "/ai") {
  history.replaceState(null, "", path);
  qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(() => (
    <QueryClientProvider client={qc}>
      <Router>
        <Route path="/ai/:id?" component={AiClientsPage} />
      </Router>
    </QueryClientProvider>
  ));
}
const connectHeading = () => screen.queryByRole("heading", { name: "Connect a client" });
const isOpen = () => screen.queryByRole("group", { name: "The command to run" }) !== null;
const toggle = () => screen.getByRole("button", { name: /^(Hide|How to connect)$/ });

beforeEach(async () => {
  await signIn();
  sessions = [];
  tokens = [];
  envs = ["shop", "api"];
  calls = stubApi((url, init) => {
    if (url.endsWith("/terminal-sessions") && init.method === "GET") return sync({ sessions });
    if (url.endsWith("/mcp/tokens") && init.method === "GET") return sync({ tokens });
    if (url.endsWith("/mcp/screens") && init.method === "GET") return sync({ screens: [] });
    if (url.endsWith("/environments") && init.method === "GET")
      return sync(envs.map((name) => ({ name, machines: [] })));
    return undefined;
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  setUserAgent(realUa);
});

describe("Connect a client: when it is open", () => {
  it("is open and shows the command when nothing is connected and no token exists", async () => {
    renderPage();
    expect(await screen.findByRole("group", { name: "The command to run" })).toBeTruthy();
    expect(screen.getByText("claude mcp add wei -- wei mcp")).toBeTruthy();
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    // The lists follow it, in this order.
    const order = screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent);
    expect(order.slice(0, 2)).toEqual(["Connect a client", "Terminals"]);
    expect(order.at(-1)).toBe("Access tokens");
  });
  it("is folded to one line when a client has a terminal open", async () => {
    sessions = [session()];
    renderPage();
    await screen.findByRole("table", { name: "Terminals held by AI clients" });
    expect(connectHeading()).toBeTruthy();
    expect(isOpen()).toBe(false);
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    expect(toggle().textContent).toBe("How to connect");
  });
  it("is folded when a token exists", async () => {
    tokens = [token()];
    renderPage();
    await screen.findByRole("table", { name: "MCP tokens" });
    expect(isOpen()).toBe(false);
  });
  it("is not open while watching one terminal", async () => {
    renderPage("/ai/term_0123456789abcdef");
    await screen.findByText(/That terminal isn't held any more|watching/);
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/mcp/tokens"))).toBe(true));
    expect(isOpen()).toBe(false);
  });
  it("does not fold when a client connects while a person is reading it", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    sessions = [session()];
    tokens = [token()];
    await qc.invalidateQueries();
    await screen.findByRole("table", { name: "Terminals held by AI clients" });
    expect(isOpen()).toBe(true);
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
  });
  it("does not open by itself when the lists become empty", async () => {
    sessions = [session()];
    renderPage();
    await screen.findByRole("table", { name: "Terminals held by AI clients" });
    sessions = [];
    await qc.invalidateQueries();
    await screen.findByText("No AI client has a terminal open");
    expect(isOpen()).toBe(false);
  });
  it("keeps what the person chose: folded stays folded, opened stays open", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await userEvent.click(toggle());
    expect(isOpen()).toBe(false);
    sessions = [];
    tokens = [];
    await qc.invalidateQueries();
    await waitFor(() => expect(calls.filter((c) => c.url.endsWith("/mcp/tokens")).length).toBeGreaterThan(1));
    expect(isOpen()).toBe(false);
    await userEvent.click(toggle());
    expect(isOpen()).toBe(true);
  });
  it("opens from the button in the empty state of the terminals, and from the one that builds the token command", async () => {
    sessions = [];
    tokens = [token()];
    renderPage();
    await screen.findByText("No AI client has a terminal open");
    expect(isOpen()).toBe(false);
    await userEvent.click(screen.getByRole("button", { name: "How to connect a client" }));
    expect(isOpen()).toBe(true);
  });
  it("opens on the HTTP way from the tokens section", async () => {
    tokens = [token()];
    renderPage();
    await screen.findByRole("table", { name: "MCP tokens" });
    await userEvent.click(screen.getByRole("button", { name: "Build the command to make one" }));
    expect(await screen.findByRole("group", { name: /The command to make the token/ })).toBeTruthy();
  });
});

describe("the folded parts", () => {
  it("keeps 'What it may and may not do' and 'If it doesn't work' closed, and 'Check that it works' open", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    const details = document.querySelectorAll("details");
    expect([...details].map((d) => d.querySelector("summary")!.textContent)).toEqual([
      "What it may and may not do",
      "If it doesn't work",
    ]);
    expect([...details].every((d) => !d.open)).toBe(true);
    expect(screen.getByRole("heading", { name: "Check that it works" })).toBeTruthy();
  });
  it("lists only the failures of the chosen way", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    const failures = () => document.querySelectorAll("details")[1]!.textContent!;
    expect(failures()).toMatch(/daemon is not running/);
    expect(failures()).not.toMatch(/404|401|403|tools\/list/);
    await userEvent.click(screen.getByRole("radio", { name: /On Windows, product in WSL/ }));
    expect(failures()).toMatch(/daemon is not running/);
    expect(failures()).toMatch(/tools\/list/);
    expect(failures()).not.toMatch(/404/);
    await userEvent.click(screen.getByRole("radio", { name: /Somewhere else/ }));
    expect(failures()).toMatch(/404/);
    expect(failures()).toMatch(/401/);
    expect(failures()).toMatch(/403/);
    expect(failures()).not.toMatch(/daemon is not running|tools\/list/);
  });
  it("opens a summary with a click, as the browser does", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    const d = document.querySelectorAll("details")[0]!;
    await userEvent.click(d.querySelector("summary")!);
    expect(d.open).toBe(true);
  });
  it("offers 'How to connect a client' in the empty terminals only while the section is folded", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await screen.findByText("No AI client has a terminal open");
    expect(screen.queryByRole("button", { name: "How to connect a client" })).toBeNull();
    await userEvent.click(toggle());
    expect(screen.getByRole("button", { name: "How to connect a client" })).toBeTruthy();
  });
  it("says the longer thing in the intro only when nothing is connected", async () => {
    renderPage();
    expect(await screen.findByText(/Connect one below\./)).toBeTruthy();
  });
  it("gives one short sentence when something is held", async () => {
    sessions = [session()];
    renderPage();
    await screen.findByRole("table", { name: "Terminals held by AI clients" });
    expect(screen.queryByText(/Connect one below/)).toBeNull();
    expect(screen.getByText(/What AI clients hold in your machines/)).toBeTruthy();
  });
});

describe("the three ways", () => {
  it("shows the Windows way with a field for the distribution", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await userEvent.click(screen.getByRole("radio", { name: /On Windows, product in WSL/ }));
    const group = screen.getByRole("group", { name: "The command to run" });
    expect(within(group).getByText("claude mcp add wei -- wsl.exe -- wei mcp")).toBeTruthy();
    await userEvent.type(screen.getByLabelText("WSL distribution"), "My Distro");
    expect(
      within(screen.getByRole("group", { name: "The command to run" })).getByText(
        "claude mcp add wei -- wsl.exe -d 'My Distro' -- wei mcp",
      ),
    ).toBeTruthy();
  });
  it("preselects the Windows way when the browser is on Windows", async () => {
    setUserAgent("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36");
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    expect((screen.getByRole("radio", { name: /On Windows, product in WSL/ }) as HTMLInputElement).checked).toBe(true);
  });
  it("refuses a distribution name that is an option or has a line break, and gives no command for it", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await userEvent.click(screen.getByRole("radio", { name: /On Windows, product in WSL/ }));
    await userEvent.type(screen.getByLabelText("WSL distribution"), "-d");
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.queryByRole("group", { name: "The command to run" })).toBeNull();
    expect(screen.getByLabelText("WSL distribution").getAttribute("aria-invalid")).toBe("true");
  });
  it("builds the token command from the form and never asks the API to make a token", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await userEvent.click(screen.getByRole("radio", { name: /Somewhere else/ }));
    const name = "The command to make the token, to run on the machine that runs the daemon";
    // shop is chosen to begin with
    expect(
      await screen.findByText("wei mcp token create --environment shop --allow terminal --expires 30d"),
    ).toBeTruthy();
    await userEvent.click(screen.getByRole("checkbox", { name: "api" }));
    await userEvent.click(screen.getByRole("checkbox", { name: /Screens:/ }));
    await userEvent.selectOptions(screen.getByLabelText("Lasts"), "7d");
    await userEvent.type(screen.getByLabelText(/^Name, for the list/), "my laptop");
    expect(
      within(screen.getByRole("group", { name })).getByText(
        "wei mcp token create --environment shop --environment api --allow terminal,screen --expires 7d --name 'my laptop'",
      ),
    ).toBeTruthy();
    await userEvent.click(screen.getByRole("checkbox", { name: /Every environment/ }));
    expect(within(screen.getByRole("group", { name })).getByText(/--environment '\*' --allow/)).toBeTruthy();
    // observation has its own checkbox, with the warning that it reads what machines hold
    const obs = screen.getByRole("checkbox", { name: /Observation:/ });
    expect((obs as HTMLInputElement).checked).toBe(false);
    expect(obs.getAttribute("aria-describedby")).toBe("connect-observe-warn");
    expect(screen.getByTestId("observe-warning").textContent).toMatch(/logs and telemetry.*secrets/);
    await userEvent.click(obs);
    expect(within(screen.getByRole("group", { name })).getByText(/--allow terminal,screen,observe /)).toBeTruthy();
    await userEvent.click(obs);
    // at least one tool
    await userEvent.click(screen.getByRole("checkbox", { name: "Terminals" }));
    await userEvent.click(screen.getByRole("checkbox", { name: /Screens:/ }));
    expect(screen.queryByRole("group", { name })).toBeNull();
    expect(screen.getByText("Choose terminals, screens, observation, or any of them.")).toBeTruthy();
    expect(calls.filter((c) => c.init.method && c.init.method !== "GET")).toEqual([]);
  });
  it("gives the HTTP command with a placeholder and the address of this page, and says plainly where it can be reached from", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await userEvent.click(screen.getByRole("radio", { name: /Somewhere else/ }));
    const g = await screen.findByRole("group", { name: /The command to run on the computer where Claude Code runs/ });
    expect(g.textContent).toContain(`${location.origin}/mcp`);
    expect(g.textContent).toContain("Bearer ipm_PASTE_THE_TOKEN_HERE");
    expect(g.textContent).not.toMatch(/ipm_[0-9a-f]{8}/);
    // jsdom's address is http://localhost: loopback
    expect(screen.getByText(/works on this computer only/)).toBeTruthy();
    expect(screen.getByText(/ssh -N -L \d+:127.0.0.1:\d+ USER@HOST/)).toBeTruthy();
    expect(screen.getByText(/No token exists yet, so it answers 404/)).toBeTruthy();
  });
  it("switches the command between sh and PowerShell, and between clients", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await userEvent.click(screen.getByRole("radio", { name: "Cursor" }));
    const g = screen.getByRole("group", { name: /The file ~\/\.cursor\/mcp\.json/ });
    expect(JSON.parse(g.querySelector("pre")!.textContent!)).toEqual({
      mcpServers: { wei: { command: "wei", args: ["mcp"] } },
    });
    await userEvent.click(screen.getByRole("radio", { name: "VS Code" }));
    expect(
      JSON.parse(screen.getByRole("group", { name: /\.vscode\/mcp\.json/ }).querySelector("pre")!.textContent!).servers[
        "wei"
      ].type,
    ).toBe("stdio");
    await userEvent.click(screen.getByRole("radio", { name: /Somewhere else/ }));
    await userEvent.click(screen.getByRole("radio", { name: "Claude Desktop" }));
    expect(screen.getByText(/does not show it taking a web address/)).toBeTruthy();
    await userEvent.click(screen.getByRole("radio", { name: "Claude Code" }));
    await userEvent.click(screen.getByRole("radio", { name: /Windows PowerShell/ }));
    expect(screen.getByRole("group", { name: /The command to run on the computer/ }).textContent).toContain(
      "--header 'Authorization: Bearer ipm_PASTE_THE_TOKEN_HERE'",
    );
  });
  it("copies exactly the text it shows", async () => {
    const writeText = vi.fn(async () => {});
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    renderPage();
    const g = await screen.findByRole("group", { name: "The command to run" });
    await userEvent.click(within(g).getByRole("button", { name: /Copy/ }));
    expect(writeText).toHaveBeenCalledWith("claude mcp add wei -- wei mcp");
  });
  it("shows an environment's hostile name as text, and quotes it in the command", async () => {
    envs = [`x'; touch /tmp/p`];
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await userEvent.click(screen.getByRole("radio", { name: /Somewhere else/ }));
    expect(
      await screen.findByText(
        `wei mcp token create --environment 'x'\\''; touch /tmp/p' --allow terminal --expires 30d`,
      ),
    ).toBeTruthy();
  });
});

describe("Codex and Muse Code", () => {
  const pick = (name: string) => userEvent.click(screen.getByRole("radio", { name }));
  const block = (title: RegExp | string) => screen.getByRole("group", { name: title });
  const text = (g: HTMLElement) => g.querySelector("pre")!.textContent!;

  it("are offered in this order, after Claude Code and before the files of the other clients", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    const names = screen
      .getAllByRole("radio", { name: /^(Claude Code|Codex|Muse Code|Claude Desktop|Cursor|VS Code|Another client)$/ })
      .map((r) => r.closest("label")!.textContent);
    expect(names).toEqual([
      "Claude Code",
      "Codex",
      "Muse Code",
      "Claude Desktop",
      "Cursor",
      "VS Code",
      "Another client",
    ]);
  });
  it("Codex on this computer: the command, then the file", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await pick("Codex");
    expect(text(block("The command to run"))).toBe("codex mcp add wei -- wei mcp");
    expect(text(block(/^Or the file ~\/\.codex\/config\.toml/))).toBe(
      '[mcp_servers.wei]\ncommand = "wei"\nargs = ["mcp"]',
    );
    expect(screen.getByText(/Start Codex and type/)).toBeTruthy();
  });
  it("Codex through WSL: PowerShell quoting, and TOML quoting in the file", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await pick("Codex");
    await userEvent.click(screen.getByRole("radio", { name: /On Windows, product in WSL/ }));
    await userEvent.type(screen.getByLabelText("WSL distribution"), `My "Big" Distro`);
    expect(text(block("The command to run"))).toBe(`codex mcp add wei -- wsl.exe -d 'My "Big" Distro' -- wei mcp`);
    expect(text(block(/^Or the file ~\/\.codex/))).toContain(
      `args = ["-d", "My \\"Big\\" Distro", "--", "wei", "mcp"]`,
    );
  });
  it("Codex over HTTP: the file names a variable, and the variable is set in the chosen shell", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await pick("Codex");
    await userEvent.click(screen.getByRole("radio", { name: /Somewhere else/ }));
    const file = block(/^The file ~\/\.codex\/config\.toml/);
    expect(text(file)).toContain('bearer_token_env_var = "WEI_TOKEN"');
    expect(text(file)).not.toMatch(/ipm_/);
    expect(text(block(/^Set the token in the environment/))).toBe("export WEI_TOKEN=ipm_PASTE_THE_TOKEN_HERE");
    await userEvent.click(screen.getByRole("radio", { name: /Windows PowerShell/ }));
    expect(text(block(/^Set the token in the environment/))).toBe("$env:WEI_TOKEN = 'ipm_PASTE_THE_TOKEN_HERE'");
  });
  it("Muse Code: the command from other people's pages, with the file for older versions beneath it", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await pick("Muse Code");
    const g = block("The command to run");
    expect(text(g)).toBe("muse mcp add wei --user -- wei mcp");
    expect(g.textContent).toMatch(/from other people's pages, not Meta's/);
    const file = block(/^Or the file ~\/\.config\/muse\/settings\.json/);
    expect(JSON.parse(text(file))).toMatchObject({
      schema_version: 1,
      mcp_servers: { wei: { transport: "stdio", command: "wei", args: ["mcp"] } },
    });
    expect(file.textContent).toMatch(/must say "schema_version": 1/);
    // the command comes before the file
    expect(g.compareDocumentPosition(file) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });
  it("Muse Code over HTTP: the file, with the placeholder in the header", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await pick("Muse Code");
    await userEvent.click(screen.getByRole("radio", { name: /Somewhere else/ }));
    const j = JSON.parse(text(block(/^The file ~\/\.config\/muse\/settings\.json/)));
    expect(j.mcp_servers["wei"]).toMatchObject({
      transport: "streamable_http",
      headers: { Authorization: "Bearer ipm_PASTE_THE_TOKEN_HERE" },
    });
    expect(j.schema_version).toBe(1);
  });
  it("Muse Code through WSL says where Meta's pages are silent", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    await pick("Muse Code");
    await userEvent.click(screen.getByRole("radio", { name: /On Windows, product in WSL/ }));
    expect(block(/^Or the file/).textContent).toMatch(/give no path for Windows/);
  });
  it("each has its own failures in 'If it doesn't work'", async () => {
    renderPage();
    await screen.findByRole("group", { name: "The command to run" });
    const failures = () => document.querySelectorAll("details")[1]!.textContent!;
    await pick("Codex");
    expect(failures()).toMatch(/Codex does not list it/);
    await pick("Muse Code");
    expect(failures()).toMatch(/malformed settings file/);
    expect(failures()).toMatch(/"mode": "optional"/);
    expect(failures()).not.toMatch(/Codex does not list it/);
    await pick("Codex");
    await userEvent.click(screen.getByRole("radio", { name: /Somewhere else/ }));
    expect(failures()).toMatch(/WEI_TOKEN/);
  });
  it("show the folded line without naming every client", async () => {
    sessions = [session()];
    renderPage();
    await screen.findByRole("table", { name: "Terminals held by AI clients" });
    expect(screen.getByText("Commands and files to copy, for your AI client.")).toBeTruthy();
  });
});
