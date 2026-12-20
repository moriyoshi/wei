import { test, expect } from "./fixtures";

// The console sign-in row of a Windows machine's Overview (web/src/pages/machine/ConsoleSignIn.tsx).

test.beforeEach(async ({ app }) => app.reset());

const WEB = "/environments/shop/machines/web";
const setup = (page: import("@playwright/test").Page, o: object = {}) =>
  page.request.post("/__mock/signin", {
    data: { env: "shop", machine: "web", password: "Zk7-fake-mock-pw-9", ...o },
  });

test("a Windows machine shows its console sign-in, and the password only when asked for, and not for long", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await expect(page.getByTestId("console-sign-in")).toHaveCount(0); // a Linux machine has no such row
  await setup(page);
  const row = page.getByTestId("console-sign-in");
  await expect(row).toContainText("Signs in at boot");
  await expect(row).toContainText("vagrant");
  await expect(page.getByText("Zk7-fake-mock-pw-9")).toHaveCount(0);
  expect((await (await page.request.get("/__mock/signin-shows")).json()).shows).toBe(0);

  await row.getByRole("button", { name: "Show password" }).click();
  await expect(page.getByTestId("console-password")).toHaveText("Zk7-fake-mock-pw-9");
  const copy = row.getByRole("button", { name: "Copy password" });
  await expect(copy.locator(".copy-word:visible")).toHaveText("Copy");
  const before = (await copy.boundingBox())!.width;
  await copy.click();
  await expect(copy.locator(".copy-word:visible")).toHaveText(/Copied|Failed/);
  await expect(copy.getByRole("status")).toHaveText(/Password copied|Copy failed/);
  expect(Math.abs((await copy.boundingBox())!.width - before)).toBeLessThan(0.5); // the button keeps its width
  // Not in the page's storage, nor the URL.
  const kept = await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, location.href]));
  expect(kept).not.toContain("Zk7-fake-mock-pw-9");

  await row.getByRole("button", { name: "Hide" }).click();
  await expect(page.getByText("Zk7-fake-mock-pw-9")).toHaveCount(0);

  // Leaving the page drops it; coming back shows it masked again.
  await row.getByRole("button", { name: "Show password" }).click();
  await expect(page.getByTestId("console-password")).toBeVisible();
  await page.getByRole("link", { name: "Activity" }).click();
  await page.goto(WEB);
  await expect(page.getByTestId("console-password")).toHaveCount(0);
});

test("the password goes away by itself after a minute", async ({ page, app }) => {
  await page.clock.install();
  await app.login(WEB);
  await setup(page);
  await page.getByRole("button", { name: "Show password" }).click();
  await expect(page.getByTestId("console-password")).toBeVisible();
  await page.clock.fastForward(61_000);
  await expect(page.getByTestId("console-password")).toHaveCount(0);
});

test("a changed password says so, offers no password and names the way back", async ({ page, app }) => {
  await app.login(WEB);
  await setup(page, {
    state: "changed",
    has_password: false,
    detail: "the password was changed in the machine; `wei password --reset` takes the account back",
  });
  const row = page.getByTestId("console-sign-in");
  await expect(row).toContainText("the password was changed in the machine");
  await expect(row).toContainText("password --reset");
  await expect(row.getByRole("button", { name: "Show password" })).toHaveCount(0);
});

const resetButton = (page: import("@playwright/test").Page) =>
  page.getByTestId("console-sign-in").getByRole("button", { name: "Reset password..." });
const resets = async (page: import("@playwright/test").Page) =>
  (await (await page.request.get("/__mock/signin-shows")).json()).resets as number;

test("Reset password asks first, and Cancel changes nothing", async ({ page, app }) => {
  await app.login(WEB);
  await setup(page);
  await resetButton(page).click();
  const d = page.getByRole("dialog", { name: "Reset the console password?" });
  // It says what happens: a new password, the old one stops, what the console does, and that the password is not shown.
  await expect(d).toContainText("makes a new password");
  await expect(d).toContainText("The old one stops working");
  await expect(d).toContainText("signs vagrant in with the new password at the next boot");
  await expect(d).toContainText("not shown here");
  await d.getByRole("button", { name: "Cancel" }).click();
  await expect(d).toHaveCount(0);
  await expect(resetButton(page)).toBeFocused(); // focus goes back to where it was
  expect(await resets(page)).toBe(0);
});

test("Reset password takes the account back: a new password, sign-in on again, a shown password dropped", async ({
  page,
  app,
}) => {
  await app.login(WEB);
  await setup(page, {
    state: "changed",
    has_password: false,
    detail: "the password was changed in the machine; `wei password --reset` takes the account back",
  });
  const row = page.getByTestId("console-sign-in");
  await expect(row.getByRole("button", { name: "Show password" })).toHaveCount(0);
  await expect(row).toContainText("Off: the password was changed in the machine");
  const seen: string[] = [];
  page.on("response", async (r) => {
    if (r.url().includes(":reset-sign-in")) seen.push(await r.text().catch(() => ""));
  });
  await resetButton(page).click();
  await page
    .getByRole("dialog", { name: "Reset the console password?" })
    .getByRole("button", { name: "Reset password" })
    .click();
  await expect(page.getByText("Made a new console password for vagrant in web.")).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  expect(await resets(page)).toBe(1);
  // The row now says what the daemon says: on, and with a password to show. The reset's answer never has the password.
  await expect(row).toContainText("Signs in at boot");
  await expect(row).not.toContainText("password was changed");
  expect(seen.join("")).not.toContain("Reset-Mock-pw");
  await row.getByRole("button", { name: "Show password" }).click();
  await expect(page.getByTestId("console-password")).toHaveText("Reset-Mock-pw-1-x");

  // Resetting while a password is shown drops the old one.
  await resetButton(page).click();
  await page.getByRole("dialog").getByRole("button", { name: "Reset password" }).click();
  await expect(page.getByText("Made a new console password").nth(0)).toBeVisible();
  await expect(page.getByTestId("console-password")).toHaveCount(0);
  expect(await resets(page)).toBe(2);
});

test("a refusal of the daemon is shown in the dialog, which stays open", async ({ page, app, allow }) => {
  allow.console.push(/409 \(Conflict\)/); // the refusal is the point
  await app.login(WEB);
  await setup(page, {
    reset_refused: 'the agent of machine "web" can\'t be reached: connection refused',
  });
  await resetButton(page).click();
  const d = page.getByRole("dialog", { name: "Reset the console password?" });
  await d.getByRole("button", { name: "Reset password" }).click();
  await expect(d.getByRole("alert")).toContainText("can't be reached");
  await expect(page.getByText("Made a new console password")).toHaveCount(0);
  expect(await resets(page)).toBe(0);
  await d.getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByTestId("console-sign-in")).toContainText("Signs in at boot");
});

test("Reset password is off, with the reason, while the machine is not running; it stays reachable by keyboard", async ({
  page,
  app,
}) => {
  await app.login("/");
  await page.request.post("/__mock/signin", {
    data: { env: "lab", machine: "vm1" },
  });
  await page.goto("/environments/lab/machines/vm1");
  const b = resetButton(page);
  await expect(b).toHaveAttribute("aria-disabled", "true");
  await expect(b).toHaveAttribute("title", "It isn't running.");
  await expect(page.getByTestId("console-sign-in")).toContainText(
    "Resetting the password is unavailable: It isn't running.",
  );
  await expect(b).toHaveAccessibleDescription(/It isn't running\./);
  await b.focus();
  await expect(b).toBeFocused();
  await b.click({ force: true });
  await expect(page.getByRole("dialog")).toHaveCount(0);
  expect(await resets(page)).toBe(0);
});

async function resumeVm(page: import("@playwright/test").Page) {
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const h = { Authorization: `Bearer ${token}` };
  await page.request.post("/wei/1.0/environments/lab/:resume", {
    headers: h,
    data: { machines: ["vm1"] },
  });
  await expect
    .poll(
      async () =>
        (
          await (
            await page.request.get("/wei/1.0/environments/lab/machines/vm1", {
              headers: h,
            })
          ).json()
        ).metadata.state,
    )
    .toBe("running");
}

test("the console of a Windows machine has Type password: the daemon types it, the page never has it", async ({
  page,
  app,
}) => {
  const VM = "/environments/lab/machines/vm1/screen";
  await app.login("/");
  await resumeVm(page);
  await page.request.post("/__mock/signin", {
    data: { env: "lab", machine: "vm1", password: "Zk7-fake-mock-pw-9" },
  });
  await page.goto(VM);
  await page.getByRole("button", { name: "Open the console" }).click();
  const type = page.getByRole("button", { name: "Type password" });
  await expect(type).toBeEnabled({ timeout: 20_000 });
  const seen: string[] = [];
  page.on("response", async (r) => {
    if (r.url().includes("type-password")) seen.push(await r.text().catch(() => ""));
  });
  await page.evaluate(() => navigator.clipboard.writeText("nothing").catch(() => {}));
  await type.click();
  await expect(page.getByText("Password typed. Press Enter to sign in.")).toBeVisible();
  expect(seen.join("")).not.toContain("Zk7-fake-mock-pw-9");
  expect((await (await page.request.get("/__mock/signin-shows")).json()).typed).toBe(1);
  expect(await page.evaluate(() => navigator.clipboard.readText().catch(() => ""))).not.toContain("Zk7");
  await expect(page.getByText("Zk7-fake-mock-pw-9")).toHaveCount(0);
});

test("a machine without a password has no Type password button", async ({ page, app }) => {
  const VM = "/environments/lab/machines/vm1/screen";
  await app.login("/");
  await resumeVm(page);
  await page.goto(VM);
  await page.getByRole("button", { name: "Open the console" }).click();
  await expect(page.getByRole("button", { name: "Ctrl+Alt+Del" })).toBeEnabled({
    timeout: 20_000,
  });
  await expect(page.getByRole("button", { name: "Type password" })).toHaveCount(0);
});
