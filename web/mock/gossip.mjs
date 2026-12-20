// What the daemon's Gossip API is to the web UI (api/openapi.yaml, tag `gossip`, and the plugin's own `status`, `log` and `diff` reached with the plugin
// call route), made up so that a test knows every state.
//
// Gossip is a plugin: nothing here answers for an environment where it is off (409 `plugin_off`, as the daemon does). A test turns it on with
// POST /__mock/plugins/scenario {gossip: true} and POST /__mock/plugins/enable {env, name: "gossip"}. Then the environment has what the
// controls give it, and nothing else: no remote, no push, and the branches of its machines that the default status lists.
//   POST /__mock/gossip/seed     {env, remotes?, proposals?, pushes?, machines?, leaf?, port?}: sets what the environment has (a remote is a GossipRemote, a push a GossipPush
//                                with what it lacks filled in)
//   POST /__mock/gossip/push     {env, remote, machine, ref, to, ...}: a card waits (the same as a request that asked a person), as a push with a preview; the id comes back
//   POST /__mock/gossip/scenario {fetch_error, push_error, ask_ms, docs}: a fetch is refused with this; a push fails with this after the approval;
//                                (ask_ms: how long a card waits); docs: the full state of the documentation's pictures
//   GET  /__mock/gossip/calls    what was asked of the routes that change something, in order (a credential's secret is not in it)
// The routes answer as the daemon does: validation with its pointers and codes, a credential that is never read back, a card that was answered
// is 409 `gossip_push_not_waiting`. A push goes `running` and then `pushed` (or `failed` when the scenario says so) a moment after an approval.

const HOUR = 3600 * 1000;
const NAME = /^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$/;

export function createGossip(h) {
  let envs, cfg, calls, seq;
  const reset = () => {
    envs = new Map();
    cfg = { fetch_error: "", push_error: "", ask_ms: 24 * HOUR };
    calls = [];
    seq = 1;
  };
  reset();
  const now = () => new Date().toISOString();
  const rec = (env) => {
    let e = envs.get(env);
    if (!e) {
      e = {
        remotes: new Map(),
        proposals: [],
        pushes: [],
        machines: undefined,
        leaf: { state: "ok" },
        secrets: new Map(),
      };
      envs.set(env, e);
    }
    return e;
  };
  const changed = () => h.broadcast({ kind: "changes", latest: String(Date.now()) });
  const pushId = () => `p_${(seq++).toString(16).padStart(16, "0")}`;

  const invalid = (res, pointer, reason) =>
    h.apiError(res, 400, `invalid request: ${pointer}: ${reason}`, { fields: [{ pointer, reason }] });
  const coded = (res, status, message, code) => h.apiError(res, status, message, { code });

  const machinesOf = (env) =>
    (h.envByName(env)?.machines ?? []).filter((m) => m.state !== "not_created").map((m) => m.name);
  const refOf = (ref, subject, ago = 600, salt = "") => ({
    ref,
    commit: Array.from(ref + subject + salt)
      .reduce((a, c) => (a * 31 + c.charCodeAt(0)) >>> 0, 7)
      .toString(16)
      .padStart(8, "0")
      .repeat(5),
    author: "dev",
    time: new Date(Date.now() - ago * 1000).toISOString(),
    subject,
  });
  /** What the plugin says of a machine when a test said nothing: one branch each. */
  const defaultRefs = (name, i) => [
    refOf("refs/heads/main", `Start of ${name}`, 3600 * (i + 2), name),
    refOf("refs/heads/feature", "Add the feature", 600 * (i + 1), name),
  ];

  function status(env) {
    const e = rec(env);
    const machines = (
      e.machines ?? machinesOf(env).map((name, i) => ({ machine: name, refs: defaultRefs(name, i) }))
    ).map((m) => ({ ...m }));
    const name = `gossip.${env}.wei.internal`;
    const port = e.port ?? 8418;
    return {
      name,
      me_url: `https://${name}:${port}/me.git`,
      all_url: `https://${name}:${port}/all.git`,
      port,
      leaf: e.leaf,
      machines,
      refs: machines.reduce((n, m) => n + m.refs.length, 0),
      bytes: 48 * 1024,
    };
  }

  const remoteView = (r) => ({
    name: r.name,
    url: r.url,
    host: new URL(r.url).hostname,
    port: Number(new URL(r.url).port || 443),
    credential: r.credential ?? { kind: "none", set: false },
    fetch: r.fetch ?? { enabled: false },
    push: r.push ?? [],
    source: r.source ?? "person",
    created_at: r.created_at ?? now(),
    ...(r.last_fetch ? { last_fetch: r.last_fetch } : {}),
    ...(r.committer ? { committer: r.committer } : {}),
    namespace: `refs/gossip/upstream/refs/heads/${r.name}/`,
  });

  const commitsOf = (ref) => [
    { commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", author: "dev", subject: `Work on ${ref}`, hint: 1 },
    { commit: "0f1e2d3c4b5a69788796a5b4c3d2e1f001234567", author: "dev", subject: "Tidy the tests", hint: 2 },
  ];
  const previewOf = (b, ref) => {
    const list = b.list ?? commitsOf(ref).map(({ commit, author, subject }) => ({ commit, author, subject }));
    return {
      kind: b.kind ?? "commits",
      tip: list.at(-1)?.commit ?? "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
      base: b.base ?? "",
      fast_forward: b.fast_forward ?? true,
      commits: b.commits ?? list.length,
      files: b.files ?? 4,
      bytes: b.bytes ?? 6144,
      list,
      list_truncated: b.list_truncated ?? false,
      flags: b.flags ?? [],
      flags_truncated: b.flags_truncated ?? false,
    };
  };
  /** A push as the daemon keeps it, from what a test or a request gave. */
  const makePush = (b, over = {}) => {
    const t = Date.now();
    return {
      id: pushId(),
      remote: b.remote,
      machine: b.machine,
      ref: b.ref,
      to: b.to,
      ...(b.force ? { force: true } : {}),
      state: "waiting",
      decision: {
        action: "ask",
        rule: -1,
        override: !!b.override,
        reason: "No rule says this push may go without asking.",
        protected: !!b.protected,
      },
      rule: "",
      preview: previewOf(b.preview ?? b, b.ref),
      sign: b.sign ?? "resign",
      key: b.key ?? "SHA256:h8Qw1b5k3nV0yJ7x2eZc9TqLpR4uOaMdXfG6sYiNwBE",
      committer: b.committer ?? { name: "Wei Bot", email: "bot@example.org" },
      override: !!b.override,
      by: "person (web)",
      created_at: new Date(t).toISOString(),
      expires_at: new Date(t + cfg.ask_ms).toISOString(),
      ...over,
    };
  };

  /** The first rule of a remote's policy that matches the push (only `machine`, `to`, `action` are read here: the daemon's tests hold the rest). */
  const glob = (pat, s) =>
    !pat ||
    new RegExp(
      `^${pat
        .replace(/[.+^${}()|[\]\\]/g, "\\$&")
        .replace(/\*/g, ".*")
        .replace(/\?/g, "[^/]")}$`,
    ).test(s);
  const judge = (r, b0) => {
    // The rules' globs are over the branch names; a ref of the request (`refs/heads/x`) is cut to its branch.
    const short = (x) => String(x ?? "").replace(/^refs\/heads\//, "");
    const b = { ...b0, ref: short(b0.ref), to: short(b0.to) };
    const rules = r.push ?? [];
    for (let i = 0; i < rules.length; i++) {
      const x = rules[i];
      if (glob(x.machine, b.machine) && glob(x.to, b.to) && glob(x.from, `${b.machine}/${b.ref}`)) {
        const prot = /^(refs\/heads\/)?(main|master|release\/.*)$/.test(b.to) && x.protected !== "allow";
        const action = prot && x.action === "allow" ? "ask" : (x.action ?? "ask");
        return {
          action,
          rule: i,
          sign: x.sign,
          key: x.key,
          override: x.override === "allowed",
          protected: prot,
          reason: `Rule ${i + 1} ${action === "deny" ? "refuses it" : action === "allow" ? "lets it go" : "asks a person"}.`,
        };
      }
    }
    return {
      action: "ask",
      rule: -1,
      override: false,
      protected: false,
      reason: "No rule matches: a person is asked.",
    };
  };

  const settle = (p) => {
    // The push goes; a moment later it has arrived (or it has not).
    setTimeout(() => {
      p.state = cfg.push_error ? "failed" : "pushed";
      p.ended_at = now();
      if (cfg.push_error) p.error = cfg.push_error;
      else {
        p.pushed = p.preview.tip;
        p.signed = p.sign === "none" ? 0 : p.preview.commits;
      }
      changed();
    }, 400);
  };

  async function handle(req, res, path, method) {
    const m = path.match(/^\/environments\/([^/]+)\/gossip(\/.*)?$/);
    if (!m) return false;
    const env = decodeURIComponent(m[1]);
    const rest = m[2] ?? "";
    if (!h.envByName(env)) return (h.apiError(res, 404, `no such environment: ${env}`), true);
    if (!h.pluginOn(env, "gossip"))
      return (coded(res, 409, "Gossip is not turned on in this environment.", "plugin_off"), true);
    const e = rec(env);
    const body = method === "GET" || method === "DELETE" ? undefined : await h.readBody(req);

    if (rest === "/remotes" && method === "GET")
      return (
        h.sync(res, { remotes: [...e.remotes.values()].map(remoteView), proposals: e.proposals, egress: "ok" }), true
      );
    if (rest === "/remotes" && method === "POST") {
      calls.push({ method, path, body });
      if (!NAME.test(body?.name ?? ""))
        return (invalid(res, "/name", "letters, digits, dashes and underscores, up to 32"), true);
      const bad = urlProblem(body?.url);
      if (bad) return (invalid(res, "/url", bad), true);
      if (e.remotes.has(body.name))
        return (coded(res, 409, `a remote named ${body.name} exists`, "gossip_remote_exists"), true);
      const ruleBad = rulesProblem(body.push);
      if (ruleBad) return (invalid(res, ruleBad[0], ruleBad[1]), true);
      const r = { name: body.name, url: body.url, fetch: body.fetch, push: body.push, committer: body.committer };
      e.remotes.set(r.name, r);
      changed();
      return (h.sync(res, remoteView(r)), true);
    }
    let mm = rest.match(/^\/remotes\/proposals\/([^/]+)$/);
    if (mm) {
      const name = decodeURIComponent(mm[1]);
      const i = e.proposals.findIndex((x) => x.name === name);
      calls.push({ method, path, body });
      if (method === "DELETE") {
        if (i >= 0) e.proposals.splice(i, 1);
        changed();
        return (h.sync(res, {}), true);
      }
      if (method === "POST") {
        if (i < 0) return (h.apiError(res, 404, `no proposal named ${name}`), true);
        const p = e.proposals[i];
        if (body?.digest !== p.digest)
          return (
            coded(
              res,
              409,
              "The proposal is not the one you saw: the project's Vagrantfile changed it.",
              "gossip_proposal_changed",
            ),
            true
          );
        const r = { name, url: p.url, fetch: p.fetch, push: p.push, source: "vagrantfile" };
        e.remotes.set(name, r);
        e.proposals.splice(i, 1);
        changed();
        return (h.sync(res, remoteView(r)), true);
      }
    }
    mm = rest.match(/^\/remotes\/([^/]+)(\/credential|\/fetch|\/policy)?$/);
    if (mm) {
      const name = decodeURIComponent(mm[1]);
      const r = e.remotes.get(name);
      if (!r) return (h.apiError(res, 404, `no remote named ${name}`), true);
      if (!mm[2] && method === "GET") return (h.sync(res, remoteView(r)), true);
      if (!mm[2] && method === "PUT") {
        calls.push({ method, path, body });
        const bad = urlProblem(body?.url);
        if (bad) return (invalid(res, "/url", bad), true);
        const ruleBad = rulesProblem(body.push);
        if (ruleBad) return (invalid(res, ruleBad[0], ruleBad[1]), true);
        // A credential never follows a remote to another name.
        if (new URL(body.url).host !== new URL(r.url).host) r.credential = undefined;
        Object.assign(r, { url: body.url, fetch: body.fetch, push: body.push, committer: body.committer });
        changed();
        return (h.sync(res, remoteView(r)), true);
      }
      if (!mm[2] && method === "DELETE") {
        calls.push({ method, path });
        e.remotes.delete(name);
        changed();
        return (h.sync(res, {}), true);
      }
      if (mm[2] === "/credential" && method === "PUT") {
        // The secret is kept in e.secrets, for a test that must see that the page sent it; it is not in `calls` and no route reads it.
        calls.push({ method, path, body: { ...body, secret: body?.secret ? "(set)" : undefined } });
        if (!["basic", "bearer"].includes(body?.kind)) return (invalid(res, "/kind", "is basic or bearer"), true);
        if (!body.secret) return (invalid(res, "/secret", "needs the token or the password"), true);
        e.secrets.set(name, body.secret);
        r.credential = { kind: body.kind, set: true, ...(body.kind === "basic" ? { user: body.user ?? "git" } : {}) };
        return (h.sync(res, remoteView(r)), true);
      }
      if (mm[2] === "/credential" && method === "DELETE") {
        calls.push({ method, path });
        e.secrets.delete(name);
        r.credential = { kind: "none", set: false };
        return (h.sync(res, remoteView(r)), true);
      }
      if (mm[2] === "/fetch" && method === "POST") {
        calls.push({ method, path });
        const ok = !cfg.fetch_error;
        r.last_fetch = {
          at: now(),
          ok,
          refs: ok ? 4 : 0,
          by: "person (web)",
          ...(ok ? {} : { error: cfg.fetch_error }),
        };
        changed();
        return (
          h.sync(res, {
            remote: name,
            fetch: r.last_fetch,
            refs: ok
              ? ["main", "dev", "release/1", "v1"].map((b) => refOf(`refs/heads/${name}/${b}`, "Upstream head"))
              : [],
          }),
          true
        );
      }
      if (mm[2] === "/policy" && method === "POST") {
        const d = judge(r, body ?? {});
        return (h.sync(res, d), true);
      }
    }
    if (rest === "/pushes" && method === "GET")
      return (
        h.sync(res, { pushes: [...e.pushes].reverse(), waiting: e.pushes.filter((p) => p.state === "waiting").length }),
        true
      );
    if (rest === "/pushes" && method === "POST") {
      calls.push({ method, path, body });
      const r = e.remotes.get(body?.remote);
      if (!r) return (h.apiError(res, 404, `no remote named ${body?.remote}`), true);
      for (const f of ["machine", "ref", "to"]) if (!body?.[f]) return (invalid(res, `/${f}`, "is needed"), true);
      if (!machinesOf(env).includes(body.machine) && body.machine !== "wei")
        return (h.apiError(res, 404, `no machine named ${body.machine}`), true);
      if (!r.credential?.set)
        return (coded(res, 409, "The remote has no credential: set one to push.", "gossip_no_credential"), true);
      if (!r.committer)
        return (
          coded(res, 409, "The remote names no committer for the commits of a signed push.", "gossip_no_identity"), true
        );
      const d = judge(r, body);
      const p = makePush(body, {
        decision: d,
        rule: d.rule >= 0 ? `Rule ${d.rule + 1}` : "",
        override: d.override,
        sign: d.sign ?? "resign",
      });
      if (d.action === "deny") Object.assign(p, { state: "denied", error: d.reason, ended_at: now() });
      else if (d.action === "allow") {
        p.state = "running";
        settle(p);
      }
      e.pushes.push(p);
      changed();
      return (h.sync(res, p), true);
    }
    mm = rest.match(/^\/pushes\/([^/]+)(\/decision)?$/);
    if (mm) {
      const p = e.pushes.find((x) => x.id === mm[1]);
      if (!p) return (h.apiError(res, 404, `no push ${mm[1]}`), true);
      if (!mm[2] && method === "GET") return (h.sync(res, p), true);
      if (mm[2] && method === "POST") {
        calls.push({ method, path, body });
        if (!["approve", "decline"].includes(body?.decision))
          return (invalid(res, "/decision", "is approve or decline"), true);
        if (body.sign && !p.override)
          return (invalid(res, "/sign", "this rule does not let a person choose another way to sign"), true);
        if (p.state !== "waiting")
          return (coded(res, 409, "The push is not waiting for an answer.", "gossip_push_not_waiting"), true);
        p.decided_at = now();
        p.decided_by = "person (web)";
        if (body.decision === "decline") Object.assign(p, { state: "declined", ended_at: now() });
        else {
          if (body.sign) p.sign = body.sign;
          p.state = "running";
          settle(p);
        }
        changed();
        return (h.sync(res, p), true);
      }
    }
    return false;
  }

  function urlProblem(u) {
    if (typeof u !== "string" || !u) return "needs an address";
    let x;
    try {
      x = new URL(u);
    } catch {
      return "is not an address";
    }
    if (x.protocol !== "https:") return "is not https: only https://name/path is supported";
    if (x.username || x.password) return "has a user name or a password in it: set a credential apart";
    if (x.search) return "has a query";
    if (/^[0-9.]+$/.test(x.hostname) || x.hostname === "localhost" || x.hostname.endsWith(".local"))
      return "is an address or a name of this computer or a private network";
    return "";
  }
  function rulesProblem(rules) {
    for (const [i, x] of (rules ?? []).entries()) {
      if (x.action === "allow" && !x.sign)
        return [`/push/${i}/sign`, "a rule that lets a push go says how it is signed"];
      if (x.where?.commits !== undefined && !(x.where.commits >= 1))
        return [`/push/${i}/where/commits`, "is 1 or more"];
    }
    return undefined;
  }

  /** The plugin's own endpoints, reached with the plugin call route: {method, path} -> {status, headers, body}. */
  function pluginCall(env, req) {
    const u = new URL(req.path, "http://plugin");
    const ok = (v) => ({ status: 200, headers: { "Content-Type": "application/json" }, body: JSON.stringify(v) });
    const err = (status, message) => ({
      status,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ error: message }),
    });
    if (u.pathname === "/v1/status") return ok(status(env));
    const machine = u.searchParams.get("machine") ?? "";
    const ref = u.searchParams.get("ref") ?? "";
    const known = status(env)
      .machines.find((x) => x.machine === machine)
      ?.refs.find((x) => x.ref === ref || x.ref === `refs/heads/${ref}`);
    if (u.pathname === "/v1/log") {
      if (!known) return err(404, `${machine} has no ref ${ref}`);
      return ok({
        machine,
        ref: known.ref,
        commits: commitsOf(known.ref).map(({ commit, author, subject }, i) => ({
          commit,
          author,
          subject,
          time: new Date(Date.now() - 600_000 * (i + 1)).toISOString(),
        })),
      });
    }
    if (u.pathname === "/v1/diff") {
      if (!known) return err(404, `${machine} has no ref ${ref}`);
      return ok({
        machine,
        ref: known.ref,
        commit: known.commit,
        diff: "diff --git a/src/main.go b/src/main.go\n--- a/src/main.go\n+++ b/src/main.go\n@@ -1,3 +1,4 @@\n package main\n+// a line a machine added\n func main() {}\n",
      });
    }
    return err(404, "no such endpoint");
  }

  async function control(req, res, url, body) {
    const p = url.pathname.replace("/__mock/gossip", "");
    if (p === "/calls") return h.json(res, 200, { calls });
    if (p === "/seed") {
      const e = rec(body.env);
      for (const r of body.remotes ?? []) e.remotes.set(r.name, { ...r, source: r.source });
      if (body.proposals) e.proposals = body.proposals;
      for (const x of body.pushes ?? []) e.pushes.push(makePush(x, x.state ? { state: x.state, ...x.over } : {}));
      if (body.machines) e.machines = body.machines;
      if (body.leaf) e.leaf = body.leaf;
      if (body.port) e.port = body.port;
      changed();
      return h.json(res, 200, { ok: true });
    }
    if (p === "/push") {
      const e = rec(body.env);
      const x = makePush(body, body.state ? { state: body.state } : {});
      e.pushes.push(x);
      changed();
      return h.json(res, 200, { id: x.id });
    }
    if (p === "/scenario") {
      Object.assign(cfg, Object.fromEntries(Object.entries(body ?? {}).filter(([k]) => k in cfg)));
      return h.json(res, 200, { ok: true });
    }
    return h.json(res, 404, { error: "no such control" });
  }

  return { handle, control, reset, pluginCall };
}
