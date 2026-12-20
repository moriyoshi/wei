import { createEffect, createMemo, createSignal, For, Show } from "solid-js";
import { notifyStarted, packageMachine } from "../api/actions";
import { ApiError, fieldError } from "../api/client";
import { useEnvPlugins, useShippedPlugins } from "../api/plugins";
import type { Environment, Machine } from "../api/types";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { SuggestedPlugins } from "./SuggestedPlugins";

/**
 * Making a box from a machine (.agents/docs/design/box-from-environment.md): the dialog of the machine page ("Package as a box") and the
 * one of the environment page ("Make a box..."). Both say how a running machine is copied, and which plugins the box suggests.
 */

type How = "live" | "stop";

/** The built-in plugins that are on in the environment (what a box made from it suggests by default), at most 8. */
function useOnPlugins(env: () => string, open: () => boolean) {
  const plugins = useEnvPlugins(env);
  return () =>
    open()
      ? (plugins.data ?? [])
          .filter((x) => x.enabled && x.source.kind === "builtin")
          .map((x) => x.name)
          .slice(0, 8)
      : [];
}

/** The part of the form the two dialogs share: how a running machine is copied, and the plugins the box suggests. */
function BoxOptions(p: {
  prefix: string;
  machine?: Machine;
  how: How;
  setHow: (h: How) => void;
  suggested: string[];
  setSuggested: (n: string[]) => void;
  suggestedProblem?: string;
}) {
  const shipped = useShippedPlugins();
  const running = () => p.machine?.state === "running";
  // A Windows machine is packaged halted: its disk is copied as it is, and a copy of a running one would not boot clean.
  const windows = () => !!p.machine?.console_sign_in;
  return (
    <>
      <Show when={running()}>
        <fieldset class="field" data-testid={`${p.prefix}-how`}>
          <legend class="label">The machine is running</legend>
          <label class="check">
            <input
              type="radio"
              name={`${p.prefix}-how`}
              value="live"
              disabled={windows()}
              checked={p.how === "live" && !windows()}
              onChange={() => p.setHow("live")}
            />
            <span>
              Copy it while it runs
              <span class="why">
                Takes a snapshot of the machine and makes the box from that. The machine keeps running. The copy is
                crash-consistent: it is what the disk held at that moment, as if the power had been cut, so a program
                that was writing may have left a file half done.
                <Show when={windows()}> A Windows machine can't be copied this way.</Show>
              </span>
            </span>
          </label>
          <label class="check">
            <input
              type="radio"
              name={`${p.prefix}-how`}
              value="stop"
              checked={p.how === "stop" || windows()}
              onChange={() => p.setHow("stop")}
            />
            <span>
              Stop it first
              <span class="why">
                Shuts the machine down cleanly, then makes the box. The copy is clean. The machine stays stopped.
              </span>
            </span>
          </label>
        </fieldset>
      </Show>
      <Show when={(shipped.data ?? []).length > 0}>
        <fieldset class="field" data-testid={`${p.prefix}-suggested`}>
          <legend class="label">Plugins the box suggests</legend>
          <p class="hint">
            The plugins that are on in this environment are ticked. A machine made from the box is offered the ticked
            ones; nothing is turned on by the box itself.
          </p>
          <SuggestedPlugins
            list={shipped.data ?? []}
            value={p.suggested}
            onChange={p.setSuggested}
            idPrefix={`${p.prefix}-plugin`}
            problem={p.suggestedProblem}
          />
        </fieldset>
      </Show>
      <p class="hint">
        The box is made from a copy of the machine with no network. The copy has the machine's keys, its identity and
        the agent's own state taken out: the SSH host keys, the machine id, certificates and their keys, and the CA
        entries of the environment and of inspection. Your own files stay.
      </p>
    </>
  );
}

function suggestedProblem(error: unknown): string | undefined {
  return error instanceof ApiError
    ? error.fields
        .filter((f) => f.pointer === "/suggested_plugins" || f.pointer.startsWith("/suggested_plugins/"))
        .map((f) => f.reason)
        .join(" ") || undefined
    : undefined;
}

/** "Package as a box" on the page of a machine, halted or running. */
export function PackageDialog(p: { env: string; machine: Machine | undefined; open: boolean; onClose: () => void }) {
  const [name, setName] = createSignal("");
  const [how, setHow] = createSignal<How>("live");
  const [suggested, setSuggested] = createSignal<string[]>([]);
  const [touched, setTouched] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  const on = useOnPlugins(
    () => p.env,
    () => p.open,
  );
  // The defaults follow what the environment has on until a person has ticked something.
  createEffect(() => {
    const d = on();
    if (!touched()) setSuggested(d);
  });
  createEffect(() => {
    if (!p.open) {
      setTouched(false);
      setError(undefined);
    }
  });
  const running = () => p.machine?.state === "running";
  const mode = () => (!running() ? undefined : p.machine?.console_sign_in || how() === "stop" ? "stop" : "live");
  async function go(e: Event) {
    e.preventDefault();
    if (!p.machine) return;
    setPending(true);
    setError(undefined);
    try {
      const op = await packageMachine(p.env, p.machine.name, {
        box: name().trim(),
        ...(mode() === "live" ? { live: true } : {}),
        ...(mode() === "stop" ? { stop_first: true } : {}),
        suggested_plugins: suggested(),
      });
      notifyStarted(`Packaging ${p.machine.name}`, op);
      p.onClose();
    } catch (err) {
      setError(err);
    } finally {
      setPending(false);
    }
  }
  return (
    <Modal
      open={p.open}
      onClose={p.onClose}
      title="Package as a box"
      description={
        <p>
          Turns the machine <span class="mono">{p.machine?.name}</span> into a box other environments can use.
        </p>
      }
    >
      <form class="stack" onSubmit={go}>
        <div class="field">
          <label for="pkg-box">Box name</label>
          <input
            id="pkg-box"
            class="input mono"
            required
            placeholder="team/web"
            value={name()}
            onInput={(e) => setName(e.currentTarget.value)}
            aria-invalid={fieldError(error(), "/box") ? "true" : undefined}
          />
          <Show when={fieldError(error(), "/box")}>{(m) => <span class="field-error">{m()}</span>}</Show>
        </div>
        <BoxOptions
          prefix="pkg"
          machine={p.machine}
          how={how()}
          setHow={setHow}
          suggested={suggested()}
          setSuggested={(n) => {
            setTouched(true);
            setSuggested(n);
          }}
          suggestedProblem={suggestedProblem(error())}
        />
        <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
        <DialogFoot
          onCancel={p.onClose}
          submit="Package"
          busyWord="Packaging..."
          busy={pending()}
          disabled={!name().trim()}
        />
      </form>
    </Modal>
  );
}

/**
 * "Make a box..." on the page of an environment: choose a machine of it (no choice with one), name the box, and say how a running machine is
 * copied. The machines that can be copied are those the rules allow packaging (halted or running, and not busy).
 */
export function MakeBoxDialog(p: { env: Environment; machines: string[]; open: boolean; onClose: () => void }) {
  const [chosen, setChosen] = createSignal<string>();
  const [name, setName] = createSignal("");
  const [how, setHow] = createSignal<How>("live");
  const [suggested, setSuggested] = createSignal<string[]>([]);
  const [touched, setTouched] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  const on = useOnPlugins(
    () => p.env.name,
    () => p.open,
  );
  createEffect(() => {
    const d = on();
    if (!touched()) setSuggested(d);
  });
  createEffect(() => {
    if (!p.open) {
      setTouched(false);
      setError(undefined);
      setChosen(undefined);
    }
  });
  const machine = createMemo<Machine | undefined>(() => {
    const names = p.machines;
    const want = chosen();
    const n = want && names.includes(want) ? want : names[0];
    return p.env.machines.find((m) => m.name === n);
  });
  const running = () => machine()?.state === "running";
  const mode = () => (!running() ? undefined : machine()?.console_sign_in || how() === "stop" ? "stop" : "live");
  async function go(e: Event) {
    e.preventDefault();
    const m = machine();
    if (!m) return;
    setPending(true);
    setError(undefined);
    try {
      const op = await packageMachine(p.env.name, m.name, {
        box: name().trim(),
        ...(mode() === "live" ? { live: true } : {}),
        ...(mode() === "stop" ? { stop_first: true } : {}),
        suggested_plugins: suggested(),
      });
      notifyStarted(`Making the box ${name().trim()} from ${m.name}`, op);
      p.onClose();
    } catch (err) {
      setError(err);
    } finally {
      setPending(false);
    }
  }
  return (
    <Modal
      open={p.open}
      onClose={p.onClose}
      title="Make a box"
      description={
        <p>
          Makes a box from a machine of <span class="mono">{p.env.name}</span>, to start more machines from, here or in
          another environment.
        </p>
      }
    >
      <form class="stack" onSubmit={go}>
        <Show
          when={p.machines.length > 1}
          fallback={
            <p data-testid="make-box-machine">
              Machine <span class="mono">{machine()?.name}</span>
            </p>
          }
        >
          <div class="field">
            <label for="make-box-machine">Machine</label>
            <select
              id="make-box-machine"
              class="select"
              data-testid="make-box-machine"
              value={machine()?.name ?? ""}
              onChange={(e) => setChosen(e.currentTarget.value)}
            >
              <For each={p.machines}>
                {(n) => (
                  <option value={n}>
                    {n}
                    {p.env.machines.find((m) => m.name === n)?.state === "running" ? " (running)" : " (stopped)"}
                  </option>
                )}
              </For>
            </select>
          </div>
        </Show>
        <div class="field">
          <label for="make-box-name">Box name</label>
          <input
            id="make-box-name"
            class="input mono"
            required
            placeholder="team/web"
            value={name()}
            onInput={(e) => setName(e.currentTarget.value)}
            aria-invalid={fieldError(error(), "/box") ? "true" : undefined}
          />
          <Show when={fieldError(error(), "/box")}>{(m) => <span class="field-error">{m()}</span>}</Show>
        </div>
        <BoxOptions
          prefix="make-box"
          machine={machine()}
          how={how()}
          setHow={setHow}
          suggested={suggested()}
          setSuggested={(n) => {
            setTouched(true);
            setSuggested(n);
          }}
          suggestedProblem={suggestedProblem(error())}
        />
        <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
        <DialogFoot
          onCancel={p.onClose}
          submit="Make the box"
          busyWord="Making..."
          busy={pending()}
          disabled={!name().trim() || !machine()}
        />
      </form>
    </Modal>
  );
}
