import { Show } from "solid-js";
import { pieces } from "../../lib/logs";
import { MessageText } from "../logs/LogList";
import { probablyCut } from "../../lib/telemetry";

/**
 * Text that a machine's application wrote: its control characters and overrides are marks, it is never markup, and a text that
 * has the length of the daemon's limit says it was probably cut there. `max` is how many characters are looked at.
 */
export function AppText(p: { text: string | undefined; limit?: number; max?: number; newline?: "mark" | "keep" }) {
  const s = () => p.text ?? "";
  return (
    <>
      <MessageText
        pieces={pieces(s(), {
          newline: p.newline ?? "mark",
          max: p.max ?? 1200,
        })}
      />
      <Show when={p.limit !== undefined && probablyCut(s(), p.limit!)}>
        {" "}
        <span
          class="tag"
          title={`The daemon keeps at most ${p.limit! >= 1024 ? `${p.limit! / 1024} KiB` : `${p.limit} bytes`} of this: it was probably cut.`}
        >
          cut
        </span>
      </Show>
    </>
  );
}
