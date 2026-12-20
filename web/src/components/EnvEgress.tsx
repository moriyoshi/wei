import { createMemo, createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useQueryClient } from "@tanstack/solid-query";
import {
  addEgressRule,
  addPluginEgressRule,
  adoptEgressRules,
  deleteEgressRule,
  deletePluginEgressRule,
  forgetEgressRules,
  rotateEgressCA,
  setEgressInspection,
  unmuteMachineEgress,
  updateEgressRule,
  updatePluginEgressRule,
  useEgress,
  useEgressLog,
  useEnvEgress,
} from "../api/egress";
import { useCerts } from "../api/certs";
import { useEnvPlugins } from "../api/plugins";
import { keys } from "../api/keys";
import { ApiError, describeError, fieldCode, fieldError } from "../api/client";
import type { EgressAuthority, EgressCA, EgressPlugin, EgressRule, EgressRuleRequest } from "../api/types";
import {
  caFileName,
  checkCredentialDrafts,
  checkRuleOptions,
  type CredentialDraft,
  credentialNames,
  credentialsRequest,
  daemonRuleTip,
  enableNotifications,
  groupFingerprint,
  hasCA,
  environmentTrustWords,
  inspectionWords,
  resolverWords,
  displacedWords,
  rateWords,
  dnsGateWords,
  isolationLabel,
  LOG_FILTERS,
  type LogFilter,
  logKindWords,
  logTone,
  middleTruncate,
  notificationsSupported,
  notifyOptIn,
  parseDestination,
  personRules,
  pluginMayAsk,
  pluginStateTone,
  pluginStateWords,
  plain,
  recentLog,
  ruleDestination,
  ruleEnds,
  ruleFor,
  ruleHost,
  rulePorts,
  ruleRequest,
  ruleRequests,
  ruleWhy,
  setNotifyOptIn,
  splitList,
  SOURCE_LABEL,
  STATE_TONE,
  STATE_WORDS,
  viaLabel,
} from "../lib/egress";
import { activityHref } from "../lib/changes";
import { saveBlob } from "../lib/download";
import { toast } from "../lib/toasts";
import { PromptCard } from "./EgressPrompts";
import { PluginName } from "./PluginSource";
import { TrustCoverage } from "./TrustCoverage";
import { EnableDialog } from "./EnvPlugins";
import { count, plural } from "../lib/words";
import { ConfirmDialog, DialogFoot, ErrorNotice, Modal, ModalButton } from "./Modal";
import { Badge, EmptyLine, Loading, Notice, Time } from "./ui";

const LASTS = [
  { id: "always", label: "Until I remove it" },
  { id: "hour", label: "One hour", expires_in: 3600 },
  { id: "day", label: "One day", expires_in: 86400 },
  { id: "stop", label: "Until the machine stops" },
] as const;

/**
 * Whether an environment page has a Network tab: while the daemon's egress feature is on, or when a machine of the environment is
 * isolated. `ready` is false until the daemon has answered both questions (an answer that is an error counts: the feature is not there).
 */
export function useEgressShown(env: () => string) {
  const ov = useEgress();
  const q = useEnvEgress(env);
  const isolated = () => (q.data?.machines ?? []).filter((m) => m.isolation !== "none");
  return {
    ready: () => !ov.isPending && !q.isPending,
    shown: () => ov.data?.enabled === true || isolated().length > 0,
  };
}

/**
 * The Network tab of an environment page: how each machine is isolated and how it reaches the internet, the rules (those of the
 * Vagrantfile and those of people), the questions that gave up, the recent connections, and the opt-in for browser notifications.
 * Shown while the daemon's egress feature is on, or when a machine of the environment is isolated.
 */
export function EnvEgress(p: { env: string }) {
  const ov = useEgress();
  const q = useEnvEgress(() => p.env);
  const qc = useQueryClient();
  // The state stream says when rules change, but only when the overview differs; asking again after our own change does not wait for it.
  const refresh = () => void qc.invalidateQueries({ queryKey: keys.egressEnv(p.env) });
  const [forgetting, setForgetting] = createSignal(false);
  const isolated = () => (q.data?.machines ?? []).filter((m) => m.isolation !== "none");
  const { shown } = useEgressShown(() => p.env);
  const rules = () => q.data?.rules ?? [];
  const plugins = () => q.data?.plugins ?? [];
  const mine = createMemo(() => personRules(rules()));
  const gaveUp = () => (q.data?.pending ?? []).filter((x) => x.state === "expired");
  const proposed = () => rules().filter((r) => r.state === "proposed").length;
  const transparentBroken = () =>
    ov.data && ov.data.helper.state !== "ok" && isolated().some((m) => m.via === "transparent");

  return (
    <Show when={shown()}>
      <section id="egress" aria-labelledby="env-network" data-testid="env-network">
        <div class="section-head">
          <h2 id="env-network" class="group-title">
            Network access
          </h2>
          <Show when={q.data && (isolated().length > 0 || rules().length > 0 || plugins().length > 0)}>
            <ModalButton
              primary
              testid="net-add-open"
              label="Add a rule..."
              title="Add a rule"
              description={
                <p class="hint">
                  Allow or deny a destination for this environment's machines, or for one of them. A rule you add here
                  stays until you delete it, or for the time you choose.
                </p>
              }
            >
              {(done) => (
                <RuleForm
                  env={p.env}
                  machines={(q.data?.machines ?? []).map((m) => m.machine)}
                  plugins={q.data?.plugins ?? []}
                  onDone={done}
                />
              )}
            </ModalButton>
          </Show>
        </div>
        <div class="card">
          <div class="card-body stack">
            <Show when={q.isError}>
              <ErrorNotice error={q.error} />
            </Show>
            <Show
              when={q.data}
              fallback={
                <Show when={!q.isError}>
                  <Loading what="network" />
                </Show>
              }
            >
              <Show when={ov.data && !ov.data.enabled}>
                <Notice tone="warn" role="status">
                  Egress is turned off in the daemon's configuration (<code class="mono">egress.enabled</code>), so
                  these machines have no way out.
                </Notice>
              </Show>
              <Show when={transparentBroken()}>
                <Notice tone="warn" role="status">
                  The transparent way out is not available on this computer ({ov.data!.helper.state}
                  {ov.data!.helper.message ? `: ${plain(ov.data!.helper.message)}` : ""}
                  ). Machines that use it have no way out until that is fixed.
                </Notice>
              </Show>
              <Show
                when={isolated().length > 0}
                fallback={
                  <p class="muted" data-testid="net-none">
                    None of this environment's machines is isolated, so each has the host's network. Set{" "}
                    <code class="mono">isolation</code> in the Vagrantfile, or choose an isolated network when you
                    launch a machine from a box.
                  </p>
                }
              >
                <ul class="plain-list loose divided" aria-label="Machines and their way out">
                  <For each={isolated()}>
                    {(m) => (
                      <li class="stack tight" data-testid={`net-machine-${m.machine}`}>
                        <div class="row tight">
                          <strong class="mono">{m.machine}</strong>
                          <Badge tone={m.peer_network === "open" ? "warn" : "info"}>
                            {isolationLabel(m.isolation, m.peer_network)}
                          </Badge>
                          <Badge>{viaLabel(m)}</Badge>
                          <Badge tone={STATE_TONE[m.state]}>Egress: {STATE_WORDS[m.state]}</Badge>
                          <Show when={m.address}>
                            <span class="mono muted">{m.address}</span>
                          </Show>
                          <Show when={m.muted}>
                            <Badge tone="warn">Muted after repeated denials</Badge>
                            <button
                              type="button"
                              class="btn small"
                              onClick={() =>
                                void unmuteMachineEgress(p.env, m.machine)
                                  .then(() => {
                                    refresh();
                                    toast({
                                      kind: "success",
                                      text: `${m.machine} can ask again`,
                                    });
                                  })
                                  .catch((e) =>
                                    toast({
                                      kind: "error",
                                      text: describeError(e),
                                    }),
                                  )
                              }
                            >
                              Unmute
                            </button>
                          </Show>
                        </div>
                        <Show when={m.isolation === "peers" && m.peer_network}>
                          <p class="hint" data-testid="net-peers" data-level={m.peer_network}>
                            Peers' network: {m.peer_network}
                            <Show when={m.peer_network === "routed"}>
                              . No machine sees another's frames; the host routes between them with its firewall in the
                              way.
                            </Show>
                            <Show when={m.peer_network === "open"}>
                              . A machine here can pass for a peer or for the gateway and redirect the others' traffic
                              (not only their DNS).
                            </Show>
                          </p>
                        </Show>
                        <Show when={m.reason}>
                          <p class="hint" data-testid="net-reason">
                            {plain(m.reason)}
                          </p>
                        </Show>
                        <Show when={inspectionWords(m.inspection)}>
                          {(w) => (
                            <p class="hint" data-testid="net-inspection" data-state={m.inspection?.state}>
                              <Badge tone={w().tone}>{w().text}</Badge>
                              <Show when={m.inspection?.reason}> {plain(m.inspection!.reason)}</Show>
                              <Show when={m.inspection?.fingerprint}>
                                {" "}
                                <span class="mono" title={groupFingerprint(m.inspection!.fingerprint)}>
                                  CA {groupFingerprint(m.inspection!.fingerprint).split(":").slice(0, 6).join(":")}
                                  ...
                                </span>
                              </Show>
                            </p>
                          )}
                        </Show>
                        <Show when={environmentTrustWords(m.environment_trust)}>
                          {(w) => (
                            <p class="hint" data-testid="net-env-trust" data-state={m.environment_trust?.state}>
                              <Badge tone={w().tone}>{w().text}</Badge>
                              <Show when={m.environment_trust?.reason}> {plain(m.environment_trust!.reason)}</Show>
                              <Show when={m.environment_trust?.fingerprint}>
                                {" "}
                                <span class="mono" title={groupFingerprint(m.environment_trust!.fingerprint)}>
                                  CA{" "}
                                  {groupFingerprint(m.environment_trust!.fingerprint).split(":").slice(0, 6).join(":")}
                                  ...
                                </span>
                              </Show>
                            </p>
                          )}
                        </Show>
                        <Show when={resolverWords(m.resolver)}>
                          {(w) => (
                            <div class="hint" data-testid="net-resolver" data-state={m.resolver?.state}>
                              <p>
                                <Badge tone={w().tone}>{w().text}</Badge>
                                <Show when={m.resolver?.reason}> {plain(m.resolver!.reason)}</Show>
                                <Show when={m.resolver?.state === "ok"}>
                                  {" "}
                                  {m.resolver?.records ?? 0} name(s), pointed by {plain(m.resolver?.pointed ?? "?")}.
                                </Show>
                              </p>
                              <Show when={displacedWords(m.resolver)}>
                                {(d) => (
                                  <p class="muted" data-testid="net-resolver-displaced">
                                    {d()}
                                  </p>
                                )}
                              </Show>
                              <Show when={(m.resolver?.coverage ?? []).some((c) => c.state === "not_covered")}>
                                <ul class="plain-list">
                                  <For each={(m.resolver?.coverage ?? []).filter((c) => c.state === "not_covered")}>
                                    {(c) => (
                                      <li data-testid="net-resolver-coverage" data-state={c.state}>
                                        <span class="mono">{middleTruncate(plain(c.target), 60)}</span>
                                        <Show when={c.detail}>
                                          <span class="muted">: {middleTruncate(plain(c.detail), 120)}</span>
                                        </Show>
                                      </li>
                                    )}
                                  </For>
                                </ul>
                              </Show>
                            </div>
                          )}
                        </Show>
                        <TrustCoverage
                          coverage={m.inspection?.coverage ?? m.environment_trust?.coverage}
                          testid="net"
                        />
                        <Show when={m.bytes_per_second}>
                          {(b) => (
                            <p class="hint" data-testid="net-rate">
                              Speed limit: {rateWords(b())}, each way.
                            </p>
                          )}
                        </Show>
                        <For each={m.warnings ?? []}>{(w) => <p class="hint">{plain(w)}</p>}</For>
                        <p class="hint">
                          {m.counters.allowed} allowed, {m.counters.denied} denied, {m.counters.refused} refused
                          <Show when={m.counters.restricted + m.counters.limited + m.counters.failed > 0}>
                            , {m.counters.restricted} restricted, {m.counters.limited} limited, {m.counters.failed}{" "}
                            failed
                          </Show>
                        </p>
                      </li>
                    )}
                  </For>
                </ul>
              </Show>
              <Show when={isolated().length > 0 && ov.data}>
                {(o) => (
                  <p class="hint" data-testid="net-settings">
                    <Show
                      when={o().settings.bytes_per_second}
                      fallback={<>The daemon sets no speed limit of its own. </>}
                    >
                      {(b) => (
                        <>
                          The daemon limits every machine to {rateWords(b())}, each way; a machine's own limit can only
                          be lower.{" "}
                        </>
                      )}
                    </Show>
                    {dnsGateWords(o().settings.dns_gate)}
                  </p>
                )}
              </Show>
              <Notifications />
            </Show>
          </div>
        </div>

        <Show when={gaveUp().length > 0}>
          <h3 class="section-title">Requests that gave up waiting</h3>
          <div class="stack" data-testid="net-gave-up">
            <For each={gaveUp()}>
              {(x) => (
                <div class="card card-body">
                  <PromptCard pending={x} onceSeconds={ov.data?.settings.once_seconds ?? 300} gaveUp />
                </div>
              )}
            </For>
          </div>
          <p class="hint">
            The connection ended when nobody answered. An answer now makes the rule for the machine's next try.
          </p>
        </Show>

        <Show when={plugins().length > 0}>
          <h3 class="section-title" id="net-plugins-title">
            Plugins
          </h3>
          <div class="card" data-testid="net-plugins">
            <ul class="plain-list loose divided card-body" aria-labelledby="net-plugins-title">
              <For each={plugins()}>{(pl) => <PluginRow pl={pl} />}</For>
            </ul>
          </div>
          <p class="hint">
            A plugin has no network of its own: it reaches only what its manifest asks for and a person allowed. Its
            rules are below, marked with the plugin.
          </p>
        </Show>

        <Show when={q.data && (isolated().length > 0 || rules().length > 0 || plugins().length > 0)}>
          <h3 class="section-title">Rules</h3>
          <div class="card table-wrap" data-testid="net-rules">
            <Show
              when={rules().length > 0}
              fallback={<EmptyLine card>No rules yet. Everything a machine asks for is asked about.</EmptyLine>}
            >
              <table class="t act-end">
                <caption class="sr-only">Egress rules of {p.env}</caption>
                <thead>
                  <tr>
                    <th scope="col">Source</th>
                    <th scope="col">Rule</th>
                    <th scope="col" class="hide-md">
                      For
                    </th>
                    <th scope="col">Destination</th>
                    <th scope="col" class="hide-sm">
                      Protocol, ports
                    </th>
                    <th scope="col" class="hide-sm">
                      Hits
                    </th>
                    <th scope="col" class="hide-sm">
                      Last used
                    </th>
                    <th scope="col" class="hide-sm">
                      Ends
                    </th>
                    <th scope="col">
                      <span class="sr-only">Edit or remove</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  <For each={rules()}>
                    {(r) => (
                      <RuleRow
                        env={p.env}
                        r={r}
                        machines={(q.data?.machines ?? []).map((m) => m.machine)}
                        plugins={plugins()}
                      />
                    )}
                  </For>
                </tbody>
              </table>
            </Show>
            <div class="card-foot ruled">
              <span class="row-inline">
                <Show when={proposed() > 0}>
                  <button
                    type="button"
                    class="btn small"
                    onClick={() =>
                      void adoptEgressRules(p.env)
                        .then((r) => {
                          refresh();
                          toast({
                            kind: "success",
                            text: `${r.adopted} rules adopted`,
                          });
                        })
                        .catch((e) => toast({ kind: "error", text: describeError(e) }))
                    }
                  >
                    Adopt the Vagrantfile's {proposed()} proposed {plural(proposed(), "rule")}
                  </button>
                </Show>
              </span>
              <button
                type="button"
                class="btn small danger"
                disabled={mine().length === 0}
                onClick={() => setForgetting(true)}
              >
                Forget my rules
              </button>
            </div>
          </div>

          <Show when={hasCA(q.data?.ca)}>
            {(_) => (
              <CASection
                env={p.env}
                ca={q.data!.ca!}
                serveCached={q.data?.inspection?.serve_cached_leaves ?? true}
                authority={q.data?.authority}
              />
            )}
          </Show>

          <h3 class="section-title">Recent connections</h3>
          <RecentLog env={p.env} />
          <p class="hint" data-testid="net-changes-link">
            <A href={activityHref({ env: p.env, kind: "egress-rule" })}>Changes to these rules</A> are in Activity.
          </p>
        </Show>

        <ConfirmDialog
          open={forgetting()}
          onClose={() => setForgetting(false)}
          title={`Forget your rules of ${p.env}?`}
          confirmLabel="Forget my rules"
          busyWord="Forgetting..."
          danger
          onConfirm={async () => {
            const r = await forgetEgressRules(p.env);
            refresh();
            toast({
              kind: "success",
              text: `${count(r.forgotten, "rule")} of ${p.env} forgotten`,
            });
          }}
        >
          This removes the {count(mine().length, "rule")} that people made (allow once, allow always, deny always, and
          those added here), with the values of any headers they add. The Vagrantfile's rules and the daemon's stay.
          Open connections go on; what was allowed is asked about again.
        </ConfirmDialog>
      </section>
    </Show>
  );
}

/** One plugin of the environment: how it reaches out, what it may ask for, and what it did. */
function PluginRow(p: { pl: EgressPlugin }) {
  const pl = () => p.pl;
  return (
    <li class="stack tight" data-testid={`net-plugin-${pl().plugin}`} data-state={pl().state}>
      <div class="row tight">
        <strong>
          <PluginName env={pl().environment} name={pl().plugin} kind={pl().kind} />
        </strong>
        <Badge tone={pluginStateTone(pl().state)} data-testid="net-plugin-state">
          Egress: {pluginStateWords(pl().state)}
        </Badge>
        <Badge>via proxy</Badge>
        <Show when={pl().muted}>
          <Badge tone="warn">Muted after repeated denials</Badge>
        </Show>
      </div>
      <Show when={pl().reason}>
        <p class="hint" data-testid="net-plugin-reason">
          {plain(pl().reason)}
        </p>
      </Show>
      <p class="hint" data-testid="net-plugin-declared">
        May ask for: <span class="mono">{pluginMayAsk(pl())}</span>
      </p>
      <Show when={pl().bytes_per_second}>
        {(b) => (
          <p class="hint" data-testid="net-plugin-rate">
            Speed limit: {rateWords(b())}, each way.
          </p>
        )}
      </Show>
      <p class="hint" data-testid="net-plugin-counters">
        {pl().counters.allowed} allowed, {pl().counters.denied} denied, {pl().counters.refused} refused
        <Show when={pl().counters.restricted + pl().counters.limited + pl().counters.failed > 0}>
          , {pl().counters.restricted} restricted, {pl().counters.limited} limited, {pl().counters.failed} failed
        </Show>
      </p>
    </li>
  );
}

function RuleRow(p: { env: string; r: EgressRule; machines: string[]; plugins: EgressPlugin[] }) {
  const [busy, setBusy] = createSignal(false);
  const [editing, setEditing] = createSignal(false);
  const ends = () => ruleEnds(p.r);
  const why = () => ruleWhy(p.r);
  const requests = () => ruleRequests(p.r);
  const headers = () => credentialNames(p.r);
  const who = () => ruleFor(p.r);
  const qc = useQueryClient();
  async function remove() {
    setBusy(true);
    try {
      if (p.r.plugin) await deletePluginEgressRule(p.env, p.r.plugin, p.r.id);
      else await deleteEgressRule(p.env, p.r.id);
      // The row goes now, here and without the stream's help (it tells only when the daemon's overview changes).
      void qc.invalidateQueries({ queryKey: keys.egressEnv(p.env) });
      toast({
        kind: "success",
        text: `Rule for ${middleTruncate(ruleHost(p.r), 40)} removed`,
      });
    } catch (e) {
      toast({ kind: "error", text: describeError(e) });
    } finally {
      setBusy(false);
    }
  }
  return (
    <tr data-testid="net-rule" data-source={p.r.source} data-state={p.r.state ?? "active"} data-for={who().kind}>
      <td>
        <Badge title={p.r.source === "daemon" ? daemonRuleTip(p.r) : undefined}>{SOURCE_LABEL[p.r.source]}</Badge>
      </td>
      <td>
        <Badge tone={p.r.action === "allow" ? "ok" : "bad"}>{p.r.action === "allow" ? "Allow" : "Deny"}</Badge>
      </td>
      <td class="hide-md net-rule-for" data-testid="net-rule-for">
        <Show when={who().kind !== "environment"} fallback={<span class="muted">environment</span>}>
          <Show
            when={who().kind === "plugin"}
            fallback={
              <span class="mono" title={who().name}>
                {middleTruncate(who().name ?? "", 30)}
              </span>
            }
          >
            <PluginName env={p.env} name={p.r.plugin ?? ""} /> <Badge tone="info">plugin</Badge>
          </Show>
        </Show>
      </td>
      <td class="net-rule-dest">
        <span class="mono" title={ruleHost(p.r)}>
          {middleTruncate(ruleHost(p.r), 60)}
        </span>
        <Show when={p.r.machine}>
          <span class="muted"> only {plain(p.r.machine)}</span>
        </Show>
        <Show when={p.r.plugin}>
          {/* The For column gives way on a narrow screen: the destination says it then. */}
          <div class="hint show-md" data-testid="net-rule-for-sm">
            For the plugin <span class="mono">{plain(p.r.plugin)}</span>
          </div>
        </Show>
        <Show when={p.r.once}>
          <span class="muted"> once</span>
        </Show>
        <Show when={p.r.inspect}>
          <div class="hint" data-testid="net-rule-inspect">
            <Badge tone="info">Inspects HTTPS</Badge> The host reads each request inside the encryption.
          </div>
        </Show>
        <Show when={p.r.client_cert}>
          <div class="hint" data-testid="net-rule-client-cert">
            Presents the client certificate <span class="mono">{plain(p.r.client_cert)}</span>
            <Show when={p.r.client_cert_missing}>
              {" "}
              <Badge tone="warn">Not imported</Badge> Connections to this name are refused until it is imported.
            </Show>
          </div>
        </Show>
        <Show when={requests()}>
          <div class="hint mono" data-testid="net-rule-requests">
            {requests()}
          </div>
        </Show>
        <Show when={headers().length > 0}>
          <div class="hint" data-testid="net-rule-headers">
            Adds{" "}
            <For each={headers()}>
              {(h, i) => (
                <>
                  <Show when={i() > 0}>, </Show>
                  <span class="mono">{h}</span>
                </>
              )}
            </For>{" "}
            <Badge tone="ok">set</Badge> The value is kept by the daemon and never shown.
          </div>
        </Show>
        <Show when={why()}>
          <div class="hint" data-testid="net-rule-why">
            {why()}
          </div>
        </Show>
      </td>
      <td class="hide-sm mono">{rulePorts(p.r)}</td>
      <td class="hide-sm">{p.r.hits}</td>
      <td class="hide-sm">
        <Show when={p.r.last_hit} fallback={<span class="muted">never</span>}>
          <Time iso={p.r.last_hit!} />
        </Show>
      </td>
      <td class="hide-sm">
        <Show when={ends().iso} fallback={<span class="muted">{ends().text ?? "no end"}</span>}>
          <Time iso={ends().iso!} />
        </Show>
      </td>
      <td>
        <Show when={p.r.source === "daemon"}>
          <span class="muted wrap" data-testid="net-rule-daemon" title={daemonRuleTip(p.r)}>
            {daemonRuleTip(p.r)}
          </span>
        </Show>
        <Show
          when={p.r.source === "person"}
          fallback={
            <Show when={p.r.source === "spec"}>
              <span class="muted wrap">Edit the Vagrantfile</span>
            </Show>
          }
        >
          <span class="row-inline">
            <button
              type="button"
              class="btn small"
              disabled={busy()}
              aria-label={`Edit the rule for ${ruleHost(p.r)}`}
              onClick={() => setEditing(true)}
            >
              Edit
            </button>
            <button
              type="button"
              class="btn small danger"
              disabled={busy()}
              aria-label={`Delete the rule for ${ruleHost(p.r)}`}
              onClick={() => void remove()}
            >
              Delete
            </button>
          </span>
          <Show when={editing()}>
            <Modal
              open
              onClose={() => setEditing(false)}
              title={`Edit the rule for ${middleTruncate(ruleHost(p.r), 40)}`}
              description={
                <p class="hint">
                  The rule is replaced by what you save. The values of headers are never shown: leave one alone to keep
                  it.
                </p>
              }
            >
              <RuleForm
                env={p.env}
                machines={p.machines}
                plugins={p.plugins}
                rule={p.r}
                onDone={() => setEditing(false)}
              />
            </Modal>
          </Show>
        </Show>
      </td>
    </tr>
  );
}

const LASTS_EDIT = [
  { id: "keep", label: "As it is" },
  { id: "hour", label: "One hour from now", expires_in: 3600 },
  { id: "day", label: "One day from now", expires_in: 86400 },
  { id: "stop", label: "Until the machine stops" },
] as const;

type LastsId = (typeof LASTS)[number]["id"] | (typeof LASTS_EDIT)[number]["id"];

/**
 * The form of a rule: to add one or to edit one (each in a dialog, whose content is made when it opens and dropped when it closes,
 * so what was typed, header values included, is gone with it, saved or not; the destination is
 * `[tcp://|udp://|any://]pattern[:port[,port]|:*]`, `:*` for any port). The options (HTTPS inspection, the requests the
 * rule lets through, the headers the host adds) are in a disclosure. The values of headers are write-only: they are typed into
 * password boxes, sent in the one request that sets them, and cleared from this form when the request has been sent. Nothing shows a
 * value back (the daemon returns none), logs it, or keeps it in the query cache or the browser's storage.
 */
/** The value of the For choice that names a plugin (a machine's name has no colon). */
const PLUGIN_PREFIX = "plugin:";

function RuleForm(p: {
  env: string;
  machines: string[];
  plugins?: EgressPlugin[];
  rule?: EgressRule;
  onDone?: () => void;
}) {
  const qc = useQueryClient();
  const editing = () => p.rule !== undefined;
  const [action, setAction] = createSignal<"allow" | "deny">(p.rule?.action ?? "allow");
  const [dest, setDest] = createSignal(p.rule ? ruleDestination(p.rule) : "");
  // "" every machine, a machine's name, or `plugin:NAME`. A rule keeps its subject when it is edited (the route of a plugin's rules is its own).
  const [machine, setMachine] = createSignal<string>(
    p.rule?.plugin ? `${PLUGIN_PREFIX}${p.rule.plugin}` : (p.rule?.machine ?? ""),
  );
  const forPlugin = () => (machine().startsWith(PLUGIN_PREFIX) ? machine().slice(PLUGIN_PREFIX.length) : undefined);
  const pluginInfo = () => (p.plugins ?? []).find((x) => x.plugin === forPlugin());
  const pluginChoices = () => (p.plugins ?? []).filter((x) => !p.rule || x.plugin === p.rule.plugin);
  const [lasts, setLasts] = createSignal<LastsId>(p.rule ? "keep" : "always");
  const [inspect, setInspect] = createSignal(p.rule?.inspect ?? false);
  const [clientCert, setClientCert] = createSignal(p.rule?.client_cert ?? "");
  const [methods, setMethods] = createSignal((p.rule?.methods ?? []).join(", "));
  const [paths, setPaths] = createSignal((p.rule?.path_prefixes ?? []).join(", "));
  const [drafts, setDrafts] = createSignal<CredentialDraft[]>(
    (p.rule?.credentials ?? []).map((c) => ({
      header: c.header,
      existing: true,
      value: "",
      clear: false,
    })),
  );
  const [replacing, setReplacing] = createSignal<ReadonlySet<number>>(new Set());
  const [local, setLocal] = createSignal<{ field: string; reason: string }>();
  const [error, setError] = createSignal<unknown>();
  const [busy, setBusy] = createSignal(false);
  // The offer at the refusal of a rule that inspects while the certificate manager is off: the plugin's own dialog (its manifest, accepted by the person).
  const plugins = useEnvPlugins(() => p.env);
  const certsPlugin = () => plugins.data?.find((x) => x.name === "certs" && !x.enabled);
  const [enabling, setEnabling] = createSignal(false);
  const atDest = () =>
    (local()?.field === "dest" ? local()!.reason : undefined) ??
    fieldError(error(), "/host") ??
    fieldError(error(), "/proto") ??
    firstField(error(), /^\/ports/);
  const at = (field: string, ...pointers: string[]) =>
    (local()?.field === field ? local()!.reason : undefined) ??
    pointers.map((x) => firstField(error(), new RegExp(`^${x}`))).find(Boolean);
  const atInspect = () => at("inspect", "/inspect", "/ech");
  const atClientCert = () => at("client_cert", "/client_cert");
  const atMethods = () => at("methods", "/methods");
  const atPaths = () => at("paths", "/path_prefixes");
  const atHeaders = () => at("credentials", "/credentials");
  const elsewhere = () => {
    const e = error();
    return e instanceof ApiError &&
      e.fields.length > 0 &&
      e.fields.every((f) =>
        /^\/(host|proto|ports|inspect|ech|methods|path_prefixes|credentials|client_cert)/.test(f.pointer),
      )
      ? undefined
      : e;
  };
  const id = (s: string) => `${editing() ? "net-edit" : "net-add"}-${s}`;
  const opts = () => (editing() ? LASTS_EDIT : LASTS);
  const hasOptions = () =>
    inspect() ||
    methods() !== "" ||
    paths() !== "" ||
    drafts().length > 0 ||
    (p.rule?.inspect ?? false) ||
    (p.rule?.client_cert ?? "") !== "";

  const setDraft = (i: number, over: Partial<CredentialDraft>) =>
    setDrafts((l) => l.map((d, j) => (j === i ? { ...d, ...over } : d)));
  /** Whatever was typed as a value goes: this runs when the request has been sent, whatever the answer. */
  const wipeValues = () => {
    setDrafts((l) => l.map((d) => ({ ...d, value: "" })));
    setReplacing(new Set<number>());
  };

  async function submit(e: Event) {
    e.preventDefault();
    setError(undefined);
    const r = parseDestination(dest());
    if (!r.ok) return setLocal({ field: "dest", reason: r.error });
    const ms = splitList(methods()).map((m) => m.toUpperCase());
    const ps = splitList(paths());
    const bad = checkRuleOptions({
      action: action(),
      inspect: inspect(),
      methods: ms,
      paths: ps,
    });
    if (bad) return setLocal({ field: bad.field, reason: bad.reason });
    const live = drafts().filter((d) => !d.clear);
    if (!inspect() && live.length > 0)
      return setLocal({
        field: "credentials",
        reason: "The host adds a header only inside inspected HTTPS. Turn on Look inside HTTPS, or remove the headers.",
      });
    const badDraft = checkCredentialDrafts(drafts());
    if (badDraft) return setLocal({ field: "credentials", reason: badDraft.reason });
    setLocal(undefined);
    const l = opts().find((x) => x.id === lasts())!;
    const kept: Partial<EgressRuleRequest> = p.rule ? ruleRequest(p.rule) : {};
    const body: EgressRuleRequest = {
      action: action(),
      ...r.rule,
      // What the form has no box for stays as the rule has it.
      ...(kept.protocol ? { protocol: kept.protocol } : {}),
      ...(kept.ech ? { ech: kept.ech } : {}),
      ...(kept.during ? { during: kept.during } : {}),
      ...(machine() && !forPlugin() ? { machine: machine() } : {}),
      ...(inspect() ? { inspect: true } : {}),
      ...(inspect() && clientCert() ? { client_cert: clientCert() } : {}),
      ...(ms.length ? { methods: ms } : {}),
      ...(ps.length ? { path_prefixes: ps } : {}),
      ...("expires_in" in l ? { expires_in: l.expires_in } : {}),
      ...(l.id === "stop" || (l.id === "keep" && p.rule?.until_stop) ? { until_stop: true } : {}),
    };
    const creds = credentialsRequest(drafts());
    if (creds !== undefined) body.credentials = creds;
    setBusy(true);
    try {
      const pl = forPlugin();
      if (p.rule && pl) await updatePluginEgressRule(p.env, pl, p.rule.id, body);
      else if (p.rule) await updateEgressRule(p.env, p.rule.id, body);
      else if (pl) await addPluginEgressRule(p.env, pl, body);
      else await addEgressRule(p.env, body);
      void qc.invalidateQueries({ queryKey: keys.egressEnv(p.env) });
      toast({
        kind: "success",
        text: `${editing() ? "Rule changed" : action() === "allow" ? "Allowed" : "Denied"}: ${middleTruncate(r.rule.host, 40)}`,
      });
      p.onDone?.();
    } catch (err) {
      setError(err);
    } finally {
      wipeValues();
      setBusy(false);
    }
  }

  return (
    <form
      class="stack"
      onSubmit={submit}
      noValidate
      aria-label={editing() ? "Edit the rule" : "Add a rule"}
      data-testid={editing() ? "net-edit" : "net-add"}
    >
      <div class="net-add">
        <div class="field net-dest">
          <label for={id("dest")}>Destination</label>
          <input
            id={id("dest")}
            class="input mono"
            autocomplete="off"
            spellcheck={false}
            placeholder="**.ubuntu.com:443"
            value={dest()}
            aria-invalid={atDest() ? "true" : undefined}
            aria-describedby={atDest() ? id("dest-error") : id("dest-hint")}
            onInput={(e) => {
              setDest(e.currentTarget.value);
              setLocal(undefined);
            }}
          />
          <Show
            when={atDest()}
            fallback={
              <span id={id("dest-hint")} class="hint">
                A name, <code class="mono">*.name</code> (one label under it), <code class="mono">**.name</code> (any
                name under it), an address, a CIDR or <code class="mono">*</code>, with ports after a colon:{" "}
                <code class="mono">archive.ubuntu.com:80,443</code>, or <code class="mono">:*</code> for any port. Start
                with <code class="mono">udp://</code> for UDP.
              </span>
            }
          >
            <span id={id("dest-error")} class="field-error">
              {atDest()}
            </span>
          </Show>
        </div>
        <div class="field">
          <label for={id("action")}>Rule</label>
          <select
            id={id("action")}
            class="select"
            value={action()}
            onChange={(e) => setAction(e.currentTarget.value as "allow" | "deny")}
          >
            <option value="allow">Allow</option>
            <option value="deny">Deny</option>
          </select>
        </div>
        <div class="field">
          <label for={id("machine")}>For</label>
          <select
            id={id("machine")}
            class="select"
            value={machine()}
            disabled={!!p.rule?.plugin}
            onChange={(e) => (setMachine(e.currentTarget.value), setError(undefined))}
          >
            <Show when={!p.rule?.plugin}>
              <option value="">Every machine</option>
              <For each={p.machines}>{(m) => <option value={m}>{m} only</option>}</For>
            </Show>
            <For each={pluginChoices()}>
              {(x) => <option value={`${PLUGIN_PREFIX}${x.plugin}`}>{plain(x.plugin)} (plugin) only</option>}
            </For>
          </select>
          <Show when={pluginInfo()}>
            {(x) => (
              <span class="hint" data-testid={id("for-hint")}>
                The plugin may ask for <span class="mono">{pluginMayAsk(x())}</span>. An allow rule for another
                destination is refused.
              </span>
            )}
          </Show>
        </div>
        <div class="field">
          <label for={id("lasts")}>Lasts</label>
          <select
            id={id("lasts")}
            class="select"
            value={lasts()}
            onChange={(e) => setLasts(e.currentTarget.value as LastsId)}
          >
            <For each={opts()}>{(l) => <option value={l.id}>{l.label}</option>}</For>
          </select>
        </div>
      </div>
      <details class="disclosure" open={editing() && hasOptions()} data-testid={id("options")}>
        <summary>Look inside HTTPS, limit requests, add a header</summary>
        <div class="stack">
          <label class="check">
            <input
              id={id("inspect")}
              type="checkbox"
              checked={inspect()}
              aria-describedby={id("inspect-hint")}
              onChange={(e) => {
                setInspect(e.currentTarget.checked);
                setLocal(undefined);
              }}
            />
            <span>Look inside HTTPS</span>
          </label>
          <span id={id("inspect-hint")} class="hint">
            The host ends the encryption with this environment's own certificate authority, reads each request, and
            makes its own encrypted connection to the real server. The machines of the environment get the authority in
            their trust store. A program that carries its own list of trusted authorities will refuse the connection.
          </span>
          <Show when={atInspect()}>
            <span class="field-error" data-testid={id("inspect-error")}>
              {atInspect()}
            </span>
          </Show>
          <Show when={fieldCode(error(), "/inspect") === "plugin_off"}>
            <span class="hint" data-testid={id("inspect-off")}>
              <Show
                when={certsPlugin()}
                fallback={
                  <>
                    <A
                      href={`/environments/${encodeURIComponent(p.env)}/plugins`}
                      data-testid={id("inspect-enable")}
                      onClick={() => p.onDone?.()}
                    >
                      Turn on the certs plugin
                    </A>{" "}
                    of this environment, then add the rule again.
                  </>
                }
              >
                {(pl) => (
                  <>
                    <button
                      type="button"
                      class="btn small"
                      data-testid={id("inspect-enable")}
                      onClick={() => setEnabling(true)}
                    >
                      Turn on certs
                    </button>{" "}
                    Looking inside HTTPS needs the certificate manager. You read what it requires and accept it first,
                    and turning it on adds no rule: add this one again afterwards.
                    <EnableDialog
                      env={p.env}
                      plugin={pl()}
                      open={enabling()}
                      onClose={() => setEnabling(false)}
                      onEnabled={() => setError(undefined)}
                    />
                  </>
                )}
              </Show>
            </span>
          </Show>
          <Show when={inspect()}>
            <ClientCertPicker
              id={id("client-cert")}
              env={p.env}
              value={clientCert()}
              error={atClientCert()}
              onChange={(v) => (setClientCert(v), setLocal(undefined))}
            />
          </Show>
          <div class="net-opt-grid">
            <div class="field">
              <label for={id("methods")}>Methods</label>
              <input
                id={id("methods")}
                class="input mono"
                autocomplete="off"
                spellcheck={false}
                placeholder="GET, HEAD"
                value={methods()}
                aria-invalid={atMethods() ? "true" : undefined}
                onInput={(e) => (setMethods(e.currentTarget.value), setLocal(undefined))}
              />
            </div>
            <div class="field">
              <label for={id("paths")}>Paths</label>
              <input
                id={id("paths")}
                class="input mono"
                autocomplete="off"
                spellcheck={false}
                placeholder="/v2/, /acme/"
                value={paths()}
                aria-invalid={atPaths() ? "true" : undefined}
                onInput={(e) => (setPaths(e.currentTarget.value), setLocal(undefined))}
              />
            </div>
          </div>
          <span class="hint">
            Leave methods and paths empty to let every request through. They need Look inside HTTPS, or a rule for plain
            HTTP (port 80).
          </span>
          <Show when={atMethods()}>
            <span class="field-error">{atMethods()}</span>
          </Show>
          <Show when={atPaths()}>
            <span class="field-error">{atPaths()}</span>
          </Show>
          <fieldset class="net-creds" aria-describedby={id("creds-hint")}>
            <legend>Headers the host adds</legend>
            <span id={id("creds-hint")} class="hint">
              For example <code class="mono">Authorization</code> with a token, so that the machine can use a private
              service without ever seeing the token. The value is kept by the daemon, never shown here again, and added
              only to requests for this rule's name. Needs Look inside HTTPS.
            </span>
            <ul class="plain-list mid divided">
              <For each={drafts()}>
                {(d, i) => (
                  <li class="row row-end loose" data-testid="net-cred" data-existing={d.existing ? "" : undefined}>
                    <Show
                      when={d.existing}
                      fallback={
                        <>
                          <div class="field">
                            <label for={id(`cred-name-${i()}`)}>Header</label>
                            <input
                              id={id(`cred-name-${i()}`)}
                              class="input mono"
                              autocomplete="off"
                              spellcheck={false}
                              placeholder="Authorization"
                              value={d.header}
                              onInput={(e) => (
                                setDraft(i(), {
                                  header: e.currentTarget.value,
                                }),
                                setLocal(undefined)
                              )}
                            />
                          </div>
                          <ValueBox
                            id={id(`cred-value-${i()}`)}
                            label="Value"
                            value={d.value}
                            onInput={(v) => (setDraft(i(), { value: v }), setLocal(undefined))}
                          />
                          <button
                            type="button"
                            class="btn small"
                            onClick={() => setDrafts((l) => l.filter((_, j) => j !== i()))}
                          >
                            Remove {d.header || "this header"}
                          </button>
                        </>
                      }
                    >
                      <strong class="mono">{plain(d.header)}</strong>
                      <Show when={!d.clear} fallback={<Badge tone="warn">Will be removed</Badge>}>
                        <Badge tone="ok">set</Badge>
                      </Show>
                      <Show when={replacing().has(i()) && !d.clear}>
                        <ValueBox
                          id={id(`cred-value-${i()}`)}
                          label={`New value for ${plain(d.header)}`}
                          value={d.value}
                          onInput={(v) => (setDraft(i(), { value: v }), setLocal(undefined))}
                        />
                      </Show>
                      <span class="row-inline">
                        <Show when={!d.clear}>
                          <button
                            type="button"
                            class="btn small"
                            aria-pressed={replacing().has(i())}
                            onClick={() => {
                              const s = new Set(replacing());
                              if (s.has(i())) {
                                s.delete(i());
                                setDraft(i(), { value: "" });
                              } else s.add(i());
                              setReplacing(s);
                            }}
                          >
                            {replacing().has(i()) ? "Keep the value" : "Replace"}
                            <span class="sr-only"> of {plain(d.header)}</span>
                          </button>
                        </Show>
                        <button
                          type="button"
                          class="btn small danger"
                          aria-pressed={d.clear}
                          onClick={() => setDraft(i(), { clear: !d.clear, value: "" })}
                        >
                          {d.clear ? "Undo" : "Clear"}
                          <span class="sr-only"> {plain(d.header)}</span>
                        </button>
                      </span>
                    </Show>
                  </li>
                )}
              </For>
            </ul>
            <button
              type="button"
              class="btn small"
              disabled={!inspect() || drafts().filter((d) => !d.clear).length >= 8}
              onClick={() => setDrafts((l) => [...l, { header: "", existing: false, value: "", clear: false }])}
            >
              Add a header
            </button>
            <Show when={atHeaders()}>
              <span class="field-error" role="alert">
                {atHeaders()}
              </span>
            </Show>
          </fieldset>
        </div>
      </details>
      <Show when={elsewhere()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <Show when={error() && drafts().some((d) => d.header)}>
        <span class="hint" role="status">
          Values typed for headers are cleared from this form once the request is sent: type them again to retry.
        </span>
      </Show>
      <DialogFoot
        onCancel={() => p.onDone?.()}
        submit={editing() ? "Save" : "Add rule"}
        busyWord={editing() ? "Saving..." : "Adding..."}
        busy={busy()}
      />
    </form>
  );
}

/**
 * The client certificate a rule that looks inside HTTPS presents when the server asks for one: one of the environment's imported certificates
 * (Certificates in this tab), or none. A name the daemon does not hold (a Vagrantfile may name one before it is imported) is kept in the list
 * and marked, so that opening the rule does not drop it.
 */
function ClientCertPicker(p: {
  id: string;
  env: string;
  value: string;
  error?: string;
  onChange: (v: string) => void;
}) {
  const q = useCerts(() => p.env);
  const names = () => (q.data?.client_certs ?? []).map((c) => c.name);
  const missing = () => p.value !== "" && q.data !== undefined && !names().includes(p.value);
  return (
    <div class="field">
      <label for={p.id}>Client certificate</label>
      <select
        id={p.id}
        class="select"
        value={p.value}
        aria-invalid={p.error ? "true" : undefined}
        aria-describedby={`${p.id}-msg`}
        onChange={(e) => p.onChange(e.currentTarget.value)}
      >
        <option value="" selected={p.value === ""}>
          None
        </option>
        <For each={names()}>
          {(n) => (
            <option value={n} selected={p.value === n}>
              {n}
            </option>
          )}
        </For>
        <Show when={missing()}>
          <option value={p.value} selected>
            {p.value} (not imported)
          </option>
        </Show>
      </select>
      <span id={`${p.id}-msg`} class={p.error ? "field-error" : "hint"}>
        {p.error ??
          (names().length === 0 && !missing()
            ? "None is imported yet: import one under Certificates in this tab. The host presents it only to a server that asks for one."
            : "The host presents it only when the server asks for a certificate, and only for this rule's requests.")}
      </span>
    </div>
  );
}

/** A box for a secret: a password box, which the browser does not offer to remember, and whose text a person can't read over a shoulder. */
function ValueBox(p: { id: string; label: string; value: string; onInput: (v: string) => void }) {
  return (
    <div class="field">
      <label for={p.id}>{p.label}</label>
      <input
        id={p.id}
        class="input mono"
        type="password"
        autocomplete="new-password"
        spellcheck={false}
        autocapitalize="off"
        data-lpignore="true"
        data-1p-ignore="true"
        data-secret=""
        value={p.value}
        onInput={(e) => p.onInput(e.currentTarget.value)}
      />
    </div>
  );
}

/** The environment's certificate authority for HTTPS inspection: its fingerprint, the public certificate to download, and a new one on request. */
function CASection(p: { env: string; ca: EgressCA; serveCached: boolean; authority?: EgressAuthority }) {
  const qc = useQueryClient();
  const [rotating, setRotating] = createSignal(false);
  const [savingCache, setSavingCache] = createSignal(false);
  async function setServeCached(on: boolean) {
    setSavingCache(true);
    try {
      await setEgressInspection(p.env, on);
      void qc.invalidateQueries({ queryKey: keys.egressEnv(p.env) });
      toast({
        kind: "success",
        text: on
          ? `${p.env}: names with a certificate the host holds are carried while the certificate manager is not running`
          : `${p.env}: every inspected connection is refused while the certificate manager is not running`,
      });
    } catch (e) {
      toast({ kind: "error", text: describeError(e) });
    } finally {
      setSavingCache(false);
    }
  }
  const fp = () => groupFingerprint(p.ca.fingerprint);
  function download() {
    saveBlob(caFileName(p.env), p.ca.certificate ?? "", "application/x-pem-file");
  }
  return (
    <>
      <h3 class="section-title">HTTPS inspection</h3>
      <div class="card card-body stack" data-testid="net-ca">
        <p>
          Rules that look inside HTTPS use this environment's own certificate authority. Its private key stays in the
          daemon; only the certificate is shown here.{" "}
          <Show when={!p.ca.in_use}>No rule of the environment inspects HTTPS now, so no machine trusts it.</Show>
        </p>
        <dl class="kv" aria-label="The certificate authority">
          <dt>Fingerprint (SHA-256)</dt>
          <dd class="mono net-fp" data-testid="net-ca-fingerprint">
            {fp()}
          </dd>
          <Show when={p.ca.subject}>
            <dt>Subject</dt>
            <dd class="mono">{plain(p.ca.subject)}</dd>
          </Show>
          <Show when={p.ca.not_after}>
            <dt>Valid until</dt>
            <dd>
              <Time iso={p.ca.not_after!} />
            </dd>
          </Show>
        </dl>
        <div class="row-inline">
          <button type="button" class="btn small" onClick={download} disabled={!p.ca.certificate}>
            Download certificate (PEM)
          </button>
          <button type="button" class="btn small danger" onClick={() => setRotating(true)}>
            Make a new one
          </button>
        </div>
        <span class="hint">
          Download it for a program that carries its own list of trusted authorities, and add it there. It is public.
        </span>
        <label class="check" data-testid="net-serve-cached">
          <input
            type="checkbox"
            checked={p.serveCached}
            disabled={savingCache()}
            aria-describedby="net-serve-cached-hint"
            onChange={(e) => void setServeCached(e.currentTarget.checked)}
          />
          <span>Keep inspecting names the host has a certificate for while the certificate manager is not running</span>
        </label>
        <span id="net-serve-cached-hint" class="hint" data-testid="net-serve-cached-hint">
          <Show
            when={p.serveCached}
            fallback={<>Strict: while the certificate manager is not running, every inspected connection is refused.</>}
          >
            While it is not running, names visited before keep working with the certificate the host made for them (it
            makes none anew, and never shows one past its validity); other names are refused.
          </Show>
          <Show when={p.authority && !p.authority.ready}>
            {" "}
            <span data-testid="net-serve-cached-now">
              {p.authority!.serving_cached
                ? "It is not running now, and the cache is serving."
                : "It is not running now, and every inspected connection is refused."}
            </span>
          </Show>
        </span>
      </div>
      <ConfirmDialog
        open={rotating()}
        onClose={() => setRotating(false)}
        title={`Make a new certificate authority for ${p.env}?`}
        confirmLabel="Make a new one"
        busyWord="Making..."
        danger
        onConfirm={async () => {
          await rotateEgressCA(p.env);
          void qc.invalidateQueries({ queryKey: keys.egressEnv(p.env) });
          toast({
            kind: "success",
            text: `A new certificate authority was made for ${p.env}`,
          });
        }}
      >
        A new key and certificate replace the old ones, and the agents put the new one in the machines that trust it and
        take the old one out. A program that was given the old certificate by hand (one that has its own list of trusted
        authorities) must be given the new one. Connections that are open go on until they end.
      </ConfirmDialog>
    </>
  );
}

function firstField(e: unknown, pointer: RegExp): string | undefined {
  return e instanceof ApiError ? e.fields.find((f) => pointer.test(f.pointer))?.reason : undefined;
}

function RecentLog(p: { env: string }) {
  const log = useEgressLog(() => p.env);
  const [filter, setFilter] = createSignal<LogFilter>("all");
  const rows = () => recentLog(log.data?.entries ?? [], filter());
  return (
    <div class="card table-wrap" data-testid="net-log">
      <div class="card-foot ruled on-top">
        <div class="seg" role="group" aria-label="Filter the connections">
          <For each={LOG_FILTERS}>
            {(f) => (
              <button type="button" aria-pressed={filter() === f.id} onClick={() => setFilter(f.id)}>
                {f.label}
              </button>
            )}
          </For>
        </div>
        <button type="button" class="btn small ghost" onClick={() => void log.refetch()}>
          Refresh
        </button>
      </div>
      <div>
        <Show
          when={rows().length > 0}
          fallback={<EmptyLine card>{log.isPending ? "Loading..." : "No connections yet."}</EmptyLine>}
        >
          <table class="t">
            <caption class="sr-only">Recent connections of {p.env}, newest first</caption>
            <thead>
              <tr>
                <th scope="col">When</th>
                <th scope="col">What</th>
                <th scope="col">Machine</th>
                <th scope="col">Destination</th>
                <th scope="col" class="hide-sm">
                  Detail
                </th>
              </tr>
            </thead>
            <tbody>
              <For each={rows()}>
                {(e) => (
                  <tr data-testid="net-log-row" data-kind={e.kind}>
                    <td>
                      <Time iso={e.at} />
                    </td>
                    <td>
                      <Badge tone={logTone(e.kind)}>{logKindWords(e.kind)}</Badge>
                      <Show when={(e.count ?? 0) > 1}>
                        <span class="muted"> x{e.count}</span>
                      </Show>
                    </td>
                    <td class="mono">{plain(e.machine)}</td>
                    <td class="mono net-rule-dest" title={plain(e.destination)}>
                      <Show when={e.destination}>
                        {middleTruncate(plain(e.destination), 50)}
                        {e.port ? `:${e.port}` : ""}
                        <Show when={e.proto && e.proto !== "tcp"}> ({plain(e.proto)})</Show>
                      </Show>
                    </td>
                    <td class="hide-sm muted">
                      {[plain(e.detail), e.by ? `by ${plain(e.by)}` : ""].filter(Boolean).join(", ")}
                    </td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </Show>
      </div>
    </div>
  );
}

/** The opt-in for browser notifications: off unless a person turns it on, and kept in this browser only. */
function Notifications() {
  const [note, setNote] = createSignal<string>();
  return (
    <Show when={notificationsSupported()}>
      <div class="stack" data-testid="net-notify">
        <label class="check">
          <input
            type="checkbox"
            checked={notifyOptIn()}
            onChange={async (e) => {
              setNote(undefined);
              const on = e.currentTarget.checked;
              if (!on) return setNotifyOptIn(false);
              const r = await enableNotifications();
              if (r === "denied")
                setNote(
                  "The browser did not allow notifications. Allow them for this site in its settings, then try again.",
                );
              e.currentTarget.checked = notifyOptIn();
            }}
          />
          <span>Notify me about new requests while this tab is hidden</span>
        </label>
        <span class="hint">
          Off unless you turn it on, and kept in this browser only. A notification names the machine and the destination
          (or what a signature is for), as plain text.
        </span>
        <Show when={note()}>
          <span class="field-error" role="status">
            {note()}
          </span>
        </Show>
      </div>
    </Show>
  );
}
