import { For, Show } from "solid-js";
import type { EgressCoverage } from "../api/types";
import { coverageWords, uncovered, uncoveredWords } from "../lib/certs";
import { middleTruncate, plain } from "../lib/egress";
import { Badge } from "./ui";

/**
 * Which programs trust the environment's root, as the machine's own agent reports it: one line for each kind of program (the system's store, Node.js, Java,
 * Firefox, programs that pin a key). It is the agent's account of the machine, which the host does not check and nothing acts on, so the words are said to be
 * the agent's and every line is plain text, cut. Shown in the Network tab (`testid` "net") and in the machine's Certificates card ("machine-trust").
 */
export function TrustCoverage(p: { coverage: readonly EgressCoverage[] | undefined; testid: string }) {
  return (
    <Show when={(p.coverage ?? []).length > 0}>
      <div class="hint" data-testid={`${p.testid}-coverage`}>
        <p>
          Which programs trust the CA, as the machine's agent reports it. The host does not check it and nothing acts on
          it. <Show when={uncovered(p.coverage) > 0}>{uncoveredWords(uncovered(p.coverage))}</Show>
        </p>
        <ul class="plain-list">
          <For each={p.coverage ?? []}>
            {(c) => (
              <li data-testid={`${p.testid}-coverage-line`} data-state={c.state}>
                <Badge tone={coverageWords(c.state).tone}>{coverageWords(c.state).text}</Badge>{" "}
                <span class="mono">{middleTruncate(plain(c.target), 60)}</span>
                <Show when={c.detail}>
                  <span class="muted">: {middleTruncate(plain(c.detail), 120)}</span>
                </Show>
              </li>
            )}
          </For>
        </ul>
      </div>
    </Show>
  );
}
