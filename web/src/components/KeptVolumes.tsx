import { createSignal, For, Show } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { keys } from "../api/keys";
import type { Volume } from "../api/types";
import { deleteVolume, useVolumesOverview } from "../api/volumes";
import { plain } from "../lib/egress";
import { toast } from "../lib/toasts";
import { keptVolumes, volumeSummary } from "../lib/volumes";
import { count } from "../lib/words";
import { ConfirmDialog } from "./Modal";
import { ExportButton } from "./EnvVolumes";

/**
 * The volumes that were kept when their environment was removed: they stay under its name, with no machines, until a person deletes them
 * or an environment of that name is made again. Shown on the Overview page for all of them, and (with `env`) where an environment that
 * is gone has kept some. Nothing here appears while there are none.
 */
export function KeptVolumes(p: { env?: string }) {
  const q = useVolumesOverview();
  const qc = useQueryClient();
  const [deleting, setDeleting] = createSignal<Volume>();
  const groups = () =>
    [...keptVolumes(q.data)]
      .filter(([env]) => p.env === undefined || env === p.env)
      .sort(([a], [b]) => a.localeCompare(b));
  const rows = () => groups().flatMap(([, vs]) => vs);
  return (
    <Show when={rows().length > 0}>
      <section aria-labelledby="kept-volumes" data-testid="kept-volumes" class="stack">
        <h2 id="kept-volumes" class="group-title">
          Kept volumes
        </h2>
        <p class="hint lead measure">
          {count(rows().length, "volume")} of {groups().length === 1 ? "an environment" : "environments"} that{" "}
          {groups().length === 1 ? "was" : "were"} removed with the volumes kept. An environment made again under the
          same name has them again; delete one here when you don't want it.
        </p>
        <div class="card table-wrap">
          <table class="t act-end">
            <caption class="sr-only">Kept volumes</caption>
            <thead>
              <tr>
                <th scope="col">Environment</th>
                <th scope="col">Volume</th>
                <th scope="col">What it is</th>
                <th scope="col">
                  <span class="sr-only">Export and delete</span>
                </th>
              </tr>
            </thead>
            <tbody>
              <For each={rows()}>
                {(v) => (
                  <tr data-testid={`kept-${v.environment}-${v.name}`}>
                    <td class="mono">{plain(v.environment)}</td>
                    <td class="mono">{plain(v.name)}</td>
                    <td>{volumeSummary(v)}</td>
                    <td>
                      <span class="row-inline">
                        <Show when={v.kind !== "secret"}>
                          <ExportButton env={v.environment} v={v} />
                        </Show>
                        <button type="button" class="btn small danger" onClick={() => setDeleting(v)}>
                          Delete
                          <span class="sr-only">
                            {" "}
                            volume {plain(v.name)} of {plain(v.environment)}
                          </span>
                        </button>
                      </span>
                    </td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </div>
        <ConfirmDialog
          open={deleting() !== undefined}
          onClose={() => setDeleting(undefined)}
          title={`Delete the kept volume ${deleting()?.name ?? ""}?`}
          confirmLabel="Delete the volume"
          busyWord="Deleting..."
          danger
          requireText={deleting()?.name}
          onConfirm={async () => {
            const v = deleting()!;
            await deleteVolume(v.environment, v.name);
            void qc.invalidateQueries({ queryKey: keys.volumesOverview });
            toast({ kind: "success", text: `Volume ${v.name} deleted` });
          }}
        >
          <p>
            What is in it is deleted for good. It belonged to the environment{" "}
            <span class="mono">{plain(deleting()?.environment)}</span>, which was removed.
          </p>
        </ConfirmDialog>
      </section>
    </Show>
  );
}
