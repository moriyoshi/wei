// The daemon's timing of a session's display channel, as internal/screensession/relaystats.go keeps it, for the mock daemon:
// it records only while asked (for 10 s after each request), and the answer has the fields of the API's ScreenRelayStats.

const HOLD_MS = 10_000;
const IDLE_MS = 2000;
const SLOW_MS = 20;
const KEEP = 1024;

const pct = (vals, p) => {
  if (!vals.length) return 0;
  const s = [...vals].sort((a, b) => a - b);
  return s[Math.max(0, Math.min(s.length - 1, Math.ceil(p * s.length) - 1))];
};

export function relayRecorder(now = () => performance.now()) {
  let on = false;
  let timer;
  let st;
  const fresh = () => ({
    since: now(),
    wait: [],
    relay: [],
    chunks: 0,
    inB: 0,
    outB: 0,
    over: [0, 0, 0],
    idle: 0,
    slow: 0,
    maxWait: 0,
    maxRelay: 0,
    maxChunk: 0,
    writeDone: 0,
    first: true,
  });
  st = fresh();
  const push = (a, x) => {
    a.push(x);
    if (a.length > KEEP) a.shift();
  };
  return {
    get on() {
      return on;
    },
    /** A chunk came from the machine (its bytes) and was written to the browser: arrived and wrote are times in ms. */
    chunk(arrived, wrote, n) {
      if (!on) return;
      // the daemon reads the next chunk only after it has written the last, so time spent writing is not waiting for the machine
      const waited = Math.max(0, arrived - Math.max(st.writeDone, 0));
      st.writeDone = wrote;
      st.chunks++;
      st.inB += n;
      st.outB += n;
      st.maxChunk = Math.max(st.maxChunk, n);
      if (st.first) st.first = false;
      else if (waited >= IDLE_MS) st.idle++;
      else {
        push(st.wait, waited);
        st.maxWait = Math.max(st.maxWait, waited);
        [33, 50, 100].forEach((e, i) => {
          if (waited > e) st.over[i]++;
        });
      }
      const rel = wrote - arrived;
      push(st.relay, rel);
      st.maxRelay = Math.max(st.maxRelay, rel);
      if (rel >= SLOW_MS) st.slow++;
    },
    ask(reset) {
      if (!on || reset) st = fresh();
      on = true;
      clearTimeout(timer);
      timer = setTimeout(() => {
        on = false;
      }, HOLD_MS);
      timer.unref?.();
      const win = (now() - st.since) / 1000;
      return {
        collecting: true,
        window_seconds: win,
        chunks: st.chunks,
        bytes_in: st.inB,
        bytes_out: st.outB,
        bytes_in_per_sec: win > 0 ? st.inB / win : 0,
        bytes_out_per_sec: win > 0 ? st.outB / win : 0,
        wait_p50_ms: pct(st.wait, 0.5),
        wait_p95_ms: pct(st.wait, 0.95),
        wait_max_ms: st.maxWait,
        wait_over_33ms: st.over[0],
        wait_over_50ms: st.over[1],
        wait_over_100ms: st.over[2],
        idle_pauses: st.idle,
        relay_p50_ms: pct(st.relay, 0.5),
        relay_p95_ms: pct(st.relay, 0.95),
        relay_max_ms: st.maxRelay,
        slow_writes: st.slow,
        max_chunk_bytes: st.maxChunk,
      };
    },
  };
}
