import { createSignal, createUniqueId, For, Show } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { fieldError } from "../api/client";
import { usePluginSources } from "../api/plugins";
import { keys } from "../api/keys";
import type { Environment } from "../api/types";
import { removeEnvironment, useEnvVolumes } from "../api/volumes";
import { plain } from "../lib/egress";
import { setRemovingEnvironment } from "../lib/requests";
import { toast } from "../lib/toasts";
import { pluginDataOf, volumeSummary } from "../lib/volumes";
import { count } from "../lib/words";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { PluginRef } from "./PluginSource";
import { Loading } from "./ui";

/** The machines of an environment that still exist (a machine that is not created does not stop an environment from being removed). */
export function existingMachines(env: Pick<Environment, "machines">): string[] {
  return env.machines.filter((m) => m.state !== "not_created").map((m) => m.name);
}

/** Why the environment can't be removed now, naming the machines, or undefined. */
export function removeBlockReason(env: Pick<Environment, "machines">): string | undefined {
  const left = existingMachines(env);
  if (left.length === 0) return undefined;
  const names = left.length > 3 ? `${left.slice(0, 3).join(", ")} and ${left.length - 3} more` : left.join(", ");
  return `${count(left.length, "machine")} still ${left.length === 1 ? "exists" : "exist"} (${names}). Destroy ${left.length === 1 ? "it" : "them"} first.`;
}

/**
 * Removes an environment whose machines are all gone: the daemon forgets its spec. Its volumes are the one thing that can't be undone,
 * so each is listed (name, kind, size) and the person says what becomes of them, with no answer chosen for them: keep them (they stay
 * under the environment's name, and an environment of that name that is made again has them) or delete them with what is in them.
 * What a plugin keeps in its volume is not the person's: it is deleted with the environment whatever is chosen, so it is not in the
 * question, and the dialog says which plugins' data goes (the owner, 2026-12-27). An environment with nothing else asks nothing.
 */
export function RemoveEnvironmentDialog(p: { env: Environment; open: boolean; onClose: () => void }) {
  const qc = useQueryClient();
  const vols = useEnvVolumes(() => p.env.name);
  const uid = createUniqueId();
  const [choice, setChoice] = createSignal<"keep" | "delete">();
  const [typed, setTyped] = createSignal("");
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const all = () => vols.data ?? [];
  const list = () => all().filter((v) => !pluginDataOf(v));
  const plugins = () => [...new Set(all().flatMap((v) => pluginDataOf(v) ?? []))].sort();
  // Which of them are a third party's: the daemon deletes their data all the same, and the dialog says whose it is.
  const sources = usePluginSources(() => p.open && plugins().length > 0);
  const has = () => list().length > 0;
  const needText = () => choice() === "delete";
  const ready = () => (has() ? choice() !== undefined && (!needText() || typed() === p.env.name) : true);
  const why = () => fieldError(error(), "/volumes");

  function close() {
    setError(undefined);
    setTyped("");
    setChoice(undefined);
    p.onClose();
  }

  async function go() {
    setBusy(true);
    setError(undefined);
    try {
      // Read now: the page of the environment goes while the request runs (the stream says it is gone), and `p.env` with it.
      const name = p.env.name;
      const kept = count(list().length, "volume");
      const volumes = has() ? choice() : undefined;
      setRemovingEnvironment(name);
      await removeEnvironment(name, volumes);
      void qc.invalidateQueries({ queryKey: keys.volumesOverview });
      toast(
        {
          kind: "success",
          text: volumes === "keep" ? `Environment ${name} removed. Its ${kept} kept.` : `Environment ${name} removed`,
          ...(volumes === "keep" ? { href: "/", linkLabel: "Kept volumes" } : {}),
        },
        volumes === "keep" ? 12_000 : undefined,
      );
      setChoice(undefined);
      setTyped("");
      p.onClose();
    } catch (e) {
      setRemovingEnvironment(undefined);
      setError(e);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal
      open={p.open}
      onClose={close}
      title={`Remove the environment ${p.env.name}?`}
      description={
        <>
          <p>
            The daemon forgets <span class="mono">{p.env.name}</span>: its specification, and the settings it keeps for
            it. Its machines are already gone; nothing is deleted from the host, and the project's own files are not
            touched. The environment comes back, as a new one, when <code class="mono">wei up</code> runs in the project
            again.
          </p>
          <p class="hint" data-testid="remove-env-forgets">
            Its egress rules, SSH-agent policy and introspection grants are forgotten with it.
          </p>
          <Show when={plugins().length > 0}>
            <p data-testid="remove-env-plugins">
              The data of the {plugins().length === 1 ? "plugin" : "plugins"}{" "}
              <For each={plugins()}>
                {(n, i) => (
                  <>
                    <Show when={i() > 0}>, </Show>
                    <PluginRef name={n} source={sources(n)} />
                  </>
                )}
              </For>{" "}
              is deleted with the environment: it is not yours to keep, so there is no choice about it.{" "}
              {plugins().length === 1 ? "The plugin is" : "The plugins are"} stopped first. A certificate authority that
              a plugin keeps goes with it: what it issued stops being trusted.
            </p>
          </Show>
        </>
      }
    >
      <form
        class="stack"
        aria-label="Remove the environment"
        data-testid="remove-env-form"
        onSubmit={(e) => {
          e.preventDefault();
          if (ready() && !busy()) void go();
        }}
      >
        <Show when={vols.isPending}>
          <Loading what="the volumes" />
        </Show>
        <Show when={has()}>
          <fieldset class="field" aria-describedby={why() ? `${uid}-why` : undefined}>
            <legend class="label">What becomes of its {count(list().length, "volume")}?</legend>
            <ul class="affected" data-testid="remove-env-volumes">
              <For each={list()}>
                {(v) => (
                  <li>
                    <span class="mono">{plain(v.name)}</span> ({volumeSummary(v)})
                  </li>
                )}
              </For>
            </ul>
            <label class="check">
              <input
                type="radio"
                name={`${uid}-volumes`}
                checked={choice() === "keep"}
                onChange={() => setChoice("keep")}
                data-testid="remove-env-keep"
              />
              <span>
                Keep them
                <span class="why">
                  They stay under the name {plain(p.env.name)}, with their members and files. Delete them one by one
                  with <code class="mono">wei volume delete --env {plain(p.env.name)}</code> or here on the Overview
                  page; an environment of that name that is made again has them again.
                </span>
              </span>
            </label>
            <label class="check">
              <input
                type="radio"
                name={`${uid}-volumes`}
                checked={choice() === "delete"}
                onChange={() => setChoice("delete")}
                data-testid="remove-env-delete"
              />
              <span>
                Delete them
                <span class="why">What is in them is deleted for good.</span>
              </span>
            </label>
            <Show when={why()}>
              <span id={`${uid}-why`} class="field-error" role="alert">
                {why()}
              </span>
            </Show>
          </fieldset>
          <Show when={needText()}>
            <div class="field">
              <label for={`${uid}-type`}>
                Type <span class="mono">{p.env.name}</span> to confirm
              </label>
              <input
                id={`${uid}-type`}
                class="input mono"
                autocomplete="off"
                spellcheck={false}
                value={typed()}
                onInput={(e) => setTyped(e.currentTarget.value)}
              />
            </div>
          </Show>
        </Show>
        <Show when={!why() ? error() : undefined}>{(e) => <ErrorNotice error={e()} />}</Show>
        <DialogFoot
          onCancel={close}
          submit={has() && choice() === "delete" ? "Remove and delete the volumes" : "Remove the environment"}
          busyWord="Removing..."
          busy={busy()}
          disabled={!ready()}
          danger={has() && choice() === "delete"}
        />
      </form>
    </Modal>
  );
}
