import { createSignal } from "solid-js";

// What the tray of requests from machines (signatures to confirm, tools an AI agent was asked to be given) remembers in this window, as
// signals: the tray's own state, the answers this window gave, the cards that stay a moment to say what became of them, the one
// live line a screen reader hears, and how many requests wait (the page's title adds them to the network requests').

const [open, setOpen] = createSignal(false);
/** Whether the tray is showing its cards (it opens when a signature is asked for, and a person collapses it). */
export const requestsOpen = open;
export const setRequestsOpen = setOpen;

const [waitingCount, setWaitingCount] = createSignal(0);
/** How many requests of this kind wait for a person now. */
export const requestsWaiting = waitingCount;
export const setRequestsWaiting = setWaitingCount;

const [answered, setAnswered] = createSignal<ReadonlySet<string>>(new Set<string>());
/** The requests that this window answered: their cards go at once, and not when the event says the same. */
export const requestsAnswered = answered;
export function markRequestAnswered(id: string) {
  setAnswered((s) => new Set(s).add(id));
}
/** Forget the answers of requests that the daemon does not list any more (so the set does not grow). */
export function pruneRequestsAnswered(listed: ReadonlySet<string>) {
  const cur = answered();
  if ([...cur].every((id) => listed.has(id))) return;
  setAnswered(new Set<string>([...cur].filter((id) => listed.has(id))));
}

export interface LingeringRequest<T> {
  item: T;
  note: string;
}
const [linger, setLinger] = createSignal<LingeringRequest<{ id: string }>[]>([]);
export const lingeringRequests = linger;
/** A card that stays a moment longer to say what happened to it (answered in another window), then goes. */
export function lingerRequestWithNote(item: { id: string }, note: string, ms = 3500) {
  setLinger((l) => [...l.filter((x) => x.item.id !== item.id), { item, note }]);
  // The stream may have taken the last card, and the tray with it, before the refusal came: it opens to say what became of the request.
  setOpen(true);
  setTimeout(() => setLinger((l) => l.filter((x) => x.item.id !== item.id)), ms);
}

const [spoken, setSpoken] = createSignal("");
/** What the live region says now. */
export const requestsSpoken = spoken;
export function sayRequest(text: string) {
  // Cleared first, so that the same words said twice are heard twice.
  setSpoken("");
  queueMicrotask(() => setSpoken(text));
}

export function resetRequestsWindow() {
  setOpen(false);
  setWaitingCount(0);
  setAnswered(new Set<string>());
  setLinger([]);
  setSpoken("");
}

const [removedHere, setRemovedHere] = createSignal<string>();
/**
 * The environment that this window is removing (set before the request, cleared when it fails). The environment's page leaves for the
 * Overview when the environment is gone and it is this one: the dialog that asked can be gone by then (the stream says so first).
 */
export const removingEnvironment = removedHere;
export const setRemovingEnvironment = setRemovedHere;
