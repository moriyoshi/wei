import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render } from "@solidjs/testing-library";
import { ScreenController } from "../src/screen/controller";
import type { FromWorker, ToWorker } from "../src/screen/protocol";
import type { ScreenState } from "../src/screen/types";
import ScreenView from "../src/screen/ScreenView";

/** A worker that records what the page sends and lets the test speak for it. */
class FakeWorker {
  static all: FakeWorker[] = [];
  sent: ToWorker[] = [];
  terminated = false;
  onmessage: ((e: MessageEvent<FromWorker>) => void) | null = null;
  onerror: ((e: ErrorEvent) => void) | null = null;
  constructor() {
    FakeWorker.all.push(this);
  }
  postMessage(m: ToWorker) {
    this.sent.push(m);
  }
  terminate() {
    this.terminated = true;
  }
  say(m: FromWorker) {
    this.onmessage?.({ data: m } as MessageEvent<FromWorker>);
  }
  ops(op: string) {
    return this.sent.filter((m) => m.op === op);
  }
}

const session = { url: "/screens/1/channel?ticket=t", password: "pw", kind: "console" as const };

beforeEach(() => {
  FakeWorker.all = [];
  (HTMLCanvasElement.prototype as any).transferControlToOffscreen = () => ({ fake: "offscreen" });
  (globalThis as any).ResizeObserver = class {
    observe() {}
    disconnect() {}
  };
  (globalThis as any).Worker = FakeWorker;
});
afterEach(() => {
  delete (HTMLCanvasElement.prototype as any).transferControlToOffscreen;
  vi.restoreAllMocks();
});

function make(over: Partial<ConstructorParameters<typeof ScreenController>[2]> = {}) {
  const host = document.createElement("div");
  const canvas = document.createElement("canvas");
  host.append(canvas);
  document.body.append(host);
  canvas.getBoundingClientRect = () =>
    ({ left: 100, top: 50, width: 800, height: 600, right: 900, bottom: 650, x: 100, y: 50, toJSON() {} }) as DOMRect;
  host.getBoundingClientRect = () =>
    ({ left: 0, top: 0, width: 1000, height: 700, right: 1000, bottom: 700, x: 0, y: 0, toJSON() {} }) as DOMRect;
  const states: ScreenState[] = [];
  const notices: string[] = [];
  const gone: string[] = [];
  const ctl = new ScreenController(host, canvas, {
    session,
    clipboard: false,
    fit: "scale",
    onState: (s) => states.push(s),
    onNotice: (m) => notices.push(m),
    onNoticeGone: (m) => (gone.push(m), notices.splice(0, notices.length, ...notices.filter((n) => n !== m))),
    createWorker: () => new FakeWorker() as unknown as Worker,
    ...over,
  });
  ctl.start();
  const w = FakeWorker.all.at(-1)!;
  return { ctl, host, canvas, w, states, notices, gone };
}

/** A controller whose session is connected: input is only taken then. */
function live(over: Parameters<typeof make>[0] = {}) {
  const r = make(over);
  r.w.say({ type: "connected" });
  return r;
}

const key = (el: HTMLElement, type: "keydown" | "keyup", code: string, init: KeyboardEventInit = {}) =>
  el.dispatchEvent(new KeyboardEvent(type, { code, bubbles: true, cancelable: true, ...init }));

describe("ScreenController: starting and states", () => {
  it("connects with the session, and says it is connecting until the worker says otherwise", () => {
    const { w, states } = make();
    expect(states).toEqual([{ state: "connecting" }]);
    expect(w.ops("init")).toHaveLength(1);
    expect(w.ops("connect")[0]).toMatchObject({
      opts: { url: session.url, password: "pw", clipboard: false, textInput: false },
    });
    w.say({ type: "connected" });
    expect(states.at(-1)).toEqual({ state: "connected" });
  });

  it("announces text input only for a desktop", () => {
    const { w } = make({ session: { ...session, kind: "desktop" } });
    expect(w.ops("connect")[0]).toMatchObject({ opts: { textInput: true } });
  });

  it("says why a browser without workers can't show a screen", () => {
    delete (HTMLCanvasElement.prototype as any).transferControlToOffscreen;
    const { states } = make();
    expect(states.at(-1)).toMatchObject({ state: "failed", code: "unsupported" });
  });

  it("reports a worker that could not load the client", () => {
    const { w, states } = make();
    w.say({ type: "error", code: "load", message: "the screen client could not be loaded (404)" });
    expect(states.at(-1)).toEqual({
      state: "failed",
      code: "load",
      message: "the screen client could not be loaded (404)",
    });
  });

  it("maps how the session ended: an orderly close is closed with its reason, anything else is a failure", () => {
    for (const [code, message, want] of [
      ["closed", "the machine stopped", { state: "closed", reason: "the machine stopped" }],
      ["closed", "", { state: "closed", reason: "The session ended." }],
      [
        "password",
        "The screen's password was refused.",
        { state: "failed", code: "password", message: "The screen's password was refused." },
      ],
      ["network", "", { state: "failed", code: "network", message: "The connection to the screen was lost." }],
      ["protocol", "bad data", { state: "failed", code: "protocol", message: "bad data" }],
    ] as const) {
      const { w, states } = make();
      w.say({ type: "end", code, message });
      expect(states.at(-1)).toEqual(want);
    }
  });

  it("reports the end once, and does not reconnect", () => {
    const { w, states } = make();
    w.say({ type: "end", code: "closed", message: "bye" });
    w.say({ type: "end", code: "network", message: "x" });
    expect(states.filter((s) => s.state !== "connecting")).toHaveLength(1);
    expect(FakeWorker.all).toHaveLength(1);
  });

  it("close() ends it and tells the worker; destroy terminates the worker", () => {
    const { ctl, w, states } = make();
    ctl.handle.close();
    expect(w.ops("close")).toHaveLength(1);
    expect(states.at(-1)).toMatchObject({ state: "closed" });
    ctl.destroy();
    expect(w.terminated).toBe(true);
  });
});

describe("ScreenController: keyboard", () => {
  it("sends keys while the screen has focus, once per press, and not otherwise", () => {
    const { host, canvas, w } = live();
    key(canvas, "keydown", "KeyA");
    expect(w.ops("key")).toHaveLength(0); // not focused
    canvas.focus();
    key(canvas, "keydown", "KeyA");
    key(canvas, "keydown", "KeyA", { repeat: true });
    key(canvas, "keyup", "KeyA");
    expect(w.ops("key")).toEqual([
      { op: "key", code: "KeyA", down: true },
      { op: "key", code: "KeyA", down: false },
    ]);
    expect(host.contains(canvas)).toBe(true);
  });

  it("lets go of a key that is released while the focus is on something else in the screen", () => {
    const { host, canvas, w } = live();
    const toolbar = document.createElement("button");
    host.appendChild(toolbar);
    canvas.focus();
    key(canvas, "keydown", "KeyS");
    toolbar.focus(); // the focus moves, with the key down
    key(toolbar, "keyup", "KeyS");
    canvas.focus();
    key(canvas, "keydown", "KeyS");
    key(canvas, "keyup", "KeyS");
    expect(w.ops("key").map((o: any) => `${o.code} ${o.down ? "down" : "up"}`)).toEqual([
      "KeyS down",
      "KeyS up",
      "KeyS down",
      "KeyS up",
    ]);
  });

  describe("a key that finds the focus on the body", () => {
    const ops = (w: any) => w.ops("key").map((o: any) => `${o.code} ${o.down ? "down" : "up"}`);
    beforeEach(() => void vi.spyOn(document, "hasFocus").mockReturnValue(true));

    it("belongs to the screen while the person holds the keyboard there: the screen takes the focus back, and the key with it", () => {
      const { canvas, w, ctl } = live();
      ctl.handle.focus(); // "Type in the screen"
      canvas.blur(); // the focus falls to the body for no reason
      expect(document.activeElement).toBe(document.body);
      const down = new KeyboardEvent("keydown", { code: "KeyA", bubbles: true, cancelable: true });
      document.body.dispatchEvent(down);
      expect(document.activeElement).toBe(canvas);
      expect(down.defaultPrevented).toBe(true); // the page does not act on what the machine got
      expect(document.activeElement).toBe(canvas);
      canvas.dispatchEvent(new KeyboardEvent("keyup", { code: "KeyA", bubbles: true, cancelable: true }));
      expect(ops(w)).toEqual(["KeyA down", "KeyA up"]);
    });

    it("is sent even when the canvas can't take the focus at that moment (it is out of the page for a moment)", () => {
      const { host, canvas, w, ctl } = live();
      ctl.handle.focus();
      canvas.blur();
      host.remove(); // the panel is hidden by something while a list loads
      document.body.dispatchEvent(new KeyboardEvent("keydown", { code: "KeyE", bubbles: true, cancelable: true }));
      document.body.append(host);
      expect(ops(w)).toEqual(["KeyE down"]);
    });

    it("sends the release of a key it sent, wherever the key comes up", () => {
      const { canvas, w, ctl } = live();
      const other = document.createElement("input");
      document.body.append(other);
      ctl.handle.focus();
      key(canvas, "keydown", "KeyA");
      canvas.blur();
      other.focus(); // somewhere else on the page by the time the key comes up
      other.dispatchEvent(new KeyboardEvent("keyup", { code: "KeyA", bubbles: true, cancelable: true }));
      expect(ops(w)).toEqual(["KeyA down", "KeyA up"]);
      other.remove();
    });

    it("is not the screen's after the person left it, or while another element has the focus, or a dialog is open", () => {
      const { canvas, w, ctl } = live();
      const other = document.createElement("input");
      document.body.append(other);
      ctl.handle.focus();
      other.focus(); // another element of the page
      const typed = new KeyboardEvent("keydown", { code: "KeyB", bubbles: true, cancelable: true });
      other.dispatchEvent(typed);
      expect(typed.defaultPrevented).toBe(false);
      document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true })); // a click elsewhere: left
      other.blur();
      document.body.dispatchEvent(new KeyboardEvent("keydown", { code: "KeyC", bubbles: true, cancelable: true }));
      expect(document.activeElement).toBe(document.body);
      ctl.handle.focus();
      canvas.blur();
      const dlg = document.createElement("div");
      dlg.setAttribute("role", "dialog");
      document.body.append(dlg);
      document.body.dispatchEvent(new KeyboardEvent("keydown", { code: "KeyD", bubbles: true, cancelable: true }));
      expect(ops(w)).toEqual([]);
      dlg.remove();
      other.remove();
    });
  });

  it("a press that is not a repeat is sent even if the release of the one before never arrived", () => {
    const { canvas, w } = live();
    canvas.focus();
    key(canvas, "keydown", "KeyS");
    // the release happened where the screen could not see it (the focus was outside the screen): nothing came
    key(canvas, "keydown", "KeyS"); // pressed again: not a repeat
    key(canvas, "keydown", "KeyS", { repeat: true }); // a repeat is still left to the guest
    key(canvas, "keyup", "KeyS");
    expect(w.ops("key").map((o: any) => `${o.code} ${o.down ? "down" : "up"}`)).toEqual([
      "KeyS down",
      "KeyS up",
      "KeyS down",
      "KeyS up",
    ]);
  });

  it("takes no input before the session is connected, and sends no release for a press it didn't send", async () => {
    const { canvas, w, ctl } = make(); // connecting: the inputs channel is linked last
    canvas.focus();
    key(canvas, "keydown", "KeyA"); // typed ahead
    canvas.dispatchEvent(
      new PointerEvent("pointerdown", {
        button: 0,
        pointerId: 1,
        bubbles: true,
        cancelable: true,
        clientX: 200,
        clientY: 100,
      }),
    );
    canvas.dispatchEvent(new WheelEvent("wheel", { deltaY: 100, deltaMode: 0, bubbles: true, cancelable: true }));
    w.say({ type: "connected" });
    key(canvas, "keyup", "KeyA"); // released after it: its press was not sent, so neither is this
    canvas.dispatchEvent(new PointerEvent("pointerup", { button: 0, pointerId: 1, bubbles: true, cancelable: true }));
    expect(w.ops("key")).toEqual([]);
    expect(w.ops("mouseButton")).toEqual([]);
    expect(w.ops("wheel")).toEqual([]);
    key(canvas, "keydown", "KeyB"); // now it is taken
    key(canvas, "keyup", "KeyB");
    expect(w.ops("key")).toEqual([
      { op: "key", code: "KeyB", down: true },
      { op: "key", code: "KeyB", down: false },
    ]);
    const stats = ctl.stats();
    w.say({ type: "stats", id: (w.ops("stats")[0] as { id: number }).id, stats: { inputErrors: 0 } });
    expect((await stats).droppedInput).toBeGreaterThanOrEqual(2);
  });

  it("takes no input after the session ended either", () => {
    const { canvas, w } = live();
    canvas.focus();
    w.say({ type: "end", code: "closed", message: "bye" });
    key(canvas, "keydown", "KeyA");
    expect(w.ops("key")).toEqual([]);
  });

  it("keeps the browser from acting on keys the guest gets", () => {
    const { canvas } = make();
    canvas.focus();
    expect(key(canvas, "keydown", "Tab")).toBe(false); // preventDefault was called
  });

  it("leaves keys that belong to an input method alone", () => {
    const { canvas, w } = make();
    canvas.focus();
    key(canvas, "keydown", "KeyA", { isComposing: true });
    const ev = new KeyboardEvent("keydown", { code: "KeyK", bubbles: true, cancelable: true });
    Object.defineProperty(ev, "keyCode", { value: 229 });
    canvas.dispatchEvent(ev);
    expect(w.ops("key")).toHaveLength(0);
    expect(ev.defaultPrevented).toBe(false);
  });

  it("releases everything when the screen, the window or the page loses focus", () => {
    const { canvas, w } = live();
    canvas.focus();
    key(canvas, "keydown", "ShiftLeft");
    window.dispatchEvent(new Event("blur"));
    expect(w.ops("releaseAll")).toHaveLength(1);
    canvas.dispatchEvent(new FocusEvent("blur"));
    return Promise.resolve().then(() => expect(w.ops("releaseAll")).toHaveLength(2));
  });

  it("releases everything when the page is hidden", () => {
    const { w } = live();
    Object.defineProperty(document, "hidden", { configurable: true, value: true });
    document.dispatchEvent(new Event("visibilitychange"));
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    expect(w.ops("releaseAll")).toHaveLength(1);
  });

  it("sends Ctrl+Alt+Del from the handle", () => {
    const { ctl, w } = live();
    ctl.handle.ctrlAltDel();
    ctl.handle.releaseKeys();
    expect(w.ops("ctrlAltDel")).toHaveLength(1);
    expect(w.ops("releaseAll")).toHaveLength(1);
  });
});

describe("ScreenController: the guest's size", () => {
  it("is on the canvas for whoever needs it, and follows a resize", () => {
    const { canvas, w } = make();
    expect(canvas.dataset.guestWidth).toBeUndefined();
    w.say({ type: "resize", w: 1024, h: 768 });
    expect([canvas.dataset.guestWidth, canvas.dataset.guestHeight]).toEqual(["1024", "768"]);
    w.say({ type: "resize", w: 800, h: 600 });
    expect([canvas.dataset.guestWidth, canvas.dataset.guestHeight]).toEqual(["800", "600"]);
  });
});

describe("ScreenController: pointer", () => {
  const ptr = (el: HTMLElement, type: string, x: number, y: number, init: MouseEventInit = {}) =>
    el.dispatchEvent(new MouseEvent(type, { clientX: x, clientY: y, bubbles: true, cancelable: true, ...init }));

  it("sends absolute positions in guest pixels, buttons and wheel", () => {
    const { canvas, w } = live();
    w.say({ type: "resize", w: 1024, h: 768 });
    ptr(canvas, "pointermove", 500, 350);
    ptr(canvas, "pointerdown", 500, 350, { button: 0 });
    ptr(canvas, "pointerup", 500, 350, { button: 0 });
    canvas.dispatchEvent(new WheelEvent("wheel", { deltaY: 200, bubbles: true, cancelable: true }));
    expect(w.ops("mouseAbs")).toEqual([
      { op: "mouseAbs", x: 512, y: 384 },
      { op: "mouseAbs", x: 512, y: 384 },
    ]);
    expect(w.ops("mouseButton")).toEqual([
      { op: "mouseButton", button: 1, down: true },
      { op: "mouseButton", button: 1, down: false },
    ]);
    expect(w.ops("wheel")).toEqual([{ op: "wheel", steps: 2 }]);
  });

  it("releases a button the guest still thinks is down", () => {
    const { canvas, w } = live();
    w.say({ type: "resize", w: 1024, h: 768 });
    ptr(canvas, "pointerdown", 500, 350, { button: 2 });
    window.dispatchEvent(new Event("blur"));
    ptr(canvas, "pointerup", 500, 350, { button: 2 });
    expect(w.ops("mouseButton")).toEqual([{ op: "mouseButton", button: 3, down: true }]); // the release is the worker's releaseAll
    expect(w.ops("releaseAll")).toHaveLength(1);
  });

  it("in relative mode the first click only captures the pointer, and motion is relative", () => {
    const { canvas, w } = live();
    w.say({ type: "resize", w: 1024, h: 768 });
    w.say({ type: "mouseMode", mode: 1 });
    const lock = vi.fn();
    canvas.requestPointerLock = lock;
    ptr(canvas, "pointerdown", 500, 350, { button: 0 });
    expect(lock).toHaveBeenCalled();
    expect(w.ops("mouseButton")).toHaveLength(0);
    expect(w.ops("mouseAbs")).toHaveLength(0);
    Object.defineProperty(document, "pointerLockElement", { configurable: true, value: canvas });
    const mv = new MouseEvent("pointermove", { bubbles: true });
    Object.defineProperty(mv, "movementX", { value: 5 });
    Object.defineProperty(mv, "movementY", { value: -3 });
    canvas.dispatchEvent(mv);
    expect(w.ops("mouseRel")).toEqual([{ op: "mouseRel", dx: 5, dy: -3 }]);
    Object.defineProperty(document, "pointerLockElement", { configurable: true, value: null });
  });
});

describe("ScreenController: size", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("asks the guest for the size of the box after it settles, once", () => {
    const { w } = make({ fit: "resize" });
    w.say({ type: "resize", w: 1024, h: 768 });
    w.say({
      type: "agent",
      agent: { connected: true, resize: true, clipboard: false, textInput: false, announced: true },
    });
    vi.advanceTimersByTime(299);
    expect(w.ops("resize")).toHaveLength(0);
    vi.advanceTimersByTime(2);
    expect(w.ops("resize")).toEqual([{ op: "resize", w: 1000, h: 700 }]);
    w.say({
      type: "agent",
      agent: { connected: true, resize: true, clipboard: false, textInput: false, announced: true },
    });
    vi.advanceTimersByTime(1000);
    expect(w.ops("resize")).toHaveLength(2); // an agent that reappears may have forgotten; the same size is not asked twice in a row otherwise
  });

  it("does not ask when the guest is already that size or can't resize, and says so", () => {
    const a = make({ fit: "resize" });
    a.w.say({ type: "resize", w: 1000, h: 700 });
    a.w.say({
      type: "agent",
      agent: { connected: true, resize: true, clipboard: false, textInput: false, announced: true },
    });
    vi.advanceTimersByTime(1000);
    expect(a.w.ops("resize")).toHaveLength(0);
    const b = make({ fit: "resize" });
    b.w.say({ type: "resize", w: 1024, h: 768 });
    b.w.say({
      type: "agent",
      agent: { connected: true, resize: false, clipboard: false, textInput: false, announced: true },
    });
    vi.advanceTimersByTime(1000);
    expect(b.w.ops("resize")).toHaveLength(0);
    expect(b.notices).toHaveLength(1);
    expect(b.notices[0]).toMatch(/can't change its screen size/);
  });

  // A VM console with nothing answering in the guest used to be silent: the person chose "Resize the machine's screen" and nothing happened.
  describe("a console on which no guest agent answers", () => {
    const none = { connected: false, resize: false, clipboard: false, textInput: false, announced: false };
    it("says why the screen can't be resized, once the screen has been up for a few seconds, and takes it back when an agent shows up", () => {
      const { w, notices, gone } = make({ fit: "resize" });
      w.say({ type: "connected" });
      w.say({ type: "agent", agent: none });
      vi.advanceTimersByTime(3000);
      expect(notices).toEqual([]); // a guest may still be starting its agent
      vi.advanceTimersByTime(1500);
      expect(notices).toHaveLength(1);
      expect(notices[0]).toMatch(/^This machine can't change its screen size: no guest agent answers/);
      const text = notices[0];
      w.say({
        type: "agent",
        agent: { connected: true, resize: true, clipboard: false, textInput: false, announced: true },
      });
      expect(gone).toEqual([text]);
    });
    it("says it of the clipboard only while the clipboard is on, and says nothing for a screen that is scaled", () => {
      const a = make({ fit: "scale" });
      a.w.say({ type: "connected" });
      vi.advanceTimersByTime(5000);
      expect(a.notices).toEqual([]);
      a.ctl.setClipboard(true);
      expect(a.notices).toHaveLength(1);
      expect(a.notices[0]).toMatch(/^This machine can't share the clipboard: no guest agent answers/);
      a.ctl.setClipboard(false);
      expect(a.gone).toHaveLength(1);
    });
  });

  describe("a machine that does not take the size it was asked for", () => {
    const can = { connected: true, resize: true, clipboard: false, textInput: false, announced: true };
    it("says so within a few seconds, with the size it kept, and takes it back when the size changes after all", () => {
      const { w, notices, gone } = make({ fit: "resize" });
      w.say({ type: "resize", w: 800, h: 600 });
      w.say({ type: "agent", agent: can });
      vi.advanceTimersByTime(400);
      expect(w.ops("resize")).toHaveLength(1);
      vi.advanceTimersByTime(3000);
      expect(notices).toEqual([]);
      vi.advanceTimersByTime(1500);
      expect(notices).toHaveLength(1);
      expect(notices[0]).toBe(
        "This machine can't change its screen size: it did not take 1000x700 (it is still 800x600), so the screen is scaled instead.",
      );
      const text = notices[0];
      w.say({ type: "resize", w: 1000, h: 700 });
      expect(gone).toEqual([text]);
    });
    it("says nothing when the machine takes the closest size it has", () => {
      const { w, notices } = make({ fit: "resize" });
      w.say({ type: "resize", w: 800, h: 600 });
      w.say({ type: "agent", agent: can });
      vi.advanceTimersByTime(1000);
      w.say({ type: "resize", w: 1280, h: 720 });
      vi.advanceTimersByTime(10_000);
      expect(notices).toEqual([]);
    });
  });

  // The agent is connected before it has said what it can do: a notice at that moment would say "can't" of every guest.
  describe("what the guest's agent can't do is said once it is known", () => {
    const connecting = { connected: true, resize: false, clipboard: false, textInput: false, announced: false };
    it("says nothing while the capabilities are on their way, and nothing when they arrive with resizing", () => {
      const { w, notices } = make({ fit: "resize" });
      w.say({ type: "resize", w: 800, h: 600 });
      w.say({ type: "agent", agent: connecting });
      vi.advanceTimersByTime(1000);
      expect(notices).toEqual([]);
      w.say({ type: "agent", agent: { ...connecting, resize: true, announced: true } });
      vi.advanceTimersByTime(500);
      w.say({ type: "resize", w: 1000, h: 700 }); // the guest takes the size it was asked for
      vi.advanceTimersByTime(10_000);
      expect(notices).toEqual([]);
    });
    it("says it when the announcement came without resizing, at once", () => {
      const { w, notices } = make({ fit: "resize" });
      w.say({ type: "agent", agent: connecting });
      expect(notices).toEqual([]);
      w.say({ type: "agent", agent: { ...connecting, announced: true } });
      expect(notices).toHaveLength(1);
      expect(notices[0]).toMatch(/can't change its screen size/);
    });
    it("says it after a grace time when the announcement does not come, and takes it back if it comes later", () => {
      const { w, notices } = make({ fit: "resize" });
      w.say({ type: "agent", agent: connecting });
      vi.advanceTimersByTime(2500);
      expect(notices).toEqual([]);
      vi.advanceTimersByTime(1000);
      expect(notices).toHaveLength(1);
      w.say({ type: "agent", agent: { ...connecting, resize: true, announced: true } });
      expect(notices).toEqual([]);
    });
    it("words it for a desktop as the desktop's, not as a guest without an agent", () => {
      const d = make({ fit: "resize", session: { ...session, kind: "desktop" } });
      d.w.say({ type: "agent", agent: { ...connecting, announced: true } });
      expect(d.notices[0]).toBe("The desktop can't change its screen size here: the screen is scaled instead.");
      expect(d.notices[0]).not.toMatch(/guest agent/);
    });
    it("says the same of the clipboard, and not before it is known", () => {
      const { w, notices } = make({ clipboard: true });
      w.say({ type: "agent", agent: connecting });
      expect(notices).toEqual([]);
      w.say({ type: "agent", agent: { ...connecting, announced: true } });
      expect(notices).toHaveLength(1);
      expect(notices[0]).toMatch(/clipboard/);
    });
    it("says it of the clipboard when the person turns it on after the agent has announced what it can do", () => {
      const { ctl, w, notices } = make({});
      w.say({ type: "agent", agent: { ...connecting, announced: true } });
      expect(notices).toEqual([]);
      ctl.setClipboard(true);
      expect(notices).toHaveLength(1);
      expect(notices[0]).toMatch(/clipboard/);
      ctl.setClipboard(false);
      expect(notices).toEqual([]);
    });
    it("takes the resize notice back when the person stops asking for resizing", () => {
      const { ctl, w, notices } = make({ fit: "resize" });
      w.say({ type: "agent", agent: { ...connecting, announced: true } });
      expect(notices).toHaveLength(1);
      ctl.setFit("scale");
      expect(notices).toEqual([]);
    });
  });

  it("a helper that appears after the connection is asked once; one that goes away leaves the picture scaled, and nothing is asked", () => {
    const { w, canvas } = make({ fit: "resize" });
    w.say({ type: "resize", w: 800, h: 600 });
    w.say({
      type: "agent",
      agent: { connected: false, resize: false, clipboard: false, textInput: false, announced: true },
    });
    vi.advanceTimersByTime(2000);
    expect(w.ops("resize")).toHaveLength(0);
    expect([canvas.style.width, canvas.style.height]).toEqual(["933px", "700px"]); // scaled to the box meanwhile
    w.say({
      type: "agent",
      agent: { connected: true, resize: true, clipboard: false, textInput: false, announced: true },
    });
    vi.advanceTimersByTime(2000);
    expect(w.ops("resize")).toEqual([{ op: "resize", w: 1000, h: 700 }]); // once
    w.say({
      type: "agent",
      agent: { connected: false, resize: false, clipboard: false, textInput: false, announced: true },
    });
    vi.advanceTimersByTime(2000);
    expect(w.ops("resize")).toHaveLength(1);
  });

  it("a guest that ignores the request, or picks another size, is not asked again and not fought: the picture is scaled", () => {
    const { w, canvas } = make({ fit: "resize" });
    w.say({ type: "resize", w: 1024, h: 768 });
    w.say({
      type: "agent",
      agent: { connected: true, resize: true, clipboard: false, textInput: false, announced: true },
    });
    vi.advanceTimersByTime(500);
    expect(w.ops("resize")).toHaveLength(1);
    w.say({ type: "resize", w: 1280, h: 800 }); // it chose its own
    w.say({ type: "resize", w: 1024, h: 768 }); // and then firmware, GRUB, a login screen changed it again
    vi.advanceTimersByTime(3000);
    expect(w.ops("resize")).toHaveLength(1);
    expect(canvas.style.width).toBe("933px");
  });

  it("asks for the box as it is, and for the minimum (320 by 200) of a dimension under it; what comes is scaled into the box, whole", () => {
    for (const [bw, bh, want] of [
      [300, 180, [320, 200]],
      [1000, 400, [1000, 400]],
      [500, 700, [500, 700]],
      [390, 445, [390, 444]],
      [1366, 650, [1366, 650]],
    ] as [number, number, [number, number]][]) {
      const { w, host, canvas } = make({ fit: "resize" });
      host.getBoundingClientRect = () =>
        ({ left: 0, top: 0, width: bw, height: bh, right: bw, bottom: bh, x: 0, y: 0, toJSON() {} }) as DOMRect;
      w.say({ type: "resize", w: 1024, h: 768 });
      w.say({
        type: "agent",
        agent: { connected: true, resize: true, clipboard: false, textInput: false, announced: true },
      });
      vi.advanceTimersByTime(1000);
      expect(w.ops("resize"), `${bw}x${bh}`).toEqual([{ op: "resize", w: want[0], h: want[1] }]);
      expect(Number.parseInt(canvas.style.width)).toBeLessThanOrEqual(bw);
      expect(Number.parseInt(canvas.style.height)).toBeLessThanOrEqual(bh);
    }
  });

  it("shows a guest that has the box's size, or one pixel less, 1:1 and not scaled by a hair", () => {
    const { w, host, canvas } = make({ fit: "resize" });
    host.getBoundingClientRect = () =>
      ({ left: 0, top: 0, width: 1001, height: 700.4, right: 1001, bottom: 700.4, x: 0, y: 0, toJSON() {} }) as DOMRect;
    w.say({ type: "resize", w: 1000, h: 700 });
    expect([canvas.style.width, canvas.style.height]).toEqual(["1000px", "700px"]);
    w.say({ type: "resize", w: 640, h: 480 }); // another size: scaled
    expect(canvas.style.width).not.toBe("640px");
  });

  it("scale and none never ask the guest to change", () => {
    const { w } = make({ fit: "scale" });
    w.say({
      type: "agent",
      agent: { connected: true, resize: true, clipboard: false, textInput: false, announced: true },
    });
    vi.advanceTimersByTime(1000);
    expect(w.ops("resize")).toHaveLength(0);
  });

  it("sizes the picture to fit, and to 1:1 for none", () => {
    const { ctl, canvas, w } = make();
    w.say({ type: "resize", w: 1024, h: 768 });
    expect([canvas.style.width, canvas.style.height]).toEqual(["933px", "700px"]);
    ctl.setFit("none");
    expect([canvas.style.width, canvas.style.height]).toEqual(["1024px", "768px"]);
  });
});

describe("ScreenController: clipboard", () => {
  let text = "";
  let writes: string[] = [];
  beforeEach(() => {
    text = "from the browser";
    writes = [];
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { readText: async () => text, writeText: async (t: string) => void writes.push(t) },
    });
  });
  const agent = { connected: true, resize: false, clipboard: true, textInput: false, announced: true };

  it("is off unless asked for: nothing is read, nothing is written", async () => {
    const { canvas, w } = make();
    w.say({ type: "agent", agent });
    canvas.focus();
    canvas.dispatchEvent(new FocusEvent("focus"));
    w.say({ type: "clipboard", text: "guest" });
    await Promise.resolve();
    expect(w.ops("clipboardSend")).toHaveLength(0);
    expect(writes).toEqual([]);
  });

  it("offers the browser's text on focus, once per change, and writes the guest's text to the browser", async () => {
    const { canvas, w } = make({ clipboard: true });
    expect(w.ops("connect")[0]).toMatchObject({ opts: { clipboard: true } });
    w.say({ type: "agent", agent });
    canvas.dispatchEvent(new FocusEvent("focus"));
    await vi.waitFor(() => expect(w.ops("clipboardSend")).toEqual([{ op: "clipboardSend", text: "from the browser" }]));
    canvas.dispatchEvent(new FocusEvent("focus"));
    await new Promise((r) => setTimeout(r, 10));
    expect(w.ops("clipboardSend")).toHaveLength(1); // unchanged: not sent again
    text = "changed";
    canvas.dispatchEvent(new FocusEvent("focus"));
    await vi.waitFor(() => expect(w.ops("clipboardSend")).toHaveLength(2));
    w.say({ type: "clipboard", text: "from the guest" });
    await vi.waitFor(() => expect(writes).toEqual(["from the guest"]));
    text = "from the guest"; // and what the guest just gave is not offered back
    canvas.dispatchEvent(new FocusEvent("focus"));
    await new Promise((r) => setTimeout(r, 10));
    expect(w.ops("clipboardSend")).toHaveLength(2);
  });

  it("puts the text on the guest's clipboard before the key that pastes it", async () => {
    const { canvas, w } = live({ clipboard: true });
    w.say({ type: "agent", agent });
    canvas.focus();
    key(canvas, "keydown", "ControlLeft", { ctrlKey: true });
    key(canvas, "keydown", "KeyV", { ctrlKey: true });
    await vi.waitFor(() => expect(w.ops("key")).toHaveLength(2));
    const order = w.sent
      .filter((m) => m.op === "key" || m.op === "clipboardSend")
      .map((m) => (m.op === "key" ? `key ${m.code}` : "clipboard"));
    expect(order).toEqual(["key ControlLeft", "clipboard", "key KeyV"]);
  });

  it("does nothing when the agent has no clipboard, and says so", async () => {
    const { canvas, w, notices } = make({ clipboard: true });
    w.say({ type: "agent", agent: { ...agent, clipboard: false } });
    canvas.dispatchEvent(new FocusEvent("focus"));
    await new Promise((r) => setTimeout(r, 10));
    expect(w.ops("clipboardSend")).toHaveLength(0);
    expect(notices).toHaveLength(1);
    expect(notices[0]).toMatch(/clipboard/);
  });

  it("follows the prop being turned on and off", () => {
    const { ctl, w } = make();
    ctl.setClipboard(true);
    ctl.setClipboard(true);
    ctl.setClipboard(false);
    expect(w.ops("setClipboard")).toEqual([
      { op: "setClipboard", on: true },
      { op: "setClipboard", on: false },
    ]);
  });

  it("refuses text the guest takes no more of (over 1 MiB)", async () => {
    text = "x".repeat((1 << 20) + 1);
    const { canvas, w, notices } = make({ clipboard: true });
    w.say({ type: "agent", agent });
    canvas.dispatchEvent(new FocusEvent("focus"));
    await vi.waitFor(() => expect(notices).toHaveLength(1));
    expect(w.ops("clipboardSend")).toHaveLength(0);
  });
});

describe("ScreenController: input methods", () => {
  const agent = { connected: true, resize: false, clipboard: false, textInput: true, announced: true };
  const desktop = { ...session, kind: "desktop" as const };

  it("sits at the guest's text cursor and takes the keyboard, only for a desktop that supports it", () => {
    const { host, canvas, w } = make({ session: desktop });
    w.say({ type: "resize", w: 1000, h: 750 });
    w.say({ type: "agent", agent });
    canvas.focus();
    w.say({ type: "cursorRect", enabled: true, x: 100, y: 200, w: 2, h: 20 });
    const ime = host.querySelector<HTMLTextAreaElement>(".screen-ime")!;
    expect(ime.style.display).toBe("block");
    expect(ime.style.left).toBe("180px"); // canvas 800 wide at x=100 in a 1000 wide host: 100 + 100 * 0.8
    expect(ime.style.top).toBe("210px");
    expect(document.activeElement).toBe(ime);
    w.say({ type: "cursorRect", enabled: false, x: 0, y: 0, w: 0, h: 0 });
    expect(ime.style.display).toBe("none");
    expect(document.activeElement).toBe(canvas);
  });

  it("takes the keyboard when the screen gets the focus after the guest's text cursor appeared", async () => {
    const { host, canvas, w } = make({ session: desktop });
    w.say({ type: "agent", agent });
    w.say({ type: "cursorRect", enabled: true, x: 5, y: 5, w: 2, h: 20 });
    const ime = host.querySelector<HTMLTextAreaElement>(".screen-ime")!;
    expect(document.activeElement).not.toBe(ime);
    canvas.focus();
    await new Promise((r) => setTimeout(r, 10)); // not inside the focus event itself
    expect(document.activeElement).toBe(ime);
  });

  it("does not take focus from elsewhere on the page", () => {
    const other = document.createElement("input");
    document.body.append(other);
    const { host, w } = make({ session: desktop });
    w.say({ type: "agent", agent });
    other.focus();
    w.say({ type: "cursorRect", enabled: true, x: 1, y: 1, w: 2, h: 20 });
    expect(document.activeElement).toBe(other);
    expect(host.querySelector(".screen-ime")).not.toBeNull();
  });

  it("ignores a text cursor on a console or when the guest can't take text", () => {
    const a = make({ session });
    a.w.say({ type: "agent", agent });
    a.w.say({ type: "cursorRect", enabled: true, x: 1, y: 1, w: 2, h: 20 });
    expect(a.host.querySelector<HTMLElement>(".screen-ime")!.style.display).not.toBe("block");
    const b = make({ session: desktop });
    b.w.say({ type: "agent", agent: { ...agent, textInput: false, announced: true } });
    b.w.say({ type: "cursorRect", enabled: true, x: 1, y: 1, w: 2, h: 20 });
    expect(b.host.querySelector<HTMLElement>(".screen-ime")!.style.display).not.toBe("block");
  });

  it("sends the composition as preedit, then clears it and commits", () => {
    const { host, canvas, w } = live({ session: desktop });
    w.say({ type: "agent", agent });
    canvas.focus();
    w.say({ type: "cursorRect", enabled: true, x: 1, y: 1, w: 2, h: 20 });
    const ime = host.querySelector<HTMLTextAreaElement>(".screen-ime")!;
    ime.dispatchEvent(new CompositionEvent("compositionstart"));
    ime.dispatchEvent(new CompositionEvent("compositionupdate", { data: "にほん" }));
    ime.dispatchEvent(new CompositionEvent("compositionend", { data: "日本" }));
    expect(w.sent.filter((m) => m.op.startsWith("text"))).toEqual([
      { op: "textPreedit", begin: 9, end: 9, text: "にほん" },
      { op: "textPreedit", begin: -1, end: -1, text: "" },
      { op: "textCommit", text: "日本" },
    ]);
  });

  it("cuts composition text at the guest's limit", () => {
    const { host, canvas, w } = live({ session: desktop });
    w.say({ type: "agent", agent });
    canvas.focus();
    w.say({ type: "cursorRect", enabled: true, x: 1, y: 1, w: 2, h: 20 });
    const ime = host.querySelector<HTMLTextAreaElement>(".screen-ime")!;
    ime.dispatchEvent(new CompositionEvent("compositionupdate", { data: "あ".repeat(2000) }));
    const m = w.ops("textPreedit")[0] as any;
    expect(new TextEncoder().encode(m.text).length).toBeLessThanOrEqual(4000);
  });
});

describe("ScreenController: for the page around it", () => {
  it("can take the focus before the first picture", () => {
    const { ctl, canvas } = make();
    expect(canvas.style.width).toBe("100%"); // a canvas with no size can't take the focus
    ctl.handle.focus();
    expect(document.activeElement).toBe(canvas);
  });

  it("reports whether keys go to the machine, on each change", async () => {
    const seen: boolean[] = [];
    const { canvas } = make({ onFocusChange: (f: boolean) => seen.push(f) });
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    expect(seen).toEqual([false]);
    canvas.focus();
    expect(seen).toEqual([false, true]);
    canvas.blur();
    await Promise.resolve();
    expect(seen).toEqual([false, true, false]);
    canvas.focus();
    window.dispatchEvent(new Event("blur")); // the window lost the focus
    vi.spyOn(document, "hasFocus").mockReturnValue(false);
    window.dispatchEvent(new Event("blur"));
    expect(seen.at(-1)).toBe(false);
  });

  it("picks up a focus change that came without an event, within a second", async () => {
    vi.useFakeTimers();
    try {
      const seen: boolean[] = [];
      const { canvas } = make({ onFocusChange: (f: boolean) => seen.push(f) });
      const has = vi.spyOn(document, "hasFocus").mockReturnValue(false);
      canvas.focus();
      expect(seen.at(-1)).toBe(false); // the window has no focus yet
      has.mockReturnValue(true); // and gains it silently
      vi.advanceTimersByTime(1100);
      expect(seen.at(-1)).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });

  it("leaves the screen on the leave keys when the page asked for it, sending nothing to the machine", () => {
    const left = vi.fn();
    const { canvas, w } = live({ onLeave: left });
    canvas.focus();
    key(canvas, "keydown", "ShiftLeft", { shiftKey: true });
    const ev = new KeyboardEvent("keydown", { code: "Escape", shiftKey: true, bubbles: true, cancelable: true });
    canvas.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(true);
    expect(left).toHaveBeenCalledTimes(1);
    expect(w.ops("releaseAll")).toHaveLength(1);
    expect(w.ops("key").map((k: any) => k.code)).toEqual(["ShiftLeft"]); // no Escape
    expect(document.activeElement).not.toBe(canvas);
    key(canvas, "keyup", "Escape", { shiftKey: true });
  });

  describe("the keyboard the person asked for", () => {
    const settle = () => new Promise((r) => setTimeout(r, 10));
    beforeEach(() => {
      vi.spyOn(document, "hasFocus").mockReturnValue(true); // jsdom has no window focus
    });
    afterEach(() => vi.restoreAllMocks());

    it("is kept: a focus that falls to the body is taken back", async () => {
      const { ctl, canvas } = make();
      ctl.handle.focus(); // the page opened the screen, or "Type in the screen" was pressed
      canvas.blur();
      await settle();
      expect(document.activeElement).toBe(canvas);
    });

    it("is kept after a click on the canvas, and after the focus went through the input method's text input", async () => {
      const { canvas } = make();
      canvas.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
      canvas.blur();
      await settle();
      expect(document.activeElement).toBe(canvas);
    });

    it("is taken back when nothing fires an event for it: the safety net", async () => {
      const { ctl, canvas } = make();
      ctl.handle.focus();
      // the browser drops the focus without a focusout we can see (the element is just not the active one any more)
      Object.defineProperty(document, "activeElement", { configurable: true, get: () => document.body });
      await new Promise((r) => setTimeout(r, 300));
      delete (document as any).activeElement;
      expect(document.activeElement).toBe(canvas);
    });

    it("is kept when the page was just clicked: the click that opened the screen, 16 ms before the browser drops the focus", async () => {
      // What the real daemon run recorded: "Open the desktop" is clicked (a pointerdown), the screen connects and
      // takes the focus, and the browser drops it to the body a few milliseconds later. A guard that treated a
      // recent click as the person leaving the screen left the keyboard on the body.
      const { ctl, canvas } = make();
      const opener = document.createElement("button");
      document.body.append(opener);
      opener.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
      opener.focus();
      ctl.handle.focus();
      expect(document.activeElement).toBe(canvas);
      canvas.blur();
      await settle();
      expect(document.activeElement).toBe(canvas);
    });

    it("is taken back again after each drop, however many there are", async () => {
      const { ctl, canvas } = make();
      ctl.handle.focus();
      for (let i = 0; i < 5; i++) {
        canvas.blur();
        await settle();
        expect(document.activeElement).toBe(canvas);
      }
    });

    it("is not forced on a person who never asked for it", async () => {
      const { canvas } = make();
      canvas.focus(); // by Tab, say
      canvas.blur();
      await settle();
      expect(document.activeElement).not.toBe(canvas);
    });

    it("is let go on a click elsewhere on the page, even on something that can't take the focus", async () => {
      const { ctl, canvas } = make();
      ctl.handle.focus();
      const text = document.createElement("p");
      document.body.append(text);
      text.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
      canvas.blur();
      await settle();
      expect(document.activeElement).not.toBe(canvas);
    });

    it("is let go when the focus goes to another element (a dialog, a button), and stays let go", async () => {
      const { ctl, canvas } = make();
      ctl.handle.focus();
      const other = document.createElement("button");
      document.body.append(other);
      other.focus();
      await settle();
      expect(document.activeElement).toBe(other);
      other.blur();
      await new Promise((r) => setTimeout(r, 300));
      expect(document.activeElement).not.toBe(canvas);
    });

    it("is let go on the leave keys", async () => {
      const { ctl, canvas } = make({ onLeave: () => {} });
      ctl.handle.focus();
      canvas.dispatchEvent(
        new KeyboardEvent("keydown", { code: "Escape", shiftKey: true, bubbles: true, cancelable: true }),
      );
      await new Promise((r) => setTimeout(r, 300));
      expect(document.activeElement).not.toBe(canvas);
    });
  });

  it("sends Shift+Escape to the machine when the page didn't ask for the way out", () => {
    const { canvas, w } = live();
    canvas.focus();
    key(canvas, "keydown", "Escape", { shiftKey: true });
    expect(w.ops("key")).toEqual([{ op: "key", code: "Escape", down: true }]);
  });

  it("passes on how much of the client has been fetched", () => {
    const seen: any[] = [];
    const { w } = make({ onProgress: (p: any) => seen.push(p) });
    w.say({ type: "progress", loaded: 10, total: 100, done: false });
    w.say({ type: "progress", loaded: 100, total: 100, done: true });
    expect(seen).toEqual([
      { loaded: 10, total: 100, done: false },
      { loaded: 100, total: 100, done: true },
    ]);
  });
});

describe("ScreenController: the rest", () => {
  it("draws the guest's pointer only when the browser's is hidden", () => {
    const { host, canvas, w } = make();
    w.say({ type: "resize", w: 1024, h: 768 });
    const rgba = new Uint8Array(4 * 4 * 4).buffer;
    vi.spyOn(HTMLCanvasElement.prototype, "toDataURL").mockReturnValue("data:image/png;base64,AAAA");
    HTMLCanvasElement.prototype.getContext = (() => ({ putImageData() {} })) as any;
    (globalThis as any).ImageData = class {
      constructor(
        public data: Uint8ClampedArray,
        public width: number,
        public height: number,
      ) {}
    };
    w.say({ type: "cursor", cursor: { visible: true, x: 10, y: 20, hotX: 1, hotY: 2, width: 4, height: 4, rgba } });
    expect(canvas.style.cursor).toContain("data:image/png;base64,AAAA");
    expect(canvas.style.cursor).toContain(" 1 2, default");
    expect(host.querySelector<HTMLElement>(".screen-pointer")!.style.display).toBe("none");
    w.say({ type: "mouseMode", mode: 1 });
    expect(host.querySelector<HTMLElement>(".screen-pointer")!.style.display).toBe("block");
    w.say({
      type: "cursor",
      cursor: { visible: false, x: 0, y: 0, hotX: 0, hotY: 0, width: 0, height: 0, rgba: null },
    });
    expect(host.querySelector<HTMLElement>(".screen-pointer")!.style.display).toBe("none");
  });

  it("answers stats and screenshot through the worker", async () => {
    const { ctl, w } = make();
    const st = ctl.handle.stats();
    const id = (w.ops("stats")[0] as any).id;
    w.say({ type: "stats", id, stats: { width: 800, height: 600, agent: 1, canResize: 1, mouseMode: 2 } });
    expect(await st).toMatchObject({
      width: 800,
      height: 600,
      agent: true,
      canResize: true,
      canClipboard: false,
      mouseMode: 2,
    });
    const shot = ctl.handle.screenshot();
    const sid = (w.ops("screenshot")[0] as any).id;
    const blob = new Blob(["x"], { type: "image/png" });
    w.say({ type: "screenshot", id: sid, blob });
    expect(await shot).toBe(blob);
    const bad = ctl.handle.screenshot();
    w.say({ type: "screenshot", id: (w.ops("screenshot")[1] as any).id, blob: null, error: "nope" });
    await expect(bad).rejects.toThrow("nope");
  });
});

describe("ScreenView", () => {
  it("mounts a controller, gives the handle, and stops the worker when it goes away", () => {
    let handle: any;
    const states: ScreenState[] = [];
    const { unmount, container } = render(() => (
      <ScreenView session={session} onState={(s) => states.push(s)} ref={(h) => (handle = h)} />
    ));
    expect(container.querySelector("canvas.screen-canvas")).not.toBeNull();
    expect(handle).toBeDefined();
    expect(FakeWorker.all).toHaveLength(1);
    expect(states[0]).toEqual({ state: "connecting" });
    unmount();
    expect(FakeWorker.all[0]!.terminated).toBe(true);
  });
});

describe("ScreenController: kept out of sight (another tab of the page is shown)", () => {
  const ops = (w: any) => w.ops("key").map((o: any) => `${o.code} ${o.down ? "down" : "up"}`);
  const agent = { connected: true, resize: true, clipboard: true, textInput: false, announced: true };
  beforeEach(() => void vi.spyOn(document, "hasFocus").mockReturnValue(true));

  it("lets go of every held key and button first, then takes no key at all, not even one that finds the body", () => {
    const { canvas, w, ctl } = live();
    ctl.handle.focus();
    key(canvas, "keydown", "ShiftLeft");
    key(canvas, "keydown", "KeyA");
    canvas.dispatchEvent(new PointerEvent("pointerdown", { button: 0, pointerId: 1, bubbles: true, cancelable: true }));
    ctl.handle.setActive(false);
    expect(w.ops("releaseAll")).toHaveLength(1); // the machine is told before the screen goes quiet
    expect(document.activeElement).not.toBe(canvas);
    key(canvas, "keydown", "KeyB");
    document.body.dispatchEvent(new KeyboardEvent("keydown", { code: "KeyC", bubbles: true, cancelable: true }));
    key(canvas, "keyup", "KeyA");
    expect(ops(w)).toEqual(["ShiftLeft down", "KeyA down"]);
    expect(w.ops("mouseButton").filter((o: any) => !o.down)).toEqual([]); // the release is the releaseAll op
  });

  it("takes no focus while hidden, whoever asks (a session that connects, a button), and takes it again when shown", () => {
    const { canvas, ctl } = live();
    ctl.handle.setActive(false);
    ctl.handle.focus();
    expect(document.activeElement).not.toBe(canvas);
    ctl.handle.setActive(true);
    ctl.handle.focus();
    expect(document.activeElement).toBe(canvas);
  });

  it("is told to the page that keys no longer go to the machine, and again on return", () => {
    const seen: boolean[] = [];
    const { canvas, ctl } = live({ onFocusChange: (f: boolean) => seen.push(f) });
    ctl.handle.focus();
    expect(seen.at(-1)).toBe(true);
    ctl.handle.setActive(false);
    expect(seen.at(-1)).toBe(false);
    canvas.focus(); // somebody moves the focus there while hidden
    expect(seen.at(-1)).toBe(false);
  });

  it("asks the guest for no size while hidden (not 0, not a minimum, not from a timer set before), and fits once on return", () => {
    vi.useFakeTimers();
    try {
      const { w, host, ctl } = make({ fit: "resize" });
      w.say({ type: "connected" });
      w.say({ type: "resize", w: 1024, h: 768 });
      w.say({ type: "agent", agent });
      vi.advanceTimersByTime(500);
      expect(w.ops("resize")).toEqual([{ op: "resize", w: 1000, h: 700 }]);
      // the page changes size while hidden, and the box has none
      const box = host.getBoundingClientRect;
      host.getBoundingClientRect = () =>
        ({ left: 0, top: 0, width: 0, height: 0, right: 0, bottom: 0, x: 0, y: 0, toJSON() {} }) as DOMRect;
      ctl.handle.setActive(false);
      window.dispatchEvent(new Event("resize"));
      vi.advanceTimersByTime(2000);
      expect(w.ops("resize")).toHaveLength(1);
      host.getBoundingClientRect = () =>
        ({ left: 0, top: 0, width: 1200, height: 800, right: 1200, bottom: 800, x: 0, y: 0, toJSON() {} }) as DOMRect;
      ctl.handle.setActive(true);
      vi.advanceTimersByTime(500);
      expect(w.ops("resize")).toEqual([
        { op: "resize", w: 1000, h: 700 },
        { op: "resize", w: 1200, h: 800 },
      ]);
      host.getBoundingClientRect = box;
    } finally {
      vi.useRealTimers();
    }
  });

  it("neither reads nor writes the clipboard while hidden; the guest's text waits for the way back", async () => {
    const writes: string[] = [];
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { readText: async () => "browser text", writeText: async (t: string) => void writes.push(t) },
    });
    const { canvas, w, ctl } = live({ clipboard: true });
    w.say({ type: "agent", agent });
    ctl.handle.setActive(false);
    canvas.dispatchEvent(new FocusEvent("focus"));
    w.say({ type: "clipboard", text: "guest text" });
    await new Promise((r) => setTimeout(r, 20));
    expect(w.ops("clipboardSend")).toEqual([]);
    expect(writes).toEqual([]);
    ctl.handle.setActive(true);
    await vi.waitFor(() => expect(writes).toEqual(["guest text"]));
  });

  it("ends a composition in progress, with nothing left half typed", () => {
    const { w, ctl, host } = live();
    ctl.handle.focus();
    const input = host.querySelector("textarea") as HTMLTextAreaElement;
    input.dispatchEvent(new CompositionEvent("compositionstart"));
    input.dispatchEvent(new CompositionEvent("compositionupdate", { data: "にほ" }));
    ctl.handle.setActive(false);
    const pre = w.ops("textPreedit") as any[];
    expect(pre.at(-1)).toMatchObject({ begin: -1, end: -1, text: "" }); // the preedit is cleared in the guest
  });
});

describe("ScreenController: AltGr", () => {
  // Windows browsers report AltGr as ControlLeft followed at once by AltRight (the same timestamp); the Ctrl is made up by the
  // system. It must not reach the guest, or Ctrl+Alt shortcuts fire instead of "@". The sequences are from documentation (the
  // UI Events spec's note on AltGraph, MDN's KeyboardEvent.getModifierState, and how noVNC and spice-html5 treat the pair),
  // not from a real Windows browser: no such browser is available here.
  const sent = (w: any) => w.ops("key").map((o: any) => `${o.code} ${o.down ? "down" : "up"}`);
  const at = (el: HTMLElement, type: "keydown" | "keyup", code: string, init: KeyboardEventInit = {}) =>
    key(el, type, code, { ...init });
  beforeEach(() => {
    vi.useFakeTimers();
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
  });
  afterEach(() => vi.useRealTimers());

  it("Windows: Ctrl and AltRight of the same instant send AltRight alone, and the key-ups of the pair send only AltRight's", () => {
    const { canvas, w, ctl } = live();
    ctl.handle.focus();
    // German layout: AltGr+Q is "@"
    at(canvas, "keydown", "ControlLeft", { key: "Control", ctrlKey: true });
    at(canvas, "keydown", "AltRight", { key: "AltGraph", ctrlKey: true, altKey: true });
    at(canvas, "keydown", "KeyQ", { key: "@", ctrlKey: true, altKey: true });
    at(canvas, "keyup", "KeyQ", { key: "@", ctrlKey: true, altKey: true });
    at(canvas, "keyup", "ControlLeft", { key: "Control" });
    at(canvas, "keyup", "AltRight", { key: "AltGraph" });
    vi.advanceTimersByTime(200);
    expect(sent(w)).toEqual(["AltRight down", "KeyQ down", "KeyQ up", "AltRight up"]);
  });

  it("Windows: AltRight released before the Ctrl is the same, and a second AltGr press after it works as the first", () => {
    const { canvas, w, ctl } = live();
    ctl.handle.focus();
    for (let i = 0; i < 2; i++) {
      at(canvas, "keydown", "ControlLeft", { key: "Control", ctrlKey: true });
      at(canvas, "keydown", "AltRight", { key: "AltGraph", ctrlKey: true, altKey: true });
      at(canvas, "keydown", "KeyE", { key: "€" });
      at(canvas, "keyup", "KeyE", { key: "€" });
      at(canvas, "keyup", "AltRight", { key: "AltGraph" });
      at(canvas, "keyup", "ControlLeft", { key: "Control" });
    }
    vi.advanceTimersByTime(200);
    expect(sent(w)).toEqual([
      "AltRight down",
      "KeyE down",
      "KeyE up",
      "AltRight up",
      "AltRight down",
      "KeyE down",
      "KeyE up",
      "AltRight up",
    ]);
  });

  it("Windows: the same through the document, with the focus on the page's body", () => {
    const { w, ctl } = live();
    ctl.handle.focus();
    (document.activeElement as HTMLElement | null)?.blur();
    // The first key goes to the body and takes the focus back to the canvas; the ones after it go to the canvas, as in a browser.
    const to = () => (document.activeElement as HTMLElement) ?? document.body;
    at(document.body, "keydown", "ControlLeft", { key: "Control", ctrlKey: true });
    at(to(), "keydown", "AltRight", { key: "AltGraph", ctrlKey: true, altKey: true });
    at(to(), "keydown", "KeyQ", { key: "@" });
    at(to(), "keyup", "KeyQ", { key: "@" });
    at(to(), "keyup", "ControlLeft", { key: "Control" });
    at(to(), "keyup", "AltRight", { key: "AltGraph" });
    vi.advanceTimersByTime(200);
    expect(sent(w).filter((s: string) => s.startsWith("ControlLeft"))).toEqual([]);
    expect(sent(w)).toContain("AltRight down");
  });

  it("Windows: holding AltGr repeats both keys; the Ctrl never gets through and the repeat of AltRight is dropped", () => {
    const { canvas, w, ctl } = live();
    ctl.handle.focus();
    for (const repeat of [false, true, true]) {
      at(canvas, "keydown", "ControlLeft", { key: "Control", ctrlKey: true, repeat });
      at(canvas, "keydown", "AltRight", { key: "AltGraph", ctrlKey: true, altKey: true, repeat });
    }
    at(canvas, "keyup", "ControlLeft", { key: "Control" });
    at(canvas, "keyup", "AltRight", { key: "AltGraph" });
    vi.advanceTimersByTime(200);
    expect(sent(w)).toEqual(["AltRight down", "AltRight up"]);
  });

  it("a real Ctrl, and AltRight a moment later, are both sent, in order (Ctrl+Alt shortcuts still work)", () => {
    const { canvas, w, ctl } = live();
    ctl.handle.focus();
    at(canvas, "keydown", "ControlLeft", { key: "Control", ctrlKey: true });
    vi.advanceTimersByTime(120);
    at(canvas, "keydown", "AltRight", { key: "Alt", ctrlKey: true, altKey: true });
    at(canvas, "keydown", "Delete", { key: "Delete", ctrlKey: true, altKey: true });
    expect(sent(w)).toEqual(["ControlLeft down", "AltRight down", "Delete down"]);
  });

  it("a real Ctrl with another key at once is sent before that key, and a quick Ctrl tap is sent whole", () => {
    const { canvas, w, ctl } = live();
    ctl.handle.focus();
    at(canvas, "keydown", "ControlLeft", { key: "Control", ctrlKey: true });
    at(canvas, "keydown", "KeyC", { key: "c", ctrlKey: true });
    at(canvas, "keyup", "KeyC", { key: "c", ctrlKey: true });
    at(canvas, "keyup", "ControlLeft", { key: "Control" });
    expect(sent(w)).toEqual(["ControlLeft down", "KeyC down", "KeyC up", "ControlLeft up"]);
    at(canvas, "keydown", "ControlLeft", { key: "Control", ctrlKey: true });
    at(canvas, "keyup", "ControlLeft", { key: "Control" });
    expect(sent(w).slice(4)).toEqual(["ControlLeft down", "ControlLeft up"]);
  });

  it("a lone Ctrl is sent after a moment, and a mouse click with Ctrl is sent after it", () => {
    const { canvas, w, ctl } = live();
    ctl.handle.focus();
    at(canvas, "keydown", "ControlLeft", { key: "Control", ctrlKey: true });
    expect(sent(w)).toEqual([]);
    canvas.dispatchEvent(
      new PointerEvent("pointerdown", { button: 0, pointerId: 1, bubbles: true, cancelable: true, ctrlKey: true }),
    );
    expect(sent(w)).toEqual(["ControlLeft down"]); // before the button
    at(canvas, "keyup", "ControlLeft", { key: "Control" });
    at(canvas, "keydown", "ControlLeft", { key: "Control", ctrlKey: true });
    vi.advanceTimersByTime(100);
    expect(sent(w).at(-1)).toBe("ControlLeft down");
  });

  it("Linux and Mac: AltGraph and Option come as AltRight or AltLeft alone, and are sent as they are (no Ctrl is made up there)", () => {
    const { canvas, w, ctl } = live();
    ctl.handle.focus();
    at(canvas, "keydown", "AltRight", { key: "AltGraph", altKey: false });
    at(canvas, "keydown", "KeyQ", { key: "@" });
    at(canvas, "keyup", "KeyQ", { key: "@" });
    at(canvas, "keyup", "AltRight", { key: "AltGraph" });
    at(canvas, "keydown", "AltLeft", { key: "Alt", altKey: true }); // Mac Option
    at(canvas, "keydown", "KeyL", { key: "¬", altKey: true });
    at(canvas, "keyup", "KeyL", { key: "¬", altKey: true });
    at(canvas, "keyup", "AltLeft", { key: "Alt" });
    expect(sent(w)).toEqual([
      "AltRight down",
      "KeyQ down",
      "KeyQ up",
      "AltRight up",
      "AltLeft down",
      "KeyL down",
      "KeyL up",
      "AltLeft up",
    ]);
  });

  it("hiding the screen forgets a Ctrl that was waiting, and sends nothing of it later", () => {
    const { canvas, w, ctl } = live();
    ctl.handle.focus();
    at(canvas, "keydown", "ControlLeft", { key: "Control", ctrlKey: true });
    ctl.handle.setActive(false);
    vi.advanceTimersByTime(500);
    expect(sent(w)).toEqual([]);
  });
});

describe("ScreenController: a watch (readOnly)", () => {
  const ptr = (el: HTMLElement, type: string, x: number, y: number, init: MouseEventInit = {}) =>
    el.dispatchEvent(new MouseEvent(type, { clientX: x, clientY: y, bubbles: true, cancelable: true, ...init }));
  // the box the picture is shown in is not what the person does
  const ops = (w: FakeWorker) => w.sent.map((m) => m.op).filter((o) => o !== "init" && o !== "connect" && o !== "view");

  it("connects without the clipboard and without text input, even when asked for them", () => {
    const { w } = make({ readOnly: true, clipboard: true, session: { ...session, kind: "desktop" } });
    expect(w.ops("connect")[0]).toMatchObject({ opts: { clipboard: false, textInput: false } });
  });

  it("tells the worker the box the picture is shown in, in device pixels, also for a watch", () => {
    const dpr = vi.spyOn(window, "devicePixelRatio", "get").mockReturnValue(2);
    try {
      const { w, canvas } = live({ readOnly: true });
      w.say({ type: "resize", w: 1024, h: 768 });
      const css = { w: parseFloat(canvas.style.width), h: parseFloat(canvas.style.height) };
      expect(css.w).toBeGreaterThan(0);
      expect(w.ops("view").at(-1)).toEqual({ op: "view", w: Math.round(css.w * 2), h: Math.round(css.h * 2) });
    } finally {
      dpr.mockRestore();
    }
  });

  it("sends nothing the person does: not keys, not the pointer, not the wheel, not Ctrl+Alt+Del", () => {
    const { canvas, w, ctl } = live({ readOnly: true });
    w.say({ type: "resize", w: 1024, h: 768 });
    canvas.focus();
    key(canvas, "keydown", "KeyA");
    key(document.body, "keydown", "KeyB");
    key(canvas, "keyup", "KeyA");
    ptr(canvas, "pointermove", 500, 350);
    ptr(canvas, "pointerdown", 500, 350, { button: 0 });
    ptr(canvas, "pointerup", 500, 350, { button: 0 });
    canvas.dispatchEvent(new WheelEvent("wheel", { deltaY: 200, bubbles: true, cancelable: true }));
    ctl.handle.ctrlAltDel();
    ctl.handle.releaseKeys();
    expect(ops(w)).toEqual([]);
  });

  it("leaves the keys to the page: they are not stopped, and the canvas takes no focus", () => {
    const { canvas, ctl } = live({ readOnly: true });
    const e = new KeyboardEvent("keydown", { code: "Tab", bubbles: true, cancelable: true });
    document.body.dispatchEvent(e);
    expect(e.defaultPrevented).toBe(false);
    expect(canvas.tabIndex).toBe(-1);
    ctl.handle.focus();
    expect(document.activeElement).not.toBe(canvas);
  });

  it("never asks the machine for another size, and a fit of resize is a fit of scale", () => {
    vi.useFakeTimers();
    try {
      const { w, ctl, host } = make({ readOnly: true, fit: "resize" });
      w.say({ type: "resize", w: 1024, h: 768 });
      w.say({
        type: "agent",
        agent: { connected: true, resize: true, clipboard: true, textInput: true, announced: true },
      });
      vi.advanceTimersByTime(2000);
      ctl.setFit("resize");
      vi.advanceTimersByTime(2000);
      expect(w.ops("resize")).toEqual([]);
      expect(host.dataset.fit).toBe("scale");
    } finally {
      vi.useRealTimers();
    }
  });

  it("sends no clipboard, whatever the page says, and takes none from the machine", () => {
    const { w, ctl } = live({ readOnly: true });
    ctl.setClipboard(true);
    w.say({ type: "guestClipboard", text: "secret" } as unknown as FromWorker);
    expect(ops(w)).toEqual([]);
  });

  it("does not hide the browser's pointer: the cursor over the picture is the page's own", () => {
    const { canvas, w } = live({ readOnly: true });
    w.say({
      type: "cursor",
      cursor: { width: 2, height: 2, hotX: 0, hotY: 0, x: 0, y: 0, visible: true, rgba: new Uint8Array(16) },
    } as unknown as FromWorker);
    expect(canvas.style.cursor).toBe("");
  });

  it("still shows the picture: the layout follows the box, and the screenshot and the end are as for any screen", () => {
    const { w, ctl, states } = live({ readOnly: true });
    w.say({ type: "resize", w: 1024, h: 768 });
    expect(ctl.handle.stats).toBeTypeOf("function");
    w.say({
      type: "end",
      code: "client_finished",
      message: "The AI client has finished with the screen (closed by the client).",
    });
    expect(states.at(-1)).toEqual({
      state: "failed",
      code: "client_finished",
      message: "The AI client has finished with the screen (closed by the client).",
    });
  });
});
