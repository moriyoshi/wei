// What applications in a machine send over OpenTelemetry, as the daemon's telemetry API shows it (getMachineTelemetryStatus,
// setMachineTelemetry, searchMachineTraces, getMachineTrace, listMachineAppMetrics, queryMachineAppMetric): made up from an
// index and the clock, so that a test knows every trace and every figure.
//
// A machine has a scenario (by default `off`, as the daemon has it); tests change it with /__mock/telemetry/scenario {env, machine, scenario, n}:
//   off        telemetry is off, nothing kept            offkept   off, with traces and metrics kept from before
//   data       listening, 120 traces (n) and 5 metrics   empty     listening, nothing has arrived yet
//   dropped    like data, with what the limits left out  big       listening, 3000 traces (paging)
//   hostile    like data, with hostile text in names, attributes, events and labels
//   waiting    on, the machine is not running            unsupported / failing: with the reason (Windows, an old agent; the port is taken)
//   nostore    the store keeps no telemetry (501 for everything)
// eBPF tracing (OBI) beside it: setMachineTelemetryEbpf (PUT .../telemetry/ebpf) and `ebpf` in the status, as the fake daemon models it: turning it on while
// telemetry is off is a 400 for `/enabled`; with telemetry on and the machine running it is `tracing` (mode `container`, `vm` for a VM). /__mock/telemetry/ebpf
// {env, machine, state?, reason?, restarts?, unsupported?} makes it say something else (unsupported with a reason, failing, ...); {clear: true} takes that back.
// Trace i began i * 30 seconds ago. Every 7th trace has an error, every 11th is slow, trace 3 has a span whose parent is not in it,
// trace 5 is fourteen levels deep. /__mock/telemetry/emit {env, machine, count} adds traces that began just now.
const SVCS = ["shop-api", "checkout", "db-worker"];
const hex = (n, len) => n.toString(16).padStart(len, "0");
// A trace has an ordinal: 0 is the newest of those that were there from the start; the ones that /emit adds are -1, -2, ...
const traceId = (o) => `7ace${hex(o + 100000, 6)}${"0123456789abcdef".repeat(2).slice(0, 22)}`;
const spanId = (o, j) => hex(0x100000 + (o + 100000) * 64 + j, 16);

const HOSTILE = {
  name: "<img src=x onerror=alert(1)> \u202egnp.exe \u001b[31mred\u001b[0m",
  attr: "<script>alert(1)</script>\u0000 https://evil.example/login?next=javascript:alert(1) \u2066isolated\u2069",
  long: "v".repeat(1024),
};

export function createTelemetry(h) {
  let stores = new Map();
  let calls = [];
  const key = (e, m) => `${e}/${m}`;
  const iso = (ms) => new Date(ms).toISOString().replace(/\.(\d{3})Z$/, ".$1000Z");

  function store(env, machine) {
    const k = key(env, machine);
    let s = stores.get(k);
    if (!s) {
      s = {
        scenario: "off",
        enabled: false,
        source: "default",
        n: 0,
        extra: 0,
        emitAt: 0,
        t0: 0,
        kept: false,
        metrics: false,
        ebpf: undefined,
        ebpfForce: undefined,
      };
      stores.set(k, s);
    }
    return s;
  }
  const SCEN = {
    off: { enabled: false, source: "default", n: 0 },
    offkept: { enabled: false, source: "person", n: 120, kept: true, metrics: true },
    data: { enabled: true, source: "person", n: 120, metrics: true },
    dropped: { enabled: true, source: "person", n: 120, metrics: true },
    big: { enabled: true, source: "project", n: 3000, metrics: true },
    hostile: { enabled: true, source: "person", n: 40, metrics: true },
    empty: { enabled: true, source: "project", n: 0 },
    waiting: { enabled: true, source: "project", n: 40, metrics: true },
    unsupported: { enabled: false, source: "default", n: 0 },
    failing: { enabled: true, source: "person", n: 0 },
    nostore: { enabled: false, source: "default", n: 0 },
  };
  function setScenario(env, machine, name, n) {
    const d = SCEN[name];
    if (!d) return false;
    Object.assign(store(env, machine), {
      t0: Math.floor(Date.now() / 60000) * 60000,
      scenario: name,
      enabled: d.enabled,
      source: d.source,
      n: n ?? d.n,
      extra: 0,
      kept: d.kept ?? false,
      metrics: d.metrics ?? false,
    });
    return true;
  }
  const total = (s) => s.n + s.extra;
  const startOf = (s, o) => (o < 0 ? s.emitAt + (-o - 1) * 1000 : s.t0 - o * 30000);
  const ordinals = (s) => Array.from({ length: s.n + s.extra }, (_, k) => k - s.extra);

  /** The spans of trace i (0 is the newest), as a list. */
  function spansOf(s, o) {
    const i = Math.abs(o);
    const hostile = s.scenario === "hostile";
    const start = startOf(s, o);
    const svc = SVCS[i % 3];
    const slow = i % 11 === 4;
    const bad = i % 7 === 2;
    const tid = traceId(o);
    const mk = (j, parent, name, off, dur, opt = {}) => ({
      trace_id: tid,
      span_id: spanId(o, j),
      ...(parent === undefined ? {} : { parent_span_id: parent === "x" ? "ffffffffffffffff" : spanId(o, parent) }),
      name,
      kind: opt.kind ?? "internal",
      service: opt.service ?? svc,
      start: iso(start + off),
      duration_ns: Math.round(dur * 1e6),
      ...(opt.error
        ? { status_code: "ERROR", status_message: opt.message ?? "boom" }
        : opt.ok
          ? { status_code: "OK" }
          : {}),
      attributes: { "http.method": "GET", "http.route": "/orders", ...opt.attrs },
      resource: {
        "service.name": opt.service ?? svc,
        "service.version": "1.4.2",
        "host.name": "web",
        "wei.environment": "shop",
        "wei.machine": "web",
      },
      ...(opt.events ? { events: opt.events } : {}),
      ...(opt.skewed ? { time_skewed: true } : {}),
    });
    const root = slow ? 1800 + (i % 5) * 100 : 40 + (i % 9) * 6;
    const out = [
      mk(0, undefined, hostile && i % 2 === 0 ? HOSTILE.name : "GET /orders", 0, root, {
        kind: "server",
        ok: !bad,
        error: false,
        attrs: {
          "http.status_code": bad ? "500" : "200",
          ...(hostile && i % 2 === 0
            ? { "user.note": HOSTILE.attr, payload: HOSTILE.long, [HOSTILE.name]: "key is hostile too" }
            : {}),
        },
      }),
      mk(1, 0, "auth.check", 2, 6, { service: "checkout", kind: "client" }),
      mk(2, 0, "db.query", 10, slow ? root - 40 : 20 + (i % 4) * 3, {
        service: "db-worker",
        kind: "client",
        attrs: { "db.system": "postgresql", "db.statement": "select * from orders where id = $1" },
      }),
      mk(3, 2, "pg.exec", 12, slow ? root - 60 : 14, {
        service: "db-worker",
        error: bad,
        message: "deadlock detected",
        events: bad
          ? [
              {
                time: iso(start + 20),
                name: "exception",
                attributes: {
                  "exception.type": "DeadlockError",
                  "exception.message": hostile ? HOSTILE.attr : "deadlock detected",
                },
              },
            ]
          : [{ time: iso(start + 13), name: "rows.fetched", attributes: { count: "3" } }],
      }),
      mk(4, 0, "cache.get", Math.round(root * 0.6), 3, { kind: "client" }),
      mk(5, 0, "render", Math.round(root * 0.65), Math.max(4, Math.round(root * 0.3))),
    ];
    if (bad) out[2] = { ...out[2], status_code: "ERROR", status_message: "query failed" };
    if (o === 3) out.push(mk(6, "x", "late.callback", Math.round(root * 0.8), 5, { skewed: true }));
    if (o === 5)
      for (let d = 7; d < 21; d++)
        out.push(mk(d, d === 7 ? 0 : d - 1, `level ${d - 6}`, 20 + d, Math.max(2, 60 - d * 3)));
    return out;
  }
  const summary = (s, o) => {
    const sp = spansOf(s, o);
    const end = Math.max(...sp.map((x) => Date.parse(x.start) + x.duration_ns / 1e6));
    const root = sp.find((x) => !x.parent_span_id);
    return {
      trace_id: traceId(o),
      root_name: root.name,
      service: root.service,
      start: root.start,
      duration_ns: Math.round((end - Date.parse(root.start)) * 1e6),
      spans: sp.length,
      ...(sp.some((x) => x.status_code === "ERROR")
        ? { errors: sp.filter((x) => x.status_code === "ERROR").length }
        : {}),
    };
  };

  const METRICS = [
    {
      name: "http.server.request.duration",
      kind: "histogram",
      unit: "s",
      series: [{ route: "/orders" }, { route: "/health" }, { route: "/cart" }],
    },
    {
      name: "http.server.request.count",
      kind: "sum",
      unit: "{request}",
      series: [{ route: "/orders" }, { route: "/health" }],
    },
    { name: "process.memory.usage", kind: "gauge", unit: "By", series: [{ "service.name": "shop-api" }] },
    { name: "queue.depth", kind: "gauge", unit: "1", series: [{ queue: "emails" }, { queue: "invoices" }] },
    {
      name: "process.cpu.utilization",
      kind: "gauge",
      unit: "1",
      series: [{ "service.name": "shop-api" }, { "service.name": "checkout" }],
    },
  ];
  function metricValue(m, si, t) {
    const ph = (t / 1000 / 600) * 2 * Math.PI + si;
    switch (m.name) {
      case "http.server.request.duration":
        return 0.05 + 0.03 * Math.sin(ph) + si * 0.02;
      case "http.server.request.count":
        return Math.floor((((t % 86400000) / 1000) * (si + 1)) / 10);
      case "process.memory.usage":
        return 180e6 + 20e6 * Math.sin(ph);
      case "queue.depth":
        return Math.max(0, Math.round(20 + 15 * Math.sin(ph * 2) * (si ? 0.4 : 1)));
      default:
        return 0.35 + 0.2 * Math.sin(ph) + si * 0.1;
    }
  }

  /** The status of eBPF tracing, as the fake daemon models it. */
  function ebpfOf(s, mach) {
    const on = s.ebpf ?? false;
    const out = { enabled: on, source: s.ebpf === undefined ? "default" : "person", state: "off" };
    if (!on) return out;
    out.mode = mach?.type === "vm" ? "vm" : "container";
    out.version = "1.0.1";
    const f = s.ebpfForce;
    if (f?.state) {
      Object.assign(out, { state: f.state, restarts: f.restarts ?? 0 }, f.reason ? { reason: f.reason } : {});
      return out;
    }
    if (!s.enabled)
      Object.assign(out, { state: "waiting", reason: "telemetry is off for this machine: turn it on first" });
    else if (mach?.state !== "running") Object.assign(out, { state: "waiting", reason: "the machine is not running" });
    else Object.assign(out, { state: "tracing", restarts: 0, since: iso(Date.now() - 60000) });
    return out;
  }

  function statusOf(env, machine, mach) {
    const s = store(env, machine);
    const base = {
      machine,
      enabled: s.enabled,
      source: s.source,
      state: "off",
      taken: { requests: 0, bytes: 0, logs: 0, spans: 0, points: 0 },
      ebpf: ebpfOf(s, mach),
    };
    const have = total(s) > 0 || s.metrics;
    const stored = have ? { store_bytes: total(s) * 2400 + 90000 } : {};
    const taken =
      have && s.enabled
        ? {
            taken: { requests: 180 + total(s), bytes: 4_200_000, logs: 640, spans: total(s) * 6, points: 5200 },
            last_at: iso(Date.now() - 4000),
          }
        : {};
    switch (s.scenario) {
      case "off":
        return base;
      case "offkept":
        return { ...base, ...stored };
      case "data":
      case "big":
      case "hostile":
        return { ...base, state: "listening", listen: ["127.0.0.1:4318", "[::1]:4318"], ...stored, ...taken };
      case "dropped":
        return {
          ...base,
          state: "listening",
          listen: ["127.0.0.1:4318"],
          ...stored,
          ...taken,
          dropped: { rate: 12, invalid: 3, attributes: 41, items: 250, series: 9, skewed: 2 },
        };
      case "empty":
        return { ...base, state: "listening", listen: ["127.0.0.1:4318"] };
      case "waiting":
        return { ...base, state: "waiting", reason: "the machine is not running", ...stored };
      case "unsupported":
        return { ...base, state: "unsupported", reason: "the Windows guest agent does not take OpenTelemetry yet" };
      case "failing":
        return { ...base, state: "failing", reason: "127.0.0.1:4318 is in use by another program in the machine" };
      default:
        return base;
    }
  }

  const q = (u, k) => u.searchParams.get(k) ?? "";
  async function handle(req, res, path, method, url) {
    const m =
      /^\/environments\/([^/]+)\/machines\/([^/]+)\/telemetry\/(status|settings|ebpf|traces|metrics|metrics\/range|traces\/([^/]+))$/.exec(
        path,
      );
    if (!m) return false;
    const [env, name, sub, tid] = [decodeURIComponent(m[1]), decodeURIComponent(m[2]), m[3], m[4]];
    const e = h.envByName(env);
    const mach = e?.machines.find((x) => x.name === name);
    if (!mach) {
      h.apiError(res, 404, "That machine doesn't exist.");
      return true;
    }
    const s = store(env, name);
    calls.push({ kind: tid ? "trace" : sub, env, machine: name, method, search: url.search, at: Date.now() });
    if (s.scenario === "nostore") {
      h.apiError(res, 501, "This daemon does not take telemetry.");
      return true;
    }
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
      if (s.scenario === "unsupported") {
        h.apiError(res, 409, "Telemetry is not supported for this machine.");
        return true;
      }
      if (body.enabled === true) {
        const keep = total(s);
        Object.assign(s, {
          scenario: mach.state === "running" ? (keep ? "data" : "empty") : "waiting",
          enabled: true,
          source: "person",
          n: keep,
          kept: false,
        });
      } else {
        const keep = total(s);
        Object.assign(s, {
          scenario: keep ? "offkept" : "off",
          enabled: false,
          source: body.enabled === false ? "person" : "default",
          kept: keep > 0,
        });
      }
      h.sync(res, statusOf(env, name, mach));
      return true;
    }
    if (sub === "ebpf" && method === "PUT") {
      const body = await h.readBody(req);
      if (!body || typeof body !== "object" || !("enabled" in body)) {
        h.apiError(res, 400, "enabled is required.");
        return true;
      }
      if (body.enabled === true && !s.enabled) {
        h.apiError(res, 400, "eBPF tracing needs telemetry: turn telemetry on for the machine first", {
          fields: [{ pointer: "/enabled", reason: "telemetry is off for this machine: turn it on first" }],
        });
        return true;
      }
      if (body.enabled === true && s.ebpfNotInstalled) {
        h.apiError(
          res,
          409,
          "eBPF tracing needs OBI, which is not on this computer: install the wei-obi package (apt install wei-obi)",
          {
            code: "obi_not_installed",
          },
        );
        return true;
      }
      s.ebpf = typeof body.enabled === "boolean" ? body.enabled : undefined;
      h.sync(res, statusOf(env, name, mach));
      return true;
    }
    if (method !== "GET") return false;
    const live = total(s) > 0 || s.metrics;
    if (sub === "traces") {
      const svc = q(url, "service");
      const nm = q(url, "name").toLowerCase();
      const errors = q(url, "errors") === "true";
      const minMs = Number(q(url, "min_duration_ms") || 0);
      const since = q(url, "since") ? Date.parse(q(url, "since")) : 0;
      const until = q(url, "until") ? Date.parse(q(url, "until")) : Infinity;
      const limit = Math.min(500, Number(q(url, "limit") || 50) || 50);
      const out = [];
      let truncated = false;
      for (const o of ordinals(s)) {
        const sp = spansOf(s, o);
        const sum = summary(s, o);
        const at = Date.parse(sum.start);
        if (at < since || at >= until) continue;
        if ((svc || nm) && !sp.some((x) => (!svc || x.service === svc) && (!nm || x.name.toLowerCase().includes(nm))))
          continue;
        if (errors && !sum.errors) continue;
        if (sum.duration_ns < minMs * 1e6) continue;
        if (out.length === limit) {
          truncated = true;
          break;
        }
        out.push(sum);
      }
      out.sort((a, b) => Date.parse(b.start) - Date.parse(a.start));
      h.sync(res, { traces: out, ...(truncated ? { truncated: true } : {}) });
      return true;
    }
    if (tid) {
      if (!/^[0-9a-fA-F]{32}$/.test(tid)) {
        h.apiError(res, 400, "The trace id is 32 hexadecimal digits.");
        return true;
      }
      const o = ordinals(s).find((k) => traceId(k) === tid.toLowerCase());
      h.sync(res, { trace_id: tid.toLowerCase(), spans: o === undefined ? [] : spansOf(s, o) });
      return true;
    }
    if (sub === "metrics") {
      h.sync(res, {
        metrics:
          live && s.metrics
            ? METRICS.map((x) => ({ name: x.name, kind: x.kind, unit: x.unit, series: x.series.length }))
            : [],
      });
      return true;
    }
    if (sub === "metrics/range") {
      const name2 = q(url, "name");
      if (!name2) {
        h.apiError(res, 400, "name is required.");
        return true;
      }
      const mt = s.metrics ? METRICS.find((x) => x.name === name2) : undefined;
      const until = q(url, "until") ? Date.parse(q(url, "until")) : Date.now();
      const since = q(url, "since") ? Date.parse(q(url, "since")) : until - 3600000;
      const step = Number(q(url, "step_ms")) || Math.max(1000, Math.round((until - since) / 300));
      const want = url.searchParams.getAll("label").map((l) => l.split(/=(.*)/s));
      const out = {
        name: name2,
        kind: mt?.kind ?? "",
        ...(mt?.unit ? { unit: mt.unit } : {}),
        start: new Date(since).toISOString(),
        end: new Date(until).toISOString(),
        step_ms: step,
        series: [],
      };
      if (mt) {
        mt.series.forEach((labels, si) => {
          const l = { "service.name": labels["service.name"] ?? "shop-api", ...labels, "wei.machine": name };
          if (!want.every(([k, v]) => l[k] === v)) return;
          const points = [];
          for (let t = Math.ceil(since / step) * step; t <= until; t += step) {
            // queue.depth stops reporting for a quarter of an hour (an application that was down): a gap
            if (mt.name === "queue.depth" && until - t > 20 * 60000 && until - t < 35 * 60000) continue;
            const v = metricValue(mt, si, t);
            points.push({
              time: iso(t),
              value: v,
              ...(mt.kind === "histogram" ? { count: 40 + ((t / step) % 17) } : {}),
            });
          }
          out.series.push({ labels: l, points });
        });
      }
      h.sync(res, out);
      return true;
    }
    return false;
  }

  async function control(req, res, url, body) {
    const op = url.pathname.slice("/__mock/telemetry/".length);
    if (op === "scenario") {
      if (!setScenario(body?.env, body?.machine, body?.scenario, body?.n))
        return h.json(res, 400, { error: `unknown scenario ${body?.scenario}` });
      return h.json(res, 200, { ok: true });
    }
    if (op === "ebpf") {
      const s = store(body.env, body.machine);
      if ("notInstalled" in body) s.ebpfNotInstalled = !!body.notInstalled; // the package wei-obi is not installed: turning it on is a 409
      s.ebpfForce = body.clear
        ? undefined
        : {
            state: body.unsupported ? "unsupported" : (body.state ?? "tracing"),
            reason: body.unsupported ?? body.reason,
            restarts: body.restarts,
          };
      return h.json(res, 200, { ok: true });
    }
    if (op === "emit") {
      const s = store(body.env, body.machine);
      if (!s.extra) s.emitAt = Date.now();
      s.extra += body.count ?? 1;
      return h.json(res, 200, { ok: true, total: total(s) });
    }
    if (op === "calls") return h.json(res, 200, { calls });
    return h.json(res, 404, { error: "no such control" });
  }
  function reset() {
    stores = new Map();
    calls = [];
  }
  return { handle, control, reset };
}
