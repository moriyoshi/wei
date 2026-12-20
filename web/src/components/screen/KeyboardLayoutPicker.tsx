import { createMemo, createSignal, For, Show } from "solid-js";
import type { KeyboardLayout } from "../../api/types";
import { layoutName, layoutRows } from "../../lib/layouts";
import { cleanText } from "../../lib/screen";
import { IconSpinner } from "../icons";
import { Modal } from "../Modal";

/** At most this many rows are drawn; a long list is narrowed by searching. */
const SHOWN = 120;

/**
 * The toolbar's keyboard layout: a button that says which layout the desktop has, and opens a searchable list of every layout
 * and variant the daemon knows. The list comes in when the dialog is first opened (the page asks the daemon once).
 */
export function KeyboardLayoutPicker(p: {
  /** The layout the desktop has now. */
  current?: string;
  layouts: readonly KeyboardLayout[] | undefined;
  /** The list could not be fetched. */
  failed?: string;
  onRetry: () => void;
  /** The list is wanted (the dialog was opened). */
  onWanted: () => void;
  disabled: boolean;
  /** Applies a layout: returns what the daemon refused with, or nothing when it is done. */
  apply: (id: string) => Promise<string | undefined>;
  restoreFocus?: () => boolean;
}) {
  const [open, setOpen] = createSignal(false);
  const [search, setSearch] = createSignal("");
  const [pending, setPending] = createSignal<string>();
  const [refused, setRefused] = createSignal("");
  let list: HTMLUListElement | undefined;
  let input: HTMLInputElement | undefined;

  const languages = () =>
    typeof navigator !== "undefined" && navigator.languages?.length ? navigator.languages : [navigator.language];
  const rows = createMemo(() =>
    p.layouts
      ? layoutRows(p.layouts, {
          search: search(),
          current: p.current,
          languages: languages(),
        })
      : [],
  );
  const name = () => layoutName(p.layouts, p.current) || "unknown";

  function show() {
    setSearch("");
    setRefused("");
    setOpen(true);
    p.onWanted();
  }
  async function choose(id: string) {
    if (pending()) return;
    setPending(id);
    setRefused("");
    try {
      const why = await p.apply(id);
      if (why) setRefused(why);
      else setOpen(false);
    } finally {
      setPending(undefined);
    }
  }
  const options = () => [...(list?.querySelectorAll<HTMLButtonElement>("button.app:not(:disabled)") ?? [])];
  function move(from: HTMLElement | null, by: 1 | -1) {
    const all = options();
    const i = from ? all.indexOf(from as HTMLButtonElement) : -1;
    const next = all[i + by];
    if (next) next.focus();
    else if (by === -1) input?.focus();
  }

  return (
    <>
      <button
        type="button"
        class="btn small layout-btn"
        disabled={p.disabled}
        aria-haspopup="dialog"
        title={`Keyboard layout: ${name()}`}
        onClick={show}
      >
        <span class="truncate-1 layout-btn-text">Keyboard layout: {name()}</span>
      </button>
      <Modal
        open={open()}
        onClose={() => setOpen(false)}
        title="Keyboard layout"
        restoreFocus={p.restoreFocus}
        description={
          <p>
            The layout the desktop's keyboard has. It changes at once, and the apps keep running. Search by name,
            language or id.
          </p>
        }
      >
        <div class="field">
          <label for="layout-search">Search layouts</label>
          <input
            ref={input}
            id="layout-search"
            class="input"
            type="search"
            autocomplete="off"
            autocapitalize="off"
            spellcheck={false}
            value={search()}
            aria-describedby={refused() ? "layout-refused" : "layout-hint"}
            aria-invalid={refused() ? true : undefined}
            onInput={(e) => {
              setSearch(e.currentTarget.value);
              setRefused("");
            }}
            onKeyDown={(e) => {
              if (e.isComposing) return;
              if (e.key === "Enter") {
                e.preventDefault();
                const first = rows()[0];
                if (first) void choose(first.layout.id);
              } else if (e.key === "ArrowDown") {
                e.preventDefault();
                options()[0]?.focus();
              }
            }}
          />
          <span id="layout-hint" class="hint">
            Enter picks the first layout in the list. The arrow keys walk through it.
          </span>
          <Show when={refused()}>
            <span id="layout-refused" class="field-error" role="alert">
              {refused()}
            </span>
          </Show>
        </div>
        <Show
          when={p.layouts}
          fallback={
            <Show
              when={p.failed}
              fallback={
                <p class="muted" role="status" aria-label="Loading the layouts">
                  <IconSpinner size={12} /> Asking the daemon for the layouts...
                </p>
              }
            >
              {(why) => (
                <div class="notice bad" role="alert" aria-label="The layouts could not be listed">
                  <div>The layouts couldn't be listed: {cleanText(why(), 200)}</div>
                  <button type="button" class="btn small" onClick={() => p.onRetry()}>
                    Try again
                  </button>
                </div>
              )}
            </Show>
          }
        >
          <Show
            when={rows().length > 0}
            fallback={
              <p role="status" aria-label="Search result">
                No layout matches "{cleanText(search(), 40)}".
              </p>
            }
          >
            <ul
              ref={list}
              class="plain-list app-list layout-list"
              aria-label="Keyboard layouts"
              onKeyDown={(e) => {
                if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
                e.preventDefault();
                move((e.target as HTMLElement).closest("button"), e.key === "ArrowDown" ? 1 : -1);
              }}
            >
              <For each={rows().slice(0, SHOWN)}>
                {(r) => (
                  <li classList={{ "layout-variant": r.depth === 1 }}>
                    <button
                      type="button"
                      class="app"
                      disabled={!!pending()}
                      aria-current={r.current ? "true" : undefined}
                      onClick={() => void choose(r.layout.id)}
                    >
                      <span class="row tight row-baseline app-top">
                        <span class="app-name">{cleanText(r.layout.description, 80)}</span>
                        <Show when={r.current}>
                          <span class="app-running">Current</span>
                        </Show>
                        <Show when={!r.current && r.likely && !search().trim()}>
                          <span class="app-running">For your language</span>
                        </Show>
                        <Show when={r.layout.extra}>
                          <span class="hint">Special purpose</span>
                        </Show>
                        <Show when={pending() === r.layout.id}>
                          <IconSpinner size={12} />
                        </Show>
                      </span>
                      <span class="hint app-comment mono">{cleanText(r.layout.id, 64)}</span>
                    </button>
                  </li>
                )}
              </For>
            </ul>
            <Show when={rows().length > SHOWN}>
              <p class="hint">
                Showing the first {SHOWN} of {rows().length}. Search to narrow the list.
              </p>
            </Show>
          </Show>
        </Show>
        <div class="dialog-foot">
          <button type="button" class="btn" onClick={() => setOpen(false)}>
            Close
          </button>
        </div>
      </Modal>
    </>
  );
}
