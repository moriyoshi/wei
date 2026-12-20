// What the daemon's volumes API is to the web UI (api/openapi.yaml, tag `volumes`), made up so that a test knows every state.
//
// Nothing exists to begin with (but the credentials of the service machine "store" of the environment "blog"), so that no other test
// sees a section with rows; a test makes what it needs through the API (the
// routes below behave as the daemon does: validation with its pointers and codes, the PATCH semantics of files, the write-only values
// of a secret, the state of each member) or with the controls.
//
// A secret's values are kept here (a mock has to keep what it was given, so that a test can see that the page sent it) and no route of
// the API answers with one: the lists, the files, the machine's volumes, the log and the events carry keys and sizes only.
//
// Controls (not part of the contract):
//   POST /__mock/volumes/attach    {env, volume, machine, state, reason}: how a member stands (what the machine's agent says), until the next change
//   POST /__mock/volumes/scenario  {size_enforced, pool_pending, refuse_files}: what the daemon says about its pool; refuse_files: a message that every file PUT is refused with
//   POST /__mock/volumes/scenario  also {insecure: answers to requests are refused as over plain http}, {ask_nonmembers, max_total_bytes}: the daemon's `volumes` settings (a cap refuses a size that would go over it)
//   POST /__mock/volumes/ask       {env, machine, volume, path, program, attempts}: a program in a machine asks for a volume it is not a member of
//                                  (a card waits for 120 s; the routes `volume-requests` answer it as the daemon does)
//   GET  /__mock/volumes/calls     what was asked of the routes that change something, in order (a secret's value is not in it)
//   GET  /__mock/volumes/secrets   what the "daemon" holds of secrets: {env/volume: {key: value}}. Only a test reads it; no route of the API does.
// The overview that the `volumes` event carries is sent when it differs from the one sent last, as the daemon does (withOverviewEvents).

import { randomBytes } from "node:crypto";

const NAME = /^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/;
const MODE = /^0?[0-7]{3,4}$/;

// The daemon's rule for a file's name (api/volumekey.go): any ordinary name, stored in NFC, at most 255 bytes of UTF-8. Written out again
// here because the mock stands in for the daemon (tests/volumes.test.ts runs the same table through this and through src/lib/volumes.ts).
const MAX_KEY = 255;
const utf8Len = (s) => Buffer.byteLength(s, "utf8");
const hex = (ch) => "U+" + ch.codePointAt(0).toString(16).toUpperCase().padStart(4, "0");
const badChar = (ch) => {
  if (ch === "/" || ch === "\\") return `contains "${ch}": a file name is one name, not a path`;
  if (/\p{Cs}/u.test(ch)) return "is not valid UTF-8";
  if (ch === "\0") return "contains NUL";
  if (/\p{Cc}/u.test(ch)) return `contains the control character ${hex(ch)}`;
  if (ch === "\uFFFD") return "contains U+FFFD, the replacement character: the name was not valid text";
  if ('<>:"|?*'.includes(ch)) return `contains ${ch}, which Windows does not allow in a file name`;
  if (/\p{Cf}/u.test(ch)) return `contains the invisible format character ${hex(ch)}`;
  if (/\p{Co}/u.test(ch)) return `contains the private-use character ${hex(ch)}`;
  if (/[\p{Zl}\p{Zp}]/u.test(ch)) return `contains the line or paragraph separator ${hex(ch)}`;
  if (!/[\p{L}\p{M}\p{N}\p{P}\p{S}\p{Zs}]/u.test(ch)) return `contains the unassigned code point ${hex(ch)}`;
  return "";
};
/** [stored form, what is wrong ("" when nothing)]. */
export const cleanKey = (raw) => {
  if (typeof raw !== "string" || raw === "") return ["", "is empty"];
  if (utf8Len(raw) > 4 * MAX_KEY) return ["", `is longer than ${MAX_KEY} bytes of UTF-8`];
  const key = raw.normalize("NFC");
  if (utf8Len(key) > MAX_KEY)
    return ["", `is ${utf8Len(key)} bytes; a file name has at most ${MAX_KEY} bytes of UTF-8`];
  for (const ch of key) {
    const why = badChar(ch);
    if (why) return ["", why];
  }
  if (key.startsWith("."))
    return ["", "starts with a dot (the projection keeps ..data and its versions under dot names)"];
  if (/^\p{White_Space}/u.test(key)) return ["", "starts with a space (Windows drops it)"];
  if (/\p{White_Space}$/u.test(key)) return ["", "ends with a space (Windows drops it)"];
  if (key.endsWith(".")) return ["", "ends with a dot (Windows drops it)"];
  const stem = key.split(".")[0].replace(/ +$/, "").toUpperCase();
  if (
    ["CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"].includes(stem) ||
    /^(COM|LPT)[1-9\u00B9\u00B2\u00B3]$/.test(stem)
  )
    return ["", `is the name of the Windows device ${stem} (with or without an extension)`];
  return [key, ""];
};
const foldKey = (key) => {
  const one = (s) => ([...s].length === 1 ? s : undefined);
  let out = "";
  for (const ch of key) {
    const up = one(ch.toUpperCase()) ?? ch;
    out += one(up.toLowerCase()) ?? up;
  }
  return out;
};
const MAX_FILE = 1 << 20;
const MAX_VOLUME = 4 << 20;
const MAX_FILES = 128;
const DEFAULT_SIZE = 1 << 30;
const SYSTEM_DIRS = [
  "/",
  "/bin",
  "/boot",
  "/dev",
  "/etc",
  "/lib",
  "/lib32",
  "/lib64",
  "/proc",
  "/root",
  "/run",
  "/sbin",
  "/sys",
  "/usr",
  "/var/lib",
  "/var/run",
];
const SECRET_WORDS = [
  "password",
  "passwd",
  "secret",
  "token",
  "credential",
  "api_key",
  "api-key",
  "apikey",
  "private_key",
  "private-key",
  "privatekey",
  "パスワード",
  "暗証",
  "秘密",
  "シークレット",
  "トークン",
  "認証情報",
  "資格情報",
  "クレデンシャル",
  "密码",
  "密碼",
  "密钥",
  "密鑰",
  "비밀",
  "토큰",
];
const SECRET_EXT = [".key", ".p12", ".pfx", ".jks"];

const secretLike = (key) => {
  const l = key.normalize("NFKC").toLowerCase();
  return SECRET_WORDS.find((w) => l.includes(w)) ?? SECRET_EXT.find((e) => l.endsWith(e)) ?? "";
};
const isText = (buf) => {
  try {
    new TextDecoder("utf-8", { fatal: true }).decode(buf);
    return !buf.includes(0);
  } catch {
    return false;
  }
};
const pathProblem = (p) => {
  if (!p.startsWith("/")) return "must be absolute (it starts with /)";
  if (p.length > 255) return "is longer than 255 bytes";
  if (p.split("/").some((s) => s === ".." || s === ".")) return "has a . or .. segment";
  if (p !== p.replace(/\/+/g, "/").replace(/(.)\/$/, "$1")) return "isn't in its plain form (no //, no trailing /)";
  for (const d of SYSTEM_DIRS)
    if (p === d || (d !== "/" && p.startsWith(d + "/"))) return `is a system directory or under one (${d})`;
  return "";
};
const globMatch = (pattern, name) => {
  const re = new RegExp(
    "^" +
      pattern
        .toLowerCase()
        .replace(/[.+^${}()|[\]\\]/g, "\\$&")
        .replace(/\*/g, ".*")
        .replace(/\?/g, ".") +
      "$",
  );
  return re.test(name.toLowerCase());
};

export function createVolumes(h) {
  let vols, secrets, calls, attach, cfg, lastSent, asks, askSeq, kept, exportTokens;
  const reset = () => {
    vols = new Map(); // env -> [record]
    secrets = new Map(); // env/volume -> Map(key -> bytes)
    calls = [];
    attach = new Map(); // env/volume/machine -> {state, reason}
    cfg = { size_enforced: true, ask_nonmembers: false, max_total_bytes: 0 };
    asks = []; // the requests of machines for a volume (waiting, or answered)
    askSeq = 0;
    kept = new Set(); // environments that were removed with their volumes kept
    exportTokens = new Map(); // token -> {env, volume, exp}: single use, a minute, one volume
    lastSent = undefined;
    // The credentials of the service machine "store" of the environment "blog" (mock/data.mjs): a secret volume that the machine
    // is a member of. The password is made up, and is held here only (see `secrets`): no route of the API answers with it.
    list("blog").push({
      name: "db-credentials",
      kind: "secret",
      source: "person",
      created_at: now(),
      members: [
        {
          machine: "store",
          path: "/mnt/volumes/db-credentials",
          mount: "auto",
          source: "person",
        },
      ],
      mounts: [],
      config: new Map(),
      generation: 1,
    });
    secrets.set(
      "blog/db-credentials",
      new Map(
        Object.entries({
          user: "app",
          password: "MOCK-SERVICE-PASSWORD-9d3f",
          database: "app",
          host: "store-1a2b3c4d.incus",
          port: "5432",
          url: "postgres://app:MOCK-SERVICE-PASSWORD-9d3f@store-1a2b3c4d.incus:5432/app",
        }).map(([k, v]) => [k, Buffer.from(v)]),
      ),
    );
  };
  const now = () => new Date().toISOString();
  const list = (env) => {
    if (!vols.has(env)) vols.set(env, []);
    return vols.get(env);
  };
  const find = (env, name) => list(env).find((v) => v.name.toLowerCase() === String(name).toLowerCase());
  /** A volume's change goes to the change log, as the daemon's note() does. */
  const note = (env, entry) => {
    const by = entry.by === "guest" ? `machine:${entry.machine}` : (entry.by ?? "person");
    h.changes?.add({
      environment: env,
      kind: "volume",
      action: entry.kind,
      subject: entry.volume ?? "",
      machines: entry.machine ? [entry.machine] : [],
      by,
      outcome: entry.outcome ?? "ok",
      detail: [entry.path ? `at ${entry.path}` : "", entry.detail ?? ""].filter(Boolean).join("; "),
    });
  };

  const invalid = (res, pointer, reason, code) =>
    h.apiError(res, 400, `invalid request: ${pointer}: ${reason}`, {
      fields: [{ pointer, reason, ...(code ? { code } : {}) }],
    });

  // ---- files -----------------------------------------------------------------------------------------------------------------

  const filesOf = (env, v) => (v.kind === "secret" ? (secrets.get(`${env}/${v.name}`) ?? new Map()) : v.config);
  const setFiles = (env, v, map) => {
    if (v.kind === "secret") secrets.set(`${env}/${v.name}`, map);
    else v.config = map;
  };
  const decode = (f) => {
    if (typeof f.content === "string") return Buffer.from(f.content, "utf8");
    return Buffer.from(f.content_base64, "base64");
  };

  /** The daemon's changeFilesLocked: validates every entry, then applies them all or none. */
  function change(env, v, reqs, base) {
    const next = new Map(filesOf(env, v));
    let changed = false;
    const keys = [];
    for (let i = 0; i < reqs.length; i++) {
      const f = reqs[i];
      const at = `${base}/${i}`;
      if (f === null || typeof f !== "object") return { pointer: at, reason: "must be an object" };
      const n = [typeof f.content === "string", typeof f.content_base64 === "string", f.remove === true].filter(
        Boolean,
      ).length;
      if (n !== 1)
        return {
          pointer: at,
          reason: `${f.key}: give exactly one of content, content_base64 and remove`,
        };
      const [key, why] = cleanKey(f.key);
      if (why)
        return {
          pointer: base === "" ? "/key" : `${at}/key`,
          reason: `${JSON.stringify(f.key)} ${why}`,
        };
      keys.push(key);
    }
    // Removals first, then the sets, each new name checked against what the volume has (a case-only rename is one change).
    for (let i = 0; i < reqs.length; i++) if (reqs[i].remove && next.delete(keys[i])) changed = true;
    for (let i = 0; i < reqs.length; i++) {
      const f = reqs[i];
      if (f.remove) continue;
      const at = `${base}/${i}`;
      const key = keys[i];
      if (!next.has(key)) {
        const other = [...next.keys()].find((k) => foldKey(k) === foldKey(key));
        if (other !== undefined)
          return {
            pointer: base === "" ? "/key" : `${at}/key`,
            reason: `${JSON.stringify(key)} is the same name as the file ${JSON.stringify(other)} that the volume has, apart from case: a Windows machine's folder can't hold both; remove one first`,
          };
      }
      if (typeof f.content_base64 === "string" && !/^[A-Za-z0-9+/]*={0,2}$/.test(f.content_base64))
        return {
          pointer: `${at}/content_base64`,
          reason: `${f.key}: is not base64`,
        };
      const data = decode(f);
      if (data.length > MAX_FILE)
        return {
          pointer: `${at}/content`,
          reason: `${f.key}: is ${data.length} bytes, the most a file has is ${MAX_FILE}`,
        };
      const old = next.get(key);
      if (!old || !old.equals(data)) {
        next.set(key, data);
        changed = true;
      }
    }
    if (next.size > MAX_FILES)
      return {
        pointer: base,
        reason: `the volume would have ${next.size} files, the most there are`,
      };
    let total = 0;
    for (const b of next.values()) total += b.length;
    if (total > MAX_VOLUME)
      return {
        pointer: base,
        reason: `the volume would hold ${total} bytes, the most there are`,
      };
    return { next, changed };
  }
  const commit = (env, v, r) => {
    if (!r.changed) return;
    setFiles(env, v, r.next);
    v.generation = (v.generation ?? 0) + 1;
  };

  // ---- the view --------------------------------------------------------------------------------------------------------------

  const accessOf = (v, m) => (v.kind === "shared" ? (m.access ?? "rw") : "ro");
  const pathOf = (v, m) => m.path ?? `/mnt/volumes/${v.name}`;
  const machinesOf = (env, v) => {
    const e = h.envByName(env);
    const out = [];
    for (const mach of e?.machines ?? []) {
      const m = v.members.find((x) => globMatch(x.machine, mach.name));
      const dyn = v.mounts.find((x) => x.machine === mach.name);
      if (!m) continue;
      out.push({ mach, m, dyn });
    }
    return out;
  };
  function attachments(env, v) {
    return machinesOf(env, v)
      .map(({ mach, m, dyn }) => {
        const a = {
          machine: mach.name,
          path: dyn?.path ?? pathOf(v, m),
          access: accessOf(v, m),
          state: "attached",
          ...(dyn ? { dynamic: true } : {}),
        };
        const forced = attach.get(`${env}/${v.name}/${mach.name}`);
        if (m.mount === "on_demand" && !dyn) a.state = "detached";
        else if (forced) Object.assign(a, forced);
        else if (v.kind !== "shared" && mach.state !== "running") {
          a.state = "pending_restart";
          a.reason = "the machine is stopped; it gets the files when it starts";
        } else if (mach.state === "not_created") {
          a.state = "pending_restart";
          a.reason = "the machine is not created; it gets the volume when it is";
        }
        if (v.kind !== "shared" && a.state === "attached") a.generation = v.generation ?? 0;
        return a;
      })
      .sort((x, y) => x.machine.localeCompare(y.machine));
  }
  function view(env, v) {
    const files = v.kind === "shared" ? undefined : filesOf(env, v);
    const out = {
      name: v.name,
      environment: env,
      kind: v.kind,
      size_bytes: v.kind === "shared" ? v.size_bytes : MAX_VOLUME,
      size_enforced: v.kind === "shared" ? cfg.size_enforced : true,
      source: v.source,
      state: "ready",
      created_at: v.created_at,
      members: v.members.map((m) => ({
        machine: m.machine,
        path: pathOf(v, m),
        access: accessOf(v, m),
        mount: m.mount ?? "auto",
        ...(m.owner ? { owner: m.owner } : {}),
        ...(m.mode ? { mode: m.mode } : {}),
        source: m.source ?? "person",
      })),
      attachments: attachments(env, v),
      ...(kept.has(env) ? { kept: true } : {}),
      ...(snapsOf(v).length ? { snapshot_count: snapsOf(v).length } : {}),
      ...(v.kind === "shared" && snapsOf(v).length ? { snapshot_bytes: v.size_bytes * snapsOf(v).length } : {}),
    };
    if (v.kind === "shared") {
      if (v.used_bytes !== undefined) out.used_bytes = v.used_bytes;
    } else {
      let total = 0;
      out.files = [...files.entries()]
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([key, b]) => {
          total += b.length;
          return {
            key,
            size_bytes: b.length,
            set: true,
            ...(v.kind === "config" ? { sha256: sha(b) } : {}),
          };
        });
      out.used_bytes = total;
      out.generation = v.generation ?? 0;
    }
    return out;
  }
  const sha = (b) => {
    // Not a hash: a stable stand-in of the right shape (the page only compares it).
    let x = 0;
    for (const c of b) x = (x * 31 + c) >>> 0;
    return x.toString(16).padStart(8, "0").repeat(8);
  };
  const totalBytes = () => {
    let n = 0;
    for (const l of vols.values())
      for (const v of l) if (v.kind === "shared") n += v.size_bytes * (1 + snapsOf(v).length);
    return n;
  };
  /** What the snapshots of all shared volumes count: each at its volume's size. */
  const snapshotTotals = () => {
    let bytes = 0;
    let count = 0;
    for (const l of vols.values())
      for (const v of l)
        if (v.kind === "shared") {
          bytes += v.size_bytes * snapsOf(v).length;
          count += snapsOf(v).length;
        }
    return { bytes, count };
  };
  const askView = (a) => {
    const { _env, ...rest } = a;
    return rest;
  };
  const overview = () => ({
    volumes: [...vols.entries()]
      .filter(([env]) => h.envByName(env) || kept.has(env))
      .sort(([a], [b]) => a.localeCompare(b))
      .flatMap(([env, l]) => l.map((v) => view(env, v)).sort((a, b) => a.name.localeCompare(b.name))),
    requests: asks.map(askView),
    settings: {
      ask_nonmembers: cfg.ask_nonmembers,
      max_total_bytes: cfg.max_total_bytes,
      total_bytes: totalBytes(),
      snapshot_bytes: snapshotTotals().bytes,
      snapshot_count: snapshotTotals().count,
    },
  });
  /** The daemon's cap: what would take the shared volumes of all environments over volumes.max_total_bytes. */
  const capProblem = (res, pointer, extra) => {
    const max = cfg.max_total_bytes;
    if (!max) return false;
    const total = totalBytes() + extra;
    if (total <= max) return false;
    invalid(
      res,
      pointer,
      `${extra} bytes would bring the shared volumes of all environments to ${total} bytes; this daemon allows ${max} in all (volumes.max_total_bytes)`,
    );
    return true;
  };
  /** A snapshot of a shared volume counts at the volume's size. */
  const snapshotCapProblem = (res, v) => {
    const max = cfg.max_total_bytes;
    if (!max || v.kind !== "shared") return false;
    const total = totalBytes() + v.size_bytes;
    if (total <= max) return false;
    h.apiError(
      res,
      409,
      `a snapshot of ${v.name} counts at its size, ${v.size_bytes} bytes, and would bring the shared volumes of all environments to ${total} bytes; this daemon allows ${max} in all (volumes.max_total_bytes)`,
      { code: "volume_cap_reached" },
    );
    return true;
  };
  const push = (force) => {
    const ov = overview();
    const text = JSON.stringify(ov);
    if (text === lastSent && !force) return;
    lastSent = text;
    h.broadcast({ kind: "volumes", volumes: ov });
  };
  const first = () => {
    lastSent = JSON.stringify(overview());
    return { kind: "volumes", volumes: overview() };
  };

  // ---- members ----------------------------------------------------------------------------------------------------------------

  /** The daemon's ValidateVolumeMembers for one entry; the complaint, or "". */
  function memberProblem(kind, m, at) {
    if (m === null || typeof m !== "object" || typeof m.machine !== "string" || !m.machine)
      return {
        pointer: `${at}/machine`,
        reason: "a machine name or pattern is needed",
      };
    if (m.path !== undefined) {
      const why = pathProblem(m.path);
      if (why)
        return {
          pointer: `${at}/path`,
          reason: `${JSON.stringify(m.path)} ${why}`,
        };
    }
    if (m.access !== undefined && !["ro", "rw"].includes(m.access))
      return { pointer: `${at}/access`, reason: "must be one of: ro, rw" };
    if (m.mount !== undefined && !["auto", "on_demand"].includes(m.mount))
      return {
        pointer: `${at}/mount`,
        reason: "must be one of: auto, on_demand",
      };
    if (kind !== "shared" && m.access === "rw")
      return {
        pointer: `${at}/access`,
        reason: `a ${kind} volume is read-only in every member`,
      };
    if (kind === "shared" && (m.owner || m.mode))
      return {
        pointer: `${at}/${m.owner ? "owner" : "mode"}`,
        reason: "only a config or secret volume has files with an owner and a mode",
      };
    if (m.mode !== undefined && !MODE.test(m.mode))
      return {
        pointer: `${at}/mode`,
        reason: "must be an octal string such as 0440",
      };
    return undefined;
  }
  const memberOf = (m) => ({
    machine: m.machine,
    ...(m.path ? { path: m.path } : {}),
    ...(m.access ? { access: m.access } : {}),
    mount: m.mount ?? "auto",
    ...(m.owner ? { owner: m.owner } : {}),
    ...(m.mode ? { mode: m.mode } : {}),
    source: "person",
  });

  // ---- the routes --------------------------------------------------------------------------------------------------------------

  async function handle(req, res, path, method) {
    const seg = path.split("/").filter(Boolean).map(decodeURIComponent);
    if (seg[0] === "volumes" && seg.length === 1 && method === "GET") return (h.sync(res, overview()), true);
    if (seg[0] !== "environments") return false;
    const env = seg[1];
    const e = h.envByName(env);
    if (seg[2] === "volume-requests") {
      if (!e) return (h.apiError(res, 404, `no environment "${env}"`), true);
      if (seg.length === 3 && method === "GET")
        return (h.sync(res, asks.filter((a) => a._env === env).map(askView)), true);
      if (seg.length === 4 && method === "POST") return (await decide(req, res, env, seg[3]), true);
      return false;
    }
    if (seg[2] === "machines" && seg[4] === "volumes") {
      if (!e) return (h.apiError(res, 404, `no environment "${env}"`), true);
      const mach = e.machines.find((x) => x.name === seg[3]);
      if (!mach) return (h.apiError(res, 404, `no machine "${seg[3]}"`), true);
      if (!seg[5] && method === "GET") return (h.sync(res, machineVolumes(env, mach)), true);
      if (seg[5] && seg[6] === "mount" && seg.length === 7 && method === "PUT")
        return (await mount(req, res, env, mach, seg[5]), true);
      if (seg[5] && seg[6] === "mount" && seg.length === 7 && method === "DELETE")
        return (unmount(res, env, mach, seg[5]), true);
      return false;
    }
    if (seg[2] === "volume-import" && seg.length === 3 && method === "POST") {
      if (!e) return (h.apiError(res, 404, `no environment "${env}"`), true);
      return (await importVolume(req, res, env, new URL(req.url, "http://x").searchParams.get("name") ?? ""), true);
    }
    if (seg[2] !== "volumes") return false;
    // An environment that was removed with its volumes kept: they are listed, read and deleted by its name, and nothing else.
    const keptOnly = !e && kept.has(env);
    if (!e && !keptOnly) return (h.apiError(res, 404, `no environment "${env}"`), true);
    if (
      keptOnly &&
      !(method === "GET" || (method === "DELETE" && (seg.length === 4 || (seg.length === 6 && seg[4] === "snapshots"))))
    )
      return (h.apiError(res, 404, `no environment "${env}"`), true);
    if (seg.length === 3 && method === "GET")
      return (
        h.sync(
          res,
          list(env).map((v) => view(env, v)),
        ),
        true
      );
    if (seg.length === 3 && method === "POST") return (await create(req, res, env), true);
    const v = find(env, seg[3]);
    if (!v) return (h.apiError(res, 404, `no volume named "${seg[3]}" in environment "${env}"`), true);
    if (seg.length === 4) {
      if (method === "GET") return (h.sync(res, view(env, v)), true);
      if (method === "PATCH") return (await patch(req, res, env, v), true);
      if (method === "DELETE") return (remove(res, env, v), true);
    }
    // The export is asked for with a token, which `exportByToken` takes without a session; one that arrives here has the session
    // header, as the command line sends it.
    if (seg[4] === "export" && seg.length === 5 && method === "GET") return (exportVolume(res, env, v), true);
    if (seg[4] === ":export-token" && seg.length === 5 && method === "POST") return (exportToken(res, env, v), true);
    if (seg[4] === "snapshots") {
      if (v.kind === "secret")
        return (
          h.apiError(
            res,
            409,
            `volume ${v.name} is a secret volume, which has no snapshots: its values are write-only, and a snapshot would keep values that were set aside (set the files again instead)`,
            { code: "volume_no_snapshots" },
          ),
          true
        );
      if (seg.length === 5 && method === "GET") return (h.sync(res, snapshotsOf(env, v)), true);
      if (seg.length === 5 && method === "POST") return (await saveSnapshot(req, res, env, v), true);
      if (seg.length === 6 && method === "DELETE") return (deleteSnapshot(res, env, v, seg[5]), true);
      if (seg.length === 7 && seg[6] === "restore" && method === "POST")
        return (restoreSnapshot(res, env, v, seg[5]), true);
      return false;
    }
    if (seg[4] === "members") {
      if (seg.length === 5 && method === "POST") return (await addMember(req, res, env, v), true);
      if (seg.length === 6 && method === "DELETE") return (removeMember(res, env, v, seg[5]), true);
    }
    if (seg[4] === "files") {
      if (v.kind === "shared")
        return (
          h.apiError(
            res,
            409,
            `volume ${v.name} is shared: its files are written by the machines that are members, not through the daemon`,
            {
              code: "volume_not_files",
            },
          ),
          true
        );
      if (seg.length === 5 && method === "GET") return (h.sync(res, filesView(env, v)), true);
      if (seg.length === 6 && method === "PUT") return (await putFile(req, res, env, v, seg[5]), true);
      if (seg.length === 6 && method === "DELETE") return (deleteFile(res, env, v, seg[5]), true);
    }
    return false;
  }

  // ---- export and import ------------------------------------------------------------------------------------------------------
  // The archive of the mock is a line that says what it is: `MOCKARCHIVE name kind size_bytes snapshots`; the real one is a tarball.

  // What the daemon does for a link that a browser follows: the token (asked for with the session) stands in for the session header.
  function exportToken(res, env, v) {
    if (cfg.insecure)
      return h.apiError(
        res,
        403,
        "what machines have mounted is not decided over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket",
        { code: "insecure_origin" },
      );
    calls.push({
      method: "POST",
      path: `/environments/${env}/volumes/${v.name}/:export-token`,
    });
    if (v.kind === "secret")
      return h.apiError(
        res,
        409,
        `volume ${v.name} is a secret volume, which is not exported: its values are write-only and never leave the daemon`,
        { code: "volume_no_export" },
      );
    const token = randomBytes(32).toString("base64url");
    const exp = Date.now() + 60_000;
    exportTokens.set(token, { env, volume: v.name, exp });
    return h.sync(res, { token, expires_at: new Date(exp).toISOString() });
  }

  // GET .../export?token=: no session header; the token is spent by the request, good or not.
  function exportByToken(res, env, name, token) {
    const t = exportTokens.get(token);
    exportTokens.delete(token);
    if (!t || t.exp < Date.now() || t.env !== env || t.volume !== name)
      return h.apiError(
        res,
        401,
        "the export token is missing, was used already, has expired or is for another volume",
        { code: "export_token_invalid" },
      );
    const v = find(env, name);
    if (!v) return h.apiError(res, 404, `no volume named "${name}" in environment "${env}"`);
    return exportVolume(res, env, v);
  }

  function exportVolume(res, env, v) {
    calls.push({
      method: "GET",
      path: `/environments/${env}/volumes/${v.name}/export`,
    });
    if (v.kind === "secret")
      return h.apiError(
        res,
        409,
        `volume ${v.name} is a secret volume, which is not exported: its values are write-only and never leave the daemon`,
        { code: "volume_no_export" },
      );
    note(env, { kind: "export", volume: v.name, detail: v.kind });
    const body = Buffer.from(
      `MOCKARCHIVE ${v.name} ${v.kind} ${v.kind === "shared" ? v.size_bytes : 0} ${snapsOf(v).length}\n`,
    );
    res.writeHead(200, {
      "Content-Type": "application/gzip",
      "Content-Disposition": `attachment; filename="wei-volume-${env}-${v.name}.tar.gz"`,
      "Cache-Control": "no-store",
      "Referrer-Policy": "no-referrer",
      "Content-Length": body.length,
    });
    res.end(body);
  }

  async function importVolume(req, res, env, name) {
    const chunks = [];
    for await (const c of req) chunks.push(c);
    const text = Buffer.concat(chunks).toString("utf8");
    calls.push({
      method: "POST",
      path: `/environments/${env}/volume-import${name ? `?name=${name}` : ""}`,
      bytes: text.length,
    });
    const m = /^MOCKARCHIVE (\S+) (shared|config) (\d+) (\d+)\n/.exec(text);
    if (!m)
      return h.apiError(
        res,
        400,
        "invalid request: /archive: is not an export made by wei (a config volume's begins with wei-volume.json, a shared volume's with backup/)",
        {
          fields: [{ pointer: "/archive", reason: "is not an export made by wei" }],
        },
      );
    const [, own, kind, size, snaps] = m;
    const vname = name || own;
    if (!NAME.test(vname)) return invalid(res, "/name", "not a valid volume name");
    if (find(env, vname))
      return h.apiError(res, 409, `volume ${vname} exists in environment ${env}: import under another name (--name)`, {
        code: "volume_exists",
      });
    const bytes = Number(size);
    const n = Number(snaps);
    const max = cfg.max_total_bytes;
    if (kind === "shared" && max && totalBytes() + bytes * (1 + n) > max)
      return h.apiError(
        res,
        409,
        `importing ${vname} (${bytes} bytes, with its ${n} snapshot(s) counting at the same size) would bring the shared volumes of all environments over what this daemon allows (volumes.max_total_bytes, ${max})`,
        { code: "volume_cap_reached" },
      );
    const v = {
      name: vname,
      kind,
      source: "person",
      size_bytes: bytes || DEFAULT_SIZE,
      created_at: now(),
      members: [],
      mounts: [],
      config: new Map(),
      generation: 0,
      snaps: Array.from({ length: n }, (_, i) => ({
        name: `imported-${i + 1}`,
        created_at: now(),
        files: new Map(),
      })),
    };
    list(env).push(v);
    note(env, { kind: "import", volume: v.name, detail: kind });
    push();
    return h.sync(res, view(env, v));
  }

  // ---- snapshots -----------------------------------------------------------------------------------------------------------

  const MAX_SNAPSHOTS = 16;
  const SNAP_NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$/;
  const snapsOf = (v) => (v.snaps ??= []);
  const snapView = (env, v, x) => ({
    name: x.name,
    volume: v.name,
    environment: env,
    kind: v.kind,
    created_at: x.created_at,
    ...(v.kind === "config"
      ? {
          files: x.files.size,
          size_bytes: [...x.files.values()].reduce((n, b) => n + b.length, 0),
        }
      : {}),
  });
  const snapshotsOf = (env, v) =>
    [...snapsOf(v)].sort((a, b) => b.created_at.localeCompare(a.created_at)).map((x) => snapView(env, v, x));

  async function saveSnapshot(req, res, env, v) {
    const b = await h.readBody(req);
    if (!b || typeof b !== "object") return h.apiError(res, 400, "The request body isn't valid JSON.");
    calls.push({
      method: "POST",
      path: `/environments/${env}/volumes/${v.name}/snapshots`,
      body: b,
    });
    if (typeof b.name !== "string" || !SNAP_NAME.test(b.name))
      return invalid(
        res,
        "/name",
        "must be letters, digits, dots, dashes and underscores, at most 63, starting with a letter or digit",
      );
    if (snapsOf(v).some((x) => x.name === b.name))
      return h.apiError(res, 409, `volume ${v.name} has a snapshot named "${b.name}" already`);
    if (snapsOf(v).length >= MAX_SNAPSHOTS)
      return h.apiError(
        res,
        409,
        `volume ${v.name} has ${MAX_SNAPSHOTS} snapshots, the most there are: delete one first`,
      );
    if (snapshotCapProblem(res, v)) return;
    const x = {
      name: b.name,
      created_at: now(),
      files: new Map(
        [...(v.kind === "config" ? filesOf(env, v) : new Map()).entries()].map(([k, val]) => [k, Buffer.from(val)]),
      ),
    };
    snapsOf(v).push(x);
    note(env, { kind: "snapshot", volume: v.name, detail: b.name });
    push();
    return h.sync(res, snapView(env, v, x));
  }

  function deleteSnapshot(res, env, v, name) {
    calls.push({
      method: "DELETE",
      path: `/environments/${env}/volumes/${v.name}/snapshots/${name}`,
    });
    const i = snapsOf(v).findIndex((x) => x.name === name);
    if (i < 0) return h.apiError(res, 404, `volume ${v.name} has no snapshot named "${name}"`);
    snapsOf(v).splice(i, 1);
    note(env, { kind: "snapshot_delete", volume: v.name, detail: name });
    push();
    return h.sync(res, {});
  }

  function restoreSnapshot(res, env, v, name) {
    calls.push({
      method: "POST",
      path: `/environments/${env}/volumes/${v.name}/snapshots/${name}/restore`,
    });
    const x = snapsOf(v).find((y) => y.name === name);
    if (!x) return h.apiError(res, 404, `volume ${v.name} has no snapshot named "${name}"`);
    if (v.kind === "shared") {
      const e = h.envByName(env);
      const running = attachments(env, v)
        .filter((a) => a.state !== "detached" && e?.machines.find((m) => m.name === a.machine)?.state === "running")
        .map((a) => a.machine);
      if (running.length > 0)
        return h.apiError(
          res,
          409,
          `volume ${v.name} can't be restored while ${running.length === 1 ? `its machine ${running[0]} is` : `its machines ${running.join(", ")} are`} running: a shared volume is restored only when no machine that has it is running, and the daemon stops none: stop ${running.join(" ")} (wei halt ${running.join(" ")}), restore, then start ${running.length === 1 ? "it" : "them"} again`,
          { code: "volume_machines_running" },
        );
    } else {
      v.config = new Map([...x.files.entries()].map(([k, val]) => [k, Buffer.from(val)]));
      v.generation = (v.generation ?? 0) + 1;
    }
    note(env, { kind: "restore", volume: v.name, detail: name });
    push();
    return h.sync(res, view(env, v));
  }

  function filesView(env, v) {
    const files = filesOf(env, v);
    let total = 0;
    const out = [...files.entries()]
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([key, b]) => {
        total += b.length;
        const f = { key, size_bytes: b.length, set: true };
        if (v.kind === "config") {
          f.sha256 = sha(b);
          if (isText(b)) f.content = b.toString("utf8");
          else f.content_base64 = b.toString("base64");
        }
        return f;
      });
    return {
      volume: v.name,
      kind: v.kind,
      generation: v.generation ?? 0,
      total_bytes: total,
      files: out,
    };
  }

  async function create(req, res, env) {
    const b = await h.readBody(req);
    if (!b || typeof b !== "object") return h.apiError(res, 400, "The request body isn't valid JSON.");
    calls.push({
      method: "POST",
      path: `/environments/${env}/volumes`,
      body: scrub(b),
    });
    if (typeof b.name !== "string" || !NAME.test(b.name))
      return invalid(
        res,
        "/name",
        "must be letters, digits, '.', '_' and '-', starting with a letter or digit, up to 63 characters",
      );
    const kind = b.kind ?? "shared";
    if (!["shared", "config", "secret"].includes(kind))
      return invalid(res, "/kind", "must be one of: shared, config, secret");
    if (find(env, b.name))
      return h.apiError(res, 409, `volume ${b.name} exists already in environment ${env}`, { code: "volume_exists" });
    if (kind !== "shared" && b.size_bytes)
      return invalid(
        res,
        "/size_bytes",
        `a ${kind} volume has no size to set: it holds at most ${MAX_FILES} files and ${MAX_VOLUME} bytes`,
      );
    if (kind === "shared" && b.files?.length) return invalid(res, "/files", "only a config or secret volume has files");
    if (b.size_bytes !== undefined && (b.size_bytes < 1 << 20 || b.size_bytes > 2 ** 40))
      return invalid(res, "/size_bytes", "must be a size from 1MiB to 1TiB");
    if (kind === "shared" && capProblem(res, "/size_bytes", b.size_bytes || DEFAULT_SIZE)) return;
    for (let i = 0; i < (b.members ?? []).length; i++) {
      const p = memberProblem(kind, b.members[i], `/members/${i}`);
      if (p) return invalid(res, p.pointer, p.reason);
    }
    const v = {
      name: b.name,
      kind,
      source: "person",
      size_bytes: b.size_bytes || DEFAULT_SIZE,
      created_at: now(),
      members: (b.members ?? []).map(memberOf),
      mounts: [],
      config: new Map(),
      generation: 0,
    };
    if (kind === "secret") secrets.set(`${env}/${v.name}`, new Map());
    if (b.files?.length) {
      const r = change(env, v, b.files, "/files");
      if (r.pointer) return invalid(res, r.pointer, r.reason);
      if (kind === "config") {
        for (let i = 0; i < b.files.length; i++) {
          const w = secretLike(b.files[i].key ?? "");
          if (w)
            return invalid(
              res,
              `/files/${i}/key`,
              `${JSON.stringify(b.files[i].key)} looks like the name of a secret (${JSON.stringify(w)}): a config volume is read by everyone who sees the project; use kind secret`,
            );
        }
      }
      commit(env, v, r);
    }
    list(env).push(v);
    note(env, { kind: "create", volume: v.name, detail: kind });
    push();
    return h.sync(res, view(env, v));
  }

  async function patch(req, res, env, v) {
    const b = await h.readBody(req);
    if (!b || typeof b !== "object") return h.apiError(res, 400, "The request body isn't valid JSON.");
    calls.push({
      method: "PATCH",
      path: `/environments/${env}/volumes/${v.name}`,
      body: scrub(b),
    });
    if (v.kind !== "shared" && b.size_bytes)
      return invalid(res, "/size_bytes", `a ${v.kind} volume has no size to set`);
    if (v.kind === "shared" && b.files?.length)
      return h.apiError(
        res,
        409,
        `volume ${v.name} is shared: its files are written by the machines that are members`,
        { code: "volume_not_files" },
      );
    if (b.members !== undefined) {
      if (!Array.isArray(b.members)) return invalid(res, "/members", "must be a list");
      for (let i = 0; i < b.members.length; i++) {
        const p = memberProblem(v.kind, b.members[i], `/members/${i}`);
        if (p) return invalid(res, p.pointer, p.reason);
      }
    }
    let r;
    if (b.files?.length) {
      r = change(env, v, b.files, "/files");
      if (r.pointer) return invalid(res, r.pointer, r.reason);
    }
    if (b.size_bytes && b.size_bytes > v.size_bytes && capProblem(res, "/size_bytes", b.size_bytes - v.size_bytes))
      return;
    if (b.size_bytes) v.size_bytes = b.size_bytes;
    if (b.members !== undefined) v.members = b.members.map(memberOf);
    if (r) {
      commit(env, v, r);
      noteFiles(env, v, b.files);
    }
    push();
    return h.sync(res, view(env, v));
  }

  const noteFiles = (env, v, reqs) => {
    const stored = (f) => cleanKey(f.key)[0] || f.key;
    const set = reqs.filter((f) => !f.remove).map(stored);
    const gone = reqs.filter((f) => f.remove).map(stored);
    const parts = [];
    if (set.length) parts.push(`set ${set.join(", ")}`);
    if (gone.length) parts.push(`removed ${gone.join(", ")}`);
    note(env, { kind: "files", volume: v.name, detail: parts.join("; ") });
  };

  async function putFile(req, res, env, v, key) {
    const b = await h.readBody(req);
    if (!b || typeof b !== "object") return h.apiError(res, 400, "The request body isn't valid JSON.");
    calls.push({
      method: "PUT",
      path: `/environments/${env}/volumes/${v.name}/files/${key}`,
      body: scrub(b),
    });
    if (cfg.refuse_files) return h.apiError(res, 409, cfg.refuse_files);
    {
      const [, why] = cleanKey(key);
      if (why) return invalid(res, "/key", `${JSON.stringify(key)} ${why}`);
    }
    const r = change(env, v, [{ key, content: b.content, content_base64: b.content_base64 }], "");
    if (r.pointer) return invalid(res, r.pointer, r.reason);
    commit(env, v, r);
    noteFiles(env, v, [{ key }]);
    push();
    return h.sync(res, view(env, v));
  }

  function deleteFile(res, env, v, raw) {
    calls.push({
      method: "DELETE",
      path: `/environments/${env}/volumes/${v.name}/files/${raw}`,
    });
    const [key, why] = cleanKey(raw);
    if (why) return invalid(res, "/key", `${JSON.stringify(raw)} ${why}`);
    if (!filesOf(env, v).has(key)) return h.apiError(res, 404, `volume ${v.name} has no file "${key}"`);
    const r = change(env, v, [{ key, remove: true }], "/files");
    commit(env, v, r);
    noteFiles(env, v, [{ key, remove: true }]);
    push();
    return h.sync(res, view(env, v));
  }

  /** The data volume of a plugin that is turned on (the plugins mock makes it, and takes it away again with delete_data). */
  function pluginVolume(env, name, plugin, size) {
    if (find(env, name)) return;
    list(env).push({
      name,
      kind: "shared",
      source: `plugin:${plugin}`,
      size_bytes: size,
      created_at: now(),
      members: [],
      mounts: [],
      config: new Map(),
      generation: 1,
    });
    push();
  }
  function pluginVolumeGone(env, name) {
    const v = find(env, name);
    if (!v) return;
    vols.set(
      env,
      list(env).filter((x) => x !== v),
    );
    push();
  }

  function remove(res, env, v) {
    calls.push({
      method: "DELETE",
      path: `/environments/${env}/volumes/${v.name}`,
    });
    const owner = v.source.startsWith("plugin:") ? v.source.slice("plugin:".length) : "";
    if (owner && h.pluginOn?.(env, owner))
      return h.apiError(
        res,
        409,
        `volume ${v.name} is the data of the plugin ${owner}: deleting it is the plugin's to decide (wei plugin disable --delete-data removes it)`,
        { code: "volume_plugin_owned" },
      );
    vols.set(
      env,
      list(env).filter((x) => x !== v),
    );
    secrets.delete(`${env}/${v.name}`);
    if (list(env).length === 0) kept.delete(env);
    note(env, { kind: "delete", volume: v.name });
    push();
    return h.sync(res, {});
  }

  async function addMember(req, res, env, v) {
    const b = await h.readBody(req);
    if (!b || typeof b !== "object") return h.apiError(res, 400, "The request body isn't valid JSON.");
    calls.push({
      method: "POST",
      path: `/environments/${env}/volumes/${v.name}/members`,
      body: b,
    });
    const p = memberProblem(v.kind, b, "");
    if (p) return invalid(res, p.pointer, p.reason);
    v.members = [...v.members.filter((m) => m.machine.toLowerCase() !== b.machine.toLowerCase()), memberOf(b)];
    note(env, { kind: "member_add", volume: v.name, machine: b.machine });
    push();
    return h.sync(res, view(env, v));
  }

  function removeMember(res, env, v, member) {
    calls.push({
      method: "DELETE",
      path: `/environments/${env}/volumes/${v.name}/members/${member}`,
    });
    const m = v.members.find((x) => x.machine.toLowerCase() === member.toLowerCase());
    if (!m) return h.apiError(res, 404, `volume ${v.name} has no member "${member}"`);
    if (m.source === "vagrantfile")
      return h.apiError(res, 409, "that member comes from the Vagrantfile", {
        code: "member_from_vagrantfile",
      });
    v.members = v.members.filter((x) => x !== m);
    v.mounts = v.mounts.filter((x) => !globMatch(member, x.machine));
    note(env, { kind: "member_remove", volume: v.name, machine: member });
    push();
    return h.sync(res, view(env, v));
  }

  function machineVolumes(env, mach) {
    const out = [];
    for (const v of list(env)) {
      for (const a of attachments(env, v)) {
        if (a.machine !== mach.name) continue;
        out.push({
          volume: v.name,
          kind: v.kind,
          path: a.path,
          access: a.access,
          state: a.state,
          ...(a.reason ? { reason: a.reason } : {}),
          ...(a.dynamic ? { dynamic: true } : {}),
          ...(a.generation !== undefined ? { generation: a.generation } : {}),
        });
      }
    }
    return {
      environment: env,
      machine: mach.name,
      volumes: out.sort((a, b) => a.volume.localeCompare(b.volume)),
    };
  }

  async function mount(req, res, env, mach, name) {
    const b = await h.readBody(req);
    const v = find(env, name);
    if (!v) return h.apiError(res, 404, `no volume named "${name}" in environment "${env}"`);
    calls.push({
      method: "PUT",
      path: `/environments/${env}/machines/${mach.name}/volumes/${name}/mount`,
      body: b,
    });
    const m = v.members.find((x) => globMatch(x.machine, mach.name));
    if (!m)
      return h.apiError(res, 409, `machine ${mach.name} is not a member of volume ${v.name}`, {
        code: "volume_not_member",
      });
    if (b?.path) {
      const why = pathProblem(b.path);
      if (why) return invalid(res, "/path", `${JSON.stringify(b.path)} ${why}`);
    }
    v.mounts = v.mounts.filter((x) => x.machine !== mach.name);
    v.mounts.push({ machine: mach.name, ...(b?.path ? { path: b.path } : {}) });
    note(env, {
      kind: "mount",
      volume: v.name,
      machine: mach.name,
      path: b?.path ?? "",
    });
    push();
    return h.sync(
      res,
      machineVolumes(env, mach).volumes.find((x) => x.volume === v.name),
    );
  }

  function unmount(res, env, mach, name) {
    const v = find(env, name);
    if (!v) return h.apiError(res, 404, `no volume named "${name}" in environment "${env}"`);
    calls.push({
      method: "DELETE",
      path: `/environments/${env}/machines/${mach.name}/volumes/${name}/mount`,
    });
    v.mounts = v.mounts.filter((x) => x.machine !== mach.name);
    note(env, { kind: "unmount", volume: v.name, machine: mach.name });
    push();
    return h.sync(res, machineVolumes(env, mach).volumes.find((x) => x.volume === v.name) ?? {});
  }

  // ---- the requests of machines ----------------------------------------------------------------------------------------------

  async function decide(req, res, env, id) {
    if (cfg.insecure)
      return h.apiError(
        res,
        403,
        "what machines have mounted is not decided over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket",
        { code: "insecure_origin" },
      );
    const b = await h.readBody(req);
    if (!b || typeof b !== "object") return h.apiError(res, 400, "The request body isn't valid JSON.");
    const a = asks.find((x) => x.id === id && x._env === env);
    if (!a) return h.apiError(res, 404, "no such request");
    calls.push({
      method: "POST",
      path: `/environments/${env}/volume-requests/${id}`,
      body: b,
    });
    if (!["allow", "deny"].includes(b.decision)) return invalid(res, "/decision", "must be one of: allow, deny");
    const scope = b.decision === "deny" ? "" : (b.scope ?? "once");
    const access = b.decision === "deny" ? "" : (b.access ?? "ro");
    if (b.decision === "deny" && (b.scope || b.access))
      return invalid(res, b.scope ? "/scope" : "/access", "a refusal has none");
    if (scope && !["once", "member"].includes(scope)) return invalid(res, "/scope", "must be one of: once, member");
    if (access && !["ro", "rw"].includes(access)) return invalid(res, "/access", "must be one of: ro, rw");
    if (access === "rw" && a.kind !== "shared")
      return invalid(res, "/access", `a ${a.kind} volume is read-only in every member`);
    if (a.state !== "waiting" && a.state !== "expired") {
      const same =
        (b.decision === "allow") === (a.state === "allowed") && (scope || undefined) === (a.scope || undefined);
      if (same) return h.sync(res, askView(a));
      return h.apiError(res, 409, `the request was answered already (${a.state}${a.scope ? `, ${a.scope}` : ""})`, {
        code: "already_decided",
      });
    }
    if (a.state === "expired" && scope === "once")
      return h.apiError(res, 409, "the program gave up waiting: allow it as a member, or ask again", {
        code: "volume_request_expired",
      });
    const v = find(env, a.volume);
    if (b.decision === "allow") {
      if (!v) return h.apiError(res, 404, `no volume named "${a.volume}" in environment "${env}"`);
      v.members = [
        ...v.members.filter((m) => m.machine.toLowerCase() !== a.machine.toLowerCase()),
        {
          machine: a.machine,
          ...(a.path ? { path: a.path } : {}),
          access,
          mount: scope === "once" ? "on_demand" : "auto",
          source: scope === "once" ? "request" : "person",
        },
      ];
      note(env, {
        kind: "decide",
        volume: a.volume,
        machine: a.machine,
        detail: `allowed ${scope}, ${access}`,
      });
    } else
      note(env, {
        kind: "decide",
        volume: a.volume,
        machine: a.machine,
        detail: "denied",
      });
    Object.assign(a, {
      state: b.decision === "allow" ? "allowed" : "denied",
      decided_by: "web",
      ...(scope ? { scope, access } : {}),
    });
    push();
    return h.sync(res, askView(a));
  }

  /** The data of a plugin (`plugin:NAME`, not the catalog's credentials): not the person's, so deleted with the environment, never asked about. */
  const pluginOf = (v) => (v.source.startsWith("plugin:") && v.source !== "plugin:catalog" ? v.source.slice(7) : "");
  const pluginNote = (l) => {
    const names = [...new Set(l.map(pluginOf).filter(Boolean))].sort();
    return names.length
      ? ` (the data of the plugin ${names.join(", ")} is deleted with the environment: it is not kept)`
      : "";
  };

  /** The environment is being removed: what becomes of its volumes ("keep", "delete", or nothing when it has none of the person's). */
  function environmentRemoving(env, choice) {
    const l = list(env);
    const mine = l.filter((v) => !pluginOf(v));
    if (mine.length === 0) {
      if (choice === "keep" && l.length > 0)
        return {
          pointer: "/volumes",
          reason: `keep: the environment has no volume of a person's to keep${pluginNote(l)}; leave volumes out, or say delete`,
        };
      return undefined;
    }
    if (!["keep", "delete"].includes(choice ?? ""))
      return {
        pointer: "/volumes",
        reason: `the environment has volumes (${mine.map((v) => v.name).join(", ")}): say keep or delete, as volumes=keep or volumes=delete${pluginNote(l)}`,
      };
    return undefined;
  }
  function environmentRemoved(env, choice) {
    calls.push({
      method: "DELETE",
      path: `/environments/${env}`,
      query: { volumes: choice ?? "" },
    });
    asks = asks.filter((a) => a._env !== env);
    // A plugin's data goes whatever was chosen.
    for (const v of list(env).filter(pluginOf)) {
      note(env, {
        kind: "delete",
        detail: `for the plugin ${pluginOf(v)}; the environment was removed: the plugin's data was deleted with it`,
      });
    }
    vols.set(
      env,
      list(env).filter((v) => !pluginOf(v)),
    );
    if (list(env).length === 0) vols.delete(env);
    else if (choice === "keep") {
      kept.add(env);
      for (const v of list(env)) v.mounts = [];
      note(env, {
        kind: "keep",
        detail: `the environment was removed; ${list(env).length} volume(s) kept`,
      });
    } else {
      for (const v of list(env)) secrets.delete(`${env}/${v.name}`);
      vols.delete(env);
      note(env, { kind: "delete", detail: "the environment was deleted" });
    }
    push();
  }

  /** What a test may read of a request: the value of a secret's file is not in it. */
  const scrub = (b) =>
    JSON.parse(JSON.stringify(b, (k, v) => (k === "content" || k === "content_base64" ? "(value)" : v)));

  // ---- the controls ---------------------------------------------------------------------------------------------------------------

  function control(req, res, url, body) {
    const p = url.pathname.replace("/__mock/volumes", "");
    if (p === "/calls") return h.json(res, 200, { calls });
    if (p === "/secrets")
      return h.json(res, 200, {
        secrets: Object.fromEntries(
          [...secrets.entries()].map(([k, m]) => [
            k,
            Object.fromEntries([...m.entries()].map(([key, b]) => [key, b.toString("utf8")])),
          ]),
        ),
      });
    if (p === "/attach") {
      const k = `${body.env}/${body.volume}/${body.machine}`;
      if (body.state)
        attach.set(k, {
          state: body.state,
          ...(body.reason ? { reason: body.reason } : {}),
        });
      else attach.delete(k);
      push();
      return h.json(res, 200, { ok: true });
    }
    if (p === "/scenario") {
      Object.assign(cfg, body ?? {});
      push(true);
      return h.json(res, 200, { ok: true });
    }
    if (p === "/ask") {
      const v = find(body.env, body.volume);
      const nowMs = Date.now();
      const a = {
        id: `vr_${(++askSeq).toString(16).padStart(4, "0")}`,
        environment: body.env,
        machine: body.machine,
        volume: body.volume,
        kind: v?.kind ?? "shared",
        ...(body.path ? { path: body.path } : {}),
        state: body.state ?? "waiting",
        ...(body.program ? { program: body.program } : {}),
        attempts: body.attempts ?? 1,
        created_at: new Date(nowMs).toISOString(),
        last_at: new Date(nowMs).toISOString(),
        expires_at: new Date(nowMs + (body.hold_seconds ?? 120) * 1000).toISOString(),
        _env: body.env,
      };
      asks.push(a);
      push();
      return h.json(res, 200, { id: a.id });
    }
    if (p === "/snapshot") {
      // A snapshot made some time ago (a page that shows one needs a past): {env, volume, name, ago_seconds}.
      const v = find(body.env, body.volume);
      if (!v) return h.json(res, 404, { error: "no such volume" });
      snapsOf(v).push({
        name: body.name,
        created_at: new Date(Date.now() - (body.ago_seconds ?? 3600) * 1000).toISOString(),
        files: new Map(
          [...(v.kind === "config" ? filesOf(body.env, v) : new Map()).entries()].map(([k, val]) => [
            k,
            Buffer.from(val),
          ]),
        ),
      });
      push();
      return h.json(res, 200, { ok: true });
    }
    if (p === "/asks") return h.json(res, 200, { asks: asks.map(askView) });
    return h.json(res, 404, { error: "no such control" });
  }

  reset();
  // A machine that starts or stops changes how the files of a volume stand on it: the daemon says so (its state watch), and so does this.
  return {
    handle,
    exportByToken,
    control,
    reset,
    first,
    push,
    environmentRemoving,
    environmentRemoved,
    pluginVolume,
    pluginVolumeGone,
  };
}
