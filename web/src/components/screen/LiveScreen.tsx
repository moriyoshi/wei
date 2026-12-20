import { createEffect, createSignal, For, on, onCleanup, Show, Suspense } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { ApiError, describeError, fieldError } from "../../api/client";
import { keys } from "../../api/keys";
import {
  channelURL,
  closeScreen,
  closeScreenOnExit,
  setDesktopKeymap,
  stopDesktop,
  typeSignInPassword,
} from "../../api/screens";
import type { ScreenInfo, ScreenKind, ScreenSessionInfo } from "../../api/types";
import {
  LEAVE_KEYS,
  ScreenView,
  type ScreenFit,
  type ScreenPicture,
  type ScreenHandle,
  type ScreenProgress,
  type ScreenState,
} from "../../screen";
import { cleanText, KIND_LABEL, lacksDBus, screenHasWindows, screenshotName } from "../../lib/screen";
import { saveBlob } from "../../lib/download";
import { clipboardReadText } from "../../lib/ai";
import type { Note } from "../../lib/windows";
import { toast } from "../../lib/toasts";
import { layoutName, rememberPick } from "../../lib/layouts";
import { useKeyboardLayouts } from "../../api/queries";
import { KeyboardLayoutPicker } from "./KeyboardLayoutPicker";
import {
  IconCamera,
  IconClipboard,
  IconFullscreen,
  IconKeyboard,
  IconSound,
  IconSoundOff,
  IconSpinner,
} from "../icons";
import { ConfirmDialog } from "../Modal";
import { DBusNotice, RestartNotice } from "./DesktopNotes";
import { AppLauncher, RunCommand } from "./AppLauncher";
import { NoteView, WindowSwitcher } from "./WindowSwitcher";
import { PerfButton, PerfPanel } from "./PerfPanel";
import { count } from "../../lib/words";

/** The choices of a session that a reconnect by the page keeps. */
export interface Resume {
  fit: ScreenFit;
  clipboard: boolean;
}

export interface Ended {
  state: "closed" | "failed";
  /** Already cleaned: it comes from the daemon or the guest. */
  text: string;
  code?: string;
  /** The daemon gave no reason (the channel ended before it knew why): the page may know better, from the machine's state. */
  generic?: boolean;
}

const SOUND_KEY = "wei.sound";
function loadSoundLevel(): { volume: number; muted: boolean } {
  try {
    const v = JSON.parse(localStorage.getItem(SOUND_KEY) ?? "{}");
    return {
      volume: typeof v.volume === "number" ? Math.min(Math.max(v.volume, 0), 1) : 0.8,
      muted: v.muted === true,
    };
  } catch {
    return { volume: 0.8, muted: false };
  }
}
function saveSoundLevel(l: { volume: number; muted: boolean }) {
  try {
    localStorage.setItem(SOUND_KEY, JSON.stringify(l));
  } catch {
    // no storage here: it is the default next time
  }
}
/** Why a machine has no sound, as far as the page can tell from the kind of screen. */
function noSoundReason(kind: ScreenKind): string {
  return kind === "desktop"
    ? "The desktop has its own sound server, and nothing has to be installed, but this machine's own sound server (PulseAudio or PipeWire) is in use on the desktop's sound socket, so the desktop's sound isn't captured. Stop it, then start the desktop again."
    : "The virtual machine has no sound device. Incus gives one only to non-Windows virtual machines that use a QEMU with virtio-sound, and not to one with stateful migration on. Windows has no driver for it anyway.";
}

/** How long a short message stays in the status line. */
const FLASH_MS = 6000;

const PICTURE_KEY = "wei.picture";
const PICTURES: [ScreenPicture, string, string][] = [
  ["sharp", "Sharp", "Every pixel exact, always. Video costs the most bytes."],
  [
    "balanced",
    "Balanced",
    "Video areas are sent as JPEG while they play, and exact once they are still. Text is always exact.",
  ],
  ["fast", "Fast", "As Balanced, sooner and at a lower quality: for a slow link."],
];
function loadPicture(): ScreenPicture {
  try {
    const v = localStorage.getItem(PICTURE_KEY);
    return v === "sharp" || v === "fast" ? v : "balanced";
  } catch {
    return "balanced";
  }
}
function savePicture(v: ScreenPicture) {
  try {
    localStorage.setItem(PICTURE_KEY, v);
  } catch {
    // no storage here: it is the default next time
  }
}

const FITS: [ScreenFit, string][] = [
  ["scale", "Scale to fit"],
  ["resize", "Resize the machine's screen"],
  ["none", "Actual size"],
];

/**
 * An open screen: the viewer, and the controls around it. It owns its session: when it goes away, for
 * whatever reason, the session is closed on the daemon, and it is closed when the page is left too.
 */
export default function LiveScreen(p: {
  env: string;
  machine: string;
  kind: ScreenKind;
  /**
   * The session; not there yet while the screen is being opened. The frame (the toolbar, the strip, the stage) is on show
   * from the moment the person presses Open, so that the stage's size is known before the machine is asked for one: it is
   * measured, not worked out.
   */
  session?: ScreenSessionInfo;
  /** Says what is going on while there is no session yet (opening, restarting). */
  opening?: string;
  /** The rectangle the viewer will have, given as soon as it is laid out (and undefined when it goes away). */
  onBox?: (el: HTMLElement | undefined) => void;
  /** What the daemon last said about the desktop, for its layout. */
  info?: ScreenInfo;
  /** An operation is working on the machine (installing D-Bus, say). */
  busy?: boolean;
  onEnded: (e: Ended) => void;
  /** The kinds of screen this machine can show now: with more than one, the toolbar offers the others. */
  kinds?: ScreenKind[];
  /** The person chose the other kind: this screen is closed and that one opened (the page does it). */
  onSwitch?: (k: ScreenKind) => void;
  /** What the person had chosen, for a screen that is opened again by itself after it was closed for being out of sight. */
  resume?: Resume;
  /** Called with the choices whenever they change, so that the page can keep them. */
  onChoices?: (c: Resume) => void;
  /** Stops the desktop and starts it again (the page does the rest); the out-of-date notice offers it. */
  onRestart?: () => void;
  /**
   * The screen is on show. A screen that is kept while another tab of the page is shown is not: it goes on, but takes no
   * keys, focus or size, and closes its dialogs.
   */
  active?: boolean;
  /** Called when the screen is made (it closes its session when it goes away, so the opener must know it exists). */
  onMade?: () => void;
  /**
   * A watch: the screen is an AI client's, and this one only shows it. Everything that acts is gone (keys, pointer, clipboard,
   * apps, commands, layout, size, stopping, the windows' own buttons); what is left is looking: full screen, a screenshot, the fit.
   */
  watching?: boolean;
  /** The AI client's name for itself (its own claim: shown as text, cut short). */
  watchClient?: string;
  /** When the client last read the machine's clipboard (RFC 3339), if it did; never what it read. */
  clipboardReadAt?: string;
  /** What took this person's own screen away, when the watch is what is left of it: said under the toolbar. */
  tookOver?: string;
  /** The person wants the screen for themselves (the page opens it, with `take_over`). */
  onTakeOver?: () => void;
  /** The daemon holds a sign-in password for this machine's console: a button has it typed there (it never reaches the page). */
  canTypePassword?: boolean;
}) {
  // The opener must know a session is shown (it closes its session when it goes away).
  let made = false;
  // The session as it was: when the opener ends the screen (the page's own phase changes before this goes away), `p.session` is gone, and the
  // session still has to be closed.
  let mine: ScreenSessionInfo | undefined;
  createEffect(() => {
    if (p.session) mine = p.session;
    if (p.session && !made) {
      made = true;
      p.onMade?.();
    }
  });
  const active = () => p.active !== false;
  const qc = useQueryClient();
  const [handle, setHandle] = createSignal<ScreenHandle>();
  const [state, setState] = createSignal<ScreenState>({ state: "connecting" });
  // Sharing the clipboard is chosen again for every session: this component is made anew for each one. Only a session that the
  // page opened again by itself, after closing it for being out of sight, starts from what the person had chosen.
  // A desktop starts by asking the machine for the size of the viewer's box (the picture is scaled to it meanwhile, and in
  // any case, so nothing is cut off); a console, whose guest may not be able to, starts scaled.
  const ro = () => !!p.watching;
  const [fit, setFit] = createSignal<ScreenFit>(
    ro()
      ? p.resume?.fit === "none"
        ? "none"
        : "scale"
      : (p.resume?.fit ?? (p.kind === "desktop" ? "resize" : "scale")),
  );
  const [clipboard, setClipboard] = createSignal(ro() ? false : (p.resume?.clipboard ?? false));
  // "read the clipboard 2 minutes ago" ages: looked at again every half minute.
  const [now, setNow] = createSignal(Date.now());
  const clock = window.setInterval(() => setNow(Date.now()), 30_000);
  onCleanup(() => window.clearInterval(clock));
  createEffect(() => p.onChoices?.({ fit: fit(), clipboard: clipboard() }));
  // Sound: off for every new session (a browser lets a page play only after a press, and a machine's sound is not for the room by
  // surprise). The volume and the mute are the person's, and are kept in this browser.
  // Picture: how video areas are sent. Remembered in this browser (a link's speed is the browser's, not the session's).
  const [picture, setPicture] = createSignal<ScreenPicture>(loadPicture());
  createEffect(() => savePicture(picture()));
  const [sound, setSound] = createSignal(false);
  const [soundAvail, setSoundAvail] = createSignal<boolean>();
  const [soundErr, setSoundErr] = createSignal("");
  const [soundLevel, setSoundLevel] = createSignal(loadSoundLevel());
  const [soundPop, setSoundPop] = createSignal(false);
  createEffect(() => saveSoundLevel(soundLevel()));
  // What the speaker button shows: whether the machine's sound is heard now. On but muted shows the crossed-out speaker.
  const heard = () => sound() && soundAvail() !== false && !soundLevel().muted;
  const soundWords = () =>
    soundAvail() === false
      ? "Sound none"
      : !sound()
        ? "Sound off"
        : soundLevel().muted
          ? "Sound on, muted"
          : "Sound on";
  const [notices, setNotices] = createSignal<string[]>([]);
  const [inScreen, setInScreen] = createSignal(false);
  const [loading, setLoading] = createSignal<ScreenProgress>();
  const [apps, setApps] = createSignal(false);
  const [command, setCommand] = createSignal(false);
  const [stopping, setStopping] = createSignal(false);
  const [fullscreen, setFullscreen] = createSignal(false);
  // What the desktop says of a request: a short word goes into the status line for a few seconds (`flash`); what needs reading
  // (a warning, what a program printed) is a notice, kept until it is dismissed. Nothing of ours lies over the machine's picture
  // unless the person opened it: the notices are behind a button in the status line.
  const [note, setLastingNote] = createSignal<Note>();
  const [flash, setFlash] = createSignal<string>();
  let flashTimer = 0;
  const setNote = (n: Note | undefined) => {
    window.clearTimeout(flashTimer);
    if (n && n.tone === "info" && !n.output) {
      setLastingNote(undefined);
      setFlash(n.text);
      flashTimer = window.setTimeout(() => setFlash(undefined), FLASH_MS);
    } else {
      setFlash(undefined);
      setLastingNote(n);
    }
  };
  onCleanup(() => window.clearTimeout(flashTimer));
  const [notesOpen, setNotesOpen] = createSignal(false);
  const [perfOpen, setPerfOpen] = createSignal(false);
  let notesBtn: HTMLButtonElement | undefined;
  const [popGone, setPopGone] = createSignal(false);
  const [popAsked, setPopAsked] = createSignal(false);
  let refreshWindows: (() => void) | undefined;
  let focusBtn: HTMLButtonElement | undefined;

  const loadingText = () => {
    const l = loading();
    if (l && !l.done) {
      const mb = (n: number) => (n / (1 << 20)).toFixed(1);
      return l.total > 0
        ? `Loading the viewer: ${Math.floor((100 * l.loaded) / l.total)}% of ${mb(l.total)} MB...`
        : `Loading the viewer: ${mb(l.loaded)} MB...`;
    }
    return `Connecting to the ${p.kind}...`;
  };

  onCleanup(() => p.onBox?.(undefined));
  createEffect(() => p.session && p.onBox?.(undefined)); // the viewer takes the placeholder's place: it is measured by itself from then on
  const connected = () => state().state === "connected";
  const who = () => cleanText(p.watchClient, 40) || "An AI client";
  /** What the status line says of a watch once it is connected, which is also what is read out once when the screen comes (before that it says that it connects: "You're watching" is not true yet). */
  const watchText = () =>
    p.tookOver
      ? `${who()} took the ${p.kind} over. You're watching.`
      : `${who()} is using this ${p.kind}. You're watching.`;
  const clipText = () => (ro() ? clipboardReadText(p.clipboardReadAt, now()) : "");
  const statusText = () =>
    ro()
      ? watchText()
      : inScreen()
        ? `Keys go to the machine now. Press ${LEAVE_KEYS} to leave the screen.`
        : `Connected. Click the screen, or press the keyboard button, to type in it. Tab and the other keys work on this page until then.`;
  const desktop = () => p.kind === "desktop";
  const dbusNote = () => desktop() && lacksDBus(p.info);
  const restartNote = () => desktop() && !!p.info?.outdated && !!p.onRestart;
  /** The notices that wait behind the button. */
  const noticeCount = () =>
    notices().length + (note() ? 1 : 0) + (dbusNote() ? 1 : 0) + (restartNote() ? 1 : 0) + (ro() && p.tookOver ? 1 : 0);
  createEffect(() => noticeCount() === 0 && setNotesOpen(false));
  const closeNotes = () => {
    setNotesOpen(false);
    notesBtn?.focus();
  };

  // The session is closed exactly once, however the page is left.
  let closed = false;
  const closeSession = (leaving: boolean) => {
    const sess = p.session ?? mine;
    if (closed || !sess) return;
    closed = true;
    if (leaving) closeScreenOnExit(p.env, p.machine, sess.id);
    else void closeScreen(p.env, p.machine, sess.id).catch(() => {});
  };
  const onHide = () => closeSession(true);
  window.addEventListener("pagehide", onHide);
  onCleanup(() => {
    window.removeEventListener("pagehide", onHide);
    closeSession(false);
  });

  function onState(s: ScreenState) {
    setState(s);
    if (s.state === "connected") {
      // The person pressed Open a moment ago and expects to type: the focus is on the page (the button that was
      // pressed is gone), not somewhere else they have gone since.
      // Not when the screen is hidden: the person is typing somewhere else (the terminal).
      if (active() && document.activeElement === document.body) handle()?.focus();
    }
    if (s.state === "closed") {
      // The daemon closed the channel: it ended the session itself, and there is nothing left to delete.
      closed = true;
      const why = cleanText(s.reason, 200);
      p.onEnded({
        state: "closed",
        text: why || "The session ended.",
        generic: !why,
      });
    } else if (s.state === "failed") {
      // The closes the daemon gives a code of its own (the client took the screen, the client has finished, a person took it)
      // are the daemon ending the session: there is nothing left to delete. Any other failure leaves the session to be closed.
      if (s.code === "taken_over" || s.code === "client_finished" || s.code === "person_took_over") closed = true;
      else closeSession(false);
      p.onEnded({
        state: "failed",
        text: cleanText(s.message, 300) || "The connection to the screen was lost.",
        code: s.code,
      });
    }
  }

  // Keys go to the machine while the screen has the focus, so Tab can't leave it: the viewer's leave keys do, and
  // are not sent to the machine.
  const leave = () => focusBtn?.focus();
  // Back from another tab: type on where you were, as the terminal does. A press on the tab focuses the tab after this has
  // run, so wait a frame; somebody who walks along the tabs with the arrow keys keeps the focus there.
  createEffect(
    on(
      active,
      (a) => {
        if (!a || !connected()) return;
        requestAnimationFrame(() => {
          if (active() && !document.activeElement?.matches("[role=tab]:focus-visible")) handle()?.focus();
        });
      },
      { defer: true },
    ),
  );
  // Dialogs are portalled out of the hidden part and would stay on top of whatever tab is shown: they close.
  createEffect(
    on(
      active,
      (a) => {
        if (a) return;
        setApps(false);
        setCommand(false);
        setStopping(false);
      },
      { defer: true },
    ),
  );
  const onFullscreen = () => setFullscreen(!!document.fullscreenElement);
  document.addEventListener("fullscreenchange", onFullscreen);
  onCleanup(() => document.removeEventListener("fullscreenchange", onFullscreen));

  async function shot() {
    try {
      const blob = await handle()!.screenshot();
      saveBlob(screenshotName(p.machine, p.kind), blob);
    } catch (e) {
      toast({
        kind: "error",
        text: `The screenshot failed: ${e instanceof Error ? cleanText(e.message, 120) : "unknown error"}`,
      });
    }
  }
  async function goFull() {
    try {
      await handle()!.fullscreen();
    } catch (e) {
      toast({
        kind: "error",
        text: `Full screen isn't available: ${e instanceof Error ? cleanText(e.message, 120) : "the browser refused"}`,
      });
    }
  }

  // The layout of a running desktop changes in place, and what runs on it stays: no session is opened or ended for it.
  // The list of layouts comes in once, when a desktop's screen is first shown, and stays.
  const layouts = useKeyboardLayouts(() => !!desktop());
  /** Applies a layout. What the daemon refuses it with (an unknown name, a guest agent too old for it) is given back for the dialog to show at the field. */
  async function setLayout(id: string): Promise<string | undefined> {
    try {
      await setDesktopKeymap(p.env, p.machine, id);
      rememberPick(id); // only a pick of the person's own is kept for the next desktop, never a guess
      toast({
        kind: "success",
        text: `The keyboard layout is now ${layoutName(layouts.data?.layouts, id)}.`,
      });
      backToScreen();
      return undefined;
    } catch (e) {
      if (e instanceof ApiError && e.status === 400) return fieldError(e, "/keymap") ?? describeError(e);
      return `The layout wasn't changed: ${describeError(e)}`;
    } finally {
      void qc.invalidateQueries({ queryKey: keys.screens(p.env, p.machine) });
    }
  }

  // After a program was started the keyboard goes to the screen, where the program's window is. The dialog hands the
  // focus back to its opener when it has finished closing (after its animation), which is later than any timer
  // could tell: so the dialog asks us instead.
  let toScreen = false;
  const backToScreen = () => {
    toScreen = true;
  };
  const restoreFocus = () => {
    if (!toScreen) return false;
    toScreen = false;
    handle()?.focus();
    return true;
  };

  // A start or a close was asked for: what became of it is shown, and the keyboard goes to the screen, where the
  // program's window (or its question) is.
  const afterStart = (n: Note) => {
    setNote(n);
    backToScreen();
    refreshWindows?.();
  };

  const [typing, setTyping] = createSignal(false);
  // The daemon types the password as keys of this viewer; nothing of it comes here. Enter is the person's.
  const typePassword = async () => {
    const id = p.session?.id;
    if (!id) return;
    setTyping(true);
    try {
      await typeSignInPassword(p.env, p.machine, id);
      toast({
        kind: "success",
        text: "Password typed. Press Enter to sign in.",
      });
    } catch (e) {
      toast({
        kind: "error",
        text: e instanceof ApiError ? e.message : "Could not type the password.",
      });
    } finally {
      setTyping(false);
      handle()?.focus();
    }
  };

  return (
    <section class="screen-panel stack" aria-label={`${KIND_LABEL[p.kind]} of ${p.machine}`}>
      <div class="screen-toolbar" role="group" aria-label="Screen controls">
        <Show when={ro()}>
          {/* What it does to the client is said before the press: here for the eye when there is room, and always for a reader. */}
          <button
            ref={focusBtn}
            type="button"
            class="btn small primary"
            aria-describedby="takeover-hint"
            disabled={!!p.busy}
            onClick={() => p.onTakeOver?.()}
          >
            Take over
          </button>
          <span id="takeover-hint" class="hint takeover-hint">
            Taking over ends {who()}'s use of the {p.kind}. Nothing in the machine is stopped, and {who()} is told that
            you did.
          </span>
        </Show>
        <Show when={p.kind === "console" && !ro()}>
          <button type="button" class="btn small" disabled={!connected()} onClick={() => handle()?.ctrlAltDel()}>
            Ctrl+Alt+Del
          </button>
          <Show when={p.canTypePassword && p.session}>
            <button
              type="button"
              class="btn small"
              disabled={!connected() || typing()}
              title="Types the sign-in password into the console; press Enter yourself"
              onClick={() => void typePassword()}
            >
              Type password
            </button>
          </Show>
        </Show>
        <label class="inline-field">
          <span>Fit</span>
          <select class="input" value={fit()} onChange={(e) => setFit(e.currentTarget.value as ScreenFit)}>
            <For each={ro() ? FITS.filter(([id]) => id !== "resize") : FITS}>
              {([id, label]) => <option value={id}>{label}</option>}
            </For>
          </select>
        </label>
        <button
          type="button"
          class="btn small icon"
          aria-label="Full screen"
          title="Full screen"
          disabled={!connected()}
          onClick={() => void goFull()}
        >
          <IconFullscreen />
        </button>
        <button
          type="button"
          class="btn small icon"
          aria-label="Screenshot"
          title="Screenshot"
          disabled={!connected()}
          onClick={() => void shot()}
        >
          <IconCamera />
        </button>
        <Show when={!ro()}>
          <button
            ref={focusBtn}
            type="button"
            class="btn small icon"
            aria-label="Type in the screen"
            title="Type in the screen"
            aria-describedby="screen-hint"
            disabled={!connected()}
            onClick={() => handle()?.focus()}
          >
            <IconKeyboard />
          </button>
          <span class="clip-toggle" onKeyDown={(e) => e.key === "Escape" && setPopGone(true)}>
            <button
              type="button"
              role="switch"
              aria-checked={clipboard()}
              aria-describedby="clip-hint"
              aria-label="Clipboard"
              title="Share the clipboard"
              class="btn small clip-btn"
              onClick={() => {
                setPopGone(false);
                setPopAsked(true);
                setClipboard(!clipboard());
              }}
            >
              <IconClipboard />
              <span class="clip-state" aria-hidden="true">
                {clipboard() ? "on" : "off"}
              </span>
            </button>
            <div
              id="clip-hint"
              class="clip-pop"
              classList={{
                shown: popAsked() && clipboard() && !inScreen() && !popGone(),
              }}
            >
              <strong>Share the clipboard with the machine.</strong>{" "}
              {clipboard()
                ? "On for this session. Text you copy here is sent to the machine when the screen has the focus, and text the machine copies lands in your clipboard. Text only, up to 1 MiB."
                : "Off. Nothing you copy is sent to the machine, and nothing it copies reaches you. It is off again in every new session."}
            </div>
          </span>
        </Show>
        <Show when={!ro()}>
          <span class="clip-toggle sound-toggle" onKeyDown={(e) => e.key === "Escape" && setSoundPop(false)}>
            <button
              type="button"
              role="switch"
              aria-checked={sound()}
              aria-disabled={soundAvail() === false || !connected()}
              aria-describedby="sound-hint"
              class="btn small icon"
              classList={{ "sound-on": heard() }}
              aria-label={soundWords()}
              title={soundAvail() === false ? "No sound device in this machine" : soundWords()}
              onClick={() => {
                setSoundPop(true);
                if (soundAvail() === false || !connected()) return;
                setSoundErr("");
                // Turning sound on means the person wants to hear it: a mute kept from before is lifted, so the
                // button and the Mute box never disagree about whether anything is heard.
                if (!sound() && soundLevel().muted) setSoundLevel({ ...soundLevel(), muted: false });
                setSound(!sound());
              }}
            >
              {heard() ? <IconSound /> : <IconSoundOff />}
            </button>
            <div
              id="sound-hint"
              class="clip-pop sound-pop"
              classList={{
                shown: soundPop() && (soundAvail() === false || !!soundErr()),
              }}
            >
              <Show
                when={soundAvail() !== false}
                fallback={
                  <>
                    <strong>No sound device in this machine.</strong> {noSoundReason(p.kind)}
                  </>
                }
              >
                <Show when={soundErr()}>
                  <p role="alert">{soundErr()}</p>
                </Show>
                <strong>Play the machine's sound here.</strong>{" "}
                {sound()
                  ? soundLevel().muted
                    ? "On for this session, and muted."
                    : "On for this session."
                  : "Off. It is off again in every new session."}{" "}
                Nothing is recorded or stored.
                <label class="inline-field">
                  <span>Volume</span>
                  <input
                    type="range"
                    min="0"
                    max="100"
                    step="1"
                    aria-label="Sound volume"
                    value={Math.round(soundLevel().volume * 100)}
                    onInput={(e) =>
                      setSoundLevel({
                        ...soundLevel(),
                        volume: +e.currentTarget.value / 100,
                      })
                    }
                  />
                </label>
                <label class="check">
                  <input
                    type="checkbox"
                    checked={soundLevel().muted}
                    onChange={(e) =>
                      setSoundLevel({
                        ...soundLevel(),
                        muted: e.currentTarget.checked,
                      })
                    }
                  />
                  <span>Mute</span>
                </label>
              </Show>
            </div>
          </span>
        </Show>
        <Show when={desktop() && !ro()}>
          <button
            type="button"
            class="btn small"
            disabled={!connected()}
            onClick={() => {
              toScreen = false;
              setApps(true);
            }}
          >
            Apps
          </button>
          <button
            type="button"
            class="btn small"
            disabled={!connected()}
            onClick={() => {
              toScreen = false;
              setCommand(true);
            }}
          >
            Run a command
          </button>
          <KeyboardLayoutPicker
            current={p.info?.keymap}
            layouts={layouts.data?.layouts}
            failed={layouts.isError ? describeError(layouts.error) : undefined}
            onRetry={() => void layouts.refetch()}
            onWanted={() => layouts.isError && void layouts.refetch()}
            disabled={!connected() || !p.info?.running}
            apply={setLayout}
            restoreFocus={restoreFocus}
          />
          <button type="button" class="btn small danger" disabled={!connected()} onClick={() => setStopping(true)}>
            Stop desktop
          </button>
        </Show>
        <Show when={(p.kinds?.length ?? 0) > 1 && !ro()}>
          <span class="ml-auto" />
          <div class="seg" role="group" aria-label="Screen">
            <For each={p.kinds}>
              {(k) => (
                <button type="button" aria-pressed={k === p.kind} onClick={() => k !== p.kind && p.onSwitch?.(k)}>
                  {KIND_LABEL[k]}
                </button>
              )}
            </For>
          </div>
        </Show>
      </div>

      {/* The windows are one thin strip, there from the start for a desktop (the machine's own say, before the first answer), so that its
          coming does not take room from the stage. */}
      <Show when={screenHasWindows(p.info)}>
        <Show
          when={p.session && connected()}
          fallback={
            <section class="win-panel" aria-label="Windows">
              <div class="win-head">
                <h2 class="section-title">Windows</h2>
              </div>
            </section>
          }
        >
          {/* Its own boundary: whatever in the list suspends hides the list, never the screen (the canvas would leave the
              page, and the keyboard focus with it). */}
          <Suspense
            fallback={
              <section class="win-panel" aria-label="Windows">
                <div class="win-head">
                  <h2 class="section-title">Windows</h2>
                </div>
              </section>
            }
          >
            <WindowSwitcher
              env={p.env}
              machine={p.machine}
              focusScreen={() => handle()?.focus()}
              setNote={setNote}
              registerRefresh={(f) => (refreshWindows = f)}
              active={active}
              readOnly={ro()}
            />
          </Suspense>
        </Show>
      </Show>

      {/* One line, always: what is going on, and what to do. */}
      <div class="screen-status-row">
        {/* The tag is in the status line: nothing of ours lies on the machine's picture. */}
        <Show when={ro()}>
          <span class="tag info" aria-hidden="true">
            Watching
          </span>
        </Show>
        <Show
          when={p.session}
          fallback={
            <p class="truncate-1 screen-status" role="status" aria-label="Opening the screen" title={p.opening}>
              <IconSpinner /> {p.opening ?? `Opening the ${p.kind}...`}
            </p>
          }
        >
          <Show
            when={ro()}
            fallback={
              <>
                <p
                  class="truncate-1 screen-status"
                  classList={{ live: connected() && inScreen() }}
                  role="status"
                  aria-label="Screen state"
                  title={statusText()}
                >
                  <Show when={state().state === "connecting"}>
                    <IconSpinner /> {loadingText()}
                  </Show>
                  <Show when={connected()}>{statusText()}</Show>
                </p>
                {/* A short message about a request goes beside the state, never in its place: whether the keys go to the machine, and
                    how to leave, are always said. It is its own live region (always there, empty most of the time), so that the state
                    is not read out again when the message comes or goes. Cut off, not the state, when there is no room. */}
                <p class="truncate-1 screen-flash" role="status" aria-label="Message from the screen" title={flash()}>
                  {flash()}
                </p>
              </>
            }
          >
            {/* The state of a watch is said once, in one sentence, as the screen comes (not an alert); what ages (the clipboard) is outside
                the live region, so that a reader isn't told again every half minute. */}
            <p
              class="truncate-1 screen-status watching"
              role="status"
              aria-label="Screen state"
              data-state={state().state}
              title={`${state().state === "connecting" ? `Connecting to watch the ${p.kind}...` : watchText()}${clipText() ? ` It ${clipText()}.` : ""}`}
            >
              <Show when={state().state === "connecting"} fallback={watchText()}>
                <IconSpinner /> Connecting to watch the {p.kind}...
              </Show>
            </p>
            <Show when={clipText()}>
              <p class="truncate-1 screen-status-clip" aria-label="Clipboard use">
                It {clipText()}.
              </p>
            </Show>
          </Show>
        </Show>
        <Show when={desktop() && !ro()}>
          {/* No visible label (the toolbar is one row at 1280x800, so the choice sits in the status line, before Performance): the name is the accessible name and the title says what the choice does. */}
          <select
            class="input picture-select"
            aria-label="Picture"
            title={`Picture: ${PICTURES.find(([id]) => id === picture())?.[2] ?? ""}`}
            value={picture()}
            onChange={(e) => setPicture(e.currentTarget.value as ScreenPicture)}
          >
            <For each={PICTURES}>
              {([id, label, why]) => (
                <option value={id} title={why}>
                  {label}
                </option>
              )}
            </For>
          </select>
        </Show>
        <Show when={connected()}>
          <PerfButton handle={handle} open={perfOpen} toggle={() => setPerfOpen(!perfOpen())} />
        </Show>
        <Show when={noticeCount() > 0}>
          <button
            ref={notesBtn}
            type="button"
            class="btn small attn"
            aria-expanded={notesOpen()}
            aria-controls="screen-notes"
            onClick={() => setNotesOpen(!notesOpen())}
            onKeyDown={(e) => {
              if (e.key === "Escape" && notesOpen()) closeNotes();
            }}
          >
            {count(noticeCount(), "notice")}
          </button>
        </Show>
      </div>
      <Show when={!ro()}>
        <p class="sr-only" id="screen-hint">
          Everything you type while the screen has the focus goes to the machine, including Tab, Escape and keys the
          browser would use. {LEAVE_KEYS} moves the focus back to the controls. In full screen, hold Escape to leave it.
        </p>
      </Show>
      <Show when={fullscreen()}>
        <p class="sr-only" role="status" aria-label="Full screen">
          Full screen. Hold Escape to leave full screen.
        </p>
      </Show>

      <div class="screen-stagebox" data-watching={ro() ? "" : undefined}>
        {/* The notices lie over the stage only while the person has them open (the button in the status line): nothing of ours is on the
            machine's picture otherwise, and the stage never changes its size when they come and go. */}
        <div
          id="screen-notes"
          class="screen-notes"
          role="region"
          aria-label="Notices about this screen"
          hidden={!notesOpen()}
          onKeyDown={(e) => {
            if (e.key === "Escape") {
              e.stopPropagation();
              closeNotes();
            }
          }}
        >
          <button type="button" class="btn small over-x" aria-label="Close the notices" onClick={closeNotes}>
            ×
          </button>
          <Show when={ro() && p.tookOver}>
            <div class="notice info" aria-label="Why you are watching">
              <div>{p.tookOver}</div>
            </div>
          </Show>
          <Show when={notices().length > 0}>
            <ul class="plain-list mid" aria-label="About this screen">
              <For each={notices()}>
                {(n, i) => (
                  <li class="notice info">
                    <div>{n}</div>
                    <button
                      type="button"
                      class="btn small over-x"
                      aria-label="Dismiss this notice"
                      onClick={() => setNotices((l) => l.filter((_, k) => k !== i()))}
                    >
                      ×
                    </button>
                  </li>
                )}
              </For>
            </ul>
          </Show>
          <NoteView note={note()} onDismiss={() => setNote(undefined)} />
          <Show when={desktop() && !ro()}>
            <Suspense>
              <Show when={lacksDBus(p.info)}>
                <DBusNotice env={p.env} machine={p.machine} busy={!!p.busy} />
              </Show>
              <Show when={p.info?.outdated && p.onRestart}>
                <RestartNotice machine={p.machine} onRestart={() => p.onRestart!()} />
              </Show>
            </Suspense>
          </Show>
        </div>
        <PerfPanel
          handle={handle}
          open={perfOpen}
          close={() => setPerfOpen(false)}
          daemon={p.session ? { env: p.env, machine: p.machine, id: p.session.id } : undefined}
        />
        <div class="screen-stage" data-fit={fit()}>
          <Show when={p.session} fallback={<div class="screen-view" ref={(el) => p.onBox?.(el)} />}>
            {(session) => (
              <ScreenView
                session={{
                  url: channelURL(p.env, p.machine, session()),
                  password: session().password,
                  kind: p.kind,
                }}
                clipboard={clipboard()}
                picture={picture()}
                sound={sound()}
                soundVolume={soundLevel().volume}
                soundMuted={soundLevel().muted}
                onSoundAvailable={setSoundAvail}
                onSoundEnd={(m) => {
                  setSound(false);
                  setSoundErr(m);
                  setSoundPop(true);
                }}
                readOnly={ro()}
                fit={fit()}
                onState={onState}
                onNotice={(m) => setNotices((l) => (l.length < 5 ? [...l, cleanText(m, 200)] : l))}
                onNoticeGone={(m) => setNotices((l) => l.filter((n) => n !== cleanText(m, 200)))}
                onFocusChange={setInScreen}
                active={active()}
                onProgress={setLoading}
                onLeave={leave}
                ref={setHandle}
              />
            )}
          </Show>
        </div>
      </div>

      <Show when={desktop() && !ro()}>
        <Suspense>
          <AppLauncher
            env={p.env}
            machine={p.machine}
            open={apps()}
            onClose={() => setApps(false)}
            onLaunched={(n) => {
              setApps(false);
              afterStart(n);
            }}
            restoreFocus={restoreFocus}
          />
          <RunCommand
            env={p.env}
            machine={p.machine}
            open={command()}
            onClose={() => setCommand(false)}
            onLaunched={(n) => {
              setCommand(false);
              afterStart(n);
            }}
            restoreFocus={restoreFocus}
          />
          <ConfirmDialog
            open={stopping()}
            onClose={() => setStopping(false)}
            title="Stop the desktop?"
            confirmLabel="Stop desktop"
            busyWord="Stopping..."
            danger
            onConfirm={async () => {
              await stopDesktop(p.env, p.machine);
              void qc.invalidateQueries({
                queryKey: keys.screens(p.env, p.machine),
              });
            }}
          >
            <p>
              This ends the desktop on <span class="mono">{p.machine}</span> and every app running on it. Anything they
              hadn't saved is lost, and every screen showing the desktop closes.
            </p>
            <p>
              Opening the desktop again starts a new, empty one. Until then, programs started from a terminal of the
              machine don't open anywhere. Files already saved in the machine stay.
            </p>
            <p>The desktop then doesn't start by itself when the machine boots, until it is opened again.</p>
          </ConfirmDialog>
        </Suspense>
      </Show>
    </section>
  );
}
