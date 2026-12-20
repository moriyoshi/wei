// Mock wei daemon for UI development and tests. No dependencies.
//
//   node mock/server.mjs [--port 8461] [--host 127.0.0.1] [--static DIR] [--strict]
//
// Log in with  http://127.0.0.1:PORT/#login=dev  (any number of times unless --strict).
// Test controls live under /__mock/ and are not part of the contract.
import { createServer } from "node:http";
import { randomBytes, randomUUID } from "node:crypto";
import { readFile, stat } from "node:fs/promises";
import { extname, join, normalize, resolve, sep } from "node:path";
import {
  defaultState,
  docsState,
  evilBox,
  evilEnvironment,
  longBoxes,
  longEnvironment,
  longLaunchedEnvironment,
  makeMachine,
  windowsEvalEnvironment,
} from "./data.mjs";
import { aptOutput, failOutput, hostileOutput, longOutput, toBytes, utf8Output } from "./output.mjs";
import { createAi } from "./ai.mjs";
import { createMetrics } from "./metrics.mjs";
import { createLogs } from "./logs.mjs";
import { createTelemetry } from "./telemetry.mjs";
import { createTailnet } from "./tailnet.mjs";
import { createEgress } from "./egress.mjs";
import { createSSHAgent } from "./sshagent.mjs";
import { createIntrospection } from "./introspection.mjs";
import { createChanges } from "./changes.mjs";
import { createVolumes } from "./volumes.mjs";
import { createGossip } from "./gossip.mjs";
import { createJobs } from "./jobs.mjs";
import { createPlugins } from "./plugins.mjs";
import { createIncusConfig } from "./incuscfg.mjs";
import { createCerts } from "./certs.mjs";
import { createScreens, KEYBOARD_LAYOUTS } from "./screens.mjs";
import { createWebTerms } from "./webterm.mjs";
import { createWindows } from "./windows.mjs";
import { createCatalog } from "./catalog.mjs";
import { createUsb } from "./usb.mjs";
import { createLifecycle } from "./lifecycle.mjs";
import { accept, wrap } from "./ws.mjs";

const args = process.argv.slice(2);
const opt = (name, dflt) => {
  const i = args.indexOf(`--${name}`);
  return i >= 0 ? args[i + 1] : dflt;
};
const PORT = Number(opt("port", process.env.PORT ?? 8461));
const HOST = opt("host", "127.0.0.1");
const STATIC = opt("static", process.env.MOCK_STATIC);
const STRICT = args.includes("--strict");
const SPEED = Number(process.env.MOCK_SPEED ?? 1); // 0.2 runs five times faster

const sleep = (ms) => new Promise((r) => setTimeout(r, ms * SPEED));
const now = () => new Date().toISOString();
const BASE = "/wei/1.0";

// ---- state ---------------------------------------------------------------
let state;
let ops; // id -> operation record
let sessions;
let loginTokens;
let tickets;
let cfg;
let screens;
let ai;
let webterms;
let metrics;
let logs;
let telemetry;
let tailnet;
let egress;
let sshagent;
let introspection;
let volumes;
let plugins;
let gossip;
let jobs;
let incuscfg;
let certs;
let changes;
let windows;
let catalog;
let usb;
let lifecycle;
const stateClients = new Set();

function reset(scenario = "default", test = "") {
  trace(
    `RESET ${scenario} for "${test}" (dropping ops: ${[...(ops?.keys() ?? [])].map((k) => k.slice(0, 8)).join(",") || "none"})`,
  );
  testName = test;
  for (const o of ops?.values() ?? []) o.cancel?.();
  state = defaultState();
  ops = new Map();
  sessions = new Map();
  loginTokens = new Set(STRICT ? [] : ["dev"]);
  tickets = new Map();
  cfg = {
    vm: true,
    incus_ready: true,
    incus_error: undefined,
    slow_boxes: false,
    mute_events: false,
    events_down: false,
  };
  if (scenario === "docs") {
    state = docsState();
    cfg.docs = true;
  } else cfg.docs = false;
  if (scenario === "empty") state.environments = [];
  if (scenario === "evil") {
    state.environments.unshift(evilEnvironment());
    state.boxes.unshift(evilBox);
  }
  if (scenario === "long") {
    state.environments.unshift(longEnvironment(), longLaunchedEnvironment());
    state.boxes.unshift(...longBoxes());
    startLongOperation();
  }
  if (scenario === "windows-eval") state.environments.unshift(windowsEvalEnvironment());
  if (scenario === "notready") {
    cfg.incus_ready = false;
    cfg.incus_error = "Waiting for incusd to finish its first start.";
  }
  if (scenario === "default") startBusyOperation();
  for (const c of stateClients) sendSnapshot(c);
}

const signInShows = [];
const agentUpdateCalls = [];
const signInResets = []; // the machines whose password was reset ("env/machine")
const signInTyped = []; // the sessions the password was typed on; the password itself is never sent to a page
const envByName = (n) => state.environments.find((e) => e.name === n);
// The daemon leaves empty lists out of what it sends, so a launched machine does the same here.
const withoutEmpty = (o) =>
  Object.fromEntries(Object.entries(o).filter(([, v]) => !(Array.isArray(v) && v.length === 0)));
const publicMachine = ({
  spec: _spec,
  snapshots: _snapshots,
  launched,
  mock_password: _mock_password,
  mock_typing_refused: _mock_typing_refused,
  mock_reset_refused: _mock_reset_refused,
  mock_ssh,
  mock_restart: _mock_restart,
  ...m
}) => {
  // A machine that is not running has no word on its service (the daemon's `unknown`).
  if (m.service && m.state !== "running")
    m.service = {
      ...m.service,
      state: "unknown",
      detail: "the machine is not running",
    };
  // A machine that is not running says nothing of its application's state (the agent is silent).
  if (m.lifecycle?.launcher && m.state !== "running")
    m.lifecycle = {
      ...m.lifecycle,
      launcher: { ...m.lifecycle.launcher, state: "unknown" },
    };
  // A running machine says whether it has an SSH server (the daemon's `ssh`); /__mock/ssh changes what the mock's guest has.
  if (m.state === "running") m.ssh = mock_ssh ?? { server: true, state: "running", watching: true };
  return launched ? withoutEmpty(m) : m;
};
const publicEnv = (e) => ({
  name: e.name,
  ...(e.project_path ? { project_path: e.project_path } : {}),
  ...(e.launched_from ? { launched_from: e.launched_from } : {}),
  spec_updated_at: e.spec_updated_at,
  host_steps: e.host_steps,
  machines: e.machines.map((m) => egress?.decorate(e.name, publicMachine(m)) ?? publicMachine(m)),
});
const runningOps = () => [...ops.values()].filter((o) => o.op.status === "running").map((o) => o.op);

function broadcast(ev) {
  if (ev.kind === "environment_removed")
    queueMicrotask(() => {
      screens?.reap();
      webterms?.reap();
    });
  // How a volume's files stand on a machine follows the machine's state (the daemon watches it too).
  if (ev.kind === "environment" || ev.kind === "environment_removed") queueMicrotask(() => volumes?.push());
  if (cfg.mute_events) return;
  const msg = `event: ${ev.kind}\ndata: ${JSON.stringify(ev)}\n\n`;
  for (const c of stateClients) c.write(msg);
}
const pushEnv = (e) => {
  // An operation of an earlier test (or an earlier state) that is still running its script after a reset must not speak for the
  // new state: its environment object is no longer the one in `state`, and what it broadcast (a machine with an operation that
  // the new state has never heard of) reached the next test's page, which then asked for the log of an operation that did not exist.
  if (envByName(e.name) !== e)
    return trace(`pushEnv of "${e.name}" dropped: not the current state (an operation of before a reset)`);
  screens?.reap();
  webterms?.reap();
  ai?.reap();
  broadcast({ kind: "environment", environment: publicEnv(e) });
};

function serverInfo() {
  const used = 6_100_000_000 + Math.round(Math.random() * 200_000_000);
  return {
    version: cfg.docs ? "0.4.2" : "0.1.0-mock",
    api_version: "1.0",
    features: { vm: cfg.vm !== false, incusos_api: false },
    host: {
      os_name: "Debian GNU/Linux 13 (trixie)",
      incus_version: "7.7",
      incus_ready: cfg.incus_ready,
      ...(cfg.incus_error ? { incus_error: cfg.incus_error } : {}),
      cpus: 8,
      memory_total_bytes: 16_700_000_000,
      memory_used_bytes: used,
      storage: {
        pool: "local",
        driver: "btrfs",
        total_bytes: 107_000_000_000,
        used_bytes: 31_400_000_000,
      },
    },
  };
}
const pushServer = () => broadcast({ kind: "server", server: serverInfo() });
// Host metrics change slowly; the real daemon sends them now and then, not on every tick.
setInterval(pushServer, 10_000).unref();

function sendSnapshot(res) {
  const ev = {
    kind: "snapshot",
    server: serverInfo(),
    environments: state.environments.map(publicEnv),
    operations: runningOps(),
  };
  res.write(`event: snapshot\ndata: ${JSON.stringify(ev)}\n\n`);
  const t = tailnet?.first();
  if (t) res.write(`event: tailnet\ndata: ${JSON.stringify(t)}\n\n`);
  const g = egress?.first();
  if (g) res.write(`event: egress\ndata: ${JSON.stringify(g)}\n\n`);
  const s = sshagent?.first();
  if (s) res.write(`event: ssh_agent\ndata: ${JSON.stringify(s)}\n\n`);
  const i = introspection?.first();
  if (i) res.write(`event: introspection\ndata: ${JSON.stringify(i)}\n\n`);
  const v = volumes?.first();
  if (v) res.write(`event: volumes\ndata: ${JSON.stringify(v)}\n\n`);
  const pl = plugins?.first();
  if (pl) res.write(`event: plugins\ndata: ${JSON.stringify(pl)}\n\n`);
  const c = changes?.first();
  if (c) res.write(`event: changes\ndata: ${JSON.stringify(c)}\n\n`);
}

// ---- a log of what happened, in order ---------------------------------------
// Every request, reset, operation and stream gets a serial number; GET /__mock/trace returns the last of them, and the test
// fixture attaches them to a test that failed, so that "state of one test reaching the next" can be read, not guessed.
const TRACE = [];
let serial = 0;
let testName = "";
const trace = (what) => {
  TRACE.push(`#${++serial} +${Date.now() - T0}ms [${testName.slice(0, 60)}] ${what}`);
  if (TRACE.length > 4000) TRACE.shift();
};
const T0 = Date.now();

// ---- operations ----------------------------------------------------------
// An operation is two lines of the change log: when it starts and when it ends (the steps are in its own log).
function logOp(op, outcome) {
  changes?.add({
    environment: op.environment,
    kind: "operation",
    action: op.action,
    subject: (op.machines ?? []).join(", "),
    machines: op.machines,
    by: "person",
    outcome,
    detail: outcome === "failed" ? op.error : undefined,
    operation: op.id,
  });
}
function startOperation(action, envName, machines, script) {
  const op = {
    id: randomUUID(),
    action,
    status: "running",
    environment: envName,
    machines,
    created_at: now(),
  };
  trace(`op start ${op.id.slice(0, 8)} ${action} ${envName ?? ""} ${(machines ?? []).join(",")}`);
  const rec = {
    op,
    events: [],
    subs: new Set(),
    cancelled: false,
    cancel: null,
  };
  ops.set(op.id, rec);
  const env = envName && envByName(envName);
  for (const n of machines ?? []) {
    const m = env?.machines.find((x) => x.name === n);
    if (m) m.operation = op.id;
  }
  if (env) pushEnv(env);
  broadcast({ kind: "operation", operation: op });
  logOp(op, "started");

  const emit = (ev) => {
    const e = { time: now(), ...ev };
    rec.events.push(e);
    const id = rec.events.length;
    for (const s of rec.subs) s(e, id);
  };
  const ctx = {
    env,
    get cancelled() {
      return rec.cancelled;
    },
    step: (machine, message) => emit({ kind: "step", machine, message }),
    progress: (machine, message, percent) => emit({ kind: "progress", machine, message, percent }),
    output: (machine, provisioner, chunk, stream = "stdout") =>
      emit({
        kind: "output",
        machine,
        provisioner,
        stream,
        data: Buffer.from(toBytes(chunk)).toString("base64"),
      }),
    sleep,
    emit,
    // false once the mock was reset: what the script goes on doing then must not touch the new state
    get live() {
      return ops.get(op.id) === rec;
    },
  };
  rec.cancel = () => {
    rec.cancelled = true;
  };
  (async () => {
    try {
      await script(ctx);
      op.status = rec.cancelled ? "cancelled" : "succeeded";
    } catch (e) {
      op.status = rec.cancelled ? "cancelled" : "failed";
      op.error = e instanceof Error ? e.message : String(e);
    }
    if (ops.get(op.id) !== rec) return trace(`op end ${op.id.slice(0, 8)} (the mock was reset meanwhile)`); // the mock was reset meanwhile
    trace(`op end ${op.id.slice(0, 8)} ${op.status}`);
    op.finished_at = now();
    for (const n of machines ?? []) {
      const m = env?.machines.find((x) => x.name === n);
      if (m && m.operation === op.id) delete m.operation;
    }
    emit({ kind: "done", operation: { ...op } });
    broadcast({ kind: "operation", operation: { ...op } });
    logOp(op, op.status === "succeeded" ? "ok" : op.status);
    if (env && envByName(env.name)) pushEnv(env);
  })();
  return op;
}

const apiError = (res, status, error, metadata) =>
  json(res, status, {
    type: "error",
    error,
    error_code: status,
    ...(metadata ? { metadata } : {}),
  });
function json(res, status, body) {
  res.writeHead(status, {
    "Content-Type": "application/json",
    "Cache-Control": "no-store",
  });
  res.end(JSON.stringify(body));
}
const sync = (res, metadata, status = 200) =>
  json(res, status, {
    type: "sync",
    status: status === 202 ? "Operation created" : "Success",
    status_code: status === 202 ? 100 : status,
    metadata,
  });

// ---- scripted actions ------------------------------------------------------
async function runProvisioners(ctx, m, { mode = "auto", only } = {}) {
  const env = ctx.env;
  let failed = null;
  for (const p of m.spec.provisioners ?? []) {
    const st = m.provisioners.find((x) => x.name === p.name);
    const named = only?.length && (only.includes(p.name) || only.includes(p.type));
    if (only?.length ? !named : p.run === "never" || mode === "never") continue;
    if (!only?.length && p.run === "once" && st.status === "succeeded" && mode !== "always") continue;
    if (ctx.cancelled) throw new Error("cancelled");
    ctx.step(m.name, `Running provisioner ${p.name}`);
    st.status = "running";
    st.operation = [...ops.values()].find(
      (r) => r.op.environment === env.name && r.op.machines?.includes(m.name) && r.op.status === "running",
    )?.op.id;
    pushEnv(env);
    if (p.name === "long-log") {
      let batch = "";
      let n = 0;
      for (const l of longOutput(30000)) {
        batch += l;
        if (++n % 2000 === 0) {
          ctx.output(m.name, p.name, batch);
          batch = "";
          await new Promise((r) => setImmediate(r));
        }
      }
      if (batch) ctx.output(m.name, p.name, batch);
    } else if (p.name === "chatty") {
      for (let i = 1; i <= 6000 && !ctx.cancelled; i += 10) {
        ctx.output(m.name, p.name, Array.from({ length: 10 }, (_, k) => `chatty line ${i + k}\n`).join(""));
        await sleep(100);
      }
    } else if (p.name === "utf8") {
      for (const c of utf8Output()) ctx.output(m.name, p.name, c);
    } else if (p.name === "hostile") {
      for (const c of hostileOutput()) ctx.output(m.name, p.name, c);
    } else if (m.name === "worker" && p.name === "app") {
      for (const c of failOutput()) {
        if (typeof c === "string") ctx.output(m.name, p.name, c);
        else ctx.output(m.name, p.name, c.stderr, "stderr");
        await sleep(150);
      }
    } else {
      for (const c of aptOutput(p.name)) {
        ctx.output(m.name, p.name, c);
        await sleep(120);
      }
    }
    const fails = m.name === "worker" && p.name === "app";
    st.status = fails ? "failed" : "succeeded";
    st.exit_code = fails ? 1 : 0;
    st.finished_at = now();
    pushEnv(env);
    if (fails) failed = p.name;
  }
  if (failed) throw new Error(`Provisioner ${failed} failed on ${m.name} with exit status 1.`);
}

async function download(ctx, machine, what) {
  for (let p = 0; p <= 100; p += 10) {
    if (ctx.cancelled) throw new Error("cancelled");
    ctx.progress(machine, what, p);
    await sleep(cfg.slow_boxes ? 600 : 120);
  }
}

const actionScripts = {
  async up(ctx, body, targets) {
    await Promise.all(
      targets.map(async (m) => {
        if (m.state === "not_created") {
          await download(ctx, m.name, "Downloading box");
          ctx.step(m.name, "Creating the machine");
          await sleep(300);
          m.state = "poweroff";
          m.created_at = now();
          m.instance = `${ctx.env.name}-${m.name}`;
          m.agent = { version: "0.4.2", current: true };
          pushEnv(ctx.env);
        }
        if (m.state !== "running") {
          ctx.step(m.name, m.state === "saved" ? "Resuming" : "Starting");
          await sleep(400);
          m.state = "running";
          m.addresses = ["10.20.30." + (10 + ctx.env.machines.indexOf(m))];
          pushEnv(ctx.env);
        }
        ctx.step(m.name, "Waiting for the network");
        await sleep(300);
        await runProvisioners(ctx, m, body);
      }),
    );
  },
  async halt(ctx, body, targets) {
    for (const m of targets) {
      ctx.step(m.name, body.force ? "Cutting the power" : "Shutting down");
      await sleep(500);
      m.state = "poweroff";
      m.addresses = [];
      pushEnv(ctx.env);
    }
  },
  async reload(ctx, body, targets) {
    await actionScripts.halt(ctx, {}, targets);
    for (const m of targets) {
      ctx.step(m.name, "Applying the spec");
      m.spec_pending = false;
      if (m.agent) m.agent.current = true;
    }
    await actionScripts.up(ctx, body, targets);
  },
  async suspend(ctx, _b, targets) {
    for (const m of targets) {
      ctx.step(m.name, "Suspending");
      await sleep(400);
      m.state = "saved";
      pushEnv(ctx.env);
    }
  },
  async resume(ctx, _b, targets) {
    for (const m of targets) {
      ctx.step(m.name, "Resuming");
      await sleep(400);
      m.state = "running";
      pushEnv(ctx.env);
    }
  },
  async destroy(ctx, _b, targets) {
    for (const m of targets) {
      ctx.step(m.name, "Deleting the machine and its snapshots");
      await sleep(500);
      if (m.orphaned) ctx.env.machines = ctx.env.machines.filter((x) => x !== m);
      else {
        m.state = "not_created";
        m.addresses = [];
        m.instance = undefined;
        m.created_at = undefined;
        m.snapshots = [];
      }
      if (!ctx.live) return;
      if (ctx.env.launched_from && !ctx.env.machines.some((x) => x.state !== "not_created")) {
        state.environments = state.environments.filter((e) => e !== ctx.env);
        broadcast({ kind: "environment_removed", name: ctx.env.name });
      } else pushEnv(ctx.env);
    }
  },
  async provision(ctx, body, targets) {
    await Promise.all(targets.map((m) => runProvisioners(ctx, m, { ...body, mode: "auto" })));
  },
};

/** Keeps the long-named machine busy, so the sidebar shows its spinner. */
function startLongOperation() {
  const env = state.environments[0];
  startOperation("provision", env.name, [env.machines[0].name], async (ctx) => {
    ctx.step(env.machines[0].name, "Running a provisioner");
    for (let i = 0; i < 400 && !ctx.cancelled; i++) await sleep(1500);
  });
}

function startBusyOperation() {
  const env = envByName("lab");
  if (!env) return;
  startOperation("provision", "lab", ["runner"], async (ctx) => {
    const m = env.machines.find((x) => x.name === "runner");
    ctx.step("runner", "Running provisioner setup");
    for (let i = 0; i < 400 && !ctx.cancelled; i++) {
      ctx.output("runner", "setup", `${"\x1b[36m"}tick ${i}${"\x1b[0m"} still working...\n`);
      if (i % 20 === 0) ctx.progress("runner", "Installing toolchain", Math.min(95, Math.round(i / 4)));
      await sleep(1500);
    }
    if (m) m.state = "running";
    if (ctx.cancelled) throw new Error("cancelled");
  });
}

// ---- launching a machine from a box ---------------------------------------------
const LAUNCH_FIELDS = [
  "name",
  "cpus",
  "memory_mib",
  "disk_gib",
  "forwarded_ports",
  "egress",
  "forward_agent",
  "parameters",
  "plugins",
];

// The daemon's wording for a launch request (api/validate.go), so the UI shows the same reasons.
const NAME_REASON =
  "must start with a letter or digit and contain only letters, digits, '_', '.' and '-' (at most 63 characters)";
// The ports the daemon keeps for itself: its UI and the Incus API.
const RESERVED_PORTS = [PORT, 8443];
function checkLaunch(body) {
  const fields = Object.keys(body)
    .filter((k) => !LAUNCH_FIELDS.includes(k))
    .map((k) => ({ pointer: `/${k}`, reason: `unknown field "${k}"` }));
  const bad = (pointer, reason, code) => fields.push({ pointer, reason, ...(code ? { code } : {}) });
  if (body.name === undefined || body.name === "") bad("/name", "required");
  else if (typeof body.name !== "string" || !/^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$/.test(body.name))
    bad("/name", NAME_REASON);
  const int = (key, min) => {
    if (body[key] === undefined) return;
    if (!Number.isInteger(body[key])) bad(`/${key}`, "must be an integer");
    else if (body[key] < min) bad(`/${key}`, `must be at least ${min}`);
  };
  int("cpus", 1);
  int("memory_mib", 64);
  int("disk_gib", 1);
  if (body.forwarded_ports !== undefined && !Array.isArray(body.forwarded_ports))
    bad("/forwarded_ports", "must be a list");
  const seen = new Set();
  for (const [i, p] of (Array.isArray(body.forwarded_ports) ? body.forwarded_ports : []).entries()) {
    const at = `/forwarded_ports/${i}`;
    if (p?.type === undefined) bad(`${at}/type`, "required");
    else if (p.type !== "forwarded_port") bad(`${at}/type`, "must be forwarded_port");
    for (const k of ["guest", "host"]) {
      if (!Number.isInteger(p?.[k])) bad(`${at}/${k}`, "must be an integer");
      else if (p[k] < 1) bad(`${at}/${k}`, "must be at least 1");
      else if (p[k] > 65535) bad(`${at}/${k}`, "must be at most 65535");
    }
    if (p?.protocol !== undefined && !["tcp", "udp"].includes(p.protocol))
      bad(`${at}/protocol`, "must be one of: tcp, udp");
    const proto = p?.protocol ?? "tcp";
    if (RESERVED_PORTS.includes(p?.host))
      bad(`${at}/host`, `port ${p.host} is reserved for the web UI or the Incus API`);
    const key = `${p?.host}/${proto}`;
    if (seen.has(key))
      bad(`${at}/host`, `host port ${key} is already forwarded by /machines/0/networks/${[...seen].indexOf(key)}`);
    seen.add(key);
  }
  if (body.egress !== undefined) checkEgress(body.egress, bad);
  if (body.forward_agent !== undefined && typeof body.forward_agent !== "boolean")
    bad("/forward_agent", "must be true or false");
  return fields;
}

// The egress object of a launch (api/validate.go validateEgress): what the form can get wrong, with the daemon's pointers and codes.
function checkEgress(e, bad) {
  if (e === null || typeof e !== "object" || Array.isArray(e)) return bad("/egress", "must be an object");
  const ISO = ["none", "peers", "alone"];
  for (const k of Object.keys(e))
    if (!["isolation", "via", "peer_network", "proxy_port", "ask", "allow", "bytes_per_second"].includes(k))
      bad(`/egress/${k}`, `unknown field "${k}"`);
  const rank = (i) => ISO.indexOf(i ?? "none");
  const set = egress.settings();
  const iso = e.isolation ?? ISO[rank(set.force_isolation)];
  if (e.isolation !== undefined && !ISO.includes(e.isolation))
    bad("/egress/isolation", "must be one of: none, peers, alone");
  else if (e.isolation !== undefined && rank(e.isolation) < rank(set.force_isolation))
    bad(
      "/egress/isolation",
      `the daemon isolates every machine at least as ${set.force_isolation} (egress.force_isolation in its configuration); ${e.isolation} is weaker`,
      "isolation_forced",
    );
  if (e.peer_network !== undefined) {
    if (!["filtered", "routed", "open"].includes(e.peer_network))
      bad("/egress/peer_network", "must be one of: filtered, routed, open");
    else if (iso !== "peers")
      bad(
        "/egress/peer_network",
        `peer_network needs isolation peers: a machine with isolation ${iso} has no network of peers`,
      );
    else if (e.peer_network === "routed" && set.routed_unavailable)
      bad(
        "/egress/peer_network",
        `this computer cannot route between the machines of the isolated network: ${set.routed_unavailable}; use peer_network filtered (the default)... or open`,
        "egress_off",
      );
    else if (e.peer_network === "open" && set.allow_open_peers === false)
      bad(
        "/egress/peer_network",
        "the daemon's configuration does not allow open peers (egress.allow_open_peers is false): use filtered",
        "egress_off",
      );
  }
  if (e.via !== undefined) {
    if (!["proxy", "transparent", "none"].includes(e.via))
      bad("/egress/via", "must be one of: proxy, transparent, none");
    else if (iso === "none")
      bad("/egress/via", "via needs isolation peers or alone: a machine that is not isolated has the host's network");
    else if (e.via === "transparent" && iso !== "peers")
      bad("/egress/via", "transparent needs a network card: use isolation peers");
    else if (e.via !== "none" && (!egress.enabled() || !set.allow_via.includes(e.via)))
      bad(
        "/egress/via",
        `the daemon's configuration does not allow the way out ${e.via} (egress.enabled and egress.allow_via)`,
        "egress_off",
      );
    else if (e.via === "transparent" && egress.helper().state !== "ok")
      bad(
        "/egress/via",
        `the transparent way out is not available on this computer: ${egress.helper().message ?? egress.helper().state}; use via proxy or none`,
        "egress_off",
      );
  }
  if (e.ask !== undefined && typeof e.ask !== "boolean") bad("/egress/ask", "must be true or false");
  if (e.bytes_per_second !== undefined) {
    const b = e.bytes_per_second;
    if (!Number.isInteger(b) || b < 1024 || b > 2 ** 40)
      bad("/egress/bytes_per_second", "must be between 1024 and 1099511627776");
    else if (iso === "none")
      bad(
        "/egress/bytes_per_second",
        "bytes_per_second needs isolation peers or alone: a machine that is not isolated has the host's network and no way out to limit",
      );
    else if (e.via === "none")
      bad(
        "/egress/bytes_per_second",
        "bytes_per_second limits what goes through the host, and via is none: nothing does",
      );
  }
  if (e.allow !== undefined) {
    if (!Array.isArray(e.allow)) return bad("/egress/allow", "must be a list");
    if (iso === "none")
      bad(
        "/egress/allow",
        "allow needs isolation peers or alone: a machine that is not isolated is not held back by rules",
      );
    for (const [i, r] of e.allow.entries()) {
      const at = `/egress/allow/${i}`;
      if (typeof r?.host !== "string" || r.host === "") bad(`${at}/host`, "required");
      else if (/\s/.test(r.host)) bad(`${at}/host`, "is not a name, an address or a pattern");
      else if (/^(10\.|127\.|192\.168\.)|^localhost$/.test(r.host))
        bad(
          `${at}/host`,
          `${r.host} is a private address: it can never be reached, whatever a rule says`,
          "egress_refused_destination",
        );
      else if (set.cap_set && r.host === "*")
        bad(`${at}/host`, "the daemon's cap does not allow every destination", "egress_cap");
      for (const [j, p] of (r?.ports ?? []).entries())
        if (!Number.isInteger(p) || p < 1 || p > 65535) bad(`${at}/ports/${j}`, "must be between 1 and 65535");
    }
  }
}

// What the daemon answers with: "invalid request: /name: required", or a count when there are several.
const invalid = (res, fields) =>
  apiError(
    res,
    400,
    `invalid request: ${fields.length === 1 ? `${fields[0].pointer}: ${fields[0].reason}` : `${fields.length} problems`}`,
    { fields },
  );

/** The `up` of a machine that a launch or an added machine made: the image, the machine, its start, and what the daemon reports after. */
function startLaunchedUp(env, m, box, reported) {
  return startOperation("up", env.name, [m.name], async (ctx) => {
    ctx.step(m.name, `Creating ${m.name} from ${box.name}`);
    await download(ctx, m.name, "Preparing the image");
    ctx.step(m.name, "Creating the machine");
    await sleep(400);
    m.state = "poweroff";
    m.created_at = now();
    m.instance = `${env.name}-${m.name}`;
    pushEnv(env);
    ctx.step(m.name, "Starting");
    await sleep(600);
    if (m.name.startsWith("fail")) {
      m.state = "error";
      m.error = "The instance failed to start: no space left on device.";
      pushEnv(env);
      throw new Error(`${m.name}: the first start failed: no space left on device.`);
    }
    if (box.type === "vm") {
      ctx.step(m.name, "The image restarts itself once on its first start, so this takes longer");
      await sleep(2500);
      ctx.step(m.name, "Starting again");
      await sleep(600);
    }
    m.state = "running";
    m.ports = reported;
    m.addresses = ["10.20.30.40"];
    pushEnv(env);
    ctx.step(m.name, "Waiting for the network");
    await sleep(400);
    // The guest agent reports a little after the machine is up.
    ctx.step(m.name, "Waiting for the guest agent");
    await sleep(cfg.agent_delay ?? 1200);
    m.agent = { version: "0.4.2", current: true };
    pushEnv(env);
  });
}

async function launchBox(req, res, id) {
  if (!/^[0-9a-f]{12,64}$/.test(id)) return invalid(res, [{ pointer: "/id", reason: "not a valid box id" }]);
  const body = await readBody(req);
  if (!body) return apiError(res, 400, "The request body isn't valid JSON.");
  const fields = checkLaunch(body);
  if (fields.length) return invalid(res, fields);
  const box = state.boxes.find((b) => b.id === id);
  if (!box) return apiError(res, 404, `no box with id "${id}"`);
  const wrong = [];
  catalog.checkParameters(box.parameters, body.parameters, (pointer, reason) => wrong.push({ pointer, reason }));
  if (wrong.length) return invalid(res, wrong);
  // 501, as the Incus engine answers it. The checks run in the daemon's order: the box, the host, then the name.
  if (box.type === "vm" && cfg.vm === false) {
    return apiError(
      res,
      501,
      `this host can't run virtual machines (no KVM or no QEMU in Incus); the box "${box.name}" is a virtual machine`,
    );
  }
  if (envByName(body.name)) return apiError(res, 409, `environment "${body.name}" already exists`);
  // The plugins are checked before anything is made, and turned on after the environment is stored and before its machine starts.
  if (body.plugins !== undefined && plugins.launchCheck(res, body.name, body.plugins)) return;
  // The daemon reports ports once the machine runs, so they are held back until then.
  const ports = (body.forwarded_ports ?? []).map((p) => ({
    guest: p.guest,
    host: p.host,
    host_ip: p.host_ip ?? "127.0.0.1",
    protocol: p.protocol ?? "tcp",
    corrected: false,
  }));
  const m = makeMachine(body.name, {
    env: body.name,
    state: "not_created",
    box: box.name,
    type: box.type,
    launched: true,
    cpus: body.cpus,
    memory_mib: body.memory_mib,
    disk_gib: body.disk_gib,
    ports,
  });
  const reported = m.ports;
  m.ports = [];
  const env = {
    name: body.name,
    launched_from: box.name,
    spec_updated_at: now(),
    host_steps: false,
    machines: [m],
  };
  state.environments.push(env);
  if (body.plugins?.length) plugins.launched(env.name, body.plugins);
  if (body.egress) egress.launched(env.name, m.name, body.egress);
  if (body.forward_agent) sshagent.launched(env.name, m.name, body);
  const op = startLaunchedUp(env, m, box, reported);
  pushEnv(env);
  return sync(res, op, 202);
}

/**
 * `POST /environments/{env}/:add-machine`: one more machine in an environment that a launch made, brought up alone. As the daemon answers:
 * 409 `machines_from_vagrantfile` for a Vagrantfile's environment, 400 naming the field otherwise. A machine whose first start fails stays.
 * The plugins' machine lists are not changed here (`plugin_machines` is checked for its shape only).
 */
async function addMachine(req, res, env) {
  const body = await readBody(req);
  if (!body) return apiError(res, 400, "The request body isn't valid JSON.");
  if (env.project_path)
    return apiError(res, 409, "its machines come from its Vagrantfile: add the machine there and run `wei up`", {
      code: "machines_from_vagrantfile",
    });
  if (!env.launched_from)
    return apiError(res, 409, "only an environment that a launch made takes a machine this way", {
      code: "environment_not_launched",
    });
  const { box: boxId, plugin_machines: joins, ...rest } = body;
  const fields = checkLaunch(rest);
  if (boxId === undefined || boxId === "") fields.push({ pointer: "/box", reason: "required" });
  if (joins !== undefined && !Array.isArray(joins))
    fields.push({ pointer: "/plugin_machines", reason: "must be a list" });
  if (!fields.some((f) => f.pointer === "/name") && env.machines.some((m) => m.name === rest.name))
    fields.push({ pointer: "/name", reason: `${env.name} has a machine named ${rest.name}` });
  if (fields.length) return invalid(res, fields);
  const box = state.boxes.find((b) => b.id === boxId);
  if (!box) return apiError(res, 404, `no box with id "${boxId}"`);
  const wrong = [];
  catalog.checkParameters(box.parameters, rest.parameters, (pointer, reason) => wrong.push({ pointer, reason }));
  if (wrong.length) return invalid(res, wrong);
  if (box.type === "vm" && cfg.vm === false)
    return apiError(res, 501, `this host can't run virtual machines; the box "${box.name}" is a virtual machine`);
  const ports = (rest.forwarded_ports ?? []).map((p) => ({
    guest: p.guest,
    host: p.host,
    host_ip: p.host_ip ?? "127.0.0.1",
    protocol: p.protocol ?? "tcp",
    corrected: false,
  }));
  const m = makeMachine(rest.name, {
    env: env.name,
    state: "not_created",
    box: box.name,
    type: box.type,
    launched: true,
    cpus: rest.cpus,
    memory_mib: rest.memory_mib,
    disk_gib: rest.disk_gib,
    ports,
  });
  const reported = m.ports;
  m.ports = [];
  env.machines.push(m);
  env.spec_updated_at = now();
  if (rest.egress) egress.launched(env.name, m.name, rest.egress);
  if (rest.forward_agent) sshagent.launched(env.name, m.name, rest);
  const op = startLaunchedUp(env, m, box, reported);
  pushEnv(env);
  return sync(res, op, 202);
}

// ---- request routing -------------------------------------------------------
async function readBody(req) {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const raw = Buffer.concat(chunks).toString("utf8");
  if (!raw) return {};
  try {
    return JSON.parse(raw);
  } catch {
    return null;
  }
}

/** What the daemon says of a list of suggested plugins: built-in names only (the mock ships certs and gossip), each once, at most 8. */
function suggestedErrors(list) {
  if (!Array.isArray(list)) return [{ pointer: "/suggested_plugins", reason: "must be an array" }];
  if (list.length > 8) return [{ pointer: "/suggested_plugins", reason: "must have at most 8 item(s)" }];
  const out = [];
  list.forEach((n, i) => {
    if (list.indexOf(n) !== i) out.push({ pointer: `/suggested_plugins/${i}`, reason: `${n} is listed twice` });
    else if (!["certs", "gossip"].includes(n))
      out.push({
        pointer: `/suggested_plugins/${i}`,
        reason: `${n} is not a plugin that ships with this daemon (only built-in plugins can be suggested; it has: certs, gossip)`,
      });
  });
  return out;
}

function unknownFields(body, allowed) {
  return Object.keys(body)
    .filter((k) => !allowed.includes(k))
    .map((k) => ({ pointer: `/${k}`, reason: "unknown field" }));
}

function authorized(req) {
  const h = req.headers.authorization ?? "";
  const t = h.startsWith("Bearer ") ? h.slice(7) : "";
  const exp = sessions.get(t);
  return exp !== undefined && exp > Date.now();
}

function hostOK(req) {
  const host = (req.headers.host ?? "").replace(/:\d+$/, "");
  if (!["127.0.0.1", "localhost", "[::1]"].includes(host)) return false;
  const origin = req.headers.origin;
  return !origin || origin === `http://${req.headers.host}`;
}

async function handleAPI(req, res, url) {
  const path = url.pathname.slice(BASE.length) || "/";
  const method = req.method;
  const seg = path.split("/").filter(Boolean).map(decodeURIComponent);

  if (method === "POST" && path === "/sessions") {
    const body = await readBody(req);
    const tok = body?.login_token;
    if (!tok || !loginTokens.has(tok)) return apiError(res, 401, "The login link is invalid, used or expired.");
    if (STRICT || tok !== "dev") loginTokens.delete(tok);
    const token = randomBytes(24).toString("base64url");
    const exp = Date.now() + 12 * 3600_000;
    sessions.set(token, exp);
    return sync(res, { token, expires_at: new Date(exp).toISOString() });
  }
  // A link that a browser follows to save a volume's export has no session header: its token stands in (see mock/volumes.mjs).
  if (
    method === "GET" &&
    seg.length === 5 &&
    seg[0] === "environments" &&
    seg[2] === "volumes" &&
    seg[4] === "export" &&
    url.searchParams.has("token")
  )
    return volumes.exportByToken(res, seg[1], seg[3], url.searchParams.get("token") ?? "");
  if (!authorized(req)) return apiError(res, 401, "Missing or expired session.");

  if (method === "DELETE" && path === "/sessions/current") {
    sessions.delete((req.headers.authorization ?? "").slice(7));
    return sync(res, null);
  }
  if (method === "GET" && path === "/") {
    return sync(res, serverInfo());
  }
  if (method === "GET" && path === "/events") {
    if (cfg.events_down) return apiError(res, 503, "The event stream is paused (mock).");
    res.writeHead(200, {
      "Content-Type": "text/event-stream",
      "Cache-Control": "no-store",
      Connection: "keep-alive",
    });
    sendSnapshot(res);
    stateClients.add(res);
    const ping = setInterval(() => res.write(": ping\n\n"), 15000);
    req.on("close", () => {
      clearInterval(ping);
      stateClients.delete(res);
    });
    return;
  }
  // before the usage figures: `.../telemetry/metrics` also ends in /metrics
  if (/\/telemetry\//.test(path) && (await telemetry.handle(req, res, path, method, url))) return;
  if (
    (path.endsWith("/metrics") || path.endsWith("/metrics/trend")) &&
    (await metrics.handle(req, res, path, method, url))
  )
    return;
  if (
    (path === "/tailnet" ||
      path === "/tailnet/auth-key" ||
      path.endsWith("/tailnet") ||
      path.endsWith("/tailnet/auth-key") ||
      path.endsWith("/tailnet/members") ||
      path.endsWith("/tailnet/default") ||
      /\/tailnet\/funnel\/[^/]+(\/decline)?$/.test(path)) &&
    (await tailnet.handle(req, res, path, method))
  )
    return;
  if (/^\/environments\/[^/]+\/certs(\/|$)/.test(path) && (await certs.handle(req, res, path, method, url))) return;
  if (/^\/environments\/[^/]+\/gossip(\/|$)/.test(path) && (await gossip.handle(req, res, path, method))) return;
  // The plugin's own endpoints (status, log, diff), asked for with the plugin call route.
  {
    const g = path.match(/^\/environments\/([^/]+)\/plugins\/gossip\/:call$/);
    if (g && method === "POST") {
      const env = decodeURIComponent(g[1]);
      if (plugins.isOn(env, "gossip")) {
        const body = await readBody(req);
        if (body?.method === "GET" && typeof body.path === "string") return sync(res, gossip.pluginCall(env, body));
      }
    }
  }
  {
    const g = path.match(/^\/environments\/([^/]+)\/plugins\/jobs\/:call$/);
    if (g && method === "POST") {
      const env = decodeURIComponent(g[1]);
      if (plugins.isOn(env, "jobs")) {
        const body = await readBody(req);
        if (typeof body?.method === "string" && typeof body.path === "string")
          return sync(res, jobs.pluginCall(env, body));
      }
    }
  }
  if ((path === "/egress" || /\/egress(\/|$)/.test(path)) && (await egress.handle(req, res, path, method, url))) return;
  if ((path === "/ssh-agent" || /\/ssh-agent(\/|$)/.test(path)) && (await sshagent.handle(req, res, path, method, url)))
    return;
  if (/(^|\/)introspection(\/|$)/.test(path) && (await introspection.handle(req, res, path, method, url))) return;
  if (/(^\/incus-config\/|\/incus-config(\/|$))/.test(path) && (await incuscfg.handle(req, res, path, method))) return;
  if (path === "/changes" && (await changes.handle(req, res, path, method, url))) return;
  if (path.startsWith("/box-catalog") && (await catalog.handle(req, res, path, method))) return;
  if ((path === "/usb" || /\/usb(\/|$)/.test(path)) && (await usb.handle(req, res, path, method))) return;
  if (
    /\/(volumes|volume-requests|volume-import)(\/|$)/.test(path) &&
    (await volumes.handle(req, res, path, method, url))
  )
    return;
  if (
    (path === "/plugins" ||
      /\/plugins(\/|$)/.test(path) ||
      path === "/config/plugins" ||
      path.startsWith("/plugin-packages") ||
      path.startsWith("/plugin-trust")) &&
    (await plugins.handle(req, res, path, method))
  )
    return;
  if (/\/logs(\/(status|follow|settings))?$/.test(path) && (await logs.handle(req, res, path, method, url))) return;
  if (
    (path.startsWith("/terminal-sessions") || path.startsWith("/mcp/tokens") || path.startsWith("/mcp/screens")) &&
    (await ai.handle(req, res, path, method))
  )
    return;
  if (path === "/environments" && method === "GET") {
    const list = state.environments.map(publicEnv); // what is true now; it may arrive after what happens next (a slow network)
    if (cfg.list_delay_ms) await new Promise((r) => setTimeout(r, cfg.list_delay_ms));
    return sync(res, list);
  }

  if (path === "/boxes") {
    if (method === "GET") return sync(res, state.boxes);
    if (method === "POST") {
      const body = await readBody(req);
      if (!body) return apiError(res, 400, "The request body isn't valid JSON.");
      const fields = unknownFields(body, [
        "name",
        "type",
        "version",
        "url",
        "upload",
        "checksum_sha256",
        "force",
        "suggested_plugins",
      ]);
      if (body.suggested_plugins !== undefined) fields.push(...suggestedErrors(body.suggested_plugins));
      if (!body.name) fields.push({ pointer: "/name", reason: "A name is required." });
      if (body.url && !String(body.url).startsWith("https://"))
        fields.push({
          pointer: "/url",
          reason: "The address must start with https://.",
        });
      if (body.url && body.upload)
        fields.push({
          pointer: "/upload",
          reason: "Give either url or upload, not both.",
        });
      if (fields.length) return apiError(res, 400, "The box request is invalid.", { fields });
      if (state.boxes.some((b) => b.name === body.name) && !body.force)
        return apiError(res, 409, `Box ${body.name} is already added. Replace it to add it again.`);
      const op = startOperation("box_add", undefined, [], async (ctx) => {
        ctx.step(undefined, `Fetching ${body.name}`);
        await download(ctx, undefined, "Downloading box");
        ctx.step(undefined, "Importing the image");
        await sleep(400);
        if (!ctx.live) return;
        state.boxes = state.boxes.filter((b) => b.name !== body.name);
        state.boxes.push({
          id: randomBytes(32).toString("hex"),
          name: body.name,
          type: body.type ?? "container",
          version: body.version,
          size_bytes: 150_000_000,
          added_at: now(),
          ...(body.suggested_plugins?.length ? { suggested_plugins: body.suggested_plugins } : {}),
        });
        broadcast({ kind: "boxes" });
      });
      return sync(res, op, 202);
    }
  }
  if (seg[0] === "keyboard-layouts" && seg.length === 1 && method === "GET") return sync(res, KEYBOARD_LAYOUTS);
  if (seg[0] === "boxes" && seg.length === 3 && seg[2] === "suggested-plugins" && method === "PUT") {
    const box = state.boxes.find((b) => b.id === seg[1]);
    if (!box) return apiError(res, 404, "No such box.");
    const body = await readBody(req);
    const fields = unknownFields(body ?? {}, ["suggested_plugins"]);
    if (!body || body.suggested_plugins === undefined)
      fields.push({ pointer: "/suggested_plugins", reason: "required" });
    else fields.push(...suggestedErrors(body.suggested_plugins));
    if (fields.length) return apiError(res, 400, "The request is invalid.", { fields });
    for (const b of state.boxes.filter((x) => x.name === box.name)) {
      if (body.suggested_plugins.length) b.suggested_plugins = [...body.suggested_plugins];
      else delete b.suggested_plugins;
    }
    broadcast({ kind: "boxes" });
    return sync(res, box);
  }
  if (seg[0] === "boxes" && seg.length === 3 && seg[2] === ":launch" && method === "POST")
    return launchBox(req, res, seg[1]);
  if (seg[0] === "boxes" && seg.length === 2 && method === "DELETE") {
    const box = state.boxes.find((b) => b.id === seg[1]);
    if (!box) return apiError(res, 404, "No such box.");
    const op = startOperation("box_remove", undefined, [], async (ctx) => {
      ctx.step(undefined, `Removing ${box.name}`);
      await sleep(500);
      if (!ctx.live) return;
      state.boxes = state.boxes.filter((b) => b !== box);
      broadcast({ kind: "boxes" });
    });
    return sync(res, op, 202);
  }
  if (seg[0] === "uploads" && seg.length >= 2 && (seg[1] === "sessions" || seg[2] === "windows"))
    return windows.handleUploads(req, res, seg, url);
  if (seg[0] === "boxes" && seg.length === 2 && seg[1] === ":create" && method === "POST") {
    // One route for two sources: a Windows box from an uploaded ISO, and a box of the catalog.
    const body = await readBody(req);
    if (body?.catalog) return catalog.build(res, body);
    return windows.create(req, res, body);
  }
  if (path === "/uploads" && method === "POST") {
    for await (const _ of req);
    return sync(res, { id: randomBytes(32).toString("hex"), size: 0 });
  }

  if (path === "/operations" && method === "GET") {
    const env = url.searchParams.get("environment");
    const machine = url.searchParams.get("machine");
    const limit = Number(url.searchParams.get("limit") ?? 50);
    const refuse = (pointer, reason) =>
      apiError(res, 400, `invalid request: ${pointer}: ${reason}`, {
        fields: [{ pointer, reason }],
      });
    if (!Number.isInteger(limit) || limit < 1 || limit > 500)
      return refuse("/limit", "must be an integer from 1 to 500");
    if (machine && !/^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$/.test(machine)) return refuse("/machine", "not a valid name");
    if (machine && !env) return refuse("/environment", "needed with machine: a machine is named in an environment");
    // Newest first by time (a test may seed older ones), the later started first among equals.
    let list = [...ops.values()]
      .map((r) => r.op)
      .reverse()
      .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at));
    if (env) list = list.filter((o) => o.environment === env);
    // The machine filter comes before the limit, as the daemon's.
    if (machine) list = list.filter((o) => (o.machines ?? []).includes(machine));
    return sync(res, list.slice(0, limit));
  }
  if (seg[0] === "operations" && seg.length >= 2) {
    const rec = ops.get(seg[1]);
    if (!rec)
      return (
        trace(
          `op ${seg[1].slice(0, 8)} is not known (ops now: ${[...ops.keys()].map((k) => k.slice(0, 8)).join(",")})`,
        ),
        apiError(res, 404, "No such operation.")
      );
    if (seg.length === 2 && method === "GET") return sync(res, rec.op);
    if (seg.length === 2 && method === "DELETE") {
      if (rec.op.status !== "running") return apiError(res, 409, "The operation has already finished.");
      rec.cancel();
      return sync(res, rec.op, 202);
    }
    if (seg[2] === "events" && method === "GET") return streamOperation(req, res, rec);
  }

  if (seg[0] === "environments" && seg.length >= 2) return handleEnvironment(req, res, url, seg);
  return apiError(res, 404, "No such endpoint.");
}

function streamOperation(req, res, rec) {
  trace(`op stream open ${rec.op.id.slice(0, 8)}`);
  res.on("close", () => trace(`op stream close ${rec.op.id.slice(0, 8)}`));
  res.writeHead(200, {
    "Content-Type": "text/event-stream",
    "Cache-Control": "no-store",
  });
  const send = (e, id) => res.write(`id: ${id}\nevent: ${e.kind}\ndata: ${JSON.stringify(e)}\n\n`);
  const after = Number(req.headers["last-event-id"] ?? 0) || 0;
  rec.events.slice(after).forEach((e, i) => send(e, after + i + 1));
  if (rec.op.status !== "running" && rec.events.at(-1)?.kind === "done") return res.end();
  const sub = (e, id) => {
    send(e, id);
    if (e.kind === "done") res.end();
  };
  rec.subs.add(sub);
  req.on("close", () => rec.subs.delete(sub));
}

const ACTIONS = ["up", "halt", "reload", "suspend", "resume", "destroy", "provision"];
const ALLOWED = {
  up: ["machines", "provision", "only", "parallel", "restart_app"],
  reload: ["machines", "provision", "only", "parallel"],
  provision: ["machines", "only", "parallel"],
  halt: ["machines", "force", "parallel"],
  destroy: ["machines", "force", "parallel"],
  suspend: ["machines"],
  resume: ["machines"],
};

async function handleEnvironment(req, res, url, seg) {
  const env = envByName(seg[1]);
  const method = req.method;
  if (!env) return apiError(res, 404, `no environment named "${seg[1]}"`);
  if (seg.length === 2) {
    if (method === "GET") return sync(res, publicEnv(env));
    if (method === "DELETE") {
      const choice = url.searchParams.get("volumes") ?? undefined;
      if (choice !== undefined && !["keep", "delete"].includes(choice))
        return apiError(res, 400, "invalid request: /volumes: not keep or delete", {
          fields: [{ pointer: "/volumes", reason: "not keep or delete" }],
        });
      const need = volumes.environmentRemoving(env.name, choice);
      if (need) return apiError(res, 400, `invalid request: ${need.pointer}: ${need.reason}`, { fields: [need] });
      if (env.machines.some((m) => m.state !== "not_created"))
        return apiError(res, 409, "The environment still has machines.");
      volumes.environmentRemoved(env.name, choice);
      state.environments = state.environments.filter((e) => e !== env);
      broadcast({ kind: "environment_removed", name: env.name });
      return sync(res, null);
    }
  }
  if (seg[2] === "spec" && method === "GET") {
    return sync(res, {
      // A launched machine has no project folder; its stored owner is the default, as the daemon stores it.
      ...(env.project_path
        ? { project_path: env.project_path, owner: { uid: 1000, gid: 1000 } }
        : { owner: { uid: 1000, gid: 1000 } }),
      machines: env.machines.filter((m) => !m.orphaned).map((m) => (m.launched ? withoutEmpty(m.spec) : m.spec)),
      host_steps: env.host_step_list,
    });
  }
  if (seg[2] === ":add-machine" && seg.length === 3 && method === "POST") return addMachine(req, res, env);
  if (seg[2]?.startsWith(":") && method === "POST") {
    const action = seg[2].slice(1);
    if (!ACTIONS.includes(action)) return apiError(res, 404, "No such action.");
    const body = await readBody(req);
    if (!body) return apiError(res, 400, "The request body isn't valid JSON.");
    if (lifecycle.checkUp(res, action, body)) return;
    const fields = unknownFields(body, ALLOWED[action]);
    if (body.only && !Array.isArray(body.only)) fields.push({ pointer: "/only", reason: "Must be a list of names." });
    const names = body.machines?.length
      ? body.machines
      : env.machines.filter((m) => !m.orphaned || action === "destroy").map((m) => m.name);
    for (const [i, n] of names.entries())
      if (!env.machines.some((m) => m.name === n))
        fields.push({
          pointer: `/machines/${i}`,
          reason: `No machine named ${n}.`,
        });
    if (fields.length) return apiError(res, 400, "The request is invalid.", { fields });
    const targets = names.map((n) => env.machines.find((m) => m.name === n));
    const busy = targets.find((m) => m.operation);
    if (busy) return apiError(res, 409, `${busy.name} is busy with another operation.`, { operation: busy.operation });
    const op = startOperation(action, env.name, names, async (ctx) => {
      await actionScripts[action](ctx, body, targets);
      if (action === "up") lifecycle.afterUp(env, targets, body);
    });
    return sync(res, op, 202);
  }
  if (seg[2] === "snapshots") return handleEnvSnapshots(req, res, env, seg);
  if (seg[2] === "machines" && seg.length >= 4) return handleMachine(req, res, url, env, seg);
  return apiError(res, 404, "No such endpoint.");
}

// ---- environment-wide snapshots ----------------------------------------------
const SNAPSHOT_NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$/;
/** Answers 400 and returns true when the name can't be used. */
const badSnapshotName = (res, name) => {
  const reason = name.startsWith("provision-tmp-")
    ? ["The snapshot name is reserved.", "Names starting with provision-tmp- are reserved."]
    : !SNAPSHOT_NAME.test(name) && [
        "The snapshot name is invalid.",
        "Use letters, digits, dots, dashes and underscores.",
      ];
  if (reason)
    apiError(res, 400, reason[0], {
      fields: [{ pointer: "/snapshot", reason: reason[1] }],
    });
  return !!reason;
};
const exists = (m) => m.state !== "not_created";

function listEnvSnapshots(env) {
  const present = env.machines.filter(exists);
  const groups = new Map();
  for (const m of present) {
    for (const s of m.snapshots) {
      const g = groups.get(s.name) ?? [];
      g.push({ name: m.name, created_at: s.created_at });
      groups.set(s.name, g);
    }
  }
  return [...groups]
    .map(([name, machines]) => ({
      name,
      created_at: machines
        .map((x) => x.created_at)
        .sort()
        .at(-1),
      complete: machines.length === present.length,
      machines,
    }))
    .sort((a, b) => a.created_at.localeCompare(b.created_at));
}

async function handleEnvSnapshots(req, res, env, seg) {
  const method = req.method;
  if (seg.length === 3) {
    if (method !== "GET") return apiError(res, 404, "No such endpoint.");
    return sync(res, listEnvSnapshots(env));
  }
  const name = seg[3];
  const restore = seg[4] === ":restore";
  if (seg.length > 5 || (seg.length === 5 && !restore)) return apiError(res, 404, "No such endpoint.");
  if (badSnapshotName(res, name)) return;
  const body = restore || method === "PUT" ? await readBody(req) : {};
  if (!body) return apiError(res, 400, "The request body isn't valid JSON.");
  const present = env.machines.filter(exists);
  const withSnap = (m) => m.snapshots.some((s) => s.name === name);
  const busy = (list) => {
    const b = list.find((m) => m.operation);
    return (
      b &&
      apiError(res, 409, `${b.name} is busy with another operation.`, {
        operation: b.operation,
      })
    );
  };

  if (method === "PUT" && !restore) {
    const fields = unknownFields(body, ["machines", "force", "pause"]);
    if (body.force !== undefined && typeof body.force !== "boolean")
      fields.push({ pointer: "/force", reason: "Must be true or false." });
    if (body.pause !== undefined && typeof body.pause !== "boolean")
      fields.push({ pointer: "/pause", reason: "Must be true or false." });
    if (body.machines !== undefined && !Array.isArray(body.machines))
      fields.push({ pointer: "/machines", reason: "Must be a list of names." });
    if (fields.length) return apiError(res, 400, "The request is invalid.", { fields });
    if (!present.length) return apiError(res, 409, "No machine exists, so there is nothing to snapshot.");
    let targets = present;
    if (body.machines?.length) {
      const missing = body.machines.filter((n) => !present.some((m) => m.name === n));
      if (missing.length) return apiError(res, 409, `These machines don't exist: ${missing.join(", ")}.`);
      targets = present.filter((m) => body.machines.includes(m.name));
    }
    const clash = targets.filter(withSnap);
    if (clash.length && !body.force) {
      return apiError(
        res,
        409,
        `Snapshot ${name} already exists on ${clash.map((m) => m.name).join(", ")}. Replace it to overwrite.`,
      );
    }
    const b = busy(targets);
    if (b) return b;
    const pause = body.pause ?? true;
    return sync(
      res,
      startOperation(
        "snapshot_save",
        env.name,
        targets.map((m) => m.name),
        async (ctx) => {
          const left = present.filter((m) => !targets.includes(m)).map((m) => m.name);
          if (left.length)
            ctx.emit({
              kind: "step",
              message: `Not covering ${left.join(", ")}`,
            });
          const paused = pause ? targets.filter((m) => m.state === "running") : [];
          for (const m of paused) {
            ctx.step(m.name, "Pausing");
            await sleep(150);
          }
          const made = [];
          let problem;
          try {
            for (const m of targets) {
              if (ctx.cancelled) break;
              ctx.step(m.name, `Saving snapshot ${name}`);
              await sleep(500);
              if (m.state === "error")
                throw new Error(`${m.name}: the instance is in an error state and can't be snapshotted.`);
              made.push({
                m,
                snap: { name, created_at: now(), stateful: false },
              });
            }
          } catch (e) {
            problem = e;
          }
          for (const m of paused) {
            ctx.step(m.name, "Resuming");
            await sleep(100);
          }
          if (problem || ctx.cancelled) {
            // All or nothing: nothing was swapped in yet, so the old snapshots that force would replace stay.
            for (const { m } of made) ctx.step(m.name, `Removing the new snapshot ${name}`);
            throw problem ?? new Error("cancelled");
          }
          for (const { m, snap } of made) m.snapshots = [...m.snapshots.filter((s) => s.name !== name), snap];
        },
      ),
      202,
    );
  }

  if (method === "DELETE" && !restore) {
    const have = present.filter(withSnap);
    if (!have.length) return apiError(res, 404, `No snapshot named ${name}.`);
    const b = busy(have);
    if (b) return b;
    return sync(
      res,
      startOperation(
        "snapshot_delete",
        env.name,
        have.map((m) => m.name),
        async (ctx) => {
          for (const m of have) {
            ctx.step(m.name, `Deleting snapshot ${name}`);
            await sleep(300);
            m.snapshots = m.snapshots.filter((s) => s.name !== name);
          }
        },
      ),
      202,
    );
  }

  if (method === "POST" && restore) {
    const fields = unknownFields(body, ["machines", "start", "provision"]);
    if (body.start !== undefined && typeof body.start !== "boolean")
      fields.push({ pointer: "/start", reason: "Must be true or false." });
    if (body.provision !== undefined && !["auto", "always", "never"].includes(body.provision))
      fields.push({
        pointer: "/provision",
        reason: "Must be auto, always or never.",
      });
    for (const [i, n] of (body.machines ?? []).entries())
      if (!env.machines.some((m) => m.name === n))
        fields.push({
          pointer: `/machines/${i}`,
          reason: `No machine named ${n}.`,
        });
    if (fields.length) return apiError(res, 400, "The request is invalid.", { fields });
    const targets = body.machines?.length ? present.filter((m) => body.machines.includes(m.name)) : present;
    if (!targets.length) return apiError(res, 409, "No machine exists, so there is nothing to restore.");
    const lacking = targets.filter((m) => !withSnap(m));
    if (lacking.length) {
      return apiError(
        res,
        409,
        `${lacking.map((m) => m.name).join(", ")} ${lacking.length === 1 ? "has" : "have"} no snapshot named ${name}. Name the machines to restore.`,
      );
    }
    const b = busy(targets);
    if (b) return b;
    return sync(
      res,
      startOperation(
        "snapshot_restore",
        env.name,
        targets.map((m) => m.name),
        async (ctx) => {
          for (const m of targets) {
            ctx.step(m.name, "Stopping");
            await sleep(300);
          }
          for (const m of targets) {
            ctx.step(m.name, `Restoring ${name}`);
            await sleep(500);
            m.state = "poweroff";
          }
          pushEnv(env);
          if (body.start === false) return;
          for (const m of targets) {
            ctx.step(m.name, "Starting");
            await sleep(300);
            m.state = "running";
          }
          pushEnv(env);
        },
      ),
      202,
    );
  }
  return apiError(res, 404, "No such endpoint.");
}

async function handleMachine(req, res, url, env, seg) {
  const method = req.method;
  const m = env.machines.find((x) => x.name === seg[3]);
  if (!m) return apiError(res, 404, `No machine named ${seg[3]}.`);
  if (seg.length === 4 && method === "GET") return sync(res, egress.decorate(seg[1], publicMachine(m)));
  const tail = seg[4];
  if ((tail === "ssh-config" || tail === "ssh-key") && method === "GET") {
    if (m.state !== "running") return apiError(res, 409, "The machine isn't running.");
    if (m.mock_ssh && !m.mock_ssh.server)
      return apiError(res, 409, `machine "${m.name}" has no SSH server: ${m.mock_ssh.detail ?? ""}`);
    // The key is given only by ssh-key, as in the daemon; ssh-config has none.
    if (tail === "ssh-key") {
      res.setHeader("Cache-Control", "no-store");
      return sync(res, {
        private_key:
          "-----BEGIN OPENSSH PRIVATE KEY-----\nbW9jayBrZXkgbm90IHJlYWw=\n-----END OPENSSH PRIVATE KEY-----\n",
      });
    }
    return sync(res, {
      host: "127.0.0.1",
      port: 2200 + env.machines.indexOf(m),
      user: "vagrant",
      host_keys: ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockHostKeyNotReal"],
      forward_agent: false,
    });
  }
  if (tail === "sign-in" && method === "GET") {
    // The password is given only here; the mock's own is made up (a Windows machine is set up with /__mock/signin).
    if (!m.console_sign_in?.has_password || !m.mock_password)
      return apiError(res, 409, "This machine has no password to give.", {
        code: "no_sign_in",
      });
    signInShows.push(Date.now());
    return sync(res, {
      user: m.console_sign_in.user,
      password: m.mock_password,
      state: m.console_sign_in.state,
    });
  }
  if (tail === ":reset-sign-in" && method === "POST") {
    // Takes the account back: a new password whatever the user has now, and automatic sign-in on. The answer is the state, never
    // the password. The refusals are the daemon's (internal/engine/incusengine/signin.go ResetSignIn); /__mock/signin's
    // `reset_refused` is what the agent's side says when it can't be reached or can't set it.
    if (!m.console_sign_in)
      return apiError(res, 409, `machine "${m.name}" is not a Windows machine`, { code: "no_sign_in" });
    if (m.state !== "running") return apiError(res, 409, `machine "${m.name}" is not running`);
    if (m.operation) return apiError(res, 409, `machine "${m.name}" is busy with an operation; try again when it ends`);
    if (m.mock_reset_refused) return apiError(res, 409, m.mock_reset_refused);
    signInResets.push(`${env.name}/${m.name}`);
    m.mock_password = `Reset-Mock-pw-${signInResets.length}-x`;
    m.console_sign_in = {
      user: m.console_sign_in.user,
      state: "on",
      has_password: true,
    };
    pushEnv(env);
    return sync(res, m.console_sign_in);
  }
  if (tail === ":restart-app" && method === "POST" && seg.length === 5) return lifecycle.restart(req, res, env, m);
  if (tail === ":update-agent" && method === "POST") {
    // "Update now": the answer is the state after the call; /__mock/agent-update sets a machine's state and what the next call does.
    const body = (await readBody(req)) ?? {};
    if (m.state !== "running") return apiError(res, 409, "The machine isn't running.");
    if (m.mock_terminal_open && !body.force)
      return apiError(
        res,
        409,
        "A terminal is open on this machine and replacing its guest agent may end it: close the terminal, or ask again with force.",
        { code: "terminal_open" },
      );
    agentUpdateCalls.push({
      env: env.name,
      machine: m.name,
      force: !!body.force,
    });
    const next = m.mock_update_result ?? { state: "updating" };
    m.agent = {
      ...(m.agent ?? { version: "0.4.2" }),
      current: next.state === "current",
      update: next,
    };
    pushEnv(env);
    return sync(res, next);
  }
  if (tail === "web-terminals" && (await webterms.handle(req, res, env, m, seg))) return;
  if (tail === "screens" && seg[6] === "type-password" && method === "POST") {
    // The daemon types the password on the console; the answer says only that it did.
    if (!m.console_sign_in?.has_password || !m.mock_password)
      return apiError(res, 409, "This machine has no password to type.", {
        code: "no_sign_in",
      });
    if (m.mock_typing_refused) return apiError(res, 409, m.mock_typing_refused);
    signInTyped.push(seg[5]);
    return sync(res, { typed: true });
  }
  if ((tail === "screens" || tail === "desktop") && (await screens.handle(req, res, env, m, seg))) return;
  if (tail === ":terminal-ticket" && method === "POST") {
    if (m.state !== "running") return apiError(res, 409, "The machine isn't running.");
    sshagent.begin(env.name, m.name);
    const token = randomBytes(16).toString("base64url");
    tickets.set(token, {
      env: env.name,
      machine: m.name,
      exp: Date.now() + 30_000,
    });
    return sync(res, {
      token,
      expires_at: new Date(Date.now() + 30_000).toISOString(),
    });
  }
  if (tail === ":package" && method === "POST") {
    const body = await readBody(req);
    if (!body?.box)
      return apiError(res, 400, "A box name is required.", {
        fields: [{ pointer: "/box", reason: "Required." }],
      });
    if (body.live && body.stop_first)
      return apiError(res, 400, "give live or stop_first, not both", {
        fields: [{ pointer: "/stop_first", reason: "give live or stop_first, not both" }],
      });
    if (m.state === "running" && !body.live && !body.stop_first)
      return apiError(
        res,
        409,
        `machine "${m.name}" is running: stop it first (stop_first) for a clean copy, or make the box from a snapshot of it (live), which is crash-consistent`,
      );
    if (m.state !== "running" && m.state !== "poweroff")
      return apiError(res, 409, "The machine must be halted or running.");
    if (m.operation) return apiError(res, 409, "Busy.", { operation: m.operation });
    return sync(
      res,
      startOperation("package", env.name, [m.name], async (ctx) => {
        if (m.state === "running" && body.stop_first) {
          ctx.step(m.name, "Stopping the machine first, so that the box is a clean copy of it (it stays stopped)");
          await sleep(300);
          m.state = "poweroff";
        } else if (m.state === "running") {
          ctx.step(m.name, "Taking a snapshot of the running machine (crash-consistent)");
        }
        ctx.step(m.name, "Packaging");
        await sleep(800);
      }),
      202,
    );
  }
  if (tail === "snapshots") {
    if (seg.length === 5 && method === "GET") return sync(res, [...m.snapshots].reverse());
    const name = seg[5];
    if (name && badSnapshotName(res, name)) return;
    if (m.operation)
      return apiError(res, 409, `${m.name} is busy with another operation.`, {
        operation: m.operation,
      });
    if (method === "PUT") {
      const body = await readBody(req);
      if (m.snapshots.some((s) => s.name === name) && !body?.force)
        return apiError(res, 409, `Snapshot ${name} already exists. Replace it to overwrite.`);
      return sync(
        res,
        startOperation("snapshot_save", env.name, [m.name], async (ctx) => {
          ctx.step(m.name, `Saving snapshot ${name}`);
          await sleep(600);
          m.snapshots = m.snapshots.filter((s) => s.name !== name);
          m.snapshots.push({ name, created_at: now(), stateful: false });
        }),
        202,
      );
    }
    const snap = m.snapshots.find((s) => s.name === name);
    if (!snap) return apiError(res, 404, `No snapshot named ${name}.`);
    if (method === "DELETE") {
      return sync(
        res,
        startOperation("snapshot_delete", env.name, [m.name], async (ctx) => {
          ctx.step(m.name, `Deleting snapshot ${name}`);
          await sleep(400);
          m.snapshots = m.snapshots.filter((s) => s !== snap);
        }),
        202,
      );
    }
    if (seg[6] === ":restore" && method === "POST") {
      const body = await readBody(req);
      return sync(
        res,
        startOperation("snapshot_restore", env.name, [m.name], async (ctx) => {
          ctx.step(m.name, `Restoring ${name}`);
          await sleep(800);
          if (body?.start !== false) {
            m.state = "running";
            ctx.step(m.name, "Starting");
          } else m.state = "poweroff";
          pushEnv(env);
        }),
        202,
      );
    }
  }
  return apiError(res, 404, "No such endpoint.");
}

// ---- terminal --------------------------------------------------------------
async function handleUpgrade(req, socket, head) {
  const url = new URL(req.url, "http://x");
  if (url.pathname.includes("/screens/") && (await screens.upgrade(req, socket, head, url))) return;
  if (url.pathname.includes("/terminal-sessions/") && ai.upgrade(req, socket, url)) return;
  if (url.pathname.includes("/web-terminals/") && webterms.upgrade(req, socket, url)) return;
  const m = /^\/wei\/1\.0\/environments\/([^/]+)\/machines\/([^/]+)\/terminal$/.exec(url.pathname);
  const refuse = (code, text) => socket.end(`HTTP/1.1 ${code} ${text}\r\nConnection: close\r\n\r\n`);
  if (!m || !hostOK(req)) return refuse(403, "Forbidden");
  const t = tickets.get(url.searchParams.get("ticket") ?? "");
  tickets.delete(url.searchParams.get("ticket") ?? "");
  const env = decodeURIComponent(m[1]);
  const name = decodeURIComponent(m[2]);
  if (!t || t.exp < Date.now() || t.env !== env || t.machine !== name) return refuse(401, "Unauthorized");
  const machine = envByName(env)?.machines.find((x) => x.name === name);
  if (machine?.state !== "running") return refuse(409, "Conflict");
  if (!accept(req, socket)) return refuse(400, "Bad Request");
  let cols = Number(url.searchParams.get("cols") ?? 80);
  let rows = Number(url.searchParams.get("rows") ?? 24);
  let line = "";
  const prompt = `\x1b[1;32mvagrant@${name}\x1b[0m:\x1b[1;34m~\x1b[0m$ `;
  const ws = wrap(socket, {
    onText(s) {
      try {
        const r = JSON.parse(s).resize;
        if (r) {
          cols = r.cols;
          rows = r.rows;
        }
      } catch {}
    },
    onBinary(b) {
      for (const ch of b.toString("utf8")) {
        if (ch === "\r") {
          const cmd = line.trim();
          line = "";
          ws.sendBinary("\r\n");
          if (cmd === "exit") {
            ws.sendText(JSON.stringify({ exit: 0 }));
            return ws.close();
          }
          if (cmd === "size") ws.sendBinary(`${cols}x${rows}\r\n`);
          else if (cmd.startsWith("echo ")) ws.sendBinary(cmd.slice(5) + "\r\n");
          else if (cmd === "ls") ws.sendBinary("\x1b[34mbin\x1b[0m  \x1b[34mshop\x1b[0m  notes.txt\r\n");
          else if (cmd) ws.sendBinary(`bash: ${cmd}: command not found\r\n`);
          ws.sendBinary(prompt);
        } else if (ch === "\x7f") {
          if (line) {
            line = line.slice(0, -1);
            ws.sendBinary("\b \b");
          }
        } else if (ch >= " ") {
          line += ch;
          ws.sendBinary(ch);
        }
      }
    },
  });
  ws.sendBinary(`Welcome to ${name}\r\n` + prompt);
}

// ---- static files ----------------------------------------------------------
const TYPES = {
  ".wasm": "application/wasm",
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript",
  ".css": "text/css",
  ".svg": "image/svg+xml",
  ".json": "application/json",
  ".txt": "text/plain",
  ".map": "application/json",
};

function csp(req) {
  return `default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self'; style-src 'self'; style-src-elem 'self' 'unsafe-inline'; style-src-attr 'none'; connect-src 'self' ws://${req.headers.host}; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; object-src 'none'; form-action 'none'`;
}

async function serveStatic(req, res, url) {
  const root = resolve(STATIC);
  let file = normalize(join(root, decodeURIComponent(url.pathname)));
  if (file !== root && !file.startsWith(root + sep)) return apiError(res, 403, "Forbidden");
  let info = await stat(file).catch(() => null);
  if (info?.isDirectory()) {
    file = join(file, "index.html");
    info = await stat(file).catch(() => null);
  }
  if (!info && extname(url.pathname) === "") {
    file = join(root, "index.html");
    info = await stat(file).catch(() => null);
  }
  if (!info) {
    res.writeHead(404, { "Content-Type": "text/plain" });
    return res.end("Not found");
  }
  const body = await readFile(file);
  res.writeHead(200, {
    "Content-Type": TYPES[extname(file)] ?? "application/octet-stream",
    "Content-Security-Policy": csp(req),
    "X-Content-Type-Options": "nosniff",
    "Referrer-Policy": "no-referrer",
    "Cache-Control": file.includes(`${sep}assets${sep}`) ? "max-age=3600" : "no-store",
  });
  res.end(body);
}

// ---- test controls ---------------------------------------------------------
async function handleControl(req, res, url) {
  // The scripted screen's controls take their body as it is (the text a guest copies, say).
  if (url.pathname.startsWith("/__mock/screen/ctl/")) return screens.control(req, res, url, {});
  const body = await readBody(req);
  if (url.pathname.startsWith("/__mock/screen/")) return screens.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/ai/")) return ai.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/metrics/")) return metrics.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/tailnet/")) return tailnet.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/egress/")) return egress.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/ssh-agent/")) return sshagent.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/introspection/")) return introspection.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/incus-config/")) return incuscfg.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/volumes/")) return volumes.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/plugins/")) return plugins.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/certs/")) return certs.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/gossip/")) return gossip.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/jobs/")) return jobs.control(req, res, url, body);
  if (url.pathname === "/__mock/changes") return changes.control(req, res, url, body);
  // Finished operations of a test's making: {operations: [{action, environment, machines, status?, ago_s?, count?}]}. The old
  // ones are older than what a list of the last 100 holds.
  if (url.pathname === "/__mock/operations") {
    let n = 0;
    for (const o of body?.operations ?? []) {
      for (let i = 0; i < (o.count ?? 1); i++) {
        const t = new Date(Date.now() - (o.ago_s ?? 0) * 1000);
        const op = {
          id: randomUUID(),
          action: o.action,
          status: o.status ?? "succeeded",
          environment: o.environment,
          machines: o.machines,
          created_at: t.toISOString(),
          finished_at: new Date(t.getTime() + 1000).toISOString(),
        };
        ops.set(op.id, {
          op,
          events: [],
          subs: new Set(),
          cancelled: false,
          cancel: null,
        });
        n++;
      }
    }
    return json(res, 200, { added: n });
  }
  if (url.pathname.startsWith("/__mock/catalog/")) return catalog.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/usb/")) return usb.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/lifecycle") || url.pathname === "/__mock/new-machine")
    return lifecycle.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/logs/")) return logs.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/telemetry/")) return telemetry.control(req, res, url, body);
  if (url.pathname.startsWith("/__mock/webterm/")) return webterms.control(req, res, url, body);
  switch (url.pathname) {
    case "/__mock/trace":
      return json(res, 200, { lines: TRACE });
    case "/__mock/reset":
      agentUpdateCalls.length = 0;
      signInResets.length = 0;
      signInShows.length = 0;
      signInTyped.length = 0;
      reset(body?.scenario ?? "default", body?.test ?? "");
      await screens.reset();
      webterms.reset();
      windows.reset();
      ai.reset();
      metrics.reset();
      logs.reset();
      telemetry.reset();
      tailnet.reset();
      egress.reset();
      sshagent.reset();
      introspection.reset();
      incuscfg.reset();
      volumes.reset();
      plugins.reset();
      gossip.reset();
      jobs.reset();
      certs.reset();
      changes.reset();
      lifecycle.reset();
      catalog.reset(body?.scenario);
      usb.reset(body?.scenario);
      return json(res, 200, { ok: true });
    case "/__mock/signin": {
      // Makes a machine a Windows machine with a console sign-in: { env, machine, state, has_password, password }.
      const e = envByName(body.env);
      const m = e?.machines.find((x) => x.name === body.machine);
      if (!m) return json(res, 404, { error: "no such machine" });
      m.console_sign_in = {
        user: "vagrant",
        state: body.state ?? "on",
        has_password: body.has_password ?? true,
        ...(body.detail ? { detail: body.detail } : {}),
      };
      m.mock_password = body.password ?? "Mock-Password-2k-xx";
      m.mock_typing_refused = body.typing_refused;
      m.mock_reset_refused = body.reset_refused;
      pushEnv(e);
      return json(res, 200, { shows: signInShows.length });
    }
    case "/__mock/ssh": {
      // { env, machine, ssh }: the SSH server the machine's agent reports ({server, state, detail, watching}; null: a running one).
      const e = envByName(body.env);
      const m = e?.machines.find((x) => x.name === body.machine);
      if (!m) return json(res, 404, { error: "no such machine" });
      const was = m.mock_ssh?.state ?? "running";
      if (body.ssh) m.mock_ssh = body.ssh;
      else delete m.mock_ssh;
      const now = m.mock_ssh?.state ?? "running";
      if (now !== was)
        changes.add({
          environment: e.name,
          kind: "ssh-server",
          action: now === "running" ? (was === "stopped" ? "found_again" : "found") : now,
          subject: m.name,
          machines: [m.name],
          by: `machine:${m.name}`,
          outcome: "ok",
          detail: now,
        });
      pushEnv(e);
      return json(res, 200, { ok: true });
    }
    case "/__mock/new-environment": {
      // { name, machines: [names], state, launched_from? }: an environment whose machines are all in `state` (default: not_created, so that it can be removed).
      if (envByName(body.name)) return json(res, 409, { error: "exists" });
      const e = {
        name: body.name,
        ...(body.launched_from ? { launched_from: body.launched_from } : { project_path: `/home/dev/${body.name}` }),
        spec_updated_at: new Date().toISOString(),
        host_steps: false,
        machines: (body.machines ?? ["web"]).map((n) =>
          makeMachine(n, {
            env: body.name,
            state: body.state ?? "not_created",
            autostart: false,
          }),
        ),
      };
      state.environments.push(e);
      pushEnv(e);
      return json(res, 200, { ok: true });
    }
    case "/__mock/service": {
      // { env, machine, service }: what the daemon says of the machine's service (a ServiceStatus; null: the machine has none).
      const e = envByName(body.env);
      const m = e?.machines.find((x) => x.name === body.machine);
      if (!m) return json(res, 404, { error: "no such machine" });
      const was = m.service?.state;
      if (body.service) m.service = body.service;
      else delete m.service;
      const now = m.service?.state;
      if (m.service && now !== was && (now === "ready" || now === "failed" || (now === "starting" && was === "ready")))
        changes.add({
          environment: e.name,
          kind: "service",
          action: now === "starting" ? "not_ready" : now,
          subject: m.name,
          machines: [m.name],
          by: `machine:${m.name}`,
          outcome: now === "failed" ? "failed" : "ok",
          detail: m.service.detail ?? now,
        });
      pushEnv(e);
      return json(res, 200, { ok: true });
    }
    case "/__mock/windows-license": {
      // { env, machine, license }: what the machine's agent says of its Windows licence (null: nothing).
      const e = envByName(body.env);
      const m = e?.machines.find((x) => x.name === body.machine);
      if (!m) return json(res, 404, { error: "no such machine" });
      if (body.license) m.windows_license = body.license;
      else delete m.windows_license;
      pushEnv(e);
      return json(res, 200, { ok: true });
    }
    case "/__mock/agent-update": {
      // { env, machine, update, running_version, terminal_open, result }: the machine's agent update state.
      const e = envByName(body.env);
      const m = e?.machines.find((x) => x.name === body.machine);
      if (!m) return json(res, 404, { error: "no such machine" });
      m.agent = {
        version: m.agent?.version ?? "0.4.2",
        current: !body.update || body.update.state === "current",
        ...(body.running_version ? { running_version: body.running_version } : {}),
        ...(body.update ? { update: body.update } : {}),
      };
      m.mock_terminal_open = !!body.terminal_open;
      m.mock_update_result = body.result;
      pushEnv(e);
      return json(res, 200, { ok: true });
    }
    case "/__mock/agent-update-calls":
      return json(res, 200, { calls: agentUpdateCalls });
    case "/__mock/signin-shows":
      return json(res, 200, {
        shows: signInShows.length,
        typed: signInTyped.length,
        resets: signInResets.length,
      });
    case "/__mock/expire-sessions":
      sessions.clear();
      return json(res, 200, { ok: true });
    case "/__mock/login-token": {
      const t = randomBytes(12).toString("base64url");
      loginTokens.add(t);
      return json(res, 200, { token: t });
    }
    case "/__mock/config":
      Object.assign(cfg, body);
      if (!cfg.mute_events) pushServer();
      return json(res, 200, cfg);
    // A burst of the same environment event, as a daemon that says it over and over would send it: {env, count, every_ms}.
    case "/__mock/flood": {
      const { env, count = 200, every_ms = 20 } = body ?? {};
      let n = 0;
      const t = setInterval(() => {
        const e = envByName(env);
        if (!e || ++n > count) return clearInterval(t);
        broadcast({ kind: "environment", environment: publicEnv(e) });
      }, every_ms);
      t.unref?.();
      return json(res, 200, { ok: true });
    }
    case "/__mock/drop-events":
      for (const c of stateClients) c.destroy();
      return json(res, 200, { dropped: true });
    case "/__mock/stats":
      return json(res, 200, {
        stateClients: stateClients.size,
        opSubscribers: [...ops.values()].reduce((n, o) => n + o.subs.size, 0),
      });
    default:
      return json(res, 404, { error: "unknown control" });
  }
}

const server = createServer(async (req, res) => {
  try {
    const url = new URL(req.url, `http://${req.headers.host ?? "x"}`);
    if (!hostOK(req)) return apiError(res, 403, "Unexpected Host or Origin header.");
    if (url.pathname !== "/__mock/trace" && !/\.(js|css|svg|png|woff2?|wasm|ico|map)$/.test(url.pathname)) {
      const n = serial + 1;
      trace(`${req.method} ${url.pathname.replace("/wei/1.0", "")}${url.search.slice(0, 40)}`);
      res.on("finish", () => trace(`  = #${n} ${res.statusCode}`));
      res.on("close", () => {
        if (!res.writableFinished) trace(`  = #${n} closed before it finished`);
      });
    }
    if (url.pathname.startsWith("/__mock/")) return await handleControl(req, res, url);
    if (url.pathname === BASE || url.pathname.startsWith(BASE + "/")) return await handleAPI(req, res, url);
    if (STATIC) return await serveStatic(req, res, url);
    res.writeHead(404, { "Content-Type": "text/plain" });
    res.end("Mock API only. Run the dev server or pass --static.");
  } catch (e) {
    console.error(e);
    if (!res.headersSent) apiError(res, 500, "Mock server error.");
    else res.end();
  }
});
server.on("upgrade", handleUpgrade);

ai = createAi({
  envByName,
  apiError,
  sync,
  json,
  hostOK,
  watcherCount: (...a) => screens?.watcherCount(...a),
  watchersEnd: (...a) => screens?.watchersEnd(...a),
  personsEnd: (...a) => screens?.personsEnd(...a),
});
metrics = createMetrics({ envByName, apiError, sync, json });
logs = createLogs({ envByName, apiError, sync, json, readBody });
telemetry = createTelemetry({ envByName, apiError, sync, json, readBody });
tailnet = createTailnet({
  envByName,
  apiError,
  sync,
  json,
  readBody,
  broadcast,
});
changes = createChanges({ apiError, sync, json, broadcast });
egress = createEgress({
  envByName,
  envNames: () => state.environments.map((e) => e.name),
  apiError,
  sync,
  json,
  readBody,
  broadcast,
  changes,
  certs: () => certs,
});
sshagent = createSSHAgent({
  envByName,
  apiError,
  sync,
  json,
  readBody,
  broadcast,
});
introspection = createIntrospection({
  envByName,
  apiError,
  sync,
  json,
  readBody,
  broadcast,
});
incuscfg = createIncusConfig({
  envByName,
  apiError,
  sync,
  json,
  readBody,
  pushEnv,
});
volumes = createVolumes({
  envByName,
  apiError,
  sync,
  json,
  readBody,
  broadcast,
  changes,
  pluginOn: (env, name) => plugins?.isOn(env, name) ?? false,
});
plugins = createPlugins({
  envByName,
  apiError,
  sync,
  json,
  readBody,
  broadcast,
  volumes: () => volumes,
  changed: () => egress.refresh(),
});
gossip = createGossip({
  envByName,
  apiError,
  sync,
  json,
  readBody,
  broadcast,
  pluginOn: (env, name) => plugins?.isOn(env, name) ?? false,
});
jobs = createJobs({ json, broadcast });
certs = createCerts({
  envByName,
  apiError,
  sync,
  json,
  readBody,
  plugin: (env) => plugins.view(env, "certs"),
  egress: () => egress,
});
catalog = createCatalog({
  state: () => state,
  cfg: () => cfg,
  ops: () => ops,
  startOperation,
  broadcast,
  apiError,
  sync,
  json,
});
lifecycle = createLifecycle({
  envByName,
  makeMachine,
  pushEnv,
  startOperation,
  sleep,
  readBody,
  apiError,
  sync,
  json,
  changes,
});
usb = createUsb({
  state: () => state,
  envByName,
  decorate: (env, m) => egress.decorate(env, publicMachine(m)),
  pushEnv,
  apiError,
  sync,
  json,
  readBody,
  changes,
});
windows = createWindows({
  makeMachine,
  publicEnv,
  cfg: () => cfg,
  state: () => state,
  ops: () => ops,
  startOperation,
  broadcast,
  apiError,
  sync,
  readBody,
});
webterms = createWebTerms({
  cfg: () => cfg,
  sshBegin: (env, machine) => sshagent.begin(env, machine),
  envByName,
  apiError,
  sync,
  json,
  readBody,
  hostOK,
  tickets: () => tickets,
});
screens = createScreens({
  startOperation,
  cfg: () => cfg,
  envByName,
  apiError,
  sync,
  json,
  readBody,
  sleep,
  hostOK,
  mcp: {
    held: (...a) => ai.heldScreen(...a),
    takeOver: (...a) => ai.takeOverScreen(...a),
  },
  tokenOf: (req) => (req.headers.authorization ?? "").slice(7),
});
reset();
server.listen(PORT, HOST, () => {
  console.log(`mock daemon on http://${HOST}:${PORT}${STATIC ? " (serving " + STATIC + ")" : ""}`);
  console.log(`login: http://${HOST}:${PORT}/#login=dev${STRICT ? "  (strict: use /__mock/login-token)" : ""}`);
});
for (const sig of ["SIGINT", "SIGTERM"]) process.on(sig, () => process.exit(0));
