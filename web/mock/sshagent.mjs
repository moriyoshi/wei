// What the daemon's ssh-agent API is to the web UI (api/openapi.yaml, tag `ssh-agent`), made up so that a test knows every state.
//
// shop/db has a policy from its Vagrantfile (logins to github.com only, a person confirms each); every other machine has none (origin off). A
// person's policy (PUT) wins until DELETE. A change of a machine's policy ends its grants and its waiting questions, as the daemon does.
// The overview that the `ssh_agent` event carries lists the questions that wait and those answered or expired in the last minutes, as the
// daemon's does (`pending.List("")`): a page keeps the ones that wait.
//
// Controls (not part of the contract):
//   POST /__mock/ssh-agent/raise    {env, machine, kind, user, host_names, host_fingerprint, namespace, digest, key, program, attempts, first_ago, expires_in}
//                                   a signature waits for a person; answers {id}. The same key and purpose again is one more attempt.
//   POST /__mock/ssh-agent/decide   {id, decision, scope, minutes}: another window decides (the event goes out)
//   POST /__mock/ssh-agent/expire   {id}: the question gave up
//   POST /__mock/ssh-agent/forget   {id}: the question is gone with no event (a restart)
//   POST /__mock/ssh-agent/policy   {env, machine, policy, source, force}: a policy that changed outside the page (the CLI, another window, the Vagrantfile); the daemon sends
//                                   no event for it unless a question went with it (a gap, as the egress mock says of machines), so `force` sends one
//   POST /__mock/ssh-agent/scenario {enabled, global, confirm_seconds, max_grant_minutes, insecure, known}: what the daemon says about itself
//   POST /__mock/ssh-agent/session {env, machine, lease}: a shell that the daemon gives (or doesn't give) an agent socket, as a web terminal's start does (the
//                                   daemon's Begin): the machine's last_session says how it went. `lease: true` is a session of `wei ssh`.
//   POST /__mock/ssh-agent/last     {env, machine, last}: sets the machine's last_session as it is (a failure in the machine, say)
//   POST /__mock/ssh-agent/counters {env, machine, sessions, leases, counters}
//   POST /__mock/ssh-agent/log      {env, entries}: adds lines to an environment's log
//   GET  /__mock/ssh-agent/calls    what was asked of the routes that change something, in order
const FP = (n) =>
  `SHA256:${(n + "-wei-mock-fingerprint-0123456789ABCDEFGHIJKLMNOPQRSTUV")
    .slice(0, 43)
    .padEnd(43, "A")
    .replace(/[^A-Za-z0-9+/]/g, "x")}`;
export const WORK_KEY = FP("worklaptop");
export const OTHER_KEY = FP("otherkey");
const HOSTS = { "github.com": FP("githubhostkey"), "gitlab.com": FP("gitlabhostkey") };

const KEEP_FINISHED_MS = 10 * 60_000;

export function createSSHAgent(h) {
  let cfg, items, recs, logs, calls, serial, counters, sessions, grants, lastSent, known, lasts;
  const reset = () => {
    cfg = {
      enabled: true,
      global: { configured: true, kind: "socket", state: "ok" },
      confirm_seconds: 60,
      max_grant_minutes: 60,
      insecure: false,
    };
    known = { ...HOSTS };
    items = new Map();
    recs = new Map();
    logs = new Map();
    calls = [];
    counters = new Map();
    sessions = new Map();
    grants = new Map();
    lasts = new Map();
    serial = 0;
    lastSent = undefined;
    recs.set("shop/db", { spec: { enabled: true, hosts: ["github.com"], confirm: "each", source: "any" } });
  };
  const now = () => new Date().toISOString();
  const ago = (s) => new Date(Date.now() - s * 1000).toISOString();
  const kOf = (env, machine) => `${env}/${machine}`;

  // ---- policies ----------------------------------------------------------------------------------------------------------------

  const normalize = (p) => ({
    enabled: !!p.enabled,
    ...(p.keys?.length ? { keys: p.keys } : {}),
    ...(p.hosts?.length ? { hosts: p.hosts } : {}),
    confirm: p.confirm || "each",
    source: p.source || "any",
  });
  const effective = (k) => {
    const r = recs.get(k);
    if (r?.person) return { policy: r.person, origin: "person" };
    if (r?.spec) return { policy: r.spec, origin: "vagrantfile" };
    return { policy: normalize({ enabled: false }), origin: "off" };
  };
  const FINGERPRINT = /^SHA256:[A-Za-z0-9+/]{43}$/;

  /** The daemon's ParsePolicy: the complaints (keyed by the pointer the daemon gives them), and what the hosts resolved to. */
  function parse(p) {
    const fields = [];
    const hosts = [];
    const problems = [];
    if (p.confirm !== undefined && !["each", "never"].includes(p.confirm))
      fields.push({ pointer: "/confirm", reason: `confirm: ${JSON.stringify(p.confirm)} is not each or never` });
    if (p.source !== undefined && !["any", "cli", "daemon"].includes(p.source))
      fields.push({ pointer: "/source", reason: `source: ${JSON.stringify(p.source)} is not any, cli or daemon` });
    if ((p.keys ?? []).length > 256) fields.push({ pointer: "/keys", reason: "keys: at most 256" });
    for (const [i, k] of (p.keys ?? []).entries())
      if (!FINGERPRINT.test(k))
        fields.push({
          pointer: `/keys/${i}`,
          reason: `keys[${i}]: ${JSON.stringify(k)} is not a SHA256 fingerprint (SHA256: and 43 characters, as \`ssh-keygen -l\` prints it)`,
        });
    if ((p.hosts ?? []).length > 128) fields.push({ pointer: "/hosts", reason: "hosts: at most 128" });
    for (const [i, line] of (p.hosts ?? []).entries()) {
      const bad = (why) => fields.push({ pointer: `/hosts/${i}`, reason: `hosts[${i}]: ${why}` });
      const words = String(line).trim().split(/\s+/);
      if (!line.trim() || line.length > 2048) bad("is empty or too long");
      else if (words.length === 1) {
        const fp = known[words[0]];
        if (fp) hosts.push({ names: [words[0]], fingerprints: [fp] });
        else
          bad(
            `${JSON.stringify(words[0])} is not in any known_hosts file the daemon reads: give it as "name SHA256:..." or "name key-type key"`,
          );
      } else if (words.length === 2) {
        if (FINGERPRINT.test(words[1])) hosts.push({ names: words[0].split(","), fingerprints: [words[1]] });
        else bad(`${JSON.stringify(words[1])} is not a SHA256 fingerprint`);
      } else if (words.length === 3) hosts.push({ names: words[0].split(","), fingerprints: [FP(words[2])] });
      else bad("is not a name, a name and a fingerprint, or a name and a key");
    }
    // An entry that can't be used is kept as a problem, and what it would have allowed is refused (the daemon's SetPerson refuses it instead).
    return { fields, hosts, problems };
  }

  // ---- the overview, and the event -------------------------------------------------------------------------------------------------

  const gc = () => {
    for (const [id, it] of items)
      if (it.state !== "waiting" && Date.now() - Date.parse(it.last_at) > KEEP_FINISHED_MS) items.delete(id);
  };
  const overview = () => {
    gc();
    return {
      enabled: cfg.enabled,
      global: cfg.global,
      confirm_seconds: cfg.confirm_seconds,
      max_grant_minutes: cfg.max_grant_minutes,
      pending: [...items.values()].map(publicItem),
    };
  };
  const publicItem = ({ akey: _a, mkey: _b, ...it }) => it;
  const push = (force = false) => {
    const ov = overview();
    const text = JSON.stringify(ov);
    if (text === lastSent && !force) return;
    lastSent = text;
    h.broadcast({ kind: "ssh_agent", ssh_agent: ov });
  };
  // A stream that opens is sent the overview, whatever the last one was.
  const first = () => {
    lastSent = JSON.stringify(overview());
    return { kind: "ssh_agent", ssh_agent: overview() };
  };
  const log = (env, e) => {
    if (!logs.has(env)) logs.set(env, []);
    const l = logs.get(env);
    l.push({ time: now(), ...e });
    if (l.length > 200) l.shift();
  };

  function machineView(env, machine) {
    const k = kOf(env, machine);
    const { policy, origin } = effective(k);
    const parsed = parse(policy);
    const last = lasts.get(k);
    return {
      environment: env,
      machine,
      enabled: !!policy.enabled && cfg.enabled,
      origin,
      policy,
      ...(parsed.fields.length ? { problems: parsed.fields.map((f) => f.reason) } : {}),
      ...(parsed.hosts.length ? { hosts: parsed.hosts } : {}),
      sessions: sessions.get(k) ?? 0,
      leases: 0,
      counters: counters.get(k) ?? { listed: 0, signed: 0, refused: 0, asked: 0, denied: 0 },
      global: cfg.global.state,
      ...(last ? { last_session: lastView(last) } : {}),
    };
  }

  // What the daemon's Begin makes of a session (internal/sshagent/service.go): no socket when it has no source, else a socket, whose agent may not answer.
  const NO_SOURCE = {
    no_lease:
      "the machine takes only the agent of a command line (source: cli), and this session has none: web terminals and provisioners never do; use wei ssh from a shell that has an agent",
    no_daemon_agent:
      "the machine takes only the daemon's agent (source: daemon), and the daemon has none: set ssh_agent.socket or ssh_agent.command",
    no_agent:
      "this session carries no command-line agent (web terminals and provisioners never do) and the daemon has none: set ssh_agent.socket or ssh_agent.command, or use wei ssh from a shell that has an agent",
  };
  const lastView = (l) =>
    l.socket && l.viaGlobal && cfg.global.state === "down"
      ? { at: l.at, socket: true, why: "agent_down", message: cfg.global.message ?? "" }
      : { at: l.at, socket: l.socket, ...(l.why ? { why: l.why } : {}), ...(l.message ? { message: l.message } : {}) };
  function begin(env, machine, lease = false) {
    const k = kOf(env, machine);
    const { policy } = effective(k);
    if (!cfg.enabled || !policy.enabled) return;
    const source = policy.source || "any";
    const hasGlobal = cfg.global.configured && cfg.global.state !== "absent";
    let why;
    if (source === "cli" && !lease) why = "no_lease";
    else if (source === "daemon" && !hasGlobal) why = "no_daemon_agent";
    else if (source === "any" && !lease && !hasGlobal) why = "no_agent";
    lasts.set(
      k,
      why
        ? { at: now(), socket: false, why, message: NO_SOURCE[why] }
        : { at: now(), socket: true, viaGlobal: source === "daemon" || !lease },
    );
    push(true); // the daemon tells its watchers that something changed
  }

  /** A change of the policy ends what was granted and what waits (the daemon's policyChanged). */
  function changed(env, machine, before, after) {
    if (before === after) return;
    const k = kOf(env, machine);
    for (const [id, it] of items) {
      if (it.mkey !== k) continue;
      if (it.state === "waiting") {
        it.state = "expired";
        it.last_at = now();
      }
      items.delete(id);
    }
    grants.delete(k);
    lasts.delete(k);
    push();
  }

  // ---- questions ----------------------------------------------------------------------------------------------------------------------

  const purposeKey = (p) =>
    p.kind === "userauth"
      ? `ua:${p.host_fingerprint}`
      : p.kind === "sshsig"
        ? `sig:${p.namespace}`
        : `other:${p.digest}`;

  function raise(b) {
    const env = b.env ?? "shop";
    const machine = b.machine ?? "web";
    const kind = b.kind ?? "userauth";
    const purpose = {
      kind,
      ...(kind === "userauth"
        ? {
            user: b.user ?? "git",
            host_fingerprint: b.host_fingerprint ?? HOSTS["github.com"],
            host_type: "ssh-ed25519",
            ...(b.host_names ? { host_names: b.host_names } : b.host_fingerprint ? {} : { host_names: ["github.com"] }),
          }
        : {}),
      ...(kind === "sshsig" ? { namespace: b.namespace ?? "git" } : {}),
      ...(kind === "other"
        ? { digest: b.digest ?? "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08" }
        : {}),
    };
    const key = { fingerprint: WORK_KEY, type: "ssh-ed25519", comment: "work laptop", ...b.key };
    const mkey = kOf(env, machine);
    const ak = `${mkey}|${key.fingerprint}|${purposeKey(purpose)}`;
    const old = [...items.values()].find((x) => x.akey === ak && x.state === "waiting");
    if (old) {
      old.attempts += b.attempts ?? 1;
      old.last_at = now();
      push();
      return old;
    }
    const id = `sa_${(++serial).toString(16).padStart(16, "0")}`;
    const it = {
      akey: ak,
      mkey,
      id,
      environment: env,
      machine,
      state: "waiting",
      key,
      purpose,
      ...(b.program ? { program: b.program } : { program: { name: "ssh", pid: 4121, user: "dev" } }),
      attempts: b.attempts ?? 1,
      created_at: ago(b.first_ago ?? 0),
      last_at: now(),
      expires_at: new Date(Date.now() + (b.expires_in ?? cfg.confirm_seconds) * 1000).toISOString(),
    };
    items.set(id, it);
    const c = counters.get(mkey) ?? { listed: 0, signed: 0, refused: 0, asked: 0, denied: 0 };
    counters.set(mkey, { ...c, asked: c.asked + 1 });
    log(env, { machine, kind: "ask", key: key.fingerprint, purpose });
    push();
    return it;
  }
  const publicOne = (it) => publicItem(it);

  function decide(it, body, who) {
    const allow = body.decision === "allow";
    const scope = body.scope || "once";
    it.state = allow ? "allowed" : "denied";
    it.decided_by = who;
    it.scope = scope;
    it.last_at = now();
    log(it.environment, {
      machine: it.machine,
      kind: "decide",
      outcome: it.state === "allowed" ? "allowed" : "denied",
      reason: scope,
      key: it.key.fingerprint,
      purpose: it.purpose,
      by: who,
    });
    if (allow && scope === "minutes" && (it.purpose.kind === "userauth" || it.purpose.kind === "sshsig")) {
      const mins = Math.min(body.minutes || 10, cfg.max_grant_minutes);
      const until = new Date(Date.now() + mins * 60_000).toISOString();
      grants.set(`${it.mkey}|${it.key.fingerprint}|${purposeKey(it.purpose)}`, until);
      log(it.environment, {
        machine: it.machine,
        kind: "grant",
        outcome: "allowed",
        reason: until,
        key: it.key.fingerprint,
        purpose: it.purpose,
        by: who,
      });
    }
    if (!allow) {
      const c = counters.get(it.mkey) ?? { listed: 0, signed: 0, refused: 0, asked: 0, denied: 0 };
      counters.set(it.mkey, { ...c, denied: c.denied + 1 });
    }
    push();
  }

  // ---- the routes ------------------------------------------------------------------------------------------------------------------------

  const invalid = (res, fields) =>
    h.apiError(
      res,
      400,
      `invalid request: ${fields.length === 1 ? `${fields[0].pointer}: ${fields[0].reason}` : `${fields.length} problems`}`,
      { fields },
    );
  const off = (res) => (
    h.apiError(res, 409, "ssh-agent forwarding is turned off in the daemon's configuration", { code: "ssh_agent_off" }),
    true
  );
  const insecure = (res) =>
    cfg.insecure
      ? (
          h.apiError(
            res,
            403,
            "what machines may sign is not decided over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket",
            { code: "insecure_origin" },
          ),
          true
        )
      : false;

  async function handle(req, res, path, method) {
    const seg = path.split("/").filter(Boolean).map(decodeURIComponent);
    if (path === "/ssh-agent" && method === "GET") return (h.sync(res, overview()), true);
    if (seg[0] !== "environments" || !seg[1]) return false;
    const env = seg[1];
    const e = h.envByName(env);
    // /environments/{env}/machines/{m}/ssh-agent
    if (seg[2] === "machines" && seg[4] === "ssh-agent" && !seg[5]) {
      const m = e?.machines.find((x) => x.name === seg[3]);
      if (!m) return (h.apiError(res, 404, `no machine "${seg[3]}"`), true);
      if (method === "GET") return (h.sync(res, machineView(env, m.name)), true);
      if (method === "PUT") {
        const b = await h.readBody(req);
        calls.push({ method, path, body: b });
        if (!cfg.enabled) return off(res);
        if (insecure(res)) return true;
        if (!b || typeof b !== "object" || typeof b.enabled !== "boolean")
          return (invalid(res, [{ pointer: "/enabled", reason: "required" }]), true);
        const parsed = parse(b);
        if (parsed.fields.length) return (invalid(res, parsed.fields), true);
        const k = kOf(env, m.name);
        const before = JSON.stringify(effective(k));
        const r = recs.get(k) ?? {};
        r.person = normalize(b);
        recs.set(k, r);
        log(env, {
          machine: m.name,
          kind: "policy",
          outcome: "set",
          reason: `enabled=${b.enabled} keys=${b.keys?.length ?? 0} hosts=${b.hosts?.length ?? 0} confirm=${b.confirm || "each"} source=${b.source || "any"}`,
          by: "web",
        });
        changed(env, m.name, before, JSON.stringify(effective(k)));
        return (h.sync(res, machineView(env, m.name)), true);
      }
      if (method === "DELETE") {
        calls.push({ method, path });
        if (insecure(res)) return true;
        const k = kOf(env, m.name);
        const before = JSON.stringify(effective(k));
        const r = recs.get(k);
        if (r) delete r.person;
        log(env, { machine: m.name, kind: "policy", outcome: "reset", by: "web" });
        changed(env, m.name, before, JSON.stringify(effective(k)));
        return (h.sync(res, machineView(env, m.name)), true);
      }
      return false;
    }
    if (seg[2] !== "ssh-agent") return false;
    if (!e) return (h.apiError(res, 404, `no environment "${env}"`), true);
    if (seg[3] === "pending" && !seg[4] && method === "GET")
      return (
        h.sync(
          res,
          overview().pending.filter((p) => p.environment === env),
        ),
        true
      );
    if (seg[3] === "pending" && seg[4] && method === "POST") {
      const b = await h.readBody(req);
      calls.push({ method, path, body: b });
      if (!cfg.enabled) return off(res);
      if (insecure(res)) return true;
      const it = items.get(seg[4]);
      if (!it || it.environment !== env) return (h.apiError(res, 404, "no such request"), true);
      if (!b || !["allow", "deny"].includes(b.decision))
        return (invalid(res, [{ pointer: "/decision", reason: "must be allow or deny" }]), true);
      if (b.scope !== undefined && !["once", "minutes"].includes(b.scope))
        return (invalid(res, [{ pointer: "/scope", reason: "must be once or minutes" }]), true);
      if (b.minutes !== undefined && (!Number.isInteger(b.minutes) || b.minutes < 1 || b.minutes > 1440))
        return (invalid(res, [{ pointer: "/minutes", reason: "must be between 1 and 1440" }]), true);
      if (it.state === "allowed" || it.state === "denied") {
        // The same answer again is `200`; the opposite is `409` with the code only, as the daemon sends it.
        if ((it.state === "allowed") === (b.decision === "allow")) return (h.sync(res, publicOne(it)), true);
        return (h.apiError(res, 409, "the request was decided already", { code: "already_decided" }), true);
      }
      decide(it, b, "web");
      return (h.sync(res, publicOne(it)), true);
    }
    if (seg[3] === "log" && method === "GET") return (h.sync(res, { entries: logs.get(env) ?? [] }), true);
    return false;
  }

  async function control(req, res, url, body) {
    const p = url.pathname.replace("/__mock/ssh-agent", "");
    if (p === "/raise") return h.json(res, 200, { id: raise(body ?? {}).id });
    if (p === "/decide") {
      const it = items.get(body?.id);
      if (!it) return h.json(res, 404, { error: "no such request" });
      decide(it, { decision: body.decision ?? "allow", scope: body.scope ?? "once", minutes: body.minutes }, "socket");
      return h.json(res, 200, { ok: true });
    }
    if (p === "/expire") {
      const it = items.get(body?.id);
      if (!it) return h.json(res, 404, { error: "no such request" });
      it.state = "expired";
      it.last_at = now();
      push();
      return h.json(res, 200, { ok: true });
    }
    if (p === "/forget") {
      // The daemon restarted: the request is gone and nobody said so.
      items.delete(body?.id);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/policy") {
      const k = kOf(body.env, body.machine);
      const before = JSON.stringify(effective(k));
      const r = recs.get(k) ?? {};
      r[body.source === "spec" ? "spec" : "person"] = body.policy ? normalize(body.policy) : undefined;
      if (!body.policy) delete r[body.source === "spec" ? "spec" : "person"];
      recs.set(k, r);
      changed(body.env, body.machine, before, JSON.stringify(effective(k)));
      // The overview has no policy, so the daemon says nothing of a change that did not touch a question; `force` makes the page hear of it.
      if (body.force) push(true);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/scenario") {
      const { global, known: kn, ...rest } = body ?? {};
      if (global) cfg.global = global;
      if (kn) known = { ...known, ...kn };
      Object.assign(cfg, rest);
      push(true);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/session") {
      begin(body.env, body.machine, !!body.lease);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/last") {
      lasts.set(kOf(body.env, body.machine), { at: now(), ...body.last });
      push(true);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/counters") {
      const k = kOf(body.env, body.machine);
      if (body.sessions !== undefined) sessions.set(k, body.sessions);
      if (body.counters) counters.set(k, { listed: 0, signed: 0, refused: 0, asked: 0, denied: 0, ...body.counters });
      return h.json(res, 200, { ok: true });
    }
    if (p === "/log") {
      for (const e of body.entries ?? []) log(body.env, e);
      push(true);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/calls") return h.json(res, 200, { calls });
    return h.json(res, 404, { error: "no such control" });
  }

  /** A machine launched from a box with `forward_agent` has the daemon's defaults (what `ssh.forward_agent` of a spec gives). */
  function launched(env, machine, body) {
    if (!body.forward_agent) return;
    const r = recs.get(kOf(env, machine)) ?? {};
    r.spec = normalize({ enabled: true, ...body.ssh_agent });
    recs.set(kOf(env, machine), r);
    push(true);
  }

  reset();
  return { handle, control, reset, first, launched, begin, enabled: () => cfg.enabled };
}
