// What the daemon's egress API is to the web UI (api/openapi.yaml, tag `egress`), made up so that a test knows every state.
//
// Which machines are isolated: shop/web and shop/db are `peers` (via transparent, the default), shop/worker is `alone` (via proxy,
// its agent too old: state `down`); every other machine is not isolated. A machine launched with `egress` in its body is too.
//
// Controls (not part of the contract):
//   POST /__mock/egress/raise     {env, machines, destination, port, proto, via, kind, program, address, names, claimed_name, unicode, attempts, expires_in}
//                                 a question waits for a person; answers {id}
//   POST /__mock/egress/decide    {id, decision, scope}: another window decides (the event goes out, the question is decided)
//   POST /__mock/egress/expire    {id}: the question gave up
//   POST /__mock/egress/forget    {id}: the question is gone with no event (a restart)
//   POST /__mock/egress/mute      {env, machine}
//   POST /__mock/egress/rule      {env, rule, source, extra}
//   POST /__mock/egress/remove-rule {env, id | host}: a rule goes without a request of the page (the CLI, another window)
//   POST /__mock/egress/scenario  {enabled, helper, settings, down: [env/machine], isolated: [env/machine], peer_network: {"env/machine": "open"}, rules_error}: what the daemon says about itself
//   POST /__mock/egress/plugins   {env, plugins: [{plugin, kind, declared, daemon_rules, state, reason}]}: the plugins of the environment that have a way out
//                                 (none to begin with, so that the machines' specs see no plugin). A question of a plugin is `raise` with {plugins: ["gossip"]} (no machines);
//                                 a rule of the daemon is `rule` with {source: "daemon", rule: {plugin: "gossip", host}, extra: {created_by: "gossip remote origin"}}.
//   POST /__mock/egress/env-trust  {key, state, reason?, coverage?} what the agent says of the environment CA (no state: the default)
//   GET  /__mock/egress/calls     what was asked of the routes that change something, in order (the values of headers are not in it)
//   GET  /__mock/egress/secrets   what the "daemon" holds: {ruleId: {header: value}}. Only a test reads it; no route of the API does.
//   POST /__mock/egress/inspection {key: "env/machine", state, reason, coverage}: what the machine's agent says of the environment's CA
//   POST /__mock/egress/log       {env, entries}: adds lines to an environment's log
// A decision is also recorded as `decide` in the log and (when it is a rule) made as a rule, as the daemon does.
const MACHINES = {
  "shop/web": { isolation: "peers", address: "10.99.4.2" },
  "shop/db": { isolation: "peers", address: "10.99.4.3" },
  "shop/worker": { isolation: "alone", via: "proxy", bytes_per_second: 524288 },
};

export function createEgress(h) {
  let cfg,
    pending,
    rules,
    logs,
    calls,
    isolated,
    muted,
    serial,
    ruleSerial,
    down,
    secrets,
    cas,
    plugins,
    caSerial,
    inspections,
    envTrusts,
    coverages,
    strict;
  // As the daemon: the overview holds no rules, so `rules_revision` is what changes when one does, and the stream sends the overview
  // only when it differs from the last one sent (internal/rest/provision withOverviewEvents). A mock that sent an event on every
  // change let the web rely on one that the daemon never sent.
  let rulesRev, lastSent;
  const reset = () => {
    cfg = {
      enabled: true,
      helper: { state: "ok" },
      settings: {
        force_isolation: "none",
        allow_open_peers: true,
        allow_via: ["proxy", "transparent"],
        ask: true,
        hold_seconds: 120,
        once_seconds: 300,
        inspect_wait_seconds: 30,
        spec_rules: "honor",
        cap_set: false,
        bytes_per_second: 0,
        dns_gate: "strict",
      },
      rules_error: "",
    };
    pending = new Map();
    rules = new Map();
    logs = new Map();
    calls = [];
    muted = new Set();
    down = new Set(["shop/worker"]);
    secrets = new Map();
    cas = new Map();
    plugins = new Map();
    caSerial = 0;
    inspections = new Map();
    envTrusts = new Map();
    coverages = new Map();
    strict = new Set();
    isolated = new Map(Object.entries(MACHINES).map(([k, v]) => [k, { ...v }]));
    serial = 0;
    ruleSerial = 0;
    rulesRev = 0;
    lastSent = undefined;
    // A rule of the Vagrantfile and one a person made, so that the table has both.
    addRule("shop", { host: "archive.ubuntu.com", ports: [80, 443] }, "spec", {
      hits: 12,
    });
    addRule("shop", { host: "*.npmjs.org", ports: [443] }, "person", {
      hits: 3,
      last_hit: ago(600),
    });
    addRule("shop", { host: "ads.example", ports: [], action: "deny" }, "person", { hits: 0 });
  };
  const ago = (s) => new Date(Date.now() - s * 1000).toISOString();
  const now = () => new Date().toISOString();

  function addRule(env, spec, source, extra = {}) {
    const r = {
      id: `r${++ruleSerial}`,
      environment: env,
      ...(spec.machine ? { machine: spec.machine } : {}),
      ...(spec.plugin ? { plugin: spec.plugin } : {}),
      action: spec.action ?? "allow",
      host: spec.host,
      proto: spec.proto ?? "tcp",
      ports: spec.ports ?? [],
      source,
      created_at: now(),
      created_by: source === "spec" ? "vagrantfile" : source === "daemon" ? "daemon" : "web",
      hits: 0,
      ...(spec.expires_in
        ? {
            expires_at: new Date(Date.now() + spec.expires_in * 1000).toISOString(),
          }
        : {}),
      ...(spec.until_stop ? { until_stop: true } : {}),
      ...(spec.once ? { once: true } : {}),
      ...(spec.protocol ? { protocol: spec.protocol } : {}),
      ...(spec.ech ? { ech: spec.ech } : {}),
      ...(spec.methods?.length ? { methods: spec.methods } : {}),
      ...(spec.path_prefixes?.length ? { path_prefixes: spec.path_prefixes } : {}),
      ...(spec.inspect ? { inspect: true } : {}),
      ...(spec.client_cert ? { client_cert: spec.client_cert } : {}),
      ...(spec.during ? { during: spec.during } : {}),
      ...extra,
    };
    if (!rules.has(env)) rules.set(env, []);
    rules.get(env).push(r);
    rulesRev++;
    return r;
  }
  const rulesOf = (env) => rules.get(env) ?? [];
  const inUse = (env) => rulesOf(env).some((r) => r.inspect && r.action === "allow");
  /** The certificate manager of an environment (the certs plugin): `{enabled, state, reason}`. Without a mock for it: running. */
  const managerOf = (env) => h.certs?.().plugin(env) ?? { enabled: true, state: "running" };
  const managerRuns = (env) => {
    const m = managerOf(env);
    return m.enabled && m.state === "running";
  };
  const WHY = {
    off: (env) =>
      `The certs plugin is off in ${env}: turn it on in the environment's Plugins, and inspected connections work again.`,
    starting: () => "The certs plugin is starting: inspected connections work again when it runs.",
    stopped: () => "The certs plugin runs while a machine of the environment runs: start one.",
    error: (env) => `The certs plugin failed in ${env}: look at it in Plugins.`,
  };
  /** The environments where a rule inspects HTTPS and the manager does not run (the daemon's `authorities`). */
  const authorities = () =>
    (h.envNames?.() ?? [])
      .filter((env) => inUse(env) && !managerRuns(env))
      .map((env) => {
        const m = managerOf(env);
        const state = m.enabled ? m.state : "off";
        return {
          environment: env,
          ready: false,
          state,
          reason: m.reason ?? (WHY[state] ?? WHY.error)(env),
          // The daemon serves what it holds only for a plugin that is turned on, and unless the environment opted out.
          ...(m.enabled && !strict.has(env) ? { serving_cached: true } : {}),
        };
      });
  /** The environment's CA (the certificate only): made when the first rule that inspects is saved, as the daemon does. */
  function caOf(env) {
    if (!cas.has(env) && inUse(env)) makeCA(env);
    const c = cas.get(env);
    return c ? { ...c, in_use: inUse(env) } : { present: false, in_use: false };
  }
  function makeCA(env) {
    const n = ++caSerial;
    const hex = (k) =>
      Array.from({ length: 32 }, (_, i) =>
        ((i * 37 + n * 101 + k * 13 + env.length) % 256).toString(16).padStart(2, "0"),
      ).join("");
    cas.set(env, {
      present: true,
      in_use: true,
      fingerprint: hex(n),
      subject: `wei egress CA ${hex(n + 1).slice(0, 8)}`,
      not_before: ago(3600),
      not_after: new Date(Date.now() + 365 * 86400_000).toISOString(),
      // A certificate, as a public file: the mock's is not a real one.
      certificate: "-----BEGIN CERTIFICATE-----\nTU9DSyBDQQ==\n-----END CERTIFICATE-----\n",
    });
  }
  const envEgress = (env) => {
    const ca = caOf(env);
    return {
      environment: env,
      rules: rulesOf(env).map(publicRule),
      pending: pendingOf(env),
      machines: machinesOf(env),
      plugins: pluginsOf(env),
      ...(ca.present ? { ca } : {}),
      ...(authorities().find((a) => a.environment === env)
        ? { authority: authorities().find((a) => a.environment === env) }
        : {}),
      inspection: { serve_cached_leaves: !strict.has(env) },
      upstream_requests: h.certs?.().requestsOf(env) ?? [],
    };
  };
  /** What a rule looks like to a page: the headers it adds, never their values. */
  const publicRule = (r) => {
    const held = secrets.get(r.id) ?? [];
    const base =
      r.client_cert && !h.certs?.().hasClientCert(r.environment, r.client_cert)
        ? { ...r, client_cert_missing: true }
        : r;
    return held.length
      ? {
          ...base,
          credentials: held.map((c) => ({ header: c.header, set: true })),
        }
      : base;
  };
  const log = (env, e) => {
    // What a person changes is the change log's (the daemon's internal/changelog); this log has the traffic.
    if (e.kind === "rule_add" || e.kind === "rule_delete") {
      const verb =
        e.kind === "rule_delete" ? (e.count ? "forget" : "delete") : e.detail === "changed" ? "change" : "add";
      h.changes?.add({
        environment: env,
        kind: "egress-rule",
        action: e.detail?.includes("authority") ? "rotate_ca" : verb,
        subject: e.destination ?? "",
        by: e.by ?? "web",
        detail: [e.detail, e.rule ? `[rule ${e.rule}]` : ""].filter(Boolean).join(" "),
      });
      return;
    }
    if (!logs.has(env)) logs.set(env, []);
    logs.get(env).push({ at: now(), ...e });
  };
  /** The plugins of an environment that have a way out, as the daemon lists them (without their rules and questions). */
  const pluginsOf = (env) =>
    (plugins.get(env) ?? []).map((x) => ({
      plugin: x.plugin,
      environment: env,
      kind: x.kind ?? "first_party",
      state: !cfg.enabled ? "unsupported" : (x.state ?? "ok"),
      ...(x.reason ? { reason: x.reason } : {}),
      port: 3129,
      declared: x.declared ?? [],
      daemon_rules: x.daemon_rules ?? false,
      connections: 1,
      muted: x.muted ?? false,
      counters: {
        allowed: 7,
        denied: 1,
        refused: 2,
        limited: 0,
        failed: 0,
        restricted: 0,
        bytes_in: 40960,
        bytes_out: 1024,
      },
    }));
  const pluginOf = (env, name) => pluginsOf(env).find((x) => x.plugin === name);
  /** A destination a plugin's manifest asks for: the host, and every port asked for among the declared ones (no port: any of the host's). */
  const declares = (env, name, host, ports) => {
    const d = (plugins.get(env) ?? []).find((x) => x.plugin === name)?.declared ?? [];
    const asked = d.map((e) => {
      const i = e.lastIndexOf(":");
      return { host: e.slice(0, i), port: Number(e.slice(i + 1)) };
    });
    const at = asked.filter((a) => a.host === host);
    return at.length > 0 && (ports ?? []).every((p) => at.some((a) => a.port === p));
  };
  const pendingOf = (env) => [...pending.values()].filter((p) => p.environment === env);

  /** What the agent says of the CA: it trusts it when a rule inspects, unless the scenario says otherwise (or the agent is too old). */
  function inspectionOf(env, m, key, agentDown) {
    const set = inspections.get(key);
    if (set) return set;
    if (!inUse(env)) return { state: "off" };
    // While the certificate manager is not running an inspected connection is refused, whatever the machine holds.
    if (!managerRuns(env)) {
      const a = authorities().find((x) => x.environment === env);
      return {
        state: "down",
        reason: a?.reason ?? "The certificate manager is not running.",
      };
    }
    if (m.state !== "running")
      return {
        state: "pending",
        reason: "The machine is not running: the certificate authority goes in when it starts.",
      };
    if (agentDown)
      return {
        state: "unsupported",
        reason:
          "The machine's agent is too old to install the certificate authority (it lacks egress-ca/1): update the agent.",
      };
    return {
      state: "ok",
      fingerprint: caOf(env).fingerprint,
      coverage: coverages.get(key) ?? [
        {
          target: "The system's trust store",
          state: "covered",
          detail: "update-ca-certificates",
        },
        {
          target: "Node.js",
          state: "not_covered",
          detail: "reads NODE_EXTRA_CA_CERTS, which is not set",
        },
        { target: "Python requests", state: "unknown" },
      ],
    };
  }

  /** What the agent says of the environment CA: it trusts it while the certs plugin is on (it is kept while the plugin is down), unless the scenario says otherwise. */
  function environmentTrustOf(env, m, key, agentDown) {
    const set = envTrusts.get(key);
    if (set) return set;
    if (!managerOf(env).enabled) return { state: "off" };
    if (m.state !== "running")
      return {
        state: "pending",
        reason: "The machine is not running: the environment CA goes in when it starts.",
      };
    if (agentDown)
      return {
        state: "unsupported",
        reason:
          "The machine's agent is too old to install the environment CA (it lacks egress-env-ca/1): update the agent.",
      };
    return {
      state: "ok",
      fingerprint: h.certs?.().envCAFingerprint(env) ?? "ab".repeat(32),
      coverage: coverages.get(key) ?? [
        { target: "The system's trust store", state: "covered", detail: "update-ca-certificates" },
        { target: "Node.js", state: "covered", detail: "NODE_EXTRA_CA_CERTS is set" },
        { target: "Python requests", state: "covered", detail: "REQUESTS_CA_BUNDLE is set" },
      ],
    };
  }

  function machinesOf(env) {
    const e = h.envByName(env);
    if (!e) return [];
    return e.machines
      .filter((m) => isolated.has(`${env}/${m.name}`))
      .map((m) => {
        const k = `${env}/${m.name}`;
        const iso = isolated.get(k);
        const via = iso.via ?? (iso.isolation === "peers" ? "transparent" : "proxy");
        const bad = down.has(k);
        return {
          environment: env,
          machine: m.name,
          isolation: iso.isolation,
          via,
          via_default: !iso.via_set,
          ...(iso.isolation === "peers" ? { peer_network: iso.peer_network ?? "filtered" } : {}),
          state: !cfg.enabled ? "off" : m.state !== "running" ? "stopped" : bad ? "down" : "ok",
          ...(bad && cfg.enabled && m.state === "running"
            ? {
                reason: "The machine's agent is too old for this way out: update the agent (wei agent update).",
              }
            : {}),
          ...(via === "proxy" ? { proxy_port: 3128 } : {}),
          ...(iso.address ? { address: iso.address } : {}),
          ...rateOf(iso),
          ...(iso.isolation === "peers" ? { gateway: "10.99.4.1" } : {}),
          connections: m.state === "running" && !bad ? 2 : 0,
          muted: muted.has(k),
          ...(muted.has(k) ? { muted_until: new Date(Date.now() + 120_000).toISOString() } : {}),
          counters: {
            allowed: 41,
            denied: 2,
            refused: 1,
            limited: 0,
            failed: 0,
            restricted: 0,
            bytes_in: 123456,
            bytes_out: 2345,
          },
          lookups: [],
          inspection: inspectionOf(env, m, k, bad),
          environment_trust: environmentTrustOf(env, m, k, bad),
          ...(m.name === "db"
            ? {
                warnings: ["The machine's resolver was changed by a program: the agent put it back."],
              }
            : {}),
        };
      });
  }

  /** The lower of the spec's byte rate and the daemon's, 0 being none. */
  function rateOf(iso) {
    const rates = [iso.bytes_per_second, cfg.settings.bytes_per_second].filter((n) => n > 0);
    return rates.length ? { bytes_per_second: Math.min(...rates) } : {};
  }

  const overview = () => ({
    enabled: cfg.enabled,
    helper: cfg.helper,
    settings: cfg.settings,
    pending: [...pending.values()].filter((p) => p.state === "waiting"),
    authorities: authorities(),
    upstream_requests: h.certs?.().allRequests() ?? [],
    rules_revision: rulesRev,
  });
  // `force`: a change of a machine (muted, what its agent says of the CA, down) that the daemon's overview does not show. The daemon
  // sends no event for it (a gap: the page learns of it at its next event); the tests that need the page to follow ask for one.
  const push = (force = false) => {
    const ov = overview();
    const text = JSON.stringify(ov);
    if (text === lastSent && !force) return;
    lastSent = text;
    h.broadcast({ kind: "egress", egress: ov });
  };
  // A stream that opens is sent the overview, whatever the last one was.
  const first = () => {
    lastSent = JSON.stringify(overview());
    return { kind: "egress", egress: overview() };
  };

  function suggestionsFor(p) {
    const dns = p.kind === "dns";
    const d = p.destination;
    const out = [
      {
        host: d,
        ports: dns ? [] : [p.port],
        label: dns ? `${d}` : `${d} port ${p.port}`,
      },
    ];
    if (!dns) out.push({ host: d, ports: [], label: `${d}, any port` });
    const parts = d.split(".");
    if (parts.length > 2 && !/^\d+(\.\d+){3}$/.test(d)) {
      out.push({
        host: `**.${parts.slice(1).join(".")}`,
        ports: [],
        label: `Any name under ${parts.slice(1).join(".")}`,
      });
    }
    return out;
  }

  function raise(b) {
    const env = b.env ?? "shop";
    const askers = b.plugins ?? [];
    const machines = askers.length ? [] : (b.machines ?? [b.machine ?? "web"]);
    const port = b.port ?? 443;
    const proto = b.proto ?? "tcp";
    const kind = b.kind ?? "connect";
    const destination = b.destination ?? "archive.ubuntu.com";
    const key = `${env}|${askers.join(",")}|${destination}|${proto}|${port}|${kind}`;
    // The same destination, protocol and port asked again is the same question.
    const old = [...pending.values()].find((p) => p.key === key && p.state === "waiting");
    if (old) {
      old.attempts += b.attempts ?? 1;
      old.last_at = now();
      for (const m of machines) if (!old.machines.includes(m)) old.machines.push(m);
      push();
      return old;
    }
    const id = `q${++serial}`;
    const via =
      b.via ??
      (askers.length || isolated.get(`${env}/${machines[0]}`)?.isolation === "alone" ? "proxy" : "transparent");
    const p = {
      key,
      id,
      environment: env,
      machines,
      ...(askers.length ? { plugins: askers } : {}),
      destination,
      ...(b.unicode ? { unicode: b.unicode } : {}),
      ...(b.address ? { address: b.address } : {}),
      ...(b.names ? { names: b.names } : {}),
      port: kind === "dns" ? 0 : port,
      proto,
      via,
      kind,
      state: "waiting",
      attempts: b.attempts ?? 1,
      first_at: ago(b.first_ago ?? 0),
      last_at: now(),
      expires_at: new Date(Date.now() + (b.expires_in ?? cfg.settings.hold_seconds) * 1000).toISOString(),
      ...(b.program ? { program: b.program } : {}),
      ...(b.claimed_name ? { claimed_name: b.claimed_name } : {}),
      suggestions: [],
    };
    p.suggestions = suggestionsFor(p);
    pending.set(id, p);
    log(env, {
      kind: "ask",
      ...(askers.length ? { plugin: askers[0] } : { machine: machines[0] }),
      destination,
      port: p.port,
      proto,
    });
    push();
    return p;
  }

  // The rule a decision makes: the `rule` of the body or the question's destination and port.
  function makeRules(p, body) {
    if (body.scope === "once") {
      // A once-rule exists for a while; the table shows it as one that stops by itself.
      return [
        addRule(
          p.environment,
          {
            host: p.destination,
            ports: p.kind === "dns" ? [] : [p.port],
            action: body.decision,
            ...(p.plugins?.length ? { plugin: p.plugins[0] } : { machine: p.machines[0] }),
            expires_in: body.decision === "allow" ? cfg.settings.once_seconds : 60,
            once: true,
          },
          "person",
        ),
      ];
    }
    const spec = body.rule ?? {
      host: p.destination,
      ports: p.kind === "dns" ? [] : [p.port],
    };
    return [
      addRule(
        p.environment,
        {
          ...spec,
          action: body.decision,
          ...(body.scope === "machine" ? { machine: body.machine ?? p.machines[0] } : {}),
          ...(body.scope === "plugin" ? { plugin: p.plugins?.[0] } : {}),
        },
        "person",
      ),
    ];
  }

  function decide(p, body, who) {
    p.state = "decided";
    p.decision = body.decision;
    p.scope = body.scope;
    p.decided_by = who;
    const made = makeRules(p, body);
    log(p.environment, {
      kind: "decide",
      ...(p.plugins?.length ? { plugin: p.plugins[0] } : { machine: p.machines[0] }),
      destination: p.destination,
      port: p.port,
      proto: p.proto,
      detail: `${body.decision} ${body.scope}`,
      by: who,
    });
    push();
    return made;
  }

  const ruleErrors = (body) => {
    const fields = [];
    if (typeof body.host !== "string" || body.host === "") fields.push({ pointer: "/host", reason: "required" });
    else if (/\s/.test(body.host) || body.host.length > 300)
      fields.push({
        pointer: "/host",
        reason: "is not a name, an address or a pattern",
      });
    // internal/egress/dest ParsePattern: `*` alone, or `*.name` (one label) and `**.name` (any depth) with nothing else starred.
    else if (body.host !== "*" && body.host.includes("*") && !/^\*{1,2}\.[^*.][^*]*$/.test(body.host))
      fields.push({
        pointer: "/host",
        reason: `${JSON.stringify(body.host)} is not a name, *.name, **.name, an address, a CIDR or *: \`*\` is only allowed as the whole host, or as the first label: \`*.example.com\` (one label) or \`**.example.com\` (any depth)`,
      });
    for (const [i, p] of (body.ports ?? []).entries())
      if (!Number.isInteger(p) || p < 1 || p > 65535)
        fields.push({
          pointer: `/ports/${i}`,
          reason: "must be between 1 and 65535",
        });
    if (body.proto !== undefined && !["tcp", "udp", "any"].includes(body.proto))
      fields.push({
        pointer: "/proto",
        reason: "must be one of: tcp, udp, any",
      });
    return fields;
  };
  const FORBIDDEN = new Set([
    "host",
    "content-length",
    "transfer-encoding",
    "connection",
    "upgrade",
    "expect",
    "te",
    "trailer",
    "keep-alive",
    "content-encoding",
  ]);
  const isName = (h) =>
    typeof h === "string" && /^(\*{1,2}\.)?[a-z0-9]([a-z0-9.-]*[a-z0-9])?$/i.test(h) && !/^[\d.]+$/.test(h);
  /**
   * The rules of a request about what a rule may be besides a destination (api/egress.go CheckInspect, CheckCredentials;
   * internal/egress/rule.go Valid): the pointer and the reason, in the order the daemon checks them. `held` are the headers the rule has now.
   */
  function optionError(b, held) {
    const deny = b.action === "deny";
    if (b.inspect && deny) return ["/inspect", "a deny rule has nothing to inspect: it refuses the connection"];
    if (b.inspect && b.protocol && b.protocol !== "tls")
      return ["/inspect", "inspect is for HTTPS: protocol must be tls (or absent)"];
    if (b.inspect && b.proto && b.proto !== "tcp") return ["/inspect", "inspect is for TCP: proto must be tcp"];
    if (b.inspect && b.ech === "allow")
      return ["/ech", "ech allow lets a hello hide the name that inspect has to read"];
    if (b.client_cert && deny) return ["/client_cert", "a deny rule presents nothing: it refuses the connection"];
    if (b.client_cert && !b.inspect)
      return ["/client_cert", "the host presents a client certificate only inside inspected HTTPS: set inspect"];
    if ((b.methods?.length || b.path_prefixes?.length) && deny)
      return ["/methods", "methods and path prefixes restrict what a rule allows; a deny rule has none"];
    for (const m of b.methods ?? [])
      if (!/^[A-Z]{1,20}$/.test(m)) return ["/methods", `${JSON.stringify(m)} is not an HTTP method in capitals`];
    for (const x of b.path_prefixes ?? [])
      if (typeof x !== "string" || !x.startsWith("/") || /\.\.|\\|%2e|%2f/i.test(x))
        return ["/path_prefixes", `${JSON.stringify(x)} is not a path that starts with /`];
    const c = b.credentials;
    if (c !== undefined && !Array.isArray(c)) return ["/credentials", "must be a list"];
    const names = c === undefined ? held : c.map((x) => x.header);
    if (names.length === 0) return undefined;
    if (names.length > 8) return ["/credentials", "at most 8 headers"];
    if (deny) return ["/credentials", "a deny rule lets nothing through: there is no request to add a header to"];
    if (!b.inspect && b.protocol !== "http")
      return [
        "/credentials",
        "the host can add a header only to a request it can read: set inspect (HTTPS) or protocol http (plain HTTP, where the secret crosses the internet unencrypted)",
      ];
    if (!isName(b.host))
      return [
        "/credentials",
        "credentials are for one name, `*.name` or `**.name`: a secret must not go to an address, a range or every destination",
      ];
    if (c === undefined) return undefined;
    const seen = new Set();
    for (const [i, x] of c.entries()) {
      const h = x.header;
      if (typeof h !== "string" || h === "" || h.length > 100 || !/^[A-Za-z0-9-]+$/.test(h))
        return [`/credentials/${i}/header`, "a header name has letters, digits and - only"];
      const l = h.toLowerCase();
      if (FORBIDDEN.has(l) || l.startsWith("proxy-"))
        return [`/credentials/${i}/header`, `the host does not add ${h}: it frames the request or says where it goes`];
      if (seen.has(l)) return [`/credentials/${i}/header`, "this header is listed twice"];
      seen.add(l);
      const v = x.value ?? "";
      if (v.length > 4096) return [`/credentials/${i}/value`, "a value has at most 4096 characters"];
      if (/[\u0000-\u0008\u000a-\u001f\u007f]/.test(v))
        return [`/credentials/${i}/value`, "a value has no line break or other control character"];
    }
    return undefined;
  }
  /** What was sent, with the values of headers taken out, for the record of calls (the page's request is the one that has them). */
  const redact = (b) =>
    b && Array.isArray(b.credentials)
      ? {
          ...b,
          credentials: b.credentials.map((c) => ({
            header: c.header,
            ...(c.value ? { value: "[sent]" } : {}),
          })),
        }
      : b;
  const invalid = (res, fields) =>
    h.apiError(
      res,
      400,
      `invalid request: ${fields.length === 1 ? `${fields[0].pointer}: ${fields[0].reason}` : `${fields.length} problems`}`,
      { fields },
    );

  /** A rule that inspects needs the certs plugin turned on in the environment (400 at /inspect, code plugin_off). */
  function inspectNeedsManager(res, env, b) {
    if (!b.inspect || managerOf(env).enabled) return false;
    h.apiError(
      res,
      400,
      "invalid request: /inspect: the certificate manager (the certs plugin) is off in this environment",
      {
        fields: [
          {
            pointer: "/inspect",
            reason:
              "the certificate manager (the certs plugin) is off in this environment: turn it on to look inside HTTPS",
            code: "plugin_off",
          },
        ],
      },
    );
    return true;
  }

  /** A rule from a person that names a client certificate the environment does not hold is refused at `/client_cert`. */
  function clientCertMissing(res, env, b) {
    if (!b.client_cert || h.certs?.().hasClientCert(env, b.client_cert)) return false;
    h.apiError(
      res,
      400,
      `invalid request: /client_cert: no client certificate "${b.client_cert}" in ${env}: import it first`,
      {
        code: "no_such_client_cert",
        fields: [
          {
            pointer: "/client_cert",
            reason: `no client certificate "${b.client_cert}" in this environment: import it first`,
            code: "no_such_client_cert",
          },
        ],
      },
    );
    return true;
  }

  /** A destination the daemon never lets through, or one outside its cap: the answer is written, and true. */
  function refusedDestination(res, b) {
    const refuse = (reason, code, msg) =>
      h.apiError(res, 400, `invalid request: /host: ${msg}`, {
        fields: [{ pointer: "/host", reason, code }],
        code,
      });
    if (/^(10\.|127\.|192\.168\.)|^localhost$/.test(b.host))
      return (
        refuse(
          `${b.host} is a private address: it can never be reached, whatever a rule says`,
          "egress_refused_destination",
          `${b.host} is never reachable`,
        ),
        true
      );
    if (cfg.settings.cap_set && b.host === "*")
      return (refuse("the daemon's cap does not allow every destination", "egress_cap", "outside the cap"), true);
    return false;
  }

  /** The routes of one plugin's egress (api/plugin_egress.go): its state, and its rules (a person's and the daemon's). */
  async function handlePlugin(req, res, env, seg, method, e) {
    const name = seg[3];
    const path = `/${seg.map(encodeURIComponent).join("/")}`;
    if (!e) return (h.apiError(res, 404, `no environment "${env}"`), true);
    const pl = pluginOf(env, name);
    if (!pl) return (h.apiError(res, 404, `plugin "${name}" has no way out in ${env}`), true);
    const mine = () => rulesOf(env).filter((r) => r.plugin === name);
    const questions = () => pendingOf(env).filter((q) => q.plugins?.includes(name));
    if (!seg[5] && method === "GET")
      return (h.sync(res, { ...pl, rules: mine().map(publicRule), pending: questions() }), true);
    if (seg[5] !== "rules") return false;
    if (!seg[6] && method === "GET") return (h.sync(res, mine().map(publicRule)), true);
    if (!seg[6] && method === "POST") {
      const b = await h.readBody(req);
      calls.push({ method, path, body: redact(b) });
      if (!b) return (h.apiError(res, 400, "The request body isn't valid JSON."), true);
      if (!cfg.enabled)
        return (
          h.apiError(res, 409, "egress is turned off in the daemon's configuration", { code: "egress_off" }), true
        );
      if (b.machine !== undefined)
        return (
          invalid(res, [{ pointer: "/machine", reason: "the rule is the plugin's: leave the machine out" }]), true
        );
      const fields = ruleErrors(b);
      if (fields.length) return (invalid(res, fields), true);
      if (refusedDestination(res, b)) return true;
      // An allow rule for what the manifest does not declare would never be in force; a deny rule may name anything.
      if ((b.action ?? "allow") === "allow" && !declares(env, name, b.host, b.ports))
        return (
          h.apiError(
            res,
            400,
            `invalid request: /host: ${name} does not ask for ${b.host}${b.ports?.length ? `:${b.ports.join(",")}` : ""} in its manifest`,
            {
              code: "egress_not_declared",
              fields: [
                {
                  pointer: "/host",
                  reason: `${name} does not ask for ${b.host}${b.ports?.length ? `:${b.ports.join(",")}` : ""} in its manifest: an allow rule for it would never be in force`,
                  code: "egress_not_declared",
                },
              ],
            },
          ),
          true
        );
      const r = addRule(env, { ...b, plugin: name }, "person");
      log(env, { kind: "rule_add", destination: b.host, rule: r.id, by: "web" });
      push();
      return (h.sync(res, publicRule(r)), true);
    }
    if (seg[6]) {
      const r = mine().find((x) => x.id === seg[6]);
      if (method === "DELETE") {
        calls.push({ method, path });
        if (r?.source === "daemon")
          return (
            h.apiError(res, 409, "this rule was made by the daemon: remove what made it", {
              code: "rule_from_daemon",
            }),
            true
          );
        if (r) {
          rules.set(
            env,
            rulesOf(env).filter((x) => x.id !== r.id),
          );
          rulesRev++;
          log(env, { kind: "rule_delete", destination: r.host, rule: r.id, by: "web" });
        }
        push();
        return (h.sync(res, {}), true);
      }
    }
    return false;
  }

  async function handle(req, res, path, method, url) {
    const seg = path.split("/").filter(Boolean).map(decodeURIComponent);
    if (path === "/egress" && method === "GET") return (h.sync(res, overview()), true);
    if (seg[0] !== "environments" || !seg[1]) return false;
    const env = seg[1];
    const e = h.envByName(env);
    // /environments/{env}/machines/{m}/egress[/unmute]
    if (seg[2] === "machines" && seg[4] === "egress") {
      if (!e?.machines.some((m) => m.name === seg[3])) return (h.apiError(res, 404, `no machine "${seg[3]}"`), true);
      const m = machinesOf(env).find((x) => x.machine === seg[3]);
      if (seg[5] === "unmute" && method === "POST") {
        calls.push({ method, path });
        muted.delete(`${env}/${seg[3]}`);
        push();
        return (
          h.sync(
            res,
            machinesOf(env).find((x) => x.machine === seg[3]),
          ),
          true
        );
      }
      if (!seg[5] && method === "GET") {
        if (!m) return (h.apiError(res, 404, `machine "${seg[3]}" is not isolated`), true);
        return (h.sync(res, m), true);
      }
      return false;
    }
    // /environments/{env}/plugins/{plugin}/egress[/rules[/{id}]]
    if (seg[2] === "plugins" && seg[4] === "egress") return handlePlugin(req, res, env, seg, method, e);
    if (seg[2] !== "egress") return false;
    if (!e) return (h.apiError(res, 404, `no environment "${env}"`), true);
    const sub = seg[3];
    if (!sub && method === "GET") return (h.sync(res, envEgress(env)), true);
    if (sub === "ca" && !seg[4] && method === "GET") return (h.sync(res, caOf(env)), true);
    if (sub === "inspection" && !seg[4] && method === "GET")
      return (h.sync(res, { serve_cached_leaves: !strict.has(env) }), true);
    if (sub === "inspection" && !seg[4] && method === "PUT") {
      const b = await h.readBody(req);
      calls.push({ method, path, body: b });
      if (typeof b?.serve_cached_leaves !== "boolean")
        return (invalid(res, [{ pointer: "/serve_cached_leaves", reason: "required" }]), true);
      if (b.serve_cached_leaves) strict.delete(env);
      else strict.add(env);
      push();
      return (h.sync(res, { serve_cached_leaves: !strict.has(env) }), true);
    }
    if (sub === "ca" && seg[4] === "rotate" && method === "POST") {
      calls.push({ method, path });
      if (!cfg.enabled)
        return (
          h.apiError(res, 409, "egress is turned off in the daemon's configuration", { code: "egress_off" }), true
        );
      makeCA(env);
      rulesRev++; // the daemon counts it as a change too (rulesChanged)
      log(env, {
        kind: "rule_add",
        detail: "made the certificate authority again",
        by: "web",
      });
      push();
      return (h.sync(res, caOf(env)), true);
    }
    if (sub === "forget" && method === "POST") {
      calls.push({ method, path });
      const gone = rulesOf(env).filter((r) => r.source !== "spec" && r.source !== "daemon");
      for (const r of gone) secrets.delete(r.id);
      rules.set(
        env,
        rulesOf(env).filter((r) => r.source === "spec" || r.source === "daemon"),
      );
      if (gone.length) rulesRev++;
      if (gone.length)
        log(env, {
          kind: "rule_delete",
          detail: "removed every rule a person made",
          by: "web",
          count: gone.length,
        });
      push();
      return (h.sync(res, { forgotten: gone.length }), true);
    }
    if (sub === "rules" && !seg[4]) {
      if (method === "GET") return (h.sync(res, rulesOf(env).map(publicRule)), true);
      if (method === "POST") {
        const b = await h.readBody(req);
        calls.push({ method, path, body: redact(b) });
        if (!b) return (h.apiError(res, 400, "The request body isn't valid JSON."), true);
        if (!cfg.enabled)
          return (
            h.apiError(res, 409, "egress is turned off in the daemon's configuration", { code: "egress_off" }), true
          );
        const fields = ruleErrors(b);
        if (fields.length) return (invalid(res, fields), true);
        if (refusedDestination(res, b)) return true;
        const bad = optionError(b, []);
        if (bad) return (invalid(res, [{ pointer: bad[0], reason: bad[1] }]), true);
        if (inspectNeedsManager(res, env, b)) return true;
        if (clientCertMissing(res, env, b)) return true;
        const r = addRule(env, b, "person");
        if (b.credentials?.length)
          secrets.set(
            r.id,
            b.credentials.map((c) => ({
              header: c.header,
              value: c.value ?? "",
            })),
          );
        log(env, {
          kind: "rule_add",
          destination: b.host,
          rule: r.id,
          by: "web",
        });
        push();
        return (h.sync(res, publicRule(r)), true);
      }
    }
    if (sub === "rules" && seg[4]) {
      const r = rulesOf(env).find((x) => x.id === seg[4]);
      if (method === "DELETE") {
        calls.push({ method, path });
        if (r?.source === "spec")
          return (
            h.apiError(res, 409, "this rule comes from the Vagrantfile: change the Vagrantfile", {
              code: "rule_from_vagrantfile",
            }),
            true
          );
        if (r) {
          secrets.delete(r.id);
          rules.set(
            env,
            rulesOf(env).filter((x) => x.id !== r.id),
          );
          rulesRev++;
          log(env, {
            kind: "rule_delete",
            destination: r.host,
            rule: r.id,
            by: "web",
          });
        }
        push();
        return (h.sync(res, {}), true);
      }
      if (method === "PATCH") {
        const b = await h.readBody(req);
        calls.push({ method, path, body: redact(b) });
        if (!r) return (h.apiError(res, 404, "no such rule"), true);
        if (r.source === "spec")
          return (
            h.apiError(res, 409, "this rule comes from the Vagrantfile: change the Vagrantfile", {
              code: "rule_from_vagrantfile",
            }),
            true
          );
        if (!b) return (h.apiError(res, 400, "The request body isn't valid JSON."), true);
        const fields = ruleErrors(b);
        if (fields.length) return (invalid(res, fields), true);
        if (refusedDestination(res, b)) return true;
        const held = secrets.get(r.id) ?? [];
        const bad = optionError(
          b,
          held.map((c) => c.header),
        );
        if (bad) return (invalid(res, [{ pointer: bad[0], reason: bad[1] }]), true);
        if (inspectNeedsManager(res, env, b)) return true;
        if (clientCertMissing(res, env, b)) return true;
        // Absent: keep what the rule holds; []: remove it; a list replaces it, and a header with no value keeps its own.
        let next = held;
        if (b.credentials !== undefined) {
          next = [];
          for (const [i, c] of b.credentials.entries()) {
            const old = held.find((x) => x.header.toLowerCase() === c.header.toLowerCase());
            const value = c.value || old?.value;
            if (!value)
              return (
                invalid(res, [
                  {
                    pointer: `/credentials/${i}/value`,
                    reason: "this header has no value yet: send one",
                  },
                ]),
                true
              );
            next.push({ header: c.header, value });
          }
        }
        // The rule is replaced by what was sent; what only the daemon knows stays.
        const keep = [
          "id",
          "environment",
          "source",
          "created_at",
          "created_by",
          "hits",
          "last_hit",
          "once",
          "state",
          "expires_at",
        ];
        const fresh = addRule("__scratch", b, "person");
        rules.delete("__scratch");
        for (const k of Object.keys(r)) if (!keep.includes(k)) delete r[k];
        for (const [k, v] of Object.entries(fresh))
          if (!keep.includes(k) || (k === "expires_at" && b.expires_in)) r[k] = v;
        r.environment = env;
        if (next.length) secrets.set(r.id, next);
        else secrets.delete(r.id);
        rulesRev++;
        log(env, {
          kind: "rule_add",
          destination: r.host,
          rule: r.id,
          detail: "changed",
          by: "web",
        });
        push();
        return (h.sync(res, publicRule(r)), true);
      }
    }
    if (sub === "adopt" && method === "POST") {
      calls.push({ method, path });
      let n = 0;
      for (const r of rulesOf(env))
        if (r.state === "proposed") {
          r.source = "person";
          delete r.state;
          n++;
        }
      if (n) rulesRev++;
      push();
      return (h.sync(res, { adopted: n }), true);
    }
    if (sub === "pending" && !seg[4] && method === "GET") return (h.sync(res, pendingOf(env)), true);
    if (sub === "pending" && seg[4] && method === "POST") {
      const b = await h.readBody(req);
      calls.push({ method, path, body: b });
      const p = pending.get(seg[4]);
      if (!p || p.environment !== env) return (h.apiError(res, 404, "no such question"), true);
      // A plugin's question is answered with once or plugin; a machine's with once, machine or environment (api/egress.go).
      const scopes = p.plugins?.length ? ["once", "plugin"] : ["once", "machine", "environment"];
      if (b && ["machine", "environment", "plugin"].includes(b.scope) && !scopes.includes(b.scope))
        return (
          invalid(res, [
            {
              pointer: "/scope",
              reason: p.plugins?.length
                ? `${b.scope} is not for a plugin's question: use once or plugin (a rule of the environment never reaches a plugin)`
                : "plugin is for a plugin's question",
            },
          ]),
          true
        );
      if (!b || !["allow", "deny"].includes(b.decision) || !scopes.includes(b.scope))
        return (
          invalid(res, [
            {
              pointer: "/decision",
              reason: "must be allow or deny, with a scope of once, machine or environment",
            },
          ]),
          true
        );
      if (b.machine !== undefined && (b.scope !== "machine" || !p.machines.includes(b.machine)))
        return (
          invalid(res, [
            {
              pointer: "/machine",
              reason:
                b.scope !== "machine"
                  ? "names the machine of a rule for one machine: it goes with scope machine"
                  : `this machine did not ask: ${p.machines.join(", ")} did`,
            },
          ]),
          true
        );
      if (p.state === "decided" && (p.decision !== b.decision || p.scope !== b.scope))
        return (
          h.apiError(res, 409, `this question was answered already: ${p.decision} (${p.scope})`, {
            code: "already_decided",
            pending: p,
          }),
          true
        );
      if (p.state === "decided") return (h.sync(res, { pending: p, rules: [] }), true);
      const made = decide(p, b, "web");
      return (h.sync(res, { pending: p, rules: made }), true);
    }
    if (sub === "log" && method === "GET") {
      let entries = logs.get(env) ?? [];
      const limit = Number(url?.searchParams.get("limit") ?? 500);
      entries = entries.slice(-limit);
      return (h.sync(res, { entries }), true);
    }
    return false;
  }

  async function control(req, res, url, body) {
    const p = url.pathname;
    if (p === "/__mock/egress/raise") {
      const q = raise(body ?? {});
      return h.json(res, 200, { id: q.id });
    }
    if (p === "/__mock/egress/decide") {
      const q = pending.get(body?.id);
      if (!q) return h.json(res, 404, { error: "no such question" });
      decide(
        q,
        {
          decision: body.decision ?? "allow",
          scope: body.scope ?? "environment",
        },
        "socket",
      );
      return h.json(res, 200, { ok: true });
    }
    if (p === "/__mock/egress/expire") {
      const q = pending.get(body?.id);
      if (!q) return h.json(res, 404, { error: "no such question" });
      q.state = "expired";
      push();
      return h.json(res, 200, { ok: true });
    }
    if (p === "/__mock/egress/forget") {
      // The daemon restarted: the question is gone and nobody said so.
      pending.delete(body?.id);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/__mock/egress/plugins") {
      plugins.set(body.env, body.plugins ?? []);
      push(true);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/__mock/egress/mute") {
      muted.add(`${body.env}/${body.machine}`);
      push(true);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/__mock/egress/scenario") {
      const { settings, helper, down: d, isolated: iso, peer_network: pn, ...rest } = body ?? {};
      // Which of the default machines are isolated (a list of "env/machine"; none: an environment with nothing isolated, as a daemon with no isolated machine).
      if (Array.isArray(iso))
        isolated = new Map(
          Object.entries(MACHINES)
            .filter(([k]) => iso.includes(k))
            .map(([k, v]) => [k, { ...v }]),
        );
      // The level of the peers' network of machines that are isolated now: {"env/machine": "open"}.
      for (const [k, v] of Object.entries(pn ?? {})) if (isolated.has(k)) isolated.get(k).peer_network = v;
      if (settings) Object.assign(cfg.settings, settings);
      if (helper) cfg.helper = helper;
      if (Array.isArray(d)) down = new Set(d);
      Object.assign(cfg, rest);
      push(true);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/__mock/egress/rule") {
      // A rule that a scenario needs (a capped one, a proposed one).
      const r = addRule(body.env, body.rule ?? {}, body.source ?? "person", body.extra ?? {});
      push();
      return h.json(res, 200, { id: r.id });
    }
    if (p === "/__mock/egress/remove-rule") {
      // Somebody else removes a rule (the CLI, another window): no request of the page, and the daemon's own events.
      const gone = rulesOf(body.env).filter((r) => (body.id ? r.id === body.id : r.host === body.host));
      for (const r of gone) secrets.delete(r.id);
      rules.set(
        body.env,
        rulesOf(body.env).filter((r) => !gone.includes(r)),
      );
      if (gone.length) rulesRev++;
      push();
      return h.json(res, 200, { removed: gone.length });
    }
    if (p === "/__mock/egress/log") {
      for (const e of body.entries ?? []) log(body.env, e);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/__mock/egress/calls") return h.json(res, 200, { calls });
    if (p === "/__mock/egress/secrets") {
      const out = {};
      for (const [id, held] of secrets) out[id] = Object.fromEntries(held.map((c) => [c.header, c.value]));
      return h.json(res, 200, out);
    }
    if (p === "/__mock/egress/inspection") {
      // `coverage` is what the agent says of which programs trust the CA (only with state ok; absent: the mock's default list).
      if (body?.state)
        inspections.set(body.key, {
          state: body.state,
          ...(body.reason ? { reason: body.reason } : {}),
          ...(body.coverage ? { coverage: body.coverage } : {}),
        });
      else inspections.delete(body?.key);
      if (body?.coverage && !body.state) coverages.set(body.key, body.coverage);
      push(true);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/__mock/egress/env-trust") {
      // What the agent says of the environment CA, as /__mock/egress/inspection does of the inspection CA.
      if (body?.state)
        envTrusts.set(body.key, {
          state: body.state,
          ...(body.reason ? { reason: body.reason } : {}),
          ...(body.coverage ? { coverage: body.coverage } : {}),
        });
      else envTrusts.delete(body?.key);
      push(true);
      return h.json(res, 200, { ok: true });
    }
    return h.json(res, 404, { error: "no such control" });
  }

  /** A machine made with an `egress` object is isolated from now on. */
  function launched(env, machine, egress) {
    const iso = egress?.isolation ?? "none";
    if (iso === "none") return;
    isolated.set(`${env}/${machine}`, {
      isolation: iso,
      ...(egress.via ? { via: egress.via, via_set: true } : {}),
      ...(iso === "peers" ? { peer_network: egress.peer_network ?? "filtered" } : {}),
      ...(egress.bytes_per_second ? { bytes_per_second: egress.bytes_per_second } : {}),
      ...(iso === "peers" ? { address: "10.99.9.2" } : {}),
    });
    down.delete(`${env}/${machine}`);
    // The destinations of the launch form are the launching person's rules, for the machine (a launch has no Vagrantfile: a spec rule
    // could never be changed or deleted).
    for (const r of egress.allow ?? []) addRule(env, { ...r, machine }, "person");
    push();
  }

  /** A machine as the environments' answer has it: with how isolated it is, when it is. */
  function decorate(env, m) {
    const iso = isolated.get(`${env}/${m.name}`);
    if (!iso || !cfg) return m;
    const via = iso.via ?? (iso.isolation === "peers" ? "transparent" : "proxy");
    return {
      ...m,
      isolation: iso.isolation,
      egress_via: via,
      ...(iso.isolation === "peers" ? { peer_network: iso.peer_network ?? "filtered" } : {}),
    };
  }

  reset();
  return {
    decorate,
    handle,
    control,
    reset,
    first,
    launched,
    /** The certificate manager's mock reads these (the CA a rule made, whether a rule inspects) and asks for a new overview. */
    caOf,
    /** The inspection CA of an environment, made when there is none (the plugin makes it when it first answers). */
    ensureCA: (env) => {
      if (!cas.has(env)) makeCA(env);
      return caOf(env);
    },
    /** The inspection CA made again (`POST .../certs/ca/inspection/rotate`). */
    rotateCA: (env) => {
      makeCA(env);
      rulesRev++;
      push();
      return caOf(env);
    },
    inUse,
    refresh: () => push(true),
    settings: () => cfg.settings,
    enabled: () => cfg.enabled,
    helper: () => cfg.helper,
    /** The certificate mock lists the rules that name a certificate. */
    rulesOf,
  };
}
