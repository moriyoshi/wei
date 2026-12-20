import { createEffect, createSignal, onCleanup, Show } from "solid-js";
import type { ScreenHandle, ScreenPerf } from "../../screen";
import { verdict } from "../../screen/verdict";
import { getScreenStats } from "../../api/screens";
import type { ScreenRelayStats } from "../../api/types";
import { toast } from "../../lib/toasts";

const ms = (n: number) => (n < 10 ? n.toFixed(2) : n.toFixed(1));
const kb = (n: number) => (n < 1024 * 1024 ? `${(n / 1024).toFixed(0)} KB/s` : `${(n / 1024 / 1024).toFixed(1)} MB/s`);
const kpx = (n: number) => (n < 1000 ? `${Math.round(n)} px` : `${(n / 1000).toFixed(n < 100_000 ? 1 : 0)} Kpx`);

/**
 * What it costs to show the picture: how it is painted (WebGL2 or the 2D canvas), how long a frame takes to upload and draw,
 * how fast frames come, and how long the viewer takes to decode a message. Asked for once a second while it is open, and not at
 * all while it is shut: the worker keeps a few small rings either way.
 */
export function PerfButton(p: { handle: () => ScreenHandle | undefined; open: () => boolean; toggle: () => void }) {
  return (
    <button
      type="button"
      class="screen-perf-btn"
      classList={{ open: p.open() }}
      aria-expanded={p.open()}
      aria-controls="screen-perf"
      onClick={p.toggle}
    >
      Performance
    </button>
  );
}

export function PerfPanel(p: {
  handle: () => ScreenHandle | undefined;
  open: () => boolean;
  close: () => void;
  /** The session on the daemon, for the daemon's own numbers (what it saw of the display channel). */
  daemon?: { env: string; machine: string; id: string };
}) {
  const [perf, setPerf] = createSignal<ScreenPerf>();
  const [relay, setRelay] = createSignal<ScreenRelayStats>();
  const [busy, setBusy] = createSignal(0);
  let resetRelay = false;
  let prev: { t: number; ms: number } | undefined;
  createEffect(() => {
    if (!p.open()) return;
    let stop = false;
    prev = undefined;
    const pollRelay = async () => {
      const d = p.daemon;
      if (!d) return;
      const reset = resetRelay;
      resetRelay = false;
      try {
        const r = await getScreenStats(d.env, d.machine, d.id, reset);
        if (!stop) setRelay(r);
      } catch {
        // the session ended, or the daemon is older: the browser's numbers are still shown
      }
    };
    const poll = async () => {
      void pollRelay();
      try {
        const s = await p.handle()?.stats({ timing: true });
        if (!stop && s?.perf) {
          const now = performance.now();
          const ms = s.perf.paintMsTotal + s.perf.decodeMsTotal;
          if (prev && ms >= prev.ms && now > prev.t) setBusy((ms - prev.ms) / (now - prev.t));
          prev = { t: now, ms };
          setPerf(s.perf);
        }
      } catch {
        // the screen ended: nothing to show
      }
    };
    void poll();
    const t = window.setInterval(() => void poll(), 1000);
    onCleanup(() => {
      stop = true;
      window.clearInterval(t);
    });
  });
  async function copy() {
    try {
      await navigator.clipboard.writeText(
        JSON.stringify(
          {
            ...perf(),
            daemon: relay(),
            verdict: verdictNow(),
            userAgent: navigator.userAgent,
            devicePixelRatio: window.devicePixelRatio,
          },
          null,
          1,
        ),
      );
      toast({ kind: "success", text: "The numbers are copied." });
    } catch {
      toast({ kind: "error", text: "The browser did not allow copying." });
    }
  }
  const verdictNow = () => {
    const x = perf();
    return x ? verdict(x.arrival, relay(), busy()) : undefined;
  };
  const row = (k: string, v: string) => (
    <>
      <dt>{k}</dt>
      <dd>{v}</dd>
    </>
  );
  return (
    <div
      id="screen-perf"
      class="screen-perf"
      role="region"
      aria-label="Performance of this screen"
      hidden={!p.open()}
      onKeyDown={(e) => e.key === "Escape" && (e.stopPropagation(), p.close())}
    >
      <button type="button" class="btn small over-x" aria-label="Close the performance numbers" onClick={p.close}>
        ×
      </button>
      <Show when={perf()} fallback={<p class="hint m-0">Waiting for the first numbers...</p>}>
        {(x) => (
          <dl class="perf-grid">
            {row(
              "Painter",
              `${x().painter === "webgl2" ? "WebGL2" : "2D canvas"}${x().renderer ? ` (${x().renderer})` : ""}`,
            )}
            {row("Why", x().why)}
            {row("Frames a second", x().fps.toFixed(1))}
            {row("Frame to frame", `${ms(x().intervalP50)} / ${ms(x().intervalP95)} ms`)}
            {row("Upload", `${ms(x().uploadP50)} / ${ms(x().uploadP95)} ms`)}
            {row("Draw", `${ms(x().drawP50)} / ${ms(x().drawP95)} ms`)}
            {row("Damage", `${kpx(x().damageP50Px)} / ${kpx(x().damageP95Px)}`)}
            {row("Painter fed", `${x().uploadMBps.toFixed(1)} MB/s`)}
            {row(
              "Decode in the viewer",
              `${ms(x().decodeP50)} / ${ms(x().decodeP95)} ms, mean ${ms(x().decodeAvg)} ms, LZ4 ${Math.round(x().lz4Share * 100)}%, JPEG ${Math.round(x().jpegShare * 100)}%`,
            )}
            {row(
              "Picture bytes by encoding",
              `LZ4 ${kb(x().bytesLZ4PerSec)}, JPEG ${kb(x().bytesJPEGPerSec)}, made exact ${kb(x().bytesRefinePerSec)}${x().jpegDrops ? `; ${x().jpegDrops} JPEG draws dropped` : ""}`,
            )}
            {row("Worker busy", `${Math.round(busy() * 100)}% (decoding and painting)`)}
            {row("Frames", `${x().paints} painted, ${x().coalesced} joined into others, ${x().messages} messages`)}
            <Show when={x().contextLost > 0}>{row("GPU context lost", `${x().contextLost} times`)}</Show>
          </dl>
        )}
      </Show>
      <Show when={perf()}>
        {(x) => (
          <>
            <h4 class="perf-h">Where the picture is held up</h4>
            <Show when={x().arrival} fallback={<p class="hint m-0">Timing the messages...</p>}>
              {(a) => (
                <dl class="perf-grid" aria-label="Messages arriving at the browser">
                  {row(
                    "Browser: arriving",
                    `${a().messages} messages, ${kb(a().bytesPerSec)}; ${a().drawMsgs} draw, ${a().otherMsgs} other`,
                  )}
                  {row(
                    "Browser: gap between messages",
                    `${ms(a().gapP50)} / ${ms(a().gapP95)} / max ${ms(a().gapMax)} ms`,
                  )}
                  {row(
                    "Browser: gaps over 33 / 50 / 100 ms",
                    `${a().over33} / ${a().over50} / ${a().over100}${a().idle ? `, ${a().idle} still pauses` : ""}`,
                  )}
                  {row("Browser: draws per burst", `${a().burstP50} / ${a().burstP95}`)}
                  {row(
                    "Browser: arrival to paint",
                    `${ms(a().toPaintP50)} / ${ms(a().toPaintP95)} / max ${ms(a().toPaintMax)} ms`,
                  )}
                </dl>
              )}
            </Show>
            <Show
              when={relay()}
              fallback={
                <Show when={p.daemon}>
                  <p class="hint m-0">Asking the daemon...</p>
                </Show>
              }
            >
              {(r) => (
                <dl class="perf-grid" aria-label="What the daemon saw">
                  <Show when={r().chunks > 0} fallback={row("Daemon", "collecting...")}>
                    {row("Daemon: from the machine", `${r().chunks} chunks, ${kb(r().bytes_in_per_sec)}`)}
                    {row(
                      "Daemon: wait for the machine",
                      `${ms(r().wait_p50_ms)} / ${ms(r().wait_p95_ms)} / max ${ms(r().wait_max_ms)} ms`,
                    )}
                    {row(
                      "Daemon: waits over 33 / 50 / 100 ms",
                      `${r().wait_over_33ms} / ${r().wait_over_50ms} / ${r().wait_over_100ms}${r().idle_pauses ? `, ${r().idle_pauses} still pauses` : ""}`,
                    )}
                    {row(
                      "Daemon: relay delay",
                      `${ms(r().relay_p50_ms)} / ${ms(r().relay_p95_ms)} / max ${ms(r().relay_max_ms)} ms, ${r().slow_writes} slow writes`,
                    )}
                    {row(
                      "Daemon: to the browser",
                      `${kb(r().bytes_out_per_sec)}, up to ${Math.round(r().max_chunk_bytes / 1024)} KB at once`,
                    )}
                  </Show>
                </dl>
              )}
            </Show>
            <p class="perf-verdict m-0" role="status" data-verdict={verdictNow()?.kind}>
              <strong>Gaps first appear: </strong>
              {verdictNow()?.text}
            </p>
          </>
        )}
      </Show>
      <p class="hint m-0">
        Two numbers are the median and the 95th percentile of the last frames; three add the largest. The timing of
        messages runs only while this panel is open.
      </p>
      <div class="perf-actions">
        <button type="button" class="btn small" disabled={!perf()} onClick={() => void copy()}>
          Copy the numbers
        </button>
        <button
          type="button"
          class="btn small"
          onClick={() => {
            prev = undefined;
            resetRelay = true;
            p.handle()?.resetPerf();
            setPerf(undefined);
            setRelay(undefined);
          }}
        >
          Start over
        </button>
      </div>
    </div>
  );
}
