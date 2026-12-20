import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// Funnel against the mock (web/mock/tailnet.mjs): a port is made public only with the address typed in, a Vagrantfile's ask waits in the tray,
// and "Public" is said wherever the machine is shown. The real public path (visitors from the internet) is not here: no mock can show it.
const scenario = (page: Page, data: Record<string, unknown>) => page.request.post("/__mock/tailnet/scenario", { data });
const URL443 = "https://web-shop.tail1234.ts.net/";
const NOTICE =
  "Anyone on the internet can reach this service. Nothing on this computer or in the tailnet's rules asks them who they are.";
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/tailnet/calls")).json()) as {
      calls: {
        method: string;
        funnel?: unknown;
        public_port?: number;
        body?: { machine_port: number; confirm_url: string };
      }[];
    }
  ).calls.filter((c) => c.funnel);
const sw = (page: Page) => page.locator("#tailnet").getByRole("switch", { name: /Put this machine on the tailnet/ });
const section = (page: Page) => page.getByTestId("funnel-section");

// The machine is a member and up.
async function member(page: Page, app: { login: (p: string) => Promise<void> }) {
  await scenario(page, { host_key: true });
  await app.login("/environments/shop/machines/web/settings");
  await sw(page).click();
  await expect(page.locator("#tailnet").getByTestId("tailnet-state")).toContainText("On the tailnet");
}

test.beforeEach(async ({ app }) => app.reset());

test("a port becomes public only when the address is typed in; the button is off until then", async ({ page, app }) => {
  await member(page, app);
  await expect(section(page)).toContainText("Nothing of this machine is public");
  await page.getByTestId("funnel-open-443").click();
  const dlg = page.getByRole("dialog");
  await expect(dlg.getByTestId("funnel-notice")).toHaveText(NOTICE);
  await expect(dlg.getByTestId("funnel-url")).toHaveText(URL443);
  const go = dlg.getByRole("button", { name: "Make it public" });
  await dlg.getByLabel("The machine's port").fill("8080");
  await expect(go).toBeDisabled();
  await dlg.getByLabel(/Type the address above/).fill("https://web-shop.tail1234.ts.net:8443/");
  await expect(go).toBeDisabled();
  await scan(page, "the dialog that makes a port public");
  await dlg.getByLabel(/Type the address above/).fill("HTTPS://web-shop.tail1234.ts.net");
  await expect(go).toBeEnabled();
  expect(await calls(page)).toEqual([]); // nothing was sent while it was not typed
  await go.click();
  await expect(dlg).toBeHidden();
  const rule = section(page).getByTestId("funnel-rule");
  await expect(rule).toContainText("https://web-shop.tail1234.ts.net");
  await expect(rule).toContainText("to port 8080");
  await expect(rule).toHaveAttribute("data-state", "up");
  const sent = (await calls(page)).filter((c) => c.method === "PUT");
  expect(sent).toHaveLength(1);
  expect(sent[0]!.body).toEqual({ machine_port: 8080, confirm_url: "HTTPS://web-shop.tail1234.ts.net" });
  // The port is taken: the section offers the other two only.
  await expect(page.getByTestId("funnel-open-443")).toHaveCount(0);
  await expect(page.getByTestId("funnel-open-8443")).toBeVisible();
  await scan(page, "the machine's Funnel section");
});

test("Public is said wherever the machine is shown, with the sentence on every page, until the port is closed", async ({
  page,
  app,
}) => {
  await member(page, app);
  await page.getByTestId("funnel-open-443").click();
  await page.getByRole("dialog").getByLabel("The machine's port").fill("3000");
  await page
    .getByRole("dialog")
    .getByLabel(/Type the address above/)
    .fill(URL443);
  await page.getByRole("dialog").getByRole("button", { name: "Make it public" }).click();
  await expect(page.getByTestId("public-badge")).toContainText("Public"); // the machine's page
  await expect(page.getByTestId("public-banner")).toContainText(NOTICE);
  await page.goto("/");
  await expect(page.getByTestId("public-banner")).toContainText("1 service on 1 machine is public on the internet");
  await expect(page.getByRole("listitem").filter({ hasText: "web" }).getByTestId("public-badge").first()).toBeVisible();
  await page.goto("/tailnet");
  await expect(page.getByRole("row", { name: /shop \/ web/ }).getByTestId("public-badge")).toBeVisible();
  await scan(page, "the Tailnet page with a public machine");
  // Closing asks for nothing typed: making less public needs no confirmation.
  await page.goto("/environments/shop/machines/web/settings");
  await section(page).getByRole("button", { name: /Close/ }).click();
  await expect(page.getByTestId("public-banner")).toHaveCount(0);
  await expect(page.getByTestId("public-badge")).toHaveCount(0);
  expect((await calls(page)).filter((c) => c.method === "DELETE")).toHaveLength(1);
});

test("a rule that the tailnet does not allow shows its error and says who can fix it", async ({ page, app }) => {
  await member(page, app);
  await scenario(page, { funnel_state: "error" });
  await page.getByTestId("funnel-open-443").click();
  await page.getByRole("dialog").getByLabel("The machine's port").fill("8080");
  await page
    .getByRole("dialog")
    .getByLabel(/Type the address above/)
    .fill(URL443);
  await page.getByRole("dialog").getByRole("button", { name: "Make it public" }).click();
  const rule = section(page).getByTestId("funnel-rule");
  await expect(rule).toHaveAttribute("data-state", "error");
  await expect(rule).toContainText("Not served");
  await expect(rule).toContainText("funnel");
});

test("a Vagrantfile's ask waits in the tray and is answered by typing the address, or declined", async ({
  page,
  app,
}) => {
  await member(page, app);
  await page.goto("/");
  await scenario(page, {
    funnel_asks: [{ environment: "shop", machine: "web", public_port: 443, machine_port: 8080 }],
  });
  const tray = page.getByRole("region", { name: "Requests from machines" });
  await expect(page.getByRole("button", { name: /Requests from machines: 1 waiting/ })).toBeVisible();
  await expect(page.getByTestId("requests-announcer")).toContainText("asks to make its port 8080 public");
  const card = tray.getByTestId("funnel-ask-card");
  await expect(card).toContainText(NOTICE);
  await scan(page, "the tray with an ask for Funnel");
  expect((await calls(page)).filter((c) => c.method === "PUT")).toEqual([]); // held
  await card.getByRole("button", { name: /Allow/ }).click();
  const dlg = page.getByRole("dialog");
  await expect(dlg.getByLabel("The machine's port")).toHaveValue("8080");
  await expect(dlg.getByRole("button", { name: "Make it public" })).toBeDisabled();
  await dlg.getByLabel(/Type the address above/).fill(URL443);
  await dlg.getByRole("button", { name: "Make it public" }).click();
  await expect(dlg).toBeHidden();
  await expect(page.getByTestId("public-banner")).toBeVisible();
  const put = (await calls(page)).filter((c) => c.method === "PUT");
  expect(put).toHaveLength(1);
  expect(put[0]!.body?.machine_port).toBe(8080);
  // A second ask is declined, and the tray empties.
  await scenario(page, { funnel_asks: [{ environment: "shop", machine: "web", public_port: 8443, machine_port: 22 }] });
  await tray
    .getByTestId("funnel-ask-card")
    .getByRole("button", { name: /Decline/ })
    .click();
  await expect(tray.getByTestId("funnel-ask-card")).toHaveCount(0);
  expect((await calls(page)).filter((c) => c.funnel === "decline")).toHaveLength(1);
});

test("a daemon that forbids Funnel offers nothing and says so", async ({ page, app }) => {
  await member(page, app);
  await scenario(page, { funnel_forbidden: true });
  await expect(page.getByTestId("funnel-forbidden")).toContainText("tailscale.funnel: forbid");
  await expect(page.getByTestId("funnel-open-443")).toHaveCount(0);
});
