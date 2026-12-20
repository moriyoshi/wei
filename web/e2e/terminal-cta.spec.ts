import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { DEBIAN_BOX, launchMachine } from "./pages";

test.beforeEach(async ({ app }) => app.reset());

const API = "/wei/1.0";
const UBUNTU_BOX = "b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90a1";
const token = (page: Page) => page.evaluate(() => sessionStorage.getItem("wei.session")!);
const post = async (page: Page, path: string, data: object = {}) =>
  page.request.post(`${API}${path}`, {
    headers: { Authorization: `Bearer ${await token(page)}` },
    data,
  });
const terminalInput = (page: Page) => page.getByLabel("Terminal input");

test("the box page's table has no links to the machine's terminal or screen; the page head offers the terminal only when one machine runs", async ({
  page,
  app,
}) => {
  await app.login(`/boxes/${DEBIAN_BOX}`);
  const table = page.getByRole("table", { name: "Machines from this box" });
  await expect(table.getByRole("row", { name: /web/ })).toBeVisible();
  await expect(table.getByRole("link", { name: /Open (terminal|screen)/ })).toHaveCount(0);
  // Four machines run, so no single one is the page's main action.
  await expect(page.locator(".page-head").getByRole("link", { name: /Open terminal/ })).toHaveCount(0);
  // A machine's name leads to its page, where its terminal and screen are.
  await table.getByRole("row", { name: /web/ }).getByRole("link", { name: "web", exact: true }).click();
  await expect(page).toHaveURL(/\/environments\/shop\/machines\/web$/);
});

test("with one machine running it is the page's main action, beside Launch", async ({ page, app, request }) => {
  await app.login(`/boxes/${UBUNTU_BOX}`);
  await launchMachine(request, await token(page), "solo", UBUNTU_BOX);
  const head = page.locator(".page-head");
  const open = head.getByRole("link", { name: "Open terminal in solo" });
  await expect(open).toHaveClass(/primary/);
  await expect(head.getByRole("button", { name: "Launch a machine" })).not.toHaveClass(/primary/);
});

test("a machine that stops while its terminal is open: the page says so, and the terminal returns when it starts", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web/terminal");
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  await post(page, "/environments/shop/:halt", { machines: ["web"] });
  await expect(page.getByRole("heading", { name: "The terminal isn't available yet" })).toBeVisible();
  // The tab says why itself.
  await expect(page.getByRole("heading", { name: "The terminal isn't available yet" }).locator("..")).toContainText(
    "It isn't running.",
  );
  await post(page, "/environments/shop/:up", { machines: ["web"] });
  await expect(page.getByText("Connected", { exact: true })).toBeVisible({
    timeout: 20_000,
  });
  await expect(terminalInput(page)).toBeFocused();
});

test("the machine page has no Open terminal link in its head; the Terminal tab opens it with the cursor in it", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/web");
  await expect(page.locator(".page-head").getByRole("link", { name: /Open (terminal|screen)/ })).toHaveCount(0);
  await page.getByRole("tab", { name: "Terminal" }).click();
  await expect(page).toHaveURL(/\/environments\/shop\/machines\/web\/terminal$/);
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  await expect(terminalInput(page)).toBeFocused();
  await page.keyboard.type("echo typed straight away");
  await page.keyboard.press("Enter");
  await expect.poll(() => app.termText()).toContain("typed straight away");
});

test("the machine page and the box page fit on a phone", async ({ page, app }) => {
  await page.setViewportSize({ width: 360, height: 740 });
  await app.login("/environments/blog/machines/site");
  await expect(page.locator(".page-head")).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(
    true,
  );
  await page.goto(`/boxes/${DEBIAN_BOX}`);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(
    true,
  );
});
