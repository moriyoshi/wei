import { expect } from "@playwright/test";
import { SERVERS } from "../playwright.screen.config";
import { testWith } from "./rig";

type Variant = keyof typeof SERVERS;
const test = testWith((v) => `http://127.0.0.1:${SERVERS[(v ?? "default") as Variant].port}`) as ReturnType<
  typeof testWith
>;

test.describe("connecting", () => {
  test("shows the guest's picture and says it is connected", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    const states = (await rig.states()).map((s) => s.state);
    expect(states[0]).toBe("connecting");
    expect(states.at(-1)).toBe("connected");
    await rig.waitPixel(900, 100, [0, 255, 0]);
    await rig.waitPixel(100, 600, [0, 0, 255]);
    await rig.waitPixel(900, 600, [255, 255, 255]);
    expect(await rig.pixel(256, 192)).toEqual([255, 255, 0]);
    const s = await rig.stats();
    expect(s).toMatchObject({ width: 1024, height: 768, unsupportedDraw: 0, decodeErrors: 0 });
  });

  test("the canvas is an application with a name, and carries the guest's size", async ({ rig, page }) => {
    await rig.open();
    await rig.connected();
    const canvas = page.getByRole("application", { name: /screen$/ });
    await expect(canvas).toHaveCount(1);
    await expect(canvas).toHaveAttribute("data-guest-width", "1024");
    await expect(canvas).toHaveAttribute("data-guest-height", "768");
  });

  test("loads the WebAssembly only when a screen is opened", async ({ rig, page }) => {
    await rig.open({ defer: "1" });
    const wasm = () => rig.requests.filter((u) => u.endsWith(".wasm")).length;
    const worker = () => rig.requests.filter((u) => /worker-.*\.js$/.test(u)).length;
    await page.waitForLoadState("load");
    await page.waitForTimeout(500);
    expect([wasm(), worker()]).toEqual([0, 0]);
    await page.locator("#open").click();
    await rig.connected();
    expect([wasm(), worker()]).toEqual([1, 1]);
  });

  test("paints a change the guest makes", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    await rig.ctl("fill?x=10&y=10&w=20&h=20&color=ff00ff");
    await rig.waitPixel(15, 15, [255, 0, 255]);
    await rig.ctl("paint?x=40&y=10&w=20&h=20&color=00ffff&lz4=1");
    await rig.waitPixel(45, 15, [0, 255, 255]);
  });
});

test.describe("connecting (password)", () => {
  test.use({ variant: "password" });
  test("the right password connects, a wrong one is refused", async ({ rig }) => {
    await rig.open({ password: "nope" });
    await expect.poll(async () => (await rig.states()).at(-1)?.state).toBe("failed");
    expect((await rig.states()).at(-1)).toMatchObject({ code: "password" });
    await rig.open({ password: "secret" });
    await rig.connected();
  });
});

test.describe("ending", () => {
  test("an orderly close gives the daemon's reason and doesn't reconnect", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    await rig.ctl("closeall?code=1000&reason=the+machine+stopped");
    await expect.poll(async () => (await rig.states()).at(-1)?.state).toBe("closed");
    expect((await rig.states()).at(-1)).toMatchObject({ reason: "the machine stopped" });
    await rig.page.waitForTimeout(1500);
    expect((await rig.states()).filter((s) => s.state === "connected")).toHaveLength(1); // no second connection
    expect((await rig.events()).filter((e) => e === "channel main linked")).toHaveLength(1);
  });

  test("the daemon's other reasons are shown as they are: going away, refused, not carried", async ({ rig }) => {
    for (const [code, reason] of [
      [1001, "the screen's machine stopped"],
      [1008, "your login ended"],
      [1003, "that is not a SPICE channel"],
    ] as const) {
      await rig.open();
      await rig.connected();
      await rig.ctl(`closeall?code=${code}&reason=${encodeURIComponent(reason)}`);
      await expect.poll(async () => (await rig.states()).at(-1)?.state).toBe("closed");
      expect((await rig.states()).at(-1)).toMatchObject({ reason });
    }
  });

  test("the server's own notice is the reason when another viewer takes over", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    await rig.ctl("notify?disconnect=1&text=Another+viewer+took+over+this+desktop.");
    await expect.poll(async () => (await rig.states()).at(-1)?.state).toBe("closed");
    expect((await rig.states()).at(-1)).toMatchObject({ reason: "Another viewer took over this desktop." });
  });

  test("a lost connection is a failure that says so", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    await rig.ctl("closeall?code=1011&reason=the+daemon+failed");
    await expect.poll(async () => (await rig.states()).at(-1)?.state).toBe("failed");
    expect((await rig.states()).at(-1)).toMatchObject({
      code: "network",
      message: expect.stringContaining("daemon failed"),
    });
  });

  test("a ticket the daemon refuses is a connection failure", async ({ rig }) => {
    await rig.open({ url: "/screens/1/channel?ticket=wrong" });
    await expect.poll(async () => (await rig.states()).at(-1)?.state).toBe("failed");
    expect((await rig.states()).at(-1)).toMatchObject({ code: "network" });
  });

  test("close() ends the session", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    await rig.page.locator("#close").click();
    expect((await rig.states()).at(-1)).toMatchObject({ state: "closed" });
  });
});

test.describe("for the page around it", () => {
  test("focus() works the moment the state is connected", async ({ rig }) => {
    await rig.open({ focusat: "1" });
    await expect.poll(async () => (await rig.states()).at(-1)?.state).toBe("connected");
    expect(await rig.page.evaluate(() => (window as any).__screen.atConnected)).toBe("CANVAS");
  });

  test("reports whether keys go to the machine", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    const focus = () => rig.page.evaluate(() => (window as any).__screen.focus as boolean[]);
    expect((await focus()).at(-1)).toBe(false);
    await rig.focus();
    await expect.poll(async () => (await focus()).at(-1)).toBe(true);
    await rig.page.locator("#plain").focus();
    await expect.poll(async () => (await focus()).at(-1)).toBe(false);
    await rig.focus();
    await expect.poll(async () => (await focus()).at(-1)).toBe(true);
    await rig.page.evaluate(() => (window as any).__screen.handle.close());
    await expect.poll(async () => (await focus()).at(-1)).toBe(false);
  });

  test("the leave keys leave the screen and don't reach the machine; without the option they do", async ({ rig }) => {
    await rig.open({ leave: "1" });
    await rig.connected();
    await rig.focus();
    const n = await rig.count();
    await rig.page.keyboard.press("Shift+Escape");
    await expect.poll(() => rig.page.evaluate(() => (window as any).__screen.leaves)).toBe(1);
    expect(await rig.page.evaluate(() => document.activeElement?.tagName)).not.toBe("CANVAS");
    const ev = (await rig.events()).slice(n);
    expect(ev.filter((e) => e === "key down 0x1")).toEqual([]); // no Escape (0x01); Shift (0x2a) goes down and its release is 0xaa
    expect(ev.some((e) => e === "key up 0xaa")).toBe(true);
    await rig.open();
    await rig.connected();
    await rig.focus();
    const m = await rig.count();
    await rig.page.keyboard.press("Escape");
    await rig.event("key down 0x1", m);
  });

  test("reports how much of the client was fetched", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    const p = await rig.page.evaluate(
      () => (window as any).__screen.progress as { loaded: number; total: number; done: boolean }[],
    );
    expect(p.length).toBeGreaterThan(1);
    expect(p.at(-1)).toMatchObject({ done: true });
    expect(p.at(-1)!.loaded).toBeGreaterThan(1_000_000);
    expect(p[0]!.done).toBe(false);
    const sizes = p.map((x) => x.loaded);
    expect(sizes).toEqual([...sizes].sort((a, b) => a - b)); // only goes up
  });
});

test.describe("keyboard", () => {
  test("typing reaches the guest as scancodes", async ({ rig, page }) => {
    await rig.open();
    await rig.connected();
    await rig.focus();
    await page.keyboard.press("a");
    await rig.event("key down 0x1e");
    await rig.event("key up 0x9e");
    const n = await rig.count();
    await page.keyboard.down("Shift");
    await page.keyboard.press("KeyB");
    await page.keyboard.up("Shift");
    await rig.event("key up 0xaa", n);
    const ev = (await rig.events()).slice(n).filter((e) => e.startsWith("key"));
    expect(ev).toEqual(["key down 0x2a", "key down 0x30", "key up 0xb0", "key up 0xaa"]);
  });

  test("a Japanese keyboard's keys are not the same as a US keyboard's", async ({ rig, page }) => {
    await rig.open();
    await rig.connected();
    await rig.focus();
    for (const [code, key, want] of [
      ["IntlYen", "¥", "0x7d"],
      ["IntlRo", "ろ", "0x73"],
      ["Convert", "Convert", "0x79"],
      ["NonConvert", "NonConvert", "0x7b"],
      ["KanaMode", "KanaMode", "0x70"],
    ]) {
      const n = await rig.count();
      await page.evaluate(
        ([code, key]) => {
          const c = document.querySelector("canvas")!;
          c.dispatchEvent(new KeyboardEvent("keydown", { code, key, bubbles: true, cancelable: true }));
          c.dispatchEvent(new KeyboardEvent("keyup", { code, key, bubbles: true, cancelable: true }));
        },
        [code, key],
      );
      await rig.event(`key down ${want}`, n);
    }
  });

  test("AltGr as Windows browsers report it: the Ctrl they make up is not sent; a Ctrl pressed on its own is", async ({
    rig,
    page,
  }) => {
    // Windows reports AltGr as ControlLeft and, in the same instant, AltRight. The events here are made up in the page (the sequence is
    // from the UI Events specification and from how other viewers treat it, not recorded in a Windows browser).
    await rig.open();
    await rig.connected();
    await rig.focus();
    const n = await rig.count();
    await page.evaluate(() => {
      const c = document.querySelector("canvas")!;
      const k = (type: string, code: string, key: string, init: KeyboardEventInit = {}) =>
        c.dispatchEvent(new KeyboardEvent(type, { code, key, bubbles: true, cancelable: true, ...init }));
      k("keydown", "ControlLeft", "Control", { ctrlKey: true });
      k("keydown", "AltRight", "AltGraph", { ctrlKey: true, altKey: true });
      k("keydown", "KeyQ", "@", { ctrlKey: true, altKey: true });
      k("keyup", "KeyQ", "@", { ctrlKey: true, altKey: true });
      k("keyup", "ControlLeft", "Control");
      k("keyup", "AltRight", "AltGraph");
    });
    await rig.event("key up 0x90", n); // Q came up
    await page.waitForTimeout(300); // longer than the viewer holds a lone Ctrl back
    const ev = (await rig.events()).slice(n).filter((e) => e.startsWith("key"));
    expect(
      ev.filter((e) => /0x1d$|0x9d$/.test(e)),
      `the made-up Ctrl reached the guest: ${ev}`,
    ).toEqual([]);
    expect(ev.some((e) => e === "key down 0x10")).toBe(true);
    // A Ctrl on its own, and Ctrl+C, still arrive, in order.
    const m = await rig.count();
    await page.keyboard.down("Control");
    await page.keyboard.press("KeyC");
    await page.keyboard.up("Control");
    await rig.event("key up 0x9d", m);
    const ctrl = (await rig.events()).slice(m).filter((e) => e.startsWith("key"));
    expect(ctrl).toEqual(["key down 0x1d", "key down 0x2e", "key up 0xae", "key up 0x9d"]);
  });

  test("keys held when the screen loses focus are released", async ({ rig, page }) => {
    await rig.open();
    await rig.connected();
    await rig.focus();
    await page.keyboard.down("Control");
    await page.keyboard.down("KeyA");
    await rig.event("key down 0x1e");
    const n = await rig.count();
    await page.locator("#plain").focus();
    await rig.event("key up 0x9e", n);
    await rig.event("key up 0x9d", n);
    expect((await rig.stats()).pressedKeys).toBe(0);
    await page.keyboard.up("KeyA");
    await page.keyboard.up("Control");
  });

  test("keys held when the window loses focus or the tab is hidden are released", async ({ rig, page }) => {
    await rig.open();
    await rig.connected();
    await rig.focus();
    await page.keyboard.down("KeyQ");
    await rig.event("key down 0x10");
    const n = await rig.count();
    await page.evaluate(() => window.dispatchEvent(new Event("blur")));
    await rig.event("key up 0x90", n);
    await page.keyboard.up("KeyQ");
  });

  test("keys typed elsewhere on the page don't reach the guest", async ({ rig, page }) => {
    await rig.open();
    await rig.connected();
    await page.locator("#plain").focus();
    const n = await rig.count();
    await page.keyboard.type("hello");
    await page.waitForTimeout(300);
    expect((await rig.events()).slice(n).filter((e) => e.startsWith("key"))).toEqual([]);
  });

  // Keys typed fast, as a script does (a 5 ms gap between a key's down and up, none between keys), with the input method on
  // and the guest's text cursor moving all the time: every key must arrive, down and up, in order.
  test("fast typing with a moving text cursor loses no key", async ({ rig, page }) => {
    await rig.open({ kind: "desktop" });
    await rig.connected();
    await expect.poll(async () => (await rig.stats()).canTextInput).toBe(true);
    await rig.focus();
    await rig.ctl("cursorrect?on=1&x=100&y=200&w=2&h=20");
    await expect(page.locator(".screen-ime")).toBeFocused();
    const text = "guest-secret-1";
    for (let round = 0; round < 6; round++) {
      const n = await rig.count();
      let moving = true;
      const mover = (async () => {
        for (let i = 0; moving; i++)
          await rig.ctl(`cursorrect?on=${i % 5 === 4 ? 0 : 1}&x=${100 + (i % 7) * 9}&y=200&w=2&h=20`);
      })();
      for (const ch of text) await page.keyboard.press(ch, { delay: 5 });
      moving = false;
      await mover;
      await rig.ctl("cursorrect?on=1&x=100&y=200&w=2&h=20");
      await rig.event("key up", n);
      await page.waitForTimeout(150);
      const keys = (await rig.events()).slice(n).filter((e) => e.startsWith("key "));
      const sent = keys.filter((e) => e.startsWith("key down")).length;
      expect(sent, `round ${round}: ${keys.join(", ")}`).toBe(text.length);
      expect(keys.filter((e) => e.startsWith("key up")).length, `round ${round}`).toBe(text.length);
      // and in order, each key up before the next down (no key is pressed while another is down)
      let down = 0;
      for (const k of keys) {
        down += k.startsWith("key down") ? 1 : -1;
        expect(down, `round ${round}: ${keys.join(", ")}`).toBeLessThanOrEqual(1);
      }
    }
  });

  // The focus falls to the body now and then (a list on the page changes, the browser drops it): the keys typed in that moment
  // belong to the screen, as long as the person has not left it.
  test("keys typed while the focus is on the body are not lost, and the screen takes the focus back", async ({
    rig,
    page,
  }) => {
    await rig.open({ kind: "desktop" });
    await rig.connected();
    await rig.holdKeyboard();
    const n = await rig.count();
    // down and up of one key, sent to the body in the very task that dropped the focus (no timer could have taken it back yet)
    await page.evaluate(() => {
      (document.activeElement as HTMLElement).blur();
      for (const type of ["keydown", "keyup"])
        document.body.dispatchEvent(
          new KeyboardEvent(type, { code: "KeyA", key: "a", bubbles: true, cancelable: true }),
        );
    });
    await rig.event("key up", n);
    expect((await rig.events()).slice(n).filter((e) => e.startsWith("key "))).toEqual(["key down 0x1e", "key up 0x9e"]);
    await expect(rig.canvas()).toBeFocused();
  });

  test("typing fast while the focus keeps falling to the body loses no key", async ({ rig, page }) => {
    await rig.open({ kind: "desktop" });
    await rig.connected();
    await rig.holdKeyboard();
    // The focus is dropped every 50 ms (a rate the screen puts up with: it gives up against a focus taken away twenty times a second).
    await page.evaluate(() => {
      (window as any).__drops = setInterval(() => (document.activeElement as HTMLElement | null)?.blur(), 50);
    });
    const text = "focus-falls-often";
    const n = await rig.count();
    for (let round = 0; round < 4; round++) for (const ch of text) await page.keyboard.press(ch, { delay: 4 });
    await page.evaluate(() => clearInterval((window as any).__drops));
    await page.waitForTimeout(200);
    const keys = (await rig.events()).slice(n).filter((e) => e.startsWith("key "));
    expect(keys.filter((e) => e.startsWith("key down")).length, keys.join(", ")).toBe(text.length * 4);
    expect(keys.filter((e) => e.startsWith("key up")).length, keys.join(", ")).toBe(text.length * 4);
  });

  test("after the person left the screen on purpose, no key goes to the machine", async ({ rig, page }) => {
    await rig.open({ kind: "desktop" });
    await rig.connected();
    await rig.holdKeyboard();
    const n = await rig.count();
    // a click elsewhere on the page, then the focus is on the body
    await page.evaluate(() => {
      document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerId: 2 }));
      (document.activeElement as HTMLElement).blur();
      for (const type of ["keydown", "keyup"])
        document.body.dispatchEvent(
          new KeyboardEvent(type, { code: "KeyB", key: "b", bubbles: true, cancelable: true }),
        );
    });
    // and another element of the page that has the focus takes its keys
    await page.evaluate(() => {
      const i = document.createElement("input");
      i.id = "other";
      document.body.append(i);
      i.focus();
    });
    await page.keyboard.type("not for the machine");
    await page.waitForTimeout(300);
    expect((await rig.events()).slice(n).filter((e) => e.startsWith("key "))).toEqual([]);
    await expect(page.locator("#other")).toHaveValue("not for the machine");
  });

  test("Ctrl+Alt+Del is sent as a chord", async ({ rig, page }) => {
    await rig.open();
    await rig.connected();
    const n = await rig.count();
    await page.locator("#cad").click();
    await rig.event("key down 0x53e0", n);
    const keys = (await rig.events()).slice(n).filter((e) => e.startsWith("key"));
    expect(keys.slice(0, 3)).toEqual(["key down 0x1d", "key down 0x38", "key down 0x53e0"]);
    expect(keys).toHaveLength(6); // and released
  });

  test("full screen locks the keyboard where the browser has it, and leaving it releases keys", async ({
    rig,
    page,
  }) => {
    await rig.open();
    await rig.connected();
    await page.evaluate(() => {
      (window as any).__locked = 0;
      const kb = (navigator as any).keyboard;
      if (kb?.lock) {
        const orig = kb.lock.bind(kb);
        kb.lock = (...a: any[]) => {
          (window as any).__locked++;
          return orig(...a);
        };
      }
    });
    await page.locator("#full").click();
    await expect.poll(() => page.evaluate(() => document.fullscreenElement?.className)).toBe("screen-view");
    const hasLock = await page.evaluate(() => !!(navigator as any).keyboard?.lock);
    if (hasLock) expect(await page.evaluate(() => (window as any).__locked)).toBe(1);
    await page.keyboard.down("KeyZ");
    await rig.event("key down 0x2c");
    const n = await rig.count();
    await page.evaluate(() => document.exitFullscreen());
    await rig.event("key up 0xac", n);
    await page.keyboard.up("KeyZ");
  });
});

test.describe("pointer", () => {
  test("absolute: positions are in guest pixels, whatever the scale", async ({ rig, page }) => {
    await rig.open({ small: "1" });
    await rig.connected();
    const box = (await rig.canvas().boundingBox())!;
    // 1024x768 scaled into 800x600
    expect(Math.round(box.width)).toBe(800);
    const n = await rig.count();
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 4);
    await rig.event("mouse pos 512,192", n);
    await page.mouse.down();
    await rig.event("mouse press 1 b=1", n);
    await page.mouse.up();
    await rig.event("mouse release 1 b=0", n);
    await page.mouse.down({ button: "right" });
    await rig.event("mouse press 3", n);
    await page.mouse.up({ button: "right" });
    await page.mouse.wheel(0, 100);
    await rig.event("mouse press 5", n);
    await page.mouse.wheel(0, -100);
    await rig.event("mouse press 4", n);
  });

  test("a button held when the screen loses focus is released", async ({ rig, page }) => {
    await rig.open();
    await rig.connected();
    const box = (await rig.canvas().boundingBox())!;
    await page.mouse.move(box.x + 50, box.y + 50);
    await page.mouse.down();
    await rig.event("mouse press 1");
    const n = await rig.count();
    await page.locator("#release").click();
    await rig.event("mouse release 1", n);
    await page.mouse.up();
  });

  test("the guest's pointer shape is the pointer over the screen", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    await expect
      .poll(() => rig.canvas().evaluate((c) => (c as HTMLElement).style.cursor))
      .toMatch(/^url\("?data:image\/png;base64,.*"?\) 2 3, default$/);
  });
});

test.describe("pointer, relative", () => {
  test.use({ variant: "relative" });
  test("the first click captures the pointer, then motion is relative and the guest's pointer is drawn", async ({
    rig,
    page,
  }) => {
    await rig.open();
    await rig.connected();
    await expect.poll(async () => (await rig.stats()).mouseMode).toBe(1);
    const box = (await rig.canvas().boundingBox())!;
    await page.mouse.move(box.x + 100, box.y + 100);
    await page.mouse.down();
    await page.mouse.up();
    await expect.poll(() => page.evaluate(() => document.pointerLockElement?.tagName)).toBe("CANVAS");
    expect((await rig.events()).some((e) => e.startsWith("mouse press"))).toBe(false); // the click that captured isn't sent
    const n = await rig.count();
    await page.mouse.move(box.x + 140, box.y + 130);
    const e = await rig.event("mouse motion", n);
    expect(e).toMatch(/mouse motion -?\d+,-?\d+ b=0/);
    await page.mouse.down();
    await rig.event("mouse press 1", n);
    await page.mouse.up();
    // the pointer is drawn by us while the browser hides its own
    await expect(page.locator(".screen-pointer")).toBeVisible();
    // leaving pointer lock releases held keys
    await page.keyboard.down("KeyW");
    await rig.event("key down 0x11");
    const m = await rig.count();
    await page.evaluate(() => document.exitPointerLock());
    await rig.event("key up 0x91", m);
    await page.keyboard.up("KeyW");
  });
});

test.describe("size", () => {
  test("fit=scale fits the picture into the box and keeps its shape", async ({ rig }) => {
    await rig.open({ small: "1" });
    await rig.connected();
    const box = (await rig.canvas().boundingBox())!;
    expect(Math.round(box.width)).toBe(800);
    expect(Math.round(box.height)).toBe(600);
  });

  test("fit=none shows it 1:1", async ({ rig }) => {
    await rig.open({ small: "1", fit: "none" });
    await rig.connected();
    const box = await rig
      .canvas()
      .evaluate((c) => ({ w: (c as HTMLElement).style.width, h: (c as HTMLElement).style.height }));
    expect(box).toEqual({ w: "1024px", h: "768px" });
  });

  test("fit=resize asks the guest for the size of the box, and again when the box changes", async ({ rig }) => {
    await rig.open({ small: "1", fit: "resize" });
    await rig.connected();
    await rig.event("agent monitors 800x600");
    await expect.poll(async () => (await rig.stats()).width).toBe(800);
    await rig.waitPixel(700, 500, [255, 255, 255]);
  });

  test("fit=resize follows the window", async ({ rig, page }) => {
    await rig.open({ fit: "resize" });
    await rig.connected();
    await rig.event("agent monitors"); // the first request: the size of the box at the start
    await expect.poll(async () => (await rig.stats()).width).toBeGreaterThan(900);
    const n = await rig.count();
    await page.setViewportSize({ width: 900, height: 650 });
    const e = await rig.event("agent monitors", n);
    const [, w, h] = /(\d+)x(\d+)/.exec(e)!;
    expect(Number(w)).toBeGreaterThan(800);
    expect(Number(w)).toBeLessThanOrEqual(900);
    expect(Number(h)).toBeLessThanOrEqual(650);
    await expect.poll(async () => (await rig.stats()).width).toBe(Number(w));
  });

  test("changing fit while connected takes effect", async ({ rig, page }) => {
    await rig.open({ small: "1" });
    await rig.connected();
    await page.evaluate(() => (window as any).__screen.setFit("none"));
    await expect.poll(() => rig.canvas().evaluate((c) => (c as HTMLElement).style.width)).toBe("1024px");
  });
});

test.describe("size, no guest agent", () => {
  test.use({ variant: "noagent" });
  test("fit=resize falls back to scale and says why", async ({ rig, page }) => {
    await rig.open({ small: "1", fit: "resize" });
    await rig.connected();
    await page.waitForTimeout(800);
    expect((await rig.events()).some((e) => e.startsWith("agent monitors"))).toBe(false);
    expect((await rig.stats()).width).toBe(1024);
    const box = (await rig.canvas().boundingBox())!;
    expect(Math.round(box.width)).toBe(800); // scaled, not 1:1
    // With no agent on the console the page says so, after the time a guest has to start one (it did nothing, silently, before).
    expect((await rig.notices()).filter((n) => /agent/.test(n))).toHaveLength(0);
    await expect
      .poll(
        async () =>
          (await rig.notices()).filter((n) =>
            n.startsWith("This machine can't change its screen size: no guest agent answers"),
          ).length,
        { timeout: 10_000 },
      )
      .toBe(1);
  });
});

test.describe("size, a helper that appears late and goes away", () => {
  test.use({ variant: "noagent" });
  test("is asked once when it appears, scaled before and after it goes", async ({ rig, page }) => {
    await rig.open({ small: "1", fit: "resize" });
    await rig.connected();
    await page.waitForTimeout(600);
    expect((await rig.events()).some((e) => e.startsWith("agent monitors"))).toBe(false);
    expect(Math.round((await rig.canvas().boundingBox())!.width)).toBe(800); // scaled while there is no helper
    const n = await rig.count();
    await rig.ctl("agent?on=1");
    await rig.event("agent monitors 800x600", n);
    await expect.poll(async () => (await rig.stats()).width).toBe(800);
    await page.waitForTimeout(800);
    expect((await rig.events()).slice(n).filter((e) => e.startsWith("agent monitors"))).toHaveLength(1); // once
    await rig.ctl("agent?on=0");
    await expect.poll(async () => (await rig.stats()).canResize).toBe(false);
    await page.waitForTimeout(800);
    expect((await rig.events()).slice(n).filter((e) => e.startsWith("agent monitors"))).toHaveLength(1); // nothing more
    expect(Math.round((await rig.canvas().boundingBox())!.width)).toBe(800); // still the box, not cut off
  });
});

test.describe("size, a guest that ignores the request", () => {
  test.use({ variant: "ignoring" });
  test("is asked once for each size of the box, keeps its own size, and the picture is scaled", async ({
    rig,
    page,
  }) => {
    await rig.open({ small: "1", fit: "resize" });
    await rig.connected();
    // Looked for from the start: on a busy machine the request has arrived before connected() returns.
    await rig.event("agent monitors 800x600");
    await page.waitForTimeout(800);
    const n = await rig.count();
    await page.waitForTimeout(1200);
    expect((await rig.stats()).width).toBe(1024); // its own
    expect((await rig.events()).slice(n).filter((e) => e.startsWith("agent monitors"))).toHaveLength(0); // no fight
    expect(Math.round((await rig.canvas().boundingBox())!.width)).toBe(800);
    // and it says that the machine did not take the size, instead of leaving the person wondering
    await expect
      .poll(
        async () => (await rig.notices()).filter((n) => /did not take 800x600 \(it is still 1024x768\)/.test(n)).length,
        { timeout: 10_000 },
      )
      .toBe(1);
  });
});

test.describe("size, a virtio-gpu machine whose agent takes the resize hint", () => {
  test.use({ variant: "virtiogpu" });
  test("is asked in the standard message and in the hint, and has the size", async ({ rig, page }) => {
    await rig.open({ small: "1", fit: "resize" });
    await rig.connected();
    await rig.event("host monitors 800x600"); // the device got the monitors config, as QEMU's does
    await rig.event("agent resizehint 800x600"); // and the agent the hint, which is what changes the screen
    await expect.poll(async () => (await rig.stats()).width).toBe(800);
    await page.waitForTimeout(4500); // longer than the time a machine has to take the size
    expect(await rig.notices()).toEqual([]);
  });
});

test.describe("size, a virtio-gpu machine whose agent has no resize hint", () => {
  test.use({ variant: "virtiogpunohint" });
  test("keeps its size and the page says so instead of doing nothing", async ({ rig }) => {
    await rig.open({ small: "1", fit: "resize" });
    await rig.connected();
    await rig.event("host monitors 800x600");
    await expect
      .poll(
        async () =>
          (await rig.notices()).filter((n) =>
            n.startsWith("This machine can't change its screen size: it did not take 800x600 (it is still 1024x768)"),
          ).length,
        { timeout: 10_000 },
      )
      .toBe(1);
    expect((await rig.stats()).width).toBe(1024);
    expect((await rig.events()).some((e) => e.startsWith("agent resizehint") || e.startsWith("agent monitors"))).toBe(
      false,
    );
  });
});

test.describe("size, a screen that is out of sight", () => {
  test("is not asked for while hidden, and once on return", async ({ rig, page }) => {
    await rig.open({ fit: "resize" });
    await rig.connected();
    await rig.event("agent monitors");
    await page.evaluate(() => (window as any).__screen.handle.setActive(false));
    const n = await rig.count();
    await page.setViewportSize({ width: 900, height: 650 });
    await page.waitForTimeout(1200);
    expect((await rig.events()).slice(n).filter((e) => e.startsWith("agent monitors"))).toHaveLength(0);
    await page.evaluate(() => (window as any).__screen.handle.setActive(true));
    await rig.event("agent monitors", n);
    await page.waitForTimeout(800);
    expect((await rig.events()).slice(n).filter((e) => e.startsWith("agent monitors"))).toHaveLength(1);
  });
});

test.describe("size, agent that can't resize", () => {
  test.use({ variant: "limited" });
  test("falls back to scale and says why", async ({ rig }) => {
    await rig.open({ small: "1", fit: "resize" });
    await rig.connected();
    await expect.poll(async () => (await rig.notices()).length).toBeGreaterThan(0);
    expect((await rig.notices())[0]).toMatch(/can't change its screen size/);
    expect((await rig.events()).some((e) => e.startsWith("agent monitors"))).toBe(false);
    expect(Math.round((await rig.canvas().boundingBox())!.width)).toBe(800);
  });
});

// The guest's agent is connected before it says what it can do. A page that says "the guest can't resize" at the moment of the
// connection says it of every guest, and a notice that is wrong stays on the screen.
test.describe("size, an agent that says what it can do a second after it connected", () => {
  test.use({ variant: "slowagent" });
  test("says nothing of resizing, and the machine is asked for the size once the capabilities are there", async ({
    rig,
    page,
  }) => {
    await rig.open({ small: "1", fit: "resize" });
    await rig.connected();
    expect((await rig.notices()).length).toBe(0); // connected, and not yet announced
    expect((await rig.events()).some((e) => e.startsWith("agent monitors"))).toBe(false);
    await rig.event("agent monitors 800x600");
    await page.waitForTimeout(4000); // longer than the grace time
    expect(await rig.notices()).toEqual([]);
    expect((await rig.stats()).width).toBe(800);
  });
});

test.describe("size, an agent that can't resize and says so a second after it connected", () => {
  test.use({ variant: "slowlimited" });
  test("says it once it has said so, and not at the moment of the connection", async ({ rig }) => {
    await rig.open({ small: "1", fit: "resize" });
    await rig.connected();
    expect(await rig.notices()).toEqual([]);
    await expect.poll(async () => (await rig.notices()).length, { timeout: 8000 }).toBe(1);
    expect((await rig.notices())[0]).toBe("The guest can't change its screen size here: the screen is scaled instead.");
    expect((await rig.events()).some((e) => e.startsWith("agent monitors"))).toBe(false);
  });
});

test.describe("clipboard", () => {
  test("is off unless the page turns it on", async ({ rig, page }) => {
    await rig.open();
    await rig.connected();
    await page.evaluate(() => navigator.clipboard.writeText("browser secret"));
    await rig.focus();
    await page.keyboard.down("Control");
    await page.keyboard.press("KeyV");
    await page.keyboard.up("Control");
    await page.waitForTimeout(400);
    expect((await rig.events()).filter((e) => e.startsWith("agent clipboard"))).toEqual([]);
    await rig.ctl("guestcopy", "guest text");
    await page.waitForTimeout(400);
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe("browser secret");
    expect((await rig.events()).some((e) => e.startsWith("agent clipboard request"))).toBe(false);
  });

  test("copies the browser's text to the guest before a paste, and the guest's text back", async ({ rig, page }) => {
    await rig.open({ clipboard: "1" });
    await rig.connected();
    await expect.poll(async () => (await rig.stats()).canClipboard).toBe(true);
    await page.evaluate(() => navigator.clipboard.writeText("from the browser ✓"));
    const n = await rig.count();
    await rig.focus(); // focusing the screen offers the text already
    await rig.event("agent clipboard grab [1]", n);
    await page.evaluate(() => navigator.clipboard.writeText("typed in another window"));
    const k = await rig.count();
    await page.keyboard.down("Control");
    await page.keyboard.press("KeyV");
    await page.keyboard.up("Control");
    await rig.event("key down 0x2f", k);
    const ev = (await rig.events()).slice(k);
    // the text changed since focus: the new text is offered before the key that pastes
    expect(ev.findIndex((e) => e.startsWith("agent clipboard grab"))).toBeGreaterThanOrEqual(0);
    expect(ev.findIndex((e) => e.startsWith("agent clipboard grab"))).toBeLessThan(
      ev.findIndex((e) => e === "key down 0x2f"),
    );
    const m = await rig.count();
    await rig.ctl("guestcopy", "guest text"); // the guest copies: its text lands on the browser's clipboard
    await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe("guest text");
    expect((await rig.events()).slice(m).some((e) => e.startsWith("agent clipboard request 1"))).toBe(true);
  });

  test("turning it on later announces it, turning it off stops it", async ({ rig, page }) => {
    await rig.open();
    await rig.connected();
    await page.evaluate(() => (window as any).__screen.setClipboard(true));
    await expect
      .poll(async () => (await rig.events()).filter((e) => e.startsWith("agent caps")).length)
      .toBeGreaterThan(1);
    const n = await rig.count();
    await page.evaluate(() => (window as any).__screen.setClipboard(false));
    await rig.event("agent clipboard release", n);
    await rig.ctl("guestcopy", "ignored");
    await page.waitForTimeout(300);
    expect((await rig.events()).slice(n).some((e) => e.startsWith("agent clipboard request"))).toBe(false);
  });
});

test.describe("clipboard, agent without it", () => {
  test.use({ variant: "limited" });
  test("says so", async ({ rig }) => {
    await rig.open({ clipboard: "1" });
    await rig.connected();
    await expect.poll(async () => (await rig.notices()).some((n) => /clipboard/.test(n))).toBe(true);
  });
});

test.describe("input methods", () => {
  test("a desktop's text cursor takes the keyboard and composition reaches the guest", async ({ rig, page }) => {
    await rig.open({ kind: "desktop" });
    await rig.connected();
    await expect.poll(async () => (await rig.stats()).canTextInput).toBe(true);
    await rig.focus();
    await rig.ctl("cursorrect?on=1&x=100&y=200&w=2&h=20");
    const ime = page.locator(".screen-ime");
    await expect(ime).toBeVisible();
    await expect(ime).toBeFocused();
    const box = (await ime.boundingBox())!;
    const cb = (await rig.canvas().boundingBox())!;
    const scale = cb.width / 1024;
    expect(Math.abs(box.x - (cb.x + 100 * scale))).toBeLessThan(2);
    expect(Math.abs(box.y - (cb.y + 200 * scale))).toBeLessThan(2);
    // a real input method session through the browser's own events
    const cdp = await page.context().newCDPSession(page);
    const n = await rig.count();
    await cdp.send("Input.imeSetComposition", { text: "にほん", selectionStart: 3, selectionEnd: 3 });
    await rig.event('agent preedit 9,9 "にほん"', n);
    await cdp.send("Input.insertText", { text: "日本" });
    await rig.event('agent commit "日本"', n);
    // keys that belong to the input method are not sent as scancodes
    expect((await rig.events()).slice(n).filter((e) => e.startsWith("key"))).toEqual([]);
    // an ordinary key still is
    await page.keyboard.press("a");
    await rig.event("key down 0x1e", n);
    // no text field in the guest any more: the keyboard goes back to the screen
    await rig.ctl("cursorrect?on=0");
    await expect(ime).toBeHidden();
    await expect(rig.canvas()).toBeFocused();
  });

  test("a burst of composition and commits reaches the guest whole, in order, without pauses", async ({
    rig,
    page,
  }) => {
    await rig.open({ kind: "desktop" });
    await rig.connected();
    await expect.poll(async () => (await rig.stats()).canTextInput).toBe(true);
    await rig.focus();
    await rig.ctl("cursorrect?on=1&x=100&y=200&w=2&h=20");
    await expect(page.locator(".screen-ime")).toBeFocused();
    const cdp = await page.context().newCDPSession(page);
    const n = await rig.count();
    for (let i = 0; i < 5; i++) {
      await cdp.send("Input.imeSetComposition", { text: "にほん", selectionStart: 3, selectionEnd: 3 });
      await cdp.send("Input.insertText", { text: "日本" });
      await cdp.send("Input.imeSetComposition", { text: "ご", selectionStart: 1, selectionEnd: 1 });
      await cdp.send("Input.insertText", { text: "語" });
    }
    await page.keyboard.press("Enter");
    await rig.event("key down 0x1c", n);
    const got = (await rig.events()).slice(n).filter((e) => e.startsWith("agent commit") || e.startsWith("key down"));
    expect(got).toEqual(
      [...Array(5)]
        .flatMap(() => ['agent commit "日本" err=false', 'agent commit "語" err=false'])
        .concat(["key down 0x1c"]),
    );
  });

  test.describe("on a slow agent channel", () => {
    test.use({ variant: "slowtext" });
    test("an Enter right after a commit reaches the guest after the text, not before", async ({ rig, page }) => {
      await rig.open({ kind: "desktop" });
      await rig.connected();
      await expect.poll(async () => (await rig.stats()).canTextInput).toBe(true);
      await rig.focus();
      await rig.ctl("cursorrect?on=1&x=100&y=200&w=2&h=20");
      await expect(page.locator(".screen-ime")).toBeFocused();
      const cdp = await page.context().newCDPSession(page);
      const n = await rig.count();
      await cdp.send("Input.imeSetComposition", { text: "にほん", selectionStart: 3, selectionEnd: 3 });
      await cdp.send("Input.insertText", { text: "日本" });
      await page.keyboard.press("Enter");
      await rig.event("key down 0x1c", n);
      const got = (await rig.events()).slice(n).filter((e) => e.startsWith("agent commit") || e.startsWith("key down"));
      expect(got).toEqual(['agent commit "日本" err=false', "key down 0x1c"]);
    });
  });

  test.describe("on a server that sends pictures this viewer can't decode", () => {
    test.use({ variant: "quic" });
    test("the page says so, once, instead of leaving a black area without a word", async ({ rig }) => {
      await rig.open({ kind: "desktop" });
      await rig.connected();
      await expect.poll(async () => (await rig.stats()).decodeErrors).toBeGreaterThan(0);
      await expect.poll(async () => (await rig.notices()).length).toBe(1);
      expect((await rig.notices())[0]).toMatch(/can't be decoded.*quic/);
      await rig.ctl("paint?x=0&y=0&w=10&h=10&color=ff0000"); // another undecodable picture: no second notice
      await rig.page.waitForTimeout(300);
      expect((await rig.notices()).length).toBe(1);
    });
  });

  test.describe("on a server whose inputs channel links long after the display", () => {
    test.use({ variant: "slowinputs" });
    test("keys and the mouse typed in the meantime are not taken, and no release is sent for them", async ({
      rig,
      page,
    }) => {
      await rig.open({ kind: "desktop" });
      // The picture is up (the display channel comes first) but the inputs channel is not yet linked.
      await expect.poll(async () => (await rig.stats()).width).toBeGreaterThan(0);
      expect((await rig.states()).at(-1)?.state).toBe("connecting");
      await rig.focus();
      const n = await rig.count();
      await page.keyboard.press("a", { delay: 5 });
      await page.keyboard.down("b"); // held down across the moment the screen connects
      await rig.canvas().click({ position: { x: 20, y: 20 } });
      expect((await rig.states()).at(-1)?.state).toBe("connecting");
      await rig.connected();
      await page.keyboard.up("b"); // its press was not sent: neither is this
      await page.waitForTimeout(200);
      expect((await rig.events()).slice(n).filter((e) => /^(key|mouse)/.test(e))).toEqual([]);
      expect((await rig.stats()).droppedInput).toBeGreaterThanOrEqual(3);
      expect((await rig.stats()).inputErrors).toBe(0);
      expect(await rig.notices()).toEqual([]);
      // and the moment it is connected, it is taken
      const m = await rig.count();
      await page.keyboard.press("c", { delay: 5 });
      await rig.event("key up", m);
      expect((await rig.events()).slice(m).filter((e) => e.startsWith("key "))).toHaveLength(2);
    });
  });

  test.describe("input that can't be sent", () => {
    test("is counted and told once, without a word of what it was", async ({ rig, page }) => {
      const logs: string[] = [];
      page.on("console", (m) => logs.push(m.text()));
      await rig.open({ kind: "desktop" });
      await rig.connected();
      await rig.focus();
      await rig.ctl("closeinputs"); // the keyboard and mouse channel is gone; the picture is not
      for (let i = 0; i < 12; i++) await page.keyboard.press("q", { delay: 2 });
      await expect.poll(async () => (await rig.stats()).inputErrors).toBeGreaterThan(0);
      await expect.poll(async () => (await rig.notices()).length).toBe(1);
      expect((await rig.notices())[0]).toMatch(/could not be sent/);
      await page.keyboard.press("q");
      await page.waitForTimeout(200);
      expect((await rig.notices()).length).toBe(1);
      const said = logs.filter((l) => l.includes("input not sent"));
      expect(said.length).toBeGreaterThan(0);
      expect(said.length).toBeLessThan(6);
      for (const l of said) expect(l, "a key's code in the log").not.toMatch(/Key[A-Z]|\bq\b/);
    });
  });

  test("a console never takes the keyboard for an input method", async ({ rig }) => {
    await rig.open({ kind: "console" });
    await rig.connected();
    await rig.focus();
    await rig.ctl("cursorrect?on=1&x=100&y=200&w=2&h=20");
    await rig.page.waitForTimeout(300);
    await expect(rig.page.locator(".screen-ime")).toBeHidden();
    await expect(rig.canvas()).toBeFocused();
  });
});

test.describe("drawing", () => {
  test("what can't be drawn is reported, once, by name", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    const body = Buffer.alloc(4 + 16 + 1).toString("latin1"); // a draw base: surface, box, no clip
    await rig.page.request.post(`${rig.base}/ctl/display?type=310`, { data: Buffer.from(body, "latin1") });
    await rig.page.request.post(`${rig.base}/ctl/display?type=310`, { data: Buffer.from(body, "latin1") });
    await expect.poll(async () => (await rig.notices()).length).toBe(1);
    expect((await rig.notices())[0]).toContain("(stroke)");
    expect((await rig.stats()).unsupportedDraw).toBeGreaterThanOrEqual(1);
  });
});

test.describe("screenshots", () => {
  test("give a PNG of the screen", async ({ rig }) => {
    await rig.open();
    await rig.connected();
    const head = await rig.page.evaluate(async () => {
      const b: Blob = await (window as any).__screen.handle.screenshot();
      return [b.type, Array.from(new Uint8Array(await b.slice(0, 8).arrayBuffer()))];
    });
    expect(head).toEqual(["image/png", [137, 80, 78, 71, 13, 10, 26, 10]]);
  });
});
