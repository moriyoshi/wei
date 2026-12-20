import { createSignal, For, Show, createUniqueId } from "solid-js";
import { addTrustKey, removeTrustKey, useRefreshTrust, useTrustList, usePluginPolicy } from "../api/plugins";
import { fieldError } from "../api/client";
import type { PluginTrustKey } from "../api/types";
import { plain } from "../lib/egress";
import { TRUST_NAME_MAX } from "../lib/plugins";
import { toast } from "../lib/toasts";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { Time } from "./ui";

const notify = (text: string) => toast({ kind: "success", text });

/** What the person pastes: one line of an OpenSSH public key (the .pub file of ssh-keygen). */
const KEY_LINE = /^ssh-[a-z0-9-]+ [A-Za-z0-9+/=]+(?: .*)?$/;

/** The dialog that puts a publisher's key on the trust list. The key's own comment is shown after it is added, as text. */
function AddKeyDialog(p: { open: boolean; onClose: () => void }) {
  const uid = createUniqueId();
  const refresh = useRefreshTrust();
  const [name, setName] = createSignal("");
  const [key, setKey] = createSignal("");
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const nameProblem = () => {
    const t = name().trim();
    if (t === "") return undefined;
    return t.length > TRUST_NAME_MAX ? `A name is up to ${TRUST_NAME_MAX} characters.` : undefined;
  };
  const keyProblem = () => {
    const t = key().trim();
    if (t === "") return undefined;
    if (t.includes("\n")) return "Paste one key: one line.";
    return KEY_LINE.test(t) ? undefined : "This is not an OpenSSH public key line (it starts with ssh-ed25519).";
  };
  const ready = () => name().trim() !== "" && key().trim() !== "" && !nameProblem() && !keyProblem() && !busy();
  const reset = () => {
    setName("");
    setKey("");
    setError(undefined);
  };
  async function send(e: Event) {
    e.preventDefault();
    if (!ready()) return;
    setBusy(true);
    setError(undefined);
    try {
      const k = await addTrustKey({ name: name().trim(), key: key().trim() });
      notify(`${plain(k.name)} is trusted: ${plain(k.fingerprint)}`);
      void refresh();
      reset();
      p.onClose();
    } catch (x) {
      setError(x);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      open={p.open}
      onClose={() => {
        reset();
        p.onClose();
      }}
      title="Trust a publisher's key"
      description={
        <p>
          A package signed with this key is shown under the name you give. The key shows that whoever holds it made the
          package, and you are saying you trust them.
        </p>
      }
    >
      <form class="stack" onSubmit={send} noValidate aria-label="Trust a publisher's key" data-testid="trust-form">
        <div class="field">
          <label for={`${uid}-name`}>Name</label>
          <input
            id={`${uid}-name`}
            class="input"
            autocomplete="off"
            maxLength={TRUST_NAME_MAX + 10}
            value={name()}
            aria-invalid={nameProblem() || fieldError(error(), "/name") ? "true" : undefined}
            data-testid="trust-name"
            onInput={(e) => setName(e.currentTarget.value)}
          />
          <span class="hint">What you call the publisher, up to {TRUST_NAME_MAX} characters.</span>
          <Show when={nameProblem() ?? fieldError(error(), "/name")}>
            <span class="field-error" data-testid="trust-name-error">
              {nameProblem() ?? fieldError(error(), "/name")}
            </span>
          </Show>
        </div>
        <div class="field">
          <label for={`${uid}-key`}>Public key</label>
          <textarea
            id={`${uid}-key`}
            class="input mono"
            rows={3}
            spellcheck={false}
            autocomplete="off"
            placeholder="ssh-ed25519 AAAA..."
            value={key()}
            aria-invalid={keyProblem() || fieldError(error(), "/key") ? "true" : undefined}
            data-testid="trust-key"
            onInput={(e) => setKey(e.currentTarget.value)}
          />
          <span class="hint">
            One line: the publisher's <span class="mono">.pub</span> file. Only Ed25519 keys sign packages.
          </span>
          <Show when={keyProblem() ?? fieldError(error(), "/key")}>
            <span class="field-error" data-testid="trust-key-error">
              {keyProblem() ?? fieldError(error(), "/key")}
            </span>
          </Show>
        </div>
        <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
        <DialogFoot
          onCancel={() => {
            reset();
            p.onClose();
          }}
          submit="Trust this key"
          busyWord="Adding..."
          busy={busy()}
          disabled={!ready()}
        />
      </form>
    </Modal>
  );
}

function RemoveKeyDialog(p: { key: PluginTrustKey; open: boolean; onClose: () => void }) {
  const refresh = useRefreshTrust();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  async function go() {
    setBusy(true);
    setError(undefined);
    try {
      await removeTrustKey(p.key.id);
      notify(`${plain(p.key.name)} is no longer trusted`);
      void refresh();
      p.onClose();
    } catch (x) {
      setError(x);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      open={p.open}
      onClose={() => {
        setError(undefined);
        p.onClose();
      }}
      title={`Stop trusting ${plain(p.key.name)}?`}
      description={
        <p>
          Packages signed with <span class="mono">{plain(p.key.fingerprint)}</span> show an unlisted key from now on. A
          plugin that runs from one keeps running, unless the daemon's configuration allows only signed packages.
        </p>
      }
    >
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot
        onCancel={p.onClose}
        submit="Stop trusting"
        busyWord="Removing..."
        busy={busy()}
        danger
        onSubmit={() => void go()}
      />
    </Modal>
  );
}

function KeyRow(p: { k: PluginTrustKey }) {
  const [removing, setRemoving] = createSignal(false);
  return (
    <tr data-testid="trust-row" data-key-name={p.k.name}>
      <td data-testid="trust-row-name">{plain(p.k.name)}</td>
      <td class="mono" data-testid="trust-row-fingerprint">
        {plain(p.k.key_type)} {plain(p.k.fingerprint)}
      </td>
      <td class="hide-sm" data-testid="trust-row-comment">
        {p.k.comment ? plain(p.k.comment) : <span class="muted">none</span>}
      </td>
      <td class="hide-sm">
        <Time iso={p.k.added_at} />
      </td>
      <td>
        <button type="button" class="btn small" onClick={() => setRemoving(true)}>
          Remove...
          <span class="sr-only"> {plain(p.k.name)}</span>
        </button>
        <RemoveKeyDialog key={p.k} open={removing()} onClose={() => setRemoving(false)} />
      </td>
    </tr>
  );
}

/**
 * The publishers' keys a person trusts. A package signed by one is shown under the name given here; the daemon's configuration can also admit only
 * packages signed by these keys. Shown when the daemon takes third-party plugins at all.
 */
export function TrustList() {
  const policy = usePluginPolicy();
  const q = useTrustList();
  const [adding, setAdding] = createSignal(false);
  return (
    <Show when={policy.data && policy.data.mode !== "off"}>
      <section aria-labelledby="plugin-trust-title" class="stack" data-testid="plugin-trust">
        <div class="section-head">
          <h3 id="plugin-trust-title" class="section-title">
            Publishers' keys
          </h3>
          <button type="button" class="btn small" data-testid="trust-add" onClick={() => setAdding(true)}>
            Trust a key...
          </button>
        </div>
        <p class="hint measure">
          A package can be signed with an SSH key. A key you trust here is named in the review of every package it
          signed
          <Show when={policy.data?.require_signature || policy.data?.mode === "allowlist"}>
            , and this daemon takes only packages signed by one of them
          </Show>
          . A key you have not listed is shown as it is, and counts for no more than no signature.
        </p>
        <Show when={q.error}>
          <ErrorNotice error={q.error} />
        </Show>
        <Show
          when={(q.data ?? []).length > 0}
          fallback={
            <Show when={!q.isPending && !q.error}>
              <p class="muted" data-testid="trust-empty">
                You trust no publisher's key.
              </p>
            </Show>
          }
        >
          <div class="card table-wrap">
            <table class="t act-end">
              <caption class="sr-only">Publishers' keys you trust</caption>
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col">Key</th>
                  <th scope="col" class="hide-sm">
                    Comment
                  </th>
                  <th scope="col" class="hide-sm">
                    Added
                  </th>
                  <th scope="col">
                    <span class="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                <For each={(q.data ?? []).map((x) => x.id)}>
                  {(id) => <Show when={(q.data ?? []).find((x) => x.id === id)}>{(k) => <KeyRow k={k()} />}</Show>}
                </For>
              </tbody>
            </table>
          </div>
        </Show>
        <AddKeyDialog open={adding()} onClose={() => setAdding(false)} />
      </section>
    </Show>
  );
}
