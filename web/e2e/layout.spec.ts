import { test, expect } from "./fixtures";
import type { Page } from "@playwright/test";
import { clippedContent, openNotices } from "./checks";
import { PAGES, multiMachineOperationId, openDesktop, runningOperationId } from "./pages";
import { LONG } from "../mock/data.mjs";

test.beforeEach(async ({ app }) => app.reset());

const SMALL = [
  { width: 360, height: 740 },
  { width: 390, height: 844 },
  { width: 768, height: 900 },
];

for (const size of [...SMALL, { width: 1280, height: 800 }]) {
  test(`the AI clients page fits at ${size.width}px, with hostile names and a watched terminal`, async ({
    page,
    app,
  }) => {
    test.setTimeout(90_000);
    await page.setViewportSize(size);
    await app.login();
    await page.request.post("/__mock/ai/session", {
      data: { client: "C".repeat(200), machine: "web" },
    });
    await page.request.post("/__mock/ai/session", {
      data: {
        client: "<img src=x onerror=alert(1)>",
        machine: "db",
        state: "ended",
        reason: "r".repeat(400),
      },
    });
    await page.request.post("/__mock/ai/screen", {
      data: {
        client: "S".repeat(200),
        machine: "web",
        width: 1280,
        height: 800,
      },
    });
    await page.request.post("/__mock/ai/screen", {
      data: {
        client: "<img src=x onerror=alert(1)>",
        machine: "db",
        kind: "console",
        state: "ended",
        reason: "r".repeat(400),
      },
    });
    await page.goto("/ai");
    await expect(page.getByRole("table", { name: "MCP tokens" })).toBeVisible();
    await expect(page.getByRole("table", { name: "Screens held by AI clients" }).locator("tbody tr")).toHaveCount(2);
    await expect(page.getByRole("table", { name: "Terminals held by AI clients" }).locator("tbody tr")).toHaveCount(2);
    await page.waitForTimeout(150);
    expect(await clippedContent(page), "list").toEqual([]);
    await page.getByRole("link", { name: /^Watch C/ }).click();
    await expect(page.locator(".logbar .badge")).toHaveText("Watching");
    await page.waitForTimeout(150);
    expect(await clippedContent(page), "watching").toEqual([]);
    await page.getByRole("button", { name: "End", exact: true }).click();
    await expect(page.getByRole("dialog", { name: "End this terminal?" })).toBeVisible();
    expect(await clippedContent(page), "end dialog").toEqual([]);
    await page.keyboard.press("Escape");
    await page.getByRole("button", { name: /^End S+…'s desktop/ }).click();
    await expect(page.getByRole("dialog", { name: "End this screen?" })).toBeVisible();
    expect(await clippedContent(page), "end screen dialog").toEqual([]);
  });
}

for (const size of SMALL) {
  test(`the terminal page fits at ${size.width}px, with other sessions, the question and the end`, async ({
    page,
    app,
  }) => {
    test.setTimeout(90_000);
    await page.setViewportSize(size);
    await app.login();
    for (let i = 0; i < 3; i++)
      await page.request.post("/__mock/webterm/create", {
        data: { env: "shop", machine: "web" },
      });
    await page.goto("/environments/shop/machines/web/terminal");
    await expect(page.getByText("Connected", { exact: true })).toBeVisible();
    await expect(page.getByRole("list", { name: "Other sessions on this machine" }).getByRole("listitem")).toHaveCount(
      3,
    );
    await page.waitForTimeout(150);
    expect(await clippedContent(page), "sessions").toEqual([]);
    for (const name of ["End session", "Use this session, started"]) {
      const b = await page
        .getByRole("button", { name: new RegExp(name) })
        .first()
        .boundingBox();
      expect(b, name).not.toBeNull();
      expect(b!.x + b!.width, name).toBeLessThanOrEqual(size.width);
    }
    await page.getByLabel("Terminal input").focus();
    await page.keyboard.type("vi");
    await page.keyboard.press("Enter");
    await expect
      .poll(async () =>
        (await (await page.request.post("/__mock/webterm/state")).json()).sessions.some(
          (x: { full_screen: boolean }) => x.full_screen,
        ),
      )
      .toBe(true);
    await page.getByRole("button", { name: "End session", exact: true }).click();
    await expect(page.getByRole("dialog", { name: "End this session?" })).toBeVisible();
    expect(await clippedContent(page), "question").toEqual([]);
    await page.getByRole("dialog").getByRole("button", { name: "End session" }).click();
    await expect(page.getByRole("status", { name: "Session ended" })).toBeVisible();
    expect(await clippedContent(page), "ended").toEqual([]);
  });

  test(`the screen page fits at ${size.width}px, with the viewer, its dialogs and hostile app names`, async ({
    page,
    app,
  }) => {
    test.setTimeout(90_000);
    await app.config({ apps: "evil" });
    await page.setViewportSize(size);
    await app.login();
    const check = async (what: string) => {
      await page.waitForTimeout(150);
      expect(await clippedContent(page), what).toEqual([]);
    };
    await openDesktop(page);
    await check("viewer");
    const add = (w: object) =>
      page.request.post("/__mock/screen/window", {
        data: { env: "shop", machine: "web", ...w },
      });
    await add({
      title: "A very long title that goes on and on and on and on and on and on and on and on and on",
      app_id: "an.application.with.a.long.id.that.keeps.going",
      closes: "dialog",
    });
    await add({ title: "W".repeat(300), app_id: "A".repeat(200) });
    await expect(page.getByRole("list", { name: "Open windows" }).getByRole("listitem")).toHaveCount(2);
    await page.getByRole("button", { name: /^Close an\.application/ }).click();
    await expect(page.getByRole("list", { name: /^Dialogs of/ })).toBeVisible();
    await check("windows, a dialog and a note");
    // The toolbar wraps: every control is on the screen and big enough to press.
    for (const name of ["Type in the screen", "Apps", "Run a command", "Stop desktop", "Full screen", "Screenshot"]) {
      const box = await page.getByRole("button", { name }).boundingBox();
      expect(box, name).not.toBeNull();
      expect(box!.x, name).toBeGreaterThanOrEqual(0);
      expect(box!.x + box!.width, name).toBeLessThanOrEqual(size.width);
      expect(box!.height, name).toBeGreaterThanOrEqual(24);
    }
    const stageBox = await page.locator(".screen-stage").boundingBox();
    expect(stageBox!.width).toBeGreaterThan(size.width * 0.8);
    expect(stageBox!.height).toBeGreaterThanOrEqual(250);
    await page.getByRole("button", { name: "Apps" }).click();
    await expect(page.getByRole("dialog", { name: "Start an app" }).getByRole("listitem")).toHaveCount(3);
    await check("apps dialog");
    await page.keyboard.press("Escape");
    await page.getByRole("button", { name: "Run a command" }).click();
    await page.getByRole("button", { name: "Run", exact: true }).click();
    await check("run a command dialog");
    await page.keyboard.press("Escape");
    await page.getByRole("button", { name: "Stop desktop" }).click();
    await check("stop dialog");
  });

  test(`the out-of-date notice and its question fit at ${size.width}px`, async ({ page, app }) => {
    test.setTimeout(90_000);
    await app.config({ desktop_outdated: true });
    await page.setViewportSize(size);
    await app.login();
    await openDesktop(page);
    await openNotices(page);
    const n = page.getByRole("group", { name: "The desktop is out of date" });
    await expect(n).toBeVisible();
    await page.waitForTimeout(150);
    expect(await clippedContent(page), "notice").toEqual([]);
    const b = (await n.getByRole("button", { name: "Restart desktop" }).boundingBox())!;
    expect(b.x + b.width).toBeLessThanOrEqual(size.width);
    expect(b.height).toBeGreaterThanOrEqual(24);
    await n.getByRole("button", { name: "Restart desktop" }).click();
    await expect(page.getByRole("dialog", { name: "Restart the desktop?" })).toBeVisible();
    expect(await clippedContent(page), "question").toEqual([]);
  });

  test(`nothing is clipped or sticks out at ${size.width}px`, async ({ page, app, request }) => {
    test.setTimeout(90_000);
    await page.setViewportSize(size);
    await app.login();
    const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
    const opId = await runningOperationId(request, token);
    const multi = await multiMachineOperationId(request, token);
    const paths = [
      {
        path: `/activity/${multi}`,
        ready: async (p: Page) => {
          await p.getByText("Saving snapshot shot-all").first().waitFor();
        },
      },
      ...PAGES.filter((p) => !p.loggedOut).map((p) => ({
        path: p.path,
        ready: p.ready,
      })),
      {
        path: `/activity/${opId}`,
        ready: async (p: Page) => {
          await p
            .getByText(/tick \d+/)
            .first()
            .waitFor();
        },
      },
      {
        path: "/environments/blog/machines/site",
        ready: async (p: Page) => {
          await p.getByText("Provisioners").first().waitFor();
        },
      },
    ];
    for (const spec of paths) {
      await page.goto(spec.path);
      await spec.ready(page);
      await page.waitForTimeout(150);
      expect(await clippedContent(page), spec.path).toEqual([]);
    }
  });
}

for (const size of SMALL) {
  test(`environment snapshot dialogs and the replace offer fit at ${size.width}px`, async ({ page, app }) => {
    await page.setViewportSize(size);
    await app.login("/environments/shop/snapshots");
    await page.getByLabel("Name", { exact: true }).fill("baseline");
    await expect(page.getByLabel(/Replace it/)).toBeVisible();
    expect(await clippedContent(page), "replace offer").toEqual([]);
    for (const [button, title] of [
      ["Restore before-migration", "Restore before-migration?"],
      ["Delete before-migration", "Delete before-migration?"],
    ]) {
      await page.getByRole("button", { name: button! }).click();
      const d = page.getByRole("dialog", { name: title });
      await expect(d).toBeVisible();
      const box = (await d.boundingBox())!;
      expect(box.x).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width).toBeLessThanOrEqual(size.width);
      expect(await d.evaluate((el) => el.scrollWidth <= el.clientWidth + 1), title).toBe(true);
      await page.keyboard.press("Escape");
    }
  });
}

test("the tab bar shows every tab on a phone, wrapping instead of hiding one", async ({ page, app }) => {
  await page.setViewportSize({ width: 360, height: 740 });
  await app.login("/environments/shop/machines/web");
  for (const name of ["Overview", "Terminal", "Screen", "Logs", "Snapshots", "Settings"]) {
    const box = await page.getByRole("tab", { name }).boundingBox();
    expect(box, name).not.toBeNull();
    expect(box!.x + box!.width, name).toBeLessThanOrEqual(360);
  }
});

test("state labels line up in one column", async ({ page, app }) => {
  await app.login("/");
  await expect(page.locator(".mrow .state").first()).toBeVisible();
  const xs = await page
    .locator(".mrow .state")
    .evaluateAll((els) => els.map((e) => Math.round(e.getBoundingClientRect().left * 2) / 2));
  expect(xs.length).toBeGreaterThan(8);
  expect(new Set(xs).size, `left edges: ${xs.join(", ")}`).toBe(1);
});

test("the busy pill is one compact control on the row, with nothing beside it", async ({ page, app }) => {
  await app.login("/");
  const row = page.locator(".mrow[data-busy]").first();
  const busy = row.locator(".busy-line");
  await expect(busy.getByRole("link", { name: "View log" })).toHaveCount(0);
  const pill = await busy.getByRole("button", { name: /actions$/ }).boundingBox();
  const line = await busy.boundingBox();
  expect(pill!.height).toBeLessThanOrEqual(30);
  expect(Math.abs(line!.height - pill!.height)).toBeLessThanOrEqual(2);
});

/** Panels on a page sit 1rem apart, whichever column they are in. */
async function panelGaps(page: Page): Promise<number[]> {
  // A heading between two panels adds its own room: the gaps are even among those with the same kind of heading (none, the tab bar, a
  // section title, a row of one with its actions, which is as tall as its button: one look and one room wherever they are), 1000 for each kind added
  // to the gap. A line of hint text between two panels (the one that ends the Network section) adds its own room too: 4000.
  return page.evaluate(() => {
    const cards = [...document.querySelectorAll("main .card")].filter(
      (c) => !c.parentElement?.closest(".card"),
    ) as HTMLElement[];
    const rects = cards.map((c) => c.getBoundingClientRect());
    const gaps: number[] = [];
    rects.forEach((b, i) => {
      let above = -Infinity;
      rects.forEach((a, j) => {
        if (i === j || a.bottom > b.top + 0.5) return;
        const overlap = Math.min(a.right, b.right) - Math.max(a.left, b.left);
        if (overlap > 20) above = Math.max(above, a.bottom);
      });
      if (above > -Infinity) {
        const between = (sel: string) =>
          [...document.querySelectorAll(sel)].some((h) => {
            const r = h.getBoundingClientRect();
            return r.top >= above - 0.5 && r.bottom <= b.top + 0.5;
          });
        const kind = between("main [role='tablist']")
          ? 1000
          : between("main .section-head")
            ? 3000
            : between("main :is(.section-title, .group-title)")
              ? 2000
              : 0;
        gaps.push(Math.round((b.top - above) * 2) / 2 + kind + (between("main p.hint") ? 4000 : 0));
      }
    });
    return gaps;
  });
}

for (const width of [1440, 390]) {
  test(`gaps between panels are even at ${width}px`, async ({ page, app }) => {
    await page.setViewportSize({ width, height: 900 });
    await app.login("/environments/shop/machines/web");
    await expect(page.getByText("Provisioners").first()).toBeVisible();
    const paths = [
      "/environments/shop/machines/web",
      "/environments/shop/machines/web/settings",
      "/environments/blog/machines/site/snapshots",
      "/environments/shop",
    ];
    for (const path of paths) {
      await page.goto(path);
      await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
      await page.waitForTimeout(500);
      const gaps = await panelGaps(page);
      expect(gaps.length, path).toBeGreaterThan(0);
      for (const kind of new Set(gaps.map((g) => Math.floor(g / 1000) * 1000))) {
        const group = gaps.filter((g) => g >= kind && g < kind + 1000).map((g) => g - kind);
        for (const g of group) expect(g, `${path}: gaps ${gaps.join(", ")}`).toBeGreaterThanOrEqual(15);
        if (group.length)
          expect(Math.max(...group) - Math.min(...group), `${path}: gaps ${gaps.join(", ")}`).toBeLessThanOrEqual(1.5);
      }
    }
  });
}

test("table buttons end at the card's inner edge and first columns start at its inset", async ({ page, app }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await app.login("/environments/shop/snapshots");
  const right = async (loc: import("@playwright/test").Locator) => {
    const b = (await loc.boundingBox())!;
    return b.x + b.width;
  };
  // In line with the charts of the machine rows above.
  const open = await right(page.getByTestId("usage-spark").first());
  expect(Math.abs((await right(page.getByRole("button", { name: "Delete baseline" }))) - open)).toBeLessThanOrEqual(1);

  const insets = async () =>
    page.evaluate(() =>
      [...document.querySelectorAll("main table.t")].map((t) => {
        const card = t.closest(".card")!.getBoundingClientRect();
        const th = t.querySelector("th")!;
        const content = th.getBoundingClientRect().left + parseFloat(getComputedStyle(th).paddingLeft);
        const last = [...t.querySelectorAll("tr:first-child > *")].at(-1)!;
        const end = last.getBoundingClientRect().right - parseFloat(getComputedStyle(last).paddingRight);
        return {
          inset: Math.round((content - card.left) * 2) / 2,
          endInset: Math.round((card.right - end) * 2) / 2,
        };
      }),
    );
  // The log starts empty in the mock, and an empty log has no table.
  await page.request.post("/__mock/changes", {
    data: {
      entries: [
        {
          environment: "shop",
          kind: "volume",
          action: "create",
          subject: "data",
        },
      ],
    },
  });
  for (const path of [
    "/environments/shop/snapshots",
    "/environments/blog/machines/site/snapshots",
    "/boxes",
    "/activity",
    "/environments/shop/machines/web",
  ]) {
    await page.goto(path);
    await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
    await expect(page.locator("main table.t").first()).toBeVisible();
    // The card's border plus the 1rem padding that card bodies use.
    const want = 1 + (await page.evaluate(() => parseFloat(getComputedStyle(document.documentElement).fontSize)));
    for (const i of await insets()) expect(i, path).toEqual({ inset: want, endInset: want });
  }
});

// Names as long as the contract allows, with nothing to break on. Everything must stay inside its container.
for (const size of [...SMALL, { width: 1280, height: 800 }]) {
  test(`long names stay inside their containers at ${size.width}px`, async ({ page, app, request }) => {
    test.setTimeout(120_000);
    await app.reset("long");
    await page.setViewportSize(size);
    await app.login();
    const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
    const opId = await runningOperationId(request, token);
    const env = `/environments/${LONG.env}`;
    const machine = `${env}/machines/${LONG.machine}`;
    const paths = [
      "/",
      `${env}/snapshots`,
      `${env}/volumes`,
      `${env}/activity`,
      machine,
      `${machine}/settings`,
      `${machine}/snapshots`,
      `${machine}/operations`,
      `${machine}/screen`,
      "/boxes",
      `/boxes/${LONG.boxId}`,
      `/environments/${LONG.launched}`,
      `/environments/${LONG.launched}/machines/${LONG.launched}`,
      "/activity",
      `/activity/${opId}`,
    ];
    const problems: string[] = [];
    const check = async (what: string) => {
      await page.waitForTimeout(150);
      for (const p of await clippedContent(page)) problems.push(`${what}: ${p}`);
    };
    // The sidebar is part of every page at desktop width; on a phone it is the drawer.
    const drawer = size.width < 1024;
    for (const path of paths) {
      await page.goto(path);
      await expect(page.getByRole("main").getByRole("heading", { level: 1 })).toBeVisible();
      await check(path);
      if (drawer) {
        await page.getByRole("button", { name: "Open navigation" }).click();
        await expect(page.locator(".drawer")).toBeVisible();
        await check(`${path} with the drawer open`);
        await page.keyboard.press("Escape");
        await expect(page.locator(".drawer")).toBeHidden();
      }
    }
    // The sidebar keeps the running count and the spinner beside a shortened name.
    const link = page.locator(drawer ? ".drawer" : "aside.sidebar").getByRole("link", { name: new RegExp(LONG.env) });
    if (drawer) {
      await page.getByRole("button", { name: "Open navigation" }).click();
      await expect(page.locator(".drawer")).toBeVisible();
    }
    await expect(link).toHaveAttribute("title", LONG.env);
    await expect(link).toContainText("1/2");
    const nav = (await link.boundingBox())!;
    const count = (await link.locator(".nav-count").boundingBox())!;
    expect(count.x + count.width).toBeLessThanOrEqual(nav.x + nav.width + 0.5);
    if (drawer) await page.keyboard.press("Escape");

    // Dialogs and toasts with the long names. A machine is busy until its operation ends, which turns saving off.
    await request.delete(`/wei/1.0/operations/${opId}`, {
      headers: { Authorization: `Bearer ${token}` },
    });
    await page.goto(`${env}/snapshots`);
    await expect(page.getByLabel("Name", { exact: true })).toBeEnabled({
      timeout: 20_000,
    });
    await page.getByRole("button", { name: `Restore ${LONG.snapshot}` }).click();
    await expect(page.getByRole("dialog", { name: `Restore ${LONG.snapshot}?` })).toBeVisible();
    await check("restore dialog");
    await page.keyboard.press("Escape");
    await page.getByRole("button", { name: `Delete ${LONG.snapshot}` }).click();
    await expect(page.getByRole("dialog", { name: `Delete ${LONG.snapshot}?` })).toBeVisible();
    await check("delete dialog");
    await page.keyboard.press("Escape");
    await page.getByLabel("Name", { exact: true }).fill(LONG.snapshot);
    await page.getByLabel(/Replace it/).check();
    await check("replace offer");
    await page.getByRole("button", { name: "Save snapshot" }).click();
    await expect(page.locator(".toast")).toBeVisible();
    await check("toast");
    // The box page, with its launched machine, and the dialogs that name them.
    await page.goto(`/boxes/${LONG.boxId}`);
    await page.getByRole("button", { name: `Terminate ${LONG.launched}` }).click();
    await expect(page.getByRole("dialog", { name: `Terminate ${LONG.launched}?` })).toBeVisible();
    await check("terminate dialog");
    await page.keyboard.press("Escape");
    await page.getByRole("button", { name: "Launch a machine" }).first().click();
    const launch = page.getByRole("dialog", { name: /Launch a machine from/ });
    await expect(launch).toBeVisible();
    await launch.getByText("More options").click();
    await launch.getByRole("button", { name: "Add a port" }).click();
    await check("launch dialog");
    await launch.getByLabel("Name", { exact: true }).fill(LONG.env);
    await launch.getByRole("button", { name: "Launch" }).click();
    await expect(launch.getByText(/already exists/)).toBeVisible();
    await check("launch dialog with an error");
    await page.keyboard.press("Escape");
    await page.goto("/boxes");
    await page.getByRole("button", { name: `Remove ${LONG.box}` }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await check("remove box dialog");
    expect(problems).toEqual([]);
  });
}
