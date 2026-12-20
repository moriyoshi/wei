import { createSignal, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useQueryClient } from "@tanstack/solid-query";
import { adoptCertGrant, declineCertGrant, decideCertRequest } from "../api/certs";
import { describeError } from "../api/client";
import { keys } from "../api/keys";
import type { CertGrantProposal, CertUpstreamRequest } from "../api/types";
import { groupFingerprint, middleTruncate, plain, sayEgress } from "../lib/egress";
import {
  grantProposalKey,
  proposalWords,
  trustExplanation,
  trustLabel,
  upstreamMachines,
  upstreamShown,
  upstreamTarget,
} from "../lib/certs";
import { markRequestAnswered, sayRequest } from "../lib/requests";
import { count } from "../lib/words";
import { IconSpinner } from "./icons";
import { Badge, Notice, Time } from "./ui";

/**
 * A request to trust the authority that a server showed, as a card: what the host's own handshake saw (nothing in it comes from a
 * machine), what trusting would mean, and the two answers. Only a person answers: the daemon refuses a machine, and refuses a plain
 * http page of another computer (the error is shown as it comes). `env` is empty while the page looks up which environment the request
 * belongs to; the buttons wait for it.
 */
export function UpstreamCard(p: { req: CertUpstreamRequest; env: string | undefined; compact?: boolean }) {
  const qc = useQueryClient();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [said, setSaid] = createSignal<string>();
  const r = () => p.req;
  const target = () => upstreamTarget(r());

  async function answer(decision: "trust" | "dismiss") {
    if (busy() || !p.env) return;
    setBusy(true);
    setError(undefined);
    try {
      await decideCertRequest(p.env, r().id, { decision });
      const text = decision === "trust" ? `Trusted for ${plain(r().host)}` : `Dismissed: ${target()}`;
      setSaid(text);
      sayEgress(text);
      void qc.invalidateQueries({ queryKey: keys.egressEnv(p.env) });
      void qc.invalidateQueries({ queryKey: keys.egress });
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }

  return (
    <article
      class="egress-card"
      aria-label={`${upstreamMachines(r())} reached ${target()}, which showed ${upstreamShown(r())}`}
      data-testid="cert-request"
    >
      <p class="egress-ask">
        <strong>{upstreamMachines(r())}</strong>
        <Show when={p.env}>
          {" "}
          <span class="muted">({plain(p.env)})</span>
        </Show>{" "}
        reached{" "}
        <span class="mono egress-dest" title={target()}>
          {middleTruncate(target())}
        </span>
        , which showed {upstreamShown(r())} that the host does not trust.
      </p>
      <p class="hint row">
        <Badge tone="warn">{r().self_signed ? "self-signed" : "unknown issuer"}</Badge>
        <span>{count(r().attempts, "attempt")}</span>
        <span>
          last <Time iso={r().last_at} />
        </span>
      </p>
      <dl class="kv dense" aria-label="What the server showed">
        <dt>Subject</dt>
        <dd class="mono" data-testid="cert-request-subject" title={plain(r().subject)}>
          {middleTruncate(plain(r().subject), 80)}
        </dd>
        <dt>Issuer</dt>
        <dd class="mono" data-testid="cert-request-issuer" title={plain(r().issuer)}>
          {r().self_signed ? "itself (self-signed)" : middleTruncate(plain(r().issuer), 80)}
        </dd>
        <dt>Fingerprint (SHA-256)</dt>
        <dd class="mono net-fp" data-testid="cert-request-fingerprint">
          {groupFingerprint(r().fingerprint)}
        </dd>
        <dt>Valid until</dt>
        <dd>
          <Time iso={r().not_after} />
        </dd>
        <dt>Why it failed</dt>
        <dd data-testid="cert-request-error">{middleTruncate(plain(r().error), 160)}</dd>
      </dl>
      <p class="hint" data-testid="cert-request-meaning">
        {trustExplanation(r())}
      </p>
      <Show
        when={!said()}
        fallback={
          <p class="hint" role="note" data-testid="cert-request-note">
            {said()}
          </p>
        }
      >
        <div class="row">
          <button
            type="button"
            class="btn small primary"
            disabled={busy() || !p.env}
            onClick={() => void answer("trust")}
          >
            {trustLabel(r())}
          </button>
          <button type="button" class="btn small" disabled={busy() || !p.env} onClick={() => void answer("dismiss")}>
            Dismiss
          </button>
          <Show when={busy()}>
            <IconSpinner size={14} />
          </Show>
        </div>
      </Show>
      <Show when={error()}>
        {(e) => (
          <Notice tone="bad" role="alert" label="Error">
            {describeError(e())}
          </Notice>
        )}
      </Show>
    </article>
  );
}

/**
 * What a machine's Vagrantfile asks for in `certificates`, as a card of the tray of requests from machines: the names, a problem the daemon
 * found (then only declining is offered, as in the Certificates section), and the two answers. Nothing is granted until a person says so; the
 * daemon refuses a machine, and the error is shown as it comes.
 */
export function GrantProposalCard(p: { env: string; proposal: CertGrantProposal }) {
  const qc = useQueryClient();
  const [busy, setBusy] = createSignal<"adopt" | "decline">();
  const [error, setError] = createSignal<unknown>();
  const x = () => p.proposal;
  async function act(what: "adopt" | "decline") {
    if (busy()) return;
    setBusy(what);
    setError(undefined);
    try {
      if (what === "adopt") await adoptCertGrant(p.env, x().machine);
      else await declineCertGrant(p.env, x().machine);
      markRequestAnswered(grantProposalKey(p.env, x().machine));
      sayRequest(
        what === "adopt"
          ? `${plain(x().machine)} may hold certificates now`
          : `Declined certificates for ${plain(x().machine)}`,
      );
      void qc.invalidateQueries({ queryKey: keys.certs(p.env) });
      void qc.invalidateQueries({ queryKey: keys.certsWaitingAll });
    } catch (e) {
      setError(e);
    } finally {
      setBusy(undefined);
    }
  }
  return (
    <article
      class="egress-card"
      aria-label={`The Vagrantfile of ${plain(x().machine)} asks for certificates`}
      data-testid="cert-grant-card"
    >
      <p class="egress-ask">
        <strong>{plain(x().machine)}</strong> <span class="muted">({plain(p.env)})</span>: its Vagrantfile asks for{" "}
        {proposalWords(x())}.
      </p>
      <p class="hint">
        Nothing is granted until you say so. A grant lets the machine&apos;s agent get certificates for these names from
        the environment&apos;s certificate manager.{" "}
        <A href={`/environments/${encodeURIComponent(p.env)}/network#certs`}>Open the Certificates section</A>
      </p>
      <Show when={x().problem}>
        <p class="field-error" data-testid="cert-grant-problem">
          {plain(x().problem ?? "")}
        </p>
      </Show>
      <div class="row">
        <button
          type="button"
          class="btn small primary"
          disabled={busy() !== undefined || !!x().problem}
          onClick={() => void act("adopt")}
        >
          {busy() === "adopt" ? "Granting..." : "Grant"}
          <span class="sr-only"> certificates to {plain(x().machine)}</span>
        </button>
        <button type="button" class="btn small" disabled={busy() !== undefined} onClick={() => void act("decline")}>
          {busy() === "decline" ? "Declining..." : "Decline"}
          <span class="sr-only"> for {plain(x().machine)}</span>
        </button>
        <Show when={busy()}>
          <IconSpinner size={14} />
        </Show>
      </div>
      <Show when={error()}>
        {(e) => (
          <Notice tone="bad" role="alert" label="Error">
            {describeError(e())}
          </Notice>
        )}
      </Show>
    </article>
  );
}
