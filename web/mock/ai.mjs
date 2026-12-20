// Terminals and screens that AI clients hold, and the tokens of the MCP endpoint, as the daemon's API shows them.
// Sessions are made by test controls (/__mock/ai/...), not by an MCP client.
import { randomBytes } from "node:crypto";
import { accept, wrap } from "./ws.mjs";

const iso = (ms) => new Date(Date.now() + ms).toISOString();
const SCREEN =
  "\x1b[2J\x1b[H\x1b[1;32mvagrant@web\x1b[0m:\x1b[1;34m~\x1b[0m$ make test\r\n\x1b[32mok\x1b[0m   shop/cart   0.42s\r\n\x1b[31mFAIL\x1b[0m shop/pay    1.10s\r\n\x1b[1;32mvagrant@web\x1b[0m:\x1b[1;34m~\x1b[0m$ ";

export const TOKENS = () => [
  {
    id: "0a1b2c3d4e5f6071",
    name: "laptop",
    environments: ["shop", "blog"],
    allow: ["terminal", "screen"],
    created_at: iso(-86400_000 * 3),
    expires_at: iso(86400_000 * 27),
    last_used_at: iso(-120_000),
  },
  {
    id: "1b2c3d4e5f607182",
    name: "ci",
    environments: ["*"],
    allow: ["terminal"],
    created_at: iso(-86400_000 * 40),
    expires_at: iso(-86400_000 * 10),
  },
  {
    id: "2c3d4e5f60718293",
    name: "<img src=x onerror=alert(1)>" + String.fromCharCode(0x202e) + "evil",
    environments: ["shop"],
    allow: ["terminal"],
    created_at: iso(-3600_000),
    expires_at: iso(86400_000 * 29),
  },
];

export function createAi(h) {
  let sessions = new Map(); // id -> session
  let tickets = new Map();
  let tokens = TOKENS();
  let screens = new Map(); // id -> screen an AI client holds

  const screenView = (s) => ({
    id: s.id,
    environment: s.environment,
    machine: s.machine,
    kind: s.kind,
    owner: s.owner,
    client: s.client,
    state: s.state,
    ...(s.reason ? { reason: s.reason } : {}),
    ...(s.width ? { width: s.width, height: s.height } : {}),
    created_at: s.created_at,
    last_used_at: s.last_used_at,
    ...(s.state !== "open" ? { kept_until: iso(240_000) } : {}),
    ...(h.watcherCount?.(s.id) ? { watchers: h.watcherCount(s.id) } : {}),
    ...(s.clipboard_read_ago_ms !== undefined ? { clipboard_read_at: iso(-s.clipboard_read_ago_ms) } : {}),
  });
  function endScreen(s, why) {
    if (s.state !== "open") return;
    s.state = "ended";
    s.reason = why;
    // The people watching it are told with the daemon's own close code and words.
    h.watchersEnd?.(s.id, 4010, `The AI client has finished with the screen (${why}).`);
  }
  /** The open screen of this kind that an AI client holds, for the screens API to refuse a person who doesn't take over. */
  const heldScreen = (env, machine, kind) =>
    [...screens.values()].find(
      (s) => s.state === "open" && s.environment === env && s.machine === machine && s.kind === kind,
    );

  const view = (s) => ({
    id: s.id,
    environment: s.environment,
    machine: s.machine,
    owner: s.owner,
    client: s.client,
    state: s.state,
    ...(s.exit_code !== undefined ? { exit_code: s.exit_code } : {}),
    ...(s.reason ? { reason: s.reason } : {}),
    cols: s.cols,
    rows: s.rows,
    created_at: s.created_at,
    last_used_at: s.last_used_at,
    position: s.position,
    controller: s.holder ? "person" : "client",
    watchers: s.watchers.size,
    ...(s.state !== "running" ? { kept_until: iso(240_000) } : {}),
  });

  const tell = (s, msg) => {
    for (const w of s.watchers) w.sendText(JSON.stringify(msg));
  };
  const out = (s, text) => {
    s.position += text.length;
    for (const w of s.watchers) w.sendBinary(text);
  };

  function end(s, state, why) {
    if (s.state !== "running") return;
    s.state = state;
    if (state === "exited") s.exit_code = why;
    else s.reason = why;
    for (const w of s.watchers) {
      w.sendText(JSON.stringify(state === "exited" ? { exit: why } : { ended: why }));
      w.close(1000);
    }
    s.watchers.clear();
    s.holder = undefined;
  }

  /** The machine stopped or went away: the daemon ends the terminals in it. */
  function reap() {
    for (const s of sessions.values()) {
      const m = h.envByName(s.environment)?.machines.find((x) => x.name === s.machine);
      if (s.state === "running" && m?.state !== "running") end(s, "ended", "the machine stopped");
    }
    for (const s of screens.values()) {
      const m = h.envByName(s.environment)?.machines.find((x) => x.name === s.machine);
      if (s.state === "open" && m?.state !== "running") endScreen(s, "the machine stopped");
    }
  }

  async function handle(req, res, path, method) {
    if (path === "/terminal-sessions" && method === "GET")
      return (h.sync(res, { sessions: [...sessions.values()].map(view) }), true);
    let m = /^\/terminal-sessions\/(term_[0-9a-f]{16})(\/:watch-ticket)?$/.exec(path);
    if (m) {
      const s = sessions.get(m[1]);
      if (!s) return (h.apiError(res, 404, `no terminal session "${m[1]}"`), true);
      if (m[2]) {
        if (method !== "POST") return false;
        const token = randomBytes(16).toString("base64url");
        tickets.set(token, { id: s.id, exp: Date.now() + 30_000 });
        return (h.sync(res, { token, expires_at: iso(30_000) }), true);
      }
      if (method === "GET") return (h.sync(res, view(s)), true);
      if (method === "DELETE") {
        end(s, "ended", "closed");
        return (h.sync(res, null), true);
      }
      return false;
    }
    if (path === "/mcp/screens" && method === "GET")
      return (h.sync(res, { screens: [...screens.values()].map(screenView) }), true);
    const sm = /^\/mcp\/screens\/(scr_[0-9a-f]{16})$/.exec(path);
    if (sm) {
      if (method !== "DELETE") return false;
      const s = screens.get(sm[1]);
      if (!s) return (h.apiError(res, 404, `no screen "${sm[1]}"`), true);
      endScreen(s, "a person closed it"); // ending one that has ended is not an error
      s.closes++;
      return (h.sync(res, null), true);
    }
    if (path === "/mcp/tokens") {
      if (method === "GET") return (h.sync(res, { tokens }), true);
      return (h.apiError(res, 403, "Tokens are made on the Unix socket only: use `wei mcp token create`."), true);
    }
    if (/^\/mcp\/tokens\/[0-9a-f]{16}$/.test(path) && method === "DELETE")
      return (h.apiError(res, 403, "Tokens are revoked on the Unix socket only: use `wei mcp token revoke`."), true);
    return false;
  }

  /** `/wei/1.0/terminal-sessions/ID/watch?ticket=T` */
  function upgrade(req, socket, url) {
    const m = /^\/wei\/1\.0\/terminal-sessions\/(term_[0-9a-f]{16})\/watch$/.exec(url.pathname);
    if (!m) return false;
    const refuse = (code, text) => socket.end(`HTTP/1.1 ${code} ${text}\r\nConnection: close\r\n\r\n`);
    if (!h.hostOK(req)) return (refuse(403, "Forbidden"), true);
    const t = tickets.get(url.searchParams.get("ticket") ?? "");
    tickets.delete(url.searchParams.get("ticket") ?? "");
    const s = sessions.get(m[1]);
    if (!t || t.exp < Date.now() || t.id !== m[1] || !s) return (refuse(401, "Unauthorized"), true);
    if (!accept(req, socket)) return (refuse(400, "Bad Request"), true);
    const ws = wrap(socket, {
      onText(text) {
        let msg;
        try {
          msg = JSON.parse(text);
        } catch {
          return;
        }
        if (msg.take_over && s.state === "running" && !s.holder) {
          s.holder = ws;
          s.takeovers++;
          tell(s, { controller: "person" });
        } else if (msg.release && s.holder === ws) {
          s.holder = undefined;
          tell(s, { controller: "client" });
        }
      },
      onBinary(b) {
        if (s.holder !== ws) return; // a watcher that doesn't hold it is ignored
        const t = b.toString("utf8");
        s.typed.push(t);
        out(s, t === "\r" ? "\r\n" : t);
      },
      onClose() {
        s.watchers.delete(ws);
        if (s.holder === ws) {
          s.holder = undefined;
          tell(s, { controller: "client" });
        }
      },
    });
    s.watchers.add(ws);
    if (s.state === "running") {
      ws.sendBinary(SCREEN);
    } else {
      ws.sendBinary(SCREEN);
      ws.sendText(JSON.stringify(s.state === "exited" ? { exit: s.exit_code } : { ended: s.reason }));
      ws.close(1000);
    }
    return true;
  }

  async function control(req, res, url, body) {
    const path = url.pathname.slice("/__mock/ai/".length);
    if (path === "session") {
      const id = `term_${randomBytes(8).toString("hex")}`;
      const s = {
        id,
        environment: body.environment ?? "shop",
        machine: body.machine ?? "web",
        owner: body.owner ?? "token:0a1b2c3d4e5f6071",
        client: body.client ?? "Claude Code",
        state: "running",
        cols: body.cols ?? 100,
        rows: body.rows ?? 28,
        created_at: iso(-600_000),
        last_used_at: iso(-20_000),
        position: 4096,
        watchers: new Set(),
        holder: undefined,
        typed: [],
        takeovers: 0,
      };
      sessions.set(id, s);
      if (body.state === "exited") end(s, "exited", body.exit_code ?? 0);
      else if (body.state === "ended") end(s, "ended", body.reason ?? "idle for 30 minutes");
      return h.json(res, 200, { id });
    }
    if (path === "screen") {
      const id = `scr_${randomBytes(8).toString("hex")}`;
      const s = {
        id,
        environment: body.environment ?? "shop",
        machine: body.machine ?? "web",
        kind: body.kind ?? "desktop",
        owner: body.owner ?? "token:0a1b2c3d4e5f6071",
        client: body.client ?? "Claude Code",
        state: "open",
        width: body.width,
        height: body.height,
        closes: 0,
        created_at: iso(-300_000),
        last_used_at: iso(-15_000),
        clipboard_read_ago_ms: body.clipboard_read_ago_ms,
      };
      screens.set(id, s);
      // An AI client that takes the screen over from a person who has it open: that person's session ends with 4001.
      if (body.takes_over)
        h.personsEnd?.(
          s.environment,
          s.machine,
          s.kind,
          `an AI client (${String(s.client).slice(0, 64)}) took the ${s.kind} over`,
        );
      if (body.state === "ended") endScreen(s, body.reason ?? "idle for 10 minutes");
      return h.json(res, 200, { id });
    }
    if (path === "screens")
      return h.json(
        res,
        200,
        [...screens.values()].map((s) => ({ ...screenView(s), closes: s.closes })),
      );
    if (path === "screen-clipboard" && screens.has(body.id)) {
      screens.get(body.id).clipboard_read_ago_ms = body.ago_ms ?? 0;
      return h.json(res, 200, { ok: true });
    }
    if (path === "screen-end" && screens.has(body.id)) {
      endScreen(screens.get(body.id), body.reason ?? "the client closed it");
      return h.json(res, 200, { ok: true });
    }
    if (path === "state") {
      return h.json(
        res,
        200,
        [...sessions.values()].map((s) => ({ ...view(s), typed: s.typed, takeovers: s.takeovers })),
      );
    }
    const s = sessions.get(body.id);
    if (path === "output" && s) {
      out(s, body.text);
      return h.json(res, 200, { ok: true });
    }
    if (path === "end" && s) {
      end(s, "ended", body.reason ?? "closed");
      return h.json(res, 200, { ok: true });
    }
    // The AI client types: refused while a person has the keyboard.
    if (path === "client-send" && s) {
      if (s.holder) return h.json(res, 409, { error: "a person has the keyboard of this terminal" });
      s.last_used_at = iso(0);
      out(s, body.text);
      return h.json(res, 200, { ok: true });
    }
    if (path === "tokens") {
      tokens = body.tokens ?? [];
      return h.json(res, 200, { ok: true });
    }
    return h.json(res, 404, { error: "unknown ai control" });
  }

  function reset() {
    for (const s of sessions.values()) {
      for (const w of s.watchers)
        try {
          w.close(1001);
        } catch {}
    }
    sessions = new Map();
    tickets = new Map();
    tokens = TOKENS();
    screens = new Map();
  }

  /** A person opened the screen with take_over: the client's use ends, and its next call is told so. */
  function takeOverScreen(env, machine, kind, why) {
    const s = heldScreen(env, machine, kind);
    // The watchers hear that a person took it over (4011), not that the client has finished.
    if (s) {
      h.watchersEnd?.(s.id, 4011, "A person took the screen over.");
      endScreen(s, why);
      s.takenOver = true;
    }
  }

  return { handle, upgrade, control, reap, reset, heldScreen, takeOverScreen };
}
