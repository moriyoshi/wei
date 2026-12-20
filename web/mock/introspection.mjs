// What the daemon's introspection API is to the web UI (api/openapi.yaml, tag `introspection`), made up so that a test knows every state.
//
// Nothing is on, granted or asked for to begin with, so that no other test sees a card or a count; a test makes what it needs:
//   POST /__mock/introspection/propose   {env, machine, requests: [{tool, scope, machines}], endpoint}: the machine's Vagrantfile asks for tools (a spec is
//                                        stored, as when the CLI sends one); the event goes out
//   POST /__mock/introspection/grant     {env, machine, grant, origin}: a grant made outside the page (the CLI, another window)
//   POST /__mock/introspection/endpoint  {env, machine, on, state, reason}: another window turns it on or off, or the machine's agent says another state
//   POST /__mock/introspection/scenario  {enabled, spec_policy, allow_tools, max_scope, insecure}: what the daemon says about itself
//   POST /__mock/introspection/call      {env, machine, tool, method, scope, result, detail, ms}: a call of the machine's AI agent (the log, the counters)
//   GET  /__mock/introspection/calls     what was asked of the routes that change something, in order
// The overview that the `introspection` event carries is sent when it differs from the one sent last, as the daemon does (withOverviewEvents).
// What can be granted is the table of internal/introspect/catalog, copied: the groups, their tools, and the names that can never be.
const GROUPS = [
  {
    name: "observe",
    description: "Read logs, traces, application metrics and usage figures, and list machines. Read only.",
    acting: false,
    max_scope: "environment",
    tools: [
      "machines_list",
      "observe_status",
      "logs_search",
      "traces_search",
      "trace_get",
      "metrics_list",
      "metrics_query",
      "usage_get",
    ],
  },
  {
    name: "screen-view",
    description:
      "Look at screens: open one, take screenshots, list windows and applications, listen to the machine's sound. Opening a screen can start the machine's desktop and takes it from a person who uses it only if that person is not there.",
    acting: false,
    max_scope: "environment",
    tools: [
      "screen_open",
      "screen_list",
      "screen_close",
      "screen_windows",
      "screen_apps",
      "screen_screenshot",
      "screen_scrollbars",
      "screen_audio_capture",
    ],
  },
  {
    name: "terminal",
    description: "Open terminals in the machine itself, type into them, read them and run scripts against them.",
    acting: true,
    max_scope: "self",
    tools: ["terminal_open", "terminal_list", "terminal_close", "terminal_send", "terminal_read", "terminal_script"],
  },
  {
    name: "screen-control",
    description:
      "Use the machine's own desktop: click and type, launch and switch applications, arrange windows, use the clipboard, run screen scripts.",
    acting: true,
    max_scope: "self",
    tools: [
      "screen_input",
      "screen_window_arrange",
      "screen_app_launch",
      "screen_window_switch",
      "screen_clipboard",
      "screen_script",
    ],
  },
  {
    name: "gossip",
    description:
      "Read the environment's Gossip repository: which machines have which branches, a branch's commits and its change. Read only; what comes back is what other machines wrote.",
    acting: false,
    max_scope: "environment",
    tools: ["gossip_status", "gossip_branches", "gossip_log", "gossip_diff"],
  },
  {
    name: "gossip-sync",
    description:
      "Ask Gossip to compose the shared notes now from what the machines have gathered. It pushes nothing outside the environment.",
    acting: true,
    max_scope: "self",
    tools: ["gossip_sync"],
  },
  {
    name: "certs",
    description:
      "Read the environment's certificate manager: its root and issuers (fingerprints and dates), the names a machine may hold certificates for, and the machines' own certificates (serial numbers, names, dates, whether live or revoked). Never a key or a certificate, never what HTTPS inspection issued, never what a person trusts. Read only; granting, issuing and revoking are a person's.",
    acting: false,
    max_scope: "environment",
    tools: ["certs_status", "certs_list"],
  },
  {
    name: "certs-coverage",
    description:
      "Read which programs in the machine trust the environment's root, as the machine's own agent reported it. Read only. For the machine itself only: the report is that machine's own words about itself, and another machine's would be a stranger's text in this one's context.",
    acting: false,
    max_scope: "self",
    tools: ["certs_trust_coverage"],
  },
  {
    name: "jobs",
    description:
      "Ask the environment's job queue for a slot for the machine itself to run heavy work in, and give it back. It runs nothing and caps nothing: the lease is cooperative.",
    acting: true,
    max_scope: "self",
    tools: ["job_acquire", "job_release"],
  },
  {
    name: "jobs-view",
    description:
      "Read the environment's job queue: the slots, the memory budget, and who runs and waits. Read only. For the machine itself only: what it shows of other machines' jobs (their names) is what those machines wrote.",
    acting: false,
    max_scope: "self",
    tools: ["job_status"],
  },
];
const NEVER = [
  ["token", true, "it manages MCP tokens"],
  ["mcp_token", true, "it manages MCP tokens"],
  ["egress", true, "it decides what a machine may reach on the network; only a person decides that"],
  ["ssh_agent", true, "it decides what a machine may sign with a person's key; only a person decides that"],
  ["sshagent", true, "it decides what a machine may sign with a person's key; only a person decides that"],
  ["introspect", true, "it changes what machines may do through this endpoint; only a person does that"],
  ["policy", true, "it changes a policy"],
  ["settings", true, "it changes settings"],
  ["config", true, "it changes settings"],
  ["daemon", true, "it reaches the daemon itself"],
  [
    "machine_",
    true,
    "it creates, changes or destroys machines (the only machine tool that can be granted is machines_list)",
  ],
  ["environment", true, "it creates, changes or destroys environments"],
  ["snapshot", true, "it takes, restores or deletes snapshots"],
  ["box", true, "it manages boxes"],
  ["destroy", true, "it destroys machines"],
  ["delete", true, "it deletes things"],
  ["host_", true, "it reaches the host"],
  ["exec", true, "it runs commands outside the machine"],
  ["file_", true, "it reaches files on the host"],
  ["upload", true, "it reaches files on the host"],
  ["plugin_", true, "it manages plugins"],
  ["gossip_push", true, "it pushes outside the host; only a person does that"],
  ["gossip_upstream", true, "it chooses where changes are pushed; only a person does that"],
  ["gossip_remote", true, "it chooses where Gossip fetches from and pushes to; only a person does that"],
  ["gossip_fetch", true, "it reaches the network through a remote; only a person starts that"],
  ["gossip_credential", true, "it handles a remote's credential; only a person does that"],
  ["gossip_approve", true, "it answers a card that asks a person whether a push may go; only a person answers"],
  ["gossip_decline", true, "it answers a card that asks a person whether a push may go; only a person answers"],
  ["gossip_decide", true, "it answers a card that asks a person whether a push may go; only a person answers"],
  ["gossip_sign", true, "it signs with a person's key; only a person's own agent does that"],
  [
    "certs_issue",
    true,
    "it makes a certificate for a machine; only a person does that (a machine asks for its own with wei-agent cert get)",
  ],
  ["certs_import", true, "it handles a client certificate and its private key; only a person does that"],
  ["certs_client", true, "it handles a client certificate and its private key; only a person does that"],
  ["certs_key", true, "it handles a private key; no AI agent does that"],
  ["certs_revoke", true, "it revokes a certificate; only a person does that"],
  ["certs_grant", true, "it decides which names a machine may hold certificates for; only a person does that"],
  ["certs_adopt", true, "it answers a Vagrantfile's request for names; only a person answers"],
  ["certs_decline", true, "it answers a Vagrantfile's request for names; only a person answers"],
  ["certs_decide", true, "it answers a question that asks a person; only a person answers"],
  ["certs_policy", true, "it changes how long certificates last; only a person does that"],
  ["certs_rotate", true, "it replaces the environment's root; only a person does that"],
  [
    "certs_outage",
    true,
    "it decides what inspected connections do while the certificate manager is down; only a person does that",
  ],
  ["certs_trust_add", true, "it widens what HTTPS inspection accepts from servers; only a person does that"],
  ["certs_trust_rm", true, "it narrows or widens what HTTPS inspection accepts from servers; only a person does that"],
  [
    "certs_trust_remove",
    true,
    "it narrows or widens what HTTPS inspection accepts from servers; only a person does that",
  ],
  ["certs_trust_pin", true, "it widens what HTTPS inspection accepts from servers; only a person does that"],
  ["certs_trust_anchor", true, "it widens what HTTPS inspection accepts from servers; only a person does that"],
  [
    "certs_trust_decide",
    true,
    "it answers a question that asks a person whether to trust a server's authority; only a person answers",
  ],
  ["certs_sign", true, "it signs with an authority's key; no AI agent does that"],
].map(([match, prefix, reason]) => ({ match, prefix, reason }));
const RANK = { self: 0, machines: 1, environment: 2 };
const toolsOf = (name) =>
  GROUPS.find((g) => g.name === name)?.tools ?? (GROUPS.some((g) => g.tools.includes(name)) ? [name] : []);
const maxScopeOf = (name) =>
  (GROUPS.find((g) => g.name === name) ?? GROUPS.find((g) => g.tools.includes(name)))?.max_scope;

export function createIntrospection(h) {
  let cfg, recs, log, calls, counters, lastSent;
  const reset = () => {
    cfg = { enabled: true, spec_policy: "propose", allow_tools: [], max_scope: "environment", insecure: false };
    recs = new Map();
    log = [];
    calls = [];
    counters = new Map();
    lastSent = undefined;
  };
  const now = () => new Date().toISOString();
  const k = (env, machine) => `${env}/${machine}`;
  const rec = (env, machine) => {
    if (!recs.has(k(env, machine)))
      recs.set(k(env, machine), {
        grants: [],
        declined: [],
        denied: [],
        endpoint: undefined,
        spec: undefined,
        state: undefined,
        reason: undefined,
      });
    return recs.get(k(env, machine));
  };

  // ---- the table, the caps, the validation ----------------------------------------------------------------------------------------

  /** The daemon's catalog.CheckGrant: the complaint with its pointer and whether the name can never be granted. */
  function check(g, env) {
    if (typeof g?.tool !== "string" || !g.tool) return { pointer: "/tool", reason: "a tool or a group name is needed" };
    const known = GROUPS.some((x) => x.name === g.tool || x.tools.includes(g.tool));
    if (!known) {
      const n = g.tool.toLowerCase();
      const never = NEVER.find((r) => (r.prefix ? n.startsWith(r.match) : n === r.match));
      if (never)
        return {
          pointer: "/tool",
          reason: `${JSON.stringify(g.tool)} can never be granted: ${never.reason}`,
          code: "introspection_never",
        };
      return {
        pointer: "/tool",
        reason: `${JSON.stringify(g.tool)} is not a tool or a group that can be granted (groups: ${GROUPS.map((x) => x.name).join(", ")})`,
      };
    }
    if (!["self", "environment", "machines"].includes(g.scope))
      return {
        pointer: "/scope",
        reason: `scope ${JSON.stringify(g.scope)} is not one of self, environment, machines`,
      };
    const max = maxScopeOf(g.tool);
    if (RANK[g.scope] > RANK[max])
      return {
        pointer: "/scope",
        reason:
          max === "self"
            ? `${JSON.stringify(g.tool)} acts in a machine, so it can be granted for the machine itself only (scope self): it can't be pointed at another machine`
            : `${JSON.stringify(g.tool)} can be granted at scope ${max} at most`,
      };
    if (g.scope === "machines" && !(g.machines ?? []).length)
      return { pointer: "/machines", reason: "scope machines needs the names of the machines" };
    if (g.scope !== "machines" && (g.machines ?? []).length)
      return { pointer: "/machines", reason: `scope ${g.scope} names no machines (only scope machines does)` };
    const e = h.envByName(env);
    for (const [i, n] of (g.machines ?? []).entries())
      if (!e?.machines.some((m) => m.name === n))
        return { pointer: `/machines/${i}`, reason: `${JSON.stringify(n)} is not a machine of this environment` };
    return undefined;
  }
  /** The daemon's caps: why a grant gives nothing here, or "". */
  function capWhy(g) {
    const group = GROUPS.find((x) => x.name === g.tool || x.tools.includes(g.tool))?.name;
    if (cfg.allow_tools.length && !cfg.allow_tools.includes(g.tool) && !cfg.allow_tools.includes(group))
      return `${g.tool} is not in the daemon's introspection.allow_tools`;
    if (RANK[g.scope] > RANK[cfg.max_scope]) return `the daemon's introspection.max_scope is ${cfg.max_scope}`;
    return "";
  }
  const gkey = (g) =>
    `${g.tool}@${g.scope}${g.scope === "machines" ? `:${[...(g.machines ?? [])].sort().join(",")}` : ""}`;
  const pid = (g) =>
    `ip_${[...gkey(g)]
      .reduce((a, c) => (a * 31 + c.charCodeAt(0)) >>> 0, 7)
      .toString(16)
      .padStart(8, "0")}${"0".repeat(4)}`;

  // ---- what a machine looks like -----------------------------------------------------------------------------------------------------

  function endpointOf(env, machine) {
    const r = rec(env, machine);
    const m = h.envByName(env)?.machines.find((x) => x.name === machine);
    let on = false;
    let origin = "none";
    if (r.endpoint !== undefined) {
      on = r.endpoint;
      origin = "person";
    } else if (r.spec?.endpoint !== undefined) {
      on = r.spec.endpoint;
      origin = "vagrantfile";
    }
    const ep = { on, origin, state: "off" };
    if (!cfg.enabled) {
      ep.state = "disabled";
      if (on) ep.reason = "introspection is turned off in the daemon's configuration (introspection.enabled)";
    } else if (on) {
      ep.state = r.state ?? (m?.state === "running" ? "connected" : "waiting");
      if (r.reason) ep.reason = r.reason;
      else if (ep.state === "waiting") ep.reason = "the machine is not running";
      if (ep.state === "connected") ep.socket = "/run/wei-agent-mcp/mcp.sock";
    }
    return ep;
  }

  function view(env, machine) {
    const r = rec(env, machine);
    const grants = r.grants.map((g) => ({
      tool: g.tool,
      scope: g.scope,
      ...(g.machines?.length ? { machines: g.machines } : {}),
      origin: "person",
      by: g.by,
      at: g.at,
      tools: toolsOf(g.tool),
      ...(capWhy(g) ? { capped: capWhy(g) } : {}),
    }));
    const have = new Set(r.grants.map(gkey));
    const proposals = [];
    for (const g of r.spec?.requests ?? []) {
      const p = {
        id: pid(g),
        tool: g.tool,
        scope: g.scope,
        ...(g.machines?.length ? { machines: g.machines } : {}),
        state: "pending",
      };
      const bad = check(g, env);
      if (cfg.spec_policy === "ignore") {
        p.state = "ignored";
        p.problem = "the daemon ignores the requests of Vagrantfiles (introspection.spec: ignore)";
      } else if (bad) {
        p.state = "invalid";
        p.problem = bad.reason;
      } else if (capWhy(g)) {
        p.state = "capped";
        p.problem = capWhy(g);
      } else if (have.has(gkey(g))) p.state = "adopted";
      else if (cfg.spec_policy === "honor") {
        p.state = "adopted";
        p.problem = "honored: the daemon takes the Vagrantfile's requests as grants (introspection.spec: honor)";
        if (!r.denied.includes(gkey(g)))
          grants.push({
            tool: g.tool,
            scope: g.scope,
            ...(g.machines?.length ? { machines: g.machines } : {}),
            origin: "vagrantfile",
            tools: toolsOf(g.tool),
          });
        else {
          p.state = "declined";
          p.problem = "revoked by a person";
        }
      } else if (r.declined.includes(p.id)) p.state = "declined";
      proposals.push(p);
    }
    return {
      environment: env,
      machine,
      endpoint: endpointOf(env, machine),
      grants,
      proposals,
      counters: counters.get(k(env, machine)) ?? { calls: 0, refused: 0, errors: 0 },
    };
  }

  const overview = () => {
    const machines = [];
    for (const [key] of [...recs.entries()].sort((a, b) => a[0].localeCompare(b[0]))) {
      const [env, machine] = key.split("/");
      if (!h.envByName(env)?.machines.some((m) => m.name === machine)) continue;
      const v = view(env, machine);
      const pending = v.proposals.filter((p) => p.state === "pending").length;
      if (v.endpoint.on || v.grants.length || v.proposals.length)
        machines.push({ environment: env, machine, endpoint: v.endpoint, grants: v.grants.length, proposals: pending });
    }
    return {
      enabled: cfg.enabled,
      spec_policy: cfg.spec_policy,
      ...(cfg.allow_tools.length ? { allow_tools: cfg.allow_tools } : {}),
      max_scope: cfg.max_scope,
      groups: GROUPS,
      never_grantable: NEVER,
      machines,
    };
  };
  const push = (force = false) => {
    const ov = overview();
    const text = JSON.stringify(ov);
    if (text === lastSent && !force) return;
    lastSent = text;
    h.broadcast({ kind: "introspection", introspection: ov });
  };
  const first = () => {
    lastSent = JSON.stringify(overview());
    return { kind: "introspection", introspection: overview() };
  };

  // ---- the routes -----------------------------------------------------------------------------------------------------------------------

  const invalid = (res, f) =>
    h.apiError(res, 400, `invalid request: ${f.pointer}: ${f.reason}`, {
      fields: [{ pointer: f.pointer, reason: f.reason, ...(f.code ? { code: f.code } : {}) }],
    });
  const off = (res) => (
    h.apiError(res, 409, "introspection is turned off in the daemon's configuration", { code: "introspection_off" }),
    true
  );
  const insecure = (res) =>
    cfg.insecure
      ? (
          h.apiError(
            res,
            403,
            "what machines' AI agents may use is not decided over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket",
            { code: "insecure_origin" },
          ),
          true
        )
      : false;

  async function handle(req, res, path, method, url) {
    const seg = path.split("/").filter(Boolean).map(decodeURIComponent);
    if (path === "/introspection" && method === "GET") return (h.sync(res, overview()), true);
    if (path === "/introspection/log" && method === "GET") {
      const env = url?.searchParams.get("environment") ?? "";
      const machine = url?.searchParams.get("machine") ?? "";
      if (machine && !env) return (invalid(res, { pointer: "/machine", reason: "needs environment" }), true);
      const limit = Number(url?.searchParams.get("limit") ?? 0) || 2000;
      return (
        h.sync(res, {
          entries: log
            .filter((e) => (!env || e.environment === env) && (!machine || e.machine === machine))
            .slice(-limit),
        }),
        true
      );
    }
    if (seg[0] !== "environments" || seg[2] !== "machines" || seg[4] !== "introspection") return false;
    const [, env, , machine, , sub] = seg;
    const m = h.envByName(env)?.machines.find((x) => x.name === machine);
    if (!m) return (h.apiError(res, 404, `no machine "${machine}"`), true);
    if (!sub && method === "GET") return (h.sync(res, view(env, machine)), true);
    const r = rec(env, machine);
    if (!sub && method === "PUT") {
      const b = await h.readBody(req);
      calls.push({ method, path, body: b });
      if (!cfg.enabled) return off(res);
      if (insecure(res)) return true;
      if (!b || typeof b !== "object" || !("enabled" in b) || (b.enabled !== null && typeof b.enabled !== "boolean"))
        return (invalid(res, { pointer: "/enabled", reason: "must be true, false or null" }), true);
      r.endpoint = b.enabled === null ? undefined : b.enabled;
      push();
      return (h.sync(res, view(env, machine)), true);
    }
    if (sub === "grants" && method === "POST") {
      const b = await h.readBody(req);
      calls.push({ method, path, body: b });
      if (!cfg.enabled) return off(res);
      if (insecure(res)) return true;
      const bad = check(b, env);
      if (bad) return (invalid(res, bad), true);
      if (capWhy(b)) return (h.apiError(res, 409, capWhy(b), { code: "introspection_cap" }), true);
      if (!r.grants.some((g) => gkey(g) === gkey(b))) {
        r.grants.push({
          tool: b.tool,
          scope: b.scope,
          ...(b.machines?.length ? { machines: [...new Set(b.machines)].sort() } : {}),
          by: "web",
          at: now(),
        });
        push();
      }
      return (h.sync(res, view(env, machine)), true);
    }
    if (sub === "grants" && method === "DELETE") {
      calls.push({ method, path: `${path}${url?.search ?? ""}` });
      if (!cfg.enabled) return off(res);
      if (insecure(res)) return true;
      const tool = url?.searchParams.get("tool") ?? "";
      const scope = url?.searchParams.get("scope") ?? "";
      if (!tool || tool.length > 64)
        return (invalid(res, { pointer: "/tool", reason: "a tool or a group name is needed" }), true);
      if (scope && !["self", "environment", "machines"].includes(scope))
        return (invalid(res, { pointer: "/scope", reason: "not one of self, environment, machines" }), true);
      r.grants = r.grants.filter((g) => !(g.tool === tool && (!scope || g.scope === scope)));
      for (const g of r.spec?.requests ?? [])
        if (g.tool === tool && (!scope || g.scope === scope) && !r.denied.includes(gkey(g))) r.denied.push(gkey(g));
      push();
      return (h.sync(res, view(env, machine)), true);
    }
    if (sub === "proposals" && method === "POST") {
      const b = await h.readBody(req);
      calls.push({ method, path, body: b });
      if (!cfg.enabled) return off(res);
      if (insecure(res)) return true;
      if (!b || !["adopt", "decline"].includes(b.decision))
        return (invalid(res, { pointer: "/decision", reason: "not one of adopt, decline" }), true);
      const v = view(env, machine);
      const pick = v.proposals.filter((p) => (b.id ? p.id === b.id : p.state === "pending"));
      if (b.id && !pick.length) return (h.apiError(res, 404, `no such proposal: ${b.id}`), true);
      for (const p of pick) {
        const g = { tool: p.tool, scope: p.scope, ...(p.machines?.length ? { machines: p.machines } : {}) };
        if (b.decision === "adopt") {
          if (["invalid", "capped", "ignored"].includes(p.state))
            return (
              h.apiError(res, 409, `${p.id} can't be adopted: ${p.problem}`, { code: "introspection_cap" }), true
            );
          if (p.state !== "adopted" && !r.grants.some((x) => gkey(x) === gkey(g)))
            r.grants.push({ ...g, by: "web", at: now() });
          r.declined = r.declined.filter((x) => x !== p.id);
        } else if (!r.declined.includes(p.id)) r.declined.push(p.id);
      }
      push();
      return (h.sync(res, view(env, machine)), true);
    }
    return false;
  }

  async function control(req, res, url, body) {
    const p = url.pathname.replace("/__mock/introspection", "");
    if (p === "/propose") {
      const r = rec(body.env, body.machine);
      r.spec = { endpoint: body.endpoint ?? true, requests: body.requests ?? [] };
      push();
      return h.json(res, 200, { ok: true });
    }
    if (p === "/grant") {
      const r = rec(body.env, body.machine);
      r.grants.push({ ...body.grant, by: "socket", at: now() });
      push();
      return h.json(res, 200, { ok: true });
    }
    if (p === "/endpoint") {
      const r = rec(body.env, body.machine);
      if (body.on !== undefined) r.endpoint = body.on;
      if ("state" in body) r.state = body.state || undefined;
      if ("reason" in body) r.reason = body.reason || undefined;
      push();
      return h.json(res, 200, { ok: true });
    }
    if (p === "/scenario") {
      Object.assign(cfg, body ?? {});
      push(true);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/call") {
      const key = k(body.env, body.machine);
      const c = counters.get(key) ?? { calls: 0, refused: 0, errors: 0 };
      const result = body.result ?? "ok";
      counters.set(key, {
        calls: c.calls + 1,
        refused: c.refused + (result === "refused" ? 1 : 0),
        errors: c.errors + (["error", "timeout"].includes(result) ? 1 : 0),
        last_at: now(),
      });
      log.push({
        time: now(),
        environment: body.env,
        machine: body.machine,
        method: body.method ?? "tools/call",
        ...(body.tool ? { tool: body.tool } : {}),
        ...(body.scope ? { scope: body.scope } : {}),
        result,
        ...(body.detail ? { detail: body.detail } : {}),
        ms: body.ms ?? 12,
      });
      return h.json(res, 200, { ok: true });
    }
    if (p === "/calls") return h.json(res, 200, { calls });
    return h.json(res, 404, { error: "no such control" });
  }

  reset();
  return { handle, control, reset, first, enabled: () => cfg.enabled };
}
