import { createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { notifyStarted, reportAction, runEnvAction, runMachineAction } from "../api/actions";
import { useRuleContext } from "../api/queries";
import type { Box, Environment, Machine } from "../api/types";
import { machineActions } from "../lib/rules";
import { EnvSource } from "./EnvSource";
import { AiBadge } from "./AiBadge";
import { PublicBadge } from "./Funnel";
import { IconButton } from "./IconButton";
import { IconPlay, IconStop, IconTrash } from "./icons";
import { ConfirmDialog } from "./Modal";
import { BusyLine } from "./MachineParts";
import { StateBadge } from "./ui";

export interface BoxMachine {
  env: Environment;
  m: Machine;
}

/** Every machine made from this box, in any environment. */
export function machinesOf(box: Box, envs: readonly Environment[]): BoxMachine[] {
  return envs.flatMap((env) =>
    env.machines.filter((m) => m.box === box.name && m.type === box.type).map((m) => ({ env, m })),
  );
}

const enc = encodeURIComponent;
const machineHref = (x: BoxMachine) => `/environments/${enc(x.env.name)}/machines/${enc(x.m.name)}`;

export function BoxMachines(p: { box: Box; items: BoxMachine[] }) {
  const [terminating, setTerminating] = createSignal<BoxMachine>();
  return (
    <>
      <div class="table-wrap">
        <table class="t act-end">
          <caption class="sr-only">Machines from this box</caption>
          <thead>
            <tr>
              <th scope="col">Machine</th>
              <th scope="col">State</th>
              <th scope="col" class="hide-sm">
                Belongs to
              </th>
              <th scope="col">
                <span class="sr-only">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            <For each={p.items}>{(x) => <Row x={x} onTerminate={setTerminating} />}</For>
          </tbody>
        </table>
      </div>
      <TerminateDialog box={p.box} x={terminating()} onClose={() => setTerminating(undefined)} />
    </>
  );
}

function Row(p: { x: BoxMachine; onTerminate: (x: BoxMachine) => void }) {
  const ctx = useRuleContext();
  const can = () => machineActions(p.x.m, ctx());
  // One button that fits the state: stop what runs, start what doesn't.
  const toggle = () => {
    const m = p.x.m;
    if (m.state === "running") return { id: "halt" as const, text: "Stop" };
    return {
      id: m.state === "saved" ? ("resume" as const) : ("up" as const),
      text: "Start",
    };
  };
  const t = () => toggle();
  return (
    <tr>
      <td>
        <A class="mono item-name tap-link" href={machineHref(p.x)}>
          {p.x.m.name}
        </A>
        <AiBadge env={p.x.env.name} machine={p.x.m.name} />
        <PublicBadge env={p.x.env.name} machine={p.x.m.name} />
        <Show when={p.x.env.name !== p.x.m.name}>
          <div class="hint">
            in{" "}
            <A class="mono tap-link" href={`/environments/${enc(p.x.env.name)}`}>
              {p.x.env.name}
            </A>
          </div>
        </Show>
        {/* A project path is long and its table column is hidden on a phone; the environment's name is enough there. */}
        <Show when={!p.x.env.project_path}>
          <div class="hint show-sm">
            <EnvSource env={p.x.env} />
          </div>
        </Show>
      </td>
      <td>
        <StateBadge state={p.x.m.state} />
        <Show when={p.x.m.operation}>
          <BusyLine id={p.x.m.operation!} />
        </Show>
      </td>
      <td class="hide-sm hint">
        <EnvSource env={p.x.env} />
      </td>
      <td>
        {/* One pair in the same two places whatever the state: start or stop what the state asks for, and terminate. */}
        <span class="row-inline">
          <IconButton
            label={`${t().text} ${p.x.m.name}`}
            disabled={!can()[t().id].enabled}
            reason={can()[t().id].reason}
            onClick={() =>
              void reportAction(`${t().text} on ${p.x.m.name}`, runMachineAction(p.x.env.name, p.x.m.name, t().id))
            }
          >
            {t().id === "halt" ? <IconStop /> : <IconPlay />}
          </IconButton>
          <IconButton
            label={`Terminate ${p.x.m.name}`}
            danger
            disabled={!can().destroy.enabled}
            reason={can().destroy.reason}
            onClick={() => p.onTerminate(p.x)}
          >
            <IconTrash />
          </IconButton>
        </span>
      </td>
    </tr>
  );
}

function TerminateDialog(p: { box: Box; x?: BoxMachine; onClose: () => void }) {
  const launched = () => !p.x?.env.project_path;
  return (
    <ConfirmDialog
      open={!!p.x}
      onClose={p.onClose}
      title={`Terminate ${p.x?.m.name ?? ""}?`}
      confirmLabel="Terminate"
      busyWord="Terminating..."
      danger
      onConfirm={() =>
        runEnvAction(p.x!.env.name, "destroy", {
          machines: [p.x!.m.name],
        }).then((op) => notifyStarted(`Terminating ${p.x?.m.name}`, op))
      }
    >
      <p>
        Terminate is the same as Destroy. It deletes machine <span class="mono">{p.x?.m.name}</span> from this host,
        with all its files and all its snapshots. This can't be undone.
      </p>
      <Show
        when={launched()}
        fallback={
          <p>
            It belongs to the project <span class="mono">{p.x?.env.name}</span> at{" "}
            <span class="mono">{p.x?.env.project_path}</span>. The project's Vagrantfile stays, so the next{" "}
            <span class="mono">up</span> creates the machine again, empty.
          </p>
        }
      >
        <p>
          It was launched from box <span class="mono">{p.box.name}</span>, so its environment{" "}
          <span class="mono">{p.x?.env.name}</span> goes away with it. The box stays, and you can launch another machine
          from it.
        </p>
      </Show>
    </ConfirmDialog>
  );
}
