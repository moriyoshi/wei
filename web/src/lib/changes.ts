import type { ChangeEntry } from "../api/types";
import { oneLine } from "./lifecycle";
import { label } from "./rules";

/** The kinds a person can filter by, with their words. */
export const KIND_CHOICES: [value: string, words: string][] = [
  ["operation", "Operations"],
  ["volume", "Volumes"],
  ["egress-rule", "Network rules"],
  ["ssh-server", "SSH servers"],
  ["service", "Services"],
  ["usb", "USB devices"],
  ["lifecycle", "Application"],
  ["plugin", "Plugins"],
  ["incus-config", "Incus options"],
  ["funnel", "Public (Funnel)"],
];

/** The classes of who made a change, with their words. */
export const BY_CHOICES: [value: string, words: string][] = [
  ["person", "People"],
  ["vagrantfile", "Vagrantfile"],
  ["machine", "Machines"],
  ["daemon", "The daemon"],
];

export const KIND_WORDS: Record<string, string> = Object.fromEntries(KIND_CHOICES);

const INCUS_CONFIG_ACTIONS: Record<string, string> = {
  allow: "allowed",
  decline: "declined",
  revoke: "taken back",
};

/** A Tailscale Funnel rule (`funnel`): who opened it to the internet, closed it or declined a Vagrantfile's ask, and what the daemon ended or saw fail. */
const FUNNEL_ACTIONS: Record<string, string> = {
  open: "opened to the internet",
  close: "closed",
  decline: "ask declined",
  error: "gave up (the service is not reachable)",
};

const VOLUME_ACTIONS: Record<string, string> = {
  create: "created",
  delete: "deleted",
  resize: "resized",
  member_add: "member added",
  member_remove: "member removed",
  member_set: "members changed",
  mount: "mounted",
  unmount: "unmounted",
  attach: "attached to a machine",
  detach: "detached from a machine",
  files: "files changed",
  snapshot: "snapshot saved",
  snapshot_delete: "snapshot deleted",
  restore: "restored from a snapshot",
  sync: "synced with the Vagrantfile",
  refuse: "request refused",
  request: "asked by a machine",
  project: "files put in a machine",
  unproject: "files taken out of a machine",
};

const EGRESS_ACTIONS: Record<string, string> = {
  add: "rule added",
  change: "rule changed",
  delete: "rule deleted",
  sync_add: "rule from the Vagrantfile",
  sync_remove: "rule dropped by the Vagrantfile",
  adopt: "Vagrantfile's rules adopted",
  forget: "rules removed",
  ask: "asking changed",
  rotate_ca: "certificate authority made again",
  forget_environment: "environment forgotten",
};

const SSH_ACTIONS: Record<string, string> = {
  found: "found in the machine",
  found_again: "running again",
  stopped: "stopped",
  absent: "gone from the machine",
};

const SERVICE_ACTIONS: Record<string, string> = {
  first_boot: "first boot done",
  ready: "is ready",
  not_ready: "stopped answering",
  failed: "failed",
};

const PLUGIN_ACTIONS: Record<string, string> = {
  enable: "turned on",
  disable: "turned off",
  running: "is running",
  stop: "stopped (no machine runs)",
  restart: "crashed and is started again",
  failed: "given up on",
  remove: "removed with the environment",
  accept: "permissions accepted again",
  decline: "declined (the Vagrantfile lists it)",
  health: "health changed",
};

const USB_ACTIONS: Record<string, string> = {
  attach: "attached to a machine",
  detach: "detached from a machine",
  refused: "attach refused",
};

/**
 * The application inside a machine (`lifecycle`): its settings are applied, it is restarted, a restart becomes pending or the machine has
 * nothing pending any more. The detail names parameters, never a value; it is the box's word and goes through `plain`.
 */
function lifecycleWords(e: ChangeEntry): string {
  const names = oneLine(e.detail, 120);
  switch (e.action) {
    case "configure":
      return `Application configured${names ? ` after a change of ${names}` : ""}`;
    case "restart":
      return e.outcome === "ok" ? "Application restarted" : "Application restart";
    case "pending":
      return `Application: restart pending${names ? ` for ${names}` : ""}`;
    case "settled":
      return "Application: nothing pending any more";
  }
  return `Application: ${oneLine(e.action)}`;
}

/** What happened, in words. An action or kind that this page doesn't know is shown as the daemon says it. */
export function actionWords(e: ChangeEntry): string {
  switch (e.kind) {
    case "operation":
      return label(e.action as Parameters<typeof label>[0]);
    case "volume":
      return `Volume ${VOLUME_ACTIONS[e.action] ?? e.action}`;
    case "egress-rule":
      return `Network: ${EGRESS_ACTIONS[e.action] ?? e.action}`;
    case "ssh-server":
      return `SSH server ${SSH_ACTIONS[e.action] ?? e.action}`;
    case "service":
      return `Service ${SERVICE_ACTIONS[e.action] ?? e.action}`;
    case "usb":
      return `USB device ${USB_ACTIONS[e.action] ?? e.action}`;
    case "plugin":
      return `Plugin ${PLUGIN_ACTIONS[e.action] ?? e.action}`;
    case "incus-config":
      return `Incus options ${INCUS_CONFIG_ACTIONS[e.action] ?? e.action}`;
    case "funnel":
      return `Funnel ${FUNNEL_ACTIONS[e.action] ?? e.action}`;
    case "lifecycle":
      return lifecycleWords(e);
  }
  return `${e.kind}: ${e.action}`;
}

/** Who, in words. */
export function byWords(e: ChangeEntry): string {
  switch (e.by_class) {
    case "person":
      return "A person";
    case "vagrantfile":
      return "The Vagrantfile";
    case "machine":
      return e.by.startsWith("machine:") ? `Machine ${e.by.slice("machine:".length)}` : "A machine";
    case "daemon":
      return "The daemon";
  }
  return e.by;
}

export const OUTCOME_WORDS: Record<string, string> = {
  started: "Started",
  ok: "Done",
  failed: "Failed",
  refused: "Refused",
  cancelled: "Cancelled",
};

export function outcomeTone(outcome: string): "ok" | "bad" | "warn" | "info" {
  return outcome === "ok"
    ? "ok"
    : outcome === "failed" || outcome === "refused"
      ? "bad"
      : outcome === "started"
        ? "info"
        : "warn";
}

/** The address of the Activity page with a filter (an environment, a kind, a class of actor). */
export function activityHref(f: { env?: string; kind?: string; by?: string } = {}): string {
  const q = new URLSearchParams();
  if (f.env) q.set("env", f.env);
  if (f.kind) q.set("kind", f.kind);
  if (f.by) q.set("by", f.by);
  const s = q.toString();
  return `/activity${s ? `?${s}` : ""}`;
}
