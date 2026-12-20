import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { A } from "@solidjs/router";
import { addMachine } from "../api/actions";
import { ApiError, fieldError } from "../api/client";
import { usePluginImages } from "../api/catalog";
import { useEnvPlugins } from "../api/plugins";
import { useBoxes, useEnvironments, useServer } from "../api/queries";
import { watchOperation } from "../api/opstream";
import type { Box, Environment, Operation, Parameter, Plugin } from "../api/types";
import {
  addMachineBlocker,
  addMachineBody,
  checkAddMachine,
  defaultBox,
  listedPlugins,
  servingAll,
  suggestMachineName,
  usableBoxes,
} from "../lib/addmachine";
import { parseAllowLines, plain } from "../lib/egress";
import { allowProblems, checkParameter, type LaunchForm } from "../lib/launch";
import { NAME_HINT, NAME_PATTERN } from "../lib/names";
import { VM_FIRST_START } from "./LaunchDialog";
import { createLaunchOptions, LaunchOptionSections, OPTION_POINTER } from "./LaunchOptions";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { PluginRef } from "./PluginSource";
import { ReasonButton } from "./Reason";
import { TerminalLink } from "./TerminalLink";
import { CancelOp, Notice, ProgressBar } from "./ui";

const enc = encodeURIComponent;

/** The pointers that have a place in the form; a message at any other is shown as a notice. */
const FIELD_POINTER = new RegExp(`${OPTION_POINTER.source}|^/box$|^/plugin_machines/\\d+$`);
const shownAtFields = (e: unknown) =>
  e instanceof ApiError && e.fields.length > 0 && e.fields.every((f) => FIELD_POINTER.test(f.pointer));

const boxLabel = (b: Box) =>
  `${plain(b.name)}${b.version ? ` ${plain(b.version)}` : ""} (${b.type === "vm" ? "virtual machine" : "container"})`;

/**
 * "Add a machine..." on the environment's page: a button that opens the dialog that adds one machine to the environment (`POST
 * /environments/{env}/:add-machine`). It is off, with the reason beside it, where the machines are not the person's to add: an environment of a
 * Vagrantfile takes its machines from the file. Nothing is hidden: a person who looks for the button learns why it can't act.
 */
export function AddMachineButton(p: { env: Environment }) {
  const server = useServer();
  const [open, setOpen] = createSignal(false);
  const why = () => addMachineBlocker(p.env, server.data?.host.incus_ready ?? true);
  return (
    <>
      <ReasonButton
        class="btn"
        enabled={why() === undefined}
        reason={why()}
        visible
        data-testid="add-machine"
        onClick={() => setOpen(true)}
      >
        Add a machine...
      </ReasonButton>
      <Show when={open()}>
        <AddMachineDialog env={p.env} onClose={() => setOpen(false)} />
      </Show>
    </>
  );
}

/** Asks for a box, a name and the options of a launch, adds the machine, then shows its progress and what to do next. */
export function AddMachineDialog(p: { env: Environment; onClose: () => void }) {
  const boxes = useBoxes();
  const server = useServer();
  const pluginImages = usePluginImages();
  const plugins = useEnvPlugins(() => p.env.name);
  const usable = createMemo(() => usableBoxes(boxes.data, server.data, pluginImages()));
  const [boxId, setBoxId] = createSignal<string>();
  const box = () => usable().find((b) => b.id === boxId());
  const o = createLaunchOptions(box);
  const [name, setName] = createSignal("");
  const [edited, setEdited] = createSignal(false);
  // The plugins that serve a list of machines: unticked, the machine stays out of their list.
  const [joins, setJoins] = createSignal<string[]>([]);
  const [sentJoins, setSentJoins] = createSignal<string[]>([]);
  const [tried, setTried] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  const [op, setOp] = createSignal<Operation>();
  const [added, setAdded] = createSignal("");
  const [msg, setMsg] = createSignal("Starting...");
  const [pct, setPct] = createSignal<number>();
  const [result, setResult] = createSignal<Operation>();
  let stop: (() => void) | undefined;
  onCleanup(() => stop?.());

  // The box the environment was launched from, until the person picks another; the boxes may arrive after the dialog opens.
  createEffect(() => {
    if (boxId() === undefined || !box()) setBoxId(defaultBox(p.env, usable())?.id);
  });
  // A free name from the box's, kept free until the person types.
  createEffect(() => {
    const b = box();
    if (b && !edited() && !pending() && !op()) setName(suggestMachineName(b.name, p.env));
  });

  const listed = () => listedPlugins(plugins.data);
  const everywhere = () => servingAll(plugins.data);
  const form = (): Omit<LaunchForm, "plugins"> => ({ name: name(), ...o.form() });
  const clientErrors = createMemo(() => (tried() ? checkAddMachine(form(), p.env) : {}));
  const err = (ptr: string) => clientErrors()[ptr] ?? fieldError(error(), ptr);
  const paramErr = (x: Parameter) => {
    const ptr = `/parameters/${x.name}`;
    if (clientErrors()[ptr]) return clientErrors()[ptr];
    if (o.touched()[x.name]) {
      const m = checkParameter(x, o.answer(x));
      if (m) return m;
    }
    return fieldError(error(), ptr);
  };
  const allowErr = () => {
    const client = clientErrors()["/egress/allow"];
    if (client) return client;
    const e = error();
    return e instanceof ApiError ? allowProblems(e.fields, o.sentLines()).join(" ") || undefined : undefined;
  };
  // What the daemon said about a plugin list that was sent (`/plugin_machines/N`, N the place in what was sent).
  const joinErr = (n: string) => {
    const e = error();
    if (!(e instanceof ApiError)) return undefined;
    const i = sentJoins().indexOf(n);
    return i < 0 ? undefined : e.fields.find((f) => f.pointer === `/plugin_machines/${i}`)?.reason;
  };

  async function submit(e: Event) {
    e.preventDefault();
    const b = box();
    if (!b) return;
    setTried(true);
    setError(undefined);
    if (Object.keys(clientErrors()).length) return showFirstProblem();
    o.setSentLines(parseAllowLines(o.allow()).lines);
    // In the order the environment lists them, so that a message at `/plugin_machines/N` names the same plugin.
    const sent = listed()
      .map((x) => x.name)
      .filter((n) => joins().includes(n));
    setSentJoins(sent);
    setPending(true);
    try {
      const run = await addMachine(p.env.name, addMachineBody(form(), b, sent));
      setAdded(name().trim());
      setOp(run);
      stop = watchOperation(run.id, {
        onEvent: (ev) => {
          if (ev.kind === "progress") {
            setPct(ev.percent);
            setMsg(ev.message);
          } else if (ev.kind === "step") setMsg(ev.message);
          else if (ev.kind === "done") setResult(ev.operation);
        },
      });
    } catch (x) {
      setError(x);
      showFirstProblem();
    } finally {
      setPending(false);
    }
  }
  // Errors in the options are hidden while the section is closed, so open it and move to the first one.
  function showFirstProblem() {
    queueMicrotask(() => {
      const bad = document.querySelector<HTMLElement>('.add-machine-form [aria-invalid="true"]');
      const d = bad?.closest("details");
      if (d) d.open = true;
      bad?.focus();
    });
  }
  const toggleJoin = (n: string, on: boolean) =>
    setJoins((l) => (on ? [...l.filter((x) => x !== n), n] : l.filter((x) => x !== n)));
  const fieldProps = (ptr: string, id: string) => ({
    id,
    get "aria-invalid"() {
      return err(ptr) ? ("true" as const) : undefined;
    },
    get "aria-describedby"() {
      return err(ptr) ? `${id}-error` : `${id}-hint`;
    },
  });

  return (
    <Modal
      open
      onClose={p.onClose}
      title={`Add a machine to ${p.env.name}`}
      description={
        <>
          <p>
            This creates one machine in the environment and starts it. The machines that are there stay as they are, and
            the plugins that are on in the environment apply to it.
          </p>
          <Show when={o.vm()}>
            <p>{VM_FIRST_START}</p>
          </Show>
        </>
      }
    >
      <Show
        when={op()}
        fallback={
          <form class="stack add-machine-form" onSubmit={submit} noValidate>
            <Show when={!boxes.isPending && usable().length === 0}>
              <Notice tone="warn" role="alert">
                There is no box to make a machine from. Add one on the Boxes page first.
              </Notice>
            </Show>
            <div class="field">
              <label for="add-machine-box">Box</label>
              <select
                id="add-machine-box"
                class="select"
                data-testid="add-machine-box"
                aria-invalid={err("/box") ? "true" : undefined}
                aria-describedby={err("/box") ? "add-machine-box-error" : undefined}
                value={boxId() ?? ""}
                onChange={(e) => {
                  setBoxId(e.currentTarget.value);
                  setEdited(false);
                  o.reset();
                }}
              >
                <For each={usable()}>{(b) => <option value={b.id}>{boxLabel(b)}</option>}</For>
              </select>
              <Show when={err("/box")}>
                {(m) => (
                  <span id="add-machine-box-error" class="field-error">
                    {m()}
                  </span>
                )}
              </Show>
            </div>
            <div class="field">
              <label for="add-machine-name">Name</label>
              <input
                {...fieldProps("/name", "add-machine-name")}
                class="input mono"
                required
                pattern={NAME_PATTERN}
                autocomplete="off"
                value={name()}
                onInput={(e) => {
                  setEdited(true);
                  setName(e.currentTarget.value);
                }}
              />
              <Show
                when={err("/name")}
                fallback={
                  <span id="add-machine-name-hint" class="hint">
                    {NAME_HINT}
                  </span>
                }
              >
                {(m) => (
                  <span id="add-machine-name-error" class="field-error">
                    {m()}
                  </span>
                )}
              </Show>
            </div>
            <LaunchOptionSections
              o={o}
              box={box()}
              idp="add-machine"
              err={err}
              paramErr={paramErr}
              allowErr={allowErr}
            />
            <Show when={everywhere().length || listed().length}>
              <fieldset class="stack" data-testid="add-machine-plugins">
                <legend class="label">Plugins</legend>
                <Show when={everywhere().length}>
                  <p class="hint" data-testid="add-machine-plugins-on">
                    Already on, and serving the new machine:{" "}
                    <For each={everywhere()}>
                      {(x, i) => (
                        <>
                          <PluginRef name={x.name} source={x.source} />
                          {i() < everywhere().length - 1 ? ", " : ""}
                        </>
                      )}
                    </For>
                  </p>
                </Show>
                <For each={listed()}>
                  {(x) => (
                    <JoinChoice plugin={x} on={joins().includes(x.name)} set={toggleJoin} error={joinErr(x.name)} />
                  )}
                </For>
              </fieldset>
            </Show>
            <Show when={error()}>
              {(e) => (
                <Show
                  when={!shownAtFields(e())}
                  fallback={
                    <p class="field-error" role="alert">
                      Some fields need another value. They are marked above.
                    </p>
                  }
                >
                  <ErrorNotice error={e()} inline />
                </Show>
              )}
            </Show>
            <DialogFoot
              onCancel={p.onClose}
              submit="Add machine"
              busyWord="Adding..."
              busy={pending()}
              disabled={o.wanting().length > 0 || !box()}
            />
          </form>
        }
      >
        <div class="stack" role="status" aria-live="polite">
          <Show
            when={result()}
            fallback={
              <>
                <span>
                  {msg()}
                  {pct() !== undefined ? ` ${pct()}%` : ""}
                </span>
                <ProgressBar percent={pct()} label="Progress of the new machine" />
                <A href={`/activity/${op()!.id}`} onClick={p.onClose}>
                  View log
                </A>
              </>
            }
          >
            {(r) => (
              <Show
                when={r().status === "succeeded"}
                fallback={<Failed op={r()} env={p.env.name} name={added()} onNavigate={p.onClose} />}
              >
                <Ready env={p.env.name} name={added()} onNavigate={p.onClose} />
              </Show>
            )}
          </Show>
        </div>
        <div class="dialog-foot">
          <Show when={op() && !result()}>
            <CancelOp id={op()!.id} text="Cancel" />
          </Show>
          <button type="button" class="btn" onClick={p.onClose}>
            {result() ? "Close" : "Continue in background"}
          </button>
        </div>
      </Show>
    </Modal>
  );
}

/** A plugin that serves a list of machines: the new one joins the list only when the person says so. */
function JoinChoice(p: { plugin: Plugin; on: boolean; set: (name: string, on: boolean) => void; error?: string }) {
  const names = () => (p.plugin.machines?.names ?? []).map(plain).join(", ") || "no machine";
  return (
    <div class="stack">
      <label class="check">
        <input
          type="checkbox"
          data-testid={`add-machine-join-${p.plugin.name}`}
          checked={p.on}
          aria-invalid={p.error ? "true" : undefined}
          onChange={(e) => p.set(p.plugin.name, e.currentTarget.checked)}
        />
        <span>
          Also include the new machine in <PluginRef name={p.plugin.name} source={p.plugin.source} />
          <span class="why">It serves {names()} now. Left unticked, the new machine is not served by it.</span>
        </span>
      </label>
      <Show when={p.error}>
        {(m) => (
          <span class="field-error" role="alert">
            {m()}
          </span>
        )}
      </Show>
    </div>
  );
}

function Ready(p: { env: string; name: string; onNavigate: () => void }) {
  const all = useEnvironments();
  const envs = () => all.data?.find((e) => e.name === p.env);
  const m = () => envs()?.machines.find((x) => x.name === p.name);
  const base = () => `/environments/${enc(p.env)}/machines/${enc(p.name)}`;
  return (
    <>
      <Notice tone="ok">
        <strong class="mono">{p.name}</strong> is ready. It is running now.
      </Notice>
      <div class="row">
        <Show
          when={envs() && m()}
          fallback={
            <A class="btn primary" href={`${base()}/terminal`} onClick={p.onNavigate}>
              Open terminal
            </A>
          }
        >
          <TerminalLink env={envs()!} m={m()!} primary onNavigate={p.onNavigate} />
        </Show>
        <A class="btn" href={base()} onClick={p.onNavigate}>
          Machine page
        </A>
      </div>
    </>
  );
}

function Failed(p: { op: Operation; env: string; name: string; onNavigate: () => void }) {
  return (
    <>
      <Notice tone="bad" testid="add-machine-failed">
        {p.op.status === "cancelled"
          ? "Adding the machine was cancelled."
          : `Starting ${p.name} failed. ${p.op.error ?? ""}`}{" "}
        The machine stays in the environment, so you can read the log and start it again from its page, or destroy it.
      </Notice>
      <div class="row">
        <A class="btn" href={`/activity/${p.op.id}`} onClick={p.onNavigate}>
          View log
        </A>
        <A class="btn" href={`/environments/${enc(p.env)}/machines/${enc(p.name)}`} onClick={p.onNavigate}>
          Machine page
        </A>
      </div>
    </>
  );
}
