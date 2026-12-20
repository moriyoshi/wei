// The screens of the mock daemon: the listing, sessions, the desktop's apps, and the channel WebSockets.
//
// The pictures come from a real scripted SPICE server, internal/screen/scriptspice/serve, which the mock
// starts as a child process and forwards each channel to. Build it with `npm run screen-mock`. Without it
// everything except the channels works, and a channel is refused with a 502 that says so.
import { spawn } from "node:child_process";
import { readFileSync } from "node:fs";

/** The daemon's list of keyboard layouts, as it answers (737 of them, from the daemon's own data). */
export const KEYBOARD_LAYOUTS = JSON.parse(readFileSync(new URL("./keyboard-layouts.json", import.meta.url), "utf8"));
const LAYOUT_IDS = new Set(KEYBOARD_LAYOUTS.layouts.map((l) => l.id));
import { randomBytes } from "node:crypto";
import { relayRecorder } from "./relaystats.mjs";
import { existsSync } from "node:fs";
import { createServer, request as httpRequest } from "node:http";
import { connect } from "node:net";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const BIN = join(dirname(fileURLToPath(import.meta.url)), "..", ".screen-mock", "serve");
const SIDE_TICKET = "T1";
const KINDS = ["console", "desktop"];

/** What the guest says about its apps. Everything here is untrusted, and some of it is hostile on purpose. */
export const APPS = {
  default: [
    { id: "foot.desktop", name: "Terminal", comment: "A fast terminal emulator" },
    { id: "firefox.desktop", name: "Web Browser", comment: "Browse the web" },
    { id: "gedit.desktop", name: "Text Editor", comment: "Edit text files" },
    { id: "calc.desktop", name: "Calculator" },
  ],
  empty: [],
  evil: [
    {
      id: "evil1.desktop",
      name: "<img src=x onerror=alert(1)>Bad‮elif.txt\u0007\u001b[31mred",
      comment: "<script>alert(2)</script>\u0000hidden​ text",
    },
    { id: "evil2.desktop", name: "N".repeat(400), comment: "C".repeat(2000) },
    { id: "evil3.desktop", name: "\u0001\u0002\u0003", comment: "‮⁦" },
  ],
  many: Array.from({ length: 260 }, (_, i) => ({
    id: `app${i}.desktop`,
    name: `App ${String(i).padStart(3, "0")}`,
    comment: `Number ${i}`,
  })),
};

// ---- the windows of a desktop: what the guest agent answers, as the fake guest in internal/screen/screentest does ----

/** Programs the fake has: a command is a window unless its name says otherwise (the names are the fake's own). */
const COMMAND_NO_WINDOW = "sleep"; // runs, shows nothing
const COMMAND_ENDS = "true"; // ends at once, status 0
const COMMAND_FAILS = "false"; // ends at once, status 1, one line of output
const FAILS_OUTPUT = "false: it was told to fail\n";

function newWindows() {
  return { wins: [], rev: 1, nextId: 1, uses: 0, waiters: [], switched: [], closed: [] };
}

const appOfId = (id) =>
  Object.values(APPS)
    .flat()
    .find((a) => a.id === id);

function addWindow(d, o) {
  const w = {
    id: d.nextId++,
    title: o.title ?? "",
    app_id: o.app_id ?? "",
    app: o.app ?? "",
    x: 40 * d.wins.length,
    y: 30 * d.wins.length,
    width: 640,
    height: 480,
    last_use: 0,
    process: (o.app_id ?? "").split(".").pop().slice(0, 15),
    ...(o.parent_id ? { parent_id: o.parent_id } : {}),
    ...(o.modal ? { modal: true } : {}),
  };
  d.wins.push(w);
  use(d, w);
  return w;
}

/** A window was used: it has the keyboard (an open dialog of it gets it instead) and is on top. */
function use(d, w) {
  w.last_use = ++d.uses;
  changed(d);
}

function changed(d) {
  d.rev++;
  const ws = d.waiters;
  d.waiters = [];
  for (const f of ws) f();
}

function viewOf(d) {
  // the window with the keyboard: the last used one that has no dialog above it
  const used = d.wins.filter((w) => w.last_use > 0).sort((a, b) => b.last_use - a.last_use);
  const hasKid = (w) => d.wins.some((k) => k.parent_id === w.id);
  const focus = used.find((w) => !hasKid(w)) ?? used[0];
  return d.wins.map((w) => ({ ...w, focused: w === focus }));
}

function appsOf(d, cfg) {
  const all = APPS[cfg.apps ?? "default"] ?? APPS.default;
  return all.map((a) => {
    const ids = d ? d.wins.filter((w) => w.app === a.id).map((w) => w.id) : [];
    return ids.length ? { ...a, running: true, windows: ids } : { ...a };
  });
}

const fold = (t) => String(t ?? "").toLowerCase();
function searchApps(apps, q) {
  const words = fold(q).split(/\s+/).filter(Boolean);
  return apps.filter((a) => words.every((w) => [a.id, a.name, a.comment].some((t) => fold(t).includes(w))));
}

const frame = (code, reason) => {
  const r = Buffer.from(reason);
  return Buffer.concat([Buffer.from([0x88, 2 + r.length, code >> 8, code & 255]), r]);
};

export function createScreens(h) {
  /** Where the next channels hold data back: `relay` (the daemon's write to the browser stalls) or `network` (after the daemon). Every `every`th chunk waits `stall_ms`. */
  let inject = { where: "", stall_ms: 0, every: 0 };
  let statsAsked = 0;
  let sessions = new Map(); // id -> session
  let desktops = new Map(); // "env/machine" -> { size, keymap, launched }
  let lastKeymap = new Map(); // "env/machine" -> the layout a desktop had when it was stopped
  /** An agent older than the daemon knows only us and jp (config `agent_old_keymaps`). */
  const knownLayout = (id) => (cfg().agent_old_keymaps ? id === "us" || id === "jp" : LAYOUT_IDS.has(id));
  const layoutReason = () =>
    cfg().agent_old_keymaps
      ? "this machine's guest agent is too old to know any layout but us and jp: stop the desktop and update the agent"
      : "not a keyboard layout of GET /keyboard-layouts";
  const forget = (k) => {
    const d = desktops.get(k);
    if (d) lastKeymap.set(k, d.keymap);
    desktops.delete(k);
  };
  let consoles = new Map(); // "env/machine" -> session id, or "other" for a viewer the mock doesn't know
  let deletes = 0;
  let missing = new Set(); // "env/machine" of machines without D-Bus
  let installs = 0;
  let side; // { port, proc } once started
  let sideArgs = []; // how the guest's agent differs for this test (see the `agent` control)

  const key = (env, machine) => `${env}/${machine}`;
  const cfg = () => h.cfg();

  function sidecar() {
    if (side) return side;
    if (!existsSync(BIN))
      return (side = Promise.reject(new Error("the scripted SPICE server isn't built: run `npm run screen-mock`")));
    side = new Promise((resolve, reject) => {
      const probe = createServer();
      probe.listen(0, "127.0.0.1", () => {
        const port = probe.address().port;
        probe.close(() => {
          const proc = spawn(
            BIN,
            ["-listen", `127.0.0.1:${port}`, "-ticket", SIDE_TICKET, "-text-input", ...sideArgs],
            { stdio: ["ignore", "ignore", "inherit"] },
          );
          proc.on("error", reject);
          const tryUp = (n) =>
            connect(port, "127.0.0.1")
              .on("connect", function () {
                this.destroy();
                resolve({ port, proc });
              })
              .on("error", () =>
                n > 50
                  ? reject(new Error("the scripted SPICE server didn't start"))
                  : setTimeout(() => tryUp(n + 1), 100),
              );
          tryUp(0);
        });
      });
    });
    side.catch(() => {});
    return side;
  }
  const stopSidecar = () => side?.then?.((s) => s.proc.kill()).catch(() => {});
  process.on("exit", () => {
    try {
      side?.then?.((s) => s.proc.kill());
    } catch {}
  });

  const machineOf = (env, name) => h.envByName(env)?.machines.find((m) => m.name === name);

  function listing(env, m) {
    const consoleInfo = { kind: "console", available: true };
    if (m.type !== "vm")
      Object.assign(consoleInfo, {
        available: false,
        reason: "A container has no display of its own: open its desktop instead.",
      });
    else if (m.state === "saved")
      Object.assign(consoleInfo, {
        available: false,
        reason: "The machine is suspended: resume it to see its screen.",
      });
    else if (m.state === "not_created")
      Object.assign(consoleInfo, {
        available: false,
        reason: "The machine has not been created yet: bring it up first.",
      });
    else if (m.state !== "running")
      Object.assign(consoleInfo, {
        available: false,
        reason: "The machine is stopped: bring it up to see its screen.",
      });
    else if (cfg().spice === false)
      Object.assign(consoleInfo, {
        available: false,
        reason: "SPICE is not supported by the host: Incus on this host was built without it.",
      });
    const d = desktops.get(key(env.name, m.name));
    // A virtual machine's screen is its console, Linux or Windows: it has no desktop of ours.
    if (m.type === "vm")
      return [
        consoleInfo,
        {
          kind: "desktop",
          available: false,
          windows: false,
          reason: "A virtual machine's screen is its console: open that. A desktop is for containers.",
        },
      ];
    const desk = { kind: "desktop", available: m.state === "running", running: !!d, windows: m.state === "running" };
    if (m.state !== "running") desk.reason = "The machine is not running: bring it up to open its desktop.";
    if (d) Object.assign(desk, { size: d.size, keymap: d.keymap });
    else if (lastKeymap.has(key(env.name, m.name))) desk.last_keymap = lastKeymap.get(key(env.name, m.name));
    // Started from an older guest program than the agent that answers now (the agent was upgraded under it).
    if (d?.outdated) desk.outdated = true;
    // Enabled while the desktop runs: programs started in a terminal then open on it.
    if (m.state === "running") desk.enabled = !!d;
    // The file that gives a shell that was open before the desktop started its variables.
    if (d) desk.profile_script = "/etc/profile.d/wei-desktop.sh";
    if (m.state === "running" && missing.has(key(env.name, m.name))) desk.missing = ["dbus"];
    return [consoleInfo, desk];
  }

  function end(s, code, reason) {
    if (!sessions.delete(s.id)) return;
    if (consoles.get(key(s.env, s.machine)) === s.id) consoles.delete(key(s.env, s.machine));
    for (const c of s.sockets) {
      // The close frame has to reach the browser before the connection goes: destroying the socket at once (as the pair's cleanup
      // does when the upstream closes) could drop it, and the viewer then reports a lost connection instead of the reason.
      c.closing = true;
      try {
        c.client.end(frame(code, reason));
      } catch {}
      setTimeout(() => c.client.destroy(), 2000).unref();
      c.up.destroy();
    }
    s.sockets.clear();
  }
  const endWhere = (f, code, reason) => {
    for (const s of sessions.values()) if (f(s)) end(s, code, reason);
  };
  /** How many people watch the AI client's screen `aiId`. */
  const watcherCount = (aiId) => [...sessions.values()].filter((s) => s.watch && s.aiId === aiId).length;
  /** The watches of the AI client's screen end with a close code of the daemon's own (4010 the client has finished, 4011 a person took it over). */
  const watchersEnd = (aiId, code, reason) => endWhere((s) => s.watch && s.aiId === aiId, code, reason);
  /** An AI client took the screen over from a person who had it open: that session ends with 4001 and the words. */
  const personsEnd = (env, machine, kind, reason) =>
    endWhere((s) => !s.watch && s.env === env && s.machine === machine && s.kind === kind, 4001, reason);

  /** Called whenever machine state changes: screens end with a machine that isn't running. */
  function reap() {
    for (const s of sessions.values()) {
      const m = machineOf(s.env, s.machine);
      if (m?.state === "running") continue;
      end(s, 1001, m ? "the machine stopped" : "the machine was destroyed");
    }
    for (const k of desktops.keys()) {
      const [e, n] = [k.slice(0, k.indexOf("/")), k.slice(k.indexOf("/") + 1)];
      if (machineOf(e, n)?.state !== "running") forget(k);
    }
  }

  const bad = (res, fields) =>
    h.apiError(
      res,
      400,
      `invalid request: ${fields.length === 1 ? `${fields[0].pointer}: ${fields[0].reason}` : `${fields.length} problems`}`,
      { fields },
    );

  async function open(req, res, env, m) {
    const body = await h.readBody(req);
    if (!body) return h.apiError(res, 400, "The request body isn't valid JSON.");
    const fields = Object.keys(body)
      .filter((k) => !["kind", "width", "height", "keymap", "locale", "take_over", "watch"].includes(k))
      .map((k) => ({ pointer: `/${k}`, reason: `unknown field "${k}"` }));
    if (!KINDS.includes(body.kind))
      fields.push({ pointer: "/kind", reason: body.kind === undefined ? "required" : "must be console or desktop" });
    for (const [k, min] of [
      ["width", 320],
      ["height", 200],
    ]) {
      if (body[k] !== undefined && (!Number.isInteger(body[k]) || body[k] < min || body[k] > 8192))
        fields.push({ pointer: `/${k}`, reason: `must be between ${min} and 8192` });
    }
    if (body.keymap !== undefined && !knownLayout(body.keymap))
      fields.push({ pointer: "/keymap", reason: layoutReason() });
    if (body.keymap !== undefined && body.kind === "console")
      fields.push({ pointer: "/keymap", reason: "only for a desktop" });
    if (body.locale !== undefined && (typeof body.locale !== "string" || !/^[A-Za-z0-9_.@-]{1,64}$/.test(body.locale)))
      fields.push({ pointer: "/locale", reason: "must match ^[A-Za-z0-9_.@-]{1,64}$" });
    if (body.locale !== undefined && body.kind === "console")
      fields.push({ pointer: "/locale", reason: "only for a desktop" });
    if (body.watch !== undefined && typeof body.watch !== "boolean")
      fields.push({ pointer: "/watch", reason: "must be true or false" });
    if (body.watch)
      for (const f of ["take_over", "width", "height", "keymap", "locale"])
        if (body[f] !== undefined)
          fields.push({ pointer: `/${f}`, reason: "not with watch: a watch shows the screen and changes nothing" });
    if (fields.length) return bad(res, fields);

    const info = listing(env, m).find((s) => s.kind === body.kind);
    if (!info.available) return h.apiError(res, 409, info.reason, { code: "screen_unavailable" });
    const k = key(env.name, m.name);
    if (body.watch) {
      // A watch is a read-only view of the screen an AI client holds: nothing else is watchable.
      const held = h.mcp.held(env.name, m.name, body.kind);
      if (!held)
        return h.apiError(res, 409, `No AI client is using the ${body.kind} of "${m.name}": open it yourself.`, {
          code: "screen_not_held",
        });
      if (watcherCount(held.id) >= 8)
        return h.apiError(res, 409, `The ${body.kind} of "${m.name}" has the most watchers it allows (8).`, {
          code: "screen_watchers_full",
        });
      if (body.kind === "desktop" && !desktops.get(k))
        desktops.set(k, {
          size: { width: 1920, height: 1080 },
          keymap: lastKeymap.get(k) ?? "us",
          locale: "",
          opened: [],
          launched: [],
          outdated: false,
          ...newWindows(),
        });
      const w = {
        id: randomBytes(16).toString("hex"),
        kind: body.kind,
        env: env.name,
        machine: m.name,
        ticket: randomBytes(32).toString("base64url"),
        sockets: new Set(),
        owner: h.tokenOf(req),
        created: Date.now(),
        watch: true,
        aiId: held.id,
      };
      sessions.set(w.id, w);
      return h.sync(
        res,
        {
          id: w.id,
          kind: w.kind,
          ticket: w.ticket,
          password: "",
          expires_at: new Date(Date.now() + 30_000).toISOString(),
          read_only: true,
          client: String(held.client ?? "").slice(0, 64),
        },
        201,
        { "Cache-Control": "no-store" },
      );
    }
    // A screen that an AI client uses is not taken by accident.
    const ai = h.mcp.held(env.name, m.name, body.kind);
    if (ai) {
      if (!body.take_over)
        return h.apiError(
          res,
          409,
          `An AI client (${ai.client}) is using the ${body.kind} of "${m.name}". Take it over to use it here; it is told that you did.`,
          { code: "screen_in_use" },
        );
      h.mcp.takeOver(env.name, m.name, body.kind, `a person took the ${body.kind} over`);
    }
    if (body.kind === "console") {
      const holder = consoles.get(k);
      if (holder && !body.take_over) {
        return h.apiError(
          res,
          409,
          `The console of "${m.name}" is open in another session. Take it over to use it here.`,
          { code: "screen_in_use" },
        );
      }
      if (holder && holder !== "other") end(sessions.get(holder), 1001, "the console was taken over by another viewer");
      consoles.delete(k);
    } else {
      if (cfg().desktop_start_fails)
        return h.apiError(res, 500, "The desktop didn't start: the guest agent reported an error.");
      const d = desktops.get(k);
      if (!d) {
        await h.sleep(600);
        desktops.set(k, {
          size: { width: body.width ?? 1920, height: body.height ?? 1080 },
          keymap: body.keymap ?? lastKeymap.get(k) ?? ((body.locale ?? "").startsWith("ja") ? "jp" : "us"),
          locale: body.locale ?? "",
          opened: [],
          launched: [],
          outdated: !!cfg().desktop_outdated,
          ...newWindows(),
        });
      } else {
        // The guest applies what changed, on the desktop that runs.
        if (body.width && body.height) d.size = { width: body.width, height: body.height };
        if (body.keymap) d.keymap = body.keymap;
      }
      desktops.get(k).opened.push({ width: body.width, height: body.height, keymap: body.keymap, locale: body.locale });
    }
    const s = {
      id: randomBytes(16).toString("hex"),
      kind: body.kind,
      env: env.name,
      machine: m.name,
      ticket: randomBytes(32).toString("base64url"),
      sockets: new Set(),
      owner: h.tokenOf(req),
      created: Date.now(),
    };
    sessions.set(s.id, s);
    if (body.kind === "console") consoles.set(k, s.id);
    return h.sync(
      res,
      {
        id: s.id,
        kind: s.kind,
        ticket: s.ticket,
        password: "",
        expires_at: new Date(Date.now() + 30_000).toISOString(),
      },
      201,
      { "Cache-Control": "no-store" },
    );
  }

  /** `/environments/E/machines/M/{screens,desktop}...`; returns true when it answered. */
  async function handle(req, res, env, m, seg) {
    const method = req.method;
    if (seg[4] === "screens") {
      if (seg.length === 5 && method === "GET") return (h.sync(res, { screens: listing(env, m) }), true);
      if (seg.length === 5 && method === "POST") return (await open(req, res, env, m), true);
      if (seg.length === 6 && method === "DELETE") {
        const s = sessions.get(seg[5]);
        if (!s || s.env !== env.name || s.machine !== m.name)
          return (h.apiError(res, 404, `no screen session "${seg[5]}"`), true);
        deletes++;
        end(s, 1001, "session closed");
        return (h.sync(res, null), true);
      }
      if (seg.length === 7 && seg[6] === "stats" && method === "GET") {
        const s = sessions.get(seg[5]);
        if (!s || s.env !== env.name || s.machine !== m.name || s.owner !== h.tokenOf(req))
          return (h.apiError(res, 404, `no screen session "${seg[5]}"`), true);
        s.relay ??= relayRecorder();
        statsAsked++;
        return (h.sync(res, s.relay.ask(new URL(req.url, "http://x").searchParams.get("reset") === "true")), true);
      }
      return false;
    }
    if (seg[4] === "desktop") {
      const d = desktops.get(key(env.name, m.name));
      if (seg[5] === "apps" && method === "GET") {
        if (m.state !== "running")
          return (h.apiError(res, 409, "The machine is not running: bring it up to open its desktop."), true);
        if (cfg().apps_delay_ms) await new Promise((r) => setTimeout(r, cfg().apps_delay_ms)); // a slow guest
        if (cfg().apps_fail) return (h.apiError(res, 500, "The guest agent didn't answer."), true);
        const url = new URL(req.url, "http://x");
        let apps = appsOf(d, cfg());
        if (cfg().apps_nosearch) return (h.sync(res, { apps }), true); // an agent that doesn't search lists everything
        const q = url.searchParams.get("q");
        if (q) apps = searchApps(apps, q);
        if (url.searchParams.get("running") === "true") apps = apps.filter((a) => a.running);
        // running ones first, then in the menu's order
        apps = [...apps].sort((a, b) => Number(!!b.running) - Number(!!a.running));
        const total = apps.length;
        const limit = Number(url.searchParams.get("limit")) || (q ? 30 : undefined);
        return (h.sync(res, { apps: limit ? apps.slice(0, limit) : apps, total }), true);
      }
      if (seg[5] === "windows" && method === "GET") {
        if (m.state !== "running" || !d) return (h.apiError(res, 409, "The desktop isn't running."), true);
        const url = new URL(req.url, "http://x");
        const after = Number(url.searchParams.get("after")) || 0;
        const body = () => ({
          width: d.size.width,
          height: d.size.height,
          windows: viewOf(d),
          ...(cfg().windows_old ? {} : { revision: d.rev }),
        });
        d.polls = (d.polls ?? 0) + 1;
        if (cfg().windows_old || !after || after !== d.rev) return (h.sync(res, body()), true);
        // a long poll: held until the list changes
        const wait = Math.min(Number(url.searchParams.get("wait_ms")) || 0, 15000);
        await new Promise((ok) => {
          const t = setTimeout(ok, wait);
          d.waiters.push(() => {
            clearTimeout(t);
            ok();
          });
          req.on("close", () => {
            clearTimeout(t);
            ok();
          });
        });
        if (res.writableEnded || res.destroyed) return true;
        return (h.sync(res, body()), true);
      }
      if (seg[5] === ":switch" && method === "POST") {
        const body = await h.readBody(req);
        if (!body || !Number.isInteger(body.window))
          return (bad(res, [{ pointer: "/window", reason: "required" }]), true);
        if (!d) return (h.apiError(res, 409, "The desktop isn't running."), true);
        const w = d.wins.find((x) => x.id === body.window);
        if (!w) return (h.apiError(res, 404, `no window ${body.window}`), true);
        if (cfg().switch_busy)
          return (
            h.apiError(res, 409, "A window is being moved or resized with the pointer.", { code: "user_busy" }), true
          );
        d.switched.push(w.id);
        use(d, w);
        const kids = d.wins.filter((k) => k.parent_id === w.id);
        const focus = viewOf(d).find((x) => x.focused) ?? w;
        return (h.sync(res, { window: { ...w, focused: focus === w }, focus, children: kids, raised: [w.id] }), true);
      }
      if (seg[5] === ":close" && method === "POST") {
        const body = await h.readBody(req);
        if (!body || !Number.isInteger(body.window))
          return (bad(res, [{ pointer: "/window", reason: "required" }]), true);
        if (!d) return (h.apiError(res, 409, "The desktop isn't running."), true);
        const w = d.wins.find((x) => x.id === body.window);
        if (!w) return (h.apiError(res, 404, `no window ${body.window}`), true);
        d.closed.push(w.id);
        const how = w.closes ?? cfg().close ?? "closed";
        if (how === "dialog") {
          const dlg = addWindow(d, {
            title: "Save changes?",
            app_id: w.app_id,
            app: w.app,
            parent_id: w.id,
            modal: true,
          });
          return (h.sync(res, { outcome: "dialog", window: w, dialogs: [dlg] }), true);
        }
        if (how === "nothing") return (h.sync(res, { outcome: "nothing", window: w }), true);
        d.wins = d.wins.filter((x) => x.id !== w.id && x.parent_id !== w.id);
        changed(d);
        return (h.sync(res, { outcome: "closed", window: w }), true);
      }
      if (seg[5] === ":launch" && method === "POST") {
        const body = await h.readBody(req);
        if (!body) return (h.apiError(res, 400, "The request body isn't valid JSON."), true);
        const fields = Object.keys(body)
          .filter((k) => !["app", "command"].includes(k))
          .map((k) => ({ pointer: `/${k}`, reason: `unknown field "${k}"` }));
        if ((body.app === undefined) === (body.command === undefined))
          fields.push({ pointer: "/app", reason: "give exactly one of app and command" });
        if (
          body.command !== undefined &&
          (!Array.isArray(body.command) ||
            body.command.length === 0 ||
            body.command.length > 64 ||
            body.command.some((a) => typeof a !== "string" || !a || a.length > 4096))
        ) {
          fields.push({ pointer: "/command", reason: "must be 1 to 64 non-empty strings of at most 4096 characters" });
        }
        if (typeof body.app === "string" && (body.app.length < 1 || body.app.length > 200))
          fields.push({ pointer: "/app", reason: "must be 1 to 200 characters" });
        if (fields.length) return (bad(res, fields), true);
        if (!d) return (h.apiError(res, 409, "The desktop isn't running."), true);
        if (body.command && body.command[0] === "nonexistent")
          return (
            h.apiError(res, 400, 'invalid request: /command/0: no such program "nonexistent"', {
              fields: [{ pointer: "/command/0", reason: 'no such program "nonexistent"' }],
            }),
            true
          );
        d.launched.push(body.app !== undefined ? { app: body.app } : { command: body.command });
        if (body.app !== undefined) {
          const app = appOfId(body.app);
          const have = d.wins.filter((w) => w.app === body.app);
          if (have.length) {
            use(d, have[have.length - 1]);
            return (
              h.sync(res, { outcome: "existing", window: have[have.length - 1], windows: have, running: true }), true
            );
          }
          const w = addWindow(d, {
            title: app?.name ?? body.app,
            app_id: body.app.replace(/\.desktop$/, ""),
            app: body.app,
          });
          return (h.sync(res, { outcome: "window", window: w, windows: [w], running: true, via: "app" }), true);
        }
        const prog = body.command[0];
        if (prog === COMMAND_NO_WINDOW) return (h.sync(res, { outcome: "nothing", running: true }), true);
        if (prog === COMMAND_ENDS)
          return (h.sync(res, { outcome: "exited", running: false, exited: true, exit_code: 0 }), true);
        if (prog === COMMAND_FAILS)
          return (
            h.sync(res, { outcome: "exited", running: false, exited: true, exit_code: 1, output: FAILS_OUTPUT }), true
          );
        const w = addWindow(d, { title: body.command.join(" "), app_id: prog.split("/").pop() });
        return (h.sync(res, { outcome: "window", window: w, windows: [w], running: true, via: "process" }), true);
      }
      if (seg[5] === ":keymap" && method === "POST") {
        const body = await h.readBody(req);
        if (!body) return (h.apiError(res, 400, "The request body isn't valid JSON."), true);
        const fields = Object.keys(body)
          .filter((k) => k !== "keymap")
          .map((k) => ({ pointer: `/${k}`, reason: `unknown field "${k}"` }));
        if (body.keymap === undefined) fields.push({ pointer: "/keymap", reason: "required" });
        else if (!knownLayout(body.keymap)) fields.push({ pointer: "/keymap", reason: layoutReason() });
        if (fields.length) return (bad(res, fields), true);
        if (!d)
          return (
            h.apiError(res, 409, "The desktop isn't running: open it first.", { code: "screen_unavailable" }), true
          );
        d.keymap = body.keymap;
        return (
          h.sync(
            res,
            listing(env, m).find((s) => s.kind === "desktop"),
          ),
          true
        );
      }
      if (seg[5] === ":install-deps" && method === "POST") {
        if (m.state !== "running")
          return (h.apiError(res, 409, "The machine is not running: bring it up first."), true);
        if (m.operation)
          return (h.apiError(res, 409, `${m.name} is busy with another operation.`, { operation: m.operation }), true);
        const k = key(env.name, m.name);
        return (
          h.sync(
            res,
            h.startOperation("desktop_install_deps", env.name, [m.name], async (ctx) => {
              ctx.step(m.name, "Installing dbus-daemon");
              await h.sleep(900);
              installs++;
              if (cfg().install_fails) throw new Error("apt-get failed: E: Unable to locate package dbus-daemon");
              missing.delete(k);
            }),
            202,
          ),
          true
        );
      }
      if (seg[5] === ":stop" && method === "POST") {
        if (cfg().desktop_stop_fails)
          return (h.apiError(res, 409, "The machine is busy with another operation."), true);
        if (d) {
          forget(key(env.name, m.name));
          endWhere(
            (s) => s.env === env.name && s.machine === m.name && s.kind === "desktop",
            1001,
            "the desktop was stopped",
          );
        }
        return (h.sync(res, null), true);
      }
    }
    return false;
  }

  /**
   * Sends what the scripted server wrote on to the browser, timing it as the daemon's relay does for the display channel (type 2),
   * and holding it back where the test asks (`/__mock/screen/relay`): in the relay, which the daemon sees as a slow write, or after
   * it, which only the browser sees.
   */
  function deliver(entry, s, bytes) {
    const arrived = performance.now();
    const display = entry.type === 2;
    const hold = inject.every && display && ++entry.n % inject.every === 0 ? inject.stall_ms : 0;
    const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
    entry.relayQ = entry.relayQ.then(async () => {
      if (hold && inject.where === "relay") await sleep(hold);
      if (display) (s.relay ??= relayRecorder()).chunk(arrived, performance.now(), bytes.length);
      entry.netQ = entry.netQ.then(async () => {
        if (hold && inject.where === "network") await sleep(hold);
        if (!entry.closing && !socket_gone(entry)) entry.client.write(bytes);
      });
    });
  }
  const socket_gone = (entry) => entry.client.destroyed || !entry.client.writable;

  /** The channel WebSocket of a session: forwarded to the scripted SPICE server, byte for byte. */
  async function upgrade(req, socket, head, url) {
    const m = /^\/wei\/1\.0\/environments\/([^/]+)\/machines\/([^/]+)\/screens\/([0-9a-f]{32})\/channel$/.exec(
      url.pathname,
    );
    if (!m) return false;
    const refuse = (code, text) => socket.end(`HTTP/1.1 ${code} ${text}\r\nConnection: close\r\n\r\n`);
    const s = sessions.get(m[3]);
    if (!h.hostOK(req) || !req.headers.origin) return (refuse(403, "Forbidden"), true);
    if (!s || s.env !== decodeURIComponent(m[1]) || s.machine !== decodeURIComponent(m[2]))
      return (refuse(404, "Not Found"), true);
    if (url.searchParams.get("ticket") !== s.ticket) return (refuse(401, "Unauthorized"), true);
    if (s.sockets.size >= 8) return (refuse(409, "Conflict"), true);
    let up;
    try {
      const { port } = await sidecar();
      up = connect(port, "127.0.0.1");
    } catch (e) {
      return (refuse(502, "Bad Gateway"), console.error(String(e.message)), true);
    }
    const entry = { client: socket, up, type: 0, n: 0, relayQ: Promise.resolve(), netQ: Promise.resolve() };
    s.sockets.add(entry);
    // The channel's type is in the link message, the client's first WebSocket frame (masked).
    let seen = head?.length ? Buffer.from(head) : Buffer.alloc(0);
    const tap = (chunk) => {
      if (entry.type) return;
      seen = Buffer.concat([seen, chunk]);
      if (seen.length < 2) return;
      const l7 = seen[1] & 0x7f;
      const off = (l7 === 126 ? 4 : l7 === 127 ? 10 : 2) + (seen[1] & 0x80 ? 4 : 0);
      if (seen.length < off + 21) return;
      const mask = seen[1] & 0x80 ? seen.subarray(off - 4, off) : null;
      entry.type = seen[off + 20] ^ (mask ? mask[20 % 4] : 0);
      socket.off("data", tap);
    };
    if (seen.length) tap(Buffer.alloc(0));
    socket.on("data", tap);
    up.on("connect", () => {
      const headers = [];
      for (let i = 0; i < req.rawHeaders.length; i += 2) headers.push(`${req.rawHeaders[i]}: ${req.rawHeaders[i + 1]}`);
      up.write(`GET /screens/${s.id}/channel?ticket=${SIDE_TICKET} HTTP/1.1\r\n${headers.join("\r\n")}\r\n\r\n`);
      if (head?.length) up.write(head);
      socket.pipe(up);
      // What the scripted server sends goes on to the browser a whole WebSocket frame at a time, as the daemon writes it, so that a
      // close frame of ours (see end()) can only come between two frames. A byte-for-byte pipe cut a frame in two now and then, and
      // the browser then saw a broken connection instead of the reason.
      let buf = Buffer.alloc(0);
      let upgraded = false;
      up.on("data", (chunk) => {
        if (entry.closing) return;
        buf = Buffer.concat([buf, chunk]);
        if (!upgraded) {
          const end = buf.indexOf("\r\n\r\n");
          if (end < 0) return;
          upgraded = true;
          socket.write(buf.subarray(0, end + 4));
          buf = buf.subarray(end + 4);
        }
        let used = 0;
        for (;;) {
          if (buf.length - used < 2) break;
          const l7 = buf[used + 1] & 0x7f;
          let hdr = 2;
          let len = l7;
          if (l7 === 126) {
            if (buf.length - used < 4) break;
            hdr = 4;
            len = buf.readUInt16BE(used + 2);
          } else if (l7 === 127) {
            if (buf.length - used < 10) break;
            hdr = 10;
            len = Number(buf.readBigUInt64BE(used + 2));
          }
          if (buf.length - used < hdr + len) break;
          used += hdr + len;
        }
        if (used > 0) {
          deliver(entry, s, buf.subarray(0, used));
          buf = buf.subarray(used);
        }
      });
      up.on("end", () => {
        if (!entry.closing) socket.end();
      });
    });
    const gone = () => {
      s.sockets.delete(entry);
      up.destroy();
      if (!entry.closing) socket.destroy();
    };
    up.on("error", gone);
    up.on("close", gone);
    socket.on("error", gone);
    socket.on("close", gone);
    return true;
  }

  /** `/__mock/screen/...` test controls. */
  async function control(req, res, url, body) {
    const path = url.pathname.slice("/__mock/screen/".length);
    if (path === "state") {
      return h.json(res, 200, {
        sessions: [...sessions.values()].map((s) => ({
          id: s.id,
          kind: s.kind,
          env: s.env,
          machine: s.machine,
          channels: s.sockets.size,
          watch: !!s.watch,
        })),
        desktops: Object.fromEntries([...desktops].map(([k, d]) => [k, d])),
        deletes,
        statsAsked,
        installs,
        sidecar: existsSync(BIN),
      });
    }
    if (path === "agent") {
      // The guest's agent for what is opened next: it says what it can do `announce_ms` late, and can't resize or share the clipboard.
      sideArgs = [];
      if (body.announce_ms) sideArgs.push("-announce-delay", `${body.announce_ms}ms`);
      if (body.no_resize) sideArgs.push("-no-resize");
      if (body.no_clipboard) sideArgs.push("-no-clipboard");
      // The picture the guest draws instead of the coloured quarters (a PNG, for the pictures of the manuals).
      if (body.picture) sideArgs.push("-picture", String(body.picture));
      // Measurements: the channel goes on to a real SPICE server (internal/screen/perfdesk), `tcp:host:port`.
      if (body.spice) sideArgs.push("-spice", String(body.spice));
      if (body.lz4) sideArgs.push("-lz4");
      if (body.audio) sideArgs.push("-audio");
      if (side) {
        await stopSidecar();
        side = undefined;
      }
      return h.json(res, 200, { ok: true });
    }
    if (path === "relay") {
      // Holds back every `every`th chunk of the display channel by `stall_ms`, in `where` (relay or network); {} clears it.
      inject = { where: body.where ?? "", stall_ms: body.stall_ms ?? 0, every: body.every ?? 0 };
      return h.json(res, 200, { ok: true });
    }
    if (path === "missing") {
      missing[body.missing === false ? "delete" : "add"](key(body.env, body.machine));
      return h.json(res, 200, { ok: true });
    }
    if (path === "hold-console") {
      consoles.set(key(body.env, body.machine), "other");
      return h.json(res, 200, { ok: true });
    }
    if (path === "close") {
      // `drop`: the connection is lost, as by a network failure; the daemon's session is still there (and is deleted by the page).
      if (body.drop) {
        for (const s of sessions.values())
          if (s.env === body.env && s.machine === body.machine && (!body.kind || s.kind === body.kind))
            for (const c of s.sockets) {
              c.up.destroy();
              c.client.destroy();
            }
        return h.json(res, 200, { ok: true });
      }
      endWhere(
        (s) => s.env === body.env && s.machine === body.machine && (!body.kind || s.kind === body.kind),
        body.code ?? 1001,
        body.reason ?? "session closed",
      );
      return h.json(res, 200, { ok: true });
    }
    if (path === "outdated") {
      const d = desktops.get(key(body.env, body.machine));
      if (!d) return h.json(res, 409, { error: "no desktop" });
      d.outdated = body.outdated !== false;
      return h.json(res, 200, { ok: true });
    }
    if (path === "window") {
      const d = desktops.get(key(body.env, body.machine));
      if (!d) return h.json(res, 409, { error: "no desktop" });
      const w = addWindow(d, body);
      if (body.closes) w.closes = body.closes;
      return h.json(res, 200, { id: w.id });
    }
    if (path === "reset") {
      await reset();
      return h.json(res, 200, { ok: true });
    }
    if (path.startsWith("ctl/") || path === "events") {
      let port;
      try {
        port = (await sidecar()).port;
      } catch (e) {
        return h.json(res, 502, { error: String(e.message) });
      }
      const chunks = [];
      for await (const c of req) chunks.push(c);
      return new Promise((resolve) => {
        const r = httpRequest(
          {
            host: "127.0.0.1",
            port,
            path: `/${path === "events" ? "ctl/events" : path}${url.search}`,
            method: req.method,
          },
          (up) => {
            res.writeHead(up.statusCode ?? 502, { "Content-Type": up.headers["content-type"] ?? "text/plain" });
            up.pipe(res);
            up.on("end", resolve);
          },
        );
        r.on("error", () => {
          res.writeHead(502);
          res.end();
          resolve();
        });
        r.end(Buffer.concat(chunks));
      });
    }
    return h.json(res, 404, { error: "unknown screen control" });
  }

  async function reset() {
    endWhere(() => true, 1001, "session closed");
    sessions = new Map();
    desktops = new Map();
    lastKeymap = new Map();
    consoles = new Map();
    deletes = 0;
    installs = 0;
    missing = new Set();
    // A fresh picture for every test: the scripted server keeps its state, so it is restarted.
    sideArgs = [];
    if (side) {
      await stopSidecar();
      side = undefined;
    }
  }

  return { handle, upgrade, control, reap, reset, watcherCount, watchersEnd, personsEnd };
}
