import { createMemo, createSignal, For, Show } from "solid-js";
import { deleteEnvSnapshot, notifyStarted, restoreEnvSnapshot, saveEnvSnapshot } from "../api/actions";
import { fieldError } from "../api/client";
import { useEnvironmentSnapshots } from "../api/queries";
import type { Environment, EnvironmentSnapshot, Machine } from "../api/types";
import { joinNames, NAME_HINT, NAME_PATTERN, nameProblem } from "../lib/names";
import { plural } from "../lib/words";
import { ConfirmDialog, ErrorNotice } from "./Modal";
import { Badge, EmptyLine, Loading, Notice, OpLink, Time } from "./ui";

const exists = (m: Machine) => m.state !== "not_created";
const names = (list: Machine[]) => list.map((m) => m.name);
const Names = (p: { list: string[] }) => <span class="mono">{joinNames(p.list)}</span>;

/** Why an action over these machines can't start now, if it can't. */
function blocker(env: Environment, machines: string[]): { reason: string; operation: string } | undefined {
  if (!machines.length)
    return {
      reason: "No machine exists yet. Bring the environment up first.",
      operation: "",
    };
  const busy = env.machines.filter((m) => machines.includes(m.name) && m.operation);
  if (!busy.length) return undefined;
  return {
    reason: `${joinNames(names(busy))} ${plural(busy.length, "is", "are")} busy with another operation.`,
    operation: busy[0]?.operation ?? "",
  };
}

export function EnvSnapshots(p: { env: Environment }) {
  const q = useEnvironmentSnapshots(() => p.env.name);
  const present = createMemo(() => p.env.machines.filter(exists));
  const [restoring, setRestoring] = createSignal<EnvironmentSnapshot>();
  const [deleting, setDeleting] = createSignal<EnvironmentSnapshot>();
  return (
    <section class="card">
      <SaveForm env={p.env} present={names(present())} snapshots={q.data ?? []} />
      <Show
        when={!q.isLoading}
        fallback={
          <div class="card-body">
            <Loading what="snapshots" />
          </div>
        }
      >
        <Show when={q.isError}>
          <div class="card-body">
            <Notice tone="bad" role="alert">
              Couldn't load snapshots. {q.error?.message}
            </Notice>
          </div>
        </Show>
        <Show
          when={q.data?.length}
          fallback={
            <Show when={!q.isError}>
              <EmptyLine card>No snapshots yet.</EmptyLine>
            </Show>
          }
        >
          <div class="table-wrap">
            <table class="t act-end">
              <caption class="sr-only">Saved snapshots</caption>
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col" class="hide-sm">
                    Created
                  </th>
                  <th scope="col">Machines</th>
                  <th scope="col">
                    <span class="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                <For each={q.data}>
                  {(s) => (
                    <Row env={p.env} s={s} present={names(present())} onRestore={setRestoring} onDelete={setDeleting} />
                  )}
                </For>
              </tbody>
            </table>
          </div>
        </Show>
      </Show>
      <RestoreDialog
        env={p.env.name}
        s={restoring()}
        present={names(present())}
        onClose={() => setRestoring(undefined)}
      />
      <DeleteDialog env={p.env.name} s={deleting()} onClose={() => setDeleting(undefined)} />
    </section>
  );
}

function SaveForm(p: { env: Environment; present: string[]; snapshots: EnvironmentSnapshot[] }) {
  const [name, setName] = createSignal("");
  const [pause, setPause] = createSignal(true);
  const [force, setForce] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  const blocked = () => blocker(p.env, p.present);
  const taken = () => p.snapshots.find((s) => s.name === name().trim());

  async function save(e: Event) {
    e.preventDefault();
    setPending(true);
    setError(undefined);
    try {
      notifyStarted(
        `Saving snapshot ${name().trim()}`,
        await saveEnvSnapshot(p.env.name, name().trim(), {
          force: force(),
          pause: pause(),
        }),
      );
      setName("");
      setForce(false);
    } catch (err) {
      setError(err);
    } finally {
      setPending(false);
    }
  }

  return (
    <form class="card-body stack snap-form" onSubmit={save} aria-label="Save a snapshot">
      <p class="muted">
        Saves every machine that exists under one name, or none of them if one fails. A snapshot holds files, not
        running programs.
      </p>
      <div class="row row-end">
        <div class="field grow">
          <label for="envsnap-name">Name</label>
          <input
            id="envsnap-name"
            class="input mono"
            required
            pattern={NAME_PATTERN}
            placeholder="before-upgrade"
            autocomplete="off"
            value={name()}
            onInput={(e) => setName(e.currentTarget.value)}
            disabled={!!blocked()}
            aria-describedby="envsnap-hint"
            aria-invalid={fieldError(error(), "/snapshot") || nameProblem(name().trim()) ? "true" : undefined}
          />
        </div>
        <button
          type="submit"
          class="btn primary"
          disabled={
            !!blocked() || pending() || !name().trim() || !!nameProblem(name().trim()) || (!!taken() && !force())
          }
        >
          Save snapshot
        </button>
      </div>
      <span id="envsnap-hint" class="hint">
        {NAME_HINT}
      </span>
      <Show when={nameProblem(name().trim())}>
        {(r) => (
          <span class="field-error" role="alert">
            {r()}
          </span>
        )}
      </Show>
      <label class="check">
        <input
          type="checkbox"
          checked={pause()}
          onChange={(e) => setPause(e.currentTarget.checked)}
          disabled={!!blocked()}
        />
        <span>Pause machines while saving, so they all show the same moment</span>
      </label>
      <Show when={taken()}>
        {(t) => (
          <label class="check">
            <input type="checkbox" checked={force()} onChange={(e) => setForce(e.currentTarget.checked)} />
            <span>
              A snapshot named <span class="mono">{t().name}</span> exists on{" "}
              <Names list={t().machines.map((m) => m.name)} />. Replace it.
            </span>
          </label>
        )}
      </Show>
      <Show when={blocked()}>
        {(b) => (
          <span class="hint">
            Saving is unavailable: {b().reason}
            <Show when={b().operation}>
              {" "}
              <OpLink id={b().operation} />
            </Show>
          </span>
        )}
      </Show>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
    </form>
  );
}

function Row(p: {
  env: Environment;
  s: EnvironmentSnapshot;
  present: string[];
  onRestore: (s: EnvironmentSnapshot) => void;
  onDelete: (s: EnvironmentSnapshot) => void;
}) {
  const have = () => p.s.machines.map((m) => m.name);
  const missing = () => p.present.filter((n) => !have().includes(n));
  const blocked = () => blocker(p.env, have());
  return (
    <tr>
      <td>
        <span class="mono">{p.s.name}</span>
        <div class="hint show-sm">
          <Time iso={p.s.created_at} />
        </div>
      </td>
      <td class="hide-sm">
        <Time iso={p.s.created_at} />
      </td>
      <td>
        <Names list={have()} />
        <Show when={missing().length}>
          <div class="row tight snap-missing">
            <Badge tone="warn">Incomplete</Badge>
            <span class="hint">
              Not on <Names list={missing()} />
            </span>
          </div>
        </Show>
      </td>
      <td>
        <span class="row-inline">
          <button
            type="button"
            class="btn small"
            disabled={!!blocked()}
            title={blocked()?.reason}
            onClick={() => p.onRestore(p.s)}
            aria-label={`Restore ${p.s.name}`}
          >
            Restore
          </button>
          <button
            type="button"
            class="btn small danger"
            disabled={!!blocked()}
            title={blocked()?.reason}
            onClick={() => p.onDelete(p.s)}
            aria-label={`Delete ${p.s.name}`}
          >
            Delete
          </button>
        </span>
      </td>
    </tr>
  );
}

function RestoreDialog(p: { env: string; s?: EnvironmentSnapshot; present: string[]; onClose: () => void }) {
  const have = () => p.s?.machines.map((m) => m.name) ?? [];
  const left = () => p.present.filter((n) => !have().includes(n));
  return (
    <ConfirmDialog
      open={!!p.s}
      onClose={p.onClose}
      title={`Restore ${p.s?.name ?? ""}?`}
      confirmLabel="Restore"
      busyWord="Restoring..."
      danger
      onConfirm={() =>
        restoreEnvSnapshot(p.env, p.s!.name, {
          machines: have(),
          start: true,
        }).then((op) => notifyStarted(`Restore of ${p.s?.name}`, op))
      }
    >
      <p>
        This stops <Names list={have()} /> in <span class="mono">{p.env}</span>, puts back the disks from snapshot{" "}
        <span class="mono">{p.s?.name}</span>
        {p.s ? (
          <>
            {" "}
            (saved <Time iso={p.s.created_at} />)
          </>
        ) : null}
        , and starts them again. Changes made since then are lost, and programs that were running stop.
      </p>
      <p>Shared folders aren't rolled back.</p>
      <Show when={left().length}>
        <p>
          <Names list={left()} /> {left().length === 1 ? "has" : "have"} no snapshot with this name and{" "}
          {left().length === 1 ? "is" : "are"} left as {left().length === 1 ? "it is" : "they are"}.
        </p>
      </Show>
    </ConfirmDialog>
  );
}

function DeleteDialog(p: { env: string; s?: EnvironmentSnapshot; onClose: () => void }) {
  const have = () => p.s?.machines.map((m) => m.name) ?? [];
  return (
    <ConfirmDialog
      open={!!p.s}
      onClose={p.onClose}
      title={`Delete ${p.s?.name ?? ""}?`}
      confirmLabel="Delete snapshot"
      busyWord="Deleting..."
      danger
      onConfirm={() =>
        deleteEnvSnapshot(p.env, p.s!.name).then((op) => notifyStarted(`Deleting snapshot ${p.s?.name}`, op))
      }
    >
      <p>
        This deletes snapshot <span class="mono">{p.s?.name}</span> from <Names list={have()} />. The machines
        themselves aren't changed. It can't be undone.
      </p>
    </ConfirmDialog>
  );
}
