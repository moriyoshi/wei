import { createEffect, createSignal, createUniqueId, For, on, Show } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { useNavigate } from "@solidjs/router";
import { ApiError, fieldError } from "../api/client";
import {
  fetchPluginPackage,
  uninstallPluginPackage,
  uploadPluginPackage,
  usePluginPackages,
  usePluginPolicy,
  useRefreshPackages,
  useRefreshPlugins,
  setPlugin,
  updatePlugin,
} from "../api/plugins";
import { useEnvironment } from "../api/queries";
import { keys } from "../api/keys";
import type { Plugin, PluginManifest, PluginPackage, PluginReview, PluginSignature } from "../api/types";
import { plain } from "../lib/egress";
import { bytes } from "../lib/format";
import {
  canAccept,
  cleanDigest,
  elevatedLabel,
  limitLines,
  looksLikePackage,
  machinesScope,
  NAME_RE,
  otherVersionsOn,
  permissionsElevatedFirst,
  publisherClaim,
  publisherText,
  reviewSections,
  reviewSentences,
  shortDigest,
  signerHeadline,
  signerKey,
  sourceOfPackage,
  type MachinesChoice,
} from "../lib/plugins";
import { toast } from "../lib/toasts";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { PluginSkillsList } from "./PluginSkills";
import { PluginRef, PublisherFrame } from "./PluginSource";
import { ReasonButton } from "./Reason";
import { Badge, Notice, ProgressBar, Time } from "./ui";

const notify = (text: string) => toast({ kind: "success", text });
const MIB = 1024 * 1024;

/**
 * What the review shows, from either place it comes from: the package the daemon staged (the upload's answer, the list of packages) or the
 * plugin as an environment lists it (a card's "Review and turn on"). The size and the README are only in the package.
 */
export type ReviewData = {
  name: string;
  digest: string;
  size?: number;
  version: string;
  publisher: string;
  title: string;
  description: string;
  readme?: string;
  architecture?: string;
  manifest: PluginManifest;
  review: PluginReview;
  /** Who signed it: the daemon's reading of the package's signature, and of the trust list. */
  signature?: PluginSignature;
};

export const reviewOfPackage = (p: PluginPackage): ReviewData => ({
  name: p.local_name,
  digest: p.digest,
  size: p.size,
  version: p.version,
  publisher: p.publisher,
  title: p.title,
  description: p.description,
  readme: p.readme,
  architecture: p.architecture,
  manifest: p.manifest,
  review: p.review,
  signature: p.signature,
});

/** A card's plugin as review data, or undefined for a plugin that has no review (a built-in one). */
export function reviewOfPlugin(p: Plugin): ReviewData | undefined {
  if (p.source?.kind !== "package" || !p.review || !p.source.digest) return undefined;
  return {
    name: p.name,
    digest: p.source.digest,
    version: p.source.version ?? "",
    publisher: p.source.publisher ?? "",
    title: p.title,
    description: p.description,
    manifest: p.manifest,
    review: p.review,
    signature: p.source.signature,
  };
}

/**
 * Who signed a package, as the review and the update show it: a name the person gave (the trust list's), the key's fingerprint and the key's own
 * comment, all as text. A key that is not on the trust list is said to count for nothing: a signature that checks out shows that whoever holds the
 * key made the package, not who that is.
 */
export function SignerLine(p: { signature: PluginSignature | undefined; testid?: string }) {
  return (
    <span data-testid={p.testid ?? "review-signer"} data-signature={p.signature?.state ?? "none"}>
      <strong>{signerHeadline(p.signature)}</strong>
      <Show when={signerKey(p.signature)}>
        <span class="mono" data-testid="signer-key">
          {" "}
          {signerKey(p.signature)}
        </span>
      </Show>
      <Show when={p.signature?.comment}>
        <span class="muted" data-testid="signer-comment">
          {" "}
          (key comment: {plain(p.signature!.comment!)})
        </span>
      </Show>
      <Show when={p.signature?.state === "unknown"}>
        <span class="hint" data-testid="signer-note">
          {" "}
          The signature checks out, but it does not say who holds the key. It counts for no more than no signature until
          you trust the key.
        </span>
      </Show>
      <Show when={p.signature?.state === "none" || !p.signature}>
        <span class="hint"> The publisher named here is only a claim.</span>
      </Show>
    </span>
  );
}

// ---- The machines part of a review --------------------------------------------------------------------------------------------------------

/**
 * "Machines": which machines of the environment may reach a plugin that serves machines. Nothing is preselected, "all machines" is a choice of its
 * own (a machine added later is in it and not in a list), and a list needs at least one name. Used by the review of a package and by the update of
 * a plugin that did not serve machines before.
 */
export function MachinesChooser(p: {
  env: string;
  choice: MachinesChoice;
  onChoose: (c: MachinesChoice) => void;
  testid?: string;
}) {
  const uid = createUniqueId();
  const { env: environment } = useEnvironment(() => p.env);
  const machines = () => (environment()?.machines ?? []).map((m) => m.name);
  const named = () => (p.choice?.mode === "only" ? p.choice.names : []);
  const toggle = (name: string, on: boolean) =>
    p.onChoose({
      mode: "only",
      names: on ? [...named(), name] : named().filter((x) => x !== name),
    });
  return (
    <fieldset class="stack" data-testid={p.testid ?? "review-machines"} aria-describedby={`${uid}-machines-note`}>
      <legend class="section-title">Machines</legend>
      <p class="hint" id={`${uid}-machines-note`}>
        This plugin serves machines. Choose which machines of the environment may reach it. A machine added later is in
        "all machines" and is not in a list.
      </p>
      <label class="check">
        <input
          type="radio"
          name={`${uid}-machines`}
          data-testid="machines-all"
          checked={p.choice?.mode === "all"}
          onChange={() => p.onChoose({ mode: "all" })}
        />
        <span>All machines of the environment</span>
      </label>
      <label class="check">
        <input
          type="radio"
          name={`${uid}-machines`}
          data-testid="machines-only"
          checked={p.choice?.mode === "only"}
          onChange={() => p.onChoose({ mode: "only", names: [] })}
        />
        <span>Only these machines</span>
      </label>
      <Show when={p.choice?.mode === "only"}>
        <div class="stack indent" data-testid="machines-list" role="group" aria-label="Machines that may use it">
          <Show
            when={machines().length}
            fallback={<p class="hint">This environment has no machines yet. Choose all machines instead.</p>}
          >
            <For each={machines()}>
              {(m) => (
                <label class="check">
                  <input
                    type="checkbox"
                    data-testid={`machine-${m}`}
                    checked={named().includes(m)}
                    onChange={(e) => toggle(m, e.currentTarget.checked)}
                  />
                  <span class="mono">{plain(m)}</span>
                </label>
              )}
            </For>
          </Show>
        </div>
      </Show>
    </fieldset>
  );
}

// ---- The review ---------------------------------------------------------------------------------------------------------------------------

/**
 * The review of a third-party package: the central screen of the feature. Everything the publisher wrote (title, description, README,
 * version, publisher) is text in a frame that says so; the daemon's own sentences are plain paragraphs. "Accept and turn on" says back the
 * hash of the manifest that was shown (`accept`) and the digest of the package (`package`), and for a plugin that serves machines the
 * machines the person chose (never preselected). An elevated plugin is not turned on until a box that names it is ticked.
 */
export function PluginReviewDialog(p: {
  env: string;
  data: ReviewData;
  open: boolean;
  onClose: () => void;
  onEnabled?: () => void;
}) {
  const uid = createUniqueId();
  const refresh = useRefreshPlugins();
  const refreshPackages = useRefreshPackages();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [choice, setChoice] = createSignal<MachinesChoice>();
  const [confirmed, setConfirmed] = createSignal(false);
  // The word of the person is the hash of the manifest shown when the dialog opened, not of one that arrived while it was open.
  const [shown, setShown] = createSignal(p.data.manifest.hash);
  createEffect(
    on(
      () => p.open,
      (open) => {
        if (!open) return;
        setShown(p.data.manifest.hash);
        setChoice(undefined);
        setConfirmed(false);
        setError(undefined);
      },
    ),
  );
  const d = () => p.data;
  const perms = () => permissionsElevatedFirst(d().manifest.permissions);
  const sections = () => reviewSections(d().review);
  const ok = () =>
    canAccept({
      review: d().review,
      choice: choice(),
      confirmed: confirmed(),
      busy: busy(),
    });
  const heading = (id: string, text: string) => (
    <h3 class="section-title" id={`${uid}-${id}`}>
      {text}
    </h3>
  );

  async function go() {
    if (!ok()) return;
    setBusy(true);
    setError(undefined);
    try {
      const scope = machinesScope(d().review.serves_machines, choice());
      await setPlugin(p.env, d().name, {
        enabled: true,
        accept: shown(),
        package: d().digest,
        ...(scope ? { machines: scope } : {}),
      });
      notify(`${plain(d().name)} is on`);
      void refresh(p.env);
      void refreshPackages();
      p.onEnabled?.();
      p.onClose();
    } catch (e) {
      setError(e);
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
      title={`Review ${plain(d().name)}`}
      description={
        <p>
          <span class="mono">{plain(d().name)}</span> is a third-party plugin. Nothing of it runs until you accept, and
          what follows is the daemon's reading of the file.
        </p>
      }
    >
      <div class="stack" data-testid="plugin-review-body">
        <section aria-labelledby={`${uid}-origin`} data-testid="review-origin" class="stack">
          {heading("origin", "Where it comes from")}
          <dl class="kv dense">
            <dt>File</dt>
            <dd class="mono" data-testid="review-digest">
              sha256:{d().digest}
            </dd>
            <Show when={d().size !== undefined}>
              <dt>Size</dt>
              <dd data-testid="review-size">{bytes(d().size)}</dd>
            </Show>
            <dt>Version</dt>
            <dd class="mono" data-testid="review-version">
              {plain(d().version) || "none stated"} <span class="muted">(claimed)</span>
            </dd>
            <dt>Publisher</dt>
            <dd data-testid="review-publisher">{publisherClaim({ publisher: d().publisher })}</dd>
            <dt>Signature</dt>
            <dd>
              <SignerLine signature={d().signature} />
            </dd>
            <dt>Name here</dt>
            <dd>
              <PluginRef name={d().name} source={sourceOfPackage(d())} />
            </dd>
          </dl>
        </section>

        <section aria-labelledby={`${uid}-what`} data-testid="review-what" class="stack">
          {heading("what", "What it is")}
          <PublisherFrame testid="review-publisher-text">
            <strong data-testid="review-title">{plain(d().title)}</strong>
            <span data-testid="review-description">{publisherText(d().description)}</span>
          </PublisherFrame>
          <Show when={d().readme}>
            <details class="disclosure" data-testid="review-readme">
              <summary>README (written by the publisher)</summary>
              <pre class="cmd" data-testid="review-readme-text">
                {publisherText(d().readme)}
              </pre>
            </details>
          </Show>
        </section>

        <section aria-labelledby={`${uid}-may`} data-testid="review-may" class="stack">
          {heading("may", "What it may do")}
          <ul class="plain-list" data-testid="review-permissions">
            <For each={perms()}>
              {(x) => (
                <li data-testid="review-permission" data-class={x.class} data-permission={x.id}>
                  <Show when={x.class === "elevated"}>
                    <Badge tone="warn" data-testid="review-elevated-tag">
                      elevated
                    </Badge>{" "}
                  </Show>
                  {plain(x.summary)}
                </li>
              )}
            </For>
          </ul>
        </section>

        <Show when={(d().manifest.skills ?? []).length > 0}>
          <section aria-labelledby={`${uid}-skills`} data-testid="review-skills" class="stack">
            {heading("skills", "Instructions for your coding agents")}
            <PluginSkillsList plugin={d().name} skills={d().manifest.skills} digest={d().digest} claimed />
          </section>
        </Show>

        <Show when={sections().includes("machines")}>
          <MachinesChooser env={p.env} choice={choice()} onChoose={setChoice} />
        </Show>

        <section aria-labelledby={`${uid}-limits`} data-testid="review-limits" class="stack">
          {heading("limits", "Limits")}
          <ul class="plain-list">
            <For each={limitLines(d().review.limits, (n) => bytes(n))}>
              {(l) => <li data-testid={`limit-${l.id}`}>{l.text}</li>}
            </For>
          </ul>
        </section>

        <section aria-labelledby={`${uid}-notes`} data-testid="review-notes" class="stack">
          {heading("notes", "What the daemon says")}
          <For each={reviewSentences(d().review)}>{(s) => <p data-testid="review-sentence">{s}</p>}</For>
        </section>

        <Show when={d().review.elevated}>
          <label class="check" data-testid="review-confirm">
            <input
              type="checkbox"
              checked={confirmed()}
              onChange={(e) => setConfirmed(e.currentTarget.checked)}
              data-testid="review-confirm-box"
            />
            <span>{elevatedLabel(d().name, d().review, d().manifest.permissions)}</span>
          </label>
        </Show>
      </div>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot
        onCancel={p.onClose}
        submit="Accept and turn on"
        busyWord="Turning on..."
        busy={busy()}
        disabled={!ok()}
        onSubmit={() => void go()}
      />
    </Modal>
  );
}

// ---- Adding a package ---------------------------------------------------------------------------------------------------------------------

/** Where a refusal of an upload is shown: next to the field its pointer names, and the daemon's whole sentence in the notice. */
const NAMED_FIELDS = ["/sha256", "/as"];

/** An address the daemon may be asked to fetch: https, with a host, and no user name or password. */
export function addressProblem(text: string): string | undefined {
  const t = text.trim();
  if (t === "") return undefined;
  let u: URL;
  try {
    u = new URL(t);
  } catch {
    return "This is not an address.";
  }
  if (u.protocol !== "https:") return "Only https addresses are taken.";
  if (u.username || u.password) return "An address with a user name or password is never fetched.";
  if (u.hash) return "An address with a # part is not fetched as written.";
  return undefined;
}

/**
 * "Add plugin...": a file picker (a package is a `.weiplugin` file) and, under Advanced, the digest the person expects and a local name.
 * The file is sent as the body of one request; the daemon reads it, nothing of it runs, and the answer opens the review. The button is off
 * with its reason while the daemon's policy has third-party plugins off.
 */
export function AddPlugin(p: { env: string }) {
  const uid = createUniqueId();
  const policy = usePluginPolicy();
  const refresh = useRefreshPlugins();
  const refreshPackages = useRefreshPackages();
  const known = usePluginPackages();
  const [open, setOpen] = createSignal(false);
  const [file, setFile] = createSignal<File>();
  const [sha, setSha] = createSignal("");
  const [local, setLocal] = createSignal("");
  const [advanced, setAdvanced] = createSignal(false);
  const [from, setFrom] = createSignal<"file" | "url">("file");
  const [address, setAddress] = createSignal("");
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [problem, setProblem] = createSignal<{ field: string; text: string }>();
  const [staged, setStaged] = createSignal<PluginPackage>();
  let input!: HTMLInputElement;

  const reason = () => {
    const x = policy.data;
    if (!x) return policy.isError ? undefined : "The daemon's policy is not known yet.";
    if (x.mode === "off")
      return "Third-party plugins are off on this daemon (plugins.third_party.mode is off). Only built-in plugins can be turned on.";
    if (!fileOk() && !urlOk())
      return "This daemon takes no plugin from a file, and no address is listed (plugins.third_party.sources, url_allow).";
    return undefined;
  };
  // The daemon fetches an address only when its configuration lists some (url_allow); the file is the way in otherwise.
  const fileOk = () => !!policy.data?.sources.includes("file");
  const urlOk = () => !!policy.data?.sources.includes("url") && (policy.data?.url_allow.length ?? 0) > 0;
  const mode = () => ((from() === "url" && urlOk()) || !fileOk() ? "url" : "file");
  const maxBytes = () => (policy.data?.max_package_mib ?? 0) * MIB;
  const at = (field: string) => (problem()?.field === field ? problem()!.text : undefined);
  const shaProblem = () => {
    const t = sha().trim();
    return t !== "" && !cleanDigest(t) ? "A SHA-256 is 64 hexadecimal digits." : undefined;
  };
  const nameProblem = () => {
    const t = local().trim();
    return t !== "" && !NAME_RE.test(t)
      ? "A name starts with a lower-case letter and has up to 24 lower-case letters, digits and dashes."
      : undefined;
  };
  const addressBad = () => addressProblem(address());
  const ready = () =>
    !busy() &&
    !shaProblem() &&
    !nameProblem() &&
    (mode() === "url" ? address().trim() !== "" && !addressBad() && !!cleanDigest(sha()) : !!file() && !problem());

  function reset() {
    setFile(undefined);
    setSha("");
    setLocal("");
    setAdvanced(false);
    setFrom("file");
    setAddress("");
    setError(undefined);
    setProblem(undefined);
  }
  function close() {
    if (busy()) return;
    setOpen(false);
    reset();
  }
  function choose(f: File | undefined) {
    setError(undefined);
    setProblem(undefined);
    setFile(f);
    if (!f) return;
    if (!looksLikePackage(f.name))
      setProblem({
        field: "file",
        text: "This is not a .weiplugin file. Choose the package the publisher gave you.",
      });
    else if (maxBytes() > 0 && f.size > maxBytes())
      setProblem({
        field: "file",
        text: `The file is ${bytes(f.size)}; this daemon takes at most ${bytes(maxBytes())} (plugins.third_party.max_package_mib).`,
      });
  }
  async function send(e: Event) {
    e.preventDefault();
    const f = file();
    if (!ready() || (mode() === "file" && !f)) return;
    setBusy(true);
    setError(undefined);
    try {
      const pkg =
        mode() === "url"
          ? await fetchPluginPackage({
              url: address().trim(),
              sha256: cleanDigest(sha())!,
              ...(local().trim() ? { as: local().trim() } : {}),
            })
          : await uploadPluginPackage(f!, {
              sha256: cleanDigest(sha()),
              as: local().trim() || undefined,
            });
      // Read the packages again before deciding what the file is: a name that is on from another file is an update, not a first turn on.
      await refreshPackages();
      void refresh(p.env);
      setOpen(false);
      reset();
      setStaged(pkg);
    } catch (x) {
      setError(x);
      // A refusal that names the digest or the name opens the part that has the field.
      if (x instanceof ApiError && x.fields.some((fl) => NAMED_FIELDS.includes(fl.pointer))) setAdvanced(true);
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <ReasonButton
        class="small primary"
        enabled={!reason() && !!policy.data}
        reason={reason()}
        visible
        data-testid="plugin-add"
        onClick={() => setOpen(true)}
      >
        Add plugin...
      </ReasonButton>
      <Modal
        open={open()}
        onClose={close}
        title="Add a plugin"
        description={
          <p>
            Choose a plugin package, a <span class="mono">.weiplugin</span> file from its publisher. The daemon reads
            the file and shows you what it asks for; nothing of it runs until you accept.
          </p>
        }
      >
        <form class="stack" onSubmit={send} aria-label="Add a plugin" data-testid="plugin-add-form">
          <Show when={fileOk() && urlOk()}>
            <fieldset class="stack" data-testid="plugin-from">
              <legend class="section-title">Where it is</legend>
              <label class="check">
                <input
                  type="radio"
                  name={`${uid}-from`}
                  checked={mode() === "file"}
                  onChange={() => setFrom("file")}
                  data-testid="plugin-from-file"
                />
                <span>A file on this computer</span>
              </label>
              <label class="check">
                <input
                  type="radio"
                  name={`${uid}-from`}
                  checked={mode() === "url"}
                  onChange={() => setFrom("url")}
                  data-testid="plugin-from-url"
                />
                <span>An address the daemon fetches</span>
              </label>
            </fieldset>
          </Show>
          <Show when={mode() === "url"}>
            <div class="field">
              <label for={`${uid}-url`}>Address</label>
              <input
                id={`${uid}-url`}
                class="input mono"
                autocomplete="off"
                spellcheck={false}
                inputmode="url"
                value={address()}
                aria-invalid={addressBad() || fieldError(error(), "/url") ? "true" : undefined}
                aria-describedby={`${uid}-url-hint`}
                data-testid="plugin-url"
                onInput={(e) => setAddress(e.currentTarget.value)}
              />
              <span class="hint" id={`${uid}-url-hint`}>
                An https address that this daemon's configuration lists (plugins.third_party.url_allow). The daemon
                downloads it, never from a private address, and keeps it only if it hashes to the digest below.
              </span>
              <Show when={addressBad() ?? fieldError(error(), "/url")}>
                <span class="field-error" data-testid="plugin-url-error">
                  {addressBad() ?? fieldError(error(), "/url")}
                </span>
              </Show>
            </div>
            <div class="field">
              <label for={`${uid}-urlsha`}>SHA-256 of the file</label>
              <input
                id={`${uid}-urlsha`}
                class="input mono"
                autocomplete="off"
                spellcheck={false}
                value={sha()}
                aria-invalid={shaProblem() || fieldError(error(), "/sha256") ? "true" : undefined}
                data-testid="plugin-url-sha"
                onInput={(e) => setSha(e.currentTarget.value)}
              />
              <span class="hint">Needed for an address: the digest the publisher gave you.</span>
              <Show when={shaProblem() ?? fieldError(error(), "/sha256")}>
                <span class="field-error" data-testid="plugin-sha-error">
                  {shaProblem() ?? fieldError(error(), "/sha256")}
                </span>
              </Show>
            </div>
          </Show>
          <Show when={mode() === "file"}>
            <div class="field">
              <label for={`${uid}-file`}>Plugin package</label>
              <div class="row tight">
                <button type="button" class="btn" disabled={busy()} onClick={() => input.click()}>
                  {file() ? "Choose another file" : "Choose a file"}
                </button>
                <span class="mono" data-testid="plugin-file-name">
                  {file() ? `${plain(file()!.name)} (${bytes(file()!.size)})` : "No file chosen"}
                </span>
              </div>
              <input
                ref={input}
                id={`${uid}-file`}
                type="file"
                accept=".weiplugin"
                class="sr-only"
                data-testid="plugin-file"
                aria-invalid={at("file") ? "true" : undefined}
                onChange={(e) => {
                  choose(e.currentTarget.files?.[0]);
                  e.currentTarget.value = "";
                }}
              />
              <Show when={at("file")}>
                <span class="field-error" id={`${uid}-file-err`} data-testid="plugin-file-error">
                  {at("file")}
                </span>
              </Show>
            </div>
          </Show>
          <details
            class="disclosure"
            open={advanced()}
            onToggle={(e) => setAdvanced(e.currentTarget.open)}
            data-testid="plugin-advanced"
          >
            <summary>Advanced</summary>
            <div class="stack">
              <div class="field" hidden={mode() === "url"}>
                <label for={`${uid}-sha`}>Expected SHA-256 (optional)</label>
                <input
                  id={`${uid}-sha`}
                  class="input mono"
                  autocomplete="off"
                  spellcheck={false}
                  value={sha()}
                  aria-invalid={shaProblem() || fieldError(error(), "/sha256") ? "true" : undefined}
                  aria-describedby={`${uid}-sha-hint`}
                  data-testid="plugin-sha"
                  onInput={(e) => setSha(e.currentTarget.value)}
                />
                <span class="hint" id={`${uid}-sha-hint`}>
                  The digest the publisher gave you. A file that does not hash to it is refused and not kept.
                </span>
                <Show when={shaProblem() ?? fieldError(error(), "/sha256")}>
                  <span class="field-error" data-testid="plugin-sha-error">
                    {shaProblem() ?? fieldError(error(), "/sha256")}
                  </span>
                </Show>
              </div>
              <div class="field">
                <label for={`${uid}-as`}>Local name (optional)</label>
                <input
                  id={`${uid}-as`}
                  class="input mono"
                  autocomplete="off"
                  spellcheck={false}
                  value={local()}
                  aria-invalid={nameProblem() || fieldError(error(), "/as") ? "true" : undefined}
                  aria-describedby={`${uid}-as-hint`}
                  data-testid="plugin-as"
                  onInput={(e) => setLocal(e.currentTarget.value)}
                />
                <span class="hint" id={`${uid}-as-hint`}>
                  The name it has here, in the API and in every list. The name its manifest suggests when empty.
                </span>
                <Show when={nameProblem() ?? fieldError(error(), "/as")}>
                  <span class="field-error" data-testid="plugin-as-error">
                    {nameProblem() ?? fieldError(error(), "/as")}
                  </span>
                </Show>
              </div>
            </div>
          </details>
          <Show when={busy()}>
            <div class="stack" role="status" aria-live="polite">
              <span>
                {mode() === "url"
                  ? "The daemon is fetching the package and reading it..."
                  : `Sending ${plain(file()?.name)} and reading it...`}
              </span>
              <ProgressBar percent={undefined} label="Sending the package" />
            </div>
          </Show>
          <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
          <DialogFoot
            onCancel={close}
            submit="Add plugin"
            busyWord="Adding..."
            busy={busy()}
            disabled={!ready()}
            cancel="Cancel"
          />
        </form>
      </Modal>
      <Show when={staged()}>
        {(pkg) => (
          <Show
            when={otherVersionsOn(known.data ?? [], pkg()).length > 0}
            fallback={
              <PluginReviewDialog
                env={p.env}
                data={reviewOfPackage(pkg())}
                open
                onClose={() => setStaged(undefined)}
                onEnabled={() => setStaged(undefined)}
              />
            }
          >
            <UpdateOfferDialog
              env={p.env}
              pkg={pkg()}
              on={otherVersionsOn(known.data ?? [], pkg())}
              open
              onClose={() => setStaged(undefined)}
            />
          </Show>
        )}
      </Show>
    </>
  );
}

// ---- A new version of a plugin that is on -------------------------------------------------------------------------------------------------

/**
 * What a file of a name that is on from another file offers: "Update <environment> to this version". The button stages the package beside the
 * one that runs (nothing changes), and the environment's Plugins tab shows the update with its diff for the person to accept or discard.
 */
export function UpdateOfferDialog(p: {
  env: string;
  pkg: PluginPackage;
  /** Where the name is on from another file: the environment and the version it runs. */
  on: { env: string; version: string }[];
  open: boolean;
  onClose: () => void;
}) {
  const navigate = useNavigate();
  const refresh = useRefreshPlugins();
  const refreshPackages = useRefreshPackages();
  const [busy, setBusy] = createSignal<string>();
  const [error, setError] = createSignal<unknown>();
  const name = () => plain(p.pkg.local_name);
  async function stage(env: string) {
    setBusy(env);
    setError(undefined);
    try {
      await updatePlugin(env, p.pkg.local_name, { package: p.pkg.digest });
      void refreshPackages();
      void refresh(env);
      notify(`${name()}: version ${plain(p.pkg.version) || "none stated"} is staged in ${plain(env)}, waiting for you`);
      p.onClose();
      if (env !== p.env) navigate(`/environments/${encodeURIComponent(env)}/plugins`);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(undefined);
    }
  }
  return (
    <Modal
      open={p.open}
      onClose={() => {
        setError(undefined);
        p.onClose();
      }}
      title={`Update ${name()}?`}
      description={
        <p>
          <span class="mono">{name()}</span> is on from another file. This one is version{" "}
          <span class="mono">{plain(p.pkg.version) || "none stated"}</span> (claimed). Staging puts it beside the one
          that runs and shows what changes; nothing changes until you accept it in the environment's Plugins tab.
        </p>
      }
    >
      <ul class="plain-list" data-testid="update-offer">
        <For each={p.on}>
          {(o) => (
            <li class="row">
              <span>
                <span class="mono">{plain(o.env)}</span> runs version{" "}
                <span class="mono">{plain(o.version) || "none stated"}</span>
              </span>
              <button
                type="button"
                class="btn small primary"
                disabled={busy() !== undefined}
                data-testid={`update-offer-${o.env}`}
                onClick={() => void stage(o.env)}
              >
                {busy() === o.env ? "Staging..." : `Update ${plain(o.env)} to this version`}
              </button>
            </li>
          )}
        </For>
      </ul>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <div class="dialog-foot">
        <button type="button" class="btn" onClick={p.onClose}>
          Not now
        </button>
      </div>
    </Modal>
  );
}

// ---- Uninstalling -------------------------------------------------------------------------------------------------------------------------

/**
 * "Uninstall...": removes the stored package and the image the daemon made from it. Its data stays unless the person says otherwise. A
 * package that is on somewhere is refused by the daemon (`plugin_in_use`, naming the environments), and the refusal is shown as it is.
 */
export function UninstallDialog(p: {
  name: string;
  digest: string;
  enabledIn?: string[];
  open: boolean;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const refreshPackages = useRefreshPackages();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [wipe, setWipe] = createSignal<"keep" | "delete">("keep");
  const name = () => plain(p.name);
  async function go() {
    setBusy(true);
    setError(undefined);
    try {
      await uninstallPluginPackage(p.digest, wipe() === "delete");
      notify(wipe() === "delete" ? `${name()} is uninstalled and its data is deleted` : `${name()} is uninstalled`);
      void refreshPackages();
      void qc.invalidateQueries({ queryKey: ["plugins-env"] });
      void qc.invalidateQueries({ queryKey: keys.volumesOverview });
      void qc.invalidateQueries({ queryKey: ["volumes-env"] });
      setWipe("keep");
      p.onClose();
    } catch (e) {
      setError(e);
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
      title={`Uninstall ${name()}?`}
      description={
        <p>
          This removes the package <span class="mono">{shortDigest(p.digest)}</span> and the image the daemon made from
          it. To use it again you add the file again.
        </p>
      }
    >
      <Show when={(p.enabledIn ?? []).length > 0}>
        <Notice tone="warn" label="It is on" testid="uninstall-in-use">
          <span class="mono">{name()}</span> is on in {(p.enabledIn ?? []).map(plain).join(", ")}. The daemon refuses to
          uninstall it until you turn it off there.
        </Notice>
      </Show>
      <fieldset class="stack" data-testid="uninstall-data">
        <legend class="section-title">Its data</legend>
        <label class="check">
          <input
            type="radio"
            name={`uninstall-${p.digest}`}
            data-testid="uninstall-keep"
            checked={wipe() === "keep"}
            onChange={() => setWipe("keep")}
          />
          <span>
            Keep its data
            <span class="why">The volumes stay in each environment that had it on, and a new install finds them.</span>
          </span>
        </label>
        <label class="check">
          <input
            type="radio"
            name={`uninstall-${p.digest}`}
            data-testid="uninstall-delete"
            checked={wipe() === "delete"}
            onChange={() => setWipe("delete")}
          />
          <span>
            Also delete its data
            <span class="why">Deletes its volumes in every environment. This can't be undone.</span>
          </span>
        </label>
      </fieldset>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot
        onCancel={p.onClose}
        submit={wipe() === "delete" ? "Uninstall and delete the data" : "Uninstall"}
        busyWord="Uninstalling..."
        busy={busy()}
        danger={wipe() === "delete"}
        onSubmit={() => void go()}
      />
    </Modal>
  );
}

// ---- The packages that are stored ----------------------------------------------------------------------------------------------------------

function PackageRow(p: { env: string; pkg: PluginPackage; versions: PluginPackage[] }) {
  const [reviewing, setReviewing] = createSignal(false);
  const [removing, setRemoving] = createSignal(false);
  const [offering, setOffering] = createSignal(false);
  const name = () => plain(p.pkg.local_name);
  // This file is what runs here; or another file of the name does, and this one is a version to update to; or the name is off here.
  const runsHere = () => p.pkg.enabled_in.includes(p.env);
  const other = () => otherVersionsOn(p.versions, p.pkg).filter((o) => o.env === p.env);
  return (
    <tr data-testid="package-row" data-package={p.pkg.local_name} data-version={p.pkg.version}>
      <td>
        <PluginRef name={p.pkg.local_name} source={sourceOfPackage(p.pkg)} />
        <div class="hint">{bytes(p.pkg.size)}</div>
        <div class="hint show-sm">
          version <span class="mono">{plain(p.pkg.version) || "none stated"}</span> (claimed), on in{" "}
          {p.pkg.enabled_in.length ? p.pkg.enabled_in.map(plain).join(", ") : "nowhere"}
        </div>
      </td>
      <td class="hide-sm" data-testid="package-version">
        <span class="mono">{plain(p.pkg.version) || "none stated"}</span> <span class="muted">(claimed)</span>
      </td>
      <td class="hide-sm" data-testid="package-on-in">
        <Show when={p.pkg.enabled_in.length} fallback={<span class="muted">Nowhere</span>}>
          {p.pkg.enabled_in.map(plain).join(", ")}
        </Show>
      </td>
      <td class="hide-sm">
        <Time iso={p.pkg.staged_at} />
      </td>
      <td>
        <span class="row-inline">
          <Show when={!runsHere() && other().length === 0}>
            <button type="button" class="btn small primary" onClick={() => setReviewing(true)}>
              Review and turn on...
              <span class="sr-only"> {name()}</span>
            </button>
          </Show>
          <Show when={other().length > 0}>
            <button
              type="button"
              class="btn small primary"
              data-testid="package-update"
              onClick={() => setOffering(true)}
            >
              Update {plain(p.env)} to this version...
              <span class="sr-only"> {name()}</span>
            </button>
          </Show>
          <button type="button" class="btn small" onClick={() => setRemoving(true)}>
            Uninstall...
            <span class="sr-only">
              {" "}
              {name()} {plain(p.pkg.version)}
            </span>
          </button>
        </span>
        <PluginReviewDialog
          env={p.env}
          data={reviewOfPackage(p.pkg)}
          open={reviewing()}
          onClose={() => setReviewing(false)}
        />
        <UpdateOfferDialog env={p.env} pkg={p.pkg} on={other()} open={offering()} onClose={() => setOffering(false)} />
        <UninstallDialog
          name={p.pkg.local_name}
          digest={p.pkg.digest}
          enabledIn={p.pkg.enabled_in}
          open={removing()}
          onClose={() => setRemoving(false)}
        />
      </td>
    </tr>
  );
}

/**
 * The packages the daemon holds that are not simply the card above: the ones that no environment has on (staged by an upload and not turned on,
 * or turned off everywhere), and every version of a name that has more than one, each with where it is on. Each has a way to review and turn it
 * on (or, for a name that is on from another file, to update to it) and to uninstall it.
 */
export function PackagesList(p: { env: string }) {
  const q = usePluginPackages();
  const shown = () => {
    const all = q.data ?? [];
    return all.filter(
      (x) => x.enabled_in.length === 0 || all.some((y) => y.local_name === x.local_name && y.digest !== x.digest),
    );
  };
  return (
    <Show when={shown().length > 0}>
      <section aria-labelledby="plugin-packages-title" class="stack" data-testid="plugin-packages">
        <h3 id="plugin-packages-title" class="section-title">
          Packages
        </h3>
        <p class="hint measure">
          Plugin packages this daemon holds: the ones that are not on in any environment, and each version of a plugin
          that has more than one. Nothing of a package runs until it is on.
        </p>
        <div class="card table-wrap">
          <table class="t act-end">
            <caption class="sr-only">Plugin packages and the versions of each</caption>
            <thead>
              <tr>
                <th scope="col">Package</th>
                <th scope="col" class="hide-sm">
                  Version
                </th>
                <th scope="col" class="hide-sm">
                  On in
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
              <For each={shown().map((x) => x.digest)}>
                {(digest) => (
                  <Show when={shown().find((x) => x.digest === digest)}>
                    {(pkg) => <PackageRow env={p.env} pkg={pkg()} versions={q.data ?? []} />}
                  </Show>
                )}
              </For>
            </tbody>
          </table>
        </div>
      </section>
    </Show>
  );
}
