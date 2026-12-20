import { createMemo, createSignal, For, Show } from "solid-js";
import {
  isGossipOff,
  useGossipDiff,
  useGossipLog,
  useGossipRemotes,
  useGossipStatus,
  useRefreshGossip,
} from "../api/gossip";
import type { GossipMachine, GossipRef, GossipStatus } from "../api/types";
import { middleTruncate, plain } from "../lib/egress";
import { bytes } from "../lib/format";
import { multiline, shortCommit } from "../lib/gossip";
import { plural } from "../lib/words";
import { CopyButton } from "./CopyButton";
import { GossipRemoteList } from "./GossipRemotes";
import { GossipPushList, PushDialog } from "./GossipPushes";
import { Modal } from "./Modal";
import { ReasonButton } from "./Reason";
import { Badge, EmptyLine, Loading, Notice, Time } from "./ui";
import { ErrorNotice } from "./Modal";

const MAX_ROWS = 50;

const LEAF_TEXT: Record<GossipStatus["leaf"]["state"], { text: string; tone: "ok" | "warn" | "bad" }> = {
  ok: { text: "Certificate valid", tone: "ok" },
  pending: { text: "Waiting for a certificate", tone: "warn" },
  expiring: { text: "Certificate overdue for renewal", tone: "warn" },
  expired: { text: "Certificate expired", tone: "bad" },
};

const MOUNT_TEXT = { off: "Not in use yet", ok: "Up to date", failing: "Not updating" } as const;

interface BranchRow {
  machine: string;
  ref: GossipRef;
}

/** The refs of every machine as rows, a machine's branches together, the newest first. What a machine wrote is text. */
function rowsOf(machines: GossipMachine[]): BranchRow[] {
  return machines
    .flatMap((m) =>
      [...m.refs].sort((a, b) => b.time.localeCompare(a.time)).map((ref) => ({ machine: m.machine, ref })),
    )
    .sort((a, b) => a.machine.localeCompare(b.machine));
}

const branchName = (ref: string) => ref.replace(/^refs\/heads\//, "");

/**
 * The Gossip tab of an environment (docs/gossip.md): what the repository holds (every machine's branches, as the plugin reports them), the
 * remotes with their push rules, and the pushes. Only the person at this page adds a remote, sets a credential or answers a push; an AI agent has
 * tools that read and nothing that sends.
 */
export function EnvGossip(p: { env: string }) {
  const status = useGossipStatus(() => p.env);
  const remotes = useGossipRemotes(() => p.env);
  const refresh = useRefreshGossip();
  const [log, setLog] = createSignal<BranchRow>();
  const [pushing, setPushing] = createSignal<BranchRow>();
  const [all, setAll] = createSignal(false);
  const machines = () => status.data?.machines ?? [];
  const rows = createMemo(() => rowsOf(machines()));
  const shown = () => (all() ? rows() : rows().slice(0, MAX_ROWS));
  const names = () => (status.data?.machines ?? []).map((m) => m.machine);
  const leaf = () => (status.data ? LEAF_TEXT[status.data.leaf.state] : undefined);

  return (
    <section aria-labelledby="env-gossip" id="gossip" data-testid="env-gossip">
      <div class="section-head">
        <h2 id="env-gossip" class="group-title">
          Gossip
        </h2>
        <button
          type="button"
          class="btn small"
          disabled={status.isFetching}
          onClick={() => void refresh(p.env)}
          data-testid="gossip-refresh"
        >
          {status.isFetching ? "Refreshing..." : "Refresh"}
        </button>
      </div>
      <p class="hint measure">
        Gossip lets the machines of this environment share their Git branches with one another, and with the hosts you
        add. A push leaves only when a rule of the remote or you say so.
      </p>
      <Show when={isGossipOff(status.error)}>
        <Notice tone="info" role="status" label="Gossip">
          Gossip is not turned on in this environment. Turn it on in the Plugins tab.
        </Notice>
      </Show>
      <Show when={status.isError && !isGossipOff(status.error)}>
        <ErrorNotice error={status.error} label="Gossip" />
      </Show>

      <h3 class="section-title" id="gossip-repo-title">
        Branches of the machines
      </h3>
      <div class="card" data-testid="gossip-status" aria-labelledby="gossip-repo-title">
        <Show when={!status.isPending} fallback={<Loading what="the repository" />}>
          <Show when={status.data}>
            {(s) => (
              <div class="card-body row" data-testid="gossip-summary">
                <span class="mono" title="The name the machines reach the repository by">
                  {plain(s().name)}
                </span>
                <Show when={leaf()}>
                  {(l) => (
                    <Badge
                      tone={l().tone}
                      title={s().leaf.error ? plain(s().leaf.error) : undefined}
                      data-testid="gossip-leaf"
                    >
                      {l().text}
                    </Badge>
                  )}
                </Show>
                <span>
                  {s().refs} {plural(s().refs, "ref")}, {bytes(s().bytes)}
                </span>
                <Show when={s().mount}>
                  {(m) => (
                    <Badge
                      tone={m().export.state === "failing" ? "bad" : m().export.state === "ok" ? "ok" : ""}
                      title={m().export.error ? plain(m().export.error) : undefined}
                      data-testid="gossip-mount"
                    >
                      Shared mount: {MOUNT_TEXT[m().export.state]}
                    </Badge>
                  )}
                </Show>
              </div>
            )}
          </Show>
          <Show when={status.data?.all_url && status.data.me_url}>
            <div class="card-body" data-testid="gossip-urls">
              <p class="hint">
                The machines of this environment reach the repository with these Git URLs. You have no Git URL: you read
                it here, with <span class="mono">wei gossip</span> or through the MCP tools.
              </p>
              <ul class="plain-list">
                <For
                  each={[
                    { id: "fetch", what: "Fetch from", url: status.data!.all_url! },
                    { id: "push", what: "Push to", url: status.data!.me_url! },
                  ]}
                >
                  {(u) => (
                    <li class="row">
                      <span>{u.what}</span>
                      <span class="mono" data-testid={`gossip-url-${u.id}`}>
                        {plain(u.url)}
                      </span>
                      <CopyButton icon small label={`Copy the ${u.id} URL`} text={() => u.url} />
                    </li>
                  )}
                </For>
              </ul>
            </div>
          </Show>
          <Show when={status.data?.leaf.error}>
            <div class="card-body">
              <Notice tone="warn" role="status" label="Certificate">
                The certificate could not be issued: {plain(status.data!.leaf.error)}
              </Notice>
            </div>
          </Show>
          <Show
            when={rows().length > 0}
            fallback={
              <Show when={!status.isError}>
                <EmptyLine card>
                  No machine has sent a branch yet. A machine's agent sends its branches when it ends a turn, or when
                  you ask it to sync.
                </EmptyLine>
              </Show>
            }
          >
            <div class="table-wrap">
              <table class="t act-end" data-testid="gossip-branches">
                <caption class="sr-only">Branches of the machines of {p.env}</caption>
                <thead>
                  <tr>
                    <th scope="col">Machine</th>
                    <th scope="col">Branch</th>
                    <th scope="col">Latest commit</th>
                    <th scope="col" class="hide-sm">
                      When
                    </th>
                    <th scope="col">
                      <span class="sr-only">Actions</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  <For each={shown()}>
                    {(r) => (
                      <tr data-testid="gossip-branch" data-machine={r.machine} data-ref={r.ref.ref}>
                        <td>{plain(r.machine)}</td>
                        <td class="mono" title={plain(r.ref.ref)}>
                          {middleTruncate(plain(branchName(r.ref.ref)), 40)}
                        </td>
                        <td>
                          <span class="mono">{shortCommit(r.ref.commit)}</span>{" "}
                          {middleTruncate(plain(r.ref.subject), 60)}
                          <Show when={r.ref.author}>
                            <span class="muted"> by {middleTruncate(plain(r.ref.author), 30)}</span>
                          </Show>
                        </td>
                        <td class="hide-sm">
                          <Time iso={r.ref.time} />
                        </td>
                        <td>
                          <span class="row-inline">
                            <button type="button" class="btn small" onClick={() => setLog(r)}>
                              History
                              <span class="sr-only">
                                {" "}
                                of {plain(r.machine)} {plain(branchName(r.ref.ref))}
                              </span>
                            </button>
                            <ReasonButton
                              class="btn small"
                              enabled={(remotes.data?.remotes.length ?? 0) > 0 && !r.ref.ref.startsWith("refs/notes")}
                              reason={
                                (remotes.data?.remotes.length ?? 0) === 0
                                  ? "Add a remote first: there is nowhere to push to."
                                  : "Notes are shared by Gossip itself."
                              }
                              onClick={() => setPushing(r)}
                            >
                              Push...
                              <span class="sr-only">
                                {" "}
                                {plain(r.machine)} {plain(branchName(r.ref.ref))}
                              </span>
                            </ReasonButton>
                          </span>
                        </td>
                      </tr>
                    )}
                  </For>
                </tbody>
              </table>
            </div>
            <Show when={rows().length > MAX_ROWS || status.data?.truncated}>
              <div class="card-foot ruled">
                <Show when={rows().length > MAX_ROWS}>
                  <button type="button" class="btn small ghost" onClick={() => setAll(!all())}>
                    {all() ? "Show fewer" : `Show all ${rows().length}`}
                  </button>
                </Show>
                <Show when={status.data?.truncated}>
                  <span class="hint">The repository has more refs than the list holds.</span>
                </Show>
              </div>
            </Show>
          </Show>
        </Show>
      </div>

      <GossipRemoteList env={p.env} machines={names()} />
      <GossipPushList env={p.env} />

      <Show when={log()}>{(r) => <LogDialog env={p.env} row={r()} onClose={() => setLog(undefined)} />}</Show>
      <Show when={pushing()}>
        {(r) => (
          <PushDialog
            env={p.env}
            machine={r().machine}
            gitRef={r().ref.ref}
            remotes={remotes.data?.remotes ?? []}
            onClose={() => setPushing(undefined)}
          />
        )}
      </Show>
    </section>
  );
}

/** The commits of one branch and what its tip changes, from the plugin (the machine's words, cleaned: text here). */
function LogDialog(p: { env: string; row: BranchRow; onClose: () => void }) {
  const log = useGossipLog(
    () => p.env,
    () => p.row.machine,
    () => p.row.ref.ref,
  );
  const [diffOpen, setDiffOpen] = createSignal(false);
  const diff = useGossipDiff(
    () => p.env,
    () => (diffOpen() ? p.row.machine : undefined),
    () => p.row.ref.ref,
  );
  return (
    <Modal
      open
      onClose={p.onClose}
      title={`${plain(p.row.machine)}: ${middleTruncate(plain(branchName(p.row.ref.ref)), 40)}`}
      description={<p class="hint">What the machine has committed on this branch, as Gossip holds it.</p>}
    >
      <div class="stack" data-testid="gossip-log">
        <Show when={!log.isPending} fallback={<Loading what="the commits" />}>
          <Show when={log.isError}>
            <ErrorNotice error={log.error} />
          </Show>
          <ul class="plain-list tight">
            <For each={log.data?.commits ?? []}>
              {(c) => (
                <li data-testid="gossip-log-commit">
                  <span class="mono">{shortCommit(c.commit)}</span> {middleTruncate(plain(c.subject), 80)}{" "}
                  <span class="muted">
                    {plain(c.author)} <Time iso={c.time} />
                  </span>
                </li>
              )}
            </For>
          </ul>
          <Show when={log.data?.truncated}>
            <p class="hint">There are older commits than the list holds.</p>
          </Show>
        </Show>
        <details class="disclosure" onToggle={(e) => setDiffOpen(e.currentTarget.open)}>
          <summary>What the latest commit changes</summary>
          <Show when={diffOpen()}>
            <Show when={!diff.isPending} fallback={<Loading what="the change" />}>
              <Show when={diff.isError}>
                <ErrorNotice error={diff.error} />
              </Show>
              <Show when={diff.data}>
                {(d) => (
                  <>
                    <pre class="cmd" tabindex="0" data-testid="gossip-diff">
                      {multiline(d().diff)}
                    </pre>
                    <Show when={d().truncated}>
                      <p class="hint">The change is longer than what is shown.</p>
                    </Show>
                  </>
                )}
              </Show>
            </Show>
          </Show>
        </details>
        <div class="dialog-foot">
          <button type="button" class="btn" onClick={p.onClose}>
            Close
          </button>
        </div>
      </div>
    </Modal>
  );
}
