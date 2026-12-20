import { For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { usePluginSources } from "../api/plugins";
import { useRunningOps } from "../api/queries";
import type { ChangeEntry } from "../api/types";
import { actionWords, byWords, KIND_WORDS, OUTCOME_WORDS, outcomeTone } from "../lib/changes";
import { plain } from "../lib/egress";
import { IconCheck, IconCross, IconSpinner } from "./icons";
import { PluginRef } from "./PluginSource";
import { Badge, CancelOp, Time } from "./ui";

/**
 * The change log as a table (docs/web-ui.md, Activity): when, what happened, where, who, and how it went. An operation's entry has the
 * link to its log. What a machine's guest wrote (a detail) is shown as text, cleaned by the daemon.
 */
export function ChangeTable(p: { entries: ChangeEntry[]; caption: string; showEnv?: boolean }) {
  const running = useRunningOps();
  const isRunning = (id?: string) => !!id && (running.data ?? []).some((o) => o.id === id);
  // A plugin's entry names the plugin; where it comes from is not in the entry, so the list of packages says (asked only when a plugin is in the log).
  const sources = usePluginSources(() => p.entries.some((e) => e.kind === "plugin"));
  return (
    <div class="card table-wrap">
      <table class="t act-end" data-testid="changes">
        <caption class="sr-only">{p.caption}</caption>
        <thead>
          <tr>
            <th scope="col">What</th>
            <th scope="col">Where</th>
            <th scope="col" class="hide-sm">
              By
            </th>
            <th scope="col">Result</th>
            <th scope="col" class="hide-sm">
              When
            </th>
            <th scope="col">
              <span class="sr-only">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          <For each={p.entries}>
            {(e) => (
              <tr data-testid="change" data-kind={e.kind} data-by={e.by_class} data-outcome={e.outcome}>
                <td>
                  {actionWords(e)}
                  <div class="hint">{KIND_WORDS[e.kind] ?? e.kind}</div>
                  <div class="hint show-sm">
                    {byWords(e)}, <Time iso={e.time} />
                  </div>
                </td>
                <td>
                  <Show when={p.showEnv}>
                    <span class="mono">{e.environment || "-"}</span>{" "}
                  </Show>
                  <Show when={e.subject}>
                    <Show
                      when={e.kind === "plugin"}
                      fallback={<span class={p.showEnv ? "hint mono" : "mono"}>{plain(e.subject)}</span>}
                    >
                      <span class={p.showEnv ? "hint" : undefined} data-testid="change-plugins">
                        <For each={e.subject!.split(",")}>
                          {(name) => <PluginRef name={name} source={sources(name)} />}
                        </For>
                      </span>
                    </Show>
                  </Show>
                  {/* A lifecycle line says its parameter names in its words; the detail is shown again only when it is the reason of a failure. */}
                  <Show
                    when={e.detail && (e.kind !== "lifecycle" || e.outcome === "failed" || e.outcome === "refused")}
                  >
                    <div class={e.outcome === "failed" || e.outcome === "refused" ? "field-error" : "hint"}>
                      {plain(e.detail)}
                    </div>
                  </Show>
                </td>
                <td class="hide-sm">{byWords(e)}</td>
                <td>
                  <Badge tone={outcomeTone(e.outcome)}>
                    {e.outcome === "ok" ? (
                      <IconCheck />
                    ) : e.outcome === "failed" || e.outcome === "refused" ? (
                      <IconCross />
                    ) : e.outcome === "started" && isRunning(e.operation) ? (
                      <IconSpinner />
                    ) : null}
                    {OUTCOME_WORDS[e.outcome] ?? e.outcome}
                  </Badge>
                </td>
                <td class="hide-sm">
                  <Time iso={e.time} />
                </td>
                <td>
                  <Show when={e.operation}>
                    <span class="row-inline">
                      <A href={`/activity/${e.operation}`}>Log</A>
                      <Show when={e.outcome === "started" && isRunning(e.operation)}>
                        <CancelOp id={e.operation!} small />
                      </Show>
                    </span>
                  </Show>
                </td>
              </tr>
            )}
          </For>
        </tbody>
      </table>
    </div>
  );
}
