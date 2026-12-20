// Tests of the driver's screen lookup with a stand-in for the browser: no browser needed. `node --test` in this folder.
import assert from "node:assert/strict";
import { test } from "node:test";
import { createBackend, isDetached, sessionOf, watchCanvas } from "./backend.mjs";

/** A page whose canvas is replaced under the driver: the first `detach` actions on it fail the way Playwright's do. */
function fakeChromium({ detach, log = [], watched = false }) {
  let failures = detach;
  const canvas = {
    count: async () => 1,
    isVisible: async () => true,
    scrollIntoViewIfNeeded: async () => {
      if (failures-- > 0)
        throw new Error(
          "locator.scrollIntoViewIfNeeded: Element is not attached to the DOM\nCall log:\n  - waiting for element to be stable",
        );
    },
    boundingBox: async () => ({ x: 10, y: 20, width: 640, height: 400 }),
    evaluate: async (fn) => (String(fn).includes("screen-canvas") ? watched : [1920, 1080]),
    click: async () => {},
    screenshot: async () => Buffer.from("png"),
  };
  const none = { count: async () => 0, isVisible: async () => false };
  const handlers = {};
  const keys = [];
  const page = {
    handlers,
    keys,
    keyboard: { down: async (k) => keys.push("down " + k), up: async (k) => keys.push("up " + k) },
    on(ev, fn) {
      (handlers[ev] ??= []).push(fn);
    },
    setDefaultTimeout() {},
    url: () => "http://127.0.0.1:1/",
    // a screen that is only watched is an img; one a person uses is an application
    getByRole: (role) => ((role === "img") === watched ? canvas : none),
    evaluate: async () => log,
    locator: () => ({ count: async () => 0 }),
  };
  const context = { newPage: async () => page, addInitScript: async () => {}, close: async () => {} };
  const browser = { newContext: async () => context, on() {} };
  return { launch: async () => browser, page };
}

async function pageWith(chromium) {
  const be = createBackend({ chromium });
  const st = be.open();
  const ctl = { timeoutMs: 20000, signal: new AbortController().signal };
  const { page } = await be.run(st, "open", {}, ctl);
  return { be, st, page, ctl };
}

test("a canvas the page replaces under an action is looked up again, and counted", async () => {
  const { be, st, page, ctl } = await pageWith(fakeChromium({ detach: 2 }));
  const info = await be.run(st, "screen_info", { page }, ctl);
  assert.equal(info.width, 1920);
  assert.equal(info.height, 1080);
  assert.equal(info.reattached, 2);
  assert.equal(info.replaced, 0);
  await be.close(st);
});

test("what the page did to its canvas is in the answer, and in the error when there is no screen", async () => {
  const log = [
    { t: 100, op: "added", picture: false, name: "Desktop screen" },
    { t: 900, op: "removed", picture: true, name: "Desktop screen" },
    { t: 905, op: "added", picture: true, name: "Desktop screen" },
  ];
  const a = await pageWith(fakeChromium({ detach: 0, log }));
  assert.equal((await a.be.run(a.st, "screen_info", { page: a.page }, a.ctl)).replaced, 1);
  assert.deepEqual((await a.be.run(a.st, "canvas_events", { page: a.page }, a.ctl)).events, log);
  await a.be.close(a.st);

  const b = await pageWith(fakeChromium({ detach: 1000, log }));
  await assert.rejects(
    b.be.run(b.st, "screen_info", { page: b.page, wait_ms: 300 }, b.ctl),
    /the canvas came and went: .*"op":"removed"/,
  );
  await b.be.close(b.st);
});

test("a watched picture can be seen but not acted on", async () => {
  const { be, st, page, ctl } = await pageWith(fakeChromium({ detach: 0, watched: true }));
  const info = await be.run(st, "screen_info", { page }, ctl);
  assert.equal(info.width, 1920);
  const pic = await be.run(st, "screen_picture", { page }, ctl);
  assert.equal(pic.width, 1920);
  assert.ok(pic.hash);
  await assert.rejects(
    be.run(st, "screen_mouse", { page, action: "click", x: 5, y: 5 }, ctl),
    /this picture is only watched/,
  );
  // the same for a click or a key by role and name
  await assert.rejects(
    be.run(st, "click", { page, role: "img", name: "Desktop screen, a view that takes no keys" }, ctl),
    /this picture is only watched/,
  );
  await assert.rejects(
    be.run(st, "press", { page, key: "a", role: "img", name: "Desktop screen, a view that takes no keys" }, ctl),
    /this picture is only watched/,
  );
  await be.close(st);
  // one a person uses takes the mouse (as before)
  const own = await pageWith(fakeChromium({ detach: 0 }));
  assert.ok((await own.be.run(own.st, "screen_picture", { page: own.page }, own.ctl)).hash);
  await own.be.run(own.st, "click", { page: own.page, role: "application", name: "Desktop screen" }, own.ctl);
  await own.be.close(own.st);
});

test("other errors are not taken for a replaced canvas", () => {
  assert.equal(isDetached(new Error("locator.scrollIntoViewIfNeeded: Element is not attached to the DOM")), true);
  assert.equal(isDetached(new Error("Timeout 30000ms exceeded")), false);
  assert.equal(isDetached(new Error("Target page, context or browser has been closed")), false);
});

test("the observer the pages run is a function that needs nothing but the page", () => {
  assert.equal(typeof watchCanvas, "function");
  assert.equal(watchCanvas.length, 0);
});

/** A WebSocket as Playwright reports it. */
function socket(url) {
  const h = {};
  return { url: () => url, on: (ev, fn) => (h[ev] = fn), emit: (ev, ...a) => h[ev]?.(...a) };
}

test("the page's sockets are listed by path with the screen session in them, never with the ticket", async () => {
  const chromium = fakeChromium({ detach: 0 });
  const { be, st, page, ctl } = await pageWith(chromium);
  const a = socket("ws://127.0.0.1:8443/wei/1.0/environments/e/machines/m/screens/abc123/channel?ticket=SECRETTICKET");
  const b = socket("ws://127.0.0.1:8443/wei/1.0/events?token=SECRET");
  for (const fn of chromium.page.handlers.websocket) {
    fn(a);
    fn(b);
  }
  let { sockets } = await be.run(st, "sockets", { page }, ctl);
  assert.deepEqual(
    sockets.map((x) => [x.path, x.open, x.session]),
    [
      ["/wei/1.0/environments/e/machines/m/screens/abc123/channel", true, "abc123"],
      ["/wei/1.0/events", true, ""],
    ],
  );
  assert.ok(!JSON.stringify(sockets).includes("SECRET"));
  assert.equal((await be.run(st, "screen_info", { page }, ctl)).session, "abc123");
  a.emit("close");
  ({ sockets } = await be.run(st, "sockets", { page }, ctl));
  assert.equal(sockets[0].open, false);
  assert.equal((await be.run(st, "screen_info", { page }, ctl)).session, "");
  await be.close(st);
});

test("a key is held across other actions and let go on request", async () => {
  const chromium = fakeChromium({ detach: 0 });
  const { be, st, page, ctl } = await pageWith(chromium);
  await be.run(st, "key_down", { page, key: "Shift" }, ctl);
  await be.run(st, "key_up", { page, key: "Shift" }, ctl);
  assert.deepEqual(chromium.page.keys, ["down Shift", "up Shift"]);
  await be.close(st);
});

test("the session of an address", () => {
  assert.equal(sessionOf("/wei/1.0/environments/e/machines/m/screens/a%20b/channel"), "a b");
  assert.equal(sessionOf("/wei/1.0/environments/e/machines/m/screens"), "");
});
