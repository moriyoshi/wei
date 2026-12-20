// What the daemon's incus_config API is to the web UI (api/openapi.yaml, tag `incus-config`), made up so that a test knows every state.
//
// A machine's `incus_config` keys that are not on the daemon's list are held back, and the machine's view says so (`incus_config`). Nothing is
// held to begin with, so that no other test sees a card or a count; a test makes what it needs:
//   POST /__mock/incus-config/hold   {env, machine, held: [{key, value, class?, reason?, state?}], allowed?: [{key, value}], applied?: [{key, value}], insecure?}: the machine's
//                                   Vagrantfile has these keys (a spec was stored, as when the CLI sends one); the event goes out
//   GET  /__mock/incus-config/calls  what was asked of the route that changes something, in order
// A decision is judged as the daemon judges it: each key with the value that was shown, and a key that is not held so (any more) is 409.
export function createIncusConfig(h) {
  let calls, insecure;
  const reset = () => {
    calls = [];
    insecure = false;
  };
  reset();
  const now = () => new Date().toISOString();

  const find = (env, machine) => {
    const e = h.envByName(env);
    const m = e?.machines.find((x) => x.name === machine);
    return e && m ? { e, m } : undefined;
  };
  const stateOf = (env, machine, m) => ({
    environment: env,
    machine,
    isolated: false,
    applied: (m.incus_config?.allowed ?? []).map(({ key, value }) => ({
      key,
      value,
    })),
    held: m.incus_config?.held ?? [],
    allowed: m.incus_config?.allowed ?? [],
  });
  const settle = (m) => {
    const ic = m.incus_config;
    if (ic && !(ic.held?.length || ic.allowed?.length)) delete m.incus_config;
  };

  async function handle(req, res, path, method) {
    const mm = /^\/environments\/([^/]+)\/machines\/([^/]+)\/incus-config(\/:decide)?$/.exec(path);
    if (path === "/incus-config/allowlist" && method === "GET")
      return (
        h.sync(res, {
          safe: [],
          extra: [],
          held: [],
          never: [],
          isolated_never: [],
        }),
        true
      );
    if (!mm) return false;
    const env = decodeURIComponent(mm[1]);
    const machine = decodeURIComponent(mm[2]);
    const hit = find(env, machine);
    if (!hit) return (h.apiError(res, 404, "no such machine"), true);
    const { e, m } = hit;
    if (!mm[3]) return method === "GET" ? (h.sync(res, stateOf(env, machine, m)), true) : false;
    if (method !== "POST") return false;
    if (insecure)
      return (
        h.apiError(res, 403, "which Incus options a machine gets is not decided over plain http", {
          code: "insecure_origin",
        }),
        true
      );
    const b = await h.readBody(req);
    calls.push({ method, path, body: b });
    if (!["allow", "decline", "revoke"].includes(b?.decision))
      return (
        h.apiError(res, 400, "invalid request: /decision", {
          fields: [
            {
              pointer: "/decision",
              reason: "must be one of allow, decline, revoke",
            },
          ],
        }),
        true
      );
    if (!Array.isArray(b.keys) || b.keys.length === 0)
      return (
        h.apiError(res, 400, "invalid request: /keys", {
          fields: [
            {
              pointer: "/keys",
              reason: "names at least one key (as shown, with its value)",
            },
          ],
        }),
        true
      );
    const ic = (m.incus_config ??= { held: [], allowed: [] });
    ic.held ??= [];
    ic.allowed ??= [];
    for (const k of b.keys) {
      const held = ic.held.find((x) => x.key === k.key && x.value === k.value);
      const allowed = ic.allowed.find((x) => x.key === k.key && x.value === k.value);
      if (b.decision === "revoke" ? !allowed : !held && !(b.decision === "allow" && allowed))
        return (
          h.apiError(
            res,
            409,
            `incus_config ${k.key}=${JSON.stringify(k.value)} is not ${b.decision === "revoke" ? "allowed" : "waiting for an answer"} now (the Vagrantfile changed since it was shown): nothing was changed`,
            { code: "incus_config_changed" },
          ),
          true
        );
    }
    for (const k of b.keys) {
      if (b.decision === "allow") {
        const i = ic.held.findIndex((x) => x.key === k.key);
        if (i >= 0) ic.held.splice(i, 1);
        if (!ic.allowed.some((x) => x.key === k.key))
          ic.allowed.push({ key: k.key, value: k.value, by: "web", at: now() });
      } else if (b.decision === "decline") {
        const x = ic.held.find((y) => y.key === k.key);
        if (x) x.state = "declined";
      } else {
        const i = ic.allowed.findIndex((x) => x.key === k.key);
        if (i >= 0) ic.allowed.splice(i, 1);
        ic.held.push({
          key: k.key,
          value: k.value,
          class: "unchecked",
          reason: "is not on the list of safe options",
          state: "pending",
        });
      }
    }
    if (b.decision !== "decline") m.spec_pending = true; // the machine has the change at its next reload
    settle(m);
    h.pushEnv(e);
    return (h.sync(res, stateOf(env, machine, m)), true);
  }

  async function control(req, res, url, body) {
    const p = url.pathname.replace("/__mock/incus-config", "");
    if (p === "/hold") {
      const hit = find(body.env, body.machine);
      if (!hit) return h.json(res, 404, { error: "no such machine" });
      if (body.insecure !== undefined) insecure = !!body.insecure;
      hit.m.incus_config = {
        held: (body.held ?? []).map((x) => ({
          key: x.key,
          value: x.value,
          class: x.class ?? "raw",
          reason: x.reason ?? "hands Incus's own configuration to the instance",
          state: x.state ?? "pending",
        })),
        allowed: (body.allowed ?? []).map((x) => ({
          key: x.key,
          value: x.value,
          by: "web",
          at: now(),
        })),
      };
      // The Vagrantfile's keys are in the stored spec too, with the ones on the list that apply (`applied`).
      hit.m.spec.incus_config = {
        ...Object.fromEntries((body.applied ?? []).map((x) => [x.key, x.value])),
        ...Object.fromEntries([...hit.m.incus_config.held, ...hit.m.incus_config.allowed].map((x) => [x.key, x.value])),
      };
      settle(hit.m);
      h.pushEnv(hit.e);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/calls" && req.method === "GET") return h.json(res, 200, { calls });
    return h.json(res, 404, { error: "unknown control" });
  }

  return { handle, control, reset };
}
