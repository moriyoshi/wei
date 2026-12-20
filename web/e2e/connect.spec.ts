import { mkdirSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// "Connect a client", the section at the top of the AI clients (MCP) page.

test.beforeEach(async ({ app }) => app.reset());

const noTokens = (page: Page) => page.request.post("/__mock/ai/tokens", { data: { tokens: [] } });
const addSession = (page: Page, data: object = {}) => page.request.post("/__mock/ai/session", { data });
const toggle = (page: Page) => page.getByRole("button", { name: "How to connect", exact: true });
const ways = ["On this computer", "On Windows, product in WSL", "Somewhere else, or wants a URL"] as const;
const way = (page: Page, name: (typeof ways)[number]) => page.getByRole("radio", { name: new RegExp(`^${name}`) });
const local = "claude mcp add wei -- wei mcp";

test("with nothing connected and no token, the instructions are open, above the lists", async ({ page, app }) => {
  await noTokens(page);
  await app.login("/ai");
  await expect(page.getByRole("heading", { level: 1, name: "AI clients (MCP)" })).toBeVisible();
  await expect(page.getByText(local)).toBeVisible();
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
  const sections = await page.getByRole("main").locator("h2.group-title").allInnerTexts();
  expect(sections.map((h) => h.toLowerCase())).toEqual(["connect a client", "terminals", "screens", "access tokens"]);
  // The command is said once on the page.
  await expect(page.getByText(local)).toHaveCount(1);
});

test("the text works without any outside address: nothing is fetched from elsewhere", async ({ page, app }) => {
  const outside: string[] = [];
  page.on("request", (r) => {
    if (
      !r.url().startsWith("http://127.0.0.1") &&
      !r.url().startsWith("http://localhost") &&
      !r.url().startsWith("data:") &&
      !r.url().startsWith("blob:")
    )
      outside.push(r.url());
  });
  await noTokens(page);
  await app.login("/ai");
  await expect(page.getByText(local)).toBeVisible();
  for (const w of ways) {
    await way(page, w).check();
    await page.waitForTimeout(50);
  }
  expect(outside).toEqual([]);
});

test("with a client connected the instructions are folded to a line, and the lists are at the top", async ({
  page,
  app,
}) => {
  await noTokens(page);
  await addSession(page);
  await app.login("/ai");
  await expect(page.getByRole("table", { name: "Terminals held by AI clients" })).toBeVisible();
  await expect(toggle(page)).toHaveText("How to connect");
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
  await expect(page.getByText(local)).toHaveCount(0);
  const box = await page.getByRole("table", { name: "Terminals held by AI clients" }).boundingBox();
  expect(box!.y).toBeLessThan(500);
  await toggle(page).click();
  await expect(page.getByText(local)).toBeVisible();
});

test("a client that connects while a person reads the instructions does not fold or move them", async ({
  page,
  app,
}) => {
  await noTokens(page);
  await app.login("/ai");
  await expect(page.getByText(local)).toBeVisible();
  const before = await page.getByText(local).boundingBox();
  await addSession(page);
  await expect(page.getByRole("table", { name: "Terminals held by AI clients" })).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText(local)).toBeVisible();
  expect(await page.getByText(local).boundingBox()).toEqual(before ? expect.objectContaining({ x: before.x }) : before);
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
});

test("a person's own fold holds while they are on the page", async ({ page, app }) => {
  await noTokens(page);
  await app.login("/ai");
  await toggle(page).click();
  await expect(page.getByText(local)).toHaveCount(0);
  await addSession(page);
  await expect(page.getByRole("table", { name: "Terminals held by AI clients" })).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText(local)).toHaveCount(0);
});

test("watching a terminal does not show the instructions open", async ({ page, app }) => {
  await noTokens(page);
  const id = ((await (await page.request.post("/__mock/ai/session", { data: {} })).json()) as { id: string }).id;
  await app.login(`/ai/${id}`);
  await expect(page.locator(".logbar .badge")).toHaveText("Watching");
  await expect(page.getByText(local)).toHaveCount(0);
});

test("the three ways, each with its command, and a copy button that copies what is shown", async ({ page, app }) => {
  await noTokens(page);
  await app.login("/ai");
  const copied = () => page.evaluate(() => navigator.clipboard.readText());

  await way(page, "On this computer").check();
  await page.getByRole("group", { name: "The command to run" }).getByRole("button", { name: "Copy" }).click();
  expect(await copied()).toBe(local);

  await way(page, "On Windows, product in WSL").check();
  await expect(page.getByText("claude mcp add wei -- wsl.exe -- wei mcp")).toBeVisible();
  await page.getByRole("textbox", { name: "WSL distribution" }).fill("Ubuntu 24.04");
  await page.getByRole("group", { name: "The command to run" }).getByRole("button", { name: "Copy" }).click();
  expect(await copied()).toBe("claude mcp add wei -- wsl.exe -d 'Ubuntu 24.04' -- wei mcp");
  await page.getByRole("textbox", { name: "WSL distribution" }).fill("-d");
  await expect(page.locator(".field-error")).toContainText("option");
  await expect(page.getByRole("group", { name: "The command to run" })).toHaveCount(0);

  await way(page, "Somewhere else, or wants a URL").check();
  await expect(page.getByText("works on this computer only")).toBeVisible();
  await expect(page.getByText(/No token exists yet, so it answers 404/)).toBeVisible();
  await page.getByRole("checkbox", { name: /Screens:/ }).check();
  await page.getByRole("textbox", { name: "Name, for the list (optional)" }).fill("my laptop");
  const make = page.getByRole("group", {
    name: /The command to make the token/,
  });
  await expect(make).toContainText("wei mcp token create --environment");
  await expect(make).toContainText("--allow terminal,screen --expires 30d --name 'my laptop'");
  await make.getByRole("button", { name: "Copy" }).click();
  expect(await copied()).toMatch(
    /^wei mcp token create --environment \S+ --allow terminal,screen --expires 30d --name 'my laptop'$/,
  );
  const http = page.getByRole("group", {
    name: /The command to run on the computer where Claude Code runs/,
  });
  await expect(http).toContainText("--header 'Authorization: Bearer ipm_PASTE_THE_TOKEN_HERE'");
  // The page never makes a token: no request but a read.
  const writes: string[] = [];
  page.on("request", (r) => {
    if (r.url().includes("/wei/1.0/") && r.method() !== "GET") writes.push(`${r.method()} ${r.url()}`);
  });
  await page.waitForTimeout(300);
  expect(writes).toEqual([]);
});

test("the other clients show a file that parses", async ({ page, app }) => {
  await noTokens(page);
  await app.login("/ai");
  for (const c of ["Claude Desktop", "Cursor", "VS Code"]) {
    await page.getByRole("radio", { name: c }).check();
    const text = await page
      .getByRole("group", { name: /^The file / })
      .locator("pre")
      .innerText();
    expect(JSON.parse(text), c).toBeTruthy();
  }
  await page.getByRole("radio", { name: "Muse Code" }).check();
  expect(
    JSON.parse(
      await page
        .getByRole("group", { name: /^Or the file / })
        .locator("pre")
        .innerText(),
    ).schema_version,
  ).toBe(1);
  await page.getByRole("radio", { name: "Codex" }).check();
  await expect(page.getByRole("group", { name: /^Or the file / }).locator("pre")).toHaveText(
    '[mcp_servers.wei]\ncommand = "wei"\nargs = ["mcp"]',
  );
  await expect(page.getByRole("group", { name: "The command to run" }).locator("pre")).toHaveText(
    "codex mcp add wei -- wei mcp",
  );
});

test("everything can be done with the keyboard alone", async ({ page, app }) => {
  await noTokens(page);
  await app.login("/ai");
  await page.getByRole("heading", { level: 1 }).focus();
  // Tab to the fold button, fold and open again with Enter.
  await toggle(page).focus();
  await page.keyboard.press("Enter");
  await expect(page.getByText(local)).toHaveCount(0);
  await page.keyboard.press("Space");
  await expect(page.getByText(local)).toBeVisible();
  // Tab into the ways; the arrow keys choose among the radio buttons.
  await page.keyboard.press("Tab");
  await expect(way(page, "On this computer")).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(way(page, "On Windows, product in WSL")).toBeChecked();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("textbox", { name: "WSL distribution" })).toBeFocused();
  await page.keyboard.type("Debian");
  await expect(page.getByText("claude mcp add wei -- wsl.exe -d Debian -- wei mcp")).toBeVisible();
  // Tab on to the clients, choose one with the arrow keys, then to the copy button.
  await page.keyboard.press("Tab");
  await expect(page.getByRole("radio", { name: "Claude Code", exact: true })).toBeFocused();
  for (const next of ["Codex", "Muse Code", "Claude Desktop"]) {
    await page.keyboard.press("ArrowRight");
    await expect(page.getByRole("radio", { name: next, exact: true })).toBeChecked();
  }
  await page.keyboard.press("Tab");
  await expect(page.getByRole("group", { name: /^The file / }).getByRole("button", { name: "Copy" })).toBeFocused();
  await page.keyboard.press("Enter");
  expect(JSON.parse(await page.evaluate(() => navigator.clipboard.readText())).mcpServers["wei"].command).toBe(
    "wsl.exe",
  );
});

test("the folded parts open with the keyboard, and show only the failures of the chosen way", async ({ page, app }) => {
  await noTokens(page);
  await app.login("/ai");
  const summary = page.getByText("If it doesn't work", { exact: true });
  const details = page.locator("details", { has: summary });
  await expect(details).not.toHaveAttribute("open", "");
  await expect(details.getByText("daemon is not running")).toBeHidden();
  await summary.focus();
  await page.keyboard.press("Enter");
  await expect(details).toHaveAttribute("open", "");
  await expect(details.getByText(/The daemon is not running/)).toBeVisible();
  await expect(details.getByText("404")).toHaveCount(0);
  await page.keyboard.press("Space");
  await expect(details).not.toHaveAttribute("open", "");
  await way(page, "Somewhere else, or wants a URL").check();
  await summary.focus();
  await page.keyboard.press("Enter");
  await expect(details.getByText("404", { exact: false })).toBeVisible();
  await expect(details.getByText(/daemon is not running/)).toHaveCount(0);
  const may = page.locator("details", {
    has: page.getByText("What it may and may not do", { exact: true }),
  });
  await expect(may).not.toHaveAttribute("open", "");
});

test("a section's title sits closer to its own content than to what is above it, also when folded", async ({
  page,
  app,
}) => {
  for (const folded of [false, true]) {
    await noTokens(page);
    if (folded) await addSession(page);
    await app.login("/ai");
    await page.reload();
    await expect(page.getByRole("heading", { name: "Access tokens" })).toBeVisible();
    await expect(toggle(page)).toHaveAttribute("aria-expanded", folded ? "false" : "true");
    const gaps = await page.evaluate(() =>
      [...document.querySelectorAll("main h2.group-title")].map((h) => {
        const row = h.parentElement!.matches("section") ? h : h.parentElement!;
        const sec = row.closest("section")!;
        const above =
          row.getBoundingClientRect().top - (sec.previousElementSibling?.getBoundingClientRect().bottom ?? 0);
        const next = row.nextElementSibling;
        const below = next ? next.getBoundingClientRect().top - row.getBoundingClientRect().bottom : 0;
        return {
          title: h.textContent,
          above: Math.round(above),
          below: Math.round(below),
        };
      }),
    );
    expect(gaps.length).toBeGreaterThanOrEqual(4);
    for (const g of gaps)
      expect(g.above, `${g.title} (folded: ${folded}): above ${g.above}, below ${g.below}`).toBeGreaterThanOrEqual(
        g.below + 12,
      );
  }
});

test("a token form: the choice and the build button on the token list", async ({ page, app }) => {
  await app.login("/ai");
  await page.getByRole("button", { name: "Build the command to make one" }).click();
  await expect(page.getByRole("group", { name: /The command to make the token/ })).toBeVisible();
  await expect(way(page, "Somewhere else, or wants a URL")).toBeChecked();
});

for (const theme of ["light", "dark"] as const) {
  test(`no accessibility problems, ${theme} theme: folded, and each way open`, async ({ page, app }) => {
    test.setTimeout(90_000);
    await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
    await app.login("/ai");
    await expect(page.getByRole("table", { name: "MCP tokens" })).toBeVisible();
    await scan(page, "connect, folded");
    await noTokens(page);
    await page.goto("/ai");
    await expect(page.getByText(local)).toBeVisible();
    await scan(page, "connect, this computer");
    for (const c of ["Codex", "Muse Code", "Claude Desktop", "Cursor", "VS Code", "Another client"]) {
      await page.getByRole("radio", { name: c }).check();
      await scan(page, `connect, this computer, ${c}`);
    }
    await page.getByRole("radio", { name: "Claude Code", exact: true }).check();
    await page
      .locator("details > summary")
      .evaluateAll((els) => els.forEach((e) => ((e.parentElement as HTMLDetailsElement).open = true)));
    await scan(page, "connect, this computer, the folded parts open");
    await way(page, "On Windows, product in WSL").check();
    await scan(page, "connect, WSL");
    await page.getByRole("textbox", { name: "WSL distribution" }).fill("-bad");
    await scan(page, "connect, WSL, a name refused");
    await way(page, "Somewhere else, or wants a URL").check();
    await scan(page, "connect, HTTP");
    for (const c of ["Codex", "Muse Code", "Claude Desktop", "Cursor", "VS Code", "Another client"]) {
      await page.getByRole("radio", { name: c }).check();
      await scan(page, `connect, HTTP, ${c}`);
    }
    await page.getByRole("checkbox", { name: /Every environment/ }).check();
    await page.getByRole("checkbox", { name: "Terminals" }).uncheck();
    await scan(page, "connect, HTTP, nothing allowed");
  });
}

for (const size of [
  { width: 360, height: 740 },
  { width: 390, height: 844 },
  { width: 768, height: 900 },
  { width: 1280, height: 800 },
]) {
  test(`fits at ${size.width}px, with a long name, and at a larger text size`, async ({ page, app }) => {
    test.setTimeout(90_000);
    await page.setViewportSize(size);
    await noTokens(page);
    await app.login("/ai");
    await expect(page.getByText(local)).toBeVisible();
    await page.waitForTimeout(100);
    expect(await clippedContent(page), "this computer").toEqual([]);
    await way(page, "On Windows, product in WSL").check();
    await page.getByRole("textbox", { name: "WSL distribution" }).fill("D".repeat(100));
    expect(await clippedContent(page), "WSL").toEqual([]);
    for (const c of ["Codex", "Muse Code"]) {
      await page.getByRole("radio", { name: c, exact: true }).check();
      expect(await clippedContent(page), `WSL, ${c}`).toEqual([]);
    }
    await page.getByRole("radio", { name: "Claude Code", exact: true }).check();
    await page
      .locator("details > summary")
      .evaluateAll((els) => els.forEach((e) => ((e.parentElement as HTMLDetailsElement).open = true)));
    expect(await clippedContent(page), "WSL, the folded parts open").toEqual([]);
    await way(page, "Somewhere else, or wants a URL").check();
    await page.getByRole("textbox", { name: "Name, for the list (optional)" }).fill("n".repeat(64));
    expect(await clippedContent(page), "HTTP").toEqual([]);
    for (const c of ["Codex", "Muse Code", "Cursor", "VS Code", "Another client"]) {
      await page.getByRole("radio", { name: c }).check();
      expect(await clippedContent(page), `HTTP, ${c}`).toEqual([]);
    }
    // 200 % text: the page may grow, but nothing may be cut off or leave the window.
    await page.evaluate(() => {
      document.documentElement.style.fontSize = "200%";
    });
    await page.waitForTimeout(100);
    expect(await clippedContent(page), "200% text").toEqual([]);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1),
      "no sideways scroll",
    ).toBe(true);
  });
}

// Pictures for the person who reviews the page: build/connect-shots/ (copied from SHOTS_DIR).
const DIR = process.env.SHOTS_DIR ?? "test-results/connect-shots";
test.beforeAll(() => mkdirSync(DIR, { recursive: true }));
for (const theme of ["light", "dark"] as const) {
  for (const size of [
    { name: "1280", width: 1280, height: 900 },
    { name: "390", width: 390, height: 844 },
  ]) {
    test(`pictures, ${theme} ${size.name}`, async ({ page, app }) => {
      test.setTimeout(90_000);
      await page.setViewportSize({ width: size.width, height: size.height });
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      const shot = (name: string) =>
        page.screenshot({
          path: join(DIR, `${name}-${theme}-${size.name}.png`),
          fullPage: true,
        });
      await noTokens(page);
      await app.login("/ai");
      await expect(page.getByText(local)).toBeVisible();
      await page.waitForTimeout(250);
      await shot("1-nothing-connected");
      await way(page, "On Windows, product in WSL").check();
      await page.getByRole("textbox", { name: "WSL distribution" }).fill("Ubuntu-24.04");
      await shot("3-way-windows-wsl");
      await way(page, "Somewhere else, or wants a URL").check();
      await page.getByRole("checkbox", { name: /Screens:/ }).check();
      await page.getByRole("textbox", { name: "Name, for the list (optional)" }).fill("laptop");
      await shot("4-way-http");
      await way(page, "On this computer").check();
      await page.getByRole("radio", { name: "VS Code" }).check();
      await shot("2-way-this-computer-vscode");
      await page.getByRole("radio", { name: "Codex", exact: true }).check();
      await shot("6-codex-this-computer");
      await way(page, "Somewhere else, or wants a URL").check();
      await page.getByRole("radio", { name: "Muse Code", exact: true }).check();
      await shot("7-muse-code-http");
      await way(page, "On this computer").check();
      await page.getByRole("radio", { name: "Claude Code", exact: true }).check();
      await addSession(page);
      await page.request.post("/__mock/ai/screen", {
        data: { width: 1280, height: 800 },
      });
      await page.reload();
      await expect(page.getByRole("table", { name: "Terminals held by AI clients" })).toBeVisible();
      await expect(toggle(page)).toHaveText("How to connect");
      await page.waitForTimeout(250);
      await shot("5-client-connected-folded");
    });
  }
}
