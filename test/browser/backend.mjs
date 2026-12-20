// The Playwright half of the driver: what each command does to a real Chromium.
//
// One Chromium for the driver's life, one browser context per `open`, and every context belongs to the connection that
// opened it: when the connection ends, however it ends, its contexts are closed. Elements are found the way a person
// finds them, by role and accessible name; there is no way to run JavaScript from a scenario, and no CSS selector.

import crypto from "node:crypto";
import { redact } from "./protocol.mjs";

const POLL_MS = 50;

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/** The address without its query or fragment: those carry tokens and tickets. */
export function pathOf(url) {
  try {
    const u = new URL(url);
    return u.protocol === "about:" ? url : u.pathname;
  } catch {
    return redact(String(url)).split(/[?#]/)[0];
  }
}

// --- Keys ---------------------------------------------------------------------------------------------------------

const PLAIN = {
  "-": "Minus",
  "=": "Equal",
  "[": "BracketLeft",
  "]": "BracketRight",
  "\\": "Backslash",
  ";": "Semicolon",
  "'": "Quote",
  ",": "Comma",
  ".": "Period",
  "/": "Slash",
  "`": "Backquote",
  " ": "Space",
  "\n": "Enter",
  "\t": "Tab",
};
const SHIFTED = {
  "!": "Digit1",
  "@": "Digit2",
  "#": "Digit3",
  $: "Digit4",
  "%": "Digit5",
  "^": "Digit6",
  "&": "Digit7",
  "*": "Digit8",
  "(": "Digit9",
  ")": "Digit0",
  _: "Minus",
  "+": "Equal",
  "{": "BracketLeft",
  "}": "BracketRight",
  "|": "Backslash",
  ":": "Semicolon",
  '"': "Quote",
  "<": "Comma",
  ">": "Period",
  "?": "Slash",
  "~": "Backquote",
};

/** The physical key (and whether Shift is held) that types a character on a US keyboard, or null. */
export function keyFor(ch) {
  if (/^[a-z]$/.test(ch)) return { code: "Key" + ch.toUpperCase(), shift: false };
  if (/^[A-Z]$/.test(ch)) return { code: "Key" + ch, shift: true };
  if (/^[0-9]$/.test(ch)) return { code: "Digit" + ch, shift: false };
  if (PLAIN[ch]) return { code: PLAIN[ch], shift: false };
  if (SHIFTED[ch]) return { code: SHIFTED[ch], shift: true };
  return null;
}

// --- The backend ----------------------------------------------------------------------------------------------------

/**
 * Runs in every page of the driver: records when the screen's canvas is added to the page and when it is taken out of
 * it (window.__canvasLog), with whether it had a picture then. The viewer must not replace its canvas once it shows a
 * picture (a person would see a flash and lose the first clicks); the harness reads this to tell a page that does
 * from a driver that held on to an element.
 */
export function watchCanvas() {
  const w = window;
  if (w.__canvasLog) return;
  w.__canvasLog = [];
  const t0 = performance.now();
  const sel = 'canvas[role="application"], canvas.screen-canvas[role="img"]';
  const canvases = (n) => (n instanceof Element ? (n.matches(sel) ? [n] : [...n.querySelectorAll(sel)]) : []);
  const who = (n) =>
    n instanceof Element
      ? n.tagName.toLowerCase() +
        (n.className && typeof n.className === "string"
          ? "." + n.className.trim().split(/\s+/).slice(0, 2).join(".")
          : "")
      : "#" + n.nodeName;
  const note = (op, c, n, parent) =>
    w.__canvasLog.push({
      t: Math.round(performance.now() - t0),
      op,
      picture: Number(c.dataset.guestWidth) > 1,
      name: c.getAttribute("aria-label") || "",
      node: who(n),
      parent: who(parent),
    });
  new MutationObserver((muts) => {
    for (const m of muts) {
      for (const n of m.removedNodes) for (const c of canvases(n)) note("removed", c, n, m.target);
      for (const n of m.addedNodes) for (const c of canvases(n)) note("added", c, n, m.target);
    }
  }).observe(document, { childList: true, subtree: true });
}

/** The screen session an address belongs to: the id in /.../screens/<id>/channel, or "". */
export function sessionOf(path) {
  const m = /\/screens\/([^/]+)\/channel(\/|$)/.exec(String(path));
  return m ? decodeURIComponent(m[1]) : "";
}

/** An error Playwright gives when the element it was working on left the page: look it up again. */
export function isDetached(e) {
  return /not attached to the DOM|element is not attached|Element was detached|detached from the DOM/i.test(
    String(e?.message ?? e),
  );
}

export function createBackend({ chromium, launchOptions = {}, log = () => {} }) {
  let browser = null;
  let launching = null;
  let crashed = "";

  async function getBrowser() {
    if (crashed) throw new Error(crashed);
    if (browser) return browser;
    launching ??= chromium.launch({ headless: true, args: ["--no-sandbox"], ...launchOptions }).then((b) => {
      browser = b;
      b.on("disconnected", () => {
        crashed = "the browser crashed or was closed; this driver cannot go on (start a new one)";
        browser = null;
        log(crashed);
      });
      return b;
    });
    return launching;
  }

  let nextPage = 0;

  const backend = {
    open: () => ({ pages: new Map(), pending: [], closed: false }),

    problems(st) {
      const out = st.pending;
      st.pending = [];
      return out;
    },

    async close(st) {
      st.closed = true;
      for (const p of st.pages.values()) await p.context.close().catch(() => {});
      st.pages.clear();
    },

    async run(st, cmd, a, ctl) {
      const fn = commands[cmd];
      if (!fn) throw new Error(`unknown command ${cmd}`);
      if (crashed) throw new Error(crashed);
      return fn(st, a, ctl);
    },
  };

  // --- Pages -------------------------------------------------------------------------------------------------

  function pageOf(st, a) {
    const p = st.pages.get(a.page);
    if (!p) throw new Error(`there is no page ${JSON.stringify(a.page)} (it was closed, or never opened)`);
    if (p.crashed) throw new Error("the page crashed");
    return p;
  }

  function note(st, p, kind, text, extra = {}) {
    if (st.closed) return;
    p.pending ??= [];
    st.pending.push({ page: p.id, kind, text: redact(String(text)).slice(0, 400), ...extra });
  }

  function watch(st, p) {
    const { page } = p;
    page.on("pageerror", (err) => note(st, p, "script", err?.message ?? err));
    page.on("console", (m) => {
      const text = m.text();
      p.console.push(`${m.type()}: ${redact(text).slice(0, 300)}`);
      if (p.console.length > 200) p.console.shift();
      if (m.type() !== "error") return;
      if (text.startsWith("Failed to load resource")) return; // the response handler reports it, with its address
      if (/Content Security Policy|Refused to (load|connect|execute|apply|frame|create a worker)/i.test(text))
        note(st, p, "csp", text);
      else note(st, p, "console", text);
    });
    page.on("requestfailed", (r) => {
      const why = r.failure()?.errorText ?? "failed";
      if (/ERR_ABORTED/.test(why)) return; // a navigation or a closed page cancelled it
      note(st, p, "request", `${r.method()} ${pathOf(r.url())}: ${why}`, { method: r.method(), path: pathOf(r.url()) });
    });
    page.on("response", (r) => {
      if (r.status() >= 400)
        note(st, p, "http", `${r.status()} ${r.request().method()} ${pathOf(r.url())}`, {
          status: r.status(),
          method: r.request().method(),
          path: pathOf(r.url()),
        });
    });
    page.on("websocket", (ws) => {
      // What the page opened, for a scenario that wants to know whether it kept a connection or made a new one. Only the
      // path is kept (the query has the ticket).
      const rec = { path: pathOf(ws.url()), open: true, order: (p.sockets ??= []).length };
      p.sockets.push(rec);
      ws.on("close", () => (rec.open = false));
      ws.on("socketerror", (e) => note(st, p, "websocket", `${pathOf(ws.url())}: ${e}`, { path: pathOf(ws.url()) }));
    });
    page.on("crash", () => {
      p.crashed = true;
      note(st, p, "crash", "the page crashed");
    });
  }

  // --- Finding elements --------------------------------------------------------------------------------------

  function locate(root, a) {
    if (!a.role) throw new Error("an element is found by its role and accessible name: role is missing");
    const opts = { exact: a.exact !== false };
    if (a.name !== undefined && a.name !== "") opts.name = a.name;
    return root.getByRole(a.role, opts);
  }

  const describe = (a) =>
    `${a.role}${a.name ? ` named ${JSON.stringify(a.name)}` : ""}${a.exact === false ? " (substring)" : ""}`;

  async function listMatches(loc, n) {
    const out = [];
    for (let i = 0; i < Math.min(n, 10); i++) {
      const snap = await loc
        .nth(i)
        .ariaSnapshot({ timeout: 2000 })
        .catch(() => "(not readable)");
      out.push(snap.replace(/\s+/g, " ").slice(0, 160));
    }
    return out;
  }

  /** What else of that role is on the page, to say what the name might have been. */
  async function sameRole(page, role) {
    const names = await page
      .getByRole(role)
      .evaluateAll((els) =>
        els
          .slice(0, 25)
          .map((e) => (e.getAttribute("aria-label") || e.textContent || "").replace(/\s+/g, " ").trim().slice(0, 60)),
      )
      .catch(() => []);
    return names.length
      ? `${role}s on the page: ${names.map((n) => JSON.stringify(n)).join(", ")}`
      : `there is no ${role} on the page at all`;
  }

  /** How long to wait for an element: what the scenario asked for, or what is left of the command's time. */
  const waitMs = (a, ctl) => a.wait_ms ?? Math.max(1000, ctl.timeoutMs - 1000);

  /** The watched picture of an AI client's screen is seen, not acted on: a click, key or fill on it is refused in words. */
  async function notWatched(loc) {
    const watched = await loc
      .evaluate(
        (e) => e.tagName === "CANVAS" && e.classList.contains("screen-canvas") && e.getAttribute("role") === "img",
      )
      .catch(() => false);
    if (watched)
      throw new Error(
        "this picture is only watched: the page shows an AI client's screen and takes no keys or mouse in it (take it over first); page_screen_picture and the other readers work on it",
      );
    return loc;
  }
  /** An element to act on: found as `one` does, and not a watched picture. */
  const acting = async (p, a, ctl) => notWatched(await one(p, a, ctl));

  /** Waits for exactly one element, or says what there is instead. */
  async function one(p, a, ctl, { visible = true } = {}) {
    let root = p.page;
    if (a.within) root = await one(p, { ...a.within, wait_ms: a.wait_ms }, ctl, { visible: false });
    const loc = locate(root, a);
    const deadline = Date.now() + waitMs(a, ctl);
    let n = 0;
    for (;;) {
      n = await loc.count();
      if (n === 1 && (!visible || (await loc.isVisible()))) return loc;
      if (n > 1) {
        // Ambiguous at once, unless the others are all hidden.
        let shown = 0;
        for (let i = 0; i < n; i++) if (await loc.nth(i).isVisible()) shown++;
        if (shown > 1 || !visible) break;
        if (shown === 1) {
          for (let i = 0; i < n; i++) if (await loc.nth(i).isVisible()) return loc.nth(i);
        }
      }
      if (Date.now() > deadline || ctl.signal.aborted) break;
      await sleep(POLL_MS);
    }
    if (n > 1)
      throw new Error(
        `${n} elements match ${describe(a)}; say which with a more exact name or within=:\n  ` +
          (await listMatches(loc, n)).join("\n  "),
      );
    if (n === 1) throw new Error(`the ${describe(a)} is there but not visible`);
    throw new Error(`no ${describe(a)} appeared (${await sameRole(p.page, a.role)})`);
  }

  // --- The viewer ---------------------------------------------------------------------------------------------

  const hashOf = (buf) => crypto.createHash("sha1").update(buf).digest("hex").slice(0, 16);

  /**
   * The canvas that shows the guest's screen, where it is in the page, and the guest's size, which the viewer keeps in
   * data-guest-width and data-guest-height. A screen that a person uses is role application, named Desktop screen or
   * Console screen; a screen that is only watched (an AI client's) is role img, named "Desktop screen, a view that takes no
   * keys": it can be seen (picture, hash, colours) but not acted on. `input`: the caller is about to click or move in it.
   */
  async function screenGeometry(p, a, ctl, input = false) {
    const own = p.page.getByRole("application", { name: /^(Desktop|Console) screen$/ });
    const watched = p.page.getByRole("img", { name: /^(Desktop|Console) screen, a view that takes no keys$/ });
    const deadline = Date.now() + waitMs(a, ctl);
    for (;;) {
      try {
        const loc = (await own.count()) === 0 && (await watched.count()) === 1 ? watched : own;
        if (input && loc === watched)
          throw new Error(
            "this picture is only watched: the page shows an AI client's screen and takes no keys or mouse in it (take it over first)",
          );
        if ((await loc.count()) === 1 && (await loc.isVisible())) {
          await loc.scrollIntoViewIfNeeded();
          const box = await loc.boundingBox();
          const [w, h] = await loc.evaluate((c) => [Number(c.dataset.guestWidth), Number(c.dataset.guestHeight)]);
          if (box && box.width > 1 && box.height > 1 && w > 1 && h > 1)
            return { loc, box, w, h, watched: loc === watched };
        }
      } catch (e) {
        // The page re-rendered between the check and the action (the locator looks the element up again each time):
        // that is a reason to look again, not a failure. What the page did is in canvasEvents.
        if (!isDetached(e)) throw e;
        p.reattached++;
      }
      if (Date.now() > deadline || ctl.signal.aborted) {
        const ev = await canvasEvents(p);
        throw new Error(
          'the page shows no screen with a picture (a canvas of role application named Desktop screen or Console screen, or role img named "Desktop screen, a view that takes no keys" for a watched one, with its guest size): open one first' +
            (ev.length ? `; the canvas came and went: ${JSON.stringify(ev)}` : ""),
        );
      }
      await sleep(POLL_MS);
    }
  }

  /** What watchCanvas saw in the page since it loaded. */
  async function canvasEvents(p) {
    try {
      return await p.page.evaluate(() => window.__canvasLog ?? []);
    } catch {
      return [];
    }
  }

  // --- Commands ----------------------------------------------------------------------------------------------

  const commands = {
    async open(st, a, ctl) {
      const b = await getBrowser();
      const size = a.size ?? [1280, 900];
      const context = await b.newContext({
        viewport: { width: size[0], height: size[1] },
        locale: a.locale || "en-US",
        permissions: ["clipboard-read", "clipboard-write"],
        serviceWorkers: "block",
        acceptDownloads: true,
      });
      const id = `p${++nextPage}`;
      const p = { id, context, page: null, console: [], pending: [], crashed: false, trace: !!a.trace, reattached: 0 };
      st.pages.set(id, p);
      try {
        await context.addInitScript(watchCanvas);
        if (a.trace) await context.tracing.start({ screenshots: true, snapshots: true, sources: false });
        p.page = await context.newPage();
        p.page.setDefaultTimeout(Math.max(1000, ctl.timeoutMs - 2000));
        watch(st, p);
        if (a.url) {
          const u = new URL(a.url);
          if (!/^https?:$/.test(u.protocol) || !/^(127\.0\.0\.1|localhost|\[::1\])$/.test(u.hostname))
            throw new Error("the browser only opens addresses on its own loopback");
          p.origin = u.origin;
          await p.page.goto(a.url, { waitUntil: "domcontentloaded" });
          if (a.login) {
            await p.page.getByRole("main").getByRole("heading", { level: 1 }).waitFor({ state: "visible" });
            if (/login=/.test(p.page.url()))
              throw new Error("the login link was still in the address after the page loaded");
          }
        }
      } catch (e) {
        await context.close().catch(() => {});
        st.pages.delete(id);
        throw e;
      }
      // What the login link set off is not trouble to report, and the page is ready: begin from here.
      st.pending = st.pending.filter((x) => x.page !== id);
      return { page: id, path: pathOf(p.page.url()) };
    },

    async goto(st, a) {
      const p = pageOf(st, a);
      if (typeof a.path !== "string" || !a.path.startsWith("/") || a.path.startsWith("//"))
        throw new Error("page_goto takes a path on the web UI, such as /environments");
      await p.page.goto(p.origin + a.path, { waitUntil: "domcontentloaded" });
      return { path: pathOf(p.page.url()) };
    },
    async reload(st, a) {
      const p = pageOf(st, a);
      await p.page.reload({ waitUntil: "domcontentloaded" });
      return { path: pathOf(p.page.url()) };
    },
    async url(st, a) {
      return { path: pathOf(pageOf(st, a).page.url()) };
    },
    async resize(st, a) {
      await pageOf(st, a).page.setViewportSize({ width: a.width, height: a.height });
      return {};
    },
    async close(st, a) {
      const p = pageOf(st, a);
      st.pages.delete(p.id);
      await p.context.close();
      return {};
    },

    async click(st, a, ctl) {
      const p = pageOf(st, a);
      const loc = await acting(p, a, ctl);
      await loc.click({ timeout: waitMs(a, ctl) });
      return {};
    },
    async fill(st, a, ctl) {
      const p = pageOf(st, a);
      const loc = await acting(p, a, ctl);
      await loc.fill(String(a.text ?? ""), { timeout: waitMs(a, ctl) });
      return {};
    },
    async select(st, a, ctl) {
      const p = pageOf(st, a);
      const loc = await acting(p, a, ctl);
      await loc.selectOption({ label: String(a.option) }, { timeout: waitMs(a, ctl) });
      return {};
    },
    async check(st, a, ctl) {
      const p = pageOf(st, a);
      const loc = await acting(p, a, ctl);
      await loc.setChecked(a.checked !== false, { timeout: waitMs(a, ctl) });
      return {};
    },
    /** The WebSockets the page opened since it loaded, oldest first: {path, open, session}, where session is the id in /screens/<id>/channel. */
    async sockets(st, a) {
      const p = pageOf(st, a);
      return { sockets: (p.sockets ?? []).map((r) => ({ path: r.path, open: r.open, session: sessionOf(r.path) })) };
    },

    async key_down(st, a) {
      await pageOf(st, a).page.keyboard.down(String(a.key));
      return {};
    },
    async key_up(st, a) {
      await pageOf(st, a).page.keyboard.up(String(a.key));
      return {};
    },

    async press(st, a, ctl) {
      const p = pageOf(st, a);
      if (a.role) await (await acting(p, a, ctl)).press(String(a.key), { timeout: waitMs(a, ctl) });
      else await p.page.keyboard.press(String(a.key));
      return {};
    },

    async expect(st, a, ctl) {
      const p = pageOf(st, a);
      const state = a.state || "visible";
      const deadline = Date.now() + waitMs(a, ctl);
      let seen = "";
      let root = p.page;
      if (a.within) root = await one(p, { ...a.within, wait_ms: a.wait_ms }, ctl, { visible: false });
      const base = a.role ? locate(root, a) : null;
      for (;;) {
        // Several elements of that role and name (several alerts): the ones whose text has the text asked for.
        let loc = base;
        let noneHasText = 0;
        if (base && a.text && (await base.count()) > 1) {
          const narrowed = base.filter({ hasText: a.text });
          if ((await narrowed.count()) >= 1) loc = narrowed;
          else noneHasText = await base.count();
        }
        let n = 0;
        let ok = false;
        try {
          if (noneHasText) {
            // not there yet (or never): say so, rather than that the name is ambiguous
            n = noneHasText;
            ok = a.state === "gone" || a.state === "hidden";
            seen = `${n} matches, and none has the text ${JSON.stringify(a.text)}`;
          } else if (!loc) {
            const text = await root.locator("body").innerText();
            const has = text.includes(a.text ?? "");
            ok = state === "gone" || state === "hidden" ? !has : has;
            seen = `the page's text ${has ? "has" : "does not have"} it`;
          } else {
            n = await loc.count();
            const want = a.count ?? -1;
            const first = n > 0 ? loc.first() : null;
            const states = [];
            for (let i = 0; i < Math.min(n, 5); i++) states.push((await loc.nth(i).isVisible()) ? "visible" : "hidden");
            seen = `${n} match${n === 1 ? "" : "es"}${n ? " (" + states.join(", ") + ")" : ""}`;
            if (want >= 0 && n !== want) ok = false;
            else if (state === "gone") ok = n === 0;
            else if (state === "hidden") ok = n === 0 || states.every((s) => s === "hidden");
            else if (n === 0) ok = false;
            else if (want < 0 && n > 1 && !a.any)
              throw Object.assign(
                new Error(
                  `${n} elements match ${describe(a)}; say which with a more exact name or within=:\n  ` +
                    (await listMatches(loc, n)).join("\n  "),
                ),
                { fatal: true },
              );
            else {
              const el = first;
              switch (state) {
                case "visible":
                  ok = await el.isVisible();
                  break;
                case "present":
                  ok = true;
                  break;
                case "enabled":
                  ok = (await el.isVisible()) && (await el.isEnabled());
                  break;
                case "disabled":
                  ok = await el.isDisabled();
                  break;
                case "checked":
                  ok = await el.isChecked();
                  break;
                case "unchecked":
                  ok = !(await el.isChecked());
                  break;
                case "editable":
                  ok = await el.isEditable();
                  break;
                case "focused":
                  ok = await el.evaluate((e) => e === document.activeElement);
                  break;
                default:
                  throw Object.assign(new Error(`unknown state ${JSON.stringify(state)}`), { fatal: true });
              }
              if (ok && a.text !== undefined && a.text !== "") {
                const text = (await el.innerText().catch(() => "")) || (await el.inputValue().catch(() => "")) || "";
                ok = text.includes(a.text);
                seen += ok ? "" : `; its text is ${JSON.stringify(text.slice(0, 200))}`;
              }
            }
          }
        } catch (e) {
          if (e.fatal) throw e;
          seen = `could not look: ${String(e.message).split("\n")[0]}`;
        }
        if (ok) return { matches: n };
        if (Date.now() > deadline || ctl.signal.aborted) {
          const what = loc
            ? `${describe(a)} to be ${state}${a.text ? ` with text ${JSON.stringify(a.text)}` : ""}${a.count >= 0 ? ` (count ${a.count})` : ""}`
            : `the page to ${state === "gone" || state === "hidden" ? "not show" : "show"} the text ${JSON.stringify(a.text)}`;
          throw new Error(
            `waited for ${what}; last seen: ${seen}${loc ? "; " + (await sameRole(p.page, a.role)) : ""}`,
          );
        }
        await sleep(POLL_MS);
      }
    },

    async text(st, a, ctl) {
      const p = pageOf(st, a);
      if (!a.role) return { text: await p.page.locator("body").innerText() };
      const loc = await one(p, a, ctl);
      return { text: (await loc.innerText().catch(() => "")) || (await loc.inputValue().catch(() => "")) };
    },
    async count(st, a) {
      const p = pageOf(st, a);
      let root = p.page;
      if (a.within)
        root = await one(
          p,
          { ...a.within, wait_ms: a.wait_ms },
          { signal: new AbortController().signal, timeoutMs: 5000 },
          { visible: false },
        );
      return { count: await locate(root, a).count() };
    },

    async type(st, a) {
      const p = pageOf(st, a);
      const text = String(a.text ?? "");
      for (const ch of text) {
        const k = keyFor(ch);
        if (!k)
          throw new Error(
            `page_type sends keys of a US keyboard and has none for ${JSON.stringify(ch)} (U+${ch.codePointAt(0).toString(16).toUpperCase().padStart(4, "0")}); text from an input method goes through page_compose`,
          );
      }
      for (const ch of text) {
        const k = keyFor(ch);
        await p.page.keyboard.press(k.shift ? `Shift+${k.code}` : k.code, { delay: a.delay_ms ?? 5 });
      }
      return {};
    },
    async compose(st, a, ctl) {
      const p = pageOf(st, a);
      // A person starts an input method into something that takes text: wait until the page has such a thing
      // focused (the viewer focuses its input method only while the guest has a text cursor).
      const deadline = Date.now() + waitMs(a, ctl);
      for (;;) {
        const ok = await p.page.evaluate(() => {
          const e = document.activeElement;
          return !!e && (e.tagName === "TEXTAREA" || e.tagName === "INPUT" || e.isContentEditable);
        });
        if (ok) break;
        if (Date.now() > deadline || ctl.signal.aborted)
          throw new Error(
            "nothing that takes text has the focus (for a guest's text field: the guest has no text cursor yet, so the viewer has not given its input method the focus)",
          );
        await sleep(POLL_MS);
      }
      const cdp = await p.context.newCDPSession(p.page);
      try {
        if (Array.isArray(a.burst)) {
          // committed texts one right after the other, with nothing awaited between them
          // (each is composed, then committed, as an input method does; nothing is awaited between the calls)
          const sent = [];
          for (const t of a.burst.map(String)) {
            sent.push(
              cdp.send("Input.imeSetComposition", { text: t, selectionStart: t.length, selectionEnd: t.length }),
            );
            sent.push(cdp.send("Input.insertText", { text: t }));
          }
          await Promise.all(sent);
          return {};
        }
        for (const step of a.steps ?? []) {
          await cdp.send("Input.imeSetComposition", {
            text: step,
            selectionStart: step.length,
            selectionEnd: step.length,
          });
        }
        if (a.commit !== undefined && a.commit !== "") await cdp.send("Input.insertText", { text: a.commit });
        else if ((a.steps ?? []).length)
          await cdp.send("Input.imeSetComposition", { text: "", selectionStart: 0, selectionEnd: 0 });
      } finally {
        await cdp.detach().catch(() => {});
      }
      return {};
    },

    async clipboard_get(st, a) {
      const p = pageOf(st, a);
      await p.page.bringToFront();
      return { text: await p.page.evaluate(() => navigator.clipboard.readText()) };
    },
    async clipboard_set(st, a) {
      const p = pageOf(st, a);
      await p.page.bringToFront();
      await p.page.evaluate((t) => navigator.clipboard.writeText(t), String(a.text ?? ""));
      return {};
    },

    async picture(st, a) {
      const p = pageOf(st, a);
      const png = await p.page.screenshot({ type: "png" });
      return { png: png.toString("base64") };
    },

    /** What helps to see why a scenario failed. The trace holds tokens, so it is asked for only where that is allowed. */
    async evidence(st, a) {
      const p = pageOf(st, a);
      const out = { path: pathOf(p.page.url()), console: p.console.slice() };
      try {
        out.png = (await p.page.screenshot({ type: "png", timeout: 5000 })).toString("base64");
      } catch (e) {
        out.png_error = redact(e.message).split("\n")[0];
      }
      try {
        out.aria = redact(await p.page.locator("body").ariaSnapshot({ timeout: 5000 }));
      } catch (e) {
        out.aria_error = redact(e.message).split("\n")[0];
      }
      if (p.trace && a.trace) {
        try {
          // A long scenario's trace is tens of MB: it stays in a file and is read in pieces (evidence_trace).
          const f = `/tmp/trace-${p.id}-${Date.now()}.zip`;
          await p.context.tracing.stop({ path: f });
          p.trace = false;
          const fs = await import("node:fs/promises");
          out.trace_size = (await fs.stat(f)).size;
          p.traceFile = f;
        } catch (e) {
          out.trace_error = redact(e.message).split("\n")[0];
        }
      }
      return out;
    },

    /** A piece of the trace that evidence left in a file; done=true removes the file. */
    async evidence_trace(st, a) {
      const p = pageOf(st, a);
      const fs = await import("node:fs/promises");
      if (!p.traceFile) throw new Error("this page has no trace");
      if (a.done) {
        await fs.rm(p.traceFile, { force: true });
        p.traceFile = null;
        return {};
      }
      const len = Math.min(Number(a.length) || 8 << 20, 8 << 20);
      const fh = await fs.open(p.traceFile, "r");
      try {
        const buf = Buffer.alloc(len);
        const { bytesRead } = await fh.read(buf, 0, len, Number(a.offset) || 0);
        return { data: buf.subarray(0, bytesRead).toString("base64") };
      } finally {
        await fh.close();
      }
    },

    // --- The viewer in the page: a canvas that shows the guest's screen, in the guest's pixels ----------------------

    async screen_info(st, a, ctl) {
      const p = pageOf(st, a);
      const g = await screenGeometry(p, a, ctl);
      const ime = p.page.locator("textarea.screen-ime");
      let cursor = null;
      if ((await ime.count()) === 1 && (await ime.evaluate((e) => e === document.activeElement))) {
        const b = await ime.boundingBox();
        if (b)
          cursor = {
            x: ((b.x - g.box.x) * g.w) / g.box.width,
            y: ((b.y - g.box.y) * g.h) / g.box.height,
            w: (b.width * g.w) / g.box.width,
            h: (b.height * g.h) / g.box.height,
          };
      }
      const ev = await canvasEvents(p);
      // A canvas that is taken out of the page after it had a picture is what a person sees as a flash.
      // The viewer's connection: the newest session the page has a channel open to.
      const open = (p.sockets ?? []).filter((r) => r.open && sessionOf(r.path));
      const session = open.length ? sessionOf(open[open.length - 1].path) : "";
      return {
        width: g.w,
        height: g.h,
        box: g.box,
        cursor,
        session,
        replaced: ev.filter((e) => e.op === "removed" && e.picture).length,
        reattached: p.reattached,
      };
    },

    async canvas_events(st, a) {
      return { events: await canvasEvents(pageOf(st, a)) };
    },

    async screen_picture(st, a, ctl) {
      const p = pageOf(st, a);
      const g = await screenGeometry(p, a, ctl);
      const png = await g.loc.screenshot({ type: "png", timeout: waitMs(a, ctl) });
      return { png: png.toString("base64"), hash: hashOf(png), width: g.w, height: g.h, box: g.box };
    },

    async screen_mouse(st, a, ctl) {
      const p = pageOf(st, a);
      const g = await screenGeometry(p, a, ctl, true);
      const at = (x, y) => [g.box.x + ((x + 0.5) * g.box.width) / g.w, g.box.y + ((y + 0.5) * g.box.height) / g.h];
      for (const [x, y] of [[a.x, a.y], ...(a.x2 !== undefined ? [[a.x2, a.y2]] : [])]) {
        if (!(x >= 0 && y >= 0 && x < g.w && y < g.h))
          throw new Error(`the point (${x}, ${y}) is outside the screen, which is ${g.w}x${g.h} pixels`);
      }
      const m = p.page.mouse;
      const button = a.button || "left";
      const [px, py] = at(a.x, a.y);
      await m.move(px, py);
      switch (a.action) {
        case "move":
          break;
        case "click":
          await m.click(px, py, { button, clickCount: a.clicks || 1, delay: 30 });
          break;
        case "drag": {
          const [qx, qy] = at(a.x2, a.y2);
          await m.down({ button });
          const n = Math.max(1, a.steps || 10);
          for (let i = 1; i <= n; i++) await m.move(px + ((qx - px) * i) / n, py + ((qy - py) * i) / n);
          await m.up({ button });
          break;
        }
        default:
          throw new Error(`unknown mouse action ${a.action}`);
      }
      return {};
    },

    /** Waits until the picture changes from `since`, or has held still for still_ms. */
    async screen_wait(st, a, ctl) {
      const p = pageOf(st, a);
      const deadline = Date.now() + waitMs(a, ctl);
      let last = a.since || "";
      let changed = Date.now();
      let n = 0;
      for (;;) {
        const g = await screenGeometry(p, a, ctl);
        const png = await g.loc.screenshot({ type: "png", timeout: 10_000 });
        const h = hashOf(png);
        n++;
        if (a.mode === "change") {
          if (h !== last) return { hash: h };
        } else {
          if (h !== last) {
            last = h;
            changed = Date.now();
          } else if (Date.now() - changed >= a.still_ms) return { hash: h };
        }
        if (Date.now() > deadline || ctl.signal.aborted) {
          throw new Error(
            a.mode === "change"
              ? `the picture did not change in ${Math.round(waitMs(a, ctl) / 1000)} s (${n} looks)`
              : `the picture did not hold still for ${a.still_ms} ms within ${Math.round(waitMs(a, ctl) / 1000)} s: something on the screen keeps changing (${n} looks)`,
          );
        }
        await sleep(POLL_MS);
      }
    },

    /** Nothing to do: the reply carries what the pages have done on their own since the last one. */
    async drain() {
      return {};
    },

    async version() {
      const b = await getBrowser();
      return { browser: b.version() };
    },
  };

  backend.helpers = { pageOf, one, note };
  backend.commands = commands;
  return backend;
}
