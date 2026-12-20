import { createSignal } from "solid-js";
import type { QueryClient } from "@tanstack/solid-query";
import { apiURL, authHeaders, handleStatus } from "./client";
import { keepAlive, type LinkState } from "./reconnect";
import { IDLE_TIMEOUT_MS, readSSE } from "./sse";
import { applyStateEvent, setStreamLive } from "./state";
import type { Operation, StateEvent } from "./types";

const [link, setLink] = createSignal<LinkState>("stopped");
/** Connection state of the app-wide state stream, for the "reconnecting" hint. */
export const stateLink = link;

export interface StateStreamOptions {
  qc: QueryClient;
  onFinished?: (op: Operation) => void;
}

/** The one /events stream of this tab. */
export function startStateStream(o: StateStreamOptions): { stop(): void } {
  return keepAlive({
    onState: (s) => {
      setLink(s);
      setStreamLive(s === "live");
    },
    isFatal: (e) => e instanceof Response && e.status === 401,
    run: async (signal, opened) => {
      try {
        await readSSE(apiURL("/events"), {
          headers: authHeaders(),
          signal,
          onOpen: opened,
          idleTimeoutMs: IDLE_TIMEOUT_MS,
          onMessage: (m) => {
            let ev: StateEvent;
            try {
              ev = JSON.parse(m.data) as StateEvent;
            } catch {
              return;
            }
            const r = applyStateEvent(o.qc, ev);
            if (r.finished) o.onFinished?.(r.finished);
          },
        });
      } catch (e) {
        if (e instanceof Response) handleStatus(e.status, e);
        throw e;
      }
      return "retry";
    },
  });
}
