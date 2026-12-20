import { createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useQueryClient } from "@tanstack/solid-query";
import { closeMcpScreen } from "../../api/ai";
import { keys } from "../../api/keys";
import { useMcpScreens } from "../../api/queries";
import type { McpScreen } from "../../api/types";
import {
  clientName,
  clipboardReadAt,
  clipboardReadText,
  screenKindText,
  screenSizeText,
  screenStateText,
} from "../../lib/ai";
import { useNow } from "../../lib/clock";
import { toast } from "../../lib/toasts";
import { ConfirmDialog, ErrorNotice } from "../Modal";
import { Badge, Loading, Time } from "../ui";

const enc = encodeURIComponent;
const screenTab = (s: McpScreen) => `/environments/${enc(s.environment)}/machines/${enc(s.machine)}/screen`;
const kindWord = (s: McpScreen) => screenKindText(s).toLowerCase();

/** The consoles and desktops that AI clients have open, with a way to end one or to go and take it over. */
export function McpScreens() {
  const qc = useQueryClient();
  const q = useMcpScreens();
  const [ending, setEnding] = createSignal<McpScreen>();
  // "It read the clipboard 2 minutes ago" ages, as it does on the watching page.
  const now = useNow();

  return (
    <section class="stack" aria-labelledby="ai-screens">
      <h2 id="ai-screens" class="group-title">
        Screens
      </h2>
      <p class="muted">
        While a client has a screen open, the machine's Screen tab shows it to you, and you can't type in it. Watching
        changes nothing; taking it over, which the Screen tab offers too, ends the client's use.
      </p>
      <Show when={!q.isError} fallback={<ErrorNotice error={q.error} />}>
        <Show when={q.data} fallback={<Loading what="the screens" />}>
          <Show
            when={q.data!.length > 0}
            fallback={
              <p role="status">
                No AI client has a screen open. One that ended is listed for five minutes, with the reason.
              </p>
            }
          >
            <div class="card table-wrap">
              <table class="t act-end">
                <caption class="sr-only">Screens held by AI clients</caption>
                <thead>
                  <tr>
                    <th scope="col">Client</th>
                    <th scope="col">Machine</th>
                    <th scope="col" class="hide-sm">
                      Screen
                    </th>
                    <th scope="col">State</th>
                    <th scope="col" class="hide-sm">
                      Last used
                    </th>
                    <th scope="col">
                      <span class="sr-only">Actions</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  <For each={q.data}>
                    {(s) => (
                      <tr>
                        <td>
                          <span class="item-name">{clientName(s)}</span>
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
                          <Badge tone={s.state === "open" ? "ok" : ""}>{s.state === "open" ? "Open" : "Ended"}</Badge>
                          <Show when={s.state !== "open"}>
                            <div class="hint wrap-any">{screenStateText(s)}</div>
                          </Show>
                          <Show when={clipboardReadAt(s)}>
                            {(at) => (
                              <div class="hint" data-testid="clipboard-read">
                                It {clipboardReadText(at(), now())}.
                              </div>
                            )}
                          </Show>
                        </td>
                        <td class="hide-sm">
                          <Time iso={s.last_used_at} />
                        </td>
                        <td>
                          <span class="row-inline">
                            <Show when={s.state === "open"}>
                              <A
                                class="btn small"
                                href={screenTab(s)}
                                aria-label={`Watch the ${kindWord(s)} of ${s.machine}, held by ${clientName(s)}`}
                              >
                                Watch
                              </A>
                              <button
                                type="button"
                                class="btn small danger"
                                onClick={() => setEnding(s)}
                                aria-label={`End ${clientName(s)}'s ${kindWord(s)} of ${s.machine}`}
                              >
                                End
                              </button>
                            </Show>
                          </span>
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
        busyWord="Ending..."
        danger
        onConfirm={async () => {
          const s = ending()!;
          await closeMcpScreen(s.id);
          void qc.invalidateQueries({ queryKey: keys.mcpScreens });
          toast({
            kind: "success",
            text: `Ended ${clientName(s)}'s ${kindWord(s)} of ${s.machine}.`,
          });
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
