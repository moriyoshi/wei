/** What the page gets from the daemon when it opens a screen (POST .../screens). */
export interface ScreenSession {
  /** The channel URL with its ticket, `.../screens/{id}/channel?ticket=...`. May be relative to the page. */
  url: string;
  /** The SPICE password. The daemon sends none: leave it out or "". */
  password?: string;
  kind: "console" | "desktop";
}

import type { ArrivalPerf, ScreenPerf } from "./perf";
export type { ArrivalPerf, ScreenPerf };

export type ScreenFit = "scale" | "resize" | "none";

/**
 * How the picture of a desktop is sent: `sharp` never lossy; `balanced` sends areas that change like a photograph (video,
 * games) as JPEG and makes them exact once they are still; `fast` does the same sooner and at a lower quality.
 */
export type ScreenPicture = "sharp" | "balanced" | "fast";
export const SCREEN_PICTURES: readonly ScreenPicture[] = ["sharp", "balanced", "fast"];

/** `failed.code` is one of: password, refused, network, protocol, load, unsupported. */
export type ScreenState =
  | { state: "connecting" }
  | { state: "connected" }
  | { state: "closed"; reason: string }
  | { state: "failed"; message: string; code: string };

export interface ScreenStats {
  width: number;
  height: number;
  bytesIn: number;
  bytesOut: number;
  draws: number;
  /** Draw operations that were refused because this viewer can't draw them. */
  unsupportedDraw: number;
  decodeErrors: number;
  /** 1 relative (the guest draws the pointer), 2 absolute. */
  mouseMode: number;
  agent: boolean;
  /** The guest agent can resize the display. */
  canResize: boolean;
  canClipboard: boolean;
  canTextInput: boolean;
  /** Keys the guest currently believes are held down. */
  pressedKeys: number;
  /** Input that the client could not send (counted by the worker; the log and the notice say nothing of what it was). */
  inputErrors: number;
  /** Input that came before the screen was connected and was not taken. */
  droppedInput: number;
  /** What it costs to show the picture (the Performance panel). */
  perf?: ScreenPerf;
  [counter: string]: number | boolean | ScreenPerf | undefined;
}

export interface ScreenHandle {
  /** Sends Ctrl+Alt+Delete. */
  ctrlAltDel(): void;
  /** Releases every key and mouse button the guest thinks is held. */
  releaseKeys(): void;
  /** Shows the screen full screen, and locks the keyboard where the browser can (so Esc, Alt+Tab and the like reach the guest). */
  fullscreen(): Promise<void>;
  /** The current picture as a PNG. */
  screenshot(): Promise<Blob>;
  /** Ends the session. The component then reports `closed`. */
  close(): void;
  /** The counters. `timing` asks the viewer to time what arrives on the display channel (`perf.arrival`): it is on for a few seconds after each such request, and off otherwise. */
  stats(o?: { timing?: boolean }): Promise<ScreenStats>;
  /** Starts the performance numbers (`stats().perf`) over. */
  resetPerf(): void;
  /** Moves the keyboard focus to the screen. */
  focus(): void;
  /** Hides or shows a kept screen: hidden, it takes no input, size request or focus, and goes on reading and drawing. */
  setActive(active: boolean): void;
}

/** The key chord that leaves the screen when the page asks for it (`onLeave`), for showing in the page's help text. */
export const LEAVE_KEYS = "Shift+Escape";

/** How much of the screen client (the WebAssembly) has been fetched. `total` is 0 when it isn't known (a compressed response). */
export interface ScreenProgress {
  loaded: number;
  total: number;
  /** The client is loaded and running. */
  done: boolean;
}

export interface ScreenViewProps {
  session: ScreenSession;
  /** Share the text clipboard with the guest. Off by default; the guest agent must support it. */
  clipboard?: boolean;
  /** The Picture setting (desktops only; a console's server sends no JPEG). Default balanced. */
  picture?: ScreenPicture;
  /** `scale` fits the picture into the box; `resize` asks the guest for the size of the box (falls back to scale when the guest can't); `none` shows it 1:1. */
  fit?: ScreenFit;
  onState?: (s: ScreenState) => void;
  /** Warnings worth showing: what the guest can't do (resize, clipboard), pictures this viewer can't draw. */
  onNotice?: (message: string) => void;
  /** A notice that was given is not true any more: it is taken back. */
  onNoticeGone?: (message: string) => void;
  /**
   * Whether keys go to the machine: true while the screen has the keyboard focus in a window that has it, false
   * otherwise. Called on every change, and once with the first value.
   */
  onFocusChange?: (inScreen: boolean) => void;
  /** Fetching the screen client (about 1.2 MB compressed): called as it arrives, last with `done`. */
  onProgress?: (p: ScreenProgress) => void;
  /**
   * Keys go to the machine while the screen has the focus, Tab and Escape included, so the page needs a way out.
   * When this is given, `LEAVE_KEYS` (Shift+Escape) is not sent to the machine: the viewer lets go of the focus
   * and every held key, and calls this.
   */
  onLeave?: () => void;
  /** A watch: shows the screen and sends nothing (no key, pointer, clipboard or size), and never takes the keyboard focus. */
  readOnly?: boolean;
  /** Play the machine's sound: off by default, and off again in every new session. The page that turns it on does it from the person's press. */
  sound?: boolean;
  /** 0 to 1, and muted: the person's own, kept by the page. */
  soundVolume?: number;
  soundMuted?: boolean;
  /** The machine has (true) or has no (false) sound device. */
  onSoundAvailable?: (available: boolean) => void;
  /** Sound stopped by itself (the browser or the machine could not go on): `sound` should be turned off; the text says why. */
  onSoundEnd?: (message: string) => void;
  /** False while the screen is kept out of sight (another tab is shown). Default true. */
  active?: boolean;
  ref?: (h: ScreenHandle) => void;
}
