import { createSignal, Show } from "solid-js";
import { Tooltip } from "@kobalte/core/tooltip";
import { describeError } from "../api/client";
import { decideVolumeRequest, isAlreadyDecided, useVolumesOverview } from "../api/volumes";
import type { VolumeAsk } from "../api/types";
import { useSecond } from "../lib/clock";
import { countdown, middleTruncate, plain } from "../lib/egress";
import { DECIDED_ELSEWHERE } from "../lib/sshagent";
import { lingerRequestWithNote, markRequestAnswered, sayRequest } from "../lib/requests";
import {
  ASK_HOLD_SECONDS,
  ASK_MEMBER_WORDS,
  ASK_ONCE_WORDS,
  askAccessChoosable,
  askDecidedText,
  askDecisionBody,
  askStandingNote,
  askWhat,
  type AskChoice,
} from "../lib/volumes";
import { IconSpinner } from "./icons";
import { insecureHere } from "./Tailnet";
import { Badge, Notice } from "./ui";

/**
 * A machine's program asked for a volume that the machine is not a member of (the daemon's `volumes.ask_nonmembers`): who wants what, for
 * how long it waits, and the answers the API has: allow once (until the machine stops), allow as a member, deny. What the machine sent
 * (the path, the program) is text here, said to be the machine's word. Only a person answers: nothing here is for a machine or an AI client.
 */
export function VolumeAskCard(p: {
  ask: VolumeAsk;
  /** Said instead of the answers: this card is only here to say what happened to it. */
  note?: string;
  holdSeconds?: number;
  mount?: HTMLElement;
}) {
  const now = useSecond();
  const live = useVolumesOverview();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [access, setAccess] = createSignal<"ro" | "rw">("ro");
  const left = () => countdown(p.ask.expires_at, now());
  const what = () => askWhat(p.ask);
  const insecure = () => insecureHere();
  const choosable = () => askAccessChoosable(p.ask);
  const id = () => `vol-ask-access-${p.ask.id}`;
  let here: HTMLSpanElement | undefined;
  const mountAt = () => p.mount ?? here;

  async function choose(c: AskChoice) {
    if (busy() || p.note) return;
    setBusy(true);
    setError(undefined);
    try {
      await decideVolumeRequest(p.ask.environment, p.ask.id, askDecisionBody(c));
      markRequestAnswered(p.ask.id);
      sayRequest(askDecidedText(p.ask, c));
    } catch (e) {
      if (isAlreadyDecided(e)) {
        // The refusal does not say what stands, but the stream's list does.
        const standing = live.data?.requests.find((x) => x.id === p.ask.id);
        const note = standing && standing.state !== "waiting" ? askStandingNote(standing) : DECIDED_ELSEWHERE;
        lingerRequestWithNote(p.ask, note);
        markRequestAnswered(p.ask.id);
        sayRequest(`${note}: ${plain(p.ask.machine)} ${what()}`);
      } else setError(e); // (when the program gave up, "once" has nobody to give the volume to: the daemon says so, and "member" still works)
    } finally {
      setBusy(false);
    }
  }

  return (
    <article
      class="egress-card"
      aria-label={`${plain(p.ask.machine)} wants to ${what()}`}
      data-testid="volume-ask-card"
      data-kind={p.ask.kind}
    >
      <p class="egress-ask">
        <strong>{plain(p.ask.machine)}</strong> <span class="muted">({plain(p.ask.environment)})</span> wants to{" "}
        <span class="egress-dest" title={what()}>
          {middleTruncate(what(), 90)}
        </span>
      </p>
      <p class="hint row">
        <Badge title={`A ${p.ask.kind} volume`}>{p.ask.kind}</Badge>
        <span>{p.ask.attempts > 1 ? `Asked ${p.ask.attempts} times` : "Asked once"}</span>
        <span class="egress-wait" data-over={left().over}>
          {left().text}
        </span>
      </p>
      <Show when={p.ask.program}>
        {(prog) => (
          <p class="hint">
            Program, as the machine reports it:{" "}
            <span class="mono">
              {middleTruncate(
                [
                  plain(prog().name) || "unknown",
                  prog().pid ? `pid ${prog().pid}` : "",
                  prog().user ? `user ${plain(prog().user)}` : "",
                ]
                  .filter(Boolean)
                  .join(", "),
                80,
              )}
            </span>
            . They are shown to you and are not checked: a program can say anything about itself.
          </p>
        )}
      </Show>
      <Show when={p.ask.kind === "secret" && !p.note}>
        <p class="hint">
          This volume holds secrets. A machine that has it can read every value in it, and a value is not shown to you
          again.
        </p>
      </Show>
      <Show when={insecure() && !p.note}>
        <p class="hint" role="note" data-testid="volume-ask-insecure">
          What a machine has mounted is not decided over plain http from another computer. Open this page at an https
          address, or use <span class="mono">wei volume request allow</span> on the host.
        </p>
      </Show>
      <Show
        when={!p.note}
        fallback={
          <p class="hint" role="note" data-testid="requests-note">
            {p.note}
          </p>
        }
      >
        <Show when={choosable()}>
          <div class="field">
            <label for={id()}>Access</label>
            <select
              id={id()}
              class="select"
              value={access()}
              disabled={busy() || insecure()}
              onChange={(e) => setAccess(e.currentTarget.value as "ro" | "rw")}
            >
              <option value="ro">Read-only</option>
              <option value="rw">Read-write</option>
            </select>
          </div>
        </Show>
        <div class="row">
          <span ref={here} class="row-inline">
            <Tooltip placement="top" openDelay={200} closeDelay={0} gutter={6}>
              <Tooltip.Trigger
                as="button"
                type="button"
                class="btn small primary"
                disabled={busy() || insecure()}
                onClick={() =>
                  void choose({
                    kind: "once",
                    access: choosable() ? access() : "ro",
                  })
                }
              >
                Allow once
              </Tooltip.Trigger>
              <Tooltip.Portal mount={mountAt()}>
                <Tooltip.Content class="tip">
                  {ASK_ONCE_WORDS} The program waits {p.holdSeconds ?? ASK_HOLD_SECONDS} seconds for an answer, then
                  fails.
                </Tooltip.Content>
              </Tooltip.Portal>
            </Tooltip>
          </span>
          <Tooltip placement="top" openDelay={200} closeDelay={0} gutter={6}>
            <Tooltip.Trigger
              as="button"
              type="button"
              class="btn small"
              disabled={busy() || insecure()}
              onClick={() =>
                void choose({
                  kind: "member",
                  access: choosable() ? access() : "ro",
                })
              }
            >
              Allow as a member
            </Tooltip.Trigger>
            <Tooltip.Portal mount={mountAt()}>
              <Tooltip.Content class="tip">{ASK_MEMBER_WORDS}</Tooltip.Content>
            </Tooltip.Portal>
          </Tooltip>
          <button
            type="button"
            class="btn small danger"
            disabled={busy() || insecure()}
            onClick={() => void choose({ kind: "deny" })}
            title="Refuse it, and the same request for half a minute"
          >
            Deny
          </button>
          <Show when={busy()}>
            <IconSpinner size={14} />
          </Show>
        </div>
      </Show>
      <Show when={error()}>
        {(e) => (
          <Notice tone="bad" role="alert" label="Error">
            {describeError(e())}
          </Notice>
        )}
      </Show>
    </article>
  );
}
