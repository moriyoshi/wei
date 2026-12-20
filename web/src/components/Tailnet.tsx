import { createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { fieldError } from "../api/client";
import {
  deleteAuthKey,
  deleteEnvAuthKey,
  disableTailnet,
  enableTailnet,
  putAuthKey,
  putEnvAuthKey,
  serviceState,
  setTailnetEnabled,
  STATE_TEXT,
  STATE_TONE,
} from "../api/tailnet";
import type { TailnetMachine, TailnetOverview, TailnetRequest } from "../api/types";
import { toast } from "../lib/toasts";
const notify = (text: string) => toast({ kind: "success", text });
import { ConfirmDialog, ErrorNotice, Modal } from "./Modal";
import { Notice } from "./ui";

/** The state of a machine on the tailnet, as a badge. */
export function TailnetBadge(p: { m: Pick<TailnetMachine, "state"> }) {
  return <span class={`badge ${STATE_TONE[p.m.state]}`}>{STATE_TEXT[p.m.state]}</span>;
}

/** The name to use: what the tailnet gave, else what was asked for. */
export const deviceName = (m: TailnetMachine) => m.assigned ?? m.node;

/** What the settings of a membership say, in words. */
export function settingsText(m: TailnetMachine): string[] {
  return [
    m.incoming_only ? "Only answers (incoming only)" : "Both directions",
    m.dns ? "Tailnet names in the machine" : "No tailnet names in the machine",
    m.ssh ? "SSH of the tailnet on port 22" : "No SSH of the tailnet",
    ...(m.follow_recreate ? ["Follows the name when the machine is made again"] : []),
  ];
}

/** The four settings of a membership, as the fields of a form (one machine's, or every machine of an environment). */
export type TailnetFormState = {
  incoming: () => boolean;
  setIncoming: (v: boolean) => void;
  dns: () => boolean;
  setDns: (v: boolean) => void;
  ssh: () => boolean;
  setSsh: (v: boolean) => void;
  follow: () => boolean;
  setFollow: (v: boolean) => void;
};

export function createTailnetForm(
  from?: Pick<TailnetMachine, "incoming_only" | "dns" | "ssh" | "follow_recreate">,
): TailnetFormState & {
  reset: (s?: Pick<TailnetMachine, "incoming_only" | "dns" | "ssh" | "follow_recreate">) => void;
  request: () => TailnetRequest;
} {
  const [incoming, setIncoming] = createSignal(from?.incoming_only ?? false);
  const [dns, setDns] = createSignal(from?.dns ?? true);
  const [ssh, setSsh] = createSignal(from?.ssh ?? false);
  const [follow, setFollow] = createSignal(from?.follow_recreate ?? false);
  return {
    incoming,
    setIncoming,
    dns,
    setDns,
    ssh,
    setSsh,
    follow,
    setFollow,
    reset: (s) => {
      setIncoming(s?.incoming_only ?? false);
      setDns(s?.dns ?? true);
      setSsh(s?.ssh ?? false);
      setFollow(s?.follow_recreate ?? false);
    },
    request: () => ({ incoming_only: incoming(), dns: dns(), ssh: ssh(), follow_recreate: follow() }),
  };
}

/** What each setting does, said plainly. `what` is "the machine" or "each machine". */
export function TailnetFields(p: { form: TailnetFormState; what: string; idPrefix: string }) {
  const f = () => p.form;
  return (
    <div class="tailnet-fields">
      <label class="inline-field">
        <input
          type="checkbox"
          id={`${p.idPrefix}-incoming`}
          checked={f().incoming()}
          onChange={(e) => f().setIncoming(e.currentTarget.checked)}
        />{" "}
        Only answer: devices connect to {p.what}, and it can't start connections
      </label>
      <label class="inline-field">
        <input
          type="checkbox"
          id={`${p.idPrefix}-dns`}
          checked={f().dns()}
          onChange={(e) => f().setDns(e.currentTarget.checked)}
        />{" "}
        {p.what === "the machine" ? "The machine" : "Each machine"} can look up the tailnet's names
      </label>
      <label class="inline-field">
        <input
          type="checkbox"
          id={`${p.idPrefix}-ssh`}
          checked={f().ssh()}
          onChange={(e) => f().setSsh(e.currentTarget.checked)}
        />{" "}
        Tailscale SSH on port 22, in place of the machine's own sshd
      </label>
      <Show when={f().ssh()}>
        <p class="hint m-0 tailnet-ssh-note" role="note">
          With this on, no password or key is asked: any device that the tailnet's access rules let reach port 22 gets a
          shell as the machine's normal user. The machine's sshd no longer answers on the tailnet. Check the access
          rules before you turn it on.
        </p>
      </Show>
      <label class="inline-field">
        <input
          type="checkbox"
          id={`${p.idPrefix}-follow`}
          checked={f().follow()}
          onChange={(e) => f().setFollow(e.currentTarget.checked)}
        />{" "}
        Follow the name when {p.what === "the machine" ? "the machine is" : "a machine is"} made again (
        {p.what === "the machine" ? "the new machine" : "the new one"} gets a device of its own)
      </label>
    </div>
  );
}

/** Join the tailnet, or change how: the settings of a machine. */
export function TailnetSettingsDialog(p: {
  open: boolean;
  onClose: () => void;
  env: string;
  machine: string;
  current?: TailnetMachine;
}) {
  const form = createTailnetForm(p.current);
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const joined = () => !!p.current?.enabled;

  async function save(e: Event) {
    e.preventDefault();
    setBusy(true);
    setError(undefined);
    try {
      await enableTailnet(p.env, p.machine, form.request());
      notify(joined() ? `Saved the tailnet settings of ${p.machine}` : `${p.machine} is joining the tailnet`);
      p.onClose();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal
      open={p.open}
      onClose={p.onClose}
      title={joined() ? `Tailnet settings of ${p.machine}` : `Put ${p.machine} on the tailnet`}
      description={
        <p class="m-0">
          Nothing is installed in the machine and no key is put in it. The host program makes the machine a device of
          the tailnet, with its own name and address.
        </p>
      }
    >
      <form class="stack" onSubmit={save}>
        <TailnetFields form={form} what="the machine" idPrefix="tn-dialog" />
        <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
        <div class="dialog-foot">
          <button type="button" class="btn" onClick={p.onClose}>
            Cancel
          </button>
          <button type="submit" class="btn primary" disabled={busy()}>
            {busy() ? "Working..." : joined() ? "Save" : "Join the tailnet"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

/** Take a machine off the tailnet. */
export function LeaveDialog(p: { open: boolean; onClose: () => void; env: string; machine: string }) {
  return (
    <ConfirmDialog
      open={p.open}
      onClose={p.onClose}
      title={`Take ${p.machine} off the tailnet?`}
      confirmLabel="Take it off"
      danger
      onConfirm={() => disableTailnet(p.env, p.machine).then(() => notify(`${p.machine} is leaving the tailnet`))}
    >
      The device is logged out of the tailnet and disappears from its list, and its keys on the host are deleted. The
      auth key it joined with is not touched (a one-use key is spent). The machine itself keeps running and loses only
      its tailnet interface. Putting it back later gives it a new device with a new address.
    </ConfirmDialog>
  );
}

const loopback = (h: string) => h === "localhost" || h === "[::1]" || h === "::1" || h.startsWith("127.");
/** A key is not taken over plain http at an address that isn't this computer's: the daemon refuses it, and so does this page. */
export const insecureHere = () => location.protocol === "http:" && !loopback(location.hostname);

/**
 * Set or replace the host's auth key. The key is write-only: it goes into one request and is cleared from the page as soon as it is
 * sent, success or not; nothing here shows it, keeps it or puts it in a message.
 */
export function AuthKeyDialog(p: {
  open: boolean;
  onClose: () => void;
  replacing: boolean;
  /** The environment the key is for; none: the host-wide key. */ env?: string;
}) {
  const [busy, setBusy] = createSignal(false);
  const [ephemeral, setEphemeral] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  let input: HTMLInputElement | undefined;

  function close() {
    if (input) input.value = "";
    setEphemeral(false);
    setError(undefined);
    p.onClose();
  }
  async function send(e: Event) {
    e.preventDefault();
    const key = input?.value ?? "";
    if (input) input.value = ""; // gone from the page before the request goes out
    setBusy(true);
    setError(undefined);
    try {
      if (p.env) await putEnvAuthKey(p.env, key, ephemeral());
      else await putAuthKey(key);
      notify(p.env ? `The auth key of ${p.env} is kept` : "The auth key is kept");
      close();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      open={p.open}
      onClose={close}
      title={p.replacing ? "Replace the auth key" : "Set the auth key"}
      description={
        p.env ? (
          <p class="m-0">
            The machines of <span class="mono">{p.env}</span> join with this key instead of the host-wide one. Make it
            in the tailnet's admin console (Settings, Keys) and paste it here. The host program keeps it in a file only
            it can read; it is never shown again. It is used only when a machine joins: machines that are on the tailnet
            already keep the key they joined with. Another environment may use a key of another tailnet.
          </p>
        ) : (
          <p class="m-0">
            Make a key in the tailnet's admin console (Settings, Keys) and paste it here. It is kept on the host, in a
            file only the daemon and the host program can read, and it is never shown again. A machine takes it when it
            joins, unless its environment has a key of its own.
          </p>
        )
      }
    >
      <form class="stack" onSubmit={send}>
        <Show when={insecureHere()}>
          <div class="field-error" role="alert">
            This page came over plain http from another computer, so a key would cross the network in the clear. Open
            the page over https, or use <span class="mono">wei tailnet</span> on the host.
          </div>
        </Show>
        <div class="field">
          <label for="tailnet-key">Auth key</label>
          <input
            id="tailnet-key"
            ref={input}
            class="input mono"
            type="password"
            autocomplete="off"
            autocapitalize="off"
            spellcheck={false}
            name="tailnet-auth-key"
            placeholder="tskey-auth-..."
            required
            aria-describedby={fieldError(error(), "/auth_key") ? "tailnet-key-err" : undefined}
          />
          <Show when={fieldError(error(), "/auth_key")}>
            {(m) => (
              <span id="tailnet-key-err" class="field-error" role="alert">
                {m()}
              </span>
            )}
          </Show>
        </div>
        <Show when={p.env}>
          <label class="inline-field">
            <input type="checkbox" checked={ephemeral()} onChange={(e) => setEphemeral(e.currentTarget.checked)} /> The
            key makes ephemeral devices (the tailnet drops them when they are offline)
          </label>
        </Show>
        <Show when={error() !== undefined && !fieldError(error(), "/auth_key")}>
          <ErrorNotice error={error()} />
        </Show>
        <div class="dialog-foot">
          <button type="button" class="btn" onClick={close}>
            Cancel
          </button>
          <button type="submit" class="btn primary" disabled={busy() || insecureHere()}>
            {busy() ? "Working..." : "Keep the key"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

export function RemoveKeyDialog(p: { open: boolean; onClose: () => void; env?: string }) {
  return (
    <ConfirmDialog
      open={p.open}
      onClose={p.onClose}
      title={p.env ? `Remove the auth key of ${p.env}?` : "Remove the auth key?"}
      confirmLabel="Remove the key"
      danger
      onConfirm={() =>
        (p.env ? deleteEnvAuthKey(p.env) : deleteAuthKey()).then(() => notify("The auth key is removed"))
      }
    >
      {p.env
        ? "The machines of this environment use the host-wide key when they join from now on. Machines that have joined keep their own keys and stay on the tailnet."
        : "Machines that have joined keep their own keys and stay on the tailnet. Only a machine that joins later needs a key."}
    </ConfirmDialog>
  );
}

/** Problems the daemon lists, each saying what to do. */
export function Problems(p: { problems: string[] }) {
  return (
    <Show when={p.problems.length}>
      <ul class="plain-list tailnet-problems">
        <For each={p.problems}>{(t) => <li>{t}</li>}</For>
      </ul>
    </Show>
  );
}

export const TailnetLink = (p: { children?: any }) => <A href="/tailnet">{p.children ?? "Tailnet"}</A>;

/** Which auth key made a device join, in words. */
export const keyWords = (k: TailnetMachine["key"]) =>
  k === "environment" ? "the environment's key" : k === "host" ? "the host-wide key" : undefined;

/**
 * The switch of the feature: the daemon opens the narrow socket and starts the host program's service when it is turned on, and
 * stops both when it is turned off. `tailscale.enabled` in the configuration file settles it for an administrator; the switch is
 * then disabled and says why.
 */
export function ServiceCard(p: { o: TailnetOverview }) {
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [asking, setAsking] = createSignal(false);
  const st = () => serviceState(p.o);
  async function turnOn() {
    setBusy(true);
    setError(undefined);
    try {
      await setTailnetEnabled(true);
      notify("Tailscale is on");
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  const lockedWhy = () =>
    p.o.locked === "off"
      ? "The administrator turned it off with tailscale.enabled: false in /etc/wei/config.yaml. Remove that line and restart weid to turn it on here."
      : p.o.locked === "on"
        ? "The administrator turned it on with tailscale.enabled: true in /etc/wei/config.yaml. Change that file and restart weid to turn it off here."
        : undefined;
  return (
    <section class="card" aria-labelledby="tn-service">
      <h2 id="tn-service" class="card-head section-title">
        Tailscale
      </h2>
      <div class="card-body stack">
        <dl class="kv">
          <dt>State</dt>
          <dd data-testid="service-state">
            <span class={`badge ${st().tone}`}>{st().text}</span>
            <Show when={st().detail}>
              {" "}
              <span class="muted" data-testid="service-detail">
                {st().detail}
              </span>
            </Show>
          </dd>
        </dl>
        <p class="hint m-0">
          {p.o.configured
            ? "On: the daemon runs the host program (the service wei-tailscale), which makes the devices of the machines you choose."
            : "Off: nothing of Tailscale runs or listens on this computer."}
        </p>
        <div class="row">
          <Show
            when={p.o.configured}
            fallback={
              <button type="button" class="btn primary" disabled={busy() || !!p.o.locked} onClick={turnOn}>
                Turn on
              </button>
            }
          >
            <button type="button" class="btn danger" disabled={busy() || !!p.o.locked} onClick={() => setAsking(true)}>
              Turn off
            </button>
          </Show>
        </div>
        <Show when={lockedWhy()}>
          {(w) => (
            <Notice tone="info" role="status" label="Set in the configuration file">
              {w()}
            </Notice>
          )}
        </Show>
        <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
        <ConfirmDialog
          open={asking()}
          onClose={() => setAsking(false)}
          title="Turn Tailscale off?"
          confirmLabel="Turn off"
          danger
          onConfirm={() => setTailnetEnabled(false).then(() => notify("Tailscale is off"))}
        >
          The host program is stopped, so the devices of your machines go offline and the machines leave the tailnet's
          list of online devices. Their keys are kept and the machines stay chosen: turning Tailscale on again brings
          them back without asking again.
        </ConfirmDialog>
      </div>
    </section>
  );
}
