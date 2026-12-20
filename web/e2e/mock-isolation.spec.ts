import { test, expect } from "./fixtures";

const API = "/wei/1.0";

// What an operation of one test did must not reach the next. An operation that is still running its script after the mock was
// reset used to broadcast its environment into the new state's stream: the next test's page then showed a machine busy with an
// operation that the new state had never heard of, and asked for its log (404 in the console, in the middle of an unrelated test).
test("an operation that was running when the mock was reset says nothing to the next page", async ({
  page,
  app,
  request,
  allow,
}) => {
  // The reset ends the session of the page that is still open: what it asks for in the meantime (the figures of the Overview) is refused.
  allow.console.push(/401/);
  await app.reset();
  await app.login("/");
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const r = await request.post(`${API}/environments/shop/:suspend`, {
    headers: { Authorization: `Bearer ${token}` },
    data: { machines: ["worker"] },
  });
  expect(r.status()).toBe(202);
  await app.reset(); // the suspension is still running its script (it ends 400 ms after it began)
  await page.goto("/environments/shop/machines/worker/operations#login=dev");
  await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
  await page.waitForTimeout(1500); // longer than the old script needs to speak
  await expect(page.locator(".busy-line")).toHaveCount(0);
  await expect(page.getByText("Waiting for output")).toHaveCount(0);
});

test("a log whose operation the daemon no longer has says so, instead of waiting for output", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/404/);
  await app.reset();
  await page.route("**/operations/*/events", (route) =>
    route.fulfill({
      status: 404,
      contentType: "application/json",
      body: JSON.stringify({
        type: "error",
        error: "No such operation.",
        error_code: 404,
      }),
    }),
  );
  await app.login("/environments/lab/machines/runner/operations"); // runner is busy from the start
  await page.getByRole("link", { name: "Log of provision" }).click(); // the log is on the operation's page
  await expect(page.getByText("The log stopped here: the daemon no longer has this operation")).toBeVisible();
  await expect(page.getByText("Waiting for output")).toHaveCount(0);
});
