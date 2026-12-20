import { Show } from "solid-js";
import { A } from "@solidjs/router";
import { useMcpScreens, useTerminalSessions } from "../api/queries";
import { clientName, runningIn, screensOpenIn } from "../lib/ai";

const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? "" : "s"}`;

/**
 * Marks a machine that an AI client has a terminal or a screen open in. It links to the terminal, to
 * watch it, and when there is only a screen, to the list of AI clients.
 */
export function AiBadge(p: { env: string; machine: string }) {
  const terminals = useTerminalSessions();
  const screens = useMcpScreens();
  const term = () => runningIn(terminals.data, p.env, p.machine);
  const scr = () => screensOpenIn(screens.data, p.env, p.machine);
  const first = () => term()[0] ?? scr()[0];
  const what = () =>
    [term().length > 0 && plural(term().length, "terminal"), scr().length > 0 && plural(scr().length, "screen")]
      .filter(Boolean)
      .join(" and ");
  const has = () =>
    term().length > 0 && scr().length > 0 ? "a terminal and a screen" : term().length > 0 ? "a terminal" : "a screen";
  return (
    <Show when={first()}>
      {(f) => (
        <A
          class="badge info ai-badge"
          href={term()[0] ? `/ai/${term()[0]!.id}` : "/ai"}
          title={`An AI client has ${has()} open in this machine.${term()[0] ? " Watch it." : ""}`}
        >
          AI client at work{" "}
          <span class="sr-only">
            in {p.machine}: {clientName(f())}, {what()}. {term()[0] ? "Watch it." : "See what it holds."}
          </span>
        </A>
      )}
    </Show>
  );
}
