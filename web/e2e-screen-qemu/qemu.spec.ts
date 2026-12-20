// The screen client against a real QEMU, behind the same channel URL as the daemon's. test/screen/qemu.sh
// starts the guest (QEMU_FLAVOUR=text or x) and mounts its output at /qemu-out; the serial port is how a
// test sees what the guest received.
import { readFileSync, existsSync, mkdirSync, writeFileSync } from "node:fs";
import { expect } from "@playwright/test";
import { testWith, typeUS, type Rig } from "../e2e-screen/rig";
import { PORT } from "../playwright.qemu.config";

const flavour = process.env.QEMU_FLAVOUR ?? "text";
const serial = "/qemu-out/serial.log";
const layout = process.env.QEMU_KEYMAP ?? "us";
const test = testWith(() => `http://127.0.0.1:${PORT}`);

/** What the guest said on its serial port, and the browser's console, as the test sees them. */
class Guest {
  logs: string[] = [];
  constructor(readonly rig: Rig) {
    rig.page.on("console", (m) => {
      if (m.type() === "debug" && m.text().startsWith("[screen]")) this.logs.push(m.text());
    });
  }
  lines(): string[] {
    return existsSync(serial) ? readFileSync(serial, "utf8").replace(/\r/g, "").split("\n") : [];
  }
  async wait(prefix: string, from = 0, timeout = 20_000): Promise<string> {
    let found = "";
    await expect
      .poll(
        () =>
          (found =
            this.lines()
              .slice(from)
              .find((l) => l.includes(prefix)) ?? ""),
        { message: `guest says "${prefix}"`, timeout },
      )
      .not.toBe("");
    return found;
  }
  /** Where the next thing the guest says will be: the lines so far, not counting the one being written. */
  mark() {
    return Math.max(0, this.lines().length - 1);
  }
  async open(params: Record<string, string> = {}) {
    const q = new URLSearchParams({
      url: "/screens/1/channel?ticket=T1",
      kind: flavour === "x" ? "desktop" : "console",
      ...params,
    });
    await this.rig.page.goto(`http://127.0.0.1:${PORT}/#${q}`);
    await this.rig.page.reload();
    await this.rig.connected();
  }
  /** Types text on a US keyboard, key by key (see typeUS). */
  async type(text: string) {
    await this.rig.focus();
    await typeUS(this.rig.page, text);
  }
  async press(key: string) {
    await this.rig.focus();
    await this.rig.page.keyboard.press(key);
  }
}

/** How many pixels of the screen are not black. */
function lit(rig: Rig): Promise<number> {
  return rig.page.evaluate(async () => {
    const bmp = await createImageBitmap(await (window as any).__screen.handle.screenshot());
    const c = new OffscreenCanvas(bmp.width, bmp.height);
    const g = c.getContext("2d")!;
    g.drawImage(bmp, 0, 0);
    const d = g.getImageData(0, 0, bmp.width, bmp.height).data;
    let n = 0;
    for (let i = 0; i < d.length; i += 4) if (d[i]! + d[i + 1]! + d[i + 2]! > 60) n++;
    return n;
  });
}

const sync = test.extend<{ g: Guest }>({
  g: async ({ rig }, use) => use(new Guest(rig)),
});

test.describe.configure({ mode: "serial" });

sync.afterEach(async ({ rig }, info) => {
  if (info.status === info.expectedStatus) return;
  // what the guest showed when it failed
  try {
    const b64 = await rig.page.evaluate(async () => {
      const blob: Blob = await (window as any).__screen.handle.screenshot();
      const bytes = new Uint8Array(await blob.arrayBuffer());
      let s = "";
      for (let i = 0; i < bytes.length; i += 8192) s += String.fromCharCode(...bytes.subarray(i, i + 8192));
      return btoa(s);
    });
    mkdirSync("test-results-screen-qemu", { recursive: true });
    writeFileSync(
      `test-results-screen-qemu/${info.title.replace(/\W+/g, "-").slice(0, 40)}.png`,
      Buffer.from(b64, "base64"),
    );
  } catch (e) {
    console.log("no screenshot:", String(e));
  }
});

if (flavour === "text") {
  sync.describe("a text console", () => {
    sync("shows the console, and what is typed reaches the shell", async ({ g, rig }) => {
      await g.wait("GUEST-UP mode=text", 0, 150_000);
      await g.wait("SHELL-UP", 0, 150_000);
      await g.open();
      const st = await rig.stats();
      console.log(`size ${st.width}x${st.height}`);
      expect(st.width).toBeGreaterThanOrEqual(640);
      // something is drawn: a text console is not one colour
      await expect.poll(() => lit(rig)).toBeGreaterThan(500);
      const n = g.mark();
      await g.type("echo T$((6*7))-ok > /dev/ttyS0");
      await g.press("Enter");
      await g.wait("T42-ok", n);
    });

    sync("shows the keys a Japanese keyboard has as the guest's scancodes see them", async ({ g, rig }) => {
      // the console's keymap is US: the JIS yen key (IntlYen) is scancode 0x7d, which the US map ignores, and
      // the key beside the right shift (IntlRo, 0x73) likewise; neither must wedge the console.
      await g.open();
      const n = g.mark();
      await rig.focus();
      // Playwright has no names for these keys: send the events a Japanese keyboard's keys make
      await rig.page.evaluate(() => {
        for (const code of ["IntlYen", "IntlRo", "Convert", "NonConvert", "KanaMode"]) {
          for (const type of ["keydown", "keyup"])
            document.activeElement!.dispatchEvent(new KeyboardEvent(type, { code, bubbles: true, cancelable: true }));
        }
      });
      await g.type("echo J$((1+1))-ok > /dev/ttyS0");
      await g.press("Enter");
      await g.wait("J2-ok", n);
    });

    sync("reports which draw operations QEMU sent", async ({ g, rig }) => {
      await g.open();
      await g.type("ls -l / > /dev/null");
      const st = await rig.stats();
      const ops = Object.entries(st).filter(
        ([k]) => k.startsWith("msg:2/") || k.startsWith("img:") || k === "unsupportedDraw",
      );
      console.log("draw operations:", JSON.stringify(Object.fromEntries(ops)));
      expect(st.unsupportedDraw).toBe(0);
      expect(st.decodeErrors).toBe(0);
    });

    sync(
      "Ctrl+Alt+Del reaches the guest: systemd reboots it, QEMU exits, the session ends cleanly",
      async ({ g, rig }) => {
        await g.open();
        await rig.page.evaluate(() => (window as any).__screen.handle.ctrlAltDel());
        await expect.poll(async () => (await rig.states()).at(-1)?.state, { timeout: 90_000 }).toBe("closed");
      },
    );
  });
}

if (flavour === "x") {
  sync.describe("a desktop with spice-vdagent", () => {
    sync("shows the desktop; typing and a pointer work", async ({ g, rig }) => {
      await g.wait("GUEST-UP mode=x", 0, 150_000);
      await g.wait(`X-READY layout=${layout}`, 0, 150_000);
      await g.open({ clipboard: "1" });
      await expect
        .poll(async () => (await rig.stats()).agent, { message: "the guest agent connects", timeout: 60_000 })
        .toBe(true);
      const caps = g.logs.find((l) => l.includes("agent caps"));
      console.log(caps ?? "no agent caps logged");
      const st = await rig.stats();
      console.log("agent resize/clipboard/textInput:", st.canResize, st.canClipboard, st.canTextInput);
      // the desktop colour and the terminal's black are both on the screen
      await expect.poll(async () => (await rig.pixel(1000, 600)).join(",")).toBe("32,48,64");
      await expect.poll(async () => (await rig.pixel(300, 300)).join(",")).toBe("0,0,0");
      await rig.page.mouse.move(100, 100); // X has no window manager: the keyboard goes to the window under the pointer
      const n = g.mark();
      await g.type("hello world 42");
      await g.press("Enter");
      await g.wait("LINE:hello world 42", n);
    });

    sync("keys are the keyboard's keys: the guest's layout decides what they type", async ({ g, rig }) => {
      await g.open();
      await rig.page.mouse.move(100, 100);
      const n = g.mark();
      await rig.focus();
      // Shift+2, the key left of P, the key right of L and the key right of 0 and minus (physical keys, whatever the browser's layout)
      for (const k of ["Shift+Digit2", "BracketLeft", "Quote", "Equal", "Shift+Digit7"])
        await rig.page.keyboard.press(k, { delay: 20 });
      await rig.page.keyboard.press("Enter");
      const want = layout === "jp" ? `"@:^'` : `@['=&`;
      await g.wait(`LINE:${want}`, n);
    });

    sync("the guest's pointer follows the browser's, in absolute mode", async ({ g, rig }) => {
      await g.open();
      expect((await rig.stats()).mouseMode).toBe(2);
      // click into the terminal and type: the click must have landed where the pointer was
      await rig.page.mouse.click(100, 100);
      const n = g.mark();
      await g.type("after click");
      await g.press("Enter");
      await g.wait("LINE:after click", n);
    });

    // Not a test: QEMU_DIAG="cmd one%%cmd two" types each command into the guest's terminal (as `run cmd`) and
    // prints what the guest answered on its serial port. For finding out what a guest does.
    sync("diagnosis: run commands in the guest", async ({ g, rig }) => {
      test.skip(!process.env.QEMU_DIAG, "set QEMU_DIAG to use it");
      await g.open({ fit: "resize" });
      await rig.page.mouse.move(100, 100);
      await expect.poll(async () => (await rig.stats()).agent, { timeout: 60_000 }).toBe(true);
      await rig.page.waitForTimeout(8000);
      for (const cmd of process.env.QEMU_DIAG!.split("%%")) {
        await g.type(`run ${cmd}`);
        await g.press("Enter");
        await rig.page.waitForTimeout(4000);
      }
      console.log(
        g
          .lines()
          .filter((l) => l.startsWith("OUT:") || l.startsWith("LINE:"))
          .join("\n"),
      );
    });

    sync("the guest follows the browser's window size through the agent", async ({ g, rig }) => {
      await g.open({ fit: "resize" });
      await expect.poll(async () => (await rig.stats()).canResize, { timeout: 60_000 }).toBe(true);
      await rig.page.setViewportSize({ width: 800, height: 600 });
      await expect.poll(async () => (await rig.stats()).width, { timeout: 60_000 }).toBeLessThanOrEqual(800);
      const a = await rig.stats();
      console.log(`after resize: ${a.width}x${a.height}`);
      await rig.page.setViewportSize({ width: 1100, height: 760 });
      await expect.poll(async () => (await rig.stats()).width, { timeout: 60_000 }).toBeGreaterThan(900);
      const b = await rig.stats();
      console.log(`after resize: ${b.width}x${b.height}`);
    });

    sync("the clipboard goes both ways, once it is turned on", async ({ g, rig }) => {
      await g.open({ clipboard: "1" });
      await expect.poll(async () => (await rig.stats()).canClipboard, { timeout: 60_000 }).toBe(true);
      // browser to guest
      const n = g.mark();
      await rig.page.evaluate(() => navigator.clipboard.writeText("from the browser ✓"));
      await rig.focus();
      await rig.page.evaluate(() => (window as any).dispatchEvent(new Event("focus")));
      await g.wait("CLIP:from the browser ✓", n);
      // guest to browser
      await g.type("clip from the guest");
      await g.press("Enter");
      await expect
        .poll(() => rig.page.evaluate(() => navigator.clipboard.readText()), { timeout: 30_000 })
        .toBe("from the guest");
    });

    sync("reports which draw operations QEMU sent", async ({ g, rig }) => {
      await g.open();
      await g.type("some text to draw");
      const st = await rig.stats();
      const ops = Object.entries(st).filter(
        ([k]) => k.startsWith("msg:2/") || k.startsWith("img:") || k === "unsupportedDraw",
      );
      console.log("draw operations:", JSON.stringify(Object.fromEntries(ops)));
      expect(st.unsupportedDraw).toBe(0);
      expect(st.decodeErrors).toBe(0);
    });
  });
}
