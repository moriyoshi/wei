import { createEffect, createSignal, onCleanup, onMount, Show } from "solid-js";
import { Terminal } from "@xterm/xterm";
import { useQueryClient } from "@tanstack/solid-query";
import { watchTicket, watchURL } from "../../api/ai";
import { describeError } from "../../api/client";
import { keys } from "../../api/keys";
import type { TerminalSession } from "../../api/types";
import { TrueColorFilter } from "../../lib/colors";
import { withReason } from "../../lib/screen";
import { effectiveTheme } from "../../lib/theme";
import { baseOptions, neutralizeSideEffects, xtermTheme } from "../xtermTheme";
import { Badge } from "../ui";

type Phase = "connecting" | "open" | "over" | "failed";

/**
 * A live view of a terminal that an AI client holds. It is read-only until the person takes the keyboard,
 * and then only the person types; "Give back" returns it. The terminal keeps the size the AI client gave it,
 * so that what is drawn is what the program drew.
 */
export default function WatchTerminal(p: { session: TerminalSession; onEnd: () => void }) {
  const qc = useQueryClient();
  let host!: HTMLDivElement;
  let takeBtn: HTMLButtonElement | undefined;
  let term: Terminal | undefined;
  let ws: WebSocket | undefined;
  let attempt = 0;
  const enc = new TextEncoder();
  const [phase, setPhase] = createSignal<Phase>("connecting");
  const [detail, setDetail] = createSignal("");
  const [mine, setMine] = createSignal(false); // I have the keyboard
  const [asked, setAsked] = createSignal(false); // I asked for it and wait to hear
  const [controller, setController] = createSignal<"client" | "person">(p.session.controller);
  const [lost, setLost] = createSignal(0);
  let colours = new TrueColorFilter();
  let wantFocus = false;

  // The list on the page shows who has the keyboard too. What this view has just heard is set in its row at once, so
  // that the two places agree, and the list is asked again for the rest. It is not asked before the daemon has
  // announced the change: an answer made before it would put the old keyboard holder back.
  const syncList = (changes: Partial<TerminalSession> = {}) => {
    qc.setQueryData<TerminalSession[]>(keys.terminalSessions, (list) =>
      list?.map((s) => (s.id === p.session.id ? { ...s, ...changes } : s)),
    );
    void qc.invalidateQueries({ queryKey: keys.terminalSessions });
  };

  async function connect() {
    const me = ++attempt;
    ws?.close();
    setPhase("connecting");
    setDetail("");
    setMine(false);
    setAsked(false);
    colours = new TrueColorFilter();
    term?.reset();
    let ticket: string;
    try {
      ticket = (await watchTicket(p.session.id)).token;
    } catch (e) {
      if (me !== attempt) return;
      setPhase("failed");
      setDetail(describeError(e));
      return;
    }
    if (me !== attempt || !term) return;
    const sock = new WebSocket(watchURL(p.session.id, ticket));
    sock.binaryType = "arraybuffer";
    ws = sock;
    sock.onopen = () => me === attempt && setPhase("open");
    sock.onmessage = (ev) => {
      if (me !== attempt) return;
      if (typeof ev.data !== "string") {
        term?.write(colours.push(new Uint8Array(ev.data as ArrayBuffer)));
        return;
      }
      let m: {
        lost?: number;
        exit?: number;
        ended?: string;
        controller?: string;
      };
      try {
        m = JSON.parse(ev.data);
      } catch {
        return;
      }
      if (typeof m.lost === "number") setLost((n) => n + m.lost!);
      if (m.controller === "client" || m.controller === "person") {
        setController(m.controller);
        syncList({ controller: m.controller });
        // "A person" is me only if I asked; otherwise it is someone else, in another tab or window.
        setMine(m.controller === "person" && asked());
        if (m.controller === "client") {
          setAsked(false);
          if (wantFocus) {
            wantFocus = false;
            queueMicrotask(() => takeBtn?.focus());
          }
        }
      }
      if (typeof m.exit === "number") {
        setPhase("over");
        syncList({ state: "exited", exit_code: m.exit });
        setDetail(`The shell exited with status ${m.exit}.`);
      } else if (typeof m.ended === "string") {
        setPhase("over");
        syncList({ state: "ended", reason: m.ended });
        setDetail(withReason("The terminal ended", m.ended, 160));
      }
    };
    sock.onclose = () => {
      if (me !== attempt) return;
      setMine(false);
      if (phase() !== "over") {
        setPhase("failed");
        setDetail("The connection closed.");
        void qc.invalidateQueries({ queryKey: keys.terminalSessions });
      }
    };
  }

  const send = (m: object) => ws?.readyState === WebSocket.OPEN && ws.send(JSON.stringify(m));
  const takeOver = () => {
    setAsked(true);
    send({ take_over: true });
    term?.focus();
  };
  const giveBack = () => {
    setAsked(false);
    setMine(false);
    send({ release: true });
    // The button that was pressed goes away; its replacement can take the focus once the daemon has
    // announced the change, because until then it is off.
    wantFocus = true;
  };

  onMount(() => {
    term = new Terminal({
      ...baseOptions(effectiveTheme()),
      cols: p.session.cols,
      rows: p.session.rows,
      scrollback: 2000,
      disableStdin: true,
    });
    neutralizeSideEffects(term);
    term.open(host);
    term.textarea?.setAttribute("aria-label", "Terminal input, while you have the keyboard");
    term.attachCustomKeyEventHandler((e) => {
      if (e.type === "keydown" && e.key === "Escape" && e.shiftKey) {
        takeBtn?.focus();
        return false;
      }
      return true;
    });
    // Only the keyboard's own input goes on, and only to a terminal the person holds.
    const data = term.onData((s) => {
      if (mine() && ws?.readyState === WebSocket.OPEN) ws.send(enc.encode(s));
    });
    void connect();
    onCleanup(() => {
      attempt++;
      data.dispose();
      ws?.close();
      term?.dispose();
      term = undefined;
    });
  });
  createEffect(() => {
    const m = effectiveTheme();
    if (term) term.options.theme = xtermTheme(m);
  });
  createEffect(() => {
    if (term) term.options.disableStdin = !mine();
  });

  const live = () => phase() === "open";
  return (
    <div class="stack">
      <div class="row logbar">
        <Badge tone={live() ? "ok" : phase() === "failed" ? "bad" : ""} role="status">
          {phase() === "connecting"
            ? "Connecting..."
            : live()
              ? "Watching"
              : phase() === "over"
                ? "Over"
                : "Not connected"}
        </Badge>
        <span class="hint" role="status">
          <Show when={live()}>
            {mine()
              ? "You have the keyboard. The AI client can't type until you give it back."
              : controller() === "person"
                ? "Someone else has the keyboard."
                : "The AI client has the keyboard. You are only watching."}
          </Show>
          <Show when={detail()}>{detail()}</Show>
        </span>
        <span class="ml-auto" />
        <Show
          when={mine()}
          fallback={
            <button
              ref={takeBtn}
              type="button"
              class="btn small"
              disabled={!live() || controller() === "person" || asked()}
              onClick={takeOver}
            >
              Take over keyboard
            </button>
          }
        >
          <button ref={takeBtn} type="button" class="btn small primary" onClick={giveBack}>
            Give back
          </button>
        </Show>
        <Show when={phase() === "failed"}>
          <button type="button" class="btn small" onClick={() => void connect()}>
            Reconnect
          </button>
        </Show>
        <button type="button" class="btn small danger" onClick={p.onEnd}>
          End
        </button>
      </div>
      <Show when={lost() > 0}>
        <p class="hint" role="status">
          This view fell behind and skipped {lost()} bytes of output.
        </p>
      </Show>
      <div
        class="watchbox"
        data-clip-ok
        role="group"
        aria-label={mine() ? "Live terminal, you have the keyboard" : "Live terminal, read only"}
      >
        <div ref={host} />
      </div>
      <p class="hint">
        Taking the keyboard stops the AI client from typing, and it is told so. Everything you type goes to the machine.
        Shift+Escape moves the focus out of the terminal.
      </p>
    </div>
  );
}
