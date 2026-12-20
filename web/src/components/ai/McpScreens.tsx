import { createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useQueryClient } from "@tanstack/solid-query";
import { closeMcpScreen } from "../../api/ai";
import { keys } from "../../api/keys";
import { useMcpScreens } from "../../api/queries";
import type { McpScreen } from "../../api/types";
import { clientName, screenKindText, screenSizeText, screenStateText } from "../../lib/ai";
import { toast } from "../../lib/toasts";
import { ConfirmDialog, ErrorNotice } from "../Modal";
import { Loading, Time } from "../ui";

const enc = encodeURIComponent;
const screenTab = (s: McpScreen) => `/environments/${enc(s.environment)}/machines/${enc(s.machine)}/screen`;
const kindWord = (s: McpScreen) => screenKindText(s).toLowerCase();

/** The consoles and desktops that AI clients have open, with a way to end one or to go and take it over. */
export function McpScreens() {
  const qc = useQueryClient();
  const q = useMcpScreens();
  const [ending, setEnding] = createSignal<McpScreen>();

  return (
    <section class="stack gap-2.5" aria-labelledby="ai-screens">
      <h2 id="ai-screens" class="section-title mt-5">
        Screens
      </h2>
      <p class="m-0 muted">
        While a client has a screen open, the machine's Screen tab shows it to you, and you can't type in it. Watching
        changes nothing; taking it over, which the Screen tab offers too, ends the client's use.
      </p>
      <Show when={!q.isError} fallback={<ErrorNotice error={q.error} />}>
        <Show when={q.data} fallback={<Loading what="the screens" />}>
          <Show
            when={q.data!.length > 0}
            fallback={
              <p class="m-0" role="status">
                No AI client has a screen open. One that ended is listed for five minutes, with the reason.
              </p>
            }
          >
            <div class="card table-wrap">
              <table class="t act-end" aria-label="Screens held by AI clients">
                <thead>
                  <tr>
                    <th>Client</th>
                    <th>Machine</th>
                    <th class="hide-sm">Screen</th>
                    <th>State</th>
                    <th class="hide-sm">Last used</th>
                    <th>
                      <span class="sr-only">Actions</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  <For each={q.data}>
                    {(s) => (
                      <tr>
                        <td>
                          <span class="font-semibold wrap-any">{clientName(s)}</span>
                          <div class="hint mono wrap-any" title={s.id}>
                            {s.id}
                          </div>
                        </td>
                        <td>
                          <A
                            class="mono tap-link"
                            href={`/environments/${enc(s.environment)}/machines/${enc(s.machine)}`}
                          >
                            {s.machine}
                          </A>
                          <div class="hint">
                            in{" "}
                            <A class="mono tap-link" href={`/environments/${enc(s.environment)}`}>
                              {s.environment}
                            </A>
                          </div>
                          <div class="hint show-sm">
                            {[screenKindText(s), screenSizeText(s)].filter(Boolean).join(", ")}
                          </div>
                        </td>
                        <td class="hide-sm">
                          {screenKindText(s)}
                          <Show when={screenSizeText(s)}>
                            <div class="hint">{screenSizeText(s)}</div>
                          </Show>
                        </td>
                        <td>
                          <span class={`badge ${s.state === "open" ? "ok" : ""}`}>
                            {s.state === "open" ? "Open" : "Ended"}
                          </span>
                          <Show when={s.state !== "open"}>
                            <div class="hint wrap-any">{screenStateText(s)}</div>
                          </Show>
                        </td>
                        <td class="hide-sm">
                          <Time iso={s.last_used_at} />
                        </td>
                        <td class="actions-cell">
                          <Show when={s.state === "open"}>
                            <A
                              class="btn small"
                              href={screenTab(s)}
                              aria-label={`Watch the ${kindWord(s)} of ${s.machine}, held by ${clientName(s)}`}
                            >
                              Watch
                            </A>{" "}
                            <button
                              type="button"
                              class="btn small danger"
                              onClick={() => setEnding(s)}
                              aria-label={`End ${clientName(s)}'s ${kindWord(s)} of ${s.machine}`}
                            >
                              End
                            </button>
                          </Show>
                        </td>
                      </tr>
                    )}
                  </For>
                </tbody>
              </table>
            </div>
          </Show>
        </Show>
      </Show>

      <ConfirmDialog
        open={!!ending()}
        onClose={() => setEnding(undefined)}
        title="End this screen?"
        confirmLabel="End screen"
        danger
        onConfirm={async () => {
          const s = ending()!;
          await closeMcpScreen(s.id);
          void qc.invalidateQueries({ queryKey: keys.mcpScreens });
          toast({ kind: "success", text: `Ended ${clientName(s)}'s ${kindWord(s)} of ${s.machine}.` });
        }}
      >
        <p>
          This ends the use that <strong>{ending() ? clientName(ending()!) : ""}</strong> makes of the{" "}
          {ending() ? kindWord(ending()!) : ""} of <span class="mono">{ending()?.machine}</span>. Nothing in the machine
          is stopped. The AI client is told that a person closed it, and can open it again.
        </p>
      </ConfirmDialog>
    </section>
  );
}
