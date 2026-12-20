import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { keepPreviousData } from "@tanstack/solid-query";
import { useQuery } from "../../api/query";
import { quietData } from "../../lib/quietquery";
import { ApiError, describeError } from "../../api/client";
import { keys } from "../../api/keys";
import { desktopApps, launchDesktop } from "../../api/screens";
import type { DesktopApp } from "../../api/types";
import { cleanText, splitCommand } from "../../lib/screen";
import { launchNote, type Note } from "../../lib/windows";
import { ErrorNotice, Modal } from "../Modal";

/** At most this many apps are drawn; a long list is narrowed by searching. */
const SHOWN = 200;

interface Row {
  app: DesktopApp;
  name: string;
  comment: string;
  /** A window of it is open: choosing it shows that window instead of starting it again. */
  running: boolean;
  windows: number;
}

/** What the guest says about its apps is untrusted: it is shortened and cleaned here, once, before anything shows it. `ranked`: the guest ordered them (a search), keep that order. */
export function appRows(apps: readonly DesktopApp[], ranked = false): Row[] {
  const rows = apps
    .filter((a) => typeof a.id === "string" && a.id !== "" && a.id.length <= 200)
    .map((app) => ({
      app,
      name: cleanText(app.name, 60) || cleanText(app.id, 60),
      comment: cleanText(app.comment, 120),
      running: !!app.running,
      windows: Array.isArray(app.windows) ? app.windows.length : 0,
    }));
  // The guest ranks a search (running ones first, then by how well they match): its order stays. A plain list is by name.
  return ranked ? rows : rows.sort((a, b) => Number(b.running) - Number(a.running) || a.name.localeCompare(b.name));
}

export function filterRows(rows: readonly Row[], search: string): Row[] {
  const q = search.trim().toLowerCase();
  if (!q) return [...rows];
  return rows.filter((r) => r.name.toLowerCase().includes(q) || r.comment.toLowerCase().includes(q));
}

export function AppLauncher(p: {
  env: string;
  machine: string;
  open: boolean;
  onClose: () => void;
  /** What became of the start; the launcher closes itself and the screen gets the keyboard. */
  onLaunched: (note: Note) => void;
  restoreFocus?: () => boolean;
}) {
  const [search, setSearch] = createSignal("");
  const [asked, setAsked] = createSignal("");
  const [pending, setPending] = createSignal<string>();
  const [error, setError] = createSignal<unknown>();
  // The guest searches (it knows every language of an entry and folds width and kana), once the person stopped typing.
  createEffect(() => {
    const s = search().trim();
    const t = setTimeout(() => setAsked(s), s === "" ? 0 : 200);
    onCleanup(() => clearTimeout(t));
  });
  const q = useQuery(() => ({
    queryKey: keys.desktopApps(p.env, p.machine, asked()),
    queryFn: ({ signal }) => desktopApps(p.env, p.machine, { q: asked(), limit: asked() ? 30 : undefined, signal }),
    enabled: p.open,
    staleTime: 0,
    refetchOnMount: "always" as const,
    placeholderData: keepPreviousData,
    retry: false,
  }));
  const data = () => quietData(q); // never suspends: the screen behind the dialog stays in the page
  const rows = createMemo(() => appRows(data()?.apps ?? [], !!asked() && data()?.total !== undefined));
  // An agent that doesn't search lists everything and says no total: the page narrows the list itself.
  const guestSearched = () => !asked() || data()?.total !== undefined;
  const shown = createMemo(() =>
    guestSearched() && asked() === search().trim() ? rows() : filterRows(rows(), search()),
  );

  // Enter pressed before the list for the text in the box is here: the wish to start its first app is kept, and carried out
  // when the answer for exactly that text arrives. It is dropped when the person types on, closes the dialog or picks an
  // app, and when the request fails or finds nothing (the dialog says so). The text it was asked for is what is kept.
  const [waiting, setWaiting] = createSignal<string>();
  const text = () => search().trim();
  /** The list in hand is the guest's answer for exactly what is in the box: not a list for an older text, not a cached one that is being asked again. */
  const settled = () =>
    p.open && !q.isPending && !q.isError && !q.isPlaceholderData && !q.isFetching && asked() === text();
  createEffect(() => {
    const w = waiting();
    if (w === undefined) return;
    if (!p.open || text() !== w) return setWaiting(undefined); // closed, or typed on
    if (asked() === w && q.isError) return setWaiting(undefined); // the dialog says why
    if (!settled()) return;
    setWaiting(undefined);
    const first = shown()[0]; // nothing found: the dialog says "No app matches"
    if (first && !pending()) void start(first);
  });
  function enter() {
    if (pending() || waiting() !== undefined) return; // a second Enter does not start a second app
    if (!settled()) return setWaiting(text());
    const first = shown()[0];
    if (first) void start(first);
  }

  async function start(r: Row) {
    setWaiting(undefined);
    setPending(r.app.id);
    setError(undefined);
    try {
      const opened = await launchDesktop(p.env, p.machine, { app: r.app.id });
      setSearch("");
      p.onLaunched(launchNote(opened, r.name));
    } catch (e) {
      setError(e);
    } finally {
      setPending(undefined);
    }
  }

  return (
    <Modal
      open={p.open}
      onClose={p.onClose}
      title="Start an app"
      restoreFocus={p.restoreFocus}
      description={
        <p>
          Apps the desktop offers, running ones first. The one you pick starts on the desktop, or, if it is running, its
          window is shown.
        </p>
      }
    >
      <div class="field">
        <label for="app-search">Search apps</label>
        <input
          id="app-search"
          class="input"
          type="search"
          autocomplete="off"
          value={search()}
          onInput={(e) => setSearch(e.currentTarget.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.isComposing) {
              e.preventDefault();
              enter();
            }
          }}
          aria-describedby="app-search-hint"
        />
        <span id="app-search-hint" class="hint">
          Press Enter to start the first app in the list. An app that is running is shown, not started again.
        </span>
      </div>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <Show when={waiting() !== undefined}>
        <p class="muted m-0" role="status" aria-label="Waiting to start">
          Starting the first match as soon as the list is here...
        </p>
      </Show>
      <Show
        when={!q.isPending}
        fallback={
          <p class="muted m-0" role="status" aria-label="Loading the apps">
            Asking the machine for its apps...
          </p>
        }
      >
        <Show
          when={!q.isError}
          fallback={
            <div class="notice bad" role="alert" aria-label="The apps could not be listed">
              <div>
                {q.error instanceof ApiError && q.error.status === 409
                  ? "The desktop can't list apps now: "
                  : "The apps couldn't be listed: "}
                {describeError(q.error)}
              </div>
            </div>
          }
        >
          <Show
            when={rows().length > 0}
            fallback={
              <p class="m-0">
                This desktop doesn't list any apps. To get some, install a program that comes with a desktop entry (a{" "}
                <span class="mono">.desktop</span> file), such as a browser or a terminal emulator, with the machine's
                package manager, and open this list again. You can also run a command.
              </p>
            }
          >
            <Show
              when={shown().length > 0}
              fallback={
                <p class="m-0" role="status" aria-label="Search result">
                  No app matches "{cleanText(search(), 40)}".
                </p>
              }
            >
              <ul class="app-list" aria-label="Apps">
                <For each={shown().slice(0, SHOWN)}>
                  {(r) => (
                    <li>
                      <button type="button" class="app" disabled={!!pending()} onClick={() => void start(r)}>
                        <span class="app-top">
                          <span class="app-name">{r.name}</span>
                          <Show when={r.running}>
                            <span class="app-running">Running{r.windows > 1 ? `, ${r.windows} windows` : ""}</span>
                          </Show>
                        </span>
                        <Show when={r.comment}>
                          <span class="hint app-comment">{r.comment}</span>
                        </Show>
                      </button>
                    </li>
                  )}
                </For>
              </ul>
              <Show when={shown().length > SHOWN}>
                <p class="hint m-0">
                  Showing the first {SHOWN} of {shown().length}. Search to narrow the list.
                </p>
              </Show>
            </Show>
          </Show>
        </Show>
      </Show>
      <div class="dialog-foot">
        <button type="button" class="btn" onClick={p.onClose}>
          Close
        </button>
      </div>
    </Modal>
  );
}

export function RunCommand(p: {
  env: string;
  machine: string;
  open: boolean;
  onClose: () => void;
  onLaunched: (note: Note) => void;
  restoreFocus?: () => boolean;
}) {
  const [line, setLine] = createSignal("");
  const [tried, setTried] = createSignal(false);
  const [pending, setPending] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const parsed = createMemo(() => splitCommand(line()));
  const problem = () => (tried() ? parsed().error : undefined);
  // A refusal from the daemon that points at the command.
  const server = () =>
    error() instanceof ApiError
      ? (error() as ApiError).fields.find((f) => f.pointer.startsWith("/command"))?.reason
      : undefined;

  async function run(e: Event) {
    e.preventDefault();
    setTried(true);
    setError(undefined);
    if (parsed().error) return document.getElementById("run-command")?.focus();
    setPending(true);
    try {
      const opened = await launchDesktop(p.env, p.machine, { command: parsed().args });
      const name = cleanText(parsed().args[0], 60);
      setLine("");
      setTried(false);
      p.onLaunched(launchNote(opened, name));
    } catch (err) {
      setError(err);
      document.getElementById("run-command")?.focus();
    } finally {
      setPending(false);
    }
  }
  function close() {
    setError(undefined);
    setTried(false);
    p.onClose();
  }

  return (
    <Modal
      open={p.open}
      onClose={close}
      title="Run a command"
      restoreFocus={p.restoreFocus}
      description={
        <p>
          Starts a program on the desktop as the machine's login user. It is not a shell: there are no pipes,
          redirections or variables.
        </p>
      }
    >
      <form class="stack" onSubmit={run} novalidate>
        <div class="field">
          <label for="run-command">Command</label>
          <input
            id="run-command"
            class="input mono"
            autocomplete="off"
            spellcheck={false}
            value={line()}
            onInput={(e) => setLine(e.currentTarget.value)}
            aria-invalid={problem() || server() ? "true" : undefined}
            aria-describedby={problem() || server() ? "run-command-error run-command-hint" : "run-command-hint"}
          />
          <span id="run-command-hint" class="hint">
            Separate arguments with spaces. Use quotes around an argument that has spaces, as in{" "}
            <span class="mono">foot -T "my terminal"</span>.
          </span>
          <Show when={problem() ?? server()}>
            {(m) => (
              <span id="run-command-error" class="field-error">
                {m()}
              </span>
            )}
          </Show>
        </div>
        <Show when={error() && !server()}>{(e) => <ErrorNotice error={e()} />}</Show>
        <div class="dialog-foot">
          <button type="button" class="btn" onClick={close}>
            Cancel
          </button>
          <button type="submit" class="btn primary" disabled={pending()}>
            {pending() ? "Starting..." : "Run"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
