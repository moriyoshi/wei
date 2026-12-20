// What the daemon's box catalog is to the web UI (api/openapi.yaml, `GET /box-catalog`, `GET /box-catalog/problems` and the `catalog` source of
// `POST /boxes/:create`), made up: the entries of docs/catalog.md with their versions, what each build may reach and what each asks for, a team
// entry from the administrator's directory, and the entries that directory had to leave out.
//
// Nothing is built to begin with (the Boxes page's own list stays the three boxes the other tests count); a test builds through the API, or
// the docs scene starts from a few built ones (`reset("docs")`).
//
// Controls (not part of the contract):
//   POST /__mock/catalog/scenario {no_egress, busy, problems, problems_fail, outdated}
//        no_egress: a build is refused with 501, as a daemon with no egress feature does; busy: a build is refused with 409;
//        problems: the list `GET /box-catalog/problems` answers; problems_fail: a status that route answers with instead (an older daemon has
//        no route: 404); outdated: [{box, version, type, reason}] marks built boxes as built from another recipe
//   GET  /__mock/catalog/calls     what was asked of the build route, in order
//   The server's own config (`/__mock/config`) has `catalog_stage_ms` (how long a stage takes) and `catalog_fail_stage` (a stage that fails).
import { createHash, randomBytes } from "node:crypto";

const ago = (s) => new Date(Date.now() - s * 1000).toISOString();

/** A parameter as `GET /box-catalog` and `GET /boxes` give it: what the entry declares, with the defaults the contract fills in. */
const param = (name, o = {}) => ({
  name,
  when: "machine",
  required: false,
  max_length: 256,
  secret: false,
  multiline: false,
  apply: "refuse",
  ...o,
});
/** The service's own, reserved and secret: a person gives a fixed one in the Vagrantfile, and the web UI never asks for it. */
const PASSWORD = param("password", {
  title: "Password",
  description:
    "A fixed password for development. Left out, the daemon makes one and keeps it in the credentials volume.",
  pattern: "^[A-Za-z0-9._~-]{8,128}$",
  max_length: 128,
  secret: true,
});
const IDENT = "^[a-z][a-z0-9_]{0,30}$";
const KEY = "^[A-Za-z0-9]{3,32}$";

const DEBIAN = "deb.debian.org:80,443";
const GITHUB = ["github.com:443", "release-assets.githubusercontent.com:443"];

const ENTRIES = [
  {
    name: "base",
    box: "wei/base",
    title: "Debian with an SSH server",
    description:
      "Debian 13 with OpenSSH's server installed and enabled, and nothing else. A machine made from it has an SSH server from its first start, so `wei ssh` and `wei ssh-config` work with no provisioner.",
    licence: "Debian packages, each under its own free-software licence (see /usr/share/doc/*/copyright in the box)",
    upstream: "https://www.debian.org/",
    origin: "built-in",
    types: ["container", "vm"],
    arch: ["amd64", "arm64"],
    egress: [DEBIAN],
    versions: [{ version: "13", default: true }],
  },
  {
    name: "postgres",
    box: "wei/postgres",
    title: "PostgreSQL",
    description:
      "A PostgreSQL server from the project's own package repository (apt.postgresql.org), installed and not started. At the machine's first start it makes the cluster, a database and a user whose password is made by the daemon and kept in the machine's credentials volume.",
    licence: "PostgreSQL License for the server; Debian packages under their own free-software licences",
    upstream: "https://www.postgresql.org/",
    origin: "built-in",
    types: ["container"],
    arch: ["amd64", "arm64"],
    egress: [DEBIAN, "apt.postgresql.org:443", "www.postgresql.org:443"],
    versions: ["19", "18", "17", "16", "15"].map((version) => ({ version, default: version === "17" })),
    parameters: [
      PASSWORD,
      param("database", { title: "Database", description: "The database to make.", default: "app", pattern: IDENT }),
      param("user", { title: "User", description: "The user to make.", default: "app", pattern: IDENT }),
    ],
    service: {
      ports: [{ name: "postgres", port: 5432 }],
      credentials_volume: "{{machine}}-credentials",
      credentials_keys: ["user", "password", "database", "host", "port", "url"],
      connection: "postgres://{{user}}@{{host}}:{{port}}/{{database}}",
    },
  },
  {
    name: "mariadb",
    box: "wei/mariadb",
    title: "MariaDB",
    description:
      "MariaDB 11.8 from Debian 13's packages, installed and not started, with its first boot making the database and the user.",
    licence: "GPL-2.0 for the server; Debian packages under their own free-software licences",
    upstream: "https://mariadb.org/",
    origin: "built-in",
    types: ["container"],
    arch: ["amd64", "arm64"],
    egress: [DEBIAN],
    versions: [{ version: "11.8", default: true }],
    parameters: [
      PASSWORD,
      param("database", { title: "Database", description: "The database to make.", default: "app", pattern: IDENT }),
    ],
    service: {
      ports: [{ name: "mysql", port: 3306 }],
      credentials_volume: "{{machine}}-credentials",
      credentials_keys: ["user", "password", "database", "host", "port", "url"],
      connection: "mysql://{{user}}@{{host}}:{{port}}/{{database}}",
    },
  },
  {
    name: "valkey",
    box: "wei/valkey",
    title: "Valkey",
    description: "Valkey 8.1 from Debian 13's packages, a key-value store that speaks the Redis protocol.",
    licence: "BSD-3-Clause for Valkey; Debian packages under their own free-software licences",
    upstream: "https://valkey.io/",
    origin: "built-in",
    types: ["container"],
    arch: ["amd64", "arm64"],
    egress: [DEBIAN],
    versions: [{ version: "8.1", default: true }],
    parameters: [PASSWORD],
    service: {
      ports: [{ name: "valkey", port: 6379 }],
      credentials_volume: "{{machine}}-credentials",
      credentials_keys: ["password", "host", "port", "url"],
      connection: "redis://{{host}}:{{port}}/0",
    },
  },
  {
    name: "nats",
    box: "wei/nats",
    title: "NATS",
    description: "A NATS server with JetStream, from the project's release binary pinned with its published SHA-256.",
    licence: "Apache License 2.0",
    upstream: "https://nats.io/",
    origin: "built-in",
    types: ["container"],
    arch: ["amd64", "arm64"],
    egress: GITHUB,
    versions: [{ version: "2.15.4", default: true }],
    parameters: [
      PASSWORD,
      param("user", { title: "User", description: "The user to make.", default: "app", pattern: IDENT }),
    ],
    service: {
      ports: [{ name: "client", port: 4222 }],
      credentials_volume: "{{machine}}-credentials",
      credentials_keys: ["user", "password", "host", "port", "url"],
      connection: "nats://{{user}}@{{host}}:{{port}}",
    },
  },
  {
    name: "rustfs",
    box: "wei/rustfs",
    title: "RustFS",
    description: "A single-node RustFS server (an S3-compatible object store) from the project's release binary.",
    licence: "Apache License 2.0 for RustFS; Debian packages under their own free-software licences",
    upstream: "https://rustfs.com/",
    preview: true,
    origin: "built-in",
    types: ["container"],
    arch: ["amd64", "arm64"],
    egress: [DEBIAN, ...GITHUB],
    versions: [{ version: "1.1.0", default: true }],
    parameters: [
      PASSWORD,
      param("access_key", { title: "Access key", description: "The access key.", default: "app", pattern: KEY }),
    ],
    service: {
      ports: [
        { name: "s3", port: 9000 },
        { name: "console", port: 9001 },
      ],
      credentials_volume: "{{machine}}-credentials",
      credentials_keys: ["access_key", "secret_key", "endpoint", "host", "port", "region", "url"],
      connection: "http://{{host}}:{{port}}",
    },
  },
  {
    name: "seaweedfs",
    box: "wei/seaweedfs",
    title: "SeaweedFS",
    description:
      "SeaweedFS as one node (master, volume server, filer and S3 gateway), with only the S3 port on the network.",
    licence: "Apache License 2.0",
    upstream: "https://seaweedfs.com/",
    origin: "built-in",
    types: ["container"],
    arch: ["amd64", "arm64"],
    egress: GITHUB,
    versions: [{ version: "4.59", default: true }],
    parameters: [
      PASSWORD,
      param("access_key", { title: "Access key", description: "The access key.", default: "app", pattern: KEY }),
    ],
    service: {
      ports: [{ name: "s3", port: 8333 }],
      credentials_volume: "{{machine}}-credentials",
      credentials_keys: ["access_key", "secret_key", "endpoint", "host", "port", "region", "url"],
      connection: "http://{{host}}:{{port}}",
    },
  },
  {
    name: "k3s",
    box: "wei/k3s",
    title: "k3s (Kubernetes)",
    description:
      "A one-node Kubernetes cluster (k3s) from the project's release binary, in an unprivileged container with nesting. A machine that is a member of its credentials volume can run kubectl against it.",
    licence:
      "Apache License 2.0 for k3s, and for the Kubernetes and the other components inside it under their own licences",
    upstream: "https://k3s.io/",
    origin: "built-in",
    types: ["container"],
    arch: ["amd64", "arm64"],
    egress: GITHUB,
    grants: ["nesting"],
    versions: [{ version: "1.37.4", default: true }],
    parameters: [
      PASSWORD,
      param("kubeconfig_mode", {
        title: "Kubeconfig mode",
        description: "The file mode of the kubeconfig k3s writes.",
        default: "0600",
        pattern: "^0?[46][04][04]$",
      }),
      param("kubeconfig_group", {
        title: "Kubeconfig group",
        description: "The group that owns the kubeconfig.",
        default: "root",
        pattern: "^[a-z_][a-z0-9_-]{0,31}$",
      }),
    ],
    service: {
      ports: [{ name: "api", port: 6443 }],
      credentials_volume: "{{machine}}-credentials",
      credentials_keys: ["token", "server", "kubeconfig", "password"],
      connection: "https://{{host}}:{{port}}",
    },
  },
  {
    // The image of a plugin: built for the plugin's container by the daemon, and never offered for a machine.
    name: "gossip-image",
    box: "wei/gossip-image",
    title: "Image of the Gossip plugin",
    description:
      "Debian 13 with Git, the account the plugin's program runs as, and the units that wait for a network switched off.",
    licence: "Debian packages, each under its own free-software licence",
    upstream: "https://www.debian.org/",
    plugin_image: "gossip",
    origin: "built-in",
    types: ["container"],
    arch: ["amd64", "arm64"],
    egress: [DEBIAN],
    versions: [{ version: "13", default: true }],
  },
  {
    // An entry of the administrator's directory: its name is catalog/NAME, and where it was read from is its origin.
    name: "catalog/shop",
    box: "catalog/shop",
    title: "The shop's base image",
    description: "Debian 13 with the shop's build tools, made by the team.",
    licence: "Debian packages, each under its own free-software licence",
    upstream: "https://example.com/shop-image",
    origin: "/etc/wei/catalogs",
    types: ["container", "vm"],
    arch: ["amd64"],
    egress: [DEBIAN, "packages.example.com:443"],
    versions: [
      { version: "2", default: true },
      { version: "1", default: false },
    ],
  },
  {
    // A service of the administrator's with the three kinds of parameter: a required line, an optional one with a default, and one of several
    // lines. `hostile` (a scenario control) puts markup, direction marks and very long words in what the author wrote.
    name: "catalog/licensed",
    box: "catalog/licensed",
    title: "The licensed database",
    description: "A database that will not start without a licence key. Made by the team.",
    licence: "Proprietary: the team's licence",
    upstream: "https://example.com/licensed-db",
    origin: "/etc/wei/catalogs",
    types: ["container"],
    arch: ["amd64", "arm64"],
    egress: [DEBIAN],
    versions: [{ version: "3", default: true }],
    parameters: [
      PASSWORD,
      param("license_key", {
        title: "Licence key",
        description: "The key from your licence e-mail, four groups of four letters.",
        required: true,
        pattern: "^[A-Z]{4}(-[A-Z]{4}){3}$",
        max_length: 19,
      }),
      param("team", {
        title: "Team",
        description: "The team the database is charged to.",
        default: "platform",
        pattern: "^[a-z][a-z0-9-]{0,30}$",
      }),
      param("ca_bundle", {
        title: "CA certificates",
        description: "Certificates to trust, in PEM, one after the other.",
        default: "",
        pattern: "^(?:[\\s\\S]*)$",
        max_length: 4096,
        multiline: true,
      }),
    ],
    service: {
      ports: [{ name: "sql", port: 5433 }],
      credentials_volume: "{{machine}}-credentials",
      credentials_keys: ["password", "host", "port", "url"],
      connection: "licensed://{{host}}:{{port}}",
    },
  },
];

/** The words of the `catalog/licensed` parameters when a scenario asks for the hostile ones: markup, a direction mark, a very long word. */
const HOSTILE_WORD = "Unbreakable".repeat(24);
const hostileParameters = (list) =>
  list.map((x, i) =>
    x.secret
      ? x
      : {
          ...x,
          title: i === 1 ? `<img src=x onerror="window.__pwned=1"> ${HOSTILE_WORD}` : `\u202eevil ${x.title}`,
          description: `<script>window.__pwned=1</script> ${HOSTILE_WORD}\u202e ${"and a very long sentence about the parameter. ".repeat(6)}`,
          ...(x.default ? { default: `<b>${HOSTILE_WORD}</b>` } : {}),
        },
  );

const PROBLEMS = [
  {
    origin: "/etc/wei/catalogs",
    path: "typo.yaml",
    entry: "typo",
    pointer: "/egres",
    reason:
      "unknown field (known: arch, base, build, description, egress, grants, licence, name, title, types, upstream, versions)",
  },
  {
    origin: "/etc/wei/catalogs",
    path: "rust-tools/entry.yaml",
    entry: "rust-tools",
    pointer: "/egress/0",
    reason: '"crates.io" has no port: write crates.io:443',
  },
];

const hash = (...parts) => createHash("sha256").update(parts.join("\0")).digest("hex");
const recipe = (e, version, type) => hash(e.box, version, type, ...e.egress);
const matches = (b, e, version, type) => b.name === e.box && b.version === version && b.type === type;

/**
 * What the daemon says of the answers for a machine's parameters (`MachineSpec.parameters`, `BoxLaunch.parameters`): a name the box does not
 * declare, a required one with no answer, a value that is too long, has a control character or does not match. `bad(pointer, reason)` takes
 * each, with the pointer the launch uses (`/parameters/NAME`). A value is never repeated.
 */
function checkParameters(declared, given, bad) {
  const list = declared ?? [];
  if (given !== undefined && (given === null || typeof given !== "object" || Array.isArray(given)))
    return bad("/parameters", "must be a map of names to texts");
  const have = given ?? {};
  for (const name of Object.keys(have)) {
    const x = list.find((d) => d.name === name);
    if (!x) {
      bad(
        `/parameters/${name}`,
        `the box has no parameter "${name}" (it has: ${list.map((d) => d.name).join(", ") || "none"})`,
      );
      continue;
    }
    const v = have[name];
    const max = x.max_length || 256;
    if (typeof v !== "string") bad(`/parameters/${name}`, "must be a text");
    else if ([...v].length > max) bad(`/parameters/${name}`, `the value is longer than ${max} characters`);
    else if (x.multiline ? /[\u0000-\u0008\u000b-\u001f\u007f]/.test(v) : /[\u0000-\u001f\u007f]/.test(v))
      bad(`/parameters/${name}`, "the value has a control character");
    else if (x.pattern && !new RegExp(x.pattern).test(v))
      bad(`/parameters/${name}`, `the value does not match ${x.pattern}`);
  }
  for (const x of list)
    if (x.required && have[x.name] === undefined)
      bad(`/parameters/${x.name}`, "required: no answer is given, and this parameter has no default");
}

export function createCatalog(h) {
  let cfg, calls, entries;
  const reset = (scenario = "default") => {
    cfg = { no_egress: false, busy: false, problems: PROBLEMS, problems_fail: 0, outdated: [], hostile: false };
    calls = [];
    entries = ENTRIES;
    if (scenario === "docs") {
      // A catalog that looks used: the base box and PostgreSQL 17 are built, and the other PostgreSQL's recipe moved on.
      const add = (e, version, type, ageDays) =>
        h.state().boxes.push(boxOf(e, version, type, ago(86400 * ageDays), 612_000_000));
      add(find("base"), "13", "container", 6);
      add(find("postgres"), "17", "container", 3);
      add(find("postgres"), "16", "container", 20);
      cfg.outdated = [
        { box: "wei/postgres", version: "16", type: "container", reason: "its recipe has changed since it was built" },
      ];
    }
  };
  const find = (name) => entries.find((e) => e.name === name);
  const paramsOf = (e) => (cfg.hostile && e.parameters ? hostileParameters(e.parameters) : e.parameters);
  const boxOf = (e, version, type, addedAt, size = 480_000_000) => {
    const id = randomBytes(32).toString("hex");
    return {
      id,
      name: e.box,
      type,
      version,
      description: e.title,
      size_bytes: size,
      added_at: addedAt ?? new Date().toISOString(),
      catalog: { entry: e.name, recipe_hash: recipe(e, version, type) },
      ...(e.parameters ? { parameters: paramsOf(e) } : {}),
    };
  };
  const view = (e) => {
    const { origin, ...rest } = e;
    if (e.parameters) rest.parameters = paramsOf(e);
    const boxes = [];
    for (const v of e.versions)
      for (const type of e.types) {
        const b = h.state().boxes.find((x) => matches(x, e, v.version, type));
        const now = recipe(e, v.version, type);
        const mark = cfg.outdated.find((o) => o.box === e.box && o.version === v.version && o.type === type);
        boxes.push({
          version: v.version,
          type,
          built: !!b,
          ...(b ? { box_id: b.id, built_recipe_hash: mark ? hash("old", now) : now, built_at: b.added_at } : {}),
          recipe_hash: now,
          outdated: !!b && !!mark,
          ...(mark ? { reason: mark.reason } : {}),
        });
      }
    return { ...rest, origin, supported: true, boxes };
  };

  async function handle(req, res, path, method) {
    if (path === "/box-catalog" && method === "GET") return (h.sync(res, entries.map(view)), true);
    if (path === "/box-catalog/problems" && method === "GET") {
      if (cfg.problems_fail) return (h.apiError(res, cfg.problems_fail, "No such endpoint."), true);
      return (h.sync(res, cfg.problems), true);
    }
    return false;
  }

  /** `POST /boxes/:create` with a `catalog` source: the daemon's checks, then an operation with its stages. */
  async function build(res, body) {
    calls.push(JSON.parse(JSON.stringify(body)));
    const fields = [];
    for (const k of Object.keys(body))
      if (!["catalog", "force"].includes(k)) fields.push({ pointer: `/${k}`, reason: "unknown field" });
    const c = body.catalog ?? {};
    for (const k of Object.keys(c))
      if (!["name", "version", "type"].includes(k)) fields.push({ pointer: `/catalog/${k}`, reason: "unknown field" });
    if (!c.name) fields.push({ pointer: "/catalog/name", reason: "required" });
    if (fields.length) return h.apiError(res, 400, "invalid request", { fields });
    const e = find(c.name);
    if (!e)
      return h.apiError(
        res,
        400,
        `invalid request: /catalog/name: "${c.name}" is not in the catalog; the catalog has: ${entries.map((x) => x.box).join(", ")}`,
        {
          fields: [
            {
              pointer: "/catalog/name",
              reason: `"${c.name}" is not in the catalog; the catalog has: ${entries.map((x) => x.box).join(", ")}`,
            },
          ],
        },
      );
    const version = c.version ?? e.versions.find((v) => v.default)?.version ?? e.versions[0].version;
    if (!e.versions.some((v) => v.version === version))
      return h.apiError(
        res,
        400,
        `invalid request: /catalog/version: ${e.box} has no version "${version}"; it has: ${e.versions.map((v) => v.version).join(", ")}`,
        {
          fields: [
            {
              pointer: "/catalog/version",
              reason: `${e.box} has no version "${version}"; it has: ${e.versions.map((v) => v.version).join(", ")}`,
            },
          ],
        },
      );
    const type = c.type ?? e.types[0];
    if (!e.types.includes(type))
      return h.apiError(
        res,
        400,
        `invalid request: /catalog/type: ${e.box} is not built as a ${type}; it is built as: ${e.types.join(", ")}`,
        {
          fields: [
            {
              pointer: "/catalog/type",
              reason: `${e.box} is not built as a ${type}; it is built as: ${e.types.join(", ")}`,
            },
          ],
        },
      );
    if (cfg.no_egress)
      return h.apiError(
        res,
        501,
        "this daemon has no egress feature to isolate the build with (egress.enabled in its configuration)",
      );
    if (cfg.busy || [...h.ops().values()].some((o) => o.op.action === "box_create" && o.op.status === "running"))
      return h.apiError(res, 409, "another build of the catalog runs; wait for it or cancel it");
    const existing = h.state().boxes.find((b) => matches(b, e, version, type));
    const stale = !!cfg.outdated.find((o) => o.box === e.box && o.version === version && o.type === type);
    const op = h.startOperation("box_create", undefined, [], async (ctx) => {
      const stages = ["resolve", "launch", "isolate", "build", "stop", "publish", "cleanup"];
      const ms = Number(h.cfg().catalog_stage_ms ?? 150);
      ctx.step(undefined, "Stage: resolve");
      await ctx.sleep(ms);
      if (existing && !stale && !body.force) {
        ctx.step(undefined, `${e.box} ${version} is built already from this recipe and base image: nothing to do`);
        return;
      }
      for (const st of stages.slice(1)) {
        if (ctx.cancelled) throw new Error("cancelled");
        ctx.step(undefined, `Stage: ${st}`);
        await ctx.sleep(ms);
        if (st === "build")
          ctx.output(undefined, "build", `Reading package lists...\nSetting up ${e.name} (${version})\n`);
        if (h.cfg().catalog_fail_stage === st) throw new Error(`${st}: the build machine stopped (mock)`);
      }
      if (!ctx.live) return;
      const old = h.state().boxes.filter((b) => matches(b, e, version, type));
      h.state().boxes = h.state().boxes.filter((b) => !old.includes(b));
      cfg.outdated = cfg.outdated.filter((o) => !(o.box === e.box && o.version === version && o.type === type));
      h.state().boxes.push(boxOf(e, version, type));
      h.broadcast({ kind: "boxes" });
    });
    return h.sync(res, op, 202);
  }

  function control(req, res, url, body) {
    const p = url.pathname.replace("/__mock/catalog", "");
    if (p === "/calls") return h.json(res, 200, { calls });
    if (p === "/scenario") {
      Object.assign(cfg, body ?? {});
      return h.json(res, 200, { ok: true });
    }
    return h.json(res, 404, { error: "no such control" });
  }

  reset();
  return { handle, build, control, reset, checkParameters };
}
