import {
  clipText,
  displaySize,
  MAX_CLIPBOARD_BYTES,
  spiceButton,
  toGuest,
  utf8Offset,
  wantedGuestSize,
  wheelSteps,
} from "./geometry";
import type { AgentState, Cursor, FromWorker, ToWorker } from "./protocol";
import type { ScreenPerf } from "./perf";
import type { PainterChoice } from "./painter";
import { SoundPlayer } from "./audio";
import type {
  ScreenFit,
  ScreenHandle,
  ScreenPicture,
  ScreenProgress,
  ScreenSession,
  ScreenState,
  ScreenStats,
} from "./types";

/** The Picture setting as the SPICE message has it (spice.PictureSharp, PictureBalanced, PictureFast). */
const PICTURE_MODE: Record<ScreenPicture, number> = {
  sharp: 0,
  balanced: 1,
  fast: 2,
};

/** What goes to the guest's inputs channel (the keyboard, the mouse and the text input method). */
/** What a read-only screen never sends: the inputs, the clipboard and the size. */
const WRITE_OPS: ReadonlySet<string> = new Set([
  "key",
  "mouseAbs",
  "mouseRel",
  "mouseButton",
  "wheel",
  "releaseAll",
  "ctrlAltDel",
  "textPreedit",
  "textCommit",
  "resize",
  "setClipboard",
  "clipboardSend",
  "setPicture",
]);
const INPUT_OPS: ReadonlySet<string> = new Set([
  "key",
  "mouseAbs",
  "mouseRel",
  "mouseButton",
  "wheel",
  "releaseAll",
  "ctrlAltDel",
  "textPreedit",
  "textCommit",
]);

export interface ControllerOptions {
  session: ScreenSession;
  clipboard: boolean;
  fit: ScreenFit;
  onState?: (s: ScreenState) => void;
  onNotice?: (message: string) => void;
  /** A notice that was given is not true any more (the guest's agent announced what it can do, after all): it is taken back. Same text as given. */
  onNoticeGone?: (message: string) => void;
  onFocusChange?: (inScreen: boolean) => void;
  onProgress?: (p: ScreenProgress) => void;
  onLeave?: () => void;
  /** The machine has (true) or has no sound device (false): said once, as the connection comes up. */
  onSoundAvailable?: (available: boolean) => void;
  /** Sound ended (the browser can't play it, the machine's channel failed): the switch goes off; the text says why. */
  onSoundEnd?: (message: string) => void;
  /**
   * A watch: the viewer shows what an AI client does on the machine and sends nothing. No key, pointer, wheel, clipboard, text
   * or size reaches the machine, and the screen takes no keyboard focus (keys stay with the page). The daemon drops them as well.
   */
  readOnly?: boolean;
  /** The Picture setting (desktops only). Default balanced. */
  picture?: ScreenPicture;
  /** For tests: makes the worker. */
  createWorker?: () => Worker;
}

/**
 * Which painter the worker uses: nothing is asked of the person, and the default picks WebGL2 where it is on hardware. A
 * developer can force one for a test or a measurement with `?screen-painter=webgl2|2d` or the same in localStorage
 * (`wei.screen-painter`).
 */
export function painterChoice(): PainterChoice {
  let v: string | null = null;
  try {
    v = new URLSearchParams(location.search).get("screen-painter") ?? localStorage.getItem("wei.screen-painter");
  } catch {
    // no storage here: the default
  }
  return v === "webgl2" || v === "2d" ? v : "auto";
}

/**
 * Where a large JPEG picture (video in a desktop) is decoded: `browser` (the default) in the browser's own decoder, off the worker's
 * thread, or `wasm` in the screen client, which is 3 to 4 times slower than the browser's (a 1280x720 picture takes 22 ms in the
 * client). A developer can force `wasm` for a measurement with `?screen-jpeg=wasm` or localStorage `wei.screen-jpeg`.
 */
export function jpegChoice(): "browser" | "wasm" {
  let v: string | null = null;
  try {
    v = new URLSearchParams(location.search).get("screen-jpeg") ?? localStorage.getItem("wei.screen-jpeg");
  } catch {
    // no storage here: the default
  }
  return v === "wasm" ? "wasm" : "browser";
}

const RESIZE_DELAY_MS = 300;
/** How long a guest agent that is connected has to announce what it can do before it is taken not to be able to do what it has not announced. */
const AGENT_GRACE_MS = 3000;
/** How long a connected screen has to show a guest agent before the page says there is none (a guest starts its agent late). */
const NO_AGENT_GRACE_MS = 4000;
/** How long a machine that was asked for a screen size has to take it before the page says it did not. */
const RESIZE_APPLY_MS = 4000;
/**
 * Windows browsers report AltGr as ControlLeft and, in the same instant, AltRight. The Ctrl is made up by the system and must
 * not reach the guest (Ctrl+Alt+Q is not "@"). A ControlLeft is therefore held back for this long, and dropped when AltRight
 * follows within ALTGR_PAIR_MS of it; anything else that follows (a key, a mouse button, the key coming up) sends it first,
 * in order. A person can't press two keys 20 ms apart, so a Ctrl that is really meant is never taken for AltGr.
 */
const ALTGR_WAIT_MS = 40;
const ALTGR_PAIR_MS = 20;

/**
 * One screen: the canvas, the worker that decodes into it, and the keyboard,
 * pointer, clipboard and input-method handling in between. It has no
 * framework in it; ScreenView.tsx is a thin wrapper.
 */
/** What the viewer did with the keyboard focus, kept for a test that wants to know why it lost it (window.__screenFocusLog). */
function trace(...what: unknown[]) {
  const g = globalThis as unknown as { __screenFocusLog?: string[] };
  const log = (g.__screenFocusLog ??= []);
  log.push(
    `${Math.round(performance.now())} ${what.join(" ")} [active: ${document.activeElement?.tagName}.${document.activeElement?.className}]`,
  );
  if (log.length > 300) log.shift();
}

export class ScreenController {
  readonly handle: ScreenHandle;
  private worker?: Worker;
  private guestW = 0;
  private guestH = 0;
  private fit: ScreenFit;
  private clipboardOn: boolean;
  private mouseMode = 2;
  private agent: AgentState = {
    connected: false,
    resize: false,
    clipboard: false,
    textInput: false,
    announced: false,
  };
  private state: ScreenState = { state: "connecting" };
  private ended = false;
  /**
   * Whether the screen is on show. A kept screen is hidden while another tab of the page is shown: it goes on reading its
   * stream and drawing, but takes no key, mouse or clipboard, asks for no size and takes no focus (see setActive).
   */
  private active = true;
  /** Keys, buttons and the like that came before the inputs channel was linked, and were not taken. */
  private droppedInput = 0;
  private held = new Set<string>();
  /** A ControlLeft that went down and is not yet sent: it may be the half of AltGr that the system made up. */
  private pendingCtrl?: { e: KeyboardEvent; timer: number };
  /** The made-up Ctrl of an AltGr that is held: its repeats and its release are not sent either. */
  private fakeCtrl = false;
  private downButtons = new Set<number>();
  private seq = 0;
  private waiting = new Map<number, (v: any) => void>();
  private ro?: ResizeObserver;
  private resizeTimer = 0;
  /** The guest's agent connects first and announces what it can do a moment later: until then, or until this has passed, nothing is said about what it can't. */
  private agentGraceTimer = 0;
  private agentGraceOver = false;
  /** No guest agent has shown itself on the console for NO_AGENT_GRACE_MS since the screen connected: it is taken that there is none. */
  private connectedGraceTimer = 0;
  private connectedGraceOver = false;
  /** A screen size was asked for and the guest has not changed size since. */
  private resizeApplyTimer = 0;
  private askedSize = { w: 0, h: 0 };
  /** The notices that can be taken back, by key, with their text. */
  private raised = new Map<string, string>();
  private lastAsked = "";
  private noticed = new Set<string>();
  private cursorUrl = "";
  private cursor: Cursor | undefined;
  private ime = { enabled: false, composing: false, x: 0, y: 0, w: 0, h: 0 };
  private lastSentClipboard = "";
  private pendingGuestText: string | null = null;
  private chain: Promise<void> = Promise.resolve();
  private syncing = false;
  private pointer: HTMLImageElement;
  private input: HTMLTextAreaElement;
  private cleanups: (() => void)[] = [];
  private soundOn = false;
  private sound?: SoundPlayer;
  private soundAvailable: boolean | undefined;

  constructor(
    readonly host: HTMLElement,
    readonly canvas: HTMLCanvasElement,
    private opts: ControllerOptions,
  ) {
    this.fit = opts.readOnly && opts.fit === "resize" ? "scale" : opts.fit; // a watch never changes the machine's screen
    this.clipboardOn = opts.readOnly ? false : opts.clipboard;
    this.pointer = document.createElement("img");
    this.pointer.className = "screen-pointer";
    this.pointer.alt = "";
    this.input = document.createElement("textarea");
    this.input.className = "screen-ime";
    this.input.setAttribute("aria-hidden", "true");
    this.input.tabIndex = -1;
    this.input.autocomplete = "off";
    host.append(this.pointer, this.input);
    this.handle = {
      ctrlAltDel: () => this.send({ op: "ctrlAltDel" }),
      releaseKeys: () => this.releaseAll(),
      fullscreen: () => this.fullscreen(),
      screenshot: () => this.screenshot(),
      close: () => this.close(),
      stats: (o) => this.stats(o),
      resetPerf: () => this.send({ op: "perfReset" }),
      focus: () => (this.opts.readOnly ? undefined : this.takeKeyboard()),
      setActive: (a) => this.setActive(a),
    };
  }

  // ---- lifecycle ----

  start() {
    this.emit({ state: "connecting" });
    if (
      typeof Worker === "undefined" ||
      typeof WebAssembly === "undefined" ||
      !("transferControlToOffscreen" in this.canvas)
    ) {
      this.fail(
        "unsupported",
        "This browser can't show screens: it needs Web Workers, WebAssembly and OffscreenCanvas.",
      );
      return;
    }
    let off: OffscreenCanvas;
    try {
      this.worker = this.opts.createWorker
        ? this.opts.createWorker()
        : new Worker(new URL("./worker.ts", import.meta.url), {
            type: "module",
          });
      off = this.canvas.transferControlToOffscreen();
    } catch (e) {
      this.fail("load", `The screen client could not be started: ${e instanceof Error ? e.message : e}`);
      return;
    }
    this.worker.onmessage = (ev: MessageEvent<FromWorker>) => this.onMessage(ev.data);
    this.worker.onerror = (ev) => this.fail("load", `The screen client failed: ${ev.message || "unknown error"}`);
    this.send({ op: "init", canvas: off, painter: painterChoice() }, [off]);
    this.send({
      op: "connect",
      opts: {
        url: this.opts.session.url,
        password: this.opts.session.password ?? "",
        clipboard: this.clipboardOn,
        audio: !this.opts.readOnly,
        textInput: this.opts.session.kind === "desktop" && !this.opts.readOnly,
        // only our own desktop server takes the capability (a console's QEMU is not told of it); a watch is served exact
        lossy: this.opts.session.kind === "desktop" && !this.opts.readOnly,
        picture: PICTURE_MODE[this.opts.picture ?? "balanced"],
        jpeg: jpegChoice(),
      },
    });
    this.attach();
    this.watchPixelRatio();
    this.layout();
  }

  /** A window moved to a screen of another density, or zoomed, changes the device pixels of the same box. */
  private watchPixelRatio() {
    if (typeof matchMedia === "undefined") return;
    let mq: MediaQueryList;
    const again = () => {
      mq?.removeEventListener("change", again);
      mq = matchMedia(`(resolution: ${window.devicePixelRatio || 1}dppx)`);
      mq.addEventListener("change", again);
      this.layout();
    };
    mq = matchMedia(`(resolution: ${window.devicePixelRatio || 1}dppx)`);
    mq.addEventListener("change", again);
    this.cleanups.push(() => mq.removeEventListener("change", again));
  }

  destroy() {
    for (const f of this.cleanups.splice(0)) f();
    window.clearTimeout(this.resizeTimer);
    window.clearTimeout(this.agentGraceTimer);
    window.clearTimeout(this.connectedGraceTimer);
    window.clearTimeout(this.resizeApplyTimer);
    this.ro?.disconnect();
    if (!this.ended) {
      this.ended = true;
      this.send({ op: "close" });
    }
    this.sound?.close();
    this.sound = undefined;
    this.worker?.terminate();
    this.worker = undefined;
    this.pointer.remove();
    this.input.remove();
    if (document.fullscreenElement === this.host) void document.exitFullscreen().catch(() => {});
    this.unlockKeyboard();
  }

  /**
   * Whether input can be taken: the session is connected, which is when its inputs channel is linked (it comes after the
   * display channel). Before that, keys and the mouse are not taken at all, and no press is half-sent: one whose down was
   * not sent sends no up, so the guest never sees a release it didn't see the press of. Typing ahead is not queued: it
   * would arrive late, in a place the person has long left.
   */
  private get ready(): boolean {
    return this.state.state === "connected" && !this.ended && this.active;
  }

  private send(m: ToWorker, transfer: Transferable[] = []) {
    if (this.opts.readOnly && WRITE_OPS.has(m.op)) return;
    if (INPUT_OPS.has(m.op) && !this.ready) {
      this.droppedInput++;
      return;
    }
    if (m.op === "textPreedit" || m.op === "textCommit") trace("send", m.op, JSON.stringify("text" in m ? m.text : ""));
    this.worker?.postMessage(m, transfer);
  }

  private emit(s: ScreenState) {
    this.state = s;
    this.opts.onState?.(s);
    if (s.state === "closed" || s.state === "failed") this.reportFocus();
  }

  private notice(key: string, message: string) {
    if (this.noticed.has(key)) return;
    this.noticed.add(key);
    this.opts.onNotice?.(message);
  }

  /** A notice that holds while its reason does: given when the reason is there, taken back when it is not. */
  private keepsNotice(key: string, message: string, reason: boolean) {
    const given = this.raised.get(key);
    if (reason && given === undefined) {
      this.raised.set(key, message);
      this.opts.onNotice?.(message);
    } else if (!reason && given !== undefined) {
      this.raised.delete(key);
      this.opts.onNoticeGone?.(given);
    }
  }

  /**
   * What the guest's agent can't do is said once it is known: the agent is connected before it has announced what it can do, so
   * "it can't" is only true when it has announced, or has had time to (and if it announces later, the notice is taken back).
   */
  private judgeAgent() {
    const known = this.agent.connected && (this.agent.announced || this.agentGraceOver);
    const what = this.opts.session.kind === "desktop" ? "The desktop" : "The guest";
    this.keepsNotice(
      "noresize",
      `${what} can't change its screen size here: the screen is scaled instead.`,
      known && this.fit === "resize" && !this.agent.resize,
    );
    this.keepsNotice(
      "noclip",
      `${what} can't share the clipboard here.`,
      known && this.clipboardOn && !this.agent.clipboard,
    );
    if (this.fit !== "resize" || !this.agent.connected) {
      window.clearTimeout(this.resizeApplyTimer);
      this.keepsNotice("resizeignored", "", false);
    }
    // No agent answers on the console at all (an agent that connects is judged above): the machine has none running, or an old one.
    const none = !this.agent.connected && this.connectedGraceOver;
    const why = "no guest agent answers on its console (the machine's own agent is not running or is too old)";
    this.keepsNotice(
      "noagent-resize",
      `${what === "The desktop" ? what : "This machine"} can't change its screen size: ${why}, so the screen is scaled instead.`,
      none && this.fit === "resize" && !this.opts.readOnly,
    );
    this.keepsNotice(
      "noagent-clip",
      `${what === "The desktop" ? what : "This machine"} can't share the clipboard: ${why}.`,
      none && this.clipboardOn,
    );
  }

  private fail(code: string, message: string) {
    if (this.ended) return;
    this.ended = true;
    this.releaseLocal();
    this.emit({ state: "failed", message, code });
  }

  close() {
    if (this.ended) return;
    this.ended = true;
    this.releaseLocal();
    this.send({ op: "close" });
    this.emit({ state: "closed", reason: "You closed the screen." });
  }

  // ---- props that change ----

  setFit(fit: ScreenFit) {
    if (this.opts.readOnly && fit === "resize") fit = "scale";
    this.fit = fit;
    this.host.dataset.fit = fit;
    this.lastAsked = "";
    this.layout();
    this.scheduleResize();
    this.judgeAgent();
  }

  /** The person's Picture setting; the machine is told at once. */
  setPicture(p: ScreenPicture) {
    if (this.opts.readOnly || p === this.opts.picture) return;
    this.opts.picture = p;
    this.send({ op: "setPicture", mode: PICTURE_MODE[p] });
  }

  setClipboard(on: boolean) {
    if (this.opts.readOnly || on === this.clipboardOn) return;
    this.clipboardOn = on;
    this.send({ op: "setClipboard", on });
    if (on) {
      this.flushGuestText();
      void this.syncFromBrowser();
    } else {
      this.lastSentClipboard = "";
      this.pendingGuestText = null;
    }
    this.judgeAgent();
  }

  // ---- sound ----

  /** The person's Sound switch (off for every new session). The machine is asked for sound only while it is on. */
  setSound(on: boolean) {
    if (this.opts.readOnly || on === this.soundOn) return;
    this.soundOn = on;
    if (on) {
      this.sound ??= new SoundPlayer(
        (m) => {
          this.soundOn = false;
          this.send({ op: "setAudio", on: false });
          this.opts.onSoundEnd?.(m);
        },
        // What the worklet has played, for the tests (a number, never the sound).
        (st) => {
          this.canvas.dataset.soundPlayed = String(st.played);
          this.canvas.dataset.soundReceived = String(st.received);
          this.canvas.dataset.soundUnderruns = String(st.underruns);
          this.canvas.dataset.soundPeak = String(Math.max(Number(this.canvas.dataset.soundPeak ?? 0), st.peak));
          this.canvas.dataset.soundDropped = String(st.dropped);
          this.canvas.dataset.soundBufferedMs = String(Math.round(st.bufferedMs));
          this.canvas.dataset.soundState = this.sound?.stats().state ?? "none";
        },
      );
      this.sound.setVolume(this.soundLevel.volume);
      this.sound.setMuted(this.soundLevel.muted);
      void this.sound.enable();
    } else {
      this.sound?.close();
      this.sound = undefined;
    }
    this.send({ op: "setAudio", on });
  }

  setSoundLevel(volume: number, muted: boolean) {
    this.sound?.setVolume(volume);
    this.sound?.setMuted(muted);
    this.soundLevel = { volume, muted };
  }
  private soundLevel = { volume: 1, muted: false };

  // ---- messages from the worker ----

  private onMessage(m: FromWorker) {
    switch (m.type) {
      case "progress":
        this.opts.onProgress?.({
          loaded: m.loaded,
          total: m.total,
          done: m.done,
        });
        break;
      case "connected":
        if (!this.ended && this.state.state === "connecting") this.emit({ state: "connected" });
        window.clearTimeout(this.connectedGraceTimer);
        this.connectedGraceTimer = window.setTimeout(() => {
          this.connectedGraceOver = true;
          this.judgeAgent();
        }, NO_AGENT_GRACE_MS);
        break;
      case "resize":
        this.guestW = m.w;
        this.guestH = m.h;
        // The guest's size, for whoever needs it without taking a screenshot (which takes the keyboard).
        this.canvas.dataset.guestWidth = String(m.w);
        this.canvas.dataset.guestHeight = String(m.h);
        // The machine took a size (it may be the closest one it has): it can change its screen size.
        window.clearTimeout(this.resizeApplyTimer);
        this.keepsNotice("resizeignored", "", false);
        this.layout();
        break;
      case "cursor":
        this.onCursor(m.cursor);
        break;
      case "mouseMode":
        this.mouseMode = m.mode;
        if (m.mode !== 1 && document.pointerLockElement === this.canvas) document.exitPointerLock();
        this.updatePointer();
        break;
      case "agent":
        this.agent = m.agent;
        this.onAgent();
        break;
      case "clipboard":
        this.onGuestClipboard(m.text);
        break;
      case "cursorRect":
        trace("guest text cursor", m.enabled ? "on" : "off", m.x, m.y);
        this.ime = {
          ...this.ime,
          enabled: m.enabled,
          x: m.x,
          y: m.y,
          w: m.w,
          h: m.h,
        };
        this.placeInput();
        break;
      case "notice":
        this.notice(m.message, m.message);
        break;
      case "audioAvailable":
        this.soundAvailable = m.available;
        this.canvas.dataset.sound = m.available ? "available" : "none";
        this.opts.onSoundAvailable?.(m.available);
        break;
      case "audio":
        if (m.audio.op === "start") this.canvas.dataset.soundOpus = m.audio.opus ? "1" : "0";
        if (this.soundOn) this.sound?.feed(m.audio);
        break;
      case "audioEnd":
        this.soundOn = false;
        this.sound?.close();
        this.sound = undefined;
        this.opts.onSoundEnd?.(m.message);
        break;
      case "log":
        console.debug("[screen]", m.message); // hidden at the default console level; the tests read it
        break;
      case "end":
        this.onEnd(m.code, m.message);
        break;
      case "error":
        this.fail(m.code, m.message);
        break;
      case "stats":
        this.waiting.get(m.id)?.({ stats: m.stats, perf: m.perf });
        this.waiting.delete(m.id);
        break;
      case "screenshot":
        this.waiting.get(m.id)?.(m);
        this.waiting.delete(m.id);
        break;
      case "loaded":
        break;
    }
  }

  private onEnd(code: string, message: string) {
    if (this.ended) return;
    this.ended = true;
    this.releaseLocal();
    if (code === "closed") {
      this.emit({ state: "closed", reason: message || "The session ended." });
      return;
    }
    this.emit({
      state: "failed",
      code,
      message: message || "The connection to the screen was lost.",
    });
  }

  private onAgent() {
    window.clearTimeout(this.agentGraceTimer);
    if (!this.agent.connected) this.agentGraceOver = false;
    else if (!this.agent.announced && !this.agentGraceOver) {
      this.agentGraceTimer = window.setTimeout(() => {
        this.agentGraceOver = true;
        this.judgeAgent();
      }, AGENT_GRACE_MS);
    }
    if (this.fit === "resize") {
      this.lastAsked = "";
      this.scheduleResize();
    }
    this.judgeAgent();
    if (!this.agent.textInput || this.opts.session.kind !== "desktop") this.ime.enabled = false;
    this.placeInput();
  }

  // ---- layout and size ----

  private layout() {
    if (!this.active) return; // hidden: it has no size, and what it was is what it is fitted from again on return
    const box = this.host.getBoundingClientRect();
    const d = displaySize(this.guestW, this.guestH, box.width, box.height, this.fit);
    if (d.w > 0 && d.h > 0) {
      this.canvas.style.width = `${d.w}px`;
      this.canvas.style.height = `${d.h}px`;
    } else {
      // No picture yet: a black box that fills the space. A canvas with no size can't take the keyboard focus,
      // and the person may want to type the moment the screen says it is connected.
      this.canvas.style.width = "100%";
      this.canvas.style.height = "100%";
    }
    this.sendView(d.w, d.h);
    this.updatePointer();
    this.placeInput();
  }

  private viewKey = "";
  /** Tells the worker the box the picture is shown in, in device pixels: a GPU painter scales into exactly that. */
  private sendView(cssW: number, cssH: number) {
    if (cssW <= 0 || cssH <= 0) return;
    const dpr = window.devicePixelRatio || 1;
    const w = Math.max(1, Math.round(cssW * dpr));
    const h = Math.max(1, Math.round(cssH * dpr));
    const key = `${w}x${h}`;
    if (key === this.viewKey) return;
    this.viewKey = key;
    this.send({ op: "view", w, h });
  }

  private scheduleResize() {
    window.clearTimeout(this.resizeTimer);
    if (this.fit !== "resize" || this.ended || !this.active) return;
    this.resizeTimer = window.setTimeout(() => this.askResize(), RESIZE_DELAY_MS);
  }

  private askResize() {
    if (this.fit !== "resize" || this.ended || !this.active || !this.agent.resize) return;
    const box = this.host.getBoundingClientRect();
    if (box.width < 1 || box.height < 1) return;
    // A dimension under the smallest size a guest takes is asked for at that size (wantedGuestSize); what comes is scaled to the box.
    const want = wantedGuestSize(box.width, box.height);
    const key = `${want.w}x${want.h}`;
    if (key === this.lastAsked || (want.w === this.guestW && want.h === this.guestH)) return;
    this.lastAsked = key;
    this.send({ op: "resize", w: want.w, h: want.h });
    // A machine that takes the request changes its size, to that or to the closest one it has. One that does not within a few seconds is said not to.
    this.askedSize = want;
    window.clearTimeout(this.resizeApplyTimer);
    this.resizeApplyTimer = window.setTimeout(() => {
      if (this.ended || this.fit !== "resize") return;
      const what = this.opts.session.kind === "desktop" ? "The desktop" : "This machine";
      this.keepsNotice(
        "resizeignored",
        `${what} can't change its screen size: it did not take ${this.askedSize.w}x${this.askedSize.h} (it is still ${this.guestW}x${this.guestH}), so the screen is scaled instead.`,
        true,
      );
    }, RESIZE_APPLY_MS);
  }

  // ---- the guest's pointer ----

  private onCursor(c: Cursor) {
    this.cursor = c;
    if (c.rgba && c.width > 0 && c.height > 0 && c.width * c.height * 4 === c.rgba.byteLength) {
      const tmp = document.createElement("canvas");
      tmp.width = c.width;
      tmp.height = c.height;
      const g = tmp.getContext("2d");
      g?.putImageData(new ImageData(new Uint8ClampedArray(c.rgba), c.width, c.height), 0, 0);
      this.cursorUrl = tmp.toDataURL();
      this.pointer.src = this.cursorUrl;
    }
    this.updatePointer();
  }

  private updatePointer() {
    // A watch is not the person's pointer on the machine: the browser's own pointer stays over the picture.
    if (this.opts.readOnly) return;
    const c = this.cursor;
    const locked = document.pointerLockElement === this.canvas;
    if (!c || !c.visible) {
      this.canvas.style.cursor = this.mouseMode === 1 || !c ? "default" : "none";
      this.pointer.style.display = "none";
      return;
    }
    // Browsers ignore CSS cursors larger than 128 pixels.
    const usable = this.cursorUrl !== "" && c.width <= 128 && c.height <= 128;
    this.canvas.style.cursor = usable ? `url(${this.cursorUrl}) ${c.hotX} ${c.hotY}, default` : "default";
    if (locked || this.mouseMode === 1) {
      // The browser's pointer is hidden by pointer lock (or the guest, not the browser, decides where it is): draw it.
      const r = this.canvas.getBoundingClientRect();
      const h = this.host.getBoundingClientRect();
      const sx = this.guestW ? r.width / this.guestW : 1;
      const sy = this.guestH ? r.height / this.guestH : 1;
      this.pointer.style.display = this.cursorUrl ? "block" : "none";
      this.pointer.style.width = `${c.width * sx}px`;
      this.pointer.style.height = `${c.height * sy}px`;
      this.pointer.style.transform = `translate(${r.left - h.left + (c.x - c.hotX) * sx}px, ${r.top - h.top + (c.y - c.hotY) * sy}px)`;
      if (locked) this.canvas.style.cursor = "none";
    } else {
      this.pointer.style.display = "none";
    }
  }

  // ---- input ----

  private on(el: HTMLElement | Document | Window, type: string, fn: (e: any) => void, opts?: AddEventListenerOptions) {
    el.addEventListener(type, fn, opts);
    this.cleanups.push(() => el.removeEventListener(type, fn, opts));
  }

  private attach() {
    const c = this.canvas;
    this.host.dataset.fit = this.fit;
    if (this.opts.readOnly) {
      // A view: nothing is taken from the person. The keys stay with the page, the pointer over the picture is the page's own,
      // and the screen takes no focus. Only what a viewer does without input is kept: the layout and the full screen.
      c.tabIndex = -1;
      this.on(c, "contextmenu", (e: Event) => e.preventDefault());
      this.ro = new ResizeObserver(() => this.layout());
      this.ro.observe(this.host);
      this.cleanups.push(() => this.ro?.disconnect());
      this.on(document, "fullscreenchange", () => this.layout());
      this.layout();
      return;
    }
    c.tabIndex = 0;
    // On the document, not the host: a key typed while the focus is on the body (it fell there a moment ago) belongs to the
    // screen too, as long as the person has not left it (see guardFocus).
    this.on(document, "keydown", (e: KeyboardEvent) => this.onKeyEvent(e, true), { capture: true });
    this.on(document, "keyup", (e: KeyboardEvent) => this.onKeyEvent(e, false), { capture: true });
    this.on(c, "pointermove", (e: PointerEvent) => this.onPointerMove(e));
    this.on(c, "pointerdown", (e: PointerEvent) => this.onPointerDown(e));
    this.on(c, "pointerup", (e: PointerEvent) => this.onPointerUp(e));
    this.on(c, "pointercancel", () => this.releaseButtons());
    this.on(c, "contextmenu", (e: Event) => e.preventDefault());
    this.on(c, "wheel", (e: WheelEvent) => this.onWheel(e), { passive: false });
    this.on(c, "focus", () => {
      trace("canvas focus");
      this.reportFocus();
      // A text field of the guest that asked for the input method before the screen had the focus gets it now. Not in
      // this event: moving the focus again from inside a focus event is something Chromium sometimes undoes a frame
      // later, and the keys would go nowhere.
      window.setTimeout(() => this.placeInput(), 0);
      if (this.clipboardOn) void this.syncFromBrowser();
      this.flushGuestText();
    });
    this.on(c, "blur", () => {
      trace("canvas blur");
      this.onBlur();
      queueMicrotask(() => this.reportFocus());
    });
    this.on(this.input, "focus", () => {
      trace("input focus");
      this.reportFocus();
    });
    this.on(this.input, "blur", () => {
      trace("input blur");
      queueMicrotask(() => this.reportFocus());
    });
    this.on(window, "blur", () => {
      this.releaseAll();
      this.reportFocus();
    });
    this.on(window, "focus", () => this.reportFocus());
    this.guardFocus();
    this.on(document, "visibilitychange", () => this.reportFocus());
    // A window can get or lose the focus without saying so to the page (a browser's own chrome, another
    // window); this is the net under the events, and costs a comparison.
    const net = window.setInterval(() => this.reportFocus(), 1000);
    this.cleanups.push(() => window.clearInterval(net));
    this.reportFocus();
    this.on(document, "visibilitychange", () => document.hidden && this.releaseAll());
    this.on(document, "pointerlockchange", () => {
      this.reportFocus();
      if (document.pointerLockElement !== this.canvas) this.releaseAll();
      this.updatePointer();
    });
    this.on(document, "fullscreenchange", () => {
      if (document.fullscreenElement !== this.host) {
        this.unlockKeyboard();
        this.releaseAll();
      }
      this.layout();
    });
    this.on(this.input, "compositionstart", () => {
      trace("compositionstart");
      this.ime.composing = true;
    });
    this.on(this.input, "compositionupdate", (e: CompositionEvent) => {
      trace("compositionupdate", JSON.stringify(e.data));
      this.onComposition(e.data ?? "");
    });
    this.on(this.input, "compositionend", (e: CompositionEvent) => {
      trace("compositionend", JSON.stringify(e.data));
      this.onCompositionEnd(e.data ?? "");
    });
    this.on(this.input, "beforeinput", (e: Event) =>
      trace("beforeinput", (e as InputEvent).inputType, JSON.stringify((e as InputEvent).data)),
    );
    this.on(this.input, "blur", () => {
      if (this.ime.composing) this.onCompositionEnd("");
    });
    this.ro = new ResizeObserver(() => {
      this.layout();
      this.scheduleResize();
    });
    this.ro.observe(this.host);
    this.cleanups.push(() => this.ro?.disconnect());
  }

  private reportedFocus: boolean | undefined;
  /** Tells the page whether keys go to the machine, when that changed. */
  private reportFocus() {
    const now = this.active && document.hasFocus() && this.focused() && !this.ended;
    if (now === this.reportedFocus) return;
    this.reportedFocus = now;
    trace("focus", now, "document focus", document.hasFocus());
    this.opts.onFocusChange?.(now);
  }

  private focused(): boolean {
    const a = document.activeElement;
    return a === this.canvas || a === this.input || document.pointerLockElement === this.canvas;
  }

  /**
   * One rule for the keyboard: from the moment the person has asked for it to be in the screen (it was opened, the
   * canvas was clicked, "Type in the screen" was pressed: `hold`) until they leave it (the leave keys, a click or a
   * move of the focus to something else on the page, a dialog), the screen holds the focus, and takes it back if it
   * falls to the body. Nothing else is needed to tell a lost focus from a left one, since leaving is always an
   * event the page can see: a click elsewhere (pointerdown before the focus moves), or a focus that moves to
   * another element (relatedTarget). The browser also drops a focus now and then without a reason.
   */
  private guardFocus() {
    this.on(
      document,
      "pointerdown",
      (e: Event) => {
        const outside = !this.host.contains(e.target as Node);
        trace("pointerdown", outside ? "elsewhere" : "in the screen");
        if (outside) this.hold = false;
      },
      { capture: true },
    );
    this.on(
      document,
      "focusout",
      (e: FocusEvent) => {
        const t = e.target;
        if (t !== this.canvas && t !== this.input) return;
        if (e.relatedTarget && e.relatedTarget !== this.canvas && e.relatedTarget !== this.input) this.hold = false;
        else if (!e.relatedTarget) {
          // As soon as this event is over, not a task later: a key typed in between would find the body. (Chromium
          // sometimes undoes a focus moved from inside a focus event, so the timer is the net, and a key that comes
          // anyway is taken by onKeyEvent.)
          queueMicrotask(() => this.holdFocus());
          window.setTimeout(() => this.holdFocus(), 0);
        }
      },
      { capture: true },
    );
    this.on(window, "focus", () => window.setTimeout(() => this.holdFocus(), 0));
    const net = window.setInterval(() => this.holdFocus(), 250);
    this.cleanups.push(() => window.clearInterval(net));
  }

  /**
   * Shows or hides the screen (a kept screen while another tab is shown). Hidden: every held key and button is released
   * first (modifiers too), a composition in progress is ended, the focus and full screen and pointer lock are let go,
   * and from then on no key, mouse, paste, size request or focus move comes from here. The stream is still read and the
   * picture still drawn, so it is there on return, where the screen is fitted to its box again.
   */
  private setActive(on: boolean) {
    if (on === this.active || this.ended) {
      this.active = on;
      return;
    }
    if (!on) {
      this.releaseAll(); // while still active: the release must reach the machine
      if (this.ime.composing) this.onCompositionEnd("");
      this.hold = false;
      window.clearTimeout(this.resizeTimer);
      if (document.fullscreenElement === this.host) void document.exitFullscreen?.();
      if (document.pointerLockElement === this.canvas) document.exitPointerLock();
      const a = document.activeElement;
      if (a === this.canvas || a === this.input) (a as HTMLElement).blur();
      this.active = false;
      this.reportFocus();
      return;
    }
    this.active = true;
    this.layout();
    this.scheduleResize();
    this.flushGuestText();
    this.reportFocus();
  }

  /** The person asked for the keyboard to be here: from now on it is kept here (see guardFocus). */
  private takeKeyboard() {
    if (!this.active) return; // a screen that is not on show never takes the focus, whoever asks
    this.hold = true;
    this.canvas.focus({ preventScroll: true });
  }

  private hold = false;
  private holds: number[] = [];

  private holdFocus() {
    if (!this.hold || this.ended || !document.hasFocus()) return;
    const a = document.activeElement;
    if (a && a !== document.body) return; // somewhere: the screen's own elements or another element the person went to
    const now = performance.now();
    while (this.holds.length && now - this.holds[0]! > 1000) this.holds.shift();
    if (this.holds.length >= 20) {
      this.hold = false; // something keeps taking it away: this is a fight, and it is not ours to win
      return;
    }
    this.holds.push(now);
    trace("the focus was on the body: taken back");
    this.canvas.focus({ preventScroll: true });
  }

  /**
   * Keys of the document. Those that go to the screen's own elements are the screen's. So are those that find the focus on
   * the body while the person still holds the keyboard here (the focus fell for no reason, and is taken back in a moment):
   * the screen takes the focus back and the key with it. Not after the person left (`hold` is off then: the leave keys, a
   * click or Tab elsewhere, a dialog), and never while another element has the focus or a dialog is open.
   */
  private onKeyEvent(e: KeyboardEvent, down: boolean) {
    if (!this.active) return;
    const t = e.target as Node | null;
    if (!t || !this.host.contains(t)) {
      if (!this.keyIsLoose(e)) {
        // Not ours. Except the release of a key that was sent: it goes out wherever the key comes up.
        if (!down && !this.ended && this.held.delete(e.code)) this.send({ op: "key", code: e.code, down: false });
        return;
      }
      trace("key on the body while the screen holds the keyboard: focus taken back");
      this.canvas.focus({ preventScroll: true });
      // The canvas may not be able to take the focus right now (it is out of the page for a moment, or hidden): the key
      // is the screen's all the same, and is sent; the focus follows when it can.
      this.onKey(e, down, true);
      return;
    }
    this.onKey(e, down);
  }

  /** A key that went to the body: the focus is nowhere, the document has it, and the screen is the one that holds it. */
  private keyIsLoose(e: KeyboardEvent): boolean {
    if (!this.hold || this.ended || !document.hasFocus()) return false;
    const a = document.activeElement;
    if (a && a !== document.body) return false;
    if (e.target !== document.body && e.target !== document.documentElement) return false;
    return !document.querySelector('dialog[open], [role="dialog"], [aria-modal="true"]');
  }

  private onKey(e: KeyboardEvent, down: boolean, loose = false) {
    if (this.ended || !this.active) return;
    if (!loose && !this.focused()) {
      // A key that went down in the screen and is let go while the focus is on something else inside it (the focus
      // moves between the canvas and the text input, and to the toolbar) must still be released: a key left held here
      // would make the next press of it look like a repeat.
      if (!down && this.held.delete(e.code)) this.send({ op: "key", code: e.code, down: false });
      return;
    }
    if (this.opts.onLeave && e.code === "Escape" && e.shiftKey) {
      // The way out of the screen, for pages that want one: not sent, and nothing is left held.
      e.preventDefault();
      e.stopPropagation();
      if (down && !e.repeat) {
        this.hold = false;
        this.releaseAll();
        this.canvas.blur();
        this.input.blur();
        this.opts.onLeave();
      }
      return;
    }
    // Keys that belong to an input method are not for the guest.
    if (e.isComposing || e.keyCode === 229 || this.ime.composing) return;
    if (e.code === "" || e.code === "Unidentified") return;
    e.preventDefault();
    e.stopPropagation();
    if (!this.ready) {
      // Still connecting (or over): not taken, and not counted as held, so its release is not sent either.
      this.droppedInput++;
      return;
    }
    if (e.code === "ControlLeft") {
      if (down) {
        if (this.fakeCtrl) return; // a repeat of the Ctrl that AltGr made up
        if (!e.repeat && !this.held.has("ControlLeft") && !this.pendingCtrl) {
          const timer = window.setTimeout(() => this.flushCtrl(), ALTGR_WAIT_MS);
          this.pendingCtrl = { e, timer };
          return;
        }
      } else if (this.fakeCtrl) {
        this.fakeCtrl = false;
        return;
      } else this.flushCtrl(); // a tap: the press goes first
    } else if (
      e.code === "AltRight" &&
      down &&
      this.pendingCtrl &&
      e.timeStamp - this.pendingCtrl.e.timeStamp <= ALTGR_PAIR_MS
    ) {
      window.clearTimeout(this.pendingCtrl.timer);
      this.pendingCtrl = undefined;
      this.fakeCtrl = true;
    } else this.flushCtrl();
    this.pass(e, down);
  }

  /** The held back ControlLeft was meant: it is sent now. */
  private flushCtrl() {
    const p = this.pendingCtrl;
    if (!p) return;
    window.clearTimeout(p.timer);
    this.pendingCtrl = undefined;
    if (this.ready) this.pass(p.e, true);
  }

  private dropPendingCtrl() {
    if (this.pendingCtrl) window.clearTimeout(this.pendingCtrl.timer);
    this.pendingCtrl = undefined;
    this.fakeCtrl = false;
  }

  /** Sends a key, in order with the clipboard. */
  private pass(e: KeyboardEvent, down: boolean) {
    if (down) {
      if (this.held.has(e.code)) {
        // The guest repeats held keys itself, so a repeat is dropped. A press that is not a repeat while the key is
        // still counted as held means its release never arrived: let go of it first, or this press would be lost.
        if (e.repeat) return;
        this.send({ op: "key", code: e.code, down: false });
      }
      this.held.add(e.code);
    } else if (!this.held.delete(e.code)) return; // its press was not sent (released by releaseAll, or never taken)
    const paste = down && this.clipboardOn && e.code === "KeyV" && (e.ctrlKey || e.metaKey) && this.agent.clipboard;
    if (paste) {
      // The browser's clipboard must reach the guest before it sees the key.
      this.chain = this.chain
        .then(() => this.syncFromBrowser())
        .then(() => this.send({ op: "key", code: e.code, down }));
      return;
    }
    if (this.syncing) this.chain = this.chain.then(() => this.send({ op: "key", code: e.code, down }));
    else this.send({ op: "key", code: e.code, down });
  }

  private onBlur() {
    // Focus moving to the hidden text input is not leaving the screen.
    queueMicrotask(() => {
      if (document.activeElement === this.input) return;
      this.releaseAll();
    });
  }

  releaseAll() {
    this.dropPendingCtrl();
    this.held.clear();
    this.downButtons.clear();
    this.send({ op: "releaseAll" });
  }

  private releaseButtons() {
    for (const b of this.downButtons) this.send({ op: "mouseButton", button: b, down: false });
    this.downButtons.clear();
  }

  private releaseLocal() {
    this.dropPendingCtrl();
    this.held.clear();
    this.downButtons.clear();
    if (document.pointerLockElement === this.canvas) document.exitPointerLock();
  }

  private guestPoint(e: PointerEvent): [number, number] {
    return toGuest(e.clientX, e.clientY, this.canvas.getBoundingClientRect(), this.guestW, this.guestH);
  }

  private onPointerMove(e: PointerEvent) {
    if (this.ended || this.guestW === 0) return;
    if (this.mouseMode === 1) {
      if (document.pointerLockElement === this.canvas) this.send({ op: "mouseRel", dx: e.movementX, dy: e.movementY });
      return;
    }
    const [x, y] = this.guestPoint(e);
    this.send({ op: "mouseAbs", x, y });
  }

  private onPointerDown(e: PointerEvent) {
    if (this.ended) return;
    this.hold = true;
    this.canvas.focus();
    this.flushCtrl(); // a Ctrl held for a click is sent before the button
    this.flushGuestText();
    if (this.mouseMode === 1 && document.pointerLockElement !== this.canvas) {
      // Relative pointer: the first click captures the pointer; it isn't sent.
      void Promise.resolve(this.canvas.requestPointerLock?.()).catch(() => {});
      e.preventDefault();
      return;
    }
    if (this.mouseMode !== 1) {
      const [x, y] = this.guestPoint(e);
      this.send({ op: "mouseAbs", x, y });
    }
    try {
      this.canvas.setPointerCapture(e.pointerId);
    } catch {
      // not allowed while the pointer is locked
    }
    const b = spiceButton(e.button);
    if (b && this.ready) {
      this.downButtons.add(b);
      this.send({ op: "mouseButton", button: b, down: true });
    }
    e.preventDefault();
  }

  private onPointerUp(e: PointerEvent) {
    const b = spiceButton(e.button);
    if (b && this.downButtons.delete(b)) this.send({ op: "mouseButton", button: b, down: false });
    e.preventDefault();
  }

  private onWheel(e: WheelEvent) {
    e.preventDefault();
    if (this.ended) return;
    const steps = wheelSteps(e.deltaY, e.deltaMode);
    if (steps) this.send({ op: "wheel", steps });
  }

  // ---- full screen, screenshot, stats ----

  async fullscreen() {
    await this.host.requestFullscreen();
    // With the keyboard locked, Esc, Alt+Tab and the Windows key go to the guest (where the browser allows).
    const kb = (navigator as any).keyboard;
    if (kb?.lock) await kb.lock().catch(() => {});
    this.canvas.focus();
  }

  private unlockKeyboard() {
    (navigator as any).keyboard?.unlock?.();
  }

  private rpc<T>(m: (id: number) => ToWorker): Promise<T> {
    const id = ++this.seq;
    return new Promise<T>((resolve, reject) => {
      if (!this.worker) return reject(new Error("The screen is closed."));
      this.waiting.set(id, resolve);
      this.send(m(id));
    });
  }

  async screenshot(): Promise<Blob> {
    const r = await this.rpc<{ blob: Blob | null; error?: string }>((id) => ({
      op: "screenshot",
      id,
    }));
    if (!r.blob) throw new Error(r.error ?? "The screenshot failed.");
    return r.blob;
  }

  async stats(o?: { timing?: boolean }): Promise<ScreenStats> {
    const r = await this.rpc<{
      stats: Record<string, number>;
      perf?: ScreenPerf;
    }>((id) => ({
      op: "stats",
      id,
      timing: o?.timing,
    }));
    const s = r.stats;
    return {
      ...s,
      perf: r.perf,
      width: s.width ?? 0,
      height: s.height ?? 0,
      bytesIn: s.bytesIn ?? 0,
      bytesOut: s.bytesOut ?? 0,
      draws: s.draws ?? 0,
      unsupportedDraw: s.unsupportedDraw ?? 0,
      decodeErrors: s.decodeErrors ?? 0,
      mouseMode: s.mouseMode ?? 0,
      agent: !!s.agent,
      canResize: !!s.canResize,
      canClipboard: !!s.canClipboard,
      canTextInput: !!s.canTextInput,
      pressedKeys: s.pressedKeys ?? 0,
      inputErrors: s.inputErrors ?? 0,
      droppedInput: this.droppedInput,
      sound: this.soundOn ? 1 : 0,
      soundAvailable: this.soundAvailable === undefined ? -1 : this.soundAvailable ? 1 : 0,
      soundReceived: this.sound?.stats().received ?? 0,
      soundPlayed: this.sound?.stats().played ?? 0,
      soundDropped: this.sound?.stats().dropped ?? 0,
      soundUnderruns: this.sound?.stats().underruns ?? 0,
      soundBufferedMs: this.sound?.stats().bufferedMs ?? 0,
    };
  }

  // ---- clipboard ----

  /** Offers the browser's clipboard text to the guest, if it changed. Needs a user gesture and the browser's permission. */
  private async syncFromBrowser() {
    if (!this.active || !this.clipboardOn || !this.agent.clipboard || !navigator.clipboard?.readText) return;
    this.syncing = true;
    try {
      const text = await Promise.race([
        navigator.clipboard.readText(),
        new Promise<string>((_, no) => setTimeout(() => no(new Error("timeout")), 400)),
      ]);
      if (text === this.lastSentClipboard || new TextEncoder().encode(text).length > MAX_CLIPBOARD_BYTES) {
        if (text !== this.lastSentClipboard)
          this.notice("bigclip", "The clipboard is too large to share with the guest (1 MiB at most).");
        return;
      }
      this.lastSentClipboard = text;
      this.send({ op: "clipboardSend", text });
    } catch {
      // Not allowed, or the clipboard holds no text: nothing to share.
    } finally {
      this.syncing = false;
    }
  }

  private onGuestClipboard(text: string) {
    if (!this.clipboardOn) return;
    this.lastSentClipboard = text; // what the guest just gave us must not go straight back
    this.pendingGuestText = text;
    this.flushGuestText();
  }

  /** Writes the guest's text to the browser's clipboard; browsers only allow it while the page has focus, so it retries on the next click or focus. */
  private flushGuestText() {
    const text = this.pendingGuestText;
    // Not while hidden: the person is somewhere else, and the clipboard is theirs. The text waits for the way back.
    if (text === null || !this.active || !navigator.clipboard?.writeText) return;
    navigator.clipboard.writeText(text).then(
      () => {
        if (this.pendingGuestText === text) this.pendingGuestText = null;
      },
      () => {},
    );
  }

  // ---- input methods (desktop screens) ----

  private imeActive(): boolean {
    return this.opts.session.kind === "desktop" && this.agent.textInput && this.ime.enabled && !this.ended;
  }

  private imeWasOn = false;

  private placeInput() {
    const on = this.imeActive();
    const el = this.input;
    if (on !== this.imeWasOn) {
      this.imeWasOn = on;
      trace("input method", on ? "on" : "off");
    }
    if (!on) {
      if (el.style.display !== "none" && el.style.display !== "") {
        const wasFocused = document.activeElement === el;
        el.style.display = "none";
        el.value = "";
        trace("input hidden, it had the focus:", wasFocused);
        if (wasFocused && this.active) this.canvas.focus();
      }
      return;
    }
    const r = this.canvas.getBoundingClientRect();
    const h = this.host.getBoundingClientRect();
    const sx = this.guestW ? r.width / this.guestW : 1;
    const sy = this.guestH ? r.height / this.guestH : 1;
    el.style.display = "block";
    el.style.left = `${r.left - h.left + this.ime.x * sx}px`;
    el.style.top = `${r.top - h.top + this.ime.y * sy}px`;
    el.style.height = `${Math.max(8, this.ime.h * sy)}px`;
    el.style.fontSize = `${Math.max(8, this.ime.h * sy * 0.8)}px`;
    // Take the keyboard only if the screen already has it: never pull focus from elsewhere on the page.
    if (this.focused() && document.activeElement !== el) el.focus({ preventScroll: true });
  }

  private onComposition(text: string) {
    this.ime.composing = true;
    const t = clipText(text);
    const end = utf8Offset(t, t.length);
    this.send({ op: "textPreedit", begin: end, end, text: t });
  }

  private onCompositionEnd(text: string) {
    const wasComposing = this.ime.composing;
    this.ime.composing = false;
    if (!wasComposing) {
      trace("composition ended that was not one", JSON.stringify(text));
      return;
    }
    this.send({ op: "textPreedit", begin: -1, end: -1, text: "" });
    const t = clipText(text);
    if (t) this.send({ op: "textCommit", text: t });
    this.input.value = "";
  }
}
