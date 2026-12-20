import { test, expect } from "./fixtures";

// A daemon once sent the same environment event forty times a second (every read of a tailnet member published it again). The page
// replaced its rows and cards each time, so a click on the Open link, the machine's name or a tab never landed ("element is not
// stable ... detached from the DOM"). The same state again must change nothing in the page.
test.beforeEach(async ({ app }) => app.reset());

test("a flood of identical environment events leaves the links and tabs clickable", async ({ page, app }) => {
  await app.login("/");
  const flood = () =>
    page.request.post("/__mock/flood", {
      data: { env: "shop", count: 400, every_ms: 15 },
    });
  await flood();
  // the environment's card, from the Overview
  await page.getByRole("link", { name: "shop", exact: true }).first().click({ timeout: 5000 });
  await expect(page).toHaveURL(/\/environments\/shop$/);
  await flood();
  await page.getByRole("link", { name: "web", exact: true }).first().click({ timeout: 5000 });
  await expect(page).toHaveURL(/\/machines\/web$/);
  await flood();
  await page.getByRole("tab", { name: "Settings" }).click({ timeout: 5000 });
  await expect(page).toHaveURL(/\/machines\/web\/settings$/);
  await flood();
  await page.getByRole("tab", { name: "Terminal" }).click({ timeout: 5000 });
  await expect(page).toHaveURL(/\/machines\/web\/terminal$/);
});
