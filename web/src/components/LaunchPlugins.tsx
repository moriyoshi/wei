import { For, Show } from "solid-js";
import type { ShippedPlugin } from "../api/types";
import { PLUGIN_REQUIRES } from "../lib/plugins";
import { plain } from "../lib/egress";
import { ManifestView } from "./EnvPlugins";
import { Notice } from "./ui";

/**
 * The plugins of a launch: the ones that ship with the daemon, each with a box to tick. Ticking one shows what it may do, in words (the manifest
 * and its permissions, as the Plugins tab shows them before it is turned on), and launching then accepts exactly that. The hash the person sees
 * when they tick is the one that is sent as `accept`.
 *
 * Nothing is ticked for the person, and nothing is turned on for another plugin's sake: a plugin that needs another (Gossip needs the certificate
 * manager for its HTTPS certificate) offers it, and the person ticks it, which shows its manifest apart from the first one's.
 */
export function LaunchPlugins(p: {
  list: ShippedPlugin[];
  /** The plugins ticked, by name. */
  ticked: Record<string, boolean>;
  onTick: (plugin: ShippedPlugin, on: boolean) => void;
  /** What the daemon said about a plugin that was sent. */
  problem: (name: string) => string | undefined;
  /** The plugins the box suggests (ticked for the person when the dialog opened, and theirs to untick). */
  suggested?: string[];
  /** Suggested names the daemon does not have: shown as unavailable, not as an error. */
  unavailable?: string[];
}) {
  const needs = (x: ShippedPlugin) =>
    (PLUGIN_REQUIRES[x.name] ?? [])
      .map((need) => ({ need, plugin: p.list.find((y) => y.name === need.plugin) }))
      .filter((n) => n.plugin && !p.ticked[n.need.plugin]);
  return (
    <div class="stack" data-testid="launch-plugins-list">
      <p class="hint">
        Services of the new environment that ship with the daemon. Each runs in a container of its own, with no network
        card, and keeps its data in a volume of the environment. Nothing is turned on unless you tick it.
      </p>
      <Show when={p.suggested?.length}>
        <p class="hint" data-testid="launch-plugins-suggested">
          This box suggests{" "}
          {p
            .suggested!.map((n) => p.list.find((x) => x.name === n)?.title ?? n)
            .map(plain)
            .join(", ")}
          . A suggestion is only ticked for you: read what each may do below, and untick what you don't want.
        </p>
      </Show>
      <Show when={p.unavailable?.length}>
        <Notice tone="info" role="status" label="Suggested plugins not available" testid="launch-plugins-unavailable">
          <p>
            This box suggests {p.unavailable!.length === 1 ? "a plugin" : "plugins"} this daemon does not have:{" "}
            <For each={p.unavailable}>
              {(n, i) => (
                <>
                  <span class="mono">{n}</span>
                  {i() < p.unavailable!.length - 1 ? ", " : ""}
                </>
              )}
            </For>
            . {p.unavailable!.length === 1 ? "It is" : "They are"} unavailable and left out of this launch.
          </p>
        </Notice>
      </Show>
      <For each={p.list}>
        {(x) => {
          const id = `launch-plugin-${x.name}`;
          const bad = () => p.problem(x.name);
          return (
            <div class="stack" data-testid={id}>
              <label class="check">
                <input
                  type="checkbox"
                  id={id}
                  checked={!!p.ticked[x.name]}
                  aria-invalid={bad() ? "true" : undefined}
                  aria-describedby={bad() ? `${id}-error` : `${id}-why`}
                  onChange={(e) => p.onTick(x, e.currentTarget.checked)}
                />
                <span>
                  {plain(x.title)} <span class="mono tag">{x.name}</span>
                  <Show when={p.suggested?.includes(x.name)}>
                    {" "}
                    <span class="tag" data-testid={`${id}-suggested`}>
                      suggested by this box
                    </span>
                  </Show>
                  <span class="why" id={`${id}-why`}>
                    {plain(x.description)}
                  </span>
                </span>
              </label>
              <Show when={bad()}>
                {(m) => (
                  <span id={`${id}-error`} class="field-error" role="alert">
                    {m()}
                  </span>
                )}
              </Show>
              <Show when={p.ticked[x.name]}>
                <div class="stack more-body" data-testid={`${id}-manifest`}>
                  <h3 class="section-title">What {plain(x.title)} may do</h3>
                  <ManifestView plugin={x} />
                  <For each={needs(x)}>
                    {(n) => (
                      <Notice
                        tone="warn"
                        role="status"
                        label={`${n.plugin!.title} is not ticked`}
                        testid={`launch-plugin-requires-${n.need.plugin}`}
                      >
                        <p>
                          {x.title} gets {n.need.gives} from {n.plugin!.title} (
                          <span class="mono">{n.need.plugin}</span>), which is not ticked. Without it {n.need.without}.
                          You can turn {x.title} on now and {n.need.plugin} later, in the environment's Plugins tab.
                        </p>
                        <button
                          type="button"
                          class="btn small"
                          data-testid={`launch-plugin-requires-${n.need.plugin}-tick`}
                          onClick={() => p.onTick(n.plugin!, true)}
                        >
                          Turn on {n.need.plugin} too
                        </button>
                      </Notice>
                    )}
                  </For>
                </div>
              </Show>
            </div>
          );
        }}
      </For>
      <Show when={Object.values(p.ticked).some(Boolean)}>
        <Notice tone="info" testid="launch-plugins-accept-note">
          Launching accepts the permissions of every plugin ticked above, as you read them here. The daemon refuses at
          run time anything that is not among them.
        </Notice>
      </Show>
    </div>
  );
}
