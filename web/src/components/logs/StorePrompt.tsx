import { createSignal, Show } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { describeError } from "../../api/client";
import { keys } from "../../api/keys";
import { setPlugin, useEnvPlugins } from "../../api/plugins";

/** The plugin that keeps an environment's logs, traces and metrics (IMBH inside); it ships with the daemon and is off until a person turns it on. */
export const STORE_PLUGIN = "imbh";

/**
 * Where the environment has no log store: says so, and offers to turn the plugin on. Shows nothing when the plugin is on (the store is
 * starting, or failing, and the notice around this says which) or when the daemon doesn't ship it. A person's click is the consent: what the
 * plugin may reach (the machines' logs and telemetry, a volume of its own) is written in the label, and the Plugins tab has the whole manifest.
 */
export function StorePrompt(p: { env: string; machines?: string[] }) {
  const qc = useQueryClient();
  const plugins = useEnvPlugins(() => p.env);
  const plugin = () => plugins.data?.find((x) => x.name === STORE_PLUGIN);
  const [busy, setBusy] = createSignal(false);
  const [err, setErr] = createSignal<unknown>();
  const turnOn = async () => {
    const pl = plugin();
    if (!pl) return;
    setBusy(true);
    setErr(undefined);
    try {
      await setPlugin(p.env, STORE_PLUGIN, { enabled: true, accept: pl.manifest.hash });
      void qc.invalidateQueries({ queryKey: keys.pluginsEnv(p.env) });
      void qc.invalidateQueries({ queryKey: ["log-status", p.env] });
      void qc.invalidateQueries({ queryKey: ["telemetry-status", p.env] });
    } catch (e) {
      setErr(e);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Show when={plugin()?.state === "off"}>
      <p class="hint" data-testid="store-prompt">
        Nothing keeps logs or telemetry in this environment. The plugin <span class="mono">{STORE_PLUGIN}</span> (the
        log store) does: it keeps what the machines' journals and applications send, in a volume of its own, and the
        daemon starts it while a machine runs.{" "}
        <button type="button" class="btn small primary" disabled={busy()} onClick={() => void turnOn()}>
          Turn on the log store
        </button>
        <Show when={err()}>
          {" "}
          <span class="bad" role="alert">
            Couldn't turn it on. {describeError(err())}
          </span>
        </Show>
      </p>
    </Show>
  );
}
