import { plural } from "../lib/words";
import { createEffect, createSignal, For, on, Show } from "solid-js";
import { A } from "@solidjs/router";
import { describeError } from "../api/client";
import { useEnvEgress } from "../api/egress";
import {
  CALLER_TEXT,
  declinePlugin,
  pluginsUnavailable,
  probePlugin,
  setPlugin,
  STATE_TEXT,
  STATE_TONE,
  useEnvPlugins,
  usePluginPackages,
  useRefreshPlugins,
} from "../api/plugins";
import type { Plugin, PluginDisk, PluginEndpoint, PluginHealth, PluginManifest } from "../api/types";
import { pluginMayAsk, pluginStateWords, plain } from "../lib/egress";
import { bytes } from "../lib/format";
import {
  checkLine,
  HEALTH_TEXT,
  HEALTH_TONE,
  diskHeadline,
  diskWatchText,
  healthSummary,
  isPackage,
  offRequirements,
  PLUGIN_REQUIRES,
  pluginLabel,
  publisherText,
  settingDefs,
} from "../lib/plugins";
import { toast } from "../lib/toasts";
import { Modal, DialogFoot, ErrorNotice } from "./Modal";
import {
  AddPlugin,
  PackagesList,
  PluginReviewDialog,
  reviewOfPackage,
  reviewOfPlugin,
  UninstallDialog,
} from "./PluginPackages";
import { TrustList } from "./PluginTrust";
import { PublisherFrame, SourceBadge } from "./PluginSource";
import { PluginSkillsList } from "./PluginSkills";
import { OtherBuildNotice, ProposalPackageView, RollbackButton, SettingsForm, UpdateCard } from "./PluginUpdate";
import { Badge, EmptyLine, Loading, Notice } from "./ui";

const notify = (text: string) => toast({ kind: "success", text });

/** What an endpoint is, in one line: what answers, for whom, how a machine reaches it. */
function endpointWords(e: PluginEndpoint): string {
  const who = e.callers.map((c) => CALLER_TEXT[c] ?? c).join(", ");
  const what = e.kind === "http" ? `${(e.methods ?? []).join(", ")} ${e.path}` : "a stream of bytes";
  const where = e.listener === "socket" ? "a socket in the machine" : e.listener.replace("loopback:", "port ");
  return `${what}, for ${who} (in machines: ${where})`;
}

const IMAGE_TEXT: Record<string, string> = {
  ready: "The box meets the requirements",
  building: "The box is being built",
  image_unavailable: "The box can't be built",
  image_invalid: "The box does not meet the requirements",
  needs_review: "The box was built again; waiting for you",
};

/** What a person confirms when turning a plugin on: its manifest, in words (the launch dialog shows it too, before the environment exists). */
export function ManifestView(p: { plugin: { name: string; manifest: PluginManifest } }) {
  const m = () => p.plugin.manifest;
  // Folded: the three lists are longer than a dialog, and the summary says what they hold, so a person knows what opening them shows.
  return (
    <div class="stack" data-testid="plugin-manifest">
      <details class="disclosure" data-testid="plugin-manifest-details">
        <summary>
          What it may do: the {m().permissions.length} {plural(m().permissions.length, "permission")} it requires, and
          what it answers
          <Show when={(m().skills ?? []).length > 0}>
            , and the {(m().skills ?? []).length} {plural((m().skills ?? []).length, "skill")} it gives your coding
            agents
          </Show>
        </summary>
        <div class="more-body stack">
          <ul class="plain-list">
            <li>
              Runs in a container of its own: {m().memory_mib} MiB of memory, {m().cpus} CPU, and no network card.
            </li>
            <Show when={m().image.kind === "box"}>
              <li data-testid="plugin-image-decl">
                Made from the box <span class="mono">wei/{m().image.entry}</span> of the catalog, built on this computer
                from a recipe the daemon carries. The daemon puts the plugin's program in it each time it starts, and
                trusts the first box it builds.
              </li>
            </Show>
            <For each={m().volumes}>
              {(v) => (
                <li>
                  Keeps its data in the volume <span class="mono">{v.volume}</span> of this environment (up to{" "}
                  {bytes(v.quota_bytes)}). No machine has that volume.
                </li>
              )}
            </For>
            <Show when={m().egress.length === 0}>
              <li>Reaches nothing on the network.</li>
            </Show>
            <li>
              <Show when={m().callbacks.length} fallback="Asks the daemon for nothing.">
                May ask the daemon for: <span class="mono">{m().callbacks.join(", ")}</span>.
              </Show>
            </li>
          </ul>
          <h3 class="section-title">Permissions it requires</h3>
          <ul class="plain-list" data-testid="plugin-permissions">
            <For each={m().permissions}>
              {(x) => (
                <li data-testid="plugin-permission" data-permission={x.id}>
                  {x.summary}
                </li>
              )}
            </For>
          </ul>
          <h3 class="section-title">What it answers</h3>
          <ul class="plain-list">
            <For each={m().endpoints}>
              {(e) => (
                <li data-testid="plugin-endpoint">
                  <span class="mono">{e.name}</span>: {endpointWords(e)}
                </li>
              )}
            </For>
          </ul>
          <Show when={(m().skills ?? []).length > 0}>
            <h3 class="section-title">Instructions for your coding agents</h3>
            <PluginSkillsList plugin={p.plugin.name} skills={m().skills} />
          </Show>
        </div>
      </details>
      <p class="hint">
        Manifest <span class="mono">{m().hash.slice(0, 12)}</span>
      </p>
    </div>
  );
}

/**
 * What a plugin needs another plugin for (`PLUGIN_REQUIRES`), when that one is off in the environment: a notice and a button that opens the
 * other plugin's own dialog (its own manifest, accepted by its own hash). Nothing here turns the other one on by itself, and the person may go on
 * without it.
 */
function RequiredPlugins(p: { env: string; plugin: Plugin }) {
  const q = useEnvPlugins(() => p.env);
  const refresh = useRefreshPlugins();
  const [opening, setOpening] = createSignal<string>();
  const off = () => offRequirements(p.plugin.name, q.data);
  // Keyed by name: the list is read again at every event, and a notice that is made again would close the dialog that is open in it.
  return (
    <For each={off().map((x) => x.need.plugin)}>
      {(name) => {
        const r = () => off().find((x) => x.need.plugin === name);
        return (
          <Show when={r()}>
            {(x) => (
              <Notice tone="warn" role="status" label={`${x().plugin.title} is off`} testid={`plugin-requires-${name}`}>
                <p>
                  {p.plugin.title} gets {x().need.gives} from {x().plugin.title} (<span class="mono">{name}</span>),
                  which is off in this environment. Without it {x().need.without}. You can turn {p.plugin.title} on now
                  and {name} later.
                </p>
                <button
                  type="button"
                  class="btn small"
                  data-testid={`plugin-requires-${name}-enable`}
                  onClick={() => setOpening(name)}
                >
                  Turn on {name} too
                </button>
                {/* Its own dialog: its manifest is shown and the person accepts that hash, apart from the one of this plugin. */}
                <EnableDialog
                  env={p.env}
                  plugin={x().plugin}
                  open={opening() === name}
                  onClose={() => setOpening(undefined)}
                  onEnabled={() => void refresh(p.env)}
                />
              </Notice>
            )}
          </Show>
        );
      }}
    </For>
  );
}

/** Turning a plugin on: the manifest is shown, and the word of the person is the hash of what they saw. */
export function EnableDialog(p: {
  env: string;
  plugin: Plugin;
  open: boolean;
  onClose: () => void;
  /** Called when the daemon has turned the plugin on (after the person accepted its manifest), before the dialog closes. */
  onEnabled?: () => void;
}) {
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  // The word of the person is the hash of the manifest they were shown when the dialog opened, not of one that arrived while it was open
  // (the daemon refuses it, naming /accept, and the person reads the new manifest).
  const [shown, setShown] = createSignal(p.plugin.manifest.hash);
  createEffect(
    on(
      () => p.open,
      (open) => {
        if (open) setShown(p.plugin.manifest.hash);
      },
    ),
  );
  // A box that was built again since the one that was accepted: the person sees both fingerprints, and accepts the new one by name.
  const review = () => (p.plugin.image?.state === "needs_review" ? p.plugin.image.fingerprint : undefined);
  async function go() {
    setBusy(true);
    setError(undefined);
    try {
      await setPlugin(p.env, p.plugin.name, {
        enabled: true,
        accept: shown(),
        ...(review() ? { accept_image: review() } : {}),
      });
      notify(p.plugin.enabled ? `${p.plugin.title}: permissions accepted` : `${p.plugin.title} is on`);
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
      title={p.plugin.enabled ? `Review ${p.plugin.title}` : `Turn on ${p.plugin.title}?`}
      description={<p>{p.plugin.description}</p>}
    >
      <ManifestView plugin={p.plugin} />
      <Show when={review()}>
        {(fp) => (
          <Notice tone="warn" role="status" label="The box was built again" testid="plugin-image-review">
            <p>
              The box was built again. The one accepted is{" "}
              <span class="mono">{(p.plugin.image?.accepted_fingerprint ?? "").slice(0, 12)}</span>; the one built now
              is <span class="mono">{fp().slice(0, 12)}</span>. Accepting runs the plugin on the new one.
            </p>
          </Notice>
        )}
      </Show>
      <Show when={!p.plugin.enabled && (PLUGIN_REQUIRES[p.plugin.name]?.length ?? 0) > 0}>
        <RequiredPlugins env={p.env} plugin={p.plugin} />
      </Show>
      <Notice tone="info" testid="plugin-accept-note">
        {p.plugin.enabled ? "Accepting" : "Turning it on accepts"} the permissions above. The daemon refuses at run time
        anything that is not among them, and shows them again when a new version of the plugin asks for something else.
      </Notice>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot
        onCancel={p.onClose}
        submit="Accept and turn on"
        busyWord="Turning on..."
        busy={busy()}
        onSubmit={go}
      />
    </Modal>
  );
}

/** Turning a plugin off keeps its data; deleting it is a choice of its own. */
function DisableDialog(p: { env: string; plugin: Plugin; open: boolean; onClose: () => void }) {
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [del, setDel] = createSignal(false);
  async function go() {
    setBusy(true);
    setError(undefined);
    try {
      await setPlugin(p.env, p.plugin.name, {
        enabled: false,
        delete_data: del(),
      });
      notify(del() ? `${pluginLabel(p.plugin)} is off and its data is deleted` : `${pluginLabel(p.plugin)} is off`);
      setDel(false);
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
        setDel(false);
        p.onClose();
      }}
      title={`Turn off ${pluginLabel(p.plugin)}?`}
      description={
        <p>
          What calls it (machines, people) gets an answer that it is off. Its data stays in the volume{" "}
          <span class="mono">{p.plugin.data_volume ?? "wei-plugin-" + p.plugin.name}</span>, and turning it on again
          finds it.
        </p>
      }
    >
      <label class="check">
        <input type="checkbox" checked={del()} onChange={(e) => setDel(e.currentTarget.checked)} />
        <span>Also delete its data. This can't be undone.</span>
      </label>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot
        onCancel={p.onClose}
        submit={del() ? "Turn off and delete the data" : "Turn off"}
        busyWord="Turning off..."
        busy={busy()}
        danger={del()}
        onSubmit={go}
      />
    </Modal>
  );
}

/** How the plugin says it stands: its overall word, its checks (the plugin's own words, cleaned by the daemon) and the changes seen. */
function HealthView(p: { env: string; plugin: Plugin; health: PluginHealth }) {
  const refresh = useRefreshPlugins();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const h = () => p.health;
  async function now() {
    setBusy(true);
    setError(undefined);
    try {
      await probePlugin(p.env, p.plugin.name);
      await refresh(p.env);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <div class="stack" data-testid="plugin-health">
      <div class="row">
        <Badge tone={HEALTH_TONE[h().state]} title={healthSummary(h())} data-testid="plugin-health-state">
          {HEALTH_TEXT[h().state] ?? h().state}
        </Badge>
        <span class="hint">
          Checked <time datetime={h().checked_at}>{new Date(h().checked_at).toLocaleTimeString()}</time>, it took{" "}
          {h().duration_ms} ms.
        </span>
        <button
          type="button"
          class="btn small"
          disabled={busy() || p.plugin.state !== "running"}
          onClick={() => void now()}
        >
          Check now
          <span class="sr-only"> {pluginLabel(p.plugin)}</span>
        </button>
      </div>
      <Show when={h().stale}>
        <p class="hint" data-testid="plugin-health-stale">
          The plugin is not running: this is its last answer.
        </p>
      </Show>
      <ul class="plain-list" aria-label="What the plugin checks">
        <For each={h().checks}>
          {(c) => (
            <li data-testid="plugin-check" data-state={c.state}>
              <Badge tone={HEALTH_TONE[c.state]}>{HEALTH_TEXT[c.state] ?? c.state}</Badge>{" "}
              <span class="mono">{plain(c.name)}</span>
              <Show when={checkLine(c)}>
                <span class="muted">: {checkLine(c)}</span>
              </Show>
            </li>
          )}
        </For>
      </ul>
      <Show when={h().history.length}>
        <details class="disclosure">
          <summary>Recent changes ({h().history.length})</summary>
          <ul class="plain-list" data-testid="plugin-health-history">
            <For each={[...h().history].reverse().slice(0, 20)}>
              {(c) => (
                <li>
                  <time datetime={c.at}>{new Date(c.at).toLocaleTimeString()}</time>{" "}
                  <span class="mono">{plain(c.check || "overall")}</span>: {c.from ? `${c.from} to ${c.to}` : c.to}
                  <Show when={c.detail}>
                    <span class="muted"> ({plain(c.detail)})</span>
                  </Show>
                </li>
              )}
            </For>
          </ul>
          <p class="hint">Kept in memory: a daemon that restarts begins again.</p>
        </details>
      </Show>
      <Show when={error()}>
        {(e) => (
          <Notice tone="bad" role="alert" label="Error">
            {describeError(e())}
          </Notice>
        )}
      </Show>
    </div>
  );
}

/**
 * The disk limit of a third-party plugin on a pool that can't enforce one: soft, kept by the daemon. What the last exact count found against each
 * limit, what that count cost, the daemon's best guess now, and how it watches for changes. Every word of the note is the daemon's, shown as text.
 */
function DiskView(p: { disk: PluginDisk }) {
  const d = () => p.disk;
  return (
    <div class="stack" data-testid="plugin-disk" data-watch={d().watch}>
      <div class="row">
        <Badge tone={d().over ? "bad" : d().watch === "unavailable" ? "warn" : "info"} data-testid="plugin-disk-badge">
          {d().watch === "unavailable" ? "No limit kept" : "Soft limit"}
        </Badge>
        <span data-testid="plugin-disk-headline">{diskHeadline(d())}</span>
      </div>
      <Show when={d().counted_at}>
        {(at) => (
          <p class="hint" data-testid="plugin-disk-count">
            Counted <time datetime={at()}>{new Date(at()).toLocaleTimeString()}</time>; the count took{" "}
            {d().count_ms ?? 0} ms and read {d().dirs ?? 0} {d().dirs === 1 ? "directory" : "directories"}. Best guess
            now: {bytes(d().guess_bytes)}.
          </p>
        )}
      </Show>
      <Show when={d().folders.length}>
        <ul class="plain-list" aria-label="What each folder holds" data-testid="plugin-disk-folders">
          <For each={d().folders}>
            {(f) => (
              <li data-testid="plugin-disk-folder">
                <span class="mono">{f.name === "root" ? "root disk" : plain(f.name)}</span>: {bytes(f.used_bytes)} of{" "}
                {bytes(f.limit_bytes)}
                <Show when={f.incomplete}>
                  <span class="muted"> (at least)</span>
                </Show>
              </li>
            )}
          </For>
        </ul>
      </Show>
      <Show when={diskWatchText(d())}>
        <p class="hint" data-testid="plugin-disk-watch">
          {diskWatchText(d())}
        </p>
      </Show>
      <Show when={d().incomplete}>
        <Notice tone="warn" role="status" label="Disk count" testid="plugin-disk-incomplete">
          The last count did not reach everything ({plain(d().incomplete_why ?? "its time budget")}), so the use is at
          least what it says.
        </Notice>
      </Show>
      <Show when={d().over}>
        {(o) => (
          <Notice tone="bad" role="status" label="Over the disk limit" testid="plugin-disk-over">
            <span class="mono">{o().folder === "root" ? "root disk" : plain(o().folder)}</span> holds{" "}
            {bytes(o().used_bytes)}, {bytes(o().over_bytes)} more than its limit of {bytes(o().limit_bytes)}. The plugin
            was stopped and its data kept.
          </Notice>
        )}
      </Show>
      <Show when={d().watch !== "unavailable"}>
        <p class="hint">
          A soft limit is a brake, not a wall: the daemon counts now and then, so a plugin can write more than its limit
          between two counts.
        </p>
      </Show>
    </div>
  );
}

/** The plugin that a Vagrantfile lists: it is off until a person turns it on, or says no. */
function ProposalView(p: { env: string; plugin: Plugin; onReview: () => void }) {
  // A Vagrantfile that pins a package by its digest: the package may not be on this computer (nothing is fetched), so there is nothing to review.
  const pin = () => p.plugin.proposal_package;
  const canReview = () => !pin() || pin()!.state === "ready";
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  async function decline() {
    setBusy(true);
    setError(undefined);
    try {
      await declinePlugin(p.env, p.plugin.name);
      notify(`${pluginLabel(p.plugin)} declined`);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Show
      when={p.plugin.proposal === "pending"}
      fallback={
        <p class="hint" data-testid="plugin-declined">
          You declined this plugin; the Vagrantfile still lists it. It is not offered again unless the Vagrantfile stops
          listing it and lists it again.
        </p>
      }
    >
      <Notice tone="info" role="status" label="Proposed by a Vagrantfile" testid="plugin-proposal">
        <p>The Vagrantfile of this environment lists this plugin. It is off: nothing turns on by itself.</p>
        <Show when={pin()}>{(x) => <ProposalPackageView pin={x()} />}</Show>
        <div class="row">
          <Show when={canReview()}>
            <button type="button" class="btn small primary" onClick={p.onReview}>
              Review and turn on...
              <span class="sr-only"> {pluginLabel(p.plugin)}</span>
            </button>
          </Show>
          <button
            type="button"
            class="btn small"
            disabled={busy()}
            data-testid="proposal-decline"
            onClick={() => void decline()}
          >
            Decline
            <span class="sr-only"> {pluginLabel(p.plugin)}</span>
          </button>
        </div>
        <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      </Notice>
    </Show>
  );
}

/** Which machines a third-party plugin that serves machines was accepted for, in words. */
function scopeWords(pl: Plugin): string | undefined {
  const m = pl.machines;
  if (!m) return undefined;
  return m.all ? "All machines of the environment" : m.names.length ? m.names.map(plain).join(", ") : "No machine";
}

function PluginCard(p: { env: string; plugin: () => Plugin }) {
  const [enabling, setEnabling] = createSignal(false);
  const [disabling, setDisabling] = createSignal(false);
  const [reviewing, setReviewing] = createSignal(false);
  const [removing, setRemoving] = createSignal(false);
  const pl = () => p.plugin();
  const pkgs = usePluginPackages(() => isPackage(pl()));
  const id = () => `plugin-${pl().name}`;
  const third = () => isPackage(pl());
  // A package plugin is reviewed in its own dialog (where it comes from, the publisher's words framed, the machines, the limits).
  const openReview = () => (third() ? setReviewing(true) : setEnabling(true));
  const pkg = () => (pkgs.data ?? []).find((x) => x.digest === pl().source?.digest);
  const reviewData = () => (pkg() ? reviewOfPackage(pkg()!) : reviewOfPlugin(pl()));
  // A proposal for a package this computer does not have is a stub: no manifest, no file, nothing to review or to uninstall.
  const stub = () => pl().proposal_package?.state === "missing";
  // The plugin's way out, when it has one (a plugin that reaches nothing is not a subject of egress, and has no line).
  const egress = useEnvEgress(() => p.env);
  const network = () => (egress.data?.plugins ?? []).find((x) => x.plugin === pl().name);
  return (
    <section
      class="card"
      aria-labelledby={`${id()}-title`}
      data-testid={`plugin-${pl().name}`}
      data-source={third() ? "package" : "builtin"}
    >
      <header class="card-head pane-head">
        <h3 id={`${id()}-title`} class={`section-title${third() ? " mono" : ""}`}>
          {pluginLabel(pl())}
        </h3>
        <Show when={!stub()} fallback={<Badge tone="warn">Third-party</Badge>}>
          <SourceBadge source={pl().source} builtin version />
        </Show>
        <Badge tone={STATE_TONE[pl().state]} data-testid="plugin-state">
          {STATE_TEXT[pl().state] ?? pl().state}
        </Badge>
      </header>
      <div class="card-body stack">
        <Show
          when={third() && !stub()}
          fallback={
            <Show when={!third()}>
              <p>{pl().description}</p>
            </Show>
          }
        >
          <PublisherFrame testid="plugin-publisher-text">
            <strong>{plain(pl().title)}</strong>
            <span>{publisherText(pl().description)}</span>
          </PublisherFrame>
        </Show>
        <Show when={pl().enabled && pl().reason}>
          <Notice
            tone={pl().state === "error" ? "bad" : "warn"}
            role="status"
            label="Plugin state"
            testid="plugin-reason"
          >
            {pl().reason}
          </Notice>
        </Show>
        <Show when={!pl().enabled && pl().proposal}>
          <ProposalView env={p.env} plugin={pl()} onReview={openReview} />
        </Show>
        <Show when={pl().enabled && pl().proposal_package}>
          {(pin) => <OtherBuildNotice env={p.env} plugin={pl()} pin={pin()} />}
        </Show>
        <Show when={pl().enabled && pl().update}>
          <UpdateCard env={p.env} plugin={pl()} />
        </Show>
        {/* An update that asks for more is reviewed in its own card above: the plugin's permissions notice is for a manifest that changed by itself. */}
        <Show when={pl().enabled && !pl().update?.widens && (pl().needs_review || pl().unaccepted_permissions?.length)}>
          <Notice tone="warn" role="status" label="Permissions to review" testid="plugin-review">
            <p>
              This version of the plugin asks for permissions you did not accept. It runs with the ones you accepted
              only, and what needs the others is refused:
            </p>
            <ul class="plain-list">
              <For each={pl().unaccepted_permissions ?? []}>{(id) => <li class="mono">{id}</li>}</For>
            </ul>
            <button type="button" class="btn small" onClick={openReview}>
              Review the permissions...
              <span class="sr-only"> {pluginLabel(pl())}</span>
            </button>
          </Notice>
        </Show>
        <Show when={pl().enabled && pl().image?.state === "needs_review"}>
          <Notice tone="warn" role="status" label="The box was built again" testid="plugin-image-review-notice">
            <p>
              The box of this plugin was built again, and nobody has accepted the new one. What runs goes on running; it
              does not start again on the new box until you accept it.
            </p>
            <button type="button" class="btn small" onClick={openReview}>
              Look at the box...
              <span class="sr-only"> {pluginLabel(pl())}</span>
            </button>
          </Notice>
        </Show>
        <Show when={pl().enabled && pl().disk}>{(d) => <DiskView disk={d()} />}</Show>
        <Show when={pl().enabled && pl().health}>{(h) => <HealthView env={p.env} plugin={pl()} health={h()} />}</Show>
        <Show when={pl().enabled}>
          <dl class="kv" aria-label="The plugin's state">
            <Show when={pl().image}>
              {(im) => (
                <>
                  <dt>Image</dt>
                  <dd data-testid="plugin-image">
                    {IMAGE_TEXT[im().state] ?? im().state}
                    <Show when={im().fingerprint}>
                      {" "}
                      <span class="mono" title={im().fingerprint}>
                        {im().fingerprint!.slice(0, 12)}
                      </span>
                    </Show>
                  </dd>
                </>
              )}
            </Show>
            <Show when={third() && scopeWords(pl())}>
              <dt>Allowed machines</dt>
              <dd data-testid="plugin-scope">{scopeWords(pl())}</dd>
            </Show>
            <dt>Machines</dt>
            <dd data-testid="plugin-links">
              <Show when={pl().links.length} fallback={<span class="muted">None is connected.</span>}>
                {pl()
                  .links.map((l) => `${l.machine} (${l.state})`)
                  .join(", ")}
              </Show>
            </dd>
            <Show when={network()}>
              {(n) => (
                <>
                  <dt>Network</dt>
                  <dd data-testid="plugin-network" data-state={n().state}>
                    {pluginStateWords(n().state)}, via proxy. May ask for <span class="mono">{pluginMayAsk(n())}</span>.{" "}
                    <A href={`/environments/${encodeURIComponent(p.env)}/network`}>Its rules</A>
                  </dd>
                </>
              )}
            </Show>
            <dt>Calls</dt>
            <dd data-testid="plugin-counters">
              {pl().counters.calls} made, {pl().counters.refused} refused, {pl().counters.errors} failed
            </dd>
            <dt>Started again</dt>
            <dd data-testid="plugin-restarts">{pl().restarts}</dd>
          </dl>
        </Show>
        <Show when={pl().data_volume}>
          <p class="hint" data-testid="plugin-data">
            Its data is in the volume <span class="mono">{pl().data_volume}</span>. Destroying machines never touches
            it.
          </p>
        </Show>
        <Show when={pl().enabled}>
          <details class="disclosure">
            <summary>What it may do</summary>
            <ManifestView plugin={pl()} />
          </details>
        </Show>
        {/* The skills it gives the machines' coding agents, folded like the manifest and readable in full. */}
        <Show when={(pl().manifest.skills ?? []).length > 0}>
          <details class="disclosure" data-testid="plugin-card-skills">
            <summary>
              Skills for coding agents ({(pl().manifest.skills ?? []).length}):{" "}
              {(pl().manifest.skills ?? []).map((k) => plain(k.name)).join(", ")}
            </summary>
            <div class="more-body">
              <PluginSkillsList
                plugin={pl().name}
                skills={pl().manifest.skills}
                digest={third() ? (pl().source?.digest ?? "") : ""}
                claimed={third()}
              />
            </div>
          </details>
        </Show>
        <Show when={pl().enabled && third() && settingDefs(pl()).length > 0}>
          <SettingsForm env={p.env} plugin={pl()} />
        </Show>
        <div class="row">
          <Show
            when={pl().enabled}
            fallback={
              <Show when={!stub()}>
                <button type="button" class="btn primary" onClick={openReview}>
                  {third() ? "Review and turn on..." : "Turn on..."}
                  <span class="sr-only"> {pluginLabel(pl())}</span>
                </button>
              </Show>
            }
          >
            <button type="button" class="btn" onClick={() => setDisabling(true)}>
              Turn off...
              <span class="sr-only"> {pluginLabel(pl())}</span>
            </button>
          </Show>
          <Show when={third() && pl().enabled && pl().previous}>
            <RollbackButton env={p.env} plugin={pl()} />
          </Show>
          <Show when={third() && !stub()}>
            <button type="button" class="btn" data-testid="plugin-uninstall" onClick={() => setRemoving(true)}>
              Uninstall...
              <span class="sr-only"> {pluginLabel(pl())}</span>
            </button>
          </Show>
        </div>
      </div>
      <Show
        when={third()}
        fallback={<EnableDialog env={p.env} plugin={pl()} open={enabling()} onClose={() => setEnabling(false)} />}
      >
        <Show when={stub() ? undefined : reviewData()}>
          {(d) => <PluginReviewDialog env={p.env} data={d()} open={reviewing()} onClose={() => setReviewing(false)} />}
        </Show>
        <UninstallDialog
          name={pl().name}
          digest={pl().source?.digest ?? ""}
          enabledIn={pkg()?.enabled_in}
          open={removing()}
          onClose={() => setRemoving(false)}
        />
      </Show>
      <DisableDialog env={p.env} plugin={pl()} open={disabling()} onClose={() => setDisabling(false)} />
    </section>
  );
}

/**
 * The plugins of an environment: services that ship with the daemon, each in a container of its own, with its data in a volume of the
 * environment. A person turns one on after reading its manifest; turning one off keeps its data unless they say otherwise.
 */
export function EnvPlugins(p: { env: string }) {
  const q = useEnvPlugins(() => p.env);
  return (
    <section aria-labelledby="env-plugins" id="plugins">
      <div class="section-head">
        <h2 id="env-plugins" class="group-title">
          Plugins
        </h2>
        <Show when={!q.error}>
          <AddPlugin env={p.env} />
        </Show>
      </div>
      <Show when={!q.isPending} fallback={<Loading what="the plugins" />}>
        <Show
          when={!q.error}
          fallback={
            <Show when={pluginsUnavailable(q.error)} fallback={<ErrorNotice error={q.error} />}>
              <Notice tone="info" role="status" label="Plugins">
                This daemon has no plugin service.
              </Notice>
            </Show>
          }
        >
          <Show when={q.data?.length} fallback={<EmptyLine card>No plugins ship with this daemon.</EmptyLine>}>
            <p class="hint measure">
              A plugin is a service of this environment. It runs in a container of its own while a machine of the
              environment runs, and what it keeps is in a volume of the environment, which stays when machines are
              destroyed.
            </p>
            {/* Keyed by name: the list is read again at every event, and a card that is made again would close the dialog that is open in it. */}
            <For each={(q.data ?? []).map((x) => x.name)}>
              {(name) => (
                <PluginCard env={p.env} plugin={() => q.data!.find((x) => x.name === name) ?? ({} as Plugin)} />
              )}
            </For>
          </Show>
          <PackagesList env={p.env} />
          <TrustList />
        </Show>
      </Show>
    </section>
  );
}
