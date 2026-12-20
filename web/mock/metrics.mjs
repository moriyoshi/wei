// What machines use, as the daemon's metrics API shows it (getMachineMetrics, getEnvironmentMetrics).
//
// The figures are made up from the time alone, so that a test can know them. Each machine has a scenario (by default `normal`
// for a running machine and `stopped` for any other); tests change it with /__mock/metrics/scenario, and the clock with
// /__mock/metrics/clock (a fixed time makes the figures and the times of a test the same on every run).
//
//   normal    five charts with data (the last, Disk space, is a level of the root file system: 40 to 46 % of 32 GiB, in steps, with a clean-up every six hours); a restart-free hour; an `up` an hour and a half ago; a limit for processors and memory
//   fresh     the daemon began to keep figures half a minute ago: two points
//   restart   the machine restarted 25 minutes ago (a gap, a mark, memory begins low); a provision and a failed snapshot
//   nodisk    Incus gives no disk figures for this machine (unavailable, with the reason)
//   paused    sampling is paused (a reason), and the last figures are ten minutes old
//   stopped   the machine is not running: nothing to draw, with the reason
//   filling   the file system is filling: from about half to 97 % full over the day, so that the last hour is near its size
//   nofs      an older daemon: no file system figures at all, and nothing said about them (the chart is left out)
//   hostfs    Incus gives no file system figures for this machine, and says why (the chart says so where it would be)
//   nearlimit memory at 95 % of its limit and processors at their limit
//   backoff   Incus is slow, the interval has grown to 60 seconds
//   noincus   Incus can't be reached
//   hostile   reasons with markup and control characters in them (text, nothing else)
const MiB = 1048576;
const SCENARIOS = new Set([
  "normal",
  "fresh",
  "restart",
  "nodisk",
  "paused",
  "stopped",
  "nearlimit",
  "filling",
  "nofs",
  "hostfs",
  "backoff",
  "noincus",
  "hostile",
  "big",
]);

export function createMetrics(h) {
  let fixed; // seconds, or undefined for the real clock
  let scenarios = new Map(); // "env/machine" -> scenario
  let unkept = false;
  let calls = [];

  const nowS = () => Math.floor(fixed ?? Date.now() / 1000);
  const iso = (s) => new Date(s * 1000).toISOString();
  const key = (env, m) => `${env}/${m}`;
  const scenarioOf = (env, m) => scenarios.get(key(env, m.name)) ?? (m.state === "running" ? "normal" : "stopped");

  /** The figure at a time. Smooth, with a period of ten minutes, so that a chart has something to show. */
  function value(name, dir, t, sc, spec, slow = false) {
    // by the minute (a day) the period is hours, so that a day looks like a day
    const period = slow ? 10800 : 600;
    const ph = ((t % period) / period) * 2 * Math.PI;
    const memLimit = (spec?.memory_mib ?? 2048) * MiB;
    switch (name) {
      case "system.cpu.usage":
        return sc === "big"
          ? 12.75
          : sc === "nearlimit"
            ? (spec?.cpus ?? 2) * (0.93 + 0.05 * Math.sin(ph))
            : 0.5 + 0.4 * Math.sin(ph);
      case "system.memory.usage":
        return sc === "big"
          ? 1023 * MiB
          : sc === "nearlimit"
            ? memLimit * (0.9 + 0.05 * (((t / 60) % 10) / 10))
            : 200 * MiB + ((t / 60) % 30) * 8 * MiB;
      case "system.memory.cached":
        return 100 * MiB;
      case "system.filesystem.limit":
        return (spec?.disk_gib ?? 32) * 1024 * MiB;
      case "system.filesystem.usage": {
        const total = (spec?.disk_gib ?? 32) * 1024 * MiB;
        // a disk fills in steps (a build, a log, a download), and a clean-up gives some back now and then
        if (sc === "filling") return total * Math.min(0.97, 0.97 - 0.45 * ((nowS() - t) / 86400) ** 0.8);
        if (sc === "big") return total * 0.999;
        return total * (0.4 + (0.06 * Math.floor((t % 21600) / 900)) / 24);
      }
      case "system.disk.io":
        return dir === "write" ? 2e5 * (1 + Math.sin(ph)) : 1e5;
      case "system.network.io":
        return dir === "transmit" ? 5e3 : 2e4 * (1 + Math.cos(ph));
    }
    return NaN;
  }

  const FIGURES = [
    { name: "system.cpu.usage", unit: "{cpu}", description: "Processor time in use, in processors" },
    { name: "system.memory.usage", unit: "By", description: "Memory in use, without the cache that can be given back" },
    { name: "system.memory.cached", unit: "By", description: "Memory that holds files and can be given back" },
    { name: "system.disk.io", unit: "By/s", dir: "read", description: "Disk traffic" },
    { name: "system.disk.io", unit: "By/s", dir: "write", description: "Disk traffic" },
    { name: "system.filesystem.usage", unit: "By", description: "Space used on the root file system" },
    { name: "system.network.io", unit: "By/s", dir: "receive", description: "Network traffic" },
    { name: "system.network.io", unit: "By/s", dir: "transmit", description: "Network traffic" },
  ];

  const sampling = (sc, now) => {
    switch (sc) {
      case "stopped":
        return { state: "idle", interval_seconds: 15 };
      case "paused":
        return {
          state: "paused",
          interval_seconds: 15,
          last_sample_at: iso(now - 600),
          reason: "reading the figures would stall the machine, which is writing to its disk",
        };
      case "backoff":
        return { state: "backing_off", interval_seconds: 60, last_sample_at: iso(now - 40) };
      case "noincus":
        return { state: "no_incus", interval_seconds: 15, reason: "Incus did not answer" };
      case "hostile":
        return {
          state: "paused",
          interval_seconds: 15,
          reason: "<img src=x onerror=alert(1)>‮ reversed\u0007 " + "x".repeat(400),
        };
      default:
        return { state: "sampling", interval_seconds: 15, last_sample_at: iso(now - (now % 15)) };
    }
  };

  function machineMetrics(env, m, url) {
    const now = nowS();
    const sc = scenarioOf(env.name, m);
    const spec = m.spec;
    const q = url.searchParams;
    const until = now;
    let since = q.get("since") ? Math.floor(Date.parse(q.get("since")) / 1000) : until - 3600;
    if (Number.isNaN(since)) return { error: [400, "since must be a time like 2026-12-17T10:00:00Z."] };
    if (since < now - 86400) return { error: [400, "The figures are kept for 24 hours."] };
    if (since >= until) since = until - 1;
    let step = Number(q.get("step") ?? 0) || 15;
    step = Math.max(15, Math.ceil(step / 15) * 15);
    if (since < now - 3600 && step < 60) step = 60;
    if (since < now - 3600 || step >= 60) step = Math.ceil(step / 60) * 60;
    while (Math.floor((until - since) / step) + 1 > 1440) step += 60;
    const times = [];
    for (let t = Math.floor(since / step) * step; t <= until; t += step) times.push(t);

    const histSince = sc === "fresh" ? now - 30 : now - 30 * 3600;
    const lastSample = sc === "paused" ? now - 600 : now;
    const restartAt = sc === "restart" ? now - 25 * 60 : undefined;
    const out = {
      machine: m.name,
      start: iso(since),
      end: iso(until),
      step_seconds: step,
      times,
      series: [],
      unavailable: [],
      operations: [],
      restarts: [],
      sampling: sampling(sc, now),
    };
    if (sc === "stopped" || sc === "noincus") {
      const why = sc === "stopped" ? "the machine is not running" : "Incus can't be reached";
      for (const f of FIGURES.filter((f) => f.dir !== "write" && f.name !== "system.memory.cached"))
        out.unavailable.push({ name: f.name, ...(f.dir ? { attributes: { direction: f.dir } } : {}), reason: why });
      return { ok: out };
    }
    out.history_since = iso(histSince);
    for (const f of FIGURES) {
      if ((sc === "nodisk" || sc === "hostile") && f.name === "system.disk.io") continue;
      if ((sc === "nofs" || sc === "hostfs") && f.name === "system.filesystem.usage") continue;
      const values = times.map((t) => {
        // a step that began before the figures did and is not over has what there is of it, as the daemon's store gives it
        if (t + step <= histSince || t > lastSample) return null;
        // A restart: the counters begin anew, so the step it falls in has no rate, and memory starts low. A level of space is no counter.
        if (
          restartAt !== undefined &&
          t >= restartAt - 15 &&
          t <= restartAt + 15 &&
          f.name !== "system.filesystem.usage"
        )
          return null;
        let v = value(f.name, f.dir, t, sc, spec, step > 15);
        if (restartAt !== undefined && t > restartAt && f.name === "system.memory.usage")
          v = Math.max(80 * MiB, v - 120 * MiB + Math.min(120 * MiB, (t - restartAt) * 0.12 * MiB));
        return v;
      });
      out.series.push({
        name: f.name,
        unit: f.unit,
        description: f.description,
        ...(f.dir ? { attributes: { direction: f.dir } } : {}),
        values,
        ...(step > 15
          ? { max: values.map((v, i) => (v === null ? null : v * (1.15 + 0.25 * Math.abs(Math.sin(times[i] / 900))))) }
          : {}),
      });
    }
    if (sc === "nodisk")
      for (const dir of ["read", "write"])
        out.unavailable.push({
          name: "system.disk.io",
          attributes: { direction: dir },
          reason: "Incus gives no disk figures for a virtual machine that has no Incus agent",
        });
    if (sc === "hostfs")
      out.unavailable.push({
        name: "system.filesystem.usage",
        reason: "Incus gives no file system figures for a virtual machine that has no Incus agent",
      });
    if (sc === "hostile")
      out.unavailable.push({
        name: "system.disk.io",
        attributes: { direction: "read" },
        reason: "<b>bold</b> ‮gnirts\u0007 " + "y".repeat(300),
      });
    const limits = [
      ["system.memory.limit", "By", (spec?.memory_mib ?? 2048) * MiB],
      ["system.cpu.limit", "{cpu}", spec?.cpus ?? 2],
      ...(sc === "nofs" || sc === "hostfs"
        ? []
        : [["system.filesystem.limit", "By", value("system.filesystem.limit", undefined, now, sc, spec)]]),
    ];
    for (const [name, unit, v] of limits)
      out.series.push({ name, unit, values: times.map((t) => (t + step <= histSince || t > lastSample ? null : v)) });
    const op = (id, action, status, from, to) => ({
      id,
      action,
      status,
      created_at: iso(from),
      ...(to ? { finished_at: iso(to) } : {}),
    });
    if (sc === "restart") {
      out.restarts = [restartAt];
      out.operations = [
        op("11111111-1111-4111-8111-111111111111", "provision", "succeeded", now - 40 * 60, now - 38 * 60),
        op("22222222-2222-4222-8222-222222222222", "snapshot_save", "failed", now - 31 * 60, now - 31 * 60 + 5),
        op("33333333-3333-4333-8333-333333333333", "up", "succeeded", restartAt - 20, restartAt + 20),
      ];
    } else if (sc !== "fresh") {
      out.operations = [op("44444444-4444-4444-8444-444444444444", "up", "succeeded", now - 90 * 60, now - 88 * 60)];
    }
    out.operations = out.operations.filter((o) => (o.finished_at ? Date.parse(o.finished_at) / 1000 : now) >= since);
    out.restarts = out.restarts.filter((r) => r >= since);
    return { ok: out };
  }

  function latest(env, only) {
    const now = nowS();
    const machines = [];
    let sampled = "sampling";
    for (const m of env.machines) {
      if (only.length && !only.includes(m.name)) continue;
      const sc = scenarioOf(env.name, m);
      if (sc === "stopped" || sc === "noincus" || sc === "paused") {
        machines.push({
          machine: m.name,
          values: [],
          unavailable: [
            {
              name: "system.cpu.usage",
              reason: sc === "stopped" ? "the machine is not running" : "nothing is being measured now",
            },
          ],
        });
        continue;
      }
      const t = now - (now % 15);
      const v = (name, dir) => ({
        name,
        unit: name.includes("memory") ? "By" : name.includes("cpu") ? "{cpu}" : "By/s",
        ...(dir ? { attributes: { direction: dir } } : {}),
        value: value(name, dir, t, sc, m.spec),
      });
      machines.push({
        machine: m.name,
        at: iso(t),
        values: [
          v("system.cpu.usage"),
          v("system.memory.usage"),
          v("system.network.io", "receive"),
          v("system.network.io", "transmit"),
        ],
        unavailable: [],
      });
    }
    return { machines, sampling: { state: sampled, interval_seconds: 15 } };
  }

  /** The API: true when the request was answered here. */
  async function handle(req, res, path, method, url) {
    let m = /^\/environments\/([^/]+)\/machines\/([^/]+)\/metrics$/.exec(path);
    if (m && method === "GET") {
      const [env, name] = [decodeURIComponent(m[1]), decodeURIComponent(m[2])];
      const e = h.envByName(env);
      const mach = e?.machines.find((x) => x.name === name);
      if (!mach) {
        h.apiError(res, 404, "That machine doesn't exist.");
        return true;
      }
      calls.push({
        kind: "machine",
        env,
        machine: name,
        since: url.searchParams.get("since") ?? "",
        step: url.searchParams.get("step") ?? "",
        at: Date.now(),
      });
      if (unkept) {
        h.apiError(res, 501, "This daemon does not keep metrics.");
        return true;
      }
      const r = machineMetrics(e, mach, url);
      if (r.error) h.apiError(res, r.error[0], r.error[1]);
      else h.sync(res, r.ok);
      return true;
    }
    m = /^\/environments\/([^/]+)\/metrics\/trend$/.exec(path);
    if (m && method === "GET") {
      const env = decodeURIComponent(m[1]);
      const e = h.envByName(env);
      if (!e) {
        h.apiError(res, 404, "That environment doesn't exist.");
        return true;
      }
      calls.push({
        kind: "trend",
        env,
        since: url.searchParams.get("since") ?? "",
        step: url.searchParams.get("step") ?? "",
        at: Date.now(),
      });
      if (unkept) {
        h.apiError(res, 501, "This daemon does not keep metrics.");
        return true;
      }
      const out = {
        start: "",
        end: "",
        step_seconds: 15,
        machines: [],
        sampling: { state: "sampling", interval_seconds: 15 },
      };
      for (const mach of e.machines) {
        if (mach.state !== "running") continue;
        const r = machineMetrics(e, mach, url);
        if (r.error) {
          h.apiError(res, r.error[0], r.error[1]);
          return true;
        }
        const mm = r.ok;
        out.start = mm.start;
        out.end = mm.end;
        out.step_seconds = mm.step_seconds;
        const pick = (n, dir) =>
          mm.series.find((x) => x.name === n && x.attributes?.direction === dir && (dir || !x.attributes))?.values ??
          [];
        out.machines.push({
          machine: mach.name,
          times: mm.times,
          cpu: pick("system.cpu.usage"),
          memory: pick("system.memory.usage"),
          disk_read: pick("system.disk.io", "read"),
          disk_write: pick("system.disk.io", "write"),
          network_receive: pick("system.network.io", "receive"),
          network_transmit: pick("system.network.io", "transmit"),
        });
      }
      h.sync(res, out);
      return true;
    }
    m = /^\/environments\/([^/]+)\/metrics$/.exec(path);
    if (m && method === "GET") {
      const env = decodeURIComponent(m[1]);
      const e = h.envByName(env);
      if (!e) {
        h.apiError(res, 404, "That environment doesn't exist.");
        return true;
      }
      calls.push({ kind: "environment", env, machines: url.searchParams.get("machines") ?? "", at: Date.now() });
      if (unkept) {
        h.apiError(res, 501, "This daemon does not keep metrics.");
        return true;
      }
      const only = (url.searchParams.get("machines") ?? "").split(",").filter(Boolean);
      h.sync(res, latest(e, only));
      return true;
    }
    return false;
  }

  function control(req, res, url, body) {
    const op = url.pathname.slice("/__mock/metrics/".length);
    if (op === "scenario") {
      if (!SCENARIOS.has(body?.scenario)) return h.json(res, 400, { error: `unknown scenario ${body?.scenario}` });
      scenarios.set(key(body.env, body.machine), body.scenario);
      return h.json(res, 200, { ok: true });
    }
    if (op === "clock") {
      if (body?.now === null) fixed = undefined;
      else if (body?.now !== undefined) fixed = Math.floor(Date.parse(body.now) / 1000);
      if (body?.advance) fixed = (fixed ?? Math.floor(Date.now() / 1000)) + Number(body.advance);
      return h.json(res, 200, { now: nowS() });
    }
    if (op === "unkept") {
      unkept = body?.on !== false;
      return h.json(res, 200, { ok: true });
    }
    if (op === "calls") return h.json(res, 200, { calls });
    return h.json(res, 404, { error: "no such control" });
  }

  function reset() {
    fixed = undefined;
    scenarios = new Map();
    unkept = false;
    calls = [];
  }
  return { handle, control, reset };
}
