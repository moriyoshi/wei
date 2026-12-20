import { test, expect } from "./fixtures";
import { runningOperationId } from "./pages";
import { LONG } from "../mock/data.mjs";

test.beforeEach(async ({ app }) => app.reset());

// The first list of environments is asked for while the state stream already tells what happens. An answer that was true when
// the request was served but arrives after the stream said the operation ended must not bring the operation back: the
// snapshot form stayed locked ("is busy with another operation") until the page was reloaded.
test("a slow first list does not bring back an operation that the stream said ended", async ({
  page,
  app,
  request,
}) => {
  await app.reset("long");
  await app.login();
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  const opId = await runningOperationId(request, token);
  await app.config({ list_delay_ms: 3000 });
  await page.goto(`/environments/${LONG.env}/snapshots`);
  await page.waitForTimeout(300); // the request has been served: the machine is busy in its answer
  await request.delete(`/wei/1.0/operations/${opId}`, {
    headers: { Authorization: `Bearer ${token}` },
  });
  // the stream says the operation ended within a second; the answer to the list comes after that
  await page.waitForTimeout(4500);
  await expect(page.getByLabel("Name", { exact: true })).toBeEnabled({
    timeout: 5_000,
  });
  await expect(page.getByText(/is busy with another operation/)).toHaveCount(0);
});
