import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// The USB section of a machine's Settings tab, against the mock (web/mock/usb.mjs): what the machine has, the pick list of the computer's
// devices with the reasons, and the daemon's refusals in its own words.
test.beforeEach(async ({ app }) => app.reset());

const WEB = "/environments/shop/machines/web/settings";
const section = (page: Page) => page.getByTestId("machine-usb");
const attachButton = (page: Page) => section(page).getByRole("button", { name: "Attach a device..." });
const dialog = (page: Page) => page.getByRole("dialog", { name: "Attach a USB device to web" });
const scenario = (page: Page, s: Record<string, unknown>) => page.request.post("/__mock/usb/scenario", { data: s });
const calls = async (page: Page) =>
  ((await (await page.request.get("/__mock/usb/calls")).json()) as { calls: any[] }).calls;
const api = async (page: Page, method: string, path: string, data?: unknown) => {
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  return page.request.fetch(`/wei/1.0${path}`, { method, data, headers: { Authorization: `Bearer ${token}` } });
};

// The machines of `shop` are isolated in the mock, and a daemon refuses a device for an isolated machine unless `usb.allow_isolated` is on.
const allowIsolated = (page: Page) => scenario(page, { allow_isolated: true });

test("says there are no devices, then attaches one chosen from the computer's list, and detaches it", async ({
  page,
  app,
}) => {
  await allowIsolated(page);
  await app.login(WEB);
  await expect(section(page).getByRole("heading", { level: 2, name: "USB devices" })).toBeVisible();
  await expect(section(page).getByTestId("usb-none")).toBeVisible();
  await scan(page, "usb section, none");

  await attachButton(page).click();
  const d = dialog(page);
  // each device shows its name, ids, serial number and port; the Attach button waits for a choice
  const stm = d.getByTestId("usb-device-1-3");
  await expect(stm).toContainText("STM Device in DFU Mode");
  await expect(stm).toContainText("0483:df11");
  await expect(stm).toContainText("FFFFFFFEFFFF");
  await expect(d.getByRole("button", { name: "Attach", exact: true })).toBeDisabled();
  await scan(page, "usb attach dialog");
  await stm.getByRole("radio").check();
  await d.getByRole("button", { name: "Attach", exact: true }).click();
  await expect(d).toBeHidden();
  const row = section(page).getByTestId(/^usb-0483-df11-/);
  await expect(row).toContainText("STM Device in DFU Mode");
  await expect(row).toContainText("Yes");
  await expect(page.getByTestId("ov-usb")).toHaveCount(0); // the Overview's row is on the Overview
  expect((await calls(page)).at(-1)).toMatchObject({
    method: "POST",
    body: { device: "1-3", vendor_id: "0483", product_id: "df11" },
  });

  await row.getByRole("button", { name: /^Detach / }).click();
  const c = page.getByRole("dialog", { name: /^Detach / });
  await expect(c).toContainText("goes back to this computer");
  await c.getByRole("button", { name: "Detach", exact: true }).click();
  await expect(section(page).getByTestId("usb-none")).toBeVisible();
});

test("lists what can't be chosen with the reason: a hub, a keyboard, a device that the rules deny, and one that another machine holds", async ({
  page,
  app,
}) => {
  await allowIsolated(page);
  await app.login(WEB);
  await page.request.post("/__mock/usb/hold", { data: { id: "2-1", environment: "shop", machine: "db" } });
  await page.request.post("/__mock/usb/hold", { data: { id: "2-2", instance: "someone-elses" } });
  await attachButton(page).click();
  const d = dialog(page);
  for (const [id, words] of [
    ["1-5", /Can't be attached: .*hub/i],
    ["1-6", /Can't be attached: /],
    ["2-3", /Can't be attached: /],
    ["2-1", "In use by machine db of environment shop. Detach it there first."],
    ["2-2", "In use by the Incus instance someone-elses."],
  ] as const) {
    const r = d.getByTestId(`usb-device-${id}`);
    await expect(r.getByTestId("usb-choice-why")).toContainText(words);
    await expect(r.getByRole("radio")).toBeDisabled();
  }
  await expect(d.getByTestId("usb-device-1-2").getByRole("radio")).toBeEnabled();
  expect(await clippedContent(page)).toEqual([]);
});

test("the daemon's refusals are shown in its words and the dialog stays open", async ({ page, app, allow }) => {
  allow.console.push(/409/); // the refusal the test provokes
  await allowIsolated(page);
  await app.login(WEB);
  await attachButton(page).click();
  const d = dialog(page);
  const pick = d.getByTestId("usb-device-1-3").getByRole("radio");
  await pick.check();
  // another machine took the device between the list and the press
  await page.request.post("/__mock/usb/hold", { data: { id: "1-3", environment: "shop", machine: "db" } });
  await d.getByRole("button", { name: "Attach", exact: true }).click();
  await expect(d.getByRole("alert")).toContainText(/in use|already|attached to/i);
  await expect(d).toBeVisible();
  await expect(d.getByRole("button", { name: "Attach", exact: true })).toBeVisible();
});

test("USB turned off in the daemon is said in its words, before the press", async ({ page, app, allow }) => {
  allow.console.push(/409/); // `GET /usb` answers 409 usb_off
  await scenario(page, { enabled: false });
  await app.login(WEB);
  const why = section(page).getByTestId("usb-why");
  await expect(why).toContainText("usb.enabled");
  await expect(attachButton(page)).toHaveAttribute("aria-disabled", "true");
  await expect(attachButton(page)).toHaveAttribute("aria-describedby", (await why.getAttribute("id"))!);
  await scan(page, "usb off");
});

test("an isolated machine takes no device unless the daemon allows it, and the page says so before the press", async ({
  page,
  app,
}) => {
  await app.login("/environments/shop/machines/worker/settings");
  const isolated = await (await api(page, "GET", "/environments/shop/machines/worker")).json();
  test.skip(!isolated.metadata?.isolation || isolated.metadata.isolation === "none", "the mock has no isolation on");
  await expect(section(page).getByTestId("usb-why")).toContainText("usb.allow_isolated");
  await expect(attachButton(page)).toHaveAttribute("aria-disabled", "true");
});

test("follows what another client does: attach and detach through the API show up without a reload", async ({
  page,
  app,
}) => {
  await allowIsolated(page);
  await app.login(WEB);
  await expect(section(page).getByTestId("usb-none")).toBeVisible();
  const r = await api(page, "POST", "/environments/shop/machines/web/usb", {
    device: "1-2",
    vendor_id: "10c4",
    product_id: "ea60",
  });
  expect(r.status()).toBe(201);
  const row = section(page).getByTestId(/^usb-10c4-ea60-/);
  await expect(row).toContainText("CP210x UART Bridge");
  // the device is plugged out: the machine keeps its record and the page says the computer doesn't have it
  await page.request.post("/__mock/usb/plug", { data: { devices: [] } });
  await page.reload();
  await expect(section(page).getByTestId(/^usb-10c4-ea60-/)).toContainText("Not now");
  await page.request.post("/__mock/usb/plug", {});
  const id = (await row.getAttribute("data-testid"))!.replace("usb-", "");
  expect((await api(page, "DELETE", `/environments/shop/machines/web/usb/${id}`)).status()).toBeLessThan(300);
  await expect(section(page).getByTestId("usb-none")).toBeVisible();
});

test("a new device shows up in the open dialog by itself (the list is asked for again every few seconds)", async ({
  page,
  app,
}) => {
  await allowIsolated(page);
  await app.login(WEB);
  await attachButton(page).click();
  const d = dialog(page);
  await expect(d.getByTestId("usb-device-1-2")).toBeVisible();
  // the list is asked for again and its rows are the same: the keyboard stays where it was in the window
  const first = d.getByTestId("usb-device-1-2").getByRole("radio");
  await first.focus();
  await page.waitForTimeout(3500);
  await expect(first).toBeFocused();
  await page.request.post("/__mock/usb/plug", {
    data: {
      devices: [
        {
          bus: 3,
          address: 9,
          vendor_id: "1234",
          product_id: "abcd",
          vendor: "New Co",
          product: "Just plugged in",
          speed_mbit: 480,
          interfaces: [{ class_id: 255, subclass_id: 0, class: "Vendor Specific" }],
        },
      ],
    },
  });
  await expect(d.getByTestId("usb-device-3-9")).toContainText("Just plugged in", { timeout: 10_000 });
  await expect(d.getByTestId("usb-device-1-2")).toHaveCount(0);
});

test("the Overview says how many devices the machine has, and the link leads to the section", async ({ page, app }) => {
  await allowIsolated(page);
  await app.login("/environments/shop/machines/web");
  await expect(page.getByTestId("ov-usb")).toHaveCount(0);
  await api(page, "POST", "/environments/shop/machines/web/usb", {
    device: "1-2",
    vendor_id: "10c4",
    product_id: "ea60",
  });
  const ov = page.getByTestId("ov-usb");
  await expect(ov).toContainText("1 device attached");
  await ov.getByRole("link", { name: "Settings" }).click();
  await expect(page).toHaveURL(/\/settings#usb$/);
  await expect(section(page)).toBeVisible();
});

test("hostile and very long device names and serial numbers stay inside the page, at every width", async ({
  page,
  app,
}) => {
  await allowIsolated(page);
  await app.login(WEB);
  await page.request.post("/__mock/usb/plug", {
    data: {
      devices: [
        {
          bus: 1,
          address: 2,
          vendor_id: "10c4",
          product_id: "ea60",
          vendor: "<img src=x onerror=alert(1)>" + "V".repeat(120),
          product: "P".repeat(200) + "‮",
          serial: "S".repeat(150),
          speed_mbit: 12,
          interfaces: [{ class_id: 255, subclass_id: 0, class: "Vendor Specific" }],
        },
      ],
    },
  });
  await attachButton(page).click();
  const d = dialog(page);
  await expect(d.getByTestId("usb-device-1-2")).toContainText("<img src=x");
  await expect(page.locator("main img")).toHaveCount(0);
  await d.getByTestId("usb-device-1-2").getByRole("radio").check();
  await d.getByRole("button", { name: "Attach", exact: true }).click();
  await expect(d).toBeHidden();
  for (const size of [
    { width: 360, height: 740 },
    { width: 390, height: 844 },
    { width: 768, height: 900 },
    { width: 1280, height: 800 },
  ]) {
    await page.setViewportSize(size);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
      `${size.width}px sideways scroll`,
    ).toBe(true);
    expect(await clippedContent(page), `${size.width}px`).toEqual([]);
  }
  // and the dialog, on the narrowest screen
  await page.setViewportSize({ width: 360, height: 700 });
  await attachButton(page).click();
  await expect(dialog(page)).toBeVisible();
  expect(await clippedContent(page), "dialog at 360px").toEqual([]);
});

test("passes the accessibility scan in both themes, with a device attached and the dialog open", async ({
  page,
  app,
}) => {
  await allowIsolated(page);
  await app.login(WEB);
  await api(page, "POST", "/environments/shop/machines/web/usb", {
    device: "1-2",
    vendor_id: "10c4",
    product_id: "ea60",
  });
  await expect(section(page).getByTestId(/^usb-10c4-ea60-/)).toBeVisible();
  for (const theme of ["Light", "Dark"]) {
    await page.getByRole("button", { name: theme, exact: true }).click();
    await scan(page, `usb ${theme}`);
    await attachButton(page).click();
    await expect(dialog(page)).toBeVisible();
    await scan(page, `usb dialog ${theme}`);
    await page.keyboard.press("Escape");
    await expect(dialog(page)).toBeHidden();
  }
});
