import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// The tray's cards for the requests of machines for a volume they are not members of, and the Volumes tab's line about the daemon's cap,
// against the mock (web/mock/volumes.mjs). Nothing waits to begin with: a test raises what it needs.
const api = async (page: Page, method: string, path: string, data?: unknown) => {
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  return page.request.fetch(`/wei/1.0${path}`, { method, data, headers: { Authorization: `Bearer ${token}` } });
};
const control = (page: Page, name: string, data: Record<string, unknown> = {}) =>
  page.request.post(`/__mock/volumes/${name}`, { data });
const ask = async (page: Page, data: Record<string, unknown> = {}) =>
  (
    (await (
      await control(page, "ask", { env: "shop", machine: "web", volume: "app", path: "/srv/app", ...data })
    ).json()) as { id: string }
  ).id;
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/volumes/calls")).json()) as {
      calls: { method: string; path: string; body?: any }[];
    }
  ).calls;
const tray = (page: Page) => page.getByRole("region", { name: "Requests from machines" });
const cards = (page: Page) => tray(page).getByTestId("volume-ask-card");

test.beforeEach(async ({ app, page }) => {
  await app.reset();
  // the volumes a machine may ask for
  await app.login("/");
  await api(page, "POST", "/environments/shop/volumes", {
    name: "app",
    kind: "config",
    files: [{ key: "a.yml", content: "a: 1\n" }],
  });
  await api(page, "POST", "/environments/shop/volumes", { name: "data", size_bytes: 64 << 20 });
  await api(page, "POST", "/environments/shop/volumes", { name: "tok", kind: "secret" });
});

test.describe("a request for a volume", () => {
  test("opens the tray without taking the focus, says so once, and is allowed once", async ({ page }) => {
    await expect(tray(page)).toHaveCount(0);
    const before = await page.evaluate(() => document.activeElement?.tagName);
    await ask(page, { attempts: 2, program: { name: "cat", pid: 4242, user: "app" } });
    await expect(tray(page)).toBeVisible();
    await expect(cards(page)).toHaveCount(1);
    const card = cards(page).first();
    await expect(card).toContainText("web");
    await expect(card).toContainText("(shop)");
    await expect(card).toContainText("wants to use the volume app at /srv/app");
    await expect(card).toContainText("Asked 2 times");
    await expect(card).toContainText(/waits \d:\d\d more/);
    await expect(card).toContainText("Program, as the machine reports it: cat, pid 4242, user app");
    expect(await page.evaluate(() => document.activeElement?.tagName)).toBe(before);
    await expect(page.getByTestId("requests-announcer")).toHaveText(
      "Volume request: web wants to use the volume app at /srv/app. 1 waiting.",
    );
    await expect(page.getByRole("button", { name: "Requests from machines: 1 waiting" }).first()).toBeVisible();
    await expect(page).toHaveTitle(/^\(1\) Overview - wei$/);
    // a config volume is read-only: there is no access to choose
    await expect(card.getByLabel("Access")).toHaveCount(0);
    await card.getByRole("button", { name: "Allow once" }).click();
    await expect(cards(page)).toHaveCount(0);
    const c = (await calls(page)).filter((x) => x.path.includes("volume-requests"));
    expect(c).toHaveLength(1);
    expect(c[0]!.body).toEqual({ decision: "allow", scope: "once", access: "ro" });
    await expect(page.getByTestId("requests-announcer")).toHaveText(
      "Allowed until it stops, read-only: web use the volume app at /srv/app",
    );
    // the machine is a member that came from a request
    const vs = (await (await api(page, "GET", "/environments/shop/volumes")).json()).metadata as any[];
    expect(vs.find((v) => v.name === "app").members).toMatchObject([
      { machine: "web", source: "request", mount: "on_demand" },
    ]);
  });

  test("allowed as a member, with the access that was chosen for a shared volume", async ({ page }) => {
    await ask(page, { volume: "data", path: "/srv/data" });
    const card = cards(page).first();
    await expect(card.getByLabel("Access")).toHaveValue("ro");
    await card.getByLabel("Access").selectOption("rw");
    await card.getByRole("button", { name: "Allow as a member" }).click();
    await expect(cards(page)).toHaveCount(0);
    const c = (await calls(page)).filter((x) => x.path.includes("volume-requests"));
    expect(c[0]!.body).toEqual({ decision: "allow", scope: "member", access: "rw" });
    const vs = (await (await api(page, "GET", "/environments/shop/volumes")).json()).metadata as any[];
    expect(vs.find((v) => v.name === "data").members).toMatchObject([
      { machine: "web", access: "rw", source: "person", mount: "auto", path: "/srv/data" },
    ]);
  });

  test("denied: nothing is given, and the answer carries nothing else", async ({ page }) => {
    await ask(page, { volume: "tok", path: "" });
    const card = cards(page).first();
    await expect(card).toContainText("wants to use the volume tok");
    await expect(card).toContainText("This volume holds secrets");
    await card.getByRole("button", { name: "Deny" }).click();
    await expect(cards(page)).toHaveCount(0);
    const c = (await calls(page)).filter((x) => x.path.includes("volume-requests"));
    expect(c[0]!.body).toEqual({ decision: "deny" });
    const vs = (await (await api(page, "GET", "/environments/shop/volumes")).json()).metadata as any[];
    expect(vs.find((v) => v.name === "tok").members).toEqual([]);
  });

  test("one answered in another window says so and keeps no buttons", async ({ page, allow }) => {
    allow.console.push(/409/);
    const id = await ask(page);
    await expect(cards(page)).toHaveCount(1);
    await page.route(/\/volume-requests\//, async (route) => {
      await api(page, "POST", `/environments/shop/volume-requests/${id}`, { decision: "deny" });
      await route.continue();
    });
    await cards(page).getByRole("button", { name: "Allow once" }).click();
    await expect(tray(page).getByTestId("requests-note")).toContainText("Already denied in another window");
    await expect(cards(page).getByRole("button", { name: "Allow once" })).toHaveCount(0);
  });

  test("answered by another client's call, the card goes at once", async ({ page }) => {
    const id = await ask(page);
    await expect(cards(page)).toHaveCount(1);
    await api(page, "POST", `/environments/shop/volume-requests/${id}`, { decision: "deny" });
    await expect(cards(page)).toHaveCount(0);
  });

  test("a page over plain http from another computer can't answer, and says where", async ({ page, allow }) => {
    allow.console.push(/403/);
    await control(page, "scenario", { insecure: true });
    await ask(page);
    const card = cards(page).first();
    await card.getByRole("button", { name: "Deny" }).click();
    await expect(card.getByRole("alert")).toContainText("not decided over plain http");
  });

  test("what the machine says is text: hostile and long words stay inside the card, axe finds nothing, in both themes", async ({
    page,
  }) => {
    for (let i = 0; i < 3; i++)
      await ask(page, {
        machine: i === 0 ? "web" : i === 1 ? "db" : "worker",
        volume: ["app", "data", "tok"][i],
        path: `/srv/${"p".repeat(120)}${i}/<img src=x onerror=alert(1)>\u202e/gpj.exe`,
        program: { name: `<script>window.__pwned=1</script>\u202e${"n".repeat(200)}`, pid: 1, user: "u".repeat(100) },
      });
    await expect(cards(page)).toHaveCount(3);
    expect(await page.evaluate(() => (window as any).__pwned)).toBeUndefined();
    await expect(tray(page).locator("img")).toHaveCount(0);
    // no control or direction-changing character reaches the page as it was sent
    expect(await tray(page).innerText()).not.toMatch(/[\u202e]/);
    for (const theme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await scan(page, `volume requests tray, ${theme}`);
    }
    for (const size of [
      { width: 360, height: 740 },
      { width: 390, height: 844 },
      { width: 768, height: 900 },
      { width: 1280, height: 800 },
    ]) {
      await page.setViewportSize(size);
      expect(await clippedContent(page), `${size.width}px`).toEqual([]);
      const box = await tray(page).boundingBox();
      expect(box!.x + box!.width).toBeLessThanOrEqual(size.width);
    }
  });
});

test.describe("the daemon's cap on the shared volumes", () => {
  test("is a meter on the Volumes tab, and a size that would go over it is refused naming the size", async ({
    page,
    allow,
  }) => {
    allow.console.push(/400/);
    await control(page, "scenario", { max_total_bytes: 100 << 20 });
    await page.goto("/environments/shop/volumes");
    const cap = page.getByTestId("vol-cap");
    await expect(cap).toContainText("Shared volumes, all environments");
    await expect(cap).toContainText("64.0 MiB of 100 MiB (64%)");
    await expect(cap).toContainText("volumes.max_total_bytes");
    await page.getByRole("button", { name: "Add a volume..." }).click();
    const d = page.getByRole("dialog", { name: "Add a volume" });
    await d.getByLabel("Name").fill("big");
    await d.getByLabel(/^Size/).fill("512MiB");
    await d.getByRole("button", { name: "Add volume" }).click();
    await expect(d).toContainText("volumes.max_total_bytes");
    await expect(d.getByLabel(/^Size/)).toHaveAttribute("aria-invalid", "true");
    await scan(page, "volumes tab with a cap, refusal");
  });

  test("without a cap it says what the volumes add up to", async ({ page }) => {
    await page.goto("/environments/shop/volumes");
    await expect(page.getByTestId("vol-cap")).toContainText("add up to 64.0 MiB");
    await expect(page.getByTestId("vol-cap").getByRole("meter")).toHaveCount(0);
  });

  test("a member that came from a request is shown as such", async ({ page }) => {
    const id = await ask(page, { volume: "data", path: "" });
    await api(page, "POST", `/environments/shop/volume-requests/${id}`, { decision: "allow", scope: "once" });
    await page.goto("/environments/shop/volumes");
    await expect(page.getByTestId("volume-data").getByTestId("vol-member-web")).toContainText("Allowed on request");
  });
});
