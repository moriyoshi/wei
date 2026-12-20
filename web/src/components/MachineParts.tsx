import { AgentUpdateLine } from "./AgentUpdate";
import { For, Show } from "solid-js";
import { useNavigate } from "@solidjs/router";
import { DropdownMenu } from "@kobalte/core/dropdown-menu";
import { cancelWithToast } from "../api/actions";
import type { Machine, MachinePort } from "../api/types";
import { portLink } from "../lib/ports";
import { label } from "../lib/rules";
import { IconChevron, IconError, IconExternal, IconSpinner, IconWarn } from "./icons";
import { useRunningOps } from "../api/queries";
import { CopyButton } from "./CopyButton";
import { LicenseLine } from "./WindowsLicense";
import { Badge } from "./ui";

export function PortItem(p: { port: MachinePort }) {
  const href = () => portLink(p.port);
  const text = () => `${p.port.host_ip}:${p.port.host}`;
  return (
    <li class="mono port-item">
      <Show
        when={href()}
        fallback={
          <>
            <span>{text()}</span>
            <CopyButton icon small label={`Copy ${text()}`} text={text} />
          </>
        }
      >
        <a href={href()} target="_blank" rel="noopener noreferrer" aria-label={`Open ${text()} in a new tab`}>
          {text()} <IconExternal size={12} />
        </a>
      </Show>
      <span class="muted">
        to {p.port.guest}/{p.port.protocol}
      </span>
      <Show when={p.port.corrected}>
        <Badge tone="warn" title="The port you asked for was taken, so another one was used.">
          corrected, asked for {p.port.requested_host}
        </Badge>
      </Show>
    </li>
  );
}

export function PortList(p: { ports?: MachinePort[] }) {
  return (
    <Show when={p.ports?.length} fallback={<span class="muted">No forwarded ports</span>}>
      <ul class="plain-list">
        <For each={p.ports}>{(port) => <PortItem port={port} />}</For>
      </ul>
    </Show>
  );
}

/** Things worth knowing about a machine, one short line each. */
export function MachineNotes(p: { env: string; m: Machine; detailed?: boolean }) {
  return (
    <div class="note-list">
      <Show when={p.m.error}>
        <span class="note-bad">
          <IconError size={14} /> {p.m.error}
        </span>
      </Show>
      <Show when={p.m.orphaned}>
        <span class="note-warn">
          <IconWarn size={14} /> Not in the spec any more.{" "}
          {p.detailed ? "Destroy it, or add it back to the Vagrantfile and run the CLI." : ""}
        </span>
      </Show>
      <Show when={p.m.spec_pending}>
        <span class="note-info">Spec changed. Reload to apply it.</span>
      </Show>
      <LicenseLine m={p.m} button={!p.detailed} />
      <AgentUpdateLine env={p.env} m={p.m} />
      <For each={p.m.notes ?? []}>
        {(n) => (
          <span class="note-warn">
            <IconWarn size={14} /> {n}
          </span>
        )}
      </For>
    </div>
  );
}

/**
 * The operation working on a machine. The pill is the trigger of a small menu with the ways to follow or stop it, so a
 * running operation costs one pill's room and nothing else (the same Kobalte menu as the action bar's More).
 */
/** "Up running" for the operation with this id ("Busy" until it is known); undefined when there is none. */
export function useBusyText(id: () => string | undefined) {
  const ops = useRunningOps();
  return () => {
    const i = id();
    if (!i) return undefined;
    const op = ops.data?.find((o) => o.id === i);
    return op ? `${label(op.action)} running` : "Busy";
  };
}

export function BusyLine(p: { id: string }) {
  const navigate = useNavigate();
  const busy = useBusyText(() => p.id);
  const text = () => busy() ?? "Busy";
  let line: HTMLSpanElement | undefined;
  return (
    <span class="row busy-line" ref={(el) => (line = el)}>
      <DropdownMenu placement="bottom-start" modal={false}>
        <DropdownMenu.Trigger class="badge info busy-pill" title={text()} aria-label={`${text()}: actions`}>
          <IconSpinner size={12} />
          <span class="truncate-1">{text()}</span>
          <IconChevron size={12} />
        </DropdownMenu.Trigger>
        <DropdownMenu.Portal mount={line}>
          <DropdownMenu.Content class="menu">
            <DropdownMenu.Item class="menu-item" onSelect={() => navigate(`/activity/${p.id}`)}>
              <span>View log</span>
            </DropdownMenu.Item>
            <DropdownMenu.Separator class="menu-sep" />
            <DropdownMenu.Item class="menu-item danger" onSelect={() => void cancelWithToast(p.id)}>
              <span>Cancel</span>
            </DropdownMenu.Item>
          </DropdownMenu.Content>
        </DropdownMenu.Portal>
      </DropdownMenu>
    </span>
  );
}
