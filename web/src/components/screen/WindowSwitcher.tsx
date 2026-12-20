import { createEffect, createMemo, createSignal, For, on, onCleanup, Show } from "solid-js";
import { createStore, reconcile } from "solid-js/store";
import { useQuery } from "../../api/query";
import { quietData } from "../../lib/quietquery";
import { ApiError, describeError } from "../../api/client";
import { keys } from "../../api/keys";
import { closeDesktopWindow, desktopApps, desktopWindows, switchDesktopWindow } from "../../api/screens";
import type { DesktopWindows } from "../../api/types";
import { startWindowPoll } from "../../lib/windowpoll";
import { appNames, closeNote, focusedRow, type Note, windowTree, type WinRow } from "../../lib/windows";
import { cleanOutput } from "../../lib/windows";

/** What became of the last thing asked of the desktop: a start, a close. Guest text in it is already clean. */
export function NoteView(p: { note: Note | undefined; onDismiss?: () => void }) {
  return (
    <Show when={p.note}>
      {(n) => (
        <div class="win-note" role="status" aria-label="Last request">
          <div class="row">
            <span
              classList={{
                "note-warn": n().tone === "warn",
                "note-info": n().tone === "info",
              }}
            >
              {n().text}
            </span>
            <Show when={p.onDismiss}>
              <button
                type="button"
                class="btn small over-x"
                aria-label="Dismiss this message"
                onClick={() => p.onDismiss!()}
              >
                ×
              </button>
            </Show>
          </div>
          <Show when={n().output}>
            <p class="hint">It printed:</p>
            <pre class="win-output mono">{cleanOutput(n().output)}</pre>
          </Show>
        </div>
      )}
    </Show>
  );
}

/**
 * The windows of a desktop: a list in a stable order, each with its application, its title and a mark for the one that
 * has the keyboard, dialogs under their window. A click raises a window and gives it the keyboard, and the keyboard
 * goes back to the screen. Titles are the guest's, untrusted text.
 */
export function WindowSwitcher(p: {
  env: string;
  machine: string;
  /** Gives the keyboard to the screen. */
  focusScreen: () => void;
  setNote: (n: Note | undefined) => void;
  /** Registered by the switcher: LiveScreen calls it after it started something, to look at the list again. */
  registerRefresh?: (f: () => void) => void;
  /** False while the screen is kept out of sight (another tab is shown): the list is not asked for then, and is on return. */
  active?: () => boolean;
  /** A watch: the list is shown and nothing in it acts (no raising, no closing). */
  readOnly?: boolean;
}) {
  const [list, setList] = createSignal<DesktopWindows>();
  const [problem, setProblem] = createSignal<unknown>();
  const [busy, setBusy] = createSignal<number>();

  // The menu's names for the applications: asked once, and again when a window of an application it doesn't know
  // appears (an application installed since).
  const [askedFor, setAskedFor] = createSignal("");
  const apps = useQuery(() => ({
    queryKey: keys.desktopApps(p.env, p.machine, `names-${askedFor()}`),
    queryFn: ({ signal }) => desktopApps(p.env, p.machine, { signal }),
    staleTime: 60_000,
    retry: false,
  }));
  const names = createMemo(() => appNames(quietData(apps)?.apps));
  const tree = createMemo(() => windowTree(list()?.windows, names()));
  // The rows are kept, not made again, when the list changes: a button keeps its place in the page, and the keyboard
  // focus on it, while the windows around it come and go and while the menu's names arrive.
  const [rows, setRows] = createStore<{ list: WinRow[] }>({ list: [] });
  createEffect(() => setRows("list", reconcile(tree().rows, { key: "id", merge: true })));
  const focused = createMemo(() => focusedRow(tree().rows));
  const total = () => tree().shown;

  let lookAgain: (() => void) | undefined;
  const poll = startWindowPoll({
    fetch: (o) => desktopWindows(p.env, p.machine, o),
    visible: () => document.visibilityState !== "hidden" && (p.active?.() ?? true),
    onList: (l) => {
      setList(l);
      setProblem(undefined);
      const unknown = l.windows.map((w) => w.app).filter((a): a is string => !!a && !names().byId.has(a));
      if (unknown.length > 0 && apps.isSuccess) setAskedFor(unknown.sort().join(","));
    },
    onProblem: (e) => setProblem(e),
    onVisibility: (f) => {
      lookAgain = f;
      document.addEventListener("visibilitychange", f);
      return () => document.removeEventListener("visibilitychange", f);
    },
  });
  onCleanup(() => poll.stop());
  createEffect(
    on(
      () => p.active?.() ?? true,
      () => lookAgain?.(),
      { defer: true },
    ),
  );
  p.registerRefresh?.(() => poll.refresh());

  async function raise(r: WinRow) {
    setBusy(r.id);
    p.setNote(undefined);
    try {
      await switchDesktopWindow(p.env, p.machine, r.id);
      p.focusScreen();
    } catch (e) {
      if (e instanceof ApiError && e.code === "user_busy")
        p.setNote({
          tone: "warn",
          text: "Someone is moving or resizing a window with the pointer. Try again in a moment.",
        });
      else if (e instanceof ApiError && e.status === 404) p.setNote({ tone: "warn", text: `${r.label} is gone.` });
      else
        p.setNote({
          tone: "warn",
          text: `The window wasn't shown: ${describeError(e)}`,
        });
    } finally {
      setBusy(undefined);
      poll.refresh();
    }
  }

  async function close(r: WinRow) {
    setBusy(r.id);
    p.setNote(undefined);
    try {
      const c = await closeDesktopWindow(p.env, p.machine, r.id);
      p.setNote(closeNote(c, r.label));
      p.focusScreen(); // a program that asks something is answered in the screen
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) p.setNote({ tone: "info", text: `${r.label} is already gone.` });
      else
        p.setNote({
          tone: "warn",
          text: `The window wasn't closed: ${describeError(e)}`,
        });
    } finally {
      setBusy(undefined);
      poll.refresh();
    }
  }

  const Item = (q: { r: WinRow }) => {
    const label = () => (
      <>
        <span class="truncate-1 win-app">{q.r.app}</span>
        <Show when={q.r.title && q.r.title !== q.r.app}>
          {" "}
          <span class="truncate-1 win-title" dir="auto">
            {q.r.title}
          </span>
        </Show>
        <Show when={q.r.modal}>
          <span class="sr-only">, dialog</span>
        </Show>
        <Show when={q.r.focused}>
          <span class="win-key" aria-hidden="true">
            keyboard
          </span>
          <span class="sr-only">, has the keyboard</span>
        </Show>
      </>
    );
    return (
      <li class="win" classList={{ "is-focused": q.r.focused }}>
        <div class="win-row">
          <Show
            when={!p.readOnly}
            fallback={
              <span class="win-main win-ro" title={q.r.label} aria-current={q.r.focused ? "true" : undefined}>
                {label()}
              </span>
            }
          >
            <button
              type="button"
              class="win-main"
              disabled={busy() !== undefined}
              aria-current={q.r.focused ? "true" : undefined}
              title={q.r.label}
              onClick={() => void raise(q.r)}
            >
              {label()}
            </button>
            <button
              type="button"
              class="win-close"
              disabled={busy() !== undefined}
              aria-label={`Close ${q.r.label}`}
              title={`Close ${q.r.label}`}
              onClick={() => void close(q.r)}
            >
              <span aria-hidden="true">×</span>
            </button>
          </Show>
        </div>
        <Show when={q.r.children.length > 0}>
          <ul class="win-children" aria-label={`Dialogs of ${q.r.label}`}>
            <For each={q.r.children}>{(c) => <Item r={c} />}</For>
          </ul>
        </Show>
      </li>
    );
  };

  return (
    <section class="win-panel" aria-label="Windows">
      <div class="win-head">
        <h2 class="section-title">Windows</h2>
        <Show when={list()}>
          <span class="hint">{total() === 0 ? "none open" : `${total()} open`}</span>
        </Show>
      </div>
      <Show when={!list() && !problem()}>
        <p class="truncate-1 muted" role="status" aria-label="Loading the windows">
          Asking the desktop for its windows...
        </p>
      </Show>
      <Show when={problem()}>
        <p
          class="truncate-1 note-warn"
          role="status"
          aria-label="Windows list"
          title={`The list of windows can't be updated now: ${describeError(problem())} It is asked for again by itself.`}
        >
          The list of windows can't be updated now: {describeError(problem())} It is asked for again by itself.
        </p>
      </Show>
      <Show when={list()}>
        <Show
          when={rows.list.length > 0}
          fallback={
            <p class="truncate-1" role="status" aria-label="Windows list">
              No windows are open.
              {p.readOnly ? "" : " Start an app to open one."}
            </p>
          }
        >
          <ul class="win-list" aria-label="Open windows" data-clip-ok>
            <For each={rows.list}>{(r) => <Item r={r} />}</For>
          </ul>
        </Show>
        <Show when={list()?.truncated || tree().hidden > 0}>
          <span class="hint" title="More windows are open than are listed here.">
            More are open
          </span>
        </Show>
      </Show>
      <p class="sr-only" role="status" aria-label="Keyboard">
        {focused() ? `The keyboard is in ${focused()!.label}.` : ""}
      </p>
    </section>
  );
}
