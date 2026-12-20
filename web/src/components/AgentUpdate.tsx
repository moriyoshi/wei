import { Show, createSignal } from "solid-js";
import { api, ApiError, describeError } from "../api/client";
import type { Machine } from "../api/types";
import { toast } from "../lib/toasts";
import { IconCheck, IconSpinner, IconWarn } from "./icons";

type Update = NonNullable<NonNullable<Machine["agent"]>["update"]>;

const enc = encodeURIComponent;

/** "23:40" in the person's own time zone. */
export function clock(iso: string): string {
  const d = new Date(iso);
  const p = (n: number) => String(n).padStart(2, "0");
  return `${p(d.getHours())}:${p(d.getMinutes())}`;
}

/**
 * What the pane says about a machine's guest agent update, in one line, or "" when there is nothing to say (the agent is
 * current, or the daemon does not tell). The daemon makes the states; this only words them.
 */
export function agentUpdateText(u: Update | undefined): string {
  if (!u) return "";
  const next = u.next_try_at ? ` Next try at ${clock(u.next_try_at)}.` : "";
  switch (u.state) {
    case "current":
      return "";
    case "updating":
      return "Updating the agent…";
    case "disabled":
      return "Automatic agent updates are off for this machine";
    case "unreachable":
      return `Couldn't reach the agent to update it${u.detail ? `: ${u.detail}` : ""}.${next}`;
    case "failed":
      return `Couldn't update the agent${u.detail ? `: ${u.detail}` : ""}.${next}`;
    case "waiting":
      switch (u.reason) {
        case "jobs":
          return `Agent update waits for ${u.jobs ?? 0} ${u.jobs === 1 ? "job" : "jobs"} to finish`;
        case "operation":
          return "Agent update waits for the running operation to end";
        case "windows_terminal":
          return "Agent update waits for the open terminal to close";
        case "holdoff":
          return `Agent update is paused after failures.${next}`;
        default:
          return "Agent update is about to start";
      }
  }
}

/** Whether the line offers "Update now": not while it is being done, and not when there is nothing to do. */
export function canUpdateNow(u: Update | undefined): boolean {
  return !!u && u.state !== "current" && u.state !== "updating";
}

/**
 * The one line for a machine pane's warning row: the state of the guest agent update, with "Update now" where it helps.
 * Nothing when the agent is current. A Windows machine with a terminal open answers "Update now" with a question: the
 * update may end the terminal.
 */
export function AgentUpdateLine(p: { env: string; m: Machine }) {
  const u = () => p.m.agent?.update;
  const [busy, setBusy] = createSignal(false);
  const [ask, setAsk] = createSignal(false);
  async function update(force: boolean) {
    setBusy(true);
    try {
      await api("POST", `/environments/${enc(p.env)}/machines/${enc(p.m.name)}/:update-agent`, {
        body: force ? { force: true } : {},
      });
      setAsk(false);
    } catch (e) {
      if (e instanceof ApiError && e.code === "terminal_open") setAsk(true);
      else toast({ kind: "error", text: `Couldn't start the agent update. ${describeError(e)}` });
    } finally {
      setBusy(false);
    }
  }
  // A daemon that doesn't report the update state still says whether the agent is current.
  const text = () =>
    agentUpdateText(u()) ||
    (p.m.agent && !p.m.agent.current && !u()
      ? `Outdated agent (${p.m.agent.running_version ?? p.m.agent.version}).`
      : "");
  return (
    <Show when={text()}>
      <span class="note-warn agent-update" data-testid="agent-update" data-state={u()?.state}>
        <Show when={u()?.state === "updating"} fallback={<IconWarn size={14} />}>
          <IconSpinner size={14} />
        </Show>{" "}
        <span role="status">{text()}</span>
        <Show when={!ask() && canUpdateNow(u())}>
          {" "}
          <button type="button" class="btn small" disabled={busy()} onClick={() => void update(false)}>
            Update now
          </button>
        </Show>
        <Show when={ask()}>
          {" "}
          <span>A terminal is open and the update may end it.</span>{" "}
          <button type="button" class="btn small" disabled={busy()} onClick={() => void update(true)}>
            Update anyway
          </button>{" "}
          <button type="button" class="btn small ghost" onClick={() => setAsk(false)}>
            Cancel
          </button>
        </Show>
      </span>
    </Show>
  );
}

type AgentChipState = "ok" | "busy" | "warn" | "bad" | "off";

/** The short status of a machine's guest agent for its pane, and how it looks. Undefined when the daemon says nothing. */
export function agentChip(a: Machine["agent"]): { text: string; kind: AgentChipState } | undefined {
  if (!a) return undefined;
  const u = a.update;
  switch (u?.state) {
    case "updating":
      return { text: "Agent updating", kind: "busy" };
    case "waiting":
      return { text: "Agent update waiting", kind: "busy" };
    case "failed":
      return { text: "Agent update failed", kind: "warn" };
    case "unreachable":
      return { text: "Agent unreachable", kind: "bad" };
    case "disabled":
      return a.current
        ? { text: "Agent up to date", kind: "ok" }
        : { text: "Agent outdated, updates off", kind: "off" };
  }
  return a.current ? { text: "Agent up to date", kind: "ok" } : { text: "Agent outdated", kind: "warn" };
}

/**
 * The guest agent's status, in a few words, for every machine pane: up to date, being updated, outdated, unreachable.
 * The version it runs is in the title. What to do about it (and "Update now") is the line of the pane's warning row.
 */
export function AgentChip(p: { m: Machine }) {
  const c = () => agentChip(p.m.agent);
  const title = () => {
    const a = p.m.agent!;
    const running = a.running_version ?? (a.current ? a.version : undefined);
    return running
      ? `Guest agent ${running}${a.current ? "" : `; the daemon carries ${a.version}`}`
      : `The daemon carries guest agent ${a.version}`;
  };
  return (
    <Show when={c()}>
      {(chip) => (
        <span class="agent-chip" data-kind={chip().kind} title={title()} data-testid="agent-chip">
          <Show
            when={chip().kind === "busy"}
            fallback={
              <Show when={chip().kind === "ok"} fallback={<IconWarn size={12} />}>
                <IconCheck size={12} />
              </Show>
            }
          >
            <IconSpinner size={12} />
          </Show>
          {chip().text}
        </span>
      )}
    </Show>
  );
}
