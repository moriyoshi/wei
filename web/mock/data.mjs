// Believable fixtures for the mock server. Plain data, no behaviour.

const ago = (s) => new Date(Date.now() - s * 1000).toISOString();

export function shellProv(name, run, script, extra = {}) {
  return { type: "shell", name, run, script, ...extra };
}

export function makeMachine(name, o = {}) {
  const provisioners = o.provisioners ?? [];
  return {
    name,
    state: o.state ?? "running",
    type: o.type ?? "container",
    box: o.box ?? "images:debian/13/cloud",
    instance: o.state === "not_created" ? undefined : `${o.env ?? "env"}-${name}`,
    created_at: o.state === "not_created" ? undefined : ago(o.age ?? 86400),
    orphaned: o.orphaned ?? false,
    spec_pending: o.spec_pending ?? false,
    error: o.error,
    agent:
      o.state === "not_created" ? undefined : { version: o.agentVersion ?? "0.4.2", current: o.agentCurrent ?? true },
    addresses: (o.state ?? "running") === "running" ? (o.addresses ?? ["10.20.30.4"]) : [],
    ...((o.state ?? "running") === "running" && o.address_source ? { address_source: o.address_source } : {}),
    autostart: o.autostart ?? !(o.orphaned ?? false),
    ports: (o.ports ?? []).map((p) => ({
      ...p,
      requested_host: o.requested?.[p.guest] ?? p.host,
      corrected: (o.requested?.[p.guest] ?? p.host) !== p.host,
    })),
    synced_folders:
      o.synced_folders ??
      (o.launched ? [] : [{ host: `/home/dev/${o.env ?? "env"}`, guest: "/vagrant", create: false, read_only: false }]),
    launched: o.launched,
    ...(o.windows_license ? { windows_license: o.windows_license } : {}),
    // `spec` and `status` are mock-only bookkeeping; they are stripped before sending.
    spec: {
      name,
      box: o.box ?? "images:debian/13/cloud",
      type: o.type ?? "container",
      // A launched machine's spec holds only what the launch asked for, plus the daemon's defaults.
      ...(o.launched
        ? {
            cpus: o.cpus,
            memory_mib: o.memory_mib,
            disk_gib: o.disk_gib,
            autostart: true,
            boot_timeout_seconds: 300,
            ssh: { user: "vagrant" },
          }
        : { hostname: name, cpus: o.cpus ?? 2, memory_mib: o.memory_mib ?? 2048 }),
      networks: (o.ports ?? []).map((p) => ({
        type: "forwarded_port",
        guest: p.guest,
        host: o.requested?.[p.guest] ?? p.host,
        protocol: p.protocol,
      })),
      // A machine launched from a box has no project folder to share.
      synced_folders: o.launched ? [] : [{ host: `/home/dev/${o.env ?? "env"}`, guest: "/vagrant" }],
      ...(o.launched ? {} : { provisioners, incus_config: o.incus_config ?? {} }),
    },
    provisioners: provisioners.map((p) => ({
      name: p.name,
      type: p.type,
      run: p.run,
      status: o.provStatus?.[p.name]?.status ?? (o.state === "not_created" ? "pending" : "succeeded"),
      exit_code: o.provStatus?.[p.name]?.exit_code ?? (o.state === "not_created" ? undefined : 0),
      finished_at: o.state === "not_created" ? undefined : ago(3600),
    })),
    snapshots: o.snapshots ?? [],
    // The service of a machine made from a box that is one (`wei/postgres`): the connection string has no password, which is in a secret volume.
    ...(o.service ? { service: o.service } : {}),
    // What the box knows of the application inside the machine, and the answers the machine has for the box's parameters (api: MachineLifecycle, MachineParameter).
    ...(o.lifecycle ? { lifecycle: o.lifecycle } : {}),
    ...(o.parameters ? { parameters: o.parameters } : {}),
  };
}

/** What the daemon says of the application in a machine made from a box that declares a `lifecycle` (api/openapi.yaml, MachineLifecycle). */
export function lifecycleOf(o = {}) {
  return { supported: true, phase: "idle", launcher: { kind: "unit", state: "ready", restart_timeout: 300 }, ...o };
}

/** The answers of the PostgreSQL box's parameters (the password is the daemon's own and is never listed). */
export function postgresParameters() {
  return [
    { name: "database", title: "Database", value: "app", apply: "refuse" },
    { name: "user", title: "User", value: "app", apply: "refuse" },
  ];
}

/** A valkey-like box: one parameter of each `apply`, and one of several lines (a certificate). */
export function cacheParameters() {
  return [
    { name: "zone", title: "Zone", value: "east", apply: "refuse" },
    { name: "log_level", title: "Log level", value: "notice", apply: "none" },
    { name: "maxmemory", title: "Memory limit", value: "256mb", apply: "configure" },
    { name: "databases", title: "Databases", value: "16", apply: "restart" },
    {
      name: "tls_chain",
      title: "TLS certificate chain",
      value:
        "-----BEGIN CERTIFICATE-----\nMIIBkTCB+wIJAKHBfpegPjMCMA0GCSqGSIb3DQEBCwUA\nMBQxEjAQBgNVBAMMCWNhY2hlLmxhYjAeFw0yNjEyMjUw\n-----END CERTIFICATE-----",
      apply: "restart",
    },
  ];
}
/** What the daemon says of a PostgreSQL machine (api/openapi.yaml, ServiceStatus), as the mock's seed and /__mock/service start from. */
export function postgresService(machine, o = {}) {
  return {
    entry: "postgres",
    version: "17",
    state: "ready",
    watching: true,
    ports: [{ name: "postgres", port: 5432 }],
    connection: `postgres://app@${machine}-1a2b3c4d.incus:5432/app`,
    credentials: {
      volume: "db-credentials",
      path: "/mnt/volumes/db-credentials",
      keys: ["user", "password", "database", "host", "port", "url"],
    },
    ...o,
  };
}

const BOOT = `#!/bin/sh\napt-get update\napt-get install -y nginx\nsystemctl enable --now nginx\n`;
const APP = `#!/bin/sh\nset -e\ncd /vagrant\n./bin/migrate\n./bin/seed --env=dev\n`;

export function defaultState() {
  const shop = {
    name: "shop",
    project_path: "/home/dev/shop",
    spec_updated_at: ago(2 * 3600),
    host_steps: true,
    host_step_list: [
      { description: "trigger before :up" },
      { machine: "worker", description: "ansible provisioner (runs on the host)" },
    ],
    machines: [
      makeMachine("web", {
        env: "shop",
        snapshots: [
          { name: "baseline", created_at: ago(86400 * 2), stateful: false },
          { name: "before-migration", created_at: ago(3600 * 5), stateful: false },
        ],
        ports: [
          { guest: 80, host: 8080, host_ip: "127.0.0.1", protocol: "tcp", corrected: false },
          { guest: 3000, host: 3001, host_ip: "127.0.0.1", protocol: "tcp", corrected: true },
          { guest: 53, host: 5353, host_ip: "127.0.0.1", protocol: "udp", corrected: false },
        ],
        requested: { 3000: 3000 },
        provisioners: [
          shellProv("bootstrap", "once", BOOT),
          shellProv("app", "always", APP),
          shellProv("long-log", "never", "#!/bin/sh\nfor i in $(seq 1 30000); do echo line $i; done\n"),
          shellProv("hostile", "never", "#!/bin/sh\necho '<img src=x onerror=alert(1)>'\n"),
          shellProv("chatty", "never", "#!/bin/sh\nfor i in $(seq 1 6000); do echo chatty line $i; sleep 0.01; done\n"),
          shellProv("utf8", "never", "#!/bin/sh\necho 'héllo wörld'\n"),
        ],
      }),
      makeMachine("db", {
        env: "shop",
        addresses: ["10.20.30.5"],
        address_source: "dhcp-lease",
        snapshots: [
          { name: "baseline", created_at: ago(86400 * 2 + 30), stateful: false },
          { name: "before-migration", created_at: ago(3600 * 5 + 20), stateful: false },
        ],
        ports: [{ guest: 5432, host: 5432, host_ip: "127.0.0.1", protocol: "tcp", corrected: false }],
        provisioners: [shellProv("bootstrap", "once", "#!/bin/sh\napt-get install -y postgresql\n")],
      }),
      makeMachine("worker", {
        env: "shop",
        spec_pending: true,
        agentVersion: "0.3.9",
        agentCurrent: false,
        addresses: ["10.20.30.6"],
        snapshots: [{ name: "baseline", created_at: ago(86400 * 2 + 60), stateful: false }],
        provisioners: [shellProv("bootstrap", "once", BOOT), shellProv("app", "always", "#!/bin/sh\nexit 1\n")],
        provStatus: { app: { status: "failed", exit_code: 1 } },
      }),
    ],
  };
  const blog = {
    name: "blog",
    project_path: "/home/dev/blog",
    spec_updated_at: ago(3 * 86400),
    host_steps: false,
    machines: [
      makeMachine("site", {
        env: "blog",
        state: "poweroff",
        box: "team/static-site",
        snapshots: [
          { name: "clean", created_at: ago(86400 * 2), stateful: false },
          { name: "before-theme", created_at: ago(3600 * 5), stateful: false },
        ],
        provisioners: [shellProv("build", "once", "#!/bin/sh\nhugo\n")],
      }),
      // A service machine: made from the box `wei/postgres`; the environment has its credentials volume (mock/volumes.mjs).
      makeMachine("store", {
        env: "blog",
        box: "wei/postgres",
        synced_folders: [],
        addresses: ["10.20.30.7"],
        service: postgresService("store"),
        lifecycle: lifecycleOf(),
        parameters: postgresParameters(),
      }),
    ],
  };
  const lab = {
    name: "lab",
    project_path: "/home/dev/lab",
    spec_updated_at: ago(600),
    host_steps: false,
    machines: [
      makeMachine("runner", { env: "lab", provisioners: [shellProv("setup", "once", "#!/bin/sh\necho hi\n")] }),
      makeMachine("vm1", {
        env: "winlab",
        type: "vm",
        state: "saved",
        snapshots: [{ name: "seed", created_at: ago(7200), stateful: false }],
        box: "images:ubuntu/24.04/cloud",
        memory_mib: 4096,
      }),
      makeMachine("build", {
        env: "lab",
        state: "not_created",
        autostart: false,
        provisioners: [shellProv("setup", "once", "#!/bin/sh\necho hi\n")],
      }),
      makeMachine("old", { env: "lab", orphaned: true, state: "poweroff" }),
      makeMachine("broken", {
        env: "lab",
        state: "error",
        error: "The instance failed to start: no space left on device.",
      }),
    ],
  };
  return {
    environments: [shop, blog, lab],
    boxes: [
      {
        id: "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90",
        name: "images:debian/13/cloud",
        type: "container",
        description: "Debian 13 cloud image",
        size_bytes: 214_000_000,
        added_at: ago(86400 * 9),
      },
      {
        id: "b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90a1",
        name: "images:ubuntu/24.04/cloud",
        type: "vm",
        version: "20261101",
        description: "Ubuntu 24.04 LTS",
        size_bytes: 612_000_000,
        added_at: ago(86400 * 4),
      },
      {
        id: "c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2",
        name: "team/static-site",
        type: "container",
        version: "1.2.0",
        size_bytes: 96_000_000,
        added_at: ago(3600 * 30),
      },
    ],
    operations: [],
  };
}

export function evilEnvironment() {
  const bad = '<img src=x onerror="window.__pwned=1">';
  const e = {
    name: bad,
    project_path: "/home/dev/<script>window.__pwned=1</script>",
    spec_updated_at: ago(60),
    host_steps: false,
    machines: [
      makeMachine('<b onmouseover="window.__pwned=1">m', {
        env: "evil",
        error: '<img src=x onerror="window.__pwned=1">',
        ports: [{ guest: 80, host: 8081, host_ip: "javascript:alert(1)//", protocol: "tcp", corrected: false }],
      }),
      makeMachine("ports", {
        env: "evil",
        ports: [
          { guest: 80, host: 8082, host_ip: "evil.example/../x", protocol: "tcp", corrected: false },
          { guest: 81, host: 8083, host_ip: "127.0.0.1", protocol: "udp", corrected: false },
        ],
      }),
    ],
  };
  return e;
}

export const evilBox = {
  id: "d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3",
  name: "<script>window.__pwned=1</script>",
  type: "container",
  description: '<img src=x onerror="window.__pwned=1"> description',
  size_bytes: 1000,
  added_at: new Date().toISOString(),
};

/** Names as long as the contract allows, with nothing to break on. */
export const LONG = {
  env: "Environment".padEnd(63, "x").replace(/x/g, (m, i) => "abcdefghijklmnopqrstuvwxyz"[i % 26]),
  machine: "Machine".padEnd(63, "y").replace(/y/g, (m, i) => "abcdefghijklmnopqrstuvwxyz"[(i + 3) % 26]),
  snapshot: "Snapshot".padEnd(63, "z").replace(/z/g, (m, i) => "abcdefghijklmnopqrstuvwxyz"[(i + 7) % 26]),
  box: "Box".padEnd(255, "q").replace(/q/g, (m, i) => "abcdefghijklmnopqrstuvwxyz"[(i + 11) % 26]),
  image: "images:" + Array.from({ length: 12 }, (_, i) => "segment" + i + "x".repeat(15)).join("/"),
  path: "/home/dev/" + "projectfolder".repeat(18),
  unbroken: "U".repeat(180),
  boxId: "e".repeat(64),
  imageId: "f".repeat(64),
  launched: "Launched".padEnd(63, "w").replace(/w/g, (m, i) => "abcdefghijklmnopqrstuvwxyz"[(i + 5) % 26]),
};

export function longEnvironment() {
  const snap = (name, secs) => ({ name, created_at: ago(secs), stateful: false });
  const m = (name, o = {}) =>
    makeMachine(name, {
      env: LONG.env,
      box: LONG.image,
      snapshots: [snap(LONG.snapshot, 3600), snap("short", 7200)],
      ...o,
    });
  return {
    name: LONG.env,
    project_path: LONG.path,
    spec_updated_at: ago(120),
    host_steps: false,
    machines: [
      m(LONG.machine, {
        error: LONG.unbroken,
        ports: [{ guest: 80, host: 8090, host_ip: "127.0.0.1", protocol: "tcp", corrected: false }],
        provisioners: [shellProv("P" + "r".repeat(62), "once", "#!/bin/sh\necho hi\n")],
        state: "running",
      }),
      m("short", { state: "poweroff", snapshots: [snap("short", 7200)] }),
    ],
  };
}

/** A machine launched from the long-named box: no project folder, the box's name shown instead. */
export function longLaunchedEnvironment() {
  return {
    name: LONG.launched,
    launched_from: LONG.box,
    spec_updated_at: ago(300),
    host_steps: false,
    machines: [makeMachine(LONG.launched, { env: LONG.launched, box: LONG.box, type: "vm", launched: true })],
  };
}

export const longBoxes = () => [
  {
    id: LONG.boxId,
    name: LONG.box,
    type: "vm",
    description: LONG.unbroken,
    version: "v".repeat(60),
    size_bytes: 5,
    added_at: ago(3600),
  },
  { id: LONG.imageId, name: LONG.image, type: "container", size_bytes: 6, added_at: ago(7200) },
];

// The `windows-eval` scenario: Windows machines in each licence state, and a Linux one.
export function windowsEvalEnvironment() {
  const lic = (edition, days, extra = {}) => {
    const evaluation = edition.endsWith("Eval");
    const l = { edition, evaluation, server: edition.startsWith("Server"), ...extra };
    if (days !== undefined) {
      l.expires_at = new Date(Date.now() + days * 86400000).toISOString();
      l.days_left = Math.max(0, days);
      if (days < 0) l.expired = true;
    }
    return l;
  };
  const m = (name, license, o = {}) =>
    makeMachine(name, {
      env: "wineval",
      type: "vm",
      box: "windows-server-2025-eval",
      windows_license: license,
      addresses: ["10.20.30.40"],
      ...o,
    });
  return {
    name: "wineval",
    project_path: "/home/dev/wineval",
    spec_updated_at: ago(3600),
    host_steps: false,
    machines: [
      m("eval", lic("ServerStandardEval", 120)),
      m("soon", lic("ServerDatacenterEval", 5)),
      m("expired", lic("ServerStandardEval", -3)),
      m("unknown", lic("ServerStandardEval")),
      m("client", lic("EnterpriseEval", 30)),
      m("licensed", lic("ServerStandard")),
      m("linux", undefined, { type: "container", box: "images:debian/13/cloud" }),
    ],
  };
}

// Tidy data for the pictures of the manuals (`docs` scenario, web/e2e-docs): a small project that nothing is wrong with.
export function docsState() {
  const shop = {
    name: "shop",
    project_path: "/home/dev/shop",
    spec_updated_at: ago(2 * 3600),
    host_steps: false,
    machines: [
      makeMachine("web", {
        env: "shop",
        state: "running",
        addresses: ["10.20.30.4"],
        snapshots: [
          { name: "baseline", created_at: ago(86400 * 2), stateful: false },
          { name: "before-migration", created_at: ago(3600 * 5), stateful: false },
        ],
        ports: [{ guest: 80, host: 8080, host_ip: "127.0.0.1", protocol: "tcp", corrected: false }],
        provisioners: [shellProv("bootstrap", "once", BOOT), shellProv("app", "always", APP)],
      }),
      makeMachine("db", {
        env: "shop",
        state: "running",
        addresses: ["10.20.30.5"],
        snapshots: [
          { name: "baseline", created_at: ago(86400 * 2 + 30), stateful: false },
          { name: "before-migration", created_at: ago(3600 * 5 + 20), stateful: false },
        ],
        ports: [{ guest: 5432, host: 5432, host_ip: "127.0.0.1", protocol: "tcp", corrected: false }],
        provisioners: [shellProv("bootstrap", "once", "#!/bin/sh\napt-get install -y postgresql\n")],
      }),
    ],
  };
  const blog = {
    name: "blog",
    project_path: "/home/dev/blog",
    spec_updated_at: ago(3 * 86400),
    host_steps: false,
    machines: [
      makeMachine("site", {
        env: "blog",
        state: "poweroff",
        box: "team/static-site",
        snapshots: [
          { name: "clean", created_at: ago(86400 * 2), stateful: false },
          { name: "before-theme", created_at: ago(3600 * 5), stateful: false },
        ],
        provisioners: [shellProv("build", "once", "#!/bin/sh\nhugo\n")],
      }),
    ],
  };
  const lab = {
    name: "lab",
    project_path: "/home/dev/lab",
    spec_updated_at: ago(600),
    host_steps: false,
    machines: [
      makeMachine("runner", {
        env: "lab",
        state: "running",
        addresses: ["10.20.30.7"],
        provisioners: [shellProv("setup", "once", "#!/bin/sh\necho hi\n")],
      }),
      makeMachine("vm1", {
        env: "winlab",
        type: "vm",
        state: "running",
        addresses: ["10.20.30.8"],
        box: "images:ubuntu/24.04/cloud",
        memory_mib: 4096,
      }),
    ],
  };
  return { ...defaultState(), environments: [blog, lab, shop] };
}
