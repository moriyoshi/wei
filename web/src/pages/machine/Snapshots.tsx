import { createSignal, For, Show } from "solid-js";
import { deleteSnapshot, notifyStarted, restoreSnapshot, saveSnapshot } from "../../api/actions";
import { fieldError } from "../../api/client";
import { useRuleContext, useSnapshots } from "../../api/queries";
import type { Environment, Machine, ProvisionMode, Snapshot } from "../../api/types";
import { ConfirmDialog, ErrorNotice } from "../../components/Modal";
import { EmptyLine, Loading, Notice, Time } from "../../components/ui";
import { NAME_HINT, NAME_PATTERN, nameProblem } from "../../lib/names";
import { machineActions } from "../../lib/rules";

export function Snapshots(p: { env: Environment; m: Machine }) {
  const q = useSnapshots(
    () => p.env.name,
    () => p.m.name,
  );
  const ctx = useRuleContext();
  const can = () => machineActions(p.m, ctx());
  const [name, setName] = createSignal("");
  const [force, setForce] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  const [restoring, setRestoring] = createSignal<Snapshot>();
  const [deleting, setDeleting] = createSignal<Snapshot>();
  const [start, setStart] = createSignal(true);
  const [mode, setMode] = createSignal<ProvisionMode>("auto");

  async function save(e: Event) {
    e.preventDefault();
    setPending(true);
    setError(undefined);
    try {
      notifyStarted(`Saving snapshot ${name()}`, await saveSnapshot(p.env.name, p.m.name, name().trim(), force()));
      setName("");
    } catch (err) {
      setError(err);
    } finally {
      setPending(false);
    }
  }
  const exists = () => q.data?.some((s) => s.name === name().trim());

  return (
    <div class="stack">
      <section class="card" aria-labelledby="snap-new">
        <h2 id="snap-new" class="card-head section-title">
          Save a snapshot
        </h2>
        <form class="card-body stack" onSubmit={save}>
          <div class="row row-end">
            <div class="field grow">
              <label for="snap-name">Name</label>
              <input
                id="snap-name"
                class="input mono"
                required
                pattern={NAME_PATTERN}
                placeholder="before-upgrade"
                autocomplete="off"
                value={name()}
                onInput={(e) => setName(e.currentTarget.value)}
                disabled={!can().snapshot.enabled}
                aria-describedby="snap-hint"
                aria-invalid={fieldError(error(), "/snapshot") || nameProblem(name().trim()) ? "true" : undefined}
              />
            </div>
            <button
              type="submit"
              class="btn primary"
              disabled={
                !can().snapshot.enabled ||
                pending() ||
                !name().trim() ||
                !!nameProblem(name().trim()) ||
                (exists() && !force())
              }
            >
              Save snapshot
            </button>
          </div>
          <span id="snap-hint" class="hint">
            {NAME_HINT}
          </span>
          <Show when={nameProblem(name().trim())}>
            {(r) => (
              <span class="field-error" role="alert">
                {r()}
              </span>
            )}
          </Show>
          <Show when={exists()}>
            <label class="check">
              <input type="checkbox" checked={force()} onChange={(e) => setForce(e.currentTarget.checked)} />
              <span>
                A snapshot named <span class="mono">{name().trim()}</span> exists. Replace it.
              </span>
            </label>
          </Show>
          <Show when={!can().snapshot.enabled}>
            <span class="hint">Saving is unavailable: {can().snapshot.reason}</span>
          </Show>
          <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
        </form>
      </section>

      <section class="card" aria-labelledby="snap-list">
        <h2 id="snap-list" class="card-head section-title">
          Snapshots
        </h2>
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
          <Show when={q.data?.length} fallback={<EmptyLine card>No snapshots yet.</EmptyLine>}>
            <div class="table-wrap">
              <table class="t act-end">
                <caption class="sr-only">Snapshots of this machine</caption>
                <thead>
                  <tr>
                    <th scope="col">Name</th>
                    <th scope="col">Created</th>
                    <th scope="col" class="hide-sm">
                      Kind
                    </th>
                    <th scope="col">
                      <span class="sr-only">Actions</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  <For each={q.data}>
                    {(s) => (
                      <tr>
                        <td>
                          <span class="mono">{s.name}</span>
                          <div class="hint show-sm">{s.stateful ? "With memory" : "Disk only"}</div>
                        </td>
                        <td>
                          <Time iso={s.created_at} />
                        </td>
                        <td class="hide-sm">{s.stateful ? "With memory" : "Disk only"}</td>
                        <td>
                          <span class="row-inline">
                            <button
                              type="button"
                              class="btn small"
                              disabled={!can().snapshot.enabled && !!p.m.operation}
                              title={p.m.operation ? "Busy with another operation." : undefined}
                              onClick={() => setRestoring(s)}
                              aria-label={`Restore ${s.name}`}
                            >
                              Restore
                            </button>
                            <button
                              type="button"
                              class="btn small danger"
                              disabled={!!p.m.operation}
                              title={p.m.operation ? "Busy with another operation." : undefined}
                              onClick={() => setDeleting(s)}
                              aria-label={`Delete ${s.name}`}
                            >
                              Delete
                            </button>
                          </span>
                        </td>
                      </tr>
                    )}
                  </For>
                </tbody>
              </table>
            </div>
          </Show>
        </Show>
      </section>

      <ConfirmDialog
        open={!!restoring()}
        onClose={() => setRestoring(undefined)}
        title={`Restore ${restoring()?.name ?? ""}?`}
        confirmLabel="Restore"
        busyWord="Restoring..."
        danger
        onConfirm={() =>
          restoreSnapshot(p.env.name, p.m.name, restoring()!.name, {
            start: start(),
            provision: mode(),
          }).then((op) => notifyStarted(`Restore of ${restoring()?.name}`, op))
        }
      >
        <p>
          This replaces the current disk contents of <span class="mono">{p.m.name}</span> in{" "}
          <span class="mono">{p.env.name}</span> with snapshot <span class="mono">{restoring()?.name}</span>
          {restoring() ? (
            <>
              {" "}
              from <Time iso={restoring()!.created_at} />
            </>
          ) : null}
          . Changes made since then are lost.
        </p>
        <label class="check">
          <input type="checkbox" checked={start()} onChange={(e) => setStart(e.currentTarget.checked)} />
          <span>Start the machine afterwards</span>
        </label>
        <div class="field">
          <label for="restore-prov">Provisioning after restore</label>
          <select
            id="restore-prov"
            class="select"
            value={mode()}
            onChange={(e) => setMode(e.currentTarget.value as ProvisionMode)}
          >
            <option value="auto">Automatic</option>
            <option value="always">Run all again</option>
            <option value="never">Skip</option>
          </select>
        </div>
      </ConfirmDialog>
      <ConfirmDialog
        open={!!deleting()}
        onClose={() => setDeleting(undefined)}
        title={`Delete ${deleting()?.name ?? ""}?`}
        confirmLabel="Delete snapshot"
        busyWord="Deleting..."
        danger
        onConfirm={() =>
          deleteSnapshot(p.env.name, p.m.name, deleting()!.name).then((op) =>
            notifyStarted(`Deleting snapshot ${deleting()?.name}`, op),
          )
        }
      >
        <p>
          This deletes snapshot <span class="mono">{deleting()?.name}</span> of <span class="mono">{p.m.name}</span>.
          The machine itself isn't changed. It can't be undone.
        </p>
      </ConfirmDialog>
    </div>
  );
}
