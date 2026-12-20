import { createEffect, createMemo, createSignal, For, on, onCleanup, onMount, Show } from "solid-js";
import { A } from "@solidjs/router";
import { DropdownMenu } from "@kobalte/core/dropdown-menu";
import { Tooltip } from "@kobalte/core/tooltip";
import { useQueryClient } from "@tanstack/solid-query";
import { decideEgress, isAlreadyDecided, useEgress } from "../api/egress";
import { keys } from "../api/keys";
import { ApiError, describeError } from "../api/client";
import { useEnvironments } from "../api/queries";
import type { CertUpstreamRequest, EgressAuthority, EgressPending } from "../api/types";
import { useSecond } from "../lib/clock";
import { requestsWaiting } from "../lib/requests";
import {
  alwaysChoices,
  announcement,
  attemptsText,
  type Choice,
  countdown,
  decidedText,
  decisionBody,
  isolatedMachines,
  isPluginQuestion,
  egressSpoken,
  hasUnicodeForm,
  isLookup,
  lingerWithNote,
  lingering,
  markAnswered,
  middleTruncate,
  notifyNew,
  onceWords,
  plain,
  pruneAnswered,
  pluginsAsking,
  answeredHere,
  sayEgress,
  sentence,
  setTrayOpen,
  standingNote,
  stripCount,
  titleWithCount,
  trayCards,
  trayOpen,
  waiting,
} from "../lib/egress";
import { authoritiesDown, authorityBanner, upstreamAnnouncement, waitingUpstream } from "../lib/certs";
import { count } from "../lib/words";
import { UpstreamCard } from "./CertRequests";
import { IconChevron, IconShield, IconSpinner } from "./icons";
import { Badge, EmptyLine, Notice } from "./ui";
import { PluginName } from "./PluginSource";
import { ReasonItem } from "./Reason";

const TRAY_ID = "egress-tray";

/** The requests that wait for a person, with what this window answered or heard of taken out. */
function useWaiting() {
  const q = useEgress();
  return createMemo(() => (q.data?.enabled === false ? [] : waiting(q.data?.pending)));
}

/** The requests to trust a server's authority that wait (a person answers them, so they count with the questions). */
function useUpstream() {
  const q = useEgress();
  return createMemo(() => (q.data?.enabled === false ? [] : waitingUpstream(q.data?.upstream_requests)));
}

/** The environments where inspection is refused for want of the certificate manager. */
function useAuthorities() {
  const q = useEgress();
  return createMemo(() => (q.data?.enabled === false ? [] : authoritiesDown(q.data?.authorities)));
}

/** The environment a request belongs to (the daemon says: the overview lists the requests of every environment). */
function useUpstreamEnvs() {
  return (r: CertUpstreamRequest): string | undefined => r.environment || undefined;
}

/**
 * The shield in the top bar (and the sidebar's head): the count of requests that wait, and the way to the tray. It is there while
 * the feature is on and something is isolated (the machines say so themselves, so no request for each environment), something
 * waits, or the tray is open.
 */
export function EgressShield(p: { small?: boolean }) {
  const q = useEgress();
  const envs = useEnvironments();
  const list = useWaiting();
  const upstream = useUpstream();
  const authorities = useAuthorities();
  const total = () => list().length + upstream().length;
  const isolated = () => isolatedMachines(envs.data).length;
  const visible = () =>
    q.data?.enabled === true && (total() > 0 || authorities().length > 0 || trayOpen() || isolated() > 0);
  return (
    <Show when={visible()}>
      <button
        type="button"
        class="btn icon egress-shield"
        classList={{ small: p.small, "has-count": total() > 0 }}
        aria-label={total() ? `Network access requests: ${total()} waiting` : "Network access requests: none waiting"}
        aria-expanded={trayOpen()}
        aria-controls={TRAY_ID}
        title={
          isolated() > 0
            ? `Network access requests (${count(isolated(), "machine is", "machines are")} isolated)`
            : "Network access requests"
        }
        data-isolated={isolated() > 0 ? "" : undefined}
        onClick={() => setTrayOpen(!trayOpen())}
      >
        <IconShield size={p.small ? 14 : 16} />
        <Show when={total() > 0}>
          <Badge tone="warn" class="count solid egress-count" aria-hidden="true">
            {total()}
          </Badge>
        </Show>
      </button>
    </Show>
  );
}

/** The shield that a person can see (there is one in the top bar and one in the sidebar, and only one of them is shown). */
function focusShield() {
  const buttons = [...document.querySelectorAll<HTMLElement>(".egress-shield")];
  (buttons.find((b) => b.offsetParent !== null) ?? buttons[0])?.focus();
}

/**
 * The tray of requests: a region docked at the bottom right, with a card for each machine that waits to reach a destination nobody
 * decided about. It is not a modal and not a toast (a toast vanishes, a modal blocks the work that raised the request), and it never takes
 * the focus: a screen reader hears one line when a request arrives, from a polite live region of its own, and finds the tray by
 * its landmark and by the shield. Mounted once, beside the Toaster.
 */
export function EgressPrompts() {
  const q = useEgress();
  const list = useWaiting();
  const upstream = useUpstream();
  const authorities = useAuthorities();
  const envOf = useUpstreamEnvs();
  // Keyed by id, as the questions are: a card that is made again would lose the answer it is showing.
  const upIds = createMemo(() => upstream().map((r) => r.id), [], {
    equals: (a, b) => a.length === b.length && a.every((x, i) => x === b[i]),
  });
  const cards = createMemo(() => trayCards(list(), answeredHere(), lingering()));
  const ids = createMemo(() => cards().map((c) => c.pending.id), [], {
    equals: (a, b) => a.length === b.length && a.every((x, i) => x === b[i]),
  });
  const onceSeconds = () => q.data?.settings.once_seconds ?? 300;
  let tray: HTMLElement | undefined;
  // The menus of the cards open here, in the tray: a region of the page, and not clipped by the list that scrolls.
  const [menus, setMenus] = createSignal<HTMLElement>();

  // A request that this window has not seen opens the tray, says so once, and (when a person asked for it) notifies.
  const seen = new Set<string>();
  createEffect(() => {
    const l = list();
    const fresh = l.filter((p) => !seen.has(p.id));
    for (const p of l) seen.add(p.id);
    pruneAnswered(new Set(l.map((p) => p.id)));
    if (!fresh.length) return;
    setTrayOpen(true);
    sayEgress(fresh.map((p) => announcement(p, l.length)).join(" "));
    for (const p of fresh) notifyNew(p);
  });
  // The same for a request to trust a server's authority, and for an environment where inspection becomes refused.
  const seenUpstream = new Set<string>();
  createEffect(() => {
    const l = upstream();
    const fresh = l.filter((r) => !seenUpstream.has(r.id));
    for (const r of l) seenUpstream.add(r.id);
    if (!fresh.length) return;
    setTrayOpen(true);
    sayEgress(fresh.map((r) => upstreamAnnouncement(r, list().length + l.length)).join(" "));
  });
  const seenAuthority = new Set<string>();
  createEffect(() => {
    const l = authorities();
    const now = new Set(l.map((a) => a.environment));
    for (const k of seenAuthority) if (!now.has(k)) seenAuthority.delete(k);
    const fresh = l.filter((a) => !seenAuthority.has(a.environment));
    for (const a of fresh) seenAuthority.add(a.environment);
    if (!fresh.length) return;
    setTrayOpen(true);
    sayEgress(fresh.map((a) => authorityBanner(a)).join(" "));
  });
  // When the last one is gone the tray goes with it.
  createEffect(
    on(
      () => cards().length + upstream().length + authorities().length,
      (n, was) => {
        if (n === 0 && (was ?? 0) > 0) setTrayOpen(false);
      },
    ),
  );

  // The page title says how many wait. The page sets its own title when it changes page, so the count is put back each time.
  onMount(() => {
    const titleEl = document.querySelector("title");
    let ours = false;
    const apply = () => {
      // The signatures that wait (MachineRequests) count too: one number in the title for what needs an answer now.
      const want = titleWithCount(document.title, list().length + upstream().length + requestsWaiting());
      if (document.title !== want) {
        ours = true;
        document.title = want;
      }
    };
    const watch = titleEl
      ? new MutationObserver(() => {
          if (ours) {
            ours = false;
            return;
          }
          apply();
        })
      : undefined;
    watch?.observe(titleEl!, {
      childList: true,
      characterData: true,
      subtree: true,
    });
    createEffect(() => {
      list();
      upstream();
      requestsWaiting();
      apply();
    });
    onCleanup(() => {
      watch?.disconnect();
      document.title = stripCount(document.title);
    });
  });

  // The toasts sit at the same corner: they move up by the tray's height while it is there.
  createEffect(() => {
    const el = tray;
    const root = document.documentElement;
    if (!trayOpen() || !el || typeof ResizeObserver === "undefined") {
      root.style.removeProperty("--egress-tray-h");
      return;
    }
    const ro = new ResizeObserver(() => root.style.setProperty("--egress-tray-h", `${el.offsetHeight}px`));
    ro.observe(el);
    onCleanup(() => {
      ro.disconnect();
      root.style.removeProperty("--egress-tray-h");
    });
  });

  return (
    <>
      <div class="sr-only" role="status" aria-live="polite" aria-atomic="true" data-testid="egress-announcer">
        {egressSpoken()}
      </div>
      <Show when={trayOpen()}>
        <section
          ref={tray}
          id={TRAY_ID}
          class="egress-tray"
          role="region"
          aria-label="Network access requests"
          data-testid="egress-tray"
          onKeyDown={(e) => {
            // Esc collapses the tray, except where it closes a menu.
            if (e.key !== "Escape" || e.defaultPrevented) return;
            if ((e.target as Element).closest('[role="menu"]')) return;
            setTrayOpen(false);
            focusShield();
          }}
        >
          <header class="egress-head">
            <strong>
              Network access requests
              <Show when={ids().length + upstream().length > 0}>
                {" "}
                <span class="muted">({ids().length + upstream().length})</span>
              </Show>
            </strong>
            <button type="button" class="btn small ghost" onClick={() => (setTrayOpen(false), focusShield())}>
              Collapse
            </button>
          </header>
          <For each={authorities()}>{(a) => <AuthorityBanner a={a} />}</For>
          <Show
            when={ids().length + upstream().length > 0}
            fallback={<EmptyLine>No machine is waiting for an answer.</EmptyLine>}
          >
            <ul class="plain-list mid egress-list">
              <For each={ids()}>
                {(id) => {
                  const c = () => cards().find((x) => x.pending.id === id);
                  return (
                    <Show when={c()}>
                      {(card) => (
                        <li>
                          <PromptCard
                            pending={card().pending}
                            note={card().note}
                            onceSeconds={onceSeconds()}
                            mount={menus()}
                          />
                        </li>
                      )}
                    </Show>
                  );
                }}
              </For>
              <For each={upIds()}>
                {(id) => (
                  <Show when={upstream().find((r) => r.id === id)}>
                    {(r) => (
                      <li>
                        <UpstreamCard req={r()} env={envOf(r())} />
                      </li>
                    )}
                  </Show>
                )}
              </For>
            </ul>
          </Show>
          <div ref={setMenus} class="egress-menus" />
        </section>
      </Show>
    </>
  );
}

/** A rule inspects HTTPS and the certificate manager is not running: what is refused, why, and where to look. */
function AuthorityBanner(p: { a: EgressAuthority }) {
  return (
    <Notice tone="warn" role="status" label={`HTTPS inspection in ${p.a.environment}`} testid="authority-banner">
      <p>{authorityBanner(p.a)}</p>
      <Show when={p.a.reason}>
        <p class="hint" data-testid="authority-reason">
          {plain(p.a.reason)}
        </p>
      </Show>
      <p>
        <A href={`/environments/${encodeURIComponent(p.a.environment)}/network#certs`}>Open the Certificates section</A>
      </p>
    </Notice>
  );
}

/**
 * One request, as a card: who wants what, how it reaches the internet, how long it waits, and the four answers. What the machine sent
 * (the destination, the names it looked up, the program) is text here, cut in the middle when it is long, with the whole of it in
 * the title.
 */
export function PromptCard(p: {
  pending: EgressPending;
  /** Said instead of the answers: this card is only here to say what happened to it. */
  note?: string;
  onceSeconds: number;
  /** A question that gave up: it has no countdown, and an answer makes the rule for the machine's next try. */
  gaveUp?: boolean;
  /** Where the menu and the tooltip open: inside a region of the page (the tray). Default: in the card. */
  mount?: HTMLElement;
}) {
  const now = useSecond();
  const qc = useQueryClient();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const s = () => sentence(p.pending);
  const left = () => countdown(p.pending.expires_at, now());
  const choices = () => alwaysChoices(p.pending);
  const unicode = () => hasUnicodeForm(p.pending);
  const names = () => (p.pending.names ?? []).map(plain);
  const plugin = () => isPluginQuestion(p.pending);
  let here: HTMLSpanElement | undefined;
  const mountAt = () => p.mount ?? here;

  async function choose(c: Choice) {
    if (busy() || p.note) return;
    setBusy(true);
    setError(undefined);
    try {
      await decideEgress(p.pending.environment, p.pending.id, decisionBody(p.pending, c));
      // An answer can make a rule: the environment's table asks again.
      void qc.invalidateQueries({
        queryKey: keys.egressEnv(p.pending.environment),
      });
      markAnswered(p.pending.id);
      sayEgress(decidedText(p.pending, c));
    } catch (e) {
      if (isAlreadyDecided(e)) {
        // The refusal carries the answer that stands, so the card says what was decided and not only that something was.
        const note = standingNote(e instanceof ApiError ? e.pending : undefined);
        lingerWithNote(p.pending, note);
        // The other window's answer is on its way in the stream; the card does not wait for it once its note is gone.
        markAnswered(p.pending.id);
        sayEgress(`${note}: ${s().what}`);
      } else setError(e);
    } finally {
      setBusy(false);
    }
  }

  return (
    <article
      class="egress-card"
      aria-label={`${s().who}${plugin() ? ` (plugin of ${plain(p.pending.environment)})` : ""} ${s().verb} ${s().what}`}
      data-testid="egress-card"
      data-subject={plugin() ? "plugin" : "machine"}
    >
      <p class="egress-ask">
        <strong title={s().who}>
          <Show when={plugin()} fallback={s().who}>
            <For each={pluginsAsking(p.pending)}>
              {(n, i) => (
                <>
                  <Show when={i() > 0}>, </Show>
                  <PluginName env={p.pending.environment} name={n} title={false} />
                </>
              )}
            </For>
          </Show>
        </strong>{" "}
        <span class="muted">
          ({plugin() ? "plugin of " : ""}
          {plain(p.pending.environment)})
        </span>{" "}
        {s().verb}{" "}
        <span class="mono egress-dest" title={s().what}>
          {middleTruncate(s().what)}
        </span>{" "}
        <span class="muted">({s().proto})</span>
      </p>
      <p class="hint row">
        <Show when={plugin()}>
          <Badge tone="info" data-testid="egress-plugin-badge">
            plugin
          </Badge>
        </Show>
        <Badge>via {plain(p.pending.via)}</Badge>
        <span>{attemptsText(p.pending, now())}</span>
        <Show when={!p.gaveUp}>
          <span class="egress-wait" data-over={left().over}>
            {left().text}
          </span>
        </Show>
        <Show when={p.gaveUp}>
          <span class="egress-wait" data-over="true">
            gave up waiting
          </span>
        </Show>
      </p>
      <Show when={unicode()}>
        <p class="hint">
          Written in Unicode, this reads <span class="mono">{middleTruncate(plain(p.pending.unicode), 56)}</span>, which
          is not the name that was asked for: look at both before you allow it.
        </p>
      </Show>
      <Show when={p.pending.address && !isLookup(p.pending)}>
        <p class="hint">
          Address <span class="mono">{plain(p.pending.address)}</span>
          <Show when={names().length > 0} fallback={<>: no name is known for it.</>}>
            . This machine looked up, recently:{" "}
            <span class="mono" title={names().join(", ")}>
              {middleTruncate(names().join(", "), 90)}
            </span>
            .
          </Show>
        </p>
      </Show>
      <Show when={!p.pending.address && names().length > 0 && !isLookup(p.pending)}>
        <p class="hint">
          This machine looked up recently:{" "}
          <span class="mono" title={names().join(", ")}>
            {middleTruncate(names().join(", "), 90)}
          </span>
        </p>
      </Show>
      <Show when={plain(p.pending.claimed_name ?? "")}>
        {(n) => (
          <p class="hint" data-testid="egress-claimed">
            The machine says it is connecting to{" "}
            <span class="mono" title={n()}>
              {middleTruncate(n(), 90)}
            </span>
            . That is what it wrote, not something the host looked up: an answer applies to the address
            {p.pending.address ? "" : " and port"} above, never to this name.
          </p>
        )}
      </Show>
      <Show when={!plugin() && p.pending.program}>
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
            . It is shown to you and is not checked: a program can say anything about itself.
          </p>
        )}
      </Show>
      <Show
        when={!p.note}
        fallback={
          <p class="hint" role="note" data-testid="egress-note">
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
              disabled={busy()}
              onClick={() => void choose({ kind: "once" })}
            >
              Allow once
            </Tooltip.Trigger>
            <Tooltip.Portal mount={mountAt()}>
              <Tooltip.Content class="tip">
                Allows it for {onceWords(p.onceSeconds)} (the daemon's egress.once_seconds), then asks again.
              </Tooltip.Content>
            </Tooltip.Portal>
          </Tooltip>
          <Show
            when={!plugin()}
            fallback={
              <button
                type="button"
                class="btn small"
                disabled={busy()}
                onClick={() => void choose({ kind: "always" })}
                title={`Allow this destination and port for the plugin ${s().who}, from now on`}
              >
                Allow always
              </button>
            }
          >
            <span class="egress-split" ref={here}>
              <button
                type="button"
                class="btn small"
                disabled={busy()}
                onClick={() => void choose({ kind: "always" })}
                title="Allow it for every machine of this environment, from now on"
              >
                Allow always
              </button>
              <DropdownMenu placement="top-end" modal={false}>
                <DropdownMenu.Trigger
                  class="btn small icon"
                  aria-label="Other ways to allow it always"
                  disabled={busy()}
                >
                  <IconChevron size={12} />
                </DropdownMenu.Trigger>
                <DropdownMenu.Portal mount={mountAt()}>
                  <DropdownMenu.Content class="menu egress-menu">
                    <For each={choices()}>
                      {(c) => (
                        <ReasonItem enabled={!c.disabled} reason={c.why} onSelect={() => void choose(c.choice)}>
                          {c.label}
                        </ReasonItem>
                      )}
                    </For>
                  </DropdownMenu.Content>
                </DropdownMenu.Portal>
              </DropdownMenu>
            </span>
          </Show>
          <button type="button" class="btn small" disabled={busy()} onClick={() => void choose({ kind: "deny" })}>
            Deny
          </button>
          <button
            type="button"
            class="btn small danger"
            disabled={busy()}
            onClick={() => void choose({ kind: "deny-always" })}
            title={
              plugin()
                ? `Refuse this destination and port for the plugin ${s().who}, from now on`
                : "Refuse it for every machine of this environment, from now on"
            }
          >
            Deny always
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
