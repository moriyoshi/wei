// What the daemon says of the application inside a machine, and the restart of it (api/openapi.yaml: MachineLifecycle, PendingParameter,
// MachineParameter, `:restart-app`, `restart_app` of `:up`). Made up, with the daemon's own words where the contract has them.
//
//   POST /environments/E/machines/M/:restart-app   an operation `app_restart`: phase `restarting` while it runs; on success the machine has
//                                                   nothing pending; on failure (see `fail_restart`) nothing is rolled back and pending stays
//
// What a machine says is `lifecycle` and `parameters` of the machine in the state stream (an `environment` event follows every change).
//
// Controls (not part of the contract):
//   POST /__mock/lifecycle  {env, machine, lifecycle, parameters, fail_restart, restart_ms}
//       lifecycle: null (the machine has none) or an object, completed with the defaults (`pending` may be a list of names: each is a `restart`
//       parameter); parameters: null or [{name, title?, value, apply, truncated?}]; fail_restart: a text (the next restarts fail with it) or
//       false; restart_ms: how long a restart takes (default 900). Publishes the machine, and writes `pending` and `settled` lines of the change log.
//   POST /__mock/new-machine {env, name, preset, state}   adds a machine to an environment; `preset: "cache"` is a valkey-like service box
//   GET  /__mock/lifecycle/calls                         what `:restart-app` and `:up` were asked, in order: [{what, env, machine?, body}]

import { lifecycleOf, cacheParameters } from "./data.mjs";

const pendingList = (l) => (l?.pending ?? []).map((p) => (typeof p === "string" ? { name: p, apply: "restart" } : p));
const namesOf = (l) => pendingList(l).map((p) => p.name);

export function createLifecycle(h) {
  let calls = [];
  const reset = () => {
    calls = [];
  };

  const log = (e, m, action, outcome, detail) =>
    h.changes.add({
      environment: e.name,
      kind: "lifecycle",
      action,
      subject: m.name,
      machines: [m.name],
      by: `machine:${m.name}`,
      outcome,
      ...(detail ? { detail } : {}),
    });

  /** Sets what a machine says, and writes what a change of `pending` is in the change log. */
  function set(e, m, lifecycle) {
    const was = namesOf(m.lifecycle);
    if (lifecycle === null) delete m.lifecycle;
    else if (lifecycle) {
      m.lifecycle = lifecycleOf({ ...lifecycle, pending: pendingList(lifecycle) });
      if (!m.lifecycle.pending.length) delete m.lifecycle.pending;
      if (m.lifecycle.launcher === null) delete m.lifecycle.launcher; // a box with no launcher
    }
    const now = namesOf(m.lifecycle);
    if (!was.length && now.length) log(e, m, "pending", "ok", now.join(", "));
    else if (was.length && !now.length) log(e, m, "settled", "ok");
  }

  const refuse = (res, reason) =>
    h.apiError(res, 409, `${reason[0].toUpperCase()}${reason.slice(1)}.`, {
      fields: [{ pointer: "/machine/lifecycle/launcher", reason }],
    });

  /** POST .../:restart-app */
  async function restart(req, res, e, m) {
    const body = (await h.readBody(req)) ?? {};
    calls.push({ what: "restart-app", env: e.name, machine: m.name, body });
    if (Object.keys(body).length)
      return h.apiError(res, 400, `invalid request: /${Object.keys(body)[0]}: unknown field`, {
        fields: Object.keys(body).map((k) => ({ pointer: `/${k}`, reason: "unknown field" })),
      });
    if (m.state !== "running") return refuse(res, "the machine is not running");
    if (!m.lifecycle?.launcher) return refuse(res, "the machine's box has no launcher to restart");
    if (m.lifecycle.supported === false)
      return refuse(res, "the guest agent in the machine is too old to restart the application; update it");
    if (m.operation)
      return h.apiError(res, 409, `${m.name} is busy with another operation.`, { operation: m.operation });
    const names = namesOf(m.lifecycle);
    const ms = m.mock_restart?.ms ?? 900;
    const op = h.startOperation("app_restart", e.name, [m.name], async (ctx) => {
      const phase = (p, launcher) => {
        if (!ctx.live || !m.lifecycle) return;
        m.lifecycle = {
          ...m.lifecycle,
          phase: p,
          ...(launcher ? { launcher: { ...m.lifecycle.launcher, ...launcher } } : {}),
        };
        h.pushEnv(e);
      };
      phase("restarting");
      try {
        ctx.step(m.name, "Restarting the application");
        ctx.output(m.name, "lifecycle", "systemctl restart postgres.service\n");
        await h.sleep(ms);
        if (ctx.cancelled) throw new Error("cancelled");
        const fail = m.mock_restart?.fail;
        if (fail) {
          ctx.output(m.name, "lifecycle", "waiting for the application to answer...\n");
          ctx.output(m.name, "lifecycle", `${fail}\n`, "stderr");
          if (m.service) m.service = { ...m.service, state: "failed", detail: fail };
          phase("idle", { state: "failed" });
          log(e, m, "restart", "failed", names.join(", "));
          throw new Error(fail);
        }
        ctx.step(m.name, "Waiting for the application to answer");
        await h.sleep(ms / 2);
        if (m.service && m.service.state !== "ready") {
          m.service = { ...m.service, state: "ready" };
          delete m.service.detail;
        }
        if (ctx.live && m.lifecycle) {
          const { pending: _pending, ...rest } = m.lifecycle;
          m.lifecycle = { ...rest, phase: "idle", launcher: { ...rest.launcher, state: "ready" } };
        }
        log(e, m, "restart", "ok", names.join(", "));
        if (names.length) log(e, m, "settled", "ok");
      } finally {
        if (m.lifecycle?.phase === "restarting") phase("idle");
        if (ctx.live) h.pushEnv(e);
      }
    });
    return h.sync(res, op, 202);
  }

  /** What `:up` and `:reload` say of `restart_app`; true when it answered. */
  function checkUp(res, action, body) {
    if (body.restart_app === undefined) return false;
    if (action === "reload") {
      h.apiError(res, 400, "invalid request: /restart_app: reload does not take it", {
        fields: [
          {
            pointer: "/restart_app",
            reason:
              "not supported by reload: it restarts the machine and so the application; use up with restart_app, or :restart-app",
          },
        ],
      });
      return true;
    }
    if (typeof body.restart_app !== "boolean") {
      h.apiError(res, 400, "invalid request: /restart_app: must be true or false", {
        fields: [{ pointer: "/restart_app", reason: "must be true or false" }],
      });
      return true;
    }
    return false;
  }

  /** What an `up` that is asked to restart does to what waits (the mock restarts nothing: it clears `pending`). */
  function afterUp(e, targets, body) {
    calls.push({ what: "up", env: e.name, body });
    if (body.restart_app !== true) return;
    for (const m of targets) {
      if (!m.lifecycle?.pending?.length) continue;
      const { pending: _p, ...rest } = m.lifecycle;
      m.lifecycle = rest;
      log(e, m, "settled", "ok");
    }
    h.pushEnv(e);
  }

  async function control(req, res, url, body) {
    if (url.pathname === "/__mock/lifecycle/calls") return h.json(res, 200, { calls });
    if (url.pathname === "/__mock/new-machine") {
      const e = h.envByName(body?.env);
      if (!e) return h.json(res, 404, { error: "no such environment" });
      if (e.machines.some((x) => x.name === body.name)) return h.json(res, 409, { error: "exists" });
      const cache = body.preset === "cache";
      const m = h.makeMachine(body.name, {
        env: e.name,
        state: body.state ?? "running",
        box: cache ? "wei/valkey" : (body.box ?? "images:debian/13/cloud"),
        synced_folders: [],
        addresses: ["10.20.30.9"],
        ...(cache ? { lifecycle: lifecycleOf(), parameters: cacheParameters() } : {}),
      });
      e.machines.push(m);
      h.pushEnv(e);
      return h.json(res, 200, { ok: true });
    }
    // /__mock/lifecycle
    const e = h.envByName(body?.env);
    const m = e?.machines.find((x) => x.name === body.machine);
    if (!m) return h.json(res, 404, { error: "no such machine" });
    if ("parameters" in body) {
      if (body.parameters === null) delete m.parameters;
      else m.parameters = body.parameters;
    }
    if ("fail_restart" in body || "restart_ms" in body)
      m.mock_restart = {
        ...m.mock_restart,
        ...("fail_restart" in body ? { fail: body.fail_restart || undefined } : {}),
        ...("restart_ms" in body ? { ms: body.restart_ms } : {}),
      };
    if ("lifecycle" in body) set(e, m, body.lifecycle);
    h.pushEnv(e);
    return h.json(res, 200, { ok: true });
  }

  return { restart, checkUp, afterUp, control, reset };
}
