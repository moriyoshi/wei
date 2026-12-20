import { createEffect, createMemo, createSignal, For, on, onCleanup, onMount, Show } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { useQuery } from "../api/query";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { createTerminalTicket, terminalURL } from "../api/actions";
import { describeError } from "../api/client";
import { keys } from "../api/keys";
import {
  createWebTerminal,
  endWebTerminal,
  getWebTerminal,
  isMissing,
  listWebTerminals,
  webTerminalURL,
} from "../api/webterminals";
import { TrueColorFilter } from "../lib/colors";
import { relativeTime } from "../lib/format";
import { effectiveTheme } from "../lib/theme";
import {
  endedWords,
  exitWords,
  keptHint,
  parseControl,
  pickUp,
  rememberedSession,
  rememberSession,
  retryDelay,
} from "../lib/webterminal";
import { ConfirmDialog } from "./Modal";
import { Notice } from "./ui";
import { baseOptions, neutralizeSideEffects, xtermTheme } from "./xtermTheme";

type Phase = "connecting" | "open" | "closed" | "failed" | "ended";
/** `legacy` is a daemon that doesn't keep terminals: the shell then ends with its connection. */
type Mode = "unknown" | "kept" | "legacy";

const time = (iso: string | undefined) =>
  iso ? new Date(iso).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) : "";

/**
 * Interactive shell over the contract's WebSocket. The machine must be running.
 * While `active` is false the view is hidden and the shell goes on.
 *
 * The shell is kept by the daemon (web-terminals): a reload or a visit to another page attaches to the same one, which
 * repaints its screen and the lines that had scrolled off. Which one is remembered per machine in sessionStorage, so a new
 * tab starts its own. A daemon that doesn't have the routes (404) gets the old terminal.
 */
export default function TerminalView(p: { env: string; machine: string; active: boolean }) {
  let host!: HTMLDivElement;
  let bar!: HTMLDivElement;
  let term: Terminal | undefined;
  let fit: FitAddon | undefined;
  let ws: WebSocket | undefined;
  let attempt = 0;
  let retries = 0;
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  const qc = useQueryClient();
  const [mode, setMode] = createSignal<Mode>("unknown");
  const [phase, setPhase] = createSignal<Phase>("connecting");
  const [detail, setDetail] = createSignal("");
  const [current, setCurrent] = createSignal<string>();
  /** What a session that has ended says, in words. */
  const [final, setFinal] = createSignal("");
  /** Something to know about how this session began, such as that the one before it ended. */
  const [note, setNote] = createSignal("");
  const [viewers, setViewers] = createSignal(1);
  const [sized, setSized] = createSignal<{ cols: number; rows: number }>();
  const [lost, setLost] = createSignal(false);
  /** A shell that exited by itself stays in the daemon's list for a few minutes: New session takes it out. */
  let exitedId: string | undefined;
  const [confirmEnd, setConfirmEnd] = createSignal(false);
  const [ending, setEnding] = createSignal(false);
  const enc = new TextEncoder();
  let colours = new TrueColorFilter();

  const sessions = useQuery(() => ({
    queryKey: keys.webTerminals(p.env, p.machine),
    queryFn: ({ signal }) => listWebTerminals(p.env, p.machine, signal),
    enabled: mode() === "kept",
    refetchInterval: p.active ? 15_000 : false,
    staleTime: 5_000,
    retry: false,
  }));
  const others = createMemo(() => pickUp(sessions.data?.terminals, current()));
  const refreshList = () => void qc.invalidateQueries({ queryKey: keys.webTerminals(p.env, p.machine) });

  function blank() {
    colours = new TrueColorFilter();
    term?.reset();
    setViewers(1);
    setSized(undefined);
    setLost(false);
  }
  function failed(why: string) {
    setPhase("failed");
    setDetail(why);
  }

  // ---- the old terminal: ends with its connection ----------------------------------------------------------------
  async function connectLegacy() {
    const mine = ++attempt;
    ws?.close();
    setPhase("connecting");
    setDetail("");
    blank();
    let ticket: string;
    try {
      ticket = (await createTerminalTicket(p.env, p.machine)).token;
    } catch (e) {
      if (mine !== attempt) return;
      return failed(describeError(e));
    }
    if (mine !== attempt || !term) return;
    fit?.fit();
    const sock = new WebSocket(terminalURL(p.env, p.machine, ticket, term.cols, term.rows));
    sock.binaryType = "arraybuffer";
    ws = sock;
    let exit: number | undefined;
    sock.onopen = () => {
      if (mine !== attempt) return;
      setPhase("open");
      term?.focus();
    };
    sock.onmessage = (ev) => {
      if (typeof ev.data === "string") {
        try {
          const m = JSON.parse(ev.data) as { exit?: number };
          if (typeof m.exit === "number") exit = m.exit;
        } catch {
          // Ignore control messages we don't know.
        }
        return;
      }
      term?.write(colours.push(new Uint8Array(ev.data as ArrayBuffer)));
    };
    sock.onclose = () => {
      if (mine !== attempt) return;
      setPhase("closed");
      setDetail(exit !== undefined ? `The shell exited with status ${exit}.` : "The connection closed.");
    };
    sock.onerror = () => {
      if (mine !== attempt) return;
      setDetail("The connection failed. The machine may have stopped.");
    };
  }

  // ---- the kept terminal ------------------------------------------------------------------------------------------
  /** Attaches to a session: the screen is made blank, and what the daemon repaints is written onto it. `mine` is this try's number. */
  async function open(id: string, mine: number) {
    clearTimeout(retryTimer);
    ws?.close();
    ws = undefined;
    setCurrent(id);
    rememberSession(p.env, p.machine, id);
    setPhase("connecting");
    setDetail("");
    setFinal("");
    blank();
    let ticket: string;
    try {
      ticket = (await createTerminalTicket(p.env, p.machine)).token; // a new one for every attach
    } catch (e) {
      if (mine !== attempt) return;
      return failed(describeError(e));
    }
    if (mine !== attempt || !term) return;
    fit?.fit();
    const sock = new WebSocket(webTerminalURL(p.env, p.machine, id, ticket, term.cols, term.rows));
    sock.binaryType = "arraybuffer";
    ws = sock;
    let finished: string | undefined;
    sock.onopen = () => {
      if (mine !== attempt) return;
      retries = 0;
      setPhase("open");
      term?.focus();
    };
    sock.onmessage = (ev) => {
      if (mine !== attempt) return;
      if (typeof ev.data !== "string") {
        term?.write(colours.push(new Uint8Array(ev.data as ArrayBuffer)));
        return;
      }
      const m = parseControl(ev.data);
      if (!m) return; // a message this page doesn't know
      if ("viewers" in m) setViewers(m.viewers);
      else if ("size" in m) setSized(m.size);
      else if ("lost" in m) setLost(true);
      else if ("exit" in m) {
        finished = exitWords(m.exit);
        exitedId = id;
      } else {
        finished = endedWords(m.ended);
        rememberSession(p.env, p.machine, undefined);
      }
    };
    sock.onclose = () => {
      if (mine !== attempt) return;
      ws = undefined;
      refreshList();
      if (finished !== undefined) {
        setPhase("ended");
        setDetail("");
        setFinal(finished);
        return;
      }
      // The connection dropped. The daemon keeps the shell, so go back to it.
      retryLater(mine);
    };
  }

  function retryLater(mine: number) {
    const wait = retryDelay(retries);
    if (wait === undefined) {
      retries = 0;
      setPhase("closed");
      setDetail("The connection was lost. The shell is still on the machine for a while: Reconnect goes back to it.");
      return;
    }
    retries++;
    setPhase("connecting");
    setDetail("The connection dropped. Reconnecting...");
    retryTimer = setTimeout(() => void resume(mine), wait);
  }

  /** Back to the session after a drop: if the daemon has forgotten it (it was restarted), a new one starts and says so. */
  async function resume(mine: number) {
    if (mine !== attempt) return;
    const id = current();
    if (!id) return void start();
    try {
      await getWebTerminal(p.env, p.machine, id);
    } catch (e) {
      if (mine !== attempt) return;
      if (isMissing(e)) {
        rememberSession(p.env, p.machine, undefined);
        setNote("The shell that was here is gone (the daemon was restarted, or it ended). This is a new one.");
        return void startNew(mine);
      }
      return retryLater(mine);
    }
    if (mine !== attempt) return;
    void open(id, mine);
  }

  async function startNew(mine: number) {
    try {
      fit?.fit();
      const t = await createWebTerminal(p.env, p.machine, { cols: term?.cols ?? 80, rows: term?.rows ?? 24 });
      if (mine !== attempt) return;
      refreshList();
      void open(t.id, mine);
    } catch (e) {
      if (mine !== attempt) return;
      failed(describeError(e));
      refreshList();
    }
  }

  /** The way in: the session this tab used for the machine, or a new one. */
  async function start() {
    const mine = ++attempt;
    clearTimeout(retryTimer);
    ws?.close();
    ws = undefined;
    setPhase("connecting");
    setDetail("");
    setFinal("");
    setNote("");
    blank();
    let list;
    try {
      list = await listWebTerminals(p.env, p.machine);
    } catch (e) {
      if (mine !== attempt) return;
      if (isMissing(e)) {
        setMode("legacy");
        return void connectLegacy();
      }
      return failed(describeError(e));
    }
    if (mine !== attempt) return;
    setMode("kept");
    qc.setQueryData(keys.webTerminals(p.env, p.machine), list);
    const have = list.terminals.find((t) => t.id === rememberedSession(p.env, p.machine));
    // One that is running, or whose shell exited while the page was away, is shown as it is.
    if (have && have.state !== "ended") return void open(have.id, mine);
    if (have) setNote(`${endedWords(have.reason)} This is a new session.`);
    await startNew(mine);
  }

  function newSession() {
    const old = current();
    const mine = ++attempt;
    clearTimeout(retryTimer);
    ws?.close();
    ws = undefined;
    // A shell that exited stays in the list for a few minutes: take it out, as there is no use for it now.
    if (old && old === exitedId)
      void endWebTerminal(p.env, p.machine, old)
        .catch(() => {})
        .then(refreshList);
    exitedId = undefined;
    rememberSession(p.env, p.machine, undefined);
    setCurrent(undefined);
    setFinal("");
    setNote("");
    setPhase("connecting");
    blank();
    void startNew(mine);
  }

  /** Asks the daemon whether a full-screen program shows, and only then asks the person. */
  async function askEnd() {
    const id = current();
    if (!id) return;
    try {
      if ((await getWebTerminal(p.env, p.machine, id)).full_screen) return setConfirmEnd(true);
    } catch {
      // It may be gone already; ending it says so.
    }
    await doEnd().catch(() => {});
  }

  async function doEnd() {
    const id = current();
    if (!id) return;
    setEnding(true);
    try {
      await endWebTerminal(p.env, p.machine, id);
    } catch (e) {
      setEnding(false);
      setDetail(describeError(e));
      throw e;
    }
    setEnding(false);
    ++attempt;
    clearTimeout(retryTimer);
    ws?.close();
    ws = undefined;
    rememberSession(p.env, p.machine, undefined);
    setPhase("ended");
    setDetail("");
    setFinal(endedWords("ended by a person"));
    refreshList();
  }

  function reconnect() {
    const id = current();
    retries = 0;
    if (!id || mode() !== "kept") return void start();
    const mine = ++attempt;
    void resume(mine);
  }

  function pick(id: string) {
    setNote("");
    void open(id, ++attempt);
  }

  onMount(() => {
    term = new Terminal({ ...baseOptions(effectiveTheme()), scrollback: 5000, cursorBlink: true });
    neutralizeSideEffects(term);
    fit = new FitAddon();
    term.loadAddon(fit);
    term.open(host);
    term.textarea?.setAttribute("aria-label", "Terminal input");
    // Shift+Escape leaves the terminal, since Tab belongs to the shell.
    term.attachCustomKeyEventHandler((e) => {
      if (e.type === "keydown" && e.key === "Escape" && e.shiftKey) {
        bar.querySelector<HTMLButtonElement>("button:not(:disabled)")?.focus();
        return false;
      }
      return true;
    });
    const data = term.onData((s) => {
      if (ws?.readyState === WebSocket.OPEN) ws.send(enc.encode(s));
    });
    const resize = term.onResize(({ cols, rows }) => {
      if (ws?.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ resize: { cols, rows } }));
    });
    const ro = new ResizeObserver(() => {
      // A hidden terminal has no size. The shell must not hear about that: programs would redraw for it.
      if (!host.clientWidth || !host.clientHeight) return;
      try {
        fit?.fit();
      } catch {
        // Not laid out yet.
      }
    });
    ro.observe(host);
    fit.fit();
    void start();
    onCleanup(() => {
      attempt++;
      clearTimeout(retryTimer);
      ro.disconnect();
      data.dispose();
      resize.dispose();
      // Only this page's connection ends: the daemon keeps the shell.
      ws?.close();
      term?.dispose();
      term = undefined;
    });
  });

  createEffect(() => {
    const mode = effectiveTheme();
    if (term) term.options.theme = xtermTheme(mode);
  });

  // Back from another tab: type on where you were.
  createEffect(
    on(
      () => p.active,
      (now) => {
        if (!now || phase() !== "open") return;
        // A press on the tab focuses the tab after this has run, so wait a frame. Somebody who
        // walks along the tabs with the arrow keys keeps the focus there.
        requestAnimationFrame(() => {
          if (p.active && !document.activeElement?.matches("[role=tab]:focus-visible")) term?.focus();
        });
      },
      { defer: true },
    ),
  );

  const badge = () =>
    phase() === "connecting"
      ? "Connecting..."
      : phase() === "open"
        ? "Connected"
        : phase() === "closed"
          ? "Closed"
          : phase() === "ended"
            ? "Ended"
            : "Not connected";

  return (
    <div class="stack term-tab">
      <div class="logbar" ref={bar}>
        <span class="badge" classList={{ ok: phase() === "open", bad: phase() === "failed" }} role="status">
          {badge()}
        </span>
        <Show when={detail()}>
          <span class="hint" role="status">
            {detail()}
          </span>
        </Show>
        <span class="ml-auto" />
        <Show
          when={mode() === "kept"}
          fallback={
            <button
              type="button"
              class="btn small"
              disabled={phase() === "connecting"}
              onClick={() => void connectLegacy()}
            >
              {phase() === "open" ? "Restart session" : "Reconnect"}
            </button>
          }
        >
          <Show when={phase() === "closed" || phase() === "failed" || lost()}>
            <button type="button" class="btn small" onClick={reconnect}>
              {lost() && phase() === "open" ? "Repaint" : "Reconnect"}
            </button>
          </Show>
          <Show when={phase() === "ended"}>
            <button type="button" class="btn small primary" onClick={newSession}>
              New session
            </button>
          </Show>
          <Show when={phase() !== "ended" && current()}>
            <button
              type="button"
              class="btn small"
              disabled={ending() || phase() === "connecting"}
              onClick={() => void askEnd()}
            >
              End session
            </button>
          </Show>
        </Show>
      </div>
      <Show when={final()}>
        <Notice tone="info" role="status" label="Session ended">
          {final()}
        </Notice>
      </Show>
      <Show when={note()}>
        <Notice tone="info" role="status" label="About this session">
          {note()}
        </Notice>
      </Show>
      <div class="logbox term">
        <div ref={host} class="term-host" />
      </div>
      <Show when={mode() === "kept" && viewers() > 1}>
        <p class="hint m-0" role="status">
          This session is open in another tab or window as well: both may type.
        </p>
      </Show>
      <Show when={sized()}>
        {(s) => (
          <p class="hint m-0" role="status">
            The terminal is {s().cols} by {s().rows}, the size another viewer set. Typing here, or resizing this window,
            sets it to this window's size.
          </p>
        )}
      </Show>
      <Show when={mode() === "kept" && lost()}>
        <p class="hint m-0" role="status">
          Some output was skipped because this page was too slow to follow it. Repaint shows the screen as it is.
        </p>
      </Show>
      <p class="hint m-0">
        {mode() === "kept"
          ? keptHint(sessions.data?.detach_minutes)
          : "The session stays open while you use this machine's other tabs. Leaving the page ends it. Press Shift+Escape to move focus out of the terminal."}
      </p>
      <Show when={mode() === "kept" && others().length > 0}>
        <section class="stack" aria-labelledby="web-term-others">
          <h2 id="web-term-others" class="section-title">
            Sessions on this machine
          </h2>
          <ul class="web-term-list" aria-label="Other sessions on this machine">
            <For each={others()}>
              {(t) => (
                <li class="web-term">
                  <span class="web-term-what">
                    Started {relativeTime(t.created_at)}, last used {relativeTime(t.last_used_at)}.{" "}
                    {t.viewers > 0
                      ? "It is open in another tab now."
                      : t.expires_at
                        ? `Nobody is looking at it; it ends at ${time(t.expires_at)} if nobody comes back.`
                        : "Nobody is looking at it."}
                    {t.full_screen ? " A full-screen program shows." : ""}
                  </span>
                  <button
                    type="button"
                    class="btn small"
                    aria-label={`Use this session, started ${relativeTime(t.created_at)}`}
                    onClick={() => pick(t.id)}
                  >
                    Use this session
                  </button>
                </li>
              )}
            </For>
          </ul>
        </section>
      </Show>
      <ConfirmDialog
        open={confirmEnd()}
        onClose={() => setConfirmEnd(false)}
        title="End this session?"
        confirmLabel="End session"
        danger
        onConfirm={() => doEnd()}
      >
        A full-screen program (an editor or a pager, say) is showing in it. Ending the session closes it without saving
        anything.
      </ConfirmDialog>
    </div>
  );
}
