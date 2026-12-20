import { createEffect, createSignal, For, lazy, Show, Suspense } from "solid-js";
import { A, useNavigate, useParams } from "@solidjs/router";
import { useQueryClient } from "@tanstack/solid-query";
import { closeTerminalSession } from "../api/ai";
import { keys } from "../api/keys";
import { useMcpScreens, useMcpTokens, useTerminalSessions } from "../api/queries";
import type { McpToken, TerminalSession } from "../api/types";
import { ConnectSection, connectOpen, createConnectState } from "../components/ai/Connect";
import { McpScreens } from "../components/ai/McpScreens";
import { CopyButton } from "../components/CopyButton";
import { ConfirmDialog, ErrorNotice } from "../components/Modal";
import { Badge, Empty, Loading, PageTitle, Time } from "../components/ui";
import {
  clientName,
  controllerText,
  LIST_TOKENS_COMMAND,
  reachText,
  revokeCommand,
  stateText,
  tokenName,
} from "../lib/ai";
import { toast } from "../lib/toasts";

const WatchTerminal = lazy(() => import("../components/ai/WatchTerminal"));

const enc = encodeURIComponent;

export function AiClientsPage() {
  const params = useParams<{ id?: string }>();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const sessions = useTerminalSessions();
  const tokens = useMcpTokens();
  const screens = useMcpScreens();
  const connect = createConnectState();
  // The instructions start open when nothing is connected and no token exists, folded otherwise so that the lists stay at the
  // top. That is decided once, when the page first knows; a client that connects later does not fold or move it under a reader's hand.
  const [startOpen, setStartOpen] = createSignal<boolean>();
  createEffect(() => {
    if (startOpen() !== undefined) return;
    const settled = (q: { isSuccess: boolean; isError: boolean }) => q.isSuccess || q.isError;
    if (!settled(sessions) || !settled(screens) || !settled(tokens)) return;
    const busy =
      (sessions.data ?? []).some((s) => s.state === "running") || (screens.data ?? []).some((s) => s.state === "open");
    setStartOpen(!params.id && !busy && (tokens.data ?? []).length === 0);
  });
  /** Opens "Connect a client" on the HTTP way, where the command to make a token is built, and goes there. */
  const showTokenCommand = () => {
    connect.setWay("http");
    connect.setFolded(false);
    const h = document.getElementById("ai-connect");
    h?.scrollIntoView?.({ block: "start" });
    h?.focus();
  };
  const connectIsOpen = () => connectOpen(connect, startOpen);
  const [ending, setEnding] = createSignal<TerminalSession>();
  const watched = () => sessions.data?.find((s) => s.id === params.id);

  return (
    <>
      <div class="page-head">
        <PageTitle title="AI clients (MCP)" />
        <span class="hint sub">Connect an AI client, and watch what it does in your machines</span>
      </div>
      <div class="stack">
        {/* One sentence once something is connected; the first visit gets the explanation too. */}
        <p class="muted">
          <Show
            when={startOpen() === true}
            fallback="What AI clients hold in your machines through MCP: watch it, take the keyboard, or end it."
          >
            An AI client such as Claude Code can work in a machine's terminal, look at its screen, or read its logs and
            telemetry, through MCP (the Model Context Protocol). Connect one below.
          </Show>
        </p>

        <ConnectSection state={connect} open={connectIsOpen} />

        <section class="stack" aria-labelledby="ai-terminals">
          <h2 id="ai-terminals" class="group-title">
            Terminals
          </h2>
          <Show when={!sessions.isError} fallback={<ErrorNotice error={sessions.error} />}>
            <Show when={sessions.data} fallback={<Loading what="the terminals" />}>
              <Show
                when={sessions.data!.length > 0}
                fallback={
                  <Empty title="No AI client has a terminal open">
                    <p>
                      When one opens a terminal in a machine, it is listed here and the machine is marked. The list
                      updates by itself.
                    </p>
                    <Show when={!connectIsOpen()}>
                      <Show when={!connectIsOpen()}>
                        <p>
                          <button type="button" class="btn small multiline" onClick={() => connect.setFolded(false)}>
                            How to connect a client
                          </button>
                        </p>
                      </Show>
                    </Show>
                  </Empty>
                }
              >
                <div class="card table-wrap">
                  <table class="t act-end">
                    <caption class="sr-only">Terminals held by AI clients</caption>
                    <thead>
                      <tr>
                        <th scope="col">Client</th>
                        <th scope="col">Machine</th>
                        <th scope="col">State</th>
                        <th scope="col" class="hide-sm">
                          Keyboard
                        </th>
                        <th scope="col" class="hide-sm">
                          Last used
                        </th>
                        <th scope="col">
                          <span class="sr-only">Actions</span>
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      <For each={sessions.data}>
                        {(s) => (
                          <tr classList={{ "row-active": s.id === params.id }}>
                            <td>
                              <span class="item-name">{clientName(s)}</span>
                              <div class="hint mono wrap-any" title={s.id}>
                                {s.id}
                              </div>
                            </td>
                            <td>
                              <A
                                class="mono tap-link"
                                href={`/environments/${enc(s.environment)}/machines/${enc(s.machine)}`}
                              >
                                {s.machine}
                              </A>
                              <div class="hint">
                                in{" "}
                                <A class="mono tap-link" href={`/environments/${enc(s.environment)}`}>
                                  {s.environment}
                                </A>
                              </div>
                            </td>
                            <td>
                              <Badge tone={s.state === "running" ? "ok" : ""}>
                                {s.state === "running" ? "Running" : s.state === "exited" ? "Exited" : "Ended"}
                              </Badge>
                              <Show when={s.state !== "running"}>
                                <div class="hint">{stateText(s)}</div>
                              </Show>
                              <Show when={s.state === "running" && s.watchers > 0}>
                                <div class="hint">{s.watchers} watching</div>
                              </Show>
                            </td>
                            <td class="hide-sm">{controllerText(s) || <span class="muted">-</span>}</td>
                            <td class="hide-sm">
                              <Time iso={s.last_used_at} />
                            </td>
                            <td>
                              <span class="row-inline">
                                <Show
                                  when={s.id === params.id}
                                  fallback={
                                    <A
                                      class="btn small"
                                      href={`/ai/${s.id}`}
                                      aria-label={`Watch ${clientName(s)} in ${s.machine}`}
                                    >
                                      Watch
                                    </A>
                                  }
                                >
                                  <A
                                    class="btn small"
                                    href="/ai"
                                    aria-label={`Stop watching ${clientName(s)} in ${s.machine}`}
                                  >
                                    Stop watching
                                  </A>
                                </Show>
                                <Show when={s.state === "running"}>
                                  <button
                                    type="button"
                                    class="btn small danger"
                                    onClick={() => setEnding(s)}
                                    aria-label={`End ${clientName(s)}'s terminal in ${s.machine}`}
                                  >
                                    End
                                  </button>
                                </Show>
                              </span>
                            </td>
                          </tr>
                        )}
                      </For>
                    </tbody>
                  </table>
                </div>
              </Show>
            </Show>
          </Show>

          <Show when={params.id}>
            <section class="card" aria-labelledby="ai-watch">
              <h3 id="ai-watch" class="card-head section-title">
                Watching
              </h3>
              <div class="card-body">
                <Show
                  when={watched()}
                  fallback={
                    <Show when={sessions.data} fallback={<Loading what="the terminal" />}>
                      <p role="status">
                        That terminal isn't held any more. A terminal that ended is listed for five minutes.
                      </p>
                    </Show>
                  }
                >
                  {(s) => (
                    <Show when={s().id} keyed>
                      {(_id) => (
                        <div class="stack">
                          <p>
                            <strong>{clientName(s())}</strong> in <span class="mono">{s().machine}</span> (
                            {s().environment}), {s().cols} by {s().rows}.
                          </p>
                          <Suspense fallback={<Loading what="the terminal view" />}>
                            <WatchTerminal session={s()} onEnd={() => setEnding(s())} />
                          </Suspense>
                        </div>
                      )}
                    </Show>
                  )}
                </Show>
              </div>
            </section>
          </Show>
        </section>

        <McpScreens />

        <section class="stack" aria-labelledby="ai-tokens">
          <h2 id="ai-tokens" class="group-title">
            Access tokens
          </h2>
          <p class="muted">
            Tokens are made and revoked on the command line, on the machine that runs the daemon, never here: a stolen
            web login must not be able to make one.
          </p>
          <p>
            <button type="button" class="btn small multiline" onClick={showTokenCommand}>
              Build the command to make one
            </button>
          </p>
          <Show when={!tokens.isError} fallback={<ErrorNotice error={tokens.error} />}>
            <Show when={tokens.data} fallback={<Loading what="the tokens" />}>
              <Show
                when={tokens.data!.length > 0}
                fallback={
                  <p role="status">
                    No token exists yet, so the web address <span class="mono">/mcp</span> doesn't answer.
                  </p>
                }
              >
                <div class="card table-wrap">
                  <table class="t">
                    <caption class="sr-only">MCP tokens</caption>
                    <thead>
                      <tr>
                        <th scope="col">Name</th>
                        <th scope="col">Machines</th>
                        <th scope="col" class="hide-sm">
                          Tools
                        </th>
                        <th scope="col">Expires</th>
                        <th scope="col" class="hide-sm">
                          Last used
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      <For each={tokens.data}>{(t) => <TokenRow t={t} />}</For>
                    </tbody>
                  </table>
                </div>
              </Show>
            </Show>
          </Show>
          <div class="stack">
            <div class="row">
              <code class="cmd mono">{LIST_TOKENS_COMMAND}</code>
              <CopyButton small label="Copy" text={() => LIST_TOKENS_COMMAND} />
            </div>
          </div>
        </section>
      </div>

      <ConfirmDialog
        open={!!ending()}
        onClose={() => setEnding(undefined)}
        title="End this terminal?"
        confirmLabel="End terminal"
        busyWord="Ending..."
        danger
        onConfirm={async () => {
          const s = ending()!;
          await closeTerminalSession(s.id);
          void qc.invalidateQueries({ queryKey: keys.terminalSessions });
          toast({
            kind: "success",
            text: `Ended ${clientName(s)}'s terminal in ${s.machine}.`,
          });
          if (params.id === s.id) navigate("/ai");
        }}
      >
        <p>
          This closes the shell in <span class="mono">{ending()?.machine}</span> and everything running in it, and
          disconnects <strong>{ending() ? clientName(ending()!) : ""}</strong> from it. Anything the programs hadn't
          saved is lost. The AI client can open a new terminal.
        </p>
      </ConfirmDialog>
    </>
  );
}

function TokenRow(p: { t: McpToken }) {
  const expired = () => new Date(p.t.expires_at).getTime() < Date.now();
  return (
    <tr>
      <td>
        <span class="item-name">{tokenName(p.t)}</span>
        <div class="hint mono wrap-any">{p.t.id}</div>
        <div class="row revoke-line">
          <span class="hint">Revoke:</span>
          <code class="cmd mono">{revokeCommand(p.t.id)}</code>
          <CopyButton
            small
            icon
            label={`Copy the command to revoke ${tokenName(p.t)}`}
            text={() => revokeCommand(p.t.id)}
          />
        </div>
      </td>
      <td>{reachText(p.t)}</td>
      <td class="hide-sm">{p.t.allow.join(", ")}</td>
      <td>
        <Show when={expired()} fallback={<Time iso={p.t.expires_at} />}>
          <Badge tone="warn">Expired</Badge>
        </Show>
      </td>
      <td class="hide-sm">
        <Show when={p.t.last_used_at} fallback={<span class="muted">Not since the daemon started</span>}>
          <Time iso={p.t.last_used_at!} />
        </Show>
      </td>
    </tr>
  );
}
