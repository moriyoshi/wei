import { createEffect, createSignal, createUniqueId, For, Show, untrack } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { keys } from "../../api/keys";
import { putSSHAgent, resetSSHAgent, useMachineSSHAgent, useSSHAgent, useSSHAgentLog } from "../../api/sshagent";
import { ApiError } from "../../api/client";
import type { Environment, Machine } from "../../api/types";
import { absoluteTime, clock } from "../../lib/format";
import { middleTruncate, plain } from "../../lib/egress";
import { useNow } from "../../lib/clock";
import { toast } from "../../lib/toasts";
import { plural } from "../../lib/words";
import {
  activeGrants,
  agentReach,
  checkForm,
  entryErrors,
  fieldErrorsOf,
  formOf,
  grantCovers,
  logKindWords,
  logTone,
  originWords,
  policyOf,
  type PolicyForm,
  purposeText,
  reachWords,
  recentActivity,
  sameForm,
  shortFingerprint,
  SOURCE_WORDS,
  type Source,
  wideOpen,
} from "../../lib/sshagent";
import { ConfirmDialog, ErrorNotice } from "../../components/Modal";
import { insecureHere } from "../../components/Tailnet";
import { Badge, EmptyLine, Notice, Time } from "../../components/ui";
import { FeatureExplain, FeatureSwitch } from "../../components/FeatureSwitch";

const EMPTY = formOf(undefined);

/**
 * A machine's SSH agent forwarding, in the Settings tab (the Tailnet section's pattern): one switch, whose policy it is, how it is going; below
 * it the policy as a form, which a person saves (it wins over the Vagrantfile's until it is reset), what the machine has done with it,
 * and the grants of "allow for a while" that are still running. The answers to the questions that the machine's programs raise are in the
 * tray of requests, not here.
 */
export function SshAgentSection(p: { env: Environment; m: Machine }) {
  const ids = createUniqueId();
  const qc = useQueryClient();
  const now = useNow();
  const ov = useSSHAgent();
  const q = useMachineSSHAgent(
    () => p.env.name,
    () => p.m.name,
  );
  const [form, setForm] = createSignal<PolicyForm>(EMPTY);
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [tried, setTried] = createSignal(false);
  const [sure, setSure] = createSignal<boolean | undefined>(); // the answer to ask for (enabled?) once the person has confirmed "no questions"
  const policy = () => q.data?.policy;
  const featureOff = () => ov.data?.enabled === false;
  const on = () => !!policy()?.enabled;
  const insecure = () => insecureHere();
  const log = useSSHAgentLog(
    () => p.env.name,
    () => on() && !featureOff(),
  );

  // The form follows the machine's policy (also when someone else changes it).
  const sig = () => (q.data ? JSON.stringify([q.data.policy, q.data.origin]) : "-");
  // A form that a person has changed and not saved is kept: only an untouched one follows, and "Discard changes" goes to the policy as it is.
  let base = formOf(undefined);
  createEffect(() => {
    sig();
    const next = formOf(q.data?.policy);
    untrack(() => {
      if (sameForm(form(), base)) {
        setForm(next);
        setTried(false);
        setError(undefined);
      }
    });
    base = next;
  });
  const dirty = () => !!q.data && !sameForm(form(), formOf(q.data.policy));
  const clientErrors = () => (tried() ? checkForm(form()) : {});
  const serverErrors = () => {
    const e = error();
    return e instanceof ApiError ? fieldErrorsOf(e.fields) : {};
  };
  const errs = () => ({ ...serverErrors(), ...clientErrors() });
  const patch = (x: Partial<PolicyForm>) => {
    setForm({ ...form(), ...x });
    setError(undefined);
  };

  async function save(enabled: boolean, confirmed = false) {
    setTried(true);
    if (Object.keys(checkForm(form())).length) return;
    // Every key, no questions: the one setting that has to be said out loud.
    if (enabled && !confirmed && wideOpen(policyOf(form(), true))) return setSure(enabled);
    setBusy(true);
    setError(undefined);
    try {
      // The answer is the machine as it is now: the daemon sends no event for a policy (the overview that the stream carries has none).
      qc.setQueryData(
        keys.sshAgentMachine(p.env.name, p.m.name),
        await putSSHAgent(p.env.name, p.m.name, policyOf(form(), enabled)),
      );
      void qc.invalidateQueries({ queryKey: keys.sshAgentLog(p.env.name) });
      setTried(false);
      toast({
        kind: "success",
        text: enabled
          ? `${p.m.name} gets your SSH agent as the policy says`
          : `${p.m.name} has no SSH agent now (new sessions only)`,
      });
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  async function reset() {
    setBusy(true);
    setError(undefined);
    try {
      const fresh = await resetSSHAgent(p.env.name, p.m.name);
      qc.setQueryData(keys.sshAgentMachine(p.env.name, p.m.name), fresh);
      setForm(formOf(fresh.policy));
      void qc.invalidateQueries({ queryKey: keys.sshAgentLog(p.env.name) });
      toast({
        kind: "success",
        text: `${p.m.name} follows its Vagrantfile again`,
      });
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }

  const grants = () => activeGrants(log.data?.entries ?? [], p.m.name, now());
  const activity = () => recentActivity(log.data?.entries ?? [], p.m.name, 12);
  // Whether a session without a command line behind it (a web terminal, a provisioner) gets an agent that works.
  const reachNote = () => reachWords(agentReach(q.data, ov.data?.global.message));
  const nonFieldError = () => {
    const e = error();
    if (!e) return undefined;
    // Errors with a field of their own are shown at the field.
    return e instanceof ApiError &&
      e.fields.length > 0 &&
      e.fields.every((f) => /^\/(keys|hosts|confirm|source)/.test(f.pointer))
      ? undefined
      : e;
  };

  return (
    <FeatureSwitch
      id="cfg-ssh-agent"
      sectionId="ssh-agent"
      title="SSH agent"
      class="anchor-section"
      ready={!!q.data}
      fallback={
        <span class="muted">
          {q.isError ? "Couldn't read the agent forwarding." : "Loading the agent forwarding..."}
        </span>
      }
      label="Forward my SSH agent into this machine"
      on={on()}
      disabled={busy() || featureOff() || insecure()}
      describedBy={`${ids}-why ${ids}-explain`}
      onToggle={() => void save(!on())}
      origin={q.data ? originWords(q.data) : ""}
      originTestId="ssh-agent-origin"
      actions={
        <Show when={q.data?.origin === "person"}>
          <button type="button" class="btn small" disabled={busy() || insecure()} onClick={() => void reset()}>
            Use the Vagrantfile's
          </button>
        </Show>
      }
    >
      <Show when={q.data}>
        {(m) => (
          <>
            <Show when={featureOff()}>
              <p id={`${ids}-why`} class="note" role="status" data-testid="ssh-agent-off">
                Agent forwarding is turned off in the daemon's configuration (
                <span class="mono">ssh_agent.enabled: false</span>), for every machine.
              </p>
            </Show>
            <Show when={insecure()}>
              <p id={`${ids}-why`} class="note" role="status" data-testid="ssh-agent-insecure">
                What a machine may sign with is not decided over plain http from another computer. Open this page at an
                https address, or use <span class="mono">wei ssh-agent set</span> on the host.
              </p>
            </Show>
            <FeatureExplain id={`${ids}-explain`}>
              Switching this on gives the programs in the machine a socket for your SSH agent:{" "}
              <span class="mono">git</span>, <span class="mono">ssh</span> and signing can use your keys, and the keys
              themselves never reach the machine. The host stands between the two: it decides which keys the machine
              sees, what it may sign, and whether you are asked first. Every question comes to the tray of requests from
              machines. A machine that is Windows, or has an older guest agent, gets no socket. Shells that were open
              already keep the environment they have.
            </FeatureExplain>
            <Show when={on() && m().origin !== "off"}>
              <dl class="kv" data-testid="ssh-agent-status">
                <dt>Agent sockets open</dt>
                <dd>{m().sessions}</dd>
                <dt>Offered by a command line</dt>
                <dd>{m().leases}</dd>
                <dt>Since the daemon started</dt>
                <dd data-testid="ssh-agent-counters">
                  {m().counters.listed} listed, {m().counters.signed} signed, {m().counters.asked} asked,{" "}
                  {m().counters.denied} denied, {m().counters.refused} refused
                </dd>
              </dl>
            </Show>
            <Show when={reachNote()}>
              <Notice tone="warn">
                <span data-testid="ssh-agent-reach">{reachNote()}</span>
              </Notice>
            </Show>
            <For each={m().problems ?? []}>
              {(pr) => (
                <Notice tone="warn">
                  <span data-testid="ssh-agent-problem">{plain(pr)}</span> What this entry would have allowed is
                  refused.
                </Notice>
              )}
            </For>
            <Show when={!featureOff()}>
              <form
                class="well ssh-agent-form"
                aria-label="SSH agent policy"
                onSubmit={(e) => {
                  e.preventDefault();
                  void save(on());
                }}
              >
                <fieldset class="field" aria-describedby={errs()["/confirm"] ? `${ids}-confirm-error` : undefined}>
                  <legend class="label">Questions</legend>
                  <label class="check">
                    <input
                      type="radio"
                      name={`${ids}-confirm`}
                      checked={form().confirm === "each"}
                      onChange={() => patch({ confirm: "each" })}
                    />
                    <span>
                      Ask me for each signature
                      <span class="why">A request waits in the tray until you decide: once, for a while, or deny.</span>
                    </span>
                  </label>
                  <label class="check">
                    <input
                      type="radio"
                      name={`${ids}-confirm`}
                      checked={form().confirm === "never"}
                      onChange={() => patch({ confirm: "never" })}
                    />
                    <span>
                      Never ask
                      <span class="why">
                        What the keys and hosts below allow is signed at once. With no restriction at all, any program
                        in the machine signs with every key you have.
                      </span>
                    </span>
                  </label>
                  <Show when={errs()["/confirm"]}>
                    <span id={`${ids}-confirm-error`} class="field-error" role="alert">
                      {errs()["/confirm"]}
                    </span>
                  </Show>
                </fieldset>
                <fieldset class="field">
                  <legend class="label">Keys</legend>
                  <label class="check">
                    <input
                      type="radio"
                      name={`${ids}-keys`}
                      checked={form().keysMode === "all"}
                      onChange={() => patch({ keysMode: "all" })}
                    />
                    <span>
                      Every key my agent has
                      <span class="why">The machine sees them without the comments you gave them.</span>
                    </span>
                  </label>
                  <label class="check">
                    <input
                      type="radio"
                      name={`${ids}-keys`}
                      checked={form().keysMode === "some"}
                      onChange={() => patch({ keysMode: "some" })}
                    />
                    <span>Only these keys</span>
                  </label>
                  <Show when={form().keysMode === "some"}>
                    <label class="sr-only" for={`${ids}-keys-text`}>
                      Fingerprints of the keys, one on each line
                    </label>
                    <textarea
                      id={`${ids}-keys-text`}
                      class="input mono"
                      rows="3"
                      spellcheck={false}
                      autocomplete="off"
                      placeholder="SHA256:..."
                      value={form().keys}
                      aria-invalid={errs()["/keys"] || entryErrors(errs(), "keys").length ? "true" : undefined}
                      aria-describedby={`${ids}-keys-hint`}
                      onInput={(e) => patch({ keys: e.currentTarget.value })}
                    />
                    <span id={`${ids}-keys-hint`} class="hint">
                      Fingerprints as <span class="mono">ssh-add -l</span> prints them, one on each line. A request in
                      the tray shows the fingerprint of the key it wants.
                    </span>
                    <Show when={errs()["/keys"]}>
                      <span class="field-error" role="alert">
                        {errs()["/keys"]}
                      </span>
                    </Show>
                    <For each={entryErrors(errs(), "keys")}>
                      {(x) => (
                        <span class="field-error" role="alert">
                          Key {x.entry}: {x.text}
                        </span>
                      )}
                    </For>
                  </Show>
                </fieldset>
                <fieldset class="field">
                  <legend class="label">Hosts</legend>
                  <label class="check">
                    <input
                      type="radio"
                      name={`${ids}-hosts`}
                      checked={form().hostsMode === "any"}
                      onChange={() => patch({ hostsMode: "any" })}
                    />
                    <span>Any host</span>
                  </label>
                  <label class="check">
                    <input
                      type="radio"
                      name={`${ids}-hosts`}
                      checked={form().hostsMode === "some"}
                      onChange={() => patch({ hostsMode: "some" })}
                    />
                    <span>
                      Only logins to these hosts
                      <span class="why">
                        A message you sign (Git commit signing) is not a login and is not allowed by this.
                      </span>
                    </span>
                  </label>
                  <Show when={form().hostsMode === "some"}>
                    <label class="sr-only" for={`${ids}-hosts-text`}>
                      Hosts, one on each line
                    </label>
                    <textarea
                      id={`${ids}-hosts-text`}
                      class="input mono"
                      rows="3"
                      spellcheck={false}
                      autocomplete="off"
                      placeholder={"github.com\ngitlab.com SHA256:..."}
                      value={form().hosts}
                      aria-invalid={errs()["/hosts"] || entryErrors(errs(), "hosts").length ? "true" : undefined}
                      aria-describedby={`${ids}-hosts-hint`}
                      onInput={(e) => patch({ hosts: e.currentTarget.value })}
                    />
                    <span id={`${ids}-hosts-hint`} class="hint">
                      One on each line: a name that the daemon's known_hosts files have (
                      <span class="mono">github.com</span>), a name with a fingerprint (
                      <span class="mono">name SHA256:...</span>) or with the key itself (
                      <span class="mono">name ssh-ed25519 AAAA...</span>). The fingerprint decides, the name is a label.
                      A name that no file resolves is refused. A client that does not send the host key (OpenSSH before
                      8.9) signs nothing.
                    </span>
                    <Show when={errs()["/hosts"]}>
                      <span class="field-error" role="alert">
                        {errs()["/hosts"]}
                      </span>
                    </Show>
                    <For each={entryErrors(errs(), "hosts")}>
                      {(x) => (
                        <span class="field-error" role="alert">
                          Host {x.entry}: {x.text}
                        </span>
                      )}
                    </For>
                  </Show>
                  <Show when={(m().hosts ?? []).length > 0 && !dirty()}>
                    <ul class="plain-list hint" data-testid="ssh-agent-hosts" aria-label="What the hosts resolved to">
                      <For each={m().hosts}>
                        {(h) => (
                          <li>
                            <span class="mono">{h.names.map(plain).join(", ")}</span>
                            <span class="muted">
                              {" "}
                              is the {plural(h.fingerprints.length, "key")}{" "}
                              <span class="mono" title={h.fingerprints.map(plain).join(", ")}>
                                {h.fingerprints.map((f) => shortFingerprint(f)).join(", ")}
                              </span>
                            </span>
                          </li>
                        )}
                      </For>
                    </ul>
                  </Show>
                </fieldset>
                <div class="field">
                  <label for={`${ids}-source`}>Which agent</label>
                  <select
                    id={`${ids}-source`}
                    class="select"
                    value={form().source}
                    aria-describedby={`${ids}-source-why`}
                    onChange={(e) => patch({ source: e.currentTarget.value as Source })}
                  >
                    <For each={Object.keys(SOURCE_WORDS) as Source[]}>
                      {(s) => (
                        <option value={s} selected={form().source === s}>
                          {SOURCE_WORDS[s].label}
                        </option>
                      )}
                    </For>
                  </select>
                  <span id={`${ids}-source-why`} class="hint">
                    {SOURCE_WORDS[form().source].why}
                  </span>
                  <Show when={errs()["/source"]}>
                    <span class="field-error" role="alert">
                      {errs()["/source"]}
                    </span>
                  </Show>
                </div>
                <Show when={wideOpen(policyOf(form(), true))}>
                  <Notice tone="warn">
                    Never asking, with every key and every host, lets any program in the machine, whoever's it is, sign
                    with every key your agent has, whenever it likes. Switching forwarding on with it, or saving it
                    while forwarding is on, asks you once more.
                  </Notice>
                </Show>
                <div class="row">
                  <button type="submit" class="btn" disabled={busy() || !dirty() || insecure()}>
                    Save policy
                  </button>
                  <Show when={dirty()}>
                    <button type="button" class="btn" disabled={busy()} onClick={() => setForm(formOf(q.data?.policy))}>
                      Discard changes
                    </button>
                  </Show>
                  <span class="hint">
                    {on()
                      ? "Sessions that are open use the new policy from their next request; a change ends the grants that were made."
                      : "These settings are used when you switch it on."}
                  </span>
                </div>
              </form>
            </Show>
            <Show when={nonFieldError()}>{(e) => <ErrorNotice error={e()} />}</Show>
            <Show when={on() && !featureOff()}>
              <div class="stack" data-testid="ssh-agent-grants">
                <h3 class="section-title">Allowed for a while</h3>
                <Show
                  when={grants().length > 0}
                  fallback={<p class="hint">None. "Allow for a while" in a request is listed here until it ends.</p>}
                >
                  <ul class="plain-list">
                    <For each={grants()}>
                      {(g) => (
                        <li data-testid="ssh-agent-grant">
                          {grantWords(g.purpose)} with{" "}
                          <span class="mono" title={g.key}>
                            {shortFingerprint(g.key)}
                          </span>
                          , until{" "}
                          <time datetime={g.until} title={absoluteTime(g.until)}>
                            {clock(g.until)}
                          </time>{" "}
                          <span class="muted">
                            (<Time iso={g.until} />)
                          </span>
                        </li>
                      )}
                    </For>
                  </ul>
                </Show>
                <p class="hint">
                  Read from the daemon's log; it has no list of them. A grant can't be ended by itself: changing the
                  policy ends all of them, and so does switching the forwarding off or stopping the machine.
                </p>
              </div>
              <details class="disclosure" data-testid="ssh-agent-activity">
                <summary>Recent activity ({activity().length})</summary>
                <Show when={activity().length > 0} fallback={<EmptyLine>No activity yet.</EmptyLine>}>
                  <div class="table-wrap">
                    <table class="t">
                      <caption class="sr-only">Log of the SSH agent</caption>
                      <thead>
                        <tr>
                          <th scope="col">When</th>
                          <th scope="col">What</th>
                          <th scope="col">Result</th>
                          <th scope="col" class="hide-sm">
                            For
                          </th>
                        </tr>
                      </thead>
                      <tbody>
                        <For each={activity()}>
                          {(e) => (
                            <tr>
                              <td class="nowrap">
                                <Time iso={e.time} />
                              </td>
                              <td>{logKindWords(e.kind)}</td>
                              <td>
                                <Show when={e.outcome}>
                                  <Badge tone={logTone(e)}>{plain(e.outcome)}</Badge>
                                </Show>
                                <Show when={e.reason && e.kind !== "grant"}>
                                  {" "}
                                  <span class="muted" title={plain(e.reason)}>
                                    {middleTruncate(plain(e.reason), 60)}
                                  </span>
                                </Show>
                              </td>
                              <td class="hide-sm">{e.purpose?.kind ? purposeText(e.purpose) : ""}</td>
                            </tr>
                          )}
                        </For>
                      </tbody>
                    </table>
                  </div>
                </Show>
                <p class="hint">The log never has signatures, signed data or the comments of your keys.</p>
              </details>
            </Show>
          </>
        )}
      </Show>
      <Show when={q.isError && !q.data}>
        <ErrorNotice error={q.error} />
      </Show>
      <ConfirmDialog
        open={sure() !== undefined}
        onClose={() => setSure(undefined)}
        title="Sign without asking, for every key?"
        confirmLabel="Sign without asking"
        busyWord="Saving..."
        danger
        onConfirm={async () => {
          const e = sure() ?? true;
          setSure(undefined);
          await save(e, true);
        }}
      >
        <p>
          Every program in <span class="mono">{p.m.name}</span>, whoever's it is, will be able to sign with every key
          your agent holds, for as long as its sessions last, without you being asked. The machine can't take the keys
          away, but it can use what they reach.
        </p>
        <p>To keep the questions, choose "Ask me for each signature", or limit the keys or the hosts.</p>
      </ConfirmDialog>
    </FeatureSwitch>
  );
}

/** What a grant is for: "logins to github.com", "messages in the namespace git". */
function grantWords(purpose: Parameters<typeof grantCovers>[0]["purpose"]): string {
  const c = grantCovers({ purpose });
  return c.replace(/^the same key, for /, "").replace(/^./, (x) => x.toUpperCase());
}
