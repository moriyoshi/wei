import { createContext, createMemo, createSignal, createUniqueId, For, type JSX, Show, useContext } from "solid-js";
import { DropdownMenu } from "@kobalte/core/dropdown-menu";
import { cancelWithToast, notifyStarted, reportAction, runEnvAction, type EnvAction } from "../api/actions";
import { useKeptLines } from "../api/logs";
import { useEnvPlugins, usePluginSources } from "../api/plugins";
import { useEnvVolumes } from "../api/volumes";
import { useRuleContext } from "../api/queries";
import type { Environment } from "../api/types";
import { blockReason, environmentActions, layoutFor, type ActionId } from "../lib/rules";
import { ProvisionDialog, UpOptionsDialog, type Scope } from "./ActionDialogs";
import { MakeBoxDialog, PackageDialog } from "./MakeBoxDialog";
import { AddMachineButton } from "./AddMachineDialog";
import { useNavigate } from "@solidjs/router";
import { IconChevron, IconMore, IconSpinner } from "./icons";
import { useBusyText } from "./MachineParts";
import { STATE_LABEL, stateIcon } from "./ui";
import { ConfirmDialog } from "./Modal";
import { num } from "../lib/format";
import { plain } from "../lib/egress";
import { pluginsKeepingLaunched, volumesLostWithLastMachine } from "../lib/volumes";
import { plural } from "../lib/words";
import { PluginRef } from "./PluginSource";
import { ReasonButton, ReasonItem } from "./Reason";
import { RemoveEnvironmentDialog, removeBlockReason } from "./RemoveEnvironment";

const NAMES: Partial<Record<ActionId, string>> = {
  up: "Up",
  halt: "Halt",
  reload: "Reload",
  suspend: "Suspend",
  resume: "Resume",
  destroy: "Destroy",
  provision: "Provision",
  package: "Package",
};

type Dialog = null | "up" | "reload" | "provision" | "destroy" | "force-halt" | "package" | "make-box" | "remove";

/**
 * What the actions of one machine, or of every machine of an environment, share: which are available and why not, what
 * each would touch, and the dialogs some of them open. The environment's bar (`ActionBar`) and the machine page's panes
 * (`MachineActions`) both stand on it, so the rules are in one place.
 */
function createActions(p: { env: Environment; only?: string }) {
  const ctx = useRuleContext();
  const [dialog, setDialog] = createSignal<Dialog>(null);
  const scopedEnv = createMemo<Environment>(() =>
    p.only ? { ...p.env, machines: p.env.machines.filter((m) => m.name === p.only) } : p.env,
  );
  const single = () => p.only !== undefined;
  const acts = createMemo(() => environmentActions(scopedEnv(), ctx(), { explicit: single() }));
  const layout = createMemo(() => layoutFor(scopedEnv(), { explicit: single() }));
  const scope = (id: ActionId): Scope => ({
    env: p.env,
    machines: acts()[id].machines,
    excluded: acts()[id].excluded,
    single: single(),
  });
  const avail = (id: ActionId) => acts()[id].availability;
  const count = (id: ActionId) =>
    single() || acts()[id].machines.length <= 1 ? "" : ` (${acts()[id].machines.length})`;
  const suffix = () => (single() ? "" : " all");
  const text = (id: ActionId) => `${NAMES[id]}${id === "provision" ? "" : suffix()}${count(id)}`;

  async function quick(action: EnvAction, label: string) {
    await reportAction(
      `${label} on ${p.env.name}`,
      runEnvAction(p.env.name, action, { machines: acts()[action].machines }),
    );
  }

  // One line, only when something is holding every button back.
  const holdUp = createMemo(() => {
    if (!ctx().incusReady) return avail("up").reason ?? "Incus isn't ready yet.";
    if (!single()) return undefined;
    const m = scopedEnv().machines[0];
    return m ? blockReason(m, ctx()) : undefined;
  });

  const run = (id: ActionId) => (id === "provision" ? setDialog("provision") : void quick(id as EnvAction, NAMES[id]!));

  const item = (id: ActionId, label: string, go: () => void, danger = false) => (
    <ReasonItem enabled={avail(id).enabled} reason={avail(id).reason} danger={danger} onSelect={go}>
      {label}
    </ReasonItem>
  );

  return {
    env: () => p.env,
    only: () => p.only,
    scopedEnv,
    single,
    acts,
    layout,
    scope,
    avail,
    count,
    suffix,
    text,
    run,
    holdUp,
    item,
    dialog,
    setDialog,
    quick,
  };
}
type Actions = ReturnType<typeof createActions>;

/** The state of the machine, or of the environment in short ("2 of 3 running"), as the trigger of a menu with the actions that fit it. */
function StatePulldown(p: { a: Actions }) {
  const a = p.a;
  const navigate = useNavigate();
  const opId = () => a.scopedEnv().machines.find((m) => m.operation)?.operation;
  const busy = useBusyText(opId);
  const summary = () => {
    const ms = a.scopedEnv().machines;
    const first = ms[0]!.state;
    if (ms.every((m) => m.state === first)) return { state: first, text: STATE_LABEL[first] };
    const run = ms.filter((m) => m.state === "running").length;
    return run > 0
      ? { state: "running" as const, text: `${run} of ${ms.length} running` }
      : { state: first, text: "Mixed" };
  };
  let box: HTMLSpanElement | undefined;
  return (
    <span class="state-menu" ref={(el) => (box = el)}>
      <DropdownMenu placement="bottom-start" modal={false}>
        <DropdownMenu.Trigger
          class={busy() ? "badge info busy-pill state-trigger" : `state state-pill state-trigger ${summary().state}`}
          title={busy()}
          aria-label={`${busy() ?? summary().text}: ${a.single() ? `actions for ${a.only()}` : `environment actions for ${a.env().name}`}`}
        >
          <Show when={!busy()} fallback={<IconSpinner size={12} />}>
            {stateIcon(summary().state)}
          </Show>
          <span class={busy() ? "truncate-1" : undefined}>{busy() ?? summary().text}</span>
          <IconChevron size={12} />
        </DropdownMenu.Trigger>
        <DropdownMenu.Portal mount={box}>
          <DropdownMenu.Content class="menu">
            <Show when={opId()}>
              {(op) => (
                <>
                  <DropdownMenu.Item class="menu-item" onSelect={() => navigate(`/activity/${op()}`)}>
                    <span>View log</span>
                  </DropdownMenu.Item>
                  <DropdownMenu.Item class="menu-item danger" onSelect={() => void cancelWithToast(op())}>
                    <span>Cancel</span>
                  </DropdownMenu.Item>
                  <DropdownMenu.Separator class="menu-sep" />
                </>
              )}
            </Show>
            <For each={["up", "resume", "halt", "reload"] as ActionId[]}>
              {(id) => a.item(id, a.text(id), () => a.run(id))}
            </For>
            <DropdownMenu.Separator class="menu-sep" />
            {a.item("up", "Up with options...", () => a.setDialog("up"))}
            {a.item("reload", "Reload with options...", () => a.setDialog("reload"))}
            {a.item("suspend", a.text("suspend"), () => void a.quick("suspend", "Suspend"))}
            {a.item("halt", "Force stop...", () => a.setDialog("force-halt"))}
          </DropdownMenu.Content>
        </DropdownMenu.Portal>
      </DropdownMenu>
    </span>
  );
}

/** The one line that says why nothing can be done, when that is so. */
function HoldUp(p: { a: Actions; class?: string }) {
  return (
    <Show when={p.a.holdUp()}>
      {(why) => (
        <p class={`hint ${p.class ?? ""}`} role="status">
          {why()}
        </p>
      )}
    </Show>
  );
}

/** The dialogs that the menus and buttons of the actions open. */
function ActionDialogs(p: { a: Actions }) {
  const a = p.a;
  const close = () => a.setDialog(null);
  return (
    <>
      <UpOptionsDialog action="up" scope={a.scope("up")} open={a.dialog() === "up"} onClose={close} />
      <UpOptionsDialog action="reload" scope={a.scope("reload")} open={a.dialog() === "reload"} onClose={close} />
      <ProvisionDialog scope={a.scope("provision")} open={a.dialog() === "provision"} onClose={close} />
      <Show when={a.only()}>
        <PackageDialog
          env={a.env().name}
          machine={a.env().machines.find((m) => m.name === a.only())}
          open={a.dialog() === "package"}
          onClose={close}
        />
      </Show>
      <Show when={!a.single()}>
        <MakeBoxDialog
          env={a.env()}
          machines={a.acts().package.machines}
          open={a.dialog() === "make-box"}
          onClose={close}
        />
      </Show>
      <ConfirmDialog
        open={a.dialog() === "destroy"}
        onClose={close}
        title={
          a.single()
            ? `Destroy ${a.only()}?`
            : `Destroy ${a.acts().destroy.machines.length} machines in ${a.env().name}?`
        }
        confirmLabel="Destroy"
        busyWord="Destroying..."
        danger
        requireText={a.single() ? undefined : a.env().name}
        onConfirm={() =>
          runEnvAction(a.env().name, "destroy", {
            machines: a.acts().destroy.machines,
          }).then((op) => notifyStarted(`Destroy on ${a.env().name}`, op))
        }
      >
        <DestroyDetails env={a.scopedEnv()} all={a.env()} names={a.acts().destroy.machines} />
      </ConfirmDialog>
      <Show when={!a.single()}>
        <RemoveEnvironmentDialog env={a.env()} open={a.dialog() === "remove"} onClose={close} />
      </Show>
      <ConfirmDialog
        open={a.dialog() === "force-halt"}
        onClose={close}
        title="Force stop?"
        confirmLabel="Cut the power"
        busyWord="Cutting the power..."
        danger
        onConfirm={() =>
          runEnvAction(a.env().name, "halt", {
            machines: a.acts().halt.machines,
            force: true,
          }).then((op) => notifyStarted(`Force stop on ${a.env().name}`, op))
        }
      >
        <p>
          This cuts the power to <span class="mono">{a.acts().halt.machines.join(", ")}</span> instead of shutting down
          cleanly. Unsaved data in the machine can be lost.
        </p>
      </ConfirmDialog>
    </>
  );
}

/**
 * Lifecycle actions for every machine of an environment: its state as a pull-down (the operation while one runs, and the
 * actions that fit), and a More menu with Provision and Destroy. A machine's own are in the machine page's panes
 * (`MachineActions`).
 */
export function ActionBar(p: { env: Environment }) {
  const a = createActions(p);
  const shown = (id: ActionId) => (a.layout().buttons as ActionId[]).includes(id);
  const hidden = (id: ActionId) => <Show when={!shown(id)}>{a.item(id, a.text(id), () => a.run(id))}</Show>;
  const Btn = (q: { id: ActionId }) => (
    <ReasonButton
      class={a.layout().primary === q.id ? "primary" : ""}
      enabled={a.avail(q.id).enabled}
      reason={a.avail(q.id).reason}
      onClick={() => a.run(q.id)}
    >
      {a.text(q.id)}
    </ReasonButton>
  );
  const destroy = () =>
    a.item("destroy", `Destroy${a.suffix()}${a.count("destroy")}...`, () => a.setDialog("destroy"), true);
  // Removing the environment itself (its record in the daemon) is for one whose machines are all gone; while one exists it says which.
  const remove = () => {
    const why = () => removeBlockReason(p.env);
    return (
      <ReasonItem enabled={why() === undefined} reason={why()} danger onSelect={() => a.setDialog("remove")}>
        Remove environment...
      </ReasonItem>
    );
  };
  let bar: HTMLDivElement | undefined;
  return (
    <div class="stack">
      <div class="row" role="group" aria-label="Environment actions" ref={(el) => (bar = el)}>
        <Show
          when={p.env.machines.length > 0}
          fallback={
            // No machine to sum up: the buttons that fit, and the whole list in More.
            <>
              <For each={a.layout().buttons}>{(id) => <Btn id={id} />}</For>
              <DropdownMenu placement="bottom-end" modal={false}>
                <DropdownMenu.Trigger class="btn">
                  <IconMore />
                  More
                  <IconChevron />
                </DropdownMenu.Trigger>
                <DropdownMenu.Portal mount={bar}>
                  <DropdownMenu.Content class="menu">
                    {hidden("up")}
                    {hidden("resume")}
                    {hidden("halt")}
                    {hidden("reload")}
                    {hidden("provision")}
                    {a.item("up", "Up with options...", () => a.setDialog("up"))}
                    {a.item("reload", "Reload with options...", () => a.setDialog("reload"))}
                    {a.item("suspend", a.text("suspend"), () => void a.quick("suspend", "Suspend"))}
                    {a.item("halt", "Force stop...", () => a.setDialog("force-halt"))}
                    {a.item("package", "Make a box...", () => a.setDialog("make-box"))}
                    <DropdownMenu.Separator class="menu-sep" />
                    {destroy()}
                    {remove()}
                  </DropdownMenu.Content>
                </DropdownMenu.Portal>
              </DropdownMenu>
            </>
          }
        >
          <StatePulldown a={a} />
          <DropdownMenu placement="bottom-end" modal={false}>
            <DropdownMenu.Trigger class="btn">
              <IconMore />
              More
              <IconChevron />
            </DropdownMenu.Trigger>
            <DropdownMenu.Portal mount={bar}>
              <DropdownMenu.Content class="menu">
                {a.item("provision", a.text("provision"), () => a.run("provision"))}
                {a.item("package", "Make a box...", () => a.setDialog("make-box"))}
                <DropdownMenu.Separator class="menu-sep" />
                {destroy()}
                {remove()}
              </DropdownMenu.Content>
            </DropdownMenu.Portal>
          </DropdownMenu>
        </Show>
        <AddMachineButton env={p.env} />
      </div>
      <HoldUp a={a} />
      <ActionDialogs a={a} />
    </div>
  );
}

const MachineActionsContext = createContext<Actions>();
const useMachineActions = () => {
  const a = useContext(MachineActionsContext);
  if (!a) throw new Error("machine actions are used outside <MachineActions>");
  return a;
};

/**
 * The actions of one machine, for the panes of its Overview that hold them (`MachineStatePulldown`, `ProvisionButton`,
 * `OtherActions`): one set of availability rules and one host for the dialogs they open.
 */
export function MachineActions(p: { env: Environment; machine: string; children: JSX.Element }) {
  const a = createActions({
    get env() {
      return p.env;
    },
    get only() {
      return p.machine;
    },
  });
  return (
    <MachineActionsContext.Provider value={a}>
      {p.children}
      <ActionDialogs a={a} />
    </MachineActionsContext.Provider>
  );
}

/** The machine's state as a pull-down of its actions, with the line that says why they are held back. */
export function MachineStatePulldown() {
  const a = useMachineActions();
  return (
    <>
      <StatePulldown a={a} />
      <HoldUp a={a} />
    </>
  );
}

/** Opens the Provision dialog (all of the machine's provisioners, or the ones picked, including those that run only when asked); off, with its reason beside it, when it can't run. */
export function ProvisionButton() {
  const a = useMachineActions();
  return (
    <ReasonButton
      class="small"
      enabled={a.avail("provision").enabled}
      reason={a.avail("provision").reason}
      visible
      onClick={() => a.run("provision")}
    >
      Run all...
    </ReasonButton>
  );
}

/** Package as a box and Destroy: what is done to the machine once, rather than to keep it going. */
export function OtherActions() {
  const a = useMachineActions();
  const row = (id: ActionId, label: string, said: string, go: () => void, danger = false) => {
    const why = createUniqueId();
    return (
      <div class="row">
        <ReasonButton
          class={danger ? "danger" : ""}
          enabled={a.avail(id).enabled}
          describedBy={why}
          reason={a.avail(id).reason}
          onClick={go}
        >
          {label}
        </ReasonButton>
        <span id={why} class="hint">
          {a.avail(id).reason ?? said}
        </span>
      </div>
    );
  };
  return (
    <section class="card" aria-labelledby="ov-other">
      <h2 id="ov-other" class="card-head section-title">
        Other actions
      </h2>
      <div class="card-body stack">
        {row(
          "package",
          "Package as a box...",
          "Turns the machine, stopped or running, into a box that other machines can be made from.",
          () => a.setDialog("package"),
        )}
        {row(
          "destroy",
          "Destroy...",
          "Deletes the machine, its snapshots and any network nothing else uses. It asks first.",
          () => a.setDialog("destroy"),
          true,
        )}
      </div>
    </section>
  );
}

export function DestroyDetails(p: { env: Environment; all: Environment; names: string[] }) {
  const skipped = () => p.env.machines.filter((m) => !p.names.includes(m.name));
  const kept = useKeptLines(
    () => p.env.name,
    () => p.names,
  );
  // The volumes go with the last machine of the environment (docs/volumes.md). Until the list is here nothing is said, and the dialog is not held.
  const vols = useEnvVolumes(() => p.all.name);
  const lost = () => volumesLostWithLastMachine(p.all.machines, p.names, vols.data ?? []);
  // A launched environment is forgotten with its last machine, unless a plugin is on in it or has data in it: then it stays until removed.
  const plugins = useEnvPlugins(() => p.all.name);
  const staying = () => pluginsKeepingLaunched(p.all, p.names, vols.data ?? [], plugins.data ?? []);
  const sources = usePluginSources(() => staying().length > 0);
  return (
    <>
      <p>
        This deletes these machines, their snapshots and any network nothing else uses. It can't be undone. Files in
        synced folders on the host stay.
      </p>
      <p>
        What you decided for {p.names.length === 1 ? "it" : "them"} (introspection grants, the ssh-agent policy) is
        forgotten too: a machine made again under the same name starts without it.
      </p>
      <Show when={(kept() ?? 0) > 0}>
        <p data-testid="destroy-logs">
          The {num(kept()!)} {plural(kept()!, "line")} of {p.names.length === 1 ? "its" : "their"} logs that the daemon
          keeps will be deleted too.
        </p>
      </Show>
      <Show when={lost().length > 0}>
        <p data-testid="destroy-volumes">
          No machine of the environment will be left, so its {plural(lost().length, "volume")}{" "}
          <For each={lost()}>
            {(n, i) => (
              <>
                {i() > 0 ? ", " : ""}
                <span class="mono">{plain(n)}</span>
              </>
            )}
          </For>{" "}
          {lost().length === 1 ? "is" : "are"} deleted too, with the files in {lost().length === 1 ? "it" : "them"}. To
          keep {lost().length === 1 ? "it" : "them"}, leave at least one machine.
        </p>
      </Show>
      <Show when={staying().length > 0}>
        <p data-testid="destroy-stays">
          The environment stays, with the {staying().length === 1 ? "plugin" : "plugins"}{" "}
          <For each={staying()}>
            {(n, i) => (
              <>
                <Show when={i() > 0}>, </Show>
                <PluginRef name={n} source={sources(n)} />
              </>
            )}
          </For>{" "}
          and {staying().length === 1 ? "its" : "their"} data, until you remove it. Removing it stops{" "}
          {staying().length === 1 ? "the plugin" : "them"} and deletes {staying().length === 1 ? "its" : "their"} data.
        </p>
      </Show>
      <ul class="affected">
        <For each={p.env.machines.filter((m) => p.names.includes(m.name))}>
          {(m) => (
            <li>
              <span class="mono">{m.name}</span> ({m.type}
              <Show when={m.instance}>
                , Incus instance <span class="mono">{m.instance}</span>
              </Show>
              )
            </li>
          )}
        </For>
      </ul>
      <Show when={skipped().length > 0}>
        <p class="hint">
          Not included:{" "}
          <span class="mono">
            {skipped()
              .map((m) => m.name)
              .join(", ")}
          </span>{" "}
          (not created, or busy).
        </p>
      </Show>
    </>
  );
}
