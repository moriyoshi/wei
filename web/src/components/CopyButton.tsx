import { createSignal, Show } from "solid-js";
import { IconCheck, IconCopy } from "./icons";

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try {
      ok = document.execCommand("copy");
    } catch {
      ok = false;
    }
    ta.remove();
    return ok;
  }
}

/**
 * `icon` shows only the icon. Otherwise the button reads "Copy", "Copied" or "Failed" (screen readers hear "Copy failed") and keeps one width: the three
 * words are stacked in one grid cell and the others are hidden, so the button doesn't change size. `label` is the accessible
 * name (and the icon's tooltip name), so a screen reader hears what is copied; `copiedStatus` is what it hears afterwards. `named` shows the
 * label as the visible word, for buttons side by side that would otherwise all read "Copy" (the visible text stays in the accessible name).
 */
export function CopyButton(p: {
  text: () => string;
  label?: string;
  small?: boolean;
  icon?: boolean;
  copiedStatus?: string;
  /** Show `label` as the visible word instead of "Copy": for buttons that sit together, so they differ on screen too. */
  named?: boolean;
}) {
  const [done, setDone] = createSignal<"" | "ok" | "fail">("");
  async function go() {
    setDone((await copyText(p.text())) ? "ok" : "fail");
    setTimeout(() => setDone(""), 2000);
  }
  const word = (w: string, on: boolean) => (
    <span class="copy-word" style={{ visibility: on ? "visible" : "hidden" }} aria-hidden="true">
      {w}
    </span>
  );
  return (
    <button
      type="button"
      class={`btn ${p.small || p.icon ? "small" : ""} ${p.icon ? "icon ghost" : ""}`}
      onClick={go}
      aria-label={p.label ?? "Copy"}
    >
      {done() === "ok" ? <IconCheck /> : <IconCopy />}
      <Show when={!p.icon}>
        <span class="copy-words">
          {word(p.named ? (p.label ?? "Copy") : "Copy", done() === "")}
          {word("Copied", done() === "ok")}
          {word("Failed", done() === "fail")}
        </span>
      </Show>
      <span class="sr-only" role="status">
        {done() === "ok" ? (p.copiedStatus ?? "Copied to clipboard") : done() === "fail" ? "Copy failed" : ""}
      </span>
    </button>
  );
}
