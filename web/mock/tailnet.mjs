// What the daemon's Tailscale API is to the web UI (getTailnet, get/put/deleteTailnetAuthKey, get/enable/disableMachineTailnet),
// made up so that a test knows every state. A machine that is enabled is `pending` for a moment, then `up` (or what the scenario says).
//
// Scenarios, set with /__mock/tailnet/scenario {configured, connected, tailnet, problems, join, key_error}:
//   locked "on"|"off"    tailscale.enabled in the configuration file settles it: PUT /tailnet is refused with 409 tailnet_locked
//   service_error        why the daemon could not start the program's service (the overview has it)
//   switch_error         the next PUT /tailnet is refused: "insecure" (403)
//   configured false     the feature is off (`configured: false`, one problem that says how to turn it on); machine calls give 409 tailnet_off
//   connected false      the host program is away
//   join "error"         an enabled machine ends in `error` with a message about its environment's/the host's key, never the key
//   host_key true|false  the host-wide auth key is kept (a machine's switch needs a key to join with)
//   key_error            the next PUT /tailnet/auth-key is refused: "form" (400 naming auth_key), "insecure" (403), "many" (429)
//   funnel_asks [{environment, machine, public_port, machine_port}]   what Vagrantfiles ask for (held until a person allows it)
//   funnel_forbidden true  the daemon forbids Funnel (tailscale.funnel: forbid)
//   funnel_state "up"|"error"|"pending"  how an opened rule ends (error: the tailnet does not allow it)
// A Funnel rule opens only with the address typed as the daemon says it (400 naming /confirm_url otherwise).
// The key itself is never kept: only whether one is, and how long it was (`/__mock/tailnet/calls`), so that a test can say that it
// was sent, and look for it everywhere else.
export function createTailnet(h) {
  let cfg, members, keySet, calls, envKeys, defaults, rules, declined;
  const reset = () => {
    cfg = {
      configured: true,
      locked: "",
      service_error: "",
      switch_error: "",
      connected: true,
      tailnet: "tail1234.ts.net",
      problems: [],
      join: "up",
      key_error: "",
      funnel_asks: [],
      funnel_forbidden: false,
      funnel_state: "up",
    };
    rules = new Map();
    declined = new Set();
    members = new Map();
    keySet = false;
    calls = [];
    envKeys = new Map();
    defaults = new Map();
  };
  reset();
  const k = (e, m) => `${e}/${m}`;
  const label = (e, m) => `${m}-${e}`.toLowerCase().replace(/[^a-z0-9]/g, "-");
  let n = 4;

  function off(env, machine) {
    return {
      environment: env,
      machine,
      enabled: false,
      state: "off",
      incoming_only: false,
      dns: true,
      ssh: false,
      follow_recreate: false,
    };
  }
  function view(env, machine) {
    const m = members.get(k(env, machine));
    if (!m) return off(env, machine);
    const { timer: _timer, ...pub } = m;
    const fs = funnelRules(env, machine);
    if (fs.length) pub.funnel = fs;
    return pub;
  }
  const PUBLIC_PORTS = [443, 8443, 10000];
  const urlOf = (env, machine, port) => {
    const m = members.get(k(env, machine));
    if (!m?.assigned || !m.tailnet) return "";
    return `https://${m.assigned}.${m.tailnet}${port === 443 ? "" : `:${port}`}/`;
  };
  function funnelRules(env, machine) {
    return [...rules.values()]
      .filter((r) => r.environment === env && r.machine === machine)
      .sort((a, b) => a.public_port - b.public_port)
      .map(({ environment: _e, machine: _m, ...r }) => ({
        ...r,
        url: urlOf(env, machine, r.public_port) || undefined,
      }));
  }
  function funnelAsks() {
    return cfg.funnel_asks.map((a) => {
      const member = members.get(k(a.environment, a.machine));
      let state = "pending";
      if (cfg.funnel_forbidden) state = "forbidden";
      else if (declined.has(`${k(a.environment, a.machine)}/${a.public_port}`)) state = "declined";
      else if (!member?.enabled) state = "needs_member";
      const url = urlOf(a.environment, a.machine, a.public_port);
      return { ...a, state, ...(url ? { url } : {}) };
    });
  }
  const NOTICE =
    "Anyone on the internet can reach this service. Nothing on this computer or in the tailnet's rules asks them who they are.";
  function problems() {
    if (!cfg.configured)
      return [
        cfg.locked === "off"
          ? "Tailscale is turned off by `tailscale: {enabled: false}` in /etc/wei/config.yaml: remove that line to turn it on."
          : "Tailscale is turned off: turn it on with `wei tailnet on`, or with the switch on the Tailnet page of the web UI.",
      ];
    const ps = [...cfg.problems];
    if (cfg.service_error) ps.push(`The host program's service could not be started: ${cfg.service_error}`);
    if (!cfg.connected) ps.push("The host program is not running: systemctl enable --now wei-tailscale.");
    else if (!keySet && !envKeys.size) ps.push("No auth key is kept: set one, so that machines can join.");
    return ps;
  }
  const envKeyView = (env) => {
    const k = envKeys.get(env);
    const tn = [...members.values()].some((m) => m.environment === env && m.tailnet) ? cfg.tailnet : undefined;
    return {
      environment: env,
      auth_key_set: !!k,
      held: !!k,
      ...(k ? { ephemeral: k.ephemeral, set_at: k.set_at } : {}),
      ...(tn ? { tailnet: tn } : {}),
    };
  };
  function overview() {
    const o = {
      configured: cfg.configured,
      auth_key_set: keySet,
      program: cfg.connected ? { connected: true, last_seen: new Date().toISOString() } : { connected: false },
      problems: problems(),
      machines: [...members.values()]
        .map((m) => view(m.environment, m.machine))
        .sort((a, b) => (a.environment + a.machine).localeCompare(b.environment + b.machine)),
      environment_keys: [...envKeys.keys()].sort().map(envKeyView),
      environment_defaults: [...defaults.keys()]
        .sort()
        .map((e) => ({ environment: e, settings: defaults.get(e).settings, set_at: defaults.get(e).set_at })),
    };
    if (cfg.configured && cfg.funnel_asks.length) o.funnel_requests = funnelAsks();
    if (cfg.configured && cfg.funnel_forbidden) o.funnel_forbidden = true;
    if (cfg.locked) o.locked = cfg.locked;
    if (cfg.configured && cfg.service_error) o.service_error = cfg.service_error;
    if (cfg.connected && members.size && cfg.configured) o.tailnet = cfg.tailnet;
    return o;
  }
  const push = () => h.broadcast({ kind: "tailnet", tailnet: overview() });

  /** What the stream says when it opens. */
  const first = () => ({ kind: "tailnet", tailnet: overview() });

  function settle(m) {
    m.timer = setTimeout(() => {
      m.timer = undefined;
      if (!members.has(k(m.environment, m.machine))) return;
      if (cfg.join === "error") {
        m.state = "error";
        m.message =
          m.key === "environment"
            ? `The auth key of environment ${m.environment} was not accepted or has expired: make a new one in the admin console and set it again.`
            : "The host-wide auth key was not accepted or has expired: make a new one in the admin console and set it again.";
      } else {
        m.state = "up";
        m.assigned = m.node;
        m.tailnet = cfg.tailnet;
        m.key = m.key ?? "host";
        m.ip4 = `100.64.0.${n++}`;
        m.ip6 = `fd7a:115c:a1e0::${n.toString(16)}`;
        m.dns_status = m.dns ? "systemd-resolved" : "none";
        delete m.message;
      }
      push();
    }, 250);
    m.timer.unref?.();
  }

  async function handle(req, res, path, method) {
    if (path === "/tailnet" && method === "GET") {
      h.sync(res, overview());
      return true;
    }
    if (path === "/tailnet" && method === "PUT") {
      const b = await h.readBody(req);
      calls.push({ method, switch: !!b?.enabled });
      const why = cfg.switch_error;
      cfg.switch_error = "";
      if (why === "insecure") {
        h.apiError(
          res,
          403,
          "The feature is not turned on or off over plain http at an address that is not loopback.",
          { code: "insecure_origin" },
        );
        return true;
      }
      if (cfg.locked) {
        h.apiError(res, 409, `tailscale.enabled in /etc/wei/config.yaml settles this (it is "${cfg.locked}")`, {
          code: "tailnet_locked",
        });
        return true;
      }
      cfg.configured = !!b?.enabled;
      if (!cfg.configured) {
        rules.clear(); // Funnel does not outlive the feature
        cfg.connected = false;
        for (const m of members.values()) if (m.timer) clearTimeout(m.timer);
      } else cfg.connected = true;
      push();
      h.sync(res, overview());
      return true;
    }
    if (path === "/tailnet/auth-key") {
      if (!cfg.configured) {
        h.apiError(res, 409, "Tailscale is not turned on.", { code: "tailnet_off" });
        return true;
      }
      if (method === "GET") {
        h.sync(res, { auth_key_set: keySet });
        return true;
      }
      if (method === "PUT") {
        const b = await h.readBody(req);
        const key = typeof b?.auth_key === "string" ? b.auth_key : "";
        calls.push({ method, keyLength: key.length });
        const why = cfg.key_error;
        cfg.key_error = "";
        if (why === "insecure") {
          h.apiError(
            res,
            403,
            "A key is not taken over plain http at an address that is not this computer's. Use https, or the CLI.",
            { code: "insecure_origin" },
          );
          return true;
        }
        if (why === "many") {
          h.apiError(res, 429, "Too many attempts: wait a minute.", { code: "too_many_attempts" });
          return true;
        }
        if (why === "form" || !/^tskey-auth-[A-Za-z0-9]+-[A-Za-z0-9]+$/.test(key)) {
          h.apiError(res, 400, "That is not an auth key of the form tskey-auth-...", {
            fields: [{ pointer: "/auth_key", reason: "is not an auth key (tskey-auth-...)" }],
          });
          return true;
        }
        keySet = true;
        push();
        h.sync(res, { auth_key_set: true });
        return true;
      }
      if (method === "DELETE") {
        calls.push({ method });
        keySet = false;
        push();
        h.sync(res, { auth_key_set: false });
        return true;
      }
      return false;
    }
    const ek = /^\/environments\/([^/]+)\/tailnet\/auth-key$/.exec(path);
    if (ek) {
      const env = decodeURIComponent(ek[1]);
      if (!h.envByName(env)) {
        h.apiError(res, 404, "That environment doesn't exist.");
        return true;
      }
      if (!cfg.configured) {
        h.apiError(res, 409, "Tailscale is not turned on.", { code: "tailnet_off" });
        return true;
      }
      if (method === "GET") {
        h.sync(res, envKeyView(env));
        return true;
      }
      if (method === "PUT") {
        const b = await h.readBody(req);
        const key = typeof b?.auth_key === "string" ? b.auth_key : "";
        calls.push({ method, env, keyLength: key.length, ephemeral: !!b?.ephemeral });
        const why = cfg.key_error;
        cfg.key_error = "";
        if (why === "insecure") {
          h.apiError(
            res,
            403,
            "A key is not taken over plain http at an address that is not this computer's. Use https, or the CLI.",
            { code: "insecure_origin" },
          );
          return true;
        }
        if (why === "many") {
          h.apiError(res, 429, "Too many attempts: wait a minute.", { code: "too_many_attempts" });
          return true;
        }
        if (!cfg.connected || why === "away") {
          h.apiError(
            res,
            503,
            "The host program is not running or does not answer, and it is the one that keeps the key: start its service and try again; nothing was kept.",
            { code: "program_away" },
          );
          return true;
        }
        if (why === "form" || !/^tskey-auth-[A-Za-z0-9]+-[A-Za-z0-9]+$/.test(key)) {
          h.apiError(res, 400, "That is not an auth key of the form tskey-auth-...", {
            fields: [{ pointer: "/auth_key", reason: "is not an auth key (tskey-auth-...)" }],
          });
          return true;
        }
        envKeys.set(env, { ephemeral: !!b?.ephemeral, set_at: new Date().toISOString() });
        push();
        h.sync(res, envKeyView(env));
        return true;
      }
      if (method === "DELETE") {
        calls.push({ method, env });
        envKeys.delete(env);
        push();
        h.sync(res, envKeyView(env));
        return true;
      }
      return false;
    }
    const bulk = /^\/environments\/([^/]+)\/tailnet\/(members|default)$/.exec(path);
    if (bulk) {
      const env = decodeURIComponent(bulk[1]);
      const e = h.envByName(env);
      if (!e) {
        h.apiError(res, 404, "That environment doesn't exist.");
        return true;
      }
      if (!cfg.configured) {
        h.apiError(res, 409, "Tailscale is not turned on.", { code: "tailnet_off" });
        return true;
      }
      if (bulk[2] === "default" && method === "DELETE") {
        calls.push({ method, env, default: true });
        defaults.delete(env);
        push();
        h.sync(res, {});
        return true;
      }
      if (bulk[2] === "members" && method === "PUT") {
        const b = await h.readBody(req);
        calls.push({ method, env, bulk: true, body: b });
        const st = b?.settings ?? {};
        const settings = {
          incoming_only: !!st.incoming_only,
          dns: st.dns !== false,
          ssh: !!st.ssh,
          follow_recreate: !!st.follow_recreate,
        };
        const results = [];
        for (const mach of e.machines) {
          if (mach.state === "not_created") {
            results.push({
              machine: mach.name,
              ok: false,
              error: {
                code: "machine_not_created",
                message: `machine "${mach.name}" of environment "${env}" has not been made yet; run \`up\` first`,
              },
            });
            continue;
          }
          const old = members.get(k(env, mach.name));
          if (old?.timer) clearTimeout(old.timer);
          const rec = {
            key: old?.key ?? (envKeys.has(env) ? "environment" : "host"),
            tailnet: old?.tailnet,
            environment: env,
            machine: mach.name,
            enabled: true,
            state: "pending",
            node: old?.node ?? label(env, mach.name),
            ...settings,
          };
          if (old?.assigned) {
            rec.assigned = old.assigned;
            rec.ip4 = old.ip4;
            rec.ip6 = old.ip6;
            rec.state = old.state;
          }
          members.set(k(env, mach.name), rec);
          if (rec.state === "pending") settle(rec);
          results.push({ machine: mach.name, ok: true, member: view(env, mach.name) });
        }
        const out = { environment: env, results };
        if (b?.include_future) {
          defaults.set(env, { settings, set_at: new Date().toISOString() });
          out.default = { environment: env, settings, set_at: defaults.get(env).set_at };
        } else defaults.delete(env);
        push();
        h.sync(res, out);
        return true;
      }
      if (bulk[2] === "members" && method === "DELETE") {
        calls.push({ method, env, bulk: true });
        const results = [];
        for (const [key, old] of members) {
          if (old.environment !== env) continue;
          if (old.timer) clearTimeout(old.timer);
          members.delete(key);
          results.push({ machine: old.machine, ok: true });
        }
        defaults.delete(env);
        push();
        h.sync(res, { environment: env, results });
        return true;
      }
      return false;
    }
    const fm = /^\/environments\/([^/]+)\/machines\/([^/]+)\/tailnet\/funnel\/([^/]+)(\/decline)?$/.exec(path);
    if (fm) return funnel(req, res, method, decodeURIComponent(fm[1]), decodeURIComponent(fm[2]), fm[3], !!fm[4]);
    const m = /^\/environments\/([^/]+)\/machines\/([^/]+)\/tailnet$/.exec(path);
    if (!m) return false;
    const [env, name] = [decodeURIComponent(m[1]), decodeURIComponent(m[2])];
    const mach = h.envByName(env)?.machines.find((x) => x.name === name);
    if (!mach) {
      h.apiError(res, 404, "That machine doesn't exist.");
      return true;
    }
    if (method === "GET") {
      h.sync(res, view(env, name));
      return true;
    }
    if (method === "PUT") {
      const b = await h.readBody(req);
      calls.push({ method, env, machine: name, body: b });
      if (!cfg.configured) {
        h.apiError(res, 409, "Tailscale is not turned on.", { code: "tailnet_off" });
        return true;
      }
      if (mach.state === "not_created") {
        h.apiError(res, 409, "The machine has not been made yet.", { code: "machine_not_created" });
        return true;
      }
      const old = members.get(k(env, name));
      if (old?.timer) clearTimeout(old.timer);
      const rec = {
        key: old?.key ?? (envKeys.has(env) ? "environment" : "host"),
        tailnet: old?.tailnet,
        environment: env,
        machine: name,
        enabled: true,
        state: "pending",
        node: old?.node ?? label(env, name),
        incoming_only: !!b.incoming_only,
        dns: b.dns !== false,
        ssh: !!b.ssh,
        follow_recreate: !!b.follow_recreate,
      };
      if (old?.assigned) {
        rec.assigned = old.assigned;
        rec.ip4 = old.ip4;
        rec.ip6 = old.ip6;
        rec.state = old.state;
      }
      members.set(k(env, name), rec);
      if (rec.state === "pending") settle(rec);
      push();
      h.sync(res, view(env, name));
      return true;
    }
    if (method === "DELETE") {
      calls.push({ method, env, machine: name });
      const old = members.get(k(env, name));
      if (old?.timer) clearTimeout(old.timer);
      members.delete(k(env, name));
      for (const key of rules.keys()) if (key.startsWith(`${k(env, name)}/`)) rules.delete(key);
      push();
      h.sync(res, {});
      return true;
    }
    return false;
  }

  /** GET/PUT/DELETE .../tailnet/funnel/{public_port} and POST .../decline. */
  async function funnel(req, res, method, env, name, portText, isDecline) {
    const port = Number(portText);
    if (!PUBLIC_PORTS.includes(port) || String(port) !== portText) {
      h.apiError(res, 400, "public_port is not a port that Funnel serves (443, 8443 or 10000)", {
        fields: [{ pointer: "/public_port", reason: "must be 443, 8443 or 10000" }],
      });
      return true;
    }
    const mach = h.envByName(env)?.machines.find((x) => x.name === name);
    if (!mach) {
      h.apiError(res, 404, "That machine doesn't exist.");
      return true;
    }
    const key = `${k(env, name)}/${port}`;
    const off = () => {
      h.apiError(res, 409, "Tailscale is not turned on.", { code: "tailnet_off" });
      return true;
    };
    if (method === "GET") {
      const out = { environment: env, machine: name, public_port: port, notice: NOTICE };
      const url = cfg.configured ? urlOf(env, name, port) : "";
      if (url) out.url = url;
      if (rules.has(key)) out.rule = funnelRules(env, name).find((r) => r.public_port === port);
      else {
        const ask = funnelAsks().find((a) => a.environment === env && a.machine === name && a.public_port === port);
        if (ask) out.ask = ask;
      }
      h.sync(res, out);
      return true;
    }
    if (method === "DELETE") {
      calls.push({ method, funnel: true, env, machine: name, public_port: port });
      rules.delete(key);
      push();
      h.sync(res, {});
      return true;
    }
    if (!cfg.configured) return off();
    if (isDecline && method === "POST") {
      calls.push({ method, funnel: "decline", env, machine: name, public_port: port });
      if (!funnelAsks().some((a) => a.environment === env && a.machine === name && a.public_port === port)) {
        h.apiError(res, 404, "The machine's Vagrantfile asks for nothing on that public port.");
        return true;
      }
      declined.add(key);
      push();
      h.sync(res, {});
      return true;
    }
    if (method !== "PUT") return false;
    const b = await h.readBody(req);
    calls.push({ method, funnel: true, env, machine: name, public_port: port, body: b });
    if (cfg.funnel_forbidden) {
      h.apiError(res, 409, "This daemon does not allow Funnel (tailscale.funnel: forbid).", {
        code: "funnel_forbidden",
      });
      return true;
    }
    const member = members.get(k(env, name));
    if (!member?.enabled) {
      h.apiError(res, 400, "The machine is not a member of the tailnet.", {
        fields: [{ pointer: "/tailnet", reason: "the machine is not a member of the tailnet" }],
      });
      return true;
    }
    const url = urlOf(env, name, port);
    if (!url) {
      h.apiError(res, 409, "The public address is not known yet: the machine's device is not up.", {
        code: "funnel_address_unknown",
      });
      return true;
    }
    const mp = Number(b?.machine_port);
    if (!Number.isInteger(mp) || mp < 1 || mp > 65535) {
      h.apiError(res, 400, "machine_port is needed", {
        fields: [{ pointer: "/machine_port", reason: "must be a port from 1 to 65535" }],
      });
      return true;
    }
    const norm = (x) =>
      String(x ?? "")
        .trim()
        .toLowerCase()
        .replace(/\/$/, "");
    if (!norm(b?.confirm_url) || norm(b.confirm_url) !== norm(url)) {
      h.apiError(res, 400, "confirm_url is not the public address", {
        fields: [{ pointer: "/confirm_url", reason: `must be the public address, ${url}` }],
      });
      return true;
    }
    const ask = funnelAsks().find((a) => a.environment === env && a.machine === name && a.public_port === port);
    rules.set(key, {
      environment: env,
      machine: name,
      public_port: port,
      machine_port: mp,
      state: "pending",
      source: ask && ask.machine_port === mp ? "vagrantfile" : "person",
      opened_at: new Date().toISOString(),
      opened_by: "web",
    });
    const rule = rules.get(key);
    const timer = setTimeout(() => {
      if (rules.get(key) !== rule) return;
      rule.state = cfg.funnel_state;
      if (rule.state === "error")
        rule.message = 'Funnel not available; "funnel" node attribute not set. The tailnet\'s owner must allow it.';
      push();
    }, 250);
    timer.unref?.();
    push();
    h.sync(
      res,
      funnelRules(env, name).find((r) => r.public_port === port),
    );
    return true;
  }

  async function control(req, res, url, body) {
    if (url.pathname === "/__mock/tailnet/scenario") {
      const { host_key, ...rest } = body ?? {};
      if (typeof host_key === "boolean") keySet = host_key;
      Object.assign(cfg, rest);
      push();
      return h.json(res, 200, { ok: true });
    }
    if (url.pathname === "/__mock/tailnet/calls") return h.json(res, 200, { calls });
    return h.json(res, 404, { error: "no such control" });
  }

  return { handle, control, reset, first };
}
