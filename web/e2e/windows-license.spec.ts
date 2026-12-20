import { test, expect } from "./fixtures";

test.beforeEach(async ({ app }) => app.reset("windows-eval"));

const SERVER = "https://www.microsoft.com/windows-server/pricing";
const buy = (page: import("@playwright/test").Page) =>
  page.getByRole("link", {
    name: /^Buy a .*license \(opens microsoft\.com\)$/,
  });

test("the machine page of an evaluation Windows Server offers Buy a license on the title row", async ({
  page,
  app,
}) => {
  await app.login("/environments/wineval/machines/eval");
  const link = page.getByRole("link", {
    name: "Buy a Windows Server license (opens microsoft.com)",
  });
  await expect(link).toBeVisible();
  await expect(link).toHaveAttribute("href", SERVER);
  await expect(link).toHaveAttribute("target", "_blank");
  await expect(link).toHaveAttribute("rel", "noopener noreferrer");
  await expect(buy(page)).toHaveCount(1); // not twice on the page
  await expect(page.getByTestId("license-line")).toHaveText(/Evaluation, 120 days left/);
  await expect(page.getByTestId("license-line")).toHaveAttribute("data-urgent", "false");
});

test("the title row keeps the title and the button on one line", async ({ page, app }) => {
  for (const width of [1280, 1024]) {
    await page.setViewportSize({ width, height: 800 });
    await app.login("/environments/wineval/machines/eval");
    const link = await buy(page).boundingBox();
    const title = await page.locator("h1").boundingBox();
    expect(Math.abs(link!.y + link!.height / 2 - (title!.y + title!.height / 2)), `at ${width}px`).toBeLessThan(40);
  }
});

test("the pane of an evaluation machine says so, in warning colour under 14 days, and has the button", async ({
  page,
  app,
}) => {
  await app.login("/environments/wineval");
  const row = (name: string) => page.locator("li", { has: page.getByRole("link", { name, exact: true }) });
  const soon = row("soon").getByTestId("license-line");
  await expect(soon).toHaveText(/Evaluation, 5 days left/);
  await expect(soon).toHaveAttribute("data-urgent", "true");
  await expect(row("soon").getByRole("link", { name: /Buy a Windows Server license/ })).toHaveAttribute("href", SERVER);
  await expect(row("expired").getByTestId("license-line")).toHaveText(/Evaluation expired/);
  await expect(row("unknown").getByTestId("license-line")).toHaveText(/^\s*Evaluation\s*Buy a license\s*$/);
  await expect(row("eval").getByTestId("license-line")).toHaveAttribute("data-urgent", "false");
});

test("a client Windows evaluation links to Windows' own page", async ({ page, app }) => {
  await app.login("/environments/wineval/machines/client");
  const link = buy(page);
  await expect(link).toHaveAccessibleName("Buy a Windows license (opens microsoft.com)");
  await expect(link).toHaveAttribute("href", "https://www.microsoft.com/windows/get-windows-11");
});

test("no button for a licensed Windows machine or a Linux one", async ({ page, app }) => {
  for (const m of ["licensed", "linux"]) {
    await app.login(`/environments/wineval/machines/${m}`);
    await expect(page.getByRole("region", { name: "Status", exact: true })).toBeVisible();
    await expect(buy(page)).toHaveCount(0);
    await expect(page.getByTestId("license-line")).toHaveCount(0);
  }
  await page.goto("/environments/wineval");
  await expect(page.getByRole("link", { name: "licensed", exact: true })).toBeVisible();
  await expect(page.getByTestId("buy-license")).toHaveCount(5); // eval, soon, expired, unknown, client: five evaluations
});

test("the line follows what the machine says", async ({ page, app }) => {
  await app.login("/environments/wineval/machines/licensed");
  await expect(buy(page)).toHaveCount(0);
  await app.request.post("/__mock/windows-license", {
    data: {
      env: "wineval",
      machine: "licensed",
      license: {
        edition: "ServerStandardEval",
        evaluation: true,
        server: true,
        days_left: 1,
        expires_at: new Date(Date.now() + 86400000).toISOString(),
      },
    },
  });
  await expect(page.getByTestId("license-line")).toHaveText(/Evaluation, 1 day left/);
  await expect(buy(page)).toHaveCount(1);
});
