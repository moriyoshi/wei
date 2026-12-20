import { test as base, expect, type Page } from "@playwright/test";

/** Ignore expected failures, such as the 401s a test provokes on purpose. */
export interface Allow {
  console: RegExp[];
}

export const test = base.extend<{ allow: Allow; app: App }>({
  allow: async ({}, use) => use({ console: [] }),
  page: async ({ page, allow }, use, testInfo) => {
    const problems: string[] = [];
    // The screen viewer's painter, forced for a run: E2E_PAINTER=webgl2 or 2d (what a developer sets in localStorage; never a person's choice).
    if (process.env.E2E_PAINTER)
      await page.addInitScript((v) => {
        try {
          localStorage.setItem("wei.screen-painter", v);
        } catch {
          // a page with no storage (an opaque origin) is not a screen
        }
      }, process.env.E2E_PAINTER);
    await page.addInitScript(() => {
      (window as any).__csp = [];
      document.addEventListener("securitypolicyviolation", (e) =>
        (window as any).__csp.push(`${e.violatedDirective} ${e.blockedURI} ${e.sourceFile ?? ""}`),
      );
    });
    page.on("console", (m) => {
      if (m.type() !== "error" && m.type() !== "warning") return;
      const text = m.text();
      if (allow.console.some((r) => r.test(text))) return;
      problems.push(`console ${m.type()}: ${text}${m.location().url ? ` (${m.location().url})` : ""}`);
    });
    page.on("pageerror", (e) => problems.push(`pageerror: ${e.message}`));
    await use(page);
    const csp: string[] = await page.evaluate(() => (window as any).__csp ?? []).catch(() => []);
    if (problems.length || csp.length || testInfo.status !== testInfo.expectedStatus) {
      // What the mock saw, in order, with the name of the test that was running: for reading how a failure came about.
      const lines = await page.request
        .get("/__mock/trace")
        .then((r) => r.json())
        .then((j) => (j.lines as string[]).join("\n"))
        .catch((e) => `no trace: ${e}`);
      await testInfo.attach("mock-trace", {
        body: lines,
        contentType: "text/plain",
      });
    }
    expect(csp, "CSP violations").toEqual([]);
    expect(problems, "console errors").toEqual([]);
  },
  app: async ({ page, request }, use) => use(new App(page, request)),
});

export { expect };

/** The machine page's state pull-down: the trigger says the state (or the running operation) and the machine. */
export const stateMenu = (page: Page) => page.getByRole("button", { name: /: actions for / });
/** Opens the state pull-down and picks an item of it. */
export async function act(page: Page, name: string | RegExp) {
  await stateMenu(page).click();
  await page.getByRole("menuitem", typeof name === "string" ? { name, exact: true } : { name }).click();
}

type Req = import("@playwright/test").APIRequestContext;

export class App {
  constructor(
    readonly page: Page,
    readonly request: Req,
  ) {}

  async reset(scenario = "default") {
    await this.request.post("/__mock/reset", {
      data: { scenario, test: base.info().title },
    });
  }
  async config(c: Record<string, unknown>) {
    await this.request.post("/__mock/config", { data: c });
  }
  async login(path = "/") {
    await this.page.goto(`${path}#login=dev`);
    await expect(this.page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
  }
  /** Text currently in the xterm rows of the log or terminal view. */
  async termText(): Promise<string> {
    return this.page.locator(".xterm-rows").first().innerText();
  }
}
