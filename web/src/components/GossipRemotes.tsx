import { createSignal, For, Index, Show } from "solid-js";
import { ApiError, describeError, fieldError } from "../api/client";
import {
  addGossipRemote,
  confirmGossipProposal,
  declineGossipProposal,
  deleteGossipCredential,
  deleteGossipRemote,
  evaluateGossipPolicy,
  fetchGossipRemote,
  setGossipCredential,
  setGossipRemote,
  useGossipRemotes,
  useRefreshGossip,
} from "../api/gossip";
import type {
  GossipPolicyDecision,
  GossipPushRule,
  GossipRemote,
  GossipRemoteProposal,
  GossipRemoteSpec,
} from "../api/types";
import { useNow } from "../lib/clock";
import { middleTruncate, plain } from "../lib/egress";
import { relativeTime } from "../lib/format";
import {
  credentialWords,
  draftOf,
  emptyRule,
  fetchWords,
  GLOB_HINT,
  hostOf,
  policyWords,
  proposalChange,
  type RuleDraft,
  ruleLine,
  ruleOf,
} from "../lib/gossip";
import { NAME_HINT } from "../lib/names";
import { toast } from "../lib/toasts";
import { plural } from "../lib/words";
import { IconSpinner } from "./icons";
import { ConfirmDialog, DialogFoot, ErrorNotice, Modal, ModalButton } from "./Modal";
import { Badge, EmptyLine, Loading, Notice } from "./ui";

const notify = (text: string) => toast({ kind: "success", text });
const REMOTE_NAME = "[A-Za-z0-9][A-Za-z0-9_\\-]{0,31}";

/** The remotes of the environment, and what its Vagrantfile proposes. Adding, changing and removing are a person's. */
export function GossipRemoteList(p: { env: string; machines: string[] }) {
  const q = useGossipRemotes(() => p.env);
  const remotes = () => q.data?.remotes ?? [];
  const proposals = () => (q.data?.proposals ?? []).filter((x) => x.state === "pending");
  return (
    <>
      <div class="section-head">
        <h3 class="section-title" id="gossip-remotes-title">
          Remotes
        </h3>
        <ModalButton
          primary
          testid="gossip-remote-add"
          label="Add a remote..."
          title="Add a remote"
          description={
            <p class="hint">
              A Git host that Gossip may fetch from, and push to when its rules and you say so. Adding it lets the
              daemon open a way out to the host for the plugin, and nothing else.
            </p>
          }
        >
          {(done) => <RemoteForm env={p.env} machines={p.machines} onDone={done} />}
        </ModalButton>
      </div>
      <Show when={q.isError}>
        <ErrorNotice error={q.error} />
      </Show>
      <For each={proposals()}>{(x) => <ProposalCard env={p.env} proposal={x} />}</For>
      <div class="card" data-testid="gossip-remotes" aria-labelledby="gossip-remotes-title">
        <Show when={!q.isPending} fallback={<Loading what="the remotes" />}>
          <Show
            when={remotes().length > 0}
            fallback={
              <EmptyLine card>
                No remote yet. Without one, Gossip keeps the machines' branches among themselves and nothing leaves.
              </EmptyLine>
            }
          >
            <div class="table-wrap">
              <table class="t act-end">
                <caption class="sr-only">Remotes of {p.env}</caption>
                <thead>
                  <tr>
                    <th scope="col">Remote</th>
                    <th scope="col" class="hide-sm">
                      Credential
                    </th>
                    <th scope="col">Last fetch</th>
                    <th scope="col" class="hide-md">
                      Push rules
                    </th>
                    <th scope="col">
                      <span class="sr-only">Actions</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  <For each={remotes().map((r) => r.name)}>
                    {(name) => (
                      <RemoteRow
                        env={p.env}
                        machines={p.machines}
                        remote={() => remotes().find((r) => r.name === name) ?? ({} as GossipRemote)}
                      />
                    )}
                  </For>
                </tbody>
              </table>
            </div>
          </Show>
        </Show>
      </div>
    </>
  );
}

function RemoteRow(p: { env: string; machines: string[]; remote: () => GossipRemote }) {
  const r = () => p.remote();
  const now = useNow();
  const refresh = useRefreshGossip();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [editing, setEditing] = createSignal(false);
  const [credential, setCredential] = createSignal(false);
  const [removing, setRemoving] = createSignal(false);
  const failed = () => r().last_fetch && !r().last_fetch!.ok;

  async function fetchNow() {
    setBusy(true);
    setError(undefined);
    try {
      const res = await fetchGossipRemote(p.env, r().name);
      notify(`Fetched ${plain(r().name)}: ${res.refs.length} ${plural(res.refs.length, "ref")}.`);
      void refresh(p.env);
    } catch (e) {
      setError(e);
      void refresh(p.env);
    } finally {
      setBusy(false);
    }
  }

  return (
    <tr data-testid="gossip-remote-row" data-remote={r().name}>
      <td>
        <strong>{plain(r().name)}</strong>
        <div class="hint mono nowrap" title={plain(r().url)}>
          {middleTruncate(hostOf(plain(r().url)), 40)}
        </div>
        <Show when={r().source === "vagrantfile"}>
          <Badge title="The project's Vagrantfile proposed it, and you accepted it">From the Vagrantfile</Badge>
        </Show>
      </td>
      <td class="hide-sm" data-testid="gossip-credential">
        {credentialWords(r())}
      </td>
      <td>
        <span class={failed() ? "bad-text" : undefined} data-testid="gossip-fetch-words">
          {fetchWords(r(), now(), (iso, n) => relativeTime(iso, n))}
        </span>
        <Show when={r().fetch.enabled}>
          <div class="hint">Fetches by itself every {Math.round((r().fetch.every_seconds ?? 3600) / 60)} min</div>
        </Show>
        <Show when={error()}>
          <Notice tone="bad" role="alert" label="Fetch failed">
            {describeError(error())}
          </Notice>
        </Show>
      </td>
      <td class="hide-md">{policyWords(r().push)}</td>
      <td>
        <span class="row-inline">
          <button type="button" class="btn small" disabled={busy()} onClick={() => void fetchNow()}>
            {busy() ? "Fetching..." : "Fetch"}
            <span class="sr-only"> {plain(r().name)}</span>
          </button>
          <button type="button" class="btn small" onClick={() => setEditing(true)} data-testid="gossip-remote-edit">
            Edit...
            <span class="sr-only"> {plain(r().name)}</span>
          </button>
          <button type="button" class="btn small" onClick={() => setCredential(true)}>
            Credential...
            <span class="sr-only"> of {plain(r().name)}</span>
          </button>
          <button type="button" class="btn small danger" onClick={() => setRemoving(true)}>
            Remove
            <span class="sr-only"> {plain(r().name)}</span>
          </button>
        </span>
        <Show when={editing()}>
          <Modal
            open
            onClose={() => setEditing(false)}
            title={`Edit ${plain(r().name)}`}
            description={
              <p class="hint">
                The address, how it is fetched, who the commits go out as and the rules that decide a push. The
                credential is set apart.
              </p>
            }
          >
            <RemoteForm env={p.env} machines={p.machines} remote={r()} onDone={() => setEditing(false)} />
          </Modal>
        </Show>
        <Show when={credential()}>
          <CredentialDialog env={p.env} remote={r()} onClose={() => setCredential(false)} />
        </Show>
        <ConfirmDialog
          open={removing()}
          onClose={() => setRemoving(false)}
          title={`Remove ${plain(r().name)}?`}
          confirmLabel="Remove the remote"
          busyWord="Removing..."
          danger
          onConfirm={async () => {
            await deleteGossipRemote(p.env, r().name);
            void refresh(p.env);
            notify(`Removed the remote ${plain(r().name)}.`);
          }}
        >
          <p>
            The daemon forgets the remote, its credential and its rules, and closes the way out it made for{" "}
            <span class="mono">{hostOf(plain(r().url))}</span>. What was fetched stays in the repository until it is
            cleaned up.
          </p>
        </ConfirmDialog>
      </td>
    </tr>
  );
}

/** A remote that the Vagrantfile proposes: shown whole (address, fetching, rules), and applied only when a person confirms what they saw. */
function ProposalCard(p: { env: string; proposal: GossipRemoteProposal }) {
  const refresh = useRefreshGossip();
  const [busy, setBusy] = createSignal<"confirm" | "decline">();
  const [error, setError] = createSignal<unknown>();
  const x = () => p.proposal;
  async function go(what: "confirm" | "decline") {
    setBusy(what);
    setError(undefined);
    try {
      if (what === "confirm") {
        await confirmGossipProposal(p.env, x().name, x().digest);
        notify(`Added the remote ${plain(x().name)}.`);
      } else await declineGossipProposal(p.env, x().name);
      void refresh(p.env);
    } catch (e) {
      setError(e);
      void refresh(p.env);
    } finally {
      setBusy(undefined);
    }
  }
  return (
    <section
      class="card"
      aria-label={`The Vagrantfile proposes the remote ${plain(x().name)}`}
      data-testid="gossip-proposal"
      data-remote={x().name}
    >
      <header class="card-head pane-head">
        <h3 class="section-title">{plain(x().name)}</h3>
        <Badge tone={x().change === "looser" ? "warn" : "info"}>Proposed by the Vagrantfile</Badge>
      </header>
      <div class="card-body stack">
        <p>
          <span class="mono" data-testid="gossip-proposal-url">
            {plain(x().url)}
          </span>
        </p>
        <p class="hint">{proposalChange(x().change)}. Nothing of it is in force until you accept it.</p>
        <Show when={(x().changes ?? []).length > 0}>
          <ul class="plain-list tight" data-testid="gossip-proposal-changes">
            <For each={x().changes}>{(c) => <li>{plain(c)}</li>}</For>
          </ul>
        </Show>
        <Show when={x().push.length > 0} fallback={<p class="hint">It has no push rules: every push asks you.</p>}>
          <ul class="plain-list tight" data-testid="gossip-proposal-rules">
            <For each={x().push}>{(r) => <li>{plain(ruleLine(r))}</li>}</For>
          </ul>
        </Show>
        <Show when={x().fetch.enabled}>
          <p class="hint">It would fetch by itself every {Math.round((x().fetch.every_seconds ?? 3600) / 60)} min.</p>
        </Show>
        <p class="hint">A credential is never part of a proposal: you set one yourself, afterwards.</p>
        <div class="row">
          <button type="button" class="btn small primary" disabled={!!busy()} onClick={() => void go("confirm")}>
            Accept the remote
          </button>
          <button type="button" class="btn small" disabled={!!busy()} onClick={() => void go("decline")}>
            Decline
          </button>
          <Show when={busy()}>
            <IconSpinner size={14} />
          </Show>
        </div>
        <Show when={error()}>
          <ErrorNotice error={error()} />
        </Show>
      </div>
    </section>
  );
}

/** The credential of a remote: written here and never shown again (the daemon keeps it, the plugin never has it). */
function CredentialDialog(p: { env: string; remote: GossipRemote; onClose: () => void }) {
  const refresh = useRefreshGossip();
  const [kind, setKind] = createSignal<"basic" | "bearer">(p.remote.credential.kind === "bearer" ? "bearer" : "basic");
  const [user, setUser] = createSignal(p.remote.credential.user ?? "");
  const [secret, setSecret] = createSignal("");
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const [removing, setRemoving] = createSignal(false);

  async function save(e: Event) {
    e.preventDefault();
    setBusy(true);
    setError(undefined);
    try {
      await setGossipCredential(p.env, p.remote.name, {
        kind: kind(),
        ...(kind() === "basic" && user().trim() ? { user: user().trim() } : {}),
        secret: secret(),
      });
      notify(`Saved the credential of ${plain(p.remote.name)}.`);
      void refresh(p.env);
      p.onClose();
    } catch (err) {
      setError(err);
    } finally {
      setSecret("");
      setBusy(false);
    }
  }
  async function clear() {
    setRemoving(true);
    setError(undefined);
    try {
      await deleteGossipCredential(p.env, p.remote.name);
      notify(`Removed the credential of ${plain(p.remote.name)}.`);
      void refresh(p.env);
      p.onClose();
    } catch (err) {
      setError(err);
    } finally {
      setRemoving(false);
    }
  }
  return (
    <Modal
      open
      onClose={p.onClose}
      title={`Credential of ${plain(p.remote.name)}`}
      description={
        <p class="hint">
          What the daemon sends to <span class="mono">{hostOf(plain(p.remote.url))}</span> when it pushes. It is kept by
          the daemon, never shown again, and never given to the plugin, a machine or an AI agent. Now:{" "}
          <span data-testid="gossip-credential-now">{credentialWords(p.remote)}</span>.
        </p>
      }
    >
      <form class="stack" onSubmit={save} aria-label="Set the credential" data-testid="gossip-credential-form">
        <div class="field">
          <label for="gc-kind">Kind</label>
          <select
            id="gc-kind"
            class="select"
            value={kind()}
            onChange={(e) => setKind(e.currentTarget.value as "basic" | "bearer")}
          >
            <option value="basic">A user name and a token (basic)</option>
            <option value="bearer">A bearer token</option>
          </select>
        </div>
        <Show when={kind() === "basic"}>
          <div class="field">
            <label for="gc-user">User name</label>
            <input
              id="gc-user"
              class="input mono"
              autocomplete="off"
              spellcheck={false}
              placeholder="git"
              value={user()}
              onInput={(e) => setUser(e.currentTarget.value)}
            />
            <span class="hint">GitHub takes any name with a token as the password.</span>
          </div>
        </Show>
        <div class="field">
          <label for="gc-secret">{kind() === "basic" ? "Token or password" : "Token"}</label>
          <input
            id="gc-secret"
            class="input mono"
            type="password"
            required
            autocomplete="new-password"
            spellcheck={false}
            value={secret()}
            aria-invalid={fieldError(error(), "/secret") ? "true" : undefined}
            onInput={(e) => setSecret(e.currentTarget.value)}
          />
          <Show when={fieldError(error(), "/secret")}>
            <span class="field-error">{fieldError(error(), "/secret")}</span>
          </Show>
        </div>
        <Show when={error()}>
          <ErrorNotice error={error()} inline />
        </Show>
        <Show when={p.remote.credential.set}>
          <button type="button" class="btn small danger" disabled={removing() || busy()} onClick={() => void clear()}>
            {removing() ? "Removing..." : "Remove the credential"}
          </button>
        </Show>
        <DialogFoot onCancel={p.onClose} submit="Save the credential" busyWord="Saving..." busy={busy()} />
      </form>
    </Modal>
  );
}

// ---- the remote's form: address, fetching, committer and the rules --------------------------------------------------------------------

const FIELD_PATH: Partial<Record<keyof RuleDraft, string>> = {
  commits: "where/commits",
  files: "where/files",
  bytes: "where/bytes",
  ff: "where/ff",
};
const apiField = (f: keyof RuleDraft) => FIELD_PATH[f] ?? f;

/** What the daemon said of a field of a rule (`/push/2/sign`), when it did. */
const ruleError = (e: unknown, i: number, f: keyof RuleDraft) => fieldError(e, `/push/${i}/${apiField(f)}`);
const ruleErrors = (e: unknown, i: number) =>
  e instanceof ApiError ? e.fields.filter((f) => f.pointer.startsWith(`/push/${i}`)) : [];

function RemoteForm(p: { env: string; machines: string[]; remote?: GossipRemote; onDone: () => void }) {
  const refresh = useRefreshGossip();
  const editing = () => p.remote !== undefined;
  const [name, setName] = createSignal("");
  const [url, setUrl] = createSignal(p.remote?.url ?? "");
  const [auto, setAuto] = createSignal(p.remote?.fetch.enabled ?? false);
  const [every, setEvery] = createSignal(String(Math.round((p.remote?.fetch.every_seconds ?? 3600) / 60)));
  const [cName, setCName] = createSignal(p.remote?.committer?.name ?? "");
  const [cEmail, setCEmail] = createSignal(p.remote?.committer?.email ?? "");
  const [rules, setRules] = createSignal<RuleDraft[]>((p.remote?.push ?? []).map(draftOf));
  const [local, setLocal] = createSignal<{ rule?: number; field: string; reason: string }>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);

  const patch = (i: number, k: keyof RuleDraft, v: string | boolean) => {
    setRules((l) => l.map((r, j) => (j === i ? { ...r, [k]: v } : r)));
    setLocal(undefined);
  };
  const move = (i: number, d: -1 | 1) =>
    setRules((l) => {
      const j = i + d;
      if (j < 0 || j >= l.length) return l;
      const c = [...l];
      [c[i], c[j]] = [c[j]!, c[i]!];
      return c;
    });

  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    setLocal(undefined);
    const push: GossipPushRule[] = [];
    for (const [i, d] of rules().entries()) {
      const r = ruleOf(d);
      if ("problem" in r) return setLocal({ rule: i, field: r.problem.field, reason: r.problem.reason });
      push.push(r.rule);
    }
    const signs = push.some((r) => r.action === "allow" || (r.sign && r.sign !== "none"));
    const hasName = cName().trim() !== "" || cEmail().trim() !== "";
    if (signs && !hasName)
      return setLocal({ field: "committer", reason: "Rules that sign commits need the committer's name and address." });
    if (hasName && (!cName().trim() || !cEmail().includes("@")))
      return setLocal({ field: "committer", reason: "A name, and an address with an @." });
    const mins = Number(every());
    if (auto() && !(Number.isInteger(mins) && mins >= 5 && mins <= 10080))
      return setLocal({ field: "every", reason: "A whole number of minutes from 5 to 10080." });
    const body = {
      url: url().trim(),
      fetch: auto() ? { enabled: true, every_seconds: mins * 60 } : { enabled: false },
      push,
      ...(hasName ? { committer: { name: cName().trim(), email: cEmail().trim() } } : {}),
    };
    setBusy(true);
    try {
      if (p.remote) await setGossipRemote(p.env, p.remote.name, body);
      else await addGossipRemote(p.env, { name: name().trim(), ...body } as GossipRemoteSpec);
      void refresh(p.env);
      notify(editing() ? `Saved ${plain(p.remote!.name)}.` : `Added the remote ${name().trim()}.`);
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  const at = (field: string, ...pointers: string[]) =>
    (local() && local()!.rule === undefined && local()!.field === field ? local()!.reason : undefined) ??
    pointers.map((x) => fieldError(error(), x)).find(Boolean);
  const elsewhere = () => {
    const e = error();
    return e instanceof ApiError &&
      e.fields.length > 0 &&
      e.fields.every((f) => /^\/(name|url|fetch|committer|push)/.test(f.pointer))
      ? undefined
      : e;
  };
  const id = (s: string) => `gr-${editing() ? "edit" : "add"}-${s}`;

  return (
    <form
      class="stack"
      onSubmit={submit}
      noValidate
      aria-label={editing() ? "Edit the remote" : "Add a remote"}
      data-testid={editing() ? "gossip-remote-edit-form" : "gossip-remote-add-form"}
    >
      <Show when={!editing()}>
        <div class="field">
          <label for={id("name")}>Name</label>
          <input
            id={id("name")}
            class="input mono"
            required
            autocomplete="off"
            spellcheck={false}
            pattern={REMOTE_NAME}
            value={name()}
            aria-invalid={at("name", "/name") ? "true" : undefined}
            aria-describedby={id("name-hint")}
            onInput={(e) => setName(e.currentTarget.value)}
          />
          <Show
            when={at("name", "/name")}
            fallback={
              <span id={id("name-hint")} class="hint">
                {NAME_HINT.replace("63", "32").replace(", dots", "")}
              </span>
            }
          >
            <span id={id("name-hint")} class="field-error">
              {at("name", "/name")}
            </span>
          </Show>
        </div>
      </Show>
      <div class="field">
        <label for={id("url")}>Address</label>
        <input
          id={id("url")}
          class="input mono"
          required
          autocomplete="off"
          spellcheck={false}
          placeholder="https://git.example.org/team/project.git"
          value={url()}
          aria-invalid={at("url", "/url") ? "true" : undefined}
          aria-describedby={id("url-hint")}
          onInput={(e) => setUrl(e.currentTarget.value)}
        />
        <Show
          when={at("url", "/url")}
          fallback={
            <span id={id("url-hint")} class="hint">
              <span class="mono">https://name/path</span>: no user name or password in it (the credential is set apart),
              and not a computer of this network.
            </span>
          }
        >
          <span id={id("url-hint")} class="field-error">
            {at("url", "/url")}
          </span>
        </Show>
      </div>
      <div class="row row-end">
        <label class="check">
          <input type="checkbox" checked={auto()} onChange={(e) => setAuto(e.currentTarget.checked)} />
          <span>Fetch by itself</span>
        </label>
        <Show when={auto()}>
          <div class="field">
            <label for={id("every")}>Every (minutes)</label>
            <input
              id={id("every")}
              class="input"
              inputmode="numeric"
              value={every()}
              aria-invalid={at("every", "/fetch/every_seconds") ? "true" : undefined}
              onInput={(e) => setEvery(e.currentTarget.value)}
            />
          </div>
        </Show>
      </div>
      <Show when={at("every", "/fetch/every_seconds")}>
        <span class="field-error">{at("every", "/fetch/every_seconds")}</span>
      </Show>
      <fieldset class="stack" aria-describedby={id("committer-hint")}>
        <legend class="section-title">Who the commits go out as</legend>
        <span id={id("committer-hint")} class="hint">
          A push that is signed is made again with this committer (the authors, messages and order stay). Needed by any
          rule that signs.
        </span>
        <div class="row">
          <div class="field grow">
            <label for={id("cname")}>Name</label>
            <input
              id={id("cname")}
              class="input"
              autocomplete="off"
              value={cName()}
              onInput={(e) => setCName(e.currentTarget.value)}
            />
          </div>
          <div class="field grow">
            <label for={id("cemail")}>Address</label>
            <input
              id={id("cemail")}
              class="input mono"
              autocomplete="off"
              value={cEmail()}
              onInput={(e) => setCEmail(e.currentTarget.value)}
            />
          </div>
        </div>
        <Show when={at("committer", "/committer", "/committer/name", "/committer/email")}>
          <span class="field-error">{at("committer", "/committer", "/committer/name", "/committer/email")}</span>
        </Show>
      </fieldset>
      <fieldset class="stack" data-testid="gossip-rules">
        <legend class="section-title">Push rules</legend>
        <span class="hint">
          The first rule that matches decides. A push that no rule matches asks you; so does a push to a protected
          branch, one with something that looks like a secret, and every force push.
        </span>
        {/* By place, not by object: a rule that is typed in is a new object at each key, and must keep its focus and its open disclosure. */}
        <Index each={rules()}>
          {(d, i) => (
            <RuleEditor
              draft={d()}
              index={i}
              last={i === rules().length - 1}
              machines={p.machines}
              local={local()?.rule === i ? local() : undefined}
              error={error()}
              onPatch={(k, v) => patch(i, k, v)}
              onMove={(dir) => move(i, dir)}
              onRemove={() => setRules((l) => l.filter((_, j) => j !== i))}
            />
          )}
        </Index>
        <div>
          <button
            type="button"
            class="btn small"
            data-testid="gossip-rule-add"
            disabled={rules().length >= 64}
            onClick={() => setRules((l) => [...l, emptyRule()])}
          >
            Add a rule
          </button>
        </div>
      </fieldset>
      <Show when={editing()}>
        <PolicyTry env={p.env} remote={p.remote!.name} machines={p.machines} />
      </Show>
      <Show when={elsewhere()}>
        <ErrorNotice error={elsewhere()} inline />
      </Show>
      <DialogFoot
        onCancel={p.onDone}
        submit={editing() ? "Save" : "Add the remote"}
        busyWord={editing() ? "Saving..." : "Adding..."}
        busy={busy()}
      />
    </form>
  );
}

/** One rule, as a disclosure: the line that says what it does, and the fields. */
function RuleEditor(p: {
  draft: RuleDraft;
  index: number;
  last: boolean;
  machines: string[];
  local?: { field: string; reason: string };
  error: unknown;
  onPatch: (k: keyof RuleDraft, v: string | boolean) => void;
  onMove: (d: -1 | 1) => void;
  onRemove: () => void;
}) {
  const d = () => p.draft;
  const n = () => p.index + 1;
  // A rule that was just added opens; one that is already there is closed, so that what is typed does not fold it.
  const startOpen = JSON.stringify(p.draft) === JSON.stringify(emptyRule());
  const at = (f: keyof RuleDraft) =>
    (p.local?.field === f ? p.local.reason : undefined) ?? ruleError(p.error, p.index, f);
  const summary = () => {
    const r = ruleOf(d());
    return "rule" in r ? ruleLine(r.rule) : `Rule ${n()}`;
  };
  const f = (s: string) => `gr-rule-${p.index}-${s}`;
  const text = (k: "from" | "machine" | "label" | "to" | "key", label: string, hint?: string, mono = true) => (
    <div class="field">
      <label for={f(k)}>{label}</label>
      <input
        id={f(k)}
        class={`input${mono ? " mono" : ""}`}
        autocomplete="off"
        spellcheck={false}
        value={d()[k]}
        aria-invalid={at(k) ? "true" : undefined}
        aria-describedby={at(k) ? f(`${k}-error`) : hint ? f(`${k}-hint`) : undefined}
        onInput={(e) => p.onPatch(k, e.currentTarget.value)}
      />
      <Show
        when={at(k)}
        fallback={
          <Show when={hint}>
            <span id={f(`${k}-hint`)} class="hint">
              {hint}
            </span>
          </Show>
        }
      >
        <span id={f(`${k}-error`)} class="field-error">
          {at(k)}
        </span>
      </Show>
    </div>
  );
  const num = (k: "commits" | "files" | "bytes" | "rate", label: string) => (
    <div class="field">
      <label for={f(k)}>{label}</label>
      <input
        id={f(k)}
        class="input"
        inputmode="numeric"
        value={d()[k]}
        aria-invalid={at(k) ? "true" : undefined}
        aria-describedby={at(k) ? f(`${k}-error`) : undefined}
        onInput={(e) => p.onPatch(k, e.currentTarget.value)}
      />
      <Show when={at(k)}>
        <span id={f(`${k}-error`)} class="field-error">
          {at(k)}
        </span>
      </Show>
    </div>
  );
  const pick = (
    k: "kind" | "action" | "protected" | "sign" | "override",
    label: string,
    options: [string, string][],
  ) => (
    <div class="field">
      <label for={f(k)}>{label}</label>
      <select id={f(k)} class="select" value={d()[k]} onChange={(e) => p.onPatch(k, e.currentTarget.value)}>
        <For each={options}>{([v, t]) => <option value={v}>{t}</option>}</For>
      </select>
      <Show when={at(k)}>
        <span class="field-error">{at(k)}</span>
      </Show>
    </div>
  );
  return (
    <details
      class="disclosure"
      open={startOpen || !!p.local || ruleErrors(p.error, p.index).length > 0}
      data-testid="gossip-rule"
      data-index={p.index}
    >
      <summary>
        <span class="mono">{n()}.</span> {plain(summary())}
      </summary>
      <div class="stack">
        <div class="row">
          {text("machine", "Machine", "A glob over the machine's name.")}
          {text(
            "label",
            "Machine label",
            "Not used yet: the policy does not know a machine's labels, so a rule with one matches nothing.",
          )}
        </div>
        {text("from", "From (machine/branch)", GLOB_HINT)}
        {text("to", "To (the remote's branch)", "A glob. Empty: any branch.")}
        <div class="row">
          {pick("kind", "What", [
            ["", "Anything"],
            ["commits", "Commits"],
            ["snapshot", "A snapshot"],
            ["notes", "The notes"],
          ])}
          {pick("action", "Then", [
            ["allow", "Let it go without asking"],
            ["ask", "Ask me"],
            ["deny", "Refuse it"],
          ])}
        </div>
        <div class="row">
          {num("commits", "Up to this many commits")}
          {num("files", "Up to this many files")}
          {num("bytes", "Up to this many bytes")}
        </div>
        <label class="check">
          <input type="checkbox" checked={d().ff} onChange={(e) => p.onPatch("ff", e.currentTarget.checked)} />
          <span>Only a fast-forward</span>
        </label>
        <Show when={d().action === "allow"}>
          <span class="hint">
            A rule that lets a push go without asking says how the commits are signed. A push to a protected branch
            still asks unless you say below.
          </span>
        </Show>
        <div class="row">
          {pick("sign", "Sign", [
            ["", "Not set"],
            ["resign", "Make each commit again, signed"],
            ["squash", "One commit, signed"],
            ["none", "As they are, unsigned"],
          ])}
          {pick("protected", "A protected branch", [
            ["", "Ask (the default)"],
            ["ask", "Ask"],
            ["allow", "Let it go"],
          ])}
          {pick("override", "At the card", [
            ["", "Cannot change the signing"],
            ["never", "Cannot change the signing"],
            ["allowed", "I may choose how to sign"],
          ])}
        </div>
        <div class="row">
          {text("key", "Key (fingerprint)", "The SSH key that signs. Empty: the daemon's first Ed25519 key.")}
          {num("rate", "Without asking, at most this many an hour")}
        </div>
        <div class="row">
          <button type="button" class="btn small" disabled={p.index === 0} onClick={() => p.onMove(-1)}>
            Move up<span class="sr-only"> rule {n()}</span>
          </button>
          <button type="button" class="btn small" disabled={p.last} onClick={() => p.onMove(1)}>
            Move down<span class="sr-only"> rule {n()}</span>
          </button>
          <button type="button" class="btn small danger" onClick={p.onRemove}>
            Remove this rule<span class="sr-only"> {n()}</span>
          </button>
        </div>
      </div>
    </details>
  );
}

/** Asks the daemon what the remote's saved rules say of a push: nothing is sent. */
function PolicyTry(p: { env: string; remote: string; machines: string[] }) {
  const [machine, setMachine] = createSignal(p.machines[0] ?? "");
  const [ref, setRef] = createSignal("refs/heads/feature");
  const [to, setTo] = createSignal("refs/heads/wei/feature");
  const [answer, setAnswer] = createSignal<GossipPolicyDecision>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  async function ask() {
    setBusy(true);
    setError(undefined);
    try {
      setAnswer(await evaluateGossipPolicy(p.env, p.remote, { machine: machine(), ref: ref(), to: to() }));
    } catch (e) {
      setAnswer(undefined);
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <details class="disclosure" data-testid="gossip-policy-try">
      <summary>Try a push against the saved rules</summary>
      <div class="stack">
        <span class="hint">Nothing is pushed. Save the rules first: this asks about the ones the daemon has.</span>
        <div class="row">
          <div class="field">
            <label for="gp-try-machine">Machine</label>
            <select
              id="gp-try-machine"
              class="select"
              value={machine()}
              onChange={(e) => setMachine(e.currentTarget.value)}
            >
              <For each={p.machines}>{(m) => <option value={m}>{plain(m)}</option>}</For>
            </select>
          </div>
          <div class="field grow">
            <label for="gp-try-ref">Its ref</label>
            <input id="gp-try-ref" class="input mono" value={ref()} onInput={(e) => setRef(e.currentTarget.value)} />
          </div>
          <div class="field grow">
            <label for="gp-try-to">Goes to</label>
            <input id="gp-try-to" class="input mono" value={to()} onInput={(e) => setTo(e.currentTarget.value)} />
          </div>
        </div>
        <div class="row">
          <button type="button" class="btn small" disabled={busy() || !machine()} onClick={() => void ask()}>
            {busy() ? "Asking..." : "Ask"}
          </button>
        </div>
        <Show when={answer()}>
          {(a) => (
            <Notice
              tone={a().action === "deny" ? "bad" : a().action === "allow" ? "ok" : "info"}
              role="status"
              label="What the rules say"
              testid="gossip-policy-answer"
            >
              <strong>
                {a().action === "allow"
                  ? "It goes without asking"
                  : a().action === "ask"
                    ? "It asks you"
                    : "It is refused"}
                .
              </strong>{" "}
              {plain(a().reason)}
            </Notice>
          )}
        </Show>
        <Show when={error()}>
          <ErrorNotice error={error()} />
        </Show>
      </div>
    </details>
  );
}
