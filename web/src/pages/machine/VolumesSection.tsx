import { createSignal, For, Show } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { A } from "@solidjs/router";
import { describeError } from "../../api/client";
import { keys } from "../../api/keys";
import type { Environment, Machine, MachineVolume } from "../../api/types";
import { mountVolume, unmountVolume, useMachineVolumes } from "../../api/volumes";
import { ErrorNotice } from "../../components/Modal";
import { Badge, EmptyLine, Loading } from "../../components/ui";
import { plain } from "../../lib/egress";
import { toast } from "../../lib/toasts";
import { KIND_LABEL, STATE_TONE, STATE_WORDS } from "../../lib/volumes";

/**
 * The volumes the machine has: where each is, whether it is read-only, and how it stands (attached, waiting for a stopped machine to start,
 * not possible here, failed). A volume that a member mounts only on request has a Mount button, and one that was mounted on request an
 * Unmount button; the members themselves are changed on the environment page. It is in the live settings because mounting acts on the
 * running machine at once, as the other sections here do.
 */
export function VolumesSection(p: { env: Environment; m: Machine }) {
  const q = useMachineVolumes(
    () => p.env.name,
    () => p.m.name,
  );
  const qc = useQueryClient();
  const [busy, setBusy] = createSignal<string>();
  const act = async (v: MachineVolume, f: () => Promise<unknown>, done: string) => {
    setBusy(v.volume);
    try {
      await f();
      void qc.invalidateQueries({
        queryKey: keys.machineVolumes(p.env.name, p.m.name),
      });
      toast({ kind: "success", text: done });
    } catch (e) {
      toast({ kind: "error", text: describeError(e) });
    } finally {
      setBusy(undefined);
    }
  };
  return (
    <section class="card" aria-labelledby="mach-volumes" data-testid="machine-volumes">
      <div class="card-body stack">
        <h3 id="mach-volumes" class="section-title">
          Volumes
        </h3>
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
          <Show
            when={q.data!.volumes.length > 0}
            fallback={
              <EmptyLine data-testid="mvol-none">
                This machine has no volumes. Volumes are made on the{" "}
                <A href={`/environments/${encodeURIComponent(p.env.name)}/volumes`}>environment page</A>.
              </EmptyLine>
            }
          >
            <ul class="plain-list loose divided" aria-label={`Volumes of ${p.m.name}`}>
              <For each={q.data!.volumes}>
                {(v) => (
                  <li class="stack tight" data-testid={`mvol-${v.volume}`} data-state={v.state}>
                    <div class="row tight vol-head">
                      <strong class="mono">{v.volume}</strong>
                      <Badge tone="info">{KIND_LABEL[v.kind]}</Badge>
                      <span class="mono muted">{plain(v.path)}</span>
                      <Badge>{v.access === "ro" ? "Read-only" : "Read-write"}</Badge>
                      <Badge tone={STATE_TONE[v.state]}>{STATE_WORDS[v.state]}</Badge>
                      <Show when={v.dynamic}>
                        <Badge tone="info">Mounted on request</Badge>
                      </Show>
                    </div>
                    <Show when={v.reason}>
                      <p class="hint">{plain(v.reason)}</p>
                    </Show>
                    <Show when={v.state === "detached" || v.dynamic}>
                      <span class="row-inline">
                        <Show when={v.state === "detached"}>
                          <button
                            type="button"
                            class="btn small"
                            disabled={busy() === v.volume}
                            onClick={() =>
                              void act(v, () => mountVolume(p.env.name, p.m.name, v.volume), `${v.volume} mounted`)
                            }
                          >
                            Mount<span class="sr-only"> {v.volume}</span>
                          </button>
                        </Show>
                        <Show when={v.dynamic}>
                          <button
                            type="button"
                            class="btn small"
                            disabled={busy() === v.volume}
                            onClick={() =>
                              void act(v, () => unmountVolume(p.env.name, p.m.name, v.volume), `${v.volume} unmounted`)
                            }
                          >
                            Unmount<span class="sr-only"> {v.volume}</span>
                          </button>
                        </Show>
                      </span>
                    </Show>
                  </li>
                )}
              </For>
            </ul>
          </Show>
        </Show>
      </div>
    </section>
  );
}
