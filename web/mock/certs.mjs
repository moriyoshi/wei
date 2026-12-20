// What the daemon's certificate manager API is to the web UI (api/openapi.yaml, tag `certs`), made up so that a test knows every state.
//
// The manager is the `certs` plugin (mock/plugins.mjs): its state is the plugin's. What it keeps (the authority, the trust list, the
// issuance log) is there while the plugin is running, and made up here. The requests to trust a server's authority belong to the egress
// proxy, so they are there whatever the plugin does; the overview of the egress mock lists those of every environment, and a request
// names its environment.
//
// Controls (not part of the contract):
//   POST /__mock/certs/raise     {env, host, port, machines, subject, issuer, self_signed, is_ca, error, attempts}: a request waits; answers {id}
//   POST /__mock/certs/issued    {env, entries}: adds lines to an environment's issuance log
//   POST /__mock/certs/scenario  {insecure}: a plain-http page of another computer (what a person changes is refused)
//   POST /__mock/certs/client    {env, name, days, rules}: a client certificate is there already (imported before); `days` until it ends
//   GET  /__mock/certs/clientkeys  what the mock holds of the keys that were sent (for a test: the page must never show them)
//   POST /__mock/certs/propose  {env, machine, names, problem}: a Vagrantfile asks for certificates (a proposal waits for a person)
//   POST /__mock/certs/internal  {env, machine, names, days, revoked}: a machine holds a certificate already (its agent asked)
//   GET  /__mock/certs/calls     what was asked of the routes that change something, in order
const ago = (s) => new Date(Date.now() - s * 1000).toISOString();
const ahead = (s) => new Date(Date.now() + s * 1000).toISOString();
const hex = (seed, n = 32) =>
  Array.from({ length: n }, (_, i) => ((i * 37 + seed * 101 + (i % 7) * 13) % 256).toString(16).padStart(2, "0")).join(
    "",
  );

export function createCerts(h) {
  let requests,
    anchors,
    pins,
    issued,
    calls,
    serial,
    cfg,
    clients,
    clientKeys,
    grants,
    proposals,
    internal,
    policy,
    envCAs;
  const reset = () => {
    requests = new Map();
    anchors = new Map();
    pins = new Map();
    issued = new Map();
    clients = new Map();
    clientKeys = [];
    grants = new Map();
    proposals = new Map();
    internal = new Map();
    policy = new Map();
    envCAs = new Map();
    calls = [];
    serial = 0;
    cfg = { insecure: false };
  };
  const list = (m, env) => {
    if (!m.has(env)) m.set(env, []);
    return m.get(env);
  };
  const line = (env, e) =>
    list(issued, env).push({
      at: new Date().toISOString(),
      by: "plugin",
      ...e,
    });

  /** The plugin as the page sees it: `{enabled, state, reason}`. */
  const plugin = (env) => {
    const v = h.plugin(env);
    return {
      enabled: v.enabled,
      state: v.enabled ? v.state : "off",
      ...(v.enabled && v.reason ? { reason: v.reason } : {}),
    };
  };
  const running = (env) => {
    const p = plugin(env);
    return p.enabled && p.state === "running";
  };

  const zoneOf = (env) => `${env}.wei.internal`;
  const hasMachine = (env, m) => !!h.envByName(env)?.machines.some((x) => x.name === m);
  const days = (env) => policy.get(env) ?? 7;
  /** A name as the daemon spells it: a label is under the zone. */
  const fullName = (env, n) => (n.includes(".") ? n : `${n}.${zoneOf(env)}`);
  const ownOf = (env, m) => (/^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(m) ? `${m}.${zoneOf(env)}` : undefined);
  const grantOf = (env, m) => list(grants, env).find((g) => g.machine === m);
  const liveCount = (env) => {
    const l = list(internal, env).filter((c) => Date.parse(c.not_after) > Date.now());
    return { live: l.length, revoked: l.filter((c) => c.revoked).length };
  };
  /** The names of a grant request, or the field that is wrong (the daemon's checks: no wildcard, inside the zone, not another machine's). */
  function checkNames(env, machine, names) {
    if (!Array.isArray(names)) return { pointer: "/names", reason: "must be a list" };
    if (names.length > 16) return { pointer: "/names", reason: "at most 16 names" };
    const out = [];
    for (const [i, n] of names.entries()) {
      if (typeof n !== "string" || n.includes("*"))
        return {
          pointer: `/names/${i}`,
          reason: "has a wildcard: a certificate is for named hosts only",
        };
      const full = fullName(env, n.toLowerCase());
      if (!full.endsWith(`.${zoneOf(env)}`))
        return {
          pointer: `/names/${i}`,
          reason: `${n} is outside the zone ${zoneOf(env)}`,
        };
      const other = list(grants, env).find((g) => g.machine !== machine && g.names.includes(full));
      if (other)
        return {
          pointer: `/names/${i}`,
          reason: `${full} is held by ${other.machine}`,
          code: "cert_name_taken",
        };
      if (full !== ownOf(env, machine)) out.push(full);
    }
    return { names: [...new Set(out)].sort() };
  }
  /** What Vagrantfiles ask for and nobody has answered. */
  const proposalsOf = (env) =>
    list(proposals, env)
      .filter((x) => x.state === "declined" || !grantOf(env, x.machine))
      .map(({ machine, names, state, problem }) => ({
        machine,
        names,
        state,
        ...(problem ? { problem } : {}),
      }));
  function revokeAllOf(env, machine, why) {
    for (const c of list(internal, env))
      if (c.machine === machine && !c.revoked)
        Object.assign(c, {
          revoked: true,
          revoked_at: new Date().toISOString(),
          revoked_by: "person (web)",
          reason: why,
        });
  }

  /** The environment CA: made the first time it is asked for, and again when a person rotates it (the mock's certificate is not a real one). */
  function envCA(env, again = false) {
    if (!envCAs.has(env) || again) {
      const n = (envCAs.get(env)?.n ?? 0) + 1;
      const tag = hex(n + env.length * 7).slice(0, 8);
      envCAs.set(env, {
        n,
        fingerprint: hex(n + 40 + env.length),
        subject: `wei environment CA ${tag}`,
        not_before: ago(3600),
        not_after: ahead(365 * 5 * 86400),
        certificate: `-----BEGIN CERTIFICATE-----\n${Buffer.from(`ENV CA ${env} ${n}`).toString("base64")}\n-----END CERTIFICATE-----\n`,
        issuer: {
          purpose: "internal",
          fingerprint: hex(n + 60),
          subject: `wei internal issuer ${tag}`,
          not_before: ago(3600),
          not_after: ahead(90 * 86400),
        },
      });
    }
    return envCAs.get(env);
  }
  const constraintsOf = (env, kind) =>
    kind === "environment"
      ? { permitted_dns: [zoneOf(env)], permitted_ip: ["10.99.0.0/24"], excluded_dns: [], excluded_ip: [] }
      : { permitted_dns: [], permitted_ip: [], excluded_dns: [zoneOf(env)], excluded_ip: ["10.99.0.0/24"] };
  /** One root as the API shows it: `kind` is environment or inspection. */
  function rootOf(env, kind) {
    if (kind === "environment") {
      const c = envCA(env);
      return {
        purpose: "environment",
        fingerprint: c.fingerprint,
        subject: c.subject,
        not_before: c.not_before,
        not_after: c.not_after,
        certificate: c.certificate,
        constraints: constraintsOf(env, kind),
        issuer: { ...c.issuer, constraints: constraintsOf(env, kind) },
      };
    }
    const ca = h.egress().ensureCA(env);
    return {
      purpose: "inspection",
      fingerprint: ca.fingerprint,
      subject: ca.subject,
      not_before: ca.not_before,
      not_after: ca.not_after,
      certificate: ca.certificate,
      constraints: constraintsOf(env, kind),
      issuer: {
        purpose: "inspection",
        fingerprint: hex(7),
        subject: `${ca.subject} inspection issuer`,
        not_before: ca.not_before,
        not_after: ahead(90 * 86400),
        constraints: constraintsOf(env, kind),
      },
    };
  }
  function authority(env) {
    if (!running(env)) return { present: false };
    return {
      present: true,
      zone: zoneOf(env),
      peer_range: "10.99.0.0/24",
      environment: rootOf(env, "environment"),
      inspection: rootOf(env, "inspection"),
    };
  }

  /** The requests of an environment (the egress mock lists every environment's). */
  const requestsOf = (env) => [...list(requests, env)];
  const allRequests = () => [...requests.values()].flat();

  function raise(b) {
    const env = b.env ?? "shop";
    const id = `u${++serial}`;
    const selfSigned = b.self_signed ?? true;
    list(requests, env).push({
      id,
      environment: env,
      host: b.host ?? "registry.corp.example",
      port: b.port ?? 443,
      machines: b.machines ?? ["web"],
      error: b.error ?? "x509: certificate signed by unknown authority",
      subject: b.subject ?? "CN=Corp Internal Root CA,O=Corp",
      issuer: selfSigned ? "" : (b.issuer ?? "CN=Corp Issuing CA,O=Corp"),
      self_signed: selfSigned,
      fingerprint: hex(serial + 3),
      not_after: ahead(400 * 86400),
      is_ca: b.is_ca ?? true,
      certificate: "-----BEGIN CERTIFICATE-----\nTU9DSyBVUFNUUkVBTQ==\n-----END CERTIFICATE-----\n",
      attempts: b.attempts ?? 2,
      first_at: ago(b.first_ago ?? 30),
      last_at: ago(5),
    });
    h.egress().refresh();
    return id;
  }

  const hasClientCert = (env, name) => list(clients, env).some((c) => c.name === name);
  /** A client certificate as the list shows it: the rules that name it come from the egress mock, `last_used` is set by a test. */
  function clientView(env, c, withPem) {
    const left = Math.floor((Date.parse(c.not_after) - Date.now()) / 1000);
    const rules = h
      .egress()
      .rulesOf(env)
      .filter((r) => r.client_cert === c.name)
      .map((r) => ({
        id: r.id,
        host: r.host,
        ...(r.machine ? { machine: r.machine } : {}),
      }));
    const { pem, ...rest } = c;
    return {
      ...rest,
      expired: left <= 0,
      expires_soon: left <= 14 * 86400,
      rules,
      ...(withPem ? { certificate: pem } : {}),
    };
  }
  function addClient(env, b) {
    const c = {
      name: b.name,
      environment: env,
      subject: b.subject ?? `CN=${b.name},O=Corp`,
      issuer: b.issuer ?? "CN=Corp Issuing CA,O=Corp",
      serial: b.serial ?? (0x1000 + ++serial).toString(16),
      fingerprint: hex(serial + 21),
      key_type: b.key_type ?? "ecdsa P-256",
      not_before: ago(86400),
      not_after: b.not_after ?? ahead((b.days ?? 365) * 86400),
      chain: String(b.certificate ?? "").split("BEGIN CERTIFICATE").length - 1 || 1,
      added_at: new Date().toISOString(),
      by: "web",
      ...(b.last_used ? { last_used: b.last_used } : {}),
      pem: b.certificate ?? "-----BEGIN CERTIFICATE-----\nTU9DSw==\n-----END CERTIFICATE-----\n",
    };
    list(clients, env).push(c);
    return c;
  }

  const insecure = (res) =>
    h.apiError(
      res,
      403,
      "this is not done over plain http from another computer: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket",
      { code: "insecure_origin" },
    );
  const invalid = (res, pointer, reason) =>
    h.apiError(res, 400, `invalid request: ${pointer}: ${reason}`, {
      fields: [{ pointer, reason }],
    });

  const isName = (x) =>
    typeof x === "string" && /^(\*\.)?[a-z0-9]([a-z0-9.-]*[a-z0-9])?$/.test(x) && !/^[\d.]+$/.test(x) && x !== "*";

  async function handle(req, res, path, method, url) {
    const m = path.match(/^\/environments\/([^/]+)\/certs(?:\/(.*))?$/);
    if (!m) return false;
    const env = decodeURIComponent(m[1]);
    const rest = (m[2] ?? "").split("/").filter(Boolean).map(decodeURIComponent);
    if (!h.envByName(env)) return (h.apiError(res, 404, `no such environment: ${env}`), true);
    const p = plugin(env);
    const person = () => {
      if (cfg.insecure) return (insecure(res), false);
      return true;
    };
    const up = () => {
      if (!p.enabled)
        return (h.apiError(res, 409, "the plugin is not enabled in this environment", { code: "plugin_off" }), false);
      if (p.state !== "running")
        return (
          h.apiError(res, 503, `the plugin certs is ${p.state}`, {
            code: "plugin_down",
          }),
          false
        );
      return true;
    };
    if (rest.length === 0 && method === "GET") {
      return (
        h.sync(res, {
          environment: env,
          plugin: p,
          inspecting: h.egress().inUse(env),
          authority: authority(env),
          trust: running(env)
            ? { anchors: [...list(anchors, env)], pins: [...list(pins, env)] }
            : { anchors: [], pins: [] },
          requests: requestsOf(env),
          client_certs: list(clients, env).map((c) => clientView(env, c, false)),
          grants: running(env) ? list(grants, env) : [],
          proposals: proposalsOf(env),
          ...(running(env) ? { policy: { lifetime_days: days(env) } } : {}),
          internal: running(env) ? liveCount(env) : { live: 0, revoked: 0 },
        }),
        true
      );
    }
    if (rest[0] === "grants") {
      const machine = rest[1];
      if (!machine && method === "GET") {
        if (!up()) return true;
        return (
          h.sync(res, {
            grants: list(grants, env),
            proposals: proposalsOf(env),
          }),
          true
        );
      }
      if (machine && rest.length === 2 && method === "PUT") {
        const b = await h.readBody(req);
        calls.push({ method, path, body: b });
        if (!person()) return true;
        if (!up()) return true;
        if (!hasMachine(env, machine))
          return (
            h.apiError(res, 404, `no such machine: ${machine}`, {
              code: "no_such_machine",
            }),
            true
          );
        const extra = Object.keys(b ?? {}).filter((k) => k !== "names");
        if (extra.length) return (invalid(res, `/${extra[0]}`, `unknown field "${extra[0]}"`), true);
        const c = checkNames(env, machine, b?.names ?? []);
        if (c.code)
          return (
            h.apiError(res, 409, `invalid request: ${c.pointer}: ${c.reason}`, {
              code: c.code,
              fields: [{ pointer: c.pointer, reason: c.reason }],
            }),
            true
          );
        if (!c.names) return (invalid(res, c.pointer, c.reason), true);
        const old = grantOf(env, machine);
        const g = {
          machine,
          ...(ownOf(env, machine) ? { own: ownOf(env, machine) } : {}),
          names: c.names,
          source: "person",
          by: "person (web)",
          at: new Date().toISOString(),
        };
        grants.set(
          env,
          [...list(grants, env).filter((x) => x.machine !== machine), g].sort((a, b) =>
            a.machine.localeCompare(b.machine),
          ),
        );
        // narrowing revokes what the names no longer cover
        for (const x of list(internal, env))
          if (old && x.machine === machine && !x.revoked && x.names.some((n) => n !== g.own && !g.names.includes(n)))
            Object.assign(x, {
              revoked: true,
              revoked_at: new Date().toISOString(),
              revoked_by: "person (web)",
              reason: "the grant no longer covers its names",
            });
        line(env, {
          kind: "grant",
          name: machine,
          by: "person (web)",
          detail: `granted ${[g.own, ...g.names].filter(Boolean).join(", ")}`,
        });
        h.egress().refresh();
        return (h.sync(res, g), true);
      }
      if (machine && rest.length === 2 && method === "DELETE") {
        calls.push({ method, path });
        if (!person()) return true;
        if (!up()) return true;
        grants.set(
          env,
          list(grants, env).filter((x) => x.machine !== machine),
        );
        revokeAllOf(env, machine, "the grant was revoked");
        line(env, {
          kind: "grant",
          name: machine,
          by: "person (web)",
          detail: "revoked the grant",
        });
        h.egress().refresh();
        return (h.sync(res, {}), true);
      }
      if (machine && (rest[2] === "adopt" || rest[2] === "decline") && method === "POST") {
        calls.push({ method, path });
        if (!person()) return true;
        if (!up()) return true;
        const x = list(proposals, env).find(
          (y) => y.machine === machine && (rest[2] === "decline" ? y.state !== "declined" : true),
        );
        if (!x || (rest[2] === "adopt" && grantOf(env, machine) && x.state !== "declined"))
          return (
            h.apiError(res, 404, `no proposal for ${machine}`, {
              code: "no_such_proposal",
            }),
            true
          );
        if (rest[2] === "decline") {
          x.state = "declined";
          h.egress().refresh();
          return (h.sync(res, {}), true);
        }
        const c = checkNames(env, machine, x.names);
        if (!c.names) return (invalid(res, `/machines/0/certificates${c.pointer}`, c.reason), true);
        const g = {
          machine,
          ...(ownOf(env, machine) ? { own: ownOf(env, machine) } : {}),
          names: c.names,
          source: "vagrantfile",
          by: "person (web)",
          at: new Date().toISOString(),
        };
        grants.set(env, [...list(grants, env).filter((y) => y.machine !== machine), g]);
        proposals.set(
          env,
          list(proposals, env).filter((y) => y !== x),
        );
        line(env, {
          kind: "grant",
          name: machine,
          by: "person (web)",
          detail: "adopted from the Vagrantfile",
        });
        h.egress().refresh();
        return (h.sync(res, g), true);
      }
      return false;
    }
    if (rest[0] === "internal" && rest.length === 1 && method === "GET") {
      if (!up()) return true;
      const m = url?.searchParams.get("machine") ?? "";
      const l = list(internal, env).filter((c) => (!m || c.machine === m) && Date.parse(c.not_after) > Date.now());
      return (h.sync(res, { certificates: l }), true);
    }
    if (rest[0] === "internal" && rest[2] === "revoke" && method === "POST") {
      calls.push({ method, path });
      if (!person()) return true;
      if (!up()) return true;
      const c = list(internal, env).find((x) => x.serial === rest[1] && !x.revoked);
      if (!c)
        return (
          h.apiError(res, 404, `no live certificate ${rest[1]}`, {
            code: "no_such_certificate",
          }),
          true
        );
      Object.assign(c, {
        revoked: true,
        revoked_at: new Date().toISOString(),
        revoked_by: "person (web)",
        reason: "revoked by a person",
      });
      line(env, {
        kind: "internal",
        name: c.names.join(", "),
        by: "person (web)",
        detail: `revoked ${c.serial}`,
      });
      h.egress().refresh();
      return (h.sync(res, {}), true);
    }
    if (rest[0] === "ca" && (rest.length === 2 || (rest.length === 3 && rest[2] === "rotate"))) {
      const kind = rest[1];
      if (kind !== "environment" && kind !== "inspection")
        return (invalid(res, "/kind", "is environment or inspection"), true);
      if (rest.length === 2 && method === "GET") {
        if (!up()) return true;
        return (h.sync(res, rootOf(env, kind)), true);
      }
      if (rest.length === 3 && method === "POST") {
        if (!person()) return true;
        if (!up()) return true;
        calls.push({ method, path });
        if (kind === "environment") {
          envCA(env, true);
          // what it signed is revoked for reissue: the agents make the certificates again
          for (const c of list(internal, env))
            if (!c.revoked)
              Object.assign(c, {
                revoked: true,
                rotated: true,
                revoked_at: new Date().toISOString(),
                revoked_by: "person (web)",
                reason: "the environment CA was made again",
              });
        } else {
          h.egress().rotateCA(env);
        }
        line(env, { kind: "ca", detail: `made the ${kind} CA again`, by: "person (web)" });
        h.egress().refresh();
        return (h.sync(res, rootOf(env, kind)), true);
      }
      return false;
    }
    if (rest[0] === "issue" && method === "POST") {
      const b = await h.readBody(req);
      // The record of calls has the sizes, never what a person pasted.
      calls.push({
        method,
        path,
        body: { ...b, csr: b?.csr ? "[sent]" : undefined },
      });
      if (!person()) return true;
      if (!up()) return true;
      if (typeof b?.machine !== "string" || !hasMachine(env, b.machine))
        return (
          h.apiError(res, 404, `no such machine: ${b?.machine}`, {
            code: "no_such_machine",
          }),
          true
        );
      const own = ownOf(env, b.machine);
      const names = (b.names?.length ? b.names : own ? [own] : []).map((n) =>
        n.includes(".") ? n.toLowerCase() : `${n.toLowerCase()}.${own}`,
      );
      const held = [own, ...(grantOf(env, b.machine)?.names ?? [])].filter(Boolean);
      for (const [i, n] of names.entries())
        if (!held.includes(n)) return (invalid(res, `/names/${i}`, `${n} is not a name of ${b.machine}`), true);
      if (b.lifetime_days !== undefined && (b.lifetime_days < 1 || b.lifetime_days > days(env)))
        return (invalid(res, "/lifetime_days", `is 1 to ${days(env)} days`), true);
      if (b.csr && !/BEGIN CERTIFICATE REQUEST/.test(b.csr))
        return (invalid(res, "/csr", "is not a certificate request"), true);
      const d = b.lifetime_days ?? days(env);
      const sn = (0x2000 + ++serial).toString(16);
      const c = {
        serial: sn,
        machine: b.machine,
        names,
        client_auth: !!b.client_auth,
        not_before: ago(3600),
        not_after: ahead(d * 86400),
        by: "person",
        revoked: false,
      };
      list(internal, env).push(c);
      line(env, {
        kind: "internal",
        name: names.join(", "),
        by: "person (web)",
        detail: `issued ${sn}`,
      });
      h.egress().refresh();
      const pem = (what) => `-----BEGIN ${what}-----\nTU9DSw==\n-----END ${what}-----\n`;
      return (
        h.sync(res, {
          serial: sn,
          names,
          not_before: c.not_before,
          not_after: c.not_after,
          certificate: pem("CERTIFICATE"),
          chain: pem("CERTIFICATE"),
          root: pem("CERTIFICATE"),
          ...(b.csr
            ? {}
            : {
                private_key: pem("PRIVATE KEY").replace("TU9DSw==", "TU9DS0tFWQ=="),
              }),
        }),
        true
      );
    }
    if (rest[0] === "policy" && (method === "GET" || method === "PUT")) {
      if (method === "GET") return (up() && h.sync(res, { lifetime_days: days(env) }), true);
      const b = await h.readBody(req);
      calls.push({ method, path, body: b });
      if (!person()) return true;
      if (!up()) return true;
      if (!Number.isInteger(b?.lifetime_days) || b.lifetime_days < 1 || b.lifetime_days > 90)
        return (invalid(res, "/lifetime_days", "is 1 to 90 days"), true);
      policy.set(env, b.lifetime_days);
      return (h.sync(res, { lifetime_days: b.lifetime_days }), true);
    }
    if (rest[0] === "client") {
      const name = rest[1];
      if (!name && method === "GET")
        return (
          h.sync(
            res,
            list(clients, env).map((c) => clientView(env, c, false)),
          ),
          true
        );
      if (!name && method === "POST") {
        const b = await h.readBody(req);
        // The record of calls has the sizes, never the key or the certificate.
        calls.push({
          method,
          path,
          body: {
            name: b?.name,
            certificate: "[sent]",
            private_key: b?.private_key ? "[sent]" : undefined,
          },
        });
        if (!person()) return true;
        if (typeof b?.name !== "string" || !/^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$/.test(b.name))
          return (invalid(res, "/name", "a name has letters, digits, - _ and . only"), true);
        const extra = Object.keys(b).filter((k) => !["name", "certificate", "private_key"].includes(k));
        if (extra.length) return (invalid(res, `/${extra[0]}`, `unknown field "${extra[0]}"`), true);
        const cert = String(b.certificate ?? "");
        if (/PRIVATE KEY/.test(cert))
          return (invalid(res, "/certificate", "is a private key: the key goes in private_key"), true);
        if (!cert.trim().startsWith("-----BEGIN CERTIFICATE-----"))
          return (
            invalid(
              res,
              "/certificate",
              "is not a certificate in PEM form (PKCS#12 is not taken: convert it with openssl)",
            ),
            true
          );
        const key = String(b.private_key ?? "");
        if (/ENCRYPTED|Proc-Type/.test(key))
          return (
            invalid(
              res,
              "/private_key",
              "is encrypted: remove the passphrase first (openssl pkey -in key.pem -out plain.pem)",
            ),
            true
          );
        if (!/^-----BEGIN (RSA |EC )?PRIVATE KEY-----/.test(key.trim()))
          return (invalid(res, "/private_key", "is not a private key in PEM form"), true);
        if (/MISMATCH/.test(key)) return (invalid(res, "/private_key", "does not match the certificate"), true);
        if (/EXPIRED/.test(cert)) return (invalid(res, "/certificate", "has ended"), true);
        if (list(clients, env).length >= 32)
          return (
            h.apiError(res, 409, "at most 32 client certificates in an environment", { code: "too_many_client_certs" }),
            true
          );
        const old = list(clients, env).findIndex((c) => c.name === b.name);
        if (old >= 0) list(clients, env).splice(old, 1);
        clientKeys.push(key);
        const c = addClient(env, {
          name: b.name,
          certificate: cert,
          days: /SOON/.test(cert) ? 5 : 365,
        });
        h.egress().refresh();
        return (h.sync(res, clientView(env, c, false)), true);
      }
      if (name && method === "GET") {
        const c = list(clients, env).find((x) => x.name === name);
        if (!c)
          return (
            h.apiError(res, 404, `no client certificate ${name}`, {
              code: "no_such_client_cert",
            }),
            true
          );
        return (h.sync(res, clientView(env, c, true)), true);
      }
      if (name && method === "DELETE") {
        calls.push({ method, path });
        if (!person()) return true;
        const c = list(clients, env).find((x) => x.name === name);
        if (!c)
          return (
            h.apiError(res, 404, `no client certificate ${name}`, {
              code: "no_such_client_cert",
            }),
            true
          );
        const v = clientView(env, c, false);
        if (v.rules.length && url?.searchParams.get("force") !== "true")
          return (
            h.apiError(res, 409, `rules name it: ${v.rules.map((r) => r.host).join(", ")}`, {
              code: "client_cert_in_use",
            }),
            true
          );
        clients.set(
          env,
          list(clients, env).filter((x) => x !== c),
        );
        h.egress().refresh();
        return (h.sync(res, {}), true);
      }
      return false;
    }
    if (rest[0] === "issued" && method === "GET") {
      if (!up()) return true;
      const kind = url?.searchParams.get("kind") ?? "";
      const limit = Number(url?.searchParams.get("limit") ?? 200);
      const name = url?.searchParams.get("name") ?? "";
      let l = [...list(issued, env)].reverse();
      if (kind) l = l.filter((e) => e.kind === kind);
      if (name) l = l.filter((e) => e.name === name);
      return (h.sync(res, { entries: l.slice(0, limit) }), true);
    }
    if (rest[0] === "requests" && rest.length === 1 && method === "GET") return (h.sync(res, requestsOf(env)), true);
    if (rest[0] === "requests" && rest[1] && method === "POST") {
      const b = await h.readBody(req);
      calls.push({ method, path, body: b });
      if (!person()) return true;
      if (!up()) return true;
      const r = list(requests, env).find((x) => x.id === rest[1]);
      if (!r) return (h.apiError(res, 404, "no such request", { code: "no_such_request" }), true);
      if (!b || !["trust", "dismiss"].includes(b.decision))
        return (invalid(res, "/decision", "must be trust or dismiss"), true);
      const extra = Object.keys(b).filter((k) => !["decision", "hosts"].includes(k));
      if (extra.length) return (invalid(res, `/${extra[0]}`, `unknown field "${extra[0]}"`), true);
      requests.set(
        env,
        list(requests, env).filter((x) => x !== r),
      );
      if (b.decision === "trust") {
        const hosts = b.hosts?.length ? b.hosts : [r.host];
        list(anchors, env).push({
          id: `a${++serial}`,
          subject: r.subject,
          fingerprint: r.fingerprint,
          not_after: r.not_after,
          hosts,
          certificate: r.certificate,
          note: `from a request: ${r.host}`,
          added_at: new Date().toISOString(),
          by: "person (web)",
        });
        line(env, {
          kind: "trust",
          name: hosts.join(", "),
          by: "person (web)",
          detail: `trusted ${r.subject}`,
        });
      }
      h.egress().refresh();
      return (h.sync(res, {}), true);
    }
    if (rest[0] === "trust" && rest[1] === "anchors" && method === "POST") {
      const b = await h.readBody(req);
      calls.push({ method, path, body: b });
      if (!person()) return true;
      if (!up()) return true;
      if (typeof b?.certificate !== "string" || !b.certificate.trim().startsWith("-----BEGIN CERTIFICATE-----"))
        return (invalid(res, "/certificate", "is not a certificate in PEM form"), true);
      if (/PRIVATE KEY/.test(b.certificate)) return (invalid(res, "/certificate", "is a private key"), true);
      if (!Array.isArray(b.hosts) || b.hosts.length < 1 || b.hosts.length > 16)
        return (invalid(res, "/hosts", "is a list of 1 to 16 names"), true);
      for (const [i, x] of b.hosts.entries())
        if (!isName(x)) return (invalid(res, `/hosts/${i}`, `${JSON.stringify(x)} is not a name, or *.name`), true);
      const a = {
        id: `a${++serial}`,
        subject: b.subject ?? "CN=Corp Internal Root CA,O=Corp",
        fingerprint: hex(serial + 11),
        not_after: ahead(300 * 86400),
        hosts: b.hosts,
        certificate: b.certificate,
        ...(b.note ? { note: b.note } : {}),
        added_at: new Date().toISOString(),
        by: "person (web)",
      };
      list(anchors, env).push(a);
      line(env, {
        kind: "trust",
        name: b.hosts.join(", "),
        by: "person (web)",
        detail: "added an authority",
      });
      h.egress().refresh();
      return (h.sync(res, a), true);
    }
    if (rest[0] === "trust" && rest[1] === "pins" && method === "POST") {
      const b = await h.readBody(req);
      calls.push({ method, path, body: b });
      if (!person()) return true;
      if (!up()) return true;
      if (!isName(b?.host)) return (invalid(res, "/host", "is not a name, or *.name"), true);
      if (!/^[0-9a-f]{64}$/.test(b?.spki_sha256 ?? ""))
        return (invalid(res, "/spki_sha256", "is 64 hexadecimal digits"), true);
      const x = {
        id: `p${++serial}`,
        host: b.host,
        spki_sha256: b.spki_sha256,
        ...(b.note ? { note: b.note } : {}),
        added_at: new Date().toISOString(),
        by: "person (web)",
      };
      list(pins, env).push(x);
      line(env, {
        kind: "trust",
        name: b.host,
        by: "person (web)",
        detail: "added a pin",
      });
      h.egress().refresh();
      return (h.sync(res, x), true);
    }
    if (rest[0] === "trust" && rest[1] && method === "DELETE") {
      calls.push({ method, path });
      if (!person()) return true;
      if (!up()) return true;
      const id = rest[1];
      const a = list(anchors, env).find((x) => x.id === id);
      const x = list(pins, env).find((y) => y.id === id);
      anchors.set(
        env,
        list(anchors, env).filter((y) => y.id !== id),
      );
      pins.set(
        env,
        list(pins, env).filter((y) => y.id !== id),
      );
      if (a || x)
        line(env, {
          kind: "trust",
          name: a ? a.hosts.join(", ") : x.host,
          by: "person (web)",
          detail: "removed",
        });
      h.egress().refresh();
      return (h.sync(res, {}), true);
    }
    return false;
  }

  async function control(req, res, url, body) {
    const p = url.pathname.replace("/__mock/certs", "");
    if (p === "/raise") return h.json(res, 200, { id: raise(body ?? {}) });
    if (p === "/issued") {
      for (const e of body?.entries ?? []) line(body.env ?? "shop", e);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/client") {
      const c = addClient(body?.env ?? "shop", body ?? {});
      h.egress().refresh();
      return h.json(res, 200, { name: c.name });
    }
    if (p === "/client-remove") {
      // Somebody else removes one (the command line, another window): no request of the page.
      clients.set(
        body?.env ?? "shop",
        list(clients, body?.env ?? "shop").filter((c) => c.name !== body?.name),
      );
      h.egress().refresh();
      return h.json(res, 200, { ok: true });
    }
    if (p === "/propose") {
      const env = body?.env ?? "shop";
      list(proposals, env).push({
        machine: body?.machine ?? "web",
        names: body?.names ?? [],
        state: "pending",
        ...(body?.problem ? { problem: body.problem } : {}),
      });
      h.egress().refresh();
      return h.json(res, 200, { ok: true });
    }
    if (p === "/internal") {
      const env = body?.env ?? "shop";
      const d = body?.days ?? 7;
      const sn = (0x2000 + ++serial).toString(16);
      const m = body?.machine ?? "web";
      list(internal, env).push({
        serial: sn,
        machine: m,
        names: body?.names ?? [ownOf(env, m) ?? m],
        client_auth: false,
        not_before: ago(3600),
        not_after: ahead(d * 86400),
        by: "agent",
        revoked: !!body?.revoked,
        ...(body?.revoked
          ? {
              revoked_at: ago(60),
              revoked_by: "person (web)",
              reason: "revoked by a person",
            }
          : {}),
      });
      h.egress().refresh();
      return h.json(res, 200, { serial: sn });
    }
    if (p === "/clientkeys") return h.json(res, 200, { keys: clientKeys });
    if (p === "/scenario") {
      Object.assign(cfg, body ?? {});
      return h.json(res, 200, { ok: true });
    }
    if (p === "/calls") return h.json(res, 200, { calls });
    return h.json(res, 404, { error: "no such control" });
  }

  reset();
  return {
    handle,
    control,
    reset,
    plugin,
    running,
    allRequests,
    requestsOf,
    hasClientCert,
    /** The environment CA's fingerprint (the egress mock says which one a machine holds). */
    envCAFingerprint: (env) => envCA(env).fingerprint,
  };
}
