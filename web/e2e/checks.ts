import AxeBuilder from "@axe-core/playwright";
import { expect } from "./fixtures";
import type { Page } from "@playwright/test";

const TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"];

export async function scan(page: Page, what: string) {
  const r = await new AxeBuilder({ page }).withTags(TAGS).analyze();
  const summary = r.violations.map(
    (v) =>
      `${what}: ${v.id} (${v.impact}) ${v.help}\n  ` +
      v.nodes
        .slice(0, 4)
        .map((n) => n.target.join(" ") + " :: " + (n.failureSummary ?? "").split("\n").slice(1, 3).join(" "))
        .join("\n  "),
  );
  expect(summary, "axe violations").toEqual([]);
}

/**
 * Content that a container cuts off, or that sticks out of the window, is a
 * layout bug even when the page itself doesn't scroll sideways. Each hit
 * says which element and by how much.
 */
export async function clippedContent(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = [];
    const vw = document.documentElement.clientWidth;
    const name = (e: Element) =>
      `${e.tagName.toLowerCase()}${e.className && typeof e.className === "string" ? "." + e.className.trim().split(/\s+/).join(".") : ""} "${(e.textContent ?? "").trim().slice(0, 30)}"`;
    // The brand in the sidebar and the drawer bleeds past the panel's top and left edges by design (--brand-bleed in styles.css).
    const skip = (e: Element) =>
      !!e.closest(".xterm, .sr-only, .skip-link, [hidden], [data-clip-ok], .sidebar-head > .brand, .drawer > .brand");
    // The page body, the sidebar or the open drawer, open dialogs and toasts.
    const roots = [
      ...document.querySelectorAll(
        "main, aside.sidebar, .drawer, [role='dialog'], .toast-region, .egress-tray, .req-tray",
      ),
    ];
    for (const el of [document.documentElement, ...roots, ...roots.flatMap((r) => [...r.querySelectorAll("*")])]) {
      if (skip(el)) continue;
      const cs = getComputedStyle(el);
      if (cs.display === "none" || cs.visibility === "hidden") continue;
      const r = el.getBoundingClientRect();
      if (r.width === 0 && r.height === 0) continue;
      if (r.right > vw + 1 || r.left < -1)
        out.push(`${name(el)} leaves the window (${Math.round(r.left)}..${Math.round(r.right)} of ${vw})`);
      const clips = (v: string) => v !== "visible";
      // A field scrolls its own text; that is what a field does.
      const field = el.matches("input, textarea, select");
      if (
        el !== document.documentElement &&
        !field &&
        clips(cs.overflowX) &&
        cs.textOverflow !== "ellipsis" &&
        el.scrollWidth > el.clientWidth + 1
      ) {
        out.push(`${name(el)} scrolls or hides ${el.scrollWidth - el.clientWidth}px sideways`);
      }
      // A child cut off by an ancestor that clips.
      for (let a = el.parentElement; a && a !== document.body; a = a.parentElement) {
        const ac = getComputedStyle(a);
        if (!clips(ac.overflowX) || ac.textOverflow === "ellipsis") continue;
        if (skip(a)) break;
        const ar = a.getBoundingClientRect();
        if (r.right > ar.right + 1 || r.left < ar.left - 1) out.push(`${name(el)} is cut off by ${name(a)}`);
        break;
      }
    }
    return [...new Set(out)];
  });
}

/**
 * Opens the notices of a screen. The button in the status line says how many there are; they lie over the picture only while the
 * person has them open, so a test that wants to read or press something in them opens them first (as many times as it needs: a
 * notice that goes away closes them).
 */
export async function openNotices(page: Page) {
  const b = page.getByRole("button", { name: /^\d+ notices?$/ });
  await expect(b).toBeVisible();
  if ((await b.getAttribute("aria-expanded")) !== "true") await b.click();
  await expect(page.getByRole("region", { name: "Notices about this screen" })).toBeVisible();
}

export async function closeNotices(page: Page) {
  const b = page.getByRole("button", { name: /^\d+ notices?$/ });
  if ((await b.count()) > 0 && (await b.getAttribute("aria-expanded")) === "true") await b.click();
  await expect(page.getByRole("region", { name: "Notices about this screen" })).toBeHidden();
}
