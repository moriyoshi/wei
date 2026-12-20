// What a machine's journal is to the daemon's logs API (queryMachineLogs, followMachineLogs, getMachineLogStatus, setMachineLogs,
// deleteMachineLogs, getEnvironmentLogStatus): made up from an index alone, so that a test knows every line, and a hundred thousand
// of them cost nothing.
//
// A machine has a scenario (by default `off`, as the daemon has it); tests change it with /__mock/logs/scenario {env, machine, scenario, n}:
//   off        logs are off, nothing kept               offkept   off, with 300 lines kept from before
//   following  following, 3000 lines (n)                big       following, 100000 lines
//   empty      following, no line yet                   behind    reading what the journal has: 9 minutes behind
//   waiting    on, the machine is not running           no_journal / unsupported / failing: with the reason
//   nostore    the log store program is not running (503 log_store_unavailable; the status says failing)
//   nologs     this daemon keeps no logs (501)
//   sparse     following, 6000 lines (n); a search with `q` looks at 700 lines a request, 120 ms each, and says where it left off:
//              short pages, even empty ones, with a `next` and `searched_to` (what the store's time budget does to a search that matches little)
// Every 500th line is hostile text (markup, an escape sequence, a bidirectional override, a very long line, a stack trace, Japanese,
// combining marks, a link); a gap, a drop and a restore are in place; the first record is `started`.
// /__mock/logs/emit {env, machine, count, hostile} puts lines into the running follow streams; /__mock/logs/lag cuts them off (`lagged`).
const SEVS = ["emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"];
const UNITS = ["sshd.service", "nginx.service", "cron.service", "app.service", "systemd-logind.service", "kernel"];
const BOOT_A = "0a1b2c3d4e5f60718293a4b5c6d7e8f9";
const BOOT_B = "f9e8d7c6b5a4938271605f4e3d2c1b0a";
const CTRL =
  /[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u200b-\u200f\u2028\u2029\u202a-\u202e\u2060-\u2064\u2066-\u2069\ufeff]/g;

const HOSTILE = [
  (i) => `<img src=x onerror=alert(${i})> <script>alert(1)</script> &lt;b&gt;bold&lt;/b&gt;`,
  (i) => `cleared the screen: \u001b[2J\u001b[31mred\u001b[0m then wrote \u202egnp.exe and \u2066isolated\u2069 ${i}`,
  (i) => "L".repeat(20000) + ` end ${i}`,
  (i) =>
    `Traceback (most recent call last):\n  File "app.py", line 12, in main\n\tvalue = int("x")\nValueError: invalid literal ${i}`,
  (i) => `ログイン失敗: ユーザー「管理者」が接続できませんでした。再試行してください (${i})`,
  (i) => `Z̕͜͡a̸̴̡l̵g҉o\u200b text with a zero width space and NUL\u0000 ${i}`,
  (i) => `see https://evil.example/login?next=javascript:alert(1) or <a href="javascript:alert(1)">click</a> ${i}`,
  () => "M".repeat(66000), // longer than the 64 KiB the daemon keeps: it arrives cut
];

export function createLogs(h) {
  const startMs = Math.floor(Date.now() / 60000) * 60000;
  const STEP = 2000;
  let stores = new Map(); // "env/machine" -> store
  let calls = [];
  let pending = 0;
  const key = (e, m) => `${e}/${m}`;
  const ids = (i) => String(i + 1).padStart(16, "0");
  const iso = (ms) => new Date(ms).toISOString().replace(/\.(\d{3})Z$/, ".$1000Z");

  function store(env, machine) {
    const k = key(env, machine);
    let s = stores.get(k);
    if (!s) {
      s = { scenario: "off", enabled: false, source: "default", n: 0, live: [], subs: new Set(), kept: 0 };
      stores.set(k, s);
    }
    return s;
  }

  /** The record at an index: from the generator, or what was emitted. */
  function at(s, i) {
    if (i >= s.n) return s.live[i - s.n];
    const t = startMs - (s.n - i) * STEP;
    const base = { id: ids(i), time: iso(t - 3), received_at: iso(t) };
    if (i === 0) return { ...base, kind: "started" };
    if (i === Math.floor(s.n / 2) && s.n > 50)
      return {
        ...base,
        kind: "restored",
        message: "the machine was restored to an earlier state: its journal went back in time",
      };
    if (i % 997 === 0)
      return {
        ...base,
        kind: "gap",
        message: "the journal no longer has what followed the last record kept",
        gap: { reason: "vacuumed", entries: 1204, from: iso(t - 600000), to: iso(t - 1000) },
      };
    if (i % 1499 === 0)
      return {
        ...base,
        kind: "dropped",
        message: "the machine wrote more than the limit of 500 records a second: 5300 were not taken",
        dropped: { rate: 5300, control: 2 },
      };
    const unitI = i % UNITS.length;
    const sev = SEVS[i % 13 === 0 ? 3 : i % 7 === 0 ? 4 : i % 5 === 0 ? 5 : i % 11 === 0 ? 7 : 6];
    let message = `${UNITS[unitI].replace(".service", "")}: line ${i + 1} of the journal, request ${(i * 7919) % 10007} served in ${(i * 31) % 97} ms`;
    const rec = {
      ...base,
      kind: "entry",
      severity: sev,
      ...(unitI < 5 ? { unit: UNITS[unitI] } : {}),
      identifier: UNITS[unitI].replace(".service", ""),
      pid: 100 + (i % 900),
      boot: i < s.n * 0.6 ? BOOT_A : BOOT_B,
    };
    if (i % 500 === 250) {
      message = HOSTILE[Math.floor(i / 500) % HOSTILE.length](i);
      if (message.length > 65536) {
        message = message.slice(0, 65536);
        rec.truncated = true;
      }
      rec.fields = {
        _COMM: "evil<b>",
        _EXE: "/usr/bin/\u202egnp",
        _CMDLINE: "evil --token=<script>",
        SYSLOG_FACILITY: "3",
      };
    }
    // Every 50th line is one that an application sent over OpenTelemetry, written inside one of the first twenty traces of the
    // telemetry mock (mock/telemetry.mjs): the same ids, so that a trace and its lines meet.
    if (i % 50 === 7 && i % 500 !== 250) {
      const o = Math.floor(i / 50) % 20;
      rec.source = "otlp";
      rec.trace_id = `7ace${(o + 100000).toString(16).padStart(6, "0")}0123456789abcdef012345`;
      rec.span_id = (0x100000 + (o + 100000) * 64 + 1).toString(16).padStart(16, "0");
    }
    if (i % 400 === 123) rec.time_skewed = true;
    if (i % 3000 === 2999) {
      message = "a line that was cut";
      rec.truncated = true;
    }
    rec.message = message;
    const c = (message.match(CTRL) ?? []).length;
    if (c) rec.control = c;
    return rec;
  }
  const total = (s) => s.n + s.live.length;

  function statusOf(env, machine, _mach) {
    const s = store(env, machine);
    const base = {
      machine,
      enabled: s.enabled,
      source: s.source,
      state: "off",
      records: s.enabled || s.kept ? total(s) : 0,
      bytes: total(s) * 180,
    };
    if (base.records) base.oldest = iso(startMs - s.n * STEP);
    const tail = total(s) ? { last_record_at: iso(startMs), reader: "systemd journal" } : {};
    switch (s.scenario) {
      case "off":
      case "offkept":
        return base;
      case "following":
      case "big":
      case "empty":
        return { ...base, state: "following", ...tail, gaps: 3, dropped: { rate: 5300, control: 2 } };
      case "behind":
        return { ...base, state: "behind", ...tail, behind_seconds: 540 };
      case "waiting":
        return { ...base, state: "waiting", reason: "the machine is not running", ...tail };
      case "no_journal":
        return {
          ...base,
          state: "no_journal",
          reason: "this machine has no systemd journal (journalctl was not found)",
          records: 0,
        };
      case "unsupported":
        return { ...base, state: "unsupported", reason: "the Windows event log is not supported yet", records: 0 };
      case "failing":
        return {
          ...base,
          state: "failing",
          reason: "the journal could not be read: exit status 1",
          ...tail,
          behind_seconds: 95,
        };
      case "nostore":
        return {
          ...base,
          state: "failing",
          reason: "no log store is turned on for this environment: turn on the plugin imbh",
          records: 0,
          bytes: 0,
        };
      default:
        return base;
    }
  }

  const SCEN = {
    off: { enabled: false, source: "default", n: 0 },
    offkept: { enabled: false, source: "person", n: 300, kept: 1 },
    following: { enabled: true, source: "person", n: 3000 },
    big: { enabled: true, source: "person", n: 100000 },
    empty: { enabled: true, source: "project", n: 0 },
    behind: { enabled: true, source: "person", n: 2000 },
    waiting: { enabled: true, source: "project", n: 400 },
    no_journal: { enabled: true, source: "person", n: 0 },
    unsupported: { enabled: true, source: "person", n: 0 },
    failing: { enabled: true, source: "person", n: 500 },
    nostore: { enabled: true, source: "person", n: 0 },
    nologs: { enabled: false, source: "default", n: 0 },
    sparse: { enabled: true, source: "person", n: 6000 },
  };
  function setScenario(env, machine, name, n) {
    const d = SCEN[name];
    if (!d) return false;
    const s = store(env, machine);
    Object.assign(s, {
      scenario: name,
      enabled: d.enabled,
      source: d.source,
      n: n ?? d.n,
      live: [],
      kept: d.kept ?? 0,
    });
    broadcastStatus(env, machine);
    return true;
  }

  const rank = (sev) => SEVS.indexOf(sev);
  function matches(r, f) {
    if (f.since && Date.parse(r.received_at) < f.since) return false;
    if (f.until && Date.parse(r.received_at) >= f.until) return false;
    if (f.q && !(r.kind === "entry" && r.message.toLowerCase().includes(f.q))) return false;
    if (f.severity && r.kind === "entry" && rank(r.severity) > rank(f.severity)) return false;
    if (f.unit && !(r.kind === "entry" && (r.unit || r.identifier) === f.unit)) return false;
    if (f.boot && r.kind === "entry" && r.boot !== f.boot) return false;
    if (f.trace && !(r.kind === "entry" && r.trace_id === f.trace)) return false;
    if (f.source && !(r.kind === "entry" && (r.source ?? "journal") === f.source)) return false;
    return true;
  }
  const filterOf = (u) => ({
    q: (u.searchParams.get("q") ?? "").toLowerCase(),
    severity: u.searchParams.get("severity") ?? "",
    unit: u.searchParams.get("unit") ?? "",
    boot: u.searchParams.get("boot") ?? "",
    trace: u.searchParams.get("trace") ?? "",
    source: u.searchParams.get("source") ?? "",
    since: u.searchParams.get("since") ? Date.parse(u.searchParams.get("since")) : 0,
    until: u.searchParams.get("until") ? Date.parse(u.searchParams.get("until")) : 0,
  });

  function sendEvent(res, event, data, id) {
    res.write(`${id ? `id: ${id}\n` : ""}event: ${event}\ndata: ${JSON.stringify(data)}\n\n`);
  }
  function broadcastStatus(env, machine) {
    const s = store(env, machine);
    const e = h.envByName(env);
    const mach = e?.machines.find((x) => x.name === machine);
    for (const sub of s.subs) sendEvent(sub.res, "status", statusOf(env, machine, mach));
  }

  function emit(env, machine, count, hostile) {
    const s = store(env, machine);
    const now = Date.now();
    for (let j = 0; j < count; j++) {
      const i = total(s);
      const t = now;
      const rec = {
        id: ids(i),
        kind: "entry",
        time: iso(t),
        received_at: iso(t),
        severity: j % 9 === 0 ? "err" : "info",
        unit: "app.service",
        identifier: "app",
        pid: 77,
        boot: BOOT_B,
        message: hostile
          ? HOSTILE[j % HOSTILE.length](i)
          : `live line ${i + 1}: something happened (${j + 1} of ${count})`,
      };
      if (rec.message.length > 65536) {
        rec.message = rec.message.slice(0, 65536);
        rec.truncated = true;
      }
      const c = (rec.message.match(CTRL) ?? []).length;
      if (c) rec.control = c;
      s.live.push(rec);
      for (const sub of s.subs) if (matches(rec, sub.f)) sendEvent(sub.res, "record", rec, rec.id);
    }
  }

  const refuse = (res, env, machine, e) => {
    const s = store(env, machine);
    if (s.scenario === "nologs") {
      h.apiError(res, 501, "This daemon does not keep logs.");
      return true;
    }
    if (s.scenario === "nostore" && e !== "status") {
      h.apiError(
        res,
        503,
        "No log store is turned on for this environment: turn on the plugin imbh, so logs can't be read now.",
        {
          code: "log_store_unavailable",
        },
      );
      return true;
    }
    return false;
  };

  /** The API: true when the request was answered here. */
  async function handle(req, res, path, method, url) {
    let m = /^\/environments\/([^/]+)\/logs\/status$/.exec(path);
    if (m && method === "GET") {
      const env = decodeURIComponent(m[1]);
      const e = h.envByName(env);
      if (!e) {
        h.apiError(res, 404, "That environment doesn't exist.");
        return true;
      }
      h.sync(res, {
        machines: e.machines.map((x) => statusOf(env, x.name, x)),
        store: { bytes: 0, limit_bytes: 536870912, records: 0, retention_hours: 168 },
      });
      return true;
    }
    m = /^\/environments\/([^/]+)\/machines\/([^/]+)\/logs(?:\/(status|follow|settings))?$/.exec(path);
    if (!m) return false;
    const [env, name, sub] = [decodeURIComponent(m[1]), decodeURIComponent(m[2]), m[3]];
    const e = h.envByName(env);
    const mach = e?.machines.find((x) => x.name === name);
    if (!mach) {
      h.apiError(res, 404, "That machine doesn't exist.");
      return true;
    }
    const s = store(env, name);
    const call = { kind: sub ?? "query", env, machine: name, method, search: url.search, at: Date.now(), inflight: 0 };
    calls.push(call);
    if (!sub && method === "GET") {
      // how many queries of this machine were being answered when this one came: a page asks for one at a time
      call.inflight = pending;
      pending++;
      res.on("close", () => {
        pending--;
      });
    }
    if (refuse(res, env, name, sub === "status" || sub === "settings" ? "status" : "")) return true;

    if (sub === "status" && method === "GET") {
      h.sync(res, statusOf(env, name, mach));
      return true;
    }
    if (sub === "settings" && method === "PUT") {
      const body = await h.readBody(req);
      if (!body || typeof body !== "object" || !("enabled" in body)) {
        h.apiError(res, 400, "enabled is required.");
        return true;
      }
      if (body.enabled === true) {
        setScenario(env, name, mach.state === "running" ? "following" : "waiting", body.from_start ? 300 : 0);
        s.source = "person";
        if (!body.from_start)
          s.live.push({ id: ids(0), kind: "started", time: iso(Date.now()), received_at: iso(Date.now()) });
      } else if (body.enabled === false) {
        const keep = total(s);
        Object.assign(s, { scenario: keep ? "offkept" : "off", enabled: false, source: "person", kept: keep ? 1 : 0 });
        broadcastStatus(env, name);
      } else {
        Object.assign(s, {
          scenario: s.n || s.live.length ? "offkept" : "off",
          enabled: false,
          source: "default",
          kept: s.n || s.live.length ? 1 : 0,
        });
        broadcastStatus(env, name);
      }
      h.sync(res, statusOf(env, name, mach));
      return true;
    }
    if (!sub && method === "DELETE") {
      const r = { records: total(s), bytes: total(s) * 180 };
      Object.assign(s, { n: 0, live: [], kept: 0 });
      h.sync(res, r);
      return true;
    }
    if (sub === "follow" && method === "GET") {
      const f = filterOf(url);
      res.writeHead(200, {
        "Content-Type": "text/event-stream",
        "Cache-Control": "no-store",
        Connection: "keep-alive",
      });
      res.write(": open\n\n");
      sendEvent(res, "status", statusOf(env, name, mach));
      const after = url.searchParams.get("after") || req.headers["last-event-id"] || "";
      if (after)
        for (let i = Number(after); i < total(s); i++) {
          const r = at(s, i);
          if (matches(r, f)) sendEvent(res, "record", r, r.id);
        }
      const subr = { res, f };
      s.subs.add(subr);
      const ping = setInterval(() => res.write(": ping\n\n"), 15000);
      req.on("close", () => {
        clearInterval(ping);
        s.subs.delete(subr);
      });
      return true;
    }
    if (!sub && method === "GET") {
      const f = filterOf(url);
      const limit = Math.min(1000, Number(url.searchParams.get("limit") ?? 200) || 200);
      const asc = url.searchParams.get("order") === "asc";
      const cursor = url.searchParams.get("page");
      const n = total(s);
      let i = cursor ? Number(cursor) : asc ? 0 : n - 1;
      if (cursor && !Number.isInteger(i)) {
        h.apiError(res, 400, "page is not a page token.");
        return true;
      }
      const records = [];
      let next;
      let searchedTo;
      const sparse = s.scenario === "sparse" && !!f.q;
      if (sparse) await new Promise((r) => setTimeout(r, 120));
      let looked = 0;
      for (; asc ? i < n : i >= 0; i += asc ? 1 : -1) {
        if (sparse && ++looked > 700) {
          next = String(i);
          searchedTo = at(s, i).received_at;
          break;
        }
        const r = at(s, i);
        if (!matches(r, f)) continue;
        if (records.length === limit) {
          next = String(i);
          break;
        }
        records.push(r);
      }
      h.sync(res, {
        records,
        ...(next !== undefined ? { next } : {}),
        ...(searchedTo ? { searched_to: searchedTo } : {}),
        status: statusOf(env, name, mach),
      });
      return true;
    }
    return false;
  }

  async function control(req, res, url, body) {
    const op = url.pathname.slice("/__mock/logs/".length);
    if (op === "scenario") {
      if (!setScenario(body?.env, body?.machine, body?.scenario, body?.n))
        return h.json(res, 400, { error: `unknown scenario ${body?.scenario}` });
      return h.json(res, 200, { ok: true });
    }
    if (op === "emit") {
      emit(body.env, body.machine, body.count ?? 1, !!body.hostile);
      return h.json(res, 200, { ok: true, total: total(store(body.env, body.machine)) });
    }
    if (op === "lag") {
      const s = store(body.env, body.machine);
      for (const sub of s.subs) {
        sendEvent(sub.res, "lagged", {});
        sub.res.end();
      }
      s.subs.clear();
      return h.json(res, 200, { ok: true });
    }
    if (op === "streams")
      return h.json(res, 200, {
        open: store(body?.env ?? url.searchParams.get("env"), body?.machine ?? url.searchParams.get("machine")).subs
          .size,
      });
    if (op === "calls") return h.json(res, 200, { calls });
    return h.json(res, 404, { error: "no such control" });
  }

  function reset() {
    for (const s of stores.values()) for (const sub of s.subs) sub.res.end();
    stores = new Map();
    calls = [];
  }
  return { handle, control, reset };
}
