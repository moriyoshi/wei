import { createEffect, createMemo, createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { DropdownMenu } from "@kobalte/core/dropdown-menu";
import { useQueryClient } from "@tanstack/solid-query";
import {
  addVolumeMember,
  createVolume,
  deleteVolume,
  mountVolume,
  removeVolumeFile,
  removeVolumeMember,
  restoreVolumeSnapshot,
  saveVolumeSnapshot,
  deleteVolumeSnapshot,
  exportVolume,
  importVolume,
  setVolumeFile,
  unmountVolume,
  updateVolume,
  useEnvVolumes,
  useVolumeFiles,
  useVolumeSnapshots,
  useVolumesOverview,
} from "../api/volumes";
import { keys } from "../api/keys";
import { dataDeletable, setPlugin, useEnvPlugins, usePluginSources } from "../api/plugins";
import { ApiError, describeError, fieldError } from "../api/client";
import type {
  Environment,
  Volume,
  VolumeAttachment,
  VolumeKind,
  VolumeMember,
  VolumeMemberSpec,
  VolumeSnapshot,
} from "../api/types";
import { bytes } from "../lib/format";
import { activityHref } from "../lib/changes";
import { plain } from "../lib/egress";
import { pluginLabel } from "../lib/plugins";
import { toast } from "../lib/toasts";
import { followDownload } from "../lib/download";
import { fromFileList, review, requestFiles, walkEntries, type Candidate, type FsEntry } from "../lib/volumeUpload";
import {
  checkFileKey,
  checkMemberPath,
  checkMode,
  checkVolumeName,
  isFiles,
  capLine,
  KIND_LABEL,
  KIND_WORDS,
  MAX_FILE_BYTES,
  memberSourceWords,
  sizeWords,
  STATE_TONE,
  STATE_WORDS,
} from "../lib/volumes";
import { count } from "../lib/words";
import { joinNames, NAME_HINT, NAME_PATTERN } from "../lib/names";
import { ConfirmDialog, DialogFoot, ErrorNotice, Modal, ModalButton } from "./Modal";
import { IconChevron } from "./icons";
import { Meter } from "./HostInfo";
import { PluginRef } from "./PluginSource";
import { Badge, EmptyLine, Loading, Time } from "./ui";

/**
 * The Volumes section of an environment page (docs/volumes.md): the volumes, what kind each is, who the members are and how each
 * stands on its machine, and for a config or secret volume its files. A person makes and deletes volumes, adds and removes members,
 * and writes the files. A secret's values are write-only: they are typed into a password box (a multi-line value goes in with Upload),
 * sent in the one request that sets them and wiped from the form when the request has been sent; nothing shows one back, because the
 * daemon returns none.
 */
export function EnvVolumes(p: { env: Environment }) {
  const q = useEnvVolumes(() => p.env.name);
  const overview = useVolumesOverview();
  const settings = () => overview.data?.settings;
  const machines = createMemo(() => p.env.machines.map((m) => m.name));
  return (
    <section id="volumes" aria-labelledby="env-volumes" data-testid="env-volumes">
      <h2 id="env-volumes" class="sr-only">
        Volumes
      </h2>
      <div class="stack">
        <Show when={q.isError}>
          <ErrorNotice error={q.error} />
        </Show>
        <Show
          when={q.data}
          fallback={
            <Show when={!q.isError}>
              <Loading what="volumes" />
            </Show>
          }
        >
          <div class="section-head">
            <ModalButton
              primary
              testid="vol-add-open"
              label="Add a volume..."
              title="Add a volume"
              description={
                <p class="hint">
                  A volume belongs to this environment. Add the machines that have it, and for a config or secret volume
                  its files, afterwards.
                </p>
              }
            >
              {(done) => <VolumeForm env={p.env.name} machines={machines()} onDone={done} />}
            </ModalButton>
            <ModalButton
              testid="vol-import-open"
              label="Import a volume..."
              title="Import a volume"
              description={
                <p class="hint">
                  Makes a volume of this environment from an archive that Export made, here or in another environment.
                  The volume has no members until you add some.
                </p>
              }
            >
              {(done) => <ImportForm env={p.env.name} onDone={done} />}
            </ModalButton>
          </div>
          <Show when={settings()}>
            {(st) => (
              <div class="stack tight" data-testid="vol-cap">
                <Show
                  when={st().max_total_bytes > 0}
                  fallback={
                    <Show when={capLine(st())}>
                      <p class="hint">{capLine(st())}</p>
                    </Show>
                  }
                >
                  <Meter
                    label="Shared volumes, all environments"
                    used={st().total_bytes}
                    total={st().max_total_bytes}
                    part={st().snapshot_bytes}
                    partLabel="in snapshots"
                  />
                  <p class="hint">
                    The daemon allows {bytes(st().max_total_bytes)} in all (
                    <code class="mono">volumes.max_total_bytes</code>
                    ). A volume that would go over it is refused. Each snapshot of a shared volume counts for the
                    volume's size
                    {st().snapshot_count > 0 ? `, ${count(st().snapshot_count, "snapshot")} now` : ""}.
                  </p>
                </Show>
              </div>
            )}
          </Show>
          <Show
            when={(q.data ?? []).length > 0}
            fallback={
              <EmptyLine card class="card" data-testid="vol-none">
                No volumes yet. A <strong>shared</strong> volume is a folder the machines of this environment share. A{" "}
                <strong>config</strong> volume is files the host gives them, read-only. A <strong>secret</strong> volume
                is the same for values that must not be shown again.
              </EmptyLine>
            }
          >
            <For each={q.data}>{(v) => <VolumeCard env={p.env} v={v} machines={machines()} />}</For>
          </Show>
          <p class="hint" data-testid="vol-changes-link">
            <A href={activityHref({ env: p.env.name, kind: "volume" })}>Changes of these volumes</A> are in Activity.
          </p>
        </Show>
      </div>
    </section>
  );
}

const sourceWords = (s: string) => (s === "vagrantfile" ? "Vagrantfile" : s === "person" ? "" : s);

/** The plugin that keeps a volume's data (`source` is `plugin:NAME`), when one does. */
const pluginOf = (v: Volume) => (v.source.startsWith("plugin:") ? v.source.slice("plugin:".length) : undefined);

/**
 * A volume that a plugin keeps its data in: no machine has it and a person doesn't change it here. While the plugin is on, the Plugins tab
 * turns it off (and, with it, deletes the data); once it is off, the data can be deleted from here too, by the call the Plugins tab makes
 * (turning it off again, with `delete_data`). Whether the plugin is on comes from the plugins list; until it is known (or when the daemon
 * has no plugin service, or does not ship that plugin) the card offers no delete, and the daemon refuses one anyway (`volume_plugin_owned`).
 */
function PluginVolumeCard(p: { env: Environment; v: Volume; plugin: string }) {
  const qc = useQueryClient();
  const plugins = useEnvPlugins(() => p.env.name);
  const [deleting, setDeleting] = createSignal(false);
  const pl = () => (plugins.data ?? []).find((x) => x.name === p.plugin);
  const off = () => dataDeletable(plugins.data, p.plugin);
  const plugName = () => (pl() ? pluginLabel(pl()!) : p.plugin);
  // Where the plugin comes from: its own record when the environment lists it, else the list of packages (asked only then).
  const sources = usePluginSources(() => plugins.isFetched && !pl());
  const source = () => pl()?.source ?? sources(p.plugin);
  const id = () => `vol-${p.v.name}`;
  // The plugin was turned on (in another window) while the question was open: the question goes, and it is not asked again when the
  // plugin is off the next time. Confirming it would turn the plugin off, which nobody asked.
  createEffect(() => {
    if (!off()) setDeleting(false);
  });
  return (
    <div class="card" data-testid={`volume-${p.v.name}`} data-kind={p.v.kind} data-plugin={p.plugin}>
      <div class="card-body stack">
        <div class="row tight vol-head">
          <strong class="mono" id={id()}>
            {p.v.name}
          </strong>
          <Badge tone="info" data-testid="vol-plugin">
            Data of the plugin {p.plugin}
          </Badge>
          <PluginRef name={p.plugin} source={source()} bare />
          <span class="muted" data-testid="vol-size">
            {sizeWords(p.v, bytes)}
          </span>
        </div>
        <Show
          when={off()}
          fallback={
            <p class="hint">
              No machine has this volume, and it stays when the machines are destroyed. Turn the plugin off, with its
              data deleted, in <A href={`/environments/${encodeURIComponent(p.env.name)}/plugins`}>Plugins</A>.
            </p>
          }
        >
          <p class="hint" data-testid="vol-plugin-off">
            No machine has this volume, and it stays when the machines are destroyed. The plugin is off, and its data is
            kept for when it is turned on again.
          </p>
          <div class="card-foot">
            <button
              type="button"
              class="btn small danger"
              data-testid="vol-delete"
              onClick={() => setDeleting(true)}
              aria-describedby={id()}
            >
              Delete<span class="sr-only"> volume {p.v.name}</span>
            </button>
          </div>
        </Show>
      </div>
      <ConfirmDialog
        open={deleting()}
        onClose={() => setDeleting(false)}
        title={`Delete the data of ${plugName()}?`}
        confirmLabel="Delete the data"
        busyWord="Deleting..."
        danger
        onConfirm={async () => {
          const name = plugName();
          await setPlugin(p.env.name, p.plugin, {
            enabled: false,
            delete_data: true,
          });
          void qc.invalidateQueries({ queryKey: keys.volumesEnv(p.env.name) });
          void qc.invalidateQueries({ queryKey: keys.pluginsEnv(p.env.name) });
          toast({ kind: "success", text: `${name}: its data is deleted` });
        }}
      >
        <p>
          The plugin <span class="mono">{p.plugin}</span> is off. This deletes its data for good, the volume{" "}
          <span class="mono">{p.v.name}</span> with everything in it, and it can't be undone. Turning the plugin on
          again starts it with nothing.
        </p>
      </ConfirmDialog>
    </div>
  );
}

function VolumeCard(p: { env: Environment; v: Volume; machines: string[] }) {
  return (
    <Show when={pluginOf(p.v)} fallback={<PersonVolumeCard {...p} />}>
      {(name) => <PluginVolumeCard env={p.env} v={p.v} plugin={name()} />}
    </Show>
  );
}

function PersonVolumeCard(p: { env: Environment; v: Volume; machines: string[] }) {
  const qc = useQueryClient();
  const [deleting, setDeleting] = createSignal(false);
  const refresh = () => void qc.invalidateQueries({ queryKey: keys.volumesEnv(p.env.name) });
  const files = () => isFiles(p.v);
  const id = () => `vol-${p.v.name}`;
  return (
    <div class="card" data-testid={`volume-${p.v.name}`} data-kind={p.v.kind}>
      <div class="card-body stack">
        <div class="section-head">
          <div class="row tight vol-head">
            <strong class="mono" id={id()}>
              {p.v.name}
            </strong>
            <Badge tone={p.v.kind === "secret" ? "warn" : "info"} data-testid="vol-kind">
              {KIND_LABEL[p.v.kind]}
            </Badge>
            <Show when={sourceWords(p.v.source)}>{(w) => <Badge>From the {w()}</Badge>}</Show>
            <span class="muted" data-testid="vol-size">
              {sizeWords(p.v, bytes)}
            </span>
            <Show when={p.v.kind === "shared" && !p.v.size_enforced}>
              <Badge tone="warn" data-testid="vol-not-enforced" title="The storage pool can't hold a volume to a size">
                Size not enforced
              </Badge>
            </Show>
            <Show when={p.v.state !== "ready"}>
              <Badge tone="warn">Waiting: {plain(p.v.reason)}</Badge>
            </Show>
          </div>
          <ModalButton
            testid="vol-member-add-open"
            label={
              <>
                Add a member...<span class="sr-only"> to {p.v.name}</span>
              </>
            }
            title={`Add a member to ${p.v.name}`}
          >
            {(done) => <MemberForm env={p.env.name} v={p.v} machines={p.machines} onDone={done} />}
          </ModalButton>
        </div>
        <p class="hint">{KIND_WORDS[p.v.kind]}</p>

        <Members env={p.env.name} v={p.v} machines={p.machines} onChange={refresh} />

        <Show when={files()}>
          <Files env={p.env.name} v={p.v} />
        </Show>

        <Show when={p.v.kind !== "secret"}>
          <Snapshots env={p.env} v={p.v} />
        </Show>

        <div class="card-foot">
          <Show
            when={p.v.kind !== "secret"}
            fallback={
              <span class="hint" data-testid="vol-no-export">
                A secret volume can't be exported: its values are never shown.
              </span>
            }
          >
            <ExportButton env={p.env.name} v={p.v} />
          </Show>
          <button
            type="button"
            class="btn small danger"
            data-testid="vol-delete"
            onClick={() => setDeleting(true)}
            aria-describedby={id()}
          >
            Delete<span class="sr-only"> volume {p.v.name}</span>
          </button>
        </div>
      </div>
      <ConfirmDialog
        open={deleting()}
        onClose={() => setDeleting(false)}
        title={`Delete the volume ${p.v.name}?`}
        confirmLabel="Delete the volume"
        busyWord="Deleting..."
        danger
        requireText={p.v.name}
        onConfirm={async () => {
          await deleteVolume(p.env.name, p.v.name);
          refresh();
          toast({ kind: "success", text: `Volume ${p.v.name} deleted` });
        }}
      >
        <p>
          {files()
            ? "The files are removed from every machine that has them, and the daemon forgets them."
            : "The files in it are deleted for good, and every machine loses the mount."}
        </p>
      </ConfirmDialog>
    </div>
  );
}

// ---- members and how each stands --------------------------------------------------------------------------------------------------

function attachmentsOf(v: Volume, m: VolumeMember): VolumeAttachment[] {
  // A member entry may be a pattern: the machines it covers are the attachments that no other entry names exactly. The daemon lists
  // one attachment per machine, so the entry's own are those whose machine its pattern matches.
  const re = new RegExp(
    "^" +
      m.machine
        .toLowerCase()
        .replace(/[.+^${}()|[\]\\]/g, "\\$&")
        .replace(/\*/g, ".*")
        .replace(/\?/g, ".") +
      "$",
  );
  return v.attachments.filter((a) => re.test(a.machine.toLowerCase()));
}

function Members(p: { env: string; v: Volume; machines: string[]; onChange: () => void }) {
  const [removing, setRemoving] = createSignal<VolumeMember>();
  return (
    <>
      <Show
        when={p.v.members.length > 0}
        fallback={<EmptyLine data-testid="vol-no-members">No machine has this volume yet.</EmptyLine>}
      >
        <div
          class="table-wrap boxed"
          tabindex="0"
          role="region"
          aria-label={`Members of ${p.v.name}, scrolls sideways`}
        >
          <table class="t act-end vol-mtable" data-testid="vol-members">
            <caption class="sr-only">Members of {p.v.name}</caption>
            <thead>
              <tr>
                <th scope="col">Machine</th>
                <th scope="col">Path</th>
                <th scope="col">Access</th>
                <th scope="col">Mounted</th>
                <th scope="col">
                  <span class="sr-only">Remove</span>
                </th>
              </tr>
            </thead>
            <tbody>
              <For each={p.v.members}>
                {(m) => (
                  <tr data-testid={`vol-member-${m.machine}`}>
                    <td>
                      <strong class="mono vol-machine">{m.machine}</strong>
                      <Show when={m.mount === "on_demand"}>
                        {" "}
                        <Badge tone="info">On request</Badge>
                      </Show>
                      <Show when={memberSourceWords(m.source)}>
                        {(w) => (
                          <>
                            {" "}
                            <Badge>{m.source === "request" ? "Allowed on request" : `From the ${w()}`}</Badge>
                          </>
                        )}
                      </Show>
                    </td>
                    <td>
                      <span class="mono vol-path">{plain(m.path)}</span>
                      <Show when={m.owner || m.mode}>
                        <div class="muted mono">
                          {m.owner ? `owner ${plain(m.owner)}` : ""} {m.mode ? `mode ${plain(m.mode)}` : ""}
                        </div>
                      </Show>
                    </td>
                    <td>
                      <Badge>{m.access === "ro" ? "Read-only" : "Read-write"}</Badge>
                    </td>
                    <td>
                      <Show
                        when={attachmentsOf(p.v, m).length > 0}
                        fallback={<span class="muted">Not on a machine</span>}
                      >
                        <For each={attachmentsOf(p.v, m)}>
                          {(a) => <AttachmentLine env={p.env} v={p.v} a={a} entry={m} />}
                        </For>
                      </Show>
                    </td>
                    <td>
                      <button
                        type="button"
                        class="btn small"
                        disabled={m.source === "vagrantfile"}
                        title={
                          m.source === "vagrantfile" ? "This entry is in the Vagrantfile: change it there." : undefined
                        }
                        onClick={() => setRemoving(m)}
                      >
                        Remove
                        <span class="sr-only">
                          {" "}
                          {m.machine} from {p.v.name}
                        </span>
                      </button>
                    </td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </div>
      </Show>
      <ConfirmDialog
        open={removing() !== undefined}
        onClose={() => setRemoving(undefined)}
        title={`Remove ${removing()?.machine ?? ""} from ${p.v.name}?`}
        confirmLabel="Remove the member"
        busyWord="Removing..."
        danger
        onConfirm={async () => {
          await removeVolumeMember(p.env, p.v.name, removing()!.machine);
          p.onChange();
          toast({
            kind: "success",
            text: `${removing()!.machine} no longer has ${p.v.name}`,
          });
        }}
      >
        <p>
          {isFiles(p.v)
            ? "The files are removed from the machine at once (a stopped machine loses them when it starts)."
            : "The mount goes at once from a container; a virtual machine loses it at its next start."}
        </p>
      </ConfirmDialog>
    </>
  );
}

function AttachmentLine(p: { env: string; v: Volume; a: VolumeAttachment; entry: VolumeMember }) {
  const qc = useQueryClient();
  const [busy, setBusy] = createSignal(false);
  const act = async (f: () => Promise<unknown>, done: string) => {
    setBusy(true);
    try {
      await f();
      void qc.invalidateQueries({ queryKey: keys.volumesEnv(p.env) });
      toast({ kind: "success", text: done });
    } catch (e) {
      toast({ kind: "error", text: describeError(e) });
    } finally {
      setBusy(false);
    }
  };
  return (
    <p class="row tight vol-attach" data-testid={`vol-attach-${p.a.machine}`} data-state={p.a.state}>
      <Show when={p.a.machine !== p.entry.machine}>
        <span class="mono">{p.a.machine}</span>{" "}
      </Show>
      <Badge tone={STATE_TONE[p.a.state]}>{STATE_WORDS[p.a.state]}</Badge>
      <Show when={p.a.dynamic}>
        {" "}
        <Badge tone="info">Mounted on request</Badge>
      </Show>
      <Show when={p.a.generation !== undefined && isFiles(p.v)}>
        {" "}
        <span class="muted">version {p.a.generation}</span>
      </Show>
      <Show when={p.a.reason}> {plain(p.a.reason)}</Show>
      <Show when={p.entry.mount === "on_demand" && p.a.state === "detached"}>
        {" "}
        <button
          type="button"
          class="btn small"
          disabled={busy()}
          onClick={() =>
            void act(() => mountVolume(p.env, p.a.machine, p.v.name), `${p.v.name} mounted in ${p.a.machine}`)
          }
        >
          Mount
          <span class="sr-only">
            {" "}
            {p.v.name} in {p.a.machine}
          </span>
        </button>
      </Show>
      <Show when={p.a.dynamic}>
        {" "}
        <button
          type="button"
          class="btn small"
          disabled={busy()}
          onClick={() =>
            void act(() => unmountVolume(p.env, p.a.machine, p.v.name), `${p.v.name} unmounted from ${p.a.machine}`)
          }
        >
          Unmount
          <span class="sr-only">
            {" "}
            {p.v.name} from {p.a.machine}
          </span>
        </button>
      </Show>
    </p>
  );
}

// ---- export and import ----------------------------------------------------------------------------------------------------------

/**
 * Downloads a volume as an archive (a shared volume's is an Incus backup with its snapshots, a config volume's is ours). `volume` is
 * the volume's environment and name, so the button also serves the kept volumes of a removed environment.
 */
export function ExportButton(p: { env: string; v: Pick<Volume, "name" | "kind"> }) {
  const [busy, setBusy] = createSignal(false);
  async function run() {
    setBusy(true);
    try {
      const name = await exportVolume(p.env, p.v.name, followDownload);
      // The browser takes it from here (its download list shows the progress and a failure), so this says only that it began.
      toast({
        kind: "success",
        text: `Volume ${p.v.name}: the download of ${name} has started`,
      });
    } catch (e) {
      toast({ kind: "error", text: describeError(e) });
    } finally {
      setBusy(false);
    }
  }
  return (
    <button
      type="button"
      class="btn small"
      data-testid="vol-export"
      disabled={busy()}
      title={p.v.kind === "shared" ? "A copy of the files and snapshots, taken while the machines run" : undefined}
      onClick={() => void run()}
    >
      {busy() ? "Exporting..." : "Export"}
      <span class="sr-only"> volume {p.v.name}</span>
    </button>
  );
}

function ImportForm(p: { env: string; onDone: () => void }) {
  const qc = useQueryClient();
  const [file, setFile] = createSignal<File>();
  const [name, setName] = createSignal("");
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const problem = () => (name().trim() === "" ? undefined : checkVolumeName(name().trim()));
  const at = (...pointers: string[]) => pointers.map((x) => fieldError(error(), x)).find(Boolean);
  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    if (!file() || problem()) return;
    setBusy(true);
    try {
      const v = await importVolume(p.env, file()!, name().trim() || undefined);
      void qc.invalidateQueries({ queryKey: keys.volumesEnv(p.env) });
      void qc.invalidateQueries({ queryKey: keys.volumesOverview });
      toast({ kind: "success", text: `Volume ${v.name} imported` });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form class="stack" onSubmit={submit} noValidate aria-label="Import a volume" data-testid="vol-import-form">
      <div class="field">
        <label for="vol-import-file">Archive</label>
        <input
          id="vol-import-file"
          class="input"
          type="file"
          accept=".gz,.tgz,.xz,.txz,.zst,.tzst,.tar,application/gzip,application/x-xz,application/zstd,application/x-tar"
          data-testid="vol-import-file"
          aria-invalid={at("/archive") ? "true" : undefined}
          onChange={(e) => (setFile(e.currentTarget.files?.[0]), setError(undefined))}
        />
        <span class={at("/archive") ? "field-error" : "hint"} data-testid="vol-import-archive-hint">
          {at("/archive") ?? "A file that Export made: a .tar.gz (a .tar.xz or .tar.zst is taken too)."}
        </span>
      </div>
      <div class="field">
        <label for="vol-import-name">Name</label>
        <input
          id="vol-import-name"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          placeholder="the archive's own name"
          value={name()}
          aria-invalid={problem() || at("/name") ? "true" : undefined}
          onInput={(e) => (setName(e.currentTarget.value), setError(undefined))}
        />
        <span class={problem() || at("/name") ? "field-error" : "hint"}>
          {problem() ?? at("/name") ?? "Leave it empty to keep the name the volume had."}
        </span>
      </div>
      <Show when={at("/archive", "/name") ? undefined : error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot
        onCancel={() => p.onDone()}
        submit="Import volume"
        busyWord="Importing..."
        busy={busy()}
        disabled={!file() || !!problem()}
      />
    </form>
  );
}

// ---- snapshots of a shared or config volume ----------------------------------------------------------------------------------

/** The machines that run and have the volume mounted: a shared volume can't be restored while any does (the daemon refuses, naming them). */
function runningMembers(env: Environment, v: Volume): string[] {
  if (v.kind !== "shared") return [];
  const running = new Set(env.machines.filter((m) => m.state === "running").map((m) => m.name));
  return v.attachments.filter((a) => a.state !== "detached" && running.has(a.machine)).map((a) => a.machine);
}

function Snapshots(p: { env: Environment; v: Volume }) {
  const qc = useQueryClient();
  const q = useVolumeSnapshots(
    () => p.env.name,
    () => p.v.name,
  );
  const [restoring, setRestoring] = createSignal<VolumeSnapshot>();
  const [deleting, setDeleting] = createSignal<VolumeSnapshot>();
  const refresh = () =>
    void qc.invalidateQueries({
      queryKey: keys.volumeSnapshots(p.env.name, p.v.name),
    });
  const running = () => runningMembers(p.env, p.v);
  const id = () => `vol-${p.v.name}`;
  return (
    <div class="vol-snaps stack tight" data-testid="vol-snaps">
      <div class="section-head">
        <h3 class="section-title">Snapshots</h3>
        <ModalButton
          testid="vol-snap-save-open"
          label={
            <>
              Save a snapshot...<span class="sr-only"> of {p.v.name}</span>
            </>
          }
          title={`Save a snapshot of ${p.v.name}`}
          description={
            <p class="hint">
              {p.v.kind === "shared"
                ? "Keeps the files as they are now, while the machines run. Restoring needs them stopped."
                : "Keeps the files as they are now. Restoring puts them back in the machines at once."}
            </p>
          }
        >
          {(done) => <SnapshotForm env={p.env.name} v={p.v} taken={(q.data ?? []).map((x) => x.name)} onDone={done} />}
        </ModalButton>
      </div>
      <Show when={q.isError}>
        <ErrorNotice error={q.error} />
      </Show>
      <Show
        when={(q.data ?? []).length > 0}
        fallback={
          <Show when={!q.isError && !q.isLoading}>
            <EmptyLine>No snapshots yet.</EmptyLine>
          </Show>
        }
      >
        <ul class="plain-list">
          <For each={q.data}>
            {(sn) => (
              <li class="row vol-file" data-testid={`vol-snap-${sn.name}`}>
                <strong class="mono">{sn.name}</strong>
                <span class="muted">
                  <Time iso={sn.created_at} />
                  <Show when={sn.files !== undefined}>
                    {" "}
                    &middot; {count(sn.files ?? 0, "file")}, {bytes(sn.size_bytes ?? 0)}
                  </Show>
                </span>
                <span class="row-inline">
                  <button
                    type="button"
                    class="btn small"
                    data-testid="vol-snap-restore"
                    onClick={() => setRestoring(sn)}
                    aria-describedby={id()}
                  >
                    Restore<span class="sr-only"> snapshot {sn.name}</span>
                  </button>
                  <button
                    type="button"
                    class="btn small danger"
                    data-testid="vol-snap-delete"
                    onClick={() => setDeleting(sn)}
                    aria-describedby={id()}
                  >
                    Delete<span class="sr-only"> snapshot {sn.name}</span>
                  </button>
                </span>
              </li>
            )}
          </For>
        </ul>
      </Show>
      <ConfirmDialog
        open={restoring() !== undefined}
        onClose={() => setRestoring(undefined)}
        title={`Restore ${restoring()?.name ?? ""}?`}
        confirmLabel="Restore"
        busyWord="Restoring..."
        danger
        onConfirm={async () => {
          const sn = restoring()!;
          await restoreVolumeSnapshot(p.env.name, p.v.name, sn.name);
          refresh();
          toast({
            kind: "success",
            text: `Volume ${p.v.name} is back to ${sn.name}`,
          });
        }}
      >
        <p>
          The files of <span class="mono">{p.v.name}</span> go back to what they were in snapshot{" "}
          <span class="mono">{restoring()?.name}</span>
          {restoring() ? (
            <>
              {" "}
              (saved <Time iso={restoring()!.created_at} />)
            </>
          ) : null}
          . Everything written since is lost; the snapshot stays.
        </p>
        <Show when={running().length > 0}>
          <p data-testid="vol-snap-running">
            <strong>
              <span class="mono">{joinNames(running())}</span> {running().length === 1 ? "is" : "are"} running and{" "}
              {running().length === 1 ? "has" : "have"} this volume.
            </strong>{" "}
            A shared volume is restored only while no machine that has it runs, and wei stops none: stop{" "}
            {running().length === 1 ? "it" : "them"} first, then restore.
          </p>
        </Show>
        <Show when={p.v.kind === "config"}>
          <p class="hint">The machines that have the volume get the files again at once.</p>
        </Show>
      </ConfirmDialog>
      <ConfirmDialog
        open={deleting() !== undefined}
        onClose={() => setDeleting(undefined)}
        title={`Delete the snapshot ${deleting()?.name ?? ""}?`}
        confirmLabel="Delete the snapshot"
        busyWord="Deleting..."
        danger
        onConfirm={async () => {
          const sn = deleting()!;
          await deleteVolumeSnapshot(p.env.name, p.v.name, sn.name);
          refresh();
          toast({ kind: "success", text: `Snapshot ${sn.name} deleted` });
        }}
      >
        <p>
          This deletes snapshot <span class="mono">{deleting()?.name}</span> of {p.v.name}. The volume itself is not
          changed. It can't be undone.
        </p>
      </ConfirmDialog>
    </div>
  );
}

function SnapshotForm(p: { env: string; v: Volume; taken: string[]; onDone: () => void }) {
  const qc = useQueryClient();
  const [name, setName] = createSignal("");
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const problem = () => {
    const n = name().trim();
    if (n === "") return undefined;
    if (!new RegExp(`^${NAME_PATTERN}$`).test(n)) return NAME_HINT;
    if (p.taken.includes(n)) return `The volume has a snapshot named ${n}.`;
    return undefined;
  };
  const at = () => fieldError(error(), "/name");
  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    if (!name().trim() || problem()) return;
    setBusy(true);
    try {
      await saveVolumeSnapshot(p.env, p.v.name, name().trim());
      void qc.invalidateQueries({
        queryKey: keys.volumeSnapshots(p.env, p.v.name),
      });
      toast({
        kind: "success",
        text: `Snapshot ${name().trim()} of ${p.v.name} saved`,
      });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form class="stack" onSubmit={submit} noValidate aria-label="Save a snapshot" data-testid="vol-snap-form">
      <div class="field">
        <label for="vol-snap-name">Name</label>
        <input
          id="vol-snap-name"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          placeholder="before-upgrade"
          value={name()}
          aria-invalid={problem() || at() ? "true" : undefined}
          onInput={(e) => (setName(e.currentTarget.value), setError(undefined))}
        />
        <span class={problem() || at() ? "field-error" : "hint"}>{problem() ?? at() ?? NAME_HINT}</span>
      </div>
      <Show when={error() && !at()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot
        onCancel={() => p.onDone()}
        submit="Save snapshot"
        busyWord="Saving..."
        busy={busy()}
        disabled={!name().trim() || !!problem()}
      />
    </form>
  );
}

// ---- files of a config or secret volume -----------------------------------------------------------------------------------

function Files(p: { env: string; v: Volume }) {
  const qc = useQueryClient();
  const id = () => `vol-${p.v.name}`;
  const secret = () => p.v.kind === "secret";
  const [editing, setEditing] = createSignal<{ key?: string }>();
  const [removing, setRemoving] = createSignal<string>();
  const keysOf = () => (p.v.files ?? []).map((f) => f.key);
  // What was chosen or dropped, to be reviewed before anything is sent.
  const [picked, setPicked] = createSignal<{
    files: Candidate[];
    truncated: boolean;
  }>();
  const [reading, setReading] = createSignal(false);
  const [dragging, setDragging] = createSignal(false);
  let over = 0; // dragenter and dragleave come for every child of the target: count them
  let filesInput!: HTMLInputElement;
  let folderInput!: HTMLInputElement;
  let menuHost: HTMLSpanElement | undefined;
  const carries = (e: DragEvent) => Array.from(e.dataTransfer?.types ?? []).includes("Files");
  const stopDrag = () => {
    over = 0;
    setDragging(false);
  };
  async function take(read: Promise<{ files: Candidate[]; truncated: boolean }>) {
    setReading(true);
    try {
      setPicked(await read);
    } catch (e) {
      toast({
        kind: "error",
        text: `Couldn't read what you chose. ${describeError(e)}`,
      });
    } finally {
      setReading(false);
    }
  }
  function onDrop(e: DragEvent) {
    if (!carries(e)) return;
    e.preventDefault();
    stopDrag();
    const dt = e.dataTransfer!;
    // The entries must be taken now: the list of items is empty once the handler has returned.
    const entries = Array.from(dt.items ?? [])
      .filter((i) => i.kind === "file")
      .map((i) => i.webkitGetAsEntry?.() as FsEntry | null | undefined)
      .filter((x): x is FsEntry => !!x);
    const flat = Array.from(dt.files ?? []);
    void take(
      entries.length > 0 ? walkEntries(entries) : Promise.resolve({ files: fromFileList(flat), truncated: false }),
    );
  }
  const chosen = (e: Event & { currentTarget: HTMLInputElement }) => {
    const list = Array.from(e.currentTarget.files ?? []);
    e.currentTarget.value = "";
    if (list.length > 0) void take(Promise.resolve({ files: fromFileList(list), truncated: false }));
  };
  return (
    <div
      class="vol-files"
      classList={{ "vol-dropping": dragging() }}
      data-testid="vol-files"
      onDragEnter={(e) => {
        if (!carries(e)) return;
        e.preventDefault();
        over++;
        setDragging(true);
      }}
      onDragOver={(e) => {
        if (!carries(e)) return;
        e.preventDefault();
        if (e.dataTransfer) e.dataTransfer.dropEffect = "copy";
      }}
      onDragLeave={() => {
        if (--over <= 0) stopDrag();
      }}
      onDrop={onDrop}
    >
      <div class="section-head">
        <h3 class="section-title">Files</h3>
        <span class="row-inline">
          <button type="button" class="btn small primary" data-testid="vol-file-add" onClick={() => setEditing({})}>
            Add a file...
          </button>
          <span class="add-box-menu" ref={(el) => (menuHost = el)}>
            <DropdownMenu placement="bottom-end" modal={false}>
              <DropdownMenu.Trigger class="btn small" data-testid="vol-upload" aria-describedby={`${id()}-drop`}>
                Upload... <IconChevron size={12} />
              </DropdownMenu.Trigger>
              <DropdownMenu.Portal mount={menuHost}>
                <DropdownMenu.Content class="menu">
                  <DropdownMenu.Item class="menu-item" onSelect={() => filesInput.click()}>
                    <span>Files...</span>
                  </DropdownMenu.Item>
                  <DropdownMenu.Item class="menu-item" onSelect={() => folderInput.click()}>
                    <span>A folder...</span>
                  </DropdownMenu.Item>
                </DropdownMenu.Content>
              </DropdownMenu.Portal>
            </DropdownMenu>
          </span>
        </span>
        <input
          ref={filesInput}
          type="file"
          multiple
          hidden
          tabindex="-1"
          aria-hidden="true"
          data-testid="vol-upload-files-input"
          onChange={chosen}
        />
        <input
          ref={(el) => {
            folderInput = el;
            el.webkitdirectory = true;
          }}
          type="file"
          hidden
          tabindex="-1"
          aria-hidden="true"
          data-testid="vol-upload-folder-input"
          onChange={chosen}
        />
      </div>
      <Show when={dragging()}>
        <div class="vol-drop-hint" aria-hidden="true" data-testid="vol-drop-hint">
          Drop files or a folder here to upload them to {p.v.name}
        </div>
      </Show>
      <p class="hint" id={`${id()}-drop`}>
        You can drop files or a folder on this list too. A folder's files go in by their own names; a file in a
        subfolder is not taken.
      </p>
      <Show when={reading()}>
        <p class="hint" role="status">
          Reading what you chose...
        </p>
      </Show>
      <Show when={(p.v.files ?? []).length > 0} fallback={<EmptyLine>No files yet.</EmptyLine>}>
        <ul class="plain-list">
          <For each={p.v.files}>
            {(f) => (
              <li class="row vol-file" data-testid={`vol-file-${f.key}`}>
                <strong class="mono">{f.key}</strong>
                <span class="muted">{bytes(f.size_bytes)}</span>
                <Show when={secret()}>
                  <Badge tone="ok">set</Badge>
                </Show>
                <span class="row-inline">
                  <button type="button" class="btn small" onClick={() => setEditing({ key: f.key })}>
                    {secret() ? "Replace" : "Edit"}
                    <span class="sr-only"> {f.key}</span>
                  </button>
                  <button type="button" class="btn small danger" onClick={() => setRemoving(f.key)}>
                    Remove<span class="sr-only"> {f.key}</span>
                  </button>
                </span>
              </li>
            )}
          </For>
        </ul>
      </Show>
      <Show when={secret()}>
        <p class="hint">
          The values are kept by the daemon and written into the machines. They are never shown again here, in the
          command line or in the audit.
        </p>
      </Show>
      <Modal
        open={editing() !== undefined}
        onClose={() => setEditing(undefined)}
        title={editing()?.key ? `${secret() ? "Replace" : "Edit"} ${editing()!.key}` : `Add a file to ${p.v.name}`}
      >
        <Show when={editing()}>
          {(ed) => (
            <FileForm env={p.env} v={p.v} existing={ed().key} taken={keysOf()} onDone={() => setEditing(undefined)} />
          )}
        </Show>
      </Modal>
      <Modal
        open={picked() !== undefined}
        onClose={() => setPicked(undefined)}
        title={`Upload to ${p.v.name}`}
        description={
          <p class="hint">
            Nothing is sent until you have seen every file here. All of them go in one request: if anything is wrong,
            nothing changes.
          </p>
        }
      >
        <Show when={picked()}>
          {(pk) => <UploadReview env={p.env} v={p.v} picked={pk()} onDone={() => setPicked(undefined)} />}
        </Show>
      </Modal>
      <ConfirmDialog
        open={removing() !== undefined}
        onClose={() => setRemoving(undefined)}
        title={`Remove ${removing() ?? ""}?`}
        confirmLabel="Remove the file"
        busyWord="Removing..."
        danger
        onConfirm={async () => {
          await removeVolumeFile(p.env, p.v.name, removing()!);
          void qc.invalidateQueries({ queryKey: keys.volumesEnv(p.env) });
          toast({ kind: "success", text: `${removing()} removed` });
        }}
      >
        <p>The machines that have {p.v.name} lose the file at once.</p>
      </ConfirmDialog>
    </div>
  );
}

const SHOWN_ROWS = 500;

/**
 * What an upload of files or a folder would do, one row for each file: what it adds, what it replaces and what can't be taken, with the
 * reason. Nothing goes until the person says so, and then everything goes in one request (`PATCH` of the volume's files), which the daemon
 * applies whole or not at all. The values are read when the request is made and live only in the request.
 */
function UploadReview(p: {
  env: string;
  v: Volume;
  picked: { files: Candidate[]; truncated: boolean };
  onDone: () => void;
}) {
  const qc = useQueryClient();
  const [skip, setSkip] = createSignal(false);
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const rv = createMemo(() => review(p.picked.files, p.v.kind, p.v.files ?? []));
  const refused = () => rv().rows.filter((r) => r.refused);
  const ready = () => rv().problems.length === 0 && rv().ok.length > 0 && (refused().length === 0 || skip());
  async function send() {
    setError(undefined);
    setBusy(true);
    try {
      const n = rv().ok.length;
      await updateVolume(p.env, p.v.name, {
        files: await requestFiles(rv().ok),
      });
      void qc.invalidateQueries({ queryKey: keys.volumesEnv(p.env) });
      void qc.invalidateQueries({
        queryKey: keys.volumeFiles(p.env, p.v.name),
      });
      toast({
        kind: "success",
        text: `${count(n, "file")} uploaded to ${p.v.name}`,
      });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <div class="stack" data-testid="vol-upload-review">
      <p data-testid="vol-upload-summary" role="status">
        {count(rv().rows.length, "file")}
        <Show when={refused().length > 0}>: {refused().length} can't be taken</Show>
        <Show when={p.picked.truncated}>
          {" "}
          (the folder has more files than are read here, so the rest are not listed)
        </Show>
      </p>
      <For each={rv().problems}>
        {(m) => (
          <p class="field-error" role="alert" data-testid="vol-upload-problem">
            {m}
          </p>
        )}
      </For>
      <Show when={rv().rows.length > 0}>
        <div class="table-wrap boxed" tabindex="0" role="region" aria-label="The files to upload, scrolls sideways">
          <table class="t vol-upload-table">
            <caption class="sr-only">Files to upload to {p.v.name}</caption>
            <thead>
              <tr>
                <th scope="col">File</th>
                <th scope="col">Size</th>
                <th scope="col">What happens</th>
              </tr>
            </thead>
            <tbody>
              <For each={rv().rows.slice(0, SHOWN_ROWS)}>
                {(r) => (
                  <tr data-testid="vol-upload-row" data-key={r.key} data-state={r.refused ? "refused" : r.action}>
                    <td>
                      <span class="mono vol-machine">{plain(r.key)}</span>
                      <Show when={r.path !== r.key}>
                        <div class="muted mono vol-path">{plain(r.path)}</div>
                      </Show>
                    </td>
                    <td class="nowrap">{bytes(r.size)}</td>
                    <td>
                      <Show
                        when={r.refused}
                        fallback={
                          <Badge tone={r.action === "replace" ? "warn" : "ok"}>
                            {r.action === "replace" ? "Replaces the file" : "New file"}
                          </Badge>
                        }
                      >
                        {(why) => (
                          <>
                            <Badge tone="bad">Can't be taken</Badge>
                            <div class="hint">{why()}</div>
                          </>
                        )}
                      </Show>
                    </td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </div>
        <Show when={rv().rows.length > SHOWN_ROWS}>
          <p class="hint">
            {rv().rows.length - SHOWN_ROWS} more files are not listed here; they are checked the same way.
          </p>
        </Show>
      </Show>
      <Show when={refused().length > 0}>
        <label class="check">
          <input
            type="checkbox"
            data-testid="vol-upload-skip"
            checked={skip()}
            onChange={(e) => setSkip(e.currentTarget.checked)}
          />{" "}
          Leave out the {count(refused().length, "file")} that can't be taken, and upload the others
        </label>
      </Show>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot
        onCancel={p.onDone}
        submit={`Upload ${count(rv().ok.length, "file")}`}
        busyWord="Uploading..."
        busy={busy()}
        disabled={!ready()}
        onSubmit={() => void send()}
      />
    </div>
  );
}

/**
 * Adds or changes one file. A config file's text is shown and edited here; a secret's value is typed into a password box, and is wiped from the form as soon as the request has been sent, whatever the answer.
 */
function FileForm(p: { env: string; v: Volume; existing?: string; taken: string[]; onDone: () => void }) {
  const qc = useQueryClient();
  const secret = () => p.v.kind === "secret";
  const editing = () => p.existing !== undefined;
  const current = useVolumeFiles(
    () => p.env,
    () => p.v.name,
    () => editing() && !secret(),
  );
  const [key, setKey] = createSignal(p.existing ?? "");
  const [text, setText] = createSignal<string>();
  const [local, setLocal] = createSignal<{ field: string; reason: string }>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const stored = () => current.data?.files.find((f) => f.key === p.existing);
  const shown = () => text() ?? stored()?.content ?? "";
  const binary = () => stored()?.content_base64 !== undefined && text() === undefined;
  const at = (field: string, ...pointers: string[]) =>
    (local()?.field === field ? local()!.reason : undefined) ??
    pointers.map((x) => fieldError(error(), x)).find(Boolean);

  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    const k = key();
    const bad = editing() ? undefined : checkFileKey(k, p.v.kind, p.taken);
    if (bad) return setLocal({ field: "key", reason: bad });
    const body = { content: shown() };
    if (secret() && (text() ?? "") === "")
      return setLocal({
        field: "value",
        reason: "Give the value.",
      });
    if (new Blob([body.content]).size > MAX_FILE_BYTES * 1.4)
      return setLocal({
        field: "value",
        reason: `A file of a volume is at most ${MAX_FILE_BYTES} bytes.`,
      });
    setLocal(undefined);
    setBusy(true);
    try {
      await setVolumeFile(p.env, p.v.name, k, body);
      void qc.invalidateQueries({ queryKey: keys.volumesEnv(p.env) });
      void qc.invalidateQueries({
        queryKey: keys.volumeFiles(p.env, p.v.name),
      });
      toast({
        kind: "success",
        text: `${k} ${editing() ? "changed" : "added"}`,
      });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      // Whatever was typed as a value goes: the request has been sent.
      if (secret()) setText("");
      setBusy(false);
    }
  }

  const elsewhere = () => {
    const e = error();
    return e instanceof ApiError &&
      e.fields.length > 0 &&
      e.fields.every((f) => /^(\/key|\/content|\/files)/.test(f.pointer))
      ? undefined
      : e;
  };

  return (
    <form
      class="stack"
      onSubmit={submit}
      noValidate
      aria-label={editing() ? "Change the file" : "Add a file"}
      data-testid="vol-file-form"
    >
      <div class="field">
        <label for="vol-file-key">File name</label>
        <input
          id="vol-file-key"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          readOnly={editing()}
          placeholder={secret() ? "token" : "app.yml"}
          value={key()}
          aria-invalid={at("key", "/key", "/files/0/key") ? "true" : undefined}
          aria-describedby="vol-file-key-msg"
          onInput={(e) => {
            setKey(e.currentTarget.value);
            setLocal(undefined);
          }}
        />
        <span id="vol-file-key-msg" class={at("key", "/key", "/files/0/key") ? "field-error" : "hint"}>
          {at("key", "/key", "/files/0/key") ??
            "One name, in any script, with spaces if you like; not a path, and not a name that Windows can't keep. It appears under the volume's path in each machine."}
        </span>
      </div>
      <div class="field">
        <Show
          when={secret()}
          fallback={
            <>
              <label for="vol-file-text">Contents</label>
              <textarea
                id="vol-file-text"
                class="input mono vol-text"
                rows={10}
                spellcheck={false}
                autocomplete="off"
                disabled={binary()}
                value={shown()}
                aria-invalid={at("value", "/content", "/files/0/content") ? "true" : undefined}
                onInput={(e) => {
                  setText(e.currentTarget.value);
                  setLocal(undefined);
                }}
              />
              <Show when={binary()}>
                <span class="hint">This file is not text: use Upload... in the Files list to replace it.</span>
              </Show>
            </>
          }
        >
          <label for="vol-file-value">{editing() ? `New value for ${p.existing}` : "Value"}</label>
          <input
            id="vol-file-value"
            class="input mono"
            type="password"
            autocomplete="new-password"
            spellcheck={false}
            autocapitalize="off"
            data-lpignore="true"
            data-1p-ignore="true"
            data-secret=""
            value={text() ?? ""}
            aria-invalid={at("value", "/content", "/files/0/content") ? "true" : undefined}
            aria-describedby="vol-file-value-hint"
            onInput={(e) => {
              setText(e.currentTarget.value);
              setLocal(undefined);
            }}
          />
          <span id="vol-file-value-hint" class="hint">
            Kept by the daemon and never shown again. For a value of several lines (a key), use Upload... in the Files
            list.
          </span>
        </Show>
        <Show when={at("value", "/content", "/content_base64", "/files/0/content")}>
          <span class="field-error" role="alert">
            {at("value", "/content", "/content_base64", "/files/0/content")}
          </span>
        </Show>
      </div>
      <Show when={elsewhere()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <Show when={secret() && error()}>
        <span class="hint" role="status">
          The value is cleared from this form once the request is sent: enter it again to retry.
        </span>
      </Show>
      <DialogFoot
        onCancel={() => p.onDone()}
        submit={editing() ? "Save" : "Add file"}
        busyWord={editing() ? "Saving..." : "Adding..."}
        busy={busy()}
      />
    </form>
  );
}

// ---- making a volume and adding a member ---------------------------------------------------------------------------------

function parseSize(s: string): { bytes?: number; error?: string } {
  const t = s.trim();
  if (!t) return {};
  const m = /^(\d+(?:\.\d+)?)\s*(k|m|g|t)?i?b?$/i.exec(t);
  if (!m) return { error: "Give a size such as 512MiB or 2GiB." };
  const mul = { "": 1, k: 1 << 10, m: 1 << 20, g: 2 ** 30, t: 2 ** 40 }[
    (m[2] ?? "").toLowerCase() as "" | "k" | "m" | "g" | "t"
  ];
  return { bytes: Math.round(Number(m[1]) * mul) };
}

function VolumeForm(p: { env: string; machines: string[]; onDone: () => void }) {
  const qc = useQueryClient();
  const [name, setName] = createSignal("");
  const [kind, setKind] = createSignal<VolumeKind>("shared");
  const [size, setSize] = createSignal("");
  const [members, setMembers] = createSignal("");
  const [local, setLocal] = createSignal<{ field: string; reason: string }>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const at = (field: string, ...pointers: string[]) =>
    (local()?.field === field ? local()!.reason : undefined) ??
    pointers.map((x) => fieldError(error(), x)).find(Boolean);
  const elsewhere = () => {
    const e = error();
    return e instanceof ApiError &&
      e.fields.length > 0 &&
      e.fields.every((f) => /^\/(name|kind|size_bytes|members)/.test(f.pointer))
      ? undefined
      : e;
  };
  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    const bad = checkVolumeName(name());
    if (bad) return setLocal({ field: "name", reason: bad });
    const sz = parseSize(size());
    if (sz.error) return setLocal({ field: "size", reason: sz.error });
    const list = members()
      .split(/[\s,]+/)
      .filter(Boolean);
    setLocal(undefined);
    setBusy(true);
    try {
      await createVolume(p.env, {
        name: name(),
        kind: kind(),
        ...(kind() === "shared" && sz.bytes ? { size_bytes: sz.bytes } : {}),
        members: list.map((m) => ({ machine: m })),
      });
      void qc.invalidateQueries({ queryKey: keys.volumesEnv(p.env) });
      toast({ kind: "success", text: `Volume ${name()} made` });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form class="stack" onSubmit={submit} noValidate aria-label="Add a volume" data-testid="vol-form">
      <div class="field">
        <label for="vol-name">Name</label>
        <input
          id="vol-name"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          placeholder="data"
          value={name()}
          aria-invalid={at("name", "/name") ? "true" : undefined}
          onInput={(e) => (setName(e.currentTarget.value), setLocal(undefined))}
        />
        <Show when={at("name", "/name")}>
          <span class="field-error">{at("name", "/name")}</span>
        </Show>
      </div>
      <div class="field">
        <label for="vol-kind">Kind</label>
        <select
          id="vol-kind"
          class="select"
          value={kind()}
          onChange={(e) => setKind(e.currentTarget.value as VolumeKind)}
        >
          <option value="shared">Shared: a folder the machines share</option>
          <option value="config">Config: files the machines get, read-only</option>
          <option value="secret">Secret: like config, values never shown again</option>
        </select>
        <span class="hint">{KIND_WORDS[kind()]}</span>
      </div>
      <Show when={kind() === "shared"}>
        <div class="field">
          <label for="vol-size">Size</label>
          <input
            id="vol-size"
            class="input mono"
            autocomplete="off"
            placeholder="1GiB"
            value={size()}
            aria-invalid={at("size", "/size_bytes") ? "true" : undefined}
            onInput={(e) => (setSize(e.currentTarget.value), setLocal(undefined))}
          />
          <span class={at("size", "/size_bytes") ? "field-error" : "hint"}>
            {at("size", "/size_bytes") ?? "The most it holds; the default is 1GiB."}
          </span>
        </div>
      </Show>
      <div class="field">
        <label for="vol-members">Machines that have it</label>
        <input
          id="vol-members"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          list="vol-machines"
          placeholder={p.machines.join(", ") || "web, db*"}
          value={members()}
          aria-invalid={at("members", "/members") ? "true" : undefined}
          onInput={(e) => (setMembers(e.currentTarget.value), setLocal(undefined))}
        />
        <datalist id="vol-machines">
          <For each={p.machines}>{(m) => <option value={m} />}</For>
        </datalist>
        <span class={at("members", "/members") ? "field-error" : "hint"}>
          {at("members", "/members") ?? "Names or patterns with * and ?, separated by commas. You can add more later."}
        </span>
      </div>
      <Show when={elsewhere()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot onCancel={() => p.onDone()} submit="Add volume" busyWord="Adding..." busy={busy()} />
    </form>
  );
}

function MemberForm(p: { env: string; v: Volume; machines: string[]; onDone: () => void }) {
  const qc = useQueryClient();
  const files = () => isFiles(p.v);
  const [machine, setMachine] = createSignal("");
  const [path, setPath] = createSignal("");
  const [access, setAccess] = createSignal<"rw" | "ro">("rw");
  const [onDemand, setOnDemand] = createSignal(false);
  const [owner, setOwner] = createSignal("");
  const [mode, setMode] = createSignal("");
  const [local, setLocal] = createSignal<{ field: string; reason: string }>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const at = (field: string, ...pointers: string[]) =>
    (local()?.field === field ? local()!.reason : undefined) ??
    pointers.map((x) => fieldError(error(), x)).find(Boolean);
  const elsewhere = () => {
    const e = error();
    return e instanceof ApiError &&
      e.fields.length > 0 &&
      e.fields.every((f) => /^\/(machine|path|access|mount|owner|mode)/.test(f.pointer))
      ? undefined
      : e;
  };
  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    if (!machine().trim())
      return setLocal({
        field: "machine",
        reason: "Name a machine, or a pattern such as web*.",
      });
    const bp = checkMemberPath(path());
    if (bp) return setLocal({ field: "path", reason: bp });
    const bm = checkMode(mode());
    if (bm) return setLocal({ field: "mode", reason: bm });
    setLocal(undefined);
    const body: VolumeMemberSpec = {
      machine: machine().trim(),
      ...(path() ? { path: path() } : {}),
      ...(!files() && access() === "ro" ? { access: "ro" as const } : {}),
      ...(onDemand() ? { mount: "on_demand" as const } : {}),
      ...(files() && owner() ? { owner: owner() } : {}),
      ...(files() && mode() ? { mode: mode() } : {}),
    };
    setBusy(true);
    try {
      await addVolumeMember(p.env, p.v.name, body);
      void qc.invalidateQueries({ queryKey: keys.volumesEnv(p.env) });
      toast({ kind: "success", text: `${body.machine} has ${p.v.name}` });
      p.onDone();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <form class="stack" onSubmit={submit} noValidate aria-label="Add a member" data-testid="vol-member-form">
      <div class="field">
        <label for="vol-m-machine">Machine</label>
        <input
          id="vol-m-machine"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          list="vol-m-machines"
          placeholder="web"
          value={machine()}
          aria-invalid={at("machine", "/machine") ? "true" : undefined}
          onInput={(e) => (setMachine(e.currentTarget.value), setLocal(undefined))}
        />
        <datalist id="vol-m-machines">
          <For each={p.machines}>{(m) => <option value={m} />}</For>
        </datalist>
        <span class={at("machine", "/machine") ? "field-error" : "hint"}>
          {at("machine", "/machine") ?? "A name, or a pattern with * and ?."}
        </span>
      </div>
      <div class="field">
        <label for="vol-m-path">Path in the machine</label>
        <input
          id="vol-m-path"
          class="input mono"
          autocomplete="off"
          spellcheck={false}
          placeholder={`/mnt/volumes/${p.v.name}`}
          value={path()}
          aria-invalid={at("path", "/path") ? "true" : undefined}
          onInput={(e) => (setPath(e.currentTarget.value), setLocal(undefined))}
        />
        <span class={at("path", "/path") ? "field-error" : "hint"}>
          {at("path", "/path") ?? "Not a system directory such as /etc or /usr."}
        </span>
      </div>
      <Show when={!files()}>
        <div class="field">
          <label for="vol-m-access">Access</label>
          <select
            id="vol-m-access"
            class="select"
            value={access()}
            onChange={(e) => setAccess(e.currentTarget.value as "rw" | "ro")}
          >
            <option value="rw">Read-write</option>
            <option value="ro">Read-only</option>
          </select>
        </div>
      </Show>
      <Show when={files()}>
        <div class="net-opt-grid">
          <div class="field">
            <label for="vol-m-owner">Owner of the files</label>
            <input
              id="vol-m-owner"
              class="input mono"
              autocomplete="off"
              spellcheck={false}
              placeholder="root"
              value={owner()}
              onInput={(e) => setOwner(e.currentTarget.value)}
            />
          </div>
          <div class="field">
            <label for="vol-m-mode">Mode</label>
            <input
              id="vol-m-mode"
              class="input mono"
              autocomplete="off"
              spellcheck={false}
              placeholder={p.v.kind === "secret" ? "0400" : "0444"}
              value={mode()}
              aria-invalid={at("mode", "/mode") ? "true" : undefined}
              onInput={(e) => (setMode(e.currentTarget.value), setLocal(undefined))}
            />
            <Show when={at("mode", "/mode")}>
              <span class="field-error">{at("mode", "/mode")}</span>
            </Show>
          </div>
        </div>
      </Show>
      <label class="check">
        <input type="checkbox" checked={onDemand()} onChange={(e) => setOnDemand(e.currentTarget.checked)} />
        <span>
          Only when the machine asks (<code class="mono">wei-agent volume mount</code>) or you mount it
        </span>
      </label>
      <Show when={elsewhere()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot onCancel={() => p.onDone()} submit="Add member" busyWord="Adding..." busy={busy()} />
    </form>
  );
}
