import { describe, expect, it } from "vitest";
import { afterEach, vi } from "vitest";
import { createSSEParser, readSSE, type SSEMessage } from "../src/api/sse";

function parse(chunks: string[]): SSEMessage[] {
  const out: SSEMessage[] = [];
  const p = createSSEParser((m) => out.push(m));
  for (const c of chunks) p.push(c);
  return out;
}

describe("SSE parser", () => {
  it("parses a simple event", () => {
    expect(parse(['event: snapshot\ndata: {"a":1}\n\n'])).toEqual([{ event: "snapshot", data: '{"a":1}' }]);
  });

  it("defaults the event name to message", () => {
    expect(parse(["data: hi\n\n"])[0]?.event).toBe("message");
  });

  it("joins several data lines with a newline", () => {
    expect(parse(["data: a\ndata: b\n\n"])[0]?.data).toBe("a\nb");
  });

  it("handles a message split at every byte", () => {
    const text = "id: 7\nevent: step\ndata: hello\n\n";
    const out = parse([...text]);
    expect(out).toEqual([{ event: "step", data: "hello", id: "7" }]);
  });

  it("accepts CRLF and bare CR line endings", () => {
    expect(parse(["data: a\r\n\r\ndata: b\r\rdata: c\n\n"]).map((m) => m.data)).toEqual(["a", "b", "c"]);
  });

  it("does not treat a CRLF split across chunks as two line ends", () => {
    expect(parse(["data: a\r", "\ndata: b\r\n", "\r\n"]).map((m) => m.data)).toEqual(["a\nb"]);
  });

  it("ignores comments and keep-alives", () => {
    expect(parse([": ping\n\n", "data: x\n\n"])).toEqual([{ event: "message", data: "x" }]);
  });

  it("does not dispatch an event without data", () => {
    expect(parse(["event: nothing\n\n"])).toEqual([]);
  });

  it("strips only one leading space from the value", () => {
    expect(parse(["data:  two\n\n"])[0]?.data).toBe(" two");
    expect(parse(["data:none\n\n"])[0]?.data).toBe("none");
  });

  it("keeps the last event id for later events", () => {
    const out = parse(["id: 1\ndata: a\n\n", "data: b\n\n"]);
    expect(out.map((m) => m.id)).toEqual(["1", "1"]);
  });

  it("reads retry only when it is digits", () => {
    expect(parse(["retry: 1500\ndata: a\n\n"])[0]?.retry).toBe(1500);
    expect(parse(["retry: soon\ndata: a\n\n"])[0]?.retry).toBeUndefined();
  });

  it("drops a leading byte order mark", () => {
    expect(parse(["﻿data: a\n\n"])[0]?.data).toBe("a");
  });

  it("drops an unfinished event on reset", () => {
    const out: SSEMessage[] = [];
    const p = createSSEParser((m) => out.push(m));
    p.push("data: half\n");
    p.reset();
    p.push("data: whole\n\n");
    expect(out.map((m) => m.data)).toEqual(["whole"]);
  });
});

describe("readSSE", () => {
  function streamOf(chunks: Uint8Array[]): Response {
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        chunks.forEach((x) => c.enqueue(x));
        c.close();
      },
    });
    return new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } });
  }

  it("reassembles UTF-8 characters split across network chunks", async () => {
    const bytes = new TextEncoder().encode('data: {"t":"héllo 日本 🎉"}\n\n');
    const chunks = [...bytes].map((b) => new Uint8Array([b]));
    const got: string[] = [];
    await readSSE("/x", {
      signal: new AbortController().signal,
      fetchImpl: (async () => streamOf(chunks)) as unknown as typeof fetch,
      onMessage: (m) => got.push(m.data),
    });
    expect(got).toEqual(['{"t":"héllo 日本 🎉"}']);
  });

  it("throws the response for non-2xx so callers can read the status", async () => {
    const f = (async () => new Response("no", { status: 401 })) as unknown as typeof fetch;
    await expect(
      readSSE("/x", { signal: new AbortController().signal, fetchImpl: f, onMessage: () => {} }),
    ).rejects.toMatchObject({ status: 401 });
  });

  it("sends the headers it is given", async () => {
    let seen: HeadersInit | undefined;
    const f = (async (_u: string, init: RequestInit) => {
      seen = init.headers;
      return streamOf([]);
    }) as unknown as typeof fetch;
    await readSSE("/x", {
      signal: new AbortController().signal,
      fetchImpl: f,
      headers: { Authorization: "Bearer t" },
      onMessage: () => {},
    });
    expect(seen).toMatchObject({ Authorization: "Bearer t", Accept: "text/event-stream" });
  });

  describe("idle watchdog", () => {
    afterEach(() => vi.useRealTimers());

    function silentStream(signal: AbortSignal, first?: string): Response {
      const body = new ReadableStream<Uint8Array>({
        start(c) {
          if (first) c.enqueue(new TextEncoder().encode(first));
          signal.addEventListener("abort", () => c.error(new DOMException("aborted", "AbortError")));
        },
      });
      return new Response(body, { status: 200 });
    }

    it("ends a connection that has been silent too long, so the caller reconnects", async () => {
      vi.useFakeTimers();
      let idle = 0;
      const f = (async (_u: string, init: RequestInit) =>
        silentStream(init.signal!, ": hi\n\n")) as unknown as typeof fetch;
      const done = readSSE("/x", {
        signal: new AbortController().signal,
        fetchImpl: f,
        idleTimeoutMs: 45_000,
        onIdle: () => idle++,
        onMessage: () => {},
      });
      await vi.advanceTimersByTimeAsync(44_000);
      expect(idle).toBe(0);
      await vi.advanceTimersByTimeAsync(2_000);
      await expect(done).resolves.toBeUndefined();
      expect(idle).toBe(1);
    });

    it("counts comment lines as life", async () => {
      vi.useFakeTimers();
      let ctrl!: ReadableStreamDefaultController<Uint8Array>;
      const f = (async (_u: string, init: RequestInit) => {
        const body = new ReadableStream<Uint8Array>({
          start(c) {
            ctrl = c;
            init.signal!.addEventListener("abort", () => c.error(new DOMException("aborted", "AbortError")));
          },
        });
        return new Response(body, { status: 200 });
      }) as unknown as typeof fetch;
      let idle = 0;
      const ac = new AbortController();
      const done = readSSE("/x", {
        signal: ac.signal,
        fetchImpl: f,
        idleTimeoutMs: 45_000,
        onIdle: () => idle++,
        onMessage: () => {},
      });
      for (let i = 0; i < 5; i++) {
        await vi.advanceTimersByTimeAsync(15_000);
        ctrl.enqueue(new TextEncoder().encode(": ping\n\n"));
      }
      expect(idle).toBe(0);
      ac.abort();
      await expect(done).rejects.toBeDefined();
    });

    it("a caller's own abort is still an error, not an idle end", async () => {
      const ac = new AbortController();
      const f = (async (_u: string, init: RequestInit) => silentStream(init.signal!)) as unknown as typeof fetch;
      const done = readSSE("/x", { signal: ac.signal, fetchImpl: f, idleTimeoutMs: 45_000, onMessage: () => {} });
      await Promise.resolve();
      ac.abort();
      await expect(done).rejects.toBeDefined();
    });
  });
});
