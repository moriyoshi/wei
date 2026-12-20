import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { scan } from "./checks";

// A box suggests plugins and turns nothing on (against the mock: web/mock/server.mjs boxes, web/mock/plugins.mjs launch route). Add a box chooses
// them, the box's row shows them, the launch dialog opens with them ticked and their permissions on show, and the launch request carries only
// what is still ticked.
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/plugins/calls")).json()) as {
      calls: { method: string; path: string; body?: any; launch?: boolean }[];
    }
  ).calls;
const NAME = "team/suggests";

test.beforeEach(async ({ app }) => app.reset());

async function addWithSuggestion(page: Page) {
  await page.getByRole("button", { name: "Add box" }).first().click();
  await page.getByRole("menuitem", { name: "Add an image or a box from a URL..." }).click();
  const d = page.getByRole("dialog", { name: "Add a box" });
  await d.getByLabel("Name").fill(NAME);
  const group = d.getByTestId("box-suggest-plugins");
  await expect(group.getByTestId("box-suggest-picker")).toBeHidden();
  await group.getByText("Suggested plugins", { exact: false }).first().click();
  await group.getByRole("checkbox", { name: /Certificate manager/ }).check();
  await expect(group).toContainText("Suggested plugins (1)");
  await scan(page, "add a box with a suggested plugin");
  await d.getByRole("button", { name: "Add box" }).click();
  await expect(d.getByText("The box was added. Nothing is running yet.")).toBeVisible({ timeout: 20_000 });
  return d;
}

test("a box added with a suggested plugin shows it on its row, and the launch dialog opens with it ticked", async ({
  page,
  app,
}) => {
  await app.login("/boxes");
  const d = await addWithSuggestion(page);
  await d.getByRole("button", { name: "Close" }).click();
  const row = page.getByRole("row", { name: new RegExp(NAME) });
  await expect(row.getByTestId("box-suggests")).toContainText("Suggests plugins: Certificate manager");
  await row.getByRole("button", { name: `Launch a machine from ${NAME}` }).click();
  const l = page.getByRole("dialog", { name: `Launch a machine from ${NAME}` });
  const section = l.getByTestId("launch-plugins");
  // The group is open, the suggestion is ticked, and what it may do is in front of the person.
  await expect(section.getByTestId("launch-plugins-list")).toBeVisible();
  await expect(section.getByRole("checkbox", { name: /Certificate manager/ })).toBeChecked();
  await expect(section.getByTestId("launch-plugin-certs-suggested")).toContainText("suggested by this box");
  await expect(section.getByTestId("plugin-permission")).toHaveCount(6);
  await expect(section.getByRole("checkbox", { name: /Gossip/ })).toHaveCount(0);
  await scan(page, "launch dialog with a suggested plugin ticked");
  // Untick: the launch then carries no plugin, and the button says Launch.
  await section.getByRole("checkbox", { name: /Certificate manager/ }).uncheck();
  await expect(l.getByRole("button", { name: "Accept and launch" })).toHaveCount(0);
  await l.getByRole("button", { name: "Launch", exact: true }).click();
  await expect(l.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
  expect((await calls(page)).filter((x) => x.method === "PUT")).toHaveLength(0);
});

test("launching with the suggestion left ticked turns it on with the hash that was shown", async ({ page, app }) => {
  await app.login("/boxes");
  const d = await addWithSuggestion(page);
  await d.getByRole("button", { name: "Launch a machine" }).click();
  const l = page.getByRole("dialog", { name: `Launch a machine from ${NAME}` });
  await expect(l.getByRole("checkbox", { name: /Certificate manager/ })).toBeChecked();
  await l.getByRole("button", { name: "Accept and launch" }).click();
  await expect(l.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
  const put = (await calls(page)).filter((x) => x.method === "PUT");
  expect(put).toHaveLength(1);
  expect(put[0]!.launch).toBe(true);
  expect(put[0]!.body.accept).toMatch(/^[0-9a-f]{64}$/);
});

test("the box's page changes what it suggests, and a launch from it follows", async ({ page, app }) => {
  await app.login("/boxes");
  const d = await addWithSuggestion(page);
  await d.getByRole("button", { name: "Close" }).click();
  await page.getByRole("link", { name: NAME }).click();
  const card = page.getByTestId("box-suggestions");
  await expect(card.getByRole("checkbox", { name: /Certificate manager/ })).toBeChecked();
  const save = card.getByRole("button", { name: "Save suggestions" });
  await expect(save).toBeDisabled();
  await card.getByRole("checkbox", { name: /Certificate manager/ }).uncheck();
  await save.click();
  await expect(card.getByText("Saved.")).toBeVisible();
  await expect(page.getByTestId("box-suggests")).toHaveCount(0);
  await page
    .getByRole("button", { name: /Launch a machine/ })
    .first()
    .click();
  const l = page.getByRole("dialog", { name: `Launch a machine from ${NAME}` });
  await expect(l.getByTestId("launch-plugins-suggested")).toHaveCount(0);
  await expect(l.getByRole("checkbox", { name: /Certificate manager/ })).toBeHidden();
});
