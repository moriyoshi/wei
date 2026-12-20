import { createEffect, createMemo, createSignal, createUniqueId, For, Show } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { keys } from "../../api/keys";
import { ApiError } from "../../api/client";
import {
  decideProposals,
  grantIntrospection,
  revokeIntrospection,
  setIntrospectionEndpoint,
  useIntrospection,
  useIntrospectionLog,
  useMachineIntrospection,
} from "../../api/introspection";
import type {
  Environment,
  IntrospectionGrantEntry,
  IntrospectionMachine,
  IntrospectionProposal,
  IntrospectionScope,
  Machine,
} from "../../api/types";
import { middleTruncate, plain } from "../../lib/egress";
import {
  actingWords,
  callWords,
  checkGrant,
  choicesOf,
  endpointOrigin,
  endpointWords,
  ENVIRONMENT_WARNING,
  grantName,
  grantRequest,
  groupOf,
  MACHINES_WARNING,
  PROPOSAL_WORDS,
  RESULT_TONE,
  recentCalls,
  SCOPE_LABEL,
  scopeWarning,
  scopesOf,
  scopeWords,
} from "../../lib/introspection";
import { toast } from "../../lib/toasts";
import { CopyButton } from "../../components/CopyButton";
import { ErrorNotice } from "../../components/Modal";
import { insecureHere } from "../../components/Tailnet";
import { Badge, EmptyLine, Notice, Time } from "../../components/ui";
import { FeatureExplain, FeatureSwitch } from "../../components/FeatureSwitch";

const CONNECT = "claude mcp add wei -- /usr/local/lib/wei/wei-agent mcp";

/**
 * What the AI agent inside a machine may use of the host's tools (the Introspection section of the machine's Settings tab): the endpoint's switch and state,
 * what the Vagrantfile asks for (adopt or decline), what a person granted (with its scope, and a way to take it back), a form to add a
 * grant from the table the daemon sends, and the calls that were made. Nothing a machine says changes a grant: this page is the only
 * place besides the command line where one is made.
 */
export function IntrospectionSection(p: { env: Environment; m: Machine }) {
  const ids = createUniqueId();
  const qc = useQueryClient();
  const ov = useIntrospection();
  const q = useMachineIntrospection(
    () => p.env.name,
    () => p.m.name,
  );
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [logOpen, setLogOpen] = createSignal(false);
  const log = useIntrospectionLog(
    () => p.env.name,
    () => p.m.name,
    logOpen,
  );
  const featureOff = () => ov.data?.enabled === false;
  const insecure = () => insecureHere();
  const ep = () => q.data?.endpoint;
  const on = () => !!ep()?.on;
  const state = () => endpointWords(ep()?.state);

  async function run(what: () => Promise<IntrospectionMachine>, done?: string) {
    setBusy(true);
    setError(undefined);
    try {
      // The answer is the machine as it is now.
      qc.setQueryData(keys.introspectionMachine(p.env.name, p.m.name), await what());
      if (done) toast({ kind: "success", text: done });
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }

  // ---- the form that adds a grant --------------------------------------------------------------------------------------------------
  const choices = createMemo(() => choicesOf(ov.data));
  const [tool, setTool] = createSignal("");
  const [scope, setScope] = createSignal<IntrospectionScope>("self");
  const [peers, setPeers] = createSignal<string[]>([]);
  const [tried, setTried] = createSignal(false);
  // The first of the table that the daemon lets be granted, until the person picks.
  createEffect(() => {
    if (tool() && choices().some((c) => c.value === tool())) return;
    setTool(choices().find((c) => !c.capped)?.value ?? "");
  });
  const choice = () => choices().find((c) => c.value === tool());
  const scopes = () => scopesOf(choice());
  // A scope the choice does not have goes back to the narrowest.
  createEffect(() => {
    if (!scopes().includes(scope())) setScope("self");
  });
  const others = () => p.env.machines.map((m) => m.name).filter((n) => n !== p.m.name);
  const formProblem = () => checkGrant({ tool: tool(), scope: scope(), machines: peers() }, choice());
  const acting = () => {
    const g = groupOf(tool(), ov.data?.groups);
    return g ? actingWords(g) : undefined;
  };
  const fieldProblem = (ptr: string) => {
    const e = error();
    return e instanceof ApiError
      ? e.fields.find((f) => f.pointer === ptr || f.pointer.startsWith(`${ptr}/`))?.reason
      : undefined;
  };

  async function add(e: Event) {
    e.preventDefault();
    setTried(true);
    if (formProblem()) return;
    await run(
      () => grantIntrospection(p.env.name, p.m.name, grantRequest({ tool: tool(), scope: scope(), machines: peers() })),
      `The AI agent in ${p.m.name} may use ${tool()}`,
    );
    if (!error()) setTried(false);
  }

  const proposals = () => q.data?.proposals ?? [];
  const pending = () => proposals().filter((x) => x.state === "pending");
  const fieldErrors = () => {
    const e = error();
    return (
      e instanceof ApiError && e.fields.length > 0 && e.fields.every((f) => /^\/(tool|scope|machines)/.test(f.pointer))
    );
  };

  return (
    <FeatureSwitch
      id="cfg-introspection"
      sectionId="introspection"
      title="Introspection"
      class="anchor-section"
      ready={!!q.data}
      fallback={
        <span class="muted">{q.isError ? "Couldn't read the introspection." : "Loading the introspection..."}</span>
      }
      label="The endpoint for the AI agent in this machine"
      on={on()}
      disabled={busy() || featureOff() || insecure()}
      describedBy={`${ids}-why ${ids}-explain`}
      onToggle={() =>
        void run(
          () => setIntrospectionEndpoint(p.env.name, p.m.name, !on()),
          on() ? `The endpoint of ${p.m.name} is off` : `The endpoint of ${p.m.name} is on`,
        )
      }
      origin={endpointOrigin(ep())}
      originTestId="introspection-origin"
      actions={
        <>
          <span data-testid="introspection-state">
            <Badge tone={state().tone} title={state().what}>
              {state().label}
            </Badge>
            <Show when={ep()?.reason}>
              {" "}
              <span class="muted">{plain(ep()!.reason)}</span>
            </Show>
          </span>
          <Show when={ep()?.origin === "person"}>
            <button
              type="button"
              class="btn small"
              disabled={busy() || insecure()}
              onClick={() =>
                void run(
                  () => setIntrospectionEndpoint(p.env.name, p.m.name, null),
                  `${p.m.name} follows its Vagrantfile again`,
                )
              }
            >
              Use the Vagrantfile's
            </button>
          </Show>
        </>
      }
    >
      <Show when={featureOff()}>
        <p id={`${ids}-why`} class="note" role="status" data-testid="introspection-off">
          Introspection is turned off in the daemon's configuration (
          <span class="mono">introspection.enabled: false</span>), for every machine.
        </p>
      </Show>
      <Show when={insecure()}>
        <p id={`${ids}-why`} class="note" role="status" data-testid="introspection-insecure">
          What a machine's AI agent may use is not decided over plain http from another computer. Open this page at an
          https address, or use <span class="mono">wei introspect</span> on the host.
        </p>
      </Show>
      <FeatureExplain id={`${ids}-explain`}>
        An AI agent that works inside this machine (Claude Code, started in a terminal there) can use some of the host's
        tools about the machine: its logs and traces, what its terminal and desktop show. It reaches them through a
        small program of the guest agent, and only as far as you grant here. The endpoint is off until you turn it on,
        and even when it is on the machine has no tool at all until you grant some. Nothing the machine says changes
        that: a Vagrantfile can ask, and you decide. Windows machines have no endpoint.
      </FeatureExplain>
      <Show when={q.data}>
        {(m) => (
          <>
            <Show when={m().endpoint.on && m().endpoint.state === "connected"}>
              <details class="disclosure" data-testid="introspection-connect">
                <summary>How the AI agent connects</summary>
                <p class="hint">In the machine, tell the AI agent about it. For Claude Code, run:</p>
                <pre class="cmd">{CONNECT}</pre>
                <div class="row">
                  <CopyButton small text={() => CONNECT} label="Copy the command" />
                  <span class="hint">
                    Any MCP client that starts a local server by a command works the same way, with{" "}
                    <span class="mono">/usr/local/lib/wei/wei-agent mcp</span>.
                  </span>
                </div>
              </details>
            </Show>
            <Show when={m().endpoint.on}>
              <p class="hint" data-testid="introspection-counters">
                Calls so far: {m().counters.calls}, refused: {m().counters.refused}, failed: {m().counters.errors}
                <Show when={m().counters.last_at}>
                  {" "}
                  (last <Time iso={m().counters.last_at!} />)
                </Show>
              </p>
            </Show>

            <Show when={proposals().length > 0}>
              <div class="stack" data-testid="introspection-proposals">
                <div class="row row-between">
                  <h3 class="section-title">What the Vagrantfile asks for</h3>
                  <Show when={pending().length > 1}>
                    <span class="row">
                      <button
                        type="button"
                        class="btn small primary"
                        disabled={busy() || featureOff() || insecure()}
                        onClick={() =>
                          void run(
                            () => decideProposals(p.env.name, p.m.name, "adopt"),
                            `Granted what the Vagrantfile of ${p.m.name} asks for`,
                          )
                        }
                      >
                        Adopt all
                      </button>
                      <button
                        type="button"
                        class="btn small"
                        disabled={busy() || featureOff() || insecure()}
                        onClick={() => void run(() => decideProposals(p.env.name, p.m.name, "decline"))}
                      >
                        Decline all
                      </button>
                    </span>
                  </Show>
                </div>
                <p class="hint">
                  This machine's Vagrantfile asks for these. It has not been granted. Adopt makes it a grant of yours,
                  which stays when the Vagrantfile changes and goes when the machine is destroyed.
                </p>
                <ul class="plain-list loose divided">
                  <For each={proposals()}>
                    {(x) => (
                      <ProposalRow
                        x={x}
                        busy={busy() || featureOff() || insecure()}
                        onAdopt={() =>
                          void run(
                            () => decideProposals(p.env.name, p.m.name, "adopt", x.id),
                            `Granted ${plain(x.tool)}`,
                          )
                        }
                        onDecline={() => void run(() => decideProposals(p.env.name, p.m.name, "decline", x.id))}
                      />
                    )}
                  </For>
                </ul>
              </div>
            </Show>

            <div class="stack" data-testid="introspection-grants">
              <h3 class="section-title">What the AI agent may use</h3>
              <Show
                when={m().grants.length > 0}
                fallback={
                  <p class="hint" data-testid="introspection-none">
                    Nothing. With the endpoint on, the AI agent in this machine sees no tool and every call it makes is
                    refused.
                  </p>
                }
              >
                <ul class="plain-list loose divided">
                  <For each={m().grants}>
                    {(g) => (
                      <GrantRow
                        g={g}
                        groups={ov.data?.groups}
                        busy={busy() || featureOff() || insecure()}
                        onRevoke={() =>
                          void run(
                            () => revokeIntrospection(p.env.name, p.m.name, g.tool, g.scope),
                            `Took ${plain(g.tool)} away from ${p.m.name}`,
                          )
                        }
                      />
                    )}
                  </For>
                </ul>
              </Show>
            </div>

            <Show when={!featureOff()}>
              <form
                class="well intro-form"
                aria-label="Add a grant"
                onSubmit={(e) => void add(e)}
                data-testid="introspection-add"
              >
                <div class="field">
                  <label for={`${ids}-tool`}>Let the AI agent use</label>
                  <select
                    id={`${ids}-tool`}
                    class="select"
                    value={tool()}
                    disabled={!choices().length}
                    aria-invalid={fieldProblem("/tool") ? "true" : undefined}
                    onChange={(e) => {
                      setTool(e.currentTarget.value);
                      setError(undefined);
                    }}
                  >
                    <optgroup label="Groups">
                      <For each={choices().filter((c) => c.isGroup)}>
                        {(c) => (
                          <option value={c.value} selected={tool() === c.value} disabled={!!c.capped}>
                            {c.label}
                            {c.capped ? " (not allowed by the daemon)" : ""}
                          </option>
                        )}
                      </For>
                    </optgroup>
                    <optgroup label="Single tools">
                      <For each={choices().filter((c) => !c.isGroup)}>
                        {(c) => (
                          <option value={c.value} selected={tool() === c.value} disabled={!!c.capped}>
                            {c.label}
                            {c.capped ? " (not allowed by the daemon)" : ""}
                          </option>
                        )}
                      </For>
                    </optgroup>
                  </select>
                  <Show when={choice()?.isGroup}>
                    <span class="hint">{choice()!.group.description}</span>
                  </Show>
                  <Show when={fieldProblem("/tool")}>
                    <span class="field-error" role="alert">
                      {fieldProblem("/tool")}
                    </span>
                  </Show>
                </div>
                <Show
                  when={scopes().length > 1}
                  fallback={
                    <Show when={acting()}>
                      <p data-testid="introspection-acting">
                        <strong>This machine only.</strong> {acting()}
                      </p>
                    </Show>
                  }
                >
                  <fieldset class="field">
                    <legend class="label">How far</legend>
                    <For each={scopes()}>
                      {(s) => (
                        <label class="check">
                          <input
                            type="radio"
                            name={`${ids}-scope`}
                            checked={scope() === s}
                            onChange={() => {
                              setScope(s);
                              setError(undefined);
                            }}
                          />
                          <span>{SCOPE_LABEL[s]}</span>
                        </label>
                      )}
                    </For>
                  </fieldset>
                </Show>
                <Show when={scope() === "machines" && scopes().includes("machines")}>
                  <fieldset class="field">
                    <legend class="label">Which machines</legend>
                    <Show
                      when={others().length}
                      fallback={<span class="hint">There is no other machine in this environment.</span>}
                    >
                      <For each={others()}>
                        {(n) => (
                          <label class="check">
                            <input
                              type="checkbox"
                              checked={peers().includes(n)}
                              onChange={(e) => {
                                setPeers((l) => (e.currentTarget.checked ? [...l, n] : l.filter((x) => x !== n)));
                                setError(undefined);
                              }}
                            />
                            <span class="mono">{plain(n)}</span>
                          </label>
                        )}
                      </For>
                    </Show>
                    <Show when={fieldProblem("/machines")}>
                      <span class="field-error" role="alert">
                        {fieldProblem("/machines")}
                      </span>
                    </Show>
                  </fieldset>
                </Show>
                <Show when={scopes().length > 1 && scopeWarning(scope())}>
                  <div data-testid="introspection-scope-warning">
                    <Notice tone="warn">{scope() === "environment" ? ENVIRONMENT_WARNING : MACHINES_WARNING}</Notice>
                  </div>
                </Show>
                <Show when={scopes().length > 1 && acting()}>
                  <p class="hint">{acting()}</p>
                </Show>
                <Show when={tried() && formProblem()}>
                  <span class="field-error" role="alert">
                    {formProblem()}
                  </span>
                </Show>
                <Show when={fieldProblem("/scope")}>
                  <span class="field-error" role="alert">
                    {fieldProblem("/scope")}
                  </span>
                </Show>
                <div class="row">
                  <button type="submit" class="btn" disabled={busy() || insecure() || !choices().length}>
                    Grant
                  </button>
                  <span class="hint">It is in force for the AI agent's next call.</span>
                </div>
                <Show when={(ov.data?.never_grantable ?? []).length > 0}>
                  <details class="disclosure" data-testid="introspection-never">
                    <summary>What can never be granted</summary>
                    <ul class="plain-list hint">
                      <For each={ov.data!.never_grantable}>
                        {(n) => (
                          <li>
                            <span class="mono">
                              {plain(n.match)}
                              {n.prefix ? "*" : ""}
                            </span>
                            <span class="muted">: {plain(n.reason)}</span>
                          </li>
                        )}
                      </For>
                    </ul>
                  </details>
                </Show>
              </form>
            </Show>
            <Show when={error() && !fieldErrors()}>
              <ErrorNotice error={error()} />
            </Show>
            <details
              class="disclosure"
              data-testid="introspection-log"
              onToggle={(e) => setLogOpen((e.currentTarget as HTMLDetailsElement).open)}
            >
              <summary>Calls the AI agent made</summary>
              <Show when={logOpen()}>
                <Show
                  when={log.data}
                  fallback={<p class="hint">{log.isError ? "Couldn't read the log." : "Loading the log..."}</p>}
                >
                  <Show
                    when={recentCalls(log.data!.entries).length > 0}
                    fallback={<EmptyLine>No calls yet.</EmptyLine>}
                  >
                    <div class="table-wrap">
                      <table class="t">
                        <caption class="sr-only">Log of the AI agent's calls</caption>
                        <thead>
                          <tr>
                            <th scope="col">When</th>
                            <th scope="col">Call</th>
                            <th scope="col" class="hide-sm">
                              Scope
                            </th>
                            <th scope="col">Result</th>
                            <th scope="col" class="hide-sm">
                              Took
                            </th>
                          </tr>
                        </thead>
                        <tbody>
                          <For each={recentCalls(log.data!.entries)}>
                            {(e) => (
                              <tr>
                                <td class="nowrap">
                                  <Time iso={e.time} />
                                </td>
                                <td class="mono">{callWords(e)}</td>
                                <td class="hide-sm">{plain(e.scope)}</td>
                                <td>
                                  <Badge tone={RESULT_TONE[e.result] ?? ""}>{plain(e.result.replace("_", " "))}</Badge>
                                  <Show when={e.detail}>
                                    {" "}
                                    <span class="muted" title={plain(e.detail)}>
                                      {middleTruncate(plain(e.detail), 50)}
                                    </span>
                                  </Show>
                                </td>
                                <td class="hide-sm">{e.ms !== undefined ? `${e.ms} ms` : ""}</td>
                              </tr>
                            )}
                          </For>
                        </tbody>
                      </table>
                    </div>
                  </Show>
                </Show>
                <p class="hint">
                  Every request is listed, the refused ones too. What was asked and what was answered are never kept,
                  only the sizes.
                </p>
              </Show>
            </details>
          </>
        )}
      </Show>
      <Show when={q.isError && !q.data}>
        <ErrorNotice error={q.error} />
      </Show>
    </FeatureSwitch>
  );
}

function ProposalRow(p: { x: IntrospectionProposal; busy: boolean; onAdopt: () => void; onDecline: () => void }) {
  const w = () => PROPOSAL_WORDS[p.x.state];
  const warn = () => scopeWarning(p.x.scope);
  return (
    <li class="stack tight" data-testid="introspection-proposal" data-state={p.x.state}>
      <div class="row row-between">
        <span>
          <span class="mono">{plain(p.x.tool)}</span> <span class="muted">{scopeWords(p.x)}</span>
        </span>
        <span class="row">
          <Badge tone={w().tone}>{w().label}</Badge>
          <Show when={p.x.state === "pending" || p.x.state === "declined"}>
            <button
              type="button"
              class="btn small primary"
              disabled={p.busy}
              aria-label={`Adopt ${plain(p.x.tool)}, ${scopeWords(p.x)}`}
              onClick={p.onAdopt}
            >
              Adopt
            </button>
          </Show>
          <Show when={p.x.state === "pending"}>
            <button
              type="button"
              class="btn small"
              disabled={p.busy}
              aria-label={`Decline ${plain(p.x.tool)}, ${scopeWords(p.x)}`}
              onClick={p.onDecline}
            >
              Decline
            </button>
          </Show>
        </span>
      </div>
      <Show when={p.x.problem && p.x.state !== "adopted"}>
        <span class="hint">{plain(p.x.problem)}</span>
      </Show>
      <Show when={warn() && p.x.state !== "ignored" && p.x.state !== "invalid"}>
        <Notice tone="warn">{warn()}</Notice>
      </Show>
    </li>
  );
}

function GrantRow(p: {
  g: IntrospectionGrantEntry;
  groups: Parameters<typeof grantName>[1];
  busy: boolean;
  onRevoke: () => void;
}) {
  const warn = () => scopeWarning(p.g.scope);
  const acting = () => {
    const g = groupOf(p.g.tool, p.groups);
    return g ? actingWords(g) : undefined;
  };
  const label = () => `${plain(p.g.tool)}, ${scopeWords(p.g)}`;
  return (
    <li class="stack tight" data-testid="introspection-grant" data-scope={p.g.scope}>
      <div class="row row-between">
        <span>
          <span class="mono">{grantName(p.g, p.groups)}</span>{" "}
          <Badge tone={p.g.scope === "self" ? "" : "warn"}>{scopeWords(p.g)}</Badge>
        </span>
        <span class="row">
          <span class="hint">
            {p.g.origin === "vagrantfile"
              ? "From the Vagrantfile"
              : `By a person${p.g.by ? ` (${plain(p.g.by)})` : ""}`}
          </span>
          <button
            type="button"
            class="btn small danger"
            disabled={p.busy}
            aria-label={`Revoke ${label()}`}
            title="Take it away. What the machine opened with it (terminals, screens) is closed."
            onClick={p.onRevoke}
          >
            Revoke
          </button>
        </span>
      </div>
      <Show when={p.g.capped}>
        <Badge tone="warn" data-testid="introspection-capped">
          Held back: {plain(p.g.capped)}
        </Badge>
      </Show>
      <Show when={warn()}>
        <Notice tone="warn">{warn()}</Notice>
      </Show>
      <Show when={acting()}>
        <span class="hint">{acting()}</span>
      </Show>
    </li>
  );
}
