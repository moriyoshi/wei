import { test, expect } from "./fixtures";

// The agent update line of the machine pane (web/src/components/AgentUpdate.tsx), shown on a stand-in page: the pane itself
// is wired to it by the Overview, so these tests set the mock's state and read the line where MachineNotes shows it.

test.beforeEach(async ({ app }) => app.reset());

const WEB = "/environments/shop/machines/web";
const set = (page: import("@playwright/test").Page, o: object) =>
  page.request.post("/__mock/agent-update", {
    data: { env: "shop", machine: "web", ...o },
  });
const calls = async (page: import("@playwright/test").Page) =>
  (await (await page.request.get("/__mock/agent-update-calls")).json()).calls;

test("nothing is shown while the agent is current", async ({ page, app }) => {
  await app.login(WEB);
  await set(page, { update: { state: "current" } });
  await expect(page.getByTestId("agent-update")).toHaveCount(0);
});

test("a wait for jobs is one line with Update now", async ({ page, app }) => {
  await app.login(WEB);
  await set(page, { update: { state: "waiting", reason: "jobs", jobs: 2 } });
  const line = page.getByTestId("agent-update");
  await expect(line).toContainText("Agent update waits for 2 jobs to finish");
  await set(page, { update: { state: "waiting", reason: "jobs", jobs: 1 } });
  await expect(line).toContainText("waits for 1 job to finish");
  await line.getByRole("button", { name: "Update now" }).click();
  await expect(line).toContainText("Updating the agent...");
  await expect(line.getByRole("button", { name: "Update now" })).toHaveCount(0);
  expect(await calls(page)).toEqual([{ env: "shop", machine: "web", force: false }]);
});

test("a failure names the reason and the next try, and offers Update now", async ({ page, app }) => {
  await app.login(WEB);
  const at = new Date(2026, 11, 19, 23, 40).toISOString();
  await set(page, {
    update: {
      state: "failed",
      reason: "rolled_back",
      detail: "the new agent did not answer",
      next_try_at: at,
    },
  });
  const line = page.getByTestId("agent-update");
  await expect(line).toContainText(
    /Couldn't update the agent: the new agent did not answer\. Next try at (23:40|11:40\s?PM)\./,
  );
  await expect(line.getByRole("button", { name: "Update now" })).toBeVisible();
});

test("an unreachable agent says so", async ({ page, app }) => {
  await app.login(WEB);
  await set(page, {
    update: {
      state: "unreachable",
      reason: "incus_agent",
      detail: "Incus's own agent in the machine is not running",
    },
  });
  await expect(page.getByTestId("agent-update")).toContainText(
    "Couldn't reach the agent to update it: Incus's own agent in the machine is not running",
  );
});

test("a machine with automatic updates off says so and updates when asked", async ({ page, app }) => {
  await app.login(WEB);
  await set(page, {
    update: { state: "disabled" },
    result: { state: "current" },
  });
  const line = page.getByTestId("agent-update");
  await expect(line).toContainText("Automatic agent updates are off for this machine");
  await line.getByRole("button", { name: "Update now" }).click();
  await expect(page.getByTestId("agent-update")).toHaveCount(0);
});

test("a terminal that is open makes Update now ask first, and Update anyway forces it", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/409/); // the refusal that the page asks about
  await app.login(WEB);
  await set(page, {
    update: { state: "waiting", reason: "windows_terminal" },
    terminal_open: true,
  });
  const line = page.getByTestId("agent-update");
  await expect(line).toContainText("waits for the open terminal to close");
  await line.getByRole("button", { name: "Update now" }).click();
  await expect(line).toContainText("A terminal is open and the update may end it.");
  expect(await calls(page)).toEqual([]);
  await line.getByRole("button", { name: "Cancel" }).click();
  await expect(line.getByRole("button", { name: "Update now" })).toBeVisible();
  await line.getByRole("button", { name: "Update now" }).click();
  await line.getByRole("button", { name: "Update anyway" }).click();
  await expect(line).toContainText("Updating the agent...");
  expect(await calls(page)).toEqual([{ env: "shop", machine: "web", force: true }]);
});
