// What the job queue plugin's own endpoints are to the web UI (internal/plugin/jobs, reached with the plugin call route), made up so that a test knows
// every state. The plugin is off to begin with: POST /__mock/plugins/scenario {jobs: true} lists it, POST /__mock/plugins/enable {env, name: "jobs"} turns
// it on. Then the environment has what a test seeds, and nothing else.
//   POST /__mock/jobs/seed   {env, jobs: [{id, machine, name?, slot?, state?, memory_mib?, waited_seconds?, moved?}], slots?, memory?}: the queue as it stands
//   GET  /__mock/jobs/calls  what was asked of the routes that change something, in order
// The routes answer as the plugin does: `{status, headers, body}`, a refusal naming its field (`{error, field}`), positions numbered in each kind's queue.

const NOW = () => new Date().toISOString();

export function createJobs(h) {
  let envs, calls;
  const reset = () => {
    envs = new Map();
    calls = [];
  };
  reset();
  const rec = (env) => {
    let e = envs.get(env);
    if (!e) envs.set(env, (e = { jobs: [], slots: undefined, memory: undefined }));
    return e;
  };

  /** The queue as the plugin lists it: the running jobs first, then each kind's queue in order, with positions. */
  const status = (env) => {
    const e = rec(env);
    const pos = { heavy: 0, light: 0 };
    const jobs = [...e.jobs.filter((j) => j.state === "running"), ...e.jobs.filter((j) => j.state !== "running")].map(
      (j) => ({
        id: j.id,
        machine: j.machine,
        ...(j.name === undefined ? {} : { name: j.name }),
        slot: j.slot ?? "heavy",
        state: j.state ?? "queued",
        source: "agent",
        position: (j.state ?? "queued") === "running" ? 0 : ++pos[j.slot ?? "heavy"],
        ...(j.memory_mib ? { memory_mib: j.memory_mib } : {}),
        ...(j.moved ? { moved: true } : {}),
        queued_at: NOW(),
        waited_seconds: j.waited_seconds ?? 0,
      }),
    );
    const used = (kind) => jobs.filter((j) => j.state === "running" && j.slot === kind).length;
    return {
      heartbeat_seconds: 15,
      slots: e.slots ?? [
        { kind: "heavy", used: used("heavy"), total: 1 },
        { kind: "light", used: used("light"), total: 4 },
      ],
      memory: e.memory ?? {
        budget_mib: 12288,
        used_mib: jobs.filter((j) => j.state === "running").reduce((a, j) => a + (j.memory_mib ?? 0), 0),
        host_mib: 16384,
        source: "host",
      },
      jobs,
    };
  };

  /** The plugin's endpoints for the plugin call route: {method, path, body?} -> {status, headers, body}. */
  function pluginCall(env, req) {
    const reply = (code, v) => ({
      status: code,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(v),
    });
    const refuse = (code, error, field) => reply(code, { error, ...(field ? { field } : {}) });
    const e = rec(env);
    let body = {};
    try {
      body = req.body ? JSON.parse(req.body) : {};
    } catch {
      return refuse(400, "the body is not JSON");
    }
    if (req.method === "GET" && req.path === "/v1/jobs") return reply(200, status(env));
    if (req.method === "POST" && req.path === "/v1/cancel") {
      calls.push({ env, path: req.path, body });
      const i = e.jobs.findIndex((j) => j.id === body.id);
      if (i < 0) return refuse(404, "no such job: it ended, or the id is not one of this environment's", "/id");
      e.jobs.splice(i, 1);
      h.broadcast({ kind: "changes", latest: String(Date.now()) });
      return reply(200, { id: body.id, released: true });
    }
    if (req.method === "POST" && req.path === "/v1/move") {
      calls.push({ env, path: req.path, body });
      const j = e.jobs.find((x) => x.id === body.id);
      if (!j) return refuse(404, "no such job: it ended, or the id is not one of this environment's", "/id");
      if (j.state === "running") return refuse(409, "a running job can't be moved", "/id");
      const rest = e.jobs.filter((x) => x !== j);
      let at = 0;
      if (!body.first) {
        const b = rest.findIndex((x) => x.id === body.before);
        if (b < 0) return refuse(404, "no such job to go before", "/before");
        at = b;
      }
      rest.splice(at, 0, { ...j, moved: true });
      e.jobs = rest;
      return reply(200, status(env));
    }
    return refuse(404, "no such endpoint");
  }

  async function control(req, res, url, body) {
    const p = url.pathname.replace("/__mock/jobs", "");
    if (p === "/calls") return h.json(res, 200, { calls });
    if (p === "/seed") {
      const e = rec(body.env);
      e.jobs = (body.jobs ?? []).map((j) => ({ ...j }));
      if (body.slots) e.slots = body.slots;
      if (body.memory) e.memory = body.memory;
      return h.json(res, 200, { ok: true });
    }
    return h.json(res, 404, { error: "no such control" });
  }

  return { reset, control, pluginCall };
}
