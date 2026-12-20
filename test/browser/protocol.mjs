// The driver's wire protocol: one JSON object per line over TCP, after a secret.
//
// The driver listens on the loopback of whatever network it shares with the test runner, and everything in that
// network can connect to it, so the first line of every connection must be {"hello": "<secret>"}. A connection that
// does not say it in time, says it wrongly or says too much is closed without a word.
//
// After that the client sends commands, one at a time:
//   {"id": 7, "cmd": "click", "timeout_ms": 10000, ...arguments}
// and gets exactly one reply per command, in order:
//   {"id": 7, "ok": true, "result": {...}, "problems": [...]}
//   {"id": 7, "ok": false, "error": "...", "problems": [...]}
//
// Everything is bounded: the size of a command line, the size of a reply, the time of a command, the number of
// connections and the time before a silent client is dropped. A command that outlives its time limit is answered with
// an error, and the connection is then closed: a backend that is stuck must not be sent more work.
//
// The backend (backend.mjs, or a stub in the tests) does the work:
//   backend.open(conn)                  -> state kept per connection
//   backend.run(st, cmd, args, ctl)  -> result (ctl.signal aborts when the time is up)
//   backend.problems(state)             -> problems seen since the last call (and forgets them)
//   backend.close(state)                -> release everything the connection made

import crypto from "node:crypto";
import net from "node:net";

export const LIMITS = {
  helloBytes: 512,
  commandBytes: 256 * 1024,
  replyBytes: 48 * 1024 * 1024,
  helloMs: 5_000,
  defaultCommandMs: 30_000,
  maxCommandMs: 300_000,
  connections: 4,
};

function sameSecret(a, b) {
  const x = crypto.createHash("sha256").update(String(a)).digest();
  const y = crypto.createHash("sha256").update(String(b)).digest();
  return crypto.timingSafeEqual(x, y);
}

/** Never lets a secret, a login token or a ticket through into a message. */
export function redact(text) {
  return String(text)
    .replace(/(login|ticket|token|password)=[^&\s"'<>#]+/gi, "$1=…")
    .replace(/Bearer\s+[A-Za-z0-9._~+/=-]+/g, "Bearer …");
}

export function createServer({ secret, backend, limits = {}, log = () => {}, onIdle, onBusy }) {
  if (!secret || String(secret).length < 16) throw new Error("the driver needs a secret of at least 16 characters");
  const lim = { ...LIMITS, ...limits };
  const conns = new Set();
  const server = net.createServer((sock) => serve(sock));

  function serve(sock) {
    sock.setNoDelay(true);
    if (conns.size >= lim.connections) {
      sock.destroy();
      return;
    }
    conns.add(sock);
    onBusy?.();
    let buf = Buffer.alloc(0);
    let authed = false;
    let state = null;
    let chain = Promise.resolve();
    let dead = false;
    const bye = () => {
      if (dead) return;
      dead = true;
      conns.delete(sock);
      clearTimeout(helloTimer);
      sock.destroy();
      const st = state;
      state = null;
      if (st) chain = chain.then(() => backend.close(st)).catch((e) => log("closing: " + redact(e?.message ?? e)));
      if (conns.size === 0) onIdle?.();
    };
    const helloTimer = setTimeout(bye, lim.helloMs);
    sock.on("error", bye);
    sock.on("close", bye);
    sock.on("data", (chunk) => {
      if (dead) return;
      buf = buf.length ? Buffer.concat([buf, chunk]) : chunk;
      for (;;) {
        const nl = buf.indexOf(10);
        const max = authed ? lim.commandBytes : lim.helloBytes;
        if (nl < 0) {
          if (buf.length > max) return authed ? tooBig() : bye();
          return;
        }
        if (nl > max) return authed ? tooBig() : bye();
        const line = buf.subarray(0, nl).toString("utf8");
        buf = buf.subarray(nl + 1);
        if (!authed) {
          let hello;
          try {
            hello = JSON.parse(line);
          } catch {
            return bye();
          }
          if (!hello || typeof hello.hello !== "string" || !sameSecret(hello.hello, secret)) return bye();
          authed = true;
          clearTimeout(helloTimer);
          state = backend.open(sock);
          reply({ ok: true, version: 1 });
          continue;
        }
        chain = chain.then(() => command(line));
      }
    });

    function reply(obj) {
      let text = JSON.stringify(obj) + "\n";
      if (Buffer.byteLength(text) > lim.replyBytes) {
        text =
          JSON.stringify({
            id: obj.id,
            ok: false,
            error: `the reply is larger than ${lim.replyBytes} bytes and was dropped`,
          }) + "\n";
      }
      if (!dead) sock.write(text);
    }
    function tooBig() {
      reply({ ok: false, error: `a command is larger than ${lim.commandBytes} bytes` });
      bye();
    }

    async function command(line) {
      const st = state;
      if (dead || !st) return;
      let msg;
      try {
        msg = JSON.parse(line);
        if (!msg || typeof msg !== "object" || Array.isArray(msg)) throw new Error("not an object");
      } catch {
        reply({ ok: false, error: "a command must be one JSON object per line" });
        return;
      }
      const { id, cmd, timeout_ms, ...args } = msg;
      if (typeof cmd !== "string" || !/^[a-z_]{1,32}$/.test(cmd)) {
        reply({ id, ok: false, error: "a command needs a name" });
        return;
      }
      let ms = Number(timeout_ms ?? lim.defaultCommandMs);
      if (!Number.isFinite(ms) || ms <= 0) ms = lim.defaultCommandMs;
      ms = Math.min(ms, lim.maxCommandMs);
      const ctl = new AbortController();
      let timer;
      const timeout = new Promise((_, rej) => {
        timer = setTimeout(() => {
          ctl.abort();
          rej(
            Object.assign(new Error(`the command ${cmd} did not finish in ${Math.round(ms / 1000)} s`), {
              timedOut: true,
            }),
          );
        }, ms);
      });
      try {
        const result = await Promise.race([backend.run(st, cmd, args, { signal: ctl.signal, timeoutMs: ms }), timeout]);
        reply({ id, ok: true, result: result ?? {}, problems: backend.problems(st) });
      } catch (e) {
        let problems = [];
        try {
          problems = backend.problems(st);
        } catch {}
        reply({ id, ok: false, error: redact(e?.message ?? e), problems });
        if (e?.timedOut) bye();
      } finally {
        clearTimeout(timer);
      }
    }
  }

  return {
    listen(port, host = "127.0.0.1") {
      return new Promise((resolve, reject) => {
        server.once("error", reject);
        server.listen(port, host, () => resolve(server.address().port));
      });
    },
    close() {
      for (const c of conns) c.destroy();
      return new Promise((r) => server.close(r));
    },
    connections: () => conns.size,
  };
}
