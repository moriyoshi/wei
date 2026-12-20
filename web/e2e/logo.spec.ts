import { test, expect } from "./fixtures";

test.beforeEach(async ({ app }) => app.reset());

// The mark (components/Logo.tsx): light, the circle has the main content's colour (--bg), on the sidebar too;
// dark, a white circle and the letter's face in the accent. The dark edge is the same in both.
async function colours(page: import("@playwright/test").Page) {
  return page.evaluate(() => {
    const fill = (s: string) => getComputedStyle(document.querySelector(`.sidebar .logo ${s}`)!).fill;
    const css = (v: string) => {
      const e = document.createElement("i");
      e.style.color = `var(${v})`;
      document.body.append(e);
      const c = getComputedStyle(e).color;
      e.remove();
      return c;
    };
    return {
      disc: fill(".logo-disc"),
      face: fill(".logo-face"),
      edge: fill(".logo-edge"),
      surface: css("--surface"),
      bg: css("--bg"),
      accent: css("--accent"),
    };
  });
}

test("the logo's circle has the main content's colour in the light theme", async ({ page, app }) => {
  await page.emulateMedia({ colorScheme: "light" });
  await app.login();
  const c = await colours(page);
  expect(c.disc).toBe(c.bg);
  expect(c.disc).not.toBe(c.surface); // the sidebar is white: the circle shows there, as chosen
  expect(c.face).toBe("rgb(255, 255, 255)");
  expect(c.edge).toBe("rgb(35, 24, 21)");
});

for (const how of ["the system preference", "the theme choice"]) {
  test(`the logo has a white circle and an accent face in the dark theme (${how})`, async ({ page, app }) => {
    if (how === "the system preference") await page.emulateMedia({ colorScheme: "dark" });
    await app.login();
    if (how === "the theme choice")
      await page.evaluate(() => document.documentElement.setAttribute("data-theme", "dark"));
    const c = await colours(page);
    expect(c.disc).toBe("rgb(255, 255, 255)");
    expect(c.face).toBe(c.accent);
    expect(c.edge).toBe("rgb(35, 24, 21)");
  });
}

test("the browser tab has the SVG and the 32 and 48 px pictures, and no 16 px one", async ({ page, request }) => {
  await page.goto("/");
  const icons = await page.evaluate(() =>
    [...document.querySelectorAll("link[rel=icon]")].map((l) =>
      `${l.getAttribute("href")} ${l.getAttribute("sizes") ?? ""}`.trim(),
    ),
  );
  expect(icons).toEqual(["/favicon.svg", "/favicon-32.png 32x32", "/favicon-48.png 48x48"]);
  for (const u of ["/favicon.svg", "/favicon-32.png", "/favicon-48.png"])
    expect((await request.get(u)).ok()).toBe(true);
});

test("the old browser keys are copied to the new ones once", async ({ page }) => {
  await page.addInitScript(() => {
    if (!localStorage.getItem("seeded")) {
      localStorage.setItem("seeded", "1");
      localStorage.setItem("incus-provision.theme", "dark");
    }
  });
  await page.goto("/");
  expect(
    await page.evaluate(() => [localStorage.getItem("wei.theme"), localStorage.getItem("incus-provision.theme")]),
  ).toEqual(["dark", null]);
  expect(await page.evaluate(() => document.documentElement.getAttribute("data-theme"))).toBe("dark");
});
