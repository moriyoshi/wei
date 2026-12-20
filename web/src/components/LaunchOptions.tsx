import { createMemo, createSignal, For, Index, type JSX, Show } from "solid-js";
import { useEgress } from "../api/egress";
import { useSSHAgent } from "../api/sshagent";
import type { Box, Parameter } from "../api/types";
import { plain } from "../lib/egress";
import { num } from "../lib/format";
import {
  askedParameters,
  checkParameter,
  defaultVia,
  type Isolation,
  networkChoices,
  OPEN_PEERS_WARNING,
  ROUTED_PEERS_NOTE,
  type LaunchForm,
  type PeerNetwork,
  type PortRow,
  type Via,
} from "../lib/launch";
import { Notice } from "./ui";

/**
 * The options of a machine that a launch and an added machine share: the box's parameters, the sizes and forwarded ports, the network
 * (isolation, peers, way out, destinations, speed limit) and the SSH agent. `createLaunchOptions` holds the state, `LaunchOptionSections`
 * draws it. The launch dialog (`LaunchDialog.tsx`) and the Add a machine dialog (`AddMachineDialog.tsx`) both use them.
 */
export function createLaunchOptions(box: () => Box | undefined) {
  const [cpus, setCpus] = createSignal("");
  const [memory, setMemory] = createSignal("");
  const [disk, setDisk] = createSignal("");
  const [ports, setPorts] = createSignal<PortRow[]>([]);
  // The network: `undefined` follows what the daemon forces (isolated at least that much), or no isolation.
  const egress = useEgress();
  const [netIso, setNetIso] = createSignal<Isolation>();
  const [netVia, setNetVia] = createSignal<Via | "">("");
  const [netPeers, setNetPeers] = createSignal<PeerNetwork>("filtered");
  const [allow, setAllow] = createSignal("");
  const [ask, setAsk] = createSignal(true);
  const [rate, setRate] = createSignal("");
  const [sentLines, setSentLines] = createSignal<number[]>([]);
  const sshAgent = useSSHAgent();
  const [forward, setForward] = createSignal(false);
  const [answers, setAnswers] = createSignal<Record<string, string>>({});
  const [touched, setTouched] = createSignal<Record<string, boolean>>({});

  const vm = () => box()?.type === "vm";
  const params = createMemo(() => askedParameters(box()));
  const answer = (x: Parameter) => answers()[x.name] ?? "";
  // The form waits for every answer to be good: the required ones given, and none that would be refused.
  const wanting = createMemo(() => params().filter((x) => checkParameter(x, answer(x)) !== undefined));
  const choicesBase = (): Isolation => egress.data?.settings.force_isolation ?? "none";
  const iso = (): Isolation => netIso() ?? choicesBase();
  const choices = createMemo(() => networkChoices(egress.data, iso()));
  const via = (): Via | undefined => (iso() === "none" ? undefined : netVia() || defaultVia(iso()));
  // Open peers is the daemon's to forbid (egress.allow_open_peers); a choice made before it was is not sent. It means nothing but under peers.
  const peerNet = (): PeerNetwork =>
    iso() !== "peers" ? "filtered" : netPeers() === "open" && choices().open ? "filtered" : netPeers();
  /** What the form holds, as the launch's form (the name and the plugins are the dialog's). */
  const form = (): Omit<LaunchForm, "name" | "plugins"> => ({
    cpus: cpus(),
    memory: memory(),
    disk: disk(),
    ports: ports(),
    network: { isolation: iso(), via: netVia(), peerNetwork: peerNet(), allow: allow(), ask: ask(), rate: rate() },
    forwardAgent: forward() && sshAgent.data?.enabled !== false,
    parameters: params(),
    answers: answers(),
  });
  /** A clean form: nothing typed, nothing ticked. */
  const reset = () => {
    setCpus("");
    setMemory("");
    setDisk("");
    setPorts([]);
    setNetIso(undefined);
    setNetVia("");
    setNetPeers("filtered");
    setAllow("");
    setAsk(true);
    setRate("");
    setForward(false);
    setAnswers({});
    setTouched({});
  };
  const setPort = (i: number, patch: Partial<PortRow>) =>
    setPorts((l) => l.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  return {
    egress,
    sshAgent,
    vm,
    params,
    answer,
    answers,
    setAnswers,
    touched,
    setTouched,
    wanting,
    cpus,
    setCpus,
    memory,
    setMemory,
    disk,
    setDisk,
    ports,
    setPorts,
    setPort,
    iso,
    setNetIso,
    choices,
    via,
    setNetVia,
    peerNet,
    setNetPeers,
    allow,
    setAllow,
    ask,
    setAsk,
    rate,
    setRate,
    sentLines,
    setSentLines,
    forward,
    setForward,
    form,
    reset,
  };
}
export type LaunchOptions = ReturnType<typeof createLaunchOptions>;

/**
 * The sections, in a form of class `launch-form` (a problem is found there and its section opened). `err` is the dialog's message for a
 * field (`/cpus`, `/forwarded_ports/0/host`, `/egress/via`); `paramErr` and `allowErr` are the two that need more than the pointer. `idp` is
 * the prefix of every id and test id, so two dialogs never share one.
 */
export function LaunchOptionSections(p: {
  o: LaunchOptions;
  box?: Box;
  idp: string;
  err: (ptr: string) => string | undefined;
  paramErr: (x: Parameter) => string | undefined;
  allowErr: () => string | undefined;
  /** Another section, between Network and SSH agent (the launch dialog's Plugins). */
  afterNetwork?: JSX.Element;
}) {
  const oid = (s: string) => `${p.idp}-${s}`;
  const {
    egress,
    sshAgent,
    vm,
    params,
    answer,
    setAnswers,
    setTouched,
    wanting,
    cpus,
    setCpus,
    memory,
    setMemory,
    disk,
    setDisk,
  } = p.o;
  const {
    ports,
    setPorts,
    setPort,
    iso,
    setNetIso,
    choices,
    via,
    setNetVia,
    peerNet,
    setNetPeers,
    allow,
    setAllow,
    ask,
    setAsk,
    rate,
    setRate,
  } = p.o;
  const { forward, setForward } = p.o;
  const { err, paramErr, allowErr } = p;
  // Getters, so the attributes follow the errors as they change.
  const fieldProps = (ptr: string, fid: string) => ({
    id: fid,
    get "aria-invalid"() {
      return err(ptr) ? ("true" as const) : undefined;
    },
    get "aria-describedby"() {
      return err(ptr) ? `${fid}-error` : undefined;
    },
  });
  const Problem = (q: { ptr: string; id: string }) => (
    <Show when={err(q.ptr)}>
      {(m) => (
        <span id={`${q.id}-error`} class="field-error">
          {m()}
        </span>
      )}
    </Show>
  );
  return (
    <>
      <Show when={params().length}>
        <details class="disclosure" open={params().some((x) => x.required)} data-testid={oid("parameters")}>
          <summary>Parameters</summary>
          <div class="stack more-body">
            <p class="hint">What {plain(p.box?.name)} asks for. Each answer is kept with the machine.</p>
            <For each={params()}>
              {(x) => {
                const id = oid(`param-${x.name}`);
                const bad = () => paramErr(x);
                const props = {
                  id,
                  class: "input",
                  autocomplete: "off" as const,
                  spellcheck: false,
                  placeholder: x.default ? plain(x.default) : undefined,
                  get value() {
                    return answer(x);
                  },
                  get "aria-invalid"() {
                    return bad() ? ("true" as const) : undefined;
                  },
                  get "aria-describedby"() {
                    return bad() ? `${id}-error` : `${id}-hint`;
                  },
                  onBlur: () => setTouched((t) => ({ ...t, [x.name]: true })),
                };
                const set = (v: string) => setAnswers((a) => ({ ...a, [x.name]: v }));
                return (
                  <div class="field param-field">
                    <label for={id}>
                      {plain(x.title || x.name)}
                      <Show when={x.required}>
                        {" "}
                        <span class="tag">required</span>
                      </Show>
                    </label>
                    <Show
                      when={x.multiline}
                      fallback={<input {...props} onInput={(e) => set(e.currentTarget.value)} />}
                    >
                      <textarea {...props} class="input mono" rows="4" onInput={(e) => set(e.currentTarget.value)} />
                    </Show>
                    <Show when={bad()}>
                      {(m) => (
                        <span id={`${id}-error`} class="field-error">
                          {m()}
                        </span>
                      )}
                    </Show>
                    <span id={`${id}-hint`} class="hint">
                      <Show when={x.title}>
                        <span class="mono">{x.name}</span>.{" "}
                      </Show>
                      {plain(x.description)}
                      <Show when={x.default}>
                        {" "}
                        Left empty, it is <span class="mono">{plain(x.default)}</span>.
                      </Show>
                    </span>
                  </div>
                );
              }}
            </For>
            <Show when={wanting().length}>
              <p class="hint" role="status" data-testid={oid("parameters-wait")}>
                Launch needs a good answer for:{" "}
                {wanting()
                  .map((x) => plain(x.title || x.name))
                  .join(", ")}
                .
              </p>
            </Show>
          </div>
        </details>
      </Show>
      <details class="disclosure">
        <summary>More options</summary>
        <div class="stack more-body">
          <div class="row row-start">
            <div class="field grow">
              <label for={oid("cpus")}>CPUs</label>
              <input
                {...fieldProps("/cpus", oid("cpus"))}
                class="input"
                inputmode="numeric"
                placeholder="Default"
                value={cpus()}
                onInput={(e) => setCpus(e.currentTarget.value)}
              />
              <Problem ptr="/cpus" id={oid("cpus")} />
            </div>
            <div class="field grow">
              <label for={oid("memory")}>Memory (MiB)</label>
              <input
                {...fieldProps("/memory_mib", oid("memory"))}
                class="input"
                inputmode="numeric"
                placeholder="Default"
                value={memory()}
                onInput={(e) => setMemory(e.currentTarget.value)}
              />
              <Problem ptr="/memory_mib" id={oid("memory")} />
            </div>
            <div class="field grow">
              <label for={oid("disk")}>Disk (GiB)</label>
              <input
                {...fieldProps("/disk_gib", oid("disk"))}
                class="input"
                inputmode="numeric"
                placeholder="Default"
                value={disk()}
                onInput={(e) => setDisk(e.currentTarget.value)}
              />
              <Problem ptr="/disk_gib" id={oid("disk")} />
            </div>
          </div>
          <fieldset class="stack">
            <legend class="label">Forwarded ports</legend>
            <span class="hint">
              Reach a service in the machine from this host. {vm() ? "Virtual machines forward TCP only." : ""}
            </span>
            {/* By position, so a row keeps its inputs, and their focus, while it is edited. */}
            <Index each={ports()}>
              {(row, i) => (
                <div class="row row-end">
                  <div class="field grow">
                    <label for={oid(`guest-${i}`)}>Machine port</label>
                    <input
                      {...fieldProps(`/forwarded_ports/${i}/guest`, oid(`guest-${i}`))}
                      class="input"
                      inputmode="numeric"
                      value={row().guest}
                      onInput={(e) => setPort(i, { guest: e.currentTarget.value })}
                    />
                    <Problem ptr={`/forwarded_ports/${i}/guest`} id={oid(`guest-${i}`)} />
                  </div>
                  <div class="field grow">
                    <label for={oid(`host-${i}`)}>Host port</label>
                    <input
                      {...fieldProps(`/forwarded_ports/${i}/host`, oid(`host-${i}`))}
                      class="input"
                      inputmode="numeric"
                      value={row().host}
                      onInput={(e) => setPort(i, { host: e.currentTarget.value })}
                    />
                    <Problem ptr={`/forwarded_ports/${i}/host`} id={oid(`host-${i}`)} />
                  </div>
                  <Show when={!vm()}>
                    <div class="field">
                      <label for={oid(`proto-${i}`)}>Protocol</label>
                      <select
                        id={oid(`proto-${i}`)}
                        class="select"
                        value={row().protocol}
                        onChange={(e) =>
                          setPort(i, {
                            protocol: e.currentTarget.value as "tcp" | "udp",
                          })
                        }
                      >
                        <option value="tcp">TCP</option>
                        <option value="udp">UDP</option>
                      </select>
                    </div>
                  </Show>
                  <button
                    type="button"
                    class="btn small"
                    aria-label={`Remove port ${i + 1}`}
                    onClick={() => setPorts((l) => l.filter((_, j) => j !== i))}
                  >
                    Remove
                  </button>
                </div>
              )}
            </Index>
            <div>
              <button
                type="button"
                class="btn small"
                onClick={() => setPorts((l) => [...l, { guest: "", host: "", protocol: "tcp" }])}
              >
                Add a port
              </button>
            </div>
          </fieldset>
        </div>
      </details>
      <details class="disclosure" data-testid={oid("network")}>
        <summary>Network</summary>
        <div class="more-body launch-net">
          <div class="stack">
            <span class="label" id={oid("iso-label")}>
              Isolation
            </span>
            <div
              role="radiogroup"
              aria-labelledby={oid("iso-label")}
              tabindex="-1"
              class="stack"
              aria-invalid={err("/egress/isolation") ? "true" : undefined}
              aria-describedby={err("/egress/isolation") ? oid("iso-error") : undefined}
            >
              <For
                each={
                  [
                    ["none", "Normal", "The machine is on the host's usual network."],
                    [
                      "peers",
                      "Isolated, the machines of the environment can talk to each other",
                      "No way to the host's network. Only what you allow reaches the internet.",
                    ],
                    [
                      "alone",
                      "Isolated, alone",
                      "No network card at all. Only what you allow reaches the internet, through the agent.",
                    ],
                  ] as [Isolation, string, string][]
                }
              >
                {([id, label, what]) => (
                  <label class="check" classList={{ "is-off": !!choices().isolation[id] }}>
                    <input
                      type="radio"
                      name={oid("isolation")}
                      value={id}
                      checked={iso() === id}
                      disabled={!!choices().isolation[id]}
                      aria-describedby={oid(`iso-${id}-why`)}
                      onChange={() => setNetIso(id)}
                    />
                    <span>
                      {label}
                      <span class="why" id={oid(`iso-${id}-why`)}>
                        {choices().isolation[id] ?? what}
                      </span>
                    </span>
                  </label>
                )}
              </For>
            </div>
            <Problem ptr="/egress/isolation" id={oid("iso")} />
          </div>
          <Show when={iso() === "peers"}>
            <div class="stack">
              <span class="label" id={oid("peers-label")}>
                Peers' network
              </span>
              <div
                role="radiogroup"
                aria-labelledby={oid("peers-label")}
                tabindex="-1"
                class="stack"
                aria-invalid={err("/egress/peer_network") ? "true" : undefined}
                aria-describedby={err("/egress/peer_network") ? oid("peers-error") : undefined}
              >
                <label class="check">
                  <input
                    type="radio"
                    name={oid("peers")}
                    value="filtered"
                    checked={peerNet() === "filtered"}
                    aria-describedby={oid("peers-filtered-why")}
                    onChange={() => setNetPeers("filtered")}
                  />
                  <span>
                    Filtered (recommended)
                    <span class="why" id={oid("peers-filtered-why")}>
                      The host pins what each machine may send, so a machine can't pass for a peer or for the gateway,
                      or run a DHCP server. The machines still reach each other's ports.
                    </span>
                  </span>
                </label>
                <label class="check">
                  <input
                    type="radio"
                    name={oid("peers")}
                    value="routed"
                    checked={peerNet() === "routed"}
                    aria-describedby={oid("peers-routed-why")}
                    onChange={() => setNetPeers("routed")}
                  />
                  <span>
                    Routed
                    <span class="why" id={oid("peers-routed-why")}>
                      Everything filtered does, and no machine can reach another without the host: the host routes
                      between them.
                    </span>
                  </span>
                </label>
                <Show
                  when={!choices().open}
                  fallback={
                    <span class="hint" id={oid("peers-open-why")} data-testid={oid("peers-open-off")}>
                      {choices().open}
                    </span>
                  }
                >
                  <label class="check">
                    <input
                      type="radio"
                      name={oid("peers")}
                      value="open"
                      checked={peerNet() === "open"}
                      aria-describedby={oid("peers-open-why")}
                      onChange={() => setNetPeers("open")}
                    />
                    <span>
                      Open
                      <span class="why" id={oid("peers-open-why")}>
                        No filter: for guests that need other MACs or addresses on the card.
                      </span>
                    </span>
                  </label>
                </Show>
              </div>
              <Show when={peerNet() === "routed"}>
                <Notice tone="info" testid={oid("peers-routed-note")}>
                  {ROUTED_PEERS_NOTE}
                </Notice>
              </Show>
              <Show when={peerNet() === "open"}>
                <Notice tone="warn" testid={oid("peers-open-warning")}>
                  {OPEN_PEERS_WARNING}
                </Notice>
              </Show>
              <Problem ptr="/egress/peer_network" id={oid("peers")} />
            </div>
          </Show>
          <Show when={iso() !== "none"}>
            <div class="stack">
              <span class="label" id={oid("via-label")}>
                How it reaches the internet
              </span>
              <div
                role="radiogroup"
                aria-labelledby={oid("via-label")}
                tabindex="-1"
                class="stack"
                aria-invalid={err("/egress/via") ? "true" : undefined}
                aria-describedby={err("/egress/via") ? oid("via-error") : undefined}
              >
                <For
                  each={
                    [
                      [
                        "proxy",
                        "Proxy",
                        "The agent in the machine carries each connection. Programs use the machine's proxy settings.",
                      ],
                      [
                        "transparent",
                        "Transparent",
                        "Any connection goes to the host, with no settings in the machine.",
                      ],
                      ["none", "Not at all", "The machine can't reach the internet."],
                    ] as [Via, string, string][]
                  }
                >
                  {([id, label, what]) => (
                    <label class="check" classList={{ "is-off": !!choices().via[id] }}>
                      <input
                        type="radio"
                        name={oid("via")}
                        value={id}
                        checked={via() === id}
                        disabled={!!choices().via[id]}
                        aria-describedby={oid(`via-${id}-why`)}
                        onChange={() => setNetVia(id)}
                      />
                      <span>
                        {label}
                        <Show when={defaultVia(iso()) === id}> (default)</Show>
                        <span class="why" id={oid(`via-${id}-why`)}>
                          {choices().via[id] ?? what}
                        </span>
                      </span>
                    </label>
                  )}
                </For>
              </div>
              <Problem ptr="/egress/via" id={oid("via")} />
            </div>
            <div class="field">
              <label for={oid("allow")}>Allowed destinations</label>
              <textarea
                id={oid("allow")}
                class="input mono"
                rows="4"
                spellcheck={false}
                autocomplete="off"
                placeholder={"archive.ubuntu.com:443\n**.npmjs.org:443"}
                value={allow()}
                aria-invalid={allowErr() ? "true" : undefined}
                aria-describedby={allowErr() ? oid("allow-error") : oid("allow-hint")}
                onInput={(e) => setAllow(e.currentTarget.value)}
              />
              <Show
                when={allowErr()}
                fallback={
                  <span id={oid("allow-hint")} class="hint">
                    One on each line: a name, <code class="mono">*.name</code> (one label),{" "}
                    <code class="mono">**.name</code> (any depth), an address or a CIDR, then ports after a colon (
                    <code class="mono">:*</code> for any port). They become your own rules for the machine.
                  </span>
                }
              >
                {(m) => (
                  <span id={oid("allow-error")} class="field-error">
                    {m()}
                  </span>
                )}
              </Show>
            </div>
            <Show when={via() !== "none"}>
              <div class="field">
                <label for={oid("rate")}>Speed limit (KiB a second, each way)</label>
                <input
                  id={oid("rate")}
                  class="input"
                  type="text"
                  inputmode="numeric"
                  autocomplete="off"
                  placeholder="no limit of its own"
                  value={rate()}
                  aria-invalid={err("/egress/bytes_per_second") ? "true" : undefined}
                  aria-describedby={err("/egress/bytes_per_second") ? oid("rate-error") : oid("rate-hint")}
                  onInput={(e) => setRate(e.currentTarget.value)}
                />
                <Show
                  when={err("/egress/bytes_per_second")}
                  fallback={
                    <span id={oid("rate-hint")} class="hint">
                      What the machine may carry through the host, to the internet and back.
                      <Show when={egress.data?.settings.bytes_per_second}>
                        {(b) => (
                          <>
                            {" "}
                            The daemon's own limit is {num(Math.round(b() / 1024))} KiB a second, and the lower holds.
                          </>
                        )}
                      </Show>
                    </span>
                  }
                >
                  {(m) => (
                    <span id={oid("rate-error")} class="field-error">
                      {m()}
                    </span>
                  )}
                </Show>
              </div>
            </Show>
            <label class="check">
              <input
                type="checkbox"
                checked={ask()}
                aria-invalid={err("/egress/ask") ? "true" : undefined}
                onChange={(e) => setAsk(e.currentTarget.checked)}
              />
              <span>Ask me when something else is needed</span>
            </label>
            <Problem ptr="/egress/ask" id={oid("ask")} />
          </Show>
        </div>
      </details>
      {p.afterNetwork}
      <details class="disclosure" data-testid={oid("ssh-agent")}>
        <summary>SSH agent</summary>
        <div class="more-body stack">
          <label class="check" classList={{ "is-off": sshAgent.data?.enabled === false }}>
            <input
              type="checkbox"
              checked={forward() && sshAgent.data?.enabled !== false}
              disabled={sshAgent.data?.enabled === false}
              aria-describedby={oid("forward-why")}
              onChange={(e) => setForward(e.currentTarget.checked)}
            />
            <span>
              Forward my SSH agent
              <span class="why" id={oid("forward-why")}>
                {sshAgent.data?.enabled === false
                  ? "The daemon has agent forwarding turned off (ssh_agent.enabled), so the machine would get no agent."
                  : "Programs in the machine can use your keys without ever having them. You are asked, in the tray, for each signature; the machine's page changes that."}
              </span>
            </span>
          </label>
        </div>
      </details>
    </>
  );
}

/** The pointers of the options that have an input to show the daemon's message at (a message at any other does not). */
export const OPTION_POINTER =
  /^\/(name|cpus|memory_mib|disk_gib)$|^\/parameters\/[a-z][a-z0-9_]*$|^\/forwarded_ports\/\d+\/(guest|host|protocol)$|^\/egress\/(isolation|via|peer_network|ask|bytes_per_second|allow(\/\d+(\/[a-z_]+(\/\d+)?)?)?)$/;
