import { createMemo, createSignal, For, Show } from "solid-js";
import { notifyStarted, packageMachine, runEnvAction, type ActionBody, type EnvAction } from "../api/actions";
import { fieldError } from "../api/client";
import { useSpec } from "../api/queries";
import type { Environment, ProvisionMode } from "../api/types";
import { ErrorNotice, Modal } from "./Modal";
import { Notice } from "./ui";

export interface Scope {
  env: Environment;
  /** Machines the action would touch, already filtered by the rules. */
  machines: string[];
  /** Machines left out because they don't start with the environment. */
  excluded?: string[];
  /** True when the bar belongs to one machine rather than the environment. */
  single: boolean;
}

const list = (xs: string[]) => xs.join(", ");

export function HostStepsNote(p: { env: Environment }) {
  const spec = useSpec(
    () => p.env.name,
    () => p.env.host_steps,
  );
  return (
    <Show when={p.env.host_steps}>
      <Notice tone="warn">
        Some steps in this project run only from the CLI, so they will be skipped here.
        <Show when={spec.data?.host_steps?.length}>
          <ul class="plain-list host-steps">
            <For each={spec.data?.host_steps}>
              {(s) => (
                <li>
                  {s.machine ? <span class="mono">{s.machine}: </span> : null}
                  {s.description}
                </li>
              )}
            </For>
          </ul>
        </Show>
      </Notice>
    </Show>
  );
}

/** Up and reload, with the provisioning choices the CLI has as flags. */
export function UpOptionsDialog(p: { action: "up" | "reload"; scope: Scope; open: boolean; onClose: () => void }) {
  const [mode, setMode] = createSignal<ProvisionMode>("auto");
  const [only, setOnly] = createSignal("");
  const [parallel, setParallel] = createSignal(true);
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  const title = () => `${p.action === "up" ? "Up" : "Reload"} with options`;

  async function go() {
    setPending(true);
    setError(undefined);
    const body: ActionBody = { machines: p.scope.machines, provision: mode(), parallel: parallel() };
    const names = only()
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    if (names.length) body.only = names;
    try {
      const op = await runEnvAction(p.scope.env.name, p.action, body);
      notifyStarted(`${p.action === "up" ? "Up" : "Reload"} on ${p.scope.env.name}`, op);
      p.onClose();
    } catch (e) {
      setError(e);
    } finally {
      setPending(false);
    }
  }

  return (
    <Modal
      open={p.open}
      onClose={p.onClose}
      title={title()}
      description={
        <p>
          {p.action === "up" ? "Starts" : "Restarts with the current spec for"}{" "}
          <span class="mono">{list(p.scope.machines)}</span> in <span class="mono">{p.scope.env.name}</span>.
          <Show when={p.action === "up" && p.scope.excluded?.length}>
            {" "}
            <span class="hint">
              <span class="mono">{list(p.scope.excluded!)}</span> {p.scope.excluded!.length === 1 ? "doesn't" : "don't"}{" "}
              start with the environment. Bring {p.scope.excluded!.length === 1 ? "it" : "them"} up on{" "}
              {p.scope.excluded!.length === 1 ? "its" : "their"} own.
            </span>
          </Show>
        </p>
      }
    >
      <fieldset class="field">
        <legend class="label">Provisioning</legend>
        <For
          each={
            [
              ["auto", "Automatic", "Run provisioners that haven't succeeded yet, and the ones set to always."],
              ["always", "Run all again", "Also rerun provisioners that already succeeded."],
              ["never", "Skip", "Run no provisioners."],
            ] as const
          }
        >
          {([v, label, hint]) => (
            <label class="check">
              <input type="radio" name="provision-mode" checked={mode() === v} onChange={() => setMode(v)} />
              <span>
                {label}
                <span class="hint"> {hint}</span>
              </span>
            </label>
          )}
        </For>
      </fieldset>
      <div class="field">
        <label for="only">Only these provisioners (optional)</label>
        <input
          id="only"
          class="input mono"
          placeholder="name or type, comma separated"
          value={only()}
          onInput={(e) => setOnly(e.currentTarget.value)}
        />
        <Show when={fieldError(error(), "/only")}>{(m) => <span class="field-error">{m()}</span>}</Show>
      </div>
      <Show when={p.scope.machines.length > 1}>
        <label class="check">
          <input type="checkbox" checked={parallel()} onChange={(e) => setParallel(e.currentTarget.checked)} />
          <span>Work on machines at the same time</span>
        </label>
      </Show>
      <HostStepsNote env={p.scope.env} />
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <div class="dialog-foot">
        <button type="button" class="btn" onClick={p.onClose}>
          Cancel
        </button>
        <button type="button" class="btn primary" disabled={pending()} onClick={go}>
          {pending() ? "Starting..." : title().replace(" with options", "")}
        </button>
      </div>
    </Modal>
  );
}

export function ProvisionDialog(p: { scope: Scope; open: boolean; onClose: () => void }) {
  const names = createMemo(() => {
    const s = new Set<string>();
    for (const m of p.scope.env.machines) {
      if (!p.scope.machines.includes(m.name)) continue;
      for (const pr of m.provisioners ?? []) s.add(pr.name);
    }
    return [...s];
  });
  const [chosen, setChosen] = createSignal<string[]>([]);
  const [parallel, setParallel] = createSignal(true);
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);

  async function go() {
    setPending(true);
    setError(undefined);
    const body: ActionBody = { machines: p.scope.machines, parallel: parallel() };
    if (chosen().length) body.only = chosen();
    try {
      const op = await runEnvAction(p.scope.env.name, "provision", body);
      notifyStarted(`Provision on ${p.scope.env.name}`, op);
      p.onClose();
    } catch (e) {
      setError(e);
    } finally {
      setPending(false);
    }
  }
  const toggle = (n: string, on: boolean) => setChosen((c) => (on ? [...c, n] : c.filter((x) => x !== n)));

  return (
    <Modal
      open={p.open}
      onClose={p.onClose}
      title="Provision"
      description={
        <p>
          Runs provisioners on <span class="mono">{list(p.scope.machines)}</span>. Provisioners set to never are skipped
          unless you pick them.
        </p>
      }
    >
      <Show when={names().length > 0}>
        <fieldset class="field">
          <legend class="label">Run only these (leave empty to run all)</legend>
          <For each={names()}>
            {(n) => (
              <label class="check">
                <input
                  type="checkbox"
                  checked={chosen().includes(n)}
                  onChange={(e) => toggle(n, e.currentTarget.checked)}
                />
                <span class="mono">{n}</span>
              </label>
            )}
          </For>
        </fieldset>
      </Show>
      <Show when={p.scope.machines.length > 1}>
        <label class="check">
          <input type="checkbox" checked={parallel()} onChange={(e) => setParallel(e.currentTarget.checked)} />
          <span>Work on machines at the same time</span>
        </label>
      </Show>
      <HostStepsNote env={p.scope.env} />
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <div class="dialog-foot">
        <button type="button" class="btn" onClick={p.onClose}>
          Cancel
        </button>
        <button type="button" class="btn primary" disabled={pending()} onClick={go}>
          {pending() ? "Starting..." : "Provision"}
        </button>
      </div>
    </Modal>
  );
}

export function PackageDialog(p: { env: string; machine: string; open: boolean; onClose: () => void }) {
  const [name, setName] = createSignal("");
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  async function go(e: Event) {
    e.preventDefault();
    setPending(true);
    setError(undefined);
    try {
      const op = await packageMachine(p.env, p.machine, name().trim());
      notifyStarted(`Packaging ${p.machine}`, op);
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
          Turns the stopped machine <span class="mono">{p.machine}</span> into a box other environments can use.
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
        <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
        <div class="dialog-foot">
          <button type="button" class="btn" onClick={p.onClose}>
            Cancel
          </button>
          <button type="submit" class="btn primary" disabled={pending() || !name().trim()}>
            Package
          </button>
        </div>
      </form>
    </Modal>
  );
}

export type { EnvAction };
