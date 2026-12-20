import { createEffect, createSignal, createUniqueId, Show } from "solid-js";
import { A } from "@solidjs/router";
import { FeatureExplain, FeatureSwitch } from "../../components/FeatureSwitch";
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
import { FunnelSection } from "../../components/Funnel";

/**
 * A machine's place on the tailnet, in the Tailnet section of its Settings tab. Its head is the head of the Logs and Telemetry tabs: one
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
          this environment on <A href={`/environments/${encodeURIComponent(p.env.name)}/network#tailnet`}>its page</A>.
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
    <FeatureSwitch
      id="cfg-tailnet"
      sectionId="tailnet"
      title="Tailnet"
      class="anchor-section"
      ready={!!q.data}
      fallback={<span class="muted">{q.isError ? "Couldn't read the tailnet." : "Loading the tailnet..."}</span>}
      label="Put this machine on the tailnet"
      on={on()}
      disabled={busy() || (!on() && !!blocked())}
      describedBy={`${ids}-why ${ids}-explain`}
      onToggle={() => (on() ? setLeaving(true) : void save(true))}
      origin={origin()}
      originTestId="tailnet-origin"
      actions={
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
      }
    >
      <Show when={q.data}>
        {(o) => (
          <>
            <Show when={blocked()}>
              {(why) => (
                <p id={`${ids}-why`} class="note" role="status" data-testid="tailnet-blocked">
                  {why()}
                </p>
              )}
            </Show>
            <FeatureExplain id={`${ids}-explain`}>
              Switching this on makes the machine a device of your tailnet, with its own name and address. Nothing is
              installed in the machine and no key is put in it: the host program joins for it, and the machine gets one
              network interface. Which devices can reach it, and what it can reach, is decided by the tailnet's access
              rules.
            </FeatureExplain>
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
                    <dd class="row">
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
                class="well"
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
                    <span class="hint">Applied to the running device within seconds; the machine does not rejoin.</span>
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
            <Show
              when={
                member()?.enabled ||
                (o().funnel_requests ?? []).some((a) => a.environment === p.env.name && a.machine === p.m.name)
              }
            >
              <FunnelSection
                env={p.env.name}
                machine={p.m.name}
                enabled={on()}
                rules={member()?.funnel ?? []}
                forbidden={!!o().funnel_forbidden}
                asks={o().funnel_requests ?? []}
              />
            </Show>
            <p class="hint">
              <A href="/tailnet">All of the tailnet</A>
            </p>
          </>
        )}
      </Show>
      <Show when={leaving()}>
        <LeaveDialog open onClose={() => setLeaving(false)} env={p.env.name} machine={p.m.name} />
      </Show>
    </FeatureSwitch>
  );
}
