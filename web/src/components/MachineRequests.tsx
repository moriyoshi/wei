import { createEffect, createMemo, createSignal, For, on, onCleanup, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useQueryClient } from "@tanstack/solid-query";
import { DropdownMenu } from "@kobalte/core/dropdown-menu";
import { Tooltip } from "@kobalte/core/tooltip";
import { describeError } from "../api/client";
import { keys } from "../api/keys";
import { decideProposals, useIntrospection, useMachineIntrospection } from "../api/introspection";
import { decideSSHAgent, isAlreadyDecided, useSSHAgent } from "../api/sshagent";
import { decideIncusConfig, incusConfigChanged } from "../api/incuscfg";
import { declinePlugin, usePluginsOverview, usePluginSources } from "../api/plugins";
import { useEnvironments } from "../api/queries";
import { useVolumesOverview } from "../api/volumes";
import { useWaitingPushes } from "../api/gossip";
import { useWaitingGrantProposals } from "../api/certs";
import type {
  CertGrantProposal,
  GossipPush,
  IncusConfigHeld,
  IntrospectionProposal,
  PluginProposal,
  SSHAgentAsked,
  VolumeAsk,
} from "../api/types";
import { useSecond } from "../lib/clock";
import { attemptsText, countdown, middleTruncate, plain } from "../lib/egress";
import {
  machinesWithProposals,
  pendingProposals,
  proposalAnnouncement,
  scopeWarning,
  scopeWords,
} from "../lib/introspection";
import {
  lingerRequestWithNote,
  lingeringRequests,
  markRequestAnswered,
  pruneRequestsAnswered,
  requestsAnswered,
  requestsOpen,
  requestsSpoken,
  sayRequest,
  setRequestsOpen,
  setRequestsWaiting,
} from "../lib/requests";
import {
  announcement,
  type Choice,
  DECIDED_ELSEWHERE,
  decidedText,
  decisionBody,
  defaultMinutes,
  grantable,
  grantCovers,
  minuteChoices,
  minutesWords,
  notifyNewSignature,
  purposeText,
  shortFingerprint,
  standingNote,
  waitingSignatures,
} from "../lib/sshagent";
import { classWords, heldAnnouncement, heldKey, type HeldMachine, machinesWithHeld, valueWords } from "../lib/incuscfg";
import {
  proposalAnnouncement as pluginAnnouncement,
  proposalCardWords,
  proposalKey as pluginKey,
} from "../lib/plugins";
import { pushAnnouncement } from "../lib/gossip";
import { grantProposalAnnouncement, grantProposalKey } from "../lib/certs";
import { askAnnouncement, askStandingNote, waitingAsks } from "../lib/volumes";
import { IconChevron, IconKey, IconSpinner } from "./icons";
import { FunnelAskCard } from "./Funnel";
import { GossipPushCard, pushKey } from "./GossipPushes";
import { GrantProposalCard } from "./CertRequests";
import { useTailnet } from "../api/tailnet";
import { funnelAskAnnouncement, funnelAskKey, waitingFunnelAsks } from "../lib/funnel";
import { insecureHere } from "./Tailnet";
import { PluginRef } from "./PluginSource";
import { Badge, EmptyLine, Notice } from "./ui";
import { VolumeAskCard } from "./VolumeRequests";

const TRAY_ID = "requests-tray";
const enc = encodeURIComponent;

/** The signatures that wait for a person, from the stream's overview (the daemon lists those answered in the last minutes as well). */
function useSignatures() {
  const q = useSSHAgent();
  return createMemo(() => (q.data?.enabled === false ? [] : waitingSignatures(q.data?.pending)));
}

/** The requests for a volume that wait for a person, from the stream's overview. */
function useVolumeAsks() {
  const q = useVolumesOverview();
  return createMemo(() => waitingAsks(q.data));
}

/** What Vagrantfiles ask to make public through Funnel and nobody has answered. */
function useFunnelAsks() {
  const q = useTailnet();
  return createMemo(() => waitingFunnelAsks(q.data));
}

/** The machines whose Vagrantfile asks for tools that nobody has decided about. */
function useProposalMachines() {
  const q = useIntrospection();
  return createMemo(() => machinesWithProposals(q.data));
}

/** The plugins that Vagrantfiles list and that wait for a person (they are off until one turns them on). */
function usePluginProposals() {
  const q = usePluginsOverview();
  return createMemo(() => q.data?.proposals ?? []);
}

/** The machines whose Vagrantfile sets Incus options that are not on the daemon's list and that nobody has answered. */
function useHeldMachines() {
  const q = useEnvironments();
  return createMemo(() => machinesWithHeld(q.data));
}

const keyOf = (m: { env: string; machine: string }) => `proposals:${m.env}/${m.machine}`;

/**
 * The key in the top bar (and the sidebar's head): how many requests from machines wait (signatures to confirm, tools that a Vagrantfile
 * asks to give an AI agent), and the way to the tray. It is there while something waits or the tray is open.
 */
export function RequestsShield(p: { small?: boolean }) {
  const sigs = useSignatures();
  const props = useProposalMachines();
  const vols = useVolumeAsks();
  const plugs = usePluginProposals();
  const helds = useHeldMachines();
  const funnels = useFunnelAsks();
  const pushes = useWaitingPushes();
  const grants = useWaitingGrantProposals();
  const count = () =>
    sigs().length +
    props().length +
    vols().length +
    plugs().length +
    helds().length +
    funnels().length +
    pushes().length +
    grants().length;
  const visible = () => count() > 0 || requestsOpen();
  return (
    <Show when={visible()}>
      <button
        type="button"
        class="btn icon req-shield"
        classList={{ small: p.small, "has-count": count() > 0 }}
        aria-label={count() ? `Requests from machines: ${count()} waiting` : "Requests from machines: none waiting"}
        aria-expanded={requestsOpen()}
        aria-controls={TRAY_ID}
        title="Requests from machines: signatures to confirm, tools for AI agents, volumes, plugins and Incus options that a Vagrantfile asks for"
        onClick={() => setRequestsOpen(!requestsOpen())}
      >
        <IconKey size={p.small ? 14 : 16} />
        <Show when={count() > 0}>
          <Badge tone="warn" class="count solid egress-count" aria-hidden="true">
            {count()}
          </Badge>
        </Show>
      </button>
    </Show>
  );
}

function focusShield() {
  const buttons = [...document.querySelectorAll<HTMLElement>(".req-shield")];
  (buttons.find((b) => b.offsetParent !== null) ?? buttons[0])?.focus();
}

/**
 * The tray of requests from machines, as the network tray is one: a region docked at the bottom right (above the network tray when both are
 * open), with a card for each signature that waits for a person and for each machine whose Vagrantfile asks for tools. It is not a modal
 * and not a toast, and it never takes the focus: a screen reader hears one line when a request arrives, from a polite live region of its own.
 * A signature opens it (the program waits for a few seconds); a proposal that was there when the page opened does not, and one that comes
 * while the page is open does. Mounted once, beside the network tray.
 */
export function MachineRequests() {
  const ssh = useSSHAgent();
  const intro = useIntrospection();
  const sigs = useSignatures();
  const props = useProposalMachines();
  const vols = useVolumeAsks();
  const volumes = useVolumesOverview();
  const plugs = usePluginProposals();
  const helds = useHeldMachines();
  const funnels = useFunnelAsks();
  const pushes = useWaitingPushes();
  const grants = useWaitingGrantProposals();
  const tailnetOverview = useTailnet();
  const envs = useEnvironments();
  const pluginsOverview = usePluginsOverview();
  let tray: HTMLElement | undefined;
  const [menus, setMenus] = createSignal<HTMLElement>();

  // Signatures and volume requests waiting are what the page's title counts: they have a clock, and a proposal waits as long as a person likes.
  createEffect(() => setRequestsWaiting(sigs().length + vols().length));
  onCleanup(() => setRequestsWaiting(0));

  const cards = createMemo(() => {
    const answered = requestsAnswered();
    const out: {
      kind: "ssh";
      id: string;
      ask: SSHAgentAsked;
      note?: string;
    }[] = [];
    const seen = new Set<string>();
    for (const l of lingeringRequests()) {
      if ((l.item as VolumeAsk).volume || (l.item as { gossip?: unknown }).gossip) continue; // a request for a volume, a push (below)
      seen.add(l.item.id);
      // The refusal does not say what stands; the stream's list does, a moment later at times.
      const note =
        l.note === DECIDED_ELSEWHERE ? standingNote(ssh.data?.pending.find((x) => x.id === l.item.id)) : l.note;
      out.push({
        kind: "ssh",
        id: l.item.id,
        ask: l.item as SSHAgentAsked,
        note,
      });
    }
    for (const p of sigs()) if (!seen.has(p.id) && !answered.has(p.id)) out.push({ kind: "ssh", id: p.id, ask: p });
    return out;
  });
  const proposalCards = createMemo(() => props().filter((m) => !requestsAnswered().has(keyOf(m))));
  // The cards of the requests for a volume: those that wait, and the ones that stay a moment longer to say what became of them.
  const volumeCards = createMemo(() => {
    const answered = requestsAnswered();
    const out: { id: string; ask: VolumeAsk; note?: string }[] = [];
    const seen = new Set<string>();
    for (const l of lingeringRequests()) {
      if (!(l.item as VolumeAsk).volume) continue;
      seen.add(l.item.id);
      out.push({
        id: l.item.id,
        ask: l.item as VolumeAsk,
        note:
          l.note === DECIDED_ELSEWHERE
            ? askStandingNote(volumes.data?.requests.find((x) => x.id === l.item.id))
            : l.note,
      });
    }
    for (const a of vols()) if (!seen.has(a.id) && !answered.has(a.id)) out.push({ id: a.id, ask: a });
    return out;
  });
  const pluginCards = createMemo(() => plugs().filter((x) => !requestsAnswered().has(pluginKey(x))));
  const heldCards = createMemo(() => helds().filter((m) => !requestsAnswered().has(heldKey(m))));
  const funnelCards = createMemo(() => funnels());
  const pushCards = createMemo(() => {
    const answered = requestsAnswered();
    const out: { env: string; push: GossipPush; note?: string }[] = [];
    const seen = new Set<string>();
    for (const l of lingeringRequests()) {
      const g = (l.item as { gossip?: { env: string; push: GossipPush } }).gossip;
      if (!g) continue;
      seen.add(g.push.id);
      out.push({ ...g, note: l.note });
    }
    for (const x of pushes()) if (!seen.has(x.push.id) && !answered.has(pushKey(x.env, x.push.id))) out.push(x);
    return out;
  });
  const grantCards = createMemo(() =>
    grants().filter((x) => !requestsAnswered().has(grantProposalKey(x.env, x.proposal.machine))),
  );
  const total = () =>
    cards().length +
    proposalCards().length +
    volumeCards().length +
    pluginCards().length +
    heldCards().length +
    funnelCards().length +
    pushCards().length +
    grantCards().length;

  // A signature that this window has not seen opens the tray, says so once and (when a person asked for it) notifies.
  const seenSigs = new Set<string>();
  createEffect(() => {
    const l = sigs();
    const fresh = l.filter((p) => !seenSigs.has(p.id));
    for (const p of l) seenSigs.add(p.id);
    if (fresh.length) {
      setRequestsOpen(true);
      sayRequest(fresh.map((p) => announcement(p, l.length + props().length)).join(" "));
      for (const p of fresh) notifyNewSignature(p, () => setRequestsOpen(true));
    }
  });
  // A request for a volume that this window has not seen opens the tray and says so once.
  const seenVols = new Set<string>();
  createEffect(() => {
    const l = vols();
    const fresh = l.filter((a) => !seenVols.has(a.id));
    for (const a of l) seenVols.add(a.id);
    if (fresh.length) {
      setRequestsOpen(true);
      sayRequest(fresh.map((a) => askAnnouncement(a, l.length + sigs().length + props().length)).join(" "));
    }
  });
  // A machine whose Vagrantfile asks for something it did not ask for before. What was there when the overview first came does not count.
  const seenProps = new Map<string, number>();
  let first = true;
  createEffect(() => {
    // Nothing is known until the overview has come: what it has then is what was there before this window looked. (Read from this
    // component's own query: another observer of the same query can still be pending when this one has its data.)
    if (!intro.data) return;
    const l = machinesWithProposals(intro.data);
    const fresh = first ? [] : l.filter((m) => (seenProps.get(keyOf(m)) ?? 0) < m.n);
    for (const m of l) seenProps.set(keyOf(m), m.n);
    for (const k of seenProps.keys()) if (!l.some((m) => keyOf(m) === k)) seenProps.delete(k);
    first = false;
    if (fresh.length) {
      setRequestsOpen(true);
      sayRequest(fresh.map((m) => proposalAnnouncement(m.machine, m.n, sigs().length + l.length)).join(" "));
    }
  });
  // A plugin that a Vagrantfile lists and that this window has not seen opens the tray and says so once. What the overview had when it
  // first came was there before this window looked.
  const seenPlugs = new Set<string>();
  let firstPlugs = true;
  createEffect(() => {
    if (!pluginsOverview.data) return;
    const l = plugs();
    const fresh = firstPlugs ? [] : l.filter((x) => !seenPlugs.has(pluginKey(x)));
    for (const x of l) seenPlugs.add(pluginKey(x));
    // One that went (decided, or the Vagrantfile stopped listing it) is new again when it comes back.
    for (const k of seenPlugs) if (!l.some((x) => pluginKey(x) === k)) seenPlugs.delete(k);
    firstPlugs = false;
    if (fresh.length) {
      setRequestsOpen(true);
      sayRequest(fresh.map((x) => pluginAnnouncement(x, l.length + sigs().length + props().length)).join(" "));
    }
  });
  // Incus options that a Vagrantfile sets and that are not on the list: a machine with keys this window has not seen opens the tray and says
  // so once. What the environments had when they first came was there before this window looked; a changed value is a new question.
  const seenHeld = new Set<string>();
  let firstHeld = true;
  createEffect(() => {
    if (!envs.data) return;
    const l = helds();
    const fresh = firstHeld ? [] : l.filter((m) => !seenHeld.has(heldKey(m)));
    for (const m of l) seenHeld.add(heldKey(m));
    for (const k of seenHeld) if (!l.some((m) => heldKey(m) === k)) seenHeld.delete(k);
    firstHeld = false;
    if (fresh.length) {
      setRequestsOpen(true);
      sayRequest(fresh.map((m) => heldAnnouncement(m, l.length + sigs().length + props().length)).join(" "));
    }
  });
  // An ask for Funnel that this window has not seen opens the tray and says so once. What the overview had when it first came was there
  // before this window looked.
  const seenFunnel = new Set<string>();
  let firstFunnel = true;
  createEffect(() => {
    if (!tailnetOverview.data) return;
    const l = funnels();
    const fresh = firstFunnel ? [] : l.filter((a) => !seenFunnel.has(funnelAskKey(a)));
    for (const a of l) seenFunnel.add(funnelAskKey(a));
    for (const k of seenFunnel) if (!l.some((a) => funnelAskKey(a) === k)) seenFunnel.delete(k);
    firstFunnel = false;
    if (fresh.length) {
      setRequestsOpen(true);
      sayRequest(fresh.map((a) => funnelAskAnnouncement(a, l.length + sigs().length + props().length)).join(" "));
    }
  });
  // A push that waits and that this window has not seen opens the tray and says so once. What the first answer had was there before this window looked.
  const seenPushes = new Set<string>();
  let firstPushes = true;
  createEffect(() => {
    if (!pluginsOverview.data || !pushes.ready()) return;
    const l = pushes();
    const fresh = firstPushes ? [] : l.filter((x) => !seenPushes.has(pushKey(x.env, x.push.id)));
    for (const x of l) seenPushes.add(pushKey(x.env, x.push.id));
    for (const k of seenPushes) if (!l.some((x) => pushKey(x.env, x.push.id) === k)) seenPushes.delete(k);
    firstPushes = false;
    if (fresh.length) {
      setRequestsOpen(true);
      sayRequest(fresh.map((x) => pushAnnouncement(x.env, x.push, l.length)).join(" "));
    }
  });
  // A Vagrantfile that asks for certificates and that this window has not seen opens the tray and says so once.
  const seenGrants = new Set<string>();
  let firstGrants = true;
  createEffect(() => {
    if (!pluginsOverview.data || !grants.ready()) return;
    const l = grants();
    const keyOfGrant = (x: { env: string; proposal: CertGrantProposal }) => grantProposalKey(x.env, x.proposal.machine);
    const fresh = firstGrants ? [] : l.filter((x) => !seenGrants.has(keyOfGrant(x)));
    for (const x of l) seenGrants.add(keyOfGrant(x));
    for (const k of seenGrants) if (!l.some((x) => keyOfGrant(x) === k)) seenGrants.delete(k);
    firstGrants = false;
    if (fresh.length) {
      setRequestsOpen(true);
      sayRequest(fresh.map((x) => grantProposalAnnouncement(x.env, x.proposal, l.length)).join(" "));
    }
  });
  createEffect(() =>
    pruneRequestsAnswered(
      new Set([
        ...helds().map(heldKey),
        ...sigs().map((p) => p.id),
        ...props().map(keyOf),
        ...vols().map((a) => a.id),
        ...plugs().map(pluginKey),
        ...pushes().map((x) => pushKey(x.env, x.push.id)),
        ...grants().map((x) => grantProposalKey(x.env, x.proposal.machine)),
      ]),
    ),
  );
  // When the last one is gone the tray goes with it.
  createEffect(
    on(total, (n, was) => {
      if (n === 0 && (was ?? 0) > 0) setRequestsOpen(false);
    }),
  );

  // The network tray and the toasts sit at the same corner: this one is above the first (CSS), and the toasts move up by its height too.
  createEffect(() => {
    const el = tray;
    const root = document.documentElement;
    if (!requestsOpen() || !el || typeof ResizeObserver === "undefined") {
      root.style.removeProperty("--req-tray-h");
      return;
    }
    const ro = new ResizeObserver(() => root.style.setProperty("--req-tray-h", `${el.offsetHeight}px`));
    ro.observe(el);
    onCleanup(() => {
      ro.disconnect();
      root.style.removeProperty("--req-tray-h");
    });
  });

  return (
    <>
      <div class="sr-only" role="status" aria-live="polite" aria-atomic="true" data-testid="requests-announcer">
        {requestsSpoken()}
      </div>
      <Show when={requestsOpen()}>
        <section
          ref={tray}
          id={TRAY_ID}
          class="req-tray"
          role="region"
          aria-label="Requests from machines"
          data-testid="requests-tray"
          onKeyDown={(e) => {
            // Esc collapses the tray, except where it closes a menu.
            if (e.key !== "Escape" || e.defaultPrevented) return;
            if ((e.target as Element).closest('[role="menu"]')) return;
            setRequestsOpen(false);
            focusShield();
          }}
        >
          <header class="egress-head">
            <strong>
              Requests from machines
              <Show when={total() > 0}>
                {" "}
                <span class="muted">({total()})</span>
              </Show>
            </strong>
            <button type="button" class="btn small ghost" onClick={() => (setRequestsOpen(false), focusShield())}>
              Collapse
            </button>
          </header>
          <Show when={total() > 0} fallback={<EmptyLine>No machine is waiting for an answer.</EmptyLine>}>
            <ul class="plain-list mid egress-list">
              <For each={cards().map((c) => c.id)}>
                {(id) => {
                  const c = () => cards().find((x) => x.id === id);
                  return (
                    <Show when={c()}>
                      {(card) => (
                        <li>
                          <SignatureCard
                            ask={card().ask}
                            note={card().note}
                            confirmSeconds={ssh.data?.confirm_seconds ?? 60}
                            maxMinutes={ssh.data?.max_grant_minutes ?? 60}
                            mount={menus()}
                          />
                        </li>
                      )}
                    </Show>
                  );
                }}
              </For>
              <For each={volumeCards().map((c) => c.id)}>
                {(id) => {
                  const c = () => volumeCards().find((x) => x.id === id);
                  return (
                    <Show when={c()}>
                      {(card) => (
                        <li>
                          <VolumeAskCard ask={card().ask} note={card().note} mount={menus()} />
                        </li>
                      )}
                    </Show>
                  );
                }}
              </For>
              <For each={pluginCards().map(pluginKey)}>
                {(key) => {
                  const x = () => pluginCards().find((c) => pluginKey(c) === key);
                  return (
                    <Show when={x()}>
                      {(xx) => (
                        <li>
                          <PluginProposalCard proposal={xx()} />
                        </li>
                      )}
                    </Show>
                  );
                }}
              </For>
              <For each={funnelCards().map(funnelAskKey)}>
                {(key) => {
                  const a = () => funnelCards().find((x) => funnelAskKey(x) === key);
                  return (
                    <Show when={a()}>
                      {(aa) => (
                        <li>
                          <FunnelAskCard ask={aa()} />
                        </li>
                      )}
                    </Show>
                  );
                }}
              </For>
              <For each={pushCards().map((c) => pushKey(c.env, c.push.id))}>
                {(key) => {
                  const c = () => pushCards().find((x) => pushKey(x.env, x.push.id) === key);
                  return (
                    <Show when={c()}>
                      {(cc) => (
                        <li>
                          <GossipPushCard env={cc().env} push={cc().push} note={cc().note} />
                        </li>
                      )}
                    </Show>
                  );
                }}
              </For>
              <For each={grantCards().map((c) => grantProposalKey(c.env, c.proposal.machine))}>
                {(key) => {
                  const c = () => grantCards().find((x) => grantProposalKey(x.env, x.proposal.machine) === key);
                  return (
                    <Show when={c()}>
                      {(cc) => (
                        <li>
                          <GrantProposalCard env={cc().env} proposal={cc().proposal} />
                        </li>
                      )}
                    </Show>
                  );
                }}
              </For>
              <For each={heldCards().map(heldKey)}>
                {(key) => {
                  const m = () => heldCards().find((x) => heldKey(x) === key);
                  return (
                    <Show when={m()}>
                      {(mm) => (
                        <li>
                          <IncusConfigCard machine={mm()} />
                        </li>
                      )}
                    </Show>
                  );
                }}
              </For>
              <For each={proposalCards().map(keyOf)}>
                {(key) => {
                  const m = () => proposalCards().find((x) => keyOf(x) === key);
                  return (
                    <Show when={m()}>
                      {(mm) => (
                        <li>
                          <ProposalCard env={mm().env} machine={mm().machine} />
                        </li>
                      )}
                    </Show>
                  );
                }}
              </For>
            </ul>
          </Show>
          <div ref={setMenus} class="egress-menus" />
        </section>
      </Show>
    </>
  );
}

/**
 * One signature that waits: who wants to do what with which key, how long it waits, and the answers the API has: once, for a while (up to
 * the daemon's longest), deny. What the machine sent (the user, the program) is text here, said to be the machine's word.
 */
export function SignatureCard(p: {
  ask: SSHAgentAsked;
  /** Said instead of the answers: this card is only here to say what happened to it. */
  note?: string;
  confirmSeconds: number;
  maxMinutes: number;
  mount?: HTMLElement;
}) {
  const now = useSecond();
  const live = useSSHAgent();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const left = () => countdown(p.ask.expires_at, now());
  const what = () => purposeText(p.ask.purpose);
  const can = () => grantable(p.ask);
  const mins = () => defaultMinutes(p.maxMinutes);
  const insecure = () => insecureHere();
  let here: HTMLSpanElement | undefined;
  const mountAt = () => p.mount ?? here;

  async function choose(c: Choice) {
    if (busy() || p.note) return;
    setBusy(true);
    setError(undefined);
    try {
      await decideSSHAgent(p.ask.environment, p.ask.id, decisionBody(c));
      markRequestAnswered(p.ask.id);
      sayRequest(decidedText(p.ask, c));
    } catch (e) {
      if (isAlreadyDecided(e)) {
        // The refusal does not say what stands, but the stream's list has the answer that was taken.
        const note = standingNote(live.data?.pending.find((x) => x.id === p.ask.id));
        lingerRequestWithNote(p.ask, note);
        markRequestAnswered(p.ask.id);
        sayRequest(`${note}: ${plain(p.ask.machine)} ${what()}`);
      } else setError(e);
    } finally {
      setBusy(false);
    }
  }

  return (
    <article class="egress-card" aria-label={`${plain(p.ask.machine)} wants to ${what()}`} data-testid="ssh-card">
      <p class="egress-ask">
        <strong>{plain(p.ask.machine)}</strong> <span class="muted">({plain(p.ask.environment)})</span> wants to{" "}
        <span class="egress-dest" title={what()}>
          {middleTruncate(what(), 90)}
        </span>
      </p>
      <p class="hint row">
        <Badge title={plain(p.ask.key.fingerprint)}>
          <IconKey size={12} /> {plain(p.ask.key.type) || "key"} {shortFingerprint(p.ask.key.fingerprint)}
        </Badge>
        <Show when={plain(p.ask.key.comment)}>
          {(c) => (
            <span title={c()} class="egress-comment">
              {middleTruncate(c(), 32)}
            </span>
          )}
        </Show>
        <span>{attemptsText({ attempts: p.ask.attempts, first_at: p.ask.created_at }, now())}</span>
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
            . {p.ask.purpose.kind === "userauth" ? "The user is its word too. " : ""}
            They are shown to you and are not checked: a program can say anything about itself.
          </p>
        )}
      </Show>
      <Show when={!p.ask.program && p.ask.purpose.kind === "userauth" && plain(p.ask.purpose.user)}>
        <p class="hint">The user is what the machine says; it is not checked.</p>
      </Show>
      <Show when={!can() && !p.note}>
        <p class="hint">This is not a login or a signed message, so it can only be allowed once.</p>
      </Show>
      <Show when={insecure() && !p.note}>
        <p class="hint" role="note" data-testid="ssh-insecure">
          What a machine may sign with is not decided over plain http from another computer. Open this page at an https
          address, or use <span class="mono">wei ssh-agent allow</span> on the host.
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
        <div class="row">
          <Tooltip placement="top" openDelay={200} closeDelay={0} gutter={6}>
            <Tooltip.Trigger
              as="button"
              type="button"
              class="btn small primary"
              disabled={busy() || insecure()}
              onClick={() => void choose({ kind: "once" })}
            >
              Allow once
            </Tooltip.Trigger>
            <Tooltip.Portal mount={mountAt()}>
              <Tooltip.Content class="tip">
                Signs this one request. The program waits {p.confirmSeconds} seconds for an answer (the daemon's
                ssh_agent.confirm_seconds), then fails.
              </Tooltip.Content>
            </Tooltip.Portal>
          </Tooltip>
          <Show when={can()}>
            <span class="egress-split" ref={here}>
              <button
                type="button"
                class="btn small"
                disabled={busy() || insecure()}
                onClick={() => void choose({ kind: "minutes", minutes: mins() })}
                title={`Allow ${grantCovers(p.ask)} for ${minutesWords(mins())}, then ask again`}
              >
                Allow for {minutesWords(mins())}
              </button>
              <DropdownMenu placement="top-end" modal={false}>
                <DropdownMenu.Trigger
                  class="btn small icon"
                  aria-label="Other lengths of time to allow it for"
                  disabled={busy() || insecure()}
                >
                  <IconChevron size={12} />
                </DropdownMenu.Trigger>
                <DropdownMenu.Portal mount={mountAt()}>
                  <DropdownMenu.Content class="menu egress-menu">
                    <For each={minuteChoices(p.maxMinutes)}>
                      {(n) => (
                        <DropdownMenu.Item
                          class="menu-item"
                          onSelect={() => void choose({ kind: "minutes", minutes: n })}
                        >
                          <span>Allow for {minutesWords(n)}</span>
                          <span class="why">{grantCovers(p.ask)}</span>
                        </DropdownMenu.Item>
                      )}
                    </For>
                  </DropdownMenu.Content>
                </DropdownMenu.Portal>
              </DropdownMenu>
            </span>
          </Show>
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

/**
 * A machine whose Vagrantfile asks for tools for its AI agent: what it asks for, with the warning that belongs to each scope, and
 * "Adopt" and "Decline" for all of it (the machine's page has them one by one). Nothing is granted until a person adopts.
 */
export function ProposalCard(p: { env: string; machine: string }) {
  const qc = useQueryClient();
  const q = useMachineIntrospection(
    () => p.env,
    () => p.machine,
  );
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const list = (): IntrospectionProposal[] => pendingProposals(q.data);
  const wide = () => list().some((x) => x.scope !== "self");
  const base = () => `/environments/${enc(p.env)}/machines/${enc(p.machine)}`;
  const insecure = () => insecureHere();

  async function choose(decision: "adopt" | "decline") {
    if (busy()) return;
    setBusy(true);
    setError(undefined);
    try {
      qc.setQueryData(keys.introspectionMachine(p.env, p.machine), await decideProposals(p.env, p.machine, decision));
      markRequestAnswered(keyOf({ env: p.env, machine: p.machine }));
      sayRequest(
        `${decision === "adopt" ? "Adopted" : "Declined"}: what the Vagrantfile of ${plain(p.machine)} asks for`,
      );
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }

  return (
    <article
      class="egress-card"
      aria-label={`The Vagrantfile of ${plain(p.machine)} asks for tools for its AI agent`}
      data-testid="proposal-card"
    >
      <p class="egress-ask">
        <strong>{plain(p.machine)}</strong> <span class="muted">({plain(p.env)})</span>: its Vagrantfile asks to give
        the AI agent in the machine these tools. It has not been granted.
      </p>
      <Show when={q.data} fallback={<p class="hint">{q.isError ? "Couldn't read what it asks for." : "Loading..."}</p>}>
        <ul class="plain-list egress-proposals">
          <For each={list()}>
            {(x) => (
              <li>
                <span class="mono" title={x.tool}>
                  {middleTruncate(plain(x.tool), 40)}
                </span>
                <span class="muted">, {scopeWords(x)}</span>
              </li>
            )}
          </For>
        </ul>
        <Show when={wide()}>
          <div data-testid="proposal-warning">
            <Notice tone="warn">
              <For
                each={[
                  ...new Set(
                    list()
                      .map((x) => scopeWarning(x.scope))
                      .filter(Boolean),
                  ),
                ]}
              >
                {(w) => <p>{w}</p>}
              </For>
            </Notice>
          </div>
        </Show>
      </Show>
      <p class="hint">
        <A href={`${base()}/settings#introspection`}>Look at it in the machine's settings</A>, where each can be adopted
        or declined by itself.
      </p>
      <Show when={insecure()}>
        <p class="hint" role="note">
          What a machine's AI agent may use is not decided over plain http from another computer. Open this page at an
          https address, or use <span class="mono">wei introspect adopt</span> on the host.
        </p>
      </Show>
      <div class="row">
        <button
          type="button"
          class="btn small primary"
          disabled={busy() || insecure() || !list().length}
          onClick={() => void choose("adopt")}
          title={`Grant ${list().length === 1 ? "it" : "all of them"}, as they are written`}
        >
          Adopt
        </button>
        <button
          type="button"
          class="btn small"
          disabled={busy() || insecure() || !list().length}
          onClick={() => void choose("decline")}
          title="Hide them until the Vagrantfile asks for something else"
        >
          Decline
        </button>
        <Show when={busy()}>
          <IconSpinner size={14} />
        </Show>
      </div>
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

/**
 * A plugin that a Vagrantfile lists: nothing turns it on but a person who has read what it requires. The card says what is true of it (a plugin
 * the daemon ships is off; a package that the Vagrantfile pins by its digest is not installed, installed, or on from another build) and sends the
 * person to the environment's Plugins tab, where the permissions are listed and accepted and where a package is added; "Decline" says no (it is
 * not offered again while the Vagrantfile lists it). What the Vagrantfile wrote (the digest, the address) is shown as text, never as a link.
 */
export function PluginProposalCard(p: { proposal: PluginProposal }) {
  const sources = usePluginSources();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const insecure = () => insecureHere();
  const words = () => proposalCardWords(p.proposal);
  async function decline() {
    if (busy()) return;
    setBusy(true);
    setError(undefined);
    try {
      await declinePlugin(p.proposal.environment, p.proposal.plugin);
      markRequestAnswered(pluginKey(p.proposal));
      sayRequest(
        `Declined: the plugin ${plain(p.proposal.title)} that the Vagrantfile of ${plain(p.proposal.environment)} lists`,
      );
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <article
      class="egress-card"
      aria-label={`The Vagrantfile of ${plain(p.proposal.environment)} lists the plugin ${plain(p.proposal.title)}`}
      data-testid="plugin-proposal-card"
    >
      <p class="egress-ask">
        <strong>{plain(p.proposal.title)}</strong>{" "}
        <PluginRef name={p.proposal.plugin} source={sources(p.proposal.plugin)} bare />{" "}
        <span class="muted">({plain(p.proposal.environment)})</span>: its Vagrantfile {words().says}
      </p>
      <Show when={p.proposal.package}>
        {(pk) => (
          <>
            <p class="hint" data-testid="plugin-proposal-pin" data-state={pk().state}>
              <span class="mono" title={`sha256:${plain(pk().sha256)}`}>
                sha256:{plain(pk().sha256).slice(0, 12)}
              </span>
              <Show when={pk().url}>
                {" "}
                <span class="muted">The project says the file is at</span>{" "}
                <span class="mono" data-testid="plugin-proposal-url">
                  {middleTruncate(plain(pk().url), 64)}
                </span>
                . That is its claim: it is not a link, and nothing is fetched.
              </Show>
            </p>
            <p class="hint" data-testid="plugin-proposal-next">
              {words().next}
            </p>
          </>
        )}
      </Show>
      <Show when={insecure()}>
        <p class="hint" role="note">
          Plugins are not turned on or declined over plain http from another computer. Open this page at an https
          address, or use <span class="mono">wei plugin decline</span> on the host.
        </p>
      </Show>
      <div class="row">
        <A class="btn small primary" href={`/environments/${enc(p.proposal.environment)}/plugins`}>
          {words().action}
          <span class="sr-only"> ({plain(p.proposal.title)})</span>
        </A>
        <button type="button" class="btn small" disabled={busy() || insecure()} onClick={() => void decline()}>
          Decline
          <span class="sr-only"> {plain(p.proposal.title)}</span>
        </button>
        <Show when={busy()}>
          <IconSpinner size={14} />
        </Show>
      </div>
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

/**
 * A machine whose Vagrantfile sets Incus options that are not on the daemon's list of safe ones. The machine is made without them; each
 * is shown with its value and the reason it is not on the list, and a person allows it (that key, with that value, for this machine) or
 * declines it. Nothing is applied until a person allows, and a Vagrantfile that changes a value asks again.
 */
export function IncusConfigCard(p: { machine: HeldMachine }) {
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const insecure = () => insecureHere();
  const name = () => plain(p.machine.machine);

  async function decide(decision: "allow" | "decline", list: IncusConfigHeld[]) {
    if (busy()) return;
    setBusy(true);
    setError(undefined);
    try {
      await decideIncusConfig(
        p.machine.env,
        p.machine.machine,
        decision,
        list.map((h) => ({ key: h.key, value: h.value })),
      );
      // Only what was all of the question is answered for this window; a rest of keys stays as a card.
      if (list.length === p.machine.held.length) markRequestAnswered(heldKey(p.machine));
      sayRequest(
        `${decision === "allow" ? "Allowed" : "Declined"}: ${list.map((h) => plain(h.key)).join(", ")} for ${name()}`,
      );
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }

  return (
    <article
      class="egress-card"
      aria-label={`The Vagrantfile of ${name()} sets Incus options that are not on the list of safe ones`}
      data-testid="incus-config-card"
    >
      <p class="egress-ask">
        <strong>{name()}</strong> <span class="muted">({plain(p.machine.env)})</span>: its Vagrantfile sets Incus
        options that are not on the list of safe ones. The machine is made without them until you allow each.
      </p>
      <ul class="plain-list egress-proposals">
        <For each={p.machine.held}>
          {(h) => (
            <li data-testid="incus-config-key">
              <div class="mono" title={`${h.key} = ${h.value}`}>
                {plain(h.key)} = {valueWords(h.value, 80)}
              </div>
              <div class="hint">
                <Badge tone="warn">{classWords(h.class)}</Badge> {plain(h.key)} {plain(h.reason)}.
              </div>
              <div class="row">
                <button
                  type="button"
                  class="btn small primary"
                  disabled={busy() || insecure()}
                  onClick={() => void decide("allow", [h])}
                >
                  Allow
                  <span class="sr-only"> {plain(h.key)}</span>
                </button>
                <button
                  type="button"
                  class="btn small"
                  disabled={busy() || insecure()}
                  onClick={() => void decide("decline", [h])}
                >
                  Decline
                  <span class="sr-only"> {plain(h.key)}</span>
                </button>
              </div>
            </li>
          )}
        </For>
      </ul>
      <Show when={insecure()}>
        <p class="hint" role="note">
          Which Incus options a machine gets is not decided over plain http from another computer. Open this page at an
          https address, or use <span class="mono">wei incus-config allow</span> on the host.
        </p>
      </Show>
      <div class="row">
        <button
          type="button"
          class="btn small"
          disabled={busy() || insecure() || p.machine.held.length < 2}
          onClick={() => void decide("decline", p.machine.held)}
        >
          Decline all
        </button>
        <Show when={busy()}>
          <IconSpinner size={14} />
        </Show>
      </div>
      <p class="hint">An allowed option reaches the machine at its next reload.</p>
      <Show when={error()}>
        {(e) => (
          <Notice tone="bad" role="alert" label="Error">
            {incusConfigChanged(e())
              ? "The Vagrantfile changed since this was shown: the list above is the new one, and nothing was changed."
              : describeError(e())}
          </Notice>
        )}
      </Show>
    </article>
  );
}
