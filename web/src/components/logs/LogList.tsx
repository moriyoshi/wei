import {
  batch,
  createEffect,
  createMemo,
  createSignal,
  createUniqueId,
  For,
  on,
  onCleanup,
  onMount,
  Show,
  untrack,
  type JSX,
} from "solid-js";
import { describeError } from "../../api/client";
import { fetchLogs, followLogs, storeDown } from "../../api/logs";
import { StorePrompt } from "./StorePrompt";
import type { LogRecord, LogStatus } from "../../api/types";
import {
  filtersToQuery,
  hasFilters,
  fitsView,
  isMargin,
  marginWords,
  pieces,
  reachesNow,
  SEVERITY_SHORT,
  timeOf,
  dayTimeOf,
  fullTimeOf,
  type LogFilters,
  type Piece,
} from "../../lib/logs";
import { num } from "../../lib/format";
import { plural } from "../../lib/words";
import { Notice } from "../ui";

/** The height of a line of the list, in pixels: every line is one line of text, so that a hundred thousand of them cost what a screenful does. */
export const ROW = 26;
const FIRST = 500;
const MORE = 500;
const OVER = 12;
/** More lines than this are kept in the page; the oldest are let go when it is exceeded. */
const MAX = 120_000;
const CUT = 20_000;

/** A line of a message as the list shows it: the first of it, with marks for what must not act. */
export function MessageText(p: { pieces: Piece[] }) {
  return (
    <For each={p.pieces}>
      {(x) =>
        x.mark ? (
          <span class="log-mark" title={x.title}>
            {x.text}
          </span>
        ) : (
          x.text
        )
      }
    </For>
  );
}

export interface Seen {
  units: string[];
  boots: { id: string; at: string }[];
}

/**
 * The lines of a machine's log, newest at the bottom as in a journal: the newest page is loaded, older ones when one comes to
 * the top, and new ones as they arrive. While the view is at the bottom it follows; scrolling away stops that and counts what comes.
 */
export function LogList(p: {
  env: string;
  machine: string;
  filters: LogFilters;
  /** lines can be arriving: logs are on and the machine can be followed */
  live: boolean;
  onOpen: (r: LogRecord) => void;
  onSeen: (s: Seen) => void;
  onStatus: (s: LogStatus) => void;
  onClear: () => void;
  /** at the start of the bar: the search and what opens the filters */
  lead?: JSX.Element;
  /** under the bar, over the lines: the filters when they are open */
  drawer?: JSX.Element;
  /** how it goes, in a few words, in the line of the Follow button */
  stateText?: string | undefined;
}) {
  const uid = createUniqueId();
  let scroller!: HTMLDivElement;
  let frame!: HTMLDivElement;
  const [items, setItems] = createSignal<LogRecord[]>([], { equals: false });
  const [older, setOlder] = createSignal<string | undefined>();
  const [phase, setPhase] = createSignal<"loading" | "ready" | "error">("loading");
  const [error, setError] = createSignal<unknown>();
  const [loadingOlder, setLoadingOlder] = createSignal(false);
  const [olderError, setOlderError] = createSignal<unknown>();
  // A search that matches little is answered in short pages (even empty ones) that still have a `next`: the list goes on asking,
  // one request at a time, until there is none, or a person stops it. `searchedTo` is how far back it has looked.
  const [searchedTo, setSearchedTo] = createSignal<string | undefined>();
  const [stopped, setStopped] = createSignal(false);
  const [cut, setCut] = createSignal(false);
  const [paused, setPaused] = createSignal(false);
  const [atBottom, setAtBottom] = createSignal(true);
  const [unseen, setUnseen] = createSignal(0);
  const [scrollTop, setScrollTop] = createSignal(0);
  const [viewH, setViewH] = createSignal(400);
  const [active, setActive] = createSignal<number | undefined>();
  const [link, setLink] = createSignal<"connecting" | "live" | "reconnecting" | "stopped">("connecting");
  const [catchingUp, setCatchingUp] = createSignal(false);

  const following = () => !paused() && atBottom();
  const days = () => {
    const a = items()[0];
    const b = items().at(-1);
    return !!a && !!b && Date.parse(b.received_at) - Date.parse(a.received_at) > 20 * 3600 * 1000;
  };

  // What the lines are made of, for the filters' choices.
  const units = new Set<string>();
  const boots = new Map<string, string>();
  const note = (rs: LogRecord[]) => {
    let changed = false;
    for (const r of rs) {
      const u = r.unit || r.identifier;
      if (u && units.size < 300 && !units.has(u)) {
        units.add(u);
        changed = true;
      }
      if (r.boot && !boots.has(r.boot)) {
        boots.set(r.boot, r.received_at);
        changed = true;
      } else if (r.boot && Date.parse(r.received_at) < Date.parse(boots.get(r.boot)!)) boots.set(r.boot, r.received_at);
    }
    if (changed)
      p.onSeen({
        units: [...units].sort(),
        boots: [...boots].map(([id, at]) => ({ id, at })).sort((a, b) => Date.parse(a.at) - Date.parse(b.at)),
      });
  };

  const toEnd = () => {
    if (!scroller) return;
    scroller.scrollTop = scroller.scrollHeight;
    setScrollTop(scroller.scrollTop);
    setAtBottom(true);
  };

  // ---- loading the newest page, and the older ones -------------------------------------------------------------------------
  let ctl: AbortController | undefined;
  const viewKey = createMemo(() => JSON.stringify([p.env, p.machine, p.filters]));
  async function load() {
    ctl?.abort();
    const mine = (ctl = new AbortController());
    batch(() => {
      setPhase("loading");
      setError(undefined);
      setOlderError(undefined);
      setCut(false);
      setSearchedTo(undefined);
      setStopped(false);
      setUnseen(0);
      setPaused(false);
    });
    try {
      const page = await fetchLogs(
        p.env,
        p.machine,
        {
          ...filtersToQuery(p.filters, Date.now()),
          order: "desc",
          limit: FIRST,
        },
        mine.signal,
      );
      if (mine.signal.aborted) return;
      const rs = page.records.slice().reverse();
      units.clear();
      boots.clear();
      batch(() => {
        setItems(rs);
        setOlder(page.next);
        setSearchedTo(page.next ? searchedOf(page) : undefined);
        setActive(undefined);
        setPhase("ready");
      });
      if (page.status) p.onStatus(page.status);
      note(rs);
      toEnd();
      keepAsking();
    } catch (e) {
      if (mine.signal.aborted) return;
      batch(() => {
        setError(e);
        setPhase("error");
      });
    }
  }
  createEffect(on(viewKey, () => void load()));
  onCleanup(() => ctl?.abort());

  async function loadOlder() {
    const next = older();
    if (!next || loadingOlder()) return;
    setLoadingOlder(true);
    setOlderError(undefined);
    const mine = ctl;
    try {
      const page = await fetchLogs(
        p.env,
        p.machine,
        {
          ...filtersToQuery(p.filters, Date.now()),
          order: "desc",
          limit: MORE,
          page: next,
        },
        mine?.signal,
      );
      if (mine?.signal.aborted) return;
      const rs = page.records.slice().reverse();
      const before = scroller.scrollTop;
      batch(() => {
        setItems((a) => rs.concat(a));
        setOlder(page.next);
        setSearchedTo(page.next ? searchedOf(page) : undefined);
        setActive((a) => (a === undefined ? a : a + rs.length));
      });
      scroller.scrollTop = before + rs.length * ROW; // what one looked at stays where it was
      setScrollTop(scroller.scrollTop);
      note(rs);
    } catch (e) {
      if (!mine?.signal.aborted) setOlderError(e);
    } finally {
      setLoadingOlder(false);
    }
    keepAsking();
  }

  /** The time a page says it has looked back to (a field the daemon may leave out). */
  const searchedOf = (page: object) => (page as { searched_to?: string }).searched_to;
  /** Not enough lines to fill the list, or none, and more to ask for: go on, unless stopped or the page is hidden. */
  const wants = () =>
    older() !== undefined && !stopped() && olderError() === undefined && (n() === 0 || n() * ROW < viewH() + ROW * 4);
  const hidden = () => typeof document !== "undefined" && document.visibilityState === "hidden";
  function keepAsking() {
    if (!wants() || loadingOlder() || hidden()) return;
    setTimeout(() => wants() && !loadingOlder() && !hidden() && void loadOlder(), 0);
  }
  // A hidden page does not search on: it goes on when it is shown again.
  const shown = () => document.visibilityState !== "hidden" && keepAsking();
  onMount(() => document.addEventListener("visibilitychange", shown));
  onCleanup(() => document.removeEventListener("visibilitychange", shown));
  const searchWords = () => {
    const at = searchedTo() ?? items()[0]?.received_at;
    return at ? `Searched back to ${dayTimeOf(at)}, still searching...` : "Searching...";
  };

  // ---- lines as they arrive --------------------------------------------------------------------------------------------------
  // A memo: a status that comes again with the same meaning must not restart the stream (it answers with a status of its own).
  const canFollow = createMemo(() => p.live && reachesNow(p.filters) && phase() === "ready");
  createEffect(
    on([canFollow, viewKey], ([can]) => {
      if (!can) {
        setLink("stopped");
        return;
      }
      const after = untrack(items).at(-1)?.id;
      const stop = followLogs(p.env, p.machine, {
        after,
        q: p.filters.q || undefined,
        severity: p.filters.severity || undefined,
        unit: p.filters.unit || undefined,
        boot: p.filters.boot || undefined,
        onState: setLink,
        onStatus: p.onStatus,
        onLagged: () => {
          setCatchingUp(true);
          setTimeout(() => setCatchingUp(false), 4000);
        },
        onRecords: (rs) => {
          rs = rs.filter((r) => fitsView(r, p.filters));
          if (rs.length === 0) return;
          const was = following();
          const was0 = scroller.scrollTop;
          batch(() => {
            setItems((a) => {
              a.push(...rs);
              return a;
            });
            if (items().length > MAX) {
              items().splice(0, CUT);
              setCut(true);
              setOlder(undefined);
              if (!was) {
                scroller.scrollTop = Math.max(0, was0 - CUT * ROW);
                setActive((a) => (a === undefined || a < CUT ? undefined : a - CUT));
              }
            }
            if (!was) setUnseen((n) => n + rs.length);
          });
          note(rs);
          if (was) toEnd();
          else setScrollTop(scroller.scrollTop);
        },
      });
      onCleanup(stop);
    }),
  );

  // ---- the window onto the lines -----------------------------------------------------------------------------------------------
  onMount(() => {
    const ro = new ResizeObserver(() => {
      setViewH(scroller.clientHeight);
      if (following()) toEnd();
    });
    ro.observe(scroller);
    setViewH(scroller.clientHeight);
    onCleanup(() => ro.disconnect());
  });
  // The list takes what is left of the window's height (at least 300 px): the page is about the lines.
  let fitFrame = 0;
  const fit = () => {
    fitFrame = 0;
    if (!frame) return;
    let sp: HTMLElement | null = frame.parentElement;
    while (sp && !/(auto|scroll)/.test(getComputedStyle(sp).overflowY)) sp = sp.parentElement;
    const r = frame.getBoundingClientRect();
    const view = sp ? sp.getBoundingClientRect() : { top: 0 };
    const top = r.top - view.top + (sp ? sp.scrollTop : window.scrollY);
    const room = (sp ? sp.clientHeight : window.innerHeight) - top - 16;
    frame.style.setProperty("--log-h", `${Math.max(300, Math.floor(room))}px`);
  };
  const refit = () => {
    if (!fitFrame) fitFrame = requestAnimationFrame(fit);
  };
  onMount(() => {
    fit();
    const ro = new ResizeObserver(refit);
    const card = frame.closest(".card") ?? frame.parentElement!;
    ro.observe(card);
    window.addEventListener("resize", refit);
    onCleanup(() => {
      ro.disconnect();
      window.removeEventListener("resize", refit);
      if (fitFrame) cancelAnimationFrame(fitFrame);
    });
  });
  let frame2 = 0;
  const onScroll = () => {
    if (frame2) return;
    frame2 = requestAnimationFrame(() => {
      frame2 = 0;
      const t = scroller.scrollTop;
      setScrollTop(t);
      const bottom = t + scroller.clientHeight >= scroller.scrollHeight - ROW * 1.5;
      setAtBottom(bottom);
      if (bottom) setUnseen(0);
      if (t < ROW * 4 && older() && !loadingOlder() && olderError() === undefined) void loadOlder();
    });
  };
  onCleanup(() => frame2 && cancelAnimationFrame(frame2));

  const n = () => items().length;
  const range = createMemo(() => {
    const first = Math.max(0, Math.floor((scrollTop() - ROW) / ROW) - OVER);
    const last = Math.min(n() - 1, Math.ceil((scrollTop() + viewH()) / ROW) + OVER);
    const out: number[] = [];
    for (let i = first; i <= last; i++) out.push(i);
    return out;
  });
  const height = () => (n() + 1) * ROW;

  // ---- keyboard ----------------------------------------------------------------------------------------------------------------
  const reveal = (i: number) => {
    const top = (i + 1) * ROW;
    if (top < scroller.scrollTop + ROW) scroller.scrollTop = top - ROW;
    else if (top + ROW > scroller.scrollTop + scroller.clientHeight)
      scroller.scrollTop = top + ROW - scroller.clientHeight;
    setScrollTop(scroller.scrollTop);
  };
  const go = (i: number) => {
    if (n() === 0) return;
    const j = Math.max(0, Math.min(n() - 1, i));
    setActive(j);
    reveal(j);
    onScroll();
  };
  const page = () => Math.max(1, Math.floor(viewH() / ROW) - 2);
  const onKey = (e: KeyboardEvent) => {
    if (e.altKey || e.ctrlKey || e.metaKey) return;
    const a = active() ?? Math.min(n() - 1, Math.floor((scrollTop() + viewH()) / ROW) - 2);
    switch (e.key) {
      case "ArrowDown":
        go(active() === undefined ? a : a + 1);
        break;
      case "ArrowUp":
        go(active() === undefined ? a : a - 1);
        break;
      case "PageDown":
        go(a + page());
        break;
      case "PageUp":
        go(a - page());
        break;
      case "Home":
        go(0);
        break;
      case "End":
        go(n() - 1);
        setPaused(false);
        break;
      case "Enter":
      case " ": {
        const r = items()[a];
        if (r) p.onOpen(r);
        break;
      }
      default:
        return;
    }
    e.preventDefault();
  };

  const rowId = (i: number) => `${uid}-r${i}`;
  const announce = createMemo(() => {
    if (phase() === "loading") return "Loading the lines.";
    if (phase() === "error") return "The lines could not be loaded.";
    if (n() === 0) return "There are no lines.";
    if (!canFollow()) return `${num(n())} lines are shown.`;
    return following() ? "Following: new lines are added at the bottom." : "Not following: press End to follow again.";
  });

  return (
    <div class="log-list" data-phase={phase()} data-following={following() ? "" : undefined}>
      <div class="row loose log-bar">
        <Show when={p.lead}>
          <div class="log-lead">{p.lead}</div>
        </Show>
        <p class="sr-only" role="status" aria-label="State of the list">
          {announce()}
        </p>
        <Show when={p.stateText}>
          <p class="hint log-statetext" role="status" aria-label="State of the logs">
            {p.stateText}
          </p>
        </Show>
        <span class="log-count" aria-hidden="true">
          {phase() === "ready" ? `${num(n())}${older() ? "+" : ""} ${n() === 1 && !older() ? "line" : "lines"}` : ""}
        </span>
        <Show when={canFollow()}>
          <button
            type="button"
            class="btn small"
            aria-pressed={following()}
            onClick={() => (following() ? setPaused(true) : (setPaused(false), toEnd(), setUnseen(0)))}
            title="Keep the newest line in view, as the lines arrive"
          >
            Follow
          </button>
          <Show when={link() !== "live" || catchingUp()}>
            <span class="hint log-link" data-state={link()}>
              {catchingUp()
                ? "Catching up..."
                : link() === "reconnecting"
                  ? "Reconnecting..."
                  : link() === "connecting"
                    ? "Connecting..."
                    : ""}
            </span>
          </Show>
        </Show>
        <Show when={unseen() > 0}>
          <button type="button" class="btn small primary" onClick={() => (setPaused(false), toEnd(), setUnseen(0))}>
            {num(unseen())} new {plural(unseen(), "line")} ↓
          </button>
        </Show>
      </div>
      {p.drawer}
      <Show when={phase() === "error"}>
        <Notice tone="bad" role="alert">
          <Show when={storeDown(error())} fallback={<>Couldn't read the logs. {describeError(error())}</>}>
            <strong>There is no log store to read from.</strong> {describeError(error())} Lines that were kept can't be
            read until the store runs again; nothing is lost on the machine.
          </Show>{" "}
          <button type="button" class="btn small" onClick={() => void load()}>
            Try again
          </button>
          <Show when={storeDown(error())}>
            <StorePrompt env={p.env} />
          </Show>
        </Notice>
      </Show>
      <div ref={frame} class="log-frame" hidden={phase() === "error"}>
        <div
          ref={scroller}
          class="log-scroll"
          role="grid"
          tabindex="0"
          aria-label="Log lines"
          aria-rowcount={n()}
          aria-busy={phase() === "loading"}
          aria-activedescendant={active() !== undefined && range().includes(active()!) ? rowId(active()!) : undefined}
          onScroll={onScroll}
          onKeyDown={onKey}
          onFocus={() =>
            active() === undefined &&
            n() > 0 &&
            setActive(Math.min(n() - 1, Math.max(0, Math.floor((scrollTop() + viewH()) / ROW) - 2)))
          }
        >
          <div class="log-spacer" style={{ height: `${height()}px` }}>
            <div class="truncate-1 log-top">
              <Show when={phase() === "ready"}>
                <Show
                  when={older() || loadingOlder()}
                  fallback={
                    <span class="muted">
                      {cut()
                        ? "Older lines are left out of this page to keep it light. Reload the page to start from them."
                        : n() === 0
                          ? ""
                          : "This is the start of what is kept."}
                    </span>
                  }
                >
                  <Show
                    when={olderError() !== undefined}
                    fallback={
                      <span class="muted">
                        {loadingOlder()
                          ? wants()
                            ? searchWords()
                            : "Loading older lines..."
                          : stopped()
                            ? "The search is stopped."
                            : "Older lines are loaded as you come to the top."}
                        <Show when={n() > 0 && wants() && !stopped()}>
                          {" "}
                          <button type="button" class="btn small" onClick={() => setStopped(true)}>
                            Stop searching
                          </button>
                        </Show>
                        <Show when={n() > 0 && stopped()}>
                          {" "}
                          <button type="button" class="btn small" onClick={() => (setStopped(false), keepAsking())}>
                            Search on
                          </button>
                        </Show>
                      </span>
                    }
                  >
                    <span class="log-err">
                      Couldn't load older lines. {describeError(olderError())}{" "}
                      <button type="button" class="btn small" onClick={() => void loadOlder()}>
                        Try again
                      </button>
                    </span>
                  </Show>
                </Show>
              </Show>
              <Show when={phase() === "loading"}>
                <span class="muted">Loading...</span>
              </Show>
            </div>
            <For each={range()}>
              {(i) => {
                const r = () => items()[i]!;
                const margin = () => isMargin(r());
                const msgPieces = createMemo(() =>
                  margin() ? [] : pieces(r().message ?? "", { newline: "mark", max: 400 }),
                );
                return (
                  <Show when={items()[i]}>
                    <div
                      id={rowId(i)}
                      role="row"
                      class="log-row"
                      classList={{
                        margin: margin(),
                        active: active() === i,
                        [`sev-${r().severity ?? "none"}`]: true,
                        [`kind-${r().kind}`]: true,
                      }}
                      style={{ top: `${(i + 1) * ROW}px` }}
                      aria-rowindex={i + 1}
                      aria-selected={active() === i}
                      onClick={() => (setActive(i), p.onOpen(r()))}
                    >
                      <span role="gridcell" class="log-time" title={fullTimeOf(r().received_at)}>
                        {days()
                          ? dayTimeOf(r().received_at) + ":" + timeOf(r().received_at).slice(6, 8)
                          : timeOf(r().received_at)}
                      </span>
                      <Show
                        when={!margin()}
                        fallback={
                          <span role="gridcell" class="log-margin" title={marginWords(r())}>
                            {marginWords(r())}
                          </span>
                        }
                      >
                        <span role="gridcell" class="log-sev" title={r().severity ?? ""}>
                          {SEVERITY_SHORT[r().severity ?? ""] ?? ""}
                        </span>
                        <span role="gridcell" class="log-unit">
                          <MessageText
                            pieces={pieces(r().unit || r().identifier || "", {
                              newline: "mark",
                              max: 60,
                            })}
                          />
                        </span>
                        <span role="gridcell" class="log-msg">
                          <MessageText pieces={msgPieces()} />
                        </span>
                        <span role="gridcell" class="log-flags">
                          <Show when={r().truncated}>
                            <span class="tag" title="The message was cut: the daemon keeps at most 64 KiB of one.">
                              cut
                            </span>
                          </Show>
                          <Show when={r().control}>
                            <span
                              class="tag"
                              title="The message has control or direction-changing characters; they are shown as marks."
                            >
                              {r().control} marked
                            </span>
                          </Show>
                          <Show when={r().time_skewed}>
                            <span
                              class="tag"
                              title="The machine's clock differs from the host's by more than a minute."
                            >
                              clock
                            </span>
                          </Show>
                        </span>
                      </Show>
                    </div>
                  </Show>
                );
              }}
            </For>
          </div>
        </div>
        <Show when={phase() === "ready" && n() === 0}>
          <div class="log-empty">
            <Show
              when={older() === undefined}
              fallback={
                <>
                  <p role="status" aria-label="State of the search" data-testid="log-searching">
                    {stopped()
                      ? `The search is stopped${searchedTo() ? ` at ${dayTimeOf(searchedTo()!)}` : ""}. No line matched so far.`
                      : searchWords()}
                  </p>
                  <Show when={olderError() !== undefined}>
                    <span class="log-err">Couldn't search on. {describeError(olderError())}</span>
                  </Show>
                  <Show
                    when={stopped() || olderError() !== undefined}
                    fallback={
                      <button type="button" class="btn small" onClick={() => setStopped(true)}>
                        Stop searching
                      </button>
                    }
                  >
                    <button
                      type="button"
                      class="btn small"
                      onClick={() => (
                        setStopped(false),
                        setOlderError(undefined),
                        keepAsking(),
                        void (!loadingOlder() && loadOlder())
                      )}
                    >
                      Search on
                    </button>
                  </Show>
                  <Show when={hasFilters(p.filters)}>
                    <button type="button" class="btn small" onClick={p.onClear}>
                      Clear filters
                    </button>
                  </Show>
                </>
              }
            >
              <p>
                <Show
                  when={hasFilters(p.filters)}
                  fallback={
                    p.live
                      ? "No lines have arrived yet. They appear here as the machine writes them."
                      : "No lines are kept for this machine."
                  }
                >
                  No line matches these filters.
                </Show>
              </p>
              <Show when={hasFilters(p.filters)}>
                <button type="button" class="btn small" onClick={p.onClear}>
                  Clear filters
                </button>
              </Show>
            </Show>
          </div>
        </Show>
      </div>
    </div>
  );
}
