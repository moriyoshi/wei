import { createResource, createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { fieldError } from "../api/client";
import { closeFunnel, declineFunnel, getFunnelPort, openFunnel, useTailnet } from "../api/tailnet";
import type { TailnetFunnelAsk, TailnetFunnelRule } from "../api/types";
import { plain } from "../lib/egress";
import {
  FUNNEL_NOTICE,
  FUNNEL_PUBLIC_PORTS,
  FUNNEL_STATE_WORDS,
  publicMachines,
  publicSummary,
  sameFunnelUrl,
  shownUrl,
} from "../lib/funnel";
import { toast } from "../lib/toasts";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { insecureHere } from "./Tailnet";
import { Badge, Notice } from "./ui";

/** Marks a machine that something is public on, wherever the machine is shown. */
export function PublicBadge(p: { env: string; machine: string }) {
  const q = useTailnet();
  const rules = () => publicMachines(q.data).find((m) => m.env === p.env && m.machine === p.machine)?.rules;
  return (
    <Show when={rules()}>
      {(r) => (
        <Badge
          tone="bad"
          class="public-badge"
          data-testid="public-badge"
          title={`${FUNNEL_NOTICE} ${r()
            .map((x) => shownUrl(x.url) || `public port ${x.public_port}`)
            .join(", ")}`}
        >
          Public
          <span class="sr-only">
            {" "}
            on the internet:{" "}
            {r()
              .map((x) => shownUrl(x.url) || `port ${x.public_port}`)
              .join(", ")}
          </span>
        </Badge>
      )}
    </Show>
  );
}

/** On every page while anything is public: the sentence, and which machines. */
export function PublicBanner() {
  const q = useTailnet();
  const list = () => publicMachines(q.data);
  return (
    <Show when={list().length > 0}>
      <div class="main-notice">
        <Notice tone="warn" role="status" label="Public on the internet" testid="public-banner">
          <strong>{publicSummary(list())}.</strong> {FUNNEL_NOTICE}{" "}
          <For each={list()}>
            {(m, i) => (
              <>
                <Show when={i() > 0}>, </Show>
                <A
                  href={`/environments/${encodeURIComponent(m.env)}/machines/${encodeURIComponent(m.machine)}#tailnet`}
                  class="mono"
                >
                  {plain(m.machine)}
                </A>
              </>
            )}
          </For>
        </Notice>
      </div>
    </Show>
  );
}

/**
 * Opens a rule: the address it would have, the sentence, the machine's port and the field where the person types the address. The button
 * stays off until what is typed is the address; the daemon checks it again. Nothing here is a single click.
 */
export function FunnelOpenDialog(p: {
  env: string;
  machine: string;
  port: number;
  /** The machine's port that a Vagrantfile asked for on this public port. */ machinePort?: number;
  onClose: () => void;
}) {
  const [info] = createResource(() => getFunnelPort(p.env, p.machine, p.port));
  const [typed, setTyped] = createSignal("");
  const [mport, setMport] = createSignal(p.machinePort ? String(p.machinePort) : "");
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const url = () => info()?.url;
  const port = () => Number(mport());
  const portOk = () => Number.isInteger(port()) && port() >= 1 && port() <= 65535;
  const ready = () => sameFunnelUrl(typed(), url()) && portOk() && !insecureHere();

  async function open(e: Event) {
    e.preventDefault();
    if (!ready()) return;
    setBusy(true);
    setError(undefined);
    try {
      await openFunnel(p.env, p.machine, p.port, {
        machine_port: port(),
        confirm_url: typed().trim(),
      });
      toast({
        kind: "success",
        text: `Port ${port()} of ${p.machine} is public at ${shownUrl(url())}`,
      });
      p.onClose();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      open
      onClose={p.onClose}
      title={`Make port ${mport() || "..."} of ${p.machine} public?`}
      description={<p data-testid="funnel-notice">{info()?.notice ?? FUNNEL_NOTICE}</p>}
    >
      <form class="stack" onSubmit={open}>
        <Show when={insecureHere()}>
          <div class="field-error" role="alert">
            This page came over plain http from another computer. A service is not made public from here: open the page
            over https, or use <span class="mono">wei tailnet funnel open</span> on the host.
          </div>
        </Show>
        <Show when={info.error}>
          <ErrorNotice error={info.error} />
        </Show>
        <Show when={info() && !url()}>
          <Notice tone="warn" role="status">
            The public address is not known yet: the machine's device must be up on the tailnet first.
          </Notice>
        </Show>
        <div class="field">
          <label for="funnel-mport">The machine's port</label>
          <input
            id="funnel-mport"
            class="input mono"
            type="number"
            min="1"
            max="65535"
            inputmode="numeric"
            value={mport()}
            onInput={(e) => setMport(e.currentTarget.value)}
            required
            aria-describedby={fieldError(error(), "/machine_port") ? "funnel-mport-err" : undefined}
          />
          <Show when={fieldError(error(), "/machine_port")}>
            {(m) => (
              <span id="funnel-mport-err" class="field-error" role="alert">
                {m()}
              </span>
            )}
          </Show>
        </div>
        <Show when={url()}>
          <p>
            It will be public at{" "}
            <strong class="mono" data-testid="funnel-url">
              {url()}
            </strong>{" "}
            until you close it. It ends when the machine is destroyed or made again.
          </p>
        </Show>
        <div class="field">
          <label for="funnel-confirm">Type the address above to make it public</label>
          <input
            id="funnel-confirm"
            class="input mono"
            type="text"
            autocomplete="off"
            autocapitalize="off"
            spellcheck={false}
            value={typed()}
            onInput={(e) => setTyped(e.currentTarget.value)}
            aria-describedby={fieldError(error(), "/confirm_url") ? "funnel-confirm-err" : undefined}
          />
          <Show when={fieldError(error(), "/confirm_url")}>
            {(m) => (
              <span id="funnel-confirm-err" class="field-error" role="alert">
                {m()}
              </span>
            )}
          </Show>
        </div>
        <Show
          when={error() !== undefined && !fieldError(error(), "/confirm_url") && !fieldError(error(), "/machine_port")}
        >
          <ErrorNotice error={error()} />
        </Show>
        <DialogFoot
          onCancel={p.onClose}
          submit="Make it public"
          busyWord="Opening..."
          busy={busy()}
          disabled={!ready()}
          danger
        />
      </form>
    </Modal>
  );
}

function RuleLine(p: { env: string; machine: string; rule: TailnetFunnelRule }) {
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  async function close() {
    setBusy(true);
    setError(undefined);
    try {
      await closeFunnel(p.env, p.machine, p.rule.public_port);
      toast({
        kind: "success",
        text: `Public port ${p.rule.public_port} of ${p.machine} is closed`,
      });
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <li data-testid="funnel-rule" data-state={p.rule.state}>
      <div class="row">
        <Badge tone={p.rule.state === "up" ? "bad" : p.rule.state === "error" ? "warn" : "info"}>
          {FUNNEL_STATE_WORDS[p.rule.state] ?? p.rule.state}
        </Badge>
        <span class="mono">{shownUrl(p.rule.url) || `public port ${p.rule.public_port}`}</span>
        <span class="muted">
          to port {p.rule.machine_port}
          {p.rule.source === "vagrantfile" ? ", asked for by the Vagrantfile" : ""}
        </span>
        <button type="button" class="btn small" disabled={busy()} onClick={() => void close()}>
          Close<span class="sr-only"> public port {p.rule.public_port}</span>
        </button>
      </div>
      <Show when={p.rule.message}>
        <p class="hint">{p.rule.message}</p>
      </Show>
      <Show when={error()}>
        <ErrorNotice error={error()} />
      </Show>
    </li>
  );
}

/** What is public on a machine, what its Vagrantfile asks for, and the way to open a port (a dialog that wants the typed address). */
export function FunnelSection(p: {
  env: string;
  machine: string;
  /** The machine is a member of the tailnet. */ enabled: boolean;
  rules: TailnetFunnelRule[];
  forbidden: boolean;
  asks: TailnetFunnelAsk[];
}) {
  const [opening, setOpening] = createSignal<{
    port: number;
    machinePort?: number;
  }>();
  const rules = () => p.rules;
  const free = () => FUNNEL_PUBLIC_PORTS.filter((n) => !rules().some((r) => r.public_port === n));
  const asks = () =>
    p.asks.filter(
      (a) =>
        a.environment === p.env && a.machine === p.machine && !rules().some((r) => r.public_port === a.public_port),
    );
  return (
    <section class="well stack" aria-labelledby="funnel-head" data-testid="funnel-section">
      <h3 id="funnel-head">Public on the internet (Funnel)</h3>
      <Show when={p.forbidden}>
        <p class="note" data-testid="funnel-forbidden">
          This daemon does not allow Funnel (<span class="mono">tailscale.funnel: forbid</span> in its configuration).
        </p>
      </Show>
      <Show when={rules().length > 0} fallback={<p class="hint">Nothing of this machine is public.</p>}>
        <ul class="plain-list mid">
          <For each={rules()}>{(r) => <RuleLine env={p.env} machine={p.machine} rule={r} />}</For>
        </ul>
      </Show>
      <Show when={asks().length > 0}>
        <ul class="plain-list mid">
          <For each={asks()}>
            {(a) => (
              <li data-testid="funnel-ask" data-state={a.state}>
                Its Vagrantfile asks for public port {a.public_port} to reach port {a.machine_port}:{" "}
                {a.state === "declined"
                  ? "declined."
                  : a.state === "needs_member"
                    ? "the machine must join the tailnet first."
                    : a.state === "forbidden"
                      ? "not allowed by this daemon."
                      : "waiting for you."}
                <Show when={a.state === "pending" || a.state === "declined"}>
                  {" "}
                  <button
                    type="button"
                    class="btn small"
                    onClick={() =>
                      setOpening({
                        port: a.public_port,
                        machinePort: a.machine_port,
                      })
                    }
                  >
                    Allow
                    <span class="sr-only"> public port {a.public_port}</span>...
                  </button>
                </Show>
              </li>
            )}
          </For>
        </ul>
      </Show>
      <Show when={!p.forbidden && p.enabled}>
        <div class="row">
          <For each={free()}>
            {(n) => (
              <button
                type="button"
                class="btn small"
                data-testid={`funnel-open-${n}`}
                onClick={() => setOpening({ port: n })}
              >
                Make public on port {n}...
              </button>
            )}
          </For>
        </div>
      </Show>
      <Show when={opening()}>
        {(o) => (
          <FunnelOpenDialog
            env={p.env}
            machine={p.machine}
            port={o().port}
            machinePort={o().machinePort}
            onClose={() => setOpening(undefined)}
          />
        )}
      </Show>
    </section>
  );
}

/** One ask in the tray: who asks for what, and the answers: allow (which wants the typed address) and decline. Only a person answers. */
export function FunnelAskCard(p: { ask: TailnetFunnelAsk }) {
  const [opening, setOpening] = createSignal(false);
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const a = () => p.ask;
  async function decline() {
    setBusy(true);
    setError(undefined);
    try {
      await declineFunnel(a().environment, a().machine, a().public_port);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <article
      class="egress-card"
      aria-label={`${plain(a().machine)} asks to make a port public on the internet`}
      data-testid="funnel-ask-card"
    >
      <p class="egress-ask">
        <strong>{plain(a().machine)}</strong> <span class="muted">({plain(a().environment)})</span>: its Vagrantfile
        asks to make port {a().machine_port} public on the internet, at public port {a().public_port}. {FUNNEL_NOTICE}
      </p>
      <div class="row">
        <button
          type="button"
          class="btn small primary"
          disabled={busy() || insecureHere()}
          onClick={() => setOpening(true)}
        >
          Allow...
          <span class="sr-only">
            {" "}
            {plain(a().machine)} public port {a().public_port}
          </span>
        </button>
        <button type="button" class="btn small" disabled={busy() || insecureHere()} onClick={() => void decline()}>
          Decline
          <span class="sr-only">
            {" "}
            {plain(a().machine)} public port {a().public_port}
          </span>
        </button>
      </div>
      <Show when={insecureHere()}>
        <p class="hint" role="note">
          A service is not made public over plain http from another computer. Open this page over https, or use{" "}
          <span class="mono">wei tailnet funnel open</span> on the host.
        </p>
      </Show>
      <Show when={error()}>
        <ErrorNotice error={error()} />
      </Show>
      <Show when={opening()}>
        <FunnelOpenDialog
          env={a().environment}
          machine={a().machine}
          port={a().public_port}
          machinePort={a().machine_port}
          onClose={() => setOpening(false)}
        />
      </Show>
    </article>
  );
}
