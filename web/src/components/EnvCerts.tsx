import { createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useQueryClient } from "@tanstack/solid-query";
import {
  addCertAnchor,
  addCertPin,
  getClientCert,
  importClientCert,
  removeCertTrust,
  removeClientCert,
  rotateCertCA,
  useCerts,
  useCertsIssued,
} from "../api/certs";
import { ApiError } from "../api/client";
import { useEgressShown } from "./EnvEgress";
import { keys } from "../api/keys";
import type { CertAnchor, CertAuthority, CertPin, CertRoot, CertsOverview, ClientCert } from "../api/types";
import { certCaFileName, groupFingerprint, middleTruncate, plain, shortFingerprint } from "../lib/egress";
import {
  checkClientCertPem,
  checkClientKeyPem,
  CLIENT_CERT_NAME,
  clientCertRulesWords,
  endingSoon,
  checkPem,
  type IssuedFilter,
  ISSUED_FILTERS,
  issuedBy,
  issuedKindWords,
  managerWords,
  parseHosts,
  parseSpki,
} from "../lib/certs";
import { saveBlob } from "../lib/download";
import { toast } from "../lib/toasts";
import { count } from "../lib/words";
import { CopyButton } from "./CopyButton";
import { UpstreamCard } from "./CertRequests";
import { MachineCertsSection } from "./EnvCertsInternal";
import { ConfirmDialog, DialogFoot, ErrorNotice, ModalButton } from "./Modal";
import { Badge, EmptyLine, Loading, Notice, Time } from "./ui";

/** The reason a field has in an error of the daemon: the first field whose pointer starts with one of `pointers`. */
function fieldAt(e: unknown, ...pointers: string[]): string | undefined {
  if (!(e instanceof ApiError)) return undefined;
  return e.fields.find((f) => pointers.some((p) => f.pointer === p || f.pointer.startsWith(`${p}/`)))?.reason;
}
/** Whether every field of the error is one that a box of the form shows (so that the form does not say it twice). */
const onlyFields = (e: unknown, ...pointers: string[]) =>
  e instanceof ApiError && e.fields.length > 0 && e.fields.every((f) => pointers.some((p) => f.pointer.startsWith(p)));

/**
 * The environment's certificate manager (the `certs` plugin): how it stands, the authority it keeps, what the host trusts upstream
 * (authorities and pins that a person added), the requests to trust a server's authority that wait, and what was issued. Nothing here
 * holds a key: the authority's key stays in the plugin's volume. Shown beside the Network section while the egress feature is on.
 */
export function EnvCerts(p: { env: string }) {
  const q = useCerts(() => p.env);
  const { shown } = useEgressShown(() => p.env);
  return (
    <Show when={shown()}>
      <section id="certs" aria-labelledby="env-certs" data-testid="env-certs">
        <div class="section-head">
          <h2 id="env-certs" class="group-title">
            Certificates
          </h2>
        </div>
        <Show when={!q.isPending} fallback={<Loading what="the certificates" />}>
          <Show when={q.data} fallback={<ErrorNotice error={q.error} />}>
            {(d) => <CertsBody env={p.env} d={d()} />}
          </Show>
        </Show>
      </section>
    </Show>
  );
}

function CertsBody(p: { env: string; d: CertsOverview }) {
  const on = () => p.d.plugin.enabled;
  return (
    <>
      <ManagerCard env={p.env} d={p.d} />
      <Show when={p.d.authority.present}>
        <AuthorityCards env={p.env} a={p.d.authority} />
      </Show>
      <Show when={on()}>
        <RequestsSection env={p.env} d={p.d} />
      </Show>
      <ClientCertsSection env={p.env} list={p.d.client_certs ?? []} />
      {/* What the plugin keeps is read from its volume: only while it runs. */}
      <Show when={p.d.plugin.state === "running"}>
        <MachineCertsSection env={p.env} d={p.d} />
        <TrustSection env={p.env} d={p.d} />
        <IssuedSection env={p.env} />
      </Show>
    </>
  );
}

function ManagerCard(p: { env: string; d: CertsOverview }) {
  const w = () => managerWords(p.d.plugin.state);
  const plugins = () => `/environments/${encodeURIComponent(p.env)}/plugins`;
  return (
    <div class="card card-body stack" data-testid="certs-manager">
      <div class="row">
        <h3 class="section-title">Certificate manager</h3>
        <Badge tone={w().tone} data-testid="certs-state">
          {w().text}
        </Badge>
      </div>
      <p class="hint measure">
        The certificate manager is a plugin of this environment. It keeps two authorities: the environment CA, which
        signs the environment's own names (the machines trust it while the plugin is on), and the inspection CA, which
        signs what HTTPS inspection shows. It also keeps the list of servers' authorities that the host trusts on behalf
        of the machines.
      </p>
      <Show
        when={p.d.plugin.enabled}
        fallback={
          <>
            <p data-testid="certs-off">
              The certificate manager is off in this environment. A rule that looks inside HTTPS is refused until it is
              on, and no authority is kept.
            </p>
            <div class="row">
              <A class="btn small primary" href={plugins()} data-testid="certs-enable">
                Turn on the certs plugin
              </A>
            </div>
          </>
        }
      >
        <Show when={p.d.plugin.reason}>
          <Notice
            tone={p.d.plugin.state === "error" ? "bad" : "warn"}
            role="status"
            label="Certificate manager state"
            testid="certs-reason"
          >
            {plain(p.d.plugin.reason)}
          </Notice>
        </Show>
        <p class="hint" data-testid="certs-inspecting">
          {p.d.inspecting
            ? "A rule of this environment looks inside HTTPS."
            : "No rule of this environment looks inside HTTPS now."}{" "}
          <A href={plugins()}>The plugin's page</A> turns it off.
        </p>
      </Show>
    </div>
  );
}

const ROOT_WORDS = {
  environment: {
    title: "Environment CA",
    gets: "Every machine with the guest agent trusts it while the certs plugin is on.",
    note: "It signs the environment's own names: Gossip's certificate and the machines' certificates, for names under the zone and addresses of the peers range, and nothing else.",
    rotate:
      "A new key and certificate replace the old ones. Every certificate of the machines that the old CA signed is revoked: the agents make them again with new keys and run the reload commands, and a certificate you issued yourself is made again with Issue. A program that was given the old certificate by hand must be given the new one.",
  },
  inspection: {
    title: "Inspection CA",
    gets: "Machines trust it only while a rule of the environment looks inside HTTPS.",
    note: "It signs the certificates that HTTPS inspection shows to the machines, for names outside the zone, and none under it. It cannot be used to impersonate the environment's own names.",
    rotate:
      "A new key and certificate replace the old ones, and the agents put the new one in the machines that trust it and take the old one out. A program that was given the old certificate by hand (one that has its own list of trusted authorities) must be given the new one. Connections that are open go on until they end.",
  },
} as const;

/** The environment's two authorities, each with its constraints, its issuer, the root to download and the way to make it again. */
function AuthorityCards(p: { env: string; a: CertAuthority }) {
  return (
    <>
      <Show when={p.a.environment}>{(r) => <RootCard env={p.env} zone={p.a.zone} r={r()} />}</Show>
      <Show when={p.a.inspection}>{(r) => <RootCard env={p.env} zone={p.a.zone} r={r()} />}</Show>
    </>
  );
}

function RootCard(p: { env: string; zone?: string; r: CertRoot }) {
  const qc = useQueryClient();
  const [rotating, setRotating] = createSignal(false);
  const kind = () => p.r.purpose;
  const w = () => ROOT_WORDS[kind()];
  const id = (x: string) => `certs-${kind()}-${x}`;
  const names = (c: string[] | undefined) => (c ?? []).join(", ");
  return (
    <div class="card card-body stack" data-testid={`certs-authority-${kind()}`}>
      <h3 class="section-title">{w().title}</h3>
      <p class="hint measure" data-testid={id("gets")}>
        {w().gets}
      </p>
      <dl class="kv" aria-label={w().title}>
        <dt>Root</dt>
        <dd class="mono" data-testid={id("subject")}>
          {plain(p.r.subject)}
        </dd>
        <dt>Fingerprint (SHA-256)</dt>
        <dd class="mono net-fp" data-testid={id("fingerprint")}>
          {groupFingerprint(p.r.fingerprint)}
        </dd>
        <dt>Valid</dt>
        <dd data-testid={id("validity")}>
          from <Time iso={p.r.not_before} /> until <Time iso={p.r.not_after} />
        </dd>
        <Show when={p.zone}>
          <dt>Zone</dt>
          <dd class="mono" data-testid="certs-zone">
            {plain(p.zone)}
          </dd>
        </Show>
        <Show when={p.r.constraints.permitted_dns.length + p.r.constraints.permitted_ip.length > 0}>
          <dt>Signs only</dt>
          <dd class="mono" data-testid={id("permitted")}>
            {plain(
              [names(p.r.constraints.permitted_dns), names(p.r.constraints.permitted_ip)].filter(Boolean).join(", "),
            )}
          </dd>
        </Show>
        <Show when={p.r.constraints.excluded_dns.length + p.r.constraints.excluded_ip.length > 0}>
          <dt>Signs none of</dt>
          <dd class="mono" data-testid={id("excluded")}>
            {plain(
              [names(p.r.constraints.excluded_dns), names(p.r.constraints.excluded_ip)].filter(Boolean).join(", "),
            )}
          </dd>
        </Show>
        <Show when={p.r.issuer}>
          {(i) => (
            <>
              <dt>Issuer under the root</dt>
              <dd class="mono" data-testid={id("issuer-subject")}>
                {plain(i().subject)}
              </dd>
              <dt>Issuer fingerprint</dt>
              <dd class="mono net-fp">{shortFingerprint(i().fingerprint)}...</dd>
              <dt>Issuer valid</dt>
              <dd data-testid={id("issuer-validity")}>
                until <Time iso={i().not_after} />
              </dd>
            </>
          )}
        </Show>
      </dl>
      <div class="row-inline">
        <button
          type="button"
          class="btn small"
          disabled={!p.r.certificate}
          onClick={() => saveBlob(certCaFileName(p.env, kind()), p.r.certificate, "application/x-pem-file")}
        >
          Download {kind()} CA (PEM)
        </button>
        <CopyButton small text={() => p.r.certificate} label={`Copy ${kind()} CA certificate`} named />
        <button type="button" class="btn small danger" data-testid={id("rotate")} onClick={() => setRotating(true)}>
          Make a new {kind()} CA
        </button>
      </div>
      <p class="hint measure">
        {w().note} The root is public. Its key and its issuer's stay in the plugin's volume, which no machine has.
      </p>
      <ConfirmDialog
        open={rotating()}
        onClose={() => setRotating(false)}
        title={`Make a new ${kind()} CA for ${p.env}?`}
        confirmLabel="Make a new one"
        busyWord="Making..."
        danger
        onConfirm={async () => {
          await rotateCertCA(p.env, kind());
          void qc.invalidateQueries({ queryKey: keys.certs(p.env) });
          void qc.invalidateQueries({ queryKey: keys.egressEnv(p.env) });
          toast({ kind: "success", text: `A new ${kind()} CA was made for ${p.env}` });
        }}
      >
        {w().rotate}
      </ConfirmDialog>
    </div>
  );
}

function RequestsSection(p: { env: string; d: CertsOverview }) {
  return (
    <>
      <h3 class="section-title">Requests to trust a server</h3>
      <Show
        when={p.d.requests.length > 0}
        fallback={<EmptyLine card>No server has shown a certificate that waits for an answer.</EmptyLine>}
      >
        <ul class="plain-list mid" data-testid="certs-requests">
          <For each={p.d.requests}>
            {(r) => (
              <li>
                <UpstreamCard req={r} env={p.env} />
              </li>
            )}
          </For>
        </ul>
      </Show>
    </>
  );
}

function TrustSection(p: { env: string; d: CertsOverview }) {
  const qc = useQueryClient();
  const [removing, setRemoving] = createSignal<{ id: string; what: string }>();
  const refresh = () => void qc.invalidateQueries({ queryKey: keys.certs(p.env) });
  return (
    <>
      <div class="section-head">
        <h3 class="section-title">Trusted for servers</h3>
        <div class="row-inline">
          <ModalButton
            label="Add an authority..."
            title="Trust an authority"
            testid="certs-anchor-open"
            description={
              <p class="hint">
                The host accepts a server's certificate when it chains to this authority and the server's name is one of
                the names you give. Nothing else is trusted through it.
              </p>
            }
          >
            {(done) => <AnchorForm env={p.env} onDone={() => (refresh(), done())} onCancel={done} />}
          </ModalButton>
          <ModalButton
            label="Add a pin..."
            title="Pin a server's key"
            testid="certs-pin-open"
            description={
              <p class="hint">
                The host accepts the server of this name when its key has this hash, whoever issued the certificate.
              </p>
            }
          >
            {(done) => <PinForm env={p.env} onDone={() => (refresh(), done())} onCancel={done} />}
          </ModalButton>
        </div>
      </div>
      <div class="card table-wrap" data-testid="certs-anchors">
        <Show
          when={p.d.trust.anchors.length > 0}
          fallback={<EmptyLine card>No authority is trusted for a server yet.</EmptyLine>}
        >
          <table class="t">
            <caption class="sr-only">Authorities trusted for servers of {p.env}</caption>
            <thead>
              <tr>
                <th scope="col">Authority</th>
                <th scope="col">Trusted for</th>
                <th scope="col" class="hide-sm">
                  Fingerprint
                </th>
                <th scope="col">Expires</th>
                <th scope="col" class="hide-sm">
                  Added
                </th>
                <th scope="col" class="act-end">
                  <span class="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              <For each={p.d.trust.anchors}>
                {(a) => <AnchorRow a={a} onRemove={() => setRemoving({ id: a.id, what: plain(a.subject) })} />}
              </For>
            </tbody>
          </table>
        </Show>
      </div>
      <div class="card table-wrap" data-testid="certs-pins">
        <Show when={p.d.trust.pins.length > 0} fallback={<EmptyLine card>No server key is pinned yet.</EmptyLine>}>
          <table class="t">
            <caption class="sr-only">Pinned server keys of {p.env}</caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Key hash (SHA-256)</th>
                <th scope="col" class="hide-sm">
                  Note
                </th>
                <th scope="col" class="hide-sm">
                  Added
                </th>
                <th scope="col" class="act-end">
                  <span class="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              <For each={p.d.trust.pins}>
                {(x) => (
                  <PinRow
                    x={x}
                    onRemove={() =>
                      setRemoving({
                        id: x.id,
                        what: `the pin for ${plain(x.host)}`,
                      })
                    }
                  />
                )}
              </For>
            </tbody>
          </table>
        </Show>
      </div>
      <ConfirmDialog
        open={removing() !== undefined}
        onClose={() => setRemoving(undefined)}
        title="Stop trusting this?"
        confirmLabel="Remove"
        busyWord="Removing..."
        danger
        onConfirm={async () => {
          const r = removing()!;
          await removeCertTrust(p.env, r.id);
          refresh();
          void qc.invalidateQueries({ queryKey: keys.certsIssued(p.env, "") });
          toast({ kind: "success", text: `Removed: ${r.what}` });
        }}
      >
        The host stops accepting {removing()?.what}. A connection that depends on it fails the next time a machine opens
        one; connections that are open go on until they end.
      </ConfirmDialog>
    </>
  );
}

function AnchorRow(p: { a: CertAnchor; onRemove: () => void }) {
  const a = () => p.a;
  return (
    <tr data-testid="certs-anchor">
      <td class="mono" title={plain(a().subject)}>
        {middleTruncate(plain(a().subject), 40)}
        <Show when={a().note}>
          <div class="hint">{plain(a().note)}</div>
        </Show>
      </td>
      <td class="mono">{a().hosts.map(plain).join(", ")}</td>
      <td class="hide-sm mono" title={groupFingerprint(a().fingerprint)}>
        {shortFingerprint(a().fingerprint)}...
      </td>
      <td>
        <Time iso={a().not_after} />
      </td>
      <td class="hide-sm">
        <Time iso={a().added_at} />
        <span class="muted"> by {plain(a().by)}</span>
      </td>
      <td class="act-end">
        <button type="button" class="btn small danger" onClick={p.onRemove}>
          Remove
          <span class="sr-only"> trust for {plain(a().subject)}</span>
        </button>
      </td>
    </tr>
  );
}

function PinRow(p: { x: CertPin; onRemove: () => void }) {
  const x = () => p.x;
  return (
    <tr data-testid="certs-pin">
      <td class="mono">{plain(x().host)}</td>
      <td class="mono net-fp" title={x().spki_sha256}>
        {middleTruncate(x().spki_sha256, 24)}
      </td>
      <td class="hide-sm">{plain(x().note)}</td>
      <td class="hide-sm">
        <Time iso={x().added_at} />
        <span class="muted"> by {plain(x().by)}</span>
      </td>
      <td class="act-end">
        <button type="button" class="btn small danger" onClick={p.onRemove}>
          Remove
          <span class="sr-only"> the pin for {plain(x().host)}</span>
        </button>
      </td>
    </tr>
  );
}

/** Add an authority: its certificate (PEM, never a key), the names it is trusted for, and a note. */
function AnchorForm(p: { env: string; onDone: () => void; onCancel: () => void }) {
  const [pem, setPem] = createSignal("");
  const [hosts, setHosts] = createSignal("");
  const [note, setNote] = createSignal("");
  const [local, setLocal] = createSignal<{
    field: "certificate" | "hosts";
    reason: string;
  }>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const atPem = () => (local()?.field === "certificate" ? local()!.reason : fieldAt(error(), "/certificate"));
  const atHosts = () => (local()?.field === "hosts" ? local()!.reason : fieldAt(error(), "/hosts"));
  const atNote = () => fieldAt(error(), "/note");
  const elsewhere = () => (onlyFields(error(), "/certificate", "/hosts", "/note") ? undefined : error());
  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    const bad = checkPem(pem());
    if (bad) return setLocal({ field: "certificate", reason: bad });
    const h = parseHosts(hosts());
    if (!h.ok) return setLocal({ field: "hosts", reason: h.error });
    setLocal(undefined);
    setBusy(true);
    try {
      await addCertAnchor(p.env, {
        certificate: pem().trim(),
        hosts: h.hosts,
        ...(note().trim() ? { note: note().trim() } : {}),
      });
      toast({ kind: "success", text: `Trusted for ${h.hosts.join(", ")}` });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form class="stack" onSubmit={submit} noValidate aria-label="Trust an authority" data-testid="certs-anchor-form">
      <div class="field">
        <label for="certs-anchor-pem">Certificate (PEM)</label>
        <textarea
          id="certs-anchor-pem"
          class="input mono"
          rows={8}
          spellcheck={false}
          autocomplete="off"
          placeholder="-----BEGIN CERTIFICATE-----"
          value={pem()}
          aria-invalid={atPem() ? "true" : undefined}
          aria-describedby="certs-anchor-pem-msg"
          onInput={(e) => (setPem(e.currentTarget.value), setLocal(undefined))}
        />
        <span id="certs-anchor-pem-msg" class={atPem() ? "field-error" : "hint"}>
          {atPem() ?? "The public certificate of the authority, one only. Never paste a private key."}
        </span>
      </div>
      <div class="field">
        <label for="certs-anchor-hosts">Names it is trusted for</label>
        <input
          id="certs-anchor-hosts"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          placeholder="registry.corp.example, *.internal.example"
          value={hosts()}
          aria-invalid={atHosts() ? "true" : undefined}
          aria-describedby="certs-anchor-hosts-msg"
          onInput={(e) => (setHosts(e.currentTarget.value), setLocal(undefined))}
        />
        <span id="certs-anchor-hosts-msg" class={atHosts() ? "field-error" : "hint"}>
          {atHosts() ??
            "A name, or *.name for one label under it. Separate names with commas. Never *, an address or a range."}
        </span>
      </div>
      <div class="field">
        <label for="certs-anchor-note">Note (optional)</label>
        <input
          id="certs-anchor-note"
          class="input"
          autocomplete="off"
          maxlength={200}
          value={note()}
          aria-invalid={atNote() ? "true" : undefined}
          onInput={(e) => setNote(e.currentTarget.value)}
        />
        <Show when={atNote()}>
          <span class="field-error">{atNote()}</span>
        </Show>
      </div>
      <Show when={elsewhere()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot onCancel={p.onCancel} submit="Trust it" busyWord="Trusting..." busy={busy()} />
    </form>
  );
}

/** Add a pin: a name and the SHA-256 of the server key's SubjectPublicKeyInfo. */
function PinForm(p: { env: string; onDone: () => void; onCancel: () => void }) {
  const [host, setHost] = createSignal("");
  const [hash, setHash] = createSignal("");
  const [note, setNote] = createSignal("");
  const [local, setLocal] = createSignal<{
    field: "host" | "hash";
    reason: string;
  }>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const atHost = () => (local()?.field === "host" ? local()!.reason : fieldAt(error(), "/host"));
  const atHash = () => (local()?.field === "hash" ? local()!.reason : fieldAt(error(), "/spki_sha256"));
  const atNote = () => fieldAt(error(), "/note");
  const elsewhere = () => (onlyFields(error(), "/host", "/spki_sha256", "/note") ? undefined : error());
  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    const h = parseHosts(host());
    if (!h.ok || h.hosts.length !== 1)
      return setLocal({
        field: "host",
        reason: h.ok ? "Give one name." : h.error,
      });
    const s = parseSpki(hash());
    if (!s.ok) return setLocal({ field: "hash", reason: s.error });
    setLocal(undefined);
    setBusy(true);
    try {
      await addCertPin(p.env, {
        host: h.hosts[0]!,
        spki_sha256: s.hex,
        ...(note().trim() ? { note: note().trim() } : {}),
      });
      toast({ kind: "success", text: `Pinned: ${h.hosts[0]}` });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form class="stack" onSubmit={submit} noValidate aria-label="Pin a server's key" data-testid="certs-pin-form">
      <div class="field">
        <label for="certs-pin-host">Name</label>
        <input
          id="certs-pin-host"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          placeholder="api.example.com"
          value={host()}
          aria-invalid={atHost() ? "true" : undefined}
          aria-describedby="certs-pin-host-msg"
          onInput={(e) => (setHost(e.currentTarget.value), setLocal(undefined))}
        />
        <span id="certs-pin-host-msg" class={atHost() ? "field-error" : "hint"}>
          {atHost() ?? "A name, or *.name for one label under it."}
        </span>
      </div>
      <div class="field">
        <label for="certs-pin-hash">Key hash (SHA-256 of the public key)</label>
        <input
          id="certs-pin-hash"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          placeholder="64 hexadecimal digits"
          value={hash()}
          aria-invalid={atHash() ? "true" : undefined}
          aria-describedby="certs-pin-hash-msg"
          onInput={(e) => (setHash(e.currentTarget.value), setLocal(undefined))}
        />
        <span id="certs-pin-hash-msg" class={atHash() ? "field-error" : "hint"}>
          {atHash() ?? "The hash of the key's SubjectPublicKeyInfo, as 64 hexadecimal digits."}
        </span>
      </div>
      <div class="field">
        <label for="certs-pin-note">Note (optional)</label>
        <input
          id="certs-pin-note"
          class="input"
          autocomplete="off"
          maxlength={200}
          value={note()}
          aria-invalid={atNote() ? "true" : undefined}
          onInput={(e) => setNote(e.currentTarget.value)}
        />
        <Show when={atNote()}>
          <span class="field-error">{atNote()}</span>
        </Show>
      </div>
      <Show when={elsewhere()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot onCancel={p.onCancel} submit="Pin it" busyWord="Pinning..." busy={busy()} />
    </form>
  );
}

/** What was issued, newest first. It holds no key, no certificate and no request: the names, the times and who. */
function IssuedSection(p: { env: string }) {
  const [filter, setFilter] = createSignal<IssuedFilter>("");
  const q = useCertsIssued(
    () => p.env,
    () => filter(),
  );
  const rows = () => q.data?.entries ?? [];
  return (
    <>
      <h3 class="section-title">Issued</h3>
      <div class="card table-wrap" data-testid="certs-issued">
        <div class="card-foot ruled on-top">
          <div class="seg" role="group" aria-label="Filter what was issued">
            <For each={ISSUED_FILTERS}>
              {(f) => (
                <button type="button" aria-pressed={filter() === f.id} onClick={() => setFilter(f.id)}>
                  {f.label}
                </button>
              )}
            </For>
          </div>
          <button type="button" class="btn small ghost" onClick={() => void q.refetch()}>
            Refresh
          </button>
        </div>
        <Show when={q.isError}>
          <ErrorNotice error={q.error} />
        </Show>
        <Show
          when={rows().length > 0}
          fallback={<EmptyLine card>{q.isPending ? "Loading..." : "Nothing was issued yet."}</EmptyLine>}
        >
          <table class="t">
            <caption class="sr-only">Certificates issued in {p.env}, newest first</caption>
            <thead>
              <tr>
                <th scope="col">When</th>
                <th scope="col">Kind</th>
                <th scope="col">Name</th>
                <th scope="col" class="hide-sm">
                  Machine
                </th>
                <th scope="col" class="hide-sm">
                  Until
                </th>
                <th scope="col" class="hide-sm">
                  By
                </th>
              </tr>
            </thead>
            <tbody>
              <For each={rows()}>
                {(e) => (
                  <tr data-testid="certs-issued-row" data-kind={e.kind}>
                    <td>
                      <Time iso={e.at} />
                    </td>
                    <td>
                      <Badge tone={issuedKindWords(e.kind).tone}>{issuedKindWords(e.kind).text}</Badge>
                    </td>
                    <td class="mono" title={plain(e.name)}>
                      {middleTruncate(plain(e.name) || plain(e.detail), 50)}
                    </td>
                    <td class="hide-sm mono">{plain(e.machine)}</td>
                    <td class="hide-sm">
                      <Show when={e.not_after}>{(t) => <Time iso={t()} />}</Show>
                    </td>
                    <td class="hide-sm muted">{issuedBy(e)}</td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
          <p class="hint">{count(rows().length, "line")}, the newest 200 at most.</p>
        </Show>
      </div>
    </>
  );
}

/**
 * The client certificates the host presents to a server that asks for one (mutual TLS). A person imports the certificate and its key; the
 * daemon keeps both with the egress secrets and never returns the key, so nothing here can show it: the key is typed or read from a file into
 * one request, and cleared from the form as soon as that request has been sent. A rule that looks inside HTTPS names one (Network section).
 */
function ClientCertsSection(p: { env: string; list: ClientCert[] }) {
  const qc = useQueryClient();
  const [removing, setRemoving] = createSignal<ClientCert>();
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: keys.certs(p.env) });
    void qc.invalidateQueries({ queryKey: keys.egressEnv(p.env) });
  };
  const soon = () => endingSoon(p.list);
  async function download(c: ClientCert) {
    try {
      const one = await getClientCert(p.env, c.name);
      saveBlob(`${c.name}.pem`, one.certificate ?? "", "application/x-pem-file");
    } catch (e) {
      toast({
        kind: "error",
        text: e instanceof ApiError ? e.message : "The certificate could not be downloaded.",
      });
    }
  }
  return (
    <>
      <div class="section-head">
        <h3 class="section-title">Client certificates</h3>
        <ModalButton
          label="Import a certificate..."
          title="Import a client certificate"
          testid="certs-client-open"
          description={
            <p class="hint">
              For a server that asks the host for a certificate (mutual TLS). The daemon keeps the key and never shows
              it again; no machine of the environment ever has it.
            </p>
          }
        >
          {(done) => <ClientCertForm env={p.env} onDone={() => (refresh(), done())} onCancel={done} />}
        </ModalButton>
      </div>
      <Show when={soon().length > 0}>
        <Notice tone="warn" role="status" label="Client certificates that end soon" testid="certs-client-soon">
          <For each={soon()}>
            {(c, i) => (
              <>
                <Show when={i() > 0}> </Show>
                <span class="mono">{plain(c.name)}</span> {c.expired ? "has ended" : "ends within 14 days"} (
                <Time iso={c.not_after} />
                ).
              </>
            )}
          </For>{" "}
          A server will refuse it then: import a new one under another name, name it in the rules, then remove this one.
        </Notice>
      </Show>
      <div class="card table-wrap" data-testid="certs-clients">
        <Show
          when={p.list.length > 0}
          fallback={
            <EmptyLine card>No client certificate is imported. A server that asks for one is refused.</EmptyLine>
          }
        >
          <table class="t">
            <caption class="sr-only">Client certificates of {p.env}</caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Subject</th>
                <th scope="col" class="hide-sm">
                  Issuer
                </th>
                <th scope="col" class="hide-sm">
                  Serial
                </th>
                <th scope="col">Ends</th>
                <th scope="col" class="hide-sm">
                  Fingerprint
                </th>
                <th scope="col">Used by rules</th>
                <th scope="col" class="hide-sm">
                  Last used
                </th>
                <th scope="col" class="act-end">
                  <span class="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              <For each={p.list}>
                {(c) => (
                  <tr data-testid="certs-client" data-name={c.name}>
                    <td class="mono">
                      {plain(c.name)}
                      <div class="hint">{plain(c.key_type)}</div>
                    </td>
                    <td class="mono" title={plain(c.subject)}>
                      {middleTruncate(plain(c.subject), 36)}
                    </td>
                    <td class="hide-sm mono" title={plain(c.issuer)}>
                      {middleTruncate(plain(c.issuer), 30)}
                    </td>
                    <td class="hide-sm mono" title={plain(c.serial)}>
                      {middleTruncate(plain(c.serial), 16)}
                    </td>
                    <td>
                      <Time iso={c.not_after} />
                      <Show when={c.expired}>
                        {" "}
                        <Badge tone="bad">Ended</Badge>
                      </Show>
                      <Show when={!c.expired && c.expires_soon}>
                        {" "}
                        <Badge tone="warn">Ends soon</Badge>
                      </Show>
                    </td>
                    <td class="hide-sm mono net-fp" title={groupFingerprint(c.fingerprint)}>
                      {shortFingerprint(c.fingerprint)}...
                    </td>
                    <td data-testid="certs-client-rules">
                      <Show when={c.rules.length > 0} fallback={<span class="muted">No rule</span>}>
                        <span class="mono">{clientCertRulesWords(c.rules)}</span>
                      </Show>
                    </td>
                    <td class="hide-sm">
                      <Show when={c.last_used} fallback={<span class="muted">Not since the daemon started</span>}>
                        {(t) => <Time iso={t()} />}
                      </Show>
                    </td>
                    <td class="act-end">
                      <span class="row-inline">
                        <button type="button" class="btn small" onClick={() => void download(c)}>
                          Download
                          <span class="sr-only"> the certificate {plain(c.name)} (PEM, no key)</span>
                        </button>
                        <button type="button" class="btn small danger" onClick={() => setRemoving(c)}>
                          Remove
                          <span class="sr-only"> the client certificate {plain(c.name)}</span>
                        </button>
                      </span>
                    </td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
          <p class="hint">
            The key is kept by the daemon and never shown. The certificate is presented only to a server that asks for
            one, and only by a rule that names it.
          </p>
        </Show>
      </div>
      <ConfirmDialog
        open={removing() !== undefined}
        onClose={() => setRemoving(undefined)}
        title="Remove this client certificate?"
        confirmLabel="Remove"
        busyWord="Removing..."
        danger
        onConfirm={async () => {
          const c = removing()!;
          await removeClientCert(p.env, c.name, c.rules.length > 0);
          refresh();
          toast({
            kind: "success",
            text: `Removed the client certificate ${c.name}`,
          });
        }}
      >
        <Show
          when={(removing()?.rules.length ?? 0) > 0}
          fallback={
            <>The host deletes {plain(removing()?.name)} and its key. No rule names it, so no connection changes.</>
          }
        >
          The host deletes {plain(removing()?.name)} and its key. {clientCertRulesWords(removing()?.rules ?? [])} name
          it: the rules stay, and their connections are refused until a certificate of that name is imported again.
        </Show>
      </ConfirmDialog>
    </>
  );
}

/** Reads a file the person chose, as text (what is in it never leaves the browser except in the one request that imports it). */
async function readChosen(e: Event & { currentTarget: HTMLInputElement }, into: (text: string) => void) {
  const f = e.currentTarget.files?.[0];
  e.currentTarget.value = "";
  if (!f) return;
  if (f.size > 64 * 1024) return into("");
  into(await f.text());
}

/**
 * Import: a name, the certificate (PEM; the leaf first, then its intermediates) and the key (unencrypted PEM). Each comes from a file or
 * from the box. The key's box shows dots, not text, and the key is cleared from the form as soon as the request has been sent, saved or not.
 */
function ClientCertForm(p: { env: string; onDone: () => void; onCancel: () => void }) {
  const [name, setName] = createSignal("");
  const [pem, setPem] = createSignal("");
  const [key, setKey] = createSignal("");
  const [local, setLocal] = createSignal<{
    field: "name" | "certificate" | "private_key";
    reason: string;
  }>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const at = (f: "name" | "certificate" | "private_key") =>
    local()?.field === f ? local()!.reason : fieldAt(error(), `/${f}`);
  const elsewhere = () => (onlyFields(error(), "/name", "/certificate", "/private_key") ? undefined : error());
  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    if (!CLIENT_CERT_NAME.test(name()))
      return setLocal({
        field: "name",
        reason:
          "A name has letters, digits, - _ and . only, starts with a letter or digit, and has at most 63 characters.",
      });
    const badCert = checkClientCertPem(pem());
    if (badCert) return setLocal({ field: "certificate", reason: badCert });
    const badKey = checkClientKeyPem(key());
    if (badKey) return setLocal({ field: "private_key", reason: badKey });
    setLocal(undefined);
    setBusy(true);
    try {
      await importClientCert(p.env, {
        name: name(),
        certificate: pem().trim(),
        private_key: key().trim(),
      });
      toast({
        kind: "success",
        text: `Imported the client certificate ${name()}`,
      });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      // Whatever the answer, the key is gone from the form.
      setKey("");
      setBusy(false);
    }
  }
  return (
    <form
      class="stack"
      onSubmit={submit}
      noValidate
      aria-label="Import a client certificate"
      data-testid="certs-client-form"
    >
      <div class="field">
        <label for="certs-client-name">Name</label>
        <input
          id="certs-client-name"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          placeholder="corp-api"
          value={name()}
          aria-invalid={at("name") ? "true" : undefined}
          aria-describedby="certs-client-name-msg"
          onInput={(e) => (setName(e.currentTarget.value), setLocal(undefined))}
        />
        <span id="certs-client-name-msg" class={at("name") ? "field-error" : "hint"}>
          {at("name") ?? "A rule names the certificate by this."}
        </span>
      </div>
      <div class="field">
        <label for="certs-client-pem">Certificate (PEM)</label>
        <input
          type="file"
          class="input"
          aria-label="Certificate file"
          data-testid="certs-client-cert-file"
          accept=".pem,.crt,.cer,text/plain"
          onChange={(e) => void readChosen(e, (t) => (setPem(t), setLocal(undefined)))}
        />
        <textarea
          id="certs-client-pem"
          class="input mono"
          rows={6}
          spellcheck={false}
          autocomplete="off"
          placeholder="-----BEGIN CERTIFICATE-----"
          value={pem()}
          aria-invalid={at("certificate") ? "true" : undefined}
          aria-describedby="certs-client-pem-msg"
          onInput={(e) => (setPem(e.currentTarget.value), setLocal(undefined))}
        />
        <span id="certs-client-pem-msg" class={at("certificate") ? "field-error" : "hint"}>
          {at("certificate") ??
            "The certificate first, then its intermediates if the server needs them (at most 8). A PKCS#12 file (.p12, .pfx) must be converted: openssl pkcs12 -in file.p12 -clcerts -nokeys -out cert.pem"}
        </span>
      </div>
      <div class="field">
        <label for="certs-client-key">Private key (PEM, not encrypted)</label>
        <input
          type="file"
          class="input"
          aria-label="Key file"
          data-testid="certs-client-key-file"
          accept=".pem,.key,text/plain"
          onChange={(e) => void readChosen(e, (t) => (setKey(t), setLocal(undefined)))}
        />
        <textarea
          id="certs-client-key"
          class="input mono secret-area"
          rows={4}
          spellcheck={false}
          autocomplete="off"
          autocapitalize="off"
          data-lpignore="true"
          data-1p-ignore="true"
          data-secret-area=""
          placeholder="-----BEGIN PRIVATE KEY-----"
          value={key()}
          aria-invalid={at("private_key") ? "true" : undefined}
          aria-describedby="certs-client-key-msg"
          onInput={(e) => (setKey(e.currentTarget.value), setLocal(undefined))}
        />
        <span id="certs-client-key-msg" class={at("private_key") ? "field-error" : "hint"}>
          {at("private_key") ??
            "ECDSA, RSA of 2048 bits or more, or Ed25519. A key with a passphrase: openssl pkey -in key.pem -out key-plain.pem. The daemon keeps it and never shows it again."}
        </span>
      </div>
      <Show when={elsewhere()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <Show when={error() && key() === ""}>
        <span class="hint" role="status">
          The key is cleared from this form once the request is sent: choose or paste it again to retry.
        </span>
      </Show>
      <DialogFoot onCancel={p.onCancel} submit="Import" busyWord="Importing..." busy={busy()} />
    </form>
  );
}
