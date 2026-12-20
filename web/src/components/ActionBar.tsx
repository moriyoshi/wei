import { createMemo, createSignal, For, Show } from "solid-js";
import { DropdownMenu } from "@kobalte/core/dropdown-menu";
import { cancelWithToast, notifyStarted, reportAction, runEnvAction, type EnvAction } from "../api/actions";
import { useKeptLines } from "../api/logs";
import { useRuleContext } from "../api/queries";
import type { Environment } from "../api/types";
import { blockReason, environmentActions, layoutFor, type ActionId } from "../lib/rules";
import { PackageDialog, ProvisionDialog, UpOptionsDialog, type Scope } from "./ActionDialogs";
import { useNavigate } from "@solidjs/router";
import { IconChevron, IconMore, IconSpinner } from "./icons";
import { useBusyText } from "./MachineParts";
import { STATE_LABEL, stateIcon } from "./ui";
import { ConfirmDialog } from "./Modal";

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

type Dialog = null | "up" | "reload" | "provision" | "destroy" | "force-halt" | "package";

/**
 * Lifecycle actions for one machine, or for every machine of an environment.
 * Only steps that make sense in the current state get a button; the rest, with
 * the reason when they are off, are in the More menu.
 */
export function ActionBar(p: {
  env: Environment;
  only?: string;
  /** The machine page's header: one state pull-down holds the operation, the actions and More (needs `only`). */ stateMenu?: boolean;
}) {
  const navigate = useNavigate();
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
  const shown = (id: ActionId) => (layout().buttons as ActionId[]).includes(id);

  const Btn = (q: { id: ActionId }) => (
    <button
      type="button"
      class={`btn ${layout().primary === q.id ? "primary" : ""}`}
      disabled={!avail(q.id).enabled}
      title={avail(q.id).reason}
      onClick={() => run(q.id)}
    >
      {text(q.id)}
    </button>
  );

  // Not a Kobalte `disabled` item: those can't be reached with the keyboard, and
  // the reason is the point. Selecting an off item keeps the menu open.
  const item = (id: ActionId, label: string, go: () => void, danger = false) => (
    <DropdownMenu.Item
      class={`menu-item ${danger ? "danger" : ""} ${avail(id).enabled ? "" : "is-off"}`}
      aria-disabled={avail(id).enabled ? undefined : "true"}
      closeOnSelect={avail(id).enabled}
      onSelect={() => avail(id).enabled && go()}
    >
      <span>{label}</span>
      <Show when={avail(id).reason}>
        <span class="why">{avail(id).reason}</span>
      </Show>
    </DropdownMenu.Item>
  );
  const hidden = (id: ActionId, go: () => void) => <Show when={!shown(id)}>{item(id, text(id), go)}</Show>;

  // On the machine page the state pull-down holds the lifecycle actions; Provision, Package and Destroy are in a More menu beside it.
  const pulldown = () => !!p.stateMenu && scopedEnv().machines.length > 0;
  const moreItems = () => (
    <>
      <Show when={!pulldown()}>
        {hidden("up", () => run("up"))}
        {hidden("resume", () => run("resume"))}
        {hidden("halt", () => run("halt"))}
        {hidden("reload", () => run("reload"))}
        {hidden("provision", () => run("provision"))}
      </Show>
      {item("up", "Up with options...", () => setDialog("up"))}
      {item("reload", "Reload with options...", () => setDialog("reload"))}
      {item("suspend", text("suspend"), () => void quick("suspend", "Suspend"))}
      {item("halt", "Force stop...", () => setDialog("force-halt"))}
      <Show when={single() && !pulldown()}>{item("package", "Package as a box...", () => setDialog("package"))}</Show>
      <Show when={!pulldown()}>
        <DropdownMenu.Separator class="menu-sep" />
        {item("destroy", `Destroy${suffix()}${count("destroy")}...`, () => setDialog("destroy"), true)}
      </Show>
    </>
  );

  // The state is the trigger (a machine's, or the environment's in short: "2 of 3 running"). While an operation runs it shows
  // the operation instead, as the busy pill did.
  const opId = () => scopedEnv().machines.find((m) => m.operation)?.operation;
  const busy = useBusyText(opId);
  const summary = () => {
    const ms = scopedEnv().machines;
    const first = ms[0]!.state;
    if (ms.every((m) => m.state === first)) return { state: first, text: STATE_LABEL[first] };
    const run = ms.filter((m) => m.state === "running").length;
    return run > 0
      ? { state: "running" as const, text: `${run} of ${ms.length} running` }
      : { state: first, text: "Mixed" };
  };
  let box: HTMLSpanElement | undefined;
  const StatePulldown = () => (
    <span class="state-menu" ref={(el) => (box = el)}>
      <DropdownMenu placement="bottom-start" modal={false}>
        <DropdownMenu.Trigger
          class={busy() ? "badge info busy-pill state-trigger" : `state state-pill state-trigger ${summary().state}`}
          title={busy()}
          aria-label={`${busy() ?? summary().text}: ${single() ? `actions for ${p.only}` : `environment actions for ${p.env.name}`}`}
        >
          <Show when={!busy()} fallback={<IconSpinner size={12} />}>
            {stateIcon(summary().state)}
          </Show>
          <span class={busy() ? "badge-text" : undefined}>{busy() ?? summary().text}</span>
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
              {(id) => item(id, text(id), () => run(id))}
            </For>
            <DropdownMenu.Separator class="menu-sep" />
            {moreItems()}
          </DropdownMenu.Content>
        </DropdownMenu.Portal>
      </DropdownMenu>
    </span>
  );

  let bar: HTMLDivElement | undefined;
  return (
    <div class="stack">
      <div
        class="row"
        role="group"
        aria-label={single() ? "Machine actions" : "Environment actions"}
        ref={(el) => (bar = el)}
      >
        <Show
          when={pulldown()}
          fallback={
            <>
              <For each={layout().buttons}>{(id) => <Btn id={id} />}</For>
              <DropdownMenu placement="bottom-end" modal={false}>
                <DropdownMenu.Trigger class="btn">
                  <IconMore />
                  More
                  <IconChevron />
                </DropdownMenu.Trigger>
                <DropdownMenu.Portal mount={bar}>
                  <DropdownMenu.Content class="menu">{moreItems()}</DropdownMenu.Content>
                </DropdownMenu.Portal>
              </DropdownMenu>
            </>
          }
        >
          <StatePulldown />
          <DropdownMenu placement="bottom-end" modal={false}>
            <DropdownMenu.Trigger class="btn">
              <IconMore />
              More
              <IconChevron />
            </DropdownMenu.Trigger>
            <DropdownMenu.Portal mount={bar}>
              <DropdownMenu.Content class="menu">
                {item("provision", text("provision"), () => run("provision"))}
                <Show when={single()}>{item("package", "Package as a box...", () => setDialog("package"))}</Show>
                <DropdownMenu.Separator class="menu-sep" />
                {item("destroy", `Destroy${suffix()}${count("destroy")}...`, () => setDialog("destroy"), true)}
              </DropdownMenu.Content>
            </DropdownMenu.Portal>
          </DropdownMenu>
        </Show>
      </div>
      <Show when={holdUp()}>
        {(why) => (
          <p class="hint m-0" role="status">
            {why()}
          </p>
        )}
      </Show>

      <UpOptionsDialog action="up" scope={scope("up")} open={dialog() === "up"} onClose={() => setDialog(null)} />
      <UpOptionsDialog
        action="reload"
        scope={scope("reload")}
        open={dialog() === "reload"}
        onClose={() => setDialog(null)}
      />
      <ProvisionDialog scope={scope("provision")} open={dialog() === "provision"} onClose={() => setDialog(null)} />
      <Show when={p.only}>
        <PackageDialog
          env={p.env.name}
          machine={p.only!}
          open={dialog() === "package"}
          onClose={() => setDialog(null)}
        />
      </Show>
      <ConfirmDialog
        open={dialog() === "destroy"}
        onClose={() => setDialog(null)}
        title={single() ? `Destroy ${p.only}?` : `Destroy ${acts().destroy.machines.length} machines in ${p.env.name}?`}
        confirmLabel="Destroy"
        danger
        requireText={single() ? undefined : p.env.name}
        onConfirm={() =>
          runEnvAction(p.env.name, "destroy", { machines: acts().destroy.machines }).then((op) =>
            notifyStarted(`Destroy on ${p.env.name}`, op),
          )
        }
      >
        <DestroyDetails env={scopedEnv()} names={acts().destroy.machines} />
      </ConfirmDialog>
      <ConfirmDialog
        open={dialog() === "force-halt"}
        onClose={() => setDialog(null)}
        title="Force stop?"
        confirmLabel="Cut the power"
        danger
        onConfirm={() =>
          runEnvAction(p.env.name, "halt", { machines: acts().halt.machines, force: true }).then((op) =>
            notifyStarted(`Force stop on ${p.env.name}`, op),
          )
        }
      >
        <p>
          This cuts the power to <span class="mono">{acts().halt.machines.join(", ")}</span> instead of shutting down
          cleanly. Unsaved data in the machine can be lost.
        </p>
      </ConfirmDialog>
    </div>
  );
}

function DestroyDetails(p: { env: Environment; names: string[] }) {
  const skipped = () => p.env.machines.filter((m) => !p.names.includes(m.name));
  const kept = useKeptLines(
    () => p.env.name,
    () => p.names,
  );
  return (
    <>
      <p>
        This deletes these machines, their snapshots and any network nothing else uses. It can't be undone. Files in
        synced folders on the host stay.
      </p>
      <Show when={(kept() ?? 0) > 0}>
        <p data-testid="destroy-logs">
          The {kept()!.toLocaleString("en-US")} {kept() === 1 ? "line" : "lines"} of{" "}
          {p.names.length === 1 ? "its" : "their"} logs that the daemon keeps will be deleted too.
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
