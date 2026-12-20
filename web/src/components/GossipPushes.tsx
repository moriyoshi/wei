import { createMemo, createSignal, For, Show } from "solid-js";
import { describeError, fieldError } from "../api/client";
import {
  decideGossipPush,
  isGossipOff,
  isNotWaiting,
  requestGossipPush,
  useGossipPushes,
  useRefreshGossip,
} from "../api/gossip";
import type { GossipPush, GossipRemote } from "../api/types";
import { useSecond } from "../lib/clock";
import { middleTruncate, plain } from "../lib/egress";
import { bytes } from "../lib/format";
import {
  flagWords,
  PUSH_STATE,
  pushOutcome,
  shortCommit,
  signingWords,
  sizeWords,
  waitingPushes,
  waitsSpan,
} from "../lib/gossip";
import { lingerRequestWithNote, markRequestAnswered, sayRequest, setRequestsOpen } from "../lib/requests";
import { plural } from "../lib/words";
import { IconSpinner } from "./icons";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { Badge, EmptyLine, Loading, Notice, Time } from "./ui";

/** The key of a card in the tray's answered set. */
export const pushKey = (env: string, id: string) => `gossip:${env}/${id}`;

const SIGN_CHOICES = [
  ["resign", "Each commit again, signed"],
  ["squash", "One commit, signed"],
] as const;

/**
 * A push that waits for a person, in the tray of requests: where it goes, what goes (the commits, how many files and bytes), what the preview
 * found that looks like a secret (the file and the kind, never the text), how the commits are signed, and the two answers. What a machine
 * wrote (a ref, an author, a subject) is text here, and is the machine's word.
 */
export function GossipPushCard(p: { env: string; push: GossipPush; note?: string }) {
  const now = useSecond();
  const refresh = useRefreshGossip();
  const [busy, setBusy] = createSignal<"approve" | "decline">();
  const [error, setError] = createSignal<unknown>();
  const [sign, setSign] = createSignal<string>("");
  const x = () => p.push;
  const left = () => waitsSpan(x(), now());
  const shown = () => x().preview.list.slice(0, 5);
  const more = () => Math.max(0, x().preview.commits - shown().length);
  const key = () => pushKey(p.env, x().id);
  const chosen = () => (x().override && sign() && sign() !== x().sign ? sign() : undefined);

  async function answer(decision: "approve" | "decline") {
    if (busy() || p.note) return;
    setBusy(decision);
    setError(undefined);
    try {
      await decideGossipPush(p.env, x().id, {
        decision,
        ...(decision === "approve" && chosen() ? { sign: chosen() as "resign" | "squash" } : {}),
      });
      markRequestAnswered(key());
      sayRequest(
        decision === "approve"
          ? `Approved: ${plain(x().machine)} pushes ${plain(x().ref)} to ${plain(x().remote)}`
          : `Declined: ${plain(x().machine)} does not push ${plain(x().ref)} to ${plain(x().remote)}`,
      );
      void refresh(p.env);
    } catch (e) {
      if (isNotWaiting(e)) {
        const item = { id: x().id, gossip: { env: p.env, push: x() } };
        lingerRequestWithNote(item, "Someone answered this push first, or it ended.");
        markRequestAnswered(key());
        void refresh(p.env);
      } else setError(e);
    } finally {
      setBusy(undefined);
    }
  }

  return (
    <article
      class="egress-card"
      aria-label={`${plain(x().machine)} would push ${plain(x().ref)} to ${plain(x().remote)}`}
      data-testid="gossip-push-card"
      data-push={x().id}
    >
      <p class="egress-ask">
        <strong>{plain(x().machine)}</strong> <span class="muted">({plain(p.env)})</span> would push{" "}
        <span class="egress-dest mono" title={plain(x().ref)}>
          {middleTruncate(plain(x().ref), 48)}
        </span>{" "}
        to <strong>{plain(x().remote)}</strong> as{" "}
        <span class="egress-dest mono" title={plain(x().to)}>
          {middleTruncate(plain(x().to), 48)}
        </span>
      </p>
      <p class="hint row" data-testid="gossip-push-size">
        <span>{sizeWords(x().preview, bytes)}</span>
        <Show when={x().force}>
          <Badge tone="bad" title="The remote's branch would be rewritten (with a lease on the tip the preview saw)">
            Force push
          </Badge>
        </Show>
        <Show when={x().decision.protected}>
          <Badge tone="warn" title="The remote's default branch, a release branch or a tag: it always asks">
            Protected branch
          </Badge>
        </Show>
        <Show when={x().preview.kind !== "commits"}>
          <Badge>{x().preview.kind}</Badge>
        </Show>
        <span class="egress-wait" data-over={left().over}>
          {left().text}
        </span>
      </p>
      <Show when={x().decision.reason}>
        <p class="hint" data-testid="gossip-push-why">
          {plain(x().decision.reason)}
        </p>
      </Show>
      <Show when={x().preview.flags.length > 0}>
        <Notice tone="warn" role="status" label="Possible secrets" testid="gossip-push-flags">
          <strong>This may hold a secret.</strong> The check found:
          <ul class="plain-list tight">
            <For each={x().preview.flags}>
              {(f) => (
                <li data-kind={f.kind}>
                  <span class="mono">{flagWords(f)}</span>
                </li>
              )}
            </For>
          </ul>
          <Show when={x().preview.flags_truncated}>
            <span>There are more than it lists.</span>
          </Show>{" "}
          Its text is not shown here. Decline unless you have looked.
        </Notice>
      </Show>
      <details class="disclosure" data-testid="gossip-push-commits">
        <summary>
          {x().preview.commits} {plural(x().preview.commits, "commit")}
        </summary>
        <ul class="plain-list tight">
          <For each={shown()}>
            {(c) => (
              <li>
                <span class="mono">{shortCommit(c.commit)}</span> {middleTruncate(plain(c.subject), 70)}{" "}
                <span class="muted">{middleTruncate(plain(c.author), 30)}</span>
              </li>
            )}
          </For>
        </ul>
        <Show when={more() > 0 || x().preview.list_truncated}>
          <p class="hint">And {more()} more.</p>
        </Show>
      </details>
      <p class="hint" data-testid="gossip-push-signing">
        {signingWords({ ...x(), sign: (chosen() ?? x().sign) as GossipPush["sign"] })}
      </p>
      <Show when={x().override && x().sign !== "none"}>
        <div class="field">
          <label for={`gp-sign-${x().id}`}>Sign it</label>
          <select
            id={`gp-sign-${x().id}`}
            class="select"
            value={sign() || x().sign}
            onChange={(e) => setSign(e.currentTarget.value)}
          >
            <For each={SIGN_CHOICES}>
              {([v, label]) => (
                <option value={v}>
                  {label}
                  {v === x().sign ? " (the rule's)" : ""}
                </option>
              )}
            </For>
          </select>
        </div>
      </Show>
      <Show
        when={!p.note}
        fallback={
          <p class="hint" role="note" data-testid="requests-note">
            {p.note}
          </p>
        }
      >
        <div class="row">
          <button
            type="button"
            class="btn small primary"
            disabled={!!busy() || left().over}
            onClick={() => void answer("approve")}
            title="Send it now, as shown"
          >
            Approve
            <span class="sr-only"> the push of {plain(x().ref)}</span>
          </button>
          <button
            type="button"
            class="btn small danger"
            disabled={!!busy()}
            onClick={() => void answer("decline")}
            title="Send nothing"
          >
            Decline
            <span class="sr-only"> the push of {plain(x().ref)}</span>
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

/** The history of the environment's pushes: the newest first, with what became of each. A card that waits says where it is answered. */
export function GossipPushList(p: { env: string }) {
  const q = useGossipPushes(() => p.env);
  const [all, setAll] = createSignal(false);
  const list = createMemo(() => q.data?.pushes ?? []);
  const rows = () => (all() ? list() : list().slice(0, 15));
  const waiting = () => waitingPushes(list()).length;
  return (
    <>
      <h3 class="section-title" id="gossip-pushes-title">
        Pushes
      </h3>
      <div class="card" data-testid="gossip-pushes" aria-labelledby="gossip-pushes-title">
        <Show when={q.isError && !isGossipOff(q.error)}>
          <div class="card-body">
            <ErrorNotice error={q.error} />
          </div>
        </Show>
        <Show when={!q.isPending} fallback={<Loading what="the pushes" />}>
          <Show when={waiting() > 0}>
            <div class="card-body">
              <Notice tone="warn" role="status" label="Pushes that wait">
                {waiting()} {plural(waiting(), "push waits", "pushes wait")} for you.{" "}
                <button type="button" class="btn small" onClick={() => setRequestsOpen(true)}>
                  Open the requests
                </button>
              </Notice>
            </div>
          </Show>
          <Show
            when={list().length > 0}
            fallback={
              <Show when={!q.isError}>
                <EmptyLine card>
                  Nothing was pushed yet. A push asks you first, unless a rule of the remote lets it go.
                </EmptyLine>
              </Show>
            }
          >
            <div class="table-wrap">
              <table class="t">
                <caption class="sr-only">Pushes of {p.env}</caption>
                <thead>
                  <tr>
                    <th scope="col">State</th>
                    <th scope="col">Push</th>
                    <th scope="col" class="hide-sm">
                      Size
                    </th>
                    <th scope="col">What came of it</th>
                    <th scope="col" class="hide-sm">
                      When
                    </th>
                  </tr>
                </thead>
                <tbody>
                  <For each={rows()}>{(x) => <PushRow push={x} />}</For>
                </tbody>
              </table>
            </div>
            <Show when={list().length > 15}>
              <div class="card-foot ruled">
                <button type="button" class="btn small ghost" onClick={() => setAll(!all())}>
                  {all() ? "Show fewer" : `Show all ${list().length}`}
                </button>
              </div>
            </Show>
          </Show>
        </Show>
      </div>
    </>
  );
}

function PushRow(p: { push: GossipPush }) {
  const x = () => p.push;
  const st = () => PUSH_STATE[x().state] ?? { text: x().state, tone: "" as const };
  return (
    <tr data-testid="gossip-push-row" data-state={x().state} data-push={x().id}>
      <td>
        <Badge tone={st().tone}>{st().text}</Badge>
      </td>
      <td>
        <span class="mono">
          {middleTruncate(plain(x().machine), 24)}/{middleTruncate(plain(x().ref).replace(/^refs\/heads\//, ""), 36)}
        </span>
        <span class="muted"> to </span>
        <span class="mono">
          {plain(x().remote)}:{middleTruncate(plain(x().to), 36)}
        </span>
        <Show when={x().force}>
          {" "}
          <Badge tone="bad">Force</Badge>
        </Show>
      </td>
      <td class="hide-sm">
        {x().preview.commits} {plural(x().preview.commits, "commit")}, {x().preview.files}{" "}
        {plural(x().preview.files, "file")}
      </td>
      <td>{pushOutcome(x())}</td>
      <td class="hide-sm">
        <Time iso={x().ended_at ?? x().created_at} />
      </td>
    </tr>
  );
}

/**
 * The dialog that asks for a push of one branch of a machine. The answer is the record: it goes now (the rule lets it), it waits for a person in
 * the tray, or the policy refused it (said here, with the reason). The remote's rules are the daemon's: nothing here decides.
 */
export function PushDialog(p: {
  env: string;
  machine: string;
  /** The ref as the machine names it (`refs/heads/feature/x`). */
  gitRef: string;
  remotes: GossipRemote[];
  onClose: () => void;
}) {
  const refresh = useRefreshGossip();
  const branch = () => p.gitRef.replace(/^refs\/heads\//, "");
  const [remote, setRemote] = createSignal(p.remotes[0]?.name ?? "");
  const [to, setTo] = createSignal(`wei/${p.machine}/${branch()}`);
  const [force, setForce] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  const [said, setSaid] = createSignal<GossipPush>();

  async function submit(e: Event) {
    e.preventDefault();
    setBusy(true);
    setError(undefined);
    try {
      const r = await requestGossipPush(p.env, {
        remote: remote(),
        machine: p.machine,
        ref: p.gitRef,
        to: to().trim(),
        ...(force() ? { force: true } : {}),
      });
      void refresh(p.env);
      if (r.state === "waiting") {
        setRequestsOpen(true);
        p.onClose();
      } else setSaid(r);
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal
      open
      onClose={p.onClose}
      title={`Push ${middleTruncate(plain(branch()), 40)}`}
      description={
        <p class="hint">
          Sends the branch of <span class="mono">{plain(p.machine)}</span> to a remote. The remote's rules decide
          whether it goes now, asks you, or is refused; nothing leaves before they have.
        </p>
      }
    >
      <Show
        when={!said()}
        fallback={
          <>
            <Notice
              tone={said()!.state === "denied" ? "bad" : "info"}
              role="status"
              label="The push"
              testid="gossip-push-said"
            >
              {PUSH_STATE[said()!.state]?.text ?? said()!.state}: {pushOutcome(said()!)}
            </Notice>
            <div class="dialog-foot">
              <button type="button" class="btn primary" onClick={p.onClose}>
                Close
              </button>
            </div>
          </>
        }
      >
        <form class="stack" onSubmit={submit} aria-label="Push a branch" data-testid="gossip-push-form">
          <div class="field">
            <label for="gp-remote">Remote</label>
            <select id="gp-remote" class="select" value={remote()} onChange={(e) => setRemote(e.currentTarget.value)}>
              <For each={p.remotes}>{(r) => <option value={r.name}>{plain(r.name)}</option>}</For>
            </select>
          </div>
          <div class="field">
            <label for="gp-to">Branch on the remote</label>
            <input
              id="gp-to"
              class="input mono"
              required
              autocomplete="off"
              spellcheck={false}
              value={to()}
              aria-invalid={fieldError(error(), "/to") ? "true" : undefined}
              aria-describedby="gp-to-hint"
              onInput={(e) => setTo(e.currentTarget.value)}
            />
            <Show
              when={fieldError(error(), "/to")}
              fallback={
                <span id="gp-to-hint" class="hint">
                  A branch name such as <span class="mono">wei/x</span>, or <span class="mono">refs/tags/v1</span> for a
                  tag.
                </span>
              }
            >
              <span id="gp-to-hint" class="field-error">
                {fieldError(error(), "/to")}
              </span>
            </Show>
          </div>
          <label class="check">
            <input type="checkbox" checked={force()} onChange={(e) => setForce(e.currentTarget.checked)} />
            <span>Rewrite what the remote's branch has (a force push)</span>
          </label>
          <Show when={force()}>
            <span class="hint">A rule never lets a force push go: you are asked at the card.</span>
          </Show>
          <Show when={error()}>
            <ErrorNotice error={error()} inline />
          </Show>
          <DialogFoot
            onCancel={p.onClose}
            submit="Ask to push"
            busyWord="Asking..."
            busy={busy()}
            disabled={!remote()}
          />
        </form>
      </Show>
    </Modal>
  );
}
