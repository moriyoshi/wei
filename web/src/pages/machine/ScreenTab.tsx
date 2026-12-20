import {
  batch,
  createEffect,
  createMemo,
  createSignal,
  For,
  lazy,
  onCleanup,
  onMount,
  Show,
  Suspense,
  untrack,
} from "solid-js";
import { A } from "@solidjs/router";
import { useQueryClient } from "@tanstack/solid-query";
import { ApiError, describeError } from "../../api/client";
import { useKeyboardLayouts, useMcpScreens, useScreens } from "../../api/queries";
import { keys } from "../../api/keys";
import { closeScreen, listKeyboardLayouts, openScreen, stopDesktop } from "../../api/screens";
import type {
  Environment,
  KeyboardLayout,
  Machine,
  ScreenInfo,
  ScreenKind,
  ScreenRequest,
  ScreenSessionInfo,
} from "../../api/types";
import { IconSpinner } from "../../components/icons";
import { DBusNotice, RestartNotice, TerminalHint } from "../../components/screen/DesktopNotes";
import { ErrorNotice } from "../../components/Modal";
import type { Ended, Resume } from "../../components/screen/LiveScreen";
import { Loading, Notice } from "../../components/ui";
import { clipboardReadAt, screensOpenIn } from "../../lib/ai";
import { screenIdle } from "../../lib/screenidle";
import { lastPick, layoutFor, layoutName } from "../../lib/layouts";
import {
  availableKinds,
  stageSize,
  cleanText,
  sentence,
  desktopEnabled,
  KIND_ABOUT,
  KIND_LABEL,
  lacksDBus,
  localeFromLanguage,
  VIEWER_LOADING,
} from "../../lib/screen";

// The viewer, with its WebAssembly program, is not part of the page: it is fetched when a screen is opened.
const LiveScreen = lazy(() => import("../../components/screen/LiveScreen"));

/** Hands the keyboard focus to a control that has just appeared, so it is not lost with the one that was pressed. */
const minutesText = (ms: number) =>
  ms >= 60_000 ? `${Math.round(ms / 60_000)} minutes` : `${Math.round(ms / 1000)} seconds`;

const focusNow = (el: HTMLElement) => void queueMicrotask(() => el.focus());

/**
 * What the daemon's words for the end of a watch add to what the page says in its own. The page already says that the client has
 * finished, so the daemon's "The AI client has finished with the screen (REASON)." is only its REASON, and only when that is more than
 * "closed by the client", which the page's sentence is. A person taking the screen over says nothing more than the page does.
 */
export function finishedWhy(code: string | undefined, text: string): string {
  if (code !== "client_finished") return "";
  const m = /\(([^()]{1,200})\)\.?\s*$/.exec(text);
  const why = cleanText(m?.[1], 160);
  if (!why || /^closed by the client$/i.test(why)) return "";
  return `Why: ${why.charAt(0).toUpperCase()}${why.slice(1)}.`;
}

/** A watch: the screen is an AI client's and this page only shows it. `tookOver` says what took this person's own screen, when the watch is what is left of it. */
interface Watch {
  tookOver?: string;
}

type Phase =
  | { t: "idle" }
  | {
      t: "opening";
      kind: ScreenKind;
      restarting?: boolean;
      resume?: Resume;
      watch?: Watch;
    }
  /** `full`: the screen is held by an AI client and already has all the watchers it allows. */
  | { t: "in-use"; kind: ScreenKind; message: string; full?: boolean }
  | {
      t: "failed";
      kind: ScreenKind;
      error: unknown;
      /** Which step of a restart it was, if it was one. */ step?: "stop" | "start";
      watch?: boolean;
    }
  | {
      t: "live";
      kind: ScreenKind;
      session: ScreenSessionInfo;
      resume?: Resume;
      watch?: Watch;
    }
  /** Closed by the page after it was out of sight for too long: it is opened again, as it was, when it is in sight. */
  | { t: "asleep"; kind: ScreenKind; resume: Resume; watch?: boolean }
  | { t: "ended"; kind: ScreenKind; ended: Ended; watch?: boolean }
  /** A watch that ended because the AI client has finished (4010) or a person took the screen over (4011). */
  | {
      t: "finished";
      kind: ScreenKind;
      who: "client" | "person";
      client: string;
      text: string;
    };

/**
 * The screen of a machine. The page keeps it (hidden) while another tab is shown, as it keeps the terminal, so a session
 * is not lost by a look at the other tab: `active` says whether it is on show.
 */
export function ScreenTab(p: { env: Environment; m: Machine; active?: boolean }) {
  const qc = useQueryClient();
  const active = () => p.active !== false;
  // Nothing takes the keyboard focus while the tab is not shown: the person may be typing in the terminal.
  const focusHere = (el: HTMLElement) => {
    if (active()) focusNow(el);
  };
  // A session that is opened, or whose viewer is being loaded, when the page is left must not stay on the daemon: the
  // viewer closes the sessions it shows, so the page closes the ones that never got that far.
  let gone = false;
  let shown = false;
  let opened: ScreenSessionInfo | undefined;
  onCleanup(() => {
    gone = true;
    if (opened && !shown) void closeScreen(p.env.name, p.m.name, opened.id).catch(() => {});
  });
  const q = useScreens(
    () => p.env.name,
    () => p.m.name,
    {
      state: () => `${p.m.state}-${p.m.agent ? "agent" : "no-agent"}-${p.m.operation ?? ""}`,
    },
  );
  const mcp = useMcpScreens();
  // Whether an AI client is the one that has the screen, which the list of its screens says.
  const heldByAi = (k: ScreenKind) => screensOpenIn(mcp.data, p.env.name, p.m.name).some((s) => s.kind === k);
  const heldScreen = (k: ScreenKind) => screensOpenIn(mcp.data, p.env.name, p.m.name).find((s) => s.kind === k);
  // The tab opens with a watch, by itself, when an AI client holds a screen of the machine: once, and only before the person has
  // chosen something. A watch costs the client nothing, and nothing is taken from anybody.
  let armed = true;
  const [phase, setPhase] = createSignal<Phase>({ t: "idle" });
  // What the page says in the chooser when it has not reopened a screen it closed for being out of sight.
  const [wakeNote, setWakeNote] = createSignal("");
  let root: HTMLDivElement | undefined;
  // The screen's frame (toolbar, strip, stage) is on show from Open on, so the stage is measured, not worked out: `boxEl` is the
  // rectangle the viewer will have (the frame says when it exists). A new frame is made for each opening, not for the session
  // that follows it.
  let boxEl: HTMLElement | undefined;
  const [frames, setFrames] = createSignal(0);
  const frameKey = createMemo(() => {
    const ph = phase();
    return ph.t === "opening" || ph.t === "live" ? `${ph.kind}#${frames()}` : undefined;
  });
  /** The viewer's rectangle once the frame is laid out; undefined if it doesn't come (the machine's default size is used then). */
  const stageBox = () =>
    new Promise<DOMRect | undefined>((resolve) => {
      const t0 = Date.now();
      const look = () => {
        if (gone || Date.now() - t0 > 4000) return resolve(undefined);
        const r = boxEl?.isConnected ? boxEl.getBoundingClientRect() : undefined;
        if (r && r.width > 0 && r.height > 0) return resolve(r);
        setTimeout(look, 30);
      };
      look();
    });
  function beginOpening(kind: ScreenKind, restarting?: boolean, resume?: Resume, watch?: Watch) {
    batch(() => {
      const ph = phase();
      if (!(ph.t === "opening" && ph.kind === kind)) setFrames((n) => n + 1);
      setPhase({ t: "opening", kind, restarting, resume, watch });
    });
  }
  let choices: Resume = { fit: "scale", clipboard: false };
  const [kind, setKind] = createSignal<ScreenKind>();
  const [used, setUsed] = createSignal(false);
  // A virtual machine's screen is its console: the daemon lists a desktop for it as unavailable, and it is not offered at all.
  const list = () => (p.m.type === "vm" ? (q.data ?? []).filter((s) => s.kind !== "desktop") : (q.data ?? []));
  const info = (k: ScreenKind) => list().find((s) => s.kind === k);
  // The list of keyboard layouts: the label of a running desktop's layout, and the guess for one that is started.
  const layouts = useKeyboardLayouts(() => !!info("desktop")?.available);
  const chosen = () => {
    const k = kind();
    if (k && info(k)?.available) return k;
    return availableKinds(list())[0];
  };

  /**
   * Stops the desktop and opens it again, as the person asked in the dialog of the out-of-date notice. The screens that
   * show it close with the stop, so this takes the page over: it says what it is doing and what failed, if something did.
   */
  async function restartDesktop() {
    setUsed(true);
    beginOpening("desktop", true);
    try {
      await stopDesktop(p.env.name, p.m.name);
    } catch (e) {
      setPhase({ t: "failed", kind: "desktop", error: e, step: "stop" });
      void qc.invalidateQueries({
        queryKey: keys.screens(p.env.name, p.m.name),
      });
      return;
    }
    // The old desktop is gone: the new one starts at the size and layout it had, as a new one with the same wishes.
    await open("desktop", false, true);
  }

  /**
   * A screen that has been out of sight for screenIdle.closeAfterMs is closed in the orderly way (the viewer deletes its
   * session as it goes), and opened again by itself when it is in sight again. Out of sight is another tab of the machine page
   * or the browser tab hidden. The times are the wall clock's: a hidden page's timers are slowed down, and a laptop may sleep.
   */
  const [pageVisible, setPageVisible] = createSignal(document.visibilityState !== "hidden");
  onMount(() => {
    const f = () => setPageVisible(document.visibilityState !== "hidden");
    document.addEventListener("visibilitychange", f);
    onCleanup(() => document.removeEventListener("visibilitychange", f));
  });
  const inSight = createMemo(() => active() && pageVisible());
  const isLive = createMemo(() => phase().t === "live");
  let hiddenAt: number | undefined;
  let idleTimer: number | undefined;
  const goToSleep = () => {
    const ph = phase();
    if (ph.t !== "live") return;
    window.clearTimeout(idleTimer);
    hiddenAt = undefined;
    setPhase({
      t: "asleep",
      kind: ph.kind,
      resume: { ...choices },
      watch: !!ph.watch,
    });
  };
  createEffect(() => {
    const seen = inSight();
    const live = isLive();
    untrack(() => {
      window.clearTimeout(idleTimer);
      if (!live) {
        hiddenAt = undefined;
        if (seen && phase().t === "asleep") void wake(phase() as Extract<Phase, { t: "asleep" }>);
        return;
      }
      if (!seen) {
        if (hiddenAt === undefined) hiddenAt = Date.now();
        const wait = () => {
          const left = hiddenAt === undefined ? 0 : screenIdle.closeAfterMs - (Date.now() - hiddenAt);
          if (left <= 0) goToSleep();
          else idleTimer = window.setTimeout(wait, left);
        };
        wait();
        return;
      }
      // In sight again: past the time, the screen is closed and opened again; before it, nothing happened.
      const was = hiddenAt;
      hiddenAt = undefined;
      if (was !== undefined && Date.now() - was >= screenIdle.closeAfterMs) goToSleep();
    });
  });
  onCleanup(() => window.clearTimeout(idleTimer));

  async function wake(ph: Extract<Phase, { t: "asleep" }>) {
    beginOpening(ph.kind, false, ph.resume, ph.watch ? {} : undefined);
    let found: ScreenInfo | undefined;
    try {
      // A fresh answer: a desktop that was stopped meanwhile must not be started by a reconnect nobody asked for.
      found = (await q.refetch()).data?.find((s) => s.kind === ph.kind);
    } catch {
      found = undefined;
    }
    if (gone) return;
    if (ph.watch) {
      // A watch is opened again as it was; if the client has finished meanwhile there is nothing to watch, and nothing is opened unasked.
      await openWatch(ph.kind, undefined, ph.resume);
      return;
    }
    if (!found?.available || (ph.kind === "desktop" && !found.running)) {
      setWakeNote(
        `The ${ph.kind} was disconnected after ${minutesText(screenIdle.closeAfterMs)} out of sight, and ${
          found?.available
            ? "it was stopped meanwhile, so it is not started again unasked"
            : `it can't be opened now${found?.reason ? `: ${sentence(found.reason, 200)}` : ""}`
        }.`,
      );
      setPhase({ t: "idle" });
      return;
    }
    await open(ph.kind, false, false, ph.resume);
  }

  /**
   * The layout to ask a desktop that is started for, in this order: what this person last picked in this browser; else nothing, when
   * the machine's desktop has run before (the guest starts it with the layout it had); else the guess from the browser's languages.
   * A layout in the request beats the machine's own, so a guess is never sent where there is a layout to keep.
   */
  async function startLayout(d: ScreenInfo | undefined): Promise<string | undefined> {
    let all = layouts.data?.layouts;
    if (!all) {
      try {
        all = (
          await qc.ensureQueryData({
            queryKey: keys.keyboardLayouts,
            queryFn: () => listKeyboardLayouts(),
            staleTime: Infinity,
          })
        ).layouts;
      } catch {
        return undefined; // no list: no guess, the machine's locale decides as before
      }
    }
    const pick = lastPick();
    if (pick && all.some((l) => l.id === pick)) return pick;
    if (d?.last_keymap) return undefined;
    return layoutFor(navigator.languages?.length ? navigator.languages : [navigator.language], all);
  }

  async function open(k: ScreenKind, takeOver = false, restart = false, resume?: Resume) {
    armed = false;
    setUsed(true);
    setWakeNote("");
    beginOpening(k, restart, resume);
    const d = info("desktop");
    const body: ScreenRequest = { kind: k };
    if (k === "desktop") {
      const locale = localeFromLanguage(navigator.language);
      if (locale) body.locale = locale;
      // A desktop that runs keeps its layout, whatever is asked here: opening never changes it, and neither does it change its size
      // (that would resize it for everyone looking at it).
      if (!d?.running) {
        const km = await startLayout(d);
        if (km) body.keymap = km;
      } else if (restart && d.keymap) body.keymap = d.keymap; // a restart keeps the layout the desktop had
      if (d?.running && d.size) {
        body.width = d.size.width;
        body.height = d.size.height;
      } else {
        // A desktop that starts is asked for the size of the viewer's area (the viewer then has nothing to change): the area is
        // the frame's own, measured, with the formula the viewer uses for the same box.
        const box = await stageBox();
        const s = box && stageSize(box.width, box.height);
        if (s) Object.assign(body, s);
      }
    }
    if (takeOver) body.take_over = true;
    try {
      const session = await openScreen(p.env.name, p.m.name, body);
      if (gone) {
        void closeScreen(p.env.name, p.m.name, session.id).catch(() => {});
        return;
      }
      opened = session;
      shown = false;
      setPhase({ t: "live", kind: k, session, resume });
    } catch (e) {
      if (e instanceof ApiError && e.code === "screen_in_use") setPhase({ t: "in-use", kind: k, message: e.message });
      else
        setPhase({
          t: "failed",
          kind: k,
          error: e,
          step: restart ? "start" : undefined,
        });
    } finally {
      void qc.invalidateQueries({
        queryKey: keys.screens(p.env.name, p.m.name),
      });
    }
  }

  /**
   * Opens a read-only view of the screen an AI client holds. Nothing is taken from the client or the machine, so it needs no
   * confirmation; it is what the tab does by itself when a client has the screen. `tookOver` is set when this person's own screen was
   * what the client took (the daemon's close code 4001): the watch then goes on from there, with a line that says so.
   */
  async function openWatch(k: ScreenKind, tookOver?: string, resume?: Resume) {
    armed = false;
    setUsed(true);
    setWakeNote("");
    beginOpening(k, false, resume, { tookOver });
    try {
      const session = await openScreen(p.env.name, p.m.name, {
        kind: k,
        watch: true,
      });
      if (gone) {
        void closeScreen(p.env.name, p.m.name, session.id).catch(() => {});
        return;
      }
      opened = session;
      shown = false;
      setPhase({ t: "live", kind: k, session, resume, watch: { tookOver } });
    } catch (e) {
      if (e instanceof ApiError && e.code === "screen_not_held") {
        // Nobody holds it any more (the client closed it a moment ago): the normal chooser, with the reason.
        void qc.invalidateQueries({ queryKey: keys.mcpScreens });
        setWakeNote(
          tookOver
            ? `${tookOver} It has finished with the ${k} since, so there is nothing to watch.`
            : `No AI client is using the ${k} now.`,
        );
        setPhase({ t: "idle" });
      } else if (e instanceof ApiError && e.code === "screen_watchers_full") {
        setPhase({ t: "in-use", kind: k, message: e.message, full: true });
      } else {
        setPhase({ t: "failed", kind: k, error: e, watch: true });
      }
    } finally {
      void qc.invalidateQueries({
        queryKey: keys.screens(p.env.name, p.m.name),
      });
    }
  }

  // The tab opens with a watch of what an AI client holds, once the lists are in and the tab is on show.
  createEffect(() => {
    if (!armed || phase().t !== "idle" || !active()) return;
    if (q.isError || mcp.isError) {
      armed = false;
      return;
    }
    if (!q.isSuccess || !mcp.isSuccess) return;
    armed = false;
    const k = (["desktop", "console"] as ScreenKind[]).find((x) => info(x)?.available && heldByAi(x));
    if (k) void untrack(() => openWatch(k));
  });

  /** What became of a screen that ended: most ends are shown as they were, and the closes the daemon gives a code of its own are acted on. */
  function onScreenEnded(k: ScreenKind, ended: Ended) {
    const ph = phase();
    if (ph.t !== "live") return;
    const watching = !!ph.watch;
    void qc.invalidateQueries({ queryKey: keys.screens(p.env.name, p.m.name) });
    void qc.invalidateQueries({ queryKey: keys.mcpScreens });
    if (!watching && ended.code === "taken_over") {
      // An AI client took the person's idle screen: no alert, they are looking at it still, now without being able to type.
      void openWatch(k, sentence(ended.text, 300) || `An AI client took the ${k} over.`, ph.resume);
      return;
    }
    if (watching && (ended.code === "client_finished" || ended.code === "person_took_over")) {
      armed = false;
      setPhase({
        t: "finished",
        kind: k,
        who: ended.code === "client_finished" ? "client" : "person",
        client: cleanText(ph.session.client, 40) || "The AI client",
        text: finishedWhy(ended.code, ended.text),
      });
      return;
    }
    setPhase({ t: "ended", kind: k, ended, watch: watching });
  }

  // A container that stops ends its channel before the daemon can say why; the page already knows that the machine is
  // not running (its state follows the daemon live), and says so when the daemon gave no reason.
  const endedText = (e: Ended) =>
    e.generic && p.m.state !== "running" ? "The machine stopped." : sentence(e.text, 300);

  return (
    <div class="stack screen-tab" ref={root}>
      <Show when={phase().t !== "live" && phase().t !== "opening"}>
        <p class="muted">
          A screen shows what the machine draws, and sends your keyboard and mouse to it. Nothing is loaded until you
          open one.
        </p>
      </Show>

      <Show when={phase().t === "in-use" ? (phase() as Extract<Phase, { t: "in-use" }>) : undefined}>
        {(ph) => (
          <div class="notice warn" role="alert" aria-label="Screen in use">
            <div class="stack">
              <Show
                when={!heldByAi(ph().kind)}
                fallback={
                  <p>
                    <Show
                      when={ph().full}
                      fallback={
                        <>
                          <strong>An AI client is using the {ph().kind}.</strong> {cleanText(ph().message, 300)}{" "}
                        </>
                      }
                    >
                      <strong>The {ph().kind} has all the watchers it allows.</strong>{" "}
                      {cleanText(ph().message, 300)}{" "}
                    </Show>
                    <A href="/ai">See what AI clients hold.</A>
                  </p>
                }
              >
                <Show
                  when={ph().kind === "console"}
                  fallback={
                    <p>
                      <strong>The desktop is in use somewhere else.</strong> {cleanText(ph().message, 300)}
                    </p>
                  }
                >
                  <p>
                    <strong>The console is open somewhere else.</strong> Another browser tab or window, or{" "}
                    <span class="mono">incus console --type vga</span> on the host, has it. The console of a virtual
                    machine can have one viewer at a time.
                  </p>
                </Show>
              </Show>
              <p>
                {heldByAi(ph().kind)
                  ? "Taking it over ends its use of the screen. Nothing in the machine is stopped."
                  : ph().kind === "console"
                    ? "Taking it over disconnects that viewer and shows the console here."
                    : "Taking it over disconnects that viewer. The desktop and its programs keep running."}
              </p>
              <div class="row">
                <button type="button" class="btn primary" ref={focusHere} onClick={() => void open(ph().kind, true)}>
                  Take over the {ph().kind}
                </button>
                <Show when={heldByAi(ph().kind) && !ph().full}>
                  <button type="button" class="btn" onClick={() => void openWatch(ph().kind)}>
                    Watch the {ph().kind}
                  </button>
                </Show>
                <button type="button" class="btn" onClick={() => setPhase({ t: "idle" })}>
                  Cancel
                </button>
              </div>
            </div>
          </div>
        )}
      </Show>

      <Show when={phase().t === "failed" ? (phase() as Extract<Phase, { t: "failed" }>) : undefined}>
        {(ph) => (
          <div class="stack">
            <Notice
              tone="bad"
              role="alert"
              label={
                ph().step === "stop"
                  ? "The desktop could not be stopped"
                  : ph().step === "start"
                    ? "The desktop could not be started again"
                    : "Screen could not be opened"
              }
            >
              {ph().step === "stop" ? (
                <>
                  The desktop couldn't be stopped, so it was not restarted and still runs as before:{" "}
                  {describeError(ph().error) /* the daemon's own words */}
                </>
              ) : ph().step === "start" ? (
                <>
                  The desktop was stopped, and every program on it ended, but it couldn't be started again:{" "}
                  {describeError(ph().error)} Try again to start a new, empty one.
                </>
              ) : (
                <>
                  The {ph().kind} couldn't be opened: {describeError(ph().error)}
                </>
              )}
            </Notice>
            <div class="row">
              <button
                type="button"
                class="btn"
                onClick={() => void (ph().watch ? openWatch(ph().kind) : open(ph().kind))}
              >
                Try again
              </button>
              <button type="button" class="btn" onClick={() => setPhase({ t: "idle" })}>
                Choose a screen
              </button>
            </div>
          </div>
        )}
      </Show>

      <Show when={phase().t === "ended" ? (phase() as Extract<Phase, { t: "ended" }>) : undefined}>
        {(ph) => (
          <div class="stack">
            <Notice
              tone={ph().ended.state === "failed" ? "bad" : "info"}
              role="alert"
              label={ph().ended.state === "failed" ? "Screen stopped working" : "Screen closed"}
            >
              <strong>
                The {ph().kind} {ph().ended.state === "failed" ? "stopped working" : "was closed"}.
              </strong>{" "}
              {endedText(ph().ended)}
            </Notice>
            <div class="row">
              <button
                type="button"
                class="btn primary"
                ref={focusHere}
                onClick={() => void (ph().watch ? openWatch(ph().kind) : open(ph().kind))}
              >
                Reconnect
              </button>
              <button type="button" class="btn" onClick={() => setPhase({ t: "idle" })}>
                Choose a screen
              </button>
            </div>
          </div>
        )}
      </Show>

      <Show when={phase().t === "finished" ? (phase() as Extract<Phase, { t: "finished" }>) : undefined}>
        {(ph) => (
          <div class="stack">
            <Notice
              tone="info"
              role="status"
              label={ph().who === "client" ? "The AI client has finished" : "A person took the screen over"}
            >
              <Show when={ph().who === "client"} fallback={<strong>Somebody else took the {ph().kind} over.</strong>}>
                <strong>
                  {ph().client} has finished with the {ph().kind}.
                </strong>
                <Show when={ph().text}> {ph().text}</Show>
              </Show>
            </Notice>
            <div class="row">
              <button type="button" class="btn primary" ref={focusHere} onClick={() => void open(ph().kind)}>
                Open the {ph().kind}
              </button>
              <button type="button" class="btn" onClick={() => setPhase({ t: "idle" })}>
                Choose a screen
              </button>
            </div>
          </div>
        )}
      </Show>

      {/* The frame of a screen stays from the press of Open to the end of the session, whatever the session's own changes. */}
      <Show when={frameKey()} keyed>
        {(_key) => {
          const kind = () => (phase() as Extract<Phase, { t: "opening" | "live" }>).kind;
          const live = () => {
            const ph = phase();
            return ph.t === "live" ? ph : undefined;
          };
          /** The watch this frame shows, from the press (or the take-over of the person's own screen) to the end. */
          const watch = () => {
            const ph = phase();
            return ph.t === "live" || ph.t === "opening" ? ph.watch : undefined;
          };
          const openingText = () => {
            const ph = phase();
            if (ph.t !== "opening") return undefined;
            if (ph.watch)
              return `Opening a view of the ${ph.kind}... Nothing is changed in it, and nothing you type reaches it.`;
            return ph.restarting
              ? "Restarting the desktop: it is stopped and started again, which takes a few seconds..."
              : `Opening the ${ph.kind}... ${ph.kind === "desktop" && !info("desktop")?.running ? "A desktop that isn't running is started first, which takes a few seconds." : ""}`;
          };
          return (
            <Suspense
              fallback={
                <p role="status" aria-label="Loading the viewer">
                  <IconSpinner /> {VIEWER_LOADING}
                </p>
              }
            >
              <LiveScreen
                env={p.env.name}
                machine={p.m.name}
                kind={kind()}
                session={live()?.session}
                opening={openingText()}
                onBox={(el) => (boxEl = el)}
                info={info(kind())}
                busy={!!p.m.operation}
                watching={!!watch()}
                watchClient={live()?.session.client ?? heldScreen(kind())?.client}
                clipboardReadAt={clipboardReadAt(heldScreen(kind()))}
                tookOver={watch()?.tookOver}
                onTakeOver={() => void open(kind(), true)}
                canTypePassword={kind() === "console" && !!p.m.console_sign_in?.has_password}
                onEnded={(ended) => onScreenEnded(kind(), ended)}
                kinds={availableKinds(list())}
                onSwitch={(k) => void open(k)}
                resume={untrack(() => {
                  const ph = phase();
                  return ph.t === "live" || ph.t === "opening" ? ph.resume : undefined;
                })}
                onChoices={(c) => (choices = c)}
                onRestart={() => void restartDesktop()}
                active={active()}
                onMade={() => (shown = true)}
              />
            </Suspense>
          );
        }}
      </Show>

      <Show when={phase().t === "idle"}>
        <Show when={wakeNote()}>
          <p class="muted" role="status" aria-label="Why the screen is closed">
            {wakeNote()}
          </p>
        </Show>
        <Show when={!q.isPending} fallback={<Loading what="the screens" />}>
          <Show when={!q.isError} fallback={<ErrorNotice error={q.error} />}>
            <Chooser
              env={p.env.name}
              busy={!!p.m.operation}
              machine={p.m.name}
              list={list()}
              chosen={chosen()}
              onChoose={setKind}
              focusOpen={used() && active()}
              layouts={layouts.data?.layouts}
              onOpen={(k) => void open(k)}
              onRestart={() => void restartDesktop()}
            />
          </Show>
        </Show>
      </Show>
    </div>
  );
}

function Chooser(p: {
  env: string;
  busy: boolean;
  machine: string;
  list: ScreenInfo[];
  chosen: ScreenKind | undefined;
  onChoose: (k: ScreenKind) => void;
  /** Move the focus to the button: the person is coming back from a screen, not arriving at the page. */
  focusOpen: boolean;
  /** The keyboard layouts, to name the one a running desktop has. */
  layouts?: readonly KeyboardLayout[];
  onOpen: (k: ScreenKind) => void;
  onRestart: () => void;
}) {
  const desktop = () => p.list.find((s) => s.kind === "desktop");
  return (
    <form
      class="stack card card-body screen-chooser"
      onSubmit={(e) => {
        e.preventDefault();
        if (p.chosen) p.onOpen(p.chosen);
      }}
    >
      <fieldset class="stack">
        <legend class="label">Which screen</legend>
        <For each={p.list}>
          {(s) => (
            <label class="check" classList={{ "is-off": !s.available }}>
              <input
                type="radio"
                name="screen-kind"
                value={s.kind}
                checked={p.chosen === s.kind}
                disabled={!s.available}
                onChange={() => p.onChoose(s.kind)}
              />
              <span>
                <strong>{KIND_LABEL[s.kind]}</strong>
                <span class="why">{KIND_ABOUT[s.kind]}</span>
                <Show when={!s.available}>
                  <span class="why screen-reason">
                    Not available: {sentence(s.reason, 300) || "The daemon gave no reason."}
                  </span>
                </Show>
                <Show when={s.kind === "desktop" && s.available && s.running && s.size}>
                  <span class="why">
                    Running now at {s.size!.width} by {s.size!.height}, keyboard layout{" "}
                    {layoutName(p.layouts, s.keymap)}. Closing the screen doesn't stop it.
                  </span>
                </Show>
              </span>
            </label>
          )}
        </For>
      </fieldset>
      <Show when={desktop()?.available && lacksDBus(desktop())}>
        <DBusNotice env={p.env} machine={p.machine} busy={p.busy} />
      </Show>
      <Show when={desktop()?.available && desktop()?.running && desktop()?.outdated}>
        <RestartNotice machine={p.machine} onRestart={p.onRestart} />
      </Show>
      <Show when={desktop()?.available && desktopEnabled(desktop())}>
        <TerminalHint script={desktop()?.profile_script} />
      </Show>
      <div class="row">
        <button type="submit" class="btn primary" disabled={!p.chosen} ref={(el) => p.focusOpen && focusNow(el)}>
          {p.chosen ? `Open the ${p.chosen}` : "No screen to open"}
        </button>
        <span class="hint">The viewer is a WebAssembly program, downloaded the first time you open a screen.</span>
      </div>
    </form>
  );
}
