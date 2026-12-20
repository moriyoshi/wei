import { apiURL, authHeaders, handleStatus } from "./client";
import { keepAlive, type LinkState } from "./reconnect";
import { IDLE_TIMEOUT_MS, readSSE } from "./sse";
import type { OperationEvent } from "./types";

export interface OperationWatch {
  onEvent(ev: OperationEvent): void;
  onState?(s: LinkState): void;
  /** Another view took the tab's one operation stream. */
  onSuperseded?(): void;
}

let active: { stop(): void; superseded(): void } | null = null;

/**
 * Follow one operation. A tab holds at most one operation stream (plus the
 * state stream), because browsers allow only six HTTP/1.1 connections per
 * host. Starting a new watch ends the previous one.
 */
export function watchOperation(id: string, w: OperationWatch): () => void {
  active?.superseded();
  let lastID: string | undefined;
  let finished = false;
  const ka = keepAlive({
    onState: w.onState,
    isFatal: (e) => e instanceof Response && (e.status === 401 || e.status === 404),
    run: async (signal, opened) => {
      try {
        await readSSE(apiURL(`/operations/${encodeURIComponent(id)}/events`), {
          headers: {
            ...authHeaders(),
            ...(lastID ? { "Last-Event-ID": lastID } : {}),
          },
          signal,
          onOpen: opened,
          idleTimeoutMs: IDLE_TIMEOUT_MS,
          onMessage: (m) => {
            if (m.id) lastID = m.id;
            let ev: OperationEvent;
            try {
              ev = JSON.parse(m.data) as OperationEvent;
            } catch {
              return;
            }
            if (ev.kind === "done") finished = true;
            w.onEvent(ev);
          },
        });
      } catch (e) {
        if (e instanceof Response) handleStatus(e.status, e);
        throw e;
      }
      return finished ? "stop" : "retry";
    },
  });
  const handle = {
    stop: ka.stop,
    superseded: () => {
      ka.stop();
      w.onSuperseded?.();
    },
  };
  active = handle;
  return () => {
    ka.stop();
    if (active === handle) active = null;
  };
}
