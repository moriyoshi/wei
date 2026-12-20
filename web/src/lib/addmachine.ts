import type { Box, BoxLaunch, Environment, Plugin, Server } from "../api/types";
import { CLI } from "./cli";
import { checkLaunch, launchBlocker, launchBody, suggestName, type LaunchErrors, type LaunchForm } from "./launch";

/** The body of `POST /environments/{env}/:add-machine`: a launch's fields for one machine, the box by its id, and the plugins whose list the machine joins. */
export type MachineAddBody = Omit<BoxLaunch, "plugins"> & { box: string; plugin_machines?: string[] };

/**
 * Why a machine can't be added to this environment, in words, or undefined. The daemon says the same (`machines_from_vagrantfile`,
 * `environment_not_launched`), so the page says it before the press: an environment of a Vagrantfile takes its machines from it.
 */
export function addMachineBlocker(env: Pick<Environment, "project_path" | "launched_from">, incusReady: boolean) {
  if (env.project_path) return `Its machines come from its Vagrantfile. Add the machine there and run ${CLI} up.`;
  if (!env.launched_from)
    return "Only an environment made by launching a box takes a machine this way. A client put this one's machines.";
  if (!incusReady) return "Incus isn't ready yet.";
  return undefined;
}

/** The boxes a machine can be made from here: the ones a launch could use (not a plugin's image, not a virtual machine on a host that has none). */
export function usableBoxes(
  boxes: readonly Box[] | undefined,
  server: Pick<Server, "features" | "host"> | undefined,
  pluginImages: Map<string, string> | undefined,
): Box[] {
  return (boxes ?? []).filter((b) => !launchBlocker(b, server, pluginImages));
}

/** The box the environment was launched from (by name; the first of its versions and types), else the first usable box. */
export function defaultBox(env: Pick<Environment, "launched_from">, usable: readonly Box[]): Box | undefined {
  return usable.find((b) => b.name === env.launched_from) ?? usable[0];
}

/** A machine name nobody in the environment uses, from the box's name. */
export function suggestMachineName(box: string, env: Pick<Environment, "machines">): string {
  return suggestName(
    box,
    env.machines.map((m) => m.name),
  );
}

/** The rules of a launch's form, checked for a machine of an environment: the name has to be free among its machines (an environment of that name is no matter). */
export function checkAddMachine(f: LaunchForm, env: Pick<Environment, "name" | "machines">): LaunchErrors {
  const e = checkLaunch(f, []);
  const name = f.name.trim();
  if (!e["/name"] && env.machines.some((m) => m.name === name))
    e["/name"] = `${env.name} has a machine called ${name} already. Pick another name.`;
  return e;
}

/** The request body: the form as a launch sends it, less the plugins, plus the box and the plugins whose machine list the machine joins. */
export function addMachineBody(f: Omit<LaunchForm, "plugins">, box: Box, joins: readonly string[]): MachineAddBody {
  const body: MachineAddBody = { ...launchBody(f, box.type === "vm"), box: box.id };
  if (joins.length) body.plugin_machines = [...joins];
  return body;
}

/** The plugins of an environment that serve only a list of machines: the ones a person decides about when a machine is added. */
export function listedPlugins(plugins: readonly Plugin[] | undefined): Plugin[] {
  return (plugins ?? []).filter((p) => p.enabled && p.machines && !p.machines.all);
}

/** The plugins that are on and serve every machine: the new machine is served by them without a word. */
export function servingAll(plugins: readonly Plugin[] | undefined): Plugin[] {
  return (plugins ?? []).filter((p) => p.enabled && !(p.machines && !p.machines.all));
}
