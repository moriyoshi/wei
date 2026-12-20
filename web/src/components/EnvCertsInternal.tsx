import { createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useQueryClient } from "@tanstack/solid-query";
import {
  adoptCertGrant,
  declineCertGrant,
  isCertNameTaken,
  issueCertificate,
  revokeCertGrant,
  revokeCertificate,
  setCertGrant,
  setCertPolicy,
  useCerts,
  useCertsInternal,
} from "../api/certs";
import { ApiError } from "../api/client";
import { useEnvEgress } from "../api/egress";
import { keys } from "../api/keys";
import type { CertGrant, CertGrantProposal, CertInternal, CertIssueResult, CertsOverview } from "../api/types";
import { environmentTrustWords, groupFingerprint, plain, middleTruncate } from "../lib/egress";
import {
  checkCsrPem,
  grantSourceWords,
  grantWords,
  internalState,
  issuedFileName,
  parseDays,
  parseGrantNames,
  proposalWords,
} from "../lib/certs";
import { useNow } from "../lib/clock";
import { saveBlob } from "../lib/download";
import { toast } from "../lib/toasts";
import { count } from "../lib/words";
import { CopyButton } from "./CopyButton";
import { ConfirmDialog, DialogFoot, ErrorNotice, ModalButton } from "./Modal";
import { TrustCoverage } from "./TrustCoverage";
import { Badge, EmptyLine, Loading, Time } from "./ui";

/** The reason a field has in an error of the daemon: the first field whose pointer starts with one of `pointers`. */
function fieldAt(e: unknown, ...pointers: string[]): string | undefined {
  if (!(e instanceof ApiError)) return undefined;
  return e.fields.find((f) => pointers.some((p) => f.pointer === p || f.pointer.startsWith(`${p}/`)))?.reason;
}
const onlyFields = (e: unknown, ...pointers: string[]) =>
  e instanceof ApiError && e.fields.length > 0 && e.fields.every((f) => pointers.some((p) => f.pointer.startsWith(p)));

/**
 * The machines' own certificates, in the Certificates section while the plugin runs: how long they last, what the Vagrantfiles ask for (a
 * person adopts or declines), the machines that may hold certificates, the certificates that are live (revoke), and the person's own issue. The
 * plugin keeps no certificate and no key of these; what a person's issue shows once is not kept anywhere, here either.
 */
export function MachineCertsSection(p: { env: string; d: CertsOverview }) {
  const qc = useQueryClient();
  const now = useNow();
  const internal = useCertsInternal(
    () => p.env,
    () => "",
  );
  const [revokingGrant, setRevokingGrant] = createSignal<CertGrant>();
  const [revokingCert, setRevokingCert] = createSignal<CertInternal>();
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: keys.certs(p.env) });
    void qc.invalidateQueries({ queryKey: keys.certsWaitingAll });
  };
  const proposals = () => p.d.proposals ?? [];
  const grants = () => p.d.grants ?? [];
  return (
    <>
      <div class="section-head">
        <h3 class="section-title">Machines' own certificates</h3>
        <div class="row-inline">
          <ModalButton
            label="Grant a machine..."
            title="Let a machine hold certificates"
            testid="certs-grant-open"
            description={
              <p class="hint">
                A machine always owns its own name and the names under it. Name more here, and its agent can get
                certificates for them; it can never get any other name.
              </p>
            }
          >
            {(done) => <GrantForm env={p.env} onDone={() => (refresh(), done())} onCancel={done} />}
          </ModalButton>
          <ModalButton
            label="Issue a certificate..."
            title="Issue a certificate for a machine"
            testid="certs-issue-open"
            description={
              <p class="hint">
                For the machine's own names, or the names its grant adds. With a certificate request of yours the key
                stays with you; without one the plugin makes a key and shows it once.
              </p>
            }
          >
            {(done) => <IssueForm env={p.env} onDone={() => (refresh(), done())} onCancel={done} />}
          </ModalButton>
        </div>
      </div>
      <p class="hint measure" data-testid="certs-policy">
        Machines get certificates for their own names from this environment's authority, and nothing else: it can sign
        no name outside the zone <span class="mono">{plain(p.d.authority.zone ?? "")}</span> and no address outside the
        peers' network. A certificate lasts <strong>{p.d.policy?.lifetime_days ?? 7} days</strong>; the machine's agent
        renews it after two thirds of that.{" "}
        <ModalButton
          label="Change"
          title="How long a certificate lasts"
          testid="certs-policy-open"
          description={<p class="hint">It applies to the certificates issued from now on.</p>}
        >
          {(done) => (
            <PolicyForm
              env={p.env}
              days={p.d.policy?.lifetime_days ?? 7}
              onDone={() => (refresh(), done())}
              onCancel={done}
            />
          )}
        </ModalButton>
      </p>
      <Show when={proposals().length > 0}>
        <ul class="plain-list mid" data-testid="certs-proposals" aria-label="What Vagrantfiles ask for">
          <For each={proposals()}>
            {(x) => (
              <li>
                <ProposalCard env={p.env} x={x} onDone={refresh} />
              </li>
            )}
          </For>
        </ul>
      </Show>
      <div class="card table-wrap" data-testid="certs-grants">
        <Show when={grants().length > 0} fallback={<EmptyLine card>No machine may hold certificates yet.</EmptyLine>}>
          <table class="t">
            <caption class="sr-only">Machines of {p.env} that may hold certificates</caption>
            <thead>
              <tr>
                <th scope="col">Machine</th>
                <th scope="col">May hold certificates for</th>
                <th scope="col" class="hide-sm">
                  Granted
                </th>
                <th scope="col" class="act-end">
                  <span class="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              <For each={grants()}>
                {(g) => (
                  <tr data-testid="certs-grant">
                    <td class="mono">{plain(g.machine)}</td>
                    <td class="mono" data-testid="certs-grant-names">
                      {grantWords(g)}
                    </td>
                    <td class="hide-sm">
                      <Time iso={g.at} />
                      <span class="muted">
                        {" "}
                        by {plain(g.by ?? "")} ({grantSourceWords(g.source)})
                      </span>
                    </td>
                    <td class="act-end">
                      <button type="button" class="btn small danger" onClick={() => setRevokingGrant(g)}>
                        Revoke
                        <span class="sr-only"> the grant of {plain(g.machine)}</span>
                      </button>
                    </td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </Show>
      </div>
      <div class="card table-wrap" data-testid="certs-internal">
        <Show when={!internal.isPending} fallback={<Loading what="the machines' certificates" />}>
          <Show when={internal.data} fallback={<ErrorNotice error={internal.error} />}>
            {(l) => (
              <Show
                when={l().certificates.length > 0}
                fallback={<EmptyLine card>No machine has a certificate of its own now.</EmptyLine>}
              >
                <table class="t">
                  <caption class="sr-only">Certificates of the machines of {p.env}</caption>
                  <thead>
                    <tr>
                      <th scope="col">Machine</th>
                      <th scope="col">Names</th>
                      <th scope="col">Serial</th>
                      <th scope="col">Ends</th>
                      <th scope="col">State</th>
                      <th scope="col" class="act-end">
                        <span class="sr-only">Actions</span>
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    <For each={l().certificates}>
                      {(c) => {
                        const st = () => internalState(c, now());
                        return (
                          <tr data-testid="certs-internal-row">
                            <td class="mono">{plain(c.machine)}</td>
                            <td class="mono">{c.names.map(plain).join(", ")}</td>
                            <td class="mono" title={c.serial}>
                              {middleTruncate(c.serial, 14)}
                            </td>
                            <td>
                              <Time iso={c.not_after} />
                            </td>
                            <td>
                              <Badge tone={st().tone}>{st().text}</Badge>
                              <Show when={c.revoked && c.reason}>
                                <div class="hint">{plain(c.reason ?? "")}</div>
                              </Show>
                            </td>
                            <td class="act-end">
                              <Show when={!c.revoked}>
                                <button type="button" class="btn small danger" onClick={() => setRevokingCert(c)}>
                                  Revoke
                                  <span class="sr-only"> the certificate {c.serial}</span>
                                </button>
                              </Show>
                            </td>
                          </tr>
                        );
                      }}
                    </For>
                  </tbody>
                </table>
              </Show>
            )}
          </Show>
        </Show>
      </div>
      <ConfirmDialog
        open={revokingGrant() !== undefined}
        onClose={() => setRevokingGrant(undefined)}
        title="Take the grant away?"
        confirmLabel="Revoke the grant"
        busyWord="Revoking..."
        danger
        onConfirm={async () => {
          const g = revokingGrant()!;
          await revokeCertGrant(p.env, g.machine);
          refresh();
          toast({
            kind: "success",
            text: `${g.machine} may hold no certificates now`,
          });
        }}
      >
        {plain(revokingGrant()?.machine ?? "")} can ask for no more certificates, and every certificate it holds is
        revoked: its agent removes them within a minute and nothing renews them.
      </ConfirmDialog>
      <ConfirmDialog
        open={revokingCert() !== undefined}
        onClose={() => setRevokingCert(undefined)}
        title="Revoke this certificate?"
        confirmLabel="Revoke"
        busyWord="Revoking..."
        danger
        onConfirm={async () => {
          const c = revokingCert()!;
          await revokeCertificate(p.env, c.serial);
          refresh();
          toast({
            kind: "success",
            text: `Revoked the certificate of ${c.machine}`,
          });
        }}
      >
        The certificate {revokingCert()?.serial} of {plain(revokingCert()?.machine ?? "")} is listed as revoked. The
        machine's agent removes it within a minute and does not renew it. There is no revocation list for other programs
        to read: certificates are short-lived instead.
      </ConfirmDialog>
    </>
  );
}

/** What a Vagrantfile asks for, and nobody has answered: a person grants it or declines. */
function ProposalCard(p: { env: string; x: CertGrantProposal; onDone: () => void }) {
  const [busy, setBusy] = createSignal<"adopt" | "decline">();
  const [error, setError] = createSignal<unknown>();
  async function act(what: "adopt" | "decline") {
    setBusy(what);
    setError(undefined);
    try {
      if (what === "adopt") await adoptCertGrant(p.env, p.x.machine);
      else await declineCertGrant(p.env, p.x.machine);
      toast({
        kind: "success",
        text: what === "adopt" ? `${p.x.machine} may hold certificates now` : `Declined for ${p.x.machine}`,
      });
      p.onDone();
    } catch (e) {
      setError(e);
    } finally {
      setBusy(undefined);
    }
  }
  return (
    <div class="card card-body stack" data-testid="certs-proposal">
      <div class="row">
        <strong class="mono">{plain(p.x.machine)}</strong>
        <Badge tone={p.x.state === "declined" ? "" : "warn"}>
          {p.x.state === "declined" ? "Declined" : "Asked for"}
        </Badge>
      </div>
      <p>
        The Vagrantfile of <span class="mono">{plain(p.x.machine)}</span> asks for {proposalWords(p.x)}. Nothing is
        granted until you say so.
      </p>
      <Show when={p.x.problem}>
        <p class="field-error" data-testid="certs-proposal-problem">
          {plain(p.x.problem ?? "")}
        </p>
      </Show>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <div class="row-inline">
        <button
          type="button"
          class="btn small primary"
          disabled={busy() !== undefined || !!p.x.problem}
          onClick={() => void act("adopt")}
        >
          {busy() === "adopt" ? "Granting..." : "Grant"}
          <span class="sr-only"> certificates to {plain(p.x.machine)}</span>
        </button>
        <Show when={p.x.state !== "declined"}>
          <button type="button" class="btn small" disabled={busy() !== undefined} onClick={() => void act("decline")}>
            {busy() === "decline" ? "Declining..." : "Decline"}
            <span class="sr-only"> for {plain(p.x.machine)}</span>
          </button>
        </Show>
      </div>
    </div>
  );
}

/** Grant a machine: its name, and the names it may have besides its own. It replaces the machine's grant. */
function GrantForm(p: { env: string; machine?: string; onDone: () => void; onCancel: () => void }) {
  const [machine, setMachine] = createSignal(p.machine ?? "");
  const [names, setNames] = createSignal("");
  const [local, setLocal] = createSignal<{
    field: "machine" | "names";
    reason: string;
  }>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const atMachine = () => (local()?.field === "machine" ? local()!.reason : undefined);
  const atNames = () => (local()?.field === "names" ? local()!.reason : fieldAt(error(), "/names"));
  const elsewhere = () => (onlyFields(error(), "/names") ? undefined : error());
  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    if (!machine().trim()) return setLocal({ field: "machine", reason: "Give the machine's name." });
    const n = parseGrantNames(names());
    if (!n.ok) return setLocal({ field: "names", reason: n.error });
    setLocal(undefined);
    setBusy(true);
    try {
      await setCertGrant(p.env, machine().trim(), n.names);
      toast({
        kind: "success",
        text: `${machine().trim()} may hold certificates`,
      });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form class="stack" onSubmit={submit} noValidate aria-label="Grant a machine" data-testid="certs-grant-form">
      <div class="field">
        <label for="certs-grant-machine">Machine</label>
        <input
          id="certs-grant-machine"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          value={machine()}
          aria-invalid={atMachine() ? "true" : undefined}
          aria-describedby="certs-grant-machine-msg"
          onInput={(e) => (setMachine(e.currentTarget.value), setLocal(undefined))}
        />
        <span id="certs-grant-machine-msg" class={atMachine() ? "field-error" : "hint"}>
          {atMachine() ?? "The machine's name, as the environment lists it."}
        </span>
      </div>
      <div class="field">
        <label for="certs-grant-names">More names (optional)</label>
        <input
          id="certs-grant-names"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          placeholder="api, admin.shop.wei.internal"
          value={names()}
          aria-invalid={atNames() ? "true" : undefined}
          aria-describedby="certs-grant-names-msg"
          onInput={(e) => (setNames(e.currentTarget.value), setLocal(undefined))}
        />
        <span id="certs-grant-names-msg" class={atNames() ? "field-error" : "hint"}>
          {atNames() ??
            "A label such as api is api.<zone>; or a name that ends in the zone, or an address of the peers' network. Separate with commas. At most 16. A name another machine holds is refused."}
        </span>
      </div>
      <Show when={elsewhere()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <Show when={isCertNameTaken(error())}>
        <span class="hint" role="status">
          Take the name from the other machine first (revoke its grant, or grant it without the name).
        </span>
      </Show>
      <DialogFoot onCancel={p.onCancel} submit="Grant" busyWord="Granting..." busy={busy()} />
    </form>
  );
}

/** How many days a certificate lasts. */
function PolicyForm(p: { env: string; days: number; onDone: () => void; onCancel: () => void }) {
  const [days, setDays] = createSignal(String(p.days));
  const [local, setLocal] = createSignal<string>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const at = () => local() ?? fieldAt(error(), "/lifetime_days");
  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    const d = parseDays(days());
    if (!d.ok) return setLocal(d.error);
    setLocal(undefined);
    setBusy(true);
    try {
      await setCertPolicy(p.env, d.days);
      toast({
        kind: "success",
        text: `Certificates last ${count(d.days, "day")} from now on`,
      });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form
      class="stack"
      onSubmit={submit}
      noValidate
      aria-label="How long a certificate lasts"
      data-testid="certs-policy-form"
    >
      <div class="field">
        <label for="certs-policy-days">Days</label>
        <input
          id="certs-policy-days"
          class="input"
          inputmode="numeric"
          autocomplete="off"
          value={days()}
          aria-invalid={at() ? "true" : undefined}
          aria-describedby="certs-policy-days-msg"
          onInput={(e) => (setDays(e.currentTarget.value), setLocal(undefined))}
        />
        <span id="certs-policy-days-msg" class={at() ? "field-error" : "hint"}>
          {at() ?? "1 to 90. A week is the default; the agent renews after two thirds of it."}
        </span>
      </div>
      <Show when={!at() ? error() : undefined}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot onCancel={p.onCancel} submit="Save" busyWord="Saving..." busy={busy()} />
    </form>
  );
}

/**
 * A person's issue: the machine, its names, a request of the person's (the key stays with them) or none (the plugin makes the key and the
 * answer holds it once). The answer, with a key, is shown here and kept nowhere: it is dropped from this form when the dialog is closed,
 * and it is never in the query cache.
 */
function IssueForm(p: { env: string; onDone: () => void; onCancel: () => void }) {
  const [machine, setMachine] = createSignal("");
  const [names, setNames] = createSignal("");
  const [csr, setCsr] = createSignal("");
  const [client, setClient] = createSignal(false);
  const [days, setDays] = createSignal("");
  const [local, setLocal] = createSignal<{
    field: "machine" | "names" | "csr" | "days";
    reason: string;
  }>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const [result, setResult] = createSignal<CertIssueResult>();
  const at = (f: "machine" | "names" | "csr" | "days", pointer: string) =>
    local()?.field === f ? local()!.reason : fieldAt(error(), pointer);
  const elsewhere = () => (onlyFields(error(), "/names", "/csr", "/machine", "/lifetime_days") ? undefined : error());
  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    if (!machine().trim()) return setLocal({ field: "machine", reason: "Give the machine's name." });
    const n = parseGrantNames(names());
    if (!n.ok) return setLocal({ field: "names", reason: n.error });
    const bad = checkCsrPem(csr());
    if (bad) return setLocal({ field: "csr", reason: bad });
    let d: number | undefined;
    if (days().trim()) {
      const x = parseDays(days());
      if (!x.ok) return setLocal({ field: "days", reason: x.error });
      d = x.days;
    }
    setLocal(undefined);
    setBusy(true);
    try {
      const r = await issueCertificate(p.env, {
        machine: machine().trim(),
        ...(n.names.length ? { names: n.names } : {}),
        ...(csr().trim() ? { csr: csr().trim() } : {}),
        ...(client() ? { client_auth: true } : {}),
        ...(d !== undefined ? { lifetime_days: d } : {}),
      });
      setResult(r);
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  /** The person is done with what was shown: nothing of it stays in the page. */
  function finish() {
    setResult(undefined);
    p.onDone();
  }
  return (
    <Show
      when={result()}
      fallback={
        <form
          class="stack"
          onSubmit={submit}
          noValidate
          aria-label="Issue a certificate"
          data-testid="certs-issue-form"
        >
          <div class="field">
            <label for="certs-issue-machine">Machine</label>
            <input
              id="certs-issue-machine"
              class="input mono"
              autocomplete="off"
              spellcheck={false}
              value={machine()}
              aria-invalid={at("machine", "/machine") ? "true" : undefined}
              aria-describedby="certs-issue-machine-msg"
              onInput={(e) => (setMachine(e.currentTarget.value), setLocal(undefined))}
            />
            <span id="certs-issue-machine-msg" class={at("machine", "/machine") ? "field-error" : "hint"}>
              {at("machine", "/machine") ?? "The machine the certificate is for."}
            </span>
          </div>
          <div class="field">
            <label for="certs-issue-names">Names (optional)</label>
            <input
              id="certs-issue-names"
              class="input mono"
              autocomplete="off"
              spellcheck={false}
              placeholder="the machine's own name"
              value={names()}
              aria-invalid={at("names", "/names") ? "true" : undefined}
              aria-describedby="certs-issue-names-msg"
              onInput={(e) => (setNames(e.currentTarget.value), setLocal(undefined))}
            />
            <span id="certs-issue-names-msg" class={at("names", "/names") ? "field-error" : "hint"}>
              {at("names", "/names") ??
                "The machine's own name and what is under it, or names its grant adds. With a request they must be the request's."}
            </span>
          </div>
          <div class="field">
            <label for="certs-issue-csr">Certificate request (PEM, optional)</label>
            <textarea
              id="certs-issue-csr"
              class="input mono"
              rows={5}
              spellcheck={false}
              autocomplete="off"
              placeholder="-----BEGIN CERTIFICATE REQUEST-----"
              value={csr()}
              aria-invalid={at("csr", "/csr") ? "true" : undefined}
              aria-describedby="certs-issue-csr-msg"
              onInput={(e) => (setCsr(e.currentTarget.value), setLocal(undefined))}
            />
            <span id="certs-issue-csr-msg" class={at("csr", "/csr") ? "field-error" : "hint"}>
              {at("csr", "/csr") ??
                "You hold its key and nothing of it is kept. Without a request the plugin makes a P-256 key, and shows it once."}
            </span>
          </div>
          <div class="field">
            <label for="certs-issue-days">Days (optional)</label>
            <input
              id="certs-issue-days"
              class="input"
              inputmode="numeric"
              autocomplete="off"
              placeholder="the policy's"
              value={days()}
              aria-invalid={at("days", "/lifetime_days") ? "true" : undefined}
              aria-describedby="certs-issue-days-msg"
              onInput={(e) => (setDays(e.currentTarget.value), setLocal(undefined))}
            />
            <span id="certs-issue-days-msg" class={at("days", "/lifetime_days") ? "field-error" : "hint"}>
              {at("days", "/lifetime_days") ?? "Fewer days than the policy gives, never more."}
            </span>
          </div>
          <label class="check">
            <input type="checkbox" checked={client()} onChange={(e) => setClient(e.currentTarget.checked)} /> Also for
            client authentication
          </label>
          <Show when={elsewhere()}>{(e) => <ErrorNotice error={e()} />}</Show>
          <DialogFoot onCancel={p.onCancel} submit="Issue" busyWord="Issuing..." busy={busy()} />
        </form>
      }
    >
      {(r) => <IssuedResult machine={machine().trim()} r={r()} onDone={finish} />}
    </Show>
  );
}

/** What a person's issue made: the certificate, the issuer, the root and, if the plugin made the key, the key (once). */
function IssuedResult(p: { machine: string; r: CertIssueResult; onDone: () => void }) {
  const r = () => p.r;
  const save = (what: "cert" | "chain" | "root" | "key", text: string) =>
    saveBlob(issuedFileName(p.machine, what), text, "application/x-pem-file");
  return (
    <div class="stack" data-testid="certs-issued-result">
      <p>
        A certificate for <span class="mono">{r().names.map(plain).join(", ")}</span>, serial{" "}
        <span class="mono">{r().serial}</span>, until <Time iso={r().not_after} />.
      </p>
      <Show when={r().private_key}>
        <div class="notice warn" role="alert" data-testid="certs-issued-key-warning">
          The key is shown once. The plugin keeps no copy and this page drops it when you close this dialog: save it
          now.
        </div>
        <div class="row-inline">
          <button
            type="button"
            class="btn small"
            data-testid="certs-issued-key-save"
            onClick={() => save("key", r().private_key ?? "")}
          >
            Download the key (PEM)
          </button>
          <CopyButton small text={() => r().private_key ?? ""} label="Copy the key" named />
        </div>
      </Show>
      <div class="row-inline">
        <button type="button" class="btn small" onClick={() => save("cert", r().certificate)}>
          Download the certificate (PEM)
        </button>
        <button type="button" class="btn small" onClick={() => save("chain", r().chain)}>
          Download the issuer (PEM)
        </button>
        <Show when={r().root}>
          <button type="button" class="btn small" onClick={() => save("root", r().root ?? "")}>
            Download the root (PEM)
          </button>
        </Show>
      </div>
      <div class="dialog-foot">
        <button type="button" class="btn primary" onClick={p.onDone} data-testid="certs-issued-done">
          Done
        </button>
      </div>
    </div>
  );
}

/**
 * One machine's certificates, for its Settings tab: whether it may hold some, what its Vagrantfile asks for, and the certificates it holds. It
 * changes nothing: the environment's Certificates section does.
 */
export function MachineCertificates(p: { env: string; machine: string }) {
  const now = useNow();
  const q = useCerts(() => p.env);
  const running = () => q.data?.plugin.state === "running";
  const internal = useCertsInternal(
    () => p.env,
    () => p.machine,
    running,
  );
  // Whether the machine trusts the environment's root, and which of its programs do, as its agent said (the Network tab shows the same for every machine).
  const egress = useEnvEgress(() => p.env);
  const inspection = () => egress.data?.machines.find((m) => m.machine === p.machine)?.environment_trust;
  const grant = () => q.data?.grants?.find((g) => g.machine === p.machine);
  const proposal = () => q.data?.proposals?.find((x) => x.machine === p.machine);
  const section = () => `/environments/${encodeURIComponent(p.env)}/network#certs`;
  return (
    <section class="card card-body stack" aria-labelledby={`mc-${p.machine}`} data-testid="machine-certs">
      <h3 id={`mc-${p.machine}`} class="section-title">
        Certificates
      </h3>
      <Show when={q.data} fallback={<Loading what="the certificates" />}>
        {(d) => (
          <Show
            when={d().plugin.enabled}
            fallback={
              <p class="hint" data-testid="machine-certs-off">
                The certs plugin is off in this environment, so no machine gets certificates for its own name.
              </p>
            }
          >
            <Show
              when={grant()}
              fallback={
                <p data-testid="machine-certs-grant">
                  This machine may not hold certificates yet.{" "}
                  <A href={section()}>The environment's Certificates section</A> grants it.
                </p>
              }
            >
              {(g) => (
                <p data-testid="machine-certs-grant">
                  May hold certificates for <span class="mono">{grantWords(g())}</span>.
                </p>
              )}
            </Show>
            <Show when={proposal()}>
              {(x) => (
                <p class="hint" data-testid="machine-certs-proposal">
                  Its Vagrantfile asks for {proposalWords(x())} (
                  {x().state === "declined" ? "declined" : "waiting for a person"}
                  ).
                </p>
              )}
            </Show>
            <Show when={internal.data}>
              {(l) => (
                <Show
                  when={l().certificates.length > 0}
                  fallback={
                    <p class="hint" data-testid="machine-certs-none">
                      It holds no certificate now. In the machine, <span class="mono">wei-agent cert get NAME</span>{" "}
                      makes one.
                    </p>
                  }
                >
                  <ul class="plain-list" data-testid="machine-certs-list">
                    <For each={l().certificates}>
                      {(c) => {
                        const st = () => internalState(c, now());
                        return (
                          <li class="row">
                            <span class="mono">{c.names.map(plain).join(", ")}</span>
                            <Badge tone={st().tone}>{st().text}</Badge>
                            <span class="muted">
                              until <Time iso={c.not_after} />
                            </span>
                          </li>
                        );
                      }}
                    </For>
                  </ul>
                </Show>
              )}
            </Show>
            <Show when={environmentTrustWords(inspection())}>
              {(w) => (
                <div class="stack" data-testid="machine-trust" data-state={inspection()?.state}>
                  <p>
                    <Badge tone={w().tone}>{w().text}</Badge>
                    <Show when={inspection()?.reason}> {plain(inspection()!.reason)}</Show>
                    <Show when={inspection()?.fingerprint}>
                      {" "}
                      <span class="mono" title={groupFingerprint(inspection()!.fingerprint)}>
                        {groupFingerprint(inspection()!.fingerprint).split(":").slice(0, 6).join(":")}...
                      </span>
                    </Show>
                  </p>
                  <TrustCoverage coverage={inspection()?.coverage} testid="machine-trust" />
                </div>
              )}
            </Show>
          </Show>
        )}
      </Show>
    </section>
  );
}
