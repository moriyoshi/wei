import { Show, type JSX } from "solid-js";
import type { PluginSource } from "../api/types";
import { useEnvEgress } from "../api/egress";
import { useEnvPlugins } from "../api/plugins";
import { plain } from "../lib/egress";
import { isPackage, publisherClaim, shortDigest, signerBadge } from "../lib/plugins";
import { Badge } from "./ui";

/**
 * Where a plugin comes from, in the place of its name (docs: third-party plugins, "How it is shown"). A package is a "Third-party" badge in
 * the warning colour, the publisher as a claim ("Acme Ltd (claimed)": the manifest says so, nobody checked) and the first 8 digits of its
 * digest, the hard identity. Text, never a link. A built-in plugin is "Built in" when `builtin` asks for it (a card), and says nothing in a
 * list that only names plugins (the change log).
 *
 * Every place that shows a plugin by its name goes through this component (`PluginRef`), and `tests/plugin-source.test.tsx` walks them.
 */
export function SourceBadge(p: { source: PluginSource | undefined; builtin?: boolean; version?: boolean }) {
  return (
    <Show
      when={isPackage({ source: p.source })}
      fallback={
        <Show when={p.builtin}>
          <Badge data-testid="plugin-source" data-source="builtin">
            Built in
          </Badge>
        </Show>
      }
    >
      <span class="row tight plugin-source" data-testid="plugin-source" data-source="package">
        <Badge tone="warn" data-testid="plugin-third-party">
          Third-party
        </Badge>
        <span class="muted" data-testid="plugin-publisher">
          {publisherClaim({ publisher: p.source?.publisher })}
        </span>
        <Show when={signerBadge(p.source?.signature)}>
          <span
            class="muted"
            data-testid="plugin-signer"
            data-signature={p.source?.signature?.state}
            title={p.source?.signature?.fingerprint}
          >
            {signerBadge(p.source?.signature)}
          </span>
        </Show>
        <Show when={p.version && p.source?.version}>
          <span class="muted mono" data-testid="plugin-version">
            {plain(p.source!.version)}
          </span>
        </Show>
        <span class="mono muted" data-testid="plugin-digest" title={p.source?.digest}>
          {shortDigest(p.source?.digest)}
        </span>
      </span>
    </Show>
  );
}

/**
 * A plugin by its (local) name, with where it comes from after it: the way a list that names plugins writes one. `source` is what the place
 * knows (the plugin's own `source`, or the one of the package list for a place that has the name only). `bare` leaves the name out, for a
 * place that has written it already and adds the source after it.
 */
export function PluginRef(p: {
  name: string;
  source: PluginSource | undefined;
  builtin?: boolean;
  bare?: boolean;
  children?: JSX.Element;
}) {
  return (
    <span
      class="plugin-ref"
      data-plugin-ref={p.name}
      data-source={isPackage({ source: p.source }) ? "package" : "builtin"}
    >
      <Show when={!p.bare}>
        <span class="mono">{p.children ?? plain(p.name)}</span>
      </Show>
      <SourceBadge source={p.source} builtin={p.builtin} />
    </span>
  );
}

/**
 * What the publisher wrote (title, description), in a frame that says so. The text is a text node of this component's children, cleaned by
 * the caller (`plain`); nothing in it is markup, a link or a heading.
 */
export function PublisherFrame(p: { children: JSX.Element; label?: string; testid?: string }) {
  return (
    <figure class="publisher-frame" data-testid={p.testid ?? "publisher-frame"}>
      <figcaption>{p.label ?? "Written by the publisher"}</figcaption>
      {p.children}
    </figure>
  );
}

/**
 * A plugin by its name on the egress pages (the tray's question, the Plugins block, the For column of the rules). Where the environment's
 * plugin list says it is a package, the whole source goes with the name (`PluginRef`: Third-party, the publisher as a claim, the digest). Until
 * that list is read, or for a plugin that is not in it, the daemon's own word for what the plugin is (`kind`, from the environment's egress) says
 * "third party" in the same place, so that a plugin from a package is never shown as if it shipped with the daemon.
 */
export function PluginName(p: { env: string; name: string; kind?: "first_party" | "third_party"; title?: boolean }) {
  const plugins = useEnvPlugins(() => p.env);
  const egress = useEnvEgress(() => p.env);
  const source = () => (plugins.data ?? []).find((x) => x.name === p.name)?.source;
  const third = () => (p.kind ?? (egress.data?.plugins ?? []).find((x) => x.plugin === p.name)?.kind) === "third_party";
  return (
    <Show
      when={isPackage({ source: source() })}
      fallback={
        <span class="plugin-ref" data-plugin-ref={p.name} data-source={third() ? "package" : "builtin"}>
          <span class="mono" title={p.title === false ? undefined : plain(p.name)}>
            {plain(p.name)}
          </span>
          <Show when={third()}>
            <Badge tone="warn" data-testid="egress-third-party-badge">
              third party
            </Badge>
          </Show>
        </span>
      }
    >
      <PluginRef name={p.name} source={source()} />
    </Show>
  );
}
