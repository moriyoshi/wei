import { createSignal, For, Show } from "solid-js";
import { describeError } from "../api/client";
import { usePluginSkill } from "../api/plugins";
import type { PluginSkill } from "../api/types";
import { plain } from "../lib/egress";
import { bytes } from "../lib/format";
import { publisherText } from "../lib/plugins";
import { plural } from "../lib/words";

/** One skill: its name and what it says it is for in the summary; opened, the text of each of its files, read from the daemon. */
function SkillItem(p: { plugin: string; skill: PluginSkill; digest: string }) {
  const [opened, setOpened] = createSignal(false);
  const q = usePluginSkill(
    () => p.plugin,
    () => p.skill.name,
    () => p.digest,
    opened,
  );
  const size = () => p.skill.files.reduce((n, f) => n + f.size_bytes, 0);
  return (
    <li data-testid="plugin-skill" data-skill={p.skill.name}>
      <details class="disclosure" onToggle={(e) => setOpened(e.currentTarget.open || opened())}>
        <summary data-testid="plugin-skill-summary">
          <span class="mono">{plain(p.skill.name)}</span>: {plain(p.skill.description)}{" "}
          <span class="muted">
            ({p.skill.files.length} {plural(p.skill.files.length, "file")}, {bytes(size())})
          </span>
        </summary>
        <div class="more-body stack">
          <Show when={q.error}>
            <p class="hint" role="alert" data-testid="plugin-skill-error">
              The text could not be read: {describeError(q.error)}
            </p>
          </Show>
          <Show when={q.isPending && opened() && !q.error}>
            <p class="hint">Reading...</p>
          </Show>
          <For each={q.data?.files ?? []}>
            {(f) => (
              <div class="stack" data-testid="plugin-skill-file" data-path={f.path}>
                <p class="hint">
                  <span class="mono">{plain(f.path)}</span> ({bytes(f.size_bytes)})
                </p>
                {/* Text, never HTML and never run: what a plugin's package says to the machines' coding agents. */}
                <pre class="cmd" data-testid="plugin-skill-text">
                  {publisherText(f.content)}
                </pre>
              </div>
            )}
          </For>
        </div>
      </details>
    </li>
  );
}

/**
 * The skills a plugin gives the machines' coding agents (instructions in its package: the daemon puts them read-only in every machine of the
 * environment while the plugin is on). Each is readable in full. `digest` names the stored package of a third-party plugin, whose names and
 * descriptions are the publisher's claims.
 */
export function PluginSkillsList(p: {
  plugin: string;
  skills: PluginSkill[] | undefined;
  digest?: string;
  /** Third-party: the names and descriptions are the publisher's, and are shown as such. */
  claimed?: boolean;
}) {
  return (
    <Show when={(p.skills ?? []).length > 0}>
      <div class="stack" data-testid="plugin-skills">
        <p>
          Gives your machines' coding agents these instructions (text of the plugin's package, put read-only in each
          machine; open one to read it in full):
        </p>
        <ul class="plain-list">
          <For each={p.skills}>{(k) => <SkillItem plugin={p.plugin} skill={k} digest={p.digest ?? ""} />}</For>
        </ul>
        <Show when={p.claimed}>
          <p class="hint">The names and descriptions are the publisher's claims, shown as text.</p>
        </Show>
      </div>
    </Show>
  );
}
