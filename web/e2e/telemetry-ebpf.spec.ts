import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// Tracing a machine's services with eBPF (OBI), under the telemetry switch of the Telemetry tab, against the mock (web/mock/telemetry.mjs: it
// models what the fake daemon models: on needs telemetry on, `tracing` while the machine runs, `container` or `vm` as the mode, and it can be told
// to say unsupported or failing with a reason).
const TEL = "/environments/shop/machines/web/telemetry";
const telemetry = (page: Page) => page.getByRole("switch", { name: "Take this machine's telemetry" });
const ebpf = (page: Page) => page.getByRole("switch", { name: "Trace this machine's services (eBPF)" });
const state = (page: Page) => page.getByRole("status", { name: "State of the eBPF tracing" });
const force = (page: Page, data: Record<string, unknown>) =>
  page.request.post("/__mock/telemetry/ebpf", { data: { env: "shop", machine: "web", ...data } });
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/telemetry/calls")).json()) as {
      calls: { kind: string; method: string }[];
    }
  ).calls;
const consent = (page: Page) => page.getByRole("dialog", { name: "Trace this machine's services?" });

test.beforeEach(async ({ app }) => app.reset());

test("with telemetry off the switch is off and disabled, and says why", async ({ page, app }) => {
  await app.login(TEL);
  await expect(ebpf(page)).toHaveAttribute("aria-checked", "false");
  await expect(ebpf(page)).toBeDisabled();
  await expect(page.getByTestId("ebpf-cant")).toContainText("Turn telemetry on first");
  await expect(ebpf(page)).toHaveAccessibleDescription(/Turn telemetry on first/);
  await expect(state(page)).toContainText("Not tracing.");
  await expect(page.getByTestId("ebpf-origin")).toHaveText("Not set by anyone");
  // nothing was asked of the daemon
  expect((await calls(page)).filter((c) => c.method === "PUT")).toEqual([]);
});

test("turning it on asks first, and then says Tracing, where it runs, the version and whose choice it is; forgetting puts it back", async ({
  page,
  app,
}) => {
  await app.login(TEL);
  await telemetry(page).click();
  await expect(telemetry(page)).toHaveAttribute("aria-checked", "true");
  await expect(ebpf(page)).toBeEnabled();
  await ebpf(page).click();
  const dlg = consent(page);
  await expect(dlg).toBeVisible();
  await expect(dlg).toContainText("can contain secrets");
  await expect(dlg).toContainText("read the host's memory");
  await expect(dlg).toContainText("deliberate choice");
  await expect(dlg).toContainText("100 MB of memory and 1% of a core");
  await expect(dlg).toContainText("service.name");
  // Cancel acts on nothing
  await dlg.getByRole("button", { name: "Cancel" }).click();
  await expect(dlg).toHaveCount(0);
  await expect(ebpf(page)).toHaveAttribute("aria-checked", "false");
  expect((await calls(page)).filter((c) => c.kind === "ebpf")).toEqual([]);
  await ebpf(page).click();
  await dlg.getByRole("button", { name: "Trace its services" }).click();
  await expect(dlg).toHaveCount(0);
  await expect(ebpf(page)).toHaveAttribute("aria-checked", "true");
  await expect(state(page)).toContainText("Tracing.");
  await expect(page.getByTestId("ebpf-mode")).toHaveText("On the host, inside this container.");
  await expect(page.getByTestId("ebpf-version")).toHaveText("1.0.1");
  await expect(page.getByTestId("ebpf-restarts")).toHaveText("Not restarted.");
  await expect(page.getByTestId("ebpf-origin")).toHaveText("Set by a person");
  // forget the choice: back to nobody's, off
  await page.getByTestId("ebpf-source").locator("..").getByRole("button", { name: "Forget this choice" }).click();
  await expect(ebpf(page)).toHaveAttribute("aria-checked", "false");
  await expect(page.getByTestId("ebpf-origin")).toHaveText("Not set by anyone");
  await expect(state(page)).toContainText("Not tracing.");
  // and a person can turn it off by the switch (no question for that)
  await ebpf(page).click();
  await consent(page).getByRole("button", { name: "Trace its services" }).click();
  await expect(ebpf(page)).toHaveAttribute("aria-checked", "true");
  await ebpf(page).click();
  await expect(consent(page)).toHaveCount(0);
  await expect(ebpf(page)).toHaveAttribute("aria-checked", "false");
});

test("a refusal of the daemon is shown with its field, in the dialog, which stays open", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/Failed to load resource/); // the 400 is the point
  await app.login(TEL);
  await telemetry(page).click();
  await expect(ebpf(page)).toBeEnabled();
  // somebody else turned telemetry off since this page last asked
  await page.request.post("/__mock/telemetry/scenario", { data: { env: "shop", machine: "web", scenario: "off" } });
  await ebpf(page).click();
  await consent(page).getByRole("button", { name: "Trace its services" }).click();
  await expect(consent(page).getByRole("alert")).toContainText("/enabled: telemetry is off for this machine");
  await expect(consent(page)).toBeVisible();
  await consent(page).getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(ebpf(page)).toHaveAttribute("aria-checked", "false");
});

test("without the package wei-obi the daemon's refusal names it, in the dialog", async ({ page, app, allow }) => {
  allow.console.push(/Failed to load resource/); // the 409 is the point
  await app.login(TEL);
  await telemetry(page).click();
  await expect(ebpf(page)).toBeEnabled();
  await page.request.post("/__mock/telemetry/ebpf", {
    data: { env: "shop", machine: "web", notInstalled: true, clear: true },
  });
  await ebpf(page).click();
  await consent(page).getByRole("button", { name: "Trace its services" }).click();
  await expect(consent(page).getByRole("alert")).toContainText("install the wei-obi package");
  await expect(consent(page)).toBeVisible();
  await consent(page).getByRole("button", { name: "Cancel" }).click();
  await expect(ebpf(page)).toHaveAttribute("aria-checked", "false");
  // installed later: the same switch works without a reload
  await page.request.post("/__mock/telemetry/ebpf", {
    data: { env: "shop", machine: "web", notInstalled: false, clear: true },
  });
  await ebpf(page).click();
  await consent(page).getByRole("button", { name: "Trace its services" }).click();
  await expect(state(page)).toContainText("Tracing.");
});

test("when telemetry goes off the switch stays as it was set and the state says it waits; turning it off stays possible", async ({
  page,
  app,
}) => {
  await app.login(TEL);
  await telemetry(page).click();
  await ebpf(page).click();
  await consent(page).getByRole("button", { name: "Trace its services" }).click();
  await expect(state(page)).toContainText("Tracing.");
  await telemetry(page).click();
  await expect(telemetry(page)).toHaveAttribute("aria-checked", "false");
  await expect(ebpf(page)).toHaveAttribute("aria-checked", "true");
  await expect(ebpf(page)).toBeEnabled();
  await expect(state(page)).toContainText("Waiting for the machine, or for telemetry.");
  await expect(page.getByTestId("ebpf-reason")).toContainText("telemetry is off for this machine");
  await ebpf(page).click();
  await expect(ebpf(page)).toHaveAttribute("aria-checked", "false");
});

test("what the daemon says about a machine that can't, or is failing, is shown as text and in words", async ({
  page,
  app,
}) => {
  await app.login(TEL);
  await telemetry(page).click();
  await ebpf(page).click();
  await consent(page).getByRole("button", { name: "Trace its services" }).click();
  await expect(state(page)).toContainText("Tracing.");
  const hostile = "the kernel has no BTF <img src=x onerror=alert(1)> ‮gnp.exe /home/x/\u001b[31m";
  await force(page, { unsupported: hostile });
  await page.reload();
  await expect(state(page)).toContainText("Not supported for this machine.");
  await expect(page.getByTestId("ebpf-reason")).toContainText("<img src=x onerror=alert(1)>");
  await expect(page.getByTestId("ebpf-reason").locator(".log-mark").first()).toBeVisible();
  await expect(page.locator("main img, main script")).toHaveCount(0);
  expect(await page.evaluate(() => (window as unknown as { __x?: number }).__x)).toBeUndefined();
  // a person's off is still possible
  await expect(ebpf(page)).toBeEnabled();
  await force(page, { state: "failing", reason: "OBI exited with status 1: cannot load the probes", restarts: 3 });
  await page.reload();
  await expect(state(page)).toContainText("Failing.");
  await expect(state(page)).toContainText("cannot load the probes");
  await expect(page.getByTestId("ebpf-restarts")).toHaveText("Restarted 3 times.");
  await force(page, { state: "no_destination", reason: "no plugin of this environment takes OpenTelemetry" });
  await page.reload();
  await expect(state(page)).toContainText("No destination");
  await force(page, { state: "starting" });
  await page.reload();
  await expect(state(page)).toContainText("Starting.");
});

test("a machine that is stopped waits", async ({ page, app }) => {
  await app.login("/environments/blog/machines/site/telemetry");
  await telemetry(page).click();
  await expect(telemetry(page)).toHaveAttribute("aria-checked", "true");
  await ebpf(page).click();
  await consent(page).getByRole("button", { name: "Trace its services" }).click();
  await expect(state(page)).toContainText("Waiting for the machine");
  await expect(state(page)).toContainText("the machine is not running");
});

for (const theme of ["light", "dark"] as const) {
  test(`the eBPF switch, its dialog and its states are accessible and fit, ${theme} theme`, async ({ page, app }) => {
    await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
    await app.login(TEL);
    await scan(page, "telemetry, eBPF off with telemetry off");
    await telemetry(page).click();
    await ebpf(page).click();
    await expect(consent(page)).toBeVisible();
    await scan(page, "eBPF consent");
    await consent(page).getByRole("button", { name: "Trace its services" }).click();
    await expect(state(page)).toContainText("Tracing.");
    await scan(page, "telemetry, tracing");
    expect(await clippedContent(page)).toEqual([]);
    await force(page, { state: "failing", reason: "OBI exited with status 1", restarts: 2 });
    await page.reload();
    await expect(state(page)).toContainText("Failing.");
    await scan(page, "telemetry, eBPF failing");
    expect(await clippedContent(page)).toEqual([]);
  });
}

test("a narrow window keeps the eBPF section inside it", async ({ page, app }) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await app.login(TEL);
  await telemetry(page).click();
  await ebpf(page).click();
  await consent(page).getByRole("button", { name: "Trace its services" }).click();
  await expect(state(page)).toContainText("Tracing.");
  expect(await clippedContent(page)).toEqual([]);
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1),
  ).toBe(true);
});
