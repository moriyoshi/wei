import { createEffect, createSignal, createUniqueId, Show } from "solid-js";
import { A } from "@solidjs/router";
import { enableTailnet, envKeyOf, memberOf, useTailnet } from "../../api/tailnet";
import type { Environment, Machine } from "../../api/types";
import { absoluteTime } from "../../lib/format";
import { toast } from "../../lib/toasts";
import { CopyButton } from "../../components/CopyButton";
import {
  createTailnetForm,
  deviceName,
  keyWords,
  LeaveDialog,
  Problems,
  TailnetBadge,
  TailnetFields,
} from "../../components/Tailnet";
import { ErrorNotice } from "../../components/Modal";

/**
 * A machine's place on the tailnet, in the Tailnet section of its Overview. Its head is the head of the Logs and Telemetry tabs: one
 * switch, who set it, how it is going; below it what the device is and the settings, which can be changed while it is on (the host
 * program applies them to the running device within seconds; nothing needs a rejoin). Only what the API has: no sign-in link, no ports.
 */
export function TailnetSection(p: { env: Environment; m: Machine }) {
  const q = useTailnet();
  const ids = createUniqueId();
  const form = createTailnetForm();
  const [leaving, setLeaving] = createSignal(false);
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const member = () => memberOf(q.data, p.env.name, p.m.name);
  const on = () => !!member()?.enabled;
  const created = () => p.m.state !== "not_created";
  // The form follows the machine's settings (also when someone else changes them).
  const sig = () => {
    const m = member();
    return m ? `${m.incoming_only}${m.dns}${m.ssh}${m.follow_recreate}` : "-";
  };
  createEffect(() => {
    sig();
    form.reset(member());
  });
  const dirty = () => {
    const m = member();
    return (
      !!m &&
      (form.incoming() !== m.incoming_only ||
        form.dns() !== m.dns ||
        form.ssh() !== m.ssh ||
        form.follow() !== m.follow_recreate)
    );
  };
  const hasKey = () => !!q.data?.auth_key_set || !!envKeyOf(q.data, p.env.name)?.auth_key_set;
  // Why the switch can't be turned on, with where to go about it.
  const blocked = () => {
    const o = q.data;
    if (!o || on()) return undefined; // a member can always be taken off
    if (!o.configured)
      return o.locked === "off" ? (
        <>
          Tailscale is turned off in the configuration file (<span class="mono">tailscale.enabled: false</span>). See{" "}
          <A href="/tailnet">Tailnet</A>.
        </>
      ) : (
        <>
          Tailscale isn't turned on in this daemon. Turn it on on the <A href="/tailnet">Tailnet</A> page.
        </>
      );
    if (!created()) return <>The machine has not been made yet. Bring it up first.</>;
    if (!hasKey())
      return (
        <>
          There is no auth key to join with. Set one for the host on the <A href="/tailnet">Tailnet</A> page, or for
          this environment on <A href={`/environments/${encodeURIComponent(p.env.name)}#tailnet`}>its page</A>.
        </>
      );
    return undefined;
  };

  async function save(joining: boolean) {
    setBusy(true);
    setError(undefined);
    try {
      await enableTailnet(p.env.name, p.m.name, form.request());
      toast({
        kind: "success",
        text: joining ? `${p.m.name} is joining the tailnet` : `Saved the tailnet settings of ${p.m.name}`,
      });
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  const origin = () => {
    const m = member();
    return m ? `Set by a person${m.enabled_at ? `, ${absoluteTime(m.enabled_at)}` : ""}` : "Not set by anyone";
  };

  return (
    <section class="card tailnet-pane" aria-labelledby="ov-tailnet" id="tailnet">
      <header class="card-head log-head">
        <h2 id="ov-tailnet" class="section-title">
          Tailnet
        </h2>
        <Show
          when={q.data}
          fallback={<span class="muted">{q.isError ? "Couldn't read the tailnet." : "Loading the tailnet..."}</span>}
        >
          <button
            type="button"
            role="switch"
            class="log-switch"
            aria-checked={on()}
            aria-describedby={`${ids}-why ${ids}-explain`}
            disabled={busy() || (!on() && !!blocked())}
            onClick={() => (on() ? setLeaving(true) : void save(true))}
          >
            <span class="log-switch-knob" aria-hidden="true" />
            {/* The heading says what the switch is for; screen readers still get its name. */}
            <span class="sr-only">Put this machine on the tailnet</span>
            <span class="log-switch-state" aria-hidden="true">
              {on() ? "on" : "off"}
            </span>
          </button>
          <span class="log-origin hint" data-testid="tailnet-origin">
            {origin()}
          </span>
          <Show when={member()}>
            {(m) => (
              <span data-testid="tailnet-state">
                <TailnetBadge m={m()} />
                <Show when={m().message}>
                  {" "}
                  <span class="muted">{m().message}</span>
                </Show>
              </span>
            )}
          </Show>
        </Show>
      </header>
      <div class="card-body logs-body stack">
        <Show when={q.data}>
          {(o) => (
            <>
              <Show when={blocked()}>
                {(why) => (
                  <p id={`${ids}-why`} class="m-0 log-state-line" role="status" data-testid="tailnet-blocked">
                    {why()}
                  </p>
                )}
              </Show>
              <p id={`${ids}-explain`} class="hint m-0 log-explain">
                Switching this on makes the machine a device of your tailnet, with its own name and address. Nothing is
                installed in the machine and no key is put in it: the host program joins for it, and the machine gets
                one network interface. Which devices can reach it, and what it can reach, is decided by the tailnet's
                access rules.
              </p>
              <Show when={!member() && o().problems.length}>
                <Problems problems={o().problems} />
              </Show>
              <Show when={member()}>
                {(m) => (
                  <dl class="kv">
                    <Show when={deviceName(m())}>
                      <dt>Device</dt>
                      <dd class="mono">
                        {deviceName(m())}
                        <Show when={m().assigned && m().node && m().assigned !== m().node}>
                          {" "}
                          <span class="muted">(asked for {m().node})</span>
                        </Show>
                      </dd>
                    </Show>
                    <Show when={m().enabled && m().state === "up" && deviceName(m()) && (m().tailnet ?? o().tailnet)}>
                      <dt>Name</dt>
                      <dd class="copy-line">
                        <span
                          class="mono"
                          data-testid="machine-tailnet-name"
                        >{`${deviceName(m())}.${m().tailnet ?? o().tailnet}`}</span>
                        <CopyButton
                          icon
                          small
                          text={() => `${deviceName(m())}.${m().tailnet ?? o().tailnet}`}
                          label="Copy the machine's tailnet name"
                          copiedStatus="Tailnet name copied"
                        />
                      </dd>
                    </Show>
                    <Show when={m().ip4 || m().ip6}>
                      <dt>Addresses</dt>
                      <dd class="mono">{[m().ip4, m().ip6].filter(Boolean).join(", ")}</dd>
                    </Show>
                    <Show when={m().tailnet ?? o().tailnet}>
                      <dt>Tailnet</dt>
                      <dd class="mono" data-testid="machine-tailnet">
                        {m().tailnet ?? o().tailnet}
                      </dd>
                    </Show>
                    <Show when={keyWords(m().key)}>
                      <dt>Joined with</dt>
                      <dd data-testid="machine-key">{keyWords(m().key)}</dd>
                    </Show>
                  </dl>
                )}
              </Show>
              <Show when={!blocked() || on()}>
                <form
                  class="log-settings"
                  aria-label="Tailnet settings"
                  onSubmit={(e) => {
                    e.preventDefault();
                    void save(false);
                  }}
                >
                  <TailnetFields form={form} what="the machine" idPrefix={`${ids}-f`} />
                  <Show when={on()}>
                    <div class="row">
                      <button type="submit" class="btn" disabled={busy() || !dirty()}>
                        Save settings
                      </button>
                      <span class="hint">
                        Applied to the running device within seconds; the machine does not rejoin.
                      </span>
                    </div>
                  </Show>
                  <Show when={!on()}>
                    <span class="hint">These settings are used when you switch it on.</span>
                  </Show>
                </form>
              </Show>
              <Show when={error()}>
                <ErrorNotice error={error()} />
              </Show>
              <p class="hint m-0">
                <A href="/tailnet">All of the tailnet</A>
              </p>
            </>
          )}
        </Show>
      </div>
      <Show when={leaving()}>
        <LeaveDialog open onClose={() => setLeaving(false)} env={p.env.name} machine={p.m.name} />
      </Show>
    </section>
  );
}
