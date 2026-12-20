// Tests of the driver's protocol with a stub backend: no browser needed. `node --test` in this folder.
import assert from "node:assert/strict";
import net from "node:net";
import { test } from "node:test";
import { keyFor, pathOf } from "./backend.mjs";
import { createServer, redact } from "./protocol.mjs";

const SECRET = "0123456789abcdef0123456789abcdef";

function stub(handlers = {}) {
  const calls = { opened: 0, closed: 0, run: [] };
  return {
    calls,
    open: () => ({ n: ++calls.opened, pending: [] }),
    problems: (st) => st.pending.splice(0),
    close: async () => void calls.closed++,
    run: async (st, cmd, args, ctl) => {
      calls.run.push([cmd, args]);
      if (handlers[cmd]) return handlers[cmd](st, args, ctl);
      if (cmd === "echo") return { echo: args };
      if (cmd === "fail") throw new Error("it failed: open http://127.0.0.1:8460/#login=SECRETTOKEN and ticket=abc123");
      if (cmd === "problem") {
        st.pending.push({ kind: "script", text: "boom" });
        return {};
      }
      throw new Error("unknown " + cmd);
    },
  };
}

async function start(backend, limits) {
  const server = createServer({ secret: SECRET, backend, limits });
  const port = await server.listen(0);
  return { server, port };
}

/** A client: sends lines, collects the lines that come back, and notices the end. */
function connect(port) {
  const sock = net.connect(port, "127.0.0.1");
  const lines = [];
  const waiting = [];
  let buf = "";
  let ended = false;
  sock.on("data", (d) => {
    buf += d;
    let i;
    while ((i = buf.indexOf("\n")) >= 0) {
      const l = buf.slice(0, i);
      buf = buf.slice(i + 1);
      const v = waiting.shift();
      if (v) v(JSON.parse(l));
      else lines.push(JSON.parse(l));
    }
  });
  const done = new Promise((r) => sock.on("close", () => ((ended = true), r())));
  sock.on("error", () => {});
  return {
    sock,
    send: (o) => sock.write(typeof o === "string" ? o + "\n" : JSON.stringify(o) + "\n"),
    next: () => (lines.length ? Promise.resolve(lines.shift()) : new Promise((r) => waiting.push(r))),
    closed: done,
    get ended() {
      return ended;
    },
  };
}

const withTimeout = (p, ms, what) =>
  Promise.race([p, new Promise((_, r) => setTimeout(() => r(new Error("timed out: " + what)), ms))]);

test("a connection that does not know the secret is closed without a reply, and the backend never hears of it", async () => {
  const b = stub();
  const { server, port } = await start(b);
  const c = connect(port);
  c.send({ hello: "wrong-secret-wrong-secret" });
  await withTimeout(c.closed, 2000, "close");
  assert.equal(b.calls.opened, 0);
  // no reply at all
  assert.equal(await Promise.race([c.next(), Promise.resolve("none")]), "none");
  const d = connect(port);
  d.send({ cmd: "echo" }); // a command before the hello
  await withTimeout(d.closed, 2000, "close 2");
  assert.equal(b.calls.run.length, 0);
  await server.close();
});

test("the secret is checked whatever its length, and a hello that is too long is dropped", async () => {
  const b = stub();
  const { server, port } = await start(b);
  const c = connect(port);
  c.send({ hello: "x".repeat(2000) });
  await withTimeout(c.closed, 2000, "close long");
  const e = connect(port);
  e.send({ hello: "" });
  await withTimeout(e.closed, 2000, "close empty");
  const f = connect(port);
  f.send("not json");
  await withTimeout(f.closed, 2000, "close junk");
  assert.equal(b.calls.opened, 0);
  await server.close();
});

test("a silent client is dropped after the time to say hello", async () => {
  const { server, port } = await start(stub(), { helloMs: 100 });
  const c = connect(port);
  await withTimeout(c.closed, 2000, "silent client");
  await server.close();
});

test("commands are answered in order, with their id", async () => {
  const b = stub({
    slow: async () => (await new Promise((r) => setTimeout(r, 80)), { slow: true }),
  });
  const { server, port } = await start(b);
  const c = connect(port);
  c.send({ hello: SECRET });
  assert.deepEqual(await c.next(), { ok: true, version: 1 });
  c.send({ id: 1, cmd: "slow" });
  c.send({ id: 2, cmd: "echo", a: 1 });
  const r1 = await c.next();
  const r2 = await c.next();
  assert.deepEqual([r1.id, r1.ok, r1.result], [1, true, { slow: true }]);
  assert.deepEqual([r2.id, r2.ok, r2.result], [2, true, { echo: { a: 1 } }]);
  c.sock.end();
  await withTimeout(c.closed, 2000, "close");
  await server.close();
});

test("an error is reported, redacted, and the connection goes on; problems travel with the reply", async () => {
  const { server, port } = await start(stub());
  const c = connect(port);
  c.send({ hello: SECRET });
  await c.next();
  c.send({ id: 1, cmd: "fail" });
  const r = await c.next();
  assert.equal(r.ok, false);
  assert.ok(!/SECRETTOKEN|abc123/.test(r.error), r.error);
  assert.match(r.error, /login=…/);
  c.send({ id: 2, cmd: "problem" });
  const p = await c.next();
  assert.deepEqual(p.problems, [{ kind: "script", text: "boom" }]);
  c.send({ id: 3, cmd: "echo" });
  assert.equal((await c.next()).ok, true);
  await server.close();
});

test("junk lines get an error; a command with no name is refused", async () => {
  const { server, port } = await start(stub());
  const c = connect(port);
  c.send({ hello: SECRET });
  await c.next();
  c.send("[1,2]");
  assert.equal((await c.next()).ok, false);
  c.send({ id: 1 });
  assert.match((await c.next()).error, /needs a name/);
  c.send({ id: 2, cmd: "../../etc" });
  assert.match((await c.next()).error, /needs a name/);
  await server.close();
});

test("a command that takes too long is answered with an error and the connection is closed", async () => {
  const b = stub({ hang: (_st, _a, _ctl) => new Promise(() => {}) });
  const { server, port } = await start(b);
  const c = connect(port);
  c.send({ hello: SECRET });
  await c.next();
  const t0 = Date.now();
  c.send({ id: 1, cmd: "hang", timeout_ms: 200 });
  const r = await withTimeout(c.next(), 3000, "reply");
  assert.equal(r.ok, false);
  assert.match(r.error, /did not finish/);
  assert.ok(Date.now() - t0 < 2000);
  await withTimeout(c.closed, 2000, "close after timeout");
  await server.close();
});

test("the time of a command is capped", async () => {
  let seen = 0;
  const b = stub({ look: (st, a, ctl) => ((seen = ctl.timeoutMs), {}) });
  const { server, port } = await start(b, { maxCommandMs: 5000 });
  const c = connect(port);
  c.send({ hello: SECRET });
  await c.next();
  c.send({ id: 1, cmd: "look", timeout_ms: 99999999 });
  await c.next();
  assert.equal(seen, 5000);
  await server.close();
});

test("a command that is too large closes the connection", async () => {
  const { server, port } = await start(stub(), { commandBytes: 1000 });
  const c = connect(port);
  c.send({ hello: SECRET });
  await c.next();
  c.send({ id: 1, cmd: "echo", pad: "x".repeat(5000) });
  const r = await c.next();
  assert.equal(r.ok, false);
  assert.match(r.error, /larger than/);
  await withTimeout(c.closed, 2000, "close");
  await server.close();
});

test("a reply that is too large is replaced by an error", async () => {
  const b = stub({ big: () => ({ blob: "y".repeat(5000) }) });
  const { server, port } = await start(b, { replyBytes: 1000 });
  const c = connect(port);
  c.send({ hello: SECRET });
  await c.next();
  c.send({ id: 1, cmd: "big" });
  const r = await c.next();
  assert.equal(r.ok, false);
  assert.match(r.error, /larger than/);
  await server.close();
});

test("when a client goes away its state is released, and only its state", async () => {
  const b = stub();
  const { server, port } = await start(b);
  const a = connect(port);
  const c = connect(port);
  a.send({ hello: SECRET });
  c.send({ hello: SECRET });
  await a.next();
  await c.next();
  a.sock.destroy();
  await withTimeout(a.closed, 2000, "a closed");
  await new Promise((r) => setTimeout(r, 50));
  assert.equal(b.calls.closed, 1);
  c.send({ id: 1, cmd: "echo" });
  assert.equal((await c.next()).ok, true);
  await server.close();
});

test("only a few connections at a time", async () => {
  const { server, port } = await start(stub(), { connections: 2 });
  const a = connect(port);
  const b = connect(port);
  a.send({ hello: SECRET });
  b.send({ hello: SECRET });
  await a.next();
  await b.next();
  const c = connect(port);
  await withTimeout(c.closed, 2000, "third connection");
  await server.close();
});

test("a server without a proper secret does not start", () => {
  assert.throws(() => createServer({ secret: "short", backend: stub() }), /secret/);
  assert.throws(() => createServer({ secret: "", backend: stub() }), /secret/);
});

test("tokens, tickets and passwords never get through redact()", () => {
  const t = redact(
    "go to http://127.0.0.1:8460/#login=abc.def and wss://h/screens/1/channel?ticket=XYZ&x=1 with Bearer abc123.def password=hunter2",
  );
  assert.ok(!/abc\.def|XYZ|abc123|hunter2/.test(t), t);
  assert.equal(pathOf("http://127.0.0.1:8460/environments/shop?ticket=XYZ#login=abc"), "/environments/shop");
  assert.equal(pathOf("about:blank"), "about:blank");
});

test("typing: the keys of a US keyboard, with Shift where a person would hold it", () => {
  assert.deepEqual(keyFor("a"), { code: "KeyA", shift: false });
  assert.deepEqual(keyFor("A"), { code: "KeyA", shift: true });
  assert.deepEqual(keyFor("$"), { code: "Digit4", shift: true });
  assert.deepEqual(keyFor("4"), { code: "Digit4", shift: false });
  assert.deepEqual(keyFor("\n"), { code: "Enter", shift: false });
  assert.deepEqual(keyFor(">"), { code: "Period", shift: true });
  assert.equal(keyFor("日"), null);
  assert.equal(keyFor("é"), null);
});
