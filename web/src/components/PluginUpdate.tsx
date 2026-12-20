import { createEffect, createMemo, createSignal, createUniqueId, For, on, Show } from "solid-js";
import { ApiError, describeError } from "../api/client";
import {
  declinePlugin,
  discardPluginUpdate,
  rollbackPlugin,
  setPluginSettings,
  updatePlugin,
  useRefreshPackages,
  useRefreshPlugins,
} from "../api/plugins";
import type { Plugin, PluginProposalPackage, PluginSetting } from "../api/types";
import { plain } from "../lib/egress";
import {
  acceptRequest,
  blockLabel,
  canAcceptUpdate,
  configToSend,
  DIFF_CHANGE_TEXT,
  diffInOrder,
  diffMarks,
  PROPOSAL_STATE_TEXT,
  PROPOSAL_STATE_TONE,
  proposalStateWords,
  publisherClaim,
  publisherText,
  reviewSentences,
  settingBounds,
  settingDefaultText,
  settingDefs,
  settingProblems,
  settingsOf,
  typedNameOk,
  updateNeedsMachines,
  wideningCount,
  type MachinesChoice,
} from "../lib/plugins";
import { toast } from "../lib/toasts";
import { ConfirmDialog, ErrorNotice } from "./Modal";
import { MachinesChooser, SignerLine } from "./PluginPackages";
import { ReasonButton } from "./Reason";
import { Badge, Notice } from "./ui";

const notify = (text: string) => toast({ kind: "success", text });

// ---- An update that is staged ---------------------------------------------------------------------------------------------------------------

/**
 * The package staged beside the one a third-party plugin runs. The plugin keeps running what was accepted; this card shows what the update
 * changes, the lines that give it more first and each marked in words ("More access", "Elevated"), what is refused unless the person says it is
 * meant (a lower version, another publisher: one box each), the plugin's name to type when an elevated permission is added, and the machines when
 * the update serves machines and the plugin did not. "Accept the update" says back the hash of the update that is shown; the data is kept.
 */
export function UpdateCard(p: { env: string; plugin: Plugin }) {
  const uid = createUniqueId();
  const refresh = useRefreshPlugins();
  const refreshPackages = useRefreshPackages();
  const [ticked, setTicked] = createSignal<Record<string, boolean>>({});
  const [typed, setTyped] = createSignal("");
  const [choice, setChoice] = createSignal<MachinesChoice>();
  const [busy, setBusy] = createSignal<"accept" | "discard">();
  const [error, setError] = createSignal<unknown>();
  const u = () => p.plugin.update!;
  // Another package staged in its place is another update: what was ticked or typed for the first is forgotten.
  createEffect(
    on(
      () => p.plugin.update?.hash,
      () => {
        setTicked({});
        setTyped("");
        setChoice(undefined);
        setError(undefined);
      },
      { defer: true },
    ),
  );
  const lines = () => diffInOrder(u().diff);
  const more = () => wideningCount(u().diff);
  const ok = () =>
    canAcceptUpdate({
      update: u(),
      plugin: p.plugin,
      ticked: ticked(),
      typed: typed(),
      choice: choice(),
      busy: !!busy(),
    });
  const reason = () => {
    if (busy()) return "Working...";
    if (u().blocked.some((b) => !ticked()[b.override])) return "Tick the boxes that say what you mean first.";
    if (u().elevated && !typedNameOk(typed(), p.plugin.name)) return `Type the plugin's name, ${p.plugin.name}, first.`;
    if (updateNeedsMachines(u(), p.plugin) && !ok()) return "Choose the machines first.";
    return undefined;
  };
  const running = () => plain(p.plugin.source?.version) || "none stated";
  const next = () => plain(u().version) || "none stated";
  const name = () => plain(p.plugin.name);
  const notes = createMemo(() => reviewSentences(u().review));

  async function accept() {
    if (!ok()) return;
    setBusy("accept");
    setError(undefined);
    try {
      await updatePlugin(
        p.env,
        p.plugin.name,
        acceptRequest({
          update: u(),
          plugin: p.plugin,
          ticked: ticked(),
          choice: choice(),
        }),
      );
      notify(`${name()} is now version ${next()}. Its data was kept.`);
      void refresh(p.env);
      void refreshPackages();
    } catch (e) {
      setError(e);
    } finally {
      setBusy(undefined);
    }
  }
  async function discard() {
    setBusy("discard");
    setError(undefined);
    try {
      await discardPluginUpdate(p.env, p.plugin.name);
      notify(`The update of ${name()} was discarded. It runs version ${running()} as before.`);
      void refresh(p.env);
      void refreshPackages();
    } catch (e) {
      setError(e);
    } finally {
      setBusy(undefined);
    }
  }

  return (
    <section
      class="well stack"
      aria-labelledby={`${uid}-title`}
      data-testid="plugin-update"
      data-widens={u().widens ? "true" : "false"}
    >
      <div class="row">
        <h4 id={`${uid}-title`} class="section-title">
          Update available
        </h4>
        <Show when={u().widens}>
          <Badge tone="warn" data-testid="plugin-update-widens">
            Asks for more access
          </Badge>
        </Show>
        <Show when={u().elevated}>
          <Badge tone="bad" data-testid="plugin-update-elevated">
            Elevated
          </Badge>
        </Show>
      </div>
      <dl class="kv dense" aria-label="The two versions">
        <dt>Running now</dt>
        <dd data-testid="update-running">
          <span class="mono">{running()}</span> <span class="muted">(claimed)</span>,{" "}
          {publisherClaim({ publisher: p.plugin.source?.publisher })}
        </dd>
        <dt>Signed (running now)</dt>
        <dd data-testid="update-running-signer">
          <SignerLine signature={p.plugin.source?.signature} testid="update-running-signature" />
        </dd>
        <dt>Update</dt>
        <dd data-testid="update-next">
          <span class="mono">{next()}</span> <span class="muted">(claimed)</span>,{" "}
          {publisherClaim({ publisher: u().publisher })}
          <span class="muted mono" title={u().digest}>
            {" "}
            sha256:{u().digest.slice(0, 8)}
          </span>
        </dd>
        <dt>Signed (update)</dt>
        <dd data-testid="update-next-signer">
          <SignerLine signature={u().signature} testid="update-next-signature" />
        </dd>
      </dl>
      <p data-testid="update-keeps">
        Version {running()} keeps running, with what you accepted, until you accept this one. The plugin's data is kept
        when it changes (it is the same volume); a rollback does not roll the data back.
      </p>
      <Show when={u().widens}>
        <p class="hint" data-testid="update-widens-note">
          {more()} {more() === 1 ? "change gives" : "changes give"} the plugin more access than you accepted. They are
          first in the list and marked.
        </p>
      </Show>
      <ul class="plain-list" aria-label="What the update changes" data-testid="update-diff">
        <For each={lines()}>
          {(l) => (
            <li
              data-testid="update-diff-line"
              data-field={l.field}
              data-change={l.change}
              data-widens={l.widens ? "true" : "false"}
            >
              <span class="row tight">
                <Show when={l.change !== "same"}>
                  <Badge data-testid="update-diff-change">{DIFF_CHANGE_TEXT[l.change] ?? plain(l.change)}</Badge>
                </Show>
                <For each={diffMarks(l)}>
                  {(m) => (
                    <Badge tone={m.tone} data-testid={`update-diff-${m.id}`}>
                      {m.text}
                    </Badge>
                  )}
                </For>
                <span class="mono muted">{plain(l.field)}</span>
              </span>
              <div>{plain(l.summary)}</div>
            </li>
          )}
        </For>
      </ul>
      <Show when={u().dropped_settings.length}>
        <div class="stack" data-testid="update-dropped-settings">
          <p>
            Accepting this update drops {u().dropped_settings.length === 1 ? "a setting" : "settings"} you set: the new
            version does not declare {u().dropped_settings.length === 1 ? "it" : "them"}, or the value no longer fits.
            The plugin gets the default instead. The values are not shown here.
          </p>
          <ul class="plain-list" aria-label="Settings the update drops">
            <For each={u().dropped_settings}>
              {(n) => (
                <li class="mono" data-testid="update-dropped-setting">
                  {plain(n)}
                </li>
              )}
            </For>
          </ul>
        </div>
      </Show>
      <Show when={notes().length}>
        <details class="disclosure">
          <summary>What the daemon says of the update</summary>
          <For each={notes()}>{(s) => <p data-testid="update-sentence">{s}</p>}</For>
        </details>
      </Show>
      <Show when={u().blocked.length}>
        <fieldset class="stack" data-testid="update-blocked" aria-describedby={`${uid}-blocked-note`}>
          <legend class="section-title">The daemon refuses unless you say it is meant</legend>
          <p class="hint" id={`${uid}-blocked-note`}>
            Each of these is refused until its box is ticked.
          </p>
          <For each={u().blocked}>
            {(b) => (
              <label class="check" data-testid={`update-block-${b.override}`} data-code={b.code}>
                <input
                  type="checkbox"
                  checked={ticked()[b.override] === true}
                  onChange={(e) =>
                    setTicked({
                      ...ticked(),
                      [b.override]: e.currentTarget.checked,
                    })
                  }
                />
                <span>
                  {blockLabel(b)}
                  <span class="why">{plain(b.reason)}</span>
                </span>
              </label>
            )}
          </For>
        </fieldset>
      </Show>
      <Show when={updateNeedsMachines(u(), p.plugin)}>
        <MachinesChooser env={p.env} choice={choice()} onChoose={setChoice} testid="update-machines" />
      </Show>
      <Show when={u().elevated}>
        <div class="field" data-testid="update-typed">
          <label for={`${uid}-typed`}>
            This update asks for an elevated permission. Type <span class="mono">{name()}</span> to accept it
          </label>
          <input
            id={`${uid}-typed`}
            class="input mono"
            autocomplete="off"
            autocapitalize="off"
            spellcheck={false}
            value={typed()}
            data-testid="update-typed-name"
            onInput={(e) => setTyped(e.currentTarget.value)}
          />
        </div>
      </Show>
      <Show when={error()}>{(e) => <UpdateError error={e()} />}</Show>
      <div class="row">
        <ReasonButton
          class="small primary"
          enabled={ok()}
          reason={reason()}
          visible
          data-testid="update-accept"
          onClick={() => void accept()}
        >
          {busy() === "accept" ? "Updating..." : "Accept the update"}
          <span class="sr-only">
            {" "}
            of {name()} to version {next()}
          </span>
        </ReasonButton>
        <button
          type="button"
          class="btn small"
          disabled={!!busy()}
          data-testid="update-discard"
          onClick={() => void discard()}
        >
          {busy() === "discard" ? "Discarding..." : "Discard update"}
          <span class="sr-only"> of {name()}</span>
        </button>
      </div>
    </section>
  );
}

/** The daemon's refusal of an update, with the field it names; a hash that no longer matches says the update changed and has to be read again. */
function UpdateError(p: { error: unknown }) {
  const stale = () => p.error instanceof ApiError && p.error.fields.some((f) => f.pointer === "/accept");
  return (
    <>
      <ErrorNotice error={p.error} />
      <Show when={stale()}>
        <p class="hint" data-testid="update-stale">
          The update changed since it was shown. Read it again before you accept.
        </p>
      </Show>
    </>
  );
}

// ---- Rollback ----------------------------------------------------------------------------------------------------------------------------------

/**
 * "Roll back to version X": the plugin goes back to the package it ran before its last update, which the person accepted then, so there is no new
 * review. The data is not rolled back, which an older version may or may not read, and a staged update is dropped. A confirmation says so.
 */
export function RollbackButton(p: { env: string; plugin: Plugin }) {
  const refresh = useRefreshPlugins();
  const refreshPackages = useRefreshPackages();
  const [open, setOpen] = createSignal(false);
  const prev = () => p.plugin.previous;
  const version = () => plain(prev()?.version) || "none stated";
  const name = () => plain(p.plugin.name);
  return (
    <Show when={prev()}>
      <button type="button" class="btn" data-testid="plugin-rollback" onClick={() => setOpen(true)}>
        Roll back to version {version()}...
        <span class="sr-only"> of {name()}</span>
      </button>
      <ConfirmDialog
        open={open()}
        onClose={() => setOpen(false)}
        title={`Roll back ${name()} to version ${version()}?`}
        confirmLabel="Roll back"
        busyWord="Rolling back..."
        onConfirm={async () => {
          await rollbackPlugin(p.env, p.plugin.name);
          notify(`${name()} is back at version ${version()}. Its data was not rolled back.`);
          void refresh(p.env);
          void refreshPackages();
        }}
      >
        <p data-testid="rollback-words">
          The plugin goes back to version <span class="mono">{version()}</span> (
          {publisherClaim({ publisher: prev()?.publisher })},{" "}
          <span class="mono">sha256:{prev()?.digest.slice(0, 8)}</span>
          ), which you accepted before, so there is no new review. It restarts. An update that is staged is dropped.{" "}
          <strong>Its data is not rolled back:</strong> the newer version may have written what the older one can't
          read.
        </p>
      </ConfirmDialog>
    </Show>
  );
}

// ---- Settings --------------------------------------------------------------------------------------------------------------------------------

/** A field of the form: one setting, by its type. Every word the publisher wrote (title, description) is text. */
function SettingField(p: {
  def: PluginSetting;
  value: string;
  onValue: (v: string) => void;
  /** The daemon's refusal of this setting, if there is one, and the web UI's own early check. */
  refused?: string;
  early?: string;
  disabled?: boolean;
}) {
  const uid = createUniqueId();
  const d = () => p.def;
  const title = () => plain(d().title) || plain(d().name);
  const problem = () => p.refused ?? p.early;
  const help = () => [settingBounds(d()), `Default: ${settingDefaultText(d())}.`].filter(Boolean).join(" ");
  const describedBy = () => `${uid}-help${problem() ? ` ${uid}-err` : ""}`;
  const input = () => {
    switch (d().type) {
      case "int":
        return (
          <input
            id={`${uid}-in`}
            class="input mono"
            type="number"
            inputmode="numeric"
            step="1"
            min={d().min}
            max={d().max}
            value={p.value}
            disabled={p.disabled}
            aria-invalid={problem() ? "true" : undefined}
            aria-describedby={describedBy()}
            data-testid={`setting-${d().name}`}
            onInput={(e) => p.onValue(e.currentTarget.value)}
          />
        );
      case "enum":
        return (
          <select
            id={`${uid}-in`}
            class="select"
            value={p.value}
            disabled={p.disabled}
            aria-invalid={problem() ? "true" : undefined}
            aria-describedby={describedBy()}
            data-testid={`setting-${d().name}`}
            onChange={(e) => p.onValue(e.currentTarget.value)}
          >
            <For each={d().values ?? []}>
              {(v) => (
                <option value={v} selected={v === p.value}>
                  {plain(v)}
                </option>
              )}
            </For>
          </select>
        );
      case "bool":
        return (
          <input
            id={`${uid}-in`}
            type="checkbox"
            checked={p.value === "true"}
            disabled={p.disabled}
            aria-invalid={problem() ? "true" : undefined}
            aria-describedby={describedBy()}
            data-testid={`setting-${d().name}`}
            onChange={(e) => p.onValue(e.currentTarget.checked ? "true" : "false")}
          />
        );
      default:
        return (
          <input
            id={`${uid}-in`}
            class="input"
            type="text"
            maxLength={d().max_length}
            autocomplete="off"
            spellcheck={false}
            value={p.value}
            disabled={p.disabled}
            aria-invalid={problem() ? "true" : undefined}
            aria-describedby={describedBy()}
            data-testid={`setting-${d().name}`}
            onInput={(e) => p.onValue(e.currentTarget.value)}
          />
        );
    }
  };
  return (
    <div class="field" data-testid={`setting-field-${d().name}`} data-type={d().type}>
      <Show
        when={d().type === "bool"}
        fallback={
          <>
            <label for={`${uid}-in`}>{title()}</label>
            {input()}
          </>
        }
      >
        <label class="check" for={`${uid}-in`}>
          {input()}
          <span class="label">{title()}</span>
        </label>
      </Show>
      <span class="hint" id={`${uid}-help`}>
        <Show when={d().description}>
          <span data-testid={`setting-${d().name}-description`}>{publisherText(d().description)} </span>
        </Show>
        <span class="mono">{plain(d().name)}</span>. {help()}
      </span>
      <Show when={problem()}>
        <span
          class="field-error"
          id={`${uid}-err`}
          data-testid={`setting-${d().name}-error`}
          data-source={p.refused ? "daemon" : "early"}
        >
          {problem()}
        </span>
      </Show>
    </div>
  );
}

/**
 * The settings a third-party plugin declares in its manifest, as a form: a number for an int (with its bounds), a text field with its length limit,
 * a box for a bool, a list for an enum; the title is the label, the description the help, the default said. The daemon is the authority: its
 * refusal of a value is shown on that field (it names `/config/<name>`). Saving restarts the plugin; "Reset to defaults" sends no value at all.
 */
export function SettingsForm(p: { env: string; plugin: Plugin }) {
  const uid = createUniqueId();
  const refresh = useRefreshPlugins();
  const defs = () => settingDefs(p.plugin);
  const saved = createMemo(() => JSON.stringify(settingsOf(p.plugin)));
  const [values, setValues] = createSignal<Record<string, string>>(settingsOf(p.plugin));
  const [busy, setBusy] = createSignal<"save" | "reset">();
  const [error, setError] = createSignal<unknown>();
  const [refused, setRefused] = createSignal<Record<string, string>>({});
  // What the daemon holds changed (saved here, or by the command line): the form shows it. An edit that is not saved stays while it does not.
  createEffect(
    on(
      saved,
      () => {
        setValues(settingsOf(p.plugin));
        setRefused({});
      },
      { defer: true },
    ),
  );
  const dirty = () => JSON.stringify(values()) !== saved();
  const atDefaults = () => Object.keys(p.plugin.config ?? {}).length === 0;
  const early = createMemo(() => settingProblems(defs(), values()));

  function set(name: string, v: string) {
    setValues({ ...values(), [name]: v });
    if (refused()[name] !== undefined) {
      const r = { ...refused() };
      delete r[name];
      setRefused(r);
    }
  }
  /** Sends `config`; the refusals that name a setting go to its field and the rest to a notice. */
  async function send(config: Record<string, string>, how: "save" | "reset") {
    setBusy(how);
    setError(undefined);
    setRefused({});
    try {
      await setPluginSettings(p.env, p.plugin.name, config);
      notify(
        how === "reset"
          ? `${plain(p.plugin.name)}: settings are back at their defaults; the plugin restarts`
          : `${plain(p.plugin.name)}: settings saved; the plugin restarts`,
      );
      void refresh(p.env);
    } catch (e) {
      const names = new Set(defs().map((d) => d.name));
      const mine: Record<string, string> = {};
      if (e instanceof ApiError)
        for (const f of e.fields) {
          const n = f.pointer.startsWith("/config/") ? f.pointer.slice("/config/".length) : undefined;
          if (n !== undefined && names.has(n)) mine[n] = f.reason;
        }
      setRefused(mine);
      // A refusal that is wholly the fields' is on the fields (and the notice says how many); another is shown as it is.
      if (Object.keys(mine).length === 0) setError(e);
    } finally {
      setBusy(undefined);
    }
  }
  const save = (e: Event) => {
    e.preventDefault();
    if (busy()) return;
    void send(configToSend(defs(), values()), "save");
  };
  const reset = () => {
    setValues(Object.fromEntries(defs().map((d) => [d.name, d.default])));
    void send({}, "reset");
  };
  return (
    <section class="stack" aria-labelledby={`${uid}-title`} data-testid="plugin-settings">
      <h4 id={`${uid}-title`} class="section-title">
        Settings
      </h4>
      <form class="stack" noValidate onSubmit={save} aria-label={`Settings of ${plain(p.plugin.name)}`}>
        <For each={defs().map((d) => d.name)}>
          {(name) => (
            <Show when={defs().find((d) => d.name === name)}>
              {(d) => (
                <SettingField
                  def={d()}
                  value={values()[name] ?? d().default}
                  onValue={(v) => set(name, v)}
                  refused={refused()[name] ? `${plain(name)} ${refused()[name]}` : undefined}
                  early={dirty() && values()[name] !== settingsOf(p.plugin)[name] ? early()[name] : undefined}
                  disabled={!!busy()}
                />
              )}
            </Show>
          )}
        </For>
        <Show when={Object.keys(refused()).length > 0}>
          <Notice tone="bad" role="alert" label="Settings refused" testid="settings-refused">
            The daemon refused {Object.keys(refused()).length === 1 ? "a value" : "some values"} and changed nothing.
          </Notice>
        </Show>
        <Show when={error()}>
          {(e) => (
            <Notice tone="bad" role="alert" label="Error">
              {describeError(e())}
            </Notice>
          )}
        </Show>
        <p class="hint" data-testid="settings-restart-note">
          Saving restarts the plugin so that it reads the new values. Settings are plain text: the daemon never gives a
          plugin a secret.
        </p>
        <div class="row">
          <button type="submit" class="btn small primary" disabled={!!busy()} data-testid="settings-save">
            {busy() === "save" ? "Saving..." : "Save settings"}
          </button>
          <ReasonButton
            class="small"
            enabled={!busy() && !atDefaults()}
            reason={busy() ? "Working..." : "Every setting is at its default."}
            data-testid="settings-reset"
            onClick={reset}
          >
            {busy() === "reset" ? "Resetting..." : "Reset to defaults"}
          </ReasonButton>
        </div>
      </form>
    </section>
  );
}

// ---- A Vagrantfile that pins a package -------------------------------------------------------------------------------------------------------

/**
 * What a Vagrantfile says of a third-party package and where that stands: the digest it pins and, when it gave one, the address where the project
 * says the file may be had. Both are text: the daemon fetches nothing, and neither is a link. The explanation says what the person does.
 */
export function ProposalPackageView(p: { pin: PluginProposalPackage }) {
  const pin = () => p.pin;
  return (
    <div class="stack" data-testid="proposal-package" data-state={pin().state}>
      <div class="row">
        <Badge tone={PROPOSAL_STATE_TONE[pin().state]} data-testid="proposal-package-state">
          {PROPOSAL_STATE_TEXT[pin().state] ?? plain(pin().state)}
        </Badge>
      </div>
      <p data-testid="proposal-package-words">{proposalStateWords(pin())}</p>
      <dl class="kv dense" aria-label="The package the Vagrantfile pins">
        <dt>File (SHA-256)</dt>
        <dd class="mono" data-testid="proposal-package-digest">
          sha256:{plain(pin().sha256)}
        </dd>
        <Show when={pin().url}>
          <dt>Where the project says it is</dt>
          <dd class="mono" data-testid="proposal-package-url">
            {plain(pin().url)}
          </dd>
        </Show>
      </dl>
      <Show when={pin().url}>
        <p class="hint">The address is the project's claim. It is not a link and the daemon does not fetch it.</p>
      </Show>
    </div>
  );
}

/**
 * A third-party plugin that is on from another build than the one its Vagrantfile pins. Nothing changes until the person acts; the plugin
 * can be declined (the Vagrantfile is not asked again), and the pinned file, once installed, is an update to take from the Packages list.
 */
export function OtherBuildNotice(p: { env: string; plugin: Plugin; pin: PluginProposalPackage }) {
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  async function decline() {
    setBusy(true);
    setError(undefined);
    try {
      await declinePlugin(p.env, p.plugin.name);
      notify(`${plain(p.plugin.name)}: the Vagrantfile's build was declined`);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Notice tone="warn" role="status" label="The Vagrantfile pins another build" testid="plugin-other-build">
      <p>The Vagrantfile of this environment pins another build of this plugin than the one that is on.</p>
      <ProposalPackageView pin={p.pin} />
      <div class="row">
        <button
          type="button"
          class="btn small"
          disabled={busy()}
          data-testid="proposal-decline"
          onClick={() => void decline()}
        >
          Decline
          <span class="sr-only"> the build the Vagrantfile pins for {plain(p.plugin.name)}</span>
        </button>
      </div>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
    </Notice>
  );
}
