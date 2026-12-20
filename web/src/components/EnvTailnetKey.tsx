import { createSignal, Show } from "solid-js";
import { A } from "@solidjs/router";
import { envKeyOf, useTailnet } from "../api/tailnet";
import { AuthKeyDialog, RemoveKeyDialog } from "./Tailnet";
import { EnvTailnetMembers } from "./EnvTailnetMembers";

/**
 * An environment's own Tailscale auth key, as a panel of the environment page. Shown only when the feature is on. The key is
 * write-only: the panel says whether the environment has one, never the key.
 */
export function EnvTailnetKey(p: { env: string }) {
  const q = useTailnet();
  const [setting, setSetting] = createSignal(false);
  const [removing, setRemoving] = createSignal(false);
  const key = () => envKeyOf(q.data, p.env);
  return (
    <Show when={q.data?.configured}>
      <section id="tailnet" aria-labelledby="env-tailnet">
        <h2 id="env-tailnet" class="section-label">
          Tailnet
        </h2>
        <div class="card">
          <div class="card-body stack">
            <dl class="kv">
              <dt>Auth key</dt>
              <dd data-testid="env-key-status">
                <Show
                  when={key()?.auth_key_set}
                  fallback={
                    <>
                      <span class="badge">None of its own</span>{" "}
                      <span class="muted">Its machines join with the host-wide key.</span>
                    </>
                  }
                >
                  <span class="badge ok">Kept</span>
                  <Show when={key()?.ephemeral}>
                    {" "}
                    <span class="badge info">ephemeral devices</span>
                  </Show>
                  <Show when={key() && !key()!.held}>
                    {" "}
                    <span class="badge warn">the host program does not have it</span>
                  </Show>
                </Show>
              </dd>
              <Show when={key()?.tailnet}>
                <dt>Tailnet</dt>
                <dd class="mono">{key()!.tailnet}</dd>
              </Show>
            </dl>
            <p class="hint m-0">
              The key is used only when a machine joins the tailnet. Machines that are on it already keep the key they
              joined with. An environment may use a key of another tailnet; devices of different tailnets can't reach
              each other. <A href="/tailnet">All of the tailnet</A>
            </p>
            <div class="row">
              <button type="button" class="btn" onClick={() => setSetting(true)}>
                {key()?.auth_key_set ? "Replace the key" : "Set a key for this environment"}
              </button>
              <Show when={key()?.auth_key_set}>
                <button type="button" class="btn danger" onClick={() => setRemoving(true)}>
                  Remove the key
                </button>
              </Show>
            </div>
          </div>
        </div>
        <EnvTailnetMembers env={p.env} />
        <AuthKeyDialog
          open={setting()}
          onClose={() => setSetting(false)}
          replacing={!!key()?.auth_key_set}
          env={p.env}
        />
        <RemoveKeyDialog open={removing()} onClose={() => setRemoving(false)} env={p.env} />
      </section>
    </Show>
  );
}
