// A small server-sent events parser. EventSource can't send an Authorization
// header, so the app reads the stream with fetch and feeds the text here.

export interface SSEMessage {
  event: string;
  data: string;
  id?: string;
  retry?: number;
}

export interface SSEParser {
  push(chunk: string): void;
  /** Drop a half-read event. Call it when the connection ends. */
  reset(): void;
}

/**
 * Follows the WHATWG rules: lines end in LF, CR or CRLF; lines starting with
 * ":" are comments; an empty line dispatches the event; `data` lines are
 * joined with LF; an event with no data lines is not dispatched.
 */
export function createSSEParser(onMessage: (m: SSEMessage) => void): SSEParser {
  let buffer = "";
  let started = false;
  let skipLF = false;
  let event = "";
  let data: string[] = [];
  let retry: number | undefined;
  let lastID: string | undefined;

  function dispatch() {
    if (data.length > 0) {
      const m: SSEMessage = {
        event: event || "message",
        data: data.join("\n"),
      };
      if (lastID !== undefined) m.id = lastID;
      if (retry !== undefined) m.retry = retry;
      onMessage(m);
    }
    event = "";
    data = [];
    retry = undefined;
  }

  function line(l: string) {
    if (l === "") return dispatch();
    if (l.startsWith(":")) return;
    const colon = l.indexOf(":");
    let field = l;
    let value = "";
    if (colon >= 0) {
      field = l.slice(0, colon);
      value = l.slice(colon + 1);
      if (value.startsWith(" ")) value = value.slice(1);
    }
    switch (field) {
      case "event":
        event = value;
        break;
      case "data":
        data.push(value);
        break;
      case "id":
        if (!value.includes("\0")) lastID = value;
        break;
      case "retry":
        if (/^\d+$/.test(value)) retry = Number(value);
        break;
    }
  }

  return {
    push(chunk) {
      if (chunk.length === 0) return;
      if (!started) {
        started = true;
        if (chunk.charCodeAt(0) === 0xfeff) chunk = chunk.slice(1);
      }
      if (skipLF) {
        skipLF = false;
        if (chunk.startsWith("\n")) chunk = chunk.slice(1);
      }
      buffer += chunk;
      let start = 0;
      for (let i = 0; i < buffer.length; i++) {
        const c = buffer.charCodeAt(i);
        if (c !== 10 && c !== 13) continue;
        line(buffer.slice(start, i));
        if (c === 13) {
          if (i + 1 < buffer.length) {
            if (buffer.charCodeAt(i + 1) === 10) i++;
          } else {
            skipLF = true;
          }
        }
        start = i + 1;
      }
      buffer = buffer.slice(start);
    },
    reset() {
      buffer = "";
      event = "";
      data = [];
      retry = undefined;
      skipLF = false;
    },
  };
}

/** The server sends a comment at least every 15 seconds, so 45 seconds of nothing means a dead connection. */
export const IDLE_TIMEOUT_MS = 45_000;

export interface StreamOptions {
  headers?: Record<string, string>;
  signal: AbortSignal;
  onOpen?: (res: Response) => void;
  onMessage: (m: SSEMessage) => void;
  fetchImpl?: typeof fetch;
  /** Give up on a connection that has sent no bytes (comments count) for this long. */
  idleTimeoutMs?: number;
  onIdle?: () => void;
}

/**
 * Reads one SSE response to its end. Throws the Response on non-2xx.
 * Returns normally when the server ends the stream or the idle watchdog fires.
 */
export async function readSSE(url: string, o: StreamOptions): Promise<void> {
  const f = o.fetchImpl ?? fetch;
  const ctl = new AbortController();
  const forward = () => ctl.abort();
  if (o.signal.aborted) ctl.abort();
  o.signal.addEventListener("abort", forward);
  let idled = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const arm = () => {
    if (!o.idleTimeoutMs) return;
    clearTimeout(timer);
    timer = setTimeout(() => {
      idled = true;
      o.onIdle?.();
      ctl.abort();
    }, o.idleTimeoutMs);
  };
  arm();
  let reader: ReadableStreamDefaultReader<Uint8Array> | undefined;
  const parser = createSSEParser(o.onMessage);
  try {
    const res = await f(url, {
      headers: { Accept: "text/event-stream", ...o.headers },
      signal: ctl.signal,
      cache: "no-store",
      // A proxy's redirect to its sign-in is shown as such, not followed to another site.
      redirect: "manual",
    });
    if (!res.ok || !res.body) throw res;
    o.onOpen?.(res);
    const decoder = new TextDecoder("utf-8");
    reader = res.body.getReader();
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      arm();
      parser.push(decoder.decode(value, { stream: true }));
    }
    parser.push(decoder.decode());
  } catch (e) {
    if (!idled || o.signal.aborted) throw e;
  } finally {
    clearTimeout(timer);
    o.signal.removeEventListener("abort", forward);
    parser.reset();
    reader?.cancel().catch(() => {});
  }
}
