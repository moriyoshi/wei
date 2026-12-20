import { createMemo, createSignal, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useMachineSSHAgent, useSSHAgent } from "../api/sshagent";
import { agentReach, dismissReach, reachDismissed, terminalReachWords } from "../lib/sshagent";
import { Notice } from "./ui";

/**
 * One line above a machine's terminal, for a machine that forwards the person's SSH agent whose web terminals get none (the daemon has no
 * agent of its own to give them, or the one it has does not answer): why the shell has no `SSH_AUTH_SOCK` that works, and where to put it
 * right. The daemon says it (the machine's `last_session`); a person can dismiss it for the machine, in this tab. It is its own component,
 * above the terminal, so that its queries never touch the terminal's keyboard focus.
 */
export function TerminalAgentNote(p: { env: string; machine: string }) {
  const ov = useSSHAgent();
  const m = useMachineSSHAgent(
    () => p.env,
    () => p.machine,
  );
  const words = createMemo(() =>
    ov.data?.enabled === false ? "" : terminalReachWords(agentReach(m.data, ov.data?.global.message)),
  );
  const [dismissed, setDismissed] = createSignal(0);
  const shown = () => {
    dismissed();
    const w = words();
    return w && !reachDismissed(p.env, p.machine, w) ? w : "";
  };
  return (
    <Show when={shown()}>
      <div class="above">
        <Notice tone="info" role="status" label="SSH agent">
          <span data-testid="term-ssh-agent">{shown()}</span>{" "}
          <A
            href={`/environments/${encodeURIComponent(p.env)}/machines/${encodeURIComponent(p.machine)}/settings#ssh-agent`}
          >
            See the SSH agent settings
          </A>{" "}
          <button
            type="button"
            class="btn small"
            onClick={() => {
              dismissReach(p.env, p.machine, words());
              setDismissed((n) => n + 1);
            }}
          >
            Dismiss
          </button>
        </Notice>
      </div>
    </Show>
  );
}
