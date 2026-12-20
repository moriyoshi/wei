import { createEffect, createMemo, createSignal, For, on, onCleanup, onMount, Show } from "solid-js";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { watchOperation } from "../api/opstream";
import type { LinkState } from "../api/reconnect";
import type { Operation } from "../api/types";
import { labelWidth, OperationLog, renderEntry, visible, type ProgressState, type RenderOptions } from "../lib/oplog";
import { effectiveTheme } from "../lib/theme";
import { baseOptions, neutralizeSideEffects, xtermTheme } from "./xtermTheme";
import { CopyButton } from "./CopyButton";
import { IconDownload } from "./icons";
import { ProgressBar } from "./ui";

const SCROLLBACK = 20_000;

export default function OperationLogView(p: { id: string; running?: boolean }) {
  let host!: HTMLDivElement;
  let term: Terminal | undefined;
  let log = new OperationLog();
  let queue: string[] = [];
  let raf = 0;
  let rerendering = false;
  let redraws = 0;

  const [machines, setMachines] = createSignal<string[]>([]);
  const [only, setOnly] = createSignal<string | undefined>();
  const [following, setFollowing] = createSignal(true);
  const [link, setLink] = createSignal<LinkState>("connecting");
  const [done, setDone] = createSignal<Operation>();
  const [progress, setProgress] = createSignal<[string, ProgressState][]>([]);
  const [lastStep, setLastStep] = createSignal("");
  const [count, setCount] = createSignal(0);
  const [superseded, setSuperseded] = createSignal(false);

  const labels = () => machines().length > 1 && only() === undefined;
  const opts = (): RenderOptions => ({ labels: labels(), only: only(), labelWidth: labelWidth(machines()) });

  function flush() {
    raf = 0;
    if (!term || rerendering || queue.length === 0) return;
    const data = queue.join("\r\n") + "\r\n";
    queue = [];
    term.write(data);
  }
  const schedule = () => {
    if (!raf) raf = requestAnimationFrame(flush);
  };

  function rerender() {
    if (!term) return;
    const t = term;
    rerendering = true;
    queue = [];
    const mine = ++redraws;
    // Reset through the write queue: a reset() made now would run before writes still waiting and let them back in.
    t.write("\x1bc\x1b[?25l");
    const o = opts();
    const upto = log.entries.length;
    const lines: string[] = [];
    if (log.dropped > 0) lines.push(`\x1b[2m[${log.dropped} earlier lines were dropped]\x1b[0m`);
    for (let i = 0; i < upto; i++) {
      const e = log.entries[i]!;
      if (visible(e, o)) lines.push(renderEntry(e, o).text);
    }
    let at = 0;
    const CHUNK = 3000;
    const next = () => {
      if (mine !== redraws) return;
      if (at >= lines.length) {
        rerendering = false;
        setFollowing(true);
        t.scrollToBottom();
        schedule();
        return;
      }
      const part = lines.slice(at, at + CHUNK).join("\r\n") + "\r\n";
      at += CHUNK;
      t.write(part, next);
    };
    next();
  }

  function onEvent(ev: Parameters<OperationLog["ingest"]>[0]) {
    const before = machines().length;
    const added = log.ingest(ev);
    let redrawn = false;
    if (log.machines.size !== before) {
      const was = opts();
      setMachines([...log.machines].sort());
      if (labels() !== was.labels || (labels() && opts().labelWidth !== was.labelWidth)) {
        // Earlier lines were padded for fewer or shorter names. The redraw also includes what this event added.
        rerender();
        redrawn = true;
      }
    }
    const o = opts();
    if (!redrawn) for (const e of added) if (visible(e, o)) queue.push(renderEntry(e, o).text);
    setCount((n) => n + added.length);
    setProgress([...log.progress.entries()]);
    for (const e of added)
      if (e.kind === "step") setLastStep((e.machine ? `${e.machine}: ` : "") + e.plain.replace(/^> /, ""));
    if (log.done) setDone(log.done);
    schedule();
  }

  function start(id: string) {
    log = new OperationLog();
    queue = [];
    setMachines([]);
    setOnly(undefined);
    setDone(undefined);
    setProgress([]);
    setLastStep("");
    setCount(0);
    setSuperseded(false);
    redraws++;
    rerendering = false;
    term?.write("\x1bc\x1b[?25l");
    const stop = watchOperation(id, { onEvent, onState: setLink, onSuperseded: () => setSuperseded(true) });
    onCleanup(stop);
  }

  onMount(() => {
    term = new Terminal({
      ...baseOptions(effectiveTheme()),
      disableStdin: true,
      scrollback: SCROLLBACK,
      cursorInactiveStyle: "none",
      convertEol: false,
    });
    neutralizeSideEffects(term);
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(host);
    term.textarea?.setAttribute("aria-label", "Operation log, read only");
    term.write("\x1b[?25l");
    fit.fit();
    const ro = new ResizeObserver(() => {
      try {
        fit.fit();
      } catch {
        // The element is hidden or has no size yet.
      }
    });
    ro.observe(host);
    const sub = term.onScroll(() => {
      const b = term!.buffer.active;
      setFollowing(b.viewportY >= b.baseY);
    });
    onCleanup(() => {
      ro.disconnect();
      sub.dispose();
      if (raf) cancelAnimationFrame(raf);
      term?.dispose();
      term = undefined;
    });
    createEffect(on(() => p.id, start));
  });

  createEffect(() => {
    const mode = effectiveTheme();
    if (term) term.options.theme = xtermTheme(mode);
  });
  createEffect(on(only, () => rerender(), { defer: true }));

  const plainText = () => {
    const o = opts();
    const out: string[] = [];
    if (log.dropped > 0) out.push(`[${log.dropped} earlier lines were dropped]`);
    for (const e of log.entries) if (visible(e, o)) out.push(renderEntry(e, o).plain);
    return out.join("\n") + "\n";
  };

  function download() {
    const url = URL.createObjectURL(new Blob([plainText()], { type: "text/plain;charset=utf-8" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `operation-${p.id.slice(0, 8)}.log`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  const jump = () => {
    term?.scrollToBottom();
    setFollowing(true);
  };
  const status = createMemo(() => {
    if (superseded()) return "Another log took over the live connection. Reopen this page to follow it again.";
    if (link() === "reconnecting") return "Reconnecting to the log...";
    if (done()) return "Finished.";
    // The stream ended without the operation finishing: the daemon answered that it doesn't know it (it was restarted, or the
    // operation is long gone), or the session ended. Nothing more will come, and "Waiting for output..." would be a lie.
    if (link() === "stopped")
      return "The log stopped here: the daemon no longer has this operation, so nothing more will come.";
    if (!following()) return "Paused while you read. Jump to the latest output to follow again.";
    return count() === 0 ? "Waiting for output..." : "Following live output.";
  });

  return (
    <div>
      <div class="logbar">
        <Show when={machines().length > 1}>
          <div class="seg" role="group" aria-label="Show output from">
            <button type="button" aria-pressed={only() === undefined} onClick={() => setOnly(undefined)}>
              All
            </button>
            <For each={machines()}>
              {(m) => (
                <button type="button" class="mono" aria-pressed={only() === m} onClick={() => setOnly(m)}>
                  {m}
                </button>
              )}
            </For>
          </div>
        </Show>
        <span class="ml-auto" />
        <Show when={!following() && !done()}>
          <button type="button" class="btn small primary" onClick={jump}>
            Jump to latest
          </button>
        </Show>
        <CopyButton small text={plainText} label="Copy text" />
        <button type="button" class="btn small" onClick={download}>
          <IconDownload /> Download
        </button>
      </div>
      <Show when={progress().length > 0}>
        <div class="stack mb-2">
          <For each={progress()}>
            {([m, s]) => (
              <label class="progress-row">
                <span>
                  {m ? <span class="mono">{m}: </span> : null}
                  {s.message}
                  {s.percent !== undefined ? ` ${s.percent}%` : ""}
                </span>
                <ProgressBar percent={s.percent} label={`${m ? m + ": " : ""}${s.message}`} />
              </label>
            )}
          </For>
        </div>
      </Show>
      <div class="logbox">
        <div ref={host} class="h-full" />
      </div>
      <p class="hint mt-2 mb-0" role="status">
        <Show when={lastStep()}>Current step: {lastStep()}. </Show>
        {status()}
        <Show when={count() > SCROLLBACK}> The view keeps the last {SCROLLBACK.toLocaleString("en")} lines.</Show>
      </p>
    </div>
  );
}
