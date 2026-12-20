// The web UI's kept terminals of the mock daemon: /web-terminals and their WebSocket, as docs/web-terminal.md and
// api/openapi.yaml describe them. A session is a toy shell that lives on in the mock while nobody looks, and shows what it
// printed (with the lines that scrolled off) to whoever attaches next.
import { randomBytes } from "node:crypto";
import { accept, wrap } from "./ws.mjs";

const MAX_PER_MACHINE = 4;
const MAX_ALL = 8;
const KEEP_BYTES = 200_000;

export function createWebTerms(h) {
  let sessions = new Map(); // id -> session
  const stats = { creates: 0, attaches: 0, ended: 0 };
  const detachMinutes = () => h.cfg().webterm_detach_minutes ?? 10;
  const iso = (t) => new Date(t).toISOString();

  const view = (s) => ({
    id: s.id,
    environment: s.environment,
    machine: s.machine,
    state: s.state,
    ...(s.exit_code !== undefined ? { exit_code: s.exit_code } : {}),
    ...(s.reason ? { reason: s.reason } : {}),
    cols: s.cols,
    rows: s.rows,
    created_at: iso(s.created),
    last_used_at: iso(s.used),
    viewers: s.socks.size,
    ...(s.state === "running" && s.socks.size === 0 && s.detached
      ? { detached_since: iso(s.detached), expires_at: iso(s.detached + detachMinutes() * 60_000) }
      : {}),
    ...(s.state !== "running" ? { kept_until: iso(s.kept ?? Date.now() + 5 * 60_000) } : {}),
    full_screen: s.full,
  });

  const prompt = (m) => `\x1b[1;32mvagrant@${m}\x1b[0m:\x1b[1;34m~\x1b[0m$ `;
  function out(s, text) {
    s.buf += text;
    if (s.buf.length > KEEP_BYTES) s.buf = s.buf.slice(-KEEP_BYTES);
    for (const k of s.socks.keys()) k.sendBinary(text);
  }
  function tell(s, obj) {
    for (const k of s.socks.keys()) k.sendText(JSON.stringify(obj));
  }

  /** The terminal ends: its viewers are told why and closed, and it stays in the list for a while. */
  function finish(s, state, why, code) {
    if (s.state !== "running") return;
    s.state = state;
    if (state === "exited") s.exit_code = code;
    else s.reason = why;
    s.kept = Date.now() + 5 * 60_000;
    s.full = false;
    stats.ended++;
    for (const k of s.socks.keys()) {
      k.sendText(JSON.stringify(state === "exited" ? { exit: code } : { ended: why }));
      k.close();
    }
    s.socks.clear();
  }

  function line(s, cmd) {
    if (s.full) {
      if (cmd === "q") {
        s.full = false;
        out(s, "\x1b[?1049l");
      } else out(s, "\x07");
      return;
    }
    const exit = /^exit(?: (\d+))?$/.exec(cmd);
    if (exit) return finish(s, "exited", "", Number(exit[1] ?? 0));
    if (cmd === "size") out(s, `${s.cols}x${s.rows}\r\n`);
    else if (cmd.startsWith("echo ")) out(s, cmd.slice(5) + "\r\n");
    else if (cmd === "ls") out(s, "\x1b[34mbin\x1b[0m  \x1b[34mshop\x1b[0m  notes.txt\r\n");
    else if (cmd === "vi") {
      s.full = true;
      out(s, "\x1b[?1049h\x1b[H~\r\n~ (vi: type q and Enter to leave)");
      return;
    } else if (/^seq \d+$/.test(cmd))
      out(s, Array.from({ length: Number(cmd.slice(4)) }, (_, i) => `line ${i + 1}`).join("\r\n") + "\r\n");
    else if (cmd) out(s, `bash: ${cmd}: command not found\r\n`);
    out(s, prompt(s.machine));
  }

  function create(env, machine, body) {
    const s = {
      id: `wterm_${randomBytes(8).toString("hex")}`,
      environment: env,
      machine,
      state: "running",
      cols: body?.cols ?? 80,
      rows: body?.rows ?? 24,
      created: Date.now(),
      used: Date.now(),
      detached: Date.now(),
      socks: new Map(), // sender -> the size that viewer asked for
      buf: `Welcome to ${machine}\r\n` + prompt(machine),
      line: "",
      full: false,
    };
    sessions.set(s.id, s);
    h.sshBegin?.(env, machine); // the daemon asks the ssh-agent service for the shell's socket
    stats.creates++;
    return s;
  }

  const ofMachine = (env, machine) =>
    [...sessions.values()]
      .filter((s) => s.environment === env && s.machine === machine)
      .sort((a, b) => a.created - b.created);
  const find = (env, machine, id) => {
    const s = sessions.get(id);
    return s && s.environment === env && s.machine === machine ? s : undefined;
  };
  const machineOf = (env, machine) => h.envByName(env)?.machines.find((x) => x.name === machine);

  /** Called whenever machine state changes. */
  function reap() {
    for (const s of sessions.values()) {
      if (s.state === "running" && machineOf(s.environment, s.machine)?.state !== "running")
        finish(s, "ended", "the machine stopped");
    }
  }

  async function dispatch(req, res, env, m, seg) {
    if (h.cfg().webterm_old) return h.apiError(res, 404, "No such endpoint.");
    const method = req.method;
    if (seg.length === 5 && method === "GET")
      return h.sync(res, {
        ...(h.cfg().webterm_no_minutes ? {} : { detach_minutes: detachMinutes() }),
        terminals: ofMachine(env.name, m.name).map(view),
      });
    if (seg.length === 5 && method === "POST") {
      const body = await h.readBody(req);
      if (m.state !== "running") return h.apiError(res, 409, "The machine isn't running.");
      const live = [...sessions.values()].filter((s) => s.state === "running");
      if (
        live.filter((s) => s.machine === m.name && s.environment === env.name).length >= MAX_PER_MACHINE ||
        live.length >= MAX_ALL
      ) {
        return h.apiError(res, 409, `There are already ${MAX_PER_MACHINE} terminals on this machine. End one first.`, {
          code: "too_many_terminals",
        });
      }
      return h.sync(res, view(create(env.name, m.name, body)), 201);
    }
    const s = find(env.name, m.name, seg[5]);
    if (!s) return h.apiError(res, 404, `No terminal named ${seg[5]}.`);
    if (seg.length === 6 && method === "GET") return h.sync(res, view(s));
    if (seg.length === 6 && method === "DELETE") {
      finish(s, "ended", "ended by a person");
      sessions.delete(s.id);
      return h.sync(res, null);
    }
    return h.apiError(res, 404, "No such endpoint.");
  }

  const handle = async (...a) => (await dispatch(...a), true);

  /** The attach WebSocket. Returns false if the URL isn't one. */
  function upgrade(req, socket, url) {
    const m = /^\/wei\/1\.0\/environments\/([^/]+)\/machines\/([^/]+)\/web-terminals\/([^/]+)\/attach$/.exec(
      url.pathname,
    );
    if (!m) return false;
    const refuse = (code, text) => socket.end(`HTTP/1.1 ${code} ${text}\r\nConnection: close\r\n\r\n`);
    const [env, machine, id] = [decodeURIComponent(m[1]), decodeURIComponent(m[2]), decodeURIComponent(m[3])];
    if (!h.hostOK(req) || h.cfg().webterm_old) return (refuse(403, "Forbidden"), true);
    const ticket = url.searchParams.get("ticket") ?? "";
    const t = h.tickets().get(ticket);
    h.tickets().delete(ticket);
    if (!t || t.exp < Date.now() || t.env !== env || t.machine !== machine) return (refuse(401, "Unauthorized"), true);
    const s = find(env, machine, id);
    if (!s) return (refuse(404, "Not Found"), true);
    if (!accept(req, socket)) return (refuse(400, "Bad Request"), true);
    stats.attaches++;
    const asked = {
      cols: Number(url.searchParams.get("cols") ?? 80),
      rows: Number(url.searchParams.get("rows") ?? 24),
    };
    const ws = wrap(socket, {
      onText(text) {
        try {
          const r = JSON.parse(text).resize;
          if (r) {
            asked.cols = r.cols;
            asked.rows = r.rows;
            settle();
          }
        } catch {}
      },
      onBinary(b) {
        if (s.state !== "running") return;
        s.used = Date.now();
        settle(); // typing applies the size that viewer last asked for
        for (const ch of b.toString("utf8")) {
          if (ch === "\r") {
            out(s, "\r\n");
            const cmd = s.line.trim();
            s.line = "";
            line(s, cmd);
          } else if (ch === "\x7f") {
            if (s.line) {
              s.line = s.line.slice(0, -1);
              out(s, "\b \b");
            }
          } else if (ch >= " ") {
            s.line += ch;
            out(s, ch);
          }
        }
      },
      onClose() {
        if (!s.socks.delete(ws)) return;
        if (s.socks.size === 0) s.detached = Date.now();
        tell(s, { viewers: s.socks.size });
      },
    });
    function settle() {
      s.cols = asked.cols;
      s.rows = asked.rows;
      for (const [k, want] of s.socks)
        if (k !== ws && (want.cols !== s.cols || want.rows !== s.rows))
          k.sendText(JSON.stringify({ size: { cols: s.cols, rows: s.rows } }));
    }
    s.socks.set(ws, asked);
    ws.sendBinary(s.buf);
    if (s.state !== "running") {
      ws.sendText(JSON.stringify(s.state === "exited" ? { exit: s.exit_code } : { ended: s.reason }));
      ws.close();
      return true;
    }
    s.used = Date.now();
    settle();
    tell(s, { viewers: s.socks.size });
    return true;
  }

  /** /__mock/webterm/...: the things the daemon does on its own. */
  function control(req, res, url, body) {
    const op = url.pathname.split("/").pop();
    const s = body?.id ? sessions.get(body.id) : undefined;
    switch (op) {
      case "state":
        return h.json(res, 200, { stats, sessions: [...sessions.values()].map((x) => ({ ...view(x), buf: x.buf })) });
      case "end":
        if (s) finish(s, "ended", body.reason ?? "ended by a person");
        return h.json(res, 200, { ok: !!s });
      case "forget":
        if (s) {
          sessions.delete(s.id);
          for (const k of s.socks.keys()) k.close(1006);
        }
        return h.json(res, 200, { ok: !!s }); // as after a daemon restart
      case "drop":
        if (s) for (const k of s.socks.keys()) k.close(1006);
        return h.json(res, 200, { ok: !!s });
      case "print":
        if (s) out(s, body.text);
        return h.json(res, 200, { ok: !!s });
      case "create":
        return h.json(res, 200, view(create(body.env, body.machine, {})));
      default:
        return h.json(res, 404, { error: "unknown control" });
    }
  }

  return {
    handle,
    upgrade,
    control,
    reap,
    reset: () => {
      sessions = new Map();
      stats.creates = stats.attaches = stats.ended = 0;
    },
  };
}
